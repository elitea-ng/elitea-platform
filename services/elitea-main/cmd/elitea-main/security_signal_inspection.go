package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/posture"
)

// securitySignalInspectionInterval is how often each replica checks the
// guardrail rows for the inspection posture (ADR-0058 E1.12, #2353). The
// signal is stored once per UTC day by its event id, so the loop may run on
// every replica and run twice.
const securitySignalInspectionInterval = 5 * time.Minute

// securitySignalPostureSources are the sources of the security signal
// posture (package posture): the guardrail rows and the reconcile window
// through pool, the rule evaluator and the keys. The posture card (E5.3)
// and the read API (E5.2) read the same sources.
func securitySignalPostureSources(s *securitySignals, pool *pgxpool.Pool, lookup func(string) (string, bool)) posture.Sources {
	var src posture.Sources
	if pool != nil {
		// Never a typed nil in the interface: Read would call it.
		src.DB = pool
	}
	// Each pointer goes into its interface only when set: Read calls a
	// non-nil interface, and a typed nil would panic in the start-up
	// goroutine.
	if s != nil && s.rules != nil {
		src.Rules = s.rules
	}
	if s != nil && s.keys != nil {
		src.Keys = s.keys
	}
	// The store switch (#3317): off is a posture entry, never healthy.
	src.StoreDisabled = s != nil && !s.config.Enabled
	if lookup != nil {
		raw, _ := lookup(securitySignalStreamMaxAgeEnv)
		src.ReconcileWindow, _ = securitysignal.ParseGatewaySignalMaxAge(raw)
	}
	return src
}

// logSecuritySignalPosture logs each posture entry once at start-up, at
// warn: a posture that weakens detection is never silent. A failed read is
// logged and stops nothing.
func logSecuritySignalPosture(ctx context.Context, src posture.Sources, logger *slog.Logger) {
	entries, err := posture.Read(ctx, src)
	if err != nil {
		logger.Warn("security signal posture: not read; the posture is unknown", "err", err)
		return
	}
	for _, e := range entries {
		logger.Warn("security signal posture: "+e.Message, "source", e.Source, "posture", e.Reason)
	}
}

// runSecuritySignalInspection raises platform.inspection_disabled once per
// day while no guardrail detector is configured (ADR-0058 E1.12). A failed
// round is logged and left to the next.
func runSecuritySignalInspection(ctx context.Context, s *securitySignals, db securitysignal.TxBeginner, logger *slog.Logger, interval time.Duration) {
	if s == nil || db == nil {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		stored, err := s.ingester.RaiseInspectionDisabled(ctx, db)
		switch {
		case err != nil && ctx.Err() == nil:
			logger.Warn("security signal inspection posture: not checked this round", "err", err)
		case stored:
			logger.Warn("content inspection disabled: no guardrail row with a detector is enabled; raised platform.inspection_disabled",
				"posture", securitysignal.PostureInspectionDisabled)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// startSecuritySignalInspection logs the posture and runs the inspection
// loop in the background; the returned function stops and joins it, before
// the pool closes.
func startSecuritySignalInspection(ctx context.Context, s *securitySignals, pool *pgxpool.Pool, lookup func(string) (string, bool), logger *slog.Logger) (stop func()) {
	if s == nil || pool == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		logSecuritySignalPosture(ctx, securitySignalPostureSources(s, pool, lookup), logger)
		runSecuritySignalInspection(ctx, s, pool, logger, securitySignalInspectionInterval)
	}()
	return func() {
		cancel()
		<-done
	}
}
