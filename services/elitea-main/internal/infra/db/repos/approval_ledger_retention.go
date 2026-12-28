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
//     with the tombstone actor_kind 'erased' (EraseApprovalActors), or the
//     step_record pass once a user hold that deferred it is released
//     (EraseReleasedApprovalActors).
//
// A derived signal (E3.7a, #2377) lives in the signal ledger with its own
// retention class: it does not need the ledger row after it is raised, so
// the ledger row is free to go with its run.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
// actor_kind 'erased' with no person. The row stays (it is the run's evidence
// and follows the run's retention); only the person goes. A row written before
// the switch to GUIDs names the person by the old number, which is the seq of
// the account: only for such rows the account must still exist. A person an active `user`
// legal hold names is skipped: the hold defers the erasure, as it defers the
// signal ledger's, and the step_record pass erases them once the last such hold
// is released (EraseReleasedApprovalActors). One statement covers every person.
// It returns the number of rows erased.
func EraseApprovalActors(ctx context.Context, tx ApprovalLedgerExecer, userIDs []objectids.UserID) (int64, error) {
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
	var people approvalActors
	if err := tx.QueryRow(ctx, `
SELECT coalesce(array_agg(person.id::text), '{}'),
       coalesce(array_agg(u.seq::bigint) FILTER (WHERE u.seq IS NOT NULL), '{}')
  FROM unnest($1::uuid[]) AS person(id)
  LEFT JOIN public.auth_core__user AS u ON u.id = person.id
 WHERE NOT elitea_runtime.approval_ledger_user_held(person.id)`, userIDs).
		Scan(&people.guids, &people.numbers); err != nil {
		return 0, fmt.Errorf("erase approval actors: people: %w", err)
	}
	return eraseApprovalActorRows(ctx, tx, people)
}

// approvalActors are people as the ledger names them: by GUID, and by the old
// number in a row written before the switch.
type approvalActors struct {
	guids   []string
	numbers []int64
}

// eraseApprovalActorRows writes the tombstone on every row of people that no
// active hold keeps.
func eraseApprovalActorRows(ctx context.Context, tx ApprovalLedgerExecer, people approvalActors) (int64, error) {
	names := make([]string, 0, len(people.guids)+len(people.numbers))
	names = append(names, people.guids...)
	for _, number := range people.numbers {
		names = append(names, strconv.FormatInt(number, 10))
	}
	if len(names) == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(ctx,
		`SELECT set_config('elitea.approval_ledger_erasure', $1, true)`, "user:"+strings.Join(names, ",")); err != nil {
		return 0, fmt.Errorf("erase approval actors: admit: %w", err)
	}
	tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.approval_ledger
   SET actor_kind = 'erased', actor_user_id = NULL, actor_user_guid = NULL
 WHERE actor_kind = 'user'
   AND (   (actor_user_guid = ANY ($1::uuid[]) AND NOT elitea_runtime.approval_ledger_user_held(actor_user_guid))
        OR (actor_user_id = ANY ($2::bigint[]) AND NOT elitea_runtime.approval_ledger_user_held(actor_user_id)))`,
		people.guids, people.numbers)
	if err != nil {
		return 0, fmt.Errorf("erase approval actors: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('elitea.approval_ledger_erasure', '', true)`); err != nil {
		return 0, fmt.Errorf("erase approval actors: close: %w", err)
	}
	return tag.RowsAffected(), nil
}

// EraseReleasedApprovalActors erases, from the approval ledger, people
// whose account is gone and whom no active `user` legal hold names any
// more: the people the account delete skipped because a hold named them
// (owner decision 2026-12-06, issue 2484). It erases at most limit people
// in one transaction and returns the number of rows erased.
func (s *RunSteps) EraseReleasedApprovalActors(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	present, err := approvalLedgerPresent(ctx, s.pool)
	if err != nil {
		return 0, fmt.Errorf("released approval actors: ledger lookup: %w", err)
	}
	var accounts bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('public.auth_core__user') IS NOT NULL`).Scan(&accounts); err != nil {
		return 0, fmt.Errorf("released approval actors: account lookup: %w", err)
	}
	if !present || !accounts {
		return 0, nil
	}
	// A row written before the switch names its person by the old number. A user
	// hold made since names a person by GUID only, and the number of a person
	// whose account is gone cannot be told here: while such a hold is active, no
	// row with a number is erased.
	var people approvalActors
	if err := s.pool.QueryRow(ctx, `
WITH named AS (
    SELECT DISTINCT a.actor_user_guid AS guid, a.actor_user_id::bigint AS number
      FROM elitea_runtime.approval_ledger AS a
     WHERE a.actor_kind = 'user'
), gone AS (
    SELECT n.guid, n.number FROM named AS n
     WHERE (n.guid IS NOT NULL
            AND NOT EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id = n.guid)
            AND NOT elitea_runtime.approval_ledger_user_held(n.guid))
        OR (n.number IS NOT NULL
            AND NOT EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.seq = n.number)
            AND NOT elitea_runtime.approval_ledger_user_held(n.number)
            AND NOT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds h
                             WHERE h.scope = 'user' AND h.released_at IS NULL AND h.user_id IS NULL
                               AND NOT EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id = h.user_guid)))
     LIMIT $1
)
SELECT coalesce(array_agg(guid::text) FILTER (WHERE guid IS NOT NULL), '{}'),
       coalesce(array_agg(number) FILTER (WHERE number IS NOT NULL), '{}')
  FROM gone`, limit).Scan(&people.guids, &people.numbers); err != nil {
		return 0, fmt.Errorf("released approval actors: people: %w", err)
	}
	if len(people.guids)+len(people.numbers) == 0 {
		return 0, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("released approval actors: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	erased, err := eraseApprovalActorRows(ctx, tx, people)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("released approval actors: commit: %w", err)
	}
	return int(erased), nil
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
	// The function calls run once per project, not per row; and a project
	// whose every row is still held is not picked, so it never takes the
	// place of one whose hold was released.
	rows, err := s.pool.Query(ctx, `
SELECT p.project_id
  FROM (SELECT DISTINCT project_id FROM elitea_runtime.approval_ledger) AS p
 WHERE elitea_runtime.approval_ledger_project_deleted(p.project_id)
   AND EXISTS (
       SELECT 1 FROM elitea_runtime.approval_ledger AS l
        WHERE l.project_id = p.project_id
          AND NOT elitea_runtime.approval_ledger_held(l.project_id, l.execution_id, l.actor_user_id)
          AND NOT elitea_runtime.approval_ledger_user_held(l.actor_user_guid))
 ORDER BY 1
 LIMIT $1`, limit)
	if err != nil {
		return 0, fmt.Errorf("deleted project approvals: projects: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[objectids.ProjectID])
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

func (s *RunSteps) purgeDeletedProjectApprovals(ctx context.Context, projectID objectids.ProjectID, limit int) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("deleted project approvals: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx,
		`SELECT set_config('elitea.approval_ledger_delete', 'project:' || $1::uuid::text, true)`, projectID); err != nil {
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
       AND NOT elitea_runtime.approval_ledger_user_held(l.actor_user_guid)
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
