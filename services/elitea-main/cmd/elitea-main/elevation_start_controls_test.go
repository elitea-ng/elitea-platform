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
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// main.go's api.RouterConfig sets ElevationStart from elevationStartControls,
// with the browser session store main composes.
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
	if len(call.Args) != 1 {
		t.Fatal("elevationStartControls takes the browser session store")
	}
	if arg, ok := call.Args[0].(*ast.Ident); !ok || arg.Name != "browserSessionStore" {
		t.Fatal("elevationStartControls must take browserSessionStore, the store behind the session manager")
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
	composed := elevationStartControls(store)
	if missing := composed.Missing(); len(missing) != 0 {
		t.Fatalf("the composition root misses %v", missing)
	}
	if !startRouteMounted(t, pool, composed) {
		t.Fatal("the composition root is complete and the start route is not mounted")
	}
	if missing := elevationStartControls(nil).Missing(); len(missing) != 1 || missing[0] != api.ElevationControlSessionEnds {
		t.Fatalf("without a browser session store: missing %v, want the session-end hooks", missing)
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
	}
}
