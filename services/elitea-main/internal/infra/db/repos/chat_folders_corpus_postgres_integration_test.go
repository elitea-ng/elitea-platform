package repos

// The first test in this package that can execute a folder or a
// selected-conversation statement at all.
//
// # What was untestable, and why
//
// newMigratedPostgresIntegrationPool builds its template from
// `dbtest.Spec{Files: platformmigrations.Files, Seed: postgresIntegrationSeedSQL}`
// — the LEDGERED migration corpus and a hand-written legacy seed, never
// internal/infra/db/migrations/001_initial.sql. Until tenant/0126 the corpus
// declared `chat_conversations` (tenant/0123:53-66) as a strict subset of the
// table every deployment actually runs, and created neither
// `chat_conversation_folders` nor `chat_selected_conversations` at all. So in
// this package `folder_id` did not exist, and every one of FoldersRepo's five
// methods, ConversationsRepo.Get/Update, and Select/DeselectConversation raised
// 42P01 or 42703 against the only migrated pool the package has.
//
// Nothing else could see it. internal/api/v2/folders/handler_test.go uses a
// mock repository and no pool. internal/api/production_router_test.go and
// tests/deployedge/edge_root_routes_test.go assert route surface against a
// zero-value `&pgxpool.Pool{}`. router_elitea_core_project_scope_test.go checks
// permission gates with an empty embedded Repository. Not one of them runs a
// statement. And index_activity_postgres_integration_test.go:513-521 hand-creates
// `folder_id` for p_2 with a comment calling it a deployed-legacy extra "which
// no query in this repository reads" — four call sites read it.
//
// # Why these assertions
//
// The subtests below execute the repository's OWN statements rather than
// comparing information_schema to a transcription of the migration. A shape
// assertion would pass against a column of the wrong type or an FK with the
// wrong delete action; these fail the way the route fails.
//
// Two of them are specifically about clauses that are absent on purpose, which
// is the part of the shape a future "obvious tidy-up" is most likely to break:
//
//   - `folder_id`'s FK carries NO ON DELETE clause, because the legacy runtime
//     nulls each member conversation's folder_id in application code before
//     deleting the folder
//     (legacy/plugins/elitea_core/api/v2/folder.py:846-865). So a bare DELETE
//     of a folder that still holds a conversation must be REFUSED, and
//     FoldersRepo.Delete unfiles first (issue 3702). Write ON DELETE CASCADE
//     instead and "folder delete does not take the conversation with it"
//     fails — with the conversation gone, which is the data loss this pins.
//   - `chat_selected_conversations` has NO unique on `user_id`, which is why
//     SelectConversation is a DELETE-then-INSERT rather than an upsert. Add the
//     unique that looks like it belongs and "reselecting replaces" still passes,
//     so that subtest additionally selects the same conversation twice and
//     counts rows.
//
// Revert tenant/0126 and every subtest here fails.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// chatFoldersCorpusProject is the tenant the shared template migrates
// (postgresIntegrationTenant), so its schema is p_1.
const chatFoldersCorpusProject = "00000000-0000-0000-0000-000000000001"

func TestCorpusOnlySchemaSupportsFoldersAndSelectedConversations(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)

	foldersRepo := NewFoldersRepo(pool)
	conversationsRepo := NewConversationsRepo(pool)

	t.Run("the corpus alone creates the folder objects", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000001"}), 20*time.Second)
		defer cancel()

		// FoldersRepo.List swallows its query error and answers an empty slice
		// (folders.go:36-38), so it cannot tell "no folders" from "no table".
		// Create is the discriminating call: it returns the 42P01.
		created, err := foldersRepo.Create(ctx, chatFoldersCorpusProject, folders.Folder{Name: "corpus-folder"})
		if err != nil {
			t.Fatalf("create folder on a corpus-only database: %v", err)
		}
		if created.ID == "" {
			t.Fatalf("create folder returned no id: %+v", created)
		}
		if created.Position == nil || *created.Position <= 0 {
			t.Fatalf("create folder must place the row at the top of the sidebar, got position %v", created.Position)
		}

		listed, err := foldersRepo.List(ctx, chatFoldersCorpusProject)
		if err != nil {
			t.Fatalf("list folders: %v", err)
		}
		var found bool
		for _, f := range listed {
			if f.ID == created.ID {
				found = true
				if f.Name != "corpus-folder" {
					t.Errorf("listed folder name = %q, want %q", f.Name, "corpus-folder")
				}
			}
		}
		if !found {
			t.Fatalf("folder %s missing from List(%d folders)", created.ID, len(listed))
		}

		if err := foldersRepo.Delete(ctx, chatFoldersCorpusProject, created.ID); err != nil {
			t.Fatalf("delete folder: %v", err)
		}
	})

	t.Run("a conversation carries folder_id through Update and Get", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000001"}), 20*time.Second)
		defer cancel()

		folder, err := foldersRepo.Create(ctx, chatFoldersCorpusProject, folders.Folder{Name: "assignment-target"})
		if err != nil {
			t.Fatalf("create folder: %v", err)
		}
		conv, err := conversationsRepo.Create(ctx, chatFoldersCorpusProject, conversations.Conversation{Name: "corpus-conversation"})
		if err != nil {
			t.Fatalf("create conversation: %v", err)
		}

		// Get reads `c.folder_id` (conversations.go:147); before 0126 this was
		// 42703, i.e. a 500 on GET /conversation/prompt_lib/{p}/{id}.
		fetched, err := conversationsRepo.Get(ctx, chatFoldersCorpusProject, conv.ID)
		if err != nil {
			t.Fatalf("get conversation: %v", err)
		}
		if fetched.FolderID != nil {
			t.Errorf("a new conversation must be unfiled, got folder_id %q", *fetched.FolderID)
		}

		// Update writes and returns it (conversations.go:256,276).
		updated, err := conversationsRepo.Update(ctx, chatFoldersCorpusProject, conv.ID, conversations.Conversation{FolderID: &folder.ID})
		if err != nil {
			t.Fatalf("assign conversation to folder: %v", err)
		}
		if updated.FolderID == nil || *updated.FolderID != folder.ID {
			t.Fatalf("update answered folder_id %v, want %q", updated.FolderID, folder.ID)
		}
		refetched, err := conversationsRepo.Get(ctx, chatFoldersCorpusProject, conv.ID)
		if err != nil {
			t.Fatalf("re-get conversation: %v", err)
		}
		if refetched.FolderID == nil || *refetched.FolderID != folder.ID {
			t.Fatalf("get answered folder_id %v, want %q", refetched.FolderID, folder.ID)
		}

		// The FK has no ON DELETE, so a bare DELETE of a folder that still
		// holds a conversation is refused rather than taking the conversation
		// (or silently orphaning it) with the folder.
		_, err = pool.Exec(ctx, `DELETE FROM p_00000000000000000000000000000001.chat_conversation_folders WHERE id = $1::int`, folder.ID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			t.Fatalf("bare folder delete error = %v, want foreign_key_violation (23503)", err)
		}

		// The repository does what the legacy runtime did: unfile, then
		// delete, in one transaction (issue 3702: this was a 500).
		if err := foldersRepo.Delete(ctx, chatFoldersCorpusProject, folder.ID); err != nil {
			t.Fatalf("delete a folder that holds a conversation: %v", err)
		}
		survivor, err := conversationsRepo.Get(ctx, chatFoldersCorpusProject, conv.ID)
		if err != nil {
			t.Fatalf("the conversation must survive its folder's deletion: %v", err)
		}
		if survivor.FolderID != nil {
			t.Fatalf("the conversation must be unfiled, got folder_id %q", *survivor.FolderID)
		}
	})

	t.Run("selecting a conversation round-trips and reselecting replaces", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000001"}), 20*time.Second)
		defer cancel()

		first, err := conversationsRepo.Create(ctx, chatFoldersCorpusProject, conversations.Conversation{Name: "selected-one"})
		if err != nil {
			t.Fatalf("create conversation: %v", err)
		}
		second, err := conversationsRepo.Create(ctx, chatFoldersCorpusProject, conversations.Conversation{Name: "selected-two"})
		if err != nil {
			t.Fatalf("create conversation: %v", err)
		}

		const userID = "00000000-0000-0000-0000-000000004242"
		if err := conversationsRepo.SelectConversation(ctx, chatFoldersCorpusProject, first.ID, userID); err != nil {
			t.Fatalf("select conversation on a corpus-only database: %v", err)
		}
		// Repeating the same selection is the DELETE-then-INSERT's own path;
		// with a unique on user_id it would still work, so the row count below
		// is what actually pins the absent constraint.
		if err := conversationsRepo.SelectConversation(ctx, chatFoldersCorpusProject, second.ID, userID); err != nil {
			t.Fatalf("reselect conversation: %v", err)
		}

		var rows int
		var selected string
		if err := pool.QueryRow(ctx, `
SELECT count(*), max(conversation_id::text) FROM p_00000000000000000000000000000001.chat_selected_conversations WHERE user_id = $1`, userID).
			Scan(&rows, &selected); err != nil {
			t.Fatalf("read selected conversations: %v", err)
		}
		if rows != 1 {
			t.Fatalf("user %s holds %d selections, want exactly 1", userID, rows)
		}
		if got := selected; got != second.ID {
			t.Fatalf("selected conversation = %s, want %s", got, second.ID)
		}

		if err := conversationsRepo.DeselectConversation(ctx, chatFoldersCorpusProject, userID); err != nil {
			t.Fatalf("deselect conversation: %v", err)
		}
		if err := pool.QueryRow(ctx, `
SELECT count(*) FROM p_00000000000000000000000000000001.chat_selected_conversations WHERE user_id = $1`, userID).Scan(&rows); err != nil {
			t.Fatalf("re-read selected conversations: %v", err)
		}
		if rows != 0 {
			t.Fatalf("deselect left %d rows", rows)
		}

		// Deleting the conversation must take its selection with it: that FK is
		// the one place ON DELETE CASCADE is correct (models/all.py:218-223).
		if err := conversationsRepo.SelectConversation(ctx, chatFoldersCorpusProject, first.ID, userID); err != nil {
			t.Fatalf("reselect before cascade check: %v", err)
		}
		if _, err := conversationsRepo.Delete(ctx, chatFoldersCorpusProject, first.ID); err != nil {
			t.Fatalf("delete conversation: %v", err)
		}
		if err := pool.QueryRow(ctx, `
SELECT count(*) FROM p_00000000000000000000000000000001.chat_selected_conversations WHERE user_id = $1`, userID).Scan(&rows); err != nil {
			t.Fatalf("read selected conversations after cascade: %v", err)
		}
		if rows != 0 {
			t.Fatalf("deleting the conversation left %d selection rows behind", rows)
		}
	})

	t.Run("attachment_participant_id exists and references chat_participants", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000001"}), 20*time.Second)
		defer cancel()

		conv, err := conversationsRepo.Create(ctx, chatFoldersCorpusProject, conversations.Conversation{Name: "attachment-owner"})
		if err != nil {
			t.Fatalf("create conversation: %v", err)
		}

		var participantID objectids.ParticipantID
		if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.chat_participants (id, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), 'attachment-store', '{}'::jsonb, '{}'::json)
RETURNING id`).Scan(&participantID); err != nil {
			t.Fatalf("create participant: %v", err)
		}

		if _, err := pool.Exec(ctx, `
UPDATE p_00000000000000000000000000000001.chat_conversations SET attachment_participant_id = $1 WHERE id::text = $2`,
			participantID, conv.ID); err != nil {
			t.Fatalf("set attachment_participant_id: %v", err)
		}

		// The FK must be real: an id no participant carries has to be refused.
		_, err = pool.Exec(ctx, `
UPDATE p_00000000000000000000000000000001.chat_conversations SET attachment_participant_id = $1 WHERE id::text = $2`,
			objectids.ParticipantIDFromTestNumber(9_000_000), conv.ID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			t.Fatalf("attachment_participant_id accepted a dangling participant: err = %v", err)
		}
	})
}

// Issue 3702: deleting a folder unfiles exactly the conversations filed under
// it — whoever wrote them — and nothing else; a folder of another user is not
// the caller's to delete. Issue 3701: a folder's pin is stored in
// `meta.is_pinned`, read back by List, and left alone by a rename.
func TestChatFolderDeleteUnfilesAndPinRoundTrips(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	foldersRepo := NewFoldersRepo(pool)
	conversationsRepo := NewConversationsRepo(pool)
	asUser := func(id string) (context.Context, context.CancelFunc) {
		return context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: id}), 20*time.Second)
	}
	fileUnder := func(t *testing.T, conversationID, folderID string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `UPDATE p_00000000000000000000000000000001.chat_conversations SET folder_id = $1::int WHERE id = $2::uuid`, folderID, conversationID); err != nil {
			t.Fatal(err)
		}
	}
	folderOf := func(t *testing.T, conversationID string) *int {
		t.Helper()
		var id *int
		if err := pool.QueryRow(t.Context(), `SELECT folder_id FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1::uuid`, conversationID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	t.Run("delete unfiles the folder's conversations and keeps them", func(t *testing.T) {
		ctx, cancel := asUser("00000000-0000-0000-0000-000000000001")
		defer cancel()
		other, cancelOther := asUser("00000000-0000-0000-0000-000000000002")
		defer cancelOther()

		doomed, err := foldersRepo.Create(ctx, chatFoldersCorpusProject, folders.Folder{Name: "doomed"})
		if err != nil {
			t.Fatal(err)
		}
		kept, err := foldersRepo.Create(ctx, chatFoldersCorpusProject, folders.Folder{Name: "kept"})
		if err != nil {
			t.Fatal(err)
		}
		othersFolder, err := foldersRepo.Create(other, chatFoldersCorpusProject, folders.Folder{Name: "someone else's"})
		if err != nil {
			t.Fatal(err)
		}
		mine, err := conversationsRepo.Create(ctx, chatFoldersCorpusProject, conversations.Conversation{Name: "mine in doomed"})
		if err != nil {
			t.Fatal(err)
		}
		theirs, err := conversationsRepo.Create(other, chatFoldersCorpusProject, conversations.Conversation{Name: "theirs in doomed"})
		if err != nil {
			t.Fatal(err)
		}
		inKept, err := conversationsRepo.Create(ctx, chatFoldersCorpusProject, conversations.Conversation{Name: "in kept"})
		if err != nil {
			t.Fatal(err)
		}
		inOthers, err := conversationsRepo.Create(other, chatFoldersCorpusProject, conversations.Conversation{Name: "in someone else's"})
		if err != nil {
			t.Fatal(err)
		}
		fileUnder(t, mine.ID, doomed.ID)
		fileUnder(t, theirs.ID, doomed.ID)
		fileUnder(t, inKept.ID, kept.ID)
		fileUnder(t, inOthers.ID, othersFolder.ID)

		// Another user's folder is not the caller's to delete, and its
		// conversation keeps its folder.
		err = foldersRepo.Delete(ctx, chatFoldersCorpusProject, othersFolder.ID)
		var apiErr *apierr.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
			t.Fatalf("delete of another user's folder = %v, want 404", err)
		}
		if got := folderOf(t, inOthers.ID); got == nil || strconv.Itoa(*got) != othersFolder.ID {
			t.Fatalf("a refused delete moved a conversation: folder_id %v", got)
		}

		if err := foldersRepo.Delete(ctx, chatFoldersCorpusProject, doomed.ID); err != nil {
			t.Fatalf("delete a folder that holds two conversations: %v", err)
		}
		for _, id := range []string{mine.ID, theirs.ID} {
			if got := folderOf(t, id); got != nil {
				t.Fatalf("conversation %s still filed under %d", id, *got)
			}
		}
		if got := folderOf(t, inKept.ID); got == nil || strconv.Itoa(*got) != kept.ID {
			t.Fatalf("a conversation of another folder was unfiled: folder_id %v", got)
		}
		if got := folderOf(t, inOthers.ID); got == nil || strconv.Itoa(*got) != othersFolder.ID {
			t.Fatalf("another user's folder lost its conversation: folder_id %v", got)
		}
		listed, err := foldersRepo.List(ctx, chatFoldersCorpusProject)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range listed {
			if f.ID == doomed.ID {
				t.Fatal("the deleted folder is still listed")
			}
		}

		err = foldersRepo.Delete(ctx, chatFoldersCorpusProject, doomed.ID)
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
			t.Fatalf("second delete = %v, want 404", err)
		}
		err = foldersRepo.Delete(ctx, chatFoldersCorpusProject, "not-a-number")
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
			t.Fatalf("delete of a malformed id = %v, want 404", err)
		}
	})

	t.Run("a pin is stored in meta, listed, and kept by a rename", func(t *testing.T) {
		ctx, cancel := asUser("00000000-0000-0000-0000-000000000001")
		defer cancel()

		folder, err := foldersRepo.Create(ctx, chatFoldersCorpusProject, folders.Folder{Name: "to pin"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.chat_conversation_folders SET meta = '{"colour":"teal"}' WHERE id = $1::int`, folder.ID); err != nil {
			t.Fatal(err)
		}
		pinned := true
		updated, err := foldersRepo.Update(ctx, chatFoldersCorpusProject, folder.ID, folders.Folder{IsPinned: &pinned})
		if err != nil {
			t.Fatalf("pin: %v", err)
		}
		if updated.Meta["is_pinned"] != true || updated.Meta["colour"] != "teal" {
			t.Fatalf("pin answered meta %v, want is_pinned true and the other keys kept", updated.Meta)
		}
		listedMeta := func() map[string]any {
			t.Helper()
			listed, err := foldersRepo.List(ctx, chatFoldersCorpusProject)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range listed {
				if f.ID == folder.ID {
					return f.Meta
				}
			}
			t.Fatalf("folder %s not listed", folder.ID)
			return nil
		}
		if meta := listedMeta(); meta["is_pinned"] != true {
			t.Fatalf("listed meta %v after a pin, want is_pinned true", meta)
		}

		if _, err := foldersRepo.Update(ctx, chatFoldersCorpusProject, folder.ID, folders.Folder{Name: "renamed"}); err != nil {
			t.Fatalf("rename: %v", err)
		}
		if meta := listedMeta(); meta["is_pinned"] != true {
			t.Fatalf("a rename dropped the pin: meta %v", meta)
		}

		unpinned := false
		if _, err := foldersRepo.Update(ctx, chatFoldersCorpusProject, folder.ID, folders.Folder{IsPinned: &unpinned}); err != nil {
			t.Fatalf("unpin: %v", err)
		}
		if meta := listedMeta(); meta["is_pinned"] != false || meta["colour"] != "teal" {
			t.Fatalf("listed meta %v after an unpin, want is_pinned false and the other keys kept", meta)
		}

		// A meta that is not a JSON object reads as `{}` and takes a pin, and
		// does not fail the listing of every other folder (review of #3729).
		for _, odd := range []string{`[]`, `"x"`, `null`} {
			if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.chat_conversation_folders SET meta = $1::jsonb WHERE id = $2::int`, odd, folder.ID); err != nil {
				t.Fatal(err)
			}
			if meta := listedMeta(); len(meta) != 0 {
				t.Fatalf("meta %s listed as %v, want {}", odd, meta)
			}
			if _, err := foldersRepo.Update(ctx, chatFoldersCorpusProject, folder.ID, folders.Folder{IsPinned: &pinned}); err != nil {
				t.Fatalf("pin a folder whose meta is %s: %v", odd, err)
			}
			if meta := listedMeta(); meta["is_pinned"] != true {
				t.Fatalf("pin over meta %s listed as %v", odd, meta)
			}
		}

		other, cancelOther := asUser("00000000-0000-0000-0000-000000000002")
		defer cancelOther()
		var apiErr *apierr.APIError
		_, err = foldersRepo.Update(other, chatFoldersCorpusProject, folder.ID, folders.Folder{IsPinned: &pinned})
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
			t.Fatalf("another user's pin = %v, want 404", err)
		}
	})

	t.Run("a folder another table still names is a 409 and stays", func(t *testing.T) {
		ctx, cancel := asUser("00000000-0000-0000-0000-000000000001")
		defer cancel()

		folder, err := foldersRepo.Create(ctx, chatFoldersCorpusProject, folders.Folder{Name: "referenced"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `CREATE TABLE p_00000000000000000000000000000001.test_folder_reference (folder_id integer REFERENCES p_00000000000000000000000000000001.chat_conversation_folders(id))`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS p_00000000000000000000000000000001.test_folder_reference`)
		})
		if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.test_folder_reference VALUES ($1::int)`, folder.ID); err != nil {
			t.Fatal(err)
		}
		conv, err := conversationsRepo.Create(ctx, chatFoldersCorpusProject, conversations.Conversation{Name: "filed in referenced"})
		if err != nil {
			t.Fatal(err)
		}
		fileUnder(t, conv.ID, folder.ID)

		err = foldersRepo.Delete(ctx, chatFoldersCorpusProject, folder.ID)
		var apiErr *apierr.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
			t.Fatalf("delete of a folder another table names = %v, want 409", err)
		}
		// The transaction rolled back: the conversation is still filed.
		if got := folderOf(t, conv.ID); got == nil || strconv.Itoa(*got) != folder.ID {
			t.Fatalf("a refused delete unfiled a conversation: folder_id %v", got)
		}
	})
}
