package toolkits

// Write-then-RE-READ tests for the per-mapping `selected_tools` list (#248).
//
// `p_<project>.entity_tool_mapping.selected_tools` has existed since
// 001_initial.sql and NOTHING wrote it: `updateToolRelation` answered 201 for
// every relation PATCH while its INSERT named four columns, none of them
// `selected_tools`, under an unconditional `ON CONFLICT ... DO NOTHING`. A
// handler test that stops at the status code passes against that code
// unchanged, which is exactly how the gap survived (#128's lesson) — so every
// assertion below reads the STORED ROW, and the first one also round-trips the
// value back out through the read path the editor actually reloads from
// (`applications.Handler.GetVersion` -> `fetchVersionDetails`).
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL); the shared helper
// in create_toolkit_owner_id_test.go creates a throwaway database per test.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// relationFixture is one project schema holding one application, one draft
// version and one toolkit instance, reachable through the same two routes the
// router mounts for this flow: the relation PATCH that owns the mapping row,
// and the version GET the editor reloads from.
type relationFixture struct {
	pool          *pgxpool.Pool
	router        chi.Router
	applicationID objectids.ApplicationID
	versionID     objectids.ApplicationVersionID
	toolkitID     objectids.ToolkitID
}

func newRelationFixture(t *testing.T) *relationFixture {
	t.Helper()
	database := dbtest.New(t)
	pool := database.Pool
	project := dbtest.DefaultProject

	// A decoy application, so the real one below is not the only row. `entity_id`
	// and `entity_version_id` are different things and a test that cannot tell
	// them apart cannot catch a writer that confuses them.
	database.SeedAgent(t, project, dbtest.AgentSeed{Name: "selected-tools-decoy", AuthorID: objectids.UserIDFromTestNumber(7)})
	agent := database.SeedAgent(t, project, dbtest.AgentSeed{Name: "selected-tools-fixture", AuthorID: objectids.UserIDFromTestNumber(7)})
	toolkitID := database.SeedToolkit(t, project, dbtest.ToolkitSeed{Name: "selected-tools-fixture", AuthorID: objectids.UserIDFromTestNumber(7)})

	router := chi.NewRouter()
	router.Patch("/tool/prompt_lib/{projectID}/{toolkitID}", NewHandler(pool).Update)
	// repo is nil on purpose: fetchVersionDetails takes its pool-backed branch
	// whenever a pool is supplied, which is the branch this test is about.
	router.Get("/version/prompt_lib/{projectID}/{applicationID}/{versionID}", applications.NewHandler(nil, pool).GetVersion)

	return &relationFixture{pool: pool, router: router, applicationID: agent.ID, versionID: agent.VersionID, toolkitID: toolkitID}
}

func (f *relationFixture) patchRelation(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/" + f.toolkitID.String()
	request := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder
}

// attachBody is the ATTACH request `ToolMenu` sends: no `selected_tools` key.
func (f *relationFixture) attachBody() string {
	return `{"entity_version_id": ` + strconv.Quote(f.versionID.String()) +
		`, "entity_id": ` + strconv.Quote(f.applicationID.String()) +
		`, "entity_type": "agent", "has_relation": true}`
}

// selectionBody is the SELECTION EDIT request the tool card sends: the same
// relation PATCH, plus the full resulting list.
func (f *relationFixture) selectionBody(selectedTools string) string {
	return `{"entity_version_id": ` + strconv.Quote(f.versionID.String()) +
		`, "entity_id": ` + strconv.Quote(f.applicationID.String()) +
		`, "entity_type": "agent", "has_relation": true, "selected_tools": ` + selectedTools + `}`
}

// storedSelectedTools re-reads the column the write claims to have set.
func (f *relationFixture) storedSelectedTools(t *testing.T) string {
	t.Helper()
	var stored string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT COALESCE(selected_tools::text, 'null') FROM p_00000000000000000000000000000001.entity_tool_mapping
		 WHERE entity_version_id = $1 AND tool_id = $2 AND entity_type = 'agent'`,
		f.versionID, f.toolkitID,
	).Scan(&stored); err != nil {
		t.Fatalf("re-read the mapping row: %v", err)
	}
	return stored
}

// readBackSelectedTools goes the whole way round: the version GET the editor
// reloads from, down to the tool row's own `selected_tools`.
func (f *relationFixture) readBackSelectedTools(t *testing.T) []any {
	t.Helper()
	path := "/version/prompt_lib/00000000-0000-0000-0000-000000000001/" + f.applicationID.String() + "/" + f.versionID.String()
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET version = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	var details struct {
		Tools []struct {
			ToolID        string `json:"tool_id"`
			SelectedTools []any  `json:"selected_tools"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &details); err != nil {
		t.Fatalf("decode version details: %v\n%s", err, recorder.Body.String())
	}
	for _, tool := range details.Tools {
		if tool.ToolID == f.toolkitID.String() {
			return tool.SelectedTools
		}
	}
	t.Fatalf("the version's tools[] carries no row for tool_id %s: %s", f.toolkitID, recorder.Body.String())
	return nil
}

// The defect itself: the checkbox list the card sends must reach the column and
// come back out again. Fails before the fix at the stored-row assertion — the
// row exists (attach worked all along) with selected_tools still '[]'.
// TestRelationPatchRefusesAnInstalledAgent pins ADR-0051 decision 3: the tools
// of an agent installed from the Marketplace are its definition, so neither an
// attach nor a detach nor a selection edit goes through.
func TestRelationPatchRefusesAnInstalledAgent(t *testing.T) {
	fixture := newRelationFixture(t)
	if code := fixture.patchRelation(t, fixture.attachBody()).Code; code != http.StatusCreated {
		t.Fatalf("attach before the install = %d, want 201", code)
	}
	if _, err := fixture.pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.application_versions SET meta = COALESCE(meta, '{}'::jsonb) || '{"origin_kind":"installed"}'::jsonb WHERE id = $1`,
		fixture.versionID); err != nil {
		t.Fatal(err)
	}
	detach := `{"entity_version_id": ` + strconv.Quote(fixture.versionID.String()) + `, "entity_id": ` +
		strconv.Quote(fixture.applicationID.String()) + `, "entity_type": "agent", "has_relation": false}`
	for name, body := range map[string]string{
		"attach": fixture.attachBody(), "selection": fixture.selectionBody(`["x"]`), "detach": detach,
	} {
		recorder := fixture.patchRelation(t, body)
		if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "installed_definition_read_only") {
			t.Errorf("%s = %d %s, want 409 installed_definition_read_only", name, recorder.Code, recorder.Body.String())
		}
	}
	if stored := fixture.storedSelectedTools(t); stored != "[]" && stored != "null" {
		t.Errorf("selected_tools after refused edits = %s, want unchanged", stored)
	}
}

func TestRelationPatchPersistsSelectedToolsAndReadsThemBack(t *testing.T) {
	fixture := newRelationFixture(t)

	if code := fixture.patchRelation(t, fixture.attachBody()).Code; code != http.StatusCreated {
		t.Fatalf("attach = %d, want 201", code)
	}
	if code := fixture.patchRelation(t, fixture.selectionBody(`["create_issue","get_issue"]`)).Code; code != http.StatusCreated {
		t.Fatalf("selection edit = %d, want 201", code)
	}

	if stored := fixture.storedSelectedTools(t); stored != `["create_issue", "get_issue"]` {
		t.Errorf("stored selected_tools = %s, want [\"create_issue\", \"get_issue\"]", stored)
	}
	readBack := fixture.readBackSelectedTools(t)
	if len(readBack) != 2 || readBack[0] != "create_issue" || readBack[1] != "get_issue" {
		t.Errorf("version_details.tools[].selected_tools = %#v, want [create_issue get_issue]", readBack)
	}
}

// The attach itself, against the schema the migration corpus actually builds.
//
// `entity_tool_mapping.entity_id` is in the deployed legacy-era shape
// (internal/db/schema/agent_chat_baseline.sql:104-113) and in every writer, but
// was in no migration until tenant/0125. Revert 0125 and this test fails at the
// first line with the production error, verbatim:
//
//	attach = 500, want 201: {"error":"ERROR: column \"entity_id\" of relation
//	\"entity_tool_mapping\" does not exist (SQLSTATE 42703)"}
//
// which is exactly what a browser got from PATCH /api/v2/elitea_core/tool/
// prompt_lib/{projectId}/{toolkitId} on any database this repository built for
// itself.
//
// It asserts the VALUE, not merely that the row landed: `entity_id` must be the
// owning APPLICATION, while `entity_version_id` is the version. A migration
// that added the column and a handler that filled it with the version id would
// satisfy NOT NULL and then join to nothing — the fixture deliberately has
// distinct ids for the two so that confusion is visible here.
//
// The second half runs the chat read's own join predicate
// (internal/db/queries/agent_chat.sql:106-108, generated twin
// sqlcgen/agent_chat.sql.go:1233-1235) against the row the attach just wrote.
// That is the other half of the same defect: fixing attach while leaving the
// tool-resolution subquery unable to compile would be a half-fix, and the chat
// query is far too large to call through from here.
func TestRelationPatchStoresTheOwningApplicationAsEntityIDAndTheChatJoinFindsIt(t *testing.T) {
	fixture := newRelationFixture(t)

	recorder := fixture.patchRelation(t, fixture.attachBody())
	if recorder.Code != http.StatusCreated {
		t.Fatalf("attach = %d, want 201: %s", recorder.Code, recorder.Body.String())
	}

	var storedEntityID objectids.ApplicationID
	var storedVersionID objectids.ApplicationVersionID
	if err := fixture.pool.QueryRow(context.Background(),
		`SELECT entity_id, entity_version_id FROM p_00000000000000000000000000000001.entity_tool_mapping
		 WHERE tool_id = $1 AND entity_type = 'agent'`, fixture.toolkitID,
	).Scan(&storedEntityID, &storedVersionID); err != nil {
		t.Fatalf("re-read the mapping row: %v", err)
	}
	if storedEntityID != fixture.applicationID {
		t.Errorf("entity_id = %s, want %s (the owning application)", storedEntityID, fixture.applicationID)
	}
	if storedVersionID != fixture.versionID {
		t.Errorf("entity_version_id = %s, want %s", storedVersionID, fixture.versionID)
	}
	if fixture.applicationID.String() == fixture.versionID.String() {
		t.Fatalf("fixture degenerate: application and version share id %s, so this test cannot tell them apart", fixture.applicationID)
	}

	var joined int
	if err := fixture.pool.QueryRow(context.Background(), `
		SELECT count(*)
		FROM p_00000000000000000000000000000001.application_versions AS application_version
		JOIN p_00000000000000000000000000000001.entity_tool_mapping AS application_tool_mapping
		  ON application_tool_mapping.entity_version_id = application_version.id
		 AND application_tool_mapping.entity_id = application_version.application_id
		 AND application_tool_mapping.entity_type = 'agent'
		JOIN p_00000000000000000000000000000001.elitea_tools AS tool
		  ON tool.id = application_tool_mapping.tool_id
		WHERE application_version.id = $1`, fixture.versionID,
	).Scan(&joined); err != nil {
		t.Fatalf("the chat tool-resolution join does not run against the migrated schema: %v", err)
	}
	if joined != 1 {
		t.Errorf("the chat tool-resolution join matched %d rows, want 1 — an attached toolkit that the agent turn cannot see", joined)
	}
}

// The ABSENT-vs-EMPTY rule, asserted directly. An attach carries no
// `selected_tools` key; it must leave a previously saved selection alone. An
// explicit `[]` is a real edit ("I unchecked the last one") and must land.
func TestRelationPatchDistinguishesAnAbsentSelectionFromAnEmptyOne(t *testing.T) {
	fixture := newRelationFixture(t)

	fixture.patchRelation(t, fixture.selectionBody(`["create_issue"]`))
	if stored := fixture.storedSelectedTools(t); stored != `["create_issue"]` {
		t.Fatalf("setup: stored selected_tools = %s, want [\"create_issue\"]", stored)
	}

	// Absent key: preserve.
	if code := fixture.patchRelation(t, fixture.attachBody()).Code; code != http.StatusCreated {
		t.Fatalf("re-attach = %d, want 201", code)
	}
	if stored := fixture.storedSelectedTools(t); stored != `["create_issue"]` {
		t.Errorf("a request with no selected_tools key changed the stored selection to %s — an attach must not wipe a saved selection", stored)
	}

	// Explicit empty list: write it.
	if code := fixture.patchRelation(t, fixture.selectionBody(`[]`)).Code; code != http.StatusCreated {
		t.Fatalf("empty selection edit = %d, want 201", code)
	}
	if stored := fixture.storedSelectedTools(t); stored != `[]` {
		t.Errorf("stored selected_tools = %s, want [] — unchecking the last tool is a real edit", stored)
	}
}

// A malformed list is rejected rather than stored: the column is read straight
// back into `version_details.tools[].selected_tools`, which the UI indexes as a
// list of strings.
func TestRelationPatchRejectsANonStringSelectedToolsList(t *testing.T) {
	fixture := newRelationFixture(t)

	fixture.patchRelation(t, fixture.selectionBody(`["create_issue"]`))
	if code := fixture.patchRelation(t, fixture.selectionBody(`[{"name":"create_issue"}]`)).Code; code != http.StatusBadRequest {
		t.Errorf("selection edit with object entries = %d, want 400", code)
	}
	if code := fixture.patchRelation(t, fixture.selectionBody(`"create_issue"`)).Code; code != http.StatusBadRequest {
		t.Errorf("selection edit with a bare string = %d, want 400", code)
	}
	if stored := fixture.storedSelectedTools(t); stored != `["create_issue"]` {
		t.Errorf("a rejected request changed the stored selection to %s", stored)
	}
}
