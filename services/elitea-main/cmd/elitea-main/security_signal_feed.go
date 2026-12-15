package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/events"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/natsbus"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// startSecuritySignalFeed starts the security signal live feed (ADR-0058
// E5.12, issue 2414): ingest offers the frame of each new ledger row, and
// the feed publishes it on elitea.events.security.signals (the MAIN account)
// once the row's transaction committed. Without signals, a database or the
// live-update bus it starts nothing and the stream route answers 503.
func startSecuritySignalFeed(ctx context.Context, s *securitySignals, pool *pgxpool.Pool, bus *natsbus.EventBus, health *securitysignal.FeedHealth, logger *slog.Logger) (stop func()) {
	if s == nil || s.ingester == nil || pool == nil || bus == nil {
		return func() {}
	}
	feed, err := securitysignal.NewFeed(securitysignal.FeedConfig{
		Committed: securitysignal.CommittedSignals(pool),
		Publish: func(ctx context.Context, frame securitysignal.FeedFrame) error {
			return bus.Publish(ctx, events.SecuritySignalsChannel, securitysignal.FeedEventType, frame)
		},
		Logger: logger,
		Health: health,
	})
	if err != nil {
		logger.Error("security signal live feed not started", "err", err)
		return func() {}
	}
	s.ingester.SetFeed(feed)
	s.ingester.Metrics().SetFeedStats(feed.Stats)
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		feed.Run(ctx)
	}()
	return func() {
		s.ingester.SetFeed(nil)
		s.ingester.Metrics().SetFeedStats(nil)
		cancel()
		<-done
	}
}
