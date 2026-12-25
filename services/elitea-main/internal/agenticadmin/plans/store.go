package plans

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// querier is what the store needs of a pool or of a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// The advisory lock keys. A transaction lock is held to the end of its
// transaction and shared by every server of the deployment, so a count and the
// insert that follows it cannot be interleaved with another's.
const (
	lockCreate = "elitea.admin_plans.create"
	lockApply  = "elitea.admin_plans.apply"
)

const planColumns = `p.id, p.person_id, p.client_id, p.token_id, p.scopes, p.credential_kind, p.tool, p.state, p.level,
	p.console_only, p.summary, p.steps, p.redacted_diff, p.fingerprints, p.standing_hash, p.grant_hash,
	p.created_at, p.expires_at, p.closed_at, COALESCE(p.outcome, ''), COALESCE(p.outcome_code, ''), p.result,
	p.lease_id::text, COALESCE(p.lease_until > now(), false), p.apply_attempts, p.expires_at <= now()`

func newPlanID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "pl_" + hex.EncodeToString(raw[:]), nil
}

// scanPlan reads one row of planColumns.
func scanPlan(row pgx.Row) (Plan, error) {
	var (
		plan                      Plan
		state, level, outcome     string
		steps, diff, fingerprints []byte
		result                    []byte
		lease                     *string
		leaseLive                 bool
	)
	err := row.Scan(&plan.ID, &plan.PersonID, &plan.ClientID, &plan.TokenID, &plan.Scopes, &plan.CredentialKind, &plan.Tool,
		&state, &level, &plan.ConsoleOnly, &plan.Summary, &steps, &diff, &fingerprints, &plan.StandingHash, &plan.GrantHash,
		&plan.CreatedAt, &plan.ExpiresAt, &plan.ClosedAt, &outcome, &plan.OutcomeCode, &result, &lease, &leaseLive, &plan.applyAttempts, &plan.due)
	if err != nil {
		return Plan{}, err
	}
	plan.State, plan.Level, plan.Outcome = State(state), Level(level), State(outcome)
	if err := json.Unmarshal(steps, &plan.Steps); err != nil {
		return Plan{}, fmt.Errorf("read the steps of plan %s: %w", plan.ID, err)
	}
	plan.Diff = diff
	if err := json.Unmarshal(fingerprints, &plan.Fingerprints); err != nil {
		return Plan{}, fmt.Errorf("read the fingerprints of plan %s: %w", plan.ID, err)
	}
	if len(result) > 0 {
		plan.Result = &Result{}
		if err := json.Unmarshal(result, plan.Result); err != nil {
			return Plan{}, fmt.Errorf("read the result of plan %s: %w", plan.ID, err)
		}
	}
	if lease != nil {
		plan.leaseID, plan.leaseLive = *lease, leaseLive
	}
	return plan, nil
}

// load reads a plan of a person, with its receipts. A plan of another person
// is no plan.
func load(ctx context.Context, q querier, id string, person objectids.UserID) (Plan, error) {
	plan, err := scanPlan(q.QueryRow(ctx,
		`SELECT `+planColumns+` FROM elitea_auth.admin_plans AS p WHERE p.id = $1 AND p.person_id = $2`, id, person))
	if errors.Is(err, pgx.ErrNoRows) {
		return Plan{}, ErrNotFound
	}
	if err != nil {
		return Plan{}, err
	}
	plan.Receipts, err = receipts(ctx, q, plan.ID)
	return plan, err
}

func receipts(ctx context.Context, q querier, id string) ([]Receipt, error) {
	rows, err := q.Query(ctx, `
		SELECT step_index, status, created_id, audit_ref, error_code, started_at, finished_at
		  FROM elitea_auth.admin_plan_receipts WHERE plan_id = $1 ORDER BY step_index`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Receipt
	for rows.Next() {
		var r Receipt
		if err := rows.Scan(&r.Step, &r.Status, &r.ID, &r.AuditRef, &r.ErrorCode, &r.StartedAt, &r.FinishedAt); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// payload is the open plan's inputs, read under the lease.
type payload struct {
	Index            int             `json:"index"`
	Params           json.RawMessage `json:"params"`
	StateHash        string          `json:"state_hash"`
	DependsOnEarlier bool            `json:"depends_on_earlier,omitempty"`
}

func loadPayload(ctx context.Context, q querier, id string) ([]payload, error) {
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT steps FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, id).Scan(&raw); err != nil {
		return nil, err
	}
	var steps []payload
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, fmt.Errorf("read the payload of plan %s: %w", id, err)
	}
	return steps, nil
}

// closeDue closes the plans that ran out of time or were left half way, and
// deletes their payloads in the same statement: an `applying` plan whose lease
// ended StuckAfter ago and that no apply took over is closed as it stands.
// At most limit plans: a caller never waits for a backlog.
const closeDueSQL = `
WITH due AS (
    SELECT p.id,
           (p.state = 'applying') AS was_applying,
           EXISTS (SELECT 1 FROM elitea_auth.admin_plan_receipts r WHERE r.plan_id = p.id) AS has_receipts,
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
           outcome_code = CASE WHEN NOT due.was_applying THEN '` + CodePlanExpired + `'
                               WHEN due.unfinished THEN 'admin_mcp.plan_outcome_unknown'
                               ELSE '` + CodeApplyInterrupted + `' END,
           closed_at = now(), lease_id = NULL, lease_until = NULL
      FROM due WHERE p.id = due.id
    RETURNING p.id
)
DELETE FROM elitea_auth.admin_plan_payloads d USING closed WHERE d.plan_id = closed.id`

// CloseDue closes up to limit plans that ran out of time, and deletes their
// payloads. It is cheap when there are none.
func CloseDue(ctx context.Context, q querier, limit int) (int64, error) {
	tag, err := q.Exec(ctx, closeDueSQL, limit, StuckAfter.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ExpireOpen expires every plan that has not started to apply, and every
// applying plan whose lease ran out, and deletes their payloads: what
// `enabled` turned off does to the plans (ADR-0064 section 11). A plan whose
// apply is running keeps its lease and stops at its next step, where the
// settings are read again. An applying plan whose lease ran out and that has a
// receipt is closed as the apply would have closed it, `partially_applied`
// (with the unknown-outcome code when a step never finished), not as `expired`,
// which would say that nothing ran. The count is the plans closed.
func ExpireOpen(ctx context.Context, q querier, code string) (int64, error) {
	tag, err := q.Exec(ctx, `
		WITH due AS (
		    SELECT p.id,
		           EXISTS (SELECT 1 FROM elitea_auth.admin_plan_receipts r WHERE r.plan_id = p.id AND r.status = 'started') AS unfinished,
		           EXISTS (SELECT 1 FROM elitea_auth.admin_plan_receipts r WHERE r.plan_id = p.id AND r.status = 'committed') AS committed
		      FROM elitea_auth.admin_plans p
		     WHERE p.state IN ('pending_slots', 'ready') OR (p.state = 'applying' AND p.lease_until <= now())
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
		DELETE FROM elitea_auth.admin_plan_payloads d USING expired WHERE d.plan_id = expired.id`, code)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func lockTx(ctx context.Context, tx pgx.Tx, name string, parts ...any) error {
	key := name
	for _, part := range parts {
		key += fmt.Sprintf("/%v", part)
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
	return err
}

// retryAfter is how long until the slot that the limit-th most recent time
// frees: its time plus an hour, less now.
func retryAfter(at time.Time, now time.Time) time.Duration {
	wait := at.Add(time.Hour).Sub(now)
	if wait < time.Second {
		return time.Second
	}
	return wait
}
