// Package authstatetest gives the Form sign-in state stores (authsession,
// authflow, authattempt) a real, migrated PostgreSQL database for their
// integration tests. Only test files import it.
//
// WHY THE REAL CORPUS. The properties under test are properties of shared
// migration 0153 (the checks, the primary keys, the column types) and of the
// SQL that reads them. A test that wrote its own CREATE TABLE would assert its
// own CREATE TABLE.
package authstatetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// DatabaseURLEnv names the admin DSN. CI sets it (ci-go.yml), so a skip there
// would be an undeclared skip and fail the job.
const DatabaseURLEnv = "ELITEA_TEST_DATABASE_URL"

// Pool creates an isolated converted database (dbtest.New: the whole shared
// history, then the GUID switch) and drops it when the test ends. maxConns
// bounds the returned pool; concurrency tests size it themselves.
func Pool(t testing.TB, maxConns int32) *pgxpool.Pool {
	t.Helper()
	database := dbtest.New(t)
	config := database.Pool.Config()
	if maxConns <= 0 {
		maxConns = 4
	}
	config.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the test pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Exec runs one statement for a test fixture (an expiry moved into the past,
// a corrupted record) and fails the test on error.
func Exec(t testing.TB, pool *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	tag, err := pool.Exec(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("fixture statement: %v", err)
	}
	return tag.RowsAffected()
}

// ClosedPool returns a pool that is already closed, so every operation on it
// fails. The stores must answer that with their unavailable error.
func ClosedPool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig("postgres://unused@127.0.0.1:1/unused?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	return pool
}
