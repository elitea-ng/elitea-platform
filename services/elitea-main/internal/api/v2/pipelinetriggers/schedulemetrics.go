package pipelinetriggers

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
)

// pipeline_schedule_due_not_started (ADR-0078, issue 4875): how many due
// schedules the last pass examined and did not start (skipped, failed or
// refused for capacity). A count that stays above zero while the platform has
// capacity names a schedule that needs a person; a count that follows the
// platform's refusals shows the queue that waits for capacity. The instrument
// follows the house pattern (internal/infra/storage/observability.go): created
// at init against the global MeterProvider, which main installs once.
var dueNotStarted metric.Int64Gauge

func init() {
	meter := otel.Meter("elitea-main")
	dueNotStarted, _ = meter.Int64Gauge(
		"pipeline.schedule.due_not_started",
		metric.WithDescription("Due pipeline schedules the last schedule pass examined and did not start"),
	)
}

func recordScheduleDueNotStarted(ctx context.Context, n int) {
	if dueNotStarted != nil {
		dueNotStarted.Record(context.WithoutCancel(ctx), int64(n))
	}
}
