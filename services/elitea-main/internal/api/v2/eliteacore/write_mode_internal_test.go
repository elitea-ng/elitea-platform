package eliteacore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// requestWriteMode reads the mode of the URL through the mapping of
// consoleaddr: `console` is the stored administration mode, the stored
// spelling is refused (answered as no mode), and every other value is as it was.
func TestRequestWriteModeMapsOnlyTheURLSpelling(t *testing.T) {
	for value, want := range map[string]string{"console": "administration", "administration": "", "default": "default", "developer": "developer", "unknown": "unknown", "": ""} {
		rctx := chi.NewRouteContext()
		if value != "" {
			rctx.URLParams.Add("mode", value)
		}
		r := httptest.NewRequest(http.MethodPost, "/x", nil)
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
		if got := requestWriteMode(r); got != want {
			t.Errorf("requestWriteMode(%q) = %q, want %q", value, got, want)
		}
	}
}
