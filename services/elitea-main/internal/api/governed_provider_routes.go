package api

import (
	"net/http"
	"sync/atomic"

	"github.com/go-chi/chi/v5"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	v2toolkits "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
)

// The two toolkit reads the provider bridge makes for a governed run (#4015,
// ADR-0039 A1.6): the toolkit row and the type catalogue, as the run's actor,
// in the run's project.
const (
	governedToolkitRowPath     = "/api/v2/elitea_core/tool/prompt_lib/{projectID}/{toolkitID}"
	governedToolkitSchemasPath = "/api/v2/elitea_core/toolkits/prompt_lib/{projectID}"
)

// GovernedProviderToolkits is the late-bound handler of those two reads.
//
// IT IS NEVER MOUNTED ON THE PUBLIC ROUTER. The router builds it (it owns the
// toolkit handler and the permission gates) and binds it here; the
// composition root hands it to the provider bridge alone, which serves its
// in-process calls for a governed run's token on it. Its routes admit the
// run token for AudienceProviderTools only, and only for the token's own
// project; the public routes of the same paths keep refusing the token.
type GovernedProviderToolkits struct {
	handler atomic.Pointer[http.Handler]
}

// NewGovernedProviderToolkits is an unbound handler: 503 until the router
// binds it.
func NewGovernedProviderToolkits() *GovernedProviderToolkits { return &GovernedProviderToolkits{} }

func (g *GovernedProviderToolkits) bind(handler http.Handler) {
	if g != nil && handler != nil {
		g.handler.Store(&handler)
	}
}

func (g *GovernedProviderToolkits) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g != nil {
		if handler := g.handler.Load(); handler != nil {
			(*handler).ServeHTTP(w, r)
			return
		}
	}
	http.Error(w, "the governed provider toolkit routes are not composed", http.StatusServiceUnavailable)
}

// governedProviderToolkitRoutes are the two reads behind the run-token
// authentication auth names and the same permissions their public routes
// require.
func governedProviderToolkitRoutes(
	auth apimw.AuthConfig,
	permission func(string) func(http.Handler) http.Handler,
	toolkits *v2toolkits.Handler,
) http.Handler {
	// Per route, not router.Use: the scope reads the matched route's
	// {projectID}, which a router-level middleware runs before.
	authenticate := apimw.Auth(auth)
	router := chi.NewRouter()
	router.With(authenticate, permission("models.applications.tool.details")).Get(governedToolkitRowPath, toolkits.Get)
	router.With(authenticate, permission("models.applications.toolkits.details")).Get(governedToolkitSchemasPath, toolkits.ListTypeSchemas)
	return router
}
