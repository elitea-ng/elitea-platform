package main

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
)

// OIDC from the environment counts as an enabled identity provider; no Form
// graph is no Form sign-in (ADR-0059 R2.15).
func TestSignInPlanesAtBoot(t *testing.T) {
	if got := signInPlanesAtBoot(nil, nil); got != (adminaccess.SignInPlanes{}) {
		t.Fatalf("no OIDC, no Form graph: %+v, want none", got)
	}
	got := signInPlanesAtBoot(&v2auth.OIDCConfig{IssuerURL: "https://issuer.example"}, nil)
	if !got.SingleSignOnFromEnvironment || got.FormSignIn {
		t.Fatalf("OIDC from the environment: %+v", got)
	}
}
