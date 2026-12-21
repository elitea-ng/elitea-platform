package repos

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// A user can delete an answer (its message, all messages, or the whole
// conversation) while the run that writes it is live (#4124). Two rules keep
// such a run from staying open for ever:
//
//   - the delete asks the run to stop, in its own transaction;
//   - a terminal frame whose answer is deleted settles the run and writes no
//     message. This ends a run that lost its answer before the first rule
//     applied: under an older Main, or in a race with the delete.

var (
	errRuntimeTerminalResponseUnavailable = errors.New("current agent terminal response message group is unavailable")
	errAgentResponseUnavailable           = errors.New("current agent response message group is unavailable")
)

// beginAnswerDelete stops the live runs of the message groups and locks the
// groups. Every delete of answers calls it before its first other lock or
// write, so all writers of a turn take their locks in one order:
//
//	execution job, message groups (newest first), conversation
//
// Stop, a terminal projection and a node event take the job first and the
// answer next; the sync trigger of the answer then updates the conversation
// (tenant 0144). Stop locks the answer before its older question, hence
// newest first. A lease claim locks the job and no chat row.
func beginAnswerDelete(ctx context.Context, transaction pgx.Tx, projectID, groupColumn string, ids []int64) error {
	if err := cancelRunsOfDeletedGroups(ctx, transaction, projectID, groupColumn, ids); err != nil {
		return err
	}
	if _, err := transaction.Exec(ctx, fmt.Sprintf(
		`SELECT id FROM %s.chat_message_group WHERE %s = ANY($1) ORDER BY id DESC FOR UPDATE`,
		schema(projectID), pgx.Identifier{groupColumn}.Sanitize()), ids); err != nil {
		return fmt.Errorf("conversations: lock the deleted answers: %w", err)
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
  JOIN elitea_runtime.execution_jobs AS job
    ON job.execution_id = agent.execution_id AND job.generation = agent.generation
  WHERE message_group.%s = ANY($2)
    AND job.projection_project_id = $1
    AND job.desired_state IN ('RUNNING', 'SUSPENDED')
    AND job.state IN `+nonTerminalJobStates+`
  ORDER BY job.execution_id
  FOR UPDATE OF job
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

// responseDeleted reports whether the answer the run was admitted with no
// longer exists. The caller holds the run's accepted terminal frame in this
// transaction, so the fence is checked and the admission, which writes the
// job and its answer together, is visible. An answer that exists but belongs
// to another run, generation or conversation is not deleted: that frame
// stays refused.
func responseDeleted(ctx context.Context, tx sqlExecutor, projectID int64, executionID string, generation uint64) (bool, error) {
	schemaName, err := currentProjectSchema(projectID)
	if err != nil {
		return false, err
	}
	var deleted bool
	err = tx.QueryRow(ctx, fmt.Sprintf(`
SELECT NOT EXISTS (
  SELECT 1 FROM %s.chat_message_group AS message_group
  WHERE message_group.uuid::text = agent.client_message_id)
FROM elitea_runtime.agent_execution_jobs AS agent
JOIN elitea_runtime.execution_jobs AS job
  ON job.execution_id = agent.execution_id AND job.generation = agent.generation
WHERE agent.execution_id = $1 AND agent.generation = $2 AND job.projection_project_id = $3`, schemaName),
		executionID, int64(generation), projectID).Scan(&deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up the run's answer: %w", err)
	}
	return deleted, nil
}

// logResponseMissing records, after the commit, that a run ended without an
// answer to write.
func logResponseMissing(ctx context.Context, executionID string) {
	faults.Log(faults.WithSupportRef(ctx, executionID), slog.Default(), slog.LevelWarn,
		faults.New(faults.OutputResponseMissing, nil, slog.String("execution_id", executionID)))
}
