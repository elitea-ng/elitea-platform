package api

// The evaluation authoring routes (issues 4137, 4138 and 4139) in the router
// NewRouter really builds. Each needs EVERY permission of its row: the turn
// routes also read chat text, and the drafts also read agent instructions.
// The requests are malformed on purpose, so a caller who passes the gates gets
// the handler's 400 and no repository is called.

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	v2evaluation "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
)

func TestEvaluationAuthoringRoutesRequireEveryPermission(t *testing.T) {
	const core = "/api/v2/elitea_core/"
	for _, route := range []struct {
		method, path string
		permissions  []string
	}{
		{http.MethodPost, "eval_dataset_import/prompt_lib/00000000-0000-0000-0000-000000000007/5", []string{v2evaluation.PermissionDatasetUpdate}},
		{http.MethodGet, "eval_case_sources/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009?kind=other", []string{
			v2evaluation.PermissionDatasetUpdate, "models.chat.conversations.list", "models.chat.messages.list",
		}},
		{http.MethodPost, "eval_dataset_promote/prompt_lib/00000000-0000-0000-0000-000000000007/5", []string{
			v2evaluation.PermissionDatasetUpdate, "models.chat.messages.list",
		}},
		{http.MethodPost, "generate_eval_dimensions/prompt_lib/00000000-0000-0000-0000-000000000007", []string{
			v2evaluation.PermissionDimensionCreate, "models.applications.versions.get",
		}},
	} {
		call := func(granted []string) int {
			router := NewRouter(RouterConfig{
				AuthValidator:             testTokenValidator{user: authenticatedTestUser()},
				PrincipalValidator:        testPrincipalValidator{},
				EvalDimensionsRepo:        struct{ v2evaluation.Repository }{},
				EvalDatasetsRepo:          struct{ v2evaluation.DatasetRepository }{},
				EvalRunsRepo:              struct{ v2evaluation.RunRepository }{},
				ProjectAccessQuerier:      &memberOfProject{project: "00000000-0000-0000-0000-000000000007"},
				ProjectPermissionResolver: fakePermissionResolver{granted: granted, forProject: "00000000-0000-0000-0000-000000000007"},
			})
			request := httptest.NewRequest(route.method, core+route.path, strings.NewReader(`{}`))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, testAuthHeader(request))
			return recorder.Code
		}
		if code := call(route.permissions); code != http.StatusBadRequest {
			t.Errorf("%s with every permission answered %d, want the handler's 400", route.path, code)
		}
		for i, missing := range route.permissions {
			if code := call(slices.Delete(slices.Clone(route.permissions), i, i+1)); code != http.StatusForbidden {
				t.Errorf("%s without %s answered %d, want 403", route.path, missing, code)
			}
		}
	}
}
