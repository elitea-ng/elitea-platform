package configurations

import (
	"net/url"
	"strings"
)

// GatewayProviderCredentialTypes maps a gateway provider, the key of the price
// rows in gateway.gateway_models, to the credential types that serve it. It is
// the gateway's providerConfigTypes
// (services/elitea-llm-gateway/internal/account/credentials.go). The two modules
// share no code, so TestGatewayProviderTypesAgreeWithTheGateway reads the
// gateway's table and fails when one side differs. This is the one copy on this
// side: the call rows and the plan tools read it.
var GatewayProviderCredentialTypes = map[string][]string{
	"openai":    {"open_ai"},
	"azure":     {"azure_open_ai", "open_ai_azure", "ai_dial"},
	"anthropic": {"anthropic"},
	"ollama":    {"ollama"},
	"bedrock":   {"amazon_bedrock"},
	"vertex":    {"vertex_ai"},
	"vllm":      {"vllm"},
}

// openAIHost is the one origin that is OpenAI itself. The gateway serves an
// open_ai credential at any other origin through its vLLM provider.
const openAIHost = "api.openai.com"

// GatewayProviderFor is the gateway provider that serves a credential of this
// type at this endpoint: the key of its price rows. It is the gateway's
// account.ProviderForCredential. The second result is false for a type the
// gateway cannot serve.
func GatewayProviderFor(credentialType, apiBase string) (string, bool) {
	provider := ""
	for name, types := range GatewayProviderCredentialTypes {
		for _, candidate := range types {
			if candidate == credentialType {
				provider = name
			}
		}
	}
	if provider == "" {
		return "", false
	}
	if provider == "openai" && strings.TrimSpace(apiBase) != "" && !isOpenAIOrigin(apiBase) {
		return "vllm", true
	}
	return provider, true
}

func isOpenAIOrigin(apiBase string) bool {
	parsed, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil {
		return false
	}
	return strings.ToLower(strings.TrimSuffix(parsed.Hostname(), ".")) == openAIHost
}
