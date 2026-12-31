package reqscope

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func scopeAt(method string, clock *time.Time) (context.Context, *Scope) {
	ctx := With(context.Background(), method)
	scope := From(ctx)
	scope.now = func() time.Time { return *clock }
	return ctx, scope
}

func TestFreshFactsLiveOneSecondInAReadOnlyRequest(t *testing.T) {
	now := time.Unix(1000, 0)
	_, scope := scopeAt(http.MethodGet, &now)
	scope.PutFresh("k", 1)
	if v, ok := scope.Fresh("k"); !ok || v != 1 {
		t.Fatalf("a fresh fact was not returned: %v %v", v, ok)
	}
	now = now.Add(MaxAge)
	if _, ok := scope.Fresh("k"); !ok {
		t.Fatal("a fact exactly MaxAge old is still fresh")
	}
	now = now.Add(time.Millisecond)
	if _, ok := scope.Fresh("k"); ok {
		t.Fatal("a fact older than MaxAge was reused: a long request (a stream) would never read again")
	}
}

func TestFreshFactsAreNeverKeptForAWrite(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		_, scope := scopeAt(method, &now)
		scope.PutFresh("k", 1)
		if _, ok := scope.Fresh("k"); ok {
			t.Errorf("%s: a write request reused a read", method)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		_, scope := scopeAt(method, &now)
		scope.PutFresh("k", 1)
		if _, ok := scope.Fresh("k"); !ok {
			t.Errorf("%s: a read-only request kept nothing", method)
		}
	}
}

func TestNoScopeMeansNoReuse(t *testing.T) {
	ctx := context.Background()
	if From(ctx) != nil {
		t.Fatal("a bare context has a scope")
	}
	var scope *Scope
	scope.PutFresh("k", 1)
	scope.PutStable("k", 1)
	if _, ok := scope.Fresh("k"); ok {
		t.Fatal("a nil scope returned a fact")
	}
	if _, ok := scope.Stable("k"); ok {
		t.Fatal("a nil scope returned a fact")
	}
	MarkUserActive(ctx, "u")
	if UserKnownActive(ctx, "u") {
		t.Fatal("a context without a scope knows a user")
	}
}

func TestEachRequestGetsItsOwnScope(t *testing.T) {
	var seen []*Scope
	handler := Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		scope := From(r.Context())
		scope.PutFresh("k", 1)
		seen = append(seen, scope)
	}))
	for range 2 {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}
	if len(seen) != 2 || seen[0] == seen[1] {
		t.Fatal("two requests shared one scope")
	}
	if _, ok := seen[1].Fresh("k"); !ok {
		t.Fatal("the second scope lost its own fact")
	}
}

func TestUserKnownActiveIsPerUser(t *testing.T) {
	now := time.Unix(1000, 0)
	ctx, _ := scopeAt(http.MethodGet, &now)
	MarkUserActive(ctx, "a")
	if !UserKnownActive(ctx, "a") || UserKnownActive(ctx, "b") {
		t.Fatal("the active-user fact must name exactly the user that was read")
	}
}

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

func TestFindRouteAsksTheRouterOncePerRequest(t *testing.T) {
	mux := chi.NewRouter()
	mux.Get("/api/v2/projects/{projectID}/things", func(http.ResponseWriter, *http.Request) {})
	router := &countedRoutes{inner: mux}

	request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/7/things", nil)
	request = request.WithContext(With(request.Context(), request.Method))
	for range 5 {
		pattern, rctx := FindRoute(router, request)
		if pattern != "/api/v2/projects/{projectID}/things" || rctx.URLParam("projectID") != "7" {
			t.Fatalf("pattern %q, projectID %q", pattern, rctx.URLParam("projectID"))
		}
	}
	if got := router.finds.Load(); got != 1 {
		t.Fatalf("the router was asked %d times for one request, want 1", got)
	}

	// Another request asks again, and a no-scope context asks every time.
	other := httptest.NewRequest(http.MethodGet, "/api/v2/projects/8/things", nil)
	other = other.WithContext(With(other.Context(), other.Method))
	if _, rctx := FindRoute(router, other); rctx.URLParam("projectID") != "8" {
		t.Fatal("a second request got the first request's route parameters")
	}
	bare := httptest.NewRequest(http.MethodGet, "/api/v2/projects/9/things", nil)
	router.finds.Store(0)
	FindRoute(router, bare)
	FindRoute(router, bare)
	if got := router.finds.Load(); got != 2 {
		t.Fatalf("without a scope the router was asked %d times, want 2", got)
	}
}

func TestFindRouteKeepsAMissAndTellsMethodsApart(t *testing.T) {
	mux := chi.NewRouter()
	mux.Get("/a", func(http.ResponseWriter, *http.Request) {})
	router := &countedRoutes{inner: mux}
	ctx := With(context.Background(), http.MethodGet)

	miss := httptest.NewRequest(http.MethodGet, "/nothing", nil).WithContext(ctx)
	for range 3 {
		if pattern, _ := FindRoute(router, miss); pattern != "" {
			t.Fatalf("pattern %q for a path no route has", pattern)
		}
	}
	if got := router.finds.Load(); got != 1 {
		t.Fatalf("a miss was looked up %d times, want 1", got)
	}
	post := httptest.NewRequest(http.MethodPost, "/a", nil).WithContext(ctx)
	get := httptest.NewRequest(http.MethodGet, "/a", nil).WithContext(ctx)
	if pattern, _ := FindRoute(router, post); pattern != "" {
		t.Fatalf("POST /a matched %q", pattern)
	}
	if pattern, _ := FindRoute(router, get); pattern != "/a" {
		t.Fatalf("GET /a = %q", pattern)
	}
}
