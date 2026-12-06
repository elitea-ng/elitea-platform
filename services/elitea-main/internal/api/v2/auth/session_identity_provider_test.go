package auth

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

// ADR-0058 E10.3 (issue 2475): a browser session names the configured
// identity provider row it signed in through, so its lifecycle audit rows
// can say idp=<key>. The environment-configured OIDC provider has no row and
// names none.
func TestSessionIdentityProviderIsTheConfiguredRowKeyOnly(t *testing.T) {
	if got := sessionIdentityProvider(identityrepo.ProviderBinding{Key: "corporate_sso", Issuer: "https://idp.example"}); got != "corporate_sso" {
		t.Fatalf("stored provider = %q, want corporate_sso", got)
	}
	if got := sessionIdentityProvider(identityrepo.ProviderBinding{
		Key: identityrepo.EnvironmentProviderKey, Issuer: "https://idp.example",
	}); got != "" {
		t.Fatalf("environment provider = %q, want none", got)
	}
}

func TestASAMLSignInRecordsTheIdentityProviderOfTheSession(t *testing.T) {
	rig := newACSRig(t)
	instant := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	rig.instant = &instant

	if recorder := rig.signIn(t, "target_to=%2Fapp"); recorder.Code != http.StatusFound {
		t.Fatalf("ACS: %d %s", recorder.Code, recorder.Body.String())
	}
	rows := rig.rows()
	if len(rows) != 1 || rows[0].Provider != browsersession.ProviderSAML || rows[0].IdentityProvider != "entra" {
		t.Fatalf("session rows = %+v, want one SAML row naming the provider row entra", rows)
	}
}

// Both federated sign-in paths pass the provider row's key to the session.
func TestEveryFederatedSignInNamesItsIdentityProvider(t *testing.T) {
	for file, function := range map[string]string{"oidc.go": "Callback", "saml.go": "ACS"} {
		body := functionSource(t, file, function)
		if !strings.Contains(body, "IdentityProvider: sessionIdentityProvider(runtime.binding)") {
			t.Errorf("%s.%s no longer names the identity provider on the session it issues", file, function)
		}
	}
}
