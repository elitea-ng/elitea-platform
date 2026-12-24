package gatewaygrant

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
)

// testProject is the project of every grant these tests mint.
var testProject = objectids.ProjectIDFromTestNumber(7)

// testUser is the user of every grant these tests mint.
var testUser = objectids.UserIDFromTestNumber(3)

const testMasterKey = "ZmDfcTF7_60GrrY167zsiPd67pEvs0aGOv2oasOM1Pg="

func testPair(t *testing.T) (*Minter, *Verifier) {
	t.Helper()
	ring, err := vaultkey.New(vaultkey.LegacyKeyID, map[string][]byte{vaultkey.LegacyKeyID: []byte(testMasterKey)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ring.Destroy)
	minter, err := NewMinter(ring)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := NewVerifier(ring)
	if err != nil {
		t.Fatal(err)
	}
	return minter, verifier
}

// mintPair mints a grant of testProject and its scope token.
func mintPair(t *testing.T, minter *Minter, binding Binding) (grant, token string) {
	t.Helper()
	grant, _, err := minter.Mint(testProject, testUser, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	token, err = minter.MintScope(grant, binding)
	if err != nil {
		t.Fatalf("%+v: %v", binding, err)
	}
	return grant, token
}

func TestBindingFor(t *testing.T) {
	for model, want := range map[string]Binding{
		"":                       BindNone,
		"gpt-4o":                 {Scope: ScopeModel, Model: "gpt-4o"},
		"openai/gpt-4o":          {Scope: ScopeModel, Model: "openai/gpt-4o"},
		strings.Repeat("m", 255): {Scope: ScopeModel, Model: strings.Repeat("m", 255)},
		strings.Repeat("m", 256): BindNone,
		"gpt\n4o":                BindNone,
		"x\u0001":                BindNone,
	} {
		if got := BindingFor(model); got != want {
			t.Errorf("BindingFor(%.20q) = %+v, want %+v", model, got, want)
		}
	}
}

// The grant is version 3 (ADR-0068): 97 bytes, the project and the user as
// their 16 raw bytes each. The gateway reads the same layout (elitea-llm-gateway
// credentialgrant).
func TestTheGrantIsVersion3(t *testing.T) {
	minter, _ := testPair(t)
	grant, _ := mintPair(t, minter, BindingFor("gpt-4o"))
	raw, err := base64.RawURLEncoding.Strict().DecodeString(grant)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 97 || raw[0] != 3 {
		t.Fatalf("grant of %d bytes, version %d; want 97 bytes, version 3", len(raw), raw[0])
	}
	if !bytes.Equal(raw[9:25], testProject[:]) {
		t.Fatalf("project bytes %x, want %x", raw[9:25], testProject[:])
	}
	if !bytes.Equal(raw[25:41], testUser[:]) {
		t.Fatalf("user bytes %x, want %x", raw[25:41], testUser[:])
	}
}

// A call with a user carries the user, and a call with no user (a
// project-scoped check) carries zero bytes and reads back as no user.
func TestTheGrantCarriesTheUserOrNone(t *testing.T) {
	minter, verifier := testPair(t)
	for name, user := range map[string]objectids.UserID{"a user": testUser, "no user": {}} {
		grant, _, err := minter.Mint(testProject, user, time.Time{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		claims, err := verifier.Verify(grant)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if claims.UserID != user {
			t.Errorf("%s: claims.UserID = %v, want %v", name, claims.UserID, user)
		}
	}
}

// A version 1 or 2 grant (a number as the user) never verifies, even with a
// right MAC, and a project that is not a GUID is never minted or read.
func TestOldVersionsAndTheNilGUIDAreRefused(t *testing.T) {
	minter, verifier := testPair(t)
	for _, tc := range []struct {
		name    string
		version byte
		size    int
	}{
		{"version 1", 1, 1 + 8 + 8 + 8 + callIDLen},
		{"version 2", 2, 1 + 8 + 16 + 8 + callIDLen},
		{"version 2 header on a version 3 payload", 2, payloadLen},
	} {
		payload := make([]byte, tc.size)
		payload[0] = tc.version
		payload[8] = 0xff
		payload[16] = 7
		old := base64.RawURLEncoding.EncodeToString(append(payload, sign(minter.key, payload)...))
		if _, err := verifier.Verify(old); !errors.Is(err, ErrMalformed) {
			t.Fatalf("%s: err = %v, want ErrMalformed", tc.name, err)
		}
	}
	for name, id := range map[string]objectids.ProjectID{"zero": {}} {
		if _, _, err := minter.Mint(id, testUser, time.Time{}); err == nil {
			t.Errorf("%s: Mint accepted the project", name)
		}
	}
	// A version 3 payload with the nil GUID and a right MAC is malformed.
	forged := make([]byte, payloadLen)
	forged[0] = version
	forged[8] = 0xff
	if _, err := verifier.Verify(base64.RawURLEncoding.EncodeToString(append(forged, sign(minter.key, forged)...))); !errors.Is(err, ErrMalformed) {
		t.Fatalf("nil GUID grant: err = %v, want ErrMalformed", err)
	}
}

// Every binding round trips under the MAC, and the longest token fits the
// bound the gateway applies to the metadata value.
func TestApplyScopeRoundTrips(t *testing.T) {
	minter, verifier := testPair(t)
	for _, binding := range []Binding{BindNone, BindProject, BindingFor("gpt-4o"), BindingFor(strings.Repeat("é", 127)), BindingFor(strings.Repeat("m", MaxModelBytes))} {
		grant, token := mintPair(t, minter, binding)
		if len(token) > MaxScopeEncodedBytes {
			t.Fatalf("%+v: token of %d bytes exceeds %d", binding, len(token), MaxScopeEncodedBytes)
		}
		claims, err := verifier.Verify(grant)
		if err != nil {
			t.Fatal(err)
		}
		if claims.Scope != ScopeProject {
			t.Fatalf("Verify scope = %v, want project", claims.Scope)
		}
		scoped, err := verifier.ApplyScope(claims, grant, token)
		if err != nil {
			t.Fatalf("%+v: %v", binding, err)
		}
		if scoped.Scope != binding.Scope || scoped.Model != binding.Model || scoped.CallID != claims.CallID || scoped.ProjectID != testProject {
			t.Fatalf("claims %+v for binding %+v", scoped, binding)
		}
	}
}

// Issue #3558: a grant with no token is refused, never widened to the project
// scope.
func TestNoTokenIsRefused(t *testing.T) {
	minter, verifier := testPair(t)
	grant, _ := mintPair(t, minter, BindNone)
	claims, err := verifier.Verify(grant)
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := verifier.ApplyScope(claims, grant, "")
	if !errors.Is(err, ErrScopeMissing) || scoped != (Claims{}) {
		t.Fatalf("scoped=%+v err=%v, want ErrScopeMissing and no claims", scoped, err)
	}
}

// A token of another grant, a changed token, or the grant itself in the
// token's place refuses: it never widens or moves a scope.
func TestAForeignOrForgedTokenIsRefused(t *testing.T) {
	minter, verifier := testPair(t)
	grant, token := mintPair(t, minter, BindingFor("gpt-4o"))
	_, otherToken := mintPair(t, minter, BindingFor("gpt-4o"))
	claims, err := verifier.Verify(grant)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(token)
	swapped := bytes.Replace(raw, []byte("gpt-4o"), []byte("gpt-4x"), 1)
	cut := append(bytes.Clone(raw[:len(raw)-macLen-1]), raw[len(raw)-macLen:]...)
	for name, forged := range map[string]string{
		"another grant's token": otherToken,
		"changed model":         base64.RawURLEncoding.EncodeToString(swapped),
		"cut model":             base64.RawURLEncoding.EncodeToString(cut),
		"the grant as a token":  grant,
		"not base64":            "%%%",
		"oversize":              strings.Repeat("A", MaxScopeEncodedBytes+1),
	} {
		if _, err := verifier.ApplyScope(claims, grant, forged); err != ErrScope {
			t.Errorf("%s: err = %v, want ErrScope", name, err)
		}
	}
	// A token is not a grant: the domain label keeps the MACs apart.
	if _, err := verifier.Verify(token); err == nil {
		t.Error("a scope token verified as a grant")
	}
}

func TestMintScopeRefusesAnInvalidBinding(t *testing.T) {
	minter, _ := testPair(t)
	grant, _, err := minter.Mint(testProject, testUser, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range []Binding{
		{},
		{Scope: 9},
		{Scope: ScopeModel},
		{Scope: ScopeNone, Model: "m"},
		{Scope: ScopeProject, Model: "m"},
		{Scope: ScopeModel, Model: strings.Repeat("m", MaxModelBytes+1)},
		{Scope: ScopeModel, Model: "a\x00b"},
	} {
		if _, err := minter.MintScope(grant, binding); err == nil {
			t.Errorf("MintScope accepted binding %+v", binding)
		}
	}
	if _, err := minter.MintScope("not-a-grant", BindProject); err == nil {
		t.Error("MintScope accepted a bad grant")
	}
}

func TestScopeString(t *testing.T) {
	for scope, want := range map[Scope]string{ScopeProject: "project", ScopeModel: "model", ScopeNone: "none", 0: "unknown"} {
		if scope.String() != want {
			t.Errorf("%d = %q", scope, scope.String())
		}
	}
}
