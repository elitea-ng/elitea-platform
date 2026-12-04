package main

// The composition root of break-glass (ADR-0059, "Consequences", the merge
// order; story R2.2c, issue 2597): the start route is mounted with every
// control of an elevation, and a composition that misses one mounts none.
// The controls are the event writer (R2.3), the notice writer (R2.5a), the
// restriction middleware (R2.8a/b, the router's own; the api test
// TestTheRestrictionMiddlewareIsOnEveryRouteOfTheAdministrationSurface checks
// each route), the session-end hooks (R2.11) and the provisional grant
// interception (R2.12a/b).

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsession"
)

// main.go's api.RouterConfig sets ElevationStart from elevationStartControls,
// with the browser session store and the Form session store main composes.
func TestMainComposesTheElevationStartControls(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	var value ast.Expr
	for _, element := range routerConfigLiteral(t, file).Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "ElevationStart" {
				value = pair.Value
			}
		}
	}
	call, ok := value.(*ast.CallExpr)
	if !ok {
		t.Fatal("api.RouterConfig in main.go does not set ElevationStart from elevationStartControls(...): " +
			"no route can start an elevation, or one starts without its controls")
	}
	if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != "elevationStartControls" {
		t.Fatalf("ElevationStart is set from %T, not elevationStartControls", call.Fun)
	}
	if len(call.Args) != 2 {
		t.Fatal("elevationStartControls takes the browser session store and the Form session store")
	}
	if arg, ok := call.Args[0].(*ast.Ident); !ok || arg.Name != "browserSessionStore" {
		t.Fatal("elevationStartControls must take browserSessionStore, the store behind the session manager")
	}
	form, ok := call.Args[1].(*ast.CallExpr)
	selector, isSelector := (*ast.SelectorExpr)(nil), false
	if ok {
		selector, isSelector = form.Fun.(*ast.SelectorExpr)
	}
	if !isSelector || selector.Sel.Name != "FormSessionStore" {
		t.Fatal("elevationStartControls must take formGraph.FormSessionStore(), the store behind the Form sessions")
	}
	if receiver, ok := selector.X.(*ast.Ident); !ok || receiver.Name != "formGraph" {
		t.Fatal("elevationStartControls must take formGraph.FormSessionStore(), the store behind the Form sessions")
	}
}

func refusedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://wiring@127.0.0.1:1/wiring?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func startRouteMounted(t *testing.T, pool *pgxpool.Pool, controls api.ElevationStartControls) bool {
	t.Helper()
	router := api.NewRouter(api.RouterConfig{Pool: pool, ElevationStart: controls})
	mounted := false
	_ = chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodPost && strings.HasSuffix(route, "/access/elevations/{elevationID}/start") {
			mounted = true
		}
		return nil
	})
	return mounted
}

// The production composition is complete and mounts the start route; each
// control removed from it leaves the route unmounted.
func TestTheStartRouteNeedsEveryControlOfTheCompositionRoot(t *testing.T) {
	pool := refusedPool(t)
	store, err := browsersession.NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	forms, err := authsession.NewPostgresStore(pool, authsession.Config{TTL: time.Hour, PreLoginTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	composed := elevationStartControls(store, nil)
	if missing := composed.Missing(); len(missing) != 0 {
		t.Fatalf("the composition root misses %v", missing)
	}
	if !startRouteMounted(t, pool, composed) {
		t.Fatal("the composition root is complete and the start route is not mounted")
	}
	// A Form deployment: the Form session store ends a Form session's
	// elevation, so the start route is mounted there too; with both stores,
	// each must end it.
	for name, controls := range map[string]api.ElevationStartControls{
		"the Form store only": elevationStartControls(nil, forms),
		"both stores":         elevationStartControls(store, forms),
	} {
		if missing := controls.Missing(); len(missing) != 0 {
			t.Errorf("%s: the composition root misses %v", name, missing)
		}
	}
	if missing := elevationStartControls(store, &authsession.PostgresStore{}).Missing(); len(missing) != 1 ||
		missing[0] != api.ElevationControlSessionEnds {
		t.Fatalf("with a Form store that ends nothing: missing %v, want the session-end hooks", missing)
	}
	if missing := elevationStartControls(nil, nil).Missing(); len(missing) != 1 || missing[0] != api.ElevationControlSessionEnds {
		t.Fatalf("without a session store: missing %v, want the session-end hooks", missing)
	}
	// One check gates BOTH routes that start an elevation: the start of an
	// approved request (R2.2c) and the sealed sign-in page (R2.7b). The
	// complete composition mounts both; without any one control, neither.
	if !sealedPageMounted(t, func(c api.ElevationStartControls) api.ElevationStartControls { return c }) {
		t.Fatal("the composition root is complete and the sealed sign-in page is not mounted")
	}
	for name, remove := range map[string]func(*api.ElevationStartControls){
		"the event writer":                   func(c *api.ElevationStartControls) { c.Events = nil },
		"the notice writer":                  func(c *api.ElevationStartControls) { c.Notices = nil },
		"the session-end hooks":              func(c *api.ElevationStartControls) { c.SessionEnds = nil },
		"the provisional grant interception": func(c *api.ElevationStartControls) { c.ProvisionalGrants = nil },
	} {
		controls := composed
		remove(&controls)
		if startRouteMounted(t, pool, controls) {
			t.Errorf("without %s the start route is mounted", name)
		}
		if sealedPageMounted(t, func(c api.ElevationStartControls) api.ElevationStartControls { remove(&c); return c }) {
			t.Errorf("without %s the sealed sign-in page is mounted", name)
		}
	}
}

// sealedPageMounted reports whether the router composed as main.go does
// serves the sealed sign-in page with the controls that adjust gives.
func sealedPageMounted(t *testing.T, adjust func(api.ElevationStartControls) api.ElevationStartControls) bool {
	t.Helper()
	response := httptest.NewRecorder()
	sealedTestRouter(t, adjust).ServeHTTP(response, httptest.NewRequest(http.MethodGet, browserauth.SealedSignInPath, nil))
	return response.Code == http.StatusOK
}
