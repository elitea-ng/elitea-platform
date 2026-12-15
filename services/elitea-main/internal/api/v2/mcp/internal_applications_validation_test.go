package mcp

import (
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
)

func TestParseInternalVersionUpdateValidatesCurrentApplicationShapes(t *testing.T) {
	state := internalVersionState{
		name:             "base",
		agentType:        "react",
		instructions:     "current instructions",
		meta:             map[string]any{},
		pipelineSettings: map[string]any{},
	}
	tests := []struct {
		name      string
		arguments map[string]any
		valid     bool
	}{
		{
			name:      "unchanged stored type stays editable",
			arguments: map[string]any{"agent_type": "react"},
			valid:     true,
		},
		{
			name:      "runnable direct agent type",
			arguments: map[string]any{"agent_type": "openai"},
			valid:     true,
		},
		{
			name:      "change to a type the runtime cannot run (#3742)",
			arguments: map[string]any{"agent_type": "dial"},
		},
		{
			name:      "invented agent type",
			arguments: map[string]any{"agent_type": "gizmo"},
		},
		{
			name:      "runtime alias of the plain agent is stored as openai",
			arguments: map[string]any{"agent_type": "agent"},
			valid:     true,
		},
		{
			name: "complete variable",
			arguments: map[string]any{"variables": []any{
				map[string]any{"name": "region", "value": "eu"},
			}},
			valid: true,
		},
		{
			name: "variable without value",
			arguments: map[string]any{"variables": []any{
				map[string]any{"name": "region"},
			}},
		},
		{
			name:      "bare tag string",
			arguments: map[string]any{"tags": []any{"release"}},
		},
		{
			name: "tag object",
			arguments: map[string]any{"tags": []any{
				map[string]any{"name": "release", "data": map[string]any{"channel": "stable"}},
			}},
			valid: true,
		},
		{
			name:      "empty conversation starter",
			arguments: map[string]any{"conversation_starters": []any{" "}},
		},
		{
			name:      "non-empty conversation starter",
			arguments: map[string]any{"conversation_starters": []any{"How can I help?"}},
			valid:     true,
		},
		// ADR-0043 (#1500): the meta gets the checks of the REST save.
		{
			name:      "citations required",
			arguments: map[string]any{"meta": map[string]any{"citations": "required"}},
			valid:     true,
		},
		{
			name:      "unknown citations value",
			arguments: map[string]any{"meta": map[string]any{"citations": "always"}},
		},
		{
			name: "valid meta output contract",
			arguments: map[string]any{"meta": map[string]any{
				"output_contract": map[string]any{"type": "format", "format": "json"},
			}},
			valid: true,
		},
		{
			name: "invalid meta output contract",
			arguments: map[string]any{"meta": map[string]any{
				"output_contract": map[string]any{"type": "format", "format": "xml"},
			}},
		},
		{
			name: "meta output contract on a pipeline",
			arguments: map[string]any{"agent_type": "pipeline", "meta": map[string]any{
				"output_contract": map[string]any{"type": "format", "format": "json"},
			}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, problem := parseInternalVersionUpdate(test.arguments, state)
			if got := problem == nil; got != test.valid {
				t.Fatalf("valid = %t, want %t; problem = %#v", got, test.valid, problem)
			}
		})
	}
}

// A switch to a pipeline checks the stored meta too: a pipeline cannot have a
// meta output contract.
func TestParseInternalVersionUpdateRefusesAPipelineSwitchOverAMetaContract(t *testing.T) {
	state := internalVersionState{
		name:      "base",
		agentType: "react",
		meta: map[string]any{
			"output_contract": map[string]any{"type": "format", "format": "json"},
		},
		pipelineSettings: map[string]any{},
	}
	if _, problem := parseInternalVersionUpdate(map[string]any{"agent_type": "pipeline"}, state); problem == nil {
		t.Fatal("the switch to a pipeline was accepted over a meta output contract")
	}
	if _, problem := parseInternalVersionUpdate(map[string]any{"welcome_message": "hi"}, state); problem != nil {
		t.Fatalf("an unrelated update was refused: %#v", problem)
	}
}

// #3751: a Builder write cannot put the Code sandbox switch on a version
// where the deployment has no sandbox.
func TestParseInternalVersionUpdateDropsTheCodeSandboxWhereThereIsNone(t *testing.T) {
	internaltools.SetSandboxAvailable(false)
	t.Cleanup(func() { internaltools.SetSandboxAvailable(true) })
	state := internalVersionState{name: "base", agentType: "react", meta: map[string]any{}, pipelineSettings: map[string]any{}}
	update, problem := parseInternalVersionUpdate(map[string]any{
		"meta": map[string]any{"internal_tools": []any{"planner", "pyodide"}},
	}, state)
	if problem != nil {
		t.Fatalf("the update was refused: %#v", problem)
	}
	var stored map[string]any
	for _, value := range update.values {
		var decoded map[string]any
		if encoded, ok := value.([]byte); ok && json.Unmarshal(encoded, &decoded) == nil && decoded["internal_tools"] != nil {
			stored = decoded
		}
	}
	if stored == nil {
		t.Fatalf("no stored meta value carries internal_tools: %#v", update.values)
	}
	tools, _ := stored["internal_tools"].([]any)
	if len(tools) != 1 || tools[0] != "planner" {
		t.Fatalf("stored internal_tools = %v, want [planner]", stored["internal_tools"])
	}
}
