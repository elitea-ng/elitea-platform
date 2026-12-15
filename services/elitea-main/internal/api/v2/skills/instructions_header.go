package skills

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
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
	Raw         map[string]any // the header as parsed, for metadata.display_name (#3775)
	Description string
	Tags        []string
	Frontmatter map[string]any // passthrough keys, ELITEA-owned keys removed
	RunSettings map[string]any
}

// decodeInstructionsHeader validates a header's spec fields, tags and run
// settings with the SKILL.md import rules; an invalid one is a 400, as it is
// there. Name and description are checked only where they are used
// (fillIdentityFromHeader): a write may keep its own.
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
		Raw:         raw,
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

// liftOptions says what a write lets a lifted header fill.
type liftOptions struct {
	// stored reads the version the write replaces; nil when it replaces none.
	stored storedVersionLoader
	// identity lets the header fill an empty skill Name and Description. Off
	// for writes scoped to one version (a new version, a version-scoped
	// update): a version never renames the skill its versions share.
	identity bool
}

// liftInstructionsHeader moves a header at the start of sk.Instructions into
// the write (#3698). Values the write already has win, and the header only
// fills what is empty or unset:
//
//   - Name and Description (opts.identity only): the request's non-empty
//     values win; a value taken from the header must pass the SKILL.md import
//     rules (spec name, non-empty description within the spec limit).
//   - Tags: only when the request sent none (nil); an explicit [] clears.
//   - Frontmatter and run settings sent in the request win key by key.
//   - Not sent (nil): the stored version's values win key by key, so an
//     update that sends no frontmatter_json never drops stored keys
//     (license, allowed-tools, ...); the header only adds keys it lacks.
//     The stored read is not in the write's transaction: a concurrent edit
//     between the two is last-writer-wins, as any whole-frontmatter save is.
//
// Each returned map stays nil when there is nothing to write, so the
// repository still preserves the stored value.
func liftInstructionsHeader(sk *Skill, fm, rs map[string]any, opts liftOptions) (map[string]any, map[string]any, error) {
	raw, body, ok := splitInstructionsHeader(sk.Instructions)
	if !ok {
		return fm, rs, nil
	}
	hdr, err := decodeInstructionsHeader(raw)
	if err != nil {
		return nil, nil, err
	}
	sk.Instructions = body
	if opts.identity {
		if err := fillIdentityFromHeader(sk, hdr); err != nil {
			return nil, nil, err
		}
	}
	if sk.Tags == nil && len(hdr.Tags) > 0 {
		sk.Tags = hdr.Tags
	}
	needFM := fm == nil && len(hdr.Frontmatter) > 0
	needRS := rs == nil && len(hdr.RunSettings) > 0
	if (needFM || needRS) && opts.stored != nil {
		current, err := opts.stored()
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

// fillIdentityFromHeader fills an empty Name or Description from the header,
// checking the value it takes as SKILL.md import checks it.
func fillIdentityFromHeader(sk *Skill, hdr instructionsHeader) error {
	if strings.TrimSpace(sk.Name) == "" && hdr.Name != "" {
		if err := ValidateSkillSpecName(hdr.Name); err != nil {
			return err
		}
		sk.Name = hdr.Name
		// The display name is read only where it is used (#3775).
		display, err := skillDisplayName(hdr.Raw)
		if err != nil {
			return err
		}
		if display != "" {
			sk.Name = display
		}
	}
	if strings.TrimSpace(sk.Description) == "" && hdr.Description != "" {
		if utf8.RuneCountInString(hdr.Description) > MaxSpecDescriptionLength {
			return apierr.BadRequest(fmt.Sprintf("description must be at most %d characters", MaxSpecDescriptionLength))
		}
		sk.Description = hdr.Description
	}
	return nil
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
	if !ok || body == "" {
		// Header-only instructions stay the body: an empty body would make an
		// export that import refuses.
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
