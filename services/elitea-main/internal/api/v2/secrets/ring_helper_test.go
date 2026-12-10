package secrets

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
)

// testRing is the one-key ring {legacy} of an encoded master key, the shape
// SECRETS_MASTER_KEY becomes.
func testRing(t *testing.T, encoded string) *vaultkey.Ring {
	t.Helper()
	ring, err := vaultkey.Single(vaultkey.LegacyKeyID, []byte(encoded))
	if err != nil {
		t.Fatalf("build the test key ring: %v", err)
	}
	t.Cleanup(ring.Destroy)
	return ring
}

// The handler picks the master key by the row's key_id and records the
// active kid on what it mints. An unknown kid is the typed error naming it.
func TestHandlerUnwrapsByKeyIDAndWrapsUnderTheActiveKid(t *testing.T) {
	t.Parallel()
	legacy := base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	newer := base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	ring, err := vaultkey.New("k2026", map[string][]byte{vaultkey.LegacyKeyID: []byte(legacy), "k2026": []byte(newer)})
	if err != nil {
		t.Fatal(err)
	}
	defer ring.Destroy()
	handler := &Handler{}
	WithVaultKeyRing(ring)(handler)

	if kid := handler.wrappingKeyID(); kid == nil || *kid != "k2026" {
		t.Fatalf("wrappingKeyID = %v; want the active kid", kid)
	}
	projectKey := bytes.Repeat([]byte{9}, 32)
	stored, err := handler.encryptKey(projectKey)
	if err != nil {
		t.Fatal(err)
	}
	active := "k2026"
	got, err := handler.decryptKey(stored, &active)
	if err != nil || !bytes.Equal(got, projectKey) {
		t.Fatalf("decryptKey under the active kid = %v", err)
	}
	if _, err := handler.decryptKey(stored, nil); err == nil {
		t.Fatal("a row wrapped under k2026 opened as legacy")
	}

	// A legacy row (NULL kid) wrapped under the legacy key.
	legacyRaw, _ := base64.URLEncoding.DecodeString(legacy)
	legacyRow, err := fernetEncrypt(legacyRaw, []byte(base64.URLEncoding.EncodeToString(projectKey)))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := handler.decryptKey(legacyRow, nil); err != nil || !bytes.Equal(got, projectKey) {
		t.Fatalf("decryptKey of a legacy row = %v", err)
	}

	gone := "retired-2025"
	_, err = handler.decryptKey(stored, &gone)
	var unknown *vaultkey.UnknownKeyIDError
	if !errors.As(err, &unknown) || unknown.KeyID != gone {
		t.Fatalf("decryptKey of an unknown kid = %v; want the typed error", err)
	}

	// A handler built with a bare master key (no ring) knows only legacy.
	bare := &Handler{masterKey: legacyRaw}
	if kid := bare.wrappingKeyID(); kid == nil || *kid != vaultkey.LegacyKeyID {
		t.Fatalf("bare wrappingKeyID = %v; want legacy", kid)
	}
	if _, err := bare.decryptKey(stored, &active); !errors.As(err, &unknown) {
		t.Fatalf("bare handler with a non-legacy kid = %v; want the typed error", err)
	}
	// No ring, no key: the unwrapped shape records no kid.
	if kid := (&Handler{}).wrappingKeyID(); kid != nil {
		t.Fatalf("unwrapped wrappingKeyID = %v; want NULL", *kid)
	}
}
