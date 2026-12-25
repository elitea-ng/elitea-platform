package slots

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// EntityType is the audit entity of a staged entry.
const EntityType = "admin_plan_slot"

// Beginner starts a transaction: a pool.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// WriteAuditRows moves up to limit rows of the outbox (what the triggers of
// admin_plan_slots wrote) into the audit trail. The audit rows and the removal
// from the outbox are one transaction: an event that the audit trail did not
// store stays in the outbox for the next pass, and none is written twice. Two
// servers never take the same row. The rows carry the fingerprint and never the
// value: the outbox has no value to give.
func WriteAuditRows(ctx context.Context, pool Beginner, limit int) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, `
		SELECT e.id, e.event, e.plan_id, e.step_index, e.person_id, e.sealer, e.fingerprint, e.occurred_at,
		       COALESCE(p.client_id, ''), COALESCE(p.credential_kind, ''), COALESCE(p.tool, '')
		  FROM elitea_auth.admin_plan_slot_events AS e LEFT JOIN elitea_auth.admin_plans AS p ON p.id = e.plan_id
		 ORDER BY e.id LIMIT $1 FOR UPDATE OF e SKIP LOCKED`, limit)
	if err != nil {
		return 0, err
	}
	var taken []int64
	var events []audit.Event
	for rows.Next() {
		var (
			id                               int64
			person                           objectids.UserID
			what, plan, sealer, fingerprint  string
			client, credentialKind, planTool string
			step                             int
			at                               time.Time
		)
		if err := rows.Scan(&id, &what, &plan, &step, &person, &sealer, &fingerprint, &at, &client, &credentialKind, &planTool); err != nil {
			rows.Close()
			return 0, err
		}
		via := audit.ViaMCP
		if auth.CredentialKind(credentialKind) == auth.CredentialKindRun {
			via = audit.ViaAssistant
		}
		taken = append(taken, id)
		events = append(events, audit.Event{
			Timestamp: at.UTC(), EventType: audit.EventTypeAPI, UserGUID: audit.UserGUID(person),
			Action:     "Agent plan credential " + what,
			EntityType: EntityType, EntityName: fmt.Sprintf("step %d, %s, %s", step+1, sealer, fingerprint),
			Via: via, MCPClient: client, Tool: planTool, PlanID: plan,
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(events) == 0 {
		return 0, err
	}
	for _, event := range events {
		if err := audit.WriteInTx(ctx, tx, event); err != nil {
			return 0, fmt.Errorf("store the audit row of a staged credential: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM elitea_auth.admin_plan_slot_events WHERE id = ANY($1)`, taken); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(events), nil
}
