package adminmcp

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The internal channel the assistant's tool calls travel (ListAdminTools and
// CallAdminTool) reaches no verb on a plan: apply_plan, discard_plan and
// show_plan are real tools of the catalogue, and the dispatcher offers none of
// them, whatever the person holds and whether the deployment's writes are on.
func TestTheInternalChannelReachesNoVerbOnAPlan(t *testing.T) {
	superAdmin, _ := adminaccess.LookupBuiltInRole(adminaccess.RoleSuperAdmin)
	catalogue, err := NewTools(PlanVerbTools(PlanDeps{})...)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ToolApplyPlan, ToolDiscardPlan, ToolShowPlan} {
		tool, known := catalogue.byName[name]
		if !known {
			t.Fatalf("%s is not a tool of the catalogue", name)
		}
		for _, writes := range []bool{false, true} {
			if offered(tool, superAdmin.Set(), writes) {
				t.Errorf("%s is offered to the assistant (writes on: %v)", name, writes)
			}
		}
	}
	if listed := assistantList(catalogue, superAdmin.Set(), true); len(listed) != 0 {
		t.Errorf("the assistant is offered %d verbs on plans", len(listed))
	}
}
