// Package pgtest gives a Postgres integration test of this module a PRIVATE
// database (issue 3528). Only _test.go files import it.
//
// `go test ./...` runs packages in parallel against the one server that
// ELITEA_TEST_DATABASE_URL names. When the packages shared that one database,
// internal/requestlog re-applied the gateway DDL (ACCESS EXCLUSIVE locks)
// while internal/failmode wrote the same tables, and PostgreSQL aborted one
// side with SQLSTATE 40P01 (2 runs in 6 on main). A test that creates its own
// database, applies its DDL there and drops it afterwards shares nothing.
//
// The pattern was cmd/elitea-llm-gateway's budget-probe test; this package
// makes it one call.
package pgtest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// DatabaseURLEnv names the server. Its user must be allowed to CREATE
	// DATABASE (CI's postgres superuser).
	DatabaseURLEnv = "ELITEA_TEST_DATABASE_URL"
	// RequireEnv turns a skip into a failure (CI - Gateway sets it).
	RequireEnv = "ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST"
)

var (
	prefixPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)
	sequence      atomic.Int64
)

// Skip skips t, or fails it when RequireEnv is set.
func Skip(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv(RequireEnv) != "" {
		t.Fatalf(RequireEnv+" is set, so this Postgres test may not skip: "+format, args...)
	}
	t.Skipf(format, args...)
}

// Database creates an empty database on the DatabaseURLEnv server and returns
// a pool of at most maxConns connections onto it. The pool is closed and the
// database dropped when t ends. It skips (see Skip) when no server is named.
// prefix is lower-case letters, digits and underscores; it names the database
// so a leftover from an interrupted run says which package made it.
func Database(t testing.TB, prefix string, maxConns int32) *pgxpool.Pool {
	t.Helper()
	return create(t, prefix, maxConns, func(ctx context.Context, admin *pgxpool.Pool, name, identifier string) error {
		_, err := admin.Exec(ctx, "CREATE DATABASE "+identifier)
		return err
	})
}

// create is Database with the way the new database is made left to build.
func create(t testing.TB, prefix string, maxConns int32, build func(ctx context.Context, admin *pgxpool.Pool, name, identifier string) error) *pgxpool.Pool {
	t.Helper()
	raw := os.Getenv(DatabaseURLEnv)
	if raw == "" {
		Skip(t, "set %s to run this Postgres integration test", DatabaseURLEnv)
	}
	if !prefixPattern.MatchString(prefix) {
		t.Fatalf("pgtest: prefix %q is not a plain lower-case identifier", prefix)
	}
	base, err := url.Parse(raw)
	if err != nil || base.Scheme == "" {
		Skip(t, "%s is not a URL DSN, so the test cannot create its own database: %v", DatabaseURLEnv, err)
	}
	name := fmt.Sprintf("%s_%d_%d_%d", prefix, os.Getpid(), time.Now().UnixNano(), sequence.Add(1))
	identifier := pgx.Identifier{name}.Sanitize()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := open(ctx, raw, 1)
	if err != nil {
		t.Fatalf("pgtest: connect to %s: %v", DatabaseURLEnv, err)
	}
	err = build(ctx, admin, name, identifier)
	admin.Close()
	var broken *convertedError
	if errors.As(err, &broken) {
		t.Fatalf("pgtest: %v", broken)
	}
	if err != nil {
		Skip(t, "cannot create a private database (%v); point %s at a server where the user may CREATE DATABASE", err, DatabaseURLEnv)
	}
	target := *base
	target.Path = "/" + name
	pool, err := open(ctx, target.String(), maxConns)
	if err != nil {
		dropDatabase(t, raw, identifier)
		t.Fatalf("pgtest: connect to the private database: %v", err)
	}
	// ONE cleanup, in one order: close the pool, then drop the database.
	t.Cleanup(func() {
		pool.Close()
		dropDatabase(t, raw, identifier)
	})
	return pool
}

func dropDatabase(t testing.TB, raw, identifier string) {
	t.Helper()
	// t.Context() is already cancelled when a cleanup runs.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := open(ctx, raw, 1)
	if err != nil {
		t.Logf("pgtest: cannot drop %s: %v", identifier, err)
		return
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+identifier+" WITH (FORCE)"); err != nil {
		t.Logf("pgtest: cannot drop %s: %v", identifier, err)
	}
}

func open(ctx context.Context, dsn string, maxConns int32) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if maxConns < 1 {
		maxConns = 1
	}
	config.MaxConns = maxConns
	return pgxpool.NewWithConfig(ctx, config)
}
