package conditionwait

// The two things a person may do to a waiting run besides stopping it (ADR-0045
// Amendment 1, A1.8, owner decision 2026-12-18):
//
//   - Check now polls GitHub at once for the wait's target. It does not decide
//     anything by itself: when CI is done the poll resumes the run exactly as
//     the scheduled poll would, and when it is not the run keeps waiting and
//     the next scheduled poll counts from now.
//   - Continue now resumes the run before CI finishes. The result the model
//     reads carries the checks' state as last seen, pending checks marked
//     pending, with status resumed_early and resumed_by person.
//
// Neither is a new authority. Check now polls through the wait's own
// credential decision (the same toolkit, the same actor) and Continue now goes
// through the same decision, wake and resume admission as an automatic resume,
// so the suspension gate, the actor recheck and the governed profile all
// apply.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

var (
	// ErrNotAllowed: the caller may not act on this response's waits.
	ErrNotAllowed = errors.New("external wait: not allowed")
	// ErrWaitNotFound: the response has no such wait.
	ErrWaitNotFound = errors.New("external wait: not found")
	// ErrWaitNotOpen: the wait is decided, resumed or closed (a stop, a
	// suspension, a timeout): nothing to check or continue.
	ErrWaitNotOpen = errors.New("external wait: not open")
)

// TooSoonError is a second Check now inside the minute.
type TooSoonError struct{ RetryAfter time.Duration }

func (e *TooSoonError) Error() string { return "external wait: checked too recently" }

// Selector names a response and the person who acts on its waits.
type Selector struct {
	ProjectID         objectids.ProjectID
	ActorUserID       objectids.UserID
	ResponseMessageID string
}

// WaitDetail is one wait as the card and the actions read it.
type WaitDetail struct {
	WaitID           string
	ProjectID        objectids.ProjectID
	ApplicationID    objectids.ApplicationID
	ActorUserID      objectids.UserID
	ConversationUUID string
	ResponseID       string
	State            string
	// InterruptKey and ToolCallID name the wait's card; AgentPath is the
	// names of the agents above a nested wait, root first (empty for a root
	// wait).
	InterruptKey string
	ToolCallID   string
	AgentPath    []string
	// Armed is true once the parked run settled and the card is raised.
	Armed          bool
	Governed       bool
	ToolkitID      objectids.ToolkitID
	Spec           externalwait.Spec
	CreatedAt      time.Time
	WaitUntil      time.Time
	TimeoutLowered bool
	Host           string
	SHA            string
	LastState      *externalwait.Snapshot
	LastCheckedAt  time.Time
	Summary        []byte
	// ResumedBy and ResumedByUserID say who decided a decided wait.
	ResumedBy       externalwait.ResumedBy
	ResumedByUserID objectids.UserID
	// CanContinue is true for the people who may answer the run's cards.
	CanContinue bool
}

// ActionStore is the durable side of the two actions
// (repos.ExternalWaitRepository). It is a separate interface so the poller's
// Store stays as it is.
type ActionStore interface {
	// ListWaits lists the open waits of a response for a user participant of
	// its conversation. ErrNotAllowed for anyone else.
	ListWaits(ctx context.Context, selector Selector) ([]WaitDetail, error)
	// AuthorizeWait reads one wait of the response for the caller:
	// ErrNotAllowed unless the caller is a user participant (author false) or
	// the conversation's or the question's author and a participant (author
	// true); ErrWaitNotFound when the response has no such wait.
	AuthorizeWait(ctx context.Context, selector Selector, waitID string, author bool) (WaitDetail, error)
	// RequestCheck takes the per-minute compare-and-set of Check now, moves
	// the target's next poll to now and writes run.external_wait.check_requested
	// in one transaction. A non-zero duration means the wait was checked less
	// than interval ago: that is the time left.
	RequestCheck(ctx context.Context, selector Selector, waitID string, interval time.Duration) (time.Duration, error)
	// ClaimTargetForWait claims the wait's target for one poll now. False when
	// another pass holds it (it polls the target soon anyway) or the wait has
	// no armed target.
	ClaimTargetForWait(ctx context.Context, waitID string, now time.Time, lease time.Duration) (Target, bool, error)
	// ReadWait re-reads a wait without authorization.
	ReadWait(ctx context.Context, waitID string) (WaitDetail, bool, error)
}

// CheckResult answers Check now.
type CheckResult struct {
	WaitID string
	// Decided is true when the poll found the condition decided and the run
	// resumes.
	Decided       bool
	LastCheckedAt time.Time
	Progress      *externalwait.Progress
}

// ContinueResult answers Continue now.
type ContinueResult struct {
	WaitID string
	// Replay is true for a repeated click: the first one decided the wait.
	Replay bool
}

// Waits lists the open waits of a response for the card.
func (s *Service) Waits(ctx context.Context, selector Selector) ([]WaitDetail, error) {
	if s.actions == nil {
		return nil, errors.New("external wait actions are not composed")
	}
	return s.actions.ListWaits(ctx, selector)
}

// checkNowTimeout bounds one Check now poll and its write.
const checkNowTimeout = 45 * time.Second

// CheckNow polls the wait's target at once (A1.8). The caller is a user
// participant of the conversation; the route has checked the permission.
func (s *Service) CheckNow(ctx context.Context, selector Selector, waitID string) (CheckResult, error) {
	if s.actions == nil {
		return CheckResult{}, errors.New("external wait actions are not composed")
	}
	detail, err := s.actions.AuthorizeWait(ctx, selector, waitID, false)
	if err != nil {
		return CheckResult{}, err
	}
	if detail.State != string(externalwait.StateWaiting) || !detail.Armed {
		return CheckResult{}, ErrWaitNotOpen
	}
	left, err := s.actions.RequestCheck(ctx, selector, waitID, externalwait.CheckNowInterval)
	if err != nil {
		return CheckResult{}, err
	}
	if left > 0 {
		return CheckResult{}, &TooSoonError{RetryAfter: left}
	}
	// The minute is spent: the poll and its write must not die with a closed
	// tab, which would leave the target's lease held and the person refused.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkNowTimeout)
	defer cancel()
	now := s.now()
	target, claimed, err := s.actions.ClaimTargetForWait(ctx, waitID, now, TargetLease)
	if err != nil {
		return CheckResult{}, err
	}
	if claimed {
		// A manual poll is not charged to the credential's share and skips its
		// 20% reserve, but a block (a rate limit) still holds it.
		target.Manual = true
		decided, _, _, pollErr := s.pollTarget(ctx, target)
		if decided > 0 && s.resumes != nil {
			s.resumes.Kick()
		}
		if pollErr != nil {
			s.logger.WarnContext(ctx, "external wait check now failed", "reason", "unavailable")
		}
	}
	// The answer is what the wait is now, not what this call believes.
	after, found, err := s.actions.ReadWait(ctx, waitID)
	if err != nil {
		return CheckResult{}, err
	}
	if !found {
		return CheckResult{}, ErrWaitNotOpen
	}
	result := CheckResult{WaitID: waitID, Decided: after.State != string(externalwait.StateWaiting),
		LastCheckedAt: after.LastCheckedAt}
	if progress, ok := externalwait.ProgressFromSummary(after.Summary); ok {
		result.Progress = &progress
	}
	return result, nil
}

// ContinueNow resumes the run before CI finishes (A1.8). The caller is one of
// the people who may answer the run's cards; the route has checked the
// permission. A second click is a replay: one decision, one job.
func (s *Service) ContinueNow(ctx context.Context, selector Selector, waitID string) (ContinueResult, error) {
	if s.actions == nil {
		return ContinueResult{}, errors.New("external wait actions are not composed")
	}
	detail, err := s.actions.AuthorizeWait(ctx, selector, waitID, true)
	if err != nil {
		return ContinueResult{}, err
	}
	if replayOf(detail, selector) {
		return ContinueResult{WaitID: waitID, Replay: true}, nil
	}
	if detail.State != string(externalwait.StateWaiting) || !detail.Armed {
		return ContinueResult{}, ErrWaitNotOpen
	}
	// A1.6: a covered wait ends for good; it never resumes, not even by hand.
	if s.covered(ctx, TargetWait{ProjectID: detail.ProjectID, ApplicationID: detail.ApplicationID}) {
		if err := s.store.Cancel(ctx, waitID, externalwait.EndSuspended); err != nil {
			return ContinueResult{}, err
		}
		return ContinueResult{}, ErrWaitNotOpen
	}
	now := s.now()
	var eval *externalwait.Evaluation
	if detail.LastState != nil {
		evaluated := externalwait.Evaluate(*detail.LastState, detail.Spec.WatchedNames())
		eval = &evaluated
	}
	loweredTo := 0
	if detail.TimeoutLowered {
		loweredTo = int(detail.WaitUntil.Sub(detail.CreatedAt).Round(time.Minute) / time.Minute)
	}
	result := externalwait.BuildResult(externalwait.ResultInput{
		Status: externalwait.StatusResumedEarly, Repository: detail.Spec.Repository, PRNumber: detail.Spec.PRNumber,
		Ref: detail.Spec.Ref, SHA: detail.SHA, Evaluation: eval, LinkHost: externalwait.WebHost(detail.Host),
		TimeoutLoweredTo: loweredTo, ResumedByPerson: true, AdmittedAt: detail.CreatedAt,
		LastCheckedAt: detail.LastCheckedAt, Now: now,
	})
	decided, err := s.store.Decide(ctx, Decision{WaitID: waitID, Result: result, Status: externalwait.StatusResumedEarly,
		ResumedBy: externalwait.ResumedByPerson, PersonID: selector.ActorUserID, Summary: summary(eval)})
	if err != nil {
		return ContinueResult{}, err
	}
	if decided {
		s.metrics.decided(ctx, externalwait.StatusResumedEarly)
		if s.resumes != nil {
			s.resumes.Kick()
		}
		return ContinueResult{WaitID: waitID}, nil
	}
	// Lost a race: a second click of this person is a replay, anything else
	// (a poll, a stop, a timeout) decided first.
	after, found, err := s.actions.ReadWait(ctx, waitID)
	if err != nil {
		return ContinueResult{}, err
	}
	if found && replayOf(after, selector) {
		return ContinueResult{WaitID: waitID, Replay: true}, nil
	}
	return ContinueResult{}, ErrWaitNotOpen
}

// replayOf: the wait was already decided by this very person's Continue now.
func replayOf(detail WaitDetail, selector Selector) bool {
	return (detail.State == string(externalwait.StateDecided) || detail.State == string(externalwait.StateResumed)) &&
		detail.ResumedBy == externalwait.ResumedByPerson && detail.ResumedByUserID == selector.ActorUserID
}
