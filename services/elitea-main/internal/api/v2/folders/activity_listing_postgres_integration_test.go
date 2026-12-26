package folders_test

// A message moves a conversation to Today; a folder keeps its own.
//
// Sending a message writes a chat_message_group row and does not revise the
// chat_conversations row, so a listing that bucketed by the row's own
// timestamps kept a conversation someone writes in under the date it was
// created ("Previous 30 days"), below conversations nobody had touched. The
// grouped listing now buckets and orders the date groups by the newest of
// the creation, the revision and the newest message group. Folder and pinned
// rows are not date-bucketed and keep their order.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
)

// localNoonUTC is the middle of the host's "Today" window, in UTC (see
// seedTodayConversations for why the fixture's plain timestamps need it).
// Offsets from it are whole hours: the test database takes any other value that
// equals the clock of its session zone for a local time in a UTC column.
func localNoonUTC() time.Time {
	now := time.Now()
	return time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, now.Location()).UTC()
}

// seedFolderFive makes the folder the tests move conversations into: the
// column is a foreign key, and a converted catalog enforces it.
func seedFolderFive(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO p_00000000000000000000000000000001.chat_conversation_folders (id, name, owner_id, created_at)
		VALUES ('00000000-0000-0000-0000-000000000005', 'autotest folder', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatalf("seed the folder: %v", err)
	}
}

// seedMessageAt writes a message group at the given time. A real message bumps
// the activity of its conversation to now (tenant 0145); the cascade setting
// keeps the bump off, so the fixture's own times stay the times the listing
// reads.
func seedMessageAt(t *testing.T, pool *pgxpool.Pool, conversationID objectids.ConversationID, at time.Time) {
	t.Helper()
	ctx := context.Background()
	transaction, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	if _, err := transaction.Exec(ctx, `SELECT set_config('elitea.sync_cascade', 'conversation', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := transaction.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.chat_message_group (conversation_id, created_at) VALUES ($1, $2)`, conversationID, at); err != nil {
		t.Fatalf("seed a message in %s: %v", conversationID, err)
	}
	if err := transaction.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestGroupedListingBucketsByLastMessage(t *testing.T) {
	pool := newPinnedListingPool(t)
	noon := localNoonUTC()
	old := noon.AddDate(0, 0, -20)
	// Two conversations from today, and one from 20 days ago that gets a message today.
	seedPinnedListingConversationAt(t, pool, "autotest_today_quiet", noon.Add(-2*time.Hour), nil)
	seedPinnedListingConversationAt(t, pool, "autotest_today_newer", noon.Add(-time.Hour), nil)
	written := seedPinnedListingConversationAt(t, pool, "autotest_old_written", old, nil)
	seedMessageAt(t, pool, written, old.Add(time.Minute))
	seedMessageAt(t, pool, written, noon)
	stale := seedPinnedListingConversationAt(t, pool, "autotest_old_stale", old, nil)
	seedMessageAt(t, pool, stale, old.Add(time.Minute))

	listing := readPagedListing(t, pool, nil, "?grouped=true")
	today := bucketNamed(t, listing.DateGroups, "Today")
	names := make([]string, 0, len(today.Conversations))
	for _, conversation := range today.Conversations {
		names = append(names, conversation.Name)
	}
	want := []string{"autotest_old_written", "autotest_today_newer", "autotest_today_quiet"}
	if len(names) != len(want) {
		t.Fatalf("Today = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("Today = %v, want %v (the conversation written in last is first)", names, want)
		}
	}
	older := bucketNamed(t, listing.DateGroups, "This month")
	if len(older.Conversations) != 1 || older.Conversations[0].Name != "autotest_old_stale" {
		t.Fatalf("This month = %+v, want only the conversation with no new message", older.Conversations)
	}

	// The follow-up page of the bucket answers in the same order.
	page := readPagedPage(t, pool, nil, "?date_group=Today&limit=10&offset=0")
	if len(page.Conversations) == 0 || page.Conversations[0].Name != "autotest_old_written" {
		t.Fatalf("?date_group=Today = %+v, want the written conversation first", page.Conversations)
	}
}

func TestGroupedListingKeepsAFolderConversationInItsFolder(t *testing.T) {
	pool := newPinnedListingPool(t)
	noon := localNoonUTC()
	old := noon.AddDate(0, 0, -20)
	first := seedPinnedListingConversationAt(t, pool, "autotest_folder_first", old.Add(time.Hour), nil)
	second := seedPinnedListingConversationAt(t, pool, "autotest_folder_second", old, nil)
	seedFolderFive(t, pool)
	for _, id := range []objectids.ConversationID{first, second} {
		if _, err := pool.Exec(context.Background(), `UPDATE p_00000000000000000000000000000001.chat_conversations SET folder_id = '00000000-0000-0000-0000-000000000005' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	// A message today in the older one of the two.
	seedMessageAt(t, pool, second, noon)

	folders := []handler.Folder{{ID: "00000000-0000-0000-0000-000000000005", ProjectID: pinnedProjectPath, Name: "autotest_activity_folder"}}
	listing := readPagedListing(t, pool, folders, "?grouped=true")
	for _, group := range listing.DateGroups {
		for _, conversation := range group.Conversations {
			if conversation.ID == first || conversation.ID == second {
				t.Fatalf("folder conversation %q is in the date group %q", conversation.Name, group.Name)
			}
		}
	}
	folder := bucketNamed(t, listing.Folders, "autotest_activity_folder")
	if len(folder.Conversations) != 2 || folder.Conversations[0].ID != first || folder.Conversations[1].ID != second {
		t.Fatalf("folder = %+v, want its own order (first, second) unchanged by the message", folder.Conversations)
	}
}
