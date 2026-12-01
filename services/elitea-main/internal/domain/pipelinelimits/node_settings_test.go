package pipelinelimits_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

func readContract(t *testing.T, name string, into any) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test file")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../../../../libs/proto/contracts", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

// The constants, the family table and the refusal texts are the shared
// contract's (libs/proto/contracts/pipeline-node-settings-v1.json).
func TestNodeSettingsMatchTheSharedContract(t *testing.T) {
	var contract struct {
		NodeErrorsKey string              `json:"node_errors_key"`
		Limits        map[string]int64    `json:"limits"`
		Families      map[string][]string `json:"families"`
		PauseFamilies []string            `json:"pause_families"`
		Refusals      map[string]string   `json:"refusals"`
	}
	readContract(t, "pipeline-node-settings-v1.json", &contract)
	want := map[string]int64{
		"min_node_tries":                pipelinelimits.MinNodeTries,
		"max_node_tries":                pipelinelimits.MaxNodeTries,
		"min_wait_between_tries_ms":     pipelinelimits.MinWaitBetweenTriesMs,
		"max_wait_between_tries_ms":     pipelinelimits.MaxWaitBetweenTriesMs,
		"default_wait_between_tries_ms": pipelinelimits.DefaultWaitBetweenTriesMs,
		"min_node_timeout_ms":           pipelinelimits.MinNodeTimeoutMs,
		"max_node_timeout_ms":           pipelinelimits.MaxNodeTimeoutMs,
		"max_http_timeout_ms":           pipelinelimits.MaxHTTPTimeoutMs,
		"max_db_timeout_ms":             pipelinelimits.MaxDBTimeoutMs,
		"max_node_errors":               pipelinelimits.MaxNodeErrors,
		"max_node_error_entry_bytes":    pipelinelimits.MaxNodeErrorEntryBytes,
		"max_node_error_object_bytes":   pipelinelimits.MaxNodeErrorObjectBytes,
		"max_executed_once_nodes":       pipelinelimits.MaxExecutedOnceNodes,
	}
	if !reflect.DeepEqual(contract.Limits, want) {
		t.Fatalf("limits = %v, contract = %v", want, contract.Limits)
	}
	if contract.NodeErrorsKey != pipelinelimits.NodeErrorsKey {
		t.Fatalf("node_errors key = %q, contract = %q", pipelinelimits.NodeErrorsKey, contract.NodeErrorsKey)
	}
	if !reflect.DeepEqual(pipelinelimits.SettingsFamilies(), contract.Families) {
		t.Fatalf("families = %v, contract = %v", pipelinelimits.SettingsFamilies(), contract.Families)
	}
	pauses := append([]string{}, contract.PauseFamilies...)
	sort.Strings(pauses)
	if !reflect.DeepEqual(pipelinelimits.PauseFamilies(), pauses) {
		t.Fatalf("pause families = %v, contract = %v", pipelinelimits.PauseFamilies(), pauses)
	}
	if !reflect.DeepEqual(pipelinelimits.NodeSettingsRefusalTexts, contract.Refusals) {
		t.Fatalf("refusal texts differ from the contract")
	}
}

// Every layer admits or refuses the shared vectors the same way, with the
// same readable text.
func TestNodeSettingsSharedAdmissionVectors(t *testing.T) {
	var vectors struct {
		Cases []struct {
			Name    string  `json:"name"`
			YAML    string  `json:"yaml"`
			Refusal *string `json:"refusal"`
			Node    *string `json:"node"`
		} `json:"cases"`
	}
	readContract(t, "pipeline-node-settings-v1-vectors.json", &vectors)
	if len(vectors.Cases) < 40 {
		t.Fatalf("only %d vectors", len(vectors.Cases))
	}
	for _, vector := range vectors.Cases {
		err := pipelinelimits.Check(vector.YAML)
		if vector.Refusal == nil {
			if err != nil {
				t.Errorf("%s: refused: %v", vector.Name, err)
			}
			continue
		}
		api := pipelinelimits.Refusal(err)
		if api == nil || api.Code != pipelinelimits.CodeNodeSettingsInvalid {
			t.Errorf("%s: got %v, want %s", vector.Name, err, *vector.Refusal)
			continue
		}
		text := pipelinelimits.NodeSettingsRefusalTexts[*vector.Refusal]
		want := text
		if vector.Node != nil {
			want = "Node " + *vector.Node + ": " + text
		}
		if api.Message != want || api.Status != 400 {
			t.Errorf("%s: %d %q, want 400 %q", vector.Name, api.Status, api.Message, want)
		}
	}
}

func TestNodeSettingsRefusalIsTypedAndBranchable(t *testing.T) {
	doc := "state:\n  out: str\nentry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    template: x\n    output: [out]\n    settings: {retry_on_fail: true, max_tries: 6}\n    transition: END\n"
	for _, check := range []func(string) error{
		pipelinelimits.Check,
		func(doc string) error { return pipelinelimits.CheckStart(doc, nil) },
	} {
		err := check(doc)
		var api *apierr.APIError
		if !errors.As(err, &api) || api.Code != pipelinelimits.CodeNodeSettingsInvalid {
			t.Fatalf("got %v", err)
		}
		if !strings.Contains(api.Message, "Max tries must be between 2 and 5.") {
			t.Fatalf("message %q", api.Message)
		}
	}
	// A legacy label is named as the Worker normalizes it, never as written.
	odd := strings.Replace(doc, "id: a", "id: 'a b<script>'", 1)
	if api := pipelinelimits.Refusal(pipelinelimits.Check(odd)); api == nil || api.Message != "Node abscript: Max tries must be between 2 and 5." {
		t.Fatalf("got %v", api)
	}
}

// A document without settings blocks is never refused by them, whatever its
// node_errors key (C3), and pays one map lookup per node.
func TestNodeSettingsLeaveDocumentsWithoutBlocksAlone(t *testing.T) {
	doc := "state:\n  node_errors: str\n  out: str\nentry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    template: x\n    input: [node_errors]\n    output: [out]\n    transition: END\n"
	if err := pipelinelimits.Check(doc); err != nil {
		t.Fatal(err)
	}
}

// SEC-5B1B-03: settings.error_transition must never target a dedicated failure_handler node.
func TestNodeSettingsRefusesErrorTransitionToFailureHandler(t *testing.T) {
	doc := `state:
  out: str
  err_ctx: dict
  handled: str
entry_point: a
nodes:
  - id: a
    type: state_modifier
    template: x
    output: [out]
    settings: {on_error: error_output, error_transition: dedicated}
    transition: producer
  - id: producer
    type: code
    language: python
    code: 'return 1'
    input: []
    output: [out]
    recovery:
      max_attempts: 1
      on_failure:
        route: dedicated
        error_input: err_ctx
        classes: [invalid_result]
    transition: END
  - id: dedicated
    type: code
    language: python
    code: 'return "ok"'
    input: [err_ctx]
    output: [handled]
    failure_handler:
      error_input: err_ctx
    transition: END
`
	api := pipelinelimits.Refusal(pipelinelimits.Check(doc))
	want := "Node a: " + pipelinelimits.NodeSettingsRefusalTexts["error_transition_target"]
	if api == nil || api.Code != pipelinelimits.CodeNodeSettingsInvalid || api.Message != want {
		t.Fatalf("got %v, want %q", api, want)
	}
}

// 5b-5: fan-out-owned children admit automatic settings, allow error_transition: END,
// and refuse error_transition escaping to a root node or sibling branch.
func TestNodeSettingsFanoutChildrenAdmitAutomaticAndRefuseEscapingTransitions(t *testing.T) {
	t.Parallel()
	admitted := `entry_point: gather
state:
  a_out: str
  b_out: str
  gathered: {type: list, value: []}
nodes:
  - id: gather
    type: parallel
    branches:
      - {id: a, node: llm_a}
      - {id: b, node: code_b}
    max_concurrency: 2
    wait: all
    error_policy: fail_after_drain
    output: [gathered]
    transition: tail
  - id: llm_a
    type: llm
    input_mapping: {task: {type: fixed, value: Hi}}
    output: [a_out]
    settings: {retry_on_fail: true, max_tries: 5, wait_between_tries_ms: 300000, on_error: continue, always_output_data: true, execute_once: true, timeout_ms: 900000}
  - id: code_b
    type: code
    code: 'return "ok"'
    output: [b_out]
    settings: {retry_on_fail: true, max_tries: 2, wait_between_tries_ms: 100, on_error: error_output, error_transition: END, timeout_ms: 1000}
  - id: tail
    type: state_modifier
    template: done
    output: [a_out]
    transition: END
`
	if err := pipelinelimits.Check(admitted); err != nil {
		t.Fatalf("admitted fan-out settings refused: %v", err)
	}
	for name, bad := range map[string]struct {
		yaml    string
		node    string
		refusal string
	}{
		"escape to root": {
			yaml:    strings.Replace(admitted, "error_transition: END", "error_transition: tail", 1),
			node:    "code_b",
			refusal: "error_transition_target",
		},
		"escape to sibling": {
			yaml:    strings.Replace(admitted, "error_transition: END", "error_transition: llm_a", 1),
			node:    "code_b",
			refusal: "error_transition_target",
		},
		"max_tries limit+1": {
			yaml:    strings.Replace(admitted, "max_tries: 5", "max_tries: 6", 1),
			node:    "llm_a",
			refusal: "max_tries_range",
		},
		"wait limit+1": {
			yaml:    strings.Replace(admitted, "wait_between_tries_ms: 300000", "wait_between_tries_ms: 300001", 1),
			node:    "llm_a",
			refusal: "wait_range",
		},
		"timeout limit+1": {
			yaml:    strings.Replace(admitted, "timeout_ms: 900000", "timeout_ms: 900001", 1),
			node:    "llm_a",
			refusal: "timeout_range",
		},
	} {
		bad := bad
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			api := pipelinelimits.Refusal(pipelinelimits.Check(bad.yaml))
			want := "Node " + bad.node + ": " + pipelinelimits.NodeSettingsRefusalTexts[bad.refusal]
			if api == nil || api.Code != pipelinelimits.CodeNodeSettingsInvalid || api.Message != want {
				t.Fatalf("got %v, want %q", api, want)
			}
		})
	}
}

func TestNodeSettingsParallelToolkitAdmitsAutomaticAndRefusesNodeErrorsBoundary(t *testing.T) {
	t.Parallel()
	admitted := `entry_point: gather
state:
  a_out: str
  b_out: str
  gathered: {type: list, value: []}
nodes:
  - id: gather
    type: parallel
    branches:
      - {id: a, node: tk_a}
      - {id: b, node: code_b}
    max_concurrency: 2
    wait: all
    output: [gathered]
    transition: END
  - id: tk_a
    type: toolkit
    toolkit_name: ETL artifacts
    tool: create_file
    input_mapping: {filename: {type: fixed, value: report.json}}
    output: [a_out]
    settings: {retry_on_fail: true, max_tries: 3, wait_between_tries_ms: 500, on_error: continue, always_output_data: true, execute_once: true, timeout_ms: 5000}
  - id: code_b
    type: code
    code: 'return "ok"'
    output: [b_out]
`
	if err := pipelinelimits.Check(admitted); err != nil {
		t.Fatalf("admitted parallel toolkit settings refused: %v", err)
	}

	for name, badMapping := range map[string]string{
		"key node_errors":      `{node_errors: {type: fixed, value: "x"}}`,
		"variable node_errors": `{filename: {type: variable, value: node_errors}}`,
	} {
		badMapping := badMapping
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := strings.Replace(admitted, `{filename: {type: fixed, value: report.json}}`, badMapping, 1)
			api := pipelinelimits.Refusal(pipelinelimits.Check(doc))
			want := "Node tk_a: " + pipelinelimits.NodeSettingsRefusalTexts["node_errors_nested_mapping"]
			if api == nil || api.Code != pipelinelimits.CodeNodeSettingsInvalid || api.Message != want {
				t.Fatalf("got %v, want %q", api, want)
			}
		})
	}
}
