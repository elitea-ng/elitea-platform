package migrations_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshdb"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// switchToGUIDs finishes the upgrade of a database that a test built from the
// shared files on its own (a legacy installation): the project history, the last
// GUIDs, the agent-state history and the switch, in the order of the upgrade.
func switchToGUIDs(t *testing.T, source *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// The switch works on several tables at once; the pool of the test is small.
	config := source.Config()
	config.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the database for the switch: %v", err)
	}
	defer pool.Close()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	runner := migrate.New(pool, migrations.Files)
	keys, err := migrate.TenantProjects(ctx, pool)
	if err != nil {
		t.Fatalf("list the projects: %v", err)
	}
	for _, key := range keys {
		if err := runner.ApplyTenantProject(ctx, key); err != nil {
			t.Fatalf("apply the history of project %s: %v", key, err)
		}
	}
	if err := guids.Finish(ctx, pool, quiet); err != nil {
		t.Fatalf("finish the GUIDs: %v", err)
	}
	if err := runner.ApplyAgentState(ctx); err != nil {
		t.Fatalf("apply the agent-state history: %v", err)
	}
	if err := freshdb.Convert(ctx, pool, quiet); err != nil {
		t.Fatalf("switch the database to GUIDs: %v", err)
	}
	source.Reset() // no statement prepared on the old types stays in use
}

// seededID is the id a seeded user or role gets in the database of the test: the
// number on a database before the upgrade, and a GUID derived from the number on a
// converted one (users, roles and project roles are GUIDs after the upgrade,
// ADR-0068 Amendment 3). The same number always gives the same GUID.
func seededID(pool *pgxpool.Pool, number int) any {
	var kind string
	if err := pool.QueryRow(context.Background(),
		`SELECT data_type FROM information_schema.columns
		  WHERE table_schema = 'public' AND table_name = 'auth_core__user' AND column_name = 'id'`).Scan(&kind); err != nil || kind != "uuid" {
		return number
	}
	// A user that the upgrade kept (the bootstrap account) keeps its place: its
	// old number is in seq.
	var existing string
	if err := pool.QueryRow(context.Background(), `SELECT id::text FROM public.auth_core__user WHERE seq = $1`, number).Scan(&existing); err == nil {
		return existing
	}
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", number)
}

// seededRef is seededID for a value that may already be an id the database gave.
func seededRef(pool *pgxpool.Pool, value any) any {
	if number, ok := value.(int); ok {
		return seededID(pool, number)
	}
	return value
}

// seededUserText is the id of a seeded user as text, for a caller that is given
// the user as a string.
func seededUserText(pool *pgxpool.Pool, text string) string {
	number := 0
	if _, err := fmt.Sscanf(text, "%d", &number); err != nil {
		return text
	}
	return fmt.Sprint(seededID(pool, number))
}
