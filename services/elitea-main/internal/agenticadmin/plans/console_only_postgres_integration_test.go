package plans_test

// Test 6 of ADR-0064 decision 3, "`console_only`", over a database: a plan with a
// role or identity trust step is refused by the store on the client apply path,
// whatever critical_in_client says, and its step never runs. (The tool side,
// apply_plan, is in internal/api/v2/adminmcp/console_only_test.go.)
//
// critical_in_client is read here as ON as well as OFF, and the plan is refused
// either way, with a row of its own and a signal: the approval of M3 never
// opens a console only step (ADR-0064 section 5, "Rules for the critical apply
// from the client").

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

func TestAConsoleOnlyPlanIsRefusedOnTheClientApplyPathWhateverCriticalInClientSays(t *testing.T) {
	h := newHarness(t)
	// An mcp credential's standing set holds only the registry's native client
	// permissions, so a person can rarely plan the real console only entries
	// (the first loop shows which). The plan store's refusal rests on the mark, so
	// the second loop gives each console only entry a permission the person does
	// hold and no danger: the mark is then the only reason left.
	checked, plannable := 0, 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		if !entry.ConsoleOnly {
			continue
		}
		for _, inClient := range []bool{false, true} {
			// A person of their own: a person may hold only so many open plans.
			p := h.newPerson(adminaccess.RoleLLMManager)
			h.set(func(s *agenticadmin.State) { s.CriticalInClient = inClient })
			label := entry.Key()
			spec := h.spec(stepSpec{label: label})
			spec.Entries = []adminaccess.Action{entry}
			if real := h.tryCreate(p, spec, label, inClient); real {
				plannable++
			}
			marked := entry
			marked.Permission = adminaccess.LLMAlertsManage
			// No danger either: the mark alone must hold the plan back.
			marked.Danger, marked.Token, marked.TokenReason, marked.Elevation = adminaccess.DangerNone, adminaccess.TokenAllowed, "", adminaccess.ElevationAllow
			spec.Entries = []adminaccess.Action{marked}
			plan, _, err := h.svc.Create(context.Background(), plans.NewPlan{
				Person: p.Person, Tool: testTool, Input: []byte(`{"entry":"` + label + `","in_client":` + map[bool]string{false: "false", true: "true"}[inClient] + `}`),
				Summary: "A plan with a console only step.", Target: plans.Target{Name: targetName}, Steps: []plans.StepSpec{spec},
			})
			if err != nil {
				t.Fatalf("%s: create: %v", label, err)
			}
			if !plan.ConsoleOnly {
				t.Fatalf("%s: the plan is not marked console only", label)
			}
			if _, err := h.apply(p, plan.ID); !isApprovalRefusal(err, plans.ReasonConsoleOnlyStep) {
				t.Fatalf("%s with critical_in_client %t: %v", label, inClient, err)
			}
			if h.effects(label) != 0 {
				t.Fatalf("%s: the step ran", label)
			}
			if state := h.state0(plan.ID); state != "ready" {
				t.Fatalf("%s: the plan is %s", label, state)
			}
			if started := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_receipts WHERE plan_id = $1`, plan.ID); started != 0 {
				t.Fatalf("%s: %d receipts", label, started)
			}
			checked++
		}
	}
	t.Logf("%d plans refused on apply; %d real entries could be planned by this credential", checked, plannable)
	if checked < 20 {
		t.Fatalf("checked %d: the apply refusal was not exercised", checked)
	}
}

// tryCreate makes the plan of the real entry, and reports whether the person's
// standing set let it be planned. A plan that was made is applied and must be
// refused too.
func (h *harness) tryCreate(p person, spec plans.StepSpec, label string, inClient bool) bool {
	h.t.Helper()
	plan, _, err := h.svc.Create(context.Background(), plans.NewPlan{
		Person: p.Person, Tool: testTool, Input: []byte(`{"real":"` + label + `","in_client":` + map[bool]string{false: "false", true: "true"}[inClient] + `}`),
		Summary: "A plan with a console only step.", Target: plans.Target{Name: targetName}, Steps: []plans.StepSpec{spec},
	})
	if errors.Is(err, plans.ErrNoAccess) {
		return false
	}
	if err != nil {
		h.t.Fatalf("%s: create: %v", label, err)
	}
	if _, err := h.apply(p, plan.ID); !isApprovalRefusal(err, plans.ReasonConsoleOnlyStep) {
		h.t.Fatalf("%s: a real console only plan was applied: %v", label, err)
	}
	return true
}
