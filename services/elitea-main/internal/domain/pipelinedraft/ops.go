package pipelinedraft

import (
	"fmt"
	"sort"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

// MaxChangedNodes is how many nodes one Edit with AI draft may touch.
const MaxChangedNodes = 16

// MaxOperations is how many operations one answer may hold. It is checked
// before any is applied, so a long list costs nothing.
const MaxOperations = 64

// Operation is one change of an Edit with AI draft, as the model wrote it.
type Operation struct {
	Op          string         `json:"op"`
	NodeID      string         `json:"node_id,omitempty"`
	Node        map[string]any `json:"node,omitempty"`
	Set         map[string]any `json:"set,omitempty"`
	Unset       []string       `json:"unset,omitempty"`
	To          string         `json:"to,omitempty"`
	Label       string         `json:"label,omitempty"`
	Name        string         `json:"name,omitempty"`
	Declaration *Declaration   `json:"declaration,omitempty"`
}

// Declaration is the type and default of a state variable of `set_state`.
type Declaration struct {
	Type  string `json:"type"`
	Value any    `json:"value,omitempty"`
}

// The op names.
const (
	OpAddNode       = "add_node"
	OpUpdateNode    = "update_node"
	OpRemoveNode    = "remove_node"
	OpSetEdge       = "set_edge"
	OpSetEntryPoint = "set_entry_point"
	OpSetState      = "set_state"
)

// OpIssue is an operation the server refused. Rule is one of the R_ codes.
type OpIssue struct {
	Rule    string
	NodeID  string
	Field   string
	Message string
}

// The codes of a refused operation.
const (
	RuleOpInvalid     = "R_OP_INVALID"
	RuleOutOfScope    = "R_OUT_OF_SCOPE"
	RuleTooManyEdits  = "R_TOO_MANY_CHANGES"
	RuleNodeNotAdded  = "R_NODE_TYPE_NOT_ALLOWED"
	RuleNodeNotFound  = "R_NODE_NOT_FOUND"
	RuleNodeDuplicate = "R_NODE_DUPLICATE"
)

// refusedTypes are the node types the model may neither add nor edit: each
// needs an existing, enabled admin rule that a draft cannot create.
var refusedTypes = map[string]struct{}{"http": {}, "db": {}}

// TypeRefusedForModel reports a node type the model may not write.
func TypeRefusedForModel(nodeType string) bool {
	_, refused := refusedTypes[nodeType]
	return refused
}

// ApplyOperations applies the operations to a copy of base, in order, and
// answers the new document, the ids of the nodes it touched and the operations
// it refused. base is never changed, and a node no operation names is carried
// over as it was, so it renders as it did. allowed is the set of node ids the
// model saw in full; nil means every node.
func ApplyOperations(base *Doc, ops []Operation, allowed map[string]struct{}) (*Doc, []string, []OpIssue) {
	doc := copyDoc(base)
	var issues []OpIssue
	if len(ops) > MaxOperations {
		return doc, nil, []OpIssue{{Rule: RuleTooManyEdits, Field: "operations",
			Message: fmt.Sprintf("the answer holds %d operations; at most %d are applied at once", len(ops), MaxOperations)}}
	}
	// A node added by this answer was written by the model, so the answer may
	// wire it even when the pipeline was sent as a skeleton.
	addedHere := map[string]struct{}{}
	touched := map[string]struct{}{}
	touch := func(id string) { touched[id] = struct{}{} }
	refuse := func(rule, node, field, format string, args ...any) {
		issues = append(issues, OpIssue{Rule: rule, NodeID: node, Field: field, Message: fmt.Sprintf(format, args...)})
	}
	index := func(id string) int {
		for at, node := range doc.Nodes {
			if nodeID(node) == id {
				return at
			}
		}
		return -1
	}
	inScope := func(id string) bool {
		if allowed == nil {
			return true
		}
		if _, ok := addedHere[id]; ok {
			return true
		}
		_, ok := allowed[id]
		return ok
	}
	for at, op := range ops {
		field := fmt.Sprintf("operations[%d]", at)
		switch op.Op {
		case OpAddNode:
			id := nodeID(op.Node)
			nodeType, _ := op.Node["type"].(string)
			switch {
			case op.Node == nil || id == "":
				refuse(RuleOpInvalid, "", field, "add_node needs a node with an id")
			case TypeRefusedForModel(nodeType):
				refuse(RuleNodeNotAdded, id, field, "a draft cannot add a %s node; add it in the editor", nodeType)
			case index(id) >= 0:
				refuse(RuleNodeDuplicate, id, field, "the node %q exists already; use update_node", id)
			default:
				doc.Nodes = append(doc.Nodes, NormalizeMap(copyMap(op.Node)))
				addedHere[id] = struct{}{}
				touch(id)
			}
		case OpUpdateNode:
			at := index(op.NodeID)
			switch {
			case at < 0:
				refuse(RuleNodeNotFound, op.NodeID, field, "the node %q does not exist", op.NodeID)
			case !inScope(op.NodeID):
				refuse(RuleOutOfScope, op.NodeID, field, "the node %q was not shown in full", op.NodeID)
			case TypeRefusedForModel(fmt.Sprint(doc.Nodes[at]["type"])) || TypeRefusedForModel(fmt.Sprint(op.Set["type"])):
				refuse(RuleNodeNotAdded, op.NodeID, field, "a draft cannot change an http or db node; change it in the editor")
			case op.Set["id"] != nil && op.Set["id"] != op.NodeID:
				refuse(RuleOpInvalid, op.NodeID, field, "update_node cannot rename a node")
			default:
				node := copyMap(doc.Nodes[at])
				for key, value := range op.Set {
					node[key] = copyValue(value)
				}
				for _, key := range op.Unset {
					if key != "id" {
						delete(node, key)
					}
				}
				doc.Nodes[at] = NormalizeMap(node)
				touch(op.NodeID)
			}
		case OpRemoveNode:
			at := index(op.NodeID)
			switch {
			case at < 0:
				refuse(RuleNodeNotFound, op.NodeID, field, "the node %q does not exist", op.NodeID)
			case !inScope(op.NodeID):
				refuse(RuleOutOfScope, op.NodeID, field, "the node %q was not shown in full", op.NodeID)
			default:
				doc.Nodes = append(doc.Nodes[:at], doc.Nodes[at+1:]...)
				touch(op.NodeID)
			}
		case OpSetEdge:
			at := index(op.NodeID)
			switch {
			case at < 0:
				refuse(RuleNodeNotFound, op.NodeID, field, "the node %q does not exist", op.NodeID)
			case !inScope(op.NodeID):
				refuse(RuleOutOfScope, op.NodeID, field, "the node %q was not shown in full", op.NodeID)
			case op.To == "":
				refuse(RuleOpInvalid, op.NodeID, field, "set_edge needs a target")
			default:
				if message := setEdge(doc.Nodes[at], op); message != "" {
					refuse(RuleOpInvalid, op.NodeID, field, "%s", message)
					continue
				}
				touch(op.NodeID)
			}
		case OpSetEntryPoint:
			if index(op.NodeID) < 0 {
				refuse(RuleNodeNotFound, op.NodeID, field, "the node %q does not exist", op.NodeID)
				continue
			}
			doc.EntryPoint = op.NodeID
		case OpSetState:
			if op.Name == "" || op.Declaration == nil || op.Declaration.Type == "" {
				refuse(RuleOpInvalid, "", field, "set_state needs a name and a declaration with a type")
				continue
			}
			if doc.State == nil {
				doc.State = map[string]any{}
			}
			doc.State[op.Name] = declare(doc.State[op.Name], op.Declaration)
		default:
			refuse(RuleOpInvalid, "", field, "the operation %q is not known", op.Op)
		}
	}
	if len(touched) > MaxChangedNodes {
		refuse(RuleTooManyEdits, "", "operations", "the draft changes %d nodes; at most %d may change at once", len(touched), MaxChangedNodes)
	}
	if len(doc.Nodes) > pipelinelimits.MaxNodes {
		refuse(RuleOpInvalid, "", "operations", "the pipeline would have more than %d nodes", pipelinelimits.MaxNodes)
	}
	ids := make([]string, 0, len(touched))
	for id := range touched {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return doc, ids, issues
}

// setEdge writes one edge into a node. A node type takes only the edge fields
// its worker parser has: a transition, named routes (HITL), or a default
// output (decision and router); anything else is refused.
func setEdge(node map[string]any, op Operation) string {
	nodeType, _ := node["type"].(string)
	switch {
	case op.Label == "" && NodeHasField(nodeType, "transition"):
		node["transition"] = op.To
		return ""
	case op.Label == "":
		return fmt.Sprintf("a %s node has no transition; name the route or use default_output", nodeType)
	case op.Label == "default_output" && NodeHasField(nodeType, "default_output"):
		node["default_output"] = op.To
		return ""
	}
	routes, ok := node["routes"].(map[string]any)
	if !ok || !NodeHasField(nodeType, "routes") {
		return fmt.Sprintf("the node %q has no named routes; set_edge without a label", op.NodeID)
	}
	routes[op.Label] = op.To
	return ""
}

func copyDoc(base *Doc) *Doc {
	clone := *base
	clone.State = copyMap(base.State)
	clone.Nodes = make([]map[string]any, len(base.Nodes))
	for at, node := range base.Nodes {
		clone.Nodes[at] = copyMap(node)
	}
	clone.InterruptBefore = append([]string(nil), base.InterruptBefore...)
	clone.InterruptAfter = append([]string(nil), base.InterruptAfter...)
	clone.PipelineSettings = copyMap(base.PipelineSettings)
	return &clone
}

func copyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = copyValue(value)
	}
	return out
}

func copyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return copyMap(typed)
	case []any:
		out := make([]any, len(typed))
		for at, item := range typed {
			out[at] = copyValue(item)
		}
		return out
	}
	return value
}

// declare writes a declaration over the one a state variable has. A descriptor
// keeps the fields the declaration does not name (the reducer), so a change of
// type or default does not drop them.
func declare(existing any, declaration *Declaration) any {
	if current, ok := existing.(map[string]any); ok {
		merged := copyMap(current)
		merged["type"] = declaration.Type
		if declaration.Value != nil {
			merged["value"] = copyValue(declaration.Value)
		}
		return merged
	}
	if declaration.Value == nil {
		return declaration.Type
	}
	return map[string]any{"type": declaration.Type, "value": copyValue(declaration.Value)}
}
