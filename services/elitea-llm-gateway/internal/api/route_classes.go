package api

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// routeClassesText is the gateway's one pinned route list
// (testdata/llm_route_classes.txt): the class of every mounted route. The
// labelled request metrics (ADR-0058 E1.10a) read the same file the route
// tests of this module and elitea-main read, so there is no second copy to
// drift: route_classes_test.go fails when a mounted route has no line.
//
//go:embed testdata/llm_route_classes.txt
var routeClassesText string

// routeClasses is routeClassesText parsed: "METHOD pattern" -> class.
var routeClasses = mustParseRouteClasses(routeClassesText)

func mustParseRouteClasses(text string) map[string]string {
	out := map[string]string{}
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || !slices.Contains(metrics.RouteClasses, fields[0]) {
			panic(fmt.Sprintf("llm_route_classes.txt:%d: want <class> <METHOD> <pattern> with a known class, got %q", n+1, line))
		}
		out[fields[1]+" "+fields[2]] = fields[0]
	}
	return out
}

// RouteClass is the class of a method and chi pattern: inference, metered
// or other; a pattern the list does not hold (an unmatched request) is
// other.
func RouteClass(method, pattern string) string {
	if c, ok := routeClasses[method+" "+pattern]; ok {
		return c
	}
	return metrics.Other
}
