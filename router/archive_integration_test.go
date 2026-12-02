package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// streamClient continuously reads from a websocket in the background so that
// server-side notifications never pile up on the single-entry write buffer.
type streamClient struct {
	conn *websocket.Conn
	recv chan model.MessageExternal
	done chan struct{}
}

func (s *IntegrationSuite) dialStreamClient(token string) *streamClient {
	wsURL := fmt.Sprintf("ws%s/stream?token=%s", trimScheme(s.server.URL), token)
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(s.T(), err)
	c := &streamClient{
		conn: ws,
		recv: make(chan model.MessageExternal, 64),
		done: make(chan struct{}),
	}
	go func() {
		defer close(c.done)
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			msg := new(model.MessageExternal)
			if json.Unmarshal(data, msg) == nil {
				select {
				case c.recv <- *msg:
				default:
				}
			}
		}
	}()
	return c
}

func (c *streamClient) close() {
	_ = c.conn.Close()
}

func (c *streamClient) expect(t *testing.T) model.MessageExternal {
	select {
	case msg := <-c.recv:
		return msg
	case <-time.After(5 * time.Second):
		require.Fail(t, "timed out waiting for a stream message")
		return model.MessageExternal{}
	}
}

func (c *streamClient) expectNone(t *testing.T) {
	select {
	case msg := <-c.recv:
		require.Failf(t, "unexpected stream message", "id=%d archived=%t", msg.ID, msg.Archived)
	case <-time.After(300 * time.Millisecond):
	}
}

func (c *streamClient) drain() {
	for {
		select {
		case <-c.recv:
		default:
			return
		}
	}
}

// TestArchiveEndToEnd drives the complete archive workflow over real HTTP and
// WebSocket connections with two independent client tokens, verifying message
// ids, paging, bulk-delete preservation, restore, idempotency, cross-user and
// application-token isolation, and realtime visibility.
func (s *IntegrationSuite) TestArchiveEndToEnd() {
	// two independent clients of the admin user
	clientTokenA := s.createClientToken("client-a")
	clientTokenB := s.createClientToken("client-b")

	// an application (token) of admin and an application of a second user
	appToken := s.createApplication("archive-app")
	s.createUserWithApp("other", "secret", "other-app")

	// both clients open a stream connection
	wsA := s.dialStreamClient(clientTokenA)
	defer wsA.close()
	wsB := s.dialStreamClient(clientTokenB)
	defer wsB.close()

	// four messages via the application token, ids 1..4; both realtime clients
	// receive every new message before the next one is pushed
	msgIDs := make([]uint, 0, 4)
	for i := 0; i < 4; i++ {
		msg := s.pushMessage(appToken, fmt.Sprintf("message %d", i+1))
		msgIDs = append(msgIDs, msg.ID)
		assert.Equal(s.T(), msg.ID, wsA.expect(s.T()).ID)
		assert.Equal(s.T(), msg.ID, wsB.expect(s.T()).ID)
	}
	first, second, third, fourth := msgIDs[0], msgIDs[1], msgIDs[2], msgIDs[3]

	// the default inbox of both clients contains all four, newest first
	assert.Equal(s.T(), []uint{fourth, third, second, first}, s.inboxIDs(clientTokenA))
	assert.Equal(s.T(), []uint{fourth, third, second, first}, s.inboxIDs(clientTokenB))
	// legacy clients without the archived parameter get exactly the same response
	assert.Equal(s.T(), []uint{fourth, third, second, first}, s.legacyListIDs(clientTokenA))

	// archiving is idempotent: both calls succeed and each notifies both clients
	wsA.drain()
	wsB.drain()
	s.archiveExpectStatus(http.StatusOK, clientTokenA, second)
	notification := wsA.expect(s.T())
	assert.Equal(s.T(), second, notification.ID)
	assert.True(s.T(), notification.Archived)
	notification = wsB.expect(s.T())
	assert.Equal(s.T(), second, notification.ID)
	assert.True(s.T(), notification.Archived)

	s.archiveExpectStatus(http.StatusOK, clientTokenA, second)
	notification = wsA.expect(s.T())
	assert.Equal(s.T(), second, notification.ID)
	assert.True(s.T(), notification.Archived)
	notification = wsB.expect(s.T())
	assert.Equal(s.T(), second, notification.ID)
	assert.True(s.T(), notification.Archived)

	s.archiveExpectStatus(http.StatusOK, clientTokenA, fourth)
	notification = wsA.expect(s.T())
	assert.Equal(s.T(), fourth, notification.ID)
	assert.True(s.T(), notification.Archived)
	notification = wsB.expect(s.T())
	assert.Equal(s.T(), fourth, notification.ID)
	assert.True(s.T(), notification.Archived)

	// inbox now only holds the non-archived messages, the archive holds the rest
	assert.Equal(s.T(), []uint{third, first}, s.inboxIDs(clientTokenB))
	assert.Equal(s.T(), []uint{fourth, second}, s.listIDs(clientTokenB, map[string]string{"archived": "true"}))

	// every archived message reports archived=true, inbox messages archived=false
	for _, m := range s.listMessages(clientTokenA, nil) {
		assert.False(s.T(), m.Archived, "inbox message %d must not be archived", m.ID)
	}
	for _, m := range s.listMessages(clientTokenA, map[string]string{"archived": "true"}) {
		assert.True(s.T(), m.Archived, "archived message %d must be archived", m.ID)
	}

	// another user must not be able to read or change the archive state
	req := s.authedRequest(http.MethodPost, fmt.Sprintf("message/%d/archive", first), "", "other", "secret")
	doRequestAndExpectStatus(s.T(), req, http.StatusNotFound)
	req = s.authedRequest(http.MethodPost, fmt.Sprintf("message/%d/unarchive", second), "", "other", "secret")
	doRequestAndExpectStatus(s.T(), req, http.StatusNotFound)

	// an application token must not be able to change archive state either
	req = s.tokenRequest(http.MethodPost, fmt.Sprintf("message/%d/archive", first), "", appToken)
	doRequestAndExpectStatus(s.T(), req, http.StatusUnauthorized)
	s.db.AssertMessageArchived(first, false)
	s.db.AssertMessageArchived(second, true)

	// bulk delete only removes non-archived messages
	req = s.tokenRequest(http.MethodDelete, "message", "", clientTokenA)
	doRequestAndExpectStatus(s.T(), req, http.StatusOK)
	s.db.AssertMessageNotExist(first, third)
	s.db.AssertMessageExist(second)
	s.db.AssertMessageExist(fourth)

	// the archive list survives the bulk delete with stable ids
	assert.Equal(s.T(), []uint{fourth, second}, s.listIDs(clientTokenB, map[string]string{"archived": "true"}))
	assert.Empty(s.T(), s.inboxIDs(clientTokenA))

	// an archived message can be deleted individually
	req = s.tokenRequest(http.MethodDelete, fmt.Sprintf("message/%d", fourth), "", clientTokenA)
	doRequestAndExpectStatus(s.T(), req, http.StatusOK)
	s.db.AssertMessageNotExist(fourth)
	assert.Equal(s.T(), []uint{second}, s.listIDs(clientTokenB, map[string]string{"archived": "true"}))

	// restoring is idempotent and makes the message visible in the inbox again
	wsA.drain()
	wsB.drain()
	req = s.tokenRequest(http.MethodPost, fmt.Sprintf("message/%d/unarchive", second), "", clientTokenB)
	doRequestAndExpectStatus(s.T(), req, http.StatusOK)
	notification = wsB.expect(s.T())
	assert.Equal(s.T(), second, notification.ID)
	assert.False(s.T(), notification.Archived)
	notification = wsA.expect(s.T())
	assert.Equal(s.T(), second, notification.ID)
	assert.False(s.T(), notification.Archived)

	req = s.tokenRequest(http.MethodPost, fmt.Sprintf("message/%d/unarchive", second), "", clientTokenB)
	doRequestAndExpectStatus(s.T(), req, http.StatusOK)
	notification = wsB.expect(s.T())
	assert.Equal(s.T(), second, notification.ID)
	assert.False(s.T(), notification.Archived)
	notification = wsA.expect(s.T())
	assert.Equal(s.T(), second, notification.ID)
	assert.False(s.T(), notification.Archived)

	assert.Equal(s.T(), []uint{second}, s.inboxIDs(clientTokenA))
	assert.Empty(s.T(), s.listIDs(clientTokenA, map[string]string{"archived": "true"}))

	// no stray notifications remain
	wsA.expectNone(s.T())
	wsB.expectNone(s.T())

	// paging: create enough archived messages to force multiple pages and follow the next link
	wsA.drain()
	wsB.drain()
	for i := 0; i < 5; i++ {
		m := s.pushMessage(appToken, fmt.Sprintf("paged %d", i))
		assert.Equal(s.T(), m.ID, wsA.expect(s.T()).ID)
		assert.Equal(s.T(), m.ID, wsB.expect(s.T()).ID)
		s.archiveExpectStatus(http.StatusOK, clientTokenA, m.ID)
		assert.True(s.T(), wsA.expect(s.T()).Archived)
		assert.True(s.T(), wsB.expect(s.T()).Archived)
	}

	seen := s.collectArchivedPages(clientTokenB, 2)
	// the earlier archived messages were individually deleted or restored, so
	// only the five newly archived messages remain, spread over several pages
	assert.Len(s.T(), seen, 5)
	// ids must be strictly decreasing across pages
	for i := 1; i < len(seen); i++ {
		assert.Greater(s.T(), seen[i-1], seen[i])
	}

	// an archive-scoped bulk delete removes only archived messages and keeps
	// the restored inbox message untouched
	req = s.tokenRequest(http.MethodDelete, "message?archived=true", "", clientTokenA)
	doRequestAndExpectStatus(s.T(), req, http.StatusOK)
	assert.Empty(s.T(), s.listIDs(clientTokenA, map[string]string{"archived": "true"}))
	assert.Equal(s.T(), []uint{second}, s.inboxIDs(clientTokenA))
}

func (s *IntegrationSuite) createClientToken(name string) string {
	req := s.newRequest(http.MethodPost, "client", fmt.Sprintf(`{"name":%q}`, name))
	req.SetBasicAuth("admin", "pw")
	res, err := client.Do(req)
	require.NoError(s.T(), err)
	defer res.Body.Close()
	require.Equal(s.T(), http.StatusOK, res.StatusCode)
	created := new(model.Client)
	require.NoError(s.T(), json.NewDecoder(res.Body).Decode(created))
	return created.Token
}

func (s *IntegrationSuite) createApplication(name string) string {
	req := s.newRequest(http.MethodPost, "application", fmt.Sprintf(`{"name":%q}`, name))
	req.SetBasicAuth("admin", "pw")
	res, err := client.Do(req)
	require.NoError(s.T(), err)
	defer res.Body.Close()
	require.Equal(s.T(), http.StatusOK, res.StatusCode)
	created := new(model.Application)
	require.NoError(s.T(), json.NewDecoder(res.Body).Decode(created))
	return created.Token
}

func (s *IntegrationSuite) createUserWithApp(name, pass, appName string) string {
	req := s.newRequest(http.MethodPost, "user", fmt.Sprintf(`{"name":%q,"pass":%q}`, name, pass))
	req.SetBasicAuth("admin", "pw")
	doRequestAndExpectStatus(s.T(), req, http.StatusOK)

	req = s.newRequest(http.MethodPost, "application", fmt.Sprintf(`{"name":%q}`, appName))
	req.SetBasicAuth(name, pass)
	res, err := client.Do(req)
	require.NoError(s.T(), err)
	defer res.Body.Close()
	require.Equal(s.T(), http.StatusOK, res.StatusCode)
	created := new(model.Application)
	require.NoError(s.T(), json.NewDecoder(res.Body).Decode(created))
	return created.Token
}

func (s *IntegrationSuite) pushMessage(appToken, text string) *model.MessageExternal {
	req := s.newRequest(http.MethodPost, "message", fmt.Sprintf(`{"message":%q,"title":%q}`, text, text))
	req.Header.Set("X-Gotify-Key", appToken)
	res, err := client.Do(req)
	require.NoError(s.T(), err)
	defer res.Body.Close()
	require.Equal(s.T(), http.StatusOK, res.StatusCode)
	msg := new(model.MessageExternal)
	require.NoError(s.T(), json.NewDecoder(res.Body).Decode(msg))
	return msg
}

func (s *IntegrationSuite) tokenRequest(method, path, body, token string) *http.Request {
	req := s.newRequest(method, path, body)
	req.Header.Set("X-Gotify-Key", token)
	return req
}

func (s *IntegrationSuite) authedRequest(method, path, body, user, pass string) *http.Request {
	req := s.newRequest(method, path, body)
	req.SetBasicAuth(user, pass)
	return req
}

func (s *IntegrationSuite) archiveExpectStatus(expected int, token string, id uint) {
	req := s.tokenRequest(http.MethodPost, fmt.Sprintf("message/%d/archive", id), "", token)
	doRequestAndExpectStatus(s.T(), req, expected)
}

func (s *IntegrationSuite) listMessages(token string, query map[string]string) []*model.MessageExternal {
	path := "message"
	if len(query) > 0 {
		path += "?" + encodeQuery(query)
	}
	req := s.tokenRequest(http.MethodGet, path, "", token)
	res, err := client.Do(req)
	require.NoError(s.T(), err)
	defer res.Body.Close()
	require.Equal(s.T(), http.StatusOK, res.StatusCode)
	paged := new(model.PagedMessages)
	require.NoError(s.T(), json.NewDecoder(res.Body).Decode(paged))
	return paged.Messages
}

func (s *IntegrationSuite) listIDs(token string, query map[string]string) []uint {
	return idsOf(s.listMessages(token, query))
}

func (s *IntegrationSuite) inboxIDs(token string) []uint {
	return s.listIDs(token, nil)
}

func (s *IntegrationSuite) legacyListIDs(token string) []uint {
	// old clients only know limit/since, never send archived
	req := s.tokenRequest(http.MethodGet, "message?limit=100", "", token)
	res, err := client.Do(req)
	require.NoError(s.T(), err)
	defer res.Body.Close()
	require.Equal(s.T(), http.StatusOK, res.StatusCode)
	paged := new(model.PagedMessages)
	require.NoError(s.T(), json.NewDecoder(res.Body).Decode(paged))
	return idsOf(paged.Messages)
}

func (s *IntegrationSuite) collectArchivedPages(token string, limit int) []uint {
	var ids []uint
	path := fmt.Sprintf("message?archived=true&limit=%d", limit)
	for {
		req := s.tokenRequest(http.MethodGet, path, "", token)
		res, err := client.Do(req)
		require.NoError(s.T(), err)
		paged := new(model.PagedMessages)
		require.NoError(s.T(), json.NewDecoder(res.Body).Decode(paged))
		res.Body.Close()
		ids = append(ids, idsOf(paged.Messages)...)
		if paged.Paging.Next == "" {
			return ids
		}
		// the next link must preserve the archived filter
		assert.Contains(s.T(), paged.Paging.Next, "archived=true")
		path = paged.Paging.Next[1:]
	}
}

func idsOf(msgs []*model.MessageExternal) []uint {
	ids := make([]uint, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
	}
	return ids
}

func encodeQuery(query map[string]string) string {
	result := ""
	for k, v := range query {
		if result != "" {
			result += "&"
		}
		result += k + "=" + v
	}
	return result
}

func trimScheme(httpURL string) string {
	// http://host:port -> ://host:port, prefixed with ws by the caller
	return httpURL[len("http"):]
}

func doRequestAndExpectStatus(t *testing.T, req *http.Request, expected int) {
	res, err := client.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	assert.Equal(t, expected, res.StatusCode)
}
