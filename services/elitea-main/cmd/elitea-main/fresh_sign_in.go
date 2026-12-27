package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
)

// freshSignInPlanes are the single sign-on handlers the fresh sign-in asks
// whether they can serve. They are set once, before Main serves, after the
// handlers exist; the primitive is built before them because the Form plane
// takes it too.
type freshSignInPlanes struct {
	oidc *v2auth.OIDCHandler
	saml *v2auth.SAMLHandler
}

// freshSignInAtBoot builds the fresh sign-in primitive of the administration
// MCP approval page (ADR-0064, issue 3835). Without a pool there is none: the
// routes then answer that the sign-in is not available.
//
// A method is offered only where Main itself runs that sign-in: the single
// sign-on plane that was mounted at boot with a provider that can serve now,
// or the Form plane while its routes are mounted. Nothing a proxy in front of
// Main says about a person is read as proof, so a deployment whose people sign
// in only through such a proxy is refused (freshauth.ErrNotOffered) rather than
// guessed at. A Form flow is refused while break_glass.refuse_form_admin
// applies.
func freshSignInAtBoot(pool *pgxpool.Pool, planes *freshSignInPlanes) (*freshauth.Service, error) {
	if pool == nil {
		return nil, nil
	}
	store, err := freshauth.NewPostgresStore(pool)
	if err != nil {
		return nil, fmt.Errorf("compose the fresh sign-in store: %w", err)
	}
	service, err := freshauth.New(store,
		freshauth.WithOffered(func(ctx context.Context, method freshauth.Method) bool {
			signIn := adminaccess.CurrentSignInPlanes()
			switch method {
			case freshauth.MethodOIDC:
				return signIn.SingleSignOnMounted && planes.oidc.FreshOffered(ctx)
			case freshauth.MethodSAML:
				return signIn.SingleSignOnMounted && planes.saml.FreshOffered(ctx)
			case freshauth.MethodForm:
				return signIn.FormSignInServed()
			default:
				return false
			}
		}),
		freshauth.WithFormRefusal(func(ctx context.Context) (bool, error) {
			return adminaccess.FormAdministrationRefused(ctx, pool)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("compose the fresh sign-in primitive: %w", err)
	}
	return service, nil
}
