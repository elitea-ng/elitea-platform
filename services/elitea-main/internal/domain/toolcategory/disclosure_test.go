package toolcategory

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/rustonly"
)

// The embedded copy is the shared contract, byte for byte.
func TestDisclosureContractCopyIsCurrent(t *testing.T) {
	t.Parallel()
	shared := repoFile(t, "libs", "proto", "contracts", "tool-disclosure-v1.json")
	if !bytes.Equal(shared, disclosureJSON) {
		t.Fatal("internal/domain/toolcategory/tool-disclosure-v1.json differs from " +
			"libs/proto/contracts/tool-disclosure-v1.json; copy the contract over")
	}
}

// Every listed tool is external_send or write (a pull request, issue, case,
// ticket or page body keeps its category), and its text parameters are
// arguments of the tool in the SDK catalogue the platform serves.
func TestDisclosureNamesExternalSendToolsAndTheirArguments(t *testing.T) {
	t.Parallel()
	var document disclosureContract
	if err := json.Unmarshal(disclosureJSON, &document); err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Entries []struct {
			Type        string `json:"type"`
			ArgsSchemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"args_schemas"`
		} `json:"entries"`
	}
	raw := repoFile(t, "services", "elitea-main", "internal", "runtimecomposition", "current_toolkit_schema_snapshot.json")
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	// The catalogue also serves tools that the frozen snapshot lacks, from the
	// Rust-only document: `types` adds tools of an SDK type and `overrides`
	// replaces the SDK schema of a tool, as the served catalogue merges them.
	type argsSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	var rustOnly struct {
		Types     map[string]map[string]argsSchema `json:"types"`
		Overrides map[string]map[string]argsSchema `json:"overrides"`
		// NewTypes are the toolkit types the SDK snapshot lacks as a whole.
		NewTypes map[string]struct {
			ArgsSchemas map[string]argsSchema `json:"args_schemas"`
		} `json:"new_types"`
	}
	if err := json.Unmarshal(rustonly.JSON, &rustOnly); err != nil {
		t.Fatal(err)
	}
	// schemasOf is every schema the catalogue serves for toolkit.tool.
	schemasOf := func(toolkit, tool string) []argsSchema {
		var schemas []argsSchema
		for _, catalogue := range snapshot.Entries {
			if schema, ok := catalogue.ArgsSchemas[tool]; ok && CanonicalKey(catalogue.Type) == CanonicalKey(toolkit) {
				schemas = append(schemas, argsSchema{Properties: schema.Properties})
			}
		}
		for toolkitType, entry := range rustOnly.NewTypes {
			if schema, ok := entry.ArgsSchemas[tool]; ok && CanonicalKey(toolkitType) == CanonicalKey(toolkit) {
				schemas = append(schemas, schema)
			}
		}
		for _, section := range []map[string]map[string]argsSchema{rustOnly.Types, rustOnly.Overrides} {
			for toolkitType, byTool := range section {
				if schema, ok := byTool[tool]; ok && CanonicalKey(toolkitType) == CanonicalKey(toolkit) {
					schemas = append(schemas, schema)
				}
			}
		}
		return schemas
	}
	for toolkit, tools := range document.Toolkits {
		for tool, entry := range tools {
			if got := Of(toolkit, tool); got != ExternalSend && got != Write {
				t.Errorf("%s.%s is %q, not external_send or write", toolkit, tool, got)
			}
			found := false
			for _, schema := range schemasOf(toolkit, tool) {
				found = true
				for _, path := range entry.TextParameters {
					top, _, _ := strings.Cut(path, "[].")
					top, _, _ = strings.Cut(top, "#")
					if _, ok := schema.Properties[top]; !ok {
						t.Errorf("%s.%s has no argument %q", toolkit, tool, top)
					}
				}
			}
			if !found {
				t.Errorf("the catalogue does not serve %s.%s", toolkit, tool)
			}
		}
	}
}

func TestDisclosureToolkitTypes(t *testing.T) {
	t.Parallel()
	types := DisclosureToolkitTypes()
	for _, want := range []string{"jira", "github", "slack", "yagmail"} {
		if !slices.Contains(types, want) {
			t.Errorf("%q is not a disclosure toolkit type: %v", want, types)
		}
	}
	if name, ok := DisclosureToolkitType(" Jira "); !ok || name != "jira" {
		t.Errorf("Jira = %q, %t", name, ok)
	}
	if _, ok := DisclosureToolkitType("sql"); ok {
		t.Error("sql writes no outbound text")
	}
	for name, raw := range map[string]string{
		"not json":       `{`,
		"wrong contract": `{"contract":"x","default_marker_text":"Generated with Elitea AI","toolkits":{}}`,
		"bad format":     `{"contract":"elitea.tool-disclosure.v1","default_marker_text":"Generated with Elitea AI","toolkits":{"a":{"b":{"format":"rtf","text_parameters":["c"]}}}}`,
	} {
		if _, err := loadDisclosure([]byte(raw)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}
