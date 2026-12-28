package adminui

// The console is served at /console/ and nowhere else. The old address answers
// like any path nothing serves: no page, and no redirect to the new one.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func mountedConsole(t *testing.T) http.Handler {
	t.Helper()
	handler := NewHandler(Config{StaticDir: adminIndexFixture(t), ViteServerURL: "/api/v2", BasePath: "/console", SecretKey: cspTestSecret})
	root := chi.NewRouter()
	root.Mount("/console", handler.Routes())
	return root
}

func TestTheConsoleIsServedAtConsole(t *testing.T) {
	t.Parallel()
	root := mountedConsole(t)
	for _, path := range []string{"/console", "/console/", "/console/users", "/console/security/signals"} {
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK && rec.Code != http.StatusMovedPermanently {
			t.Errorf("GET %s = %d, want the console page", path, rec.Code)
		}
	}
}

func TestTheOldAddressIsAnUnknownPathWithNoRedirect(t *testing.T) {
	t.Parallel()
	root := mountedConsole(t)
	for _, path := range []string{"/admin", "/admin/", "/admin/app", "/admin/app/", "/admin/app/users", "/admin/app/security/signals"} {
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 like any unknown path", path, rec.Code)
		}
		if location := rec.Header().Get("Location"); location != "" {
			t.Errorf("GET %s redirects to %s; the old address has no redirect", path, location)
		}
	}
}

// The policy of the page names no path, so a change of the address needs none
// of it.
func TestThePolicyNamesNoPathOfTheConsole(t *testing.T) {
	t.Parallel()
	csp := serveAdminPage(t, adminIndexFixture(t), "operator@example.com").Header().Get("Content-Security-Policy")
	for _, word := range []string{"/console", "/admin"} {
		if strings.Contains(csp, word) {
			t.Errorf("the policy names %q:\n%s", word, csp)
		}
	}
}
