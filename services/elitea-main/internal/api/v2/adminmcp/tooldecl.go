package adminmcp

// The declaration of a write tool (ADR-0064 decision 3, "Keeping in step with
// the contract, and CI", tests 1 to 3 and 6). Every plan tool declares, in one
// value, the action-table entries its steps can reach and the confirmation each
// of them asks for. Three things follow from that value, and nothing else is
// written beside it:
//
//   - the routes the tool reaches (Reaches), which the surface ratchet reads;
//   - the contract operations it names (Operations), which test 1 checks
//     against v2.yaml;
//   - the steps it plans (Spec): a tool cannot build a step on an entry it did
//     not declare, and the step's access rule comes from the declaration, so
//     the tool never writes `GrantsAccess` of its own.
//
// CheckDeclarations is the whole of test 2. A declaration is checked against
// the action table, so a table that changes under a tool (a new entry on a
// route the tool calls, a danger that rises, an entry that becomes console
// only) fails the test until the declaration says so.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

// EntryDecl declares one action-table entry that a tool can put in a plan.
type EntryDecl struct {
	// Method, Pattern and Name are the entry's key in the action table; Name is
	// "" on a route with one action.
	Method, Pattern, Name string
	// GrantsAccess says that a step on this entry grants a person access (an
	// invite, a project role, a member) or adds an outside endpoint (a toolkit,
	// an MCP server, an SMTP host, a provider) or approves a connector request.
	// Such a plan is confirmed on the plan page of Main whatever its danger
	// (ADR-0064 section 5, "Confirmation"). No table data says it, so it is
	// declared, and the declaration is the one place a step reads it from.
	GrantsAccess bool
	// Confirmation is the level a plan of this entry alone asks for: the entry's
	// danger, raised by GrantsAccess. Test 2 recomputes it.
	Confirmation plans.Level
	// ConsoleOnly repeats the entry's mark, so a reader of the declaration sees
	// that a step is applied in the console only.
	ConsoleOnly bool
	// NoOperation is the reason the route has no operation in v2.yaml, "" when it
	// has one. Test 1 checks the claim both ways: an operation that the contract
	// has must not be excused, and one it lacks must be.
	NoOperation string
}

// Key is the entry's key in the action table.
func (e EntryDecl) Key() string {
	return plans.EntryRef{Method: e.Method, Pattern: e.Pattern, Name: e.Name}.Key()
}

// WriteDecl declares a plan tool.
type WriteDecl struct {
	// Tool is the tool's name.
	Tool string
	// Entries are the entries the tool's steps can be.
	Entries []EntryDecl
}

// Reaches is the routes of the tool, as the surface ratchet writes them:
// "METHOD pattern", once each.
func (d WriteDecl) Reaches() []string {
	var routes []string
	for _, entry := range d.Entries {
		route := entry.Method + " " + entry.Pattern
		if !slices.Contains(routes, route) {
			routes = append(routes, route)
		}
	}
	slices.Sort(routes)
	return routes
}

// Operations is the contract operations the tool names: the routes without the
// /api/v2 prefix, as v2.yaml writes its paths, but not the routes whose entry
// says that the contract has no operation for them (NoOperation).
func (d WriteDecl) Operations() []string {
	var operations []string
	for _, route := range d.Reaches() {
		method, pattern, _ := strings.Cut(route, " ")
		if slices.ContainsFunc(d.Entries, func(e EntryDecl) bool {
			return e.Method == method && e.Pattern == pattern && e.NoOperation != ""
		}) {
			continue
		}
		operations = append(operations, method+" "+strings.TrimPrefix(pattern, "/api/v2"))
	}
	return operations
}

// Unspecified is the routes the declaration excuses from the contract.
func (d WriteDecl) Unspecified() []EntryDecl {
	var entries []EntryDecl
	for _, entry := range d.Entries {
		if entry.NoOperation != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

// Entry finds a declared entry.
func (d WriteDecl) Entry(method, pattern, name string) (EntryDecl, bool) {
	for _, entry := range d.Entries {
		if entry.Method == method && entry.Pattern == pattern && entry.Name == name {
			return entry, true
		}
	}
	return EntryDecl{}, false
}

// Spec builds a step of a plan on a declared entry. An entry that the tool did
// not declare, or that the action table does not have, is an error: a tool
// cannot plan what its declaration does not say.
func (d WriteDecl) Spec(kind string, entry EntryDecl, params json.RawMessage, summary string) (plans.StepSpec, error) {
	declared, ok := d.Entry(entry.Method, entry.Pattern, entry.Name)
	if !ok {
		return plans.StepSpec{}, fmt.Errorf("%s: the tool does not declare %s", d.Tool, entry.Key())
	}
	row, ok := adminaccess.ActionTable().Lookup(declared.Method, declared.Pattern, declared.Name)
	if !ok {
		return plans.StepSpec{}, fmt.Errorf("%s: %s is not in the action table", d.Tool, declared.Key())
	}
	return plans.StepSpec{
		Kind: kind, Entries: []adminaccess.Action{row}, Params: params, Summary: summary, GrantsAccess: declared.GrantsAccess,
	}, nil
}

// The entries of the declarations are the entries the assistant's gate admits
// as plan steps (adminaccess.Plannable).
func init() {
	for _, decl := range WriteDecls() {
		for _, entry := range decl.Entries {
			adminaccess.RegisterPlannable(adminaccess.Action{Method: entry.Method, Pattern: entry.Pattern})
		}
	}
}

// WriteDecls are the declarations of the plan tools of this build. A tool of the
// catalogue that makes plans is listed here (NewTools refuses one that is not),
// and tests 2, 3 and 6 run over this list.
func WriteDecls() []WriteDecl {
	return []WriteDecl{SetBudgetDecl, OnboardTeamDecl, ToolkitAccessDecl, AddLLMProviderDecl, SSOSetupDecl, ConfigSectionDecl, BrandingEmailDecl, UserLifecycleDecl}
}

// CheckDeclarations is test 2, "confirmation coverage". It answers the problems
// of the declarations against a table, none when they hold:
//
//   - every declared entry is in the table, and declared once;
//   - every entry of every route a tool calls is declared: the tool reaches the
//     whole route, so an entry that joins it later is reachable at once and the
//     tool must say what it asks for;
//   - the declared level is the level plans.LevelFor computes from the entry's
//     danger, its console only mark and the declared access rule;
//   - the declared console only mark is the entry's.
func CheckDeclarations(decls []WriteDecl, table adminaccess.Actions) []string {
	var problems []string
	seen := map[string]string{}
	for _, decl := range decls {
		if decl.Tool == "" || len(decl.Entries) == 0 {
			problems = append(problems, fmt.Sprintf("a declaration names no tool or no entries: %+v", decl))
			continue
		}
		if other, twice := seen[decl.Tool]; twice {
			problems = append(problems, fmt.Sprintf("%s is declared twice (%s)", decl.Tool, other))
		}
		seen[decl.Tool] = decl.Tool
		declared := map[string]bool{}
		for _, entry := range decl.Entries {
			if declared[entry.Key()] {
				problems = append(problems, fmt.Sprintf("%s declares %s twice", decl.Tool, entry.Key()))
			}
			declared[entry.Key()] = true
			if !mutatingMethod(entry.Method) {
				problems = append(problems, fmt.Sprintf("%s declares %s, which changes nothing: a plan step is a change", decl.Tool, entry.Key()))
			}
			row, ok := table.Lookup(entry.Method, entry.Pattern, entry.Name)
			if !ok {
				problems = append(problems, fmt.Sprintf("%s declares %s, which is not in the action table", decl.Tool, entry.Key()))
				continue
			}
			want, consoleOnly := plans.LevelFor(plans.StepSpec{Entries: []adminaccess.Action{row}, GrantsAccess: entry.GrantsAccess})
			if entry.Confirmation != want {
				problems = append(problems, fmt.Sprintf("%s declares %s as %q, and the action table makes it %q (danger %q, access %t)",
					decl.Tool, entry.Key(), entry.Confirmation, want, row.Danger, entry.GrantsAccess))
			}
			if entry.ConsoleOnly != consoleOnly {
				problems = append(problems, fmt.Sprintf("%s declares %s with console_only %t, and the action table says %t",
					decl.Tool, entry.Key(), entry.ConsoleOnly, consoleOnly))
			}
		}
		for _, route := range decl.Reaches() {
			method, pattern, _ := strings.Cut(route, " ")
			for _, row := range table.Route(method, pattern) {
				if !declared[row.Key()] {
					problems = append(problems, fmt.Sprintf("%s reaches %s, and the action table has %s on that route that it does not declare",
						decl.Tool, route, row.Key()))
				}
			}
		}
	}
	return problems
}

// mutatingMethod is true for the methods a plan step may have.
func mutatingMethod(method string) bool {
	return method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete
}
