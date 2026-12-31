// Package reqscope holds what one HTTP request has already looked up, so a
// later middleware of the SAME request does not look it up again.
//
// Per request, the authentication, the project gate, the permission gate of the
// route and the administration rules each used to read the same user row, the
// same project row, the same permissions, and each ran the router's route
// lookup again. The scope is a small map in the request's context:
//
//   - It is made for one request by Middleware and is dropped with it. There is
//     no state between requests, and nothing in it is ever shared by two.
//   - The facts that a write can change (a user's standing, a project's
//     membership, permissions) are kept only for a read-only request (GET, HEAD,
//     OPTIONS) and only for MaxAge, so a long-lived request (an event stream
//     that checks again every minute) reads the database again, and a request
//     that changes a fact never reads it back from the scope.
//   - A fact that cannot change within a request (which route the path
//     matches) is kept for the request's whole life.
//   - A context without a scope (a test, a background job, a gRPC call) gets
//     the old behaviour: every lookup is made.
package reqscope

import (
	"context"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

// MaxAge is how long a fact of the first kind may be reused. A request's
// middleware chain runs in milliseconds; a second is far above that and far
// below the life of a stream.
const MaxAge = time.Second

type scopeKey struct{}

// Scope is the lookups of one request.
type Scope struct {
	mu       sync.Mutex
	readOnly bool
	now      func() time.Time
	fresh    map[any]freshEntry
	stable   map[any]any
}

type freshEntry struct {
	value any
	at    time.Time
}

// Middleware gives each request its own, empty Scope.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(With(r.Context(), r.Method)))
	})
}

// With returns ctx carrying a new Scope for a request made with method.
func With(ctx context.Context, method string) context.Context {
	scope := &Scope{readOnly: safeMethod(method), now: time.Now}
	return context.WithValue(ctx, scopeKey{}, scope)
}

func safeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// From returns the Scope of ctx, or nil.
func From(ctx context.Context) *Scope {
	scope, _ := ctx.Value(scopeKey{}).(*Scope)
	return scope
}

// Fresh returns a fact stored with PutFresh not longer than MaxAge ago. It
// answers false for a nil Scope and for a request that is not read-only.
func (s *Scope) Fresh(key any) (any, bool) {
	if s == nil || !s.readOnly {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.fresh[key]
	if !ok || s.now().Sub(entry.at) > MaxAge {
		return nil, false
	}
	return entry.value, true
}

// PutFresh stores a fact for MaxAge. It stores nothing for a nil Scope and for
// a request that is not read-only. Store only an answer that succeeded: a
// failure is asked again.
func (s *Scope) PutFresh(key, value any) {
	if s == nil || !s.readOnly {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fresh == nil {
		s.fresh = make(map[any]freshEntry)
	}
	s.fresh[key] = freshEntry{value: value, at: s.now()}
}

// Stable returns a fact stored with PutStable.
func (s *Scope) Stable(key any) (any, bool) {
	if s == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.stable[key]
	return value, ok
}

// PutStable stores a fact that cannot change during the request.
func (s *Scope) PutStable(key, value any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stable == nil {
		s.stable = make(map[any]any)
	}
	s.stable[key] = value
}

// routeLookup is one answered route lookup.
type routeLookup struct {
	routes       chi.Routes
	method, path string
}

type routeAnswer struct {
	pattern string
	rctx    *chi.Context
}

// FindRoute answers which route of routes the request reaches: the pattern
// ("" when none) and the routing context of the lookup, which carries the
// path parameters. The first call of a request asks the router; later calls
// with the same router, method and path return that answer, so a request makes
// one lookup however many gates ask. The context returned is shared: read it,
// never change it.
func FindRoute(routes chi.Routes, r *http.Request) (string, *chi.Context) {
	path := r.URL.RawPath
	if path == "" {
		path = r.URL.Path
	}
	scope := From(r.Context())
	var key routeLookup
	cacheable := scope != nil && routes != nil && reflect.TypeOf(routes).Comparable()
	if cacheable {
		key = routeLookup{routes: routes, method: r.Method, path: path}
		if answer, ok := scope.Stable(key); ok {
			found := answer.(routeAnswer)
			return found.pattern, found.rctx
		}
	}
	rctx := chi.NewRouteContext()
	pattern := routes.Find(rctx, r.Method, path)
	if cacheable {
		scope.PutStable(key, routeAnswer{pattern: pattern, rctx: rctx})
	}
	return pattern, rctx
}

// activeUser is the fact "this user was read as not suspended".
type activeUser struct{ id string }

// MarkUserActive records that this request has just read the user as an
// active account (the principal validator did, with its own query). The
// permission resolver then does not read the same row a second time.
func MarkUserActive(ctx context.Context, userID string) {
	From(ctx).PutFresh(activeUser{id: userID}, true)
}

// UserKnownActive reports whether this request read the user as active, at
// most MaxAge ago, in a read-only request.
func UserKnownActive(ctx context.Context, userID string) bool {
	_, ok := From(ctx).Fresh(activeUser{id: userID})
	return ok
}
