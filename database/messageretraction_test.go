package database

import (
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *DatabaseSuite) TestRetractMessage() {
	user := &model.User{Name: "retract-user", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A-retract", Name: "retract"}
	require.NoError(s.T(), s.db.CreateApplication(app))
	message := &model.Message{ApplicationID: app.ID, Message: "secret", Title: "secret", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(message))

	retractedAt := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	retraction, created, err := s.db.RetractMessage(message.ID, user.ID, retractedAt)
	require.NoError(s.T(), err)
	require.True(s.T(), created)
	require.NotNil(s.T(), retraction)
	assert.Equal(s.T(), message.ID, retraction.MessageID)
	assert.Equal(s.T(), app.ID, retraction.ApplicationID)
	assert.Equal(s.T(), user.ID, retraction.UserID)
	assert.Equal(s.T(), retractedAt, retraction.RetractedAt)
	assert.NotZero(s.T(), retraction.ID, "cursor must be assigned")

	// The content is gone, not just hidden.
	msg, err := s.db.GetMessageByID(message.ID)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), msg)

	// Idempotent repeat returns the same tombstone without creating a new one.
	again, created, err := s.db.RetractMessage(message.ID, user.ID, retractedAt.Add(time.Hour))
	require.NoError(s.T(), err)
	assert.False(s.T(), created)
	require.NotNil(s.T(), again)
	assert.Equal(s.T(), retraction.ID, again.ID)
	assert.Equal(s.T(), retractedAt, again.RetractedAt)

	feed, err := s.db.GetMessageRetractionsByUserSince(user.ID, 100, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), feed, 1)
}

func (s *DatabaseSuite) TestRetractMessage_otherUserIsNotAllowed() {
	owner := &model.User{Name: "owner", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(owner))
	intruder := &model.User{Name: "intruder", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(intruder))
	app := &model.Application{UserID: owner.ID, Token: "A-owner", Name: "owner-app"}
	require.NoError(s.T(), s.db.CreateApplication(app))
	message := &model.Message{ApplicationID: app.ID, Message: "secret", Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(message))

	retraction, created, err := s.db.RetractMessage(message.ID, intruder.ID, time.Now())
	require.NoError(s.T(), err)
	assert.False(s.T(), created)
	assert.Nil(s.T(), retraction, "foreign message ids must look unknown")

	msg, err := s.db.GetMessageByID(message.ID)
	require.NoError(s.T(), err)
	assert.NotNil(s.T(), msg, "the message must not be deleted")

	feed, err := s.db.GetMessageRetractionsByUserSince(intruder.ID, 100, 0)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), feed)
}

func (s *DatabaseSuite) TestRetractMessage_unknownID() {
	user := &model.User{Name: "unknown", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))

	retraction, created, err := s.db.RetractMessage(424242, user.ID, time.Now())
	require.NoError(s.T(), err)
	assert.False(s.T(), created)
	assert.Nil(s.T(), retraction)
}

func (s *DatabaseSuite) TestGetMessageRetractionsByUserSince() {
	user := &model.User{Name: "feed", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	other := &model.User{Name: "other", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(other))
	app := &model.Application{UserID: user.ID, Token: "A-feed", Name: "feed"}
	require.NoError(s.T(), s.db.CreateApplication(app))
	otherApp := &model.Application{UserID: other.ID, Token: "A-other", Name: "other"}
	require.NoError(s.T(), s.db.CreateApplication(otherApp))

	var ids []uint
	for i := 0; i < 3; i++ {
		message := &model.Message{ApplicationID: app.ID, Message: "m", Date: time.Now()}
		require.NoError(s.T(), s.db.CreateMessage(message))
		_, created, err := s.db.RetractMessage(message.ID, user.ID, time.Now())
		require.NoError(s.T(), err)
		require.True(s.T(), created)
		ids = append(ids, message.ID)
	}
	foreign := &model.Message{ApplicationID: otherApp.ID, Message: "m", Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(foreign))
	_, created, err := s.db.RetractMessage(foreign.ID, other.ID, time.Now())
	require.NoError(s.T(), err)
	require.True(s.T(), created)

	all, err := s.db.GetMessageRetractionsByUserSince(user.ID, 100, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), all, 3)
	assert.Equal(s.T(), ids[0], all[0].MessageID)
	assert.Equal(s.T(), ids[1], all[1].MessageID)
	assert.Equal(s.T(), ids[2], all[2].MessageID)
	assert.True(s.T(), all[0].ID < all[1].ID && all[1].ID < all[2].ID, "cursor must increase")

	after, err := s.db.GetMessageRetractionsByUserSince(user.ID, 100, all[0].ID)
	require.NoError(s.T(), err)
	require.Len(s.T(), after, 2)
	assert.Equal(s.T(), ids[1], after[0].MessageID)

	page, err := s.db.GetMessageRetractionsByUserSince(user.ID, 2, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), page, 2)
}

func TestRetractionExternal_hasNoContent(t *testing.T) {
	retraction := &model.MessageRetraction{
		ID:            9,
		MessageID:     42,
		ApplicationID: 7,
		UserID:        3,
		RetractedAt:   time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
	}
	external := retraction.ToExternal()
	assert.Equal(t, model.MessageRetractedEventType, external.Type)
	assert.Equal(t, uint(42), external.ID)
	assert.Equal(t, uint(7), external.ApplicationID)
	assert.Equal(t, uint(9), external.Cursor)
}
