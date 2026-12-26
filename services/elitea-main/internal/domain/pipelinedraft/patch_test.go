package pipelinedraft

import (
	"strings"
	"testing"
)

func llmNode(id, transition string) map[string]any {
	return map[string]any{
		"id": id, "type": "llm", "input": []any{"text"}, "output": []any{"out"}, "transition": transition,
		"input_mapping": map[string]any{"task": map[string]any{"type": "fstring", "value": "Say {text}"}},
	}
}

func patchDoc() *Doc {
	return &Doc{
		Name: "p", Trigger: "chat",
		State: map[string]any{"text": map[string]any{"type": "str", "value": "hi"}, "out": "str"},
		Nodes: []map[string]any{llmNode("first", "END")},
	}
}

func TestApplyNodePatchUpsertsAndLeavesTheDocumentAlone(t *testing.T) {
	doc := patchDoc()
	result := ApplyNodePatch(doc, nil, []any{llmNode("second", "END"), llmNode("first", "second")})
	if len(result.Errors)+len(result.NodeErrors) != 0 {
		t.Fatalf("errors: %v %v", result.Errors, result.NodeErrors)
	}
	if got := strings.Join(result.AppliedIDs, ","); got != "second,first" {
		t.Fatalf("applied = %s", got)
	}
	if len(result.Nodes) != 2 || result.Nodes[0]["id"] != "first" || result.Nodes[0]["transition"] != "second" || result.Nodes[1]["id"] != "second" {
		t.Fatalf("nodes = %v", result.Nodes)
	}
	if len(doc.Nodes) != 1 || doc.Nodes[0]["transition"] != "END" {
		t.Fatalf("the document was changed: %v", doc.Nodes)
	}
}

func TestApplyNodePatchRefusesWhatTheBuilderRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		batch []any
		want  string
	}{
		"not an object":    {[]any{"x"}, "must be an object"},
		"bad id":           {[]any{map[string]any{"id": "a b", "type": "llm"}}, "invalid id"},
		"type not allowed": {[]any{map[string]any{"id": "x", "type": "loop"}}, "unsupported node type"},
		"undeclared input": {[]any{map[string]any{"id": "x", "type": "llm", "input": []any{"nope"}, "output": []any{"out"}, "transition": "END",
			"input_mapping": map[string]any{"task": map[string]any{"type": "fixed", "value": "t"}}}}, "not declared"},
	} {
		t.Run(name, func(t *testing.T) {
			result := ApplyNodePatch(patchDoc(), nil, tc.batch)
			all := strings.Join(append(append([]string{}, result.Errors...), result.NodeErrors...), "; ")
			if !strings.Contains(all, tc.want) {
				t.Fatalf("errors = %q, want %q", all, tc.want)
			}
		})
	}
}

func TestApplyNodePatchRefusesAPauseNodeOnAScheduledPipeline(t *testing.T) {
	doc := patchDoc()
	doc.Trigger = "schedule"
	result := ApplyNodePatch(doc, nil, []any{map[string]any{"id": "ask", "type": "hitl"}})
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0], "not allowed on schedule") {
		t.Fatalf("errors = %v", result.Errors)
	}
}
