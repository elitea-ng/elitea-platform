package evaluation

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// VersionOwnerReader answers whether the agent a run names is in the project
// and whether the version is one of that agent's. The run repository
// implements it; the starter type-asserts it, as it does BudgetReader.
type VersionOwnerReader interface {
	AgentVersionOwner(ctx context.Context, projectID string, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (VersionOwner, error)
}

// VersionOwner is what AgentVersionOwner found.
type VersionOwner struct {
	// AgentInProject is true when the agent is a row of the project.
	AgentInProject bool
	// VersionOfAgent is true when the version exists and is a version of the agent.
	VersionOfAgent bool
}

// BudgetReader answers whether a project's enforced monthly budget is used up.
// The run repository implements it; the starter type-asserts it, as the
// orchestrator does the limit markers, so a double that does not care is not
// forced to.
type BudgetReader interface {
	ProjectBudgetExhausted(ctx context.Context, projectID string) (bool, error)
}

// errBudgetExhausted is the 402 a run start is refused with when the project's
// enforced budget is used up: every model call of the run would be refused by
// the gateway, and the run would end "No score" with only a status code
// (issue 4160). It names the budget and what to do about it.
var errBudgetExhausted error = &apierr.APIError{
	Status:  http.StatusPaymentRequired,
	Code:    "payment_required",
	Message: BudgetExhaustedMessage + "; the run was not started",
}

// BudgetExhaustedMessage is the reason a project's used-up budget is given
// everywhere an evaluation names it: the refusal at run start, and the case
// and run a gateway refusal ends.
const BudgetExhaustedMessage = "the project's monthly budget is used up, so every model call is refused until the budget resets or an administrator raises the limit"

// RunStarter starts a run: it reads the cases, freezes the snapshot, writes
// the `created` row and enqueues it. The run start route and the release
// gate (internal/releasegate) both start runs through it, so there is one
// way to start a run and one orchestrator that executes it.
type RunStarter struct {
	runs         RunRepository
	dimensions   Repository
	orchestrator Enqueuer
	// suites resolves a start's suite_id. Nil refuses a start that names one.
	suites SuiteReader
}

// WithSuites lets the starter resolve the suite a start names, and freeze its
// limits into the run's snapshot.
func (s *RunStarter) WithSuites(suites SuiteReader) *RunStarter {
	s.suites = suites
	return s
}

// NewRunStarter builds the starter. A nil orchestrator stores the row and
// leaves it to the recovery sweep of whichever process has one.
func NewRunStarter(runs RunRepository, dimensions Repository, orchestrator Enqueuer) *RunStarter {
	return &RunStarter{runs: runs, dimensions: dimensions, orchestrator: orchestrator}
}

// Start starts one run of a validated input. createdBy is the person the
// run's model calls are made for. agent, when not nil, freezes the agent
// turn's instructions and model into the snapshot (SnapshotAgent).
//
// The refusals are typed API errors: an empty dataset is a 400, a dataset
// whose every case is excluded is a 422, and a dimension that is not in the
// library or cannot be scored by the ai engine is a 400 or a 501.
func (s *RunStarter) Start(
	ctx context.Context,
	projectID string,
	input RunStartInput,
	createdBy *objectids.UserID,
	agent *SnapshotAgent,
) (Run, error) {
	if err := s.refuseForeignVersion(ctx, projectID, input); err != nil {
		return Run{}, err
	}
	if err := s.refuseWhenBudgetExhausted(ctx, projectID); err != nil {
		return Run{}, err
	}

	// The cases are read through the SAME project id the route is scoped to.
	// A dataset id belonging to another project resolves against p_<this
	// project> and simply is not found, which is the cross-project refusal:
	// there is no path by which a caller reaches another tenant's schema,
	// because the schema name comes from the URL segment the membership
	// middleware already bound to the caller.
	cases, err := s.runs.DatasetCases(ctx, projectID, input.DatasetID)
	if err != nil {
		return Run{}, err
	}
	if len(cases) == 0 {
		return Run{}, apierr.BadRequest("this dataset has no cases: add at least one before starting a run")
	}
	// Excluded cases stay in the dataset and out of the run. The filter is
	// applied HERE, before the snapshot, so the snapshot is the list the
	// orchestrator executes and a toggle after the start cannot change it.
	cases = activeCases(cases)
	if len(cases) == 0 {
		return Run{}, errAllCasesExcluded
	}
	// The named suite is read once, here; what it changes for itself is copied
	// into the snapshot and the suite is never read again (issues 4140, 4148).
	suite, err := s.readSuite(ctx, projectID, input)
	if err != nil {
		return Run{}, err
	}
	var leftOut []string
	if suite != nil {
		cases, leftOut = withoutSuiteCases(cases, suite.ExcludedCaseIDs)
		if len(cases) == 0 {
			return Run{}, errSuiteLeavesNoCase
		}
	}

	snapshot, err := buildSnapshot(ctx, s.dimensions, projectID, input.ApplicationID, input.DimensionIDs, cases,
		codeScoringUnavailable(s.orchestrator))
	if err != nil {
		return Run{}, err
	}
	snapshot.Agent = agent
	// A run started now takes the weighted headline; the rule is on the run so
	// the scorecard says which one applied (issue 4146).
	snapshot.HeadlineRule = HeadlineRuleWeighted
	if err := freezeSuite(suite, leftOut, &snapshot); err != nil {
		return Run{}, err
	}
	mode, note, err := resolveExecutionMode(input, snapshot, agent)
	if err != nil {
		return Run{}, err
	}
	snapshot.ExecutionNote = note
	if mode == ExecutionModeRuntimePlane && input.ApplicationID == nil {
		return Run{}, apierr.BadRequest("application_id is required: a runtime_plane run executes the agent")
	}
	freezeExecutionMode(&snapshot, mode)

	created, err := s.runs.CreateRun(ctx, projectID, Run{
		ID:                   input.RunID,
		DatasetID:            input.DatasetID,
		ApplicationID:        input.ApplicationID,
		ApplicationVersionID: input.ApplicationVersionID,
		TriggerType:          input.TriggerType,
		CreatedBy:            createdBy,
		Status:               RunStatusCreated,
		ExecutionMode:        mode,
		Snapshot:             snapshot,
		Progress:             RunProgress{Done: 0, Total: len(cases)},
	})
	if err != nil {
		return Run{}, err
	}

	// The row is written FIRST and enqueued SECOND. If the process dies
	// between the two, the recovery sweep finds a `created` row and runs it;
	// enqueueing first would leave a job with no row for the worker to claim.
	if s.orchestrator != nil {
		s.orchestrator.Enqueue(RunRef{ProjectID: projectID, RunID: created.ID})
	}
	return created, nil
}

// IsPairRefusal is true for the refusals of a start that is not coherent: an
// agent and version that do not go together, and the combined path dimension
// selected with one of its three groups. They answer 400 with the fault's code.
func IsPairRefusal(fault *faults.Error) bool {
	return fault.Code() == faults.EvaluationAgentNotInProject ||
		fault.Code() == faults.EvaluationVersionNotOfAgent ||
		fault.Code() == faults.EvaluationPathRowsMixed
}

// refuseForeignVersion refuses a start whose agent is not in the project, or
// whose version is not one of that agent's. The snapshot would record a pair
// that never existed, and the run would score one agent's version as another.
// Both the run route and the release gate start runs here. A start that names
// no agent has no pair to check.
func (s *RunStarter) refuseForeignVersion(ctx context.Context, projectID string, input RunStartInput) error {
	reader, ok := s.runs.(VersionOwnerReader)
	if !ok || input.ApplicationID == nil || input.ApplicationVersionID == nil {
		return nil
	}
	owner, err := reader.AgentVersionOwner(ctx, projectID, *input.ApplicationID, *input.ApplicationVersionID)
	if err != nil {
		return err
	}
	if !owner.AgentInProject {
		return faults.New(faults.EvaluationAgentNotInProject, nil)
	}
	if !owner.VersionOfAgent {
		return faults.New(faults.EvaluationVersionNotOfAgent, nil)
	}
	return nil
}

// refuseWhenBudgetExhausted refuses the start when the project's enforced
// budget is used up. A budget that cannot be read does not block the start:
// the gateway still refuses each call, and the run ends with the budget as the
// reason (orchestrator budget stop).
func (s *RunStarter) refuseWhenBudgetExhausted(ctx context.Context, projectID string) error {
	reader, ok := s.runs.(BudgetReader)
	if !ok {
		return nil
	}
	exhausted, err := reader.ProjectBudgetExhausted(ctx, projectID)
	if err != nil {
		slog.WarnContext(ctx, "evaluation: could not read the project's budget; the run is started and the gateway decides each call",
			"project_id", projectID, "error", err)
		return nil
	}
	if exhausted {
		return errBudgetExhausted
	}
	return nil
}

// CancelRun cancels a run this starter started and nobody will read (a
// release gate whose start failed, releasegate.RunCanceller): the row
// first, which makes the cancel durable, then the in-process work, as the
// cancel route does.
func (s *RunStarter) CancelRun(ctx context.Context, projectID, runID string) error {
	if _, err := s.runs.CancelRun(ctx, projectID, runID); err != nil {
		return err
	}
	if s.orchestrator != nil {
		s.orchestrator.Cancel(RunRef{ProjectID: projectID, RunID: runID})
	}
	return nil
}

// readSuite reads the suite a run names. A run started without a suite has none.
func (s *RunStarter) readSuite(ctx context.Context, projectID string, input RunStartInput) (*Suite, error) {
	if input.SuiteID == nil || *input.SuiteID == "" {
		return nil, nil
	}
	if s.suites == nil {
		return nil, apierr.NotImplemented("evaluation suites are not available on this deployment")
	}
	suite, err := s.suites.GetSuite(ctx, projectID, *input.SuiteID)
	if err != nil {
		return nil, err
	}
	return &suite, nil
}

// freezeSuite copies the named suite into the snapshot: its limits, the weight
// and target it states for the run's dimensions, and the cases it left out
// (already removed from the run's case list; leftOut records them). A run
// started without a suite has no limit and no override.
func freezeSuite(suite *Suite, leftOut []string, snapshot *RunSnapshot) error {
	if suite == nil {
		return nil
	}
	limits := suite.RunLimits
	snapshot.Limits = &limits
	snapshot.SuiteID = suite.ID
	applied, err := applyDimensionOverrides(snapshot, suite.DimensionOverrides)
	if err != nil {
		return err
	}
	if recorded := (&SnapshotSuiteOverrides{Dimensions: applied, ExcludedCases: leftOut}); !recorded.IsEmpty() {
		snapshot.SuiteOverrides = recorded
	}
	return nil
}

// errRuntimePlaneFrozenAgent is the 422 for a runtime_plane run that carries a
// frozen agent definition. A release gate freezes the instructions and model it
// measures, and a real agent run executes the version as the chat start path
// freezes it, so the two cannot both be honoured.
var errRuntimePlaneFrozenAgent error = &apierr.APIError{
	Status:  http.StatusUnprocessableEntity,
	Code:    "unprocessable_entity",
	Message: "a release gate run measures a frozen agent definition and is executed as predict_blocking; the runtime_plane execution mode is not available for it",
}

// ExecutionNoteGateFallback is the note a release gate run carries when its
// suite asked for runtime_plane and the gate ran it as predict_blocking.
const ExecutionNoteGateFallback = "The saved limits ask for agent runs, but a release gate run measures a frozen agent definition, so its cases ran as one model call each."

// resolveExecutionMode picks how the run executes its cases: the start's own
// choice, else the suite's, else predict_blocking. A mode the SUITE asked for
// that a gate run cannot honour falls back to predict_blocking with a note on
// the run; an explicit override of the start is refused (422) instead.
func resolveExecutionMode(input RunStartInput, snapshot RunSnapshot, agent *SnapshotAgent) (string, string, error) {
	if input.ExecutionMode != "" {
		if input.ExecutionMode == ExecutionModeRuntimePlane && agent != nil {
			return "", "", errRuntimePlaneFrozenAgent
		}
		return input.ExecutionMode, "", nil
	}
	if snapshot.Limits != nil && snapshot.Limits.ExecutionMode == ExecutionModeRuntimePlane {
		if agent != nil {
			return ExecutionModePredictBlocking, ExecutionNoteGateFallback, nil
		}
		return ExecutionModeRuntimePlane, "", nil
	}
	return ExecutionModePredictBlocking, "", nil
}

// freezeExecutionMode makes the snapshot say what the run does: the mode, and
// the runtime_plane controls only for a runtime_plane run (a start that
// overrides a runtime_plane suite to predict_blocking must not carry limits
// that the run cannot enforce). A runtime_plane run with no suite gets a
// limits block with the defaults, so the orchestrator reads one shape.
func freezeExecutionMode(snapshot *RunSnapshot, mode string) {
	if snapshot.Limits == nil {
		if mode != ExecutionModeRuntimePlane {
			return
		}
		keep := true
		snapshot.Limits = &RunLimits{OnRunLimit: RunLimitActionStop, StoreToolOutputs: &keep}
	}
	snapshot.Limits.ExecutionMode = mode
	if mode != ExecutionModeRuntimePlane {
		snapshot.Limits.StepLimitPerCase = nil
		snapshot.Limits.TimeLimitPerCaseSeconds = nil
	}
}
