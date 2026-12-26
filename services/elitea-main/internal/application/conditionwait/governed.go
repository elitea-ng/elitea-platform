package conditionwait

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// A governed run (ADR-0039) waits on its toolkit's own repository, read-only,
// with a credential-use decision for every poll (ADR-0045 Amendment 1, A1.6).
// Main never reads the toolkit's secret for it: each poll asks the credential
// broker, along the path of a governed tool call, for a read-only token
// narrowed to the one repository. The broker records the decision and its
// audit event; the token lives for that poll only.

// ErrCredentialUseRefused is the broker's refusal: no grant, a revoked or
// expired grant, a repository outside the grant, a revoked authority. The
// wait resumes with credential_use_refused.
var ErrCredentialUseRefused = errors.New("credential use refused")

// ErrCredentialUseUnavailable is a broker that could not decide or release:
// the database, the secret store, GitHub's mint. It is not a refusal; the
// wait goes on and the poll is tried again within the wait's limits.
var ErrCredentialUseUnavailable = errors.New("credential use unavailable")

// GovernedSource is what a governed run's toolkit names, read without any
// secret: the toolkit's saved repository and allowed targets, and the API
// base of the credential reference the run froze for it.
type GovernedSource struct {
	ToolkitType    string
	Repository     string
	AllowedTargets []string
	Base           *url.URL
	// ProviderType is the adapter of the frozen reference: github or
	// github_app.
	ProviderType string
	// CredentialReferenceID is the frozen reference: the hourly rate share is
	// the reference's, whatever run uses it.
	CredentialReferenceID string
}

// GovernedPoll names one poll's credential-use decision.
type GovernedPoll struct {
	ExecutionID  string
	Generation   int64
	ProjectID    objectids.ProjectID
	ToolkitID    objectids.ToolkitID
	ProviderType string
	Repository   string
	// WaitID makes the poll's invocation unique: the wait's id at a poll, the
	// agent's tool call id at admission (Admission is then true), so the
	// decision's audit record ties to the call.
	WaitID    string
	Admission bool
}

// GovernedToken is the broker's answer to a permitted poll.
type GovernedToken struct {
	Value     string
	ExpiresAt time.Time
	// TargetIdentity is the API base the broker released the token for.
	TargetIdentity string
	// Revoke is true for an App installation token: the poll revokes it
	// when it is done.
	Revoke bool
}

// Governed is the seam to the credential broker. It is nil where credential
// governance is off: a governed wait is then refused with
// credential_use_refused, as before.
type Governed interface {
	// Source reads what the governed run's toolkit names. ErrToolkitNotFound
	// when the run froze no reference for it.
	Source(ctx context.Context, executionID string, projectID objectids.ProjectID, actor objectids.UserID, toolkitID objectids.ToolkitID) (GovernedSource, error)
	// Redeem asks for the token of one poll. ErrCredentialUseRefused,
	// ErrCredentialUseUnavailable, or ErrToolkitNotFound when the run or its
	// stored context is gone (a definite end, as Source answers).
	Redeem(ctx context.Context, poll GovernedPoll) (GovernedToken, error)
}

// governedToolkit is the toolkit of a governed run: no credential, the base
// of the frozen reference.
func governedToolkit(id objectids.ToolkitID, source GovernedSource) Toolkit {
	return Toolkit{ID: id, Type: source.ToolkitType, Source: githubci.Source{Base: source.Base, Repository: source.Repository}}
}

// sameBase tells whether the target the broker released a token for is the
// API base the wait will send it to.
func sameBase(identity string, base *url.URL) bool {
	released, err := githubci.ParseBase(identity)
	if err != nil || base == nil {
		return false
	}
	trim := func(u *url.URL) string { return strings.TrimSuffix(u.Path, "/") }
	return strings.EqualFold(released.Scheme, base.Scheme) && strings.EqualFold(released.Host, base.Host) && trim(released) == trim(base)
}

// governedRepositoryAllowed is the rule of A1.6 and ADR-0044 Amendment 2: the
// repository of the wait is the toolkit's saved repository, and inside the
// toolkit's allowed targets when it has them.
func governedRepositoryAllowed(source GovernedSource, repository string) bool {
	return source.Repository != "" && strings.EqualFold(source.Repository, repository) &&
		toolkittargets.Allows(source.AllowedTargets, repository)
}

// openGoverned opens one governed poll's session: the broker decides, then
// the session reads with the token it released. The repository of the poll is
// the toolkit's saved spelling, so the decision is the same at every poll
// whatever the agent typed. A token goes only to the host the broker released
// it for; a token that cannot be used is revoked when it is an App's.
func (s *Service) openGoverned(ctx context.Context, poll GovernedPoll, source GovernedSource) (Session, error) {
	poll.Repository = source.Repository
	token, err := s.governed.Redeem(ctx, poll)
	switch {
	case errors.Is(err, ErrCredentialUseRefused):
		return nil, ErrCredentialUseRefused
	case errors.Is(err, ErrToolkitNotFound):
		return nil, ErrToolkitNotFound
	case err != nil:
		// An unavailable broker is not a refusal: it is a poll to retry.
		return nil, githubci.ErrTransient
	}
	if !sameBase(token.TargetIdentity, source.Base) {
		s.discard(ctx, source, token)
		return nil, ErrCredentialUseRefused
	}
	session, err := s.github.OpenWithToken(ctx, poll.ProjectID, source.Base, poll.Repository, token.Value, token.ExpiresAt, token.Revoke)
	if err != nil {
		s.discard(ctx, source, token)
		return nil, err
	}
	return session, nil
}

// discard revokes a minted App token that no session will own.
func (s *Service) discard(ctx context.Context, source GovernedSource, token GovernedToken) {
	if token.Revoke {
		s.github.RevokeToken(ctx, source.Base, token.Value, token.ExpiresAt)
	}
}
