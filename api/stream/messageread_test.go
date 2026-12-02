package stream

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/fortytw2/leaktest"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawWS collects raw data frames without assuming the payload shape, so the
// test can distinguish legacy MessageExternal events from the new
// message_read event envelopes.
type rawWS struct {
	conn   *websocket.Conn
	frames chan []byte
}

func dialRawWS(t *testing.T, url string) *rawWS {
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	require.NoError(t, err)
	r := &rawWS{conn: conn, frames: make(chan []byte, 32)}
	go func() {
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			r.frames <- payload
		}
	}()
	return r
}

func (r *rawWS) nextFrame(t *testing.T) []byte {
	t.Helper()
	select {
	case frame := <-r.frames:
		return frame
	case <-time.After(2 * time.Second):
		assert.Fail(t, "timed out waiting for websocket frame")
		return nil
	}
}

func (r *rawWS) expectNoFrame(t *testing.T) {
	t.Helper()
	select {
	case frame := <-r.frames:
		assert.Fail(t, "expected no frame but got", string(frame))
	case <-time.After(300 * time.Millisecond):
	}
}

func (r *rawWS) close() { _ = r.conn.Close() }

func readTestTime() time.Time {
	return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
}

// TestNotifyMessageReadRoutingAndLegacyCompatibility verifies that:
//   - original message events keep their historical top-level MessageExternal
//     wire shape and reach exactly the connections of the owning user;
//   - message_read events are routed per user and reach every connection of
//     that user (phone + web);
//   - a read event for the SAME numeric message id 42 addressed to user 2 is
//     never delivered to user 1's connections (and vice versa);
//   - a legacy client decoding a read event into MessageExternal does not
//     fail (unknown fields are ignored) and simply sees no message id.
func TestNotifyMessageReadRoutingAndLegacyCompatibility(t *testing.T) {
	mode.Set(mode.TestDev)
	defer leaktest.Check(t)()

	// Connection identity sequence consumed by the auth middleware per dial:
	// user 1 has two devices (web, phone), user 2 has one.
	identities := []struct {
		userID uint
		token  string
	}{
		{1, "user1-web"},
		{1, "user1-phone"},
		{2, "user2-phone"},
	}
	i := 0
	server, api := bootTestServer(func(context *gin.Context) {
		auth.RegisterClient(context, &model.Client{UserID: identities[i].userID, Token: identities[i].token})
		i++
	})
	defer server.Close()
	defer api.Close()

	wsURL := wsURL(server.URL)
	user1Web := dialRawWS(t, wsURL)
	defer user1Web.close()
	user1Phone := dialRawWS(t, wsURL)
	defer user1Phone.close()
	user2Phone := dialRawWS(t, wsURL)
	defer user2Phone.close()

	waitForConnectedClients(api, 3)

	// 1. Legacy message events are unchanged and user-scoped.
	api.Notify(1, &model.MessageExternal{ID: 42, Message: "alert for user 1"})

	frameWeb := user1Web.nextFrame(t)
	framePhone := user1Phone.nextFrame(t)
	user2Phone.expectNoFrame(t)

	var legacyWeb model.MessageExternal
	require.NoError(t, json.Unmarshal(frameWeb, &legacyWeb))
	assert.Equal(t, uint(42), legacyWeb.ID)
	assert.Equal(t, "alert for user 1", legacyWeb.Message)
	assert.Contains(t, string(frameWeb), `"id":42`)
	assert.NotContains(t, string(frameWeb), `"event"`)

	var legacyPhone model.MessageExternal
	require.NoError(t, json.Unmarshal(framePhone, &legacyPhone))
	assert.Equal(t, legacyWeb, legacyPhone)

	// 2. Read sync for message id 42 of user 1 reaches both user-1 clients.
	api.NotifyMessageRead(1, &model.MessageReadEvent{
		Changes: []model.MessageReadChange{{MessageID: 42, ReadAt: readTestTime(), Cursor: 11}},
		Cursor:  11,
	})

	readWeb := user1Web.nextFrame(t)
	readPhone := user1Phone.nextFrame(t)
	user2Phone.expectNoFrame(t)

	var eventWeb model.MessageReadEvent
	require.NoError(t, json.Unmarshal(readWeb, &eventWeb))
	assert.Equal(t, model.MessageReadEventName, eventWeb.Event)
	assert.Equal(t, uint(1), eventWeb.UserID)
	require.Len(t, eventWeb.Changes, 1)
	assert.Equal(t, uint(42), eventWeb.Changes[0].MessageID)
	assert.Equal(t, uint(11), eventWeb.Changes[0].Cursor)
	assert.Equal(t, uint(11), eventWeb.Cursor)

	var eventPhone model.MessageReadEvent
	require.NoError(t, json.Unmarshal(readPhone, &eventPhone))
	assert.Equal(t, eventWeb, eventPhone)

	// A legacy decoder tolerates the new envelope.
	var legacyDecode model.MessageExternal
	require.NoError(t, json.Unmarshal(readWeb, &legacyDecode))
	assert.Zero(t, legacyDecode.ID, "legacy clients ignore the read event instead of seeing a bogus message")

	// 3. The other user marks its OWN message with the same numeric id 42.
	//    Only user 2's connection must receive the event.
	api.NotifyMessageRead(2, &model.MessageReadEvent{
		Changes: []model.MessageReadChange{{MessageID: 42, ReadAt: readTestTime(), Cursor: 12}},
		Cursor:  12,
	})

	readUser2 := user2Phone.nextFrame(t)
	user1Web.expectNoFrame(t)
	user1Phone.expectNoFrame(t)

	var eventUser2 model.MessageReadEvent
	require.NoError(t, json.Unmarshal(readUser2, &eventUser2))
	assert.Equal(t, uint(2), eventUser2.UserID)
	require.Len(t, eventUser2.Changes, 1)
	assert.Equal(t, uint(42), eventUser2.Changes[0].MessageID)
	assert.Equal(t, uint(12), eventUser2.Cursor)

	// A subsequent user-1 read still only reaches user 1.
	api.NotifyMessageRead(1, &model.MessageReadEvent{
		Changes: []model.MessageReadChange{{MessageID: 7, ReadAt: readTestTime(), Cursor: 13}},
		Cursor:  13,
	})
	user1Web.nextFrame(t)
	user1Phone.nextFrame(t)
	user2Phone.expectNoFrame(t)
}

// TestNotifyMessageReadNilIsSafe ensures a nil event is a no-op.
func TestNotifyMessageReadNilIsSafe(t *testing.T) {
	mode.Set(mode.TestDev)
	server, api := bootTestServer(staticUserID())
	defer server.Close()
	defer api.Close()
	api.NotifyMessageRead(1, nil)
}
