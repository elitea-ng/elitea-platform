package toolkits

// Main's toolkit routes on a project that holds a toolkit the legacy runtime
// wrote: no environment variables, no index metadata. The repair of the legacy
// shape is a migration of the history (tenant 0164), proved by the tests of
// migrate on number-keyed tables; since ADR-0068 a database reaches Main only
// through the upgrade, so these tests start from the converted catalog and a
// toolkit with the legacy fields left empty.
//
// Asserts, through the real handlers:
//   - the export of a legacy toolkit answers 200 with its name and env_vars;
//   - the index list answers an empty array (legacy index metadata is not
//     ported, the table starts empty);
//   - create stores the project as owner_id, and fork copies it.
//
// Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func legacyBuiltToolkitRouter(pool *pgxpool.Pool) chi.Router {
	handler := NewHandler(pool)
	router := chi.NewRouter()
	router.Get("/toolkit_export/prompt_lib/{projectID}/{toolkitID}", handler.ExportToolkit)
	router.Get("/index_meta/prompt_lib/{projectID}/{toolkitID}", handler.IndexMeta)
	router.With(SignedInCaller).Post("/tools/prompt_lib/{projectID}", handler.Create)
	router.Post("/fork_toolkit/prompt_lib/{projectID}", handler.ForkToolkit)
	return router
}

func postLegacyBuiltJSON(t *testing.T, router chi.Router, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(encoded)))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

const legacyBuiltProject = "00000000-0000-0000-0000-000000000001"

// legacyBuiltDatabase is the converted catalog with the toolkit a legacy
// runtime wrote (name, type, settings, no environment variables).
func legacyBuiltDatabase(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	db := dbtest.New(t)
	toolkit := db.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{
		Name: "legacy toolkit one", Type: "github", Description: "from the legacy runtime",
		Settings: json.RawMessage(`{"a": 1}`), AuthorID: objectids.UserIDFromTestNumber(7),
	})
	return db.Pool, toolkit.String()
}

func TestAnUpgradedLegacyBuiltProjectExportsItsToolkits(t *testing.T) {
	pool, toolkit := legacyBuiltDatabase(t)
	router := legacyBuiltToolkitRouter(pool)

	recorder := doToolkitRequest(t, router, http.MethodGet, "/toolkit_export/prompt_lib/"+legacyBuiltProject+"/"+toolkit)
	if recorder.Code != http.StatusOK {
		t.Fatalf("export of legacy toolkit 1 = %d %s; want 200", recorder.Code, recorder.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if body["name"] != "legacy toolkit one" || body["type"] != "github" {
		t.Errorf("export = %#v; want the legacy toolkit's name and type", body)
	}
	envVars, present := body["env_vars"].(map[string]any)
	if !present || len(envVars) != 0 {
		t.Errorf("env_vars = %#v; want an empty object", body["env_vars"])
	}
}

func TestAnUpgradedLegacyBuiltProjectListsNoIndexesForALegacyToolkit(t *testing.T) {
	pool, toolkit := legacyBuiltDatabase(t)
	router := legacyBuiltToolkitRouter(pool)

	recorder := doToolkitRequest(t, router, http.MethodGet, "/index_meta/prompt_lib/"+legacyBuiltProject+"/"+toolkit)
	if recorder.Code != http.StatusOK {
		t.Fatalf("index list = %d %s; want 200", recorder.Code, recorder.Body.String())
	}
	var rows []any
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("index list body = %s (%v); want an empty array", recorder.Body.String(), err)
	}
}

func TestAnUpgradedLegacyBuiltProjectCreatesAndForksToolkitsOwnedByTheProject(t *testing.T) {
	pool, toolkit := legacyBuiltDatabase(t)
	router := legacyBuiltToolkitRouter(pool)
	ctx := context.Background()

	created := postLegacyBuiltJSON(t, router, "/tools/prompt_lib/"+legacyBuiltProject, map[string]any{
		"name": "created after the upgrade",
		"type": "custom",
	})
	if created.Code != http.StatusOK && created.Code != http.StatusCreated {
		t.Fatalf("create = %d %s; want success", created.Code, created.Body.String())
	}
	var owner string
	if err := pool.QueryRow(ctx,
		`SELECT owner_id::text FROM p_00000000000000000000000000000001.elitea_tools WHERE name = 'created after the upgrade'`).Scan(&owner); err != nil || owner != legacyBuiltProject {
		t.Fatalf("created toolkit owner_id = %s, %v; want the project", owner, err)
	}

	forked := postLegacyBuiltJSON(t, router, "/fork_toolkit/prompt_lib/"+legacyBuiltProject, map[string]any{"source_id": toolkit})
	if forked.Code != http.StatusOK {
		t.Fatalf("fork = %d %s; want 200", forked.Code, forked.Body.String())
	}
	var forkOwner string
	var forkEnv string
	if err := pool.QueryRow(ctx,
		`SELECT owner_id::text, env_vars::text FROM p_00000000000000000000000000000001.elitea_tools WHERE name = 'legacy toolkit one (copy)'`).Scan(&forkOwner, &forkEnv); err != nil {
		t.Fatalf("read the fork: %v", err)
	}
	if forkOwner != legacyBuiltProject || forkEnv != "{}" {
		t.Fatalf("fork owner_id = %s, env_vars = %s; want the project and {}", forkOwner, forkEnv)
	}
}
