package material_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/spi"
)

// The repository kinds and payload both facades' code toolkit expansion
// builds on: the kind by configuration type, its host with the engine's
// default, and the payload with or without the provider's material.
func TestRepositoryKindsAndPayload(t *testing.T) {
	t.Parallel()
	kind, ok := material.RepositoryKindFor("GitHub")
	if !ok || kind.EngineKey != "github_configuration" {
		t.Fatalf("github kind %+v", kind)
	}
	if host, err := kind.Host(map[string]any{}); err != nil || host == "" {
		t.Fatalf("default host %q %v", host, err)
	}
	if _, ok := material.RepositoryKindFor("jira"); ok {
		t.Fatal("jira is not a repository kind")
	}
	payload := material.RepositoryPayload(kind, nil, "octocat/hello", "trunk")
	if provider, _ := payload["github_configuration"].(map[string]any); provider == nil || len(provider) != 0 ||
		payload["repository"] != "octocat/hello" || payload["active_branch"] != "trunk" {
		t.Fatalf("payload %v", payload)
	}
}

func TestRouteInvokePathIsTheSPIPath(t *testing.T) {
	t.Parallel()
	router := chi.NewRouter()
	var got string
	router.Post("/api/v2/x/tools/{project_id}/{toolkit_name}/{tool_name}/invoke", func(_ http.ResponseWriter, r *http.Request) {
		got = material.RouteInvokePath(r)
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v2/x/tools/7/wikis_query/search_wiki/invoke", nil))
	if want := spi.InvokePath("wikis_query", "search_wiki"); got != want {
		t.Fatalf("path %q, want %q", got, want)
	}
}
