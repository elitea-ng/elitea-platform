package skills

import (
	"strings"
)

// A SKILL.md header at the start of a skill's instructions (#3698, #3700).
//
// A whole SKILL.md pasted into the editor, or sent by an API client as
// `instructions`, carries its own `---` YAML header. Stored as is, that header
// shows in Preview and Export writes it as a second header after the real one.
// Writes therefore lift it out (liftInstructionsHeader) and Export drops any
// that predates this (composeExportYAML).
//
// The block counts as a header only when it is a YAML mapping with a `name` or
// `description` key. Markdown that merely opens with a `---` rule, or a block
// that is not valid YAML, stays part of the instructions. The web editor
// applies the same rule (apps/elitea-web/src/features/skills/lib/skillImport.ts,
// splitFrontmatter).

// splitInstructionsHeader returns the header mapping and the body after it, or
// ok=false when content does not start with a header.
func splitInstructionsHeader(content string) (header map[string]any, body string, ok bool) {
	normalized := strings.TrimPrefix(content, "\ufeff")
	normalized = strings.ReplaceAll(normalized, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) < 2 || strings.TrimRight(lines[0], " \t") != "---" {
		return nil, "", false
	}
	closing := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], " \t") == "---" {
			closing = i
			break
		}
	}
	if closing < 0 {
		return nil, "", false
	}
	parsed, err := ParseBoundedYAMLMapping(strings.Join(lines[1:closing], "\n"))
	if err != nil {
		return nil, "", false
	}
	_, hasName := parsed["name"]
	_, hasDescription := parsed["description"]
	if !hasName && !hasDescription {
		return nil, "", false
	}
	return parsed, strings.TrimSpace(strings.Join(lines[closing+1:], "\n")), true
}

// instructionsHeader is the part of a lifted header a skill write can use.
type instructionsHeader struct {
	Name        string
	Description string
	Tags        []string
	Frontmatter map[string]any // passthrough keys, ELITEA-owned keys removed
	RunSettings map[string]any
}

// decodeInstructionsHeader validates a header with the same field rules as
// SKILL.md import; an invalid field is a 400, as it is there.
func decodeInstructionsHeader(raw map[string]any) (instructionsHeader, error) {
	passthrough, err := ValidateAndCleanFrontmatter(raw)
	if err != nil {
		return instructionsHeader{}, err
	}
	tags, runSettings, err := decodeHeaderTagsAndRunSettings(raw)
	if err != nil {
		return instructionsHeader{}, err
	}
	name, _ := raw["name"].(string)
	description, _ := raw["description"].(string)
	return instructionsHeader{
		Name:        strings.TrimSpace(name),
		Description: strings.TrimSpace(description),
		Tags:        tags,
		Frontmatter: passthrough,
		RunSettings: runSettings,
	}, nil
}

// storedVersionLoader reads the version a write replaces, for the header to
// fill around its stored frontmatter and run settings. nil means the write
// replaces nothing (a new skill or a new version).
type storedVersionLoader func() (*SkillVersion, error)

// liftInstructionsHeader moves a header at the start of sk.Instructions into
// the write (#3698). Values the write already has win, and the header only
// fills what is empty or unset:
//
//   - Name, Description and Tags: the request's own non-empty values win.
//   - Frontmatter and run settings sent in the request win key by key.
//   - Not sent (nil): the stored version's values win key by key, so an
//     update that sends no frontmatter_json never drops stored keys
//     (license, allowed-tools, ...); the header only adds keys it lacks.
//
// Each returned map stays nil when there is nothing to write, so the
// repository still preserves the stored value.
func liftInstructionsHeader(sk *Skill, fm, rs map[string]any, stored storedVersionLoader) (map[string]any, map[string]any, error) {
	raw, body, ok := splitInstructionsHeader(sk.Instructions)
	if !ok {
		return fm, rs, nil
	}
	hdr, err := decodeInstructionsHeader(raw)
	if err != nil {
		return nil, nil, err
	}
	sk.Instructions = body
	if strings.TrimSpace(sk.Name) == "" {
		sk.Name = hdr.Name
	}
	if strings.TrimSpace(sk.Description) == "" {
		sk.Description = hdr.Description
	}
	if len(sk.Tags) == 0 && len(hdr.Tags) > 0 {
		sk.Tags = hdr.Tags
	}
	needFM := fm == nil && len(hdr.Frontmatter) > 0
	needRS := rs == nil && len(hdr.RunSettings) > 0
	if (needFM || needRS) && stored != nil {
		current, err := stored()
		if err != nil {
			return nil, nil, err
		}
		if current != nil && needFM {
			fm = current.Frontmatter
		}
		if current != nil && needRS {
			rs = current.RunSettings
		}
	}
	return fillMissingKeys(fm, hdr.Frontmatter), fillMissingKeys(rs, hdr.RunSettings), nil
}

// fillMissingKeys returns base with every key of extra it lacks; a `metadata`
// mapping on both sides is merged the same way, one level down. base's values
// win. base is not modified.
func fillMissingKeys(base, extra map[string]any) map[string]any {
	if len(extra) == 0 {
		return base
	}
	out := make(map[string]any, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		existing, present := out[k]
		if !present {
			out[k] = v
			continue
		}
		baseMeta, baseIsMap := existing.(map[string]any)
		extraMeta, extraIsMap := v.(map[string]any)
		if k == "metadata" && baseIsMap && extraIsMap {
			out[k] = fillMissingKeys(baseMeta, extraMeta)
		}
	}
	return out
}

// dropStoredInstructionsHeader is Export's guard (#3700): instructions stored
// before writes lifted headers can still start with one, and writing them
// after the export header gives the file two. The stored header is removed
// from the body and its keys are merged into the export header; the skill's
// stored fields always win (name and description are never taken from it).
// A stored header that fails validation still leaves the body, and its keys
// other than the ELITEA-owned ones are carried as passthrough.
func dropStoredInstructionsHeader(
	instructions string, tags []string, passthrough, runSettings map[string]any,
) (string, []string, map[string]any, map[string]any) {
	raw, body, ok := splitInstructionsHeader(instructions)
	if !ok {
		return instructions, tags, passthrough, runSettings
	}
	hdr, err := decodeInstructionsHeader(raw)
	if err != nil {
		extra := make(map[string]any, len(raw))
		for k, v := range raw {
			if !eliteaOwnedKeys[k] {
				extra[k] = v
			}
		}
		return body, tags, fillMissingKeys(passthrough, extra), runSettings
	}
	if len(tags) == 0 {
		tags = hdr.Tags
	}
	return body, tags, fillMissingKeys(passthrough, hdr.Frontmatter), fillMissingKeys(runSettings, hdr.RunSettings)
}
