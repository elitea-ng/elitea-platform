// Package githubmint is the credential broker's GitHub App minter: it mints
// the one installation token of a governed wait for CI through the poller's
// guarded outbound client (the external_condition egress surface).
package githubmint

import (
	"context"
	"errors"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// Mint is the client's call (*githubci.Client).
type Mint interface {
	MintReadToken(ctx context.Context, rawBase, appID, privateKey, repository string) (string, time.Time, error)
	RevokeReadToken(ctx context.Context, rawBase, token string)
}

// Minter implements credentialbroker.GitHubMinter.
type Minter struct{ client Mint }

var _ credentialbroker.GitHubMinter = Minter{}

// New wraps a client.
func New(client Mint) Minter { return Minter{client: client} }

// MintReadToken mints the token. A mint that may pass (the network, GitHub's
// own 5xx) is credentialbroker.ErrGitHubMintUnavailable; any other failure,
// including a host the allowlist refuses, is a refusal.
func (m Minter) MintReadToken(ctx context.Context, base, appID, privateKey, repository string) (string, time.Time, error) {
	token, expires, err := m.client.MintReadToken(ctx, base, appID, privateKey, repository)
	switch {
	case err == nil:
		return token, expires, nil
	case errors.Is(err, githubci.ErrTransient):
		return "", time.Time{}, credentialbroker.ErrGitHubMintUnavailable
	default:
		return "", time.Time{}, errors.New("github app token was refused")
	}
}

// RevokeReadToken ends a minted token that no use will receive, best effort.
func (m Minter) RevokeReadToken(ctx context.Context, base, token string) {
	m.client.RevokeReadToken(ctx, base, token)
}
