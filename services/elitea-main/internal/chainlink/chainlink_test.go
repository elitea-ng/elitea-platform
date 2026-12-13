package chainlink

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// The shared test vector: the golden chain.link of E4.15a, which the
// export, the receiver script and every stored-chain verifier check.
const goldenPath = "../../../../libs/jsonschema/audit/v1/fixtures/chain_link_signature.golden.json"

type golden struct {
	SeedHex    string `json:"seed_hex"`
	PublicKeys struct {
		Keys []struct {
			ID        string `json:"id"`
			PublicKey string `json:"public_key"`
		} `json:"keys"`
	} `json:"public_keys"`
	Event struct {
		Time    string `json:"time"`
		Source  string `json:"source"`
		Details struct {
			Partition              string `json:"partition"`
			Epoch                  int64  `json:"epoch"`
			BreakSequence          int64  `json:"break_sequence"`
			AcknowledgedEpoch      int64  `json:"acknowledged_epoch"`
			AcknowledgedAtSequence int64  `json:"acknowledged_at_sequence"`
			Reason                 string `json:"reason"`
			KeyID                  string `json:"key_id"`
			Signature              string `json:"signature"`
		} `json:"details"`
	} `json:"event"`
	CanonicalHex string `json:"canonical_hex"`
}

// goldenLink is the golden vector as a stored link row.
func goldenLink(t *testing.T) (Link, []PublicKey, ed25519.PrivateKey) {
	t.Helper()
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, g.Event.Time)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := base64.StdEncoding.DecodeString(g.Event.Details.Signature)
	if err != nil {
		t.Fatal(err)
	}
	d := g.Event.Details
	l := Link{
		ID: 1, Stream: StreamSecuritySignals, Partition: d.Partition,
		Break:        Position{Epoch: d.Epoch, Sequence: d.BreakSequence},
		Acknowledged: Position{Epoch: d.AcknowledgedEpoch, Sequence: d.AcknowledgedAtSequence},
		Reason:       d.Reason, KeyID: d.KeyID, Signature: sig, CreatedAt: at,
	}
	if hex.EncodeToString(Message(l.Fields())) != g.CanonicalHex {
		t.Fatalf("the link row's signed bytes are not the golden vector's")
	}
	var pubs []PublicKey
	for _, k := range g.PublicKeys.Keys {
		block, _ := pem.Decode([]byte(k.PublicKey))
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		pubs = append(pubs, PublicKey{ID: k.ID, Key: parsed.(ed25519.PublicKey)})
	}
	seed, err := hex.DecodeString(g.SeedHex)
	if err != nil {
		t.Fatal(err)
	}
	return l, pubs, ed25519.NewKeyFromSeed(seed)
}

func sign(priv ed25519.PrivateKey, l Link) Link {
	l.Signature = ed25519.Sign(priv, Message(l.Fields()))
	return l
}

func TestTheGoldenLinkVerifies(t *testing.T) {
	l, pubs, _ := goldenLink(t)
	if err := l.Verify(pubs); err != nil {
		t.Fatalf("the golden link: %v", err)
	}
	changed := l
	changed.Acknowledged.Sequence++
	if err := changed.Verify(pubs); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("a changed link: %v", err)
	}
	other := l
	other.KeyID = "someone-else"
	if err := other.Verify(pubs); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("an unknown key: %v", err)
	}
}

func TestDecide(t *testing.T) {
	l, pubs, priv := goldenLink(t)
	at := Break{At: l.Break}
	forged := l
	forged.Signature = append([]byte(nil), l.Signature...)
	forged.Signature[0] ^= 0xff
	gap := l
	gap.Gap = true
	afterGap := Break{At: Position{Epoch: l.Break.Epoch, Sequence: l.Break.Sequence - 3}, Observed: l.Break}
	for _, tc := range []struct {
		name    string
		links   []Link
		keys    []PublicKey
		keysErr error
		b       Break
		verdict Verdict
		reason  string
	}{
		{"a valid link that names the break", []Link{l}, pubs, nil, at, Acknowledged, ""},
		{"a valid gap link named by the next stored row", []Link{gap}, pubs, nil, afterGap, Acknowledged, ""},
		{"a link of a row that did not verify, after a gap that ends before it", []Link{l}, pubs, nil, afterGap, NotAcknowledged, ""},
		{"a gap link and a break seen at its own row", []Link{gap}, pubs, nil, Break{At: l.Break, Observed: l.Break}, Acknowledged, ""},
		{"no link", nil, pubs, nil, at, NotAcknowledged, ""},
		{"a link of another position", []Link{l}, pubs, nil, Break{At: Position{Epoch: l.Break.Epoch, Sequence: l.Break.Sequence + 1}},
			NotAcknowledged, ""},
		{"a link of another epoch", []Link{l}, pubs, nil, Break{At: Position{Epoch: l.Break.Epoch + 1, Sequence: l.Break.Sequence}},
			NotAcknowledged, ""},
		{"a forged signature", []Link{forged}, pubs, nil, at, Refused, "does not verify"},
		{"a key that is not held", []Link{l}, []PublicKey{{ID: "other", Key: pubs[0].Key}}, nil, at, Refused, "not held"},
		{"no key held", []Link{l}, nil, errors.New("missing"), at, Refused, "no checkpoint public key"},
		{"a forged link beside a valid one", []Link{forged, l}, pubs, nil, at, Acknowledged, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(tc.links, tc.keys, tc.keysErr, tc.b)
			if d.Verdict != tc.verdict || !strings.Contains(d.Reason, tc.reason) {
				t.Fatalf("decision %+v, want %v %q", d, tc.verdict, tc.reason)
			}
		})
	}
	// An old key id stays valid while it is held: a rotation keeps both.
	_, newer, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rotated := append([]PublicKey{{ID: "newer", Key: newer.Public().(ed25519.PublicKey)}}, pubs...)
	if d := Decide([]Link{l}, rotated, nil, at); d.Verdict != Acknowledged {
		t.Fatalf("an old key after a rotation: %+v", d)
	}
	// A link signed on another stream does not verify here: the source is
	// signed.
	moved := l
	moved.Stream = StreamAdminAudit
	moved.Break.Epoch, moved.Acknowledged.Epoch = 0, 0
	if d := Decide([]Link{moved}, pubs, nil, Break{At: moved.Break}); d.Verdict != Refused {
		t.Fatalf("a link moved to another stream: %+v", d)
	}
	// A valid link on admin_audit, signed by the producer's rule.
	audit := sign(priv, Link{ID: 2, Stream: StreamAdminAudit, Partition: "0", Break: Position{Sequence: 4},
		Acknowledged: Position{Sequence: 6}, Reason: "restored", KeyID: pubs[0].ID, CreatedAt: time.Unix(0, 0)})
	if d := Decide([]Link{audit}, pubs, nil, Break{At: Position{Sequence: 4}}); d.Verdict != Acknowledged ||
		d.Acknowledgement() != (Acknowledgement{LinkID: 2, Break: Position{Sequence: 4}, Acknowledged: Position{Sequence: 6}, KeyID: pubs[0].ID}) {
		t.Fatalf("an admin_audit link: %+v", d)
	}
}

type fixedKeys []PublicKey

func (f fixedKeys) EpochLinkPublicKeys() ([]PublicKey, error) { return f, nil }

// The resolver applies each link once in a walk, and answers the link that
// covers a start position or enters an epoch.
func TestResolverUsesEachLinkOnce(t *testing.T) {
	_, pubs, priv := goldenLink(t)
	mk := func(id, brk, ack int64) Link {
		return sign(priv, Link{ID: id, Stream: StreamAdminAudit, Partition: "0", Break: Position{Sequence: brk},
			Acknowledged: Position{Sequence: ack}, Reason: "seen", KeyID: pubs[0].ID, CreatedAt: time.Unix(0, 0)})
	}
	r := &Resolver{Stream: StreamAdminAudit, Partition: "0", Keys: fixedKeys(pubs), loaded: true,
		links: []Link{mk(1, 4, 6)}, keys: pubs, used: map[int64]bool{}}
	b := Break{At: Position{Sequence: 4}}
	if d, _ := r.Decide(t.Context(), nil, b); d.Verdict != Acknowledged {
		t.Fatalf("first: %+v", d)
	}
	if d, _ := r.Decide(t.Context(), nil, b); d.Verdict != NotAcknowledged {
		t.Fatalf("the same link twice: %+v", d)
	}

	r = &Resolver{loaded: true, links: []Link{mk(1, 4, 6), mk(2, 10, 20)}, keys: pubs, used: map[int64]bool{}}
	for _, tc := range []struct {
		pos  int64
		link int64
	}{{3, 0}, {4, 1}, {15, 2}, {21, 0}} {
		d, _ := r.Covering(t.Context(), nil, Position{Sequence: tc.pos})
		if got := map[bool]int64{true: d.Link.ID}[d.Verdict == Acknowledged]; got != tc.link {
			t.Fatalf("covering %d: %+v, want link %d", tc.pos, d, tc.link)
		}
	}

	ledger := func(id, brkEpoch, brk, ackEpoch, ack int64) Link {
		return sign(priv, Link{ID: id, Stream: StreamSecuritySignals, Partition: "3",
			Break: Position{Epoch: brkEpoch, Sequence: brk}, Acknowledged: Position{Epoch: ackEpoch, Sequence: ack},
			Reason: "seen", KeyID: pubs[0].ID, CreatedAt: time.Unix(0, 0)})
	}
	r = &Resolver{loaded: true, links: []Link{ledger(1, 2, 9, 3, 4), ledger(2, 3, 7, 3, 8)}, keys: pubs, used: map[int64]bool{}}
	if d, _ := r.Entering(t.Context(), nil, 3); d.Verdict != Acknowledged || d.Link.ID != 1 {
		t.Fatalf("entering epoch 3: %+v", d)
	}
	if d, _ := r.Entering(t.Context(), nil, 2); d.Verdict != NotAcknowledged {
		t.Fatalf("entering epoch 2: %+v", d)
	}
	// Without a key nothing covers or enters.
	r = &Resolver{loaded: true, links: []Link{mk(1, 4, 6)}, keysErr: errors.New("missing"), used: map[int64]bool{}}
	if d, _ := r.Covering(t.Context(), nil, Position{Sequence: 5}); d.Verdict != NotAcknowledged {
		t.Fatalf("covering without a key: %+v", d)
	}
}
