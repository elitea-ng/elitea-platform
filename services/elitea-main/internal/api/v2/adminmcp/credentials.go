package adminmcp

import (
	"encoding/json"

	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
)

// The scan of what a client sends to a plan tool (ADR-0064 section 6; story M1.4,
// issue 3824). No plan tool has a field for a secret, so a string that looks like
// one is a mistake of the model: it is refused before anything is planned. The
// scan is a safety net. The control is that no schema asks for a secret and that
// the person enters it in the console.

// CodeCredentialsViaForm is the code the builder tools refuse the same mistake
// with.
const CodeCredentialsViaForm = v2mcp.ErrCodeCredentialsViaForm

// ReasonCredentialsViaForm is its reason in access.agent_admin_refused.
const ReasonCredentialsViaForm = "credentials_via_form"

const credentialsViaFormMessage = "An argument looks like a secret, so nothing was planned. Never send a secret to a tool: " +
	"leave it out, and the person enters it on a page of the console. If the secret is real, replace it."

// carriesCredential reports whether a string anywhere in the arguments or in the
// answers of an elicitation, a key of an object included, looks like a secret.
func carriesCredential(arguments json.RawMessage, responses map[string]json.RawMessage) bool {
	for _, raw := range responses {
		if rawCarriesCredential(raw) {
			return true
		}
	}
	return rawCarriesCredential(arguments)
}

func rawCarriesCredential(raw json.RawMessage) bool {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		// Not JSON: the tool refuses it as it is.
		return false
	}
	return valueCarriesCredential(value)
}

func valueCarriesCredential(value any) bool {
	switch v := value.(type) {
	case string:
		return credentialshape.CredentialValue(v)
	case []any:
		for _, nested := range v {
			if valueCarriesCredential(nested) {
				return true
			}
		}
	case map[string]any:
		for key, nested := range v {
			if credentialshape.CredentialValue(key) || valueCarriesCredential(nested) || credentialshape.CredentialShaped(key, nested) {
				return true
			}
		}
	}
	return false
}
