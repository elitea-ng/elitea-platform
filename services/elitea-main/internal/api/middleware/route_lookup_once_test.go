package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/reqscope"
)

// countedRoutes is a chi.Routes that counts the lookups it is asked for.
type countedRoutes struct {
	inner chi.Routes
	finds atomic.Int64
}

func (c *countedRoutes) Routes() []chi.Route          { return c.inner.Routes() }
func (c *countedRoutes) Middlewares() chi.Middlewares { return c.inner.Middlewares() }
func (c *countedRoutes) Match(rctx *chi.Context, method, path string) bool {
	c.finds.Add(1)
	return c.inner.Match(rctx, method, path)
}
func (c *countedRoutes) Find(rctx *chi.Context, method, path string) string {
	c.finds.Add(1)
	return c.inner.Find(rctx, method, path)
}

// The system-application guard and the administration gates each looked the
// route up on their own; one request now asks the router once (#4849).
func TestRouteIsLookedUpOncePerRequestAcrossTheGates(t *testing.T) {
	mux := chi.NewRouter()
	mux.Get("/api/v2/p/{projectID}/applications/{applicationID}", func(http.ResponseWriter, *http.Request) {})
	router := &countedRoutes{inner: mux}
	checker := &systemChecker{}

	reached := false
	handler := reqscope.Middleware(
		middleware.RefuseSystemApplications(router, checker, admit)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			// The three administration gates that follow in the chain.
			for range 3 {
				middleware.AdminActionCandidates(router, r)
			}
			reached = true
		})))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v2/p/7/applications/9", nil))
	if !reached {
		t.Fatalf("the request did not reach the end of the chain: %d", rec.Code)
	}
	if got := router.finds.Load(); got != 1 {
		t.Fatalf("the router was asked %d times for one request, want 1", got)
	}
	if checker.asked != 1 {
		t.Fatalf("the system-application guard asked %d times, want 1 (its behaviour is unchanged)", checker.asked)
	}
}
