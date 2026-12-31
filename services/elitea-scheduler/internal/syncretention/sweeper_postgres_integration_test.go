package syncretention

// The sweep against a real PostgreSQL holding the REAL tombstone tables:
// elitea-main's tenant 0144 applied to two tenant schemas (with no chat
// tables, which also proves its guards) and shared 0144 applied over a
// 001_initial-shaped centry.notifications. Runs when ELITEA_TEST_DATABASE_URL
// is set; skips otherwise.

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
)

// tenantOne and tenantTwo are the two tenant schemas of the fixture, named by the
// GUIDs of test projects one and two as a converted database names them.
var (
	projectOne = objectids.ProjectIDFromTestNumber(1)
	projectTwo = objectids.ProjectIDFromTestNumber(2)
	tenantOne  = mustSchema(projectOne)
	tenantTwo  = mustSchema(projectTwo)
)

func mustSchema(project objectids.ProjectID) string {
	name, err := tenantschema.GUIDName(project.String())
	if err != nil {
		panic(err)
	}
	return name
}

func newSyncPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the sync retention integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("elitea_sync_retention_%d_%d", os.Getpid(), time.Now().UnixNano())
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

	tenantSQL, err := os.ReadFile("../../../elitea-main/migrations/tenant/0144_chat_sync.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{tenantOne, tenantTwo} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('search_path', $1, true)`, schema); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(tenantSQL)); err != nil {
			t.Fatalf("apply tenant 0144 to %s: %v", schema, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `CREATE SCHEMA centry;
		CREATE TABLE centry.notifications (
		    id SERIAL PRIMARY KEY,
		    uuid UUID NOT NULL DEFAULT gen_random_uuid(),
		    is_seen BOOLEAN NOT NULL DEFAULT FALSE,
		    project_id INTEGER NOT NULL,
		    user_id INTEGER NOT NULL,
		    meta JSONB,
		    event_type TEXT NOT NULL,
		    created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		    updated_at TIMESTAMP NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatal(err)
	}
	sharedSQL, err := os.ReadFile("../../../elitea-main/migrations/shared/0144_notification_sync.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // idempotent
		if _, err := pool.Exec(ctx, string(sharedSQL)); err != nil {
			t.Fatalf("apply shared 0144 (pass %d): %v", i+1, err)
		}
	}
	// The catalog of the converted database: project ids are GUIDs.
	if err := testpg.RetypeIDColumns(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestSweepRemovesOnlyExpiredTombstonesInEveryTenant(t *testing.T) {
	pool := newSyncPool(t)
	ctx := context.Background()
	for _, schema := range []string{tenantOne, tenantTwo} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.chat_sync_tombstones (kind, entity_id, deleted_at) VALUES
			('conversation', '00000000-0000-4000-8000-000000000001', now() - interval '200 days'),
			('message_group', '00000000-0000-4000-8000-000000000002', now() - interval '98 days'),
			('conversation', '00000000-0000-4000-8000-000000000003', now() - interval '96 days'),
			('access_filter', '00000000-0000-4000-8000-000000000004', now())`, schema)); err != nil {
			t.Fatal(err)
		}
	}
	// A notification delete writes its tombstone through 0144's trigger.
	if _, err := pool.Exec(ctx, `INSERT INTO centry.notifications (project_id, user_id, event_type, created_at, updated_at) VALUES ($1, '00000000-0000-0000-0000-000000000005', 'x', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'), ($1, '00000000-0000-0000-0000-000000000005', 'y', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`, projectOne); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM centry.notifications`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE centry.notification_tombstones SET deleted_at = now() - interval '120 days'
		WHERE id = (SELECT min(id) FROM centry.notification_tombstones)`); err != nil {
		t.Fatal(err)
	}

	sweeper, _, err := New(pool, func(context.Context) bool { return false }, Config{BatchSize: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !stats.Drained || stats.Deleted[`"`+tenantOne+`"."chat_sync_tombstones"`] != 2 ||
		stats.Deleted[`"`+tenantTwo+`"."chat_sync_tombstones"`] != 2 ||
		stats.Deleted[`"centry"."notification_tombstones"`] != 1 {
		t.Fatalf("stats = %+v, want 2 + 2 + 1 deleted and drained", stats)
	}
	for _, table := range []string{tenantOne + ".chat_sync_tombstones", tenantTwo + ".chat_sync_tombstones"} {
		var left []string
		rows, err := pool.Query(ctx, `SELECT entity_id::text FROM `+table+` ORDER BY entity_id`)
		if err != nil {
			t.Fatal(err)
		}
		left, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(left) != "[00000000-0000-4000-8000-000000000003 00000000-0000-4000-8000-000000000004]" {
			t.Fatalf("%s kept %v, want the two inside the 97-day window", table, left)
		}
	}
	var notificationsLeft int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.notification_tombstones`).Scan(&notificationsLeft); err != nil {
		t.Fatal(err)
	}
	if notificationsLeft != 1 {
		t.Fatalf("notification tombstones left = %d, want 1", notificationsLeft)
	}
}

// With a limit of one table per pass, three passes empty the two tenants and
// the notification table, whatever their order (ADR-0078, issue 4876).
func TestPassesWithATableLimitReachEveryTable(t *testing.T) {
	pool := newSyncPool(t)
	ctx := context.Background()
	for _, schema := range []string{tenantOne, tenantTwo} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.chat_sync_tombstones (kind, entity_id, deleted_at)
			VALUES ('conversation', '00000000-0000-4000-8000-000000000001', now() - interval '200 days')`, schema)); err != nil {
			t.Fatal(err)
		}
	}
	sweeper, _, err := New(pool, func(context.Context) bool { return false }, Config{MaxTablesPerPass: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	deleted := int64(0)
	for pass := 0; pass < 3; pass++ {
		stats, err := sweeper.Sweep(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range stats.Deleted {
			deleted += n
		}
	}
	if deleted != 2 {
		t.Fatalf("three passes deleted %d expired tombstones, want 2", deleted)
	}
	for _, schema := range []string{tenantOne, tenantTwo} {
		var left int
		if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.chat_sync_tombstones`, schema)).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left != 0 {
			t.Errorf("%s still holds %d expired tombstones after three passes of one table", schema, left)
		}
	}
}
