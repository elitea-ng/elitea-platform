package pipelinelimits_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

func echoPipeline(state, mapping, input, output string) string {
	return fmt.Sprintf(`state:
  text: {type: str, value: hello}
  out: {type: str}
%sentry_point: echo
nodes:
- id: echo
  type: llm
  input: [%s]
  input_mapping:
    system: {type: fixed, value: Repeat the text.}
    task: {type: fstring, value: "Text: {text}"}
%s  output: [%s]
  transition: END
`, state, input, mapping, output)
}

// Issue #4245: a run of a definition the Worker refuses is refused at the
// start, and the message names the state variable or the node and the reason.
// The same definition can still be saved.
func TestCheckStartNamesWhatTheWorkerWouldRefuse(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml string
		want string
	}{
		"dict default is text":      {echoPipeline("  extra: {type: dict, value: ''}\n", "", "text", "out"), `State variable "extra": the default value is not of the type dict`},
		"json is dict":              {echoPipeline("  extra: {type: json, value: []}\n", "", "text", "out"), `State variable "extra": the default value is not of the type dict`},
		"int default is text":       {echoPipeline("  n: {type: int, value: '3'}\n", "", "text", "out"), `State variable "n": the default value is not of the type int`},
		"unknown mapping field":     {echoPipeline("", "    page_title: {type: fixed, value: null}\n", "text", "out"), `Node "echo": an LLM node has no input mapping field "page_title"`},
		"undeclared input":          {echoPipeline("", "", "text, not_declared", "out"), `Node "echo": the input "not_declared" is not declared in the pipeline state`},
		"undeclared output":         {echoPipeline("", "", "text", "out, not_declared_out"), `Node "echo": the output "not_declared_out" is not declared in the pipeline state`},
		"undeclared mapped value":   {echoPipeline("", "    messages: {type: variable, value: other}\n", "text", "out"), `Node "echo": the mapped variable "other" is not declared in the pipeline state`},
		"chat history is read only": {echoPipeline("", "", "text", "chat_history"), `Node "echo": a node can read "chat_history" but cannot write it`},
	} {
		t.Run(name, func(t *testing.T) {
			api := pipelinelimits.Refusal(pipelinelimits.CheckStart(tc.yaml, nil))
			if api == nil || api.Code != pipelinelimits.CodeDefinitionInvalid || api.Status != http.StatusUnprocessableEntity {
				t.Fatalf("CheckStart = %v, want a %s refusal", api, pipelinelimits.CodeDefinitionInvalid)
			}
			if !strings.HasPrefix(api.Message, tc.want) {
				t.Fatalf("message = %q, want it to start with %q", api.Message, tc.want)
			}
			if err := pipelinelimits.Check(tc.yaml); err != nil {
				t.Fatalf("the save is refused: %v", err)
			}
		})
	}
}

func TestCheckStartAdmitsWhatTheWorkerAdmits(t *testing.T) {
	for name, yaml := range map[string]string{
		"base": echoPipeline("", "", "text", "out"),
		"defaults of their type": echoPipeline(
			"  a: {type: dict, value: {}}\n  b: {type: list, value: []}\n  c: {type: float, value: 1}\n  d: {type: number, value: 2}\n  e: {type: bool, value: false}\n  f: {type: dict}\n  g: {type: dict, value: null}\n  h: dict\n  i: {type: str, value: 2026-01-02}\n",
			"", "text", "out"),
		"built-in keys": echoPipeline("", "    chat_history: {type: variable, value: chat_history}\n", "text, input, chat_history", "out, messages"),
		"node errors":   echoPipeline("", "", "text, node_errors", "out"),
		"map worker": `state:
  pages: list
  results: list
entry_point: each
nodes:
- id: each
  type: map
  source: pages
  output: results
  item: page
  worker: read
  transition: END
- id: read
  type: llm
  input: [page]
  input_mapping:
    task: {type: variable, value: page}
  output: [answer]
`,
	} {
		t.Run(name, func(t *testing.T) {
			api := pipelinelimits.Refusal(pipelinelimits.CheckStart(yaml, nil))
			if api != nil && api.Code == pipelinelimits.CodeDefinitionInvalid {
				t.Fatalf("refused: %s", api.Message)
			}
		})
	}
}
