package credentialgrant

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func grantOf(version byte, notAfter, project int64, size int) string {
	raw := make([]byte, size)
	raw[0] = version
	put := func(at int, v int64) {
		for i := 7; i >= 0; i-- {
			raw[at+i] = byte(v)
			v >>= 8
		}
	}
	if size >= 17 {
		put(1, notAfter)
		put(9, project)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func TestParseScope(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	scope, ok := ParseScope(grantOf(1, at.UnixMilli(), 42, grantLen))
	if !ok || scope.ProjectID != "42" || !scope.NotAfter.Equal(at) {
		t.Fatalf("scope=%+v ok=%v", scope, ok)
	}
	for name, grant := range map[string]string{
		"empty":            "",
		"version 2":        grantOf(2, at.UnixMilli(), 42, grantLen),
		"short":            grantOf(1, at.UnixMilli(), 42, grantLen-1),
		"long":             grantOf(1, at.UnixMilli(), 42, grantLen+1),
		"zero project":     grantOf(1, at.UnixMilli(), 0, grantLen),
		"negative project": grantOf(1, at.UnixMilli(), -1, grantLen),
		"zero expiry":      grantOf(1, 0, 42, grantLen),
		"padded":           grantOf(1, at.UnixMilli(), 42, grantLen) + "=",
		"std alphabet":     strings.ReplaceAll(strings.ReplaceAll(grantOf(1, at.UnixMilli(), 42, grantLen), "-", "+"), "_", "/") + "+",
		"oversize":         strings.Repeat("A", MaxEncodedBytes+1),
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
	raw = append(raw, g[9:17]...)
	raw = append(raw, g[25:41]...)
	raw = append(raw, kind, byte(len(model)))
	raw = append(raw, model...)
	raw = append(raw, make([]byte, scopeMACLen)...)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func TestParseBinding(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).UnixMilli()
	grant := grantOf(1, at, 42, grantLen)
	other := grantOf(1, at, 43, grantLen)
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
