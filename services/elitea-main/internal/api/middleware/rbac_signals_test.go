package middleware_test

// ADR-0058 E2.6a (#2365): the permission gate's refusals are
// access.authz_denied signals, in the platform partition for the central
// administration gate and in the project's partition for a project route,
// with the route template, the mode and the REQUIRED permissions only.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// recordingSink records every refusal it is handed.
type recordingSink struct {
	mu       sync.Mutex
	refusals []accesssignal.Refusal
}

func (s *recordingSink) AccessRefused(r accesssignal.Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals = append(s.refusals, r)
}

func (s *recordingSink) all() []accesssignal.Refusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]accesssignal.Refusal(nil), s.refusals...)
}

// The caller holds a wide set that must never reach the signal.
var callersOwnSet = []string{"models.applications.view", "secret.caller.only", "projects.members.view"}

func holding(perms ...string) permissionResolverFunc {
	return func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(42), Permissions: perms}, nil
	}
}

func denying(err error) permissionResolverFunc {
	return func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{}, err
	}
}

// serveSignals routes pattern behind gate with sink on the context and
// requests path as user 42 (with an administration role name, which must
// not reach the signal).
func serveSignals(t *testing.T, sink accesssignal.Sink, pattern, path string, gate func(http.Handler) http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Use(accesssignal.Middleware(sink, nil))
	router.With(gate).Get(pattern, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{
		ID: objectids.UserIDFromTestNumber(42).String(), UserID: objectids.UserIDFromTestNumber(42).String(), Roles: []string{"secret_role_name"},
	}))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func onlyRefusal(t *testing.T, sink *recordingSink) accesssignal.Refusal {
	t.Helper()
	got := sink.all()
	if len(got) != 1 {
		t.Fatalf("signals = %d (%+v), want exactly 1", len(got), got)
	}
	return got[0]
}

// assertNoPrivateFields: no user permission set, no role name of the caller,
// no id from the URL.
func assertNoPrivateFields(t *testing.T, r accesssignal.Refusal, urlIDs ...string) {
	t.Helper()
	for _, p := range r.Permissions {
		if slices.Contains(callersOwnSet, p) {
			t.Fatalf("signal names the caller's own permission %q: %+v", p, r)
		}
	}
	all := strings.Join(append([]string{r.Route, r.Mode, r.Code, r.Role}, r.Permissions...), "|")
	if strings.Contains(all, "secret_role_name") {
		t.Fatalf("signal names the caller's role: %+v", r)
	}
	for _, id := range urlIDs {
		if strings.Contains(r.Route, id) {
			t.Fatalf("route %q holds the URL id %q", r.Route, id)
		}
	}
}

func TestCentralGateRefusalIsOneAuthzDeniedInThePlatformPartition(t *testing.T) {
	sink := &recordingSink{}
	rec := serveSignals(t, sink, "/api/v2/console/auth_users/{mode}", "/api/v2/console/auth_users/console",
		middleware.RequireCentralPermissions(holding(callersOwnSet...), auth.PermissionModeAdministration,
			"admin.auth.users.view", "configuration.users.users.view"))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "insufficient permissions") {
		t.Fatalf("answer = %d %q, want the unchanged 403", rec.Code, rec.Body.String())
	}
	r := onlyRefusal(t, sink)
	if r.Kind != accesssignal.KindAuthzDenied || r.ProjectID.Valid() || r.UserGUID != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("refusal = %+v, want authz_denied in the platform partition for user 42", r)
	}
	if r.Route != "/api/v2/console/auth_users/{mode}" || r.Mode != auth.PermissionModeAdministration {
		t.Fatalf("route/mode = %q/%q", r.Route, r.Mode)
	}
	if !slices.Equal(r.Permissions, []string{"admin.auth.users.view", "configuration.users.users.view"}) {
		t.Fatalf("permissions = %v, want the required set", r.Permissions)
	}
	if r.Code != middleware.AuthzReasonNotHeld {
		t.Fatalf("reason = %q", r.Code)
	}
	assertNoPrivateFields(t, r)
}

func TestProjectRouteRefusalIsInTheProjectsPartition(t *testing.T) {
	sink := &recordingSink{}
	rec := serveSignals(t, sink, "/api/v2/projects/{projectID}/apps", "/api/v2/projects/"+pid(77).String()+"/apps",
		middleware.RequireResolvedPermissions(holding(callersOwnSet...), "default", "models.applications.edit"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	r := onlyRefusal(t, sink)
	if r.ProjectID != pid(77) || r.Route != "/api/v2/projects/{projectID}/apps" || r.Mode != "default" {
		t.Fatalf("refusal = %+v, want project 77 with the template", r)
	}
	if !slices.Equal(r.Permissions, []string{"models.applications.edit"}) {
		t.Fatalf("permissions = %v", r.Permissions)
	}
	assertNoPrivateFields(t, r, pid(77).String())
}

func TestResolverDenialIsOneAuthzDenied(t *testing.T) {
	sink := &recordingSink{}
	rec := serveSignals(t, sink, "/api/v2/projects/{projectID}/apps", "/api/v2/projects/"+pid(5).String()+"/apps",
		middleware.RequireResolvedPermissions(denying(auth.ErrPermissionDenied), "default", "models.applications.edit"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	r := onlyRefusal(t, sink)
	if r.ProjectID != pid(5) || r.Code != middleware.AuthzReasonPrincipalDenied || r.UserGUID != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("refusal = %+v", r)
	}
}

func TestMembershipGateRefusalIsOneAuthzDenied(t *testing.T) {
	sink := &recordingSink{}
	resolver := membershipResolverFunc(func(context.Context, auth.User, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(42), Permissions: callersOwnSet}, nil
	})
	rec := serveSignals(t, sink, "/api/v2/projects", "/api/v2/projects",
		middleware.RequireResolvedMembershipPermissions(resolver, "default", "projects.projects.view"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	r := onlyRefusal(t, sink)
	// The membership gate names no project: the platform partition.
	if r.ProjectID.Valid() || r.Route != "/api/v2/projects" || !slices.Equal(r.Permissions, []string{"projects.projects.view"}) {
		t.Fatalf("refusal = %+v", r)
	}
	assertNoPrivateFields(t, r)
}

func TestPersonalProjectGateRefusalIsInTheProjectsPartition(t *testing.T) {
	sink := &recordingSink{}
	notPersonal := func(context.Context, string, objectids.UserID) (bool, error) { return false, nil }
	rec := serveSignals(t, sink, "/api/v2/projects/{projectID}/settings", "/api/v2/projects/"+pid(9).String()+"/settings",
		middleware.RequireResolvedPermissionOrPersonalProject(holding("projects.settings.view"), "default",
			notPersonal, "projects.settings.view", "projects.settings.edit"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	r := onlyRefusal(t, sink)
	if r.ProjectID != pid(9) || !slices.Equal(r.Permissions, []string{"projects.settings.edit"}) {
		t.Fatalf("refusal = %+v", r)
	}
}

func TestGateFaultsAndResolverFailuresEmitNothing(t *testing.T) {
	cases := map[string]struct {
		pattern, path string
		gate          func(http.Handler) http.Handler
		status        int
	}{
		"no resolver": {"/api/v2/console/x", "/api/v2/console/x",
			middleware.RequireCentralPermissions(nil, auth.PermissionModeAdministration, "a.b"), http.StatusForbidden},
		"no project id": {"/api/v2/apps", "/api/v2/apps",
			middleware.RequireResolvedPermissions(holding(), "default", "a.b"), http.StatusForbidden},
		"invalid project id": {"/api/v2/apps", "/api/v2/apps",
			middleware.RequireResolvedPermissionsForProject(holding(), "default", middleware.ProjectIDFromQuery("project_id"), "a.b"), http.StatusForbidden},
		"unclassified resolver error": {"/api/v2/projects/{projectID}/apps", "/api/v2/projects/" + pid(3).String() + "/apps",
			middleware.RequireResolvedPermissions(denying(errors.New("pool exhausted")), "default", "a.b"), http.StatusInternalServerError},
		"membership without resolver": {"/api/v2/projects", "/api/v2/projects",
			middleware.RequireResolvedMembershipPermissions(nil, "default", "a.b"), http.StatusForbidden},
		"personal project check failure": {"/api/v2/projects/{projectID}/s", "/api/v2/projects/3/s",
			middleware.RequireResolvedPermissionOrPersonalProject(holding("p.view"), "default",
				func(context.Context, string, objectids.UserID) (bool, error) { return false, errors.New("db down") }, "p.view", "p.edit"),
			http.StatusInternalServerError},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			sink := &recordingSink{}
			rec := serveSignals(t, sink, tc.pattern, tc.path, tc.gate)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if got := sink.all(); len(got) != 0 {
				t.Fatalf("a configuration fault or a 500 emitted %+v", got)
			}
		})
	}
}

func TestAdmittedRequestEmitsNothing(t *testing.T) {
	sink := &recordingSink{}
	rec := serveSignals(t, sink, "/api/v2/console/x", "/api/v2/console/x",
		middleware.RequireCentralPermissions(holding("admin.auth.users.view"), auth.PermissionModeAdministration, "admin.auth.users.view"))
	if rec.Code != http.StatusNoContent || len(sink.all()) != 0 {
		t.Fatalf("status %d, signals %+v", rec.Code, sink.all())
	}
}

// The answer is byte-identical with and without a sink.
func TestRefusalAnswerIsUnchangedBySignals(t *testing.T) {
	gate := middleware.RequireCentralPermissions(holding(), auth.PermissionModeAdministration, "admin.auth.users.view")
	with := serveSignals(t, &recordingSink{}, "/x", "/x", gate)
	without := serveSignals(t, nil, "/x", "/x", gate)
	if with.Code != without.Code || with.Body.String() != without.Body.String() ||
		!equalHeaders(with.Header(), without.Header()) {
		t.Fatalf("answers differ: %d %q %v vs %d %q %v", with.Code, with.Body, with.Header(), without.Code, without.Body, without.Header())
	}
}

func equalHeaders(a, b http.Header) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

func TestSignalAuthzDeniedForAnInHandlerRefusal(t *testing.T) {
	sink := &recordingSink{}
	router := chi.NewRouter()
	router.Use(accesssignal.Middleware(sink, nil))
	router.Get("/api/v2/console/things/{projectID}", func(w http.ResponseWriter, r *http.Request) {
		middleware.SignalAuthzDenied(r, auth.PermissionModeAdministration, "admin.things.manage")
		w.WriteHeader(http.StatusForbidden)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v2/console/things/"+pid(12).String(), nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()}))
	router.ServeHTTP(httptest.NewRecorder(), req)
	r := onlyRefusal(t, sink)
	if r.Kind != accesssignal.KindAuthzDenied || r.ProjectID != pid(12) || r.UserGUID != objectids.UserIDFromTestNumber(7) ||
		r.Route != "/api/v2/console/things/{projectID}" || !slices.Equal(r.Permissions, []string{"admin.things.manage"}) ||
		r.Code != middleware.AuthzReasonInHandler {
		t.Fatalf("refusal = %+v", r)
	}
}

// A gate attached with Use on a mounted sub-router runs before chi matched
// the endpoint; the signal still names the endpoint's full template.
func TestGateOnAMountedSubRouterNamesTheFullTemplate(t *testing.T) {
	sink := &recordingSink{}
	admin := chi.NewRouter()
	admin.Use(middleware.RequireCentralPermissions(holding(), auth.PermissionModeAdministration, "admin.auth.users.view"))
	admin.Get("/auth_users/{mode}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	router := chi.NewRouter()
	router.Use(accesssignal.Middleware(sink, nil))
	router.Route("/api/v2", func(r chi.Router) { r.Mount("/console", admin) })
	req := httptest.NewRequest(http.MethodGet, "/api/v2/console/auth_users/console", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: objectids.UserIDFromTestNumber(42).String(), UserID: objectids.UserIDFromTestNumber(42).String()}))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	if r := onlyRefusal(t, sink); r.Route != "/api/v2/console/auth_users/{mode}" {
		t.Fatalf("route = %q, want the full template", r.Route)
	}
}
