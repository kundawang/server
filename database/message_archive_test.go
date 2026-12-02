package database

import (
	"testing"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *DatabaseSuite) TestMessageArchiveLifecycle() {
	user := &model.User{Name: "archive-user", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))

	app := &model.Application{UserID: user.ID, Token: "A-archive", Name: "app"}
	require.NoError(s.T(), s.db.CreateApplication(app))

	normal := &model.Message{ApplicationID: app.ID, Message: "normal", Title: "t", Date: now}
	keep := &model.Message{ApplicationID: app.ID, Message: "keep", Title: "t", Date: now}
	require.NoError(s.T(), s.db.CreateMessage(normal))
	require.NoError(s.T(), s.db.CreateMessage(keep))

	// archiving is idempotent
	require.NoError(s.T(), s.db.SetMessageArchived(keep.ID, true))
	require.NoError(s.T(), s.db.SetMessageArchived(keep.ID, true))

	stored, err := s.db.GetMessageByID(keep.ID)
	require.NoError(s.T(), err)
	assert.True(s.T(), stored.Archived)

	// inbox and archive lists are strictly separated
	inbox, err := s.db.GetMessagesByUserSince(user.ID, 100, 0, false)
	require.NoError(s.T(), err)
	assert.Len(s.T(), inbox, 1)
	assert.Equal(s.T(), normal.ID, inbox[0].ID)
	assert.False(s.T(), inbox[0].Archived)

	archived, err := s.db.GetMessagesByUserSince(user.ID, 100, 0, true)
	require.NoError(s.T(), err)
	assert.Len(s.T(), archived, 1)
	assert.Equal(s.T(), keep.ID, archived[0].ID)

	appInbox, err := s.db.GetMessagesByApplicationSince(app.ID, 100, 0, false)
	require.NoError(s.T(), err)
	assert.Len(s.T(), appInbox, 1)
	appArchived, err := s.db.GetMessagesByApplicationSince(app.ID, 100, 0, true)
	require.NoError(s.T(), err)
	assert.Len(s.T(), appArchived, 1)

	// bulk delete only removes non-archived messages
	require.NoError(s.T(), s.db.DeleteMessagesByApplication(app.ID))
	s.db.DB.First(stored, keep.ID)
	assert.True(s.T(), stored.Archived, "archived message survives the app bulk delete")
	if msg, err := s.db.GetMessageByID(normal.ID); assert.NoError(s.T(), err) {
		assert.Nil(s.T(), msg)
	}

	// restoring is idempotent and puts the message back into the inbox
	require.NoError(s.T(), s.db.SetMessageArchived(keep.ID, false))
	require.NoError(s.T(), s.db.SetMessageArchived(keep.ID, false))
	stored, err = s.db.GetMessageByID(keep.ID)
	require.NoError(s.T(), err)
	assert.False(s.T(), stored.Archived)

	inbox, err = s.db.GetMessagesByUserSince(user.ID, 100, 0, false)
	require.NoError(s.T(), err)
	assert.Len(s.T(), inbox, 1)
	assert.Equal(s.T(), keep.ID, inbox[0].ID)

	archived, err = s.db.GetMessagesByUserSince(user.ID, 100, 0, true)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), archived)
}

func (s *DatabaseSuite) TestDeleteMessagesByUser_keepsArchivedMessages() {
	user := &model.User{Name: "bulk-user", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A-bulk", Name: "app"}
	require.NoError(s.T(), s.db.CreateApplication(app))

	require.NoError(s.T(), s.db.CreateMessage(&model.Message{ApplicationID: app.ID, Message: "a", Date: now}))
	archived := &model.Message{ApplicationID: app.ID, Message: "b", Date: now, Archived: true}
	require.NoError(s.T(), s.db.CreateMessage(archived))

	require.NoError(s.T(), s.db.DeleteMessagesByUser(user.ID))

	inbox, err := s.db.GetMessagesByUserSince(user.ID, 100, 0, false)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), inbox)
	archiveList, err := s.db.GetMessagesByUserSince(user.ID, 100, 0, true)
	require.NoError(s.T(), err)
	assert.Len(s.T(), archiveList, 1)
	assert.Equal(s.T(), archived.ID, archiveList[0].ID)
}

func (s *DatabaseSuite) TestDeleteApplication_removesArchivedMessagesToo() {
	user := &model.User{Name: "app-delete-user", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A-del", Name: "app"}
	require.NoError(s.T(), s.db.CreateApplication(app))

	require.NoError(s.T(), s.db.CreateMessage(&model.Message{ApplicationID: app.ID, Message: "a", Date: now}))
	archived := &model.Message{ApplicationID: app.ID, Message: "b", Date: now, Archived: true}
	require.NoError(s.T(), s.db.CreateMessage(archived))

	require.NoError(s.T(), s.db.DeleteApplicationByID(app.ID))

	if msg, err := s.db.GetMessageByID(archived.ID); assert.NoError(s.T(), err) {
		assert.Nil(s.T(), msg, "archived messages are removed with their application")
	}
}

func (s *DatabaseSuite) TestArchivedMessagesRespectSincePaging() {
	user := &model.User{Name: "paging-user", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A-page", Name: "app"}
	require.NoError(s.T(), s.db.CreateApplication(app))

	for i := 1; i <= 5; i++ {
		require.NoError(s.T(), s.db.CreateMessage(&model.Message{
			ApplicationID: app.ID, Message: "m", Date: now, Archived: true,
		}))
	}

	firstPage, err := s.db.GetMessagesByUserSince(user.ID, 2, 0, true)
	require.NoError(s.T(), err)
	assert.Len(s.T(), firstPage, 2)

	secondPage, err := s.db.GetMessagesByUserSince(user.ID, 2, firstPage[1].ID, true)
	require.NoError(s.T(), err)
	assert.Len(s.T(), secondPage, 2)
	assert.True(s.T(), secondPage[0].ID < firstPage[1].ID)
}

func TestArchiveColumnDefaultsToFalse(t *testing.T) {
	db, err := New("sqlite3", "file:archivedefault?mode=memory&cache=shared", "admin", "pw", 5, false, fixedNow)
	assert.NoError(t, err)
	defer db.Close()

	user := &model.User{Name: "u", Pass: []byte{1}}
	assert.NoError(t, db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A-default", Name: "app"}
	assert.NoError(t, db.CreateApplication(app))
	msg := &model.Message{ApplicationID: app.ID, Message: "m", Date: now}
	assert.NoError(t, db.CreateMessage(msg))

	stored, err := db.GetMessageByID(msg.ID)
	assert.NoError(t, err)
	assert.False(t, stored.Archived)
}
