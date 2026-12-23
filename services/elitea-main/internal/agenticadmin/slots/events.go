package slots

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// EntityType is the audit entity of a staged entry.
const EntityType = "admin_plan_slot"

// Beginner starts a transaction: a pool.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// checkedRecorder is a recorder that says whether it accepted a row
// (audit.PostgresRecorder).
type checkedRecorder interface {
	RecordChecked(ctx context.Context, event audit.Event) error
}

// ErrNoRecorder is an outbox that has nowhere to go.
var ErrNoRecorder = errors.New("slots: no audit recorder")

// WriteAuditRows turns up to limit rows of the outbox (what the triggers of
// admin_plan_slots wrote) into audit rows, and removes the ones the recorder
// accepted. Two servers never take the same row. The rows carry the fingerprint
// and never the value: the outbox has no value to give.
func WriteAuditRows(ctx context.Context, pool Beginner, recorder audit.Recorder, limit int) (int, error) {
	if recorder == nil {
		return 0, ErrNoRecorder
	}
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
			id, person                       int64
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
			Timestamp: at.UTC(), EventType: audit.EventTypeAPI, UserID: audit.ID(person),
			Action:     "Agent plan credential " + what,
			EntityType: EntityType, EntityName: fmt.Sprintf("step %d, %s, %s", step+1, sealer, fingerprint),
			Via: via, MCPClient: client, Tool: planTool, PlanID: plan,
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(events) == 0 {
		return 0, err
	}
	accepted := taken[:0]
	for i, event := range events {
		if checked, ok := recorder.(checkedRecorder); ok {
			if err := checked.RecordChecked(ctx, event); err != nil {
				// The queue is full: the rest waits for the next pass.
				break
			}
		} else {
			recorder.Record(ctx, event)
		}
		accepted = append(accepted, taken[i])
	}
	if _, err := tx.Exec(ctx, `DELETE FROM elitea_auth.admin_plan_slot_events WHERE id = ANY($1)`, accepted); err != nil {
		return 0, err
	}
	return len(accepted), tx.Commit(ctx)
}
