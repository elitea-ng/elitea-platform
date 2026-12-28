package provideroauth

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// Issue 2957: an envelope with no key id opens as legacy; one naming a key
// id the ring does not hold is refused with the typed error.
func TestGrantSealKeyIDs(t *testing.T) {
	raw := vaultsealtest.Raw(0x42)
	aad := GrantKey{TenantProjectID: objectids.ProjectIDFromTestNumber(1), Provider: "jira", TargetBindingID: "t", SubjectUserID: objectids.UserIDFromTestNumber(2), AgentBindingID: "a"}.
		aad("g").with(purposeAccess)
	s, err := newSealer(vaultsealtest.Ring(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.open(vaultsealtest.LegacyEnvelope(raw, KeyLabel, []byte("tok"), aad.bytes()), aad); err != nil || got != "tok" {
		t.Fatalf("legacy envelope: %q, %v", got, err)
	}
	foreign, _ := newSealer(vaultsealtest.ForeignRing(raw, "k2"))
	_, err = s.open(foreign.seal("tok", aad), aad)
	if !errors.Is(err, ErrCustodyIntegrity) || !errors.Is(err, vaultkey.ErrUnknownKeyID) {
		t.Fatalf("unknown key id: %v", err)
	}
	state := stateAAD{Provider: "jira", ExpiresAt: time.Unix(1, 0)}
	if got, err := s.open(vaultsealtest.LegacyEnvelope(raw, KeyLabel, []byte("v"), state.bytes()), state); err != nil || got != "v" {
		t.Fatalf("legacy consent state: %q, %v", got, err)
	}
}
