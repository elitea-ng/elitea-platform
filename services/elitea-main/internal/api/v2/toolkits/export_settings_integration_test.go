package toolkits

import (
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/go-chi/chi/v5"
)

// The document of one toolkit keeps the settings its type declares and the
// names of its environment variables.
func TestToolkitExportFollowsTheSettingsSchema(t *testing.T) {
	pool := newToolkitsIntegrationPool(t)
	const marker = "settings-marker-value"
	var toolkitID objectids.ToolkitID
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO p_00000000000000000000000000000001.elitea_tools (name, type, description, settings, env_vars, meta, owner_id, author_id, created_at)
		VALUES ('export-fixture', 'mcp', '',
			jsonb_build_object('url', 'https://mcp.example.test/mcp', 'headers', jsonb_build_object('X-Anything', $1::text), 'undeclared', $1::text),
			jsonb_build_array(jsonb_build_object('name', 'REGION', 'value', $1::text)),
			jsonb_build_object('mcp', true, 'auth', jsonb_build_object('access_token', $1::text)),
			'00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC') RETURNING id`, marker).Scan(&toolkitID); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Get("/toolkit_export/prompt_lib/{projectID}/{toolkitID}", NewHandler(pool).ExportToolkit)
	recorder := doToolkitRequest(t, router, http.MethodGet, "/toolkit_export/prompt_lib/00000000-0000-0000-0000-000000000001/"+toolkitID.String())
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK || !strings.Contains(body, "https://mcp.example.test/mcp") || !strings.Contains(body, "REGION") {
		t.Fatalf("status = %d, body = %s", recorder.Code, body)
	}
	if strings.Contains(body, marker) {
		t.Fatalf("the document keeps a value the schema does not serve: %s", body)
	}
}
