// Package credentialgovernance serves the runtime mode of credential
// governance (ADR-0039 Amendment 2, A2.5 to A2.8):
//
//	GET  /api/v2/console/credential_governance
//	GET  /api/v2/console/credential_governance/preflight?target_mode=
//	GET  /api/v2/console/credential_governance/changes
//	POST /api/v2/console/credential_governance/changes
//	POST /api/v2/console/credential_governance/changes/{id}:confirm|:decline|:cancel
//	GET  /api/v2/console/credential_governance/would_deny
//
// router.go mounts these only when RouterConfig.CredentialGovernanceAdmin is
// set, which the composition root does only with the governance flag on; with
// it unset the paths answer like any unknown route. The permission gates live
// in router.go (central administration-mode permissions). The action table
// rows of the four POST routes say `token: never`, so a personal access token
// and an admin MCP session are refused by the admission layer before a handler
// runs: only a signed-in console session changes the mode. The reads have no
// action row and follow the permission alone.
package credentialgovernance

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/modechange"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Permissions this surface is gated on (seeded by shared 0404).
const (
	PermissionModeManage  = adminaccess.CredentialGovernanceModeManage
	PermissionModeApprove = adminaccess.CredentialGovernanceModeApprove
)

const (
	maxBodyBytes = 8 << 10
	defaultLimit = 50
	maxLimit     = 200
)

// Service is the decision surface (*modechange.Service).
type Service interface {
	ModeState(ctx context.Context) (modechange.State, error)
	Locked() bool
	Preflight(ctx context.Context, target profile.Mode) (modechange.Preflight, error)
	History(ctx context.Context, limit, offset int) ([]modechange.Change, int64, error)
	Propose(ctx context.Context, actor string, request modechange.ProposeRequest) (modechange.Change, modechange.Preflight, error)
	Confirm(ctx context.Context, actor, id string, acknowledged *int64) (modechange.Change, error)
	Decline(ctx context.Context, actor, id string) (modechange.Change, error)
	Cancel(ctx context.Context, actor, id string) (modechange.Change, error)
}

var _ Service = (*modechange.Service)(nil)

// WouldDenyReader reads the would-deny aggregate (*repos.CredentialWouldDenyStore).
type WouldDenyReader interface {
	List(ctx context.Context, filter repos.WouldDenyFilter) (repos.WouldDenyPage, error)
}

// RunCounts reads the in-flight counts the state shows.
type RunCounts interface {
	GovernedRunsInFlight(ctx context.Context) (int64, error)
}

// Handler serves the routes.
type Handler struct {
	service   Service
	wouldDeny WouldDenyReader
	runs      RunCounts
	// ignoredEnv names the mode variables a stored mode makes inert (the boot
	// plan's ModeBoot.Ignored): names only, never values.
	ignoredEnv []string
	now        func() time.Time
	logger     *slog.Logger
}

// New builds the handler. wouldDeny and runs may be nil: the state then omits
// the counts.
func New(service Service, wouldDeny WouldDenyReader, runs RunCounts, ignoredEnv []string) (*Handler, error) {
	if service == nil {
		return nil, errors.New("credential governance admin: a service is required")
	}
	return &Handler{service: service, wouldDeny: wouldDeny, runs: runs, ignoredEnv: append([]string(nil), ignoredEnv...),
		now: func() time.Time { return time.Now().UTC() }, logger: slog.Default()}, nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// actor is the resolved user id the permission gate stamped. A caller with no
// resolved user is refused.
func actor(w http.ResponseWriter, r *http.Request) (string, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		apierr.Write(w, apierr.Unauthorized("authentication required"))
		return "", false
	}
	if user.UserID == "" {
		apierr.Write(w, apierr.Forbidden("a signed-in user is required"))
		return "", false
	}
	return user.UserID, true
}

// refuse maps a refusal of the use case to its registered code.
func (h *Handler) refuse(w http.ResponseWriter, r *http.Request, err error) {
	for _, known := range []struct {
		err    error
		status int
		code   faults.Code
	}{
		{modechange.ErrLocked, http.StatusConflict, faults.CredentialGovernanceModeLocked},
		{modechange.ErrUnchanged, http.StatusConflict, faults.CredentialGovernanceModeUnchanged},
		{modechange.ErrNoteInvalid, http.StatusBadRequest, faults.CredentialGovernanceNoteInvalid},
		{modechange.ErrPendingExists, http.StatusConflict, faults.CredentialGovernanceChangePending},
		{modechange.ErrPreflightBlocked, http.StatusConflict, faults.CredentialGovernancePreflightBlocked},
		{modechange.ErrPreflightChanged, http.StatusConflict, faults.CredentialGovernancePreflightChanged},
		{modechange.ErrAcknowledgementRequired, http.StatusConflict, faults.CredentialGovernanceAcknowledgementRequired},
		{modechange.ErrSamePerson, http.StatusForbidden, faults.CredentialGovernanceSamePerson},
		{modechange.ErrNotPending, http.StatusConflict, faults.CredentialGovernanceChangeNotPending},
		{modechange.ErrExpired, http.StatusConflict, faults.CredentialGovernanceChangeExpired},
		{modechange.ErrNotFound, http.StatusNotFound, faults.CredentialGovernanceChangeNotFound},
		{modechange.ErrProposerOnly, http.StatusForbidden, faults.CredentialGovernanceProposerOnly},
		{modechange.ErrTargetInvalid, http.StatusBadRequest, faults.CredentialGovernanceTargetInvalid},
	} {
		if errors.Is(err, known.err) {
			httperr.Write(w, r, h.logger, known.status, faults.New(known.code, err))
			return
		}
	}
	httperr.Write(w, r, h.logger, http.StatusInternalServerError, faults.Unexpected(err))
}

// Change is one change of the history, or the waiting request.
type Change struct {
	ID                    string     `json:"id"`
	Seq                   int64      `json:"seq"`
	FromMode              string     `json:"from_mode,omitempty"`
	ToMode                string     `json:"to_mode"`
	FromRevisionID        string     `json:"from_revision_id,omitempty"`
	ToRevisionID          string     `json:"to_revision_id"`
	Note                  string     `json:"note"`
	ProposedBy            string     `json:"proposed_by"`
	ConfirmedBy           string     `json:"confirmed_by,omitempty"`
	Source                string     `json:"source"`
	State                 string     `json:"state"`
	PreflightSummary      string     `json:"preflight_summary,omitempty"`
	AcknowledgedWouldDeny *int64     `json:"acknowledged_would_deny_count,omitempty"`
	AuditChainPosition    *int64     `json:"audit_chain_position,omitempty"`
	ProposedAt            time.Time  `json:"proposed_at"`
	DecidedAt             *time.Time `json:"decided_at,omitempty"`
	ExpiresAt             *time.Time `json:"expires_at,omitempty"`
}

func change(c modechange.Change) Change {
	out := Change{
		ID: c.ID, Seq: c.Seq, FromMode: string(c.FromMode), ToMode: string(c.ToMode), FromRevisionID: c.FromRevisionID,
		ToRevisionID: c.ToRevisionID, Note: c.Note, ProposedBy: c.ProposedBy, ConfirmedBy: c.ConfirmedBy, Source: c.Source,
		State: c.State, PreflightSummary: c.PreflightSummary, AcknowledgedWouldDeny: c.AcknowledgedWouldDeny,
		AuditChainPosition: c.AuditChainPosition, ProposedAt: c.ProposedAt.UTC(),
	}
	if c.DecidedAt != nil {
		t := c.DecidedAt.UTC()
		out.DecidedAt = &t
	}
	if c.ExpiresAt != nil {
		t := c.ExpiresAt.UTC()
		out.ExpiresAt = &t
	}
	return out
}

// State is what the Overview shows.
type State struct {
	// Mode is the effective mode: the stored one, or enforce when none is
	// readable. Stored is false when the database holds no state row.
	Mode             string `json:"mode"`
	Stored           bool   `json:"stored"`
	PolicyRevisionID string `json:"policy_revision_id,omitempty"`
	Version          int64  `json:"version"`
	LastChangeID     string `json:"last_change_id,omitempty"`
	// Locked is true when the deployment refuses a change through the API.
	Locked bool `json:"locked"`
	// IgnoredEnvironment names the mode variables a stored mode makes inert.
	IgnoredEnvironment []string `json:"ignored_environment"`
	Pending            *Change  `json:"pending,omitempty"`
	// GovernedRunsInFlight is omitted when it could not be read.
	GovernedRunsInFlight *int64 `json:"governed_runs_in_flight,omitempty"`
	// WouldDenyRecent is the number of would-deny groups seen in the last 7 days.
	WouldDenyRecent *int64 `json:"would_deny_recent,omitempty"`
}

// GetState serves GET: the mode, the revision, the lock and the waiting change.
func (h *Handler) GetState(w http.ResponseWriter, r *http.Request) {
	state, err := h.service.ModeState(r.Context())
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	out := State{Mode: string(profile.ModeEnforce), Locked: h.service.Locked(), IgnoredEnvironment: append([]string{}, h.ignoredEnv...)}
	if state.HasState && state.Stored.Mode.Valid() {
		out.Mode, out.Stored = string(state.Stored.Mode), true
		out.PolicyRevisionID, out.Version, out.LastChangeID = state.Stored.PolicyRevisionID, state.Stored.Version, state.Stored.LastChangeID
	}
	if state.Pending != nil {
		pending := change(*state.Pending)
		out.Pending = &pending
	}
	if h.runs != nil {
		if n, err := h.runs.GovernedRunsInFlight(r.Context()); err == nil {
			out.GovernedRunsInFlight = &n
		}
	}
	if h.wouldDeny != nil {
		if page, err := h.wouldDeny.List(r.Context(), repos.WouldDenyFilter{Since: h.now().Add(-modechange.WouldDenyWindow), Limit: 1}); err == nil {
			out.WouldDenyRecent = &page.Total
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// Check is one line of the preflight.
type Check struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Blocking bool   `json:"blocking"`
	Count    *int64 `json:"count,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// Preflight is the checks for a move to a target mode.
type Preflight struct {
	FromMode                string    `json:"from_mode"`
	TargetMode              string    `json:"target_mode"`
	Blocked                 bool      `json:"blocked"`
	Checks                  []Check   `json:"checks"`
	WouldDenyCount          int64     `json:"would_deny_count"`
	AcknowledgementRequired bool      `json:"acknowledgement_required"`
	GeneratedAt             time.Time `json:"generated_at"`
}

func preflight(p modechange.Preflight) Preflight {
	out := Preflight{
		FromMode: string(p.From), TargetMode: string(p.Target), Blocked: p.Blocked, Checks: make([]Check, 0, len(p.Checks)),
		WouldDenyCount: p.WouldDenyCount, AcknowledgementRequired: p.AcknowledgementRequired, GeneratedAt: p.GeneratedAt.UTC(),
	}
	for _, c := range p.Checks {
		out.Checks = append(out.Checks, Check{ID: c.ID, Status: string(c.Status), Blocking: c.Blocking, Count: c.Count, Detail: c.Detail})
	}
	return out
}

// GetPreflight serves GET preflight?target_mode=: the checks of a move to the
// target, which the console shows before the person proposes or confirms.
func (h *Handler) GetPreflight(w http.ResponseWriter, r *http.Request) {
	result, err := h.service.Preflight(r.Context(), profile.Mode(r.URL.Query().Get("target_mode")))
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, preflight(result))
}

// ChangeList is a page of the history.
type ChangeList struct {
	Changes []Change `json:"changes"`
	Total   int64    `json:"total"`
	Limit   int      `json:"limit"`
	Offset  int      `json:"offset"`
}

func page(r *http.Request) (limit, offset int, err error) {
	limit = defaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil || limit < 1 || limit > maxLimit {
			return 0, 0, apierr.BadRequest("limit must be between 1 and " + strconv.Itoa(maxLimit))
		}
	}
	if raw := r.URL.Query().Get("offset"); raw != "" {
		if offset, err = strconv.Atoi(raw); err != nil || offset < 0 {
			return 0, 0, apierr.BadRequest("offset must not be negative")
		}
	}
	return limit, offset, nil
}

// ListChanges serves GET changes: the history, newest first, with its total.
func (h *Handler) ListChanges(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := page(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	changes, total, err := h.service.History(r.Context(), limit, offset)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	out := ChangeList{Changes: make([]Change, 0, len(changes)), Total: total, Limit: limit, Offset: offset}
	for _, c := range changes {
		out.Changes = append(out.Changes, change(c))
	}
	writeJSON(w, http.StatusOK, out)
}

type proposeBody struct {
	TargetMode                 string `json:"target_mode"`
	Note                       string `json:"note"`
	AcknowledgedWouldDenyCount *int64 `json:"acknowledged_would_deny_count"`
}

type confirmBody struct {
	AcknowledgedWouldDenyCount *int64 `json:"acknowledged_would_deny_count"`
}

func decode(r *http.Request, into any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return apierr.BadRequest("the body could not be read")
	}
	if len(body) > maxBodyBytes {
		return apierr.BadRequest("the body is too large")
	}
	if len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, into); err != nil {
		return apierr.BadRequest("the body is not valid JSON")
	}
	return nil
}

// Proposed is the answer of a proposal: the change, and the preflight it was
// checked with.
type Proposed struct {
	Change    Change    `json:"change"`
	Preflight Preflight `json:"preflight"`
}

// Propose serves POST changes. Off to Audit only applies at once; every other
// move waits for a second person.
func (h *Handler) Propose(w http.ResponseWriter, r *http.Request) {
	user, ok := actor(w, r)
	if !ok {
		return
	}
	var body proposeBody
	if err := decode(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	created, result, err := h.service.Propose(r.Context(), user, modechange.ProposeRequest{
		Target: profile.Mode(body.TargetMode), Note: body.Note, AcknowledgedWouldDeny: body.AcknowledgedWouldDenyCount,
	})
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, Proposed{Change: change(created), Preflight: preflight(result)})
}

// Confirm serves POST changes/{id}:confirm.
func (h *Handler) Confirm(w http.ResponseWriter, r *http.Request) {
	user, ok := actor(w, r)
	if !ok {
		return
	}
	var body confirmBody
	if err := decode(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}
	applied, err := h.service.Confirm(r.Context(), user, chi.URLParam(r, "id"), body.AcknowledgedWouldDenyCount)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, change(applied))
}

// Decline serves POST changes/{id}:decline.
func (h *Handler) Decline(w http.ResponseWriter, r *http.Request) {
	user, ok := actor(w, r)
	if !ok {
		return
	}
	declined, err := h.service.Decline(r.Context(), user, chi.URLParam(r, "id"))
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, change(declined))
}

// Cancel serves POST changes/{id}:cancel.
func (h *Handler) Cancel(w http.ResponseWriter, r *http.Request) {
	user, ok := actor(w, r)
	if !ok {
		return
	}
	cancelled, err := h.service.Cancel(r.Context(), user, chi.URLParam(r, "id"))
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, change(cancelled))
}

// WouldDeny is one aggregate row: something Enforce would have refused.
type WouldDeny struct {
	TenantProjectID      objectids.ProjectID            `json:"project_id"`
	ApplicationVersionID objectids.ApplicationVersionID `json:"application_version_id"`
	ToolkitID            objectids.ToolkitID            `json:"toolkit_id,omitzero"`
	Reasons              []string                       `json:"reasons"`
	FirstSeen            time.Time                      `json:"first_seen"`
	LastSeen             time.Time                      `json:"last_seen"`
	Occurrences          int64                          `json:"occurrences"`
	LastExecutionID      string                         `json:"last_execution_id,omitempty"`
}

// WouldDenyList is a page of would-deny rows with the count of rows per reason
// across the whole filter.
type WouldDenyList struct {
	WouldDeny   []WouldDeny      `json:"would_deny"`
	Total       int64            `json:"total"`
	ReasonCount map[string]int64 `json:"reason_count"`
	Limit       int              `json:"limit"`
	Offset      int              `json:"offset"`
}

// ListWouldDeny serves GET would_deny. Filters: reason, project_id, since
// (RFC 3339). The default window is the last 7 days.
func (h *Handler) ListWouldDeny(w http.ResponseWriter, r *http.Request) {
	if h.wouldDeny == nil {
		apierr.Write(w, apierr.NotImplemented("the would-deny list is not available"))
		return
	}
	limit, offset, err := page(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	filter := repos.WouldDenyFilter{Reason: r.URL.Query().Get("reason"), Limit: limit, Offset: offset, Since: h.now().Add(-modechange.WouldDenyWindow)}
	if raw := r.URL.Query().Get("project_id"); raw != "" {
		project, parseErr := objectids.ParseProjectID(raw)
		if parseErr != nil || !project.Valid() {
			// Not a project GUID answers like an unknown GUID: nothing (guide 14.4).
			writeJSON(w, http.StatusOK, WouldDenyList{WouldDeny: []WouldDeny{}, ReasonCount: map[string]int64{}, Limit: limit, Offset: offset})
			return
		}
		filter.TenantProjectID = project
	}
	if raw := r.URL.Query().Get("since"); raw != "" {
		if filter.Since, err = time.Parse(time.RFC3339, raw); err != nil {
			apierr.Write(w, apierr.BadRequest("since must be an RFC 3339 time"))
			return
		}
	}
	found, err := h.wouldDeny.List(r.Context(), filter)
	if err != nil {
		httperr.Write(w, r, h.logger, http.StatusInternalServerError, faults.Unexpected(err))
		return
	}
	out := WouldDenyList{WouldDeny: make([]WouldDeny, 0, len(found.Rows)), Total: found.Total, ReasonCount: found.ReasonCount, Limit: limit, Offset: offset}
	for _, row := range found.Rows {
		out.WouldDeny = append(out.WouldDeny, WouldDeny{
			TenantProjectID:      row.TenantProjectID,
			ApplicationVersionID: row.ApplicationVersionID,
			ToolkitID:            row.ToolkitID,
			Reasons:              row.Reasons, FirstSeen: row.FirstSeen.UTC(), LastSeen: row.LastSeen.UTC(), Occurrences: row.Occurrences,
			LastExecutionID: row.LastExecutionID,
		})
	}
	writeJSON(w, http.StatusOK, out)
}
