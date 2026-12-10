package microsoftapps

import (
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// Issue 2957: an envelope with no key id opens as legacy; one naming a key
// id the ring does not hold is refused with the typed error. A seed digest
// made under legacy still matches after the active key id changes.
func TestAppSecretSealKeyIDs(t *testing.T) {
	raw := vaultsealtest.Raw(0x42)
	aad := secretAAD{AppID: "app", ClientID: "c", KeyVersion: CurrentKeyVersion}
	s, err := newSealer(vaultsealtest.Ring(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.open(vaultsealtest.LegacyEnvelope(raw, KeyLabel, []byte("sec"), aad.bytes()), aad); err != nil || got.Reveal() != "sec" {
		t.Fatalf("legacy envelope: %v", err)
	}
	foreign, _ := newSealer(vaultsealtest.ForeignRing(raw, "k2"))
	_, err = s.open(foreign.seal("sec", aad), aad)
	if !errors.Is(err, ErrCustodyIntegrity) || !errors.Is(err, vaultkey.ErrUnknownKeyID) {
		t.Fatalf("unknown key id: %v", err)
	}
	digest := s.digest([]byte("seed"))
	if ok, active := foreign.seedMatches([]byte("seed"), digest); !ok || active {
		t.Fatalf("a legacy seed digest under a new active key id: matches %v active %v", ok, active)
	}
	if ok, _ := foreign.seedMatches([]byte("other"), digest); ok {
		t.Fatal("another seed matched")
	}
}
