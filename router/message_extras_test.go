package router

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/gotify/server/v3/config"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	extrasRouterAppToken    = "router-app-token-412-secret"
	extrasRouterClientToken = "router-client-token-412-secret"
)

// TestMessageExtrasQueryAndStream is a full-stack check of the non-JSON extras
// support: a legacy agent posts structured extras via the URL query string with
// the application token in the same query; the HTTP response and the
// WebSocket stream both carry the decoded nested extras.
func TestMessageExtrasQueryAndStream(t *testing.T) {
	mode.Set(mode.TestDev)
	db := testdb.NewDB(t)
	defer db.Close()
	owner := db.User(4)
	owner.NewAppWithToken(7, extrasRouterAppToken)
	owner.NewClientWithToken(1, extrasRouterClientToken)

	g, closable := Create(db.GormDatabase,
		&model.VersionInfo{Version: "test"},
		&config.Configuration{
			LocalAuthEnabled: true,
			Server: config.Server{
				Stream: config.Stream{PingPeriodSeconds: 60},
			},
		})
	defer closable()
	server := httptest.NewServer(g)
	defer server.Close()

	wsURL := strings.Replace(server.URL, "http://", "ws://", 1) +
		"/stream?token=" + url.QueryEscape(extrasRouterClientToken)
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer ws.Close()
	// Let the server register the connection before posting.
	time.Sleep(200 * time.Millisecond)

	clickURL := "https://monitor.example.com/alert/9?sev=critical&host=db-1"
	query := url.Values{}
	query.Set("token", extrasRouterAppToken)
	query.Set("message", "disk full on db-1")
	query.Set("title", "Disk alert")
	query.Set("priority", "9")
	query.Set("client::notification.click.url", clickURL)
	query.Set("client::display.contentType", "text/markdown")
	postURL := server.URL + "/message?" + query.Encode()

	req, err := http.NewRequest(http.MethodPost, postURL, nil)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)

	var created model.MessageExternal
	require.NoError(t, json.NewDecoder(res.Body).Decode(&created))
	wantExtras := map[string]any{
		"client::notification": map[string]any{
			"click": map[string]any{"url": clickURL},
		},
		"client::display": map[string]any{"contentType": "text/markdown"},
	}
	assert.Equal(t, wantExtras, created.Extras)

	// The stream push delivers the same structured extras to the client.
	require.NoError(t, ws.SetReadDeadline(time.Now().Add(10*time.Second)))
	var pushed model.MessageExternal
	require.NoError(t, ws.ReadJSON(&pushed))
	assert.Equal(t, wantExtras, pushed.Extras)
	assert.Equal(t, uint(7), pushed.ApplicationID)

	stored, err := db.GetMessagesByApplication(7)
	require.NoError(t, err)
	require.Len(t, stored, 1)
}

// TestMessageExtrasMaliciousDuplicatesRejectedEndToEnd verifies that malicious
// repeated extras parameters are rejected with 400, the error body never
// echoes the token, no message reaches the database and the WebSocket stream
// receives nothing.
func TestMessageExtrasMaliciousDuplicatesRejectedEndToEnd(t *testing.T) {
	mode.Set(mode.TestDev)
	db := testdb.NewDB(t)
	defer db.Close()
	owner := db.User(4)
	owner.NewAppWithToken(7, extrasRouterAppToken)
	owner.NewClientWithToken(1, extrasRouterClientToken)

	g, closable := Create(db.GormDatabase,
		&model.VersionInfo{Version: "test"},
		&config.Configuration{
			LocalAuthEnabled: true,
			Server: config.Server{
				Stream: config.Stream{PingPeriodSeconds: 60},
			},
		})
	defer closable()
	server := httptest.NewServer(g)
	defer server.Close()

	wsURL := strings.Replace(server.URL, "http://", "ws://", 1) +
		"/stream?token=" + url.QueryEscape(extrasRouterClientToken)
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer ws.Close()
	time.Sleep(200 * time.Millisecond)

	// Malicious parameter pollution: the same nested click path twice with
	// different values, plus a duplicated message field.
	rawQuery := "token=" + url.QueryEscape(extrasRouterAppToken) +
		"&message=legitimate" +
		"&message=attacker" +
		"&client::notification.click.url=" + url.QueryEscape("https://legit.example/") +
		"&client::notification.click.url=" + url.QueryEscape("https://evil.example/")
	req, err := http.NewRequest(http.MethodPost, server.URL+"/message?"+rawQuery, nil)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusBadRequest, res.StatusCode)

	var errResp model.Error
	require.NoError(t, json.NewDecoder(res.Body).Decode(&errResp))
	assert.Equal(t, 400, errResp.ErrorCode)
	assert.Contains(t, errResp.ErrorDescription, `parameter "message"`)
	assert.NotContains(t, errResp.ErrorDescription, extrasRouterAppToken)

	// The token must not appear anywhere in the raw error response either.
	// (Body already consumed by the decoder; re-check via a second request.)
	rawQuery2 := "token=" + url.QueryEscape(extrasRouterAppToken) +
		"&message=ok" +
		"&client::notification.click.url=https://a.example" +
		"&client::notification.click.url=https://b.example"
	req2, err := http.NewRequest(http.MethodPost, server.URL+"/message?"+rawQuery2, nil)
	require.NoError(t, err)
	res2, err := http.DefaultClient.Do(req2)
	require.NoError(t, err)
	defer res2.Body.Close()
	require.Equal(t, http.StatusBadRequest, res2.StatusCode)
	buf := make([]byte, 4096)
	n, _ := res2.Body.Read(buf)
	bodyText := string(buf[:n])
	assert.NotContains(t, bodyText, extrasRouterAppToken)
	assert.Contains(t, bodyText, "duplicate assignment")

	// No message was persisted and the stream stayed silent: the next read
	// must time out instead of delivering a frame.
	msgs, err := db.GetMessagesByApplication(7)
	require.NoError(t, err)
	assert.Empty(t, msgs)

	require.NoError(t, ws.SetReadDeadline(time.Now().Add(1500*time.Millisecond)))
	var pushed model.MessageExternal
	readErr := ws.ReadJSON(&pushed)
	require.Error(t, readErr)
	var netErr net.Error
	require.True(t, errors.As(readErr, &netErr) && netErr.Timeout(),
		"expected a read timeout with no pushed message, got %v", readErr)
}
