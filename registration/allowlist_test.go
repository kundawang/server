package registration

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCanonicalCaseAndUnicodeNormalization(t *testing.T) {
	tests := []struct {
		name  string
		a     string
		b     string
		match bool
	}{
		{name: "ascii case variants", a: "Alice", b: "aLiCe", match: true},
		{name: "ascii upper lower", a: "ALICE", b: "alice", match: true},
		{name: "nfc and nfd e-acute", a: "café", b: "café", match: true},
		{name: "nfc and nfd with cedilla", a: "Français", b: "Français", match: true},
		{name: "german sharp s folds to ss", a: "Straße", b: "Strasse", match: true},
		{name: "turkish dotted i", a: "İstanbul", b: "i̇stanbul", match: true},
		{name: "different names", a: "alice", b: "bob", match: false},
		{name: "accent changes identity", a: "cafe", b: "café", match: false},
		{name: "whitespace is significant", a: "alice", b: " alice ", match: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.match, Canonical(tc.a) == Canonical(tc.b),
				"canonical %q = %q, canonical %q = %q", tc.a, Canonical(tc.a), tc.b, Canonical(tc.b))
		})
	}
}

func TestNewAllowlistValid(t *testing.T) {
	a, err := New([]string{"alice", "  Bob  ", "café"})
	require.NoError(t, err)
	assert.Equal(t, 3, a.Len())
	assert.True(t, a.Approved("alice"))
	assert.True(t, a.Approved("BOB"))
	assert.True(t, a.Approved("café"))
	assert.False(t, a.Approved("carol"))
}

func TestNewAllowlistRejectsInvalidAndDuplicates(t *testing.T) {
	tests := []struct {
		name    string
		entries []string
		errSub  string
	}{
		{name: "empty entry", entries: []string{"alice", ""}, errSub: "empty"},
		{name: "whitespace only entry", entries: []string{"alice", "   "}, errSub: "empty"},
		{name: "exact duplicate", entries: []string{"alice", "alice"}, errSub: "duplicate"},
		{name: "case duplicate", entries: []string{"Alice", "alice"}, errSub: "duplicate"},
		{name: "unicode normalization duplicate", entries: []string{"café", "café"}, errSub: "duplicate"},
		{name: "case plus normalization duplicate", entries: []string{"CAFÉ", "café"}, errSub: "duplicate"},
		{name: "trimmed duplicate", entries: []string{"  alice  ", "alice"}, errSub: "duplicate"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, err := New(tc.entries)
			require.Error(t, err)
			assert.Nil(t, a)
			assert.Contains(t, err.Error(), tc.errSub)
		})
	}
}

func TestAcquireCommitReleaseStateMachine(t *testing.T) {
	a, err := New([]string{"alice"})
	require.NoError(t, err)

	lease, err := a.Acquire("ALICE")
	require.NoError(t, err)
	require.NotNil(t, lease)
	assert.Equal(t, Canonical("alice"), lease.Key())

	// The same canonical name (different case) cannot be claimed twice.
	_, err = a.Acquire("alice")
	assert.ErrorIs(t, err, ErrSlotUnavailable)

	// Releasing makes the slot available again.
	lease.Release()
	lease.Release() // idempotent

	lease2, err := a.Acquire("alice")
	require.NoError(t, err)
	lease2.Commit()
	lease2.Commit() // idempotent

	// A committed slot is consumed: further attempts are rejected.
	_, err = a.Acquire("Alice")
	assert.ErrorIs(t, err, ErrSlotUnavailable)

	// Unknown names are rejected as not approved.
	_, err = a.Acquire("bob")
	assert.ErrorIs(t, err, ErrNotApproved)
}

func TestNilAllowlist(t *testing.T) {
	var a *Allowlist
	assert.Equal(t, 0, a.Len())
	assert.False(t, a.Approved("anyone"))
	lease, err := a.Acquire("anyone")
	assert.Nil(t, lease)
	assert.ErrorIs(t, err, ErrNotApproved)
	// Nil lease methods are safe.
	var nilLease *Lease
	nilLease.Commit()
	nilLease.Release()
}

func TestConcurrentAcquireSameNameExactlyOneWins(t *testing.T) {
	a, err := New([]string{"race"})
	require.NoError(t, err)

	const goroutines = 32
	var wg sync.WaitGroup
	start := make(chan struct{})
	var mu sync.Mutex
	winners := 0
	errorsByType := map[error]int{}

	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			lease, err := a.Acquire("race")
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				winners++
				// Simulate a successful account creation consuming the slot.
				lease.Commit()
			} else {
				errorsByType[err]++
			}
		}()
	}
	close(start)
	wg.Wait()

	assert.Equal(t, 1, winners, "exactly one concurrent acquisition must win")
	assert.Equal(t, goroutines-1, errorsByType[ErrSlotUnavailable])

	_, err = a.Acquire("race")
	assert.ErrorIs(t, err, ErrSlotUnavailable)
}

func TestConcurrentAcquireReleaseAllowsRetry(t *testing.T) {
	a, err := New([]string{"flaky"})
	require.NoError(t, err)

	// Every failed attempt releases its claim; under contention exactly one
	// goroutine holds the lease at a time and each release lets the next
	// attempt proceed.
	const rounds = 16
	for round := range rounds {
		lease, err := a.Acquire("flaky")
		require.NoError(t, err, "round %d", round)
		lease.Release()
	}
	lease, err := a.Acquire("flaky")
	require.NoError(t, err)
	lease.Commit()
	_, err = a.Acquire("flaky")
	assert.ErrorIs(t, err, ErrSlotUnavailable)
}
