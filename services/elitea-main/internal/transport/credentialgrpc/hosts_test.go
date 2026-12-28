package credentialgrpc

import (
	"context"
	"errors"
	"testing"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	rowBound  = "77777777-7777-4777-8777-777777777777"
	rowCustom = "88888888-8888-4888-8888-888888888888"
)

// boundVault serves a secret with a list of allowed hosts the way a
// centrysecrets.Vault does: Lookup refuses it, LookupBound serves it.
type boundVault struct {
	fakeVault
	hosts map[string][]string
}

func (v boundVault) Lookup(name string) (centrysecrets.Secret, error) {
	if len(v.hosts[name]) > 0 {
		return centrysecrets.Secret{}, &centrysecrets.BoundError{Name: name}
	}
	return v.fakeVault.Lookup(name)
}

func (v boundVault) LookupBound(name string) (centrysecrets.Secret, error) {
	secret, err := v.fakeVault.Lookup(name)
	secret.AllowedHosts = v.hosts[name]
	return secret, err
}

type boundVaults struct {
	spyVaults
	vault boundVault
}

func (b *boundVaults) LoadProjectVault(_ context.Context, _ objectids.ProjectID) (storage.SecretVault, error) {
	return b.vault, nil
}

func boundFixture(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t)
	f.rows.rows[rowKey{callerProject, rowBound}] = CredentialRow{
		ConfigurationID: rowBound, Title: "bound", Type: "open_ai",
		Data: []byte(`{"api_key":"{{secret.bound_key}}"}`),
	}
	f.rows.rows[rowKey{callerProject, rowCustom}] = CredentialRow{
		ConfigurationID: rowCustom, Title: "custom", Type: "open_ai",
		Data: []byte(`{"api_key":"{{secret.bound_key}}","api_base":"https://llm.internal.example.org/v1"}`),
	}
	f.server.vaults = &boundVaults{vault: boundVault{
		fakeVault: fakeVault{"bound_key": "sk-bound", "own_key": "sk-own", "own_aws": "aws-own"},
		hosts:     map[string][]string{"bound_key": {"api.openai.com"}},
	}}
	return f
}

// Fails without the change: the resolver handed a bound secret to any row.
func TestABoundSecretResolvesOnlyForARowThatSendsItToAListedHost(t *testing.T) {
	f := boundFixture(t)
	got := f.resolve(t, ref(callerProject, rowBound), ref(callerProject, rowCustom))
	if got[0].GetRefusal() != refusalNone || got[0].GetMaterial()[FieldAPIKey] != "sk-bound" {
		t.Fatalf("a row that sends the key to the listed host = %v", got[0])
	}
	if got[1].GetRefusal() != refusalNotPermitted || len(got[1].GetMaterial()) != 0 {
		t.Fatalf("a row that sends the key to another host = %v, want not_permitted and no material", got[1])
	}
}

// Fails without the change: a row of a type with no declared destination got the value.
func TestABoundSecretIsRefusedForARowOfAnUnknownType(t *testing.T) {
	f := boundFixture(t)
	f.rows.rows[rowKey{callerProject, rowBound}] = CredentialRow{
		ConfigurationID: rowBound, Title: "bound", Type: "no_such_provider",
		Data: []byte(`{"api_key":"{{secret.bound_key}}"}`),
	}
	got := f.resolve(t, ref(callerProject, rowBound))
	if got[0].GetRefusal() != refusalNotPermitted || len(got[0].GetMaterial()) != 0 {
		t.Fatalf("an unknown type = %v", got[0])
	}
}

// An unbound secret behaves as before.
func TestAnUnboundSecretIsUnchanged(t *testing.T) {
	f := boundFixture(t)
	got := f.resolve(t, ref(callerProject, rowOwn))
	if got[0].GetRefusal() != refusalNone || got[0].GetMaterial()[FieldAPIKey] != "sk-own" {
		t.Fatalf("own row = %v", got[0])
	}
}

// The guardrail path names no destination: a bound secret is refused there.
func TestAGuardrailSecretThatIsBoundIsRefused(t *testing.T) {
	f := boundFixture(t)
	f.server.vaults = &boundVaults{vault: boundVault{
		fakeVault: fakeVault{"guard_token": "guard-plain"},
		hosts:     map[string][]string{"guard_token": {"guard.example"}},
	}}
	request := &gatewayv1.ResolveGuardrailSecretRequest{Grant: "good-grant", GrantScope: "good-scope", GuardrailId: guardrailID, Detector: "moderator", Field: "auth_secret"}
	response, err := f.server.ResolveGuardrailSecret(gatewayContext(t), request)
	if err != nil || response.GetRefusal() != refusalNotPermitted || response.GetSecret() != "" {
		t.Fatalf("response = %v, %v", response, err)
	}
}

// Issue 4105: with the administrator setting on, the resolver refuses a secret
// that has no list of allowed hosts, for a row and for a guardrail, and a
// listed secret still works. Fails without the change: the value was returned.
func TestTheSettingRefusesAnUnlistedSecretAtTheGateway(t *testing.T) {
	f := boundFixture(t)
	f.server.requireHosts = func(context.Context) (bool, error) { return true, nil }
	got := f.resolve(t, ref(callerProject, rowOwn), ref(callerProject, rowBound))
	if got[0].GetRefusal() != refusalNotPermitted || len(got[0].GetMaterial()) != 0 {
		t.Fatalf("an unlisted secret = %v", got[0])
	}
	if got[1].GetRefusal() != refusalNone || got[1].GetMaterial()[FieldAPIKey] != "sk-bound" {
		t.Fatalf("a listed secret = %v", got[1])
	}
	f.server.requireHosts = func(context.Context) (bool, error) { return false, errors.New("down") }
	if got := f.resolve(t, ref(callerProject, rowOwn)); got[0].GetRefusal() != refusalNotPermitted {
		t.Fatalf("an unreadable setting = %v", got[0])
	}
}
