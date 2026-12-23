package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
)

type systemChecker struct {
	apps, versions map[string]bool
	err            error
	asked          int
}

func (c *systemChecker) IsSystemApplication(_ context.Context, project, id string) (bool, error) {
	c.asked++
	return c.apps[project+"/"+id], c.err
}

func (c *systemChecker) IsSystemVersion(_ context.Context, project, id string) (bool, error) {
	c.asked++
	return c.versions[project+"/"+id], c.err
}

func admit(next http.Handler) http.Handler { return next }

func deny(http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
}

func guardedRouter(checker middleware.SystemApplicationChecker) chi.Router {
	return guardedRouterWith(checker, admit)
}

func guardedRouterWith(checker middleware.SystemApplicationChecker, access func(http.Handler) http.Handler) chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.RefuseSystemApplications(r, checker, access))
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	r.Get("/api/v2/elitea_core/application/prompt_lib/{projectID}/{applicationID}", ok)
	r.Put("/api/v2/elitea_core/publish/prompt_lib/{projectID}/{versionID}", ok)
	r.Get("/api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}/{versionID}", ok)
	r.Get("/api/v2/elitea_core/conversations/prompt_lib/{projectID}", ok)
	return r
}

func call(router http.Handler, method, path string, credential bool) int {
	request := httptest.NewRequest(method, path, nil)
	if credential {
		request.Header.Set("Authorization", "Bearer x")
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response.Code
}

func TestTheGuardAnswersNotFoundForASystemApplicationAndItsVersions(t *testing.T) {
	checker := &systemChecker{apps: map[string]bool{"7/42": true}, versions: map[string]bool{"7/99": true}}
	router := guardedRouter(checker)

	for _, test := range []struct {
		name, method, path string
		credential         bool
		want               int
	}{
		{"system application", "GET", "/api/v2/elitea_core/application/prompt_lib/7/42", true, http.StatusNotFound},
		{"system version", "PUT", "/api/v2/elitea_core/publish/prompt_lib/7/99", true, http.StatusNotFound},
		{"an ordinary application", "GET", "/api/v2/elitea_core/application/prompt_lib/7/43", true, http.StatusNoContent},
		{"the same id in another project", "GET", "/api/v2/elitea_core/application/prompt_lib/8/42", true, http.StatusNoContent},
		{"a skill version with the same number", "GET", "/api/v2/elitea_core/skill/prompt_lib/7/5/99", true, http.StatusNoContent},
		{"a route with no application id", "GET", "/api/v2/elitea_core/conversations/prompt_lib/7", true, http.StatusNoContent},
	} {
		if got := call(router, test.method, test.path, test.credential); got != test.want {
			t.Errorf("%s: status = %d, want %d", test.name, got, test.want)
		}
	}
}

func TestTheGuardLeavesTheRouteToAnswerWhenTheCheckFails(t *testing.T) {
	router := guardedRouter(&systemChecker{err: context.DeadlineExceeded})
	if got := call(router, "GET", "/api/v2/elitea_core/application/prompt_lib/7/42", true); got != http.StatusNoContent {
		t.Fatalf("status = %d: a failed check must not turn the route into an error", got)
	}
}

func TestANonMemberIsRefusedByTheMembershipGateAndNothingIsRead(t *testing.T) {
	checker := &systemChecker{apps: map[string]bool{"7/42": true}}
	router := guardedRouterWith(checker, deny)
	if got := call(router, "GET", "/api/v2/elitea_core/application/prompt_lib/7/42", true); got != http.StatusForbidden {
		t.Fatalf("status = %d, want the membership gate's 403", got)
	}
	if checker.asked != 0 {
		t.Fatalf("the tenant was read %d time(s) for a caller the project refuses", checker.asked)
	}
}
