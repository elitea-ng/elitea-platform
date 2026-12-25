package conversations

// The conversation-list delta (`changes_since`, ADR-0025 WP6) through the real
// List handler, against chat tables built by the tenant migrations themselves
// (0123, which declares them, and 0144, which installs the sync triggers) in a
// private database. What is under test is per-caller: which rows and which
// tombstones a given user is told about.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/changesync"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func newChangesPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}

// seedCounter numbers the conversations of the tests in creation order: the
// ids are GUIDs, and nothing here may rely on the database to order them.
var seedCounter atomic.Uint64

// seedChat creates a conversation authored by `author` with each of `users` as
// a user participant, and returns its id.
func seedChat(t *testing.T, pool *pgxpool.Pool, name string, private bool, author objectids.UserID, users ...objectids.UserID) objectids.ConversationID {
	t.Helper()
	ctx := context.Background()
	id := objectids.ConversationIDFromTestNumber(1000 + seedCounter.Add(1))
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.chat_conversations (id, name, is_private, author_id, created_at)
		VALUES ($1, $2, $3, $4, now() AT TIME ZONE 'UTC')`, id, name, private, author); err != nil {
		t.Fatal(err)
	}
	for _, user := range users {
		if _, err := pool.Exec(ctx, `WITH participant AS (
			INSERT INTO p_00000000000000000000000000000001.chat_participants (entity_name, entity_meta)
			VALUES ('user', jsonb_build_object('id', $1::uuid)) RETURNING id)
			INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at)
			SELECT $2, id, now() AT TIME ZONE 'UTC' FROM participant`, user, id); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// deleteChat deletes a conversation the way ConversationsRepo.Delete does:
// mappings first, under the sync cascade, in one transaction.
func deleteChat(t *testing.T, pool *pgxpool.Pool, id objectids.ConversationID) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{
		`SELECT set_config('elitea.sync_cascade', 'conversation', true)`,
		`DELETE FROM p_00000000000000000000000000000001.chat_participant_mapping WHERE conversation_id = $1`,
		`DELETE FROM p_00000000000000000000000000000001.chat_message_group WHERE conversation_id = $1`,
		`DELETE FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1`,
	} {
		args := []any{id}
		if statement[0] == 'S' {
			args = nil
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// pageTombstone is a tombstone as the wire carries it: the conversation GUID as
// text in `id`.
type pageTombstone struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type changesPage struct {
	Total      int              `json:"total"`
	Rows       []map[string]any `json:"rows"`
	Tombstones []pageTombstone  `json:"tombstones"`
	NextCursor string           `json:"next_cursor"`
	HasMore    bool             `json:"has_more"`
}

func listRaw(t *testing.T, pool *pgxpool.Pool, query url.Values, caller string) (int, []byte) {
	t.Helper()
	handler := NewHandler(nil).WithPool(pool)
	router := chi.NewRouter()
	router.Get("/{projectID}", handler.List)
	request := httptest.NewRequest(http.MethodGet, "/"+testProject+"?"+query.Encode(), nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{UserID: caller}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.Bytes()
}

func listChanges(t *testing.T, pool *pgxpool.Pool, cursor string, caller string, extra url.Values) changesPage {
	t.Helper()
	query := url.Values{"changes_since": {cursor}}
	for key, values := range extra {
		query[key] = values
	}
	code, body := listRaw(t, pool, query, caller)
	if code != http.StatusOK {
		t.Fatalf("delta answered %d: %s", code, body)
	}
	var page changesPage
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func rowIDs(page changesPage) []string {
	ids := []string{}
	for _, row := range page.Rows {
		ids = append(ids, row["id"].(string))
	}
	sort.Strings(ids)
	return ids
}

// idTexts is the sorted text of the given conversation ids.
func idTexts(ids ...objectids.ConversationID) []string {
	texts := make([]string, 0, len(ids))
	for _, id := range ids {
		texts = append(texts, id.String())
	}
	sort.Strings(texts)
	return texts
}

func tombstonesByID(page changesPage) map[string]string {
	reasons := map[string]string{}
	for _, tomb := range page.Tombstones {
		reasons[tomb.ID] = tomb.Reason
	}
	return reasons
}

func TestConversationDeltaLegacyResponseIsUnchanged(t *testing.T) {
	pool := newChangesPool(t)
	seedChat(t, pool, "mine", true, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(7))
	code, body := listRaw(t, pool, url.Values{}, "00000000-0000-0000-0000-000000000007")
	if code != http.StatusOK {
		t.Fatalf("legacy list answered %d", code)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys["total"] == nil || keys["rows"] == nil {
		t.Fatalf("legacy envelope keys changed: %s", body)
	}
	var rows []map[string]json.RawMessage
	_ = json.Unmarshal(keys["rows"], &rows)
	// Fifteen keys: the seven of the legacy row, `is_pinned` (client
	// contract 1.4), `workspace_executor` (client contract 1.8),
	// `is_archived` (client contract 1.10), `uuid` and `source` (client
	// contract 1.11), and `activity`, `last_activity_at` and `unread`
	// (client contract 1.12), all additive. `forked_from` is present only on
	// a fork.
	if len(rows) != 1 || len(rows[0]) != 15 || string(rows[0]["unread"]) != "false" || rows[0]["activity"] == nil || rows[0]["sync_at"] != nil || string(rows[0]["is_pinned"]) != "false" ||
		string(rows[0]["workspace_executor"]) != `"local"` || string(rows[0]["is_archived"]) != "false" ||
		string(rows[0]["source"]) != `"elitea"` || len(rows[0]["uuid"]) != 38 || rows[0]["forked_from"] != nil {
		t.Fatalf("legacy row shape changed: %s", body)
	}
}

// TestConversationListCarriesTheProjectPin pins client contract 1.4's
// `is_pinned` on the list row, in the legacy page and the delta alike: true
// exactly when the project holds a conversation pin for the row, never for a
// pin of another entity type or another project with the same id, and never
// with the pinner's identity.
func TestConversationListCarriesTheProjectPin(t *testing.T) {
	pool := newChangesPool(t)
	pinned := seedChat(t, pool, "pinned", true, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(7))
	samePinOtherType := seedChat(t, pool, "a prompt pin with my id", true, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(7))
	samePinOtherProject := seedChat(t, pool, "pinned in project 2", true, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(7))
	plain := seedChat(t, pool, "plain", true, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(7))
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO centry.social_pins (entity, user_id, project_id, entity_id, created_at, updated_at) VALUES
		('conversation', '00000000-0000-0000-0000-000000000008', $4, $1, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'), ('prompt', '00000000-0000-0000-0000-000000000007', $4, $2, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'), ('conversation', '00000000-0000-0000-0000-000000000007', $5, $3, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`,
		pinned, samePinOtherType, samePinOtherProject, dbtest.DefaultProject, objectids.ProjectIDFromTestNumber(2)); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{pinned.String(): true, samePinOtherType.String(): false, samePinOtherProject.String(): false, plain.String(): false}
	check := func(label string, rows []map[string]any) {
		t.Helper()
		if len(rows) != len(want) {
			t.Fatalf("%s: %d rows, want %d", label, len(rows), len(want))
		}
		for _, row := range rows {
			id := row["id"].(string)
			flag, ok := row["is_pinned"].(bool)
			if !ok || flag != want[id] {
				t.Errorf("%s: conversation %s is_pinned = %#v, want %v", label, id, row["is_pinned"], want[id])
			}
			for key := range row {
				if key == "pinned_by" || key == "pin_user_id" || key == "user_id" {
					t.Errorf("%s: row carries the pinner (%s)", label, key)
				}
			}
		}
	}
	code, body := listRaw(t, pool, url.Values{"limit": {"100"}}, "00000000-0000-0000-0000-000000000007")
	if code != http.StatusOK {
		t.Fatalf("legacy list answered %d: %s", code, body)
	}
	var legacy changesPage
	if err := json.Unmarshal(body, &legacy); err != nil {
		t.Fatal(err)
	}
	check("legacy", legacy.Rows)
	check("delta", listChanges(t, pool, "", "00000000-0000-0000-0000-000000000007", nil).Rows)
}

func TestConversationDeltaVisibilityParityAndPaging(t *testing.T) {
	pool := newChangesPool(t)
	ids := []objectids.ConversationID{
		seedChat(t, pool, "public", false, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8)),
		seedChat(t, pool, "mine", true, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(7)),
		seedChat(t, pool, "theirs private", true, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8)),
		seedChat(t, pool, "shared with me", true, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(7)),
	}
	// Settle every row so a one-row page can walk them.
	if _, err := pool.Exec(context.Background(), `SET session_replication_role = replica;
		UPDATE p_00000000000000000000000000000001.chat_conversations c SET sync_at = clock_timestamp() - interval '1 hour' * (10 - ranked.n) FROM (SELECT id, row_number() OVER (ORDER BY id) AS n FROM p_00000000000000000000000000000001.chat_conversations) ranked WHERE ranked.id = c.id;
		RESET session_replication_role`); err != nil {
		t.Fatal(err)
	}

	var all []string
	cursor := ""
	for i := 0; i < 10; i++ {
		page := listChanges(t, pool, cursor, "00000000-0000-0000-0000-000000000007", url.Values{"limit": {"1"}})
		all = append(all, rowIDs(page)...)
		cursor = page.NextCursor
		if page.Total != 3 {
			t.Fatalf("total = %d, want the 3 conversations user 7 can list", page.Total)
		}
		if !page.HasMore {
			break
		}
	}
	sort.Strings(all)
	want := idTexts(ids[0], ids[1], ids[3])
	if fmt.Sprint(all) != fmt.Sprint(want) {
		t.Fatalf("paged delta = %v, want %v (never the private conversation user 7 is not in)", all, want)
	}

	// Every delta row is also in the legacy list for the same caller.
	code, body := listRaw(t, pool, url.Values{"limit": {"100"}}, "00000000-0000-0000-0000-000000000007")
	if code != http.StatusOK {
		t.Fatal(code)
	}
	var legacy changesPage
	_ = json.Unmarshal(body, &legacy)
	if fmt.Sprint(rowIDs(legacy)) != fmt.Sprint(want) {
		t.Fatalf("legacy list %v and delta %v disagree", rowIDs(legacy), want)
	}
}

func TestConversationDeltaTombstonesArePerCaller(t *testing.T) {
	pool := newChangesPool(t)
	public := seedChat(t, pool, "public", false, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8))
	private := seedChat(t, pool, "private", true, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(9))
	turnedPrivate := seedChat(t, pool, "turned private", false, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8))
	hidden := seedChat(t, pool, "to hide", true, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(7))
	leftBy9 := seedChat(t, pool, "nine leaves", true, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(9))

	start7 := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000007", nil).NextCursor
	start9 := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000009", nil).NextCursor
	startHiddenOnly := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000007", url.Values{"hidden": {"only"}}).NextCursor

	deleteChat(t, pool, public)
	deleteChat(t, pool, private)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.chat_conversations SET is_private = true WHERE id = $1`, turnedPrivate); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.chat_conversations SET meta = '{"is_hidden": true}' WHERE id = $1`, hidden); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM p_00000000000000000000000000000001.chat_participant_mapping m USING p_00000000000000000000000000000001.chat_participants p
		WHERE m.participant_id = p.id AND m.conversation_id = $1 AND p.entity_meta->>'id' = '00000000-0000-0000-0000-000000000009'`, leftBy9); err != nil {
		t.Fatal(err)
	}

	got7 := tombstonesByID(listChanges(t, pool, start7, "00000000-0000-0000-0000-000000000007", nil))
	want7 := map[string]string{
		public.String():        changesync.ReasonDeleted,
		turnedPrivate.String(): changesync.ReasonAccessLost,
		hidden.String():        changesync.ReasonAccessLost,
	}
	if fmt.Sprint(got7) != fmt.Sprint(want7) {
		t.Fatalf("user 7 tombstones = %v, want %v (no word of the private conversation it was never in)", got7, want7)
	}

	page9 := listChanges(t, pool, start9, "00000000-0000-0000-0000-000000000009", nil)
	got9 := tombstonesByID(page9)
	want9 := map[string]string{
		public.String():        changesync.ReasonDeleted,
		private.String():       changesync.ReasonDeleted,
		turnedPrivate.String(): changesync.ReasonAccessLost,
		leftBy9.String():       changesync.ReasonAccessLost,
	}
	if fmt.Sprint(got9) != fmt.Sprint(want9) {
		t.Fatalf("user 9 tombstones = %v, want %v", got9, want9)
	}

	// The author of the conversation turned private still sees it as a row,
	// and a conversation that left the default list entered `hidden=only`.
	onlyHidden := listChanges(t, pool, startHiddenOnly, "00000000-0000-0000-0000-000000000007", url.Values{"hidden": {"only"}})
	if ids := rowIDs(onlyHidden); fmt.Sprint(ids) != fmt.Sprint(idTexts(hidden)) {
		t.Fatalf("hidden=only delta rows = %v, want the newly hidden conversation", ids)
	}
	author := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000008", nil)
	found := false
	for _, id := range rowIDs(author) {
		found = found || id == turnedPrivate.String()
	}
	if !found || tombstonesByID(author)[turnedPrivate.String()] != "" {
		t.Fatalf("the author of the private conversation must keep it as a row: %+v", author)
	}
}

func TestConversationDeltaRefusesForeignAndExpiredCursors(t *testing.T) {
	pool := newChangesPool(t)
	seedChat(t, pool, "mine", true, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(7))
	page := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000007", nil)

	code, body := listRaw(t, pool, url.Values{"changes_since": {page.NextCursor}, "hidden": {"only"}}, "00000000-0000-0000-0000-000000000007")
	if code != http.StatusBadRequest || !jsonHasError(body, changesync.CodeInvalidCursor) {
		t.Fatalf("a cursor under another filter answered %d %s, want 400 invalid_sync_cursor", code, body)
	}

	var now time.Time
	if err := pool.QueryRow(context.Background(), `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	expired := changesync.Encode(changesync.Cursor{
		Stream: changesync.StreamConversations,
		Scope:  conversationScope(testProject+"/"+changesync.FilterDigest(url.Values{}, conversationFilterParams...), false),
		Tombs:  changesync.Position{At: now.Add(-changesync.TombstoneRetention - time.Minute)},
	})
	code, body = listRaw(t, pool, url.Values{"changes_since": {expired}}, "00000000-0000-0000-0000-000000000007")
	if code != http.StatusGone || !jsonHasError(body, changesync.CodeCursorExpired) {
		t.Fatalf("a back-dated cursor answered %d %s, want 410 sync_cursor_expired", code, body)
	}
}

func jsonHasError(body []byte, code string) bool {
	var payload changesync.ErrorBody
	return json.Unmarshal(body, &payload) == nil && payload.Error == code
}

// TestConversationDeltaPrivateThenDeletedWhileOffline: a member who synced a
// public conversation, then went offline while it was made private and
// deleted, must still be told to drop it. Its access_private marker can no
// longer join a live conversation, and its private deletion tombstone names
// neither the member as author nor as a former participant.
func TestConversationDeltaPrivateThenDeletedWhileOffline(t *testing.T) {
	pool := newChangesPool(t)
	withdrawn := seedChat(t, pool, "public, then withdrawn", false, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8))
	neverPublic := seedChat(t, pool, "always private", true, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8))

	first := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000007", nil)
	if fmt.Sprint(rowIDs(first)) != fmt.Sprint(idTexts(withdrawn)) {
		t.Fatalf("member 7 first sync rows = %v, want the public conversation", rowIDs(first))
	}

	if _, err := pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.chat_conversations SET is_private = true WHERE id = $1`, withdrawn); err != nil {
		t.Fatal(err)
	}
	deleteChat(t, pool, withdrawn)
	deleteChat(t, pool, neverPublic)

	got := tombstonesByID(listChanges(t, pool, first.NextCursor, "00000000-0000-0000-0000-000000000007", nil))
	want := map[string]string{withdrawn.String(): changesync.ReasonDeleted}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("member 7 tombstones = %v, want %v (and no word of the never-public conversation)", got, want)
	}
}

// grantProjectAdmin installs the minimal role projection chatauthority reads
// and makes user an admin of project 1 (or withdraws it).
func setProjectAdmin(t *testing.T, pool *pgxpool.Pool, user objectids.UserID, admin bool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.auth_core__project_role (id, project_id, name)
		VALUES ('00000000-0000-0000-0000-000000000001', $1, 'admin') ON CONFLICT DO NOTHING`, dbtest.DefaultProject); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.auth_core__user (id, email, name) VALUES ($1::uuid, 'user' || $1::text || '@example.test', 'user')
		ON CONFLICT (id) DO NOTHING`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__project_user_role WHERE user_id = $1`, user); err != nil {
		t.Fatal(err)
	}
	if admin {
		if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
			SELECT $2, $1, id FROM public.auth_core__project_role WHERE project_id = $2 AND name = 'admin'`, user, dbtest.DefaultProject); err != nil {
			t.Fatal(err)
		}
	}
}

// TestConversationDeltaRoleChangeForcesAResync: an admin lists every private
// conversation that has a user participant. Losing (or gaining) admin writes
// no tombstone — nothing in the chat tables changed — so a cursor issued
// under the other role must not keep advancing: it answers 410 and the client
// resyncs, dropping the private conversations it can no longer see.
func TestConversationDeltaRoleChangeForcesAResync(t *testing.T) {
	pool := newChangesPool(t)
	setProjectAdmin(t, pool, objectids.UserIDFromTestNumber(5), true)
	private := seedChat(t, pool, "someone else's private", true, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(8))

	asAdmin := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000005", nil)
	if fmt.Sprint(rowIDs(asAdmin)) != fmt.Sprint(idTexts(private)) {
		t.Fatalf("admin full sync rows = %v, want the private conversation", rowIDs(asAdmin))
	}

	setProjectAdmin(t, pool, objectids.UserIDFromTestNumber(5), false)
	code, body := listRaw(t, pool, url.Values{"changes_since": {asAdmin.NextCursor}}, "00000000-0000-0000-0000-000000000005")
	if code != http.StatusGone || !jsonHasError(body, changesync.CodeCursorExpired) {
		t.Fatalf("a cursor issued while admin answered %d %s after demotion, want 410 sync_cursor_expired", code, body)
	}
	if again := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000005", nil); len(again.Rows) != 0 {
		t.Fatalf("the resync after demotion still lists %v", rowIDs(again))
	}

	// And the reverse: a cursor from before a promotion cannot hide what the
	// new admin can now see.
	asMember := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000005", nil).NextCursor
	setProjectAdmin(t, pool, objectids.UserIDFromTestNumber(5), true)
	code, body = listRaw(t, pool, url.Values{"changes_since": {asMember}}, "00000000-0000-0000-0000-000000000005")
	if code != http.StatusGone || !jsonHasError(body, changesync.CodeCursorExpired) {
		t.Fatalf("a cursor issued before promotion answered %d %s, want 410", code, body)
	}
}

// TestConversationDeltaLastParticipantLeavingTellsAdmins: an admin sees a
// private conversation only while it has a user participant. When the last
// one is removed, the admins who cached it are told it is gone; a member who
// never saw it is told nothing.
func TestConversationDeltaLastParticipantLeavingTellsAdmins(t *testing.T) {
	pool := newChangesPool(t)
	setProjectAdmin(t, pool, objectids.UserIDFromTestNumber(5), true)
	orphaned := seedChat(t, pool, "nine's private", true, objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(9))

	admin := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000005", nil)
	if fmt.Sprint(rowIDs(admin)) != fmt.Sprint(idTexts(orphaned)) {
		t.Fatalf("admin full sync rows = %v, want the private conversation", rowIDs(admin))
	}
	member := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000007", nil).NextCursor

	if _, err := pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.chat_participant_mapping WHERE conversation_id = $1`, orphaned); err != nil {
		t.Fatal(err)
	}

	got := tombstonesByID(listChanges(t, pool, admin.NextCursor, "00000000-0000-0000-0000-000000000005", nil))
	if want := map[string]string{orphaned.String(): changesync.ReasonAccessLost}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("admin tombstones = %v, want %v", got, want)
	}
	if got := tombstonesByID(listChanges(t, pool, member, "00000000-0000-0000-0000-000000000007", nil)); len(got) != 0 {
		t.Fatalf("a member who never saw it is told %v", got)
	}
}
