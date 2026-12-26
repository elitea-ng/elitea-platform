package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// MonitoringRunStore is the store the monitoring Runner works against (ADR-0040
// Amendment 1, issue 4131): the run rows and the masked results of
// MonitoringRuns, the daily count the cap reads, a reader bound to the project's
// tenant schema, and the reason an agent was not evaluated.
type MonitoringRunStore struct {
	pool  *pgxpool.Pool
	runs  *MonitoringRuns
	watch *MonitoringWatch
}

// NewMonitoringRunStore returns the store.
func NewMonitoringRunStore(pool *pgxpool.Pool, watch *MonitoringWatch) (*MonitoringRunStore, error) {
	if pool == nil || watch == nil {
		return nil, errors.New("monitoring run store: a pool and a watch store are required")
	}
	return &MonitoringRunStore{pool: pool, runs: NewMonitoringRuns(pool), watch: watch}, nil
}

var _ agentmonitoring.RunStore = (*MonitoringRunStore)(nil)

type readerSession struct {
	*agentmonitoring.Reader
	tx pgx.Tx
}

func (s readerSession) Close(ctx context.Context) error { return s.tx.Rollback(ctx) }

// OpenReader begins a read-only transaction whose search path is the project's
// tenant schema and returns the turn reader over it.
func (m *MonitoringRunStore) OpenReader(ctx context.Context, projectID objectids.ProjectID) (agentmonitoring.ReaderSession, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return nil, err
	}
	tx, err := m.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL search_path TO %s, public`, schema)); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return readerSession{Reader: agentmonitoring.NewReader(tx, nil), tx: tx}, nil
}

// JudgedSince counts the turns the project's runs judged since the time. A
// project without the run tables has judged none.
func (m *MonitoringRunStore) JudgedSince(ctx context.Context, projectID objectids.ProjectID, since time.Time) (int, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return 0, err
	}
	var n int
	err = m.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT `+usedSQL+` FROM %s.monitoring_runs WHERE created_at >= $1`, schema), since).Scan(&n)
	if undefinedTable(err) {
		return 0, nil
	}
	return n, err
}

// PreviousHeadline is the headline of the newest finished run of the agent in
// the mode.
func (m *MonitoringRunStore) PreviousHeadline(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, mode string) (*float64, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return nil, err
	}
	var score *float64
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`SELECT headline_score FROM %s.monitoring_runs
WHERE application_id = $1 AND mode = $2 AND status = 'finished' AND headline_score IS NOT NULL
ORDER BY seq DESC LIMIT 1`, schema), applicationID, mode).Scan(&score)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return nil, nil
	}
	return score, err
}

// LastRun is the newest monitoring run of the agent in the mode, of any end
// (a run that found the history too thin counts: the agent was looked at), or
// nil. A project without the table has none.
func (m *MonitoringRunStore) LastRun(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, mode string) (*agentmonitoring.LastRun, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return nil, err
	}
	var last agentmonitoring.LastRun
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`SELECT id, COALESCE(application_version_id, '00000000-0000-0000-0000-000000000000'::uuid), started_at FROM %s.monitoring_runs
WHERE application_id = $1 AND mode = $2 ORDER BY seq DESC LIMIT 1`, schema), applicationID, mode).Scan(&last.ID, &last.VersionID, &last.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &last, nil
}

// usedSQL is what the project's runs of one UTC day took from its cap: a running
// run holds its reservation, a settled run what it judged.
const usedSQL = `COALESCE(sum(CASE WHEN status = 'running' THEN reserved_count ELSE judged_count END), 0)::int`

// StartRun records a running run and reserves its turns from the day's cap in
// one transaction under the project lock. Two starts at the same time (one
// server or two) take the lock one after the other: the second sees the first's
// reservation. The unique index of tenant 0271 is the backstop for one running
// run per agent.
func (m *MonitoringRunStore) StartRun(ctx context.Context, run agentmonitoring.NewRun) (agentmonitoring.StartedRun, error) {
	schema, err := tenantschema.Quote(run.ProjectID.String())
	if err != nil {
		return agentmonitoring.StartedRun{}, err
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return agentmonitoring.StartedRun{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := projectLock(ctx, tx, "monitoring_runs", run.ProjectID); err != nil {
		return agentmonitoring.StartedRun{}, err
	}
	if run.AfterRunID != nil {
		var newer bool
		if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %[1]s.monitoring_runs
WHERE application_id = $1 AND mode = $2
  AND seq > COALESCE((SELECT seen.seq FROM %[1]s.monitoring_runs AS seen WHERE seen.id = $3), 0))`, schema), run.ApplicationID, run.Mode, *run.AfterRunID).Scan(&newer); err != nil {
			return agentmonitoring.StartedRun{}, err
		}
		if newer {
			return agentmonitoring.StartedRun{}, agentmonitoring.ErrRunInProgress
		}
	}
	if run.Trigger == agentmonitoring.TriggerOnDemand {
		if err := runNowGuard(ctx, tx, schema, run.ApplicationID); err != nil {
			return agentmonitoring.StartedRun{}, err
		}
	}
	var used int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM %s.monitoring_runs WHERE created_at >= $1`, usedSQL, schema), run.Day).Scan(&used); err != nil {
		return agentmonitoring.StartedRun{}, err
	}
	room := run.DailyCap - used
	if room <= 0 || room < run.Min {
		return agentmonitoring.StartedRun{}, agentmonitoring.ErrDailyCap
	}
	reserved := min(run.Want, room)
	var consent *objectids.ObjectID
	var actor *objectids.UserID
	if run.ConsentID.Valid() {
		consent = &run.ConsentID
	}
	if run.Actor.Valid() {
		actor = &run.Actor
	}
	var id objectids.ObjectID
	err = tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.monitoring_runs (application_id, application_version_id, mode, trigger, status, consent_id,
                                created_by, started_at, reserved_count, instructions_digest)
-- The digest of the instructions the run is about to judge: Analyze with AI
-- reads a run only while the version still has them.
VALUES ($1::uuid, $2::uuid, $3, $4, 'running', $5, $6, now(), $7,
        (SELECT encode(sha256(convert_to(COALESCE(v.instructions, ''), 'UTF8')), 'hex')
           FROM %[1]s.application_versions AS v WHERE v.id = $2::uuid))
RETURNING id`, schema), run.ApplicationID, run.VersionID, run.Mode, run.Trigger, consent, actor, reserved).Scan(&id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return agentmonitoring.StartedRun{}, agentmonitoring.ErrRunInProgress
	}
	if err != nil {
		return agentmonitoring.StartedRun{}, fmt.Errorf("monitoring runs: start the run: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return agentmonitoring.StartedRun{}, err
	}
	return agentmonitoring.StartedRun{ID: id, Reserved: reserved}, nil
}

// runNowGuard is the refusal of a Run now: a run still running is
// ErrRunInProgress, a run of the agent in any mode that began less than
// MinRunNowInterval ago is ErrRunTooSoon. It reads the database's clock, under
// the caller's project lock when there is one, so two servers agree.
func runNowGuard(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, schema string, applicationID objectids.ApplicationID) error {
	var running, soon bool
	if err := q.QueryRow(ctx, fmt.Sprintf(`SELECT
  EXISTS (SELECT 1 FROM %[1]s.monitoring_runs WHERE application_id = $1 AND status = 'running'),
  EXISTS (SELECT 1 FROM %[1]s.monitoring_runs WHERE application_id = $1 AND created_at > clock_timestamp() - make_interval(secs => $2))`, schema),
		applicationID, agentmonitoring.MinRunNowInterval.Seconds()).Scan(&running, &soon); err != nil {
		return err
	}
	switch {
	case running:
		return agentmonitoring.ErrRunInProgress
	case soon:
		return agentmonitoring.ErrRunTooSoon
	}
	return nil
}

// AddResults records the masked results of a batch.
func (m *MonitoringRunStore) AddResults(ctx context.Context, projectID objectids.ProjectID, runID objectids.ObjectID, results []agentmonitoring.TurnResult) error {
	if len(results) == 0 {
		return nil
	}
	return m.runs.RecordResults(ctx, projectID.String(), runID, results)
}

// FinishRun records the end of a run.
func (m *MonitoringRunStore) FinishRun(ctx context.Context, projectID objectids.ProjectID, runID objectids.ObjectID, end agentmonitoring.RunEnd) error {
	return m.runs.FinishRun(ctx, projectID.String(), runID, MonitoringRunEnd{
		Status: end.Status, Counts: end.Counts, Judged: end.Judged, GuardrailHeld: end.Guardrail,
		Headline: end.Headline, Outcome: end.Outcome, ErrorCode: end.ErrorCode, Reason: end.Reason,
	})
}

// SetReason records why an agent was not evaluated, or clears it.
func (m *MonitoringRunStore) SetReason(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, reason string) error {
	return m.watch.SetNotEvaluatedReason(ctx, projectID, applicationID, reason)
}

// SettleAbandoned ends the History runs of the project that started before the
// time and are still running. The turns they judged stay counted: their judged
// count is the results they stored. A Live run (or a Hybrid run that fell back
// to Live) is settled by its evaluation run instead.
func (m *MonitoringRunStore) SettleAbandoned(ctx context.Context, projectID objectids.ProjectID, startedBefore time.Time) (int, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return 0, err
	}
	tag, err := m.pool.Exec(ctx, fmt.Sprintf(`
UPDATE %[1]s.monitoring_runs AS r
SET status = 'errored', error_code = $2, finished_at = now(),
    judged_count = (SELECT count(*) FROM %[1]s.monitoring_turn_results AS t WHERE t.run_id = r.id AND t.status IN ('ok', 'error'))
WHERE r.status = 'running' AND r.mode IN ('history', 'hybrid') AND r.fallback IS NULL
  AND COALESCE(r.started_at, r.created_at) < $1`, schema), startedBefore, agentmonitoring.ErrorRunAbandoned)
	if err != nil {
		if undefinedTable(err) {
			return 0, nil
		}
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

var _ agentmonitoring.LiveStore = (*MonitoringRunStore)(nil)

// StartLive records the running monitoring run of a Live agent (or of a Hybrid
// agent that fell back to Live), one per agent at a time and not after a newer
// run than the decision saw (the guard of StartRun). It takes nothing from the
// day's cap: a Live run reads no chat and the judge's calls are the evaluation
// run's.
func (m *MonitoringRunStore) StartLive(ctx context.Context, run agentmonitoring.NewLiveRun) (objectids.ObjectID, error) {
	schema, err := tenantschema.Quote(run.ProjectID.String())
	if err != nil {
		return objectids.ObjectID{}, err
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return objectids.ObjectID{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := projectLock(ctx, tx, "monitoring_runs", run.ProjectID); err != nil {
		return objectids.ObjectID{}, err
	}
	if run.AfterRunID != nil {
		var newer bool
		if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %[1]s.monitoring_runs
WHERE application_id = $1 AND mode = $2
  AND seq > COALESCE((SELECT seen.seq FROM %[1]s.monitoring_runs AS seen WHERE seen.id = $3), 0))`, schema), run.ApplicationID, run.Mode, *run.AfterRunID).Scan(&newer); err != nil {
			return objectids.ObjectID{}, err
		}
		if newer {
			return objectids.ObjectID{}, agentmonitoring.ErrRunInProgress
		}
	}
	if run.Trigger == agentmonitoring.TriggerOnDemand {
		if err := runNowGuard(ctx, tx, schema, run.ApplicationID); err != nil {
			return objectids.ObjectID{}, err
		}
	}
	var actor *objectids.UserID
	if run.Actor.Valid() {
		actor = &run.Actor
	}
	var id objectids.ObjectID
	err = tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.monitoring_runs (application_id, application_version_id, mode, trigger, status, fallback, reason, created_by, started_at)
VALUES ($1::uuid, $2::uuid, $3, $4, 'running', NULLIF($5, ''), NULLIF($6, ''), $7, now())
RETURNING id`, schema), run.ApplicationID, run.VersionID, run.Mode, run.Trigger, run.Fallback, run.Reason, actor).Scan(&id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return objectids.ObjectID{}, agentmonitoring.ErrRunInProgress
	}
	if err != nil {
		return objectids.ObjectID{}, fmt.Errorf("monitoring runs: start the live run: %w", err)
	}
	return id, tx.Commit(ctx)
}

// Link records the evaluation run a Live run started.
func (m *MonitoringRunStore) Link(ctx context.Context, projectID objectids.ProjectID, runID objectids.ObjectID, evalRunID string) error {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return err
	}
	id, err := objectids.ParseObjectID(evalRunID)
	if err != nil || id.IsZero() {
		return fmt.Errorf("monitoring runs: %q is not an evaluation run id", evalRunID)
	}
	_, err = m.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s.monitoring_runs SET live_eval_run_id = $2 WHERE id = $1 AND status = 'running'`, schema), runID, id)
	return err
}

// Pending lists the running Live and Hybrid runs of a project that have started
// an evaluation run, or have none and are old enough to be timed out. A project
// without the table has none.
func (m *MonitoringRunStore) Pending(ctx context.Context, projectID objectids.ProjectID) ([]agentmonitoring.PendingLive, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return nil, err
	}
	rows, err := m.pool.Query(ctx, fmt.Sprintf(`SELECT id, application_id, application_version_id, mode,
       COALESCE(live_eval_run_id::text, ''), COALESCE(started_at, created_at)
FROM %s.monitoring_runs
WHERE status = 'running' AND (mode = 'live' OR (mode = 'hybrid' AND fallback = 'live'))
ORDER BY seq`, schema))
	if err != nil {
		if undefinedTable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []agentmonitoring.PendingLive
	for rows.Next() {
		var p agentmonitoring.PendingLive
		if err := rows.Scan(&p.ID, &p.ApplicationID, &p.VersionID, &p.Mode, &p.EvalRunID, &p.StartedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ConversationStarters reads the conversation starters of an application
// version: the texts the author offers a user to begin with. Anything that is
// not a list of texts gives none.
func (m *MonitoringRunStore) ConversationStarters(ctx context.Context, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID) ([]string, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return nil, err
	}
	var raw *string
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`SELECT conversation_starters::text FROM %s.application_versions WHERE id = $1`, schema), versionID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || undefinedColumnOrTable(err) || raw == nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var decoded []any
	if json.Unmarshal([]byte(*raw), &decoded) != nil {
		return nil, nil
	}
	var out []string
	for _, item := range decoded {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out, nil
}
