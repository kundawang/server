package api

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestGroupSuite(t *testing.T) {
	suite.Run(t, new(GroupSuite))
}

type GroupSuite struct {
	suite.Suite
	db       *testdb.Database
	g        *GroupAPI
	m        *MessageAPI
	ctx      *gin.Context
	recorder *httptest.ResponseRecorder
}

func (s *GroupSuite) BeforeTest(string, string) {
	mode.Set(mode.TestDev)
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/group", nil)
	s.db = testdb.NewDB(s.T())
	s.g = &GroupAPI{DB: s.db}
	s.m = &MessageAPI{DB: s.db, Notifier: s}
}

func (s *GroupSuite) AfterTest(string, string) {
	s.db.Close()
}

func (s *GroupSuite) Notify(uint, *model.MessageExternal) {}

func (s *GroupSuite) jsonRequest(method, path string, body any) {
	var reader *bytes.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	s.ctx.Request = httptest.NewRequest(method, path, reader)
	s.ctx.Request.Header.Set("Content-Type", "application/json")
}

func (s *GroupSuite) decode(v any) {
	require.NoError(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), v))
}

func (s *GroupSuite) Test_CreateGroup() {
	test.WithUser(s.ctx, 7)
	s.jsonRequest("POST", "/group", map[string]string{"name": "production"})
	s.g.CreateGroup(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	created := &model.ApplicationGroup{}
	s.decode(created)
	assert.Equal(s.T(), "production", created.Name)
	assert.NotZero(s.T(), created.ID)

	stored, err := s.db.GetApplicationGroupByID(created.ID)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), stored)
	assert.Equal(s.T(), uint(7), stored.UserID)
}

func (s *GroupSuite) Test_CreateGroup_EmptyName_BadRequest() {
	test.WithUser(s.ctx, 7)
	s.jsonRequest("POST", "/group", map[string]string{"name": "   "})
	s.g.CreateGroup(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *GroupSuite) Test_CreateGroup_DuplicateName_BadRequest() {
	s.db.User(7)
	require.NoError(s.T(), s.db.CreateApplicationGroup(&model.ApplicationGroup{Name: "ops", UserID: 7}))

	test.WithUser(s.ctx, 7)
	s.jsonRequest("POST", "/group", map[string]string{"name": "ops"})
	s.g.CreateGroup(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *GroupSuite) Test_GetGroups_WithMembershipCounts() {
	user := s.db.User(5)
	app1 := user.NewAppWithToken(1, "t1")
	app2 := user.NewAppWithToken(2, "t2")
	g1 := &model.ApplicationGroup{Name: "ops", UserID: 5}
	g2 := &model.ApplicationGroup{Name: "data", UserID: 5}
	require.NoError(s.T(), s.db.CreateApplicationGroup(g1))
	require.NoError(s.T(), s.db.CreateApplicationGroup(g2))
	require.NoError(s.T(), s.db.AddApplicationToGroup(g1.ID, app1.ID))
	require.NoError(s.T(), s.db.AddApplicationToGroup(g1.ID, app2.ID))
	require.NoError(s.T(), s.db.AddApplicationToGroup(g2.ID, app1.ID))

	test.WithUser(s.ctx, 5)
	s.ctx.Request = httptest.NewRequest("GET", "/group", nil)
	s.g.GetGroups(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	var groups []*model.ApplicationGroup
	s.decode(&groups)
	require.Len(s.T(), groups, 2)
	assert.Equal(s.T(), "ops", groups[0].Name)
	assert.Equal(s.T(), 2, groups[0].AppCount)
	assert.ElementsMatch(s.T(), []uint{1, 2}, groups[0].AppIDs)
	assert.Equal(s.T(), "data", groups[1].Name)
	assert.Equal(s.T(), 1, groups[1].AppCount)
	assert.Equal(s.T(), []uint{1}, groups[1].AppIDs)
}

func (s *GroupSuite) Test_GetGroup_ForeignOrMissing_NotFound() {
	s.db.User(1).NewAppWithToken(1, "t1")
	g := &model.ApplicationGroup{Name: "mine", UserID: 1}
	require.NoError(s.T(), s.db.CreateApplicationGroup(g))

	// missing id
	test.WithUser(s.ctx, 2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "999"}}
	s.g.GetGroup(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)

	// foreign user's group id must not be readable
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	test.WithUser(s.ctx, 2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.g.GetGroup(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *GroupSuite) Test_UpdateGroup_Rename() {
	g := &model.ApplicationGroup{Name: "old", UserID: 5}
	require.NoError(s.T(), s.db.CreateApplicationGroup(g))

	test.WithUser(s.ctx, 5)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.jsonRequest("PUT", "/group/1", map[string]string{"name": "new-name"})
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.g.UpdateGroup(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	updated := &model.ApplicationGroup{}
	s.decode(updated)
	assert.Equal(s.T(), "new-name", updated.Name)
}

func (s *GroupSuite) Test_DeleteGroup_RemovesAssociations() {
	user := s.db.User(5)
	app := user.NewAppWithToken(1, "t1")
	g := &model.ApplicationGroup{Name: "ops", UserID: 5}
	require.NoError(s.T(), s.db.CreateApplicationGroup(g))
	require.NoError(s.T(), s.db.AddApplicationToGroup(g.ID, app.ID))
	user.App(1).NewMessage(1)

	test.WithUser(s.ctx, 5)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.g.DeleteGroup(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)

	assert.Nil(s.T(), mustGetGroup(s.T(), s.db, 1))
	appIDs, err := s.db.GetApplicationIDsByGroup(1)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), appIDs)
	// messages and app survive
	msgs, err := s.db.GetMessagesByApplication(1)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
}

func (s *GroupSuite) Test_AssociationEndpoints_OwnershipAndIdempotency() {
	user := s.db.User(1)
	app := user.NewAppWithToken(1, "t1")
	g := &model.ApplicationGroup{Name: "ops", UserID: 1}
	require.NoError(s.T(), s.db.CreateApplicationGroup(g))

	// add
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}, {Key: "appId", Value: "1"}}
	s.g.AddApplicationToGroup(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)
	resp := &model.ApplicationGroup{}
	s.decode(resp)
	assert.Equal(s.T(), []uint{1}, resp.AppIDs)

	// add again is idempotent
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}, {Key: "appId", Value: "1"}}
	s.g.AddApplicationToGroup(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)
	members, err := s.db.GetApplicationGroupMembershipsByUser(1)
	require.NoError(s.T(), err)
	assert.Len(s.T(), members, 1)

	// remove
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}, {Key: "appId", Value: "1"}}
	s.g.RemoveApplicationFromGroup(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)
	appIDs, err := s.db.GetApplicationIDsByGroup(1)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), appIDs)

	// cross-user application cannot be attached to user 1's group
	s.db.User(2).NewAppWithToken(2, "t2")
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}, {Key: "appId", Value: "2"}}
	s.g.AddApplicationToGroup(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)

	// foreign group id cannot be used by user 2
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	test.WithUser(s.ctx, 2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}, {Key: "appId", Value: "2"}}
	s.g.AddApplicationToGroup(s.ctx)
	assert.Equal(s.T(), 404, s.recorder.Code)
	_ = app
}

func (s *GroupSuite) Test_UpdateApplicationGroups_ReplaceMoveClearAndForeign() {
	user := s.db.User(1)
	app := user.NewAppWithToken(1, "t1")
	g1 := &model.ApplicationGroup{Name: "a", UserID: 1}
	g2 := &model.ApplicationGroup{Name: "b", UserID: 1}
	require.NoError(s.T(), s.db.CreateApplicationGroup(g1))
	require.NoError(s.T(), s.db.CreateApplicationGroup(g2))
	foreign := &model.ApplicationGroup{Name: "f", UserID: 2}
	require.NoError(s.T(), s.db.CreateApplicationGroup(foreign))
	s.db.User(2).NewAppWithToken(2, "t2")

	// set to [g1]
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.jsonRequest("PUT", "/application/1/groups", map[string]any{"groupIds": []uint{1}})
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a2UpdateGroups()
	assert.Equal(s.T(), 200, s.recorder.Code)
	appResp := &model.Application{}
	s.decode(appResp)
	assert.Equal(s.T(), []uint{1}, appResp.GroupIDs)

	// move to [g2] (replace semantics)
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.jsonRequest("PUT", "/application/1/groups", map[string]any{"groupIds": []uint{2, 2}})
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a2UpdateGroups()
	assert.Equal(s.T(), 200, s.recorder.Code)
	ids, err := s.db.GetGroupIDsByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{2}, ids)

	// clear all
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.jsonRequest("PUT", "/application/1/groups", map[string]any{"groupIds": []uint{}})
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a2UpdateGroups()
	assert.Equal(s.T(), 200, s.recorder.Code)
	ids, err = s.db.GetGroupIDsByApplication(1)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), ids)

	// foreign group id -> 404 and no change
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.jsonRequest("PUT", "/application/1/groups", map[string]any{"groupIds": []uint{3}})
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a2UpdateGroups()
	assert.Equal(s.T(), 404, s.recorder.Code)

	// foreign application -> 404
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	test.WithUser(s.ctx, 2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	s.jsonRequest("PUT", "/application/2/groups", map[string]any{"groupIds": []uint{4}})
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	s.a2UpdateGroups()
	assert.Equal(s.T(), 404, s.recorder.Code)
}

// a2UpdateGroups invokes the ApplicationAPI handler (the suite owns a GroupAPI
// only by default; construct the ApplicationAPI against the same db).
func (s *GroupSuite) a2UpdateGroups() {
	a := &ApplicationAPI{DB: s.db}
	a.UpdateApplicationGroups(s.ctx)
}

func (s *GroupSuite) getPagedMessages(userID uint, rawQuery string) *model.PagedMessages {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	req := httptest.NewRequest("GET", "/message?"+rawQuery, nil)
	ctx.Request = req
	test.WithUser(ctx, userID)
	s.m.GetMessages(ctx)
	require.Equal(s.T(), 200, recorder.Code, "unexpected status for query %s", rawQuery)
	paged := &model.PagedMessages{}
	require.NoError(s.T(), json.Unmarshal(recorder.Body.Bytes(), paged))
	return paged
}

func (s *GroupSuite) Test_GetMessages_FilterByGroup_ExactIDsAndNextPreservesFilter() {
	user := s.db.User(1)
	app1 := user.NewAppWithToken(1, "t1")
	app2 := user.NewAppWithToken(2, "t2")
	g := &model.ApplicationGroup{Name: "ops", UserID: 1}
	require.NoError(s.T(), s.db.CreateApplicationGroup(g))
	require.NoError(s.T(), s.db.AddApplicationToGroup(g.ID, app1.ID))
	require.NoError(s.T(), s.db.AddApplicationToGroup(g.ID, app2.ID))
	// 6 messages on app1 (ids 1..6), 3 on app2 (ids 11..13)
	for i := uint(1); i <= 6; i++ {
		user.App(1).NewMessage(i)
	}
	for i := uint(11); i <= 13; i++ {
		user.App(2).NewMessage(i)
	}
	// ungrouped app3 with a message that must not appear in the group filter
	app3 := user.NewAppWithToken(3, "t3")
	user.App(3).NewMessage(21)

	// First page with limit=4: the +1 probe fetches 5 rows, the last is the
	// probe and is held back for the next page.
	paged := s.getPagedMessages(1, "limit=4&group=1")
	assert.Equal(s.T(), []uint{13, 12, 11, 6}, messageIDsExternal(paged.Messages))
	assert.Equal(s.T(), 4, paged.Paging.Size)
	assert.Equal(s.T(), uint(6), paged.Paging.Since)
	nextURL, err := url.Parse(paged.Paging.Next)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "/message", nextURL.Path)
	assert.Equal(s.T(), "4", nextURL.Query().Get("limit"))
	assert.Equal(s.T(), "6", nextURL.Query().Get("since"))
	assert.Equal(s.T(), "1", nextURL.Query().Get("group"))

	// Walk the next links exactly like a client; collect every visible id.
	var walked []uint
	current := paged
	pageNo := 1
	for current.Paging.Next != "" {
		pageNo++
		next, err := url.Parse(current.Paging.Next)
		require.NoError(s.T(), err)
		current = s.getPagedMessages(1, next.RawQuery)
		walked = append(walked, messageIDsExternal(current.Messages)...)
	}
	// page 2: [5,4,3,2] (since=6 cursor, probe holds id 1); page 3: [1]
	assert.Equal(s.T(), 3, pageNo)
	assert.Equal(s.T(), []uint{5, 4, 3, 2, 1}, walked)
	assert.Equal(s.T(), []uint{13, 12, 11, 6, 5, 4, 3, 2, 1},
		append(messageIDsExternal(paged.Messages), walked...))

	// comma separated / alias parsing: groupId=2 selects app3's message.
	g2 := &model.ApplicationGroup{Name: "second", UserID: 1}
	require.NoError(s.T(), s.db.CreateApplicationGroup(g2))
	require.NoError(s.T(), s.db.AddApplicationToGroup(g2.ID, app3.ID))
	paged3 := s.getPagedMessages(1, "groupId=2")
	assert.Equal(s.T(), []uint{21}, messageIDsExternal(paged3.Messages))

	// repeated group params union overlapping groups without duplicate ids:
	// group=1 (a1+a2) and group=2 (a3) -> all 10 user-1 messages via walk.
	pagedUnion := s.getPagedMessages(1, "limit=200&group=1&group=2")
	assert.Len(s.T(), pagedUnion.Messages, 10)
	unionIDs := messageIDsExternal(pagedUnion.Messages)
	assert.Contains(s.T(), unionIDs, uint(21))
	assert.Contains(s.T(), unionIDs, uint(1))
	unionSeen := make(map[uint]struct{}, len(unionIDs))
	for _, id := range unionIDs {
		unionSeen[id] = struct{}{}
	}
	assert.Len(s.T(), unionSeen, 10)

	// foreign group id -> 404 and no messages leak.
	s.db.User(2)
	foreign := &model.ApplicationGroup{Name: "f", UserID: 2}
	require.NoError(s.T(), s.db.CreateApplicationGroup(foreign))
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest("GET", "/message?group=1", nil)
	test.WithUser(ctx, 2)
	s.m.GetMessages(ctx)
	assert.Equal(s.T(), 404, recorder.Code)

	// malformed group id -> 400
	recorder2 := httptest.NewRecorder()
	ctx2, _ := gin.CreateTestContext(recorder2)
	ctx2.Request = httptest.NewRequest("GET", "/message?group=abc", nil)
	test.WithUser(ctx2, 1)
	s.m.GetMessages(ctx2)
	assert.Equal(s.T(), 400, recorder2.Code)

	// no group parameter keeps legacy behavior: all 10 user-1 messages.
	legacy := s.getPagedMessages(1, "limit=200")
	assert.Len(s.T(), legacy.Messages, 10)
}

func messageIDsExternal(msgs []*model.MessageExternal) []uint {
	ids := make([]uint, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}

func mustGetGroup(t *testing.T, db *testdb.Database, id uint) *model.ApplicationGroup {
	t.Helper()
	g, err := db.GetApplicationGroupByID(id)
	require.NoError(t, err)
	return g
}
