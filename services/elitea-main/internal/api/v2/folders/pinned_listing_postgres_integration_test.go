package folders_test

// Where the sidebar's PINNED group comes from.
//
// "Pin on top" writes `social_pins` — that is what both pin routes do
// (`POST`/`DELETE /social/pin/prompt_lib/{p}/conversation/{id}` and the
// `elitea_core/pin` pair beside them), and it is the table legacy reads for
// the same group (elitea_core/api/v2/folder.py queries the social Pin model
// for `entity == 'conversation'`). This listing read `meta->>'is_pinned'`
// instead — a key nothing in this service or its client ever writes for a
// conversation. So a pin answered `{"ok": true}`, the sidebar moved the row
// optimistically, and the next listing put it straight back: a user could pin
// a conversation as many times as they liked and it never stayed.
//
// The second fact this file pins is `is_private` on the same rows. The row
// menu offers "Make public" only while a conversation IS private, and this
// listing is where the sidebar learns that; the client normaliser already
// reads the key and defaults an absent one to private, so a published
// conversation went on being offered the control that publishes it.
//
// AGAINST A REAL DATABASE, because both facts are one SQL statement. The
// database is a private copy of the converted catalogue (dbtest): the project
// is DefaultProject (a GUID), a conversation is a GUID, and its folder is still
// a number.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// pinnedProject is the project every listing here reads (the default project
// of the converted catalogue); pinnedOtherProject is a second one, where user 9
// is the only member. pinnedProjectPath is the project segment of an address.
var (
	pinnedProject      = dbtest.DefaultProject
	pinnedOtherProject = objectids.ProjectIDFromTestNumber(2)
)

const (
	pinnedProjectPath = "00000000-0000-0000-0000-000000000001"
	// pinnedSchema is the tenant schema of pinnedProject.
	pinnedSchema = "p_00000000000000000000000000000001"
)

// newPinnedListingPool makes a private converted database where users 7 and 8
// are members of the project and participate as users, and user 9 is the only
// member of the second project. The read baseline of the activity is the start
// of time: every answer is unread until it is read.
func newPinnedListingPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db := dbtest.New(t)
	db.CreateProject(t, pinnedOtherProject, "Second")
	db.Exec(t, `INSERT INTO public.auth_core__user (id, email, name) VALUES
  ('00000000-0000-0000-0000-000000000007', 'u7@example.test', 'U7'), ('00000000-0000-0000-0000-000000000008', 'u8@example.test', 'U8'), ('00000000-0000-0000-0000-000000000009', 'u9@example.test', 'U9')
ON CONFLICT (id) DO NOTHING`)
	db.Exec(t, `INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES ('00000000-0000-0000-0000-000000007001', $1, 'member'), ('00000000-0000-0000-0000-000000007002', $2, 'member')
ON CONFLICT DO NOTHING`, pinnedProject, pinnedOtherProject)
	db.Exec(t, `INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000007001'), ($1, '00000000-0000-0000-0000-000000000008', '00000000-0000-0000-0000-000000007001'), ($2, '00000000-0000-0000-0000-000000000009', '00000000-0000-0000-0000-000000007002')
ON CONFLICT DO NOTHING`, pinnedProject, pinnedOtherProject)
	db.Exec(t, `INSERT INTO `+pinnedSchema+`.chat_participants (id, entity_name, entity_meta)
VALUES ('00000000-0000-0000-0000-000000000007', 'user', '{"id":"00000000-0000-0000-0000-000000000007"}'), ('00000000-0000-0000-0000-000000000008', 'user', '{"id":"00000000-0000-0000-0000-000000000008"}')`)
	db.Exec(t, `UPDATE `+pinnedSchema+`.chat_conversation_read_settings SET baseline = '-infinity'`)
	return db.Pool
}

func seedPinnedListingConversation(t *testing.T, pool *pgxpool.Pool, name string, isPrivate bool) objectids.ConversationID {
	t.Helper()
	var id objectids.ConversationID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO p_00000000000000000000000000000001.chat_conversations (name, author_id, is_private, created_at) VALUES ($1, '00000000-0000-0000-0000-000000000001', $2, now() AT TIME ZONE 'UTC') RETURNING id`,
		name, isPrivate).Scan(&id); err != nil {
		t.Fatalf("seed %q: %v", name, err)
	}
	// Both readers participate; these tests isolate pin and ordering behavior.
	if _, err := pool.Exec(context.Background(), `INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at) VALUES ($1,'00000000-0000-0000-0000-000000000007',now() AT TIME ZONE 'UTC'),($1,'00000000-0000-0000-0000-000000000008',now() AT TIME ZONE 'UTC')`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

type groupedListing struct {
	SelectedConversationID *objectids.ConversationID `json:"selected_conversation_id"`
	Pinned                 struct {
		Conversations []struct {
			ID        objectids.ConversationID `json:"id"`
			Name      string                   `json:"name"`
			IsPrivate bool                     `json:"is_private"`
		} `json:"conversations"`
	} `json:"pinned"`
	DateGroups []struct {
		Name          string `json:"name"`
		Conversations []struct {
			ID        objectids.ConversationID `json:"id"`
			Name      string                   `json:"name"`
			IsPrivate bool                     `json:"is_private"`
		} `json:"conversations"`
	} `json:"date_groups"`
}

// readGroupedListing calls the sidebar's own read as `userID` sees it.
func readGroupedListing(t *testing.T, pool *pgxpool.Pool, userID string) groupedListing {
	t.Helper()
	h := handler.NewHandler(&mockFolderRepo{}).WithPool(pool)
	router := chi.NewRouter()
	router.Route("/api/v2/projects/{projectID}/folders", func(r chi.Router) {
		r.Mount("/", h.Routes())
	})

	request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/"+pinnedProjectPath+"/folders/?grouped=true", nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: userID}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("grouped listing answered %d: %s", recorder.Code, recorder.Body.String())
	}
	var listing groupedListing
	if err := json.Unmarshal(recorder.Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode the grouped listing: %v", err)
	}
	return listing
}

func TestGroupedListingReadsThePinnedSetFromSocialPins(t *testing.T) {
	pool := newPinnedListingPool(t)
	pinned := seedPinnedListingConversation(t, pool, "autotest_pinned", true)
	seedPinnedListingConversation(t, pool, "autotest_plain", true)

	// Before the pin: the row is in a date group, and nothing is pinned.
	if got := readGroupedListing(t, pool, "00000000-0000-0000-0000-000000000007").Pinned.Conversations; len(got) != 0 {
		t.Fatalf("pinned=%d before any pin, want 0", len(got))
	}

	// The pin, written the way the pin routes write it.
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO centry.social_pins (entity, project_id, entity_id, user_id, created_at, updated_at) VALUES ('conversation', '00000000-0000-0000-0000-000000000001', $1, '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`,
		pinned); err != nil {
		t.Fatalf("pin the conversation: %v", err)
	}

	listing := readGroupedListing(t, pool, "00000000-0000-0000-0000-000000000007")
	if len(listing.Pinned.Conversations) != 1 || listing.Pinned.Conversations[0].ID != pinned {
		t.Fatalf("pinned=%v, want exactly the pinned conversation %s", listing.Pinned.Conversations, pinned)
	}
	// …and it left the date groups, which is what makes the sidebar show it
	// once rather than twice.
	for _, group := range listing.DateGroups {
		for _, conversation := range group.Conversations {
			if conversation.ID == pinned {
				t.Errorf("the pinned conversation is still in date group %q", group.Name)
			}
		}
	}
}

// Client contract 1.10: an archived conversation leaves the sidebar of every
// member, its pinned section included. The archive keeps the pin.
func TestGroupedListingLeavesOutArchivedConversations(t *testing.T) {
	pool := newPinnedListingPool(t)
	archived := seedPinnedListingConversation(t, pool, "autotest_archived", false)
	kept := seedPinnedListingConversation(t, pool, "autotest_kept", false)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO centry.social_pins (entity, project_id, entity_id, user_id, created_at, updated_at) VALUES ('conversation', '00000000-0000-0000-0000-000000000001', $1, '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`,
		archived); err != nil {
		t.Fatalf("pin the conversation: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO p_00000000000000000000000000000001.chat_conversation_archives (conversation_id, archived_by) VALUES ($1, '00000000-0000-0000-0000-000000000007')`, archived); err != nil {
		t.Fatalf("archive the conversation: %v", err)
	}
	for _, reader := range []string{"00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000008"} {
		listing := readGroupedListing(t, pool, reader)
		if len(listing.Pinned.Conversations) != 0 {
			t.Fatalf("reader %s's pinned section = %v, want the archived pin left out", reader, listing.Pinned.Conversations)
		}
		seen := map[objectids.ConversationID]bool{}
		for _, group := range listing.DateGroups {
			for _, conversation := range group.Conversations {
				seen[conversation.ID] = true
			}
		}
		if seen[archived] || !seen[kept] {
			t.Fatalf("reader %s's date groups = %v, want %s and not %s", reader, seen, kept, archived)
		}
	}
}

// Client contract 1.10: an archived conversation is not the listing's
// selection. The listing leaves it out, so `selected_conversation_id` is
// null; an unarchived selection is named as before.
func TestGroupedListingSelectionIsNullForAnArchivedConversation(t *testing.T) {
	pool := newPinnedListingPool(t)
	selected := seedPinnedListingConversation(t, pool, "autotest_selected", false)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO p_00000000000000000000000000000001.chat_selected_conversations (user_id, conversation_id) VALUES ('00000000-0000-0000-0000-000000000007', $1)`, selected); err != nil {
		t.Fatalf("select the conversation: %v", err)
	}
	if got := readGroupedListing(t, pool, "00000000-0000-0000-0000-000000000007").SelectedConversationID; got == nil || *got != selected {
		t.Fatalf("selected_conversation_id = %v, want %s before the archive", got, selected)
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO p_00000000000000000000000000000001.chat_conversation_archives (conversation_id, archived_by) VALUES ($1, '00000000-0000-0000-0000-000000000008')`, selected); err != nil {
		t.Fatalf("archive the conversation: %v", err)
	}
	if got := readGroupedListing(t, pool, "00000000-0000-0000-0000-000000000007").SelectedConversationID; got != nil {
		t.Fatalf("selected_conversation_id = %s, want null for an archived conversation", *got)
	}
	if _, err := pool.Exec(context.Background(),
		`DELETE FROM p_00000000000000000000000000000001.chat_conversation_archives WHERE conversation_id = $1`, selected); err != nil {
		t.Fatal(err)
	}
	if got := readGroupedListing(t, pool, "00000000-0000-0000-0000-000000000007").SelectedConversationID; got == nil || *got != selected {
		t.Fatalf("selected_conversation_id = %v, want %s after the unarchive", got, selected)
	}
}

// Authorized readers share the project pin, regardless of its last pinner.
func TestGroupedListingPinsAreSharedByVisibleReaders(t *testing.T) {
	pool := newPinnedListingPool(t)
	pinned := seedPinnedListingConversation(t, pool, "autotest_pinned_by_7", true)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO centry.social_pins (entity, project_id, entity_id, user_id, created_at, updated_at) VALUES ('conversation', '00000000-0000-0000-0000-000000000001', $1, '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`,
		pinned); err != nil {
		t.Fatalf("pin the conversation: %v", err)
	}
	for _, reader := range []string{"00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000008"} {
		got := readGroupedListing(t, pool, reader).Pinned.Conversations
		if len(got) != 1 || got[0].ID != pinned {
			t.Fatalf("reader %s sees %v, want shared pin %s", reader, got, pinned)
		}
	}
}

// A pin on a DIFFERENT entity type is not a conversation pin. The table is
// shared with configurations, agents and toolkits, so the discriminator is
// load-bearing.
func TestGroupedListingIgnoresPinsOnOtherEntities(t *testing.T) {
	pool := newPinnedListingPool(t)
	conversation := seedPinnedListingConversation(t, pool, "autotest_not_pinned", true)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO centry.social_pins (entity, project_id, entity_id, user_id, created_at, updated_at) VALUES ('configuration', '00000000-0000-0000-0000-000000000001', $1, '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`,
		conversation); err != nil {
		t.Fatalf("pin a configuration: %v", err)
	}

	if got := readGroupedListing(t, pool, "00000000-0000-0000-0000-000000000007").Pinned.Conversations; len(got) != 0 {
		t.Errorf("pinned=%d, want 0 — the pin names a configuration, not this conversation", len(got))
	}
}

// The sidebar must be able to tell a published conversation from a private
// one, or "Make public" is offered forever.
func TestGroupedListingCarriesEachConversationsVisibility(t *testing.T) {
	pool := newPinnedListingPool(t)
	seedPinnedListingConversation(t, pool, "autotest_private", true)
	seedPinnedListingConversation(t, pool, "autotest_public", false)

	byName := map[string]bool{}
	for _, group := range readGroupedListing(t, pool, "00000000-0000-0000-0000-000000000007").DateGroups {
		for _, conversation := range group.Conversations {
			byName[conversation.Name] = conversation.IsPrivate
		}
	}
	if len(byName) != 2 {
		t.Fatalf("date groups carried %d conversations, want 2", len(byName))
	}
	if !byName["autotest_private"] {
		t.Error("the private conversation came back as public")
	}
	if byName["autotest_public"] {
		t.Error("the published conversation came back as private")
	}
}

// seedPinnedListingConversationAt seeds one conversation with the two
// timestamps the listing sorts and groups on. `updatedAt` is nil for a
// conversation nobody has revised — which is the state EVERY freshly created
// conversation is in, because the column is nullable and carries no default.
func seedPinnedListingConversationAt(t *testing.T, pool *pgxpool.Pool, name string, createdAt time.Time, updatedAt *time.Time) objectids.ConversationID {
	t.Helper()
	var id objectids.ConversationID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO p_00000000000000000000000000000001.chat_conversations (name, author_id, is_private, created_at, updated_at)
		 VALUES ($1, '00000000-0000-0000-0000-000000000001', TRUE, $2, $3) RETURNING id`,
		name, createdAt, updatedAt).Scan(&id); err != nil {
		t.Fatalf("seed %q: %v", name, err)
	}
	// Both readers participate; these tests isolate pin and ordering behavior.
	if _, err := pool.Exec(context.Background(), `INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at) VALUES ($1,'00000000-0000-0000-0000-000000000007',now() AT TIME ZONE 'UTC'),($1,'00000000-0000-0000-0000-000000000008',now() AT TIME ZONE 'UTC')`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// namesInDateGroups flattens the listing the sidebar renders: buckets in the
// order the answer lists them, rows in the order inside each bucket.
func namesInDateGroups(listing groupedListing) []string {
	names := make([]string, 0)
	for _, group := range listing.DateGroups {
		for _, conversation := range group.Conversations {
			names = append(names, conversation.Name)
		}
	}
	return names
}

// A conversation nobody has revised must still sort by WHEN IT WAS MADE.
//
// `updated_at` is nullable with no default, so every conversation starts life
// with NULL there. `ORDER BY c.updated_at DESC` made all of them compare equal
// AND sort above every revised row (PostgreSQL orders NULLs first descending),
// so the rail's order came back different on every request for the same data.
// The client re-sorts by `updated_at ?? created_at`, so the answer and the
// screen disagreed at random.
func TestGroupedListingOrdersNeverRevisedConversationsByCreationTime(t *testing.T) {
	pool := newPinnedListingPool(t)
	base := time.Now().UTC().Add(-2 * time.Hour)
	// Seeded oldest-first, so an answer that merely echoed insertion order
	// would fail: the listing must return them newest-first.
	seedPinnedListingConversationAt(t, pool, "autotest_order_oldest", base, nil)
	seedPinnedListingConversationAt(t, pool, "autotest_order_middle", base.Add(time.Minute), nil)
	seedPinnedListingConversationAt(t, pool, "autotest_order_newest", base.Add(2*time.Minute), nil)

	want := []string{"autotest_order_newest", "autotest_order_middle", "autotest_order_oldest"}
	// Read twice: the defect this covers was an UNSTABLE order, which one
	// reading can pass by luck.
	for attempt := 1; attempt <= 3; attempt++ {
		got := namesInDateGroups(readGroupedListing(t, pool, "00000000-0000-0000-0000-000000000007"))
		if len(got) != len(want) {
			t.Fatalf("reading %d carried %d conversations, want %d", attempt, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("reading %d ordered the rail %v, want %v", attempt, got, want)
			}
		}
	}
}

// A revised conversation is newer than one created after it but never touched.
//
// The grouping already reads `created_at` when `updated_at` is absent
// (`groupByDate`); the sort must read the same value, or the two halves of one
// answer describe two different orders.
func TestGroupedListingSortsARevisedConversationAboveANeverRevisedOne(t *testing.T) {
	pool := newPinnedListingPool(t)
	base := time.Now().UTC().Add(-2 * time.Hour)
	revisedAt := base.Add(30 * time.Minute)
	seedPinnedListingConversationAt(t, pool, "autotest_order_revised", base, &revisedAt)
	seedPinnedListingConversationAt(t, pool, "autotest_order_untouched", base.Add(10*time.Minute), nil)

	got := namesInDateGroups(readGroupedListing(t, pool, "00000000-0000-0000-0000-000000000007"))
	want := []string{"autotest_order_revised", "autotest_order_untouched"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("the rail order is %v, want %v — the revised conversation is the more recent one", got, want)
	}
}
