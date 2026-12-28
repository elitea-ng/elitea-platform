package repos

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// MonitoringAnalyses is the store of "Analyze with AI" on real traffic
// (ADR-0040 Amendment 1, A1.10). It reads the figures and the masked readings
// that a History run stored, and counts the analyses against the day's cap. It
// reads no chat table and stores no text.
type MonitoringAnalyses struct {
	pool *pgxpool.Pool
}

// NewMonitoringAnalyses returns the store.
func NewMonitoringAnalyses(pool *pgxpool.Pool) (*MonitoringAnalyses, error) {
	if pool == nil {
		return nil, errors.New("monitoring analyses: a pool is required")
	}
	return &MonitoringAnalyses{pool: pool}, nil
}

var _ agentmonitoring.AnalysisStore = (*MonitoringAnalyses)(nil)

// AnalysisInput reads run runID of the agent, with the lowest-scoring judged
// turns that still hold their masked reading. The run must belong to the agent,
// be finished on chat history (History, or Hybrid that did not fall back to
// Live), be made under consent consentID and have finished after `since`, else
// ErrNoAnalysisRun. It must be the agent's NEWEST run of that kind, else
// ErrAnalysisRunNotLatest: the analysis reads the latest run and no other (A1.10).
// A turn whose reading was erased (its chat was deleted, or the consent was
// withdrawn) is not read: there is nothing left to cite.
func (m *MonitoringAnalyses) AnalysisInput(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, runID, consentID objectids.ObjectID, since time.Time, limit int) (agentmonitoring.AnalysisInput, error) {
	s, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return agentmonitoring.AnalysisInput{}, err
	}
	var out agentmonitoring.AnalysisInput
	var finished *time.Time
	var latest objectids.ObjectID
	var runConsent *objectids.ObjectID
	var digest *string
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT r.id, r.application_version_id, r.finished_at, r.consent_id, r.instructions_digest,
       (SELECT count(*) FROM %[1]s.monitoring_turn_results AS t
         WHERE t.run_id = r.id AND t.status = 'ok' AND t.score IS NOT NULL AND t.rationale IS NOT NULL),
       (SELECT n.id FROM %[1]s.monitoring_runs AS n
         WHERE n.application_id = r.application_id AND n.status = 'finished'
           AND n.mode IN ('history', 'hybrid') AND n.fallback IS NULL
         ORDER BY n.finished_at DESC, n.id DESC LIMIT 1)
FROM %[1]s.monitoring_runs AS r
WHERE r.id = $1 AND r.application_id = $2 AND r.status = 'finished'
  AND r.mode IN ('history', 'hybrid') AND r.fallback IS NULL`, s), runID, applicationID).
		Scan(&out.RunID, &out.VersionID, &finished, &runConsent, &digest, &out.Considered, &latest)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return agentmonitoring.AnalysisInput{}, agentmonitoring.ErrNoAnalysisRun
	}
	if err != nil {
		return agentmonitoring.AnalysisInput{}, err
	}
	if latest != out.RunID {
		return agentmonitoring.AnalysisInput{}, agentmonitoring.ErrAnalysisRunNotLatest
	}
	if runConsent == nil || *runConsent != consentID || finished == nil || !finished.After(since) {
		return agentmonitoring.AnalysisInput{}, agentmonitoring.ErrNoAnalysisRun
	}
	out.FinishedAt = *finished
	if digest != nil {
		out.InstructionsDigest = *digest
	}
	rows, err := m.pool.Query(ctx, fmt.Sprintf(`
SELECT id, label, score, rationale
FROM %s.monitoring_turn_results
WHERE run_id = $1 AND status = 'ok' AND score IS NOT NULL AND rationale IS NOT NULL
ORDER BY score ASC, seq ASC
LIMIT $2`, s), out.RunID, limit)
	if err != nil {
		return agentmonitoring.AnalysisInput{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var turn agentmonitoring.AnalysisTurn
		if err := rows.Scan(&turn.ID, &turn.Label, &turn.Score, &turn.Rationale); err != nil {
			return agentmonitoring.AnalysisInput{}, err
		}
		out.Turns = append(out.Turns, turn)
	}
	if err := rows.Err(); err != nil {
		return agentmonitoring.AnalysisInput{}, err
	}
	if len(out.Turns) == 0 {
		return agentmonitoring.AnalysisInput{}, agentmonitoring.ErrNoAnalysisRun
	}
	// A version that is gone is not read as empty instructions: the analysis
	// refuses it.
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(instructions, '') FROM %s.application_versions WHERE id = $1 AND application_id = $2`, s), out.VersionID, applicationID).Scan(&out.Instructions)
	switch {
	case err == nil:
		out.VersionFound = true
	case !errors.Is(err, pgx.ErrNoRows):
		return agentmonitoring.AnalysisInput{}, err
	}
	return out, nil
}

// ReserveAnalysis takes one slot of the day, under the project lock, so two
// servers cannot both take the last one. A slot is reserved (state 0) until
// FinishAnalysis settles it. Reserved and delivered slots count against the
// cap; failed ones do not, but `maxFailed` of them stop further attempts of the
// day, so a model that keeps failing is not called without end.
func (m *MonitoringAnalyses) ReserveAnalysis(ctx context.Context, projectID objectids.ProjectID, runID objectids.ObjectID, actor objectids.UserID, dayStart time.Time, max, maxFailed int) (int64, error) {
	s, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return 0, err
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := projectLock(ctx, tx, "monitoring_analyses", projectID); err != nil {
		return 0, err
	}
	var used, failed int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT count(*) FILTER (WHERE state <> 2), count(*) FILTER (WHERE state = 2)
FROM %s.monitoring_analyses WHERE created_at >= $1`, s), dayStart).Scan(&used, &failed); err != nil {
		return 0, err
	}
	if used >= max {
		return 0, agentmonitoring.ErrAnalysisCapReached
	}
	if failed >= maxFailed {
		return 0, agentmonitoring.ErrAnalysisAttemptsExhausted
	}
	var by *objectids.UserID
	if actor.Valid() {
		by = &actor
	}
	var slot int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s.monitoring_analyses (run_id, asked_by, state) VALUES ($1, $2, 0) RETURNING slot`, s), runID, by).Scan(&slot); err != nil {
		return 0, fmt.Errorf("monitoring analyses: record the analysis: %w", err)
	}
	return slot, tx.Commit(ctx)
}

// FinishAnalysis settles a reserved slot: delivered stays against the cap,
// anything else becomes a failed attempt that gives the slot back.
func (m *MonitoringAnalyses) FinishAnalysis(ctx context.Context, projectID objectids.ProjectID, slot int64, delivered bool) error {
	s, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return err
	}
	state := 2 // failed
	if delivered {
		state = 1
	}
	if _, err := m.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s.monitoring_analyses SET state = $2 WHERE slot = $1 AND state = 0`, s), slot, state); err != nil {
		return fmt.Errorf("monitoring analyses: settle the analysis: %w", err)
	}
	return nil
}
