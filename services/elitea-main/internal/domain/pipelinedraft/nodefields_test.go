package pipelinedraft

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const repoRoot = "../../../../../"

// rustNodeStructs names, per node type, the struct the worker deserializes the
// node into (all of them `deny_unknown_fields`).
var rustNodeStructs = map[string][2]string{
	"agent":          {"services/elitea-worker-rust/src/agents/graph/application.rs", "RawApplicationNodeDefinition"},
	"aggregate":      {"services/elitea-worker-rust/src/agents/graph/aggregate.rs", "RawAggregate"},
	"code":           {"services/elitea-worker-rust/src/agents/graph/code.rs", "CodeNodeDefinition"},
	"db":             {"libs/rust/agent-runtime/src/graph/db_action.rs", "RawDbNode"},
	"decision":       {"services/elitea-worker-rust/src/agents/graph/decision.rs", "RawDecisionNodeDefinition"},
	"hitl":           {"libs/rust/agent-runtime/src/graph/hitl.rs", "RawHitlNodeDefinition"},
	"http":           {"libs/rust/agent-runtime/src/graph/http_action.rs", "RawHttpNode"},
	"llm":            {"services/elitea-worker-rust/src/agents/graph/llm.rs", "RawLlmNodeDefinition"},
	"map":            {"services/elitea-worker-rust/src/agents/graph/map_yaml.rs", "RawMapNodeDefinition"},
	"mcp":            {"services/elitea-worker-rust/src/agents/graph/direct_tool.rs", "RawDirectToolNodeDefinition"},
	"parallel":       {"libs/rust/agent-runtime/src/graph/yaml.rs", "RawParallelNodeDefinition"},
	"printer":        {"libs/rust/agent-runtime/src/graph/printer.rs", "RawPrinterNodeDefinition"},
	"router":         {"libs/rust/agent-runtime/src/graph/router.rs", "RawRouterNodeDefinition"},
	"split_out":      {"services/elitea-worker-rust/src/agents/graph/split_out.rs", "RawSplitOutNodeDefinition"},
	"state_modifier": {"libs/rust/agent-runtime/src/graph/state_modifier.rs", "RawStateModifierNodeDefinition"},
	"toolkit":        {"services/elitea-worker-rust/src/agents/graph/direct_tool.rs", "RawDirectToolNodeDefinition"},
}

var (
	rustFieldLine = regexp.MustCompile(`^\s+(?:pub(?:\([a-z]+\))?\s+)?([a-z_][a-z0-9_]*)\s*:`)
	rustRename    = regexp.MustCompile(`rename\s*=\s*"([^"]+)"`)
	rustSkip      = regexp.MustCompile(`\bskip\b`)
)

// rustStructFields reads the serde field names of a struct from its source.
func rustStructFields(t *testing.T, file, name string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot, file))
	if err != nil {
		t.Fatalf("reading %s: %v", file, err)
	}
	lines := strings.Split(string(raw), "\n")
	start := -1
	header := regexp.MustCompile(`^(?:pub(?:\([a-z]+\))?\s+)?struct\s+` + name + `\s*\{`)
	for at, line := range lines {
		if header.MatchString(line) {
			start = at
			break
		}
	}
	if start < 0 {
		t.Fatalf("struct %s not found in %s", name, file)
	}
	var fields []string
	attrs := ""
	for _, line := range lines[start+1:] {
		trimmed := strings.TrimSpace(line)
		if line == "}" {
			break
		}
		if strings.HasPrefix(trimmed, "///") || trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#[") || (attrs != "" && !rustFieldLine.MatchString(line)) {
			attrs += " " + trimmed
			continue
		}
		match := rustFieldLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		field := match[1]
		if rename := rustRename.FindStringSubmatch(attrs); rename != nil {
			field = rename[1]
		}
		if !rustSkip.MatchString(attrs) {
			fields = append(fields, field)
		}
		attrs = ""
	}
	sort.Strings(fields)
	return fields
}

// A list that has drifted from the worker's struct would admit a node the
// worker refuses, or refuse one it runs.
func TestNodeFieldsMatchTheRustStructs(t *testing.T) {
	if len(rustNodeStructs) != len(NodeFields) {
		t.Fatalf("%d node types have a struct, %d have a field list", len(rustNodeStructs), len(NodeFields))
	}
	for nodeType, source := range rustNodeStructs {
		want := rustStructFields(t, source[0], source[1])
		got := append([]string(nil), NodeFields[nodeType]...)
		sort.Strings(got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the field list is %v, the Rust struct %s has %v", nodeType, got, source[1], want)
		}
	}
}

func TestEveryNodeTypeHasAnUnknownKeyCorpusCase(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot, "libs/proto/contracts/pipeline-admission-corpus-v1/verdicts.json"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for nodeType := range NodeFields {
		name := "unknown-key-on-" + strings.ReplaceAll(nodeType, "_", "-")
		if !strings.Contains(text, `"`+name+`"`) {
			t.Errorf("the corpus has no case %q", name)
		}
	}
	if !strings.Contains(text, `"decision-with-transition"`) {
		t.Error("the corpus has no case for a transition on a decision node")
	}
}

func TestAnUnknownNodeKeyAndATransitionOnADecisionAreRefused(t *testing.T) {
	yaml := "state:\n  a: {type: str}\nentry_point: pick\nnodes:\n- id: pick\n  type: decision\n  nodes: [END]\n  transition: END\n"
	report := Validate(Options{Name: "p", Trigger: "chat"}, yaml)
	found := false
	for _, issue := range report.Errors {
		found = found || (issue.Rule == "R_NODE_FIELD_UNKNOWN" && issue.Field == "transition" && issue.NodeID == "pick")
	}
	if !found {
		t.Fatalf("errors = %+v", report.Errors)
	}
}

func TestTheEnvelopeKeysAreAdmittedOnEveryNodeType(t *testing.T) {
	for nodeType := range NodeFields {
		for _, key := range NodeEnvelopeFields {
			if !NodeHasField(nodeType, key) {
				t.Errorf("%s refuses the envelope key %s", nodeType, key)
			}
		}
	}
}

// The unknown-key cases are refused for their key, not for some other fault of
// the fixture.
func TestTheUnknownKeyCasesAreRefusedForTheirKey(t *testing.T) {
	for nodeType := range NodeFields {
		name := "unknown-key-on-" + strings.ReplaceAll(nodeType, "_", "-")
		raw, err := os.ReadFile(filepath.Join(repoRoot, "libs/proto/contracts/pipeline-admission-corpus-v1", name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		report := Validate(Options{Name: "p", Trigger: "chat"}, string(raw))
		found := false
		for _, issue := range report.Errors {
			found = found || (issue.Rule == "R_NODE_FIELD_UNKNOWN" && issue.Field == "bogus_key") || strings.Contains(issue.Message, "bogus_key")
		}
		if !found {
			t.Errorf("%s: errors = %+v", name, report.Errors)
		}
	}
}
