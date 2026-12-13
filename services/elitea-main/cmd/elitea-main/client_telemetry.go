package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	v2telemetry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// clientTelemetryStopTimeout bounds how long the shutdown waits for the
// client telemetry sinks to hand on what they queued.
const clientTelemetryStopTimeout = 10 * time.Second

// clientTelemetrySinks is the default sink of POST /api/v2/telemetry/client
// (ADR-0058 E9.1c): the forward to the deployment's collector as OTLP logs
// over gRPC with mutual TLS, when the deployment configures an OTLP/gRPC
// collector, then the bounded recent window in Postgres. Neither can fail
// or slow the request: each queues, and counts and drops what it cannot
// take.
//
// The sinks run on a context of their own, not the process context: SIGTERM
// starts the HTTP drain while requests still arrive, and their reports must
// still be taken. run defers stop after the router is built, so stop runs
// once serveApplication has drained the server and before the pool closes.
type clientTelemetrySinks struct {
	sink   v2telemetry.Sink
	cancel context.CancelFunc
	done   []<-chan struct{}
}

func newClientTelemetrySinks(pool *pgxpool.Pool) *clientTelemetrySinks {
	ctx, cancel := context.WithCancel(context.Background())
	out := &clientTelemetrySinks{cancel: cancel}
	var sinks v2telemetry.Sinks
	if forwarder := clientTelemetryForwarder(ctx); forwarder != nil {
		sinks = append(sinks, forwarder)
		out.done = append(out.done, forwarder.Done())
	}
	if pool != nil {
		window := v2telemetry.NewWindowSink(ctx, repos.NewClientTelemetryRecent(pool))
		sinks = append(sinks, window)
		out.done = append(out.done, window.Done())
	}
	if len(sinks) == 0 {
		out.sink = v2telemetry.NopSink{}
	} else {
		out.sink = sinks
	}
	return out
}

// stop ends the sinks and waits, up to timeout, until each handed on what
// it had queued.
func (c *clientTelemetrySinks) stop(timeout time.Duration) {
	c.cancel()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for _, done := range c.done {
		select {
		case <-done:
		case <-deadline.C:
			slog.Warn("client telemetry: the sinks did not finish within the shutdown bound; queued reports are lost", "timeout", timeout)
			return
		}
	}
}

// clientTelemetryForwarder is the collector forwarder, or nil when no
// OTLP/gRPC collector is configured (OTEL_EXPORTER_OTLP_PROTOCOL=grpc and
// OTEL_EXPORTER_OTLP_ENDPOINT, as the chart sets with otelCollector.mtls):
// the internal hop is never HTTP. It reads the same certificate variables
// as the trace exporter, which already refused a mismatch at boot.
func clientTelemetryForwarder(ctx context.Context) *v2telemetry.Forwarder {
	cfg, ok, err := mainObservabilityConfig().CollectorLogs(v2telemetry.ScopeName)
	if err != nil {
		slog.ErrorContext(ctx, "client telemetry: the collector configuration is invalid; reports are not forwarded", "err", err)
		return nil
	}
	if !ok {
		slog.InfoContext(ctx, "client telemetry: no OTLP/gRPC collector is configured; accepted reports go to the recent window only")
		return nil
	}
	exporter, err := observability.NewLogsExporter(ctx, cfg)
	if err != nil {
		slog.ErrorContext(ctx, "client telemetry: could not build the collector exporter; reports are not forwarded", "err", err)
		return nil
	}
	forwarder, err := v2telemetry.NewForwarder(ctx, v2telemetry.ForwarderConfig{Exporter: exporter})
	if err != nil {
		_ = exporter.Shutdown(context.WithoutCancel(ctx))
		slog.ErrorContext(ctx, "client telemetry: could not start the forwarder; reports are not forwarded", "err", err)
		return nil
	}
	slog.InfoContext(ctx, "client telemetry: accepted reports are forwarded to the collector", "endpoint", cfg.Endpoint, "tls", cfg.TLS != nil)
	return forwarder
}

// clientHealthReader is the Client health read of the recent window
// (ADR-0058 E9.12), or nil without a database (the route answers 503).
func clientHealthReader(pool *pgxpool.Pool) v2telemetry.HealthStore {
	if pool == nil {
		return nil
	}
	return repos.NewClientTelemetryHealth(pool)
}
