package githubci

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubapp"
)

// ParseBase reads the API base URL of a credential's target binding (the
// canonical https://host or https://host/api/v3) the way a toolkit's saved
// base URL is read.
func ParseBase(raw string) (*url.URL, error) { return parseBase(raw) }

// OpenWithToken authorizes one governed poll of repository with a token the
// credential broker released for exactly this poll. Main never reads the
// toolkit's secret for it. With revoke set the token is an App installation
// token, revoked when the session closes.
func (c *Client) OpenWithToken(ctx context.Context, projectID objectids.ProjectID, base *url.URL, repository, token string,
	expiresAt time.Time, revoke bool) (*Session, error) {
	if c == nil || base == nil || token == "" || !externalwait.ValidRepository(repository) {
		return nil, ErrInvalid
	}
	source := Source{Base: base, Repository: repository}
	if !c.Allows(ctx, projectID, source) {
		return nil, ErrEgressRefused
	}
	session := &Session{client: c, source: source, repository: repository,
		authorize: func(request *http.Request) { request.Header.Set("Authorization", "token "+token) }}
	if revoke {
		session.appToken = githubapp.TokenFromValue(token, expiresAt)
		session.authorize = func(request *http.Request) { request.Header.Set("Authorization", session.appToken.Authorization()) }
	}
	return session, nil
}

// MintReadToken mints the installation token of a GitHub App for one
// repository, with the read permissions of a wait for CI. It is the broker's
// minter: the key lives for this call only. A transient failure is
// ErrTransient; a host the allowlist refuses is ErrEgressRefused; any other
// failure is a lasting refusal.
func (c *Client) MintReadToken(ctx context.Context, rawBase, appID, privateKey, repository string) (string, time.Time, error) {
	base, err := parseBase(rawBase)
	if err != nil || !externalwait.ValidRepository(repository) {
		return "", time.Time{}, ErrInvalid
	}
	if !c.Allows(ctx, objectids.ProjectID{}, Source{Base: base}) {
		return "", time.Time{}, ErrEgressRefused
	}
	owner, name, _ := strings.Cut(repository, "/")
	minted, err := githubapp.MintInstallationToken(ctx, c.http, base, appID, privateKey, owner, name,
		githubapp.ReadChecksPermissions(), time.Now())
	switch {
	case err == nil:
		return strings.TrimPrefix(minted.Authorization(), "Bearer "), minted.ExpiresAt(), nil
	case errors.Is(err, githubapp.ErrUnavailable):
		return "", time.Time{}, ErrTransient
	default:
		return "", time.Time{}, ErrInvalid
	}
}

// RevokeToken ends an App installation token that no session owns (a poll
// that could not use it), best effort: it has its own short timeout and a
// failure only means GitHub expires the token later. A host the allowlist
// refuses is not called.
func (c *Client) RevokeToken(ctx context.Context, base *url.URL, token string) {
	if c == nil || base == nil || token == "" || !c.Allows(ctx, objectids.ProjectID{}, Source{Base: base}) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = githubapp.Revoke(ctx, c.http, base, githubapp.TokenFromValue(token, time.Now().Add(time.Hour)))
}

// RevokeReadToken is RevokeToken for the credential broker, which holds the
// API base as the target binding's canonical text.
func (c *Client) RevokeReadToken(ctx context.Context, rawBase, token string) {
	if base, err := parseBase(rawBase); err == nil {
		c.RevokeToken(ctx, base, token)
	}
}
