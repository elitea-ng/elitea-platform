package safety

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"unicode/utf8"
)

// NewSuspension is what the store writes.
type NewSuspension struct {
	Target         Target
	Reason         string
	ActorID        objectids.UserID
	Source         Source
	ResumeRequires ResumeRequirement
	// Detail is the breaker's rule and observed values; nil otherwise.
	Detail map[string]any
}

// ResumeRecord is what the store writes on resume.
type ResumeRecord struct {
	ID        objectids.ObjectID
	ResumedBy objectids.UserID
	Reason    string
}

// ListFilter narrows a listing. ProjectID > 0 keeps the project and agent
// suspensions of that project.
type ListFilter struct {
	ActiveOnly bool
	ProjectID  objectids.ProjectID
	Limit      int
}

// Store is the durable half (repos.ExecutionSuspensionRepository).
type Store interface {
	ActiveLoader
	// CreateSuspension inserts the row and, in the same transaction, cancels
	// every in-flight run it covers through the durable desired-state cancel
	// (execution_jobs.desired_state = CANCELLED). It answers
	// *AlreadySuspendedError when an active suspension has the same target.
	CreateSuspension(ctx context.Context, s NewSuspension) (Suspension, error)
	// ResumeSuspension stamps resumed_at on an ACTIVE row; ErrNotActive
	// otherwise.
	ResumeSuspension(ctx context.Context, r ResumeRecord) (Suspension, error)
	// ApproveResume records the first person of a system-written two_person
	// suspension on an ACTIVE row that has none; ErrNotActive when the row
	// was resumed, and the row as it is when another person approved first.
	ApproveResume(ctx context.Context, id objectids.ObjectID, approvedBy objectids.UserID) (Suspension, error)
	GetSuspension(ctx context.Context, id objectids.ObjectID) (Suspension, error)
	ListSuspensions(ctx context.Context, f ListFilter) ([]Suspension, error)
}

var (
	// ErrNotFound: no such suspension (or not one the caller's surface
	// reaches).
	ErrNotFound = errors.New("suspension not found")
	// ErrNotActive: the suspension was already resumed.
	ErrNotActive = errors.New("suspension is not active")
	// ErrResumeForbidden: the caller may not resume this suspension.
	ErrResumeForbidden = errors.New("the caller may not resume this suspension")
	// ErrScopeForbidden: the caller's surface may not set this scope.
	ErrScopeForbidden = errors.New("the caller may not suspend this scope")
	// ErrConfirmationRequired: a platform suspension needs the typed "STOP".
	ErrConfirmationRequired = errors.New("a platform stop needs the typed confirmation")
	// ErrResumeApprovalRecorded: the caller is the first of two persons of a
	// system-written two_person suspension. The approval is recorded; a
	// second platform administrator must resume it. The suspension stays
	// active.
	ErrResumeApprovalRecorded = errors.New("the first resume approval is recorded; a second administrator must resume")
	// ErrSecondPersonRequired: the caller already recorded the first
	// approval of this suspension and cannot also be the second person.
	ErrSecondPersonRequired = errors.New("a different administrator must resume this suspension")
)

// AlreadySuspendedError: an active suspension already covers the target.
type AlreadySuspendedError struct{ Existing Suspension }

func (e *AlreadySuspendedError) Error() string {
	return fmt.Sprintf("an active suspension (%s) already covers this target", e.Existing.ID)
}

// Actor is the caller of a suspend or resume.
type Actor struct {
	UserID objectids.UserID
	// PlatformAdmin is true on the admin (administration-mode) surface,
	// false on the project surface. The route gate proved the caller holds
	// safety.suspend on that surface.
	PlatformAdmin bool
	// ProjectID is the project of the project surface; 0 on the admin one.
	ProjectID objectids.ProjectID
}

// CreateRequest is one suspend.
type CreateRequest struct {
	Target         Target
	Reason         string
	ResumeRequires ResumeRequirement
	// Confirmation must be "STOP" for a platform suspension.
	Confirmation string
	// source is set by the self-test only (SourceSelfTest, selftest.go);
	// it is unexported so that no route, request body or other package can
	// write a suspension of any source but manual through Create. A
	// self-test suspension is the one whose resource.suspended start is
	// info (ADR-0058 E3.7c), so nothing else may claim it.
	source Source
}

// ResumeRequest is one resume.
type ResumeRequest struct {
	ID     objectids.ObjectID
	Reason string
}

// Service sets and resumes suspensions.
type Service struct {
	store Store
	gate  *Gate
}

// NewService builds the service. gate may be nil (no runtime plane on this
// replica): the rows and the cancel are still written.
func NewService(store Store, gate *Gate) (*Service, error) {
	if store == nil {
		return nil, errors.New("safety: the suspension store is required")
	}
	return &Service{store: store, gate: gate}, nil
}

// Create suspends a target and cancels the runs in flight it covers.
func (s *Service) Create(ctx context.Context, actor Actor, request CreateRequest) (Suspension, error) {
	target, err := request.Target.Normalize()
	if err != nil {
		return Suspension{}, err
	}
	if !actor.PlatformAdmin {
		if !target.Scope.ProjectScoped() || !actor.ProjectID.Valid() || target.ProjectID != actor.ProjectID {
			return Suspension{}, ErrScopeForbidden
		}
	}
	if target.Scope == ScopePlatform && request.Confirmation != PlatformStopConfirmation {
		return Suspension{}, ErrConfirmationRequired
	}
	reason := strings.TrimSpace(request.Reason)
	if reason == "" || len(reason) > MaxReasonBytes || !utf8.ValidString(reason) {
		return Suspension{}, fmt.Errorf("%w: a reason of 1 to %d bytes is required", ErrInvalidTarget, MaxReasonBytes)
	}
	requires := request.ResumeRequires
	if requires == "" {
		requires = ResumeAnyAdmin
	}
	if !requires.Valid() {
		return Suspension{}, fmt.Errorf("%w: unknown resume requirement", ErrInvalidTarget)
	}
	source := request.source
	if source == "" {
		source = SourceManual
	}
	if source != SourceManual && source != SourceSelfTest {
		return Suspension{}, fmt.Errorf("%w: only manual suspensions are written here", ErrInvalidTarget)
	}
	if source == SourceSelfTest && (target != selfTestTarget || !actor.UserID.IsZero()) {
		return Suspension{}, fmt.Errorf("%w: a self-test suspension covers the synthetic agent only", ErrInvalidTarget)
	}
	if actor.UserID.IsZero() && source != SourceSelfTest {
		return Suspension{}, ErrScopeForbidden
	}
	created, err := s.store.CreateSuspension(ctx, NewSuspension{
		Target: target, Reason: reason, ActorID: actor.UserID, Source: source, ResumeRequires: requires,
	})
	if err != nil {
		return Suspension{}, err
	}
	s.gate.Notify(created.ID)
	return created, nil
}

// MayResume reports whether actor may resume s. It is the one rule the
// routes, the UI hint and the tests share.
func MayResume(actor Actor, s Suspension) error {
	if !actor.PlatformAdmin {
		if !s.Target.Scope.ProjectScoped() || !actor.ProjectID.Valid() || s.Target.ProjectID != actor.ProjectID {
			return ErrNotFound
		}
	}
	switch s.ResumeRequires {
	case ResumeAnyAdmin:
		return nil
	case ResumeGovernanceRole:
		if !actor.PlatformAdmin {
			return ErrResumeForbidden
		}
		return nil
	case ResumeTwoPerson:
		if !actor.PlatformAdmin || actor.UserID == s.ActorID {
			return ErrResumeForbidden
		}
		return nil
	}
	return ErrResumeForbidden
}

// Resume ends a suspension, if the actor may.
func (s *Service) Resume(ctx context.Context, actor Actor, request ResumeRequest) (Suspension, error) {
	if !request.ID.Valid() {
		return Suspension{}, ErrNotFound
	}
	reason := strings.TrimSpace(request.Reason)
	if len(reason) > MaxReasonBytes || !utf8.ValidString(reason) {
		return Suspension{}, fmt.Errorf("%w: the resume note is too long", ErrInvalidTarget)
	}
	current, err := s.store.GetSuspension(ctx, request.ID)
	if err != nil {
		return Suspension{}, err
	}
	if err := MayResume(actor, current); err != nil {
		return Suspension{}, err
	}
	if !current.Active() {
		return Suspension{}, ErrNotActive
	}
	if actor.UserID.IsZero() && current.Source != SourceSelfTest {
		return Suspension{}, ErrResumeForbidden
	}
	if current.NeedsSecondPerson() {
		if current.ResumeApprovedBy == nil {
			approved, err := s.store.ApproveResume(ctx, current.ID, actor.UserID)
			if err != nil {
				return Suspension{}, err
			}
			if approved.ResumeApprovedBy != nil && *approved.ResumeApprovedBy == actor.UserID {
				return approved, ErrResumeApprovalRecorded
			}
			// Another administrator approved first: this caller is the
			// second person.
			current = approved
		}
		if *current.ResumeApprovedBy == actor.UserID {
			return current, ErrSecondPersonRequired
		}
	}
	resumed, err := s.store.ResumeSuspension(ctx, ResumeRecord{ID: current.ID, ResumedBy: actor.UserID, Reason: reason})
	if err != nil {
		return Suspension{}, err
	}
	s.gate.Notify(resumed.ID)
	return resumed, nil
}

// List lists suspensions the actor's surface reaches.
func (s *Service) List(ctx context.Context, actor Actor, filter ListFilter) ([]Suspension, error) {
	if !actor.PlatformAdmin {
		if !actor.ProjectID.Valid() {
			return nil, ErrScopeForbidden
		}
		filter.ProjectID = actor.ProjectID
	}
	if filter.Limit <= 0 || filter.Limit > 500 {
		filter.Limit = 200
	}
	return s.store.ListSuspensions(ctx, filter)
}

// Get reads one suspension the actor's surface reaches.
func (s *Service) Get(ctx context.Context, actor Actor, id objectids.ObjectID) (Suspension, error) {
	found, err := s.store.GetSuspension(ctx, id)
	if err != nil {
		return Suspension{}, err
	}
	if !actor.PlatformAdmin && (!found.Target.Scope.ProjectScoped() || found.Target.ProjectID != actor.ProjectID) {
		return Suspension{}, ErrNotFound
	}
	return found, nil
}
