package skills

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// InternalSkillSearchPath is served exclusively by internaltoolgrpc over mTLS
// using platformcall (never mounted on the public HTTP router): the answer of
// InternalToolService.SearchSkills (#3656).
const InternalSkillSearchPath = "/api/v2/elitea_core/skill_search_internal/prompt_lib/{projectID}"

// internalSkillSearchPermission is the permission the search needs: the
// skills list's.
const internalSkillSearchPermission = "models.applications.skills.list"

// InternalSkillSearcher searches the project skills one person can read, by
// name and description, for a turn's list_skills (see
// projectskills.SearchResult for what it answers).
type InternalSkillSearcher interface {
	SearchActorVisibleProjectSkills(ctx context.Context, projectID objectids.ProjectID, personUserID objectids.UserID, query string) (projectskills.SearchResult, error)
}

type internalRouteSettings struct {
	searcher InternalSkillSearcher
}

// InternalRouteOption adds a route to NewInternalSkillFileReadRoute's router.
type InternalRouteOption func(*internalRouteSettings)

// WithInternalSkillSearch serves the catalogue search beside the file read.
func WithInternalSkillSearch(searcher InternalSkillSearcher) InternalRouteOption {
	return func(settings *internalRouteSettings) { settings.searcher = searcher }
}

// newInternalSkillSearchHandler answers one search for the person the run's
// credential names (the actor of the turn), after the project permission check.
func newInternalSkillSearchHandler(searcher InternalSkillSearcher, permissions auth.PermissionResolver) http.Handler {
	endpoint := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
		if !ok {
			apierr.Write(w, apierr.BadRequest("invalid project id"))
			return
		}
		person, ok := skillAuthor(r)
		if !ok || !person.Valid() {
			apierr.Write(w, &apierr.APIError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "authentication is required"})
			return
		}
		query := strings.TrimSpace(r.URL.Query().Get("query"))
		if len(query) > projectskills.SearchMaxQueryBytes {
			apierr.Write(w, apierr.BadRequest("query is too long"))
			return
		}
		found, err := searcher.SearchActorVisibleProjectSkills(r.Context(), projectID, person, query)
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			apierr.Write(w, err)
			return
		}
		entries := make([]map[string]any, 0, len(found.Hits))
		for _, hit := range found.Hits {
			entries = append(entries, map[string]any{
				"skill_id": hit.SkillID, "skill_version_id": hit.VersionID, "name": hit.Name,
				"description": hit.Description, "argument_hint": hit.ArgumentHint,
			})
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"skills": entries, "total_matching": found.Total, "capped": found.Capped,
		})
	})
	return apimw.RequireResolvedPermissionsForProject(
		permissions,
		auth.PermissionModeDefault,
		func(request *http.Request) (string, bool) {
			projectID := strings.TrimSpace(chi.URLParam(request, "projectID"))
			_, ok := objectids.Param[objectids.ProjectID](projectID)
			return projectID, ok
		},
		internalSkillSearchPermission,
	)(endpoint)
}
