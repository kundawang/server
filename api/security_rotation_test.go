package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTokenLifecycleEndToEnd verifies the token storage guarantees end to end:
// freshly issued tokens work, the value persisted in the database cannot be
// used to authenticate, legacy tokens keep working until rotated, rotation
// immediately invalidates the old token, and revocation works — for both
// application and client tokens.
func TestTokenLifecycleEndToEnd(t *testing.T) {
	mode.Set(mode.TestDev)
	db := testdb.NewDB(t)
	defer db.Close()

	user := db.User(5)
	user.ElevatedClientWithToken(1, "managementtoken")
	db.User(6).ElevatedClientWithToken(2, "othermanagementtoken")

	var notifiedMu sync.Mutex
	var notifiedTokens []string
	notifyDeleted := func(_ uint, token string) {
		notifiedMu.Lock()
		defer notifiedMu.Unlock()
		notifiedTokens = append(notifiedTokens, token)
	}

	authMw := &auth.Auth{DB: db, LocalAuthEnabled: true, CrossOrigin: http.NewCrossOriginProtection()}
	clientAPI := &ClientAPI{DB: db, NotifyDeleted: notifyDeleted}
	appAPI := &ApplicationAPI{DB: db}

	g := gin.New()
	ok := func(ctx *gin.Context) { ctx.Status(200) }
	clientAuth := g.Group("", authMw.RequireClient)
	clientAuth.POST("/application", appAPI.CreateApplication)
	clientAuth.GET("/application", appAPI.GetApplications)
	clientAuth.POST("/client", clientAPI.CreateClient)
	clientAuth.GET("/client", clientAPI.GetClients)
	elevated := g.Group("", authMw.RequireElevatedClient)
	elevated.PUT("/application/:id/security", appAPI.UpdateApplicationSecurity)
	elevated.PUT("/client/:id/security", clientAPI.UpdateClientSecurity)
	elevated.DELETE("/client/:id", clientAPI.DeleteClient)
	g.GET("/probe/client", authMw.RequireClient, ok)
	g.POST("/probe/application", authMw.RequireApplicationToken, ok)

	do := func(method, path, token, body string) *httptest.ResponseRecorder {
		var reader *strings.Reader
		if body == "" {
			reader = strings.NewReader("")
		} else {
			reader = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, reader)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("X-Gotify-Key", token)
		}
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, req)
		return rec
	}
	snapshot := func(table string, id uint) string {
		var token string
		require.NoError(t, db.DB.Raw(fmt.Sprintf("SELECT token FROM %s WHERE id = ?", table), id).Scan(&token).Error)
		require.NotEmpty(t, token)
		return token
	}
	probeClient := func(token string) int { return do("GET", "/probe/client", token, "").Code }
	probeApp := func(token string) int { return do("POST", "/probe/application", token, "").Code }

	// --- client token: creation returns the token once, the database snapshot must not authenticate ---
	rec := do("POST", "/client", "managementtoken", `{"name":"phone"}`)
	require.Equal(t, 200, rec.Code)
	var createdClient model.Client
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &createdClient))
	clientToken := createdClient.Token
	require.NotEmpty(t, clientToken)

	storedClientToken := snapshot("clients", createdClient.ID)
	assert.NotEqual(t, clientToken, storedClientToken, "database must not store the issued token")
	assert.True(t, strings.HasPrefix(storedClientToken, "gtfyc."), "stored client verification material should use the new format, got %q", storedClientToken)

	assert.Equal(t, 200, probeClient(clientToken), "the issued client token must authenticate")
	assert.Equal(t, 401, probeClient(storedClientToken), "the stored client value must not authenticate")

	// --- application token: same guarantees ---
	rec = do("POST", "/application", "managementtoken", `{"name":"backup"}`)
	require.Equal(t, 200, rec.Code)
	var createdApp model.Application
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &createdApp))
	appToken := createdApp.Token
	require.NotEmpty(t, appToken)

	storedAppToken := snapshot("applications", createdApp.ID)
	assert.NotEqual(t, appToken, storedAppToken, "database must not store the issued token")
	assert.True(t, strings.HasPrefix(storedAppToken, "gtfya."), "stored application verification material should use the new format, got %q", storedAppToken)

	assert.Equal(t, 200, probeApp(appToken), "the issued application token must authenticate")
	assert.Equal(t, 401, probeApp(storedAppToken), "the stored application value must not authenticate")

	// --- lists must not echo tokens or verification material ---
	rec = do("GET", "/client", "managementtoken", "")
	require.Equal(t, 200, rec.Code)
	assert.NotContains(t, rec.Body.String(), clientToken)
	assert.NotContains(t, rec.Body.String(), storedClientToken)
	assert.NotContains(t, rec.Body.String(), "managementtoken")
	rec = do("GET", "/application", "managementtoken", "")
	require.Equal(t, 200, rec.Code)
	assert.NotContains(t, rec.Body.String(), appToken)
	assert.NotContains(t, rec.Body.String(), storedAppToken)

	// --- legacy (pre-rotation, plaintext) tokens keep working ---
	user.ClientWithToken(10, "legacyleft")
	require.NoError(t, db.CreateApplication(&model.Application{Token: "legacyapptoken", Name: "legacy", UserID: 5}))
	assert.Equal(t, 200, probeClient("legacyleft"), "legacy client tokens must keep working until rotated")
	assert.Equal(t, 200, probeApp("legacyapptoken"), "legacy application tokens must keep working until rotated")

	// --- client token rotation: new format, old token immediately invalid ---
	rec = do("PUT", fmt.Sprintf("/client/%d/security", createdClient.ID), "managementtoken", `{"regenerateToken":true}`)
	require.Equal(t, 200, rec.Code)
	var clientRotation model.SecurityUpdateActionResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &clientRotation))
	require.NotNil(t, clientRotation.RegenerateToken)
	rotatedClientToken := clientRotation.RegenerateToken.Token

	rotatedStoredClientToken := snapshot("clients", createdClient.ID)
	assert.NotEqual(t, rotatedClientToken, rotatedStoredClientToken)
	assert.NotEqual(t, storedClientToken, rotatedStoredClientToken)
	assert.True(t, strings.HasPrefix(rotatedStoredClientToken, "gtfyc."))

	assert.Equal(t, 401, probeClient(clientToken), "the old client token must be invalid immediately after rotation")
	assert.Equal(t, 401, probeClient(storedClientToken), "the old stored client value must stay unusable")
	assert.Equal(t, 200, probeClient(rotatedClientToken), "the rotated client token must authenticate")

	notifiedMu.Lock()
	assert.Contains(t, notifiedTokens, storedClientToken, "sessions using the old token must be dropped on rotation")
	notifiedMu.Unlock()

	// --- concurrent authentication stays consistent after rotation ---
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			assert.Equal(t, 200, probeClient(rotatedClientToken))
		}()
		go func() {
			defer wg.Done()
			assert.Equal(t, 401, probeClient(clientToken))
		}()
	}
	wg.Wait()

	// --- application token rotation: new format, old token immediately invalid ---
	rec = do("PUT", fmt.Sprintf("/application/%d/security", createdApp.ID), "managementtoken", `{"regenerateToken":true}`)
	require.Equal(t, 200, rec.Code)
	var appRotation model.SecurityUpdateActionResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &appRotation))
	require.NotNil(t, appRotation.RegenerateToken)
	rotatedAppToken := appRotation.RegenerateToken.Token

	rotatedStoredAppToken := snapshot("applications", createdApp.ID)
	assert.NotEqual(t, rotatedAppToken, rotatedStoredAppToken)
	assert.NotEqual(t, storedAppToken, rotatedStoredAppToken)
	assert.True(t, strings.HasPrefix(rotatedStoredAppToken, "gtfya."))

	assert.Equal(t, 401, probeApp(appToken), "the old application token must be invalid immediately after rotation")
	assert.Equal(t, 401, probeApp(storedAppToken), "the old stored application value must stay unusable")
	assert.Equal(t, 200, probeApp(rotatedAppToken), "the rotated application token must authenticate")

	// --- permission boundaries: other users cannot rotate or revoke ---
	rec = do("PUT", fmt.Sprintf("/client/%d/security", createdClient.ID), "othermanagementtoken", `{"regenerateToken":true}`)
	assert.Equal(t, 404, rec.Code)
	rec = do("PUT", fmt.Sprintf("/application/%d/security", createdApp.ID), "othermanagementtoken", `{"regenerateToken":true}`)
	assert.Equal(t, 404, rec.Code)
	rec = do("DELETE", fmt.Sprintf("/client/%d", createdClient.ID), "othermanagementtoken", "")
	assert.Equal(t, 404, rec.Code)
	assert.Equal(t, 200, probeClient(rotatedClientToken), "failed rotation attempts must not change the token")
	assert.Equal(t, 200, probeApp(rotatedAppToken), "failed rotation attempts must not change the token")

	// --- application/client boundary: tokens are not interchangeable ---
	assert.Equal(t, 401, probeClient(rotatedAppToken))
	assert.Equal(t, 401, probeApp(rotatedClientToken))

	// --- revocation: deleted clients are immediately invalid ---
	rec = do("DELETE", fmt.Sprintf("/client/%d", createdClient.ID), "managementtoken", "")
	require.Equal(t, 200, rec.Code)
	assert.Equal(t, 401, probeClient(rotatedClientToken), "a revoked client token must not authenticate")
	notifiedMu.Lock()
	assert.Contains(t, notifiedTokens, rotatedStoredClientToken, "sessions using the revoked token must be dropped")
	notifiedMu.Unlock()
}
