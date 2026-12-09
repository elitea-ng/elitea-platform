package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// errChainChecksFailed is the routine error of a pass in which some checks
// could not run; the pass still ran every other check.
var errChainChecksFailed = errors.New("security chain verifier: some checks could not run")

// startSecurityChainVerifier runs the scheduled chain verifier (ADR-0058,
// story E3.12, issue 2386) on a routines.Loop: the registry row
// main.security_chain_verifier holds the schedule (every 15 minutes by
// default, at least a minute apart) and the lease, so one replica runs a
// pass. A pass verifies the signal ledger, the security audit chain and the
// audit trail chain (securitysignal.ChainVerifier) and raises
// platform.chain_broken for each broken chain and partition. It does
// nothing while maintenance mode is on. Without a database or the signal
// ingester nothing starts: there is nowhere to record a break. stop cancels
// the loop and waits for a running pass to end, so the caller joins it
// before the pool closes.
func startSecurityChainVerifier(ctx context.Context, s *securitySignals, pool *pgxpool.Pool, logger *slog.Logger) (stop func(), err error) {
	if pool == nil || s == nil || s.ingester == nil {
		logger.Warn("security chain verifier not started",
			"has_database", pool != nil, "has_ingester", s != nil && s.ingester != nil)
		return func() {}, nil
	}
	var keys securitysignal.LinkKeySource
	if s.keys != nil {
		keys = s.keys
	}
	verifier, err := securitysignal.NewChainVerifier(securitysignal.ChainVerifierConfig{
		DB: pool, Keys: keys, Ingester: s.ingester, Logger: logger,
	})
	if err != nil {
		return nil, fmt.Errorf("compose the security chain verifier: %w", err)
	}
	maintenance := func(ctx context.Context) (bool, error) {
		state, err := platformconfig.LoadMaintenance(ctx, pool)
		return state.Enabled, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := runSecurityChainVerifier(ctx, routines.NewStore(pool), maintenance, verifier.Pass, logger)
	return func() {
		cancel()
		<-done
	}, nil
}

// runSecurityChainVerifier runs pass on the routine's loop until ctx ends,
// skipping it while maintenance answers true; the returned channel closes
// when the loop has stopped.
func runSecurityChainVerifier(ctx context.Context, backend routines.Backend,
	maintenance func(context.Context) (bool, error),
	pass func(context.Context) (securitysignal.ChainPass, error), logger *slog.Logger,
) <-chan struct{} {
	loop := &routines.Loop{
		Backend: backend,
		Def: routines.Definition{
			ID:              securitysignal.ChainVerifierRoutineID,
			Owner:           routines.OwnerMain,
			Description:     "Verifies the tamper-evident chains (the security signal ledger, the security audit chain and the audit trail chain) and raises platform.chain_broken for a chain that does not verify.",
			DefaultSchedule: securitysignal.ChainVerifierDefaultSchedule,
			MinInterval:     time.Minute,
		},
		Logger: logger,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop.Run(ctx, func(ctx context.Context) (string, error) {
			return securityChainVerifierPass(ctx, maintenance, pass, logger)
		})
	}()
	return done
}

// securityChainVerifierPass is one run of the routine: the maintenance gate,
// then the pass. A pass with checks that could not run ends in
// OutcomeError (the routine's row records it), after every other check ran.
func securityChainVerifierPass(ctx context.Context, maintenance func(context.Context) (bool, error),
	pass func(context.Context) (securitysignal.ChainPass, error), logger *slog.Logger,
) (string, error) {
	on, err := maintenance(ctx)
	if err != nil {
		logger.Error("security chain verifier: maintenance switch unreadable", "err", err)
		return routines.OutcomeError, err
	}
	if on {
		return routines.OutcomeMaintenance, nil
	}
	result, err := pass(ctx)
	if err != nil {
		return routines.OutcomeError, err
	}
	if result.Errors > 0 {
		logger.Error("security chain verifier pass", "summary", result.String())
		return routines.OutcomeError, errChainChecksFailed
	}
	if result.Broken > 0 {
		logger.Error("security chain verifier pass", "summary", result.String())
	}
	return routines.OutcomeOK, nil
}
