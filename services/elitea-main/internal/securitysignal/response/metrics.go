package response

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// The engine's instruments. No series carries a person, a rule, a project
// or a signal: only the kind, the cause, how a response ended and the
// evaluation outcome (closed sets).
const (
	// metricStarted becomes elitea_security_signal_responses_started_total.
	metricStarted = "elitea.security_signal.responses_started"
	// metricEnded becomes elitea_security_signal_responses_ended_total.
	metricEnded = "elitea.security_signal.responses_ended"
	// metricEndFailures becomes
	// elitea_security_signal_response_end_failures_total: ends that failed
	// and wait for the next sweep.
	metricEndFailures = "elitea.security_signal.response_end_failures"
	// metricOverdue becomes elitea_security_signal_responses_overdue: the
	// active responses past their expiry after a sweep (an alert: a
	// throttle that should be off is still on).
	metricOverdue = "elitea.security_signal.responses_overdue"
	// metricEvaluated becomes
	// elitea_security_signal_response_evaluations_total.
	metricEvaluated = "elitea.security_signal.response_evaluations"
	// metricSignalDropped becomes
	// elitea_security_signal_response_signals_dropped_total.
	metricSignalDropped = "elitea.security_signal.response_signals_dropped"
)

// Metrics are the engine's instruments. A nil *Metrics records nothing.
type Metrics struct {
	startedC    metric.Int64Counter
	ended       metric.Int64Counter
	endFailures metric.Int64Counter
	overdue     metric.Int64Gauge
	evaluations metric.Int64Counter
	droppedC    metric.Int64Counter
}

// NewMetrics creates the instruments on meter (nil is the global meter).
// An instrument that cannot be made stays nil and counts nothing.
func NewMetrics(meter metric.Meter) *Metrics {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	m := &Metrics{}
	if c, err := meter.Int64Counter(metricStarted,
		metric.WithDescription("Security signal responses started, by kind and cause.")); err == nil {
		m.startedC = c
	}
	if c, err := meter.Int64Counter(metricEnded,
		metric.WithDescription("Security signal responses ended, by kind and how (expiry, operator, rule).")); err == nil {
		m.ended = c
	}
	if c, err := meter.Int64Counter(metricEndFailures,
		metric.WithDescription("Security signal response ends that failed and are retried by the next sweep.")); err == nil {
		m.endFailures = c
	}
	if g, err := meter.Int64Gauge(metricOverdue,
		metric.WithDescription("Active security signal responses past their expiry after the last sweep.")); err == nil {
		m.overdue = g
	}
	if c, err := meter.Int64Counter(metricEvaluated,
		metric.WithDescription("Derived security signals the response engine evaluated, by outcome.")); err == nil {
		m.evaluations = c
	}
	if c, err := meter.Int64Counter(metricSignalDropped,
		metric.WithDescription("resource.user_restricted signals that could not be stored; the response stood.")); err == nil {
		m.droppedC = c
	}
	return m
}

func (m *Metrics) started(ctx context.Context, kind, cause string) {
	if m == nil || m.startedC == nil {
		return
	}
	m.startedC.Add(ctx, 1, metric.WithAttributes(attribute.String("kind", kind), attribute.String("cause", cause)))
}

func (m *Metrics) endedOne(ctx context.Context, kind, endedBy string) {
	if m == nil || m.ended == nil {
		return
	}
	m.ended.Add(ctx, 1, metric.WithAttributes(attribute.String("kind", kind), attribute.String("ended_by", endedBy)))
}

func (m *Metrics) endFailed(ctx context.Context) {
	if m == nil || m.endFailures == nil {
		return
	}
	m.endFailures.Add(ctx, 1)
}

func (m *Metrics) recordOverdue(ctx context.Context, n int64) {
	if m == nil || m.overdue == nil {
		return
	}
	m.overdue.Record(ctx, n)
}

func (m *Metrics) evaluated(ctx context.Context, outcome string) {
	if m == nil || m.evaluations == nil {
		return
	}
	m.evaluations.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

func (m *Metrics) signalDropped(ctx context.Context) {
	if m == nil || m.droppedC == nil {
		return
	}
	m.droppedC.Add(ctx, 1)
}
