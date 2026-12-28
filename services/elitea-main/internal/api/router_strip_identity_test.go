package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
)

// TestRouterStripsClientIdentityHeaders proves the root router mounts
// apimw.StripClientIdentityHeaders ahead of every route (#1359). It is what
// keeps a caller-chosen identity out of elitea-main now that no edge is
// required in front of it; tests/deployedge holds the list to the edges'.
func TestRouterStripsClientIdentityHeaders(t *testing.T) {
	var seen http.Header
	reached := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.WriteHeader(http.StatusAccepted)
	})
	router := NewRouter(RouterConfig{CurrentAgentStart: reached})

	request := httptest.NewRequest(http.MethodPost, "/api/v2/elitea_core/messages/prompt_lib/00000000-0000-0000-0000-000000000002/conversation", nil)
	for _, name := range apimw.ClientIdentityHeaders {
		request.Header.Set(name, "client-chosen")
	}
	request.Header.Set("X-Elitea-Execution-Id", "exec-1")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusAccepted || seen == nil {
		t.Fatalf("status = %d: the probe route was not reached, so this test proves nothing", response.Code)
	}
	for _, name := range apimw.ClientIdentityHeaders {
		if value := seen.Get(name); value != "" {
			t.Errorf("%s reached the route as %q", name, value)
		}
	}
	if got := seen.Get("X-Elitea-Execution-Id"); got != "exec-1" {
		t.Errorf("X-Elitea-Execution-Id = %q, want it kept for /llm attribution", got)
	}
}

// TestRouterStripsAClientAssembler: the assembler of the signed identity
// tuple (ADR-0058 E1.19) is never a caller's to send. A /llm request with a
// session or a personal access token that carries X-Elitea-Assembler reaches
// no route with it; llmproxy also strips it before signing
// (TestInjectIdentityStripsAnInboundAssembler) and reads the assembler from a
// verified peer identity only.
func TestRouterStripsAClientAssembler(t *testing.T) {
	var seen http.Header
	reached := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.WriteHeader(http.StatusAccepted)
	})
	router := NewRouter(RouterConfig{CurrentAgentStart: reached})
	request := httptest.NewRequest(http.MethodPost, "/api/v2/elitea_core/messages/prompt_lib/00000000-0000-0000-0000-000000000002/conversation", nil)
	request.Header.Set("X-Elitea-Assembler", "worker")
	request.Header.Set("Authorization", "Bearer personal-access-token")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted || seen == nil {
		t.Fatalf("status = %d: the probe route was not reached", response.Code)
	}
	if got := seen.Get("X-Elitea-Assembler"); got != "" {
		t.Fatalf("X-Elitea-Assembler reached the route as %q", got)
	}
}

// TestRouterStripsTheDesktopDeviceAndKey (ADR-0058 E9.11a): the device and
// the registered key of the desktop assembler are elitea-main's to set from
// its key store; a caller's copies reach no route. The desktop's own part
// kinds and signature are kept for /llm, which forwards them only beside the
// device and key it read itself.
func TestRouterStripsTheDesktopDeviceAndKey(t *testing.T) {
	var seen http.Header
	reached := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.WriteHeader(http.StatusAccepted)
	})
	router := NewRouter(RouterConfig{CurrentAgentStart: reached})
	request := httptest.NewRequest(http.MethodPost, "/api/v2/elitea_core/messages/prompt_lib/00000000-0000-0000-0000-000000000002/conversation", nil)
	request.Header.Set("X-Elitea-Assembler-Device", "3f2a9c1e-7b4d-4e8a-9c2f-1d6b5a4e3c21")
	request.Header.Set("X-Elitea-Assembler-Key", "forged")
	request.Header.Set("X-Elitea-Part-Kinds", "user_turn")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted || seen == nil {
		t.Fatalf("status = %d: the probe route was not reached", response.Code)
	}
	if seen.Get("X-Elitea-Assembler-Device") != "" || seen.Get("X-Elitea-Assembler-Key") != "" {
		t.Fatalf("the desktop device or key reached the route: %v", seen)
	}
	if seen.Get("X-Elitea-Part-Kinds") != "user_turn" {
		t.Fatal("the desktop's part kinds were stripped before /llm could read them")
	}
}
