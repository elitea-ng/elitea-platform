package adminmcp

// The list of tools the admin assistant's turn is offered (ADR-0064 section 4;
// CI test 5, the assistant's golden): the reads the scopes of a run open, and
// never a tool that writes. It is the list of the widest standing set, the
// same tools the super_admin golden holds, because the assistant holds its
// person's standing set and every call is decided again by the step runner.
//
// UPDATE_GOLDEN=1 go test ./internal/api/v2/adminmcp -run TestToolsListGoldenForTheAssistant

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
)

// writingTool is a tool that writes, as the plan verbs and the plan tools do.
func writingTool(name string) Tool {
	return Tool{
		Name: name, Description: "writes", Writes: true, AnyScope: true,
		InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: json.RawMessage(`{"type":"object"}`),
		Annotations: &Annotations{}, Run: nil,
	}
}

func TestToolsListGoldenForTheAssistant(t *testing.T) {
	superAdmin, _ := adminaccess.LookupBuiltInRole(adminaccess.RoleSuperAdmin)
	rig := newReadRig(t, superAdmin.Set()...)
	var all []Tool
	all = append(all, rig.handRig.tools...)
	for _, tool := range rig.tools {
		all = append(all, tool)
	}
	// The verbs and a write tool are in the catalogue of the endpoint; the
	// assistant's list leaves every one of them out.
	for _, name := range []string{ToolApplyPlan, ToolDiscardPlan, ToolShowPlan} {
		tool := writingTool(name)
		tool.Run = rig.handRig.tools[0].Run
		all = append(all, tool)
	}
	catalogue, err := NewTools(all...)
	if err != nil {
		t.Fatal(err)
	}
	scopes := assistantScopes(agenticadmin.State{AssistantModelInternal: true}, superAdmin.Set())
	listed := assistantList(catalogue, scopes, false)

	names := []string{}
	for _, definition := range listed {
		names = append(names, definition["name"].(string))
	}
	for _, refused := range []string{ToolApplyPlan, ToolDiscardPlan, ToolShowPlan} {
		if slices.Contains(names, refused) {
			t.Errorf("the assistant is offered %s", refused)
		}
	}
	for _, read := range []string{ToolWhoami, ToolCapabilities, ToolExplainRefusal, "read_users", "read_access"} {
		if !slices.Contains(names, read) {
			t.Errorf("the assistant is not offered %s (offered %v)", read, names)
		}
	}
	sorted := slices.Sorted(slices.Values(scopes))
	goldenJSON(t, "assistant", map[string]any{"granted_scopes": sorted, "tools": listed})

	// Without the personal data scope, a tool whose every view is personal data
	// is not listed: the assistant of an external model with the setting off.
	without := assistantList(catalogue, assistantScopes(agenticadmin.State{}, superAdmin.Set()), false)
	if len(without) >= len(listed) {
		t.Errorf("without personal data the list is %d tools, with it %d", len(without), len(listed))
	}
	// The list follows the standing set of the person: a person who holds one
	// area is offered that area's reads and the tools that need no area, and
	// holding nothing is offered nothing.
	people := assistantScopes(agenticadmin.State{AssistantModelInternal: true},
		[]string{adminaccess.AccessRolesView})
	if want := []string{adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead), adminaccess.AgentScopePersonalData}; !slices.Equal(people, want) {
		t.Errorf("the scopes of a person who holds the people area are %v, want %v", people, want)
	}
	if got := assistantScopes(agenticadmin.State{AssistantModelInternal: true}, nil); len(got) != 0 {
		t.Errorf("a person who holds no area has the scopes %v", got)
	}
	for _, definition := range assistantList(catalogue, people, false) {
		if definition["name"] == "read_budgets" {
			t.Error("a person who holds no spend area is offered read_budgets")
		}
	}
}

func TestEveryToolThatWritesIsRefusedToTheAssistant(t *testing.T) {
	// A tool that writes and makes no plan is refused whatever its name: a
	// name that starts with plan_ opens nothing.
	for _, name := range []string{ToolApplyPlan, ToolDiscardPlan, ToolShowPlan, "plan_set_budget", "plan_anything"} {
		if assistantMayCall(writingTool(name)) {
			t.Errorf("%s is offered to the assistant", name)
		}
	}
	planning := writingTool("any_name")
	planning.Declaration = &WriteDecl{}
	if !assistantMayCall(planning) {
		t.Error("a tool that makes a plan is not offered")
	}
	if !assistantMayCall(Tool{Name: "read_users"}) {
		t.Error("a read is not offered")
	}
}

// With the deployment's writes on, the assistant is offered the tools that make
// a plan and nothing else that writes: the exact set is pinned in the golden.
func TestToolsListGoldenForTheAssistantWithWritesOn(t *testing.T) {
	superAdmin, _ := adminaccess.LookupBuiltInRole(adminaccess.RoleSuperAdmin)
	rig := newReadRig(t, superAdmin.Set()...)
	all := slices.Clone(rig.handRig.tools)
	for _, tool := range rig.tools {
		all = append(all, tool)
	}
	all = append(all, PlanVerbTools(PlanDeps{})...)
	all = append(all, BudgetTools(BudgetDeps{})...)
	all = append(all, OnboardTools(OnboardDeps{})...)
	all = append(all, AccessTools(AccessDeps{})...)
	all = append(all, SSOTools(SSODeps{})...)
	all = append(all, ConfigTools(ConfigDeps{})...)
	all = append(all, BrandingEmailTools(BrandingEmailDeps{})...)
	all = append(all, UserTools(UserDeps{})...)
	all = append(all, ProviderTools(ProviderDeps{})...)
	catalogue, err := NewTools(all...)
	if err != nil {
		t.Fatal(err)
	}
	scopes := assistantScopes(agenticadmin.State{AssistantModelInternal: true}, superAdmin.Set())
	listed := assistantList(catalogue, scopes, true)
	names := []string{}
	for _, definition := range listed {
		names = append(names, definition["name"].(string))
	}
	for _, refused := range []string{ToolApplyPlan, ToolDiscardPlan, ToolShowPlan} {
		if slices.Contains(names, refused) {
			t.Errorf("the assistant is offered %s", refused)
		}
	}
	for _, name := range names {
		tool, _ := catalogue.lookup(name)
		if tool.Writes && tool.Declaration == nil {
			t.Errorf("the assistant is offered %s, which writes and makes no plan", name)
		}
	}
	if !slices.Contains(names, ToolPlanSetBudget) {
		t.Errorf("the assistant is not offered %s", ToolPlanSetBudget)
	}
	// Writes off: no plan tool is listed.
	for _, definition := range assistantList(catalogue, scopes, false) {
		if tool, _ := catalogue.lookup(definition["name"].(string)); tool.Writes {
			t.Errorf("%s is listed while writes are off", tool.Name)
		}
	}
	goldenJSON(t, "assistant_writes_on", map[string]any{"granted_scopes": slices.Sorted(slices.Values(scopes)), "tools": listed})
}
