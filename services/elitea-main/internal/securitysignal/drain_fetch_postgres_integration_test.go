package securitysignal

// The drain's pull requests against the real server (the chart's
// permission table, the real bootstrap): a message the server hands to a
// pull request must reach a drain, never wait out the consumer's ack wait.
// A pull request the client stopped listening to while the server could
// still deliver into it (a stop during the fetch) parks what it receives
// until the ack wait ends: with the production 30 s, a delay of that
// signal, a blocked request's detection included.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
)

// freshSigned is m with a new event id, signed again with the fixture key.
func freshSigned(t *testing.T, m failureFixtureMessage) *nats.Msg {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(m.Body), &body); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	body["event_id"] = id
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	msg := &nats.Msg{Subject: m.Subject, Data: data, Header: nats.Header{}}
	msg.Header.Set(HeaderEventID, id)
	msg.Header.Set(HeaderSignatureKeyID, m.KeyID)
	msg.Header.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(
		ed25519.Sign(fixtureKey, FrameSignedBytes(m.KeyID, m.Subject, id, data))))
	return msg
}

// publishBurst publishes n fresh copies of m as fast as the server takes
// them.
func publishBurst(t *testing.T, gw jetstream.JetStream, m failureFixtureMessage, n int) {
	t.Helper()
	for range n {
		msg := freshSigned(t, m)
		if _, err := gw.PublishMsgAsync(msg); err != nil {
			if !errors.Is(err, jetstream.ErrTooManyStalledMsgs) {
				t.Fatalf("burst message: %v", err)
			}
			<-gw.PublishAsyncComplete()
			if _, err := gw.PublishMsgAsync(msg); err != nil {
				t.Fatalf("burst message: %v", err)
			}
		}
	}
	waitAcknowledged(t, gw)
}

// publishAckStall is how long the server may go without acknowledging any
// publish before the burst counts as lost.
const publishAckStall = 30 * time.Second

// waitAcknowledged waits until every async publish was acknowledged. The
// streams sync to disk on every write (the chart's sync_interval: always),
// so how long a burst takes to be acknowledged is the disk's: on a loaded
// runner it can pass any fixed bound while every ack still arrives. What
// fails the test is a stall, no ack at all for publishAckStall, never the
// total time. Wall time is not asserted anywhere in this file.
func waitAcknowledged(t *testing.T, gw jetstream.JetStream) {
	t.Helper()
	done := gw.PublishAsyncComplete()
	pending, progressed := gw.PublishAsyncPending(), time.Now()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
			if now := gw.PublishAsyncPending(); now < pending {
				pending, progressed = now, time.Now()
			} else if time.Since(progressed) > publishAckStall {
				t.Fatalf("the burst was not acknowledged: %d publishes unanswered for %v", now, publishAckStall)
			}
		}
	}
}

// requireNoParkedMessage waits until the drain received want messages and
// its consumer holds nothing (pending or unacked), then fails when any
// message was delivered more than once. A message parked in a pull request
// nobody reads comes back only after the consumer's ack wait (the
// production 30 s): the wait covers it, and the consumer's delivered
// sequence shows it however long the run took. Wall time is never asserted:
// a slow (loaded) run is still a pass when every message was delivered
// once.
func requireNoParkedMessage(t *testing.T, js jetstream.JetStream, d *Drain, want uint64) {
	t.Helper()
	cons := drainConsumer(t, js, d)
	var info *jetstream.ConsumerInfo
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		info = consumerInfo(t, cons)
		if d.Counts()[drainReceived+"/"] >= want && info.NumPending == 0 && info.NumAckPending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("drain %s did not settle its consumer: counts %v, pending %d, ack pending %d, delivered %d",
				d.stream.Label, d.Counts(), info.NumPending, info.NumAckPending, info.Delivered.Consumer)
		}
	}
	c := d.Counts()
	for k, n := range c {
		if k != drainReceived+"/" && k != drainIngested+"/" && k != drainCoalesced+"/" && n > 0 {
			t.Errorf("drain %s counted %s = %d: %v", d.stream.Label, k, n, c)
		}
	}
	// The consumer's delivered sequence counts every delivery, a
	// redelivery included (NumRedelivered counts only the unacked ones);
	// the consumer is new, so each message delivered once is want.
	if info.Delivered.Consumer != want || c[drainReceived+"/"] != want {
		t.Errorf("drain %s: the consumer made %d deliveries and the drain received %d, of %d published; want each delivered once (%v)",
			d.stream.Label, info.Delivered.Consumer, c[drainReceived+"/"], want, c)
	}
}

func drainConsumer(t *testing.T, js jetstream.JetStream, d *Drain) jetstream.Consumer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cons, err := js.Consumer(ctx, d.stream.Name, d.stream.Consumer)
	if err != nil {
		t.Fatal(err)
	}
	return cons
}

func consumerInfo(t *testing.T, cons jetstream.Consumer) *jetstream.ConsumerInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	info, err := cons.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// waitIdle waits until each drain received everything published to it so
// far (sent[n] for drains[n]), its consumer holds nothing pending or
// unacked, and the server holds a pull request of the drain: the drain
// waits in a fetch with nothing to do.
func waitIdle(t *testing.T, js jetstream.JetStream, sent []uint64, drains ...*Drain) {
	t.Helper()
	for n, d := range drains {
		cons := drainConsumer(t, js, d)
		for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(5 * time.Millisecond) {
			info := consumerInfo(t, cons)
			if d.Counts()[drainReceived+"/"] >= sent[n] && info.NumPending == 0 && info.NumAckPending == 0 && info.NumWaiting > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("drain %s never went idle: counts %v, pending %d, ack pending %d, waiting %d",
					d.stream.Label, d.Counts(), info.NumPending, info.NumAckPending, info.NumWaiting)
			}
		}
	}
}

// A burst published while both drains wait in a fetch reaches them in
// full: every message is delivered once, none is delivered into a pull
// request nobody reads (it would come back after the ack wait, as a
// redelivery).
func TestABurstDuringAFetchWaitsOutNoAckWait(t *testing.T) {
	_, injection, refusal := loadFailureFixture(t)
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	pool := newLedgerPool(t, 8)
	gw := gatewayJetStream(t, s)
	js := mainJetStream(t, s)
	content, volume := bindBoth(t, js, pool, NewIngester(IngesterConfig{Keys: testKeys()}))

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); runBoth(ctx, content, volume) }()
	defer func() { cancel(); <-stopped }()

	const rounds, perRound = 3, 400
	for round := range uint64(rounds) {
		waitIdle(t, js, []uint64{round * perRound / 4, round * perRound}, content, volume)
		publishBurst(t, gw, refusal, perRound)
		publishBurst(t, gw, injection, perRound/4)
	}
	requireNoParkedMessage(t, js, volume, rounds*perRound)
	requireNoParkedMessage(t, js, content, rounds*perRound/4)
	s.RequireNoViolations(t, natsconn.IdentityMain)
}

// A fetch stopped while a message is on its way to it returns at once, and
// that message reaches the next fetch at once, not after the ack wait: each
// round stops the waiting fetch right as the server hands it a message.
// The consumers keep the production ack wait (30 s), so a parked message
// cannot arrive inside a round's deadline.
func TestAFetchStoppedWhileAMessageArrivesHandsItBack(t *testing.T) {
	_, injection, refusal := loadFailureFixture(t)
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	gw := gatewayJetStream(t, s)
	js := mainJetStream(t, s)

	for _, c := range []struct {
		stream GatewaySignalStream
		msg    failureFixtureMessage
	}{{ContentSignalStream, injection}, {VolumeSignalStream, refusal}} {
		t.Run(c.stream.Label, func(t *testing.T) {
			bctx, bcancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer bcancel()
			cons, err := js.Consumer(bctx, c.stream.Name, c.stream.Consumer)
			if err != nil {
				t.Fatal(err)
			}
			f := &jsDrainFetcher{cons: cons}
			ackAll := func(msgs []DrainMessage) {
				for _, m := range msgs {
					if err := m.Ack(); err != nil {
						t.Fatal(err)
					}
				}
			}
			const rounds = 25
			missed := 0
			defer func() {
				t.Logf("%d of %d stopped fetches missed their message; each came back at once", missed, rounds)
			}()
			for round := range rounds {
				fctx, stop := context.WithCancel(context.Background())
				type result struct {
					msgs []DrainMessage
					err  error
				}
				done := make(chan result, 1)
				go func() {
					msgs, err := f.Fetch(fctx)
					done <- result{msgs, err}
				}()
				// The fetch waits for one message once the server holds a
				// pull request of its subscription (bounded: a stale request
				// of an earlier round can stand in for it, and the round
				// goes on).
				for deadline := time.Now().Add(2 * time.Second); numWaiting(t, cons) == 0 && time.Now().Before(deadline); {
					time.Sleep(5 * time.Millisecond)
				}
				pctx, pcancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, err := gw.PublishMsg(pctx, freshSigned(t, c.msg))
				pcancel()
				if err != nil {
					t.Fatal(err)
				}
				stopAt := time.Now()
				stop()
				var got result
				select {
				case got = <-done:
				case <-time.After(5 * time.Second):
					t.Fatalf("round %d: the stopped fetch did not return within 5 s", round)
				}
				if took := time.Since(stopAt); took > time.Second {
					t.Errorf("round %d: the stopped fetch returned %v after the stop", round, took)
				}
				ackAll(got.msgs)
				if len(got.msgs) == 1 {
					continue
				}
				// It missed the stopped fetch: the next one gets it now.
				missed++
				deadline := time.Now().Add(10 * time.Second)
				var next []DrainMessage
				for len(next) == 0 && time.Now().Before(deadline) {
					// As a drain does: each fetch ends at its first message
					// or after drainFetchWait idle.
					if next, err = f.Fetch(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				if len(next) != 1 {
					t.Fatalf("round %d: the message delivered as its fetch stopped did not come back within 10 s (got %d)", round, len(next))
				}
				ackAll(next)
			}
		})
	}
	s.RequireNoViolations(t, natsconn.IdentityMain)
}

// numWaiting is the pull requests the server holds for cons.
func numWaiting(t *testing.T, cons jetstream.Consumer) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	info, err := cons.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return info.NumWaiting
}

// countingFetcher counts fetches and forwards Close.
type countingFetcher struct {
	inner   *jsDrainFetcher
	fetches atomic.Int64
}

func (c *countingFetcher) Fetch(ctx context.Context) ([]DrainMessage, error) {
	c.fetches.Add(1)
	return c.inner.Fetch(ctx)
}

func (c *countingFetcher) Close() { c.inner.Close() }

var _ drainFetchCloser = (*countingFetcher)(nil)

// An idle drain does not spin: each fetch waits drainFetchWait for a first
// message, and the server holds at most the one pull request of its
// subscription. A busy loop would show as many fetches per wait.
func TestAnIdleDrainDoesNotSpin(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	pool := newLedgerPool(t, 4)
	js := mainJetStream(t, s)
	cons := drainConsumer(t, js, &Drain{stream: ContentSignalStream})
	f := &countingFetcher{inner: &jsDrainFetcher{cons: cons}}
	d, err := NewDrain(DrainConfig{Fetch: f, DB: pool, Ingester: NewIngester(IngesterConfig{Keys: testKeys()}),
		Verifier: NewSignatureVerifier(VerifierConfig{Keys: staticGatewayKeys{{ID: "sign-test", Key: fixtureKey.Public().(ed25519.PublicKey)}}})})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); d.Run(ctx) }()
	const waits = 2
	time.Sleep(waits*drainFetchWait + drainFetchWait/2)
	if n := consumerInfo(t, cons).NumWaiting; n > 1 {
		t.Errorf("the server holds %d pull requests of an idle drain, want at most 1", n)
	}
	cancel()
	<-stopped
	// The first fetch, one per elapsed wait, and the one the stop ended.
	if n := f.fetches.Load(); n > waits+2 {
		t.Errorf("an idle drain fetched %d times in %d waits of %v: it spins", n, waits, drainFetchWait)
	}
}

// A drain whose consumer is gone (JetStream state lost with a server
// restart) returns, so its supervisor binds again, instead of waiting on
// its subscription forever.
func TestADrainReturnsWhenItsConsumerIsGone(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	pool := newLedgerPool(t, 4)
	js := mainJetStream(t, s)
	_, volume := bindBoth(t, js, pool, NewIngester(IngesterConfig{Keys: testKeys()}))
	stopped := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { defer close(stopped); volume.Run(ctx) }()
	waitIdle(t, js, []uint64{0}, volume)
	s.ResetJetStream(t)
	select {
	case <-stopped:
	case <-time.After(2 * time.Minute):
		t.Fatalf("the drain still runs two minutes after its consumer is gone (counts %v)", volume.Counts())
	}
}
