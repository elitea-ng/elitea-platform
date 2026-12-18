package spi

import (
	"context"
	"sync"
)

// KeyLocker serialises work on one key across the whole fleet: a store that
// can (PostgresStore, a session advisory lock on a pooled connection) holds
// the key until the returned unlock is called. Used where the host
// read-modify-writes one shared object, such as one wiki's manifest when a
// page of it is regenerated (#3994 L7): the artifact store has no
// conditional write, so two writers are serialised instead.
type KeyLocker interface {
	LockKey(ctx context.Context, key string) (unlock func(), err error)
}

// localLocks serialises a key within this process: the fallback of a store
// that cannot lock for the fleet (a single replica's memory store).
type localLocks struct {
	mu    sync.Mutex
	locks map[string]*keyLock
}

type keyLock struct {
	held  chan struct{}
	users int
}

func (l *localLocks) lock(ctx context.Context, key string) (func(), error) {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*keyLock{}
	}
	entry := l.locks[key]
	if entry == nil {
		entry = &keyLock{held: make(chan struct{}, 1)}
		l.locks[key] = entry
	}
	entry.users++
	l.mu.Unlock()
	release := func() {
		l.mu.Lock()
		entry.users--
		if entry.users == 0 {
			delete(l.locks, key)
		}
		l.mu.Unlock()
	}
	select {
	case entry.held <- struct{}{}:
		return func() {
			<-entry.held
			release()
		}, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

// LockKey holds key for the fleet when the store can, else for this
// process, until unlock is called. A store whose lock fails (the database is
// unreachable) is reported, never silently replaced by a local lock: a local
// lock would let another replica's writer interleave.
func (m *Manager) LockKey(ctx context.Context, key string) (func(), error) {
	if locker, ok := m.store.(KeyLocker); ok {
		return locker.LockKey(ctx, key)
	}
	return m.local.lock(ctx, key)
}

// LocalLocker serialises keys within this process (KeyLocker).
type LocalLocker struct{ locks localLocks }

// NewLocalLocker is a KeyLocker for one process.
func NewLocalLocker() *LocalLocker { return &LocalLocker{} }

// LockKey holds key until unlock is called.
func (l *LocalLocker) LockKey(ctx context.Context, key string) (func(), error) {
	return l.locks.lock(ctx, key)
}
