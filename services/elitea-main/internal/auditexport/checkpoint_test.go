package auditexport

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

const checkpointSignatureFixture = "../../../../libs/jsonschema/audit/v1/fixtures/chain_checkpoint_signature.golden.json"

type checkpointGolden struct {
	SeedHex      string          `json:"seed_hex"`
	PublicKeys   json.RawMessage `json:"public_keys"`
	Event        json.RawMessage `json:"event"`
	CanonicalHex string          `json:"canonical_hex"`
}

func loadCheckpointGolden(t *testing.T) (checkpointGolden, Event, CheckpointDetails) {
	t.Helper()
	raw, err := os.ReadFile(checkpointSignatureFixture)
	if err != nil {
		t.Fatal(err)
	}
	var g checkpointGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Source      Source            `json:"source"`
		Time        string            `json:"time"`
		DeliverySeq *int64            `json:"delivery_seq"`
		Details     CheckpointDetails `json:"details"`
	}
	if err := json.Unmarshal(g.Event, &envelope); err != nil {
		t.Fatal(err)
	}
	e := Event{Source: envelope.Source, Time: envelope.Time, DeliverySeq: envelope.DeliverySeq, EventType: EventTypeCheckpoint}
	return g, e, envelope.Details
}

// fixedSigner signs with one test key.
type fixedSigner struct {
	id      string
	private ed25519.PrivateKey
	missing bool
}

func (s fixedSigner) Sign(message []byte) (keys.Signature, error) {
	if s.missing {
		return keys.Signature{}, keys.ErrKeyMissing
	}
	return keys.Signature{KeyID: s.id, Bytes: ed25519.Sign(s.private, message)}, nil
}

func (s fixedSigner) PublicKeys() ([]keys.PublicKey, error) {
	return []keys.PublicKey{{ID: s.id, Key: s.private.Public().(ed25519.PublicKey)}}, nil
}

// ADR-0058 E4.8b (issue 2663): the Go producer's signed bytes equal the
// golden vector the receiver's script checks, and the golden signature
// verifies under the published key file.
func TestCheckpointBytesMatchTheGoldenVector(t *testing.T) {
	g, e, d := loadCheckpointGolden(t)
	signature := d.Signature
	d.Signature = ""
	if got := hex.EncodeToString(CheckpointMessage(e, d)); got != g.CanonicalHex {
		t.Fatalf("canonical bytes:\n got %s\nwant %s", got, g.CanonicalHex)
	}
	seed, err := hex.DecodeString(g.SeedHex)
	if err != nil {
		t.Fatal(err)
	}
	signer := fixedSigner{id: d.KeyID, private: ed25519.NewKeyFromSeed(seed)}
	published, err := keys.ParsePublic(g.PublicKeys)
	if err != nil {
		t.Fatalf("the golden public key file: %v", err)
	}
	d.Signature = signature
	if err := VerifyCheckpoint(published, e, d); err != nil {
		t.Fatalf("golden signature: %v", err)
	}
	tampered := d
	tampered.DeliverySeqHigh = new(int64)
	if err := VerifyCheckpoint(published, e, tampered); err == nil {
		t.Fatal("a changed delivery_seq_high still verified")
	}
	// buildCheckpoint signs what the script verifies.
	seq := int64(9)
	built, err := buildCheckpoint(signer, SourceSecuritySignal, "00000000-0000-0000-0000-000000000001", seq,
		time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC), checkpointHead{partition: "3", high: &seq})
	if err != nil {
		t.Fatal(err)
	}
	bd := built.Details.(CheckpointDetails)
	if bd.KeyID != d.KeyID || bd.HeadHash != "" || bd.Length != nil {
		t.Fatalf("delivery checkpoint details: %+v", bd)
	}
	if err := VerifyCheckpoint(published, built, bd); err != nil {
		t.Fatalf("a built checkpoint does not verify: %v", err)
	}
}

// A missing signing key builds no checkpoint, and says so with
// keys.ErrKeyMissing (the relay then raises platform.signal_dropped).
func TestACheckpointWithoutTheSigningKeyIsNotBuilt(t *testing.T) {
	seq := int64(1)
	for _, signer := range []CheckpointSigner{nil, fixedSigner{missing: true}} {
		if _, err := buildCheckpoint(signer, SourceAdminAudit, "s", seq, time.Now(), checkpointHead{partition: "0", high: &seq}); !errors.Is(err, keys.ErrKeyMissing) {
			t.Fatalf("signer %v: err = %v, want ErrKeyMissing", signer, err)
		}
	}
}
