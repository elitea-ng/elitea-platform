package conversations

// The two listing filters the DeepWiki wiki chat drawer depends on:
// `?hidden=only` and `?mine=true`.
//
// AGAINST A REAL DATABASE, because both are SQL. The interesting behaviour is
// which rows come back, and a mock repository cannot answer that — List does
// not go through Repository at all, it builds its own statement against the
// pool.
//
// The schema here is a HAND-CUT SUBSET rather than the migration corpus: the
// statement under test touches two tables and two JSON paths, and standing up
// the ledgered tenant history for that would make this test a test of the
// migration runner. The columns are transcribed from
// migrations/tenant/0123_agent_chat_message_tables.sql.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatactivity/chatactivitytest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const listFiltersDatabaseURL = "ELITEA_TEST_DATABASE_URL"

func newListFiltersPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(listFiltersDatabaseURL))
	if databaseURL == "" {
		t.Skipf("set %s to run the conversation-listing integration test", listFiltersDatabaseURL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open PostgreSQL: %v", err)
	}
	name := fmt.Sprintf("elitea_list_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		adminPool.Close()
		t.Fatalf("create database: %v", err)
	}

	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		adminPool.Close()
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, cancelDrop := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancelDrop()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
		adminPool.Close()
	})

	if _, err := pool.Exec(ctx, `
CREATE SCHEMA p_1;
CREATE TABLE p_1.chat_conversations (
    id serial PRIMARY KEY,
    uuid uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    name varchar NOT NULL,
    is_private boolean NOT NULL DEFAULT TRUE,
    author_id integer NOT NULL,
    meta jsonb NOT NULL DEFAULT '{}'::jsonb,
    source varchar(64) NOT NULL DEFAULT 'elitea',
    created_at timestamp NOT NULL DEFAULT now(),
    updated_at timestamp
);
CREATE TABLE p_1.chat_participants(id serial PRIMARY KEY,entity_name text,entity_meta jsonb);
CREATE TABLE p_1.applications(id serial PRIMARY KEY,name text, meta jsonb);
CREATE TABLE p_1.application_versions(id serial PRIMARY KEY,application_id integer,agent_type text,instructions text);
CREATE TABLE p_1.elitea_tools(id serial PRIMARY KEY,name text,type text,settings jsonb);
CREATE TABLE p_1.entity_tool_mapping(id serial PRIMARY KEY,entity_version_id integer,entity_type text,tool_id integer);
CREATE TABLE p_1.chat_participant_mapping(conversation_id integer,participant_id integer);
-- tenant/0151: the project's conversation archive (client contract 1.10).
CREATE TABLE p_1.chat_conversation_archives (
    conversation_id integer PRIMARY KEY REFERENCES p_1.chat_conversations(id) ON DELETE CASCADE,
    archived_by bigint NOT NULL,
    archived_at timestamp NOT NULL DEFAULT now()
);
CREATE TABLE p_1.chat_message_group (
    id serial PRIMARY KEY,
    conversation_id integer NOT NULL REFERENCES p_1.chat_conversations(id)
);`); err != nil {
		t.Fatalf("create the listing fixture schema: %v", err)
	}
	// Client contract 1.12: the list rows read the activity columns.
	if _, err := pool.Exec(ctx, chatactivitytest.Schema("p_1")); err != nil {
		t.Fatalf("apply the activity fixture: %v", err)
	}
	// The list row's `is_pinned` (client contract 1.4) reads the project
	// pins, declared in the shared schema by shared/0064.
	shared, err := platformmigrations.Files.ReadFile("shared/0064_centry_social_pins.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(shared)); err != nil {
		t.Fatalf("apply shared/0064: %v", err)
	}
	return pool
}

// seedConversation inserts one row with the meta document the wiki chat store
// writes, so the filters are exercised against the shape they will meet.
func seedConversation(t *testing.T, pool *pgxpool.Pool, name, source string, author int, meta map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO p_1.chat_conversations (name, author_id, meta, source, created_at) VALUES ($1, $2, $3::jsonb, $4, now() AT TIME ZONE 'UTC')`,
		name, author, string(encoded), source); err != nil {
		t.Fatalf("seed %q: %v", name, err)
	}
	if _, err := pool.Exec(context.Background(), `WITH participant AS (
 INSERT INTO p_1.chat_participants(entity_name,entity_meta) VALUES ('user',jsonb_build_object('id',$1::integer)) RETURNING id)
 INSERT INTO p_1.chat_participant_mapping SELECT c.id,p.id FROM p_1.chat_conversations c CROSS JOIN participant p WHERE c.name=$2`, author, name); err != nil {
		t.Fatal(err)
	}
}

func wikiMeta(toolkitID int) map[string]any {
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

	request := httptest.NewRequest(http.MethodGet, "/1?"+query, nil)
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
	seedConversation(t, pool, "an ordinary chat", "elitea", 7, map[string]any{})
	seedConversation(t, pool, "my wiki chat", "deepwiki", 7, wikiMeta(42))
	seedConversation(t, pool, "my other wiki's chat", "deepwiki", 7, wikiMeta(43))
	seedConversation(t, pool, "somebody else's wiki chat", "deepwiki", 8, wikiMeta(42))
	seedConversation(t, pool, "a support conversation", "support", 7,
		map[string]any{"is_hidden": true, "conversation_type": "support"})
}

// THE RULE THAT KEEPS WIKI CHATS OUT OF THE CHAT LIST. It is the default and
// it is unchanged by this feature — every existing caller sends no `hidden`
// parameter at all.
func TestTheDefaultListingStillExcludesHiddenConversations(t *testing.T) {
	pool := newListFiltersPool(t)
	seedTheListingCorpus(t, pool)

	got := listNames(t, pool, "", "7")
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
		"source=deepwiki&entity_name=toolkit&entity_meta_id=42&hidden=only&mine=true", "7")
	if fmt.Sprint(got) != fmt.Sprint([]string{"my wiki chat"}) {
		t.Fatalf("the drawer's query returned %v, want my wiki chat alone", got)
	}
}

// The mine filter cannot widen the shared private-conversation restriction.
func TestMineExcludesAnotherMembersConversations(t *testing.T) {
	pool := newListFiltersPool(t)
	seedTheListingCorpus(t, pool)

	withoutMine := listNames(t, pool,
		"source=deepwiki&entity_name=toolkit&entity_meta_id=42&hidden=only", "7")
	if len(withoutMine) != 1 {
		t.Fatalf("without mine=true the listing returned %v, want only the caller's private chat", withoutMine)
	}
	withMine := listNames(t, pool,
		"source=deepwiki&entity_name=toolkit&entity_meta_id=42&hidden=only&mine=true", "7")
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
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/1?hidden=only&mine=true", nil))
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
		got := listNames(t, pool, "hidden="+value, "7")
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
	seedConversation(t, pool, "a local work thread", LocalWorkSource, 7, map[string]any{})

	if got := listNames(t, pool, "", "7"); fmt.Sprint(got) != fmt.Sprint([]string{"an ordinary chat"}) {
		t.Fatalf("the default listing returned %v, want the ordinary chat alone", got)
	}
	if got := listNames(t, pool, "source=local_work", "7"); fmt.Sprint(got) != fmt.Sprint([]string{"a local work thread"}) {
		t.Fatalf("source=local_work returned %v, want the local work thread alone", got)
	}
	if got := listNames(t, pool, "source=elitea", "7"); fmt.Sprint(got) != fmt.Sprint([]string{"an ordinary chat"}) {
		t.Fatalf("source=elitea returned %v", got)
	}
}
