package eliteacore

// The import document of one agent file: the same mapping the web reader
// applies (apps/elitea-web/src/features/agent-lifecycle/lib/importMarkdown.ts,
// buildEntry), so that a file means the same thing in the editor's import and
// here, and the same validation (validateAgentEntry) judges it.

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// toolkitWish is one toolkit block of the file.
type toolkitWish struct {
	// index is the position in the file's `toolkits` list, for paths.
	index int
	// name is `ref`, else `toolkit`.
	name string
	// ref is true when the block names an existing toolkit by `ref`.
	ref bool
	// kind is the `type` of the block, "" when it names none (a `ref` may
	// name none; an entry without `ref` is `custom`, as the web reader reads it).
	kind     string
	settings map[string]any
	// selected is the selection of tools: the `tools` of the block, else
	// settings.selected_tools; nil when neither is a list.
	selected []any
	meta     any
	// keepReady is "Keep ready" (ADR-0073): the block's `keep_ready: true`. A
	// block without the key leaves it off, as a file is the whole source.
	keepReady bool
}

// path is the JSON path of one field of the block.
func (w toolkitWish) path(field string) string {
	return fmt.Sprintf("toolkits[%d].%s", w.index, field)
}

// agentEntry is a file read as an import entry.
type agentEntry struct {
	entry      map[string]any
	version    map[string]any
	isPipeline bool
	wishes     []toolkitWish
	warnings   []agentWarning
	dependsOn  []agentDependency
	// secretPaths lists where the file carries a secret.
	secretPaths []string
	// createOnly lists the keys the file carries that only the creation of an
	// agent reads (evaluation, memory_seeds).
	createOnly []string
}

// agentDependency is one attached agent or pipeline the file names.
type agentDependency struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Kind    string `json:"kind"`
}

func frontText(front map[string]any, key string) string {
	text, _ := front[key].(string)
	return text
}

func frontList(front map[string]any, key string) []any {
	list, _ := front[key].([]any)
	return list
}

func frontObject(front map[string]any, key string) map[string]any {
	object, _ := front[key].(map[string]any)
	return object
}

// agentMetaControlled are the meta keys a file owns: an apply replaces them,
// and keeps every other key of the stored meta.
func agentMetaControlled() []string {
	return append([]string{"step_limit", "internal_tools", keepReadyModulesKey, discoveryoff.MetaKey, "notes"}, richMetaKeys...)
}

// buildAgentEntry maps the front matter of a file to an import entry.
func buildAgentEntry(file *agentFile) agentEntry {
	front := file.Front
	built := agentEntry{isPipeline: file.AgentType == "pipeline"}
	name := file.Name

	instructions := strings.TrimSpace(file.Body)
	if built.isPipeline {
		instructions = pipelineInstructionsText(front)
	}

	llm := map[string]any{}
	for target, source := range map[string]string{
		"model_name": "model", "temperature": "temperature", "max_tokens": "max_tokens",
		"top_p": "top_p", "reasoning_effort": "reasoning_effort",
	} {
		if value, present := front[source]; present && value != nil {
			llm[target] = value
		}
	}
	meta := map[string]any{}
	for _, key := range agentMetaControlled() {
		if value, present := front[key]; present && value != nil {
			if key == "notes" {
				if text, isText := value.(string); !isText || len([]rune(text)) > 1000 {
					continue
				}
			}
			meta[key] = value
		}
	}
	keepready.Drop(meta)
	if _, stated := meta[discoveryoff.MetaKey]; stated {
		// A file states the key as true; false is the same as no key.
		discoveryoff.Set(meta, discoveryoff.Off(meta))
	}
	tags := []any{}
	for _, raw := range frontList(front, "tags") {
		switch typed := raw.(type) {
		case string:
			if trimmed := strings.TrimSpace(typed); trimmed != "" {
				tags = append(tags, map[string]any{"name": trimmed})
			}
		case map[string]any:
			if tagName, ok := typed["name"].(string); ok && tagName != "" {
				tags = append(tags, typed)
			}
		}
	}
	variables := frontList(front, "variables")
	if variables == nil {
		variables = []any{}
	}
	starters := frontList(front, "conversation_starters")
	if starters == nil {
		starters = []any{}
	}
	version := map[string]any{
		"name":                  file.Version,
		"instructions":          instructions,
		"agent_type":            file.AgentType,
		"llm_settings":          llm,
		"meta":                  meta,
		"variables":             variables,
		"conversation_starters": starters,
		"welcome_message":       frontText(front, "welcome_message"),
		"tags":                  tags,
	}
	if soul := frontObject(front, "soul"); soul != nil {
		version["soul"] = soul
	}
	if layout := frontObject(front, "pipeline_settings"); layout != nil {
		version["pipeline_settings"] = layout
	}
	entity := "agents"
	if built.isPipeline {
		entity = "pipelines"
	}
	entry := map[string]any{
		"entity":      entity,
		"name":        name,
		"description": file.Description,
		"versions":    []any{version},
	}
	if evaluation := frontObject(front, "evaluation"); evaluation != nil {
		if _, ok := evaluation["datasets"].([]any); ok {
			entry["evaluation"] = evaluation
		}
	}
	if seeds, ok := front["memory_seeds"].([]any); ok {
		entry["memory_seeds"] = seeds
	}
	built.entry, built.version = entry, version

	for position, raw := range frontList(front, "toolkits") {
		block, _ := raw.(map[string]any)
		wish := toolkitWish{index: position, kind: frontText(block, "type"), meta: block["meta"]}
		wish.keepReady, _ = block["keep_ready"].(bool)
		if ref, isText := block["ref"].(string); isText && strings.TrimSpace(ref) != "" {
			wish.ref, wish.name = true, strings.TrimSpace(ref)
		} else {
			wish.name = frontText(block, "toolkit")
			if wish.kind == "" {
				wish.kind = "custom"
			}
		}
		if wish.kind == "application" {
			built.warnings = append(built.warnings, agentWarning{
				Code: warnNestedNotApplied, Path: wish.path("type"),
				Message: "An attached agent in `toolkits` is not applied. The attachments of the agent on the server are kept.",
				Names:   []string{wish.name},
			})
			continue
		}
		wish.settings, _ = block["settings"].(map[string]any)
		if wish.settings == nil {
			wish.settings = map[string]any{}
		}
		if tools, isList := block["tools"].([]any); isList {
			wish.selected = tools
		} else if tools, isList := wish.settings["selected_tools"].([]any); isList {
			wish.selected = tools
		}
		built.wishes = append(built.wishes, wish)
	}

	for _, field := range []struct{ key, kind string }{{"nested_agents", "agent"}, {"nested_pipelines", "pipeline"}} {
		for _, raw := range frontList(front, field.key) {
			block, _ := raw.(map[string]any)
			nested := strings.TrimSpace(frontText(block, "name"))
			if nested == "" {
				continue
			}
			built.dependsOn = append(built.dependsOn, agentDependency{Name: nested, Version: frontText(block, "version"), Kind: field.kind})
		}
	}
	if len(built.dependsOn) > 0 {
		names := make([]string, 0, len(built.dependsOn))
		for _, dependency := range built.dependsOn {
			names = append(names, dependency.Name)
		}
		built.warnings = append(built.warnings, agentWarning{
			Code: warnNestedNotApplied, Path: "nested_agents",
			Message: "The agents and pipelines this file attaches are not attached by an apply. Apply their files first; the attachments the agent has on the server are kept.",
			Names:   names,
		})
	}
	if skills := frontList(front, "skills"); len(skills) > 0 {
		built.warnings = append(built.warnings, agentWarning{
			Code: warnSkillsNotApplied, Path: "skills",
			Message: "Skills in the file are not applied. The skills of the agent on the server are kept.",
		})
	}
	if _, present := front["avatar"]; (present && front["avatar"] != nil) || file.AvatarFiles > 0 {
		built.warnings = append(built.warnings, agentWarning{
			Code: warnAvatarNotApplied, Path: "avatar",
			Message: "The avatar of the file is not applied. The avatar of the agent on the server is kept.",
		})
	}
	for _, key := range []string{"evaluation", "memory_seeds"} {
		if front[key] != nil {
			built.createOnly = append(built.createOnly, key)
		}
	}
	if file.KeyDerived {
		built.warnings = append(built.warnings, agentWarning{
			Code: warnKeyDerived, Path: "key_derived",
			Message: "The key was made from the name when the file was exported. Check that it is the key you want: remove key_derived from the file to confirm it.",
		})
	}
	if unknown := unknownFrontKeys(front); len(unknown) > 0 {
		built.warnings = append(built.warnings, agentWarning{
			Code: warnFieldNotRead, Path: "front_matter", Names: unknown,
			Message: "The file format does not carry these fields. An apply does not read them.",
		})
	}
	built.secretPaths = agentSecretPaths(front, file.Body)
	return built
}

// pipelineInstructionsText is the YAML text of a pipeline's definition, the
// keys the web reader lifts out of the front matter, in its order.
func pipelineInstructionsText(front map[string]any) string {
	ordered := newOrderedMap()
	for _, key := range []string{"state", "entry_point", "interrupt_after", "interrupt_before", "nodes"} {
		if value, present := front[key]; present && value != nil {
			ordered.setAlways(key, value)
		}
	}
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(ordered); err != nil {
		return ""
	}
	_ = encoder.Close()
	return buffer.String()
}

// agentSecretPaths lists where the file carries a typed secret: a variable
// that looks like one (the publish rule, looksLikeSecret), and a typed value
// under a secret-named key in the settings of a toolkit block. A reference
// to a named secret, a withheld marker, a sealed value and a reference to a
// saved configuration are not secrets: they are what a file may carry.
func agentSecretPaths(front map[string]any, body string) []string {
	var found []string
	for position, raw := range frontList(front, "variables") {
		variable, _ := raw.(map[string]any)
		name, _ := variable["name"].(string)
		value, _ := variable["value"].(string)
		if looksLikeSecret(name, value) {
			found = append(found, fmt.Sprintf("variables[%d].value", position))
		}
	}
	for position, raw := range frontList(front, "toolkits") {
		block, _ := raw.(map[string]any)
		collectTypedSecrets(block["settings"], fmt.Sprintf("toolkits[%d].settings", position), &found)
	}
	collectTextSecrets(front, "", &found)
	if textHoldsSecret(body) {
		found = append(found, "body")
	}
	sort.Strings(found)
	return slices.Compact(found)
}

// agentFrontKeys are the top-level keys a file of the format carries. Any
// other key is read by nothing.
var agentFrontKeys = map[string]bool{
	"schema": true, "key": true, "key_derived": true, "name": true, "description": true, "version": true,
	"agent_type": true, "model": true, "temperature": true, "max_tokens": true, "top_p": true,
	"reasoning_effort": true, "step_limit": true, "internal_tools": true, keepReadyModulesKey: true, discoveryoff.MetaKey: true, "notes": true,
	"welcome_message": true, "conversation_starters": true, "variables": true, "tags": true,
	"toolkits": true, "nested_agents": true, "nested_pipelines": true, "skills": true, "avatar": true,
	"soul": true, "pipeline_settings": true, "evaluation": true, "memory_seeds": true,
	"state": true, "entry_point": true, "interrupt_after": true, "interrupt_before": true, "nodes": true,
}

func init() {
	for _, key := range richMetaKeys {
		agentFrontKeys[key] = true
	}
}

// unknownFrontKeys lists the top-level keys no reader of the format knows,
// sorted.
func unknownFrontKeys(front map[string]any) []string {
	var unknown []string
	for key := range front {
		if !agentFrontKeys[key] {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	return unknown
}

var (
	bearerTokenPattern = regexp.MustCompile(`Bearer\s+[A-Za-z0-9._~+/=-]{20,}`)
	privateKeyPattern  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY`)
	secretTokenChars   = func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("_.-+/", r)
	}
)

// textHoldsSecret reports whether free text holds a value of the shapes the
// publish rule knows (looksLikeSecret): a word that starts with the prefix of
// a provider's key and is long enough to be one, a bearer token, or a private
// key. It cannot find a password or a key with no known shape.
func textHoldsSecret(text string) bool {
	if text == "" {
		return false
	}
	if privateKeyPattern.MatchString(text) || bearerTokenPattern.MatchString(text) {
		return true
	}
	for _, word := range strings.FieldsFunc(text, secretTokenChars) {
		for _, prefix := range secretValuePrefixes {
			if prefix == "Bearer " || prefix == "-----BEGIN" {
				continue
			}
			if strings.HasPrefix(word, prefix) && len(word) >= len(prefix)+16 {
				return true
			}
		}
	}
	return false
}

// collectTextSecrets walks the front matter and lists the paths of the
// strings that hold a secret by textHoldsSecret.
func collectTextSecrets(value any, path string, found *[]string) {
	switch typed := value.(type) {
	case string:
		if textHoldsSecret(typed) {
			*found = append(*found, path)
		}
	case map[string]any:
		for key, inner := range typed {
			child := key
			if path != "" {
				child = path + "." + key
			}
			collectTextSecrets(inner, child, found)
		}
	case []any:
		for position, inner := range typed {
			collectTextSecrets(inner, fmt.Sprintf("%s[%d]", path, position), found)
		}
	}
}

func collectTypedSecrets(value any, path string, found *[]string) {
	switch typed := value.(type) {
	case map[string]any:
		for key, inner := range typed {
			child := path + "." + key
			if toolkits.IsSecretSettingKey(key) {
				if typedSecretValue(inner) {
					*found = append(*found, child)
				}
				continue
			}
			collectTypedSecrets(inner, child, found)
		}
	case []any:
		for position, inner := range typed {
			collectTypedSecrets(inner, fmt.Sprintf("%s[%d]", path, position), found)
		}
	}
}

// typedSecretValue is true for a plain, non-empty text or number under a
// secret-named key. A `{{secret.NAME}}` reference, a withheld marker, a sealed
// value, a configuration reference and an empty value are not typed secrets.
func typedSecretValue(value any) bool {
	switch typed := value.(type) {
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" || (strings.HasPrefix(trimmed, "{{secret.") && strings.HasSuffix(trimmed, "}}")) {
			return false
		}
		return true
	case map[string]any:
		if savedvalue.IsSealed(typed) || toolkitexport.IsWithheld(typed) || isConfigurationReference(typed) {
			return false
		}
		for _, inner := range typed {
			if typedSecretValue(inner) {
				return true
			}
		}
		return false
	case []any:
		for _, inner := range typed {
			if typedSecretValue(inner) {
				return true
			}
		}
		return false
	default:
		// A number or a flag under a secret-looking name (a token limit) is
		// not a credential.
		return false
	}
}
