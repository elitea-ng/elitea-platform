package deadletterretention

// The sweep against a real PostgreSQL holding the REAL tables: elitea-main's
// shared 0195 (retention policy), 0196 (dead letters) and 0310 (stream,
// project and the class table) applied as they are, so a rename there fails
// here. A test clock decides what is expired. Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
)

var migrations = []string{
	"0195_retention_policy.sql",
	"0196_audit_export.sql",
	"0310_audit_export_dead_letter_retention.sql",
}

var databaseSequence atomic.Uint64

func newDeadLetterPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the dead-letter retention integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("elitea_deadletter_ret_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), databaseSequence.Add(1))
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		t.Fatal(err)
	}
	config := admin.Config().Copy()
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), time.Minute)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)")
		admin.Close()
	})
	for _, migration := range migrations {
		path := filepath.Join("..", "..", "..", "elitea-main", "migrations", "shared", migration)
		sql, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", migration, err)
		}
	}
	// The step_record platform row shared 0205 seeds (keep forever, project
	// overrides allowed).
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.retention_policy (data_class, scope, min_age_days, max_age_days, allow_project_override)
VALUES ('step_record', 'platform', 0, NULL, true)`); err != nil {
		t.Fatal(err)
	}
	return pool
}

// seed writes a dead letter of ref, dead-lettered age before clock.
func seed(t *testing.T, pool *pgxpool.Pool, clock time.Time, ref string, project int64, age time.Duration) {
	t.Helper()
	event := `{}`
	if project > 0 {
		event = fmt.Sprintf(`{"tenant":{"project_id":%d}}`, project)
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.audit_export_dead_letters (source_ref, event_id, sink, reason, attempts, event, dead_lettered_at)
VALUES ($1, gen_random_uuid()::text, 'webhook', '422', 5, $2::jsonb, $3)`, ref, event, clock.Add(-age)); err != nil {
		t.Fatalf("seed %s: %v", ref, err)
	}
}

func remaining(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT source_ref FROM elitea_runtime.audit_export_dead_letters ORDER BY source_ref`)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

const day = 24 * time.Hour

func TestSweepRemovesDeadLettersOlderThanTheirClassMaximum(t *testing.T) {
	pool := newDeadLetterPool(t)
	ctx := context.Background()
	clock := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)

	// admin_audit: the saved platform row, 30 days.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.retention_policy SET max_age_days = 30, updated_by = 1
		WHERE scope = 'platform' AND data_class = 'admin_audit'`); err != nil {
		t.Fatal(err)
	}
	seed(t, pool, clock, "admin_audit:1", 0, 31*day)
	seed(t, pool, clock, "admin_audit:2", 0, 29*day)
	// security_audit: no saved row, SECURITY_AUDIT_OUTBOX_RETENTION_DAYS 0:
	// kept forever, however old.
	seed(t, pool, clock, "security_audit:3", 0, 4000*day)
	// run_steps -> step_record: platform keeps forever; project 7's override
	// of 10 days applies to its dead letters only.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.retention_policy (data_class, scope, project_id, max_age_days)
VALUES ('step_record', 'project', 7, 10)`); err != nil {
		t.Fatal(err)
	}
	seed(t, pool, clock, "run_step:4", 7, 11*day)
	seed(t, pool, clock, "run_step:5", 7, 9*day)
	seed(t, pool, clock, "run_step:6", 8, 400*day)

	sweeper, err := New(pool, func(context.Context) bool { return false }, Config{
		AdminAuditDays: 365, AdminAuditFloorDays: 7, BatchSize: 1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sweeper.now = func() time.Time { return clock }
	stats, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !stats.Drained || stats.Deleted["admin_audit"] != 1 || stats.Deleted["step_record"] != 1 {
		t.Fatalf("stats = %+v, want one admin_audit and one step_record dead letter deleted, drained", stats)
	}
	if !slices.Contains(stats.Kept, "security_audit") {
		t.Fatalf("kept = %v, want security_audit kept forever", stats.Kept)
	}
	want := []string{"admin_audit:2", "run_step:5", "run_step:6", "security_audit:3"}
	if got := remaining(t, pool); !slices.Equal(got, want) {
		t.Fatalf("remaining = %v, want %v", got, want)
	}

	// The deployment windows apply while no policy is saved.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.retention_policy SET updated_by = NULL
		WHERE scope = 'platform' AND data_class = 'admin_audit'`); err != nil {
		t.Fatal(err)
	}
	sweeper.cfg.SecurityAuditDays = 90
	if _, err := sweeper.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	want = []string{"admin_audit:2", "run_step:5", "run_step:6"}
	if got := remaining(t, pool); !slices.Equal(got, want) {
		t.Fatalf("with the deployment windows remaining = %v, want %v", got, want)
	}
}

// A stream with no class keeps its dead letters; nothing guesses a window.
func TestSweepKeepsAnUnclassedStream(t *testing.T) {
	pool := newDeadLetterPool(t)
	clock := time.Now().UTC()
	seed(t, pool, clock, "security_signal:1", 0, 5000*day)
	sweeper, err := New(pool, func(context.Context) bool { return false }, Config{AdminAuditDays: 1, SecurityAuditDays: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sweeper.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := remaining(t, pool); !slices.Equal(got, []string{"security_signal:1"}) {
		t.Fatalf("remaining = %v", got)
	}
}

// A maintenance window pauses the pass: nothing is deleted.
func TestSweepPausesInAMaintenanceWindow(t *testing.T) {
	pool := newDeadLetterPool(t)
	clock := time.Now().UTC()
	seed(t, pool, clock, "admin_audit:1", 0, 4000*day)
	sweeper, err := New(pool, func(context.Context) bool { return true }, Config{AdminAuditDays: 30, AdminAuditFloorDays: 7}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(context.Background())
	if err != nil || !stats.Suppressed {
		t.Fatalf("stats = %+v err = %v, want a suppressed pass", stats, err)
	}
	if got := remaining(t, pool); len(got) != 1 {
		t.Fatalf("a paused pass deleted dead letters: %v", got)
	}
}
