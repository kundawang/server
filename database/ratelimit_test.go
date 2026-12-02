package database

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/ratelimit"
	"github.com/gotify/server/v3/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newRateLimitTestDB(t *testing.T) (*GormDatabase, string) {
	t.Helper()
	tmpDir := test.NewTmpDir("gotify_ratelimit")
	t.Cleanup(func() { _ = tmpDir.Clean() })
	dbPath := tmpDir.Path("ratelimit.db")
	db, err := New("sqlite3", dbPath, "admin", "pw", 5, false, func() time.Time {
		return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	})
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	return db, dbPath
}

func rateStateCount(t *testing.T, db *GormDatabase, appID uint) int64 {
	t.Helper()
	var count int64
	require.NoError(t, db.DB.Model(&model.RateLimitState{}).Where("app_id = ?", appID).Count(&count).Error)
	return count
}

func TestRateLimitStore_PersistsStateAcrossRestart(t *testing.T) {
	db, dbPath := newRateLimitTestDB(t)
	clock := ratelimit.NewFakeClock(time.Date(2026, 2, 3, 4, 5, 0, 0, time.UTC))
	cfg := ratelimit.Config{RatePerMinute: 60, Burst: 3}
	appID := uint(11)

	store := NewRateLimitStore(db)
	for i := 0; i < 3; i++ {
		dec, err := store.Acquire(appID, cfg, clock.Now())
		require.NoError(t, err)
		assert.True(t, dec.Allowed, "burst message %d allowed", i+1)
	}
	dec, err := store.Acquire(appID, cfg, clock.Now())
	require.NoError(t, err)
	assert.False(t, dec.Allowed)
	assert.Equal(t, time.Second, dec.RetryAfter)
	require.Equal(t, int64(1), rateStateCount(t, db, appID))

	// Simulate a server restart: close the database and reopen the same file.
	db.Close()
	reopened, err := New("sqlite3", dbPath, "admin", "pw", 5, false, clock.Now)
	require.NoError(t, err)
	defer reopened.Close()

	restartedStore := NewRateLimitStore(reopened)
	// The unfinished window must not be cleared: at the same fake time the
	// bucket is still exhausted.
	dec, err = restartedStore.Acquire(appID, cfg, clock.Now())
	require.NoError(t, err)
	assert.False(t, dec.Allowed, "restart must not reset an unfinished quota window")

	// Advancing the fake clock refills the persisted bucket.
	clock.Advance(2 * time.Second)
	dec, err = restartedStore.Acquire(appID, cfg, clock.Now())
	require.NoError(t, err)
	assert.True(t, dec.Allowed, "refilled token after clock advance is usable")
}

func TestRateLimitStore_ConfigChangeResetsBucket(t *testing.T) {
	db, _ := newRateLimitTestDB(t)
	clock := ratelimit.NewFakeClock(time.Unix(0, 0))
	store := NewRateLimitStore(db)
	appID := uint(12)

	oldCfg := ratelimit.Config{RatePerMinute: 60, Burst: 2}
	for i := 0; i < 2; i++ {
		dec, err := store.Acquire(appID, oldCfg, clock.Now())
		require.NoError(t, err)
		assert.True(t, dec.Allowed)
	}
	dec, err := store.Acquire(appID, oldCfg, clock.Now())
	require.NoError(t, err)
	assert.False(t, dec.Allowed)

	// The owner raises the burst to 10 (and keeps the per-minute quota).
	newCfg := ratelimit.Config{RatePerMinute: 60, Burst: 10}
	allowed := 0
	for i := 0; i < 10; i++ {
		dec, err := store.Acquire(appID, newCfg, clock.Now())
		require.NoError(t, err)
		if dec.Allowed {
			allowed++
		}
	}
	assert.Equal(t, 10, allowed, "new configuration starts with a fresh full bucket")

	dec, err = store.Acquire(appID, newCfg, clock.Now())
	require.NoError(t, err)
	assert.False(t, dec.Allowed, "bucket exhausted after the new burst")
}

func TestRateLimitStore_DeleteAndAppDeletionRemoveState(t *testing.T) {
	db, _ := newRateLimitTestDB(t)
	clock := ratelimit.NewFakeClock(time.Unix(0, 0))
	store := NewRateLimitStore(db)
	appID := uint(13)

	_, err := store.Acquire(appID, ratelimit.Config{RatePerMinute: 10, Burst: 1}, clock.Now())
	require.NoError(t, err)
	require.Equal(t, int64(1), rateStateCount(t, db, appID))

	require.NoError(t, store.Delete(appID))
	assert.Equal(t, int64(0), rateStateCount(t, db, appID))

	// Deleting the application through the database layer cascades the state.
	app := &model.Application{ID: appID, UserID: 1, Token: "app-token-13", Name: "to-delete"}
	require.NoError(t, db.CreateApplication(app))
	_, err = store.Acquire(appID, ratelimit.Config{RatePerMinute: 10, Burst: 1}, clock.Now())
	require.NoError(t, err)
	require.Equal(t, int64(1), rateStateCount(t, db, appID))

	require.NoError(t, db.DeleteApplicationByID(appID))
	assert.Equal(t, int64(0), rateStateCount(t, db, appID))
	got, err := db.GetApplicationByID(appID)
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestRateLimitStore_ConcurrentDeductionNeverOverspends(t *testing.T) {
	db, _ := newRateLimitTestDB(t)
	clock := ratelimit.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	limiter := ratelimit.New(NewRateLimitStore(db), clock)
	app := &model.Application{ID: 21, UserID: 1, RateLimitPerMinute: 60, RateLimitBurst: 10}

	const goroutines = 200
	var allowed, denied, errors int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			dec, err := limiter.Acquire(app)
			if err != nil {
				atomic.AddInt64(&errors, 1)
				return
			}
			if dec.Allowed {
				atomic.AddInt64(&allowed, 1)
			} else {
				atomic.AddInt64(&denied, 1)
			}
		}()
	}
	close(start)
	wg.Wait()

	assert.Equal(t, int64(0), errors)
	assert.Equal(t, int64(10), allowed, "exactly the burst size is admitted under concurrency")
	assert.Equal(t, int64(goroutines-10), denied)

	var state model.RateLimitState
	require.NoError(t, db.DB.Where("app_id = ?", app.ID).First(&state).Error)
	assert.Equal(t, 0.0, state.Tokens)
}
