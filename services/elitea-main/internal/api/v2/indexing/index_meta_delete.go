package indexing

import (
	"context"
	"errors"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	indexingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	indexmetaapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/go-chi/chi/v5"
)

const (
	CurrentIndexMetaDeletePath       = SourceOnlyIndexDeletePath
	CurrentIndexMetaDeleteMode       = SourceOnlyIndexDeleteMode
	CurrentIndexMetaDeletePermission = SourceOnlyIndexDeletePermission
)

var ErrInvalidCurrentIndexMetaDeleteRoute = errors.New(
	"invalid current index metadata delete route dependencies",
)

type CurrentIndexMetaDeleter interface {
	Delete(context.Context, indexmetaapp.DeleteRequest) error
}

// CurrentIndexMetaDeleteRoute remains source-only until independent review
// composes it. Auth and project RBAC always run before the application service.
type CurrentIndexMetaDeleteRoute struct {
	handler http.Handler
}

func NewCurrentIndexMetaDeleteRoute(
	deleter CurrentIndexMetaDeleter,
	authConfig apimw.AuthConfig,
	permissions auth.PermissionResolver,
) (*CurrentIndexMetaDeleteRoute, error) {
	if deleter == nil || !authConfig.CredentialPlaneComposed() || permissions == nil {
		return nil, ErrInvalidCurrentIndexMetaDeleteRoute
	}

	endpoint := http.Handler(http.HandlerFunc(
		(&currentIndexMetaDeleteHandler{deleter: deleter}).delete,
	))
	endpoint = apimw.RequireResolvedPermissionsForProject(
		permissions,
		CurrentIndexMetaDeleteMode,
		func(request *http.Request) (string, bool) {
			projectID, valid := currentIndexMetaDeleteProject(
				chi.URLParam(request, "projectID"),
			)
			return projectID.String(), valid
		},
		CurrentIndexMetaDeletePermission,
	)(endpoint)
	endpoint = apimw.Auth(authConfig)(endpoint)

	router := chi.NewRouter()
	router.Method(
		SourceOnlyIndexDeleteMethod,
		CurrentIndexMetaDeletePath,
		http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			// A path component that is not a canonical GUID names no route
			// object: 404 before authentication, as the route did for a
			// component that was not a number.
			if _, ok := currentIndexMetaDeleteProject(
				chi.URLParam(request, "projectID"),
			); !ok {
				http.NotFound(writer, request)
				return
			}
			if _, ok := currentIndexMetaDeleteToolkit(
				chi.URLParam(request, "toolkitID"),
			); !ok {
				http.NotFound(writer, request)
				return
			}
			endpoint.ServeHTTP(writer, request)
		}),
	)
	return &CurrentIndexMetaDeleteRoute{handler: router}, nil
}

func (route *CurrentIndexMetaDeleteRoute) ServeHTTP(
	writer http.ResponseWriter,
	request *http.Request,
) {
	if route == nil || route.handler == nil {
		http.NotFound(writer, request)
		return
	}
	route.handler.ServeHTTP(writer, request)
}

type currentIndexMetaDeleteHandler struct {
	deleter CurrentIndexMetaDeleter
}

func (handler *currentIndexMetaDeleteHandler) delete(
	writer http.ResponseWriter,
	request *http.Request,
) {
	projectID, projectOK := currentIndexMetaDeleteProject(
		chi.URLParam(request, "projectID"),
	)
	toolkitID, toolkitOK := currentIndexMetaDeleteToolkit(
		chi.URLParam(request, "toolkitID"),
	)
	principal, authenticated := auth.RuntimePrincipalFromContext(
		request.Context(),
	)
	if !authenticated {
		writeError(writer, http.StatusUnauthorized, "authentication required")
		return
	}
	actorUserID, owningUser := principal.OwningUserID()
	if !projectOK || !toolkitOK || !owningUser {
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "Invalid index metadata request",
		})
		return
	}
	deletion := indexmetaapp.DeleteRequest{
		ProjectID:   projectID,
		ActorUserID: actorUserID,
		ToolkitID:   toolkitID,
		IndexMetaID: chi.URLParam(request, "indexMetaID"),
	}
	if err := handler.deleter.Delete(request.Context(), deletion); err != nil {
		writeCurrentIndexMetaDeleteError(
			writer,
			err,
			toolkitID,
			deletion.IndexMetaID,
		)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]bool{"ok": true})
}

func writeCurrentIndexMetaDeleteError(
	writer http.ResponseWriter,
	err error,
	toolkitID objectids.ToolkitID,
	indexMetaID string,
) {
	var toolkitMissing *indexmetaapp.ScheduleToolkitMissingError
	var cleanup *indexmetaapp.ScheduleCleanupError
	switch {
	case errors.Is(err, indexmetaapp.ErrInvalidCurrentIndexMetaRequest):
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "Invalid index metadata request",
		})
	case errors.Is(err, indexmetaapp.ErrCurrentIndexMetaToolkitMissing):
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "Toolkit id is missing for toolkit None",
		})
	case errors.Is(err, indexmetaapp.ErrCurrentIndexMetaTargetMissing):
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"ok": false,
			"error": "Index storage is not available for toolkit " +
				toolkitID.String(),
		})
	case errors.Is(err, indexmetaapp.ErrCurrentIndexMetaNotFound):
		writeJSON(writer, http.StatusNotFound, map[string]any{
			"ok": false, "error": "index_meta " + indexMetaID + " not found",
		})
	case errors.Is(err, indexingapp.ErrCurrentIndexMetaConflict):
		// Only the registry service returns this: an index whose run is still
		// writing cannot be deleted. The Python path deletes regardless and
		// never reaches this arm.
		writeJSON(writer, http.StatusConflict, map[string]any{
			"ok": false, "error": "index_meta " + indexMetaID + " has a run in progress; stop it before deleting",
		})
	case errors.As(err, &toolkitMissing):
		writeJSON(writer, http.StatusNotFound, map[string]any{
			"ok": false, "error": toolkitMissing.Error(),
		})
	case errors.As(err, &cleanup):
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"ok": false, "error": cleanup.Error(),
		})
	default:
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "Error occurred while deleting index_meta",
		})
	}
}

func currentIndexMetaDeleteProject(value string) (objectids.ProjectID, bool) {
	return objectids.Param[objectids.ProjectID](value)
}

func currentIndexMetaDeleteToolkit(value string) (objectids.ToolkitID, bool) {
	return objectids.Param[objectids.ToolkitID](value)
}
