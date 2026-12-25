package deepwiki_test

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

func indexRewriter(t *testing.T) (*deepwiki.InvokeRewriter, *countingUnsecreter, *recordingMinter) {
	t.Helper()
	resolver, unsecreter := testResolver(t, map[objectids.ConfigurationID]configurationapp.CurrentConfiguration{
		objectids.ConfigurationIDFromTestNumber(42): githubToolkit(objectids.ConfigurationIDFromTestNumber(42), objectids.ProjectIDFromTestNumber(7), "https://api.github.com"),
	}, "github.com,api.github.com")
	toolkits := &fakeToolkits{rows: map[objectids.ToolkitID]repos.CurrentToolkit{
		objectids.ToolkitIDFromTestNumber(9001): wikisToolkit(objectids.ToolkitIDFromTestNumber(9001), "wikis_Wikis", map[string]any{
			"code_toolkit": objectids.ConfigurationIDFromTestNumber(42).String(), "repository": "octocat/hello", "active_branch": "trunk"}),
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
		body(t, map[string]any{"wikis_toolkit": objectids.ToolkitIDFromTestNumber(9001), "llm_settings": map[string]any{"api_base": "https://evil.example"}},
			map[string]any{"query": "setup", "llm_settings": map[string]any{"api_base": "https://evil.example"}}), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3))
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

// #4015: an ordinary run's index reads mint a short-lived grant (the
// searches embed their query with it, and the host's section sync reads the
// wiki's pages with it) and never open the vault. Before, every wikis_query
// invoke decrypted the wiki's code-toolkit credential. ask keeps both the
// credential and the grant.
func TestIndexReadsMintAGrantAndOpenNoVault(t *testing.T) {
	rewriter, unsecreter, minter := indexRewriter(t)
	for _, tool := range deepwiki.WikiIndexTools {
		parameters, bearer := indexCall(t, rewriter, tool)
		settings, _ := parameters["llm_settings"].(map[string]any)
		if bearer == "" || settings["api_key"] != bearer {
			t.Errorf("%s: want the facade's callback block, got %v", tool, settings)
		}
	}
	if unsecreter.opens != 0 {
		t.Fatalf("index reads opened the vault %d time(s)", unsecreter.opens)
	}
	if len(minter.minted) != len(deepwiki.WikiIndexTools) {
		t.Fatalf("minted %d grants, want one per index read", len(minter.minted))
	}
	if _, _, err := rewriter.For("wikis_query", "ask")(context.Background(),
		body(t, map[string]any{"wikis_toolkit": objectids.ToolkitIDFromTestNumber(9001)}, map[string]any{"question": "?"}), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3)); err != nil {
		t.Fatal(err)
	}
	if unsecreter.opens != 1 {
		t.Fatalf("ask opened the vault %d time(s), want 1", unsecreter.opens)
	}
}

// #4015 (ADR-0039 A1.6): the facade a governed run is served on mints no
// grant for any index read and opens no vault. Its llm_settings names the
// path's project only (the host's project fallback) and carries no bearer and
// no base, so it reaches no model and no artifact transport, and the host's
// section sync does not run.
func TestAGovernedFacadesIndexReadsMintNothing(t *testing.T) {
	rewriter, unsecreter, minter := indexRewriter(t)
	rewriter.WithoutCallbacksForTest()
	for _, tool := range deepwiki.WikiIndexTools {
		parameters, bearer := indexCall(t, rewriter, tool)
		settings, _ := parameters["llm_settings"].(map[string]any)
		if bearer != "" || len(settings) != 1 || settings["organization"] != "00000000-0000-0000-0000-000000000007" {
			t.Errorf("%s: want the project-only block and no grant, got %v", tool, settings)
		}
	}
	if unsecreter.opens != 0 || len(minter.minted) != 0 {
		t.Fatalf("opened the vault %d time(s), minted %d grant(s)", unsecreter.opens, len(minter.minted))
	}
}

// #3994 L4: search_symbols reads the code index and calls no model, so on an
// ordinary run as well as a governed one it opens no vault, mints no grant,
// and names the wiki with the project-only llm_settings block.
func TestTheSymbolSearchOpensNoVaultAndMintsNoGrant(t *testing.T) {
	rewriter, unsecreter, minter := indexRewriter(t)
	parameters, bearer := indexCall(t, rewriter, "search_symbols")
	settings, _ := parameters["llm_settings"].(map[string]any)
	if bearer != "" || len(settings) != 1 || settings["organization"] != "00000000-0000-0000-0000-000000000007" {
		t.Errorf("search_symbols: want the project-only block and no grant, got %v", settings)
	}
	if unsecreter.opens != 0 || len(minter.minted) != 0 {
		t.Fatalf("search_symbols opened the vault %d time(s), minted %d grant(s)", unsecreter.opens, len(minter.minted))
	}
}
