package eliteacore

import (
	"strings"
	"testing"
)

// #3742: import and fork stored `react` and `dial`, which the runtime refuses.
func TestStoredAgentTypeAdmitsOnlyRunnableTypes(t *testing.T) {
	for in, want := range map[string]string{"": "openai", "agent": "openai", "openai": "openai", "pipeline": "pipeline"} {
		if got, ok := storedAgentType(in); !ok || got != want {
			t.Errorf("storedAgentType(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"react", "dial", "elitea", "xml", "llama"} {
		if _, ok := storedAgentType(bad); ok {
			t.Errorf("storedAgentType(%q) admitted", bad)
		}
	}
}

func TestImportedVersionsRefusalChecksEveryVersionsAgentType(t *testing.T) {
	versions := []any{
		map[string]any{"name": "base", "agent_type": "openai"},
		map[string]any{"name": "v2", "agent_type": "react"},
	}
	if err := importedVersionsRefusal(versions); err == nil || !strings.Contains(err.Error(), "invalid agent_type") {
		t.Fatalf("a later react version was admitted: %v", err)
	}
}

func TestMarkdownExportOfAnEmptyTypeImportsBack(t *testing.T) {
	if got := markdownAgentType(""); got != "agent" {
		t.Fatalf("markdownAgentType(\"\") = %q, want agent", got)
	}
	if _, ok := storedAgentType(markdownAgentType("")); !ok {
		t.Fatal("the exported spelling of an empty type is refused by import")
	}
}

func TestStoredDefinitionAgentType(t *testing.T) {
	for in, want := range map[string]string{"agent": "openai", "openai": "openai", "pipeline": "pipeline", "react": "react", "": ""} {
		if got := storedDefinitionAgentType(in); got != want {
			t.Errorf("storedDefinitionAgentType(%q) = %q, want %q", in, got, want)
		}
	}
}
