// Package registration implements the administrator-maintained allowlist of
// usernames that may use anonymous self-registration.
//
// The allowlist only constrains unauthenticated registration through
// POST /user. Authenticated administrator account creation, local login and
// OIDC registration are unaffected.
package registration

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var foldCaser = cases.Fold()

// Canonical returns the canonical form used for allowlist matching.
//
// Two names match when their canonical forms are equal, which makes matching
// exact after Unicode normalization (NFC, so composed and decomposed forms of
// the same character are equal) and Unicode full case folding (so ASCII case
// variants and Unicode case pairs such as "İ"/"i̇" compare equal). A final
// NFC pass composes combining sequences introduced by case folding.
func Canonical(name string) string {
	return norm.NFC.String(foldCaser.String(norm.NFC.String(name)))
}

var (
	// ErrNotApproved is returned by Acquire when the name does not match any
	// configured allowlist entry after canonicalization.
	ErrNotApproved = errors.New("username is not approved for registration")
	// ErrSlotUnavailable is returned by Acquire when the canonical slot of the
	// name is already claimed by an in-flight registration or has already been
	// consumed by a successfully created account.
	ErrSlotUnavailable = errors.New("registration slot for this username is unavailable")
)

type slotState uint8

const (
	slotAvailable slotState = iota
	slotClaimed
	slotConsumed
)

type slot struct {
	state slotState
}

// Allowlist is a concurrency-safe set of pre-approved canonical usernames.
//
// Every configured canonical name owns exactly one slot. A slot is claimed
// for the duration of one registration attempt and is consumed (marked used)
// only after the corresponding account was created successfully. Claiming
// serializes concurrent attempts for the same canonical name so that at most
// one registration can succeed.
type Allowlist struct {
	mu    sync.Mutex
	slots map[string]*slot
}

// New builds an Allowlist from the raw configured names.
//
// Entries are trimmed of surrounding whitespace and validated. It rejects
// entries that are empty, not valid UTF-8 or that normalize to the same
// canonical key as another entry (duplicate configuration after case/Unicode
// normalization).
func New(names []string) (*Allowlist, error) {
	a := &Allowlist{slots: make(map[string]*slot, len(names))}
	for i, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, fmt.Errorf("registration allowlist entry at position %d is empty", i+1)
		}
		if !utf8.ValidString(name) {
			return nil, fmt.Errorf("registration allowlist entry at position %d is not valid UTF-8", i+1)
		}
		key := Canonical(name)
		if _, exists := a.slots[key]; exists {
			return nil, fmt.Errorf("duplicate registration allowlist entry %q: it normalizes to the same name as another entry after case and Unicode normalization", name)
		}
		a.slots[key] = &slot{state: slotAvailable}
	}
	return a, nil
}

// Len returns the number of distinct approved canonical names.
func (a *Allowlist) Len() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.slots)
}

// Approved reports whether the canonical form of name is part of the list,
// regardless of whether its slot has been consumed.
func (a *Allowlist) Approved(name string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.slots[Canonical(name)]
	return ok
}

// Acquire claims the slot for name.
//
// It returns ErrNotApproved when no configured entry canonicalizes to name,
// and ErrSlotUnavailable when the slot is already claimed or consumed. On
// success the returned Lease must be finalized with Commit after the account
// was created or Release if the registration did not produce an account.
func (a *Allowlist) Acquire(name string) (*Lease, error) {
	if a == nil {
		return nil, ErrNotApproved
	}
	key := Canonical(name)

	a.mu.Lock()
	defer a.mu.Unlock()

	s, ok := a.slots[key]
	if !ok {
		return nil, ErrNotApproved
	}
	if s.state != slotAvailable {
		return nil, ErrSlotUnavailable
	}
	s.state = slotClaimed
	return &Lease{allowlist: a, key: key, held: true}, nil
}

// Lease is an exclusive claim on one allowlist slot.
type Lease struct {
	allowlist *Allowlist
	key       string
	held      bool
}

// Key returns the canonical key of the claimed name.
func (l *Lease) Key() string {
	return l.key
}

// Commit marks the slot as consumed because the account was created
// successfully. It is idempotent.
func (l *Lease) Commit() {
	if l == nil || !l.held {
		return
	}
	l.allowlist.mu.Lock()
	defer l.allowlist.mu.Unlock()
	l.held = false
	if s, ok := l.allowlist.slots[l.key]; ok {
		s.state = slotConsumed
	}
}

// Release returns the slot to the available state because the registration
// attempt did not create an account. It is idempotent and a no-op after
// Commit.
func (l *Lease) Release() {
	if l == nil || !l.held {
		return
	}
	l.allowlist.mu.Lock()
	defer l.allowlist.mu.Unlock()
	l.held = false
	if s, ok := l.allowlist.slots[l.key]; ok && s.state == slotClaimed {
		s.state = slotAvailable
	}
}
