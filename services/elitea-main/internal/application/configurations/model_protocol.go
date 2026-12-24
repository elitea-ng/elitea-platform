package configurations

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// model_protocol.go — the wire protocol a model is called with follows the
// provider that serves it, never the model's name (issue #4114).
//
// The Worker calls a chat model either over the OpenAI chat-completions
// dialect or over the native Anthropic Messages dialect. It takes the native
// path only when the frozen `openai_compatible` flag is false AND the model
// name reads as Claude. Before #4114 that flag came from the model row alone
// and defaulted to false, so a model named `global.anthropic.claude-…` that
// an OpenAI-compatible server (vLLM, an OpenAI-compatible proxy) serves was
// sent as Anthropic Messages. The gateway had to translate that request into
// the provider's own dialect and the answer back, and every streamed answer
// was refused as `anthropic_gateway.invalid_stream`.
//
// The provider is the credential the model row links (`data.ai_credentials`),
// exactly as the LLM gateway decides it (llmproxy/modelmap.go, issue #451).
// A credential whose provider speaks only the OpenAI dialect makes the model
// OpenAI-compatible whatever its name and whatever the row's own flag says.
// The model name still separates Claude from other families on a provider
// that serves Claude natively (Anthropic, Bedrock, Vertex AI, Azure AI
// Foundry, AI DIAL), where both dialects are real.

// ModelCredentialLink is the provider credential a model row names. It is
// read off the row and resolved by the catalogue read; it never reaches the
// wire.
type ModelCredentialLink struct {
	// Type is the credential's type (`open_ai`, `vllm`, `anthropic`, ...),
	// empty until it is resolved.
	Type string
	// Title is the credential's title, the stored link shape. It is what
	// resolves Type when the row does not carry it.
	Title string
	// Private says the link names the caller's personal credential.
	Private bool
}

// Unresolved reports whether the link names a credential by title whose type
// is not known yet.
func (link ModelCredentialLink) Unresolved() bool {
	return link.Type == "" && link.Title != ""
}

// openAIProtocolCredentialTypes are the credential types whose provider is
// served over the OpenAI dialect only. The gateway maps `open_ai` to its
// OpenAI or its vLLM provider (account.ProviderForCredential), `vllm` to vLLM
// and `ollama` to Ollama; none of them serves Anthropic Messages natively.
var openAIProtocolCredentialTypes = map[string]struct{}{
	"open_ai": {},
	"vllm":    {},
	"ollama":  {},
}

// OpenAIProtocolCredentialType reports whether a model linked to a credential
// of this type must be called over the OpenAI chat-completions dialect.
func OpenAIProtocolCredentialType(credentialType string) bool {
	_, ok := openAIProtocolCredentialTypes[credentialType]
	return ok
}

// ResolveModelCredentialTypes fills the type of every item whose link names a
// credential by title, from the first lookup that holds the title. Lookups
// are in precedence order; an item no lookup resolves keeps an empty type.
func ResolveModelCredentialTypes(items []CurrentModelCatalogItem, lookups ...map[string]string) {
	for index := range items {
		link := &items[index].Credential
		if !link.Unresolved() {
			continue
		}
		for _, lookup := range lookups {
			if credentialType, ok := lookup[link.Title]; ok && credentialType != "" {
				link.Type = credentialType
				break
			}
		}
	}
}

// CurrentModelCredentialTypeReader reads the type of each credential of one
// project by title, for ResolveModelCredentialTypes. sharedOnly limits the
// read to the project's published credentials. A candidate repository that
// implements it lets the catalogue say which models are OpenAI-compatible
// by their provider (issue #4114).
type CurrentModelCredentialTypeReader interface {
	CredentialTypes(ctx context.Context, projectID objectids.ProjectID, sharedOnly bool) (map[string]string, error)
}

// resolveCatalogueCredentials resolves the credential type of every candidate
// the way the gateway resolves the provider (llmproxy/models.go):
//
//   - a project's own row: the project's credentials, then the public
//     project's published ones;
//   - a published platform row: the public project's credentials, published
//     or not, because the row's owner holds them;
//   - a private link on either: the caller's own credentials, then the
//     public project's published ones.
//
// Each project is read at most once, and only when some candidate needs it.
func resolveCatalogueCredentials(
	ctx context.Context,
	reader CurrentModelCredentialTypeReader,
	query CurrentModelCatalogQuery,
	projectItems, publicSharedItems []CurrentModelCatalogItem,
) error {
	type scope struct {
		project    objectids.ProjectID
		sharedOnly bool
	}
	read := map[scope]map[string]string{}
	lookup := func(project objectids.ProjectID, sharedOnly bool) (map[string]string, error) {
		key := scope{project, sharedOnly}
		if types, ok := read[key]; ok {
			return types, nil
		}
		types, err := reader.CredentialTypes(ctx, project, sharedOnly)
		if err != nil {
			return nil, err
		}
		read[key] = types
		return types, nil
	}
	// resolve resolves the items pick selects against scopes, in order.
	resolve := func(items []CurrentModelCatalogItem, pick func(ModelCredentialLink) bool, scopes ...scope) error {
		picked := make([]int, 0)
		for index, item := range items {
			if item.Credential.Unresolved() && pick(item.Credential) {
				picked = append(picked, index)
			}
		}
		if len(picked) == 0 {
			return nil
		}
		lookups := make([]map[string]string, 0, len(scopes))
		for _, sc := range scopes {
			types, err := lookup(sc.project, sc.sharedOnly)
			if err != nil {
				return err
			}
			lookups = append(lookups, types)
		}
		subset := make([]CurrentModelCatalogItem, len(picked))
		for position, index := range picked {
			subset[position] = items[index]
		}
		ResolveModelCredentialTypes(subset, lookups...)
		for position, index := range picked {
			items[index].Credential = subset[position].Credential
		}
		return nil
	}
	every := func(ModelCredentialLink) bool { return true }
	private := func(link ModelCredentialLink) bool { return link.Private }
	published := func(link ModelCredentialLink) bool { return !link.Private }

	own := []scope{{query.ProjectID, false}}
	if query.PublicProjectID != query.ProjectID {
		own = append(own, scope{query.PublicProjectID, true})
	}
	if err := resolve(projectItems, every, own...); err != nil {
		return err
	}
	if err := resolve(publicSharedItems, private, own...); err != nil {
		return err
	}
	return resolve(publicSharedItems, published, scope{query.PublicProjectID, false})
}
