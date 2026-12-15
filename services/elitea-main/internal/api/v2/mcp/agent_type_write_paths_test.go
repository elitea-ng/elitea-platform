package mcp

import (
	"strings"
	"testing"
)

// #3742: the builder offered agent types the runtime refuses to run.

func TestBuilderToolSchemaOffersOnlyRunnableAgentTypes(t *testing.T) {
	props := versionWriteSchema(true)["properties"].(map[string]any)
	enum, _ := props["agent_type"].(map[string]any)["enum"].([]string)
	if len(enum) != 2 || enum[0] != "openai" || enum[1] != "pipeline" {
		t.Fatalf("agent_type enum = %v, want [openai pipeline]", enum)
	}
}

func TestBuilderChangesetRefusesUnrunnableAgentType(t *testing.T) {
	if msg := builderAgentTypeRefusal(nil, map[string]any{"name": "x", "agent_type": "react"}); !strings.Contains(msg, "openai, pipeline") {
		t.Errorf("create refusal = %q, want it to name the allowed values", msg)
	}
	before := map[string]any{"agent_type": "openai"}
	if msg := builderAgentTypeRefusal(before, map[string]any{"agent_type": "react"}); msg == "" {
		t.Error("update to react was admitted")
	}
	if msg := builderAgentTypeRefusal(before, map[string]any{"agent_type": "pipeline"}); msg != "" {
		t.Errorf("update to pipeline refused: %q", msg)
	}
	// An agent already stored as react stays editable: the type is not changed.
	if msg := builderAgentTypeRefusal(map[string]any{"agent_type": "react"}, map[string]any{"agent_type": "react"}); msg != "" {
		t.Errorf("unchanged stored type refused: %q", msg)
	}
	if msg := builderAgentTypeRefusal(nil, map[string]any{"name": "x"}); msg != "" {
		t.Errorf("omitted agent_type refused: %q", msg)
	}
}

func TestInternalCreateApplicationRefusesUnrunnableAgentType(t *testing.T) {
	args := func(agentType any) map[string]any {
		return map[string]any{"name": "a", "versions": []any{map[string]any{"name": "base", "agent_type": agentType}}}
	}
	if got := unrunnableCreateAgentType(args("react")); !strings.Contains(got, "openai, pipeline") {
		t.Errorf("react refusal = %q", got)
	}
	for _, ok := range []any{"openai", "pipeline"} {
		if got := unrunnableCreateAgentType(args(ok)); got != "" {
			t.Errorf("%v refused: %q", ok, got)
		}
	}
	if got := unrunnableCreateAgentType(map[string]any{"name": "a", "versions": []any{map[string]any{"name": "base"}}}); got != "" {
		t.Errorf("omitted agent_type refused: %q", got)
	}
}

func TestBuilderAndInternalCreateStoreTheRuntimeAliasAsOpenai(t *testing.T) {
	after := map[string]any{"agent_type": "agent"}
	if msg := builderAgentTypeRefusal(nil, after); msg != "" || after["agent_type"] != "openai" {
		t.Errorf("builder: refusal %q, agent_type %v", msg, after["agent_type"])
	}
	version := map[string]any{"agent_type": "agent"}
	if got := unrunnableCreateAgentType(map[string]any{"versions": []any{version}}); got != "" || version["agent_type"] != "openai" {
		t.Errorf("internal create: refusal %q, agent_type %v", got, version["agent_type"])
	}
}
