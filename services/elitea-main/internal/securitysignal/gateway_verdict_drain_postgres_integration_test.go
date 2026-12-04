package securitysignal

// A gateway guardrail verdict through the real consumer path (ADR-0058
// E1.4b, issue 2646): the bytes the gateway's verdict producer encodes for a
// blocked, validated secret (the producer case of the shared wire file,
// pinned on the gateway side by guardrail_signal_wire_test.go) are published
// signed by the gateway identity on a nats-server bootstrapped from the
// chart, drained by Main's drain and ingested into a PostgreSQL built from
// the migration corpus. The result is one ledger row with the registry's
// severity and the declared confidence, and no detector refusal.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
)

const producerWireCaseName = "a blocked secret verdict from the verdict producer (E1.4b)"

func TestGatewayVerdictSignalEndsAsOneLedgerRow(t *testing.T) {
	raw, err := os.ReadFile("testdata/gateway-signal-wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Name    string `json:"name"`
			Subject string `json:"subject"`
			Body    string `json:"body"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var subject, body string
	for _, c := range doc.Cases {
		if c.Name == producerWireCaseName {
			subject, body = c.Subject, c.Body
		}
	}
	if body == "" {
		t.Fatalf("no case %q", producerWireCaseName)
	}
	const eventID = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a60"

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
	msg := &nats.Msg{Subject: subject, Data: []byte(body), Header: nats.Header{}}
	msg.Header.Set(HeaderEventID, eventID)
	msg.Header.Set(HeaderSignatureKeyID, "gw-1")
	msg.Header.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(
		ed25519.Sign(priv, FrameSignedBytes("gw-1", subject, eventID, []byte(body)))))
	if _, err := gw.PublishMsg(op(), msg); err != nil {
		t.Fatalf("publish as the gateway: %v\nserver log:\n%s", err, s.Log())
	}

	js, err := jetstream.NewWithAPIPrefix(dialAs(t, s, natsconn.IdentityMain), natsconn.MainGatewayJSAPIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	// The case's event time is fixed; the drain's clock is set next to it so
	// the replay check accepts it.
	decided := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	drain, err := BindGatewaySignalDrain(op(), js, DrainConfig{
		DB: pool, Ingester: NewIngester(IngesterConfig{Keys: testKeys()}),
		Verifier: NewSignatureVerifier(VerifierConfig{Keys: staticGatewayKeys{{ID: "gw-1", Key: priv.Public().(ed25519.PublicKey)}}}),
		Now:      func() time.Time { return decided.Add(time.Minute) },
	})
	if err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); drain.Run(rctx) }()
	deadline := time.Now().Add(30 * time.Second)
	for countSignals(t, pool, `event_id = $1::uuid`, eventID) == 0 {
		if c := drain.Counts(); c["terminated/"+DrainReasonRejectedPrefix+"detector"] > 0 || time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("not stored; drain counts %v\nserver log:\n%s", c, s.Log())
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done

	if n := countSignals(t, pool, `signal_type = 'content.secret'`); n != 1 {
		t.Fatalf("%d content.secret rows, want one", n)
	}
	for k, n := range drain.Counts() {
		if len(k) >= len(drainTerminated) && k[:len(drainTerminated)] == drainTerminated && n > 0 {
			t.Fatalf("a message was terminated: %v", drain.Counts())
		}
	}
	var severity string
	var canonical []byte
	if err := pool.QueryRow(ctx, `SELECT severity, canonical FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, eventID).
		Scan(&severity, &canonical); err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Signal Signal `json:"signal"`
	}
	if err := json.Unmarshal(canonical, &entry); err != nil {
		t.Fatal(err)
	}
	sig := entry.Signal
	if severity != string(SeverityHigh) || sig.Severity != SeverityHigh || sig.Confidence != ConfidenceHigh ||
		sig.Disposition != DispositionBlocked || sig.Detector == nil || sig.Detector.Name != "secret-validated" ||
		sig.Locator == nil || sig.Locator.PartIndex == nil || *sig.Locator.PartIndex != 1 {
		t.Fatalf("ledger row severity %s signal %+v", severity, sig)
	}
	s.RequireNoViolations(t, natsconn.IdentityMain)
}
