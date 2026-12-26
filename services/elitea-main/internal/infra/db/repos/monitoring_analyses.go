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

// AnalysisInput reads the newest finished History or Hybrid run of the agent
// that was made under consent consentID and finished after `since`, with the
// lowest-scoring judged turns that still hold their masked reading. A turn whose
// reading was erased (its chat was deleted, or the consent was withdrawn) is not
// read: there is nothing left to cite. ErrNoAnalysisRun when no run has one.
func (m *MonitoringAnalyses) AnalysisInput(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, consentID objectids.ObjectID, since time.Time, limit int) (agentmonitoring.AnalysisInput, error) {
	s, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return agentmonitoring.AnalysisInput{}, err
	}
	var out agentmonitoring.AnalysisInput
	var finished *time.Time
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT r.id, r.application_version_id, r.finished_at,
       (SELECT count(*) FROM %[1]s.monitoring_turn_results AS t
         WHERE t.run_id = r.id AND t.status = 'ok' AND t.score IS NOT NULL AND t.rationale IS NOT NULL)
FROM %[1]s.monitoring_runs AS r
WHERE r.application_id = $1 AND r.status = 'finished' AND r.consent_id = $2
  AND r.mode IN ('history', 'hybrid') AND r.fallback IS NULL AND r.finished_at > $3
ORDER BY r.finished_at DESC, r.id DESC
LIMIT 1`, s), applicationID, consentID, since).Scan(&out.RunID, &out.VersionID, &finished, &out.Considered)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return agentmonitoring.AnalysisInput{}, agentmonitoring.ErrNoAnalysisRun
	}
	if err != nil {
		return agentmonitoring.AnalysisInput{}, err
	}
	if finished != nil {
		out.FinishedAt = *finished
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
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(instructions, '') FROM %s.application_versions WHERE id = $1`, s), out.VersionID).Scan(&out.Instructions)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return agentmonitoring.AnalysisInput{}, err
	}
	return out, nil
}

// ReserveAnalysis counts one analysis against the day, under the project lock,
// so two servers cannot both take the last slot.
func (m *MonitoringAnalyses) ReserveAnalysis(ctx context.Context, projectID objectids.ProjectID, runID objectids.ObjectID, actor objectids.UserID, dayStart time.Time, max int) error {
	s, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return err
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := projectLock(ctx, tx, "monitoring_analyses", projectID); err != nil {
		return err
	}
	var used int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.monitoring_analyses WHERE created_at >= $1`, s), dayStart).Scan(&used); err != nil {
		return err
	}
	if used >= max {
		return agentmonitoring.ErrAnalysisCapReached
	}
	var by *objectids.UserID
	if actor.Valid() {
		by = &actor
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.monitoring_analyses (run_id, asked_by) VALUES ($1, $2)`, s), runID, by); err != nil {
		return fmt.Errorf("monitoring analyses: record the analysis: %w", err)
	}
	return tx.Commit(ctx)
}
