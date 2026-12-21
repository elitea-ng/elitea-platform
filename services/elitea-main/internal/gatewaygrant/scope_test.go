package gatewaygrant

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
)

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

// mintPair mints a grant of project 7 and its scope token.
func mintPair(t *testing.T, minter *Minter, binding Binding) (grant, token string) {
	t.Helper()
	grant, _, err := minter.Mint(7, 3, time.Time{})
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

// Rollout pairing: a new Main with a gateway of the release before. The
// grant keeps the exact version 1 shape that the old gateway's ParseScope
// and an old Main's Verify demand: 73 bytes, version 1.
func TestTheGrantKeepsTheVersion1Shape(t *testing.T) {
	minter, _ := testPair(t)
	grant, _ := mintPair(t, minter, BindingFor("gpt-4o"))
	raw, err := base64.RawURLEncoding.Strict().DecodeString(grant)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 73 || raw[0] != 1 {
		t.Fatalf("grant of %d bytes, version %d; want 73 bytes, version 1", len(raw), raw[0])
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
		if scoped.Scope != binding.Scope || scoped.Model != binding.Model || scoped.CallID != claims.CallID || scoped.ProjectID != 7 {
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
	grant, _, err := minter.Mint(7, 3, time.Time{})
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
