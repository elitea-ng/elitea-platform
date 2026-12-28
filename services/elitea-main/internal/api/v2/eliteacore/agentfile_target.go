package eliteacore

// The version an apply leaves, and the changes from the one it found.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentrelease"
)

// agentLLMKeys are the settings a file owns, with the keys of the file.
var agentLLMKeys = []string{"model_name", "temperature", "max_tokens", "top_p", "reasoning_effort"}

// emptyStored reports a stored value a file leaves out because the export
// drops it: nothing, an empty text, list or object, zero, false, and the
// Auto marker of max_tokens.
func emptyStored(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case json.Number:
		return typed.String() == "0" || typed.String() == "-1"
	case float64:
		return typed == 0 || typed == -1
	default:
		return isEmptyValue(value)
	}
}

// canonical takes a document through JSON, so that two documents that mean
// the same compare equal whatever produced them.
func canonical(document map[string]any) map[string]any {
	encoded, err := json.Marshal(document)
	if err != nil {
		return document
	}
	decoded, err := agentrelease.DecodeObject(encoded)
	if err != nil {
		return document
	}
	return decoded
}

func canonicalValue(value any) any {
	wrapped := canonical(map[string]any{"v": value})
	return wrapped["v"]
}

func cloneMap(source map[string]any) map[string]any {
	if source == nil {
		return map[string]any{}
	}
	return maps.Clone(source)
}

// buildTarget fills ev.target and the plan's changes.
func (h *Handler) buildTarget(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval) error {
	file := in.file
	version := ev.built.version
	dropUnavailableImportedTools(version)
	cur := ev.current
	isNew := cur == nil

	// The model settings.
	fileLLM, _ := version["llm_settings"].(map[string]any)
	var llm map[string]any
	switch {
	case isNew:
		if !ev.built.isPipeline {
			pinImportedModel(h.importModelResolverFor(ctx, in.projectID), version)
		}
		llm, _ = version["llm_settings"].(map[string]any)
	default:
		curLLM, _ := cur["llm_settings"].(map[string]any)
		llm = cloneMap(curLLM)
		if len(fileLLM) > 0 || !ev.built.isPipeline {
			pinned := cloneMap(fileLLM)
			name, _ := pinned["model_name"].(string)
			curName, _ := llm["model_name"].(string)
			switch {
			case name == "":
				delete(pinned, "model_name")
			case name == curName:
				if project, present := llm["model_project_id"]; present {
					pinned["model_project_id"] = project
				}
			case !ev.built.isPipeline:
				probe := map[string]any{"llm_settings": pinned}
				pinImportedModel(h.importModelResolverFor(ctx, in.projectID), probe)
				pinned, _ = probe["llm_settings"].(map[string]any)
			}
			for _, key := range agentLLMKeys {
				if value, present := pinned[key]; present {
					llm[key] = value
				} else if key != "model_name" && !emptyStoredLLM(key, llm[key]) {
					delete(llm, key)
				}
			}
			if project, present := pinned["model_project_id"]; present {
				llm["model_project_id"] = project
			}
		}
	}

	// The meta: the keys a file owns are the file's, the rest is kept.
	fileMeta, _ := version["meta"].(map[string]any)
	meta := map[string]any{}
	if !isNew {
		curMeta, _ := cur["meta"].(map[string]any)
		meta = cloneMap(curMeta)
		for _, key := range agentMetaControlled() {
			if _, present := fileMeta[key]; !present && !emptyStored(meta[key]) {
				delete(meta, key)
			}
		}
	}
	for key, value := range fileMeta {
		meta[key] = value
	}

	// The instructions.
	instructions, _ := version["instructions"].(string)
	if !isNew {
		stored, _ := cur["instructions"].(string)
		if ev.built.isPipeline {
			if sameYAML(stored, instructions) {
				instructions = stored
			} else if storedHasInternalKeys(stored) {
				ev.problem(agentProblem{
					Code: problemPipelineReferences, Path: "nodes",
					Message: "The pipeline on the server holds references to toolkits and saved configurations that a file does not carry. A file would drop them, so this pipeline is changed in the product.",
				})
			}
		} else if strings.TrimSpace(stored) == strings.TrimSpace(instructions) {
			instructions = stored
		}
	}

	welcome, _ := version["welcome_message"].(string)
	starters := version["conversation_starters"]

	soulJSON, err := importedSoul(version)
	if err != nil {
		ev.problem(agentProblem{Code: problemImportInvalid, Path: "soul", Message: err.Error()})
		return nil
	}
	// What the export leaves out is empty: a file without a soul or a layout
	// leaves a version without one, as the file says.
	var soulColumn any
	if _, present := version["soul"]; present {
		soulColumn = soulJSON
	}
	var layoutColumn any = "{}"
	if _, present := version["pipeline_settings"]; present {
		encoded, err := importedLayout(version)
		if err != nil {
			ev.problem(agentProblem{Code: problemImportInvalid, Path: "pipeline_settings", Message: err.Error()})
			return nil
		}
		layoutColumn = encoded
	}
	llmJSON, llmErr := importedJSONEncode("llm_settings", llm)
	metaJSON, metaErr := importedJSONEncode("meta", meta)
	startersJSON, startersErr := importedJSONEncode("conversation_starters", starters)
	for _, failure := range []error{llmErr, metaErr, startersErr} {
		if failure != nil {
			ev.problem(agentProblem{Code: problemImportInvalid, Path: "version", Message: failure.Error()})
			return nil
		}
	}

	target := versionTarget{
		instructions: instructions, welcome: welcome,
		llmJSON: llmJSON, metaJS: metaJSON, startersJSON: startersJSON,
		soulJSON: soulColumn, layoutJSON: layoutColumn,
	}
	definition := map[string]any{
		"instructions": instructions, "welcome_message": welcome, "llm_settings": llm,
		"conversation_starters": starters, "meta": meta,
	}
	if layout, present := version["pipeline_settings"]; present {
		definition["pipeline_settings"] = layout
	}
	if text, ok := soulColumn.(string); ok {
		var soul any
		_ = json.Unmarshal([]byte(text), &soul)
		definition["soul"] = soul
	}
	target.definition = definition
	ev.target = target

	// The variables of the file.
	for _, raw := range version["variables"].([]any) {
		variable, _ := raw.(map[string]any)
		name, _ := variable["name"].(string)
		value, _ := variable["value"].(string)
		ev.variables = append(ev.variables, agentVariable{Name: strings.TrimSpace(name), Value: value})
	}

	ev.nameChanged = !ev.create && ev.appName != file.Name
	ev.descriptionChanged = !ev.create && ev.appDescription != file.Description
	if ev.create || isNew {
		return nil
	}

	// What changes: the file's definition against the one on the server.
	before := map[string]any{"name": ev.appName, "description": ev.appDescription}
	after := map[string]any{"name": file.Name, "description": file.Description}
	for _, key := range []string{"instructions", "welcome_message", "llm_settings", "conversation_starters", "meta", "pipeline_settings", "soul"} {
		if value, present := cur[key]; present {
			before[key] = value
		}
		if value, present := definition[key]; present {
			after[key] = value
		} else if key != "soul" && key != "pipeline_settings" {
			if value, present := cur[key]; present {
				after[key] = value
			}
		}
	}
	// A soul or a layout the file does not carry is cleared, and an empty one
	// is the same as none.
	for _, key := range []string{"soul", "pipeline_settings"} {
		if emptyStored(before[key]) {
			delete(before, key)
		}
		if emptyStored(after[key]) {
			delete(after, key)
		}
	}
	currentVariables, err := readVariables(ctx, q, in.schema, ev.versionID)
	if err != nil {
		return err
	}
	before["variables"], after["variables"] = variableChangeDocuments(currentVariables, ev.variables)
	currentLinks, err := readToolLinks(ctx, q, in.schema, ev.versionID)
	if err != nil {
		return err
	}
	before["toolkits"] = linkDocuments(currentLinks, nil)
	after["toolkits"] = linkDocuments(ev.links, ev.newToolkit)
	ev.linksChanged = !jsonEqual(canonicalValue(before["toolkits"]), canonicalValue(after["toolkits"]))
	for _, change := range agentrelease.Diff(canonical(before), canonical(after)) {
		ev.plan.Changes = append(ev.plan.Changes, agentChange{
			Path: change.Path, Before: shortValue(maskSecretValue(change.Before)), After: shortValue(maskSecretValue(change.After)),
		})
	}
	return nil
}

// emptyStoredLLM is emptyStored for a model setting: only the settings the
// export leaves out when they are zero or empty.
func emptyStoredLLM(key string, value any) bool {
	switch key {
	case "max_tokens":
		return value == nil || emptyStored(value)
	case "reasoning_effort":
		return value == nil || value == ""
	default:
		return value == nil
	}
}

// shortValue cuts a long text, so that an answer stays small.
func shortValue(value any) any {
	if text, ok := value.(string); ok && len(text) > agentFileMaxValueText {
		return text[:agentFileMaxValueText] + "..."
	}
	return value
}

// variableChangeDocuments are the variables as a change shows them: the names,
// and for a name on both sides whether its value differs. A value is never
// shown, whatever the name: a stored variable may hold a credential.
func variableChangeDocuments(current, wanted []agentVariable) ([]any, []any) {
	stored := map[string]string{}
	for _, variable := range current {
		stored[variable.Name] = variable.Value
	}
	before := make([]any, 0, len(current))
	for _, variable := range current {
		before = append(before, map[string]any{"name": variable.Name, "value": hiddenVariable})
	}
	after := make([]any, 0, len(wanted))
	for _, variable := range wanted {
		value := any(hiddenVariable)
		if old, exists := stored[variable.Name]; exists && old != variable.Value {
			value = changedValue
		}
		after = append(after, map[string]any{"name": variable.Name, "value": value})
	}
	return before, after
}

// linkDocuments lists the toolkits of a version, sorted, so that the order of
// the file does not count as a change.
func linkDocuments(links []toolLink, created []toolkitWish) []any {
	documents := make([]map[string]any, 0, len(links)+len(created))
	for _, link := range links {
		document := map[string]any{"name": link.name, "type": link.kind, "tools": link.selected}
		if link.keepReady {
			// Only when on, so the digest of a link that was never kept ready
			// is the one an earlier apply recorded.
			document["keep_ready"] = true
		}
		documents = append(documents, document)
	}
	for _, wish := range created {
		var selected any = []any{}
		if wish.selected != nil {
			selected = wish.selected
		}
		document := map[string]any{"name": wish.name, "type": wish.kind, "tools": selected}
		if wish.keepReady {
			document["keep_ready"] = true
		}
		documents = append(documents, document)
	}
	sort.SliceStable(documents, func(i, j int) bool {
		left := fmt.Sprint(documents[i]["type"], "/", documents[i]["name"])
		right := fmt.Sprint(documents[j]["type"], "/", documents[j]["name"])
		return left < right
	})
	out := make([]any, 0, len(documents))
	for _, document := range documents {
		out = append(out, document)
	}
	return out
}

// readVariables reads the authored variables of a version.
func readVariables(ctx context.Context, q relationQuerier, schema string, version any) ([]agentVariable, error) {
	rows, err := q.Query(ctx, fmt.Sprintf(`
		SELECT name, COALESCE(value, '') FROM %s.application_variables
		WHERE application_version_id = $1 ORDER BY id`, schema), version)
	if err != nil {
		return nil, fmt.Errorf("read the variables of the version: %w", err)
	}
	defer rows.Close()
	var variables []agentVariable
	for rows.Next() {
		var variable agentVariable
		if err := rows.Scan(&variable.Name, &variable.Value); err != nil {
			return nil, fmt.Errorf("read the variables of the version: %w", err)
		}
		variables = append(variables, variable)
	}
	return variables, rows.Err()
}

// sameYAML reports whether two texts are one YAML document.
func sameYAML(left, right string) bool {
	var leftValue, rightValue any
	if yaml.Unmarshal([]byte(left), &leftValue) != nil || yaml.Unmarshal([]byte(right), &rightValue) != nil {
		return left == right
	}
	return jsonEqual(leftValue, rightValue)
}

// storedHasInternalKeys reports whether a stored pipeline holds the keys an
// export leaves out (settingsExcludeKeys).
func storedHasInternalKeys(stored string) bool {
	var parsed any
	if yaml.Unmarshal([]byte(stored), &parsed) != nil {
		return false
	}
	normal, err := jsonNormalize(parsed)
	if err != nil {
		return false
	}
	return !jsonEqual(normal, filterInternalKeys(normal))
}
