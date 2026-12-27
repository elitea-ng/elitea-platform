package adminmcp

// Tests 1 and 2 of ADR-0064 decision 3 for the write tools: the contract
// reference of every operation a tool names (test 1), and the confirmation
// coverage of every declared entry (test 2). Both run over WriteDecls(), so a
// tool that is added is checked without a line here.
//
// Test 2 is proved to fail: each case below breaks one thing that the check
// guards, on a copy of the action table or of a declaration, and the check must
// say so.

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

// Test 1: every operation a write tool names exists in v2.yaml and is on the
// administration surface. A route that the contract has no operation for says
// so in its declaration, and the claim is checked both ways: an excuse for an
// operation that exists, and a missing excuse, both fail.
func TestEveryOperationAWriteToolNamesIsInTheContractAndOnTheSurface(t *testing.T) {
	for _, problem := range checkContractReference(WriteDecls(), contractOperations(t), adminaccess.AdministrationSurface()) {
		t.Error(problem)
	}
	if len(WriteDecls()) == 0 {
		t.Fatal("no write tool: the check ran over nothing")
	}
}

func checkContractReference(decls []WriteDecl, operations map[string]bool, surface []string) []string {
	var problems []string
	for _, decl := range decls {
		for _, operation := range decl.Operations() {
			if !operations[operation] {
				problems = append(problems, decl.Tool+" names "+operation+", which is not an operation of v2.yaml, "+
					"and its declaration does not say so (NoOperation)")
			}
		}
		for _, entry := range decl.Unspecified() {
			if operations[entry.Method+" "+strings.TrimPrefix(entry.Pattern, "/api/v2")] {
				problems = append(problems, decl.Tool+" excuses "+entry.Key()+" from the contract, and v2.yaml has an operation for it")
			}
		}
		for _, route := range decl.Reaches() {
			if !slices.Contains(surface, route) {
				problems = append(problems, decl.Tool+" reaches "+route+", which is not on the administration surface")
			}
		}
	}
	return problems
}

// Test 1 fails when a declaration and the contract disagree.
func TestTheContractReferenceCheckFailsOnEveryDisagreement(t *testing.T) {
	operations := contractOperations(t)
	surface := adminaccess.AdministrationSurface()
	// A tool that names an operation the contract has, with the excuse.
	var present string
	for operation := range operations {
		if method, path, _ := strings.Cut(operation, " "); method == http.MethodPut && strings.HasPrefix(path, "/console/") &&
			slices.Contains(surface, method+" /api/v2"+path) {
			present = operation
			break
		}
	}
	if present == "" {
		t.Fatal("no PUT operation of the surface in the contract to test with")
	}
	method, path, _ := strings.Cut(present, " ")
	excused := WriteDecl{Tool: "plan_x", Entries: []EntryDecl{{Method: method, Pattern: "/api/v2" + path, NoOperation: "wrongly excused"}}}
	if got := checkContractReference([]WriteDecl{excused}, operations, surface); len(got) != 1 || !strings.Contains(got[0], "excuses") {
		t.Errorf("an excuse for an operation that exists: %v", got)
	}
	// An operation the contract lacks and the declaration does not excuse.
	missing := WriteDecl{Tool: "plan_x", Entries: []EntryDecl{{Method: http.MethodPut, Pattern: projectBudgetRoute}}}
	if got := checkContractReference([]WriteDecl{missing}, operations, surface); len(got) != 1 || !strings.Contains(got[0], "not an operation") {
		t.Errorf("an operation the contract lacks: %v", got)
	}
	// A route that is not on the surface.
	off := WriteDecl{Tool: "plan_x", Entries: []EntryDecl{{Method: http.MethodPut, Pattern: "/api/v2/nowhere", NoOperation: "none"}}}
	if got := checkContractReference([]WriteDecl{off}, operations, surface); len(got) != 1 || !strings.Contains(got[0], "administration surface") {
		t.Errorf("a route off the surface: %v", got)
	}
}

// Test 2, on the real action table.
func TestEveryDeclaredToolIsConfirmedAsTheActionTableSays(t *testing.T) {
	if len(WriteDecls()) == 0 {
		t.Fatal("no declaration: the check ran over nothing")
	}
	for _, problem := range CheckDeclarations(WriteDecls(), adminaccess.ActionTable()) {
		t.Error(problem)
	}
}

// Every plan tool of the catalogue has a declaration and every declaration has
// a tool: the set the three tests run over is the set a client is offered.
func TestEveryPlanToolHasADeclarationAndEveryDeclarationATool(t *testing.T) {
	catalogue := realCatalogue(t)
	var tools []string
	for _, name := range catalogue.names {
		tool := catalogue.byName[name]
		if strings.HasPrefix(name, "plan_") {
			tools = append(tools, name)
			if tool.Declaration == nil {
				t.Errorf("%s makes plans and declares no entries", name)
			}
		}
		if tool.Declaration != nil && !slices.ContainsFunc(WriteDecls(), func(d WriteDecl) bool { return d.Tool == name }) {
			t.Errorf("%s has a declaration that WriteDecls does not list, so no test runs over it", name)
		}
	}
	var declared []string
	for _, decl := range WriteDecls() {
		declared = append(declared, decl.Tool)
	}
	slices.Sort(declared)
	if !slices.Equal(tools, declared) {
		t.Fatalf("plan tools %v, declarations %v", tools, declared)
	}
}

// NewTools refuses a plan tool that declares nothing, and one whose routes are
// not its declaration's.
func TestAPlanToolWithNoDeclarationOrAnotherOnesRoutesIsRefused(t *testing.T) {
	good := BudgetTools(BudgetDeps{})[0]
	if _, err := NewTools(good); err != nil {
		t.Fatal(err)
	}
	bare := good
	bare.Declaration = nil
	if _, err := NewTools(bare); err == nil {
		t.Error("a plan tool with no declaration was accepted")
	}
	drift := good
	drift.Reaches = append(slices.Clone(good.Reaches), "PUT /api/v2/console/gateway/default_model")
	if _, err := NewTools(drift); err == nil {
		t.Error("a tool that reaches a route its declaration does not name was accepted")
	}
	renamed := good
	renamed.Name = "plan_something_else"
	if _, err := NewTools(renamed); err == nil {
		t.Error("a tool that carries another tool's declaration was accepted")
	}
}

// tableWith is the real action table with the entries changed or added.
func tableWith(t *testing.T, change func(rows []adminaccess.Action) []adminaccess.Action) adminaccess.Actions {
	t.Helper()
	table, err := adminaccess.NewActions(change(adminaccess.ActionTable().Entries()), adminaccess.Registry())
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func rowOf(rows []adminaccess.Action, pattern string) *adminaccess.Action {
	for i := range rows {
		if rows[i].Method == http.MethodPut && rows[i].Pattern == pattern {
			return &rows[i]
		}
	}
	return nil
}

func problemsOf(t *testing.T, decls []WriteDecl, table adminaccess.Actions) string {
	t.Helper()
	return strings.Join(CheckDeclarations(decls, table), "\n")
}

// A newly reachable entry fails the check until the tool declares it: a second
// action joins the route that plan_set_budget calls.
func TestANewEntryOnARouteAToolCallsFailsUntilItIsDeclared(t *testing.T) {
	extra := adminaccess.Action{
		Method: http.MethodPut, Pattern: projectBudgetRoute, Permission: adminaccess.ModelsAdminProjectBudgetsEdit,
		Selector: adminaccess.Selector{In: adminaccess.SelectBody, Field: "kind", Value: "freeze"}, Name: "freeze",
	}
	table := tableWith(t, func(rows []adminaccess.Action) []adminaccess.Action {
		// The route's own entry takes a selector too: a route that carries two
		// actions selects between them.
		row := rowOf(rows, projectBudgetRoute)
		row.Selector = adminaccess.Selector{In: adminaccess.SelectBody, Field: "kind", Value: "set"}
		row.Name = "set"
		return append(rows, extra)
	})
	decl := WriteDecl{Tool: ToolPlanSetBudget, Entries: []EntryDecl{{
		Method: http.MethodPut, Pattern: projectBudgetRoute, Name: "set", Confirmation: plans.LevelNone,
	}}}
	problems := problemsOf(t, []WriteDecl{decl}, table)
	if !strings.Contains(problems, "freeze") || !strings.Contains(problems, "does not declare") {
		t.Fatalf("a new reachable entry was not reported: %q", problems)
	}
	decl.Entries = append(decl.Entries, EntryDecl{
		Method: http.MethodPut, Pattern: projectBudgetRoute, Name: "freeze", Confirmation: plans.LevelNone,
	})
	if problems := problemsOf(t, []WriteDecl{decl}, table); problems != "" {
		t.Fatalf("declared, it still fails: %q", problems)
	}
}

// The same on a route that already carries many entries: a tool that declares
// one Configuration section reaches every section.
func TestDeclaringOneEntryOfAMultiplexedRouteLeavesTheOthersReachable(t *testing.T) {
	var first adminaccess.Action
	for _, row := range adminaccess.ActionTable().Route(http.MethodPut, adminaccess.ConfigurationValuesPattern) {
		first = row
		break
	}
	level, console := plans.LevelFor(plans.StepSpec{Entries: []adminaccess.Action{first}})
	decl := WriteDecl{Tool: "plan_update_configuration_section", Entries: []EntryDecl{{
		Method: first.Method, Pattern: first.Pattern, Name: first.Name, Confirmation: level, ConsoleOnly: console,
	}}}
	problems := problemsOf(t, []WriteDecl{decl}, adminaccess.ActionTable())
	if strings.Count(problems, "does not declare") < 10 {
		t.Fatalf("the other sections were not reported: %q", problems)
	}
}

// A danger that rises, a console only mark that is added and an access rule
// that is declared on a plain entry each change the confirmation the plan would
// ask for, and the declaration must say so.
func TestAChangeInTheTableOrTheAccessRuleFailsUntilTheDeclarationSaysSo(t *testing.T) {
	decl := SetBudgetDecl
	cases := map[string]struct {
		table adminaccess.Actions
		decl  WriteDecl
		want  string
	}{
		"danger rises": {
			table: tableWith(t, func(rows []adminaccess.Action) []adminaccess.Action {
				rowOf(rows, projectBudgetRoute).Danger = adminaccess.DangerDangerous
				return rows
			}),
			decl: decl, want: `as "none", and the action table makes it "dangerous"`,
		},
		"danger becomes critical": {
			table: tableWith(t, func(rows []adminaccess.Action) []adminaccess.Action {
				row := rowOf(rows, memberBudgetRoute)
				row.Danger, row.Elevation = adminaccess.DangerCritical, adminaccess.ElevationDeny
				row.Token, row.TokenReason = adminaccess.TokenAllowed, "a test"
				return rows
			}),
			decl: decl, want: `makes it "critical"`,
		},
		"entry becomes console only": {
			table: tableWith(t, func(rows []adminaccess.Action) []adminaccess.Action {
				rowOf(rows, budgetAlertsRoute).ConsoleOnly = true
				return rows
			}),
			decl: decl, want: "console_only false, and the action table says true",
		},
		"the access rule is declared but not the level": {
			table: adminaccess.ActionTable(),
			decl: WriteDecl{Tool: ToolPlanSetBudget, Entries: []EntryDecl{{
				Method: http.MethodPut, Pattern: projectBudgetRoute, GrantsAccess: true, Confirmation: plans.LevelNone,
			}}},
			want: `makes it "access"`,
		},
		"an entry that is not in the table": {
			table: adminaccess.ActionTable(),
			decl: WriteDecl{Tool: ToolPlanSetBudget, Entries: []EntryDecl{{
				Method: http.MethodPut, Pattern: "/api/v2/console/no_such_route", Confirmation: plans.LevelNone,
			}}},
			want: "not in the action table",
		},
		"a read is declared as a step": {
			table: adminaccess.ActionTable(),
			decl: WriteDecl{Tool: ToolPlanSetBudget, Entries: []EntryDecl{{
				Method: http.MethodGet, Pattern: "/api/v2/console/capabilities", Confirmation: plans.LevelNone,
			}}},
			want: "",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			problems := problemsOf(t, []WriteDecl{tc.decl}, tc.table)
			if problems == "" || !strings.Contains(problems, tc.want) {
				t.Fatalf("the change was not reported (want %q): %q", tc.want, problems)
			}
		})
	}
}

// With the declaration brought up to date, the changed table passes: the test
// asks for a decision, not for a particular answer.
func TestADeclarationThatSaysWhatTheTableSaysPasses(t *testing.T) {
	table := tableWith(t, func(rows []adminaccess.Action) []adminaccess.Action {
		rowOf(rows, projectBudgetRoute).Danger = adminaccess.DangerDangerous
		return rows
	})
	decl := WriteDecl{Tool: ToolPlanSetBudget, Entries: slices.Clone(SetBudgetDecl.Entries)}
	for i := range decl.Entries {
		if decl.Entries[i].Pattern == projectBudgetRoute {
			decl.Entries[i].Confirmation = plans.LevelDangerous
		}
	}
	if problems := problemsOf(t, []WriteDecl{decl}, table); problems != "" {
		t.Fatalf("%s", problems)
	}
}

// A step is built from the declaration, never from a value of the tool's own:
// an entry the tool did not declare is refused, and the access rule is the
// declaration's.
func TestAStepIsBuiltFromTheDeclaration(t *testing.T) {
	decl := WriteDecl{Tool: "plan_x", Entries: []EntryDecl{{
		Method: http.MethodPut, Pattern: budgetAlertsRoute, GrantsAccess: true, Confirmation: plans.LevelAccess,
	}}}
	step, err := decl.Spec("k", decl.Entries[0], []byte(`{}`), "A step.")
	if err != nil || !step.GrantsAccess || len(step.Entries) != 1 {
		t.Fatalf("%+v %v", step, err)
	}
	if level, _ := plans.LevelFor(step); level != plans.LevelAccess {
		t.Fatalf("level %s", level)
	}
	if _, err := decl.Spec("k", EntryDecl{Method: http.MethodPut, Pattern: projectBudgetRoute}, []byte(`{}`), "A step."); err == nil {
		t.Fatal("a step on an undeclared entry was built")
	}
}
