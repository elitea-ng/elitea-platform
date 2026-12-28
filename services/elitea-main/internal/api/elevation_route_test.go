package api_test

// The start and the end of an elevation, through the router (ADR-0059
// decision 5, "Path 1" steps 4 to 6; story R2.2c, issue 2597):
//
//   - the level of an elevation reaches the route gates: an elevation at the
//     admin level (an approval by a holder of `admin`) gets 403 where
//     admin.auth.users.super_admin is needed, one at the super_admin level
//     (an approval by a holder of `super_admin`) does not. The ledger records
//     the approver's level (elevation_request.go; the DB tests of
//     internal/api/v2/adminaccess);
//   - the composed router has the restriction middleware of R2.8a on every
//     route of the administration surface;
//   - a start route is mounted only when every control of an elevation is
//     composed (elevation_start_controls.go).

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// completeElevationStartControls composes every control of the start, as
// cmd/elitea-main does, with stand-ins that write nothing.
func completeElevationStartControls() api.ElevationStartControls {
	return api.ElevationStartControls{
		Events:            securityaudit.FailingAppender{Err: errors.New("no audit store in this test")},
		Notices:           adminaccess.WriteElevationNotices,
		SessionEnds:       endingSessionStore{},
		ProvisionalGrants: func() bool { return true },
	}
}

type endingSessionStore struct{ ends bool }

func (s endingSessionStore) EndsSessionElevations() bool { return !s.ends }

// An elevation at the admin level does not hold admin.auth.users.super_admin;
// one at the super_admin level does. Every route of the composed router that
// names the permission in its gate refuses an elevation by its action entry
// first (the acknowledgement is `deny`), and the in-handler checks read the
// standing set, so the gate is driven here on its own, as the router builds
// it, with the resolution an elevation of each level gives.
func TestTheLevelOfTheApproverIsTheLevelOfTheElevation(t *testing.T) {
	gate := apimw.RequireCentralPermissions(elevationResolver{}, auth.PermissionModeAdministration,
		adminaccess.SuperAdminPermission)
	router := chi.NewRouter()
	router.With(gate).Get("/needs-super-admin", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	send := func(scenario elevationScenario) int {
		request := httptest.NewRequestWithContext(
			auth.ContextWithUser(context.WithValue(context.Background(), scenarioKey{}, scenario), auth.User{
				ID: "00000000-0000-0000-0000-000000000031", UserID: "00000000-0000-0000-0000-000000000031", AuthType: "session", BrowserSessionRef: elevationTestSessionRef,
			}), http.MethodGet, "/needs-super-admin", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, request)
		return w.Code
	}
	if status := send(approvedAdmin); status != http.StatusForbidden {
		t.Fatalf("an elevation at the admin level: %d, want 403", status)
	}
	if status := send(approvedSuperAdmin); status != http.StatusNoContent {
		t.Fatalf("an elevation at the super_admin level: %d, want the permission held", status)
	}
}

// Every route of the administration surface, as the composed router drives
// it, has the restriction middleware of R2.8a in its chain.
func TestTheRestrictionMiddlewareIsOnEveryRouteOfTheAdministrationSurface(t *testing.T) {
	driven := drivenComposedSurface(t)
	routes, ok := driven.composed.Handler.(chi.Routes)
	if !ok {
		t.Fatalf("the composed handler is a %T, not a chi router", driven.composed.Handler)
	}
	restricted := map[string]bool{}
	if err := chi.Walk(routes, func(method, route string, _ http.Handler, middlewares ...func(http.Handler) http.Handler) error {
		for _, middleware := range middlewares {
			name := runtime.FuncForPC(reflect.ValueOf(middleware).Pointer()).Name()
			if strings.Contains(name, "(*elevationRestrictions).middleware") {
				restricted[method+" "+route] = true
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, entry := range driven.result.Surface {
		key := entry.Method + " " + entry.Pattern
		checked++
		if !restricted[key] {
			t.Errorf("%s is on the administration surface without the elevation restriction middleware", key)
		}
	}
	if checked < 300 {
		t.Fatalf("checked %d routes; the administration surface has more", checked)
	}
	for _, key := range []string{
		"POST /api/v2/console/access/elevations/{elevationID}/start",
		"POST /api/v2/console/access/elevations/{elevationID}/end",
	} {
		if !restricted[key] {
			t.Errorf("%s is not mounted behind the elevation restriction middleware", key)
		}
	}
}

// A start route is mounted only when every control is composed: without any
// one of them, the start and the end answer 404.
func TestNoStartRouteWithoutEveryControl(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://elevation@127.0.0.1:1/elevation?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	complete := completeElevationStartControls()
	if missing := complete.Missing(); len(missing) != 0 {
		t.Fatalf("the complete controls miss %v", missing)
	}
	cases := map[string]func(*api.ElevationStartControls){
		api.ElevationControlEvents:            func(c *api.ElevationStartControls) { c.Events = nil },
		api.ElevationControlNotices:           func(c *api.ElevationStartControls) { c.Notices = nil },
		api.ElevationControlSessionEnds:       func(c *api.ElevationStartControls) { c.SessionEnds = nil },
		api.ElevationControlProvisionalGrants: func(c *api.ElevationStartControls) { c.ProvisionalGrants = nil },
	}
	cases[api.ElevationControlSessionEnds+" (a store that does not end them)"] = func(c *api.ElevationStartControls) {
		c.SessionEnds = endingSessionStore{ends: true}
	}
	mounted := func(controls api.ElevationStartControls) bool {
		router := api.NewRouter(api.RouterConfig{Pool: pool, ElevationStart: controls})
		found := false
		_ = chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			if method == http.MethodPost && (strings.HasSuffix(route, "/access/elevations/{elevationID}/start") ||
				strings.HasSuffix(route, "/access/elevations/{elevationID}/end")) {
				found = true
			}
			return nil
		})
		return found
	}
	if !mounted(complete) {
		t.Fatal("every control composed, and the start route is not mounted")
	}
	for name, remove := range cases {
		controls := complete
		remove(&controls)
		if len(controls.Missing()) == 0 {
			t.Errorf("without %s: Missing answers nothing", name)
		}
		if mounted(controls) {
			t.Errorf("without %s: the start route is mounted", name)
		}
	}
}
