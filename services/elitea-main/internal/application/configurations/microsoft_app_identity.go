package configurations

import (
	"context"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/microsoftauth"
)

// A credential under a Default app (ADR-0057 decision 5) stores only the app's
// id. A run needs the app's public identity: the authority names the key the
// signed-in person's token is stored under, and the client id is part of the
// request to sign in. Both are public values; the secret stays in Main.

// MicrosoftAppUse names the app a credential references and the use of it.
type MicrosoftAppUse struct {
	AppID          string
	CredentialType string
	// TenantID is the credential's tenant_id (Dataverse only).
	TenantID  string
	ProjectID objectids.ProjectID
	// Scopes is what the credential selected.
	Scopes []string
}

// MicrosoftAppIdentity is the public identity of a usable app.
type MicrosoftAppIdentity struct {
	ClientID  string
	Authority string
	// Scopes is the credential's selection cut to the app's ceiling.
	Scopes []string
}

// MicrosoftAppSource reads the Default app registry. found is false for an app
// that cannot be used (it does not exist, it is not active, it does not serve
// the type or the project, its ceiling allows none of the scopes the credential
// selected); an error means the registry could not be read.
type MicrosoftAppSource interface {
	MicrosoftAppIdentity(ctx context.Context, use MicrosoftAppUse) (identity MicrosoftAppIdentity, found bool, err error)
}

// WithMicrosoftApps lends the resolver the Default app registry. Without one a
// credential under a Default app keeps only the app's id, and the worker
// leaves its toolkit out with a reason.
func (r *CurrentToolkitSettingsResolver) WithMicrosoftApps(source MicrosoftAppSource) *CurrentToolkitSettingsResolver {
	if r != nil {
		r.microsoftApps = source
	}
	return r
}

// identifyMicrosoftApp writes the public identity of the Default app into an
// expanded credential. The app decides the client and the authority, never a
// value the credential happens to hold: those are removed first, so an app that
// cannot be used never falls back to another client.
func (w *currentToolkitSettingsWalker) identifyMicrosoftApp(ctx context.Context, credential map[string]any) error {
	configurationType, _ := credential["configuration_type"].(string)
	descriptor, known := microsoftauth.For(configurationType)
	if !known || !descriptor.DefaultAppSupported() {
		return nil
	}
	appID, _ := credential[microsoftauth.FieldAppID].(string)
	if strings.TrimSpace(appID) == "" {
		return nil
	}
	delete(credential, "client_id")
	delete(credential, microsoftauth.FieldDiscoveryEndpoint)
	if w.resolver.microsoftApps == nil {
		return nil
	}
	selected, _, err := descriptor.Scopes(credential)
	if err != nil {
		return nil
	}
	tenant, _ := credential[microsoftauth.FieldTenantID].(string)
	identity, found, err := w.resolver.microsoftApps.MicrosoftAppIdentity(ctx, MicrosoftAppUse{
		AppID: appID, CredentialType: configurationType, TenantID: tenant,
		ProjectID: w.request.ProjectID, Scopes: selected,
	})
	if err != nil {
		if contextErr := currentToolkitSettingsContextError(ctx, err); contextErr != nil {
			return contextErr
		}
		return ErrCurrentToolkitSettingsDependency
	}
	if !found {
		return nil
	}
	credential["client_id"] = identity.ClientID
	credential[microsoftauth.FieldDiscoveryEndpoint] = identity.Authority
	credential[microsoftauth.FieldScopes] = stringsAsAny(identity.Scopes)
	return nil
}
