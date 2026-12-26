package agentmonitoring

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
)

// Analyst is *agentmonitoring.Analyzer.
type Analyst interface {
	Analyze(ctx context.Context, req agentmonitoring.AnalysisRequest) (agentmonitoring.Analysis, error)
}

// FindingView is one ranked finding. Turns are the ids of the judged turns it
// cites; a person opens one with the turn route and the evidence permission.
type FindingView struct {
	Rank   int                  `json:"rank"`
	Impact string               `json:"impact"`
	Title  string               `json:"title"`
	Detail string               `json:"detail"`
	Turns  []objectids.ObjectID `json:"turns"`
}

// InstructionFixView is the proposed new instructions. It is a proposal: the
// route saves nothing.
type InstructionFixView struct {
	Rationale    string `json:"rationale"`
	Instructions string `json:"instructions"`
}

// AnalysisView is the answer of Analyze with AI.
type AnalysisView struct {
	RunID                  objectids.ObjectID             `json:"run_id"`
	VersionID              objectids.ApplicationVersionID `json:"version_id"`
	ConsideredTurns        int                            `json:"considered_turns"`
	UsedTurns              int                            `json:"used_turns"`
	Summary                string                         `json:"summary"`
	Findings               []FindingView                  `json:"findings"`
	CurrentInstructions    string                         `json:"current_instructions"`
	InstructionFix         *InstructionFixView            `json:"instruction_fix"`
	InstructionFixWithheld string                         `json:"instruction_fix_withheld,omitempty"`
}

// AnalysisRequestBody names the run the person looks at. The server checks that
// it is the agent's latest run on chat history, under the consent that counts
// now and within seven days.
type AnalysisRequestBody struct {
	RunID objectids.ObjectID `json:"run_id"`
}

// PermissionVersionGet is the permission to read an agent version. The analysis
// returns the instructions of the version, so it needs it as well as analyze.
const PermissionVersionGet = "models.applications.versions.get"

// Analyze serves POST: one model call over what the named run stored. It needs
// the analyze permission (the route's gate), the permission to read the agent
// version (checked here), a consent that allows reading now, the agent's latest
// run, instructions that are still the ones the run judged, and a free slot of
// the day. It saves no version: a person saves the proposal through the version
// route.
func (h *Handler) Analyze(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	if h.analyst == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent monitoring analysis is not available"})
		return
	}
	projectID, ok := projectOf(w, r)
	if !ok {
		return
	}
	application, ok := applicationOf(w, r)
	if !ok {
		return
	}
	user, ok := caller(w, r)
	if !ok {
		return
	}
	if _, found, err := h.seen(r, projectID, application, user); err != nil {
		h.internal(r.Context(), w, err)
		return
	} else if !found {
		writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
		return
	}
	if held, err := h.holdsPermission(r, PermissionVersionGet); err != nil {
		h.internal(r.Context(), w, err)
		return
	} else if !held {
		writeCode(w, http.StatusForbidden, faults.MonitoringAnalysisVersionForbidden)
		return
	}
	var body AnalysisRequestBody
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil || !body.RunID.Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run_id is required"})
		return
	}
	got, err := h.analyst.Analyze(r.Context(), agentmonitoring.AnalysisRequest{
		ProjectID: projectID, ApplicationID: application, RunID: body.RunID, Actor: user, Now: h.now(),
	})
	if err != nil {
		h.refuseAnalysis(r.Context(), w, err)
		return
	}
	out := AnalysisView{
		RunID: got.RunID, VersionID: got.VersionID, ConsideredTurns: got.Considered, UsedTurns: got.Used,
		Summary: got.Summary, Findings: make([]FindingView, 0, len(got.Findings)),
		CurrentInstructions: got.Current, InstructionFixWithheld: got.FixWithheld,
	}
	for _, f := range got.Findings {
		out.Findings = append(out.Findings, FindingView{Rank: f.Rank, Impact: f.Impact, Title: f.Title, Detail: f.Detail, Turns: f.Turns})
	}
	if got.Fix != nil {
		out.InstructionFix = &InstructionFixView{Rationale: got.Fix.Rationale, Instructions: got.Fix.Instructions}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) refuseAnalysis(ctx context.Context, w http.ResponseWriter, err error) {
	var refusal *agentmonitoring.Refusal
	switch {
	case errors.As(err, &refusal):
		writeCode(w, http.StatusConflict, refusal.Code)
	case errors.Is(err, agentmonitoring.ErrNoAnalysisRun):
		writeCode(w, http.StatusConflict, faults.MonitoringAnalysisNoRun)
	case errors.Is(err, agentmonitoring.ErrAnalysisRunNotLatest):
		writeCode(w, http.StatusConflict, faults.MonitoringAnalysisRunNotLatest)
	case errors.Is(err, agentmonitoring.ErrAnalysisVersionChanged):
		writeCode(w, http.StatusConflict, faults.MonitoringAnalysisVersionChanged)
	case errors.Is(err, agentmonitoring.ErrAnalysisVersionGone):
		writeCode(w, http.StatusConflict, faults.MonitoringAnalysisVersionGone)
	case errors.Is(err, agentmonitoring.ErrAnalysisAttemptsExhausted):
		writeCode(w, http.StatusTooManyRequests, faults.MonitoringAnalysisAttemptsExhausted)
	case errors.Is(err, agentmonitoring.ErrAnalysisCapReached):
		writeCode(w, http.StatusTooManyRequests, faults.MonitoringAnalysisCapReached)
	case errors.Is(err, agentmonitoring.ErrBudgetExhausted):
		writeCode(w, http.StatusTooManyRequests, faults.MonitoringAnalysisBudgetExhausted)
	case errors.Is(err, agentmonitoring.ErrGuardrailBlocked), errors.Is(err, agentmonitoring.ErrAnalysisFailed):
		writeCode(w, http.StatusBadGateway, faults.MonitoringAnalysisFailed)
	default:
		h.internal(ctx, w, err)
	}
}
