package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	v2agentmonitoring "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentmonitoring"
	predictapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
)

// composeAgentMonitoring builds the routes of project monitoring (ADR-0040
// Amendment 1, issue 4129): the watch list and the project's consent. The gate
// reads the platform switch and the newest consent row on every call, with no
// cache. No pool: no handler, and the routes are not mounted. This composition
// holds no turn reader; the reader is built by the run starter of story 3 and
// reaches a chat only through the same gate.
func composeAgentMonitoring(pool *pgxpool.Pool) (*v2agentmonitoring.Handler, error) {
	if pool == nil {
		return nil, nil
	}
	store, err := repos.NewMonitoringWatch(pool)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring: %w", err)
	}
	gate, err := agentmonitoring.NewGate(agentmonitoring.NewPlatformStore(pool), store)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring: %w", err)
	}
	resolver := legacyrbac.NewPostgresResolver(pool)
	holds := func(r *http.Request, permission string) (bool, error) {
		return apimw.HoldsResolvedPermission(resolver, auth.PermissionModeDefault, permission)(r)
	}
	return v2agentmonitoring.New(store, gate, holds), nil
}

// monitoringEvidenceRoutineID is the routine that erases the chat-derived text
// of monitoring results when its reason to be kept is gone, and ages the
// results out (ADR-0040 Amendment 1, A1.7).
const monitoringEvidenceRoutineID = "main.monitoring_evidence"

// startMonitoringEvidenceSweeper runs the sweeper on one replica at a time,
// every 10 minutes by default (a withdrawal is erased well inside the hour),
// at least every minute. Maintenance pauses it, like every deleting routine.
// No pool: no sweeper.
func startMonitoringEvidenceSweeper(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	if pool == nil {
		return nil
	}
	store, err := repos.NewMonitoringEvidence(pool)
	if err != nil {
		return fmt.Errorf("compose the monitoring evidence sweeper: %w", err)
	}
	watch, err := repos.NewMonitoringWatch(pool)
	if err != nil {
		return fmt.Errorf("compose the monitoring evidence sweeper: %w", err)
	}
	gate, err := agentmonitoring.NewGate(agentmonitoring.NewPlatformStore(pool), watch)
	if err != nil {
		return fmt.Errorf("compose the monitoring evidence sweeper: %w", err)
	}
	sweeper, err := agentmonitoring.NewEvidenceSweeper(gate, store, repos.NewRetentionPolicyRepo(pool), logger)
	if err != nil {
		return fmt.Errorf("compose the monitoring evidence sweeper: %w", err)
	}
	sweeper.WithPause(maintenanceActive(pool)).WithDrain(watch.DrainConsentAudit)
	loop := &routines.Loop{
		Backend: routines.NewStore(pool),
		Def: routines.Definition{
			ID:              monitoringEvidenceRoutineID,
			Owner:           routines.OwnerMain,
			Description:     "Erases the chat-derived text of monitoring results when consent is withdrawn or the platform switch is off, and deletes monitoring evidence past its retention.",
			DefaultSchedule: "10m",
			MinInterval:     time.Minute,
		},
		Logger: logger,
	}
	go loop.Run(ctx, func(ctx context.Context) (string, error) {
		result, err := sweeper.Pass(ctx)
		if err != nil {
			logger.Error("monitoring evidence sweep failed", "err", err)
			return routines.OutcomeError, err
		}
		if result.Erased+result.Expired > 0 {
			logger.Info("monitoring evidence sweep", "erased", result.Erased, "expired", result.Expired)
		}
		return routines.OutcomeOK, nil
	})
	return nil
}

// wireMonitoringRunNow gives the routes their run starter and the recorder of
// who opened a turn. A nil scheduler leaves Run now unavailable (503); the turn
// text is served only with the recorder.
func wireMonitoringRunNow(handler *v2agentmonitoring.Handler, scheduler *agentmonitoring.Scheduler, pool *pgxpool.Pool) error {
	if handler == nil || pool == nil {
		return nil
	}
	evidence, err := repos.NewMonitoringEvidence(pool)
	if err != nil {
		return fmt.Errorf("compose agent monitoring: %w", err)
	}
	var starter v2agentmonitoring.Starter
	if scheduler != nil {
		starter = scheduler
	}
	handler.WithRuns(starter, evidence)
	return nil
}

// monitoringAnalysisJudge is the model of Analyze with AI: the project's own
// model through the gateway, charged to the person who asked, with room for a
// rewritten instruction text.
func monitoringAnalysisJudge(completer predictapi.Completer) agentmonitoring.Judge {
	return monitoringJudge{completer: completer, maxTokens: 6000, timeout: 3 * time.Minute, attribution: "monitoring:analysis"}
}

// wireMonitoringAnalysis gives the routes Analyze with AI. Without a model
// gateway the route answers 503 and reads nothing.
func wireMonitoringAnalysis(handler *v2agentmonitoring.Handler, completer predictapi.Completer, pool *pgxpool.Pool) error {
	if handler == nil || pool == nil || completer == nil {
		return nil
	}
	watch, err := repos.NewMonitoringWatch(pool)
	if err != nil {
		return fmt.Errorf("compose agent monitoring analysis: %w", err)
	}
	gate, err := agentmonitoring.NewGate(agentmonitoring.NewPlatformStore(pool), watch)
	if err != nil {
		return fmt.Errorf("compose agent monitoring analysis: %w", err)
	}
	store, err := repos.NewMonitoringAnalyses(pool)
	if err != nil {
		return fmt.Errorf("compose agent monitoring analysis: %w", err)
	}
	evidence, err := repos.NewMonitoringEvidence(pool)
	if err != nil {
		return fmt.Errorf("compose agent monitoring analysis: %w", err)
	}
	analyzer, err := agentmonitoring.NewAnalyzer(gate, store, monitoringAnalysisJudge(completer), evidence)
	if err != nil {
		return fmt.Errorf("compose agent monitoring analysis: %w", err)
	}
	handler.WithAnalyst(analyzer)
	return nil
}
