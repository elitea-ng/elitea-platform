// Package chattemplates serves a project's chat templates (issue 4237): list,
// save, edit and delete up to five saved sets of chat participants, one of
// which can be the default.
//
// WHO MAY DO WHAT. The router gates the routes: any member who can read the
// project reads the list (a new chat of any member may use the default), and
// the writes take the project settings permission, so only the people who may
// change the project's settings change its templates. The gate is the router's;
// this package never widens it.
//
// A TEMPLATE ADDS NO CAPABILITY. It names participants by id. The web applies
// the default template to a new chat by adding each participant through the
// ordinary participant routes under the opener's own permissions, so a
// participant the opener may not use is left out there; nothing here decides
// who may use what. A save only checks that every participant exists in the
// project (or in the public catalogue, for an agent or a pipeline).
package chattemplates

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chattemplates"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The route patterns, relative to the /api/v2/elitea_core group. They follow
// the first platform's path, so a client written for it keeps working.
const (
	TemplatesPath = "/chat_templates/prompt_lib/{projectID}/templates"
	TemplatePath  = "/chat_templates/prompt_lib/{projectID}/templates/{templateID}"
	maxBody       = 32 << 10
	// maxID is the largest id a browser reads without losing digits.
	maxID = 1 << 53
)

// Refusal codes.
const (
	CodeNotFound               = "not_found"
	CodeNameTaken              = "chat_template_name_taken"
	CodeLimit                  = "chat_template_limit"
	CodeInvalid                = "chat_template_invalid"
	CodeConflict               = "chat_template_conflict"
	CodeParticipantUnavailable = "chat_template_participant_unavailable"
)

// Store is *repos.ChatTemplates.
type Store interface {
	List(ctx context.Context, projectID objectids.ProjectID) ([]chattemplates.Stored, error)
	Create(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, template chattemplates.Template) (chattemplates.Stored, error)
	Update(ctx context.Context, projectID objectids.ProjectID, templateID int64, template chattemplates.Template) (chattemplates.Stored, error)
	Delete(ctx context.Context, projectID objectids.ProjectID, templateID int64) error
}

var _ Store = (*repos.ChatTemplates)(nil)

// Handler serves the routes.
type Handler struct {
	store           Store
	publicProjectID objectids.ProjectID
}

// NewHandler builds the handler. publicProjectID is the public project an
// agent or a pipeline may come from (0: none). A nil store answers 503.
func NewHandler(store Store, publicProjectID objectids.ProjectID) *Handler {
	if typed, ok := store.(*repos.ChatTemplates); ok && typed == nil {
		store = nil
	}
	return &Handler{store: store, publicProjectID: publicProjectID}
}

// ParticipantJSON is a template participant on the wire.
type ParticipantJSON struct {
	Kind      string              `json:"kind"`
	ID        objectids.ObjectID  `json:"id"`
	ProjectID objectids.ProjectID `json:"project_id"`
	Name      string              `json:"name"`
}

// TemplateJSON is a template on the wire.
type TemplateJSON struct {
	ID           int64             `json:"id"`
	Name         string            `json:"name"`
	IsDefault    bool              `json:"is_default"`
	Participants []ParticipantJSON `json:"participants"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

// ListJSON is the project's templates.
type ListJSON struct {
	Items []TemplateJSON `json:"items"`
	Total int            `json:"total"`
	// Limit is how many templates a project keeps.
	Limit int `json:"limit"`
}

func templateJSON(template chattemplates.Stored) TemplateJSON {
	out := TemplateJSON{
		ID: template.ID, Name: template.Name, IsDefault: template.Default,
		CreatedAt: template.CreatedAt, UpdatedAt: template.UpdatedAt,
		Participants: make([]ParticipantJSON, 0, len(template.Participants)),
	}
	for _, participant := range template.Participants {
		out.Participants = append(out.Participants, ParticipantJSON{
			Kind: string(participant.Kind), ID: participant.ID, ProjectID: participant.ProjectID, Name: participant.Name,
		})
	}
	return out
}

// templateBody is the save and edit body. A participant may carry the `name`
// the read gave; it is ignored: names are read, never stored.
type templateBody struct {
	Name         string `json:"name"`
	IsDefault    bool   `json:"is_default"`
	Participants []struct {
		Kind      string              `json:"kind"`
		ID        objectids.ObjectID  `json:"id"`
		ProjectID objectids.ProjectID `json:"project_id,omitzero"`
		Name      string              `json:"name"`
	} `json:"participants"`
}

func (b templateBody) template() chattemplates.Template {
	template := chattemplates.Template{Name: b.Name, Default: b.IsDefault}
	for _, participant := range b.Participants {
		template.Participants = append(template.Participants, chattemplates.Participant{
			Kind: chattemplates.Kind(participant.Kind), ID: participant.ID, ProjectID: participant.ProjectID,
		})
	}
	return template
}

func (h *Handler) ready(w http.ResponseWriter) bool {
	if h == nil || h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return false
	}
	return true
}

// List answers the project's templates.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := pathProjectID(w, r)
	if !ok {
		return
	}
	stored, err := h.store.List(r.Context(), projectID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	out := ListJSON{Items: make([]TemplateJSON, 0, len(stored)), Total: len(stored), Limit: chattemplates.MaxTemplates}
	for _, template := range stored {
		out.Items = append(out.Items, templateJSON(template))
	}
	writeJSON(w, http.StatusOK, out)
}

// Create saves a template.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := pathProjectID(w, r)
	if !ok {
		return
	}
	actorID, ok := actor(w, r)
	if !ok {
		return
	}
	template, ok := h.readBody(w, r, projectID)
	if !ok {
		return
	}
	stored, err := h.store.Create(r.Context(), projectID, actorID, template)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, templateJSON(stored))
}

// Update replaces a template's name, default flag and participants.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := pathProjectID(w, r)
	if !ok {
		return
	}
	templateID, ok := pathTemplateID(w, r)
	if !ok {
		return
	}
	template, ok := h.readBody(w, r, projectID)
	if !ok {
		return
	}
	stored, err := h.store.Update(r.Context(), projectID, templateID, template)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, templateJSON(stored))
}

// Delete deletes a template. Chats that started from it are not touched.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := pathProjectID(w, r)
	if !ok {
		return
	}
	templateID, ok := pathTemplateID(w, r)
	if !ok {
		return
	}
	if err := h.store.Delete(r.Context(), projectID, templateID); err != nil {
		writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) readBody(w http.ResponseWriter, r *http.Request, projectID objectids.ProjectID) (chattemplates.Template, bool) {
	var body templateBody
	if !decode(w, r, &body) {
		return chattemplates.Template{}, false
	}
	template := body.template()
	if err := template.Normalize(projectID, h.publicProjectID); err != nil {
		writeError(w, r, err)
		return chattemplates.Template{}, false
	}
	return template, true
}

func actor(w http.ResponseWriter, r *http.Request) (objectids.UserID, bool) {
	principal, _ := auth.UserFromContext(r.Context())
	userID, ok := principal.OwningUserID()
	if !ok {
		apierr.WriteStatus(w, http.StatusUnauthorized, "this action needs a signed-in user")
		return objectids.UserID{}, false
	}
	return userID, true
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var unavailable *chattemplates.ParticipantUnavailable
	switch {
	case errors.Is(err, chattemplates.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "The chat template does not exist.", "code": CodeNotFound})
	case errors.Is(err, chattemplates.ErrNameTaken):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": CodeNameTaken})
	case errors.Is(err, chattemplates.ErrLimit):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": CodeLimit})
	case errors.Is(err, chattemplates.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": CodeConflict})
	case errors.Is(err, chattemplates.ErrInvalid):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "code": CodeInvalid})
	case errors.As(err, &unavailable):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error": unavailable.Error(), "code": CodeParticipantUnavailable, "position": unavailable.Position,
		})
	default:
		slog.ErrorContext(r.Context(), "chat templates", "error", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read or save the chat templates")
	}
}

// pathProjectID parses the project of the path once, at the edge. A path that is
// not a project GUID answers like a project nobody has.
func pathProjectID(w http.ResponseWriter, r *http.Request) (objectids.ProjectID, bool) {
	id, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "The project does not exist.", "code": CodeNotFound})
		return objectids.ProjectID{}, false
	}
	return id, true
}

// pathTemplateID parses the template of the path. A template is not one of the
// objects that move to GUIDs, so its id stays a number.
func pathTemplateID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	value, err := strconv.ParseInt(chi.URLParam(r, "templateID"), 10, 64)
	if err != nil || value <= 0 || value > maxID {
		apierr.Write(w, apierr.BadRequest("the path's templateID is not a valid id"))
		return 0, false
	}
	return value, true
}

func decode(w http.ResponseWriter, r *http.Request, target any) bool {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		apierr.Write(w, apierr.BadRequest("the request body is not readable or too large"))
		return false
	}
	if strings.TrimSpace(string(raw)) == "" {
		raw = []byte("{}")
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil {
		apierr.Write(w, apierr.BadRequest("the request body is not valid JSON for this route"))
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
