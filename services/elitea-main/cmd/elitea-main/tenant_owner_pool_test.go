package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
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

// An owner DSN that cannot connect stops the start, not the first project
// create later. Port 1 of the loopback address refuses at once.
func TestAnUnreachableOwnerPoolStopsTheStart(t *testing.T) {
	t.Parallel()
	const secret = "s3cret-value"
	pool, err := openTenantOwnerPool(context.Background(), func(key string) (string, bool) {
		return "postgres://owner:" + secret + "@127.0.0.1:1/db?sslmode=disable&connect_timeout=1", key == tenantOwnerDatabaseURLEnv
	}, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err == nil || pool != nil {
		t.Fatalf("an owner pool that cannot connect: pool %v, err %v; want an error", pool, err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the error carries the password: %v", err)
	}
}

func TestAnOwnerPoolOfTheAppRoleIsWarnedAbout(t *testing.T) {
	t.Parallel()
	open := func(dsn string) *pgxpool.Pool {
		pool, err := pgxpool.New(context.Background(), dsn)
		if err != nil {
			t.Fatalf("pool: %v", err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	app := open("postgres://elitea_app@127.0.0.1:1/db?sslmode=disable")
	for _, tc := range []struct {
		owner string
		warn  bool
	}{
		{"postgres://elitea_app@127.0.0.1:1/db?sslmode=disable", true},
		{"postgres://elitea_owner@127.0.0.1:1/db?sslmode=disable", false},
	} {
		var logs bytes.Buffer
		warnWhenOwnerIsTheAppRole(context.Background(), open(tc.owner), app, slog.New(slog.NewTextHandler(&logs, nil)))
		if got := strings.Contains(logs.String(), "connect as the same role"); got != tc.warn {
			t.Errorf("owner %s: warned %v, want %v (%q)", tc.owner, got, tc.warn, logs.String())
		}
	}
}
