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
// window (rules.Prune). It stops when ctx is cancelled at shutdown.
//
// It writes its summaries through the ingester installSecuritySignals built,
// with the same deployment key set. The returned stop cancels it and waits
// for it; the caller defers it after the pool's Close, so it runs first and
// no sweep meets a closed pool.
//
// The interval and the grace are the chart's (main.securitySignals.
// windowSweeper, E0.10b #2635), the defaults when unset.
func startSignalWindowSweeper(ctx context.Context, s *securitySignals, pool *pgxpool.Pool, logger *slog.Logger) (stop func(), err error) {
	var ingester *securitysignal.Ingester
	if s != nil {
		ingester = s.ingester
	}
	if pool == nil || ingester == nil {
		// Coalescing windows then stay open until a replica that has both
		// sweeps them; say so rather than start silently without one.
		logger.Warn("security signal window sweeper not started",
			"has_database", pool != nil, "has_ingester", ingester != nil)
		return func() {}, nil
	}
	sweeper, err := securitysignal.NewSweeper(securitysignal.SweeperConfig{
		DB: pool, Ingester: ingester, Logger: logger, Prune: pruneSignalRules,
		Interval: s.config.WindowSweepInterval, Grace: windowSweepGrace(s.config),
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = sweeper.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}, nil
}

// pruneSignalRules adapts rules.Prune to the sweeper's prune hook.
func pruneSignalRules(ctx context.Context, db securitysignal.SweeperDB, now time.Time) error {
	_, _, err := rules.Prune(ctx, db, now)
	return err
}

// startSignalIdleRotator starts the idle epoch rotator of the security
// signal ledger (ADR-0058 decision 4, E0.7b #2332) in this replica: every
// hour it closes open epochs that are past their boundary (a week for the
// platform partition, a calendar month for a project) and hold a signal,
// writing the signed epoch link, so retention can delete an idle project's
// signals. Every replica runs one; a head is claimed with FOR UPDATE SKIP
// LOCKED, so one epoch is rotated once. The returned stop cancels it and
// waits for it; the caller defers it after the pool's Close, like the window
// sweeper.
func startSignalIdleRotator(ctx context.Context, s *securitySignals, pool *pgxpool.Pool, logger *slog.Logger) (stop func(), err error) {
	var ingester *securitysignal.Ingester
	if s != nil {
		ingester = s.ingester
	}
	if pool == nil || ingester == nil {
		logger.Warn("security signal idle epoch rotator not started",
			"has_database", pool != nil, "has_ingester", ingester != nil)
		return func() {}, nil
	}
	rotator, err := securitysignal.NewIdleRotator(securitysignal.IdleRotatorConfig{
		DB: pool, Ingester: ingester, Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		rotator.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}, nil
}

// windowSweepGrace is the configured grace in the sweeper's terms: a
// configured zero is no grace (negative there), not the default.
func windowSweepGrace(cfg securitysignal.Config) time.Duration {
	if cfg.WindowSweepGrace == 0 && cfg.WindowSweepInterval != 0 {
		return -1
	}
	return cfg.WindowSweepGrace
}

// startSignalAddressSweeper starts the address sweeper of the security
// signal ledger (ADR-0058 decision 7, E7.4 #2432) in this replica: it
// truncates the clear client key of a row to its /24 or /48 once the row is
// older than the delay, the longest of the chart's
// main.securitySignals.addressTruncation.ledgerDelayHours, one day and the
// longest registered rule window. Every replica runs one; a batch is
// claimed with FOR UPDATE SKIP LOCKED. A row of an epoch a legal hold pins
// waits for the release. Maintenance mode does not pause it (a data
// minimisation duty, like the window sweeper). The returned stop cancels it
// and waits for it; the caller defers it after the pool's Close.
func startSignalAddressSweeper(ctx context.Context, s *securitySignals, pool *pgxpool.Pool, logger *slog.Logger) (stop func(), err error) {
	if pool == nil || s == nil {
		logger.Warn("security signal address sweeper not started: clear client keys stay until a replica with a database truncates them",
			"has_database", pool != nil, "has_signals", s != nil)
		return func() {}, nil
	}
	var longest func() time.Duration
	if s.rules != nil {
		longest = s.rules.LongestWindow
	}
	sweeper, err := securitysignal.NewAddressSweeper(securitysignal.AddressSweeperConfig{
		DB: pool, Delay: s.config.AddressLedgerDelay, LongestRuleWindow: longest,
		Interval: s.config.AddressSweepInterval, Batch: s.config.AddressSweepBatch, Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	logger.Info("security signal address sweeper started", "delay", sweeper.Delay().String())
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = sweeper.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}, nil
}
