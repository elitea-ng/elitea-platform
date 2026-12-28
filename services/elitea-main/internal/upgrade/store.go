package upgrade

import (
	"context"
	"time"
)

// Scope says how long a saved value lives.
type Scope int

const (
	// ScopeRun values belong to one run: replica counts, suspend values, the
	// ACL and settings of a database, the maintenance value.
	ScopeRun Scope = iota
	// ScopeStable values live across runs: the GUIDs of projects and teams, so
	// that objects copied by an earlier attempt keep their names.
	ScopeStable
)

// Ledger is the "record" of "record, then act". A part saves what it is about
// to change, and reads it back to put it back.
type Ledger interface {
	// SaveOnce stores value under (scope, kind, key) when nothing is stored
	// there, and returns what is stored: the old value when there was one, so a
	// live read after a crash cannot replace a saved value.
	SaveOnce(ctx context.Context, scope Scope, kind, key string, value []byte) (stored []byte, err error)
	// Saved returns every value of the kind, by key.
	Saved(ctx context.Context, scope Scope, kind string) (map[string][]byte, error)
}

// StateStore is the state database (elitea_upgrade). It is neither the original
// nor the copy: CREATE DATABASE ... TEMPLATE and a rename need no other session
// on the source, and a state table in the original would be copied stale.
type StateStore interface {
	// Peek reads the latest run with no lock and creates nothing. It returns nil
	// when there is no run, or no state database, or no admin DSN.
	Peek(ctx context.Context) (*Run, error)
	// Acquire takes the run lock and waits up to wait for it (0 tries once). The
	// lock is held on one long-lived session; when it ends the lock is free,
	// which is how the next instance and the watchdog know nobody is at work.
	// A held lock after wait is ErrBusy. Acquire creates the state database when
	// it is missing; without an admin DSN it is a refusal.
	Acquire(ctx context.Context, wait time.Duration) (Session, error)
	Close() error
}

// Session is the holder of the run lock.
type Session interface {
	Ledger
	// Latest is the latest run, whatever its state, with its epoch raised by one
	// when it is resumable. It is nil when no run exists.
	Latest() *Run
	// Begin starts a new run with epoch 1.
	Begin(ctx context.Context, id string, databases []Database, now time.Time) (*Run, error)
	// Update changes the run record. It fails with ErrStaleEpoch when a newer
	// instance took over, and with ErrLockLost when the lock is gone. mutate
	// runs on a copy; the stored record is the copy after it.
	Update(ctx context.Context, mutate func(*Run)) error
	// Heartbeat touches the record. The same conditions as Update.
	Heartbeat(ctx context.Context, now time.Time) error
	// Guard checks that this instance is still the one that may act: the epoch
	// is still its own and the lock session is alive. Every destructive step
	// asks it first.
	Guard(ctx context.Context) error
	// Run is a snapshot of the record this session works on.
	Run() Run
	// Release ends the session and frees the lock.
	Release(ctx context.Context) error
}
