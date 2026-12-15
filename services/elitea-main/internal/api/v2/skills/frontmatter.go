package skills

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

const (
	MaxSpecNameLength          = 64
	MaxSpecDescriptionLength   = 2304
	MaxSpecCompatibilityLength = 500
	MaxFrontmatterBytes        = 256 * 1024
	MaxYAMLNodes               = 4096
	MaxYAMLDepth               = 16

	EliteaMetadataPrefix = "elitea-"
	// DisplayNameMetadataKey is the SKILL.md `metadata` key that carries a
	// skill's display name when it is not a valid spec name (#3775): export
	// writes the slug as `name` and the display name here; import restores it.
	DisplayNameMetadataKey = "display_name"
	LegacyRunSettingsKey   = "elitea_run_settings"
	LegacyVersionKey       = "elitea_version"
	ModelInvocationKey     = "disable-model-invocation"
	UserInvocationKey      = "user-invocable"
	ArgumentHintKey        = "argument-hint"
	TagsMetadataKey        = "elitea-tags"
	VersionMetadataKey     = "elitea-version"
	autoMaxTokensSentinel  = -1
)

var (
	skillSpecNameRe   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	reservedNameWords = []string{"claude", "anthropic"}
	specOptionalKeys  = []string{"license", "compatibility", "allowed-tools"}
	eliteaOwnedKeys   = map[string]bool{
		"name":               true,
		"description":        true,
		"tags":               true,
		LegacyVersionKey:     true,
		LegacyRunSettingsKey: true,
	}
	keysShownByElitea = map[string]bool{
		"license":          true,
		ArgumentHintKey:    true,
		ModelInvocationKey: true,
		UserInvocationKey:  true,
	}
	runSettingsMetadataKeys = map[string]string{
		"model_name":             "elitea-model",
		"temperature":            "elitea-temperature",
		"max_tokens":             "elitea-max-tokens",
		"reasoning_effort":       "elitea-reasoning-effort",
		"ignore_project_context": "elitea-ignore-project-context",
		"selection":              "elitea-model-selection",
	}
	knownRunSettingsFields = map[string]bool{
		"model_name":             true,
		"temperature":            true,
		"max_tokens":             true,
		"reasoning_effort":       true,
		"selection":              true,
		"ignore_project_context": true,
	}
)

// ParsedSkillDocument is the validated result of parsing SKILL.md or a plugin command.
type ParsedSkillDocument struct {
	Name        string
	Description string
	Body        string
	Tags        []string
	Frontmatter map[string]any // validated non-elitea passthrough + spec fields
	RunSettings map[string]any
	UnusedKeys  []string
}

// ValidateSkillSpecName enforces the Agent Skills Specification naming rule:
// lowercase alphanumeric segments separated by single hyphens, <= 64 runes,
// and forbidding reserved words "claude" and "anthropic".
func ValidateSkillSpecName(name string) error {
	if name == "" {
		return apierr.BadRequest(`required field "name" is missing or empty`)
	}
	if utf8.RuneCountInString(name) > MaxSpecNameLength {
		return apierr.BadRequest(fmt.Sprintf("name must be at most %d characters", MaxSpecNameLength))
	}
	if !skillSpecNameRe.MatchString(name) {
		return apierr.BadRequest("name must be lowercase letters, digits, and single hyphens only (no spaces or leading/trailing hyphens)")
	}
	for _, word := range reservedNameWords {
		if strings.Contains(name, word) {
			return apierr.BadRequest(fmt.Sprintf("name cannot contain reserved word %q", word))
		}
	}
	return nil
}

// SlugifySkillName converts an arbitrary display name into a valid Agent Skills
// folder/name slug when possible, falling back to "skill".
func SlugifySkillName(name string) string {
	if ValidateSkillSpecName(name) == nil {
		return name
	}
	slug, err := commandSkillName(name + ".md")
	if err != nil {
		return "skill"
	}
	return slug
}

// ParseBoundedYAMLMapping parses YAML frontmatter while rejecting YAML alias/anchor
// bombs, excessive node counts, and excessive nesting depth.
func ParseBoundedYAMLMapping(frontmatterStr string) (map[string]any, error) {
	if len(frontmatterStr) > MaxFrontmatterBytes {
		return nil, apierr.BadRequest(fmt.Sprintf("frontmatter exceeds %d bytes", MaxFrontmatterBytes))
	}
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(frontmatterStr), &root); err != nil {
		return nil, apierr.BadRequest(fmt.Sprintf("invalid YAML in frontmatter: %v", err))
	}
	nodes := 0
	if err := checkYAMLNodeSafety(&root, 0, &nodes); err != nil {
		return nil, err
	}
	var decoded any
	if err := root.Decode(&decoded); err != nil {
		return nil, apierr.BadRequest(fmt.Sprintf("invalid YAML in frontmatter: %v", err))
	}
	m, ok := normalizeYAMLValue(decoded).(map[string]any)
	if !ok || m == nil {
		return nil, apierr.BadRequest("frontmatter must be a YAML mapping")
	}
	return m, nil
}

func checkYAMLNodeSafety(node *yaml.Node, depth int, count *int) error {
	if node == nil {
		return nil
	}
	*count++
	if *count > MaxYAMLNodes {
		return apierr.BadRequest(fmt.Sprintf("frontmatter exceeds %d YAML nodes", MaxYAMLNodes))
	}
	if depth > MaxYAMLDepth {
		return apierr.BadRequest(fmt.Sprintf("frontmatter exceeds maximum nesting depth of %d", MaxYAMLDepth))
	}
	if node.Kind == yaml.AliasNode {
		return apierr.BadRequest("YAML aliases are not allowed in skill frontmatter")
	}
	for _, child := range node.Content {
		if err := checkYAMLNodeSafety(child, depth+1, count); err != nil {
			return err
		}
	}
	return nil
}

func normalizeYAMLValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			out[k] = normalizeYAMLValue(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			out[fmt.Sprint(k)] = normalizeYAMLValue(val)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, val := range typed {
			out[i] = normalizeYAMLValue(val)
		}
		return out
	default:
		// Ensure JSONB safety for yaml.v3 decoded dates/scalars.
		raw, err := json.Marshal(typed)
		if err != nil {
			return fmt.Sprint(typed)
		}
		var roundTripped any
		if err := json.Unmarshal(raw, &roundTripped); err != nil {
			return fmt.Sprint(typed)
		}
		return roundTripped
	}
}

func splitMarkdownFrontmatter(content string) (string, string, error) {
	cleaned := strings.TrimPrefix(content, "\ufeff")
	normalized := strings.ReplaceAll(cleaned, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	trimmed := strings.TrimSpace(normalized)
	if trimmed == "" {
		return "", "", apierr.BadRequest("empty file: skill Markdown content is required")
	}
	if !strings.HasPrefix(trimmed, "---") {
		return "", "", apierr.BadRequest(`file is missing required metadata: must start with YAML frontmatter "---"`)
	}
	rest := trimmed[3:]
	// Require newline immediately after opening ---
	if !strings.HasPrefix(rest, "\n") {
		return "", "", apierr.BadRequest("invalid frontmatter opening delimiter")
	}
	rest = rest[1:]
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return "", "", apierr.BadRequest(`invalid frontmatter format: missing closing "---"`)
	}
	fmStr := strings.TrimSpace(rest[:idx])
	after := rest[idx+4:]
	if after != "" && !strings.HasPrefix(after, "\n") {
		return "", "", apierr.BadRequest(`invalid frontmatter closing delimiter`)
	}
	body := strings.TrimSpace(after)
	if body == "" {
		return "", "", apierr.BadRequest("skill instructions (Markdown body) are required and cannot be empty")
	}
	return fmStr, body, nil
}

// ParseAndValidateSkillMarkdown parses SKILL.md and validates all Agent Skills
// Spec fields, ELITEA metadata keys, and instruction length.
func ParseAndValidateSkillMarkdown(content string) (ParsedSkillDocument, error) {
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return ParsedSkillDocument{}, apierr.BadRequest("skill Markdown must be valid UTF-8 text without NUL bytes")
	}
	fmStr, body, err := splitMarkdownFrontmatter(content)
	if err != nil {
		return ParsedSkillDocument{}, err
	}
	rawFM, err := ParseBoundedYAMLMapping(fmStr)
	if err != nil {
		return ParsedSkillDocument{}, err
	}
	doc, err := validateSkillDocument(rawFM, body)
	if err != nil {
		return ParsedSkillDocument{}, err
	}
	display, err := skillDisplayName(rawFM)
	if err != nil {
		return ParsedSkillDocument{}, err
	}
	if display != "" {
		doc.Name = display
	}
	return doc, nil
}

// skillDisplayName reads metadata.display_name from a SKILL.md header (#3775):
// the skill's display name, or "" when the header has none. The header's
// `name` must still be a valid spec name; the display name only has to fit the
// skill name limit, as a name saved from the form does.
func skillDisplayName(rawFM map[string]any) (string, error) {
	meta, _ := rawFM["metadata"].(map[string]any)
	raw, ok := meta[DisplayNameMetadataKey]
	if !ok || raw == nil {
		return "", nil
	}
	display, isStr := raw.(string)
	if !isStr {
		return "", apierr.BadRequest(fmt.Sprintf(`"metadata.%s" must be a string`, DisplayNameMetadataKey))
	}
	display = strings.TrimSpace(display)
	if strings.IndexFunc(display, unicode.IsControl) >= 0 {
		return "", apierr.BadRequest(fmt.Sprintf(`"metadata.%s" must not contain control characters`, DisplayNameMetadataKey))
	}
	if err := entitylimits.CheckName("metadata."+DisplayNameMetadataKey, display); err != nil {
		return "", err
	}
	return display, nil
}

func validateSkillDocument(rawFM map[string]any, body string) (ParsedSkillDocument, error) {
	passthrough, err := ValidateAndCleanFrontmatter(rawFM)
	if err != nil {
		return ParsedSkillDocument{}, err
	}
	name, _ := rawFM["name"].(string)
	name = strings.TrimSpace(name)
	if err := ValidateSkillSpecName(name); err != nil {
		return ParsedSkillDocument{}, err
	}
	description, _ := rawFM["description"].(string)
	description = strings.TrimSpace(description)
	if description == "" {
		return ParsedSkillDocument{}, apierr.BadRequest(`required field "description" is missing or empty`)
	}
	if utf8.RuneCountInString(description) > MaxSpecDescriptionLength {
		return ParsedSkillDocument{}, apierr.BadRequest(fmt.Sprintf("description must be at most %d characters", MaxSpecDescriptionLength))
	}
	if err := checkInstructionsLength(body); err != nil {
		return ParsedSkillDocument{}, err
	}

	tags, runSettings, err := decodeHeaderTagsAndRunSettings(rawFM)
	if err != nil {
		return ParsedSkillDocument{}, err
	}

	return ParsedSkillDocument{
		Name:        name,
		Description: description,
		Body:        body,
		Tags:        tags,
		Frontmatter: passthrough,
		RunSettings: runSettings,
		UnusedKeys:  ListUnusedFrontmatterKeys(passthrough),
	}, nil
}

// decodeHeaderTagsAndRunSettings reads the tags and run settings a SKILL.md
// header carries: metadata.elitea-*, a top-level `tags` list, and the legacy
// elitea_run_settings block.
func decodeHeaderTagsAndRunSettings(rawFM map[string]any) ([]string, map[string]any, error) {
	var metaMap map[string]any
	if rawMeta, ok := rawFM["metadata"]; ok && rawMeta != nil {
		m, ok := rawMeta.(map[string]any)
		if !ok {
			return nil, nil, apierr.BadRequest(`field "metadata" must be a mapping`)
		}
		metaMap = m
	}

	tags, runSettings, err := decodeEliteaMetadata(metaMap)
	if err != nil {
		return nil, nil, err
	}
	if rawTags, ok := rawFM["tags"]; ok && rawTags != nil {
		parsedTags, err := parseStringList(rawTags, "tags")
		if err != nil {
			return nil, nil, err
		}
		tags = parsedTags
	}
	if rawVersion, ok := rawFM[LegacyVersionKey]; ok && rawVersion != nil {
		v, ok := rawVersion.(string)
		if !ok || strings.TrimSpace(v) == "" {
			return nil, nil, apierr.BadRequest(`"elitea_version" must be a non-empty string`)
		}
	}
	if rawRS, ok := rawFM[LegacyRunSettingsKey]; ok && rawRS != nil {
		rsMap, ok := rawRS.(map[string]any)
		if !ok {
			return nil, nil, apierr.BadRequest(fmt.Sprintf(`"%s" must be a YAML mapping`, LegacyRunSettingsKey))
		}
		if err := validateLegacyRunSettingsKeys(rsMap); err != nil {
			return nil, nil, err
		}
		runSettings = normalizeLegacyRunSettings(rsMap)
	}
	if runSettings != nil {
		if _, err := ValidateRunSettings(runSettings); err != nil {
			return nil, nil, err
		}
	}

	return tags, runSettings, nil
}

// ValidateAndCleanFrontmatter validates Agent Skills Spec frontmatter fields
// and strips ELITEA-owned keys and metadata.elitea-* keys from the returned
// passthrough map.
func ValidateAndCleanFrontmatter(fm map[string]any) (map[string]any, error) {
	if fm == nil {
		return nil, nil
	}
	if license, ok := fm["license"]; ok && license != nil {
		if _, isStr := license.(string); !isStr {
			return nil, apierr.BadRequest(`field "license" must be a string`)
		}
	}
	if compat, ok := fm["compatibility"]; ok && compat != nil {
		compatStr, isStr := compat.(string)
		if !isStr {
			return nil, apierr.BadRequest(`field "compatibility" must be a string`)
		}
		if utf8.RuneCountInString(compatStr) > MaxSpecCompatibilityLength {
			return nil, apierr.BadRequest(fmt.Sprintf("field \"compatibility\" must be at most %d characters", MaxSpecCompatibilityLength))
		}
	}
	if meta, ok := fm["metadata"]; ok && meta != nil {
		if _, isMap := meta.(map[string]any); !isMap {
			return nil, apierr.BadRequest(`field "metadata" must be a mapping`)
		}
	}
	for _, key := range []string{ModelInvocationKey, UserInvocationKey} {
		if val, ok := fm[key]; ok && val != nil {
			if _, isBool := val.(bool); !isBool {
				return nil, apierr.BadRequest(fmt.Sprintf("field %q must be true or false", key))
			}
		}
	}
	if allowedTools, ok := fm["allowed-tools"]; ok && allowedTools != nil {
		switch v := allowedTools.(type) {
		case string:
		case []any:
			if _, err := parseStringList(v, "allowed-tools"); err != nil {
				return nil, err
			}
		default:
			return nil, apierr.BadRequest(`field "allowed-tools" must be a string or list of strings`)
		}
	}

	cleaned := make(map[string]any)
	for k, v := range fm {
		if eliteaOwnedKeys[k] || k == "metadata" {
			continue
		}
		cleaned[k] = v
	}
	if rawMeta, ok := fm["metadata"].(map[string]any); ok {
		foreign := dropEliteaMetadata(rawMeta)
		if len(foreign) > 0 {
			cleaned["metadata"] = foreign
		}
	}
	if len(cleaned) == 0 {
		return nil, nil
	}
	return cleaned, nil
}

// ValidateRunSettings checks per-version run_settings structure.
func ValidateRunSettings(rs map[string]any) (map[string]any, error) {
	if rs == nil {
		return nil, nil
	}
	for k := range rs {
		if k != "ignore_project_context" && k != "llm_settings" {
			return nil, apierr.BadRequest(fmt.Sprintf("unknown run_settings field %q", k))
		}
	}
	if v, ok := rs["ignore_project_context"]; ok && v != nil {
		if _, isBool := v.(bool); !isBool {
			return nil, apierr.BadRequest(`run_settings.ignore_project_context must be a boolean`)
		}
	}
	if rawLLM, ok := rs["llm_settings"]; ok && rawLLM != nil {
		llmMap, isMap := rawLLM.(map[string]any)
		if !isMap {
			return nil, apierr.BadRequest(`run_settings.llm_settings must be an object`)
		}
		for k := range llmMap {
			if !knownRunSettingsFields[k] || k == "ignore_project_context" {
				return nil, apierr.BadRequest(fmt.Sprintf("unknown run_settings.llm_settings field %q", k))
			}
		}
		if v, ok := llmMap["model_name"]; ok && v != nil {
			if _, isStr := v.(string); !isStr {
				return nil, apierr.BadRequest(`run_settings.llm_settings.model_name must be a string`)
			}
		}
		if v, ok := llmMap["reasoning_effort"]; ok && v != nil {
			if _, isStr := v.(string); !isStr {
				return nil, apierr.BadRequest(`run_settings.llm_settings.reasoning_effort must be a string`)
			}
		}
		if v, ok := llmMap["temperature"]; ok && v != nil {
			if _, okNum := asFloat64(v); !okNum {
				return nil, apierr.BadRequest(`run_settings.llm_settings.temperature must be a finite number`)
			}
		}
		if v, ok := llmMap["max_tokens"]; ok && v != nil {
			if _, okInt := asInt(v); !okInt {
				return nil, apierr.BadRequest(`run_settings.llm_settings.max_tokens must be an integer`)
			}
		}
		if v, ok := llmMap["selection"]; ok && v != nil {
			selMap, okSel := v.(map[string]any)
			if !okSel {
				return nil, apierr.BadRequest(`run_settings.llm_settings.selection must be an object`)
			}
			if mode, exists := selMap["mode"]; exists && mode != nil {
				if _, okMode := mode.(string); !okMode {
					return nil, apierr.BadRequest(`run_settings.llm_settings.selection.mode must be a string`)
				}
			}
		}
	}
	return rs, nil
}

// ListUnusedFrontmatterKeys returns kept passthrough keys not directly
// surfaced by ELITEA UI controls.
func ListUnusedFrontmatterKeys(passthrough map[string]any) []string {
	if len(passthrough) == 0 {
		return nil
	}
	var unused []string
	for k := range passthrough {
		if !keysShownByElitea[k] {
			unused = append(unused, k)
		}
	}
	sort.Strings(unused)
	return unused
}

// CommandToSkillDocument converts a Claude plugin commands/*.md file into a
// validated ParsedSkillDocument.
func CommandToSkillDocument(relPath, content string) (ParsedSkillDocument, error) {
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return ParsedSkillDocument{}, apierr.BadRequest("command Markdown must be valid UTF-8 text without NUL bytes")
	}
	cleaned := strings.TrimPrefix(content, "\ufeff")
	trimmed := strings.TrimSpace(cleaned)
	var rawFM map[string]any
	var body string
	if strings.HasPrefix(trimmed, "---") {
		fmStr, mdBody, err := splitMarkdownFrontmatter(cleaned)
		if err != nil {
			return ParsedSkillDocument{}, err
		}
		rawFM, err = ParseBoundedYAMLMapping(fmStr)
		if err != nil {
			return ParsedSkillDocument{}, err
		}
		body = mdBody
	} else {
		rawFM = map[string]any{}
		normalized := strings.ReplaceAll(cleaned, "\r\n", "\n")
		normalized = strings.ReplaceAll(normalized, "\r", "\n")
		body = strings.TrimSpace(normalized)
		if body == "" {
			return ParsedSkillDocument{}, apierr.BadRequest("skill instructions (Markdown body) are required and cannot be empty")
		}
	}

	name, err := commandSkillName(relPath)
	if err != nil {
		return ParsedSkillDocument{}, err
	}
	firstLine := name
	for _, line := range strings.Split(body, "\n") {
		candidate := strings.TrimSpace(strings.TrimLeft(line, "#"))
		if candidate != "" {
			firstLine = candidate
			break
		}
	}
	desc, _ := rawFM["description"].(string)
	desc = strings.TrimSpace(desc)
	if desc == "" {
		desc = truncateRunes(firstLine, MaxSpecDescriptionLength)
	}
	merged := make(map[string]any, len(rawFM)+2)
	for k, v := range rawFM {
		merged[k] = v
	}
	merged["name"] = name
	merged["description"] = desc
	return validateSkillDocument(merged, body)
}

var (
	nonAlnumRe      = regexp.MustCompile(`[^a-z0-9]+`)
	multiHyphenRe   = regexp.MustCompile(`-+`)
	commandExtStrip = regexp.MustCompile(`(?i)\.md$`)
)

func commandSkillName(relPath string) (string, error) {
	stem := commandExtStrip.ReplaceAllString(strings.ToLower(relPath), "")
	name := nonAlnumRe.ReplaceAllString(stem, "-")
	for _, word := range reservedNameWords {
		name = strings.ReplaceAll(name, word, "-")
	}
	name = multiHyphenRe.ReplaceAllString(name, "-")
	name = strings.Trim(name, "-")
	name = truncateRunes(name, MaxSpecNameLength)
	name = strings.TrimRight(name, "-")
	if name == "" {
		return "", apierr.BadRequest("the command file name leaves no valid skill name")
	}
	return name, nil
}

func dropEliteaMetadata(meta map[string]any) map[string]any {
	if len(meta) == 0 {
		return nil
	}
	out := make(map[string]any)
	for k, v := range meta {
		if !strings.HasPrefix(k, EliteaMetadataPrefix) && k != DisplayNameMetadataKey {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func decodeEliteaMetadata(meta map[string]any) ([]string, map[string]any, error) {
	if len(meta) == 0 {
		return nil, nil, nil
	}
	var tags []string
	if rawTags, ok := meta[TagsMetadataKey]; ok && rawTags != nil {
		decoded, err := decodeJSONMetaValue(rawTags, TagsMetadataKey)
		if err != nil {
			return nil, nil, err
		}
		parsedTags, err := parseStringList(decoded, "metadata."+TagsMetadataKey)
		if err != nil {
			return nil, nil, err
		}
		tags = parsedTags
	}

	block := make(map[string]any)
	for field, key := range runSettingsMetadataKeys {
		rawVal, ok := meta[key]
		if !ok || rawVal == nil {
			continue
		}
		switch field {
		case "selection":
			decoded, err := decodeJSONMetaValue(rawVal, key)
			if err != nil {
				return nil, nil, err
			}
			block[field] = decoded
		case "temperature":
			if s, isStr := rawVal.(string); isStr {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
					block[field] = parsed
					continue
				}
			}
			block[field] = rawVal
		case "max_tokens":
			if s, isStr := rawVal.(string); isStr {
				if parsed, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
					block[field] = parsed
					continue
				}
			}
			block[field] = rawVal
		case "ignore_project_context":
			if s, isStr := rawVal.(string); isStr {
				switch strings.ToLower(strings.TrimSpace(s)) {
				case "true":
					block[field] = true
				case "false":
					block[field] = false
				default:
					return nil, nil, apierr.BadRequest(fmt.Sprintf(`"metadata.%s" must be true or false`, key))
				}
				continue
			}
			block[field] = rawVal
		default:
			block[field] = rawVal
		}
	}
	if len(block) == 0 {
		return tags, nil, nil
	}
	if _, hasMax := block["max_tokens"]; !hasMax {
		block["max_tokens"] = autoMaxTokensSentinel
	}
	return tags, normalizeLegacyRunSettings(block), nil
}

func decodeJSONMetaValue(raw any, key string) (any, error) {
	s, isStr := raw.(string)
	if !isStr {
		return raw, nil
	}
	var out any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, apierr.BadRequest(fmt.Sprintf(`"metadata.%s" must be valid JSON: %v`, key, err))
	}
	return out, nil
}

func validateLegacyRunSettingsKeys(rs map[string]any) error {
	var unknown []string
	for k := range rs {
		if !knownRunSettingsFields[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return apierr.BadRequest(fmt.Sprintf(`unknown "%s" field(s): %s`, LegacyRunSettingsKey, strings.Join(unknown, ", ")))
	}
	return nil
}

func normalizeLegacyRunSettings(block map[string]any) map[string]any {
	if len(block) == 0 {
		return nil
	}
	ignoreCtx, _ := block["ignore_project_context"].(bool)
	out := map[string]any{"ignore_project_context": ignoreCtx}
	llm := make(map[string]any)
	for _, k := range []string{"model_name", "temperature", "max_tokens", "reasoning_effort", "selection"} {
		if v, ok := block[k]; ok && v != nil {
			llm[k] = v
		}
	}
	if len(llm) > 0 {
		out["llm_settings"] = llm
	}
	return out
}

func encodeEliteaMetadata(versionName string, tags []string, runSettings map[string]any) map[string]string {
	meta := make(map[string]string)
	if len(tags) > 0 {
		if raw, err := json.Marshal(tags); err == nil {
			meta[TagsMetadataKey] = string(raw)
		}
	}
	if versionName != "" && versionName != "base" {
		meta[VersionMetadataKey] = versionName
	}
	for field, val := range runSettingsToFrontmatter(runSettings) {
		key := runSettingsMetadataKeys[field]
		if field == "max_tokens" {
			if n, ok := asInt(val); ok && n == autoMaxTokensSentinel {
				continue
			}
		}
		if field == "selection" {
			if raw, err := json.Marshal(val); err == nil {
				meta[key] = string(raw)
			}
			continue
		}
		if b, ok := val.(bool); ok {
			meta[key] = strconv.FormatBool(b)
			continue
		}
		meta[key] = fmt.Sprint(val)
	}
	return meta
}

func runSettingsToFrontmatter(runSettings map[string]any) map[string]any {
	if len(runSettings) == 0 {
		return nil
	}
	block := make(map[string]any)
	if llm, ok := runSettings["llm_settings"].(map[string]any); ok {
		for _, k := range []string{"model_name", "temperature", "max_tokens", "reasoning_effort"} {
			if v, exists := llm[k]; exists && v != nil {
				block[k] = v
			}
		}
		if sel, ok := llm["selection"].(map[string]any); ok {
			if mode, _ := sel["mode"].(string); mode == "auto" {
				block["selection"] = sel
			}
		}
	}
	if ignoreCtx, _ := runSettings["ignore_project_context"].(bool); ignoreCtx {
		block["ignore_project_context"] = true
	}
	return block
}

// ComposeExportSkillMD renders ordered Agent Skills YAML frontmatter + Markdown body.
func ComposeExportSkillMD(sk Skill) (string, error) {
	return composeExportYAML(sk)
}

// composeExportYAML renders ordered YAML frontmatter (using yaml.Node to preserve
// spec key ordering: name, description, license, compatibility, allowed-tools,
// metadata, remaining passthrough keys).
func composeExportYAML(sk Skill) (string, error) {
	versionName := "base"
	instructions := sk.Instructions
	tags := sk.Tags
	var passthrough map[string]any
	var runSettings map[string]any
	if sk.VersionDetails != nil {
		if sk.VersionDetails.Name != "" {
			versionName = sk.VersionDetails.Name
		}
		if instructions == "" {
			instructions = sk.VersionDetails.Instructions
		}
		if len(tags) == 0 && len(sk.VersionDetails.Tags) > 0 {
			tags = sk.VersionDetails.Tags
		}
		passthrough = sk.VersionDetails.Frontmatter
		runSettings = sk.VersionDetails.RunSettings
	}
	instructions, tags, passthrough, runSettings = dropStoredInstructionsHeader(instructions, tags, passthrough, runSettings)
	eliteaMeta := encodeEliteaMetadata(versionName, tags, runSettings)

	remaining := make(map[string]any)
	for k, v := range passthrough {
		if !eliteaOwnedKeys[k] {
			remaining[k] = v
		}
	}

	orderedKeys := []string{"name", "description"}
	// A name that is not a valid spec name is written as its slug, with the
	// display name in metadata.display_name for import to restore (#3775). A
	// valid name is written as it is, with no display name.
	specName := SlugifySkillName(sk.Name)
	orderedVals := map[string]any{
		"name":        specName,
		"description": sk.Description,
	}

	for _, k := range specOptionalKeys {
		if v, ok := remaining[k]; ok {
			orderedKeys = append(orderedKeys, k)
			orderedVals[k] = v
			delete(remaining, k)
		}
	}

	mergedMeta := make(map[string]any)
	if storedMeta, ok := remaining["metadata"].(map[string]any); ok {
		for k, v := range dropEliteaMetadata(storedMeta) {
			mergedMeta[k] = v
		}
	}
	delete(remaining, "metadata")
	for k, v := range eliteaMeta {
		mergedMeta[k] = v
	}
	if specName != sk.Name {
		mergedMeta[DisplayNameMetadataKey] = sk.Name
	}
	if len(mergedMeta) > 0 {
		orderedKeys = append(orderedKeys, "metadata")
		orderedVals["metadata"] = mergedMeta
	}

	// Preserve deterministic order for remaining keys (e.g. disable-model-invocation,
	// user-invocable, argument-hint, custom keys).
	var extraKeys []string
	for k := range remaining {
		extraKeys = append(extraKeys, k)
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		orderedKeys = append(orderedKeys, k)
		orderedVals[k] = remaining[k]
	}

	// Preserve legacy `tags:` top-level key when tags exist AND no spec metadata
	// was used? Wait: in skill_export_import.py, tags live in metadata.elitea-tags
	// so the exported YAML stays 100% Agent Skills Spec compliant!
	docNode := &yaml.Node{Kind: yaml.MappingNode}
	for _, k := range orderedKeys {
		valNode := &yaml.Node{}
		if err := valNode.Encode(orderedVals[k]); err != nil {
			return "", fmt.Errorf("encode frontmatter key %q: %w", k, err)
		}
		docNode.Content = append(docNode.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: k},
			valNode,
		)
	}
	out, err := yaml.Marshal(docNode)
	if err != nil {
		return "", fmt.Errorf("render frontmatter: %w", err)
	}
	return "---\n" + string(out) + "---\n\n" + instructions, nil
}

func parseStringList(raw any, field string) ([]string, error) {
	items, ok := raw.([]any)
	if !ok {
		if strs, isStrs := raw.([]string); isStrs {
			return strs, nil
		}
		return nil, apierr.BadRequest(fmt.Sprintf("%s must be a list of strings", field))
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, isStr := item.(string)
		if !isStr {
			return nil, apierr.BadRequest(fmt.Sprintf("all entries in %s must be strings", field))
		}
		out = append(out, s)
	}
	return out, nil
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

func asFloat64(v any) (float64, bool) {
	var out float64
	switch n := v.(type) {
	case float64:
		out = n
	case float32:
		out = float64(n)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return 0, false
		}
		out = f
	default:
		return 0, false
	}
	if math.IsNaN(out) || math.IsInf(out, 0) {
		return 0, false
	}
	return out, true
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), float64(int(n)) == n
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	default:
		return 0, false
	}
}
