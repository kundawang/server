package ratelimit

import (
	"sync"
	"time"

	"github.com/gotify/server/v3/model"
)

// Store is the persistent storage for bucket states. Implementations must
// make Acquire atomic under concurrent callers (transaction + row lock or
// equivalent serialization).
type Store interface {
	// Acquire refills the bucket of appID at now and atomically consumes one
	// token if available, returning the decision.
	Acquire(appID uint, cfg Config, now time.Time) (Decision, error)
	// Reset discards the persisted bucket state of an application. The next
	// Acquire starts from a fresh full bucket (used after a configuration
	// change).
	Reset(appID uint) error
	// Delete removes all persisted state of an application (used when the
	// application is deleted).
	Delete(appID uint) error
}

// Limiter enforces per-application rate limits using a Store for durable
// bucket state and a Clock for time. A per-application mutex serializes
// deductions within the process so concurrent publishers never observe a
// partially applied bucket; the store additionally serializes across
// connections/processes where the database supports row locking.
type Limiter struct {
	store Store
	clock Clock
	locks keyedLocks
}

// New creates a Limiter backed by store and clock. A nil clock uses the
// wall clock.
func New(store Store, clock Clock) *Limiter {
	if clock == nil {
		clock = ClockFunc(time.Now)
	}
	return &Limiter{store: store, clock: clock}
}

// Acquire deducts one message token for app. Applications without a configured
// limit are always allowed and never touch the store, preserving the legacy
// unlimited behavior.
func (l *Limiter) Acquire(app *model.Application) (*Decision, error) {
	cfg := ConfigFromApplication(app)
	if !cfg.Enabled() {
		return &Decision{Allowed: true, Remaining: float64(cfg.Burst)}, nil
	}

	unlock := l.locks.Lock(app.ID)
	defer unlock()

	decision, err := l.store.Acquire(app.ID, cfg, l.clock.Now())
	if err != nil {
		return nil, err
	}
	return &decision, nil
}

// Reset drops the persisted bucket state for appID.
func (l *Limiter) Reset(appID uint) error {
	return l.store.Reset(appID)
}

// Delete removes the persisted bucket state for appID.
func (l *Limiter) Delete(appID uint) error {
	return l.store.Delete(appID)
}

// keyedLocks lazily creates one mutex per key.
type keyedLocks struct {
	mu    sync.Mutex
	locks map[uint]*sync.Mutex
}

// Lock returns an unlock function for the mutex of key.
func (k *keyedLocks) Lock(key uint) func() {
	k.mu.Lock()
	mu, ok := k.locks[key]
	if !ok {
		mu = &sync.Mutex{}
		if k.locks == nil {
			k.locks = make(map[uint]*sync.Mutex)
		}
		k.locks[key] = mu
	}
	k.mu.Unlock()

	mu.Lock()
	return mu.Unlock
}
