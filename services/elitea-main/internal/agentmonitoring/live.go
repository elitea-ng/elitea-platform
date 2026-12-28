package agentmonitoring

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"math"
	"time"
)

// The Live path (ADR-0040 Amendment 1, A1.6 and A1.7). A Live run reads no real
// turn. It is an ordinary evaluation run on a dataset the agent has, or on the
// agent's own copy of the platform health check, linked from a monitoring run
// that carries its outcome. The run is made by the evaluation orchestrator as
// one blocking model call from the version's instructions and the case input:
// no tool and no toolkit is attached, so a probe cannot make a tool act.

// Live run codes: error_code of a monitoring run whose Live evaluation did not
// finish.
const (
	ErrorLiveStartFailed = "live_start_failed"
	ErrorLiveRunFailed   = "live_run_failed"
	ErrorLiveTimedOut    = "live_timed_out"
)

// LiveTimeout is how long a Live run may stay running before it is settled
// errored: the evaluation orchestrator re-queues an orphan in minutes.
const LiveTimeout = 6 * time.Hour

// ErrNoLiveSource is what Evaluations.Source returns for an agent that has no
// dataset and no probe or starter to make one from.
var ErrNoLiveSource = errors.New("agent monitoring: the agent has no Live source")

// LiveStarter starts a Live run. started is false when the agent has no Live
// source, and that is not an error.
type LiveStarter interface {
	StartLive(ctx context.Context, req RunRequest, fallbackReason string) (started bool, err error)
}

// LiveStart is what the evaluation orchestrator is asked to run.
type LiveStart struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	DatasetID     string
	DimensionIDs  []string
	Actor         objectids.UserID
	// EvalRunID is the id the evaluation run gets: the monitoring run's own, so a
	// start that is repeated finds its run and makes no second one.
	EvalRunID objectids.ObjectID
}

// EvalOutcome is the state of the evaluation run of a Live run.
type EvalOutcome struct {
	// Terminal is true once the run finished, errored or was cancelled.
	Terminal bool
	// Failed is true for a terminal run that errored or was cancelled.
	Failed bool
	// Means is the mean score from 0 to 100 per dimension id, over the scored
	// cases of the run.
	Means map[objectids.ObjectID]float64
}

// Evaluations is the evaluation side of a Live run.
type Evaluations interface {
	// Source returns the dataset of the agent's Live run: a dataset of the
	// agent's release-gate suite, else the agent's own copy of the health
	// check made from probes and the version's conversation starters.
	Source(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID, probes []string) (datasetID string, err error)
	// Start starts the evaluation run and returns its id.
	Start(ctx context.Context, start LiveStart) (evalRunID string, err error)
	// Outcome reads the evaluation run.
	Outcome(ctx context.Context, projectID objectids.ProjectID, evalRunID string) (EvalOutcome, error)
}

// NewLiveRun is the monitoring run row of a Live run.
type NewLiveRun struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	Mode, Trigger string
	Actor         objectids.UserID
	// Fallback is "live" and Reason the Hybrid reason, or both empty.
	Fallback, Reason string
	AfterRunID       *objectids.ObjectID
}

// PendingLive is a Live run that has not settled.
type PendingLive struct {
	ID            objectids.ObjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	Mode          string
	EvalRunID     string
	StartedAt     time.Time
}

// LiveStore keeps the monitoring runs of the Live path.
type LiveStore interface {
	// StartLive records the run and returns its id.
	StartLive(ctx context.Context, run NewLiveRun) (objectids.ObjectID, error)
	Link(ctx context.Context, projectID objectids.ProjectID, runID objectids.ObjectID, evalRunID string) error
	Pending(ctx context.Context, projectID objectids.ProjectID) ([]PendingLive, error)
	PreviousHeadline(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, mode string) (*float64, error)
	FinishRun(ctx context.Context, projectID objectids.ProjectID, runID objectids.ObjectID, end RunEnd) error
}

// LiveRunner starts and settles Live runs.
type LiveRunner struct {
	gate  *Gate
	store LiveStore
	evals Evaluations
	plans Planner
	now   func() time.Time
}

// NewLiveRunner returns a LiveRunner.
func NewLiveRunner(gate *Gate, store LiveStore, evals Evaluations, plans Planner) (*LiveRunner, error) {
	if gate == nil || store == nil || evals == nil || plans == nil {
		return nil, errors.New("agent monitoring: a live runner needs a gate, a store, an evaluation side and a planner")
	}
	return &LiveRunner{gate: gate, store: store, evals: evals, plans: plans, now: time.Now}, nil
}

var _ LiveStarter = (*LiveRunner)(nil)

// StartLive starts the Live run of req's agent. It reads no chat and needs no
// consent. A run already going, or one a newer decision made, is not repeated.
func (l *LiveRunner) StartLive(ctx context.Context, req RunRequest, fallbackReason string) (bool, error) {
	var probes []string
	if _, platform, err := l.gate.Open(ctx, req.ProjectID); err == nil {
		probes = platform.HealthProbes
	}
	dataset, err := l.evals.Source(ctx, req.ProjectID, req.ApplicationID, req.VersionID, probes)
	if errors.Is(err, ErrNoLiveSource) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	run := NewLiveRun{
		ProjectID: req.ProjectID, ApplicationID: req.ApplicationID, VersionID: req.VersionID,
		Mode: req.Mode, Trigger: req.Trigger, Actor: req.Actor, AfterRunID: req.AfterRunID,
	}
	if req.Mode == ModeHybrid {
		run.Fallback, run.Reason = "live", fallbackReason
	}
	runID, err := l.store.StartLive(ctx, run)
	if errors.Is(err, ErrRunInProgress) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	ids := make([]string, 0, len(req.Dimensions))
	for _, dimension := range req.Dimensions {
		ids = append(ids, dimension.ID.String())
	}
	evalID, err := l.evals.Start(ctx, LiveStart{
		ProjectID: req.ProjectID, ApplicationID: req.ApplicationID, VersionID: req.VersionID,
		DatasetID: dataset, DimensionIDs: ids, Actor: req.Actor, EvalRunID: runID,
	})
	if err != nil {
		code := ErrorLiveStartFailed
		if errors.Is(err, ErrBudgetExhausted) {
			code = ErrorBudgetExhausted
		}
		if endErr := l.store.FinishRun(ctx, req.ProjectID, runID, RunEnd{Status: RunErrored, ErrorCode: code}); endErr != nil {
			return false, endErr
		}
		return true, nil
	}
	return true, l.store.Link(ctx, req.ProjectID, runID, evalID)
}

// Settle ends the Live runs of a project whose evaluation run is over, with the
// outcome the targets and the previous run give. A run that has no evaluation
// run after LiveTimeout ends errored.
func (l *LiveRunner) Settle(ctx context.Context, projectID objectids.ProjectID) (int, error) {
	pending, err := l.store.Pending(ctx, projectID)
	if err != nil {
		return 0, err
	}
	settled := 0
	for _, run := range pending {
		end, done, err := l.settleOne(ctx, projectID, run)
		if err != nil {
			return settled, err
		}
		if !done {
			continue
		}
		err = l.store.FinishRun(ctx, projectID, run.ID, end)
		if errors.Is(err, ErrRunNotRunning) {
			// Another server settled it first.
			continue
		}
		if err != nil {
			return settled, err
		}
		settled++
	}
	return settled, nil
}

func (l *LiveRunner) settleOne(ctx context.Context, projectID objectids.ProjectID, run PendingLive) (RunEnd, bool, error) {
	if run.EvalRunID == "" {
		if l.now().Sub(run.StartedAt) < LiveTimeout {
			return RunEnd{}, false, nil
		}
		return RunEnd{Status: RunErrored, ErrorCode: ErrorLiveTimedOut}, true, nil
	}
	outcome, err := l.evals.Outcome(ctx, projectID, run.EvalRunID)
	if err != nil {
		return RunEnd{}, false, err
	}
	if !outcome.Terminal {
		if l.now().Sub(run.StartedAt) < LiveTimeout {
			return RunEnd{}, false, nil
		}
		return RunEnd{Status: RunErrored, ErrorCode: ErrorLiveTimedOut}, true, nil
	}
	if outcome.Failed || len(outcome.Means) == 0 {
		return RunEnd{Status: RunErrored, ErrorCode: ErrorLiveRunFailed}, true, nil
	}
	plan, err := l.plans.Plan(ctx, projectID, run.ApplicationID)
	if errors.Is(err, ErrNoPlan) {
		return RunEnd{Status: RunErrored, ErrorCode: ErrorLiveRunFailed}, true, nil
	}
	if err != nil {
		// A read that failed is tried again at the next pass, not turned into a failed run.
		return RunEnd{}, false, err
	}
	previous, err := l.store.PreviousHeadline(ctx, projectID, run.ApplicationID, run.Mode)
	if err != nil {
		return RunEnd{}, false, err
	}
	headline, result := liveOutcome(plan.Dimensions, outcome.Means, previous)
	if result == "" {
		return RunEnd{Status: RunErrored, ErrorCode: ErrorLiveRunFailed}, true, nil
	}
	return RunEnd{Status: RunFinished, Outcome: result, Headline: headline}, true, nil
}

// liveOutcome is the status rule of A1.6 over the means of an evaluation run:
// Failed when a scored dimension misses its target, Warning when every target
// is met and the headline fell WarningDrop or more against the previous run of
// the same mode, Passed otherwise. No mean on any dimension gives no outcome.
func liveOutcome(dimensions []RunDimension, means map[objectids.ObjectID]float64, previous *float64) (*float64, string) {
	total, count, failed := 0.0, 0, false
	for _, dimension := range dimensions {
		mean, scored := means[dimension.ID]
		if !scored {
			continue
		}
		total += mean
		count++
		failed = failed || mean < dimension.Target
	}
	if count == 0 {
		return nil, ""
	}
	headline := math.Round(total/float64(count)*100) / 100
	switch {
	case failed:
		return &headline, OutcomeFailed
	case previous != nil && *previous-headline >= WarningDrop:
		return &headline, OutcomeWarning
	}
	return &headline, OutcomePassed
}
