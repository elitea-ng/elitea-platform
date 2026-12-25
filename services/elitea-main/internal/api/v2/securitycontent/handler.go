// Package securitycontent serves a project's excerpt switch of the security
// signal export (ADR-0058 decision 7, story E7.2a, issue 2430):
//
//	GET|PUT /api/v2/elitea_core/security_content/prompt_lib/{projectID}
//
// Both need models.project_settings.edit in the project (the project
// administrator's); the router applies the gate. The handler decodes, maps
// errors and runs the write in one transaction: the row, its config.changed
// security audit event and, when the switch turns on, platform.sink_changed
// (signalconfig.SetProjectExcerptTx).
//
// Turning the switch on while the platform ceiling does not allow an
// excerpt is refused with 409 and writes nothing; turning it off is always
// allowed.
//
// The GET answers only excerpt_enabled and excerpt_available (whether the
// platform ceiling allows an excerpt now). It never answers the ceiling's
// value or any other platform setting.
package securitycontent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"math"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// ProjectPath is the route pattern, relative to /api/v2/elitea_core.
const ProjectPath = "/security_content/prompt_lib/{projectID}"

// Store reads and writes a project's switch.
type Store interface {
	Read(ctx context.Context, projectID objectids.ProjectID) (signalconfig.ProjectContent, error)
	Set(ctx context.Context, projectID objectids.ProjectID, actorID int64, enabled bool) (signalconfig.ProjectContent, error)
}

// Handler serves the route pair. A nil Store answers 503.
type Handler struct{ store Store }

// NewHandler is the handler over store.
func NewHandler(store Store) *Handler { return &Handler{store: store} }

// Get answers the project's switch.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	state, err := h.store.Read(r.Context(), projectID)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

// Put turns the switch on or off. The caller is the write's author.
func (h *Handler) Put(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	principal, signedIn := auth.UserFromContext(r.Context())
	if !signedIn {
		apierr.WriteStatus(w, http.StatusUnauthorized, "the change needs a signed-in user")
		return
	}
	// An authenticated caller that is not a person (an API token) is
	// refused with 403, not 401: its credential is valid, and a 401 would
	// tell a client to sign in again.
	actorID, ok := principal.OwningUserID()
	if !ok || actorID > math.MaxInt32 {
		apierr.WriteStatus(w, http.StatusForbidden, "the change needs a person as its author, not a token")
		return
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return
	}
	raw, present := body["excerpt_enabled"]
	if !present || len(body) != 1 {
		apierr.WriteStatus(w, http.StatusBadRequest, "the body is {\"excerpt_enabled\": true or false}")
		return
	}
	var enabled *bool
	if err := json.Unmarshal(raw, &enabled); err != nil || enabled == nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "excerpt_enabled must be true or false")
		return
	}
	state, err := h.store.Set(r.Context(), projectID, actorID, *enabled)
	if errors.Is(err, signalconfig.ErrExcerptUnavailable) {
		apierr.WriteStatus(w, http.StatusConflict, "the platform does not allow excerpts now, so the switch cannot be turned on")
		return
	}
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (h *Handler) project(w http.ResponseWriter, r *http.Request) (objectids.ProjectID, bool) {
	if h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return objectids.ProjectID{}, false
	}
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		// Not a GUID answers as a GUID that no project has.
		apierr.WriteStatus(w, http.StatusNotFound, "project not found")
		return objectids.ProjectID{}, false
	}
	return projectID, true
}

func writeError(ctx context.Context, w http.ResponseWriter, err error) {
	slog.ErrorContext(ctx, "security content switch", "error", err)
	apierr.WriteStatus(w, http.StatusInternalServerError, "could not read or save the excerpt setting")
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// PostgresStore is the Store over the shared database.
type PostgresStore struct{ Pool *pgxpool.Pool }

var _ Store = PostgresStore{}

// Read implements Store.
func (s PostgresStore) Read(ctx context.Context, projectID objectids.ProjectID) (signalconfig.ProjectContent, error) {
	return signalconfig.ReadProjectContent(ctx, poolQuery(s.Pool), projectID)
}

// Set implements Store: one transaction for the row, its audit event and
// the signal.
func (s PostgresStore) Set(ctx context.Context, projectID objectids.ProjectID, actorID int64, enabled bool) (signalconfig.ProjectContent, error) {
	var out signalconfig.ProjectContent
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		out, err = signalconfig.SetProjectExcerptTx(ctx, tx, projectID, actorID, enabled)
		return err
	})
	if err != nil {
		return signalconfig.ProjectContent{}, fmt.Errorf("security content: save the switch: %w", err)
	}
	return out, nil
}

func poolQuery(pool *pgxpool.Pool) platformconfig.QueryFunc {
	return func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return pool.Query(ctx, sql, args...)
	}
}
