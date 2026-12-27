// Package response is the response engine of the security signal rules
// (ADR-0058 decision 5, stories E5.14a #2416 and E5.14b #2676): the
// automatic and manual responses that restrict a person.
//
//   - throttle_user writes a rate_limit governance entry scoped to the
//     person (ADR-0041 decision 4, {"scope":{"user_ids":[id]},
//     "rate_limit":{"requests_per_min":N}}), which the LLM gateway applies
//     within its 30-second reload. The end deletes the entry: a reversible
//     response is undone, not raised.
//   - require_approval makes every sensitive tool call of the person's runs
//     need an approval: the approval policy of a run admitted while the
//     response is active (workerapprovalpolicy) names write, delete,
//     external_send, payment and code_execution besides the tier's own.
//
// The engine is a poller over COMMITTED derived.* ledger rows, as the
// notification dispatcher is: nothing runs inside the transaction that
// stored the signal, so a response never slows or fails the signal or the
// action the signal describes. A pass, under a transaction advisory lock (one
// replica at a time):
//
//  1. reads the derived rows it has not evaluated (a cursor and an overlap)
//     and, for a rule that binds a kind (the rules table's `responses`
//     column, off by default), starts it when every guard passes:
//     the actor is the group's person as subject, never `affected`; the
//     rule's threshold is met by origin:server contributors alone, recounted
//     from the stored contributors and never taken from a flag; and the
//     person resolves (not erased, not erasure-pending);
//  2. sweeps: ends every response past its expires_at (ended_at is the
//     expires_at, not the sweep's clock) and every rule response whose rule
//     no longer binds the kind. A failed end is counted and retried by the
//     next sweep; a gauge shows the responses overdue.
//
// Every start and end is a resource.user_restricted signal (taxonomy 1.20.0)
// under a savepoint and a ai.elitea.security.v1.user.restriction audit event
// in the change's transaction. The signal is routed by the notification
// routes like any other signal.
package response

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// The kinds, causes and ends of a response (the CHECKs of shared 0379).
const (
	KindThrottleUser    = rules.ResponseThrottleUser
	KindRequireApproval = rules.ResponseRequireApproval

	CauseRule   = "rule"
	CauseManual = "manual"

	EndedByExpiry   = "expiry"
	EndedByOperator = "operator"
	EndedByRule     = "rule"
	EndedByErasure  = "erasure"
)

// The outcomes of the evaluation of one derived signal (shared 0379
// security_signal_response_evaluations.outcome).
const (
	OutcomeNoBinding     = "no_binding"
	OutcomeNotifyOnly    = "notify_only"
	OutcomeStale         = "stale"
	OutcomeNoSubject     = "no_subject"
	OutcomeAffected      = "affected"
	OutcomeClientOrigin  = "client_origin"
	OutcomeUnverifiable  = "unverifiable"
	OutcomeStarted       = "started"
	OutcomeAlreadyActive = "already_active"
	OutcomeFailed        = "failed"
)

// Errors of the manual start and the early end.
var (
	// ErrAffected refuses a response against the person a signal names as
	// affected (the person an injection reached), never its author.
	ErrAffected = errors.New("the security signal names the person as affected, not as the subject")
	// ErrNoSubject refuses a signal that names no person, or a person who
	// was erased or is pending erasure.
	ErrNoSubject = errors.New("the security signal names no person a response can restrict")
	// ErrSignalNotFound is a signal the ledger does not hold.
	ErrSignalNotFound = errors.New("security signal not found")
	// ErrAlreadyActive is a response of the kind already active for the
	// person.
	ErrAlreadyActive = errors.New("a response of this kind is already active for the person")
	// ErrAlreadyStarted is a manual response the same operator already
	// started from the same signal and that is still active: a retry of a
	// start whose review was not stored. It is wrapped with the response
	// (AlreadyStartedError).
	ErrAlreadyStarted = errors.New("the operator already started this response from the signal")
	// ErrNotFound is a response that does not exist.
	ErrNotFound = errors.New("security signal response not found")
	// ErrEnded is a response that already ended: an early end happens once.
	ErrEnded = errors.New("the security signal response already ended")
	// ErrUnavailable is a response that cannot apply on this database (no
	// gateway governance table for a throttle).
	ErrUnavailable = errors.New("the security signal response is not available")
	// ErrInvalid is a manual request outside the bounds.
	ErrInvalid = errors.New("the security signal response request is invalid")
)

// Response is one stored response.
type Response struct {
	ID             objectids.ObjectID
	Kind           string
	TargetUserID   objectids.UserID
	Cause          string
	RuleID         string
	CauseEventID   string
	CauseProjectID objectids.ProjectID
	RequestsPerMin int64
	StartedAt      time.Time
	ExpiresAt      time.Time
	EndedAt        *time.Time
	EndedBy        string
	GovernanceID   string
	EndFailures    int
	// TargetSubject is the person's subject surrogate, as the list names
	// them; End fills it, empty once the account is erased.
	TargetSubject string
}

// Active is true while the response has not ended.
func (r Response) Active() bool { return r.EndedAt == nil }

// ManualStart is an operator's throttle from a signal (POST
// /api/v2/console/security_signals/{signal_id}/actions/throttle_user).
type ManualStart struct {
	// SignalEventID is the signal the operator acted on.
	SignalEventID string
	Kind          string
	OperatorID    objectids.UserID
	// Binding carries the optional bounds; out of bounds is ErrInvalid.
	Binding rules.ResponseBinding
}

// AlreadyStartedError carries the active response of ErrAlreadyStarted.
type AlreadyStartedError struct {
	Existing Response
}

func (e *AlreadyStartedError) Error() string { return ErrAlreadyStarted.Error() }

// Unwrap makes errors.Is(err, ErrAlreadyStarted) true.
func (e *AlreadyStartedError) Unwrap() error { return ErrAlreadyStarted }
