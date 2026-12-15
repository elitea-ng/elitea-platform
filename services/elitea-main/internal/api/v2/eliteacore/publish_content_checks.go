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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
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

// attachedSkillContents reads the skills attached to one agent version and
// the instructions each one ships. It resolves the attachment as the runtime
// does (internal/db/queries/agent_chat.sql): the pinned skill version only,
// and empty content when the attachment pins none, so validation scans exactly
// the text a turn would send. An error is returned, never swallowed: the
// caller fails the validation rather than passing content it could not read.
func (h *Handler) attachedSkillContents(ctx context.Context, s, versionID string) ([]attachedSkillContent, error) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT skill.name, COALESCE(version.instructions, '')
		FROM %[1]s.entity_skill_mapping AS mapping
		JOIN %[1]s.skills AS skill ON skill.id = mapping.skill_id
		LEFT JOIN %[1]s.skill_versions AS version ON version.id = mapping.skill_version_id
		WHERE mapping.entity_version_id = $1
		  AND mapping.entity_type = 'agent'
		ORDER BY mapping.id`, s), versionID)
	if err != nil {
		return nil, fmt.Errorf("query the attached skills of version %s: %w", versionID, err)
	}
	defer rows.Close()
	var skills []attachedSkillContent
	for rows.Next() {
		var skill attachedSkillContent
		if err := rows.Scan(&skill.name, &skill.instructions); err != nil {
			return nil, fmt.Errorf("scan an attached skill of version %s: %w", versionID, err)
		}
		skills = append(skills, skill)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the attached skills of version %s: %w", versionID, err)
	}
	return skills, nil
}

// skillContentFindings returns the critical findings for the skills attached
// to one version. owner is empty for the main agent and the sub-agent label
// otherwise, so the context reads "skill: <name>" or
// "skill: <name> (sub-agent: <label>)" as in the legacy validator.
func (h *Handler) skillContentFindings(ctx context.Context, s, versionID, owner string) []map[string]any {
	skills, err := h.attachedSkillContents(ctx, s, versionID)
	if err != nil {
		// Fail closed: the scan is a publish gate, so content that could not
		// be read must not pass as clean.
		slog.ErrorContext(ctx, "publish validation: read attached skills", "error", err)
		finding := map[string]any{
			"field":  "skills",
			"issue":  "Attached skills could not be checked for placeholder text or secrets",
			"fix":    "Run the validation again",
			"source": "deterministic",
		}
		if owner != "" {
			finding["context"] = owner
		}
		return []map[string]any{finding}
	}
	return skillTextFindings(skills, owner)
}

// frozenSkillFindings runs the skill checks on the texts a publish froze
// (#3714), so the publish judges exactly what the published version runs.
func frozenSkillFindings(frozen []repos.FrozenSkill, owner string) []map[string]any {
	skills := make([]attachedSkillContent, 0, len(frozen))
	for _, skill := range frozen {
		skills = append(skills, attachedSkillContent{name: skill.Name, instructions: skill.Instructions})
	}
	return skillTextFindings(skills, owner)
}

// skillTextFindings returns the critical findings for skill texts. owner is
// empty for the main agent and the sub-agent label otherwise.
func skillTextFindings(skills []attachedSkillContent, owner string) []map[string]any {
	var findings []map[string]any
	for _, skill := range skills {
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
