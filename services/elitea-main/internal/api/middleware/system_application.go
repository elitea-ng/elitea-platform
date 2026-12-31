package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/reqscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// SYSTEM APPLICATIONS ARE NOBODY'S TO REACH BY ID (issue 4128).
//
// The platform keeps one application per project that is not a person's: the
// evaluation code scorer (applications.meta `system`). The repository routes
// refuse it themselves, but a tenant has more than ninety statements that read
// `applications`, and a check per handler is a check somebody forgets. This is
// the one place that decides for every route: before any route runs, the
// request path is matched against the router, and when the matched route names
// an application or an application version in the project, a system one gets
// the same 404 as an id that does not exist.
//
// The decision is made on the route PATTERN's parameter names (SystemIDKind),
// and TestEveryIDRouteIsClassifiedForTheSystemApplicationGuard walks the real
// router and fails when a route has a parameter the guard has not classified.

// SystemApplicationChecker answers whether an id is a system application's.
type SystemApplicationChecker interface {
	IsSystemApplication(ctx context.Context, projectID, applicationID string) (bool, error)
	IsSystemVersion(ctx context.Context, projectID, versionID string) (bool, error)
}

// IDKind says what a route parameter names.
type IDKind int

const (
	// IDNone is a parameter that is not an application or a version of one.
	IDNone IDKind = iota
	// IDApplication is an application id.
	IDApplication
	// IDVersion is an application version id.
	IDVersion
)

// applicationParamKeys and versionParamKeys are the names routes use for the
// two ids. A version id of a SKILL route is a skill version (another table), so
// it is never classified here: the pattern names it.
var (
	applicationParamKeys = map[string]bool{"applicationID": true, "appID": true}
	versionParamKeys     = map[string]bool{"versionID": true, "versionId": true, "version_id": true}
)

// SystemIDKind classifies one parameter of a route pattern. params is the
// matched parameters, for the routes whose id's kind is named by another one.
func SystemIDKind(pattern, key string, params map[string]string) IDKind {
	switch {
	case applicationParamKeys[key]:
		return IDApplication
	case key == "appVersionID":
		// The application whose skills are read: its version, whatever the
		// route's name says about skills.
		return IDVersion
	case versionParamKeys[key]:
		if strings.Contains(pattern, "skill") {
			return IDNone
		}
		return IDVersion
	case key == "entityID":
		// export/import names an application; a pin names whatever entityType
		// says. Every other entityID route (icon upload, moderation) never
		// reads an application by it.
		if strings.Contains(pattern, "/export_import/") {
			return IDApplication
		}
		if strings.Contains(pattern, "/pin/") {
			switch params["entityType"] {
			case "application", "agent", "pipeline":
				return IDApplication
			}
		}
	}
	return IDNone
}

// RefuseSystemApplications is the guard. It is a gate AFTER authentication (an
// apiGates member): root is the router it is asked to match the path against,
// which is how the route's parameters are known before the sub-routers route;
// access is the project membership gate (RequireProjectAccess), run first for
// a route that names an application, so a caller who is not a member of the
// project is refused exactly as before and the tenant's tables are read for
// members only.
func RefuseSystemApplications(root chi.Routes, checker SystemApplicationChecker, access func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if checker == nil || access == nil {
				next.ServeHTTP(w, r)
				return
			}
			// The same lookup the administration gates make
			// (internal/reqscope): one per request.
			matched, rctx := reqscope.FindRoute(root, r)
			if matched == "" {
				next.ServeHTTP(w, r)
				return
			}
			params := map[string]string{}
			for i, key := range rctx.URLParams.Keys {
				if i < len(rctx.URLParams.Values) {
					params[key] = rctx.URLParams.Values[i]
				}
			}
			project := params["projectID"]
			if project == "" {
				next.ServeHTTP(w, r)
				return
			}
			pattern := rctx.RoutePattern()
			type named struct {
				kind  IDKind
				value string
			}
			var ids []named
			for key, value := range params {
				if kind := SystemIDKind(pattern, key, params); kind != IDNone {
					ids = append(ids, named{kind, value})
				}
			}
			if len(ids) == 0 {
				next.ServeHTTP(w, r)
				return
			}
			// The membership gate reads {projectID} from the request's route
			// context, which this gate runs ahead of: hand it a request that
			// carries it, and continue with the untouched one.
			probe := chi.NewRouteContext()
			probe.URLParams.Add("projectID", project)
			probeRequest := r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, probe))
			access(http.HandlerFunc(func(w http.ResponseWriter, probed *http.Request) {
				for _, id := range ids {
					var (
						system bool
						err    error
					)
					if id.kind == IDApplication {
						system, err = checker.IsSystemApplication(probed.Context(), project, id.value)
					} else {
						system, err = checker.IsSystemVersion(probed.Context(), project, id.value)
					}
					if err != nil {
						// The route's own repository answers for itself (and
						// refuses a system application on its own); a failed
						// check must not turn every application route into a 500.
						slog.WarnContext(probed.Context(), "system application check failed", "error", err)
						continue
					}
					if system {
						apierr.Write(w, apierr.NotFound("application not found"))
						return
					}
				}
				next.ServeHTTP(w, r.WithContext(carryProjectVerified(r.Context(), probed.Context())))
			})).ServeHTTP(w, probeRequest)
		})
	}
}
