package deepwiki_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

func indexRewriter(t *testing.T) (*deepwiki.InvokeRewriter, *countingUnsecreter, *recordingMinter) {
	t.Helper()
	resolver, unsecreter := testResolver(t, map[int32]configurationapp.CurrentConfiguration{
		42: githubToolkit(42, 7, "https://api.github.com"),
	}, "github.com,api.github.com")
	toolkits := &fakeToolkits{rows: map[int32]repos.CurrentToolkit{
		9001: wikisToolkit(9001, "wikis_Wikis", map[string]any{
			"code_toolkit": json.Number("42"), "repository": "octocat/hello", "active_branch": "trunk"}),
	}}
	minter := &recordingMinter{}
	rewriter, err := deepwiki.NewInvokeRewriter(resolver, toolkits, minter, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return rewriter, unsecreter, minter
}

// indexCall runs one index read and checks what every index read shares: the
// wiki named with no credential, and never the caller's llm_settings.
func indexCall(t *testing.T, rewriter *deepwiki.InvokeRewriter, tool string) (map[string]any, string) {
	t.Helper()
	rewritten, grant, err := rewriter.For("wikis_query", tool)(context.Background(),
		body(t, map[string]any{"wikis_toolkit": 9001, "llm_settings": map[string]any{"api_base": "https://evil.example"}},
			map[string]any{"query": "setup", "llm_settings": map[string]any{"api_base": "https://evil.example"}}), 7, 3)
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	parameters := parametersOf(t, rewritten)
	toolArgs, _ := decode(t, rewritten)["parameters"].(map[string]any)
	if settings, _ := toolArgs["llm_settings"].(map[string]any); settings["api_base"] == "https://evil.example" {
		t.Errorf("%s forwarded the caller's tool llm_settings", tool)
	}
	if settings, _ := parameters["llm_settings"].(map[string]any); settings["api_base"] == "https://evil.example" {
		t.Errorf("%s forwarded the caller's llm_settings", tool)
	}
	code, _ := parameters["wikis_toolkit"].(map[string]any)["code_toolkit"].(map[string]any)
	github, ok := code["github_configuration"].(map[string]any)
	if !ok || len(github) != 0 || code["repository"] != "octocat/hello" || code["active_branch"] != "trunk" {
		t.Errorf("%s: the wiki must be named with no credential: %v", tool, code)
	}
	return parameters, grant.Bearer
}

// #4015: an ordinary run's index searches (search_wiki, search_code) mint a
// short-lived grant for the query embedding and never open the vault, so
// they rank by meaning as before; read_wiki_page needs neither. Before, every
// wikis_query invoke decrypted the wiki's code-toolkit credential. ask keeps
// both the credential and the grant.
func TestIndexSearchesMintAnEmbeddingGrantAndOpenNoVault(t *testing.T) {
	rewriter, unsecreter, minter := indexRewriter(t)
	for _, tool := range deepwiki.WikiIndexTools {
		parameters, bearer := indexCall(t, rewriter, tool)
		embeds := slices.Contains(deepwiki.WikiEmbeddingTools, tool)
		settings, _ := parameters["llm_settings"].(map[string]any)
		if embeds && (bearer == "" || settings["api_key"] != bearer) {
			t.Errorf("%s: want the facade's callback block for the embedding, got %v", tool, settings)
		}
		if !embeds && (bearer != "" || settings != nil) {
			t.Errorf("%s: a read that embeds nothing got a grant", tool)
		}
	}
	if unsecreter.opens != 0 {
		t.Fatalf("index reads opened the vault %d time(s)", unsecreter.opens)
	}
	if len(minter.minted) != len(deepwiki.WikiEmbeddingTools) {
		t.Fatalf("minted %d grants, want one per index search", len(minter.minted))
	}
	if _, _, err := rewriter.For("wikis_query", "ask")(context.Background(),
		body(t, map[string]any{"wikis_toolkit": 9001}, map[string]any{"question": "?"}), 7, 3); err != nil {
		t.Fatal(err)
	}
	if unsecreter.opens != 1 {
		t.Fatalf("ask opened the vault %d time(s), want 1", unsecreter.opens)
	}
}

// #4015 (ADR-0039 A1.6): the facade a governed run is served on mints no
// grant for any index read, search included (keyword ranking), and opens no
// vault.
func TestAGovernedFacadesIndexReadsMintNothing(t *testing.T) {
	rewriter, unsecreter, minter := indexRewriter(t)
	rewriter.WithoutCallbacksForTest()
	for _, tool := range deepwiki.WikiIndexTools {
		parameters, bearer := indexCall(t, rewriter, tool)
		if bearer != "" || parameters["llm_settings"] != nil {
			t.Errorf("%s minted a grant on a governed facade", tool)
		}
	}
	if unsecreter.opens != 0 || len(minter.minted) != 0 {
		t.Fatalf("opened the vault %d time(s), minted %d grant(s)", unsecreter.opens, len(minter.minted))
	}
}
