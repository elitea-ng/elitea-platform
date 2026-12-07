package notify

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// The delivery engine's counters (ADR-0058 E5.6b). They count what a
// committed page wrote, so a rolled-back page counts nothing. No series
// carries a route, recipient, project or signal label: only the channel,
// what was delivered, and why a delivery was not sent.
const (
	// metricDelivered becomes elitea_security_signal_notifications_delivered_total.
	metricDelivered = "elitea.security_signal.notifications_delivered"
	// metricSuppressed becomes elitea_security_signal_notifications_suppressed_total.
	metricSuppressed = "elitea.security_signal.notifications_suppressed"
)

// The label values.
const (
	deliveredKindSignal = MetaKindSignal
	deliveredKindNotice = MetaKindMoreSignals
	// SuppressedRateCap is a delivery over its route's hourly cap, after
	// the hour's "more signals" notice.
	SuppressedRateCap = "rate_cap"
)

type dispatchMetrics struct {
	delivered  metric.Int64Counter
	suppressed metric.Int64Counter
	signal     metric.AddOption
	notice     metric.AddOption
	rateCap    metric.AddOption
}

func newDispatchMetrics(meter metric.Meter) dispatchMetrics {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	m := dispatchMetrics{
		signal: metric.WithAttributeSet(attribute.NewSet(
			attribute.String("channel", string(ChannelBell)), attribute.String("kind", deliveredKindSignal))),
		notice: metric.WithAttributeSet(attribute.NewSet(
			attribute.String("channel", string(ChannelBell)), attribute.String("kind", deliveredKindNotice))),
		rateCap: metric.WithAttributeSet(attribute.NewSet(
			attribute.String("channel", string(ChannelBell)), attribute.String("reason", SuppressedRateCap))),
	}
	// Counting is evidence, never a reason to stop delivering: a counter
	// that cannot be made stays nil and counts nothing.
	if c, err := meter.Int64Counter(metricDelivered,
		metric.WithDescription("Security signal notifications written, by channel and kind (signal, more_signals).")); err == nil {
		m.delivered = c
	}
	if c, err := meter.Int64Counter(metricSuppressed,
		metric.WithDescription("Security signal notification deliveries not sent, by channel and reason (rate_cap).")); err == nil {
		m.suppressed = c
	}
	return m
}

// record counts a committed page. A background context: a count is never
// cancelled with the pass.
func (m dispatchMetrics) record(res DispatchResult) {
	ctx := context.Background()
	if m.delivered != nil {
		if res.Notified > 0 {
			m.delivered.Add(ctx, int64(res.Notified), m.signal)
		}
		if res.Notices > 0 {
			m.delivered.Add(ctx, int64(res.Notices), m.notice)
		}
	}
	if m.suppressed != nil && res.Suppressed > 0 {
		m.suppressed.Add(ctx, int64(res.Suppressed), m.rateCap)
	}
}
