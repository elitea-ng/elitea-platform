package securitysignal

// The second drain, of the gateway's volume stream (ADR-0058 E1.20a,
// #2569): a flood of volume-type refusals on it never holds back the
// content stream's drain; the decoder admits the volume subject only for the
// types the route table sends there; the volume drain checks a signed
// signal's age against the content stream's max_age, at the boundary.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// signedTypedMsg builds a message of signalType on subject, signed as the
// gateway signs it, with its event time at.
func signedTypedMsg(ev *events, id, signalType, subject string, at time.Time) *fakeMsg {
	body := `{"v":1,"event_id":"` + id + `","type":"` + signalType + `","disposition":"throttled","project_id":"00000000-0000-0000-0000-000000000042","time":"` +
		at.Format(time.RFC3339Nano) + `","origin":"server"}`
	sig := ed25519.Sign(drainSigningKey, FrameSignedBytes("gw-1", subject, id, []byte(body)))
	h := nats.Header{}
	h.Set(HeaderEventID, id)
	h.Set(HeaderSignatureKeyID, "gw-1")
	h.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(sig))
	return &fakeMsg{id: id, subject: subject, header: h, data: []byte(body), delivered: 1, ev: ev}
}

// floodFetcher hands out a full batch of fresh volume messages on every
// fetch, forever: a sustained flood.
type floodFetcher struct {
	ev *events
	n  atomic.Int64
}

func (f *floodFetcher) Fetch(ctx context.Context) ([]DrainMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]DrainMessage, drainBatchSize)
	for i := range out {
		id := fmt.Sprintf("0193a1b2-c3d4-7e5f-9a9b-%012x", f.n.Add(1))
		out[i] = signedTypedMsg(f.ev, id, "resource.rate_limited", GatewayRoutedSubject("resource.rate_limited"), drainNow.Add(-time.Minute))
	}
	return out, nil
}

// slowVolumeIngester is one ingest shared by both drains, as in Main: a
// volume batch takes a while (a database busy with the flood), a content
// batch does not. The wait is outside any lock both drains share.
type slowVolumeIngester struct {
	inner   *fakeIngester
	delay   time.Duration
	volumes atomic.Int64
}

func (s *slowVolumeIngester) DigestKeyReady() bool { return s.inner.DigestKeyReady() }

func (s *slowVolumeIngester) IngestBatch(ctx context.Context, tx pgx.Tx, inputs []Input) ([]BatchResult, error) {
	if len(inputs) > 0 && strings.HasPrefix(inputs[0].Type, "resource.") {
		s.volumes.Add(int64(len(inputs)))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(s.delay):
		}
	}
	return s.inner.IngestBatch(ctx, tx, inputs)
}

// TestVolumeFloodDoesNotStarveTheContentDrain: the volume drain is busy
// with an endless flood the whole time; a content.prompt_injection on the
// content stream is still ingested and acked within a short bound, by the
// content drain, through the same ingest and the same verifier.
func TestVolumeFloodDoesNotStarveTheContentDrain(t *testing.T) {
	ev := &events{}
	keys := &testGatewayKeys{pub: drainSigningKey.Public().(ed25519.PublicKey)}
	logger := slog.New(slog.DiscardHandler)
	verifier := NewSignatureVerifier(VerifierConfig{Keys: keys, Logger: logger, Now: func() time.Time { return drainNow }})
	ing := &slowVolumeIngester{inner: newFakeIngester(ev), delay: 20 * time.Millisecond}
	metrics := NewSignalMetrics(nil)
	now := func() time.Time { return drainNow }

	volume, err := NewDrain(DrainConfig{Stream: VolumeSignalStream, Fetch: &floodFetcher{ev: ev}, DB: fakeDB{ev: ev},
		Ingester: ing, Verifier: verifier, Metrics: metrics, Logger: logger, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	contentFetch := &queueFetcher{}
	content, err := NewDrain(DrainConfig{Stream: ContentSignalStream, Fetch: contentFetch, DB: fakeDB{ev: ev},
		Ingester: ing, Verifier: verifier, Metrics: metrics, Logger: logger, Now: now})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, d := range []*Drain{volume, content} {
		wg.Add(1)
		go func() { defer wg.Done(); d.Run(ctx) }()
	}
	defer func() { cancel(); wg.Wait() }()

	// The flood is under way before the content signal arrives.
	for deadline := time.Now().Add(5 * time.Second); ing.volumes.Load() < 2*drainBatchSize; {
		if time.Now().After(deadline) {
			t.Fatal("the volume flood did not start")
		}
		time.Sleep(time.Millisecond)
	}
	msg := signedMsg(ev, 1, nil) // content.prompt_injection on the content subject
	start := time.Now()
	contentFetch.push(msg)
	for {
		if state, _ := msg.state(); state == "ack" {
			break
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("the content signal waited %v behind the volume flood; counts %v", time.Since(start), content.Counts())
		}
		time.Sleep(time.Millisecond)
	}
	ing.inner.storedOnce(t, msg.id)
	if c := content.Counts(); c["ingested/"] != 1 {
		t.Fatalf("content drain counts %v, want one ingested", c)
	}
	if c := volume.Counts(); c["received/"] == 0 || c["ingested/"] == 0 {
		t.Fatalf("volume drain counts %v: the flood was not drained by its own loop", c)
	}
	// Each drain reports its own lag source.
	_ = metrics.Lag(LagSourceGatewayStream)
	_ = metrics.Lag(LagSourceGatewayVolumeStream)
}

// The decoder admits the volume subject only for a type the route table
// sends there; the content subject stays valid for every type (a gateway
// that predates the volume stream, during a rolling upgrade).
func TestDecodeAdmitsTheVolumeSubjectOnlyForVolumeTypes(t *testing.T) {
	at := drainNow.Add(-time.Minute)
	for _, c := range []struct {
		typ, subject string
		ok           bool
	}{
		{"resource.rate_limited", "gateway.security.volume.v1.resource_rate_limited", true},
		{"resource.budget_exceeded", "gateway.security.volume.v1.resource_budget_exceeded", true},
		{"access.authn_failed", "gateway.security.volume.v1.access_authn_failed", true},
		{"resource.rate_limited", "gateway.security.signal.v1.resource_rate_limited", true},
		{"content.prompt_injection", "gateway.security.signal.v1.content_prompt_injection", true},
		{"content.prompt_injection", "gateway.security.volume.v1.content_prompt_injection", false},
		{"content.secret", "gateway.security.volume.v1.content_secret", false},
		{"egress.host_refused", "gateway.security.volume.v1.egress_host_refused", false},
		{"resource.rate_limited", "gateway.security.volume.v1.resource_budget_exceeded", false},
	} {
		const id = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a61"
		body := `{"v":1,"event_id":"` + id + `","type":"` + c.typ + `","disposition":"throttled","time":"` + at.Format(time.RFC3339Nano) + `","origin":"server"}`
		_, err := DecodeGatewaySignal(c.subject, id, []byte(body))
		var de *DecodeError
		switch {
		case c.ok && err != nil:
			t.Errorf("%s on %s refused: %v", c.typ, c.subject, err)
		case !c.ok && (!errors.As(err, &de) || de.Field != "subject"):
			t.Errorf("%s on %s: err %v, want a subject refusal", c.typ, c.subject, err)
		}
	}
}

// The volume drain checks a signed signal's age against the content
// stream's max_age (the one window Main is told; the chart refuses a volume
// max_age above it), plus the skew: one second inside is ingested, one
// second outside is terminated as expired.
func TestVolumeDrainAgeCheckAtTheBoundary(t *testing.T) {
	const maxAge = 24 * time.Hour
	edge := drainNow.Add(-maxAge - gatewaySignalSkew)
	for _, c := range []struct {
		name   string
		at     time.Time
		result string
	}{
		{"one second inside", edge.Add(time.Second), "ack"},
		{"exactly at the edge", edge, "ack"},
		{"one second outside", edge.Add(-time.Second), "term"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ev := &events{}
			keys := &testGatewayKeys{pub: drainSigningKey.Public().(ed25519.PublicKey)}
			logger := slog.New(slog.DiscardHandler)
			d, err := NewDrain(DrainConfig{Stream: VolumeSignalStream, Fetch: &queueFetcher{}, DB: fakeDB{ev: ev},
				Ingester: newFakeIngester(ev), MaxAge: maxAge, Logger: logger, Now: func() time.Time { return drainNow },
				Verifier: NewSignatureVerifier(VerifierConfig{Keys: keys, Logger: logger, Now: func() time.Time { return drainNow }})})
			if err != nil {
				t.Fatal(err)
			}
			m := signedTypedMsg(ev, "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a62", "resource.rate_limited",
				GatewayRoutedSubject("resource.rate_limited"), c.at)
			d.process(context.Background(), []DrainMessage{m})
			if state, _ := m.state(); state != c.result {
				t.Fatalf("settled %q, want %q; counts %v", state, c.result, d.Counts())
			}
			if c.result == "term" && d.Counts()["terminated/"+AgeExpired] != 1 {
				t.Fatalf("counts %v, want one terminated/%s", d.Counts(), AgeExpired)
			}
		})
	}
}

// The volume consumer must be filtered to exactly the volume subjects.
func TestVolumeConsumerShapeIsChecked(t *testing.T) {
	if err := VolumeSignalStream.verifyConsumer(volumeConsumerConfig(VolumeSignalStream.Subjects)); err != nil {
		t.Fatalf("the bootstrap's volume consumer was refused: %v", err)
	}
	if err := VolumeSignalStream.verifyConsumer(volumeConsumerConfig(ContentSignalStream.Subjects)); err == nil {
		t.Fatal("a volume consumer filtered to the content subjects was accepted")
	}
	if err := ContentSignalStream.verifyConsumer(volumeConsumerConfig(VolumeSignalStream.Subjects)); err == nil {
		t.Fatal("a content consumer filtered to the volume subjects was accepted")
	}
}

func volumeConsumerConfig(filter string) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{Durable: "x", FilterSubject: filter, AckPolicy: jetstream.AckExplicitPolicy}
}
