package mcp

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

func init() {
	registerPipelineBuilderRefDocs()
}

// registerPipelineBuilderRefDocs registers concise on-demand pipeline docs under
// builder_ref ("pipeline:...") so non-pipeline turns never pay pipeline schema tokens.
func registerPipelineBuilderRefDocs() {
	for _, topic := range []string{"overview", "state_and_mappings", "example:etl"} {
		if doc, ok := lookupPipelineDoc(topic); ok {
			RegisterBuilderRefDoc(BuilderRefDoc{
				Topic:   "pipeline:" + doc.Topic,
				Title:   doc.Title,
				Summary: doc.Summary,
				Body:    doc.Body,
			})
		}
	}
	for _, nodeType := range pipelinelimits.AdmittedNodeTypes() {
		if doc, ok := lookupPipelineDoc("node:" + nodeType); ok {
			RegisterBuilderRefDoc(BuilderRefDoc{
				Topic:   "pipeline:" + doc.Topic,
				Title:   doc.Title,
				Summary: doc.Summary,
				Body:    doc.Body,
			})
		}
	}
}

type pipelineNodeSpecDoc struct {
	Summary    string
	Required   string
	Optional   string
	YAML       string
	Deprecated bool
}

var pipelineNodeDocs = map[string]pipelineNodeSpecDoc{
	"agent": {
		Summary:  "Invoke a saved agent or sub-pipeline as a node.",
		Required: "id, type: agent, tool (existing project agent/pipeline name; save_pipeline auto-links matching agents when permitted), input_mapping ({task: {type, value}, ...})",
		Optional: "input, output, transition",
		YAML: `- id: research
  type: agent
  tool: ResearchAgent
  input_mapping:
    task: { type: fstring, value: "Research {query}" }
  output: [notes]
  transition: END`,
	},
	"aggregate": {
		Summary:  "Aggregate list rows into summary values (count, sum, min, max, first, last, collect).",
		Required: "id, type: aggregate, source, output, operations ([{operation, output, field?, retain?, merge_lists?}])",
		Optional: "layout (plain|split_out), regroup (none|parent), group_by ([{path, output, missing?}]), limits, transition, settings",
		YAML: `- id: agg_orders
  type: aggregate
  source: items
  operations:
    - operation: count_rows
      output: total_rows
    - operation: sum_int
      field: { path: amount, missing: skip }
      output: total_amount
  output: [total_rows, total_amount]
  transition: END`,
	},
	"code": {
		Summary:  "Execute sandboxed Python, JavaScript, TypeScript, or Rust code. Python reads `elitea_state` (not `state`) and evaluates the last expression as result (no top-level `return`). Set `structured_output: true` when returning a `{output_key: value}` dict to unpack into typed state keys; otherwise (`structured_output: false`, default) the returned value itself is assigned to each declared output key. JS/TS exports `export default async (state) => ({ ... })`.",
		Required: "id, type: code, code ({type: fixed|variable|fstring, value: ...} or inline string)",
		Optional: "language (python|javascript|typescript|rust), dependencies, package_lock, input, output, structured_output, debug, transition, settings",
		YAML: `- id: parse_page
  type: code
  language: python
  code:
    type: fixed
    value: |
      {"items": elitea_state["raw_page"].get("items", [])}
  input: [raw_page]
  output: [items]
  structured_output: true
  transition: END`,
	},
	"db": {
		Summary:  "Execute parameterized SQL against a configured project DB action rule.",
		Required: "id, type: db, operation (<rule_name>), statements ([{sql, params: [{from, type: text|int8|numeric|bool|timestamptz|date|uuid|json}]}]), output (1 state var)",
		Optional: "mode (read|write), result ({mode: inline|artifact, max_rows?}), input, transition, settings",
		YAML: `- id: load_rows
  type: db
  operation: warehouse.upsert_orders
  mode: write
  statements:
    - sql: "INSERT INTO orders(id, total) VALUES ($1, $2)"
      params:
        - { from: order_id, type: text }
        - { from: total_amount, type: int8 }
  input: [order_id, total_amount]
  output: [db_result]
  transition: END`,
	},
	"decision": {
		Summary:  "Model-backed branch selection among candidate node IDs or END.",
		Required: "id, type: decision, nodes ([<target_id>, ...])",
		Optional: "description, input, decisional_inputs, default_output (default END)",
		YAML: `- id: choose_next
  type: decision
  description: "Route to retry if more pages exist, else summarize."
  nodes: [fetch_page, summarize]
  decisional_inputs: [has_more]
  default_output: END`,
	},
	"hitl": {
		Summary:  "Pause execution for human-in-the-loop approval/edit and route by decision.",
		Required: "id, type: hitl",
		Optional: "input, user_message, routes ({approve, reject, edit, cancel}), edit_state_key",
		YAML: `- id: approve_write
  type: hitl
  input: [summary]
  user_message: "Approve warehouse write for {summary}?"
  routes:
    approve: load_rows
    reject: END`,
	},
	"http": {
		Summary:  "Call a configured project HTTP action rule with bound parameters.",
		Required: "id, type: http, revision: 2, operation (<rule_name>), request ({path?, query?, headers?, body?, idempotency_key?}), response ({mode: json|text|artifact, accepted_statuses?: [{first, last}], output_key?}), output",
		Optional: "timeout_ms (<= 30000), input, transition, settings",
		YAML: `- id: fetch_page
  type: http
  revision: 2
  operation: orders_api.list
  request:
    query:
      cursor: { from: cursor, optional: true }
  response:
    mode: json
    accepted_statuses: [{ first: 200, last: 200 }]
  input: [cursor]
  output: [raw_page]
  transition: parse_page`,
	},
	"llm": {
		Summary:  "Invoke an LLM step with optional tool_names and structured output.",
		Required: "id, type: llm",
		Optional: "input_mapping (allowed keys: system, task, chat_history, messages), input, output, tool_names ({<toolkit>: [<tool>]}), structured_output, output_contract, tool_execution_timeout, transition, settings",
		YAML: `- id: summarize
  type: llm
  input_mapping:
    task: { type: fstring, value: "Summarize: {items}" }
  input: [items]
  output: [summary]
  transition: END`,
	},
	"map": {
		Summary:  "Fan-out over a list state key using a declared worker node.",
		Required: "id, type: map, worker (<node_id>), source, item, index, outputs ([...]), destination, max_items, max_concurrency",
		Optional: "broadcast ([...]), on_error (continue|stop), join (append|keyed), transition",
		YAML: `- id: enrich_all
  type: map
  worker: enrich_item
  source: items
  item: current_item
  index: item_idx
  outputs: [enriched_item]
  destination: enriched_items
  max_items: 100
  max_concurrency: 4
  on_error: continue
  join: append
  transition: END`,
	},
	"mcp": {
		Summary:  "Invoke one selected tool from an attached MCP toolkit directly.",
		Required: "id, type: mcp, toolkit_name, tool, input_mapping",
		Optional: "input, output, structured_output, transition, settings",
		YAML: `- id: lookup_doc
  type: mcp
  toolkit_name: docs_mcp
  tool: search_docs
  input_mapping:
    query: { type: variable, value: query }
  input: [query]
  output: [doc_hits]
  transition: END`,
	},
	"parallel": {
		Summary:  "Run fixed branches concurrently and join their outputs.",
		Required: "id, type: parallel, branches ([{id, node}]), max_concurrency, wait (all|any), output",
		Optional: "on_error (continue|stop), join (append|keyed|merge), transition",
		YAML: `- id: fanout
  type: parallel
  branches:
    - { id: b1, node: branch_a }
    - { id: b2, node: branch_b }
  max_concurrency: 2
  wait: all
  on_error: continue
  join: merge
  output: [merged_results]
  transition: END`,
	},
	"printer": {
		Summary:    "Deprecated static pause/output node; prefer hitl or state output.",
		Deprecated: true,
		Required:   "id, type: printer, transition (<node_id>|END)",
		Optional:   "input_mapping (allowed key: printer), final_message",
		YAML: `- id: show_preview
  type: printer
  input_mapping:
    printer: { type: variable, value: summary }
  final_message: "Review output and continue."
  transition: END`,
	},
	"router": {
		Summary:  "Deterministic Jinja2 expression router over routes and default_output.",
		Required: "id, type: router, condition (<Jinja2>), routes ([<node_id>, ...])",
		Optional: "default_output (default END), input, settings",
		YAML: `- id: check_next
  type: router
  condition: "{% if has_more %}fetch_page{% else %}END{% endif %}"
  routes: [fetch_page]
  default_output: END
  input: [has_more]`,
	},
	"split_out": {
		Summary:  "Split a nested list/dict path into flat items for downstream nodes or Map.",
		Required: "id, type: split_out, source, output, split ({mode, path?}), destination",
		Optional: "retain, missing_list, null_list, remove_source, limits, transition, settings",
		YAML: `- id: split_items
  type: split_out
  source: raw_page
  split: { mode: list, path: "/items" }
  destination: items
  output: [items]
  transition: END`,
	},
	"state_modifier": {
		Summary:  "Render a Jinja2 template into output state keys and/or clean variables.",
		Required: "id, type: state_modifier",
		Optional: "template, variables_to_clean, input, output, transition, settings",
		YAML: `- id: init_cursor
  type: state_modifier
  template: "{{ next_cursor }}"
  input: [next_cursor]
  output: [cursor]
  transition: fetch_page`,
	},
	"toolkit": {
		Summary:  "Invoke one selected tool from an attached project toolkit directly.",
		Required: "id, type: toolkit, toolkit_name, tool, input_mapping",
		Optional: "input, output, structured_output, transition, settings",
		YAML: `- id: create_issue
  type: toolkit
  toolkit_name: jira_prod
  tool: create_ticket
  input_mapping:
    summary: { type: variable, value: summary }
  input: [summary]
  output: [ticket]
  transition: END`,
	},
}

// lookupPipelineDoc returns a concise, token-efficient pipeline reference doc
// sourced from pipelinelimits contracts (pipeline-node-admission-v1 & pipeline-node-settings-v1).
func lookupPipelineDoc(topic string) (BuilderRefDoc, bool) {
	normalized := strings.ToLower(strings.TrimSpace(topic))
	normalized = strings.TrimPrefix(normalized, "pipeline:")
	switch {
	case normalized == "overview":
		admitted := pipelinelimits.AdmittedNodeTypes()
		formatted := make([]string, 0, len(admitted))
		for _, nt := range admitted {
			if nt == "printer" {
				formatted = append(formatted, "printer (deprecated)")
			} else {
				formatted = append(formatted, nt)
			}
		}
		refused := pipelinelimits.RefusedNodeTypes()
		body := fmt.Sprintf(
			"Top-level YAML keys: entry_point, state, nodes (1..%d), interrupt_before, interrupt_after (max %d KiB source).\n"+
				"Admitted node types (%d): %s.\n"+
				"Refused legacy types (%d): %s.\n"+
				"Routing: standard nodes use `transition: <node_id|END>`; `decision`/`router`/`hitl` own `routes` + `default_output`; `parallel` owns `branches: [{id, node}]` (branches: %s); `map` owns `worker` (workers: %s).\n"+
				"Workflow: 1) draft_pipeline_init -> 2) add_or_update_nodes (<=16/call) -> 3) connect_edges -> 4) validate_pipeline_yaml -> 5) save_pipeline / run_pipeline.\n"+
				"Fetch per-node specs with get_pipeline_docs('node:<type>'), state rules with get_pipeline_docs('state_and_mappings'), or ETL pattern with get_pipeline_docs('example:etl').",
			pipelinelimits.MaxNodes,
			pipelinelimits.MaxInstructionsBytes/1024,
			len(admitted), strings.Join(formatted, ", "),
			len(refused), strings.Join(refused, ", "),
			strings.Join(pipelinelimits.ParallelBranchTypes(), ", "),
			strings.Join(pipelinelimits.MapWorkerTypes(), ", "),
		)
		return BuilderRefDoc{
			Topic:   "overview",
			Title:   "Pipeline YAML Overview & Multi-Step Workflow",
			Summary: "Top-level keys, admitted node types, routing rules, and 5-step draft workflow.",
			Body:    body,
		}, true

	case normalized == "state_and_mappings":
		body := "State keys (<=256): `{ <key>: str|int|float|bool|list|dict }` or `{ type, value?, reducer? }`.\n" +
			"Built-in channels: `input` (str), `messages` (list), `node_errors` (list, requires `reducer: append` if declared).\n" +
			"Reducers: `overwrite` (default), `append` (list, <=10000 items / 512 KiB), `sum_int` (int), `merge` (dict, <=1000 keys / 512 KiB).\n" +
			"Reserved runtime keys (cannot declare in state): `output`, `result`, `router_output`, `elitea_response`, `printer_output`, `state_types`, `context_info`, `hitl_decisions`, `hitl_interrupt`, `parallel_tasks`, `_pipeline_blocked`, `session_id`, `thread_id`, `execution_finished`, `chat_history`, `__elitea_*`.\n" +
			"input_mapping entries: `{ type: fixed, value: <literal> }`, `{ type: variable, value: <state_key> }`, `{ type: fstring, value: \"Text {state_key}\" }`.\n" +
			"Rules: declared `output` keys must exist in `state` (or built-in channels); fan-out owned workers, `parallel` outputs, and `always_output_data` nodes cannot target `sum_int`/`merge` reducers."
		return BuilderRefDoc{
			Topic:   "state_and_mappings",
			Title:   "Pipeline State, Reducers & Input Mappings",
			Summary: "State types, typed reducers, reserved keys, and input_mapping forms.",
			Body:    body,
		}, true

	case normalized == "example:etl":
		body := `entry_point: fetch_page
state:
  cursor: str
  has_more: { type: bool, value: false }
  raw_page: dict
  items: list
  enriched: { type: list, reducer: append }
  enriched_row: str
  summary: str
  db_result: dict
nodes:
  - id: fetch_page
    type: http
    revision: 2
    operation: orders_api.list
    request:
      query:
        cursor: { from: cursor, optional: true }
    response:
      mode: json
      accepted_statuses: [{ first: 200, last: 200 }]
    input: [cursor]
    output: [raw_page]
    settings: { retry_on_fail: true, max_tries: 3, timeout_ms: 15000 }
    transition: extract_items
  - id: extract_items
    type: code
    language: python
    code:
      type: fixed
      value: |
        page = elitea_state["raw_page"]
        {"items": page.get("items", []), "cursor": page.get("next", ""), "has_more": bool(page.get("next"))}
    input: [raw_page]
    output: [items, cursor, has_more]
    structured_output: true
    transition: enrich_map
  - id: enrich_item
    type: llm
    input_mapping:
      task: { type: fstring, value: "Classify order: {item}" }
    input: [item]
    output: [enriched_row]
  - id: enrich_map
    type: map
    worker: enrich_item
    source: items
    item: item
    index: idx
    outputs: [enriched_row]
    destination: enriched
    max_items: 100
    max_concurrency: 4
    on_error: continue
    join: append
    transition: agg_batch
  - id: agg_batch
    type: aggregate
    source: enriched
    operations: [{ operation: count_rows, output: summary }]
    output: [summary]
    transition: write_db
  - id: write_db
    type: db
    operation: warehouse.log_batch
    mode: write
    statements:
      - sql: "INSERT INTO etl_runs(summary) VALUES ($1)"
        params: [{ from: summary, type: text }]
    input: [summary]
    output: [db_result]
    transition: check_more
  - id: check_more
    type: router
    condition: "{% if has_more %}fetch_page{% else %}END{% endif %}"
    routes: [fetch_page]
    default_output: END
    input: [has_more]`
		return BuilderRefDoc{
			Topic:   "example:etl",
			Title:   "Canonical Paginated ETL Pipeline Pattern",
			Summary: "http -> code -> map -> aggregate -> db -> router paginated ETL example.",
			Body:    body,
		}, true

	case strings.HasPrefix(normalized, "node:"):
		nodeType := strings.TrimPrefix(normalized, "node:")
		spec, ok := pipelineNodeDocs[nodeType]
		if !ok {
			return BuilderRefDoc{}, false
		}
		settingsLine := settingsSchemaLineForNode(nodeType)
		fanoutLine := fanoutLineForNode(nodeType)
		deprecatedTag := ""
		if spec.Deprecated {
			deprecatedTag = " [DEPRECATED]"
		}
		body := fmt.Sprintf(
			"Type: %s%s\nRequired: %s\nOptional: %s\nSettings: %s\nFan-out: %s\nExample:\n%s",
			nodeType, deprecatedTag, spec.Required, spec.Optional, settingsLine, fanoutLine, spec.YAML,
		)
		return BuilderRefDoc{
			Topic:   "node:" + nodeType,
			Title:   fmt.Sprintf("Pipeline Node: %s", nodeType),
			Summary: spec.Summary,
			Body:    body,
		}, true
	}
	return BuilderRefDoc{}, false
}

func settingsSchemaLineForNode(nodeType string) string {
	pauses := pipelinelimits.PauseFamilies()
	if slices.Contains(pauses, nodeType) {
		return "not allowed on pause nodes (`hitl`, `printer`)."
	}
	families := pipelinelimits.SettingsFamilies()
	keys, ok := families[nodeType]
	if !ok {
		return "not available for this node type."
	}
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	extra := fmt.Sprintf("tries %d..%d, wait %d..%d ms, on_error: stop|continue|error_output",
		pipelinelimits.MinNodeTries, pipelinelimits.MaxNodeTries,
		pipelinelimits.MinWaitBetweenTriesMs, pipelinelimits.MaxWaitBetweenTriesMs)
	switch nodeType {
	case "http":
		extra += fmt.Sprintf(", timeout_ms %d..%d", pipelinelimits.MinNodeTimeoutMs, pipelinelimits.MaxHTTPTimeoutMs)
	case "db":
		extra += fmt.Sprintf(", timeout_ms %d..%d", pipelinelimits.MinNodeTimeoutMs, pipelinelimits.MaxDBTimeoutMs)
	default:
		if slices.Contains(sorted, "timeout_ms") {
			extra += fmt.Sprintf(", timeout_ms %d..%d", pipelinelimits.MinNodeTimeoutMs, pipelinelimits.MaxNodeTimeoutMs)
		}
	}
	return fmt.Sprintf("keys [%s] (%s).", strings.Join(sorted, ", "), extra)
}

func fanoutLineForNode(nodeType string) string {
	var parts []string
	if slices.Contains(pipelinelimits.ParallelBranchTypes(), nodeType) {
		parts = append(parts, "allowed as Parallel branch")
	}
	if slices.Contains(pipelinelimits.MapWorkerTypes(), nodeType) {
		parts = append(parts, "allowed as Map worker")
	}
	if len(parts) == 0 {
		return "root/sub-pipeline graph only (not a direct Parallel branch or Map worker)."
	}
	return strings.Join(parts, "; ") + "."
}

func availablePipelineDocTopics() []string {
	topics := []string{"overview", "state_and_mappings", "example:etl"}
	for _, nodeType := range pipelinelimits.AdmittedNodeTypes() {
		topics = append(topics, "node:"+nodeType)
	}
	return topics
}
