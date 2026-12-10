package vaultrotation

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Metrics counts the rotation's progress by store and outcome:
// elitea.vault.key_rotation.rows{store, outcome=changed|failed}. The labels
// are bounded: a store name and two outcomes, never a project or a kid.
type Metrics struct {
	rows metric.Int64Counter
}

// NewMetrics registers the counter on meter (nil: the global meter).
func NewMetrics(meter metric.Meter) *Metrics {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	rows, err := meter.Int64Counter("elitea.vault.key_rotation.rows",
		metric.WithDescription("Rows the vault key rotation moved to the active key id (changed) or could not open (failed), by store."))
	if err != nil {
		return nil
	}
	return &Metrics{rows: rows}
}

func (m *Metrics) record(s StoreResult) {
	if m == nil || m.rows == nil {
		return
	}
	ctx := context.Background()
	if s.Changed > 0 {
		m.rows.Add(ctx, int64(s.Changed), metric.WithAttributes(attribute.String("store", s.Store), attribute.String("outcome", "changed")))
	}
	if s.Failed > 0 {
		m.rows.Add(ctx, int64(s.Failed), metric.WithAttributes(attribute.String("store", s.Store), attribute.String("outcome", "failed")))
	}
}
