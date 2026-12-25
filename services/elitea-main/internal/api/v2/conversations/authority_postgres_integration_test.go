package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// newChatAuthorityPool is a private database cloned from the converted catalog.
// Project 1 is the project under test and project 2 the public one. Users 7, 8
// and 9 exist; 9 and 7 are the admin and a viewer of project 1, 8 a viewer of
// project 1 and an admin of project 2.
func newChatAuthorityPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	for _, key := range []string{"ELITEA_AI_PROJECT_ID", "AI_PROJECT_ID", "PUBLIC_PROJECT_ID", "SHARED_PROJECT_ID"} {
		t.Setenv(key, otherProject)
	}
	db := dbtest.New(t)
	db.CreateProject(t, objectids.ProjectIDFromTestNumber(2), "public")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	two := objectids.ProjectIDFromTestNumber(2)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO public.auth_core__user (id, email, name) VALUES
  ('00000000-0000-0000-0000-000000000007', 'u7@example.test', 'U7'), ('00000000-0000-0000-0000-000000000008', 'u8@example.test', 'U8'), ('00000000-0000-0000-0000-000000000009', 'u9@example.test', 'U9')
ON CONFLICT (id) DO NOTHING`, nil},
		{`INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'admin'), ($1, 'viewer'), ($2, 'admin')
ON CONFLICT DO NOTHING`, []any{dbtest.DefaultProject, two}},
		{`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, '00000000-0000-0000-0000-000000000009', (SELECT id FROM public.auth_core__project_role WHERE project_id = $1 AND name = 'admin')), ($1, '00000000-0000-0000-0000-000000000007', (SELECT id FROM public.auth_core__project_role WHERE project_id = $1 AND name = 'viewer')), ($1, '00000000-0000-0000-0000-000000000008', (SELECT id FROM public.auth_core__project_role WHERE project_id = $1 AND name = 'viewer')), ($2, '00000000-0000-0000-0000-000000000008', (SELECT id FROM public.auth_core__project_role WHERE project_id = $2 AND name = 'admin'))
ON CONFLICT DO NOTHING`, []any{dbtest.DefaultProject, two}},
	} {
		if _, err := db.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	return db.Pool
}

func chatActor(id string) context.Context {
	return auth.ContextWithUser(context.Background(), auth.User{ID: id})
}

func chatAuthorityRouter(pool *pgxpool.Pool) http.Handler {
	repo := repos.NewConversationsRepo(pool)
	h := conversations.NewHandler(repo).WithPool(pool)
	f := folders.NewHandler(repos.NewFoldersRepo(pool)).WithPool(pool)
	r := chi.NewRouter()
	r.Post("/{projectID}/conversations", h.Create)
	r.Get("/{projectID}/conversations", h.List)
	r.Get("/{projectID}/conversations/{conversationID}", h.Get)
	r.Put("/{projectID}/conversations/{conversationID}", h.Update)
	r.Delete("/{projectID}/conversations/{conversationID}", h.Delete)
	r.Get("/{projectID}/conversations/{conversationID}/messages", h.ListMessages)
	r.Post("/{projectID}/conversations/{conversationID}/participants", h.AddParticipant)
	r.Delete("/{projectID}/conversations/{conversationID}/participants/{participantID}", h.RemoveParticipant)
	r.Put("/{projectID}/conversations/{conversationID}/participants/{participantID}", h.UpdateEntitySettings)
	r.Get("/{projectID}/messages/{messageID}", h.GetMessage)
	r.Get("/{projectID}/canvas/{canvasID}", h.GetCanvas)
	r.Put("/{projectID}/canvas/{canvasID}", h.UpdateCanvas)
	r.Post("/{projectID}/canvases", h.CreateCanvas)
	r.Get("/{projectID}/folders", f.List)
	r.Post("/{projectID}/folders", f.Create)
	r.Put("/{projectID}/folders/{folderID}", f.Update)
	r.Delete("/{projectID}/folders/{folderID}", f.Delete)
	return r
}

func callChatAuthority(t *testing.T, router http.Handler, actor, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if actor != "" {
		r = r.WithContext(chatActor(actor))
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s actor=%s: status=%d want=%d body=%s", method, path, actor, w.Code, want, w.Body.String())
	}
	return w
}

func TestChatAuthorityAtomicCreationAndActor(t *testing.T) {
	pool := newChatAuthorityPool(t)
	router := chatAuthorityRouter(pool)
	w := callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "POST", "/00000000-0000-0000-0000-000000000001/conversations", `{"name":"Created","author_id":"00000000-0000-0000-0000-000000000008","is_private":false,"source":" Elitea ","instructions":"Keep this","meta":{"steps_limit":12},"participants":[{"entity_name":"application","entity_meta":{"id":"00000000-0000-0000-0000-000000000041","name":"Agent"},"entity_settings":{"version_id":"00000000-0000-0000-0000-000000000003"}}]}`, 201)
	var created conversations.Conversation
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	var author objectids.UserID
	var count int
	var private bool
	var source, instructions string
	if err := pool.QueryRow(context.Background(), `SELECT author_id,is_private,source,instructions FROM p_00000000000000000000000000000001.chat_conversations WHERE id=$1`, created.ID).Scan(&author, &private, &source, &instructions); err != nil {
		t.Fatal(err)
	}
	if author != objectids.UserIDFromTestNumber(7) || private || source != "elitea" || instructions != "Keep this" {
		t.Fatalf("stored identity/settings: %s %v %s %s", author, private, source, instructions)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM p_00000000000000000000000000000001.chat_participant_mapping m JOIN p_00000000000000000000000000000001.chat_participants p ON p.id=m.participant_id WHERE m.conversation_id=$1 AND ((p.entity_name='user' AND p.entity_meta->>'id'='00000000-0000-0000-0000-000000000007') OR p.entity_name='dummy' OR (p.entity_name='application' AND p.entity_meta->>'project_id'='00000000-0000-0000-0000-000000000001' AND m.entity_settings->>'version_id'='00000000-0000-0000-0000-000000000003'))`, created.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("required and initial participants: %d", count)
	}
	if len(created.Participants) != 3 || created.Meta["single_participant"] == nil {
		t.Fatalf("creation response loses persisted participants: %+v", created)
	}
	callChatAuthority(t, router, "", "POST", "/00000000-0000-0000-0000-000000000001/conversations", `{"name":"Unauthenticated","author_id":"00000000-0000-0000-0000-000000000007"}`, 403)
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "POST", "/00000000-0000-0000-0000-000000000001/conversations", `{"name":"Rollback","participants":[{"entity_name":"unknown","entity_meta":{}}]}`, 400)
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM p_00000000000000000000000000000001.chat_conversations`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed creation persisted: count=%d error=%v", count, err)
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "POST", "/00000000-0000-0000-0000-000000000002/conversations", `{"name":"Public refusal","is_private":false}`, 400)
}

func TestChatAuthorityPrivateReadsMutationsAndFolders(t *testing.T) {
	pool := newChatAuthorityPool(t)
	router := chatAuthorityRouter(pool)
	ctx := context.Background()
	repo := repos.NewConversationsRepo(pool)
	private, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Private owner"})
	if err != nil {
		t.Fatal(err)
	}
	publicFlag := false
	public, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Public chat", IsPrivate: &publicFlag})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := repos.NewFoldersRepo(pool).Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, folders.Folder{Name: "Private folder"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.chat_conversations SET folder_id=$1 WHERE id=$2`, foreign.ID, private.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{private.ID} {
		callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", "/00000000-0000-0000-0000-000000000001/conversations/"+id, "", 404)
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "GET", "/00000000-0000-0000-0000-000000000001/conversations/"+private.ID, "", 200)
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", "/00000000-0000-0000-0000-000000000001/conversations/"+public.ID, "", 200)
	for _, test := range []struct{ method, path, body string }{
		{"PUT", "/00000000-0000-0000-0000-000000000001/conversations/" + private.ID, `{"name":"Stolen"}`},
		{"DELETE", "/00000000-0000-0000-0000-000000000001/conversations/" + private.ID, ""},
		{"GET", "/00000000-0000-0000-0000-000000000001/conversations/" + private.ID + "/messages", ""},
		{"POST", "/00000000-0000-0000-0000-000000000001/conversations/" + private.ID + "/participants", `[{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000008"}}]`},
		{"DELETE", "/00000000-0000-0000-0000-000000000001/conversations/" + private.ID + "/participants/00000000-0000-0000-0000-000000000001", ""},
		{"PUT", "/00000000-0000-0000-0000-000000000001/conversations/" + private.ID + "/participants/00000000-0000-0000-0000-000000000001", `{"settings":{}}`},
		{"PUT", "/00000000-0000-0000-0000-000000000001/folders/" + foreign.ID, `{"name":"Stolen folder"}`},
		{"DELETE", "/00000000-0000-0000-0000-000000000001/folders/" + foreign.ID, ""},
	} {
		callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", test.method, test.path, test.body, 404)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.chat_selected_conversations(conversation_id,user_id) VALUES ($1,'00000000-0000-0000-0000-000000000008')`, private.ID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/00000000-0000-0000-0000-000000000001/conversations", "/00000000-0000-0000-0000-000000000001/folders", "/00000000-0000-0000-0000-000000000001/folders?grouped=true"} {
		w := callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", path, "", 200)
		if path == "/00000000-0000-0000-0000-000000000001/folders?grouped=true" {
			var sidebar map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &sidebar); err != nil {
				t.Fatal(err)
			}
			if sidebar["selected_conversation_id"] != nil {
				t.Fatal("inaccessible selected conversation leaked")
			}
		}
		if strings.Contains(w.Body.String(), "Private owner") || strings.Contains(w.Body.String(), "Private folder") {
			t.Fatalf("private data leaked at %s: %s", path, w.Body.String())
		}
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", "/00000000-0000-0000-0000-000000000001/folders?folder_id="+foreign.ID, "", 404)
	// Participation grants visibility even when the actor is not the author.
	if err := repo.AddParticipant(ctx, testProject, private.ID, map[string]any{"entity_name": "user", "entity_meta": map[string]any{"id": "00000000-0000-0000-0000-000000000008"}}); err != nil {
		t.Fatal(err)
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", "/00000000-0000-0000-0000-000000000001/conversations/"+private.UUID, "", 200)
	sidebarResponse := callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", "/00000000-0000-0000-0000-000000000001/folders?grouped=true", "", 200)
	var sidebar map[string]any
	if err := json.Unmarshal(sidebarResponse.Body.Bytes(), &sidebar); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sidebar["selected_conversation_id"]) != private.ID {
		t.Fatal("visible selected conversation lost")
	}

	w := callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", "/00000000-0000-0000-0000-000000000001/folders", "", 200)
	if !strings.Contains(w.Body.String(), "Private folder") {
		t.Fatal("participant cannot see the containing folder")
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "PUT", "/00000000-0000-0000-0000-000000000001/folders/"+foreign.ID, `{"name":"Still forbidden"}`, 404)
}

func TestChatAuthorityCreatorRestrictionPreservesMembershipAndGrants(t *testing.T) {
	pool := newChatAuthorityPool(t)
	ctx := context.Background()
	repo := repos.NewConversationsRepo(pool)
	publicFlag := false
	created, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Creator restriction", IsPrivate: &publicFlag})
	if err != nil {
		t.Fatal(err)
	}
	h := conversations.NewHandler(repo).WithPool(pool)
	router := chi.NewRouter()
	router.With(middleware.RequireProjectAccess(pool), middleware.RequirePermissions("models.chat.conversation.update")).Put("/{projectID}/conversations/{conversationID}", h.Update)
	path := "/00000000-0000-0000-0000-000000000001/conversations/" + created.ID
	call := func(user auth.User, body string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		r = r.WithContext(auth.ContextWithUser(ctx, user))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("restriction actor=%s owner=%s: status=%d want=%d body=%s", user.ID, user.UserID, w.Code, want, w.Body.String())
		}
	}
	granted := func(id string) auth.User {
		return auth.User{ID: id, Permissions: []string{"models.chat.conversation.update"}}
	}
	// Project membership and an update grant do not grant creator authority.
	call(granted("00000000-0000-0000-0000-000000000008"), `{"is_private":true,"author_id":"00000000-0000-0000-0000-000000000008","created_by":"00000000-0000-0000-0000-000000000008"}`, 400)
	call(granted("00000000-0000-0000-0000-000000000009"), `{"is_private":true}`, 400)
	call(granted("00000000-0000-0000-0000-000000000010"), `{"is_private":true}`, 403)
	call(auth.User{ID: "00000000-0000-0000-0000-000000000007"}, `{"is_private":true}`, 403)
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__project_user_role WHERE project_id=$1 AND user_id='00000000-0000-0000-0000-000000000007'`, dbtest.DefaultProject); err != nil {
		t.Fatal(err)
	}
	call(granted("00000000-0000-0000-0000-000000000007"), `{"is_private":true}`, 403)
	if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, '00000000-0000-0000-0000-000000000007', (SELECT id FROM public.auth_core__project_role WHERE project_id = $1 AND name = 'viewer'))`, dbtest.DefaultProject); err != nil {
		t.Fatal(err)
	}
	// A token row ID cannot stand in for its verified owning user.
	call(auth.User{ID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000007", AuthType: "token", Permissions: granted("00000000-0000-0000-0000-000000000007").Permissions}, `{"is_private":true}`, 403)
	call(auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000008", TokenID: "00000000-0000-0000-0000-000000000007", AuthType: "token", Permissions: granted("00000000-0000-0000-0000-000000000007").Permissions}, `{"is_private":true}`, 400)
	var before int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_participant_mapping WHERE conversation_id=$1`, created.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	call(auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000088", AuthType: "token", Permissions: granted("00000000-0000-0000-0000-000000000007").Permissions}, `{"is_private":true,"author_id":"00000000-0000-0000-0000-000000000008"}`, 200)
	var private bool
	var author objectids.UserID
	var after int
	if err := pool.QueryRow(ctx, `SELECT is_private,author_id,(SELECT count(*) FROM p_00000000000000000000000000000001.chat_participant_mapping WHERE conversation_id=$1) FROM p_00000000000000000000000000000001.chat_conversations WHERE id=$1`, created.ID).Scan(&private, &author, &after); err != nil {
		t.Fatal(err)
	}
	if !private || author != objectids.UserIDFromTestNumber(7) || after != before {
		t.Fatalf("restriction changed identity or participants: private=%v author=%s participants=%d before=%d", private, author, after, before)
	}
	readRouter := chatAuthorityRouter(pool)
	callChatAuthority(t, readRouter, "00000000-0000-0000-0000-000000000007", "GET", path, "", 200)
	callChatAuthority(t, readRouter, "00000000-0000-0000-0000-000000000008", "GET", path, "", 404)
	if err := repo.AddParticipant(ctx, testProject, created.ID, map[string]any{"entity_name": "user", "entity_meta": map[string]any{"id": "00000000-0000-0000-0000-000000000008"}}); err != nil {
		t.Fatal(err)
	}
	callChatAuthority(t, readRouter, "00000000-0000-0000-0000-000000000008", "GET", path, "", 200)
	// The public-project prohibition still applies to an authorized creator.
	t.Setenv("ELITEA_AI_PROJECT_ID", testProject)
	call(granted("00000000-0000-0000-0000-000000000007"), `{"is_private":false}`, 400)
}

func TestChatAuthorityAdminExceptionsAndFailures(t *testing.T) {
	pool := newChatAuthorityPool(t)
	router := chatAuthorityRouter(pool)
	repo := repos.NewConversationsRepo(pool)
	ordinary, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Ordinary private"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Run private", Meta: map[string]any{"single_participant": map[string]any{"entity_name": "application"}}})
	if err != nil {
		t.Fatal(err)
	}
	w := callChatAuthority(t, router, "00000000-0000-0000-0000-000000000009", "GET", "/00000000-0000-0000-0000-000000000001/conversations", "", 200)
	if !strings.Contains(w.Body.String(), "Ordinary private") {
		t.Fatal("admin list exception missing")
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000009", "GET", "/00000000-0000-0000-0000-000000000001/conversations/"+ordinary.ID, "", 404)
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000009", "GET", "/00000000-0000-0000-0000-000000000001/conversations/"+run.ID, "", 200)
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", "/00000000-0000-0000-0000-000000000001/conversations/"+run.ID, "", 404)
	callChatAuthority(t, router, "", "GET", "/00000000-0000-0000-0000-000000000001/conversations", "", 403)
	if _, err := pool.Exec(context.Background(), `ALTER TABLE public.auth_core__project_role RENAME COLUMN name TO broken_name`); err != nil {
		t.Fatal(err)
	}
	w = callChatAuthority(t, router, "00000000-0000-0000-0000-000000000009", "GET", "/00000000-0000-0000-0000-000000000001/conversations", "", 500)
	if strings.Contains(w.Body.String(), "broken_name") || strings.Contains(w.Body.String(), "SQLSTATE") {
		t.Fatal("database failure leaked")
	}
}

func TestChatAuthoritySettingsRequireMappedParticipant(t *testing.T) {
	pool := newChatAuthorityPool(t)
	repo := repos.NewConversationsRepo(pool)
	conversation, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Settings owner"})
	if err != nil {
		t.Fatal(err)
	}
	router := chatAuthorityRouter(pool)
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "PUT", "/00000000-0000-0000-0000-000000000001/conversations/"+conversation.ID+"/participants/2147483647", `{"steps_limit":12}`, 404)
	var participantID string
	if err := pool.QueryRow(context.Background(), `SELECT participant_id::text FROM p_00000000000000000000000000000001.chat_participant_mapping WHERE conversation_id=$1 ORDER BY participant_id LIMIT 1`, conversation.ID).Scan(&participantID); err != nil {
		t.Fatal(err)
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "PUT", "/00000000-0000-0000-0000-000000000001/conversations/"+conversation.ID+"/participants/"+participantID, `{"steps_limit":12}`, 200)
	var limit int
	if err := pool.QueryRow(context.Background(), `SELECT (entity_settings->>'steps_limit')::integer FROM p_00000000000000000000000000000001.chat_participant_mapping WHERE conversation_id=$1 AND participant_id=$2`, conversation.ID, participantID).Scan(&limit); err != nil || limit != 12 {
		t.Fatalf("mapped settings were not persisted: limit=%d error=%v", limit, err)
	}
}

func TestChatAuthorityMessageCanvasAndTokenOwner(t *testing.T) {
	pool := newChatAuthorityPool(t)
	repo := repos.NewConversationsRepo(pool)
	tokenContext := auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000099", TokenID: "00000000-0000-0000-0000-000000000099", UserID: "00000000-0000-0000-0000-000000000007", AuthType: "token"})
	conversation, err := repo.Create(tokenContext, testProject, conversations.Conversation{Name: "Token owner", CreatedBy: "00000000-0000-0000-0000-000000000099"})
	if err != nil {
		t.Fatal(err)
	}
	if conversation.CreatedBy != "00000000-0000-0000-0000-000000000007" {
		t.Fatalf("token row became author: %s", conversation.CreatedBy)
	}
	var messageID, messageUUID, canvasID, canvasUUID string
	if err := pool.QueryRow(context.Background(), `INSERT INTO p_00000000000000000000000000000001.chat_message_group(conversation_id, created_at) VALUES ($1, now() AT TIME ZONE 'UTC') RETURNING id::text,id::text`, conversation.ID).Scan(&messageID, &messageUUID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(context.Background(), `INSERT INTO p_00000000000000000000000000000001.chat_message_items(message_group_id,item_type,order_index,created_at) VALUES ($1,'canvas_message',0,now() AT TIME ZONE 'UTC') RETURNING id::text,id::text`, messageID).Scan(&canvasID, &canvasUUID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO p_00000000000000000000000000000001.chat_messages_canvas(id, name, canvas_type) VALUES ($1, 'Canvas', 'code')`, canvasID); err != nil {
		t.Fatal(err)
	}
	router := chatAuthorityRouter(pool)
	for _, resource := range []struct{ kind, id string }{{"message", messageID}, {"message", messageUUID}, {"canvas", canvasID}, {"canvas", canvasUUID}} {
		if err := repo.AuthorizeChatResource(tokenContext, testProject, resource.kind, resource.id); err != nil {
			t.Fatalf("token owner cannot read %s: %v", resource.kind, err)
		}
		prefix := "/00000000-0000-0000-0000-000000000001/messages/"
		if resource.kind == "canvas" {
			prefix = "/00000000-0000-0000-0000-000000000001/canvas/"
		}
		callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", prefix+resource.id, "", 404)
	}
	unresolved := auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000099", TokenID: "00000000-0000-0000-0000-000000000099", AuthType: "token"})
	if err := repo.AuthorizeChatResource(unresolved, testProject, "conversation", conversation.ID); err == nil {
		t.Fatal("unresolved token received user access")
	}
}

// A canvas WRITE takes the participant rule (the rule sending a message
// applies), not the read rule. On a PUBLIC conversation every project member
// may READ the canvas, but a non-participant must not rewrite text the chat
// history hands the model as its own earlier answer — neither by editing an
// existing canvas nor by carving a new one out of a message. Adding the member
// as a participant is what grants the write.
func TestChatAuthorityCanvasWritesRequireParticipant(t *testing.T) {
	pool := newChatAuthorityPool(t)
	repo := repos.NewConversationsRepo(pool)
	ctx := context.Background()
	publicFlag := false
	conversation, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Public canvas", IsPrivate: &publicFlag})
	if err != nil {
		t.Fatal(err)
	}
	var messageID, canvasID, canvasUUID string
	if err := pool.QueryRow(ctx, `INSERT INTO p_00000000000000000000000000000001.chat_message_group(conversation_id, created_at) VALUES ($1, now() AT TIME ZONE 'UTC') RETURNING id::text`, conversation.ID).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO p_00000000000000000000000000000001.chat_message_items(message_group_id,item_type,order_index,created_at) VALUES ($1,'canvas_message',0,now() AT TIME ZONE 'UTC') RETURNING id::text,id::text`, messageID).Scan(&canvasID, &canvasUUID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.chat_messages_canvas(id, name, canvas_type) VALUES ($1, 'Canvas', 'code')`, canvasID); err != nil {
		t.Fatal(err)
	}
	router := chatAuthorityRouter(pool)
	for _, id := range []string{canvasID, canvasUUID} {
		// The READ rule still admits the member: the conversation is public.
		if err := repo.AuthorizeChatResource(chatActor("00000000-0000-0000-0000-000000000008"), testProject, "canvas", id); err != nil {
			t.Fatalf("public canvas read refused: %v", err)
		}
		if err := repo.AuthorizeChatWrite(chatActor("00000000-0000-0000-0000-000000000008"), testProject, "canvas", id); err == nil {
			t.Fatal("a non-participant may write a public conversation's canvas")
		}
		callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "PUT", "/00000000-0000-0000-0000-000000000001/canvas/"+id, `{"canvas_content":"rewritten"}`, 404)
		// The author is a participant (Create maps them).
		if err := repo.AuthorizeChatWrite(chatActor("00000000-0000-0000-0000-000000000007"), testProject, "canvas", id); err != nil {
			t.Fatalf("the author cannot write their own canvas: %v", err)
		}
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "POST", "/00000000-0000-0000-0000-000000000001/canvases", fmt.Sprintf(`{"message_group_id":%q,"message_item_id":%q}`, messageID, canvasID), 404)
	if err := repo.AuthorizeChatWrite(chatActor("00000000-0000-0000-0000-000000000008"), testProject, "message", messageID); err == nil {
		t.Fatal("a non-participant may carve a canvas in a public conversation")
	}
	// An administrator's read exceptions do not extend to writes either.
	if err := repo.AuthorizeChatWrite(chatActor("00000000-0000-0000-0000-000000000009"), testProject, "canvas", canvasID); err == nil {
		t.Fatal("a non-participant administrator may write a canvas")
	}
	if err := repo.AddParticipant(ctx, testProject, conversation.ID, map[string]any{"entity_name": "user", "entity_meta": map[string]any{"id": "00000000-0000-0000-0000-000000000008"}}); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct{ kind, id string }{{"canvas", canvasID}, {"canvas", canvasUUID}, {"message", messageID}} {
		if err := repo.AuthorizeChatWrite(chatActor("00000000-0000-0000-0000-000000000008"), testProject, check.kind, check.id); err != nil {
			t.Fatalf("a participant cannot write %s %s: %v", check.kind, check.id, err)
		}
	}
	if err := repo.AuthorizeChatWrite(context.Background(), testProject, "canvas", canvasID); err == nil {
		t.Fatal("an unauthenticated write was admitted")
	}
}

func TestChatAuthoritySupportFoldersAndCreationRollback(t *testing.T) {
	pool := newChatAuthorityPool(t)
	repo := repos.NewConversationsRepo(pool)
	router := chatAuthorityRouter(pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('support_assistant','support_project_id',to_jsonb('00000000-0000-0000-0000-000000000001'::text), now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	conversation, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Private support", Source: "support"})
	if err != nil {
		t.Fatal(err)
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000009", "GET", "/00000000-0000-0000-0000-000000000001/conversations/"+conversation.ID, "", 200)
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", "/00000000-0000-0000-0000-000000000001/conversations/"+conversation.ID, "", 404)
	w := callChatAuthority(t, router, "00000000-0000-0000-0000-000000000009", "GET", "/00000000-0000-0000-0000-000000000001/folders?grouped=true", "", 200)
	if !strings.Contains(w.Body.String(), "Private support") {
		t.Fatal("support admin cannot see support conversation")
	}
	w = callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "GET", "/00000000-0000-0000-0000-000000000001/folders?grouped=true", "", 200)
	if strings.Contains(w.Body.String(), "Private support") {
		t.Fatal("support conversation leaked to another participant")
	}
	// Fail after the new conversation and its first participant exist.
	if _, err := pool.Exec(ctx, `CREATE FUNCTION p_00000000000000000000000000000001.refuse_dummy() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF (SELECT entity_name FROM p_00000000000000000000000000000001.chat_participants WHERE id=NEW.participant_id)='dummy' THEN RAISE EXCEPTION 'fixture failure'; END IF; RETURN NEW; END $$;
CREATE TRIGGER refuse_dummy BEFORE INSERT ON p_00000000000000000000000000000001.chat_participant_mapping FOR EACH ROW EXECUTE FUNCTION p_00000000000000000000000000000001.refuse_dummy()`); err != nil {
		t.Fatal(err)
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000008", "POST", "/00000000-0000-0000-0000-000000000001/conversations", `{"name":"Must rollback"}`, 500)
	var conversationsCount, actorsCount int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM p_00000000000000000000000000000001.chat_conversations),(SELECT count(*) FROM p_00000000000000000000000000000001.chat_participants WHERE entity_name='user' AND entity_meta->>'id'='00000000-0000-0000-0000-000000000008')`).Scan(&conversationsCount, &actorsCount); err != nil {
		t.Fatal(err)
	}
	if conversationsCount != 1 || actorsCount != 0 {
		t.Fatalf("partial create persisted: conversations=%d actors=%d", conversationsCount, actorsCount)
	}
}

type chatContextGate bool

func (g chatContextGate) ContextManagementEnabled(context.Context, string) (bool, error) {
	return bool(g), nil
}

type chatReasoningModel bool

func (g chatReasoningModel) ModelReasoning(context.Context, string, string) (configurationapp.ModelReasoningInfo, error) {
	return configurationapp.ModelReasoningInfo{Found: true, SupportsReasoning: bool(g)}, nil
}

func TestChatAuthorityPersonalizationContextAndParticipantMutations(t *testing.T) {
	pool := newChatAuthorityPool(t)
	if _, err := pool.Exec(context.Background(), `INSERT INTO centry.social_users (id, user_id, personalization, default_context_management, default_summarization) VALUES (7, '00000000-0000-0000-0000-000000000007', '{"persona":"developer","default_instructions":"Wrong fallback","personality_instructions":{"developer":"Selected instructions","analyst":"Other persona"}}','{"max_context_tokens":64000}',NULL)`); err != nil {
		t.Fatal(err)
	}
	dbtest.On(pool).SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{
		ID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(3),
		LLMSettings: json.RawMessage(`{"model_name":"model","reasoning_effort":"low"}`)})
	repo := repos.NewConversationsRepo(pool)
	h := conversations.NewHandler(repo).WithPool(pool).WithUserContextDefaults(repos.NewUserContextDefaultsRepo(pool)).WithContextManagementGate(chatContextGate(true)).WithReasoningModels(chatReasoningModel(true))
	r := chi.NewRouter()
	r.Post("/{projectID}/conversations", h.Create)
	r.Put("/{projectID}/conversations/{conversationID}", h.Update)
	r.Get("/{projectID}/conversations/{conversationID}/participants/{participantID}", h.GetParticipant)
	r.Delete("/{projectID}/conversations/{conversationID}/participants/{participantID}", h.RemoveParticipant)
	r.Put("/{projectID}/conversations/{conversationID}/participants/{participantID}", h.UpdateEntitySettings)
	w := callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "POST", "/00000000-0000-0000-0000-000000000001/conversations", `{"name":"With defaults","participants":[{"entity_name":"application","entity_meta":{"id":"00000000-0000-0000-0000-000000000041"},"entity_settings":{"version_id":"00000000-0000-0000-0000-000000000003"}}]}`, 201)
	var created conversations.Conversation
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Instructions != "Selected instructions" || created.Meta["persona"] != "developer" {
		t.Fatalf("defaults lost: %+v", created)
	}
	strategy, ok := created.Meta["context_strategy"].(map[string]any)
	if !ok || strategy["max_context_tokens"] != float64(64000) {
		t.Fatalf("context not snapshotted: %+v", created.Meta)
	}
	var userID, appID objectids.ParticipantID
	for _, p := range created.Participants {
		if p.EntityName == "user" {
			userID = p.ID
		}
		if p.EntityName == "application" {
			appID = p.ID
		}
	}
	path := fmt.Sprintf("/00000000-0000-0000-0000-000000000001/conversations/%s/participants/%s", created.ID, userID)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000008", "GET", path, "", 404)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "GET", path, "", 200)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "DELETE", path, "", 400)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", "/00000000-0000-0000-0000-000000000001/conversations/"+created.ID, `{"instructions":""}`, 200)
	persisted, err := repo.Get(chatActor("00000000-0000-0000-0000-000000000007"), testProject, created.ID)
	if err != nil || persisted.Instructions != "" {
		t.Fatalf("clear instructions failed: %+v %v", persisted, err)
	}
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", "/00000000-0000-0000-0000-000000000001/conversations/"+created.ID, `{"is_private":false}`, 200)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", "/00000000-0000-0000-0000-000000000001/conversations/"+created.ID, `{"is_private":true}`, 200)
	appPath := fmt.Sprintf("/00000000-0000-0000-0000-000000000001/conversations/%s/participants/%s", created.ID, appID)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", appPath, `{"llm_settings":{}}`, 200)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", appPath, `{"llm_settings":{"model_name":"model","reasoning_effort":"high"}}`, 400)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", appPath, `{"version_id":"00000000-0000-0000-0000-000000000003","llm_settings":{"model_name":"model","reasoning_effort":"high"}}`, 400)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", appPath, `{"version_id":"00000000-0000-0000-0000-000000000003","llm_settings":{"model_name":"model","reasoning_effort":"low"}}`, 200)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", path, `{"llm_settings":{"model_name":"model","temperature":0.3,"reasoning_effort":"high"}}`, 400)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", path, `{"llm_settings":{"model_name":"model","temperature":0.3}}`, 400)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "PUT", path, `{"llm_settings":{"model_name":"model","reasoning_effort":"high"}}`, 200)
	if _, err := pool.Exec(context.Background(), `UPDATE p_00000000000000000000000000000001.chat_conversations SET attachment_participant_id=$1 WHERE id=$2`, appID, created.ID); err != nil {
		t.Fatal(err)
	}
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "DELETE", appPath, "", 204)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "GET", appPath, "", 404)
	callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "DELETE", appPath, "", 404)
	var attachment *objectids.ParticipantID
	if err := pool.QueryRow(context.Background(), `SELECT attachment_participant_id FROM p_00000000000000000000000000000001.chat_conversations WHERE id=$1`, created.ID).Scan(&attachment); err != nil || attachment != nil {
		t.Fatalf("attachment participant not cleared: %v %v", attachment, err)
	}
	// An explicitly present persona map with no selected entry cannot use flat
	// legacy text or another persona's instructions.
	if _, err := pool.Exec(context.Background(), `UPDATE centry.social_users SET personalization='{"persona":"missing","default_instructions":"Wrong fallback","personality_instructions":{"developer":"Other persona"}}'`); err != nil {
		t.Fatal(err)
	}
	h.WithContextManagementGate(chatContextGate(false))
	w = callChatAuthority(t, r, "00000000-0000-0000-0000-000000000007", "POST", "/00000000-0000-0000-0000-000000000001/conversations", `{"name":"No default bleed"}`, 201)
	var next conversations.Conversation
	if err := json.Unmarshal(w.Body.Bytes(), &next); err != nil {
		t.Fatal(err)
	}
	if next.Instructions != "" || next.Meta["default_instructions"] != nil || next.Meta["context_strategy"] != nil {
		t.Fatalf("disabled or foreign defaults applied: %+v", next)
	}
}

func TestChatAuthorityParticipantBatchRollsBack(t *testing.T) {
	pool := newChatAuthorityPool(t)
	repo := repos.NewConversationsRepo(pool)
	conv, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Existing chat"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(context.Background(), `CREATE FUNCTION p_00000000000000000000000000000001.fail_second_participant() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.entity_meta->>'id'='00000000-0000-0000-0000-000000000008' THEN RAISE EXCEPTION 'fixture failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER fail_second BEFORE INSERT ON p_00000000000000000000000000000001.chat_participants FOR EACH ROW EXECUTE FUNCTION p_00000000000000000000000000000001.fail_second_participant();`)
	if err != nil {
		t.Fatal(err)
	}
	router := chatAuthorityRouter(pool)
	path := "/00000000-0000-0000-0000-000000000001/conversations/" + conv.ID + "/participants"
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "POST", path, `[{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000009"}},{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000008"}}]`, 500)
	var leaked int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM p_00000000000000000000000000000001.chat_participants WHERE entity_meta->>'id'='00000000-0000-0000-0000-000000000009'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("batch leaked first participant: %d %v", leaked, err)
	}
	callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "POST", path, `{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000009"}}`, 200)
}
