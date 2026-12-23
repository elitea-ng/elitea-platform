package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
)

// MonitoringRuns stores the monitoring runs of a project and the scores of the
// real chat turns they judged (tenant/0265, ADR-0040 Amendment 1). It stores
// references and masked, capped rationales: there is no column and no
// parameter for turn text or for the model's answer.
type MonitoringRuns struct {
	pool *pgxpool.Pool
}

// NewMonitoringRuns returns the store.
func NewMonitoringRuns(pool *pgxpool.Pool) *MonitoringRuns { return &MonitoringRuns{pool: pool} }

// MonitoringRunStart names a run that is about to start.
type MonitoringRunStart struct {
	ApplicationID        int64
	ApplicationVersionID int64
	Mode                 string // history or hybrid
	Trigger              string // on_demand or scheduled
	ConsentID            int64  // zero for none
	CreatedBy            int64  // zero for none
}

// CreateRun writes the run row in status running and returns its id. The id
// seeds the sampler of that run.
func (r *MonitoringRuns) CreateRun(ctx context.Context, projectID string, start MonitoringRunStart) (int64, error) {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return 0, err
	}
	var id int64
	err = r.pool.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.monitoring_runs (application_id, application_version_id, mode, trigger, status,
                                consent_id, created_by, started_at)
VALUES ($1::int, $2::int, $3, $4, 'running', NULLIF($5::bigint, 0), NULLIF($6::bigint, 0), now())
RETURNING id`, schema),
		start.ApplicationID, start.ApplicationVersionID, start.Mode, start.Trigger,
		start.ConsentID, start.CreatedBy).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("monitoring runs: create the run: %w", err)
	}
	return id, nil
}

// RecordResults writes the results of a run in one transaction. A result for a
// response group that the run already holds is ignored: a retry of a batch
// cannot double a turn. A result whose source turn was deleted while the run was
// judging is stored without its rationale: the text follows its source (ADR-0040
// A1.7), and the delete that erased the text of the stored results could not see
// a result that was not stored yet. The groups still there are locked FOR SHARE
// until the commit, so a delete that comes next waits and then erases what this
// call stored, and one that came first has already removed the group.
func (r *MonitoringRuns) RecordResults(ctx context.Context, projectID string, runID int64, results []agentmonitoring.TurnResult) error {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	if err := r.requireRunning(ctx, schema, runID); err != nil {
		return err
	}
	if len(results) == 0 {
		return nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("monitoring runs: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	responses := make([]string, 0, len(results))
	for _, result := range results {
		responses = append(responses, result.ResponseGroupUUID)
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT uuid::text FROM %s.chat_message_group WHERE uuid = ANY($1::uuid[]) FOR SHARE`, schema), responses)
	if err != nil {
		return fmt.Errorf("monitoring runs: lock the source turns: %w", err)
	}
	present := map[string]bool{}
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			rows.Close()
			return fmt.Errorf("monitoring runs: lock the source turns: %w", err)
		}
		present[uuid] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("monitoring runs: lock the source turns: %w", err)
	}
	batch := &pgx.Batch{}
	for _, result := range results {
		scores, err := json.Marshal(result.DimensionScores)
		if err != nil {
			return fmt.Errorf("monitoring runs: encode the scores: %w", err)
		}
		var release *int64
		if result.AnsweringReleaseID > 0 {
			release = &result.AnsweringReleaseID
		}
		var reason, rationale *string
		if result.Reason != "" {
			reason = &result.Reason
		}
		sourceGone := !present[result.ResponseGroupUUID]
		if result.Rationale != "" && !sourceGone {
			rationale = &result.Rationale
		}
		batch.Queue(fmt.Sprintf(`
INSERT INTO %s.monitoring_turn_results (
    run_id, conversation_id, conversation_uuid, question_group_uuid, response_group_uuid,
    text_digest, answering_version_id, answering_release_id, label, status, reason,
    score, dimension_scores, rationale, rationale_erased_at)
VALUES ($1, $2::int, $3::uuid, $4::uuid, $5::uuid, $6, $7::int, $8::bigint, $9, $10, $11, $12, $13::jsonb, $14,
        CASE WHEN $15::boolean AND $16::boolean THEN now() END)
ON CONFLICT (run_id, response_group_uuid) DO NOTHING`, schema),
			runID, result.ConversationID, result.ConversationUUID, result.QuestionGroupUUID,
			result.ResponseGroupUUID, result.Digest[:], result.AnsweringVersionID, release,
			result.Label, result.Status, reason, result.Score, string(scores), rationale,
			sourceGone, result.Rationale != "")
	}
	sent := tx.SendBatch(ctx, batch)
	for range results {
		if _, err := sent.Exec(); err != nil {
			_ = sent.Close()
			return fmt.Errorf("monitoring runs: record a result: %w", err)
		}
	}
	if err := sent.Close(); err != nil {
		return fmt.Errorf("monitoring runs: record the results: %w", err)
	}
	return tx.Commit(ctx)
}

// MonitoringRunEnd is how a run ended. Counts are the numbers before and after
// each cap. ErrorCode is a registry code, never a message.
type MonitoringRunEnd struct {
	Status        string // finished, errored or cancelled
	Counts        agentmonitoring.Counts
	Judged        int
	GuardrailHeld int
	Headline      *float64
	Outcome       string // passed, warning or failed; empty for a run with no score
	Fallback      string // live or empty
	Reason        string
	ErrorCode     string
}

// FinishRun ends a run that is still running. It answers an error when the run
// is not running (already ended, or not found).
func (r *MonitoringRuns) FinishRun(ctx context.Context, projectID string, runID int64, end MonitoringRunEnd) error {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	switch end.Status {
	case "finished", "errored", "cancelled":
	default:
		return fmt.Errorf("monitoring runs: %q is not an end status", end.Status)
	}
	tag, err := r.pool.Exec(ctx, fmt.Sprintf(`
UPDATE %s.monitoring_runs
SET status = $2, eligible_count = $3, after_conversation_cap = $4, after_user_cap = $5,
    sampled_count = $6, unmaskable_count = $7, guardrail_blocked_count = $8, judged_count = $9,
    headline_score = $10, fallback = COALESCE(NULLIF($11, ''), fallback), reason = COALESCE(NULLIF($12, ''), reason),
    error_code = NULLIF($13, ''), outcome = NULLIF($14, ''), finished_at = now()
WHERE id = $1 AND status = 'running'`, schema),
		runID, end.Status, end.Counts.Eligible, end.Counts.AfterConversationCap, end.Counts.AfterUserCap,
		end.Counts.Sampled, end.Counts.Unmaskable, end.GuardrailHeld, end.Judged,
		end.Headline, end.Fallback, end.Reason, end.ErrorCode, end.Outcome)
	if err != nil {
		return fmt.Errorf("monitoring runs: finish the run: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("monitoring runs: %w", agentmonitoring.ErrRunNotRunning)
	}
	return nil
}

// requireRunning fails unless the run exists and still runs: a late retry
// cannot add results to a run that has ended.
func (r *MonitoringRuns) requireRunning(ctx context.Context, schema string, runID int64) error {
	var running bool
	err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT status = 'running' FROM %s.monitoring_runs WHERE id = $1`, schema), runID).Scan(&running)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !running) {
		return errors.New("monitoring runs: the run is not running")
	}
	if err != nil {
		return fmt.Errorf("monitoring runs: read the run: %w", err)
	}
	return nil
}
