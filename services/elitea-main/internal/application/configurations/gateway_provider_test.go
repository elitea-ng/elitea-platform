package configurations

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

// The gateway module shares no code with this one, and the price rows are keyed
// by the gateway's provider. This reads the gateway's table of credential types
// and fails when this side's copy differs in a provider or in a type.
func TestGatewayProviderTypesAgreeWithTheGateway(t *testing.T) {
	// The constants of the gateway's schemas package, by their Go names.
	provider := map[string]string{
		"OpenAI": "openai", "Azure": "azure", "Anthropic": "anthropic", "Ollama": "ollama",
		"Bedrock": "bedrock", "Vertex": "vertex", "VLLM": "vllm",
	}
	path := filepath.Join("..", "..", "..", "..", "elitea-llm-gateway", "internal", "account", "credentials.go")
	if _, err := os.Stat(path); err != nil {
		t.Skipf("the gateway source is not beside this module: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	gateway := map[string][]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || spec.Names[0].Name != "providerConfigTypes" || len(spec.Values) != 1 {
			return true
		}
		for _, element := range spec.Values[0].(*ast.CompositeLit).Elts {
			pair := element.(*ast.KeyValueExpr)
			name := pair.Key.(*ast.SelectorExpr).Sel.Name
			var types []string
			for _, value := range pair.Value.(*ast.CompositeLit).Elts {
				types = append(types, value.(*ast.BasicLit).Value[1:len(value.(*ast.BasicLit).Value)-1])
			}
			mapped, known := provider[name]
			if !known {
				t.Fatalf("the gateway has a provider %s this test does not know: add it here and to GatewayProviderCredentialTypes", name)
			}
			gateway[mapped] = types
		}
		return false
	})
	if len(gateway) == 0 {
		t.Fatal("the gateway's table was not found")
	}
	if len(gateway) != len(GatewayProviderCredentialTypes) {
		t.Fatalf("the gateway has %d providers, this side %d", len(gateway), len(GatewayProviderCredentialTypes))
	}
	for name, types := range gateway {
		ours := slices.Clone(GatewayProviderCredentialTypes[name])
		sort.Strings(ours)
		sort.Strings(types)
		if !slices.Equal(ours, types) {
			t.Errorf("provider %s: gateway %v, this side %v", name, types, ours)
		}
		for _, credentialType := range types {
			if got, ok := GatewayProviderFor(credentialType, ""); !ok || (name != "vllm" && got != name) {
				t.Errorf("%s maps to %q", credentialType, got)
			}
		}
	}
}

func TestAnOpenAICredentialAtAnotherOriginIsServedByVLLM(t *testing.T) {
	for apiBase, want := range map[string]string{
		"": "openai", "https://api.openai.com/v1": "openai", "https://API.OpenAI.com./v1": "openai",
		"https://llm.example.org/v1": "vllm", "http://127.0.0.1:8000/v1": "vllm",
	} {
		if got, _ := GatewayProviderFor("open_ai", apiBase); got != want {
			t.Errorf("open_ai at %q: %q, want %q", apiBase, got, want)
		}
	}
	if got, _ := GatewayProviderFor("azure_open_ai", "https://x.example.org"); got != "azure" {
		t.Errorf("azure %q", got)
	}
	if _, ok := GatewayProviderFor("nope", ""); ok {
		t.Error("an unknown type maps")
	}
}
