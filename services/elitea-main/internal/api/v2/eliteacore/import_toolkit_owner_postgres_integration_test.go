package eliteacore_test

// Issue #504 — the toolkit import wrote elitea_tools WITHOUT owner_id, and the
// migration corpus declares that column NOT NULL with no default. So every
// toolkit import failed with SQLSTATE 23502 on any deployment whose schema this
// repository built.
//
// Two things make this class of fault invisible, and this file removes both.
//
//  1. A legacy-era schema has no owner_id column on elitea_tools at all
//     (internal/db/schema/toolkit_baseline.sql, the sqlc projection of the
//     deployed table: id, created_at, updated_at, type, name, description,
//     settings, author_id, shared_owner_id, shared_id, meta). The identical
//     statement therefore succeeds there. The column is an invention of
//     internal/infra/db/migrations/001_initial.sql:435-447, which is the schema
//     a fresh install gets — and the direction the platform moves in.
//  2. Every other PostgreSQL test near this handler builds the schema it needs
//     by hand — platform_flags_postgres_integration_test.go CREATEs a stub
//     p_<id>.applications of four columns. A hand-made table cannot carry a
//     constraint nobody transcribed, so it can only agree with the statement.
//
// So the pool below applies the REAL corpus and nothing else: the bootstrap
// schema through db.RunMigrations, then every migrations/shared and
// migrations/tenant file through the same migrate.Runner the elitea-migrate
// command uses. No seed script, no hand-written CREATE TABLE.
//
// The fixture chooses three DIFFERENT numbers on purpose — project 5, caller 7,
// and 424242 for the user that is named in the payload and does not exist here.
// A statement that hardcoded 1, or that copied author_id into owner_id, or that
// adopted the id out of the export, satisfies the NOT NULL constraint and still
// fails these assertions.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

const (
	importProjectID = 5 // the destination project — the value owner_id must hold
	// the authenticated principal — the value author_id must hold

)

var importAbsentUID = objectids.UserIDFromTestNumber(424242)

var importCallerID = objectids.UserIDFromTestNumber(7)

/* ── the import ────────────────────────────────────────────────────────── */

// TestToolkitImportStoresTheProjectAsOwnerAndTheCallerAsAuthor is the #504
// acceptance: import one toolkit into a project on a corpus-built database and
// read the ROW back, not the status code.
func TestToolkitImportStoresTheProjectAsOwnerAndTheCallerAsAuthor(t *testing.T) {
	pool := newImportCorpusPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	provisionTenantProject(t, pool, importProjectID)

	body := importToolkits(t, pool, []any{map[string]any{
		"entity":      "toolkits",
		"name":        "corpus-toolkit",
		"type":        "github",
		"description": "imported by the #504 regression test",
		"import_uuid": "tk-1",
		"settings":    map[string]any{"url": "https://example.invalid/repo"},
	}})

	toolkitID := onlyImportedToolkitID(t, body)

	var ownerID objectids.ProjectID
	var authorID objectids.UserID
	var name, toolkitType string
	if err := pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT owner_id, author_id, name, type FROM %s.elitea_tools WHERE id = $1`,
		tenantSchema(importProjectID)), toolkitID,
	).Scan(&ownerID, &authorID, &name, &toolkitType); err != nil {
		t.Fatalf("read the imported toolkit row back: %v", err)
	}

	if ownerID != projectOf(importProjectID) {
		t.Errorf("owner_id = %s, want %s — the project the toolkit was imported INTO", ownerID, projectOf(importProjectID))
	}
	if authorID != importCallerID {
		t.Errorf("author_id = %s, want %s — the principal that performed the import", authorID, importCallerID)
	}
	if name != "corpus-toolkit" || toolkitType != "github" {
		t.Errorf("the row is not the toolkit that was imported: name=%q type=%q", name, toolkitType)
	}
}

// TestToolkitImportIgnoresAUserThisDeploymentDoesNotHold answers the third
// candidate owner — "the original owner named in the export".
//
// The export writes no user for a toolkit at all (ExportImportGet emits id,
// name, type, import_uuid and settings), so the payload below names one that
// only another installation could have produced. It must be IGNORED: neither
// adopted, nor rejected into user 1, which is what the surrounding function's
// fmt.Sscanf fallback does on a parse failure.
//
// Nothing in either schema would catch an adopted id — author_id has no foreign
// key — so the check has to be here.
func TestToolkitImportIgnoresAUserThisDeploymentDoesNotHold(t *testing.T) {
	pool := newImportCorpusPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	provisionTenantProject(t, pool, importProjectID)

	// Measure the premise instead of assuming it: the corpus seeds exactly one
	// user (id 1, dev@elitea.ai) and the caller added by the harness.
	var exists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM auth_core__user WHERE id = $1)`, importAbsentUID,
	).Scan(&exists); err != nil {
		t.Fatalf("check that user %s is absent: %v", importAbsentUID, err)
	}
	if exists {
		t.Fatalf("user %s exists on this deployment, so the test proves nothing", importAbsentUID)
	}

	body := importToolkits(t, pool, []any{map[string]any{
		"entity":      "toolkits",
		"name":        "foreign-owner-toolkit",
		"type":        "github",
		"import_uuid": "tk-foreign",
		// Every field an export from another installation could plausibly use
		// to name its original owner.
		"owner_id":  fmt.Sprintf("%s", importAbsentUID),
		"author_id": fmt.Sprintf("%s", importAbsentUID),
		"user_id":   fmt.Sprintf("%s", importAbsentUID),
		"settings":  map[string]any{},
	}})

	toolkitID := onlyImportedToolkitID(t, body)

	var ownerID objectids.ProjectID
	var authorID objectids.UserID
	if err := pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT owner_id, author_id FROM %s.elitea_tools WHERE id = $1`,
		tenantSchema(importProjectID)), toolkitID,
	).Scan(&ownerID, &authorID); err != nil {
		t.Fatalf("read the imported toolkit row back: %v", err)
	}

	if authorID == importAbsentUID {
		t.Errorf("the import adopted a user this deployment does not hold: owner_id=%s author_id=%s", ownerID, authorID)
	}
	if authorID == objectids.UserIDFromTestNumber(1) {
		t.Errorf("author_id = 1: the foreign id was turned into the fallback user rather than ignored")
	}
	if ownerID != projectOf(importProjectID) {
		t.Errorf("owner_id = %s, want %s — the destination project", ownerID, projectOf(importProjectID))
	}
	if authorID != importCallerID {
		t.Errorf("author_id = %s, want %s — the principal that performed the import", authorID, importCallerID)
	}
}

// TestImportPathWritesEveryTableItNames is the general form of #504: a column
// that one schema declares NOT NULL and another does not breaks the statement
// that omits it, and only an execution against the corpus can tell.
//
// The payload exercises all four INSERTs the import path runs — applications,
// application_versions, elitea_tools and entity_tool_mapping — and every one of
// them is asserted as a ROW. Three of the four discard their error today
// (issue #505), so a status code proves nothing at all here.
func TestImportPathWritesEveryTableItNames(t *testing.T) {
	pool := newImportCorpusPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	provisionTenantProject(t, pool, importProjectID)
	schema := tenantSchema(importProjectID)

	body := importToolkits(t, pool, []any{
		map[string]any{
			"name":        "corpus-agent",
			"description": "imported by the #504 regression test",
			"import_uuid": "app-1",
			"versions": []any{map[string]any{
				"name":                  "latest",
				"agent_type":            "openai",
				"instructions":          "be useful",
				"welcome_message":       "hello",
				"llm_settings":          map[string]any{"model_name": "gpt-4o"},
				"conversation_starters": []any{"hi"},
				"meta":                  map[string]any{},
				"import_version_uuid":   "ver-1",
				// A map, because that is the only shape the import reads today
				// (handler.go: `toolRef["selected_tools"].(map[string]any)`)
				// while the column default and the export are an ARRAY. That
				// mismatch is issue #505 and is not measured here; the payload
				// uses the shape that reaches the database, so that this test
				// is about the NOT NULL columns and nothing else.
				"tools": []any{map[string]any{
					"import_uuid":    "tk-1",
					"selected_tools": map[string]any{"list_branches": true},
				}},
			}},
		},
		map[string]any{
			"entity":      "toolkits",
			"name":        "corpus-toolkit",
			"type":        "github",
			"import_uuid": "tk-1",
			"settings":    map[string]any{},
		},
	})

	if errs, ok := body["errors"].(map[string]any); ok {
		for _, key := range []string{"agents", "toolkits"} {
			if list, ok := errs[key].([]any); ok && len(list) > 0 {
				t.Fatalf("the import reported %s errors: %v", key, list)
			}
		}
	}

	// One row per table, and the mapping row carries the agent it belongs to —
	// entity_id is NOT NULL only after tenant migration 0125, so a statement
	// that omitted it would leave this count at zero.
	for _, probe := range []struct {
		what  string
		query string
	}{
		{"applications", `SELECT count(*) FROM %s.applications WHERE name = 'corpus-agent'`},
		{"application_versions", `SELECT count(*) FROM %s.application_versions WHERE name = 'latest'`},
		{"elitea_tools", `SELECT count(*) FROM %s.elitea_tools WHERE name = 'corpus-toolkit'`},
		{"entity_tool_mapping", `SELECT count(*) FROM %s.entity_tool_mapping WHERE entity_type = 'agent'`},
	} {
		var rows int
		if err := pool.QueryRow(ctx, fmt.Sprintf(probe.query, schema)).Scan(&rows); err != nil {
			t.Fatalf("count %s: %v", probe.what, err)
		}
		if rows != 1 {
			t.Errorf("%s holds %d rows, want 1 — its INSERT did not reach the corpus schema", probe.what, rows)
		}
	}

	// And the toolkit the agent links to is owned by the destination project,
	// not by the caller, even on the mixed agent-and-toolkit payload.
	var ownerID objectids.ProjectID
	var authorID objectids.UserID
	if err := pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT owner_id, author_id FROM %s.elitea_tools WHERE name = 'corpus-toolkit'`, schema),
	).Scan(&ownerID, &authorID); err != nil {
		t.Fatalf("read the linked toolkit row: %v", err)
	}
	if ownerID != projectOf(importProjectID) || authorID != importCallerID {
		t.Errorf("linked toolkit owner_id=%s author_id=%s, want %s and %s", ownerID, authorID, projectOf(importProjectID), importCallerID)
	}
}

/* ── harness ───────────────────────────────────────────────────────────── */

func tenantSchema(projectID int) string {
	return schemaOf(projectID)
}

// importRouter mounts the import route the way internal/api/router.go does,
// minus the permission middleware, which is not what these tests measure.
func importRouter(handler *eliteacore.Handler) chi.Router {
	router := chi.NewRouter()
	router.Post("/elitea_core/import_wizard/prompt_lib/{projectID}", handler.ExportImportPost)
	return router
}

// importToolkits posts one import_wizard body as the caller and returns the
// decoded response. A non-2xx status fails here with the handler's own message,
// which is where the 23502 appears when owner_id is missing from the INSERT.
func importToolkits(t *testing.T, pool *pgxpool.Pool, entities []any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(entities)
	if err != nil {
		t.Fatalf("marshal import body: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/elitea_core/import_wizard/prompt_lib/%s", projectOf(importProjectID)),
		bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(auth.ContextWithUser(request.Context(),
		auth.User{ID: fmt.Sprintf("%s", importCallerID)}))

	recorder := httptest.NewRecorder()
	importRouter(eliteacore.NewHandler(pool)).ServeHTTP(recorder, request)
	if recorder.Code < 200 || recorder.Code > 299 {
		t.Fatalf("import status = %d, want 2xx — body %s", recorder.Code, recorder.Body.String())
	}

	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	return body
}

// onlyImportedToolkitID pulls the single toolkit id out of an import response,
// and fails with the handler's error list when there is none — that list is
// what carries the SQLSTATE when the INSERT is refused.
func onlyImportedToolkitID(t *testing.T, body map[string]any) string {
	t.Helper()
	result, _ := body["result"].(map[string]any)
	toolkits, _ := result["toolkits"].([]any)
	if len(toolkits) != 1 {
		t.Fatalf("the import created %d toolkits, want 1 — response %v", len(toolkits), body)
	}
	entry, _ := toolkits[0].(map[string]any)
	id, _ := entry["id"].(string)
	if id == "" {
		t.Fatalf("the imported toolkit has no id: %v", entry)
	}
	return id
}

// provisionTenantProject creates one more project through the corpus's OWN
// tenant-provisioning function and applies the tenant history to it. Nothing
// here writes DDL of its own: the point of the test is the shape the corpus
// makes.
func provisionTenantProject(t *testing.T, pool *pgxpool.Pool, projectID int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	dbtest.On(pool).CreateProject(t, projectOf(projectID), "import fixture project")
	// The caller must be a principal this deployment really holds, so that the
	// "user we do not hold" test below is about the payload and not about the
	// caller.
	if _, err := pool.Exec(ctx, `
INSERT INTO auth_core__user (id, email, name)
VALUES ($1, 'importer@example.invalid', 'Import Caller') ON CONFLICT (id) DO NOTHING`, importCallerID); err != nil {
		t.Fatalf("create the calling principal: %v", err)
	}
}

// newImportCorpusPool builds a throwaway database holding ONLY what a deployed
// installation of this repository holds: the bootstrap schema plus the embedded
// shared and tenant histories, applied by the same runner elitea-migrate uses.
func newImportCorpusPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return newConvertedPool(t, 2)
}

// An imported Inventory toolkit starts with automatic refresh off (issue 4213,
// review round 1): the export carries the switch, and nobody confirmed it in
// the project it lands in.
func TestAnImportedInventoryToolkitStartsWithAutoRefreshOff(t *testing.T) {
	pool := newImportCorpusPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	provisionTenantProject(t, pool, importProjectID)

	// The Inventory type comes from the provider catalogue, not the built-in list.
	dynamic := dynamicTypes{types: map[string]map[string]any{"inventory": {"properties": map[string]any{}}}}
	wired := eliteacore.NewHandler(pool, eliteacore.WithToolkitTypeChecker(
		toolkits.NewHandlerWithRepo(nil, toolkits.WithDynamicTypeSchemas(dynamic))))
	body := importAs(t, wired, []any{map[string]any{
		"entity": "toolkits", "name": "kg", "type": "inventory", "import_uuid": "tk-inv",
		"settings": map[string]any{"sources": []any{41}, "source_configs": map[string]any{
			"41": map[string]any{"auto_refresh": true, "branch": "dev"}}},
	}})
	toolkitID := onlyImportedToolkitID(t, body)

	var raw string
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT settings::text FROM %s.elitea_tools WHERE id = $1`,
		tenantSchema(importProjectID)), toolkitID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatal(err)
	}
	configs, _ := settings["source_configs"].(map[string]any)
	entry, _ := configs["41"].(map[string]any)
	if entry["auto_refresh"] != nil || entry["branch"] != "dev" {
		t.Fatalf("an imported toolkit kept the switch or lost its scope: %v", entry)
	}
}
