package credentialbroker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialadapters"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ADR-0045 Amendment 1, A1.6 (#4127): the governed adapters of a wait for CI.
// The real governed decider and the real registry stand over the fakes.

const (
	ghRepository = "acme/service"
	ghAPI        = "https://api.github.com"
	ghPAT        = "github-pat-never-logged"
)

type fakeMinter struct {
	calls                              []string
	token                              string
	expires                            time.Time
	err                                error
	gotBase, gotAppID, gotKey, gotRepo string
	// revoked are the tokens the broker ended without releasing.
	revoked []string
}

func (m *fakeMinter) RevokeReadToken(_ context.Context, _, token string) {
	m.revoked = append(m.revoked, token)
}

func (m *fakeMinter) MintReadToken(_ context.Context, base, appID, key, repository string) (string, time.Time, error) {
	m.calls = append(m.calls, repository)
	m.gotBase, m.gotAppID, m.gotKey, m.gotRepo = base, appID, key, repository
	return m.token, m.expires, m.err
}

func githubWorld(t *testing.T, provider string, operation credentialgrant.OperationID, secret string,
	mods ...func(*Config)) (*world, *Broker, *fakeMinter, RedeemRequest) {
	t.Helper()
	w := newWorld()
	ref := w.references.refs[tReference]
	ref.ProviderType = provider
	w.references.refs[tReference] = ref
	target := w.targets.targets[tTargetA]
	target.ProviderType, target.TargetIdentity = provider, ghAPI
	w.targets.targets[tTargetA] = target
	w.grants.grants[0].OperationScopes = []string{string(operation)}
	w.grants.grants[0].ResourceScopes = []string{ghRepository}
	w.withMandate("delegated_background")
	m := w.mandates.mandates[tMandate]
	m.OperationScopes = []string{string(operation)}
	w.mandates.mandates[tMandate] = m
	w.secrets.value = []byte(secret)
	registry, err := credentialadapters.NewGovernedRegistry()
	if err != nil {
		t.Fatal(err)
	}
	w.catalog.ops = map[credentialgrant.OperationID]string{operation: credentialadapters.OperationRead}
	minter := &fakeMinter{token: "narrowed-installation-token", expires: tNow.Add(time.Hour)}
	broker := w.broker(t, append([]func(*Config){func(c *Config) { c.Catalog = registry; c.GitHub = minter }}, mods...)...)
	req := w.request(t)
	req.Invocation.OperationID, req.Invocation.ResourceRef = string(operation), ghRepository
	return w, broker, minter, req
}

func TestAGovernedGitHubTokenIsReleasedForOneRepositoryAndAudited(t *testing.T) {
	w, broker, minter, req := githubWorld(t, "github", credentialadapters.GitHubChecksRead, `{"token":"`+ghPAT+`","unused":"drop-me"}`)
	result := redeem(t, broker, req)
	if result.Envelope == nil {
		t.Fatalf("denied: %+v", result.Denial)
	}
	defer result.Envelope.Destroy()
	if got := string(result.Envelope.Material["token"]); got != ghPAT || len(result.Envelope.Material) != 1 {
		t.Fatalf("material keys %v", len(result.Envelope.Material))
	}
	if result.Envelope.TargetIdentity != ghAPI || len(minter.calls) != 0 {
		t.Fatalf("target %q, mints %d", result.Envelope.TargetIdentity, len(minter.calls))
	}
	if len(auditRows(w, securityaudit.TypeDecision)) != 1 || len(auditRows(w, securityaudit.TypeCredentialRedeem)) != 1 {
		t.Fatal("a use writes one decision row and one redemption row")
	}
}

// The grant's resource check is exact, so the repository is redeemed in one
// spelling (the toolkit's saved one) and the decision is the same each time.
func TestTheGrantsResourceScopeIsExactSoOneSpellingDecidesAlike(t *testing.T) {
	w, broker, _, req := githubWorld(t, "github", credentialadapters.GitHubChecksRead, ghPAT)
	w.grants.grants[0].ResourceScopes = []string{"Acme/Service"}
	for i, tc := range []struct {
		ref    string
		permit bool
	}{{"Acme/Service", true}, {"Acme/Service", true}, {"acme/service", false}} {
		req.Invocation.InvocationID = "0192f0aa-0000-7000-8000-0000000000a" + string(rune('0'+i))
		req.Invocation.ResourceRef = tc.ref
		result := redeem(t, broker, req)
		if (result.Envelope != nil) != tc.permit {
			t.Fatalf("%s: permitted = %v, denial %+v", tc.ref, result.Envelope != nil, result.Denial)
		}
		if result.Envelope != nil {
			result.Envelope.Destroy()
		}
	}
}

func TestAnotherRepositoryIsRefusedByTheGrantsResourceScope(t *testing.T) {
	w, broker, _, req := githubWorld(t, "github", credentialadapters.GitHubChecksRead, ghPAT)
	req.Invocation.ResourceRef = "acme/other"
	result := redeem(t, broker, req)
	if result.Envelope != nil {
		result.Envelope.Destroy()
		t.Fatal("a token was released for a repository the grant does not name")
	}
	if result.Denial.Code != CodeDenied {
		t.Fatalf("denial %+v", result.Denial)
	}
	if rows := auditRows(w, securityaudit.TypeDecision); len(rows) != 1 || rows[0].Effect != securityaudit.EffectDeny {
		t.Fatalf("the refusal is not audited: %+v", rows)
	}
}

func TestARevokedGitHubGrantIsRefusedAtTheNextUse(t *testing.T) {
	w, broker, _, req := githubWorld(t, "github", credentialadapters.GitHubChecksRead, ghPAT)
	first := redeem(t, broker, req)
	if first.Envelope == nil {
		t.Fatalf("first use denied: %+v", first.Denial)
	}
	first.Envelope.Destroy()
	w.grants.grants[0].State = credentialgrant.GrantRevoked
	req.Invocation.InvocationID = "0192f0aa-0000-7000-8000-0000000000f2"
	second := redeem(t, broker, req)
	if second.Envelope != nil {
		second.Envelope.Destroy()
		t.Fatal("a revoked grant released a token")
	}
	if second.Denial.Code != CodeDenied || second.Denial.reason != "grant_not_active" {
		t.Fatalf("denial %s (%s)", second.Denial.Code, second.Denial.reason)
	}
}

func TestAGitHubAppUseReleasesOnlyTheNarrowedToken(t *testing.T) {
	_, broker, minter, req := githubWorld(t, "github_app", credentialadapters.GitHubAppChecksRead,
		`{"app_id":"123","app_private_key":"-----PRIVATE-----","unused":"drop-me"}`)
	result := redeem(t, broker, req)
	if result.Envelope == nil {
		t.Fatalf("denied: %+v", result.Denial)
	}
	defer result.Envelope.Destroy()
	if len(result.Envelope.Material) != 1 || string(result.Envelope.Material["token"]) != "narrowed-installation-token" {
		t.Fatalf("material has %d keys", len(result.Envelope.Material))
	}
	if minter.gotRepo != ghRepository || minter.gotBase != ghAPI || minter.gotAppID != "123" || minter.gotKey == "" {
		t.Fatalf("mint %+v", minter)
	}
	if !result.Envelope.NotAfter.Equal(tNow.Add(MaxEnvelopeTTL)) {
		t.Fatalf("not after %v", result.Envelope.NotAfter)
	}
}

func TestAGitHubAppUseRefusals(t *testing.T) {
	secret := `{"app_id":"123","app_private_key":"k"}`
	cases := []struct {
		name   string
		mutate func(*fakeMinter, *RedeemRequest, *Config)
		code   DenialCode
		reason string
	}{
		{"mint failed for a lasting reason", func(m *fakeMinter, _ *RedeemRequest, _ *Config) { m.err = errors.New("not installed") }, CodeDenied, "github_mint_refused"},
		{"mint unavailable for a moment", func(m *fakeMinter, _ *RedeemRequest, _ *Config) { m.err = ErrGitHubMintUnavailable }, CodeBackendUnavailable, "github_mint_unavailable"},
		{"no minter composed", func(_ *fakeMinter, _ *RedeemRequest, c *Config) { c.GitHub = nil }, CodeClassNotSupported, "github_app_unsupported"},
		{"resource is not a repository", func(_ *fakeMinter, r *RedeemRequest, _ *Config) { r.Invocation.ResourceRef = "acme" }, CodeDenied, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, _, minter, req := githubWorld(t, "github_app", credentialadapters.GitHubAppChecksRead, secret)
			registry, _ := credentialadapters.NewGovernedRegistry()
			config := Config{GitHub: minter}
			tc.mutate(minter, &req, &config)
			broker := w.broker(t, func(c *Config) { c.Catalog = registry; c.GitHub = config.GitHub })
			result := redeem(t, broker, req)
			if result.Envelope != nil {
				result.Envelope.Destroy()
				t.Fatal("a token was released")
			}
			if result.Denial.Code != tc.code || (tc.reason != "" && result.Denial.reason != tc.reason) {
				t.Fatalf("denial %s (%s)", result.Denial.Code, result.Denial.reason)
			}
			if strings.Contains(result.Denial.reason, "private") {
				t.Fatal("the reason names key material")
			}
		})
	}
}

// failingRecord is a store that cannot record the redemption.
type failingRecord struct{ Store }

func (failingRecord) RecordRedemption(context.Context, ClaimedRun, Redemption, securityaudit.SecurityEvent) error {
	return errors.New("the outbox is down")
}

// A token minted and then not released is revoked, so it does not stay valid
// for its hour: the redemption could not be recorded, or it had already
// expired when it came back.
func TestAMintedTokenThatIsNotReleasedIsRevoked(t *testing.T) {
	secret := `{"app_id":"123","app_private_key":"k"}`
	t.Run("the redemption cannot be recorded", func(t *testing.T) {
		w, _, minter, req := githubWorld(t, "github_app", credentialadapters.GitHubAppChecksRead, secret)
		registry, _ := credentialadapters.NewGovernedRegistry()
		broker := w.broker(t, func(c *Config) {
			c.Catalog, c.GitHub, c.Store = registry, minter, failingRecord{w.store}
		})
		if _, err := broker.Redeem(context.Background(), req); err == nil {
			t.Fatal("the redemption was not recorded and still answered")
		}
		if len(minter.revoked) != 1 || minter.revoked[0] != "narrowed-installation-token" {
			t.Fatalf("revoked %v", minter.revoked)
		}
	})
	t.Run("the token had already expired", func(t *testing.T) {
		_, broker, minter, req := githubWorld(t, "github_app", credentialadapters.GitHubAppChecksRead, secret)
		minter.expires = tNow.Add(-time.Second)
		result := redeem(t, broker, req)
		if result.Envelope != nil || result.Denial.reason != "material_expired" {
			t.Fatalf("result %+v", result)
		}
		if len(minter.revoked) != 1 {
			t.Fatalf("revoked %v", minter.revoked)
		}
	})
	t.Run("a released token is not revoked", func(t *testing.T) {
		_, broker, minter, req := githubWorld(t, "github_app", credentialadapters.GitHubAppChecksRead, secret)
		result := redeem(t, broker, req)
		if result.Envelope == nil {
			t.Fatalf("denied %+v", result.Denial)
		}
		result.Envelope.Destroy()
		if len(minter.revoked) != 0 {
			t.Fatalf("revoked %v", minter.revoked)
		}
	})
}
