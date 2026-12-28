package codingmeta_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

const origin = "https://elitea.example.test"

func served(kinds ...nativeauth.ResourceKind) func(context.Context, nativeauth.ResourceKind) bool {
	return func(_ context.Context, kind nativeauth.ResourceKind) bool {
		for _, k := range kinds {
			if k == kind {
				return true
			}
		}
		return false
	}
}

func handler(cfg codingmeta.Config) *codingmeta.Handler {
	if cfg.PublicOrigin == "" {
		cfg.PublicOrigin = origin
	}
	cfg.AdminScopes = []string{"admin.read"}
	cfg.AuthorizePath, cfg.TokenPath, cfg.RevokePath = "/authorize", "/token", "/revoke"
	return codingmeta.New(cfg)
}

func get(h http.HandlerFunc, target string, hostile ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	for _, header := range hostile {
		request.Header.Set(header, "evil.example")
	}
	request.Host = "evil.example"
	response := httptest.NewRecorder()
	h(response, request)
	return response
}

const projectPRM = "/.well-known/oauth-protected-resource/app/00000000-0000-0000-0000-000000000007/mcp"

func TestProjectMetadataNamesMainAndItsScopesWhenServed(t *testing.T) {
	h := handler(codingmeta.Config{Served: served(nativeauth.ResourceProjectMCP)})
	response := get(h.ServeProjectMCP, projectPRM, "X-Forwarded-Host", "X-Forwarded-Proto")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body)
	}
	var document map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	if document["resource"] != origin+"/app/00000000-0000-0000-0000-000000000007/mcp" {
		t.Errorf("resource %v", document["resource"])
	}
	if servers := document["authorization_servers"].([]any); len(servers) != 1 || servers[0] != origin {
		t.Errorf("authorization_servers %v", servers)
	}
	if got := document["scopes_supported"]; len(got.([]any)) != 2 {
		t.Errorf("scopes_supported %v", got)
	}
	if got := document["bearer_methods_supported"].([]any); len(got) != 1 || got[0] != "header" {
		t.Errorf("bearer_methods_supported %v", got)
	}
	if strings.Contains(response.Body.String(), "evil.example") {
		t.Error("a header of the request reached the document")
	}
	if got := response.Header().Get("Cache-Control"); got != "public, max-age=60" {
		t.Errorf("Cache-Control %q", got)
	}
}

func TestModelMetadataListsItsScope(t *testing.T) {
	h := handler(codingmeta.Config{Served: served(nativeauth.ResourceModel)})
	response := get(h.ServeModel, "/.well-known/oauth-protected-resource/llm")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"scopes_supported":["llm.invoke"]`) ||
		!strings.Contains(response.Body.String(), `"resource":"`+origin+`/llm"`) {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
}

func TestAResourceThatIsNotServedAnswersNotFound(t *testing.T) {
	for name, cfg := range map[string]codingmeta.Config{
		"nothing served":   {},
		"admin only":       {Served: served(nativeauth.ResourceAdminMCP)},
		"no public origin": {PublicOrigin: "not an origin", Served: served(nativeauth.ResourceProjectMCP, nativeauth.ResourceModel)},
	} {
		t.Run(name, func(t *testing.T) {
			if cfg.PublicOrigin == "" {
				cfg.PublicOrigin = origin
			}
			h := handler(cfg)
			for _, call := range []struct {
				serve  http.HandlerFunc
				target string
			}{
				{h.ServeProjectMCP, projectPRM},
				{h.ServeModel, "/.well-known/oauth-protected-resource/llm"},
			} {
				response := get(call.serve, call.target)
				if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("%s: %d, Cache-Control %q", call.target, response.Code, response.Header().Get("Cache-Control"))
				}
			}
		})
	}
}

func TestProjectMetadataIsTheSameForAnyProjectNumber(t *testing.T) {
	h := handler(codingmeta.Config{Served: served(nativeauth.ResourceProjectMCP)})
	// Not a lookup: the answer for a number is the document with that number in
	// it, whether or not a project has it, and nothing else varies.
	one := get(h.ServeProjectMCP, "/.well-known/oauth-protected-resource/app/1/mcp").Body.String()
	other := get(h.ServeProjectMCP, "/.well-known/oauth-protected-resource/app/987654321/mcp").Body.String()
	if strings.ReplaceAll(one, "/app/1/mcp", "/app/N/mcp") != strings.ReplaceAll(other, "/app/987654321/mcp", "/app/N/mcp") {
		t.Errorf("the documents differ beyond the number:\n%s\n%s", one, other)
	}
	if strings.Contains(one, "name") && !strings.Contains(one, "resource_name") {
		t.Error("a name leaked")
	}
}

func TestPathsThatNameNoResourceAreNotFound(t *testing.T) {
	h := handler(codingmeta.Config{Served: served(nativeauth.ResourceProjectMCP, nativeauth.ResourceModel)})
	for _, target := range []string{
		"/.well-known/oauth-protected-resource/app/0/mcp",
		"/.well-known/oauth-protected-resource/app/01/mcp",
		"/.well-known/oauth-protected-resource/app/-1/mcp",
		"/.well-known/oauth-protected-resource/app/x/mcp",
		"/.well-known/oauth-protected-resource/app/00000000-0000-0000-0000-000000000007/mcp/tools",
		"/.well-known/oauth-protected-resource/app/00000000-0000-0000-0000-000000000007/mcp/",
		"/.well-known/oauth-protected-resource/app/%37/mcp",
		"/.well-known/oauth-protected-resource/app/99999999999/mcp",
		"/.well-known/oauth-protected-resource/app/" + strings.Repeat("9", 5000) + "/mcp",
		"/.well-known/oauth-protected-resource/mcp/console",
		"/.well-known/oauth-protected-resource/llm/v1",
	} {
		if response := get(h.ServeProjectMCP, target); response.Code != http.StatusNotFound {
			t.Errorf("project %s: %d", target, response.Code)
		}
	}
	if response := get(h.ServeModel, "/.well-known/oauth-protected-resource/llm/"); response.Code != http.StatusNotFound {
		t.Errorf("llm/: %d", response.Code)
	}
}

func TestAuthorizationServerListsTheUnionOfServedScopes(t *testing.T) {
	h := handler(codingmeta.Config{
		Served: served(nativeauth.ResourceAdminMCP, nativeauth.ResourceProjectMCP, nativeauth.ResourceModel),
		Clients: func(context.Context) ([]nativeauth.Client, error) {
			return []nativeauth.Client{{ClientID: "a", Enabled: true, Kind: nativeauth.KindMCP, MetadataDocumentURL: "https://c.example/m.json"}}, nil
		},
		RegistrationEndpoint: func(context.Context) string { return origin + "/register" },
	})
	response := get(h.ServeAuthorizationServer, "/.well-known/oauth-authorization-server")
	var document struct {
		Issuer       string   `json:"issuer"`
		Scopes       []string `json:"scopes_supported"`
		Challenges   []string `json:"code_challenge_methods_supported"`
		Iss          bool     `json:"authorization_response_iss_parameter_supported"`
		ClientIDDocs bool     `json:"client_id_metadata_document_supported"`
		Registration string   `json:"registration_endpoint"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	want := "admin.read project.mcp.tools project.mcp.agents llm.invoke"
	if strings.Join(document.Scopes, " ") != want || document.Issuer != origin ||
		len(document.Challenges) != 1 || document.Challenges[0] != "S256" || !document.Iss ||
		!document.ClientIDDocs || document.Registration != origin+"/register" {
		t.Errorf("%+v", document)
	}
}

func TestAuthorizationServerOmitsWhatIsNotOn(t *testing.T) {
	h := handler(codingmeta.Config{
		Served: served(nativeauth.ResourceAdminMCP),
		Clients: func(context.Context) ([]nativeauth.Client, error) {
			// No metadata URL, a disabled one, and an `app` client with one.
			return []nativeauth.Client{
				{ClientID: "a", Enabled: true, Kind: nativeauth.KindMCP},
				{ClientID: "b", Enabled: false, Kind: nativeauth.KindMCP, MetadataDocumentURL: "https://c.example/m.json"},
				{ClientID: "c", Enabled: true, MetadataDocumentURL: "https://c.example/m.json"},
			}, nil
		},
	})
	body := get(h.ServeAuthorizationServer, "/.well-known/oauth-authorization-server").Body.String()
	for _, absent := range []string{"registration_endpoint", "client_id_metadata_document_supported", "project.mcp", "llm.invoke"} {
		if strings.Contains(body, absent) {
			t.Errorf("%s is in %s", absent, body)
		}
	}
}

func TestAuthorizationServerIsNotFoundWhenNothingIsServed(t *testing.T) {
	if response := get(handler(codingmeta.Config{}).ServeAuthorizationServer, "/.well-known/oauth-authorization-server"); response.Code != http.StatusNotFound {
		t.Fatalf("%d", response.Code)
	}
}

func unauthorized(next *string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if *next != "" {
			w.Header().Set("WWW-Authenticate", *next)
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
}

func challengeOf(h *codingmeta.Handler, kind nativeauth.ResourceKind, target, own string) string {
	response := httptest.NewRecorder()
	h.Challenge(kind)(unauthorized(&own)).ServeHTTP(response, httptest.NewRequest(http.MethodPost, target, nil))
	return response.Header().Get("WWW-Authenticate")
}

func TestA401CarriesTheMetadataURLAndTheScopeOnceServed(t *testing.T) {
	h := handler(codingmeta.Config{Served: served(nativeauth.ResourceProjectMCP, nativeauth.ResourceModel)})
	if got, want := challengeOf(h, nativeauth.ResourceProjectMCP, "/app/00000000-0000-0000-0000-000000000007/mcp/tools", ""),
		`Bearer resource_metadata="`+origin+`/.well-known/oauth-protected-resource/app/00000000-0000-0000-0000-000000000007/mcp", scope="project.mcp.tools project.mcp.agents"`; got != want {
		t.Errorf("project: %q", got)
	}
	if got, want := challengeOf(h, nativeauth.ResourceModel, "/llm/v1/models", ""),
		`Bearer resource_metadata="`+origin+`/.well-known/oauth-protected-resource/llm", scope="llm.invoke"`; got != want {
		t.Errorf("model: %q", got)
	}
	if got := challengeOf(h, nativeauth.ResourceModel, "/llm/v1/models", "Bearer realm=own"); got != "Bearer realm=own" {
		t.Errorf("a challenge of its own was replaced: %q", got)
	}
}

func TestA401KeepsTodaysHeaderWhileTheResourceIsNotServed(t *testing.T) {
	h := handler(codingmeta.Config{Served: served(nativeauth.ResourceAdminMCP)})
	for _, kind := range []nativeauth.ResourceKind{nativeauth.ResourceProjectMCP, nativeauth.ResourceModel} {
		if got := challengeOf(h, kind, "/app/00000000-0000-0000-0000-000000000007/mcp", ""); got != "" {
			t.Errorf("%s: %q", kind, got)
		}
	}
}

func TestResolveIssuer(t *testing.T) {
	for _, tc := range []struct {
		raw        string
		governed   bool
		want       codingmeta.Issuer
		errContain string
	}{
		{"", false, codingmeta.IssuerNative, ""},
		{"", true, codingmeta.IssuerGovernedInbound, ""},
		{"native", true, codingmeta.IssuerNative, ""},
		{"native", false, codingmeta.IssuerNative, ""},
		{"governed_inbound", true, codingmeta.IssuerGovernedInbound, ""},
		{"governed_inbound", false, "", "needs the governed inbound MCP issuer"},
		{"Native", false, "", "is not a choice"},
		{"external", true, "", "ELITEA_CODING_CLIENTS_PROJECT_MCP_ISSUER"},
	} {
		got, err := codingmeta.ResolveIssuer(tc.raw, tc.governed)
		if tc.errContain != "" {
			if err == nil || !strings.Contains(err.Error(), tc.errContain) {
				t.Errorf("%q governed=%v: error %v", tc.raw, tc.governed, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%q governed=%v: %q, %v", tc.raw, tc.governed, got, err)
		}
	}
}

func TestProjectMetadataStaysTheGovernedOneUntilNativeIsServed(t *testing.T) {
	governed := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=300")
		_, _ = w.Write([]byte(`{"governed":true}`))
	})
	for name, tc := range map[string]struct {
		issuer codingmeta.Issuer
		served bool
		want   string
	}{
		"governed issuer":                 {codingmeta.IssuerGovernedInbound, false, "governed"},
		"governed issuer, native is open": {codingmeta.IssuerGovernedInbound, true, "governed"},
		"native chosen, not open yet":     {codingmeta.IssuerNative, false, "governed"},
		"native chosen, open":             {codingmeta.IssuerNative, true, "native"},
	} {
		t.Run(name, func(t *testing.T) {
			h := handler(codingmeta.Config{Served: func(_ context.Context, kind nativeauth.ResourceKind) bool {
				return tc.served && kind == nativeauth.ResourceProjectMCP
			}})
			response := httptest.NewRecorder()
			h.ProjectMCPDocument(governed, func(context.Context) codingmeta.Issuer { return tc.issuer }).ServeHTTP(response, httptest.NewRequest(http.MethodGet, projectPRM, nil))
			if got := strings.Contains(response.Body.String(), "governed"); got != (tc.want == "governed") {
				t.Errorf("%s", response.Body)
			}
		})
	}
	// With no governed inbound the document is native: 404 until served.
	h := handler(codingmeta.Config{})
	response := httptest.NewRecorder()
	h.ProjectMCPDocument(nil, func(context.Context) codingmeta.Issuer { return codingmeta.IssuerNative }).ServeHTTP(response, httptest.NewRequest(http.MethodGet, projectPRM, nil))
	if response.Code != http.StatusNotFound {
		t.Errorf("%d", response.Code)
	}
}
