package repos

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	notificationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
)

func TestCurrentNotificationRepositoryPostgresPreservesGenericUserContract(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := pool.Exec(ctx, `
INSERT INTO centry.notifications (
    uuid, is_seen, project_id, user_id, meta, event_type, created_at
, updated_at) VALUES
    ('10000000-0000-4000-8000-000000000001', FALSE, '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000042',
     '{"message":"Budget 100%_safe indexing completed"}', 'budget_threshold', '2026-07-31 10:00:00.123456', now() AT TIME ZONE 'UTC'),
    ('10000000-0000-4000-8000-000000000002', FALSE, '00000000-0000-0000-0000-000000000008', '00000000-0000-0000-0000-000000000042',
     '{"message":"Pipeline execution completed"}', 'pipeline_completed', '2026-07-31 10:00:01', now() AT TIME ZONE 'UTC'),
    ('10000000-0000-4000-8000-000000000003', FALSE, '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000099',
     '{"message":"Other member activity"}', 'index_data_changed', '2026-07-31 10:00:02', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}

	repository, err := NewCurrentNotificationRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	filter := notificationapp.ListFilter{
		OnlyNew: true, SearchWords: []string{"Budget", "100%_safe"},
		SortBy: "created_at", SortOrder: "desc", Limit: 10,
	}
	count, err := repository.Count(ctx, objectids.UserIDFromTestNumber(42), filter)
	if err != nil || count != 1 {
		t.Fatalf("filtered count=(%d,%v), want (1,nil)", count, err)
	}
	rows, err := repository.List(ctx, objectids.UserIDFromTestNumber(42), filter)
	if err != nil || len(rows) != 1 || rows[0].EventType != "budget_threshold" ||
		(rows[0].ProjectID == nil || *rows[0].ProjectID != objectids.ProjectIDFromTestNumber(7)) || rows[0].UserID != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("filtered rows=%+v error=%v", rows, err)
	}

	if _, err := repository.Get(ctx, objectids.UserIDFromTestNumber(99), rows[0].ID); !errors.Is(err, notificationapp.ErrNotificationNotFound) {
		t.Fatalf("cross-user get error=%v, want not found", err)
	}
	marked, err := repository.MarkSeen(ctx, objectids.UserIDFromTestNumber(42), rows[0].ID)
	if err != nil || !marked.IsSeen || marked.UpdatedAt == nil {
		t.Fatalf("marked notification=%+v error=%v", marked, err)
	}
	markedAgain, err := repository.MarkSeen(ctx, objectids.UserIDFromTestNumber(42), rows[0].ID)
	if err != nil || markedAgain.UpdatedAt == nil || !markedAgain.UpdatedAt.Equal(*marked.UpdatedAt) {
		t.Fatalf("idempotent mark changed timestamp: first=%+v second=%+v error=%v", marked, markedAgain, err)
	}

	updated, err := repository.BulkSetSeen(ctx, objectids.UserIDFromTestNumber(42), nil, true, true)
	if err != nil || updated != 1 {
		t.Fatalf("mark-all result=(%d,%v), want (1,nil)", updated, err)
	}
	otherCount, err := repository.Count(ctx, objectids.UserIDFromTestNumber(99), notificationapp.ListFilter{
		OnlyNew: true, SortBy: "created_at", SortOrder: "desc", Limit: 10,
	})
	if err != nil || otherCount != 1 {
		t.Fatalf("other user's unread count=(%d,%v), want (1,nil)", otherCount, err)
	}

	deleted, err := repository.BulkDelete(ctx, objectids.UserIDFromTestNumber(42), []objectids.NotificationID{rows[0].ID, objectids.V4FromTestNumber[objectids.NotificationID](3)})
	if err != nil || deleted != 1 {
		t.Fatalf("user-scoped bulk delete=(%d,%v), want (1,nil)", deleted, err)
	}
	if err := repository.Delete(ctx, objectids.UserIDFromTestNumber(42), objectids.V4FromTestNumber[objectids.NotificationID](3)); !errors.Is(err, notificationapp.ErrNotificationNotFound) {
		t.Fatalf("cross-user delete error=%v, want not found", err)
	}
}

// A platform notification (issue 2485, shared 0316): a NULL project for a user
// who belongs to no project is stored and read back through the list, the
// count and the `changes_since` delta, all of which are scoped to the user.
// Reads stay scoped both ways: a project member never sees another user's
// platform rows, and the platform user never sees the member's project rows.
func TestCurrentNotificationRepositoryPostgresReadsAPlatformNotification(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	auditor, member := objectids.UserIDFromTestNumber(501), objectids.UserIDFromTestNumber(502)
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.notifications (id, is_seen, project_id, user_id, meta, event_type, created_at, updated_at) VALUES
    ('20000000-0000-4000-8000-000000000001', FALSE, NULL, $1, '{"message":"A platform notice"}', 'security_signal', now(), now()),
    ('20000000-0000-4000-8000-000000000002', FALSE, '00000000-0000-0000-0000-000000000007', $2, '{"message":"A project notice"}', 'run_finished', now(), now())`,
		auditor, member); err != nil {
		t.Fatal(err)
	}
	// The auditor holds no project membership at all (the corpus fixture may
	// not have the legacy membership table; then nobody holds one).
	var membershipTable bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.auth_core__project_user_role') IS NOT NULL`).Scan(&membershipTable); err != nil {
		t.Fatal(err)
	}
	if membershipTable {
		var memberships int
		if err := pool.QueryRow(ctx, `
SELECT count(*) FROM public.auth_core__project_user_role WHERE user_id = $1`, auditor).Scan(&memberships); err != nil || memberships != 0 {
			t.Fatalf("auditor memberships = %d (%v), want 0", memberships, err)
		}
	}

	repository, err := NewCurrentNotificationRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	all := notificationapp.ListFilter{SortBy: "created_at", SortOrder: "desc", Limit: 10}
	rows, err := repository.List(ctx, auditor, all)
	if err != nil || len(rows) != 1 || rows[0].ProjectID != nil || rows[0].EventType != "security_signal" {
		t.Fatalf("auditor list = %+v (%v), want the one platform row with no project", rows, err)
	}
	if count, err := repository.Count(ctx, auditor, all); err != nil || count != 1 {
		t.Fatalf("auditor count = %d (%v), want 1", count, err)
	}
	changes, err := repository.ListChanges(ctx, auditor, "", 50)
	if err != nil || len(changes.Rows) != 1 || changes.Rows[0].ProjectID != nil {
		t.Fatalf("auditor changes = %+v (%v), want the platform row", changes, err)
	}
	if marked, err := repository.MarkSeen(ctx, auditor, rows[0].ID); err != nil || !marked.IsSeen || marked.ProjectID != nil {
		t.Fatalf("mark the platform row seen = %+v (%v)", marked, err)
	}

	memberRows, err := repository.List(ctx, member, all)
	if err != nil || len(memberRows) != 1 || memberRows[0].ProjectID == nil || *memberRows[0].ProjectID != objectids.ProjectIDFromTestNumber(7) {
		t.Fatalf("member list = %+v (%v), want only their project row", memberRows, err)
	}
	memberChanges, err := repository.ListChanges(ctx, member, "", 50)
	if err != nil || len(memberChanges.Rows) != 1 || memberChanges.Rows[0].ProjectID == nil {
		t.Fatalf("member changes = %+v (%v), want only their project row", memberChanges, err)
	}
	if _, err := repository.Get(ctx, member, rows[0].ID); !errors.Is(err, notificationapp.ErrNotificationNotFound) {
		t.Fatalf("member read of the auditor's platform row: %v, want not found", err)
	}
	if _, err := repository.Get(ctx, auditor, memberRows[0].ID); !errors.Is(err, notificationapp.ErrNotificationNotFound) {
		t.Fatalf("auditor read of the member's project row: %v, want not found", err)
	}
	// A project-filtered statement (the legacy fallback route's bulk update)
	// never matches a platform row.
	var matched int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.notifications WHERE project_id = '00000000-0000-0000-0000-000000000007'`).Scan(&matched); err != nil || matched != 1 {
		t.Fatalf("project 7 rows = %d (%v), want 1 (the platform row has no project)", matched, err)
	}
}

// A row an older release wrote with project 0 (the PAT expiry notice's last
// resort before 0316) reads as a platform notification instead of failing the
// page.
func TestCurrentNotificationRepositoryPostgresReadsALegacyProjectZeroRow(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.notifications (id, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
VALUES ('20000000-0000-4000-8000-000000000003', FALSE, '00000000-0000-0000-0000-000000000000', '00000000-0000-0000-0000-000000000503', '{"message":"token"}', 'personal_access_token_expiring', now(), now())`); err != nil {
		t.Fatal(err)
	}
	repository, err := NewCurrentNotificationRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := repository.List(ctx, objectids.UserIDFromTestNumber(503), notificationapp.ListFilter{SortBy: "id", SortOrder: "desc", Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].ProjectID != nil {
		t.Fatalf("legacy project-0 row = %+v (%v), want a platform row", rows, err)
	}
}
