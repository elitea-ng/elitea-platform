package auditexport

// The database sources of the identity sink (ADR-0058 E0.9a, issue 2336):
// the sink record's mode, and the surrogates of the users a batch names.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// DefaultModeCacheTTL is how long a sink's identity mode is cached: a
// change applies to a batch that starts after it.
const DefaultModeCacheTTL = 5 * time.Second

// sinkIdentitySQL reads an operator sink's identity mode ($1 name).
const sinkIdentitySQL = `
SELECT identity_mode, COALESCE(pseudonym_key_id, '')
  FROM elitea_runtime.audit_export_sinks
 WHERE origin = 'operator' AND name = $1`

// PostgresModeSource reads the identity mode from the sink record, cached
// per sink for TTL. Only a sink that truly has no record (a configuration
// sink before the relay seeded it) is identified: the column's default, and
// a record is the only place a pseudonymous mode can be set. A failed or
// timed-out read, and a mode value outside the closed set, are errors: the
// batch sends nothing (a transient failure), never identified. Such a
// refresh leaves the cache as it was: the last good mode is kept and read
// again on the next batch, and nothing is ever cached as identified for a
// failure.
type PostgresModeSource struct {
	DB  RowQuerier
	TTL time.Duration
	Now func() time.Time

	mu    sync.Mutex
	cache map[string]cachedIdentity
}

type cachedIdentity struct {
	identity SinkIdentity
	at       time.Time
}

// NewPostgresModeSource reads the sink records through db with the default
// cache.
func NewPostgresModeSource(db RowQuerier) *PostgresModeSource {
	return &PostgresModeSource{DB: db, TTL: DefaultModeCacheTTL}
}

// SinkIdentity implements ModeSource.
func (m *PostgresModeSource) SinkIdentity(ctx context.Context, sink string) (SinkIdentity, error) {
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	m.mu.Lock()
	if c, ok := m.cache[sink]; ok && m.TTL > 0 && now().Sub(c.at) < m.TTL {
		m.mu.Unlock()
		return c.identity, nil
	}
	m.mu.Unlock()
	var identity SinkIdentity
	err := m.DB.QueryRow(ctx, sinkIdentitySQL, sink).Scan(&identity.Mode, &identity.KeyID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		identity = SinkIdentity{Mode: IdentityIdentified}
	case err != nil:
		return SinkIdentity{}, fmt.Errorf("read the identity mode of sink %s: %w", sink, err)
	case identity.Mode != IdentityIdentified && identity.Mode != IdentityPseudonymous:
		return SinkIdentity{}, fmt.Errorf("sink %s: %w", sink, ErrUnreadableIdentityMode)
	}
	m.mu.Lock()
	if m.cache == nil {
		m.cache = map[string]cachedIdentity{}
	}
	m.cache[sink] = cachedIdentity{identity: identity, at: now()}
	m.mu.Unlock()
	return identity, nil
}

// ErrUnreadableIdentityMode: the sink record holds a mode this release does
// not know; the batch sends nothing.
var ErrUnreadableIdentityMode = errors.New("the sink record's identity mode is not readable")

// TxBeginner starts a transaction (a pool).
type TxBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

const (
	// defaultSurrogateCacheSize bounds the surrogate cache; it is emptied
	// when full.
	defaultSurrogateCacheSize = 1 << 16
	// surrogateCacheTTL bounds how long a surrogate is reused, so an
	// erasure (which deletes the mapping row) is seen within it.
	surrogateCacheTTL = 10 * time.Minute
)

// PostgresSubjects is the SubjectResolver of the export: an in-memory cache
// in front of the subject service, and one transaction per batch for the
// users the cache does not hold, so export throughput is not tied to one
// write per event. A mapping row is created only for an account that
// exists (securitysignal.SurrogateForExport). It logs nothing: a surrogate
// is never logged with a user id.
type PostgresSubjects struct {
	DB  TxBeginner
	Now func() time.Time

	mu    sync.Mutex
	cache map[int64]cachedSurrogate
}

type cachedSurrogate struct {
	surrogate string
	at        time.Time
}

// NewPostgresSubjects resolves through db.
func NewPostgresSubjects(db TxBeginner) *PostgresSubjects { return &PostgresSubjects{DB: db} }

// Surrogates implements SubjectResolver.
func (p *PostgresSubjects) Surrogates(ctx context.Context, userIDs []int64) (map[int64]string, error) {
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	out := make(map[int64]string, len(userIDs))
	var missing []int64
	p.mu.Lock()
	for _, id := range userIDs {
		if c, ok := p.cache[id]; ok && now().Sub(c.at) < surrogateCacheTTL {
			out[id] = c.surrogate
		} else {
			missing = append(missing, id)
		}
	}
	p.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	found := map[int64]string{}
	err := pgx.BeginFunc(ctx, p.DB, func(tx pgx.Tx) error {
		for _, id := range missing {
			surrogate, err := securitysignal.SurrogateForExport(ctx, tx, id)
			switch {
			case err == nil:
				found[id] = surrogate
			case errors.Is(err, securitysignal.ErrSubjectNotFound),
				errors.Is(err, securitysignal.ErrSubjectErasurePending),
				errors.Is(err, securitysignal.ErrInvalidUserID):
				// May not be named: "unknown".
			default:
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the surrogates: %w", err)
	}
	p.mu.Lock()
	if p.cache == nil || len(p.cache)+len(found) > defaultSurrogateCacheSize {
		p.cache = make(map[int64]cachedSurrogate, len(found))
	}
	at := now()
	for id, surrogate := range found {
		p.cache[id] = cachedSurrogate{surrogate: surrogate, at: at}
		out[id] = surrogate
	}
	p.mu.Unlock()
	return out, nil
}
