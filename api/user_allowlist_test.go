package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/auth/password"
	gerror "github.com/gotify/server/v3/error"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/registration"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type allowlistHarness struct {
	t      *testing.T
	db     *testdb.Database
	allow  *registration.Allowlist
	server *httptest.Server
}

func newAllowlistHarness(t *testing.T, names []string, registrationEnabled bool) *allowlistHarness {
	t.Helper()
	mode.Set(mode.TestDev)
	gin.SetMode(gin.TestMode)

	db := testdb.NewDB(t)
	allow, err := registration.New(names)
	require.NoError(t, err)

	notifier := new(UserChangeNotifier)
	notifier.OnUserAdded(func(uint) error { return nil })

	a := &UserAPI{
		DB:                    db,
		PasswordStrength:      5,
		UserChangeNotifier:    notifier,
		Registration:          registrationEnabled,
		RegistrationAllowlist: allow,
	}

	engine := gin.New()
	engine.Use(gin.Recovery(), gerror.Handler())
	authentication := auth.Auth{DB: db.GormDatabase, LocalAuthEnabled: true}
	engine.Group("/user").Use(authentication.OptionalAdmin).POST("", a.CreateUser)

	server := httptest.NewServer(engine)
	t.Cleanup(func() {
		server.Close()
		db.Close()
	})

	return &allowlistHarness{t: t, db: db, allow: allow, server: server}
}

func (h *allowlistHarness) createAdmin(name, pass string) {
	h.t.Helper()
	pw, err := password.CreatePassword(pass, 5)
	require.NoError(h.t, err)
	require.NoError(h.t, h.db.CreateUser(&model.User{ID: 1, Name: name, Admin: true, Pass: pw}))
}

func (h *allowlistHarness) register(name, pass string, basicAuth ...string) (int, string) {
	h.t.Helper()
	body, err := json.Marshal(map[string]any{"name": name, "pass": pass, "admin": false})
	require.NoError(h.t, err)
	req, err := http.NewRequest(http.MethodPost, h.server.URL+"/user", bytes.NewReader(body))
	require.NoError(h.t, err)
	req.Header.Set("Content-Type", "application/json")
	if len(basicAuth) == 2 {
		req.SetBasicAuth(basicAuth[0], basicAuth[1])
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(h.t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	require.NoError(h.t, err)
	return res.StatusCode, string(data)
}

func (h *allowlistHarness) canonicalUserCount(key string) int {
	h.t.Helper()
	users, err := h.db.GetUsers()
	require.NoError(h.t, err)
	count := 0
	for _, u := range users {
		if registration.Canonical(u.Name) == key {
			count++
		}
	}
	return count
}

func TestAllowlist_ExactMatchCreatesUser(t *testing.T) {
	h := newAllowlistHarness(t, []string{"approved"}, true)

	code, body := h.register("approved", "secret123")
	assert.Equal(t, http.StatusOK, code, body)

	created, err := h.db.GetUserByName("approved")
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.False(t, created.Admin)
	assert.True(t, password.ComparePassword(created.Pass, []byte("secret123")))
}

func TestAllowlist_UnknownNameForbiddenAndDoesNotLeakList(t *testing.T) {
	h := newAllowlistHarness(t, []string{"secret-alice", "secret-bob"}, true)

	code, body := h.register("intruder", "secret123")
	assert.Equal(t, http.StatusForbidden, code, body)
	assert.Contains(t, body, "pre-approved usernames")
	assert.NotContains(t, body, "secret-alice")
	assert.NotContains(t, body, "secret-bob")
	h.db.AssertUsernameNotExist("intruder")
}

func TestAllowlist_CaseVariantConsumesSingleSlot_LowerFirst(t *testing.T) {
	h := newAllowlistHarness(t, []string{"ApprovedName"}, true)

	code1, body1 := h.register("approvedname", "secret123")
	assert.Equal(t, http.StatusOK, code1, body1)

	code2, body2 := h.register("APPROVEDNAME", "secret123")
	assert.Equal(t, http.StatusBadRequest, code2, body2)

	assert.Equal(t, 1, h.canonicalUserCount(registration.Canonical("ApprovedName")))
	created, err := h.db.GetUserByName("approvedname")
	require.NoError(t, err)
	require.NotNil(t, created)
	// The requested spelling is preserved as the account name.
	assert.Equal(t, "approvedname", created.Name)
}

func TestAllowlist_CaseVariantConsumesSingleSlot_ConfigSpellingFirst(t *testing.T) {
	h := newAllowlistHarness(t, []string{"ApprovedName"}, true)

	code, body := h.register("ApprovedName", "secret123")
	assert.Equal(t, http.StatusOK, code, body)

	code, body = h.register("aPpRoVeDnAmE", "secret123")
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.Equal(t, 1, h.canonicalUserCount(registration.Canonical("ApprovedName")))
}

func TestAllowlist_UnicodeNormalizationMatch(t *testing.T) {
	// Configured entry is NFC ("café" with precomposed é), the registration
	// uses the NFD decomposition ("cafe" + combining acute).
	h := newAllowlistHarness(t, []string{"café"}, true)

	code, body := h.register("café", "secret123")
	assert.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, 1, h.canonicalUserCount(registration.Canonical("café")))

	// The unaccented name is a different identity and is rejected.
	code, body = h.register("cafe", "secret123")
	assert.Equal(t, http.StatusForbidden, code, body)
}

func TestAllowlist_ConcurrentSameNameExactlyOneSucceeds(t *testing.T) {
	const iterations = 12
	names := make([]string, iterations)
	entries := make([]string, iterations)
	for i := range iterations {
		names[i] = fmt.Sprintf("race-%02d", i)
		entries[i] = names[i]
	}
	h := newAllowlistHarness(t, entries, true)

	for _, name := range names {
		var wg sync.WaitGroup
		ready := make(chan struct{}, 2)
		start := make(chan struct{})
		codes := make(chan int, 2)

		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				reqBody, _ := json.Marshal(map[string]any{"name": name, "pass": "secret123", "admin": false})
				req, err := http.NewRequest(http.MethodPost, h.server.URL+"/user", bytes.NewReader(reqBody))
				if err != nil {
					codes <- -1
					return
				}
				req.Header.Set("Content-Type", "application/json")
				ready <- struct{}{}
				<-start
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					codes <- -1
					return
				}
				_, _ = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
				codes <- res.StatusCode
			}()
		}

		<-ready
		<-ready
		close(start)
		wg.Wait()
		close(codes)

		successes, failures := 0, 0
		for code := range codes {
			switch code {
			case http.StatusOK:
				successes++
			default:
				failures++
				assert.Contains(t, []int{http.StatusBadRequest, http.StatusConflict, http.StatusForbidden}, code, "name %s", name)
			}
		}
		assert.Equal(t, 1, successes, "name %s must have exactly one successful registration", name)
		assert.Equal(t, 1, failures, "name %s must have exactly one rejected registration", name)
		assert.Equal(t, 1, h.canonicalUserCount(registration.Canonical(name)), "name %s must produce exactly one account", name)
	}
}

func TestAllowlist_AdminCreateBypassesListAndConsumesNothing(t *testing.T) {
	h := newAllowlistHarness(t, []string{"listed-only"}, true)
	h.createAdmin("admin", "admin-pw")

	// Admin may create a name that is not on the allowlist.
	code, body := h.register("admin-made", "user-pw-1", "admin", "admin-pw")
	assert.Equal(t, http.StatusOK, code, body)

	// Admin may also create a name that is on the allowlist; the admin path
	// does not claim or consume the allowlist slot.
	code, body = h.register("listed-only", "user-pw-2", "admin", "admin-pw")
	assert.Equal(t, http.StatusOK, code, body)

	// Anonymous registration of a case variant of the admin-created name is
	// rejected because the canonical identity already exists.
	code, body = h.register("LISTED-ONLY", "user-pw-3")
	assert.Equal(t, http.StatusBadRequest, code, body)

	// The failed anonymous attempt released its claim: the slot itself is
	// still available in the allowlist state.
	lease, err := h.allow.Acquire("listed-only")
	require.NoError(t, err)
	lease.Release()

	assert.Equal(t, 1, h.canonicalUserCount(registration.Canonical("listed-only")))
	assert.Equal(t, 1, h.canonicalUserCount(registration.Canonical("admin-made")))
}

func TestAllowlist_RegistrationClosedRejectsAnonymousBeforeList(t *testing.T) {
	h := newAllowlistHarness(t, []string{"approved"}, false)

	code, body := h.register("approved", "secret123")
	assert.Equal(t, http.StatusUnauthorized, code, body)
	h.db.AssertUsernameNotExist("approved")
}

func TestAllowlist_AnonymousAdminRequestStillRejected(t *testing.T) {
	h := newAllowlistHarness(t, []string{"approved"}, true)

	reqBody, _ := json.Marshal(map[string]any{"name": "approved", "pass": "secret123", "admin": true})
	req, err := http.NewRequest(http.MethodPost, h.server.URL+"/user", bytes.NewReader(reqBody))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode, string(data))
	h.db.AssertUsernameNotExist("approved")
}

func TestAllowlist_NilAllowlistKeepsOpenRegistration(t *testing.T) {
	// UserAPI without an allowlist behaves exactly as before: any name can
	// register anonymously when Registration is enabled.
	mode.Set(mode.TestDev)
	gin.SetMode(gin.TestMode)
	db := testdb.NewDB(t)
	notifier := new(UserChangeNotifier)
	notifier.OnUserAdded(func(uint) error { return nil })
	a := &UserAPI{DB: db, PasswordStrength: 5, UserChangeNotifier: notifier, Registration: true}

	engine := gin.New()
	engine.Use(gin.Recovery(), gerror.Handler())
	engine.POST("/user", a.CreateUser)
	server := httptest.NewServer(engine)
	defer server.Close()
	defer db.Close()

	body, _ := json.Marshal(map[string]any{"name": "anyone", "pass": "secret123", "admin": false})
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/user", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	assert.Equal(t, http.StatusOK, res.StatusCode)
}
