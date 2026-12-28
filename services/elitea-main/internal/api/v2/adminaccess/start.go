package adminaccess

// The start and the end of an elevation (ADR-0059 decision 5, "Path 1"
// steps 4 to 6; story R2.2c, issue 2597):
//
//	POST /api/v2/console/access/elevations/{elevationID}/start  start an approved request
//	POST /api/v2/console/access/elevations/{elevationID}/end    end an active elevation early
//
// The rules of the ledger (registry.StartApprovedElevation,
// registry.EndElevationEarly) are checked in the transaction. This file adds
// what only the request knows:
//
//   - THE CREDENTIAL FIRST, as on the request routes: only a browser session
//     of the kind `session` or `form` with a server-side row reaches a gate.
//   - A RECENT SIGN-IN for the start: the session's proven authentication
//     time within the re-authentication window of the break_glass section
//     (default and maximum 15 minutes). Otherwise 401
//     `reauthentication_required` with the headers of
//     apimw.RecentAuthentication, from which the console starts the
//     re-authentication (`max_age` for OIDC, ForceAuthn for SAML, the
//     password for Form).
//   - the provisional grants on (R2.12): a start while their table is not
//     there yet answers 503, because a role given under the elevation would
//     have nowhere to be recorded.
//
// The router mounts the two routes only when every control of
// api.ElevationStartControls is composed (WithStarts is then called).

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The routes, relative to the /api/v2/console group.
const (
	ElevationStartPath = "/access/elevations/{elevationID}/start"
	ElevationEndPath   = "/access/elevations/{elevationID}/end"
)

// The stable codes of the start and the end (v2.yaml ElevationRefusal).
const (
	CodeElevationOtherSession    = "elevation_other_session"
	CodeElevationNotApproved     = "elevation_not_approved"
	CodeElevationAlreadyStarted  = "elevation_already_started"
	CodeElevationApprovalExpired = "elevation_approval_expired"
	CodeElevationSessionElevated = "elevation_session_elevated"
	CodeElevationNotActive       = "elevation_not_active"
	CodeElevationEndForbidden    = "elevation_end_forbidden"
)

// ElevationStartStore runs the start and the end. *PostgresElevationStarts is
// the production one.
type ElevationStartStore interface {
	Start(ctx context.Context, start registry.ElevationStartRequest) (registry.ElevationStarted, error)
	End(ctx context.Context, end registry.ElevationEndRequest) (registry.ElevationRecord, error)
}

// PostgresElevationStarts is the ElevationStartStore over the ledger.
type PostgresElevationStarts struct {
	pool     *pgxpool.Pool
	appender securityaudit.Appender
	notices  registry.NoticeWriter
}

// NewPostgresElevationStarts returns the store. A nil appender or notice
// writer fails every start (registry.StartApprovedElevation).
func NewPostgresElevationStarts(pool *pgxpool.Pool, appender securityaudit.Appender, notices registry.NoticeWriter) *PostgresElevationStarts {
	return &PostgresElevationStarts{pool: pool, appender: appender, notices: notices}
}

// Start implements ElevationStartStore: one transaction for the row, its
// event and its notice rows.
func (p *PostgresElevationStarts) Start(ctx context.Context, start registry.ElevationStartRequest) (registry.ElevationStarted, error) {
	var started registry.ElevationStarted
	err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		var err error
		started, err = registry.StartApprovedElevation(ctx, tx, p.appender, p.notices, start)
		return err
	})
	return started, err
}

// End implements ElevationStartStore.
func (p *PostgresElevationStarts) End(ctx context.Context, end registry.ElevationEndRequest) (registry.ElevationRecord, error) {
	var ended registry.ElevationRecord
	err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		var err error
		ended, err = registry.EndElevationEarly(ctx, tx, p.appender, end)
		return err
	})
	return ended, err
}

// WithStarts adds the start and the end. provisional reports whether the
// provisional grants are on (provisionalgrants.Enabled). Without a call,
// Register mounts neither route.
func (h *ElevationsHandler) WithStarts(store ElevationStartStore, provisional func() bool) *ElevationsHandler {
	h.starts, h.provisional = store, provisional
	return h
}

// registerStarts mounts the start behind gates.Request and the end behind
// gates.End, each after the credential check.
func (h *ElevationsHandler) registerStarts(r chi.Router, gates ElevationGates) {
	if h.starts == nil || h.provisional == nil || gates.End == nil {
		return
	}
	r.With(RequireElevationCredential, gates.Request).Post(ElevationStartPath, h.Start)
	r.With(endAdmission(gates.End)).Post(ElevationEndPath, h.End)
}

// sealedEndCredentialAdmitted reports whether a credential is a sealed
// session with a server-side row: the one other kind that may call the end
// route, for its own elevation only (see End).
func sealedEndCredentialAdmitted(credential auth.Credential) bool {
	return credential.Kind == auth.CredentialKindSealed && credential.BrowserSessionRef > 0
}

// endAdmission is the admission of the end route. A browser session of the
// kind `session` or `form` goes through the credential check and the route
// gate, as before. A sealed session holds no role of the person (the reserved
// account holds none at all), so the permission gate cannot decide for it:
// it is let through to the handler, which lets it end the elevation bound to
// its own session and no other, after the cross-site write check that a
// cookie-authenticated write gets on the browser routes
// (apimw.BrowserWriteOrigin). Every other credential is refused as on the
// other elevation routes.
func endAdmission(gate func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		ordinary := RequireElevationCredential(gate(next))
		sealed := apimw.BrowserWriteOrigin(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if principal, ok := auth.UserFromContext(r.Context()); ok && sealedEndCredentialAdmitted(principal.Credential()) {
				sealed.ServeHTTP(w, r)
				return
			}
			ordinary.ServeHTTP(w, r)
		})
	}
}

// Start starts the caller's approved request in the caller's session.
func (h *ElevationsHandler) Start(w http.ResponseWriter, r *http.Request) {
	principal, actor, ok := h.caller(w, r)
	if !ok {
		return
	}
	if h.starts == nil || h.provisional == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the elevation start is not configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "elevationID"))
	if err != nil {
		writeElevationRefusal(w, http.StatusNotFound, CodeElevationNotFound, "no such elevation request")
		return
	}
	settings, ok := h.readSettings(w, r)
	if !ok {
		return
	}
	recent := apimw.RecentAuthentication{MaxAge: settings.Reauthentication, Now: h.now}
	if _, ok := recent.Check(r); !ok {
		recent.Refuse(w, r)
		return
	}
	if !h.provisional() {
		apierr.WriteStatus(w, http.StatusServiceUnavailable,
			"an elevation cannot start before the provisional grants are available; retry after the migrations")
		return
	}
	now := h.now().UTC()
	started, err := h.starts.Start(r.Context(), registry.ElevationStartRequest{
		ID:                id,
		UserID:            actor,
		BrowserSessionRef: principal.BrowserSessionRef,
		RequestLifetime:   settings.RequestLifetime,
		ApprovalOff:       !settings.At(now).ApprovalRequired,
		At:                now,
		CorrelationID:     correlationID(r.Context()),
	})
	if err != nil {
		h.writeStartError(w, r, err)
		return
	}
	view, ok := h.views(w, r, []registry.ElevationRecord{started.Elevation}, now, settings.RequestLifetime,
		func(registry.ElevationRecord) bool { return true })
	if !ok {
		return
	}
	writeElevationJSON(w, http.StatusOK, view[0])
}

// End ends an active elevation: the holder's own, or anyone's for a holder
// of access.breakglass.approve through a standing role.
//
// A sealed session ends the elevation it runs on, as its holder, and no
// other: the ledger refuses an elevation bound to another session with 403
// elevation_end_forbidden. The end revokes the sealed session row with it, so
// the answer clears the sealed cookie and the person is signed out.
func (h *ElevationsHandler) End(w http.ResponseWriter, r *http.Request) {
	principal, actor, ok := h.callerAdmitting(w, r, func(c auth.Credential) bool {
		return ElevationCredentialAdmitted(c) || sealedEndCredentialAdmitted(c)
	})
	if !ok {
		return
	}
	sealed := sealedEndCredentialAdmitted(principal.Credential())
	if h.starts == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the elevation end is not configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "elevationID"))
	if err != nil {
		writeElevationRefusal(w, http.StatusNotFound, CodeElevationNotFound, "no such elevation")
		return
	}
	settings, ok := h.readSettings(w, r)
	if !ok {
		return
	}
	now := h.now().UTC()
	var sealedRef int64
	if sealed {
		sealedRef = principal.BrowserSessionRef
	}
	ended, err := h.starts.End(r.Context(), registry.ElevationEndRequest{
		ID:               id,
		ActorUserID:      actor,
		ActorSessionRef:  principal.BrowserSessionRef,
		At:               now,
		CorrelationID:    correlationID(r.Context()),
		SealedSessionRef: sealedRef,
	})
	if err != nil {
		h.writeStartError(w, r, err)
		return
	}
	if sealed {
		// The session ended with its elevation: its cookie goes too.
		browsersession.ClearSealedCookie(w)
	}
	// The reason text follows the History rule: the requester, the holder,
	// the approver of this request, and a holder of access.breakglass.review
	// read it. Another approver who ends the elevation does not.
	reviewer := false
	if ended.RequesterUserID != actor && ended.UserID != actor && ended.ApproverUserID != actor {
		if reviewer, err = h.store.HoldsStanding(r.Context(), actor, registry.AccessBreakglassReview); err != nil {
			h.writeReadError(w, r, err)
			return
		}
	}
	view, ok := h.views(w, r, []registry.ElevationRecord{ended}, now, settings.RequestLifetime,
		func(e registry.ElevationRecord) bool {
			return reviewer || e.RequesterUserID == actor || e.UserID == actor || e.ApproverUserID == actor
		})
	if !ok {
		return
	}
	writeElevationJSON(w, http.StatusOK, view[0])
}

// writeStartError maps the refusals of the start and the end, then the
// ledger's shared ones.
func (h *ElevationsHandler) writeStartError(w http.ResponseWriter, r *http.Request, err error) {
	for _, refusal := range []struct {
		err     error
		status  int
		code    string
		message string
	}{
		{registry.ErrElevationOtherSession, http.StatusForbidden, CodeElevationOtherSession,
			"start the elevation in the session that requested it"},
		{registry.ErrElevationNotApproved, http.StatusConflict, CodeElevationNotApproved, "the request is not approved"},
		{registry.ErrElevationAlreadyStarted, http.StatusConflict, CodeElevationAlreadyStarted,
			"the request started already; more time is a new request after this one ends"},
		{registry.ErrElevationApprovalExpired, http.StatusGone, CodeElevationApprovalExpired,
			"the approval expired before the start; make a new request"},
		{registry.ErrSessionAlreadyElevated, http.StatusConflict, CodeElevationSessionElevated,
			"this session holds an active elevation already"},
		{registry.ErrElevationApproverLevel, http.StatusForbidden, CodeElevationApproverNotEligible,
			"the approver no longer holds the level of the approval; make a new request"},
		{registry.ErrElevationNotActive, http.StatusConflict, CodeElevationNotActive, "the elevation is not active"},
		{registry.ErrElevationEndForbidden, http.StatusForbidden, CodeElevationEndForbidden,
			"only the holder or a holder of access.breakglass.approve ends an elevation"},
		{registry.ErrElevationNotFound, http.StatusNotFound, CodeElevationNotFound, "no such elevation"},
	} {
		if errors.Is(err, refusal.err) {
			writeElevationRefusal(w, refusal.status, refusal.code, refusal.message)
			return
		}
	}
	if errors.Is(err, registry.ErrElevationNoAppender) || errors.Is(err, registry.ErrElevationNoNoticeWriter) {
		h.writeReadError(w, r, fmt.Errorf("the elevation start is not composed: %w", err))
		return
	}
	h.writeLedgerError(w, r, err)
}
