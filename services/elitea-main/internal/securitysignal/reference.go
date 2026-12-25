package securitysignal

// reference.go: the support reference of a blocked notice (ADR-0058
// decision 10, story E6.8, issue 2680).
//
// A person who was refused sees a reference and quotes it to an
// administrator, who resolves it to the signal, or to the coalescing window
// that folded it (security_signal_references, coalesce.go). The reference is
// 16 random bytes from crypto/rand written as 32 lower-case hex characters.
// It is never derived from the event id or the run id: an event id is time
// ordered, so a value computed from it could be guessed in bulk.
//
// A producer that refuses a request a person sees mints the reference when
// it refuses (NewReference here, signalpub.NewNoticeReference in the gateway,
// which cannot import this module) and sends it with the signal
// (Input.NoticeReference). A signal of a notice type that arrives without one
// gets one minted at ingest, so an administrator always has a reference to
// look up by the signal or its window (ReferenceOfSignal, ReferenceOfWindow).
// The reference is not part of the ledger row, the chained form or the
// exported envelope: it is stored only in security_signal_references.
//
// testdata/notice-reference-cases.json pins the format for both modules.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ReferenceBytes is the size of a notice reference: 128 random bits.
const ReferenceBytes = 16

var referencePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// NewReference mints a notice reference: 16 bytes from crypto/rand as 32
// lower-case hex characters. crypto/rand.Read never fails (Go 1.24): a
// broken system source stops the process rather than return weak bytes.
func NewReference() string {
	var b [ReferenceBytes]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ValidReference reports whether s is a notice reference in its one form:
// exactly 32 lower-case hex characters. A uuid with dashes (the form of an
// event id) is not one, so no lookup takes an event id for a reference.
func ValidReference(s string) bool { return referencePattern.MatchString(s) }

// referenceUUID is the column value of a valid reference.
func referenceUUID(s string) (uuid.UUID, error) {
	if !ValidReference(s) {
		return uuid.Nil, ErrInvalidReference
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return uuid.Nil, ErrInvalidReference
	}
	return uuid.UUID(b), nil
}

// formatReference writes a stored reference in its one form.
func formatReference(u uuid.UUID) string { return hex.EncodeToString(u[:]) }

// NoticeKind is a kind of the blocked notice (ADR-0058 decision 10), the
// "kind" of the BlockedNotice schema in v2.yaml.
type NoticeKind string

// The nine notice kinds.
const (
	NoticeGuardrail        NoticeKind = "guardrail"
	NoticeToolDenied       NoticeKind = "tool_denied"
	NoticeApprovalRejected NoticeKind = "approval_rejected"
	NoticeRateLimited      NoticeKind = "rate_limited"
	NoticeBudgetExceeded   NoticeKind = "budget_exceeded"
	NoticeSuspended        NoticeKind = "suspended"
	NoticeCapReached       NoticeKind = "cap_reached"
	NoticeEgressRefused    NoticeKind = "egress_refused"
	NoticeAccessDenied     NoticeKind = "access_denied"
)

// NoticeKinds lists the kinds in the contract's order.
func NoticeKinds() []NoticeKind {
	return []NoticeKind{NoticeGuardrail, NoticeToolDenied, NoticeApprovalRejected, NoticeRateLimited,
		NoticeBudgetExceeded, NoticeSuspended, NoticeCapReached, NoticeEgressRefused, NoticeAccessDenied}
}

// noticeTypes maps each signal type whose refusal a person can be shown to
// its notice kind. A type not listed here (platform.*, derived.*, a sign-in
// failure, a device report) never has a notice.
var noticeTypes = map[string]NoticeKind{
	"content.prompt_injection":      NoticeGuardrail,
	"content.jailbreak":             NoticeGuardrail,
	"content.policy_violation":      NoticeGuardrail,
	"content.secret":                NoticeGuardrail,
	"content.pii":                   NoticeGuardrail,
	"content.exfil_url":             NoticeGuardrail,
	"content.guardrail_unavailable": NoticeGuardrail,
	"tool.denied":                   NoticeToolDenied,
	"tool.definition_changed":       NoticeToolDenied,
	"tool.approval_rejected":        NoticeApprovalRejected,
	"resource.rate_limited":         NoticeRateLimited,
	"resource.budget_exceeded":      NoticeBudgetExceeded,
	"resource.suspended":            NoticeSuspended,
	"resource.breaker_tripped":      NoticeSuspended,
	"tool.failure_streak":           NoticeSuspended,
	"resource.cap_reached":          NoticeCapReached,
	"egress.host_refused":           NoticeEgressRefused,
	"egress.volume_limit":           NoticeEgressRefused,
	"access.authz_denied":           NoticeAccessDenied,
	"access.cross_tenant":           NoticeAccessDenied,
	"access.credential_denied":      NoticeAccessDenied,
}

// refusalDispositions are the dispositions that refuse the person: a
// masked, flagged, warned or observed signal let the request through and
// has no notice.
var refusalDispositions = []Disposition{
	DispositionBlocked, DispositionRejected, DispositionThrottled, DispositionSuspended, DispositionErrorClosed,
}

// NoticeKindOf is the notice kind of a signal of signalType with
// disposition d, and false when a person is shown no notice for it.
func NoticeKindOf(signalType string, d Disposition) (NoticeKind, bool) {
	k, ok := noticeTypes[signalType]
	if !ok {
		return "", false
	}
	for _, r := range refusalDispositions {
		if r == d {
			return k, true
		}
	}
	return "", false
}

// mintsReference reports whether ingest mints a reference for in: a raw
// signal of a notice type that refuses, with none of its own. A summary,
// a derived signal and a pre-authentication signal (aggregated and capped,
// rowcap.go) get none.
func mintsReference(in Input) bool {
	if in.NoticeReference != "" || in.Summary != nil || in.summaryOf != nil || in.derived != nil || in.preAuth {
		return false
	}
	_, ok := NoticeKindOf(in.Type, in.Disposition)
	return ok
}

const referenceOfSignalSQL = `
SELECT reference FROM elitea_runtime.security_signal_references
 WHERE signal_id = $1`

// The window's oldest reference: a window holds one per folded signal.
const referenceOfWindowSQL = `
SELECT reference FROM elitea_runtime.security_signal_references
 WHERE window_id = $1
 ORDER BY created_at, reference
 LIMIT 1`

// ReferenceOfSignal is the notice reference stored for the ledger row
// signalID, and false when it has none (a signal of a type with no notice,
// a summary). It does no access check: the caller scopes by the signal's
// partition (E5.2, E6.1b).
func ReferenceOfSignal(ctx context.Context, q Querier, signalID int64) (string, bool, error) {
	if signalID <= 0 {
		return "", false, nil
	}
	return readReference(ctx, q, referenceOfSignalSQL, signalID)
}

// ReferenceOfWindow is the oldest notice reference stored for the
// coalescing window windowID (one is stored per folded signal), and false
// when it has none. It does no access check.
func ReferenceOfWindow(ctx context.Context, q Querier, windowID objectids.ObjectID) (string, bool, error) {
	if !windowID.Valid() {
		return "", false, nil
	}
	return readReference(ctx, q, referenceOfWindowSQL, windowID)
}

func readReference(ctx context.Context, q Querier, sql string, id any) (string, bool, error) {
	var ref uuid.UUID
	err := q.QueryRow(ctx, sql, id).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read security signal notice reference: %w", err)
	}
	return formatReference(ref), true, nil
}
