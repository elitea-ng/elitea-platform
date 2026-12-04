package main

import (
	"context"
	"expvar"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/infra/nats"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/server"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// buildSignalPublisher builds the security signal publisher (ADR-0058
// E1.4a, #2345), or nil when GATEWAY_NATS_URL is unset: then nothing is
// ever published and the nil publisher is a working no-op.
//
// With NATS configured the publisher is built even while NATS is
// unreachable or the signing key is missing, because both can come later:
// the gateway dials NATS again (issue #315) and reads the key files every
// 30 seconds. Until then each signal is counted as not published
// (gateway_security_signal_publish_failed_total) and nothing is sent; with
// no signing key nothing is signed, since elitea-main refuses an unsigned
// message.
func buildSignalPublisher(natsConfigured bool, current func() server.NATSClient, signer *signalpub.Signer, resolver signalpub.AgentResolver, logger *slog.Logger) *signalpub.Publisher {
	if !natsConfigured {
		logger.Info("security signals are not published: GATEWAY_NATS_URL is unset")
		return nil
	}
	p := signalpub.NewPublisher(signalpub.Config{
		Signer:    signer,
		Transport: currentSignalTransport(current),
		Resolver:  resolver,
		Logger:    logger,
	})
	logger.Info("security signal publisher started",
		"buffer", signalpub.BufferSize, "workers", signalpub.Workers, "signing", signer.On())
	return p
}

// The gateway's NATS client is the publisher's transport.
var _ signalpub.Transport = (*nats.Client)(nil)

// currentSignalTransport returns the live NATS client as the publisher's
// transport, or nil while there is none.
func currentSignalTransport(current func() server.NATSClient) func() signalpub.Transport {
	return func() signalpub.Transport {
		nc := current()
		if nc == nil {
			return nil
		}
		t, ok := nc.(signalpub.Transport)
		if !ok {
			return nil
		}
		return t
	}
}

// signalPublisherStopTimeout bounds the publish of what is queued at
// shutdown.
const signalPublisherStopTimeout = 3 * time.Second

// signalFlushingServers publishes the queued security signals before the
// servers' Close closes NATS: the last step of shutdownSequence. Signals
// produced while the request surface drained are then published, not
// dropped.
type signalFlushingServers struct {
	httpShutdowner
	signals *signalpub.Publisher
}

func (s signalFlushingServers) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), signalPublisherStopTimeout)
	s.signals.Stop(ctx)
	cancel()
	s.httpShutdowner.Close()
}

// signalPublisherMetrics are the two plain counters of the publisher on
// /metrics. The per-type export is E1.10a (#2351).
func signalPublisherMetrics() []gatewayMetric {
	return []gatewayMetric{
		{
			name: signalpub.MetricDropped,
			kind: "counter",
			help: "Security signals dropped before publishing: the buffer was full (the new signal is dropped), the signal failed its grammar, or the gateway was stopping. Model calls are never delayed by a signal.",
			v:    expvar.Get(signalpub.MetricDropped),
		},
		{
			name: signalpub.MetricPublishFailed,
			kind: "counter",
			help: "Security signals not published: the stream refused the publish (full, no permission), the publish failed (no NATS connection, a timeout), or signing is off. For content.provider_refusal, edge identity refusals and gateway egress refusals this is the only record.",
			v:    expvar.Get(signalpub.MetricPublishFailed),
		},
	}
}
