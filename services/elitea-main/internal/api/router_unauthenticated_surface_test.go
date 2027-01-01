package api

// No route serves data to a caller with no credentials (O7).
//
// WHY THIS EXISTS. router_permission_grant_gate_test.go proves that every
// permission string a gate NAMES is granted by a migration. It cannot see a
// route registered with no gate at all — the string it would look for is not
// there. production_router.go carries no permission gate of its own (its
// handlers gate inside their own packages), so gate placement is non-uniform
// and a missing one leaves no hole in any source-level inventory.
//
// WHY IT IS BEHAVIOURAL. A structural check would have to decide, from a
// chi.Walk, whether one of a route's middleware closures is a permission gate.
// chi hands over `func(http.Handler) http.Handler` values; nothing about a
// closure says what it enforces. So this asks the router the question directly:
// send a request with no credentials and see whether it answers with data.
//
// 2xx IS THE FAILURE, and nothing else is. A 401 or 403 is the gate working.
// A 404, 405 or 400 means the request never reached a handler that could serve
// anything, which is also not a leak — asserting a specific refusal code here
// would turn every legitimate difference in refusal style into a failure and
// the suite would be edited until it stopped meaning anything.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	v2analytics "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/analytics"
	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
	v2convs "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	v2conversationskills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversationskills"
	v2deepwiki "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	v2discoveryclearances "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/discoveryclearances"
	v2entityfolders "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/entityfolders"
	v2events "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/events"
	v2folders "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
	v2skills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	v2skilltrust "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skilltrust"
	v2social "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
	v2tags "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/tags"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/webhook"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// publicByDesign lists the routes that answer without credentials, each with
// the reason it must.
//
// This is not a dumping ground. An entry asserts "serving this to an anonymous
// caller is correct", and every one of them is either a liveness surface, a
// login surface, or a browser sub-resource that carries no credential by
// construction. Adding a route here to make the test pass, without meaning it,
// reintroduces exactly the invisibility this guards against — which is the
// warning router_nil_gate_test.go's own allowlist carries, for the same
// reason.
var publicByDesign = map[string]string{
	"/healthz":  "liveness. The kubelet presents no credential and a gated liveness probe restarts a healthy process.",
	"/readyz":   "readiness, same reason.",
	"/startupz": "startup, same reason.",

	// The discovery document (ADR-0025 decision 1). A native client given
	// only an origin reads it before it can hold any credential; it carries
	// the version (major.minor), deployment kind, brand name and the public
	// sign-in endpoints and policy — nothing a login page does not show.
	"/.well-known/elitea-client": "the ADR-0025 discovery document. Anonymous by definition: it is how a client learns how to sign in.",

	// The Elitea-native agent assertion issuer (ADR-0039, issue 1153). A
	// relying party (AWS STS, GCP WIF, Vault, Keycloak, an MCP server)
	// fetches them with no credential to verify an assertion. They carry
	// public keys and URLs only, and are mounted only with governance on
	// and a relying party configured.
	"/.well-known/elitea-agent-jwks.json":            "the agent assertion JWKS: public verification keys, no tenant data.",
	"/agent-issuer/.well-known/openid-configuration": "the agent assertion issuer metadata: issuer and jwks_uri only.",

	// Governed MCP (ADR-0039, issue 1123). An MCP client reads the RFC 9728
	// metadata of the MCP endpoint before it holds a token (that is how it
	// learns where to get one), and a remote MCP authorization server reads
	// Main's Client ID Metadata Document to learn its redirect URI. Both
	// carry URLs only, not even whether the project exists, and are mounted
	// only with governance on and governed MCP configured.
	"/.well-known/oauth-protected-resource/app/{projectID}/mcp":   "the MCP endpoint's RFC 9728 protected resource metadata: URLs only.",
	"/.well-known/oauth-protected-resource/app/{projectID}/mcp/*": "the same metadata for an MCP endpoint sub-scope.",
	"/.well-known/elitea-mcp-client.json":                         "Main's OAuth Client ID Metadata Document: public client metadata, no tenant data.",

	// The administration MCP endpoint's discovery (ADR-0064, issue 3811). An
	// agent client reads both before it holds a token. They carry URLs and
	// scope names only, and answer 404 while agentic administration is off,
	// which is the default. The endpoint itself, /mcp/console, is NOT listed: it
	// authenticates on its own.
	"/.well-known/oauth-protected-resource/llm":         "the model endpoint's RFC 9728 metadata: URLs and scope names only; 404 until the endpoint accepts these sign-ins.",
	"/.well-known/oauth-protected-resource/mcp/console": "the administration MCP endpoint's RFC 9728 metadata: URLs and scope names only.",
	"/.well-known/oauth-authorization-server":           "the RFC 8414 metadata of the native authorization server: URLs and scope names only.",

	// The served API documentation (S251). These three are the static v2.yaml
	// spec and the page that renders it — the same bytes for every caller,
	// describing the shape of the API and carrying no tenant data. They are
	// registered above the Auth group at router.go:902-906 with that intent
	// stated, and the legacy shared plugin served them anonymously too.
	//
	// Read this as a standing obligation, not a permanent pass: the spec is
	// only safe to publish while it stays a DESCRIPTION. If an operation is
	// ever documented with a real example carrying real data, that data
	// becomes public here.
	"/api/openapi.yaml": "the OpenAPI document. Static, tenant-free, and public on purpose (router.go:903).",
	"/api/openapi.json": "the same document as JSON.",
	"/api/docs":         "the page that renders the document above. It fetches /api/openapi.json and nothing else.",
	"/api/docs/app.js":  "the docs page's script, a static file served so the page's policy allows no inline script.",

	// Native authorization (ADR-0025 WP2). A native public client calls these
	// before it holds any credential (RFC 8252): /authorize starts a sign-in
	// in the system browser, /token exchanges a code or a refresh token, and
	// /revoke answers 200 for ANY token by RFC 7009 §2.2 so it does not reveal
	// whether a token existed. `continue` and `decision` are NOT listed: they
	// require the browser session and answer a page otherwise.
	"/api/v2/auth/native/authorize": "the RFC 8252 authorization request; it creates only a pending record bound to the browser.",
	"/api/v2/auth/native/token":     "the token endpoint for public clients; it authenticates the code or refresh token itself.",
	"/api/v2/auth/native/revoke":    "RFC 7009 revocation; 200 for any token by design, revealing nothing.",

	// The Microsoft sign-in callback (ADR-0057 decision 6, epic 2254 S1c). It is
	// the one https redirect URI an Entra app registers, so a desktop or mobile
	// system browser, which holds no session, and a web popup that may belong to a
	// victim must both reach it. It authenticates the state itself, answers a
	// page or a redirect that carries a one-time handoff code, and attaches
	// nothing to anyone: only the user who started the sign-in can redeem it.
	// Content security policy reports (ADR-0058 E9.9a). A browser posts a
	// report with no credential by construction (the Reporting API sends
	// none). The 2xx is a 204 with an empty body: it returns nothing.
	"/api/v2/telemetry/csp": "a browser's CSP report; posted without credentials by construction, answered 204 with no body.",

	"/api/v2/microsoft_login:callback": "Entra's redirect back. Single-use state, no session by design; it attaches nothing, and the handoff it parks is redeemable only by the starter.",
}

// publicPrefixes covers surfaces whose whole subtree is anonymous.
var publicPrefixes = []struct{ prefix, reason string }{
	{"/auth/", "the login surface itself. A caller here has no session yet — that is what it is for. `/auth` alone (the edge check) is not under this prefix."},
	{"/api/v2/branding", "the brand pack a browser loads BEFORE it has a session, so the login page can be branded."},
	{"/console", "the admin SPA's static assets. A <script src> carries no credential; the page's data calls are gated."},
}

var pathParameter = regexp.MustCompile(`\{[^}]*\}`)

// concretePath turns a chi pattern into a requestable path.
//
// Numeric substitution matters: most path parameters here are project ids, and
// a route that rejects a non-numeric id with a 400 would look "refused" for the
// wrong reason and hide a missing gate behind a parser.
func concretePath(pattern string) string {
	path := pathParameter.ReplaceAllString(pattern, "00000000-0000-0000-0000-000000000001")
	path = strings.TrimSuffix(path, "/*")
	if path == "" {
		return "/"
	}
	return path
}

func isPublic(pattern string) (string, bool) {
	if reason, ok := publicByDesign[pattern]; ok {
		return reason, true
	}
	for _, p := range publicPrefixes {
		if strings.HasPrefix(pattern, p.prefix) {
			return p.reason, true
		}
	}
	return "", false
}

func TestNoRouteServesDataWithoutCredentials(t *testing.T) {
	router := NewRouter(fullSurfaceRouterConfig(t))

	type leak struct {
		method, pattern string
		status          int
	}
	var leaks []leak
	checked := 0

	err := chi.Walk(router, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if _, public := isPublic(pattern); public {
			return nil
		}
		// CONNECT and TRACE are not part of this surface and chi registers
		// them only through method-agnostic mounts.
		if method == http.MethodConnect || method == http.MethodTrace {
			return nil
		}
		checked++

		request := httptest.NewRequest(method, concretePath(pattern), nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)

		if response.Code >= 200 && response.Code < 300 {
			leaks = append(leaks, leak{method: method, pattern: pattern, status: response.Code})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking the router: %v", err)
	}

	// The floor, and it is MEASURED against the degraded case rather than set
	// to a round number.
	//
	// The first version of this floor was 200, and it did not discriminate. A
	// router composed from a bare RouterConfig{} — every repository nil, every
	// optional route unmounted — still registers 361 routes, because most of
	// the surface is unconditional. So a config that silently stopped composing
	// would have sailed past a floor of 200 and this gate would have checked a
	// surface with the interesting routes missing, reporting a pass.
	//
	// Two measurements, both taken on this tree: bare RouterConfig{} = 361,
	// fullSurfaceRouterConfig = 440. The floor sits above the degraded value,
	// with enough headroom that removing a handful of routes does not turn this
	// red for the wrong reason. Raise it when the surface grows; never lower it
	// to make a run green, because below 361 it stops meaning anything.
	const minimumRoutesChecked = 430
	if checked < minimumRoutesChecked {
		t.Fatalf("only %d routes were checked (floor %d); the router did not compose or the walk matched nothing, so this gate measured nothing",
			checked, minimumRoutesChecked)
	}

	if len(leaks) > 0 {
		var lines []string
		for _, l := range leaks {
			lines = append(lines, fmt.Sprintf("  %s %s -> %d", l.method, l.pattern, l.status))
		}
		t.Fatalf("%d route(s) served a 2xx to a request carrying no credentials:\n%s\n\n"+
			"Either gate the route (apimw.Auth + a permission middleware, as internal/api/v2/indexing does), "+
			"or add it to publicByDesign/publicPrefixes in this file WITH the reason it must answer anonymously.",
			len(leaks), strings.Join(lines, "\n"))
	}

	t.Logf("%d routes checked; none served data without credentials", checked)
}

// fullSurfaceRouterConfig composes the widest route surface this router can
// register, so the walk below sees every route rather than the subset a
// narrower config happens to mount.
//
// It mirrors oapiserver's buildFullSurfaceConfig, which cannot be imported
// (it lives in that package's own _test file). The doubles are zero-value
// embedded interfaces: they satisfy the `!= nil` checks that gate registration
// and panic if actually called.
//
// A PANIC IS NOT A HOLE, and that is why the doubles are safe here even though
// this test — unlike oapiserver's — really does serve requests. apimw.Recover
// turns one into a 500, and 500 is not 2xx. What this test looks for is a route
// that answers with DATA, and a route that reaches a nil repository was gated
// far enough to be somebody else's problem.
//
// AuthValidator is deliberately absent: a request carrying no credential must
// be refused before any validator is consulted, and supplying one would let a
// bug in this test authenticate the caller it is supposed to be denying.
func fullSurfaceRouterConfig(t *testing.T) RouterConfig {
	t.Helper()
	return RouterConfig{
		Auth: AuthDeps{
			SessionHandler:     &v2auth.SessionHandler{},
			OIDCHandler:        &v2auth.OIDCHandler{},
			PrincipalValidator: testPrincipalValidator{},
		},
		PrincipalValidator: testPrincipalValidator{},
		AppsRepo:           struct{ applications.Repository }{},
		SkillsRepo:         struct{ v2skills.Repository }{},
		FoldersRepo:        struct{ v2folders.Repository }{},
		EntityFoldersRepo:  struct{ v2entityfolders.Repository }{},
		ConversationSkillsRepo: struct {
			v2conversationskills.Repository
		}{},
		DiscoveryClearancesRepo: struct {
			v2discoveryclearances.Repository
		}{},
		SkillTrustRepo:      struct{ v2skilltrust.Repository }{},
		TagsRepo:            struct{ v2tags.Repository }{},
		AnalyticsRepo:       struct{ v2analytics.Repository }{},
		ConvsRepo:           struct{ v2convs.Repository }{},
		WebhookRepo:         struct{ webhook.Repository }{},
		EventSource:         struct{ v2events.EventSource }{},
		LLMProxy:            http.NotFoundHandler(),
		CurrentSocialAvatar: &v2social.CurrentAvatarRoute{},
		DeepWiki:            &v2deepwiki.Route{},
		// The native authorization server with one file-layer client, so its
		// routes are live (not the 404 an empty registry answers) and the
		// walk exercises them. No pool: nothing here may reach the store.
		NativeClients: nativeauth.NewRegistry([]nativeauth.Client{{
			ClientID: "dev.elitea.surface", DisplayName: "Surface", Enabled: true,
			RedirectURIs: []string{"dev.elitea.surface:/oauth/callback"}, Source: nativeauth.SourceFile,
		}}, nil),
		NativeStore: nativeauth.NewStore(nil, nativeauth.Config{}),
	}
}
