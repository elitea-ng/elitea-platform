package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/identityproviders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authstatetest"
)

// storedProviders answers one canned result per kind.
type storedProviders map[identityproviders.Kind]struct {
	provider identityproviders.Provider
	err      error
}

func (s storedProviders) Enabled(_ context.Context, kind identityproviders.Kind) (identityproviders.Provider, error) {
	entry, ok := s[kind]
	if !ok {
		return identityproviders.Provider{}, identityproviders.ErrNotFound
	}
	return entry.provider, entry.err
}

// noDial fails the test on any outbound request.
type noDial struct{ t *testing.T }

func (n noDial) RoundTrip(request *http.Request) (*http.Response, error) {
	n.t.Errorf("the boot made an outbound call to %s", request.URL)
	return nil, errors.New("no outbound call")
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// sealedTestRouter composes the router the way main.go does, with the
// sealed page and the given controls, over a pool that is never reached.
func sealedTestRouter(t *testing.T, controls func(api.ElevationStartControls) api.ElevationStartControls) http.Handler {
	t.Helper()
	pool := authstatetest.ClosedPool(t)
	env := map[string]string{sealedSourceCIDRsEnv: "", trustedProxyCIDRsEnv: ""}
	sealed, err := sealedSignInComposition(func(key string) string { return env[key] }, pool, true,
		strings.Repeat("s", 32), nil, quietLogger())
	if err != nil || sealed == nil {
		t.Fatalf("sealedSignInComposition = %v, %v", sealed, err)
	}
	store, err := browsersession.NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	return api.NewRouter(api.RouterConfig{
		Pool:           pool,
		ElevationStart: controls(elevationStartControls(store)),
		SealedSignIn:   sealed,
	})
}

// Main starts with a stored identity provider whose metadata URL is
// unreachable, and with one whose row does not decode; the sealed page then
// answers 200 (ADR-0059 R2.7b).
func TestBootSurvivesABrokenStoredIdentityProviderAndServesTheSealedPage(t *testing.T) {
	previous := http.DefaultTransport
	http.DefaultTransport = noDial{t: t}
	t.Cleanup(func() { http.DefaultTransport = previous })

	unreachable := identityproviders.Provider{
		Key: "corp", Kind: identityproviders.KindOIDC, Enabled: true,
		OIDC: &identityproviders.OIDCDocument{Issuer: "https://idp.unreachable.invalid", ClientID: "elitea"},
	}
	broken := errors.Join(identityproviders.ErrUnreadableDefinition, errors.New("invalid character"))
	saml, oidc, err := storedIdentityProvidersAtBoot(context.Background(), storedProviders{
		identityproviders.KindOIDC: {provider: unreachable},
		identityproviders.KindSAML: {err: broken},
	}, quietLogger())
	if err != nil {
		t.Fatalf("the boot stopped on a stored provider: %v", err)
	}
	if !saml || !oidc {
		t.Fatalf("saml=%v oidc=%v, want both present (the broken one degraded)", saml, oidc)
	}

	router := sealedTestRouter(t, func(c api.ElevationStartControls) api.ElevationStartControls { return c })
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, browserauth.SealedSignInPath, nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Break-glass sign-in") {
		t.Fatalf("GET %s = %d, want the page", browserauth.SealedSignInPath, response.Code)
	}
}

func TestBootStopsOnAnUnreadableProviderTable(t *testing.T) {
	_, _, err := storedIdentityProvidersAtBoot(context.Background(), storedProviders{
		identityproviders.KindSAML: {err: errors.New("connection refused")},
	}, quietLogger())
	if err == nil {
		t.Fatal("a table that cannot be read must stop the boot")
	}
}

// The wiring test of the routes that start an elevation (ADR-0059 R2.2c,
// R2.7b): the production composition of the controls is complete, and the
// sealed page is not mounted when any one of them is missing.
func TestSealedSignInIsMountedOnlyWithEveryElevationControl(t *testing.T) {
	store, err := browsersession.NewPostgresStore(authstatetest.ClosedPool(t))
	if err != nil {
		t.Fatal(err)
	}
	if missing := elevationStartControls(store).Missing(); len(missing) != 0 {
		t.Fatalf("the production composition misses %v", missing)
	}
	for name, drop := range map[string]func(api.ElevationStartControls) api.ElevationStartControls{
		"events":  func(c api.ElevationStartControls) api.ElevationStartControls { c.Events = nil; return c },
		"notices": func(c api.ElevationStartControls) api.ElevationStartControls { c.Notices = nil; return c },
		"session ends": func(c api.ElevationStartControls) api.ElevationStartControls {
			c.SessionEnds = nil
			return c
		},
		"provisional grants": func(c api.ElevationStartControls) api.ElevationStartControls {
			c.ProvisionalGrants = nil
			return c
		},
	} {
		router := sealedTestRouter(t, drop)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, browserauth.SealedSignInPath, nil))
		if response.Code == http.StatusOK {
			t.Fatalf("without %s the sealed page answered 200; it must not be mounted", name)
		}
	}
}

func TestSealedSignInCompositionRefusesABadRangeAndNeedsSessions(t *testing.T) {
	pool := authstatetest.ClosedPool(t)
	bad := map[string]string{sealedSourceCIDRsEnv: "10.0.0.0/8,not-a-cidr"}
	if _, err := sealedSignInComposition(func(key string) string { return bad[key] }, pool, true,
		strings.Repeat("s", 32), nil, quietLogger()); err == nil {
		t.Fatal("a bad range must stop the boot")
	}
	none := func(string) string { return "" }
	if sealed, err := sealedSignInComposition(none, pool, false, strings.Repeat("s", 32), nil, quietLogger()); err != nil || sealed != nil {
		t.Fatalf("without server-side sessions: %v, %v; want no page", sealed, err)
	}
}

func TestSealedSourceRangeConfigured(t *testing.T) {
	if sealedSourceRangeConfigured(func(string) string { return "" }) {
		t.Fatal("no range reads as configured")
	}
	if !sealedSourceRangeConfigured(func(key string) string {
		if key == sealedSourceCIDRsEnv {
			return "203.0.113.0/24"
		}
		return ""
	}) {
		t.Fatal("a range reads as not configured")
	}
}
