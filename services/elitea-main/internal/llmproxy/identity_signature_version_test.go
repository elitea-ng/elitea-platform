package llmproxy

// The SIGNING half of the v1/v2 compatibility pair.
//
// The canonical string this file produces is verified by a DIFFERENT GO MODULE
// (services/elitea-llm-gateway/internal/llmproxy). The two cannot import each
// other, so the only way to hold them to one wire format is for both to assert
// the same frozen literals. The three constants below are byte-for-byte the
// ones in that module's identity_signature_version_test.go; if either side
// changes them alone, its own suite fails rather than production.
//
// Why it matters more than usual here: adding a field to the signed tuple in
// place would fail EVERY gateway request in both directions for the length of a
// rolling deploy. So v1 keeps signing exactly what it always signed, v2 is used
// only when there is an execution id to cover, and the gateway accepts both.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
)

const (
	frozenSecret = "shared-identity-secret"

	// sha256_hmac("v1\n00000000-0000-0000-0000-000000000042\n00000000-0000-0000-0000-000000000007\ntenant-a") under frozenSecret.
	frozenV1Digest = "sha256=4fbb17cce2e1066afbf4758d9b129df4dfaf4b0bf47a7d63f4736ac339b34359"
	// sha256_hmac("v2\n00000000-0000-0000-0000-000000000042\n00000000-0000-0000-0000-000000000007\ntenant-a\nexec-9") under frozenSecret.
	frozenV2Digest = "sha256=ca48f5b2e3bf2ebf16bd11ca6afe375ae94b950e1c13fede3575e8bf3aa701a8"
)

func frozenHMAC(t *testing.T, message string) string {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(frozenSecret))
	mac.Write([]byte(message))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// TestFrozenDigestsMatchTheCanonicalStrings anchors the literals to the strings
// they claim to be, independently of the signing helper.
func TestFrozenDigestsMatchTheCanonicalStrings(t *testing.T) {
	if got := frozenHMAC(t, "v1\n00000000-0000-0000-0000-000000000042\n00000000-0000-0000-0000-000000000007\ntenant-a"); got != frozenV1Digest {
		t.Fatalf("frozen v1 digest is stale: computed %s, literal %s", got, frozenV1Digest)
	}
	if got := frozenHMAC(t, "v2\n00000000-0000-0000-0000-000000000042\n00000000-0000-0000-0000-000000000007\ntenant-a\nexec-9"); got != frozenV2Digest {
		t.Fatalf("frozen v2 digest is stale: computed %s, literal %s", got, frozenV2Digest)
	}
}

// TestSignV1IsUnchanged: an identity with no execution id must produce exactly
// the bytes it produced before the v2 scheme existed. A gateway that has not
// been redeployed accepts nothing else.
func TestSignV1IsUnchanged(t *testing.T) {
	id := identity{projectID: "00000000-0000-0000-0000-000000000042", userID: "00000000-0000-0000-0000-000000000007", tenantID: "tenant-a"}
	if got, want := id.canonical(signatureVersionV1), "v1\n00000000-0000-0000-0000-000000000042\n00000000-0000-0000-0000-000000000007\ntenant-a"; got != want {
		t.Fatalf("v1 canonical = %q, want %q", got, want)
	}
	if got := id.sign([]byte(frozenSecret)); got != frozenV1Digest {
		t.Fatalf("v1 signature = %s, want %s (a gateway on the old scheme will reject anything else)", got, frozenV1Digest)
	}
}

// TestSignV2CoversTheExecutionID: with an execution id present the edge signs
// v2, and the gateway's own frozen v2 digest is what it must produce.
func TestSignV2CoversTheExecutionID(t *testing.T) {
	id := identity{projectID: "00000000-0000-0000-0000-000000000042", userID: "00000000-0000-0000-0000-000000000007", tenantID: "tenant-a", executionID: "exec-9"}
	if got, want := id.canonical(signatureVersionV2), "v2\n00000000-0000-0000-0000-000000000042\n00000000-0000-0000-0000-000000000007\ntenant-a\nexec-9"; got != want {
		t.Fatalf("v2 canonical = %q, want %q", got, want)
	}
	if got := id.sign([]byte(frozenSecret)); got != frozenV2Digest {
		t.Fatalf("v2 signature = %s, want %s", got, frozenV2Digest)
	}
}

// TestVerifyIdentitySignature_AcceptsBothSchemes mirrors the gateway's
// acceptance rule on this side, so a divergence shows up here too.
func TestVerifyIdentitySignature_AcceptsBothSchemes(t *testing.T) {
	v1 := http.Header{}
	v1.Set(HeaderProjectID, "00000000-0000-0000-0000-000000000042")
	v1.Set(HeaderUserID, "00000000-0000-0000-0000-000000000007")
	v1.Set(HeaderTenantID, "tenant-a")
	v1.Set(HeaderSignature, frozenV1Digest)
	if !verifyIdentitySignature(v1, []byte(frozenSecret)) {
		t.Fatal("a v1-signed tuple must still verify")
	}

	v2 := http.Header{}
	v2.Set(HeaderProjectID, "00000000-0000-0000-0000-000000000042")
	v2.Set(HeaderUserID, "00000000-0000-0000-0000-000000000007")
	v2.Set(HeaderTenantID, "tenant-a")
	v2.Set(HeaderExecutionID, "exec-9")
	v2.Set(HeaderSignature, frozenV2Digest)
	if !verifyIdentitySignature(v2, []byte(frozenSecret)) {
		t.Fatal("a v2-signed tuple must verify")
	}
}

// TestVerifyIdentitySignature_RefusesAV1SignatureBesideAnExecutionID: the v1
// string does not cover the id, so accepting the pair would make the id
// caller-attachable — the one thing signing it prevents.
func TestVerifyIdentitySignature_RefusesAV1SignatureBesideAnExecutionID(t *testing.T) {
	h := http.Header{}
	h.Set(HeaderProjectID, "00000000-0000-0000-0000-000000000042")
	h.Set(HeaderUserID, "00000000-0000-0000-0000-000000000007")
	h.Set(HeaderTenantID, "tenant-a")
	h.Set(HeaderSignature, frozenV1Digest)
	h.Set(HeaderExecutionID, "exec-forged")
	if verifyIdentitySignature(h, []byte(frozenSecret)) {
		t.Fatal("a v1 signature must not authenticate an execution id it does not cover")
	}
}

// TestExecutionIDFromHeader_DropsWhatItCannotVouchFor.
//
// The execution id is the ONLY part of the signed tuple a caller supplies, so
// it is the only one that has to be validated. An invalid value is dropped, not
// refused: it decorates analytics and decides nothing, so a malformed header
// must cost a row in a breakdown and not the request.
func TestExecutionIDFromHeader_DropsWhatItCannotVouchFor(t *testing.T) {
	for name, value := range map[string]string{
		"a header split":        "exec-9\r\nX-Injected: 1",
		"a space":               "exec 9",
		"a slash":               "exec/9",
		"a percent escape":      "exec%0d9",
		"over the length bound": strings.Repeat("e", maxExecutionIDLen+1),
		// A `:` is reserved for the attributions elitea-main signs in
		// process. An inbound one names an evaluation run or a derived id.
		"an evaluation attribution": "eval:12:judge:case-1",
		"a derived attribution":     "exec-9:child",
		"any colon":                 "01JQ_A.B:C",
	} {
		h := http.Header{}
		h.Set(HeaderExecutionID, value)
		if got := executionIDFromHeader(h); got != "" {
			t.Errorf("%s: executionIDFromHeader = %q, want the value dropped", name, got)
		}
	}

	for _, value := range []string{"exec-9", "01JQ_A.B-C", "3f2a9c1e-7b4d-4e8a-9f00-1c2d3e4f5a6b", strings.Repeat("e", maxExecutionIDLen)} {
		h := http.Header{}
		h.Set(HeaderExecutionID, value)
		if got := executionIDFromHeader(h); got != value {
			t.Errorf("executionIDFromHeader(%q) = %q, want it kept", value, got)
		}
	}
}

// TestInjectIdentity_ReadsTheExecutionIDBeforeStrippingIt is the ordering trap.
//
// injectIdentity strips every X-Elitea-* header off the outbound request, and
// the outbound header map is a COPY of the inbound one — so an execution id
// read after the strip is always empty. That failure is silent: the column
// would be NULL on every row and the agent breakdown empty forever, with
// nothing erroring.
func TestInjectIdentity_ReadsTheExecutionIDBeforeStrippingIt(t *testing.T) {
	out := http.Header{}
	out.Set(HeaderExecutionID, "exec-9")
	// A client-spoofed project id must still be replaced by the edge-resolved
	// one (here: absent), which is what the strip is for.
	out.Set(HeaderProjectID, "999")

	injectIdentity(t.Context(), out, []byte(frozenSecret), nil)

	if got := out.Get(HeaderExecutionID); got != "exec-9" {
		t.Fatalf("execution id header = %q, want it read before the strip and re-emitted", got)
	}
	if got := out.Get(HeaderProjectID); got != "" {
		t.Fatalf("a client-supplied project id survived the strip: %q", got)
	}
}

// TestInjectIdentity_AnInvalidExecutionIDLeavesNoHeader: the drop has to happen
// before the header is re-emitted, or an unvalidated value would be forwarded
// under a name the gateway trusts.
func TestInjectIdentity_AnInvalidExecutionIDLeavesNoHeader(t *testing.T) {
	out := http.Header{}
	out.Set(HeaderExecutionID, "exec 9")

	injectIdentity(t.Context(), out, []byte(frozenSecret), nil)

	if got := out.Get(HeaderExecutionID); got != "" {
		t.Fatalf("an invalid execution id was forwarded as %q", got)
	}
}

// The v3 literal (ADR-0058 E1.19, #2567): byte for byte the gateway's.
// sha256_hmac("v3\n00000000-0000-0000-0000-000000000042\n00000000-0000-0000-0000-000000000007\ntenant-a\nexec-9\nworker") under frozenSecret.
const frozenV3Digest = "sha256=f76bf612d2f4da79ada56fb1bbaa29cc0133563f99d241a8d149f40b3c45380f"

func TestFrozenV3DigestMatchesItsCanonicalString(t *testing.T) {
	if got := frozenHMAC(t, "v3\n00000000-0000-0000-0000-000000000042\n00000000-0000-0000-0000-000000000007\ntenant-a\nexec-9\nworker"); got != frozenV3Digest {
		t.Fatalf("frozen v3 digest is stale: computed %s, literal %s", got, frozenV3Digest)
	}
	id := identity{projectID: "00000000-0000-0000-0000-000000000042", userID: "00000000-0000-0000-0000-000000000007", tenantID: "tenant-a", executionID: "exec-9", assembler: "worker"}
	if got := id.canonical(signatureVersionV3); got != "v3\n00000000-0000-0000-0000-000000000042\n00000000-0000-0000-0000-000000000007\ntenant-a\nexec-9\nworker" {
		t.Fatalf("v3 canonical = %q", got)
	}
	if got := id.sign([]byte(frozenSecret)); got != frozenV3Digest {
		t.Fatalf("v3 signature = %s, want %s", got, frozenV3Digest)
	}
}
