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
