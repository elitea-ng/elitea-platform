package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/elicitation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/reads"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/gateway"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	v2adminconsole "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminassistant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminplans"
	v2branding "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/branding"
	v2budgets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/budgets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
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
// tokens, and answers the plan store it built (nil without a database). The
// endpoint authenticates on its own: it is NOT behind the API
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
	resolver auth.PermissionResolver, brand func(context.Context) string,
) *plans.Service {
	var planStore *plans.Service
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
		Elevation: func(ctx context.Context, userID objectids.UserID, at time.Time) (bool, error) {
			if cfg.Pool == nil {
				// No database to ask: the answer is unknown, and unknown refuses.
				return false, errors.New("admin mcp: no database to read the elevation from")
			}
			return adminaccess.ActiveElevation(ctx, cfg.Pool, userID, at)
		},
		ReadsPerHour: func(ctx context.Context) int { return agenticadmin.Settings(ctx).RateLimits.ReadsPerHour },
	})
	catalogue, err := reads.Load()
	if err != nil {
		panic(err) // the read catalogue is a file of this binary
	}
	readTools := adminmcp.ReadTools(adminmcp.ReadDeps{
		Runner: runner, Catalogue: catalogue,
		// The finished router, so every read passes the route's own gates.
		Getter:               routerGetter{root: r, catalogue: catalogue},
		PersonalDataExternal: func(ctx context.Context) bool { return agenticadmin.Settings(ctx).PersonalDataExternal },
	})
	// The plan store, the three plan verbs and the write tools (plan_set_budget so
	// far). The step kinds are those of the write tools.
	var verbTools []adminmcp.Tool
	if cfg.Pool != nil {
		writes := func(ctx context.Context) bool { return agenticadmin.Settings(ctx).WritesEnabled }
		// The step kinds of the write tools. They write through the functions the
		// REST routes use (the budgets handler, the budget alert store).
		budgetDeps := adminmcp.BudgetDeps{
			Runner: runner, Budgets: v2budgets.NewHandler(cfg.Pool), Alerts: gateway.NewBudgetAlertStore(cfg.Pool), Writes: writes,
		}
		// The three plan tools that write through the console's routes. The
		// caller is made from the finished router, like the getter of the reads.
		facts, caller := newPlanFacts(cfg.Pool), newRouterCaller(r)
		onboardDeps := adminmcp.OnboardDeps{Runner: runner, Facts: facts, Routes: caller, Budgets: budgetDeps.Budgets, Writes: writes}
		accessDeps := adminmcp.AccessDeps{Runner: runner, Facts: facts, Routes: caller, Writes: writes}
		providerDeps := adminmcp.ProviderDeps{Runner: runner, Facts: facts, Routes: caller, Writes: writes}
		ssoDeps := adminmcp.SSODeps{Runner: runner, Facts: facts, Routes: caller, Writes: writes}
		configDeps := adminmcp.ConfigDeps{Runner: runner, Facts: newConfigFacts(cfg.Pool), Routes: caller, Writes: writes}
		brandingDeps := adminmcp.BrandingEmailDeps{Runner: runner, Config: newConfigFacts(cfg.Pool), Email: newEmailFacts(cfg.EmailSettings), Routes: caller, Writes: writes}
		userDeps := adminmcp.UserDeps{Runner: runner, Facts: newUserFacts(cfg.Pool), Routes: caller, Writes: writes,
			PersonalDataExternal: func(ctx context.Context) bool { return agenticadmin.Settings(ctx).PersonalDataExternal }}
		allKinds := append(adminmcp.BudgetKinds(budgetDeps), adminmcp.OnboardKinds(onboardDeps)...)
		allKinds = append(append(allKinds, adminmcp.AccessKinds(accessDeps)...), adminmcp.ProviderKinds(providerDeps)...)
		allKinds = append(allKinds, adminmcp.SSOKinds(ssoDeps)...)
		allKinds = append(allKinds, adminmcp.ConfigKinds(configDeps)...)
		allKinds = append(allKinds, adminmcp.BrandingEmailKinds(brandingDeps)...)
		allKinds = append(allKinds, adminmcp.UserKinds(userDeps)...)
		kinds, err := plans.NewKinds(allKinds...)
		if err != nil {
			panic(err) // the kinds are constants of this binary
		}
		planStore, err = plans.NewService(plans.Config{
			Pool: cfg.Pool, Resolver: resolver, Grants: plans.PostgresGrants{Pool: cfg.Pool, ConsoleAssistantOn: func(ctx context.Context) bool {
				settings := agenticadmin.Settings(ctx)
				return settings.Enabled && settings.AssistantEnabled && !settings.ForcedOff
			}}, Runner: runner, Kinds: kinds,
			ConsoleURL:     func(id string) string { return cfg.PublicOrigin + adminplans.ConsolePath(id) },
			SlotURL:        func(id string, step int) string { return cfg.PublicOrigin + adminplans.SlotPath(id, step) },
			FingerprintKey: planFingerprintKey(cfg.SessionSecret), Slots: cfg.PlanSlots,
		})
		if err != nil {
			panic(err) // the dependencies are those of this function
		}
		budgetDeps.Plans = planStore
		onboardDeps.Plans, accessDeps.Plans, providerDeps.Plans, ssoDeps.Plans, configDeps.Plans = planStore, planStore, planStore, planStore, planStore
		brandingDeps.Plans, userDeps.Plans = planStore, planStore
		verbTools = append(adminmcp.PlanVerbTools(adminmcp.PlanDeps{
			Runner: runner, Plans: planStore, Writes: writes, Elicitations: elicitation.Store{Pool: cfg.Pool},
		}),
			adminmcp.BudgetTools(budgetDeps)...)
		verbTools = append(verbTools, adminmcp.OnboardTools(onboardDeps)...)
		verbTools = append(verbTools, adminmcp.AccessTools(accessDeps)...)
		verbTools = append(verbTools, adminmcp.ProviderTools(providerDeps)...)
		verbTools = append(verbTools, adminmcp.SSOTools(ssoDeps)...)
		verbTools = append(verbTools, adminmcp.ConfigTools(configDeps)...)
		verbTools = append(verbTools, adminmcp.BrandingEmailTools(brandingDeps)...)
		verbTools = append(verbTools, adminmcp.UserTools(userDeps)...)
	}
	tools, err := adminmcp.NewTools(append(append(adminmcp.HandTools(adminmcp.HandDeps{
		Runner: runner,
		Document: func(ctx context.Context, user auth.User) (any, error) {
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
	}), readTools...), verbTools...)...)
	if err != nil {
		panic(err) // the catalogue is a constant of this binary
	}
	if cfg.AdminAssistant != nil && cfg.Pool != nil {
		// The assistant's tools are these tools: one catalogue, one step runner.
		cfg.AdminAssistant.Set(adminmcp.NewAssistant(tools, cfg.Pool, agenticadmin.Settings, resolver, recorder))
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
		Reads:         catalogue,
		ProductName:   brand,
		Audit:         recorder,
		WritesEnabled: func(ctx context.Context) bool { return agenticadmin.Settings(ctx).WritesEnabled },
		ToolAccess: func(ctx context.Context, user auth.User) bool {
			resolution, err := resolver.ResolvePermissions(ctx, user, auth.PermissionModeAdministration, "")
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
		}
	})
	return planStore
}

// adminPlanPages is the handler of the plan pages over the store of the MCP
// endpoint: one store, so the page and the agent decide on the same plan. A
// deployment with no endpoint has no plans, and the routes answer 503.
func adminPlanPages(
	store *plans.Service, resolver auth.PermissionResolver, fresh *freshauth.Service, sessions func(*http.Request) []string,
) *adminplans.Handler {
	if store == nil {
		return adminplans.New(nil, resolver)
	}
	handler := adminplans.New(store, resolver)
	if fresh != nil && sessions != nil {
		// The approval of a critical plan: the person signs in again on the page.
		handler.WithApproval(adminplans.Approval{Store: store, Fresh: fresh, Sessions: sessions})
	}
	return handler
}

// adminAssistantPanel is the handler of the console assistant's panel. The hidden
// project's chat is the one every chat start goes through: the same start use
// case as the support assistant's, and the conversation repository.
func adminAssistantPanel(cfg RouterConfig, resolver auth.PermissionResolver, recorder audit.Recorder) *adminassistant.Handler {
	assistant := adminassistant.Config{
		Pool: cfg.Pool, Settings: agenticadmin.Settings, Resolver: resolver, Audit: recorder,
	}
	if cfg.SupportAssistantStart != nil {
		assistant.Start = cfg.SupportAssistantStart
	}
	if cfg.ConvsRepo != nil {
		assistant.Chat = cfg.ConvsRepo
	}
	if cfg.ConsoleAssistantModels != nil {
		assistant.Models = cfg.ConsoleAssistantModels
		assistant.PublicProject = apimw.PublicProjectID()
	}
	if cfg.ConsoleAssistantCancel != nil {
		assistant.Cancel = cfg.ConsoleAssistantCancel
	}
	return adminassistant.New(assistant)
}

// brandProductName is the product name of the deployment's brand, for the text
// the administration MCP endpoint writes (its resources and prompts). A pack
// that names no product gives "", and the text uses its default.
func brandProductName(source interface {
	Current(ctx context.Context) v2branding.Snapshot
}) func(context.Context) string {
	return func(ctx context.Context) string {
		if source == nil {
			return ""
		}
		if snapshot := source.Current(ctx); snapshot.Pack != nil {
			return strings.TrimSpace(snapshot.Pack.Product.Name)
		}
		return ""
	}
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

// planFingerprintKey derives the key of the plan fingerprints from the
// deployment's session secret, which every replica shares, for this purpose
// only. No secret (a test) is no key: the store then holds a key of its own
// process.
func planFingerprintKey(secret string) []byte {
	if secret == "" {
		return nil
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("elitea.admin_plans.fingerprint.v1"))
	return mac.Sum(nil)
}
