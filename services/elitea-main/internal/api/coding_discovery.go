package api

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// codingResourceServed is the ONE place that says which resources of an `mcp`
// sign-in are open: the discovery documents are served for exactly these, the
// 401 of exactly these names them, and (through codingclients.State.Open and
// CodingAdmission) a token is issued for, and read at, exactly these.
//
// The administration endpoint is open while the switch of agentic
// administration is on. The project MCP server and the model endpoint are
// CLOSED unless their switch of the coding_clients section is on, and the
// project MCP server only while the issuer is codingmeta.IssuerNative.
func codingResourceServed(adminEnabled func(context.Context) bool) func(context.Context, nativeauth.ResourceKind) bool {
	return func(ctx context.Context, kind nativeauth.ResourceKind) bool {
		if kind == nativeauth.ResourceAdminMCP {
			return adminEnabled(ctx)
		}
		return codingclients.Settings(ctx).Open(kind)
	}
}

// newCodingDiscovery builds the handler of the discovery documents of the
// three resources.
func newCodingDiscovery(cfg RouterConfig) *codingmeta.Handler {
	adminEnabled := adminmcp.CachedSwitch(func(ctx context.Context) bool { return agenticadmin.Settings(ctx).Enabled })
	config := codingmeta.Config{
		PublicOrigin:  cfg.PublicOrigin,
		Served:        codingResourceServed(adminEnabled),
		AdminScopes:   adminaccess.AgentScopes(),
		AuthorizePath: nativeapi.AuthorizePath,
		TokenPath:     nativeapi.TokenPath,
		RevokePath:    nativeapi.RevokePath,
	}
	if cfg.NativeClients != nil {
		config.Clients = cfg.NativeClients.Clients
	}
	return codingmeta.New(config)
}

// mountCodingDiscovery mounts the RFC 9728 documents of the project MCP server
// and the model endpoint, and the RFC 8414 document of the native authorization
// server, above the Auth group: a client reads them before it holds a token.
// With governed inbound MCP configured the project MCP document is the
// governed one, as before (see codingmeta.Handler.ProjectMCPDocument).
func mountCodingDiscovery(r chi.Router, cfg RouterConfig, coding *codingmeta.Handler) {
	var governed http.Handler
	if cfg.GovernedMCPInbound != nil {
		governed = http.HandlerFunc(cfg.GovernedMCPInbound.ServeMetadata)
	}
	project := coding.ProjectMCPDocument(governed, func(ctx context.Context) codingmeta.Issuer { return codingclients.Settings(ctx).Issuer })
	r.Method(http.MethodGet, v2mcp.ProtectedResourceMetadataPrefix+"/app/{projectID}/mcp", project)
	if governed != nil {
		r.Method(http.MethodGet, v2mcp.ProtectedResourceMetadataPrefix+"/app/{projectID}/mcp/*", project)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		r.MethodFunc(method, v2mcp.ProtectedResourceMetadataPrefix+nativeauth.ModelPath, coding.ServeModel)
		if cfg.NativeClients != nil && cfg.NativeStore != nil {
			r.MethodFunc(method, adminmcp.AuthorizationServerMetadataPath, coding.ServeAuthorizationServer)
		}
	}
}

// challengeAround puts a challenge middleware outside an authentication
// middleware, so a 401 of the authentication carries it.
func challengeAround(challenge, authenticate func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return challenge(authenticate(next)) }
}
