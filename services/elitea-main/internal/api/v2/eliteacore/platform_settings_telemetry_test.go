package eliteacore_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// TestPlatformSettingsCarriesTheCallersClientTelemetry (ADR-0058 §12, E9.1a):
// a browser, or a caller with no client kind, gets the web entry; a desktop or
// mobile session gets its own kind's, so the desktop build of the web
// application never runs under the web policy; a native session of platform
// `other` gets forbidden. With no store the section's defaults apply.
func TestPlatformSettingsCarriesTheCallersClientTelemetry(t *testing.T) {
	for name, test := range map[string]struct {
		user   *auth.User
		policy string
	}{
		"signed out":      {nil, "default_on"},
		"browser session": {&auth.User{UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindSession}, "default_on"},
		"personal token":  {&auth.User{UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindToken}, "default_on"},
		"desktop session": {&auth.User{UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindNative, NativePlatform: "macos"}, "default_off"},
		"mobile session":  {&auth.User{UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindNative, NativePlatform: "android"}, "default_off"},
		// A native session of no known kind fails closed, never web.
		"other session": {&auth.User{UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindNative, NativePlatform: "other"}, "forbidden"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if test.user != nil {
			req = req.WithContext(auth.ContextWithUser(req.Context(), *test.user))
		}
		w := httptest.NewRecorder()
		newHandler().PlatformSettings(w, req)
		assertStatus(t, w, http.StatusOK)
		entry, ok := decodeObj(t, w)["client_telemetry"].(map[string]any)
		if !ok {
			t.Fatalf("%s: client_telemetry missing", name)
		}
		if entry["policy"] != test.policy || entry["level"] != "errors" || len(entry) != 2 {
			t.Errorf("%s: client_telemetry = %v, want policy %s at errors", name, entry, test.policy)
		}
	}
}
