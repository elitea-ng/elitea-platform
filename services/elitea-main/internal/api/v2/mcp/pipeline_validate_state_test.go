package mcp

import "testing"

// Issue 3549: `json` is an alias of `dict` here, as in the worker compiler.
func TestValidatePipelineStateMapAcceptsJSONAsDict(t *testing.T) {
	types, _, issues := validatePipelineStateMap(map[string]any{
		"out":    "json",
		"record": map[string]any{"type": "json", "value": map[string]any{"a": 1}},
	})
	if len(issues) != 0 {
		t.Fatalf("json state types refused: %+v", issues)
	}
	if types["out"] != "dict" || types["record"] != "dict" {
		t.Fatalf("json must normalize to dict, got %v", types)
	}

	_, _, issues = validatePipelineStateMap(map[string]any{"when": "datetime"})
	if len(issues) != 1 || issues[0].Rule != "R_STATE_TYPE" {
		t.Fatalf("an unknown type must still be refused, got %+v", issues)
	}
}
