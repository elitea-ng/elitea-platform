package adminaccess

// The start of an approved request (ADR-0059 decision 5, "Path 1: elevation
// while single sign-on works", steps 4 to 6; story R2.2c, issue 2597).
//
// A request (elevation_request.go) that a second person approved, or that
// approval-off approved on the path `self`, is started by its requester, in
// the browser session that asked, after a recent sign-in (the route checks
// that: apimw.RecentAuthentication). The start fills the start group of the
// row (started_at, expires_at) once; the trigger of shared 0280 freezes it.
// The expiry is computed HERE, from the start and the duration asked for,
// not at the approval.
//
// The row, its `started` event (R2.3) and the activation notice rows (R2.5a)
// are written under one savepoint: they commit together or not at all. The
// activation counter (R2.10a) counts it after the write.
//
// THE RULES, each checked here in the transaction:
//
//   - the request is the caller's own (another person's is "not found") and
//     its session is the caller's session (ErrElevationOtherSession);
//   - it is approved and not started; a denial, an expiry or an undecided
//     request is refused (ErrElevationNotApproved), a started one too
//     (ErrElevationAlreadyStarted);
//   - the approval is fresh: an approval older than the request lifetime
//     from its decision cannot start (ErrElevationApprovalExpired). The
//     reconciler of R2.16 cannot expire an approval (the decision is frozen),
//     so this bound is the only one;
//   - the person checks of the approval are repeated (requesterEligible):
//     unsuspended, a standing access.breakglass.request, the session live;
//   - a super_admin level still has an approver who holds the super_admin
//     permission through a standing role (ErrElevationApproverLevel);
//   - the session holds no other active elevation (ErrSessionAlreadyElevated),
//     under the session lock StartElevation takes.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// The refusals of a start.
var (
	// ErrElevationOtherSession: the request was made in another session of
	// the same person. The elevation binds the session that asked.
	ErrElevationOtherSession = errors.New("elevation start refused: the request was made in another session")
	// ErrElevationNotApproved: the request is undecided, denied or expired.
	ErrElevationNotApproved = errors.New("elevation start refused: the request is not approved")
	// ErrElevationAlreadyStarted: the request started already. There is no
	// extension and no second start.
	ErrElevationAlreadyStarted = errors.New("elevation start refused: the request started already")
	// ErrElevationApprovalExpired: the approval is older than the request
	// lifetime. The person makes a new request.
	ErrElevationApprovalExpired = errors.New("elevation start refused: the approval expired before the start")
	// ErrElevationNoNoticeWriter: no notice writer was composed.
	ErrElevationNoNoticeWriter = errors.New("elevation refused: no access notice writer")
)

// ElevationStartRequest is the start of an approved request.
type ElevationStartRequest struct {
	ID uuid.UUID
	// UserID is the caller: the requester.
	UserID objectids.UserID
	// BrowserSessionRef is the caller's session. It must be the session that
	// asked.
	BrowserSessionRef int64
	// RequestLifetime is the request lifetime of the break_glass section at
	// At: an approval older than this from its decision cannot start.
	RequestLifetime time.Duration
	// ApprovalOff is the EFFECTIVE approval policy at At
	// (BreakGlassPolicy.ApprovalRequired false). A self-approved request
	// (ElevationPathSelf) starts only while approval stays off: when an
	// administrator switches approval back on, a request that no one
	// approved cannot start. The zero value refuses it, so a caller that
	// does not read the policy fails closed.
	ApprovalOff bool
	// At is the start, from the caller's clock. Required.
	At time.Time
	// Source is the event's source ("" is the console); CorrelationID ties
	// it to the HTTP request.
	Source        string
	CorrelationID string
}

func (s ElevationStartRequest) validate() error {
	switch {
	case s.ID == uuid.Nil:
		return fmt.Errorf("%w: no request", ErrElevationInvalid)
	case s.BrowserSessionRef <= 0:
		return ErrElevationNoSession
	case !s.UserID.Valid():
		return fmt.Errorf("%w: a person is missing", ErrElevationInvalid)
	case s.At.IsZero():
		return ErrElevationNoTimestamp
	case s.RequestLifetime <= 0:
		return fmt.Errorf("%w: no request lifetime", ErrElevationInvalid)
	case s.Source != "" && !knownElevationSource(s.Source):
		return fmt.Errorf("%w: unknown event source %q", ErrElevationInvalid, s.Source)
	}
	return nil
}

// ElevationStarted is what StartApprovedElevation wrote.
type ElevationStarted struct {
	Elevation ElevationRecord
	// Notices is the number of activation notice rows written.
	Notices int
}

// StartApprovedElevation starts the approved request start.ID in the
// caller's transaction (see the file comment for the rules). appender writes
// the `started` event and notices the activation notice rows, both on tx and
// under one savepoint with the row: a failure of either leaves the request
// unstarted. Neither may be nil.
func StartApprovedElevation(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender, notices NoticeWriter,
	start ElevationStartRequest,
) (ElevationStarted, error) {
	if err := start.validate(); err != nil {
		return ElevationStarted{}, err
	}
	if appender == nil {
		return ElevationStarted{}, ErrElevationNoAppender
	}
	if notices == nil {
		return ElevationStarted{}, ErrElevationNoNoticeWriter
	}
	if tx == nil {
		return ElevationStarted{}, errors.New("start elevation: no transaction")
	}
	source := start.Source
	if source == "" {
		source = securityaudit.ElevationSourceConsole
	}
	at := start.At.UTC()
	// The session lock first, then the row: the order StartElevation and the
	// end paths of R2.11 take.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('admin_elevations:session:' || $1::bigint::text, 0))`,
		start.BrowserSessionRef); err != nil {
		return ElevationStarted{}, fmt.Errorf("start elevation: lock the session: %w", err)
	}
	request, err := scanElevation(tx.QueryRow(ctx, `
SELECT `+elevationColumns+` FROM elitea_auth.admin_elevations WHERE id = $1 FOR UPDATE`, start.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ElevationStarted{}, ErrElevationNotFound
	}
	if err != nil {
		return ElevationStarted{}, fmt.Errorf("start elevation: read the request: %w", err)
	}
	if err := startable(request, start, at); err != nil {
		return ElevationStarted{}, err
	}
	if err := requesterEligible(ctx, tx, request.UserID, request.BrowserSessionRef, at); err != nil {
		return ElevationStarted{}, err
	}
	var approverLevel, elevated bool
	var approver objectids.UserID
	if request.Path == ElevationPathApproved && request.Level == ElevationLevelSuperAdmin {
		approver = request.ApproverUserID
	}
	if err := tx.QueryRow(ctx, `
SELECT
    $1::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR EXISTS (
        SELECT 1 FROM public.auth_core__user account
        WHERE account.id = $1 AND account.suspended = false AND `+standingHolder("$2")+`),
    EXISTS (
        SELECT 1 FROM elitea_auth.admin_elevations
        WHERE browser_session_ref = $3
          AND started_at IS NOT NULL AND ended_at IS NULL AND expires_at > $4)`,
		approver, SuperAdminPermission, request.BrowserSessionRef, at).Scan(&approverLevel, &elevated); err != nil {
		return ElevationStarted{}, fmt.Errorf("start elevation: read the approver and the session: %w", err)
	}
	switch {
	case !approverLevel:
		return ElevationStarted{}, ErrElevationApproverLevel
	case elevated:
		return ElevationStarted{}, ErrSessionAlreadyElevated
	}
	var result ElevationStarted
	err = withSavepoint(ctx, tx, func(sp pgx.Tx) error {
		started, err := scanElevation(sp.QueryRow(ctx, `
UPDATE elitea_auth.admin_elevations
SET started_at = $2, expires_at = $2::timestamptz + make_interval(mins => duration_minutes)
WHERE id = $1 AND started_at IS NULL AND decision = 'approved'
RETURNING `+elevationColumns, request.ID, at))
		if err != nil {
			return fmt.Errorf("start elevation: %w", err)
		}
		if err := AppendElevationEvent(ctx, sp, appender, ElevationEvent{
			Action:            securityaudit.ElevationStarted,
			Source:            source,
			Elevation:         started,
			ActorUserID:       started.UserID,
			AuthenticationRef: sessionAuthenticationRef(started.BrowserSessionRef),
			CorrelationID:     start.CorrelationID,
		}); err != nil {
			return err
		}
		written, err := notices(ctx, sp, ElevationNotice{Kind: NoticeActivation, Elevation: started, At: at})
		if err != nil {
			return fmt.Errorf("start elevation: write the activation notices: %w", err)
		}
		result = ElevationStarted{Elevation: started, Notices: written}
		return nil
	})
	if err != nil {
		return ElevationStarted{}, err
	}
	countActivation(result.Elevation.Path)
	return result, nil
}

// startable checks the row against the start without the database.
func startable(request ElevationRecord, start ElevationStartRequest, at time.Time) error {
	switch {
	case request.RequesterUserID != start.UserID || request.UserID != start.UserID ||
		(request.Path != ElevationPathApproved && request.Path != ElevationPathSelf):
		// Another person's request, or a sealed elevation: nothing the
		// caller can start, and nothing to tell about it.
		return ErrElevationNotFound
	case request.BrowserSessionRef != start.BrowserSessionRef:
		return ErrElevationOtherSession
	case !request.StartedAt.IsZero():
		return ErrElevationAlreadyStarted
	case request.Decision != ElevationDecisionApproved:
		return ErrElevationNotApproved
	case request.Path == ElevationPathSelf && !start.ApprovalOff:
		// Approved by the policy of its request time only; the policy now
		// asks for an approver.
		return fmt.Errorf("%w: approval is required again, so a self-approved request cannot start", ErrElevationNotApproved)
	case request.Duration <= 0 || request.Level == "":
		// An approved request always has both (shared 0280); a row without
		// them cannot say what to start.
		return fmt.Errorf("%w: the request has no duration or level", ErrElevationInvalid)
	case !at.Before(request.DecidedAt.Add(start.RequestLifetime)):
		return ErrElevationApprovalExpired
	}
	return nil
}

// The refusals of an early end.
var (
	// ErrElevationEndForbidden: the caller is neither the holder nor a
	// holder of access.breakglass.approve through a standing role.
	ErrElevationEndForbidden = errors.New("elevation end refused: only the holder or an approver ends an elevation")
	// ErrElevationNotActive: the elevation is not active (it never started,
	// it ended, or it ran out; the reconciler records a run-out one).
	ErrElevationNotActive = errors.New("elevation end refused: the elevation is not active")
)

// ElevationEndRequest is an early end from the console: by the holder, or
// by a holder of access.breakglass.approve.
type ElevationEndRequest struct {
	ID uuid.UUID
	// ActorUserID is the caller.
	ActorUserID objectids.UserID
	// ActorSessionRef is the caller's browser session, recorded on the event.
	ActorSessionRef int64
	// At is the end, from the caller's clock. Required.
	At            time.Time
	CorrelationID string
	// SealedSessionRef is set when the caller is a sealed break-glass
	// session: its own browser session reference. A sealed session ends
	// ONLY the elevation bound to that reference, as the elevated person
	// (end reason `holder`); an approver's right does not apply to it, and
	// any other elevation is ErrElevationEndForbidden. Zero for every other
	// caller.
	SealedSessionRef int64
}

// EndElevationEarly ends the active elevation end.ID in the caller's
// transaction: with the end reason `holder` when the caller is the elevated
// person, `approver` when the caller holds access.breakglass.approve through
// a STANDING role (an elevation never counts towards it), and
// ErrElevationEndForbidden otherwise. An unknown id is ErrElevationNotFound,
// and one that is not active ErrElevationNotActive. EndElevation writes the
// end, its `ended` event and the move to review_pending.
func EndElevationEarly(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender, end ElevationEndRequest) (ElevationRecord, error) {
	switch {
	case end.ID == uuid.Nil:
		return ElevationRecord{}, ErrElevationNotFound
	case !end.ActorUserID.Valid():
		return ElevationRecord{}, fmt.Errorf("%w: no caller", ErrElevationInvalid)
	case end.At.IsZero():
		return ElevationRecord{}, ErrElevationNoTimestamp
	case appender == nil:
		return ElevationRecord{}, ErrElevationNoAppender
	case tx == nil:
		return ElevationRecord{}, errors.New("end elevation: no transaction")
	}
	at := end.At.UTC()
	current, err := scanElevation(tx.QueryRow(ctx, `
SELECT `+elevationColumns+` FROM elitea_auth.admin_elevations WHERE id = $1 FOR UPDATE`, end.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ElevationRecord{}, ErrElevationNotFound
	}
	if err != nil {
		return ElevationRecord{}, fmt.Errorf("end elevation: read it: %w", err)
	}
	if end.SealedSessionRef > 0 && !(current.Path == ElevationPathSealed &&
		current.BrowserSessionRef == end.SealedSessionRef && current.UserID == end.ActorUserID) {
		// A sealed session ends its own elevation and no other: who is not
		// the holder in this session learns nothing about the elevation.
		return ElevationRecord{}, ErrElevationEndForbidden
	}
	reason := ElevationEndHolder
	if current.UserID != end.ActorUserID {
		approver, err := HoldsStandingPermission(ctx, tx, end.ActorUserID, AccessBreakglassApprove)
		if err != nil {
			return ElevationRecord{}, fmt.Errorf("end elevation: %w", err)
		}
		if !approver {
			// Who cannot end it learns nothing about its state.
			return ElevationRecord{}, ErrElevationEndForbidden
		}
		reason = ElevationEndApprover
	}
	if !current.ActiveAt(at) {
		return current, ErrElevationNotActive
	}
	ended, changed, err := EndElevation(ctx, tx, appender, ElevationEnd{
		ID: current.ID, Reason: reason, At: at, ActorUserID: end.ActorUserID,
		Source: securityaudit.ElevationSourceConsole, AuthenticationRef: sessionAuthenticationRef(end.ActorSessionRef),
		CorrelationID: end.CorrelationID,
	})
	if err != nil {
		return ElevationRecord{}, err
	}
	if !changed {
		return ended, ErrElevationNotActive
	}
	return ended, nil
}
