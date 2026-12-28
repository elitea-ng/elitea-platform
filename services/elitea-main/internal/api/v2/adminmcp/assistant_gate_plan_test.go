package adminmcp

import (
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// The gate of the assistant's turn admits a plan step that changes something only
// for an entry a declared plan tool may plan: every declared entry is admitted,
// and the gate step of apply_plan (and of the other verbs on plans) is refused
// by the gate itself.
func TestTheAssistantGateAdmitsEveryDeclaredPlanStepAndNotTheGateOfApplyPlan(t *testing.T) {
	for _, decl := range WriteDecls() {
		for _, entry := range decl.Entries {
			step, found := adminaccess.ActionTable().Lookup(entry.Method, entry.Pattern, entry.Name)
			if !found {
				t.Fatalf("%s: %s %s is not in the action table", decl.Tool, entry.Method, entry.Pattern)
			}
			if step.ConsoleOnly && !adminaccess.ConsoleOnlyPlannable(step) {
				// No plan holds it, for a client either: the console-only rule, not the plan rule.
				continue
			}
			if refusal := adminaccess.AssistantGate([]adminaccess.Action{step}, true); refusal != nil {
				t.Errorf("%s: the step %s %s is refused: %+v", decl.Tool, entry.Method, entry.Pattern, refusal)
			}
		}
	}
	apply := adminaccess.Action{Method: http.MethodPost, Pattern: nativeauth.AdminMCPPath}
	if refusal := adminaccess.AssistantGate([]adminaccess.Action{apply}, true); refusal == nil || refusal.Code != adminaccess.CodeTokenCriticalAction {
		t.Errorf("the gate step of apply_plan is admitted: %+v", refusal)
	}
}
