package pipelinedraft

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

// ReachItem is one thing a draft adds to what the pipeline can do. The server
// computes the list from the node types and from the difference between the
// base and the draft. The model's words do not enter it, so the model cannot
// mark an item safe. Each item needs the person's acknowledgement before the
// draft is applied to the editor.
type ReachItem struct {
	// ID is a stable key for the acknowledgement: kind, node and change.
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Change   string   `json:"change"`
	NodeID   string   `json:"node_id"`
	NodeType string   `json:"node_type,omitempty"`
	Summary  string   `json:"summary"`
	Detail   string   `json:"detail,omitempty"`
	Edge     *EdgeRef `json:"edge,omitempty"`
}

// ReachOptions carries what the document alone cannot say.
type ReachOptions struct {
	// ChildKind says whether the alias of an `agent` node names a saved agent
	// ("agent") or a saved pipeline ("pipeline"). Nil, or an empty answer,
	// reads as "agent".
	ChildKind func(alias string) string
}

// reachKinds are the node types that act with the project's reach.
var reachKinds = map[string]string{
	"code": "code", "http": "http", "db": "db", "mcp": "mcp", "toolkit": "toolkit", "agent": "agent",
}

// Reach lists every added or changed code, http, db, MCP, toolkit and child
// agent or pipeline node of the draft, in the order of the draft, and with a
// child node the composition edge it creates when the child is new to the
// pipeline. A nil base is an empty pipeline.
func Reach(base, draft *Doc, opts ReachOptions) []ReachItem {
	items := []ReachItem{}
	if draft == nil {
		return items
	}
	baseNodes, _ := nodesByID(base)
	oldChildren := map[string]struct{}{}
	for attachment := range Attachments(base) {
		if attachment.Kind == "agent" {
			oldChildren[attachment.Name] = struct{}{}
		}
	}
	for _, node := range draft.Nodes {
		id := nodeID(node)
		nodeType, _ := node["type"].(string)
		kind, relevant := reachKinds[nodeType]
		if !relevant {
			continue
		}
		change := "added"
		if old, existed := baseNodes[id]; existed {
			if reflect.DeepEqual(old, node) {
				continue
			}
			change = "changed"
		}
		if nodeType == "agent" && opts.ChildKind != nil {
			alias, _ := node["tool"].(string)
			if childKind := opts.ChildKind(alias); childKind == "pipeline" {
				kind = "pipeline"
			}
		}
		items = append(items, ReachItem{
			ID: fmt.Sprintf("%s:%s:%s", "node", id, change), Kind: kind, Change: change,
			NodeID: id, NodeType: nodeType, Summary: reachSummary(kind, id, change), Detail: reachDetail(nodeType, node),
		})
		if nodeType != "agent" {
			continue
		}
		alias, _ := node["tool"].(string)
		if _, known := oldChildren[alias]; alias == "" || known {
			continue
		}
		oldChildren[alias] = struct{}{}
		items = append(items, ReachItem{
			ID: fmt.Sprintf("edge:%s:%s", id, alias), Kind: "edge", Change: "added", NodeID: id, NodeType: nodeType,
			Summary: fmt.Sprintf("The pipeline can now run %s. Saving the pipeline needs the delegation grant for this link.", alias),
			Edge:    &EdgeRef{From: id, To: alias},
		})
	}
	return items
}

func reachSummary(kind, id, change string) string {
	what := map[string]string{
		"code":     "runs code in the sandbox",
		"http":     "calls an HTTP action of the project",
		"db":       "runs SQL against a database action of the project",
		"mcp":      "calls a tool of an MCP server",
		"toolkit":  "calls a tool of a toolkit",
		"agent":    "runs a saved agent",
		"pipeline": "runs a saved pipeline",
	}[kind]
	verb := "Adds"
	if change == "changed" {
		verb = "Changes"
	}
	return fmt.Sprintf("%s the node %s, which %s.", verb, id, what)
}

// reachDetail is what the node does with its reach, so a person can decide. A
// code node is shown in full: its language and its whole code.
func reachDetail(nodeType string, node map[string]any) string {
	field := func(key string) string {
		value, _ := node[key].(string)
		return value
	}
	switch nodeType {
	case "code":
		return "language: " + field("language") + "\ncode:\n" + codeText(node["code"])
	case "toolkit", "mcp":
		return fmt.Sprintf("toolkit: %s\ntool: %s", field("toolkit_name"), field("tool"))
	case "agent":
		return "agent or pipeline: " + field("tool")
	case "http", "db":
		return "operation: " + field("operation")
	}
	return ""
}

// codeText is the code of a code node as written: the value of a fixed or
// fstring mapping, a plain string, or the JSON of anything else.
func codeText(raw any) string {
	switch typed := raw.(type) {
	case string:
		return typed
	case map[string]any:
		if value, ok := typed["value"].(string); ok {
			return value
		}
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(encoded))
}
