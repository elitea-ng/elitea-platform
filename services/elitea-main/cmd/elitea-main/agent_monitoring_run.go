package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	v2agentmonitoring "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentmonitoring"
	v2evaluation "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	predictapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/releasegate"
)

// monitoringRoutineID is the routine that starts the monitoring runs that are
// due (ADR-0040 Amendment 1, A1.8), registered like main.release_gate so that
// an administrator can pause it on the Schedules page.
const monitoringRoutineID = "main.agent_monitoring"

// monitoringJudge is the Judge over the model gateway: an ordinary gateway
// call for the watched project, as the actor of the run, so the call counts
// against that project's budget, shows in the gateway request log and meets
// the input guardrails. No model is named: the project's default model is
// resolved by the completer, and the consent page names it.
type monitoringJudge struct {
	completer predictapi.Completer
	// maxTokens, timeout and attribution are the judge's own when zero. The
	// analysis writes more than a score, so it sets them.
	maxTokens   int
	timeout     time.Duration
	attribution string
}

const (
	monitoringJudgeTimeout   = 90 * time.Second
	monitoringJudgeMaxTokens = 800
)

// Complete implements agentmonitoring.Judge. A call without a billing target
// is refused: a judge call nobody pays for is never made.
func (j monitoringJudge) Complete(ctx context.Context, prompt string) (string, error) {
	billing, ok := agentmonitoring.BillingFrom(ctx)
	if !ok {
		return "", errors.New("agent monitoring: a judge call needs a project and an actor to charge")
	}
	timeout, maxTokens, attribution := monitoringJudgeTimeout, monitoringJudgeMaxTokens, "monitoring:judge"
	if j.timeout > 0 {
		timeout = j.timeout
	}
	if j.maxTokens > 0 {
		maxTokens = j.maxTokens
	}
	if j.attribution != "" {
		attribution = j.attribution
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	temperature := 0.0
	out, err := j.completer.Complete(ctx, predictapi.CompletionRequest{
		ProjectID:     billing.ProjectID.String(),
		UserID:        billing.Actor.String(),
		Messages:      []predictapi.Message{{Role: "user", Content: prompt}},
		Temperature:   &temperature,
		MaxTokens:     &maxTokens,
		AttributionID: attribution,
	})
	var status *predictapi.GatewayStatusError
	switch {
	case errors.As(err, &status) && status.GuardrailBlocked():
		return "", agentmonitoring.ErrGuardrailBlocked
	case errors.As(err, &status) && status.BudgetRefused():
		return "", agentmonitoring.ErrBudgetExhausted
	}
	return out, err
}

// monitoringPlanner resolves what a run of an agent needs from the existing
// stores: its default version, the dimensions of its release-gate suites with
// their targets, else the platform dimensions with a default target.
type monitoringPlanner struct {
	suites     *repos.ScheduledEvaluations
	dimensions v2evaluation.Repository
	runs       *repos.MonitoringRunStore
}

func (p monitoringPlanner) LastRun(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, mode string) (*agentmonitoring.LastRun, error) {
	return p.runs.LastRun(ctx, projectID, applicationID, mode)
}

func (p monitoringPlanner) Plan(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (agentmonitoring.Plan, error) {
	versions, err := p.suites.DefaultVersions(ctx, projectID, []objectids.ApplicationID{applicationID})
	if err != nil {
		return agentmonitoring.Plan{}, err
	}
	version, ok := versions[applicationID]
	if !ok {
		return agentmonitoring.Plan{}, agentmonitoring.ErrNoPlan
	}
	suites, err := p.suites.ListSuites(ctx, projectID, applicationID)
	if err != nil {
		return agentmonitoring.Plan{}, err
	}
	all, err := p.dimensions.List(ctx, projectID.String(), v2evaluation.ListFilter{IncludePlatform: true})
	if err != nil {
		return agentmonitoring.Plan{}, err
	}
	byID := make(map[string]v2evaluation.Dimension, len(all))
	for _, dimension := range all {
		byID[dimension.ID] = dimension
	}
	var dimensions []agentmonitoring.RunDimension
	seen := map[string]bool{}
	for _, suite := range suites {
		for _, criterion := range suite.Criteria {
			dimension, found := byID[criterion.DimensionID]
			if !found || seen[dimension.ID] || criterion.Kind != releasegate.CriterionThreshold || criterion.MinScore == nil {
				continue
			}
			if run, usable := monitoringDimension(dimension, *criterion.MinScore); usable {
				seen[dimension.ID] = true
				dimensions = append(dimensions, run)
			}
		}
	}
	if len(dimensions) == 0 {
		for _, dimension := range all {
			if dimension.Tier != v2evaluation.TierPlatform || dimension.DefaultTarget == nil {
				continue
			}
			if run, usable := monitoringDimension(dimension, normalizedTarget(dimension, *dimension.DefaultTarget)); usable {
				dimensions = append(dimensions, run)
			}
		}
	}
	if len(dimensions) == 0 {
		return agentmonitoring.Plan{}, agentmonitoring.ErrNoPlan
	}
	return agentmonitoring.Plan{VersionID: version.ID, Dimensions: dimensions}, nil
}

// normalizedTarget moves a dimension's default target from its own scale onto
// the 0 to 100 scale the suites' criteria and the judge use.
func normalizedTarget(dimension v2evaluation.Dimension, target float64) float64 {
	if dimension.ScaleMax <= dimension.ScaleMin {
		return target
	}
	return (target - dimension.ScaleMin) / (dimension.ScaleMax - dimension.ScaleMin) * 100
}

// monitoringDimension turns a library dimension and its target (0 to 100) into
// what the judge scores. Only a dimension a model can score from the text of a
// turn is usable: a higher-is-better dimension of the AI engine on a numeric
// scale.
func monitoringDimension(dimension v2evaluation.Dimension, target float64) (agentmonitoring.RunDimension, bool) {
	id, ok := objectids.Param[objectids.ObjectID](dimension.ID)
	if !ok || dimension.Polarity != v2evaluation.PolarityHigherBetter || dimension.ScaleMax <= dimension.ScaleMin {
		return agentmonitoring.RunDimension{}, false
	}
	ai := false
	for _, engine := range dimension.AllowedEngines {
		ai = ai || engine == v2evaluation.EngineAI
	}
	if !ai {
		return agentmonitoring.RunDimension{}, false
	}
	return agentmonitoring.RunDimension{
		Dimension: agentmonitoring.Dimension{ID: id, Name: dimension.Name, Rubric: dimension.Description},
		Target:    min(max(target, 0), 100),
	}, true
}

// monitoringActorCheck resolves again that the user may start evaluation runs
// and manage monitoring in the project: a person who lost either neither
// starts a run nor is billed for one (A1.8).
func monitoringActorCheck(permissions auth.PermissionResolver) agentmonitoring.ActorCheck {
	return func(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) (bool, error) {
		if !userID.Valid() {
			return false, nil
		}
		id := userID.String()
		resolution, err := permissions.ResolvePermissions(ctx, auth.User{ID: id, UserID: id},
			auth.PermissionModeDefault, projectID.String())
		if errors.Is(err, auth.ErrPermissionDenied) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		need := map[string]bool{v2evaluation.PermissionRunCreate: true, v2agentmonitoring.PermissionManage: true}
		for _, permission := range resolution.Permissions {
			delete(need, permission)
		}
		return len(need) == 0, nil
	}
}

// startAgentMonitoring composes the runner and the scheduler and starts the
// routine main.agent_monitoring: every hour by default, at least every 5
// minutes, one replica at a time, paused in maintenance. It returns the
// scheduler for the run-now route, or nil when a requirement is missing (no
// pool, no gateway, no permissions): then nothing runs and no route starts a
// run. The platform switch and the project's consent are read on every start.
func startAgentMonitoring(
	ctx context.Context,
	pool *pgxpool.Pool,
	completer predictapi.Completer,
	permissions auth.PermissionResolver,
	dimensions v2evaluation.Repository,
	live monitoringLiveDeps,
	logger *slog.Logger,
) (*agentmonitoring.Scheduler, error) {
	if pool == nil || completer == nil || permissions == nil || dimensions == nil {
		return nil, nil
	}
	watch, err := repos.NewMonitoringWatch(pool)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring runs: %w", err)
	}
	runs, err := repos.NewMonitoringRunStore(pool, watch)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring runs: %w", err)
	}
	evidence, err := repos.NewMonitoringEvidence(pool)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring runs: %w", err)
	}
	gate, err := agentmonitoring.NewGate(agentmonitoring.NewPlatformStore(pool), watch)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring runs: %w", err)
	}
	actorCheck := monitoringActorCheck(permissions)
	runner, err := agentmonitoring.NewRunner(gate, runs, monitoringJudge{completer: completer}, evidence, actorCheck)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring runs: %w", err)
	}
	suites, err := repos.NewScheduledEvaluations(pool)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring runs: %w", err)
	}
	planner := monitoringPlanner{suites: suites, dimensions: dimensions, runs: runs}
	scheduler, err := agentmonitoring.NewScheduler(gate, watch, planner, runner, actorCheck, watch.HiddenAgents, runs.SetReason, logger)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring runs: %w", err)
	}
	// The Live path needs the evaluation plane. Without it a Live agent, and a
	// Hybrid agent that cannot read history, is Not Evaluated with
	// no_live_source: it says so and starts nothing.
	if live.datasets != nil && live.starter != nil && live.runs != nil {
		liveRunner, err := agentmonitoring.NewLiveRunner(gate, runs, monitoringEvaluations{
			suites: suites, runStore: runs, datasets: live.datasets, starter: live.starter, runs: live.runs,
		}, planner)
		if err != nil {
			return nil, fmt.Errorf("compose agent monitoring runs: %w", err)
		}
		runner.Live = liveRunner
		scheduler.WithLiveSettle(liveRunner.Settle)
	}
	scheduler.WithPause(maintenanceActive(pool))
	loop := &routines.Loop{
		Backend: routines.NewStore(pool),
		Def: routines.Definition{
			ID:              monitoringRoutineID,
			Owner:           routines.OwnerMain,
			Description:     "Starts the monitoring runs of watched agents that are due: new, changed or stale. Reads real chat turns only for a project that has consented.",
			DefaultSchedule: "1h",
			MinInterval:     5 * time.Minute,
		},
		Logger: logger,
	}
	go loop.Run(ctx, func(ctx context.Context) (string, error) {
		result, err := scheduler.Pass(ctx)
		if err != nil {
			logger.Error("agent monitoring pass failed", "err", err)
			return routines.OutcomeError, err
		}
		if result.Started > 0 {
			logger.Info("agent monitoring pass", "looked", result.Looked, "started", result.Started)
		}
		if result.Paused {
			return routines.OutcomeMaintenance, nil
		}
		return routines.OutcomeOK, nil
	})
	return scheduler, nil
}

// monitoringLiveDeps are the evaluation plane's parts the Live path uses. Any
// of them nil: no Live path.
type monitoringLiveDeps struct {
	datasets v2evaluation.DatasetRepository
	starter  releasegate.Starter
	runs     releasegate.Runs
}
