package repos

// The agent circuit breaker's durable half (ADR-0041 decision 2, #1498,
// shared 0213): the breaker's window of ended agent runs, the reads the
// main.agent_breaker routine evaluates, and the trip — a suspension of
// source breaker at agent scope, written with its security audit event in
// one transaction.
//
// Every read is bounded and indexed:
//
//   - IngestRuns ranges over execution_jobs_agent_settled (0213) for the
//     last few minutes, skips the runs already in the window by its primary
//     key, and reads the step records of each new run by run_steps_seq_key
//     (run_id, seq) and its failure event by execution_replay_cursor_idx.
//   - Observe reads one agent's window by agent_breaker_runs_agent and its
//     suspensions by execution_suspensions_project.
//   - SpendOverLimit ranges over idx_llm_request_logs_time for one hour of
//     attributed calls, joins each execution by its primary key and each
//     agent's registry record by its key. It runs only when a spend limit
//     can apply.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/breaker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runcaps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// BreakerNotificationEventType is the notification an agent's owners and
// the project admins get when the breaker stops the agent. The web client
// renders meta.message.
const BreakerNotificationEventType = notifications.EventTypeAgentBreakerTripped

// ActionBreakerTripped is the security audit action of a trip.
const ActionBreakerTripped = "agent.breaker.tripped"

// AgentBreaker implements breaker.Store.
type AgentBreaker struct {
	pool        *pgxpool.Pool
	appender    securityaudit.Appender
	suspensions *ExecutionSuspensionRepository
	// settleGrace is how long a settled run waits before IngestRuns copies
	// it (breaker.IngestSettleGrace).
	settleGrace time.Duration
	// readBlocked is set by each pass (breaker.BlockedReader): whether the
	// window reads the guardrail block of each run.
	readBlocked atomic.Bool
}

var (
	_ breaker.Store         = (*AgentBreaker)(nil)
	_ breaker.BlockedReader = (*AgentBreaker)(nil)
)

// ReadBlocked implements breaker.BlockedReader.
func (b *AgentBreaker) ReadBlocked(on bool) { b.readBlocked.Store(on) }

// NewAgentBreaker builds the store.
func NewAgentBreaker(pool *pgxpool.Pool, appender securityaudit.Appender) (*AgentBreaker, error) {
	if pool == nil || appender == nil {
		return nil, errors.New("agent breaker: a pool and an appender are required")
	}
	suspensions, err := NewExecutionSuspensionRepository(pool)
	if err != nil {
		return nil, err
	}
	return &AgentBreaker{pool: pool, appender: appender, suspensions: suspensions,
		settleGrace: breaker.IngestSettleGrace}, nil
}

// capRefusalText is the text of a tool call that the worker's run caps
// meter refused (cap_error in libs/rust/agent-runtime/src/run_caps.rs). The
// worker writes it in the step's summary error, after the error's component
// and category. The call did not run, or its result did not reach the model:
// the tool did not fail.
const capRefusalText = "the run reached a run cap an administrator set; the call does not run"

// The agent_breaker_runs.cap_reached column (shared 0213) reads, for the
// breaker, as "not a failure of the agent": a run cap stop or a platform
// refusal. Only the breaker reads it (the workforce scorecard counts caps
// from execution_jobs.cancel_reason), so the two causes share it and no
// migration is needed (#2152).
//
// platformRefusalIngestSQL and platformRefusalHeldSQL are true for a failure
// event (alias e) whose code is in breaker.NotAgentFailureCodes, which is
// parameter $5 of the ingest and $1 of the held-agents read.
const platformRefusalIngestSQL = `EXISTS (
               SELECT 1 FROM unnest($5::text[]) AS refused(code)
               WHERE position(convert_to('"code":"' || refused.code || '"', 'UTF8') IN e.event_bytes) > 0)`

const platformRefusalHeldSQL = `EXISTS (
               SELECT 1 FROM unnest($1::text[]) AS refused(code)
               WHERE position(convert_to('"code":"' || refused.code || '"', 'UTF8') IN e.event_bytes) > 0)`

// ingestRunsSQL copies into the window the application runs that ended
// between $1 seconds and $2 seconds ago and are not in the window yet. Each
// run is computed once ("fresh" is materialised before the step read, so a
// run already in the window costs one primary key probe and no step read).
// That is correct because nothing about a run changes after it settles: the
// worker reports step records (ReportRunSteps) and its failure frame under
// the run's live claim, and settlement ends the claim, so a later report is
// refused. The $2 grace covers a report that passed the claim check just
// before the settlement and commits just after it.
//
// Per run it records:
//
//   - cap_reached: a run cap stopped the run. Main's wall and spend caps
//     cancel the run with cancel_reason cap_reached. The worker's tool call,
//     model turn and records caps end it FAILED with the failure event code
//     CAP_REACHED (runtimeFailurePolicyForError).
//   - the longest streak of consecutive failures of one tool (by name and
//     toolkit) in the run's step records. A tool's streak counts its own
//     calls in order; a call of another tool between two failures does not
//     break it, a success of the same tool does. A call the run caps meter
//     refused ($3) is not a call of the tool, so it is not in the streak.
const ingestRunsSQL = `
WITH fresh AS MATERIALIZED (
    SELECT j.execution_id, j.generation, j.resource_project_id, j.projection_project_id, a.application_id,
           j.admitted_at, j.settled_at, j.state, j.cancel_reason
    FROM elitea_runtime.execution_jobs AS j
    JOIN elitea_runtime.agent_execution_jobs AS a
      ON a.execution_id = j.execution_id AND a.generation = j.generation
    WHERE j.capability_id = 'agent.execute.application.v1'
      AND j.settled_at IS NOT NULL
      AND j.settled_at > now() - make_interval(secs => $1::double precision)
      AND j.settled_at <= now() - make_interval(secs => $2::double precision)
      AND j.state IN ('SUCCEEDED', 'FAILED', 'CANCELLED')
      AND a.application_id IS NOT NULL
      AND j.resource_project_id <> '00000000-0000-0000-0000-000000000000'::uuid
      AND NOT EXISTS (
          SELECT 1 FROM elitea_runtime.agent_breaker_runs AS seen
          WHERE seen.execution_id = j.execution_id AND seen.generation = j.generation)
      -- An idle compaction run (shared 0230, issue 1610) is upkeep, not a
      -- run of the agent's: it neither trips nor dilutes the window. Its
      -- own marker (shared 0240) outlives the row, which CASCADE-deletes
      -- with the source's job (#1921).
      AND NOT j.idle_compaction
      AND NOT EXISTS (
          SELECT 1 FROM elitea_runtime.agent_idle_compactions AS idle
          WHERE idle.idle_execution_id = j.execution_id)
)
INSERT INTO elitea_runtime.agent_breaker_runs AS r
    (execution_id, generation, project_id, application_id, admitted_at, settled_at, state, cap_reached,
     tool_failure_streak, tool_failure_name)
SELECT f.execution_id, f.generation, f.resource_project_id, f.application_id, f.admitted_at, f.settled_at, f.state,
       COALESCE(f.cancel_reason = 'cap_reached', false)
       OR (f.state = 'FAILED' AND EXISTS (
           SELECT 1 FROM elitea_runtime.execution_replay_events AS e
           WHERE e.projection_project_id = f.projection_project_id
             AND e.execution_id = f.execution_id AND e.generation = f.generation
             AND e.event_type = 'execution.failed'
             AND position(convert_to('"code":"' || $4::text || '"', 'UTF8') IN e.event_bytes) > 0))
       -- A run the platform refused (invalid input, an unserved version or
       -- capability) is a fault of the release, not of the agent (#2152).
       OR (f.state = 'FAILED' AND EXISTS (
           SELECT 1 FROM elitea_runtime.execution_replay_events AS e
           WHERE e.projection_project_id = f.projection_project_id
             AND e.execution_id = f.execution_id AND e.generation = f.generation
             AND e.event_type = 'execution.failed'
             AND ` + platformRefusalIngestSQL + `)),
       COALESCE(streak.n, 0), COALESCE(left(streak.tool, 128), '')
FROM fresh AS f
LEFT JOIN LATERAL (
    SELECT steps.name AS tool, count(*)::integer AS n
    FROM (
        SELECT s.name, s.toolkit_id, s.seq,
               COALESCE(s.summary->>'status' = 'error', false) AS failed,
               row_number() OVER (PARTITION BY s.name, s.toolkit_id ORDER BY s.seq)
             - row_number() OVER (PARTITION BY s.name, s.toolkit_id, COALESCE(s.summary->>'status' = 'error', false)
                                  ORDER BY s.seq) AS grp
        FROM elitea_runtime.run_steps AS s
        WHERE s.run_id = f.execution_id AND s.kind = 'tool_call'
          AND strpos(COALESCE(s.summary->>'error', ''), $3::text) = 0
    ) AS steps
    WHERE steps.failed
    GROUP BY steps.name, steps.toolkit_id, steps.grp
    ORDER BY count(*) DESC, min(steps.seq)
    LIMIT 1
) AS streak ON TRUE
ON CONFLICT (execution_id, generation) DO NOTHING
RETURNING r.project_id, r.application_id`

// IngestRuns implements breaker.Store.
func (b *AgentBreaker) IngestRuns(ctx context.Context, lookback time.Duration) ([]breaker.AgentKey, error) {
	rows, err := b.pool.Query(ctx, ingestRunsSQL, lookback.Seconds(), b.settleGrace.Seconds(), capRefusalText, runcaps.Code,
		breaker.NotAgentFailureCodes)
	if err != nil {
		return nil, fmt.Errorf("agent breaker: copy the ended runs: %w", err)
	}
	defer rows.Close()
	seen := map[breaker.AgentKey]bool{}
	var out []breaker.AgentKey
	for rows.Next() {
		var key breaker.AgentKey
		if err := rows.Scan(&key.ProjectID, &key.ApplicationID); err != nil {
			return nil, fmt.Errorf("agent breaker: scan an ended run: %w", err)
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent breaker: copy the ended runs: %w", err)
	}
	return out, nil
}

// spendOverLimitSQL answers the agents whose spend in the last hour is over
// their own spend limit, with that spend. The spend is the model calls
// priced at the catalogue rate per row (as the run analytics price them) and
// the metered tool calls at the cost the gateway billed; a call made before
// the agent's last resume does not count. The limit is the tier default of
// the agent's tier ($1 low, $2 medium, $3 high, $4 critical; an agent with
// no registry record is low), tightened by the override's
// spend_per_hour_usd (breaker.Effective). 0 is no limit.
const spendOverLimitSQL = `
WITH calls AS (
    SELECT l.execution_id, l.occurred_at,
           ` + requestLogCostSQL + ` AS cost
    FROM gateway.llm_request_logs AS l
    LEFT JOIN gateway.gateway_models AS m
      ON m.provider = l.provider AND m.model_name = l.model AND l.operation <> 'tool'
    WHERE l.occurred_at > now() - interval '1 hour' AND l.execution_id IS NOT NULL
),
runs AS (
    SELECT DISTINCT ON (c.execution_id) c.execution_id, j.resource_project_id AS project_id,
           a.application_id, last.resumed_at
    FROM (SELECT DISTINCT execution_id FROM calls) AS c
    JOIN elitea_runtime.agent_execution_jobs AS a ON a.execution_id = c.execution_id
    JOIN elitea_runtime.execution_jobs AS j ON j.execution_id = a.execution_id AND j.generation = a.generation
    LEFT JOIN LATERAL (
        SELECT max(s.resumed_at) AS resumed_at FROM elitea_runtime.execution_suspensions AS s
        WHERE s.scope = 'agent' AND s.project_id = j.resource_project_id
          AND s.scope_key = a.application_id::text
    ) AS last ON TRUE
    WHERE a.application_id IS NOT NULL AND j.capability_id = 'agent.execute.application.v1'
    ORDER BY c.execution_id, a.generation
),
spend AS (
    SELECT r.project_id, r.application_id, sum(c.cost)::double precision AS usd
    FROM calls AS c
    JOIN runs AS r ON r.execution_id = c.execution_id
    WHERE r.resumed_at IS NULL OR c.occurred_at > r.resumed_at
    GROUP BY r.project_id, r.application_id
)
SELECT s.project_id, s.application_id, s.usd
FROM spend AS s
LEFT JOIN elitea_lifecycle.agent_registry AS g
  ON g.tenant_project_id = s.project_id AND g.application_id = s.application_id
CROSS JOIN LATERAL (
    SELECT CASE COALESCE(g.risk_tier, 'low')
               WHEN 'medium' THEN $2::double precision
               WHEN 'high' THEN $3::double precision
               WHEN 'critical' THEN $4::double precision
               ELSE $1::double precision
           END AS tier_usd,
           CASE WHEN jsonb_typeof(g.circuit_breaker->'spend_per_hour_usd') = 'number'
                THEN (g.circuit_breaker->>'spend_per_hour_usd')::double precision
                ELSE 0
           END AS override_usd
) AS lim
CROSS JOIN LATERAL (
    SELECT CASE WHEN lim.tier_usd > 0 AND lim.override_usd > 0 THEN least(lim.tier_usd, lim.override_usd)
                WHEN lim.tier_usd > 0 THEN lim.tier_usd
                ELSE greatest(lim.override_usd, 0)
           END AS usd
) AS effective
WHERE effective.usd > 0 AND s.usd > effective.usd`

// SpendOverLimit implements breaker.Store.
func (b *AgentBreaker) SpendOverLimit(ctx context.Context, tierLimits map[agentlifecycle.Tier]float64) (map[breaker.AgentKey]float64, error) {
	rows, err := b.pool.Query(ctx, spendOverLimitSQL,
		tierLimits[agentlifecycle.TierLow], tierLimits[agentlifecycle.TierMedium],
		tierLimits[agentlifecycle.TierHigh], tierLimits[agentlifecycle.TierCritical])
	if err != nil {
		return nil, fmt.Errorf("agent breaker: read the spend: %w", err)
	}
	defer rows.Close()
	out := map[breaker.AgentKey]float64{}
	for rows.Next() {
		var (
			key breaker.AgentKey
			usd float64
		)
		if err := rows.Scan(&key.ProjectID, &key.ApplicationID, &usd); err != nil {
			return nil, fmt.Errorf("agent breaker: scan the spend: %w", err)
		}
		out[key] = usd
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent breaker: read the spend: %w", err)
	}
	return out, nil
}

// AnySpendOverride implements breaker.Store.
func (b *AgentBreaker) AnySpendOverride(ctx context.Context) (bool, error) {
	var found bool
	err := b.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_lifecycle.agent_registry
               WHERE CASE WHEN jsonb_typeof(circuit_breaker->'spend_per_hour_usd') = 'number'
                          THEN (circuit_breaker->'spend_per_hour_usd')::numeric > 0
                          ELSE false END)`).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("agent breaker: read the spend overrides: %w", err)
	}
	return found, nil
}

// Observe implements breaker.Store.
func (b *AgentBreaker) Observe(ctx context.Context, key breaker.AgentKey, window int) (breaker.Observation, error) {
	return b.observe(ctx, key, window, false)
}

// ObserveWindow implements breaker.Store.
func (b *AgentBreaker) ObserveWindow(ctx context.Context, key breaker.AgentKey, window int) (breaker.Observation, error) {
	return b.observe(ctx, key, window, true)
}

func (b *AgentBreaker) observe(ctx context.Context, key breaker.AgentKey, window int, ignoreSuspension bool) (breaker.Observation, error) {
	observation := breaker.Observation{Key: key, Tier: agentlifecycle.TierLow, Outcomes: []string{}}
	agentRefText := key.ApplicationID.String()
	var (
		active    *bool
		resumedAt *time.Time
	)
	if err := b.pool.QueryRow(ctx, `
SELECT bool_or(resumed_at IS NULL), max(resumed_at)
FROM elitea_runtime.execution_suspensions
WHERE scope = 'agent' AND project_id = $1 AND scope_key = $2`, key.ProjectID, agentRefText).Scan(&active, &resumedAt); err != nil {
		return observation, fmt.Errorf("agent breaker: read the agent's suspensions: %w", err)
	}
	observation.Suspended = active != nil && *active
	if observation.Suspended && !ignoreSuspension {
		return observation, nil
	}

	var (
		tier     string
		override []byte
	)
	err := b.pool.QueryRow(ctx, `
SELECT risk_tier, circuit_breaker FROM elitea_lifecycle.agent_registry
WHERE tenant_project_id = $1 AND application_id = $2`, key.ProjectID, key.ApplicationID).Scan(&tier, &override)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// No registry record yet: tier low, no override.
	case err != nil:
		return observation, fmt.Errorf("agent breaker: read the agent's registry record: %w", err)
	default:
		if parsed := agentlifecycle.Tier(tier); parsed.Valid() {
			observation.Tier = parsed
		}
		// A stored override that no longer parses is ignored: the tier
		// default still applies, and the registry edit refuses it.
		if parsed, err := breaker.ParseOverride(override); err == nil {
			observation.Override = parsed
		}
	}

	if window > 0 {
		query, args := windowRunsUnblockedSQL, []any{key.ProjectID, key.ApplicationID, resumedAt, window}
		if b.readBlocked.Load() {
			query, args = windowRunsSQL, append(args, guardrailoutcome.Blocked)
		}
		rows, err := b.pool.Query(ctx, query, args...)
		if err != nil {
			return observation, fmt.Errorf("agent breaker: read the agent's window: %w", err)
		}
		type windowRun struct {
			State   string
			Blocked bool
		}
		runs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[windowRun])
		if err != nil {
			return observation, fmt.Errorf("agent breaker: read the agent's window: %w", err)
		}
		observation.Blocked = make([]bool, 0, len(runs))
		for _, run := range runs {
			observation.Outcomes = append(observation.Outcomes, run.State)
			observation.Blocked = append(observation.Blocked, run.Blocked)
		}
	}

	err = b.pool.QueryRow(ctx, `
SELECT count(*) OVER (), tool_failure_streak, tool_failure_name, execution_id
FROM elitea_runtime.agent_breaker_runs
WHERE project_id = $1 AND application_id = $2
  AND settled_at > now() - interval '1 hour'
  AND admitted_at > COALESCE($3::timestamptz, '-infinity'::timestamptz)
ORDER BY tool_failure_streak DESC, settled_at DESC
LIMIT 1`, key.ProjectID, key.ApplicationID, resumedAt).Scan(
		&observation.RunsLastHour, &observation.ToolStreak, &observation.ToolName, &observation.ToolExecutionID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return observation, fmt.Errorf("agent breaker: read the agent's last hour: %w", err)
	}
	return observation, nil
}

// windowRunsSQL reads one agent's window: its latest ended runs (newest
// first, at most $4) that started after its last resume ($3), without
// cancelled runs and runs a run cap stopped, and for each whether a
// guardrail blocked it (ADR-0058 E3.10): at least one verdict of its
// execution with the outcome $5 (blocked). One probe per run of
// idx_guardrail_verdicts_execution (execution_id, occurred_at), the window's
// executions only; EXISTS counts a run with several blocked verdicts once,
// and a flagged, warned, masked or error_closed verdict is not a block.
const windowRunsSQL = `
SELECT r.state,
       EXISTS (SELECT 1 FROM gateway.guardrail_verdicts AS v
               WHERE v.execution_id = r.execution_id AND v.outcome = $5) AS blocked
FROM elitea_runtime.agent_breaker_runs AS r
WHERE r.project_id = $1 AND r.application_id = $2 AND r.state <> 'CANCELLED' AND NOT r.cap_reached
  AND r.admitted_at > COALESCE($3::timestamptz, '-infinity'::timestamptz)
ORDER BY r.settled_at DESC
LIMIT $4`

// windowRunsUnblockedSQL is windowRunsSQL without the verdict probe, for a
// pass in which no tier sets guardrail_block_rate: every run reads as not
// blocked.
const windowRunsUnblockedSQL = `
SELECT r.state, false AS blocked
FROM elitea_runtime.agent_breaker_runs AS r
WHERE r.project_id = $1 AND r.application_id = $2 AND r.state <> 'CANCELLED' AND NOT r.cap_reached
  AND r.admitted_at > COALESCE($3::timestamptz, '-infinity'::timestamptz)
ORDER BY r.settled_at DESC
LIMIT $4`

// Trip implements breaker.Store: the suspension (which cancels the agent's
// runs in flight, behind the admission fence) and the
// ai.elitea.security.v1.agent.breaker event commit together or not at all.
func (b *AgentBreaker) Trip(ctx context.Context, trip breaker.Trip) (safety.Suspension, error) {
	tx, err := b.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return safety.Suspension{}, fmt.Errorf("agent breaker: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	created, err := b.suspensions.CreateSuspensionTx(ctx, tx, safety.NewSuspension{
		Target: safety.Target{Scope: safety.ScopeAgent, ProjectID: trip.Key.ProjectID, ApplicationID: trip.Key.ApplicationID},
		Reason: trip.Reason(), ActorID: objectids.UserID{}, Source: safety.SourceBreaker,
		ResumeRequires: trip.ResumeRequires, Detail: trip.Detail(),
	})
	if err != nil {
		return safety.Suspension{}, err
	}
	event := securityaudit.SecurityEvent{
		Type: securityaudit.TypeAgentBreaker, Action: ActionBreakerTripped,
		Reasons: trip.AuditReasons(created.ID), PrincipalRef: "system:agent_breaker",
		ResourceType: "agent", ResourceID: trip.Key.ApplicationID.String(),
		ExecutionID: trip.ExecutionID,
	}.InProject(uuid.UUID(trip.Key.ProjectID))
	if name, ok := trip.Detail()["tool_name"].(string); ok {
		event.ToolName = name
	}
	if err := b.appender.Append(ctx, tx, event); err != nil {
		return safety.Suspension{}, fmt.Errorf("agent breaker: append the audit event: %w", err)
	}
	// A suspension that got there first is already
	// *safety.AlreadySuspendedError from CreateSuspensionTx (ON CONFLICT DO
	// NOTHING), so a commit error is only a commit error.
	if err := tx.Commit(ctx); err != nil {
		return safety.Suspension{}, fmt.Errorf("agent breaker: commit: %w", err)
	}
	return created, nil
}

// NotifyTrip implements breaker.Store: one notification to each owner of
// the agent (its registry owners, else its author) and each admin of the
// project. The uuid names the suspension and the person, so a retried pass
// never repeats one.
func (b *AgentBreaker) NotifyTrip(ctx context.Context, trip breaker.Trip, suspension safety.Suspension) (int, error) {
	recipients := map[objectids.UserID]bool{}
	var order []objectids.UserID
	add := func(id objectids.UserID) {
		if id.Valid() && !recipients[id] {
			recipients[id] = true
			order = append(order, id)
		}
	}
	var business, technical *objectids.UserID
	err := b.pool.QueryRow(ctx, `
SELECT business_owner_id, technical_owner_id FROM elitea_lifecycle.agent_registry
WHERE tenant_project_id = $1 AND application_id = $2`, trip.Key.ProjectID, trip.Key.ApplicationID).Scan(&business, &technical)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("agent breaker: read the agent's owners: %w", err)
	}
	if business != nil {
		add(*business)
	}
	if technical != nil {
		add(*technical)
	}
	name := ""
	if schema, err := tenantSchema(trip.Key.ProjectID.String()); err == nil {
		var owner *objectids.UserID
		var appName *string
		// owner_id of an agent names its project, not a person: the author is the
		// author of its first version.
		if err := b.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT (SELECT v.author_id FROM %[1]s.application_versions v WHERE v.application_id = a.id ORDER BY v.created_at, v.id LIMIT 1), a.name
FROM %[1]s.applications a WHERE a.id = $1`, schema),
			trip.Key.ApplicationID).Scan(&owner, &appName); err == nil {
			if len(order) == 0 && owner != nil {
				add(*owner)
			}
			if appName != nil {
				name = *appName
			}
		}
	}
	if admins, err := projectAdminIDs(ctx, b.pool, trip.Key.ProjectID); err == nil {
		for _, id := range admins {
			add(id)
		}
	}
	if name == "" {
		name = "#" + trip.Key.ApplicationID.String()
	}
	message := fmt.Sprintf("The circuit breaker stopped agent %q. %s Who can resume it: %s.",
		name, trip.Reason(), resumeWords(trip.ResumeRequires))
	sent := 0
	var firstErr error
	for _, recipient := range order {
		meta := map[string]any{
			"message": message, "project_id": trip.Key.ProjectID, "application_id": trip.Key.ApplicationID,
			"suspension_id": suspension.ID, "rule": string(trip.Rule),
		}
		key := fmt.Sprintf("breaker-%s-%s", suspension.ID, recipient)
		if err := insertReviewNotification(ctx, b.pool, key, trip.Key.ProjectID, recipient, BreakerNotificationEventType, meta); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		sent++
	}
	return sent, firstErr
}

func resumeWords(requires safety.ResumeRequirement) string {
	switch requires {
	case safety.ResumeGovernanceRole:
		return "a platform administrator"
	case safety.ResumeTwoPerson:
		return "two different platform administrators"
	}
	return "a project or platform administrator"
}

// projectAdminIDs reads the project's admins, by the role rule chat
// authority applies (conversation_activity.go). An absent role projection
// has no admins.
func projectAdminIDs(ctx context.Context, pool *pgxpool.Pool, projectID objectids.ProjectID) ([]objectids.UserID, error) {
	var present bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.auth_core__project_user_role') IS NOT NULL
		AND to_regclass('public.auth_core__project_role') IS NOT NULL`).Scan(&present); err != nil || !present {
		return nil, err
	}
	rows, err := pool.Query(ctx, `SELECT DISTINCT assignment.user_id
		FROM public.auth_core__project_user_role assignment
		JOIN public.auth_core__project_role role ON role.id = assignment.role_id AND role.project_id = assignment.project_id
		WHERE assignment.project_id = $1 AND lower(role.name) IN ('admin', 'super_admin')`, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[objectids.UserID])
}

// Prune implements breaker.Store.
func (b *AgentBreaker) Prune(ctx context.Context, retention time.Duration) (int64, error) {
	tag, err := b.pool.Exec(ctx, `
DELETE FROM elitea_runtime.agent_breaker_runs
WHERE settled_at < now() - make_interval(secs => $1::double precision)`, retention.Seconds())
	if err != nil {
		return 0, fmt.Errorf("agent breaker: prune the window: %w", err)
	}
	return tag.RowsAffected(), nil
}

// checkBreakerOverride parses a posted circuit breaker override and refuses
// one that loosens the tier default (422 circuit_breaker_override_loosens)
// against the circuit_breaker section as stored now. It answers the
// override's stored form.
func checkBreakerOverride(ctx context.Context, pool *pgxpool.Pool, tier agentlifecycle.Tier, raw []byte) ([]byte, error) {
	override, err := breaker.ParseOverride(raw)
	if err != nil {
		return nil, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
			"circuit_breaker must be an object of error_rate_percent, error_rate_window_runs, spend_per_hour_usd, "+
				"tool_failure_streak and runs_per_hour: "+err.Error())
	}
	// Read on the pool, not the edit's transaction: a database without the
	// config table must not abort the edit.
	values, err := platformconfig.Load(ctx, pool, platformconfig.SectionCircuitBreaker)
	if err != nil && !platformconfig.UndefinedTable(err) {
		return nil, fmt.Errorf("agent lifecycle: read the circuit_breaker section: %w", err)
	}
	settings := breaker.SettingsFromValues(values)
	var loose *breaker.LooseningError
	if err := breaker.CheckOverride(settings.Tier(tier).Rules, override); errors.As(err, &loose) {
		fields := make([]any, 0, len(loose.Fields))
		for _, field := range loose.Fields {
			fields = append(fields, field)
		}
		return nil, agentlifecycle.RefuseWith(agentlifecycle.BreakerOverrideLoosensCode,
			"A circuit breaker override can only tighten the default of the agent's tier ("+string(tier)+").",
			map[string]any{"fields": fields})
	}
	return override.Encode(), nil
}

// jsonEqual compares two stored JSON objects by value.
func jsonEqual(a, b []byte) bool {
	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return string(a) == string(b)
	}
	encodedLeft, _ := json.Marshal(left)
	encodedRight, _ := json.Marshal(right)
	return string(encodedLeft) == string(encodedRight)
}

// breakerOverrideReasons are the reason codes of an override change: each
// set limit as "<field>:<value>", or "cleared".
func breakerOverrideReasons(raw []byte) []string {
	override, err := breaker.ParseOverride(raw)
	if err != nil || override.Empty() {
		return []string{"cleared"}
	}
	var reasons []string
	addInt := func(name string, value *int) {
		if value != nil {
			reasons = append(reasons, name+":"+strconv.Itoa(*value))
		}
	}
	addInt("error_rate_percent", override.ErrorRatePercent)
	addInt("error_rate_window_runs", override.ErrorRateWindowRuns)
	if override.SpendPerHourUSD != nil {
		reasons = append(reasons, "spend_per_hour_usd:"+strconv.FormatFloat(*override.SpendPerHourUSD, 'f', -1, 64))
	}
	addInt("tool_failure_streak", override.ToolFailureStreak)
	addInt("runs_per_hour", override.RunsPerHour)
	return reasons
}

// recoverableTripsSQL marks, in the window of each agent a breaker error_rate
// suspension holds, the FAILED runs the platform refused, and answers the
// suspensions. It reads only the held agents' window rows (a handful, each
// by agent_breaker_runs_agent), never the whole window.
const recoverableTripsSQL = `
WITH held AS (
    SELECT s.id, s.seq, s.project_id, s.scope_key::uuid AS application_id, COALESCE(s.detail->>'rule', '') AS rule
    FROM elitea_runtime.execution_suspensions AS s
    WHERE s.scope = 'agent' AND s.source = 'breaker' AND s.resumed_at IS NULL
      AND s.resume_requires <> 'two_person'
      AND s.detail->>'rule' = 'error_rate'
),
marked AS (
    UPDATE elitea_runtime.agent_breaker_runs AS r
    SET cap_reached = true
    FROM held AS h
    WHERE r.project_id = h.project_id AND r.application_id = h.application_id
      AND r.state = 'FAILED' AND NOT r.cap_reached
      AND EXISTS (
          SELECT 1
          FROM elitea_runtime.execution_jobs AS j
          JOIN elitea_runtime.execution_replay_events AS e
            ON e.projection_project_id = j.projection_project_id
           AND e.execution_id = j.execution_id AND e.generation = j.generation
          WHERE j.execution_id = r.execution_id AND j.generation = r.generation
            AND e.event_type = 'execution.failed'
            AND ` + platformRefusalHeldSQL + `)
)
SELECT id, project_id, application_id, rule FROM held ORDER BY seq`

// RecoverableTrips implements breaker.Store.
func (b *AgentBreaker) RecoverableTrips(ctx context.Context) ([]breaker.HeldAgent, error) {
	rows, err := b.pool.Query(ctx, recoverableTripsSQL, breaker.NotAgentFailureCodes)
	if err != nil {
		return nil, fmt.Errorf("agent breaker: read the held agents: %w", err)
	}
	defer rows.Close()
	var out []breaker.HeldAgent
	for rows.Next() {
		var (
			held breaker.HeldAgent
			rule string
		)
		if err := rows.Scan(&held.SuspensionID, &held.Key.ProjectID, &held.Key.ApplicationID, &rule); err != nil {
			return nil, fmt.Errorf("agent breaker: scan a held agent: %w", err)
		}
		held.Rule = breaker.Rule(rule)
		out = append(out, held)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent breaker: read the held agents: %w", err)
	}
	return out, nil
}

// Resume implements breaker.Store: the system (actor 0) lifts a breaker
// suspension.
func (b *AgentBreaker) Resume(ctx context.Context, suspensionID objectids.ObjectID, reason string) error {
	_, err := b.suspensions.ResumeSuspension(ctx, safety.ResumeRecord{ID: suspensionID, ResumedBy: objectids.UserID{}, Reason: reason})
	if errors.Is(err, safety.ErrNotActive) {
		return nil // an administrator resumed it first
	}
	return err
}
