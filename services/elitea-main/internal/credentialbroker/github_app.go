package credentialbroker

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/authzcompose"
)

// ProviderGitHubApp is the provider type of a GitHub App credential
// (credentialadapters.GitHubApp). The key names are the adapter's.
const (
	ProviderGitHubApp = "github_app"
	githubAppIDKey    = "app_id"
	githubAppKeyKey   = "app_private_key"
	githubTokenKey    = "token"
)

// ErrGitHubMintUnavailable is a mint that failed for a reason that may pass:
// the network, GitHub's own 5xx, an outbound host the allowlist refuses for
// now. The broker answers BACKEND_UNAVAILABLE and the caller tries again.
// Any other mint failure (the App is not installed on the repository, lacks
// the permission) is a refusal.
var ErrGitHubMintUnavailable = errors.New("credential broker: github app token is unavailable")

// GitHubMinter mints the installation token of a GitHub App for one use.
type GitHubMinter interface {
	// MintReadToken answers an installation token narrowed to repository
	// ("owner/name") and to the read permissions of a wait for CI, with the
	// time GitHub stops accepting it. base is the API base URL of the
	// credential's target binding. It never logs or keeps the key.
	MintReadToken(ctx context.Context, base, appID, privateKey, repository string) (token string, expiresAt time.Time, err error)
	// RevokeReadToken ends a token this minter minted and the broker could not
	// release (best effort, bounded: a failure only means GitHub expires it
	// later). It never logs the token.
	RevokeReadToken(ctx context.Context, base, token string)
}

// revokeTimeout bounds the best-effort revocation of a token that was minted
// and not released.
const revokeTimeout = 5 * time.Second

// revokeMinted ends a minted token that will not be released. The caller's
// context may already be cancelled, so it has its own short one.
func (b *Broker) revokeMinted(ctx context.Context, base, token string) {
	if b.cfg.GitHub == nil || token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	b.cfg.GitHub.RevokeReadToken(ctx, base, token)
}

// discardMinted revokes the App token of an envelope that is destroyed
// without being released (the redemption could not be recorded).
func (b *Broker) discardMinted(ctx context.Context, facts requestFacts, envelope *Envelope) {
	if facts.reference.ProviderType == ProviderGitHubApp && envelope != nil {
		b.revokeMinted(ctx, facts.target.TargetIdentity, string(envelope.Material[githubTokenKey]))
	}
}

var repositoryRefPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)

// githubAppToken answers the one narrowed token of a github_app use. The
// resource of the invocation is the repository, so a decision that permitted
// the use permitted it for that repository (a grant's resource scopes name
// the repositories), and the token reaches no other.
func (b *Broker) githubAppToken(ctx context.Context, req RedeemRequest, facts requestFacts, decision authzcompose.OperationDecision,
	keys []string) (acquired, *Denial) {
	if b.cfg.GitHub == nil {
		return acquired{}, &Denial{Code: CodeClassNotSupported, reason: "github_app_unsupported"}
	}
	repository := req.Invocation.ResourceRef
	if !repositoryRefPattern.MatchString(repository) || facts.target.TargetIdentity == "" {
		return acquired{}, &Denial{Code: CodeDenied, reason: "github_repository_required"}
	}
	material, denial := b.readStatic(ctx, req, facts.reference, decision, keys)
	if denial != nil {
		return acquired{}, denial
	}
	defer func() {
		for _, value := range material {
			clear(value)
		}
	}()
	if len(material[githubAppIDKey]) == 0 || len(material[githubAppKeyKey]) == 0 {
		return acquired{}, &Denial{Code: CodeDenied, reason: "material_shape"}
	}
	// The key is a string only for the length of the call; a Go string cannot
	// be zeroed, so the call is the one place it exists.
	token, expires, err := b.cfg.GitHub.MintReadToken(ctx, facts.target.TargetIdentity,
		string(material[githubAppIDKey]), string(material[githubAppKeyKey]), repository)
	switch {
	case errors.Is(err, ErrGitHubMintUnavailable):
		return acquired{}, &Denial{Code: CodeBackendUnavailable, reason: "github_mint_unavailable"}
	case err != nil || token == "":
		return acquired{}, &Denial{Code: CodeDenied, reason: "github_mint_refused"}
	}
	now := b.now()
	notAfter := now.Add(MaxEnvelopeTTL)
	if !expires.IsZero() && expires.Before(notAfter) {
		notAfter = expires
	}
	if !notAfter.After(now) {
		b.revokeMinted(ctx, facts.target.TargetIdentity, token)
		return acquired{}, &Denial{Code: CodeBackendUnavailable, reason: "material_expired"}
	}
	return acquired{envelope: &Envelope{Kind: KindOAuthAccess, NotAfter: notAfter,
		Material: map[string][]byte{githubTokenKey: []byte(token)}}}, nil
}
