package runtimecomposition

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/microsoftapps"
)

type describeStub struct {
	app microsoftapps.Resolved
	err error
	req microsoftapps.Request
}

func (s *describeStub) Describe(_ context.Context, req microsoftapps.Request) (microsoftapps.Resolved, error) {
	s.req = req
	return s.app, s.err
}

func TestMicrosoftAppIdentityCutsTheScopesAndNamesARefusal(t *testing.T) {
	t.Parallel()
	use := configurationapp.MicrosoftAppUse{
		AppID: "app-1", CredentialType: "outlook", ProjectID: objectids.ProjectIDFromTestNumber(7),
		Scopes: []string{"Mail.Read", "Mail.Send"},
	}
	stub := &describeStub{app: microsoftapps.Resolved{
		ClientID: "client", Authority: "https://login.microsoftonline.com/common", Ceiling: []string{"Mail.Read"},
	}}
	got, found, err := microsoftAppIdentitySource{apps: stub}.MicrosoftAppIdentity(context.Background(), use)
	if err != nil || !found || got.ClientID != "client" || !reflect.DeepEqual(got.Scopes, []string{"Mail.Read"}) {
		t.Fatalf("identity = %#v, %v, %v", got, found, err)
	}
	if stub.req.AppID != "app-1" || stub.req.ProjectID != use.ProjectID || stub.req.CredentialType != "outlook" {
		t.Fatalf("request = %#v", stub.req)
	}
	refused := &describeStub{err: &microsoftapps.ResolveError{Code: microsoftapps.CodeAppDisabled, Message: "off"}}
	if _, found, err := (microsoftAppIdentitySource{apps: refused}).MicrosoftAppIdentity(context.Background(), use); found || err != nil {
		t.Fatalf("a refused app: found = %v, err = %v", found, err)
	}
	down := &describeStub{err: errors.New("down")}
	if _, _, err := (microsoftAppIdentitySource{apps: down}).MicrosoftAppIdentity(context.Background(), use); err == nil {
		t.Fatal("a registry that cannot be read is not an answer")
	}
}

// The ceiling left nothing: the person would sign in and every tool would answer 403.
func TestMicrosoftAppIdentityRefusesAnAppWhoseCeilingLeavesNoPermission(t *testing.T) {
	t.Parallel()
	for name, selected := range map[string][]string{"selected": {"Mail.Send"}, "type defaults": nil} {
		stub := &describeStub{app: microsoftapps.Resolved{
			ClientID: "client", Authority: "https://login.microsoftonline.com/common", Ceiling: []string{"Calendars.Read"},
		}}
		got, found, err := microsoftAppIdentitySource{apps: stub}.MicrosoftAppIdentity(context.Background(),
			configurationapp.MicrosoftAppUse{
				AppID: "app-1", CredentialType: "outlook", ProjectID: objectids.ProjectIDFromTestNumber(7), Scopes: selected,
			})
		if err != nil || found || got.ClientID != "" {
			t.Errorf("%s: identity = %#v, found = %v, err = %v", name, got, found, err)
		}
	}
}
