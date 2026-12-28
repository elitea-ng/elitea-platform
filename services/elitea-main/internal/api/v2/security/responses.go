package security

// The security signal responses (ADR-0058 decision 5, stories E5.14a issue
// 2416 and E5.14b issue 2676): the throttles and approval escalations a
// rule or an operator started.
//
//	GET  /api/v2/console/security_signal_responses
//	     the active responses and those that ended in the last seven days
//	     (?state=active for the active ones only)
//	POST /api/v2/console/security_signal_responses/{response_id}:end
//	     end one early; a second end is 409
//
// Both are central: security.signals.review in the administration mode;
// under a break-glass elevation the end is `flag` (the action table). The
// list names the person by the subject surrogate, never a user id. The end
// deletes a throttle's governance entry and writes the end's signal and
// audit event (the engine).

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The response routes, relative to /api/v2/console.
const (
	AdminResponsesPath   = "/security_signal_responses"
	AdminResponseEndPath = "/security_signal_responses/{response_id}:end"
)

// ResponseStore lists and ends the responses (*ResponseService).
type ResponseStore interface {
	List(ctx context.Context, activeOnly bool) ([]response.View, error)
	End(ctx context.Context, id objectids.ObjectID, operatorID objectids.UserID) (response.Response, error)
}

// ResponseService is the production ResponseStore: the list reads the
// pool, the end runs through the engine.
type ResponseService struct {
	Pool   response.Querier
	Engine *response.Engine
	Now    func() time.Time
}

// List reads the responses.
func (s *ResponseService) List(ctx context.Context, activeOnly bool) ([]response.View, error) {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return response.List(ctx, s.Pool, activeOnly, now())
}

// End ends one response early.
func (s *ResponseService) End(ctx context.Context, id objectids.ObjectID, operatorID objectids.UserID) (response.Response, error) {
	return s.Engine.End(ctx, id, operatorID)
}

// ResponseView is one response (v2.yaml SecuritySignalResponse).
type ResponseView struct {
	ID       objectids.ObjectID `json:"id"`
	Kind     string             `json:"kind"`
	State    string             `json:"state"`
	Cause    string             `json:"cause"`
	RuleID   string             `json:"rule_id,omitempty"`
	SignalID string             `json:"signal_id"`
	// Subject is the restricted person's subject surrogate; null once the
	// account is erased.
	Subject        *string    `json:"subject"`
	RequestsPerMin *int64     `json:"requests_per_min"`
	StartedAt      time.Time  `json:"started_at"`
	ExpiresAt      time.Time  `json:"expires_at"`
	EndedAt        *time.Time `json:"ended_at"`
	EndedBy        *string    `json:"ended_by"`
	EndFailures    int        `json:"end_failures"`
}

// ResponseList is the list (v2.yaml SecuritySignalResponseList).
type ResponseList struct {
	Responses []ResponseView `json:"responses"`
}

// The states of a response.
const (
	ResponseActive = "active"
	ResponseEnded  = "ended"
)

func responseView(v response.View) ResponseView {
	out := ResponseView{
		ID: v.ID, Kind: v.Kind, State: ResponseActive, Cause: v.Cause, RuleID: v.RuleID, SignalID: v.CauseSignalID,
		StartedAt: v.StartedAt.UTC(), ExpiresAt: v.ExpiresAt.UTC(), EndFailures: v.EndFailures,
	}
	if v.TargetSubject != "" {
		s := v.TargetSubject
		out.Subject = &s
	}
	if v.RequestsPerMin > 0 {
		rpm := v.RequestsPerMin
		out.RequestsPerMin = &rpm
	}
	if v.EndedAt != nil {
		at := v.EndedAt.UTC()
		by := v.EndedBy
		out.State, out.EndedAt, out.EndedBy = ResponseEnded, &at, &by
	}
	return out
}

// ResponsesHandler serves the response routes.
type ResponsesHandler struct {
	store ResponseStore
}

// NewResponsesHandler builds the handler; a nil store answers 503.
func NewResponsesHandler(store ResponseStore) *ResponsesHandler {
	if s, ok := store.(*ResponseService); ok && (s == nil || s.Engine == nil || s.Pool == nil) {
		store = nil
	}
	return &ResponsesHandler{store: store}
}

// MountAdmin mounts both routes behind the review gate.
func (h *ResponsesHandler) MountAdmin(r chi.Router, review func(http.Handler) http.Handler) {
	r.With(review).Get(AdminResponsesPath, h.List)
	r.With(review).Post(AdminResponseEndPath, h.End)
}

// List answers the responses.
func (h *ResponsesHandler) List(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the security signal responses are not available")
		return
	}
	activeOnly := false
	switch r.URL.Query().Get("state") {
	case "":
	case ResponseActive:
		activeOnly = true
	default:
		apierr.WriteStatus(w, http.StatusBadRequest, "state must be active")
		return
	}
	views, err := h.store.List(r.Context(), activeOnly)
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal responses list failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read the security signal responses")
		return
	}
	out := ResponseList{Responses: make([]ResponseView, 0, len(views))}
	for _, v := range views {
		out.Responses = append(out.Responses, responseView(v))
	}
	writeJSON(w, http.StatusOK, out)
}

// End ends one response early.
func (h *ResponsesHandler) End(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the security signal responses are not available")
		return
	}
	principal, _ := auth.UserFromContext(r.Context())
	operator, ok := principal.OwningUserID()
	if !ok {
		apierr.WriteStatus(w, http.StatusUnauthorized, "ending a response needs a signed-in user")
		return
	}
	id, ok := objectids.Param[objectids.ObjectID](chi.URLParam(r, "response_id"))
	if !ok {
		apierr.WriteStatus(w, http.StatusNotFound, "security signal response not found")
		return
	}
	ended, err := h.store.End(r.Context(), id, operator)
	switch {
	case errors.Is(err, response.ErrNotFound):
		apierr.WriteStatus(w, http.StatusNotFound, "security signal response not found")
		return
	case errors.Is(err, response.ErrEnded):
		apierr.WriteStatus(w, http.StatusConflict, "the security signal response already ended")
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "security signal response end failed", "err", err, "response_id", id)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not end the security signal response")
		return
	}
	audit.Annotate(r.Context(), audit.Annotation{
		Action: "security_signal_response.ended", EntityType: "security_signal_response", EntityGUID: audit.GUID(ended.ID),
		EntityName: ended.Kind + " ended_by:" + ended.EndedBy,
	})
	view := response.View{
		ID: ended.ID, Kind: ended.Kind, Cause: ended.Cause, RuleID: ended.RuleID, CauseSignalID: ended.CauseEventID,
		RequestsPerMin: ended.RequestsPerMin, StartedAt: ended.StartedAt, ExpiresAt: ended.ExpiresAt,
		EndedAt: ended.EndedAt, EndedBy: ended.EndedBy, EndFailures: ended.EndFailures,
		TargetSubject: ended.TargetSubject,
	}
	writeJSON(w, http.StatusOK, responseView(view))
}
