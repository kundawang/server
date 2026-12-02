package database

import (
	"testing"

	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedResetFixture(t *testing.T, db *GormDatabase) {
	t.Helper()
	// The default admin user (id 1) is created by New with
	// createDefaultUserIfNotExist=true; add a second owner.
	require.NoError(t, db.CreateUser(&model.User{ID: 2, Name: "reset-user-2"}))

	require.NoError(t, db.CreateApplication(&model.Application{
		ID: 501, UserID: 1, Token: "reset-app-501", Name: "P app 1", Internal: true,
	}))
	require.NoError(t, db.CreateMessage(&model.Message{ID: 601, ApplicationID: 501, Title: "m1", Message: "a"}))
	require.NoError(t, db.CreateMessage(&model.Message{ID: 602, ApplicationID: 501, Title: "m2", Message: "b"}))
	require.NoError(t, db.CreatePluginConf(&model.PluginConf{
		ID: 701, UserID: 1, ModulePath: "reset/path", Token: "reset-conf-701",
		ApplicationID: 501, Config: []byte("secret: one\n"), Storage: []byte("storage-one"),
	}))

	require.NoError(t, db.CreateApplication(&model.Application{
		ID: 502, UserID: 2, Token: "reset-app-502", Name: "P app 2", Internal: true,
	}))
	require.NoError(t, db.CreateMessage(&model.Message{ID: 603, ApplicationID: 502, Title: "m3", Message: "c"}))
	require.NoError(t, db.CreatePluginConf(&model.PluginConf{
		ID: 702, UserID: 2, ModulePath: "reset/path", Token: "reset-conf-702",
		ApplicationID: 502, Config: []byte("secret: two\n"),
	}))

	// A different plugin path with its own app and message must never be touched.
	require.NoError(t, db.CreateApplication(&model.Application{
		ID: 503, UserID: 1, Token: "other-app-503", Name: "other plugin app", Internal: true,
	}))
	require.NoError(t, db.CreateMessage(&model.Message{ID: 604, ApplicationID: 503, Title: "other", Message: "d"}))
	require.NoError(t, db.CreatePluginConf(&model.PluginConf{
		ID: 703, UserID: 1, ModulePath: "other/path", Token: "other-conf-703",
		ApplicationID: 503,
	}))

	// A user-created (non internal) application of user 1.
	require.NoError(t, db.CreateApplication(&model.Application{
		ID: 504, UserID: 1, Token: "manual-app-504", Name: "manual", Internal: false,
	}))
	require.NoError(t, db.CreateMessage(&model.Message{ID: 605, ApplicationID: 504, Title: "manual", Message: "e"}))
}

func TestResetPluginData_AdminScopeDeletesAllMatching(t *testing.T) {
	tmpDir := test.NewTmpDir("gotify_reset_admin")
	defer tmpDir.Clean()
	db, err := New("sqlite3", tmpDir.Path("reset.db"), "admin", "pw", 5, true, fixedNow)
	require.NoError(t, err)
	defer db.Close()
	seedResetFixture(t, db)

	report, err := db.ResetPluginData("reset/path", 0, false)
	require.NoError(t, err)
	require.NotNil(t, report)

	assert.Equal(t, "reset/path", report.ModulePath)
	assert.Equal(t, 2, report.DeletedConfs)
	assert.Equal(t, 2, report.DeletedApplications)
	assert.Equal(t, int64(3), report.DeletedMessages)
	require.Len(t, report.Targets, 2)

	// Matching rows are gone.
	for _, id := range []uint{701, 702} {
		conf, err := db.GetPluginConfByID(id)
		require.NoError(t, err)
		assert.Nil(t, conf, "conf %d must be deleted", id)
	}
	for _, id := range []uint{501, 502} {
		app, err := db.GetApplicationByID(id)
		require.NoError(t, err)
		assert.Nil(t, app, "app %d must be deleted", id)
	}
	for _, id := range []uint{601, 602, 603} {
		msg, err := db.GetMessageByID(id)
		require.NoError(t, err)
		assert.Nil(t, msg, "message %d must be deleted", id)
	}

	// Other plugin path and the manual application survive with their messages.
	conf703, err := db.GetPluginConfByID(703)
	require.NoError(t, err)
	assert.NotNil(t, conf703)
	app503, err := db.GetApplicationByID(503)
	require.NoError(t, err)
	assert.NotNil(t, app503)
	msg604, err := db.GetMessageByID(604)
	require.NoError(t, err)
	assert.NotNil(t, msg604)
	app504, err := db.GetApplicationByID(504)
	require.NoError(t, err)
	assert.NotNil(t, app504)
	msg605, err := db.GetMessageByID(605)
	require.NoError(t, err)
	assert.NotNil(t, msg605)
}

func TestResetPluginData_OwnerScopeDeletesOnlyOwnRows(t *testing.T) {
	tmpDir := test.NewTmpDir("gotify_reset_owner")
	defer tmpDir.Clean()
	db, err := New("sqlite3", tmpDir.Path("reset.db"), "admin", "pw", 5, true, fixedNow)
	require.NoError(t, err)
	defer db.Close()
	seedResetFixture(t, db)

	// User 2 (non admin) resetting their own scope must only remove conf 702.
	report, err := db.ResetPluginData("reset/path", 2, true)
	require.NoError(t, err)
	assert.Equal(t, 1, report.DeletedConfs)
	assert.Equal(t, 1, report.DeletedApplications)
	assert.Equal(t, int64(1), report.DeletedMessages)
	require.Len(t, report.Targets, 1)
	assert.Equal(t, uint(702), report.Targets[0].PluginConfID)

	conf702, err := db.GetPluginConfByID(702)
	require.NoError(t, err)
	assert.Nil(t, conf702)
	app502, err := db.GetApplicationByID(502)
	require.NoError(t, err)
	assert.Nil(t, app502)
	msg603, err := db.GetMessageByID(603)
	require.NoError(t, err)
	assert.Nil(t, msg603)

	// User 1's matching configuration and all unrelated data remain.
	conf701, err := db.GetPluginConfByID(701)
	require.NoError(t, err)
	require.NotNil(t, conf701)
	assert.Equal(t, []byte("secret: one\n"), conf701.Config)
	app501, err := db.GetApplicationByID(501)
	require.NoError(t, err)
	assert.NotNil(t, app501)
	msg601, err := db.GetMessageByID(601)
	require.NoError(t, err)
	assert.NotNil(t, msg601)
	msg602, err := db.GetMessageByID(602)
	require.NoError(t, err)
	assert.NotNil(t, msg602)
}

// TestResetPluginData_RollbackOnFailure injects a database failure inside the
// reset transaction (a SQLite trigger that aborts message deletion). The
// transaction must roll back so no configuration or application is deleted
// — the core "config deleted but application still alive" hazard.
func TestResetPluginData_RollbackOnFailure(t *testing.T) {
	tmpDir := test.NewTmpDir("gotify_reset_rollback")
	defer tmpDir.Clean()
	db, err := New("sqlite3", tmpDir.Path("reset.db"), "admin", "pw", 5, true, fixedNow)
	require.NoError(t, err)
	defer db.Close()
	seedResetFixture(t, db)

	err = db.DB.Exec(`CREATE TRIGGER fail_reset_message_delete
		AFTER DELETE ON messages
		BEGIN
			SELECT RAISE(ABORT, 'injected message delete failure');
		END;`).Error
	require.NoError(t, err)

	_, err = db.ResetPluginData("reset/path", 0, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "injected message delete failure")

	// Everything must still exist exactly as seeded.
	for _, id := range []uint{701, 702, 703} {
		conf, qerr := db.GetPluginConfByID(id)
		require.NoError(t, qerr)
		assert.NotNil(t, conf, "conf %d must survive rolled-back reset", id)
	}
	for _, id := range []uint{501, 502, 503, 504} {
		app, qerr := db.GetApplicationByID(id)
		require.NoError(t, qerr)
		assert.NotNil(t, app, "app %d must survive rolled-back reset", id)
	}
	for _, id := range []uint{601, 602, 603, 604, 605} {
		msg, qerr := db.GetMessageByID(id)
		require.NoError(t, qerr)
		assert.NotNil(t, msg, "message %d must survive rolled-back reset", id)
	}

	// After removing the fault the same reset succeeds.
	require.NoError(t, db.DB.Exec(`DROP TRIGGER fail_reset_message_delete`).Error)
	report, err := db.ResetPluginData("reset/path", 0, false)
	require.NoError(t, err)
	assert.Equal(t, 2, report.DeletedConfs)
	assert.Equal(t, 2, report.DeletedApplications)
	assert.Equal(t, int64(3), report.DeletedMessages)
}

func TestGetPluginConfsByModulePath(t *testing.T) {
	tmpDir := test.NewTmpDir("gotify_reset_query")
	defer tmpDir.Clean()
	db, err := New("sqlite3", tmpDir.Path("reset.db"), "admin", "pw", 5, true, fixedNow)
	require.NoError(t, err)
	defer db.Close()
	seedResetFixture(t, db)

	confs, err := db.GetPluginConfsByModulePath("reset/path")
	require.NoError(t, err)
	assert.Len(t, confs, 2)

	confs, err = db.GetPluginConfsByModulePath("does/not/exist")
	require.NoError(t, err)
	assert.Empty(t, confs)

	count, err := db.CountMessagesByApplication(501)
	require.NoError(t, err)
	assert.Equal(t, int64(2), count)
}
