package database

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func splitOptions(dir string, nowFn func() time.Time) Options {
	return Options{
		Dialect:                     "sqlite3",
		Connection:                  dir + "/main.db",
		MessagesDialect:             "sqlite3",
		MessagesConnection:          dir + "/messages.db",
		DefaultUser:                 "defaultUser",
		DefaultPass:                 "defaultPass",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         nowFn,
	}
}

func (s *DatabaseSuite) TestSeparateMessagesAreNotInMainDatabase() {
	s.db.Close()
	dir := s.tmpDir.Path(".")

	db, err := NewWithOptions(splitOptions(dir, fixedNow))
	require.NoError(s.T(), err)
	defer db.Close()
	s.db = db

	assert.True(s.T(), db.SeparateMessages())
	assert.True(s.T(), db.DB.Migrator().HasTable(new(model.Application)))
	assert.False(s.T(), db.DB.Migrator().HasTable(new(model.Message)), "messages table must not exist in the main database")
	assert.True(s.T(), db.Messages.Migrator().HasTable(new(model.Message)))
}

func (s *DatabaseSuite) TestMessagesWorkWithTwoApplicationsAndPaging() {
	s.db.Close()
	dir := s.tmpDir.Path(".")

	db, err := NewWithOptions(splitOptions(dir, fixedNow))
	require.NoError(s.T(), err)
	defer db.Close()
	s.db = db

	user := db.NewTestUser(s.T(), "alice")
	backup := db.NewTestApp(s.T(), user.ID, "A-backup", "backup")
	login := db.NewTestApp(s.T(), user.ID, "A-login", "login")

	var all []*model.Message
	for i := 1; i <= 120; i++ {
		appID := backup.ID
		if i%3 == 0 {
			appID = login.ID
		}
		msg := &model.Message{ApplicationID: appID, Message: "msg", Title: "t", Priority: 2, Date: fixedNow().Add(time.Duration(i) * time.Second)}
		require.NoError(s.T(), db.CreateMessage(msg))
		all = append(all, msg)
	}

	// IDs are assigned by the message database and are strictly increasing.
	for i, msg := range all {
		assert.Equal(s.T(), uint(i+1), msg.ID)
	}

	// Paging by user preserves descending ID order and the since cursor.
	for _, limit := range []int{7, 13, 120} {
		var collected []uint
		since := uint(0)
		for {
			msgs, err := db.GetMessagesByUserSince(user.ID, limit, since)
			require.NoError(s.T(), err)
			if len(msgs) == 0 {
				break
			}
			for _, m := range msgs {
				collected = append(collected, m.ID)
			}
			since = msgs[len(msgs)-1].ID
		}
		require.Len(s.T(), collected, len(all))
		for i, id := range collected {
			assert.Equal(s.T(), uint(len(all)-i), id, "limit %d: pages must descend through all ids exactly once", limit)
		}
	}

	// Paging per application only returns that application's messages.
	appMsgs, err := db.GetMessagesByApplicationSince(backup.ID, 10, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), appMsgs, 10)
	for i, m := range appMsgs {
		assert.Equal(s.T(), backup.ID, m.ApplicationID)
		if i > 0 {
			assert.Greater(s.T(), appMsgs[i-1].ID, m.ID)
		}
	}

	// A since cursor from another application still pages correctly.
	appMsgs, err = db.GetMessagesByApplicationSince(backup.ID, 5, 30)
	require.NoError(s.T(), err)
	require.NotEmpty(s.T(), appMsgs)
	assert.Less(s.T(), appMsgs[0].ID, uint(30))

	// Application ownership affects user paging.
	other := db.NewTestUser(s.T(), "bob")
	otherApp := db.NewTestApp(s.T(), other.ID, "B-app", "other")
	msg := &model.Message{ApplicationID: otherApp.ID, Message: "secret"}
	require.NoError(s.T(), db.CreateMessage(msg))
	userMsgs, err := db.GetMessagesByUserSince(user.ID, 1000, 0)
	require.NoError(s.T(), err)
	for _, m := range userMsgs {
		assert.NotEqual(s.T(), otherApp.ID, m.ApplicationID)
	}
	otherMsgs, err := db.GetMessagesByUser(other.ID)
	require.NoError(s.T(), err)
	require.Len(s.T(), otherMsgs, 1)
	assert.Equal(s.T(), msg.ID, otherMsgs[0].ID)
}

func (s *DatabaseSuite) TestMessagesPagingWithManyApplications() {
	s.db.Close()
	dir := s.tmpDir.Path(".")

	db, err := NewWithOptions(splitOptions(dir, fixedNow))
	require.NoError(s.T(), err)
	defer db.Close()
	s.db = db

	user := db.NewTestUser(s.T(), "alice")
	// More applications than one IN-clause chunk, spread across app ID ranges.
	const appCount = 700
	apps := make([]*model.Application, 0, appCount)
	for i := 0; i < appCount; i++ {
		app := db.NewTestApp(s.T(), user.ID, "tok-"+string(rune('A'+i%26))+string(rune('a'+i/26%26))+string(rune('0'+i/676)), "app")
		apps = append(apps, app)
	}
	for i, app := range apps {
		for j := 0; j < 3; j++ {
			require.NoError(s.T(), db.CreateMessage(&model.Message{ApplicationID: app.ID, Message: "m"}))
		}
		_ = i
	}

	total := appCount * 3
	// Full page across chunk boundaries keeps descending IDs.
	msgs, err := db.GetMessagesByUserSince(user.ID, 200, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), msgs, 200)
	for i := 1; i < len(msgs); i++ {
		assert.Greater(s.T(), msgs[i-1].ID, msgs[i].ID)
	}
	assert.Equal(s.T(), uint(total), msgs[0].ID)

	// The since cursor continues across chunks without duplicates or gaps.
	var all []uint
	since := uint(0)
	for {
		page, err := db.GetMessagesByUserSince(user.ID, 97, since)
		require.NoError(s.T(), err)
		if len(page) == 0 {
			break
		}
		for _, m := range page {
			all = append(all, m.ID)
		}
		since = page[len(page)-1].ID
	}
	require.Len(s.T(), all, total)
	for i, id := range all {
		assert.Equal(s.T(), uint(total-i), id)
	}
}

func (s *DatabaseSuite) TestDeleteUserWithSeparateMessages() {
	s.db.Close()
	dir := s.tmpDir.Path(".")

	db, err := NewWithOptions(splitOptions(dir, fixedNow))
	require.NoError(s.T(), err)
	defer db.Close()
	s.db = db

	user := db.NewTestUser(s.T(), "alice")
	other := db.NewTestUser(s.T(), "bob")
	app1 := db.NewTestApp(s.T(), user.ID, "A1", "a1")
	app2 := db.NewTestApp(s.T(), other.ID, "A2", "a2")

	require.NoError(s.T(), db.CreateMessage(&model.Message{ID: 1000, ApplicationID: app1.ID}))
	require.NoError(s.T(), db.CreateMessage(&model.Message{ID: 2000, ApplicationID: app2.ID}))
	require.NoError(s.T(), db.CreateMessage(&model.Message{ID: 3000, ApplicationID: app1.ID}))

	require.NoError(s.T(), db.DeleteUserByID(user.ID))

	// All messages of the deleted user are gone; the other user's remain.
	gone, err := db.GetMessageByID(1000)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), gone)
	gone, err = db.GetMessageByID(3000)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), gone)
	kept, err := db.GetMessageByID(2000)
	require.NoError(s.T(), err)
	assert.NotNil(s.T(), kept)

	msgs, err := db.GetMessagesByApplication(app1.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)
	msgs, err = db.GetMessagesByApplication(app2.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
}

func (s *DatabaseSuite) TestMigrateMessagesKeepsIDsOwnershipAndOrder() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	mainPath := filepath.Join(dir, "main.db")
	msgPath := filepath.Join(dir, "messages.db")

	// Build a pre-split, single-file instance exactly like an existing
	// deployment (messages in the main database).
	legacy, err := New("sqlite3", mainPath, "admin", "pw", 5, true, fixedNow)
	require.NoError(s.T(), err)

	user := legacy.NewTestUser(s.T(), "alice")
	backup := legacy.NewTestApp(s.T(), user.ID, "A-backup", "backup")
	login := legacy.NewTestApp(s.T(), user.ID, "A-login", "login")

	var expected []*model.Message
	for i := 1; i <= 40; i++ {
		appID := backup.ID
		if i%4 == 0 {
			appID = login.ID
		}
		msg := &model.Message{
			ApplicationID: appID,
			Message:       "message " + string(rune('a'+i%26)),
			Title:         "title",
			Priority:      i % 5,
			Extras:        []byte(`{"k":"v"}`),
			Date:          fixedNow().Add(time.Duration(i) * time.Minute),
		}
		require.NoError(s.T(), legacy.CreateMessage(msg))
		expected = append(expected, msg)
	}
	beforeIDs := make([]uint, len(expected))
	for i, m := range expected {
		beforeIDs[i] = m.ID
	}
	pageBefore, err := legacy.GetMessagesByUserSince(user.ID, 10, 0)
	require.NoError(s.T(), err)
	legacy.Close()

	require.NoError(s.T(), MigrateMessages(Options{
		Dialect:            "sqlite3",
		Connection:         mainPath,
		MessagesDialect:    "sqlite3",
		MessagesConnection: msgPath,
		Now:                fixedNow,
	}))

	split, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          msgPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)
	defer split.Close()

	// IDs and ownership survive the move.
	for _, want := range expected {
		got, err := split.GetMessageByID(want.ID)
		require.NoError(s.T(), err)
		require.NotNil(s.T(), got, "message %d must exist after migration", want.ID)
		assert.Equal(s.T(), want.ApplicationID, got.ApplicationID)
		assert.Equal(s.T(), want.Message, got.Message)
		assert.Equal(s.T(), want.Title, got.Title)
		assert.Equal(s.T(), want.Priority, got.Priority)
		assert.Equal(s.T(), string(want.Extras), string(got.Extras))
		assert.Equal(s.T(), want.Date.UnixNano(), got.Date.UnixNano())
	}

	// Paging order is unchanged.
	pageAfter, err := split.GetMessagesByUserSince(user.ID, 10, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), pageAfter, len(pageBefore))
	for i := range pageBefore {
		assert.Equal(s.T(), pageBefore[i].ID, pageAfter[i].ID)
		assert.Equal(s.T(), pageBefore[i].ApplicationID, pageAfter[i].ApplicationID)
	}

	// The main database no longer holds messages, and the tables for users
	// and applications are untouched.
	var oldCount int64
	require.NoError(s.T(), split.DB.Model(new(model.Message)).Count(&oldCount).Error)
	assert.Equal(s.T(), int64(0), oldCount)
	apps, err := split.GetApplicationsByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), apps, 2)
	assert.Equal(s.T(), beforeIDs[0], uint(1))
}

func (s *DatabaseSuite) TestMigrateMessagesIsIdempotent() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	mainPath := filepath.Join(dir, "main.db")
	msgPath := filepath.Join(dir, "messages.db")
	legacy, err := New("sqlite3", mainPath, "admin", "pw", 5, true, fixedNow)
	require.NoError(s.T(), err)
	user := legacy.NewTestUser(s.T(), "alice")
	app := legacy.NewTestApp(s.T(), user.ID, "A", "app")
	for i := 0; i < 10; i++ {
		require.NoError(s.T(), legacy.CreateMessage(&model.Message{ApplicationID: app.ID}))
	}
	legacy.Close()

	opts := Options{Dialect: "sqlite3", Connection: mainPath, MessagesDialect: "sqlite3", MessagesConnection: msgPath, Now: fixedNow}
	require.NoError(s.T(), MigrateMessages(opts))
	assert.ErrorIs(s.T(), MigrateMessages(opts), ErrMessagesAlreadySeparated)

	// The target still contains exactly the original rows.
	msgDB, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          msgPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)
	defer msgDB.Close()

	var count int64
	require.NoError(s.T(), msgDB.Messages.Model(new(model.Message)).Count(&count).Error)
	assert.Equal(s.T(), int64(10), count)
}

func (s *DatabaseSuite) TestMigrateMessagesRejectsSameFile() {
	dir := s.tmpDir.Path(".")
	path := filepath.Join(dir, "same.db")
	s.db.Close()

	db, err := New("sqlite3", path, "admin", "pw", 5, true, fixedNow)
	require.NoError(s.T(), err)
	_, err = db.DB.DB()
	require.NoError(s.T(), err)
	user := db.NewTestUser(s.T(), "alice")
	app := db.NewTestApp(s.T(), user.ID, "A", "app")
	require.NoError(s.T(), db.CreateMessage(&model.Message{ApplicationID: app.ID}))
	db.Close()

	err = MigrateMessages(Options{Dialect: "sqlite3", Connection: path, MessagesDialect: "sqlite3", MessagesConnection: path})
	assert.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "different files")

	_, err = NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  path,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          path,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	assert.Error(s.T(), err)
}

func (s *DatabaseSuite) TestMigrateMessagesFailureLeavesSourceIntact() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	mainPath := filepath.Join(dir, "main.db")
	msgPath := filepath.Join(dir, "messages.db")
	legacy, err := New("sqlite3", mainPath, "admin", "pw", 5, true, fixedNow)
	require.NoError(s.T(), err)
	user := legacy.NewTestUser(s.T(), "alice")
	app := legacy.NewTestApp(s.T(), user.ID, "A", "app")
	for i := 0; i < 25; i++ {
		require.NoError(s.T(), legacy.CreateMessage(&model.Message{ID: uint(i + 1), ApplicationID: app.ID}))
	}
	legacy.Close()

	opts := Options{Dialect: "sqlite3", Connection: mainPath, MessagesDialect: "sqlite3", MessagesConnection: msgPath, Now: fixedNow}

	// A failure after the copy phase must not delete anything from the main
	// database.
	migrationHooks.afterCopy = func() error { return assert.AnError }
	err = MigrateMessages(opts)
	require.ErrorIs(s.T(), err, assert.AnError)
	migrationHooks.afterCopy = nil

	source, err := New("sqlite3", mainPath, "admin", "pw", 5, true, fixedNow)
	require.NoError(s.T(), err)
	var count int64
	require.NoError(s.T(), source.DB.Model(new(model.Message)).Count(&count).Error)
	assert.Equal(s.T(), int64(25), count)
	msgs, err := source.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 25)
	source.Close()

	// A later failure (after verification, before the delete) must also
	// leave the source untouched.
	migrationHooks.beforeDelete = func() error { return assert.AnError }
	err = MigrateMessages(opts)
	require.ErrorIs(s.T(), err, assert.AnError)
	migrationHooks.beforeDelete = nil

	source, err = New("sqlite3", mainPath, "admin", "pw", 5, true, fixedNow)
	require.NoError(s.T(), err)
	require.NoError(s.T(), source.DB.Model(new(model.Message)).Count(&count).Error)
	assert.Equal(s.T(), int64(25), count, "main database must still hold all messages")
	source.Close()

	// Retrying after the failure completes the migration.
	require.NoError(s.T(), MigrateMessages(opts))

	split, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          msgPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)
	defer split.Close()
	require.NoError(s.T(), split.Messages.Model(new(model.Message)).Count(&count).Error)
	assert.Equal(s.T(), int64(25), count)
	msgs, err = split.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 25)
	for i, m := range msgs {
		assert.Equal(s.T(), uint(25-i), m.ID)
		assert.Equal(s.T(), app.ID, m.ApplicationID)
	}
}

func (s *DatabaseSuite) TestSplitLayoutRefusesStartWithMessagesInMainDatabase() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	mainPath := filepath.Join(dir, "main.db")
	msgPath := filepath.Join(dir, "messages.db")
	legacy, err := New("sqlite3", mainPath, "admin", "pw", 5, true, fixedNow)
	require.NoError(s.T(), err)
	user := legacy.NewTestUser(s.T(), "alice")
	app := legacy.NewTestApp(s.T(), user.ID, "A", "app")
	require.NoError(s.T(), legacy.CreateMessage(&model.Message{ApplicationID: app.ID}))
	legacy.Close()

	// Starting with the separate message database configured before the
	// migration would silently hide existing messages, so it must fail loudly.
	_, err = NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          msgPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "migrate-messages")
}

func (s *DatabaseSuite) TestMigrateMessagesMissingMainDatabase() {
	dir := s.tmpDir.Path(".")
	opts := Options{
		Dialect:            "sqlite3",
		Connection:         filepath.Join(dir, "does-not-exist.db"),
		MessagesDialect:    "sqlite3",
		MessagesConnection: filepath.Join(dir, "messages.db"),
	}
	err := MigrateMessages(opts)
	require.Error(s.T(), err)
	assert.NoFileExists(s.T(), filepath.Join(dir, "messages.db"), "the target must not be created when the source is missing")
}

func (s *DatabaseSuite) TestMigrateMessagesResumesWithoutResurrectingDeletedMessages() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	mainPath := filepath.Join(dir, "main.db")
	msgPath := filepath.Join(dir, "messages.db")
	legacy, err := New("sqlite3", mainPath, "admin", "pw", 5, true, fixedNow)
	require.NoError(s.T(), err)
	user := legacy.NewTestUser(s.T(), "alice")
	app := legacy.NewTestApp(s.T(), user.ID, "A", "app")
	for i := 1; i <= 10; i++ {
		require.NoError(s.T(), legacy.CreateMessage(&model.Message{ID: uint(i), ApplicationID: app.ID}))
	}

	opts := Options{Dialect: "sqlite3", Connection: mainPath, MessagesDialect: "sqlite3", MessagesConnection: msgPath, Now: fixedNow}

	// Simulate the first run failing right after the copy, then messages
	// being deleted while the instance still runs in single-file mode.
	migrationHooks.afterCopy = func() error { return assert.AnError }
	require.ErrorIs(s.T(), MigrateMessages(opts), assert.AnError)
	migrationHooks.afterCopy = nil

	require.NoError(s.T(), legacy.DeleteMessageByID(3))
	require.NoError(s.T(), legacy.DeleteMessageByID(7))
	legacy.Close()

	// The retry must not re-insert the messages deleted in the meantime.
	require.NoError(s.T(), MigrateMessages(opts))

	split, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          msgPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)
	defer split.Close()

	msgs, err := split.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 8)
	for _, m := range msgs {
		assert.NotEqual(s.T(), uint(3), m.ID)
		assert.NotEqual(s.T(), uint(7), m.ID)
	}
	gone, err := split.GetMessageByID(3)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), gone)
}

func (s *DatabaseSuite) TestMergeMessagesRestoresSingleDatabaseLayout() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	mainPath := filepath.Join(dir, "main.db")
	msgPath := filepath.Join(dir, "messages.db")

	split, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          msgPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)

	user := split.NewTestUser(s.T(), "alice")
	app1 := split.NewTestApp(s.T(), user.ID, "A1", "one")
	app2 := split.NewTestApp(s.T(), user.ID, "A2", "two")

	var expected []*model.Message
	for i := 1; i <= 30; i++ {
		appID := app1.ID
		if i%2 == 0 {
			appID = app2.ID
		}
		msg := &model.Message{ApplicationID: appID, Message: "msg", Date: fixedNow().Add(time.Duration(i) * time.Second)}
		require.NoError(s.T(), split.CreateMessage(msg))
		expected = append(expected, msg)
	}
	pageBefore, err := split.GetMessagesByUserSince(user.ID, 7, 0)
	require.NoError(s.T(), err)
	split.Close()

	opts := Options{Dialect: "sqlite3", Connection: mainPath, MessagesDialect: "sqlite3", MessagesConnection: msgPath, Now: fixedNow}
	require.NoError(s.T(), MergeMessages(opts))
	assert.ErrorIs(s.T(), MergeMessages(opts), ErrMessagesAlreadyMerged)

	merged, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)
	defer merged.Close()
	assert.False(s.T(), merged.SeparateMessages())

	for _, want := range expected {
		got, err := merged.GetMessageByID(want.ID)
		require.NoError(s.T(), err)
		require.NotNil(s.T(), got)
		assert.Equal(s.T(), want.ApplicationID, got.ApplicationID)
		assert.Equal(s.T(), want.Date.UnixNano(), got.Date.UnixNano())
	}
	pageAfter, err := merged.GetMessagesByUserSince(user.ID, 7, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), pageAfter, len(pageBefore))
	for i := range pageBefore {
		assert.Equal(s.T(), pageBefore[i].ID, pageAfter[i].ID)
	}
}

func (s *DatabaseSuite) TestMergeMessagesFailureLeavesSplitIntact() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	mainPath := filepath.Join(dir, "main.db")
	msgPath := filepath.Join(dir, "messages.db")

	split, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          msgPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)
	user := split.NewTestUser(s.T(), "alice")
	app := split.NewTestApp(s.T(), user.ID, "A", "app")
	for i := 0; i < 15; i++ {
		require.NoError(s.T(), split.CreateMessage(&model.Message{ApplicationID: app.ID}))
	}
	split.Close()

	opts := Options{Dialect: "sqlite3", Connection: mainPath, MessagesDialect: "sqlite3", MessagesConnection: msgPath, Now: fixedNow}

	migrationHooks.beforeRollback = func() error { return assert.AnError }
	require.ErrorIs(s.T(), MergeMessages(opts), assert.AnError)
	migrationHooks.beforeRollback = nil

	// The split layout still works and still holds all messages.
	stillSplit, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          msgPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)
	defer stillSplit.Close()
	msgs, err := stillSplit.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 15)

	// Retrying completes the rollback.
	stillSplit.Close()
	require.NoError(s.T(), MergeMessages(opts))
}

func (s *DatabaseSuite) TestSplitLayoutSurvivesRestart() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	opts := splitOptions(dir, fixedNow)
	first, err := NewWithOptions(opts)
	require.NoError(s.T(), err)
	user := first.NewTestUser(s.T(), "alice")
	app := first.NewTestApp(s.T(), user.ID, "A", "app")
	for i := 0; i < 5; i++ {
		require.NoError(s.T(), first.CreateMessage(&model.Message{ApplicationID: app.ID, Message: "before"}))
	}
	first.Close()

	// Restarting the split layout must not re-run migrations, must keep all
	// messages and must continue the ID sequence instead of reusing IDs.
	second, err := NewWithOptions(opts)
	require.NoError(s.T(), err)
	msgs, err := second.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 5)
	assert.Equal(s.T(), uint(5), msgs[0].ID)

	next := &model.Message{ApplicationID: app.ID, Message: "after"}
	require.NoError(s.T(), second.CreateMessage(next))
	assert.Equal(s.T(), uint(6), next.ID, "the message ID sequence must continue after restart")
	second.Close()

	// A third start (repeated startup) still works and keeps all messages.
	third, err := NewWithOptions(opts)
	require.NoError(s.T(), err)
	defer third.Close()
	msgs, err = third.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 6)
	assert.Equal(s.T(), uint(6), msgs[0].ID)
}

func (s *DatabaseSuite) TestSplitLayoutRejectsMismatchedPaths() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	mainPath := filepath.Join(dir, "main.db")
	msgPath := filepath.Join(dir, "messages.db")

	first, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          msgPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)
	user := first.NewTestUser(s.T(), "alice")
	app := first.NewTestApp(s.T(), user.ID, "A", "app")
	require.NoError(s.T(), first.CreateMessage(&model.Message{ApplicationID: app.ID}))
	first.Close()

	// Starting without the message database would hide the message, so it
	// must fail with a hint instead.
	_, err = NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "GOTIFY_DATABASE_MESSAGES_CONNECTION")
	assert.Contains(s.T(), err.Error(), "merge-messages")

	// Pointing at a different message database must also fail instead of
	// silently serving an empty or unrelated message store.
	_, err = NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		MessagesDialect:             "sqlite3",
		MessagesConnection:          filepath.Join(dir, "other-messages.db"),
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "messages were migrated")

	// After a rollback the marker is removed and the single-database layout is
	// usable again.
	require.NoError(s.T(), MergeMessages(Options{
		Dialect:            "sqlite3",
		Connection:         mainPath,
		MessagesDialect:    "sqlite3",
		MessagesConnection: msgPath,
		Now:                fixedNow,
	}))
	single, err := NewWithOptions(Options{
		Dialect:                     "sqlite3",
		Connection:                  mainPath,
		DefaultUser:                 "admin",
		DefaultPass:                 "pw",
		Strength:                    5,
		CreateDefaultUserIfNotExist: true,
		Now:                         fixedNow,
	})
	require.NoError(s.T(), err)
	defer single.Close()
	msgs, err := single.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
}

func (s *DatabaseSuite) TestMergeMessagesMissingMessageDatabase() {
	dir := s.tmpDir.Path(".")
	s.db.Close()

	mainPath := filepath.Join(dir, "main.db")
	legacy, err := New("sqlite3", mainPath, "admin", "pw", 5, true, fixedNow)
	require.NoError(s.T(), err)
	legacy.Close()

	err = MergeMessages(Options{
		Dialect:            "sqlite3",
		Connection:         mainPath,
		MessagesDialect:    "sqlite3",
		MessagesConnection: filepath.Join(dir, "missing.db"),
	})
	require.Error(s.T(), err)
	assert.NoFileExists(s.T(), filepath.Join(dir, "missing.db"))
}

// NewTestUser and NewTestApp are local helpers for this test file.
func (d *GormDatabase) NewTestUser(t *testing.T, name string) *model.User {
	user := &model.User{Name: name, Pass: []byte{1}}
	require.NoError(t, d.CreateUser(user))
	return user
}

func (d *GormDatabase) NewTestApp(t *testing.T, userID uint, token, name string) *model.Application {
	app := &model.Application{UserID: userID, Token: token, Name: name}
	require.NoError(t, d.CreateApplication(app))
	return app
}
