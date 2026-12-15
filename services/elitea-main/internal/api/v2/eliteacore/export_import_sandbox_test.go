package eliteacore

import (
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
)

// #3751: an agent file from an install with a Code sandbox imports into one
// without, minus the switch.
func TestDropUnavailableImportedToolsWhereThereIsNoSandbox(t *testing.T) {
	internaltools.SetSandboxAvailable(false)
	t.Cleanup(func() { internaltools.SetSandboxAvailable(true) })
	version := map[string]any{"meta": map[string]any{"internal_tools": []any{"pyodide", "planner"}, "step_limit": 25.0}}
	dropUnavailableImportedTools(version)
	meta := version["meta"].(map[string]any)
	if want := []any{"planner"}; !reflect.DeepEqual(meta["internal_tools"], want) {
		t.Fatalf("internal_tools = %v, want %v", meta["internal_tools"], want)
	}
	dropUnavailableImportedTools(map[string]any{"meta": "not an object"})
	dropUnavailableImportedTools(map[string]any{})
}

func TestDropUnavailableImportedToolsKeepsTheSwitchWithASandbox(t *testing.T) {
	version := map[string]any{"meta": map[string]any{"internal_tools": []any{"pyodide"}}}
	dropUnavailableImportedTools(version)
	if tools := version["meta"].(map[string]any)["internal_tools"].([]any); len(tools) != 1 {
		t.Fatalf("internal_tools = %v", tools)
	}
}
