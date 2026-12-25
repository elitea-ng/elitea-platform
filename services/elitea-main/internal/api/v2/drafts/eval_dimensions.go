package drafts

// Build with AI for evaluation dimensions (issue 4137):
//
//	POST /api/v2/elitea_core/generate_eval_dimensions/prompt_lib/{projectID}
//
// One blocking LLM turn, as the other drafts, reads the instructions of ONE
// saved agent version and answers dimension drafts. NOTHING IS STORED: the
// person selects and edits drafts, and the dimension create route saves them
// with its own permission and rules.
//
// UNTRUSTED ON BOTH SIDES. The instructions are data in the user turn, never
// part of the system prompt. Each draft in the answer passes the rules of a
// dimension typed by hand (evaluation.Dimension.Normalize and Validate) and
// the few rules below; a draft that fails is dropped and counted, never
// repaired. The model cannot set a tier, an agent or code, because the
// draft type has no such field.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	// maxDimensionDrafts bounds the answer; the prompt asks for about five.
	maxDimensionDrafts = 8
	// maxDimensionRequestRunes bounds the person's own words.
	maxDimensionRequestRunes = 4000
	// maxDimensionInstructionRunes bounds the instructions sent to the model.
	// A longer text is cut, and the response says so.
	maxDimensionInstructionRunes = 24000
)

const defaultDimensionRequest = "Draft the dimensions that show whether this agent follows its instructions."

// AgentVersionReader reads the instructions of one agent version of a project.
type AgentVersionReader interface {
	AgentVersion(ctx context.Context, projectID string, versionID objectids.ApplicationVersionID) (evaluation.AgentVersion, error)
}

// WithAgentVersions enables the evaluation dimension drafts.
func WithAgentVersions(repo AgentVersionReader) Option {
	return func(h *Handler) { h.agentVersions = repo }
}

type evalDimensionsDraftRequest struct {
	// ApplicationVersionID is the GUID of a saved version of the agent. A number
	// or other text fails to decode, like any malformed body.
	ApplicationVersionID objectids.ApplicationVersionID `json:"application_version_id"`
	UserDescription      string                         `json:"user_description"`
	LLMSettings          *llmSettings                   `json:"llm_settings"`
}

// EvalDimensionDraft is one proposed dimension: the authored fields of a
// dimension that a model may propose.
type EvalDimensionDraft struct {
	Name                  string   `json:"name"`
	Description           string   `json:"description"`
	AllowedEngines        []string `json:"allowed_engines"`
	ScaleType             string   `json:"scale_type"`
	ScaleMin              float64  `json:"scale_min"`
	ScaleMax              float64  `json:"scale_max"`
	Polarity              string   `json:"polarity"`
	DefaultWeight         float64  `json:"default_weight"`
	DefaultTarget         *float64 `json:"default_target"`
	DefaultTargetOperator string   `json:"default_target_operator"`
}

// EvalDimensionDrafts is the answer. Dropped counts the proposals that did not
// pass the rules, so a short list is explained.
type EvalDimensionDrafts struct {
	Dimensions            []EvalDimensionDraft `json:"dimensions"`
	Dropped               int                  `json:"dropped"`
	InstructionsTruncated bool                 `json:"instructions_truncated"`
}

// GenerateEvalDimensions serves POST /generate_eval_dimensions/prompt_lib/{projectID}.
func (h *Handler) GenerateEvalDimensions(w http.ResponseWriter, r *http.Request) {
	var body evalDimensionsDraftRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if !body.ApplicationVersionID.Valid() {
		writeError(w, http.StatusBadRequest, "application_version_id must be the GUID of a saved agent version: save the agent first")
		return
	}
	request := strings.TrimSpace(body.UserDescription)
	if len([]rune(request)) > maxDimensionRequestRunes {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("user_description must be at most %d characters", maxDimensionRequestRunes))
		return
	}
	if request == "" {
		request = defaultDimensionRequest
	}
	if h.agentVersions == nil {
		writeError(w, http.StatusServiceUnavailable, "agent version reader is not configured")
		return
	}
	version, err := h.agentVersions.AgentVersion(r.Context(), chi.URLParam(r, "projectID"), body.ApplicationVersionID)
	if err != nil {
		var failure *apierr.APIError
		if errors.As(err, &failure) && failure.Status == http.StatusNotFound {
			writeError(w, http.StatusNotFound, "agent version not found in this project")
			return
		}
		slog.ErrorContext(r.Context(), "draft: agent version read failed", "err", err)
		writeError(w, http.StatusInternalServerError, "the agent version could not be loaded")
		return
	}
	instructions := strings.TrimSpace(version.Instructions)
	if instructions == "" {
		writeError(w, http.StatusUnprocessableEntity, "the saved agent has no instructions to draft from")
		return
	}
	sent := truncate(instructions, maxDimensionInstructionRunes)

	content, ok := h.complete(w, r, evalDimensionsDraftSystemPrompt, evalDimensionsPrompt(request, sent), body.LLMSettings)
	if !ok {
		return
	}
	var raw struct {
		Dimensions []json.RawMessage `json:"dimensions"`
	}
	if !decodeModelJSON(w, r, content, &raw) {
		return
	}
	drafts := usableDimensionDrafts(r.Context(), raw.Dimensions)
	if len(drafts.Dimensions) == 0 {
		writeUnprocessable(w, r, "evaluation dimension", errors.New("no proposed dimension passed the dimension rules; try again"))
		return
	}
	drafts.InstructionsTruncated = sent != instructions
	writeJSON(w, http.StatusOK, drafts)
}

// evalDimensionsPrompt renders the user turn. JSON strings hold the texts, so
// no text in the instructions can close its own field.
func evalDimensionsPrompt(request, instructions string) string {
	encoded, _ := json.Marshal(map[string]string{"request": request, "agent_instructions": instructions}) // strings always encode
	return string(encoded)
}

func usableDimensionDrafts(ctx context.Context, proposals []json.RawMessage) EvalDimensionDrafts {
	out := EvalDimensionDrafts{Dimensions: []EvalDimensionDraft{}}
	names := map[string]bool{}
	for _, proposal := range proposals {
		if len(out.Dimensions) == maxDimensionDrafts {
			break
		}
		draft, err := dimensionDraft(proposal)
		if err == nil && names[strings.ToLower(draft.Name)] {
			err = errors.New("the name repeats another draft")
		}
		if err != nil {
			slog.WarnContext(ctx, "draft: a proposed evaluation dimension was dropped", "err", err)
			out.Dropped++
			continue
		}
		names[strings.ToLower(draft.Name)] = true
		out.Dimensions = append(out.Dimensions, draft)
	}
	return out
}

// dimensionDraft checks one proposal. The first rules are the ones a typed
// dimension has; the last three hold only for a draft, because nobody has
// looked at it yet.
func dimensionDraft(proposal json.RawMessage) (EvalDimensionDraft, error) {
	var draft EvalDimensionDraft
	if err := json.Unmarshal(proposal, &draft); err != nil {
		return EvalDimensionDraft{}, errors.New("a field has the wrong type")
	}
	dimension := evaluation.Dimension{
		Name: draft.Name, Description: draft.Description, AllowedEngines: draft.AllowedEngines,
		ScaleType: draft.ScaleType, ScaleMin: draft.ScaleMin, ScaleMax: draft.ScaleMax,
		Polarity: draft.Polarity, DefaultWeight: draft.DefaultWeight,
		DefaultTarget: draft.DefaultTarget, DefaultTargetOperator: draft.DefaultTargetOperator,
	}
	// The Code engine is not scored in this release. Checked before Validate,
	// whose own message would ask for the missing code.
	for _, engine := range dimension.AllowedEngines {
		if strings.EqualFold(strings.TrimSpace(engine), evaluation.EngineCode) {
			return EvalDimensionDraft{}, errors.New("the code engine is not offered")
		}
	}
	dimension.Normalize()
	if err := dimension.Validate(true); err != nil {
		return EvalDimensionDraft{}, err
	}
	switch {
	case dimension.Description == "":
		return EvalDimensionDraft{}, errors.New("the rubric is empty")
	case dimension.DefaultWeight < 0:
		return EvalDimensionDraft{}, errors.New("the weight is negative")
	case dimension.DefaultTarget != nil &&
		(*dimension.DefaultTarget < dimension.ScaleMin || *dimension.DefaultTarget > dimension.ScaleMax):
		return EvalDimensionDraft{}, errors.New("the target is outside the scale")
	}
	return EvalDimensionDraft{
		Name: dimension.Name, Description: dimension.Description, AllowedEngines: dimension.AllowedEngines,
		ScaleType: dimension.ScaleType, ScaleMin: dimension.ScaleMin, ScaleMax: dimension.ScaleMax,
		Polarity: dimension.Polarity, DefaultWeight: dimension.DefaultWeight,
		DefaultTarget: dimension.DefaultTarget, DefaultTargetOperator: dimension.DefaultTargetOperator,
	}, nil
}
