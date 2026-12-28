package delegationstore

import (
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// Issue 2957: an envelope with no key id opens as legacy; one naming a key
// id the ring does not hold is refused with the typed error.
func TestAssertionSealKeyIDs(t *testing.T) {
	raw := vaultsealtest.Raw(0x42)
	aad := DelegationAAD{TenantProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), DelegationID: "d", ExpiresAt: time.Unix(9, 0)}
	s, err := newSealer(vaultsealtest.Ring(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.open(vaultsealtest.LegacyEnvelope(raw, KeyLabel, []byte("as"), aad.bytes()), aad); err != nil || got != "as" {
		t.Fatalf("legacy envelope: %q, %v", got, err)
	}
	foreign, _ := newSealer(vaultsealtest.ForeignRing(raw, "k2"))
	_, err = s.open(foreign.seal("as", aad), aad)
	if !errors.Is(err, ErrCustodyIntegrity) || !errors.Is(err, vaultkey.ErrUnknownKeyID) {
		t.Fatalf("unknown key id: %v", err)
	}
}
