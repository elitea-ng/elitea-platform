package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// startSignalWindowSweeper starts the coalescing window sweeper of the
// security signal ledger (ADR-0058 decision 4, E0.5b #2629) in this replica.
// Every replica runs one; the sweepers share the expired windows safely (a
// window is claimed with FOR UPDATE SKIP LOCKED and gets one summary). Each
// sweep also prunes the rule counters and fires older than the longest rule
// window (rules.Prune). It stops when ctx is cancelled at shutdown. The
// interval and the grace are the defaults (5 s, 10 s); the chart key is
// E0.10b's (#2635), so no environment variable is read here.
func startSignalWindowSweeper(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	ingester := signalIngester.Load()
	if pool == nil || ingester == nil {
		// Coalescing windows then stay open until a replica that has both
		// sweeps them; say so rather than start silently without one.
		logger.Warn("security signal window sweeper not started",
			"has_database", pool != nil, "has_ingester", ingester != nil)
		return nil
	}
	sweeper, err := securitysignal.NewSweeper(securitysignal.SweeperConfig{
		DB: pool, Ingester: ingester, Logger: logger, Prune: pruneSignalRules,
	})
	if err != nil {
		return err
	}
	go func() {
		_ = sweeper.Run(ctx)
	}()
	return nil
}

// pruneSignalRules adapts rules.Prune to the sweeper's prune hook.
func pruneSignalRules(ctx context.Context, db securitysignal.SweeperDB, now time.Time) error {
	_, _, err := rules.Prune(ctx, db, now)
	return err
}
