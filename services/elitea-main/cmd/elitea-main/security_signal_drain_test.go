package main

// The composition of the gateway signal drain (ADR-0058 E1.8, #2349): Main
// starts and serves with no NATS connection, and with a connection but no
// consumer yet; the drain then attaches in the background once the
// bootstrap has created the consumer, and its stop joins it.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// text is what the buffer holds (syncBuffer, readiness_checks_test.go).
func (b *syncBuffer) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// noDB is a database the drain must not reach in these tests.
type noDB struct{}

func (noDB) Begin(context.Context) (pgx.Tx, error) {
	return nil, errors.New("no database in this test")
}

func drainTestSignals() *securitySignals {
	none := func(string) (string, bool) { return "", false }
	return &securitySignals{
		keys:     keys.Load(keys.Config{Lookup: none, QuietMissing: true}),
		ingester: securitysignal.NewIngester(securitysignal.IngesterConfig{}),
	}
}

func TestSecuritySignalDrainWithoutNATSDoesNotStart(t *testing.T) {
	out := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(out, nil))
	start := time.Now()
	stop := startSecuritySignalDrain(context.Background(), drainTestSignals(), noDB{}, nil,
		func(string) (string, bool) { return "", false }, logger)
	stop()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("start and stop without NATS took %v", elapsed)
	}
	if !strings.Contains(out.text(), "security signal drain not started") {
		t.Fatalf("no line says the drain did not start:\n%s", out.text())
	}
}

func TestSecuredSecuritySignalDrainWaitsForTheConsumerThenAttaches(t *testing.T) {
	s := natstest.Start(t)
	env := s.Lookup(eventsNATSPrefix, natsconn.IdentityMain, map[string]string{eventsNATSURLEnv: s.URL()})
	conn, err := newEventsNATSConn(env, nil)
	if err != nil || conn == nil {
		t.Fatalf("newEventsNATSConn = (%v, %v)", conn, err)
	}
	t.Cleanup(conn.Close)

	out := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	start := time.Now()
	stop := startSecuritySignalDrain(context.Background(), drainTestSignals(), noDB{}, conn, env, logger)
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			stop()
		}
	})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("starting the drain with no consumer blocked for %v; Main must serve meanwhile", elapsed)
	}
	waitForLog(t, out, "cannot attach to the consumer")

	// The bootstrap creates the stream and the consumer: the drain attaches
	// through the MAIN import prefix without a restart.
	s.Bootstrap(t, nil)
	waitForLog(t, out, "attached to the consumer")
	s.RequireNoViolations(t, natsconn.IdentityMain)

	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
		stopped = true
	case <-time.After(10 * time.Second):
		t.Fatal("the drain's stop did not join it")
	}
}

func waitForLog(t *testing.T, out *syncBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(out.text(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("no log line %q in 30s:\n%s", want, out.text())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
