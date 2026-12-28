package governedmcp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// Issue 2957: a reference with no key id opens as legacy; one naming a key
// id the ring does not hold is refused.
func TestReferenceKeyIDs(t *testing.T) {
	raw := vaultsealtest.Raw(0x42)
	refs, err := NewReferences(vaultsealtest.Ring(raw), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := json.Marshal(sealedRequirement{TenantProjectID: objectids.ProjectIDFromTestNumber(3), SubjectUserID: objectids.UserIDFromTestNumber(4), ExpiresAt: time.Now().Add(time.Minute).UnixMilli()})
	old := ReferencePrefix + base64.RawURLEncoding.EncodeToString(vaultsealtest.LegacyEnvelope(raw, ReferenceLabel, plain, []byte(ReferenceLabel)))
	if _, err := refs.Open(old, objectids.ProjectIDFromTestNumber(3), objectids.UserIDFromTestNumber(4)); err != nil {
		t.Fatalf("legacy reference: %v", err)
	}
	foreign, _ := NewReferences(vaultsealtest.ForeignRing(raw, "k2"), time.Hour)
	sealed := foreign.aead.Seal(plain, []byte(ReferenceLabel))
	if _, err := refs.aead.Open(sealed, []byte(ReferenceLabel)); !errors.Is(err, vaultkey.ErrUnknownKeyID) {
		t.Fatalf("unknown key id: %v", err)
	}
	if _, err := refs.Open(ReferencePrefix+base64.RawURLEncoding.EncodeToString(sealed), objectids.ProjectIDFromTestNumber(3), objectids.UserIDFromTestNumber(4)); !errors.Is(err, ErrReferenceInvalid) {
		t.Fatalf("unknown key id through Open: %v", err)
	}
}
