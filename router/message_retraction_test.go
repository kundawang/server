package router

import (
	"encoding/json"
	"fmt"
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

// TestMessageRetraction drives the complete feature through the HTTP and
// WebSocket APIs: two connected clients of the same user, one of them
// reconnecting while offline, and an unauthorized request of another user.
func TestMessageRetraction(t *testing.T) {
	mode.Set(mode.TestDev)
	db := testdb.NewDBWithDefaultUser(t)
	defer db.Close()

	g, closable := Create(
		db.GormDatabase,
		&model.VersionInfo{Version: "1.0.0", BuildDate: "2018-02-20-17:30:47", Commit: "asdasds"},
		&config.Configuration{
			PassStrength:     5,
			LocalAuthEnabled: true,
			Server:           config.Server{Stream: config.Stream{PingPeriodSeconds: 5}},
		},
	)
	defer closable()
	server := httptest.NewServer(g)
	defer server.Close()

	// Two applications of the admin user, one application of another user.
	adminApp := createApp(t, server.URL, "admin", "pw", "customer-support")
	adminClient := createClientToken(t, server.URL, "admin", "pw", "laptop")
	secondAdminClient := createClientToken(t, server.URL, "admin", "pw", "phone")

	otherUser := db.User(2)
	otherUser.ClientWithToken(3, "other-client-token")

	send := func(message string) uint {
		req := newJSONRequest(t, "POST", server.URL+"/message", fmt.Sprintf(`{"message": %q}`, message))
		req.Header.Set("X-Gotify-Key", adminApp)
		res := doRequest(t, req)
		defer res.Body.Close()
		require.Equal(t, 200, res.StatusCode)
		created := &model.MessageExternal{}
		require.NoError(t, json.NewDecoder(res.Body).Decode(created))
		return created.ID
	}

	// Both clients connect and see the same message.
	laptop := dialStream(t, server.URL, adminClient)
	defer laptop.Close()
	phone := dialStream(t, server.URL, secondAdminClient)
	defer phone.Close()

	messageID := send("customer SSN 123-45-6789")
	laptop.expectMessage(t, messageID, "customer SSN 123-45-6789")
	phone.expectMessage(t, messageID, "customer SSN 123-45-6789")

	// The message shows up in the history of both.
	assertHistoryContains(t, server.URL, adminClient, messageID, true)

	// Another user can not retract the message: it must look like an unknown id
	// and neither delete the message nor produce an event.
	foreign := newJSONRequest(t, "POST", server.URL+"/message/"+fmt.Sprint(messageID)+"/retract", "")
	foreign.Header.Set("X-Gotify-Key", "other-client-token")
	foreignRes := doRequest(t, foreign)
	defer foreignRes.Body.Close()
	assert.Equal(t, 404, foreignRes.StatusCode)
	assertHistoryContains(t, server.URL, adminClient, messageID, true)
	laptop.expectNoMessage(t)
	phone.expectNoMessage(t)

	// An application token is not accepted for retraction: only the owner's
	// clients (or basic auth) may retract, so a push-only app can not recall.
	byApp := newJSONRequest(t, "POST", server.URL+"/message/"+fmt.Sprint(messageID)+"/retract", "")
	byApp.Header.Set("X-Gotify-Key", adminApp)
	byAppRes := doRequest(t, byApp)
	defer byAppRes.Body.Close()
	assert.Equal(t, 401, byAppRes.StatusCode)
	assertHistoryContains(t, server.URL, adminClient, messageID, true)
	laptop.expectNoMessage(t)
	phone.expectNoMessage(t)

	// Retract from the first client: both connected clients receive the event.
	retract := newJSONRequest(t, "POST", server.URL+"/message/"+fmt.Sprint(messageID)+"/retract", "")
	retract.Header.Set("X-Gotify-Key", adminClient)
	retractRes := doRequest(t, retract)
	defer retractRes.Body.Close()
	require.Equal(t, 200, retractRes.StatusCode)
	retraction := &model.MessageRetractionExternal{}
	require.NoError(t, json.NewDecoder(retractRes.Body).Decode(retraction))
	assert.Equal(t, model.MessageRetractedEventType, retraction.Type)
	assert.Equal(t, messageID, retraction.ID)
	assert.NotZero(t, retraction.Cursor)
	assert.NotZero(t, retraction.RetractedAt)

	laptop.expectRetraction(t, messageID)
	phone.expectRetraction(t, messageID)

	// The history of both clients no longer returns the message.
	assertHistoryContains(t, server.URL, adminClient, messageID, false)
	assertHistoryContains(t, server.URL, secondAdminClient, messageID, false)

	// A repeated retraction is idempotent: same response, no extra event.
	again := newJSONRequest(t, "POST", server.URL+"/message/"+fmt.Sprint(messageID)+"/retract", "")
	again.Header.Set("X-Gotify-Key", adminClient)
	againRes := doRequest(t, again)
	defer againRes.Body.Close()
	require.Equal(t, 200, againRes.StatusCode)
	againBody := &model.MessageRetractionExternal{}
	require.NoError(t, json.NewDecoder(againRes.Body).Decode(againBody))
	assert.Equal(t, retraction.Cursor, againBody.Cursor)
	laptop.expectNoMessage(t)
	phone.expectNoMessage(t)

	// The old DELETE endpoint keeps working and also retracts.
	deleteID := send("second secret")
	laptop.expectMessage(t, deleteID, "second secret")
	phone.expectMessage(t, deleteID, "second secret")
	deleteReq := newJSONRequest(t, "DELETE", server.URL+"/message/"+fmt.Sprint(deleteID), "")
	deleteReq.Header.Set("X-Gotify-Key", adminClient)
	deleteRes := doRequest(t, deleteReq)
	defer deleteRes.Body.Close()
	require.Equal(t, 200, deleteRes.StatusCode)
	laptop.expectRetraction(t, deleteID)
	phone.expectRetraction(t, deleteID)

	// The phone reconnects while offline: a message arrives and is retracted
	// before it reconnects. Afterwards its history and the retraction feed
	// converge to the state of the laptop.
	phone.Close()
	laptop.expectNoMessage(t) // no pending frame
	offlineID := send("offline secret")
	laptop.expectMessage(t, offlineID, "offline secret")

	retractOffline := newJSONRequest(t, "POST", server.URL+"/message/"+fmt.Sprint(offlineID)+"/retract", "")
	retractOffline.Header.Set("X-Gotify-Key", adminClient)
	retractOfflineRes := doRequest(t, retractOffline)
	defer retractOfflineRes.Body.Close()
	require.Equal(t, 200, retractOfflineRes.StatusCode)
	laptop.expectRetraction(t, offlineID)

	reconnected := dialStream(t, server.URL, secondAdminClient)
	defer reconnected.Close()
	assertHistoryContains(t, server.URL, secondAdminClient, offlineID, false)

	feed := getRetractions(t, server.URL, secondAdminClient)
	require.NotEmpty(t, feed.Retractions)
	cursors := map[uint]bool{}
	for _, entry := range feed.Retractions {
		assert.NotEmpty(t, entry.Type)
		assert.Equal(t, model.MessageRetractedEventType, entry.Type)
		cursors[entry.ID] = true
	}
	assert.True(t, cursors[messageID], "feed must contain the first retraction")
	assert.True(t, cursors[deleteID], "feed must contain the DELETE retraction")
	assert.True(t, cursors[offlineID], "feed must contain the offline retraction")

	// Incremental catch-up: after the cursor of the first entry only newer
	// retractions are returned.
	partial := getRetractionsSince(t, server.URL, secondAdminClient, feed.Retractions[0].Cursor)
	for _, entry := range partial.Retractions {
		assert.True(t, entry.Cursor > feed.Retractions[0].Cursor)
	}

	// The retraction event never contains the original body.
	raw := dialStream(t, server.URL, adminClient)
	defer raw.Close()
	secretID := send("super-secret-body")
	raw.expectMessage(t, secretID, "super-secret-body")
	retractSecret := newJSONRequest(t, "POST", server.URL+"/message/"+fmt.Sprint(secretID)+"/retract", "")
	retractSecret.Header.Set("X-Gotify-Key", adminClient)
	doRequest(t, retractSecret).Body.Close()
	payload := raw.nextPayload(t)
	assert.NotContains(t, payload, "super-secret-body")
	assert.NotContains(t, payload, `"message":`)
	assert.Contains(t, payload, model.MessageRetractedEventType)
}

type streamClient struct {
	t   *testing.T
	ws  *websocket.Conn
	in  chan []byte
	url string
}

func dialStream(t *testing.T, serverURL, token string) *streamClient {
	wsURL := "ws" + strings.TrimPrefix(serverURL, "http") + "/stream?token=" + token
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	client := &streamClient{t: t, ws: ws, in: make(chan []byte, 16), url: wsURL}
	go func() {
		for {
			_, payload, err := ws.ReadMessage()
			if err != nil {
				return
			}
			client.in <- append([]byte(nil), payload...)
		}
	}()
	return client
}

func (c *streamClient) Close() {
	_ = c.ws.Close()
}

func (c *streamClient) nextPayload(t *testing.T) string {
	t.Helper()
	select {
	case payload := <-c.in:
		return string(payload)
	case <-time.After(2 * time.Second):
		require.FailNow(t, "expected a websocket event")
		return ""
	}
}

func (c *streamClient) expectMessage(t *testing.T, id uint, body string) {
	t.Helper()
	payload := c.nextPayload(t)
	message := &model.MessageExternal{}
	require.NoError(t, json.Unmarshal([]byte(payload), message))
	assert.Equal(t, id, message.ID)
	assert.Equal(t, body, message.Message)
}

func (c *streamClient) expectRetraction(t *testing.T, id uint) {
	t.Helper()
	payload := c.nextPayload(t)
	event := &model.MessageRetractionExternal{}
	require.NoError(t, json.Unmarshal([]byte(payload), event))
	assert.Equal(t, model.MessageRetractedEventType, event.Type)
	assert.Equal(t, id, event.ID)
	assert.NotZero(t, event.Cursor)
	assert.NotContains(t, payload, `"message":`)
}

func (c *streamClient) expectNoMessage(t *testing.T) {
	t.Helper()
	select {
	case payload := <-c.in:
		require.FailNow(t, "expected no websocket event", string(payload))
	case <-time.After(75 * time.Millisecond):
	}
}

func createApp(t *testing.T, serverURL, user, pass, name string) string {
	t.Helper()
	req := newJSONRequest(t, "POST", serverURL+"/application", fmt.Sprintf(`{"name": %q}`, name))
	req.SetBasicAuth(user, pass)
	res := doRequest(t, req)
	defer res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
	app := &model.Application{}
	require.NoError(t, json.NewDecoder(res.Body).Decode(app))
	return app.Token
}

func createClientToken(t *testing.T, serverURL, user, pass, name string) string {
	t.Helper()
	req := newJSONRequest(t, "POST", serverURL+"/client", fmt.Sprintf(`{"name": %q}`, name))
	req.SetBasicAuth(user, pass)
	res := doRequest(t, req)
	defer res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
	client := &model.Client{}
	require.NoError(t, json.NewDecoder(res.Body).Decode(client))
	return client.Token
}

func assertHistoryContains(t *testing.T, serverURL, token string, messageID uint, expected bool) {
	t.Helper()
	req := newJSONRequest(t, "GET", serverURL+"/message?limit=200", "")
	req.Header.Set("X-Gotify-Key", token)
	res := doRequest(t, req)
	defer res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
	paged := &model.PagedMessages{}
	require.NoError(t, json.NewDecoder(res.Body).Decode(paged))
	found := false
	for _, message := range paged.Messages {
		if message.ID == messageID {
			found = true
		}
	}
	assert.Equal(t, expected, found)
}

func getRetractions(t *testing.T, serverURL, token string) *model.PagedMessageRetractions {
	return getRetractionsSince(t, serverURL, token, 0)
}

func getRetractionsSince(t *testing.T, serverURL, token string, since uint) *model.PagedMessageRetractions {
	t.Helper()
	req := newJSONRequest(t, "GET", fmt.Sprintf("%s/message/retraction?limit=200&since=%d", serverURL, since), "")
	req.Header.Set("X-Gotify-Key", token)
	res := doRequest(t, req)
	defer res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
	paged := &model.PagedMessageRetractions{}
	require.NoError(t, json.NewDecoder(res.Body).Decode(paged))
	return paged
}

func newJSONRequest(t *testing.T, method, url, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	return req
}

func doRequest(t *testing.T, req *http.Request) *http.Response {
	t.Helper()
	res, err := client.Do(req)
	require.NoError(t, err)
	return res
}
