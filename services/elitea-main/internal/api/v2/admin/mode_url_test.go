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
// Today no value changes its answer: the known one, other modes, an unknown
// word and an empty parameter.
func TestIsAdministrationModeReadsTheURLValue(t *testing.T) {
	for value, want := range map[string]bool{
		"administration": true,
		"default":        false,
		"developer":      false,
		"unknown":        false,
		"Administration": false,
		"":               false,
	} {
		if got := isAdministrationMode(requestWithMode(value)); got != want {
			t.Errorf("isAdministrationMode(%q) = %v, want %v", value, got, want)
		}
	}
}
