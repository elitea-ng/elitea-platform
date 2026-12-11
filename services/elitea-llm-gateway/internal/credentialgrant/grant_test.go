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
