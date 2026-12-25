package mcpoauth

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// Issue 2957: an envelope with no key id opens as legacy; one naming a key
// id the ring does not hold is refused with the typed error. Both labels.
func TestMCPOAuthSealKeyIDs(t *testing.T) {
	raw := vaultsealtest.Raw(7)
	for _, label := range []string{ClientsKeyLabel, TokensKeyLabel} {
		aad := tokenAAD("r", TokenBinding{ProjectID: objectids.ProjectIDFromTestNumber(1)}, time.Unix(1, 0))
		s, err := vaultseal.New(vaultsealtest.Ring(raw), label)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.Open(vaultsealtest.LegacyEnvelope(raw, label, []byte("x"), aad), aad); err != nil || string(got) != "x" {
			t.Fatalf("%s legacy envelope: %v", label, err)
		}
		foreign, _ := vaultseal.New(vaultsealtest.ForeignRing(raw, "k2"), label)
		if _, err := s.Open(foreign.Seal([]byte("x"), aad), aad); !errors.Is(err, vaultkey.ErrUnknownKeyID) {
			t.Fatalf("%s unknown key id: %v", label, err)
		}
	}
	if _, err := NewTokens(nil, nil); err == nil {
		t.Fatal("NewTokens without a ring")
	}
}
