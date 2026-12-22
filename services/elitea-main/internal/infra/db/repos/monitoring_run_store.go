package repos

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
func (m *MonitoringRunStore) OpenReader(ctx context.Context, projectID int64) (agentmonitoring.ReaderSession, error) {
	schema, err := tenantschema.QuoteInt(projectID)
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
func (m *MonitoringRunStore) JudgedSince(ctx context.Context, projectID int64, since time.Time) (int, error) {
	schema, err := tenantschema.QuoteInt(projectID)
	if err != nil {
		return 0, err
	}
	var n int
	err = m.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(sum(judged_count), 0)::int FROM %s.monitoring_runs WHERE created_at >= $1`, schema), since).Scan(&n)
	if undefinedTable(err) {
		return 0, nil
	}
	return n, err
}

// PreviousHeadline is the headline of the newest finished run of the agent in
// the mode.
func (m *MonitoringRunStore) PreviousHeadline(ctx context.Context, projectID, applicationID int64, mode string) (*float64, error) {
	schema, err := tenantschema.QuoteInt(projectID)
	if err != nil {
		return nil, err
	}
	var score *float64
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`SELECT headline_score FROM %s.monitoring_runs
WHERE application_id = $1 AND mode = $2 AND status = 'finished' AND headline_score IS NOT NULL
ORDER BY id DESC LIMIT 1`, schema), applicationID, mode).Scan(&score)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return nil, nil
	}
	return score, err
}

// StartRun records a running run.
func (m *MonitoringRunStore) StartRun(ctx context.Context, run agentmonitoring.NewRun) (int64, error) {
	return m.runs.CreateRun(ctx, strconv.FormatInt(run.ProjectID, 10), MonitoringRunStart{
		ApplicationID: run.ApplicationID, ApplicationVersionID: run.VersionID, Mode: run.Mode,
		Trigger: run.Trigger, ConsentID: run.ConsentID, CreatedBy: run.Actor,
	})
}

// AddResults records the masked results of a batch.
func (m *MonitoringRunStore) AddResults(ctx context.Context, projectID, runID int64, results []agentmonitoring.TurnResult) error {
	if len(results) == 0 {
		return nil
	}
	return m.runs.RecordResults(ctx, strconv.FormatInt(projectID, 10), runID, results)
}

// FinishRun records the end of a run.
func (m *MonitoringRunStore) FinishRun(ctx context.Context, projectID, runID int64, end agentmonitoring.RunEnd) error {
	return m.runs.FinishRun(ctx, strconv.FormatInt(projectID, 10), runID, MonitoringRunEnd{
		Status: end.Status, Counts: end.Counts, Judged: end.Judged, GuardrailHeld: end.Guardrail,
		Headline: end.Headline, Outcome: end.Outcome, ErrorCode: end.ErrorCode,
	})
}

// SetReason records why an agent was not evaluated, or clears it.
func (m *MonitoringRunStore) SetReason(ctx context.Context, projectID, applicationID int64, reason string) error {
	return m.watch.SetNotEvaluatedReason(ctx, projectID, applicationID, reason)
}
