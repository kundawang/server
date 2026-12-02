package database

import (
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *DatabaseSuite) TestMessage() {
	messages, err := s.db.GetMessageByID(5)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), messages, "not existing message")

	user := &model.User{Name: "test", Pass: []byte{1}}
	s.db.CreateUser(user)
	assert.NotEqual(s.T(), 0, user.ID)

	backupServer := &model.Application{UserID: user.ID, Token: "A0000000000", Name: "backupserver"}
	s.db.CreateApplication(backupServer)
	assert.NotEqual(s.T(), 0, backupServer.ID)

	msgs, err := s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)

	msgs, err = s.db.GetMessagesByApplication(backupServer.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)

	backupdone := &model.Message{ApplicationID: backupServer.ID, Message: "backup done", Title: "backup", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(backupdone))
	assert.NotEqual(s.T(), 0, backupdone.ID)

	messages, err = s.db.GetMessageByID(backupdone.ID)
	require.NoError(s.T(), err)
	assertEquals(s.T(), messages, backupdone)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], backupdone)

	msgs, err = s.db.GetMessagesByApplication(backupServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], backupdone)

	loginServer := &model.Application{UserID: user.ID, Token: "A0000000001", Name: "loginserver"}
	require.NoError(s.T(), s.db.CreateApplication(loginServer))
	assert.NotEqual(s.T(), 0, loginServer.ID)

	logindone := &model.Message{ApplicationID: loginServer.ID, Message: "login done", Title: "login", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(logindone))
	assert.NotEqual(s.T(), 0, logindone.ID)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 2)
	assertEquals(s.T(), msgs[0], logindone)
	assertEquals(s.T(), msgs[1], backupdone)

	msgs, err = s.db.GetMessagesByApplication(backupServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], backupdone)

	loginfailed := &model.Message{ApplicationID: loginServer.ID, Message: "login failed", Title: "login", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(loginfailed))
	assert.NotEqual(s.T(), 0, loginfailed.ID)

	msgs, err = s.db.GetMessagesByApplication(backupServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], backupdone)

	msgs, err = s.db.GetMessagesByApplication(loginServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 2)
	assertEquals(s.T(), msgs[0], loginfailed)
	assertEquals(s.T(), msgs[1], logindone)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 3)
	assertEquals(s.T(), msgs[0], loginfailed)
	assertEquals(s.T(), msgs[1], logindone)
	assertEquals(s.T(), msgs[2], backupdone)

	backupfailed := &model.Message{ApplicationID: backupServer.ID, Message: "backup failed", Title: "backup", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(backupfailed))
	assert.NotEqual(s.T(), 0, backupfailed.ID)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 4)
	assertEquals(s.T(), msgs[0], backupfailed)
	assertEquals(s.T(), msgs[1], loginfailed)
	assertEquals(s.T(), msgs[2], logindone)
	assertEquals(s.T(), msgs[3], backupdone)

	msgs, err = s.db.GetMessagesByApplication(loginServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 2)
	assertEquals(s.T(), msgs[0], loginfailed)
	assertEquals(s.T(), msgs[1], logindone)

	require.NoError(s.T(), s.db.DeleteMessagesByApplication(loginServer.ID))
	msgs, err = s.db.GetMessagesByApplication(loginServer.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 2)
	assertEquals(s.T(), msgs[0], backupfailed)
	assertEquals(s.T(), msgs[1], backupdone)

	logindone = &model.Message{ApplicationID: loginServer.ID, Message: "login done", Title: "login", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(logindone))
	assert.NotEqual(s.T(), 0, logindone.ID)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 3)
	assertEquals(s.T(), msgs[0], logindone)
	assertEquals(s.T(), msgs[1], backupfailed)
	assertEquals(s.T(), msgs[2], backupdone)

	s.db.DeleteMessagesByUser(user.ID)
	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)

	logout := &model.Message{ApplicationID: loginServer.ID, Message: "logout success", Title: "logout", Priority: 1, Date: time.Now()}
	s.db.CreateMessage(logout)
	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], logout)

	require.NoError(s.T(), s.db.DeleteMessageByID(logout.ID))
	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)
}

func (s *DatabaseSuite) TestGetMessagesSince() {
	user := &model.User{Name: "test", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))

	app := &model.Application{UserID: user.ID, Token: "A0000000000"}
	app2 := &model.Application{UserID: user.ID, Token: "A0000000001"}
	require.NoError(s.T(), s.db.CreateApplication(app))
	require.NoError(s.T(), s.db.CreateApplication(app2))

	curDate := time.Now()
	for i := 1; i <= 500; i++ {
		s.db.CreateMessage(&model.Message{ApplicationID: app.ID, Message: "abc", Date: curDate.Add(time.Duration(i) * time.Second)})
		s.db.CreateMessage(&model.Message{ApplicationID: app2.ID, Message: "abc", Date: curDate.Add(time.Duration(i) * time.Second)})
	}

	actual, err := s.db.GetMessagesByUserSince(user.ID, 50, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 1000, 951, 1)

	actual, err = s.db.GetMessagesByUserSince(user.ID, 50, 951)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 950, 901, 1)

	actual, err = s.db.GetMessagesByUserSince(user.ID, 100, 951)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 100)
	hasIDInclusiveBetween(s.T(), actual, 950, 851, 1)

	actual, err = s.db.GetMessagesByUserSince(user.ID, 100, 51)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 50, 1, 1)

	actual, err = s.db.GetMessagesByApplicationSince(app.ID, 50, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 999, 901, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app.ID, 50, 901)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 899, 801, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app.ID, 100, 666)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 100)
	hasIDInclusiveBetween(s.T(), actual, 665, 467, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app.ID, 100, 101)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 99, 1, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app2.ID, 50, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 1000, 902, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app2.ID, 50, 902)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 900, 802, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app2.ID, 100, 667)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 100)
	hasIDInclusiveBetween(s.T(), actual, 666, 468, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app2.ID, 100, 102)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 100, 2, 2)
}

func hasIDInclusiveBetween(t *testing.T, msgs []*model.Message, from, to, decrement int) {
	index := 0
	for expectedID := from; expectedID >= to; expectedID -= decrement {
		if !assert.Equal(t, uint(expectedID), msgs[index].ID) {
			break
		}
		index++
	}
	assert.Equal(t, index, len(msgs), "not all entries inside msgs were checked")
}

func (s *DatabaseSuite) TestGetMessagesAfterUser_AscendingPagingOverDeletedIDs() {
	user := &model.User{Name: "test", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))

	app := &model.Application{UserID: user.ID, Token: "A0000000000"}
	require.NoError(s.T(), s.db.CreateApplication(app))

	// fixed IDs 10..14, message 12 is deleted afterwards
	for _, id := range []uint{10, 11, 12, 13, 14} {
		require.NoError(s.T(), s.db.CreateMessage(&model.Message{ID: id, ApplicationID: app.ID, Message: "abc", Date: now}))
	}
	require.NoError(s.T(), s.db.DeleteMessageByID(12))

	// the deleted cursor itself must never be returned; the next visible row wins
	actual, err := s.db.GetMessagesByUserAfter(user.ID, 10, 12)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 2)
	assert.Equal(s.T(), uint(13), actual[0].ID)
	assert.Equal(s.T(), uint(14), actual[1].ID)

	// unknown cursor below the smallest visible id: strict > still starts at 10
	actual, err = s.db.GetMessagesByUserAfter(user.ID, 10, 9)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 4)
	assert.Equal(s.T(), []uint{10, 11, 13, 14}, messageIDs(actual))

	// cursor pointing at an existing row excludes that row
	actual, err = s.db.GetMessagesByUserAfter(user.ID, 10, 10)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{11, 13, 14}, messageIDs(actual))

	// page size 2, ascending; the cursor advances over the deleted id without skipping 13
	actual, err = s.db.GetMessagesByUserAfter(user.ID, 2, 10)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{11, 13}, messageIDs(actual))

	actual, err = s.db.GetMessagesByUserAfter(user.ID, 2, 13)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{14}, messageIDs(actual))

	// no new messages after the last seen id
	actual, err = s.db.GetMessagesByUserAfter(user.ID, 10, 14)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), actual)

	// a message published while paging (id 15) is picked up by the next request,
	// because the filter is strictly greater than the last returned id
	require.NoError(s.T(), s.db.CreateMessage(&model.Message{ID: 15, ApplicationID: app.ID, Message: "abc", Date: now}))
	actual, err = s.db.GetMessagesByUserAfter(user.ID, 10, 14)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{15}, messageIDs(actual))
}

func (s *DatabaseSuite) TestGetMessagesAfterApplication_FilteringAndIsolation() {
	owner := &model.User{Name: "owner", Pass: []byte{1}}
	other := &model.User{Name: "other", Pass: []byte{2}}
	require.NoError(s.T(), s.db.CreateUser(owner))
	require.NoError(s.T(), s.db.CreateUser(other))

	app1 := &model.Application{UserID: owner.ID, Token: "A0000000000"}
	app2 := &model.Application{UserID: owner.ID, Token: "A0000000001"}
	foreignApp := &model.Application{UserID: other.ID, Token: "A0000000002"}
	require.NoError(s.T(), s.db.CreateApplication(app1))
	require.NoError(s.T(), s.db.CreateApplication(app2))
	require.NoError(s.T(), s.db.CreateApplication(foreignApp))

	// interleaved ids: app1 owns 20,22,24; app2 owns 21; a foreign user owns 23
	require.NoError(s.T(), s.db.CreateMessage(&model.Message{ID: 20, ApplicationID: app1.ID, Message: "a", Date: now}))
	require.NoError(s.T(), s.db.CreateMessage(&model.Message{ID: 21, ApplicationID: app2.ID, Message: "b", Date: now}))
	require.NoError(s.T(), s.db.CreateMessage(&model.Message{ID: 22, ApplicationID: app1.ID, Message: "c", Date: now}))
	require.NoError(s.T(), s.db.CreateMessage(&model.Message{ID: 23, ApplicationID: foreignApp.ID, Message: "secret", Date: now}))
	require.NoError(s.T(), s.db.CreateMessage(&model.Message{ID: 24, ApplicationID: app1.ID, Message: "d", Date: now}))

	// application-scoped catch-up only sees that application, gaps stay gap-free
	actual, err := s.db.GetMessagesByApplicationAfter(app1.ID, 10, 0)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{20, 22, 24}, messageIDs(actual))

	actual, err = s.db.GetMessagesByApplicationAfter(app1.ID, 2, 20)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{22, 24}, messageIDs(actual))

	// user-scoped catch-up never crosses the user boundary: id 23 of the other user is absent
	actual, err = s.db.GetMessagesByUserAfter(owner.ID, 10, 0)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{20, 21, 22, 24}, messageIDs(actual))

	actual, err = s.db.GetMessagesByUserAfter(other.ID, 10, 0)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{23}, messageIDs(actual))

	// even with a foreign id as cursor, no content of the other user leaks through
	actual, err = s.db.GetMessagesByUserAfter(owner.ID, 10, 23)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []uint{24}, messageIDs(actual))
}

func messageIDs(msgs []*model.Message) []uint {
	ids := make([]uint, len(msgs))
	for i, msg := range msgs {
		ids[i] = msg.ID
	}
	return ids
}

// assertEquals compares messages and correctly check dates.
func assertEquals(t *testing.T, left, right *model.Message) {
	assert.Equal(t, left.Date.Unix(), right.Date.Unix())
	left.Date = right.Date
	assert.Equal(t, left, right)
}
