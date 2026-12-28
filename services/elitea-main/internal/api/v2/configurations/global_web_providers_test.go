package configurations_test

// The web provider key surface (#4199) without a database: what it refuses
// before it touches a store. The writes, the listing and the connection test
// are measured against PostgreSQL in
// global_web_providers_postgres_integration_test.go.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
)

func webProviderUnitRouter(options ...configurations.Option) chi.Router {
	handler := configurations.NewHandler(nil, options...)
	r := chi.NewRouter()
	r.Mount("/console/web-providers", handler.WebProviderRoutes(openCatalogueGatesExternal))
	return r
}

func webProviderUnitDo(t *testing.T, router chi.Router, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

// A shodan write is refused with the registered fault code on every verb, and
// before any store is read: the handler has no pool here, so a refusal that
// came after the store would answer 503 instead.
func TestAShodanWriteIsRefusedWithItsFaultCode(t *testing.T) {
	router := webProviderUnitRouter(configurations.WithPublicProjectID(objectids.ProjectIDFromTestNumber(1)))
	for _, call := range []struct{ method, target, body string }{
		{http.MethodPut, "/console/web-providers/shodan", `{"api_key":"sk-shodan-secret"}`},
		{http.MethodDelete, "/console/web-providers/shodan", ""},
		{http.MethodPost, "/console/web-providers/shodan/test", ""},
	} {
		recorder := webProviderUnitDo(t, router, call.method, call.target, call.body)
		if recorder.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s %s = %d, want 422: %s", call.method, call.target, recorder.Code, recorder.Body.String())
		}
		var body struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Code != string(faults.ToolkitWebProviderNotShareable) {
			t.Fatalf("%s %s code = %q (%v), want %s", call.method, call.target, body.Code, err,
				faults.ToolkitWebProviderNotShareable)
		}
		if strings.Contains(recorder.Body.String(), "sk-shodan-secret") {
			t.Fatalf("the refusal echoes the key: %s", recorder.Body.String())
		}
	}
}

func TestAnUnknownWebProviderIsNotFound(t *testing.T) {
	router := webProviderUnitRouter(configurations.WithPublicProjectID(objectids.ProjectIDFromTestNumber(1)))
	for _, name := range []string{"duckduckgo_instant", "github", "open_ai", "TAVILY"} {
		recorder := webProviderUnitDo(t, router, http.MethodPut, "/console/web-providers/"+name, `{"api_key":"k"}`)
		if recorder.Code != http.StatusNotFound {
			t.Errorf("PUT %s = %d, want 404: %s", name, recorder.Code, recorder.Body.String())
		}
	}
}

// A body that is not one literal key is refused before the store, and the
// refusal does not repeat what was sent.
func TestAWebProviderKeyMustBeOneLiteralToken(t *testing.T) {
	router := webProviderUnitRouter(configurations.WithPublicProjectID(objectids.ProjectIDFromTestNumber(1)))
	for name, body := range map[string]string{
		"empty":            `{"api_key":""}`,
		"blank":            `{"api_key":"   "}`,
		"spaces inside":    `{"api_key":"tvly abc"}`,
		"non ascii":        "{\"api_key\":\"tvly-\u00e9\"}",
		"secret reference": `{"api_key":"{{secret.other_secret}}"}`,
		"unknown field":    `{"api_key":"tvly-abc","shared":false}`,
		"data object":      `{"data":{"api_key":"tvly-abc"}}`,
		"not an object":    `"tvly-abc"`,
		"too long":         `{"api_key":"` + strings.Repeat("a", 9000) + `"}`,
	} {
		recorder := webProviderUnitDo(t, router, http.MethodPut, "/console/web-providers/tavily", body)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: PUT = %d, want 400: %s", name, recorder.Code, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), "other_secret") || strings.Contains(recorder.Body.String(), "tvly-abc") {
			t.Errorf("%s: the refusal repeats the request: %s", name, recorder.Body.String())
		}
	}
}

// A deployment with no public project has nowhere to publish a key: 503, not a
// default that would store the key in a schema nobody reads.
func TestWebProvidersNeedAPublicProject(t *testing.T) {
	router := webProviderUnitRouter()
	for _, call := range []struct{ method, target, body string }{
		{http.MethodGet, "/console/web-providers/", ""},
		{http.MethodPut, "/console/web-providers/tavily", `{"api_key":"tvly-abc"}`},
		{http.MethodDelete, "/console/web-providers/tavily", ""},
		{http.MethodPost, "/console/web-providers/tavily/test", ""},
	} {
		recorder := webProviderUnitDo(t, router, call.method, call.target, call.body)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503: %s", call.method, call.target, recorder.Code, recorder.Body.String())
		}
	}
}

// The gates are taken from the catalogue gates and applied per route: a view
// gate on the listing, the manage gate on everything else.
func TestWebProviderRoutesTakeTheirGates(t *testing.T) {
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	}
	pass := func(next http.Handler) http.Handler { return next }
	handler := configurations.NewHandler(nil, configurations.WithPublicProjectID(objectids.ProjectIDFromTestNumber(1)))
	r := chi.NewRouter()
	r.Mount("/w", handler.WebProviderRoutes(configurations.CatalogueGates{View: pass, Manage: deny}))

	if got := webProviderUnitDo(t, r, http.MethodGet, "/w/", "").Code; got == http.StatusForbidden {
		t.Errorf("the listing was refused by the manage gate")
	}
	for _, call := range []struct{ method, target string }{
		{http.MethodPut, "/w/tavily"}, {http.MethodDelete, "/w/tavily"}, {http.MethodPost, "/w/tavily/test"},
	} {
		if got := webProviderUnitDo(t, r, call.method, call.target, `{"api_key":"k"}`).Code; got != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403 from the manage gate", call.method, call.target, got)
		}
	}
}
