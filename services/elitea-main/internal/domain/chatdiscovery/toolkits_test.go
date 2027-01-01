package chatdiscovery

import "testing"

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
