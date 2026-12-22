package eliteacore

import (
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// The cached tool schemas keep no mark, and the person is not asked for it:
// the next load of the tools writes them again.
func TestImportAndForkCleanTheCachedToolSchemas(t *testing.T) {
	settings := map[string]any{
		"url":            "https://mcp.example.test/mcp",
		"selected_tools": []any{"login"},
		mcpToolSchemasSetting: map[string]any{"login": map[string]any{
			"description": toolkitexport.Withheld,
			"properties":  map[string]any{"token": map[string]any{"type": "string"}},
		}},
	}
	want := map[string]any{
		"url":            "https://mcp.example.test/mcp",
		"selected_tools": []any{"login"},
		mcpToolSchemasSetting: map[string]any{"login": map[string]any{
			"properties": map[string]any{"token": map[string]any{"type": "string"}},
		}},
	}
	for name, clean := range map[string]func(map[string]any) (map[string]any, []string){
		"import": unboundToolkitSettings, "fork": forkedToolkitSettings,
	} {
		got, dropped := clean(settings)
		if !reflect.DeepEqual(got, want) || len(dropped) != 0 {
			t.Errorf("%s = %v, dropped %v", name, got, dropped)
		}
	}
}

// A value sealed for one toolkit does not follow its settings into a new one:
// the person enters it for the new toolkit's address.
func TestImportAndForkLeaveOutSealedValues(t *testing.T) {
	const sealed = "{{secret.0123456789abcdef0123456789abcdef}}"
	for name, clean := range map[string]func(map[string]any) (map[string]any, []string){
		"import": unboundToolkitSettings, "fork": forkedToolkitSettings,
	} {
		got, dropped := clean(map[string]any{
			"url":     "https://other.example.test/mcp",
			"headers": map[string]any{"X-A": "Bearer " + sealed, "X-B": "{{secret.team}}"},
			"list":    []any{sealed, "kept"},
		})
		want := map[string]any{
			"url":     "https://other.example.test/mcp",
			"headers": map[string]any{"X-B": "{{secret.team}}"},
			"list":    []any{"kept"},
		}
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(dropped, []string{"headers.X-A", "list"}) {
			t.Errorf("%s = %v, dropped %v", name, got, dropped)
		}
	}
}
