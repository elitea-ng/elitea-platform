package applications_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// ADR-0073: the toolkits of a version come back in the order they were attached,
// as the worker keeps them ready (mapping id), also after a row was changed. A
// changed row moves to the end of the table's storage, so a read with no ORDER BY
// answers it last: the page then showed a different order than the run used.
func TestHandlerPostgres_TheToolsOfAVersionKeepTheirOrderAfterARowIsToggled(t *testing.T) {
	pool := newHandlerTestPool(t)
	seedHandlerUser(t, pool, objectids.UserIDFromTestNumber(7), "reader@example.test")
	router := newHandlerTestServer(t, pool, auth.User{ID: "00000000-0000-0000-0000-000000000007", Email: "reader@example.test"})
	recorder, created := do(t, router, http.MethodPost, "/applications/prompt_lib/00000000-0000-0000-0000-000000000001", j14CreateBody("tool order"))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", recorder.Code, recorder.Body.String())
	}
	details, _ := created["version_details"].(map[string]any)
	versionID := fmt.Sprint(details["id"])
	for _, name := range []string{"first", "second", "third"} {
		if _, err := pool.Exec(t.Context(), `
WITH tool AS (
	INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, name, type, description, settings, meta, owner_id, author_id, created_at)
	VALUES (gen_random_uuid(), $2, 'mcp', '', '{"url": "https://mcp.example.test/mcp"}'::jsonb,
		'{}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC') RETURNING id)
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (entity_version_id, entity_type, tool_id, entity_id, created_at)
SELECT version.id, 'agent', tool.id, version.application_id, now() AT TIME ZONE 'UTC'
FROM p_00000000000000000000000000000001.application_versions AS version, tool WHERE version.id::text = $1`, versionID, name); err != nil {
			t.Fatal(err)
		}
	}
	// Toggle the first row (what the Keep ready switch does), twice.
	for _, on := range []bool{true, false, true} {
		if _, err := pool.Exec(t.Context(), `
UPDATE p_00000000000000000000000000000001.entity_tool_mapping SET keep_ready = $2
WHERE id = (SELECT min(id) FROM p_00000000000000000000000000000001.entity_tool_mapping WHERE entity_version_id::text = $1)`, versionID, on); err != nil {
			t.Fatal(err)
		}
	}

	reader := chi.NewRouter()
	h := handler.NewHandler(repos.NewApplicationsRepo(pool), pool).WithToolkitSettingsExporter(toolkits.NewHandler(pool))
	reader.Get("/application/prompt_lib/{projectID}/{applicationID}", h.Get)
	recorder, read := do(t, reader, http.MethodGet,
		fmt.Sprintf("/application/prompt_lib/00000000-0000-0000-0000-000000000001/%v", created["id"]), nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("read = %d: %s", recorder.Code, recorder.Body.String())
	}
	got := toolNames(read)
	want := []string{"first", "second", "third"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the tools came back as %v, want %v (the order they were attached in)", got, want)
	}
}

func toolNames(read map[string]any) []string {
	details, _ := read["version_details"].(map[string]any)
	tools, _ := details["tools"].([]any)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		if row, ok := tool.(map[string]any); ok {
			names = append(names, fmt.Sprint(row["name"]))
		}
	}
	return names
}
