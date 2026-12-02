package database

import (
	"testing"

	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMigration(t *testing.T) {
	suite.Run(t, &MigrationSuite{})
}

type MigrationSuite struct {
	suite.Suite
	tmpDir test.TmpDir
}

func (s *MigrationSuite) BeforeTest(suiteName, testName string) {
	s.tmpDir = test.NewTmpDir("gotify_migrationsuite")
	db, err := gorm.Open(sqlite.Open(s.tmpDir.Path("test_obsolete.db")), &gorm.Config{})
	assert.NoError(s.T(), err)
	sqlDB, err := db.DB()
	assert.NoError(s.T(), err)
	defer sqlDB.Close()

	assert.Nil(s.T(), db.Migrator().CreateTable(new(model.User)))
	assert.Nil(s.T(), db.Create(&model.User{
		Name:  "test_user",
		Admin: true,
	}).Error)

	// we should not be able to create applications by now
	assert.False(s.T(), db.Migrator().HasTable(new(model.Application)))
}

func (s *MigrationSuite) AfterTest(suiteName, testName string) {
	assert.Nil(s.T(), s.tmpDir.Clean())
}

func (s *MigrationSuite) TestMigration() {
	db, err := New("sqlite3", s.tmpDir.Path("test_obsolete.db"), "admin", "admin", 6, true, fixedNow)
	assert.Nil(s.T(), err)
	defer db.Close()

	assert.True(s.T(), db.DB.Migrator().HasTable(new(model.Application)))

	// a user already exist, not adding a new user
	if user, err := db.GetUserByName("admin"); assert.NoError(s.T(), err) {
		assert.Nil(s.T(), user)
	}

	// the old user should persist
	if user, err := db.GetUserByName("test_user"); assert.NoError(s.T(), err) {
		assert.Equal(s.T(), true, user.Admin)
	}

	// we should be able to create applications
	if user, err := db.GetUserByName("test_user"); assert.NoError(s.T(), err) {
		assert.Nil(s.T(), db.CreateApplication(&model.Application{
			Token:       "A1234",
			UserID:      user.ID,
			Description: "this is a test application",
			Name:        "test application",
		}))
	}
	if app, err := db.GetApplicationByToken("A1234"); assert.NoError(s.T(), err) {
		assert.Equal(s.T(), "test application", app.Name)
	}
}

// TestMigrateAddsArchivedColumn verifies that a messages table created before
// the archive feature existed gets the new archived column, defaulting existing
// rows to non-archived so they keep showing up in the inbox.
func TestMigrateAddsArchivedColumn(t *testing.T) {
	// t.TempDir is auto-cleaned and, unlike a manually created /tmp directory,
	// is not affected by external tmp-cleanup during the test run.
	dbPath := t.TempDir() + "/legacy.db"

	// build a legacy schema: users, applications and messages without an archived column
	legacy, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	assert.NoError(t, err)
	assert.Nil(t, legacy.Migrator().CreateTable(new(model.User)))
	assert.Nil(t, legacy.Migrator().CreateTable(new(model.Application)))
	assert.Nil(t, legacy.Exec(
		"CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, application_id INTEGER, message TEXT, title TEXT, priority INTEGER, extras BLOB, date DATETIME)",
	).Error)
	assert.Nil(t, legacy.Create(&model.User{ID: 7, Name: "legacy-user"}).Error)
	assert.Nil(t, legacy.Create(&model.Application{ID: 7, UserID: 7, Token: "Alegacy"}).Error)
	assert.Nil(t, legacy.Exec(
		"INSERT INTO messages (id, application_id, message, title, priority, date) VALUES (11, 7, 'old', 'old', 0, ?)",
		fixedNow(),
	).Error)
	legacySQL, err := legacy.DB()
	assert.NoError(t, err)
	assert.NoError(t, legacySQL.Close())

	// opening the database runs AutoMigrate and must add the archived column
	migrated, err := New("sqlite3", dbPath, "admin", "admin", 6, false, fixedNow)
	assert.Nil(t, err)
	defer migrated.Close()

	assert.True(t, migrated.DB.Migrator().HasColumn(new(model.Message), "archived"))

	msg, err := migrated.GetMessageByID(11)
	assert.NoError(t, err)
	if assert.NotNil(t, msg) {
		assert.False(t, msg.Archived, "pre-existing messages must default to the inbox")
	}

	// the migrated message is visible in the inbox and absent from the archive
	inbox, err := migrated.GetMessagesByUserSince(7, 10, 0, false)
	assert.NoError(t, err)
	assert.Len(t, inbox, 1)
	archived, err := migrated.GetMessagesByUserSince(7, 10, 0, true)
	assert.NoError(t, err)
	assert.Empty(t, archived)
}
