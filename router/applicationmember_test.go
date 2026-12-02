package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

type streamReader struct {
	conn *websocket.Conn
	msgs chan model.MessageExternal
}

func dialStream(t *testing.T, httpURL, clientToken string) *streamReader {
	wsURL := "ws" + strings.TrimPrefix(httpURL, "http") + "/stream?token=" + clientToken
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	r := &streamReader{conn: conn, msgs: make(chan model.MessageExternal, 64)}
	go func() {
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg model.MessageExternal
			if json.Unmarshal(payload, &msg) == nil {
				r.msgs <- msg
			}
		}
	}()
	return r
}

func (r *streamReader) next(t *testing.T) (model.MessageExternal, bool) {
	select {
	case msg := <-r.msgs:
		return msg, true
	case <-time.After(2 * time.Second):
		return model.MessageExternal{}, false
	}
}

func (r *streamReader) expectNone(t *testing.T) {
	select {
	case msg := <-r.msgs:
		assert.Fail(t, "expected no stream message", fmt.Sprint(msg))
	case <-time.After(300 * time.Millisecond):
	}
}

func (r *streamReader) close() { r.conn.Close() }

// TestApplicationMemberAcceptance drives the full feature end to end with two
// users: grant/revoke flow, history isolation, real WebSocket delivery,
// concurrent publishing and message identity across the two clients.
func TestApplicationMemberAcceptance(t *testing.T) {
	mode.Set(mode.TestDev)
	db := testdb.NewDBWithDefaultUser(t)
	defer db.Close()

	g, closable := Create(
		db.GormDatabase,
		&model.VersionInfo{Version: "1.0.0", BuildDate: "2020-01-01", Commit: "x"},
		&config.Configuration{
			Server: config.Server{
				MaxBodyBytes: 1 << 20,
				Stream:       config.Stream{PingPeriodSeconds: 60},
			},
			PassStrength:     5,
			LocalAuthEnabled: true,
		},
	)
	defer closable()
	server := httptest.NewServer(g)
	defer server.Close()
	base := server.URL

	do := func(method, path, body, gotifyKey string, basic ...string) *http.Response {
		var reader *strings.Reader
		if body != "" {
			reader = strings.NewReader(body)
		} else {
			reader = strings.NewReader("")
		}
		req, err := http.NewRequest(method, base+path, reader)
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if gotifyKey != "" {
			req.Header.Set("X-Gotify-Key", gotifyKey)
		}
		if len(basic) == 2 {
			req.SetBasicAuth(basic[0], basic[1])
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		return resp
	}

	decode := func(resp *http.Response, target any) {
		require.NoError(t, json.NewDecoder(resp.Body).Decode(target))
		require.NoError(t, resp.Body.Close())
	}

	// a second family member user.
	resp := do("POST", "/user", `{"name":"member","pass":"secret"}`, "", "admin", "pw")
	require.Equal(t, 200, resp.StatusCode)
	resp.Body.Close()

	// the owner creates the shared application and keeps its publish token.
	resp = do("POST", "/application", `{"name":"home-alerts"}`, "", "admin", "pw")
	require.Equal(t, 200, resp.StatusCode)
	var app model.Application
	decode(resp, &app)
	appToken := app.Token
	require.NotEmpty(t, appToken)

	createClient := func(user, pass string) string {
		resp := do("POST", "/client", `{"name":"device"}`, "", user, pass)
		require.Equal(t, 200, resp.StatusCode)
		var client model.Client
		decode(resp, &client)
		return client.Token
	}
	ownerClientToken := createClient("admin", "pw")
	memberClientToken := createClient("member", "secret")

	ownerWS := dialStream(t, base, ownerClientToken)
	defer ownerWS.close()
	memberWS := dialStream(t, base, memberClientToken)
	defer memberWS.close()

	publish := func(message string) model.MessageExternal {
		resp := do("POST", "/message", `{"message":"`+message+`"}`, appToken)
		require.Equal(t, 200, resp.StatusCode)
		var created model.MessageExternal
		decode(resp, &created)
		return created
	}

	listMessages := func(token string) []*model.MessageExternal {
		resp := do("GET", "/message", "", token)
		require.Equal(t, 200, resp.StatusCode)
		var paged model.PagedMessages
		decode(resp, &paged)
		return paged.Messages
	}

	// 1. Before the grant the member is fully isolated.
	first := publish("before-grant")
	got, ok := ownerWS.next(t)
	require.True(t, ok)
	assert.Equal(t, first.ID, got.ID)
	memberWS.expectNone(t)

	resp = do("GET", "/application/"+fmt.Sprint(app.ID)+"/message", "", memberClientToken)
	assert.Equal(t, 404, resp.StatusCode)
	resp.Body.Close()
	assert.Empty(t, listMessages(memberClientToken))

	// 2. The owner grants the member access.
	resp = do("POST", fmt.Sprintf("/application/%d/member", app.ID), `{"userId":2}`, "", "admin", "pw")
	require.Equal(t, 200, resp.StatusCode)
	var membership model.ApplicationMember
	decode(resp, &membership)
	assert.Equal(t, app.ID, membership.ApplicationID)
	assert.Equal(t, uint(2), membership.UserID)
	assert.Equal(t, "member", membership.UserName)

	// the member sees the shared application in its list.
	resp = do("GET", "/application", "", memberClientToken)
	require.Equal(t, 200, resp.StatusCode)
	var apps []model.Application
	decode(resp, &apps)
	require.Len(t, apps, 1)
	assert.True(t, apps[0].Shared)
	assert.Empty(t, apps[0].Token, "the publish token must stay private to the owner")

	// 3. The member can now read the existing history (message stored once).
	resp = do("GET", fmt.Sprintf("/application/%d/message", app.ID), "", memberClientToken)
	require.Equal(t, 200, resp.StatusCode)
	var appHistory model.PagedMessages
	decode(resp, &appHistory)
	require.Len(t, appHistory.Messages, 1)
	assert.Equal(t, first.ID, appHistory.Messages[0].ID)
	assert.Equal(t, app.ID, appHistory.Messages[0].ApplicationID)

	memberHistory := listMessages(memberClientToken)
	require.Len(t, memberHistory, 1)
	assert.Equal(t, first.ID, memberHistory[0].ID, "same message identity, not a copy")

	// 4. New messages reach both connected clients with identical identity.
	second := publish("after-grant")
	got, ok = ownerWS.next(t)
	require.True(t, ok)
	assert.Equal(t, second.ID, got.ID)
	got, ok = memberWS.next(t)
	require.True(t, ok)
	assert.Equal(t, second.ID, got.ID)
	assert.Equal(t, app.ID, got.ApplicationID)

	// 5. Concurrent publishing: both clients observe the same messages, stored once.
	const concurrent int = 10
	publishedIDs := make(chan uint, concurrent)
	var wg sync.WaitGroup
	for i := range concurrent {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			publishedIDs <- publish(fmt.Sprintf("concurrent-%d", i)).ID
		}(i)
	}
	wg.Wait()
	close(publishedIDs)
	expectedIDs := map[uint]struct{}{}
	for id := range publishedIDs {
		expectedIDs[id] = struct{}{}
	}
	require.Len(t, expectedIDs, concurrent)

	ownerIDs := map[uint]struct{}{}
	for i := 0; i < concurrent; i++ {
		msg, ok := ownerWS.next(t)
		require.True(t, ok)
		ownerIDs[msg.ID] = struct{}{}
	}
	memberIDs := map[uint]struct{}{}
	for i := 0; i < concurrent; i++ {
		msg, ok := memberWS.next(t)
		require.True(t, ok)
		memberIDs[msg.ID] = struct{}{}
	}
	assert.Equal(t, expectedIDs, ownerIDs)
	assert.Equal(t, expectedIDs, memberIDs)

	ownerHistory := listMessages(ownerClientToken)
	memberHistory = listMessages(memberClientToken)
	require.Len(t, ownerHistory, concurrent+2)
	require.Len(t, memberHistory, concurrent+2, "the member reads the same single-copy messages")
	ownerHistoryIDs := map[uint]struct{}{}
	for _, msg := range ownerHistory {
		ownerHistoryIDs[msg.ID] = struct{}{}
	}
	for _, msg := range memberHistory {
		_, present := ownerHistoryIDs[msg.ID]
		assert.True(t, present, "history ids must match, no duplicated messages")
	}
	stored, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	assert.Len(t, stored, concurrent+2, "exactly one row per published message")

	// 6. Members can neither re-delegate nor change application settings.
	resp = do("POST", fmt.Sprintf("/application/%d/member", app.ID), `{"userId":1}`, memberClientToken)
	assert.Equal(t, 404, resp.StatusCode)
	resp.Body.Close()
	resp = do("PUT", fmt.Sprintf("/application/%d", app.ID), `{"name":"hijacked"}`, memberClientToken)
	assert.Equal(t, 404, resp.StatusCode)
	resp.Body.Close()
	resp = do("DELETE", fmt.Sprintf("/application/%d/message", app.ID), "", memberClientToken)
	assert.Equal(t, 404, resp.StatusCode)
	resp.Body.Close()
	resp = do("POST", "/message", fmt.Sprintf(`{"appid":%d,"message":"sneaky"}`, app.ID), memberClientToken)
	assert.Equal(t, 400, resp.StatusCode)
	resp.Body.Close()

	// the application settings are untouched.
	unchanged, err := db.GetApplicationByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, "home-alerts", unchanged.Name)

	// 7. The owner revokes the membership.
	resp = do("DELETE", fmt.Sprintf("/application/%d/member/2", app.ID), "", ownerClientToken)
	require.Equal(t, 200, resp.StatusCode)
	resp.Body.Close()

	// 8. Revocation takes effect on the next history query and on the open socket.
	resp = do("GET", fmt.Sprintf("/application/%d/message", app.ID), "", memberClientToken)
	assert.Equal(t, 404, resp.StatusCode)
	resp.Body.Close()
	assert.Empty(t, listMessages(memberClientToken))

	third := publish("after-revoke")
	got, ok = ownerWS.next(t)
	require.True(t, ok)
	assert.Equal(t, third.ID, got.ID)
	memberWS.expectNone(t)

	// the member's connection is still alive but no longer carries app data.
	assert.NoError(t, memberWS.conn.WriteMessage(websocket.PingMessage, nil))

	// 9. The owner keeps full ownership behavior.
	ownerAfter := listMessages(ownerClientToken)
	assert.Len(t, ownerAfter, concurrent+3)
	resp = do("GET", fmt.Sprintf("/application/%d/member", app.ID), "", ownerClientToken)
	require.Equal(t, 200, resp.StatusCode)
	var remaining []model.ApplicationMember
	decode(resp, &remaining)
	assert.Empty(t, remaining)
}
