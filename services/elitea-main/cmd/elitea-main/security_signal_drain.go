package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// securitySignalStreamMaxAgeEnv is the security signal stream's max_age,
// rendered by the chart from natsBootstrap.securitySignals.retentionDays
// (the helper elitea.securitySignalStreamMaxAge). The drain refuses a
// signed event time older than it plus the skew.
const securitySignalStreamMaxAgeEnv = "ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE"

// securitySignalStreamWindow is the stream's max_age as the drain and the
// reconcile routine read it (the default 7 days when unset or not a
// duration; the drain logs that case): the window the retention write guard
// holds gateway_request_log to (ADR-0058 E1.9b).
func securitySignalStreamWindow(lookup func(string) (string, bool)) time.Duration {
	raw, _ := lookup(securitySignalStreamMaxAgeEnv)
	window, _ := securitysignal.ParseGatewaySignalMaxAge(raw)
	return window
}

// startSecuritySignalDrain starts the drains of the gateway's two security
// signal streams (ADR-0058 section 4, E1.8 #2349; the volume stream E1.20a
// #2569) in this replica, and returns the function that stops them and
// waits for them. The caller defers
// it after the pool's Close and after the live-update NATS close, so it
// runs first and a batch in flight never meets a closed pool.
//
// It needs the live-update NATS connection (ELITEA_EVENTS_NATS_URL; the
// chart points it at the same server as the gateway's). With no connection
// it does not start, and Main serves: one log line says so. With a
// connection and no consumer yet, the supervisor retries in the
// background, and Main serves meanwhile. Every replica runs one: JetStream
// gives each message to one pull at a time, and ingest is idempotent on the
// event id.
func startSecuritySignalDrain(ctx context.Context, s *securitySignals, db securitysignal.TxBeginner, conn *nats.Conn,
	lookup func(string) (string, bool), logger *slog.Logger,
) (stop func()) {
	if conn == nil || s == nil || db == nil {
		logger.Warn("security signal drain not started: gateway signals stay in their stream until a replica with NATS drains them",
			"has_nats", conn != nil, "has_database", db != nil, "has_ingester", s != nil)
		return func() {}
	}
	js, err := signalDrainJetStream(conn, lookup)
	if err != nil {
		logger.Error("security signal drain not started: cannot open JetStream", "err", err)
		return func() {}
	}
	raw, _ := lookup(securitySignalStreamMaxAgeEnv)
	maxAge, err := securitysignal.ParseGatewaySignalMaxAge(raw)
	if err != nil {
		logger.Warn("security signal drain: "+securitySignalStreamMaxAgeEnv+" is not a duration", "err", err)
	}
	verifier := securitysignal.NewSignatureVerifier(securitysignal.VerifierConfig{Keys: s.keys, Logger: logger})
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	// Two drains, one per stream (ADR-0058 E1.20a, #2569): each its own
	// supervisor, goroutine and database connection, so a flood of
	// volume-type refusals never holds back the content stream's drain. The
	// volume drain checks a signed signal's age against the content stream's
	// max_age: the chart refuses a volume max_age above it.
	for _, stream := range []securitysignal.GatewaySignalStream{securitysignal.ContentSignalStream, securitysignal.VolumeSignalStream} {
		sup := &securitysignal.DrainSupervisor{
			Logger: logger,
			Stream: stream,
			Bind: func(ctx context.Context) (*securitysignal.Drain, error) {
				return securitysignal.BindGatewaySignalDrain(ctx, js, securitysignal.DrainConfig{
					Stream: stream, DB: db, Ingester: s.ingester, Verifier: verifier, MaxAge: maxAge, Logger: logger,
				})
			},
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sup.Run(ctx)
		}()
		logger.Info("security signal drain started", "stream", stream.Name,
			"consumer", stream.Consumer, "max_age", maxAge.String())
	}
	// The reconcile routine is the drain's backstop: it runs only where the
	// gateway's stream is drained, so on an install without the signal
	// stream it never turns the gateway's history into reconciled signals.
	stopReconcile := startGatewaySignalReconcile(ctx, s, db, lookup, logger)
	return func() {
		cancel()
		stopReconcile()
		wg.Wait()
	}
}

// signalDrainJetStream opens the JetStream context that reaches the
// gateway's consumer. With a client identity Main is in the MAIN account
// and reaches GATEWAY's consumer API only through its import prefix
// (natsconn.MainGatewayJSAPIPrefix); without one (compose, one global
// account) the default prefix reaches it.
func signalDrainJetStream(conn *nats.Conn, lookup func(string) (string, bool)) (jetstream.JetStream, error) {
	material, err := natsconn.FromEnv(eventsNATSPrefix, lookup)
	if err != nil {
		return nil, err
	}
	if material.Enabled() {
		return jetstream.NewWithAPIPrefix(conn, natsconn.MainGatewayJSAPIPrefix)
	}
	return jetstream.New(conn)
}
