package conversations

// The two listing filters the DeepWiki wiki chat drawer depends on:
// `?hidden=only` and `?mine=true`.
//
// AGAINST A REAL DATABASE, because both are SQL. The interesting behaviour is
// which rows come back, and a mock repository cannot answer that — List does
// not go through Repository at all, it builds its own statement against the
// pool.
//
// The schema is the converted catalog (dbtest), with GUID conversation ids.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// newListFiltersPool is a private database cloned from the converted catalog.
// The default project (project 1) is the project under test.
func newListFiltersPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}

// testProject is the project of these tests, as a route and a column take it.
var testProject = dbtest.DefaultProject.String()

// toolkitText is the text of the toolkit id of test number n.
func toolkitText(n uint64) string { return objectids.ToolkitIDFromTestNumber(n).String() }

// seedConversation inserts one row with the meta document the wiki chat store
// writes, so the filters are exercised against the shape they will meet.
func seedConversation(t *testing.T, pool *pgxpool.Pool, name, source string, author objectids.UserID, meta map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO p_00000000000000000000000000000001.chat_conversations (name, author_id, meta, source, created_at) VALUES ($1, $2, $3::jsonb, $4, now() AT TIME ZONE 'UTC')`,
		name, author, string(encoded), source); err != nil {
		t.Fatalf("seed %q: %v", name, err)
	}
	if _, err := pool.Exec(context.Background(), `WITH participant AS (
 INSERT INTO p_00000000000000000000000000000001.chat_participants(entity_name,entity_meta) VALUES ('user',jsonb_build_object('id',$1::uuid)) RETURNING id)
 INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at) SELECT c.id,p.id,now() AT TIME ZONE 'UTC' FROM p_00000000000000000000000000000001.chat_conversations c CROSS JOIN participant p WHERE c.name=$2`, author, name); err != nil {
		t.Fatal(err)
	}
}

func wikiMeta(toolkitID string) map[string]any {
	return map[string]any{
		"is_hidden":         true,
		"conversation_type": "deepwiki",
		"single_participant": map[string]any{
			"entity_name": "toolkit",
			"entity_meta": map[string]any{"id": toolkitID},
		},
	}
}

// listNames drives GET / with the given query string and returns the names it
// answered with, in order.
func listNames(t *testing.T, pool *pgxpool.Pool, query string, callerID string) []string {
	t.Helper()
	handler := NewHandler(nil).WithPool(pool)
	router := chi.NewRouter()
	router.Get("/{projectID}", handler.List)

	request := httptest.NewRequest(http.MethodGet, "/"+testProject+"?"+query, nil)
	if callerID != "" {
		request = request.WithContext(
			auth.ContextWithUser(request.Context(), auth.User{UserID: callerID}))
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("listing answered %d: %s", recorder.Code, recorder.Body.String())
	}

	var payload struct {
		Rows []struct {
			Name string `json:"name"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	names := make([]string, 0, len(payload.Rows))
	for _, row := range payload.Rows {
		names = append(names, row.Name)
	}
	return names
}

func seedTheListingCorpus(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedConversation(t, pool, "an ordinary chat", "elitea", objectids.UserIDFromTestNumber(7), map[string]any{})
	seedConversation(t, pool, "my wiki chat", "deepwiki", objectids.UserIDFromTestNumber(7), wikiMeta(toolkitText(42)))
	seedConversation(t, pool, "my other wiki's chat", "deepwiki", objectids.UserIDFromTestNumber(7), wikiMeta(toolkitText(43)))
	seedConversation(t, pool, "somebody else's wiki chat", "deepwiki", objectids.UserIDFromTestNumber(8), wikiMeta(toolkitText(42)))
	seedConversation(t, pool, "a support conversation", "support", objectids.UserIDFromTestNumber(7),
		map[string]any{"is_hidden": true, "conversation_type": "support"})
}

// THE RULE THAT KEEPS WIKI CHATS OUT OF THE CHAT LIST. It is the default and
// it is unchanged by this feature — every existing caller sends no `hidden`
// parameter at all.
func TestTheDefaultListingStillExcludesHiddenConversations(t *testing.T) {
	pool := newListFiltersPool(t)
	seedTheListingCorpus(t, pool)

	got := listNames(t, pool, "", "00000000-0000-0000-0000-000000000007")
	if fmt.Sprint(got) != fmt.Sprint([]string{"an ordinary chat"}) {
		t.Fatalf("the default listing returned %v, want the ordinary chat alone", got)
	}
}

// And the drawer's own query: this toolkit's hidden deepwiki conversations,
// mine only.
func TestTheDrawersQueryReturnsThisToolkitsOwnConversations(t *testing.T) {
	pool := newListFiltersPool(t)
	seedTheListingCorpus(t, pool)

	got := listNames(t, pool,
		"source=deepwiki&entity_name=toolkit&entity_meta_id="+toolkitText(42)+"&hidden=only&mine=true", "00000000-0000-0000-0000-000000000007")
	if fmt.Sprint(got) != fmt.Sprint([]string{"my wiki chat"}) {
		t.Fatalf("the drawer's query returned %v, want my wiki chat alone", got)
	}
}

// The mine filter cannot widen the shared private-conversation restriction.
func TestMineExcludesAnotherMembersConversations(t *testing.T) {
	pool := newListFiltersPool(t)
	seedTheListingCorpus(t, pool)

	withoutMine := listNames(t, pool,
		"source=deepwiki&entity_name=toolkit&entity_meta_id="+toolkitText(42)+"&hidden=only", "00000000-0000-0000-0000-000000000007")
	if len(withoutMine) != 1 {
		t.Fatalf("without mine=true the listing returned %v, want only the caller's private chat", withoutMine)
	}
	withMine := listNames(t, pool,
		"source=deepwiki&entity_name=toolkit&entity_meta_id="+toolkitText(42)+"&hidden=only&mine=true", "00000000-0000-0000-0000-000000000007")
	for _, name := range withMine {
		if name == "somebody else's wiki chat" {
			t.Fatalf("mine=true returned another member's conversation: %v", withMine)
		}
	}
}

// An unauthenticated caller cannot narrow to itself. Ignoring the filter would
// hand it EVERY member's conversations, which is how a privacy control becomes
// a no-op.
func TestMineAnswersNothingWithoutACaller(t *testing.T) {
	pool := newListFiltersPool(t)
	seedTheListingCorpus(t, pool)

	handler := NewHandler(nil).WithPool(pool)
	router := chi.NewRouter()
	router.Get("/{projectID}", handler.List)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/"+testProject+"?hidden=only&mine=true", nil))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("missing actor returned %d", recorder.Code)
	}

}

// A value that is not `only` takes the default. Reading "anything truthy" as
// "include hidden" would put every support transcript into the chat list.
func TestAnUnknownHiddenValueTakesTheDefault(t *testing.T) {
	pool := newListFiltersPool(t)
	seedTheListingCorpus(t, pool)

	for _, value := range []string{"true", "1", "yes", "include", ""} {
		got := listNames(t, pool, "hidden="+value, "00000000-0000-0000-0000-000000000007")
		if fmt.Sprint(got) != fmt.Sprint([]string{"an ordinary chat"}) {
			t.Fatalf("hidden=%q returned %v, want the ordinary chat alone", value, got)
		}
	}
}

// Local work threads (LocalWorkSource) are left out of an unfiltered listing —
// the web cannot continue them — and come back only when `source=local_work`
// asks for them by name. `total` counts the same rows the page carries.
func TestTheDefaultListingLeavesOutLocalWorkThreads(t *testing.T) {
	pool := newListFiltersPool(t)
	seedTheListingCorpus(t, pool)
	seedConversation(t, pool, "a local work thread", LocalWorkSource, objectids.UserIDFromTestNumber(7), map[string]any{})

	if got := listNames(t, pool, "", "00000000-0000-0000-0000-000000000007"); fmt.Sprint(got) != fmt.Sprint([]string{"an ordinary chat"}) {
		t.Fatalf("the default listing returned %v, want the ordinary chat alone", got)
	}
	if got := listNames(t, pool, "source=local_work", "00000000-0000-0000-0000-000000000007"); fmt.Sprint(got) != fmt.Sprint([]string{"a local work thread"}) {
		t.Fatalf("source=local_work returned %v, want the local work thread alone", got)
	}
	if got := listNames(t, pool, "source=elitea", "00000000-0000-0000-0000-000000000007"); fmt.Sprint(got) != fmt.Sprint([]string{"an ordinary chat"}) {
		t.Fatalf("source=elitea returned %v", got)
	}
}
