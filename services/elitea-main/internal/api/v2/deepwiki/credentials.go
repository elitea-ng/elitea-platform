package deepwiki

// Credential resolution for an invoke (ADR-0022 decision 6).
//
// The client sends `configuration.parameters.code_toolkit` as the GUID of a
// configuration in the caller's project. The engine cannot read that: its
// repo_config normaliser expects an expanded dict carrying
// `{provider}_configuration` with the provider's own credential fields. Legacy
// elitea_core did that expansion and pushed the plaintext in the payload; this
// is the same shape with the ADR's three corrections — the egress allowlist is
// checked BEFORE any decrypt, the callback credential is short-lived and
// project-bound, and X-SECRET is gone.
//
// WHY THE EXPANSION IS A PASS-THROUGH. The platform's own configuration
// schemas (internal/api/v2/configurations/sdk_config_schemas.json) already
// spell the provider fields exactly as the engine's provider factory reads
// them — github `base_url`/`access_token`, gitlab `url`/`private_token`,
// bitbucket `url`/`username`/`password`, ado `organization_url`/`token`. So
// nothing here renames a field. Anything that looks like a mapping table below
// is the SELECTION of a provider, never a translation of its contents: a
// translation layer would be a second place for these names to live, and the
// engine is the one that decides them.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
)

// Errors a caller of the facade can be told apart by.
var (
	// ErrToolkitNotResolvable reports a code_toolkit the caller's project does
	// not have, or one that is not a repository toolkit at all.
	ErrToolkitNotResolvable = errors.New("DeepWiki code toolkit is not resolvable")

	// ErrEgressRefused reports a repository host outside the allowlist. It is
	// returned BEFORE the vault is touched. The shared sentinel, so a caller
	// matching on it matches every facade's refusal.
	ErrEgressRefused = material.ErrEgressRefused

	// ErrCredentialsUnavailable reports a resolution that failed for a reason
	// the caller cannot fix — a vault that will not open, a database error.
	ErrCredentialsUnavailable = errors.New("DeepWiki credentials are unavailable")
)

// ConfigurationReader reads one configuration row from the caller's project.
//
// Satisfied by repos.CurrentConfigurationsRepository. Narrowed to the single
// method used, so a test double does not have to implement a CRUD surface to
// exercise a read.
type ConfigurationReader interface {
	Get(ctx context.Context, projectID objectids.ProjectID, configurationID objectids.ConfigurationID) (configurationapp.CurrentConfiguration, error)
}

// Unsecreter expands `{{secret.NAME}}` placeholders from the owning project's
// vault. Satisfied by storage.CurrentVaultUnsecreter — the same expansion the
// rest of the platform's configuration reads use, so a secret this facade
// pushes is the one the project actually holds.
type Unsecreter interface {
	Unsecret(ctx context.Context, configurationProjectID objectids.ProjectID, data map[string]any) (map[string]any, error)
}

// CredentialResolver expands a code_toolkit id into the payload the engine
// reads.
type CredentialResolver struct {
	configurations ConfigurationReader
	unsecreter     Unsecreter
	egress         GitEgressPolicy
}

// NewCredentialResolver refuses a half-wired resolver.
//
// A nil unsecreter would resolve configurations whose secrets are still
// `{{secret.NAME}}` placeholders — the clone would fail with a literal brace
// in the token, which reads as a bad credential rather than as a missing
// dependency. A nil egress policy would be worse: it would decrypt for any
// host at all, which is the thing decision 6 exists to prevent.
func NewCredentialResolver(
	configurations ConfigurationReader,
	unsecreter Unsecreter,
	egress GitEgressPolicy,
) (*CredentialResolver, error) {
	if configurations == nil || unsecreter == nil {
		return nil, fmt.Errorf(
			"%w: a configuration reader and an unsecreter are required",
			ErrCredentialsUnavailable)
	}
	return &CredentialResolver{
		configurations: configurations,
		unsecreter:     unsecreter,
		egress:         egress,
	}, nil
}

// ResolvedToolkit is the expanded code_toolkit.
type ResolvedToolkit struct {
	// Payload is the dict that replaces the id in code_toolkit. It carries
	// exactly one `{provider}_configuration` key plus the repository and
	// branch the caller named.
	Payload map[string]any

	// Host is the repository host that passed the allowlist. Reported so the
	// caller can log WHICH host was admitted without re-parsing the payload,
	// and so a test can assert the check saw the host it was meant to.
	Host string
}

// Resolve expands code_toolkit for one invocation.
//
// ORDER IS THE CONTRACT. The configuration row is read (it holds the host, and
// the host is not a secret), the host is checked against the allowlist, and
// only then is the vault opened. A refused host returns ErrEgressRefused
// having decrypted nothing — which is what "the egress allowlist is checked
// before any decrypt" means, and it is only true because of the order of the
// three calls below.
func (r *CredentialResolver) Resolve(
	ctx context.Context,
	projectID objectids.ProjectID,
	configurationID objectids.ConfigurationID,
	repository string,
	branch string,
) (ResolvedToolkit, error) {
	configuration, kind, err := r.repositoryRow(ctx, projectID, configurationID)
	if err != nil {
		return ResolvedToolkit{}, err
	}

	// The host, read from the UNEXPANDED data. A host is not a secret, and
	// reading it here is what makes the check-before-decrypt order possible at
	// all: expanding first to find the host would decrypt every field on the
	// way to a host that may then be refused.
	host, err := kind.Host(configuration.Data)
	if err != nil {
		return ResolvedToolkit{}, err
	}
	if err := r.egress.Allow(host); err != nil {
		return ResolvedToolkit{}, err
	}

	// The repository host is where the credentials go.
	expanded, err := r.unsecreter.Unsecret(
		secrethosts.WithDestinations(secrethosts.WithType(ctx, configuration.Type), "https://"+host),
		projectID, configuration.Data)
	if err != nil {
		return ResolvedToolkit{}, fmt.Errorf("%w: %s", ErrCredentialsUnavailable, err)
	}
	return ResolvedToolkit{Payload: material.RepositoryPayload(kind, expanded, repository, branch), Host: host}, nil
}

// Describe is Resolve without the vault (#4015): the repository toolkit's
// provider, with an EMPTY provider configuration, plus the repository and
// branch. It is what an index read (search_wiki, read_wiki_page,
// search_code) needs to name the wiki: those read the index a generation
// already built, in the engine's own store, and never reach the repository,
// so no credential is decrypted and no host is contacted (the same
// empty-configuration shape wiki_query's retrieval has always sent, see the
// host's RepoConfigFor). The row is still read, and must still be a
// repository toolkit of this project.
func (r *CredentialResolver) Describe(
	ctx context.Context, projectID objectids.ProjectID, configurationID objectids.ConfigurationID, repository, branch string,
) (map[string]any, error) {
	_, kind, err := r.repositoryRow(ctx, projectID, configurationID)
	if err != nil {
		return nil, err
	}
	return material.RepositoryPayload(kind, nil, repository, branch), nil
}

// repositoryRow reads the code toolkit's configuration row in the project
// and its repository kind; a row that is absent or not a repository toolkit
// is ErrToolkitNotResolvable.
func (r *CredentialResolver) repositoryRow(
	ctx context.Context, projectID objectids.ProjectID, configurationID objectids.ConfigurationID,
) (configurationapp.CurrentConfiguration, material.RepositoryKind, error) {
	if r == nil {
		return configurationapp.CurrentConfiguration{}, material.RepositoryKind{}, ErrCredentialsUnavailable
	}
	if !projectID.Valid() || !configurationID.Valid() {
		return configurationapp.CurrentConfiguration{}, material.RepositoryKind{}, fmt.Errorf(
			"%w: project %s toolkit %s", ErrToolkitNotResolvable, projectID, configurationID)
	}
	configuration, err := r.configurations.Get(ctx, projectID, configurationID)
	if err != nil {
		if errors.Is(err, configurationapp.ErrCurrentConfigurationNotFound) ||
			errors.Is(err, configurationapp.ErrInvalidCurrentConfigurationRequest) {
			return configurationapp.CurrentConfiguration{}, material.RepositoryKind{}, fmt.Errorf(
				"%w: configuration %s in project %s", ErrToolkitNotResolvable, configurationID, projectID)
		}
		return configurationapp.CurrentConfiguration{}, material.RepositoryKind{}, fmt.Errorf("%w: %s", ErrCredentialsUnavailable, err)
	}
	kind, ok := material.RepositoryKindFor(configuration.Type)
	if !ok {
		// A configuration that exists but is, say, a Jira credential. The
		// descriptor admits four toolkit types and this is not one of them.
		return configurationapp.CurrentConfiguration{}, material.RepositoryKind{}, fmt.Errorf(
			"%w: configuration %s is a %q configuration, not a repository toolkit",
			ErrToolkitNotResolvable, configurationID, configuration.Type)
	}
	return configuration, kind, nil
}
