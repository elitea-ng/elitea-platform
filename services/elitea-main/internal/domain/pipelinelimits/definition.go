package pipelinelimits

// definition.go refuses, when a run starts, the state variables and node
// fields the Worker compiler refuses (issue #4245), and names the variable or
// the node. A save is not refused: a draft may be incomplete, and an import
// keeps what its file holds. The editor shows the same rules while a person
// works.
//
// The rules mirror services/elitea-worker-rust/src/agents/graph/compiler.rs
// (validate_state, validate_node_state) and llm.rs (validate_input_mapping).
// Anything the two YAML readers could read differently is left to the Worker,
// whose own refusal names the same place.

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// CodeDefinitionInvalid is a pipeline definition the Worker compiler refuses.
const CodeDefinitionInvalid = string(faults.PipelineDefinitionInvalid)

// The scalar kinds a state default is judged by. scalarUnknown is a value the
// Go and the Worker YAML readers could type differently.
const (
	kindStr       = "str"
	kindInt       = "int"
	kindFloat     = "float"
	kindBool      = "bool"
	kindList      = "list"
	kindDict      = "dict"
	kindNull      = "null"
	scalarUnknown = ""
)

var (
	plainInt   = regexp.MustCompile(`^(0|-?[1-9][0-9]{0,17})$`)
	plainFloat = regexp.MustCompile(`^-?(0|[1-9][0-9]*)\.[0-9]+$`)
	// plainWord is an unquoted text no YAML reader takes for another type.
	plainWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z_ ,-]*$`)
)

// builtinStateKeys are the keys a node may name without a declaration
// (compiler.rs builtin_state_key). node_errors is declared by the node
// settings that write it, so it is never refused here.
var builtinStateKeys = map[string]struct{}{
	"input": {}, "messages": {}, "chat_history": {}, "output": {}, "result": {}, "router_output": {},
	"elitea_response": {}, "printer_output": {}, "state_types": {}, "context_info": {}, "hitl_decisions": {},
	"hitl_interrupt": {}, "parallel_tasks": {}, "_pipeline_blocked": {}, "session_id": {}, "node_errors": {},
}

// The node types whose `input`, `output` or mapped variables name state keys.
var (
	inputReaders  = map[string]struct{}{"agent": {}, "llm": {}, "mcp": {}, "router": {}, "state_modifier": {}, "toolkit": {}}
	outputWriters = map[string]struct{}{"agent": {}, "llm": {}, "mcp": {}, "state_modifier": {}, "toolkit": {}}
	mappingReader = map[string]struct{}{"agent": {}, "llm": {}, "mcp": {}, "printer": {}, "toolkit": {}}
	llmMappedKeys = map[string]struct{}{"system": {}, "task": {}, "chat_history": {}, "messages": {}}
)

// DefinitionIssue is a refusal of CodeDefinitionInvalid with the place it
// names kept apart from the sentence: the node (empty for a state variable),
// the field of that node or the state variable, and the reason. The version
// validator reports these three; a run reports the sentence.
type DefinitionIssue struct {
	Node   string
	Field  string
	Reason string
	api    *apierr.APIError
}

func (issue *DefinitionIssue) Error() string { return issue.api.Error() }
func (issue *DefinitionIssue) Unwrap() error { return issue.api }

// IssueOf answers the definition issue err carries (possibly wrapped), or nil.
func IssueOf(err error) *DefinitionIssue {
	var issue *DefinitionIssue
	if errors.As(err, &issue) {
		return issue
	}
	return nil
}

func definitionRefusal(place, node, field, reason string) error {
	return &DefinitionIssue{
		Node: node, Field: field, Reason: reason,
		api: &apierr.APIError{
			Status:  http.StatusUnprocessableEntity,
			Code:    CodeDefinitionInvalid,
			Message: fmt.Sprintf("%s: %s. Correct the pipeline, save it, and run it again.", place, reason),
		},
	}
}

// nodeIDText is the node's id as text, or "" when it has none a person can
// read (the same rule nodeLabel applies).
func nodeIDText(id *yaml.Node) string {
	if id == nil || id.Kind != yaml.ScalarNode || id.Tag == "!!null" || !displayable(id.Value) {
		return ""
	}
	return id.Value
}

// fieldText is a field name as text, or "" when it is not short readable text.
func fieldText(name string) string {
	if !displayable(name) {
		return ""
	}
	return name
}

// checkDefinition refuses the first state variable or node field the Worker
// compiler would refuse.
func checkDefinition(declared []map[string]*yaml.Node, state *yaml.Node) error {
	keys, readable, err := checkStateDefaults(state)
	if err != nil {
		return err
	}
	// The Worker does not check the state of a Map's worker node: the item
	// and index it reads exist only inside the Map.
	workers := map[string]struct{}{}
	for _, fields := range declared {
		if nodeType, _ := stringScalar(fields["type"]); nodeType != "map" {
			continue
		}
		if worker, ok := graphIDScalar(fields["worker"]); ok {
			workers[worker] = struct{}{}
		}
	}
	for _, fields := range declared {
		nodeType, _ := stringScalar(fields["type"])
		if err := checkLLMMapping(nodeType, fields); err != nil {
			return err
		}
		id, ok := graphIDScalar(fields["id"])
		if _, worker := workers[id]; !ok || worker || !readable {
			continue
		}
		if err := checkNodeStateKeys(nodeType, fields, keys); err != nil {
			return err
		}
	}
	return nil
}

// checkStateDefaults answers the declared state keys, and whether the whole
// block could be read exactly.
func checkStateDefaults(state *yaml.Node) (map[string]struct{}, bool, error) {
	keys := map[string]struct{}{}
	if state == nil || state.Kind == yaml.ScalarNode && state.ShortTag() == "!!null" {
		return keys, true, nil
	}
	if state.Kind != yaml.MappingNode {
		return keys, false, nil
	}
	readable := true
	for i := 0; i+1 < len(state.Content); i += 2 {
		key, ok := stringScalar(aliased(state.Content[i]))
		if !ok {
			readable = false
			continue
		}
		keys[key] = struct{}{}
		value := mappingValue(aliased(state.Content[i+1]), "value")
		if value == nil {
			continue
		}
		want, _ := stateType(state, key)
		if want == "json" {
			want = kindDict
		}
		if !defaultMismatch(want, valueKind(value)) {
			continue
		}
		return nil, false, definitionRefusal("State variable "+quoted(key), "", fieldText(key), "the default value is not of the type "+want)
	}
	return keys, readable, nil
}

// defaultMismatch reports a default of a kind the declared type refuses. An
// unknown type or kind is left to the Worker.
func defaultMismatch(want, got string) bool {
	switch want {
	case kindFloat:
		if got == kindInt {
			return false
		}
	case kindStr, kindInt, kindBool, kindList, kindDict:
	default:
		return false
	}
	return got != scalarUnknown && got != kindNull && got != want
}

func valueKind(node *yaml.Node) string {
	switch node.Kind {
	case yaml.SequenceNode:
		return kindList
	case yaml.MappingNode:
		return kindDict
	case yaml.ScalarNode:
	default:
		return scalarUnknown
	}
	if node.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return kindStr
	}
	switch tag := node.ShortTag(); {
	case tag == "!!null":
		return kindNull
	case tag == "!!bool" && (node.Value == "true" || node.Value == "false"):
		return kindBool
	case tag == "!!int" && plainInt.MatchString(node.Value):
		return kindInt
	case tag == "!!float" && plainFloat.MatchString(node.Value):
		return kindFloat
	case tag == "!!str" && plainWord.MatchString(node.Value):
		return kindStr
	}
	return scalarUnknown
}

// checkLLMMapping refuses an LLM node mapping the Worker has no field for.
func checkLLMMapping(nodeType string, fields map[string]*yaml.Node) error {
	mapping := fields["input_mapping"]
	if nodeType != "llm" || mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key, ok := stringScalar(aliased(mapping.Content[i]))
		if _, known := llmMappedKeys[key]; !ok || known {
			continue
		}
		return definitionRefusal(nodeLabel(fields["id"]), nodeIDText(fields["id"]), "input_mapping."+fieldText(key),
			fmt.Sprintf("an LLM node has no input mapping field %s; it has system, task, chat_history and messages", quoted(key)))
	}
	return nil
}

func checkNodeStateKeys(nodeType string, fields map[string]*yaml.Node, state map[string]struct{}) error {
	undeclared := func(role, field, key string) error {
		if _, ok := state[key]; ok {
			return nil
		}
		if _, ok := builtinStateKeys[key]; ok {
			return nil
		}
		return definitionRefusal(nodeLabel(fields["id"]), nodeIDText(fields["id"]), field,
			fmt.Sprintf("the %s %s is not declared in the pipeline state", role, quoted(key)))
	}
	if _, ok := inputReaders[nodeType]; ok {
		for _, key := range stringItems(fields["input"]) {
			if err := undeclared("input", "input", key); err != nil {
				return err
			}
		}
	}
	if _, ok := outputWriters[nodeType]; ok {
		for _, key := range stringItems(fields["output"]) {
			if key == "chat_history" {
				return definitionRefusal(nodeLabel(fields["id"]), nodeIDText(fields["id"]), "output", `a node can read "chat_history" but cannot write it`)
			}
			if err := undeclared("output", "output", key); err != nil {
				return err
			}
		}
	}
	mapping := fields["input_mapping"]
	if _, ok := mappingReader[nodeType]; !ok || mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		entry := aliased(mapping.Content[i+1])
		if kind, _ := stringScalar(mappingValue(entry, "type")); kind != "variable" {
			continue
		}
		if key, ok := stringScalar(mappingValue(entry, "value")); ok && key != "" {
			if err := undeclared("mapped variable", "input_mapping", key); err != nil {
				return err
			}
		}
	}
	return nil
}

func stringItems(list *yaml.Node) []string {
	if list == nil || list.Kind != yaml.SequenceNode {
		return nil
	}
	items := make([]string, 0, len(list.Content))
	for _, item := range list.Content {
		if text, ok := stringScalar(aliased(item)); ok {
			items = append(items, text)
		}
	}
	return items
}

// mappingValue is the value of key in a mapping, or nil.
func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if aliased(node.Content[i]).Value == key {
			return aliased(node.Content[i+1])
		}
	}
	return nil
}
