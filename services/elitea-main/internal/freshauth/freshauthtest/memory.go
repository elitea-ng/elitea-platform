// Package freshauthtest holds what the tests of the fresh sign-in primitive
// and of its sign-in routes share: a clock, an in-memory store that applies
// the rules of the PostgreSQL statements, and the suite that holds both
// stores to the same behaviour.
package freshauthtest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
)

// Clock is a clock a test moves.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock starts a clock at a fixed time.
func NewClock() *Clock {
	return &Clock{now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
}

// Now reads the clock.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Memory is a freshauth.Store in memory. Its methods apply the conditions of
// the statements of freshauth.PostgresStore.
type Memory struct {
	mu   sync.Mutex
	rows map[objectids.ObjectID]*freshauth.Row
}

// NewMemory builds an empty store.
func NewMemory() *Memory { return &Memory{rows: map[objectids.ObjectID]*freshauth.Row{}} }

// Insert writes a flow.
func (m *Memory) Insert(_ context.Context, row freshauth.Row, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	copied := row
	m.rows[row.ID] = &copied
	return nil
}

// Get reads a flow.
func (m *Memory) Get(_ context.Context, id objectids.ObjectID) (freshauth.Row, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[id]
	if !ok {
		return freshauth.Row{}, freshauth.ErrFlowUnknown
	}
	return *row, nil
}

// BindSAMLRequest sets the request of a pending SAML flow, once.
func (m *Memory) BindSAMLRequest(_ context.Context, id objectids.ObjectID, request string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[id]
	if !ok || row.Method != freshauth.MethodSAML || row.Status != freshauth.StatusPending ||
		row.SAMLRequestID != "" || !row.ExpiresAt.After(now) {
		return false, nil
	}
	for _, other := range m.rows {
		if other.SAMLRequestID == request {
			return false, nil
		}
	}
	row.SAMLRequestID = request
	return true, nil
}

// Complete records a sign-in under every condition of the statement.
func (m *Memory) Complete(_ context.Context, p freshauth.CompleteParams) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[p.ID]
	if !ok || p.At.IsZero() || row.Method != p.Method || row.UserID != p.UserID ||
		row.Status != freshauth.StatusPending || !row.ExpiresAt.After(p.Now) {
		return false, nil
	}
	if p.Method == freshauth.MethodSAML && (p.SAMLRequestID == "" || row.SAMLRequestID != p.SAMLRequestID) {
		return false, nil
	}
	if p.SAMLRequestID != "" && row.SAMLRequestID != p.SAMLRequestID {
		return false, nil
	}
	if p.At.Before(row.StartedAt.Add(-freshauth.RequestSkew)) || p.At.After(p.Now.Add(freshauth.RequestSkew)) {
		return false, nil
	}
	row.Status = freshauth.StatusAuthenticated
	row.AuthenticatedAt = p.At
	if p.Now.Before(p.At) {
		row.AuthenticatedAt = p.Now
	}
	row.CompletedAt = p.Now
	return true, nil
}

// Refuse closes a pending flow.
func (m *Memory) Refuse(_ context.Context, id objectids.ObjectID, reason freshauth.Refusal, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[id]
	if !ok || row.Status != freshauth.StatusPending {
		return false, nil
	}
	row.Status, row.Refusal, row.CompletedAt = freshauth.StatusRefused, reason, now
	return true, nil
}

// Consume reads the result once.
func (m *Memory) Consume(_ context.Context, p freshauth.ConsumeParams) (freshauth.Row, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[p.ID]
	if !ok || row.UserID != p.UserID || row.RequestID != p.RequestID || row.Status != freshauth.StatusAuthenticated ||
		!row.CompletedAt.Add(freshauth.ResultLifetime).After(p.Now) {
		return freshauth.Row{}, false, nil
	}
	row.Status = freshauth.StatusConsumed
	return *row, true, nil
}

// Prune removes the flows that ended before the time.
func (m *Memory) Prune(_ context.Context, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, row := range m.rows {
		if row.ExpiresAt.Before(before) {
			delete(m.rows, id)
		}
	}
	return nil
}

// Flow is a fixed flow id for a test.
func Flow(t *testing.T) objectids.ObjectID {
	t.Helper()
	return objectids.ObjectIDFromTestNumber(7)
}

// Person is a fixed person id for a test.
func Person(n uint64) objectids.UserID { return objectids.UserIDFromTestNumber(n) }
