// Package desktopops serves the platform operations a desktop client's local
// agent runtime needs from the cloud (ADR-0029 decision 5, client contract
// 1.6): resolveApplicationVersion (5a) and executeRemoteToolkitTool (5b). The
// local turn operations (5c) live in internal/api/v2/localturns.
package desktopops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/desktopwire"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	ResolvedVersionPath = "/api/v2/elitea_core/resolved_version/prompt_lib/{projectID}/{applicationID}/{versionID}"
	// ResolvedVersionPermission is the version read every version-details
	// route gates on. The document is that version, frozen for execution and
	// stripped of credentials, so reading it needs nothing more.
	ResolvedVersionPermission = "models.applications.version.details"
	// ProjectContextViewPermission is what the project context read routes
	// gate on (router.go, requireProjectContextView). The resolved version
	// includes the frozen project context only for a caller who holds it.
	ProjectContextViewPermission = "models.project_context.view"
	mode                         = auth.PermissionModeDefault
)

var ErrInvalidRoute = errors.New("invalid desktop operation route dependencies")

// ResolvedVersionUseCase is *storage.ClientApplicationVersionService.
type ResolvedVersionUseCase interface {
	Resolve(ctx context.Context, projectID objectids.ProjectID, actorID int64, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (storage.ClientApplicationVersion, error)
}

var _ ResolvedVersionUseCase = (*storage.ClientApplicationVersionService)(nil)

// NewResolvedVersionRoute composes GET resolveApplicationVersion behind Auth and
// the project's version-read permission.
//
// useCase may be nil: the shared freeze exists only where the agent execution
// plane is composed, and a deployment without it still mounts the route, which
// then answers 501 `resolved_version_unavailable` — a client reads a 404 as
// "server too old".
//
// Any authenticated caller is served, browser sessions included: it is a safe
// read of a document that carries less than the version-details route already
// returns (no toolkit settings at all), so a cookie adds no exposure a
// cross-site page could use — it cannot read the response.
func NewResolvedVersionRoute(
	useCase ResolvedVersionUseCase,
	authConfig apimw.AuthConfig,
	permissions auth.PermissionResolver,
) (http.Handler, error) {
	if authConfig.PrincipalValidator == nil || permissions == nil {
		return nil, ErrInvalidRoute
	}
	h := &resolvedVersionHandler{useCase: useCase, permissions: permissions}
	router := chi.NewRouter()
	router.Method(http.MethodGet, ResolvedVersionPath, gate(authConfig, permissions, ResolvedVersionPermission, h.serve))
	return router, nil
}

// gate is the composition every desktop operation shares: authenticate, then
// resolve the project permission from the {projectID} path parameter.
func gate(authConfig apimw.AuthConfig, permissions auth.PermissionResolver, permission string, endpoint http.HandlerFunc) http.Handler {
	wrapped := apimw.RequireResolvedPermissionsForProject(
		permissions, mode,
		func(request *http.Request) (string, bool) {
			projectID := chi.URLParam(request, "projectID")
			_, valid := desktopwire.PositiveID(projectID)
			return projectID, valid
		},
		permission,
	)(endpoint)
	return apimw.Auth(authConfig)(wrapped)
}

type resolvedVersionHandler struct {
	useCase     ResolvedVersionUseCase
	permissions auth.PermissionResolver
}

// mayViewProjectContext answers whether the caller holds
// models.project_context.view in the project. It reads the permission set the
// route's gate already resolved for this request (one RBAC lookup per call);
// only a handler reached without that gate asks the resolver itself. An
// unreadable answer is "no": the context is withheld rather than served on a
// guess.
func (h *resolvedVersionHandler) mayViewProjectContext(request *http.Request, user auth.User, projectID objectids.ProjectID) bool {
	project := strconv.FormatInt(projectID.Int64(), 10)
	permissions, resolved := apimw.ResolvedProjectPermissions(request.Context(), mode, project)
	if !resolved {
		if h.permissions == nil {
			return false
		}
		resolution, err := h.permissions.ResolvePermissions(request.Context(), user, mode, project)
		if err != nil {
			return false
		}
		permissions = resolution.Permissions
	}
	for _, permission := range permissions {
		if permission == ProjectContextViewPermission {
			return true
		}
	}
	return false
}

func (h *resolvedVersionHandler) serve(writer http.ResponseWriter, request *http.Request) {
	projectID, okProject := desktopwire.PositiveID(chi.URLParam(request, "projectID"))
	applicationID, okApplication := desktopwire.PositiveID(chi.URLParam(request, "applicationID"))
	versionID, okVersion := desktopwire.PositiveID(chi.URLParam(request, "versionID"))
	if !okProject || !okApplication || !okVersion {
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_resolved_version_request", "Invalid project, application or version id.")
		return
	}
	user, ok := auth.UserFromContext(request.Context())
	if !ok {
		desktopwire.WriteError(writer, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	actor, ok := user.OwningUserID()
	if !ok {
		desktopwire.WriteError(writer, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	if h.useCase == nil {
		desktopwire.WriteError(writer, http.StatusNotImplemented, "resolved_version_unavailable",
			"This deployment does not run cloud agents, so it cannot resolve a version for execution.")
		return
	}
	resolved, err := h.useCase.Resolve(request.Context(), objectids.ProjectIDFromInt64(projectID), actor, objectids.ApplicationIDFromInt64(applicationID), objectids.ApplicationVersionIDFromInt64(versionID))
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrContentNotFound):
			desktopwire.WriteError(writer, http.StatusNotFound, "application_version_not_found",
				"The application version was not found in this project.")
		case errors.Is(err, storage.ErrClientApplicationVersionUnresolvable):
			desktopwire.WriteError(writer, http.StatusUnprocessableEntity, "application_version_unresolvable",
				"This version cannot be resolved for execution: a cloud run of it would be refused too. "+
					"Check its model and the credentials its toolkits use.")
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			desktopwire.WriteError(writer, http.StatusServiceUnavailable, "resolved_version_unavailable",
				"The version could not be resolved in time. Retry.")
		default:
			if !errors.Is(err, storage.ErrContentUnavailable) {
				slog.ErrorContext(request.Context(), "resolved application version failed", "err", err)
			}
			writer.Header().Set("Retry-After", "1")
			desktopwire.WriteError(writer, http.StatusServiceUnavailable, "resolved_version_unavailable",
				"The version cannot be resolved right now. Retry.")
		}
		return
	}
	if resolved.WithheldSecrets == nil {
		resolved.WithheldSecrets = []string{}
	}
	if !h.mayViewProjectContext(request, user, objectids.ProjectIDFromInt64(projectID)) {
		resolved, err = resolved.WithoutProjectContext()
		if err != nil {
			desktopwire.WriteError(writer, http.StatusInternalServerError, "resolved_version_failed", "The version could not be encoded.")
			return
		}
	}
	encoded, err := json.Marshal(resolved)
	if err != nil {
		desktopwire.WriteError(writer, http.StatusInternalServerError, "resolved_version_failed", "The version could not be encoded.")
		return
	}
	// The tag is the answer's own digest: everything above (the gate's
	// permission check, the resolve under the caller, the project context
	// only for its readers) has run, so a 304 is the 200 this caller would
	// get, without its body.
	etag := responseETag(encoded)
	writer.Header().Set("Cache-Control", "private, no-store")
	writer.Header().Set("ETag", etag)
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	if ifNoneMatch(request.Header.Values("If-None-Match"), etag) {
		writer.WriteHeader(http.StatusNotModified)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(encoded)
}

// responseETag tags one encoded answer: a strong tag over its bytes. Not
// definition_sha256: that digest covers the ids and version_details only,
// while the answer also carries withheld_secrets and
// project_context_withheld, which can change while version_details does not
// (an authored "[secret withheld]" literal and a replaced {{secret.*}}
// reference read the same in version_details).
func responseETag(encoded []byte) string {
	digest := sha256.Sum256(encoded)
	return `"` + hex.EncodeToString(digest[:]) + `"`
}

// ifNoneMatch reports whether an If-None-Match header (RFC 9110 13.1.2: a
// list of tags, `*`, weak tags compared weakly) matches etag.
func ifNoneMatch(headers []string, etag string) bool {
	for _, header := range headers {
		for _, candidate := range strings.Split(header, ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" || strings.TrimPrefix(candidate, "W/") == etag {
				return true
			}
		}
	}
	return false
}
