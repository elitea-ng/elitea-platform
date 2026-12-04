package keys

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The Set signs epoch links with the newest signing key, the key id in the
// signed bytes, and both keys of a rotation verify an epoch link.
func TestSetSignsAndVerifiesEpochLinks(t *testing.T) {
	_, pemA := newPrivateKey(t)
	_, pemB := newPrivateKey(t)
	signing := fmt.Sprintf(`{"keys":[{"id":"sign-a","private_key":%q,"created":%q},{"id":"sign-b","private_key":%q,"created":%q}]}`,
		pemA, day1.Format(time.RFC3339), pemB, day2.Format(time.RFC3339))
	set := Load(Config{Logger: discard(), Lookup: env(map[string]string{
		SigningKeyFileEnv: writeFile(t, t.TempDir(), "signing.json", signing),
	})})
	var seen string
	sig, err := set.SignEpochLink(func(keyID string) []byte {
		seen = keyID
		return securitysignal.LinkSignedBytes("7", 1, 2, securityaudit.ZeroHash, 3, keyID)
	})
	if err != nil || sig.KeyID != "sign-b" || seen != "sign-b" {
		t.Fatalf("SignEpochLink: %+v %v (message built for %q): the newest key must sign", sig, err, seen)
	}
	pubs, err := set.EpochLinkPublicKeys()
	if err != nil || len(pubs) != 2 || pubs[0].ID != "sign-b" {
		t.Fatalf("EpochLinkPublicKeys: %+v %v", pubs, err)
	}
}

// With no signing key, SignEpochLink reports the key missing (the link is
// then written unsigned) and the posture names the signing key.
func TestEpochLinkSigningWithoutAKey(t *testing.T) {
	set := Load(Config{Logger: discard()})
	if _, err := set.SignEpochLink(func(string) []byte { return []byte("m") }); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("SignEpochLink without a key: %v", err)
	}
	if _, err := set.EpochLinkPublicKeys(); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("EpochLinkPublicKeys without a key: %v", err)
	}
	if e := entryOf(set, KindSigning); e.State != StateMissing {
		t.Fatalf("posture of the signing key: %+v", e)
	}
}

// A nil Set (a typed nil in the LinkSigner interface) reports the key
// missing rather than panicking inside the rotation's transaction.
func TestNilSetEpochLinkSigning(t *testing.T) {
	var set *Set
	if _, err := set.SignEpochLink(func(string) []byte { return nil }); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("nil set: %v", err)
	}
	if _, err := set.EpochLinkPublicKeys(); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("nil set public keys: %v", err)
	}
}
