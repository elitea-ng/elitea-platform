package securitysignal

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// metricHeadLockWait is the time an append waits for its partition's head
// row. The Prometheus exporter writes it as
// elitea_security_signal_head_lock_wait_seconds. Labels are bounded:
// partition is "project" or "platform" and result "ok" or "error", never a
// project id.
const metricHeadLockWait = "elitea.security_signal.head_lock.wait"

var headLockBuckets = []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}

func newHeadLockWait(meter metric.Meter) metric.Float64Histogram {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	histogram, err := meter.Float64Histogram(metricHeadLockWait, metric.WithUnit("s"),
		metric.WithDescription("Time a security signal append waited to lock its chain head, by partition kind (project, platform) and result."),
		metric.WithExplicitBucketBoundaries(headLockBuckets...))
	if err != nil {
		// The instrument is evidence about latency, never a reason to
		// refuse an append.
		return nil
	}
	return histogram
}

func recordHeadLockWait(ctx context.Context, histogram metric.Float64Histogram, partition string, err error, elapsed time.Duration) {
	if histogram == nil {
		return
	}
	kind, result := "project", "ok"
	if partition == PlatformPartition {
		kind = "platform"
	}
	if err != nil {
		result = "error"
	}
	histogram.Record(context.WithoutCancel(ctx), elapsed.Seconds(), metric.WithAttributes(
		attribute.String("partition", kind), attribute.String("result", result)))
}
