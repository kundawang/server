package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gotify/server/v3/config"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/registration"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Unicode identity used by the normalization acceptance step:
// nfcCafeUser is "e2e-cafe-user" with a precomposed e-acute (U+00E9),
// nfdCafeUser is the same name in decomposed form (e + U+0301).
const (
	nfcCafeUser = "e2e-caf\u00e9-user"  // NFC: precomposed e-acute U+00E9
	nfdCafeUser = "e2e-cafe\u0301-user" // NFD: e + combining acute U+0301
)

// startAllowlistServer wires the real router (including auth middleware,
// error handler and config->allowlist construction) with the given config.
func startAllowlistServer(t *testing.T, conf *config.Configuration) (*testdb.Database, *httptest.Server) {
	t.Helper()
	mode.Set(mode.TestDev)
	db := testdb.NewDBWithDefaultUser(t) // creates admin/pw
	if conf.PassStrength == 0 {
		conf.PassStrength = 5
	}
	conf.LocalAuthEnabled = true
	g, closable := Create(db.GormDatabase, &model.VersionInfo{Version: "acceptance"}, conf)
	server := httptest.NewServer(g)
	t.Cleanup(func() {
		server.Close()
		closable()
		db.Close()
	})
	return db, server
}

func postJSON(t *testing.T, server *httptest.Server, path string, body any, basicAuth ...string) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, server.URL+path, bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if len(basicAuth) == 2 {
		req.SetBasicAuth(basicAuth[0], basicAuth[1])
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, string(data)
}

// TestRegistrationAllowlistAcceptance exercises the acceptance scenarios from
// the feature request end-to-end through the real HTTP router:
//   - two concurrent registrations for the same canonical name: exactly one wins,
//   - case/Unicode variants match the same pre-approved slot,
//   - administrator-created accounts bypass the allowlist,
//   - existing user login keeps working,
//   - rejected requests never contain the whole allowlist.
func TestRegistrationAllowlistAcceptance(t *testing.T) {
	entries := []string{"racer", nfcCafeUser, "admin-reserved"}
	db, server := startAllowlistServer(t, &config.Configuration{
		Registration:          true,
		RegistrationAllowlist: entries,
	})

	// Sanity check that the two constants really are distinct byte strings
	// but share a canonical form.
	require.NotEqual(t, nfcCafeUser, nfdCafeUser)
	assert.Equal(t, registration.Canonical(nfcCafeUser), registration.Canonical(nfdCafeUser))

	// 1. Two concurrent anonymous registrations for the same name.
	const concurrent = 2
	var wg sync.WaitGroup
	ready := make(chan struct{}, concurrent)
	start := make(chan struct{})
	codes := make(chan int, concurrent)
	for range concurrent {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, _ := json.Marshal(map[string]any{"name": "racer", "pass": "racer-password", "admin": false})
			req, err := http.NewRequest(http.MethodPost, server.URL+"/user", bytes.NewReader(raw))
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

	statuses := []int{}
	success := 0
	for code := range codes {
		statuses = append(statuses, code)
		if code == http.StatusOK {
			success++
		}
	}
	assert.ElementsMatch(t, []int{http.StatusOK, http.StatusBadRequest}, statuses, "concurrent statuses: %v", statuses)
	assert.Equal(t, 1, success, "exactly one of the two concurrent registrations must succeed")

	racerUsers, err := db.GetUsers()
	require.NoError(t, err)
	racerCount := 0
	for _, u := range racerUsers {
		if registration.Canonical(u.Name) == registration.Canonical("racer") {
			racerCount++
		}
	}
	assert.Equal(t, 1, racerCount, "exactly one racer account must exist")

	// 2. Case variant of the consumed name is rejected.
	code, body := postJSON(t, server, "/user", map[string]any{"name": "RACER", "pass": "racer-password", "admin": false})
	assert.Equal(t, http.StatusBadRequest, code, body)

	// 3. Unicode normalization: the NFD decomposition matches the NFC
	//    configured entry and consumes the single slot.
	code, body = postJSON(t, server, "/user", map[string]any{"name": nfdCafeUser, "pass": "unicode-password", "admin": false})
	assert.Equal(t, http.StatusOK, code, body)
	// The NFC spelling now hits the consumed slot.
	code, body = postJSON(t, server, "/user", map[string]any{"name": nfcCafeUser, "pass": "unicode-password", "admin": false})
	assert.Equal(t, http.StatusBadRequest, code, body)

	// 4. A name outside the list is forbidden and the response leaks no entries.
	code, body = postJSON(t, server, "/user", map[string]any{"name": "stranger", "pass": "stranger-password", "admin": false})
	assert.Equal(t, http.StatusForbidden, code, body)
	for _, entry := range entries {
		assert.NotContains(t, body, entry, "error response must not leak allowlist entry %q", entry)
	}
	db.AssertUsernameNotExist("stranger")

	// 5. Administrator creates an account with a name not on the list.
	code, body = postJSON(t, server, "/user", map[string]any{"name": "admin-created", "pass": "admin-user-pass", "admin": false}, "admin", "pw")
	assert.Equal(t, http.StatusOK, code, body)
	created, err := db.GetUserByName("admin-created")
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.False(t, created.Admin)

	// 6. Administrator creates a name that is on the allowlist directly; the
	//    admin path follows the existing creation policy and bypasses slots.
	code, body = postJSON(t, server, "/user", map[string]any{"name": "admin-reserved", "pass": "admin-reserved-pass", "admin": false}, "admin", "pw")
	assert.Equal(t, http.StatusOK, code, body)

	// Anonymous registration of a case variant of the admin-created name fails.
	code, body = postJSON(t, server, "/user", map[string]any{"name": "ADMIN-RESERVED", "pass": "whatever", "admin": false})
	assert.Equal(t, http.StatusBadRequest, code, body)

	// 7. Existing user login still works (basic-auth session endpoint).
	req, err := http.NewRequest(http.MethodPost, server.URL+"/auth/local/login", strings.NewReader("name=acceptance-client"))
	require.NoError(t, err)
	req.SetBasicAuth("admin", "pw")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	loginBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	assert.Equal(t, http.StatusOK, res.StatusCode, string(loginBody))
	assert.Contains(t, res.Header.Get("Set-Cookie"), "gotify-client-token=")
	var current map[string]any
	require.NoError(t, json.Unmarshal(loginBody, &current))
	assert.Equal(t, "admin", current["name"])
	assert.Equal(t, true, current["admin"])

	// The admin-created user can log in as well.
	req, err = http.NewRequest(http.MethodPost, server.URL+"/auth/local/login", strings.NewReader("name=acceptance-client-2"))
	require.NoError(t, err)
	req.SetBasicAuth("admin-created", "admin-user-pass")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	assert.Equal(t, http.StatusOK, res.StatusCode)
}

// TestRegistrationAllowlistClosedRegistration verifies that disabling
// registration keeps the existing 401 policy even when an allowlist is set.
func TestRegistrationAllowlistClosedRegistration(t *testing.T) {
	_, server := startAllowlistServer(t, &config.Configuration{
		Registration:          false,
		RegistrationAllowlist: []string{"racer"},
	})

	code, body := postJSON(t, server, "/user", map[string]any{"name": "racer", "pass": "racer-password", "admin": false})
	assert.Equal(t, http.StatusUnauthorized, code, body)
}

// TestRegistrationAllowlistConfigRejectedAtStartup is a config-level wiring
// guard: invalid allowlist configuration is reported as a fatal log by
// config.Get (the main entrypoint exits before serving).
func TestRegistrationAllowlistConfigRejectedAtStartup(t *testing.T) {
	t.Setenv("GOTIFY_REGISTRATION_ALLOWLIST", "Dup,DUP,other")
	_, logs := config.Get()
	var fatalMsgs []string
	for _, l := range logs {
		if l.Level == zerolog.FatalLevel {
			fatalMsgs = append(fatalMsgs, l.Msg)
		}
	}
	require.Len(t, fatalMsgs, 1)
	assert.Contains(t, fatalMsgs[0], "invalid registration allowlist")
	assert.Contains(t, fatalMsgs[0], "duplicate registration allowlist entry")
}
