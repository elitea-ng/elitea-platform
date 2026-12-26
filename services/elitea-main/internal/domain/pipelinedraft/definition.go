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
