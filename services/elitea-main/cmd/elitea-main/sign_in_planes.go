package main

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/authcomposition"
)

// signInPlanesAtBoot is the sign-in configuration Main started with, as the
// rules of a Form sign-in beside single sign-on read it (ADR-0059 R2.15):
// OIDC from the environment, whether the single sign-on plane was mounted
// (it then owns /auth and the Form sign-in routes are not mounted), and
// whether Form sign-in is enabled. An identity provider authored in the
// database is read per request, not here.
func signInPlanesAtBoot(oidcFromEnvironment *v2auth.OIDCConfig, singleSignOnMounted bool,
	form *authcomposition.FormGraph,
) adminaccess.SignInPlanes {
	return adminaccess.SignInPlanes{
		SingleSignOnFromEnvironment: oidcFromEnvironment != nil,
		SingleSignOnMounted:         singleSignOnMounted,
		FormSignIn:                  form.FormSignInEnabled(),
	}
}
