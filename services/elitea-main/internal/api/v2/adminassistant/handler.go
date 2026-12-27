// Package adminassistant serves the console assistant's panel (ADR-0064
// section 4; issue 3831): the opening and the closing of the panel, and the
// events of the turns it starts.
//
// The routes sit in the console's own group, outside the project routes, and
// take a browser session only. The hidden project is resolved here on the
// server and is never named by a request, and a turn is readable by its own
// person only. Nothing here decides what the assistant may do: that is the
// executor's (adminmcp.Assistant), on every call.
package adminassistant

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
)

// Config is what the handler needs.
type Config struct {
	Pool *pgxpool.Pool
	// Settings answers the switches of agentic administration now.
	Settings func(context.Context) agenticadmin.State
	// Resolver answers the standing administration set of the person.
	Resolver auth.PermissionResolver
	// Recent is the zero value in production: the deployment's own limit.
	Recent apimw.RecentAuthentication
	// Audit records a refusal.
	Audit audit.Recorder
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Handler serves the panel routes.
type Handler struct{ cfg Config }

// New builds the handler.
func New(cfg Config) *Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Handler{cfg: cfg}
}

// PanelPath is the path of the panels below the console group.
const PanelPath = "/assistant/panels"

// Register mounts the panel routes.
func (h *Handler) Register(r chi.Router) {
	gated := r.With(apimw.NoStore, h.requireBrowser)
	gated.Post(PanelPath, h.Open)
	gated.Delete(PanelPath+"/{panelID}", h.Close)
}

// PanelResponse is the answer to an opened panel.
type PanelResponse struct {
	PanelID string `json:"panel_id"`
	// ExpiresAt is when the panel's grants end at the latest: fifteen minutes
	// after the opening, whatever happens to the turns.
	ExpiresAt time.Time `json:"expires_at"`
	// PersonalData says whether the assistant's reads may show personal data:
	// "shown" when its model is marked internal or external clients may read
	// it, "hidden" otherwise.
	PersonalData string `json:"personal_data"`
}

// requireBrowser admits a server-side browser session of a signed-in person and
// refuses everything else, a sealed session with its own answer.
func (h *Handler) requireBrowser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.UserFromContext(r.Context())
		if !ok {
			writeFault(w, http.StatusUnauthorized, faults.AdminMcpPlanBrowserOnly)
			return
		}
		credential := principal.Credential()
		switch {
		case credential.IsSealed():
			h.refuse(r, principal, "sealed_session")
			writeFault(w, http.StatusForbidden, faults.AdminAssistantSealedSession)
		case (credential.Kind == auth.CredentialKindSession || credential.Kind == auth.CredentialKindForm) && credential.BrowserSessionRef > 0:
			next.ServeHTTP(w, r)
		default:
			writeFault(w, http.StatusForbidden, faults.AdminMcpPlanBrowserOnly)
		}
	})
}

// Open opens the panel: the one place the sign-in check is made, once.
func (h *Handler) Open(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principal, _ := auth.UserFromContext(ctx)
	person, ok := principal.OwningUserID()
	if !ok || h.cfg.Settings == nil {
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	state := h.cfg.Settings(ctx)
	switch {
	case !state.Enabled || !state.AssistantEnabled || state.ForcedOff:
		h.refuse(r, principal, "switched_off")
		writeFault(w, http.StatusForbidden, faults.AdminAssistantSwitchedOff)
		return
	}
	if _, recent := h.cfg.Recent.Check(r); !recent {
		h.cfg.Recent.Refuse(w, r)
		return
	}
	if h.cfg.Pool == nil {
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	// A running elevation closes the assistant for the person; an answer that
	// cannot be read refuses.
	if elevated, err := adminaccess.ActiveElevation(ctx, h.cfg.Pool, person, h.cfg.Now()); err != nil || elevated {
		h.refuse(r, principal, "elevation_active")
		writeFault(w, http.StatusForbidden, faults.AdminAssistantElevationActive)
		return
	}
	standing, err := auth.ResolveStandingAdministration(ctx, h.cfg.Resolver, principal)
	switch {
	case errors.Is(err, auth.ErrPermissionDenied), err == nil && len(standing.Permissions) == 0:
		writeFault(w, http.StatusForbidden, faults.AdminPermissionNotHeld)
		return
	case err != nil:
		slog.ErrorContext(ctx, "console assistant: the standing set of the person could not be read", "error", err)
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	if _, ready, err := assistantproject.ID(ctx, h.cfg.Pool); err != nil || !ready {
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	panel, err := assistantgrant.OpenPanel(ctx, h.cfg.Pool, person, principal.Credential().BrowserSessionRef)
	if err != nil {
		slog.ErrorContext(ctx, "console assistant: the panel could not be opened", "error", err)
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	shown := "hidden"
	if state.AssistantModelInternal || state.PersonalDataExternal {
		shown = "shown"
	}
	writeJSON(w, http.StatusCreated, PanelResponse{PanelID: panel.ID, ExpiresAt: panel.Deadline(), PersonalData: shown})
}

// Close closes the panel of the caller and ends its grants. A panel that is
// closed already, and a panel of another person, answer the same 204.
func (h *Handler) Close(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principal, _ := auth.UserFromContext(ctx)
	person, ok := principal.OwningUserID()
	panelID := chi.URLParam(r, "panelID")
	if !ok || h.cfg.Pool == nil || !validUUID(panelID) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	err := pgx.BeginFunc(ctx, h.cfg.Pool, func(tx pgx.Tx) error {
		return assistantgrant.ClosePanel(ctx, tx, panelID, person, assistantgrant.PanelClose)
	})
	if err != nil {
		slog.ErrorContext(ctx, "console assistant: the panel could not be closed", "error", err)
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// refuse records the audit row of a refused opening.
func (h *Handler) refuse(r *http.Request, principal auth.User, reason string) {
	if h.cfg.Audit == nil {
		return
	}
	status, elapsed := int32(http.StatusForbidden), 0.0
	event := audit.Event{
		Timestamp: h.cfg.Now().UTC(), EventType: audit.EventTypeAPI,
		HTTPMethod: r.Method, HTTPRoute: r.URL.Path, StatusCode: &status, DurationMS: &elapsed, IsError: true,
		Action: "Console assistant panel refused: " + reason, EntityName: reason,
	}
	if person, ok := principal.OwningUserID(); ok {
		event.UserGUID = &person
	}
	h.cfg.Audit.Record(r.Context(), event)
}

func writeFault(w http.ResponseWriter, status int, code faults.Code) {
	writeJSON(w, status, map[string]string{"error": code.Sentence(), "code": string(code)})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func validUUID(text string) bool {
	parsed, err := uuid.Parse(text)
	return err == nil && parsed != uuid.Nil
}
