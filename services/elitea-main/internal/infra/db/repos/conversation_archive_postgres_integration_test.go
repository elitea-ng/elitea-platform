package repos

// Client contract 1.10: the conversation archive.
//
// The archive is the PROJECT's, as the conversation pin is (tenant
// chat_conversation_archives, one row per archived conversation). It takes
// the conversation out of every member's default list, and every row names
// who archived it and when. Any member who can see the conversation may
// unarchive it. Archive and unarchive re-deliver the row in the
// `changes_since` delta of every member who can see it, never as a
// tombstone, to a client that states `archived` (contract 1.10 or later).
// A client that does not state it (older than 1.10) gets an archive as an
// `access_lost` tombstone, and an unarchive as the row again.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// archiveList is one GET of project 1's conversation list as caller.
func archiveList(t *testing.T, pool *pgxpool.Pool, caller string, query url.Values) (int, pinSyncPage, string) {
	t.Helper()
	if query.Get("limit") == "" {
		query.Set("limit", "100")
	}
	handler := conversations.NewHandler(NewConversationsRepo(pool)).WithPool(pool)
	router := chi.NewRouter()
	router.Get("/{projectID}", handler.List)
	request := httptest.NewRequest(http.MethodGet, "/00000000-0000-0000-0000-000000000001?"+query.Encode(), nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{UserID: caller}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	var page pinSyncPage
	if recorder.Code == http.StatusOK {
		if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
	}
	return recorder.Code, page, recorder.Body.String()
}

func mustArchiveList(t *testing.T, pool *pgxpool.Pool, caller string, query url.Values) pinSyncPage {
	t.Helper()
	code, page, body := archiveList(t, pool, caller, query)
	if code != http.StatusOK {
		t.Fatalf("list as %s %v answered %d: %s", caller, query, code, body)
	}
	return page
}

// archiveRoute is one PUT (archive) or DELETE (unarchive) through the real
// handler and repository.
func archiveRoute(t *testing.T, pool *pgxpool.Pool, method, caller, conversationID string) (int, string) {
	t.Helper()
	handler := conversations.NewHandler(NewConversationsRepo(pool)).WithPool(pool)
	router := chi.NewRouter()
	router.Put("/{projectID}/{conversationID}", handler.Archive)
	router.Delete("/{projectID}/{conversationID}", handler.Unarchive)
	request := httptest.NewRequest(method, "/00000000-0000-0000-0000-000000000001/"+conversationID, nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{UserID: caller}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.String()
}

type archiveRow struct {
	by objectids.UserID
	at time.Time
}

func readArchive(t *testing.T, pool *pgxpool.Pool, id string) []archiveRow {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT archived_by, archived_at FROM p_00000000000000000000000000000001.chat_conversation_archives WHERE conversation_id = $1::uuid`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := []archiveRow{}
	for rows.Next() {
		var row archiveRow
		if err := rows.Scan(&row.by, &row.at); err != nil {
			t.Fatal(err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

// archivedBy reads a list row's `archived_by` as (id, name).
func archivedBy(t *testing.T, row map[string]any) (objectids.UserID, string) {
	t.Helper()
	by, ok := row["archived_by"].(map[string]any)
	if !ok {
		t.Fatalf("row %v has no archived_by object", row)
	}
	text, _ := by["id"].(string)
	id, err := objectids.ParseUserID(text)
	if err != nil {
		t.Fatalf("archived_by id %v: %v", by["id"], err)
	}
	name, _ := by["name"].(string)
	return id, name
}

// seedArchiveChats makes user 7's private conversation and a public one
// user 8 authored, both settled a minute ago. Users 7, 8 and 9 are members.
func seedArchiveChats(t *testing.T, pool *pgxpool.Pool) (repo *ConversationsRepo, private, public string, privateUUID string) {
	t.Helper()
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(9))
	repo = NewConversationsRepo(pool)
	numericID, conversationUUID, _ := seedConversationWithParticipant(t, repo, "hello")
	private = numericID
	if err := pool.QueryRow(context.Background(), `INSERT INTO p_00000000000000000000000000000001.chat_conversations (id, name, author_id, is_private, source, created_at)
		VALUES (gen_random_uuid(), 'team notes', '00000000-0000-0000-0000-000000000008', false, 'elitea', now() AT TIME ZONE 'UTC') RETURNING id::text`).Scan(&public); err != nil {
		t.Fatal(err)
	}
	backdate(t, pool, "p_00000000000000000000000000000001.chat_conversations", private, time.Minute)
	backdate(t, pool, "p_00000000000000000000000000000001.chat_conversations", public, time.Minute)
	return repo, private, public, conversationUUID
}

func TestConversationArchiveIsSharedByTheProjectAndNamesTheArchiver(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	_, private, public, _ := seedArchiveChats(t, pool)
	pins := NewCurrentSocialPinsRepository(pool)
	publicID := public

	if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000008"), "00000000-0000-0000-0000-000000000001", "conversation", publicID); err != nil {
		t.Fatalf("Pin: %v", err)
	}
	// User 7 archives user 8's public conversation.
	if code, body := archiveRoute(t, pool, http.MethodPut, "00000000-0000-0000-0000-000000000007", publicID); code != http.StatusOK || body != "{\"ok\":true}\n" {
		t.Fatalf("archive answered %d %q, want 200 {\"ok\":true}", code, body)
	}

	// The membership fixture's users carry the name "Pin user": the row names
	// the archiver with it.
	only := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000008", url.Values{"archived": {"only"}})
	if row := pinSyncRow(only, public); row == nil {
		t.Fatalf("user 8's archived list = %+v, want the public row", only.Rows)
	} else if id, name := archivedBy(t, row); id != objectids.UserIDFromTestNumber(7) || name != "Pin user" {
		t.Fatalf("archived_by = (%s, %q), want (7, \"Pin user\")", id, name)
	}
	if _, err := pool.Exec(context.Background(), `ALTER TABLE public.auth_core__user ADD COLUMN IF NOT EXISTS name text;
		INSERT INTO public.auth_core__user (id, name) VALUES ('00000000-0000-0000-0000-000000000007', 'Alice'), ('00000000-0000-0000-0000-000000000008', 'Bob'), ('00000000-0000-0000-0000-000000000009', 'Carol')
		ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name`); err != nil {
		t.Fatal(err)
	}

	// Every member sees the same archive: the default list leaves it out, the
	// counts agree, and `only` lists it with who, when and its pin.
	for _, member := range []string{"00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000008", "00000000-0000-0000-0000-000000000009"} {
		page := mustArchiveList(t, pool, member, url.Values{})
		if pinSyncRow(page, public) != nil {
			t.Fatalf("user %s's default list still has the archived row: %+v", member, page.Rows)
		}
		only := mustArchiveList(t, pool, member, url.Values{"archived": {"only"}})
		row := pinSyncRow(only, public)
		if only.Total != 1 || len(only.Rows) != 1 || row == nil || row["is_archived"] != true || row["is_pinned"] != true {
			t.Fatalf("user %s's archived=only = %+v, want the public row archived and still pinned", member, only)
		}
		if id, name := archivedBy(t, row); id != objectids.UserIDFromTestNumber(7) || name != "Alice" {
			t.Fatalf("user %s reads archived_by (%s, %q), want (7, Alice)", member, id, name)
		}
		if at, err := time.Parse(time.RFC3339Nano, row["archived_at"].(string)); err != nil || time.Since(at) > time.Minute {
			t.Fatalf("archived_at = %v (%v), want a recent RFC 3339 time", row["archived_at"], err)
		}
	}
	// A row that is not archived carries no archiver.
	both := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"archived": {"include"}})
	if r := pinSyncRow(both, private); both.Total != 2 || r == nil || r["is_archived"] != false || r["archived_by"] != nil || r["archived_at"] != nil {
		t.Fatalf("archived=include = %+v, want both rows and no archiver on the private one", both)
	}
	// `exclude` is the default spelled out; an unknown value is the default.
	for _, value := range []string{"exclude", "bogus"} {
		if p := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"archived": {value}}); pinSyncRow(p, public) != nil || p.Total != 1 {
			t.Fatalf("archived=%s = %+v, want the default list", value, p)
		}
	}

	// The pin is untouched by the archive.
	var pinned int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM centry.social_pins
		WHERE entity = 'conversation' AND project_id = '00000000-0000-0000-0000-000000000001' AND entity_id = $1`, public).Scan(&pinned); err != nil {
		t.Fatal(err)
	}
	if pinned != 1 {
		t.Fatalf("%d pin rows after the archive, want 1", pinned)
	}

	// Another member (user 9, not the archiver) unarchives it for everyone.
	if code, body := archiveRoute(t, pool, http.MethodDelete, "00000000-0000-0000-0000-000000000009", publicID); code != http.StatusOK {
		t.Fatalf("unarchive by user 9 answered %d: %s", code, body)
	}
	for _, member := range []string{"00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000008"} {
		if r := pinSyncRow(mustArchiveList(t, pool, member, url.Values{}), public); r == nil || r["is_archived"] != false {
			t.Fatalf("after user 9's unarchive user %s's row = %v", member, r)
		}
	}
}

func TestConversationArchiveIsIdempotentAndStampsOnlyAChange(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, _, public, _ := seedArchiveChats(t, pool)
	publicID := public
	before := syncAt(t, pool, "p_00000000000000000000000000000001.chat_conversations", public)

	if err := repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000007"), "00000000-0000-0000-0000-000000000001", publicID); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	first := readArchive(t, pool, public)
	stamped := syncAt(t, pool, "p_00000000000000000000000000000001.chat_conversations", public)
	if len(first) != 1 || first[0].by != objectids.UserIDFromTestNumber(7) || !stamped.After(before) {
		t.Fatalf("archive rows %v, sync_at %v -> %v: want one row by 7 and a new stamp", first, before, stamped)
	}
	backdate(t, pool, "p_00000000000000000000000000000001.chat_conversations", public, 30*time.Second)
	settled := syncAt(t, pool, "p_00000000000000000000000000000001.chat_conversations", public)

	// A repeated archive, by the same member or another, keeps the first
	// archive and stamps nothing.
	for _, user := range []string{"00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000008"} {
		if code, body := archiveRoute(t, pool, http.MethodPut, user, publicID); code != http.StatusOK {
			t.Fatalf("repeated archive by %s answered %d: %s", user, code, body)
		}
	}
	if again := readArchive(t, pool, public); len(again) != 1 || again[0] != first[0] {
		t.Fatalf("repeated archive rows = %v, want %v", again, first)
	}
	if after := syncAt(t, pool, "p_00000000000000000000000000000001.chat_conversations", public); !after.Equal(settled) {
		t.Fatalf("a repeated archive stamped the row: %v -> %v", settled, after)
	}

	// Unarchive removes and stamps; a repeated unarchive does neither.
	if err := repo.UnarchiveConversation(asUser("00000000-0000-0000-0000-000000000008"), "00000000-0000-0000-0000-000000000001", publicID); err != nil {
		t.Fatalf("Unarchive: %v", err)
	}
	if rows := readArchive(t, pool, public); len(rows) != 0 {
		t.Fatalf("archive rows after the unarchive = %v", rows)
	}
	if after := syncAt(t, pool, "p_00000000000000000000000000000001.chat_conversations", public); !after.After(settled) {
		t.Fatalf("the unarchive did not stamp the row")
	}
	backdate(t, pool, "p_00000000000000000000000000000001.chat_conversations", public, 30*time.Second)
	settled = syncAt(t, pool, "p_00000000000000000000000000000001.chat_conversations", public)
	if code, body := archiveRoute(t, pool, http.MethodDelete, "00000000-0000-0000-0000-000000000007", publicID); code != http.StatusOK {
		t.Fatalf("repeated unarchive answered %d: %s", code, body)
	}
	if after := syncAt(t, pool, "p_00000000000000000000000000000001.chat_conversations", public); !after.Equal(settled) {
		t.Fatalf("a repeated unarchive stamped the row: %v -> %v", settled, after)
	}
}

func TestConversationArchiveOfAnInvisibleConversationIs404(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, private, _, privateUUID := seedArchiveChats(t, pool)
	privateID := private

	// The UUID form resolves for a caller who can see it.
	if err := repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000007"), "00000000-0000-0000-0000-000000000001", privateUUID); err != nil {
		t.Fatalf("Archive by uuid: %v", err)
	}
	backdate(t, pool, "p_00000000000000000000000000000001.chat_conversations", private, 30*time.Second)
	before := syncAt(t, pool, "p_00000000000000000000000000000001.chat_conversations", private)

	// User 9 is a member but no participant of user 7's private conversation:
	// it can neither archive nor unarchive it.
	for _, call := range []func() error{
		func() error {
			return repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000009"), "00000000-0000-0000-0000-000000000001", privateID)
		},
		func() error {
			return repo.UnarchiveConversation(asUser("00000000-0000-0000-0000-000000000009"), "00000000-0000-0000-0000-000000000001", privateID)
		},
		func() error {
			return repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000007"), "00000000-0000-0000-0000-000000000001", "2147483647")
		},
		func() error {
			return repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000007"), "00000000-0000-0000-0000-000000000001", "not-an-id")
		},
	} {
		err := call()
		var refusal *apierr.APIError
		if !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound {
			t.Fatalf("archive refusal = %v, want the 404 access refusal", err)
		}
	}
	if code, _ := archiveRoute(t, pool, http.MethodDelete, "00000000-0000-0000-0000-000000000009", privateID); code != http.StatusNotFound {
		t.Fatalf("DELETE as user 9 answered %d, want 404", code)
	}
	if rows := readArchive(t, pool, private); len(rows) != 1 || rows[0].by != objectids.UserIDFromTestNumber(7) {
		t.Fatalf("a refused unarchive changed the archive: %v", rows)
	}
	if after := syncAt(t, pool, "p_00000000000000000000000000000001.chat_conversations", private); !after.Equal(before) {
		t.Fatalf("a refused call stamped the row: %v -> %v", before, after)
	}
	// User 9 is told nothing about the private archive either.
	if p := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000009", url.Values{"archived": {"only"}}); len(p.Rows) != 0 {
		t.Fatalf("user 9's archived list = %+v, want empty", p.Rows)
	}
}

func TestConversationArchiveReachesEveryMemberThroughTheDelta(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, private, public, _ := seedArchiveChats(t, pool)
	publicID := public

	// User 7's device and user 9 each finish a full sync of the default list.
	full := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"changes_since": {""}, "archived": {"exclude"}})
	if pinSyncRow(full, public) == nil || pinSyncRow(full, private) == nil {
		t.Fatalf("full sync = %+v, want both rows", full.Rows)
	}
	deviceB := full.NextCursor
	other := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000009", url.Values{"changes_since": {""}, "archived": {"exclude"}}).NextCursor
	private9 := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000009", url.Values{"changes_since": {""}, "archived": {"exclude"}})
	if pinSyncRow(private9, private) != nil {
		t.Fatalf("user 9 lists user 7's private conversation: %+v", private9.Rows)
	}

	// User 7 archives the public conversation and the private one.
	if err := repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000007"), "00000000-0000-0000-0000-000000000001", publicID); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if err := repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000007"), "00000000-0000-0000-0000-000000000001", private); err != nil {
		t.Fatalf("Archive private: %v", err)
	}
	for caller, cursor := range map[string]string{"00000000-0000-0000-0000-000000000007": deviceB, "00000000-0000-0000-0000-000000000009": other} {
		page := mustArchiveList(t, pool, caller, url.Values{"changes_since": {cursor}, "archived": {"exclude"}})
		r := pinSyncRow(page, public)
		if r == nil || r["is_archived"] != true {
			t.Fatalf("user %s's delta = %+v, want the public row with is_archived true", caller, page.Rows)
		}
		if id, _ := archivedBy(t, r); id != objectids.UserIDFromTestNumber(7) {
			t.Fatalf("user %s's delta names archiver %s, want 7", caller, id)
		}
		if len(page.Tombstones) != 0 {
			t.Fatalf("an archive wrote tombstones for user %s: %+v", caller, page.Tombstones)
		}
		if caller == "00000000-0000-0000-0000-000000000009" && pinSyncRow(page, private) != nil {
			t.Fatalf("user 9's delta mentions the private conversation: %+v", page.Rows)
		}
	}
	if total := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"changes_since": {deviceB}, "archived": {"exclude"}}).Total; total != 0 {
		t.Fatalf("delta total = %d, want 0 (both rows are out of the default list)", total)
	}
	// `archived` absent and `exclude` are the same list: the cursor is valid.
	if code, _, body := archiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"changes_since": {deviceB}}); code != http.StatusOK {
		t.Fatalf("the default cursor without archived answered %d: %s", code, body)
	}

	// A new device's full sync leaves the archived rows out of the default
	// list, and an `only` full sync has just them.
	if fresh := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"changes_since": {"0"}}); len(fresh.Rows) != 0 {
		t.Fatalf("a new full sync = %+v, want no rows", fresh.Rows)
	}
	archivedSync := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"changes_since": {"0"}, "archived": {"only"}})
	if pinSyncRow(archivedSync, public) == nil || pinSyncRow(archivedSync, private) == nil || archivedSync.Total != 2 {
		t.Fatalf("the archived full sync = %+v, want both rows", archivedSync)
	}

	// A cursor of another `archived` list is a 400.
	for _, value := range []string{"only", "include"} {
		code, _, body := archiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"changes_since": {deviceB}, "archived": {value}})
		if code != http.StatusBadRequest {
			t.Fatalf("the default cursor with archived=%s answered %d: %s, want 400", value, code, body)
		}
	}
	if code, _, _ := archiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"changes_since": {archivedSync.NextCursor}, "archived": {"exclude"}}); code != http.StatusBadRequest {
		t.Fatalf("the archived cursor on the default list answered %d, want 400", code)
	}

	// User 9 unarchives the public conversation: user 7's default list gets
	// the row back, and its archived list sees the row leave as a row
	// (is_archived false), not a tombstone.
	if err := repo.UnarchiveConversation(asUser("00000000-0000-0000-0000-000000000009"), "00000000-0000-0000-0000-000000000001", publicID); err != nil {
		t.Fatalf("Unarchive: %v", err)
	}
	if r := pinSyncRow(mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"changes_since": {deviceB}, "archived": {"exclude"}}), public); r == nil || r["is_archived"] != false || r["archived_by"] != nil {
		t.Fatalf("user 7's delta after the unarchive = %v", r)
	}
	gone := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000007", url.Values{"changes_since": {archivedSync.NextCursor}, "archived": {"only"}})
	if r := pinSyncRow(gone, public); r == nil || r["is_archived"] != false || len(gone.Tombstones) != 0 || gone.Total != 1 {
		t.Fatalf("the archived list's delta after the unarchive = %+v", gone)
	}
}

func TestDeletingAnArchivedConversationRemovesItsArchiveRow(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, private, public, privateUUID := seedArchiveChats(t, pool)
	if err := repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000007"), "00000000-0000-0000-0000-000000000001", privateUUID); err != nil {
		t.Fatal(err)
	}
	if err := repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000008"), "00000000-0000-0000-0000-000000000001", public); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Delete(asUser("00000000-0000-0000-0000-000000000007"), "00000000-0000-0000-0000-000000000001", privateUUID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if rows := readArchive(t, pool, private); len(rows) != 0 {
		t.Fatalf("%d archive rows outlived the conversation", len(rows))
	}
	if rows := readArchive(t, pool, public); len(rows) != 1 {
		t.Fatalf("the other conversation's archive rows = %v, want one", rows)
	}
}

// A client older than contract 1.10 states no `archived` and reads no
// `is_archived`. Its delta tells it of an archive with an `access_lost`
// tombstone, so the row leaves its list, and of an unarchive with the row.
func TestConversationArchiveReachesAPre110ClientAsATombstone(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, private, public, _ := seedArchiveChats(t, pool)
	publicID := public

	legacy := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000009", url.Values{"changes_since": {""}}).NextCursor
	stated := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000009", url.Values{"changes_since": {""}, "archived": {"exclude"}}).NextCursor
	if err := repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000007"), "00000000-0000-0000-0000-000000000001", publicID); err != nil {
		t.Fatalf("Archive: %v", err)
	}

	page := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000009", url.Values{"changes_since": {legacy}})
	if pinSyncRow(page, public) != nil {
		t.Fatalf("the pre-1.10 delta re-delivered the archived row: %+v", page.Rows)
	}
	if len(page.Tombstones) != 1 || page.Tombstones[0].ID != public || page.Tombstones[0].Reason != "access_lost" {
		t.Fatalf("the pre-1.10 delta tombstones = %+v, want one access_lost for %s", page.Tombstones, public)
	}
	if page.Total != 0 {
		t.Fatalf("the pre-1.10 delta total = %d, want 0", page.Total)
	}
	// The 1.10 client of the same list gets the row, not a tombstone.
	if got := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000009", url.Values{"changes_since": {stated}, "archived": {"exclude"}}); pinSyncRow(got, public) == nil ||
		pinSyncRow(got, public)["is_archived"] != true || len(got.Tombstones) != 0 {
		t.Fatalf("the 1.10 delta = %+v, want the archived row and no tombstone", got)
	}
	// The private conversation user 9 cannot see is in neither stream.
	for _, tomb := range page.Tombstones {
		if tomb.ID == private {
			t.Fatalf("user 9 is told about user 7's private conversation: %+v", page.Tombstones)
		}
	}

	// An unarchive is the row again.
	if err := repo.UnarchiveConversation(asUser("00000000-0000-0000-0000-000000000008"), "00000000-0000-0000-0000-000000000001", publicID); err != nil {
		t.Fatalf("Unarchive: %v", err)
	}
	back := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000009", url.Values{"changes_since": {page.NextCursor}})
	if r := pinSyncRow(back, public); r == nil || r["is_archived"] != false || len(back.Tombstones) != 0 {
		t.Fatalf("the pre-1.10 delta after the unarchive = %+v, want the row", back)
	}
}

// The `archived` filter narrows every page of a full sync, not only its
// first: a client that pages a full sync with a small limit gets exactly
// the rows of its list.
func TestConversationArchiveFullSyncNarrowsEveryPage(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(9))
	repo := NewConversationsRepo(pool)
	var all []string
	for i := 0; i < 7; i++ {
		var id string
		if err := pool.QueryRow(context.Background(), `INSERT INTO p_00000000000000000000000000000001.chat_conversations (id, name, author_id, is_private, source, created_at)
			VALUES (gen_random_uuid(), $1, '00000000-0000-0000-0000-000000000008', false, 'elitea', now() AT TIME ZONE 'UTC') RETURNING id::text`, "c"+strconv.Itoa(i)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		all = append(all, id)
	}
	// Archive every other one, then settle all of them a minute ago in an
	// interleaved order, so each page holds rows of both states.
	archived := map[string]bool{}
	for i, id := range all {
		if i%2 == 0 {
			if err := repo.ArchiveConversation(asUser("00000000-0000-0000-0000-000000000008"), "00000000-0000-0000-0000-000000000001", id); err != nil {
				t.Fatal(err)
			}
			archived[id] = true
		}
	}
	for i, id := range all {
		backdate(t, pool, "p_00000000000000000000000000000001.chat_conversations", id, time.Minute-time.Duration(i)*time.Second)
	}

	sync := func(query url.Values) (rows map[string]bool, tombstones int, pages int) {
		t.Helper()
		rows = map[string]bool{}
		cursor := ""
		for {
			q := url.Values{"changes_since": {cursor}, "limit": {"2"}}
			for key, values := range query {
				q[key] = values
			}
			page := mustArchiveList(t, pool, "00000000-0000-0000-0000-000000000009", q)
			pages++
			tombstones += len(page.Tombstones)
			for _, row := range page.Rows {
				rows[row["id"].(string)] = row["is_archived"] == true
			}
			cursor = page.NextCursor
			if !page.HasMore {
				return rows, tombstones, pages
			}
			if pages > 20 {
				t.Fatal("the full sync does not end")
			}
		}
	}
	for _, tc := range []struct {
		name         string
		query        url.Values
		wantArchived bool
	}{
		{"default stated", url.Values{"archived": {"exclude"}}, false},
		{"default unstated (pre-1.10)", url.Values{}, false},
		{"only", url.Values{"archived": {"only"}}, true},
	} {
		rows, tombstones, pages := sync(tc.query)
		if pages < 2 {
			t.Fatalf("%s: the full sync took %d page(s), want several", tc.name, pages)
		}
		if tombstones != 0 {
			t.Fatalf("%s: a full sync carried %d tombstone(s)", tc.name, tombstones)
		}
		want := 0
		for _, id := range all {
			if archived[id] == tc.wantArchived {
				want++
				if _, ok := rows[id]; !ok {
					t.Fatalf("%s: the full sync misses %s: %v", tc.name, id, rows)
				}
			}
		}
		if len(rows) != want {
			t.Fatalf("%s: the full sync has %d rows, want %d: %v", tc.name, len(rows), want, rows)
		}
		for id, isArchived := range rows {
			if isArchived != tc.wantArchived {
				t.Fatalf("%s: row %s is_archived = %v leaked into the list", tc.name, id, isArchived)
			}
		}
	}
}
