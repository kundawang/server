package router

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gotify/server/v3/config"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPluginResetRoutes exercises the new reset endpoints through the full
// gin router including authentication middleware and the generated error
// responses. It covers unauthenticated access, owner scope isolation and the
// admin two-phase preview/confirm flow over HTTP.
func TestPluginResetRoutes(t *testing.T) {
	mode.Set(mode.TestDev)
	db := testdb.NewDBWithDefaultUser(t)

	g, closable := Create(
		db.GormDatabase,
		&model.VersionInfo{Version: "test", Commit: "test", BuildDate: "test"},
		&config.Configuration{
			Server:           config.Server{MaxBodyBytes: 1024},
			PassStrength:     5,
			LocalAuthEnabled: true,
		},
	)
	server := httptest.NewServer(g)
	t.Cleanup(func() {
		server.Close()
		closable()
		db.Close()
	})

	const modulePath = "legacy.example.com/http-reset"

	// The default user created by NewDBWithDefaultUser is admin "admin"/"pw"
	// with id 1. Seed their stale plugin data.
	require.NoError(t, db.CreateApplication(&model.Application{
		ID: 5001, UserID: 1, Token: "http-reset-app-token", Name: "HTTP Legacy App", Internal: true,
	}))
	require.NoError(t, db.CreateMessage(&model.Message{
		ID: 6001, ApplicationID: 5001, Title: "old notification", Message: "history",
	}))
	require.NoError(t, db.CreatePluginConf(&model.PluginConf{
		ID:            7001,
		UserID:        1,
		ModulePath:    modulePath,
		Token:         "http-reset-plugin-token",
		ApplicationID: 5001,
		Config:        []byte("api_key: HTTP-OLD-SECRET\n"),
	}))

	// A regular (non admin) user with a client token.
	db.NewUser(2)
	require.NoError(t, db.CreateClient(&model.Client{
		ID: 8001, UserID: 2, Token: "regular-reset-client-token", Name: "regular",
	}))

	do := func(method, target, clientToken string, basicAuth *[2]string, payload string) (int, map[string]any, string) {
		var reader io.Reader
		if payload != "" {
			reader = strings.NewReader(payload)
		}
		req, err := http.NewRequest(method, server.URL+target, reader)
		require.NoError(t, err)
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if clientToken != "" {
			req.Header.Set("X-Gotify-Key", clientToken)
		}
		if basicAuth != nil {
			req.SetBasicAuth(basicAuth[0], basicAuth[1])
		}
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		parsed := map[string]any{}
		_ = json.Unmarshal(raw, &parsed)
		return res.StatusCode, parsed, string(raw)
	}

	adminBasic := &[2]string{"admin", "pw"}

	// Unauthenticated preview is rejected.
	code, _, _ := do(http.MethodGet, "/plugin/reset/preview?modulePath="+modulePath, "", nil, "")
	assert.Equal(t, http.StatusUnauthorized, code)

	// A regular user cannot see the admin's stale configuration (404 rather
	// than leaking existence).
	code, _, body := do(http.MethodGet, "/plugin/reset/preview?modulePath="+modulePath, "regular-reset-client-token", nil, "")
	assert.Equal(t, http.StatusNotFound, code, body)

	// The same regular user cannot confirm a reset of the admin's data.
	code, _, body = do(http.MethodPost, "/plugin/reset", "regular-reset-client-token", nil,
		`{"modulePath":"`+modulePath+`","confirm":true}`)
	assert.Equal(t, http.StatusNotFound, code, body)
	conf, err := db.GetPluginConfByID(7001)
	require.NoError(t, err)
	assert.NotNil(t, conf, "owner-scope isolation must keep admin data for regular user")

	// Admin preview over basic auth reports the missing plugin and impact.
	code, preview, body := do(http.MethodGet, "/plugin/reset/preview?modulePath="+modulePath, "", adminBasic, "")
	assert.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, modulePath, preview["modulePath"])
	assert.Equal(t, false, preview["loaded"])
	assert.Equal(t, "admin", preview["scope"])
	assert.Equal(t, float64(1), preview["totalConfs"])
	assert.Equal(t, float64(1), preview["totalApplications"])
	assert.Equal(t, float64(1), preview["totalMessages"])
	targets, ok := preview["targets"].([]any)
	require.True(t, ok)
	require.Len(t, targets, 1)
	target := targets[0].(map[string]any)
	assert.Equal(t, float64(7001), target["pluginConfId"])
	assert.Equal(t, false, target["instanceLoaded"])
	appInfo := target["application"].(map[string]any)
	assert.Equal(t, float64(5001), appInfo["id"])
	assert.Equal(t, float64(1), appInfo["messageCount"])
	assert.NotContains(t, body, "HTTP-OLD-SECRET", "preview must not leak config secrets")

	// Submit without explicit confirmation is a 400 and changes nothing.
	code, _, body = do(http.MethodPost, "/plugin/reset", "", adminBasic,
		`{"modulePath":"`+modulePath+`"}`)
	assert.Equal(t, http.StatusBadRequest, code, body)
	conf, err = db.GetPluginConfByID(7001)
	require.NoError(t, err)
	assert.NotNil(t, conf)

	// A wrong module path in the confirmation is also rejected by scope.
	code, _, _ = do(http.MethodPost, "/plugin/reset", "", adminBasic,
		`{"modulePath":"other/path","confirm":true}`)
	assert.Equal(t, http.StatusNotFound, code)

	// Explicit confirmed reset succeeds and reports verifiable counts.
	code, result, body := do(http.MethodPost, "/plugin/reset", "", adminBasic,
		`{"modulePath":"`+modulePath+`","confirm":true}`)
	assert.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, float64(1), result["deletedConfs"])
	assert.Equal(t, float64(1), result["deletedApplications"])
	assert.Equal(t, float64(1), result["deletedMessages"])
	assert.Equal(t, true, result["verified"])

	// The config, the application and its historical message are all gone.
	conf, err = db.GetPluginConfByID(7001)
	require.NoError(t, err)
	assert.Nil(t, conf)
	app, err := db.GetApplicationByID(5001)
	require.NoError(t, err)
	assert.Nil(t, app)
	msg, err := db.GetMessageByID(6001)
	require.NoError(t, err)
	assert.Nil(t, msg)

	// A subsequent preview is 404.
	code, _, _ = do(http.MethodGet, "/plugin/reset/preview?modulePath="+modulePath, "", adminBasic, "")
	assert.Equal(t, http.StatusNotFound, code)

	// The existing per-id plugin routes still coexist with the static
	// /plugin/reset route tree (no gin route conflict). The manager has no
	// plugin instances, so the unknown id yields the handler's 404 rather
	// than the router's no-route response.
	code, _, body = do(http.MethodGet, "/plugin/9999/config", "", adminBasic, "")
	assert.Equal(t, http.StatusNotFound, code, body)
	assert.Contains(t, body, "unknown plugin")
}
