package security

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Query is one list read. ProjectID is the partition filter the handler
// derives from the caller's grant: the path project on the project surface,
// the optional project_id filter on the central one (nil: every partition).
type Query struct {
	// NoMatch is set when a filter names an id that cannot be a GUID (a number,
	// say): it answers like an unknown GUID, an empty list, and the store is
	// not asked.
	NoMatch   bool
	ProjectID *objectids.ProjectID
	// IncludePlatform adds the platform partition (the nil GUID) to ProjectID;
	// with no ProjectID it narrows the read to the platform partition alone.
	IncludePlatform bool
	Since, Until    *time.Time
	Category        string
	Type            string
	Severities      []string
	MinConfidence   *int
	AgentID         *objectids.ApplicationID
	ActorRole       string
	// TriageState is open (new or acknowledged), new, acknowledged,
	// resolved or false_positive; empty for every state.
	TriageState string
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
	ProjectID  objectids.ProjectID
	OccurredAt time.Time
	RecordedAt time.Time
	// Canonical is the chained form (securitysignal.Canonical) as stored.
	Canonical []byte
	// TriageState is the signal's current triage state (its newest review
	// row, shared 0361), or new; empty when the read did not ask.
	TriageState string
}

// ErrNotFound reports a signal the caller's partition does not hold.
var ErrNotFound = errors.New("security signal not found")

// Store reads the ledger.
type Store interface {
	List(ctx context.Context, q Query) ([]Record, error)
	// Get returns one signal by its event id; projectID, when set, is the
	// only partition it may come from.
	Get(ctx context.Context, eventID string, projectID *objectids.ProjectID) (Record, error)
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

// triageStateSQL is the current triage state of the ledger row s: the
// state of its newest review row (shared 0361), or new with none.
const triageStateSQL = `coalesce((SELECT r.state FROM elitea_runtime.security_signal_reviews AS r
                  WHERE r.signal_id = s.id ORDER BY r.seq DESC LIMIT 1), 'new')`

// rowProjectSQL is the project GUID a stored row belongs to: its own column
// after the switch, the project the switch closed its old partition to before.
var rowProjectSQL = securitysignal.RowProjectSQL("s")

// oldAgentSQL is the agent GUID of a row of the old form: the number it names, read
// through the table that the switch wrote.
const oldAgentSQL = `(SELECT a.agent_guid FROM elitea_runtime.security_signal_agent_guids a
   WHERE a.agent_id = coalesce(s.agent_id, s.actor_agent_id) AND a.project_guid = %s)`

// oldAgent is the agent GUID of the old row s.
var oldAgent = strings.Replace(oldAgentSQL, "%s", securitysignal.RowProjectSQL("s"), 1)

// oldAgentIs is true when the old row names the agent $8.
var oldAgentIs = strings.Replace(oldAgentSQL, "%s", securitysignal.RowProjectSQL("s"), 1) + ` = $8`

var listSQL = `
SELECT s.id, s.event_id::text, ` + rowProjectSQL + `, s.occurred_at, s.recorded_at, s.canonical, t.state
  FROM elitea_runtime.security_signals AS s
 CROSS JOIN LATERAL (SELECT convert_from(s.canonical, 'UTF8')::jsonb AS d) AS c
 CROSS JOIN LATERAL (SELECT ` + triageStateSQL + ` AS state) AS t
 WHERE s.signal_type <> 'chain.epoch_link'
   AND (cardinality($1::text[]) = 0 OR ` + rowProjectSQL + `::text = ANY($1::text[]))
   AND ($2::timestamptz IS NULL OR s.occurred_at >= $2)
   AND ($3::timestamptz IS NULL OR s.occurred_at < $3)
   AND ($4::text = '' OR s.category = $4)
   AND ($5::text = '' OR s.signal_type = $5)
   AND (cardinality($6::text[]) = 0 OR s.severity = ANY($6::text[]))
   AND ($7::int IS NULL OR ` + confidenceRankSQL + ` >= $7)
   AND ($8::uuid IS NULL OR s.agent_guid = $8 OR s.actor_agent_guid = $8 OR ` + oldAgentIs + `)
   AND ($9::text = '' OR coalesce(nullif(c.d #>> '{actor,role}', ''), 'subject') = $9)
   AND ($10::timestamptz IS NULL OR (s.occurred_at, s.id) < ($10, $11::bigint))
   AND ($13::text = '' OR t.state = $13
        OR ($13 = 'open' AND t.state IN ('new', 'acknowledged')))
 ORDER BY s.occurred_at DESC, s.id DESC
 LIMIT $12`

var getSQL = `
SELECT s.id, s.event_id::text, ` + rowProjectSQL + `, s.occurred_at, s.recorded_at, s.canonical, ` + triageStateSQL + `
  FROM elitea_runtime.security_signals AS s
 WHERE s.event_id = $1::uuid
   AND s.signal_type <> 'chain.epoch_link'
   AND ($2::uuid IS NULL OR ` + rowProjectSQL + ` = $2)`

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
	rows, err := s.pool.Query(ctx, listSQL, partitionTexts(q.ProjectID, q.IncludePlatform), q.Since, q.Until, q.Category, q.Type,
		severities, q.MinConfidence, q.AgentID, q.ActorRole, afterTime, afterID, q.Limit, q.TriageState)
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
func (s *PostgresStore) Get(ctx context.Context, eventID string, projectID *objectids.ProjectID) (Record, error) {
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
	err := row.Scan(&r.ID, &r.EventID, &r.ProjectID, &r.OccurredAt, &r.RecordedAt, &r.Canonical, &r.TriageState)
	return r, err
}

// resolveReferenceSQL is the one lookup of a notice reference (E5.2b): the
// reference row, its window, and the ledger row it resolves to (its own
// signal, or the window's summary), filtered by the caller's partition in
// SQL. An unknown reference, an expired one and one of another partition
// all return no row from this one statement. A window with no summary yet has
// no ledger row: its own project decides (RowProjectSQL answers the nil GUID
// for an absent row, which is not a project).
var resolveReferenceSQL = `
SELECT t.id, t.event_id::text, ` + securitysignal.RowProjectSQL("t") + `, t.occurred_at, t.recorded_at, t.canonical,
       w.id, w.project_id, w.signal_type, w.window_start, w.window_end, w.first_seen,
       w.last_seen, w.count, w.closed_at
  FROM elitea_runtime.security_signal_references AS r
  LEFT JOIN elitea_runtime.security_signal_windows AS w ON w.id = r.window_id
  LEFT JOIN elitea_runtime.security_signals AS t
         ON t.id = coalesce(r.signal_id, w.summary_signal_id)
        AND t.signal_type <> 'chain.epoch_link'
 WHERE r.reference = $1::uuid
   AND ($2::uuid IS NULL OR CASE WHEN t.id IS NULL THEN w.project_id ELSE ` + securitysignal.RowProjectSQL("t") + ` END = $2)`

// ResolveReference looks a notice reference up in the caller's partition.
func (s *PostgresStore) ResolveReference(ctx context.Context, reference string, projectID *objectids.ProjectID) (ResolvedReference, error) {
	var (
		sigID                         *int64
		sigProject, winProject        *objectids.ProjectID
		sigEvent                      *string
		sigOccurred, sigRecorded      *time.Time
		canonical                     []byte
		winCount                      *int64
		winID                         *objectids.ObjectID
		winType                       *string
		winStart, winEnd, first, last *time.Time
		closedAt                      *time.Time
	)
	err := s.pool.QueryRow(ctx, resolveReferenceSQL, reference, projectID).Scan(
		&sigID, &sigEvent, &sigProject, &sigOccurred, &sigRecorded, &canonical,
		&winID, &winProject, &winType, &winStart, &winEnd, &first, &last, &winCount, &closedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ResolvedReference{}, ErrNotFound
	}
	if err != nil {
		return ResolvedReference{}, fmt.Errorf("resolve security signal reference: %w", err)
	}
	var out ResolvedReference
	if sigID != nil {
		out.Signal = &Record{ID: *sigID, EventID: deref(sigEvent), ProjectID: deref(sigProject),
			OccurredAt: deref(sigOccurred), RecordedAt: deref(sigRecorded), Canonical: canonical}
	}
	if winID != nil {
		w := WindowSummary{ProjectID: deref(winProject), Type: deref(winType), WindowStart: deref(winStart).UTC(),
			WindowEnd: deref(winEnd).UTC(), FirstSeen: deref(first).UTC(), LastSeen: deref(last).UTC(), Count: deref(winCount)}
		if closedAt != nil {
			at := closedAt.UTC()
			w.ClosedAt = &at
		}
		out.Window = &w
		// A closed window with no summary (closed with none, or its summary
		// pruned): nothing is left to show, the same as an expired
		// reference.
		if out.Signal == nil && w.ClosedAt != nil {
			return ResolvedReference{}, ErrNotFound
		}
	}
	if out.Signal == nil && out.Window == nil {
		return ResolvedReference{}, ErrNotFound
	}
	return out, nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

var reviewedSignalSQL = `
SELECT s.id, s.event_id::text, ` + rowProjectSQL + `, coalesce(s.agent_guid, s.actor_agent_guid, ` + oldAgent + `, ` + securitysignal.NilGUIDSQL + `),
       (s.actor_surrogate IS NOT NULL OR s.target_surrogate IS NOT NULL)
  FROM elitea_runtime.security_signals AS s
 WHERE s.event_id = $1::uuid
   AND s.signal_type <> 'chain.epoch_link'`

// ReviewedSignal reads one signal for a review.
func (s *PostgresStore) ReviewedSignal(ctx context.Context, eventID string) (ReviewedSignal, error) {
	var out ReviewedSignal
	err := s.pool.QueryRow(ctx, reviewedSignalSQL, eventID).
		Scan(&out.ID, &out.EventID, &out.ProjectID, &out.AgentID, &out.NamesPerson)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReviewedSignal{}, ErrNotFound
	}
	if err != nil {
		return ReviewedSignal{}, fmt.Errorf("read security signal for review: %w", err)
	}
	return out, nil
}

// appendReviewSQL appends one review row (shared 0361). An action that is
// not a state change ($3 empty) keeps the newest row's state, or
// acknowledged for a new signal; the row lock on the signal's newest row
// is not needed: two reviews at once are two rows, and the newer wins.
const appendReviewSQL = `
INSERT INTO elitea_runtime.security_signal_reviews
    (signal_id, project_id, state, reason_code, note, action, suspension_id, reviewer_user_id, response_id)
VALUES ($1, $2,
        coalesce(nullif($3::text, ''),
                 (SELECT r.state FROM elitea_runtime.security_signal_reviews AS r
                   WHERE r.signal_id = $1 ORDER BY r.seq DESC LIMIT 1),
                 'acknowledged'),
        nullif($4::text, ''), nullif($5::text, ''), nullif($6::text, ''), $7, $8, $9)
RETURNING state, reason_code, note, action, suspension_id, response_id, created_at`

// AppendReview appends one review row.
func (s *PostgresStore) AppendReview(ctx context.Context, review NewReview) (Review, error) {
	var suspension, responseID *objectids.ObjectID
	var project *objectids.ProjectID
	if review.Signal.ProjectID.Valid() {
		p := review.Signal.ProjectID
		project = &p
	}
	if review.SuspensionID.Valid() {
		suspension = &review.SuspensionID
	}
	if review.ResponseID.Valid() {
		responseID = &review.ResponseID
	}
	out := Review{SignalID: review.Signal.EventID}
	var created time.Time
	err := s.pool.QueryRow(ctx, appendReviewSQL, review.Signal.ID, project, review.State, review.ReasonCode,
		review.Note, review.Action, suspension, review.ReviewerID, responseID).
		Scan(&out.State, &out.ReasonCode, &out.Note, &out.Action, &out.SuspensionID, &out.ResponseID, &created)
	if err != nil {
		return Review{}, fmt.Errorf("append security signal review: %w", err)
	}
	out.CreatedAt = created.UTC().Format(time.RFC3339Nano)
	return out, nil
}

// partitionTexts is the partitions a central read covers, as GUID text (the
// nil GUID is the platform). Empty means every partition: no project and no
// include_platform. A project reads alone; with include_platform it reads
// together with the platform; include_platform alone reads the platform only.
func partitionTexts(project *objectids.ProjectID, includePlatform bool) []string {
	out := []string{}
	if project != nil {
		out = append(out, project.String())
	}
	if includePlatform && (project == nil || project.Valid()) {
		out = append(out, objectids.ProjectID{}.String())
	}
	return out
}
