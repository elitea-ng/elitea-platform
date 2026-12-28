package securitysignal

// The second drain end to end (ADR-0058 E1.20a, #2569): the gateway identity
// publishes a signed resource.rate_limited on the volume stream
// GATEWAY_SECURITY_SIGNALS_VOLUME (a nats-server started from the chart's
// own permission table after the real bootstrap.sh), Main's volume drain,
// bound through the MAIN import prefix, stores it once, and a redelivery
// (the ack lost, then a restart) stores nothing new. Main may bind, pull and
// ack the volume consumer and may not publish on the volume subject.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
)

func TestVolumeDrainIngestsARateLimitOnceAlsoWhenRedelivered(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	op := func() context.Context {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		t.Cleanup(cancel)
		return c
	}

	priv := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	gw, err := jetstream.New(dialAs(t, s, natsconn.IdentityGateway))
	if err != nil {
		t.Fatal(err)
	}
	const id = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4b01"
	now := time.Now().UTC().Truncate(time.Millisecond)
	body := `{"v":1,"event_id":"` + id + `","type":"resource.rate_limited","disposition":"throttled",` +
		`"detector":{"component":"gateway-admission","name":"rate_limit","type":"rate_limit"},"project_id":"00000000-0000-0000-0000-000000000042",` +
		`"stage":"admission","time":"` + now.Format(time.RFC3339Nano) + `","origin":"server"}`
	subject := GatewayRoutedSubject("resource.rate_limited")
	if subject != "gateway.security.volume.v1.resource_rate_limited" {
		t.Fatalf("resource.rate_limited routes to %s", subject)
	}
	msg := &nats.Msg{Subject: subject, Data: []byte(body), Header: nats.Header{}}
	msg.Header.Set(HeaderEventID, id)
	msg.Header.Set(HeaderSignatureKeyID, "gw-1")
	msg.Header.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(
		ed25519.Sign(priv, FrameSignedBytes("gw-1", subject, id, []byte(body)))))
	ack, err := gw.PublishMsg(op(), msg)
	if err != nil {
		t.Fatalf("publish as the gateway: %v\nserver log:\n%s", err, s.Log())
	}
	if ack.Stream != natsconn.SecuritySignalVolumeStream {
		t.Fatalf("stored in %s, want %s", ack.Stream, natsconn.SecuritySignalVolumeStream)
	}

	mainConn := dialAs(t, s, natsconn.IdentityMain)
	js, err := jetstream.NewWithAPIPrefix(mainConn, natsconn.MainGatewayJSAPIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	ingester := NewIngester(IngesterConfig{Keys: testKeys()})
	verifier := NewSignatureVerifier(VerifierConfig{Keys: staticGatewayKeys{{ID: "gw-1", Key: priv.Public().(ed25519.PublicKey)}}})
	stored := func() int {
		return countSignals(t, pool, `event_id = $1::uuid AND signal_type = 'resource.rate_limited'`, id)
	}
	runUntil := func(d *Drain, cond func() bool) {
		t.Helper()
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); d.Run(rctx) }()
		deadline := time.Now().Add(30 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				seen := d.Counts()
				cancel()
				<-done
				t.Fatalf("condition not reached; drain counts %v at the deadline, %v once it stopped\nserver log:\n%s",
					seen, d.Counts(), s.Log())
			}
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
		<-done
	}

	// The first run's ack is lost: the message comes back once it stopped
	// (lostAckFetcher says why not while it runs).
	cons, err := js.Consumer(op(), natsconn.SecuritySignalVolumeStream, natsconn.SecuritySignalVolumeConsumer)
	if err != nil {
		t.Fatalf("bind the volume consumer as elitea-main: %v\nserver log:\n%s", err, s.Log())
	}
	lost := newLostAckFetcher(&jsDrainFetcher{cons: cons})
	first, err := NewDrain(DrainConfig{Stream: VolumeSignalStream, Fetch: lost,
		DB: pool, Ingester: ingester, Verifier: verifier})
	if err != nil {
		t.Fatal(err)
	}
	runUntil(first, func() bool { return stored() == 1 })
	if n := lost.Redeliver(t, js); n != 1 {
		t.Fatalf("%d acks lost, want 1 (first run counts %v)", n, first.Counts())
	}

	// A restart: the real bind of the volume stream; the redelivery is a
	// duplicate and the consumer ends empty.
	second, err := BindGatewaySignalDrain(op(), js, DrainConfig{Stream: VolumeSignalStream, DB: pool, Ingester: ingester, Verifier: verifier})
	if err != nil {
		t.Fatal(err)
	}
	runUntil(second, func() bool { return second.Counts()["duplicate/"] >= 1 })
	if n := stored(); n != 1 {
		t.Fatalf("%d ledger rows for the event id, want one", n)
	}
	info, err := cons.Info(op())
	if err != nil {
		t.Fatal(err)
	}
	if info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("pending %d, ack pending %d; want both 0", info.NumPending, info.NumAckPending)
	}
	s.RequireNoViolations(t, natsconn.IdentityMain)

	// Main may not publish on the volume subject, nor create a consumer on
	// the volume stream.
	_ = mainConn.Publish(subject, []byte(`{}`))
	_ = mainConn.Flush()
	s.RequireViolation(t, natsconn.IdentityMain, "Publish", subject)
	if _, err := js.CreateOrUpdateConsumer(op(), natsconn.SecuritySignalVolumeStream,
		jetstream.ConsumerConfig{Durable: "rogue", FilterSubject: natsconn.SecuritySignalVolumeSubjects}); err == nil {
		t.Error("elitea-main created a consumer on the volume stream")
	}
}
