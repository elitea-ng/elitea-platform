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
	// deliveredKindDigest is one daily digest sent.
	deliveredKindDigest = "digest"
	// SuppressedRateCap is a delivery over its route's hourly cap, after
	// the hour's "more signals" notice.
	SuppressedRateCap = "rate_cap"
)

// The email channel's labels beyond the suppression reasons.
const (
	// emailOutcomeRetried is a failed send left for a later pass.
	emailOutcomeRetried = "retried"
	// emailOutcomeFailed is a delivery given up.
	emailOutcomeFailed = "failed"
	// metricEmailFailures becomes
	// elitea_security_signal_notification_email_failures_total.
	metricEmailFailures = "elitea.security_signal.notification_email_failures"
)

type dispatchMetrics struct {
	delivered  metric.Int64Counter
	suppressed metric.Int64Counter
	failures   metric.Int64Counter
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
		metric.WithDescription("Security signal notifications written, by channel and kind (signal, more_signals, digest).")); err == nil {
		m.delivered = c
	}
	if c, err := meter.Int64Counter(metricSuppressed,
		metric.WithDescription("Security signal notification deliveries not sent, by channel and reason (rate_cap, not_configured, shadow, no_address, route_changed, not_recipient).")); err == nil {
		m.suppressed = c
	}
	if c, err := meter.Int64Counter(metricEmailFailures,
		metric.WithDescription("Security signal notification e-mails and digests the transport refused, by outcome (retried, failed).")); err == nil {
		m.failures = c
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

// recordDigest counts what the email_digest channel did: digests sent as
// delivered (kind digest), suppressions by reason, and failed sends by
// outcome on the e-mail failures counter (which has no channel label).
func (m dispatchMetrics) recordDigest(res DigestResult) {
	ctx := context.Background()
	channel := attribute.String("channel", string(ChannelEmailDigest))
	if m.delivered != nil && res.Sent > 0 {
		m.delivered.Add(ctx, int64(res.Sent), metric.WithAttributes(channel, attribute.String("kind", deliveredKindDigest)))
	}
	if m.suppressed != nil {
		for _, reason := range []string{SuppressedNotConfigured, SuppressedShadow, SuppressedNoAddress,
			SuppressedRouteChanged, SuppressedNotRecipient} {
			if n := res.Suppressed.Of(reason); n > 0 {
				m.suppressed.Add(ctx, int64(n), metric.WithAttributes(channel, attribute.String("reason", reason)))
			}
		}
	}
	if m.failures != nil {
		if res.Retried > 0 {
			m.failures.Add(ctx, int64(res.Retried), metric.WithAttributes(attribute.String("outcome", emailOutcomeRetried)))
		}
		if res.Failed > 0 {
			m.failures.Add(ctx, int64(res.Failed), metric.WithAttributes(attribute.String("outcome", emailOutcomeFailed)))
		}
	}
}

// recordEmail counts what the email channel did: sends as delivered,
// suppressions by reason, and failed sends by outcome. No series carries a
// route, recipient, project or signal.
func (m dispatchMetrics) recordEmail(res EmailResult) {
	ctx := context.Background()
	channel := attribute.String("channel", string(ChannelEmail))
	if m.delivered != nil && res.Sent > 0 {
		m.delivered.Add(ctx, int64(res.Sent), metric.WithAttributes(channel, attribute.String("kind", deliveredKindSignal)))
	}
	if m.suppressed != nil {
		for _, reason := range []string{SuppressedRateCap, SuppressedNotConfigured, SuppressedShadow, SuppressedNoAddress} {
			if n := res.Suppressed.Of(reason); n > 0 {
				m.suppressed.Add(ctx, int64(n), metric.WithAttributes(channel, attribute.String("reason", reason)))
			}
		}
	}
	if m.failures != nil {
		if res.Retried > 0 {
			m.failures.Add(ctx, int64(res.Retried), metric.WithAttributes(attribute.String("outcome", emailOutcomeRetried)))
		}
		if res.Failed > 0 {
			m.failures.Add(ctx, int64(res.Failed), metric.WithAttributes(attribute.String("outcome", emailOutcomeFailed)))
		}
	}
}
