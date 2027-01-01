package objectroots

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
)

// Instrument names. The Prometheus exporter writes the counter as
// elitea_object_key_root_requests_total and the histogram as
// elitea_object_key_root_request_duration_seconds. Labels: provider (ring,
// transit, awskms, gcpkms, azurekv), op (wrap, unwrap) and outcome (ok,
// unreachable, refused, error). Never a project, a key or a host.
const (
	metricRequests = "elitea.object_key_root.requests"
	metricDuration = "elitea.object_key_root.request.duration"
)

// Metrics counts the calls to the root of the project keys.
type Metrics struct {
	requests metric.Int64Counter
	duration metric.Float64Histogram
}

// NewMetrics registers the instruments on meter (nil: the global meter).
func NewMetrics(meter metric.Meter) *Metrics {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	requests, err := meter.Int64Counter(metricRequests,
		metric.WithDescription("Calls to the root of the project keys of the file encryption, by provider, operation and outcome (ok, unreachable, refused, error)."))
	if err != nil {
		return nil
	}
	duration, err := meter.Float64Histogram(metricDuration, metric.WithUnit("s"),
		metric.WithDescription("Latency of calls to the root of the project keys, retries included, by provider and operation."))
	if err != nil {
		return nil
	}
	return &Metrics{requests: requests, duration: duration}
}

func (m *Metrics) record(ctx context.Context, provider, op string, err error, elapsed time.Duration) {
	if m == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	m.requests.Add(ctx, 1, metric.WithAttributes(attribute.String("provider", provider),
		attribute.String("op", op), attribute.String("outcome", Outcome(err))))
	m.duration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(attribute.String("provider", provider),
		attribute.String("op", op)))
}

type instrumented struct {
	provider string
	inner    objcrypt.RootWrapper
	metrics  *Metrics
}

// Instrument wraps root so that every call is counted and timed. A nil metrics
// returns root as it is.
func Instrument(provider string, root objcrypt.RootWrapper, metrics *Metrics) objcrypt.RootWrapper {
	if metrics == nil {
		return root
	}
	return instrumented{provider: provider, inner: root, metrics: metrics}
}

func (i instrumented) KeyID() string { return i.inner.KeyID() }

func (i instrumented) Wrap(ctx context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	start := time.Now()
	wrapped, err := i.inner.Wrap(ctx, ref, key)
	i.metrics.record(ctx, i.provider, "wrap", err, time.Since(start))
	return wrapped, err
}

func (i instrumented) Unwrap(ctx context.Context, ref objcrypt.KeyRef, wrapped objcrypt.WrappedKey) ([]byte, error) {
	start := time.Now()
	key, err := i.inner.Unwrap(ctx, ref, wrapped)
	i.metrics.record(ctx, i.provider, "unwrap", err, time.Since(start))
	return key, err
}
