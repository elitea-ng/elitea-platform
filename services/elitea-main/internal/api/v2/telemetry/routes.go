package telemetry

import (
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/go-chi/chi/v5"
)

// A report carries routes in two places, and they are checked differently
// (coordinator decision on E9.1b, recorded in the PR):
//
//   - A `request` breadcrumb names an API call, so its route must be one of
//     Main's own route templates: the router's table (RouteTable), where a
//     parameter is written `:name` or `{name}` alike.
//   - The report's `route` and a `navigation` breadcrumb name a page of the
//     web application. The server holds no table of those (ADR gap: the SPA's
//     routes are compiled into the client), so a shape check stands in for
//     it: TemplateShaped.
//
// A value that fails is dropped and counted; it is never cut or rewritten.

// maxRouteBytes is the bound of a route.
const maxRouteBytes = 256

var (
	literalSegment = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	paramSegment   = regexp.MustCompile(`^(?::[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\})$`)
	uuidSegment    = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)
	digitsSegment  = regexp.MustCompile(`^[0-9]+$`)
	hexSegment     = regexp.MustCompile(`^[0-9A-Fa-f]{16,}$`)
)

// opaqueSegmentLength is the length from which a literal segment that mixes
// letters and digits reads as an identifier or a token, not a path word.
const opaqueSegmentLength = 20

// idLike reports whether a literal segment looks like a value rather than a
// path word: a UUID, digits only, 16 or more hex characters, or a long run
// that mixes letters and digits.
func idLike(segment string) bool {
	switch {
	case uuidSegment.MatchString(segment), digitsSegment.MatchString(segment), hexSegment.MatchString(segment):
		return true
	case len(segment) >= opaqueSegmentLength && hasLetter.MatchString(segment) && hasDigit.MatchString(segment):
		return true
	}
	return false
}

// segments splits a template-shaped route into its segments; ok is false
// when the route is not template-shaped. "/" has no segment; one trailing
// slash is allowed.
func segments(route string) ([]string, bool) {
	if route == "" || len(route) > maxRouteBytes || route[0] != '/' {
		return nil, false
	}
	if route == "/" {
		return nil, true
	}
	parts := strings.Split(strings.TrimSuffix(route[1:], "/"), "/")
	for _, part := range parts {
		switch {
		case paramSegment.MatchString(part):
		case literalSegment.MatchString(part) && !idLike(part):
		default:
			return nil, false
		}
	}
	return parts, true
}

// TemplateShaped reports whether route reads as a route template: a path
// from the root of at most 256 bytes whose every segment is a parameter
// (`:name` or `{name}`) or a path word, with no query, fragment, origin,
// empty segment or value-like segment (a UUID, digits only, 16 or more hex
// characters, a long letters-and-digits run).
func TemplateShaped(route string) bool {
	_, ok := segments(route)
	return ok
}

// templateKey is a route's comparison key: every parameter segment becomes
// "{}" and a trailing slash is dropped.
func templateKey(parts []string) string {
	key := make([]string, len(parts))
	for i, part := range parts {
		if paramSegment.MatchString(part) {
			key[i] = "{}"
			continue
		}
		key[i] = part
	}
	return "/" + strings.Join(key, "/")
}

// chiKey is the comparison key of a chi pattern, or "" for a pattern that
// a client route can never name (a wildcard, a regexp parameter, a segment
// that mixes a parameter and text).
func chiKey(pattern string) string {
	if pattern == "" || pattern[0] != '/' {
		return ""
	}
	if pattern == "/" {
		return "/"
	}
	parts := strings.Split(strings.TrimSuffix(pattern[1:], "/"), "/")
	key := make([]string, len(parts))
	for i, part := range parts {
		switch {
		case strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") && !strings.ContainsAny(part[1:len(part)-1], "{}:"):
			key[i] = "{}"
		case literalSegment.MatchString(part):
			key[i] = part
		default:
			return ""
		}
	}
	return "/" + strings.Join(key, "/")
}

// RouteTable is Main's route templates, read from the composed router the
// first time a report needs them (chi.Walk), so the table is the router's
// own and cannot drift from it.
type RouteTable struct {
	source atomic.Pointer[chi.Routes]
	once   sync.Once
	keys   map[string]bool
	// static is a table built from a list (tests), not from a router.
	static bool
}

// NewRouteTable answers an empty table; Bind gives it the router.
func NewRouteTable() *RouteTable { return &RouteTable{} }

// NewStaticRouteTable answers a table of the given chi patterns. Tests only.
func NewStaticRouteTable(patterns ...string) *RouteTable {
	t := &RouteTable{static: true}
	t.once.Do(func() { t.keys = keysOf(patterns) })
	return t
}

// Bind gives the table the composed router. It is called once, after every
// route is mounted and before the router serves.
func (t *RouteTable) Bind(routes chi.Routes) {
	if t == nil || routes == nil {
		return
	}
	t.source.Store(&routes)
}

func keysOf(patterns []string) map[string]bool {
	keys := map[string]bool{}
	for _, pattern := range patterns {
		if key := chiKey(pattern); key != "" {
			keys[key] = true
		}
	}
	return keys
}

func (t *RouteTable) load() {
	t.once.Do(func() {
		source := t.source.Load()
		if source == nil {
			t.keys = map[string]bool{}
			return
		}
		var patterns []string
		_ = chi.Walk(*source, func(_ string, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			patterns = append(patterns, route)
			return nil
		})
		t.keys = keysOf(patterns)
	})
}

// Has reports whether route is template-shaped and names one of the table's
// routes. A table with no router has no route.
func (t *RouteTable) Has(route string) bool {
	if t == nil {
		return false
	}
	parts, ok := segments(route)
	if !ok {
		return false
	}
	if !t.static && t.source.Load() == nil {
		// Not bound yet: answer no without caching an empty table.
		return false
	}
	t.load()
	return t.keys[templateKey(parts)]
}
