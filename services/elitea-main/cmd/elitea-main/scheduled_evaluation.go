package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/releasegate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scheduledeval"
)

// scheduledEvaluationRoutineID is the routines registry row of the scheduled
// evaluation of default versions (issue 4162).
const scheduledEvaluationRoutineID = "main.scheduled_evaluation"

// startScheduledEvaluation runs the scheduled evaluation of the default
// versions, published or not. It is a routine of its own, beside
// main.release_gate, so an operator can stop this spend and keep the drift
// check of the releases. It does nothing in maintenance.
func startScheduledEvaluation(
	ctx context.Context,
	pool *pgxpool.Pool,
	starter releasegate.Starter,
	actorCheck releasegate.ActorCheck,
	logger *slog.Logger,
) error {
	store, err := dbrepos.NewScheduledEvaluations(pool)
	if err != nil {
		return fmt.Errorf("compose the scheduled evaluation store: %w", err)
	}
	scheduler, err := scheduledeval.New(store, starter, dbrepos.NewEvalRunsRepo(pool), deniedIsRefused(actorCheck), logger)
	if err != nil {
		return fmt.Errorf("compose the scheduled evaluation: %w", err)
	}
	loop := &routines.Loop{
		Backend: routines.NewStore(pool),
		Def: routines.Definition{
			ID:              scheduledEvaluationRoutineID,
			Owner:           routines.OwnerMain,
			Description:     "Scores the default version of agents that have a scheduled gate suite: new, changed and stale ones, published or not.",
			DefaultSchedule: "5m",
			MinInterval:     time.Minute,
		},
		Logger: logger,
	}
	go loop.Run(ctx, scheduledEvaluationPass(maintenanceActive(pool), scheduler.Pass, logger))
	return nil
}

// scheduledEvaluationPass is one run of the routine. An unreadable
// maintenance switch stops it: it would spend money.
func scheduledEvaluationPass(
	maintenance func(context.Context) (bool, error),
	pass func(context.Context) (scheduledeval.Result, error),
	logger *slog.Logger,
) routines.Pass {
	return func(ctx context.Context) (string, error) {
		paused, err := maintenance(ctx)
		if err != nil {
			logger.Error("scheduled evaluation: maintenance switch unreadable", "err", err)
			return routines.OutcomeError, err
		}
		if paused {
			return routines.OutcomeMaintenance, nil
		}
		result, err := pass(ctx)
		if err != nil {
			logger.Error("scheduled evaluation pass failed", "err", err)
			return routines.OutcomeError, err
		}
		if result.Started+result.Refused+result.Waiting > 0 {
			logger.Info("scheduled evaluation pass", "started", result.Started, "refused", result.Refused,
				"waiting", result.Waiting, "carried_forward", result.CarriedForward)
		}
		return routines.OutcomeOK, nil
	}
}

// deniedIsRefused makes a removed or suspended user, or a suspended project, a
// refusal: the permission resolver answers those with an error.
func deniedIsRefused(check releasegate.ActorCheck) releasegate.ActorCheck {
	return func(ctx context.Context, tenantProjectID objectids.ProjectID, userID objectids.UserID) (bool, error) {
		allowed, err := check(ctx, tenantProjectID, userID)
		if errors.Is(err, auth.ErrPermissionDenied) {
			return false, nil
		}
		return allowed, err
	}
}

// maintenanceActive answers whether maintenance mode is on.
func maintenanceActive(pool *pgxpool.Pool) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		state, err := platformconfig.LoadMaintenance(ctx, pool)
		return state.Enabled, err
	}
}
