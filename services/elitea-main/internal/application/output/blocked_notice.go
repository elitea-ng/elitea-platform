package output

// The blocked notice Main sends (ADR-0058 decision 10, story E6.1b, issue
// 2679): one typed object, `blocked_notice` (the BlockedNotice schema of
// v2.yaml, client contract 1.72), that tells the person a control stopped
// their request. Two producers send it:
//
//   - the terminal failure frame of a run (execution.failed): its
//     `response_metadata.blocked_notice`, for the public codes of
//     failureNoticeKinds below;
//   - the guardrail notices route (internal/api/v2/runevidence), for a
//     guardrail block, with the reference of the signal.
//
// The frame carries no reference: the signal does not exist yet when the
// frame is written. The client reads the notices route once when the turn
// ends, as it does today, and the route answers with the reference.
//
// A notice never names what the control matched (no detector, no label),
// and `reported` depends only on the organisation's disclosure setting,
// never on the type or the severity of the event.

// The kinds of a blocked notice Main sends (the BlockedNotice `kind` enum;
// securitysignal.NoticeKind holds the whole set).
const (
	NoticeKindGuardrail      = "guardrail"
	NoticeKindRateLimited    = "rate_limited"
	NoticeKindBudgetExceeded = "budget_exceeded"
	NoticeKindCapReached     = "cap_reached"
	NoticeKindAccessDenied   = "access_denied"
	// NoticeKindSuspended is the notice of a run a suspension stopped while
	// it ran (E6.9): written by the cancellation projection, not from a
	// failure code (internal/infra/db/repos suspended_presentation.go).
	NoticeKindSuspended = "suspended"
)

// MaxBlockedNoticePolicyRunes bounds `policy` (the schema's maxLength).
const MaxBlockedNoticePolicyRunes = 120

// BlockedNotice is the BlockedNotice schema.
type BlockedNotice struct {
	Kind string `json:"kind"`
	// Stage is input or output, for a guardrail notice only.
	Stage string `json:"stage,omitempty"`
	// Policy is the administrator's name of the control, only when the
	// organisation lets notices name it (notice_show_control_name).
	Policy string `json:"policy,omitempty"`
	// Reference is the signal's reference (32 lowercase hex characters),
	// only when the ledger holds one.
	Reference string `json:"reference,omitempty"`
	// RetryAfter is the seconds to wait, for rate_limited only, when the
	// refusal named it.
	RetryAfter *int64 `json:"retry_after,omitempty"`
	// Reported says the event was reported: true exactly when the
	// organisation shows a disclosure text.
	Reported bool `json:"reported"`
}

// FailureCodeModelGuardrailBlocked is the public failure code of a request
// the LLM gateway's content guardrail refused (runtime error code
// MODEL_GUARDRAIL_BLOCKED, issue 4232).
const FailureCodeModelGuardrailBlocked = "MODEL_GUARDRAIL_BLOCKED"

// FailureCodeModelProviderQuotaRefused is the public failure code of a model
// call that the model provider refused because of its own quota or billing
// (#4904). No control and no budget of this platform stopped the person, so
// the code carries no blocked notice and no client offers the usage view for
// it. A run recorded before it keeps MODEL_BUDGET_EXHAUSTED.
const FailureCodeModelProviderQuotaRefused = "MODEL_PROVIDER_QUOTA_REFUSED"

// failureNoticeKinds maps each public failure code a control causes to its
// notice kind. MODEL_REQUEST_REJECTED and MODEL_UNAVAILABLE stay generic in
// the frame: a guardrail may or may not be the cause, and the notices route
// turns them into a guardrail notice when a verdict row says so (a Worker
// before MODEL_GUARDRAIL_BLOCKED sent the guardrail's refusal as
// MODEL_REQUEST_REJECTED).
// AUTHORIZATION_FAILED stays generic too: it is the worker refusing a
// command whose signature, claim or authority does not verify, a platform
// fault and not a control that stopped the person. Every other code
// (INTERNAL, CANCELLED, ...) gets no notice.
var failureNoticeKinds = map[string]string{
	"MODEL_RATE_LIMITED":       NoticeKindRateLimited,
	"PROJECT_BUDGET_EXHAUSTED": NoticeKindBudgetExceeded,
	"MEMBER_BUDGET_EXHAUSTED":  NoticeKindBudgetExceeded,
	"MODEL_BUDGET_EXHAUSTED":   NoticeKindBudgetExceeded,
	"CAP_REACHED":              NoticeKindCapReached,
	"MODEL_ACCESS_DENIED":      NoticeKindAccessDenied,
	// The worker read the gateway's guardrail refusal itself (#4232): the
	// frame needs no verdict row to say a control stopped the person.
	FailureCodeModelGuardrailBlocked: NoticeKindGuardrail,
}

// FailureNoticeCodes are the codes that carry a notice, for tests and docs.
func FailureNoticeCodes() map[string]string {
	out := make(map[string]string, len(failureNoticeKinds))
	for code, kind := range failureNoticeKinds {
		out[code] = kind
	}
	return out
}

// FailureBlockedNotice is the notice of a run that failed with code, or
// nil when the code is not a control's refusal. It carries the kind and
// reported only: no reference (see above), no retry_after (the worker's
// runtime error carries no wait time) and, for cap_reached, nothing else
// (the cap's name travels as the frame's `cap`).
func FailureBlockedNotice(code string, reported bool) *BlockedNotice {
	kind, ok := failureNoticeKinds[code]
	if !ok {
		return nil
	}
	return &BlockedNotice{Kind: kind, Reported: reported}
}

// FailureResponseMetadata is the frame's `response_metadata`, which holds
// the notice, or nil when the code carries none.
type FailureResponseMetadata struct {
	BlockedNotice *BlockedNotice `json:"blocked_notice"`
}

// failureResponseMetadata answers the frame's metadata for code.
func failureResponseMetadata(code string, reported bool) *FailureResponseMetadata {
	notice := FailureBlockedNotice(code, reported)
	if notice == nil {
		return nil
	}
	return &FailureResponseMetadata{BlockedNotice: notice}
}

// FailureBrowserData is the browser data of an execution.failed event.
type FailureBrowserData struct {
	Code             string                   `json:"code"`
	Cap              string                   `json:"cap,omitempty"`
	SafeMessage      string                   `json:"safe_message"`
	Retryable        bool                     `json:"retryable"`
	ResponseMetadata *FailureResponseMetadata `json:"response_metadata,omitempty"`
}

// NewFailureBrowserData builds the event data, with the blocked notice of
// code when it has one.
func NewFailureBrowserData(code, capName, safeMessage string, retryable, reported bool) FailureBrowserData {
	return FailureBrowserData{
		Code: code, Cap: capName, SafeMessage: safeMessage, Retryable: retryable,
		ResponseMetadata: failureResponseMetadata(code, reported),
	}
}
