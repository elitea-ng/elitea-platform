package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	agentexecutionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentexecution"
	applicationskillsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applicationskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/browsersessions"
	configurationapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	deepwikiapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	desktopopsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/desktopops"
	indexingapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/indexing"
	indextypesapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/indextypes"
	inventoryapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	localturnsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/localturns"
	notificationsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/notifications"
	projectinfoapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projectinfo"
	v2projects "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projects"
	promptcontextreadsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/promptcontextreads"
	v2social "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
	workspacehandoffapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/workspacehandoff"
)

var ErrInvalidProductionAuthRoutes = errors.New("invalid production authentication routes")

// ProductionAuthRoutes is the Form plane's browser sign-in surface. It is
// composed only while Form sign-in is enabled (ELITEA_FORM_LOGIN_ENABLED);
// otherwise /auth belongs to the single sign-on plane when one is configured,
// and is absent (404) when none is.
//
// It used to pair the browser surface with /internal/auth/main, the
// forward-auth edge that projected an X-Auth-* identity. That edge is gone
// (#1359): elitea-main reads the Form session cookie itself
// (apimw.AuthConfig.FormSessions), so nothing calls an auth edge any more.
type ProductionAuthRoutes struct {
	browser http.Handler
}

func NewProductionAuthRoutes(browser http.Handler) (*ProductionAuthRoutes, error) {
	if browser == nil {
		return nil, ErrInvalidProductionAuthRoutes
	}
	return &ProductionAuthRoutes{browser: browser}, nil
}

// NewRouter builds the single production route composition. It used to
// branch on prototypeCompatibilityRequested(cfg) between this function's own
// inline "reviewed production router" build (mountReviewedProductionRoutes +
// mountArtifactRoutes, gated on cfg.Current* only) and newProductionRouter's
// broader registration set. That predicate is true whenever any of
// Auth.Client/Validator/SessionHandler/OIDCHandler, AppsRepo, SkillsRepo,
// FoldersRepo, TagsRepo, AnalyticsRepo, ConvsRepo, WebhookRepo, EventSource,
// or LLMProxy is set — and cmd/elitea-main/main.go's composition root always
// sets AppsRepo, ConvsRepo, SkillsRepo, FoldersRepo, TagsRepo, AnalyticsRepo,
// and WebhookRepo. Every real deployment therefore always took the
// newProductionRouter branch; the inline build was unreachable dead code
// (#243). It is removed here rather than made reachable: newProductionRouter
// already calls mountReviewedProductionRoutes and mountArtifactRoutes
// unconditionally, so the route surface for a main.go-shaped config is
// unchanged.
func NewRouter(cfg RouterConfig) chi.Router {
	return newProductionRouter(cfg)
}

// mountReviewedProductionRoutes is the single registration source for every
// current-compatibility route whose production authorization contract has been
// reviewed. A composition that also supplies the broad compatibility
// repositories (AppsRepo and the like) adds routes, but those additions must
// never remove or replace these admitted routes.
//
// It does not register promptcontextreadsapi.CurrentProjectContextPath:
// per internal/api/v2/promptcontextreads/CURRENT_PARITY_EVIDENCE.md, the
// router every real deployment reaches ("the compatibility router") has
// always mounted the chat-config path only, deferring project-context to
// newProductionRouter's own coreHandler.ProjectContext (router.go) even
// when CurrentPromptContextReads is composed — CurrentPromptContextReads'
// own project-context handler is real and RBAC-scoped, but was never wired
// to this exact HTTP path outside the dead branch #243 removed. Registering
// it here too would double-register the same method+path (chi panics on
// that) and would change real production's project-context default (its
// parity-verified default is enabled:true; coreHandler's prototype-stub
// default is enabled:false) — a behavior change caught by a visual
// regression test, not something this cleanup is meant to do.
//
// CROSS-CUTTING MIDDLEWARE. These routes are registered on the ROOT router,
// outside the /api/v2 group, and each handler carries its own apimw.Auth over
// the group's AuthConfig — so mounting them under the group's Auth would
// authenticate every request twice. Registered bare, they skipped everything
// else the group applies: an answer with no `Cache-Control: no-store`, no
// minimum-client-version 426 for an outdated native client, and no
// maintenance window. So every /api/v2 route below is registered in a group
// that applies NoStore in front of the handler's own Auth, and schedules
// `gates` (newProductionRouter's apiGates: Maintenance, then ClientVersion) to
// run right after it via apimw.AfterAuthentication — the position they hold in
// the group. Authentication itself is untouched: the same AuthConfig, the same
// refusals, once. router_cross_cutting_gates_test.go walks the composed router
// and fails on any /api/v2 route that answers without all three.
//
// The Form sign-in surface at the top is not an /api/v2 route and stays on the
// root as it was: neither a maintenance window nor a client version may close
// /auth.
func mountReviewedProductionRoutes(r chi.Router, cfg RouterConfig, gates []func(http.Handler) http.Handler) {
	if cfg.ProductionAuth != nil {
		// Exactly one browser-auth plane may own /auth. router.go mounts
		// the OIDC session lifecycle on that prefix when SessionHandler is
		// configured, and browserauth.BasePath is the same string — so composing
		// both planes panicked chi at startup ("attempting to Mount() a handler
		// on an existing path"). Three of their paths genuinely collide with
		// different semantics: /login (Form login page vs OIDC redirect),
		// /logout, and /auth_form/logout.
		//
		// That combination is not exotic: ELITEA_RUNTIME_ENABLED requires
		// production auth (cmd/elitea-main/main.go:686-688), so any OIDC
		// deployment that turns the runtime on lands here — which is what the
		// standalone stack does (#281). main.go's comment claiming the two "can
		// coexist" described an intent the router never implemented.
		//
		// OIDC wins the browser prefix, because it is the plane a browser in
		// such a deployment actually authenticates through. Single-plane
		// deployments are unaffected in either direction.
		//
		// cfg.SessionHandler, not cfg.Auth.SessionHandler: router.go:371 folds the
		// latter into the former before reaching here, and the OIDC mount at
		// router.go:408 tests exactly this field. Testing the other one would
		// miss a caller that sets the top-level field directly and panic again.
		if cfg.SessionHandler == nil {
			mountFormBrowserRoutes(r, cfg.ProductionAuth.browser)
		}
	}
	r.Group(func(r chi.Router) {
		r.Use(apimw.NoStore)
		r.Use(apimw.AfterAuthentication(gates...))
		mountReviewedAPIRoutes(r, cfg)
	})
}

// mountReviewedAPIRoutes registers the reviewed /api/v2 routes on r, which
// mountReviewedProductionRoutes has already given the group's cross-cutting
// middleware.
func mountReviewedAPIRoutes(r chi.Router, cfg RouterConfig) {
	if cfg.CurrentProjectList != nil {
		r.Method(http.MethodGet, v2projects.CurrentProjectListPath, cfg.CurrentProjectList)
	}
	if cfg.CurrentSocialAuthors != nil {
		r.Method(http.MethodGet, v2social.CurrentAuthorsPath, cfg.CurrentSocialAuthors)
		r.Method(http.MethodGet, v2social.CurrentAuthorsDefaultPath, cfg.CurrentSocialAuthors)
	}
	if cfg.CurrentSocialAvatar != nil {
		r.Method(http.MethodGet, v2social.CurrentAvatarPath, cfg.CurrentSocialAvatar)
		r.Method(http.MethodPut, v2social.CurrentAvatarPath, cfg.CurrentSocialAvatar)
	}
	if cfg.CurrentProjectInfo != nil {
		r.Method(http.MethodGet, projectinfoapi.CurrentProjectInfoPath, cfg.CurrentProjectInfo)
	}
	if cfg.CurrentIndexTypes != nil {
		r.Method(http.MethodGet, indextypesapi.CurrentIndexTypesPath, cfg.CurrentIndexTypes)
	}
	if cfg.CurrentApplicationSkills != nil {
		r.Method(http.MethodGet, applicationskillsapi.CurrentApplicationSkillsPath, cfg.CurrentApplicationSkills)
	}
	if cfg.CurrentPromptContextReads != nil {
		r.Method(http.MethodGet, promptcontextreadsapi.CurrentChatConfigPath, cfg.CurrentPromptContextReads)
	}
	if cfg.CurrentConfigurationAvailable != nil {
		r.Method(http.MethodGet, configurationapi.CurrentAvailablePath, cfg.CurrentConfigurationAvailable)
		r.Method(http.MethodGet, configurationapi.CurrentAvailableSlashPath, cfg.CurrentConfigurationAvailable)
		r.Method(http.MethodGet, configurationapi.CurrentAvailableProjectPath, cfg.CurrentConfigurationAvailable)
	}
	// The reviewed Configurations routes shadow the compatibility routes at
	// the same patterns (reviewed_route_shadow_test.go pins which), so they
	// carry the same gate: the central branch of the guarded project settings
	// (ADR-0059 R0.6b) and the guarded-type rule (#3024). That gate is an
	// administration gate, and the mark tells the maintenance window so, as
	// the compatibility route's middleware does. The gate marks itself too,
	// but inside the composed handler, where the router's walk of the route
	// middlewares cannot see it; this mark is the one the walk reads.
	configurationRoutes := r.With(apimw.MarkAdministrationRoute)
	// The read by id and the three writes also apply the compatibility
	// routes' tracing rule in their handlers (#3032); the mark says so to the
	// same walk.
	tracingRoutes := configurationRoutes.With(configurationapi.MarkTracingRule)
	if cfg.CurrentConfigurationRead != nil {
		configurationRoutes.Method(http.MethodGet, configurationapi.CurrentConfigurationListPath, cfg.CurrentConfigurationRead)
		tracingRoutes.Method(http.MethodGet, configurationapi.CurrentConfigurationDetailsPath, cfg.CurrentConfigurationRead)
	}
	if cfg.CurrentConfigurationTypes != nil {
		r.Method(http.MethodGet, configurationapi.CurrentConfigurationTypesPath, cfg.CurrentConfigurationTypes)
	}
	if cfg.CurrentConfigurationMutation != nil {
		tracingRoutes.Method(http.MethodPost, configurationapi.CurrentConfigurationListPath, cfg.CurrentConfigurationMutation)
		tracingRoutes.Method(http.MethodPut, configurationapi.CurrentConfigurationDetailsPath, cfg.CurrentConfigurationMutation)
		tracingRoutes.Method(http.MethodDelete, configurationapi.CurrentConfigurationDetailsPath, cfg.CurrentConfigurationMutation)
	}
	if cfg.ProductionRuntime != nil {
		r.Method(http.MethodPost, "/api/v2"+runtimeValidationPath, cfg.ProductionRuntime.validation)
		r.Method(http.MethodGet, "/api/v2"+runtimeEventsPath, cfg.ProductionRuntime.executionEvents)
		if cfg.ProductionRuntime.assistantEvents != nil {
			r.Method(http.MethodGet, ConsoleAssistantEventsPath, cfg.ProductionRuntime.assistantEvents)
		}
	}
	if cfg.CurrentIndexStart != nil {
		r.Method(http.MethodPost, indexingapi.CurrentIndexStartPath, cfg.CurrentIndexStart)
	}
	// The DeepWiki facade. Each method is registered separately because the
	// two that share the invocation path do NOT share a permission: polling is
	// a read and cancelling is not.
	if cfg.DeepWiki != nil {
		r.Method(http.MethodGet, deepwikiapi.SlotsPath, cfg.DeepWiki)
		r.Method(http.MethodPost, deepwikiapi.InvokePath, cfg.DeepWiki)
		r.Method(http.MethodGet, deepwikiapi.InvocationPath, cfg.DeepWiki)
		r.Method(http.MethodDelete, deepwikiapi.InvocationPath, cfg.DeepWiki)
	}
	// The SECOND provider facade, mounted the same way as the first. Four
	// lines, because providerhost/{facade,proxy,spi} carry everything the two
	// have in common — which is what ADR-0012's budget was measuring.
	if cfg.Inventory != nil {
		r.Method(http.MethodGet, inventoryapi.SlotsPath, cfg.Inventory)
		r.Method(http.MethodPost, inventoryapi.InvokePath, cfg.Inventory)
		r.Method(http.MethodGet, inventoryapi.InvocationPath, cfg.Inventory)
		r.Method(http.MethodDelete, inventoryapi.InvocationPath, cfg.Inventory)
	}
	if cfg.CurrentAgentStart != nil {
		r.Method(http.MethodPost, agentexecutionapi.CurrentApplicationStartPath, cfg.CurrentAgentStart)
		r.Method(http.MethodPost, agentexecutionapi.CurrentRegenerationPath, cfg.CurrentAgentStart)
		r.Method(http.MethodPost, agentexecutionapi.CurrentContinuationPath, cfg.CurrentAgentStart)
	}
	if cfg.CurrentOrchestratorCapabilities != nil {
		r.Method(http.MethodPost, agentexecutionapi.CurrentOrchestratorSearchPath, cfg.CurrentOrchestratorCapabilities)
		r.Method(http.MethodPost, agentexecutionapi.CurrentOrchestratorDescribePath, cfg.CurrentOrchestratorCapabilities)
	}
	if cfg.CurrentNodeRecovery != nil {
		r.Method(http.MethodGet, agentexecutionapi.CurrentNodeRecoveryPath, cfg.CurrentNodeRecovery)
		r.Method(http.MethodPost, agentexecutionapi.CurrentNodeRecoveryActionPath, cfg.CurrentNodeRecovery)
	}
	if cfg.CurrentExecutionInterrupts != nil {
		r.Method(http.MethodGet, agentexecutionapi.CurrentExecutionInterruptsPath, cfg.CurrentExecutionInterrupts)
		r.Method(http.MethodPost, agentexecutionapi.CurrentExecutionInterruptDecisionPath, cfg.CurrentExecutionInterrupts)
	}
	if cfg.CurrentExternalWaits != nil {
		r.Method(http.MethodGet, agentexecutionapi.CurrentExternalWaitsPath, cfg.CurrentExternalWaits)
		r.Method(http.MethodPost, agentexecutionapi.CurrentExternalWaitCheckPath, cfg.CurrentExternalWaits)
		r.Method(http.MethodPost, agentexecutionapi.CurrentExternalWaitContinuePath, cfg.CurrentExternalWaits)
	}
	if cfg.CurrentAgentCancel != nil {
		r.Method(http.MethodDelete, agentexecutionapi.CurrentAgentCancelPath, cfg.CurrentAgentCancel)
	}
	if cfg.CurrentAgentSteering != nil {
		r.Method(http.MethodPost, agentexecutionapi.CurrentAgentSteeringPath, cfg.CurrentAgentSteering)
		r.Method(http.MethodGet, agentexecutionapi.CurrentAgentSteeringPath, cfg.CurrentAgentSteering)
		r.Method(http.MethodPatch, agentexecutionapi.CurrentAgentSteeringItemPath, cfg.CurrentAgentSteering)
		r.Method(http.MethodDelete, agentexecutionapi.CurrentAgentSteeringItemPath, cfg.CurrentAgentSteering)
		r.Method(http.MethodPost, agentexecutionapi.CurrentAgentSteeringHandOffPath, cfg.CurrentAgentSteering)
	}
	if cfg.CurrentLocalTurns != nil {
		r.Method(http.MethodPost, localturnsapi.StartPath, cfg.CurrentLocalTurns)
		r.Method(http.MethodPost, localturnsapi.CommitPath, cfg.CurrentLocalTurns)
		r.Method(http.MethodPost, localturnsapi.ScreenshotPath, cfg.CurrentLocalTurns)
		r.Method(http.MethodPost, localturnsapi.RunBriefPath, cfg.CurrentLocalTurns)
		r.Method(http.MethodPost, localturnsapi.RunCheckPath, cfg.CurrentLocalTurns)
		r.Method(http.MethodPost, localturnsapi.HandFloorPath, cfg.CurrentLocalTurns)
		r.Method(http.MethodPost, localturnsapi.HandSkipPath, cfg.CurrentLocalTurns)
	}
	if cfg.CurrentWorkspaceHandoff != nil {
		for _, route := range workspacehandoffapi.Methods {
			r.Method(route.Method, route.Pattern, cfg.CurrentWorkspaceHandoff)
		}
	}
	if cfg.CurrentResolvedVersion != nil {
		r.Method(http.MethodGet, desktopopsapi.ResolvedVersionPath, cfg.CurrentResolvedVersion)
	}
	if cfg.CurrentRemoteToolkit != nil {
		r.Method(http.MethodPost, desktopopsapi.RemoteToolkitPath, cfg.CurrentRemoteToolkit)
		// The platform MCP server has no saved toolkit, so no toolkit id in its path. Without its
		// own line the call would reach the toolkit route with "platform_mcp" as the id.
		r.Method(http.MethodPost, desktopopsapi.RemotePlatformPath, cfg.CurrentRemoteToolkit)
	}
	if cfg.CurrentChildTurns != nil {
		r.Method(http.MethodPost, desktopopsapi.ChildTurnStartPath, cfg.CurrentChildTurns)
		r.Method(http.MethodGet, desktopopsapi.ChildTurnReadPath, cfg.CurrentChildTurns)
	}
	// One handler, two verbs, two permissions. They are registered separately
	// because the route resolves a different permission per verb — polling is a
	// read and stopping is not — the same reason the DeepWiki facade above
	// registers its shared path twice.
	if cfg.CurrentApplicationTask != nil {
		r.Method(http.MethodGet, agentexecutionapi.CurrentApplicationTaskPath, cfg.CurrentApplicationTask)
		r.Method(http.MethodDelete, agentexecutionapi.CurrentApplicationTaskPath, cfg.CurrentApplicationTask)
	}
	if cfg.CurrentIndexCancel != nil {
		r.Method(http.MethodDelete, indexingapi.CurrentIndexCancelPath, cfg.CurrentIndexCancel)
	}
	if cfg.CurrentIndexMeta != nil {
		r.Method(http.MethodGet, indexingapi.CurrentIndexMetaListPath, cfg.CurrentIndexMeta)
	}
	if cfg.CurrentIndexMetaDelete != nil {
		r.Method(
			indexingapi.SourceOnlyIndexDeleteMethod,
			indexingapi.CurrentIndexMetaDeletePath,
			cfg.CurrentIndexMetaDelete,
		)
	}
	if cfg.CurrentIndexConfiguration != nil {
		r.Method(
			indexingapi.CurrentIndexConfigurationMethod,
			indexingapi.CurrentIndexConfigurationPath,
			cfg.CurrentIndexConfiguration,
		)
	}
	if cfg.CurrentIndexScheduleUpdate != nil {
		r.Method(
			indexingapi.SourceOnlyIndexScheduleMethod,
			indexingapi.SourceOnlyIndexSchedulePath,
			cfg.CurrentIndexScheduleUpdate,
		)
	}
	if cfg.CurrentIndexScheduleDelete != nil {
		r.Method(
			indexingapi.SourceOnlyIndexScheduleDeleteMethod,
			indexingapi.SourceOnlyIndexScheduleDeletePath,
			cfg.CurrentIndexScheduleDelete,
		)
	}
	if cfg.CurrentNotifications != nil {
		r.Method(http.MethodGet, notificationsapi.CurrentNotificationsPath, cfg.CurrentNotifications)
		r.Method(http.MethodPut, notificationsapi.CurrentNotificationsPath, cfg.CurrentNotifications)
		r.Method(http.MethodDelete, notificationsapi.CurrentNotificationsPath, cfg.CurrentNotifications)
		r.Method(http.MethodGet, notificationsapi.CurrentNotificationPath, cfg.CurrentNotifications)
		r.Method(http.MethodPut, notificationsapi.CurrentNotificationPath, cfg.CurrentNotifications)
		r.Method(http.MethodDelete, notificationsapi.CurrentNotificationPath, cfg.CurrentNotifications)
	}
	if cfg.BrowserSessionView != nil {
		r.Method(http.MethodGet, browsersessions.ViewPath, cfg.BrowserSessionView)
	}
	if cfg.CurrentNotificationEvents != nil {
		r.Method(
			http.MethodGet,
			notificationsapi.CurrentNotificationEventsPath,
			cfg.CurrentNotificationEvents,
		)
	}
	if cfg.CurrentNotificationPush != nil {
		r.Method(http.MethodGet, notificationsapi.PushConfigPath, cfg.CurrentNotificationPush)
		r.Method(http.MethodPost, notificationsapi.PushSubscriptionsPath, cfg.CurrentNotificationPush)
		r.Method(http.MethodDelete, notificationsapi.PushSubscriptionsPath, cfg.CurrentNotificationPush)
	}
	if cfg.CurrentModelCatalog != nil {
		r.Method(http.MethodGet, configurationapi.CurrentModelCatalogPath, cfg.CurrentModelCatalog)
	}
	if cfg.CurrentModelDefault != nil {
		r.Method(http.MethodPost, configurationapi.CurrentModelDefaultPath, cfg.CurrentModelDefault)
	}
	// /llm is mounted exclusively by newProductionRouter (see its "/llm has one
	// composed backend" comment) — the sole caller of this function, so a
	// second /llm registration here would double-mount and panic (chi
	// disallows mounting the same pattern twice).
	//
	// This function used to add a last-resort `r.Handle("/llm/*", ...)` for the
	// LiteLLM facade whenever neither gateway backend was composed. That facade
	// is gone: the Bifrost gateway reads per-project credentials and models
	// from p_{projectID}.configuration directly, so there is no push-model
	// proxy left to fall back to. Nothing may reintroduce that fallback.
	//
	// With no backend composed, NewRouter registers the /llm path with the
	// not-configured handler, which answers 503 llm_gateway_not_configured
	// (issue #463). This comment previously said the path was left unregistered
	// so that a missing LLM_GATEWAY_URL "fails visibly". A 404 is not visible:
	// it is the same answer a misspelt path gets, and the chart shipped the
	// empty value by default, so every Kubernetes install answered it. The 503
	// keeps the refusal and names the variable that causes it.
}
