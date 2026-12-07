package migrate_test

// Shared 0347 (issue 2698, ADR-0058 E9.1c): elitea_runtime.client_telemetry_recent
// applies on an empty database (001_initial.sql and the whole corpus) and on
// an upgraded one (the corpus before 0347 first, then the production runner
// with the rest), and both end with the same table and indexes. Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const clientTelemetryRecentFile = "0347_client_telemetry_recent.sql"

func clientTelemetryRecentPresent(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var present bool
	if err := pool.QueryRow(context.Background(),
		`SELECT to_regclass('elitea_runtime.client_telemetry_recent') IS NOT NULL`).Scan(&present); err != nil {
		t.Fatal(err)
	}
	return present
}

func assertClientTelemetryRecentShape(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if !clientTelemetryRecentPresent(t, pool) {
		t.Fatal("elitea_runtime.client_telemetry_recent is missing")
	}
	var columns []string
	if err := pool.QueryRow(ctx, `
SELECT array_agg(column_name::text ORDER BY ordinal_position)
  FROM information_schema.columns
 WHERE table_schema = 'elitea_runtime' AND table_name = 'client_telemetry_recent'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	want := []string{"id", "received_at", "client_kind", "app_version", "platform", "error_class",
		"message", "route_template", "support_reference", "user_id"}
	if len(columns) != len(want) {
		t.Fatalf("columns = %v, want %v", columns, want)
	}
	for i := range want {
		if columns[i] != want[i] {
			t.Fatalf("columns = %v, want %v", columns, want)
		}
	}
	for _, index := range []string{"client_telemetry_recent_user_id", "client_telemetry_recent_received_at"} {
		var present bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.' || $1) IS NOT NULL`, index).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if !present {
			t.Fatalf("index %s is missing", index)
		}
	}
	// A kind outside the three, and a user id that is not positive, are refused.
	for name, insert := range map[string]string{
		"kind": `INSERT INTO elitea_runtime.client_telemetry_recent
		    (client_kind, app_version, platform, error_class, message, user_id)
		    VALUES ('watch', '1', 'web', 'E', 'm', 1)`,
		"user": `INSERT INTO elitea_runtime.client_telemetry_recent
		    (client_kind, app_version, platform, error_class, message, user_id)
		    VALUES ('web', '1', 'web', 'E', 'm', 0)`,
	} {
		if _, err := pool.Exec(ctx, insert); err == nil {
			t.Fatalf("the %s check accepted an invalid row", name)
		}
	}
}

func TestClientTelemetryRecentMigrationOnAnEmptyDatabase(t *testing.T) {
	pool := newTokenAdminAccessDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if _, err := pool.Exec(ctx, bootstrapschema.Initial); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	runner := migrate.New(pool, platformmigrations.Files)
	if err := runner.ApplyShared(ctx); err != nil {
		t.Fatalf("apply the shared corpus: %v", err)
	}
	assertClientTelemetryRecentShape(t, pool)
	// A second run is a no-op.
	if err := runner.ApplyShared(ctx); err != nil {
		t.Fatalf("re-apply the shared corpus: %v", err)
	}
}

func TestClientTelemetryRecentMigrationOnAnUpgradedDatabase(t *testing.T) {
	pool := newTokenAdminAccessDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if _, err := pool.Exec(ctx, bootstrapschema.Initial); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	before := beforeFile{FS: platformmigrations.Files, first: clientTelemetryRecentFile}
	if err := migrate.New(pool, before).ApplyShared(ctx); err != nil {
		t.Fatalf("apply the shared corpus before %s: %v", clientTelemetryRecentFile, err)
	}
	if clientTelemetryRecentPresent(t, pool) {
		t.Fatal("premise: the corpus before 0347 already has the window")
	}
	if err := migrate.New(pool, platformmigrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("upgrade the shared corpus: %v", err)
	}
	assertClientTelemetryRecentShape(t, pool)
}
