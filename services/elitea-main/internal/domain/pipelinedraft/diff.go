package pipelinedraft

import (
	"sort"
	"strings"
)

// EdgeRef is one edge of the graph: the node it leaves, the node it enters
// (or END) and, for a route or a branch, its name.
type EdgeRef struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
}

// NodeChange names the top-level fields of a node that differ.
type NodeChange struct {
	ID     string   `json:"id"`
	Fields []string `json:"fields"`
}

// AttachmentRef is a toolkit, an MCP server, an agent or a pipeline that a
// node attaches.
type AttachmentRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// StructuralDiff is the difference between two pipeline documents by node id.
// The YAML diff stays the record of what is saved; this is the reading aid.
// One function makes it for an Edit with AI draft and for version compare.
type StructuralDiff struct {
	NodesAdded     []string     `json:"nodes_added"`
	NodesRemoved   []string     `json:"nodes_removed"`
	NodesChanged   []NodeChange `json:"nodes_changed"`
	EdgesAdded     []EdgeRef    `json:"edges_added"`
	EdgesRemoved   []EdgeRef    `json:"edges_removed"`
	EntryPointFrom string       `json:"entry_point_from,omitempty"`
	EntryPointTo   string       `json:"entry_point_to,omitempty"`
	StateAdded     []string     `json:"state_added"`
	StateRemoved   []string     `json:"state_removed"`
	// StateChanged names the state variables whose declaration (type, default
	// or reducer) changed.
	StateChanged     []string        `json:"state_changed"`
	AttachmentsAdded []AttachmentRef `json:"attachments_added"`
}

func nodeID(node map[string]any) string {
	id, _ := node["id"].(string)
	return id
}

func nodesByID(doc *Doc) (map[string]map[string]any, []string) {
	byID := map[string]map[string]any{}
	var order []string
	if doc == nil {
		return byID, order
	}
	for _, node := range doc.Nodes {
		id := nodeID(node)
		if _, dup := byID[id]; dup {
			continue
		}
		byID[id] = node
		order = append(order, id)
	}
	return byID, order
}

// Edges lists the edges a node leaves: its transition, the routes it owns, the
// default of a router, the nodes of a branch list and the worker of a map.
func Edges(node map[string]any) []EdgeRef {
	from := nodeID(node)
	var edges []EdgeRef
	if to, ok := node["transition"].(string); ok && to != "" {
		edges = append(edges, EdgeRef{From: from, To: to})
	}
	switch routes := node["routes"].(type) {
	case map[string]any:
		keys := make([]string, 0, len(routes))
		for key := range routes {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if to, ok := routes[key].(string); ok && to != "" {
				edges = append(edges, EdgeRef{From: from, To: to, Label: key})
			}
		}
	case []any:
		for _, item := range routes {
			if to, ok := item.(string); ok && to != "" {
				edges = append(edges, EdgeRef{From: from, To: to, Label: "route"})
			}
		}
	}
	if to, ok := node["default_output"].(string); ok && to != "" {
		edges = append(edges, EdgeRef{From: from, To: to, Label: "default_output"})
	}
	if branches, ok := node["branches"].([]any); ok {
		for _, item := range branches {
			if branch, ok := item.(map[string]any); ok {
				if to, _ := branch["node"].(string); to != "" {
					edges = append(edges, EdgeRef{From: from, To: to, Label: "branch"})
				}
			}
		}
	}
	if to, ok := node["worker"].(string); ok && to != "" {
		edges = append(edges, EdgeRef{From: from, To: to, Label: "worker"})
	}
	if targets, ok := node["nodes"].([]any); ok {
		for _, item := range targets {
			if to, ok := item.(string); ok && to != "" {
				edges = append(edges, EdgeRef{From: from, To: to, Label: "nodes"})
			}
		}
	}
	return edges
}

func edgeSet(doc *Doc) map[EdgeRef]struct{} {
	set := map[EdgeRef]struct{}{}
	if doc == nil {
		return set
	}
	for _, node := range doc.Nodes {
		for _, edge := range Edges(node) {
			set[edge] = struct{}{}
		}
	}
	return set
}

func sortedEdges(edges []EdgeRef) []EdgeRef {
	sort.Slice(edges, func(i, j int) bool {
		a, b := edges[i], edges[j]
		if a.From != b.From {
			return a.From < b.From
		}
		if a.To != b.To {
			return a.To < b.To
		}
		return a.Label < b.Label
	})
	return edges
}

// Attachments lists what the nodes of a document attach: a toolkit or MCP
// server by name, an agent or a pipeline by its alias.
func Attachments(doc *Doc) map[AttachmentRef]struct{} {
	set := map[AttachmentRef]struct{}{}
	if doc == nil {
		return set
	}
	for _, node := range doc.Nodes {
		nodeType, _ := node["type"].(string)
		switch nodeType {
		case "toolkit", "mcp":
			if name, _ := node["toolkit_name"].(string); name != "" {
				set[AttachmentRef{Kind: nodeType, Name: name}] = struct{}{}
			}
		case "llm":
			// An llm node attaches a toolkit by the alias keys of tool_names.
			for alias := range ToolNames(node) {
				set[AttachmentRef{Kind: "toolkit", Name: alias}] = struct{}{}
			}
		case "agent":
			if name, _ := node["tool"].(string); name != "" {
				set[AttachmentRef{Kind: "agent", Name: name}] = struct{}{}
			}
		}
	}
	return set
}

// Diff compares a base document with a draft. A nil base is an empty pipeline,
// so a new draft lists everything as added.
func Diff(base, draft *Doc) StructuralDiff {
	diff := StructuralDiff{
		NodesAdded: []string{}, NodesRemoved: []string{}, NodesChanged: []NodeChange{},
		EdgesAdded: []EdgeRef{}, EdgesRemoved: []EdgeRef{},
		StateAdded: []string{}, StateRemoved: []string{}, StateChanged: []string{}, AttachmentsAdded: []AttachmentRef{},
	}
	baseNodes, baseOrder := nodesByID(base)
	draftNodes, draftOrder := nodesByID(draft)
	for _, id := range draftOrder {
		old, existed := baseNodes[id]
		if !existed {
			diff.NodesAdded = append(diff.NodesAdded, id)
			continue
		}
		if fields := changedFields(old, draftNodes[id]); len(fields) > 0 {
			diff.NodesChanged = append(diff.NodesChanged, NodeChange{ID: id, Fields: fields})
		}
	}
	for _, id := range baseOrder {
		if _, kept := draftNodes[id]; !kept {
			diff.NodesRemoved = append(diff.NodesRemoved, id)
		}
	}
	before, after := edgeSet(base), edgeSet(draft)
	for edge := range after {
		if _, had := before[edge]; !had {
			diff.EdgesAdded = append(diff.EdgesAdded, edge)
		}
	}
	for edge := range before {
		if _, kept := after[edge]; !kept {
			diff.EdgesRemoved = append(diff.EdgesRemoved, edge)
		}
	}
	sortedEdges(diff.EdgesAdded)
	sortedEdges(diff.EdgesRemoved)
	if base != nil && draft != nil && base.EntryPoint != draft.EntryPoint {
		diff.EntryPointFrom, diff.EntryPointTo = base.EntryPoint, draft.EntryPoint
	}
	diff.StateAdded, diff.StateRemoved = keyDifference(base, draft)
	diff.StateChanged = stateChanged(base, draft)
	oldAttachments := Attachments(base)
	for attachment := range Attachments(draft) {
		if _, had := oldAttachments[attachment]; !had {
			diff.AttachmentsAdded = append(diff.AttachmentsAdded, attachment)
		}
	}
	sort.Slice(diff.AttachmentsAdded, func(i, j int) bool {
		a, b := diff.AttachmentsAdded[i], diff.AttachmentsAdded[j]
		return a.Kind+"\x00"+a.Name < b.Kind+"\x00"+b.Name
	})
	return diff
}

func changedFields(before, after map[string]any) []string {
	seen := map[string]struct{}{}
	var fields []string
	for key, value := range before {
		seen[key] = struct{}{}
		if other, ok := after[key]; !ok || !JSONEqual(value, other) {
			fields = append(fields, key)
		}
	}
	for key := range after {
		if _, done := seen[key]; !done {
			fields = append(fields, key)
		}
	}
	sort.Strings(fields)
	return fields
}

func keyDifference(base, draft *Doc) (added, removed []string) {
	added, removed = []string{}, []string{}
	var before, after map[string]any
	if base != nil {
		before = base.State
	}
	if draft != nil {
		after = draft.State
	}
	for key := range after {
		if _, had := before[key]; !had {
			added = append(added, key)
		}
	}
	for key := range before {
		if _, kept := after[key]; !kept {
			removed = append(removed, key)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

func stateChanged(base, draft *Doc) []string {
	changed := []string{}
	if base == nil || draft == nil {
		return changed
	}
	for name, after := range draft.State {
		if before, had := base.State[name]; had && !JSONEqual(before, after) {
			changed = append(changed, name)
		}
	}
	sort.Strings(changed)
	return changed
}

// ToolNames reads the tool_names of an llm node: toolkit alias to its tools.
func ToolNames(node map[string]any) map[string][]string {
	out := map[string][]string{}
	raw, _ := node["tool_names"].(map[string]any)
	for alias, list := range raw {
		var tools []string
		if items, ok := list.([]any); ok {
			for _, item := range items {
				if tool, ok := item.(string); ok {
					tools = append(tools, tool)
				}
			}
		}
		sort.Strings(tools)
		out[alias] = tools
	}
	return out
}

// ValueOf is the part of a document an issue is about: the field of a node, the
// whole node when no field is named, or the state and the entry point when no
// node is. A missing part is nil.
func ValueOf(doc *Doc, nodeID, field string) any {
	if doc == nil {
		return nil
	}
	if nodeID == "" {
		return map[string]any{"state": doc.State, "entry_point": doc.EntryPoint}
	}
	node := NodeByID(doc, nodeID)
	if node == nil {
		return nil
	}
	if field == "" {
		return node
	}
	// A field can name a part of a field ("input_mapping.task"): the whole
	// top-level field is what must be the same.
	if cut := strings.IndexAny(field, ".["); cut > 0 {
		field = field[:cut]
	}
	return node[field]
}
