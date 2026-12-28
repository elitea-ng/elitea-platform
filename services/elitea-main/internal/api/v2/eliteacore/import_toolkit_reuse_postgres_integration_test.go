package eliteacore_test

// Reusing an existing toolkit when a file is imported (#4509): the check the
// preview asks, the choice the import carries, and the rules the server holds
// to on every path that imports (the import route, the team import, a
// pipeline).
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL). The database is
// the real migration corpus, project 1.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
)

const (
	tkReuseAttach = "models.applications.tool.patch"
	tkReuseList   = "models.applications.tools.list"
)

type tkReuseResolver struct{ permissions []string }

func (r tkReuseResolver) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{UserID: importLinkPrincipal, Permissions: r.permissions}, nil
}

// tkReuseRouter mounts the three routes the feature touches, signed in as the
// import principal, holding the given permissions.
func tkReuseRouter(pool *pgxpool.Pool, permissions ...string) chi.Router {
	handler := eliteacore.NewHandler(pool, eliteacore.WithPermissionResolver(tkReuseResolver{permissions}))
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			user := auth.User{ID: importLinkPrincipal.String()}
			next.ServeHTTP(w, request.WithContext(auth.ContextWithUser(request.Context(), user)))
		})
	})
	router.Post("/elitea_core/import_wizard/prompt_lib/{projectID}", handler.ExportImportPost)
	router.Post("/elitea_core/team_import/prompt_lib/{projectID}", handler.TeamImportPost)
	router.Post("/elitea_core/toolkit_import_check/prompt_lib/{projectID}", handler.CheckToolkitImport)
	return router
}

func tkReusePost(t *testing.T, router chi.Router, route string, body any) (int, map[string]any, string) {
	t.Helper()
	recorder := teamImportPost(t, router, "/elitea_core/"+route+"/prompt_lib/00000000-0000-0000-0000-000000000001", body)
	var decoded map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &decoded)
	return recorder.Code, decoded, recorder.Body.String()
}

// tkReuseSeed writes an existing toolkit row of the project, as a person
// would have created it, and answers its id.
func tkReuseSeed(t *testing.T, pool *pgxpool.Pool, name, toolkitType string, settings map[string]any) objectids.ToolkitID {
	t.Helper()
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	var id objectids.ToolkitID
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO p_00000000000000000000000000000001.elitea_tools (name, type, settings, owner_id, author_id, description, meta, created_at)
		VALUES ($1, $2, $3::jsonb, '00000000-0000-0000-0000-000000000001', $4, '', '{}'::jsonb, now() AT TIME ZONE 'UTC') RETURNING id`,
		name, toolkitType, string(encoded), importLinkPrincipal).Scan(&id); err != nil {
		t.Fatalf("seed the toolkit %q: %v", name, err)
	}
	return id
}

// tkReuseSnapshot is the whole stored row, system columns included: the row
// version (xmin) and its place (ctid) move on any write, so an equal snapshot
// is a row nobody wrote.
func tkReuseSnapshot(t *testing.T, pool *pgxpool.Pool, id objectids.ToolkitID) string {
	t.Helper()
	var snapshot string
	if err := pool.QueryRow(t.Context(),
		`SELECT to_jsonb(t)::text || '|' || t.xmin::text || '|' || t.ctid::text FROM p_00000000000000000000000000000001.elitea_tools t WHERE t.id = $1`, id).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot the toolkit %s: %v", id, err)
	}
	return snapshot
}

func tkReuseEntry(uuid, name, toolkitType string, settings map[string]any, existing objectids.ToolkitID) map[string]any {
	entry := map[string]any{
		"entity": "toolkits", "import_uuid": uuid, "name": name, "type": toolkitType, "settings": settings,
	}
	if !existing.IsZero() {
		entry["use_existing_toolkit_id"] = existing.String()
	}
	return entry
}

func tkReuseDocument(agents []map[string]any, toolkits ...map[string]any) map[string]any {
	list := make([]map[string]any, 0, len(toolkits))
	list = append(list, toolkits...)
	return map[string]any{"applications": agents, "toolkits": list}
}

// tkReuseLinks reads the tool links of the agent: tool id to its stored list.
func tkReuseLinks(t *testing.T, pool *pgxpool.Pool, agentName string) map[string][]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT m.tool_id, m.selected_tools::text FROM p_00000000000000000000000000000001.entity_tool_mapping m
		JOIN p_00000000000000000000000000000001.applications a ON a.id = m.entity_id WHERE a.name = $1 ORDER BY m.id`, agentName)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	links := map[string][]string{}
	for rows.Next() {
		var toolID string
		var raw string
		if err := rows.Scan(&toolID, &raw); err != nil {
			t.Fatal(err)
		}
		var names []string
		if err := json.Unmarshal([]byte(raw), &names); err != nil {
			t.Fatalf("the stored tool list %s is not an array of names", raw)
		}
		if _, twice := links[toolID]; twice {
			t.Fatalf("agent %q links toolkit %s twice", agentName, toolID)
		}
		links[toolID] = names
	}
	return links
}

func tkReuseToolkitResult(t *testing.T, body map[string]any, index int) map[string]any {
	t.Helper()
	result, _ := body["result"].(map[string]any)
	list, _ := result["toolkits"].([]any)
	if index >= len(list) {
		t.Fatalf("result.toolkits has %d entries, want index %d: %v", len(list), index, body)
	}
	entry, _ := list[index].(map[string]any)
	return entry
}

func TestImportReusesAnExistingToolkitWithoutWritingToIt(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{
		"url": "https://example.invalid/repo", "selected_tools": []string{"get_issue", "list_issues", "create_issue"},
		"token": "{{secret.repo_token}}",
	})
	before := tkReuseSnapshot(t, pool, existing)

	code, body, raw := tkReusePost(t, router, "import_wizard", tkReuseDocument(
		[]map[string]any{teamAgent("a1", "Reuser", map[string]any{"import_uuid": "tk", "selected_tools": []string{"get_issue"}})},
		tkReuseEntry("tk", "Repo", "github", map[string]any{"url": "https://other.invalid", "token": "{{secret.theirs}}"}, existing),
	))
	if code != http.StatusCreated {
		t.Fatalf("import: got %d: %s", code, raw)
	}
	if got := countRows(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.elitea_tools`); got != 1 {
		t.Fatalf("the import wrote a toolkit row: %d rows, want the 1 that existed", got)
	}
	if after := tkReuseSnapshot(t, pool, existing); after != before {
		t.Fatalf("the existing toolkit row changed\nbefore %s\nafter  %s", before, after)
	}
	entry := tkReuseToolkitResult(t, body, 0)
	if entry["id"] != existing.String() || entry["reused"] != true {
		t.Errorf("result.toolkits[0] = %v, want the existing toolkit %s marked reused", entry, existing)
	}
	if _, set := entry["dropped_settings"]; set {
		t.Errorf("a reused toolkit reports dropped settings: %v", entry)
	}
	if _, set := entry["needs_connection"]; set {
		t.Errorf("a reused toolkit that holds a credential asks for a connection: %v", entry)
	}
	if links := tkReuseLinks(t, pool, "Reuser"); !reflect.DeepEqual(links, map[string][]string{existing.String(): {"get_issue"}}) {
		t.Errorf("links = %v, want the file's tool list on the existing toolkit", links)
	}
}

func TestReusedLinkCarriesTheFilesToolkitListWhenTheLinkNamesNone(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{"url": "u"})

	// The link names no tools and the file's toolkit selects two: the agent
	// would otherwise inherit every tool the existing toolkit lists.
	code, _, raw := tkReusePost(t, router, "import_wizard", tkReuseDocument(
		[]map[string]any{teamAgent("a1", "Narrow", map[string]any{"import_uuid": "tk"})},
		tkReuseEntry("tk", "Repo", "github", map[string]any{"selected_tools": []string{"get_issue", "list_issues"}}, existing),
	))
	if code != http.StatusCreated {
		t.Fatalf("import: got %d: %s", code, raw)
	}
	if links := tkReuseLinks(t, pool, "Narrow"); !reflect.DeepEqual(links, map[string][]string{existing.String(): {"get_issue", "list_issues"}}) {
		t.Errorf("links = %v, want the toolkit entry's own list", links)
	}
}

func TestTwoEntriesOfOneFileOnOneExistingToolkitMergeIntoOneLink(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{"url": "u"})

	code, body, raw := tkReusePost(t, router, "import_wizard", tkReuseDocument(
		[]map[string]any{teamAgent("a1", "Merged",
			map[string]any{"import_uuid": "tk-a", "selected_tools": []string{"get_issue"}},
			map[string]any{"import_uuid": "tk-b", "selected_tools": []string{"list_issues", "get_issue"}},
		)},
		tkReuseEntry("tk-a", "Repo", "github", map[string]any{}, existing),
		tkReuseEntry("tk-b", "Repo", "github", map[string]any{}, existing),
	))
	if code != http.StatusCreated {
		t.Fatalf("import: got %d (a unique violation on the link would be a 207 or 400): %s", code, raw)
	}
	if links := tkReuseLinks(t, pool, "Merged"); !reflect.DeepEqual(links, map[string][]string{existing.String(): {"get_issue", "list_issues"}}) {
		t.Errorf("links = %v, want one link with both lists merged", links)
	}
	if tkReuseToolkitResult(t, body, 0)["reused"] != true || tkReuseToolkitResult(t, body, 1)["reused"] != true {
		t.Errorf("both entries are reused: %v", body["result"])
	}
	if got := countRows(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.elitea_tools`); got != 1 {
		t.Errorf("%d toolkit rows, want 1", got)
	}
}

func TestAnEntryThatSelectsEveryToolMakesTheMergedLinkSelectEveryTool(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{"url": "u"})
	code, _, raw := tkReusePost(t, router, "import_wizard", tkReuseDocument(
		[]map[string]any{teamAgent("a1", "All",
			map[string]any{"import_uuid": "tk-a", "selected_tools": []string{"get_issue"}},
			map[string]any{"import_uuid": "tk-b"},
		)},
		tkReuseEntry("tk-a", "Repo", "github", map[string]any{}, existing),
		tkReuseEntry("tk-b", "Repo", "github", map[string]any{}, existing),
	))
	if code != http.StatusCreated {
		t.Fatalf("import: got %d: %s", code, raw)
	}
	if links := tkReuseLinks(t, pool, "All"); !reflect.DeepEqual(links, map[string][]string{existing.String(): {}}) {
		t.Errorf("links = %v, want an empty list (every tool)", links)
	}
}

func TestReusedToolkitAsksForAConnectionOnlyWhenItHasNone(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	bare := tkReuseSeed(t, pool, "Bare", "github", map[string]any{"url": "u"})
	bound := tkReuseSeed(t, pool, "Bound", "github", map[string]any{"url": "u", "token": "{{secret.t}}"})

	// The file's toolkit held a credential (it travels as nothing).
	secret := map[string]any{"token": "{{secret.theirs}}"}
	code, body, raw := tkReusePost(t, router, "import_wizard", tkReuseDocument(
		[]map[string]any{teamAgent("a1", "Connect")},
		tkReuseEntry("tk-bare", "Bare", "github", secret, bare),
		tkReuseEntry("tk-bound", "Bound", "github", secret, bound),
	))
	if code != http.StatusCreated {
		t.Fatalf("import: got %d: %s", code, raw)
	}
	if first := tkReuseToolkitResult(t, body, 0); first["needs_connection"] != true || first["dropped_settings"] != nil {
		t.Errorf("the toolkit with no connection = %v, want needs_connection and no dropped_settings", first)
	}
	if second := tkReuseToolkitResult(t, body, 1); second["needs_connection"] != nil {
		t.Errorf("the connected toolkit = %v, want no needs_connection", second)
	}
}

func TestRefusedChoicesWriteNothing(t *testing.T) {
	pool := newImportLinkPool(t)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{"url": "u"})
	application := tkReuseSeed(t, pool, "Child", "application", map[string]any{})
	hidden := tkReuseSeed(t, pool, "Secret repo", "github", map[string]any{})
	if _, err := pool.Exec(t.Context(), `
		CREATE TABLE p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL);
		CREATE TABLE p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL);
		CREATE TABLE p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL);
		INSERT INTO p_00000000000000000000000000000001.entity_folders VALUES (1, 'toolkit');
		INSERT INTO p_00000000000000000000000000000001.social_folder_items VALUES (1, 1, 'toolkit', '`+hidden.String()+`');
		INSERT INTO p_00000000000000000000000000000001.folder_access_overrides VALUES (1, 1, '`+importLinkPrincipal.String()+`', 'no_access');`); err != nil {
		t.Fatalf("seed the folder that hides a toolkit: %v", err)
	}
	snapshots := map[objectids.ToolkitID]string{existing: tkReuseSnapshot(t, pool, existing), hidden: tkReuseSnapshot(t, pool, hidden)}

	for _, test := range []struct {
		name        string
		permissions []string
		entry       map[string]any
		code        string
	}{
		{"without the permission", nil, tkReuseEntry("tk", "Repo", "github", nil, existing), "toolkit_reuse_forbidden"},
		{"without the permission, an id that does not exist", nil, tkReuseEntry("tk", "Repo", "github", nil, objectids.ToolkitIDFromTestNumber(99999)), "toolkit_reuse_forbidden"},
		{"an id that does not exist", []string{tkReuseAttach}, tkReuseEntry("tk", "Repo", "github", nil, objectids.ToolkitIDFromTestNumber(99999)), "toolkit_reuse_unavailable"},
		{"another name", []string{tkReuseAttach}, tkReuseEntry("tk", "Repository", "github", nil, existing), "toolkit_reuse_unavailable"},
		{"another case of the name", []string{tkReuseAttach}, tkReuseEntry("tk", "repo", "github", nil, existing), "toolkit_reuse_unavailable"},
		{"another type", []string{tkReuseAttach}, tkReuseEntry("tk", "Repo", "gitlab", nil, existing), "toolkit_reuse_unavailable"},
		{"an application toolkit", []string{tkReuseAttach}, tkReuseEntry("tk", "Child", "application", nil, application), "toolkit_reuse_unavailable"},
		{"a toolkit a folder hides", []string{tkReuseAttach}, tkReuseEntry("tk", "Secret repo", "github", nil, hidden), "toolkit_reuse_unavailable"},
		{"an id that is not a number", []string{tkReuseAttach}, func() map[string]any {
			entry := tkReuseEntry("tk", "Repo", "github", nil, objectids.ToolkitID{})
			entry["use_existing_toolkit_id"] = "repo"
			return entry
		}(), "toolkit_reuse_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			router := tkReuseRouter(pool, test.permissions...)
			for _, route := range []string{"import_wizard", "team_import"} {
				if route == "team_import" && test.entry["type"] == "application" {
					continue // a team import names a missing sub-agent first (422), before any choice is read
				}
				document := tkReuseDocument([]map[string]any{teamAgent("a1", "Dev Refused", map[string]any{"import_uuid": "tk"})}, test.entry)
				if route == "team_import" {
					document["team"] = map[string]any{"name": "Refused team", "members": []string{"a1"}}
				}
				code, body, raw := tkReusePost(t, router, route, document)
				if code != http.StatusConflict || body["code"] != test.code {
					t.Fatalf("%s: got %d %s, want 409 %s", route, code, raw, test.code)
				}
				if body["import_uuid"] != "tk" || body["toolkit_id"] == nil {
					t.Errorf("%s: the refusal does not name the entry: %s", route, raw)
				}
				if got := countRows(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.applications WHERE name = 'Dev Refused'`); got != 0 {
					t.Errorf("%s: a refused choice still wrote %d agents", route, got)
				}
				if got := countRows(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.elitea_tools`); got != 3 {
					t.Errorf("%s: %d toolkit rows, want the 3 that existed", route, got)
				}
			}
			for id, snapshot := range snapshots {
				if after := tkReuseSnapshot(t, pool, id); after != snapshot {
					t.Errorf("toolkit %s changed", id)
				}
			}
		})
	}
}

func TestAnAbsentChoiceKeepsToday(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{"url": "u"})
	before := tkReuseSnapshot(t, pool, existing)

	// Two entries of one file with one name never match each other, and a
	// toolkit the project already has is not reused unasked.
	code, body, raw := tkReusePost(t, router, "import_wizard", tkReuseDocument(
		[]map[string]any{teamAgent("a1", "Plain", map[string]any{"import_uuid": "tk-a"}, map[string]any{"import_uuid": "tk-b"})},
		tkReuseEntry("tk-a", "Repo", "github", map[string]any{}, objectids.ToolkitID{}),
		tkReuseEntry("tk-b", "Repo", "github", map[string]any{}, objectids.ToolkitID{}),
	))
	if code != http.StatusCreated {
		t.Fatalf("import: got %d: %s", code, raw)
	}
	if got := countRows(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.elitea_tools WHERE name = 'Repo'`); got != 3 {
		t.Errorf("%d toolkits named Repo, want the existing one and two new ones", got)
	}
	if entry := tkReuseToolkitResult(t, body, 0); entry["reused"] != nil || entry["id"] == existing.String() {
		t.Errorf("an entry with no choice = %v, want a new toolkit", entry)
	}
	if after := tkReuseSnapshot(t, pool, existing); after != before {
		t.Errorf("the existing toolkit changed")
	}
}

func TestReuseInAPipelineAndInATeamImport(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{"url": "u", "selected_tools": []string{"get_issue", "list_issues"}})
	before := tkReuseSnapshot(t, pool, existing)

	flow := teamAgent("flow", "Dev Flow", map[string]any{"import_uuid": "tk", "selected_tools": []string{"get_issue"}})
	flow["versions"].([]map[string]any)[0]["agent_type"] = "pipeline"
	member := teamAgent("member", "Dev Member", map[string]any{"import_uuid": "tk", "selected_tools": []string{"list_issues"}})
	document := tkReuseDocument([]map[string]any{flow, member}, tkReuseEntry("tk", "Repo", "github", map[string]any{}, existing))
	document["team"] = map[string]any{"name": "Reuse team", "members": []string{"flow", "member"}}

	code, body, raw := tkReusePost(t, router, "team_import", document)
	if code != http.StatusCreated {
		t.Fatalf("team import: got %d: %s", code, raw)
	}
	if entry := tkReuseToolkitResult(t, body, 0); entry["reused"] != true || entry["id"] != existing.String() {
		t.Errorf("the team import's toolkit = %v, want the existing one reused", entry)
	}
	if links := tkReuseLinks(t, pool, "Dev Flow"); !reflect.DeepEqual(links, map[string][]string{existing.String(): {"get_issue"}}) {
		t.Errorf("the pipeline's links = %v", links)
	}
	if links := tkReuseLinks(t, pool, "Dev Member"); !reflect.DeepEqual(links, map[string][]string{existing.String(): {"list_issues"}}) {
		t.Errorf("the member's links = %v", links)
	}
	if got := countRows(t, pool, `SELECT count(*) FROM elitea_chat.agent_teams WHERE project_id = '00000000-0000-0000-0000-000000000001' AND name = 'Reuse team'`); got != 1 {
		t.Errorf("the team import wrote %d teams, want 1", got)
	}
	if after := tkReuseSnapshot(t, pool, existing); after != before {
		t.Errorf("the existing toolkit changed")
	}
}

// A release that pinned the toolkit refuses to run once the toolkit's settings
// change (release_toolkit_drifted). Reusing the toolkit must leave it as it
// was, and the control below shows the same check does fire on the write the
// reuse must never make.
func TestAPinnedReleaseStillRunsAfterTheToolkitIsReused(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{
		"url": "u", "selected_tools": []string{"get_issue", "list_issues"},
	})

	reuse := func(agent string, tools ...string) {
		t.Helper()
		code, _, raw := tkReusePost(t, router, "import_wizard", tkReuseDocument(
			[]map[string]any{teamAgent(agent, agent, map[string]any{"import_uuid": "tk", "selected_tools": tools})},
			tkReuseEntry("tk", "Repo", "github", map[string]any{"url": "https://file.invalid", "selected_tools": []string{"create_issue"}}, existing),
		))
		if code != http.StatusCreated {
			t.Fatalf("import of %s: got %d: %s", agent, code, raw)
		}
	}
	reuse("Pinned", "get_issue")

	var applicationID objectids.ApplicationID
	var draftID objectids.ApplicationVersionID
	if err := pool.QueryRow(t.Context(), `
		SELECT a.id, v.id FROM p_00000000000000000000000000000001.applications a JOIN p_00000000000000000000000000000001.application_versions v ON v.application_id = a.id WHERE a.name = 'Pinned'`).
		Scan(&applicationID, &draftID); err != nil {
		t.Fatal(err)
	}
	publishedID := objectids.ApplicationVersionIDFromTestNumber(9001)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		fmt.Sprintf(`CREATE TEMP TABLE pinned_copy AS SELECT * FROM p_00000000000000000000000000000001.application_versions WHERE id = '%s'`, draftID),
		fmt.Sprintf(`UPDATE pinned_copy SET id = '%s', name = 'pinned-release', status = 'published'`, publishedID),
		`INSERT INTO p_00000000000000000000000000000001.application_versions SELECT * FROM pinned_copy`,
		fmt.Sprintf(`INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at)
			SELECT tool_id, entity_id, '%s', entity_type, selected_tools, now() AT TIME ZONE 'UTC' FROM p_00000000000000000000000000000001.entity_tool_mapping WHERE entity_version_id = '%s'`, publishedID, draftID),
	} {
		if _, err := conn.Exec(t.Context(), statement); err != nil {
			conn.Release()
			t.Fatalf("publish the version (%s): %v", statement, err)
		}
	}
	conn.Release()

	releases, err := repos.NewAgentReleases(pool)
	if err != nil {
		t.Fatal(err)
	}
	release, err := releases.RecordRelease(t.Context(), repos.RecordReleaseRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: applicationID, VersionID: publishedID, SourceVersionID: draftID,
		Name: "pinned-release", ActorID: importLinkPrincipal,
	})
	if err != nil {
		t.Fatalf("record the release: %v", err)
	}
	drifted := func() bool {
		t.Helper()
		drift, err := releases.ReleaseDrifted(t.Context(), objectids.ProjectIDFromTestNumber(1), applicationID, release.ID)
		if err != nil {
			t.Fatalf("read the release's drift: %v", err)
		}
		return drift
	}
	if drifted() {
		t.Fatal("the release drifted before anything was imported")
	}

	before := tkReuseSnapshot(t, pool, existing)
	reuse("Second user", "list_issues")
	reuse("Third user", "get_issue", "list_issues")
	if after := tkReuseSnapshot(t, pool, existing); after != before {
		t.Fatalf("the existing toolkit row changed\nbefore %s\nafter  %s", before, after)
	}
	if drifted() {
		t.Fatal("reusing the toolkit made the pinned release drift: it would refuse to run (release_toolkit_drifted)")
	}

	// The control: the write a merge into the toolkit would make.
	if _, err := pool.Exec(t.Context(), `
		UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = jsonb_set(settings, '{selected_tools}', '["get_issue","list_issues","create_issue"]') WHERE id = $1`, existing); err != nil {
		t.Fatal(err)
	}
	if !drifted() {
		t.Fatal("the control did not drift: this test would pass whatever the import wrote")
	}
}

func tkReuseCheck(t *testing.T, router chi.Router, items ...map[string]any) (int, []map[string]any, string) {
	t.Helper()
	list := make([]map[string]any, 0, len(items))
	list = append(list, items...)
	code, body, raw := tkReusePost(t, router, "toolkit_import_check", map[string]any{"toolkits": list})
	var results []map[string]any
	if raw := body["results"]; raw != nil {
		encoded, _ := json.Marshal(raw)
		_ = json.Unmarshal(encoded, &results)
	}
	return code, results, raw
}

func TestToolkitImportCheck(t *testing.T) {
	pool := newImportLinkPool(t)
	long := strings.Repeat("n", 128)
	same := tkReuseSeed(t, pool, "Repo", "github", map[string]any{
		"url": "https://example.invalid/secret-value", "branch": "main", "token": "{{secret.t}}",
		"selected_tools": []string{"get_issue", "list_issues"},
	})
	older := tkReuseSeed(t, pool, "Repo", "github", map[string]any{"url": "https://example.invalid/secret-value"})
	tkReuseSeed(t, pool, "Repo", "gitlab", map[string]any{})
	tkReuseSeed(t, pool, "Other", "github", map[string]any{})
	tkReuseSeed(t, pool, "Child", "application", map[string]any{})
	truncated := tkReuseSeed(t, pool, long, "github", map[string]any{})

	item := func(uuid, name, toolkitType string, settings map[string]any, tools ...string) map[string]any {
		return map[string]any{"import_uuid": uuid, "name": name, "type": toolkitType, "settings": settings, "tools": tools}
	}

	t.Run("matches, differences and tools", func(t *testing.T) {
		router := tkReuseRouter(pool, tkReuseAttach, tkReuseList)
		code, results, raw := tkReuseCheck(t, router,
			item("a", "Repo", "github", map[string]any{"url": "https://example.invalid/secret-value", "branch": "dev", "token": "{{secret.x}}"}, "get_issue", "create_issue"),
			item("b", "Nothing", "github", nil),
			item("c", "Child", "application", nil),
			item("d", "repo", "github", nil),
			item("e", long+"xx", "github", nil),
		)
		if code != http.StatusOK || len(results) != 5 {
			t.Fatalf("check: got %d %s", code, raw)
		}
		matches := results[0]["matches"].([]any)
		if len(matches) != 2 {
			t.Fatalf("matches of Repo = %v, want the two github toolkits of that name", matches)
		}
		first, second := matches[0].(map[string]any), matches[1].(map[string]any)
		// Oldest first: `older` was created after `same`, so `same` leads.
		if first["id"] != same.String() || second["id"] != older.String() {
			t.Errorf("matches are not oldest first: %v", matches)
		}
		if first["can_use"] != true || first["connected"] != true || second["connected"] != false {
			t.Errorf("can_use and connected = %v / %v", first, second)
		}
		if !reflect.DeepEqual(first["differences"], []any{"branch"}) {
			t.Errorf("differences = %v, want the branch key only (a secret is never compared)", first["differences"])
		}
		if !reflect.DeepEqual(first["missing_tools"], []any{"create_issue"}) {
			t.Errorf("missing_tools = %v, want create_issue", first["missing_tools"])
		}
		if !reflect.DeepEqual(second["missing_tools"], []any{}) {
			t.Errorf("a toolkit that lists no tools offers every one: %v", second["missing_tools"])
		}
		for index, want := range []int{0, 0, 0, 1} {
			if got := len(results[index+1]["matches"].([]any)); got != want {
				t.Errorf("results[%d] has %d matches, want %d: %v", index+1, got, want, results[index+1])
			}
		}
		if results[1]["matches"] == nil || results[3]["import_uuid"] != "d" {
			t.Errorf("an empty answer must be an empty list, keyed by its import uuid: %v", results)
		}
		if got := results[4]["matches"].([]any); len(got) != 1 || got[0].(map[string]any)["id"] != truncated.String() {
			t.Errorf("a name over the limit matches the toolkit stored under the cut name: %v", results[4])
		}
		if strings.Contains(raw, "secret-value") || strings.Contains(raw, "secret.t") {
			t.Errorf("the answer carries a value of a stored setting: %s", raw)
		}
	})

	t.Run("a caller without the permission gets no choice and no comparison", func(t *testing.T) {
		router := tkReuseRouter(pool, tkReuseList)
		code, results, raw := tkReuseCheck(t, router, item("a", "Repo", "github", map[string]any{"branch": "dev"}, "create_issue"))
		if code != http.StatusOK || len(results) != 1 {
			t.Fatalf("check: got %d %s", code, raw)
		}
		if len(results[0]["matches"].([]any)) == 0 {
			t.Fatalf("a caller who may list toolkits sees the matches: %s", raw)
		}
		for _, raw := range results[0]["matches"].([]any) {
			match := raw.(map[string]any)
			if match["can_use"] != false || match["connected"] != false ||
				!reflect.DeepEqual(match["differences"], []any{}) || !reflect.DeepEqual(match["missing_tools"], []any{}) {
				t.Errorf("a caller who may not use the toolkit learned more than its existence: %v", match)
			}
		}
	})

	t.Run("a caller who may not list toolkits learns of none, whatever else they hold", func(t *testing.T) {
		for _, permissions := range [][]string{{}, {tkReuseAttach}} {
			router := tkReuseRouter(pool, permissions...)
			code, results, raw := tkReuseCheck(t, router, item("a", "Repo", "github", nil))
			if code != http.StatusOK || len(results) != 1 {
				t.Fatalf("check: got %d %s", code, raw)
			}
			if matches := results[0]["matches"].([]any); len(matches) != 0 || strings.Contains(raw, same.String()) {
				t.Errorf("permissions %v: the answer names an existing toolkit: %s", permissions, raw)
			}
		}
	})

	t.Run("a hidden toolkit is never reported", func(t *testing.T) {
		if _, err := pool.Exec(t.Context(), `
			CREATE TABLE p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL);
			CREATE TABLE p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL);
			CREATE TABLE p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL);
			INSERT INTO p_00000000000000000000000000000001.entity_folders VALUES (1, 'toolkit');
			INSERT INTO p_00000000000000000000000000000001.social_folder_items VALUES (1, 1, 'toolkit', '`+same.String()+`');
			INSERT INTO p_00000000000000000000000000000001.folder_access_overrides VALUES (1, 1, '`+importLinkPrincipal.String()+`', 'no_access');`); err != nil {
			t.Fatal(err)
		}
		router := tkReuseRouter(pool, tkReuseAttach, tkReuseList)
		_, results, raw := tkReuseCheck(t, router, item("a", "Repo", "github", nil))
		matches := results[0]["matches"].([]any)
		if len(matches) != 1 || matches[0].(map[string]any)["id"] != older.String() {
			t.Errorf("matches = %v, want only the toolkit the caller may see (%s)", matches, raw)
		}
	})

	t.Run("a body that is too large or malformed is refused", func(t *testing.T) {
		router := tkReuseRouter(pool, tkReuseAttach, tkReuseList)
		items := make([]map[string]any, 101)
		for i := range items {
			items[i] = item(fmt.Sprintf("u%d", i), "Repo", "github", nil)
		}
		if code, _, raw := tkReuseCheck(t, router, items...); code != http.StatusBadRequest {
			t.Errorf("101 toolkits: got %d %s, want 400", code, raw)
		}
		if code, _, raw := tkReuseCheck(t, router, map[string]any{"name": "Repo", "type": "github"}); code != http.StatusBadRequest {
			t.Errorf("an item with no import_uuid: got %d %s, want 400", code, raw)
		}
		request := httptest.NewRequest(http.MethodPost, "/elitea_core/toolkit_import_check/prompt_lib/00000000-0000-0000-0000-000000000001", bytes.NewReader([]byte("{")))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("malformed JSON: got %d, want 400", recorder.Code)
		}
	})
}

// The SQL that bounds an agent's tools by the toolkit's own list
// (ResolveCurrentApplicationVersionDetails, agent_chat.sql) had no test of its
// own. The reuse rules lean on it: the link carries the file's list, and the
// run keeps only the tools the toolkit lists.
// The run keeps the link's own list when it shares no tool with the toolkit's
// (the test below), so a file that selects a tool the toolkit does not list
// would exceed the toolkit's ceiling. The import refuses it, writing nothing.
func TestReuseRefusesAToolTheToolkitDoesNotList(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Restricted", "github", map[string]any{"url": "u", "selected_tools": []string{"list_repos", "get_issue"}})
	before := tkReuseSnapshot(t, pool, existing)
	document := func(selected ...string) map[string]any {
		return tkReuseDocument(
			[]map[string]any{teamAgent("a1", "Agent"+strings.Join(selected, ""), map[string]any{"import_uuid": "tk", "selected_tools": selected})},
			tkReuseEntry("tk", "Restricted", "github", map[string]any{}, existing),
		)
	}
	for name, selected := range map[string][]string{
		"no overlap":      {"delete_repo"},
		"partial overlap": {"get_issue", "delete_repo"},
	} {
		code, body, raw := tkReusePost(t, router, "import_wizard", document(selected...))
		if code != http.StatusConflict || body["code"] != "toolkit_reuse_unavailable" || !strings.Contains(raw, "delete_repo") {
			t.Errorf("%s: got %d %s, want 409 toolkit_reuse_unavailable naming the tool", name, code, raw)
		}
	}
	if n := importLinkCount(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.applications WHERE name LIKE 'Agent%'`); n != 0 {
		t.Errorf("a refused import wrote %d agents", n)
	}
	if tkReuseSnapshot(t, pool, existing) != before {
		t.Error("the existing toolkit was written")
	}
	// Tools the toolkit lists, or a link that selects every tool, are fine.
	if code, _, raw := tkReusePost(t, router, "import_wizard", document("get_issue")); code != http.StatusCreated {
		t.Errorf("a listed tool: got %d %s", code, raw)
	}
}

func TestTheRunsToolListIsTheLinkBoundedByTheToolkitsList(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{"url": "u"})
	code, _, raw := tkReusePost(t, router, "import_wizard", tkReuseDocument(
		[]map[string]any{teamAgent("a1", "Bounded", map[string]any{"import_uuid": "tk"})},
		tkReuseEntry("tk", "Repo", "github", map[string]any{}, existing),
	))
	if code != http.StatusCreated {
		t.Fatalf("import: got %d: %s", code, raw)
	}
	var applicationID objectids.ApplicationID
	var versionID objectids.ApplicationVersionID
	if err := pool.QueryRow(t.Context(), `
		SELECT a.id, v.id FROM p_00000000000000000000000000000001.applications a JOIN p_00000000000000000000000000000001.application_versions v ON v.application_id = a.id WHERE a.name = 'Bounded'`).
		Scan(&applicationID, &versionID); err != nil {
		t.Fatal(err)
	}

	runTools := func(toolkitList, linkList any) (selected any, available any, hasSelected bool) {
		t.Helper()
		settings := map[string]any{"url": "u"}
		if toolkitList != nil {
			settings["selected_tools"] = toolkitList
		}
		encodedSettings, _ := json.Marshal(settings)
		encodedLink, _ := json.Marshal(linkList)
		if _, err := pool.Exec(t.Context(), `UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = $2::jsonb WHERE id = $1`, existing, string(encodedSettings)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `UPDATE p_00000000000000000000000000000001.entity_tool_mapping SET selected_tools = $2::jsonb WHERE tool_id = $1`, existing, string(encodedLink)); err != nil {
			t.Fatal(err)
		}
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
			t.Fatal(err)
		}
		row, err := sqlcgen.New(tx).ResolveCurrentApplicationVersionDetails(t.Context(), sqlcgen.ResolveCurrentApplicationVersionDetailsParams{
			ApplicationVersionID: versionID, ApplicationID: applicationID,
		})
		if err != nil {
			t.Fatalf("resolve the version as a run does: %v", err)
		}
		var details struct {
			Tools []struct {
				Settings map[string]any `json:"settings"`
			} `json:"tools"`
		}
		if err := json.Unmarshal([]byte(row.ApplicationVersionDetailsJson), &details); err != nil || len(details.Tools) != 1 {
			t.Fatalf("the run's tools = %s (%v)", row.ApplicationVersionDetailsJson, err)
		}
		selected, hasSelected = details.Tools[0].Settings["selected_tools"]
		return selected, details.Tools[0].Settings["available_tools"], hasSelected
	}
	names := func(values ...string) []any {
		out := make([]any, len(values))
		for i, value := range values {
			out[i] = value
		}
		return out
	}

	for _, test := range []struct {
		name        string
		toolkit     any
		link        any
		selected    any
		hasSelected bool
	}{
		{"the link narrows the toolkit's list", []string{"a", "b", "c"}, []string{"a", "b"}, names("a", "b"), true},
		{"a tool the toolkit does not list is dropped", []string{"a", "b"}, []string{"b", "x"}, names("b"), true},
		{"a link with no overlap runs as the link names it", []string{"a", "b"}, []string{"x", "y"}, names("x", "y"), true},
		{"an empty link inherits the toolkit's list", []string{"a", "b"}, []string{}, names("a", "b"), true},
		{"a toolkit with no list takes the link as it is", nil, []string{"a"}, names("a"), true},
		{"no list on either side selects nothing", nil, []string{}, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			selected, _, has := runTools(test.toolkit, test.link)
			if has != test.hasSelected || !reflect.DeepEqual(selected, test.selected) {
				t.Errorf("selected_tools = %v (present %v), want %v (present %v)", selected, has, test.selected, test.hasSelected)
			}
		})
	}
}

// ADR-0073: the links of an imported version keep the order of the file, a reused
// toolkit included. The order of the links is the order of the tools on the agent
// page and the order "Keep ready" goes by; the reused toolkits used to be linked
// after the new ones, so an export followed by an import changed it.
func TestImportKeepsTheOrderOfTheFileWhenAToolkitIsReused(t *testing.T) {
	pool := newImportLinkPool(t)
	router := tkReuseRouter(pool, tkReuseAttach)
	existing := tkReuseSeed(t, pool, "Repo", "github", map[string]any{"url": "u"})

	code, _, raw := tkReusePost(t, router, "import_wizard", tkReuseDocument(
		[]map[string]any{teamAgent("a1", "Ordered",
			map[string]any{"import_uuid": "first", "selected_tools": []string{}},
			map[string]any{"import_uuid": "reused", "selected_tools": []string{"get_issue"}, "keep_ready": true},
			map[string]any{"import_uuid": "last", "selected_tools": []string{}},
		)},
		tkReuseEntry("first", "First", "github", map[string]any{"url": "u1"}, objectids.ToolkitID{}),
		tkReuseEntry("reused", "Repo", "github", map[string]any{"url": "u2"}, existing),
		tkReuseEntry("last", "Last", "github", map[string]any{"url": "u3"}, objectids.ToolkitID{}),
	))
	if code != http.StatusCreated {
		t.Fatalf("import: got %d: %s", code, raw)
	}
	rows, err := pool.Query(t.Context(), `
		SELECT t.name, m.keep_ready FROM p_00000000000000000000000000000001.entity_tool_mapping m
		JOIN p_00000000000000000000000000000001.elitea_tools t ON t.id = m.tool_id
		JOIN p_00000000000000000000000000000001.applications a ON a.id = m.entity_id
		WHERE a.name = 'Ordered' ORDER BY m.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var order []string
	for rows.Next() {
		var name string
		var kept bool
		if err := rows.Scan(&name, &kept); err != nil {
			t.Fatal(err)
		}
		if kept {
			name += "*"
		}
		order = append(order, name)
	}
	if !reflect.DeepEqual(order, []string{"First", "Repo*", "Last"}) {
		t.Fatalf("the links came back as %v, want the order of the file (First, Repo, Last) with Keep ready on Repo", order)
	}
}
