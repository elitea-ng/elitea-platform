package pipelinedraft

import (
	"fmt"
	"sort"

	"gopkg.in/yaml.v3"
)

// DefaultScopeBudget is how many bytes of pipeline YAML go to the model whole.
// A larger pipeline goes as a skeleton plus the selected nodes. 48 KiB is the
// first value (ADR-0037 amendment 1, decision 5); see scripts/pipeline-scope
// for how to measure a better one.
const DefaultScopeBudget = 48 * 1024

// Scope is what the model is shown of a pipeline.
type Scope struct {
	// Whole is true when the whole definition goes to the model.
	Whole bool
	// Full are the nodes shown in full, in document order.
	Full []string
	// Total is the number of nodes of the pipeline.
	Total int
}

// Summary is the line people read: "scope: 9 of 61 nodes".
func (s Scope) Summary() string {
	return fmt.Sprintf("scope: %d of %d nodes", len(s.Full), s.Total)
}

// Allowed is the set of node ids an operation may name; nil for the whole
// pipeline.
func (s Scope) Allowed() map[string]struct{} {
	if s.Whole {
		return nil
	}
	set := make(map[string]struct{}, len(s.Full))
	for _, id := range s.Full {
		set[id] = struct{}{}
	}
	return set
}

// ScopeVerdict is the outcome of choosing a scope.
type ScopeVerdict int

// The outcomes of ChooseScope.
const (
	ScopeChosen ScopeVerdict = iota
	// ScopeNeedsSelection: the pipeline is over the budget and no selected node
	// is in it, so nothing can be chosen.
	ScopeNeedsSelection
	// ScopeTooLarge: the selected nodes alone are over the budget.
	ScopeTooLarge
)

// ChooseScope decides what the model sees. size is the byte length of the
// pipeline's YAML. Over the budget, the selected nodes and the nodes one step
// from them (a node they lead to, or that leads to them) go in full, and the
// text that goes in full is held to the budget as well: when the neighbours
// do not fit they are left out, and when the selected nodes alone do not fit
// nothing is sent. The selected ids that are not in the pipeline are dropped.
func ChooseScope(doc *Doc, size, budget int, selected []string) (Scope, ScopeVerdict) {
	var scope Scope
	byID, order := nodesByID(doc)
	scope.Total = len(order)
	if size <= budget {
		scope.Whole, scope.Full = true, order
		return scope, ScopeChosen
	}
	chosen := map[string]struct{}{}
	for _, id := range selected {
		if _, exists := byID[id]; exists {
			chosen[id] = struct{}{}
		}
	}
	if len(chosen) == 0 {
		return scope, ScopeNeedsSelection
	}
	near := map[string]struct{}{}
	for id := range chosen {
		near[id] = struct{}{}
		for _, edge := range Edges(byID[id]) {
			near[edge.To] = struct{}{}
		}
	}
	for _, id := range order {
		for _, edge := range Edges(byID[id]) {
			if _, hit := chosen[edge.To]; hit {
				near[id] = struct{}{}
			}
		}
	}
	fullBytes := func(ids map[string]struct{}) int {
		total := 0
		for id := range ids {
			if node, ok := byID[id]; ok {
				total += len(NodeYAML(node))
			}
		}
		return total
	}
	pick := near
	if fullBytes(pick) > budget {
		pick = chosen
	}
	if fullBytes(pick) > budget {
		return scope, ScopeTooLarge
	}
	for _, id := range order {
		if _, in := pick[id]; in {
			scope.Full = append(scope.Full, id)
		}
	}
	return scope, ScopeChosen
}

// SkeletonLine is a node the model sees without its content: the id, the type
// and where it leads.
func SkeletonLine(node map[string]any) string {
	nodeType, _ := node["type"].(string)
	line := fmt.Sprintf("%s (%s)", nodeID(node), nodeType)
	edges := Edges(node)
	targets := make([]string, 0, len(edges))
	for _, edge := range edges {
		targets = append(targets, edge.To)
	}
	sort.Strings(targets)
	if len(targets) > 0 {
		line += " -> " + joinComma(targets)
	}
	return line
}

func joinComma(items []string) string {
	out := ""
	for at, item := range items {
		if at > 0 {
			out += ", "
		}
		out += item
	}
	return out
}

// NodeYAML is one node as the model reads it: the same text a person sees in
// the YAML, with the keys in sorted order.
func NodeYAML(node map[string]any) string {
	encoded, err := yaml.Marshal(node)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// StateYAML is the state block of a document.
func StateYAML(doc *Doc) string {
	encoded, err := yaml.Marshal(doc.State)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// NodeIDs lists the node ids of a document in document order.
func NodeIDs(doc *Doc) []string {
	_, order := nodesByID(doc)
	return order
}

// NodeByID finds a node of a document.
func NodeByID(doc *Doc, id string) map[string]any {
	byID, _ := nodesByID(doc)
	return byID[id]
}
