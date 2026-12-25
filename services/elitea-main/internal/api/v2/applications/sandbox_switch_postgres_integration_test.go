package applications_test

// #3751: a deployment without a Code sandbox stores no sandbox switch, however
// the save is shaped. The read-back is through GET, the editor's own reload.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
)

func storedInternalTools(t *testing.T, router *chi.Mux, path string) []any {
	t.Helper()
	read, stored := do(t, router, http.MethodGet, path, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read: status = %d, body = %s", read.Code, read.Body.String())
	}
	meta, _ := stored["meta"].(map[string]any)
	tools, _ := meta["internal_tools"].([]any)
	return tools
}

func TestHandlerPostgres_NoSandboxSwitchIsStoredWithoutASandbox(t *testing.T) {
	pool := newHandlerTestPool(t)
	seedHandlerUser(t, pool, objectids.UserIDFromTestNumber(1), "one@elitea.ai")
	router := newHandlerTestServer(t, pool, auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001", Email: "one@elitea.ai"})
	t.Cleanup(func() { internaltools.SetSandboxAvailable(true) })

	// With a sandbox the switch is stored.
	body := createBodyWithFullMeta("autotest_sandbox_switch")
	body["versions"].([]any)[0].(map[string]any)["meta"].(map[string]any)["internal_tools"] = []any{"planner", "pyodide"}
	recorder, created := do(t, router, http.MethodPost, "/applications/prompt_lib/00000000-0000-0000-0000-000000000001", body)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("create: status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	applicationID, _ := created["id"].(string)
	details, _ := created["version_details"].(map[string]any)
	versionID, _ := details["id"].(string)
	path := "/version/prompt_lib/00000000-0000-0000-0000-000000000001/" + applicationID + "/" + versionID
	if tools := storedInternalTools(t, router, path); len(tools) != 2 {
		t.Fatalf("with a sandbox: internal_tools = %v, want both names", tools)
	}

	// Without one, a save that does not even carry internal_tools clears the
	// stored name (the SQL meta merge).
	internaltools.SetSandboxAvailable(false)
	saved, _ := do(t, router, http.MethodPut, path, map[string]any{"name": "base", "meta": map[string]any{"step_limit": float64(9)}})
	if saved.Code != http.StatusCreated {
		t.Fatalf("save: status = %d, body = %s", saved.Code, saved.Body.String())
	}
	if tools := storedInternalTools(t, router, path); len(tools) != 1 || tools[0] != "planner" {
		t.Fatalf("after a save without a sandbox: internal_tools = %v, want [planner]", tools)
	}

	// And a create names no switch at all.
	createdWithout, withoutBody := do(t, router, http.MethodPost, "/applications/prompt_lib/00000000-0000-0000-0000-000000000001", func() map[string]any {
		b := createBodyWithFullMeta("autotest_sandbox_switch_create")
		b["versions"].([]any)[0].(map[string]any)["meta"].(map[string]any)["internal_tools"] = []any{"pyodide"}
		return b
	}())
	if createdWithout.Code != http.StatusCreated {
		t.Fatalf("create: status = %d, body = %s", createdWithout.Code, createdWithout.Body.String())
	}
	id2, _ := withoutBody["id"].(string)
	d2, _ := withoutBody["version_details"].(map[string]any)
	v2, _ := d2["id"].(string)
	if tools := storedInternalTools(t, router, "/version/prompt_lib/00000000-0000-0000-0000-000000000001/"+id2+"/"+v2); len(tools) != 0 {
		t.Fatalf("a create without a sandbox stored %v", tools)
	}
}
