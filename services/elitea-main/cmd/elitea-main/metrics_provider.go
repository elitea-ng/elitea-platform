package main

import (
	"context"
	"sync/atomic"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
)

// droppedInstruments are Main's instruments the Prometheus export leaves out
// (ADR-0058 E8.7). The metrics listener carries bounded labels only: never a
// user, project, agent or token. artifact.storage.project_bytes_used is
// labelled by project (one series per project, internal/infra/storage
// RecordProjectByteUsage), so it stays an instrument and is not exported.
var droppedInstruments = []string{"artifact.storage.project_bytes_used"}

// mainObservabilityConfig is the standard OTel environment plus Main's
// export rules.
func mainObservabilityConfig() observability.Config {
	cfg := observability.ConfigFromEnv("elitea-main", "")
	cfg.DroppedInstruments = droppedInstruments
	return cfg
}

// installedMeterMetrics is the provider newMainObservability installed: its
// meter provider is the process-wide one, so every OTel instrument Main
// creates (HTTP server, credential broker, security audit, run caps,
// retention, storage, security signals) is in its output.
var installedMeterMetrics atomic.Pointer[observability.Provider]

// newMainObservability installs the tracer and meter providers (one call per
// process) and remembers the provider for the metrics listener.
func newMainObservability(ctx context.Context) (*observability.Provider, error) {
	provider, err := observability.New(ctx, mainObservabilityConfig())
	if err != nil {
		return nil, err
	}
	installedMeterMetrics.Store(provider)
	return provider, nil
}

// meterMetrics answers the OTel instruments' figures for the metrics
// listener, written AFTER every hand-written family (see auditExportAtBoot):
// nil before newMainObservability ran.
func meterMetrics() *observability.Provider {
	return installedMeterMetrics.Load()
}
