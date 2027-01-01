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

// providerTools are the tools that Auto-discovery offers of the toolkits that a
// platform service answers (wikis and Inventory): they read what is indexed and
// call no model. The other tools of these types either call a model of their own,
// whose tokens the limits of a turn do not count, or read a source with a
// credential, or delete. A tool that a provider adds later is not offered until it
// is named here.
var providerTools = map[string][]string{
	"inventory_search": {
		"search_knowledge_graph", "get_entity_details", "get_related_entities", "query_graph", "list_entity_types", "get_index_status",
	},
	"wiki_query":  {"list_wikis"},
	"wikis_query": {"search_wiki", "search_symbols", "read_wiki_page", "search_code"},
}

// SelectedTools are the tools of a toolkit that Auto-discovery may offer, from its
// saved selection. An empty answer means every tool of the toolkit, as an empty
// selection does; ok is false when the toolkit has no tool to offer.
func SelectedTools(toolkitType string, selected []string) (tools []string, ok bool) {
	offered, narrowed := providerTools[toolkitType]
	if !narrowed {
		return selected, true
	}
	if len(selected) == 0 {
		return slices.Clone(offered), true
	}
	kept := make([]string, 0, len(selected))
	for _, tool := range selected {
		if slices.Contains(offered, tool) {
			kept = append(kept, tool)
		}
	}
	return kept, len(kept) > 0
}
