package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
	"github.com/stretchr/testify/require"
)

// hostsVault is a project vault whose secrets may carry a list of allowed
// hosts, as a centrysecrets.Vault does.
type hostsVault struct {
	fakeSecretVault
	hosts map[string][]string
}

func (v *hostsVault) LookupBound(name string) (centrysecrets.Secret, error) {
	secret, err := v.fakeSecretVault.Lookup(name)
	if err != nil {
		return secret, err
	}
	secret.AllowedHosts = v.hosts[name]
	return secret, nil
}

func (v *hostsVault) Lookup(name string) (centrysecrets.Secret, error) {
	secret, err := v.LookupBound(name)
	if err == nil && len(secret.AllowedHosts) > 0 {
		return centrysecrets.Secret{}, &centrysecrets.BoundError{Name: name}
	}
	return secret, err
}

func hostsUnsecreter(t *testing.T, requirement HostsRequirement) *CurrentVaultUnsecreter {
	t.Helper()
	project := objectids.ProjectIDFromTestNumber(7)
	loader := &fakeSecretVaultLoader{
		projects: map[objectids.ProjectID]SecretVault{project: &hostsVault{
			fakeSecretVault: fakeSecretVault{regular: map[string]string{
				"token":    "bound-value",
				"plain":    "plain-value",
				"hostname": "https://other.example.net",
				"pinned":   "pinned-value",
				"hdr":      "hdr-value",
				"cs_token": "cs-token-value",
				"cs_mcp":   "cs-mcp-value",
			}},
			hosts: map[string][]string{
				"token":    {"jira.example.com", "*.atlassian.net", "api.atlassian.com", "api.media.atlassian.com"},
				"hostname": {"jira.example.com"},
				"pinned":   {"jira.example.com:8443"},
				"hdr":      {"mcp.example.com"},
				"cs_token": {"auth.example.org"},
				"cs_mcp":   {"mcp.example.com"},
			},
		}},
		projectLoads: map[objectids.ProjectID]int{},
	}
	unsecreter, err := NewCurrentVaultUnsecreter(loader)
	require.NoError(t, err)
	return unsecreter.WithHostsRequirement(requirement)
}

func unsecret(ctx context.Context, t *testing.T, u *CurrentVaultUnsecreter, doc map[string]any) (map[string]any, error) {
	t.Helper()
	return u.Unsecret(ctx, objectids.ProjectIDFromTestNumber(7), doc)
}

func requireRefusal(t *testing.T, err error, kind secrethosts.Kind) {
	t.Helper()
	require.Equal(t, kind, refusalOf(t, err, kind).Kind)
}

func refusalOf(t *testing.T, err error, kind secrethosts.Kind) *secrethosts.Refusal {
	t.Helper()
	var refusal *secrethosts.Refusal
	require.True(t, errors.As(err, &refusal), "want a refusal, got %v", err)
	require.Equal(t, kind, refusal.Kind)
	return refusal
}

// Fails without the change: a bound secret was resolved for any destination.
func TestBoundSecretResolvesOnlyForAListedDestination(t *testing.T) {
	u := hostsUnsecreter(t, nil)
	listed := map[string]any{"base_url": "https://jira.example.com/", "api_key": "{{secret.token}}"}
	got, err := unsecret(secrethosts.WithType(context.Background(), "jira"), t, u, listed)
	require.NoError(t, err)
	require.Equal(t, "bound-value", got["api_key"])

	wildcard := map[string]any{"base_url": "https://team.atlassian.net", "api_key": "{{secret.token}}"}
	_, err = unsecret(secrethosts.WithType(context.Background(), "jira"), t, u, wildcard)
	require.NoError(t, err)

	other := map[string]any{"base_url": "https://evil.example.org", "api_key": "{{secret.token}}"}
	_, err = unsecret(secrethosts.WithType(context.Background(), "jira"), t, u, other)
	refusal := refusalOf(t, err, secrethosts.KindNotListed)
	require.Equal(t, "token", refusal.Secret)
	require.Equal(t, "evil.example.org", refusal.Host)
}

// Fails without the change: a port that is not on the list was ignored. An
// entry without a port allows any port; an entry with a port allows that port only.
func TestBoundSecretChecksThePort(t *testing.T) {
	u := hostsUnsecreter(t, nil)
	ctx := secrethosts.WithType(context.Background(), "jira")
	anyPort := map[string]any{"base_url": "https://jira.example.com:8443", "api_key": "{{secret.token}}"}
	_, err := unsecret(ctx, t, u, anyPort)
	require.NoError(t, err)

	pinned := func(url string) error {
		_, err := unsecret(ctx, t, u, map[string]any{"base_url": url, "api_key": "{{secret.pinned}}"})
		return err
	}
	require.NoError(t, pinned("https://jira.example.com:8443"))
	requireRefusal(t, pinned("https://jira.example.com:9443"), secrethosts.KindNotListed)
	requireRefusal(t, pinned("https://jira.example.com"), secrethosts.KindNotListed)
}

// Fails without the change: a second URL field of the document was not read.
func TestBoundSecretNeedsEveryUrlOfTheDocumentOnTheList(t *testing.T) {
	u := hostsUnsecreter(t, nil)
	doc := map[string]any{
		"base_url": "https://jira.example.com", "token_url": "https://auth.example.org/token",
		"api_key": "{{secret.token}}",
	}
	_, err := unsecret(secrethosts.WithType(context.Background(), "jira"), t, u, doc)
	requireRefusal(t, err, secrethosts.KindNotListed)
}

// Fails without the change: an address that comes from another secret was
// checked before the expansion, as the text "{{secret.hostname}}".
func TestBoundSecretChecksTheAddressAfterExpansion(t *testing.T) {
	u := hostsUnsecreter(t, nil)
	doc := map[string]any{"base_url": "{{secret.hostname}}", "api_key": "{{secret.token}}"}
	_, err := unsecret(secrethosts.WithType(context.Background(), "jira"), t, u, doc)
	requireRefusal(t, err, secrethosts.KindNotListed)
}

// An address can be the value of a secret. The refusal then names the secret
// that was refused and not the address.
func TestRefusalDoesNotNameAnAddressThatComesFromASecret(t *testing.T) {
	u := hostsUnsecreter(t, nil)
	for name, tc := range map[string]struct{ address, refused string }{
		// The address secret has a list of its own, and it is checked first.
		"whole address":        {"{{secret.hostname}}", "hostname"},
		"value without scheme": {"{{secret.plain}}", "token"},
		"part of an address":   {"https://{{secret.plain}}.example.org/api", "token"},
	} {
		doc := map[string]any{"base_url": tc.address, "api_key": "{{secret.token}}"}
		_, err := unsecret(secrethosts.WithType(context.Background(), "jira"), t, u, doc)
		refusal := refusalOf(t, err, secrethosts.KindNotListed)
		require.Equal(t, tc.refused, refusal.Secret, name)
		require.Empty(t, refusal.Host, name)
		require.NotContains(t, err.Error(), "plain-value", name)
		require.NotContains(t, err.Error(), "other.example.net", name)
	}

	// The headers are resolved after the address was expanded.
	stored := map[string]any{"url": "{{secret.plain}}"}
	expanded := map[string]any{"url": "plain-value"}
	headers := map[string]any{"Authorization": "Bearer {{secret.hdr}}"}
	_, err := unsecret(secrethosts.ForExpandedSettings(context.Background(), "mcp", stored, expanded), t, u, headers)
	require.Empty(t, refusalOf(t, err, secrethosts.KindNotListed).Host)

	open := map[string]any{"url": "https://evil.example.org/mcp"}
	_, err = unsecret(secrethosts.ForExpandedSettings(context.Background(), "mcp", open, open), t, u, headers)
	require.Equal(t, "evil.example.org", refusalOf(t, err, secrethosts.KindNotListed).Host)
}

// Fails without the change: an unknown or undeclared type got a bound secret.
func TestBoundSecretIsRefusedWhereNoDestinationIsNamed(t *testing.T) {
	u := hostsUnsecreter(t, nil)
	doc := map[string]any{"api_key": "{{secret.token}}"}
	for name, ctx := range map[string]context.Context{
		"no scope":     context.Background(),
		"unknown type": secrethosts.WithType(context.Background(), "no_such_toolkit"),
		"none type":    secrethosts.WithType(context.Background(), "docx"),
		"no url":       secrethosts.WithType(context.Background(), "jira"),
	} {
		_, err := unsecret(ctx, t, u, doc)
		require.Error(t, err, name)
		requireRefusal(t, err, secrethosts.KindNoDestination)
	}
}

// An unbound secret behaves as before, with or without a type.
func TestUnboundSecretIsUnchanged(t *testing.T) {
	u := hostsUnsecreter(t, nil)
	got, err := unsecret(context.Background(), t, u, map[string]any{"k": "{{secret.plain}}"})
	require.NoError(t, err)
	require.Equal(t, "plain-value", got["k"])
}

// The scope of the enclosing toolkit reaches a nested document.
func TestBoundSecretUsesTheDestinationsOfTheEnclosingToolkit(t *testing.T) {
	u := hostsUnsecreter(t, nil)
	ctx := secrethosts.ForSettings(context.Background(), "jira", map[string]any{"base_url": "https://jira.example.com"})
	got, err := unsecret(ctx, t, u, map[string]any{"api_key": "{{secret.token}}"})
	require.NoError(t, err)
	require.Equal(t, "bound-value", got["api_key"])
	ctx = secrethosts.ForSettings(context.Background(), "jira", map[string]any{"base_url": "https://evil.example.org"})
	_, err = unsecret(ctx, t, u, map[string]any{"api_key": "{{secret.token}}"})
	requireRefusal(t, err, secrethosts.KindNotListed)
}

// Fails without the change: the administrator setting did not exist.
func TestRequirementRefusesAnUnlistedProjectSecret(t *testing.T) {
	on := func(context.Context) (bool, error) { return true, nil }
	u := hostsUnsecreter(t, on)
	_, err := unsecret(context.Background(), t, u, map[string]any{"k": "{{secret.plain}}"})
	refusal := refusalOf(t, err, secrethosts.KindListRequired)
	require.Equal(t, "plain", refusal.Secret)

	off := func(context.Context) (bool, error) { return false, nil }
	got, err := unsecret(context.Background(), t, hostsUnsecreter(t, off), map[string]any{"k": "{{secret.plain}}"})
	require.NoError(t, err)
	require.Equal(t, "plain-value", got["k"])
}

// Fails without the change: a failed read of the setting meant "not required".
func TestUnreadableRequirementRefuses(t *testing.T) {
	broken := func(context.Context) (bool, error) { return false, errors.New("database down") }
	_, err := unsecret(context.Background(), t, hostsUnsecreter(t, broken), map[string]any{"k": "{{secret.plain}}"})
	requireRefusal(t, err, secrethosts.KindUnreadable)
}

// A vault without LookupBound cannot serve a bound secret: it is refused.
func TestVaultWithoutBoundLookupRefusesABoundSecret(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(7)
	inner := &hostsVault{
		fakeSecretVault: fakeSecretVault{regular: map[string]string{"token": "v"}},
		hosts:           map[string][]string{"token": {"jira.example.com"}},
	}
	loader := &fakeSecretVaultLoader{projects: map[objectids.ProjectID]SecretVault{project: onlyLookup{inner}}}
	u, err := NewCurrentVaultUnsecreter(loader)
	require.NoError(t, err)
	_, err = u.Unsecret(secrethosts.WithType(context.Background(), "jira"), project,
		map[string]any{"base_url": "https://jira.example.com", "k": "{{secret.token}}"})
	require.Error(t, err)
}

// onlyLookup hides LookupBound of the vault it wraps.
type onlyLookup struct{ inner *hostsVault }

func (o onlyLookup) Lookup(name string) (centrysecrets.Secret, error) { return o.inner.Lookup(name) }
func (o onlyLookup) LookupRegular(name string) (centrysecrets.Secret, error) {
	return o.inner.LookupRegular(name)
}
func (o onlyLookup) LookupProjectID(name string) (centrysecrets.Secret, error) {
	return o.inner.LookupProjectID(name)
}
func (o onlyLookup) LookupRegularProjectID(name string) (centrysecrets.Secret, error) {
	return o.inner.LookupRegularProjectID(name)
}
func (o onlyLookup) LookupRegularInteger(name string) (centrysecrets.Secret, error) {
	return o.inner.LookupRegularInteger(name)
}

// Issue 4105: the OAuth token endpoint is the destination of the client secret
// alone. A header secret limited to the MCP host and a client secret limited to
// the token host sign in together; a client secret limited to the MCP host is
// refused for a token endpoint elsewhere, and the message names the secret and
// the token host. Fails without the change: the endpoint was required of every
// secret of the toolkit.
func TestTokenEndpointIsTheDestinationOfTheClientSecretOnly(t *testing.T) {
	u := hostsUnsecreter(t, nil)
	ctx := secrethosts.WithFieldDestinations(secrethosts.WithType(context.Background(), "mcp"), "client_secret", "https://auth.example.org/token")
	doc := func(clientSecret string) map[string]any {
		return map[string]any{
			"url":           "https://mcp.example.com/mcp",
			"headers":       map[string]any{"Authorization": "Bearer {{secret.hdr}}"},
			"client_secret": "{{secret." + clientSecret + "}}",
		}
	}
	got, err := unsecret(ctx, t, u, doc("cs_token"))
	require.NoError(t, err)
	require.Equal(t, "cs-token-value", got["client_secret"])
	require.Equal(t, "Bearer hdr-value", got["headers"].(map[string]any)["Authorization"])

	_, err = unsecret(ctx, t, u, doc("cs_mcp"))
	refusal := refusalOf(t, err, secrethosts.KindNotListed)
	require.Equal(t, "cs_mcp", refusal.Secret)
	require.Equal(t, "auth.example.org", refusal.Host)

	// A secret used in the client secret field and in a header needs both.
	both := doc("cs_token")
	both["headers"] = map[string]any{"Authorization": "Bearer {{secret.cs_token}}"}
	_, err = unsecret(ctx, t, u, both)
	refusal = refusalOf(t, err, secrethosts.KindNotListed)
	require.Equal(t, "cs_token", refusal.Secret)
	require.Equal(t, "mcp.example.com", refusal.Host)
}
