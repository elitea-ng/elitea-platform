package pipelinedraft

import (
	"errors"
	"regexp"
	"sort"
)

// FromDefinition builds the canonical document of a draft from the structured
// answer of the model (the PipelineDefinition schema): the state, the entry
// point, the nodes and the static interrupts. The model never writes the YAML;
// RenderCanonicalYAML does.
func FromDefinition(definition map[string]any, trigger string) (*Doc, error) {
	if definition == nil {
		return nil, errors.New("the pipeline definition is empty")
	}
	doc := &Doc{Trigger: trigger, State: map[string]any{}, Nodes: []map[string]any{}}
	if doc.Trigger == "" {
		doc.Trigger = "chat"
	}
	if state, ok := definition["state"].(map[string]any); ok {
		doc.State = NormalizeMap(state)
	}
	doc.EntryPoint, _ = definition["entry_point"].(string)
	nodes, _ := definition["nodes"].([]any)
	for _, item := range nodes {
		node, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("every node must be an object")
		}
		doc.Nodes = append(doc.Nodes, NormalizeMap(node))
	}
	doc.InterruptBefore = stringList(definition["interrupt_before"])
	doc.InterruptAfter = stringList(definition["interrupt_after"])
	return doc, nil
}

func stringList(raw any) []string {
	items, _ := raw.([]any)
	var out []string
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

var secretReferencePattern = regexp.MustCompile(`\{\{\s*secret\.([A-Za-z0-9_.-]{1,128})\s*\}\}`)

// SecretReferences lists, sorted and once each, the names of the secrets that
// the text of a document refers to as {{secret.NAME}}.
func SecretReferences(value any) []string {
	found := map[string]struct{}{}
	collectSecretReferences(value, found)
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func collectSecretReferences(value any, found map[string]struct{}) {
	switch typed := value.(type) {
	case string:
		for _, match := range secretReferencePattern.FindAllStringSubmatch(typed, -1) {
			found[match[1]] = struct{}{}
		}
	case map[string]any:
		for _, item := range typed {
			collectSecretReferences(item, found)
		}
	case []any:
		for _, item := range typed {
			collectSecretReferences(item, found)
		}
	case []map[string]any:
		for _, item := range typed {
			collectSecretReferences(item, found)
		}
	}
}

// SecretRef is a {{secret.NAME}} reference a node (or the state, as "state")
// makes.
type SecretRef struct{ NodeID, Name string }

// NewSecretRefs lists the references the draft makes that the base did not make
// from the same node, in document order. A reference the model leaves in a
// node it did not change is not new.
func NewSecretRefs(base, draft *Doc) []SecretRef {
	var refs []SecretRef
	baseNodes, _ := nodesByID(base)
	for _, node := range draft.Nodes {
		had := map[string]struct{}{}
		for _, name := range SecretReferences(baseNodes[nodeID(node)]) {
			had[name] = struct{}{}
		}
		for _, name := range SecretReferences(node) {
			if _, known := had[name]; !known {
				refs = append(refs, SecretRef{NodeID: nodeID(node), Name: name})
			}
		}
	}
	var before any
	if base != nil {
		before = base.State
	}
	had := map[string]struct{}{}
	for _, name := range SecretReferences(before) {
		had[name] = struct{}{}
	}
	for _, name := range SecretReferences(draft.State) {
		if _, known := had[name]; !known {
			refs = append(refs, SecretRef{NodeID: "state", Name: name})
		}
	}
	return refs
}
