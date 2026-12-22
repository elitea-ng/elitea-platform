package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	v2adminconsole "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	platformauth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// exceptAdminMCP keeps a middleware off the administration MCP endpoint. It
// wraps the wildcard CORS policy: that endpoint has an Origin rule of its own,
// and an `Access-Control-Allow-Origin: *` beside it would contradict it
// (ADR-0064 decision 1).
func exceptAdminMCP(middleware func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		wrapped := middleware(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == nativeauth.AdminMCPPath {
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
	resolver platformauth.PermissionResolver,
) {
	resource, _ := nativeauth.NewResources(cfg.PublicOrigin).ByPath(nativeauth.AdminMCPPath)
	roles := cfg.ConsoleRoles
	if roles == nil && cfg.Pool != nil {
		roles = v2adminconsole.NewPostgresRoles(cfg.Pool)
	}
	elevations := cfg.ConsoleElevations
	if elevations == nil && cfg.Pool != nil {
		elevations = v2adminconsole.NewPostgresElevationReader(cfg.Pool)
	}
	console := v2adminconsole.NewHandler(resolver, roles, elevations)
	// The step runner: one admission function, the audit slot and recorder of
	// the REST routes, and the elevation and read limit asked on every call.
	runner := steprunner.New(steprunner.Config{
		Resolver: resolver,
		Audit:    recorder,
		Elevation: func(ctx context.Context, userID int64, at time.Time) (bool, error) {
			if cfg.Pool == nil {
				// No database to ask: the answer is unknown, and unknown refuses.
				return false, errors.New("admin mcp: no database to read the elevation from")
			}
			return adminaccess.ActiveElevation(ctx, cfg.Pool, userID, at)
		},
		ReadsPerHour: func(ctx context.Context) int { return agenticadmin.Settings(ctx).RateLimits.ReadsPerHour },
	})
	tools, err := adminmcp.NewTools(adminmcp.HandTools(adminmcp.HandDeps{
		Runner: runner,
		Document: func(ctx context.Context, user platformauth.User) (any, error) {
			return console.Document(ctx, user)
		},
		Refusals: refusalReader(cfg.Pool),
		RoleNames: func(ctx context.Context, permissions []string) ([]string, error) {
			if roles == nil {
				return nil, nil
			}
			granting, err := roles.GrantingRoles(ctx, permissions)
			names := make([]string, 0, len(granting))
			for _, role := range granting {
				names = append(names, role.Name)
			}
			return names, err
		},
	})...)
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
		ToolAccess: func(ctx context.Context, user platformauth.User) bool {
			resolution, err := resolver.ResolvePermissions(ctx, user, platformauth.PermissionModeAdministration, "")
			return err == nil && len(resolution.Permissions) > 0
		},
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

// refusalReader is the audit reader of explain_refusal; a router composed
// without a database gets none, and the tool then fails with a clean error
// instead of dereferencing a nil pool.
func refusalReader(pool *pgxpool.Pool) adminmcp.RefusalSource {
	if pool == nil {
		return nil
	}
	return adminmcp.NewPostgresRefusals(pool)
}
