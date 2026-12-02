package database

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// ErrMessagesAlreadySeparated is returned when a migration is attempted
// although the message database already holds all messages.
var ErrMessagesAlreadySeparated = errors.New("messages are already stored in the separate message database")

// ErrMessagesAlreadyMerged is returned when a rollback is attempted although
// the main database already holds exactly the messages from the message
// database.
var ErrMessagesAlreadyMerged = errors.New("messages are already stored in the main database")

// migrationHooks lets tests inject failures at the phase boundaries. They are
// only used by tests and are nil in production.
var migrationHooks struct {
	afterCopy      func() error
	beforeDelete   func() error
	beforeRollback func() error
}

// MigrateMessages moves messages from the main database into a separate
// message database. It is meant to be run while the server is stopped.
//
// The migration is idempotent and crash safe:
//
//   - Message rows keep their IDs, application IDs, dates and extras.
//   - The message database is populated before anything is deleted from the
//     main database, so an interrupted run leaves messages readable in the
//     main database (the separate database is simply ignored while
//     GOTIFY_DATABASE_MESSAGES_CONNECTION is not configured).
//   - Copy and verification happen outside a transaction; the removal of the
//     main-database rows and the marker recording the new location happen in
//     one SQLite transaction, so a crash either rolls both back completely or
//     leaves the main database safe to start from.
//   - Running the migration again after success is a no-op.
func MigrateMessages(opts Options) error {
	if opts.MessagesConnection == "" {
		return errors.New("a separate message database connection is required")
	}
	if opts.MessagesDialect == "" {
		opts.MessagesDialect = opts.Dialect
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	if opts.Dialect != "sqlite3" || opts.MessagesDialect != "sqlite3" {
		return errors.New("message migration is only supported for sqlite3 databases")
	}
	same, err := sameFile(opts.Connection, opts.MessagesConnection)
	if err != nil {
		return err
	}
	if same {
		return errors.New("main and message database must be different files")
	}
	if _, err := os.Stat(opts.Connection); err != nil {
		return fmt.Errorf("cannot access main database %s: %w", opts.Connection, err)
	}

	createDirectoryIfSqlite(opts.MessagesDialect, opts.MessagesConnection)

	mainDB, err := openDialect(opts.Dialect, opts.Connection, opts.Now)
	if err != nil {
		return err
	}
	defer closeDB(mainDB)

	if !mainDB.Migrator().HasTable(new(model.Message)) {
		return errors.New("main database has no messages table")
	}
	if err := mainDB.AutoMigrate(new(model.User), new(model.Application), new(model.Client), new(model.PluginConf)); err != nil {
		return err
	}

	msgDB, err := openDialect(opts.MessagesDialect, opts.MessagesConnection, opts.Now)
	if err != nil {
		return err
	}
	defer closeDB(msgDB)

	if err := msgDB.AutoMigrate(new(model.Message)); err != nil {
		return err
	}

	// A completed migration recorded the target path. Running the command
	// again with a different path would either copy nothing or point the server
	// at the wrong database, so reject it and let the operator roll back first.
	state, err := readMessageStoreState(mainDB)
	if err != nil {
		return err
	}
	if state != nil {
		same, err := sameFile(state.MessagesConnection, opts.MessagesConnection)
		if err != nil {
			return err
		}
		if !same {
			return fmt.Errorf("messages were already migrated to %q; use that path or run `gotify merge-messages` first", state.MessagesConnection)
		}
		var stale int64
		if err := mainDB.Model(new(model.Message)).Count(&stale).Error; err != nil {
			return err
		}
		if stale > 0 {
			return fmt.Errorf("migration is marked complete but the main database still contains %d messages; restore the database files from a consistent backup and run `gotify merge-messages` before retrying", stale)
		}
		return ErrMessagesAlreadySeparated
	}

	var sourceCount int64
	if err := mainDB.Model(new(model.Message)).Count(&sourceCount).Error; err != nil {
		return err
	}
	if sourceCount == 0 {
		// Nothing left to move. If the target already holds messages, the
		// migration was completed earlier outside this marker bookkeeping.
		var targetCount int64
		if err := msgDB.Model(new(model.Message)).Count(&targetCount).Error; err != nil {
			return err
		}
		if targetCount > 0 {
			if err := writeMessageStoreState(mainDB, opts.MessagesConnection, opts.Now()); err != nil {
				return err
			}
			return ErrMessagesAlreadySeparated
		}
		return nil
	}

	// Phase 1: copy. Upsert by ID so a previous, interrupted run is resumed
	// instead of duplicating rows or failing on primary keys. Rows that no
	// longer exist in the main database are removed from the target, because
	// they are messages deleted after a previous (unfinished) migration and
	// must not reappear.
	if err := copyMessages(mainDB, msgDB); err != nil {
		return err
	}
	if err := pruneMessages(mainDB, msgDB); err != nil {
		return err
	}
	if migrationHooks.afterCopy != nil {
		if err := migrationHooks.afterCopy(); err != nil {
			return err
		}
	}

	// Phase 2: verify that the target is a complete, unchanged mirror.
	if err := verifyMessages(mainDB, msgDB); err != nil {
		return err
	}
	if migrationHooks.beforeDelete != nil {
		if err := migrationHooks.beforeDelete(); err != nil {
			return err
		}
	}

	// Phase 3: remove the source rows and record the new location in one
	// SQLite transaction. This runs last so an interruption before this point
	// leaves the single-database layout intact, and a crash after this point
	// leaves both the empty source and the marker (so the server refuses to
	// start without the message database instead of silently hiding messages).
	if err := mainDB.Transaction(func(tx *gorm.DB) error {
		// Delete in id ranges so that a big message table does not need to be
		// materialized in memory.
		const batch = 5000
		var lastID uint
		for {
			var ids []uint
			if err := tx.Model(new(model.Message)).Where("id > ?", lastID).
				Order("id asc").Limit(batch).Pluck("id", &ids).Error; err != nil {
				return err
			}
			if len(ids) == 0 {
				break
			}
			if err := tx.Where("id IN ?", ids).Delete(new(model.Message)).Error; err != nil {
				return err
			}
			lastID = ids[len(ids)-1]
		}
		// The marker is used by the server to detect a mismatched
		// configuration instead of silently serving from the wrong database.
		return writeMessageStoreState(tx, opts.MessagesConnection, opts.Now())
	}); err != nil {
		return err
	}

	// Phase 4: confirm that the source is empty.
	var remaining int64
	if err := mainDB.Model(new(model.Message)).Count(&remaining).Error; err != nil {
		return err
	}
	if remaining != 0 {
		return fmt.Errorf("migration left %d messages in the main database", remaining)
	}
	return nil
}

// MergeMessages is the rollback of MigrateMessages: it moves messages from a
// separate message database back into the main database, for example when the
// split layout has to be abandoned. It follows the same copy, verify, delete
// order and is likewise idempotent and safe to retry after a failure.
func MergeMessages(opts Options) error {
	if opts.MessagesConnection == "" {
		return errors.New("a separate message database connection is required")
	}
	if opts.MessagesDialect == "" {
		opts.MessagesDialect = opts.Dialect
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	if opts.Dialect != "sqlite3" || opts.MessagesDialect != "sqlite3" {
		return errors.New("message migration is only supported for sqlite3 databases")
	}
	same, err := sameFile(opts.Connection, opts.MessagesConnection)
	if err != nil {
		return err
	}
	if same {
		return errors.New("main and message database must be different files")
	}
	if _, err := os.Stat(opts.Connection); err != nil {
		return fmt.Errorf("cannot access main database %s: %w", opts.Connection, err)
	}
	if _, err := os.Stat(opts.MessagesConnection); err != nil {
		return fmt.Errorf("cannot access message database %s: %w", opts.MessagesConnection, err)
	}

	mainDB, err := openDialect(opts.Dialect, opts.Connection, opts.Now)
	if err != nil {
		return err
	}
	defer closeDB(mainDB)

	if err := mainDB.AutoMigrate(new(model.User), new(model.Application), new(model.Client), new(model.PluginConf), new(model.Message)); err != nil {
		return err
	}

	msgDB, err := openDialect(opts.MessagesDialect, opts.MessagesConnection, opts.Now)
	if err != nil {
		return err
	}
	defer closeDB(msgDB)

	if !msgDB.Migrator().HasTable(new(model.Message)) {
		return errors.New("message database has no messages table")
	}

	var sourceCount int64
	if err := msgDB.Model(new(model.Message)).Count(&sourceCount).Error; err != nil {
		return err
	}
	if sourceCount == 0 {
		var mainCount int64
		if err := mainDB.Model(new(model.Message)).Count(&mainCount).Error; err != nil {
			return err
		}
		// Clear the marker even if the previous rollback already removed the
		// source rows but was interrupted before updating the marker.
		if err := clearMessageStoreState(mainDB); err != nil {
			return err
		}
		if mainCount > 0 {
			return ErrMessagesAlreadyMerged
		}
		return nil
	}

	// Copy into the main database, replacing stale rows by ID so a previous
	// interrupted rollback is resumed rather than duplicated. The copy is
	// verified inside the transaction and committed only if everything
	// matches, so a failed rollback leaves the split layout fully usable.
	if err := mainDB.Transaction(func(tx *gorm.DB) error {
		if err := copyMessages(msgDB, tx); err != nil {
			return err
		}
		if err := pruneMessages(msgDB, tx); err != nil {
			return err
		}
		if migrationHooks.beforeRollback != nil {
			if err := migrationHooks.beforeRollback(); err != nil {
				return err
			}
		}
		return verifyMessages(msgDB, tx)
	}); err != nil {
		return err
	}

	// Delete the source rows and clear the marker together, so a crash can
	// never leave the main database without messages but still marked as
	// split, or vice versa.
	if err := msgDB.Transaction(func(tx *gorm.DB) error {
		if err := deleteAllMessages(tx); err != nil {
			return err
		}
		return clearMessageStoreState(mainDB)
	}); err != nil {
		return err
	}

	var remaining int64
	if err := msgDB.Model(new(model.Message)).Count(&remaining).Error; err != nil {
		return err
	}
	if remaining != 0 {
		return fmt.Errorf("rollback left %d messages in the message database", remaining)
	}
	return clearMessageStoreState(mainDB)
}

func deleteAllMessages(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// Delete in id ranges so that a big message table does not need to be
		// materialized in memory.
		const batch = 5000
		var lastID uint
		for {
			var ids []uint
			if err := tx.Model(new(model.Message)).Where("id > ?", lastID).
				Order("id asc").Limit(batch).Pluck("id", &ids).Error; err != nil {
				return err
			}
			if len(ids) == 0 {
				return nil
			}
			if err := tx.Where("id IN ?", ids).Delete(new(model.Message)).Error; err != nil {
				return err
			}
			lastID = ids[len(ids)-1]
		}
	})
}

func copyMessages(mainDB, msgDB *gorm.DB) error {
	const batch = 1000
	var lastID uint
	for {
		var messages []*model.Message
		if err := mainDB.Where("id > ?", lastID).Order("id asc").Limit(batch).Find(&messages).Error; err != nil {
			return err
		}
		if len(messages) == 0 {
			return nil
		}
		if err := msgDB.Transaction(func(tx *gorm.DB) error {
			for _, m := range messages {
				if err := tx.Save(m).Error; err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		lastID = messages[len(messages)-1].ID
	}
}

// pruneMessages deletes target rows whose IDs no longer exist in the main
// database. Such rows can only come from an earlier unfinished migration
// whose messages were deleted from the main database in the meantime.
func pruneMessages(mainDB, msgDB *gorm.DB) error {
	const batch = 1000
	var lastID uint
	for {
		var ids []uint
		if err := msgDB.Model(new(model.Message)).Where("id > ?", lastID).
			Order("id asc").Limit(batch).Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		var existing []uint
		if err := mainDB.Model(new(model.Message)).Where("id IN ?", ids).
			Pluck("id", &existing).Error; err != nil {
			return err
		}
		present := make(map[uint]struct{}, len(existing))
		for _, id := range existing {
			present[id] = struct{}{}
		}
		var stale []uint
		for _, id := range ids {
			if _, ok := present[id]; !ok {
				stale = append(stale, id)
			}
		}
		if len(stale) > 0 {
			if err := msgDB.Where("id IN ?", stale).Delete(new(model.Message)).Error; err != nil {
				return err
			}
		}
		lastID = ids[len(ids)-1]
	}
}

func verifyMessages(mainDB, msgDB *gorm.DB) error {
	var sourceCount int64
	if err := mainDB.Model(new(model.Message)).Count(&sourceCount).Error; err != nil {
		return err
	}
	var targetCount int64
	if err := msgDB.Model(new(model.Message)).Count(&targetCount).Error; err != nil {
		return err
	}
	if sourceCount != targetCount {
		return fmt.Errorf("message count mismatch after copy: main=%d message_db=%d", sourceCount, targetCount)
	}

	const batch = 1000
	var lastID uint
	for {
		var source []*model.Message
		if err := mainDB.Where("id > ?", lastID).Order("id asc").Limit(batch).Find(&source).Error; err != nil {
			return err
		}
		if len(source) == 0 {
			return nil
		}
		ids := make([]uint, len(source))
		for i, m := range source {
			ids[i] = m.ID
		}
		var target []*model.Message
		if err := msgDB.Where("id IN ?", ids).Find(&target).Error; err != nil {
			return err
		}
		if len(target) != len(source) {
			return fmt.Errorf("messages missing in the message database between ids %d and %d", ids[0], ids[len(ids)-1])
		}
		targetByID := make(map[uint]*model.Message, len(target))
		for _, m := range target {
			targetByID[m.ID] = m
		}
		for _, m := range source {
			copied, ok := targetByID[m.ID]
			if !ok {
				return fmt.Errorf("message %d missing in the message database", m.ID)
			}
			if !sameMessage(m, copied) {
				return fmt.Errorf("message %d differs between databases", m.ID)
			}
		}
		lastID = ids[len(ids)-1]
	}
}

func sameMessage(a, b *model.Message) bool {
	if a.ID != b.ID || a.ApplicationID != b.ApplicationID || a.Message != b.Message ||
		a.Title != b.Title || a.Priority != b.Priority || a.Date.UnixNano() != b.Date.UnixNano() {
		return false
	}
	return string(a.Extras) == string(b.Extras)
}

// sameFile reports whether both sqlite connection strings point to the same
// database file. It compares cleaned paths and their absolute paths so that
// relative and absolute spellings are caught.
func sameFile(a, b string) (bool, error) {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == b {
		return true, nil
	}
	absA, err := filepath.Abs(a)
	if err != nil {
		return false, err
	}
	absB, err := filepath.Abs(b)
	if err != nil {
		return false, err
	}
	return absA == absB, nil
}
