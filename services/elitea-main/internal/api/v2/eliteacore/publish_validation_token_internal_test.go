package eliteacore

import (
	"crypto/hmac"
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

// The approval token used to be checked for its SHAPE alone, so any string of
// sixteen lowercase hexadecimal characters skipped the pre-publish quality gate
// on any version (issue 855). These tests pin the four things that make it a
// grant instead: it verifies for the version it was issued for, it does not
// verify for another one, it cannot be produced without the signing secret, and
// it stops working when it is old.

const testContentHash = "1111111111111111111111111111111111111111111111111111111111111111"

func TestAnIssuedTokenVerifiesForItsOwnVersion(t *testing.T) {
	now := time.Now()
	token := issuePublishValidationToken(objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now.Add(publishValidationTokenTTL))

	// The fallback kid signs the form without a tag (issue 2972).
	if len(token) != publishLegacyTokenLen || !isLowerHex(token) {
		t.Fatalf("token = %q, want %d lowercase hexadecimal characters", token, publishLegacyTokenLen)
	}
	if verdict := verifyPublishValidationToken(token, objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now); verdict != publishTokenValid {
		t.Fatalf("verdict = %d (%s), want valid", verdict, publishTokenRefusal(verdict))
	}
}

func TestATokenIssuedForAnotherVersionIsRefused(t *testing.T) {
	now := time.Now()
	token := issuePublishValidationToken(objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now.Add(publishValidationTokenTTL))

	verdict := verifyPublishValidationToken(token, objectids.ApplicationVersionIDFromTestNumber(43), testContentHash, now)
	if verdict != publishTokenForged {
		t.Fatalf("verdict = %d, want forged", verdict)
	}
	if refusal := publishTokenRefusal(verdict); !strings.Contains(refusal, "not issued for this version") {
		t.Errorf("refusal = %q, want it to name the version", refusal)
	}
}

// TestAWellFormedTokenNobodyIssuedIsRefused is the case the old shape check
// could not answer: a string that LOOKS exactly like a token, because it was
// built to.
func TestAWellFormedTokenNobodyIssuedIsRefused(t *testing.T) {
	forged := strings.Repeat("ab", publishValidationTokenLen/2)
	if len(forged) != publishValidationTokenLen || !isLowerHex(forged) {
		t.Fatalf("the forged token is not well formed: %q", forged)
	}
	if verdict := verifyPublishValidationToken(forged, objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, time.Now()); verdict != publishTokenForged {
		t.Fatalf("verdict = %d, want forged", verdict)
	}
}

func TestATokenOfTheWrongShapeIsRefusedAsMalformed(t *testing.T) {
	for name, token := range map[string]string{
		"the old sixteen-character shape": "0123456789abcdef",
		"another platform's claim":        "X:42:0123456789abcdef:1700000000",
		"upper case":                      strings.ToUpper(issuePublishValidationToken(objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, time.Now().Add(time.Hour))),
		"empty":                           "",
	} {
		if verdict := verifyPublishValidationToken(token, objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, time.Now()); verdict != publishTokenMalformed {
			t.Errorf("%s: verdict = %d, want malformed", name, verdict)
		}
	}
}

func TestAnExpiredTokenIsRefused(t *testing.T) {
	issued := time.Now().Add(-2 * publishValidationTokenTTL)
	token := issuePublishValidationToken(objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, issued.Add(publishValidationTokenTTL))

	verdict := verifyPublishValidationToken(token, objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, time.Now())
	if verdict != publishTokenExpired {
		t.Fatalf("verdict = %d, want expired", verdict)
	}
	// …and the same token verified while it was still alive, so what this
	// measures is the expiry and not a broken signature.
	if verdict := verifyPublishValidationToken(token, objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, issued); verdict != publishTokenValid {
		t.Fatalf("verdict inside the window = %d, want valid", verdict)
	}
}

// TestATokenIsRefusedWhenTheVersionChanged pins the reason the token carries a
// fingerprint at all: a check that passed describes the agent as it was, and an
// agent edited afterwards has not been checked.
func TestATokenIsRefusedWhenTheVersionChanged(t *testing.T) {
	now := time.Now()
	token := issuePublishValidationToken(objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now.Add(publishValidationTokenTTL))
	changed := strings.Repeat("2", 64)

	if verdict := verifyPublishValidationToken(token, objectids.ApplicationVersionIDFromTestNumber(42), changed, now); verdict != publishTokenStale {
		t.Fatalf("verdict = %d, want stale", verdict)
	}
	// A version that cannot be read at all fingerprints as the empty string,
	// which no token matches.
	if verdict := verifyPublishValidationToken(token, objectids.ApplicationVersionIDFromTestNumber(42), "", now); verdict != publishTokenStale {
		t.Fatalf("verdict for an unreadable version = %d, want stale", verdict)
	}
}

// Issue 1989: replicas share the publish_validation purpose, so the grant a
// check issues on one replica must verify on another. A per-process random
// secret made the publish refuse with validation_token_invalid. Issue 2972:
// the key is the registry's; under the fallback kid the token keeps the form
// before kids, byte for byte, so a replica of the previous release verifies
// it during a rolling update; a keys-file kid adds its tag.
func TestPublishValidationTokensFollowTheRegistry(t *testing.T) {
	previous := publishValidationPurpose.Load()
	t.Cleanup(func() { publishValidationPurpose.Store(previous) })
	now := time.Now()
	replica := func(secret string) *keys.Purpose {
		t.Helper()
		registry, err := keys.New(keys.Options{ApplicationSecret: secret})
		if err != nil {
			t.Fatal(err)
		}
		return registry.Purpose(keys.PublishValidation)
	}

	SetPublishValidationKeys(replica("shared-application-key-of-32-bytes!!"))
	token := issuePublishValidationToken(objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now.Add(publishValidationTokenTTL))
	if len(token) != publishLegacyTokenLen {
		t.Fatalf("the fallback kid did not sign the form before kids: %q", token)
	}
	SetPublishValidationKeys(replica("shared-application-key-of-32-bytes!!"))
	if verdict := verifyPublishValidationToken(token, objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now); verdict != publishTokenValid {
		t.Fatalf("another replica refused the token: %d", verdict)
	}
	// The form before kids: today's key under the same label, no tag.
	mac := hmac.New(sha256.New, []byte("shared-application-key-of-32-bytes!!"))
	mac.Write([]byte(publishValidationLabel))
	old := token[:publishLegacyTokenLen-publishTokenSignatureChars] +
		publishValidationSignature(mac.Sum(nil), objectids.ApplicationVersionIDFromTestNumber(42).String(), token[:publishTokenExpiryChars], testContentHash)
	if old != token {
		t.Fatalf("the fallback kid's token differs from the previous release's: %q != %q", token, old)
	}
	if verdict := verifyPublishValidationToken(old, objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now); verdict != publishTokenValid {
		t.Fatalf("a token issued before the upgrade is refused: %d", verdict)
	}
	// A keys-file kid names itself, and the fallback kid's token still
	// verifies inside its overlap window.
	rotated, err := keys.New(keys.Options{
		ApplicationSecret: "shared-application-key-of-32-bytes!!",
		File: []byte(`{"purposes":{"publish_validation":{"active":"k2","keys":{` +
			`"k2":{"key":"` + strings.Repeat("A", 42) + `w"},` +
			`"app":{"verify_until":"` + now.Add(24*time.Hour).UTC().Format(time.RFC3339) + `"}}}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	SetPublishValidationKeys(rotated.Purpose(keys.PublishValidation))
	tagged := issuePublishValidationToken(objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now.Add(publishValidationTokenTTL))
	if len(tagged) != publishValidationTokenLen || !strings.HasSuffix(tagged, keys.KeyIDTag("k2")) {
		t.Fatalf("a keys-file kid's token does not name its kid: %q", tagged)
	}
	for name, candidate := range map[string]string{"tagged": tagged, "fallback": token} {
		if verdict := verifyPublishValidationToken(candidate, objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now); verdict != publishTokenValid {
			t.Fatalf("the %s token is refused after rotation: %d", name, verdict)
		}
	}
	SetPublishValidationKeys(replica("shared-application-key-of-32-bytes!!"))
	SetPublishValidationKeys(replica("another-application-key-of-32-bytes!"))
	if verdict := verifyPublishValidationToken(token, objectids.ApplicationVersionIDFromTestNumber(42), testContentHash, now); verdict != publishTokenForged {
		t.Fatalf("a replica with another key accepted the token: %d", verdict)
	}
	// An unconfigured purpose keeps the key in place.
	installed := publishValidationPurpose.Load()
	SetPublishValidationKeys(keys.Ephemeral(keys.PublishValidation).WithoutKeys())
	if publishValidationPurpose.Load() != installed {
		t.Fatal("an unconfigured purpose replaced the key")
	}
}

func TestTheWithdrawnNameFitsTheColumn(t *testing.T) {
	long := strings.Repeat("n", versionNameMaxLen)
	name := withdrawnVersionName(long, 7)
	if len([]rune(name)) != versionNameMaxLen {
		t.Fatalf("name length = %d, want %d", len([]rune(name)), versionNameMaxLen)
	}
	if !strings.HasSuffix(name, withdrawnNameMarker+"7") {
		t.Errorf("name = %q, want it to end with the counter", name)
	}
	if short := withdrawnVersionName("v-one", 1); short != "v-one-withdrawn-1" {
		t.Errorf("name = %q, want v-one-withdrawn-1", short)
	}
}
