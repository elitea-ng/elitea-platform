package configurations

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type microsoftAppSourceStub struct {
	identity MicrosoftAppIdentity
	found    bool
	err      error
	uses     []MicrosoftAppUse
}

func (s *microsoftAppSourceStub) MicrosoftAppIdentity(_ context.Context, use MicrosoftAppUse) (MicrosoftAppIdentity, bool, error) {
	s.uses = append(s.uses, use)
	return s.identity, s.found, s.err
}

func resolveMicrosoftCredential(t *testing.T, source MicrosoftAppSource, credential map[string]any) (map[string]any, error) {
	t.Helper()
	schemas := &currentToolkitSchemaCatalogStub{schemas: map[string]CurrentToolkitSchema{
		"root": {Properties: map[string]any{"credential": map[string]any{"configuration_types": []any{"outlook"}}}},
	}}
	configurations := &currentConfigurationExpanderStub{fn: func(CurrentExpansionRequest) (map[string]any, error) {
		return credential, nil
	}}
	resolver := newCurrentToolkitSettingsResolverForTest(
		t, schemas, &currentNestedToolkitReaderStub{}, configurations,
		&currentModelVisibilityStub{}, &currentToolkitUnsecreterStub{},
	).WithMicrosoftApps(source)
	result, err := resolver.Resolve(context.Background(), CurrentToolkitSettingsRequest{
		ToolkitType: "root",
		Settings:    map[string]any{"credential": map[string]any{"elitea_title": "t", "private": false}},
		ProjectID:   objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(42),
		Mode: CurrentToolkitSettingsReferenceMode,
	})
	if err != nil {
		return nil, err
	}
	return result["credential"].(map[string]any), nil
}

func TestADefaultAppCredentialReachesTheWorkerWithTheAppsPublicIdentity(t *testing.T) {
	t.Parallel()
	source := &microsoftAppSourceStub{found: true, identity: MicrosoftAppIdentity{
		ClientID: "app-client", Authority: "https://login.microsoftonline.com/organizations", Scopes: []string{"Mail.Read"},
	}}
	got, err := resolveMicrosoftCredential(t, source, map[string]any{
		"configuration_type": "outlook", "oauth_app_id": "app-1", "scopes": []any{"Mail.Read", "Mail.Send"},
		// A stale Custom app identity must not win over the app.
		"client_id": "old-client", "oauth_discovery_endpoint": "https://login.microsoftonline.com/old",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["client_id"] != "app-client" || got["oauth_discovery_endpoint"] != "https://login.microsoftonline.com/organizations" ||
		!reflect.DeepEqual(got["scopes"], []any{"Mail.Read"}) {
		t.Fatalf("credential = %#v", got)
	}
	want := MicrosoftAppUse{
		AppID: "app-1", CredentialType: "outlook", ProjectID: objectids.ProjectIDFromTestNumber(7),
		Scopes: []string{"Mail.Read", "Mail.Send"},
	}
	if len(source.uses) != 1 || !reflect.DeepEqual(source.uses[0], want) {
		t.Fatalf("uses = %#v", source.uses)
	}
}

func TestADefaultAppThatCannotBeUsedNamesNoClient(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]MicrosoftAppSource{"refused": &microsoftAppSourceStub{}, "no registry": nil} {
		got, err := resolveMicrosoftCredential(t, source, map[string]any{
			"configuration_type": "outlook", "oauth_app_id": "app-1", "client_id": "old-client",
			"oauth_discovery_endpoint": "https://login.microsoftonline.com/old",
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, field := range []string{"client_id", "oauth_discovery_endpoint"} {
			if _, present := got[field]; present {
				t.Errorf("%s: the run falls back to the credential's own %s", name, field)
			}
		}
	}
}

func TestAnUnreadableAppRegistryIsADependencyFailure(t *testing.T) {
	t.Parallel()
	_, err := resolveMicrosoftCredential(t, &microsoftAppSourceStub{err: errors.New("down")}, map[string]any{
		"configuration_type": "outlook", "oauth_app_id": "app-1",
	})
	if !errors.Is(err, ErrCurrentToolkitSettingsDependency) {
		t.Fatalf("err = %v", err)
	}
}

func TestACustomAppCredentialIsNotLookedUp(t *testing.T) {
	t.Parallel()
	source := &microsoftAppSourceStub{found: true}
	got, err := resolveMicrosoftCredential(t, source, map[string]any{
		"configuration_type": "outlook", "client_id": "own-client", "oauth_app_id": nil,
	})
	if err != nil || got["client_id"] != "own-client" || len(source.uses) != 0 {
		t.Fatalf("credential = %#v, uses = %#v, err = %v", got, source.uses, err)
	}
}
