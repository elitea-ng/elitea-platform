package api

// ADR-0068, decision 5 and story 16: a number and an unknown GUID get the same
// answer on every route that takes the id of an object.
//
// The answer is the same in status, content type and body. A number is never a
// 400 of its own, never a 404 where an unknown GUID reads 403, and never an
// answer that tells a caller that numbers once worked. The walk is over the
// whole router, so a route added later is held to the rule without anyone
// editing this file: every path parameter whose name ends in an id is probed.

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// unknownGUID is well formed and names nothing.
const unknownGUID = "0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10"

// textIDs are the path names that end in an id and hold a text of their own form,
// not the GUID of an object.
var textIDs = map[string]bool{
	// The app makes the id of its device; the server checks its form first.
	"deviceID": true,
}

// isIDParam says that a path parameter holds the id of an object: every name that
// ends in id or uuid, except textIDs.
func isIDParam(name string) bool {
	lower := strings.ToLower(name)
	return (strings.HasSuffix(lower, "id") || name == "project") && !textIDs[name]
}

// notGUID are spellings that must read as an unknown GUID: an old number, zero,
// a negative number, text, the nil GUID, and a GUID in the wrong case.
var notGUID = []string{
	"7", "1", "0", "-1", "007", "9223372036854775807", "abc",
	"00000000-0000-0000-0000-000000000000",
	strings.ToUpper(unknownGUID),
	strings.ReplaceAll(unknownGUID, "-", ""),
}

// idRoute is one route that takes at least one id that became a GUID.
type idRoute struct {
	method, pattern string
	ids             []string // the parameter names to fill with the probe
}

func guidRoutesUnderTest(t *testing.T, router chi.Router) []idRoute {
	t.Helper()
	var routes []idRoute
	err := chi.Walk(router, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodConnect || method == http.MethodTrace {
			return nil
		}
		if strings.HasPrefix(pattern, "/api/v2/api/v2/") {
			return nil
		}
		var ids []string
		for _, param := range pathParameter.FindAllString(pattern, -1) {
			name := strings.Trim(param, "{}")
			if i := strings.IndexByte(name, ':'); i >= 0 {
				name = name[:i]
			}
			if isIDParam(name) {
				ids = append(ids, name)
			}
		}
		if len(ids) > 0 {
			routes = append(routes, idRoute{method: method, pattern: pattern, ids: ids})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking the router: %v", err)
	}
	return routes
}

// fill is the route's path with every id parameter set to value and every other
// parameter to "1".
func (route idRoute) fill(value string) string {
	path := pathParameter.ReplaceAllStringFunc(route.pattern, func(param string) string {
		name := strings.Trim(param, "{}")
		if i := strings.IndexByte(name, ':'); i >= 0 {
			name = name[:i]
		}
		if isIDParam(name) {
			return value
		}
		return "1"
	})
	path = strings.TrimSuffix(path, "/*")
	if path == "" {
		return "/"
	}
	return path
}

// probeAnswer is what the test compares.
type probeAnswer struct {
	status      int
	contentType string
	body        string
}

// serveGUIDProbe sends the request as a signed-in person with a personal access token
// (the one the gate fixtures accept) and returns the answer, with the probe's own
// text taken out of the body: an error that quotes the id it was given differs
// only in that quotation.
func serveGUIDProbe(router http.Handler, route idRoute, value string) probeAnswer {
	request := httptest.NewRequest(route.method, route.fill(value), strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer pat-gates")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	body := response.Body.String()
	for _, text := range []string{value, strings.ToLower(value), strings.ToUpper(value)} {
		if text != "" && text != "1" && text != "0" {
			body = strings.ReplaceAll(body, text, "<id>")
		}
	}
	return probeAnswer{status: response.Code, contentType: response.Header().Get("Content-Type"), body: body}
}

func TestEveryIDRouteAnswersANumberAsAnUnknownGUID(t *testing.T) {
	router := NewRouter(gatesRouterConfig(t))
	routes := guidRoutesUnderTest(t, router)
	const floor = 200
	if len(routes) < floor {
		t.Fatalf("only %d routes with an id parameter walked (floor %d): did the router lose a route group?", len(routes), floor)
	}

	// The walk must reach the surfaces whose ids moved: a project route, a chat,
	// an agent, a toolkit, a skill and the MCP address.
	wanted := map[string]bool{"projectID": false, "conversationID": false, "applicationID": false,
		"toolkitID": false, "skillID": false}
	for _, route := range routes {
		for _, name := range route.ids {
			if _, ok := wanted[name]; ok {
				wanted[name] = true
			}
		}
	}
	for name, seen := range wanted {
		if !seen {
			t.Errorf("no route with a {%s} parameter was walked", name)
		}
	}

	var failures []string
	for _, route := range routes {
		want := serveGUIDProbe(router, route, unknownGUID)
		for _, probe := range notGUID {
			got := serveGUIDProbe(router, route, probe)
			if got != want {
				failures = append(failures, route.method+" "+route.pattern+" with "+probe+": "+
					describeAnswer(got)+", an unknown GUID gets "+describeAnswer(want))
				break
			}
		}
	}
	sort.Strings(failures)
	if len(failures) > 0 {
		t.Fatalf("%d route(s) answered a number or other text differently from an unknown GUID:\n  %s\n\n"+
			"Read the id with objectids.Param (or take the generated Ref) and treat what does not parse as the "+
			"zero id, so it runs the same query an unknown GUID runs. Never answer 400 for the form of an id.",
			len(failures), strings.Join(failures, "\n  "))
	}
	t.Logf("%d routes with an id answered every probe as they answer an unknown GUID", len(routes))
}

func describeAnswer(a probeAnswer) string {
	body := a.body
	if len(body) > 80 {
		body = body[:80] + "…"
	}
	return http.StatusText(a.status) + " " + a.contentType + " " + body
}
