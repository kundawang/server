package model

import "time"

// RateLimitState persists the token-bucket state of a single application.
//
// The state is stored in the database so that an unfinished rate-limit
// window (the bucket balance and its last refill time) survives a server
// restart instead of being reset. Rows are keyed by ApplicationID and are
// removed when the application is deleted.
//
// swagger:ignore
type RateLimitState struct {
	// ApplicationID is the application the bucket belongs to.
	AppID uint `gorm:"primaryKey;column:app_id" json:"-"`
	// Tokens is the current fractional token balance (one token per message).
	Tokens float64 `gorm:"not null;default:0" json:"-"`
	// LastRefill is the time at which Tokens was last advanced/refilled.
	LastRefill time.Time `gorm:"not null" json:"-"`
	// RatePerMinute is the configured quota the bucket was created with.
	// A mismatch with the application configuration resets the bucket so a
	// configuration change can never reuse stale state.
	RatePerMinute int `gorm:"not null;default:0" json:"-"`
	// Burst is the configured burst capacity the bucket was created with.
	Burst int `gorm:"not null;default:0" json:"-"`
	// UpdatedAt is managed by GORM.
	UpdatedAt time.Time `json:"-"`
}

// TableName returns the table name for the rate limit state.
func (RateLimitState) TableName() string {
	return "application_rate_limit_states"
}
