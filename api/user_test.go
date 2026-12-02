package api

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/auth/password"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestUserSuite(t *testing.T) {
	suite.Run(t, new(UserSuite))
}

type UserSuite struct {
	suite.Suite
	db             *testdb.Database
	a              *UserAPI
	ctx            *gin.Context
	recorder       *httptest.ResponseRecorder
	notifiedAdd    bool
	notifiedDelete bool
	notifier       *UserChangeNotifier
}

func (s *UserSuite) BeforeTest(suiteName, testName string) {
	mode.Set(mode.TestDev)
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)

	s.db = testdb.NewDB(s.T())

	s.notifier = new(UserChangeNotifier)
	s.notifier.OnUserDeleted(func(uint) error {
		s.notifiedDelete = true
		return nil
	})
	s.notifier.OnUserAdded(func(uint) error {
		s.notifiedAdd = true
		return nil
	})
	s.a = &UserAPI{DB: s.db, UserChangeNotifier: s.notifier}
}

func (s *UserSuite) AfterTest(suiteName, testName string) {
	s.db.Close()
}

func (s *UserSuite) Test_GetUsers() {
	first := s.db.NewUser(2)
	second := s.db.NewUser(5)

	s.a.GetUsers(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	test.BodyEquals(s.T(), []*model.UserExternal{externalOf(first), externalOf(second)}, s.recorder)
}

func (s *UserSuite) Test_GetCurrentUser() {
	user := s.db.NewUser(5)

	test.WithUser(s.ctx, 5)
	s.a.GetCurrentUser(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	test.BodyEquals(s.T(), externalOf(user), s.recorder)
}

func (s *UserSuite) Test_GetUserByID() {
	user := s.db.NewUser(2)

	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}

	s.a.GetUserByID(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	test.BodyEquals(s.T(), externalOf(user), s.recorder)
}

func (s *UserSuite) Test_GetUserByID_InvalidID() {
	s.db.User(2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "abc"}}

	s.a.GetUserByID(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_GetUserByID_UnknownUser() {
	s.db.User(2)

	s.ctx.Params = gin.Params{{Key: "id", Value: "3"}}

	s.a.GetUserByID(s.ctx)

	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *UserSuite) Test_DeleteUserByID_LastAdmin_Expect400() {
	s.db.CreateUser(&model.User{
		ID:    7,
		Name:  "admin",
		Admin: true,
	})
	s.ctx.Params = gin.Params{{Key: "id", Value: "7"}}

	s.a.DeleteUserByID(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_DeleteUserByID_InvalidID() {
	s.ctx.Params = gin.Params{{Key: "id", Value: "abc"}}

	s.a.DeleteUserByID(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_DeleteUserByID_UnknownUser() {
	s.db.User(2)

	s.ctx.Params = gin.Params{{Key: "id", Value: "3"}}

	s.a.DeleteUserByID(s.ctx)

	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *UserSuite) Test_DeleteUserByID() {
	assert.False(s.T(), s.notifiedDelete)

	s.db.User(2)

	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}

	s.a.DeleteUserByID(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertUserNotExist(2)
	assert.True(s.T(), s.notifiedDelete)
}

func (s *UserSuite) Test_DeleteUserByID_NotifyFail() {
	s.db.User(5)
	s.notifier.OnUserDeleted(func(id uint) error {
		if id == 5 {
			return errors.New("some error")
		}
		return nil
	})

	s.ctx.Params = gin.Params{{Key: "id", Value: "5"}}

	s.a.DeleteUserByID(s.ctx)

	assert.Equal(s.T(), 500, s.recorder.Code)
}

func (s *UserSuite) Test_CreateUser() {
	s.loginAdmin()

	assert.False(s.T(), s.notifiedAdd)
	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "tom", "pass": "mylittlepony", "admin": true}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateUser(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	user := &model.UserExternal{ID: 2, Name: "tom", Admin: true, CreatedAt: testdb.Now}
	test.BodyEquals(s.T(), user, s.recorder)

	if created, err := s.db.GetUserByName("tom"); assert.NoError(s.T(), err) {
		assert.NotNil(s.T(), created)
		assert.True(s.T(), password.ComparePassword(created.Pass, []byte("mylittlepony")))
	}
	assert.True(s.T(), s.notifiedAdd)
}

func (s *UserSuite) Test_CreateUser_Anonymous() {
	s.noLogin()

	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "tom", "pass": "1", "admin": false}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateUser(s.ctx)

	assert.Equal(s.T(), 401, s.recorder.Code)
	s.db.AssertUsernameNotExist("tom")
}

func (s *UserSuite) Test_CreateUser_Register_Anonymous() {
	s.a.Registration = true
	s.noLogin()

	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "tom", "pass": "1", "admin": false}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateUser(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	if created, err := s.db.GetUserByName("tom"); assert.NoError(s.T(), err) {
		assert.NotNil(s.T(), created)
	}
}

func (s *UserSuite) Test_CreateUser_Register_Admin_Anonymous() {
	s.a.Registration = true
	s.noLogin()

	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "tom", "pass": "1", "admin": true}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateUser(s.ctx)

	assert.Equal(s.T(), 401, s.recorder.Code)
	s.db.AssertUsernameNotExist("tom")
}

func (s *UserSuite) Test_CreateUser_NotifyFail() {
	s.loginAdmin()

	s.notifier.OnUserAdded(func(id uint) error {
		user, err := s.db.GetUserByID(id)
		if err != nil {
			return err
		}
		if user.Name == "eva" {
			return errors.New("some error")
		}
		return nil
	})
	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "eva", "pass": "mylittlepony", "admin": true}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateUser(s.ctx)

	assert.Equal(s.T(), 500, s.recorder.Code)
}

func (s *UserSuite) Test_CreateUser_NoPassword() {
	s.loginAdmin()

	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "tom", "pass": "", "admin": true}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateUser(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_CreateUser_NoName() {
	s.loginAdmin()

	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "", "pass": "asd", "admin": true}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateUser(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_CreateUser_NameAlreadyExists() {
	s.loginAdmin()
	s.db.NewUserWithName(2, "tom")

	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "tom", "pass": "mylittlepony", "admin": true}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateUser(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_CreateUser_EmptyPassword_Expect400() {
	s.loginAdmin()

	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "admin", "pass": "", "admin": false}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.CreateUser(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_CreateUser_TooLongPassword_Expect400() {
	s.loginAdmin()

	s.ctx.Request = httptest.NewRequest("POST", "/user", strings.NewReader(`{"name": "admin", "pass": "`+strings.Repeat("a", 100)+`", "admin": false}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.CreateUser(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_UpdateUserByID_InvalidID() {
	s.ctx.Params = gin.Params{{Key: "id", Value: "abc"}}

	s.ctx.Request = httptest.NewRequest("POST", "/user/abc", strings.NewReader(`{"name": "tom", "pass": "", "admin": false}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.UpdateUserByID(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_UpdateUserByID_EmptyPassword_Expect400() {
	s.loginAdmin()

	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}

	s.ctx.Request = httptest.NewRequest("POST", "/user/1", strings.NewReader(`{"name": "admin", "pass": "", "admin": false}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.UpdateUserByID(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_UpdateUserByID_TooLongPassword_Expect400() {
	s.loginAdmin()

	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}

	s.ctx.Request = httptest.NewRequest("POST", "/user/1", strings.NewReader(`{"name": "admin", "pass": "`+strings.Repeat("a", 100)+`", "admin": false}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.UpdateUserByID(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_UpdateUserByID_LastAdmin_Expect400() {
	s.db.CreateUser(&model.User{
		ID:    7,
		Name:  "admin",
		Admin: true,
	})

	s.ctx.Params = gin.Params{{Key: "id", Value: "7"}}

	s.ctx.Request = httptest.NewRequest("POST", "/user/7", strings.NewReader(`{"name": "admin", "pass": "", "admin": false}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.UpdateUserByID(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) Test_UpdateUserByID_UnknownUser() {
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}

	s.ctx.Request = httptest.NewRequest("POST", "/user/2", strings.NewReader(`{"name": "tom", "pass": "", "admin": false}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.UpdateUserByID(s.ctx)

	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *UserSuite) Test_UpdateUserByID_UpdateNotPassword() {
	pw, err := password.CreatePassword("old", 5)
	require.NoError(s.T(), err)
	s.db.CreateUser(&model.User{ID: 2, Name: "nico", Pass: pw})

	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}

	s.ctx.Request = httptest.NewRequest("POST", "/user/2", strings.NewReader(`{"name": "tom", "pass": "", "admin": true}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.UpdateUserByID(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	user, err := s.db.GetUserByID(2)
	assert.NoError(s.T(), err)
	assert.NotNil(s.T(), user)
	assert.True(s.T(), password.ComparePassword(user.Pass, []byte("old")))
}

func (s *UserSuite) Test_UpdateUserByID_UpdatePassword() {
	pw, err := password.CreatePassword("old", 5)
	require.NoError(s.T(), err)
	s.db.CreateUser(&model.User{ID: 2, Name: "tom", Pass: pw})

	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}

	s.ctx.Request = httptest.NewRequest("POST", "/user/2", strings.NewReader(`{"name": "tom", "pass": "new", "admin": true}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.UpdateUserByID(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	user, err := s.db.GetUserByID(2)
	assert.NoError(s.T(), err)
	assert.NotNil(s.T(), user)
	assert.True(s.T(), password.ComparePassword(user.Pass, []byte("new")))
}

func (s *UserSuite) Test_UpdateUserByID_PreservesOIDCID() {
	oidcID := "https://issuer.example.com#subject"
	s.db.CreateUser(&model.User{ID: 2, Name: "nico", OIDCID: &oidcID})

	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}

	s.ctx.Request = httptest.NewRequest("POST", "/user/2", strings.NewReader(`{"name": "tom", "pass": "", "admin": true}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.UpdateUserByID(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	user, err := s.db.GetUserByID(2)
	assert.NoError(s.T(), err)
	assert.NotNil(s.T(), user)
	if assert.NotNil(s.T(), user.OIDCID) {
		assert.Equal(s.T(), oidcID, *user.OIDCID)
	}
}

var testOIDCID = "https://issuer.example.com#subject"

// updateUserByID posts an update for the given user and returns the recorder.
func (s *UserSuite) updateUserByID(id uint, body string) *httptest.ResponseRecorder {
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Params = gin.Params{{Key: "id", Value: fmt.Sprint(id)}}
	s.ctx.Request = httptest.NewRequest("POST", "/user/"+fmt.Sprint(id), strings.NewReader(body))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.UpdateUserByID(s.ctx)
	return s.recorder
}

func (s *UserSuite) Test_UpdateUserByID_OIDCAdminManaged_RejectGrantAdmin() {
	s.a.OIDCAdminManaged = true
	s.db.CreateUser(&model.User{ID: 2, Name: "nico", Admin: false, OIDCID: &testOIDCID})

	recorder := s.updateUserByID(2, `{"name": "nico", "pass": "", "admin": true}`)

	assert.Equal(s.T(), 403, recorder.Code)
	if assert.NotEmpty(s.T(), s.ctx.Errors) {
		assert.Contains(s.T(), s.ctx.Errors.Last().Err.Error(), "managed by the OIDC identity provider")
	}
	user, err := s.db.GetUserByID(2)
	assert.NoError(s.T(), err)
	assert.False(s.T(), user.Admin, "the admin flag must not be changed")
}

func (s *UserSuite) Test_UpdateUserByID_OIDCAdminManaged_RejectRevokeAdmin() {
	s.a.OIDCAdminManaged = true
	s.db.CreateUser(&model.User{ID: 2, Name: "nico", Admin: true, OIDCID: &testOIDCID})

	recorder := s.updateUserByID(2, `{"name": "nico", "pass": "", "admin": false}`)

	assert.Equal(s.T(), 403, recorder.Code)
	user, err := s.db.GetUserByID(2)
	assert.NoError(s.T(), err)
	assert.True(s.T(), user.Admin, "the admin flag must not be changed")
}

func (s *UserSuite) Test_UpdateUserByID_OIDCAdminManaged_KeepsAdminWhenFlagUnchanged() {
	s.a.OIDCAdminManaged = true
	s.db.CreateUser(&model.User{ID: 2, Name: "nico", Admin: true, OIDCID: &testOIDCID})

	recorder := s.updateUserByID(2, `{"name": "tom", "pass": "", "admin": true}`)

	assert.Equal(s.T(), 200, recorder.Code)
	user, err := s.db.GetUserByID(2)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), "tom", user.Name, "other fields stay editable")
	assert.True(s.T(), user.Admin)
}

func (s *UserSuite) Test_UpdateUserByID_OIDCAdminManaged_AllowsLocalUserChange() {
	s.a.OIDCAdminManaged = true
	s.db.CreateUser(&model.User{ID: 2, Name: "nico", Admin: false})

	recorder := s.updateUserByID(2, `{"name": "nico", "pass": "", "admin": true}`)

	assert.Equal(s.T(), 200, recorder.Code)
	user, err := s.db.GetUserByID(2)
	assert.NoError(s.T(), err)
	assert.True(s.T(), user.Admin, "local users are still managed manually")
}

func (s *UserSuite) Test_UpdateUserByID_OIDCMappingDisabled_AllowsOIDCUserChange() {
	s.a.OIDCAdminManaged = false
	s.db.CreateUser(&model.User{ID: 2, Name: "nico", Admin: false, OIDCID: &testOIDCID})

	recorder := s.updateUserByID(2, `{"name": "nico", "pass": "", "admin": true}`)

	assert.Equal(s.T(), 200, recorder.Code)
	user, err := s.db.GetUserByID(2)
	assert.NoError(s.T(), err)
	assert.True(s.T(), user.Admin, "without mapping OIDC users are managed manually")
	assert.NotNil(s.T(), user.OIDCID)
}

func (s *UserSuite) Test_UpdateUserByID_OIDCAdminManaged_ConcurrentBindingRejectsChange() {
	// Simulate a concurrent OIDC login linking the user between the read and
	// the write of this request. The conditional update must not overwrite the
	// permission owned by the identity provider.
	s.a.OIDCAdminManaged = true
	s.db.CreateUser(&model.User{ID: 2, Name: "nico", Admin: false})

	stale, err := s.db.GetUserByID(2)
	require.NoError(s.T(), err)
	require.Nil(s.T(), stale.OIDCID)

	// The login binds the user and grants admin before the management request
	// writes its result.
	linked := *stale
	linked.OIDCID = &testOIDCID
	linked.Admin = true
	require.NoError(s.T(), s.db.UpdateUser(&linked))

	updated := model.UpdateUserExternal{Name: "nico", Admin: true}
	applied, err := s.db.UpdateUserAdminIfNotOIDC(stale.ID, updated.Admin)
	// The requested admin value equals the mapping result here, but the update
	// must still be rejected because the permission is now provider-managed.
	assert.NoError(s.T(), err)
	assert.False(s.T(), applied, "the conditional update must not touch a bound user")

	user, err := s.db.GetUserByID(2)
	require.NoError(s.T(), err)
	assert.True(s.T(), user.Admin)
	assert.NotNil(s.T(), user.OIDCID)
}

func (s *UserSuite) Test_UpdateUserByID_OnlyWritesRequestedColumns() {
	// A concurrent OIDC login may change fields that this request did not
	// touch. The update must not write stale values of those fields back.
	s.db.CreateUser(&model.User{ID: 1, Name: "admin", Admin: true})
	s.db.CreateUser(&model.User{ID: 2, Name: "nico", Admin: false, Pass: []byte("old")})

	// The request read the user, then a login binds it and grants admin.
	oidcID := testOIDCID
	bound := &model.User{ID: 2, Name: "nico", Admin: true, OIDCID: &oidcID, Pass: []byte("old")}
	require.NoError(s.T(), s.db.UpdateUser(bound))

	updated := &model.User{ID: 2, Name: "tom", Pass: []byte("old")}
	require.NoError(s.T(), s.db.UpdateUserFields(updated, "name"))

	user, err := s.db.GetUserByID(2)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "tom", user.Name)
	assert.True(s.T(), user.Admin, "the concurrent admin change must survive")
	if assert.NotNil(s.T(), user.OIDCID) {
		assert.Equal(s.T(), oidcID, *user.OIDCID)
	}
}

func (s *UserSuite) Test_UpdatePassword() {
	pw, err := password.CreatePassword("old", 5)
	require.NoError(s.T(), err)
	s.db.CreateUser(&model.User{ID: 1, Name: "jmattheis", Pass: pw})

	test.WithUser(s.ctx, 1)
	s.ctx.Request = httptest.NewRequest("POST", "/user/current/password", strings.NewReader(`{"pass": "new"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.ChangePassword(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	user, err := s.db.GetUserByID(1)
	assert.NoError(s.T(), err)
	assert.NotNil(s.T(), user)
	assert.True(s.T(), password.ComparePassword(user.Pass, []byte("new")))
}

func (s *UserSuite) Test_UpdatePassword_EmptyPassword() {
	pw, err := password.CreatePassword("old", 5)
	require.NoError(s.T(), err)
	s.db.CreateUser(&model.User{ID: 1, Name: "jmattheis", Pass: pw})

	test.WithUser(s.ctx, 1)
	s.ctx.Request = httptest.NewRequest("POST", "/user/current/password", strings.NewReader(`{"pass":""}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.ChangePassword(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	user, err := s.db.GetUserByID(1)
	assert.NoError(s.T(), err)
	assert.NotNil(s.T(), user)
	assert.True(s.T(), password.ComparePassword(user.Pass, []byte("old")))
}

func (s *UserSuite) Test_UpdatePassword_TooLongPassword_Expect400() {
	pw, err := password.CreatePassword("old", 5)
	require.NoError(s.T(), err)
	s.db.CreateUser(&model.User{ID: 1, Name: "jmattheis", Pass: pw})

	test.WithUser(s.ctx, 1)
	s.ctx.Request = httptest.NewRequest("POST", "/user/current/password", strings.NewReader(`{"pass": "`+strings.Repeat("a", 100)+`"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.ChangePassword(s.ctx)
	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *UserSuite) loginAdmin() {
	s.db.CreateUser(&model.User{ID: 1, Name: "admin", Admin: true})
	auth.RegisterUser(s.ctx, &model.User{ID: 1, Admin: true})
}

func (s *UserSuite) noLogin() {
	// No authentication is registered
}

func externalOf(user *model.User) *model.UserExternal {
	return &model.UserExternal{Name: user.Name, Admin: user.Admin, ID: user.ID, CreatedAt: user.CreatedAt}
}
