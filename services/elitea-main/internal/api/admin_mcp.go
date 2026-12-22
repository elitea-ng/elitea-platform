package api

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// adminMCPConsent is what a person can grant an MCP client on the consent page.
func adminMCPConsent(permissions auth.PermissionResolver) nativeauth.ResourceConsent {
	return adminmcp.Consent{Permissions: permissions}
}

// clientMetadataDocuments reads the client ID metadata documents of registered
// MCP clients through the egress guard: https and public addresses only. There
// is no allowlist, so no setting can open a private address to it.
func clientMetadataDocuments() *nativeauth.MetadataDocuments {
	return nativeauth.NewMetadataDocuments(
		egress.NewForSurface(egress.SurfaceClientMetadata, nil, egress.RequireHTTPS()).RoundTripper())
}

// exceptAgentSignIn keeps a middleware off the administration MCP endpoint and
// off the authorization endpoints that issue its tokens. It wraps the wildcard
// CORS policy: the MCP endpoint has an Origin rule of its own, and no page of
// another site has a reason to read an answer of the others (ADR-0064 decisions
// 1 and 11). The apps call them from native code, where CORS does not apply.
func exceptAgentSignIn(middleware func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		wrapped := middleware(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case nativeauth.AdminMCPPath, nativeapi.AuthorizePath, nativeapi.ContinuePath, nativeapi.DecisionPath,
				nativeapi.TokenPath, nativeapi.RevokePath:
				next.ServeHTTP(w, r)
				return
			}
			wrapped.ServeHTTP(w, r)
		})
	}
}

// mountAdminMCP mounts the administration MCP endpoint (ADR-0064) and its two
// discovery documents, beside the native authorization server that issues its
// tokens. The endpoint authenticates on its own: it is NOT behind the API
// group's Auth, whose cookies, API keys and personal access tokens it must not
// accept, and that middleware refuses this endpoint's tokens everywhere else.
//
// Every method is routed to the handler, so a switched-off endpoint answers
// 404 to all of them and never a 405 that says it exists.
//
// clientVersion is the one gate instance of the API group and of the project
// MCP server. The handler runs it after its own authentication, because the
// gate judges the client of an authenticated principal.
func mountAdminMCP(
	r chi.Router, cfg RouterConfig, recorder audit.Recorder, clientVersion func(http.Handler) http.Handler,
) {
	resource, _ := nativeauth.NewResources(cfg.PublicOrigin).ByPath(nativeauth.AdminMCPPath)
	tools, err := adminmcp.NewTools()
	if err != nil {
		panic(err) // the catalogue is a constant of this binary
	}
	handler := adminmcp.New(adminmcp.Config{
		PublicOrigin:  cfg.PublicOrigin,
		Enabled:       adminmcp.CachedSwitch(func(ctx context.Context) bool { return agenticadmin.Settings(ctx).Enabled }),
		Authenticator: nativeauth.NewResourceValidator(cfg.Pool, cfg.NativeClients, resource),
		Admit: func(ctx context.Context, person nativeauth.ResourcePerson) error {
			return adminmcp.AdmitResource(ctx, cfg.Pool, resource, person)
		},
		ClientVersion: clientVersion,
		Clients:       cfg.NativeClients,
		Tools:         tools,
		Audit:         recorder,
		AuthorizePath: nativeapi.AuthorizePath,
		TokenPath:     nativeapi.TokenPath,
		RevokePath:    nativeapi.RevokePath,
	})
	r.Group(func(r chi.Router) {
		r.Use(apimw.NoStore)
		r.Handle(nativeauth.AdminMCPPath, handler)
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			r.MethodFunc(method, adminmcp.ProtectedResourceMetadataPath, handler.ServeProtectedResourceMetadata)
			r.MethodFunc(method, adminmcp.AuthorizationServerMetadataPath, handler.ServeAuthorizationServerMetadata)
		}
	})
}
