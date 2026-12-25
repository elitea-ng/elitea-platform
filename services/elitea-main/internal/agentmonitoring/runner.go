package agentmonitoring

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"math"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// Trigger values of a monitoring run (tenant/0265).
const (
	TriggerOnDemand  = "on_demand"
	TriggerScheduled = "scheduled"
)

// Run status values (tenant/0265).
const (
	RunRunning   = "running"
	RunFinished  = "finished"
	RunErrored   = "errored"
	RunCancelled = "cancelled"
)

// Run error codes: fixed codes, never a message (tenant/0265 error_code).
const (
	// ErrorConsentRevoked ends a running History run at its next batch (A1.2).
	ErrorConsentRevoked = "consent_revoked"
	// ErrorPlatformDisabled ends a running History run when the platform switch
	// goes off: like a withdrawal it is a refusal, not a failure of the judge.
	ErrorPlatformDisabled = "platform_disabled"
	// ErrorConsentCheckFailed ends a run whose consent could not be read
	// between two batches (a database error): it stops, as it would for a
	// withdrawal, but the code says the reason was the read.
	ErrorConsentCheckFailed = "consent_check_failed"
	// ErrorBudgetExhausted ends a run when the gateway refuses the judge call
	// for the project's budget.
	ErrorBudgetExhausted = "budget_exhausted"
	// ErrorJudgeFailed ends a run when the judge call failed for another reason.
	ErrorJudgeFailed = "judge_failed"
)

// ErrBudgetExhausted is what a Judge returns when the project's budget refused
// the call. The run stops with ErrorBudgetExhausted and keeps what it judged.
var ErrBudgetExhausted = errors.New("agent monitoring: the project's budget is exhausted")

// RunTimeout bounds one run. A run that is still judging after it ends errored
// (judge_failed): a hung judge cannot keep an agent's one running slot.
const RunTimeout = 2 * time.Hour

// AbandonedAfter is how long a run may stay running before another start treats
// it as abandoned (its server died, or it was cut off before it could write its
// end) and ends it errored with ErrorRunAbandoned. It is longer than RunTimeout,
// so a run that is alive is never taken for a dead one.
const AbandonedAfter = RunTimeout + time.Hour

// ErrorRunAbandoned ends a run that nothing finished: see AbandonedAfter.
const ErrorRunAbandoned = "run_abandoned"

// finishTimeout bounds the write of a run's end after its own context was
// cancelled, so that a stopped request or a shutdown still ends the run.
const finishTimeout = 30 * time.Second

// BatchSize is how many turns are judged between two reads of the consent. A
// revoked consent stops a running run at the next batch (A1.2).
const BatchSize = 5

// WarningDrop is the fall of the headline score, against the previous run of
// the same mode, that makes a run a Warning (A1.6).
const WarningDrop = 10.0

// Outcome values of a finished run (tenant/0270).
const (
	OutcomePassed  = "passed"
	OutcomeWarning = "warning"
	OutcomeFailed  = "failed"
)

// RunDimension is a dimension a run scores with the target its aggregate must
// meet.
type RunDimension struct {
	Dimension
	// Target is the aggregate (mean) score from 0 to 100 the dimension must
	// reach. Zero means any score meets it.
	Target float64
}

// RunRequest names one monitoring run. Every path that starts one (the
// schedule, a person's start, a retry) builds this and calls Runner.Run: there
// is no other way to read a turn for scoring.
type RunRequest struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	// Mode is history or hybrid. A live agent reads no real turn and has no
	// monitoring run.
	Mode    string
	Trigger string
	// Actor is the user whose access the run uses and to whom the model calls
	// are charged (the last person to save the watch row, A1.8).
	Actor      objectids.UserID
	Dimensions []RunDimension
	// AfterRunID is set by a scheduled start: the id of the newest run of the
	// agent in this mode that the decision to start saw (0 for none). The run
	// is not made if a newer one exists when it is about to start, so two
	// servers that both found the agent due make one run between them. Nil for
	// a person's start.
	AfterRunID *objectids.ObjectID
}

// ReaderSession is a tenant-bound reader for one read.
type ReaderSession interface {
	Read(ctx context.Context, consent Consent, req Request) (Sample, error)
	// Close releases the connection.
	Close(ctx context.Context) error
}

// RunStore is where a run, its counts and its masked results are kept.
type RunStore interface {
	// OpenReader returns a reader bound to the project's tenant schema.
	OpenReader(ctx context.Context, projectID objectids.ProjectID) (ReaderSession, error)
	// PreviousHeadline is the headline score of the newest finished run of the
	// agent in the same mode, or nil.
	PreviousHeadline(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, mode string) (*float64, error)
	// StartRun records a running run and reserves its turns from the project's
	// daily cap, in one step under the project lock, so that two starts at the
	// same time, on one server or two, cannot spend the same turns twice. It
	// returns ErrDailyCap when no turn is left and ErrRunInProgress when the
	// agent already has a running run.
	StartRun(ctx context.Context, run NewRun) (StartedRun, error)
	// AddResults records the masked results of a batch.
	AddResults(ctx context.Context, projectID objectids.ProjectID, runID objectids.ObjectID, results []TurnResult) error
	// FinishRun records the end of the run.
	FinishRun(ctx context.Context, projectID objectids.ProjectID, runID objectids.ObjectID, end RunEnd) error
	// SetReason records why an agent was not evaluated, or clears the reason
	// when it is "".
	SetReason(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, reason string) error
	// SettleAbandoned ends, errored with ErrorRunAbandoned, the History runs of
	// the project that started before the time and are still running, and
	// returns how many. Without it a run whose server died would hold its
	// agent's one running slot for ever.
	SettleAbandoned(ctx context.Context, projectID objectids.ProjectID, startedBefore time.Time) (int, error)
}

// NewRun is the row a run starts with.
type NewRun struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	Mode, Trigger string
	ConsentID     objectids.ObjectID
	Actor         objectids.UserID
	// Want is the most turns the run may judge (the per agent cap) and DailyCap
	// the project's ceiling for the UTC day that starts at Day.
	Want     int
	DailyCap int
	Day      time.Time
	// Min is the fewest turns that make a run (min_turns): a day with less
	// room than this left is spent (ErrDailyCap), not a run of too few turns.
	Min int
	// AfterRunID is RunRequest.AfterRunID.
	AfterRunID *objectids.ObjectID
}

// StartedRun is a run that has started: its id, and the turns it may judge.
type StartedRun struct {
	ID       objectids.ObjectID
	Reserved int
}

// Errors of StartRun.
var (
	ErrDailyCap      = errors.New("agent monitoring: the project's daily judged turn cap is spent")
	ErrRunInProgress = errors.New("agent monitoring: the agent already has a running run")
	// ErrRunTooSoon refuses a Run now within MinRunNowInterval of the agent's
	// last run of any mode, scheduled or not, history or Live.
	ErrRunTooSoon = errors.New("agent monitoring: the agent was run less than five minutes ago")
)

// ErrorAuditFailed ends a run whose read event could not be written: nothing
// is read without it.
const ErrorAuditFailed = "audit_failed"

// ErrorActorLostAccess ends a run whose actor can no longer be charged: the
// account is gone or suspended, or the person may no longer run evaluations and
// manage monitoring in the project.
const ErrorActorLostAccess = "actor_lost_access"

// RunEnd is how a run ended: counts and codes, never text.
type RunEnd struct {
	Status    string
	Outcome   string
	ErrorCode string
	Headline  *float64
	// Judged is the turns the judge answered about, scored or not. The day's
	// cap counts them.
	Judged    int
	Guardrail int
	// Reason is the closed-list reason of a run that judged nothing.
	Reason string
	// Counts are the numbers of the read, before and after each cap.
	Counts Counts
}

// Result is what Run reports to its caller: a code and figures.
type Result struct {
	// NotEvaluated is the closed-list reason when no run was made or the
	// sample was too thin, else "".
	NotEvaluated string
	// Fallback is "live" when a Hybrid agent could not use history and has a
	// Live source: the caller starts that evaluation, and FallbackReason says
	// why (A1.6).
	Fallback       string
	FallbackReason string
	RunID          objectids.ObjectID
	Status         string
	Outcome        string
	Judged         int
}

// Runner makes monitoring runs.
type Runner struct {
	// Live starts the Live run of an agent that has a Live source (a dataset
	// or the health check). Nil means none: a Hybrid agent that cannot use
	// history is Not Evaluated with no_live_source.
	Live    LiveStarter
	gate    *Gate
	auditor Auditor
	actor   ActorCheck
	store   RunStore
	judge   Judge
	scorer  *Scorer
	now     func() time.Time
}

// NewRunner returns a runner. The judge is the project's configured model
// through the model gateway, called as the run's actor.
func NewRunner(gate *Gate, store RunStore, judge Judge, auditor Auditor, actor ActorCheck) (*Runner, error) {
	if gate == nil || store == nil || judge == nil || auditor == nil || actor == nil {
		return nil, errors.New("agent monitoring: a runner needs a gate, a store, a judge, an auditor and an actor check")
	}
	return &Runner{gate: gate, auditor: auditor, actor: actor, store: store, judge: judge, scorer: NewScorer(judge), now: time.Now}, nil
}

func notEvaluated(reason string) Result { return Result{NotEvaluated: reason} }

// reasonOf maps a refusal to the closed list of Not Evaluated reasons. A refusal
// that is neither a missing consent nor a platform that is off (invalid caps,
// say) reads as the platform being off: nothing is read.
func reasonOf(err error) string {
	if code, ok := RefusalCode(err); ok {
		switch code {
		case faults.MonitoringConsentMissing:
			return ReasonConsentMissing
		case faults.MonitoringHistoryTooThin:
			return ReasonHistoryTooThin
		}
	}
	return ReasonPlatformOff
}

// refusalError is the error code of a run that a refusal stopped.
func refusalError(reason string) string {
	if reason == ReasonPlatformOff {
		return ErrorPlatformDisabled
	}
	return ErrorConsentRevoked
}

// Run makes one monitoring run. It opens the gate itself, before anything is
// read, whatever started it: the schedule, a person's start and a retry take
// the same path. It opens the gate again before each batch of turns, so a
// withdrawn consent stops the run at the next batch.
func (r *Runner) Run(ctx context.Context, req RunRequest) (Result, error) {
	if req.Mode != ModeHistory && req.Mode != ModeHybrid {
		return Result{}, fmt.Errorf("agent monitoring: mode %q has no monitoring run", req.Mode)
	}
	if req.Trigger != TriggerOnDemand && req.Trigger != TriggerScheduled {
		return Result{}, fmt.Errorf("agent monitoring: trigger %q is unknown", req.Trigger)
	}
	if len(req.Dimensions) == 0 {
		return Result{}, errors.New("agent monitoring: a run needs at least one dimension")
	}
	consent, platform, err := r.gate.Open(ctx, req.ProjectID)
	if err != nil {
		return r.notEvaluated(ctx, req, ReasonConsentMissing)
	}
	if refusal := consent.Allows(); refusal != nil {
		return r.notEvaluated(ctx, req, reasonOf(refusal))
	}
	// The person who is charged is looked at again: a run for an actor who is
	// gone, suspended or no longer allowed makes no run, reads nothing and
	// charges nobody.
	if allowed, err := r.actor(ctx, req.ProjectID, req.Actor); err != nil || !allowed {
		if err != nil {
			return Result{}, err
		}
		if err := r.store.SetReason(ctx, req.ProjectID, req.ApplicationID, ReasonActorLostAccess); err != nil {
			return Result{}, err
		}
		return notEvaluated(ReasonActorLostAccess), nil
	}
	started, err := r.store.StartRun(ctx, NewRun{
		ProjectID: req.ProjectID, ApplicationID: req.ApplicationID, VersionID: req.VersionID,
		Mode: req.Mode, Trigger: req.Trigger, ConsentID: consent.ID, Actor: req.Actor,
		Want: platform.Caps.MaxTurnsPerAgent, DailyCap: platform.Caps.MaxJudgedTurnsPerProjectPerDay,
		Day: r.now().UTC().Truncate(24 * time.Hour), Min: platform.Caps.MinTurns, AfterRunID: req.AfterRunID,
	})
	switch {
	case errors.Is(err, ErrDailyCap):
		return r.notEvaluated(ctx, req, ReasonDailyCap)
	case errors.Is(err, ErrRunInProgress):
		// Another start (another server, a second click) got there first: this
		// one makes no run, reads nothing and spends nothing.
		return Result{Status: RunRunning}, nil
	case err != nil:
		return Result{}, err
	}
	runID := started.ID
	// The read is audited before it happens: a run whose event cannot be
	// written reads nothing.
	if err := r.auditor.RunRead(ctx, RunReadEvent{
		ProjectID: req.ProjectID, RunID: runID, Actor: req.Actor, ConsentID: consent.ID, Mode: req.Mode,
	}); err != nil {
		return r.endRun(ctx, req, runID, RunEnd{Status: RunErrored, ErrorCode: ErrorAuditFailed})
	}
	// The run ends within RunTimeout, and its end is written even when the
	// caller has gone (a closed request, a shutdown).
	ctx, cancel := context.WithTimeout(ctx, RunTimeout)
	defer cancel()
	session, err := r.store.OpenReader(ctx, req.ProjectID)
	if err != nil {
		_, _ = r.endRun(ctx, req, runID, RunEnd{Status: RunErrored, ErrorCode: ErrorJudgeFailed})
		return Result{}, err
	}
	start := r.now()
	sample, err := session.Read(ctx, consent, Request{
		ApplicationID: req.ApplicationID, VersionID: req.VersionID,
		RunID: runID, Now: start, Caps: platform.Caps,
	})
	// The sample is in memory: the connection goes back to the pool before the
	// first judge call, which can take minutes. A read transaction held across
	// the judge would pin one connection per run.
	_ = session.Close(ctx)
	if err != nil {
		if code, ok := RefusalCode(err); ok {
			reason := reasonOf(&Refusal{Code: code})
			end := RunEnd{Status: RunCancelled, ErrorCode: refusalError(reason)}
			if reason == ReasonHistoryTooThin {
				// Too few turns were left after masking: the same end as too
				// few before it, with the numbers of the read.
				end = RunEnd{Status: RunFinished, Reason: reason, Counts: sample.Counts}
			}
			if _, err := r.endRun(ctx, req, runID, end); err != nil {
				return Result{}, err
			}
			return r.notEvaluated(ctx, req, reason)
		}
		_, _ = r.endRun(ctx, req, runID, RunEnd{Status: RunErrored, ErrorCode: ErrorJudgeFailed})
		return Result{}, err
	}
	if sample.Counts.Sampled < platform.Caps.MinTurns {
		if _, err := r.endRun(ctx, req, runID, RunEnd{Status: RunFinished, Reason: ReasonHistoryTooThin, Counts: sample.Counts}); err != nil {
			return Result{}, err
		}
		return r.notEvaluated(ctx, req, ReasonHistoryTooThin)
	}
	turns := sample.Turns
	if len(turns) > started.Reserved {
		turns = turns[:started.Reserved]
	}
	return r.scoreTurns(ctx, req, runID, turns, sample.Counts)
}

// scoreTurns judges the turns in batches and ends the run.
func (r *Runner) scoreTurns(ctx context.Context, req RunRequest, runID objectids.ObjectID, turns []Turn, counts Counts) (Result, error) {
	sums := make([]float64, len(req.Dimensions))
	n := make([]int, len(req.Dimensions))
	judged, guardrail := 0, 0
	// The judge call is made as the run's actor, for the watched project.
	billed := ContextWithBilling(ctx, Billing{ProjectID: req.ProjectID, Actor: req.Actor})
	end := func(status, code string) (Result, error) {
		out := RunEnd{Status: status, ErrorCode: code, Judged: judged, Guardrail: guardrail, Counts: counts}
		if status == RunFinished {
			headline, outcome := r.outcome(ctx, req, sums, n)
			out.Headline, out.Outcome = headline, outcome
		}
		fin, cancel := finishContext(ctx)
		defer cancel()
		if err := r.store.FinishRun(fin, req.ProjectID, runID, out); err != nil {
			return Result{}, err
		}
		return Result{RunID: runID, Status: status, Outcome: out.Outcome, Judged: judged}, nil
	}
	for from := 0; from < len(turns); from += BatchSize {
		// A consent withdrawn since the last batch stops the run here; nothing
		// of the next batch is judged.
		if _, _, err := r.recheck(ctx, req.ProjectID); err != nil {
			var refusal *Refusal
			if errors.As(err, &refusal) {
				return end(RunCancelled, refusalError(reasonOf(refusal)))
			}
			return end(RunErrored, ErrorConsentCheckFailed)
		}
		// The actor too, before each batch: from here on nothing is charged.
		if allowed, err := r.actor(ctx, req.ProjectID, req.Actor); err != nil || !allowed {
			if err == nil {
				err = r.store.SetReason(ctx, req.ProjectID, req.ApplicationID, ReasonActorLostAccess)
			}
			if err != nil {
				return Result{}, err
			}
			return end(RunCancelled, ErrorActorLostAccess)
		}
		to := min(from+BatchSize, len(turns))
		var results []TurnResult
		for _, turn := range turns[from:to] {
			perDimension := make([]TurnResult, 0, len(req.Dimensions))
			for i, dim := range req.Dimensions {
				result, err := r.scorer.Score(billed, dim.Dimension, turn)
				if err != nil {
					code := ErrorJudgeFailed
					if errors.Is(err, ErrBudgetExhausted) {
						code = ErrorBudgetExhausted
					}
					if len(perDimension) > 0 {
						results = append(results, mergeTurn(perDimension))
						if reachedJudge(perDimension) {
							judged++
						}
					}
					fin, cancel := finishContext(ctx)
					err := r.store.AddResults(fin, req.ProjectID, runID, results)
					cancel()
					if err != nil {
						return Result{}, err
					}
					return end(RunErrored, code)
				}
				perDimension = append(perDimension, result)
				if result.Reason == "guardrail_blocked" {
					guardrail++
				}
				if result.Status == StatusOK && result.Score != nil {
					sums[i] += *result.Score
					n[i]++
				}
			}
			merged := mergeTurn(perDimension)
			// A turn counts as judged (and against the day's cap) once the
			// judge answered about it, scored or not: an answer that does not
			// parse was paid for too.
			if reachedJudge(perDimension) {
				judged++
			}
			results = append(results, merged)
		}
		if err := r.store.AddResults(ctx, req.ProjectID, runID, results); err != nil {
			return Result{}, err
		}
	}
	return end(RunFinished, "")
}

// endRun records the end of a run that read nothing (or stopped early) and
// reports it.
func (r *Runner) endRun(ctx context.Context, req RunRequest, runID objectids.ObjectID, end RunEnd) (Result, error) {
	fin, cancel := finishContext(ctx)
	defer cancel()
	if err := r.store.FinishRun(fin, req.ProjectID, runID, end); err != nil {
		return Result{}, err
	}
	return Result{RunID: runID, Status: end.Status}, nil
}

// finishContext is a context for writing the end of a run: it keeps the values
// of ctx and ignores its cancellation.
func finishContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
}

// SettleAbandoned ends the History runs of the project that nothing finished
// (AbandonedAfter), so that their agents can run again.
func (r *Runner) SettleAbandoned(ctx context.Context, projectID objectids.ProjectID) (int, error) {
	return r.store.SettleAbandoned(ctx, projectID, r.now().Add(-AbandonedAfter))
}

func (r *Runner) recheck(ctx context.Context, projectID objectids.ProjectID) (Consent, PlatformSettings, error) {
	consent, platform, err := r.gate.Open(ctx, projectID)
	if err != nil {
		return Consent{}, platform, err
	}
	if refusal := consent.Allows(); refusal != nil {
		return Consent{}, platform, refusal
	}
	return consent, platform, nil
}

// outcome folds the per-dimension means into the headline and the status of
// A1.6: Failed when an aggregate dimension misses its target, Warning when
// every target is met and the headline fell by WarningDrop or more against the
// previous run of the same mode, Passed otherwise. No score gives no outcome.
func (r *Runner) outcome(ctx context.Context, req RunRequest, sums []float64, n []int) (*float64, string) {
	total, count := 0.0, 0
	failed := false
	for i, dim := range req.Dimensions {
		if n[i] == 0 {
			continue
		}
		mean := sums[i] / float64(n[i])
		total += mean
		count++
		if mean < dim.Target {
			failed = true
		}
	}
	if count == 0 {
		return nil, ""
	}
	headline := math.Round(total/float64(count)*100) / 100
	switch {
	case failed:
		return &headline, OutcomeFailed
	}
	previous, err := r.store.PreviousHeadline(ctx, req.ProjectID, req.ApplicationID, req.Mode)
	if err == nil && previous != nil && *previous-headline >= WarningDrop {
		return &headline, OutcomeWarning
	}
	return &headline, OutcomePassed
}

func (r *Runner) notEvaluated(ctx context.Context, req RunRequest, reason string) (Result, error) {
	if req.Mode == ModeHybrid {
		started, err := r.StartLive(ctx, req, reason)
		if err != nil {
			return Result{}, err
		}
		if started {
			if err := r.store.SetReason(ctx, req.ProjectID, req.ApplicationID, ""); err != nil {
				return Result{}, err
			}
			return Result{Fallback: "live", FallbackReason: reason}, nil
		}
		reason = ReasonNoLiveSource
	}
	if err := r.store.SetReason(ctx, req.ProjectID, req.ApplicationID, reason); err != nil {
		return Result{}, err
	}
	return notEvaluated(reason), nil
}

// StartLive starts the Live run of the agent, or reports that it has no Live
// source. It reads no chat.
func (r *Runner) StartLive(ctx context.Context, req RunRequest, reason string) (bool, error) {
	if r.Live == nil {
		return false, nil
	}
	return r.Live.StartLive(ctx, req, reason)
}

// Billing names who a judge call is charged to: the watched project, called as
// the actor of the run (A1.8). The gateway adapter of the Judge reads it from
// the context, so the call counts against that project's budget and shows in
// its request log.
type Billing struct {
	ProjectID objectids.ProjectID
	Actor     objectids.UserID
}

type billingKey struct{}

// ContextWithBilling returns a context that carries the billing target.
func ContextWithBilling(ctx context.Context, b Billing) context.Context {
	return context.WithValue(ctx, billingKey{}, b)
}

// BillingFrom returns the billing target of a judge call. A call without one
// is refused by the adapter: nothing is judged on no one's account.
func BillingFrom(ctx context.Context) (Billing, bool) {
	b, ok := ctx.Value(billingKey{}).(Billing)
	return b, ok && b.ProjectID.Valid() && b.Actor.Valid()
}

// reachedJudge is true when the judge answered about the turn on any dimension.
func reachedJudge(results []TurnResult) bool {
	for _, result := range results {
		if result.Status == StatusOK || result.Status == StatusError {
			return true
		}
	}
	return false
}

// mergeTurn folds the results of one turn on every dimension into one result:
// status ok when any dimension scored, the score the mean of the scored ones,
// the rationale of the first scored dimension.
func mergeTurn(results []TurnResult) TurnResult {
	merged := results[0]
	merged.DimensionScores = map[string]float64{}
	merged.Rationale = ""
	sum, count := 0.0, 0
	for _, result := range results {
		if result.Status != StatusOK || result.Score == nil {
			continue
		}
		for k, v := range result.DimensionScores {
			merged.DimensionScores[k] = v
		}
		if count == 0 {
			merged.Rationale = result.Rationale
		}
		sum += *result.Score
		count++
	}
	if count == 0 {
		merged.Status, merged.Reason, merged.Score = results[0].Status, results[0].Reason, nil
		for _, result := range results {
			if result.Status == StatusError {
				merged.Status, merged.Reason = result.Status, result.Reason
			}
		}
		return merged
	}
	mean := sum / float64(count)
	merged.Status, merged.Reason, merged.Score = StatusOK, "", &mean
	return merged
}

// MinRunNowInterval is the fewest time between a run of an agent and a Run now
// of it. The database enforces it under the project lock, with its own clock, so
// two servers agree.
const MinRunNowInterval = 5 * time.Minute
