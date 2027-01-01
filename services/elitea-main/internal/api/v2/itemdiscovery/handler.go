// Package itemdiscovery serves the Auto-discovery switch of one agent or
// pipeline version and of one toolkit (ADR-0080):
//
//	PUT /api/v2/elitea_core/version_discovery/prompt_lib/{projectID}/{applicationID}/{versionID}
//	PUT /api/v2/elitea_core/tool_discovery/prompt_lib/{projectID}/{toolkitID}
//
// The body is {"discovery_off": true or false}; the answer is the new value.
// An MCP toolkit is off until somebody switches it on, so for it "on" is stored
// as an explicit false; for every other item it is the absence of the key.
// These routes are the only writers of the meta key discovery_off: a general
// save of the item keeps the stored value. The router applies the permission
// that edits the item (a version update, a toolkit update); the handler refuses
// a published version, which is read-only, and records the change in the audit
// trail.
package itemdiscovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	// VersionPath is the version route, relative to /api/v2/elitea_core.
	VersionPath = "/version_discovery/prompt_lib/{projectID}/{applicationID}/{versionID}"
	// ToolkitPath is the toolkit route, relative to /api/v2/elitea_core.
	ToolkitPath = "/tool_discovery/prompt_lib/{projectID}/{toolkitID}"
)

// Flusher forgets what the Orchestrator knows about a project's findable
// items, so a switch shows at once. *chatdiscovery.Gate is one.
type Flusher interface {
	Forget(projectID objectids.ProjectID)
}

// Handler serves the two routes. A nil pool answers 503.
type Handler struct {
	pool  *pgxpool.Pool
	audit audit.Recorder
	flush Flusher
}

// NewHandler is the handler over the pool. recorder and flush may be nil.
func NewHandler(pool *pgxpool.Pool, recorder audit.Recorder, flush Flusher) *Handler {
	return &Handler{pool: pool, audit: recorder, flush: flush}
}

type answer struct {
	DiscoveryOff bool `json:"discovery_off"`
}

// PutVersion switches one version.
func (h *Handler) PutVersion(w http.ResponseWriter, r *http.Request) {
	project, schema, off, actor, ok := h.begin(w, r)
	if !ok {
		return
	}
	application, appOK := objectids.Param[objectids.ApplicationID](chi.URLParam(r, "applicationID"))
	version, versionOK := objectids.Param[objectids.ApplicationVersionID](chi.URLParam(r, "versionID"))
	if !appOK || !versionOK {
		apierr.WriteStatus(w, http.StatusNotFound, "version not found")
		return
	}
	var status string
	err := h.pool.QueryRow(r.Context(), fmt.Sprintf(
		`SELECT status FROM %s.application_versions WHERE application_id = $1 AND id = $2`, schema),
		application.String(), version.String()).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.WriteStatus(w, http.StatusNotFound, "version not found")
		return
	}
	if err != nil {
		h.fail(r.Context(), w, err)
		return
	}
	if status == "published" || status == "embedded" {
		apierr.WriteStatus(w, http.StatusBadRequest, "Published version can not be updated. Unpublish first.")
		return
	}
	tag, err := h.pool.Exec(r.Context(), fmt.Sprintf(
		`UPDATE %s.application_versions SET meta = %s WHERE application_id = $1 AND id = $2`, schema, setSQL(3)),
		application.String(), version.String(), off)
	if err != nil {
		h.fail(r.Context(), w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		apierr.WriteStatus(w, http.StatusNotFound, "version not found")
		return
	}
	h.done(w, r, project, actor, "application_version", audit.GUID(version), "an agent or pipeline version", off)
}

// PutToolkit switches one toolkit.
func (h *Handler) PutToolkit(w http.ResponseWriter, r *http.Request) {
	project, schema, off, actor, ok := h.begin(w, r)
	if !ok {
		return
	}
	toolkit, toolkitOK := objectids.Param[objectids.ToolkitID](chi.URLParam(r, "toolkitID"))
	if !toolkitOK {
		apierr.WriteStatus(w, http.StatusNotFound, "toolkit not found")
		return
	}
	tag, err := h.pool.Exec(r.Context(), fmt.Sprintf(
		`UPDATE %s.elitea_tools SET meta = CASE
			WHEN NOT $2 AND %s THEN jsonb_set(COALESCE(meta, '{}'::jsonb), '{%s}', 'false'::jsonb)
			ELSE %s END WHERE id = $1`, schema, discoveryoff.MCPToolkitSQL, discoveryoff.MetaKey, setSQL(2)), toolkit.String(), off)
	if err != nil {
		h.fail(r.Context(), w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		apierr.WriteStatus(w, http.StatusNotFound, "toolkit not found")
		return
	}
	h.done(w, r, project, actor, "toolkit", audit.GUID(toolkit), "a toolkit", off)
}

// setSQL writes the key true, or removes it, in the meta column; position is
// the placeholder of the boolean.
func setSQL(position int) string {
	return fmt.Sprintf(
		`CASE WHEN $%[1]d THEN jsonb_set(COALESCE(meta, '{}'::jsonb), '{%[2]s}', 'true'::jsonb)
		      ELSE COALESCE(meta, '{}'::jsonb) - '%[2]s' END`, position, discoveryoff.MetaKey)
}

// begin reads the project, the body and the person.
func (h *Handler) begin(w http.ResponseWriter, r *http.Request) (project objectids.ProjectID, schema string, off bool, actor objectids.UserID, ok bool) {
	if h.pool == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	project, projectOK := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !projectOK {
		apierr.WriteStatus(w, http.StatusNotFound, "project not found")
		return
	}
	schema, err := tenantschema.Quote(project.String())
	if err != nil {
		apierr.WriteStatus(w, http.StatusNotFound, "project not found")
		return
	}
	principal, _ := auth.UserFromContext(r.Context())
	actor, signedIn := principal.OwningUserID()
	if !signedIn {
		apierr.WriteStatus(w, http.StatusUnauthorized, "the change needs a signed-in user")
		return
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return
	}
	raw, present := body[discoveryoff.MetaKey]
	var value *bool
	if !present || len(body) != 1 || json.Unmarshal(raw, &value) != nil || value == nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "the body is {\"discovery_off\": true or false}")
		return
	}
	return project, schema, *value, actor, true
}

func (h *Handler) done(w http.ResponseWriter, r *http.Request, project objectids.ProjectID, actor objectids.UserID,
	entityType string, entity *objectids.ObjectID, what string, off bool) {
	if h.flush != nil {
		h.flush.Forget(project)
	}
	if h.audit != nil {
		value := "on"
		if off {
			value = "off"
		}
		h.audit.Record(r.Context(), audit.Event{
			Timestamp: time.Now().UTC(), UserGUID: audit.UserGUID(actor), ProjectID: &project, EventType: audit.EventTypeAPI,
			Action:     "Turned Auto-discovery " + value + " for " + what,
			EntityType: entityType, EntityGUID: entity,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(answer{DiscoveryOff: off})
}

func (h *Handler) fail(ctx context.Context, w http.ResponseWriter, err error) {
	slog.ErrorContext(ctx, "item discovery switch", "error", err)
	apierr.WriteStatus(w, http.StatusInternalServerError, "could not save the Auto-discovery setting")
}
