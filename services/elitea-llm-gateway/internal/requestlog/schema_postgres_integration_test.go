package requestlog

// schema_postgres_integration_test.go gives the package's Postgres
// integration tests one way to reach a REAL PostgreSQL with the SHIPPED
// gateway DDL in the form the product writes it: a copy of the converted
// catalog of elitea-main (every migration, then the conversion in place of a
// fresh install; project ids are GUIDs). pgtest.Converted makes it, as it does
// for every package of this module, so a new gateway migration is part of it
// without anyone adding it here.
//
// It runs only when ELITEA_TEST_DATABASE_URL names a server where the user
// may CREATE DATABASE; each test gets its own database. With
// ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST set (CI), a missing server fails it.

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/pgtest"
)

// gatewayPostgres creates a private converted database (pgtest, issue 3528),
// or skips the test with skipReason when no server is named. The database is
// dropped when the test ends: another package's tests never see this DDL, and
// this package never takes locks on theirs.
func gatewayPostgres(t *testing.T, skipReason string) *pgxpool.Pool {
	t.Helper()
	if os.Getenv(pgtest.DatabaseURLEnv) == "" {
		pgtest.Skip(t, "%s", skipReason)
	}
	return pgtest.Converted(t, "gw_requestlog", 4)
}
