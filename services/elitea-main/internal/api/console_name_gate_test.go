package api_test

// Gate 1 of the rename (epic 4671): the old name of the console is in no
// address. Every route of the composed router and every path of the API
// description is read; none has a segment that is the old group `admin` or the
// old mode value `administration`, and none starts with the old group. Parts of
// a longer word are not segments: `admin_scopes` and `administration_roles`
// name things that are stored and stay.
//
// The cases that are about text a person reads are gate 2
// (scripts/ci/check-console-words.mjs).

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/api/openapi"
)

// oldAddressSegments are the whole segments an address must not hold.
var oldAddressSegments = map[string]bool{"admin": true, "administration": true}

func holdsOldSegment(pattern string) bool {
	for _, segment := range strings.Split(pattern, "/") {
		if oldAddressSegments[segment] {
			return true
		}
	}
	return false
}

func TestNoRouteOfTheRouterHoldsTheOldName(t *testing.T) {
	var offenders []string
	for _, route := range drivenComposedSurface(t).composed.Routes {
		if holdsOldSegment(route.Pattern) {
			offenders = append(offenders, route.String())
		}
	}
	sort.Strings(offenders)
	if len(offenders) > 0 {
		t.Fatalf("%d routes still hold the old name:\n%s", len(offenders), strings.Join(offenders, "\n"))
	}
}

func TestNoPathOfTheAPIDescriptionHoldsTheOldName(t *testing.T) {
	spec, err := openapi3.NewLoader().LoadFromData(openapi.SpecYAML)
	if err != nil {
		t.Fatal(err)
	}
	var offenders []string
	for path := range spec.Paths.Map() {
		if holdsOldSegment(path) {
			offenders = append(offenders, path)
		}
	}
	sort.Strings(offenders)
	if len(offenders) > 0 {
		t.Fatalf("%d paths of v2.yaml still hold the old name:\n%s", len(offenders), strings.Join(offenders, "\n"))
	}
	if spec.Paths.Len() < 500 {
		t.Fatalf("read %d paths; the description holds far more", spec.Paths.Len())
	}
}

func TestTheNameGateFindsAPlantedOldName(t *testing.T) {
	for pattern, want := range map[string]bool{
		"/api/v2/admin/users":                       true, // Until 9.x
		"/api/v2/elitea_core/audit/administration":  true,
		"/api/v2/console/users/{mode}":              false,
		"/api/v2/projects/{projectID}/admin_scopes": false,
	} {
		if got := holdsOldSegment(pattern); got != want {
			t.Errorf("holdsOldSegment(%q) = %v, want %v", pattern, got, want)
		}
	}
}

// An old address of the console gets the answer of an address that never
// existed: the same status, no redirect. Each one is compared with a made-up
// neighbour of the same shape, because the answer of an unknown path depends on
// where it is (a page, an API path, a discovery document).
func TestAnOldAddressAnswersLikeOneThatNeverExisted(t *testing.T) {
	handler := drivenComposedSurface(t).composed.Handler
	send := func(method, path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(method, path, strings.NewReader("{}")))
		return recorder
	}
	for _, c := range []struct{ method, old, unknown string }{
		{http.MethodGet, "/admin", "/zz_none"},
		{http.MethodGet, "/admin/app/", "/zz_none/app/"},                                                                         // Until 9.x
		{http.MethodGet, "/admin/app/users", "/zz_none/app/users"},                                                               // Until 9.x
		{http.MethodGet, "/api/v2/admin", "/api/v2/zz_none"},                                                                     // Until 9.x
		{http.MethodGet, "/api/v2/admin/console", "/api/v2/zz_none/console"},                                                     // Until 9.x
		{http.MethodGet, "/api/v2/admin/access/tokens", "/api/v2/zz_none/access/tokens"},                                         // Until 9.x
		{http.MethodPost, "/api/v2/admin/auth_users/administration", "/api/v2/zz_none/auth_users/administration"},                // Until 9.x
		{http.MethodPost, "/mcp/admin", "/mcp/zz_none"},                                                                          // Until 9.x
		{http.MethodGet, "/.well-known/oauth-protected-resource/mcp/admin", "/.well-known/oauth-protected-resource/mcp/zz_none"}, // Until 9.x
	} {
		old, unknown := send(c.method, c.old), send(c.method, c.unknown)
		if old.Code != unknown.Code {
			t.Errorf("%s %s answers %d, an unknown address %d", c.method, c.old, old.Code, unknown.Code)
		}
		if old.Code < http.StatusBadRequest || old.Header().Get("Location") != "" {
			t.Errorf("%s %s answers %d with the location %q", c.method, c.old, old.Code, old.Header().Get("Location"))
		}
	}
}
