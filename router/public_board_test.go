package router

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

// boardHarness wires the real router (all middleware, auth, stream hub and
// database) behind an httptest server for public-board scenario tests.
type boardHarness struct {
	t        *testing.T
	db       *testdb.Database
	server   *httptest.Server
	closable func()
	http     *http.Client
	base     string
}

func newBoardHarness(t *testing.T) *boardHarness {
	t.Helper()
	mode.Set(mode.TestDev)
	db := testdb.NewDBWithDefaultUser(t)
	g, closable := Create(
		db.GormDatabase,
		&model.VersionInfo{Version: "board-test", Commit: "test", BuildDate: "2026-01-01"},
		&config.Configuration{
			Server: config.Server{
				MaxBodyBytes: 1 << 20,
				Stream:       config.Stream{PingPeriodSeconds: 30},
			},
			PassStrength:      5,
			LocalAuthEnabled:  true,
			UploadedImagesDir: t.TempDir(),
		},
	)
	srv := httptest.NewServer(g)
	h := &boardHarness{
		t:        t,
		db:       db,
		server:   srv,
		closable: closable,
		http:     &http.Client{Timeout: 15 * time.Second},
		base:     srv.URL,
	}
	t.Cleanup(func() {
		srv.Close()
		closable()
		db.Close()
	})
	return h
}

func (h *boardHarness) request(method, path string, body any, basicAuth *[2]string, headers map[string]string) (int, http.Header, []byte) {
	h.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(h.t, err)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, h.base+path, reader)
	require.NoError(h.t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if basicAuth != nil {
		req.SetBasicAuth(basicAuth[0], basicAuth[1])
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	res, err := h.http.Do(req)
	require.NoError(h.t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	require.NoError(h.t, err)
	return res.StatusCode, res.Header, data
}

func (h *boardHarness) createApp(name string) *model.Application {
	h.t.Helper()
	code, _, data := h.request(http.MethodPost, "/application",
		map[string]any{"name": name, "description": "desc of " + name}, &[2]string{"admin", "pw"}, nil)
	require.Equal(h.t, http.StatusOK, code, "create app %s: %s", name, data)
	app := new(model.Application)
	require.NoError(h.t, json.Unmarshal(data, app))
	require.NotZero(h.t, app.ID)
	require.NotEmpty(h.t, app.Token)
	return app
}

func (h *boardHarness) postMessage(appToken string, payload map[string]any) *model.MessageExternal {
	h.t.Helper()
	code, _, data := h.request(http.MethodPost, "/message", payload, nil,
		map[string]string{"X-Gotify-Key": appToken})
	require.Equal(h.t, http.StatusOK, code, "post message: %s", data)
	msg := new(model.MessageExternal)
	require.NoError(h.t, json.Unmarshal(data, msg))
	return msg
}

func (h *boardHarness) publishBoard(appID uint) *model.PublicBoardStatus {
	h.t.Helper()
	code, _, data := h.request(http.MethodPost, fmt.Sprintf("/application/%d/board/publish", appID),
		map[string]any{}, &[2]string{"admin", "pw"}, nil)
	require.Equal(h.t, http.StatusOK, code, "publish: %s", data)
	status := new(model.PublicBoardStatus)
	require.NoError(h.t, json.Unmarshal(data, status))
	return status
}

func (h *boardHarness) boardMessages(token, query string) *model.PublicPagedMessages {
	h.t.Helper()
	path := "/board/" + token + "/messages"
	if query != "" {
		path += "?" + query
	}
	code, _, data := h.request(http.MethodGet, path, nil, nil, nil)
	require.Equal(h.t, http.StatusOK, code, "board messages: %s", data)
	page := new(model.PublicPagedMessages)
	require.NoError(h.t, json.Unmarshal(data, page))
	return page
}

// boardWS is a minimal asynchronous WebSocket reader for board streams.
type boardWS struct {
	conn   *websocket.Conn
	frames chan []byte
	errs   chan error
	closed chan struct{}
}

func dialBoardWS(t *testing.T, base, token string) *boardWS {
	t.Helper()
	wsURL := strings.Replace(base, "http://", "ws://", 1) + "/board/" + token + "/stream"
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err, "dial board ws %s (resp=%v)", wsURL, resp)
	w := &boardWS{
		conn:   conn,
		frames: make(chan []byte, 16),
		errs:   make(chan error, 1),
		closed: make(chan struct{}),
	}
	go func() {
		for {
			_, data, readErr := conn.ReadMessage()
			if readErr != nil {
				w.errs <- readErr
				close(w.closed)
				return
			}
			select {
			case w.frames <- data:
			default:
			}
		}
	}()
	return w
}

func (w *boardWS) waitFrame(t *testing.T, timeout time.Duration) []byte {
	t.Helper()
	select {
	case frame := <-w.frames:
		return frame
	case err := <-w.errs:
		t.Fatalf("board websocket closed before frame: %v", err)
	case <-time.After(timeout):
		t.Fatal("timed out waiting for board websocket frame")
	}
	return nil
}

func (w *boardWS) expectClosed(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-w.closed:
	case <-time.After(timeout):
		t.Fatal("expected board websocket to be closed after board invalidation")
	}
}

func (w *boardWS) expectNoFrame(t *testing.T, wait time.Duration) {
	t.Helper()
	select {
	case frame := <-w.frames:
		t.Fatalf("unexpected board frame: %s", frame)
	case err := <-w.errs:
		t.Fatalf("board websocket errored unexpectedly: %v", err)
	case <-time.After(wait):
	}
}

func (w *boardWS) close() {
	_ = w.conn.Close()
}

// TestPublicBoardScenario verifies the full duty-room requirement with two
// applications, an anonymous visitor and live connections before/after token
// rotation and revocation:
//   - only the published app's messages are visible, sanitized of extras;
//   - the private app, management API and foreign users stay inaccessible;
//   - cache headers forbid storing anonymous board responses;
//   - rotation invalidates the old link and closes the old stream immediately;
//   - revocation does the same and re-publication issues a fresh board.
func TestPublicBoardScenario(t *testing.T) {
	h := newBoardHarness(t)
	owner := &[2]string{"admin", "pw"}

	// --- Two applications: A will publish a board, B stays private. --------
	appA := h.createApp("Duty Room Alerts")
	appB := h.createApp("Private Backend")

	sensitiveExtras := map[string]any{
		"secret::token": "ghp_SENSITIVE_TOKEN_123456",
		"ops::detail":   map[string]any{"password": "hunter2", "host": "10.0.0.9"},
	}
	h.postMessage(appA.Token, map[string]any{
		"title": "disk pressure", "message": "data volume at **85%**", "priority": 3,
		"extras": sensitiveExtras,
	})
	h.postMessage(appA.Token, map[string]any{
		"title": "all clear", "message": "backup finished", "priority": 0,
	})
	h.postMessage(appB.Token, map[string]any{
		"title": "B internal outage", "message": "private B message body", "priority": 4,
		"extras": map[string]any{"b::secret": "B_TOP_SECRET_VALUE"},
	})

	// --- Owner explicitly publishes the read-only board for app A. ----------
	board := h.publishBoard(appA.ID)
	require.True(t, board.Published)
	require.True(t, strings.HasPrefix(board.Token, "pb_"), "board token must be a random capability: %q", board.Token)
	require.Equal(t, "/board/"+board.Token, board.URL)
	require.Equal(t, "/board/"+board.Token+"/messages", board.MessagesURL)
	require.Equal(t, "/board/"+board.Token+"/stream", board.StreamURL)
	oldToken := board.Token

	// Publishing again is idempotent and does not rotate the address.
	again := h.publishBoard(appA.ID)
	assert.Equal(t, oldToken, again.Token)

	// --- Anonymous visitor reads history and metadata. ---------------------
	code, headers, raw := h.request(http.MethodGet, "/board/"+oldToken+"/messages", nil, nil, nil)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "no-store", headers.Get("Cache-Control"), "history must be non-cacheable")
	body := string(raw)
	assert.NotContains(t, body, "extras", "public response must not serialize extras")
	assert.NotContains(t, body, "SENSITIVE_TOKEN", "sensitive extra value must not leak")
	assert.NotContains(t, body, "hunter2", "nested sensitive extra must not leak")
	assert.NotContains(t, body, "B_TOP_SECRET_VALUE", "other application data must not leak")
	assert.NotContains(t, body, "B internal outage", "private app message must not appear")

	page := new(model.PublicPagedMessages)
	require.NoError(t, json.Unmarshal(raw, page))
	require.Len(t, page.Messages, 2)
	assert.Equal(t, "all clear", page.Messages[0].Title, "newest first")
	assert.Equal(t, "disk pressure", page.Messages[1].Title)
	assert.Equal(t, appA.ID, page.Messages[0].ApplicationID)
	for _, msg := range page.Messages {
		assert.Empty(t, msg.Date.IsZero())
	}

	code, headers, infoRaw := h.request(http.MethodGet, "/board/"+oldToken+"/info", nil, nil, nil)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "no-store", headers.Get("Cache-Control"))
	var info model.PublicBoardInfo
	require.NoError(t, json.Unmarshal(infoRaw, &info))
	assert.Equal(t, "Duty Room Alerts", info.Name)
	assert.Contains(t, info.Image, "/static/defaultapp.png")
	assert.NotContains(t, string(infoRaw), oldToken, "metadata must not echo the capability token")

	code, headers, htmlRaw := h.request(http.MethodGet, "/board/"+oldToken, nil, nil, nil)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "no-store", headers.Get("Cache-Control"))
	assert.Contains(t, headers.Get("Content-Type"), "text/html")
	assert.Contains(t, string(htmlRaw), "公开告警看板")
	assert.NotContains(t, string(htmlRaw), oldToken, "static page must not embed the token")

	// Unknown / guessed tokens are uniformly 404 (no enumeration oracle).
	for _, path := range []string{
		"/board/pb_does_not_exist/messages",
		"/board/pb_does_not_exist/info",
		"/board/pb_does_not_exist",
		"/board/",
	} {
		code, _, _ := h.request(http.MethodGet, path, nil, nil, nil)
		assert.Equal(t, http.StatusNotFound, code, "path %s", path)
	}

	// App B never published a board: no token exists for it.
	code, _, _ = h.request(http.MethodGet, "/board/pb_"+strings.Repeat("b", 40)+"/messages", nil, nil, nil)
	assert.Equal(t, http.StatusNotFound, code)

	// --- Permission matrix for an anonymous visitor. ------------------------
	code, _, _ = h.request(http.MethodGet, "/application", nil, nil, nil)
	assert.Equal(t, http.StatusUnauthorized, code, "anonymous must not list applications")

	code, _, _ = h.request(http.MethodGet, "/message", nil, nil, nil)
	assert.Equal(t, http.StatusUnauthorized, code, "anonymous must not list messages")

	code, _, _ = h.request(http.MethodGet, fmt.Sprintf("/application/%d/board", appA.ID), nil, nil, nil)
	assert.Equal(t, http.StatusUnauthorized, code, "board status requires owner auth")

	code, _, _ = h.request(http.MethodPost, fmt.Sprintf("/application/%d/board/rotate", appA.ID),
		map[string]any{}, nil, nil)
	assert.Equal(t, http.StatusUnauthorized, code, "anonymous cannot rotate")

	code, _, _ = h.request(http.MethodDelete, fmt.Sprintf("/application/%d/board", appA.ID), nil, nil, nil)
	assert.Equal(t, http.StatusUnauthorized, code, "anonymous cannot revoke")

	// The board capability is not an application/client token: presenting it
	// as X-Gotify-Key must not authenticate any management or send endpoint.
	code, _, _ = h.request(http.MethodGet, "/application", nil, nil,
		map[string]string{"X-Gotify-Key": oldToken})
	assert.Equal(t, http.StatusUnauthorized, code, "board token must not work as client/app token on /application")

	code, _, _ = h.request(http.MethodPost, "/message",
		map[string]any{"appid": appA.ID, "message": "forged with board token"}, nil,
		map[string]string{"X-Gotify-Key": oldToken})
	assert.Equal(t, http.StatusUnauthorized, code, "board token must not send messages")

	// A different authenticated user is not the owner and gets 404 on the
	// board management endpoints (existence hidden, like app endpoints).
	code, _, userRaw := h.request(http.MethodPost, "/user",
		map[string]any{"name": "other", "pass": "secret"}, owner, nil)
	require.Equal(t, http.StatusOK, code, string(userRaw))
	other := &[2]string{"other", "secret"}
	code, _, _ = h.request(http.MethodGet, fmt.Sprintf("/application/%d/board", appA.ID), nil, other, nil)
	assert.Equal(t, http.StatusNotFound, code, "foreign user cannot read board status")
	code, _, _ = h.request(http.MethodPost, fmt.Sprintf("/application/%d/board/rotate", appA.ID),
		map[string]any{}, other, nil)
	assert.Equal(t, http.StatusNotFound, code, "foreign user cannot rotate board")
	code, _, _ = h.request(http.MethodDelete, fmt.Sprintf("/application/%d/board", appA.ID), nil, other, nil)
	assert.Equal(t, http.StatusNotFound, code, "foreign user cannot revoke board")

	// --- Live stream with the pre-rotation connection. ---------------------
	oldWS := dialBoardWS(t, h.base, oldToken)
	defer oldWS.close()
	time.Sleep(300 * time.Millisecond) // let the server register the connection

	h.postMessage(appA.Token, map[string]any{
		"title": "live alert before rotation", "message": "streaming over old link",
		"priority": 5, "extras": map[string]any{"secret::live": "LIVE_SECRET_XYZ"},
	})
	frame := oldWS.waitFrame(t, 5*time.Second)
	assert.Contains(t, string(frame), "live alert before rotation")
	assert.NotContains(t, string(frame), "extras", "WS frame must be the sanitized PublicMessage")
	assert.NotContains(t, string(frame), "LIVE_SECRET_XYZ")
	var liveMsg model.PublicMessage
	require.NoError(t, json.Unmarshal(frame, &liveMsg))
	assert.Equal(t, 5, liveMsg.Priority)

	// Messages of the private app must never reach the board stream.
	h.postMessage(appB.Token, map[string]any{"title": "B live", "message": "must not fan out"})
	oldWS.expectNoFrame(t, 900*time.Millisecond)

	// --- Rotation: old link and old stream must die immediately. -----------
	code, _, rotateRaw := h.request(http.MethodPost, fmt.Sprintf("/application/%d/board/rotate", appA.ID),
		map[string]any{}, owner, nil)
	require.Equal(t, http.StatusOK, code, string(rotateRaw))
	rotated := new(model.PublicBoardStatus)
	require.NoError(t, json.Unmarshal(rotateRaw, rotated))
	newToken := rotated.Token
	require.NotEmpty(t, newToken)
	assert.NotEqual(t, oldToken, newToken)
	assert.Equal(t, "/board/"+newToken, rotated.URL)

	oldWS.expectClosed(t, 5*time.Second)

	// Old address is gone for HTTP and for new WebSocket handshakes.
	code, _, _ = h.request(http.MethodGet, "/board/"+oldToken+"/messages", nil, nil, nil)
	assert.Equal(t, http.StatusNotFound, code, "old history link must 404 after rotation")
	code, _, _ = h.request(http.MethodGet, "/board/"+oldToken+"/info", nil, nil, nil)
	assert.Equal(t, http.StatusNotFound, code, "old info link must 404 after rotation")
	code, _, oldPage := h.request(http.MethodGet, "/board/"+oldToken, nil, nil, nil)
	assert.Equal(t, http.StatusNotFound, code, "old page link must 404 after rotation")
	assert.Contains(t, string(oldPage), "看板不可用")
	_, _, dialErr := websocket.DefaultDialer.Dial(
		strings.Replace(h.base, "http://", "ws://", 1)+"/board/"+oldToken+"/stream", nil,
	)
	require.Error(t, dialErr, "old stream URL must refuse new handshakes after rotation")

	// New address serves the same app's accumulated public history.
	newPage := h.boardMessages(newToken, "")
	titles := make([]string, 0, len(newPage.Messages))
	for _, m := range newPage.Messages {
		titles = append(titles, m.Title)
	}
	assert.Contains(t, titles, "disk pressure")
	assert.Contains(t, titles, "all clear")
	assert.Contains(t, titles, "live alert before rotation")
	assert.Len(t, newPage.Messages, 3)

	code, newHeaders, _ := h.request(http.MethodGet, "/board/"+newToken+"/messages", nil, nil, nil)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "no-store", newHeaders.Get("Cache-Control"))

	// A fresh connection on the new address receives new messages.
	newWS := dialBoardWS(t, h.base, newToken)
	defer newWS.close()
	time.Sleep(300 * time.Millisecond)
	h.postMessage(appA.Token, map[string]any{
		"title": "live alert after rotation", "message": "new link works", "priority": 2,
	})
	newFrame := newWS.waitFrame(t, 5*time.Second)
	assert.Contains(t, string(newFrame), "live alert after rotation")

	// Paging links stay under the board path and preserve the capability token.
	paged := h.boardMessages(newToken, "limit=2")
	assert.Len(t, paged.Messages, 2)
	assert.NotEmpty(t, paged.Paging.Next)
	assert.Contains(t, paged.Paging.Next, "/board/"+newToken+"/messages?limit=2&since=")

	// --- Revocation: new link and its stream die immediately. --------------
	code, _, revokeRaw := h.request(http.MethodDelete, fmt.Sprintf("/application/%d/board", appA.ID),
		nil, owner, nil)
	require.Equal(t, http.StatusOK, code, string(revokeRaw))
	var revoked model.PublicBoardStatus
	require.NoError(t, json.Unmarshal(revokeRaw, &revoked))
	assert.False(t, revoked.Published)

	newWS.expectClosed(t, 5*time.Second)

	code, _, _ = h.request(http.MethodGet, "/board/"+newToken+"/messages", nil, nil, nil)
	assert.Equal(t, http.StatusNotFound, code, "revoked history must 404")
	code, _, _ = h.request(http.MethodGet, "/board/"+newToken+"/info", nil, nil, nil)
	assert.Equal(t, http.StatusNotFound, code, "revoked info must 404")
	code, _, revPage := h.request(http.MethodGet, "/board/"+newToken, nil, nil, nil)
	assert.Equal(t, http.StatusNotFound, code)
	assert.Contains(t, string(revPage), "看板不可用")
	_, _, dialErr = websocket.DefaultDialer.Dial(
		strings.Replace(h.base, "http://", "ws://", 1)+"/board/"+newToken+"/stream", nil,
	)
	require.Error(t, dialErr, "revoked stream URL must refuse handshakes")

	// Revocation only removes the public surface: the owner still owns the app
	// and can read the full messages including extras through the private API.
	code, _, ownerMsgsRaw := h.request(http.MethodGet,
		fmt.Sprintf("/application/%d/message", appA.ID), nil, owner, nil)
	require.Equal(t, http.StatusOK, code)
	var ownerPage model.PagedMessages
	require.NoError(t, json.Unmarshal(ownerMsgsRaw, &ownerPage))
	assert.GreaterOrEqual(t, len(ownerPage.Messages), 4, "owner history intact after revoke")
	ownerBody := string(ownerMsgsRaw)
	assert.Contains(t, ownerBody, "SENSITIVE_TOKEN", "owner API still sees extras")

	// --- Re-publication issues a brand-new address and works again. --------
	republished := h.publishBoard(appA.ID)
	assert.True(t, republished.Published)
	assert.NotEqual(t, oldToken, republished.Token)
	assert.NotEqual(t, newToken, republished.Token)
	repWS := dialBoardWS(t, h.base, republished.Token)
	defer repWS.close()
	time.Sleep(300 * time.Millisecond)
	h.postMessage(appA.Token, map[string]any{
		"title": "after republish", "message": "board is live again", "priority": 1,
	})
	repFrame := repWS.waitFrame(t, 5*time.Second)
	assert.Contains(t, string(repFrame), "after republish")
	repPage := h.boardMessages(republished.Token, "")
	assert.Contains(t, repPage.Messages[0].Title, "after republish")
}

// TestPublicBoardDefaultPrivate verifies that a freshly created application
// has no board until the owner explicitly publishes one.
func TestPublicBoardDefaultPrivate(t *testing.T) {
	h := newBoardHarness(t)
	owner := &[2]string{"admin", "pw"}
	app := h.createApp("Still Private")

	code, _, data := h.request(http.MethodGet, fmt.Sprintf("/application/%d/board", app.ID), nil, owner, nil)
	require.Equal(t, http.StatusOK, code)
	var status model.PublicBoardStatus
	require.NoError(t, json.Unmarshal(data, &status))
	assert.False(t, status.Published)
	assert.Empty(t, status.Token)
	assert.Empty(t, status.URL)

	// No board token exists, so the public namespace is empty for this app.
	code, _, _ = h.request(http.MethodGet, "/board/pb_"+strings.Repeat("z", 40)+"/messages", nil, nil, nil)
	assert.Equal(t, http.StatusNotFound, code)
}
