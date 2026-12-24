// Package safety is the kill switch (ADR-0041 decision 1, issue #1493): one
// suspension model with four scopes, the admission check every run start
// passes through, and the cancel of the runs a new suspension covers.
//
//	platform      every run (the kill switch)
//	project       every run of one project
//	agent         every run of one agent (project id + application id)
//	toolkit_type  every call of one toolkit type, refused by the worker
//
// The rows live in elitea_runtime.execution_suspensions (shared 0194). The
// admission read is cached per replica (Gate) and invalidated over core NATS
// (elitea.rt.v1.safety.suspension), the same pattern as the security
// invalidation fan-out of ADR-0039.
//
// It is separate from maintenance mode. Maintenance closes the API to
// non-admins and pauses scheduled dispatch; it does not stop a run in
// flight. A suspension refuses new runs and cancels the runs in flight it
// covers.
package safety

import (
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
)

// Scope is what a suspension covers.
type Scope string

const (
	ScopePlatform    Scope = "platform"
	ScopeProject     Scope = "project"
	ScopeAgent       Scope = "agent"
	ScopeToolkitType Scope = "toolkit_type"
)

// Valid reports whether s is one of the four scopes.
func (s Scope) Valid() bool {
	switch s {
	case ScopePlatform, ScopeProject, ScopeAgent, ScopeToolkitType:
		return true
	}
	return false
}

// ProjectScoped reports whether a project admin may set and resume s.
func (s Scope) ProjectScoped() bool { return s == ScopeProject || s == ScopeAgent }

// ResumeRequirement says who may resume a suspension.
type ResumeRequirement string

const (
	// ResumeAnyAdmin: an administrator who may suspend the scope.
	ResumeAnyAdmin ResumeRequirement = "any_admin"
	// ResumeGovernanceRole: a platform administrator only.
	ResumeGovernanceRole ResumeRequirement = "governance_role"
	// ResumeTwoPerson: a platform administrator who did not suspend it.
	ResumeTwoPerson ResumeRequirement = "two_person"
)

// Valid reports whether r is a known requirement.
func (r ResumeRequirement) Valid() bool {
	switch r {
	case ResumeAnyAdmin, ResumeGovernanceRole, ResumeTwoPerson:
		return true
	}
	return false
}

// Source says who wrote a suspension.
type Source string

const (
	SourceManual        Source = "manual"
	SourceBreaker       Source = "breaker"
	SourceCertification Source = "certification"
	SourceSelfTest      Source = "self_test"
	// SourceDismissal is the dismissal ladder's Suspend stage (ADR-0050
	// decision 5g, shared 0236): an agent manager approved a suspension
	// proposal. Any project or platform administrator resumes it, and a
	// granted appeal or a reinstatement resumes it too.
	SourceDismissal Source = "dismissal"
)

// DismissalMessage is the caller-safe sentence of a run refused by a
// dismissal suspension.
const DismissalMessage = "An agent manager suspended this agent while its dismissal is reviewed. An administrator must resume it."

// BreakerMessage is the caller-safe sentence of a run refused by a breaker
// suspension.
const BreakerMessage = "The agent circuit breaker stopped this agent. An administrator must resume it."

// Permission is the grant behind every suspend and resume route: central
// (administration mode) for the admin routes, project-resolved (default
// mode) for the project routes. Shared 0194 seeds it.
const Permission = adminaccess.SafetySuspend

// ErrorCode is the typed refusal a covered run start answers.
const ErrorCode = "execution_suspended"

// CertificationLapsedCode is the refusal of a run of an agent stopped by a
// suspension of source certification: its certification lapsed under the
// suspend lapse action (ADR-0040 decision 5). The agent lifecycle
// recertification routine writes such suspensions and the approval of the
// agent's recertification resumes them.
const CertificationLapsedCode = "agent_certification_lapsed"

// PlatformStopConfirmation is the typed confirmation a platform suspension
// needs, in the UI and on the wire.
const PlatformStopConfirmation = "STOP"

// Limits of the free text.
const (
	MaxReasonBytes = 1024
	maxKeyBytes    = 128
)

// Target names what a new suspension covers.
type Target struct {
	Scope Scope
	// ProjectID is the project of a project or agent scope; 0 otherwise.
	ProjectID objectids.ProjectID
	// ApplicationID is the agent of an agent scope; 0 otherwise. The
	// self-test's synthetic agent is project 0, application 0.
	ApplicationID objectids.ApplicationID
	// ToolkitType is the toolkit type of a toolkit_type scope, raw or
	// canonical; Normalize canonicalises it.
	ToolkitType string
}

// ErrInvalidTarget is a malformed scope, key or reason.
var ErrInvalidTarget = errors.New("invalid suspension target")

// MaxTargetID is the largest project or application id a target may name:
// both are PostgreSQL integers (execution_suspensions.project_id, the tenant
// application ids), so a larger id names nothing and must not be narrowed
// into one that does.
const MaxTargetID = math.MaxInt32

// Normalize validates t and returns it with the canonical toolkit key.
func (t Target) Normalize() (Target, error) {
	if t.ProjectID > MaxTargetID || t.ApplicationID > MaxTargetID {
		return Target{}, fmt.Errorf("%w: project_id and application_id are at most %d", ErrInvalidTarget, MaxTargetID)
	}
	switch t.Scope {
	case ScopePlatform:
		if t.ProjectID != 0 || t.ApplicationID != 0 || t.ToolkitType != "" {
			return Target{}, fmt.Errorf("%w: a platform suspension names no key", ErrInvalidTarget)
		}
	case ScopeProject:
		if t.ProjectID <= 0 || t.ApplicationID != 0 || t.ToolkitType != "" {
			return Target{}, fmt.Errorf("%w: a project suspension names one project", ErrInvalidTarget)
		}
	case ScopeAgent:
		if t.ProjectID < 0 || t.ApplicationID < 0 || t.ToolkitType != "" ||
			(t.ProjectID == 0) != (t.ApplicationID == 0) {
			return Target{}, fmt.Errorf("%w: an agent suspension names a project and an agent", ErrInvalidTarget)
		}
	case ScopeToolkitType:
		if t.ProjectID != 0 || t.ApplicationID != 0 {
			return Target{}, fmt.Errorf("%w: a toolkit type suspension names one type", ErrInvalidTarget)
		}
		key := guardrails.CanonicalKey(t.ToolkitType)
		if key == "" || len(key) > maxKeyBytes {
			return Target{}, fmt.Errorf("%w: the toolkit type is empty or too long", ErrInvalidTarget)
		}
		t.ToolkitType = key
	default:
		return Target{}, fmt.Errorf("%w: unknown scope", ErrInvalidTarget)
	}
	return t, nil
}

// Key is the stored scope_key: NULL ("") for platform, the project id, the
// application id, or the canonical toolkit type.
func (t Target) Key() string {
	switch t.Scope {
	case ScopeProject:
		return strconv.FormatInt(t.ProjectID.Int64(), 10)
	case ScopeAgent:
		return strconv.FormatInt(t.ApplicationID.Int64(), 10)
	case ScopeToolkitType:
		return t.ToolkitType
	}
	return ""
}

// Suspension is one row of elitea_runtime.execution_suspensions.
type Suspension struct {
	ID             int64
	Target         Target
	Reason         string
	ActorID        int64
	Source         Source
	ResumeRequires ResumeRequirement
	CreatedAt      time.Time
	// CancelledRuns is how many in-flight runs the suspension cancelled when
	// it was created.
	CancelledRuns int
	ResumedAt     *time.Time
	ResumedBy     *int64
	ResumeReason  string
	// Detail is what a breaker suspension recorded about its trip: the rule
	// and the observed values (BreakerDetail keys). Nil for every other
	// source.
	Detail map[string]any
	// ResumeApprovedBy and ResumeApprovedAt are the first of two persons of
	// a system-written two_person suspension (NeedsSecondPerson).
	ResumeApprovedBy *int64
	ResumeApprovedAt *time.Time
}

// NeedsSecondPerson reports whether resuming s takes two different platform
// administrators: a two_person suspension that the system wrote (actor 0,
// the circuit breaker). For a suspension a person wrote, "a platform
// administrator who did not suspend it" is the second person.
func (s Suspension) NeedsSecondPerson() bool {
	return s.ResumeRequires == ResumeTwoPerson && s.ActorID == 0 && s.Source != SourceSelfTest
}

// Active reports whether the suspension is still in force.
func (s Suspension) Active() bool { return s.ResumedAt == nil }

// Subject is a run asking to start: its project, its agent (0 for an ad hoc
// chat, an index run or a toolkit run) and its toolkit type (empty unless the
// run is one toolkit's tool call).
type Subject struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	ToolkitType   string
}

// Covers reports whether the suspension covers the subject. Only active
// suspensions are passed here.
func (s Suspension) Covers(subject Subject) bool {
	t := s.Target
	switch t.Scope {
	case ScopePlatform:
		return true
	case ScopeProject:
		return subject.ProjectID > 0 && subject.ProjectID == t.ProjectID
	case ScopeAgent:
		return subject.ApplicationID == t.ApplicationID && subject.ProjectID == t.ProjectID &&
			(subject.ApplicationID > 0 || t.ApplicationID == 0)
	case ScopeToolkitType:
		return subject.ToolkitType != "" && guardrails.CanonicalKey(subject.ToolkitType) == t.ToolkitType
	}
	return false
}

// ErrExecutionSuspended is the sentinel every SuspendedError matches.
var ErrExecutionSuspended = errors.New(ErrorCode)

// ErrStateUnavailable means the suspension state could not be read at all
// (cold start and the database refused). Admission fails closed on it.
var ErrStateUnavailable = errors.New("suspension state unavailable")

// SuspendedError is the typed refusal of a covered run. It names the scope
// and the key, never the reason text (an operator's note, not for callers).
type SuspendedError struct {
	SuspensionID int64
	Scope        Scope
	ProjectID    objectids.ProjectID
	Key          string
	// Source is who wrote the suspension. A certification suspension
	// answers CertificationLapsedCode.
	Source Source
}

// Code is the typed refusal code: execution_suspended, or
// agent_certification_lapsed for a suspension of source certification.
func (e *SuspendedError) Code() string {
	if e.Source == SourceCertification {
		return CertificationLapsedCode
	}
	return ErrorCode
}

func (e *SuspendedError) Error() string {
	var b strings.Builder
	b.WriteString("execution suspended: scope ")
	b.WriteString(string(e.Scope))
	if e.Key != "" {
		b.WriteString(" ")
		b.WriteString(e.Key)
	}
	return b.String()
}

// Is lets errors.Is(err, ErrExecutionSuspended) match.
func (e *SuspendedError) Is(target error) bool { return target == ErrExecutionSuspended }

// Message is the caller-safe sentence of the refusal.
func (e *SuspendedError) Message() string {
	if e.Source == SourceCertification {
		return "This agent's certification lapsed. Recertify the agent to run it again."
	}
	if e.Source == SourceBreaker {
		return BreakerMessage
	}
	if e.Source == SourceDismissal {
		return DismissalMessage
	}
	switch e.Scope {
	case ScopePlatform:
		return "An administrator stopped all agent execution on this platform."
	case ScopeProject:
		return "An administrator stopped agent execution in this project."
	case ScopeAgent:
		return "An administrator stopped this agent."
	case ScopeToolkitType:
		return "An administrator stopped this toolkit type."
	}
	return "An administrator stopped this execution."
}

// Body is the JSON error body of a refused start: {"error", "code",
// "message", "scope", "scope_key", "suspension_id"}.
func (e *SuspendedError) Body() map[string]any {
	body := map[string]any{
		"error":         e.Message(),
		"code":          e.Code(),
		"message":       e.Message(),
		"scope":         string(e.Scope),
		"suspension_id": e.SuspensionID,
	}
	if e.Key != "" {
		body["scope_key"] = e.Key
	}
	return body
}

// BodyWithNotice is Body with the typed blocked notice of the refusal
// (ADR-0058 decision 10, E6.9 issue 2681): `blocked_notice` with kind
// suspended and reported (the organisation's disclosure setting). The
// notice names the kind only: never the scope, the key, the source or the
// suspension id.
func (e *SuspendedError) BodyWithNotice(reported bool) map[string]any {
	body := e.Body()
	body["blocked_notice"] = map[string]any{"kind": NoticeKindSuspended, "reported": reported}
	return body
}

// NoticeKindSuspended is the blocked notice kind of a suspension.
const NoticeKindSuspended = "suspended"

// AsSuspended returns the SuspendedError in err's chain.
func AsSuspended(err error) (*SuspendedError, bool) {
	var suspended *SuspendedError
	if errors.As(err, &suspended) {
		return suspended, true
	}
	return nil, false
}

// HTTPRefusal maps a refused start to its HTTP answer: 409 with the typed
// execution_suspended body for a covered run, 503 when the suspension state
// could not be read at all (admission fails closed). ok is false for every
// other error.
func HTTPRefusal(err error) (status int, body map[string]any, ok bool) {
	if suspended, found := AsSuspended(err); found {
		return http.StatusConflict, suspended.Body(), true
	}
	if errors.Is(err, ErrStateUnavailable) {
		return http.StatusServiceUnavailable, map[string]any{
			"error":   "suspension_state_unavailable",
			"code":    "suspension_state_unavailable",
			"message": "The platform cannot confirm that execution is allowed right now. Try again shortly.",
		}, true
	}
	return 0, nil, false
}

func refusal(s Suspension) *SuspendedError {
	return &SuspendedError{SuspensionID: s.ID, Scope: s.Target.Scope, ProjectID: s.Target.ProjectID, Key: s.Target.Key(), Source: s.Source}
}
