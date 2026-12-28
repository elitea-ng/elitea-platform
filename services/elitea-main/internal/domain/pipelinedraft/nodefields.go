package pipelinedraft

import "sort"

// NodeEnvelopeFields are the keys the worker takes off every node before the
// node's own parser sees it (node_settings_definition.rs and
// node_recovery_definition.rs).
var NodeEnvelopeFields = []string{"settings", "recovery", "failure_handler"}

// NodeFields lists, per node type, the keys the worker's parser for that type
// accepts (its `deny_unknown_fields` struct), beside the envelope. A key that is
// not here is refused by the worker, so the validator refuses it too. The
// lists are checked against the Rust sources by TestNodeFieldsMatchTheRustStructs
// and against the corpus by TestEveryNodeTypeHasAnUnknownKeyCorpusCase.
var NodeFields = map[string][]string{
	"agent":          {"id", "type", "tool", "input_mapping", "input", "output", "transition"},
	"aggregate":      {"id", "type", "source", "output", "layout", "regroup", "group_by", "operations", "limits", "transition"},
	"code":           {"id", "type", "language", "dependencies", "package_lock", "code", "workspace", "input", "output", "structured_output", "debug", "platform_client", "transition"},
	"db":             {"id", "type", "operation", "mode", "statements", "result", "input", "output", "transition"},
	"decision":       {"id", "type", "nodes", "description", "input", "decisional_inputs", "default_output"},
	"hitl":           {"id", "type", "input", "user_message", "routes", "edit_state_key"},
	"http":           {"id", "type", "revision", "operation", "request", "response", "timeout_ms", "input", "output", "transition"},
	"llm":            {"id", "type", "input_mapping", "input", "output", "tool_names", "structured_output", "output_contract", "tool_execution_timeout", "transition"},
	"map":            {"id", "type", "worker", "source", "item", "index", "broadcast", "outputs", "destination", "max_items", "max_concurrency", "reduction", "on_error", "join", "transition"},
	"mcp":            {"id", "type", "toolkit_name", "tool", "input_mapping", "input", "output", "structured_output", "transition"},
	"parallel":       {"id", "type", "branches", "max_concurrency", "wait", "error_policy", "on_error", "join", "output", "transition"},
	"printer":        {"id", "type", "input_mapping", "final_message", "transition"},
	"router":         {"id", "type", "condition", "routes", "default_output", "input"},
	"split_out":      {"id", "type", "source", "output", "split", "destination", "retain", "missing_list", "null_list", "remove_source", "limits", "transition"},
	"state_modifier": {"id", "type", "template", "variables_to_clean", "input", "output", "transition"},
	"toolkit":        {"id", "type", "toolkit_name", "tool", "input_mapping", "input", "output", "structured_output", "transition"},
}

// NodeHasField reports whether a node of the type may carry the key.
func NodeHasField(nodeType, key string) bool {
	for _, field := range NodeFields[nodeType] {
		if field == key {
			return true
		}
	}
	for _, field := range NodeEnvelopeFields {
		if field == key {
			return true
		}
	}
	return false
}

// unknownNodeFields lists the keys of a node that its type does not take, sorted.
func unknownNodeFields(nodeType string, node map[string]any) []string {
	var unknown []string
	for key := range node {
		if !NodeHasField(nodeType, key) {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	return unknown
}
