package repos

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"
)

func TestCurrentNotificationEventRepositoryPostgresScopesByUserAndCursor(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := pool.Exec(ctx, `
INSERT INTO centry.notifications (
    uuid, is_seen, project_id, user_id, meta, event_type, created_at
, updated_at) VALUES
    ('00000000-0000-4000-8000-000000000001', FALSE, '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000042',
     '{"message":"first for creator"}', 'index_data_changed', '2026-07-31 10:00:00', now() AT TIME ZONE 'UTC'),
    ('00000000-0000-4000-8000-000000000002', FALSE, '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000099',
     '{"message":"other team member"}', 'index_data_changed', '2026-07-31 10:00:01', now() AT TIME ZONE 'UTC'),
    ('00000000-0000-4000-8000-000000000003', TRUE, '00000000-0000-0000-0000-000000000008', '00000000-0000-0000-0000-000000000042',
     '{"message":"second for creator"}', 'budget_threshold', '2026-07-31 10:00:02', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}

	repository, err := NewCurrentNotificationEventRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	highWater, err := repository.HighWater(ctx, objectids.UserIDFromTestNumber(42))
	if err != nil || highWater != 3 {
		t.Fatalf("creator high water = (%d, %v), want (3, nil)", highWater, err)
	}
	events, err := repository.ListAfter(ctx, objectids.UserIDFromTestNumber(42), 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Cursor != 3 || events[0].UserID != objectids.UserIDFromTestNumber(42) ||
		(events[0].ProjectID == nil || *events[0].ProjectID != objectids.ProjectIDFromTestNumber(8)) || events[0].EventType != "budget_threshold" {
		t.Fatalf("creator events after cursor = %+v", events)
	}
	otherEvents, err := repository.ListAfter(ctx, objectids.UserIDFromTestNumber(99), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(otherEvents) != 1 || otherEvents[0].Cursor != 2 || otherEvents[0].UserID != objectids.UserIDFromTestNumber(99) {
		t.Fatalf("other team member events = %+v", otherEvents)
	}
}
