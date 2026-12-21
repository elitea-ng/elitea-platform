package evaluation

import (
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
)

// How a case that did not produce an answer is told apart, and worded.
//
// A case can end for three different reasons that all store a `error` result
// with no score, and the scorecard used to read all of them as "the agent turn
// failed ... and the run was cancelled" (issue 4165):
//
//   - the case ENDED AT ITS LIMIT (time, steps, tokens or cost per case):
//     nothing failed, the limit the person set was reached, only that case was
//     cut off, and the run goes on and finishes. verdict.limit says which.
//   - the project's BUDGET refused the model call (issue 4160): every later
//     call is refused too, so the run stops with the budget as its reason.
//     verdict.limit is `budget`.
//   - the agent turn FAILED: anything else.

// Verdict values of verdict.limit on a case that did not run to an answer.
const (
	// CaseEndedAtTime, CaseEndedAtSteps and CaseEndedAtUsage are the limit a
	// case ended at: Time per case, Steps per case, and the case's token or cost
	// limit.
	CaseEndedAtTime  = "time"
	CaseEndedAtSteps = "steps"
	CaseEndedAtUsage = "usage"
	// CaseRefusedByBudget is a model call the gateway refused for a budget that
	// is used up: every later call is refused too, so the run stops.
	CaseRefusedByBudget = "budget"
	// CaseRefusedByEstimate is one call the gateway refused because its
	// estimated cost did not fit the remaining budget; a cheaper call may
	// still succeed, so the run goes on.
	CaseRefusedByEstimate = "budget_estimate"
)

// caseLimitEnd is the error of a case that ended at one of its limits. It keeps
// the typed cause (context.DeadlineExceeded, ErrStepLimit) so every errors.Is
// reader still works, and carries wording that says only that the case ended.
type caseLimitEnd struct {
	limit   string
	message string
	cause   error
}

func (e *caseLimitEnd) Error() string { return e.message }
func (e *caseLimitEnd) Unwrap() error { return e.cause }

func endedAtTime(limit fmt.Stringer) error {
	return &caseLimitEnd{
		limit:   CaseEndedAtTime,
		message: fmt.Sprintf("the case ended at its time limit (%s): the agent did not finish within it", limit),
		cause:   errCaseTimeLimit,
	}
}

func endedAtSteps(steps int) error {
	return &caseLimitEnd{
		limit:   CaseEndedAtSteps,
		message: fmt.Sprintf("the case ended at its step limit (%d steps): the agent did not finish within it", steps),
		cause:   ErrStepLimit,
	}
}

func endedAtUsage(reason string) error {
	return &caseLimitEnd{limit: CaseEndedAtUsage, message: "the case ended at its limit: " + reason, cause: errors.New(reason)}
}

// caseLimitOf answers the limit a case error ended at, or "".
func caseLimitOf(err error) (string, string) {
	var end *caseLimitEnd
	if errors.As(err, &end) {
		return end.limit, end.message
	}
	return "", ""
}

// isBudgetRefusal reads the typed signal only: the gateway's 402.
func isBudgetRefusal(err error) bool {
	var gateway *predict.GatewayStatusError
	return errors.As(err, &gateway) && gateway.BudgetRefused()
}

// MemberBudgetExhaustedMessage is the reason when the caller's own cap in the
// project is used up, which the project budget message would misname.
const MemberBudgetExhaustedMessage = "your budget in this project is used up, so every model call of this run is refused until it resets or an administrator raises it"

// EstimateRefusedMessage is the reason for one call refused on its estimate.
const EstimateRefusedMessage = "the estimated cost of this call does not fit the remaining project budget"

// failedCaseVerdict is the verdict of a case whose model call or agent run
// ended without an answer, with the limit it ended at when it was one.
func failedCaseVerdict(err error) map[string]any {
	if limit, message := caseLimitOf(err); limit != "" {
		suffix := "; the case was not scored, and the run went on"
		if limit == CaseEndedAtUsage {
			// A case or RUN limit: with Stop the run ends at the next case, so
			// the verdict does not say the run went on.
			suffix = "; the case was not scored"
		}
		return map[string]any{"error": message + suffix, "limit": limit}
	}
	var gateway *predict.GatewayStatusError
	if errors.As(err, &gateway) && gateway.BudgetRefused() {
		switch {
		case gateway.EstimateOnly:
			return map[string]any{"error": EstimateRefusedMessage + "; the case was not scored", "limit": CaseRefusedByEstimate}
		case gateway.MemberBudget():
			return map[string]any{"error": MemberBudgetExhaustedMessage, "limit": CaseRefusedByBudget}
		}
		return map[string]any{"error": BudgetExhaustedMessage, "limit": CaseRefusedByBudget}
	}
	return nil
}
