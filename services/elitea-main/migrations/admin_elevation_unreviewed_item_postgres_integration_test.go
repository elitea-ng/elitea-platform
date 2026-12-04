package migrations_test

// Shared 0289 (issue 2607, ADR-0059 R2.14b): the `unreviewed` item that dates
// the move to unreviewed_no_reviewer. The backfill dates an elevation that is
// already in that state at the migration, once; a re-apply adds nothing; the
// kind list takes `unreviewed` and still refuses an unknown kind.

import (
	"context"
	"testing"
	"time"
)

const adminElevationUnreviewedItemMigration = "shared/0289_admin_elevation_unreviewed_item.sql"

func TestAdminElevationUnreviewedItemBackfillsOnce(t *testing.T) {
	pool := newMigratedPool(t)
	ctx := context.Background()
	var id string
	queryRow(t, pool, `
INSERT INTO elitea_auth.admin_elevations
    (user_id, browser_session_ref, level, path, reason_code, reason, requester_user_id,
     approver_user_id, requested_at, decision, decided_at, started_at, expires_at, ended_at, end_reason,
     review_state)
VALUES (7, 41, 'admin', 'approved', 'incident', 'r', 7, 8, now() - interval '2 hours', 'approved',
        now() - interval '2 hours', now() - interval '2 hours', now() - interval '1 hour',
        now() - interval '90 minutes', 'holder', 'review_pending')
RETURNING id::text`, &id)
	if _, err := pool.Exec(ctx, `
UPDATE elitea_auth.admin_elevations SET review_state = 'unreviewed_no_reviewer' WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}

	before := time.Now()
	execMigrationFile(t, pool, adminElevationUnreviewedItemMigration)
	execMigrationFile(t, pool, adminElevationUnreviewedItemMigration)

	var items int
	var dated time.Time
	if err := pool.QueryRow(ctx, `
SELECT count(*), max(created_at) FROM elitea_auth.admin_elevation_items
WHERE elevation_id = $1::uuid AND kind = 'unreviewed'`, id).Scan(&items, &dated); err != nil {
		t.Fatal(err)
	}
	if items != 1 {
		t.Fatalf("%d unreviewed items after two applies, want 1", items)
	}
	// Dated at the migration, never before the move: the posture list may
	// list it longer than its real window, never shorter.
	if dated.Before(before.Add(-time.Minute)) {
		t.Fatalf("the backfill is dated %s, before the migration ran (%s)", dated, before)
	}

	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_auth.admin_elevation_items (elevation_id, kind, created_at) VALUES ($1::uuid, 'unreviewed', now())`,
		id); err == nil {
		t.Fatal("a second unreviewed item of one elevation was accepted")
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_auth.admin_elevation_items (elevation_id, kind, created_at) VALUES ($1::uuid, 'bogus', now())`,
		id); err == nil {
		t.Fatal("an unknown item kind was accepted")
	}
}
