package conditionwait

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Metrics of the waits (A1.4): polls by outcome (with 304 answers counted
// as such), admissions by outcome, decisions by status, targets claimed per
// pass, and rate-limit delays. Every label is a bounded enum, never a
// repository, project or token.
type Metrics struct {
	polls      metric.Int64Counter
	admissions metric.Int64Counter
	decisions  metric.Int64Counter
	delays     metric.Int64Counter
	claimed    metric.Int64Histogram
}

// NewMetrics registers the instruments on meter (nil: the global meter).
func NewMetrics(meter metric.Meter) *Metrics {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	polls, err1 := meter.Int64Counter("elitea.external_wait.polls",
		metric.WithDescription("Outbound polls of the external-condition poller by outcome; not_modified is true for a 304 answer."))
	admissions, err2 := meter.Int64Counter("elitea.external_wait.admissions",
		metric.WithDescription("wait_for_ci admissions by outcome: admitted, finished or refused."))
	decisions, err3 := meter.Int64Counter("elitea.external_wait.decisions",
		metric.WithDescription("Waits decided by result status (completed, timed_out, superseded, no_checks, unavailable, resumed_early)."))
	delays, err4 := meter.Int64Counter("elitea.external_wait.rate_limit_delays",
		metric.WithDescription("Polls the poller delayed for a credential's rate limit or its own 10% budget."))
	claimed, err5 := meter.Int64Histogram("elitea.external_wait.targets_claimed",
		metric.WithDescription("Due poll targets one poller pass claimed (poll lag shows as a pass that claims its full batch)."))
	for _, err := range []error{err1, err2, err3, err4, err5} {
		if err != nil {
			return nil
		}
	}
	return &Metrics{polls: polls, admissions: admissions, decisions: decisions, delays: delays, claimed: claimed}
}

func (m *Metrics) poll(ctx context.Context, outcome string, notModified bool) {
	if m == nil {
		return
	}
	m.polls.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome),
		attribute.Bool("not_modified", notModified)))
}

func (m *Metrics) admission(ctx context.Context, outcome string) {
	if m == nil {
		return
	}
	m.admissions.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

func (m *Metrics) decided(ctx context.Context, status string) {
	if m == nil {
		return
	}
	m.decisions.Add(ctx, 1, metric.WithAttributes(attribute.String("status", status)))
}

func (m *Metrics) rateDelay(ctx context.Context) {
	if m == nil {
		return
	}
	m.delays.Add(ctx, 1)
}

func (m *Metrics) targets(ctx context.Context, claimed int) {
	if m == nil {
		return
	}
	m.claimed.Record(ctx, int64(claimed))
}
