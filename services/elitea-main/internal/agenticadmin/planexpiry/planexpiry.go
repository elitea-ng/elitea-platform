// Package planexpiry closes the open plans of administration clients: of everybody
// when the surface is switched off, of one person when the person is suspended or
// removed (ADR-0064 section 11). It is a leaf package so that both the plan store
// and the end of a person (internal/adminaccess) can use it.
package planexpiry

import (
	"context"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// PersonSuspended is the outcome code of a plan closed by the end of its
// person (a suspension or a removal).
const PersonSuspended = "person_suspended"

// Execer is what ExpireOpenPlans needs of a connection or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ExpireOpen expires every plan that has not started to apply, and every
// applying plan whose lease ran out, and deletes their payloads. person limits it
// to the plans of one person; "" is every person's (what `enabled` turned off
// does, ADR-0064 section 11). A plan whose apply is running keeps its lease and
// stops at its next step, where the settings and the person are read again. An
// applying plan whose lease ran out and that has a receipt is closed as the apply
// would have closed it, `partially_applied` (with the unknown-outcome code when a
// step never finished), not as `expired`, which would say that nothing ran. The
// count is the plans closed.
//
// It lives here and not in the plan store so that the end of a person (a
// suspension, a deletion; adminaccess.RevokePersonAccess) can expire the person's
// plans in its own transaction without the plan store importing it back.
func ExpireOpen(ctx context.Context, q Execer, code, person string) (int64, error) {
	// The person is a uuid column: the argument is a uuid, or NULL for everybody.
	var only any
	if person != "" {
		only = person
	}
	tag, err := q.Exec(ctx, `
		WITH due AS (
		    SELECT p.id,
		           EXISTS (SELECT 1 FROM elitea_auth.admin_plan_receipts r WHERE r.plan_id = p.id AND r.status = 'started') AS unfinished,
		           EXISTS (SELECT 1 FROM elitea_auth.admin_plan_receipts r WHERE r.plan_id = p.id AND r.status = 'committed') AS committed
		      FROM elitea_auth.admin_plans p
		     WHERE (p.state IN ('pending_slots', 'ready') OR (p.state = 'applying' AND p.lease_until <= now()))
		       AND ($2::uuid IS NULL OR p.person_id = $2::uuid)
		       FOR UPDATE OF p
		), expired AS (
		    UPDATE elitea_auth.admin_plans p
		       SET state = CASE WHEN due.committed OR due.unfinished THEN 'partially_applied' ELSE 'expired' END,
		           outcome = CASE WHEN due.committed OR due.unfinished THEN 'partially_applied' ELSE 'expired' END,
		           outcome_code = CASE WHEN due.unfinished THEN '`+string(faults.AdminMcpPlanOutcomeUnknown)+`' ELSE $1 END,
		           closed_at = now(), lease_id = NULL, lease_until = NULL
		      FROM due WHERE p.id = due.id
		    RETURNING p.id
		)
		DELETE FROM elitea_auth.admin_plan_payloads d USING expired WHERE d.plan_id = expired.id`, code, only)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
