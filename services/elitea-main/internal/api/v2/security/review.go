package security

// The triage of a security signal (ADR-0058 decision 9, story E5.5a, issue
// 2407): its review state and the responses a reviewer can take from it.
//
//	PUT  /api/v2/admin/security_signals/{signal_id}/review
//	     set the state (acknowledged, resolved, false_positive) with a
//	     reason code and an optional note
//	POST /api/v2/admin/security_signals/{signal_id}/actions/{action}
//	     suspend_agent, open_user or false_positive
//
// Both are central: security.signals.review in the administration mode
// (shared 0327); under a break-glass elevation they are `flag` (decision 8
// rule 7, the action table). suspend_agent ALSO needs safety.suspend,
// checked here through the central resolver: a reviewer without it gets
// 403 and nothing is suspended. The suspension is the kill switch's own
// (safetyapp.Service.Create, scope agent) and names the signal in its
// reason.
//
// Each review or action appends one row to
// elitea_runtime.security_signal_reviews (shared 0361); the newest row is
// the signal's state, and a signal with none is `new`. The admin audit row
// of the request names the signal (its ledger id and event id), the state
// and the reason code. It never holds the note: the note is free text, at
// most 500 characters, with no control characters, and the form tells the
// reviewer to write no personal data in it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	safetyapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The triage routes, relative to /api/v2/admin.
const (
	AdminReviewPath = "/security_signals/{signal_id}/review"
	AdminActionPath = "/security_signals/{signal_id}/actions/{action}"
)

// PermissionReview gates both routes (shared 0327).
const PermissionReview = adminaccess.SecuritySignalsReview

// The triage states. New is the state of a signal with no review row.
const (
	TriageNew           = "new"
	TriageAcknowledged  = "acknowledged"
	TriageResolved      = "resolved"
	TriageFalsePositive = "false_positive"
)

// TriageStates are every state a signal may be in.
var TriageStates = []string{TriageNew, TriageAcknowledged, TriageResolved, TriageFalsePositive}

// TriageOpen is a list filter, not a state: a signal still to deal with,
// new or acknowledged (the open figures of the overview count the same).
const TriageOpen = "open"

// TriageFilters are the values the list's triage_state filter takes: open
// and each state.
var TriageFilters = append([]string{TriageOpen}, TriageStates...)

// reviewStates are the states a review may set.
var reviewStates = []string{TriageAcknowledged, TriageResolved, TriageFalsePositive}

// ReasonCodes are the reasons of a review (the CHECK of shared 0361).
var ReasonCodes = []string{"expected_activity", "test_traffic", "detector_error", "confirmed_abuse", "other"}

// The response actions.
const (
	ActionSuspendAgent  = "suspend_agent"
	ActionOpenUser      = "open_user"
	ActionFalsePositive = "false_positive"
)

// Actions are every response action.
var Actions = []string{ActionSuspendAgent, ActionOpenUser, ActionFalsePositive}

// MaxNoteLength bounds a note, in characters (the CHECK of shared 0361).
const MaxNoteLength = 500

// The audit actions of the two routes.
const (
	AuditActionReviewed = "security_signal.reviewed"
	// AuditActionPrefix is followed by the action name.
	AuditActionPrefix = "security_signal.action."
)

// ReviewedSignal is what a review reads of the ledger row.
type ReviewedSignal struct {
	ID      int64
	EventID string
	// ProjectID is the partition; 0 is the platform.
	ProjectID int64
	// AgentID is the agent the signal names (the ledger's agent_id or
	// actor_agent_id); 0 when none.
	AgentID int64
	// NamesPerson is true when the signal's actor or target is a person.
	NamesPerson bool
}

// NewReview is one row to append.
type NewReview struct {
	Signal ReviewedSignal
	// State is the state to set; empty keeps the current one (acknowledged
	// when the signal is new): an action that is not a state change.
	State        string
	ReasonCode   string
	Note         string
	Action       string
	SuspensionID int64
	ReviewerID   int64
}

// Review is one stored review row as the API returns it (v2.yaml
// SecuritySignalReview). It names no reviewer.
type Review struct {
	SignalID     string  `json:"signal_id"`
	State        string  `json:"state"`
	ReasonCode   *string `json:"reason_code"`
	Note         *string `json:"note"`
	Action       *string `json:"action"`
	SuspensionID *int64  `json:"suspension_id"`
	CreatedAt    string  `json:"created_at"`
}

// ReviewStore reads the signal and appends the review rows.
type ReviewStore interface {
	// ReviewedSignal reads one signal of any partition by its event id;
	// ErrNotFound when there is none.
	ReviewedSignal(ctx context.Context, eventID string) (ReviewedSignal, error)
	// AppendReview appends one row and returns it.
	AppendReview(ctx context.Context, review NewReview) (Review, error)
}

// Suspender is the kill switch. *safetyapp.Service implements it.
type Suspender interface {
	Create(ctx context.Context, actor safetyapp.Actor, request safetyapp.CreateRequest) (safetyapp.Suspension, error)
}

// HoldsCentral answers whether the request's caller holds a permission
// centrally (apimw.HoldsPermissionIn over the administration mode, with no
// project).
type HoldsCentral func(r *http.Request, projectID string) (bool, error)

// ReviewHandler serves the triage routes.
type ReviewHandler struct {
	store      ReviewStore
	suspender  Suspender
	canSuspend HoldsCentral
}

// NewReviewHandler builds the handler. A nil store answers 503; a nil
// suspender or check refuses suspend_agent with 503.
func NewReviewHandler(store ReviewStore, suspender Suspender, canSuspend HoldsCentral) *ReviewHandler {
	if p, ok := store.(*PostgresStore); ok && p == nil {
		store = nil
	}
	if s, ok := suspender.(*safetyapp.Service); ok && s == nil {
		suspender = nil
	}
	return &ReviewHandler{store: store, suspender: suspender, canSuspend: canSuspend}
}

// MountAdmin mounts both routes behind the review gate.
func (h *ReviewHandler) MountAdmin(r chi.Router, review func(http.Handler) http.Handler) {
	r.With(review).Put(AdminReviewPath, h.SetReview)
	r.With(review).Post(AdminActionPath, h.Act)
}

// ReviewRequest is the body of a review (v2.yaml SecuritySignalReviewRequest).
type ReviewRequest struct {
	State      string `json:"state"`
	ReasonCode string `json:"reason_code"`
	Note       string `json:"note"`
}

// ActionRequest is the optional body of an action (v2.yaml
// SecuritySignalActionRequest).
type ActionRequest struct {
	ReasonCode string `json:"reason_code"`
	Note       string `json:"note"`
}

// SetReview sets the state of one signal.
func (h *ReviewHandler) SetReview(w http.ResponseWriter, r *http.Request) {
	signal, reviewer, ok := h.begin(w, r)
	if !ok {
		return
	}
	var body ReviewRequest
	if !decodeReviewBody(w, r, &body, true) {
		return
	}
	if !slices.Contains(reviewStates, body.State) {
		apierr.WriteStatus(w, http.StatusBadRequest, "state must be one of acknowledged, resolved, false_positive")
		return
	}
	if !slices.Contains(ReasonCodes, body.ReasonCode) {
		apierr.WriteStatus(w, http.StatusBadRequest, "reason_code must be one of expected_activity, test_traffic, detector_error, confirmed_abuse, other")
		return
	}
	if msg := checkNote(body.Note); msg != "" {
		apierr.WriteStatus(w, http.StatusBadRequest, msg)
		return
	}
	h.append(w, r, AuditActionReviewed, NewReview{
		Signal: signal, State: body.State, ReasonCode: body.ReasonCode, Note: body.Note, ReviewerID: reviewer,
	})
}

// Act runs one response action on a signal.
func (h *ReviewHandler) Act(w http.ResponseWriter, r *http.Request) {
	action := chi.URLParam(r, "action")
	if !slices.Contains(Actions, action) {
		apierr.WriteStatus(w, http.StatusNotFound, "no such security signal action")
		return
	}
	signal, reviewer, ok := h.begin(w, r)
	if !ok {
		return
	}
	var body ActionRequest
	if !decodeReviewBody(w, r, &body, false) {
		return
	}
	if body.ReasonCode != "" && !slices.Contains(ReasonCodes, body.ReasonCode) {
		apierr.WriteStatus(w, http.StatusBadRequest, "reason_code must be one of expected_activity, test_traffic, detector_error, confirmed_abuse, other")
		return
	}
	if msg := checkNote(body.Note); msg != "" {
		apierr.WriteStatus(w, http.StatusBadRequest, msg)
		return
	}
	review := NewReview{Signal: signal, ReasonCode: body.ReasonCode, Note: body.Note, Action: action, ReviewerID: reviewer}
	switch action {
	case ActionFalsePositive:
		review.State = TriageFalsePositive
	case ActionOpenUser:
		// The record itself is opened through the audited re-identification
		// (E7.3); this row says a reviewer went there from the signal.
		if !signal.NamesPerson {
			apierr.WriteStatus(w, http.StatusConflict, "the security signal names no person")
			return
		}
	case ActionSuspendAgent:
		id, ok := h.suspend(w, r, signal, reviewer)
		if !ok {
			return
		}
		review.SuspensionID = id
	}
	h.append(w, r, AuditActionPrefix+action, review)
}

// suspensionReason is the reason a suspension made from a signal's review
// records; it also tells a retry that suspension apart from any other.
func suspensionReason(signal ReviewedSignal) string {
	return fmt.Sprintf("Suspended from the review of security signal %s", signal.EventID)
}

// suspend suspends the signal's agent through the kill switch. The caller
// must also hold safety.suspend.
func (h *ReviewHandler) suspend(w http.ResponseWriter, r *http.Request, signal ReviewedSignal, reviewer int64) (int64, bool) {
	if h.suspender == nil || h.canSuspend == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the kill switch is not available")
		return 0, false
	}
	held, err := h.canSuspend(r, "")
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal suspend: permission check failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not check the permission to suspend")
		return 0, false
	}
	if !held {
		apierr.WriteStatus(w, http.StatusForbidden, "suspending an agent also needs the safety.suspend permission")
		return 0, false
	}
	if signal.AgentID <= 0 || signal.ProjectID <= 0 {
		apierr.WriteStatus(w, http.StatusConflict, "the security signal names no agent")
		return 0, false
	}
	reason := suspensionReason(signal)
	created, err := h.suspender.Create(r.Context(), safetyapp.Actor{UserID: reviewer, PlatformAdmin: true}, safetyapp.CreateRequest{
		Target: safetyapp.Target{Scope: safetyapp.ScopeAgent, ProjectID: signal.ProjectID, ApplicationID: signal.AgentID},
		Reason: reason,
	})
	var already *safetyapp.AlreadySuspendedError
	switch {
	case errors.As(err, &already) && already.Existing.ID > 0 && already.Existing.Reason == reason:
		// A suspension made from this signal's review is still active: the
		// suspension stood and its review row was not stored (the write
		// failed), so the retry records the row against it.
		return already.Existing.ID, true
	case errors.As(err, &already):
		apierr.WriteStatus(w, http.StatusConflict, "an active suspension already covers this agent")
		return 0, false
	case errors.Is(err, safetyapp.ErrInvalidTarget):
		apierr.WriteStatus(w, http.StatusConflict, "the security signal's agent cannot be suspended")
		return 0, false
	case err != nil:
		slog.ErrorContext(r.Context(), "security signal suspend failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not suspend the agent")
		return 0, false
	}
	return created.ID, true
}

// begin checks the handler, the caller and the signal.
func (h *ReviewHandler) begin(w http.ResponseWriter, r *http.Request) (ReviewedSignal, int64, bool) {
	if h == nil || h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return ReviewedSignal{}, 0, false
	}
	principal, _ := auth.UserFromContext(r.Context())
	reviewer, ok := principal.OwningUserID()
	if !ok || reviewer > math.MaxInt32 {
		apierr.WriteStatus(w, http.StatusUnauthorized, "a review needs a signed-in user")
		return ReviewedSignal{}, 0, false
	}
	id, err := uuid.Parse(chi.URLParam(r, "signal_id"))
	if err != nil {
		apierr.WriteStatus(w, http.StatusNotFound, "security signal not found")
		return ReviewedSignal{}, 0, false
	}
	signal, err := h.store.ReviewedSignal(r.Context(), id.String())
	if errors.Is(err, ErrNotFound) {
		apierr.WriteStatus(w, http.StatusNotFound, "security signal not found")
		return ReviewedSignal{}, 0, false
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal review: read failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read the security signal")
		return ReviewedSignal{}, 0, false
	}
	return signal, reviewer, true
}

// append stores the row, annotates the audit row and answers.
func (h *ReviewHandler) append(w http.ResponseWriter, r *http.Request, auditAction string, review NewReview) {
	stored, err := h.store.AppendReview(r.Context(), review)
	if err != nil {
		// A suspension made for this row stands; a retry of the action
		// records the row against it (suspend).
		slog.ErrorContext(r.Context(), "security signal review: write failed", "err", err,
			"action", review.Action, "suspension_id", review.SuspensionID)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not store the review")
		return
	}
	annotateReview(r.Context(), auditAction, review.Signal, stored)
	writeJSON(w, http.StatusOK, stored)
}

// annotateReview names the signal, the state and the reason code in the
// audit row of the request. Never the note.
func annotateReview(ctx context.Context, action string, signal ReviewedSignal, stored Review) {
	id := signal.ID
	annotation := audit.Annotation{
		Action:     action,
		EntityType: "security_signal",
		EntityID:   &id,
		EntityName: signal.EventID + " state:" + stored.State,
	}
	if stored.ReasonCode != nil {
		annotation.ReasonCode = *stored.ReasonCode
	}
	if signal.ProjectID > 0 {
		project := signal.ProjectID
		annotation.ProjectID = &project
	}
	audit.Annotate(ctx, annotation)
}

// checkNote returns why a note is refused, or "".
func checkNote(note string) string {
	if !utf8.ValidString(note) {
		return "note must be UTF-8 text"
	}
	if utf8.RuneCountInString(note) > MaxNoteLength {
		return fmt.Sprintf("note must be at most %d characters", MaxNoteLength)
	}
	if strings.ContainsFunc(note, unicode.IsControl) {
		return "note must hold no control characters"
	}
	return ""
}

// maxReviewBody bounds a request body: a note of 500 characters of up to 4
// bytes, with room for the other fields.
const maxReviewBody = 4096

// decodeReviewBody reads a JSON body; required says whether an empty body is
// refused.
func decodeReviewBody(w http.ResponseWriter, r *http.Request, into any, required bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReviewBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(into)
	if errors.Is(err, io.EOF) && !required {
		return true
	}
	if err == nil {
		// One JSON object and nothing after it.
		if extra := dec.Decode(new(json.RawMessage)); !errors.Is(extra, io.EOF) {
			err = errors.New("data after the JSON object")
		}
	}
	if err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}
