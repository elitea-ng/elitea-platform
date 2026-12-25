package api

// Chat templates (issue 4237): any member who can read the project reads the
// templates (so every member's new chat may use the default), and only a
// person with the project settings permission writes them. The server
// enforces it; the web hiding the controls is not the gate. Each row withholds
// one permission from an otherwise entitled member and expects 403 from the
// gate; with it held the request reaches the handler (which, with no database
// in this router, answers 503).

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestChatTemplateRoutesNeedTheirPermissions(t *testing.T) {
	const readPermission = "models.project_context.view"
	const writePermission = "models.project_settings.edit"
	routes := []struct {
		method, path, permission string
	}{
		{http.MethodGet, "/api/v2/elitea_core/chat_templates/prompt_lib/00000000-0000-0000-0000-000000000007/templates", readPermission},
		{http.MethodPost, "/api/v2/elitea_core/chat_templates/prompt_lib/00000000-0000-0000-0000-000000000007/templates", writePermission},
		{http.MethodPut, "/api/v2/elitea_core/chat_templates/prompt_lib/00000000-0000-0000-0000-000000000007/templates/3", writePermission},
		{http.MethodDelete, "/api/v2/elitea_core/chat_templates/prompt_lib/00000000-0000-0000-0000-000000000007/templates/3", writePermission},
	}
	// The read permission alone: an editor holds it and the project's context
	// edit, never the settings permission.
	serve := func(granted []string, method, path string) *httptest.ResponseRecorder {
		router := newEliteaCoreProjectScopeRouter(&memberOfProject{project: "00000000-0000-0000-0000-000000000007"},
			fakePermissionResolver{granted: granted, forProject: "00000000-0000-0000-0000-000000000007"})
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(method, path, strings.NewReader("{}"))))
		return recorder
	}
	all := []string{readPermission, writePermission, "models.project_context.edit"}
	for _, route := range routes {
		t.Run(route.method+" "+route.path+" without "+route.permission, func(t *testing.T) {
			granted := slices.DeleteFunc(slices.Clone(all), func(permission string) bool { return permission == route.permission })
			if recorder := serve(granted, route.method, route.path); recorder.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 for a member without %q; body=%s", recorder.Code, route.permission, recorder.Body.String())
			}
		})
		t.Run(route.method+" "+route.path+" with it", func(t *testing.T) {
			if recorder := serve(all, route.method, route.path); recorder.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want the handler's 503 (no database); body=%s", recorder.Code, recorder.Body.String())
			}
		})
		t.Run(route.method+" "+route.path+" in another project", func(t *testing.T) {
			other := strings.Replace(route.path, "/prompt_lib/00000000-0000-0000-0000-000000000007", "/prompt_lib/00000000-0000-0000-0000-000000000008", 1)
			if recorder := serve(all, route.method, other); recorder.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}
	// The project context edit permission (an editor's) does not write a template.
	editorOnly := []string{readPermission, "models.project_context.edit"}
	for _, route := range routes[1:] {
		if recorder := serve(editorOnly, route.method, route.path); recorder.Code != http.StatusForbidden {
			t.Fatalf("%s %s: an editor without the settings permission got %d, want 403", route.method, route.path, recorder.Code)
		}
	}
}
