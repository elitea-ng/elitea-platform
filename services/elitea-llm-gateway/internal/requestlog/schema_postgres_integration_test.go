package requestlog

// schema_postgres_integration_test.go gives the package's Postgres
// integration tests one way to reach a REAL PostgreSQL with the SHIPPED
// gateway DDL. The tests share one database in CI and run in file order, so a
// test that applies only the migrations it thinks it needs breaks when a new
// migration depends on one it left out (0302 needs 0214's
// gateway.guardrail_verdicts). The helper builds the list from the shared
// migrations directory instead, so a new gateway migration on main is applied
// without anyone adding it here.
//
// It runs only when ELITEA_TEST_DATABASE_URL names a database. With
// ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST set (CI), a missing database fails it.

import (
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// sharedMigrations is Main's shared migrations directory, relative to this
// package.
const sharedMigrations = "../../../elitea-main/migrations/shared"

var (
	// sqlLineComment matches a -- comment up to the end of its line.
	sqlLineComment = regexp.MustCompile(`--[^\n]*`)
	// gatewayObject matches a schema-qualified name in the gateway schema.
	gatewayObject = regexp.MustCompile(`\bgateway\.`)
	// missingObject reads the name out of the message of SQLSTATE 42P01
	// (undefined_table) or 3F000 (invalid_schema_name).
	missingObject = regexp.MustCompile(`(?:relation|schema) "([^"]+)" does not exist`)
)

// gatewayPostgres connects to ELITEA_TEST_DATABASE_URL and applies the
// gateway schema, or skips the test with skipReason when no database is
// named. The pool closes when the test ends.
func gatewayPostgres(t *testing.T, skipReason string) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("ELITEA_TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST") != "" {
			t.Fatal("ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST is set, so this Postgres test may not skip")
		}
		t.Skip(skipReason)
	}
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	applyGatewaySchema(t, pool)
	return pool
}

// applyGatewaySchema applies, in numeric order and twice (every statement
// must be idempotent), each shared migration whose SQL outside comments names
// an object in the gateway schema.
//
// The gateway's database is Main's, and a few of those migrations also need a
// table Main's other migrations create (0212's run caps need
// elitea_runtime.execution_jobs). This package owns only the gateway schema,
// so a migration that fails because a relation or schema OUTSIDE it is
// missing is skipped and logged. Every other failure fails the test, a
// missing gateway relation above all: that is the ordering mistake this helper exists to
// catch.
func applyGatewaySchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	migrations := os.DirFS(sharedMigrations)
	names, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	// The four-digit prefix makes the lexical order the numeric order.
	slices.Sort(names)
	applied := 0
	for _, name := range names {
		ddl, err := fs.ReadFile(migrations, name)
		if err != nil {
			t.Fatal(err)
		}
		if !gatewayObject.MatchString(sqlLineComment.ReplaceAllString(string(ddl), "")) {
			continue
		}
		skipped := false
		for range 2 {
			// One simple-protocol Exec runs the file as one implicit
			// transaction, so a failed file leaves nothing behind.
			_, err := pool.Exec(t.Context(), string(ddl))
			if err == nil {
				continue
			}
			if object, ok := missingForeignObject(err); ok {
				t.Logf("skip %s: it needs %s, which no gateway migration creates", name, object)
				skipped = true
				break
			}
			t.Fatalf("apply %s: %v", name, err)
		}
		if !skipped {
			applied++
		}
	}
	if applied == 0 {
		t.Fatalf("no gateway migration found in %s", sharedMigrations)
	}
}

// missingForeignObject reports the relation or schema an undefined_table or
// invalid_schema_name error names when it is outside the gateway schema.
func missingForeignObject(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || (pgErr.Code != "42P01" && pgErr.Code != "3F000") {
		return "", false
	}
	match := missingObject.FindStringSubmatch(pgErr.Message)
	if match == nil || match[1] == "gateway" || strings.HasPrefix(match[1], "gateway.") {
		return "", false
	}
	return match[1], true
}
