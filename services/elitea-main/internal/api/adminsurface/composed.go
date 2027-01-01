package adminsurface

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/oapiserver"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	v2adminconsole "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	v2agentidentity "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentidentity"
	v2auditchain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auditchain"
	v2configurations "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	v2credentialconsent "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialconsent"
	v2credentialgovernance "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialgovernance"
	v2credentialgrants "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialgrants"
	v2credentialprobe "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialprobe"
	v2credentialreferences "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialreferences"
	v2mandateattachments "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mandateattachments"
	v2retention "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/retention"
	v2safety "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/safety"
	v2security "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	v2telemetry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	safetyapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consolemode"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialchange"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/natsbus"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/posture"
	signalresponse "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// refusedDatabase names a database no connection reaches: port 1 of the
// loopback address refuses at once. pgxpool.New does not connect.
const refusedDatabase = "postgres://adminsurface@127.0.0.1:1/adminsurface?sslmode=disable&connect_timeout=1"

// Token is the bearer credential the composed router accepts for the
// synthetic principal. NativeToken is the same principal signed in through a
// native device session (desktop, mobile). It accepts no other.
const (
	Token       = "adminsurface-principal"
	NativeToken = "adminsurface-native-session"
)

// NativeClientID is the native client of the NativeToken session.
const NativeClientID = "adminsurface-native-client"

// Principal is the synthetic principal every driven request carries.
func Principal() auth.User {
	return auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001", Email: "adminsurface@test.local", AuthType: "token"}
}

// NativePrincipal is Principal signed in through a native device session: the
// Auth middleware classes a bearer principal with a native client as
// auth.CredentialKindNative.
func NativePrincipal() auth.User {
	user := Principal()
	user.NativeClientID = NativeClientID
	return user
}

// Composed is the composed production router with the recording resolver on
// every route, and the routes it mounts.
type Composed struct {
	Handler  http.Handler
	Resolver *Resolver
	Routes   []Route
}

// ComposedRouter builds the router of TestProductionRouterMatchesMainComposedRouteSurface
// (internal/api/production_router_test.go): the RouterConfig shape
// cmd/elitea-main always produces. On top of it: a credential for the
// synthetic principal, a project membership that always answers yes, and the
// recording resolver in the three resolver slots of RouterConfig.
//
// The pool is a real one whose every connection attempt is refused at once,
// not the zero pgxpool.Pool that test uses. The zero pool panics on its first
// query, and the maintenance middleware queries on the first request after its
// ten-second cache expires: which route that is depends on timing, so a route
// would turn unreached at random. A refused connection is an error every
// caller already handles, the same on every request.
//
// Keep its repository fields in step with that test: a field set there and not
// here is a route group Drive never sees.
func ComposedRouter() (Composed, error) {
	resolver := &Resolver{}
	pool, err := pgxpool.New(context.Background(), refusedDatabase)
	if err != nil {
		return Composed{}, err
	}
	suspensionHandler, err := v2safety.NewHandler(refusedSuspensions{})
	if err != nil {
		return Composed{}, err
	}
	// The reviewed Configurations routes, which shadow the compatibility
	// routes at the mode-less row patterns wherever cmd/elitea-main composes
	// them (#3024): Drive reads the gate production serves there. They carry
	// their own authentication, with this router's credential.
	configurationAuth := apimw.AuthConfig{Validator: tokenValidator{}, PrincipalValidator: principalValidator{},
		FormSessions: elevatedFormSessions{}}
	// The tracing rule over the same refused pool the compatibility handler
	// reads it through, so both fail closed alike (#3032).
	catalog, err := configurationapp.LoadPinnedCurrentAvailableCatalog()
	if err != nil {
		return Composed{}, err
	}
	configurationTracing, err := v2configurations.NewTracingRule(catalog, v2configurations.NewPostgresTracingAccess(pool))
	if err != nil {
		return Composed{}, err
	}
	configurationRead, err := v2configurations.NewCurrentConfigurationReadRoute(
		guardedSettingRows{}, surfacePublicProject, configurationAuth, resolver, configurationTracing)
	if err != nil {
		return Composed{}, err
	}
	configurationMutation, err := v2configurations.NewCurrentConfigurationMutationRoute(
		acceptedMutations{}, guardedSettingRows{}, configurationAuth, resolver, configurationTracing)
	if err != nil {
		return Composed{}, err
	}
	signalNotifier, err := notify.NewDispatcher(notify.DispatcherConfig{DB: pool, ProjectViews: notify.DenyProjectViews{}})
	if err != nil {
		return Composed{}, err
	}
	router := api.NewRouter(api.RouterConfig{
		Pool:                    pool,
		AppsRepo:                dbrepos.NewApplicationsRepo(pool),
		ConvsRepo:               dbrepos.NewConversationsRepo(pool),
		SkillsRepo:              dbrepos.NewSkillsRepo(pool),
		FoldersRepo:             dbrepos.NewFoldersRepo(pool),
		EntityFoldersRepo:       dbrepos.NewEntityFoldersRepo(pool),
		ConversationSkillsRepo:  dbrepos.NewConversationSkillsRepo(pool),
		DiscoveryClearancesRepo: dbrepos.NewDiscoveryClearanceList(pool),
		SkillTrustRepo:          dbrepos.NewSkillTrustRepo(pool),
		MemoriesRepo:            dbrepos.NewMemoriesRepo(pool),
		TagsRepo:                dbrepos.NewTagsRepo(pool),
		AnalyticsRepo:           dbrepos.NewAnalyticsRepo(pool),
		WebhookRepo:             dbrepos.NewWebhooksRepo(pool),
		SharedChatStore:         dbrepos.NewSharedChatLinksRepo(pool),
		SharedChatTranscript:    dbrepos.NewSharedChatLinksRepo(pool),
		NativeClients:           nativeauth.NewRegistry(nil, pool),
		NativeStore:             nativeauth.NewStore(pool, nativeauth.Config{}),
		// The security signal read API (ADR-0058 E5.2a) over the refused
		// pool, as cmd/elitea-main composes it over the real one.
		SecuritySignalStore: v2security.NewPostgresStore(pool),
		// The notification dispatcher behind the operator's run-now
		// (ADR-0058 E5.6b), over the refused pool and never started, as
		// cmd/elitea-main composes it over the real one.
		SecuritySignalNotifier: signalNotifier,
		// The rules API (ADR-0058 E5.13a) over the platform rule set and the
		// refused pool, as cmd/elitea-main composes it.
		SecuritySignalRules: surfaceSignalRules(pool),
		// The posture route (ADR-0058 E5.18) over the refused pool, as
		// cmd/elitea-main composes it: a source that cannot be read gives
		// no entry.
		SecuritySignalPosture: &posture.Reader{Sources: func() posture.Sources {
			return posture.Sources{DB: pool, Export: &auditexport.PostureConfig{Off: true}, Recipients: true}
		}},
		// The response engine behind the manual throttle and the responses'
		// list and early end (ADR-0058 E5.14a, E5.14b), over the refused
		// pool and never started, as cmd/elitea-main composes it.
		SecuritySignalResponses: surfaceSignalResponses(pool),
		// The live feed's bus (ADR-0058 E5.12): cmd/elitea-main gives the
		// stream route its NATS live-update bus. This one has no server:
		// the stream decides its gate first, then answers 503 when the
		// subscription fails, so Drive sees the gate and no stream opens.
		SecuritySignalFeed: surfaceNoBus{},
		// The client telemetry route (ADR-0058 E9.1c) is mounted either way
		// and makes no administration decision; production's sink forwards
		// to the collector and writes the recent window, this one discards.
		ClientTelemetrySink: v2telemetry.NopSink{},
		// The Client health read (ADR-0058 E9.12) over the refused pool, as
		// cmd/elitea-main composes it: a read that cannot reach the window
		// answers 503 past the gate.
		ClientHealth: dbrepos.NewClientTelemetryHealth(pool),
		// No database holds a maintenance window here: a variant with
		// Maintenance set opens one for its own requests.
		MaintenanceState: MaintenanceState,

		// Administration route groups the router mounts only when their
		// handler is set. cmd/elitea-main always sets RetentionAdmin, and sets
		// the four agent identity handlers with the governance flag on. Zero
		// handlers are enough: Drive reads the route gates in front of them,
		// and a handler that has nothing behind it answers the same way to
		// every request (ADR-0059 R0.1c: the action table is checked against
		// these routes too).
		RetentionAdmin:             v2retention.NewHandler(dbrepos.NewRetentionPolicyRepo(pool)),
		AgentIdentityAdmin:         &v2agentidentity.Handler{},
		CredentialGovernanceAdmin:  &v2credentialgovernance.Handler{},
		ExternalAgentIdentityAdmin: &v2agentidentity.ExternalHandler{},
		MandateAttachments:         &v2mandateattachments.Handler{},
		CredentialReferencesAdmin:  &v2credentialreferences.Handler{},
		ConsoleRoles:               noConsoleRoles{},
		// The controls of the elevation start (ADR-0059 R2.2c), all
		// composed as in cmd/elitea-main, so the start and the end routes are
		// on the driven surface. Their writes reach the refused pool.
		ElevationStart: api.ElevationStartControls{
			Events:            securityaudit.FailingAppender{Err: errors.New("no audit store in the surface router")},
			Notices:           adminaccess.WriteElevationNotices,
			SessionEnds:       endingSessions{},
			ProvisionalGrants: func() bool { return true },
		},

		// Route groups cmd/elitea-main sets that need no external service
		// here (ADR-0059 #2985; cmd/elitea-main surface_router_fields_test.go
		// lists every field production sets and this literal does not, each
		// with a reason). The credential use grants, the probe and the consent
		// flow decide in the default mode against {projectID}: set, Drive sees
		// that they make no administration decision instead of not seeing them.
		CredentialGrantsAdmin: &v2credentialgrants.Handler{},
		CredentialProbe:       &v2credentialprobe.Handler{},
		CredentialConsent:     &v2credentialconsent.Handler{},
		// The kill switch: the admin routes are mounted either way, but a nil
		// handler answers 503 where production's reaches its service.
		ExecutionSuspensions: suspensionHandler,
		// The audit export chain routes (ADR-0058 E4.15a) over the refused
		// pool, as cmd/elitea-main composes them over the real one; no
		// signing key here, so a re-anchor that passed its gate is refused.
		AuditChain: v2auditchain.NewHandler(&auditexport.ReanchorService{DB: pool}),
		// The administrator export sink routes (ADR-0058 E4.3b) over the
		// refused pool and no vault key, as cmd/elitea-main composes them
		// over the real one.
		AuditExportSinks: surfaceAuditExportSinks(pool),
		// The project export sinks (E4.13a) over the same services.
		ProjectAuditExportSinks: surfaceProjectAuditExportSinks(pool),
		// The gateway status reader: production reads elitea-llm-gateway over
		// gRPC; this one answers that the gateway is unreachable, which the
		// status route reports as a result. Set, the budget defaults answer
		// with cost budgets on, as production does.
		GatewayStatus: unreachableGateway{},
		// The credential change announcer (issue #3515): production
		// publishes on NATS after a credential row or vault write commits;
		// this one announces nothing, so the secrets and configuration
		// routes are composed with it as production composes them.
		CredentialChanges: silentCredentialChanges{},
		// Production composes these with ELITEA_CONFIGURATIONS_ENABLED (the
		// read) and ELITEA_CONFIGURATIONS_MUTATION_ENABLED (the writes).
		CurrentConfigurationRead:     configurationRead,
		CurrentConfigurationMutation: configurationMutation,

		// The Postgres recorder writes from a goroutine of its own, which
		// panics on the unconnected pool.
		// The Form session of an elevated variant (Variant.Elevation): the
		// one browser session the driver sends, so the elevation restriction
		// of the action table (ADR-0059 R2.8a) is driven too. A request with
		// a bearer credential never reads it.
		Auth: api.AuthDeps{FormSessions: elevatedFormSessions{}},

		AuditRecorder:              requestAudit{},
		AuthValidator:              tokenValidator{},
		PrincipalValidator:         principalValidator{},
		ProjectAccessQuerier:       memberOfEveryProject{},
		PermissionResolver:         resolver,
		ProjectPermissionResolver:  resolver,
		ArtifactPermissionResolver: resolver,
		// The object store's public host of the markdown image host list
		// (ADR-0058 E3.13): a value, not a route, set so the surface builds
		// the platform settings handler as production does.
		ArtifactImageHosts: []string{"artifacts.example.com"},
	})
	set, err := oapiserver.CollectRoutes(router)
	if err != nil {
		return Composed{}, err
	}
	var routes []Route
	for _, p := range set.Patterns() {
		method, pattern, _ := strings.Cut(p, " ")
		routes = append(routes, Route{Method: method, Pattern: pattern})
	}
	return Composed{Handler: router, Resolver: resolver, Routes: routes}, nil
}

// The Configuration routes. The value handler resolves the permission a
// section declares only after it has found the section, so the value routes
// are driven once per section.
const (
	ConfigurationSchemas     = "/api/v2/console/plugin_config_schemas/{mode}"
	ConfigurationValues      = "/api/v2/console/plugin_config_values/console/{plugin}"
	ConfigurationSuggestions = "/api/v2/console/plugin_config_suggestions/{mode}/{key}"
)

// Options are the options Drive takes for the composed router: the permission
// table of internal/adminaccess as the probed universe, the synthetic
// principal's credential, and one variant per Configuration section on the
// two Configuration value routes. The sections are read from the router's own
// schema list, not from the source.
func (c Composed) Options() (Options, error) {
	opts := Options{
		Registry:     adminaccess.Names(),
		Authenticate: authenticate,
		Variants:     map[string][]Variant{},
	}
	sections, err := c.ConfigurationSections()
	if err != nil {
		return Options{}, err
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		route := Route{Method: method, Pattern: ConfigurationValues}.String()
		for _, section := range sections {
			opts.Variants[route] = append(opts.Variants[route], section.Variant())
		}
	}
	// A route that multiplexes actions on its body is driven once per action
	// the action table declares, with the body that selects it.
	for _, action := range adminaccess.ActionTable().Entries() {
		if action.Selector.In != adminaccess.SelectBody {
			continue
		}
		variant := Variant{Name: "action " + action.Selector.Value, Body: action.Selector.Body()}
		for _, mounted := range c.Routes {
			if mounted.Method != action.Method || adminaccess.RoutePattern(mounted.Pattern) != action.Pattern {
				continue
			}
			route := mounted.String()
			if !slices.ContainsFunc(opts.Variants[route], func(v Variant) bool { return v.Name == variant.Name }) {
				opts.Variants[route] = append(opts.Variants[route], variant)
			}
		}
	}
	// The central settings branch decides on the configuration type a
	// request names (ADR-0059 R0.6b): the list's `type` filter and the
	// create's body. A request that names none, or a credential type, is
	// refused to every grant, so the matrix reads these routes with a guarded
	// setting type. The row routes read the stored type: guardedSettingRows
	// answers one for the reviewed routes, and the compatibility {mode} routes
	// read the database this router does not have.
	for route, variant := range CentralSettingsVariants() {
		opts.Variants[route.String()] = append(opts.Variants[route.String()], variant)
	}
	// The checks the default request does not reach (ADR-0059 #2925).
	for route, variants := range SessionAndWindowVariants() {
		opts.Variants[route.String()] = append(opts.Variants[route.String()], variants...)
	}
	return opts, nil
}

// The routes the variants of SessionAndWindowVariants drive.
var (
	// TokenMint mints a personal access token. Its administration-mode
	// check runs for a native device session only (v2/auth
	// token_mint_policy.go): a browser session mints without it and every
	// other credential is refused first.
	TokenMint = Route{Method: http.MethodPost, Pattern: "/api/v2/auth/token/"}
	// MarketplaceListingUpdate features or delists a listing. Its
	// moderation check (eliteacore holdsModerationPermission) sits behind
	// the project's agent list gate and after the body is read. The reads
	// ask the same function, but hand its answer to a query, so no grant
	// changes what this router answers there.
	MarketplaceListingUpdate = Route{Method: http.MethodPatch,
		Pattern: "/api/v2/elitea_core/marketplace_listing/prompt_lib/{projectID}/{listingID}"}
	// PlatformSettings tells the SPA whether a window is open and whether
	// the caller bypasses it (eliteacore holdsMaintenanceBypass).
	PlatformSettings = Route{Method: http.MethodGet, Pattern: "/api/v2/elitea_core/platform_settings/prompt_lib"}
	// MaintenanceUserRoute is a route outside the administration surface,
	// driven with a window open: the maintenance gate is its only
	// administration-mode check.
	MaintenanceUserRoute = Route{Method: http.MethodGet, Pattern: "/api/v2/elitea_core/applications/prompt_lib/{projectID}"}
	// MaintenanceAdministrationRoute is a route of the surface outside the
	// paths a window leaves open (/api/v2/console and the others of
	// middleware.MaintenanceExempt), driven with a window open: the
	// maintenance gate asks first, then the route gate.
	MaintenanceAdministrationRoute = Route{Method: http.MethodPut,
		Pattern: "/api/v2/elitea_core/project_budget/console/{projectID}/budget"}
)

// The variant names. None has a space, so none selects an action of the
// action table (Entry.SelectorValue).
const (
	VariantNativeSession = "native_session"
	VariantModeration    = "moderation"
	VariantMaintenance   = "maintenance_window"
	// VariantBrowserSession drives a route as a standing Form browser
	// session: the elevation request routes refuse every other credential
	// before their gate (ADR-0059 R2.2b).
	VariantBrowserSession = "browser_session"
	// VariantReviewQueue drives the elevation list as the caller's review
	// queue (awaiting_review=true), which has a gate of its own (issue 3191).
	VariantReviewQueue = "review_queue"
)

// ElevationList is the elevation list route: the history, and with
// awaiting_review=true the caller's review queue.
var ElevationList = Route{Method: http.MethodGet, Pattern: "/api/v2/console/access/elevations"}

// ElevationRequestRoutes are the elevation request routes (ADR-0059 R2.2b)
// and the review routes (R2.9a).
// They take a browser session only and refuse the bearer token of the
// default request before any decision, so the browser session variant is the
// one that reaches their gates.
func ElevationRequestRoutes() []Route {
	return []Route{
		{Method: http.MethodPost, Pattern: "/api/v2/console/access/elevations"},
		{Method: http.MethodGet, Pattern: "/api/v2/console/access/elevations"},
		{Method: http.MethodGet, Pattern: "/api/v2/console/access/elevations/mine"},
		{Method: http.MethodGet, Pattern: "/api/v2/console/access/elevations/pending"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/access/elevations/{elevationID}/approve"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/access/elevations/{elevationID}/deny"},
		// The start and the early end (R2.2c).
		{Method: http.MethodPost, Pattern: "/api/v2/console/access/elevations/{elevationID}/start"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/access/elevations/{elevationID}/end"},
		// The review after use (R2.9a) takes a browser session only, too.
		{Method: http.MethodGet, Pattern: "/api/v2/console/access/elevations/{elevationID}/review"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/access/elevations/{elevationID}/review"},
		{Method: http.MethodGet, Pattern: "/api/v2/console/access/reverts"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/access/reverts/{itemID}/handled"},
		// The acknowledgement of an elevation nobody could review (R2.9c).
		{Method: http.MethodPost, Pattern: "/api/v2/console/access/elevations/{elevationID}/acknowledge"},
		// The page of a plan an agent made (ADR-0064) takes a browser session
		// only, too.
		{Method: http.MethodGet, Pattern: "/api/v2/console/plans/{planID}"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/plans/{planID}/confirm"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/plans/{planID}/apply"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/plans/{planID}/approval"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/plans/{planID}/approval/complete"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/plans/{planID}/discard"},
		{Method: http.MethodGet, Pattern: "/api/v2/console/plans/{planID}/slots/{step}"},
		{Method: http.MethodPut, Pattern: "/api/v2/console/plans/{planID}/slots/{step}"},
		{Method: http.MethodDelete, Pattern: "/api/v2/console/plans/{planID}/slots/{step}"},
		// The panel of the console assistant (ADR-0064 section 4) takes a
		// browser session only, too.
		{Method: http.MethodPost, Pattern: "/api/v2/console/assistant/panels"},
		{Method: http.MethodDelete, Pattern: "/api/v2/console/assistant/panels/{panelID}"},
		{Method: http.MethodPost, Pattern: "/api/v2/console/assistant/panels/{panelID}/turns"},
	}
}

// MarketplaceReadPermission is the default-mode permission of the Marketplace
// project gate (router.go, requireMarketplaceRead).
const MarketplaceReadPermission = "models.applications.applications.list"

// SessionAndWindowVariants are the variants that reach the checks a bearer
// request with the window closed does not: the token mint of a native
// session, the Marketplace moderation check, and the maintenance bypass in the
// gate and in the platform_settings read. A route listed here is driven with
// these variants only: the default one is listed where it reaches a check of
// its own.
func SessionAndWindowVariants() map[Route][]Variant {
	window := Variant{Name: VariantMaintenance, Maintenance: true}
	variants := map[Route][]Variant{
		TokenMint: {{Name: VariantNativeSession, Authenticate: AuthenticateNative}},
		MarketplaceListingUpdate: {{Name: VariantModeration, Body: `{"featured":true}`,
			OtherModes: []string{MarketplaceReadPermission}}},
		PlatformSettings:               {window},
		MaintenanceUserRoute:           {window},
		MaintenanceAdministrationRoute: {{}, window},
	}
	for _, route := range ElevationRequestRoutes() {
		variants[route] = []Variant{{Name: VariantBrowserSession, Authenticate: AuthenticateFormSession}}
	}
	variants[ElevationList] = append(variants[ElevationList], Variant{
		Name: VariantReviewQueue, Query: "awaiting_review=true", Authenticate: AuthenticateFormSession,
	})
	return variants
}

// GuardedSettingType is the guarded project setting type the central
// settings variants name, and the stored type of every row guardedSettingRows
// answers.
const GuardedSettingType = "cloud_executor"

// VariantGuardedSetting names the variants of CentralSettingsVariants.
const VariantGuardedSetting = "type=" + GuardedSettingType

// CentralSettingsVariants are the variants of the configuration list and
// create routes, with and without the {mode} segment: each names the guarded
// setting type where the handler reads it.
func CentralSettingsVariants() map[Route]Variant {
	list := Variant{Name: VariantGuardedSetting, Query: "type=" + GuardedSettingType}
	create := Variant{Name: VariantGuardedSetting,
		Body: `{"elitea_title":"setting","type":"` + GuardedSettingType + `","data":{}}`}
	variants := map[Route]Variant{}
	for _, pattern := range []string{
		"/api/v2/configurations/configurations/{projectID}",
		"/api/v2/configurations/configurations/{mode}/{projectID}",
	} {
		variants[Route{Method: http.MethodGet, Pattern: pattern}] = list
		variants[Route{Method: http.MethodPost, Pattern: pattern}] = create
	}
	return variants
}

// guardedSettingRows is the reader of the reviewed Configurations routes:
// every row is a guarded setting, and every list is empty.
type guardedSettingRows struct{}

func (guardedSettingRows) List(
	context.Context, configurationapp.CurrentConfigurationListRequest,
) (configurationapp.CurrentConfigurationListResult, error) {
	return configurationapp.CurrentConfigurationListResult{}, nil
}

func (guardedSettingRows) Get(_ context.Context, projectID objectids.ProjectID, id objectids.ConfigurationID) (configurationapp.CurrentConfiguration, error) {
	return configurationapp.CurrentConfiguration{ID: id, ProjectID: projectID, Type: GuardedSettingType}, nil
}

// acceptedMutations is the mutator of the reviewed Configurations routes: it
// accepts every write the route gate and the handler's rules admitted.
type acceptedMutations struct{}

func (acceptedMutations) Create(
	_ context.Context, r configurationapp.CurrentConfigurationCreateRequest,
) (configurationapp.CurrentConfiguration, error) {
	return configurationapp.CurrentConfiguration{ProjectID: r.ProjectID, Type: r.Type}, nil
}

func (acceptedMutations) Update(
	_ context.Context, r configurationapp.CurrentConfigurationUpdateRequest,
) (configurationapp.CurrentConfiguration, error) {
	return configurationapp.CurrentConfiguration{ID: r.ConfigurationID, ProjectID: r.ProjectID}, nil
}

func (acceptedMutations) Delete(context.Context, configurationapp.CurrentConfigurationDeleteRequest) error {
	return nil
}

// Section is one Configuration section of the router's schema list.
type Section struct {
	ID string `json:"id"`
	// RequiredPermission is the section's own permission, which the value
	// handler checks after the route gate; "" for none.
	RequiredPermission string `json:"required_permission"`
}

// Variant answers the variant that drives the value routes for this section.
func (s Section) Variant() Variant {
	return Variant{Name: "section " + s.ID, Params: map[string]string{"plugin": s.ID}}
}

// ConfigurationSections answers the Configuration sections the router's
// schema route lists, read with every registered name granted.
func (c Composed) ConfigurationSections() ([]Section, error) {
	rec := &recorder{grant: func(int) []string { return adminaccess.Names() }}
	path := strings.ReplaceAll(ConfigurationSchemas, "{mode}", consolemode.URLModeAdministration)
	req := httptest.NewRequestWithContext(
		context.WithValue(context.Background(), recorderKey{}, rec), http.MethodGet, path, nil)
	authenticate(req)
	w := httptest.NewRecorder()
	c.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		return nil, fmt.Errorf("GET %s answered %d: %s", path, w.Code, truncate(w.Body.String()))
	}
	var schemas struct {
		Sections []Section `json:"sections"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &schemas); err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	var sections []Section
	for _, section := range schemas.Sections {
		if section.ID != "" {
			sections = append(sections, section)
		}
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("GET %s listed no section", path)
	}
	return sections, nil
}

func authenticate(r *http.Request) { r.Header.Set("Authorization", "Bearer "+Token) }

// ElevatedSessionCookie is the Form session cookie of an elevated variant;
// ElevatedSessionRef is that session's reference, which an elevation binds to.
const (
	ElevatedSessionCookie       = "adminsurface_elevated_session"
	ElevatedSessionRef    int64 = 7
)

// AuthenticateElevatedSession adds the Form session cookie of an elevated
// variant, with the headers of a same-origin browser write.
func AuthenticateElevatedSession(r *http.Request) {
	r.AddCookie(&http.Cookie{Name: ElevatedSessionCookie, Value: "1"})
	r.Header.Set("Sec-Fetch-Site", "same-origin")
}

// AuthenticateFormSession adds the same Form session cookie as a standing
// browser session: a request whose variant sets no Elevation resolves the
// grant it is sent with as the standing set, with credential kind form. The
// audit coverage test (ADR-0059 R1.7) drives with it, since the bearer
// credential of Token carries no credential kind (production's validator
// classes a personal token as `token`, which the critical-action gate then
// refuses).
func AuthenticateFormSession(r *http.Request) { AuthenticateElevatedSession(r) }

// elevatedFormSessions authenticates the cookie of an elevated variant as the
// synthetic principal in a Form session, and no other.
type elevatedFormSessions struct{}

func (elevatedFormSessions) AuthenticateFormSession(r *http.Request) (auth.User, error) {
	if _, err := r.Cookie(ElevatedSessionCookie); err != nil {
		return auth.User{}, apimw.ErrFormSessionAbsent
	}
	user := Principal()
	user.AuthType = "session"
	user.BrowserSessionRef = ElevatedSessionRef
	// A password entered just now (ADR-0059 R1.10b): the surface measures
	// what a grant opens, so the recent-authentication check of a critical
	// action (R4.1) passes and never stands in for a permission refusal.
	user.BrowserSessionProvider = browsersession.ProviderForm
	user.BrowserSessionAuthenticatedAt = time.Now()
	user.BrowserSessionAuthenticationProven = true
	return user, nil
}

// AuthenticateNative adds the native device session credential of the
// synthetic principal.
func AuthenticateNative(r *http.Request) { r.Header.Set("Authorization", "Bearer "+NativeToken) }

// noConsoleRoles reads no role, so the console capability document answers
// from the resolution alone, which the probe varies.
type noConsoleRoles struct{}

func (noConsoleRoles) HeldRoles(context.Context, objectids.UserID) ([]v2adminconsole.Role, error) {
	return nil, nil
}

func (noConsoleRoles) GrantingRoles(context.Context, []string) ([]v2adminconsole.GrantingRole, error) {
	return nil, nil
}

// errNoService is what the stand-ins for an external service answer.
var errNoService = errors.New("adminsurface: no such service in the composed router")

// refusedSuspensions is the kill switch service with nothing behind it: every
// call fails, as a store whose database refuses does.
type refusedSuspensions struct{}

func (refusedSuspensions) Create(context.Context, safetyapp.Actor, safetyapp.CreateRequest) (safetyapp.Suspension, error) {
	return safetyapp.Suspension{}, errNoService
}

func (refusedSuspensions) Resume(context.Context, safetyapp.Actor, safetyapp.ResumeRequest) (safetyapp.Suspension, error) {
	return safetyapp.Suspension{}, errNoService
}

func (refusedSuspensions) List(context.Context, safetyapp.Actor, safetyapp.ListFilter) ([]safetyapp.Suspension, error) {
	return nil, errNoService
}

// unreachableGateway is a gateway status reader whose gateway never answers.
type unreachableGateway struct{}

// silentCredentialChanges is the credentialchange.Notifier of the composed
// router. It announces nothing: no gateway cache is behind the surface.
type silentCredentialChanges struct{}

var _ credentialchange.Notifier = silentCredentialChanges{}

func (silentCredentialChanges) RowChanged(context.Context, objectids.ProjectID, string) {}

func (silentCredentialChanges) VaultChanged(context.Context, objectids.ProjectID) {}

func (silentCredentialChanges) ModelsChanged(context.Context, objectids.ProjectID) {}

func (unreachableGateway) Status(context.Context) (json.RawMessage, error) { return nil, errNoService }

// requestAudit is the AuditRecorder of the composed router. It writes
// nothing: it keeps each row on the recorder of the request Drive sent
// (Answer.Audited, Answer.Flagged). A row of a request Drive did not send is
// dropped.
type requestAudit struct{}

// RequestAudit answers the AuditRecorder of the composed router, for a
// fixture router of a test: it keeps each row on the request Drive or Send
// sent (Answer.Audited).
func RequestAudit() audit.Recorder { return requestAudit{} }

// DetachedContext answers a context that still answers the recording
// resolver of the request ctx belongs to, but carries nothing else of it:
// not the audit slot below the audit middleware. A fixture uses it for a
// check that resolves without the request's context.
func DetachedContext(ctx context.Context) context.Context {
	if rec, ok := ctx.Value(recorderKey{}).(*recorder); ok {
		return context.WithValue(context.Background(), recorderKey{}, rec)
	}
	return context.Background()
}

func (requestAudit) Record(ctx context.Context, event audit.Event) {
	if rec, ok := ctx.Value(recorderKey{}).(*recorder); ok {
		rec.keep(event)
	}
}

type tokenValidator struct{}

func (tokenValidator) ValidateToken(_ context.Context, token string) (auth.User, error) {
	switch token {
	case Token:
		return Principal(), nil
	case NativeToken:
		return NativePrincipal(), nil
	}
	return auth.User{}, errors.New("adminsurface: not a credential of the synthetic principal")
}

type principalValidator struct{}

func (principalValidator) ValidatePrincipal(_ context.Context, user auth.User) (auth.User, error) {
	return user, nil
}

// memberOfEveryProject answers RequireProjectAccess's query: a member, of a
// project that exists.
type memberOfEveryProject struct{}

func (memberOfEveryProject) QueryRow(context.Context, string, ...any) pgx.Row { return yesRow{} }

type yesRow struct{}

func (yesRow) Scan(dest ...any) error {
	for _, d := range dest {
		if b, ok := d.(*bool); ok {
			*b = true
		}
	}
	return nil
}

// endingSessions stands in for the browser session store of production,
// which ends a session's elevation with the session (R2.11).
type endingSessions struct{}

func (endingSessions) EndsSessionElevations() bool { return true }

// surfaceNoBus is a live-update bus with no server: every subscription
// fails.
type surfaceNoBus struct{}

func (surfaceNoBus) Raw(context.Context, string) (<-chan natsbus.Event, func(), error) {
	return nil, nil, errors.New("adminsurface: the composed router has no live-update bus")
}

// surfaceSignalRules is the rules manager over the platform rule set, the
// override cache and pool. Its reads and writes reach the refused pool.
func surfaceSignalRules(pool *pgxpool.Pool) v2security.RuleService {
	evaluator, err := rules.New(rules.Config{})
	if err != nil {
		return nil
	}
	manager, err := rules.NewManager(pool, evaluator, rules.NewOverrideCache(rules.OverrideCacheConfig{}), nil)
	if err != nil {
		return nil
	}
	return manager
}

// surfaceSignalResponses is the response engine over the refused pool,
// never run: the routes it backs are mounted as cmd/elitea-main mounts them.
func surfaceSignalResponses(pool *pgxpool.Pool) *signalresponse.Engine {
	engine, err := signalresponse.New(signalresponse.Config{DB: pool})
	if err != nil {
		return nil
	}
	return engine
}

// surfaceAuditExportSinks is the sink services over pool, with no sealer
// and an empty allowlist: a request past its gate reaches the service.
func surfaceAuditExportSinks(pool *pgxpool.Pool) admin.AuditExportSinks {
	identity, err := auditexport.NewIdentityService(auditexport.IdentityService{DB: pool, AdminAudit: RequestAudit()})
	if err != nil {
		return nil
	}
	sinks, err := auditexport.NewSinkService(auditexport.SinkService{DB: pool, Identity: identity})
	if err != nil {
		return nil
	}
	return admin.AuditExportSinkServices{
		Sinks:     sinks,
		Backfills: &auditexport.BackfillService{DB: pool, AdminAudit: RequestAudit()},
		Redrives:  &auditexport.RedriveService{DB: pool, AdminAudit: RequestAudit()},
		Tester:    &auditexport.SinkTester{DB: pool, AdminAudit: RequestAudit(), Factory: &auditexport.SinkFactory{}},
	}
}

// surfaceProjectAuditExportSinks is the project sink service over the
// surface's sink services (E4.13a). A nil service answers 503 past the
// gate.
func surfaceProjectAuditExportSinks(pool *pgxpool.Pool) *auditexport.ProjectSinkService {
	services, ok := surfaceAuditExportSinks(pool).(admin.AuditExportSinkServices)
	if !ok {
		return nil
	}
	return &auditexport.ProjectSinkService{Sinks: services.Sinks, Tester: services.Tester}
}

// surfacePublicProject is the public project the surface walk composes the
// Configurations read route with. The route needs a valid project and the
// rows it reads are refused, so no real project is involved.
var surfacePublicProject = mustProjectID("00000000-0000-4000-8000-000000000001")

func mustProjectID(text string) objectids.ProjectID {
	id, err := objectids.ParseProjectID(text)
	if err != nil {
		panic(err)
	}
	return id
}
