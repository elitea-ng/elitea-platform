package chatdiscovery

import "slices"

// neverFindableToolkitTypes are the toolkit types that Auto-discovery leaves
// out whatever their switch says (ADR-0080): the web toolkits have a switch of
// their own in the chat, a memory is personal, and the others run code or work
// on a computer. "application" is an agent, which is found as an agent.
//
// An MCP toolkit is not here: its switch is off until an editor turns it on
// (discoveryoff.ToolkitOff).
var neverFindableToolkitTypes = []string{
	"application", "browser", "localgit", "memory", "pyodide", "sandbox", "tavily", "web",
}

// FindableToolkitType is false for a toolkit type that Auto-discovery never
// finds.
func FindableToolkitType(toolkitType string) bool {
	return toolkitType != "" && !slices.Contains(neverFindableToolkitTypes, toolkitType)
}

// Toolkits is true in the mode in which Auto-discovery finds toolkits.
func (m Mode) Toolkits() bool { return m == ModeGovernedToolkits }
