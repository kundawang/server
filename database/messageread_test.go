package database_test

import (
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixedReadTime keeps ReadAt deterministic in database tests.
var fixedReadTime = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func TestMessageReadState_MarkIsIdempotentAndScopedPerUser(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()

	// The same numeric message id 42 is marked read by BOTH users. Message
	// ids are globally unique in the messages table, but read state is keyed
	// by (user_id, message_id), so the two read-state rows are independent
	// and must never collide or leak.
	created1, saved1, err := db.MarkMessagesRead(1, []uint{42}, fixedReadTime)
	require.NoError(t, err)
	require.Len(t, created1, 1)
	require.Len(t, saved1, 1)
	assert.Equal(t, uint(1), saved1[0].UserID)
	assert.Equal(t, uint(42), saved1[0].MessageID)
	cursorUser1 := saved1[0].ID
	assert.NotZero(t, cursorUser1)

	created2, saved2, err := db.MarkMessagesRead(2, []uint{42}, fixedReadTime.Add(time.Second))
	require.NoError(t, err)
	require.Len(t, created2, 1)
	require.Len(t, saved2, 1)
	assert.Equal(t, uint(2), saved2[0].UserID)
	assert.Equal(t, uint(42), saved2[0].MessageID)
	assert.NotEqual(t, cursorUser1, saved2[0].ID, "cursors are per-table monotonic sequences, rows stay distinct")

	// Re-marking the same (user, message) is a no-op: no new rows, no created changes.
	createdAgain, savedAgain, err := db.MarkMessagesRead(1, []uint{42}, fixedReadTime.Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, createdAgain, "repeated mark must not create a new state row")
	require.Len(t, savedAgain, 1)
	assert.Equal(t, cursorUser1, savedAgain[0].ID, "the original cursor/row must be reused")
	assert.Equal(t, fixedReadTime, savedAgain[0].ReadAt, "idempotent mark must not overwrite readAt")

	// User-scoped lookups never cross.
	u1States, err := db.GetMessageReadStatesByMessages(1, []uint{42})
	require.NoError(t, err)
	require.Len(t, u1States, 1)
	u2States, err := db.GetMessageReadStatesByMessages(2, []uint{42})
	require.NoError(t, err)
	require.Len(t, u2States, 1)

	// The change feeds are strictly per user.
	feed1, err := db.GetMessageReadChangesSince(1, 0, 100)
	require.NoError(t, err)
	require.Len(t, feed1, 1)
	assert.Equal(t, uint(1), feed1[0].UserID)
	feed2, err := db.GetMessageReadChangesSince(2, 0, 100)
	require.NoError(t, err)
	require.Len(t, feed2, 1)
	assert.Equal(t, uint(2), feed2[0].UserID)
}

func TestMessageReadState_CursorFeedOrdersByCursorNotMessageID(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()

	// Marks arrive out of message-id order: message 30 then 20 then 25.
	// The cursor feed must return changes in mark/cursor order (ascending id).
	_, _, err := db.MarkMessagesRead(7, []uint{30}, fixedReadTime)
	require.NoError(t, err)
	_, _, err = db.MarkMessagesRead(7, []uint{20}, fixedReadTime.Add(time.Second))
	require.NoError(t, err)
	_, _, err = db.MarkMessagesRead(7, []uint{25}, fixedReadTime.Add(2*time.Second))
	require.NoError(t, err)

	feed, err := db.GetMessageReadChangesSince(7, 0, 100)
	require.NoError(t, err)
	require.Len(t, feed, 3)
	assert.Equal(t, []uint{30, 20, 25}, []uint{feed[0].MessageID, feed[1].MessageID, feed[2].MessageID})
	assert.True(t, feed[0].ID < feed[1].ID && feed[1].ID < feed[2].ID)

	// Cursor catch-up: a client that processed cursor of the first change gets
	// exactly the two later changes, in order.
	catchUp, err := db.GetMessageReadChangesSince(7, feed[0].ID, 100)
	require.NoError(t, err)
	require.Len(t, catchUp, 2)
	assert.Equal(t, []uint{20, 25}, []uint{catchUp[0].MessageID, catchUp[1].MessageID})

	// Limit paging with the cursor.
	page1, err := db.GetMessageReadChangesSince(7, 0, 2)
	require.NoError(t, err)
	require.Len(t, page1, 2)
	page2, err := db.GetMessageReadChangesSince(7, page1[len(page1)-1].ID, 2)
	require.NoError(t, err)
	require.Len(t, page2, 1)
	assert.Equal(t, uint(25), page2[0].MessageID)

	// Other users have an empty feed even though cursors exist.
	other, err := db.GetMessageReadChangesSince(8, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, other)
}

func TestMessageReadState_OwnedMessageIDsScopesToUserApplications(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()

	// User 1 owns app 1 with messages 101, 102; user 2 owns app 2 with message 201.
	app1 := db.User(1).App(1)
	app1.NewMessage(101)
	app1.NewMessage(102)
	db.User(2).App(2).NewMessage(201)

	owned, err := db.GetOwnedMessageIDs(1, []uint{101, 102, 201, 999})
	require.NoError(t, err)
	assert.ElementsMatch(t, []uint{101, 102}, owned)

	owned2, err := db.GetOwnedMessageIDs(2, []uint{101, 201})
	require.NoError(t, err)
	assert.ElementsMatch(t, []uint{201}, owned2)

	empty, err := db.GetOwnedMessageIDs(1, nil)
	require.NoError(t, err)
	assert.Nil(t, empty)
}

func TestMessageReadState_CleanupOnMessageAndUserDeletion(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()

	// user 1: app 1 with messages 1, 2; user 2: app 2 with message 3.
	app1 := db.User(1).App(1)
	app1.NewMessage(1)
	app1.NewMessage(2)
	app2 := db.User(2).App(2)
	app2.NewMessage(3)

	_, _, err := db.MarkMessagesRead(1, []uint{1, 2}, fixedReadTime)
	require.NoError(t, err)
	_, _, err = db.MarkMessagesRead(2, []uint{3, 42}, fixedReadTime) // 42 is synthetic shared id
	require.NoError(t, err)

	// Deleting a single message removes exactly its read state.
	require.NoError(t, db.DeleteMessageByID(1))
	states, err := db.GetMessageReadStatesByMessages(1, []uint{1, 2})
	require.NoError(t, err)
	require.Len(t, states, 1)
	assert.Equal(t, uint(2), states[0].MessageID)

	// Deleting all messages of an application removes the rest of its read state.
	require.NoError(t, db.DeleteMessagesByApplication(1))
	states, err = db.GetMessageReadStatesByMessages(1, []uint{2})
	require.NoError(t, err)
	assert.Empty(t, states)
	feed1, err := db.GetMessageReadChangesSince(1, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, feed1)

	// Deleting a user removes all of its read state, including synthetic rows
	// whose message id does not belong to one of its applications.
	require.NoError(t, db.DeleteUserByID(2))
	feed2, err := db.GetMessageReadChangesSince(2, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, feed2)
}

func TestMessageReadState_DeleteUserCleansViaDatabaseEntrypoint(t *testing.T) {
	db := testdb.NewDBWithDefaultUser(t)
	defer db.Close()

	admin, err := db.GetUserByName("admin")
	require.NoError(t, err)
	require.NotNil(t, admin)
	_, _, err = db.MarkMessagesRead(admin.ID, []uint{777}, fixedReadTime)
	require.NoError(t, err)

	// Create a second user through the database and give it read state.
	require.NoError(t, db.CreateUser(&model.User{ID: 99, Name: "doomed", Admin: false}))
	_, _, err = db.MarkMessagesRead(99, []uint{777}, fixedReadTime)
	require.NoError(t, err)

	require.NoError(t, db.DeleteUserByID(99))
	feed, err := db.GetMessageReadChangesSince(99, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, feed)

	// Admin state with the same numeric message id is untouched.
	adminFeed, err := db.GetMessageReadChangesSince(admin.ID, 0, 100)
	require.NoError(t, err)
	require.Len(t, adminFeed, 1)
	assert.Equal(t, uint(777), adminFeed[0].MessageID)
}
