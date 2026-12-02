package database

import (
	"testing"

	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/stretchr/testify/assert"
)

func (s *DatabaseSuite) createUser(id uint) *model.User {
	user := &model.User{ID: id, Name: "user" + string(rune('0'+id))}
	assert.NoError(s.T(), s.db.CreateUser(user))
	return user
}

func (s *DatabaseSuite) createApp(id, ownerID uint) {
	assert.NoError(s.T(), s.db.CreateApplication(&model.Application{ID: id, UserID: ownerID, Token: "token" + string(rune('0'+id)), Name: "app"}))
}

func (s *DatabaseSuite) createMsg(id, appID uint) {
	assert.NoError(s.T(), s.db.CreateMessage(&model.Message{ID: id, ApplicationID: appID}))
}

func (s *DatabaseSuite) TestApplicationMembers_Crud() {
	member := s.createUser(2)
	other := s.createUser(3)
	s.createApp(1, 1)

	// no members initially.
	members, err := s.db.GetApplicationMembers(1)
	assert.NoError(s.T(), err)
	assert.Empty(s.T(), members)

	got, err := s.db.GetApplicationMember(1, member.ID)
	assert.NoError(s.T(), err)
	assert.Nil(s.T(), got)

	isMember, err := s.db.IsApplicationMember(1, member.ID)
	assert.NoError(s.T(), err)
	assert.False(s.T(), isMember)

	// add a member.
	assert.NoError(s.T(), s.db.CreateApplicationMember(&model.ApplicationMember{ApplicationID: 1, UserID: member.ID}))

	got, err = s.db.GetApplicationMember(1, member.ID)
	if assert.NoError(s.T(), err) && assert.NotNil(s.T(), got) {
		assert.Equal(s.T(), uint(1), got.ApplicationID)
		assert.Equal(s.T(), member.ID, got.UserID)
		assert.False(s.T(), got.CreatedAt.IsZero())
	}

	isMember, err = s.db.IsApplicationMember(1, member.ID)
	assert.NoError(s.T(), err)
	assert.True(s.T(), isMember)
	isMember, err = s.db.IsApplicationMember(1, other.ID)
	assert.NoError(s.T(), err)
	assert.False(s.T(), isMember)

	// the joined user name is populated.
	members, err = s.db.GetApplicationMembers(1)
	if assert.NoError(s.T(), err) && assert.Len(s.T(), members, 1) {
		assert.Equal(s.T(), member.ID, members[0].UserID)
		assert.Equal(s.T(), member.Name, members[0].UserName)
	}

	ids, err := s.db.GetApplicationMemberUserIDs(1)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{member.ID}, ids)

	// duplicate membership is rejected.
	assert.Error(s.T(), s.db.CreateApplicationMember(&model.ApplicationMember{ApplicationID: 1, UserID: member.ID}))

	// remove the member.
	assert.NoError(s.T(), s.db.DeleteApplicationMember(1, member.ID))
	got, err = s.db.GetApplicationMember(1, member.ID)
	assert.NoError(s.T(), err)
	assert.Nil(s.T(), got)
	isMember, err = s.db.IsApplicationMember(1, member.ID)
	assert.NoError(s.T(), err)
	assert.False(s.T(), isMember)
}

func (s *DatabaseSuite) TestApplicationMembers_VisibilityAndMessages() {
	member := s.createUser(2)
	outside := s.createUser(3)

	s.createApp(1, 1)
	s.createApp(2, 1)
	s.createApp(3, member.ID)
	s.createMsg(10, 1)
	s.createMsg(11, 1)
	s.createMsg(20, 2)
	s.createMsg(30, 3)

	// before the grant the member only sees its own applications and messages.
	apps, err := s.db.GetApplicationsByUserIncludingMemberships(member.ID)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), apps, 1)
	assert.Equal(s.T(), uint(3), apps[0].ID)
	assert.False(s.T(), apps[0].Shared)

	msgs, err := s.db.GetMessagesByUserSince(member.ID, 100, 0)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), uint(30), msgs[0].ID)

	// grant access to application 1.
	assert.NoError(s.T(), s.db.CreateApplicationMember(&model.ApplicationMember{ApplicationID: 1, UserID: member.ID}))

	sharedIDs, err := s.db.GetSharedApplicationIDsForUser(member.ID)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{1}, sharedIDs)

	apps, err = s.db.GetApplicationsByUserIncludingMemberships(member.ID)
	if assert.NoError(s.T(), err) && assert.Len(s.T(), apps, 2) {
		byID := map[uint]*model.Application{}
		for _, app := range apps {
			byID[app.ID] = app
		}
		assert.False(s.T(), byID[3].Shared)
		assert.True(s.T(), byID[1].Shared)
		assert.Equal(s.T(), uint(1), byID[1].UserID, "the application still belongs to the owner")
	}

	// the member now reads the shared messages plus its own, but not app 2.
	msgs, err = s.db.GetMessagesByUserSince(member.ID, 100, 0)
	if assert.NoError(s.T(), err) && assert.Len(s.T(), msgs, 3) {
		ids := make([]uint, 0, 3)
		for _, msg := range msgs {
			ids = append(ids, msg.ID)
		}
		assert.ElementsMatch(s.T(), []uint{10, 11, 30}, ids)
	}
	msgs, err = s.db.GetMessagesByUser(member.ID)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 3)

	// an outside user still sees nothing of the application.
	apps, err = s.db.GetApplicationsByUserIncludingMemberships(outside.ID)
	assert.NoError(s.T(), err)
	assert.Empty(s.T(), apps)
	msgs, err = s.db.GetMessagesByUserSince(outside.ID, 100, 0)
	assert.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)

	// revoke: visibility and history disappear on the next query.
	assert.NoError(s.T(), s.db.DeleteApplicationMember(1, member.ID))
	apps, err = s.db.GetApplicationsByUserIncludingMemberships(member.ID)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), apps, 1)
	msgs, err = s.db.GetMessagesByUserSince(member.ID, 100, 0)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)

	// the message itself is still stored exactly once and still belongs to the owner.
	stored, err := s.db.GetMessageByID(10)
	if assert.NoError(s.T(), err) && assert.NotNil(s.T(), stored) {
		assert.Equal(s.T(), uint(1), stored.ApplicationID)
	}
	ownerMsgs, err := s.db.GetMessagesByUserSince(1, 100, 0)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), ownerMsgs, 3)
}

func (s *DatabaseSuite) TestApplicationMembers_CascadeDelete() {
	member := s.createUser(2)
	otherOwner := s.createUser(3)

	s.createApp(1, 1)
	s.createApp(2, otherOwner.ID)
	s.createMsg(10, 1)
	s.createMsg(20, 2)
	assert.NoError(s.T(), s.db.CreateApplicationMember(&model.ApplicationMember{ApplicationID: 1, UserID: member.ID}))
	assert.NoError(s.T(), s.db.CreateApplicationMember(&model.ApplicationMember{ApplicationID: 2, UserID: member.ID}))

	// deleting the application removes its memberships but leaves others intact.
	assert.NoError(s.T(), s.db.DeleteApplicationByID(1))
	ids, err := s.db.GetSharedApplicationIDsForUser(member.ID)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{2}, ids)

	// deleting the user removes all memberships it holds.
	assert.NoError(s.T(), s.db.DeleteUserByID(member.ID))
	ids, err = s.db.GetSharedApplicationIDsForUser(member.ID)
	assert.NoError(s.T(), err)
	assert.Empty(s.T(), ids)
	members, err := s.db.GetApplicationMembers(2)
	assert.NoError(s.T(), err)
	assert.Empty(s.T(), members)
}

func TestApplicationMembers_MigratedTable(t *testing.T) {
	// the auto-migration in database.New must create the membership table.
	tmpDir := test.NewTmpDir("gotify_membermigration")
	defer tmpDir.Clean()
	db, err := New("sqlite3", tmpDir.Path("members.db"), "defaultUser", "defaultPass", 5, true, fixedNow)
	if assert.NoError(t, err) {
		defer db.Close()
		assert.True(t, db.DB.Migrator().HasTable(new(model.ApplicationMember)))
	}
}
