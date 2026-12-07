package security

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Query is one list read. ProjectID is the partition filter the handler
// derives from the caller's grant: the path project on the project surface,
// the optional project_id filter on the central one (nil: every partition).
type Query struct {
	ProjectID     *int64
	Since, Until  *time.Time
	Category      string
	Type          string
	Severities    []string
	MinConfidence *int
	AgentID       *int64
	ActorRole     string
	// After is the cursor: the (occurred_at, id) of the last row of the
	// previous page.
	After *Cursor
	// Limit is the page size plus one, so the handler knows whether a next
	// page exists.
	Limit int
}

// Cursor is a position in the newest-first order.
type Cursor struct {
	Time time.Time
	ID   int64
}

// Record is one stored ledger row as the read API needs it.
type Record struct {
	ID         int64
	EventID    string
	ProjectID  int64
	OccurredAt time.Time
	RecordedAt time.Time
	// Canonical is the chained form (securitysignal.Canonical) as stored.
	Canonical []byte
}

// ErrNotFound reports a signal the caller's partition does not hold.
var ErrNotFound = errors.New("security signal not found")

// Store reads the ledger.
type Store interface {
	List(ctx context.Context, q Query) ([]Record, error)
	// Get returns one signal by its event id; projectID, when set, is the
	// only partition it may come from.
	Get(ctx context.Context, eventID string, projectID *int64) (Record, error)
}

// PostgresStore reads elitea_runtime.security_signals (shared 0294). Epoch
// link rows (chain.epoch_link) are chain records, never signals: every read
// leaves them out.
type PostgresStore struct{ pool *pgxpool.Pool }

// NewPostgresStore builds the store; a nil pool gives a nil store.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	if pool == nil {
		return nil
	}
	return &PostgresStore{pool: pool}
}

// confidenceRankSQL orders the stored confidence as notify.ConfidenceRank
// does: low 0, medium 1, high 2; a signal with no detector is high when its
// origin is server (or absent), and -1 otherwise.
const confidenceRankSQL = `CASE c.d #>> '{signal,confidence}'
     WHEN 'low' THEN 0 WHEN 'medium' THEN 1 WHEN 'high' THEN 2
     ELSE CASE WHEN coalesce(c.d #>> '{signal,confidence}', '') = ''
                AND coalesce(c.d #>> '{signal,origin}', 'server') = 'server' THEN 2 ELSE -1 END
   END`

const listSQL = `
SELECT s.id, s.event_id::text, s.project_id, s.occurred_at, s.recorded_at, s.canonical
  FROM elitea_runtime.security_signals AS s
 CROSS JOIN LATERAL (SELECT convert_from(s.canonical, 'UTF8')::jsonb AS d) AS c
 WHERE s.signal_type <> 'chain.epoch_link'
   AND ($1::bigint IS NULL OR s.project_id = $1)
   AND ($2::timestamptz IS NULL OR s.occurred_at >= $2)
   AND ($3::timestamptz IS NULL OR s.occurred_at < $3)
   AND ($4::text = '' OR s.category = $4)
   AND ($5::text = '' OR s.signal_type = $5)
   AND (cardinality($6::text[]) = 0 OR s.severity = ANY($6::text[]))
   AND ($7::int IS NULL OR ` + confidenceRankSQL + ` >= $7)
   AND ($8::bigint IS NULL OR s.agent_id = $8 OR s.actor_agent_id = $8)
   AND ($9::text = '' OR coalesce(nullif(c.d #>> '{actor,role}', ''), 'subject') = $9)
   AND ($10::timestamptz IS NULL OR (s.occurred_at, s.id) < ($10, $11::bigint))
 ORDER BY s.occurred_at DESC, s.id DESC
 LIMIT $12`

const getSQL = `
SELECT s.id, s.event_id::text, s.project_id, s.occurred_at, s.recorded_at, s.canonical
  FROM elitea_runtime.security_signals AS s
 WHERE s.event_id = $1::uuid
   AND s.signal_type <> 'chain.epoch_link'
   AND ($2::bigint IS NULL OR s.project_id = $2)`

// List reads one page.
func (s *PostgresStore) List(ctx context.Context, q Query) ([]Record, error) {
	var afterTime *time.Time
	var afterID int64
	if q.After != nil {
		at := q.After.Time
		afterTime, afterID = &at, q.After.ID
	}
	severities := q.Severities
	if severities == nil {
		severities = []string{}
	}
	rows, err := s.pool.Query(ctx, listSQL, q.ProjectID, q.Since, q.Until, q.Category, q.Type,
		severities, q.MinConfidence, q.AgentID, q.ActorRole, afterTime, afterID, q.Limit)
	if err != nil {
		return nil, fmt.Errorf("list security signals: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanRecord)
	if err != nil {
		return nil, fmt.Errorf("list security signals: %w", err)
	}
	return out, nil
}

// Get reads one signal.
func (s *PostgresStore) Get(ctx context.Context, eventID string, projectID *int64) (Record, error) {
	rows, err := s.pool.Query(ctx, getSQL, eventID, projectID)
	if err != nil {
		return Record{}, fmt.Errorf("read security signal: %w", err)
	}
	record, err := pgx.CollectExactlyOneRow(rows, scanRecord)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("read security signal: %w", err)
	}
	return record, nil
}

func scanRecord(row pgx.CollectableRow) (Record, error) {
	var r Record
	err := row.Scan(&r.ID, &r.EventID, &r.ProjectID, &r.OccurredAt, &r.RecordedAt, &r.Canonical)
	return r, err
}
