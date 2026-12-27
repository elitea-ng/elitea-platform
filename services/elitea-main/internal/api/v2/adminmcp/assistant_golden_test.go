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
	scopes := assistantScopes(agenticadmin.State{AssistantModelInternal: true})
	listed := assistantList(catalogue, scopes)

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
	without := assistantList(catalogue, assistantScopes(agenticadmin.State{}))
	if len(without) >= len(listed) {
		t.Errorf("without personal data the list is %d tools, with it %d", len(without), len(listed))
	}
}

func TestEveryToolThatWritesIsRefusedToTheAssistant(t *testing.T) {
	for _, name := range []string{ToolApplyPlan, ToolDiscardPlan, ToolShowPlan, "plan_set_budget", "plan_anything"} {
		if assistantMayCall(writingTool(name)) {
			t.Errorf("%s is offered to the assistant", name)
		}
	}
	if !assistantMayCall(Tool{Name: "read_users"}) {
		t.Error("a read is not offered")
	}
}
