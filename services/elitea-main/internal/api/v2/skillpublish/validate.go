package skillpublish

// Pre-publish validation — legacy publish_skill_validate.py plus the
// deterministic half of utils/skill_publish_utils.py.
//
// The checkers, their severities and their wording are ported one-for-one from
// the reference's `_SKILL_CHAIN`, except the icon checker: the reference's
// CRITICAL for a missing icon is a WARNING here, so a skill without a custom
// icon still publishes (#3359; see the package doc).
// The AI half is absent and the payload says so, rather than reporting
// `ai_validation_available: true` for checks that never ran.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/publishcontent"
)

var (
	versionNamePattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,50}$`)
	actionVerbPattern  = regexp.MustCompile(`(?i)\b(helps?|analyzes?|generates?|creates?|manages?|monitors?|provides?|assists?|automates?|processes?)\b`)
	semverHintPattern  = regexp.MustCompile(`^v?\d+\.\d+`)
)

var (
	genericNames    = map[string]bool{"test agent": true, "my agent": true, "new agent": true, "agent": true, "test": true, "untitled": true, "demo": true, "example": true, "sample": true}
	genericTags     = map[string]bool{"agent": true, "assistant": true, "ai": true, "bot": true, "helper": true}
	genericVersions = map[string]bool{"v1": true, "v2": true, "v3": true, "1": true, "2": true, "test": true, "draft": true}
)

// The minimums count characters (runes), as the legacy check's Python len()
// does and as the editor's hint does (issue 3398). Counting bytes made 25
// Cyrillic letters pass a "50 characters" rule.
const (
	minDescriptionLength  = 50
	minInstructionsLength = 100
)

type issue struct {
	Field string `json:"field"`
	Issue string `json:"issue"`
	Fix   string `json:"fix"`
}

type recommendation struct {
	Field      string `json:"field"`
	Suggestion string `json:"suggestion"`
}

// validationResult is the payload both the validate endpoint and a failing
// publish return.
type validationResult struct {
	Status          string           `json:"status"` // PASS | WARN | FAIL
	CriticalIssues  []issue          `json:"critical_issues"`
	Warnings        []issue          `json:"warnings"`
	Recommendations []recommendation `json:"recommendations"`
	Summary         string           `json:"summary"`
	Counts          map[string]int   `json:"counts"`
	AIValidationRun bool             `json:"ai_validation_available"`
	ValidationToken string           `json:"validation_token,omitempty"`
}

// runDeterministicChecks is the whole validation gate. `nameTaken` reports
// whether the requested version name is already used on the skill; it is passed
// in rather than queried here so the checks stay a pure function of their
// inputs and can be tested without a database.
func runDeterministicChecks(row skillVersionRow, versionName, category string, activeCategories []string, nameTaken bool) validationResult {
	var critical, warnings []issue
	var recs []recommendation

	addCritical := func(field, what, fix string) { critical = append(critical, issue{field, what, fix}) }
	addWarning := func(field, what, fix string) { warnings = append(warnings, issue{field, what, fix}) }

	// Name
	name := strings.TrimSpace(row.SkillName)
	if name == "" {
		addCritical("name", "Skill name is missing", "Provide a descriptive name")
	} else {
		if len(name) < 3 || len(name) > 32 {
			addWarning("name", "Name length should be 3-32 characters", fmt.Sprintf("Current length is %d", len(name)))
		}
		if genericNames[strings.ToLower(name)] {
			addWarning("name", "Name is too generic for a public marketplace", "Choose a more descriptive, unique name")
		}
		if publishcontent.HasPlaceholder(name) {
			addCritical("name", "Name contains placeholder text", "Replace placeholder with actual name")
		}
	}

	// Description
	description := strings.TrimSpace(row.SkillDescription)
	if description == "" {
		addCritical("description", "Description is missing", fmt.Sprintf("Add a description of at least %d characters", minDescriptionLength))
	} else {
		if n := utf8.RuneCountInString(description); n < minDescriptionLength {
			addCritical("description",
				fmt.Sprintf("Description is too short (min %d chars)", minDescriptionLength),
				fmt.Sprintf("Expand description (currently %d chars)", n))
		}
		if !actionVerbPattern.MatchString(description) {
			addWarning("description", "Description lacks action verbs describing purpose", "Add verbs like 'helps', 'analyzes', 'generates'")
		}
		if publishcontent.HasPlaceholder(description) {
			addCritical("description", "Description contains placeholder text", "Replace placeholder text with actual description")
		}
	}

	// Icon. Critical (#4392): a skill without a custom icon is refused, as the
	// reference refuses it, so Publish stays disabled until one is set.
	if !hasCustomIcon(row.Meta) {
		addCritical("icon", "No custom icon set", "Add a custom icon before publishing")
	}

	// Tags
	if len(row.Tags) == 0 {
		addCritical("tags", "No tags defined", "Add at least one relevant tag")
	} else {
		allGeneric := true
		for _, tag := range row.Tags {
			if !genericTags[strings.ToLower(tag)] {
				allGeneric = false
				break
			}
		}
		if allGeneric {
			addWarning("tags", "All tags are generic", "Add domain-specific tags")
		}
		if len(row.Tags) > 2 {
			recs = append(recs, recommendation{"tags", "Recommend 1-2 tags for optimal discoverability"})
		}
	}

	// Category
	if strings.TrimSpace(category) != "" && resolveCategory(activeCategories, category) == "" {
		addCritical("category",
			fmt.Sprintf("Category '%s' is not a recognised category", strings.TrimSpace(category)),
			"Select a valid skill category from the list")
	}

	// Instructions
	instructions := strings.TrimSpace(row.Instructions)
	if instructions == "" {
		addCritical("instructions", "Instructions are missing", fmt.Sprintf("Add detailed instructions (min %d characters)", minInstructionsLength))
	} else {
		if n := utf8.RuneCountInString(instructions); n < minInstructionsLength {
			addCritical("instructions",
				fmt.Sprintf("Instructions are too short (min %d chars)", minInstructionsLength),
				fmt.Sprintf("Expand instructions (currently %d chars)", n))
		}
		if publishcontent.HasPlaceholder(instructions) {
			addCritical("instructions", "Instructions contain placeholder text", "Replace placeholder text with actual instructions")
		}
	}

	// A secret in what the Catalog shows (issue 4240): see secretFindings.
	critical = append(critical, secretFindings(row)...)

	// Version name
	trimmedVersion := strings.TrimSpace(versionName)
	switch {
	case trimmedVersion == "":
		addCritical("version_name", "Version name is required", "Provide a version name")
	case !versionNamePattern.MatchString(trimmedVersion):
		addCritical("version_name", "Invalid version name format",
			"Use only letters, digits, dots, hyphens, underscores (max 50 chars)")
	case nameTaken:
		addCritical("version_name", "Version name already exists on this skill", "Choose a different version name")
	}
	if trimmedVersion != "" {
		if genericVersions[strings.ToLower(trimmedVersion)] {
			addWarning("version_name", "Version name is not descriptive", "Use a meaningful name like 'v1.0-initial-release'")
		}
		if !semverHintPattern.MatchString(trimmedVersion) {
			recs = append(recs, recommendation{"version_name", "Consider semantic versioning (e.g. v1.0, v2.1)"})
		}
	}

	status, summary := verdict(len(critical), len(warnings))

	if critical == nil {
		critical = []issue{}
	}
	if warnings == nil {
		warnings = []issue{}
	}
	if recs == nil {
		recs = []recommendation{}
	}

	return validationResult{
		Status:          status,
		CriticalIssues:  critical,
		Warnings:        warnings,
		Recommendations: recs,
		Summary:         summary,
		Counts: map[string]int{
			"critical":    len(critical),
			"warnings":    len(warnings),
			"suggestions": len(recs),
		},
		AIValidationRun: false,
	}
}

// verdict is the status and the summary for the number of critical issues and
// of warnings.
func verdict(critical, warnings int) (status, summary string) {
	switch {
	case critical > 0:
		return "FAIL", fmt.Sprintf("Skill has %d critical issue(s) that must be fixed before publishing.", critical)
	case warnings > 0:
		return "WARN", fmt.Sprintf("Skill meets requirements but has %d warning(s) for improvement.", warnings)
	}
	return "PASS", "Skill meets all publishing requirements."
}

// applyContentReview adds what the gate found in the package files, the front
// matter and the run settings, and gives the verdict again.
func applyContentReview(result *validationResult, review contentReview) {
	result.CriticalIssues = append(result.CriticalIssues, review.findings...)
	result.Warnings = append(result.Warnings, review.warnings...)
	result.Status, result.Summary = verdict(len(result.CriticalIssues), len(result.Warnings))
	result.Counts["critical"] = len(result.CriticalIssues)
	result.Counts["warnings"] = len(result.Warnings)
}

// hasCustomIcon reports whether a skill version's meta carries the icon the
// skill icon routes bind (`meta.icon_meta`, a {name,url} object written by
// internal/api/v2/eliteacore/skill_icon.go). It needs a non-empty url: the reset-to-default
// binding stores an empty name and url, which is no icon.
func hasCustomIcon(meta map[string]any) bool {
	iconMeta, ok := meta["icon_meta"].(map[string]any)
	if !ok {
		return false
	}
	// "Reset to default" binds {name:"", url:""}: an object, but no icon.
	url, _ := iconMeta["url"].(string)
	return strings.TrimSpace(url) != ""
}

// versionNameTaken reports whether the skill already carries a version of this
// name. The unique constraint _skill_version_name_uc makes this the collision
// the INSERT would hit later.
func (h *Handler) versionNameTaken(ctx context.Context, schema string, skillID objectids.SkillID, versionName string) bool {
	var exists bool
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT EXISTS(SELECT 1 FROM %s.skill_versions WHERE skill_id = $1 AND name = $2)`, schema),
		skillID, versionName).Scan(&exists); err != nil {
		return false
	}
	return exists
}

// secretFindings are the critical findings for a value that looks like a
// secret or an API key in the skill's name, description or instructions, the
// text the validation token's content hash covers. Critical, as for an agent
// (issue 3534): a key in a Catalog skill cannot be taken back. A finding names
// the field and never the matched text.
func secretFindings(row skillVersionRow) []issue {
	var found []issue
	for _, field := range []struct{ name, text string }{
		{"name", row.SkillName},
		{"description", row.SkillDescription},
		{"instructions", row.Instructions},
	} {
		if publishcontent.HasSecret(field.text) {
			found = append(found, issue{field.name, "A value that looks like a secret or an API key is in the skill's " + field.name,
				"Remove the secret — keep credentials in a credential or the vault"})
		}
	}
	return found
}

// validate runs the gate and mints a token when it passes.
// It takes the active category list rather than reading it, so one request
// cannot judge the same `category` against two separately-loaded lists: the
// publish path already resolved it before deciding the category was valid, and
// an administrator saving Skill Categories between the two reads would
// otherwise make the gate refuse a category the same request had just accepted.
func (h *Handler) validate(ctx context.Context, schema string, row skillVersionRow, review contentReview, versionName, category string, activeCategories []string) validationResult {
	result := runDeterministicChecks(row, versionName, category, activeCategories,
		h.versionNameTaken(ctx, schema, row.SkillID, versionName))
	applyContentReview(&result, review)
	if result.Status != "FAIL" {
		result.ValidationToken = h.issueValidationToken(
			fmt.Sprint(row.VersionID),
			contentHash(row.SkillName, row.SkillDescription, row.Instructions, review.pin))
	}
	return result
}

// PublishValidate runs pre-publish checks without publishing.
//
// Legacy: publish_skill_validate.py — 200 with a validation_token when the gate
// passes or only warns, 422 when it fails.
func (h *Handler) PublishValidate(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	schema, ok := projectSchema(projectID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project id"})
		return
	}
	skillID := chi.URLParam(r, "skillID")
	versionID := chi.URLParam(r, "versionID")
	if !isGUID(skillID) || !isGUID(versionID) {
		// The answer for a GUID nobody has.
		writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("Skill version %s not found", versionID)})
		return
	}
	ctx := r.Context()

	var body struct {
		VersionName string `json:"version_name"`
		Category    string `json:"category"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body) // an absent/!json body validates the empty name, as in the reference

	if projectID != publicProjectID() && h.publishBlocked(ctx, projectID) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "publishing_blocked",
			"msg":   "Skill publishing is blocked for this project by platform policy.",
		})
		return
	}

	row, found := h.readSkillVersion(ctx, schema, skillID, versionID)
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("Skill version %s not found", versionID)})
		return
	}

	review, err := h.readContentReview(ctx, projectID, row, true)
	if err != nil {
		contentFailure(ctx, w, "validate: read", err)
		return
	}
	result := h.validate(ctx, schema, row, review, body.VersionName, body.Category, h.activeCategories(ctx))
	status := http.StatusOK
	if result.Status == "FAIL" {
		status = http.StatusUnprocessableEntity
	}
	writeJSON(w, status, result)
}
