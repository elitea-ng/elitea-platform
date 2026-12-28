package applications_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// A version read serves the settings of the attached toolkits by the shared
// rule (toolkitexport), for the canonical rows (`config`) and for the rows a
// migrated tenant keeps in application_tools (`settings`).
func TestHandlerPostgres_VersionReadFollowsTheSettingsSchema(t *testing.T) {
	pool := newHandlerTestPool(t)
	seedHandlerUser(t, pool, objectids.UserIDFromTestNumber(7), "reader@example.test")
	router := newHandlerTestServer(t, pool, auth.User{ID: "00000000-0000-0000-0000-000000000007", Email: "reader@example.test"})
	recorder, created := do(t, router, http.MethodPost, "/applications/prompt_lib/00000000-0000-0000-0000-000000000001", j14CreateBody("settings read"))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", recorder.Code, recorder.Body.String())
	}
	details, _ := created["version_details"].(map[string]any)
	const marker = "settings-marker-value"
	if _, err := pool.Exec(t.Context(), `
WITH tool AS (
	INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, name, type, description, settings, meta, owner_id, author_id, created_at)
	VALUES (gen_random_uuid(), 'mcp', 'mcp', '', jsonb_build_object('url', 'https://mcp.example.test/mcp', 'headers', jsonb_build_object('X-Anything', $2::text)),
		'{}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC') RETURNING id)
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (entity_version_id, entity_type, tool_id, entity_id, created_at)
SELECT version.id, 'agent', tool.id, version.application_id, now() AT TIME ZONE 'UTC'
FROM p_00000000000000000000000000000001.application_versions AS version, tool WHERE version.id::text = $1`, fmt.Sprint(details["id"]), marker); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`
CREATE TABLE p_00000000000000000000000000000001.application_tools (
	id serial PRIMARY KEY, application_version_id uuid, name text, type text, settings jsonb)`, `
INSERT INTO p_00000000000000000000000000000001.application_tools (application_version_id, name, type, settings)
SELECT id, 'older', 'mcp', '{"url": "https://older.example.test/mcp", "client_secret": "settings-marker-value"}'::jsonb
FROM p_00000000000000000000000000000001.application_versions`} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	reader := chi.NewRouter()
	reader.Get("/application/prompt_lib/{projectID}/{applicationID}",
		handler.NewHandler(repos.NewApplicationsRepo(pool), pool).WithToolkitSettingsExporter(toolkits.NewHandler(pool)).Get)
	recorder, read := do(t, reader, http.MethodGet,
		fmt.Sprintf("/application/prompt_lib/00000000-0000-0000-0000-000000000001/%v", created["id"]), nil)
	encoded, _ := json.Marshal(read)
	if recorder.Code != http.StatusOK || !strings.Contains(string(encoded), "https://mcp.example.test/mcp") ||
		!strings.Contains(string(encoded), "https://older.example.test/mcp") {
		t.Fatalf("read = %d: %s", recorder.Code, encoded)
	}
	if strings.Contains(string(encoded), marker) {
		t.Fatalf("the answer keeps a value the schema does not serve: %s", encoded)
	}
}
