package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readNotifierRecorder records read-sync events broadcast by the handler.
type readNotifierRecorder struct {
	mu     sync.Mutex
	events []*model.MessageReadEvent
}

func (r *readNotifierRecorder) NotifyMessageRead(userID uint, event *model.MessageReadEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := *event
	copied.Changes = append([]model.MessageReadChange(nil), event.Changes...)
	r.events = append(r.events, &copied)
}

func (r *readNotifierRecorder) snapshot() []*model.MessageReadEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*model.MessageReadEvent(nil), r.events...)
}

func newReadTestContext(method, target, body string) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	ctx.Request = req
	return ctx, recorder
}

func decodeReadResponse(t *testing.T, recorder *httptest.ResponseRecorder) *model.MarkMessagesReadResponse {
	t.Helper()
	var resp model.MarkMessagesReadResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &resp))
	return &resp
}

func TestMarkMessagesRead_HappyPathIdempotentAndNotifiesOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := testdb.NewDB(t)
	defer db.Close()

	app := db.User(5).App(1)
	app.NewMessage(1)
	app.NewMessage(2)

	notifier := &readNotifierRecorder{}
	a := &MessageAPI{DB: db, ReadStateNotifier: notifier}

	// First mark of both messages: 200, two states, one broadcast event.
	ctx, rec := newReadTestContext(http.MethodPost, "/message/read", `{"ids":[1,2]}`)
	test.WithUser(ctx, 5)
	a.MarkMessagesRead(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	resp := decodeReadResponse(t, rec)
	require.Len(t, resp.Reads, 2)
	assert.Equal(t, []uint{1, 2}, []uint{resp.Reads[0].MessageID, resp.Reads[1].MessageID})
	assert.True(t, resp.Reads[0].Cursor > 0)
	assert.Equal(t, resp.Reads[0].Cursor+1, resp.Reads[1].Cursor)
	assert.Equal(t, resp.Reads[1].Cursor, resp.Cursor)

	events := notifier.snapshot()
	require.Len(t, events, 1)
	assert.Equal(t, uint(5), events[0].UserID)
	assert.Equal(t, model.MessageReadEventName, events[0].Event)
	require.Len(t, events[0].Changes, 2)
	assert.Equal(t, uint(1), events[0].Changes[0].MessageID)
	assert.Equal(t, resp.Reads[0].Cursor, events[0].Changes[0].Cursor)
	assert.Equal(t, resp.Cursor, events[0].Cursor)

	// Repeating the exact same mark is idempotent: 200, same cursors, no new event.
	ctx, rec = newReadTestContext(http.MethodPost, "/message/read", `{"ids":[2,1,1]}`)
	test.WithUser(ctx, 5)
	a.MarkMessagesRead(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	repeat := decodeReadResponse(t, rec)
	require.Len(t, repeat.Reads, 2)
	assert.Equal(t, resp.Reads[0].Cursor, repeat.Reads[0].Cursor)
	assert.Equal(t, resp.Reads[1].Cursor, repeat.Reads[1].Cursor)
	assert.Len(t, notifier.snapshot(), 1, "idempotent re-mark must not broadcast again")

	// The storage layer holds exactly one row per (user, message).
	states, err := db.GetMessageReadStatesByMessages(5, []uint{1, 2})
	require.NoError(t, err)
	require.Len(t, states, 2)
}

func TestMarkMessageRead_SingleRouteAndAlternativeKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := testdb.NewDB(t)
	defer db.Close()
	db.User(7).App(3).NewMessage(9)

	notifier := &readNotifierRecorder{}
	a := &MessageAPI{DB: db, ReadStateNotifier: notifier}

	// Singular path handler POST /message/:id/read.
	ctx, rec := newReadTestContext(http.MethodPost, "/message/read/9", "")
	ctx.Params = gin.Params{{Key: "id", Value: "9"}}
	test.WithUser(ctx, 7)
	a.MarkMessageRead(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	resp := decodeReadResponse(t, rec)
	require.Len(t, resp.Reads, 1)
	assert.Equal(t, uint(9), resp.Reads[0].MessageID)
	require.Len(t, notifier.snapshot(), 1)

	// The messageIds alias and the id scalar also work, and re-marking is silent.
	ctx, rec = newReadTestContext(http.MethodPost, "/message/read", `{"messageIds":[9]}`)
	test.WithUser(ctx, 7)
	a.MarkMessagesRead(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Len(t, notifier.snapshot(), 1)

	ctx, rec = newReadTestContext(http.MethodPost, "/message/read", `{"id":9}`)
	test.WithUser(ctx, 7)
	a.MarkMessagesRead(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Len(t, notifier.snapshot(), 1)
}

func TestMarkMessagesRead_RejectsForeignAndUnknownMessages(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := testdb.NewDB(t)
	defer db.Close()

	// user 5 owns message 1; user 6 owns message 2.
	app5 := db.User(5).App(1)
	app5.NewMessage(1)
	app6 := db.User(6).App(2)
	app6.NewMessage(2)

	a := &MessageAPI{DB: db, ReadStateNotifier: &readNotifierRecorder{}}

	// User 6 cannot mark user 5's message.
	ctx, rec := newReadTestContext(http.MethodPost, "/message/read", `{"ids":[1]}`)
	test.WithUser(ctx, 6)
	a.MarkMessagesRead(ctx)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// User 5 cannot mark user 6's message via the singular route.
	ctx, rec = newReadTestContext(http.MethodPost, "/message/read/2", "")
	ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	test.WithUser(ctx, 5)
	a.MarkMessageRead(ctx)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Unknown id.
	ctx, rec = newReadTestContext(http.MethodPost, "/message/read", `{"ids":[999]}`)
	test.WithUser(ctx, 5)
	a.MarkMessagesRead(ctx)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Mixed valid + foreign writes nothing (validate-before-write).
	ctx, rec = newReadTestContext(http.MethodPost, "/message/read", `{"ids":[1,2]}`)
	test.WithUser(ctx, 5)
	a.MarkMessagesRead(ctx)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	states, err := db.GetMessageReadStatesByMessages(5, []uint{1, 2})
	require.NoError(t, err)
	assert.Empty(t, states)

	// Empty / malformed requests are 400.
	ctx, rec = newReadTestContext(http.MethodPost, "/message/read", `{"ids":[]}`)
	test.WithUser(ctx, 5)
	a.MarkMessagesRead(ctx)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	ctx, rec = newReadTestContext(http.MethodPost, "/message/read", `not-json`)
	test.WithUser(ctx, 5)
	a.MarkMessagesRead(ctx)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// No read state was created for either user by the rejected attempts.
	feed5, err := db.GetMessageReadChangesSince(5, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, feed5)
	feed6, err := db.GetMessageReadChangesSince(6, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, feed6)
}

func TestMarkMessagesRead_NilNotifierDoesNotPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := testdb.NewDB(t)
	defer db.Close()
	db.User(1).App(1).NewMessage(1)

	a := &MessageAPI{DB: db} // ReadStateNotifier intentionally nil
	ctx, rec := newReadTestContext(http.MethodPost, "/message/read", `{"ids":[1]}`)
	test.WithUser(ctx, 1)
	a.MarkMessagesRead(ctx)
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestGetMessageReads_CursorPagingAndCatchUp(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := testdb.NewDB(t)
	defer db.Close()
	app := db.User(3).App(1)
	for _, id := range []uint{10, 20, 30} {
		app.NewMessage(id)
	}
	a := &MessageAPI{DB: db}

	// Seed read changes in cursor order via the handler.
	for _, body := range []string{`{"ids":[10]}`, `{"ids":[20]}`, `{"ids":[30]}`} {
		ctx, rec := newReadTestContext(http.MethodPost, "/message/read", body)
		test.WithUser(ctx, 3)
		a.MarkMessagesRead(ctx)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}

	// First page with limit=2: two oldest changes and a next link.
	ctx, rec := newReadTestContext(http.MethodGet, "/message/read?limit=2", "")
	test.WithUser(ctx, 3)
	a.GetMessageReads(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var page model.PagedMessageReads
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Len(t, page.Reads, 2)
	assert.Equal(t, []uint{10, 20}, []uint{page.Reads[0].MessageID, page.Reads[1].MessageID})
	assert.NotEmpty(t, page.Paging.Next)
	assert.Equal(t, page.Reads[1].Cursor, page.Paging.Since)
	assert.Equal(t, 2, page.Paging.Limit)

	// Follow the cursor (the Next link carries path + query).
	nextTarget := page.Paging.Next
	ctx, rec = newReadTestContext(http.MethodGet, nextTarget, "")
	test.WithUser(ctx, 3)
	a.GetMessageReads(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var last model.PagedMessageReads
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &last))
	require.Len(t, last.Reads, 1)
	assert.Equal(t, uint(30), last.Reads[0].MessageID)
	assert.Empty(t, last.Paging.Next)

	// since-cursor catch-up returns only later changes.
	ctx, rec = newReadTestContext(http.MethodGet, "/message/read?since="+strconv.FormatUint(uint64(page.Reads[0].Cursor), 10), "")
	test.WithUser(ctx, 3)
	a.GetMessageReads(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var catchUp model.PagedMessageReads
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &catchUp))
	require.Len(t, catchUp.Reads, 2)
	assert.Equal(t, []uint{20, 30}, []uint{catchUp.Reads[0].MessageID, catchUp.Reads[1].MessageID})

	// Another user sees an empty feed.
	ctx, rec = newReadTestContext(http.MethodGet, "/message/read", "")
	test.WithUser(ctx, 99)
	a.GetMessageReads(ctx)
	require.Equal(t, http.StatusOK, rec.Code)
	var empty model.PagedMessageReads
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &empty))
	assert.Empty(t, empty.Reads)
}
