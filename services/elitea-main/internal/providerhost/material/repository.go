package material

import "strings"

// RepositoryKind names one repository (code) toolkit a provider clones from
// or names a wiki by (DeepWiki's code_toolkit).
//
// ConfigurationType is the platform's own `configuration.type`; EngineKey is
// the key the engine's repo_config normaliser looks for; HostField is the
// field carrying the host, which is what the egress allowlist is checked
// against; DefaultHost is the engine's own default when the field is absent.
type RepositoryKind struct {
	ConfigurationType string
	EngineKey         string
	HostField         string
	DefaultHost       string
}

// RepositoryKinds are the four repository toolkits DeepWiki's descriptor
// admits (`json_schema_extra.toolkit_types`: github, gitlab, bitbucket,
// ado_repos).
//
// Note the asymmetry, which is real and not a typo: the descriptor's toolkit
// TYPE is `ado_repos`, the platform's configuration type is `ado`, and the
// engine's payload key is `ado_configuration`. Three names for one thing,
// none of them ours to change.
var RepositoryKinds = []RepositoryKind{
	// The engine's own default when the field is absent
	// (repo_providers/factory.py), reproduced so the allowlist check sees the
	// host the clone will actually reach rather than an empty string.
	{ConfigurationType: "github", EngineKey: "github_configuration", HostField: "base_url", DefaultHost: "https://api.github.com"},
	{ConfigurationType: "gitlab", EngineKey: "gitlab_configuration", HostField: "url", DefaultHost: "https://gitlab.com"},
	{ConfigurationType: "bitbucket", EngineKey: "bitbucket_configuration", HostField: "url", DefaultHost: "https://bitbucket.org"},
	// No default: the engine reads `config.get('organization_url', '')`, so
	// an absent one is an empty host and there is nothing to allow.
	{ConfigurationType: "ado", EngineKey: "ado_configuration", HostField: "organization_url"},
}

// RepositoryKindFor is the kind of a configuration type, case-insensitively.
func RepositoryKindFor(configurationType string) (RepositoryKind, bool) {
	for _, candidate := range RepositoryKinds {
		if strings.EqualFold(candidate.ConfigurationType, configurationType) {
			return candidate, true
		}
	}
	return RepositoryKind{}, false
}

// Host reads the host the clone will reach, from the UNEXPANDED row: a host
// is not a secret, and reading it before the vault is opened is what makes
// the check-before-decrypt order possible. The parse, and the refusal of a
// URL assembled from a secret, are HostFrom's.
func (k RepositoryKind) Host(data map[string]any) (string, error) {
	value, _ := data[k.HostField].(string)
	return HostFrom(value, k.DefaultHost, k.HostField)
}

// RepositoryPayload is the code toolkit payload an engine reads: the
// provider dict under the kind's engine key, and the repository and branch at
// the TOOLKIT level, not inside the provider dict (repo_config reads them
// from the merged toolkit payload while the provider dict supplies only host
// and credentials; in the wrong half they clone nothing, with no error).
// provider is the expanded configuration, or an empty one for a read that
// reaches no repository (#4015: an index read).
func RepositoryPayload(kind RepositoryKind, provider map[string]any, repository, branch string) map[string]any {
	if provider == nil {
		provider = map[string]any{}
	}
	payload := map[string]any{kind.EngineKey: provider}
	if repository != "" {
		payload["repository"] = repository
	}
	if branch != "" {
		payload["active_branch"] = branch
	}
	return payload
}
