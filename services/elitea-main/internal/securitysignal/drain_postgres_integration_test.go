package securitysignal

// The gateway signal drain end to end (E1.8, #2349): a nats-server started
// from the NATS chart's own permission table after the real bootstrap.sh
// created the stream and the consumer (libs/go/natsconn/natstest), and a
// PostgreSQL built from the migration corpus (newLedgerPool). The gateway
// identity publishes signed signals while no drain runs ("Main is down");
// Main's drain, bound through the MAIN import prefix, then stores each one
// once. A restart that redelivers them stores nothing new.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type staticGatewayKeys []GatewayPublicKey

func (k staticGatewayKeys) GatewayVerifyKeys() ([]GatewayPublicKey, error) { return k, nil }

// lostAckFetcher loses every ack: the commit happened, the ack did not
// reach the server, so the message stays ack pending. Redeliver, called
// once its drain has stopped, stands for the consumer's ack wait running
// out: it hands each such message back for immediate redelivery.
//
// The redelivery is not sent while the drain runs. A nak there redelivers
// at once, over and over, so when the drain stops one delivery is nearly
// always on its way to the pull subscription it closes; a delivery that
// reaches Main's side after the unsubscribe has nowhere to go, and the
// server, which counts it delivered, sends it again only after the ack wait
// (30 s), as long as the test's whole wait for it.
//
// A redelivery to a drain that is still running (a duplicate inside one
// run) is covered by TestDrainIngestsAndAcksAfterTheCommit and, against
// the real database, by the failure-modes test's late stream messages.
type lostAckFetcher struct {
	inner DrainFetcher
	lost  *lostAcks
}

// lostAcks holds the messages whose ack was lost, one per stream sequence
// (a drain that outlived the ack wait acks the server's redelivery too);
// the drain's goroutine adds, the test reads after the drain stopped.
type lostAcks struct {
	mu   sync.Mutex
	msgs map[uint64]DrainMessage
}

func newLostAckFetcher(inner DrainFetcher) lostAckFetcher {
	return lostAckFetcher{inner: inner, lost: &lostAcks{msgs: map[uint64]DrainMessage{}}}
}

type lostAckMsg struct {
	DrainMessage
	lost *lostAcks
}

func (m lostAckMsg) Ack() error {
	meta, err := m.Metadata()
	if err != nil {
		return err
	}
	m.lost.mu.Lock()
	defer m.lost.mu.Unlock()
	// The latest delivery's reply subject is the one the server honours.
	m.lost.msgs[meta.Sequence.Stream] = m.DrainMessage
	return nil
}

// Close forwards to the wrapped fetcher (Drain.Run closes its fetcher).
func (f lostAckFetcher) Close() {
	if c, ok := f.inner.(drainFetchCloser); ok {
		c.Close()
	}
}

func (f lostAckFetcher) Fetch(ctx context.Context) ([]DrainMessage, error) {
	msgs, err := f.inner.Fetch(ctx)
	for n, m := range msgs {
		msgs[n] = lostAckMsg{DrainMessage: m, lost: f.lost}
	}
	return msgs, err
}

// Redeliver naks every message whose ack was lost, for immediate
// redelivery, flushes js's connection (the one the messages came on) so the
// server has the naks before the next drain starts, and returns how many
// messages it handed back. Call it after the drain's Run returned: no
// delivery is then on its way to the drain.
func (f lostAckFetcher) Redeliver(t *testing.T, js jetstream.JetStream) int {
	t.Helper()
	f.lost.mu.Lock()
	defer f.lost.mu.Unlock()
	for _, m := range f.lost.msgs {
		if err := m.NakWithDelay(0); err != nil {
			t.Fatalf("hand back a message whose ack was lost: %v", err)
		}
	}
	if err := js.Conn().FlushTimeout(5 * time.Second); err != nil {
		t.Fatalf("flush the naks of the lost acks: %v", err)
	}
	n := len(f.lost.msgs)
	clear(f.lost.msgs)
	return n
}

func TestDrainIngestsSignalsPublishedWhileMainWasDownOnce(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	op := func() context.Context {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		t.Cleanup(cancel)
		return c
	}

	// The gateway publishes three signed signals; no drain runs.
	priv := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	gw, err := jetstream.New(dialAs(t, s, natsconn.IdentityGateway))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	ids := make([]string, 3)
	for n := range ids {
		ids[n] = fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-%012x", 0xd0+n)
		// A distinct agent each, so no two fold into one coalescing window.
		body := fmt.Sprintf(`{"v":1,"event_id":%q,"type":"content.provider_refusal","disposition":"blocked","application_id":%q,"time":%q,"origin":"server"}`,
			ids[n], objectids.ApplicationIDFromTestNumber(uint64(1001+n)).String(), now.Format(time.RFC3339Nano))
		subject := GatewaySignalSubject("content.provider_refusal")
		msg := &nats.Msg{Subject: subject, Data: []byte(body), Header: nats.Header{}}
		msg.Header.Set(HeaderEventID, ids[n])
		msg.Header.Set(HeaderSignatureKeyID, "gw-1")
		msg.Header.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(
			ed25519.Sign(priv, FrameSignedBytes("gw-1", subject, ids[n], []byte(body)))))
		if _, err := gw.PublishMsg(op(), msg); err != nil {
			t.Fatalf("publish as the gateway: %v\nserver log:\n%s", err, s.Log())
		}
	}

	js, err := jetstream.NewWithAPIPrefix(dialAs(t, s, natsconn.IdentityMain), natsconn.MainGatewayJSAPIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	ingester := NewIngester(IngesterConfig{Keys: testKeys()})
	verifier := NewSignatureVerifier(VerifierConfig{Keys: staticGatewayKeys{{ID: "gw-1", Key: priv.Public().(ed25519.PublicKey)}}})
	stored := func() int {
		return countSignals(t, pool, `event_id = ANY($1::uuid[])`, ids)
	}
	// The wait outlasts two of the consumer's AckWaits: delivery is at
	// least once, and a delivery lost between the server and the drain (a
	// loaded runner) comes back only when its AckWait runs out. A deadline
	// of one AckWait raced that redelivery and failed with nothing counted.
	ackWait := consumerAckWait(t, js)
	runUntil := func(d *Drain, cond func() bool) {
		t.Helper()
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); d.Run(rctx) }()
		deadline := time.Now().Add(2*ackWait + 15*time.Second)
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

	// Main starts: the drain binds and stores each signal. Its acks are
	// lost, so every message comes back once it stopped.
	cons, err := js.Consumer(op(), natsconn.SecuritySignalStream, natsconn.SecuritySignalConsumer)
	if err != nil {
		t.Fatalf("bind as elitea-main: %v\nserver log:\n%s", err, s.Log())
	}
	lost := newLostAckFetcher(&jsDrainFetcher{cons: cons})
	first, err := NewDrain(DrainConfig{Fetch: lost, DB: pool, Ingester: ingester, Verifier: verifier})
	if err != nil {
		t.Fatal(err)
	}
	runUntil(first, func() bool { return stored() == len(ids) })
	if c := first.Counts(); c["ingested/"] != uint64(len(ids)) {
		t.Fatalf("first run counts %v, want %d ingested", c, len(ids))
	}
	if n := lost.Redeliver(t, js); n != len(ids) {
		t.Fatalf("%d acks lost, want %d", n, len(ids))
	}

	// Main restarts: the real bind, the redeliveries are duplicates, no
	// second row, and the consumer is empty.
	second, err := BindGatewaySignalDrain(op(), js, DrainConfig{DB: pool, Ingester: ingester, Verifier: verifier})
	if err != nil {
		t.Fatal(err)
	}
	runUntil(second, func() bool { return second.Counts()["duplicate/"] == uint64(len(ids)) })
	if n := stored(); n != len(ids) {
		t.Fatalf("after the redelivery %d rows, want %d (one per event id)", n, len(ids))
	}
	info, err := cons.Info(op())
	if err != nil {
		t.Fatal(err)
	}
	if info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("pending %d, ack pending %d; want both 0", info.NumPending, info.NumAckPending)
	}
	s.RequireNoViolations(t, natsconn.IdentityMain)
}

// consumerAckWait is the AckWait the bootstrap gave the signal consumer.
func consumerAckWait(t *testing.T, js jetstream.JetStream) time.Duration {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cons, err := js.Consumer(ctx, natsconn.SecuritySignalStream, natsconn.SecuritySignalConsumer)
	if err != nil {
		t.Fatalf("bind the consumer for its AckWait: %v", err)
	}
	info, err := cons.Info(ctx)
	if err != nil {
		t.Fatalf("read the consumer's AckWait: %v", err)
	}
	if info.Config.AckWait <= 0 {
		t.Fatalf("the consumer has no AckWait (%v)", info.Config.AckWait)
	}
	return info.Config.AckWait
}
