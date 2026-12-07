package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	v2telemetry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// clientTelemetrySink is the default sink of POST /api/v2/telemetry/client
// (ADR-0058 E9.1c): the forward to the deployment's collector as OTLP logs
// over gRPC with mutual TLS, when the deployment configures an OTLP/gRPC
// collector, then the bounded recent window in Postgres. Neither can fail
// the request: each counts and drops.
func clientTelemetrySink(ctx context.Context, pool *pgxpool.Pool) v2telemetry.Sink {
	var sinks v2telemetry.Sinks
	if forwarder := clientTelemetryForwarder(ctx); forwarder != nil {
		sinks = append(sinks, forwarder)
	}
	if pool != nil {
		sinks = append(sinks, v2telemetry.NewWindowSink(repos.NewClientTelemetryRecent(pool)))
	}
	if len(sinks) == 0 {
		return v2telemetry.NopSink{}
	}
	return sinks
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
