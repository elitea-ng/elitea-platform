package toolkits

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
)

func selectedToolsSchema(names ...string) map[string]any {
	schemas := map[string]any{}
	for _, name := range names {
		schemas[name] = map[string]any{"type": "object"}
	}
	return map[string]any{"properties": map[string]any{"selected_tools": map[string]any{"args_schemas": schemas}}}
}

func servedTokens(t *testing.T, schema map[string]any) map[string]any {
	t.Helper()
	properties, _ := schema["properties"].(map[string]any)
	selected, _ := properties["selected_tools"].(map[string]any)
	tokens, _ := selected[definitionTokensKey].(map[string]any)
	return tokens
}

// ADR-0073, story 4812: the number the page is served for a tool is the
// worker's measured size of the whole definition (the file that the worker's
// conformance tests check against declaration_bytes) turned into tokens by the
// one formula. A tool the worker has not measured is left out, so the page can
// say that its size is unknown.
func TestDefinitionTokensAreTheWorkersMeasuredBytesInTokens(t *testing.T) {
	types := keepready.ToolkitTypeNames()
	if len(types) < 20 {
		t.Fatalf("only %d toolkit types have a measured size: the table is not the worker's", len(types))
	}
	for _, toolkitType := range types {
		measured := keepready.ToolkitToolBytes(toolkitType)
		names := make([]string, 0, len(measured)+1)
		for name := range measured {
			names = append(names, name)
		}
		names = append(names, "a_tool_found_late")
		served := servedTokens(t, withDefinitionTokens(toolkitType, selectedToolsSchema(names...)))
		for name, bytes := range measured {
			if served[name] != keepready.TokensOfBytes(bytes) {
				t.Errorf("%s/%s: served %v, want %d", toolkitType, name, served[name], keepready.TokensOfBytes(bytes))
			}
		}
		if _, claimed := served["a_tool_found_late"]; claimed {
			t.Errorf("%s: a tool the worker has not measured got a number", toolkitType)
		}
	}
}

func TestATypeTheWorkerHasNotMeasuredGetsNoNumbers(t *testing.T) {
	schema := selectedToolsSchema("x", "y")
	if got := withDefinitionTokens("remote_mcp_without_a_table", schema); servedTokens(t, got) != nil {
		t.Fatalf("numbers for an unmeasured type: %v", servedTokens(t, got))
	}
}

// A definition is counted whole: the wrapper, the name, the description and the
// parameters, not the name and the schema alone (which was an undercount).
func TestTheFormulaIsThreeEighthsOfTheBytesRoundedUp(t *testing.T) {
	for bytes, want := range map[int]int{0: 0, 1: 1, 8: 3, 100: 38, 1000: 375} {
		if got := keepready.TokensOfBytes(bytes); got != want {
			t.Errorf("TokensOfBytes(%d) = %d, want %d", bytes, got, want)
		}
	}
}
