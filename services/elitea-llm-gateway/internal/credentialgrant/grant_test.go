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
		"version 3":        grantOf(3, at.UnixMilli(), 42, grantLen),
		"version 2 short":  grantOf(2, at.UnixMilli(), 42, grantLen),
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

// v2Grant builds a version 2 grant with scope and model and a zero MAC.
func v2Grant(notAfter, project int64, scope byte, model string, declared int) string {
	raw, _ := base64.RawURLEncoding.DecodeString(grantOf(2, notAfter, project, v2FixedLen))
	raw[headLen] = scope
	raw[headLen+1] = byte(declared)
	raw = append(raw, model...)
	raw = append(raw, make([]byte, macLen)...)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func TestParseScopeVersion2(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).UnixMilli()
	for grant, want := range map[string]string{
		grantOf(1, at, 42, grantLen):                      BindingProject,
		v2Grant(at, 42, 1, "", 0):                         BindingProject,
		v2Grant(at, 42, 3, "", 0):                         BindingNone,
		v2Grant(at, 42, 2, "gpt-4o", 6):                   "model:gpt-4o",
		v2Grant(at, 42, 2, strings.Repeat("m", 128), 128): "model:" + strings.Repeat("m", 128),
	} {
		scope, ok := ParseScope(grant)
		if !ok || scope.Binding != want || scope.ProjectID != "42" {
			t.Errorf("ParseScope = %+v %v, want binding %.20q", scope, ok, want)
		}
	}
	for name, grant := range map[string]string{
		"length too long":    v2Grant(at, 42, 2, "m", 2),
		"length too short":   v2Grant(at, 42, 2, "mm", 1),
		"model scope, empty": v2Grant(at, 42, 2, "", 0),
		"none with a model":  v2Grant(at, 42, 3, "m", 1),
		"project with model": v2Grant(at, 42, 1, "m", 1),
		"unknown scope":      v2Grant(at, 42, 9, "", 0),
	} {
		if _, ok := ParseScope(grant); ok {
			t.Errorf("%s: parsed", name)
		}
	}
	// The longest grant Main mints fits the bridge's bound.
	if longest := v2Grant(at, 42, 2, strings.Repeat("m", 128), 128); len(longest) > MaxEncodedBytes {
		t.Fatalf("a 128-byte model grant is %d bytes, over %d", len(longest), MaxEncodedBytes)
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
