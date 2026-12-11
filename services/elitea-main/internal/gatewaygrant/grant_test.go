package gatewaygrant

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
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

func TestBindingFor(t *testing.T) {
	for model, want := range map[string]Binding{
		"":                       BindNone,
		"gpt-4o":                 {Scope: ScopeModel, Model: "gpt-4o"},
		"openai/gpt-4o":          {Scope: ScopeModel, Model: "openai/gpt-4o"},
		strings.Repeat("m", 128): {Scope: ScopeModel, Model: strings.Repeat("m", 128)},
		strings.Repeat("m", 129): BindProject,
		"gpt\n4o":                BindProject,
	} {
		if got := BindingFor(model); got != want {
			t.Errorf("BindingFor(%.20q) = %+v, want %+v", model, got, want)
		}
	}
}

// Every binding round trips, under the MAC, and the longest one fits the
// bound the gateway applies to the metadata value.
func TestMintBindsTheScopeAndTheModel(t *testing.T) {
	minter, verifier := testPair(t)
	for _, binding := range []Binding{BindNone, BindProject, BindingFor("gpt-4o"), BindingFor(strings.Repeat("é", 64))} {
		grant, callID, err := minter.Mint(7, 3, time.Time{}, binding)
		if err != nil {
			t.Fatalf("%+v: %v", binding, err)
		}
		if len(grant) > MaxEncodedBytes {
			t.Fatalf("%+v: grant of %d bytes exceeds %d", binding, len(grant), MaxEncodedBytes)
		}
		claims, err := verifier.Verify(grant)
		if err != nil {
			t.Fatalf("%+v: %v", binding, err)
		}
		if claims.Scope != binding.Scope || claims.Model != binding.Model || claims.CallID != callID || claims.ProjectID != 7 {
			t.Fatalf("claims %+v for binding %+v", claims, binding)
		}
	}
}

func TestMintRefusesAnInvalidBinding(t *testing.T) {
	minter, _ := testPair(t)
	for _, binding := range []Binding{
		{},
		{Scope: 9},
		{Scope: ScopeModel},
		{Scope: ScopeNone, Model: "m"},
		{Scope: ScopeProject, Model: "m"},
		{Scope: ScopeModel, Model: strings.Repeat("m", MaxModelBytes+1)},
		{Scope: ScopeModel, Model: "a\x00b"},
	} {
		if _, _, err := minter.Mint(7, 3, time.Time{}, binding); err == nil {
			t.Errorf("Mint accepted binding %+v", binding)
		}
	}
}

// The model is under the MAC: a grant whose model is changed, cut or grown
// does not verify.
func TestTheModelCannotBeChanged(t *testing.T) {
	minter, verifier := testPair(t)
	grant, _, err := minter.Mint(7, 3, time.Time{}, BindingFor("gpt-4o"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(grant)
	swapped := bytes.Replace(raw, []byte("gpt-4o"), []byte("gpt-4x"), 1)
	for name, forged := range map[string][]byte{
		"changed": swapped,
		"cut":     append(bytes.Clone(raw[:len(raw)-macLen-1]), raw[len(raw)-macLen:]...),
		"grown":   append(append(bytes.Clone(raw[:len(raw)-macLen]), 'x'), raw[len(raw)-macLen:]...),
	} {
		if _, err := verifier.Verify(base64.RawURLEncoding.EncodeToString(forged)); err == nil {
			t.Errorf("a %s model verified", name)
		}
	}
}

// A version 1 grant (an older Main during a rolling upgrade) still verifies
// and reads as project scope.
func TestAVersion1GrantReadsAsProjectScope(t *testing.T) {
	minter, verifier := testPair(t)
	payload := make([]byte, headLen)
	payload[0] = version1
	binary.BigEndian.PutUint64(payload[1:9], uint64(time.Now().Add(time.Minute).UnixMilli())) //nolint:gosec // a time after 1970
	binary.BigEndian.PutUint64(payload[9:17], 7)
	binary.BigEndian.PutUint64(payload[17:25], 3)
	copy(payload[25:], bytes.Repeat([]byte{0xab}, callIDLen))
	mac := hmac.New(sha256.New, minter.key)
	mac.Write(payload)
	claims, err := verifier.Verify(base64.RawURLEncoding.EncodeToString(append(payload, mac.Sum(nil)...)))
	if err != nil {
		t.Fatal(err)
	}
	if claims.Scope != ScopeProject || claims.Model != "" || claims.ProjectID != 7 {
		t.Fatalf("claims = %+v", claims)
	}
}

// A MACed payload with a bad shape is malformed, not trusted.
func TestAMalformedBindingIsRefused(t *testing.T) {
	minter, verifier := testPair(t)
	sign := func(payload []byte) string {
		mac := hmac.New(sha256.New, minter.key)
		mac.Write(payload)
		return base64.RawURLEncoding.EncodeToString(append(bytes.Clone(payload), mac.Sum(nil)...))
	}
	base := func(scope Scope, model string, declared int) []byte {
		p := make([]byte, v2FixedLen, v2FixedLen+len(model))
		p[0] = version
		binary.BigEndian.PutUint64(p[1:9], uint64(time.Now().Add(time.Minute).UnixMilli())) //nolint:gosec // a time after 1970
		binary.BigEndian.PutUint64(p[9:17], 7)
		p[headLen] = byte(scope)
		p[headLen+1] = byte(declared)
		return append(p, model...)
	}
	for name, payload := range map[string][]byte{
		"length too long":     base(ScopeModel, "m", 2),
		"length too short":    base(ScopeModel, "mm", 1),
		"unknown scope":       base(9, "", 0),
		"model on scope none": base(ScopeNone, "m", 1),
		"model scope, empty":  base(ScopeModel, "", 0),
		"v1 with a binding":   append([]byte{version1}, base(ScopeModel, "m", 1)[1:]...),
	} {
		if _, err := verifier.Verify(sign(payload)); Reason(err) != "malformed" {
			t.Errorf("%s: %v, want malformed", name, err)
		}
	}
}

func TestScopeString(t *testing.T) {
	for scope, want := range map[Scope]string{ScopeProject: "project", ScopeModel: "model", ScopeNone: "none", 0: "unknown"} {
		if scope.String() != want {
			t.Errorf("%d = %q", scope, scope.String())
		}
	}
}
