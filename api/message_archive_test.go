package api

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

func TestArchiveSuite(t *testing.T) {
	suite.Run(t, new(ArchiveSuite))
}

type ArchiveSuite struct {
	suite.Suite
	db              *testdb.Database
	a               *MessageAPI
	ctx             *gin.Context
	recorder        *httptest.ResponseRecorder
	notifiedMessage *model.MessageExternal
}

func (s *ArchiveSuite) BeforeTest(string, string) {
	mode.Set(mode.TestDev)
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/irrelevant", nil)
	s.db = testdb.NewDB(s.T())
	s.notifiedMessage = nil
	s.a = &MessageAPI{DB: s.db, Notifier: s}
}

func (s *ArchiveSuite) AfterTest(string, string) {
	s.db.Close()
}

func (s *ArchiveSuite) Notify(_ uint, msg *model.MessageExternal) {
	s.notifiedMessage = msg
}

func (s *ArchiveSuite) archive(id uint) {
	s.ctx.Params = gin.Params{{Key: "id", Value: itoa(id)}}
	s.a.ArchiveMessage(s.ctx)
}

func (s *ArchiveSuite) unarchive(id uint) {
	s.ctx.Params = gin.Params{{Key: "id", Value: itoa(id)}}
	s.a.UnarchiveMessage(s.ctx)
}

func (s *ArchiveSuite) Test_ArchiveMessage() {
	msg := s.db.User(6).App(1).NewMessage(50)
	assert.False(s.T(), msg.Archived)

	test.WithUser(s.ctx, 6)
	s.archive(50)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageArchived(50, true)
	if assert.NotNil(s.T(), s.notifiedMessage) {
		assert.Equal(s.T(), uint(50), s.notifiedMessage.ID)
		assert.True(s.T(), s.notifiedMessage.Archived)
	}

	// the inbox must no longer contain the message
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/message", nil)
	test.WithUser(s.ctx, 6)
	s.a.GetMessages(s.ctx)
	inbox := decodePaged(s.T(), s.recorder)
	assert.Empty(s.T(), inbox.Messages)

	// the archive list must contain it
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/message?archived=true", nil)
	test.WithUser(s.ctx, 6)
	s.a.GetMessages(s.ctx)
	archived := decodePaged(s.T(), s.recorder)
	assert.Len(s.T(), archived.Messages, 1)
	assert.Equal(s.T(), uint(50), archived.Messages[0].ID)
	assert.True(s.T(), archived.Messages[0].Archived)
}

func (s *ArchiveSuite) Test_ArchiveMessage_isIdempotent() {
	s.db.User(6).App(1).Message(50)

	test.WithUser(s.ctx, 6)
	s.archive(50)
	assert.Equal(s.T(), 200, s.recorder.Code)

	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/irrelevant", nil)
	test.WithUser(s.ctx, 6)
	s.archive(50)
	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageArchived(50, true)
}

func (s *ArchiveSuite) Test_UnarchiveMessage_restoresToInbox() {
	s.db.User(6).App(1).ArchivedMessage(50)

	test.WithUser(s.ctx, 6)
	s.unarchive(50)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageArchived(50, false)
	if assert.NotNil(s.T(), s.notifiedMessage) {
		assert.False(s.T(), s.notifiedMessage.Archived)
	}

	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/message", nil)
	test.WithUser(s.ctx, 6)
	s.a.GetMessages(s.ctx)
	inbox := decodePaged(s.T(), s.recorder)
	assert.Len(s.T(), inbox.Messages, 1)
	assert.Equal(s.T(), uint(50), inbox.Messages[0].ID)
}

func (s *ArchiveSuite) Test_UnarchiveMessage_isIdempotent() {
	s.db.User(6).App(1).Message(50)

	test.WithUser(s.ctx, 6)
	s.unarchive(50)
	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageArchived(50, false)
}

func (s *ArchiveSuite) Test_ArchiveMessage_notExistingID() {
	s.db.User(1).App(5).Message(55)

	test.WithUser(s.ctx, 1)
	s.archive(1)
	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *ArchiveSuite) Test_ArchiveMessage_invalidID() {
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "string"}}
	s.a.ArchiveMessage(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *ArchiveSuite) Test_ArchiveMessage_otherUser_getsNotFoundAndStateUnchanged() {
	s.db.User(1).App(10).Message(100)
	s.db.User(2)

	test.WithUser(s.ctx, 2)
	s.archive(100)

	assert.Equal(s.T(), 404, s.recorder.Code)
	s.db.AssertMessageArchived(100, false)
	assert.Nil(s.T(), s.notifiedMessage)
}

func (s *ArchiveSuite) Test_DeleteMessages_keepsArchivedMessages() {
	userBuilder := s.db.User(4)
	userBuilder.App(5).Message(5).Message(6)
	userBuilder.App(2).ArchivedMessage(7).Message(8)
	s.db.User(5).App(7).Message(22)

	test.WithUser(s.ctx, 4)
	s.a.DeleteMessages(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageNotExist(5, 6, 8)
	s.db.AssertMessageExist(7)
	s.db.AssertMessageArchived(7, true)
	// another user's messages are untouched entirely
	s.db.AssertMessageExist(22)
}

func (s *ArchiveSuite) Test_DeleteMessages_archivedOnlyRemovesArchivedMessages() {
	userBuilder := s.db.User(4)
	userBuilder.App(5).Message(5)
	userBuilder.App(2).ArchivedMessage(7)

	test.WithUser(s.ctx, 4)
	s.ctx.Request = httptest.NewRequest("DELETE", "/message?archived=true", nil)
	s.a.DeleteMessages(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageNotExist(7)
	// the inbox message survives an archive-scoped bulk delete
	s.db.AssertMessageExist(5)
}

func (s *ArchiveSuite) Test_DeleteMessageWithApplication_keepsArchivedMessages() {
	s.db.User(2).AppWithToken(5, "mytoken").ArchivedMessage(55).Message(56)

	test.WithUser(s.ctx, 2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "5"}}
	s.a.DeleteMessageWithApplication(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageNotExist(56)
	s.db.AssertMessageExist(55)
}

func (s *ArchiveSuite) Test_DeleteMessageWithApplication_archivedOnly() {
	s.db.User(2).AppWithToken(5, "mytoken").ArchivedMessage(55).Message(56)

	test.WithUser(s.ctx, 2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "5"}}
	s.ctx.Request = httptest.NewRequest("DELETE", "/application/5/message?archived=true", nil)
	s.a.DeleteMessageWithApplication(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageNotExist(55)
	s.db.AssertMessageExist(56)
}

func (s *ArchiveSuite) Test_DeleteMessage_canDeleteArchivedMessageIndividually() {
	s.db.User(6).App(1).ArchivedMessage(50)

	test.WithUser(s.ctx, 6)
	s.ctx.Params = gin.Params{{Key: "id", Value: "50"}}
	s.a.DeleteMessage(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageNotExist(50)
}

func (s *ArchiveSuite) Test_GetMessages_archivedAndInboxAreSeparate() {
	user := s.db.User(5)
	user.App(1).NewMessage(1)
	user.App(2).NewArchivedMessage(2)
	user.App(1).NewMessage(3)
	user.App(2).NewArchivedMessage(4)

	test.WithUser(s.ctx, 5)
	s.ctx.Request = httptest.NewRequest("GET", "/message", nil)
	s.a.GetMessages(s.ctx)
	inbox := decodePaged(s.T(), s.recorder)
	assert.Equal(s.T(), []uint{3, 1}, messageIDs(inbox))

	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/message?archived=true", nil)
	test.WithUser(s.ctx, 5)
	s.a.GetMessages(s.ctx)
	archived := decodePaged(s.T(), s.recorder)
	assert.Equal(s.T(), []uint{4, 2}, messageIDs(archived))
}

func (s *ArchiveSuite) Test_GetMessagesWithApplication_archivedFilter() {
	user := s.db.User(5)
	user.App(2).NewMessage(10)
	user.App(2).NewArchivedMessage(11)

	test.WithUser(s.ctx, 5)
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	s.a.GetMessagesWithApplication(s.ctx)
	inbox := decodePaged(s.T(), s.recorder)
	assert.Equal(s.T(), []uint{10}, messageIDs(inbox))

	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/application/2/message?archived=true", nil)
	test.WithUser(s.ctx, 5)
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	s.a.GetMessagesWithApplication(s.ctx)
	archived := decodePaged(s.T(), s.recorder)
	assert.Equal(s.T(), []uint{11}, messageIDs(archived))
}

func (s *ArchiveSuite) Test_GetMessages_archivedPagingKeepsFilterInNextLink() {
	user := s.db.User(5)
	app := user.App(1)
	for i := uint(1); i <= 7; i++ {
		app.NewArchivedMessage(i)
	}

	s.ctx.Request = httptest.NewRequest("GET", "http://example.com/message?limit=3&archived=true", nil)
	s.withURL("http", "example.com", "/message", "limit=3&archived=true")
	test.WithUser(s.ctx, 5)
	s.a.GetMessages(s.ctx)

	paged := decodePaged(s.T(), s.recorder)
	assert.Len(s.T(), paged.Messages, 3)
	assert.Equal(s.T(), []uint{7, 6, 5}, messageIDs(paged))
	assert.Equal(s.T(), "/message?archived=true&limit=3&since=5", paged.Paging.Next)
}

func (s *ArchiveSuite) withURL(scheme, host, path, query string) {
	s.ctx.Request.URL = &url.URL{Path: path, RawQuery: query}
	s.ctx.Set("location", &url.URL{Scheme: scheme, Host: host})
}

func decodePaged(t *testing.T, recorder *httptest.ResponseRecorder) *model.PagedMessages {
	t.Helper()
	paged := new(model.PagedMessages)
	assert.NoError(t, json.Unmarshal(recorder.Body.Bytes(), paged))
	return paged
}

func messageIDs(paged *model.PagedMessages) []uint {
	ids := make([]uint, len(paged.Messages))
	for i, m := range paged.Messages {
		ids[i] = m.ID
	}
	return ids
}

func itoa(id uint) string {
	return strconv.FormatUint(uint64(id), 10)
}
