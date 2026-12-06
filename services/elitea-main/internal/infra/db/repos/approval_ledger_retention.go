package repos

// The approval ledger's retention and erasure (ADR-0058 decision 7 "Approval
// ledger", story E11.4, issue 2484; shared 0315).
//
// The ledger is append-only. Its trigger admits exactly three writes, each
// through a transaction-local setting the writing path sets first:
//
//   - the step_record retention delete of one run (deleteRunApprovals,
//     from RunSteps.DeleteRun, after that delete's age, legal hold and
//     export checks): the ledger follows its run;
//   - the project deletion's decision transaction
//     (projectprovisioning.deleteProjectRows);
//   - the account delete, which replaces a deleted person on their rows
//     with the tombstone actor_kind 'erased' (EraseApprovalActors).
//
// A derived signal (E3.7a, #2377) lives in the signal ledger with its own
// retention class: it does not need the ledger row after it is raised, so
// the ledger row is free to go with its run.

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ApprovalLedgerExecer is the part of a pgx.Tx the ledger's retention and
// erasure write with. The settings they set are transaction-local, so the
// caller must hand a transaction, never a pool.
type ApprovalLedgerExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// approvalLedgerPresent reports whether the ledger exists. Every deployment
// has it (shared 0211); a repository fixture built from part of the history
// may not, and then has nothing to delete or erase.
func approvalLedgerPresent(ctx context.Context, tx ApprovalLedgerExecer) (bool, error) {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.approval_ledger') IS NOT NULL`).Scan(&present); err != nil {
		return false, err
	}
	return present, nil
}

// deleteRunApprovals deletes one run's ledger rows (execution_id = run id)
// in the caller's transaction. The caller has already decided the run may
// go.
func deleteRunApprovals(ctx context.Context, tx ApprovalLedgerExecer, runID string) error {
	present, err := approvalLedgerPresent(ctx, tx)
	if err != nil {
		return fmt.Errorf("run steps: approval ledger lookup: %w", err)
	}
	if !present {
		return nil
	}
	if _, err := tx.Exec(ctx,
		`SELECT set_config('elitea.approval_ledger_delete', 'run:' || $1::text, true)`, runID); err != nil {
		return fmt.Errorf("run steps: admit the approval ledger delete: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM elitea_runtime.approval_ledger WHERE execution_id = $1`, runID); err != nil {
		return fmt.Errorf("run steps: delete approvals: %w", err)
	}
	return nil
}

// EraseApprovalActors removes deleted people from the approval ledger in
// the account delete's transaction: each row a person decided becomes
// actor_kind 'erased' with actor_user_id NULL. The row stays (it is the
// run's evidence and follows the run's retention); only the person goes.
// A legal hold does not keep the id, as for the security signal erasure:
// the id goes with the account. It returns the number of rows erased.
func EraseApprovalActors(ctx context.Context, tx ApprovalLedgerExecer, userIDs []int64) (int64, error) {
	if len(userIDs) == 0 {
		return 0, nil
	}
	present, err := approvalLedgerPresent(ctx, tx)
	if err != nil {
		return 0, fmt.Errorf("erase approval actors: ledger lookup: %w", err)
	}
	if !present {
		return 0, nil
	}
	var erased int64
	for _, id := range userIDs {
		if id <= 0 {
			continue
		}
		// One setting per person: the trigger admits the erasure of the
		// named person's rows only.
		if _, err := tx.Exec(ctx,
			`SELECT set_config('elitea.approval_ledger_erasure', $1, true)`, "user:"+strconv.FormatInt(id, 10)); err != nil {
			return 0, fmt.Errorf("erase approval actors: admit: %w", err)
		}
		tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.approval_ledger
   SET actor_kind = 'erased', actor_user_id = NULL
 WHERE actor_kind = 'user' AND actor_user_id = $1`, id)
		if err != nil {
			return 0, fmt.Errorf("erase approval actors: %w", err)
		}
		erased += tag.RowsAffected()
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('elitea.approval_ledger_erasure', '', true)`); err != nil {
		return 0, fmt.Errorf("erase approval actors: close: %w", err)
	}
	return erased, nil
}

// PurgeDeletedProjectApprovals deletes the ledger rows of deleted projects
// that a legal hold kept at the deletion and that no active hold covers any
// more (owner decision 2026-12-06, issue 2484). A project counts as deleted
// when the project deletion journal records it and no centry.project row
// exists for the id (approval_ledger_project_deleted, shared 0315); the hold
// test is the ledger's own (approval_ledger_held), so it needs no step
// record of the run. It deletes at most limit rows, one transaction per
// project, and returns how many.
func (s *RunSteps) PurgeDeletedProjectApprovals(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	present, err := approvalLedgerPresent(ctx, s.pool)
	if err != nil {
		return 0, fmt.Errorf("deleted project approvals: ledger lookup: %w", err)
	}
	if !present {
		return 0, nil
	}
	rows, err := s.pool.Query(ctx, `
SELECT DISTINCT l.project_id
  FROM elitea_runtime.approval_ledger AS l
 WHERE elitea_runtime.approval_ledger_project_deleted(l.project_id)
 ORDER BY 1
 LIMIT $1`, limit)
	if err != nil {
		return 0, fmt.Errorf("deleted project approvals: projects: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, fmt.Errorf("deleted project approvals: projects: %w", err)
	}
	deleted := 0
	for _, projectID := range projects {
		if deleted >= limit {
			break
		}
		n, err := s.purgeDeletedProjectApprovals(ctx, projectID, limit-deleted)
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	return deleted, nil
}

func (s *RunSteps) purgeDeletedProjectApprovals(ctx context.Context, projectID int64, limit int) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("deleted project approvals: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx,
		`SELECT set_config('elitea.approval_ledger_delete', 'project:' || $1::bigint::text, true)`, projectID); err != nil {
		return 0, fmt.Errorf("deleted project approvals: admit: %w", err)
	}
	// The deleted test is repeated under the row locks: a project created
	// again with the same id since the select keeps its rows.
	tag, err := tx.Exec(ctx, `
DELETE FROM elitea_runtime.approval_ledger
 WHERE id IN (
    SELECT l.id FROM elitea_runtime.approval_ledger AS l
     WHERE l.project_id = $1
       AND elitea_runtime.approval_ledger_project_deleted(l.project_id)
       AND NOT elitea_runtime.approval_ledger_held(l.project_id, l.execution_id, l.actor_user_id)
     ORDER BY l.id
     LIMIT $2
       FOR UPDATE SKIP LOCKED)`, projectID, limit)
	if err != nil {
		return 0, fmt.Errorf("deleted project approvals: delete: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("deleted project approvals: commit: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
