package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/identityproviders"
)

// storedIdentityProvidersAtBoot answers whether an enabled SAML and an enabled
// OIDC provider are stored in the database (elitea_auth.identity_providers),
// which decides whether the single sign-on plane is mounted.
//
// Nothing here calls a provider: a stored provider's metadata is fetched per
// request, so an unreachable metadata URL never reaches the boot.
//
// The outcomes:
//   - the table is absent (an unapplied migration): no stored provider, with
//     a warning, as before;
//   - a row that is read but does not decode
//     (identityproviders.ErrUnreadableDefinition): the provider counts as
//     PRESENT and DEGRADED, logged as an error. The plane is mounted, its
//     sign-in answers 503 until the row is repaired (which needs no restart),
//     and Main keeps serving the sealed break-glass sign-in, which is the way
//     in to repair it (ADR-0059 decision 5, "Main does not start"; story
//     R2.7b). Before this a broken row stopped the boot;
//   - any other read failure stops the boot: a deployment that cannot read the
//     table must not start silently unfederated.
func storedIdentityProvidersAtBoot(ctx context.Context, providers v2auth.IdentityProviderSource,
	logger *slog.Logger,
) (saml, oidc bool, err error) {
	saml, err = storedProviderAtBoot(ctx, providers, identityproviders.KindSAML, v2auth.HasEnabledSAMLProvider, logger)
	if err != nil {
		return false, false, err
	}
	oidc, err = storedProviderAtBoot(ctx, providers, identityproviders.KindOIDC, v2auth.HasEnabledOIDCProvider, logger)
	if err != nil {
		return false, false, err
	}
	return saml, oidc, nil
}

func storedProviderAtBoot(ctx context.Context, providers v2auth.IdentityProviderSource, kind identityproviders.Kind,
	enabled func(context.Context, v2auth.IdentityProviderSource) (bool, error), logger *slog.Logger,
) (bool, error) {
	present, err := enabled(ctx, providers)
	switch {
	case err == nil:
		return present, nil
	case identityproviders.IsSchemaMissing(err):
		// Failing the boot here would turn a schema-ordering hiccup (a pod
		// that starts before the migration job finishes) into a total outage
		// on deployments that may never federate a login.
		logger.Warn("identity provider table is absent; starting without single sign-on", "err", err)
		return false, nil
	case errors.Is(err, identityproviders.ErrUnreadableDefinition):
		logger.Error("the stored identity provider is unreadable; its sign-in is degraded until the row is repaired, "+
			"and the sealed break-glass sign-in stays available", "kind", string(kind), "err", err)
		return true, nil
	default:
		return false, fmt.Errorf("read the enabled identity provider: %w", err)
	}
}
