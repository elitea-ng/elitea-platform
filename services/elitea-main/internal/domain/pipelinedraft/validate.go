// Package pipelinedraft is the pure part of drafting a pipeline: the canonical
// document, the validator, the reference documents and the patch of nodes. The
// MCP builder (internal/api/v2/mcp) and the AI draft routes
// (internal/api/v2/drafts) both call it, so they teach the model one format and
// apply one validator. Nothing here reads a database or stores a thing.
package pipelinedraft

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

const (
	maxPipelineStateKeys        = 256
	maxPipelineStaticInterrupts = 128
	maxPipelineTemplateBytes    = 64 * 1024
	maxValidationErrorsReported = 32
	maxValidationWarnings       = 16
	MaxValidationMessageRunes   = 240
	MaxBatchNodes               = 16
	maxPipelineNodeSnippetBytes = 64 * 1024
)

var (
	pipelineStateKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	fstringVarPattern       = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	jinjaTagNamePattern     = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)`)
	jinjaIdentPattern       = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\b`)
	jinjaFilterCallPattern  = regexp.MustCompile(`\|\s*[A-Za-z_][A-Za-z0-9_]*`)
)

// Doc is the canonical JSON document stored in `pipeline_draft_sessions.doc_json`.
type Doc struct {
	Name             string           `json:"name"`
	Description      string           `json:"description,omitempty"`
	Trigger          string           `json:"trigger"`
	State            map[string]any   `json:"state"`
	EntryPoint       string           `json:"entry_point,omitempty"`
	Nodes            []map[string]any `json:"nodes"`
	InterruptBefore  []string         `json:"interrupt_before,omitempty"`
	InterruptAfter   []string         `json:"interrupt_after,omitempty"`
	PipelineSettings map[string]any   `json:"pipeline_settings,omitempty"`
	BaseRawSHA       string           `json:"base_raw_sha,omitempty"`
}

// Issue is one structured error or warning from pipeline validation.
type Issue struct {
	Rule       string `json:"rule"`
	NodeID     string `json:"node_id,omitempty"`
	Field      string `json:"field,omitempty"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
}

// Topology summarizes graph connectivity for connect_edges / validate.
type Topology struct {
	EntryPoint  string   `json:"entry_point"`
	NodeCount   int      `json:"node_count"`
	Unreachable []string `json:"unreachable"`
	PathsToEnd  bool     `json:"paths_to_end"`
}

// Report is the bounded output of validate_pipeline_yaml.
type Report struct {
	OK                 bool      `json:"ok"`
	Errors             []Issue   `json:"errors"`
	Warnings           []Issue   `json:"warnings"`
	InstructionsSHA256 string    `json:"instructions_sha256"`
	YAMLBytes          int       `json:"yaml_bytes"`
	Topology           *Topology `json:"topology,omitempty"`
	// Structural says the document could not be walked (it is not one mapping,
	// it breaks a size limit, it has no nodes): the checks that need a walk, and
	// the project's rule checks, do not run. Callers stop on it.
	Structural bool `json:"-"`
}

func (r *Report) AddError(rule, nodeID, field, msg, suggestion string) {
	if len(r.Errors) >= maxValidationErrorsReported {
		return
	}
	r.OK = false
	r.Errors = append(r.Errors, Issue{
		Rule:       rule,
		NodeID:     nodeID,
		Field:      field,
		Message:    TruncateUTF8(msg, MaxValidationMessageRunes),
		Suggestion: TruncateUTF8(suggestion, MaxValidationMessageRunes),
	})
}

func (r *Report) AddWarning(rule, nodeID, field, msg, suggestion string) {
	if len(r.Warnings) >= maxValidationWarnings {
		return
	}
	r.Warnings = append(r.Warnings, Issue{
		Rule:       rule,
		NodeID:     nodeID,
		Field:      field,
		Message:    TruncateUTF8(msg, MaxValidationMessageRunes),
		Suggestion: TruncateUTF8(suggestion, MaxValidationMessageRunes),
	})
}

func TruncateUTF8(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes-1 {
			b.WriteRune('…')
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// RenderCanonicalYAML renders a Doc into deterministic, anchor-free YAML
// bounded by pipelinelimits.MaxInstructionsBytes.
func (d *Doc) RenderCanonicalYAML() (string, error) {
	if d == nil {
		return "", errors.New("draft document is nil")
	}
	ordered := yaml.Node{Kind: yaml.MappingNode}
	addPair := func(key string, val any) error {
		keyNode := &yaml.Node{Kind: yaml.ScalarNode, Value: key}
		rawVal, err := yaml.Marshal(val)
		if err != nil {
			return err
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(rawVal, &doc); err != nil {
			return err
		}
		valNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
		if len(doc.Content) == 1 {
			valNode = doc.Content[0]
		}
		ordered.Content = append(ordered.Content, keyNode, valNode)
		return nil
	}

	stateVal := d.State
	if stateVal == nil {
		stateVal = map[string]any{}
	}
	if err := addPair("state", stateVal); err != nil {
		return "", err
	}
	if d.EntryPoint != "" {
		if err := addPair("entry_point", d.EntryPoint); err != nil {
			return "", err
		}
	}
	nodesVal := d.Nodes
	if nodesVal == nil {
		nodesVal = []map[string]any{}
	}
	if err := addPair("nodes", nodesVal); err != nil {
		return "", err
	}
	if len(d.InterruptBefore) > 0 {
		if err := addPair("interrupt_before", d.InterruptBefore); err != nil {
			return "", err
		}
	}
	if len(d.InterruptAfter) > 0 {
		if err := addPair("interrupt_after", d.InterruptAfter); err != nil {
			return "", err
		}
	}

	encoded, err := yaml.Marshal(&ordered)
	if err != nil {
		return "", err
	}
	if len(encoded) > pipelinelimits.MaxInstructionsBytes {
		return "", pipelinelimits.ErrInstructionsTooLarge
	}
	return string(encoded), nil
}

// ParseDoc parses an existing pipeline YAML into a Doc
// after enforcing pipelinelimits.Check (size + anchor/alias expansion bounds).
func ParseDoc(name, desc, trigger, rawYAML string) (*Doc, error) {
	if len(rawYAML) > pipelinelimits.MaxInstructionsBytes {
		return nil, pipelinelimits.ErrInstructionsTooLarge
	}
	if err := pipelinelimits.Check(rawYAML); err != nil {
		return nil, err
	}
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(rawYAML), &parsed); err != nil {
		return nil, fmt.Errorf("invalid pipeline YAML: %w", err)
	}
	if parsed == nil {
		parsed = map[string]any{}
	}
	doc := &Doc{
		Name:        name,
		Description: desc,
		Trigger:     trigger,
		State:       map[string]any{},
		Nodes:       []map[string]any{},
	}
	if ep, ok := parsed["entry_point"].(string); ok {
		doc.EntryPoint = ep
	}
	if rawState, ok := parsed["state"].(map[string]any); ok {
		doc.State = NormalizeMap(rawState)
	}
	if rawNodes, ok := parsed["nodes"].([]any); ok {
		for _, item := range rawNodes {
			if m, ok := item.(map[string]any); ok {
				doc.Nodes = append(doc.Nodes, NormalizeMap(m))
			}
		}
	}
	if rawIB, ok := parsed["interrupt_before"].([]any); ok {
		for _, v := range rawIB {
			if s, ok := v.(string); ok {
				doc.InterruptBefore = append(doc.InterruptBefore, s)
			}
		}
	}
	if rawIA, ok := parsed["interrupt_after"].([]any); ok {
		for _, v := range rawIA {
			if s, ok := v.(string); ok {
				doc.InterruptAfter = append(doc.InterruptAfter, s)
			}
		}
	}
	return doc, nil
}

func normalizeYAMLValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return NormalizeMap(typed)
	case map[any]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			out[fmt.Sprint(k)] = normalizeYAMLValue(val)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = normalizeYAMLValue(item)
		}
		return out
	default:
		return v
	}
}

func NormalizeMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = normalizeYAMLValue(v)
	}
	return out
}

func reservedUserStateKey(key string) bool {
	if strings.HasPrefix(key, "__elitea_") {
		return true
	}
	switch key {
	case "output", "result", "router_output", "elitea_response", "printer_output",
		"state_types", "context_info", "hitl_decisions", "hitl_interrupt",
		"parallel_tasks", "parallel_parked", "parallel_dispatch", "dispatch_epoch",
		"_pipeline_blocked", "session_id", "thread_id", "execution_finished", "chat_history":
		return true
	}
	return false
}

var BuiltInChannels = map[string]string{
	"input":           "str",
	"messages":        "list",
	"output":          "str",
	"result":          "str",
	"router_output":   "str",
	"elitea_response": "str",
	"printer_output":  "str",
	"session_id":      "str",
	"node_errors":     "list",
	// The channels the Worker's admission lets a node read without a
	// declaration (compiler.rs builtin_state_key). chat_history is the reader's
	// context view: read by name, never written (R_CHAT_HISTORY_WRITE).
	"chat_history":      "list",
	"state_types":       "dict",
	"context_info":      "dict",
	"hitl_decisions":    "list",
	"hitl_interrupt":    "dict",
	"parallel_tasks":    "list",
	"_pipeline_blocked": "bool",
}

// ValidateStateMap validates pipeline `state` declarations and returns normalized types and reducers.
func ValidateStateMap(raw map[string]any) (map[string]string, map[string]string, []Issue) {
	var issues []Issue
	types := make(map[string]string, len(raw))
	reducers := make(map[string]string)

	if len(raw) > maxPipelineStateKeys {
		issues = append(issues, Issue{
			Rule:       "R_STATE_LIMIT",
			Field:      "state",
			Message:    fmt.Sprintf("state declares %d keys (max %d)", len(raw), maxPipelineStateKeys),
			Suggestion: "Reduce state keys to <= 256.",
		})
		return types, reducers, issues
	}

	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, key := range keys {
		if !pipelineStateKeyPattern.MatchString(key) || reservedUserStateKey(key) {
			issues = append(issues, Issue{
				Rule:       "R_STATE_KEY",
				Field:      "state." + key,
				Message:    fmt.Sprintf("state key %q is malformed or reserved for runtime internals", key),
				Suggestion: "Use an alphanumeric/underscore name outside reserved runtime keys.",
			})
			continue
		}
		rawVal := raw[key]
		var kindStr, reducerStr string
		var defaultVal any
		var hasDefault bool
		switch typed := rawVal.(type) {
		case string:
			kindStr = typed
		case map[string]any:
			for fieldKey := range typed {
				if fieldKey != "type" && fieldKey != "value" && fieldKey != "reducer" {
					issues = append(issues, Issue{
						Rule:    "R_STATE_FIELD",
						Field:   "state." + key + "." + fieldKey,
						Message: fmt.Sprintf("unknown state descriptor field %q on %q", fieldKey, key),
					})
				}
			}
			kindStr, _ = typed["type"].(string)
			reducerStr, _ = typed["reducer"].(string)
			if v, ok := typed["value"]; ok && v != nil {
				defaultVal = v
				hasDefault = true
			}
		default:
			issues = append(issues, Issue{
				Rule:    "R_STATE_TYPE",
				Field:   "state." + key,
				Message: fmt.Sprintf("state declaration for %q must be a type string or {type, value?, reducer?}", key),
			})
			continue
		}

		normalizedType := ""
		switch kindStr {
		case "str", "string":
			normalizedType = "str"
		case "int", "number":
			normalizedType = "int"
		case "float":
			normalizedType = "float"
		case "bool":
			normalizedType = "bool"
		case "list":
			normalizedType = "list"
		case "dict", "json":
			// Issue 3549: the editor labels dict "Json"; legacy YAML says json.
			normalizedType = "dict"
		default:
			issues = append(issues, Issue{
				Rule:       "R_STATE_TYPE",
				Field:      "state." + key,
				Message:    fmt.Sprintf("unsupported state type %q for %q", kindStr, key),
				Suggestion: "Use one of: str, int, float, bool, list, dict (json is an alias of dict).",
			})
			continue
		}
		if (key == "input" && normalizedType != "str") || (key == "messages" && normalizedType != "list") {
			issues = append(issues, Issue{
				Rule:    "R_BUILTIN_STATE_TYPE",
				Field:   "state." + key,
				Message: fmt.Sprintf("built-in state key %q must have type %q", key, BuiltInChannels[key]),
			})
		}
		if hasDefault && !stateDefaultMatchesType(normalizedType, defaultVal) {
			issues = append(issues, Issue{
				Rule:    "R_STATE_DEFAULT",
				Field:   "state." + key + ".value",
				Message: fmt.Sprintf("default value for %q does not match declared type %q", key, normalizedType),
			})
		}
		if reducerStr != "" && reducerStr != "overwrite" {
			if key == "input" || key == "messages" {
				issues = append(issues, Issue{
					Rule:    "R_BUILTIN_REDUCER",
					Field:   "state." + key + ".reducer",
					Message: fmt.Sprintf("built-in state key %q cannot declare a reducer", key),
				})
			} else {
				wantType := map[string]string{
					"append":  "list",
					"sum_int": "int",
					"merge":   "dict",
				}[reducerStr]
				if wantType == "" {
					issues = append(issues, Issue{
						Rule:       "R_STATE_REDUCER",
						Field:      "state." + key + ".reducer",
						Message:    fmt.Sprintf("unsupported reducer %q on %q", reducerStr, key),
						Suggestion: "Use overwrite, append, sum_int, or merge.",
					})
				} else if wantType != normalizedType {
					issues = append(issues, Issue{
						Rule:    "R_STATE_REDUCER_TYPE",
						Field:   "state." + key + ".reducer",
						Message: fmt.Sprintf("reducer %q requires type %q, got %q", reducerStr, wantType, normalizedType),
					})
				} else {
					reducers[key] = reducerStr
				}
			}
		}
		types[key] = normalizedType
	}
	return types, reducers, issues
}

func stateDefaultMatchesType(kind string, val any) bool {
	switch kind {
	case "str":
		_, ok := val.(string)
		return ok
	case "bool":
		_, ok := val.(bool)
		return ok
	case "list":
		_, ok := val.([]any)
		return ok
	case "dict":
		_, ok := val.(map[string]any)
		return ok
	case "int":
		switch v := val.(type) {
		case int, int64, int32:
			return true
		case json.Number:
			_, err := v.Int64()
			return err == nil
		case float64:
			return v == float64(int64(v))
		default:
			return false
		}
	case "float":
		switch val.(type) {
		case int, int64, int32, float64, float32, json.Number:
			return true
		default:
			return false
		}
	default:
		return false
	}
}

// validateJinja2Syntax performs bounded, sandboxed parse-only validation (no runtime eval!)
// on Jinja2 expressions/templates used in `router.condition` and `state_modifier.template`.
func validateJinja2Syntax(tmpl string) string {
	if len(tmpl) > maxPipelineTemplateBytes {
		return fmt.Sprintf("Jinja2 template exceeds %d KiB", maxPipelineTemplateBytes/1024)
	}
	if strings.Contains(tmpl, "__") {
		return "dunder attribute access (`__`) is not allowed in Jinja2 templates"
	}
	var blockStack []string
	i := 0
	for i < len(tmpl) {
		openIdx := strings.IndexByte(tmpl[i:], '{')
		if openIdx < 0 {
			break
		}
		pos := i + openIdx
		if pos+1 >= len(tmpl) {
			break
		}
		next := tmpl[pos+1]
		switch next {
		case '{':
			closeIdx := findJinjaClose(tmpl, pos+2, "}}")
			if closeIdx < 0 {
				return "unclosed Jinja2 expression `{{ ... }}`"
			}
			expr := strings.TrimSpace(tmpl[pos+2 : closeIdx])
			if expr == "" {
				return "empty Jinja2 expression `{{ }}`"
			}
			i = closeIdx + 2
		case '%':
			closeIdx := findJinjaClose(tmpl, pos+2, "%}")
			if closeIdx < 0 {
				return "unclosed Jinja2 statement `{% ... %}`"
			}
			stmt := strings.TrimSpace(tmpl[pos+2 : closeIdx])
			if stmt == "" {
				return "empty Jinja2 statement `{% %}`"
			}
			m := jinjaTagNamePattern.FindStringSubmatch(stmt)
			if m == nil {
				return "malformed Jinja2 statement tag"
			}
			tag := m[1]
			switch tag {
			case "if":
				blockStack = append(blockStack, "if")
			case "elif", "else":
				if len(blockStack) == 0 || blockStack[len(blockStack)-1] != "if" {
					return fmt.Sprintf("Jinja2 `{%% %s %%}` without matching `{%% if %%}`", tag)
				}
			case "endif":
				if len(blockStack) == 0 || blockStack[len(blockStack)-1] != "if" {
					return "Jinja2 `{% endif %}` without matching `{% if %}`"
				}
				blockStack = blockStack[:len(blockStack)-1]
			case "for":
				blockStack = append(blockStack, "for")
			case "endfor":
				if len(blockStack) == 0 || blockStack[len(blockStack)-1] != "for" {
					return "Jinja2 `{% endfor %}` without matching `{% for %}`"
				}
				blockStack = blockStack[:len(blockStack)-1]
			case "set":
				// single-line variable assignment allowed
			default:
				return fmt.Sprintf("unsupported Jinja2 control tag %q", tag)
			}
			i = closeIdx + 2
		case '#':
			closeIdx := strings.Index(tmpl[pos+2:], "#}")
			if closeIdx < 0 {
				return "unclosed Jinja2 comment `{# ... #}`"
			}
			i = pos + 2 + closeIdx + 2
		default:
			i = pos + 1
		}
	}
	if len(blockStack) > 0 {
		return fmt.Sprintf("unclosed Jinja2 `{%% %s %%}` block", blockStack[len(blockStack)-1])
	}
	return ""
}

func findJinjaClose(s string, start int, marker string) int {
	var quote byte
	escaped := false
	for i := start; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 {
			switch ch {
			case '\\':
				escaped = true
			case quote:
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if strings.HasPrefix(s[i:], marker) {
			return i
		}
	}
	return -1
}

// validateCodeSyntax performs a lightweight structural/AST delimiter check on inline `code` nodes.
func validateCodeSyntax(language, src string) string {
	if strings.TrimSpace(src) == "" {
		return "code source cannot be empty"
	}
	if len(src) > 256*1024 {
		return "code source exceeds 256 KiB"
	}
	switch language {
	case "", "python", "javascript", "typescript", "rust":
	default:
		return fmt.Sprintf("unsupported code language %q (use python, javascript, typescript, or rust)", language)
	}
	// Check balanced (), [], {} outside single/double/triple quotes and line comments.
	var stack []byte
	var quote byte
	var tripleQuote byte
	escaped := false
	isPython := language == "" || language == "python"
	atLineStart := true
	for i := 0; i < len(src); i++ {
		ch := src[i]
		if tripleQuote != 0 {
			if escaped {
				escaped = false
				atLineStart = ch == '\n'
				continue
			}
			if ch == '\\' {
				escaped = true
				atLineStart = false
				continue
			}
			if ch == tripleQuote && i+2 < len(src) && src[i+1] == tripleQuote && src[i+2] == tripleQuote {
				tripleQuote = 0
				i += 2
			}
			atLineStart = ch == '\n'
			continue
		}
		if quote != 0 {
			if escaped {
				escaped = false
				atLineStart = ch == '\n'
				continue
			}
			if ch == '\\' {
				escaped = true
				atLineStart = false
				continue
			}
			if ch == quote {
				quote = 0
			}
			atLineStart = ch == '\n'
			continue
		}
		if isPython && ch == '#' {
			nl := strings.IndexByte(src[i:], '\n')
			if nl < 0 {
				break
			}
			i += nl
			atLineStart = true
			continue
		}
		if (language == "javascript" || language == "typescript" || language == "rust") && ch == '/' && i+1 < len(src) && src[i+1] == '/' {
			nl := strings.IndexByte(src[i:], '\n')
			if nl < 0 {
				break
			}
			i += nl
			atLineStart = true
			continue
		}
		if isPython && atLineStart && isTopLevelPythonReturn(src[i:]) {
			return "Python code nodes evaluate the last expression as the result; do not use top-level 'return' (read inputs from 'elitea_state')"
		}
		atLineStart = ch == '\n'
		switch ch {
		case '\'', '"':
			if isPython && i+2 < len(src) && src[i+1] == ch && src[i+2] == ch {
				tripleQuote = ch
				i += 2
			} else {
				quote = ch
			}
		case '(', '[', '{':
			stack = append(stack, ch)
		case ')', ']', '}':
			if len(stack) == 0 {
				return fmt.Sprintf("unmatched closing %q in code", ch)
			}
			open := stack[len(stack)-1]
			if (ch == ')' && open != '(') || (ch == ']' && open != '[') || (ch == '}' && open != '{') {
				return fmt.Sprintf("mismatched delimiter %q (expected closing for %q)", ch, open)
			}
			stack = stack[:len(stack)-1]
		}
	}
	if tripleQuote != 0 {
		return "unclosed triple-quoted string literal in code"
	}
	if quote != 0 {
		return "unclosed string literal in code"
	}
	if len(stack) > 0 {
		return fmt.Sprintf("unclosed delimiter %q in code", stack[len(stack)-1])
	}
	return ""
}

func isTopLevelPythonReturn(tail string) bool {
	if !strings.HasPrefix(tail, "return") {
		return false
	}
	if len(tail) == len("return") {
		return true
	}
	switch tail[len("return")] {
	case ' ', '\t', '\r', '\n', '(', '[', '{', '\'', '"', '\\':
		return true
	default:
		return false
	}
}

// Options say what a definition is validated as.
type Options struct {
	// Name is the pipeline's own name, so a node that names it is a self-cycle.
	Name string
	// Trigger is chat, schedule or webhook; the last two cannot pause.
	Trigger string
	// ApplicationID is the saved pipeline, or nil for a draft that has none.
	ApplicationID *objectids.ApplicationID
}

// Validate validates a raw pipeline YAML document: the pipelinelimits, the
// expansion bounds, the semantic rules of every node, and the Worker's
// admission rules. It reads nothing from a database. What needs the project
// (action rules, composition cycles, toolkits) is checked by the caller.
func Validate(opts Options, rawYAML string) Report {
	draftName, triggerType, appID := opts.Name, opts.Trigger, opts.ApplicationID
	report := Report{
		OK:                 true,
		Errors:             []Issue{},
		Warnings:           []Issue{},
		InstructionsSHA256: InstructionsSHA256(rawYAML),
		YAMLBytes:          len(rawYAML),
	}

	if len(rawYAML) > pipelinelimits.MaxInstructionsBytes {
		report.AddError("R_YAML_SIZE", "", "", pipelinelimits.ErrInstructionsTooLarge.Error(), "Reduce pipeline YAML size to <= 512 KiB.")
		report.Structural = true
		return report
	}
	if strings.TrimSpace(rawYAML) == "" {
		report.AddError("R_YAML_EMPTY", "", "", "pipeline YAML cannot be empty", "Add nodes and entry_point first.")
		report.Structural = true
		return report
	}

	// 1. Parse YAML structure and check pipelinelimits (including expansion.go matching Rust bounded_yaml).
	var docRoot yaml.Node
	if err := yaml.NewDecoder(strings.NewReader(rawYAML)).Decode(&docRoot); err != nil || len(docRoot.Content) != 1 {
		report.AddError("R_YAML_SYNTAX", "", "", "pipeline YAML could not be parsed as a single mapping document", "Fix YAML syntax errors.")
		report.Structural = true
		return report
	}
	if err := pipelinelimits.Check(rawYAML); err != nil {
		code := "R_PIPELINE_LIMITS"
		if refusal := pipelinelimits.Refusal(err); refusal != nil {
			code = refusal.Code
		}
		report.AddError(code, "", "", err.Error(), "Fix the reported node, setting, or YAML expansion limit.")
		report.Structural = true
		return report
	}

	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(rawYAML), &parsed); err != nil || parsed == nil {
		report.AddError("R_YAML_MAPPING", "", "", "pipeline YAML root must be a mapping", "Provide state, entry_point, and nodes.")
		report.Structural = true
		return report
	}
	parsed = NormalizeMap(parsed)

	// Reject unknown top-level keys (mirrors compiler.rs RawPipelineDefinition deny_unknown_fields).
	for key := range parsed {
		switch key {
		case "state", "entry_point", "nodes", "interrupt_before", "interrupt_after":
		default:
			report.AddError("R_TOPLEVEL_KEY", "", key, fmt.Sprintf("unknown top-level key %q", key), "Allowed keys: state, entry_point, nodes, interrupt_before, interrupt_after.")
		}
	}

	// 2. State validation.
	rawState, _ := parsed["state"].(map[string]any)
	stateTypes, stateReducers, stateIssues := ValidateStateMap(rawState)
	for _, iss := range stateIssues {
		report.AddError(iss.Rule, iss.NodeID, iss.Field, iss.Message, iss.Suggestion)
	}
	knownVars := make(map[string]string, len(stateTypes)+len(BuiltInChannels))
	for k, v := range BuiltInChannels {
		knownVars[k] = v
	}
	for k, v := range stateTypes {
		knownVars[k] = v
	}

	// 3. Nodes validation.
	rawNodes, ok := parsed["nodes"].([]any)
	if !ok || len(rawNodes) == 0 {
		report.AddError("R_NODES_EMPTY", "", "nodes", "pipeline must declare at least 1 node", "Add nodes with add_or_update_nodes.")
		report.Structural = true
		return report
	}
	if len(rawNodes) > pipelinelimits.MaxNodes {
		report.AddError("R_NODES_LIMIT", "", "nodes", pipelinelimits.ErrTooManyNodes.Error(), "Split into sub-pipelines.")
		report.Structural = true
		return report
	}

	admittedSet := make(map[string]struct{}, len(pipelinelimits.AdmittedNodeTypes()))
	for _, nt := range pipelinelimits.AdmittedNodeTypes() {
		admittedSet[nt] = struct{}{}
	}

	nodeMap := make(map[string]map[string]any, len(rawNodes))
	nodeOrder := make([]string, 0, len(rawNodes))
	fanoutOwned := make(map[string]bool)
	mapWorkerExtras := make(map[string]map[string]bool) // workerID -> {item, index}

	for idx, rawItem := range rawNodes {
		node, isMap := rawItem.(map[string]any)
		if !isMap {
			report.AddError("R_NODE_SHAPE", fmt.Sprintf("nodes[%d]", idx), "", "each node must be a YAML mapping", "")
			continue
		}
		nodeID, _ := node["id"].(string)
		if nodeID == "" {
			if numID, ok := IntegerArg(node["id"]); ok {
				nodeID = strconv.FormatInt(numID, 10)
			}
		}
		if !pipelinelimits.ValidGraphID(nodeID) {
			report.AddError("R_NODE_ID", nodeID, "id", fmt.Sprintf("node[%d] has missing or invalid id %q", idx, nodeID), "Use 1..128 chars matching ^[A-Za-z0-9_.:-]+$.")
			continue
		}
		if _, dup := nodeMap[nodeID]; dup {
			report.AddError("R_NODE_DUPLICATE", nodeID, "id", fmt.Sprintf("duplicate node id %q", nodeID), "Give every node a unique id.")
			continue
		}
		nodeMap[nodeID] = node
		nodeOrder = append(nodeOrder, nodeID)

		nodeType, _ := node["type"].(string)
		if _, ok := admittedSet[nodeType]; !ok {
			report.AddError("R_NODE_TYPE", nodeID, "type", fmt.Sprintf("node %q uses unsupported type %q", nodeID, nodeType), "Use an admitted node type from get_pipeline_docs('overview').")
			continue
		}
		for _, key := range unknownNodeFields(nodeType, node) {
			suggestion := "Remove the key; the worker refuses a " + nodeType + " node that has it."
			if key == "transition" {
				suggestion = "A " + nodeType + " node has no transition; its edges are its own fields (see get_pipeline_docs)."
			}
			report.AddError("R_NODE_FIELD_UNKNOWN", nodeID, key, fmt.Sprintf("node %q (%s) has the key %q, which that node type does not take", nodeID, nodeType, key), suggestion)
		}
		if nodeType == "printer" {
			report.AddWarning("W_NODE_DEPRECATED", nodeID, "type", fmt.Sprintf("node %q uses deprecated type 'printer'", nodeID), "Prefer 'hitl' or state output.")
		}
		if (triggerType == "schedule" || triggerType == "webhook") && (nodeType == "hitl" || nodeType == "printer") {
			report.AddError("R_TRIGGER_PAUSE", nodeID, "type", fmt.Sprintf("node %q (%s) cannot run under %q trigger", nodeID, nodeType, triggerType), "Remove interactive pause nodes or use 'chat' trigger.")
		}
		if nodeType == "parallel" {
			if branches, ok := node["branches"].([]any); ok {
				for _, b := range branches {
					if bm, ok := b.(map[string]any); ok {
						if target, _ := bm["node"].(string); target != "" {
							fanoutOwned[target] = true
						}
					}
				}
			}
		}
		if nodeType == "map" {
			if worker, _ := node["worker"].(string); worker != "" {
				fanoutOwned[worker] = true
				itemKey, _ := node["item"].(string)
				indexKey, _ := node["index"].(string)
				if mapWorkerExtras[worker] == nil {
					mapWorkerExtras[worker] = map[string]bool{}
				}
				if itemKey != "" {
					mapWorkerExtras[worker][itemKey] = true
				}
				if indexKey != "" {
					mapWorkerExtras[worker][indexKey] = true
				}
			}
		}
	}

	// Validate each node's semantics, placeholders, Jinja2, code, outputs, and edges.
	for _, nodeID := range nodeOrder {
		node := nodeMap[nodeID]
		nodeType, _ := node["type"].(string)
		localVars := make(map[string]string, len(knownVars)+2)
		for k, v := range knownVars {
			localVars[k] = v
		}
		for extra := range mapWorkerExtras[nodeID] {
			localVars[extra] = "any"
		}
		ValidateNode(nodeID, nodeType, node, nodeMap, fanoutOwned[nodeID], localVars, stateReducers, draftName, appID, false, &report)
	}

	// 4. Entry point & static interrupts.
	entryPoint, _ := parsed["entry_point"].(string)
	if !pipelinelimits.ValidGraphID(entryPoint) {
		report.AddError("R_ENTRY_POINT", "", "entry_point", fmt.Sprintf("entry_point %q is missing or malformed", entryPoint), "Set entry_point via connect_edges.")
	} else if _, ok := nodeMap[entryPoint]; !ok {
		report.AddError("R_ENTRY_POINT_MISSING", "", "entry_point", fmt.Sprintf("entry_point %q does not match any node id", entryPoint), "Set entry_point to a declared node.")
	} else if fanoutOwned[entryPoint] {
		report.AddError("R_ENTRY_POINT_OWNED", "", "entry_point", fmt.Sprintf("entry_point %q cannot be a Parallel branch or Map worker", entryPoint), "Use a top-level node as entry_point.")
	}

	for _, field := range []string{"interrupt_before", "interrupt_after"} {
		if rawList, ok := parsed[field].([]any); ok {
			if len(rawList) > maxPipelineStaticInterrupts {
				report.AddError("R_INTERRUPT_LIMIT", "", field, fmt.Sprintf("%s exceeds %d items", field, maxPipelineStaticInterrupts), "")
			}
			seenInt := map[string]bool{}
			for _, item := range rawList {
				target, _ := item.(string)
				if _, exists := nodeMap[target]; !exists || seenInt[target] || fanoutOwned[target] {
					report.AddError("R_INTERRUPT_TARGET", target, field, fmt.Sprintf("%s target %q must name a unique top-level node", field, target), "")
				}
				seenInt[target] = true
			}
		}
	}

	// 5. Topology reachability summary.
	if entryPoint != "" && nodeMap[entryPoint] != nil {
		topo := ComputeTopology(entryPoint, nodeMap, fanoutOwned)
		report.Topology = &topo
		if len(topo.Unreachable) > 0 {
			report.AddWarning("W_UNREACHABLE_NODES", "", "nodes", fmt.Sprintf("unreachable nodes from %q: %s", entryPoint, strings.Join(topo.Unreachable, ", ")), "Connect them via connect_edges or remove unused nodes.")
		}
		if !topo.PathsToEnd {
			report.AddWarning("W_NO_PATH_TO_END", "", "nodes", "no path from entry_point reaches END", "Ensure at least one node transitions or routes to END.")
		}
	}

	// 5b. Worker admission parity (#4245): the rules the Worker applies to a
	// stored definition. The checks above name their own rules; this is the
	// one that cannot disagree with a run's start, so a pipeline that passes
	// here is not refused by the Worker for a rule main knows.
	if report.OK {
		if err := pipelinelimits.CheckDefinition(rawYAML); err != nil {
			code, message := "R_ADMISSION", err.Error()
			nodeID, field := "", ""
			if refusal := pipelinelimits.Refusal(err); refusal != nil {
				code, message = refusal.Code, refusal.Message
			}
			if issue := pipelinelimits.IssueOf(err); issue != nil {
				nodeID, field = issue.Node, issue.Field
			}
			report.AddError(code, nodeID, field, message, "Fix the reported node or field; the Worker refuses this definition.")
		}
	}

	return report
}

func ValidateNode(
	nodeID, nodeType string,
	node map[string]any,
	allNodes map[string]map[string]any,
	isOwned bool,
	knownVars map[string]string,
	stateReducers map[string]string,
	draftName string,
	appID *objectids.ApplicationID,
	allowDeferredEdges bool,
	report *Report,
) {
	// Validate required fields per node type.
	switch nodeType {
	case "agent":
		toolAlias, _ := node["tool"].(string)
		if strings.TrimSpace(toolAlias) == "" {
			report.AddError("R_AGENT_TOOL", nodeID, "tool", fmt.Sprintf("agent node %q requires 'tool' alias", nodeID), "Set tool to an attached agent or pipeline name.")
		} else if (draftName != "" && toolAlias == draftName) || (appID != nil && toolAlias == appID.String()) {
			report.AddError(applicationcomposition.Code, nodeID, "tool", fmt.Sprintf("agent node %q creates a recursive self-cycle on %q", nodeID, toolAlias), "Remove the self-reference.")
		}
		validateNodeInputMapping(nodeID, node["input_mapping"], true, knownVars, report)
	case "toolkit", "mcp":
		tkName, _ := node["toolkit_name"].(string)
		toolName, _ := node["tool"].(string)
		if strings.TrimSpace(tkName) == "" {
			report.AddError("R_TOOLKIT_NAME", nodeID, "toolkit_name", fmt.Sprintf("%s node %q requires 'toolkit_name'", nodeType, nodeID), "")
		}
		if strings.TrimSpace(toolName) == "" {
			report.AddError("R_TOOL_NAME", nodeID, "tool", fmt.Sprintf("%s node %q requires 'tool'", nodeType, nodeID), "")
		}
		validateNodeInputMapping(nodeID, node["input_mapping"], false, knownVars, report)
	case "llm":
		validateNodeInputMapping(nodeID, node["input_mapping"], false, knownVars, report)
		validateAllowedInputMappingKeys(nodeID, node["input_mapping"], allowedLLMInputMappingKeys, "R_LLM_INPUT_MAPPING_KEY", "Use only allowed LLM input_mapping keys: system, task, chat_history, messages (use 'task' instead of 'prompt').", report)
	case "code":
		lang, _ := node["language"].(string)
		codeSrc := extractCodeSourceString(node["code"], knownVars, nodeID, report)
		if msg := validateCodeSyntax(lang, codeSrc); msg != "" {
			report.AddError("R_CODE_SYNTAX", nodeID, "code", fmt.Sprintf("node %q: %s", nodeID, msg), "Fix code syntax or delimiters.")
		}
		validateCodePackageLock(nodeID, node, report)
		if structured, _ := node["structured_output"].(bool); !structured {
			if rawOut, ok := node["output"].([]any); ok {
				nonMsgOutputs := 0
				for _, item := range rawOut {
					if key, _ := item.(string); key != "" && key != "messages" {
						nonMsgOutputs++
					}
				}
				if nonMsgOutputs > 1 {
					report.AddWarning("W_CODE_STRUCTURED_OUTPUT", nodeID, "structured_output", "code node declares multiple outputs without structured_output: true; set structured_output: true when returning a {key: value} dict", "Add structured_output: true if the code returns a dict keyed by output names.")
				}
			}
		}
	case "http":
		rev, ok := IntegerArg(node["revision"])
		if !ok || rev != 2 {
			report.AddError("R_HTTP_REVISION", nodeID, "revision", fmt.Sprintf("http node %q requires revision: 2", nodeID), "")
		}
		if op, _ := node["operation"].(string); strings.TrimSpace(op) == "" {
			report.AddError("R_HTTP_OP", nodeID, "operation", fmt.Sprintf("http node %q requires 'operation'", nodeID), "")
		}
		if _, ok := node["request"].(map[string]any); !ok {
			report.AddError("R_HTTP_REQ", nodeID, "request", fmt.Sprintf("http node %q requires 'request' mapping", nodeID), "")
		}
		if _, ok := node["response"].(map[string]any); !ok {
			report.AddError("R_HTTP_RESP", nodeID, "response", fmt.Sprintf("http node %q requires 'response' mapping", nodeID), "")
		}
	case "db":
		if op, _ := node["operation"].(string); strings.TrimSpace(op) == "" {
			report.AddError("R_DB_OP", nodeID, "operation", fmt.Sprintf("db node %q requires 'operation'", nodeID), "")
		}
		if stmts, ok := node["statements"].([]any); !ok || len(stmts) == 0 {
			report.AddError("R_DB_STMTS", nodeID, "statements", fmt.Sprintf("db node %q requires non-empty 'statements'", nodeID), "")
		}
	case "decision":
		targets, ok := node["nodes"].([]any)
		if (!ok || len(targets) == 0) && !allowDeferredEdges {
			report.AddError("R_DECISION_NODES", nodeID, "nodes", fmt.Sprintf("decision node %q requires non-empty 'nodes' targets", nodeID), "")
		}
		for _, rawTarget := range targets {
			t, _ := rawTarget.(string)
			validateEdgeTarget(nodeID, "nodes", t, true, allNodes, report)
		}
		if defOut, _ := node["default_output"].(string); defOut != "" {
			validateEdgeTarget(nodeID, "default_output", defOut, true, allNodes, report)
		}
	case "router":
		cond, _ := node["condition"].(string)
		if strings.TrimSpace(cond) == "" {
			report.AddError("R_ROUTER_COND", nodeID, "condition", fmt.Sprintf("router node %q requires Jinja2 'condition'", nodeID), "")
		} else {
			if msg := validateJinja2Syntax(cond); msg != "" {
				report.AddError("R_JINJA_SYNTAX", nodeID, "condition", fmt.Sprintf("router node %q: %s", nodeID, msg), "")
			}
			validateJinjaInputVars(nodeID, "condition", cond, knownVars, report)
		}
		routes, _ := node["routes"].([]any)
		for _, rawTarget := range routes {
			t, _ := rawTarget.(string)
			validateEdgeTarget(nodeID, "routes", t, true, allNodes, report)
		}
		if defOut, _ := node["default_output"].(string); defOut != "" {
			validateEdgeTarget(nodeID, "default_output", defOut, true, allNodes, report)
		}
	case "state_modifier":
		tmpl, _ := node["template"].(string)
		cleanVars, _ := node["variables_to_clean"].([]any)
		if strings.TrimSpace(tmpl) == "" && len(cleanVars) == 0 {
			report.AddError("R_STATE_MOD_EMPTY", nodeID, "template", fmt.Sprintf("state_modifier node %q needs 'template' or 'variables_to_clean'", nodeID), "")
		}
		if tmpl != "" {
			if msg := validateJinja2Syntax(tmpl); msg != "" {
				report.AddError("R_JINJA_SYNTAX", nodeID, "template", fmt.Sprintf("state_modifier node %q: %s", nodeID, msg), "")
			}
			validateJinjaInputVars(nodeID, "template", tmpl, knownVars, report)
		}
	case "hitl":
		if msg, _ := node["user_message"].(string); msg != "" {
			validateFstringPlaceholders(nodeID, "user_message", msg, knownVars, report)
		}
		if routes, ok := node["routes"].(map[string]any); ok {
			for k, v := range routes {
				t, _ := v.(string)
				validateEdgeTarget(nodeID, "routes."+k, t, true, allNodes, report)
			}
		}
	case "parallel":
		branches, ok := node["branches"].([]any)
		if (!ok || len(branches) == 0) && !allowDeferredEdges {
			report.AddError("R_PARALLEL_BRANCHES", nodeID, "branches", fmt.Sprintf("parallel node %q requires non-empty 'branches'", nodeID), "")
		}
		for _, b := range branches {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			target, _ := bm["node"].(string)
			validateEdgeTarget(nodeID, "branches", target, false, allNodes, report)
		}
		if _, ok := node["wait"].(string); !ok {
			report.AddError("R_PARALLEL_WAIT", nodeID, "wait", fmt.Sprintf("parallel node %q requires 'wait' (all|any)", nodeID), "")
		}
		if _, ok := IntegerArg(node["max_concurrency"]); !ok {
			report.AddError("R_PARALLEL_CONCURRENCY", nodeID, "max_concurrency", fmt.Sprintf("parallel node %q requires integer 'max_concurrency'", nodeID), "")
		}
	case "map":
		worker, _ := node["worker"].(string)
		if worker == "" && !allowDeferredEdges {
			report.AddError("R_MAP_WORKER", nodeID, "worker", fmt.Sprintf("map node %q requires 'worker' node id", nodeID), "")
		} else if worker != "" {
			validateEdgeTarget(nodeID, "worker", worker, false, allNodes, report)
		}
		for _, req := range []string{"source", "item", "index", "destination"} {
			if s, _ := node[req].(string); strings.TrimSpace(s) == "" {
				report.AddError("R_MAP_FIELD", nodeID, req, fmt.Sprintf("map node %q requires %q", nodeID, req), "")
			}
		}
		if _, ok := IntegerArg(node["max_items"]); !ok {
			report.AddError("R_MAP_BOUNDS", nodeID, "max_items", fmt.Sprintf("map node %q requires integer 'max_items'", nodeID), "")
		}
		if _, ok := IntegerArg(node["max_concurrency"]); !ok {
			report.AddError("R_MAP_BOUNDS", nodeID, "max_concurrency", fmt.Sprintf("map node %q requires integer 'max_concurrency'", nodeID), "")
		}
	case "split_out":
		for _, req := range []string{"source", "destination"} {
			if s, _ := node[req].(string); strings.TrimSpace(s) == "" {
				report.AddError("R_SPLIT_FIELD", nodeID, req, fmt.Sprintf("split_out node %q requires %q", nodeID, req), "")
			}
		}
		if _, ok := node["split"].(map[string]any); !ok {
			report.AddError("R_SPLIT_SPEC", nodeID, "split", fmt.Sprintf("split_out node %q requires 'split' mapping", nodeID), "")
		}
	case "aggregate":
		if s, _ := node["source"].(string); strings.TrimSpace(s) == "" {
			report.AddError("R_AGG_SOURCE", nodeID, "source", fmt.Sprintf("aggregate node %q requires 'source'", nodeID), "")
		}
		if ops, ok := node["operations"].([]any); !ok || len(ops) == 0 {
			report.AddError("R_AGG_OPS", nodeID, "operations", fmt.Sprintf("aggregate node %q requires non-empty 'operations'", nodeID), "")
		}
	case "printer":
		if tr, _ := node["transition"].(string); strings.TrimSpace(tr) == "" && !allowDeferredEdges {
			report.AddError("R_PRINTER_TRANSITION", nodeID, "transition", fmt.Sprintf("printer node %q requires 'transition'", nodeID), "")
		}
		validateNodeInputMapping(nodeID, node["input_mapping"], false, knownVars, report)
		validateAllowedInputMappingKeys(nodeID, node["input_mapping"], allowedPrinterInputMappingKeys, "R_PRINTER_INPUT_MAPPING_KEY", "Printer node input_mapping only supports key 'printer'.", report)
	}

	// Check transition target (for non-router/decision/hitl nodes).
	if tr, hasTr := node["transition"].(string); hasTr && tr != "" {
		validateEdgeTarget(nodeID, "transition", tr, true, allNodes, report)
	}

	// Check declared `input` references against state/built-ins/map-worker locals.
	if rawIn, ok := node["input"].([]any); ok {
		for _, item := range rawIn {
			key, _ := item.(string)
			if key != "" && knownVars[key] == "" {
				report.AddError("R_INPUT_UNDECLARED", nodeID, "input", fmt.Sprintf("node %q input %q is not declared in pipeline state", nodeID, key), fmt.Sprintf("Declare %q under 'state'.", key))
			}
		}
	}

	// Check declared `output` keys against state/built-ins and reducer overwrite rules.
	if rawOut, ok := node["output"].([]any); ok {
		for _, item := range rawOut {
			key, _ := item.(string)
			if key == "" {
				continue
			}
			if key == "chat_history" {
				report.AddError("R_CHAT_HISTORY_WRITE", nodeID, "output", fmt.Sprintf("node %q writes \"chat_history\", which a node can read but cannot write", nodeID), "Write the result to a state variable you declare.")
				continue
			}
			if knownVars[key] == "" {
				report.AddError("R_OUTPUT_UNDECLARED", nodeID, "output", fmt.Sprintf("node %q output %q is not declared in pipeline state", nodeID, key), fmt.Sprintf("Declare %q under 'state'.", key))
			}
			if red := stateReducers[key]; red != "" && (isOwned || nodeType == "parallel" || nodeType == "split_out" || nodeType == "aggregate") {
				report.AddError("R_OVERWRITE_CHANNEL", nodeID, "output", fmt.Sprintf("node %q writes %q which has reducer %q; fan-out children and shaping/parallel nodes require overwrite channels", nodeID, key, red), "Remove reducer or use a separate overwrite state key.")
			}
		}
	}
}

var (
	allowedLLMInputMappingKeys = map[string]bool{
		"system":       true,
		"task":         true,
		"chat_history": true,
		"messages":     true,
	}
	allowedPrinterInputMappingKeys = map[string]bool{
		"printer": true,
	}
)

func validateAllowedInputMappingKeys(nodeID string, raw any, allowed map[string]bool, rule, suggestion string, report *Report) {
	mapping, ok := raw.(map[string]any)
	if !ok || len(mapping) == 0 {
		return
	}
	keys := make([]string, 0, len(mapping))
	for k := range mapping {
		if !allowed[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		report.AddError(rule, nodeID, "input_mapping."+k, fmt.Sprintf("node %q input_mapping key %q is not supported", nodeID, k), suggestion)
	}
}

func validateNodeInputMapping(nodeID string, raw any, requireTask bool, knownVars map[string]string, report *Report) {
	if raw == nil {
		if requireTask {
			report.AddError("R_INPUT_MAPPING", nodeID, "input_mapping", fmt.Sprintf("agent node %q requires 'input_mapping' with 'task'", nodeID), "")
		}
		return
	}
	mapping, ok := raw.(map[string]any)
	if !ok {
		report.AddError("R_INPUT_MAPPING", nodeID, "input_mapping", fmt.Sprintf("node %q input_mapping must be an object", nodeID), "")
		return
	}
	if requireTask {
		if _, hasTask := mapping["task"]; !hasTask {
			report.AddError("R_AGENT_TASK", nodeID, "input_mapping.task", fmt.Sprintf("agent node %q input_mapping requires 'task'", nodeID), "")
		}
	}
	for paramName, rawEntry := range mapping {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			report.AddError("R_INPUT_MAPPING_ENTRY", nodeID, "input_mapping."+paramName, fmt.Sprintf("node %q input_mapping.%s must be {type, value}", nodeID, paramName), "")
			continue
		}
		kind, _ := entry["type"].(string)
		switch kind {
		case "fixed":
			// literal value
		case "variable":
			varName, _ := entry["value"].(string)
			if varName == "" || knownVars[varName] == "" {
				report.AddError("R_VAR_UNDECLARED", nodeID, "input_mapping."+paramName, fmt.Sprintf("node %q input_mapping.%s references undeclared variable %q", nodeID, paramName, varName), fmt.Sprintf("Declare %q in state.", varName))
			}
		case "fstring":
			tmpl, _ := entry["value"].(string)
			validateFstringPlaceholders(nodeID, "input_mapping."+paramName, tmpl, knownVars, report)
		default:
			report.AddError("R_INPUT_MAPPING_KIND", nodeID, "input_mapping."+paramName, fmt.Sprintf("node %q input_mapping.%s has invalid type %q (use fixed, variable, or fstring)", nodeID, paramName, kind), "")
		}
	}
}

func extractCodeSourceString(raw any, knownVars map[string]string, nodeID string, report *Report) string {
	switch typed := raw.(type) {
	case string:
		return typed
	case map[string]any:
		kind, _ := typed["type"].(string)
		val, _ := typed["value"].(string)
		switch kind {
		case "fixed":
			return val
		case "variable":
			if val == "" || knownVars[val] == "" {
				report.AddError("R_VAR_UNDECLARED", nodeID, "code", fmt.Sprintf("code node %q references undeclared variable %q", nodeID, val), "")
			}
			return "pass"
		case "fstring":
			validateFstringPlaceholders(nodeID, "code", val, knownVars, report)
			return val
		default:
			report.AddError("R_CODE_SOURCE", nodeID, "code", fmt.Sprintf("code node %q has invalid source type %q", nodeID, kind), "")
			return ""
		}
	default:
		report.AddError("R_CODE_SOURCE", nodeID, "code", fmt.Sprintf("code node %q requires 'code'", nodeID), "")
		return ""
	}
}

func validateFstringPlaceholders(nodeID, field, tmpl string, knownVars map[string]string, report *Report) {
	for _, match := range fstringVarPattern.FindAllStringSubmatch(tmpl, -1) {
		varName := match[1]
		if knownVars[varName] == "" {
			report.AddError("R_FSTRING_VAR", nodeID, field, fmt.Sprintf("node %q placeholder {%s} in %s is not declared in state", nodeID, varName, field), fmt.Sprintf("Add %q to pipeline state.", varName))
		}
	}
}

var jinjaKeywords = map[string]bool{
	"if": true, "elif": true, "else": true, "endif": true,
	"for": true, "in": true, "endfor": true, "set": true,
	"and": true, "or": true, "not": true, "is": true,
	"true": true, "false": true, "True": true, "False": true, "none": true, "None": true,
	"defined": true, "undefined": true, "length": true, "loop": true,
	"END": true,
}

func validateJinjaInputVars(nodeID, field, tmpl string, knownVars map[string]string, report *Report) {
	localVars := map[string]bool{"state": true}
	i := 0
	for i < len(tmpl) {
		openIdx := strings.IndexByte(tmpl[i:], '{')
		if openIdx < 0 {
			break
		}
		pos := i + openIdx
		if pos+1 >= len(tmpl) {
			break
		}
		var closeMarker string
		isStmt := false
		switch tmpl[pos+1] {
		case '{':
			closeMarker = "}}"
		case '%':
			closeMarker = "%}"
			isStmt = true
		case '#':
			closeIdx := strings.Index(tmpl[pos+2:], "#}")
			if closeIdx < 0 {
				return
			}
			i = pos + 2 + closeIdx + 2
			continue
		default:
			i = pos + 1
			continue
		}
		closeIdx := findJinjaClose(tmpl, pos+2, closeMarker)
		if closeIdx < 0 {
			break
		}
		rawExpr := strings.TrimSpace(tmpl[pos+2 : closeIdx])
		if isStmt {
			if rest, ok := strings.CutPrefix(rawExpr, "set "); ok {
				if eq := strings.IndexByte(rest, '='); eq > 0 {
					localVars[strings.TrimSpace(rest[:eq])] = true
					rawExpr = strings.TrimSpace(rest[eq+1:])
				}
			} else if rest, ok := strings.CutPrefix(rawExpr, "for "); ok {
				if inIdx := strings.Index(rest, " in "); inIdx > 0 {
					for _, lhs := range strings.Split(rest[:inIdx], ",") {
						localVars[strings.TrimSpace(lhs)] = true
					}
					rawExpr = strings.TrimSpace(rest[inIdx+4:])
				}
			}
		}
		// Strip quoted string literals first, then strip only Jinja filter names (`| filter`)
		// while preserving filter arguments and trailing boolean/comparison expressions.
		expr := jinjaFilterCallPattern.ReplaceAllString(stripQuotedStrings(rawExpr), " ")
		for _, m := range jinjaIdentPattern.FindAllStringSubmatchIndex(expr, -1) {
			name := expr[m[2]:m[3]]
			if m[2] > 0 && expr[m[2]-1] == '.' {
				continue
			}
			if jinjaKeywords[name] || localVars[name] || knownVars[name] != "" {
				continue
			}
			report.AddError("R_JINJA_VAR", nodeID, field, fmt.Sprintf("node %q Jinja2 template references undeclared variable %q", nodeID, name), fmt.Sprintf("Declare %q in pipeline state.", name))
		}
		i = closeIdx + 2
	}
}

func stripQuotedStrings(s string) string {
	var b strings.Builder
	var quote byte
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func validateEdgeTarget(nodeID, field, target string, allowEND bool, allNodes map[string]map[string]any, report *Report) {
	if target == "" {
		return
	}
	if target == "END" {
		if !allowEND {
			report.AddError("R_EDGE_TARGET", nodeID, field, fmt.Sprintf("node %q %s cannot target END", nodeID, field), "Target a declared worker/branch node id.")
		}
		return
	}
	if !pipelinelimits.ValidGraphID(target) {
		report.AddError("R_EDGE_TARGET", nodeID, field, fmt.Sprintf("node %q %s has invalid target %q", nodeID, field, target), "")
		return
	}
	if _, ok := allNodes[target]; !ok {
		report.AddError("R_EDGE_TARGET_MISSING", nodeID, field, fmt.Sprintf("node %q %s targets unknown node %q", nodeID, field, target), "Add the target node or use END.")
	}
}

func nodeOutgoingTargets(node map[string]any) []string {
	var out []string
	if tr, ok := node["transition"].(string); ok && tr != "" {
		out = append(out, tr)
	}
	if nodesList, ok := node["nodes"].([]any); ok {
		for _, v := range nodesList {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	if routesList, ok := node["routes"].([]any); ok {
		for _, v := range routesList {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	if routesMap, ok := node["routes"].(map[string]any); ok {
		for _, v := range routesMap {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	if defOut, ok := node["default_output"].(string); ok && defOut != "" {
		out = append(out, defOut)
	}
	if settings, ok := node["settings"].(map[string]any); ok {
		if errTr, ok := settings["error_transition"].(string); ok && errTr != "" {
			out = append(out, errTr)
		}
	}
	return out
}

func ComputeTopology(entryPoint string, nodeMap map[string]map[string]any, fanoutOwned map[string]bool) Topology {
	visited := make(map[string]bool, len(nodeMap))
	pathsToEnd := false
	queue := []string{entryPoint}
	visited[entryPoint] = true

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		node, ok := nodeMap[cur]
		if !ok {
			continue
		}
		targets := nodeOutgoingTargets(node)
		if len(targets) == 0 {
			// A node with no explicit transition terminates to END in LangGraph/ADK unless router/decision/hitl requires routes.
			nodeType, _ := node["type"].(string)
			if nodeType != "decision" && nodeType != "router" && nodeType != "hitl" {
				pathsToEnd = true
			}
		}
		for _, t := range targets {
			if t == "END" {
				pathsToEnd = true
				continue
			}
			if _, exists := nodeMap[t]; exists && !visited[t] {
				visited[t] = true
				queue = append(queue, t)
			}
		}
		// Mark parallel branches & map workers as reachable when their parent is reachable.
		if branches, ok := node["branches"].([]any); ok {
			for _, b := range branches {
				if bm, ok := b.(map[string]any); ok {
					if target, _ := bm["node"].(string); target != "" && nodeMap[target] != nil {
						visited[target] = true
					}
				}
			}
		}
		if worker, _ := node["worker"].(string); worker != "" && nodeMap[worker] != nil {
			visited[worker] = true
		}
	}

	var unreachable []string
	for id := range nodeMap {
		if !visited[id] && !fanoutOwned[id] {
			unreachable = append(unreachable, id)
		}
	}
	sort.Strings(unreachable)
	if unreachable == nil {
		unreachable = []string{}
	}
	return Topology{
		EntryPoint:  entryPoint,
		NodeCount:   len(nodeMap),
		Unreachable: unreachable,
		PathsToEnd:  pathsToEnd,
	}
}

// InstructionsSHA256 is the hex digest of a definition's text.
func InstructionsSHA256(instructions string) string {
	digest := sha256.Sum256([]byte(instructions))
	return fmt.Sprintf("%x", digest[:])
}

// IntegerArg reads a whole number out of a decoded JSON or YAML value.
func IntegerArg(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		if typed != float64(int64(typed)) {
			return 0, false
		}
		return int64(typed), true
	case json.Number:
		v, err := typed.Int64()
		return v, err == nil
	default:
		return 0, false
	}
}
