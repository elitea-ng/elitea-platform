package telemetry_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
)

func TestTemplateShapedAcceptsRouteTemplates(t *testing.T) {
	for _, route := range []string{
		"/",
		"/chat/:conversationId",
		"/agents/{agentID}",
		"/home/dashboard",
		"/settings/profile/",
		"/api/v2/elitea_core/platform_settings",
		"/a/b.c/d~e/f-g",
		"/v2",
	} {
		if !telemetry.TemplateShaped(route) {
			t.Errorf("TemplateShaped(%q) = false, want true", route)
		}
	}
}

// The id-like and malformed values the shape check stands in against
// (coordinator decision: the SPA has no server-side route table).
func TestTemplateShapedRefusesValues(t *testing.T) {
	cases := map[string]string{
		"a uuid":                     "/chat/3f2a9c4e-1b2c-4d5e-8f90-0123456789ab",
		"an upper-case uuid":         "/chat/3F2A9C4E-1B2C-4D5E-8F90-0123456789AB",
		"digits only":                "/projects/42/agents",
		"16 hex characters":          "/runs/0123456789abcdef",
		"more hex characters":        "/runs/deadbeefdeadbeefdeadbeef",
		"an opaque run":              "/share/a1b2c3d4e5f6g7h8i9j0",
		"a long opaque run":          "/share/Zx9Qk2Lm8Np4Rt6Vw1Yb3Cd5Ef7Gh",
		"a query string":             "/settings/profile?tab=keys",
		"a fragment":                 "/settings/profile#keys",
		"a full URL":                 "https://app.example.com/chat/:conversationId",
		"no leading slash":           "chat/:conversationId",
		"an empty segment":           "/chat//x",
		"empty":                      "",
		"a space":                    "/chat/my notes",
		"a percent-encoded value":    "/files/notes%20x",
		"a malformed parameter":      "/chat/:1abc",
		"a parameter with a pattern": "/chat/{id:[0-9]+}",
		"over 256 bytes":             "/" + strings.Repeat("a", 256),
	}
	for name, route := range cases {
		if telemetry.TemplateShaped(route) {
			t.Errorf("%s: TemplateShaped(%q) = true, want false", name, route)
		}
	}
}

func TestRouteTableReadsTheComposedRouter(t *testing.T) {
	router := chi.NewRouter()
	noop := func(http.ResponseWriter, *http.Request) {}
	router.Route("/api/v2", func(r chi.Router) {
		r.Get("/agents/{agentID}", noop)
		r.Get("/elitea_core/platform_settings", noop)
		r.Mount("/sub", func() http.Handler {
			sub := chi.NewRouter()
			sub.Post("/items/{itemID}/run", noop)
			return sub
		}())
		r.Get("/files/*", noop)
	})
	table := telemetry.NewRouteTable()
	if table.Has("/api/v2/agents/:id") {
		t.Fatal("an unbound table must have no route")
	}
	table.Bind(router)
	for route, want := range map[string]bool{
		"/api/v2/agents/:id":                                  true,
		"/api/v2/agents/{agentID}":                            true,
		"/api/v2/agents/{x}/":                                 true,
		"/api/v2/elitea_core/platform_settings":               true,
		"/api/v2/sub/items/:itemID/run":                       true,
		"/api/v2/agents/3f2a9c4e-1b2c-4d5e-8f90-0123456789ab": false,
		"/api/v2/agents":                                      false,
		"/api/v2/files/anything":                              false,
		"/api/v2/unknown/:id":                                 false,
		"/api/v2/agents/:id?x=1":                              false,
	} {
		if got := table.Has(route); got != want {
			t.Errorf("Has(%q) = %v, want %v", route, got, want)
		}
	}
}
