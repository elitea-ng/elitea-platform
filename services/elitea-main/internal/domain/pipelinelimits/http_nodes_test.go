package pipelinelimits_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const validHTTPPipeline = `entry_point: enrich_fx
state:
  run_id: str
  batch_no: int
  fx: dict
nodes:
  - id: enrich_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request:
      path: {run_id: {from: run_id}, batch_no: {from: batch_no}}
    response: {mode: json, accepted_statuses: [{first: 200, last: 200}], max_bytes: 16384}
    settings:
      retry_on_fail: true
      max_tries: 3
      wait_between_tries_ms: 1000
      timeout_ms: 5000
    input: [run_id, batch_no]
    output: [fx]
    transition: END
`

func TestHTTPNodeSchemaAndSettingsAdmission(t *testing.T) {
	if err := pipelinelimits.Check(validHTTPPipeline); err != nil {
		t.Fatalf("valid HTTP pipeline refused: %v", err)
	}
	ops, err := pipelinelimits.HTTPNodeOperations(validHTTPPipeline)
	if err != nil || len(ops) != 1 || ops[0].NodeID != "enrich_fx" || ops[0].Operation != "fx_reference.rates" {
		t.Fatalf("HTTPNodeOperations = %+v, %v", ops, err)
	}
	// Timeout at 30000 ms accepted; 30001 ms refused with http_timeout_range.
	atCap := strings.Replace(validHTTPPipeline, "timeout_ms: 5000", "timeout_ms: 30000", 1)
	if err := pipelinelimits.Check(atCap); err != nil {
		t.Fatalf("30000ms refused: %v", err)
	}
	overCap := strings.Replace(validHTTPPipeline, "timeout_ms: 5000", "timeout_ms: 30001", 1)
	api := pipelinelimits.Refusal(pipelinelimits.Check(overCap))
	if api == nil || api.Code != pipelinelimits.CodeNodeSettingsInvalid || !strings.Contains(api.Message, "30000") {
		t.Fatalf("30001ms got %v", api)
	}
}

func TestHTTPNodeInvalidSchemasRefusedAtSave(t *testing.T) {
	cases := map[string]string{
		"wrong revision":       strings.Replace(validHTTPPipeline, "revision: 2", "revision: 1", 1),
		"url in yaml":          validHTTPPipeline + "    url: https://example.com\n",
		"method in yaml":       validHTTPPipeline + "    method: GET\n",
		"bad operation":        strings.Replace(validHTTPPipeline, "operation: fx_reference.rates", "operation: Bad/Op", 1),
		"3xx status":           strings.Replace(validHTTPPipeline, "first: 200, last: 200", "first: 300, last: 302", 1),
		"restricted hdr":       strings.Replace(validHTTPPipeline, "path: {run_id: {from: run_id}, batch_no: {from: batch_no}}", "headers: [{name: Authorization, from: run_id}]", 1),
		"x-forwarded-for hdr":  strings.Replace(validHTTPPipeline, "path: {run_id: {from: run_id}, batch_no: {from: batch_no}}", "headers: [{name: X-Forwarded-For, from: run_id}]", 1),
		"forwarded hdr":        strings.Replace(validHTTPPipeline, "path: {run_id: {from: run_id}, batch_no: {from: batch_no}}", "headers: [{name: Forwarded, from: run_id}]", 1),
		"x-auth hdr":           strings.Replace(validHTTPPipeline, "path: {run_id: {from: run_id}, batch_no: {from: batch_no}}", "headers: [{name: X-Auth-User, from: run_id}]", 1),
		"duplicate hdr names":  strings.Replace(validHTTPPipeline, "path: {run_id: {from: run_id}, batch_no: {from: batch_no}}", "headers: [{name: X-Trace, value: a}, {name: x-trace, value: b}]", 1),
		"int literal hdr":      strings.Replace(validHTTPPipeline, "path: {run_id: {from: run_id}, batch_no: {from: batch_no}}", "headers: [{name: X-Count, value: 42}]", 1),
		"ctl char literal hdr": strings.Replace(validHTTPPipeline, "path: {run_id: {from: run_id}, batch_no: {from: batch_no}}", "headers: [{name: X-Trace, value: \"bad\\x07val\"}]", 1),
		"unicode sep hdr":      strings.Replace(validHTTPPipeline, "path: {run_id: {from: run_id}, batch_no: {from: batch_no}}", "headers: [{name: X-Trace, value: \"bad\u2028val\"}]", 1),
		"dup key before type":  "entry_point: enrich_fx\nstate:\n  fx: dict\nnodes:\n  - id: enrich_fx\n    operation: fx_reference.rates\n    operation: other.op\n    type: http\n    revision: 2\n    request: {}\n    response: {mode: json}\n    output: [fx]\n",
		"dup nested req key":   strings.Replace(validHTTPPipeline, "path: {run_id: {from: run_id}, batch_no: {from: batch_no}}", "path: {run_id: {from: run_id}}\n      path: {batch_no: {from: batch_no}}", 1),
		"two outputs":          strings.Replace(validHTTPPipeline, "output: [fx]", "output: [fx, extra]", 1),
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			api := pipelinelimits.Refusal(pipelinelimits.Check(doc))
			if api == nil || api.Code != pipelinelimits.CodeHTTPNodeInvalid {
				t.Fatalf("%s: got %v, want %s", name, api, pipelinelimits.CodeHTTPNodeInvalid)
			}
			if !strings.Contains(api.Message, `Node "enrich_fx"`) {
				t.Fatalf("%s: message %q does not name the node", name, api.Message)
			}
		})
	}

	t.Run("yaml merge key supplying http node is refused", func(t *testing.T) {
		mergeDoc := "base: &http_base\n  type: http\n  revision: 2\n  operation: fx_reference.rates\n  request: {}\n  response: {mode: json}\n  output: [fx]\nentry_point: enrich_fx\nstate:\n  fx: dict\nnodes:\n  - id: enrich_fx\n    <<: *http_base\n"
		api := pipelinelimits.Refusal(pipelinelimits.Check(mergeDoc))
		if api == nil || api.Code != pipelinelimits.CodeHTTPNodeInvalid {
			t.Fatalf("merge check got %v, want %s", api, pipelinelimits.CodeHTTPNodeInvalid)
		}
		if _, err := pipelinelimits.HTTPNodeOperations(mergeDoc); pipelinelimits.Refusal(err) == nil {
			t.Fatalf("HTTPNodeOperations should refuse merge key introducing http node, got %v", err)
		}
	})
}

func TestHTTPNodeAdmittedInsideParallelAndMapFanoutChildren(t *testing.T) {
	parallelDoc := `entry_point: gather
state:
  joined: list
  out: dict
nodes:
  - id: gather
    type: parallel
    branches: [{id: one, node: call_http}, {id: two, node: call_http_2}]
    max_concurrency: 2
    wait: all
    output: [joined]
    transition: END
  - id: call_http
    type: http
    revision: 2
    operation: sample.get
    request: {}
    response: {mode: json}
    settings:
      execute_once: true
      timeout_ms: 10000
      on_error: continue
      always_output_data: true
    output: [out]
  - id: call_http_2
    type: http
    revision: 2
    operation: sample.get
    request: {}
    response: {mode: json}
    output: [out]
`
	if err := pipelinelimits.Check(parallelDoc); err != nil {
		t.Fatalf("parallel http refused: %v", err)
	}

	mapDoc := `entry_point: fan
state:
  items: list
  results: list
  out: dict
nodes:
  - id: fan
    type: map
    source: items
    worker: call_http
    item: item
    index: idx
    outputs: [out]
    destination: results
    max_items: 64
    max_concurrency: 8
    transition: END
  - id: call_http
    type: http
    revision: 2
    operation: sample.get
    request:
      path: {id: {from: item}}
    response: {mode: json}
    settings:
      retry_on_fail: true
      max_tries: 3
      timeout_ms: 5000
    output: [out]
`
	if err := pipelinelimits.Check(mapDoc); err != nil {
		t.Fatalf("map http refused: %v", err)
	}

	// C4: an owned HTTP fan-out child cannot bind `node_errors` via `request.*.from`.
	crossingDoc := `entry_point: fan
state:
  items: list
  results: list
  out: dict
nodes:
  - id: fan
    type: map
    source: items
    worker: call_http
    item: item
    index: idx
    outputs: [out]
    destination: results
    max_items: 8
    max_concurrency: 4
    transition: END
  - id: call_http
    type: http
    revision: 2
    operation: sample.get
    request:
      headers: [{name: x-err, from: node_errors}]
    response: {mode: json}
    settings:
      on_error: continue
    output: [out]
`
	var api *apierr.APIError
	if err := pipelinelimits.Check(crossingDoc); !errors.As(err, &api) || api.Code != pipelinelimits.CodeNodeSettingsInvalid {
		t.Fatalf("expected C4 node_errors_nested_mapping refusal, got %v", err)
	}
}
