package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/approvals"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
)

// agentPlanHousekeepingID is the routine on the admin Schedules page.
const agentPlanHousekeepingID = "main.agent_plan_housekeeping"

// startAgentPlanHousekeeping answers the vault that seals the secrets waiting for
// the steps of agents' plans (nil without a master key: a plan that needs a secret
// is then refused), and runs the routine that closes the plans that ran out of
// time, which deletes their staged secrets, and writes the audit rows of every
// deletion. The scheduler closes such plans too; its deletions are recorded here.
func startAgentPlanHousekeeping(
	ctx context.Context, pool *pgxpool.Pool, ring *vaultkey.Ring, logger *slog.Logger,
) (*slots.Vault, error) {
	var vault *slots.Vault
	if ring != nil {
		var err error
		if vault, err = slots.New(ring); err != nil {
			return nil, fmt.Errorf("compose the credential slots of agent plans: %w", err)
		}
	}
	if pool == nil {
		return vault, nil
	}
	loop := &routines.Loop{
		Backend: routines.NewStore(pool),
		Def: routines.Definition{
			ID:              agentPlanHousekeepingID,
			Owner:           routines.OwnerMain,
			Description:     "Closes agents' administration plans that ran out of time, deletes the secrets entered for them, and records the deletions in the audit trail.",
			DefaultSchedule: "1m",
			MinInterval:     15 * time.Second,
		},
		Logger: logger,
	}
	if !backgroundWorkMayStart() {
		// A self-check run deletes nothing.
		return vault, nil
	}
	go loop.Run(ctx, func(ctx context.Context) (string, error) {
		return agentPlanHousekeepingPass(ctx, pool, logger)
	})
	return vault, nil
}

// agentPlanHousekeepingPass is one pass of the routine: the plans that ran out of
// time, the approvals of critical plans nobody used or whose retention ended,
// and the assistant grants that ended more than a day ago.
func agentPlanHousekeepingPass(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) (string, error) {
	closed, rows, err := plans.Housekeep(ctx, pool)
	if closed > 0 || rows > 0 {
		logger.Info("agent plan housekeeping pass", "closed", closed, "audit_rows", rows)
	}
	if err == nil {
		var removed int64
		if removed, err = approvals.Housekeep(ctx, pool); removed > 0 {
			logger.Info("agent plan approvals removed", "approvals", removed)
		}
	}
	if err == nil {
		// The panels that ran out of their fifteen minutes end with their grants,
		// and a run that still goes on in one is stopped (best effort).
		var runs []assistantgrant.Running
		if runs, err = assistantgrant.EndPanelsOfTime(ctx, pool); len(runs) > 0 {
			logger.Info("console assistant panels ended", "runs", len(runs))
			if stop := endedPanelRuns.Load(); stop != nil {
				(*stop)(ctx, runs)
			}
		}
	}
	if err == nil {
		var removed int64
		if removed, err = assistantgrant.Housekeep(ctx, pool); removed > 0 {
			logger.Info("console assistant grants removed", "grants", removed)
		}
	}
	if err == nil {
		var removed int64
		if removed, err = assistantgrant.HousekeepPanels(ctx, pool); removed > 0 {
			logger.Info("console assistant panels removed", "panels", removed)
		}
	}
	if missingRelation(err) {
		// A database the shared migrations have not reached yet holds no plan.
		return routines.OutcomeOK, nil
	}
	if err != nil {
		logger.Error("agent plan housekeeping pass failed", "err", err)
		return routines.OutcomeError, err
	}
	return routines.OutcomeOK, nil
}

// endedPanelRuns stops the runs of the panels the pass above ended. It is set
// once the chat's stop is composed, after this routine started.
var endedPanelRuns atomic.Pointer[func(context.Context, []assistantgrant.Running)]

func missingRelation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}
