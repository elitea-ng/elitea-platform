// Package projectchatdiscovery serves a project's own Auto-discovery switch
// (ADR-0080) on the project settings page:
//
//	GET|PUT /api/v2/elitea_core/project_chat_discovery/prompt_lib/{projectID}
//
// Any member reads it (models.project_context.view); only the project
// administrator writes it (models.project_settings.edit, through the same
// project gate as the cloud executor switch). The router applies those gates;
// the handler decodes and maps errors. The PUT body is {"enabled": true or
// false}. A project with no stored value is on.
package projectchatdiscovery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// ProjectPath is the route pattern, relative to /api/v2/elitea_core.
const ProjectPath = "/project_chat_discovery/prompt_lib/{projectID}"

// Switch is *chatdiscoveryapp.Gate.
type Switch interface {
	State(ctx context.Context, projectID objectids.ProjectID) (chatdiscoveryapp.ProjectState, error)
	Set(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, enabled bool) (chatdiscoveryapp.ProjectState, error)
}

var _ Switch = (*chatdiscoveryapp.Gate)(nil)

// Handler serves the route pair. A nil Switch answers 503.
type Handler struct{ projectSwitch Switch }

// NewHandler is the handler over projectSwitch.
func NewHandler(projectSwitch Switch) *Handler { return &Handler{projectSwitch: projectSwitch} }

// Get answers the project's switch.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	state, err := h.projectSwitch.State(r.Context(), projectID)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

// Put stores the project's value. The caller is the write's actor: the
// configuration lifecycle event records who changed the switch, as a write
// through the configurations API does.
func (h *Handler) Put(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	principal, _ := auth.UserFromContext(r.Context())
	actorID, ok := principal.OwningUserID()
	if !ok {
		apierr.WriteStatus(w, http.StatusUnauthorized, "the change needs a signed-in user")
		return
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return
	}
	raw, present := body["enabled"]
	if !present || len(body) != 1 {
		apierr.WriteStatus(w, http.StatusBadRequest, "the body is {\"enabled\": true or false}")
		return
	}
	var enabled *bool
	if err := json.Unmarshal(raw, &enabled); err != nil || enabled == nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "enabled must be true or false")
		return
	}
	state, err := h.projectSwitch.Set(r.Context(), projectID, actorID, *enabled)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (h *Handler) project(w http.ResponseWriter, r *http.Request) (objectids.ProjectID, bool) {
	if h.projectSwitch == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return objectids.ProjectID{}, false
	}
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		apierr.WriteStatus(w, http.StatusNotFound, "project not found")
		return objectids.ProjectID{}, false
	}
	return projectID, true
}

func writeError(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, chatdiscoveryapp.ErrProjectNotFound) {
		apierr.WriteStatus(w, http.StatusNotFound, "project not found")
		return
	}
	slog.ErrorContext(ctx, "project chat discovery switch", "error", err)
	apierr.WriteStatus(w, http.StatusInternalServerError, "could not read or save the Auto-discovery setting")
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
