package repos

// Shared 0316 (issue 2485) on the shape it meets in a deployment: the two
// timestamps without a zone and a NOT NULL project. After the file both
// timestamps are timestamptz, a seeded row keeps its instant (the stored
// values were UTC), the project accepts NULL, and a second run changes
// nothing.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNotificationsPlatformScopeMigrationKeepsEachInstant(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Back to the shape before 0316: zone-less timestamps, NOT NULL project.
	for _, statement := range []string{
		`ALTER TABLE centry.notifications ALTER COLUMN created_at TYPE timestamp USING created_at AT TIME ZONE 'UTC'`,
		`ALTER TABLE centry.notifications ALTER COLUMN updated_at TYPE timestamp USING updated_at AT TIME ZONE 'UTC'`,
		`ALTER TABLE centry.notifications ALTER COLUMN project_id SET NOT NULL`,
		`INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
		 VALUES ('30000000-0000-4000-8000-000000000001', FALSE, '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000042', '{}', 'run_finished',
		         '2026-07-31 10:00:00.123456', '2026-07-31 11:30:00')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	sql, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", "shared", "0316_notifications_platform_scope.sql"))
	if err != nil {
		t.Fatal(err)
	}
	// The session zone is not UTC, so a conversion that read the stored
	// values in the session zone would move them.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET TIME ZONE 'America/New_York'`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if _, err := conn.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply 0316 (run %d): %v", run, err)
		}
	}
	if _, err := conn.Exec(ctx, `RESET TIME ZONE`); err != nil {
		t.Fatal(err)
	}

	for _, column := range []string{"created_at", "updated_at"} {
		var dataType string
		if err := pool.QueryRow(ctx, `
SELECT data_type FROM information_schema.columns
 WHERE table_schema = 'centry' AND table_name = 'notifications' AND column_name = $1`, column).Scan(&dataType); err != nil {
			t.Fatal(err)
		}
		if dataType != "timestamp with time zone" {
			t.Fatalf("%s is %q, want timestamp with time zone", column, dataType)
		}
	}
	var created, updated time.Time
	if err := pool.QueryRow(ctx, `
SELECT created_at, updated_at FROM centry.notifications WHERE uuid = '30000000-0000-4000-8000-000000000001'`).Scan(&created, &updated); err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 7, 31, 10, 0, 0, 123456000, time.UTC); !created.Equal(want) {
		t.Fatalf("created_at = %s, want %s", created.UTC(), want)
	}
	if want := time.Date(2026, 7, 31, 11, 30, 0, 0, time.UTC); !updated.Equal(want) {
		t.Fatalf("updated_at = %s, want %s", updated.UTC(), want)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type)
VALUES ('30000000-0000-4000-8000-000000000002', FALSE, NULL, '00000000-0000-0000-0000-000000000042', '{}', 'security_signal')`); err != nil {
		t.Fatalf("a platform notification (NULL project) is refused: %v", err)
	}
}
