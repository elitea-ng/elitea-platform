package securitysignal

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// testLinkKey is a fixed Ed25519 key, so signatures are golden too.
type testLinkKey struct {
	id   string
	priv ed25519.PrivateKey
}

func newTestLinkKey(id string, seedByte byte) testLinkKey {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = seedByte
	}
	return testLinkKey{id: id, priv: ed25519.NewKeyFromSeed(seed)}
}

func (k testLinkKey) SignEpochLink(message func(string) []byte) (LinkSignature, error) {
	return LinkSignature{KeyID: k.id, Bytes: ed25519.Sign(k.priv, message(k.id))}, nil
}

func (k testLinkKey) EpochLinkPublicKeys() ([]LinkPublicKey, error) {
	pub, _ := k.priv.Public().(ed25519.PublicKey)
	return []LinkPublicKey{{ID: k.id, Key: pub}}, nil
}

// failingSigner is a signer whose key is missing.
type failingSigner struct{}

func (failingSigner) SignEpochLink(func(string) []byte) (LinkSignature, error) {
	return LinkSignature{}, errors.New("security signal key is not available")
}

func testPrevHash() securityaudit.Hash {
	var h securityaudit.Hash
	for i := range h {
		h[i] = byte(i)
	}
	return h
}

// The canonical signed bytes are a golden vector: the domain prefix and one
// line per field. A change here is a change of the signed form and needs a
// new form version.
func TestLinkSignedBytesGolden(t *testing.T) {
	got := LinkSignedBytes("17", 3, 4, testPrevHash(), 1234, "2026-12-a1b2")
	want := "elitea.security_signal.epoch_link.v1\x00" +
		"partition=17\n" +
		"prev_epoch=3\n" +
		"epoch=4\n" +
		"prev_head_hash=000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f\n" +
		"prev_length=1234\n" +
		"key_id=2026-12-a1b2\n"
	if string(got) != want {
		t.Fatalf("signed bytes changed:\n%q\nwant\n%q", got, want)
	}
	// Ed25519 is deterministic: the signature of the golden bytes with the
	// fixed key is golden as well.
	sig := ed25519.Sign(newTestLinkKey("2026-12-a1b2", 7).priv, got)
	const wantSig = "b8951f018f1e580a67ad65d61c8f15ae18db947df7fdc9cf566fc03272736ac4f53126d51e242372ca71b97928caad9c5918d87423b1882c2042aab039a3e305"
	if got := hex.EncodeToString(sig); got != wantSig {
		t.Fatalf("signature changed: %s", got)
	}
}

// Every field changes the signed bytes.
func TestLinkSignedBytesDifferPerField(t *testing.T) {
	base := string(LinkSignedBytes("17", 3, 4, testPrevHash(), 1234, "k1"))
	other := testPrevHash()
	other[31] ^= 1
	for name, b := range map[string][]byte{
		"partition":      LinkSignedBytes("18", 3, 4, testPrevHash(), 1234, "k1"),
		"prev_epoch":     LinkSignedBytes("17", 2, 4, testPrevHash(), 1234, "k1"),
		"epoch":          LinkSignedBytes("17", 3, 5, testPrevHash(), 1234, "k1"),
		"prev_head_hash": LinkSignedBytes("17", 3, 4, other, 1234, "k1"),
		"prev_length":    LinkSignedBytes("17", 3, 4, testPrevHash(), 1235, "k1"),
		"key_id":         LinkSignedBytes("17", 3, 4, testPrevHash(), 1234, "k2"),
	} {
		if string(b) == base {
			t.Errorf("%s does not change the signed bytes", name)
		}
	}
}

// linkRow is the chained form of a link that closes epoch-1 of partition 17.
func linkRow(t *testing.T, signer LinkSigner, epoch int64, mutate func(*LinkCanonical)) []byte {
	t.Helper()
	link, _ := buildEpochLink(signer, "17", epoch-1, epoch, testPrevHash(), 1234)
	raw, _, err := linkCanonical("17", epoch, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), link)
	if err != nil {
		t.Fatal(err)
	}
	if mutate == nil {
		return raw
	}
	var c LinkCanonical
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	mutate(&c)
	out, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCheckLinkSignedVerifies(t *testing.T) {
	key := newTestLinkKey("k1", 7)
	v := CheckLink(linkRow(t, key, 4, nil), "17", 4, key)
	if v.Reason != "" || v.Status != LinkSigned || v.PrevHash != testPrevHash() || v.Link.PrevLength != 1234 {
		t.Fatalf("signed link: %+v", v)
	}
}

// A forged link fails, and a missing signature is told apart from a wrong
// one and from an unknown key.
func TestCheckLinkForgeries(t *testing.T) {
	key := newTestLinkKey("k1", 7)
	other := newTestLinkKey("k1", 9) // same id, another key
	cases := map[string]struct {
		row    []byte
		keys   LinkKeySource
		reason string
		status EpochStart
	}{
		"changed length, same signature": {
			row: linkRow(t, key, 4, func(c *LinkCanonical) { c.Link.PrevLength = 1233 }), keys: key, reason: reasonLinkBadSignature,
		},
		"changed head hash, same signature": {
			row: linkRow(t, key, 4, func(c *LinkCanonical) {
				c.Link.PrevHeadHash = strings.Repeat("ff", 32)
			}), keys: key, reason: reasonLinkBadSignature,
		},
		"signed by another key with the same id": {row: linkRow(t, other, 4, nil), keys: key, reason: reasonLinkBadSignature},
		"key id swapped": {
			row: linkRow(t, key, 4, func(c *LinkCanonical) { c.Link.KeyID = "k2" }), keys: key, reason: reasonLinkUnknownKey,
		},
		"signature removed but marked signed": {
			row: linkRow(t, key, 4, func(c *LinkCanonical) { c.Link.Signature = "" }), keys: key, reason: reasonLinkMalformed,
		},
		"short signature": {
			row: linkRow(t, key, 4, func(c *LinkCanonical) {
				c.Link.Signature = base64.StdEncoding.EncodeToString([]byte("short"))
			}), keys: key, reason: reasonLinkMalformed,
		},
		"unknown status": {
			row: linkRow(t, key, 4, func(c *LinkCanonical) { c.Link.Status = "ok" }), keys: key, reason: reasonLinkMalformed,
		},
		"unsigned with a signature": {
			row: linkRow(t, key, 4, func(c *LinkCanonical) { c.Link.Status = LinkStatusUnsigned }), keys: key, reason: reasonLinkMalformed,
		},
		"moved to another epoch": {row: linkRow(t, key, 5, nil), keys: key, reason: "the epoch link's position does not match its row"},
		"wrong previous epoch": {
			row: linkRow(t, key, 4, func(c *LinkCanonical) { c.Link.PrevEpoch = 2 }), keys: key, reason: reasonLinkMalformed,
		},
		"not json":                          {row: []byte("{"), keys: key, reason: reasonLinkMalformed},
		"extra key":                         {row: []byte(`{"form":"` + EpochLinkForm + `","x":1}`), keys: key, reason: reasonLinkMalformed},
		"unsigned (key absent at rotation)": {row: linkRow(t, nil, 4, nil), keys: key, status: LinkUnsigned},
		"signed, verifier holds no key":     {row: linkRow(t, key, 4, nil), keys: nil, status: LinkUnverified},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			v := CheckLink(c.row, "17", 4, c.keys)
			if v.Reason != c.reason || v.Status != c.status {
				t.Fatalf("got reason %q status %q, want %q %q", v.Reason, v.Status, c.reason, c.status)
			}
		})
	}
}

// An unsigned link (the signing key absent at rotation) is never reported
// as verified, and a missing or failing signer never panics.
func TestUnsignedLinkIsNeverVerified(t *testing.T) {
	for name, signer := range map[string]LinkSigner{"nil": nil, "key missing": failingSigner{}} {
		link, signed := buildEpochLink(signer, "0", 1, 2, testPrevHash(), 5)
		if signed || link.Status != LinkStatusUnsigned || link.Signature != "" || link.KeyID != "" {
			t.Fatalf("%s: %+v signed=%v", name, link, signed)
		}
	}
	r := Report{Start: LinkUnsigned}
	if r.Verified() {
		t.Fatal("an unsigned epoch reported as verified")
	}
	if (Report{Start: LinkUnverified}).Verified() {
		t.Fatal("an unverified epoch reported as verified")
	}
	for _, s := range []EpochStart{StartGenesis, LinkSigned, StartLegacy} {
		if !(Report{Start: s}).Verified() {
			t.Fatalf("%s not verified", s)
		}
	}
	if (PartitionReport{Epochs: []Report{{Start: LinkSigned}, {Start: LinkUnsigned}}}).Verified() {
		t.Fatal("a partition with an unsigned epoch reported as verified")
	}
}

// A link with a wrong previous head hash or length fails when the previous
// epoch is still stored; a pruned previous epoch is named, not failed.
func TestCompareLink(t *testing.T) {
	prev := testPrevHash()
	link := EpochLink{PrevEpoch: 3, PrevHeadHash: hex.EncodeToString(prev[:]), PrevLength: 10}
	other := prev
	other[0] ^= 1
	cases := map[string]struct {
		state  PrevEpochState
		pruned string
		fail   bool
	}{
		"intact":                         {state: PrevEpochState{Stored: true, LastSeq: 10, LastHash: prev[:]}},
		"intact and oldest":              {state: PrevEpochState{Stored: true, LastSeq: 10, LastHash: prev[:], Oldest: true}},
		"wrong head hash":                {state: PrevEpochState{Stored: true, LastSeq: 10, LastHash: other[:], Oldest: true}, fail: true},
		"longer than the link":           {state: PrevEpochState{Stored: true, LastSeq: 11, LastHash: prev[:], Oldest: true}, fail: true},
		"shorter, an older epoch stored": {state: PrevEpochState{Stored: true, LastSeq: 6, LastHash: other[:]}, fail: true},
		"shorter, oldest: a sweep":       {state: PrevEpochState{Stored: true, LastSeq: 6, LastHash: other[:], Oldest: true, PastFloor: true}, pruned: PrunedPartial},
		"shorter, oldest, young rows":    {state: PrevEpochState{Stored: true, LastSeq: 6, LastHash: other[:], Oldest: true}, fail: true},
		"gone, oldest: pruned":           {state: PrevEpochState{Oldest: true}, pruned: PrunedWhole},
		"gone between stored epochs":     {state: PrevEpochState{}, fail: true},
	}
	for name, c := range cases {
		pruned, err := CompareLink(link, prev, c.state)
		if (err != nil) != c.fail || pruned != c.pruned {
			t.Errorf("%s: pruned %q err %v", name, pruned, err)
		}
		if err != nil && !errors.Is(err, ErrLinkMismatch) {
			t.Errorf("%s: %v is not ErrLinkMismatch", name, err)
		}
	}
}

// The link's event id is derived from its position.
func TestEpochLinkEventID(t *testing.T) {
	if EpochLinkEventID("1", 2) == EpochLinkEventID("1", 3) || EpochLinkEventID("1", 2) == EpochLinkEventID("12", 2) {
		t.Fatal("event ids collide")
	}
	if got := EpochLinkEventID("1", 2); got != "ce327288-73ed-5d43-8bc3-416e38de082c" {
		t.Fatalf("event id is not stable: %s", got)
	}
}
