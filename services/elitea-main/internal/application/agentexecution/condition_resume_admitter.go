package agentexecution

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"time"

	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

// Condition wake admission bounds: the fan-out wake's (§8.1).
const (
	ConditionWakeSweepBatch     = FanoutWakeSweepBatch
	ConditionWakeSweepInterval  = FanoutWakeSweepInterval
	ConditionWakeAdmissionLease = FanoutWakeAdmissionLease
	ConditionWakeMaxAttempts    = FanoutWakeMaxAttempts
)

// ConditionWakeTarget is one claimed condition_resume wake with what its
// admission needs. Every field comes from the wake, wait, card and parked
// job rows; nothing from a browser.
type ConditionWakeTarget struct {
	ProjectID         objectids.ProjectID
	ActorUserID       objectids.UserID
	ConversationUUID  string
	ResponseMessageID string
	InterruptID       string
	ToolCallID        string
	// Result is the tool result the paused wait_for_ci call is answered with.
	Result        string
	Turn          ConditionResumeTurn
	TriggerOrigin executiondomain.TriggerOrigin
	// Chain is the parked run's chain link, nil when the run has no chain.
	Chain *unattended.Chain
}

// ConditionWakeStore claims QUEUED condition_resume wakes and records the
// ones that can never run.
type ConditionWakeStore interface {
	// ClaimConditionWakes claims at most limit QUEUED condition wakes (FOR
	// UPDATE SKIP LOCKED, a lease on the database clock); a row whose actor
	// lost access or whose attempts are exhausted ends FAILED there.
	ClaimConditionWakes(ctx context.Context, limit int, lease time.Duration, maxAttempts int) ([]ConditionWakeTarget, error)
	// FailConditionWake ends the wake FAILED and the wait with endReason
	// (CANCELLED for suspended or a chain limit, FAILED otherwise); the
	// card is closed and the response ends readably. Nothing resumes.
	FailConditionWake(ctx context.Context, target ConditionWakeTarget, endReason string) error
	// DeferConditionWake keeps a transiently refused wake QUEUED and gives
	// its attempt back.
	DeferConditionWake(ctx context.Context, target ConditionWakeTarget) error
}

// ConditionResumeContinuer is the HITL continuation path (continue.go).
type ConditionResumeContinuer interface {
	ContinueCurrentAgent(ctx context.Context, request CurrentContinuationRequest) (CurrentApplicationStartOutcome, error)
}

// ConditionChainEnder ends a chain whose condition resume a limit refused
// (unattendedchain's Chains: limit_reached with its run_finished row).
type ConditionChainEnder interface {
	EndRefusedChain(ctx context.Context, root string, refusal *unattended.ChainLimitError) error
	EndChain(ctx context.Context, root, state, limit string) (bool, error)
}

// ConditionResumeAdmitter turns a QUEUED condition_resume wake into exactly
// one continuation (ADR-0045 Amendment 1, A1.1), the way the fan-out wake
// admitter does: a kick after the decision commits, and a periodic sweep.
// The admission transaction moves the wake QUEUED → ADMITTED and the wait
// DECIDED → RESUMED with the job, behind the idempotency key
// continue-condition/{response}/{wait_id}. It rechecks the suspension gate
// in that transaction (the hard guarantee of A1.6) and the actor.
type ConditionResumeAdmitter struct {
	store     ConditionWakeStore
	continuer ConditionResumeContinuer
	chains    ConditionChainEnder
	logger    *slog.Logger
	interval  time.Duration
	kick      chan struct{}
	resumed   func(ctx context.Context, target ConditionWakeTarget)
}

// NewConditionResumeAdmitter builds the admitter. chains may be nil (no
// unattended chains in this process).
func NewConditionResumeAdmitter(store ConditionWakeStore, continuer ConditionResumeContinuer, chains ConditionChainEnder,
	logger *slog.Logger) (*ConditionResumeAdmitter, error) {
	if store == nil || continuer == nil || logger == nil {
		return nil, errors.New("condition resume admitter dependencies are required")
	}
	return &ConditionResumeAdmitter{store: store, continuer: continuer, chains: chains, logger: logger,
		interval: ConditionWakeSweepInterval, kick: make(chan struct{}, 1)}, nil
}

// OnResumed installs an after-admission observer (metrics). Call it during
// composition.
func (a *ConditionResumeAdmitter) OnResumed(observer func(ctx context.Context, target ConditionWakeTarget)) {
	if a != nil {
		a.resumed = observer
	}
}

// Kick asks for a pass now. It never blocks.
func (a *ConditionResumeAdmitter) Kick() {
	if a == nil {
		return
	}
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

// Run serves kicks and the periodic sweep until ctx ends.
func (a *ConditionResumeAdmitter) Run(ctx context.Context) error {
	if a == nil || ctx == nil {
		return errors.New("condition resume admitter is not configured")
	}
	ticker := time.NewTicker(a.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-a.kick:
		case <-ticker.C:
		}
		if _, err := a.Sweep(ctx); err != nil && ctx.Err() == nil {
			a.logger.Error("condition resume admission pass failed", "reason", "unavailable")
		}
	}
}

// Sweep runs one bounded pass and reports how many jobs it created.
func (a *ConditionResumeAdmitter) Sweep(ctx context.Context) (int, error) {
	targets, err := a.store.ClaimConditionWakes(ctx, ConditionWakeSweepBatch, ConditionWakeAdmissionLease,
		ConditionWakeMaxAttempts)
	if err != nil {
		return 0, err
	}
	created := 0
	for _, target := range targets {
		if ctx.Err() != nil {
			return created, ctx.Err()
		}
		outcome, err := a.admit(ctx, target)
		var limit *unattended.ChainLimitError
		switch {
		case err == nil:
			if outcome.Created {
				created++
			}
			if a.resumed != nil {
				a.resumed(ctx, target)
			}
		case errors.Is(err, ErrFanoutWakeNotQueued):
			// Admitted elsewhere, or closed by stop, regenerate or a new turn.
		case errors.Is(err, safety.ErrExecutionSuspended):
			// A1.6: even a decided wait whose wake is queued never resumes
			// under a suspension, nor after it is lifted.
			a.fail(ctx, target, externalwait.EndSuspended)
		case errors.As(err, &limit):
			a.fail(ctx, target, externalwait.EndChainDeadline)
			a.endChain(ctx, target, limit)
		case errors.Is(err, unattended.ErrChainEnded):
			a.fail(ctx, target, externalwait.EndChainDeadline)
		case errors.Is(err, ErrFanoutWakeActorNotAllowed):
			a.fail(ctx, target, externalwait.EndActorNotAllowed)
		case errors.Is(err, ErrCurrentAgentHITLAlreadyResolved), errors.Is(err, ErrFanoutWakeTargetGone):
			a.fail(ctx, target, externalwait.EndNotParked)
		case governedRefusal(err), errors.Is(err, ErrInvalidAgentAdmission), errors.Is(err, executionapp.ErrInvalidAdmission),
			errors.Is(err, executionapp.ErrIdempotencyConflict), errors.Is(err, ErrInvalidCurrentAgentStart),
			errors.Is(err, ErrUnsupportedCurrentAgentStart), admissionRefusal(err):
			a.fail(ctx, target, externalwait.EndAdmissionRefused)
		case errors.Is(err, executionapp.ErrAdmissionCapacityExhausted):
			if deferErr := a.store.DeferConditionWake(ctx, target); deferErr != nil && ctx.Err() == nil {
				a.logger.Warn("condition wake deferral was not recorded", "reason", "unavailable")
			}
		default:
			if ctx.Err() != nil {
				return created, ctx.Err()
			}
			// Stays QUEUED and keeps its attempt; exhaustion ends it typed.
			a.logger.Warn("condition wake admission deferred", "reason", "admission_unavailable")
		}
	}
	return created, nil
}

func (a *ConditionResumeAdmitter) admit(ctx context.Context, target ConditionWakeTarget) (CurrentApplicationStartOutcome, error) {
	if err := target.Turn.Validate(); err != nil {
		return CurrentApplicationStartOutcome{}, ErrInvalidCurrentAgentStart
	}
	request := CurrentContinuationRequest{
		ProjectID: target.ProjectID, ActorUserID: target.ActorUserID,
		ConversationUUID: target.ConversationUUID, ResponseMessageID: target.ResponseMessageID,
		Kind:          CurrentContinuationHITL,
		HITLDecisions: []CurrentHITLDecision{{InterruptID: target.InterruptID, ToolCallID: target.ToolCallID, Action: ConditionResumeAction, Value: target.Result}},
		TriggerOrigin: target.TriggerOrigin, ConditionResume: target.Turn.Clone(),
	}
	if !request.TriggerOrigin.Valid() {
		request.TriggerOrigin = executiondomain.TriggerOriginManual
	}
	if target.Chain != nil {
		request.UnattendedContinuation = &UnattendedContinuation{Chain: *target.Chain, Kind: unattended.LinkConditionResume}
	}
	return a.continuer.ContinueCurrentAgent(ctx, request)
}

func (a *ConditionResumeAdmitter) fail(ctx context.Context, target ConditionWakeTarget, reason string) {
	if err := a.store.FailConditionWake(ctx, target, reason); err != nil && ctx.Err() == nil {
		a.logger.Warn("condition wake failure was not recorded", "reason", "unavailable", "end_reason", reason)
		return
	}
	// Fixed codes only: never the response, the result or the actor.
	a.logger.Info("condition wake ended without a continuation", "end_reason", reason,
		"code", externalwait.FaultCode(reason))
}

func (a *ConditionResumeAdmitter) endChain(ctx context.Context, target ConditionWakeTarget, limit *unattended.ChainLimitError) {
	if a.chains == nil || target.Chain == nil {
		return
	}
	if err := a.chains.EndRefusedChain(ctx, target.Chain.RootExecutionID, limit); err != nil && ctx.Err() == nil {
		a.logger.Warn("condition wake: the chain end was not recorded", "reason", "unavailable")
	}
}
