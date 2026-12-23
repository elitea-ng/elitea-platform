package adminmcp

// Test 6 of ADR-0064 decision 3, "`console_only`": a plan with a role or
// identity trust step is refused on every client apply path. The client apply
// path of this build is apply_plan, which asks the plan store (plans.Apply); the
// store's own refusal is proved over a database in
// internal/agenticadmin/plans (console_only_postgres_integration_test.go), with
// critical_in_client off and on.
//
// Here the tool side: for every entry of the action table that is marked
// console only, and for every console only entry a declared tool can reach, a
// plan whose step is on that entry is never handed to the store's apply. The
// level of the plan is varied too, so the refusal rests on the mark and not on
// a level that happens to be high.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

func consoleOnlyEntries() []adminaccess.Action {
	var entries []adminaccess.Action
	for _, entry := range adminaccess.ActionTable().Entries() {
		if entry.ConsoleOnly {
			entries = append(entries, entry)
		}
	}
	return entries
}

func TestAPlanWithAConsoleOnlyStepIsNeverAppliedFromTheClient(t *testing.T) {
	entries := consoleOnlyEntries()
	if len(entries) < 10 {
		t.Fatalf("%d console only entries: the table was not read", len(entries))
	}
	r := newVerbRig(t)
	checked, linked, scoped := 0, 0, 0
	for _, entry := range entries {
		row, ok := adminaccess.Lookup(entry.Permission)
		if !ok {
			t.Fatalf("%s: no permission row for %s", entry.Key(), entry.Permission)
		}
		r.signIn(adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite))
		step := plans.StepSpec{Kind: "k", Entries: []adminaccess.Action{entry}, Params: []byte(`{}`), Summary: "A step."}
		level, console := plans.LevelFor(step)
		if !console {
			t.Fatalf("%s is console only in the table and the plan says it is not", entry.Key())
		}
		// The level the plan really has, and level none: the refusal must rest on
		// the mark.
		for _, forced := range []plans.Level{level, plans.LevelNone} {
			checked++
			r.store.calls = nil
			r.store.plan.Level, r.store.plan.ConsoleOnly = forced, console
			r.store.plan.Steps = []plans.StepInfo{{
				Index: 0, Kind: "k", Summary: "A step.", ConsoleOnly: true, Danger: entry.Danger, Permissions: []string{entry.Permission},
			}}
			_, a := r.call(ToolApplyPlan, idArg())
			out := structured(a)
			switch {
			case out["status"] == "confirmation_required" && out["console_url"] != "" && out["state"] == "ready":
				linked++
			case a.Error != nil && a.Error.Data["code"] == "admin.scope_missing":
				// The permission of the entry opens no write scope of an mcp token:
				// refused one step earlier, never applied.
				scoped++
			default:
				t.Fatalf("%s at level %s: %v %v", entry.Key(), forced, a.Result, a.Error)
			}
			if strings.Contains(strings.Join(r.store.calls, ","), "apply") {
				t.Fatalf("%s at level %s reached the store's apply: %v", entry.Key(), forced, r.store.calls)
			}
		}
	}
	if linked == 0 {
		t.Fatalf("no console only plan was answered with the console link (%d refused for scope)", scoped)
	}
	if checked != 2*len(entries) {
		t.Fatalf("checked %d", checked)
	}
}

// A declared tool that reaches a console only entry says so: test 2 compares the
// declaration with the table. plan_set_budget reaches none, and its routes are
// plain writes, so this test names that and fails the day it changes without the
// declaration.
func TestTheBudgetToolReachesNoConsoleOnlyEntry(t *testing.T) {
	for _, entry := range SetBudgetDecl.Entries {
		row, ok := adminaccess.ActionTable().Lookup(entry.Method, entry.Pattern, entry.Name)
		if !ok || row.ConsoleOnly || entry.ConsoleOnly {
			t.Errorf("%s is console only", entry.Key())
		}
	}
	if got := adminaccess.ActionTable().Route(http.MethodPut, projectBudgetRoute); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}
