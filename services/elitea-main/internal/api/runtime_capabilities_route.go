package api

import (
	"net/http"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	platformauth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// runtimeCapabilitiesProjectPermission is the permission that reads a
// project's model catalogue (GET /configurations/models/{projectID}), the list
// the project's own image model shows in. A caller who may read that list may
// learn from this one that the project has an image model; anyone else learns
// nothing about the project.
const runtimeCapabilitiesProjectPermission = "configurations.configurations.list"

// runtimeCapabilitiesRoute serves GET /elitea_core/runtime_capabilities.
//
// Without `project_id` the answer is the deployment's and the route is as open
// as it has always been (any signed-in caller). With `project_id` the answer
// also says whether that project has an image model of its own (issue 4233),
// which is project data: the request then passes the same project gate as the
// project's model list, so a project the caller does not belong to answers 403
// like every other project route and never says what models it has. A value
// that is not a positive whole number answers 400.
func runtimeCapabilitiesRoute(resolver platformauth.PermissionResolver, next http.HandlerFunc) http.Handler {
	gated := apimw.RequireResolvedPermissionsForProject(
		resolver,
		platformauth.PermissionModeDefault,
		apimw.ProjectIDFromQuery("project_id"),
		runtimeCapabilitiesProjectPermission,
	)(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.Query().Has("project_id") {
			next(w, r)
			return
		}
		if _, valid := apimw.ProjectIDFromQuery("project_id")(r); !valid {
			apierr.WriteStatus(w, http.StatusBadRequest, "invalid project_id")
			return
		}
		gated.ServeHTTP(w, r)
	})
}
