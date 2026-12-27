package adminmcp

// The surface ratchet (ADR-0064, CI test 4): every route of the administration
// surface is reached by a tool or listed in admin_mcp_not_exposed.txt with the
// reason. The reached routes come from the tools of the catalogue, never from a
// list written beside them.

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

//go:embed admin_mcp_not_exposed.txt
var notExposedFile string

type notExposed struct {
	route, category, reason string
	line                    int
}

// categories are the closed set of the file's second column.
var categories = []string{
	"no_contract_operation", "read_pending", "read_excluded", "plan_pending", "write_console", "console_only",
	"role_matrix", "sealed_credentials", "token_scopes", "secrets", "config_sections", "reidentification",
	"evidence_resolve", "personal_data_export", "export_destinations",
}

func parseNotExposed(t *testing.T) []notExposed {
	t.Helper()
	var listed []notExposed
	for i, line := range strings.Split(notExposedFile, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, " | ")
		if len(parts) != 3 {
			t.Fatalf("admin_mcp_not_exposed.txt:%d: want \"METHOD pattern | category | reason\", got %q", i+1, line)
		}
		listed = append(listed, notExposed{route: parts[0], category: parts[1], reason: parts[2], line: i + 1})
	}
	return listed
}

// realCatalogue is the catalogue a client lists: the real constructors, over the
// real read catalogue. No tool is run, so the dependencies are empty.
func realCatalogue(t *testing.T) *Tools {
	t.Helper()
	rig := newReadRig(t)
	var all []Tool
	all = append(all, rig.handRig.tools...)
	for _, tool := range rig.tools {
		all = append(all, tool)
	}
	all = append(all, BudgetTools(BudgetDeps{})...)
	all = append(all, OnboardTools(OnboardDeps{})...)
	all = append(all, AccessTools(AccessDeps{})...)
	all = append(all, SSOTools(SSODeps{})...)
	all = append(all, ConfigTools(ConfigDeps{})...)
	all = append(all, BrandingEmailTools(BrandingEmailDeps{})...)
	all = append(all, UserTools(UserDeps{})...)
	all = append(all, ProviderTools(ProviderDeps{})...)
	tools, err := NewTools(all...)
	if err != nil {
		t.Fatal(err)
	}
	return tools
}

// undecided answers the problems of a surface: a route that is reached and
// listed, and one that is neither.
func undecided(surface []string, reached map[string][]string, listed map[string]bool) []string {
	var problems []string
	for _, route := range surface {
		_, isReached := reached[route]
		switch {
		case isReached && listed[route]:
			problems = append(problems, route+" is reached by a tool and is also listed in admin_mcp_not_exposed.txt: remove the line")
		case !isReached && !listed[route]:
			problems = append(problems, route+" is on the administration surface, no tool reaches it, and admin_mcp_not_exposed.txt "+
				"gives no reason: add a tool that reaches it, or a line \""+route+" | category | reason\" that says why none does")
		}
	}
	return problems
}

func TestEveryAdministrationRouteIsReachedOrDecided(t *testing.T) {
	reached := realCatalogue(t).Reached()
	listed := map[string]bool{}
	for _, entry := range parseNotExposed(t) {
		listed[entry.route] = true
	}
	surface := adminaccess.AdministrationSurface()
	if len(surface) < 200 {
		t.Fatalf("the surface has %d routes: the ratchet checked nothing", len(surface))
	}
	for _, problem := range undecided(surface, reached, listed) {
		t.Error(problem)
	}
}

// A new admin route cannot land without a decision: with one more route on the
// surface and no tool and no line, the ratchet fails; a line or a tool answers it.
func TestANewAdminRouteFailsTheRatchetUntilItIsDecided(t *testing.T) {
	reached := realCatalogue(t).Reached()
	listed := map[string]bool{}
	for _, entry := range parseNotExposed(t) {
		listed[entry.route] = true
	}
	const route = "POST /api/v2/console/a_new_admin_route"
	surface := append(slices.Clone(adminaccess.AdministrationSurface()), route)
	problems := undecided(surface, reached, listed)
	if len(problems) != 1 || !strings.Contains(problems[0], route) {
		t.Fatalf("problems = %v", problems)
	}
	listed[route] = true
	if problems := undecided(surface, reached, listed); len(problems) != 0 {
		t.Fatalf("a listed route still fails: %v", problems)
	}
	delete(listed, route)
	reached[route] = []string{"plan_something"}
	if problems := undecided(surface, reached, listed); len(problems) != 0 {
		t.Fatalf("a reached route still fails: %v", problems)
	}
	// A route that is reached and listed fails too: the line is stale.
	listed[route] = true
	if problems := undecided(surface, reached, listed); len(problems) != 1 {
		t.Fatalf("a reached and listed route: %v", problems)
	}
}

func TestNoListedRouteIsStaleOrReached(t *testing.T) {
	reached := realCatalogue(t).Reached()
	surface := adminaccess.AdministrationSurface()
	seen := map[string]bool{}
	for _, entry := range parseNotExposed(t) {
		switch {
		case seen[entry.route]:
			t.Errorf("line %d: %s is listed twice", entry.line, entry.route)
		case !slices.Contains(surface, entry.route):
			t.Errorf("line %d: %s is not on the administration surface: remove the line", entry.line, entry.route)
		}
		seen[entry.route] = true
		if _, ok := reached[entry.route]; ok {
			t.Errorf("line %d: %s is reached by a tool: remove the line", entry.line, entry.route)
		}
	}
}

// What a tool reaches is a route of the surface, found in the tools themselves.
func TestReachedRoutesAreDerivedFromTheTools(t *testing.T) {
	tools := realCatalogue(t)
	reached := tools.Reached()
	catalogue := newReadRig(t).tools
	views := 0
	for _, tool := range catalogue {
		for _, name := range tool.Reaches {
			views++
			if got := reached[name]; !slices.Contains(got, tool.Name) {
				t.Errorf("%s is reached by %v, want %s among them", name, got, tool.Name)
			}
		}
	}
	if views < 16 {
		t.Fatalf("the read tools reach %d routes", views)
	}
	if !slices.Contains(reached[http.MethodGet+" "+ConsoleRoute], ToolCapabilities) {
		t.Errorf("capabilities reaches %v", reached)
	}
	for route := range reached {
		if !slices.Contains(adminaccess.AdministrationSurface(), route) {
			t.Errorf("%s is reached but is not on the administration surface", route)
		}
	}
	// A tool that names a route that is not METHOD /api/v2/... is refused.
	bad := testTool("bad", "admin:platform:read", func(context.Context, auth.User, json.RawMessage) (any, error) { return nil, nil })
	bad.Reaches = []string{"/api/v2/console/capabilities"}
	if _, err := NewTools(bad); err == nil {
		t.Error("a reached route without its method was accepted")
	}
}

func TestEveryReasonIsAboutItsOwnRoute(t *testing.T) {
	seenReason := map[string]string{}
	for _, entry := range parseNotExposed(t) {
		if !slices.Contains(categories, entry.category) {
			t.Errorf("line %d: %q is not a category", entry.line, entry.category)
		}
		if len(strings.Fields(entry.reason)) < 6 {
			t.Errorf("line %d: the reason of %s is too short to be one: %q", entry.line, entry.route, entry.reason)
		}
		if other, dup := seenReason[entry.reason]; dup {
			t.Errorf("line %d: %s has the same reason as %s: a reason is about one route", entry.line, entry.route, other)
		}
		seenReason[entry.reason] = entry.route
		if strings.Contains(entry.reason, " | ") || strings.ContainsAny(entry.reason, "\t") {
			t.Errorf("line %d: the reason holds a separator", entry.line)
		}
	}
	// Equal openings are a sign of a copied reason: no five-word opening may
	// open more than three routes.
	openings := map[string]int{}
	for _, entry := range parseNotExposed(t) {
		words := strings.Fields(entry.reason)
		if len(words) >= 5 {
			openings[strings.Join(words[:5], " ")]++
		}
	}
	for opening, n := range openings {
		if n > 3 {
			t.Errorf("%d reasons open with %q", n, opening)
		}
	}
}

// The categories that the sources of truth can prove are proved.
func TestCategoriesAreCheckedAgainstTheSources(t *testing.T) {
	operations := contractOperations(t)
	for _, entry := range parseNotExposed(t) {
		method, pattern, _ := strings.Cut(entry.route, " ")
		_, inContract := operations[method+" "+strings.TrimPrefix(pattern, "/api/v2")]
		switch entry.category {
		case "no_contract_operation":
			if inContract {
				t.Errorf("line %d: %s is in v2.yaml, so it is not \"no_contract_operation\"", entry.line, entry.route)
			}
		case "read_pending":
			if !inContract {
				t.Errorf("line %d: %s has no operation in v2.yaml: its category is no_contract_operation", entry.line, entry.route)
			}
			if method != http.MethodGet {
				t.Errorf("line %d: %s is not a read", entry.line, entry.route)
			}
		case "plan_pending", "write_console":
			if method == http.MethodGet {
				t.Errorf("line %d: %s is a read, not a change", entry.line, entry.route)
			}
		}
		// An entry marked console_only is never a plain console task of a
		// tool to come: it is console_only, a matrix edit or a minted token.
		for _, action := range adminaccess.ActionTable().Route(method, pattern) {
			if action.ConsoleOnly && !slices.Contains([]string{"console_only", "role_matrix", "token_scopes"}, entry.category) {
				t.Errorf("line %d: %s has a console_only entry but the category %q", entry.line, entry.route, entry.category)
			}
		}
	}
}

// contractOperations reads the operations of the API contract. The contract is
// only read here.
func contractOperations(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("../../../../api/openapi/v2.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	operations := map[string]bool{}
	for path, methods := range spec.Paths {
		for method := range methods {
			operations[strings.ToUpper(method)+" "+path] = true
		}
	}
	return operations
}
