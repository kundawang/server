package database

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/gotify/server/v3/auth/password"
	"github.com/gotify/server/v3/fracdex"
	"github.com/gotify/server/v3/model"
	"github.com/mattn/go-isatty"
	"github.com/rs/zerolog/log"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// gormLogWriter routes gorm logger output through zerolog.
type gormLogWriter struct{}

func (gormLogWriter) Printf(format string, args ...any) {
	log.Warn().Str("component", "gorm").Msgf(format, args...)
}

var mkdirAll = os.MkdirAll

// Options configures the databases opened by New.
type Options struct {
	// Dialect and Connection describe the main database that holds users,
	// applications, clients, plugin configurations (and, unless
	// MessagesConnection is set, messages).
	Dialect    string
	Connection string

	// MessagesDialect and MessagesConnection optionally describe a second
	// database that holds messages only. When MessagesConnection is empty,
	// messages stay in the main database (the historical single-file layout).
	MessagesDialect    string
	MessagesConnection string

	DefaultUser                 string
	DefaultPass                 string
	Strength                    int
	CreateDefaultUserIfNotExist bool
	Now                         func() time.Time
}

// openDialect opens one gorm database for the given dialect and connection.
func openDialect(dialect, connection string, now func() time.Time) (*gorm.DB, error) {
	createDirectoryIfSqlite(dialect, connection)

	dbLogger := logger.New(gormLogWriter{}, logger.Config{
		SlowThreshold:             200 * time.Millisecond,
		LogLevel:                  logger.Warn,
		IgnoreRecordNotFoundError: true,
		Colorful:                  isatty.IsTerminal(os.Stderr.Fd()),
	})
	gormConfig := &gorm.Config{
		Logger:                                   dbLogger,
		DisableForeignKeyConstraintWhenMigrating: true,
		TranslateError:                           true,
		NowFunc:                                  now,
	}

	var db *gorm.DB
	err := errors.New("unsupported dialect: " + dialect)

	switch dialect {
	case "mysql":
		db, err = gorm.Open(mysql.Open(connection), gormConfig)
	case "postgres":
		db, err = gorm.Open(postgres.Open(connection), gormConfig)
	case "sqlite3":
		db, err = gorm.Open(sqlite.Open(connection), gormConfig)
	}

	if err != nil {
		return nil, err
	}

	sqldb, err := db.DB()
	if err != nil {
		return nil, err
	}

	// We normally don't need that much connections, so we limit them. F.ex. mysql complains about
	// "too many connections", while load testing Gotify.
	sqldb.SetMaxOpenConns(10)

	if dialect == "sqlite3" {
		// We use the database connection inside the handlers from the http
		// framework, therefore concurrent access occurs. Sqlite cannot handle
		// concurrent writes, so we limit sqlite to one connection.
		// see https://github.com/mattn/go-sqlite3/issues/274
		sqldb.SetMaxOpenConns(1)
	}

	if dialect == "mysql" {
		// Mysql has a setting called wait_timeout, which defines the duration
		// after which a connection may not be used anymore.
		// The default for this setting on mariadb is 10 minutes.
		// See https://github.com/docker-library/mariadb/issues/113
		sqldb.SetConnMaxLifetime(9 * time.Minute)
	}

	return db, nil
}

// New creates a new wrapper for the gorm database framework.
func New(dialect, connection, defaultUser, defaultPass string, strength int, createDefaultUserIfNotExist bool, now func() time.Time) (*GormDatabase, error) {
	return NewWithOptions(Options{
		Dialect:                     dialect,
		Connection:                  connection,
		DefaultUser:                 defaultUser,
		DefaultPass:                 defaultPass,
		Strength:                    strength,
		CreateDefaultUserIfNotExist: createDefaultUserIfNotExist,
		Now:                         now,
	})
}

// NewWithOptions creates the database wrapper for the main database and, if
// configured, a separate message database.
func NewWithOptions(opts Options) (*GormDatabase, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}

	if opts.MessagesConnection != "" {
		if opts.MessagesDialect == "" {
			opts.MessagesDialect = opts.Dialect
		}
		if opts.MessagesDialect != "sqlite3" {
			return nil, errors.New("a separate message database is only supported for sqlite3")
		}
		if opts.Dialect != "sqlite3" {
			return nil, errors.New("a separate message database is only supported when the main database is sqlite3")
		}
		same, err := sameFile(opts.Connection, opts.MessagesConnection)
		if err != nil {
			return nil, err
		}
		if same {
			return nil, errors.New("main and message database must be different files")
		}
	}

	mainDB, err := openDialect(opts.Dialect, opts.Connection, opts.Now)
	if err != nil {
		return nil, err
	}

	mainModels := []any{new(model.User), new(model.Application), new(model.Client), new(model.PluginConf)}
	if opts.MessagesConnection == "" {
		mainModels = append(mainModels, new(model.Message))
	}
	if err := mainDB.AutoMigrate(mainModels...); err != nil {
		closeDB(mainDB)
		return nil, err
	}

	state, err := readMessageStoreState(mainDB)
	if err != nil {
		closeDB(mainDB)
		return nil, err
	}

	split := opts.MessagesConnection != ""
	if !split && state != nil {
		// Messages were migrated to a separate database, but the server is
		// started without it. Serving from the empty main database would
		// silently hide every message.
		closeDB(mainDB)
		return nil, fmt.Errorf("messages are stored in the separate database %q; set GOTIFY_DATABASE_MESSAGES_CONNECTION to that value or run `gotify merge-messages` before starting without it", state.MessagesConnection)
	}

	var msgDB *gorm.DB
	if split {
		if state != nil {
			if same, err := sameFile(state.MessagesConnection, opts.MessagesConnection); err == nil && !same {
				closeDB(mainDB)
				return nil, fmt.Errorf("messages were migrated to the separate database %q, but GOTIFY_DATABASE_MESSAGES_CONNECTION points to %q; use the recorded path or run `gotify merge-messages`", state.MessagesConnection, opts.MessagesConnection)
			}
		}
		msgDB, err = openDialect(opts.MessagesDialect, opts.MessagesConnection, opts.Now)
		if err != nil {
			closeDB(mainDB)
			return nil, err
		}
		if err := msgDB.AutoMigrate(new(model.Message)); err != nil {
			closeDB(msgDB)
			closeDB(mainDB)
			return nil, err
		}

		// Refuse to start in the split layout while the main database still
		// holds messages. Serving from the empty message database would hide
		// all existing messages and could cause ID reuse; the offline
		// migrate-messages command must be run first.
		if mainDB.Migrator().HasTable(new(model.Message)) {
			var stale int64
			if err := mainDB.Model(new(model.Message)).Count(&stale).Error; err != nil {
				closeDB(msgDB)
				closeDB(mainDB)
				return nil, err
			}
			if stale > 0 {
				closeDB(msgDB)
				closeDB(mainDB)
				if state != nil {
					return nil, fmt.Errorf("main database still contains %d messages although the migration is marked complete; a previous rollback probably did not finish, run `gotify merge-messages` and then `gotify migrate-messages` again", stale)
				}
				return nil, fmt.Errorf("main database still contains %d messages; stop the server and run `gotify migrate-messages` before enabling GOTIFY_DATABASE_MESSAGES_CONNECTION", stale)
			}
		}

		// The state marker is written by the migration. If it is missing,
		// record the split layout now, so that a later start without the
		// message database is rejected instead of silently hiding messages.
		if state == nil {
			if err := writeMessageStoreState(mainDB, opts.MessagesConnection, opts.Now()); err != nil {
				closeDB(msgDB)
				closeDB(mainDB)
				return nil, err
			}
		}
	}

	userCount := int64(0)
	mainDB.Find(new(model.User)).Count(&userCount)
	if opts.CreateDefaultUserIfNotExist && userCount == 0 {
		pass, err := password.CreatePassword(opts.DefaultPass, opts.Strength)
		if err != nil {
			closeDB(msgDB)
			closeDB(mainDB)
			return nil, err
		}
		mainDB.Create(&model.User{Name: opts.DefaultUser, Pass: pass, Admin: true})
	}

	if err := mainDB.Transaction(fillMissingSortKeys, &sql.TxOptions{Isolation: sql.LevelSerializable}); err != nil {
		closeDB(msgDB)
		closeDB(mainDB)
		return nil, err
	}

	if err := mainDB.Transaction(func(tx *gorm.DB) error { return fillMissingCreatedAt(tx, opts.Now()) }, &sql.TxOptions{Isolation: sql.LevelSerializable}); err != nil {
		closeDB(msgDB)
		closeDB(mainDB)
		return nil, err
	}

	return &GormDatabase{DB: mainDB, Messages: msgDB}, nil
}

func (d *GormDatabase) updateExisting(value any) error {
	return d.DB.Select("*").Updates(value).Error
}

func fillMissingCreatedAt(db *gorm.DB, now time.Time) error {
	models := []any{
		new(model.User),
		new(model.Application),
		new(model.Client),
		new(model.PluginConf),
	}
	for _, m := range models {
		if err := db.Model(m).Where("created_at IS NULL").UpdateColumn("created_at", now).Error; err != nil {
			return err
		}
	}
	return nil
}

func fillMissingSortKeys(db *gorm.DB) error {
	missingSort := int64(0)
	if err := db.Model(new(model.Application)).Where("sort_key IS NULL OR sort_key = ''").Count(&missingSort).Error; err != nil {
		return err
	}

	if missingSort == 0 {
		return nil
	}

	var apps []*model.Application
	if err := db.Order("user_id, sort_key, id ASC").Find(&apps).Error; err != nil && err != gorm.ErrRecordNotFound {
		return err
	}
	log.Info().Int("count", len(apps)).Msg("Migrating application sort keys")

	sortKey := ""
	currentUser := uint(math.MaxUint)
	var err error
	for _, app := range apps {
		if currentUser != app.UserID {
			sortKey = ""
			currentUser = app.UserID
		}
		sortKey, err = fracdex.KeyBetween(sortKey, "")
		if err != nil {
			return err
		}
		app.SortKey = sortKey
	}
	return db.Save(apps).Error
}

// MessageStoreState records that messages were moved to a separate database.
// It is written by `gotify migrate-messages` and removed by
// `gotify merge-messages`, so that starting the server with the wrong
// configuration fails loudly instead of silently hiding messages.
type MessageStoreState struct {
	ID                 uint   `gorm:"primaryKey;autoIncrement"`
	MessagesConnection string `gorm:"type:text"`
	MigratedAt         time.Time
}

// readMessageStoreState returns the marker row or nil if the migration has
// not been completed on this database.
func readMessageStoreState(db *gorm.DB) (*MessageStoreState, error) {
	if !db.Migrator().HasTable(new(MessageStoreState)) {
		return nil, nil
	}
	state := new(MessageStoreState)
	err := db.First(state).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return state, nil
}

func writeMessageStoreState(db *gorm.DB, connection string, now time.Time) error {
	if err := db.AutoMigrate(new(MessageStoreState)); err != nil {
		return err
	}
	if err := db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(new(MessageStoreState)).Error; err != nil {
		return err
	}
	return db.Create(&MessageStoreState{MessagesConnection: connection, MigratedAt: now}).Error
}

func clearMessageStoreState(db *gorm.DB) error {
	if !db.Migrator().HasTable(new(MessageStoreState)) {
		return nil
	}
	return db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(new(MessageStoreState)).Error
}

// createDirectoryIfSqlite creates the parent directory for sqlite files.
func createDirectoryIfSqlite(dialect, connection string) {
	if dialect == "sqlite3" {
		if _, err := os.Stat(filepath.Dir(connection)); os.IsNotExist(err) {
			if err := mkdirAll(filepath.Dir(connection), 0o777); err != nil {
				panic(err)
			}
		}
	}
}

// GormDatabase is a wrapper for the gorm framework.
type GormDatabase struct {
	DB *gorm.DB
	// Messages is the database holding messages when a separate message
	// database is configured. It is nil in the default single-database layout.
	Messages *gorm.DB
}

// msg returns the gorm handle that stores messages.
func (d *GormDatabase) msg() *gorm.DB {
	if d.Messages != nil {
		return d.Messages
	}
	return d.DB
}

// SeparateMessages reports whether messages live in their own database.
func (d *GormDatabase) SeparateMessages() bool {
	return d.Messages != nil
}

// Close closes the gorm database connections.
func (d *GormDatabase) Close() {
	closeDB(d.DB)
	if d.Messages != nil {
		closeDB(d.Messages)
	}
}

func closeDB(db *gorm.DB) {
	sqldb, err := db.DB()
	if err != nil {
		return
	}
	sqldb.Close()
}
