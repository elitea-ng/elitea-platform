package auditretention

// The records of administration plans (ADR-0064 section 5, "Plan retention";
// story M1.1, issue 3820).
//
// A plan made through the admin MCP endpoint leaves a redacted record in
// elitea_auth.admin_plans. Its audit rows (centry.audit_events.plan_id) name
// it. The record is kept as long as any audit row names it, so that an auditor
// who finds a row can read what the plan was; it is removed only together with
// the last of those rows, never before. A person under a legal hold keeps the
// records of their plans.
//
// The sweep does two things, each in bounded batches (the first on every pass,
// the second only while the audit rows have a retention window):
//
//  1. It closes the plans that ran out of time and were never looked at again,
//     and deletes their payloads. A payload (the input of a step) must not
//     outlive its plan, and elitea-main closes a plan lazily, when somebody
//     touches it or at the next plan made; this is the guarantee for the plan
//     nobody touches.
//  2. It deletes the closed records that are older than the audit cutoff, that
//     no audit row names and that no active user legal hold covers.
//
// A failure of this sweep is logged and never the pass's outcome: the audit
// sweep it follows did its work.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The outcome codes the closing writes. They are the words elitea-main's plan
// store writes (internal/agenticadmin/plans), and a test in that package reads
// the same strings from the table.
const (
	planExpiredCode   = "plan_expired"
	planInterrupted   = "apply_interrupted"
	planUnknownCode   = "admin_mcp.plan_outcome_unknown"
	planStuckAfterSec = 1800.0
)

// PlanStats is what one plan pass did.
type PlanStats struct {
	// Closed counts the plans closed (their payloads deleted).
	Closed int64
	// Deleted counts the records removed.
	Deleted int64
}

const planTablesSQL = `
SELECT to_regclass('elitea_auth.admin_plans') IS NOT NULL,
       to_regclass('elitea_auth.admin_plan_payloads') IS NOT NULL,
       EXISTS (SELECT 1 FROM information_schema.columns
                WHERE table_schema = 'centry' AND table_name = 'audit_events' AND column_name = 'plan_id'),
       to_regclass('elitea_runtime.legal_holds') IS NOT NULL,
       EXISTS (SELECT 1 FROM pg_index i WHERE i.indexrelid = to_regclass('centry.audit_events_plan_id_idx') AND i.indisvalid)`

// planCloseDueSQL is the closing of plans that ran out of time, as
// elitea-main's plans.CloseDue does it: an open plan past its time is expired,
// an applying plan whose lease ended long ago is closed as it stands, and the
// payloads go in the same statement.
const planCloseDueSQL = `
WITH due AS (
    SELECT p.id,
           (p.state = 'applying') AS was_applying,
           EXISTS (SELECT 1 FROM elitea_auth.admin_plan_receipts r WHERE r.plan_id = p.id AND r.status = 'started') AS unfinished,
           EXISTS (SELECT 1 FROM elitea_auth.admin_plan_receipts r WHERE r.plan_id = p.id AND r.status = 'committed') AS committed
      FROM elitea_auth.admin_plans p
     WHERE (p.state IN ('pending_slots', 'ready') AND p.expires_at <= now())
        OR (p.state = 'applying' AND p.lease_until <= now() - make_interval(secs => $2))
     ORDER BY p.expires_at
     LIMIT $1
       FOR UPDATE OF p SKIP LOCKED
), closed AS (
    UPDATE elitea_auth.admin_plans p
       SET state = CASE WHEN NOT due.was_applying THEN 'expired'
                        WHEN due.committed OR due.unfinished THEN 'partially_applied' ELSE 'failed' END,
           outcome = CASE WHEN NOT due.was_applying THEN 'expired'
                          WHEN due.committed OR due.unfinished THEN 'partially_applied' ELSE 'failed' END,
           outcome_code = CASE WHEN NOT due.was_applying THEN '` + planExpiredCode + `'
                               WHEN due.unfinished THEN '` + planUnknownCode + `'
                               ELSE '` + planInterrupted + `' END,
           closed_at = now(), lease_id = NULL, lease_until = NULL
      FROM due WHERE p.id = due.id
    RETURNING p.id
), payloads AS (
    DELETE FROM elitea_auth.admin_plan_payloads d USING closed WHERE d.plan_id = closed.id
)
SELECT count(*) FROM closed`

// The record delete is built from three constant parts: the closed records
// older than the cutoff, the audit rows that name them, and the legal holds.
// A part is left out only when the table or column it reads does not exist, in
// which case nothing can name or hold a record.
const (
	planDeleteHead = `
WITH gone AS (
    SELECT p.id FROM elitea_auth.admin_plans p
     WHERE p.closed_at IS NOT NULL AND p.closed_at < $1`
	planDeleteAudit = `
       AND NOT EXISTS (SELECT 1 FROM centry.audit_events a WHERE a.plan_id = p.id)`
	planDeleteHold = `
       AND NOT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds h
                        WHERE h.scope = 'user' AND h.user_guid = p.person_id AND h.released_at IS NULL)`
	planDeleteTail = `
     ORDER BY p.closed_at
     LIMIT $2
       FOR UPDATE OF p SKIP LOCKED
)
DELETE FROM elitea_auth.admin_plans p USING gone WHERE p.id = gone.id`
)

type planSchema struct{ records, payloads, auditColumn, holds, auditIndex bool }

func (s *Sweeper) planSchema(ctx context.Context) (planSchema, error) {
	var sc planSchema
	if err := s.store.QueryRow(ctx, planTablesSQL).Scan(&sc.records, &sc.payloads, &sc.auditColumn, &sc.holds, &sc.auditIndex); err != nil {
		return sc, fmt.Errorf("check the plan tables: %w", err)
	}
	return sc, nil
}

// ClosePlans closes the plans that ran out of time and deletes their payloads.
// It runs on every pass whatever the audit retention policy says: a policy that
// keeps audit rows forever must not keep the inputs of a plan forever.
func (s *Sweeper) ClosePlans(ctx context.Context) (int64, error) {
	sc, err := s.planSchema(ctx)
	if err != nil || !sc.records || !sc.payloads {
		return 0, err
	}
	var total int64
	for range s.cfg.MaxBatchesPerPass {
		var closed int64
		err := s.store.QueryRow(ctx, planCloseDueSQL, s.cfg.BatchSize, planStuckAfterSec).Scan(&closed)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return total, fmt.Errorf("close the plans that ran out of time: %w", err)
		}
		total += closed
		if closed < int64(s.cfg.BatchSize) {
			break
		}
	}
	return total, nil
}

// DeletePlanRecords removes the closed records older than cutoff that no audit
// row names and no legal hold covers. cutoff is the audit retention cutoff of
// the same pass.
func (s *Sweeper) DeletePlanRecords(ctx context.Context, cutoff time.Time) (int64, error) {
	sc, err := s.planSchema(ctx)
	if err != nil || !sc.records {
		return 0, err
	}
	if sc.auditColumn && !sc.auditIndex {
		// Without the index each record would cost a scan of the audit table, and
		// deleting without the check would leave audit rows that name nothing.
		// Keeping the records is the safe side; the migration says how to build it.
		s.logger.Warn("auditretention: plan records are kept: centry.audit_events has no valid plan_id index; " +
			"build it with CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_plan_id_idx ON centry.audit_events (plan_id) WHERE plan_id IS NOT NULL")
		return 0, nil
	}
	statement := planDeleteHead
	if sc.auditColumn {
		statement += planDeleteAudit
	}
	if sc.holds {
		statement += planDeleteHold
	}
	statement += planDeleteTail
	var total int64
	for range s.cfg.MaxBatchesPerPass {
		tag, err := s.store.Exec(ctx, statement, cutoff, s.cfg.BatchSize)
		if err != nil {
			return total, fmt.Errorf("delete the plan records: %w", err)
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < int64(s.cfg.BatchSize) {
			break
		}
	}
	return total, nil
}

// SweepPlanRecords is ClosePlans and DeletePlanRecords in order.
func (s *Sweeper) SweepPlanRecords(ctx context.Context, cutoff time.Time) (PlanStats, error) {
	closed, err := s.ClosePlans(ctx)
	stats := PlanStats{Closed: closed}
	if err != nil {
		return stats, err
	}
	stats.Deleted, err = s.DeletePlanRecords(ctx, cutoff)
	return stats, err
}
