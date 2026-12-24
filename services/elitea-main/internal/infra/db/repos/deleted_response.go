package repos

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	interruptdomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
)

// A user can delete an answer (its message, all messages, or the whole
// conversation) while the run that writes it is live (#4124). Two rules keep
// such a run from staying open for ever:
//
//   - the delete asks the run to stop, in its own transaction;
//   - a terminal frame whose answer is deleted, or taken by a newer run of the
//     same conversation, settles the run and writes no message. This ends a
//     run that lost its answer before the first rule applied (under an older
//     Main, or in a race with the delete), and a run a newer one superseded
//     (#3945: its worker would otherwise replay a refused frame for ever).

var (
	errRuntimeTerminalResponseUnavailable = errors.New("current agent terminal response message group is unavailable")
	errAgentResponseUnavailable           = errors.New("current agent response message group is unavailable")
)

// beginAnswerDelete stops the live runs of the message groups, locks the
// groups and ends what still waits on them. Every delete of answers calls it
// before its first other lock or write. The lock order is
//
//	execution job, message groups (newest first), ledger rows, conversation
//
// Stop, a terminal projection and a node event take the job first and the
// answer next; the sync trigger of the answer then updates the conversation
// (tenant 0144). Stop locks the answer before its older question, hence
// newest first. A lease claim locks the job and no chat row.
//
// The interrupt ledger (execution_interrupts.go) starts at the answer. It
// changes no existing job there, but its replay event and wake rows reference
// one, which takes a KEY SHARE lock on the job. So a delete locks the job FOR
// NO KEY UPDATE, which KEY SHARE does not conflict with.
func beginAnswerDelete(ctx context.Context, transaction pgx.Tx, projectID, groupColumn string, ids []int64) error {
	if err := cancelRunsOfDeletedGroups(ctx, transaction, projectID, groupColumn, ids); err != nil {
		return err
	}
	if _, err := transaction.Exec(ctx, fmt.Sprintf(
		`SELECT id FROM %s.chat_message_group WHERE %s = ANY($1) ORDER BY id DESC FOR UPDATE`,
		schema(projectID), pgx.Identifier{groupColumn}.Sanitize()), ids); err != nil {
		return fmt.Errorf("conversations: lock the deleted answers: %w", err)
	}
	// The chat-derived text of monitoring results follows its source (ADR-0040
	// A1.7): erased here, inside the deleting transaction, with the rows it locked.
	if err := eraseMonitoringText(ctx, transaction, projectID, groupColumn, ids); err != nil {
		return err
	}
	return closeWaitsOfDeletedGroups(ctx, transaction, projectID, groupColumn, ids)
}

// closeWaitsOfDeletedGroups ends the open cards, approval pauses and external
// waits of the locked message groups, as Stop does. A paused run is already
// settled, so stopping live runs does not reach them, and the stranded-card
// sweep leaves a parked answer alone. The closer of record is the answer's
// last claim, as in that sweep. No live signal is sent: the delete itself
// tells the readers.
func closeWaitsOfDeletedGroups(ctx context.Context, transaction pgx.Tx, projectID, groupColumn string, ids []int64) error {
	project, err := strconv.ParseInt(projectID, 10, 64)
	if err != nil {
		return nil // not a tenant id: no ledger row can name it
	}
	// Fixtures build tenant tables without the shared schema.
	var present bool
	if err := transaction.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.execution_interrupt_responses') IS NOT NULL
   AND to_regclass('elitea_runtime.approval_ledger') IS NOT NULL`).Scan(&present); err != nil {
		return fmt.Errorf("conversations: open wait lookup: %w", err)
	}
	if !present {
		return nil
	}
	rows, err := transaction.Query(ctx, fmt.Sprintf(`
SELECT answer.uuid::text, COALESCE((
         SELECT claim.claim_id
         FROM elitea_runtime.agent_execution_jobs AS binding
         JOIN elitea_runtime.execution_claims AS claim
           ON claim.execution_id = binding.execution_id AND claim.generation = binding.generation
         WHERE binding.client_message_id = answer.uuid::text
         ORDER BY claim.claimed_at DESC, claim.claim_id DESC
         LIMIT 1), '')
FROM %s.chat_message_group AS answer
WHERE answer.%s = ANY($1)
  AND (EXISTS (SELECT 1 FROM elitea_runtime.execution_interrupt_responses AS ledger
               WHERE ledger.root_response_id = answer.uuid AND ledger.project_id = $2)
    OR EXISTS (SELECT 1 FROM elitea_runtime.approval_ledger AS pause
               WHERE pause.response_message_id = answer.uuid::text AND pause.project_id = $2))
ORDER BY answer.id DESC`, schema(projectID), pgx.Identifier{groupColumn}.Sanitize()), ids, project)
	if err != nil {
		return fmt.Errorf("conversations: open waits of deleted answers: %w", err)
	}
	type waitingAnswer struct{ ResponseID, ClaimID string }
	answers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[waitingAnswer])
	if err != nil {
		return fmt.Errorf("conversations: open waits of deleted answers: %w", err)
	}
	if len(answers) == 0 {
		return nil
	}
	// The ledger reads the conversation's readers by unqualified name.
	if err := tenant.BindProject(ctx, transaction, tenant.Project{ID: project}); err != nil {
		return fmt.Errorf("conversations: open waits of deleted answers: %w", err)
	}
	tx := pgxExecutor{queryer: transaction}
	for _, answer := range answers {
		// A card is raised under a claim, so an answer without one has no card.
		if answer.ClaimID != "" {
			if _, _, err := closeOpenExecutionInterrupts(ctx, tx, answer.ResponseID, interruptdomain.StateCancelled,
				interruptdomain.Closer{ClaimID: answer.ClaimID}); err != nil {
				return fmt.Errorf("conversations: close the cards of a deleted answer: %w", err)
			}
		}
		if err := closeApprovalPauses(ctx, tx, answer.ResponseID, ApprovalOutcomeCancelled, 0, approvalRunEndedReason); err != nil {
			return fmt.Errorf("conversations: close the approvals of a deleted answer: %w", err)
		}
	}
	return nil
}

// cancelRunsOfDeletedGroups asks every live run that writes one of the
// message groups to stop. The join on the group's task_id leaves an idle
// compaction out; it writes no message.
func cancelRunsOfDeletedGroups(ctx context.Context, transaction pgx.Tx, projectID, groupColumn string, ids []int64) error {
	project, err := strconv.ParseInt(projectID, 10, 64)
	if err != nil {
		return nil // not a tenant id: no run can name it
	}
	// Fixtures build tenant tables without the shared schema.
	var present bool
	if err := transaction.QueryRow(ctx,
		`SELECT to_regclass('elitea_runtime.agent_execution_jobs') IS NOT NULL`).Scan(&present); err != nil {
		return fmt.Errorf("conversations: live run lookup: %w", err)
	}
	if !present {
		return nil
	}
	rows, err := transaction.Query(ctx, fmt.Sprintf(`
WITH live AS MATERIALIZED (
  SELECT job.execution_id, job.generation
  FROM %s.chat_message_group AS message_group
  JOIN elitea_runtime.agent_execution_jobs AS agent
    ON agent.execution_id = message_group.task_id
   AND agent.client_message_id = message_group.uuid::text
   AND agent.client_execution_generation = message_group.meta ->> 'execution_generation'
  JOIN elitea_runtime.execution_jobs AS job
    ON job.execution_id = agent.execution_id AND job.generation = agent.generation
   AND job.capability_id = agent.capability_id
  WHERE message_group.%s = ANY($2)
    AND job.projection_project_id = $1
    AND job.desired_state IN ('RUNNING', 'SUSPENDED')
    AND job.state IN `+nonTerminalJobStates+`
  ORDER BY job.execution_id
  FOR NO KEY UPDATE OF job
)
UPDATE elitea_runtime.execution_jobs AS job
SET desired_state = 'CANCELLED'
FROM live
WHERE job.execution_id = live.execution_id AND job.generation = live.generation
RETURNING job.execution_id, job.generation`, schema(projectID), pgx.Identifier{groupColumn}.Sanitize()), project, ids)
	if err != nil {
		return fmt.Errorf("conversations: stop the runs of deleted answers: %w", err)
	}
	type liveRun struct {
		ExecutionID string
		Generation  int64
	}
	runs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[liveRun])
	if err != nil {
		return fmt.Errorf("conversations: stop the runs of deleted answers: %w", err)
	}
	tx := pgxExecutor{queryer: transaction}
	for _, run := range runs {
		if err := cancelNodeRecovery(ctx, tx, run.ExecutionID, uint64(run.Generation)); err != nil {
			return fmt.Errorf("conversations: cancel the recovery of a deleted answer's run: %w", err)
		}
		if err := cancelCodeToolkitChildren(ctx, tx, run.ExecutionID, run.Generation); err != nil {
			return fmt.Errorf("conversations: cancel the tool calls of a deleted answer's run: %w", err)
		}
	}
	return nil
}

// responseGone says why the answer the run was admitted with can no longer
// take its terminal frame: "deleted" when it no longer exists, "superseded"
// when it exists in the run's own conversation but a newer run or generation
// has taken it. The caller holds the run's accepted terminal frame in this
// transaction, so the fence is checked and the admission, which writes the
// job and its answer together, is visible. In both cases the run ends without
// writing a message, since nothing can be written that is its own. An answer
// of another conversation, or a job that cannot be read, answers "": that
// frame stays refused, as it would point at a damaged binding.
func responseGone(ctx context.Context, tx sqlExecutor, projectID objectids.ProjectID, executionID string, generation uint64) (string, error) {
	schemaName, err := currentProjectSchema(projectID)
	if err != nil {
		return "", err
	}
	var gone string
	err = tx.QueryRow(ctx, fmt.Sprintf(`
SELECT CASE
  WHEN NOT EXISTS (
    SELECT 1 FROM %[1]s.chat_message_group AS message_group
    WHERE message_group.uuid::text = agent.client_message_id) THEN 'deleted'
  WHEN EXISTS (
    SELECT 1 FROM %[1]s.chat_message_group AS message_group
    JOIN %[1]s.chat_conversations AS conversation ON conversation.id = message_group.conversation_id
    WHERE message_group.uuid::text = agent.client_message_id
      AND conversation.uuid::text = agent.client_stream_id
      AND (message_group.task_id IS DISTINCT FROM agent.execution_id
        OR message_group.meta->>'execution_generation' IS DISTINCT FROM agent.client_execution_generation)
  ) THEN 'superseded'
  ELSE '' END
FROM elitea_runtime.agent_execution_jobs AS agent
JOIN elitea_runtime.execution_jobs AS job
  ON job.execution_id = agent.execution_id AND job.generation = agent.generation
WHERE agent.execution_id = $1 AND agent.generation = $2 AND job.projection_project_id = $3`, schemaName),
		executionID, int64(generation), projectID).Scan(&gone)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("look up the run's answer: %w", err)
	}
	return gone, nil
}

// logResponseMissing records, after the commit, that a run ended without an
// answer to write.
func logResponseMissing(ctx context.Context, executionID, gone string) {
	faults.Log(faults.WithSupportRef(ctx, executionID), slog.Default(), slog.LevelWarn,
		faults.New(faults.OutputResponseMissing, nil, slog.String("execution_id", executionID), slog.String("answer", gone)))
}
