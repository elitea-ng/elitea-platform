package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// What an import does when a skill of the same name exists (client contract
// 1.151, spec "ask when an imported skill already exists"). The field
// `on_conflict` is optional; ABSENT keeps today's behaviour on every path.
const (
	OnConflictAsk       = "ask"
	OnConflictReplace   = "replace"
	OnConflictDuplicate = "duplicate"
)

// The wire codes of a 409 from the import. The faults registry holds them
// dotted (skill.name_exists, ...); the wire carries them in snake_case.
const (
	CodeSkillNameExists       = "skill_name_exists"
	CodeSkillTargetChanged    = "skill_target_changed"
	CodeSkillBaseNotDraft     = "skill_base_not_draft"
	CodeSkillReplaceAmbiguous = "skill_replace_ambiguous"
)

// Why a skill cannot be replaced (SkillNameMatch.blocked_reason).
const (
	BlockedNoUpdatePermission = "no_update_permission"
	BlockedBaseNotDraft       = "base_not_draft"
)

// Replace saves the skill's old base as a named version that carries the old
// name and description under these keys of its meta. RestoreVersion puts both
// back when the version has them; a version without them restores as before.
const (
	VersionMetaSkillName        = "skill_name"
	VersionMetaSkillDescription = "skill_description"
)

// MaxNameChecks is the number of names one check may carry.
const MaxNameChecks = 50

// MaxSkillNameLength is the stored length of a skill name, in characters.
const MaxSkillNameLength = 128

// NameMatch is one skill that carries a name the import holds.
type NameMatch struct {
	// Name is the checked name, as sent.
	Name string `json:"name"`
	// ExistingName is the name the skill stores.
	ExistingName string    `json:"existing_name"`
	ID           string    `json:"id"`
	CreatedAt    time.Time `json:"created_at"`
	// Exact is true when the stored name equals the checked one, case and
	// spaces included.
	Exact            bool   `json:"exact"`
	PackageFileCount int    `json:"package_file_count"`
	BaseVersionID    string `json:"base_version_id"`
	// BaseState is opaque and changes whenever the base changes. It goes back
	// as expected_base when replacing.
	BaseState     string `json:"base_state"`
	CanReplace    bool   `json:"can_replace"`
	BlockedReason string `json:"blocked_reason,omitempty"`
}

// SuggestedName is the name a duplicate of Name would take.
type SuggestedName struct {
	Name          string `json:"name"`
	SuggestedName string `json:"suggested_name"`
}

// NameCheckRequest is the body of the name check.
type NameCheckRequest struct {
	Names []string `json:"names"`
}

// NameCheckResult is the answer of the name check.
type NameCheckResult struct {
	Matches        []NameMatch     `json:"matches"`
	SuggestedNames []SuggestedName `json:"suggested_names"`
}

// ImportChoice is one import under an on_conflict choice.
type ImportChoice struct {
	// Mode is OnConflictAsk, OnConflictReplace or OnConflictDuplicate.
	Mode     string
	Packages []SkillPackageImport
	// TargetID and ExpectedBase are the replace choice: the skill to
	// overwrite and the base_state the person saw of it. Replace needs both.
	TargetID     string
	ExpectedBase string
	// ExpectedBases holds the base_state seen of every OTHER skill a plugin
	// archive replaces, by skill id. Each replaced skill is checked against
	// the state its person saw, so a change made after the check is refused
	// for all of them, not only for TargetID.
	ExpectedBases map[string]string
	// CanUpdate says whether the caller holds the skill update permission.
	// Replace needs it; without it the matches say so.
	CanUpdate bool
}

// ImportOutcome is what happened to one skill of an import.
type ImportOutcome struct {
	SkillID          string `json:"skill_id"`
	Name             string `json:"name"`
	Outcome          string `json:"outcome"`
	SavedVersionName string `json:"saved_version_name,omitempty"`
}

// The outcomes of one skill of an import.
const (
	OutcomeCreated    = "created"
	OutcomeReplaced   = "replaced"
	OutcomeDuplicated = "duplicated"
)

// ImportChoiceResult is a committed import. Skills and Outcomes follow the
// order of ImportChoice.Packages.
type ImportChoiceResult struct {
	Skills   []Skill
	Outcomes []ImportOutcome
}

// ImportConflictError is the 409 of an import that was not written. Nothing
// was written when it is returned.
type ImportConflictError struct {
	Code           string          `json:"code"`
	Message        string          `json:"error"`
	Matches        []NameMatch     `json:"matches,omitempty"`
	SuggestedNames []SuggestedName `json:"suggested_names,omitempty"`
}

func (e *ImportConflictError) Error() string { return e.Message }

// ImportConflictRepository answers the name check and writes an import under
// an on_conflict choice. SkillsRepo implements it next to Repository.
type ImportConflictRepository interface {
	// CheckNames lists every skill the caller may see whose name equals one of
	// names under lower(trim(name)), and the duplicate name each matched name
	// would take. A skill the caller cannot see is never reported or counted.
	CheckNames(ctx context.Context, projectID string, names []string, canUpdate bool) (NameCheckResult, error)
	// ImportWithChoice writes the import in one transaction, or returns an
	// *ImportConflictError and writes nothing.
	ImportWithChoice(ctx context.Context, projectID string, authorID objectids.UserID, in ImportChoice) (ImportChoiceResult, error)
}

// UpdatePermissionCheck answers whether the caller holds the skill update
// permission in the project.
type UpdatePermissionCheck func(r *http.Request, projectID string) (bool, error)

// WithImportConflicts wires the import conflict repository explicitly.
func WithImportConflicts(repo ImportConflictRepository) HandlerOption {
	return func(h *Handler) { h.conflicts = repo }
}

// WithUpdatePermission wires the check for models.applications.skills.update,
// which a replace and the can_replace of a match depend on. Without it nobody
// may replace: a missing check fails closed.
func WithUpdatePermission(check UpdatePermissionCheck) HandlerOption {
	return func(h *Handler) { h.canUpdate = check }
}

// WithListPermission wires the check for models.applications.skills.list. The
// name check names existing skills (id, creation time, file count, base state)
// only to a caller who may list skills: the create permission the route holds
// is not a read permission. Without it the check names none.
func WithListPermission(check UpdatePermissionCheck) HandlerOption {
	return func(h *Handler) { h.canList = check }
}

// holdsUpdate answers whether the caller may update skills. A failed check is
// an error, never a yes.
func (h *Handler) holdsUpdate(r *http.Request, projectID string) (bool, error) {
	if h.canUpdate == nil {
		return false, nil
	}
	held, err := h.canUpdate(r, projectID)
	if err != nil {
		return false, fmt.Errorf("skills: check update permission: %w", err)
	}
	return held, nil
}

// holdsList answers whether the caller may list skills. Without a wired check
// nobody may: a missing check fails closed.
func (h *Handler) holdsList(r *http.Request, projectID string) (bool, error) {
	if h.canList == nil {
		return false, nil
	}
	held, err := h.canList(r, projectID)
	if err != nil {
		return false, fmt.Errorf("skills: check list permission: %w", err)
	}
	return held, nil
}

// CheckNames answers checkSkillNames (client contract 1.151): which skills of
// the project already carry the names an import holds. A read; it needs the
// skill create permission the import needs.
func (h *Handler) CheckNames(w http.ResponseWriter, r *http.Request) {
	if h.conflicts == nil {
		// 501 and never an empty list: an empty list would tell the dialog
		// that no name is taken.
		apierr.Write(w, apierr.NotImplemented("skill name check is not available"))
		return
	}
	projectID := chi.URLParam(r, "projectID")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	if err != nil || len(raw) > 64<<10 {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}
	var body NameCheckRequest
	if err := json.Unmarshal(raw, &body); err != nil || body.Names == nil {
		apierr.Write(w, apierr.BadRequest(`the body must be {"names": [string]}`))
		return
	}
	if len(body.Names) > MaxNameChecks {
		apierr.Write(w, apierr.BadRequest(fmt.Sprintf("at most %d names can be checked at once", MaxNameChecks)))
		return
	}
	// A caller who may not list skills learns of none: an empty answer, as if
	// nothing matched. The import itself still refuses a name that is taken.
	if h.canList == nil {
		writeJSON(w, http.StatusOK, NameCheckResult{Matches: []NameMatch{}, SuggestedNames: []SuggestedName{}})
		return
	}
	canList, err := h.canList(r, projectID)
	if err != nil {
		apierr.Write(w, fmt.Errorf("skills: check list permission: %w", err))
		return
	}
	if !canList {
		writeJSON(w, http.StatusOK, NameCheckResult{Matches: []NameMatch{}, SuggestedNames: []SuggestedName{}})
		return
	}
	canUpdate, err := h.holdsUpdate(r, projectID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	result, err := h.conflicts.CheckNames(r.Context(), projectID, body.Names, canUpdate)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if result.Matches == nil {
		result.Matches = []NameMatch{}
	}
	if result.SuggestedNames == nil {
		result.SuggestedNames = []SuggestedName{}
	}
	writeJSON(w, http.StatusOK, result)
}

// importFields are the optional fields of an import that choose what happens
// when a skill of the same name exists.
type importFields struct {
	OnConflict   string
	TargetID     string
	ExpectedBase string
	// ExpectedBases is a JSON object, skill id to base_state ("" when absent).
	ExpectedBases string
}

// expectedBases parses the expected_bases field.
func (f importFields) expectedBases() (map[string]string, error) {
	raw := strings.TrimSpace(f.ExpectedBases)
	if raw == "" {
		return nil, nil
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, apierr.BadRequest(`expected_bases must be a JSON object of skill id to base_state`)
	}
	return out, nil
}

// conflictMode validates on_conflict. "" is absent: today's behaviour.
func (f importFields) conflictMode() (string, error) {
	mode := strings.TrimSpace(f.OnConflict)
	switch mode {
	case "":
		return "", nil
	case OnConflictAsk, OnConflictReplace, OnConflictDuplicate:
		return mode, nil
	}
	return "", apierr.BadRequest(`on_conflict must be "ask", "replace" or "duplicate"`)
}

// skillImportAnswer is a skill an import wrote, with what the choice did.
type skillImportAnswer struct {
	Skill
	Outcome          string          `json:"outcome"`
	SavedVersionName string          `json:"saved_version_name,omitempty"`
	Results          []ImportOutcome `json:"results,omitempty"`
}

// archiveImportAnswer is the answer for a plugin archive.
type archiveImportAnswer struct {
	Skills  []Skill         `json:"skills"`
	Outcome string          `json:"outcome"`
	Results []ImportOutcome `json:"results"`
}

// importWithChoice serves an import that carries on_conflict. packages holds
// what the file parsed to: one skill, or the skills of a plugin archive.
func (h *Handler) importWithChoice(
	w http.ResponseWriter, r *http.Request, projectID string, authorID objectids.UserID,
	mode string, fields importFields, packages []SkillPackageImport, archive, plugin bool,
) {
	if h.conflicts == nil {
		apierr.Write(w, apierr.NotImplemented("import under on_conflict is not available"))
		return
	}
	targetID := strings.TrimSpace(fields.TargetID)
	if mode == OnConflictReplace {
		if targetID == "" {
			apierr.Write(w, apierr.BadRequest("target_id is required to replace a skill"))
			return
		}
		if _, err := rowID(targetID, "target_id"); err != nil {
			apierr.Write(w, apierr.BadRequest(err.Error()))
			return
		}
		// Replace overwrites text that agents and chats read: it only runs
		// against the state the person saw, never against "whatever is there".
		if strings.TrimSpace(fields.ExpectedBase) == "" {
			apierr.Write(w, apierr.BadRequest("expected_base is required to replace a skill: send the base_state of the skill as the name check or the 409 listed it"))
			return
		}
	}
	expectedBases, err := fields.expectedBases()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	canUpdate, err := h.holdsUpdate(r, projectID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if mode == OnConflictReplace && !canUpdate {
		apierr.Write(w, apierr.Forbidden("replacing a skill needs the permission to update skills"))
		return
	}
	result, err := h.conflicts.ImportWithChoice(r.Context(), projectID, authorID, ImportChoice{
		Mode: mode, Packages: packages, TargetID: targetID,
		ExpectedBase: strings.TrimSpace(fields.ExpectedBase), ExpectedBases: expectedBases, CanUpdate: canUpdate,
	})
	if err != nil {
		var conflict *ImportConflictError
		if errors.As(err, &conflict) {
			// A caller who may not list skills learns the conflict and its
			// code, never which skills exist: no ids, dates or states.
			canList, listErr := h.holdsList(r, projectID)
			if listErr != nil {
				apierr.Write(w, listErr)
				return
			}
			if !canList {
				conflict = &ImportConflictError{Code: conflict.Code, Message: conflict.Message}
			}
			writeJSON(w, http.StatusConflict, conflict)
			return
		}
		apierr.Write(w, err)
		return
	}
	for i := range result.Skills {
		if i < len(packages) {
			result.Skills[i].UnusedFrontmatterKeys = packages[i].UnusedKeys
		}
	}
	annotateImport(r, result)

	outcome, status := summarizeOutcomes(result.Outcomes)
	if plugin {
		writeJSON(w, status, archiveImportAnswer{Skills: result.Skills, Outcome: outcome, Results: result.Outcomes})
		return
	}
	answer := skillImportAnswer{Skill: result.Skills[0], Outcome: outcome}
	if len(result.Outcomes) > 0 {
		answer.SavedVersionName = result.Outcomes[0].SavedVersionName
	}
	if archive {
		answer.Results = result.Outcomes
	}
	writeJSON(w, status, answer)
}

// summarizeOutcomes names the outcome of a whole import and its status: 200
// when something was replaced, else 201.
func summarizeOutcomes(outcomes []ImportOutcome) (string, int) {
	replaced, duplicated := false, false
	for _, o := range outcomes {
		switch o.Outcome {
		case OutcomeReplaced:
			replaced = true
		case OutcomeDuplicated:
			duplicated = true
		}
	}
	switch {
	case replaced:
		return OutcomeReplaced, http.StatusOK
	case duplicated:
		return OutcomeDuplicated, http.StatusCreated
	}
	return OutcomeCreated, http.StatusCreated
}

// annotateImport gives the audit row of an import its meaning: which skill was
// replaced and where the old text went (the middleware knows only the route).
// A replace overwrites text that agents and chats read, so it is named; a
// create or a duplicate is named too, so the row says what was written.
func annotateImport(r *http.Request, result ImportChoiceResult) {
	for _, o := range result.Outcomes {
		if o.Outcome != OutcomeReplaced {
			continue
		}
		action := "Replaced skill " + strconv.Quote(o.Name) + " by an import; the old text is saved as version " + o.SavedVersionName
		if n := countOutcome(result.Outcomes, OutcomeReplaced); n > 1 {
			action = fmt.Sprintf("Replaced %d skills by an import, first %s; the old text is saved as a version of each", n, strconv.Quote(o.Name))
		}
		annotateSkill(r, action, o.SkillID)
		return
	}
	if len(result.Outcomes) == 0 {
		return
	}
	first := result.Outcomes[0]
	action := "Imported skill " + strconv.Quote(first.Name)
	if len(result.Outcomes) > 1 {
		action = fmt.Sprintf("Imported %d skills, first %s", len(result.Outcomes), strconv.Quote(first.Name))
	}
	annotateSkill(r, action, first.SkillID)
}

func countOutcome(outcomes []ImportOutcome, outcome string) int {
	n := 0
	for _, o := range outcomes {
		if o.Outcome == outcome {
			n++
		}
	}
	return n
}

func annotateSkill(r *http.Request, action, skillID string) {
	annotation := audit.Annotation{Action: action, EntityType: "skill"}
	if id, ok := objectids.Param[objectids.SkillID](skillID); ok {
		annotation.EntityGUID = audit.GUID(id)
	}
	audit.Annotate(r.Context(), annotation)
}
