package breaker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
)

// RoutineID is the routines registry row of the breaker pass.
const RoutineID = "main.agent_breaker"

// DefaultSchedule runs the pass every minute (ADR-0041 decision 2).
const DefaultSchedule = "1m"

// The store's windows.
const (
	// IngestLookback is how far back each pass looks for ended runs that
	// are not in the breaker's window yet. Passes overlap, so a run whose
	// settlement committed late, or a pass that failed, does not lose a run.
	// A run already in the window is not read again.
	IngestLookback = 10 * time.Minute
	// IngestSettleGrace is how long a run waits after it settled before a
	// pass copies it: a step report that passed the claim check just before
	// the settlement commits in this time. After it, nothing about the run
	// changes, so the pass computes each run once.
	IngestSettleGrace = 30 * time.Second
	// Retention is how long the breaker's window keeps a run.
	Retention = 7 * 24 * time.Hour
)

// Store is the durable half (repos.AgentBreaker).
type Store interface {
	// IngestRuns copies the agent runs that ended within lookback, and are
	// not in the window yet, into the window and answers the agents it
	// touched. A run stopped at a run cap is marked: it is not a failure.
	IngestRuns(ctx context.Context, lookback time.Duration) ([]AgentKey, error)
	// SpendOverLimit answers the agents whose spend in the last hour
	// (counted from the later of an hour ago and the agent's last resume)
	// is over their own spend limit, with that spend. An agent's limit is
	// tierLimits[its tier] tightened by its override (Effective); 0 is no
	// limit. One read for all agents.
	SpendOverLimit(ctx context.Context, tierLimits map[agentlifecycle.Tier]float64) (map[AgentKey]float64, error)
	// AnySpendOverride reports whether any agent's override sets a spend
	// limit. The pass asks only when no tier sets one.
	AnySpendOverride(ctx context.Context) (bool, error)
	// Observe reads one agent: tier, override, suspension, its latest
	// window ended runs, and the hourly figures.
	Observe(ctx context.Context, key AgentKey, window int) (Observation, error)
	// Trip writes the breaker suspension (which cancels the agent's runs in
	// flight) and its security audit event in one transaction. It answers
	// *safety.AlreadySuspendedError when a suspension got there first.
	Trip(ctx context.Context, trip Trip) (safety.Suspension, error)
	// NotifyTrip tells the agent's owners and the project admins. Best
	// effort: it answers how many were notified.
	NotifyTrip(ctx context.Context, trip Trip, suspension safety.Suspension) (int, error)
	// Prune deletes window rows older than retention.
	Prune(ctx context.Context, retention time.Duration) (int64, error)
	// RecoverableTrips re-reads the failure of every FAILED run in the
	// window of an agent a breaker error_rate suspension holds, marks the
	// ones the platform refused (NotAgentFailureCodes) as not the agent's,
	// and answers those suspensions (a two_person one is left to people).
	RecoverableTrips(ctx context.Context) ([]HeldAgent, error)
	// ObserveWindow is Observe that ignores the agent's active suspension:
	// what the window says now.
	ObserveWindow(ctx context.Context, key AgentKey, window int) (Observation, error)
	// Resume lifts a breaker suspension the pass itself found unjustified.
	Resume(ctx context.Context, suspensionID objectids.ObjectID, reason string) error
}

// BlockedReader is a Store that reads each window run's guardrail block
// only when told to. Each pass tells it whether any tier sets
// guardrail_block_rate, so an install that leaves the rule off reads no
// guardrail verdicts, and a failing verdict read cannot stop the other
// rules.
type BlockedReader interface {
	ReadBlocked(on bool)
}

// HeldAgent is an agent a breaker error_rate suspension holds.
type HeldAgent struct {
	Key          AgentKey
	SuspensionID objectids.ObjectID
	// Rule is the rule of the suspension's detail. The recovery lifts only
	// an error_rate suspension: any other rule (a guardrail_block_rate trip
	// is a platform refusal by design, and its cause a person's decision)
	// waits for an administrator.
	Rule Rule
}

// NotAgentFailureCodes are the failure codes of a run the platform refused
// before the agent did anything: its input, the contract version or a
// capability the worker did not have. Such a failure is a fault of a
// release, not of the agent, so the error rate leaves it out (like a run
// cap stop). Issue 2152: agents created before a release tripped on the
// refusals that the release itself caused.
var NotAgentFailureCodes = []string{
	"INVALID_INPUT", "INCOMPATIBLE_VERSION", "UNSUPPORTED_CAPABILITY", "EXECUTION_INPUT_LIMIT",
	"APPLICATION_COMPOSITION_INVALID",
}

// RecoveryReason is the resume reason of an automatic recovery.
const RecoveryReason = "Resumed automatically: the failures that tripped the breaker were refusals by the platform, not failures of the agent."

// Summary counts what one pass did.
type Summary struct {
	Enabled   bool
	Ingested  int
	Evaluated int
	Tripped   int
	Storm     bool
	Notified  int
	Pruned    int64
	Recovered int
	Errors    int
}

func (s Summary) String() string {
	return fmt.Sprintf("enabled=%t agents=%d evaluated=%d tripped=%d recovered=%d storm=%t notified=%d pruned=%d errors=%d",
		s.Enabled, s.Ingested, s.Evaluated, s.Tripped, s.Recovered, s.Storm, s.Notified, s.Pruned, s.Errors)
}

// Pass is the breaker routine's work.
type Pass struct {
	Store    Store
	Settings func(context.Context) (Settings, error)
	// Notify is told every suspension a pass wrote (the kill switch gate's
	// invalidation, local and over NATS).
	Notify  func(suspensionID objectids.ObjectID)
	Metrics *Metrics
	Logger  *slog.Logger
}

// Run runs one pass.
func (p *Pass) Run(ctx context.Context) (Summary, error) {
	summary, err := p.run(ctx)
	if err != nil {
		p.Metrics.AddPassFailure()
	}
	return summary, err
}

func (p *Pass) run(ctx context.Context) (Summary, error) {
	var summary Summary
	if p.Store == nil || p.Settings == nil {
		return summary, errors.New("breaker: the store and the settings reader are required")
	}
	logger := p.Logger
	if logger == nil {
		logger = slog.Default()
	}
	settings, err := p.Settings(ctx)
	if err != nil {
		return summary, fmt.Errorf("breaker: read the circuit_breaker section: %w", err)
	}
	summary.Enabled = settings.Enabled
	if !settings.Enabled {
		return summary, nil
	}
	if reader, ok := p.Store.(BlockedReader); ok {
		reader.ReadBlocked(settings.GuardrailBlockRateOn())
	}

	candidates := map[AgentKey]bool{}
	touched, err := p.Store.IngestRuns(ctx, IngestLookback)
	if err != nil {
		return summary, fmt.Errorf("breaker: copy the ended runs: %w", err)
	}
	for _, key := range touched {
		candidates[key] = true
	}
	summary.Ingested = len(touched)

	// Only the agents over their own spend limit are candidates by spend:
	// an agent that spends under its limit is not read.
	spend := map[AgentKey]float64{}
	tierLimits, tierSpend := spendLimits(settings)
	readSpend := tierSpend
	if !tierSpend {
		if readSpend, err = p.Store.AnySpendOverride(ctx); err != nil {
			return summary, fmt.Errorf("breaker: read the spend overrides: %w", err)
		}
	}
	if readSpend {
		spend, err = p.Store.SpendOverLimit(ctx, tierLimits)
		if err != nil {
			return summary, fmt.Errorf("breaker: read the spend of the last hour: %w", err)
		}
		for key := range spend {
			candidates[key] = true
		}
	}

	window := settings.Tier(agentlifecycle.TierLow).Rules.ErrorRateWindowRuns
	var trips []Trip
	for key := range candidates {
		observation, err := p.Store.Observe(ctx, key, window)
		if err != nil {
			summary.Errors++
			logger.WarnContext(ctx, "breaker: read an agent", "project_id", key.ProjectID,
				"application_id", key.ApplicationID, "err", err)
			continue
		}
		observation.SpendLastHourUSD = spend[key]
		summary.Evaluated++
		if trip, ok := Evaluate(settings, observation); ok {
			trips = append(trips, trip)
		}
	}

	// The storm limit: when more agents would trip on a rule a failing
	// dependency can cause than the limit allows, trip none of them.
	sensitive := 0
	for _, trip := range trips {
		if trip.Rule.dependencySensitive() {
			sensitive++
		}
	}
	if settings.StormLimit > 0 && sensitive > settings.StormLimit {
		summary.Storm = true
		p.Metrics.AddStorm()
		logger.WarnContext(ctx, "breaker: storm, no agent tripped on error_rate, tool_failure_streak or guardrail_block_rate",
			"would_trip", sensitive, "storm_limit", settings.StormLimit)
		kept := trips[:0]
		for _, trip := range trips {
			if !trip.Rule.dependencySensitive() {
				kept = append(kept, trip)
			}
		}
		trips = kept
	}

	for _, trip := range trips {
		suspension, err := p.Store.Trip(ctx, trip)
		var already *safety.AlreadySuspendedError
		if errors.As(err, &already) {
			continue
		}
		if err != nil {
			summary.Errors++
			logger.ErrorContext(ctx, "breaker: write the suspension", "project_id", trip.Key.ProjectID,
				"application_id", trip.Key.ApplicationID, "rule", trip.Rule, "err", err)
			continue
		}
		summary.Tripped++
		p.Metrics.AddTrip(trip.Rule)
		if p.Notify != nil {
			p.Notify(suspension.ID)
		}
		logger.WarnContext(ctx, "breaker: agent suspended", "project_id", trip.Key.ProjectID,
			"application_id", trip.Key.ApplicationID, "rule", trip.Rule, "observed", trip.Observed,
			"threshold", trip.Threshold, "suspension_id", suspension.ID, "cancelled_runs", suspension.CancelledRuns)
		notified, err := p.Store.NotifyTrip(ctx, trip, suspension)
		summary.Notified += notified
		if err != nil {
			summary.Errors++
			logger.WarnContext(ctx, "breaker: notify the owners", "suspension_id", suspension.ID, "err", err)
		}
	}

	p.recover(ctx, settings, logger, &summary)

	pruned, err := p.Store.Prune(ctx, Retention)
	if err != nil {
		summary.Errors++
		logger.WarnContext(ctx, "breaker: prune the window", "err", err)
	}
	summary.Pruned = pruned
	if summary.Errors > 0 {
		return summary, fmt.Errorf("breaker: %d errors in the pass", summary.Errors)
	}
	return summary, nil
}

// spendLimits answers each tier's spend limit, and whether any tier has
// one.
func spendLimits(settings Settings) (map[agentlifecycle.Tier]float64, bool) {
	limits, any := map[agentlifecycle.Tier]float64{}, false
	for _, tier := range agentlifecycle.Tiers {
		usd := settings.Tier(tier).Rules.SpendPerHourUSD
		limits[tier] = usd
		any = any || usd > 0
	}
	return limits, any
}

// recover lifts the error_rate suspension of an agent whose window, once the
// platform's own refusals are left out, no longer trips (issue 2152). An
// agent that still trips on any rule stays suspended for an administrator.
func (p *Pass) recover(ctx context.Context, settings Settings, logger *slog.Logger, summary *Summary) {
	held, err := p.Store.RecoverableTrips(ctx)
	if err != nil {
		summary.Errors++
		logger.WarnContext(ctx, "breaker: read the suspensions that may be unjustified", "err", err)
		return
	}
	window := settings.Tier(agentlifecycle.TierLow).Rules.ErrorRateWindowRuns
	for _, agent := range held {
		// RecoverableTrips answers error_rate stops only (its SQL filters
		// on the rule, as before E3.10); this guard keeps a store that
		// answered more, or a stop with no rule, from being lifted.
		if agent.Rule != RuleErrorRate {
			continue
		}
		observation, err := p.Store.ObserveWindow(ctx, agent.Key, window)
		if err != nil {
			summary.Errors++
			logger.WarnContext(ctx, "breaker: read a suspended agent", "project_id", agent.Key.ProjectID,
				"application_id", agent.Key.ApplicationID, "err", err)
			continue
		}
		observation.Suspended = false
		if _, trips := Evaluate(settings, observation); trips {
			continue
		}
		if err := p.Store.Resume(ctx, agent.SuspensionID, RecoveryReason); err != nil {
			summary.Errors++
			logger.WarnContext(ctx, "breaker: resume an agent", "suspension_id", agent.SuspensionID, "err", err)
			continue
		}
		summary.Recovered++
		if p.Notify != nil {
			p.Notify(agent.SuspensionID)
		}
		logger.InfoContext(ctx, "breaker: agent resumed, its failures were platform refusals",
			"project_id", agent.Key.ProjectID, "application_id", agent.Key.ApplicationID, "suspension_id", agent.SuspensionID)
	}
}
