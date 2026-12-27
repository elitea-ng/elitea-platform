// Package safety serves the kill switch (ADR-0041 decision 1, issue #1493)
// on two browser-facing surfaces that share one handler:
//
//	GET|POST /api/v2/console/execution_suspensions
//	POST     /api/v2/console/execution_suspensions/{suspension_id}:resume
//	         the admin console, every scope; central safety.suspend
//	         (administration mode)
//	GET|POST /api/v2/elitea_core/execution_suspensions/prompt_lib/{projectID}
//	POST     /api/v2/elitea_core/execution_suspensions/prompt_lib/{projectID}/{suspension_id}:resume
//	         the agent page, agent and project scope of that project only;
//	         safety.suspend resolved in the project (the project admin)
//
// The router applies those gates. Every suspend and resume annotates the
// audit record the middleware writes to centry.audit_events
// (safety.suspension.created / safety.suspension.resumed).
package safety

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pathproject"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	safetyapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The route patterns, relative to their /api/v2/console and
// /api/v2/elitea_core groups.
const (
	AdminPath         = "/execution_suspensions"
	AdminResumePath   = "/execution_suspensions/{suspension_id}:resume"
	ProjectPath       = "/execution_suspensions/prompt_lib/{projectID}"
	ProjectResumePath = "/execution_suspensions/prompt_lib/{projectID}/{suspension_id}:resume"
)

// Audit actions.
const (
	AuditActionCreated = "safety.suspension.created"
	AuditActionResumed = "safety.suspension.resumed"
	// AuditActionResumeApproved is the first of two persons of a breaker
	// suspension at two_person.
	AuditActionResumeApproved = "safety.suspension.resume_approved"
)

// Service is *safetyapp.Service.
type Service interface {
	Create(ctx context.Context, actor safetyapp.Actor, request safetyapp.CreateRequest) (safetyapp.Suspension, error)
	Resume(ctx context.Context, actor safetyapp.Actor, request safetyapp.ResumeRequest) (safetyapp.Suspension, error)
	List(ctx context.Context, actor safetyapp.Actor, filter safetyapp.ListFilter) ([]safetyapp.Suspension, error)
}

var _ Service = (*safetyapp.Service)(nil)

// Handler serves both surfaces.
type Handler struct{ service Service }

// NewHandler builds the handler.
func NewHandler(service Service) (*Handler, error) {
	if service == nil {
		return nil, errors.New("the suspension service is required")
	}
	return &Handler{service: service}, nil
}

// Suspension is the wire shape.
type Suspension struct {
	ID            objectids.ObjectID       `json:"id"`
	Scope         string                   `json:"scope"`
	ProjectID     *objectids.ProjectID     `json:"project_id"`
	ApplicationID *objectids.ApplicationID `json:"application_id"`
	ToolkitType   *string                  `json:"toolkit_type"`
	Reason        string                   `json:"reason"`
	// ActorID is null when the system made the stop: the circuit breaker or
	// the scheduled self-test.
	ActorID        *objectids.UserID `json:"actor_id"`
	Source         string            `json:"source"`
	ResumeRequires string            `json:"resume_requires"`
	CreatedAt      time.Time         `json:"created_at"`
	CancelledRuns  int               `json:"cancelled_runs"`
	Active         bool              `json:"active"`
	ResumedAt      *time.Time        `json:"resumed_at"`
	ResumedBy      *objectids.UserID `json:"resumed_by"`
	ResumeReason   *string           `json:"resume_reason"`
	// Breaker is what the circuit breaker recorded about its trip (the
	// rule and the observed values); null for every other source.
	Breaker *BreakerDetail `json:"breaker"`
	// ResumeApprovedBy and ResumeApprovedAt are the first of the two
	// platform administrators a breaker suspension at two_person needs.
	ResumeApprovedBy *objectids.UserID `json:"resume_approved_by"`
	ResumeApprovedAt *time.Time        `json:"resume_approved_at"`
}

// BreakerDetail is a breaker suspension's record of its trip.
type BreakerDetail struct {
	Rule          string  `json:"rule"`
	Observed      float64 `json:"observed"`
	Threshold     float64 `json:"threshold"`
	Unit          string  `json:"unit"`
	Tier          string  `json:"tier,omitempty"`
	WindowRuns    *int64  `json:"window_runs,omitempty"`
	FailedRuns    *int64  `json:"failed_runs,omitempty"`
	WindowSeconds *int64  `json:"window_seconds,omitempty"`
	ToolName      *string `json:"tool_name,omitempty"`
	ExecutionID   *string `json:"execution_id,omitempty"`
}

// breakerDetail reads the stored detail of a breaker suspension.
func breakerDetail(s safetyapp.Suspension) *BreakerDetail {
	if s.Source != safetyapp.SourceBreaker || s.Detail == nil {
		return nil
	}
	text := func(key string) string {
		value, _ := s.Detail[key].(string)
		return value
	}
	num := func(key string) float64 {
		value, _ := s.Detail[key].(float64)
		return value
	}
	whole := func(key string) *int64 {
		value, ok := s.Detail[key].(float64)
		if !ok {
			return nil
		}
		n := int64(value)
		return &n
	}
	optional := func(key string) *string {
		if value := text(key); value != "" {
			return &value
		}
		return nil
	}
	return &BreakerDetail{
		Rule: text("rule"), Observed: num("observed"), Threshold: num("threshold"), Unit: text("unit"),
		Tier: text("tier"), WindowRuns: whole("window_runs"), FailedRuns: whole("failed_runs"),
		WindowSeconds: whole("window_seconds"), ToolName: optional("tool_name"), ExecutionID: optional("execution_id"),
	}
}

func wire(s safetyapp.Suspension) Suspension {
	out := Suspension{
		ID: s.ID, Scope: string(s.Target.Scope), Reason: s.Reason,
		Source: string(s.Source), ResumeRequires: string(s.ResumeRequires), CreatedAt: s.CreatedAt,
		CancelledRuns: s.CancelledRuns, Active: s.Active(), ResumedAt: s.ResumedAt, ResumedBy: s.ResumedBy,
		Breaker: breakerDetail(s), ResumeApprovedBy: s.ResumeApprovedBy, ResumeApprovedAt: s.ResumeApprovedAt,
	}
	if s.ActorID.Valid() {
		actor := s.ActorID
		out.ActorID = &actor
	}
	switch s.Target.Scope {
	case safetyapp.ScopeProject:
		id := s.Target.ProjectID
		out.ProjectID = &id
	case safetyapp.ScopeAgent:
		project := s.Target.ProjectID
		app := s.Target.ApplicationID
		out.ProjectID, out.ApplicationID = &project, &app
	case safetyapp.ScopeToolkitType:
		toolkit := s.Target.ToolkitType
		out.ToolkitType = &toolkit
	}
	if s.ResumeReason != "" {
		reason := s.ResumeReason
		out.ResumeReason = &reason
	}
	return out
}

type createBody struct {
	Scope          string                   `json:"scope"`
	ProjectID      *objectids.ProjectID     `json:"project_id"`
	ApplicationID  *objectids.ApplicationID `json:"application_id"`
	ToolkitType    string                   `json:"toolkit_type"`
	Reason         string                   `json:"reason"`
	ResumeRequires string                   `json:"resume_requires"`
	Confirm        string                   `json:"confirm"`
}

// projectCreateBody is createBody without project_id: the project surface
// takes the project from the path and refuses one in the body.
type projectCreateBody struct {
	Scope          string                   `json:"scope"`
	ApplicationID  *objectids.ApplicationID `json:"application_id"`
	ToolkitType    string                   `json:"toolkit_type"`
	Reason         string                   `json:"reason"`
	ResumeRequires string                   `json:"resume_requires"`
	Confirm        string                   `json:"confirm"`
}

type resumeBody struct {
	Reason string `json:"reason"`
}

// AdminList lists suspensions: ?active=true for the active ones only,
// ?project_id= for one project's.
func (h *Handler) AdminList(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.actor(w, r, objectids.ProjectID{})
	if !ok {
		return
	}
	filter, ok := listFilter(w, r)
	if !ok {
		return
	}
	if raw := r.URL.Query().Get("project_id"); raw != "" {
		id, ok := objectids.Param[objectids.ProjectID](raw)
		if !ok {
			// Not a GUID: it names no project, so nothing is listed, as for a
			// GUID nobody has.
			writeJSON(w, http.StatusOK, map[string]any{"suspensions": []Suspension{}})
			return
		}
		filter.ProjectID = id
	}
	h.list(w, r, actor, filter)
}

// ProjectList lists one project's agent and project suspensions.
func (h *Handler) ProjectList(w http.ResponseWriter, r *http.Request) {
	projectID, ok := pathProject(w, r)
	if !ok {
		return
	}
	actor, ok := h.actor(w, r, projectID)
	if !ok {
		return
	}
	filter, ok := listFilter(w, r)
	if !ok {
		return
	}
	h.list(w, r, actor, filter)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request, actor safetyapp.Actor, filter safetyapp.ListFilter) {
	rows, err := h.service.List(r.Context(), actor, filter)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	out := make([]Suspension, 0, len(rows))
	for _, row := range rows {
		out = append(out, wire(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"suspensions": out})
}

// AdminCreate suspends any scope.
func (h *Handler) AdminCreate(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.actor(w, r, objectids.ProjectID{})
	if !ok {
		return
	}
	var body createBody
	if !decodeCreate(w, r, &body) {
		return
	}
	h.create(w, r, actor, body)
}

// ProjectCreate suspends one agent of the project, or the whole project.
func (h *Handler) ProjectCreate(w http.ResponseWriter, r *http.Request) {
	projectID, ok := pathProject(w, r)
	if !ok {
		return
	}
	actor, ok := h.actor(w, r, projectID)
	if !ok {
		return
	}
	var body projectCreateBody
	if !decodeCreate(w, r, &body) {
		return
	}
	h.create(w, r, actor, createBody{
		Scope: body.Scope, ApplicationID: body.ApplicationID, ToolkitType: body.ToolkitType,
		Reason: body.Reason, ResumeRequires: body.ResumeRequires, Confirm: body.Confirm,
	})
}

// decodeCreate reads one strict create body, or answers 400.
func decodeCreate(w http.ResponseWriter, r *http.Request, body any) bool {
	decoder := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(body); err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request, actor safetyapp.Actor, body createBody) {
	target := safetyapp.Target{Scope: safetyapp.Scope(body.Scope), ToolkitType: body.ToolkitType}
	if body.ProjectID != nil {
		target.ProjectID = *body.ProjectID
	}
	if body.ApplicationID != nil {
		target.ApplicationID = *body.ApplicationID
	}
	if !actor.PlatformAdmin {
		// The project surface: the project is the path's.
		target.ProjectID = actor.ProjectID
	}
	if target.Scope == safetyapp.ScopeAgent && !target.ApplicationID.Valid() {
		// The synthetic agent (the zero ids) is the self-test's; no caller sets it.
		apierr.WriteStatus(w, http.StatusBadRequest, "an agent suspension needs application_id")
		return
	}
	created, err := h.service.Create(r.Context(), actor, safetyapp.CreateRequest{
		Target: target, Reason: body.Reason,
		ResumeRequires: safetyapp.ResumeRequirement(body.ResumeRequires), Confirmation: body.Confirm,
	})
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	annotate(r.Context(), AuditActionCreated, created)
	writeJSON(w, http.StatusCreated, wire(created))
}

// AdminResume resumes any suspension the resume rule lets the caller.
func (h *Handler) AdminResume(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.actor(w, r, objectids.ProjectID{})
	if !ok {
		return
	}
	h.resume(w, r, actor)
}

// ProjectResume resumes one of the project's agent or project suspensions.
func (h *Handler) ProjectResume(w http.ResponseWriter, r *http.Request) {
	projectID, ok := pathProject(w, r)
	if !ok {
		return
	}
	actor, ok := h.actor(w, r, projectID)
	if !ok {
		return
	}
	h.resume(w, r, actor)
}

func (h *Handler) resume(w http.ResponseWriter, r *http.Request, actor safetyapp.Actor) {
	// An id that is not a GUID is the zero id: no suspension has it.
	id, _ := objectids.Param[objectids.ObjectID](chi.URLParam(r, "suspension_id"))
	var body resumeBody
	if r.ContentLength != 0 {
		decoder := json.NewDecoder(io.LimitReader(r.Body, 4<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	resumed, err := h.service.Resume(r.Context(), actor, safetyapp.ResumeRequest{ID: id, Reason: body.Reason})
	if errors.Is(err, safetyapp.ErrResumeApprovalRecorded) {
		// The first of two platform administrators: the suspension stays
		// active until a different one resumes it.
		annotate(r.Context(), AuditActionResumeApproved, resumed)
		writeJSON(w, http.StatusAccepted, wire(resumed))
		return
	}
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	annotate(r.Context(), AuditActionResumed, resumed)
	writeJSON(w, http.StatusOK, wire(resumed))
}

// actor is the signed-in caller on the surface: projectID 0 is the admin
// surface, a project id the project surface.
func (h *Handler) actor(w http.ResponseWriter, r *http.Request, projectID objectids.ProjectID) (safetyapp.Actor, bool) {
	if h == nil || h.service == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return safetyapp.Actor{}, false
	}
	principal, _ := auth.UserFromContext(r.Context())
	userID, ok := principal.OwningUserID()
	if !ok {
		apierr.WriteStatus(w, http.StatusUnauthorized, "the change needs a signed-in user")
		return safetyapp.Actor{}, false
	}
	return safetyapp.Actor{UserID: userID, PlatformAdmin: projectID.IsZero(), ProjectID: projectID}, true
}

func pathProject(_ http.ResponseWriter, r *http.Request) (objectids.ProjectID, bool) {
	// Not a GUID: a project nobody has (never the zero id, the admin surface).
	return pathproject.Of(chi.URLParam(r, "projectID")), true
}

func listFilter(w http.ResponseWriter, r *http.Request) (safetyapp.ListFilter, bool) {
	filter := safetyapp.ListFilter{}
	switch r.URL.Query().Get("active") {
	case "", "false":
	case "true":
		filter.ActiveOnly = true
	default:
		apierr.WriteStatus(w, http.StatusBadRequest, "active must be true or false")
		return filter, false
	}
	return filter, true
}

// annotate names the suspension in the audit record of the request.
func annotate(ctx context.Context, action string, s safetyapp.Suspension) {
	id := s.ID
	annotation := audit.Annotation{
		Action:     action,
		EntityType: "execution_suspension",
		EntityGUID: audit.GUID(id),
		EntityName: string(s.Target.Scope),
	}
	if key := s.Target.Key(); key != "" {
		annotation.EntityName += ":" + key
	}
	if s.Target.Scope.ProjectScoped() && s.Target.ProjectID.Valid() {
		project := s.Target.ProjectID
		annotation.ProjectID = &project
	}
	audit.Annotate(ctx, annotation)
}

func writeError(ctx context.Context, w http.ResponseWriter, err error) {
	var already *safetyapp.AlreadySuspendedError
	switch {
	case errors.As(err, &already):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":      "an active suspension already covers this target",
			"code":       "already_suspended",
			"suspension": wire(already.Existing),
		})
	case errors.Is(err, safetyapp.ErrInvalidTarget):
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid suspension: check the scope, its key and the reason")
	case errors.Is(err, safetyapp.ErrConfirmationRequired):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "a platform stop needs \"confirm\": \"STOP\"",
			"code":  "confirmation_required",
		})
	case errors.Is(err, safetyapp.ErrScopeForbidden):
		apierr.WriteStatus(w, http.StatusForbidden, "this surface may not suspend that scope")
	case errors.Is(err, safetyapp.ErrSecondPersonRequired):
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "you recorded the first approval; a different platform administrator must resume this suspension",
			"code":  "second_person_required",
		})
	case errors.Is(err, safetyapp.ErrResumeForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "the suspension's resume rule does not let this caller resume it",
			"code":  "resume_forbidden",
		})
	case errors.Is(err, safetyapp.ErrNotFound):
		apierr.WriteStatus(w, http.StatusNotFound, "suspension not found")
	case errors.Is(err, safetyapp.ErrNotActive):
		apierr.WriteStatus(w, http.StatusConflict, "the suspension was already resumed")
	default:
		slog.ErrorContext(ctx, "execution suspension", "error", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read or save the suspension")
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
