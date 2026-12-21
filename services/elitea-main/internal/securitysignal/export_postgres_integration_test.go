package securitysignal

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
)

// Helpers the external integration tests (package securitysignal_test,
// which may import packages that import this one) share with this package.

// LedgerPoolForTest is an isolated database built from the migration corpus.
func LedgerPoolForTest(t *testing.T) *pgxpool.Pool { return newLedgerPool(t, 8) }

// KeysForTest is the fixed deployment key of the tests.
func KeysForTest() KeySource { return testKeys() }

// AppendNamingForTest appends one access.authz_denied signal of projectID
// (with the clear client key clientKey) whose actor is the person surrogate
// and, when author is set, whose provenance author is that surrogate too.
func AppendNamingForTest(t *testing.T, pool *pgxpool.Pool, projectID int64, n int, surrogate, clientKey string, author bool) Row {
	t.Helper()
	e := testEntry(projectID, n)
	e.Actor.ID = surrogate
	e.ClientKey = clientKey
	if author {
		e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: surrogate}
	}
	return appendEntry(t, pool, e, time.Now())
}

// GatewayFloodForTest is the shared signed fixture's flood pair: the blocked
// injection (user 9, the signal stream) and the rate-limit refusal of user
// 8 (the volume stream), signed with the fixture's key.
type GatewayFloodForTest struct {
	Injection   *nats.Msg
	InjectionID string
	refusal     failureFixtureMessage
	body        map[string]any
}

// LoadGatewayFloodForTest reads the flood pair of the shared fixture.
func LoadGatewayFloodForTest(t *testing.T) *GatewayFloodForTest {
	t.Helper()
	_, injection, refusal := loadFailureFixture(t)
	var body map[string]any
	if err := json.Unmarshal([]byte(refusal.Body), &body); err != nil {
		t.Fatal(err)
	}
	return &GatewayFloodForTest{Injection: injection.msg(), InjectionID: injection.EventID, refusal: refusal, body: body}
}

// FoldedRefusal is the fixture's refusal as the gateway folds it: a fresh
// event id, standing for count refusals of the second, signed with the
// fixture's key.
func (f *GatewayFloodForTest) FoldedRefusal(t *testing.T, count int64) *nats.Msg {
	t.Helper()
	id := uuid.NewString()
	body := maps.Clone(f.body)
	body["event_id"] = id
	if count > 1 {
		at, err := time.Parse(time.RFC3339Nano, body["time"].(string))
		if err != nil {
			t.Fatal(err)
		}
		body["count"] = count
		body["last_seen"] = at.Add(900 * time.Millisecond).Format(time.RFC3339Nano)
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	m := f.refusal
	msg := &nats.Msg{Subject: m.Subject, Data: data, Header: nats.Header{}}
	msg.Header.Set(HeaderEventID, id)
	msg.Header.Set(HeaderSignatureKeyID, m.KeyID)
	msg.Header.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(
		ed25519.Sign(fixtureKey, FrameSignedBytes(m.KeyID, m.Subject, id, data))))
	return msg
}

// ResignedCopyForTest is a gateway message of a shared fixture (its
// subject, key id and body) under a fresh event id, signed with the
// fixture's key: more of the same message, as a flood repeats it.
func ResignedCopyForTest(t *testing.T, subject, keyID, body string) *nats.Msg {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	fields["event_id"] = id
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{}}
	msg.Header.Set(HeaderEventID, id)
	msg.Header.Set(HeaderSignatureKeyID, keyID)
	msg.Header.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(
		ed25519.Sign(fixtureKey, FrameSignedBytes(keyID, subject, id, data))))
	return msg
}

// GatewayJetStreamForTest is JetStream as the gateway's identity.
func GatewayJetStreamForTest(t *testing.T, s *natstest.Server) jetstream.JetStream {
	return gatewayJetStream(t, s)
}

// MainJetStreamForTest is JetStream as Main's identity, under Main's API
// prefix.
func MainJetStreamForTest(t *testing.T, s *natstest.Server) jetstream.JetStream {
	return mainJetStream(t, s)
}

// BindGatewayDrainsForTest binds the content and the volume drain over ing,
// verifying the fixture's signing key.
func BindGatewayDrainsForTest(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, ing DrainIngester) (content, volume *Drain) {
	return bindBoth(t, js, pool, ing)
}

// BindGatewayDrainsAtForTest binds the content and the volume drain over
// ing on the clock now, with the stream's default max age, verifying the
// fixture's signing key: a journey whose fixture carries fixed times reads
// them against its own clock, never today's date.
func BindGatewayDrainsAtForTest(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, ing DrainIngester, now func() time.Time) (content, volume *Drain) {
	t.Helper()
	verifier := NewSignatureVerifier(VerifierConfig{Keys: staticGatewayKeys{{ID: "sign-test", Key: fixtureKey.Public().(ed25519.PublicKey)}}})
	bind := func(stream GatewaySignalStream) *Drain {
		bctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d, err := BindGatewaySignalDrain(bctx, js, DrainConfig{Stream: stream, DB: pool, Ingester: ing, Verifier: verifier, Now: now})
		if err != nil {
			t.Fatalf("bind %s: %v", stream.Name, err)
		}
		return d
	}
	return bind(ContentSignalStream), bind(VolumeSignalStream)
}

// InstallAuditSignalsForTest installs the audit observer with an ingester on
// the test keys (and overrides, when given) for the rest of the test.
func InstallAuditSignalsForTest(t *testing.T, overrides SeverityOverrides) *Ingester {
	t.Helper()
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Overrides: overrides})
	t.Cleanup(InstallAuditSignals(ing))
	return ing
}

// ControlDisabledChangesForTest answers the change label of every stored
// platform.control_disabled signal, in ledger order.
func ControlDisabledChangesForTest(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var out []string
	for _, s := range signalsOf(t, pool, TypeControlDisabled) {
		for _, l := range s.Labels {
			if change, ok := strings.CutPrefix(l, LabelChange); ok {
				out = append(out, change)
			}
		}
	}
	return out
}

// ControlDisabledSeveritiesForTest answers the severity of every stored
// platform.control_disabled signal, in ledger order.
func ControlDisabledSeveritiesForTest(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var out []string
	for _, s := range signalsOf(t, pool, TypeControlDisabled) {
		out = append(out, string(s.Severity))
	}
	return out
}

// SinkChangedChangesForTest answers the change label of every stored
// platform.sink_changed signal, in ledger order.
func SinkChangedChangesForTest(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var out []string
	for _, s := range signalsOf(t, pool, TypeSinkChanged) {
		for _, l := range s.Labels {
			if change, ok := strings.CutPrefix(l, LabelChange); ok {
				out = append(out, change)
			}
		}
	}
	return out
}

// SignalTypesForTest answers the type of every stored signal, in ledger
// order.
func SignalTypesForTest(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT signal_type FROM elitea_runtime.security_signals ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}
