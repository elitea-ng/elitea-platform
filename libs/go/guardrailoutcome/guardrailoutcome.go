// Package guardrailoutcome is the one vocabulary of LLM gateway guardrail
// verdicts (ADR-0043 decision 1, ADR-0058 decision 1, issue 2487): the
// detector actions, the verdict outcomes, the named subsets that readers
// count, the fail modes with the rule for a row that names none, and the
// mapping of an outcome to the security signal disposition.
//
// Every place that writes or reads a verdict uses these values: the gateway
// writer (elitea-llm-gateway internal/guardrail), the chat notices, the agent
// scorecard and the evaluation figures of elitea-main, and the security
// signal registry (internal/securitysignal takes its dispositions from
// here). The SQL CHECKs on gateway.guardrail_verdicts are compared with this
// package by a database test in elitea-main and by
// scripts/ci/check-guardrail-outcomes.mjs, which also compares the OpenAPI
// enums and the audit schema's disposition enum. A string literal of an
// outcome outside this package fails the guard test of elitea-main.
//
// The package has no dependencies, so the gateway module, which is outside
// go.work, imports it through a replace directive.
package guardrailoutcome

import "slices"

// The actions a guardrail detector can take.
const (
	ActionBlock = "block"
	ActionMask  = "mask"
	ActionFlag  = "flag"
	ActionWarn  = "warn"
)

// The outcomes of one detector on one request.
const (
	// Pass: the detector found nothing.
	Pass = "pass"
	// Flagged: a flag detector found something; the request went on and the
	// verdict is an audit record.
	Flagged = "flagged"
	// Warned: a warn detector found something; the request went on and the
	// person who sent the message is told.
	Warned = "warned"
	// Masked: the findings were replaced before the request went on.
	Masked = "masked"
	// Blocked: the request was refused.
	Blocked = "blocked"
	// ErrorOpen: the detector failed under fail mode open; the request went
	// on uninspected by it.
	ErrorOpen = "error_open"
	// ErrorClosed: the detector failed under fail mode closed; the request
	// was refused.
	ErrorClosed = "error_closed"
)

// The fail modes of a guardrail row.
const (
	FailOpen   = "open"
	FailClosed = "closed"
)

// The dispositions of a security signal (ADR-0058 decision 1,
// `signal.disposition`): what the control did. The registry of
// elitea-main internal/securitysignal takes its Disposition values from
// these constants.
const (
	DispositionBlocked          = "blocked"
	DispositionMasked           = "masked"
	DispositionFlagged          = "flagged"
	DispositionWarned           = "warned"
	DispositionApprovalRequired = "approval_required"
	DispositionRejected         = "rejected"
	DispositionThrottled        = "throttled"
	DispositionSuspended        = "suspended"
	DispositionErrorOpen        = "error_open"
	DispositionErrorClosed      = "error_closed"
	DispositionObserved         = "observed"
)

// Actions answers every action, in the order of the SQL CHECK.
func Actions() []string {
	return []string{ActionBlock, ActionMask, ActionFlag, ActionWarn}
}

// Outcomes answers every outcome, in the order of the SQL CHECK.
func Outcomes() []string {
	return []string{Pass, Flagged, Warned, Masked, Blocked, ErrorOpen, ErrorClosed}
}

// Dispositions answers every security signal disposition of ADR-0058, in the
// order of the ADR.
func Dispositions() []string {
	return []string{
		DispositionBlocked, DispositionMasked, DispositionFlagged, DispositionWarned,
		DispositionApprovalRequired, DispositionRejected, DispositionThrottled,
		DispositionSuspended, DispositionErrorOpen, DispositionErrorClosed, DispositionObserved,
	}
}

// NoticeOutcomes are the outcomes a chat notice reports to the person who
// sent the message: the request was refused, part of it was masked, a warn
// detector fired, or a fail-closed detector failed. A pass, a flag (an audit
// record by definition) and a failure under fail mode open (it changed
// nothing) say nothing to the person.
func NoticeOutcomes() []string {
	return []string{Blocked, Masked, Warned, ErrorClosed}
}

// HitOutcomes are the outcomes the agent scorecard counts as guardrail hits
// and the evaluation figures count as guardrail events: every outcome where a
// detector acted on the request or stopped it. A pass and a failure under
// fail mode open changed nothing and are not hits (decision of issue 2487).
func HitOutcomes() []string {
	return []string{Flagged, Warned, Masked, Blocked, ErrorClosed}
}

// RefusalOutcomes are the outcomes that refused the request: the evaluation
// figures count them as blocked.
func RefusalOutcomes() []string {
	return []string{Blocked, ErrorClosed}
}

// The stages of a guardrail pipeline: what a verdict's stage and a refusal's
// error.stage name.
const (
	StageInput  = "input"
	StageOutput = "output"
)

// RefusalCount is the number of verdicts in counts (outcome to count) that
// refused a request.
func RefusalCount(counts map[string]int) int {
	n := 0
	for _, outcome := range RefusalOutcomes() {
		n += counts[outcome]
	}
	return n
}

// WarningOutcomes are the outcomes that let the request go on and recorded
// a finding: the evaluation figures count them as warned.
func WarningOutcomes() []string {
	return []string{Warned, Flagged}
}

// IsAction reports whether s is an action.
func IsAction(s string) bool { return slices.Contains(Actions(), s) }

// IsOutcome reports whether s is an outcome.
func IsOutcome(s string) bool { return slices.Contains(Outcomes(), s) }

// IsHit reports whether outcome is a guardrail hit (HitOutcomes).
func IsHit(outcome string) bool { return slices.Contains(HitOutcomes(), outcome) }

// IsNotice reports whether outcome is reported by a chat notice.
func IsNotice(outcome string) bool { return slices.Contains(NoticeOutcomes(), outcome) }

// Disposition answers the security signal disposition of an outcome, and
// false for an outcome that gives no signal: a pass is never a signal
// (ADR-0058 decision 2), and a value that is not an outcome has none.
func Disposition(outcome string) (string, bool) {
	switch outcome {
	case Flagged:
		return DispositionFlagged, true
	case Warned:
		return DispositionWarned, true
	case Masked:
		return DispositionMasked, true
	case Blocked:
		return DispositionBlocked, true
	case ErrorOpen:
		return DispositionErrorOpen, true
	case ErrorClosed:
		return DispositionErrorClosed, true
	}
	return "", false
}

// DefaultFailMode is the fail mode of a row that names none, from the
// actions of its detectors: closed when a detector blocks or masks (a failed
// mask would release the raw text), open when every detector only flags or
// warns. A row with no detector is open. The gateway applies it when it
// compiles a row and elitea-main when it decides whether a change of a row
// opened its fail mode, so the two can never disagree.
func DefaultFailMode(actions ...string) string {
	for _, a := range actions {
		if a != ActionFlag && a != ActionWarn {
			return FailClosed
		}
	}
	return FailOpen
}

// EffectiveFailMode is the fail mode a row runs with: the one it names when
// it names open or closed, else DefaultFailMode of its actions.
func EffectiveFailMode(named string, actions ...string) string {
	if named == FailOpen || named == FailClosed {
		return named
	}
	return DefaultFailMode(actions...)
}
