package nativeauth_test

// ADR-0064 Amendment 2, A2.6 (story C0.4): the `localhost` redirect of an
// `mcp` client, through the real authorize, consent and token routes.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

const localhostRedirect = "http://localhost/callback"

func allowLocalhost(client *domain.Client) {
	client.RedirectURIs = append(client.RedirectURIs, localhostRedirect)
	client.AllowLocalhostRedirect = true
}

func TestAnAllowedLocalhostRedirectSignsInOnAnyPortAndExchangesTheSameRedirect(t *testing.T) {
	f := newConsentFixtureFor(t, allowLocalhost)
	read := adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeRead)
	const used = "http://localhost:53123/callback"
	c := f.open(map[string]string{"redirect_uri": used, "scope": read})
	if csp := c.page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "http://localhost:*") {
		t.Fatalf("the policy does not admit the localhost redirect: %s", csp)
	}
	allowed := redirectValues(t, f.answer(c, "allow", "My laptop", read), used)
	code := allowed.Get("code")
	if code == "" {
		t.Fatalf("no code: %v", allowed)
	}
	// The code is bound to the redirect used at authorize: the registered form,
	// another port, the other loopback spellings and a missing one are refused.
	for _, redirect := range []string{localhostRedirect, "http://localhost:53124/callback", "http://127.0.0.1:53123/callback", "-"} {
		if status, body := f.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "redirect_uri": redirect}); status == http.StatusOK {
			t.Fatalf("the code was exchanged with redirect %q: %+v", redirect, body)
		}
	}
	// Those failures did not consume the code.
	if status, grant := f.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "redirect_uri": used}); status != http.StatusOK || grant.Scope != read {
		t.Fatalf("exchange with the redirect used = %d %+v", status, grant)
	}
}

func TestLocalhostIsRefusedAtAuthorizeUnlessTheEntryAllowsIt(t *testing.T) {
	allowing := newConsentFixtureFor(t, allowLocalhost)
	for _, redirect := range []string{
		"http://127.0.0.1:53123/callback", // the registered 127.0.0.1 form still works
	} {
		if got := allowing.authorizeAgent(map[string]string{"redirect_uri": redirect}); got.Code != http.StatusFound {
			t.Errorf("%q = %d %s", redirect, got.Code, got.Body.String())
		}
	}
	for _, redirect := range []string{
		"http://localhost:53123/other", "http://localhost:53123/callback?x=1", "http://localhost:53123/callback#f",
		"http://LOCALHOST:53123/callback", "http://localhost.:53123/callback", "http://localhost.example.com:53123/callback",
		"http://localhost@evil.example:53123/callback", "http://[::1]:53123/callback", "http://127.0.0.2:53123/callback",
		"http://2130706433:53123/callback", "http://0x7f000001:53123/callback", "http://[::ffff:127.0.0.1]:53123/callback",
	} {
		got := allowing.authorizeAgent(map[string]string{"redirect_uri": redirect})
		if got.Code != http.StatusBadRequest || got.Header().Get("Location") != "" ||
			!strings.Contains(got.Body.String(), "native_auth.redirect_not_registered") {
			t.Errorf("%q = %d %s", redirect, got.Code, got.Body.String())
		}
	}

	// The same registered URI with the flag off (a row that somebody wrote by
	// hand) is refused with the host code, and so is an app.
	plain := newConsentFixtureFor(t, func(client *domain.Client) {
		client.RedirectURIs = append(client.RedirectURIs, localhostRedirect)
	})
	got := plain.authorizeAgent(map[string]string{"redirect_uri": "http://localhost:53123/callback"})
	if got.Code != http.StatusBadRequest || got.Header().Get("Location") != "" ||
		!strings.Contains(got.Body.String(), "native_auth.redirect_host_refused") {
		t.Errorf("flag off = %d %s", got.Code, got.Body.String())
	}
	app := plain.do(http.MethodGet, authorizeQuery(map[string]string{"redirect_uri": "http://localhost:53123/callback"}), nil)
	if app.Code != http.StatusBadRequest || app.Header().Get("Location") != "" ||
		!strings.Contains(app.Body.String(), "native_auth.redirect_host_refused") {
		t.Errorf("an app = %d %s", app.Code, app.Body.String())
	}
}
