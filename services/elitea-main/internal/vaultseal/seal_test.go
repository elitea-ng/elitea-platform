package vaultseal_test

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

const label = "elitea/test-store/v1"

// legacyEnvelope is what every store wrote before envelopes named their kid:
// the bare AES-GCM output under the legacy key.
func legacyEnvelope(t *testing.T, root, plaintext, aad []byte) []byte {
	t.Helper()
	key, err := hkdf.Key(sha256.New, root, nil, label, 32)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	return aead.Seal(nil, nil, plaintext, aad)
}

func TestAnEnvelopeWithoutAKeyIDOpensAsLegacy(t *testing.T) {
	legacy, next := vaultsealtest.Raw(1), vaultsealtest.Raw(2)
	old := legacyEnvelope(t, legacy, []byte("secret"), []byte("row"))
	if got := vaultseal.KeyID(old); got != vaultkey.LegacyKeyID {
		t.Fatalf("KeyID(old envelope) = %q, want legacy", got)
	}
	sealer, err := vaultseal.New(vaultsealtest.Keys("k2", map[string][]byte{"legacy": legacy, "k2": next}), label)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := sealer.Open(old, []byte("row"))
	if err != nil || string(plaintext) != "secret" {
		t.Fatalf("Open(old envelope) = %q, %v", plaintext, err)
	}
	if _, err := sealer.Open(old, []byte("another row")); !errors.Is(err, vaultseal.ErrOpen) {
		t.Fatalf("old envelope under another AAD: %v, want ErrOpen", err)
	}
}

func TestNewEnvelopesNameTheActiveKeyIDAndOpenAfterTheSwitch(t *testing.T) {
	legacy, next := vaultsealtest.Raw(1), vaultsealtest.Raw(2)
	before, err := vaultseal.New(vaultsealtest.Keys("legacy", map[string][]byte{"legacy": legacy, "k2": next}), label)
	if err != nil {
		t.Fatal(err)
	}
	sealed := before.Seal([]byte("secret"), []byte("row"))
	if got := vaultseal.KeyID(sealed); got != "legacy" {
		t.Fatalf("KeyID = %q, want legacy", got)
	}
	after, err := vaultseal.New(vaultsealtest.Keys("k2", map[string][]byte{"legacy": legacy, "k2": next}), label)
	if err != nil {
		t.Fatal(err)
	}
	resealed, changed, err := after.Reseal(sealed, []byte("row"))
	if err != nil || !changed || vaultseal.KeyID(resealed) != "k2" {
		t.Fatalf("Reseal = kid %q changed %v err %v", vaultseal.KeyID(resealed), changed, err)
	}
	again, changed, err := after.Reseal(resealed, []byte("row"))
	if err != nil || changed || !bytes.Equal(again, resealed) {
		t.Fatalf("a second Reseal changed the envelope: changed %v err %v", changed, err)
	}
	// The ring without legacy still opens the re-sealed envelope.
	only, err := vaultseal.New(vaultsealtest.Keys("k2", map[string][]byte{"k2": next}), label)
	if err != nil {
		t.Fatal(err)
	}
	if plaintext, err := only.Open(resealed, []byte("row")); err != nil || string(plaintext) != "secret" {
		t.Fatalf("Open after legacy left the ring = %q, %v", plaintext, err)
	}
}

func TestAnEnvelopeWithAnUnknownKeyIDIsRefusedWithTheTypedError(t *testing.T) {
	one, two := vaultsealtest.Raw(1), vaultsealtest.Raw(2)
	writer, err := vaultseal.New(vaultsealtest.Keys("k9", map[string][]byte{"legacy": one, "k9": two}), label)
	if err != nil {
		t.Fatal(err)
	}
	sealed := writer.Seal([]byte("secret"), nil)
	reader, err := vaultseal.New(vaultsealtest.Ring(one), label)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reader.Open(sealed, nil)
	var unknown *vaultkey.UnknownKeyIDError
	if !errors.As(err, &unknown) || unknown.KeyID != "k9" || !errors.Is(err, vaultkey.ErrUnknownKeyID) {
		t.Fatalf("Open = %v, want an UnknownKeyIDError naming k9", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatal("the error carries the plaintext")
	}
}

func TestLabelsDeriveDifferentKeys(t *testing.T) {
	ring := vaultsealtest.Ring(vaultsealtest.Raw(1))
	a, _ := vaultseal.New(ring, "elitea/a/v1")
	b, _ := vaultseal.New(ring, "elitea/b/v1")
	if _, err := b.Open(a.Seal([]byte("x"), nil), nil); err == nil {
		t.Fatal("an envelope of one label opened under another")
	}
}

func TestANonceThatLooksLikeAHeaderStillOpensAsLegacy(t *testing.T) {
	root := vaultsealtest.Raw(1)
	sealer, _ := vaultseal.New(vaultsealtest.Ring(root), label)
	// Build a legacy envelope whose nonce starts with the magic and a
	// plausible kid, by searching: 2^-48 is too rare, so forge the case by
	// re-sealing with a chosen nonce through the plain AEAD.
	key, _ := hkdf.Key(sha256.New, root, nil, label, 32)
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	nonce := append(append([]byte(nil), vaultseal.Magic...), 1, 'a', 0, 0, 0, 0)
	envelope := aead.Seal(append([]byte(nil), nonce...), nonce, []byte("secret"), nil)
	if got := vaultseal.KeyID(envelope); got != "a" {
		t.Fatalf("the forged envelope reads as kid %q, want a", got)
	}
	plaintext, err := sealer.Open(envelope, nil)
	if err != nil || string(plaintext) != "secret" {
		t.Fatalf("Open = %q, %v", plaintext, err)
	}
}

func TestSealerRefusesNoRing(t *testing.T) {
	if _, err := vaultseal.New(nil, label); err == nil {
		t.Fatal("a sealer without a ring")
	}
	if _, err := vaultseal.DeriveKey(make([]byte, 16), label); err == nil {
		t.Fatal("a 16-byte root")
	}
}

// Under the active kid legacy a sealer writes the bare form an earlier
// release opens, so a rolling upgrade or a rollback reads every value written
// while legacy is active; moving back to legacy re-seals into that form.
func TestUnderLegacyTheSealerWritesWhatAnEarlierReleaseOpens(t *testing.T) {
	legacy, next := vaultsealtest.Raw(1), vaultsealtest.Raw(2)
	aad := []byte("row")
	sealer, err := vaultseal.New(vaultsealtest.Ring(legacy), label)
	if err != nil {
		t.Fatal(err)
	}
	envelope := sealer.Seal([]byte("secret"), aad)
	if bytes.HasPrefix(envelope, vaultseal.Magic) {
		t.Fatal("an envelope sealed under legacy carries the key id header")
	}
	if got := openAsEarlierRelease(t, legacy, envelope, aad); got != "secret" {
		t.Fatalf("an earlier release opens %q", got)
	}

	// Back from b to legacy: Reseal writes the bare form again.
	ringB := vaultsealtest.Keys("b", map[string][]byte{vaultkey.LegacyKeyID: legacy, "b": next})
	onB, err := vaultseal.New(ringB, label)
	if err != nil {
		t.Fatal(err)
	}
	underB := onB.Seal([]byte("secret"), aad)
	back, err := vaultseal.New(vaultsealtest.Keys(vaultkey.LegacyKeyID, map[string][]byte{vaultkey.LegacyKeyID: legacy, "b": next}), label)
	if err != nil {
		t.Fatal(err)
	}
	resealed, changed, err := back.Reseal(underB, aad)
	if err != nil || !changed {
		t.Fatalf("reseal back to legacy: changed=%t err=%v", changed, err)
	}
	if got := openAsEarlierRelease(t, legacy, resealed, aad); got != "secret" {
		t.Fatalf("after moving back to legacy an earlier release opens %q", got)
	}
}

// openAsEarlierRelease opens the way every store did before #2957.
func openAsEarlierRelease(t *testing.T, root, envelope, aad []byte) string {
	t.Helper()
	key, err := hkdf.Key(sha256.New, root, nil, label, 32)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := aead.Open(nil, nil, envelope, aad)
	if err != nil {
		t.Fatalf("an earlier release does not open the envelope: %v", err)
	}
	return string(plain)
}

// The key id column repeats the kid of one envelope, so a table with two
// envelope columns cannot have it.
func TestAKeyIDColumnNeedsOneEnvelopeColumn(t *testing.T) {
	table := vaultseal.Table{
		Name: "t", Label: "l", Relation: "s.t", Key: "id", KeyType: vaultseal.KeyUUID,
		Columns: []string{"a"}, KeyIDColumn: "kid",
		AAD: func(string, []any) ([]byte, error) { return nil, nil },
	}
	if err := table.Validate(); err != nil {
		t.Fatal(err)
	}
	table.Columns = []string{"a", "b"}
	if table.Validate() == nil {
		t.Fatal("two envelope columns were accepted")
	}
	table.Columns, table.KeyIDColumn = []string{"a"}, "kid = 'x'"
	if table.Validate() == nil {
		t.Fatal("a key id column that is no identifier was accepted")
	}
}
