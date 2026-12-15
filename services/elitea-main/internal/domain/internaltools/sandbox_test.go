package internaltools

import (
	"reflect"
	"testing"
)

func withSandbox(t *testing.T, available bool) {
	t.Helper()
	SetSandboxAvailable(available)
	t.Cleanup(func() { SetSandboxAvailable(true) })
}

func TestDropUnavailableRemovesTheSandboxOnlyWithoutOne(t *testing.T) {
	withSandbox(t, false)
	meta := map[string]any{"internal_tools": []any{"planner", "pyodide", "internal_mcp"}, "step_limit": 25}
	if !DropUnavailable(meta) {
		t.Fatal("DropUnavailable reported no change")
	}
	if want := []any{"planner", "internal_mcp"}; !reflect.DeepEqual(meta["internal_tools"], want) {
		t.Fatalf("internal_tools = %v, want %v", meta["internal_tools"], want)
	}
	if meta["step_limit"] != 25 {
		t.Fatal("another meta key was touched")
	}
	typed := map[string]any{"internal_tools": []string{"pyodide"}}
	if !DropUnavailable(typed) || len(typed["internal_tools"].([]string)) != 0 {
		t.Fatalf("typed list = %v", typed["internal_tools"])
	}
}

func TestDropUnavailableKeepsEverythingWithASandbox(t *testing.T) {
	withSandbox(t, true)
	meta := map[string]any{"internal_tools": []any{"pyodide"}}
	if DropUnavailable(meta) || len(meta["internal_tools"].([]any)) != 1 {
		t.Fatalf("meta = %v", meta)
	}
}

func TestDropUnavailableToleratesOtherShapes(t *testing.T) {
	withSandbox(t, false)
	for name, meta := range map[string]map[string]any{
		"nil":        nil,
		"no key":     {},
		"a string":   {"internal_tools": "pyodide"},
		"null":       {"internal_tools": nil},
		"no pyodide": {"internal_tools": []any{"planner", 3}},
	} {
		if DropUnavailable(meta) {
			t.Errorf("%s: reported a change", name)
		}
	}
}

func TestSandboxAvailable(t *testing.T) {
	for name, tc := range map[string]struct {
		worker    string
		languages []string
		want      bool
	}{
		"rust, no languages":  {"rust", nil, false},
		"rust, blank entry":   {"rust", []string{" "}, false},
		"rust, unknown entry": {"rust", []string{"cobol"}, false},
		"rust, python":        {"rust", []string{"Python"}, true},
		"worker not stated":   {"", nil, true},
		"another worker":      {"python", nil, true},
	} {
		if got := SandboxAvailable(tc.worker, tc.languages); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}
