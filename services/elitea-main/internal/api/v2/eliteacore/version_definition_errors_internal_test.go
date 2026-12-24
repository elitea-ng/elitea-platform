package eliteacore

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

// Issue 4245: a refusal of the definition rules is reported with its code, its
// sentence, and the node, the field and the reason apart; a definition the
// rules accept reports nothing.
func TestDefinitionErrorEntriesCarryTheNodeTheFieldAndTheReason(t *testing.T) {
	const pipeline = `state:
  text: {type: str, value: hello}
  out: {type: str}
entry_point: echo
nodes:
- id: echo
  type: llm
  input: [text, not_declared]
  input_mapping:
    system: {type: fixed, value: Repeat the text.}
  output: [out]
  transition: END
`
	entries := definitionErrorEntries(pipelinelimits.CheckDefinition(pipeline))
	if len(entries) != 1 {
		t.Fatalf("entries = %v, want exactly one", entries)
	}
	entry := entries[0]
	if entry["code"] != pipelinelimits.CodeDefinitionInvalid || entry["node"] != "echo" || entry["field"] != "input" {
		t.Fatalf("entry = %v, want code %s, node echo, field input", entry, pipelinelimits.CodeDefinitionInvalid)
	}
	if entry["reason"] != `the input "not_declared" is not declared in the pipeline state` {
		t.Fatalf("reason = %v", entry["reason"])
	}
	if message, _ := entry["message"].(string); message == "" {
		t.Fatal("the entry has no sentence")
	}
	if got := definitionErrorEntries(pipelinelimits.CheckDefinition("state: {}\nnodes: []\n")); len(got) != 0 {
		t.Fatalf("an accepted definition reported %v", got)
	}
}
