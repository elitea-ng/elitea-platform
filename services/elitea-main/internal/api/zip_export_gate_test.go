package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The zip streams file bytes, so it needs the extra permission the attachment
// download needs; md and json do not (issue 3748).
func TestZipExportNeedsTheExtraPermissionOnlyForZip(t *testing.T) {
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	}
	handler := zipExportNeeds(deny)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	for query, want := range map[string]int{
		"":               http.StatusOK,
		"?format=md":     http.StatusOK,
		"?format=json":   http.StatusOK,
		"?format=zip":    http.StatusForbidden,
		"?format=ZIP":    http.StatusForbidden,
		"?format=%20zip": http.StatusForbidden,
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/export"+query, nil))
		if rec.Code != want {
			t.Errorf("%q: status %d, want %d", query, rec.Code, want)
		}
	}
}
