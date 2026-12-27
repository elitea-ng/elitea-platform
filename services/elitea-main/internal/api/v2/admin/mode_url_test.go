package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func requestWithMode(value string) *http.Request {
	rctx := chi.NewRouteContext()
	if value != "" {
		rctx.URLParams.Add("mode", value)
	}
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

// The handler reads the mode of its URL through the mapping of consoleaddr.
// Only `console` names the administration mode; the stored spelling is not a
// URL value, and other modes, an unknown word and an empty parameter do not.
func TestIsAdministrationModeReadsTheURLValue(t *testing.T) {
	for value, want := range map[string]bool{
		"console":        true,
		"administration": false,
		"default":        false,
		"developer":      false,
		"unknown":        false,
		"Console":        false,
		"":               false,
	} {
		if got := isAdministrationMode(requestWithMode(value)); got != want {
			t.Errorf("isAdministrationMode(%q) = %v, want %v", value, got, want)
		}
	}
}
