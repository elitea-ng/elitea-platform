package runtimecomposition

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/microsoftapps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// microsoftAppDescriber is the registry's secret-free read (microsoftapps.Resolver).
type microsoftAppDescriber interface {
	Describe(ctx context.Context, req microsoftapps.Request) (microsoftapps.Resolved, error)
}

type microsoftAppIdentitySource struct{ apps microsoftAppDescriber }

// newMicrosoftAppIdentitySource composes the Default app registry for runs. It
// is nil without the vault key ring, as the registry itself is: there is no
// app to use then.
func newMicrosoftAppIdentitySource(pool *pgxpool.Pool) (configurationapp.MicrosoftAppSource, error) {
	ring, err := v2secrets.RingFromEnv(os.LookupEnv)
	if err != nil || ring == nil {
		return nil, nil
	}
	audit, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		return nil, err
	}
	store, err := microsoftapps.NewStore(pool, ring, audit)
	if err != nil {
		return nil, err
	}
	return microsoftAppIdentitySource{apps: microsoftapps.NewResolver(store)}, nil
}

func (s microsoftAppIdentitySource) MicrosoftAppIdentity(
	ctx context.Context, use configurationapp.MicrosoftAppUse,
) (configurationapp.MicrosoftAppIdentity, bool, error) {
	app, err := s.apps.Describe(ctx, microsoftapps.Request{
		AppID: use.AppID, CredentialType: use.CredentialType, ProjectID: use.ProjectID, TenantID: use.TenantID,
	})
	var refusal *microsoftapps.ResolveError
	if errors.As(err, &refusal) {
		slog.WarnContext(ctx, "a run uses a Microsoft credential whose Default app cannot be used",
			"type", use.CredentialType, "code", refusal.Code, "project_id", use.ProjectID)
		return configurationapp.MicrosoftAppIdentity{}, false, nil
	}
	if err != nil {
		return configurationapp.MicrosoftAppIdentity{}, false, err
	}
	scopes, removed := app.EffectiveScopes(use.CredentialType, use.Scopes)
	if len(removed) > 0 {
		// The counts only: which permissions a person chose is not for a log.
		code := "scopes_cut"
		if len(scopes) == 0 {
			code = "scopes_all_cut"
		}
		slog.WarnContext(ctx, "a run uses a Microsoft credential whose Default app does not allow every permission it selected",
			"type", use.CredentialType, "code", code, "project_id", use.ProjectID,
			"removed", len(removed), "left", len(scopes))
		if len(scopes) == 0 {
			// A sign-in without one permission gives a token every tool is refused with.
			return configurationapp.MicrosoftAppIdentity{}, false, nil
		}
	}
	return configurationapp.MicrosoftAppIdentity{ClientID: app.ClientID, Authority: app.Authority, Scopes: scopes}, true, nil
}
