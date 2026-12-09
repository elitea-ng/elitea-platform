package notify

import (
	"context"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// A committed page's counts reach the two counters, labelled only by
// channel and kind or reason.
func TestTheDispatcherCountsDeliveriesAndSuppressions(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	m := newDispatchMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"))
	m.record(DispatchResult{Examined: 100, Notified: 20, Notices: 1, Suppressed: 79})
	m.record(DispatchResult{})

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, metric := range scope.Metrics {
			sum, ok := metric.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s is not an int64 sum", metric.Name)
			}
			for _, point := range sum.DataPoints {
				key := metric.Name
				for _, kv := range point.Attributes.ToSlice() {
					key += " " + string(kv.Key) + "=" + kv.Value.AsString()
				}
				got[key] = point.Value
			}
		}
	}
	want := map[string]int64{
		metricDelivered + " channel=bell kind=signal":       20,
		metricDelivered + " channel=bell kind=more_signals": 1,
		metricSuppressed + " channel=bell reason=rate_cap":  79,
	}
	if len(got) != len(want) {
		t.Fatalf("series %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
}

// The email channel counts its sends, suppressions and failures, labelled
// only by channel and reason or outcome.
func TestTheDispatcherCountsEmailOutcomes(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	m := newDispatchMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"))
	m.recordEmail(EmailResult{Queued: 9, Sent: 3, Retried: 2, Failed: 1,
		Suppressed: map[string]int{SuppressedRateCap: 4, SuppressedNotConfigured: 5, SuppressedShadow: 0}})
	m.recordEmail(EmailResult{})

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, metric := range scope.Metrics {
			sum, ok := metric.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s is not an int64 sum", metric.Name)
			}
			for _, point := range sum.DataPoints {
				key := metric.Name
				for _, kv := range point.Attributes.ToSlice() {
					key += " " + string(kv.Key) + "=" + kv.Value.AsString()
				}
				got[key] = point.Value
			}
		}
	}
	want := map[string]int64{
		metricDelivered + " channel=email kind=signal":            3,
		metricSuppressed + " channel=email reason=rate_cap":       4,
		metricSuppressed + " channel=email reason=not_configured": 5,
		metricEmailFailures + " outcome=retried":                  2,
		metricEmailFailures + " outcome=failed":                   1,
	}
	if len(got) != len(want) {
		t.Fatalf("series %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
}
