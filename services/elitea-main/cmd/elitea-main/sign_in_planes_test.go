package main

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
)

// OIDC from the environment and the mounted single sign-on plane are
// recorded as they are; no Form graph is no Form sign-in (ADR-0059 R2.15).
func TestSignInPlanesAtBoot(t *testing.T) {
	if got := signInPlanesAtBoot(nil, false, nil); got != (adminaccess.SignInPlanes{}) {
		t.Fatalf("no OIDC, no plane, no Form graph: %+v, want none", got)
	}
	got := signInPlanesAtBoot(&v2auth.OIDCConfig{IssuerURL: "https://issuer.example"}, true, nil)
	if !got.SingleSignOnFromEnvironment || !got.SingleSignOnMounted || got.FormSignIn {
		t.Fatalf("OIDC from the environment, plane mounted: %+v", got)
	}
	// A stored provider mounts the plane with no OIDC in the environment.
	if got := signInPlanesAtBoot(nil, true, nil); got.SingleSignOnFromEnvironment || !got.SingleSignOnMounted {
		t.Fatalf("a stored provider at boot: %+v", got)
	}
}
