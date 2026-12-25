package syncretention

// Notification retention (issue 2712) against a real PostgreSQL: the sync
// fixture's centry.notifications brought to 0316's shape (timestamptz,
// nullable project), the real legal holds (elitea-main shared 0195) and the
// real hold tests (shared 0325). A test clock moves the age cutoff. Runs
// when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
)

func newNotificationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newSyncPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		ALTER TABLE centry.notifications ALTER COLUMN project_id DROP NOT NULL;
		ALTER TABLE centry.notifications ALTER COLUMN created_at TYPE timestamptz USING created_at AT TIME ZONE 'UTC';
		ALTER TABLE centry.notifications ALTER COLUMN updated_at TYPE timestamptz USING updated_at AT TIME ZONE 'UTC';
		CREATE TABLE public.auth_core__user (id serial PRIMARY KEY, email text)`); err != nil {
		t.Fatal(err)
	}
	// (newSyncPool retyped the project ids already; the holds table comes now.)
	for _, migration := range []string{"0195_retention_policy.sql", "0432_audit_guid_chains.sql", "0325_notification_retention_and_erasure.sql", "0434_notification_held_guid.sql", "0436_user_guid_evidence.sql"} {
		sql, err := os.ReadFile("../../../elitea-main/migrations/shared/" + migration)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ { // idempotent
			if _, err := pool.Exec(ctx, string(sql)); err != nil {
				t.Fatalf("apply %s (pass %d): %v", migration, i+1, err)
			}
		}
	}
	if err := testpg.RetypeIDColumns(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

var projectNine = objectids.ProjectIDFromTestNumber(9)

type seeded struct {
	project any
	user    any
	seen    bool
	age     time.Duration
	meta    string
}

func seedNotifications(t *testing.T, pool *pgxpool.Pool, now time.Time, rows ...seeded) []int {
	t.Helper()
	ids := make([]int, len(rows))
	for i, row := range rows {
		meta := row.meta
		if meta == "" {
			meta = "{}"
		}
		if err := pool.QueryRow(context.Background(), `
INSERT INTO centry.notifications (project_id, user_id, is_seen, meta, event_type, created_at, updated_at)
VALUES ($1, $2, $3, $4::jsonb, 'run_finished', $5, $5) RETURNING id`,
			row.project, row.user, row.seen, meta, now.Add(-row.age)).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

func remaining(t *testing.T, pool *pgxpool.Pool, ids ...int) map[int]bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT id FROM centry.notifications WHERE id = ANY($1)`, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	left := map[int]bool{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left[id] = true
	}
	return left
}

func person(t *testing.T, pool *pgxpool.Pool, email string) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (id, email) VALUES (gen_random_uuid(), $1) RETURNING id`, email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestNotificationSweepDeletesOldSeenNotificationsOnly(t *testing.T) {
	pool := newNotificationPool(t)
	ctx := context.Background()
	user := person(t, pool, "a@example.test")
	heldUser := person(t, pool, "held@example.test")
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	ids := seedNotifications(t, pool, clock,
		seeded{project: projectOne, user: user, seen: true, age: 31 * day},   // 0: old, seen: deleted
		seeded{project: projectOne, user: user, seen: false, age: 400 * day}, // 1: old, unseen: kept
		seeded{project: projectOne, user: user, seen: true, age: 29 * day},   // 2: young, seen: kept
		seeded{project: nil, user: user, seen: true, age: 60 * day},          // 3: platform, old, seen: deleted
		seeded{project: projectNine, user: user, seen: true, age: 60 * day},  // 4: project hold: kept
		seeded{project: nil, user: heldUser, seen: true, age: 60 * day},      // 5: user hold: kept
	)
	// One statement per Exec: pgx prepares a statement that carries arguments.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, reason, created_by) VALUES ('project', $1, 'case', '00000000-0000-0000-0000-000000000001')`, projectNine); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by) VALUES ('user', $1, 'case', '00000000-0000-0000-0000-000000000001')`, heldUser); err != nil {
		t.Fatal(err)
	}

	sweeper, err := NewNotificationSweeper(pool, func(context.Context) bool { return false },
		NotificationConfig{RetentionDays: 30, BatchSize: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sweeper.now = func() time.Time { return clock }
	stats, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Aged != 2 || !stats.Drained || stats.Orphaned != 0 {
		t.Fatalf("stats = %+v, want 2 aged, none orphaned, drained", stats)
	}
	left := remaining(t, pool, ids...)
	for i, want := range []bool{false, true, true, false, true, true} {
		if left[ids[i]] != want {
			t.Errorf("notification %d kept = %v, want %v", i, left[ids[i]], want)
		}
	}
	var tombstones int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.notification_tombstones WHERE notification_id = ANY($1)`,
		[]int{ids[0], ids[3]}).Scan(&tombstones); err != nil || tombstones != 2 {
		t.Fatalf("tombstones = %d (%v), want 2", tombstones, err)
	}

	// The clock moves on; the young row ages out. 0 days turns the age job off.
	sweeper.now = func() time.Time { return clock.Add(2 * day) }
	if stats, err := sweeper.Sweep(ctx); err != nil || stats.Aged != 1 {
		t.Fatalf("second pass: %+v, %v; want the young row aged", stats, err)
	}
	off, err := NewNotificationSweeper(pool, func(context.Context) bool { return false }, NotificationConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	off.now = func() time.Time { return clock.Add(1000 * day) }
	if stats, err := off.Sweep(ctx); err != nil || stats.Aged != 0 || !stats.Cutoff.IsZero() {
		t.Fatalf("keep forever: %+v, %v", stats, err)
	}
}

// What a hold deferred at an account delete is finished once it is released:
// the gone person's notifications and their name as a sender.
func TestNotificationSweepFinishesADeferredErasure(t *testing.T) {
	pool := newNotificationPool(t)
	ctx := context.Background()
	live := person(t, pool, "live@example.test")
	gone := objectids.UserIDFromTestNumber(424242) // no account row: deleted while a hold named them
	clock := time.Now()
	ids := seedNotifications(t, pool, clock,
		seeded{project: projectOne, user: gone, seen: false},
		seeded{project: projectOne, user: live, meta: `{"sender_user_id": "` + gone.String() + `", "sender": {"id": "` + gone.String() + `"}, "conversation_id": "c"}`},
		seeded{project: projectOne, user: live, meta: `{"sender_user_id": "not-a-guid"}`},
	)
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by) VALUES ('user', $1, 'case', '00000000-0000-0000-0000-000000000001')`, gone); err != nil {
		t.Fatal(err)
	}
	sweeper, err := NewNotificationSweeper(pool, func(context.Context) bool { return false }, NotificationConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats, err := sweeper.Sweep(ctx); err != nil || stats.Orphaned != 0 || stats.Unnamed != 0 {
		t.Fatalf("held: %+v, %v; want nothing changed", stats, err)
	}
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001', release_reason = 'closed' WHERE user_guid = $1`, gone); err != nil {
		t.Fatal(err)
	}
	syncedAt := func(id int) (at time.Time) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT sync_at FROM centry.notifications WHERE id = $1`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := syncedAt(ids[1])
	stats, err := sweeper.Sweep(ctx)
	if err != nil || stats.Orphaned != 1 || stats.Unnamed != 1 {
		t.Fatalf("released: %+v, %v; want 1 deleted and 1 sender removed", stats, err)
	}
	left := remaining(t, pool, ids...)
	if left[ids[0]] || !left[ids[1]] || !left[ids[2]] {
		t.Fatalf("left = %v", left)
	}
	var naming int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.notifications
 WHERE user_id = $1::uuid OR meta->>'sender_user_id' = $1::text OR meta #>> '{sender,id}' = $1::text`, gone.String()).Scan(&naming); err != nil || naming != 0 {
		t.Fatalf("%d row(s) still name the gone person (%v)", naming, err)
	}
	// Clients sync on sync_at, which 0144's trigger stamps on every UPDATE:
	// a client holding the mention is served the copy without the sender.
	if after := syncedAt(ids[1]); !after.After(before) {
		t.Fatalf("removing the sender left sync_at at %v (was %v)", after, before)
	}
}

// A row addressed to no real person (the nil GUID, or NULL on a
// schema whose column is nullable) is not an orphan, project or
// platform scope alike; a platform row of a gone person is.
func TestNotificationSweepNeverTreatsANonPersonAsDeleted(t *testing.T) {
	pool := newNotificationPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `ALTER TABLE centry.notifications ALTER COLUMN user_id DROP NOT NULL`); err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	ids := seedNotifications(t, pool, clock,
		seeded{project: projectOne, user: objectids.UserID{}},
		seeded{project: nil, user: objectids.UserID{}},
		seeded{project: projectTwo, user: nil},
		seeded{project: nil, user: objectids.UserIDFromTestNumber(515151)}, // platform row of a gone person: deleted
	)
	var nullUser int
	if err := pool.QueryRow(ctx, `
INSERT INTO centry.notifications (project_id, user_id, is_seen, meta, event_type, created_at, updated_at)
VALUES (NULL, NULL, false, '{"sender_user_id": "00000000-0000-0000-0000-000000000000"}', 'run_finished', now(), now()) RETURNING id`).Scan(&nullUser); err != nil {
		t.Fatal(err)
	}
	sweeper, err := NewNotificationSweeper(pool, func(context.Context) bool { return false }, NotificationConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(ctx)
	if err != nil || stats.Orphaned != 1 || stats.Unnamed != 0 {
		t.Fatalf("stats = %+v, %v; want only the gone person's platform row deleted", stats, err)
	}
	left := remaining(t, pool, append(ids, nullUser)...)
	for i, id := range ids[:3] {
		if !left[id] {
			t.Errorf("row %d (no real person) was deleted", i)
		}
	}
	if !left[nullUser] {
		t.Error("the NULL user row was deleted")
	}
	if left[ids[3]] {
		t.Error("the platform row of a gone person was kept")
	}
}

// Before elitea-main has applied 0325 the pass changes nothing.
func TestNotificationSweepWaitsForTheMigration(t *testing.T) {
	pool := newSyncPool(t)
	sweeper, err := NewNotificationSweeper(pool, func(context.Context) bool { return false }, NotificationConfig{RetentionDays: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(context.Background())
	if err != nil || !stats.NotReady {
		t.Fatalf("stats = %+v, %v; want not ready", stats, err)
	}
}

// The orphan and sender jobs step through the distinct addressee and sender
// values rather than reading every row: every gone person is found whatever
// sits between them in index order (live people, a sender that is no GUID), batch after batch, and a held sender is
// stepped over without stopping the walk.
func TestNotificationSweepFindsEveryGonePersonAcrossBatches(t *testing.T) {
	pool := newNotificationPool(t)
	ctx := context.Background()
	live := person(t, pool, "live@example.test")
	goneA, goneB, heldGone := objectids.UserIDFromTestNumber(9), objectids.UserIDFromTestNumber(10), objectids.UserIDFromTestNumber(11) // no account row has them
	clock := time.Now()
	ids := seedNotifications(t, pool, clock,
		seeded{project: projectOne, user: goneA},                                                         // 0: deleted
		seeded{project: projectOne, user: live},                                                          // 1: kept
		seeded{project: nil, user: goneB},                                                                // 2: deleted
		seeded{project: projectOne, user: goneB},                                                         // 3: deleted
		seeded{project: projectOne, user: live, meta: `{"sender_user_id": "` + goneB.String() + `"}`},    // 4: unnamed
		seeded{project: projectOne, user: live, meta: `{"sender_user_id": "abc"}`},                       // 5: kept as is
		seeded{project: projectOne, user: live, meta: `{"sender_user_id": "` + heldGone.String() + `"}`}, // 6: held sender: kept
		seeded{project: projectOne, user: live, meta: `{"sender_user_id": "` + goneA.String() + `"}`},    // 7: unnamed
		seeded{project: projectOne, user: live, meta: `{"sender_user_id": "` + live.String() + `"}`},     // 8: live sender: kept
	)
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by) VALUES ('user', $1, 'case', '00000000-0000-0000-0000-000000000001')`, heldGone); err != nil {
		t.Fatal(err)
	}
	sweeper, err := NewNotificationSweeper(pool, func(context.Context) bool { return false },
		NotificationConfig{BatchSize: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(ctx)
	if err != nil || stats.Orphaned != 3 || stats.Unnamed != 2 || !stats.Drained {
		t.Fatalf("stats = %+v, %v; want 3 deleted, 2 senders removed, drained", stats, err)
	}
	left := remaining(t, pool, ids...)
	for i, want := range []bool{false, true, false, false, true, true, true, true, true} {
		if left[ids[i]] != want {
			t.Errorf("notification %d kept = %v, want %v", i, left[ids[i]], want)
		}
	}
	var named int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.notifications WHERE meta ? 'sender_user_id' AND id = ANY($1)`,
		[]int{ids[5], ids[6], ids[8]}).Scan(&named); err != nil || named != 3 {
		t.Fatalf("%d of the 3 rows that must keep their sender kept it (%v)", named, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.notifications WHERE meta ? 'sender_user_id' AND id = ANY($1)`,
		[]int{ids[4], ids[7]}).Scan(&named); err != nil || named != 0 {
		t.Fatalf("%d row(s) still name a gone sender (%v)", named, err)
	}
}
