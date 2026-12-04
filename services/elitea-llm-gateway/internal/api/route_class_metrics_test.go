package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// TestRouteClassReadsThePinnedList: the class the request metrics label a
// request with (ADR-0058 E1.10a) is the class of the one pinned route list,
// for every line, and every mounted route has one. A route the gateway
// gains without a line fails TestEveryMountedRouteHasAClass and this test.
func TestRouteClassReadsThePinnedList(t *testing.T) {
	classes := readRouteClasses(t)
	if len(classes) != len(routeClasses) {
		t.Fatalf("the embedded list has %d routes, the file %d", len(routeClasses), len(classes))
	}
	for key, class := range classes {
		method, pattern, _ := strings.Cut(key, " ")
		if got := RouteClass(method, pattern); got != class {
			t.Errorf("RouteClass(%s) = %q, want %q", key, got, class)
		}
	}
	routes := testRouter().(chi.Routes)
	err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if _, ok := routeClasses[method+" "+route]; !ok {
			t.Errorf("mounted route %s %s has no class: it would be counted as other", method, route)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := RouteClass(http.MethodGet, "(unmatched)"); got != metrics.Other {
		t.Errorf("an unmatched request is class %q, want other", got)
	}
	if got := RouteClass(http.MethodDelete, "/llm/v1/chat/completions"); got != metrics.Other {
		t.Errorf("an unmounted method is class %q, want other", got)
	}
}
