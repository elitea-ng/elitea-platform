package repos

// The notification delta (ADR-0025 WP6) against the ledgered corpus: shared
// 0144's stamp and tombstone triggers and CurrentNotificationRepository.
// ListChanges.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/changesync"
)

func TestNotificationChangesArePerUserAndCarryMarkSeenAndDeletes(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// A row inserted without updated_at — the legacy writers' shape — still
	// gets a stamp, and an old one is backdated past the settle window.
	insert := func(user int, message string) objectids.NotificationID {
		var id objectids.NotificationID
		if err := pool.QueryRow(ctx, `INSERT INTO centry.notifications (id, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
			VALUES (gen_random_uuid(), FALSE, '00000000-0000-0000-0000-000000000001', $1, jsonb_build_object('message', $2::text), 'test', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`,
			objectids.UserIDFromTestNumber(uint64(user)), message).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	mineOld := insert(42, "old")
	mineNew := insert(42, "new")
	theirs := insert(99, "theirs")
	backdate(t, pool, "centry.notifications", mineOld, time.Hour)

	repository, err := NewCurrentNotificationRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	first, err := repository.ListChanges(ctx, objectids.UserIDFromTestNumber(42), "", 1)
	if err != nil {
		t.Fatalf("ListChanges: %v", err)
	}
	if len(first.Rows) != 1 || first.Rows[0].ID != mineOld || !first.HasMore {
		t.Fatalf("first page = %+v, want the old notification alone and has_more", first)
	}
	second, err := repository.ListChanges(ctx, objectids.UserIDFromTestNumber(42), first.NextCursor, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Rows) != 1 || second.Rows[0].ID != mineNew {
		t.Fatalf("second page = %+v, want the new notification alone", second.Rows)
	}

	// Mark-seen surfaces as a change; a delete as a tombstone; another user's
	// delete never reaches this user.
	cursor := second.NextCursor
	backdate(t, pool, "centry.notifications", mineNew, time.Hour)
	if _, err := repository.MarkSeen(ctx, objectids.UserIDFromTestNumber(42), mineOld); err != nil {
		t.Fatal(err)
	}
	if err := repository.Delete(ctx, objectids.UserIDFromTestNumber(42), mineNew); err != nil {
		t.Fatal(err)
	}
	if err := repository.Delete(ctx, objectids.UserIDFromTestNumber(99), theirs); err != nil {
		t.Fatal(err)
	}
	third, err := repository.ListChanges(ctx, objectids.UserIDFromTestNumber(42), cursor, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(third.Rows) != 1 || third.Rows[0].ID != mineOld || !third.Rows[0].IsSeen {
		t.Fatalf("after mark-seen the delta rows = %+v, want the old notification, seen", third.Rows)
	}
	if len(third.Tombstones) != 1 || third.Tombstones[0].Object != objectids.ObjectID(mineNew) || third.Tombstones[0].Reason != changesync.ReasonDeleted {
		t.Fatalf("tombstones = %+v, want exactly user 42's deleted notification", third.Tombstones)
	}

	theirsPage, err := repository.ListChanges(ctx, objectids.UserIDFromTestNumber(99), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(theirsPage.Rows) != 0 {
		t.Fatalf("user 99 sees rows %+v after deleting their only notification", theirsPage.Rows)
	}

	// Another user's cursor is refused; a back-dated one expires.
	if _, err := repository.ListChanges(ctx, objectids.UserIDFromTestNumber(99), cursor, 10); !errors.Is(err, changesync.ErrInvalidCursor) {
		t.Fatalf("user 42's cursor presented by user 99: err = %v", err)
	}
	var now time.Time
	if err := pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	expired := changesync.Encode(changesync.Cursor{
		Stream: changesync.StreamNotifications, Scope: objectids.UserIDFromTestNumber(42).String(),
		Tombs: changesync.Position{At: now.Add(-changesync.TombstoneRetention - time.Minute)},
	})
	if _, err := repository.ListChanges(ctx, objectids.UserIDFromTestNumber(42), expired, 10); !errors.Is(err, changesync.ErrCursorExpired) {
		t.Fatalf("back-dated cursor: err = %v, want ErrCursorExpired", err)
	}
}

// TestNotificationBulkDeleteReachesTheDeltaAsTombstones — client contract 1.3
// tags deleteNotifications, and a swipe-dismissed item must not come back on
// the caller's other devices: every row the bulk delete removes is a
// `deleted` tombstone in the caller's delta, and an id that is another user's
// is neither deleted nor told to this caller.
func TestNotificationBulkDeleteReachesTheDeltaAsTombstones(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	insert := func(user int) objectids.NotificationID {
		var id objectids.NotificationID
		if err := pool.QueryRow(ctx, `INSERT INTO centry.notifications (id, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
			VALUES (gen_random_uuid(), FALSE, '00000000-0000-0000-0000-000000000001', $1, '{}'::jsonb, 'test', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, objectids.UserIDFromTestNumber(uint64(user))).Scan(&id); err != nil {
			t.Fatal(err)
		}
		backdate(t, pool, "centry.notifications", id, time.Hour)
		return id
	}
	first, second, kept, theirs := insert(42), insert(42), insert(42), insert(77)

	repository, err := NewCurrentNotificationRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	full, err := repository.ListChanges(ctx, objectids.UserIDFromTestNumber(42), "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Rows) != 3 {
		t.Fatalf("full sync rows = %+v, want user 42's three notifications", full.Rows)
	}

	deleted, err := repository.BulkDelete(ctx, objectids.UserIDFromTestNumber(42), []objectids.NotificationID{first, second, theirs})
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("bulk delete removed %d rows, want 2 (another user's id is skipped)", deleted)
	}
	delta, err := repository.ListChanges(ctx, objectids.UserIDFromTestNumber(42), full.NextCursor, 100)
	if err != nil {
		t.Fatal(err)
	}
	tombstoned := map[objectids.NotificationID]string{}
	for _, tombstone := range delta.Tombstones {
		tombstoned[objectids.NotificationID(tombstone.Object)] = tombstone.Reason
	}
	if len(tombstoned) != 2 || tombstoned[first] != changesync.ReasonDeleted || tombstoned[second] != changesync.ReasonDeleted {
		t.Fatalf("tombstones = %+v, want deleted tombstones for %s and %s only", delta.Tombstones, first, second)
	}
	if _, ok := tombstoned[kept]; ok {
		t.Fatalf("the kept notification %s was tombstoned", kept)
	}

	var stillThere bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM centry.notifications WHERE id = $1)`, theirs).Scan(&stillThere); err != nil {
		t.Fatal(err)
	}
	if !stillThere {
		t.Fatal("another user's notification was deleted")
	}
}
