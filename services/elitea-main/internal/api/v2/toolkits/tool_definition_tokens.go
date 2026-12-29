package toolkits

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
)

// definitionTokensKey is the served `selected_tools` node that names, for each
// tool of a type, about how many tokens its definition adds to a model request
// (ADR-0073, issue 4812).
//
// The agent page sums the tools an agent selects and shows the total beside
// the "Keep ready" switch. The formula is keepready.TokensOfBytes, here and
// nowhere else: the web app reads the number and has no formula of its own.
// A tool that is absent from the map has no size, and the page says so.
const definitionTokensKey = "definition_tokens"

// withDefinitionTokens copies one type's settings schema with
// `properties.selected_tools.definition_tokens` added: tool name to tokens.
// Like withToolGroups it is a no-op for a type whose tool list is not known at
// catalogue time (Remote MCP discovers its tools from the live server), and it
// rebuilds every node on the written path, because the schema is shared state.
//
// The size is that of the whole definition the worker sends for the tool: its
// name, description and parameters, in the wrapper of a request. The worker
// measures them (keepready.ToolkitToolBytes); a tool or a type it has not
// measured gets no number, so the page can say "size unknown" instead of
// counting it as nothing.
func withDefinitionTokens(toolkitType string, settingsSchema map[string]any) map[string]any {
	settingsProperties, _ := settingsSchema["properties"].(map[string]any)
	selectedTools, _ := settingsProperties["selected_tools"].(map[string]any)
	names := toolNamesFromSelectedTools(selectedTools)
	if len(names) == 0 {
		return settingsSchema
	}
	measured := keepready.ToolkitToolBytes(toolkitType)
	if len(measured) == 0 {
		return settingsSchema
	}
	tokens := make(map[string]any, len(names))
	for _, name := range names {
		if bytes, ok := measured[name]; ok {
			tokens[name] = keepready.TokensOfBytes(bytes)
		}
	}
	if len(tokens) == 0 {
		return settingsSchema
	}

	rebuiltSelectedTools := make(map[string]any, len(selectedTools)+1)
	for key, value := range selectedTools {
		rebuiltSelectedTools[key] = value
	}
	rebuiltSelectedTools[definitionTokensKey] = tokens

	rebuiltProperties := make(map[string]any, len(settingsProperties))
	for key, value := range settingsProperties {
		rebuiltProperties[key] = value
	}
	rebuiltProperties["selected_tools"] = rebuiltSelectedTools

	rebuilt := make(map[string]any, len(settingsSchema))
	for key, value := range settingsSchema {
		rebuilt[key] = value
	}
	rebuilt["properties"] = rebuiltProperties
	return rebuilt
}
