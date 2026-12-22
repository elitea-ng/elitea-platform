package llmproxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestTheClientSessionNeverReachesTheProvider: the client's session label
// (#4298) is for the request log. Through the real handler and REAL bifrost
// core, the provider request carries neither the header nor its value, and a
// malformed label answers exactly as a good one and as none.
func TestTheClientSessionNeverReachesTheProvider(t *testing.T) {
	const label = "pi-session-label-0193f0aa"
	h, backend := anthropicNamedVLLMHandler(t)
	for _, sent := range []string{"", label, label + " not one identifier"} {
		request := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions",
			strings.NewReader(`{"model":"`+anthropicNamedModel+`","messages":[{"role":"user","content":"hi"}]}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(headerProjectID, mapProjectID)
		if sent != "" {
			request.Header.Set("X-Elitea-Client-Session", sent)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), label) {
			t.Fatalf("label %q: status %d, body %s", sent, rec.Code, rec.Body)
		}
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.headers) != 3 {
		t.Fatalf("the provider got %d requests, want 3", len(backend.headers))
	}
	for _, header := range backend.headers {
		for name, values := range header {
			if strings.EqualFold(name, "X-Elitea-Client-Session") || strings.Contains(strings.Join(values, " "), label) {
				t.Errorf("the provider received %s: %q", name, values)
			}
		}
	}
}
