package adminmcp

import (
	"encoding/json"
	"strings"
	"testing"
)

// An id is a GUID (ADR-0068 Amendment 3). A schema that asks for a number makes
// the model send a value that the tool refuses.
func TestNoToolSchemaAsksForANumericID(t *testing.T) {
	catalogue := realCatalogue(t)
	for _, name := range catalogue.names {
		tool, _ := catalogue.lookup(name)
		var schema any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		for _, property := range numericIDs(schema) {
			t.Errorf("%s asks for a number in %q", tool.Name, property)
		}
	}
	if found := numericIDs(map[string]any{"properties": map[string]any{
		"user_id":     map[string]any{"type": "integer"},
		"project_ids": map[string]any{"type": "array", "items": map[string]any{"type": []any{"number", "null"}}},
		"team_id":     map[string]any{"type": "string"},
	}}); len(found) != 2 {
		t.Errorf("the check finds %v, want the two numeric ids", found)
	}
}

// numericIDs are the properties named like an id whose own value, or whose
// elements, may be a number.
func numericIDs(schema any) []string {
	var found []string
	switch v := schema.(type) {
	case map[string]any:
		if properties, ok := v["properties"].(map[string]any); ok {
			for name, property := range properties {
				if (strings.HasSuffix(name, "_id") || strings.HasSuffix(name, "_ids")) && mayBeNumber(property) {
					found = append(found, name)
				}
			}
		}
		for _, nested := range v {
			found = append(found, numericIDs(nested)...)
		}
	case []any:
		for _, nested := range v {
			found = append(found, numericIDs(nested)...)
		}
	}
	return found
}

func mayBeNumber(schema any) bool {
	property, ok := schema.(map[string]any)
	if !ok {
		return false
	}
	types, ok := property["type"].([]any)
	if !ok {
		types = []any{property["type"]}
	}
	for _, name := range types {
		if name == "integer" || name == "number" {
			return true
		}
	}
	return mayBeNumber(property["items"])
}
