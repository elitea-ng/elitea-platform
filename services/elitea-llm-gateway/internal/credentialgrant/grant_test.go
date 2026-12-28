package credentialgrant

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func grantOf(version byte, notAfter int64, project objectids.ProjectID, size int) string {
	raw := make([]byte, size)
	raw[0] = version
	if size >= 25 {
		v := notAfter
		for i := 7; i >= 0; i-- {
			raw[1+i] = byte(v)
			v >>= 8
		}
		copy(raw[9:25], project[:])
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func guid(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }

func TestParseScope(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	scope, ok := ParseScope(grantOf(3, at.UnixMilli(), guid(42), grantLen))
	if !ok || scope.ProjectID != "00000000-0000-0000-0000-000000000042" || !scope.NotAfter.Equal(at) {
		t.Fatalf("scope=%+v ok=%v", scope, ok)
	}
	for name, grant := range map[string]string{
		"empty":          "",
		"version 1":      grantOf(1, at.UnixMilli(), guid(42), grantLen),
		"version 2":      grantOf(2, at.UnixMilli(), guid(42), grantLen),
		"version 4":      grantOf(4, at.UnixMilli(), guid(42), grantLen),
		"short":          grantOf(3, at.UnixMilli(), guid(42), grantLen-1),
		"long":           grantOf(3, at.UnixMilli(), guid(42), grantLen+1),
		"version 2 size": grantOf(3, at.UnixMilli(), guid(42), 81),
		"nil project":    grantOf(3, at.UnixMilli(), objectids.ProjectID{}, grantLen),
		"zero expiry":    grantOf(3, 0, guid(42), grantLen),
		"padded":         grantOf(3, at.UnixMilli(), guid(42), grantLen) + "=",
		"std alphabet":   strings.ReplaceAll(strings.ReplaceAll(grantOf(3, at.UnixMilli(), guid(42), grantLen), "-", "+"), "_", "/") + "+",
		"oversize":       strings.Repeat("A", MaxEncodedBytes+1),
	} {
		if _, ok := ParseScope(grant); ok {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestGrantContext(t *testing.T) {
	ctx := context.Background()
	if WithGrant(ctx, "") != ctx {
		t.Fatal("an empty grant changed the context")
	}
	if got := FromContext(WithGrant(ctx, "g")); got != "g" {
		t.Fatalf("FromContext = %q", got)
	}
}

// scopeOf builds a scope token for grant with a zero MAC.
func scopeOf(grant string, kind byte, model string) string {
	g, _ := base64.RawURLEncoding.DecodeString(grant)
	raw := []byte{scopeVersion}
	raw = append(raw, g[projectFrom:projectTo]...)
	raw = append(raw, g[callIDFrom:callIDTo]...)
	raw = append(raw, kind, byte(len(model)))
	raw = append(raw, model...)
	raw = append(raw, make([]byte, scopeMACLen)...)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// withCallID is grant with the last byte of its call id set to b.
func withCallID(grant string, b byte) string {
	g, _ := base64.RawURLEncoding.DecodeString(grant)
	g[callIDTo-1] = b
	return base64.RawURLEncoding.EncodeToString(g)
}

// withScopeVersion is token with its version byte set to v.
func withScopeVersion(token string, v byte) string {
	raw, _ := base64.RawURLEncoding.DecodeString(token)
	raw[0] = v
	return base64.RawURLEncoding.EncodeToString(raw)
}

func TestParseBinding(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).UnixMilli()
	grant := grantOf(3, at, guid(42), grantLen)
	other := grantOf(3, at, guid(43), grantLen)
	otherCall := withCallID(grant, 7)
	for name, tc := range map[string]struct {
		token, want string
	}{
		"no token (an elitea-main of the release before)": {"", BindingProject},
		"project": {scopeOf(grant, scopeProject, ""), BindingProject},
		"none":    {scopeOf(grant, scopeNone, ""), BindingNone},
		"model":   {scopeOf(grant, scopeModel, "gpt-4o"), "model:gpt-4o"},
	} {
		got, ok := ParseBinding(grant, tc.token)
		if !ok || got != tc.want {
			t.Errorf("%s: binding=%q ok=%v, want %q", name, got, ok, tc.want)
		}
	}
	for name, token := range map[string]string{
		"another project":  scopeOf(other, scopeModel, "gpt-4o"),
		"another call":     scopeOf(otherCall, scopeModel, "gpt-4o"),
		"version 2 token":  withScopeVersion(scopeOf(grant, scopeModel, "gpt-4o"), 2),
		"empty model":      scopeOf(grant, scopeModel, ""),
		"project + model":  scopeOf(grant, scopeProject, "gpt-4o"),
		"unknown kind":     scopeOf(grant, 9, ""),
		"the grant itself": grant,
		"not base64":       "%%%",
		"oversize":         strings.Repeat("A", MaxScopeEncodedBytes+1),
	} {
		if _, ok := ParseBinding(grant, token); ok {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestScopeTokenContext(t *testing.T) {
	ctx := context.Background()
	if WithScopeToken(ctx, "") != ctx {
		t.Fatal("an empty token changed the context")
	}
	if got := ScopeTokenFromContext(WithScopeToken(ctx, "s")); got != "s" {
		t.Fatalf("ScopeTokenFromContext = %q", got)
	}
}
