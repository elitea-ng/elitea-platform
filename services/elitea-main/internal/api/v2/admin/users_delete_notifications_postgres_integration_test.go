package admin_test

// Deleting an account deletes the person's notifications and removes them as
// the sender of anyone else's (ADR-0058 decision 7, issue 2712, shared 0325),
// in the account delete's transaction; a legal hold keeps what it covers.
// Built from the whole migration history (newPATExpiryCorpusPool): the
// tombstone trigger (0144) and the hold tests (0325) are under test.

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func seedNotification(t *testing.T, pool *pgxpool.Pool, project any, user objectids.UserID, seen bool, meta string) objectids.ObjectID {
	t.Helper()
	var id objectids.ObjectID
	if err := pool.QueryRow(context.Background(), `
INSERT INTO centry.notifications (id, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
VALUES (gen_random_uuid(), $1, $2, $3, $4::jsonb, 'chat_user_mentioned', now(), now()) RETURNING id`,
		seen, project, user, meta).Scan(&id); err != nil {
		t.Fatalf("seed notification: %v", err)
	}
	return id
}

func notificationSyncAt(t *testing.T, pool *pgxpool.Pool, id objectids.ObjectID) time.Time {
	t.Helper()
	var at time.Time
	if err := pool.QueryRow(context.Background(), `SELECT sync_at FROM centry.notifications WHERE id = $1`, id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func notificationCount(t *testing.T, pool *pgxpool.Pool, where string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM centry.notifications WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func tombstoneCount(t *testing.T, pool *pgxpool.Pool, ids ...objectids.ObjectID) int {
	t.Helper()
	var n int
	texts := make([]string, len(ids))
	for i, id := range ids {
		texts[i] = id.String()
	}
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM centry.notification_tombstones WHERE notification_id = ANY($1::text[]::uuid[])`, texts).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func createPerson(t *testing.T, pool *pgxpool.Pool, email string) objectids.UserID {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1)`, email); err != nil {
		t.Fatal(err)
	}
	return userID(t, pool, email)
}

func TestAuthUsersDeleteRemovesTheUsersNotifications(t *testing.T) {
	pool := newPATExpiryCorpusPool(t)
	victim := createPerson(t, pool, "notify-victim@autotest.local")
	other := createPerson(t, pool, "notify-other@autotest.local")
	third := createPerson(t, pool, "notify-third@autotest.local")

	seen := seedNotification(t, pool, projectOf(3), victim, true, `{"message": "seen"}`)
	unseen := seedNotification(t, pool, nil, victim, false, `{"message": "unseen"}`)
	mention := seedNotification(t, pool, projectOf(3), other, false,
		`{"sender_user_id": "`+victim.String()+`", "sender": {"id": "`+victim.String()+`", "name": "Victim"}, "conversation_id": "c-1"}`)
	unrelated := seedNotification(t, pool, projectOf(3), other, false,
		`{"sender_user_id": "`+third.String()+`", "sender": {"id": "`+third.String()+`", "name": "Third"}}`)

	mentionSyncedAt := notificationSyncAt(t, pool, mention)

	body := map[string]any{"action": "delete", "users": []map[string]any{{"id": victim}}}
	failing := adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(&recordingEraser{fail: errors.New("erasure failed")})),
		&auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, failing, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("failing delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := notificationCount(t, pool, `user_id = $1`, victim); got != 2 {
		t.Fatalf("a rolled-back delete removed notifications: %d left, want 2", got)
	}

	router := adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(&recordingEraser{})), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := notificationCount(t, pool, `user_id = $1`, victim); got != 0 {
		t.Fatalf("%d notification(s) of the deleted user remain", got)
	}
	if got := tombstoneCount(t, pool, seen, unseen); got != 2 {
		t.Fatalf("tombstones for the deleted notifications = %d, want 2", got)
	}
	if got := notificationCount(t, pool,
		`user_id = $1 OR meta->>'sender_user_id' = $2 OR meta #>> '{sender,id}' = $2`, victim, victim.String()); got != 0 {
		t.Fatalf("%d notification(s) still name the deleted user", got)
	}
	if got := notificationCount(t, pool, `id = $1 AND meta->>'conversation_id' = 'c-1' AND NOT meta ? 'sender'`, mention); got != 1 {
		t.Fatal("the other person's mention was not kept with its sender removed")
	}
	// Clients sync on sync_at (0144's trigger stamps it on every UPDATE), so
	// a client holding the mention is served the copy without the sender.
	if after := notificationSyncAt(t, pool, mention); !after.After(mentionSyncedAt) {
		t.Fatalf("removing the sender left sync_at at %v (was %v): clients would keep the old copy", after, mentionSyncedAt)
	}
	if got := notificationCount(t, pool, `id = $1 AND meta->>'sender_user_id' = $2`, unrelated, third.String()); got != 1 {
		t.Fatal("a notification naming another sender changed")
	}
}

// A `user` hold on the deleted person keeps their notifications and their
// name as a sender; a `project` hold keeps the rows of its project only.
func TestAuthUsersDeleteKeepsHeldNotifications(t *testing.T) {
	pool := newPATExpiryCorpusPool(t)
	held := createPerson(t, pool, "notify-held@autotest.local")
	projectHeld := createPerson(t, pool, "notify-project@autotest.local")
	other := createPerson(t, pool, "notify-other2@autotest.local")

	seedNotification(t, pool, projectOf(5), held, true, `{}`)
	seedNotification(t, pool, projectOf(3), other, false, `{"sender_user_id": "`+held.String()+`", "sender": {"id": "`+held.String()+`"}}`)
	inHeldProject := seedNotification(t, pool, projectOf(7), projectHeld, true, `{}`)
	elsewhere := seedNotification(t, pool, projectOf(8), projectHeld, true, `{}`)
	// One statement per Exec: pgx prepares a statement that carries arguments.
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by) VALUES ('user', $1, 'case 1', '00000000-0000-0000-0000-000000000001')`, held); err != nil {
		t.Fatalf("place the user hold: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, reason, created_by) VALUES ('project', $1, 'case 2', '00000000-0000-0000-0000-000000000001')`, projectOf(7)); err != nil {
		t.Fatalf("place the project hold: %v", err)
	}

	router := adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(&recordingEraser{})), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	body := map[string]any{"action": "delete", "users": []map[string]any{{"id": held}, {"id": projectHeld}}}
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := notificationCount(t, pool, `user_id = $1`, held); got != 1 {
		t.Fatalf("a user hold did not keep the person's notification (%d left)", got)
	}
	if got := notificationCount(t, pool, `meta->>'sender_user_id' = $1`, held.String()); got != 1 {
		t.Fatal("a user hold did not keep the person as a sender")
	}
	if got := notificationCount(t, pool, `id = $1`, inHeldProject); got != 1 {
		t.Fatal("a project hold did not keep the row of its project")
	}
	if got := notificationCount(t, pool, `id = $1`, elsewhere); got != 0 {
		t.Fatal("a project hold kept a row of another project")
	}
}
