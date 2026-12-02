// Package ratelimit implements per-application token-bucket rate limiting.
//
// Every configured application gets an independent bucket keyed by its
// application id. The bucket refills at the configured per-minute quota and
// holds at most the configured burst amount. Bucket state is persisted
// through the Store interface so that windows survive restarts and concurrent
// publishers are serialized atomically by the store implementation.
package ratelimit

import (
	"fmt"
	"math"
	"time"

	"github.com/gotify/server/v3/model"
)

// Window is the rate configuration window: quotas are expressed per minute.
const Window = time.Minute

// tokenEpsilon absorbs floating-point drift at refill boundaries so that a
// token which has effectively refilled is not rejected.
const tokenEpsilon = 1e-9

// Config is the rate limit configuration of a single application.
type Config struct {
	// RatePerMinute is the sustained refill rate in messages per minute.
	// Zero means rate limiting is disabled.
	RatePerMinute int
	// Burst is the maximum bucket capacity (the allowed instantaneous burst).
	Burst int
}

// Enabled reports whether the configuration enforces a limit.
func (c Config) Enabled() bool { return c.RatePerMinute > 0 }

// RefillPerSecond returns the token refill rate in tokens per second.
func (c Config) RefillPerSecond() float64 {
	return float64(c.RatePerMinute) / Window.Seconds()
}

// Normalize validates and defaults a (perMinute, burst) configuration pair.
// A non-positive per-minute quota disables limiting and clears the burst.
// A positive quota without an explicit burst defaults the burst to the
// per-minute quota (a full minute of quota as the initial bucket capacity).
func Normalize(perMinute, burst int) Config {
	if perMinute <= 0 {
		return Config{}
	}
	if burst <= 0 {
		burst = perMinute
	}
	return Config{RatePerMinute: perMinute, Burst: burst}
}

// ConfigFromApplication extracts the normalized rate limit config from an
// application model.
func ConfigFromApplication(app *model.Application) Config {
	return Normalize(app.RateLimitPerMinute, app.RateLimitBurst)
}

// Decision is the outcome of a single acquisition attempt.
type Decision struct {
	// Allowed is true when one token was deducted and the message may proceed.
	Allowed bool
	// RetryAfter is the time until the next token becomes available when
	// Allowed is false.
	RetryAfter time.Duration
	// Remaining is the token balance after the attempt (for observability).
	Remaining float64
}

// RateLimitedError is returned when an application has exhausted its bucket.
// The HTTP layer maps it to 429 Too Many Requests with a Retry-After header.
type RateLimitedError struct {
	// AppID is the application that exceeded its quota.
	AppID uint
	// RetryAfter is the recommended waiting time before retrying.
	RetryAfter time.Duration
}

// Error implements error.
func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("rate limit exceeded for application %d: retry after %d second(s)",
		e.AppID, RetryAfterSeconds(e.RetryAfter))
}

// RetryAfterSeconds converts a retry duration to the integer delta-seconds
// value used by the HTTP Retry-After header. Values below one second are
// advertised as one second.
func RetryAfterSeconds(d time.Duration) int {
	seconds := int(math.Ceil(d.Seconds()))
	if seconds < 1 {
		return 1
	}
	return seconds
}

// BucketState is the persistent token-bucket state of one application.
type BucketState struct {
	AppID         uint
	Tokens        float64
	LastRefill    time.Time
	RatePerMinute int
	Burst         int
}

// Matches reports whether the persisted bucket was created for cfg. A mismatch
// means the application configuration changed and the bucket must be reset.
func (s BucketState) Matches(cfg Config) bool {
	return s.RatePerMinute == cfg.RatePerMinute && s.Burst == cfg.Burst
}

// FreshBucket returns a full bucket for cfg at now (new configuration or new
// application).
func FreshBucket(appID uint, cfg Config, now time.Time) BucketState {
	return BucketState{
		AppID:         appID,
		Tokens:        float64(cfg.Burst),
		LastRefill:    now,
		RatePerMinute: cfg.RatePerMinute,
		Burst:         cfg.Burst,
	}
}

// Refill advances the bucket to now by adding tokens accrued since the last
// refill, capped at the burst capacity.
func (s BucketState) Refill(cfg Config, now time.Time) BucketState {
	if s.LastRefill.IsZero() {
		return FreshBucket(s.AppID, cfg, now)
	}
	elapsed := now.Sub(s.LastRefill).Seconds()
	if elapsed < 0 {
		// Clock moved backwards (or timestamps from different clocks); never
		// subtract tokens.
		elapsed = 0
	}
	tokens := s.Tokens + elapsed*cfg.RefillPerSecond()
	if capacity := float64(cfg.Burst); tokens > capacity {
		tokens = capacity
	}
	s.Tokens = tokens
	s.LastRefill = now
	return s
}

// Consume attempts to deduct one token. On success the returned state has one
// fewer token; on rejection the state is unchanged apart from the refilled
// balance computed by Refill.
func (s BucketState) Consume(cfg Config) (BucketState, Decision) {
	if s.Tokens+tokenEpsilon >= 1 {
		s.Tokens = math.Max(0, s.Tokens-1)
		return s, Decision{Allowed: true, Remaining: s.Tokens}
	}

	waitSeconds := (1 - s.Tokens) / cfg.RefillPerSecond()
	if waitSeconds < 0 || math.IsInf(waitSeconds, 0) || math.IsNaN(waitSeconds) {
		waitSeconds = 0
	}
	// Retry-After is expressed in whole delta-seconds. Subtract a tiny
	// epsilon so floating-point overshoot at an exact refill boundary (e.g.
	// 10 messages/minute refilling exactly one token every 6 seconds) does
	// not round the advertised wait up by one second.
	retrySeconds := math.Ceil(waitSeconds - 1e-9)
	if retrySeconds < 1 {
		retrySeconds = 1
	}
	return s, Decision{Allowed: false, RetryAfter: time.Duration(retrySeconds) * time.Second, Remaining: s.Tokens}
}
