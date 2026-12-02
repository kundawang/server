package database

import (
	"errors"
	"strings"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/ratelimit"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RateLimitStore is the GORM-backed persistent ratelimit.Store.
//
// Every deduction runs in a single transaction: the bucket row is loaded
// (with a row lock on dialects that support SELECT ... FOR UPDATE), refilled
// and consumed using the pure token-bucket math, and written back. The
// per-application mutex in ratelimit.Limiter serializes deductions within the
// process and the database transaction/row lock serializes across
// connections, so concurrent publishers can never over-spend a bucket.
type RateLimitStore struct {
	db *GormDatabase
	// rowLocks reports whether the dialect supports SELECT ... FOR UPDATE.
	// SQLite does not; Gotify also limits SQLite to a single connection.
	rowLocks bool
}

// NewRateLimitStore creates a RateLimitStore backed by db.
func NewRateLimitStore(db *GormDatabase) *RateLimitStore {
	return &RateLimitStore{db: db, rowLocks: db.DB.Name() != "sqlite3"}
}

// Acquire implements ratelimit.Store.
func (s *RateLimitStore) Acquire(appID uint, cfg ratelimit.Config, now time.Time) (ratelimit.Decision, error) {
	decision, err := s.acquireOnce(appID, cfg, now)
	if err != nil && isDuplicateStateError(err) {
		// The row was inserted by a concurrent transaction between our
		// SELECT and INSERT. Retry against the committed row.
		decision, err = s.acquireOnce(appID, cfg, now)
	}
	return decision, err
}

func (s *RateLimitStore) acquireOnce(appID uint, cfg ratelimit.Config, now time.Time) (ratelimit.Decision, error) {
	var decision ratelimit.Decision
	err := s.db.DB.Transaction(func(tx *gorm.DB) error {
		dec, err := applyRateLimitDeduction(tx, appID, cfg, now, s.rowLocks)
		if err != nil {
			return err
		}
		decision = dec
		return nil
	})
	return decision, err
}

// Reset implements ratelimit.Store by deleting the bucket row. The next
// Acquire recreates a full bucket with the current configuration.
func (s *RateLimitStore) Reset(appID uint) error {
	return s.deleteState(appID)
}

// Delete implements ratelimit.Store.
func (s *RateLimitStore) Delete(appID uint) error {
	return s.deleteState(appID)
}

func (s *RateLimitStore) deleteState(appID uint) error {
	return s.db.DB.Where("app_id = ?", appID).Delete(&model.RateLimitState{}).Error
}

// applyRateLimitDeduction performs the read-refill-consume-write cycle inside
// the caller's transaction.
func applyRateLimitDeduction(tx *gorm.DB, appID uint, cfg ratelimit.Config, now time.Time, rowLocks bool) (ratelimit.Decision, error) {
	row, err := loadRateLimitStateForUpdate(tx, appID, rowLocks)
	if err != nil {
		return ratelimit.Decision{}, err
	}

	if row == nil {
		bucket := ratelimit.FreshBucket(appID, cfg, now)
		next, decision := bucket.Consume(cfg)
		state := &model.RateLimitState{
			AppID:         appID,
			Tokens:        next.Tokens,
			LastRefill:    next.LastRefill,
			RatePerMinute: next.RatePerMinute,
			Burst:         next.Burst,
			UpdatedAt:     now,
		}
		if err := tx.Create(state).Error; err != nil {
			return ratelimit.Decision{}, err
		}
		return decision, nil
	}

	bucket := rateLimitStateToBucket(row)
	if !bucket.Matches(cfg) {
		// The application's quota/burst configuration changed; never reuse
		// the old bucket balance for the new configuration.
		bucket = ratelimit.FreshBucket(appID, cfg, now)
	} else {
		bucket = bucket.Refill(cfg, now)
	}

	next, decision := bucket.Consume(cfg)
	if err := updateRateLimitState(tx, appID, next, now); err != nil {
		return ratelimit.Decision{}, err
	}
	return decision, nil
}

func updateRateLimitState(tx *gorm.DB, appID uint, bucket ratelimit.BucketState, now time.Time) error {
	return tx.Model(&model.RateLimitState{}).
		Where("app_id = ?", appID).
		Updates(map[string]any{
			"tokens":          bucket.Tokens,
			"last_refill":     bucket.LastRefill,
			"rate_per_minute": bucket.RatePerMinute,
			"burst":           bucket.Burst,
			"updated_at":      now,
		}).Error
}

func loadRateLimitStateForUpdate(tx *gorm.DB, appID uint, rowLocks bool) (*model.RateLimitState, error) {
	row := &model.RateLimitState{}
	query := tx.Where("app_id = ?", appID)
	// SQLite has no SELECT ... FOR UPDATE; Gotify limits SQLite to one
	// connection and the Limiter serializes per application in-process.
	if rowLocks {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err := query.First(row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

func rateLimitStateToBucket(row *model.RateLimitState) ratelimit.BucketState {
	return ratelimit.BucketState{
		AppID:         row.AppID,
		Tokens:        row.Tokens,
		LastRefill:    row.LastRefill,
		RatePerMinute: row.RatePerMinute,
		Burst:         row.Burst,
	}
}

func isDuplicateStateError(err error) bool {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	if err == nil {
		return false
	}
	msg := err.Error()
	// SQLite: "UNIQUE constraint failed: application_rate_limit_states.app_id"
	// MySQL:  "Duplicate entry '1' for key 'PRIMARY'"
	// Postgres: "duplicate key value violates unique constraint ..."
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "Duplicate entry") ||
		strings.Contains(msg, "duplicate key value violates")
}
