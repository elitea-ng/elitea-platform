package folders_test

// The grouped listing pages each bucket, and says how much is behind the page.
//
// DEFECT #852. Every bucket was emitted whole with `total = offset =
// len(conversations)`. `total` is the ONLY thing the rail's load-more sentinel
// compares against the rows it already holds, so a total that always equalled
// the delivered count made "there is more" impossible to express: the sentinel
// never mounted, the follow-up `?date_group=…&offset=…` read — served since
// #128 — never had a caller, and a project with more conversations than one
// bucket page could hold simply never showed the rest.
//
// AGAINST A REAL DATABASE, because the thing under test is the boundary
// between one SQL read and the partitioning that follows it: a handler-level
// fake would let the fixture decide how many rows exist, which is the number
// this test exists to measure. Fixture schema is the same hand-cut subset the
// pinned-listing test next door cuts, and this file reuses its pool, its
// seeder and its repository stub.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// pagedConversation is one row as the rail reads it.
type pagedConversation struct {
	ID   objectids.ConversationID `json:"id"`
	Name string                   `json:"name"`
}

// pagedBucket is a date group or a folder: both carry the same three fields,
// because the client reads them through the same merge helper.
type pagedBucket struct {
	Name          string              `json:"name"`
	Conversations []pagedConversation `json:"conversations"`
	Total         int                 `json:"total"`
	Offset        int                 `json:"offset"`
}

type pagedListing struct {
	DateGroups []pagedBucket `json:"date_groups"`
	Folders    []pagedBucket `json:"folders"`
}

// pagedPage is one follow-up page, the shape ?date_group= and ?folder_id=
// answer with.
type pagedPage struct {
	Conversations []pagedConversation `json:"conversations"`
	Total         int                 `json:"total"`
	Limit         int                 `json:"limit"`
	Offset        int                 `json:"offset"`
}

// callFolders serves one GET against the real router mount, with `folders` as
// the folder set the repository reports.
func callFolders(t *testing.T, pool *pgxpool.Pool, folders []handler.Folder, query string) []byte {
	t.Helper()
	h := handler.NewHandler(&mockFolderRepo{folders: folders}).WithPool(pool)
	router := chi.NewRouter()
	router.Route("/api/v2/projects/{projectID}/folders", func(r chi.Router) {
		r.Mount("/", h.Routes())
	})

	request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/"+pinnedProjectPath+"/folders/"+query, nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007"}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d: %s", query, recorder.Code, recorder.Body.String())
	}
	return recorder.Body.Bytes()
}

func readPagedListing(t *testing.T, pool *pgxpool.Pool, folders []handler.Folder, query string) pagedListing {
	t.Helper()
	var listing pagedListing
	if err := json.Unmarshal(callFolders(t, pool, folders, query), &listing); err != nil {
		t.Fatalf("decode the grouped listing: %v", err)
	}
	return listing
}

func readPagedPage(t *testing.T, pool *pgxpool.Pool, folders []handler.Folder, query string) pagedPage {
	t.Helper()
	var page pagedPage
	if err := json.Unmarshal(callFolders(t, pool, folders, query), &page); err != nil {
		t.Fatalf("decode the follow-up page: %v", err)
	}
	return page
}

// bucketNamed returns the named bucket, failing when the listing has none.
func bucketNamed(t *testing.T, buckets []pagedBucket, name string) pagedBucket {
	t.Helper()
	for _, bucket := range buckets {
		if bucket.Name == name {
			return bucket
		}
	}
	t.Fatalf("the listing carries no bucket named %q (it has %d)", name, len(buckets))
	return pagedBucket{}
}

// seedTodayConversations seeds n conversations that all land in the "Today"
// bucket, newest last, and returns their ids in the order the rail must serve
// them: newest first.
//
// The handler's "Today" boundary (handler.go groupByDate) is midnight in
// time.Now().Location() at request time. The fixture's created_at is a plain
// timestamp: PostgreSQL stores the seed's own wall clock and hands it back
// tagged with the server's zone (UTC). A seed in the host's local zone is
// shifted by the host's UTC offset on that round trip and lands in
// "Yesterday" on any host that is not UTC; a seed in UTC round-trips to the
// same instant.
//
// So anchor at the current moment, or shortly after local midnight when the day
// has only begun, expressed in UTC, and spread the rows up to n minutes before
// it. Every row stays inside "Today" at any hour, on any host zone. A fixed hour
// such as noon does not work: once a day it is the clock of the database's
// session zone, and the test database refuses such a value as a local time
// written into a UTC column (dbtest, naive clock probe).
func seedTodayConversations(t *testing.T, pool *pgxpool.Pool, prefix string, n int) []objectids.ConversationID {
	t.Helper()
	now := time.Now()
	localMidnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	anchor := now
	if earliest := localMidnight.Add(time.Duration(n+1) * time.Minute); anchor.Before(earliest) {
		anchor = earliest
	}
	anchor = anchor.UTC()
	base := anchor.Add(-time.Duration(n) * time.Minute)
	ids := make([]objectids.ConversationID, 0, n)
	for i := range n {
		id := seedPinnedListingConversationAt(t, pool, fmt.Sprintf("%s_%02d", prefix, i), base.Add(time.Duration(i)*time.Minute), nil)
		ids = append(ids, id)
	}
	// Newest first.
	newestFirst := make([]objectids.ConversationID, 0, n)
	for i := len(ids) - 1; i >= 0; i-- {
		newestFirst = append(newestFirst, ids[i])
	}
	return newestFirst
}

// A bucket bigger than one page must say so, and the page it delivers must be
// the FIRST page of the order it claims — not a random slice.
func TestGroupedListingPagesADateBucketAndReportsTheRemainder(t *testing.T) {
	pool := newPinnedListingPool(t)
	newestFirst := seedTodayConversations(t, pool, "autotest_page", 14)

	today := bucketNamed(t, readPagedListing(t, pool, nil, "?grouped=true").DateGroups, "Today")
	if len(today.Conversations) != 10 {
		t.Fatalf("the bucket delivered %d rows, want the default page of 10", len(today.Conversations))
	}
	if today.Total != 14 {
		t.Errorf("total=%d, want 14 — total is the size of the bucket, not of the page", today.Total)
	}
	if today.Offset != 10 {
		t.Errorf("offset=%d, want 10 — offset is where the next page starts", today.Offset)
	}
	for i, conversation := range today.Conversations {
		if conversation.ID != newestFirst[i] {
			t.Fatalf("row %d is conversation %s, want %s — the page must be the newest ten, in order", i, conversation.ID, newestFirst[i])
		}
	}
}

// The remainder is really fetchable: the follow-up read the client issues with
// the offset the listing handed it must return the rows the first page left,
// with no row served twice and none skipped.
func TestDateGroupSecondPageReturnsTheRemainderWithNoOverlap(t *testing.T) {
	pool := newPinnedListingPool(t)
	newestFirst := seedTodayConversations(t, pool, "autotest_second", 14)

	today := bucketNamed(t, readPagedListing(t, pool, nil, "?grouped=true").DateGroups, "Today")
	page := readPagedPage(t, pool, nil, fmt.Sprintf("?grouped=true&date_group=Today&limit=10&offset=%d", today.Offset))

	if page.Total != 14 {
		t.Errorf("the second page reports total=%d, want 14", page.Total)
	}
	if len(page.Conversations) != 4 {
		t.Fatalf("the second page carried %d rows, want the remaining 4", len(page.Conversations))
	}
	seen := map[objectids.ConversationID]bool{}
	for _, conversation := range today.Conversations {
		seen[conversation.ID] = true
	}
	for i, conversation := range page.Conversations {
		if seen[conversation.ID] {
			t.Errorf("conversation %s was served on both pages", conversation.ID)
		}
		if conversation.ID != newestFirst[10+i] {
			t.Errorf("second-page row %d is conversation %s, want %s", i, conversation.ID, newestFirst[10+i])
		}
		seen[conversation.ID] = true
	}
	if len(seen) != 14 {
		t.Errorf("the two pages together carried %d distinct conversations, want all 14", len(seen))
	}
}

// A bucket that fits in one page still reports the honest pair — the state the
// old code asserted for every bucket, which is why the defect was invisible on
// a small project.
func TestGroupedListingLeavesASmallBucketWhole(t *testing.T) {
	pool := newPinnedListingPool(t)
	seedTodayConversations(t, pool, "autotest_small", 3)

	today := bucketNamed(t, readPagedListing(t, pool, nil, "?grouped=true").DateGroups, "Today")
	if len(today.Conversations) != 3 || today.Total != 3 || today.Offset != 3 {
		t.Fatalf("rows=%d total=%d offset=%d, want 3/3/3", len(today.Conversations), today.Total, today.Offset)
	}
}

// `limit=` chooses the page size, so a client that wants the whole rail in one
// read can still have it.
func TestGroupedListingHonoursAnExplicitLimit(t *testing.T) {
	pool := newPinnedListingPool(t)
	seedTodayConversations(t, pool, "autotest_limit", 14)

	today := bucketNamed(t, readPagedListing(t, pool, nil, "?grouped=true&limit=50").DateGroups, "Today")
	if len(today.Conversations) != 14 || today.Total != 14 || today.Offset != 14 {
		t.Fatalf("rows=%d total=%d offset=%d, want 14/14/14 at limit=50", len(today.Conversations), today.Total, today.Offset)
	}
}

// A SEARCH is answered whole. The load-more fetchers do not carry the term, so
// a paged search would drop matches and then fetch unfiltered rows to replace
// them.
func TestGroupedListingDoesNotPageAFilteredListing(t *testing.T) {
	pool := newPinnedListingPool(t)
	seedTodayConversations(t, pool, "autotest_query", 14)

	today := bucketNamed(t, readPagedListing(t, pool, nil, "?grouped=true&query=autotest_query").DateGroups, "Today")
	if len(today.Conversations) != 14 {
		t.Fatalf("a filtered listing carried %d rows, want all 14 matches", len(today.Conversations))
	}
	if today.Total != 14 || today.Offset != 14 {
		t.Errorf("total=%d offset=%d, want 14/14 — the filtered answer is complete", today.Total, today.Offset)
	}
}

// A FOLDER pages the same way, and for the same reason: its client half is the
// same merge helper reading the same two counters.
func TestGroupedListingPagesAFolderAndReportsTheRemainder(t *testing.T) {
	pool := newPinnedListingPool(t)
	ids := seedTodayConversations(t, pool, "autotest_folder", 14)
	seedFolderFive(t, pool)
	for _, id := range ids {
		if _, err := pool.Exec(context.Background(),
			`UPDATE p_00000000000000000000000000000001.chat_conversations SET folder_id = '00000000-0000-0000-0000-000000000005' WHERE id = $1`, id); err != nil {
			t.Fatalf("move conversation %s into the folder: %v", id, err)
		}
	}
	folders := []handler.Folder{{ID: "00000000-0000-0000-0000-000000000005", ProjectID: pinnedProjectPath, Name: "autotest_folder_bucket"}}

	listing := readPagedListing(t, pool, folders, "?grouped=true")
	folder := bucketNamed(t, listing.Folders, "autotest_folder_bucket")
	if len(folder.Conversations) != 10 || folder.Total != 14 || folder.Offset != 10 {
		t.Fatalf("rows=%d total=%d offset=%d, want 10/14/10", len(folder.Conversations), folder.Total, folder.Offset)
	}
	// The date buckets are empty now: every conversation is in the folder.
	if len(listing.DateGroups) != 0 {
		t.Errorf("date_groups=%d, want 0 — every conversation sits in the folder", len(listing.DateGroups))
	}

	page := readPagedPage(t, pool, folders, fmt.Sprintf("?grouped=true&folder_id=00000000-0000-0000-0000-000000000005&limit=10&offset=%d", folder.Offset))
	if page.Total != 14 || len(page.Conversations) != 4 {
		t.Fatalf("the folder's second page: total=%d rows=%d, want 14/4", page.Total, len(page.Conversations))
	}
}

// LOCAL WORK THREADS stay off the ordinary rail. They are left out in the SQL,
// so a bucket's `total` does not count rows the page will never carry; the
// rail's "Local work" filter (`source=local_work`) lists them alone, and a
// search finds them alongside everything else, each row naming its source.
func TestGroupedListingKeepsLocalWorkThreadsBehindTheirFilter(t *testing.T) {
	pool := newPinnedListingPool(t)
	ids := seedTodayConversations(t, pool, "autotest_lw", 3)
	if _, err := pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.chat_conversations SET source = 'local_work' WHERE id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}

	today := bucketNamed(t, readPagedListing(t, pool, nil, "?grouped=true").DateGroups, "Today")
	if len(today.Conversations) != 2 || today.Total != 2 {
		t.Fatalf("default rail: rows=%d total=%d, want the 2 ordinary chats", len(today.Conversations), today.Total)
	}
	for _, c := range today.Conversations {
		if c.ID == ids[0] {
			t.Fatalf("the local work thread %s is on the default rail", c.ID)
		}
	}

	page := readPagedPage(t, pool, nil, "?grouped=true&date_group=Today&limit=10&offset=0")
	if page.Total != 2 {
		t.Errorf("the date-group page reports total=%d, want 2", page.Total)
	}

	local := bucketNamed(t, readPagedListing(t, pool, nil, "?grouped=true&source=local_work").DateGroups, "Today")
	if len(local.Conversations) != 1 || local.Conversations[0].ID != ids[0] || local.Total != 1 {
		t.Fatalf("source=local_work: %+v, want the local work thread alone", local)
	}

	var searched struct {
		DateGroups []struct {
			Conversations []struct {
				ID     objectids.ConversationID `json:"id"`
				Source string                   `json:"source"`
			} `json:"conversations"`
		} `json:"date_groups"`
	}
	if err := json.Unmarshal(callFolders(t, pool, nil, "?grouped=true&query=autotest_lw"), &searched); err != nil {
		t.Fatal(err)
	}
	sources := map[objectids.ConversationID]string{}
	for _, group := range searched.DateGroups {
		for _, c := range group.Conversations {
			sources[c.ID] = c.Source
		}
	}
	if len(sources) != 3 || sources[ids[0]] != "local_work" || sources[ids[1]] != "elitea" {
		t.Fatalf("a search found %v, want all 3 with the local work thread marked", sources)
	}
}

// TOOLKIT RUN CONVERSATIONS stay off the Chats rail (issue 3432). The platform
// creates one `source='toolkits'` conversation per toolkit tool run or index
// run; the person never started it. It is left out of the date groups, their
// totals and pages, and a search, while agent, pipeline, MCP and DeepWiki
// conversations stay listed.
func TestGroupedListingLeavesOutToolkitRunConversations(t *testing.T) {
	pool := newPinnedListingPool(t)
	ids := seedTodayConversations(t, pool, "autotest_tk", 5)
	sources := []string{"toolkits", "agent", "pipeline", "mcp", "deepwiki"}
	for i, source := range sources {
		if _, err := pool.Exec(context.Background(),
			`UPDATE p_00000000000000000000000000000001.chat_conversations SET source = $1 WHERE id = $2`, source, ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	toolkitRun := ids[0]

	today := bucketNamed(t, readPagedListing(t, pool, nil, "?grouped=true").DateGroups, "Today")
	if len(today.Conversations) != 4 || today.Total != 4 {
		t.Fatalf("default rail: rows=%d total=%d, want the 4 non-toolkit conversations", len(today.Conversations), today.Total)
	}
	for _, c := range today.Conversations {
		if c.ID == toolkitRun {
			t.Fatalf("the toolkit run conversation %s is on the Chats rail", c.ID)
		}
	}

	page := readPagedPage(t, pool, nil, "?grouped=true&date_group=Today&limit=10&offset=0")
	if page.Total != 4 || len(page.Conversations) != 4 {
		t.Errorf("the date-group page: total=%d rows=%d, want 4/4", page.Total, len(page.Conversations))
	}

	var searched struct {
		DateGroups []struct {
			Conversations []struct {
				ID objectids.ConversationID `json:"id"`
			} `json:"conversations"`
		} `json:"date_groups"`
	}
	if err := json.Unmarshal(callFolders(t, pool, nil, "?grouped=true&query=autotest_tk"), &searched); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, group := range searched.DateGroups {
		for _, c := range group.Conversations {
			if c.ID == toolkitRun {
				t.Fatalf("a search surfaced the toolkit run conversation %s", c.ID)
			}
			found++
		}
	}
	if found != 4 {
		t.Errorf("a search found %d conversations, want the 4 non-toolkit ones", found)
	}
}

// A FOLDER NAMES ITS OWNER. Rename, pin and delete are the owner's alone
// (the repository's `owner_id=$actor` guard), and the rail greys those items
// out for everyone else by comparing this field with the caller's id. The
// listing never carried it, so the rail's comparison read `undefined` and the
// three items were disabled even for the folder's own creator.
func TestGroupedListingNamesEachFoldersOwner(t *testing.T) {
	pool := newPinnedListingPool(t)
	folders := []handler.Folder{{ID: "00000000-0000-0000-0000-000000000005", ProjectID: pinnedProjectPath, Name: "autotest_owned_folder", OwnerID: "00000000-0000-0000-0000-000000000007"}}

	var listing struct {
		Folders []struct {
			Name    string `json:"name"`
			OwnerID string `json:"owner_id"`
		} `json:"folders"`
	}
	if err := json.Unmarshal(callFolders(t, pool, folders, "?grouped=true"), &listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Folders) != 1 || listing.Folders[0].OwnerID != "00000000-0000-0000-0000-000000000007" {
		t.Fatalf("folders=%+v, want autotest_owned_folder owned by 7", listing.Folders)
	}
}
