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
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
)

// shortAckWait is the consumers' ack wait in these tests: a message parked
// in a dead pull request comes back after it, as a redelivery.
const shortAckWait = 2 * time.Second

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
	select {
	case <-gw.PublishAsyncComplete():
	case <-time.After(30 * time.Second):
		t.Fatal("the burst was not acknowledged")
	}
}

// requireNoParkedMessage fails when the drain received a message more than
// once or left anything on its consumer.
func requireNoParkedMessage(t *testing.T, js jetstream.JetStream, d *Drain, want uint64) {
	t.Helper()
	c := d.Counts()
	for k, n := range c {
		if k != drainReceived+"/" && k != drainIngested+"/" && k != drainCoalesced+"/" && n > 0 {
			t.Errorf("drain %s counted %s = %d: %v", d.stream.Label, k, n, c)
		}
	}
	if c[drainReceived+"/"] != want {
		t.Errorf("drain %s received %d deliveries of %d messages: a message waited out the ack wait (%v)",
			d.stream.Label, c[drainReceived+"/"], want, c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cons, err := js.Consumer(ctx, d.stream.Name, d.stream.Consumer)
	if err != nil {
		t.Fatal(err)
	}
	info, err := cons.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.NumRedelivered != 0 || info.NumAckPending != 0 || info.NumPending != 0 {
		t.Errorf("consumer %s: redelivered %d, ack pending %d, pending %d; want all 0",
			d.stream.Consumer, info.NumRedelivered, info.NumAckPending, info.NumPending)
	}
}

// waitReceived waits until each drain received its share, or fails.
func waitReceived(t *testing.T, within time.Duration, want uint64, drains ...*Drain) {
	t.Helper()
	deadline := time.Now().Add(within)
	for _, d := range drains {
		for d.Counts()[drainReceived+"/"] < want {
			if time.Now().After(deadline) {
				t.Fatalf("drain %s received %v of %d within %v", d.stream.Label, d.Counts(), want, within)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func shortAckWaitServer(t *testing.T) *natstest.Server {
	t.Helper()
	s := natstest.Start(t)
	s.Bootstrap(t, map[string]string{
		"NATS_SIGNALS_ACK_WAIT":        shortAckWait.String(),
		"NATS_SIGNALS_VOLUME_ACK_WAIT": shortAckWait.String(),
	})
	return s
}

// A burst published while both drains wait in a fetch reaches them in
// full: no message is delivered into a pull request nobody reads.
func TestABurstDuringAFetchWaitsOutNoAckWait(t *testing.T) {
	_, injection, refusal := loadFailureFixture(t)
	s := shortAckWaitServer(t)
	pool := newLedgerPool(t, 8)
	gw := gatewayJetStream(t, s)
	js := mainJetStream(t, s)
	content, volume := bindBoth(t, js, pool, NewIngester(IngesterConfig{Keys: testKeys()}))

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); runBoth(ctx, content, volume) }()
	defer func() { cancel(); <-stopped }()

	const rounds, perRound = 3, 400
	for range rounds {
		// Let both drains go idle (waiting in a fetch), then burst.
		time.Sleep(300 * time.Millisecond)
		publishBurst(t, gw, refusal, perRound)
		publishBurst(t, gw, injection, perRound/4)
	}
	waitReceived(t, time.Minute, rounds*perRound, volume)
	waitReceived(t, time.Minute, rounds*perRound/4, content)
	// A parked message comes back once the ack wait ends: wait it out.
	time.Sleep(shortAckWait + time.Second)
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
			f := jsDrainFetcher{cons: cons}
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
				waiting := numWaiting(t, cons)
				done := make(chan result, 1)
				go func() {
					msgs, err := f.Fetch(fctx)
					done <- result{msgs, err}
				}()
				// The fetch waits for one message once the server holds its
				// pull request (stale requests of earlier rounds count too, so
				// wait for one more than before; one expiring meanwhile can
				// hide it, so the wait is bounded and the round goes on).
				for deadline := time.Now().Add(2 * time.Second); numWaiting(t, cons) <= waiting && time.Now().Before(deadline); {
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
					nctx, ncancel := context.WithTimeout(context.Background(), 2*time.Second)
					next, err = f.Fetch(nctx)
					ncancel()
					if err != nil && !errors.Is(err, context.DeadlineExceeded) {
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
