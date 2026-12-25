package conversations_test

// FU-244, review item 1: the participant composition check reads only a project
// the caller may use for a conversation participant. The conversation's own
// project is read (the route authorized the caller for it); another project only
// when the caller may act inside it, or for a version the catalogue project
// publishes; anything else is refused as not found before anything is read in
// it, and nothing of it is named.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// pguid is the GUID text of the project, application or version of test number n.
func pguid(n int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", n) }

// seedParticipantCatalogue builds what these tests read. Project 1 is the
// conversation's project, project 2 the catalogue (published agent 50 with
// version 50, draft agent 51 with version 51, and a draft version 52 of agent
// 50) and project 3 another project, whose agent with the same GUIDs as project
// 1's leaf closes a cycle named "Secret". Actor 8 is a member of the catalogue
// project (role 3); actor 7 is not. With admin set, actor 9 is a platform
// administrator: membership admits it everywhere, but a project that does not
// exist is still not found.
func seedParticipantCatalogue(t *testing.T, pool *pgxpool.Pool, admin bool) {
	t.Helper()
	ctx := context.Background()
	db := dbtest.On(pool)
	db.CreateProject(t, objectids.ProjectIDFromTestNumber(3), "other project")
	if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user (id, email, name) VALUES ('00000000-0000-0000-0000-000000000010', 'u10@example.test', 'U10') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if admin {
		if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__role (name, mode)
SELECT 'super_admin', 'administration'
WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__role WHERE name = 'super_admin' AND mode = 'administration');
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT '00000000-0000-0000-0000-000000000009', id FROM public.auth_core__role WHERE name = 'super_admin' AND mode = 'administration';`); err != nil {
			t.Fatal(err)
		}
	}
	app := func(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }
	version := func(n uint64) objectids.ApplicationVersionID { return objectids.ApplicationVersionIDFromTestNumber(n) }
	db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{ID: app(1), VersionID: version(1), Name: "Leaf", Type: "agent"})
	two := objectids.ProjectIDFromTestNumber(2)
	db.SeedAgent(t, two, dbtest.AgentSeed{ID: app(50), VersionID: version(50), Name: "Catalogue agent", Type: "agent", Status: "published"})
	db.SeedAgent(t, two, dbtest.AgentSeed{ID: app(51), VersionID: version(51), Name: "Catalogue draft", Type: "agent"})
	if _, err := pool.Exec(ctx, `INSERT INTO `+schemaOf(two)+`.application_versions (id, application_id, name, status, author_id, agent_type, instructions, created_at)
VALUES ($1, $2, 'draft', 'draft', '00000000-0000-0000-0000-000000000001', 'agent', '', now() AT TIME ZONE 'utc')`, version(52), app(50)); err != nil {
		t.Fatal(err)
	}
	three := objectids.ProjectIDFromTestNumber(3)
	db.SeedAgent(t, three, dbtest.AgentSeed{ID: app(1), VersionID: version(1), Name: "Secret", Type: "agent"})
	tool := db.SeedToolkit(t, three, dbtest.ToolkitSeed{ID: objectids.ToolkitIDFromTestNumber(1), Name: "Secret", Type: "application",
		Settings: json.RawMessage(`{"application_id":"` + app(1).String() + `", "application_version_id":"` + version(1).String() + `"}`)})
	if _, err := pool.Exec(ctx, `INSERT INTO `+schemaOf(three)+`.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, created_at) VALUES ($1, $2, 'agent', $3, now() AT TIME ZONE 'utc')`,
		version(1), app(1), tool); err != nil {
		t.Fatal(err)
	}
}

// schemaOf is the tenant schema of a project.
func schemaOf(id objectids.ProjectID) string {
	return "p_" + strings.ReplaceAll(id.String(), "-", "")
}

// projectField is the JSON text a body names a project with: a number is the
// project of that test number, anything else (a quoted string) is kept.
func projectField(project string) string {
	if n, err := strconv.Atoi(project); err == nil {
		return `"` + pguid(n) + `"`
	}
	return project
}

func TestParticipantProjectIsAuthorizedBeforeItsCompositionIsRead(t *testing.T) {
	pool := newChatAuthorityPool(t)
	ctx := context.Background()
	// p_1: the conversation's project. p_2: the catalogue (ELITEA_AI_PROJECT_ID=2).
	// p_3: another project, whose agent with the same ids closes a cycle named "Secret".
	seedParticipantCatalogue(t, pool, true)
	repo := repos.NewConversationsRepo(pool)
	conv, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Participants"})
	if err != nil {
		t.Fatal(err)
	}
	memberConv, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000008"), testProject, conversations.Conversation{Name: "Member participants"})
	if err != nil {
		t.Fatal(err)
	}
	adminConv, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000009"), testProject, conversations.Conversation{Name: "Administrator participants"})
	if err != nil {
		t.Fatal(err)
	}
	router := chatAuthorityRouter(pool)
	path := "/00000000-0000-0000-0000-000000000001/conversations/" + conv.ID + "/participants"
	memberPath := "/00000000-0000-0000-0000-000000000001/conversations/" + memberConv.ID + "/participants"
	adminPath := "/00000000-0000-0000-0000-000000000001/conversations/" + adminConv.ID + "/participants"
	body := func(project string, application, version int) string {
		meta := fmt.Sprintf(`"id": %q, "name": "agent"`, pguid(application))
		if project != "" {
			meta += `, "project_id": ` + projectField(project)
		}
		return fmt.Sprintf(`{"entity_name": "application", "entity_meta": {%s}, "entity_settings": {"version_id": %q}}`, meta, pguid(version))
	}
	// A token acts as its owning user (or not at all); the same answers as a session.
	tokenPath := path
	for _, tc := range []struct {
		name   string
		user   auth.User
		body   string
		status int
	}{
		{"token of the conversation's author: own project", auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000071", AuthType: "token"}, body("1", 1, 1), http.StatusOK},
		{"token of the conversation's author: foreign project", auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000071", AuthType: "token"}, body("3", 1, 1), http.StatusNotFound},
		{"token without an owning user", auth.User{TokenID: "00000000-0000-0000-0000-000000000072", AuthType: "token"}, body("1", 1, 1), http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callAsChatPrincipal(t, router, tc.user, "POST", tokenPath, tc.body, tc.status)
		})
	}
	for _, tc := range []struct {
		name   string
		actor  string
		body   string
		status int
		path   string
	}{
		// The route's own answers, before any participant is read.
		{"unauthenticated", "", body("1", 1, 1), http.StatusForbidden, ""},
		{"another user, not in the conversation's project", "00000000-0000-0000-0000-000000000010", body("1", 1, 1), http.StatusNotFound, ""},
		{"a project member who cannot see the private conversation", "00000000-0000-0000-0000-000000000008", body("1", 1, 1), http.StatusNotFound, ""},
		{"a foreign project's agent", "00000000-0000-0000-0000-000000000007", body("3", 1, 1), http.StatusNotFound, ""},
		{"a project that does not exist", "00000000-0000-0000-0000-000000000007", body("99", 1, 1), http.StatusNotFound, ""},
		{"a malformed project", "00000000-0000-0000-0000-000000000007", body(`"x"`, 1, 1), http.StatusBadRequest, ""},
		{"an unpublished catalogue version", "00000000-0000-0000-0000-000000000007", body("2", 51, 51), http.StatusNotFound, ""},
		{"the conversation's own project", "00000000-0000-0000-0000-000000000007", body("1", 1, 1), http.StatusOK, ""},
		{"no project: the conversation's own", "00000000-0000-0000-0000-000000000007", body("", 1, 1), http.StatusOK, ""},
		{"a published catalogue version", "00000000-0000-0000-0000-000000000007", body("2", 50, 50), http.StatusOK, ""},
		// A member of the participant's project may use its unpublished agents,
		// as on every other surface of that project; not another project's.
		{"a member of the catalogue project: an unpublished version", "00000000-0000-0000-0000-000000000008", body("2", 51, 51), http.StatusOK, memberPath},
		{"a member of the catalogue project: a project it is not in", "00000000-0000-0000-0000-000000000008", body("3", 1, 1), http.StatusNotFound, memberPath},
		{"a platform administrator: a project that does not exist", "00000000-0000-0000-0000-000000000009", body("99", 1, 1), http.StatusNotFound, adminPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := path
			if tc.path != "" {
				target = tc.path
			}
			w := callChatAuthority(t, router, tc.actor, "POST", target, tc.body, tc.status)
			if strings.Contains(w.Body.String(), "Secret") {
				t.Fatalf("a foreign project's application was named: %s", w.Body.String())
			}
		})
	}
	// Nothing of the refused projects was mapped.
	var mapped int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_participants WHERE entity_name = 'application'
		AND entity_meta->>'project_id' IN ($1, $2, 'x')`, pguid(3), pguid(99)).Scan(&mapped); err != nil {
		t.Fatal(err)
	}
	if mapped != 0 {
		t.Fatalf("%d refused participants were written", mapped)
	}
}

// callAsChatPrincipal is callChatAuthority for an arbitrary principal (a token).
func callAsChatPrincipal(t *testing.T, router http.Handler, user auth.User, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(auth.ContextWithUser(context.Background(), user))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, w.Code, want, w.Body.String())
	}
	return w
}

// Review round 2 (A): switching a participant's version and creating a
// conversation with participants authorize the participant's project the same
// way, inside the write's own transaction; a refused switch changes nothing and
// a refused create creates nothing.
func TestParticipantVersionSwitchAndCreateAuthorizeTheParticipantsProject(t *testing.T) {
	pool := newChatAuthorityPool(t)
	ctx := context.Background()
	seedParticipantCatalogue(t, pool, false)
	repo := repos.NewConversationsRepo(pool)
	conv, err := repo.Create(chatActor("00000000-0000-0000-0000-000000000007"), testProject, conversations.Conversation{Name: "Switches"})
	if err != nil {
		t.Fatal(err)
	}
	// Participants stored before the add check existed (written directly).
	stored := func(project, application, version int) string {
		var participant objectids.ParticipantID
		if err := pool.QueryRow(ctx, `
WITH participant AS (
  INSERT INTO p_00000000000000000000000000000001.chat_participants (entity_name, entity_meta, meta)
  VALUES ('application', jsonb_build_object('id', $1::text, 'project_id', $2::text, 'name', 'stored'), '{"name": "stored"}')
  RETURNING id)
INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
SELECT c.id, participant.id, jsonb_build_object('version_id', $3::text), now() AT TIME ZONE 'UTC' FROM participant, p_00000000000000000000000000000001.chat_conversations c WHERE c.id = $4::uuid
RETURNING participant_id`, pguid(application), pguid(project), pguid(version), conv.ID).Scan(&participant); err != nil {
			t.Fatalf("store participant: %v", err)
		}
		return fmt.Sprint(participant)
	}
	foreign, missing, catalogue := stored(3, 1, 1), stored(99, 1, 1), stored(2, 50, 50)
	router := chatAuthorityRouter(pool)
	put := func(participant string, version int, want int) {
		t.Helper()
		callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "PUT", "/00000000-0000-0000-0000-000000000001/conversations/"+conv.ID+"/participants/"+participant,
			fmt.Sprintf(`{"version_id": %q}`, pguid(version)), want)
	}
	put(foreign, 2, http.StatusNotFound)
	put(missing, 2, http.StatusNotFound)
	put(catalogue, 52, http.StatusNotFound) // an unpublished catalogue version, actor 7 not a member
	put(catalogue, 50, http.StatusOK)
	var versions []string
	if err := pool.QueryRow(ctx, `SELECT array_agg(entity_settings->>'version_id' ORDER BY participant_id) FROM p_00000000000000000000000000000001.chat_participant_mapping
		WHERE participant_id::text = ANY($1)`, []string{foreign, missing}).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if strings.Join(versions, ",") != pguid(1)+","+pguid(1) {
		t.Fatalf("a refused switch changed the stored versions: %v", versions)
	}

	create := func(name, project string, application, version int, want int) {
		t.Helper()
		callChatAuthority(t, router, "00000000-0000-0000-0000-000000000007", "POST", "/00000000-0000-0000-0000-000000000001/conversations", fmt.Sprintf(
			`{"name": %q, "participants": [{"entity_name": "application", "entity_meta": {"id": %q, "name": "agent", "project_id": %s}, "entity_settings": {"version_id": %q}}]}`,
			name, pguid(application), projectField(project), pguid(version)), want)
	}
	create("create foreign", "3", 1, 1, http.StatusNotFound)
	create("create missing", "99", 1, 1, http.StatusNotFound)
	create("create catalogue draft", "2", 50, 52, http.StatusNotFound)
	create("create catalogue", "2", 50, 50, http.StatusCreated)
	var created []string
	if err := pool.QueryRow(ctx, `SELECT coalesce(array_agg(name ORDER BY name), '{}') FROM p_00000000000000000000000000000001.chat_conversations WHERE name LIKE 'create %'`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if strings.Join(created, ",") != "create catalogue" {
		t.Fatalf("a refused create left conversations: %v", created)
	}
}
