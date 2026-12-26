package credentialadapters

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"

// GitHub operation ids of a governed wait for CI (ADR-0045 Amendment 1,
// A1.6). Each is one read of one repository's checks, statuses and pull
// request head, and nothing else.
const (
	// GitHubChecksRead is the operation of a token credential.
	GitHubChecksRead credentialgrant.OperationID = "github.checks.read"
	// GitHubAppChecksRead is the operation of a GitHub App credential.
	GitHubAppChecksRead credentialgrant.OperationID = "github_app.checks.read"
)

// GitHub is the governed adapter of a GitHub token: a personal or
// fine-grained access token. It serves one read operation, the one a wait for
// CI uses. The target is the API base URL. It is not part of Builtin: the
// shared catalogue the Rust tool mapping is tested against does not list it,
// and the governed registry adds it (NewGovernedRegistry).
func GitHub() AdapterDescriptor {
	return AdapterDescriptor{
		ProviderType:       "github",
		AuthClasses:        []credentialgrant.CredentialClass{staticSecret},
		TargetKind:         TargetBaseURL,
		CanonicalizeTarget: CanonicalBaseURL,
		Operations: []OperationSpec{
			op(string(GitHubChecksRead), OperationRead, "repository", 1),
		},
		MaterialKeys: map[credentialgrant.CredentialClass][]string{
			staticSecret: {"token"},
		},
		Qualification: map[credentialgrant.CredentialClass]string{
			staticSecret: QualificationFixture,
		},
		RotationRequired: []credentialgrant.CredentialClass{staticSecret},
		RateLimitHint:    "GitHub REST: 5000 requests an hour per token; a wait for CI uses at most a tenth of it",
	}
}

// GitHubApp is the governed adapter of a GitHub App: the App id and its
// private key. The broker never releases them. For each use it mints an
// installation token narrowed to the one repository of the use and to the
// read permissions of the operation, and releases only that token. The target
// is the API base URL.
func GitHubApp() AdapterDescriptor {
	return AdapterDescriptor{
		ProviderType:       "github_app",
		AuthClasses:        []credentialgrant.CredentialClass{staticSecret},
		TargetKind:         TargetBaseURL,
		CanonicalizeTarget: CanonicalBaseURL,
		Operations: []OperationSpec{
			op(string(GitHubAppChecksRead), OperationRead, "repository", 1),
		},
		// Both keys are required to mint; the first is the one the shape
		// check requires, the broker requires the second.
		MaterialKeys: map[credentialgrant.CredentialClass][]string{
			staticSecret: {GitHubAppIDKey, GitHubAppPrivateKeyKey},
		},
		Qualification: map[credentialgrant.CredentialClass]string{
			staticSecret: QualificationFixture,
		},
		RotationRequired: []credentialgrant.CredentialClass{staticSecret},
		RateLimitHint:    "GitHub REST: an installation token has its own hourly limit; a wait for CI uses at most a tenth of it",
	}
}

// The key names of a GitHub App secret and of the token the broker releases
// for it.
const (
	GitHubAppIDKey         = "app_id"
	GitHubAppPrivateKeyKey = "app_private_key"
	GitHubTokenKey         = "token"
)

// NewGovernedRegistry is the registry of the governed profile: the reference
// providers and the two GitHub adapters of a governed wait for CI.
func NewGovernedRegistry() (*Registry, error) {
	return NewRegistry(append(Builtin(), GitHub(), GitHubApp())...)
}
