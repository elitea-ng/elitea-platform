package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// startGatewayDropPoller polls gateway.security_signal_publish_failures on
// a timer and raises platform.signal_dropped for the gateway signals with no
// table backstop that a gateway replica could not publish (ADR-0058 E1.10c,
// #2651). One Main replica polls at a time (an advisory lock). A failed poll
// is logged and the next one sees the same counts. It returns the function
// that stops and joins it, called before the pool closes.
func startGatewayDropPoller(ctx context.Context, s *securitySignals, db securitysignal.TxBeginner, logger *slog.Logger) (stop func()) {
	if s == nil || db == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runGatewayDropPoller(ctx, s.ingester, db, securitysignal.DefaultGatewayDropPollInterval, logger)
	}()
	return func() {
		cancel()
		<-done
	}
}

func runGatewayDropPoller(ctx context.Context, ingester *securitysignal.Ingester, db securitysignal.TxBeginner, interval time.Duration, logger *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var lastLog time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if _, err := ingester.PollGatewayPublishFailures(ctx, db, time.Now()); err != nil && ctx.Err() == nil {
			if time.Since(lastLog) >= time.Minute {
				lastLog = time.Now()
				logger.Warn("gateway signal publish failures not read; retrying on the next poll (one line a minute)", "err", err)
			}
		}
	}
}

// startGatewaySignalReconcile runs the reconcile routine (ADR-0058 section
// 4, E1.9a #2350): the gateway's non-pass verdict rows and its own
// rate-limit and budget refusals whose signal is not in the ledger are
// backfilled with attribution "reconciled", once a minute, over the stream's
// max_age (ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE, the drain's window). One
// Main replica reconciles at a time (an advisory lock per page); no request
// path waits for it. startSecuritySignalDrain starts it with the drains, so
// it runs only where the gateway's stream is drained (after the severity
// overrides were primed). It returns the function that stops and joins it.
func startGatewaySignalReconcile(ctx context.Context, s *securitySignals, db securitysignal.TxBeginner,
	lookup func(string) (string, bool), logger *slog.Logger,
) (stop func()) {
	if s == nil || db == nil {
		return func() {}
	}
	raw, _ := lookup(securitySignalStreamMaxAgeEnv)
	window, err := securitysignal.ParseGatewaySignalMaxAge(raw)
	if err != nil {
		logger.Warn("security signal reconcile: "+securitySignalStreamMaxAgeEnv+" is not a duration; using the default window", "err", err)
	}
	r, err := securitysignal.NewReconciler(securitysignal.ReconcileConfig{DB: db, Ingester: s.ingester, Window: window, Logger: logger})
	if err != nil {
		logger.Error("security signal reconcile not started", "err", err)
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx, securitysignal.DefaultReconcileInterval)
	}()
	return func() {
		cancel()
		<-done
	}
}
