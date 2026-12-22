package admin_test

// The handler half of the token rule (ADR-0059 R1.2b): the identity provider
// save classifies the request, then applies the rule to the entry it
// classified, with the token caller the middleware of internal/api recorded
// (internal/api/token_critical_action_route_test.go holds the middleware).

import (
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// asToken serves router for a personal access token caller.
func asToken(router http.Handler, caller adminaccess.TokenCaller) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, r.WithContext(adminaccess.ContextWithTokenCaller(r.Context(), caller)))
	})
}

// No personal access token changes a provider's metadata address (the OIDC
// issuer, which is the discovery address: a trust action): the repair path of
// an identity provider by token ended with `inherit` (ADR-0059 R4.2). A scoped
// token of an admin and a scoped token of a global administrator are both
// refused it with the token code; the admin still renames.
func TestNoTokenChangesIdentityProviderTrust(t *testing.T) {
	env := newSplitEnvironment(t)
	const target = "/identity_providers/administration/corporate"
	issuer := func() string { return env.providers.rows["corporate"].OIDC.Issuer }

	admin := asToken(env.as(append([]string{adminaccess.IdentitySSOTrustManage}, plainAdministrator...)),
		adminaccess.TokenCaller{Access: adminaccess.TokenAccessScoped})
	recorder := splitDo(admin, http.MethodPut, target, oidcBody("Corporate SSO", "https://idp2.example.com"))
	if got := refusal(t, recorder); got != adminaccess.CodeTokenCriticalAction {
		t.Fatalf("scoped admin metadata change = %d %s, want the token refusal", recorder.Code, recorder.Body)
	}
	super := asToken(env.as(globalAdministrator),
		adminaccess.TokenCaller{Access: adminaccess.TokenAccessScoped})
	recorder = splitDo(super, http.MethodPut, target, oidcBody("Corporate SSO", "https://idp2.example.com"))
	if got := refusal(t, recorder); got != adminaccess.CodeTokenCriticalAction {
		t.Fatalf("scoped super_admin metadata change = %d %s, want the token refusal", recorder.Code, recorder.Body)
	}
	if got := issuer(); got != "https://idp.example.com" {
		t.Fatalf("a refused save wrote the issuer %q", got)
	}

	// A rename is a settings save: open to the admin's scoped token.
	if recorder := splitDo(admin, http.MethodPut, target,
		oidcBody("Renamed", "https://idp.example.com")); recorder.Code != http.StatusOK {
		t.Fatalf("scoped admin rename = %d %s, want 200", recorder.Code, recorder.Body)
	}
}
