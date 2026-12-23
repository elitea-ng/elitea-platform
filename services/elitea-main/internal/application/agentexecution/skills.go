package agentexecution

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

const (
	// currentMaxInvokedSkills bounds the skills one message names, apart from
	// the skills pinned to the conversation (#4090).
	currentMaxInvokedSkills               = 5
	currentInstructionReferencedSkillHint = "Referenced by name in your agent instructions: load this skill whenever " +
		"the situation those instructions specify for it applies — never follow " +
		"the reference from its name alone, load it first."
)

type currentSkillProjection struct {
	userInput      string
	versionDetails json.RawMessage
	invoked        json.RawMessage
	applied        json.RawMessage
	attached       json.RawMessage
	items          []*runtimev1.SkillExecutionItemV1
}

type currentSkillCandidate struct {
	name  string
	lower string
	skill map[string]any
}

type currentSkillMention struct {
	start int
	end   int
	name  string
}

// projectAdhocSkills is projectCurrentApplicationSkills for a model chat: no
// version, so the picks are the only candidates. The `~name` sigils leave the
// text the worker sees, as on an agent turn, and a pick is applied whether or
// not the text names it. The picks are already read and frozen.
func projectAdhocSkills(userInput string, picks []map[string]any) (currentSkillProjection, error) {
	if len(picks) == 0 {
		return currentSkillProjection{
			userInput: userInput, invoked: []byte(`[]`), applied: []byte(`[]`), attached: []byte(`[]`),
		}, nil
	}
	candidates, forced, err := mergeProjectSkills(nil, picks)
	if err != nil {
		return currentSkillProjection{}, err
	}
	cleanedInput, invoked := consumeSkillMentions(userInput, candidates)
	invoked, err = withForcedSkills(invoked, forced)
	if err != nil {
		return currentSkillProjection{}, err
	}
	if strings.TrimSpace(cleanedInput) == "" {
		cleanedInput = "continue"
	}
	applied := currentAppliedSkillProjections(invoked)
	encodedInvoked, err := json.Marshal(invoked)
	if err != nil {
		return currentSkillProjection{}, UnsupportedStartRefused(RefusalSkillsInvalid)
	}
	encodedApplied, err := json.Marshal(applied)
	if err != nil {
		return currentSkillProjection{}, UnsupportedStartRefused(RefusalSkillsInvalid)
	}
	return currentSkillProjection{
		userInput: cleanedInput, invoked: encodedInvoked, applied: encodedApplied, attached: []byte(`[]`),
		items: buildSkillExecutionItems(nil, invoked, nil),
	}, nil
}

// projectCurrentApplicationSkills preserves the current Core skill boundary:
// message-level ~skill references are consumed into invoked/applied channels,
// while non-pipeline application skills remain available for the SDK-owned
// load_skill tool. The stored chat question is intentionally left untouched;
// only the immutable worker input receives the de-sigiled text.
//
// projectSkills are the project skills the request picked by id, already read
// and frozen by resolveProjectSkills. They are invoked in addition to the
// version's own, never added to the disclosable (`load_skill`) catalogue the
// version's attached skills form.
func projectCurrentApplicationSkills(
	userInput string,
	versionDetails json.RawMessage,
	projectSkills []map[string]any,
) (currentSkillProjection, error) {
	return projectApplicationSkills(userInput, versionDetails, projectSkills, false)
}

// projectApplicationSkills is projectCurrentApplicationSkills with the replay
// rule. A regenerate or a continuation replays a message that is already
// stored (replayed): it may predate the per-message refusal (#3711), and the
// person cannot edit it any more, so its `~name` skills are capped at the
// first five as before instead of refused. A fresh message is refused.
func projectApplicationSkills(
	userInput string,
	versionDetails json.RawMessage,
	projectSkills []map[string]any,
	replayed bool,
) (currentSkillProjection, error) {
	version, err := decodeCurrentApplicationVersion(versionDetails)
	if err != nil {
		return currentSkillProjection{}, UnsupportedStartRefused(RefusalSkillsInvalid)
	}
	attached, ok := currentAttachedSkillObjects(version["skills"])
	if !ok {
		return currentSkillProjection{}, UnsupportedStartRefused(RefusalSkillsInvalid)
	}

	candidates, forced, err := mergeProjectSkills(attached, projectSkills)
	if err != nil {
		return currentSkillProjection{}, err
	}
	consume := consumeSkillMentions
	if replayed {
		consume = consumeCurrentInvokedSkills
	}
	cleanedInput, invoked := consume(userInput, candidates)
	invoked, err = withForcedSkills(invoked, forced)
	if err != nil {
		return currentSkillProjection{}, err
	}
	if strings.TrimSpace(cleanedInput) == "" {
		cleanedInput = "continue"
	}
	applied := currentAppliedSkillProjections(invoked)

	disclosable := make([]map[string]any, 0, len(attached))
	if version["agent_type"] != "pipeline" {
		instructionSkills := []map[string]any(nil)
		if instructions, ok := version["instructions"].(string); ok && instructions != "" {
			cleanedInstructions, selected := consumeCurrentInvokedSkills(instructions, attached)
			if cleanedInstructions != instructions {
				version["instructions"] = cleanedInstructions
			}
			instructionSkills = selected
		}
		referenced := make(map[string]struct{}, len(instructionSkills))
		for _, skill := range instructionSkills {
			referenced[currentAttachedSkillKey(skill)] = struct{}{}
		}
		for _, skill := range attached {
			name, nameOK := skill["name"].(string)
			instructions, instructionsOK := skill["instructions"].(string)
			if !nameOK || name == "" || !instructionsOK || strings.TrimSpace(instructions) == "" {
				continue
			}
			description, _ := skill["description"].(string)
			if _, ok := referenced[currentAttachedSkillKey(skill)]; ok {
				description = strings.TrimSpace(strings.TrimSpace(description) + " " + currentInstructionReferencedSkillHint)
			}
			disclosable = append(disclosable, currentSkillAuthorityProjection(map[string]any{
				"skill_id":         skill["skill_id"],
				"skill_version_id": skill["skill_version_id"],
				"name":             name,
				"description":      nullableCurrentSkillDescription(skill["description"], description),
				"icon_meta":        skill["icon_meta"],
				"instructions":     instructions,
			}, skill))
		}
	}

	encodedVersion, err := json.Marshal(version)
	if err != nil || !validJSONObject(encodedVersion) {
		return currentSkillProjection{}, UnsupportedStartRefused(RefusalSkillsInvalid)
	}
	encodedInvoked, err := json.Marshal(invoked)
	if err != nil {
		return currentSkillProjection{}, UnsupportedStartRefused(RefusalSkillsInvalid)
	}
	encodedApplied, err := json.Marshal(applied)
	if err != nil {
		return currentSkillProjection{}, UnsupportedStartRefused(RefusalSkillsInvalid)
	}
	encodedAttached, err := json.Marshal(disclosable)
	if err != nil {
		return currentSkillProjection{}, UnsupportedStartRefused(RefusalSkillsInvalid)
	}
	return currentSkillProjection{
		userInput: cleanedInput, versionDetails: encodedVersion,
		invoked: encodedInvoked, applied: encodedApplied, attached: encodedAttached,
		items: buildSkillExecutionItems(disclosable, invoked, nil),
	}, nil
}

func currentAttachedSkillObjects(value any) ([]map[string]any, bool) {
	if value == nil {
		return []map[string]any{}, true
	}
	values, ok := value.([]any)
	if !ok {
		return nil, false
	}
	result := make([]map[string]any, 0, len(values))
	for _, value := range values {
		skill, ok := value.(map[string]any)
		if !ok {
			return nil, false
		}
		result = append(result, skill)
	}
	return result, true
}

// consumeCurrentInvokedSkills reads the `~name` references of an agent's own
// instructions: the first currentMaxInvokedSkills distinct ones are the skills
// the instructions point at. Instructions are the author's text, not a turn,
// so more references are not refused here; a user message is (see
// consumeSkillMentions and withForcedSkills).
func consumeCurrentInvokedSkills(
	text string,
	attached []map[string]any,
) (string, []map[string]any) {
	cleaned, invoked := consumeSkillMentions(text, attached)
	if len(invoked) > currentMaxInvokedSkills {
		invoked = invoked[:currentMaxInvokedSkills]
	}
	return cleaned, invoked
}

// consumeSkillMentions strips the `~` sigils of the attached skills a text
// names and returns every distinct skill it invokes, uncapped. A user message
// goes through withForcedSkills next, which refuses the turn when it names
// more than currentMaxInvokedSkills (#3711): stopping at the fifth instead
// left the model free to load the others itself, so the answer used an
// unpredictable subset.
func consumeSkillMentions(
	text string,
	attached []map[string]any,
) (string, []map[string]any) {
	if text == "" || len(attached) == 0 || !strings.ContainsRune(text, '~') {
		return text, []map[string]any{}
	}
	candidates := make([]currentSkillCandidate, 0, len(attached))
	seenNames := make(map[string]struct{}, len(attached))
	for _, skill := range attached {
		name, ok := skill["name"].(string)
		if !ok || name == "" {
			continue
		}
		lower := strings.ToLower(name)
		if _, exists := seenNames[lower]; exists {
			continue
		}
		seenNames[lower] = struct{}{}
		candidates = append(candidates, currentSkillCandidate{name: name, lower: lower, skill: skill})
	}
	sort.SliceStable(candidates, func(left, right int) bool {
		return utf8.RuneCountInString(candidates[left].name) > utf8.RuneCountInString(candidates[right].name)
	})
	if len(candidates) == 0 {
		return text, []map[string]any{}
	}

	runes := []rune(text)
	mentions := make([]currentSkillMention, 0, len(candidates))
	for index := 0; index < len(runes); {
		if runes[index] != '~' || (index > 0 && (currentSkillNameRune(runes[index-1]) || runes[index-1] == '~')) {
			index++
			continue
		}
		start := index + 1
		matched := false
		for _, candidate := range candidates {
			candidateRunes := []rune(candidate.name)
			end := start + len(candidateRunes)
			if end > len(runes) || !strings.EqualFold(string(runes[start:end]), candidate.name) {
				continue
			}
			if end < len(runes) && currentSkillNameRune(runes[end]) {
				continue
			}
			mentions = append(mentions, currentSkillMention{start: index, end: end, name: candidate.name})
			index = end
			matched = true
			break
		}
		if !matched {
			index++
		}
	}
	if len(mentions) == 0 {
		return text, []map[string]any{}
	}

	cleaned := make([]rune, 0, len(runes))
	cursor := 0
	for _, mention := range mentions {
		cleaned = append(cleaned, runes[cursor:mention.start]...)
		cleaned = append(cleaned, []rune(mention.name)...)
		cursor = mention.end
	}
	cleaned = append(cleaned, runes[cursor:]...)

	byName := make(map[string]map[string]any, len(candidates))
	for _, candidate := range candidates {
		byName[candidate.lower] = candidate.skill
	}
	invoked := make([]map[string]any, 0, len(mentions))
	seenInvoked := make(map[string]struct{}, len(mentions))
	for _, mention := range mentions {
		key := strings.ToLower(mention.name)
		if _, exists := seenInvoked[key]; exists {
			continue
		}
		seenInvoked[key] = struct{}{}
		skill := byName[key]
		instructions, ok := skill["instructions"].(string)
		if !ok || strings.TrimSpace(instructions) == "" {
			continue
		}
		invoked = append(invoked, currentInvokedSkillProjection(skill))
	}
	return string(cleaned), invoked
}

// currentAppliedSkillProjections is the `applied` channel of the execution
// input for the skills a turn invoked: identity and icon only, never the text.
func currentAppliedSkillProjections(invoked []map[string]any) []map[string]any {
	applied := make([]map[string]any, 0, len(invoked))
	for _, skill := range invoked {
		applied = append(applied, currentSkillAuthorityProjection(map[string]any{
			"skill_id":         skill["skill_id"],
			"skill_version_id": skill["skill_version_id"],
			"name":             skill["name"],
			"icon_meta":        skill["icon_meta"],
		}, skill))
	}
	return applied
}

func currentSkillNameRune(value rune) bool {
	return value >= '0' && value <= '9' || value >= 'A' && value <= 'Z' ||
		value >= 'a' && value <= 'z' || value == '-'
}

func currentSkillIdentity(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func nullableCurrentSkillDescription(original any, resolved string) any {
	if original == nil && resolved == "" {
		return nil
	}
	return resolved
}

func currentSkillAuthorityProjection(projected, source map[string]any) map[string]any {
	for _, key := range []string{
		"id", "revision", "scope", "trust",
		"publisher_project_id", "manifest_sha256",
		"disable_model_invocation", "argument_hint", "files_manifest",
		"allowed_tools", "run_settings",
	} {
		if value, ok := source[key]; ok {
			projected[key] = value
		}
	}
	return projected
}

// currentInvokedSkillProjection is the shape an invoked skill takes on the
// execution input, from its frozen snapshot.
func currentInvokedSkillProjection(skill map[string]any) map[string]any {
	return currentSkillAuthorityProjection(map[string]any{
		"skill_id":         skill["skill_id"],
		"skill_version_id": skill["skill_version_id"],
		"name":             skill["name"],
		"version_name":     skill["version_name"],
		"icon_meta":        skill["icon_meta"],
		"instructions":     skill["instructions"],
	}, skill)
}

// currentAttachedSkillKey names an attached skill: its frozen id when it has one
// (a skill taken from a publisher has no skill id, only its own id), else its skill id.
func currentAttachedSkillKey(skill map[string]any) string {
	if id, ok := skill["id"].(string); ok && id != "" {
		return id
	}
	return currentSkillIdentity(skill["skill_id"])
}
