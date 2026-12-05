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

// metricIngest counts ingest results. The Prometheus exporter writes it as
// elitea_security_signal_ingest_total. Labels are bounded: result is
// ingested, subject_withheld, duplicate, coalesced (folded into a window,
// no ledger row), capped (a pre-authentication signal the ledger row cap
// refused, rowcap.go: reason row_cap_key or row_cap_prefix), rejected or
// failed; reason is the refusal's bounded reason (type, disposition,
// attribute, severity, detector, entry, key_missing, severity_overrides),
// the cap's, or empty. A pre-authentication aggregation entry counts every
// signal it stands for (preauth.go). A count is taken when ingest
// returns; a caller's transaction that later rolls back does not undo it.
const metricIngest = "elitea.security_signal.ingest"

type ingestMetrics struct{ counter metric.Int64Counter }

func newIngestMetrics(meter metric.Meter) ingestMetrics {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	counter, err := meter.Int64Counter(metricIngest,
		metric.WithDescription("Security signals offered to ingest, by result (ingested, subject_withheld, duplicate, coalesced, capped, rejected, failed) and reason."))
	if err != nil {
		// Counting is evidence, never a reason to refuse a signal.
		return ingestMetrics{}
	}
	return ingestMetrics{counter: counter}
}

func (m ingestMetrics) count(ctx context.Context, result, reason string) {
	m.countN(ctx, result, reason, 1)
}

// countN counts n signals of one result: an aggregation entry stands for n
// (preauth.go).
func (m ingestMetrics) countN(ctx context.Context, result, reason string, n int64) {
	if m.counter == nil || n <= 0 {
		return
	}
	m.counter.Add(context.WithoutCancel(ctx), n, metric.WithAttributes(
		attribute.String("result", result), attribute.String("reason", reason)))
}

// metricFieldDropped counts the values ingest dropped from a stored signal
// (E0.4b): a string that failed its field's grammar, a label past the
// sixteenth, an account identifier that matched no account. The Prometheus
// exporter writes it as elitea_security_signal_field_dropped_total. Labels
// are bounded: field is one of the Field* constants (grammar.go) and reason
// one of grammar, too_many, no_match. The value is never a label. E0.11a
// exports it with the other signal metrics.
const metricFieldDropped = "elitea.security_signal.field_dropped"

type fieldDropMetrics struct{ counter metric.Int64Counter }

func newFieldDropMetrics(meter metric.Meter) fieldDropMetrics {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	counter, err := meter.Int64Counter(metricFieldDropped,
		metric.WithDescription("Values dropped from stored security signals at ingest, by field and reason (grammar, too_many, no_match)."))
	if err != nil {
		return fieldDropMetrics{}
	}
	return fieldDropMetrics{counter: counter}
}

func (m fieldDropMetrics) count(ctx context.Context, d FieldDrop) {
	if m.counter == nil {
		return
	}
	m.counter.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String("field", d.Field), attribute.String("reason", d.Reason)))
}

// metricEpochLinks counts the epoch links written at a rotation (E0.7b).
// The Prometheus exporter writes it as
// elitea_security_signal_epoch_links_total. Labels are bounded: partition
// is "project" or "platform", status "signed" or "unsigned" (the signing
// key was missing or invalid: the posture names it). The idle rotator
// counts after its commit. An append's rotation is counted when the link
// row is written: the caller owns that transaction, so one that rolls back
// still counts and the next append's retry counts again. Alert on an
// increase, not on the exact count.
const metricEpochLinks = "elitea.security_signal.epoch_links"

func newEpochLinkCounter(meter metric.Meter) metric.Int64Counter {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	counter, err := meter.Int64Counter(metricEpochLinks,
		metric.WithDescription("Security signal epoch links written at a rotation, by partition kind (project, platform) and status (signed, unsigned)."))
	if err != nil {
		return nil
	}
	return counter
}

func countEpochLink(ctx context.Context, counter metric.Int64Counter, partition string, signed bool) {
	if counter == nil {
		return
	}
	kind, status := "project", LinkStatusUnsigned
	if partition == PlatformPartition {
		kind = "platform"
	}
	if signed {
		status = LinkStatusSigned
	}
	counter.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String("partition", kind), attribute.String("status", status)))
}
