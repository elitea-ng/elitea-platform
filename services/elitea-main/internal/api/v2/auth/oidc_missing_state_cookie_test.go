package auth

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A callback that reaches a different host name than the sign-in began on
// (127.0.0.1 vs localhost) carries no host-only state cookie. It is refused
// as before, but with a page that names the next step, and the host it
// arrived on is logged for the operator (#3407).
func TestACallbackWithoutTheStateCookieAnswersAPageNamingTheNextStep(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)

	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/auth/oidc/callback?code=c&state=s", nil)
	recorder := httptest.NewRecorder()
	handler.Callback(recorder, request)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("content type = %q, want an HTML page", got)
	}
	body := recorder.Body.String()
	for _, want := range []string{"configured address", "sign in again"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not name the next step (%q missing): %s", want, body)
		}
	}
	if strings.Contains(body, "missing state cookie") {
		t.Errorf("the page still answers the bare refusal: %s", body)
	}
	if !strings.Contains(logged.String(), "127.0.0.1:8080") || !strings.Contains(logged.String(), "level=WARN") {
		t.Errorf("the request Host was not logged at warn: %s", logged.String())
	}
}
