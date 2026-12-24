package api

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	coreoidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	v2skills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func codingDiscoveryRouter(t *testing.T, governed bool, issuer codingmeta.Issuer) (http.Handler, RouterConfig) {
	t.Helper()
	wireCodingSettings(t, codingclients.Boot{Issuer: issuer, GovernedConfigured: governed}, nil)
	cfg := RouterConfig{
		SkillsRepo: struct{ v2skills.Repository }{}, AuthValidator: testTokenValidator{user: authenticatedTestUser()},
		PrincipalValidator: testPrincipalValidator{},
		PublicOrigin:       "https://elitea.example.com",
		LLMProxy:           http.NotFoundHandler(),
		NativeClients:      nativeauth.NewRegistry(nil, nil),
		NativeStore:        nativeauth.NewStore(nil, nativeauth.Config{}),
	}
	if governed {
		cfg.GovernedMCPInbound = governedMCPRouterConfig(t).GovernedMCPInbound
	}
	return NewRouter(cfg), cfg
}

func governedMCPRouterConfig(t *testing.T) RouterConfig {
	t.Helper()
	var cfg RouterConfig
	verifier, err := v2mcp.NewOAuthVerifier(v2mcp.OAuthVerifierConfig{
		Issuers: map[string]coreoidc.KeySet{"https://idp.example.com": &coreoidc.StaticKeySet{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.GovernedMCPInbound, err = v2mcp.NewGovernedInbound(v2mcp.GovernedInboundConfig{
		PublicOrigin: "https://elitea.example.com", Verifier: verifier, Users: noInboundUsers{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func record(handler http.Handler, method, target string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(method, target, nil))
	return response
}

// A deployment with governed inbound configured answers the project MCP
// metadata byte for byte as before, whichever choice is made, until the
// project MCP server accepts the tokens of this deployment.
func TestGovernedProjectMetadataIsUnchangedByTheIssuerChoice(t *testing.T) {
	for _, issuer := range []codingmeta.Issuer{"", codingmeta.IssuerGovernedInbound, codingmeta.IssuerNative} {
		router, cfg := codingDiscoveryRouter(t, true, issuer)
		for _, target := range []string{
			metadataPath, metadataPath + "/tools", v2mcp.ProtectedResourceMetadataPrefix + "/app/x/mcp",
			v2mcp.ProtectedResourceMetadataPrefix + "/app/00000000-0000-0000-0000-000000000001/mcp/../x",
		} {
			want := record(http.HandlerFunc(cfg.GovernedMCPInbound.ServeMetadata), http.MethodGet, target)
			got := record(router, http.MethodGet, target)
			if got.Code != want.Code || got.Body.String() != want.Body.String() ||
				got.Header().Get("Cache-Control") != want.Header().Get("Cache-Control") ||
				got.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
				t.Errorf("issuer %q GET %s: %d %q %v, before: %d %q %v", issuer, target,
					got.Code, got.Body, got.Header(), want.Code, want.Body, want.Header())
			}
		}
		if got := record(router, http.MethodGet, metadataPath); got.Code != http.StatusOK ||
			!strings.Contains(got.Body.String(), "https://idp.example.com") {
			t.Errorf("issuer %q: the governed document is not served: %d %s", issuer, got.Code, got.Body)
		}
	}
}

// Nothing is promised that the routes would refuse: with governed inbound
// absent, and for the model endpoint, the documents answer 404 and the 401 of
// the route carries no resource_metadata.
func TestCodingResourcesAreNotDiscoverableBeforeTheyAcceptTheTokens(t *testing.T) {
	router, _ := codingDiscoveryRouter(t, false, "")
	for _, target := range []string{
		v2mcp.ProtectedResourceMetadataPrefix + "/app/00000000-0000-0000-0000-000000000001/mcp",
		v2mcp.ProtectedResourceMetadataPrefix + "/app/00000000-0000-0000-0000-000000424242/mcp",
		v2mcp.ProtectedResourceMetadataPrefix + "/llm",
		"/.well-known/oauth-authorization-server",
	} {
		if got := record(router, http.MethodGet, target); got.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 (%s)", target, got.Code, got.Body)
		}
	}
	// The answer for a project that does not exist is the answer for one that does.
	a := record(router, http.MethodGet, v2mcp.ProtectedResourceMetadataPrefix+"/app/00000000-0000-0000-0000-000000000001/mcp")
	b := record(router, http.MethodGet, v2mcp.ProtectedResourceMetadataPrefix+"/app/00000000-0000-0000-0000-000000424242/mcp")
	reference := regexp.MustCompile(`"support_ref":"[^"]*"`)
	if reference.ReplaceAllString(a.Body.String(), "") != reference.ReplaceAllString(b.Body.String(), "") || a.Header().Get("Cache-Control") != b.Header().Get("Cache-Control") {
		t.Errorf("answers differ: %q / %q", a.Body, b.Body)
	}
	for _, target := range []string{"/app/00000000-0000-0000-0000-000000000001/mcp", "/llm/v1/models"} {
		got := record(router, http.MethodPost, target)
		if got.Code != http.StatusUnauthorized || strings.Contains(got.Header().Get("WWW-Authenticate"), "resource_metadata") {
			t.Errorf("POST %s = %d %q", target, got.Code, got.Header().Get("WWW-Authenticate"))
		}
	}
}

// The discovery documents follow the coding_clients section at every request,
// with no restart: a resource that is switched on is published at once, and one
// that is switched off stops being published at once. The issuer is a setting
// too: moving it to the governed one hands the project document back.
func TestTheDiscoveryDocumentsFollowTheSettings(t *testing.T) {
	router, cfg := codingDiscoveryRouter(t, true, codingmeta.IssuerGovernedInbound)
	set := wireCodingSettings(t, codingclients.Boot{Issuer: codingmeta.IssuerGovernedInbound, GovernedConfigured: true}, nil)
	project, model := v2mcp.ProtectedResourceMetadataPrefix+"/app/00000000-0000-0000-0000-000000000001/mcp", v2mcp.ProtectedResourceMetadataPrefix+"/llm"
	governed := record(http.HandlerFunc(cfg.GovernedMCPInbound.ServeMetadata), http.MethodGet, project)

	if got := record(router, http.MethodGet, model); got.Code != http.StatusNotFound {
		t.Fatalf("model, nothing saved: %d", got.Code)
	}
	set(platformconfig.Values{codingclients.KeyModelEnabled: true, codingclients.KeyProjectMCPEnabled: true})
	if got := record(router, http.MethodGet, model); got.Code != http.StatusOK {
		t.Fatalf("model, switched on: %d %s", got.Code, got.Body)
	}
	// The project switch is on but the issuer is the governed one: the document
	// is the governed one, as before.
	if got := record(router, http.MethodGet, project); got.Body.String() != governed.Body.String() {
		t.Fatalf("project, governed issuer: %s", got.Body)
	}
	set(platformconfig.Values{codingclients.KeyModelEnabled: true, codingclients.KeyProjectMCPEnabled: true,
		codingclients.KeyProjectMCPIssuer: "native"})
	if got := record(router, http.MethodGet, project); got.Code != http.StatusOK || got.Body.String() == governed.Body.String() {
		t.Fatalf("project, native issuer: %d %s", got.Code, got.Body)
	}
	set(platformconfig.Values{codingclients.KeyProjectMCPEnabled: true, codingclients.KeyProjectMCPIssuer: "native"})
	if got := record(router, http.MethodGet, model); got.Code != http.StatusNotFound {
		t.Fatalf("model, switched off again: %d", got.Code)
	}
}
