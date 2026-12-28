package admin_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The Configuration route gate follows the rule of every administration-mode
// gate (ADR-0059 decision 7): it answers a browser session on its permissions
// and refuses a native device session, whatever it holds.
func TestTheConfigurationGateFollowsTheAdministrationRule(t *testing.T) {
	t.Parallel()
	handler := admin.NewHandler(nil, admin.WithPermissionResolver(configGrantResolver{granted: adminaccess.Names()}))
	gate := handler.RequireConfigurationAccess(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		name string
		kind auth.CredentialKind
		want int
	}{
		{"browser session", "", http.StatusNoContent},
		{"native device session", auth.CredentialKindNative, http.StatusForbidden},
	} {
		req := httptest.NewRequestWithContext(auth.ContextWithUser(t.Context(), auth.User{ID: objectids.UserIDFromTestNumber(7).String(), CredentialKind: tc.kind}), http.MethodGet, configSchemasPath, nil)
		rec := httptest.NewRecorder()
		gate.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}
