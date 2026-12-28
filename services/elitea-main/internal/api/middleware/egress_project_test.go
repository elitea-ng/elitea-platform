package middleware

// The project gates record the project they authorised the caller for, so a
// refusal of Main's egress guard made while serving the request is a signal
// in that project's partition (ADR-0058 E3.5a, issue 2373); a refused
// request never reaches a handler; a malformed project id records none.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

func egressProjectOf(t *testing.T, gate func(http.Handler) http.Handler, pattern, path string) (objectids.ProjectID, bool) {
	t.Helper()
	var (
		got     objectids.ProjectID
		reached bool
	)
	router := chi.NewRouter()
	router.With(gate).Get(pattern, func(w http.ResponseWriter, r *http.Request) {
		reached = true
		got, _ = egress.ProjectFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: objectids.UserIDFromTestNumber(42).String(), UserID: objectids.UserIDFromTestNumber(42).String()}))
	router.ServeHTTP(httptest.NewRecorder(), req)
	return got, reached
}

func TestProjectGatesRecordTheEgressProject(t *testing.T) {
	holds := stubResolver{permissions: []string{"a.b"}}
	member := RequireProjectAccessWith(&fakeQuerier{handler: func(string, ...any) pgx.Row {
		return fakeRow{vals: []any{true, true}}
	}})
	cases := map[string]struct {
		gate          func(http.Handler) http.Handler
		pattern, path string
		want          objectids.ProjectID
	}{
		"resolved permissions": {RequireResolvedPermissions(holds, "default", "a.b"), "/p/{projectID}/x", "/p/" + pid(31).String() + "/x", pid(31)},
		"query project":        {RequireResolvedPermissionsForProject(holds, "default", ProjectIDFromQuery("project_id"), "a.b"), "/x", "/x?project_id=" + pid(32).String(), pid(32)},
		"project or central":   {RequireResolvedPermissionsForProjectOrCentral(holds, "default", ProjectIDFromQuery("project_id"), nil, "a.b"), "/x", "/x?project_id=" + pid(33).String(), pid(33)},
		"project membership":   {member, "/p/{projectID}/x", "/p/" + pid(34).String() + "/x", pid(34)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, reached := egressProjectOf(t, tc.gate, tc.pattern, tc.path)
			if !reached || got != tc.want {
				t.Fatalf("reached %v, project %s; want %s", reached, got, tc.want)
			}
		})
	}
	if _, reached := egressProjectOf(t, RequireResolvedPermissions(stubResolver{}, "default", "a.b"), "/p/{projectID}/x", "/p/"+pid(35).String()+"/x"); reached {
		t.Fatal("a refused caller reached the handler")
	}
	// Anything that is not the canonical text of a project GUID records none: an
	// old number, upper case, the nil GUID.
	for _, malformed := range []string{"not-a-guid", "31", "00000000-0000-0000-0000-000000000000", "0B7C6F9E-2A4D-4D38-9A51-6F1D3C2B7E10"} {
		if got, _ := egress.ProjectFromContext(withEgressProject(context.Background(), malformed)); got.Valid() {
			t.Fatalf("a malformed project id %q recorded %s", malformed, got)
		}
	}
}
