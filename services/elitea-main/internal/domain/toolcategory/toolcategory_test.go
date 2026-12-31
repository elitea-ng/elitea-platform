package toolcategory

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func repoFile(t *testing.T, parts ...string) []byte {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	path := filepath.Join(append([]string{filepath.Dir(file), "..", "..", "..", "..", ".."}, parts...)...)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

// The embedded copy is the shared contract, byte for byte: the worker and
// Main read one declaration.
func TestContractCopyIsCurrent(t *testing.T) {
	t.Parallel()
	shared := repoFile(t, "libs", "proto", "contracts", "tool-categories-v1.json")
	if !bytes.Equal(shared, contractJSON) {
		t.Fatal("internal/domain/toolcategory/tool-categories-v1.json differs from " +
			"libs/proto/contracts/tool-categories-v1.json; copy the contract over")
	}
}

// Every declared tool is a tool of the SDK catalogue the platform serves
// (or of a type only the Rust worker serves),
// so a declaration cannot name a tool that does not exist (a typo would
// leave the real tool `write`).
func TestEveryDeclarationNamesAKnownTool(t *testing.T) {
	t.Parallel()
	var snapshot struct {
		Entries []struct {
			Type        string                     `json:"type"`
			ArgsSchemas map[string]json.RawMessage `json:"args_schemas"`
		} `json:"entries"`
	}
	raw := repoFile(t, "services", "elitea-main", "internal", "runtimecomposition", "current_toolkit_schema_snapshot.json")
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	known := map[string]map[string]bool{}
	for _, entry := range snapshot.Entries {
		tools := map[string]bool{}
		for name := range entry.ArgsSchemas {
			tools[CanonicalKey(name)] = true
		}
		known[CanonicalKey(entry.Type)] = tools
	}
	// A type only the Rust worker serves (no SDK entry) is known from the
	// document its family generates.
	var rustOnly struct {
		// Tools of an SDK type that the pinned snapshot lacks (the pptx
		// authoring tools, and the tools upstream gained after the pin).
		Types    map[string]map[string]json.RawMessage `json:"types"`
		NewTypes map[string]struct {
			ArgsSchemas map[string]json.RawMessage `json:"args_schemas"`
		} `json:"new_types"`
	}
	rawRustOnly := repoFile(t, "services", "elitea-main", "internal", "rustonly", "rust_only_toolkit_tools.json")
	if err := json.Unmarshal(rawRustOnly, &rustOnly); err != nil {
		t.Fatal(err)
	}
	for toolkitType, extra := range rustOnly.Types {
		if known[CanonicalKey(toolkitType)] == nil {
			known[CanonicalKey(toolkitType)] = map[string]bool{}
		}
		for name := range extra {
			known[CanonicalKey(toolkitType)][CanonicalKey(name)] = true
		}
	}
	for toolkitType, entry := range rustOnly.NewTypes {
		tools := map[string]bool{}
		for name := range entry.ArgsSchemas {
			tools[CanonicalKey(name)] = true
		}
		known[CanonicalKey(toolkitType)] = tools
	}
	// The native runtime's internal tools are not catalogue types. The Code
	// sandbox toggle (stored as pyodide) binds run_code
	// (libs/rust/agent-runtime, data_analysis/sandbox_tool.rs); it is declared
	// here because it runs code the model wrote and must reach the approval
	// policy as code_execution, not as the default write.
	known[CanonicalKey("pyodide")] = map[string]bool{CanonicalKey("run_code"): true}
	// run_analysis_code (data_analysis family, libs/rust/agent-runtime) runs
	// model-written code in the same sandbox: code_execution as well. The SDK
	// snapshot only knows pandas_analyze_data.
	if known[CanonicalKey("data_analysis")] == nil {
		known[CanonicalKey("data_analysis")] = map[string]bool{}
	}
	known[CanonicalKey("data_analysis")][CanonicalKey("run_analysis_code")] = true
	// A provider toolkit (inventory_search, wikis_query, wiki_query) is served
	// through the provider bridge, not by the catalogue: its tools are the
	// provider descriptor's.
	for _, path := range [][]string{
		{"services", "elitea-subapp-host", "internal", "apps", "inventory", "descriptor.json"},
		{"services", "elitea-subapp-host", "internal", "apps", "deepwiki", "descriptor.json"},
	} {
		for toolkit, tools := range providedTools(t, repoFile(t, path...)) {
			known[CanonicalKey(toolkit)] = tools
		}
	}
	for toolkit, tools := range declared {
		for tool := range tools {
			if !known[toolkit][tool] {
				t.Errorf("the contract declares %s.%s, which the toolkit catalogue does not serve", toolkit, tool)
			}
		}
	}
}

func TestOf(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		toolkit, tool string
		want          Category
		declared      bool
	}{
		{"github", "comment_on_issue", ExternalSend, true},
		{"GitHub", "Comment On Issue", ExternalSend, true},
		{"github", "github___comment_on_issue", ExternalSend, true},
		{"github", "delete_branch", Delete, true},
		{"github", "get_issue", Read, true},
		{"github", "trigger_workflow", Write, false},
		{"github", "create_issue", Write, true},
		{"yagmail", "send_gmail_message", ExternalSend, true},
		{"slack", "send_message", ExternalSend, true},
		{"sandbox", "pyodide_sandbox", CodeExecution, true},
		{"pyodide", "run_code", CodeExecution, true},
		{"data_analysis", "run_analysis_code", CodeExecution, true},
		{"data_analysis", "pandas_analyze_data", CodeExecution, true},
		{"k8s", "kubernetes_integration_healthcheck", Read, true},
		{"mcp", "send", Write, false},
		{"unknown", "anything", Write, false},
		{"github", "", Write, false},
	} {
		if got := Of(test.toolkit, test.tool); got != test.want {
			t.Errorf("Of(%q, %q) = %q, want %q", test.toolkit, test.tool, got, test.want)
		}
		if got := Declared(test.toolkit, test.tool); got != test.declared {
			t.Errorf("Declared(%q, %q) = %t, want %t", test.toolkit, test.tool, got, test.declared)
		}
	}
}

func TestLoadRefusesAMalformedContract(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"not json":         `{`,
		"wrong contract":   `{"contract":"x","default_category":"write","toolkits":{}}`,
		"wrong default":    `{"contract":"elitea.tool-categories.v1","default_category":"read","toolkits":{}}`,
		"unknown category": `{"contract":"elitea.tool-categories.v1","default_category":"write","toolkits":{"a":{"b":"admin"}}}`,
		"twice":            `{"contract":"elitea.tool-categories.v1","default_category":"write","toolkits":{"a":{"b_c":"read","bc":"read"}}}`,
	} {
		if _, err := load([]byte(raw)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

func TestParse(t *testing.T) {
	t.Parallel()
	if category, ok := Parse(" payment "); !ok || category != Payment {
		t.Fatalf("Parse(payment) = %q, %t", category, ok)
	}
	if _, ok := Parse("admin"); ok {
		t.Fatal("Parse(admin) is a category")
	}
	if len(Strings()) != 6 || Strings()[3] != "external_send" {
		t.Fatalf("Strings() = %v", Strings())
	}
}

// A type's declared tools are the names the contract writes, sorted, and each
// one answers the category the contract gives it. A type the contract does not
// list has none.
func TestDeclaredToolsAreTheContractsNames(t *testing.T) {
	t.Parallel()
	names := DeclaredTools("github")
	if len(names) == 0 {
		t.Fatal("github has no declared tools")
	}
	for i, name := range names {
		if !Declared("github", name) {
			t.Errorf("%q is listed but not declared", name)
		}
		if i > 0 && names[i-1] >= name {
			t.Errorf("%q is not after %q", name, names[i-1])
		}
	}
	if got := DeclaredTools("no_such_toolkit"); len(got) != 0 {
		t.Errorf("an unknown type lists %v", got)
	}
}

// providedTools reads the toolkits a provider descriptor serves through the
// bridge (inventory_search, wikis_query, wiki_query) and the canonical names
// of their tools.
func providedTools(t *testing.T, raw []byte) map[string]map[string]bool {
	t.Helper()
	var descriptor struct {
		ProvidedToolkits []struct {
			Name          string `json:"name"`
			ProvidedTools []struct {
				Name string `json:"name"`
			} `json:"provided_tools"`
		} `json:"provided_toolkits"`
	}
	if err := json.Unmarshal(raw, &descriptor); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]bool{}
	for _, toolkit := range descriptor.ProvidedToolkits {
		switch toolkit.Name {
		case "inventory_search", "wikis_query", "wiki_query":
		default:
			continue
		}
		tools := map[string]bool{}
		for _, tool := range toolkit.ProvidedTools {
			tools[CanonicalKey(tool.Name)] = true
		}
		out[toolkit.Name] = tools
	}
	return out
}
