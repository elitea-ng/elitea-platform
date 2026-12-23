package modechange

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
)

// The refusals of a change. The handler maps each to its registered code.
var (
	ErrLocked                  = errors.New("credential governance mode: changes through the API are locked by the deployment")
	ErrUnchanged               = errors.New("credential governance mode: the mode is already the target")
	ErrNoteInvalid             = errors.New("credential governance mode: the change note must be 10 to 1000 characters")
	ErrPendingExists           = errors.New("credential governance mode: a change is already waiting for its second person")
	ErrPreflightBlocked        = errors.New("credential governance mode: a preflight check fails")
	ErrPreflightChanged        = errors.New("credential governance mode: the preflight result changed since the change was proposed")
	ErrAcknowledgementRequired = errors.New("credential governance mode: the would-deny count must be acknowledged")
	ErrSamePerson              = errors.New("credential governance mode: the second person must differ from the proposer")
	ErrNotPending              = errors.New("credential governance mode: the change is not waiting")
	ErrExpired                 = errors.New("credential governance mode: the change expired")
	ErrNotFound                = errors.New("credential governance mode: change not found")
	ErrProposerOnly            = errors.New("credential governance mode: only the proposer can cancel a change")
	ErrTargetInvalid           = errors.New("credential governance mode: unknown target mode")
)

// RequestTTL is how long a change waits for its second person (A2.7).
const RequestTTL = 24 * time.Hour

// Note bounds, in characters (A2.6).
const (
	MinNote = 10
	MaxNote = 1000
)

// Outcome is how a waiting change ends.
type Outcome string

const (
	OutcomeApplied   Outcome = "applied"
	OutcomeDeclined  Outcome = "declined"
	OutcomeCancelled Outcome = "cancelled"
	OutcomeExpired   Outcome = "expired"
)

// Change is one row of the history, or the pending request.
type Change struct {
	ID                    string
	Seq                   int64
	FromMode              profile.Mode // empty for the seed row
	ToMode                profile.Mode
	FromRevisionID        string
	ToRevisionID          string
	Note                  string
	ProposedBy            string
	ConfirmedBy           string
	Source                string
	State                 string
	BootGeneration        int64
	PreflightDigest       []byte
	PreflightSummary      string
	AcknowledgedWouldDeny *int64
	AuditChainPosition    *int64
	ProposedAt            time.Time
	DecidedAt             *time.Time
	ExpiresAt             *time.Time
}

// NewChange is a change to record. ApplyNow is true for Off to Audit only,
// which has no second person.
type NewChange struct {
	FromMode, ToMode      profile.Mode
	FromRevisionID        string
	ToRevisionID          string
	Note                  string
	Proposer              string
	PreflightDigest       [32]byte
	PreflightSummary      string
	AcknowledgedWouldDeny *int64
	ExpiresAt             time.Time
	ApplyNow              bool
	// Weakening is true when the change lowers the mode.
	Weakening bool
}

// Decision ends a waiting change.
type Decision struct {
	ID      string
	Outcome Outcome
	Actor   string
	// PreflightDigest, PreflightSummary and AcknowledgedWouldDeny are the
	// confirmation's own, recorded when the change is applied.
	PreflightDigest       [32]byte
	PreflightSummary      string
	AcknowledgedWouldDeny *int64
}

// Store is the history and the state, written in one transaction with the
// audit event of each step (repos.CredentialGovernanceChanges).
type Store interface {
	// ModeState reads the stored state; profile.ErrNoModeState when none.
	ModeState(ctx context.Context) (profile.ModeState, error)
	// ExpireStale ends the waiting change whose time ran out, with its audit
	// event, and answers whether it did.
	ExpireStale(ctx context.Context, now time.Time) error
	// Pending is the waiting change, or false.
	Pending(ctx context.Context) (Change, bool, error)
	Get(ctx context.Context, id string) (Change, error)
	List(ctx context.Context, limit, offset int) ([]Change, int64, error)
	// Create records a request. With ApplyNow it is applied in the same
	// transaction and the state moves. ErrPendingExists when one waits.
	Create(ctx context.Context, change NewChange) (Change, error)
	// Decide ends a waiting change. Applying one moves the state. The store
	// checks again that the actor differs from the proposer and that the change
	// still waits.
	Decide(ctx context.Context, decision Decision) (Change, error)
}

// Service holds the rules of a mode change.
type Service struct {
	store  Store
	probes Probes
	// lock refuses a change through the API (the deployment's mode lock, read at boot).
	lock bool
	// bootRevisionID is the revision this replica runs under.
	bootRevisionID string
	now            func() time.Time
}

// NewService builds the service. A nil store is refused.
func NewService(store Store, probes Probes, lock bool, bootRevisionID string) (*Service, error) {
	if store == nil {
		return nil, errors.New("credential governance mode: a store is required")
	}
	return &Service{store: store, probes: probes, lock: lock, bootRevisionID: bootRevisionID, now: func() time.Time { return time.Now().UTC() }}, nil
}

// SetClock replaces the clock; for tests.
func (s *Service) SetClock(now func() time.Time) {
	if now != nil {
		s.now = now
		s.probes.Now = now
	}
}

// Locked reports whether the deployment locks changes through the API.
func (s *Service) Locked() bool { return s.lock }

// State is the stored mode state, the waiting change and the preflight facts
// the Overview shows.
type State struct {
	Stored   profile.ModeState
	Pending  *Change
	HasState bool
}

// ModeState reads the state and the waiting change, after ending a stale one.
func (s *Service) ModeState(ctx context.Context) (State, error) {
	if err := s.store.ExpireStale(ctx, s.now()); err != nil {
		return State{}, err
	}
	var out State
	stored, err := s.store.ModeState(ctx)
	switch {
	case errors.Is(err, profile.ErrNoModeState):
	case err != nil:
		return State{}, err
	default:
		out.Stored, out.HasState = stored, true
	}
	pending, found, err := s.store.Pending(ctx)
	if err != nil {
		return State{}, err
	}
	if found {
		out.Pending = &pending
	}
	return out, nil
}

// History lists the changes, newest first.
func (s *Service) History(ctx context.Context, limit, offset int) ([]Change, int64, error) {
	if err := s.store.ExpireStale(ctx, s.now()); err != nil {
		return nil, 0, err
	}
	return s.store.List(ctx, limit, offset)
}

// effectiveMode is the stored mode, or Enforce when none is readable.
func effectiveMode(state State) profile.Mode {
	if state.HasState && state.Stored.Mode.Valid() {
		return state.Stored.Mode
	}
	return profile.ModeEnforce
}

// Preflight runs the checks for a move from the current mode to target.
func (s *Service) Preflight(ctx context.Context, target profile.Mode) (Preflight, error) {
	if !target.Valid() {
		return Preflight{}, ErrTargetInvalid
	}
	state, err := s.ModeState(ctx)
	if err != nil {
		return Preflight{}, err
	}
	return s.probes.Evaluate(ctx, effectiveMode(state), target), nil
}

// ProposeRequest is a change asked for.
type ProposeRequest struct {
	Target                profile.Mode
	Note                  string
	AcknowledgedWouldDeny *int64
}

// Propose records a change. Off to Audit only is applied at once; every other
// move waits for a second person.
func (s *Service) Propose(ctx context.Context, actor string, request ProposeRequest) (Change, Preflight, error) {
	if !request.Target.Valid() {
		return Change{}, Preflight{}, ErrTargetInvalid
	}
	if s.lock {
		return Change{}, Preflight{}, ErrLocked
	}
	note := strings.TrimSpace(request.Note)
	if length := utf8.RuneCountInString(note); length < MinNote || length > MaxNote {
		return Change{}, Preflight{}, ErrNoteInvalid
	}
	state, err := s.ModeState(ctx)
	if err != nil {
		return Change{}, Preflight{}, err
	}
	from := effectiveMode(state)
	if request.Target == from {
		return Change{}, Preflight{}, ErrUnchanged
	}
	if state.Pending != nil {
		return Change{}, Preflight{}, ErrPendingExists
	}
	preflight := s.probes.Evaluate(ctx, from, request.Target)
	if preflight.Blocked {
		return Change{}, preflight, ErrPreflightBlocked
	}
	if err := checkAcknowledged(preflight, request.AcknowledgedWouldDeny); err != nil {
		return Change{}, preflight, err
	}
	revisionID := s.bootRevisionID
	fromRevision := revisionID
	if state.HasState {
		fromRevision = state.Stored.PolicyRevisionID
		// A console change never changes the revision (A2.6): the revision
		// the state names stays.
		revisionID = state.Stored.PolicyRevisionID
	}
	applyNow := from == profile.ModeOff && request.Target == profile.ModeAudit
	change, err := s.store.Create(ctx, NewChange{
		FromMode: from, ToMode: request.Target, FromRevisionID: fromRevision, ToRevisionID: revisionID,
		Note: note, Proposer: actor, PreflightDigest: preflight.Digest(), PreflightSummary: preflight.Summary(),
		AcknowledgedWouldDeny: request.AcknowledgedWouldDeny, ExpiresAt: s.now().Add(RequestTTL),
		ApplyNow: applyNow, Weakening: from.Weaker(request.Target),
	})
	return change, preflight, err
}

func checkAcknowledged(preflight Preflight, acknowledged *int64) error {
	if !preflight.AcknowledgementRequired {
		return nil
	}
	if acknowledged == nil || *acknowledged != preflight.WouldDenyCount {
		return ErrAcknowledgementRequired
	}
	return nil
}

// Confirm applies the waiting change. The preflight runs again; a result that
// differs from the one the change was proposed with is refused.
//
// The lock is checked here too: a change proposed before the deployment switched
// it on is still a change through the API. Decline and Cancel stay open.
func (s *Service) Confirm(ctx context.Context, actor, id string, acknowledged *int64) (Change, error) {
	if s.lock {
		return Change{}, ErrLocked
	}
	change, err := s.waiting(ctx, id)
	if err != nil {
		return Change{}, err
	}
	if change.ProposedBy == actor {
		return Change{}, ErrSamePerson
	}
	state, err := s.ModeState(ctx)
	if err != nil {
		return Change{}, err
	}
	preflight := s.probes.Evaluate(ctx, effectiveMode(state), change.ToMode)
	if preflight.Blocked {
		return Change{}, ErrPreflightBlocked
	}
	if err := checkAcknowledged(preflight, acknowledged); err != nil {
		return Change{}, err
	}
	digest := preflight.Digest()
	if effectiveMode(state) != change.FromMode {
		// The mode moved (a boot change): it is not the change the proposer
		// asked for.
		return Change{}, ErrPreflightChanged
	}
	// A rise is refused when a blocking check changed since the proposal. A
	// lowering is not: the way back must stay open, and the checks of a
	// lowering never block (A2.5). A secret store that went down after the
	// proposal is the very moment an operator steps back from Enforce; its
	// failure is recorded with the confirmation instead.
	rise := change.FromMode != change.ToMode && !change.FromMode.Weaker(change.ToMode)
	if rise && len(change.PreflightDigest) == len(digest) && string(change.PreflightDigest) != string(digest[:]) {
		return Change{}, ErrPreflightChanged
	}
	return s.store.Decide(ctx, Decision{
		ID: id, Outcome: OutcomeApplied, Actor: actor,
		PreflightDigest: preflight.Digest(), PreflightSummary: preflight.Summary(), AcknowledgedWouldDeny: acknowledged,
	})
}

// Decline ends the waiting change without applying it. The decliner is a
// second person: the proposer cancels instead.
func (s *Service) Decline(ctx context.Context, actor, id string) (Change, error) {
	change, err := s.waiting(ctx, id)
	if err != nil {
		return Change{}, err
	}
	if change.ProposedBy == actor {
		return Change{}, ErrSamePerson
	}
	return s.store.Decide(ctx, Decision{ID: id, Outcome: OutcomeDeclined, Actor: actor})
}

// Cancel withdraws the waiting change. Only its proposer may.
func (s *Service) Cancel(ctx context.Context, actor, id string) (Change, error) {
	change, err := s.waiting(ctx, id)
	if err != nil {
		return Change{}, err
	}
	if change.ProposedBy != actor {
		return Change{}, ErrProposerOnly
	}
	return s.store.Decide(ctx, Decision{ID: id, Outcome: OutcomeCancelled, Actor: actor})
}

// waiting reads a change that is still waiting. A change whose time ran out is
// ended first and reported as expired.
func (s *Service) waiting(ctx context.Context, id string) (Change, error) {
	if err := s.store.ExpireStale(ctx, s.now()); err != nil {
		return Change{}, err
	}
	change, err := s.store.Get(ctx, id)
	if err != nil {
		return Change{}, err
	}
	switch change.State {
	case "pending":
		return change, nil
	case "expired":
		return Change{}, ErrExpired
	}
	return Change{}, fmt.Errorf("%w: %s", ErrNotPending, change.State)
}
