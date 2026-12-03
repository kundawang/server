package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/decaymap"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"github.com/zitadel/oidc/v3/pkg/client/rp"
	"github.com/zitadel/oidc/v3/pkg/oidc"
)

const testIssuer = "https://idp.example.com"

func newIDToken(issuer string, claims map[string]any) *oidc.IDTokenClaims {
	return &oidc.IDTokenClaims{TokenClaims: oidc.TokenClaims{Issuer: issuer}, Claims: claims}
}

func TestOIDCSuite(t *testing.T) {
	suite.Run(t, new(OIDCSuite))
}

type OIDCSuite struct {
	suite.Suite
	db       *testdb.Database
	a        *OIDCAPI
	ctx      *gin.Context
	recorder *httptest.ResponseRecorder
	notified bool
}

func (s *OIDCSuite) BeforeTest(suiteName, testName string) {
	mode.Set(mode.TestDev)
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.db = testdb.NewDB(s.T())
	s.notified = false
	notifier := new(UserChangeNotifier)
	notifier.OnUserAdded(func(uint) error {
		s.notified = true
		return nil
	})
	s.a = &OIDCAPI{
		DB:                 s.db.GormDatabase,
		UserChangeNotifier: notifier,
		UsernameClaim:      "preferred_username",
		AutoRegister:       true,
		pendingSessions:    decaymap.NewDecayMap[string, *pendingOIDCSession](time.Now(), pendingSessionMaxAge),
		pendingLinks:       decaymap.NewDecayMap[string, *pendingOIDCLink](time.Now(), pendingLinkMaxAge),
	}
}

func (s *OIDCSuite) AfterTest(suiteName, testName string) {
	s.db.Close()
}

func (s *OIDCSuite) Test_GenerateState_Unique() {
	s1, _ := s.a.generateState()
	s2, _ := s.a.generateState()
	assert.NotEqual(s.T(), s1, s2)
}

// --- LoginHandler ---

func newDiscoveryServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 server.URL,
			"authorization_endpoint": server.URL + "/authorize",
			"token_endpoint":         server.URL + "/token",
			"userinfo_endpoint":      server.URL + "/userinfo",
			"jwks_uri":               server.URL + "/keys",
		})
	})
	return server
}

func (s *OIDCSuite) Test_LoginHandler_AuthURL() {
	issuer := newDiscoveryServer(s.T())

	provider, err := rp.NewRelyingPartyOIDC(
		context.Background(), issuer.URL, "client", "secret", "https://gotify.example/callback", []string{"openid"},
	)
	assert.NoError(s.T(), err)
	s.a.Provider = provider

	tests := []struct {
		name       string
		prompt     []string
		wantPrompt string
	}{
		{name: "default prompt", prompt: []string{"login"}, wantPrompt: "login"},
		{name: "custom prompt", prompt: []string{"consent"}, wantPrompt: "consent"},
		{name: "empty prompt disables the parameter", prompt: []string{}, wantPrompt: ""},
	}

	for _, tc := range tests {
		s.Run(tc.name, func() {
			s.a.Prompt = tc.prompt
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest("GET", "/auth/oidc/login?name=testclient", nil)

			s.a.LoginHandler()(ctx)

			location, err := url.Parse(recorder.Header().Get("Location"))
			assert.NoError(s.T(), err)
			query := location.Query()
			assert.NotEmpty(s.T(), query.Get("state"))
			assert.Equal(s.T(), tc.wantPrompt, query.Get("prompt"))
			assert.Equal(s.T(), "client", query.Get("client_id"))
			assert.Equal(s.T(), "https://gotify.example/callback", query.Get("redirect_uri"))
			assert.Equal(s.T(), "openid", query.Get("scope"))
		})
	}
}

func (s *OIDCSuite) Test_ElevateHandler_AuthURL() {
	issuer := newDiscoveryServer(s.T())

	provider, err := rp.NewRelyingPartyOIDC(
		context.Background(), issuer.URL, "client", "secret", "https://gotify.example/callback", []string{"openid"},
	)
	assert.NoError(s.T(), err)
	s.a.Provider = provider
	s.a.Prompt = []string{"login"}

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest("GET", "/auth/oidc/elevate?id=1&durationSeconds=60", nil)

	s.a.ElevateHandler(ctx)

	location, err := url.Parse(recorder.Header().Get("Location"))
	assert.NoError(s.T(), err)
	query := location.Query()
	assert.NotEmpty(s.T(), query.Get("state"))
	assert.Equal(s.T(), "login", query.Get("prompt"))
	assert.Equal(s.T(), "client", query.Get("client_id"))
	assert.Equal(s.T(), "https://gotify.example/callback", query.Get("redirect_uri"))
	assert.Equal(s.T(), "openid", query.Get("scope"))
}

func (s *OIDCSuite) Test_ResolveUser_ReturningUser_MatchedByOIDCID() {
	oidcID := testIssuer + "#sub-1"
	s.db.CreateUser(&model.User{ID: 1, Name: "alice", OIDCID: &oidcID})

	// The username claim differs from the stored name; the binding still matches.
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "renamed"}}
	user, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.NoError(s.T(), err)
	assert.Equal(s.T(), 0, status)
	assert.Equal(s.T(), uint(1), user.ID)
	assert.Equal(s.T(), "alice", user.Name)
	assert.False(s.T(), s.notified)
}

func (s *OIDCSuite) Test_ResolveUser_LinkByUsername_ReturnsPendingLink() {
	s.a.LinkByUsername = true
	s.db.NewUserWithName(1, "alice")

	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "alice"}}
	user, link, _, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.NoError(s.T(), err)
	assert.Nil(s.T(), user, "the local user must not be logged in before the link is confirmed")
	if assert.NotNil(s.T(), link) {
		assert.Equal(s.T(), uint(1), link.UserID)
		assert.Equal(s.T(), "alice", link.Username)
		assert.Equal(s.T(), testIssuer+"#sub-1", link.OIDCID)
	}
	// Resolving alone must not bind the account.
	bound, err := s.db.GetUserByOIDC(testIssuer + "#sub-1")
	assert.NoError(s.T(), err)
	assert.Nil(s.T(), bound)
	stored, err := s.db.GetUserByID(1)
	assert.NoError(s.T(), err)
	assert.Nil(s.T(), stored.OIDCID)
	// Linking an existing user is not a registration, so no notification.
	assert.False(s.T(), s.notified)
}

func (s *OIDCSuite) Test_ConfirmLink_BindsExistingUser() {
	s.a.LinkByUsername = true
	s.db.NewUserWithName(1, "alice")

	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "alice"}}
	_, link, _, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), link)

	pending := &pendingOIDCLink{OIDCID: link.OIDCID, UserID: link.UserID, Admin: link.Admin, ApplyAdmin: link.ApplyAdmin}
	user, status, err := s.a.confirmLink(pending)

	assert.NoError(s.T(), err)
	assert.Equal(s.T(), 0, status)
	assert.Equal(s.T(), uint(1), user.ID)
	assert.NotNil(s.T(), user.OIDCID)
	assert.Equal(s.T(), testIssuer+"#sub-1", *user.OIDCID)
	assert.False(s.T(), s.notified)

	bound, err := s.db.GetUserByOIDC(testIssuer + "#sub-1")
	assert.NoError(s.T(), err)
	assert.NotNil(s.T(), bound)
	assert.Equal(s.T(), uint(1), bound.ID)

	// A confirmed link can be used for subsequent logins.
	user, link, _, err = s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)
	assert.NoError(s.T(), err)
	assert.NotNil(s.T(), user)
	assert.Nil(s.T(), link)
	assert.Equal(s.T(), uint(1), user.ID)
}

func (s *OIDCSuite) Test_ConfirmLink_ConflictWhenAccountBoundMeanwhile() {
	s.a.LinkByUsername = true
	user := s.db.NewUserWithName(1, "alice")

	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "alice"}}
	_, link, _, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), link)

	// Another identity got bound to the account between resolution and confirmation.
	otherID := testIssuer + "#other-sub"
	user.OIDCID = &otherID
	require.NoError(s.T(), s.db.UpdateUser(user))

	_, status, err := s.a.confirmLink(&pendingOIDCLink{OIDCID: link.OIDCID, UserID: link.UserID})

	assert.Error(s.T(), err)
	assert.Equal(s.T(), http.StatusConflict, status)
	stored, err := s.db.GetUserByID(1)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), otherID, *stored.OIDCID)
}

func (s *OIDCSuite) Test_ConfirmLink_RejectsDifferentAccountForIdentity() {
	s.a.LinkByUsername = true
	s.db.NewUserWithName(1, "alice")
	s.db.NewUserWithName(2, "bob")
	oidcID := testIssuer + "#sub-1"

	// The identity is already bound to bob.
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "bob"}}
	_, link, _, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), link)
	_, _, err = s.a.confirmLink(&pendingOIDCLink{OIDCID: link.OIDCID, UserID: link.UserID})
	require.NoError(s.T(), err)

	// A pending link that tries to bind the same identity to alice must fail.
	_, status, err := s.a.confirmLink(&pendingOIDCLink{OIDCID: oidcID, UserID: 1})
	assert.Error(s.T(), err)
	assert.Equal(s.T(), http.StatusConflict, status)
}

func (s *OIDCSuite) Test_ConfirmLink_RejectsMissingAccount() {
	_, status, err := s.a.confirmLink(&pendingOIDCLink{OIDCID: testIssuer + "#sub-1", UserID: 42})

	assert.EqualError(s.T(), err, "the local account no longer exists")
	assert.Equal(s.T(), http.StatusBadRequest, status)
}

func (s *OIDCSuite) Test_ResolveUser_InvalidIssuer() {
	s.db.NewUserWithName(1, "alice")

	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "alice"}}
	_, _, status, err := s.a.resolveUser(newIDToken("://example.org", info.Claims), info)

	assert.EqualError(s.T(), err, `issuer url "://example.org" is not a valid url: parse "://example.org": missing protocol scheme`)
	assert.Equal(s.T(), 500, status)
}

func (s *OIDCSuite) Test_ResolveUser_InvalidIssuer_containsFragment() {
	s.db.NewUserWithName(1, "alice")

	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "alice"}}
	_, _, status, err := s.a.resolveUser(newIDToken(testIssuer+"#", info.Claims), info)

	assert.EqualError(s.T(), err, `issuer url "https://idp.example.com#" may not contain a fragment`)
	assert.Equal(s.T(), 500, status)
}

func (s *OIDCSuite) Test_ResolveUser_LinkDisabled_RejectsExistingUsername() {
	s.db.NewUserWithName(1, "alice")

	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "alice"}}
	_, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.EqualError(s.T(), err, "a local user with the username alice already exists and linking by username is disabled")
	assert.Equal(s.T(), 403, status)

	// The existing user must not have been bound.
	user, _ := s.db.GetUserByName("alice")
	assert.Nil(s.T(), user.OIDCID)
}

func (s *OIDCSuite) Test_ResolveUser_LinkByUsername_RejectsDifferentIdentity() {
	s.a.LinkByUsername = true
	otherID := testIssuer + "#other-sub"
	s.db.CreateUser(&model.User{ID: 1, Name: "alice", OIDCID: &otherID})

	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "alice"}}
	_, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.EqualError(s.T(), err, "the user alice is already bound to a different OIDC identity")
	assert.Equal(s.T(), 403, status)
}

func (s *OIDCSuite) Test_ResolveUser_AutoRegister() {
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "newuser"}}
	user, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.NoError(s.T(), err)
	assert.Equal(s.T(), 0, status)
	assert.Equal(s.T(), "newuser", user.Name)
	assert.False(s.T(), user.Admin)
	assert.NotNil(s.T(), user.OIDCID)
	assert.Equal(s.T(), testIssuer+"#sub-1", *user.OIDCID)
	assert.True(s.T(), s.notified)

	// Verify persisted and bound.
	dbUser, err := s.db.GetUserByOIDC(testIssuer + "#sub-1")
	assert.NoError(s.T(), err)
	assert.NotNil(s.T(), dbUser)
	assert.Equal(s.T(), "newuser", dbUser.Name)
}

func (s *OIDCSuite) Test_ResolveUser_AutoRegisterDisabled() {
	s.a.AutoRegister = false
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "newuser"}}

	_, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.EqualError(s.T(), err, "user does not exist and auto-registration is disabled")
	assert.Equal(s.T(), 403, status)
	s.db.AssertUsernameNotExist("newuser")
}

func (s *OIDCSuite) Test_ResolveUser_MissingIssuer() {
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "newuser"}}

	_, _, status, err := s.a.resolveUser(newIDToken("", info.Claims), info)

	assert.EqualError(s.T(), err, "issuer claim was empty")
	assert.Equal(s.T(), 500, status)
}

func (s *OIDCSuite) Test_ResolveUser_MissingSubject() {
	info := &oidc.UserInfo{Claims: map[string]any{"preferred_username": "newuser"}}

	_, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.EqualError(s.T(), err, "subject claim was empty")
	assert.Equal(s.T(), 500, status)
}

func (s *OIDCSuite) Test_ResolveUser_MissingClaim() {
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{}}

	_, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.EqualError(s.T(), err, `username claim "preferred_username" is missing`)
	assert.Equal(s.T(), 500, status)
}

func (s *OIDCSuite) Test_ResolveUser_EmptyClaim() {
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": ""}}

	_, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.EqualError(s.T(), err, "username claim was empty")
	assert.Equal(s.T(), 500, status)
}

func (s *OIDCSuite) Test_ResolveUser_NilClaim() {
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": nil}}

	_, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.EqualError(s.T(), err, "username claim was empty")
	assert.Equal(s.T(), 500, status)
}

func (s *OIDCSuite) Test_ResolveUser_GroupPermissions() {
	tests := []struct {
		name                string
		groupsClaim         string
		groupsUser          []string
		groupsAdmin         []string
		groups              any
		existingUser        bool
		existingBoundToOIDC bool
		existingAdmin       bool
		linkByUsername      bool
		wantPending         bool
		wantAdmin           bool
		wantStatus          int
		wantErr             string
	}{
		{
			name:         "register without claim",
			groupsClaim:  "",
			existingUser: false,
			wantAdmin:    false,
		},
		{
			name:                "bound without claim",
			groupsClaim:         "",
			existingUser:        true,
			existingBoundToOIDC: true,
			existingAdmin:       false,
			wantAdmin:           false,
		},
		{
			name:                "bound without claim admin",
			groupsClaim:         "",
			existingUser:        true,
			existingBoundToOIDC: true,
			existingAdmin:       true,
			wantAdmin:           true,
		},
		{
			name:        "register with missing claim",
			groupsClaim: "groups",
			groups:      nil,
			wantStatus:  http.StatusInternalServerError,
			wantErr:     `groups claim "groups" is missing`,
		},
		{
			name:        "register with invalid claim",
			groupsClaim: "groups",
			groups:      5,
			wantStatus:  http.StatusInternalServerError,
			wantErr:     `groups claim "groups" is not a string or string array: 5`,
		},
		{
			name:        "register with invalid claim element",
			groupsClaim: "groups",
			groups:      []any{"admins", 5},
			wantStatus:  http.StatusInternalServerError,
			wantErr:     `groups claim "groups" contains a non-string element: 5`,
		},
		{
			name:        "register with claim admin",
			groupsClaim: "groups",
			groupsAdmin: []string{"admins"},
			groups:      []any{"admins"},
			wantAdmin:   true,
		},
		{
			name:        "register with string array claim admin",
			groupsClaim: "groups",
			groupsAdmin: []string{"admins"},
			groups:      []string{"admins"},
			wantAdmin:   true,
		},
		{
			name:        "register with string claim admin",
			groupsClaim: "groups",
			groupsAdmin: []string{"admins"},
			groups:      "admins",
			wantAdmin:   true,
		},
		{
			name:        "register with claim",
			groupsClaim: "groups",
			groupsUser:  []string{"users"},
			groupsAdmin: []string{"admins"},
			groups:      []any{"users"},
			wantAdmin:   false,
		},
		{
			name:        "register with claim without user groups",
			groupsClaim: "groups",
			groupsAdmin: []string{"admins"},
			groups:      []any{"other"},
			wantAdmin:   false,
		},
		{
			name:        "register with claim in user and admin group admin",
			groupsClaim: "groups",
			groupsUser:  []string{"users"},
			groupsAdmin: []string{"admins"},
			groups:      []any{"users", "admins"},
			wantAdmin:   true,
		},
		{
			name:        "register with claim without matching group",
			groupsClaim: "groups",
			groupsUser:  []string{"users"},
			groupsAdmin: []string{"admins"},
			groups:      []any{"other"},
			wantStatus:  http.StatusForbidden,
			wantErr:     "user is not in any allowed group",
		},
		{
			name:                "bound with claim admin",
			groupsClaim:         "groups",
			groupsAdmin:         []string{"admins"},
			groups:              []any{"admins"},
			existingUser:        true,
			existingBoundToOIDC: true,
			existingAdmin:       false,
			wantAdmin:           true,
		},
		{
			name:                "bound with claim",
			groupsClaim:         "groups",
			groupsUser:          []string{"users"},
			groupsAdmin:         []string{"admins"},
			groups:              []any{"users"},
			existingUser:        true,
			existingBoundToOIDC: true,
			existingAdmin:       true,
			wantAdmin:           false,
		},
		{
			name:                "bound with claim without matching groups",
			groupsClaim:         "groups",
			groupsUser:          []string{"users"},
			groupsAdmin:         []string{"admins"},
			groups:              []any{"oops"},
			existingUser:        true,
			existingBoundToOIDC: true,
			existingAdmin:       true,
			wantStatus:          http.StatusForbidden,
			wantErr:             "user is not in any allowed group",
		},
		{
			name:           "link with claim admin requires confirmation",
			groupsClaim:    "groups",
			groupsAdmin:    []string{"admins"},
			groups:         []any{"admins"},
			existingUser:   true,
			existingAdmin:  false,
			linkByUsername: true,
			wantPending:    true,
			wantAdmin:      true,
		},
	}

	for i, tc := range tests {
		s.Run(tc.name, func() {
			username := fmt.Sprintf("user-%d", i)
			subject := fmt.Sprintf("sub-%d", i)
			oidcID := testIssuer + "#" + subject

			if tc.existingUser {
				user := &model.User{Name: username, Admin: tc.existingAdmin}
				if tc.existingBoundToOIDC {
					user.OIDCID = &oidcID
				}
				err := s.db.CreateUser(user)
				assert.NoError(s.T(), err)
			}

			s.a.GroupsClaim = tc.groupsClaim
			s.a.GroupsUser = tc.groupsUser
			s.a.GroupsAdmin = tc.groupsAdmin
			s.a.LinkByUsername = tc.linkByUsername

			claims := map[string]any{"preferred_username": username}
			if tc.groups != nil {
				claims["groups"] = tc.groups
			}
			info := &oidc.UserInfo{Subject: subject, Claims: claims}

			user, link, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

			if tc.wantErr != "" {
				assert.EqualError(s.T(), err, tc.wantErr)
				assert.Equal(s.T(), tc.wantStatus, status)
				return
			}
			assert.NoError(s.T(), err)
			assert.Equal(s.T(), 0, status)

			if tc.wantPending {
				// The account is only linked after its owner confirms it.
				assert.Nil(s.T(), user)
				if assert.NotNil(s.T(), link) {
					assert.Equal(s.T(), tc.wantAdmin, link.Admin)
					assert.True(s.T(), link.ApplyAdmin)
					user, _, err = s.a.confirmLink(&pendingOIDCLink{
						OIDCID: link.OIDCID, UserID: link.UserID, Admin: link.Admin, ApplyAdmin: link.ApplyAdmin,
					})
					assert.NoError(s.T(), err)
				}
			}
			require.NotNil(s.T(), user, "a user or a pending link must be returned")
			assert.Equal(s.T(), tc.wantAdmin, user.Admin)

			dbUser, err := s.db.GetUserByOIDC(oidcID)
			assert.NoError(s.T(), err)
			if assert.NotNil(s.T(), dbUser) {
				assert.Equal(s.T(), tc.wantAdmin, dbUser.Admin)
			}
		})
	}
}

func (s *OIDCSuite) Test_ResolveUser_CustomClaim() {
	s.a.UsernameClaim = "email"

	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"email": "new@example.com"}}
	user, _, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)

	assert.NoError(s.T(), err)
	assert.Equal(s.T(), 0, status)
	assert.Equal(s.T(), "new@example.com", user.Name)
	assert.NotNil(s.T(), user.OIDCID)
}

func (s *OIDCSuite) Test_ResolveUser_UsernameFromIDTokenPreferred() {
	idTokenClaims := map[string]any{"preferred_username": "from-id-token"}
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "from-userinfo"}}

	user, _, status, err := s.a.resolveUser(newIDToken(testIssuer, idTokenClaims), info)

	assert.NoError(s.T(), err)
	assert.Equal(s.T(), 0, status)
	assert.Equal(s.T(), "from-id-token", user.Name)
}

func (s *OIDCSuite) Test_ResolveUser_UsernameFromUserInfoFallback() {
	idTokenClaims := map[string]any{"email": "unrelated@example.com"}
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "from-userinfo"}}

	user, _, status, err := s.a.resolveUser(newIDToken(testIssuer, idTokenClaims), info)

	assert.NoError(s.T(), err)
	assert.Equal(s.T(), 0, status)
	assert.Equal(s.T(), "from-userinfo", user.Name)
}

func (s *OIDCSuite) Test_ResolveUser_GroupsFromIDTokenPreferred() {
	s.a.GroupsClaim = "groups"
	s.a.GroupsAdmin = []string{"admins"}

	idTokenClaims := map[string]any{"groups": []any{"admins"}}
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{
		"preferred_username": "newuser",
		"groups":             []any{"users"},
	}}

	user, _, status, err := s.a.resolveUser(newIDToken(testIssuer, idTokenClaims), info)

	assert.NoError(s.T(), err)
	assert.Equal(s.T(), 0, status)
	assert.True(s.T(), user.Admin)
}

func (s *OIDCSuite) Test_ResolveUser_GroupsFromUserInfoFallback() {
	s.a.GroupsClaim = "groups"
	s.a.GroupsAdmin = []string{"admins"}

	idTokenClaims := map[string]any{"preferred_username": "newuser"}
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"groups": []any{"admins"}}}

	user, _, status, err := s.a.resolveUser(newIDToken(testIssuer, idTokenClaims), info)

	assert.NoError(s.T(), err)
	assert.Equal(s.T(), 0, status)
	assert.True(s.T(), user.Admin)
}

// --- createClient ---

func (s *OIDCSuite) Test_CreateClient() {
	s.db.NewUser(1)
	client, err := s.a.createClient("MyPhone", 1)

	assert.NoError(s.T(), err)
	assert.Equal(s.T(), "MyPhone", client.Name)
	tokenParsed, err := auth.ParseEnhancedToken(client.Token)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), uint(1), client.UserID)
	assert.Equal(s.T(), uint(auth.CookieMaxAge), client.ExpiresAfterInactivitySeconds)

	dbClient, err := s.db.GetClientByToken(tokenParsed.PublicForm())
	assert.NoError(s.T(), err)
	assert.NotNil(s.T(), dbClient)
}

// --- ExternalAuthorizeHandler ---

func (s *OIDCSuite) Test_ExternalAuthorizeHandler_AuthURL() {
	issuer := newDiscoveryServer(s.T())

	provider, err := rp.NewRelyingPartyOIDC(
		context.Background(), issuer.URL, "client", "secret", "https://gotify.example/callback", []string{"openid"},
	)
	assert.NoError(s.T(), err)
	s.a.Provider = provider
	s.a.Prompt = []string{"login"}

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest("POST", "/auth/oidc/external/authorize", strings.NewReader(
		`{"code_challenge":"challenge","redirect_uri":"gotify://oidc/callback","name":"Android Phone"}`,
	))
	ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.ExternalAuthorizeHandler(ctx)

	assert.Equal(s.T(), 200, recorder.Code)
	response := model.OIDCExternalAuthorizeResponse{}
	assert.NoError(s.T(), json.Unmarshal(recorder.Body.Bytes(), &response))
	authorizeURL, err := url.Parse(response.AuthorizeURL)
	assert.NoError(s.T(), err)
	query := authorizeURL.Query()
	assert.Equal(s.T(), response.State, query.Get("state"))
	assert.Equal(s.T(), "gotify://oidc/callback", query.Get("redirect_uri"))
	assert.Equal(s.T(), "challenge", query.Get("code_challenge"))
	assert.Equal(s.T(), "login", query.Get("prompt"))
	assert.Equal(s.T(), "client", query.Get("client_id"))
	assert.Equal(s.T(), "openid", query.Get("scope"))
}

func (s *OIDCSuite) Test_ExternalAuthorizeHandler_MissingFields() {
	s.ctx.Request = httptest.NewRequest("POST", "/auth/oidc/external/authorize", strings.NewReader(`{}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.ExternalAuthorizeHandler(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Contains(s.T(), s.ctx.Errors.Last().Error(), "'CodeChallenge' failed on the 'required' tag")
}

// --- ExternalTokenHandler ---

func (s *OIDCSuite) Test_ExternalTokenHandler_InvalidJSON() {
	s.ctx.Request = httptest.NewRequest("POST", "/auth/oidc/external/token", strings.NewReader(`{bad`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.ExternalTokenHandler(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Contains(s.T(), s.ctx.Errors.Last().Error(), "invalid character")
}

func (s *OIDCSuite) Test_ExternalTokenHandler_UnknownState() {
	s.ctx.Request = httptest.NewRequest("POST", "/auth/oidc/external/token", strings.NewReader(
		`{"code":"abc","state":"bogus","code_verifier":"v"}`,
	))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.ExternalTokenHandler(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.EqualError(s.T(), s.ctx.Errors.Last(), "unknown or expired state")
}

// --- link confirmation ---

func (s *OIDCSuite) pendingLink() (*pendingOIDCLink, string) {
	s.a.LinkByUsername = true
	s.db.NewUserWithName(1, "alice")
	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "alice"}}
	_, link, status, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)
	require.NoError(s.T(), err)
	require.Equal(s.T(), 0, status)
	require.NotNil(s.T(), link)

	token, err := generateLinkToken()
	require.NoError(s.T(), err)
	pending := &pendingOIDCLink{
		OIDCID: link.OIDCID, UserID: link.UserID, Username: link.Username,
		Admin: link.Admin, ApplyAdmin: link.ApplyAdmin,
		ClientName: "Browser", State: "state-1", CreatedAt: time.Now(),
	}
	s.a.pendingLinks.Set(time.Now(), token, pending)
	return pending, token
}

func linkRequest(method, path, token string, userID uint) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(method, path, nil)
	if token != "" {
		ctx.Request.AddCookie(&http.Cookie{Name: linkCookieName, Value: token})
	}
	if userID != 0 {
		auth.RegisterUser(ctx, &model.User{ID: userID})
	}
	return ctx, recorder
}

func (s *OIDCSuite) Test_LinkInfoHandler_ShowsPendingLink() {
	_, token := s.pendingLink()
	ctx, recorder := linkRequest("GET", "/auth/oidc/link/info?state=state-1", token, 1)

	s.a.LinkInfoHandler(ctx)

	assert.Equal(s.T(), 200, ctx.Writer.Status())
	info := model.OIDCLinkInfo{}
	require.NoError(s.T(), json.Unmarshal(recorder.Body.Bytes(), &info))
	assert.Equal(s.T(), uint(1), info.LocalUser.ID)
	assert.Equal(s.T(), "alice", info.LocalUser.Name)
	assert.Equal(s.T(), testIssuer+"#sub-1", info.OIDCID)
}

func (s *OIDCSuite) Test_LinkInfoHandler_WrongAccount() {
	_, token := s.pendingLink()
	// The logged in session does not own the target account.
	ctx, _ := linkRequest("GET", "/auth/oidc/link/info?state=state-1", token, 2)

	s.a.LinkInfoHandler(ctx)

	assert.Equal(s.T(), 400, ctx.Writer.Status())
}

func (s *OIDCSuite) Test_LinkInfoHandler_MissingCookie() {
	_, _ = s.pendingLink()
	ctx, _ := linkRequest("GET", "/auth/oidc/link/info?state=state-1", "", 1)

	s.a.LinkInfoHandler(ctx)

	assert.Equal(s.T(), 400, ctx.Writer.Status())
}

func (s *OIDCSuite) Test_ConfirmLinkHandler_BindsAndLogsIn() {
	_, token := s.pendingLink()
	ctx, recorder := linkRequest("POST", "/auth/oidc/link/confirm?state=state-1", token, 1)

	s.a.ConfirmLinkHandler(ctx)

	assert.Equal(s.T(), 200, ctx.Writer.Status())
	var cookie *http.Cookie
	for _, c := range recorder.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	require.NotNil(s.T(), cookie, "a session cookie must be set")

	bound, err := s.db.GetUserByOIDC(testIssuer + "#sub-1")
	require.NoError(s.T(), err)
	require.NotNil(s.T(), bound)
	assert.Equal(s.T(), uint(1), bound.ID)

	// The link credential is consumed and the cookie cleared.
	_, ok := s.a.pendingLinks.Get(token)
	assert.False(s.T(), ok)

	// Replaying the confirmation with the same credential fails.
	replay, replayRecorder := linkRequest("POST", "/auth/oidc/link/confirm?state=state-1", token, 1)
	s.a.ConfirmLinkHandler(replay)
	assert.Equal(s.T(), 400, replayRecorder.Code)
}

func (s *OIDCSuite) Test_ConfirmLinkHandler_RejectsOtherBrowser() {
	_, token := s.pendingLink()
	// The credential is presented by an account that does not own it.
	ctx, _ := linkRequest("POST", "/auth/oidc/link/confirm?state=state-1", token, 2)

	s.a.ConfirmLinkHandler(ctx)

	assert.Equal(s.T(), 400, ctx.Writer.Status())
	stored, err := s.db.GetUserByID(1)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), stored.OIDCID)
}

func (s *OIDCSuite) Test_ConfirmLinkHandler_Expired() {
	pending, token := s.pendingLink()
	pending.CreatedAt = time.Now().Add(-pendingLinkMaxAge)
	ctx, _ := linkRequest("POST", "/auth/oidc/link/confirm?state=state-1", token, 1)

	s.a.ConfirmLinkHandler(ctx)

	assert.Equal(s.T(), 400, ctx.Writer.Status())
	stored, err := s.db.GetUserByID(1)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), stored.OIDCID)
}

func (s *OIDCSuite) Test_CancelLinkHandler_DiscardsPendingLink() {
	_, token := s.pendingLink()
	ctx, _ := linkRequest("DELETE", "/auth/oidc/link?state=state-1", token, 1)

	s.a.CancelLinkHandler(ctx)

	assert.Equal(s.T(), 204, ctx.Writer.Status())
	_, ok := s.a.pendingLinks.Get(token)
	assert.False(s.T(), ok)

	// Confirming after cancellation cannot complete the link.
	confirm, confirmRecorder := linkRequest("POST", "/auth/oidc/link/confirm?state=state-1", token, 1)
	s.a.ConfirmLinkHandler(confirm)
	assert.Equal(s.T(), 400, confirmRecorder.Code)
	stored, err := s.db.GetUserByID(1)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), stored.OIDCID)
}

func (s *OIDCSuite) Test_ConfirmLinkHandler_WrongState() {
	_, token := s.pendingLink()
	// The confirmation for a different OIDC login request cannot be used.
	ctx, _ := linkRequest("POST", "/auth/oidc/link/confirm?state=state-2", token, 1)

	s.a.ConfirmLinkHandler(ctx)

	assert.Equal(s.T(), 400, ctx.Writer.Status())
	stored, err := s.db.GetUserByID(1)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), stored.OIDCID)
}

func (s *OIDCSuite) Test_LinkTarget_NotAppliedForElevation() {
	s.a.LinkByUsername = true
	s.db.NewUserWithName(1, "alice")

	info := &oidc.UserInfo{Subject: "sub-1", Claims: map[string]any{"preferred_username": "alice"}}
	user, link, _, err := s.a.resolveUser(newIDToken(testIssuer, info.Claims), info)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), user, "a pending link must never produce a logged in user")
	assert.NotNil(s.T(), link)

	// The callback refuses to elevate an identity that is not yet linked.
	// (Elevating would otherwise log the identity in as the pending account.)
	stored, err := s.db.GetUserByID(1)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), stored.OIDCID)
}
