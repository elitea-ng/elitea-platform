package api_test

// Router-level wiring of the client telemetry route (ADR-0058 §12, E9.1b):
// POST /api/v2/telemetry/client sits in the /api/v2 group behind Auth, reads
// the client_telemetry section from the one cached native client policy, and
// refuses a personal access token, an unauthenticated call, a forbidden kind
// and a body over 16 KiB.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/nativepolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// telemetryValidator authenticates `native-mac-*` bearers as a macOS device
// session and anything else as a personal access token.
type telemetryValidator struct{}

func (telemetryValidator) ValidateToken(_ context.Context, token string) (auth.User, error) {
	user := auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000070", Email: "u@example.test", AuthType: "token",
		CredentialKind: auth.CredentialKindToken}
	if strings.HasPrefix(token, "native-mac-") {
		user.NativeClientID = "ai.elitea.desktop"
		user.NativePlatform = "macos"
	}
	return user, nil
}

func TestClientTelemetryRouteIsComposedIntoTheAPIGroup(t *testing.T) {
	policy := platformconfig.DefaultNativeClientPolicy()
	policy.Telemetry = platformconfig.ClientTelemetryPolicy{
		Web: platformconfig.TelemetryDefaultOn, Desktop: platformconfig.TelemetryDefaultOff,
		Mobile: platformconfig.TelemetryForbidden, Level: platformconfig.TelemetryLevelErrors,
	}
	cfg := buildMinimalRouterConfig(t, telemetryValidator{}, nil, nil)
	cfg.NativePolicy = nativepolicy.NewWithLoader(func(context.Context) (platformconfig.NativeClientPolicy, error) {
		return policy, nil
	}, nil)
	r := api.NewRouter(cfg)

	report := `{"error_class":"TypeError","message":"at /Users/alice/app.js?x=1","app_version":"1.0.0","platform":"macos"}`
	call := func(bearer, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v2/telemetry/client", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
			// The default minimum is the contract minimum (ADR-0068): 2.0.0.
			req.Header.Set(apimw.ClientVersionHeader, "2.0.0")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	if got := call("native-mac-a", report); got.Code != http.StatusAccepted {
		t.Fatalf("desktop session = %d %s, want 202", got.Code, got.Body.String())
	}
	if got := call("pat-a", report); got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "telemetry_forbidden") {
		t.Fatalf("personal access token = %d %s, want 403 telemetry_forbidden", got.Code, got.Body.String())
	}
	if got := call("", report); got.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d, want 401", got.Code)
	}
	big := `{"error_class":"E","message":"m","app_version":"1","platform":"macos","stack":"` + strings.Repeat("y", 17<<10) + `"}`
	if got := call("native-mac-a", big); got.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over 16 KiB = %d, want 413", got.Code)
	}

	// The desktop policy, not the web one, applies to a desktop session.
	policy.Telemetry.Desktop = platformconfig.TelemetryForbidden
	cfg.NativePolicy.Invalidate()
	if got := call("native-mac-a", report); got.Code != http.StatusForbidden {
		t.Fatalf("desktop forbidden while web is default_on = %d %s, want 403", got.Code, got.Body.String())
	}
}
