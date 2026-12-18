package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// #4015 (ADR-0039 A1.6): the bridge's governed handler serves the two toolkit
// reads and the facades' allowlisted tools; any other facade tool is refused
// with the named code before a facade sees it, and no other route exists.
func TestTheGovernedProviderHandlerServesOnlyTheAllowlist(t *testing.T) {
	t.Parallel()
	served := map[string]int{}
	named := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			served[name]++
			w.WriteHeader(http.StatusNoContent)
		})
	}
	handler := governedProviderHandler(named("toolkits"), named("deepwiki"), named("inventory"))
	cases := []struct {
		method, path string
		status       int
		reached      string
	}{
		{http.MethodGet, "/api/v2/elitea_core/tool/prompt_lib/7/41", http.StatusNoContent, "toolkits"},
		{http.MethodGet, "/api/v2/elitea_core/toolkits/prompt_lib/7", http.StatusNoContent, "toolkits"},
		{http.MethodPost, "/api/v2/deepwiki/tools/7/wikis_query/search_wiki/invoke", http.StatusNoContent, "deepwiki"},
		{http.MethodGet, "/api/v2/deepwiki/invocations/7/wikis_query/search_code/inv-1", http.StatusNoContent, "deepwiki"},
		{http.MethodPost, "/api/v2/inventory/tools/7/inventory_search/query_graph/invoke", http.StatusNoContent, "inventory"},
		{http.MethodPost, "/api/v2/deepwiki/tools/7/wikis_query/ask/invoke", http.StatusForbidden, ""},
		{http.MethodPost, "/api/v2/deepwiki/tools/7/wiki_query/resolve_and_ask/invoke", http.StatusForbidden, ""},
		{http.MethodPost, "/api/v2/inventory/tools/7/inventory_search/investigate/invoke", http.StatusForbidden, ""},
		{http.MethodPost, "/api/v2/inventory/tools/7/inventory_search/read_file/invoke", http.StatusForbidden, ""},
		{http.MethodPost, "/api/v2/inventory/tools/7/inventory_search/search_code/invoke", http.StatusForbidden, ""},
		{http.MethodPost, "/api/v2/inventory/tools/7/inventory/run_ingestion/invoke", http.StatusForbidden, ""},
		{http.MethodPut, "/api/v2/elitea_core/tool/prompt_lib/7/41", http.StatusMethodNotAllowed, ""},
		{http.MethodGet, "/api/v2/elitea_core/tools/prompt_lib/7", http.StatusNotFound, ""},
	}
	for _, c := range cases {
		before := served[c.reached]
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(c.method, c.path, nil))
		if response.Code != c.status {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, response.Code, c.status)
		}
		if c.reached != "" && served[c.reached] != before+1 {
			t.Errorf("%s %s did not reach %s", c.method, c.path, c.reached)
		}
	}
	if served[""] != 0 {
		t.Fatal("a refused call reached a handler")
	}
}
