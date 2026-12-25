package api

// The bearer authenticators of the two coding resources (issue 4272; ADR-0064
// Amendment 2, A2.3 and A2.9), through the production router over a real
// database. Every session is written as a ROW, as the administration matrix
// does, so the test holds the boundary and not the code that issues.
//
// What it proves:
//
//   - the refusal matrix: every kind of credential against every group of
//     routes, with the resources closed (the default) and open;
//   - every route of the composed router is classified: a route the matrix
//     does not know fails the test, so a new route cannot be added without a
//     decision about the `mcp` credential;
//   - the kill switches work at the next call;
//   - /llm attributes the call to the real person and project on the gateway
//     hop, exactly as for a personal access token.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy/gatewaytest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// newCodingRig builds the router with the coding resources open or closed.
func newCodingRig(t *testing.T, open bool) *codingRig {
	t.Helper()
	rig := &codingRig{gateway: &recordingGateway{}, pats: &patTokens{users: map[string]auth.User{}}}
	signer, err := runtoken.NewSigner(runtoken.DeriveKey([]byte("coding-bearers")))
	if err != nil {
		t.Fatal(err)
	}
	rig.signer = signer
	runValidator, err := runtoken.NewValidator(signer, liveLeases{})
	if err != nil {
		t.Fatal(err)
	}
	gateway := gatewaytest.Client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.gateway.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}), codingGatewayHM)
	proxy, err := llmproxy.New(llmproxy.Config{Gateway: gateway})
	if err != nil {
		t.Fatal(err)
	}
	if open {
		openCodingSettings(t)
	} else {
		wireCodingSettings(t, codingclients.Boot{}, nil)
	}
	rig.adminMCPFixture = newAdminMCPFixture(t, func(cfg *RouterConfig) {
		rig.pats.inner = cfg.AuthValidator
		cfg.AuthValidator = rig.pats
		cfg.GatewayProxy = proxy
		cfg.GatewayProjectResolver = personalProject{id: codingProject(codingProjectB)}
		cfg.RunTokens = runValidator
	})
	rig.seed()
	return rig
}

func (f *codingRig) seed() {
	for _, id := range []int{codingProjectA, codingProjectB} {
		f.exec(`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success) VALUES ($1, $2, '00000000-0000-0000-0000-000000000001', '{}', true)`,
			codingProject(id), "project_"+strconv.Itoa(id))
		f.exec(`INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES ($1, $2, 'admin')`, objectids.RoleIDFromTestNumber(uint64(id*100)), codingProject(id))
		f.exec(`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, $2, $3)`, codingProject(id), f.person, objectids.RoleIDFromTestNumber(uint64(id*100)))
	}
	f.client(codingClient, "mcp", true, "http://127.0.0.1/callback")
}

func (f *codingRig) projectResource(project int) string {
	return adminMCPOrigin + nativeauth.ProjectMCPPath(codingProject(project))
}

func (f *codingRig) coding(resource string, scopes ...string) string {
	f.t.Helper()
	token, _ := f.session(adminMCPSession{client: codingClient, resource: resource, scopes: scopes,
		accessExpires: 15 * time.Minute, sessionEnds: 30 * 24 * time.Hour})
	return token
}

func (f *codingRig) legacyCookie() func(*http.Request) {
	payload, _ := json.Marshal(map[string]any{"uid": f.person, "exp": time.Now().Add(time.Hour).Unix()})
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(consoleTestSessionSecret))
	mac.Write([]byte(body))
	value := body + "." + hex.EncodeToString(mac.Sum(nil))
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "elitea_session", Value: value}) }
}

// credentials is every kind of credential of the matrix, by name.
func (f *codingRig) credentials() map[string]func(*http.Request) {
	patNone, anchor := f.pat("none", "none")
	patScoped, _ := f.pat("scoped", "scoped")
	run, err := f.signer.Issue(runtoken.Binding{
		ExecutionID: "exec-1", Generation: 1, ClaimID: "claim-1", FenceToken: bytes.Repeat([]byte{1}, 32),
		ProjectID: codingProject(codingProjectA), UserID: f.person, TokenID: anchor,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	appToken, _ := f.session(adminMCPSession{client: adminMCPAppClientID})
	adminToken := f.goodToken()
	return map[string]func(*http.Request){
		"none":                       func(*http.Request) {},
		"browser session":            f.legacyCookie(),
		"app native":                 bearer(appToken),
		"pat none":                   bearer(patNone),
		"pat scoped":                 bearer(patScoped),
		"pat in X-API-Key":           apiKey(patNone),
		"run token":                  bearer(run),
		"mcp admin":                  bearer(adminToken),
		"mcp admin in X-API-Key":     apiKey(adminToken),
		"mcp project A":              bearer(f.coding(f.projectResource(codingProjectA), nativeauth.ScopeProjectMCPTools, nativeauth.ScopeProjectMCPAgents)),
		"mcp project A in X-API-Key": apiKey(f.coding(f.projectResource(codingProjectA), nativeauth.ScopeProjectMCPTools)),
		"mcp project B":              bearer(f.coding(f.projectResource(codingProjectB), nativeauth.ScopeProjectMCPTools)),
		"mcp project A tools only":   bearer(f.coding(f.projectResource(codingProjectA), nativeauth.ScopeProjectMCPTools)),
		"mcp project A no scope":     bearer(f.coding(f.projectResource(codingProjectA))),
		"mcp project A model scope":  bearer(f.coding(f.projectResource(codingProjectA), nativeauth.ScopeModelInvoke)),
		"mcp model":                  bearer(f.coding(adminMCPOrigin+"/llm", nativeauth.ScopeModelInvoke)),
		"mcp model no scope":         bearer(f.coding(adminMCPOrigin + "/llm")),
		"mcp model project scope":    bearer(f.coding(adminMCPOrigin+"/llm", nativeauth.ScopeProjectMCPTools)),
		"mcp model in X-API-Key":     apiKey(f.coding(adminMCPOrigin+"/llm", nativeauth.ScopeModelInvoke)),
		"mcp project A as Basic": func(r *http.Request) {
			r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(f.coding(f.projectResource(codingProjectA), nativeauth.ScopeProjectMCPTools)+":x")))
		},
		"mcp admin on another origin": bearer(func() string {
			t, _ := f.session(adminMCPSession{client: codingClient, resource: "https://other.example.test/mcp/admin", scopes: []string{adminReadScope()}})
			return t
		}()),
		"mcp model on another origin": bearer(func() string {
			t, _ := f.session(adminMCPSession{client: codingClient, resource: "https://other.example.test/llm", scopes: []string{nativeauth.ScopeModelInvoke}})
			return t
		}()),
		"mcp project without dashes (not canon.)": bearer(func() string {
			t, _ := f.session(adminMCPSession{client: codingClient, resource: adminMCPOrigin + "/app/00000000000000000000000000000007/mcp", scopes: []string{nativeauth.ScopeProjectMCPTools}})
			return t
		}()),
	}
}

// The outcomes the matrix names.
const (
	outAllow    = "allow"    // authentication admits it: the request reaches the route
	outNotMine  = "not_mine" // 403 auth.mcp_token_not_accepted, before any handler
	outDisabled = "disabled" // 403 native_auth.resource_disabled: the token's own resource is switched off
	outScope    = "scope"    // 403 native_auth.insufficient_scope naming the scope
	outUnauth   = "unauth"   // 401
	outRefused  = "refused"  // any refusal (>= 400): the route's own rules decide which
	outRunAud   = "run_aud"  // 403 run_token_audience
)

func probes() []probe {
	initialize := adminMCPInitialize
	return []probe{
		{"project MCP of A", http.MethodPost, "/app/00000000-0000-0000-0000-000000000007/mcp", nil, initialize},
		{"project MCP of B", http.MethodPost, "/app/00000000-0000-0000-0000-000000000008/mcp", nil, initialize},
		{"project MCP of A, a category", http.MethodPost, "/app/00000000-0000-0000-0000-000000000007/mcp/applications", nil, initialize},
		{"llm models", http.MethodGet, "/llm/v1/models", projectHeader(), ""},
		{"llm chat", http.MethodPost, "/llm/v1/chat/completions", projectHeader(), `{"model":"m"}`},
		{"llm messages", http.MethodPost, "/llm/v1/messages", projectHeader(), `{"model":"m"}`},
		{"llm embeddings", http.MethodPost, "/llm/v1/embeddings", projectHeader(), `{"model":"m"}`},
		{"llm images", http.MethodPost, "/llm/v1/images/generations", projectHeader(), `{"model":"m"}`},
		{"llm provider check", http.MethodPost, "/llm/v1/check_connection", projectHeader(), `{}`},
		{"llm provider models", http.MethodPost, "/llm/v1/list_provider_models", projectHeader(), `{}`},
		{"llm audio", http.MethodPost, "/llm/v1/audio/speech", projectHeader(), `{"model":"m","input":"x"}`},
		{"llm metered", http.MethodPost, "/llm/v1/metered/admit", projectHeader(), `{}`},
		{"admin MCP", http.MethodPost, "/mcp/admin", nil, adminMCPInitialize},
		{"api project", http.MethodGet, "/api/v2/projects/project/default/00000000-0000-0000-0000-000000000007", nil, ""},
		{"api social", http.MethodGet, "/api/v2/social/author", nil, ""},
		{"api devices", http.MethodGet, "/api/v2/auth/native/devices", nil, ""},
		{"api billing", http.MethodGet, "/api/v2/billing/summary", nil, ""},
		{"artifacts", http.MethodGet, "/api/v2/artifacts/s3/bucket?project_id=00000000-0000-0000-0000-000000000007", nil, ""},
		{"notifications", http.MethodGet, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007", nil, ""},
		{"administration console", http.MethodGet, "/api/v2/admin/access/roles", nil, ""},
	}
}

func isLLMInvoke(group string) bool {
	switch group {
	case "llm models", "llm chat", "llm messages", "llm embeddings":
		return true
	}
	return false
}

// expected is the outcome of one credential at one probe. open is whether the
// coding resources are open.
func expected(credential string, p probe, open bool) string {
	group := p.group
	isMCP := strings.HasPrefix(group, "project MCP")
	isLLM := strings.HasPrefix(group, "llm ")
	isAdminMCP := group == "admin MCP"
	isAdministration := group == "administration console"
	general := !isMCP && !isLLM && !isAdminMCP
	if credential == "none" {
		return outUnauth
	}
	// A personal access token, a browser session, an app session and a run
	// token are what they were before this change.
	switch credential {
	case "browser session", "app native", "pat none", "pat scoped", "pat in X-API-Key":
		switch {
		case isAdminMCP:
			return outUnauth
		case isAdministration:
			return outRefused
		}
		return outAllow
	case "run token":
		switch {
		case isAdminMCP:
			return outUnauth
		case isLLM:
			return outAllow
		}
		return outRunAud
	}
	// Everything below is a token of an `mcp` sign-in.
	if isAdminMCP {
		if credential == "mcp admin" {
			return outAllow
		}
		return outUnauth
	}
	if credential == "mcp admin" || credential == "mcp admin in X-API-Key" {
		return outNotMine
	}
	if strings.Contains(credential, "X-API-Key") || strings.Contains(credential, "Basic") ||
		strings.Contains(credential, "another origin") || strings.Contains(credential, "not canon") {
		return outNotMine
	}
	if !open {
		// A live token at the route of its own resource, which is switched
		// off: the resource says so. Anywhere else it is not the token's.
		own := (strings.HasPrefix(credential, "mcp project A") && strings.HasPrefix(group, "project MCP of A")) ||
			(strings.HasPrefix(credential, "mcp project B") && strings.HasPrefix(group, "project MCP of B")) ||
			(strings.HasPrefix(credential, "mcp model") && isLLM)
		if own {
			return outDisabled
		}
		return outNotMine
	}
	switch credential {
	case "mcp project A", "mcp project A tools only":
		if group == "project MCP of A" || group == "project MCP of A, a category" {
			return outAllow
		}
	case "mcp project B":
		if group == "project MCP of B" {
			return outAllow
		}
	case "mcp project A no scope", "mcp project A model scope":
		if group == "project MCP of A" || group == "project MCP of A, a category" {
			return outScope
		}
	case "mcp model":
		if isLLMInvoke(group) {
			return outAllow
		}
	case "mcp model no scope", "mcp model project scope":
		if isLLMInvoke(group) {
			return outScope
		}
	}
	_ = general
	return outNotMine
}

func holds(t *testing.T, outcome string, response *httptest.ResponseRecorder) bool {
	t.Helper()
	code := codeOf(t, response)
	authRefusal := code == "auth.mcp_token_not_accepted" || code == "native_auth.insufficient_scope" || code == "native_auth.resource_disabled" ||
		code == "run_token_audience" || code == "run_token_scope"
	switch outcome {
	case outAllow:
		return response.Code != http.StatusUnauthorized && !authRefusal
	case outNotMine:
		return response.Code == http.StatusForbidden && code == "auth.mcp_token_not_accepted"
	case outDisabled:
		return response.Code == http.StatusForbidden && code == "native_auth.resource_disabled"
	case outScope:
		return response.Code == http.StatusForbidden && code == "native_auth.insufficient_scope" &&
			strings.HasPrefix(response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="`)
	case outUnauth:
		return response.Code == http.StatusUnauthorized
	case outRunAud:
		return response.Code == http.StatusForbidden && code == "run_token_audience"
	case outRefused:
		return response.Code >= http.StatusBadRequest
	}
	return false
}

// TestRefusalMatrixOfTheCodingResources is the matrix: every kind of
// credential against every group of routes, with the resources closed (the
// default) and open.
func TestRefusalMatrixOfTheCodingResources(t *testing.T) {
	for _, open := range []bool{false, true} {
		name := "closed"
		if open {
			name = "open"
		}
		t.Run(name, func(t *testing.T) {
			f := newCodingRig(t, open)
			credentials := f.credentials()
			names := make([]string, 0, len(credentials))
			for credential := range credentials {
				names = append(names, credential)
			}
			slices.Sort(names)
			for _, credential := range names {
				for _, p := range probes() {
					f.t = t
					want := expected(credential, p, open)
					response := f.send(credentials[credential], p)
					// The metered routes need an execution of the caller: they answer 403 to anyone else.
					served := p.group != "llm metered" && (p.group == "admin MCP" || strings.HasPrefix(p.group, "project MCP") || strings.HasPrefix(p.group, "llm "))
					if want == outAllow && served && response.Code >= http.StatusBadRequest {
						t.Errorf("%s -> %s %s: admitted, but answered %d %s", credential, p.method, p.path, response.Code, response.Body.String())
					}
					if !holds(t, want, response) {
						t.Errorf("%s -> %s %s (%s): got %d %s %q, want %s", credential, p.method, p.path, p.group,
							response.Code, codeOf(t, response), response.Header().Get("WWW-Authenticate"), want)
					}
				}
			}
		})
	}
}

// administrationRoutes reads every route of the administration surface.
func administrationRoutes(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "adminaccess", "administration_surface.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var routes []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			routes = append(routes, line)
		}
	}
	if len(routes) < 100 {
		t.Fatalf("read %d administration routes: the list is not being read", len(routes))
	}
	return routes
}

func fillParams(path string) string {
	var out strings.Builder
	for i := 0; i < len(path); i++ {
		if path[i] != '{' {
			out.WriteByte(path[i])
			continue
		}
		end := strings.IndexByte(path[i:], '}')
		if end < 0 {
			out.WriteString(path[i:])
			break
		}
		out.WriteString("1")
		i += end
	}
	return strings.ReplaceAll(out.String(), "*", "x")
}

// TestNoTokenOfAnMCPSignInReachesAnAdministrationRoute: with the coding
// resources open, no `mcp` token reaches any route of the administration
// surface, whichever resource it names, and every route refuses it before any
// handler runs.
func TestNoTokenOfAnMCPSignInReachesAnAdministrationRoute(t *testing.T) {
	f := newCodingRig(t, true)
	credentials := f.credentials()
	for _, route := range administrationRoutes(t) {
		method, path, _ := strings.Cut(route, " ")
		p := probe{group: "administration", method: method, path: fillParams(path), body: "{}"}
		for _, credential := range []string{"mcp admin", "mcp project A", "mcp project B", "mcp model"} {
			response := f.send(credentials[credential], p)
			if !holds(t, outNotMine, response) {
				t.Errorf("%s -> %s: got %d %s, want 403 auth.mcp_token_not_accepted", credential, route, response.Code, codeOf(t, response))
			}
		}
		if response := f.send(credentials["none"], p); response.Code != http.StatusUnauthorized {
			t.Errorf("none -> %s: got %d, want 401", route, response.Code)
		}
		// These two answer every signed-in person with their own set, which is
		// empty for a person with none; they are no administration action.
		if strings.HasSuffix(path, "/admin/console") || strings.HasSuffix(path, "/auth/permissions/administration") {
			continue
		}
		for _, credential := range []string{"app native", "pat none", "pat scoped", "browser session", "run token"} {
			if response := f.send(credentials[credential], p); response.Code < http.StatusBadRequest {
				t.Errorf("%s -> %s: got %d, want a refusal (the person holds no administration permission)", credential, route, response.Code)
			}
		}
	}
}

// publicRoutePrefixes are the routes that answer without a credential. A route
// that is neither authenticated nor on this list is unclassified and fails the
// test below: it needs a decision about the `mcp` credential before it ships.
var publicRoutePrefixes = []string{
	"/.well-known/", "/health", "/ready", "/live", "/metrics", "/api/v2/discovery", "/api/v2/auth", "/auth/",
	"/api/v2/telemetry", "/api/v2/branding", "/api/v2/version", "/api/v2/config", "/api/v2/login", "/api/v2/csp",
	"/api/v2/scim", "/api/v2/status", "/brand", "/static", "/assets", "/docs", "/mcp-client", "/oauth", "/saml",
	"/api/v2/public", "/api/v2/maintenance", "/api/v2/events", "/api/v2/inventory", "/api/v2/webhook",
	"/api/docs", "/api/openapi", "/api/v2/agent_media", "/api/v2/microsoft_login", "/avatars", "/icons", "/startupz",
	"/app/application_icon", "/app/application_tool_icon",
}

func routeIsPublic(path string) bool {
	return slices.ContainsFunc(publicRoutePrefixes, func(prefix string) bool { return strings.HasPrefix(path, prefix) })
}

// TestEveryRouteOfTheRouterIsClassifiedForTheMCPCredential walks the composed
// router. A route that refuses a request with no credential is authenticated,
// and then the three kinds of coding token must be refused on it before any
// handler runs, unless the route is the one resource each of them names. A
// route that does not refuse it must be on the public list. Anything else is a
// new route nobody decided about, and fails here.
func TestEveryRouteOfTheRouterIsClassifiedForTheMCPCredential(t *testing.T) {
	f := newCodingRig(t, true)
	credentials := f.credentials()
	own := map[string]string{"mcp project A": "/app/{projectID}/mcp", "mcp project B": "/app/{projectID}/mcp", "mcp model": "/llm", "mcp admin": "/mcp/admin"}
	var unclassified []string
	walked := 0
	err := chi.Walk(f.router.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		walked++
		route = strings.ReplaceAll(strings.TrimSuffix(route, "/*"), "/*", "/x")
		if method == "CONNECT" || method == "TRACE" {
			return nil
		}
		p := probe{group: "walk", method: method, path: fillParams(route), body: "{}"}
		if response := f.send(credentials["none"], p); response.Code != http.StatusUnauthorized {
			if response.Code == http.StatusMethodNotAllowed {
				// The route is not served for this method at all.
				return nil
			}
			if !routeIsPublic(route) {
				unclassified = append(unclassified, method+" "+route+" (answers "+strconv.Itoa(response.Code)+" with no credential)")
			}
			return nil
		}
		for credential, ownPrefix := range own {
			if strings.HasPrefix(route, ownPrefix) {
				continue
			}
			response := f.send(credentials[credential], p)
			if response.Code < 400 || response.Code == http.StatusNotFound {
				t.Errorf("%s -> %s %s: got %d, want a refusal", credential, method, route, response.Code)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if walked < 500 {
		t.Fatalf("walked %d routes: the router is not being read", walked)
	}
	if len(unclassified) > 0 {
		slices.Sort(unclassified)
		t.Fatalf("routes that no one has classified (add them to publicRoutePrefixes if they are public, or put them behind authentication):\n%s",
			strings.Join(unclassified, "\n"))
	}
}
