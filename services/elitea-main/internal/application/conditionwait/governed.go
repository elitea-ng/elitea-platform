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
}

// GovernedPoll names one poll's credential-use decision.
type GovernedPoll struct {
	ExecutionID  string
	Generation   int64
	ProjectID    objectids.ProjectID
	ToolkitID    objectids.ToolkitID
	ProviderType string
	Repository   string
	// WaitID and Sequence make the poll's invocation unique.
	WaitID string
}

// GovernedToken is the broker's answer to a permitted poll.
type GovernedToken struct {
	Value     string
	ExpiresAt time.Time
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
	// Redeem asks for the token of one poll. ErrCredentialUseRefused or
	// ErrCredentialUseUnavailable.
	Redeem(ctx context.Context, poll GovernedPoll) (GovernedToken, error)
}

// governedToolkit is the toolkit of a governed run: no credential, the base
// of the frozen reference.
func governedToolkit(id objectids.ToolkitID, source GovernedSource) Toolkit {
	return Toolkit{ID: id, Type: source.ToolkitType, Source: githubci.Source{Base: source.Base, Repository: source.Repository}}
}

// governedRepositoryAllowed is the rule of A1.6 and ADR-0044 Amendment 2: the
// repository of the wait is the toolkit's saved repository, and inside the
// toolkit's allowed targets when it has them.
func governedRepositoryAllowed(source GovernedSource, repository string) bool {
	return source.Repository != "" && strings.EqualFold(source.Repository, repository) &&
		toolkittargets.Allows(source.AllowedTargets, repository)
}

// openGoverned opens one governed poll's session: the broker decides, then
// the session reads with the token it released.
func (s *Service) openGoverned(ctx context.Context, poll GovernedPoll, source GovernedSource) (Session, error) {
	token, err := s.governed.Redeem(ctx, poll)
	switch {
	case errors.Is(err, ErrCredentialUseRefused):
		return nil, ErrCredentialUseRefused
	case err != nil:
		// An unavailable broker is not a refusal: it is a poll to retry.
		return nil, githubci.ErrTransient
	}
	session, err := s.github.OpenWithToken(ctx, poll.ProjectID, source.Base, poll.Repository, token.Value, token.ExpiresAt, token.Revoke)
	if err != nil {
		return nil, err
	}
	return session, nil
}
