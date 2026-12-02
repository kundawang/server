package database_test

import (
	"testing"

	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublicBoardCRUD(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()

	db.User(1).AppWithToken(1, "app-token-1")

	// No board initially.
	board, err := db.GetPublicBoardByApplicationID(1)
	require.NoError(t, err)
	assert.Nil(t, board)
	board, err = db.GetPublicBoardByToken("pb-missing")
	require.NoError(t, err)
	assert.Nil(t, board)

	// Publish.
	created := &model.PublicBoard{ApplicationID: 1, Token: "pb-token-a"}
	require.NoError(t, db.CreatePublicBoard(created))
	assert.NotZero(t, created.ID)

	byToken, err := db.GetPublicBoardByToken("pb-token-a")
	require.NoError(t, err)
	require.NotNil(t, byToken)
	assert.Equal(t, uint(1), byToken.ApplicationID)

	byApp, err := db.GetPublicBoardByApplicationID(1)
	require.NoError(t, err)
	require.NotNil(t, byApp)
	assert.Equal(t, "pb-token-a", byApp.Token)

	// One board per application (unique application index).
	dup := &model.PublicBoard{ApplicationID: 1, Token: "pb-token-b"}
	assert.Error(t, db.CreatePublicBoard(dup))

	// Rotate token.
	require.NoError(t, db.UpdatePublicBoardToken(1, "pb-token-b"))
	byToken, err = db.GetPublicBoardByToken("pb-token-a")
	require.NoError(t, err)
	assert.Nil(t, byToken, "old token must not resolve after rotation")
	byToken, err = db.GetPublicBoardByToken("pb-token-b")
	require.NoError(t, err)
	require.NotNil(t, byToken)

	// Revoke.
	require.NoError(t, db.DeletePublicBoardByApplicationID(1))
	byApp, err = db.GetPublicBoardByApplicationID(1)
	require.NoError(t, err)
	assert.Nil(t, byApp)
	byToken, err = db.GetPublicBoardByToken("pb-token-b")
	require.NoError(t, err)
	assert.Nil(t, byToken)
}

func TestPublicBoardDeletedWithApplication(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()

	db.User(7).AppWithToken(7, "app-token-7")
	require.NoError(t, db.CreatePublicBoard(&model.PublicBoard{ApplicationID: 7, Token: "pb-app7"}))
	require.NoError(t, db.CreateMessage(&model.Message{ApplicationID: 7, Title: "t", Message: "m"}))

	require.NoError(t, db.DeleteApplicationByID(7))

	board, err := db.GetPublicBoardByApplicationID(7)
	require.NoError(t, err)
	assert.Nil(t, board, "board must be removed when the application is deleted")
	messages, err := db.GetMessagesByApplicationSince(7, 10, 0)
	require.NoError(t, err)
	assert.Empty(t, messages)
	app, err := db.GetApplicationByID(7)
	require.NoError(t, err)
	assert.Nil(t, app)
}
