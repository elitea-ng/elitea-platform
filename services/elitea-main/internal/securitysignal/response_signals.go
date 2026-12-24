package securitysignal

// The resource.user_restricted signal of one start or end of a response
// that restricts a person (ADR-0058 decision 5, E5.14a #2416 and E5.14b
// #2676; the type is taxonomy_responses.go). The response engine
// (internal/securitysignal/response) ingests it under a savepoint in the
// transaction that starts or ends the response: a refused or failed signal
// is counted and dropped, and never fails or rolls back the response.
//
// Fields: the person (actor, role subject, by surrogate), the response's
// kind, cause, end and row id, and the event id of the signal that caused
// it. Never the operator's note, the rule's bounds or a governance entry.

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// The phases of a restriction change.
const (
	RestrictionStarted = "started"
	RestrictionEnded   = "ended"
)

// The response kinds the signal names (rules.ResponseKinds; this package
// cannot import rules).
const (
	RestrictionThrottleUser    = "throttle_user"
	RestrictionRequireApproval = "require_approval"
)

// UserRestriction is one start or end of a response.
type UserRestriction struct {
	// ResponseID is the response row (shared 0379).
	ResponseID int64
	// Phase is RestrictionStarted or RestrictionEnded.
	Phase string
	// Kind is throttle_user or require_approval.
	Kind string
	// Cause is rule or manual.
	Cause string
	// EndedBy is how an end ended (expiry, operator, rule); empty on a
	// start.
	EndedBy string
	// UserID is the restricted person.
	UserID int64
	// ProjectID is the partition of the signal that caused the response.
	ProjectID objectids.ProjectID
	// CauseEventID is the event id of that signal.
	CauseEventID string
	// At is the change's time: the start, or the end (the expires_at of an
	// expiry).
	At time.Time
}

// The causes and ends a signal names (the CHECKs of shared 0379; an
// erasure end writes no signal).
var (
	restrictionCauses = []string{"rule", "manual"}
	restrictionEnds   = []string{"expiry", "operator", "rule"}
)

// responseSignalNamespace makes each signal's event id from its response
// and phase, so a retried end stores one signal.
var responseSignalNamespace = uuid.MustParse("6b1f9c2e-4a7d-5e30-9c8b-2d5e7f1a3b64")

// DeriveUserRestrictedSignal answers the signal of one change; false for a
// change that names no response, person, kind or phase.
func DeriveUserRestrictedSignal(c UserRestriction) (Input, bool) {
	if c.ResponseID <= 0 || c.UserID <= 0 || c.ProjectID < 0 {
		return Input{}, false
	}
	var disposition Disposition
	switch {
	case c.Phase == RestrictionEnded:
		disposition = DispositionObserved
	case c.Phase == RestrictionStarted && c.Kind == RestrictionThrottleUser:
		disposition = DispositionThrottled
	case c.Phase == RestrictionStarted && c.Kind == RestrictionRequireApproval:
		disposition = DispositionApprovalRequired
	default:
		return Input{}, false
	}
	if c.Kind != RestrictionThrottleUser && c.Kind != RestrictionRequireApproval ||
		!slices.Contains(restrictionCauses, c.Cause) ||
		(c.Phase == RestrictionEnded && !slices.Contains(restrictionEnds, c.EndedBy)) {
		// Every label value is from a closed set: nothing a caller wrote.
		return Input{}, false
	}
	id := strconv.FormatInt(c.ResponseID, 10)
	labels := []string{LabelResponseKind + c.Kind, LabelResponseCause + c.Cause, LabelResponseID + id, LabelPhase + c.Phase}
	if c.Phase == RestrictionEnded {
		labels = append(labels, LabelResponseEndedBy+c.EndedBy)
	}
	if cause, err := uuid.Parse(c.CauseEventID); err == nil {
		labels = append(labels, LabelRelatedEvent+cause.String())
	}
	return Input{
		EventID:     uuid.NewSHA1(responseSignalNamespace, []byte(TypeUserRestricted+"\x00"+id+"\x00"+c.Phase)).String(),
		Time:        eventTime(c.At),
		ProjectID:   c.ProjectID,
		Actor:       InputActor{Type: "user", UserID: c.UserID, Role: "subject"},
		Type:        TypeUserRestricted,
		Disposition: disposition,
		Labels:      grammarLabels(labels),
	}, true
}
