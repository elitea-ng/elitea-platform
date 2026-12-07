package auditexport

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

const linkSignatureFixture = "../../../../libs/jsonschema/audit/v1/fixtures/chain_link_signature.golden.json"

func loadLinkGolden(t *testing.T) (checkpointGolden, Event, ChainLinkDetails) {
	t.Helper()
	raw, err := os.ReadFile(linkSignatureFixture)
	if err != nil {
		t.Fatal(err)
	}
	var g checkpointGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Source  Source           `json:"source"`
		Time    string           `json:"time"`
		Details ChainLinkDetails `json:"details"`
	}
	if err := json.Unmarshal(g.Event, &envelope); err != nil {
		t.Fatal(err)
	}
	return g, Event{Source: envelope.Source, Time: envelope.Time, EventType: EventTypeChainLink}, envelope.Details
}

// ADR-0058 E4.15a (issue 2571): the link's signed bytes equal the golden
// vector the receiver's script checks; the golden signature verifies under
// the published key; the acknowledger is not covered, every signed field is.
func TestLinkBytesMatchTheGoldenVector(t *testing.T) {
	g, e, d := loadLinkGolden(t)
	if got := hex.EncodeToString(LinkMessage(e.Source, e.Time, d)); got != g.CanonicalHex {
		t.Fatalf("canonical bytes:\n got %s\nwant %s", got, g.CanonicalHex)
	}
	published, err := keys.ParsePublic(g.PublicKeys)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyLink(published, e, d); err != nil {
		t.Fatalf("the golden link does not verify: %v", err)
	}
	other := d
	other.AcknowledgedBy = "a-pseudonym"
	if err := VerifyLink(published, e, other); err != nil {
		t.Fatalf("the acknowledger is covered by the signature: %v", err)
	}
	for name, change := range map[string]func(*ChainLinkDetails){
		"reason":    func(x *ChainLinkDetails) { x.Reason += "." },
		"break":     func(x *ChainLinkDetails) { x.BreakSequence++ },
		"ack":       func(x *ChainLinkDetails) { x.AcknowledgedAtSequence++ },
		"partition": func(x *ChainLinkDetails) { x.Partition = "4" },
	} {
		changed := d
		change(&changed)
		if err := VerifyLink(published, e, changed); err == nil {
			t.Errorf("a changed %s still verifies", name)
		}
	}
}

// A link made by the producer verifies, and the key id it names is the key
// that signed it.
func TestALinkSignedByTheProducerVerifies(t *testing.T) {
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer := fixedSigner{id: "k1", private: private}
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	l := chainLink{id: 9, stream: StreamAdminAudit, partition: "0", breakAt: 5, ackAt: 8, reason: "seen", createdAt: at,
		surrogate: "00000000-0000-0000-0000-000000000000"}
	sig, err := signNamingKey(signer, func(keyID string) []byte {
		d := l.details()
		d.KeyID = keyID
		return LinkMessage(SourceAdminAudit, linkTime(at), d)
	})
	if err != nil {
		t.Fatal(err)
	}
	l.keyID, l.signature = sig.KeyID, sig.Bytes
	e := l.event("42")
	d := e.Details.(ChainLinkDetails)
	if d.KeyID != "k1" || d.AcknowledgedBy != "42" || e.EventType != EventTypeChainLink || e.Source != SourceAdminAudit {
		t.Fatalf("event %+v details %+v", e, d)
	}
	public, _ := signer.PublicKeys()
	if err := VerifyLink(public, e, d); err != nil {
		t.Fatalf("a produced link does not verify: %v", err)
	}
	if again := l.event("42"); again.EventID != e.EventID {
		t.Fatal("the link's event id is not stable")
	}
	if _, err := base64.StdEncoding.DecodeString(d.Signature); err != nil {
		t.Fatal(err)
	}
}

// A missing checkpoint key refuses the link: nothing is signed.
func TestALinkWithoutTheKeyIsRefused(t *testing.T) {
	if _, err := signNamingKey(nil, func(string) []byte { return nil }); !errors.Is(err, keys.ErrKeyMissing) {
		t.Fatalf("no signer: %v", err)
	}
	if _, err := signNamingKey(fixedSigner{missing: true}, func(string) []byte { return nil }); !errors.Is(err, keys.ErrKeyMissing) {
		t.Fatalf("missing key: %v", err)
	}
}

// The re-anchor's refusals that need no database.
func TestReanchorRefusesBeforeTouchingTheDatabase(t *testing.T) {
	ctx := context.Background()
	if _, err := (&ReanchorService{}).Reanchor(ctx, ReanchorRequest{}); !errors.Is(err, ErrReanchorIncomplete) {
		t.Fatalf("no database: %v", err)
	}
	s := &ReanchorService{DB: refusingBeginner{}}
	for name, tc := range map[string]struct {
		req  ReanchorRequest
		want error
	}{
		"no actor":       {ReanchorRequest{Stream: StreamAdminAudit, Partition: "0", Reason: "x", AcknowledgedSequence: 2}, ErrReanchorNoActor},
		"no reason":      {ReanchorRequest{Stream: StreamAdminAudit, Partition: "0", Reason: "  ", ActorUserID: 1}, ErrReanchorReasonRequired},
		"long reason":    {ReanchorRequest{Stream: StreamAdminAudit, Partition: "0", Reason: strings.Repeat("é", 251), ActorUserID: 1}, ErrReanchorReasonTooLong},
		"unknown stream": {ReanchorRequest{Stream: "nope", Partition: "0", Reason: "x", ActorUserID: 1}, ErrReanchorUnknownStream},
		"epoch off the ledger": {ReanchorRequest{Stream: StreamAdminAudit, Partition: "0", Reason: "x", ActorUserID: 1,
			AcknowledgedEpoch: 3}, ErrReanchorOutOfRange},
	} {
		if _, err := s.Reanchor(ctx, tc.req); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

// A filter never removes a link; the identity sink names the acknowledger
// by the pseudonym of their surrogate and never sends the surrogate.
func TestALinkPassesEveryFilterAndIsPseudonymized(t *testing.T) {
	surrogate := uuid.New()
	l := chainLink{id: 1, stream: StreamSecuritySignals, partition: "3", sinceEpoch: 7, breakAt: 4, ackEpoch: 7, ackAt: 9,
		surrogate: surrogate.String(), reason: "r", keyID: "k", signature: make([]byte, 64), createdAt: time.Now()}
	e := l.event("42")
	narrow := Filter{Sources: []Source{SourceRunStep}, MinSeverity: "critical", Categories: []string{"none"}, Projects: []int64{99}}
	if !narrow.Admits(e) {
		t.Fatal("a narrow filter removed a chain link")
	}
	p := pseudonymizer{key: sinkKey("k", "s")[0]}
	out := p.event(e).Details.(ChainLinkDetails)
	if out.AcknowledgedBy == "42" || out.AcknowledgedBy == surrogate.String() || out.AcknowledgedBy == unknownID {
		t.Fatalf("acknowledged_by on a pseudonymous sink: %q", out.AcknowledgedBy)
	}
	if out.subject != "" {
		t.Fatal("the surrogate is still on the details")
	}
	if out.AcknowledgedBy != p.person(surrogate.String()) {
		t.Fatal("the pseudonym is not the person's")
	}
	// An erased acknowledger is unknown on both forms.
	gone := l.event(unknownID)
	if got := p.event(gone).Details.(ChainLinkDetails).AcknowledgedBy; got != unknownID {
		t.Fatalf("an erased acknowledger: %q", got)
	}
	if d := l.details(); d.Epoch == nil || *d.Epoch != 7 || d.AcknowledgedEpoch == nil {
		t.Fatal("a signal ledger link lacks its epochs")
	}
}

// refusingBeginner is a database every use of which fails the test's
// expectation: the refusals above come before any transaction.
type refusingBeginner struct{}

func (refusingBeginner) Begin(context.Context) (pgx.Tx, error) {
	return nil, errors.New("the re-anchor opened a transaction before refusing")
}
