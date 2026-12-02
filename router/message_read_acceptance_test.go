package router

import (
	"encoding/json"
	"fmt"
	"io"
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

// accWS is a WebSocket client that classifies incoming data frames into
// legacy MessageExternal events and new message_read sync events.
type accWS struct {
	conn   *websocket.Conn
	frames chan accFrame
	done   chan struct{}
	pinged chan struct{}
}

type accFrame struct {
	msg  *model.MessageExternal
	read *model.MessageReadEvent
}

func dialAccWS(t *testing.T, base, token string) *accWS {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(base, "http") + "/stream?token=" + url.QueryEscape(token)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	w := &accWS{
		conn:   conn,
		frames: make(chan accFrame, 64),
		done:   make(chan struct{}),
		pinged: make(chan struct{}, 1),
	}
	oldPingHandler := conn.PingHandler()
	conn.SetPingHandler(func(appData string) error {
		select {
		case w.pinged <- struct{}{}:
		default:
		}
		return oldPingHandler(appData)
	})
	go func() {
		defer close(w.done)
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var head struct {
				Event string `json:"event"`
			}
			if json.Unmarshal(payload, &head) == nil && head.Event == model.MessageReadEventName {
				event := &model.MessageReadEvent{}
				if json.Unmarshal(payload, event) == nil {
					w.frames <- accFrame{read: event}
				}
				continue
			}
			msg := &model.MessageExternal{}
			if json.Unmarshal(payload, msg) == nil {
				w.frames <- accFrame{msg: msg}
			}
		}
	}()
	return w
}

// waitPing waits for the server's first ping; the write loop (and therefore
// client registration in the stream API) is up by then.
func (w *accWS) waitPing(t *testing.T) {
	t.Helper()
	select {
	case <-w.pinged:
	case <-time.After(5 * time.Second):
		assert.Fail(t, "timed out waiting for server ping")
	}
}

func (w *accWS) waitMsg(t *testing.T) model.MessageExternal {
	t.Helper()
	select {
	case frame := <-w.frames:
		require.NotNil(t, frame.msg, "expected a message event but got read event: %+v", frame.read)
		return *frame.msg
	case <-time.After(3 * time.Second):
		assert.Fail(t, "timed out waiting for message event")
		return model.MessageExternal{}
	}
}

func (w *accWS) waitRead(t *testing.T) *model.MessageReadEvent {
	t.Helper()
	select {
	case frame := <-w.frames:
		require.NotNil(t, frame.read, "expected a message_read event but got message: %+v", frame.msg)
		return frame.read
	case <-time.After(3 * time.Second):
		assert.Fail(t, "timed out waiting for message_read event")
		return nil
	}
}

func (w *accWS) expectSilent(t *testing.T) {
	t.Helper()
	select {
	case frame := <-w.frames:
		assert.Fail(t, "expected no stream frame but got: %+v", frame)
	case <-time.After(350 * time.Millisecond):
	}
}

func (w *accWS) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-w.done:
	case <-time.After(3 * time.Second):
		assert.Fail(t, "websocket was not closed")
	}
}

func (w *accWS) close() { _ = w.conn.Close() }

// accDo performs an HTTP request against the test server. If token is set it
// is sent as X-Gotify-Key; basic credentials are optional.
func accDo(t *testing.T, base, method, path, body, token string, basic ...string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, base+path, reader)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Gotify-Key", token)
	}
	if len(basic) == 2 {
		req.SetBasicAuth(basic[0], basic[1])
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, data
}

func accJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return string(data)
}

func accReadIDs(reads []*model.MessageReadExternal) []uint {
	ids := make([]uint, 0, len(reads))
	for _, r := range reads {
		ids = append(ids, r.MessageID)
	}
	return ids
}

// TestMessageReadSyncAcceptance drives the complete read-sync feature exactly
// as required by the task:
//
//   - two clients (web + phone) logged in as the SAME user both receive the
//     original message events;
//   - the web marks an alert read and the phone is notified over the existing
//     WebSocket with a message_read event;
//   - repeated marking is idempotent (no duplicate state or event);
//   - a phone that reconnects after offline/out-of-order marks catches up via
//     the cursor feed, including cursor pagination and a stale-cursor full
//     reconciliation, and receives live events again;
//   - a second user is isolated over HTTP (404 on foreign ids) and the
//     (user, messageId) state key keeps the same numeric message id separate
//     per user;
//   - deleting a message, an application's messages, and a user removes the
//     persisted read state (and user deletion closes the other user's sockets).
func TestMessageReadSyncAcceptance(t *testing.T) {
	mode.Set(mode.TestDev)

	db := testdb.NewDBWithDefaultUser(t)
	defer db.Close()

	g, closable := Create(
		db.GormDatabase,
		&model.VersionInfo{Version: "accept", Commit: "test", BuildDate: "test"},
		&config.Configuration{
			Server: config.Server{
				MaxBodyBytes: 1 << 20,
				Stream:       config.Stream{PingPeriodSeconds: 1},
			},
			PassStrength:     5,
			LocalAuthEnabled: true,
		},
	)
	defer closable()
	server := httptest.NewServer(g)
	defer server.Close()
	base := server.URL

	admin, err := db.GetUserByName("admin")
	require.NoError(t, err)
	require.NotNil(t, admin)
	adminUserID := admin.ID

	// --- Identity setup: a second user "bob", one app per user, two admin clients. ---
	code, body := accDo(t, base, http.MethodPost, "/user", `{"name":"bob","pass":"bobsecret"}`, "", "admin", "pw")
	require.Equal(t, http.StatusOK, code, string(body))
	var bobUser model.UserExternal
	require.NoError(t, json.Unmarshal(body, &bobUser))
	bobUserID := bobUser.ID

	code, body = accDo(t, base, http.MethodPost, "/application", `{"name":"alerts"}`, "", "admin", "pw")
	require.Equal(t, http.StatusOK, code, string(body))
	var adminApp model.Application
	require.NoError(t, json.Unmarshal(body, &adminApp))

	code, body = accDo(t, base, http.MethodPost, "/application", `{"name":"bob-alerts"}`, "", "bob", "bobsecret")
	require.Equal(t, http.StatusOK, code, string(body))
	var bobApp model.Application
	require.NoError(t, json.Unmarshal(body, &bobApp))

	createClientToken := func(name, user, pass string) string {
		code, body := accDo(t, base, http.MethodPost, "/client", accJSON(t, map[string]string{"name": name}), "", user, pass)
		require.Equal(t, http.StatusOK, code, string(body))
		var client model.Client
		require.NoError(t, json.Unmarshal(body, &client))
		require.NotEmpty(t, client.Token)
		return client.Token
	}
	webToken := createClientToken("web", "admin", "pw")
	phoneToken := createClientToken("phone", "admin", "pw")
	bobToken := createClientToken("bob-device", "bob", "bobsecret")

	web := dialAccWS(t, base, webToken)
	defer web.close()
	phone := dialAccWS(t, base, phoneToken)
	defer phone.close()
	bobWS := dialAccWS(t, base, bobToken)
	defer bobWS.close()
	web.waitPing(t)
	phone.waitPing(t)
	bobWS.waitPing(t)

	publish := func(appToken, text string) model.MessageExternal {
		code, body := accDo(t, base, http.MethodPost, "/message", accJSON(t, map[string]string{"message": text}), appToken)
		require.Equal(t, http.StatusOK, code, string(body))
		var msg model.MessageExternal
		require.NoError(t, json.Unmarshal(body, &msg))
		return msg
	}
	markRead := func(token string, ids ...uint) *model.MarkMessagesReadResponse {
		code, body := accDo(t, base, http.MethodPost, "/message/read", accJSON(t, map[string]any{"ids": ids}), token)
		require.Equal(t, http.StatusOK, code, string(body))
		var resp model.MarkMessagesReadResponse
		require.NoError(t, json.Unmarshal(body, &resp))
		return &resp
	}
	getReadFeed := func(token, query string) model.PagedMessageReads {
		code, body := accDo(t, base, http.MethodGet, "/message/read?"+query, "", token)
		require.Equal(t, http.StatusOK, code, string(body))
		var page model.PagedMessageReads
		require.NoError(t, json.Unmarshal(body, &page))
		return page
	}

	// --- 1. The first alert reaches both admin clients as the original event. ---
	m1 := publish(adminApp.Token, "disk almost full")
	assert.Equal(t, m1.ID, web.waitMsg(t).ID)
	assert.Equal(t, m1.ID, phone.waitMsg(t).ID)
	bobWS.expectSilent(t)

	// --- 2. The web reads it; the phone gets the read sync on the live socket. ---
	markResp := markRead(webToken, m1.ID)
	require.Len(t, markResp.Reads, 1)
	assert.Equal(t, m1.ID, markResp.Reads[0].MessageID)
	cursorM1 := markResp.Reads[0].Cursor
	require.NotZero(t, cursorM1)

	phoneRead := phone.waitRead(t)
	require.NotNil(t, phoneRead)
	assert.Equal(t, model.MessageReadEventName, phoneRead.Event)
	assert.Equal(t, adminUserID, phoneRead.UserID)
	require.Len(t, phoneRead.Changes, 1)
	assert.Equal(t, m1.ID, phoneRead.Changes[0].MessageID)
	assert.Equal(t, cursorM1, phoneRead.Changes[0].Cursor)
	assert.Equal(t, cursorM1, phoneRead.Cursor)

	// The originating web connection also receives the broadcast echo (applying
	// it is idempotent), and the other user's socket receives nothing.
	webRead := web.waitRead(t)
	assert.Equal(t, phoneRead, webRead)
	bobWS.expectSilent(t)

	// --- 3. Duplicate marking is idempotent: no new row, cursor or event. ---
	repeatResp := markRead(webToken, m1.ID, m1.ID)
	require.Len(t, repeatResp.Reads, 1)
	assert.Equal(t, cursorM1, repeatResp.Reads[0].Cursor)

	code, body = accDo(t, base, http.MethodPost, fmt.Sprintf("/message/read/%d", m1.ID), "", phoneToken)
	require.Equal(t, http.StatusOK, code, string(body))
	var singularResp model.MarkMessagesReadResponse
	require.NoError(t, json.Unmarshal(body, &singularResp))
	require.Len(t, singularResp.Reads, 1)
	assert.Equal(t, cursorM1, singularResp.Reads[0].Cursor)

	web.expectSilent(t)
	phone.expectSilent(t)

	states, err := db.GetMessageReadStatesByMessages(adminUserID, []uint{m1.ID})
	require.NoError(t, err)
	require.Len(t, states, 1, "exactly one persistent read row despite repeated marks")

	// --- 4. Phone disconnects; web marks later alerts in out-of-message-id order. ---
	m2 := publish(adminApp.Token, "backup failed")
	assert.Equal(t, m2.ID, web.waitMsg(t).ID)
	assert.Equal(t, m2.ID, phone.waitMsg(t).ID)
	m3 := publish(adminApp.Token, "certificate expiring")
	assert.Equal(t, m3.ID, web.waitMsg(t).ID)
	assert.Equal(t, m3.ID, phone.waitMsg(t).ID)

	phone.close()
	<-phone.done
	time.Sleep(250 * time.Millisecond) // let the server unregister the dead connection

	// Mark m3 (higher message id) first, then m2 (lower id): cursors follow mark order.
	respM3 := markRead(webToken, m3.ID)
	readM3 := web.waitRead(t)
	cursorM3 := readM3.Changes[0].Cursor
	assert.Equal(t, respM3.Cursor, cursorM3)

	respM2 := markRead(webToken, m2.ID)
	readM2 := web.waitRead(t)
	cursorM2 := readM2.Changes[0].Cursor
	assert.Equal(t, respM2.Cursor, cursorM2)

	assert.Less(t, cursorM3, cursorM2, "read-change cursor is monotonic in mark order")
	assert.Greater(t, m3.ID, m2.ID, "test setup: m3 has the higher message id")

	// --- 5. Phone reconnects and catches up missed changes by cursor. ---
	phoneReconnected := dialAccWS(t, base, phoneToken)
	defer phoneReconnected.close()
	phoneReconnected.waitPing(t)

	caughtUp := getReadFeed(phoneToken, fmt.Sprintf("since=%d&limit=100", cursorM1))
	require.Len(t, caughtUp.Reads, 2)
	assert.Equal(t, []uint{m3.ID, m2.ID}, accReadIDs(caughtUp.Reads), "out-of-order marks replay in cursor order")
	assert.Equal(t, cursorM3, caughtUp.Reads[0].Cursor)
	assert.Equal(t, cursorM2, caughtUp.Reads[1].Cursor)

	// Cursor pagination walks the same delta one page at a time.
	page1 := getReadFeed(phoneToken, fmt.Sprintf("since=%d&limit=1", cursorM1))
	require.Len(t, page1.Reads, 1)
	assert.Equal(t, m3.ID, page1.Reads[0].MessageID)
	assert.Equal(t, cursorM3, page1.Paging.Since)
	assert.NotEmpty(t, page1.Paging.Next)

	page2 := getReadFeed(phoneToken, strings.TrimPrefix(page1.Paging.Next, "/message/read?"))
	require.Len(t, page2.Reads, 1)
	assert.Equal(t, m2.ID, page2.Reads[0].MessageID)
	assert.Empty(t, page2.Paging.Next)

	// A stale cursor (since=0) reconciles the full feed; application is idempotent.
	fullFeed := getReadFeed(phoneToken, "limit=200")
	require.Len(t, fullFeed.Reads, 3)
	assert.Equal(t, []uint{m1.ID, m3.ID, m2.ID}, accReadIDs(fullFeed.Reads))

	// Live sync works again on the reconnected socket.
	m4 := publish(adminApp.Token, "alert after reconnect")
	assert.Equal(t, m4.ID, web.waitMsg(t).ID)
	assert.Equal(t, m4.ID, phoneReconnected.waitMsg(t).ID)
	markRead(webToken, m4.ID)
	liveRead := phoneReconnected.waitRead(t)
	assert.Equal(t, m4.ID, liveRead.Changes[0].MessageID)
	web.waitRead(t) // consume the originator echo

	// --- 6. Another user is isolated; the same numeric message id stays per-user. ---
	code, body = accDo(t, base, http.MethodPost, "/message/read", accJSON(t, map[string]any{"ids": []uint{m1.ID}}), bobToken)
	assert.Equal(t, http.StatusNotFound, code, string(body))
	code, _ = accDo(t, base, http.MethodPost, fmt.Sprintf("/message/read/%d", m1.ID), "", bobToken)
	assert.Equal(t, http.StatusNotFound, code)

	b1 := publish(bobApp.Token, "bob own alert")
	assert.Equal(t, b1.ID, bobWS.waitMsg(t).ID)
	web.expectSilent(t)
	phoneReconnected.expectSilent(t)

	code, body = accDo(t, base, http.MethodPost, "/message/read", accJSON(t, map[string]any{"ids": []uint{b1.ID}}), webToken)
	assert.Equal(t, http.StatusNotFound, code, string(body))

	bobFeedBefore := getReadFeed(bobToken, "limit=200")
	assert.Empty(t, bobFeedBefore.Reads, "bob has no read state from rejected cross-user marks")

	// Persistent-state key isolation for the identical numeric message id 4242.
	// (Message ids are globally unique in the messages table, so this exercises
	// the (user_id, message_id) read-state key directly; realtime routing of
	// same-id events is covered in api/stream/messageread_test.go.)
	_, _, err = db.MarkMessagesRead(adminUserID, []uint{4242}, time.Now())
	require.NoError(t, err)
	_, _, err = db.MarkMessagesRead(bobUserID, []uint{4242}, time.Now())
	require.NoError(t, err)
	adminSameID, err := db.GetMessageReadStatesByMessages(adminUserID, []uint{4242})
	require.NoError(t, err)
	require.Len(t, adminSameID, 1)
	bobSameID, err := db.GetMessageReadStatesByMessages(bobUserID, []uint{4242})
	require.NoError(t, err)
	require.Len(t, bobSameID, 1)
	assert.NotEqual(t, adminSameID[0].ID, bobSameID[0].ID)
	assert.Equal(t, adminUserID, adminSameID[0].UserID)
	assert.Equal(t, bobUserID, bobSameID[0].UserID)

	// --- 7. Deleting a message cleans its read state. ---
	code, body = accDo(t, base, http.MethodDelete, fmt.Sprintf("/message/%d", m1.ID), "", webToken)
	require.Equal(t, http.StatusOK, code, string(body))
	m1States, err := db.GetMessageReadStatesByMessages(adminUserID, []uint{m1.ID})
	require.NoError(t, err)
	assert.Empty(t, m1States)
	feedAfterDelete := getReadFeed(phoneToken, "limit=200")
	for _, read := range feedAfterDelete.Reads {
		assert.NotEqual(t, m1.ID, read.MessageID, "deleted message read state must not be served")
	}

	// --- 8. Deleting all messages of an application cleans their read state. ---
	code, body = accDo(t, base, http.MethodDelete, fmt.Sprintf("/application/%d/message", adminApp.ID), "", webToken)
	require.Equal(t, http.StatusOK, code, string(body))
	appStates, err := db.GetMessageReadStatesByMessages(adminUserID, []uint{m2.ID, m3.ID, m4.ID})
	require.NoError(t, err)
	assert.Empty(t, appStates)
	remainingMessages, err := db.GetMessagesByApplication(adminApp.ID)
	require.NoError(t, err)
	assert.Empty(t, remainingMessages)

	// --- 9. Deleting the other user cleans all of its read state and closes its socket. ---
	code, body = accDo(t, base, http.MethodDelete, fmt.Sprintf("/user/%d", bobUserID), "", "", "admin", "pw")
	require.Equal(t, http.StatusOK, code, string(body))
	bobWS.waitClosed(t)

	bobFeedAfterDelete, err := db.GetMessageReadChangesSince(bobUserID, 0, 200)
	require.NoError(t, err)
	assert.Empty(t, bobFeedAfterDelete, "all read state of the deleted user must be removed")

	// The admin user's state is untouched by bob's deletion.
	adminFeedAfterBobDelete, err := db.GetMessageReadChangesSince(adminUserID, 0, 200)
	require.NoError(t, err)
	assert.NotEmpty(t, adminFeedAfterBobDelete)
	for _, state := range adminFeedAfterBobDelete {
		assert.Equal(t, adminUserID, state.UserID)
	}
}
