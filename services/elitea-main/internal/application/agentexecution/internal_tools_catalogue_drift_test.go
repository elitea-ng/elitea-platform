package agentexecution

// The internal-tools catalogue exists in four places that no compiler links:
// the web form's authorable list, this package's forwarding map, the Rust
// runtime's skip-list, and the SQL admission gates. Each layer fails a drift
// differently and none fails loudly at build time: a name added to the web
// form alone makes the resolver return zero rows (every send answers 422); a
// name missing from the Go map refuses the start; a name missing from the
// Rust list refuses the WHOLE profile (its list is a skip-list, so absence is
// a hard refusal, not a skip). This test is the one place that reads all four
// and asserts the documented relationships, so the next catalogue change
// breaks HERE, with the relationship named, instead of in a browser.
//
// The relationships (see currentPlatformInternalTools's own comment):
//   - Go map  = web list − internal_mcp + ask_user (internal_mcp is dropped
//     by the freeze and materialized through the tools projection; ask_user
//     is runtime-authored, not form-authored).
//   - Rust: the web list is exactly PLATFORM_INTERNAL_TOOLS (what the native
//     runtime RECOGNIZES and SKIPS) plus the names it IMPLEMENTS
//     (ASK_USER_TOOL_NAME / SKILLS_BUILDER_TOOL_NAME / PROJECT_CONTEXT_BUILDER_TOOL_NAME,
//     and since the planner / Smart Tools Selection / attachments port
//     PLANNER_TOOL_NAME / LAZY_TOOLS_TOOL_NAME / ATTACHMENTS_TOOL_NAME /
//     SUBAGENTS_TOOL_NAME).
//     A name must be in exactly one of the two: in neither, the runtime
//     refuses the whole profile; in both, it would warn that a tool it is
//     about to run is unavailable.
//   - Every SQL admission list = web list + ask_user, at every gate site.

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
)

const expectedInternalToolsGateSites = 9

func repoRootForCatalogue(t *testing.T) string {
	t.Helper()
	// package dir: services/elitea-main/internal/application/agentexecution
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.work")); err != nil {
		t.Fatalf("repo root %s does not look like the workspace root: %v", root, err)
	}
	return root
}

func readCatalogueFile(t *testing.T, root string, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{root}, parts...)...)
	content, err := os.ReadFile(path) //nolint:gosec // fixed in-repository path
	if err != nil {
		t.Fatalf("the drift gate needs %s: %v", path, err)
	}
	return string(content)
}

func sortedNames(set map[string]bool) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func TestInternalToolsCatalogueAgreesAcrossWebGoRustAndSQL(t *testing.T) {
	t.Parallel()
	root := repoRootForCatalogue(t)

	// The web form's authorable list is the source the product exposes.
	webSource := readCatalogueFile(t, root, "apps", "elitea-web", "src", "features", "agents", "lib", "internalTools.ts")
	webSet := map[string]bool{}
	for _, match := range regexp.MustCompile(`name: '([a-z_]+)'`).FindAllStringSubmatch(webSource, -1) {
		webSet[match[1]] = true
	}
	if len(webSet) < 8 {
		t.Fatalf("parsed only %d names from internalTools.ts (%v) — the `name: '...'` pattern stopped matching, so this gate measured nothing", len(webSet), sortedNames(webSet))
	}
	// Legacy separate builder toggles are retired from the UI toggle list and
	// folded into unified internal_mcp, while retained in backend/SQL compatibility lists.
	legacyInternalToolAliases := map[string]bool{
		"skills_builder":          true,
		"project_context_builder": true,
		// ADR-0073: Smart tools selection left the web list. A stored entry is
		// still accepted, kept and ignored, so every gate keeps the name.
		"lazy_tools_mode": true,
	}
	for legacy := range legacyInternalToolAliases {
		if webSet[legacy] {
			t.Errorf("internalTools.ts must not expose retired toggle %q (unified into internal_mcp)", legacy)
		}
	}

	// Go map = web ∪ legacyInternalToolAliases − internal_mcp + ask_user.
	wantGo := map[string]bool{"ask_user": true}
	for name := range webSet {
		if name != "internal_mcp" {
			wantGo[name] = true
		}
	}
	for name := range legacyInternalToolAliases {
		wantGo[name] = true
	}
	for name := range currentPlatformInternalTools {
		if !wantGo[name] {
			t.Errorf("Go forwards %q, which the web list does not author (and it is not ask_user/legacy alias) — either add it to internalTools.ts or remove it here", name)
		}
	}
	for name := range wantGo {
		if !currentPlatformInternalTools[name] {
			t.Errorf("web/legacy authors %q but currentPlatformInternalTools does not forward it — every agent that toggles it is refused at start", name)
		}
	}

	// Rust: skipped ∪ implemented = web ∪ legacyInternalToolAliases, and disjoint.
	rustSource := readCatalogueFile(t, root, "services", "elitea-worker-rust", "src", "agents", "internal_tools.rs")
	rustBlock := regexp.MustCompile(`(?s)PLATFORM_INTERNAL_TOOLS: &\[&str\] = &\[(.*?)\];`).FindStringSubmatch(rustSource)
	if rustBlock == nil {
		t.Fatal("PLATFORM_INTERNAL_TOOLS not found in internal_tools.rs — the pattern stopped matching, so this gate measured nothing")
	}
	skippedSet := map[string]bool{}
	for _, match := range regexp.MustCompile(`"([a-z_]+)"`).FindAllStringSubmatch(rustBlock[1], -1) {
		skippedSet[match[1]] = true
	}
	// The names the native runtime IMPLEMENTS, read from their own constants
	// rather than restated here — a constant renamed or a tool deleted makes
	// this gate fail with the relationship named, which is the whole point.
	implementedSet := map[string]bool{}
	for _, match := range regexp.MustCompile(
		`(?m)^pub\(crate\) const (?:ASK_USER_TOOL_NAME|SKILLS_BUILDER_TOOL_NAME|PROJECT_CONTEXT_BUILDER_TOOL_NAME|PLANNER_TOOL_NAME|LAZY_TOOLS_TOOL_NAME|ATTACHMENTS_TOOL_NAME|SUBAGENTS_TOOL_NAME): &str = "([a-z_]+)";`,
	).FindAllStringSubmatch(rustSource, -1) {
		implementedSet[match[1]] = true
	}
	if len(implementedSet) != 7 {
		t.Fatalf("parsed %d implemented internal-tool names from internal_tools.rs (%v) — the constant pattern stopped matching, so this half of the gate measured nothing", len(implementedSet), sortedNames(implementedSet))
	}
	// A module Main turns into a toolkit of the frozen tools never reaches the
	// worker (freezeWebSearchModule), so the worker neither implements nor
	// skips it, and a worker built before the module existed stays correct.
	materializedByMain := map[string]bool{webSearchModuleName: true}
	expectedRustSet := map[string]bool{}
	for name := range webSet {
		if !materializedByMain[name] {
			expectedRustSet[name] = true
		}
	}
	for name := range legacyInternalToolAliases {
		expectedRustSet[name] = true
	}
	for name := range expectedRustSet {
		if !skippedSet[name] && !implementedSet[name] {
			t.Errorf("web/legacy authors %q but the native runtime neither implements nor skips it — it refuses the WHOLE profile instead", name)
		}
		if skippedSet[name] && implementedSet[name] {
			t.Errorf("the native runtime both implements and skips %q — the run would warn the tool is unavailable in the same turn it runs", name)
		}
	}
	for name := range skippedSet {
		if !expectedRustSet[name] {
			t.Errorf("Rust skips %q, which neither web nor legacy aliases author — stale entry", name)
		}
	}
	for name := range implementedSet {
		if !expectedRustSet[name] {
			t.Errorf("Rust implements %q, which neither web nor legacy aliases author — the toggle is unreachable", name)
		}
	}

	// Every SQL gate site = web ∪ legacyInternalToolAliases + ask_user.
	wantSQL := map[string]bool{"ask_user": true}
	for name := range expectedRustSet {
		wantSQL[name] = true
	}
	for name := range materializedByMain {
		wantSQL[name] = true
	}
	sqlSource := readCatalogueFile(t, root, "services", "elitea-main", "internal", "db", "queries", "agent_chat.sql")
	// Line comments go first: the gate sites carry explanatory comments whose
	// own parentheses would otherwise stop the list match early.
	sqlSource = regexp.MustCompile(`(?m)--[^\n]*`).ReplaceAllString(sqlSource, "")
	sites := regexp.MustCompile(`(?s)NOT IN \(([^)]*?'ask_user'[^)]*?)\)`).FindAllStringSubmatch(sqlSource, -1)
	if len(sites) != expectedInternalToolsGateSites {
		t.Fatalf("found %d internal-tools gate sites in agent_chat.sql, want %d — a site was added or removed; update the count AND make the new site carry the full catalogue", len(sites), expectedInternalToolsGateSites)
	}
	for index, site := range sites {
		siteSet := map[string]bool{}
		for _, match := range regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(site[1], -1) {
			siteSet[match[1]] = true
		}
		for name := range wantSQL {
			if !siteSet[name] {
				t.Errorf("SQL gate site %d lacks %q — the resolver answers zero rows for any version that toggles it (the 422 class this catalogue widening fixed)", index+1, name)
			}
		}
		for name := range siteSet {
			if !wantSQL[name] {
				t.Errorf("SQL gate site %d admits %q, which neither the web list nor ask_user names", index+1, name)
			}
		}
	}
}

// ADR-0073, story 4812: every module of the agent page that binds tools can be
// kept ready, and the one list of them is the worker's (`MODULE_TOOLSETS`),
// whose test keeps module_definitions.json equal to it. This test reads the
// web list: a module of the page is either sized there or named below with the
// reason it has nothing to keep ready. A new module fails here until one of
// the two is true, so the page never offers a module with no estimate and
// never silently lacks the switch.
func TestEveryModuleOfTheAgentPageCanBeKeptReadyOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	root := repoRootForCatalogue(t)
	webSource := readCatalogueFile(t, root, "apps", "elitea-web", "src", "features", "agents", "lib", "internalTools.ts")
	noTools := map[string]string{
		"swarm":             "the worker skips it with a notice and binds no tool",
		"internal_mcp":      "the worker skips it with a notice and binds no tool under that name",
		webSearchModuleName: "Main turns it into a `web` toolkit when the run starts; the worker's module table does not know it, so it has no module size and no Keep ready switch",
	}
	sized := keepready.ModuleBytes()
	seen := 0
	for _, match := range regexp.MustCompile(`name: '([a-z_]+)'`).FindAllStringSubmatch(webSource, -1) {
		name := match[1]
		seen++
		_, isSized := sized[name]
		reason, excused := noTools[name]
		switch {
		case isSized && excused:
			t.Errorf("%s is sized and also excused (%s): drop one", name, reason)
		case !isSized && !excused:
			t.Errorf("the page offers the module %q with no size in module_definitions.json and no reason it binds no tool", name)
		}
	}
	if seen < 8 {
		t.Fatalf("parsed only %d modules from internalTools.ts: the pattern stopped matching", seen)
	}
	for name := range noTools {
		if !regexp.MustCompile(`name: '` + name + `'`).MatchString(webSource) {
			t.Errorf("%s is excused but is no longer a module of the page: drop it from the list", name)
		}
	}
}
