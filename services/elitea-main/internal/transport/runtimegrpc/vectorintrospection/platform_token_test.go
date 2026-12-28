package vectorintrospection

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

const testPlatformSecret = "0123456789abcdef0123456789abcdef"

func newTestPlatformTokens(t *testing.T) *PlatformTokens {
	t.Helper()
	tokens, err := NewPlatformTokens(testPlatformSecret)
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}

func TestAPlatformTokenNamesOneProjectAndOneSource(t *testing.T) {
	tokens := newTestPlatformTokens(t)
	token, expires, err := tokens.Mint(objectids.ProjectIDFromTestNumber(7), "agent_memory", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, PlatformTokenPrefix) || time.Until(expires) <= 0 || time.Until(expires) > 11*time.Minute {
		t.Fatalf("token %q expires %v", token, expires)
	}
	response := tokens.verify(token)
	if !response.GetActive() || response.GetProjectId() != "00000000-0000-0000-0000-000000000007" || response.GetPrincipal() != platformPrincipal ||
		response.GetKind() != vectorv1.TokenKind_TOKEN_KIND_ENGINE_CALLBACK || response.GetExpiresAtUnix() != expires.Unix() ||
		len(response.GetAllowedSources()) != 1 || response.GetAllowedSources()[0] != vectorv1.Source_SOURCE_AGENT_MEMORY {
		t.Fatalf("response %v", response)
	}
}

func TestAnotherReplicaWithTheSameSecretVerifiesTheToken(t *testing.T) {
	token, _, err := newTestPlatformTokens(t).Mint(objectids.ProjectIDFromTestNumber(7), "agent_memory", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !newTestPlatformTokens(t).verify(token).GetActive() {
		t.Fatal("a replica with the same secret refused the token")
	}
	other, err := NewPlatformTokens("another-secret-of-enough-length")
	if err != nil {
		t.Fatal(err)
	}
	if other.verify(token).GetActive() {
		t.Fatal("a replica with another secret accepted the token")
	}
}

func TestAPlatformTokenIsRefusedWhenAltered(t *testing.T) {
	tokens := newTestPlatformTokens(t)
	token, _, err := tokens.Mint(objectids.ProjectIDFromTestNumber(7), "agent_memory", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.TrimPrefix(token, PlatformTokenPrefix)
	encoded, signature, _ := strings.Cut(body, ".")
	// Another project's payload under this MAC.
	other, _, _ := tokens.Mint(objectids.ProjectIDFromTestNumber(8), "agent_memory", time.Minute)
	otherEncoded, _, _ := strings.Cut(strings.TrimPrefix(other, PlatformTokenPrefix), ".")
	for name, bad := range map[string]string{
		"swapped payload": PlatformTokenPrefix + otherEncoded + "." + signature,
		"no signature":    PlatformTokenPrefix + encoded,
		"empty signature": PlatformTokenPrefix + encoded + ".",
		"garbage":         PlatformTokenPrefix + "x.y",
		"other prefix":    "elvc_" + body,
		"empty":           "",
	} {
		if tokens.verify(bad).GetActive() {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAPlatformTokenExpires(t *testing.T) {
	tokens := newTestPlatformTokens(t)
	token, _, err := tokens.Mint(objectids.ProjectIDFromTestNumber(7), "agent_memory", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tokens.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if tokens.verify(token).GetActive() {
		t.Fatal("an expired token was accepted")
	}
}

func TestMintRefusesAnUnknownSourceAProjectlessTokenAndMissingSecret(t *testing.T) {
	tokens := newTestPlatformTokens(t)
	if _, _, err := tokens.Mint(objectids.ProjectIDFromTestNumber(7), "toolkit_index", time.Minute); err == nil {
		t.Fatal("a claim-token source was minted")
	}
	if _, _, err := tokens.Mint(objectids.ProjectID{}, "agent_memory", time.Minute); err == nil {
		t.Fatal("a projectless token was minted")
	}
	if _, err := NewPlatformTokens("short"); err == nil {
		t.Fatal("a short secret was accepted")
	}
	// An over-long lifetime is capped, not honoured.
	_, expires, err := tokens.Mint(objectids.ProjectIDFromTestNumber(7), "agent_memory", 24*time.Hour)
	if err != nil || time.Until(expires) > MaxPlatformTokenLifetime+time.Second {
		t.Fatalf("lifetime %v %v", time.Until(expires), err)
	}
}

func TestTheServerAnswersPlatformTokensOnlyWhenItHasTheKey(t *testing.T) {
	server := newTestServer(t)
	token, _, err := newTestPlatformTokens(t).Mint(objectids.ProjectIDFromTestNumber(7), "agent_memory", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := &vectorv1.IntrospectTokenRequest{Token: token}
	response, err := server.IntrospectToken(peerContext("elitea-vector"), request)
	if err != nil || response.GetActive() {
		t.Fatalf("without the key: %v %v", response, err)
	}
	server.WithPlatformTokens(newTestPlatformTokens(t))
	response, err = server.IntrospectToken(peerContext("elitea-vector"), request)
	if err != nil || !response.GetActive() || response.GetProjectId() != "00000000-0000-0000-0000-000000000007" {
		t.Fatalf("with the key: %v %v", response, err)
	}
}

// Issue 2972: under the fallback kid the token keeps the three-part form
// before kids (today's key), which a replica of the previous release
// verifies during a rolling update; a keys-file kid names itself; a retired
// kid verifies only inside its overlap window.
func TestAPlatformTokenNamesItsKidAndRotates(t *testing.T) {
	encoded := base64.RawURLEncoding.EncodeToString([]byte(objectids.ProjectIDFromTestNumber(7).String() + "|" +
		strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10) + "|agent_memory"))
	derive := hmac.New(sha256.New, []byte(testPlatformSecret))
	derive.Write([]byte("elitea-vector-platform-token-v1"))
	old := PlatformTokenPrefix + encoded + "." + sign(derive.Sum(nil), encoded)
	if !newTestPlatformTokens(t).verify(old).GetActive() {
		t.Fatal("a token minted before the upgrade is refused")
	}
	before, _, err := newTestPlatformTokens(t).Mint(objectids.ProjectIDFromTestNumber(7), "agent_memory", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if parts := strings.Split(decodedPayload(t, before), "|"); len(parts) != 3 {
		t.Fatalf("the fallback kid minted a %d-part payload, want the three-part form", len(parts))
	}
	now := time.Now()
	file := []byte(`{"purposes":{"vector_token":{"active":"k2","keys":{` +
		`"k2":{"key":"` + strings.Repeat("B", 42) + `w"},` +
		`"app":{"verify_until":"` + now.Add(time.Hour).UTC().Format(time.RFC3339) + `"}}}}}`)
	clock := now
	registry, err := keys.New(keys.Options{ApplicationSecret: testPlatformSecret, File: file,
		Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := NewPlatformTokensFromKeys(registry.Purpose(keys.VectorToken))
	if err != nil {
		t.Fatal(err)
	}
	if !rotated.verify(before).GetActive() {
		t.Fatal("a token of the retired kid is refused inside its overlap window")
	}
	after, _, err := rotated.Mint(objectids.ProjectIDFromTestNumber(7), "agent_memory", time.Minute)
	if err != nil || !rotated.verify(after).GetActive() || newTestPlatformTokens(t).verify(after).GetActive() {
		t.Fatalf("a token of the active kid: err %v", err)
	}
	if parts := strings.Split(decodedPayload(t, after), "|"); len(parts) != 4 || parts[3] != "k2" {
		t.Fatalf("a keys-file kid's payload = %v, want it to name k2", parts)
	}
	clock = now.Add(2 * time.Hour)
	rotated.now = func() time.Time { return clock }
	if rotated.verify(before).GetActive() || rotated.verify(old).GetActive() {
		t.Fatal("a token of the retired kid verified after its overlap window")
	}
}

// decodedPayload answers the payload of a platform token, unverified.
func decodedPayload(t *testing.T, token string) string {
	t.Helper()
	encoded, _, _ := strings.Cut(strings.TrimPrefix(token, PlatformTokenPrefix), ".")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
