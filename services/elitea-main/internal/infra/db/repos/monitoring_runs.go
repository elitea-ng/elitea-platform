package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
	ApplicationID        objectids.ApplicationID
	ApplicationVersionID objectids.ApplicationVersionID
	Mode                 string             // history or hybrid
	Trigger              string             // on_demand or scheduled
	ConsentID            objectids.ObjectID // zero for none
	CreatedBy            objectids.UserID   // zero for none
}

// CreateRun writes the run row in status running and returns its id. The id
// seeds the sampler of that run.
func (r *MonitoringRuns) CreateRun(ctx context.Context, projectID string, start MonitoringRunStart) (objectids.ObjectID, error) {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return objectids.ObjectID{}, err
	}
	var id objectids.ObjectID
	err = r.pool.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.monitoring_runs (application_id, application_version_id, mode, trigger, status,
                                consent_id, created_by, started_at, instructions_digest)
-- The digest of the instructions the run is about to judge, so Analyze with AI
-- can tell a run of other instructions. A version that is not there leaves it NULL.
VALUES ($1::uuid, $2::uuid, $3, $4, 'running', NULLIF($5::uuid, '00000000-0000-0000-0000-000000000000'::uuid), NULLIF($6::uuid, '00000000-0000-0000-0000-000000000000'::uuid), now(),
        (SELECT encode(sha256(convert_to(COALESCE(v.instructions, ''), 'UTF8')), 'hex')
           FROM %[1]s.application_versions AS v WHERE v.id = $2::uuid))
RETURNING id`, schema),
		start.ApplicationID, start.ApplicationVersionID, start.Mode, start.Trigger,
		start.ConsentID, start.CreatedBy).Scan(&id)
	if err != nil {
		return objectids.ObjectID{}, fmt.Errorf("monitoring runs: create the run: %w", err)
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
func (r *MonitoringRuns) RecordResults(ctx context.Context, projectID string, runID objectids.ObjectID, results []agentmonitoring.TurnResult) error {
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
	// Newest first: the order of every delete of answers (beginAnswerDelete), so
	// the two never wait on each other in a circle.
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT id::text FROM %s.chat_message_group WHERE id = ANY($1::uuid[]) ORDER BY seq DESC FOR SHARE`, schema), responses)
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
	// With the answers locked, read what they say NOW and compare it with what
	// the judge saw. A regenerate takes the same row FOR UPDATE: it either
	// committed before the lock above (the text read here is the new one, or
	// none yet), or it waits for this commit and then erases what is stored.
	var refs []agentmonitoring.TurnRef
	for _, result := range results {
		if result.Rationale != "" && present[result.ResponseGroupUUID] {
			refs = append(refs, agentmonitoring.TurnRef{QuestionUUID: result.QuestionGroupUUID, ResponseUUID: result.ResponseGroupUUID})
		}
	}
	var current map[string][32]byte
	if len(refs) > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL search_path TO %s, public`, schema)); err != nil {
			return fmt.Errorf("monitoring runs: bind the project: %w", err)
		}
		if current, err = agentmonitoring.CurrentDigests(ctx, tx, refs); err != nil {
			return err
		}
	}
	batch := &pgx.Batch{}
	for _, result := range results {
		scores, err := json.Marshal(result.DimensionScores)
		if err != nil {
			return fmt.Errorf("monitoring runs: encode the scores: %w", err)
		}
		var release *objectids.ReleaseID
		if result.AnsweringReleaseID.Valid() {
			release = &result.AnsweringReleaseID
		}
		var reason, rationale *string
		if result.Reason != "" {
			reason = &result.Reason
		}
		// The text is kept only for the answer that was judged: the source is
		// still there and says what the judge read. The score is kept either
		// way: it is a figure about a turn that was answered, it carries no
		// text, and the run's headline and its judged count were made from it.
		sourceGone := !present[result.ResponseGroupUUID]
		if digest, ok := current[result.ResponseGroupUUID]; !sourceGone && (!ok || digest != result.Digest) {
			sourceGone = true
		}
		if result.Rationale != "" && !sourceGone {
			rationale = &result.Rationale
		}
		batch.Queue(fmt.Sprintf(`
INSERT INTO %s.monitoring_turn_results (
    run_id, conversation_id, conversation_uuid, question_group_uuid, response_group_uuid,
    text_digest, answering_version_id, answering_release_id, label, status, reason,
    score, dimension_scores, rationale, rationale_erased_at)
VALUES ($1, $2::uuid, $3::uuid, $4::uuid, $5::uuid, $6, $7::uuid, $8::uuid, $9, $10, $11, $12, $13::jsonb, $14,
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
//
// A run that finished with a score makes the agent evaluated: in the same
// transaction it clears the reason of an attempt before it. A reason recorded
// since the run started (the consent was withdrawn, another start was refused)
// is newer than this run and stays.
func (r *MonitoringRuns) FinishRun(ctx context.Context, projectID string, runID objectids.ObjectID, end MonitoringRunEnd) error {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	switch end.Status {
	case "finished", "errored", "cancelled":
	default:
		return fmt.Errorf("monitoring runs: %q is not an end status", end.Status)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("monitoring runs: finish the run: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var applicationID objectids.ApplicationID
	var began time.Time
	err = tx.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.monitoring_runs
SET status = $2, eligible_count = $3, after_conversation_cap = $4, after_user_cap = $5,
    sampled_count = $6, unmaskable_count = $7, guardrail_blocked_count = $8, judged_count = $9,
    headline_score = $10, fallback = COALESCE(NULLIF($11, ''), fallback), reason = COALESCE(NULLIF($12, ''), reason),
    error_code = NULLIF($13, ''), outcome = NULLIF($14, ''), finished_at = now()
WHERE id = $1 AND status = 'running'
RETURNING application_id, COALESCE(started_at, created_at)`, schema),
		runID, end.Status, end.Counts.Eligible, end.Counts.AfterConversationCap, end.Counts.AfterUserCap,
		end.Counts.Sampled, end.Counts.Unmaskable, end.GuardrailHeld, end.Judged,
		end.Headline, end.Fallback, end.Reason, end.ErrorCode, end.Outcome).Scan(&applicationID, &began)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("monitoring runs: %w", agentmonitoring.ErrRunNotRunning)
	}
	if err != nil {
		return fmt.Errorf("monitoring runs: finish the run: %w", err)
	}
	if end.Status == "finished" && end.Headline != nil {
		if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.monitored_agents SET not_evaluated_reason = NULL, not_evaluated_at = NULL
WHERE tenant_project_id = $1::uuid AND application_id = $2
  AND (not_evaluated_at IS NULL OR not_evaluated_at < $3)`, projectID, applicationID, began); err != nil {
			return fmt.Errorf("monitoring runs: clear the reason of an earlier attempt: %w", err)
		}
	}
	return tx.Commit(ctx)
}

// requireRunning fails unless the run exists and still runs: a late retry
// cannot add results to a run that has ended.
func (r *MonitoringRuns) requireRunning(ctx context.Context, schema string, runID objectids.ObjectID) error {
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
