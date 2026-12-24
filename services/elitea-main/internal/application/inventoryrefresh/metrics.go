package inventoryrefresh

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Metrics of the refresh poller. Every label is a bounded enum, never a
// project, repository or person.
type Metrics struct {
	polls      metric.Int64Counter
	admissions metric.Int64Counter
	delays     metric.Int64Counter
}

// NewMetrics registers the instruments on meter (nil: the global meter).
func NewMetrics(meter metric.Meter) *Metrics {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	polls, err1 := meter.Int64Counter("elitea.inventory_refresh.polls",
		metric.WithDescription("Outbound reads of a source's branch head by outcome; not_modified is true for a 304 answer."))
	admissions, err2 := meter.Int64Counter("elitea.inventory_refresh.admissions",
		metric.WithDescription("Ingestions the refresh poller admitted."))
	delays, err3 := meter.Int64Counter("elitea.inventory_refresh.rate_limit_delays",
		metric.WithDescription("Polls delayed for a credential's rate limit or its own share of it."))
	for _, err := range []error{err1, err2, err3} {
		if err != nil {
			return nil
		}
	}
	return &Metrics{polls: polls, admissions: admissions, delays: delays}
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

func (m *Metrics) delay(ctx context.Context) {
	if m == nil {
		return
	}
	m.delays.Add(ctx, 1)
}
