// Package upgradetest holds fakes of every interface of package upgrade: an
// in-memory state store and a small world that the fakes change, so the
// orchestrator, and each part that is written beside it, can be tested alone.
package upgradetest

import (
	"context"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// MemStore is a StateStore in memory. Instances that share one MemStore see one
// state database: that is how a test starts a second instance after a kill.
type MemStore struct {
	mu     sync.Mutex
	runs   []*upgrade.Run
	saved  map[[3]string][]byte
	holder *memSession
	// Created says that the state database exists.
	Created bool
	// NoAdmin makes Acquire refuse and Peek answer "no run", like an empty DSN.
	NoAdmin bool
}

// NewMemStore is an empty state database.
func NewMemStore() *MemStore { return &MemStore{saved: map[[3]string][]byte{}} }

func (m *MemStore) latest() *upgrade.Run {
	if len(m.runs) == 0 {
		return nil
	}
	c := m.runs[len(m.runs)-1].Clone()
	return &c
}

// Peek reads the latest run.
func (m *MemStore) Peek(context.Context) (*upgrade.Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.NoAdmin || !m.Created {
		return nil, nil
	}
	return m.latest(), nil
}

// Runs is every run, oldest first.
func (m *MemStore) Runs() []upgrade.Run {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]upgrade.Run, len(m.runs))
	for i, r := range m.runs {
		out[i] = r.Clone()
	}
	return out
}

// Latest is the latest run.
func (m *MemStore) Latest() *upgrade.Run {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.latest()
}

// Mutate changes the stored latest run without a session, as an operator or a
// clock would: tests use it to age a heartbeat.
func (m *MemStore) Mutate(fn func(*upgrade.Run)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(m.runs[len(m.runs)-1])
}

// Held says that a session holds the lock.
func (m *MemStore) Held() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.holder != nil
}

// SavedValue reads one saved value.
func (m *MemStore) SavedValue(scope upgrade.Scope, runID, kind, key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.saved[[3]string{scopeName(scope, runID), kind, key}]
	return v, ok
}

func scopeName(sc upgrade.Scope, runID string) string {
	if sc == upgrade.ScopeStable {
		return ""
	}
	return runID
}

// Acquire takes the lock, waiting up to wait.
func (m *MemStore) Acquire(ctx context.Context, wait time.Duration) (upgrade.Session, error) {
	deadline := time.Now().Add(wait)
	for {
		m.mu.Lock()
		if m.NoAdmin {
			m.mu.Unlock()
			return nil, upgrade.Refusef("no admin DSN")
		}
		if m.holder == nil {
			m.Created = true
			s := &memSession{m: m}
			m.holder = s
			if r := m.latest(); r != nil && r.State.Resumable() {
				m.runs[len(m.runs)-1].Epoch++
				r.Epoch++
			}
			s.run = m.latest()
			m.mu.Unlock()
			return s, nil
		}
		m.mu.Unlock()
		if !time.Now().Before(deadline) {
			return nil, upgrade.ErrBusy
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
}

// Close does nothing.
func (m *MemStore) Close() error { return nil }

type memSession struct {
	m        *MemStore
	run      *upgrade.Run
	released bool
	// breakLock simulates a lost lock session.
	broken bool
}

// BreakLock makes every later call of the session fail with ErrLockLost, as a
// dead connection would. A test calls it on the session of a running instance.
func (m *MemStore) BreakLock() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.holder != nil {
		m.holder.broken = true
	}
}

func (s *memSession) check() error {
	if s.released || s.broken {
		return upgrade.ErrLockLost
	}
	return nil
}

func (s *memSession) Latest() *upgrade.Run {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if s.run == nil {
		return nil
	}
	c := s.run.Clone()
	return &c
}

func (s *memSession) Run() upgrade.Run {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if s.run == nil {
		return upgrade.Run{}
	}
	return s.run.Clone()
}

func (s *memSession) Begin(_ context.Context, id string, dbs []upgrade.Database, now time.Time) (*upgrade.Run, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if err := s.check(); err != nil {
		return nil, err
	}
	r := &upgrade.Run{ID: id, Epoch: 1, State: upgrade.StateActive, Phase: upgrade.PhaseProbe, Databases: dbs, Started: now, Heartbeat: now}
	s.m.runs = append(s.m.runs, r)
	c := r.Clone()
	s.run = &c
	d := r.Clone()
	return &d, nil
}

// stored is the record in the store, which a newer instance may have moved on.
func (s *memSession) stored() *upgrade.Run {
	for _, r := range s.m.runs {
		if s.run != nil && r.ID == s.run.ID {
			return r
		}
	}
	return nil
}

func (s *memSession) Update(_ context.Context, mutate func(*upgrade.Run)) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if err := s.check(); err != nil {
		return err
	}
	st := s.stored()
	if st == nil || st.Epoch != s.run.Epoch {
		return upgrade.ErrStaleEpoch
	}
	next := s.run.Clone()
	mutate(&next)
	next.ID, next.Epoch, next.Started = s.run.ID, s.run.Epoch, s.run.Started
	*st = next
	c := next.Clone()
	s.run = &c
	return nil
}

func (s *memSession) Heartbeat(ctx context.Context, now time.Time) error {
	return s.Update(ctx, func(r *upgrade.Run) { r.Heartbeat = now })
}

func (s *memSession) Guard(context.Context) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if err := s.check(); err != nil {
		return err
	}
	if st := s.stored(); st != nil && st.Epoch != s.run.Epoch {
		return upgrade.ErrStaleEpoch
	}
	return nil
}

func (s *memSession) SaveOnce(_ context.Context, sc upgrade.Scope, kind, key string, value []byte) ([]byte, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if err := s.check(); err != nil {
		return nil, err
	}
	id := ""
	if s.run != nil {
		id = s.run.ID
	}
	k := [3]string{scopeName(sc, id), kind, key}
	if old, ok := s.m.saved[k]; ok {
		return old, nil
	}
	s.m.saved[k] = append([]byte(nil), value...)
	return value, nil
}

func (s *memSession) Saved(_ context.Context, sc upgrade.Scope, kind string) (map[string][]byte, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if err := s.check(); err != nil {
		return nil, err
	}
	id := ""
	if s.run != nil {
		id = s.run.ID
	}
	out := map[string][]byte{}
	for k, v := range s.m.saved {
		if k[0] == scopeName(sc, id) && k[1] == kind {
			out[k[2]] = v
		}
	}
	return out, nil
}

func (s *memSession) Release(context.Context) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if s.released {
		return nil
	}
	s.released = true
	if s.m.holder == s {
		s.m.holder = nil
	}
	return nil
}

// Forget deletes every saved value of the scope: the clean-up calls it when it
// is done.
func (s *memSession) Forget(_ context.Context, sc upgrade.Scope) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if err := s.check(); err != nil {
		return err
	}
	id := ""
	if s.run != nil {
		id = s.run.ID
	}
	if sc == upgrade.ScopeRun && s.run == nil {
		return nil
	}
	name := scopeName(sc, id)
	for k := range s.m.saved {
		if k[0] == name {
			delete(s.m.saved, k)
		}
	}
	return nil
}

var _ upgrade.Forgetter = (*memSession)(nil)
