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
