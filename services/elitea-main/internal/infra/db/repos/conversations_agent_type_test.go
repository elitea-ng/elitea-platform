package repos

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
)

func TestApplyResolvedAgentType(t *testing.T) {
	t.Parallel()

	owned := conversations.Participant{
		EntityName: participantEntityApplication,
		EntityMeta: map[string]any{
			"id":         na(42).String(),
			"project_id": pn(7).String(),
		},
	}

	// Populates missing entity_settings and agent_type for owned application.
	item := owned
	applyResolvedAgentType(&item, schema(pn(7).String()), objectids.ApplicationIDFromTestNumber(42), "pipeline")
	if got := item.EntitySettings["agent_type"]; got != "pipeline" {
		t.Fatalf("expected agent_type=pipeline, got %v", got)
	}

	// Does not overwrite an existing non-blank agent_type.
	explicit := owned
	explicit.EntitySettings = map[string]any{"agent_type": "agent"}
	applyResolvedAgentType(&explicit, schema(pn(7).String()), objectids.ApplicationIDFromTestNumber(42), "pipeline")
	if got := explicit.EntitySettings["agent_type"]; got != "agent" {
		t.Fatalf("expected existing agent_type preserved, got %v", got)
	}

	// Replaces blank agent_type when version lookup succeeds.
	blank := owned
	blank.EntitySettings = map[string]any{"agent_type": "   "}
	applyResolvedAgentType(&blank, schema(pn(7).String()), objectids.ApplicationIDFromTestNumber(42), "pipeline")
	if got := blank.EntitySettings["agent_type"]; got != "pipeline" {
		t.Fatalf("expected blank agent_type filled with pipeline, got %v", got)
	}

	// Fails closed against cross-project or application mismatch.
	foreignProject := owned
	applyResolvedAgentType(&foreignProject, schema(pn(99).String()), objectids.ApplicationIDFromTestNumber(42), "pipeline")
	if foreignProject.EntitySettings != nil {
		t.Fatalf("expected foreign project participant untouched, got %v", foreignProject.EntitySettings)
	}

	otherApp := owned
	applyResolvedAgentType(&otherApp, schema(pn(7).String()), objectids.ApplicationIDFromTestNumber(99), "pipeline")
	if otherApp.EntitySettings != nil {
		t.Fatalf("expected mismatched application untouched, got %v", otherApp.EntitySettings)
	}
}

func TestMergePreservedAgentType(t *testing.T) {
	t.Parallel()

	input := map[string]any{"version_id": 15, "variables": []any{}}
	existing := map[string]any{"version_id": 14, "agent_type": "agent"}

	// Prefers resolved version agent_type (e.g. switching version from agent to pipeline).
	switched := mergePreservedAgentType(input, existing, "pipeline")
	if got := switched["agent_type"]; got != "pipeline" {
		t.Fatalf("expected resolved agent_type=pipeline, got %v", got)
	}
	if _, mutated := input["agent_type"]; mutated {
		t.Fatalf("expected caller settings map not mutated")
	}

	// Falls back to existing agent_type when version lookup yields empty.
	preserved := mergePreservedAgentType(input, existing, "")
	if got := preserved["agent_type"]; got != "agent" {
		t.Fatalf("expected existing agent_type=agent preserved, got %v", got)
	}

	// Preserves caller-supplied non-empty agent_type verbatim.
	explicitInput := map[string]any{"version_id": 15, "agent_type": "react"}
	explicitOut := mergePreservedAgentType(explicitInput, existing, "pipeline")
	if got := explicitOut["agent_type"]; got != "react" {
		t.Fatalf("expected explicit agent_type=react preserved, got %v", got)
	}
}
