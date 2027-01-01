package chatdiscovery

import (
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
)

func TestToolkitTypesThatAreNeverFound(t *testing.T) {
	t.Parallel()
	for _, toolkitType := range []string{"", "application", "browser", "localgit", "memory", "pyodide", "sandbox", "tavily", "web"} {
		if FindableToolkitType(toolkitType) {
			t.Errorf("%q can be found", toolkitType)
		}
	}
	for _, toolkitType := range []string{"jira", "github", "mcp", "mcp_notes", "website"} {
		if !FindableToolkitType(toolkitType) {
			t.Errorf("%q can never be found", toolkitType)
		}
	}
}

func TestOnlyTheThirdModeFindsToolkits(t *testing.T) {
	t.Parallel()
	for mode, want := range map[Mode]bool{"": false, ModeLegacy: false, ModeGoverned: false, ModeGovernedToolkits: true} {
		if mode.Toolkits() != want {
			t.Errorf("%q finds toolkits = %v", mode, !want)
		}
	}
}

// Every tool of these toolkits that is declared to only read is offered, and none
// that calls a model of its own, reads a source with a credential or deletes.
func TestAStartedWikiOrInventoryOffersWhatItReads(t *testing.T) {
	t.Parallel()
	never := map[string][]string{
		"wikis_query":      {"ask", "deep_research", "read_source"},
		"wiki_query":       {"resolve_and_ask", "resolve_and_deep_research", "delete_wiki"},
		"inventory_search": {"investigate", "read_file", "get_entity_content", "search_code"},
	}
	for toolkitType, left := range never {
		all, ok := SelectedTools(toolkitType, nil)
		if !ok || len(all) == 0 {
			t.Fatalf("%s offers %q", toolkitType, all)
		}
		for _, tool := range toolcategory.DeclaredTools(toolkitType) {
			if toolcategory.Of(toolkitType, tool) == toolcategory.Read && !slices.Contains(all, tool) {
				t.Errorf("%s does not offer %s", toolkitType, tool)
			}
		}
		for _, tool := range left {
			if slices.Contains(all, tool) {
				t.Errorf("%s offers %s", toolkitType, tool)
			}
		}
		if got, ok := SelectedTools(toolkitType, left); ok || len(got) != 0 {
			t.Errorf("%s with %q selected offers %q", toolkitType, left, got)
		}
		if got, ok := SelectedTools(toolkitType, append([]string{all[0]}, left...)); !ok || !slices.Equal(got, all[:1]) {
			t.Errorf("%s offers %q of its selection", toolkitType, got)
		}
	}
	for _, selected := range [][]string{nil, {"get_issue"}} {
		if got, ok := SelectedTools("github", selected); !ok || !slices.Equal(got, selected) {
			t.Errorf("github with %q selected offers %q", selected, got)
		}
	}
}
