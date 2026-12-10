package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestTheOwnerPoolIsOptional(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	pool, err := openTenantOwnerPool(context.Background(), func(string) (string, bool) { return "", false },
		slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil || pool != nil {
		t.Fatalf("unset DATABASE_OWNER_URL: pool %v, err %v; want none and no error", pool, err)
	}
	if !strings.Contains(logs.String(), "DATABASE_OWNER_URL is not set") {
		t.Fatalf("no startup warning without the owner pool: %q", logs.String())
	}
}

func TestABadOwnerDSNIsRefusedWithoutEchoingIt(t *testing.T) {
	t.Parallel()
	const secret = "s3cret-value"
	_, err := openTenantOwnerPool(context.Background(), func(key string) (string, bool) {
		return "postgres://owner:" + secret + "@host:notaport/db", key == tenantOwnerDatabaseURLEnv
	}, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err == nil {
		t.Fatal("an unparsable owner DSN was accepted")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the error carries the password: %v", err)
	}
}

func TestTheOwnerPoolIsSmall(t *testing.T) {
	t.Parallel()
	if tenantOwnerPoolMaxConns != 2 {
		t.Fatalf("the owner pool is %d connections; the chart budget (main/_helpers.tpl) counts 2", tenantOwnerPoolMaxConns)
	}
}
