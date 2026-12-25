package adminui

// The injected `window.admin_ui_config` carries only what the console needs
// before its first request: the API base, the operator's id and display
// name, and the access state (ADR-0059 decision 6, R4.9, issue 2623). The
// flat permission list is gone: what the console shows comes from the
// capability document alone, and a second statement of it would drift.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// injectedKeys serves the page and answers the keys of the injected object.
func injectedKeys(t *testing.T, cfg Config, cookie string) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"),
		[]byte("<html><body><!-- admin_ui_config --></body></html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	cfg.StaticDir = dir
	cfg.SecretKey = testSecret
	cfg.BasePath = "/admin/app"
	req := httptest.NewRequest(http.MethodGet, "/admin/app", nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "elitea_session", Value: cookie})
	}
	rec := httptest.NewRecorder()
	NewHandler(cfg).ServeSPA(rec, req)
	match := injectedConfig.FindStringSubmatch(rec.Body.String())
	if match == nil {
		t.Fatalf("no injected config in the served page:\n%s", rec.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(match[1]), &raw); err != nil {
		t.Fatalf("parse injected config %q: %v", match[1], err)
	}
	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func TestServeSPA_InjectsNoPermissionList(t *testing.T) {
	t.Parallel()
	want := []string{"access", "user_email", "user_id", "user_name", "vite_base_uri", "vite_server_url"}
	for name, tc := range map[string]struct {
		cfg    Config
		cookie string
	}{
		"administrator": {cfg: Config{Resolver: resolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(42), Permissions: []string{"admin.auth.users"}}, nil
		})}, cookie: validCookie(t)},
		"no administration role": {cfg: Config{Resolver: resolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(42), Permissions: []string{}}, nil
		})}, cookie: validCookie(t)},
		"resolver failed": {cfg: Config{Resolver: failingResolver(errors.New("database unavailable"))}, cookie: validCookie(t)},
		"anonymous":       {cfg: Config{}, cookie: ""},
	} {
		keys := injectedKeys(t, tc.cfg, tc.cookie)
		for _, key := range keys {
			if key == "permissions" || key == "roles" {
				t.Errorf("%s: the injected admin_ui_config carries %q: %v", name, key, keys)
			}
		}
		if len(keys) != len(want) {
			t.Errorf("%s: injected keys %v, want %v", name, keys, want)
			continue
		}
		for i := range want {
			if keys[i] != want[i] {
				t.Errorf("%s: injected keys %v, want %v", name, keys, want)
				break
			}
		}
	}
}
