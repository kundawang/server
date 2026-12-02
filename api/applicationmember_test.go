package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

func TestApplicationMemberSuite(t *testing.T) {
	suite.Run(t, new(ApplicationMemberSuite))
}

type ApplicationMemberSuite struct {
	suite.Suite
	db         *testdb.Database
	a          *ApplicationAPI
	ctx        *gin.Context
	recorder   *httptest.ResponseRecorder
	actingUser uint
}

func (s *ApplicationMemberSuite) BeforeTest(suiteName, testName string) {
	mode.Set(mode.TestDev)
	s.recorder = httptest.NewRecorder()
	s.db = testdb.NewDB(s.T())
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	withURL(s.ctx, "http", "example.com")
	s.a = &ApplicationAPI{DB: s.db, ImageDir: ""}
}

func (s *ApplicationMemberSuite) AfterTest(string, string) {
	s.db.Close()
}

func (s *ApplicationMemberSuite) reset(method, target, body string) {
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	withURL(s.ctx, "http", "example.com")
	if body != "" {
		s.ctx.Request = httptest.NewRequest(method, target, bytes.NewBufferString(body))
		s.ctx.Request.Header.Set("Content-Type", "application/json")
	} else {
		s.ctx.Request = httptest.NewRequest(method, target, nil)
	}
	if s.actingUser != 0 {
		test.WithUser(s.ctx, s.actingUser)
	}
}

func (s *ApplicationMemberSuite) decodeBody() []byte {
	body, err := io.ReadAll(s.recorder.Body)
	assert.NoError(s.T(), err)
	return body
}

func (s *ApplicationMemberSuite) Test_AddListDeleteMember_HappyPath() {
	s.db.User(1).App(1)
	s.db.NewUser(2)
	s.actingUser = 1

	// initially no members.
	s.reset("GET", "/application/1/member", "")
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.GetApplicationMembers(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.JSONEq(s.T(), "[]", string(s.decodeBody()))

	// add member.
	s.reset("POST", "/application/1/member", `{"userId":2}`)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.AddApplicationMember(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)
	var created model.ApplicationMember
	assert.NoError(s.T(), json.Unmarshal(s.decodeBody(), &created))
	assert.Equal(s.T(), uint(1), created.ApplicationID)
	assert.Equal(s.T(), uint(2), created.UserID)
	assert.Equal(s.T(), "user2", created.UserName)
	assert.False(s.T(), created.CreatedAt.IsZero())

	// membership is persisted.
	isMember, err := s.db.IsApplicationMember(1, 2)
	assert.NoError(s.T(), err)
	assert.True(s.T(), isMember)

	// listing returns the member.
	s.reset("GET", "/application/1/member", "")
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.GetApplicationMembers(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)
	var listed []model.ApplicationMember
	assert.NoError(s.T(), json.Unmarshal(s.decodeBody(), &listed))
	assert.Len(s.T(), listed, 1)
	assert.Equal(s.T(), uint(2), listed[0].UserID)
	assert.Equal(s.T(), "user2", listed[0].UserName)

	// delete the member.
	s.reset("DELETE", "/application/1/member/2", "")
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}, {Key: "userId", Value: "2"}}
	s.a.DeleteApplicationMember(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)
	isMember, err = s.db.IsApplicationMember(1, 2)
	assert.NoError(s.T(), err)
	assert.False(s.T(), isMember)
}

func (s *ApplicationMemberSuite) Test_AddMember_IsIdempotent() {
	s.db.User(1).App(1)
	s.db.NewUser(2)
	s.actingUser = 1
	assert.NoError(s.T(), s.db.CreateApplicationMember(&model.ApplicationMember{ApplicationID: 1, UserID: 2}))

	s.reset("POST", "/application/1/member", `{"userId":2}`)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.AddApplicationMember(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)

	members, err := s.db.GetApplicationMembers(1)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), members, 1)
}

func (s *ApplicationMemberSuite) Test_AddMember_RejectsOwner() {
	s.db.User(1).App(1)
	s.actingUser = 1

	s.reset("POST", "/application/1/member", `{"userId":1}`)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.AddApplicationMember(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *ApplicationMemberSuite) Test_AddMember_UnknownUserReturns404() {
	s.db.User(1).App(1)
	s.actingUser = 1

	s.reset("POST", "/application/1/member", `{"userId":99}`)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.AddApplicationMember(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *ApplicationMemberSuite) Test_AddMember_MissingUserIdReturns400() {
	s.db.User(1).App(1)
	s.actingUser = 1

	s.reset("POST", "/application/1/member", `{}`)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.AddApplicationMember(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *ApplicationMemberSuite) Test_MemberEndpoints_OnlyOwnerAllowed() {
	s.db.User(1).App(1)
	s.db.NewUser(2)
	s.db.NewUser(3)
	s.actingUser = 2 // user 2 is not the owner and not yet a member.

	s.reset("GET", "/application/1/member", "")
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.GetApplicationMembers(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)

	s.reset("POST", "/application/1/member", `{"userId":3}`)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.AddApplicationMember(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)

	// make user 2 a member: a member still cannot manage members (no re-delegation).
	assert.NoError(s.T(), s.db.CreateApplicationMember(&model.ApplicationMember{ApplicationID: 1, UserID: 2}))
	s.reset("POST", "/application/1/member", `{"userId":3}`)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.AddApplicationMember(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)

	s.reset("DELETE", "/application/1/member/2", "")
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}, {Key: "userId", Value: "2"}}
	s.a.DeleteApplicationMember(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)

	// and no membership for user 3 was created.
	isMember, err := s.db.IsApplicationMember(1, 3)
	assert.NoError(s.T(), err)
	assert.False(s.T(), isMember)
}

func (s *ApplicationMemberSuite) Test_DeleteMember_UnknownMembershipReturns404() {
	s.db.User(1).App(1)
	s.db.NewUser(2)
	s.actingUser = 1

	s.reset("DELETE", "/application/1/member/2", "")
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}, {Key: "userId", Value: "2"}}
	s.a.DeleteApplicationMember(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *ApplicationMemberSuite) Test_GetApplications_IncludesSharedApplications() {
	s.db.User(1).App(1)
	s.db.User(2).App(2)
	assert.NoError(s.T(), s.db.CreateApplicationMember(&model.ApplicationMember{ApplicationID: 1, UserID: 2}))

	s.actingUser = 2
	s.reset("GET", "/application", "")
	s.a.GetApplications(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)

	var apps []model.Application
	assert.NoError(s.T(), json.Unmarshal(s.decodeBody(), &apps))
	assert.Len(s.T(), apps, 2)
	byID := map[uint]model.Application{}
	for _, app := range apps {
		byID[app.ID] = app
	}
	assert.True(s.T(), byID[1].Shared)
	assert.False(s.T(), byID[2].Shared)
	assert.Empty(s.T(), byID[1].Token, "the application token must never be exposed")

	// ownership stays with the original owner (UserID is not serialized, so check the database).
	ownerApp, err := s.db.GetApplicationByID(1)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), uint(1), ownerApp.UserID)
}
