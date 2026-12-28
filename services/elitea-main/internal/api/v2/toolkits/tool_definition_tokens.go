package toolkits

import (
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
)

// definitionTokensKey is the served `selected_tools` node that names, for each
// tool of a type, about how many tokens its definition adds to a model request
// (ADR-0073, issue 4812).
//
// The agent page sums the tools an agent selects and shows the total beside
// the "Keep ready" switch. The formula is keepready.TokensOfBytes, here and
// nowhere else: the web app reads the number and has no formula of its own.
const definitionTokensKey = "definition_tokens"

// withDefinitionTokens copies one type's settings schema with
// `properties.selected_tools.definition_tokens` added: tool name to tokens.
// Like withToolGroups it is a no-op for a type whose tool list is not known at
// catalogue time (Remote MCP discovers its tools from the live server), and it
// rebuilds every node on the written path, because the schema is shared state.
//
// The size is that of the tool's name and its argument schema, which is all the
// pinned snapshot holds of a definition. The worker's definition adds a
// description; the estimate is "about" for that reason.
func withDefinitionTokens(settingsSchema map[string]any) map[string]any {
	settingsProperties, _ := settingsSchema["properties"].(map[string]any)
	selectedTools, _ := settingsProperties["selected_tools"].(map[string]any)
	names := toolNamesFromSelectedTools(selectedTools)
	if len(names) == 0 {
		return settingsSchema
	}
	tokens := make(map[string]any, len(names))
	for _, name := range names {
		size := len(name)
		if encoded, err := json.Marshal(argumentSchemaOf(selectedTools["args_schemas"], name)); err == nil {
			size += len(encoded)
		}
		tokens[name] = keepready.TokensOfBytes(size)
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

// argumentSchemaOf reads one tool's argument schema off an `args_schemas`
// node, in either of the two map types the catalogue builds it from.
func argumentSchemaOf(argsSchemas any, name string) any {
	switch schemas := argsSchemas.(type) {
	case map[string]map[string]any:
		return schemas[name]
	case map[string]any:
		return schemas[name]
	default:
		return nil
	}
}
