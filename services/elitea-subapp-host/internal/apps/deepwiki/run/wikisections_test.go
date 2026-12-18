package run_test

// The wiki section tools of the query toolkit (issue #3991): search_wiki
// and read_wiki_page are admitted by wikis_query, served by the engine,
// stamped with the project like every index tool, given the keyword set
// that names the wiki as ask names it, and composed to one response.

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/deepwiki"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/deepwiki/run"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

func TestTheQueryToolkitServesTheWikiSectionTools(t *testing.T) {
	query, err := deepwiki.Toolkits.Resolve("wikis_query")
	if err != nil {
		t.Fatal(err)
	}
	// search_code (issue #4015) is the query toolkit's code search, search_symbols
	// (issue #3994 L4) its symbol search.
	for _, tool := range []string{run.SearchWikiTool, run.ReadWikiPageTool, run.SearchCodeTool, run.SearchSymbolsTool} {
		if err := deepwiki.Toolkits.Admit(query, tool); err != nil {
			t.Errorf("wikis_query/%s refused: %v", tool, err)
		}
		if !slices.Contains(run.SidecarTools, tool) || !slices.Contains(run.EngineTools, tool) {
			t.Errorf("%s is not served by the engine", tool)
		}
		// An index read: refused without an authenticated project.
		if !run.IndexTools[tool] {
			t.Errorf("%s is not stamped with the project", tool)
		}
	}
	main, _ := deepwiki.Toolkits.Resolve("Wikis")
	if err := deepwiki.Toolkits.Admit(main, run.SearchWikiTool); err == nil {
		t.Error("the code toolkit admits search_wiki; only the query toolkit names a wiki")
	}
	if err := deepwiki.Toolkits.Admit(main, run.SearchCodeTool); err == nil {
		t.Error("the code toolkit admits search_code; only the query toolkit names a wiki")
	}
}

func TestTheWikiSectionToolsNameTheWikiAsAskDoes(t *testing.T) {
	params := run.Params{
		"query":                    "how are notes stored",
		"code_toolkit":             map[string]any{"github_configuration": map[string]any{}, "repository": "acme/notes"},
		"repo_identifier_override": "acme/notes:main",
		"page_key":                 "w/versions/v1/wiki_pages/overview.md",
		"section":                  "storage",
	}
	search := run.ArgumentsFor(run.SearchWikiTool, params)
	read := run.ArgumentsFor(run.ReadWikiPageTool, params)
	for key, want := range map[string]any{"query": "how are notes stored", "k": 8, "repo_identifier_override": "acme/notes:main"} {
		if !jsonEqual(search[key], want) {
			t.Errorf("search_wiki[%s]: got %#v, want %#v", key, search[key], want)
		}
	}
	for key, want := range map[string]any{"page_key": "w/versions/v1/wiki_pages/overview.md", "section": "storage"} {
		if !jsonEqual(read[key], want) {
			t.Errorf("read_wiki_page[%s]: got %#v, want %#v", key, read[key], want)
		}
	}
	for name, arguments := range map[string]map[string]any{"search_wiki": search, "read_wiki_page": read} {
		config, _ := arguments["repo_config"].(map[string]any)
		if config["repository"] != "acme/notes" {
			t.Errorf("%s: repo_config %v", name, arguments["repo_config"])
		}
		if _, ok := arguments["llm_settings"]; !ok {
			t.Errorf("%s: no llm_settings (the wiki's embedding model is reached through them)", name)
		}
	}
	if _, leaked := search["page_key"]; leaked {
		t.Error("search_wiki carries read_wiki_page's arguments")
	}
}

func TestAWikiSectionResultIsOneResponse(t *testing.T) {
	result := map[string]any{
		"success": true, "object_type": "message",
		"data":    "1. <wiki_page: w/versions/v1/wiki_pages/overview.md#storage> — Overview › Storage",
		"results": []any{map[string]any{"page_key": "w/versions/v1/wiki_pages/overview.md"}},
	}
	for _, tool := range []string{run.SearchWikiTool, run.ReadWikiPageTool, run.SearchCodeTool, run.SearchSymbolsTool} {
		objects := run.ComposeResultObjects(tool, result)
		if len(objects) != 1 || objects[0].IsArtifact() || objects[0].Data != result["data"] {
			t.Errorf("%s composed %+v", tool, objects)
		}
	}
}

// Through the runner: a wikis_query invocation reaches the engine tool
// with the referenced Wikis toolkit's repository, and answers its text.
func TestASearchThroughTheQueryToolkitReachesTheEngine(t *testing.T) {
	var got map[string]any
	runner := &run.Runner{
		Egress: spi.ParseEgressPolicy("*"),
		Tools: map[string]run.Tool{run.SearchWikiTool: func(_ context.Context, arguments map[string]any, _ *spi.Context) (map[string]any, error) {
			got = arguments
			return map[string]any{"success": true, "object_type": "message", "data": "Found 1 wiki sections for: storage"}, nil
		}},
	}
	query, _ := deepwiki.Toolkits.Resolve("wikis_query")
	body, err := invokeFamily(t, runner, query, run.SearchWikiTool, map[string]any{
		"configuration": map[string]any{"parameters": map[string]any{
			"wikis_toolkit": map[string]any{"code_toolkit": map[string]any{"github_configuration": map[string]any{}, "repository": "acme/notes"}},
			"llm_settings":  llmSettings,
		}},
		"parameters": map[string]any{"query": "storage", "k": 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	var objects []map[string]any
	if err := json.Unmarshal([]byte(body["result"].(string)), &objects); err != nil {
		t.Fatal(err)
	}
	if len(objects) != 1 || !strings.HasPrefix(objects[0]["data"].(string), "Found 1 wiki sections") {
		t.Fatalf("%v", objects)
	}
	if got["query"] != "storage" || !jsonEqual(got["k"], 3) {
		t.Errorf("the engine got %v", got)
	}
	if config, _ := got["repo_config"].(map[string]any); config["repository"] != "acme/notes" {
		t.Errorf("the engine got repo_config %v", got["repo_config"])
	}
}

// Issue #4015: search_code names the wiki as ask does and carries the
// query and k, nothing of read_wiki_page's.
func TestSearchCodeNamesTheWikiAsAskDoes(t *testing.T) {
	params := run.Params{
		"query":                    "login handler",
		"k":                        3,
		"code_toolkit":             map[string]any{"github_configuration": map[string]any{}, "repository": "acme/notes"},
		"repo_identifier_override": "acme/notes:main",
		"page_key":                 "w/versions/v1/wiki_pages/overview.md",
	}
	arguments := run.ArgumentsFor(run.SearchCodeTool, params)
	for key, want := range map[string]any{"query": "login handler", "k": 3, "repo_identifier_override": "acme/notes:main"} {
		if !jsonEqual(arguments[key], want) {
			t.Errorf("search_code[%s]: got %#v, want %#v", key, arguments[key], want)
		}
	}
	if config, _ := arguments["repo_config"].(map[string]any); config["repository"] != "acme/notes" {
		t.Errorf("search_code: repo_config %v", arguments["repo_config"])
	}
	if _, leaked := arguments["page_key"]; leaked {
		t.Error("search_code carries read_wiki_page's arguments")
	}
	if defaulted := run.ArgumentsFor(run.SearchCodeTool, run.Params{"query": "x"}); !jsonEqual(defaulted["k"], 8) {
		t.Errorf("search_code k default: %v", defaulted["k"])
	}
}

// Issue #3994 L4: search_symbols names the wiki as ask does, defaults k to
// ten (the agents' own tool defaults to twenty) and carries no filters.
func TestTheSymbolSearchNamesTheWikiAndDefaultsKToTen(t *testing.T) {
	params := run.Params{
		"query":                    "router",
		"symbol_type":              "class",
		"code_toolkit":             map[string]any{"github_configuration": map[string]any{}, "repository": "acme/notes"},
		"repo_identifier_override": "acme/notes:main",
	}
	arguments := run.ArgumentsFor(run.SearchSymbolsTool, params)
	for key, want := range map[string]any{"query": "router", "k": 10, "repo_identifier_override": "acme/notes:main"} {
		if !jsonEqual(arguments[key], want) {
			t.Errorf("search_symbols[%s]: got %#v, want %#v", key, arguments[key], want)
		}
	}
	if _, leaked := arguments["symbol_type"]; leaked {
		t.Error("search_symbols forwards a filter the direct tool does not take")
	}
	if _, leaked := arguments["page_key"]; leaked {
		t.Error("search_symbols carries read_wiki_page's arguments")
	}
}

// #3994 R5b: an index read is not a clone. The facade sends it the wiki's
// code toolkit DESCRIBED (no credential, no base URL), so a destination
// derived from it is the repository's owner segment; the runner must not
// put it to the git-host allowlist. Measured on the standalone stack, where
// every palette search answered "the clone destination "acme" is not on the
// git-host allowlist". A generation from the same description is still
// checked, and refused.
func TestIndexReadsAreNotPutToTheCloneAllowlist(t *testing.T) {
	described := map[string]any{"code_toolkit": map[string]any{"github_configuration": map[string]any{}, "repository": "acme/notes"}}
	query, _ := deepwiki.Toolkits.Resolve("wikis_query")
	for _, tool := range []string{run.SearchWikiTool, run.ReadWikiPageTool, run.SearchCodeTool, run.SearchSymbolsTool} {
		called := false
		runner := &run.Runner{
			Egress: spi.ParseEgressPolicy("github.com,*.github.com"),
			Tools: map[string]run.Tool{tool: func(_ context.Context, _ map[string]any, _ *spi.Context) (map[string]any, error) {
				called = true
				return map[string]any{"success": true, "object_type": "message", "data": "ok"}, nil
			}},
		}
		body, err := invokeFamily(t, runner, query, tool, map[string]any{
			"configuration": map[string]any{"parameters": map[string]any{"wikis_toolkit": described, "llm_settings": llmSettings}},
			"parameters":    map[string]any{"query": "storage", "page_key": "w/wiki_pages/overview.md"},
		})
		if err != nil || !called || body["status"] != "Completed" {
			t.Errorf("%s: err %v, reached the engine %v, body %v", tool, err, called, body)
		}
	}
	if !run.IndexReadTools[run.SearchWikiTool] || run.IndexReadTools["generate_wiki"] || run.IndexReadTools["ask"] {
		t.Fatal("only the index reads skip the clone allowlist")
	}
	if _, err := run.CheckEgress(spi.ParseEgressPolicy("github.com,*.github.com"), run.Params(described)); err == nil {
		t.Fatal("a clone from the same description must still be refused")
	}
}
