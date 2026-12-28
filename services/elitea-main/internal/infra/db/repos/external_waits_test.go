package repos

import (
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// TestNestedConditionPauseRaisesAHierarchyCard: a nested agent's wait (C0
// #4112) is accepted, and its card names the agent hierarchy; a root wait
// has none; a broken hierarchy is refused.
func TestNestedConditionPauseRaisesAHierarchyCard(t *testing.T) {
	const wait = "0b7c3b8e-1f2a-4c3d-9e4f-5a6b7c8d9e0f"
	root := `[{"wait_id":"` + wait + `","interrupt_id":"hitl_e1:a","tool_call_id":"call-1","guardrail_type":"external_condition","toolkit_id":"00000000-0000-0000-0000-000000000005"}]`
	nested := `[{"wait_id":"` + wait + `","interrupt_id":"hitl_e1:b","tool_call_id":"call-2","guardrail_type":"external_condition","toolkit_id":"00000000-0000-0000-0000-000000000005",
"parent_agent_name":"Factory Reviewer","parent_agent_call_id":"call-p","parent_agent_path":[{"name":"Factory Reviewer","call_id":"call-p"}]}]`
	broken := `[{"wait_id":"` + wait + `","interrupt_id":"hitl_e1:c","tool_call_id":"call-3","guardrail_type":"external_condition",
"parent_agent_name":"X","parent_agent_call_id":"other","parent_agent_path":[{"name":"X","call_id":"call-p"}]}]`
	for name, tc := range map[string]struct {
		raw      string
		ok       bool
		pathLen  int
		hasOwner bool
	}{"root": {root, true, 0, false}, "nested": {nested, true, 1, true}, "broken": {broken, false, 0, false}} {
		pause, ok := decodeExternalConditionPause(json.RawMessage(tc.raw))
		if ok != tc.ok {
			t.Fatalf("%s: decoded %v", name, ok)
		}
		if !ok {
			continue
		}
		raw, _, err := externalConditionCard(pause, objectids.ToolkitIDFromTestNumber(5))
		if err != nil {
			t.Fatalf("%s: card %v", name, err)
		}
		card, _, err := domain.ParseCard(raw)
		if err != nil {
			t.Fatalf("%s: the card fails its schema: %v", name, err)
		}
		var decoded struct {
			ParentAgentName *string `json:"parent_agent_name"`
			ParentAgentPath []any   `json:"parent_agent_path"`
		}
		if json.Unmarshal(raw, &decoded) != nil || len(decoded.ParentAgentPath) != tc.pathLen ||
			(decoded.ParentAgentName != nil) != tc.hasOwner || card.Kind != domain.KindExternalCondition {
			t.Fatalf("%s: card = %s", name, raw)
		}
	}
}
