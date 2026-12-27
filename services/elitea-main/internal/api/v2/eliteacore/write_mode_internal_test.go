package eliteacore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// requestWriteMode reads the mode of the URL through the mapping of
// consoleaddr. Today it answers every value as it was: the known one, other
// modes, an unknown word and an empty parameter.
func TestRequestWriteModeChangesNoValueToday(t *testing.T) {
	for _, value := range []string{"administration", "default", "developer", "unknown", ""} {
		rctx := chi.NewRouteContext()
		if value != "" {
			rctx.URLParams.Add("mode", value)
		}
		r := httptest.NewRequest(http.MethodPost, "/x", nil)
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
		if got := requestWriteMode(r); got != value {
			t.Errorf("requestWriteMode(%q) = %q", value, got)
		}
	}
}
