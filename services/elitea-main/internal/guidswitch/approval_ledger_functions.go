package guidswitch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The two functions of the approval ledger (shared 0315) take the project of a
// row. The column is a uuid after the switch, so the functions take a uuid too;
// the old ones are dropped and the trigger finds the new ones by name.
const (
	approvalLedgerHeldName    = `elitea_runtime.approval_ledger_held`
	approvalLedgerDeletedName = `elitea_runtime.approval_ledger_project_deleted`
	approvalLedgerHeldOld     = `elitea_runtime.approval_ledger_held(bigint, text, bigint)`
	approvalLedgerDeletedOld  = `elitea_runtime.approval_ledger_project_deleted(bigint)`
)

// approvalLedgerHeldUUID is approval_ledger_held for a uuid project. A hold names
// its project by project_guid and its agent by agent_guid. The head of a run
// (run_step_heads) has project_id and application_id as uuids after the switch
// (shared 0433 leaves them to it), so an agent hold compares the agent, as the
// function of shared 0315 did with the numbers.
const approvalLedgerHeldUUID = `CREATE FUNCTION elitea_runtime.approval_ledger_held(
    p_project uuid, p_execution text, p_actor bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    IF to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    IF to_regclass('elitea_runtime.run_step_heads') IS NOT NULL
       AND EXISTS (SELECT 1 FROM elitea_runtime.run_step_heads h WHERE h.run_id = p_execution) THEN
        RETURN EXISTS (
            SELECT 1
              FROM elitea_runtime.run_step_heads h
              JOIN elitea_runtime.legal_holds lh
                ON lh.released_at IS NULL
               AND (   (lh.scope = 'project' AND lh.project_guid IN (h.project_id, p_project))
                    OR (lh.scope = 'user' AND lh.user_guid = h.actor_user_id)
                    OR (lh.scope = 'agent' AND lh.project_guid = h.project_id AND lh.agent_guid = h.application_id))
             WHERE h.run_id = p_execution);
    END IF;
    RETURN EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds lh
         WHERE lh.released_at IS NULL
           AND (   (lh.scope = 'project' AND lh.project_guid = p_project)
                OR (lh.scope = 'user' AND p_actor IS NOT NULL AND lh.user_id = p_actor)));
END
$fn$`

const approvalLedgerDeletedUUID = `CREATE FUNCTION elitea_runtime.approval_ledger_project_deleted(p_project uuid)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    IF p_project IS NULL
       OR to_regclass('centry.project_deletions') IS NULL
       OR to_regclass('centry.project') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (SELECT 1 FROM centry.project_deletions d WHERE d.project_id = p_project)
       AND NOT EXISTS (SELECT 1 FROM centry.project p WHERE p.id = p_project);
END
$fn$`

// retypeApprovalLedgerFunctions replaces the two functions that still take a
// number. It does nothing when they take a uuid already.
func retypeApprovalLedgerFunctions(ctx context.Context, tx pgx.Tx) (bool, error) {
	var old bool
	if err := tx.QueryRow(ctx, `SELECT to_regprocedure($1) IS NOT NULL OR to_regprocedure($2) IS NOT NULL`,
		approvalLedgerHeldOld, approvalLedgerDeletedOld).Scan(&old); err != nil || !old {
		return false, err
	}
	for _, statement := range []string{
		`DROP FUNCTION IF EXISTS ` + approvalLedgerHeldOld,
		`DROP FUNCTION IF EXISTS ` + approvalLedgerDeletedOld,
		approvalLedgerHeldUUID,
		approvalLedgerDeletedUUID,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return false, fmt.Errorf("replace the functions of the approval ledger: %w", err)
		}
	}
	return true, nil
}
