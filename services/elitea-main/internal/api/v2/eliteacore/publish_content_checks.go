package eliteacore

// Placeholder and secret checks over the text a published agent ships
// verbatim: its own instructions, each sub-agent's instructions, and the
// content of every skill attached to either (issue 3534).
//
// Parity with the legacy validator (publish_utils.py InstructionsChecker and
// SkillContentChecker): placeholder text in instructions is critical, and
// placeholder text or a secret-shaped value in a skill is critical, with the
// finding's context naming the skill. The agent's instructions also get the
// secret check here, as critical, by owner decision. A finding names the field
// and what kind of text was found; it never quotes the text, so a secret is
// never echoed back in the validation result.

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/publishcontent"
)

// instructionsContentFindings returns the critical findings for one agent's
// (or sub-agent's) instructions. owner is empty for the main agent, whose
// findings carry no context key (as its other findings do), and the sub-agent
// label otherwise.
func instructionsContentFindings(instructions, owner string) []map[string]any {
	var findings []map[string]any
	if publishcontent.HasPlaceholder(instructions) {
		findings = append(findings, map[string]any{
			"field":  "instructions",
			"issue":  "Instructions contain placeholder text",
			"fix":    "Replace placeholder text with actual instructions",
			"source": "deterministic",
		})
	}
	if publishcontent.HasSecret(instructions) {
		findings = append(findings, map[string]any{
			"field":  "instructions",
			"issue":  "Instructions may contain a secret or API key in plain text",
			"fix":    "Remove the secret from the instructions and use a credential or vault-backed configuration instead",
			"source": "deterministic",
		})
	}
	if owner != "" {
		for _, finding := range findings {
			finding["context"] = owner
		}
	}
	return findings
}

// attachedSkillContent is one attached skill's name and the instructions of
// the skill version the attachment resolves to.
type attachedSkillContent struct {
	name         string
	instructions string
}

// attachedSkillContents reads the skills attached to one version, resolving a
// pinned skill version as the runtime does and falling back to the skill's
// base version when the attachment names none.
func (h *Handler) attachedSkillContents(ctx context.Context, s, versionID string) []attachedSkillContent {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT skill.name, COALESCE(pinned.instructions, base.instructions, '')
		FROM %[1]s.entity_skill_mapping AS mapping
		JOIN %[1]s.skills AS skill ON skill.id = mapping.skill_id
		LEFT JOIN %[1]s.skill_versions AS pinned ON pinned.id = mapping.skill_version_id
		LEFT JOIN %[1]s.skill_versions AS base ON base.skill_id = mapping.skill_id AND base.name = 'base'
		WHERE mapping.entity_version_id = $1
		ORDER BY mapping.id`, s), versionID)
	if err != nil {
		slog.ErrorContext(ctx, "publish validation: read attached skills", "error", err)
		return nil
	}
	defer rows.Close()
	var skills []attachedSkillContent
	for rows.Next() {
		var skill attachedSkillContent
		if err := rows.Scan(&skill.name, &skill.instructions); err != nil {
			slog.ErrorContext(ctx, "publish validation: scan an attached skill", "error", err)
			continue
		}
		skills = append(skills, skill)
	}
	if err := rows.Err(); err != nil {
		slog.ErrorContext(ctx, "publish validation: read attached skills", "error", err)
	}
	return skills
}

// skillContentFindings returns the critical findings for the skills attached
// to one version. owner is empty for the main agent and the sub-agent label
// otherwise, so the context reads "skill: <name>" or
// "skill: <name> (sub-agent: <label>)" as in the legacy validator.
func (h *Handler) skillContentFindings(ctx context.Context, s, versionID, owner string) []map[string]any {
	var findings []map[string]any
	for _, skill := range h.attachedSkillContents(ctx, s, versionID) {
		skillContext := "skill: " + skill.name
		if owner != "" {
			skillContext = fmt.Sprintf("skill: %s (%s)", skill.name, owner)
		}
		if publishcontent.HasPlaceholder(skill.instructions) {
			findings = append(findings, map[string]any{
				"field":   "skills",
				"issue":   "Skill content contains placeholder text",
				"fix":     "Replace placeholder text with actual instructions",
				"source":  "deterministic",
				"context": skillContext,
			})
		}
		if publishcontent.HasSecret(skill.instructions) {
			findings = append(findings, map[string]any{
				"field":   "skills",
				"issue":   "Skill content may contain a secret or API key",
				"fix":     "Remove the secret from the skill content and use a credential or vault-backed configuration instead",
				"source":  "deterministic",
				"context": skillContext,
			})
		}
	}
	return findings
}
