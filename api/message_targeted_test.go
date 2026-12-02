package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestTargetedMessageSuite(t *testing.T) {
	suite.Run(t, new(TargetedMessageSuite))
}

type targetedNotification struct {
	userID    uint
	clientIDs []uint
	message   *model.MessageExternal
}

// TargetedMessageSuite verifies client-targeted publishing: validation, notification
// target sets, per-client history visibility and behavior on client deletion.
type TargetedMessageSuite struct {
	suite.Suite
	db            *testdb.Database
	a             *MessageAPI
	mu            sync.Mutex
	notifications []targetedNotification
}

func (s *TargetedMessageSuite) BeforeTest(string, string) {
	mode.Set(mode.TestDev)
	s.db = testdb.NewDB(s.T())
	s.notifications = nil
	s.a = &MessageAPI{DB: s.db, Notifier: s}
}

func (s *TargetedMessageSuite) AfterTest(string, string) {
	s.db.Close()
}

func (s *TargetedMessageSuite) Notify(userID uint, clientIDs []uint, msg *model.MessageExternal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifications = append(s.notifications, targetedNotification{userID: userID, clientIDs: clientIDs, message: msg})
}

func (s *TargetedMessageSuite) notified() []targetedNotification {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]targetedNotification(nil), s.notifications...)
}

func (s *TargetedMessageSuite) newCtx() (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	return ctx, recorder
}

func (s *TargetedMessageSuite) postMessage(ctx *gin.Context, recorder *httptest.ResponseRecorder, body string) {
	ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.CreateMessage(ctx)
}

func (s *TargetedMessageSuite) postMessageAsApp(app *model.Application, body string) *httptest.ResponseRecorder {
	ctx, recorder := s.newCtx()
	auth.RegisterApplication(ctx, app)
	s.postMessage(ctx, recorder, body)
	return recorder
}

// historyOf returns the ids of all messages visible to the given client (GET /message).
func (s *TargetedMessageSuite) historyOf(client *model.Client) []uint {
	ctx, recorder := s.newCtx()
	auth.RegisterClient(ctx, client)
	ctx.Request = httptest.NewRequest("GET", "/message", nil)
	s.a.GetMessages(ctx)
	require.Equal(s.T(), 200, recorder.Code)
	return messageIDs(recorder)
}

// appHistoryOf returns the ids of all messages of the app visible to the given client
// (GET /application/{id}/message).
func (s *TargetedMessageSuite) appHistoryOf(client *model.Client, appID uint) []uint {
	ctx, recorder := s.newCtx()
	auth.RegisterClient(ctx, client)
	ctx.Params = gin.Params{{Key: "id", Value: fmt.Sprint(appID)}}
	ctx.Request = httptest.NewRequest("GET", fmt.Sprintf("/application/%d/message", appID), nil)
	s.a.GetMessagesWithApplication(ctx)
	require.Equal(s.T(), 200, recorder.Code)
	return messageIDs(recorder)
}

// basicAuthHistory returns the ids of all messages visible without a client identity (basic auth).
func (s *TargetedMessageSuite) basicAuthHistory(userID uint) []uint {
	ctx, recorder := s.newCtx()
	test.WithUser(ctx, userID)
	ctx.Request = httptest.NewRequest("GET", "/message", nil)
	s.a.GetMessages(ctx)
	require.Equal(s.T(), 200, recorder.Code)
	return messageIDs(recorder)
}

func messageIDs(recorder *httptest.ResponseRecorder) []uint {
	paged := &model.PagedMessages{}
	if err := json.Unmarshal(recorder.Body.Bytes(), paged); err != nil {
		panic(err)
	}
	ids := make([]uint, 0, len(paged.Messages))
	for _, msg := range paged.Messages {
		ids = append(ids, msg.ID)
	}
	return ids
}

func (s *TargetedMessageSuite) messageIDsOfApp(appID uint) []uint {
	msgs, err := s.db.GetMessagesByApplication(appID)
	require.NoError(s.T(), err)
	ids := make([]uint, 0, len(msgs))
	for _, msg := range msgs {
		ids = append(ids, msg.ID)
	}
	return ids
}

func (s *TargetedMessageSuite) targetRows(messageID uint) []uint {
	var rows []model.MessageClient
	require.NoError(s.T(), s.db.DB.Where("message_id = ?", messageID).Find(&rows).Error)
	ids := make([]uint, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ClientID)
	}
	return ids
}

func (s *TargetedMessageSuite) Test_CreateMessage_targeted_deliversOnlyToTargets() {
	user := s.db.User(4)
	app := user.NewAppWithToken(7, "app-token")
	client1 := user.NewClientWithToken(1, "client-token-1")
	client2 := user.NewClientWithToken(2, "client-token-2")
	untargeted := user.NewClientWithToken(3, "client-token-3")
	otherUser := s.db.User(5)
	otherClient := otherUser.NewClientWithToken(9, "other-client-token")

	recorder := s.postMessageAsApp(app, `{"message": "device alert", "clientids": [1, 2]}`)
	require.Equal(s.T(), 200, recorder.Code)

	// the notification carries exactly the requested target set
	notifications := s.notified()
	require.Len(s.T(), notifications, 1)
	assert.Equal(s.T(), uint(4), notifications[0].userID)
	assert.ElementsMatch(s.T(), []uint{1, 2}, notifications[0].clientIDs)
	msgID := notifications[0].message.ID

	// the target set is persisted
	assert.ElementsMatch(s.T(), []uint{1, 2}, s.targetRows(msgID))

	// targeted clients see the message in their history, everyone else does not
	assert.Equal(s.T(), []uint{msgID}, s.historyOf(client1))
	assert.Equal(s.T(), []uint{msgID}, s.historyOf(client2))
	assert.Empty(s.T(), s.historyOf(untargeted))
	assert.Empty(s.T(), s.historyOf(otherClient))
	assert.Empty(s.T(), s.basicAuthHistory(4))

	// same for the per-application history
	assert.Equal(s.T(), []uint{msgID}, s.appHistoryOf(client1, 7))
	assert.Equal(s.T(), []uint{msgID}, s.appHistoryOf(client2, 7))
	assert.Empty(s.T(), s.appHistoryOf(untargeted, 7))
}

func (s *TargetedMessageSuite) Test_CreateMessage_withoutTargets_keepsBroadcastSemantics() {
	user := s.db.User(4)
	app := user.NewAppWithToken(7, "app-token")
	client1 := user.NewClientWithToken(1, "client-token-1")
	client2 := user.NewClientWithToken(2, "client-token-2")

	recorder := s.postMessageAsApp(app, `{"message": "broadcast"}`)
	require.Equal(s.T(), 200, recorder.Code)

	notifications := s.notified()
	require.Len(s.T(), notifications, 1)
	assert.Empty(s.T(), notifications[0].clientIDs)
	msgID := notifications[0].message.ID

	assert.Empty(s.T(), s.targetRows(msgID))
	assert.Equal(s.T(), []uint{msgID}, s.historyOf(client1))
	assert.Equal(s.T(), []uint{msgID}, s.historyOf(client2))
	assert.Equal(s.T(), []uint{msgID}, s.basicAuthHistory(4))
}

func (s *TargetedMessageSuite) Test_CreateMessage_targeted_invalidTargetsRejectedUniformly() {
	user := s.db.User(4)
	app := user.NewAppWithToken(7, "app-token")
	user.NewClientWithToken(1, "client-token-1")
	s.db.User(5).NewClientWithToken(9, "other-client-token")

	invalidBodies := map[string]string{
		"unknown client id":            `{"message": "m", "clientids": [1337]}`,
		"client of another user":       `{"message": "m", "clientids": [9]}`,
		"duplicate client ids":         `{"message": "m", "clientids": [1, 1]}`,
		"valid mixed with unknown":     `{"message": "m", "clientids": [1, 1337]}`,
		"valid mixed with foreign":     `{"message": "m", "clientids": [1, 9]}`,
		"valid mixed with duplicated":  `{"message": "m", "clientids": [1, 2, 2]}`,
		"zero is not a valid client":   `{"message": "m", "clientids": [0]}`,
		"duplicate across valid pairs": `{"message": "m", "clientids": [1, 1, 9]}`,
	}
	for name, body := range invalidBodies {
		recorder := s.postMessageAsApp(app, body)
		assert.Equal(s.T(), 400, recorder.Code, name)
	}

	// no half messages: nothing was persisted and nothing was notified
	assert.Empty(s.T(), s.messageIDsOfApp(7))
	assert.Empty(s.T(), s.notified())
}

func (s *TargetedMessageSuite) Test_CreateMessage_targeted_viaClientToken() {
	user := s.db.User(4)
	user.NewAppWithToken(7, "app-token")
	client1 := user.NewClientWithToken(1, "client-token-1")
	publisher := user.NewClientWithToken(2, "client-token-2")

	ctx, recorder := s.newCtx()
	auth.RegisterClient(ctx, publisher)
	s.postMessage(ctx, recorder, `{"appid": 7, "message": "m", "clientids": [1]}`)
	require.Equal(s.T(), 200, recorder.Code)

	notifications := s.notified()
	require.Len(s.T(), notifications, 1)
	assert.Equal(s.T(), []uint{1}, notifications[0].clientIDs)
	assert.Equal(s.T(), []uint{notifications[0].message.ID}, s.historyOf(client1))
	assert.Empty(s.T(), s.historyOf(publisher))
}

func (s *TargetedMessageSuite) Test_TargetedMessage_deletedClient_doesNotLeakToReusedIdentity() {
	user := s.db.User(4)
	app := user.NewAppWithToken(7, "app-token")
	client1 := user.NewClientWithToken(1, "client-token-1")
	client2 := user.NewClientWithToken(2, "client-token-2")

	recorder := s.postMessageAsApp(app, `{"message": "for client 1", "clientids": [1]}`)
	require.Equal(s.T(), 200, recorder.Code)
	require.Len(s.T(), s.notified(), 1)
	msgID := s.notified()[0].message.ID
	require.Equal(s.T(), []uint{msgID}, s.historyOf(client1))

	// deleting the client removes its message targets
	require.NoError(s.T(), s.db.DeleteClientByID(1))
	assert.Empty(s.T(), s.targetRows(msgID))

	// the orphaned targeted message is visible to no one, it does not fall back to broadcast
	assert.Empty(s.T(), s.historyOf(client2))
	assert.Empty(s.T(), s.basicAuthHistory(4))
	s.db.AssertMessageExist(msgID)

	// a new client reusing the old id must not see the old targeted message
	reused := user.NewClientWithToken(1, "client-token-reused")
	assert.Empty(s.T(), s.historyOf(reused))
	assert.Empty(s.T(), s.appHistoryOf(reused, 7))

	// new broadcasts are still delivered to the reused identity
	recorder = s.postMessageAsApp(app, `{"message": "broadcast"}`)
	require.Equal(s.T(), 200, recorder.Code)
	require.Len(s.T(), s.notified(), 2)
	assert.Equal(s.T(), []uint{s.notified()[1].message.ID}, s.historyOf(reused))
}

func (s *TargetedMessageSuite) Test_TargetedMessage_concurrentPublish_targetSetsAndPersistentReads() {
	user := s.db.User(4)
	app := user.NewAppWithToken(7, "app-token")
	client1 := user.NewClientWithToken(1, "client-token-1")
	client2 := user.NewClientWithToken(2, "client-token-2")
	otherUser := s.db.User(5)
	otherApp := otherUser.NewAppWithToken(8, "other-app-token")
	otherClient := otherUser.NewClientWithToken(3, "other-client-token")

	const rounds = 30
	var wg sync.WaitGroup
	publish := func(app *model.Application, body string) {
		defer wg.Done()
		ctx, recorder := s.newCtx()
		auth.RegisterApplication(ctx, app)
		s.postMessage(ctx, recorder, body)
		assert.Equal(s.T(), 200, recorder.Code)
	}
	for i := 0; i < rounds; i++ {
		wg.Add(4)
		go publish(app, `{"message": "only-one", "clientids": [1]}`)
		go publish(app, `{"message": "only-two", "clientids": [2]}`)
		go publish(app, `{"message": "both", "clientids": [1, 2]}`)
		go publish(otherApp, `{"message": "other", "clientids": [3]}`)
	}
	wg.Wait()

	// every publish produced exactly one notification with the requested target set
	var ones, twos, boths, others int
	for _, n := range s.notified() {
		switch {
		case n.userID == 4 && fmt.Sprint(n.clientIDs) == "[1]":
			ones++
		case n.userID == 4 && fmt.Sprint(n.clientIDs) == "[2]":
			twos++
		case n.userID == 4 && fmt.Sprint(n.clientIDs) == "[1 2]":
			boths++
		case n.userID == 5 && fmt.Sprint(n.clientIDs) == "[3]":
			others++
		default:
			s.T().Fatalf("unexpected notification: %+v", n)
		}
	}
	assert.Equal(s.T(), rounds, ones)
	assert.Equal(s.T(), rounds, twos)
	assert.Equal(s.T(), rounds, boths)
	assert.Equal(s.T(), rounds, others)

	// persistent reads: each client's history contains exactly its expected share
	assert.Len(s.T(), s.historyOf(client1), 2*rounds)
	assert.Len(s.T(), s.historyOf(client2), 2*rounds)
	assert.Len(s.T(), s.historyOf(otherClient), rounds)
	assert.Empty(s.T(), s.basicAuthHistory(4))
	assert.Empty(s.T(), s.basicAuthHistory(5))

	// all messages are persisted with exactly one target row per requested target
	assert.Len(s.T(), s.messageIDsOfApp(7), 3*rounds)
	assert.Len(s.T(), s.messageIDsOfApp(8), rounds)
	var rowCount int64
	require.NoError(s.T(), s.db.DB.Model(&model.MessageClient{}).Count(&rowCount).Error)
	assert.Equal(s.T(), int64(5*rounds), rowCount)
}
