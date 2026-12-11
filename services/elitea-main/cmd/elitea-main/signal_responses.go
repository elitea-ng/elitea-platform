package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
)

// startSignalResponseEngine starts the response engine of the security
// signal rules (ADR-0058 decision 5, E5.14a #2416 and E5.14b #2676) in this
// replica: every 30 seconds it evaluates the committed derived signals of
// the rules that bind a response (off by default), starts the throttles
// and approval escalations whose guards pass, and ends the expired ones.
// Every replica runs one; a transaction advisory lock lets one work at a
// time. The engine is returned for the manual throttle and the early end.
// The returned stop cancels the loop and waits for it; the caller defers it
// after the pool's Close, like the notification dispatcher.
func startSignalResponseEngine(ctx context.Context, s *securitySignals, pool *pgxpool.Pool, logger *slog.Logger) (*response.Engine, func(), error) {
	if pool == nil {
		logger.Warn("security signal response engine not started: no database")
		return nil, func() {}, nil
	}
	audit, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		return nil, nil, err
	}
	cfg := response.Config{DB: pool, Audit: audit, Logger: logger, Metrics: response.NewMetrics(nil)}
	if s != nil {
		cfg.Ingester = s.ingester
		if s.rules != nil {
			cfg.Rules = s.rules
		}
	}
	engine, err := response.New(cfg)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		engine.Run(ctx)
	}()
	return engine, func() {
		cancel()
		<-done
	}, nil
}
