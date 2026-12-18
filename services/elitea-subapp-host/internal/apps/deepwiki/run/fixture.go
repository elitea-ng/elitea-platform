package run

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

// The fixture runner: the real composition and upload over canned results.
// RUNNER=fixture is for a stack that must exercise the whole generate →
// land → read path — the facade's credential and callback handling, this
// host's composition and upload, the bucket, the wiki browser — without the
// analysis engine, a git host or a model. The browser journeys run against
// it. What is canned is only what the engine would have computed; the wiki
// is deterministic and derived from the request, so a test can predict the
// keys that land: {owner}--{repo}--{branch}/…. One page carries a mermaid
// block that does not parse, on purpose — it is what the quick-fix journey
// repairs.

// Steps is what each fixture tool emits before it answers, in order, down
// the PROGRESS channel (`thinking`). Most entries are progress text and the
// UI's thinking log renders them verbatim; deep_research's second entry is
// a STRUCTURED EVENT instead — see ResearchTodos. The answer itself goes
// down the token channel afterwards — see StreamedAnswerKey.
var Steps = map[string][]string{
	"generate_wiki": {"Cloning the repository", "Indexing 12 files", "Planning the wiki structure", "Writing 3 pages", "Assembling the manifest"},
	"ask":           {"Searching the wiki index", "Composing the answer"},
	"deep_research": {"Planning the research", TodoUpdateEvent(ResearchTodos), "Reading the relevant pages", "Writing the report"},
}

// ResearchTodos is the plan a fixture deep_research run publishes.
//
// WHY THE FIXTURE HAS ONE AT ALL. The browser's research panel
// (ResearchTodosPanel) renders whatever the run's `todo_update` events
// carry, and it renders NOTHING when there are none — correct for `ask`, and
// indistinguishable from a panel that is wired up wrong. Until this list
// existed no end-to-end test could tell those two apart, so the panel
// shipped with unit tests and no journey. DWIKI-012b is that journey, and
// this is what it asserts against.
//
// THE SHAPE IS THE ENGINE'S, as the browser receives it. The real path is
// TodoListMiddleware → the research engine's `todo_update` →
// `[TODO_UPDATE] …` on the worker's stdout → tool_operations.py's
// normalisation into `{id, title, description, status}`. Emitting the
// pre-normalisation `content` key instead would render as "Untitled step"
// and pin the wrong contract.
var ResearchTodos = []map[string]any{
	{"id": 1, "title": "Plan the research", "description": "", "status": "completed"},
	{"id": 2, "title": "Read the relevant pages", "description": "", "status": "in_progress"},
	{"id": 3, "title": "Write the report", "description": "", "status": "pending"},
}

// TodoUpdateEvent is a todo list wrapped in the thinking message the browser
// reads it out of. The chat reducer looks for `{event, data}` JSON in the
// event text and routes `todo_update` to the research panel; text it cannot
// parse falls through to the thinking log as a log line, so a mis-shaped
// envelope here degrades silently rather than failing.
func TodoUpdateEvent(todos []map[string]any) string {
	event, _ := json.Marshal(map[string]any{"event": "todo_update", "data": map[string]any{"items": todos}})
	return string(event)
}

// StreamedAnswerKey names, per tool, which key of the canned result holds
// the ANSWER — and therefore what the fixture streams down the token
// channel (issue #701). generate_wiki is absent on purpose: it produces a
// wiki, not an answer, and its result string ("Wiki generated: 3 pages") is
// a status line no reader waits on.
//
// The Python fixture runner (fixture_runner.py, STREAMED_ANSWER_KEY) carries
// the same table. The E2E stack runs this one and the standalone stack runs
// that one, and the streaming journey must pass on both.
var StreamedAnswerKey = map[string]string{"ask": "answer", "deep_research": "report"}

// StreamFragments is how many fragments one fixture answer is cut into.
//
// More than one, because a single fragment cannot tell a reader that shows
// the whole answer at once from one that streams. Small, because every
// fragment is paced like a progress step and the browser journeys wait for
// the run to finish.
const StreamFragments = 3

// AnswerFragments cuts one answer into StreamFragments pieces that JOIN BACK
// to it exactly — in order, with no separator, which is the rule the token
// channel states. A test can therefore assert the concatenation against the
// answer the tool returns rather than against a copy of it.
func AnswerFragments(answer string) []string {
	if answer == "" {
		return nil
	}
	// Runes, not bytes: a fragment that cut a multi-byte character in half
	// would arrive as a replacement character in the browser and the join
	// would no longer equal the answer.
	runes := []rune(answer)
	size := (len(runes) + StreamFragments - 1) / StreamFragments
	fragments := make([]string, 0, StreamFragments)
	for start := 0; start < len(runes); start += size {
		end := start + size
		if end > len(runes) {
			end = len(runes)
		}
		fragments = append(fragments, string(runes[start:end]))
	}
	return fragments
}

// BrokenMermaidPage is the page the quick-fix journey repairs.
const BrokenMermaidPage = "# Request flow\n\nThe diagram below is deliberately broken: the fixture exists so the quick fix\nhas something to repair.\n\n```mermaid\ngraph TD\n  A[Client] -->\n```\n\nAfter the diagram.\n"

// WikiIDFor is the canonical {owner}--{repo}--{branch} the engine derives.
//
// An ARTIFACT FOLDER has ONE wiki id, the one its generation files it under:
// ArtifactWikiID, `artifact--{bucket}--{prefix segments}--{branch}`. Every
// reader (the fixture runner, the context paths, the browser, the engine's
// own ask) derives that id. A git repository is unchanged.
func WikiIDFor(repoConfig map[string]any, branch string) string {
	repository := str(repoConfig["repository"])
	if repository == "" {
		repository = str(object(repoConfig["provider_config"])["repository"])
	}
	if source, ok := ParseArtifactRepository(repository); ok {
		return ArtifactWikiID(source, branch)
	}
	repository = DisplayRepositoryFor(repoConfig)
	if repository == "" {
		repository = "fixture/repository"
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		branch = "main"
	}
	return strings.ReplaceAll(repository, "/", "--") + "--" + branch
}

// FixtureTools is the canned tool table.
func FixtureTools(step time.Duration) map[string]Tool {
	paced := func(name string, tool func(arguments map[string]any) map[string]any) Tool {
		return func(ctx context.Context, arguments map[string]any, tc *spi.Context) (map[string]any, error) {
			for _, progress := range Steps[name] {
				// The checkpoint is what makes Stop work mid-run: a cancelled
				// invocation returns here instead of finishing and uploading.
				if err := tc.Checkpoint(); err != nil {
					return nil, err
				}
				if err := tc.Thinking(ctx, progress); err != nil {
					return nil, err
				}
				if step > 0 {
					select {
					case <-time.After(step):
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
			}
			result := tool(arguments)
			// The answer is streamed AFTER it is computed, so what the
			// tokens carry is the answer itself rather than a second copy
			// that could drift from it. The real engine streams while it
			// writes; what every consumer downstream depends on — the
			// fragments arrive in order, join to the answer, and stop when
			// the invocation completes — is the same either way.
			if key, streamed := StreamedAnswerKey[name]; streamed {
				for _, fragment := range AnswerFragments(str(result[key])) {
					if err := tc.Checkpoint(); err != nil {
						return nil, err
					}
					if err := tc.Token(ctx, fragment); err != nil {
						return nil, err
					}
					if step > 0 {
						select {
						case <-time.After(step):
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
				}
			}
			return result, nil
		}
	}
	return map[string]Tool{
		"generate_wiki":   paced("generate_wiki", fixtureGenerateWiki),
		"ask":             paced("ask", fixtureAsk),
		"deep_research":   paced("deep_research", fixtureDeepResearch),
		ResolveWikiTool:   paced(ResolveWikiTool, fixtureResolveWiki),
		SearchWikiTool:    paced(SearchWikiTool, fixtureSearchWiki),
		ReadWikiPageTool:  paced(ReadWikiPageTool, fixtureReadWikiPage),
		SearchCodeTool:    paced(SearchCodeTool, fixtureSearchCode),
		SearchSymbolsTool: paced(SearchSymbolsTool, fixtureSearchSymbols),
		ReadSourceTool:    paced(ReadSourceTool, fixtureReadSource),
		GeneratePageTool:  paced(GeneratePageTool, fixtureGeneratePage),
	}
}

// FixtureCommit is the commit the fixture wiki names (#3994 L1); the engine
// fixture's FIXTURE_COMMIT.
const FixtureCommit = "0123456789abcdef0123456789abcdef01234567"

// FixtureStoragePage cites code, so the reader's code peek has a range to
// open (#3994 L1); the engine fixture's STORAGE_PAGE.
const FixtureStoragePage = "# Storage\n\nObjects live in the `wiki-artifacts` bucket, one key per page. The upload is in <code_source: src/storage.py:L3-L5>.\n"

// fixtureReadSource is the engine fixture's read_source (#3994 L1): the
// requested lines, numbered, from twelve canned ones.
func fixtureReadSource(arguments map[string]any) map[string]any {
	path := str(arguments["path"])
	return map[string]any{
		"success":     true,
		"object_type": "message",
		"data":        path + " (fixture source)",
		"source": map[string]any{
			"path": path, "commit": FixtureCommit,
			"start_line": 1, "end_line": 1, "first_line": 1, "last_line": 1,
			"total_lines": 1, "truncated": false, "lines": []any{"line 1 of the fixture source"},
		},
	}
}

// fixtureGeneratePage is the engine fixture's generate_page (#3994 L7): the
// page under its own key, written again.
func fixtureGeneratePage(arguments map[string]any) map[string]any {
	key := str(arguments["page_key"])
	return map[string]any{
		"success": true,
		"result":  "Regenerated the page",
		"artifacts": []any{map[string]any{
			"name": key, "type": "text/markdown", "data": "# Storage\n\nRegenerated by the fixture runner.\n",
		}},
		"page":   map[string]any{"key": key, "status": "ok"},
		"errors": []any{},
	}
}

// fixtureWikiPage is the fixture's one indexed wiki page.
const fixtureWikiPage = "wiki_pages/overview/getting-started.md"

// fixtureSearchWiki is one hit on the fixture's one page, with the marker
// an answer cites it by; the engine's fixture runner answers the same.
func fixtureSearchWiki(arguments map[string]any) map[string]any {
	marker := "<wiki_page: " + fixtureWikiPage + "#getting-started>"
	return map[string]any{
		"success":     true,
		"object_type": "message",
		"data":        "Found 1 wiki sections for: " + str(arguments["query"]) + "\n\n1. " + marker + " \u2014 Getting started (score 1.0000)\n   Fixture section.",
	}
}

// fixtureSearchCode is one hit in the fixture's one file, in the text the
// engine's search_codebase answers; the engine's fixture runner answers the
// same (issue #4015).
func fixtureSearchCode(arguments map[string]any) map[string]any {
	return map[string]any{
		"success":     true,
		"object_type": "message",
		"data": "## Search Results for: " + str(arguments["query"]) + "\n\nFound 1 relevant items:\n\n" +
			"### [1] README.md (unified_db_fts)\n**Symbol:** `README` (document)\n**Lines:** 1-3\n\n```\n# Fixture\n```\n",
	}
}

// fixtureSearchSymbols is the fixture's one symbol (issue #3994 L4); the
// engine's fixture answers the same text.
func fixtureSearchSymbols(arguments map[string]any) map[string]any {
	return map[string]any{
		"success":     true,
		"object_type": "message",
		"data":        "Found 1 symbols for: " + str(arguments["query"]) + "\n\n1. `Router` (class) <code_source: internal/api/router.go:L12-L40> [2 refs] \u2014 Wires every route.",
	}
}

// fixtureReadWikiPage is the fixture's one page.
func fixtureReadWikiPage(arguments map[string]any) map[string]any {
	return map[string]any{
		"success":     true,
		"object_type": "message",
		"data":        "## Wiki page <wiki_page: " + str(arguments["page_key"]) + "> \u2014 Getting started\n\n# Getting started\n\nFixture section.\n",
	}
}

// fixtureResolveWiki stands in for the engine's LLM resolver, and it is
// deliberately the ONLY canned part of the wiki_query family: the registry
// read, the entry lookup, the repo_config, the delete — all of that runs
// against the real bucket even under RUNNER=fixture, because those are the
// steps a fixture that canned them would stop proving anything about.
//
// The match is word overlap between the question and each candidate's id
// and title, which is what the model is being asked for and is decidable
// without one. No overlap and more than one candidate is "NONE", the same
// answer the real resolver gives when it cannot choose.
func fixtureResolveWiki(arguments map[string]any) map[string]any {
	question := strings.ToLower(str(arguments["question"]))
	candidates, _ := arguments["wikis"].([]any)
	best, bestScore := "", 0
	for _, raw := range candidates {
		candidate := object(raw)
		id := str(candidate["wiki_id"])
		score := 0
		for _, word := range strings.FieldsFunc(strings.ToLower(id+" "+str(candidate["wiki_title"])), func(r rune) bool {
			return r == '-' || r == '_' || r == '/' || r == ' ' || r == '.'
		}) {
			if len(word) >= 3 && strings.Contains(question, word) {
				score++
			}
		}
		if score > bestScore {
			best, bestScore = id, score
		}
	}
	if best == "" && len(candidates) == 1 {
		best = str(object(candidates[0])["wiki_id"])
	}
	if best == "" {
		return map[string]any{"success": true, "wiki_id": "NONE"}
	}
	return map[string]any{"success": true, "wiki_id": best}
}

func fixtureGenerateWiki(arguments map[string]any) map[string]any {
	query := str(arguments["query"])
	branch := str(firstTruthy(arguments["active_branch"], "main"))
	repoConfig := object(arguments["repo_config"])
	wikiID := WikiIDFor(repoConfig, branch)
	// Read from the repo_config, not reversed out of the wiki id: an artifact
	// folder's name holds a `/` of its own, and reversing every `--` back to a
	// `/` would rebuild a path that never existed.
	repository := DisplayRepositoryFor(repoConfig)
	if repository == "" {
		repository = "fixture/repository"
	}
	providerType := str(firstTruthy(repoConfig["provider_type"], "github"))
	pageKeys := []string{
		"wiki_pages/overview/getting-started.md",
		"wiki_pages/architecture/request-flow.md",
		"wiki_pages/components/storage.md",
	}
	pages := map[string]string{
		pageKeys[0]: fmt.Sprintf("# Getting started\n\nGenerated by the fixture runner for `%s` in answer to: %s\n", repository, query),
		pageKeys[1]: BrokenMermaidPage,
		pageKeys[2]: FixtureStoragePage,
	}
	title := repository[strings.LastIndex(repository, "/")+1:] + " wiki"
	manifest, _ := json.MarshalIndent(map[string]any{
		"schema_version":            1,
		"wiki_id":                   wikiID,
		"wiki_title":                title,
		"description":               "Generated by the DeepWiki fixture runner.",
		"wiki_version_id":           "fixture-1",
		"created_at":                "2026-01-01T00:00:00Z",
		"canonical_repo_identifier": repository,
		"repository":                repository,
		"branch":                    branch,
		"provider_type":             providerType,
		"pages":                     pageKeys,
		// #3994: the commit a code citation is read at, and a plan (the
		// structure the run uploads), which makes a page regenerable. The
		// engine fixture writes the same (native_engine_test.go).
		"commit_hash": FixtureCommit,
		"plan_key":    wikiID + "/analysis/wiki_structure_fixture.json",
	}, "", "  ")
	structure, _ := json.MarshalIndent(map[string]any{
		"title": title,
		"sections": []map[string]any{
			{"title": "Overview", "pages": []string{pageKeys[0]}},
			{"title": "Architecture", "pages": []string{pageKeys[1]}},
			{"title": "Components", "pages": []string{pageKeys[2]}},
		},
	}, "", "  ")
	artifacts := []any{
		map[string]any{"name": wikiID + "/analysis/wiki_structure_fixture.json", "type": "application/json", "data": string(structure)},
	}
	for _, key := range pageKeys {
		artifacts = append(artifacts, map[string]any{"name": wikiID + "/" + key, "type": "text/markdown", "data": pages[key]})
	}
	artifacts = append(artifacts, map[string]any{"name": wikiID + "/wiki_manifest_fixture-1.json", "type": "application/json", "data": string(manifest)})
	return map[string]any{
		"success":            true,
		"result":             fmt.Sprintf("Wiki generated: %d pages", len(pageKeys)),
		"wiki_id":            wikiID,
		"artifacts":          artifacts,
		"repository_context": fmt.Sprintf("repository: %s\nbranch: %s\nfiles: 12\n", repository, branch),
	}
}

func fixtureAsk(arguments map[string]any) map[string]any {
	return map[string]any{
		"success": true,
		"answer":  "Fixture answer to: " + str(arguments["question"]),
		"sources": []any{
			map[string]any{"source": "wiki_pages/overview/getting-started.md"},
			map[string]any{"source": "wiki_pages/components/storage.md"},
		},
	}
}

func fixtureDeepResearch(arguments map[string]any) map[string]any {
	researchType := str(firstTruthy(arguments["research_type"], "general"))
	return map[string]any{
		"success": true,
		"report":  fmt.Sprintf("# Research report (%s)\n\nQuestion: %s\n\nFindings: fixture.\n", researchType, str(arguments["question"])),
	}
}

// NewFixtureRunner is the fixture table under the shared runner, pacing
// its progress by step, with the egress policy and the callback CA from
// the host's settings.
func NewFixtureRunner(settings spi.Settings, step time.Duration) *Runner {
	transport := ArtifactClientFrom(settings.Callback())
	canned := FixtureTools(step)
	tools := map[string]Tool{}
	for name, tool := range canned {
		if name == ResolveWikiTool {
			continue
		}
		tools[name] = tool
	}
	// The wiki_query family reads and deletes the REAL bucket here too. The
	// fixture runner exists to prove the whole generate → land → read path
	// without an engine; a canned list_wikis would list wikis the bucket
	// does not hold, and a canned delete_wiki would report a deletion that
	// never happened — which is the one thing the browser journeys check.
	for name, tool := range WikiQueryTools(transport, WikiQueryDeps{
		Resolve:      canned[ResolveWikiTool],
		Ask:          canned["ask"],
		DeepResearch: canned["deep_research"],
	}) {
		tools[name] = tool
	}
	return &Runner{
		RunnerName: "fixture",
		Tools:      tools,
		Egress:     spi.ParseEgressPolicy(settings.GitAllowlist),
		Artifacts:  transport,
		// The fixture builds no search index, so a project's index deletion
		// truthfully removes nothing. Answering it (rather than refusing as
		// an engine-less host) lets elitea-main's project deprovisioning
		// complete against a fixture host; the wiki artifacts themselves are
		// purged by the platform's own project deletion.
		deleteProject: fixtureDeleteProjectWikis,
	}
}

// fixtureDeleteProjectWikis is delete_project_wikis on a host with no index:
// no live builds, no stale builds, no wikis.
func fixtureDeleteProjectWikis(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
	return map[string]any{"success": true, "live_builds": 0, "builds": 0, "per_wiki": []any{}}, nil
}
