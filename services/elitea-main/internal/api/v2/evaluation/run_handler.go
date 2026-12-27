package evaluation

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Enqueuer is the orchestrator, as the route needs it.
//
// A narrow interface rather than *Orchestrator, so the handler tests can prove
// that starting a run ENQUEUES it — which is the difference between a route
// that stores a `created` row nobody will ever execute and a route that starts
// a run. That exact shape (a write that answers 200 and nothing happens) is
// what this repository's evidence bar is written about.
type Enqueuer interface {
	Enqueue(ref RunRef)
	Cancel(ref RunRef)
}

// RunHandler serves the five run routes.
type RunHandler struct {
	runs         RunRepository
	dimensions   Repository
	orchestrator Enqueuer
	suites       SuiteReader
	evidence     EvidenceReadCheck
}

// WithEvidenceReadCheck lets the scorecard return the tool outputs a
// runtime_plane case kept to callers who hold runs.evidence.read. Without it
// they are always withheld.
func (h *RunHandler) WithEvidenceReadCheck(check EvidenceReadCheck) *RunHandler {
	h.evidence = check
	return h
}

// WithSuites lets a run start name a suite (RunStartInput.SuiteID).
func (h *RunHandler) WithSuites(suites SuiteReader) *RunHandler {
	h.suites = suites
	return h
}

func NewRunHandler(runs RunRepository, dimensions Repository, orchestrator Enqueuer) *RunHandler {
	return &RunHandler{runs: runs, dimensions: dimensions, orchestrator: orchestrator}
}

type runListResponse struct {
	Rows  []Run `json:"rows"`
	Total int   `json:"total"`
}

func (h *RunHandler) List(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")

	filter := RunListFilter{Limit: DefaultRunListLimit}
	if raw := r.URL.Query().Get("application_id"); raw != "" {
		parsed, ok := objectids.Param[objectids.ApplicationID](raw)
		if !ok {
			// Not a GUID answers like a GUID nobody has: no runs.
			writeJSON(w, http.StatusOK, runListResponse{Rows: []Run{}})
			return
		}
		filter.ApplicationID = &parsed
	}
	if raw := r.URL.Query().Get("dataset_id"); raw != "" {
		filter.DatasetID = &raw
	}
	if raw := r.URL.Query().Get("before_run_id"); raw != "" {
		filter.BeforeID = &raw
	}
	filter.ScoredOnly = r.URL.Query().Get("scored_only") == "true"
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > MaxRunListLimit {
			apierr.Write(w, apierr.BadRequest("limit must be a whole number between 1 and 200"))
			return
		}
		filter.Limit = parsed
	}

	runs, err := h.runs.ListRuns(r.Context(), projectID, filter)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if runs == nil {
		runs = []Run{}
	}
	for index := range runs {
		runs[index] = withoutFrozenAgent(runs[index])
	}
	writeJSON(w, http.StatusOK, runListResponse{Rows: runs, Total: len(runs)})
}

// withoutFrozenAgent drops the frozen agent (SnapshotAgent) from a run on
// the wire. It holds the agent's instructions, which the run read
// permission does not grant; the version and release reads do.
func withoutFrozenAgent(run Run) Run {
	run.Snapshot.Agent = nil
	// A code dimension's script is dimension content, read through the
	// library: it is not part of a run's response.
	hasCode := false
	for _, dimension := range run.Snapshot.Dimensions {
		hasCode = hasCode || dimension.Code != "" || dimension.ReturnContract != "" || dimension.PathRule != ""
	}
	if hasCode {
		stripped := make(map[string]SnapshotDimension, len(run.Snapshot.Dimensions))
		for id, dimension := range run.Snapshot.Dimensions {
			dimension.Code, dimension.ReturnContract, dimension.PathRule = "", "", ""
			stripped[id] = dimension
		}
		run.Snapshot.Dimensions = stripped
	}
	// EnginePathGroup is a name between servers. The contract knows `path`.
	bindings := slices.Clone(run.Snapshot.Bindings)
	for index := range bindings {
		if bindings[index].Engine == EnginePathGroup {
			bindings[index].Engine = EnginePath
		}
	}
	run.Snapshot.Bindings = bindings
	return run
}

func (h *RunHandler) Get(w http.ResponseWriter, r *http.Request) {
	run, err := h.runs.GetRun(r.Context(),
		chi.URLParam(r, "projectID"), chi.URLParam(r, "runID"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, withoutFrozenAgent(run))
}

// Start builds the run's SNAPSHOT and queues the job (RunStarter).
//
// The snapshot is built in this package and not in the repository, because
// it encodes product rules — an `ai` binding takes the dimension's own
// default weight and target, and a `code` dimension is refused with a named
// reason — and those rules belong where a handler test can reach them.
func (h *RunHandler) Start(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")

	var input RunStartInput
	if !decodeStrict(w, r, &input) {
		return
	}
	input.Normalize()
	if err := input.Validate(); err != nil {
		apierr.Write(w, err)
		return
	}

	created, err := NewRunStarter(h.runs, h.dimensions, h.orchestrator).WithSuites(h.suites).
		Start(r.Context(), projectID, input, callerUserID(r), nil)
	if err != nil {
		var fault *faults.Error
		if errors.As(err, &fault) && IsPairRefusal(fault) {
			httperr.Write(w, r, slog.Default(), http.StatusBadRequest, fault)
			return
		}
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, withoutFrozenAgent(created))
}

// errAllCasesExcluded is the 422 for a dataset whose every case is excluded.
//
// It is a 422 and not the 400 an EMPTY dataset gets: the body is well formed
// and the dataset has cases, but its current state cannot be run. The message
// names the fix, because "no cases" would send the author to add a case that
// is already there.
var errAllCasesExcluded error = &apierr.APIError{
	Status:  http.StatusUnprocessableEntity,
	Code:    "unprocessable_entity",
	Message: "every case in this dataset is excluded: include at least one case before starting a run",
}

// activeCases drops the excluded cases and keeps the order.
func activeCases(cases []DatasetCase) []DatasetCase {
	active := make([]DatasetCase, 0, len(cases))
	for _, testCase := range cases {
		if !testCase.Excluded {
			active = append(active, testCase)
		}
	}
	return active
}

// unknownDimension is the 400 for a dimension id the run's library does not
// hold. A run of an agent may also use that agent's own dimensions, so the
// message names them only when the run names an agent.
func unknownDimension(id string, applicationID *objectids.ApplicationID) error {
	if applicationID == nil {
		return apierr.BadRequest("dimension " + id + " is not in this project's library")
	}
	return apierr.BadRequest("dimension " + id + " is not in this project's library or this agent's own dimensions")
}

// buildSnapshot freezes the dimensions a run is scored against.
//
// The library a run may name is the one the Runs form offers for the same
// agent: project and platform dimensions, plus the `agent_adhoc` dimensions
// of the run's own agent (applicationID). A run with no agent sees no
// agent-only dimension, and a run of agent A never sees agent B's.
func buildSnapshot(
	ctx context.Context,
	dimensions Repository,
	projectID string,
	applicationID *objectids.ApplicationID,
	dimensionIDs []string,
	cases []DatasetCase,
	codeUnavailable string,
) (RunSnapshot, error) {
	library, err := dimensions.List(ctx, projectID, ListFilter{IncludePlatform: true, ApplicationID: applicationID})
	if err != nil {
		return RunSnapshot{}, err
	}
	byID := make(map[string]Dimension, len(library))
	for _, dimension := range library {
		byID[dimension.ID] = dimension
	}

	snapshot := RunSnapshot{
		Cases:      make([]SnapshotCase, 0, len(cases)),
		Dimensions: make(map[string]SnapshotDimension, len(dimensionIDs)),
		Bindings:   make([]SnapshotBinding, 0, len(dimensionIDs)),
	}
	for index, testCase := range cases {
		snapshot.Cases = append(snapshot.Cases, SnapshotCase{ID: testCase.ID, OrderIndex: index, ExpectedPath: testCase.ExpectedPath})
	}

	if err := refuseMixedPathRows(dimensionIDs, byID); err != nil {
		return RunSnapshot{}, err
	}
	for index, id := range dimensionIDs {
		dimension, known := byID[id]
		if !known {
			// NOT skipped. A run that quietly dropped a dimension the caller
			// asked for would report a headline over fewer criteria than the
			// request named, and nothing would say so.
			return RunSnapshot{}, unknownDimension(id, applicationID)
		}
		// The ai engine scores a dimension that allows it. A dimension that
		// allows only the human engine is scored by a reviewer: its results
		// wait as pending_human until a human score is recorded (human.go). A
		// code-only dimension is scored by its validation code in the code
		// sandbox (code_dimension.go); a deployment with no sandbox refuses it
		// here, with the reason, and never scores it some other way.
		engine, ok := runEngine(dimension)
		if !ok {
			return RunSnapshot{}, apierr.BadRequest(
				"dimension " + dimension.Name + " cannot be scored: it allows only the " + engineList(dimension) + " engine")
		}
		if engine == EngineCode && codeUnavailable != "" {
			return RunSnapshot{}, apierr.NotImplemented(
				"dimension " + dimension.Name + " is scored by the code engine, and cannot be scored here: " + codeUnavailable)
		}
		snapshot.Dimensions[id] = SnapshotDimension{
			Name:        dimension.Name,
			Description: dimension.Description,
			ScaleType:   dimension.ScaleType,
			ScaleMin:    dimension.ScaleMin,
			ScaleMax:    dimension.ScaleMax,
			Polarity:    dimension.Polarity,
			PathRule:    dimension.PathRule,
		}
		if engine == EngineCode {
			frozen := snapshot.Dimensions[id]
			frozen.Code, frozen.ReturnContract = dimension.Code, dimension.ReturnContract
			snapshot.Dimensions[id] = frozen
		}
		if engine == EnginePath && dimension.PathRule != "" {
			engine = EnginePathGroup
		}
		snapshot.Bindings = append(snapshot.Bindings, SnapshotBinding{
			DimensionID:    id,
			Engine:         engine,
			Weight:         dimension.DefaultWeight,
			Target:         dimension.DefaultTarget,
			TargetOperator: dimension.DefaultTargetOperator,
			OrderIndex:     index,
		})
	}
	return snapshot, nil
}

// refuseMixedPathRows refuses a run that selects the combined "Expected path"
// dimension together with one of the three group dimensions (issue 4135). Both
// judge the same rules, so the run would count every rule twice and weigh the
// path more than a run that names either. It answers
// evaluation.path_rows_mixed; the Runs form says the same before the start.
func refuseMixedPathRows(dimensionIDs []string, byID map[string]Dimension) error {
	combined, grouped := false, false
	for _, id := range dimensionIDs {
		dimension, known := byID[id]
		if !known || !isPathDimension(dimension) {
			continue
		}
		if dimension.PathRule == "" {
			combined = true
		} else {
			grouped = true
		}
	}
	if combined && grouped {
		return faults.New(faults.EvaluationPathRowsMixed, nil)
	}
	return nil
}

// isPathDimension reports whether a dimension is scored by the path engine.
func isPathDimension(dimension Dimension) bool {
	for _, engine := range dimension.AllowedEngines {
		if engine == EnginePath {
			return true
		}
	}
	return false
}

// runEngine picks the engine a run scores a dimension with: ai when the
// dimension allows it, else human, else code. The second value is false for a
// dimension with no engine at all.
func runEngine(dimension Dimension) (string, bool) {
	human, code := false, false
	for _, engine := range dimension.AllowedEngines {
		switch engine {
		case EnginePath:
			return EnginePath, true
		case EngineAI:
			return EngineAI, true
		case EngineHuman:
			human = true
		case EngineCode:
			code = true
		}
	}
	if human {
		return EngineHuman, true
	}
	if code {
		return EngineCode, true
	}
	return "", false
}

func engineList(dimension Dimension) string {
	out := ""
	for index, engine := range dimension.AllowedEngines {
		if index > 0 {
			out += "/"
		}
		out += engine
	}
	if out == "" {
		return "(none)"
	}
	return out
}

// Cancel stops a run.
//
// THE ROW IS WRITTEN FIRST and the goroutine is signalled second. The write is
// what makes the cancel durable: a signal to an in-process goroutine is lost
// if the run is being executed by a DIFFERENT replica, and a queued run has no
// goroutine at all. The orchestrator's own claim is `created → running`, so a
// row already moved to `cancelled` can never be claimed.
func (h *RunHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	runID := chi.URLParam(r, "runID")

	cancelled, err := h.runs.CancelRun(r.Context(), projectID, runID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if h.orchestrator != nil {
		h.orchestrator.Cancel(RunRef{ProjectID: projectID, RunID: runID})
	}
	writeJSON(w, http.StatusOK, withoutFrozenAgent(cancelled))
}

// scorecardResponse is the scorecard: the run, one page of its results and its
// headline.
//
// Its keys are the reference's ResultsScorecardDialog's: `run`, `results`,
// `headline_score`, `total`, `offset`. The human scores are read through their
// own route (human.go), and a result a reviewer has not scored yet is a
// `pending_human` result.
type scorecardResponse struct {
	Run           Run         `json:"run"`
	Results       []RunResult `json:"results"`
	HeadlineScore *float64    `json:"headline_score"`
	Total         int         `json:"total"`
	Offset        int         `json:"offset"`
	// Unavailable names the parts of the reference scorecard this release does
	// not serve, each with a reason. It is not an error list; it is what stops
	// an absent capability from reading as an empty one.
	Unavailable []capabilityGap `json:"unavailable"`
}

type capabilityGap struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// scorecardGaps lists the parts of the reference scorecard this deployment
// does not serve for THIS run. Code dimensions are scored (issue 4128), so the
// only gap left is a run that has code bindings on a deployment whose code
// sandbox is gone: the reason is then the deployment's, and it is not repeated
// on a scorecard that has no code dimension.
func (h *RunHandler) scorecardGaps(run Run) []capabilityGap {
	gaps := []capabilityGap{}
	for _, binding := range run.Snapshot.Bindings {
		if binding.Engine != EngineCode {
			continue
		}
		if reason := codeScoringUnavailable(h.orchestrator); reason != "" {
			gaps = append(gaps, capabilityGap{Key: "platform_validations", Reason: "Code dimensions are not scored: " + reason})
		}
		break
	}
	return gaps
}

// codeScoringUnavailable asks the run's orchestrator whether code dimensions
// can be scored. An enqueuer that does not say can not score them.
func codeScoringUnavailable(enqueuer Enqueuer) string {
	if scoring, ok := enqueuer.(CodeScoring); ok && scoring != nil {
		return scoring.CodeScoringUnavailable()
	}
	return ReasonNoCodeSandbox
}

func (h *RunHandler) Results(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	runID := chi.URLParam(r, "runID")

	page := ResultPage{Limit: DefaultResultPageLimit}
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > MaxResultPageLimit {
			apierr.Write(w, apierr.BadRequest("limit must be a whole number between 1 and 2000"))
			return
		}
		page.Limit = parsed
	}
	if raw := r.URL.Query().Get("offset"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			apierr.Write(w, apierr.BadRequest("offset must be a whole number of 0 or more"))
			return
		}
		page.Offset = parsed
	}

	// The RUN is read first. A scorecard for a run that does not exist must be
	// a 404 and not a 200 with an empty result list — the second is what a
	// reader interprets as "the run produced nothing".
	run, err := h.runs.GetRun(r.Context(), projectID, runID)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	results, total, err := h.runs.ListResults(r.Context(), projectID, runID, page)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if results == nil {
		results = []RunResult{}
	}
	if !h.evidence.holds(r) {
		for index := range results {
			stripToolOutputs(&results[index])
		}
	}
	writeJSON(w, http.StatusOK, scorecardResponse{
		Run:           withoutFrozenAgent(run),
		Results:       results,
		HeadlineScore: run.HeadlineScore,
		Total:         total,
		Offset:        page.Offset,
		Unavailable:   h.scorecardGaps(run),
	})
}

// callerUserID reads the authenticated principal's user id, or nil.
//
// It is stored on the run because the run's model calls happen minutes after
// this request is over: the orchestrator has no request context, so an actor it
// did not persist is an actor it cannot sign. The gateway bills and authorizes
// on that identity, and a background job with no actor bills the project to
// nobody.
//
// nil is not an error. The route is mounted under the auth composition root in
// production, but the integration harness mounts it bare, and a run started
// there is still a legitimate run — it just carries no person.
func callerUserID(r *http.Request) *objectids.UserID {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return nil
	}
	// UserID is the resolved auth_core__user id; ID is the compatibility
	// alias. UserID is preferred at every security boundary in this codebase,
	// so it is preferred here too, with ID as the fallback for the validators
	// that set only the alias.
	raw := user.UserID
	if raw == "" {
		raw = user.ID
	}
	parsed, err := objectids.ParseUserID(raw)
	if err != nil || !parsed.Valid() {
		return nil
	}
	return &parsed
}
