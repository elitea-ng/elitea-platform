package policy

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func guardrailRow(name string, scope map[string]any, stage string) Row {
	data := map[string]any{"guardrail": map[string]any{
		"stage": stage, "detectors": []any{map[string]any{"type": "secrets", "action": "mask"}},
	}}
	if scope != nil {
		data["scope"] = scope
	}
	return Row{ID: name, Type: TypeGuardrail, Name: name, Data: data, Enabled: true}
}

func TestGuardrailRowsAllApplyFromWidestToNarrowest(t *testing.T) {
	snap := Compile([]Row{
		guardrailRow("project", map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000007"}}, "output"),
		guardrailRow("platform", nil, "output"),
		guardrailRow("other-project", map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000008"}}, "output"),
		guardrailRow("input", nil, "input"),
		guardrailRow("agent", map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000007"}, "agent_ids": []any{"00000000-0000-0000-0000-000000000003"}}, "output"),
	}, time.Now())
	if len(snap.Rejected) != 0 {
		t.Fatalf("rejected: %+v", snap.Rejected)
	}
	if !snap.HasAgentGuardrails() {
		t.Fatal("HasAgentGuardrails = false")
	}
	rows := snap.Guardrails(Subject{ProjectID: objectids.ProjectIDFromTestNumber(7), Agent: AgentRef{ProjectID: objectids.ProjectIDFromTestNumber(7), ApplicationID: objectids.ApplicationIDFromTestNumber(3)}}, "output", TrafficGeneration)
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	if len(names) != 3 || names[0] != "platform" || names[1] != "project" || names[2] != "agent" {
		t.Fatalf("rows = %v", names)
	}
	if got := snap.Guardrails(Subject{ProjectID: objectids.ProjectIDFromTestNumber(7)}, "output", TrafficEmbedding); len(got) != 0 {
		t.Fatalf("an output row applied to embeddings: %d", len(got))
	}
	if got := snap.Guardrails(Subject{ProjectID: objectids.ProjectIDFromTestNumber(7)}, "input", TrafficEmbedding); len(got) != 0 {
		t.Fatalf("an input row without apply_to_embeddings applied to embeddings: %d", len(got))
	}
}

func TestGuardrailRowRejections(t *testing.T) {
	snap := Compile([]Row{
		guardrailRow("users", map[string]any{"user_ids": []any{"00000000-0000-0000-0000-000000000001"}}, "output"),
		guardrailRow("agents-two-projects", map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"}, "agent_ids": []any{"00000000-0000-0000-0000-000000000003"}}, "output"),
		{ID: "bad", Type: TypeGuardrail, Name: "bad", Data: map[string]any{"guardrail": map[string]any{"stage": "middle"}}, Enabled: true},
	}, time.Now())
	if len(snap.Rejected) != 3 {
		t.Fatalf("rejected = %+v", snap.Rejected)
	}
	if snap.HasGuardrails() {
		t.Fatal("a rejected row loaded")
	}
}
