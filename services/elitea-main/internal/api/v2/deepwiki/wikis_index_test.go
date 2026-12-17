package deepwiki_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// #4015: wikis_query's index reads (search_wiki, read_wiki_page,
// search_code) read the index a generation built and call no model, so their
// invoke opens no vault and mints no callback grant, for every run. Before,
// every wikis_query invoke decrypted the wiki's code-toolkit credential and
// minted a grant. ask keeps both.
func TestWikiIndexReadsOpenNoVaultAndMintNoGrant(t *testing.T) {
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
	for _, tool := range deepwiki.WikiIndexTools {
		rewritten, grant, err := rewriter.For("wikis_query", tool)(context.Background(),
			body(t, map[string]any{"wikis_toolkit": 9001, "llm_settings": map[string]any{"api_base": "https://evil.example"}},
				map[string]any{"query": "setup", "llm_settings": map[string]any{"api_key": "client"}}), 7, 3)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if grant.Bearer != "" {
			t.Errorf("%s minted a grant", tool)
		}
		parameters := parametersOf(t, rewritten)
		if _, present := parameters["llm_settings"]; present {
			t.Errorf("%s forwarded an llm_settings block it did not write: %v", tool, parameters)
		}
		toolArgs, _ := decode(t, rewritten)["parameters"].(map[string]any)
		if _, present := toolArgs["llm_settings"]; present {
			t.Errorf("%s forwarded the caller's tool llm_settings", tool)
		}
		code, _ := parameters["wikis_toolkit"].(map[string]any)["code_toolkit"].(map[string]any)
		github, ok := code["github_configuration"].(map[string]any)
		if !ok || len(github) != 0 || code["repository"] != "octocat/hello" || code["active_branch"] != "trunk" {
			t.Errorf("%s: the wiki must be named with no credential: %v", tool, code)
		}
	}
	if unsecreter.opens != 0 || len(minter.minted) != 0 {
		t.Fatalf("index reads opened the vault %d time(s) and minted %d grant(s)", unsecreter.opens, len(minter.minted))
	}
	// ask still reads the repository with the credential and calls the model.
	if _, _, err := rewriter.For("wikis_query", "ask")(context.Background(),
		body(t, map[string]any{"wikis_toolkit": 9001}, map[string]any{"question": "?"}), 7, 3); err != nil {
		t.Fatal(err)
	}
	if unsecreter.opens != 1 || len(minter.minted) != 1 {
		t.Fatalf("ask opened the vault %d time(s) and minted %d grant(s), want 1 and 1", unsecreter.opens, len(minter.minted))
	}
}
