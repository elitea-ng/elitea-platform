package api

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// mountedRoutes walks the real router: "METHOD pattern" -> true.
func mountedRoutes(t *testing.T) map[string]bool {
	t.Helper()
	routes, ok := testRouter().(chi.Routes)
	if !ok {
		t.Fatalf("NewRouter returned %T, which chi.Walk cannot walk", testRouter())
	}
	mounted := map[string]bool{}
	walk := func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		mounted[method+" "+route] = true
		return nil
	}
	if err := chi.Walk(routes, walk); err != nil {
		t.Fatalf("chi.Walk: %v", err)
	}
	if len(mounted) == 0 {
		t.Fatal("chi.Walk found no routes; the test measures nothing")
	}
	return mounted
}

// TestEveryRouteIsInspectedOrDocumentedUninspected walks the real router: a
// route in neither list (a new route nobody classified) or in both fails,
// and so does a listed route the router does not mount (ADR-0058 decision
// 3, issue 2354).
func TestEveryRouteIsInspectedOrDocumentedUninspected(t *testing.T) {
	mounted := mountedRoutes(t)
	listed := map[string]int{}
	for _, r := range InspectedRoutes {
		listed[r.Method+" "+r.Pattern]++
		if r.Reason != "" {
			t.Errorf("%s %s is inspected and has a reason; a reason belongs to an uninspected route", r.Method, r.Pattern)
		}
	}
	for _, r := range UninspectedRoutes {
		listed[r.Method+" "+r.Pattern]++
		if r.Reason == "" {
			t.Errorf("%s %s is not inspected and has no reason for the documentation", r.Method, r.Pattern)
		}
	}
	var missing, extra, twice []string
	for route := range mounted {
		switch listed[route] {
		case 0:
			missing = append(missing, route)
		case 1:
		default:
			twice = append(twice, route)
		}
	}
	for route := range listed {
		if !mounted[route] {
			extra = append(extra, route)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	sort.Strings(twice)
	for _, r := range missing {
		t.Errorf("%s is mounted and is in neither InspectedRoutes nor UninspectedRoutes (inspection_coverage.go); add it, with a reason when the guardrails do not inspect it, and add the reason to content-controls.mdx", r)
	}
	for _, r := range twice {
		t.Errorf("%s is listed more than once in inspection_coverage.go", r)
	}
	for _, r := range extra {
		t.Errorf("%s is listed in inspection_coverage.go but the router does not mount it", r)
	}
	if len(UninspectedParts) == 0 {
		t.Error("UninspectedParts is empty: image and file blocks are not inspected and must be stated")
	}
}

// TestGatewayRoutesMatchTheRouter: the route list elitea-main accepts in
// signal.api (guardrailoutcome.GatewayRoutes) is exactly the patterns of
// the real router, so a gateway refusal signal never names a route Main
// drops, and a new route cannot be left out (ADR-0058 decision 7).
func TestGatewayRoutesMatchTheRouter(t *testing.T) {
	patterns := map[string]bool{}
	for route := range mountedRoutes(t) {
		_, pattern, _ := strings.Cut(route, " ")
		patterns[pattern] = true
	}
	want := guardrailoutcome.GatewayRoutes()
	for p := range patterns {
		if !slices.Contains(want, p) {
			t.Errorf("the router mounts %s and guardrailoutcome.GatewayRoutes does not list it; add it", p)
		}
	}
	for _, p := range want {
		if !patterns[p] {
			t.Errorf("guardrailoutcome.GatewayRoutes lists %s and the router does not mount it; remove it", p)
		}
	}
}

var updateCoverage = flag.Bool("update", false, "rewrite testdata/inspection_coverage.json")

const coverageFile = "testdata/inspection_coverage.json"

// TestCoverageFile holds testdata/inspection_coverage.json, which the docs
// test reads, equal to the lists of inspection_coverage.go.
func TestCoverageFile(t *testing.T) {
	doc := struct {
		Inspected         []CoverageRoute `json:"inspected_routes"`
		UninspectedRoutes []CoverageRoute `json:"uninspected_routes"`
		UninspectedParts  []CoveragePart  `json:"uninspected_parts"`
	}{InspectedRoutes, UninspectedRoutes, UninspectedParts}
	// A reason is a cell of a Markdown table on the docs page.
	for _, r := range UninspectedRoutes {
		if r.Reason == "" || strings.ContainsAny(r.Reason, "|\n") {
			t.Errorf("%s %s: a reason must be one line with no \"|\": %q", r.Method, r.Pattern, r.Reason)
		}
	}
	for _, p := range UninspectedParts {
		if strings.ContainsAny(p.Part+p.Reason, "|\n") {
			t.Errorf("part %q: no \"|\" or line break", p.Part)
		}
	}
	want, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateCoverage {
		if err := os.WriteFile(coverageFile, want, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(coverageFile)
	if err != nil {
		t.Fatalf("%v: run go test ./internal/api/ -run TestCoverageFile -update", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is stale: run go test ./internal/api/ -run TestCoverageFile -update", coverageFile)
	}
}
