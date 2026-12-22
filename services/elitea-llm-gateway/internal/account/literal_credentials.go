package account

import (
	"errors"
	"fmt"
	"strings"
)

// LiteralCredentialsEnvVar selects what the gateway does with a stored
// provider credential value that is not a {{secret.NAME}} reference (#2964):
// "reject" (the default, also when unset) refuses the row with
// ErrLiteralCredential, so only credentials kept in the project vault reach a
// provider; "accept" uses the value as it is and stays as an explicit opt-out
// (issue 3720). Any other value stops start-up.
//
// The gateway decides it from the row it selected, before it asks
// elitea-main for any secret: elitea-main's ProviderCredentialService returns
// a provider literal as it is (issue #2974).
const LiteralCredentialsEnvVar = "ELITEA_GATEWAY_LITERAL_CREDENTIALS"

// The two values LiteralCredentialsEnvVar accepts.
const (
	LiteralCredentialsAccept = "accept"
	LiteralCredentialsReject = "reject"
)

// LiteralCredentialReason is the rejection reason for a stored credential
// that holds its secret in plain text while LiteralCredentialsEnvVar=reject.
const LiteralCredentialReason = "LITERAL_PROVIDER_CREDENTIAL"

// ErrLiteralCredential is the refusal of a plaintext credential value. It
// never carries the value.
var ErrLiteralCredential = errors.New(LiteralCredentialReason)

// RejectLiteralCredentialsFromEnv reads LiteralCredentialsEnvVar. It reports
// true for "reject" or an unset variable, false for "accept", and an error
// that names the variable (never echoing the value) for anything else.
func RejectLiteralCredentialsFromEnv(getenv func(string) string) (bool, error) {
	switch strings.TrimSpace(getenv(LiteralCredentialsEnvVar)) {
	case LiteralCredentialsAccept:
		return false, nil
	case "", LiteralCredentialsReject:
		return true, nil
	default:
		return false, fmt.Errorf("%s must be %q or %q", LiteralCredentialsEnvVar,
			LiteralCredentialsAccept, LiteralCredentialsReject)
	}
}

// isSecretReference reports a {{secret.NAME}} reference, the only stored
// form a vault-kept secret takes. It is the rule elitea-main resolves by
// (credentialgrpc.secretReference), so a value the gateway admits as a
// reference is one Main resolves from the vault.
func isSecretReference(value string) bool {
	const prefix, suffix = "{{secret.", "}}"
	return strings.HasPrefix(value, prefix) && strings.HasSuffix(value, suffix) && len(value) > len(prefix)+len(suffix)
}

// holdsLiteral reports a secret-bearing field that holds a value that is not
// a reference. An empty field is not a credential in either mode.
func (c credential) holdsLiteral() bool {
	for _, v := range []string{c.apiKeyRef, c.awsSecretAccessKeyRef, c.vertexCredentialsRef} {
		if v != "" && !isSecretReference(v) {
			return true
		}
	}
	return false
}
