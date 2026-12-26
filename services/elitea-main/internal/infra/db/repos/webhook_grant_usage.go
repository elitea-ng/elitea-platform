package repos

// The counters of a webhook grant (ADR-0069 decision 14, issue 4588).
//
// Three limits hold a grant: runs started per hour, uses of the named tools per
// day, and spend per day. The first two are counters of
// inbound_webhook_grant_usage, and each increment is ONE conditional statement
// in the database, so two deliveries that arrive together cannot both pass the
// last place. The third is read from the chains of the grant that started today.
//
// A run is counted when the delivery is admitted (AdmitRun). A use is counted
// when the ledger row of the approval is written (RecordUse), in the same
// transaction as the row: one use, one row, one count.
//
// WHAT THIS PROMISES. The worker asks Main before each call of a granted tool
// (UseGrantedCall), and Main counts the use in the same transaction as the
// answer, so a call that the limit refuses is not made. Two things stay
// approximate: a use counts when the call is ALLOWED, before it runs, so a
// call that is allowed and then not made (another call of the same batch asks a
// person, the target is refused, a breaker is open) has used a place; and the
// spend of a run that is going comes from the request log, which lags a
// request by the time the gateway needs to write it.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runbrief"
)

// The limits that stop a grant for a period.
const (
	GrantLimitRunsPerHour = "runs_per_hour"
	GrantLimitUsesPerDay  = "uses_per_day"
	GrantLimitSpendPerDay = "spend_per_day"
)

const (
	grantUsagePeriodHour   = "hour"
	grantUsagePeriodDay    = "day"
	grantMaxLimitRowsInDay = 366
)

// GrantRunAdmission is the answer to "may this run carry the grant".
type GrantRunAdmission struct {
	// Allowed is true when the run may carry the grant.
	Allowed bool
	// Limit names the limit that stopped it when Allowed is false.
	Limit string
	// NotifyOwner is true for the one delivery per period that finds the limit
	// first: the owner is told once.
	NotifyOwner bool
	// HourStart is the hour whose counter this run took a place in; UndoRun
	// gives the place back with it.
	HourStart time.Time
	// SpendLeftUSD is what the day's spend limit leaves; 0 when the grant has
	// no spend limit.
	SpendLeftUSD float64
}

func usagePeriodStarts(now time.Time) (hour, day time.Time) {
	now = now.UTC()
	return now.Truncate(time.Hour), now.Truncate(24 * time.Hour)
}

// AdmitRun decides whether one run may carry the grant, and counts it. The
// order is: the uses of the day, the spend of the day, then the hour counter
// (the only one this call increments), so a run that is stopped by another
// limit does not use a place of the hour.
func (s *WebhookGrantStore) AdmitRun(
	ctx context.Context, projectID objectids.ProjectID, grant WebhookGrant,
) (GrantRunAdmission, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return GrantRunAdmission{}, err
	}
	hourStart, dayStart := usagePeriodStarts(s.now())
	var admission GrantRunAdmission
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var uses int
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT COALESCE((SELECT uses FROM %s.inbound_webhook_grant_usage
                  WHERE grant_id = $1 AND period = 'day' AND period_start = $2), 0)`, schema),
			grant.ID, dayStart).Scan(&uses); err != nil {
			return err
		}
		if uses >= grant.MaxUsesPerDay {
			return stopForPeriod(ctx, tx, schema, grant.ID, grantUsagePeriodDay, dayStart, GrantLimitUsesPerDay, &admission)
		}
		if grant.MaxSpendPerDay > 0 {
			var spent float64
			if err := tx.QueryRow(ctx, webhookGrantSpendSQL, grant.ID.String(), dayStart).Scan(&spent); err != nil {
				return err
			}
			if spent >= grant.MaxSpendPerDay {
				return stopForPeriod(ctx, tx, schema, grant.ID, grantUsagePeriodDay, dayStart, GrantLimitSpendPerDay, &admission)
			}
			admission.SpendLeftUSD = grant.MaxSpendPerDay - spent
		}
		var runs int
		err := tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.inbound_webhook_grant_usage AS usage (grant_id, period, period_start, runs)
VALUES ($1, 'hour', $2, 1)
ON CONFLICT (grant_id, period, period_start) DO UPDATE SET runs = usage.runs + 1
 WHERE usage.runs < $3
RETURNING runs`, schema), grant.ID, hourStart, grant.MaxRunsPerHour).Scan(&runs)
		if errors.Is(err, pgx.ErrNoRows) {
			return stopForPeriod(ctx, tx, schema, grant.ID, grantUsagePeriodHour, hourStart, GrantLimitRunsPerHour, &admission)
		}
		if err != nil {
			return err
		}
		admission.Allowed = true
		admission.HourStart = hourStart
		return nil
	})
	if grantTableAbsent(err) {
		return GrantRunAdmission{}, ErrWebhookGrantNotFound
	}
	return admission, err
}

// UndoRun gives back the place of an hour that AdmitRun took, for a run that
// did not start (the start failed, or started without the grant). Without it a
// sender that retries a failed delivery would be counted twice. It never goes
// below zero.
func (s *WebhookGrantStore) UndoRun(
	ctx context.Context, projectID objectids.ProjectID, grantID uuid.UUID, hourStart time.Time,
) error {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhook_grant_usage SET runs = GREATEST(runs - 1, 0)
 WHERE grant_id = $1 AND period = 'hour' AND period_start = $2`, schema), grantID, hourStart)
	if grantTableAbsent(err) {
		return nil
	}
	return err
}

// stopForPeriod records that the limit stopped the grant for the period, and
// whether this call is the first to say so (the owner is told once).
func stopForPeriod(
	ctx context.Context, tx pgx.Tx, schema string, grantID uuid.UUID, period string, start time.Time, limit string,
	admission *GrantRunAdmission,
) error {
	var flipped bool
	err := tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.inbound_webhook_grant_usage AS usage (grant_id, period, period_start, limit_notified)
VALUES ($1, $2, $3, true)
ON CONFLICT (grant_id, period, period_start) DO UPDATE SET limit_notified = true
 WHERE usage.limit_notified = false
RETURNING true`, schema), grantID, period, start).Scan(&flipped)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	admission.Allowed, admission.Limit, admission.NotifyOwner = false, limit, flipped
	return nil
}

// recordWebhookGrantUse counts one use of a named tool for the day, in the
// transaction that writes its ledger row. It returns true when the day's limit
// is now reached: the caller stops the runs that carry the grant.
func recordWebhookGrantUse(
	ctx context.Context, executor sqlExecutor, projectID objectids.ProjectID, grantID string, now time.Time,
) (bool, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return false, err
	}
	_, dayStart := usagePeriodStarts(now)
	var uses, limit int
	err = executor.QueryRow(ctx, fmt.Sprintf(`
WITH counted AS (
    INSERT INTO %[1]s.inbound_webhook_grant_usage AS usage (grant_id, period, period_start, uses)
    SELECT id, 'day', $2, 1 FROM %[1]s.inbound_webhook_grants WHERE id = $1::uuid
    ON CONFLICT (grant_id, period, period_start) DO UPDATE SET uses = usage.uses + 1
    RETURNING uses
)
SELECT counted.uses, grants.max_uses_per_day
  FROM counted, %[1]s.inbound_webhook_grants AS grants WHERE grants.id = $1::uuid`, schema),
		grantID, dayStart).Scan(&uses, &limit)
	if err != nil {
		return false, err
	}
	return uses >= limit, nil
}

// DailyUse is the number of uses of one grant on one finished day.
type DailyUse struct {
	GrantID   uuid.UUID
	WebhookID uuid.UUID
	OwnerID   objectids.UserID
	Day       time.Time
	Uses      int
}

// TakeDailyUses returns the finished days that have uses and have not been told
// to the owner, and marks them told, in one statement.
func (s *WebhookGrantStore) TakeDailyUses(ctx context.Context, projectID objectids.ProjectID) ([]DailyUse, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return nil, err
	}
	_, today := usagePeriodStarts(s.now())
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
WITH taken AS (
    UPDATE %[1]s.inbound_webhook_grant_usage SET count_notified = true
     WHERE period = 'day' AND period_start < $1 AND uses > 0 AND NOT count_notified
    RETURNING grant_id, period_start, uses
)
SELECT taken.grant_id, grants.binding_id, grants.owner_id, taken.period_start, taken.uses
  FROM taken JOIN %[1]s.inbound_webhook_grants AS grants ON grants.id = taken.grant_id
 ORDER BY taken.period_start LIMIT %[2]d`, schema, grantMaxLimitRowsInDay), today)
	if grantTableAbsent(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailyUse
	for rows.Next() {
		var use DailyUse
		if err := rows.Scan(&use.GrantID, &use.WebhookID, &use.OwnerID, &use.Day, &use.Uses); err != nil {
			return nil, err
		}
		out = append(out, use)
	}
	return out, rows.Err()
}

// stopWebhookGrantRunsSQL cancels the running jobs of every open chain that
// started under one of the grants (the webhook_grant_id on the chain's grant).
// The worker learns of it at its next lease renewal, as for every other stop.
const stopWebhookGrantRunsSQL = `
UPDATE elitea_runtime.execution_jobs AS job
   SET desired_state = 'CANCELLED'
  FROM elitea_runtime.run_chain_links AS link
  JOIN elitea_runtime.run_chains AS chain ON chain.root_execution_id = link.root_execution_id
 WHERE job.execution_id = link.execution_id
   AND chain.end_state IS NULL
   AND chain.grant_json ? 'webhook_grant_id'
   AND chain.grant_json ->> 'webhook_grant_id' = ANY($1::text[])
   AND job.desired_state = 'RUNNING'
   AND job.state IN ('PENDING', 'DISPATCHED', 'CLAIMED', 'RUNNING', 'SETTLING')`

// StopWebhookGrantRuns cancels the running jobs of the chains that carry any of
// the grants. It returns how many jobs it cancelled.
func StopWebhookGrantRuns(ctx context.Context, pool interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}, grantIDs []string,
) (int64, error) {
	if len(grantIDs) == 0 {
		return 0, nil
	}
	tag, err := pool.Exec(ctx, stopWebhookGrantRunsSQL, grantIDs)
	if err != nil {
		if undefinedTable(err) {
			return 0, nil
		}
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// webhookGrantSpendSQL is the spend of the day of the runs of one grant:
// $1 the grant id, $2 the start of the day. A chain stores its spend when it
// settles or continues, so a run that is going has spent more than its row
// says. The spend counted for each chain is the greater of the stored figure
// and the request log of its executions now, priced the way the chain prices
// them (requestLogCostSQL), so the day's limit sees a running run at once. The
// log lags a request by the time the gateway needs to write it.
const webhookGrantSpendSQL = `
SELECT COALESCE(sum(GREATEST(r.spend_usd, COALESCE(live.usd, 0))), 0)::float8
  FROM elitea_runtime.run_chains AS r
  LEFT JOIN LATERAL (
        SELECT sum(` + requestLogCostSQL + `) AS usd
          FROM elitea_runtime.run_chain_links AS k
          JOIN gateway.llm_request_logs AS l
            ON l.project_id = r.project_id
           AND l.execution_id = ANY (ARRAY[k.execution_id,
                                           '` + runbrief.AttributionBriefPrefix + `' || k.execution_id,
                                           '` + runbrief.AttributionCheckPrefix + `' || k.execution_id])
          LEFT JOIN gateway.gateway_models AS m
            ON m.provider = l.provider AND m.model_name = l.model
         WHERE k.root_execution_id = r.root_execution_id AND r.end_state IS NULL
       ) AS live ON true
 WHERE r.grant_json ? 'webhook_grant_id' AND r.grant_json ->> 'webhook_grant_id' = $1 AND r.created_at >= $2`
