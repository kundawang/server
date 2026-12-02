package ratelimit

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalize(t *testing.T) {
	assert.Equal(t, Config{}, Normalize(0, 10))
	assert.Equal(t, Config{}, Normalize(-5, 10))
	// Missing burst defaults to the per-minute quota.
	assert.Equal(t, Config{RatePerMinute: 60, Burst: 60}, Normalize(60, 0))
	assert.Equal(t, Config{RatePerMinute: 60, Burst: 10}, Normalize(60, 10))
	assert.True(t, Normalize(1, 1).Enabled())
	assert.False(t, Normalize(0, 0).Enabled())
}

func TestRetryAfterSeconds(t *testing.T) {
	assert.Equal(t, 1, RetryAfterSeconds(0))
	assert.Equal(t, 1, RetryAfterSeconds(500*time.Millisecond))
	assert.Equal(t, 1, RetryAfterSeconds(1*time.Second))
	assert.Equal(t, 2, RetryAfterSeconds(1500*time.Millisecond))
	assert.Equal(t, 6, RetryAfterSeconds(6*time.Second))
}

func TestBucket_BurstThenRefill(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cfg := Config{RatePerMinute: 60, Burst: 3}

	b := FreshBucket(1, cfg, now)
	assert.Equal(t, 3.0, b.Tokens)

	// Three immediate messages consume the full burst.
	for i := 0; i < 3; i++ {
		var dec Decision
		b, dec = b.Consume(cfg)
		assert.True(t, dec.Allowed, "burst message %d must be allowed", i+1)
	}
	assert.Equal(t, 0.0, b.Tokens)

	// The fourth is rejected and advertises one second (refill is 1 token/s).
	_, dec := b.Consume(cfg)
	assert.False(t, dec.Allowed)
	assert.Equal(t, time.Second, dec.RetryAfter)

	// After one second a token refills and the request is allowed.
	b = b.Refill(cfg, now.Add(time.Second))
	b, dec = b.Consume(cfg)
	assert.True(t, dec.Allowed)
	assert.Equal(t, 0.0, b.Tokens)

	// Refill is capped at burst capacity: advancing a minute yields at most 3.
	b = b.Refill(cfg, now.Add(time.Minute+time.Second))
	assert.Equal(t, 3.0, b.Tokens)
	b, dec = b.Consume(cfg)
	assert.True(t, dec.Allowed)
}

func TestBucket_FractionalRateRetry(t *testing.T) {
	now := time.Unix(0, 0).UTC()
	cfg := Config{RatePerMinute: 10, Burst: 2} // 1/6 token per second

	b := FreshBucket(7, cfg, now)
	b, d1 := b.Consume(cfg)
	assert.True(t, d1.Allowed)
	b, d2 := b.Consume(cfg)
	assert.True(t, d2.Allowed)
	_, d3 := b.Consume(cfg)
	assert.False(t, d3.Allowed)
	// One token accrues every 6 seconds.
	assert.Equal(t, 6*time.Second, d3.RetryAfter)

	// Exactly at the refill boundary the floating-point epsilon admits it.
	b = b.Refill(cfg, now.Add(6*time.Second))
	_, d4 := b.Consume(cfg)
	assert.True(t, d4.Allowed)
}

func TestBucket_ConfigMismatchResets(t *testing.T) {
	now := time.Unix(0, 0).UTC()
	old := Config{RatePerMinute: 60, Burst: 2}
	newCfg := Config{RatePerMinute: 60, Burst: 10}

	b := FreshBucket(1, old, now)
	b, _ = b.Consume(old)
	b, _ = b.Consume(old)
	assert.False(t, b.Matches(newCfg))

	fresh := FreshBucket(b.AppID, newCfg, now)
	assert.Equal(t, 10.0, fresh.Tokens)
	assert.True(t, fresh.Matches(newCfg))
}

// fakeStore is an in-memory Store for Limiter unit tests.
type fakeStore struct {
	mu       sync.Mutex
	states   map[uint]BucketState
	acquires int
	failErr  error
}

func newFakeStore() *fakeStore {
	return &fakeStore{states: make(map[uint]BucketState)}
}

func (s *fakeStore) Acquire(appID uint, cfg Config, now time.Time) (Decision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acquires++
	if s.failErr != nil {
		return Decision{}, s.failErr
	}
	b, ok := s.states[appID]
	if !ok || !b.Matches(cfg) {
		b = FreshBucket(appID, cfg, now)
	} else {
		b = b.Refill(cfg, now)
	}
	next, dec := b.Consume(cfg)
	s.states[appID] = next
	return dec, nil
}

func (s *fakeStore) Reset(appID uint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.states, appID)
	return nil
}

func (s *fakeStore) Delete(appID uint) error { return s.Reset(appID) }

func TestLimiter_DisabledAppBypassesStore(t *testing.T) {
	store := newFakeStore()
	clock := NewFakeClock(time.Unix(0, 0))
	l := New(store, clock)

	app := &model.Application{ID: 1, RateLimitPerMinute: 0, RateLimitBurst: 0}
	for i := 0; i < 100; i++ {
		d, err := l.Acquire(app)
		require.NoError(t, err)
		assert.True(t, d.Allowed)
	}
	assert.Equal(t, 0, store.acquires, "unconfigured app must not touch the store")
}

func TestLimiter_PerAppIsolation(t *testing.T) {
	store := newFakeStore()
	clock := NewFakeClock(time.Unix(0, 0))
	l := New(store, clock)

	appA := &model.Application{ID: 1, RateLimitPerMinute: 60, RateLimitBurst: 2}
	appB := &model.Application{ID: 2, RateLimitPerMinute: 60, RateLimitBurst: 2}

	for i := 0; i < 2; i++ {
		d, err := l.Acquire(appA)
		require.NoError(t, err)
		assert.True(t, d.Allowed)
	}
	d, err := l.Acquire(appA)
	require.NoError(t, err)
	assert.False(t, d.Allowed, "app A exhausted")

	// App B has its own full bucket.
	for i := 0; i < 2; i++ {
		d, err := l.Acquire(appB)
		require.NoError(t, err)
		assert.True(t, d.Allowed, "app B must be isolated from app A state")
	}
	d, err = l.Acquire(appB)
	require.NoError(t, err)
	assert.False(t, d.Allowed)
}

func TestLimiter_ClockAdvanceRefills(t *testing.T) {
	store := newFakeStore()
	clock := NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	l := New(store, clock)
	app := &model.Application{ID: 5, RateLimitPerMinute: 60, RateLimitBurst: 1}

	d, err := l.Acquire(app)
	require.NoError(t, err)
	assert.True(t, d.Allowed)
	d, err = l.Acquire(app)
	require.NoError(t, err)
	assert.False(t, d.Allowed)

	clock.Advance(30 * time.Second) // half a minute -> 30 tokens, capped at 1
	d, err = l.Acquire(app)
	require.NoError(t, err)
	assert.True(t, d.Allowed)
}

func TestLimiter_StoreErrorPropagates(t *testing.T) {
	store := newFakeStore()
	store.failErr = errors.New("boom")
	l := New(store, NewFakeClock(time.Unix(0, 0)))
	_, err := l.Acquire(&model.Application{ID: 1, RateLimitPerMinute: 10, RateLimitBurst: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
}

func TestLimiter_ResetAndDelete(t *testing.T) {
	store := newFakeStore()
	l := New(store, NewFakeClock(time.Unix(0, 0)))
	app := &model.Application{ID: 9, RateLimitPerMinute: 60, RateLimitBurst: 1}

	d, err := l.Acquire(app)
	require.NoError(t, err)
	assert.True(t, d.Allowed)
	d, err = l.Acquire(app)
	require.NoError(t, err)
	assert.False(t, d.Allowed)

	require.NoError(t, l.Reset(9))
	d, err = l.Acquire(app)
	require.NoError(t, err)
	assert.True(t, d.Allowed, "reset starts a fresh full bucket")

	require.NoError(t, l.Delete(9))
	assert.Empty(t, store.states)
}

func TestFakeClock_Advance(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	c := NewFakeClock(base)
	assert.Equal(t, base, c.Now())
	assert.Equal(t, base.Add(90*time.Second), c.Advance(90*time.Second))
	c.Set(base)
	assert.Equal(t, base, c.Now())
}
