package signalpub

// The gateway half of the Flood verification row with a FULL volume stream
// (ADR-0058 E1.20b, #2653, AC 2): on a nats-server started from the chart's
// own configuration with a small volume byte limit, the volume stream is
// filled until it refuses. Then 100 000 rate-limit refusals of one user fold
// into one message per second (fake clock) that the full stream refuses,
// and a blocked injection of another user, published in the middle of the
// flood, is acknowledged by the signal stream. Every refused refusal is
// counted, as many as its message stood for, under the stream label
// "volume". The Main half (the injection reaches the test SIEM) is
// services/elitea-main/internal/securitysignal/flood_postgres_integration_test.go.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	natspkg "github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/infra/nats"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// ackedTransport passes each publish to the gateway's client and records the
// event ids the stream acknowledged.
type ackedTransport struct {
	next  Transport
	mu    sync.Mutex
	acked map[string]string // event id -> subject
}

func (a *ackedTransport) PublishSignal(ctx context.Context, msg *nats.Msg) error {
	err := a.next.PublishSignal(ctx, msg)
	if err == nil {
		a.mu.Lock()
		a.acked[msg.Header.Get(HeaderEventID)] = msg.Subject
		a.mu.Unlock()
	}
	return err
}

func (a *ackedTransport) subject(id EventID) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.acked[string(id)]
	return s, ok
}

func TestAFullVolumeStreamRefusesTheFoldedFloodAndNeverTheDetection(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, map[string]string{"NATS_SIGNALS_VOLUME_MAX_BYTES": fmt.Sprint(16 * 1024)})
	m := s.Material(natsconn.IdentityGateway)
	cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	client, err := natspkg.Connect(cctx, natspkg.Config{URL: s.URL(), TLSCAFile: m.CAFile, TLSCertFile: m.CertFile, TLSKeyFile: m.KeyFile})
	cancel()
	if err != nil {
		t.Fatalf("connect as the gateway: %v\nserver log:\n%s", err, s.Log())
	}
	t.Cleanup(client.Close)

	// Fill the volume stream until it refuses (discard new).
	nc, err := nats.Connect(s.URL(), nats.CustomInboxPrefix(natsconn.InboxPrefix(natsconn.IdentityGateway)),
		nats.Secure(natsconn.BaseTLSConfig()), nats.ClientTLSConfig(m.ClientCertificate, m.RootCAs))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	limited := Type("resource.rate_limited")
	filler := []byte(strings.Repeat("x", 1024))
	full := false
	for i := 0; i < 4096 && !full; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := js.Publish(ctx, limited.Subject(), filler, jetstream.WithMsgID(uuid.NewString()))
		cancel()
		full = err != nil
	}
	if !full {
		t.Fatal("the volume stream never refused a publish; its byte limit is not in effect")
	}

	tr := &ackedTransport{next: client, acked: map[string]string{}}
	clock := newFakeClock()
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, Clock: clock.Now, FlushInterval: -1})
	failedBefore := metrics.SignalPublishFailedValue(string(limited))

	const total, seconds = 100_000, 10
	injection := testSignal(t, 900_000, "content.prompt_injection")
	injection.UserID = objectids.UserIDFromTestNumber(9)
	for sec := range seconds {
		for n := range total / seconds {
			p.Publish(refusal(t, sec*total+n, 8, 42))
			if sec == seconds/2 && n == 0 {
				p.Publish(injection)
			}
		}
		clock.advance(time.Second)
		p.Flush()
	}
	waitFor(t, func() bool { return countOf(p.Failed(), string(limited), ReasonRefused) == total })

	subject, ok := tr.subject(injection.EventID)
	if !ok {
		t.Fatalf("the blocked injection was not acknowledged under the flood: failed %+v dropped %+v", p.Failed(), p.Dropped())
	}
	if subject != Type("content.prompt_injection").Subject() || !strings.HasPrefix(subject, SubjectPrefix) {
		t.Fatalf("the injection went to %s, want the signal stream", subject)
	}
	if d := p.Dropped(); len(d) != 0 {
		t.Fatalf("drops: %+v", d)
	}
	// The labelled family counts every refused refusal under stream=volume.
	if got := metrics.SignalPublishFailedValue(string(limited)) - failedBefore; got != total {
		t.Fatalf("%s{type=%q,stream=%q} moved by %d, want %d", MetricPublishFailed, limited, limited.Stream(), got, total)
	}
	if limited.Stream() != natsconn.SecuritySignalVolumeStreamLabel {
		t.Fatalf("rate-limit refusals route to %q", limited.Stream())
	}
	s.RequireNoViolations(t, natsconn.IdentityGateway)
}
