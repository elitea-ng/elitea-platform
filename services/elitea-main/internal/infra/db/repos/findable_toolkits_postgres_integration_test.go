package repos

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcatalogue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
)

type workerOf []string

func (w workerOf) SupportsToolkitType(toolkitType, _ string) (bool, string) {
	return slices.Contains(w, toolkitType), ""
}

type blockedTools map[string][]string

func (b blockedTools) GuardrailPolicy(context.Context) (guardrails.Policy, error) {
	return guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: b}), nil
}

// withToolkits gives the world the toolkit rule over the real stores, and no
// other item than the toolkits seeded after it.
func (w *findableWorld) withToolkits(governed bool, suspended ...safety.Suspension) {
	w.t.Helper()
	rules := toolkitRulesOver(w.t, w.pool, governed, suspended...)
	w.repo.WithToolkitRules(rules)
	w.probe.WithToolkitRules(rules)
}

func toolkitRulesOver(t *testing.T, pool *pgxpool.Pool, governed bool, suspended ...safety.Suspension) *chatdiscoveryapp.ToolkitRules {
	t.Helper()
	connectors, _, err := ComposeConnectorGate(pool, false)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := NewRunGovernance(pool)
	if err != nil {
		t.Fatal(err)
	}
	return chatdiscoveryapp.NewToolkitRules(chatdiscoveryapp.ToolkitSources{
		Worker: workerOf{"jira", "github", "mcp", "memory", "web", "wikis_query"}, Guardrails: blockedTools{"github": {"create_branch"}},
		Types: toolkitcatalogue.NewStore(pool), Connectors: connectors, Suspensions: fixedSuspensions{active: suspended}, Runs: runs,
		GovernedNow: func(context.Context) bool { return governed },
	})
}

func (w *findableWorld) toolkit(number uint64, toolkitType, name, description, settings, meta string) objectids.ObjectID {
	w.t.Helper()
	w.exec(`INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, type, name, description, settings, owner_id, author_id, meta, created_at)
VALUES ($1, $2, $3, $4, $5::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000011', $6::jsonb, now() AT TIME ZONE 'utc')`,
		on(number), toolkitType, name, description, settings, meta)
	return on(number)
}

func (w *findableWorld) searchToolkits(ctx context.Context, mode chatdiscovery.Mode, query string) agentexecutionapp.SearchCapabilitiesOutcome {
	w.t.Helper()
	out, err := w.repo.SearchCapabilities(ctx, agentexecutionapp.SearchCapabilitiesRequest{
		ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Query: query,
		Kinds: []string{"agent", "pipeline", "toolkit"}, Limit: agentexecutionapp.GovernedSearchRows, Mode: mode,
	})
	if err != nil {
		w.t.Fatalf("search %q: %v", query, err)
	}
	return out
}

func toolkitNames(entries []agentexecutionapp.CapabilityEntry) []string {
	names := []string{}
	for _, entry := range entries {
		if entry.Kind == "toolkit" {
			names = append(names, entry.Name)
		}
	}
	slices.Sort(names)
	return names
}

const secretSettings = `{"selected_tools": ["get_issue", "get_commits", "create_branch", "create_issue"], "url": "https://desk.invalid/private", "token": "redacted-test-credential", "github_configuration": {"elitea_title": "Team credential"}}`

// The list, the search, the names of a search without a result, the
// description and the probe agree on every toolkit, and no launch takes one.
func TestPostgresEveryPartOfDiscoveryFindsTheSameToolkits(t *testing.T) {
	w := newFindableWorld(t)
	w.seed(7000, findableCase{versions: []seededVersion{{"base", "draft", isOff}}, recorded: -1})
	w.exec(`DELETE FROM p_00000000000000000000000000000001.entity_tool_mapping`)
	w.exec(`DELETE FROM p_00000000000000000000000000000001.elitea_tools`)
	const switchedOn, switchedOff = `{"discovery_off": false}`, `{"discovery_off": true}`
	type seeded struct {
		name string
		id   objectids.ObjectID
		want bool
	}
	var all []seeded
	for i, c := range []struct {
		name, toolkitType, settings, meta string
		want                              bool
	}{
		{"Desk alpha", "github", secretSettings, `{}`, true},
		{"Desk beta", "github", `{"selected_tools": ["get_issue"]}`, switchedOn, true},
		{"Desk open", "jira", `{}`, `{}`, true},
		{"Desk off", "github", `{"selected_tools": ["get_issue"]}`, switchedOff, false},
		{"Desk blocked", "github", `{"selected_tools": ["create_branch"]}`, `{}`, false},
		{"Desk memory", "memory", `{}`, switchedOn, false},
		{"Desk web", "web", `{}`, switchedOn, false},
		{"Desk unbuilt", "unknown", `{}`, switchedOn, false},
		{"Desk agent", "application", `{}`, `{}`, false},
		{"Desk server", "mcp", `{"url": "https://server.invalid/mcp"}`, `{}`, false},
		{"Desk server on", "mcp", `{"url": "https://server.invalid/mcp"}`, switchedOn, true},
		{"Desk marked", "jira", `{}`, `{"mcp": true}`, false},
		{"Desk wiki", "wikis_query", `{}`, `{}`, true},
		{"Desk wiki that only asks", "wikis_query", `{"selected_tools": ["ask", "deep_research"]}`, `{}`, false},
	} {
		id := w.toolkit(uint64(8000+i), c.toolkitType, c.name, "Ships the translations of letters.", c.settings, c.meta)
		all = append(all, seeded{c.name, id, c.want})
	}
	check := func(ctx context.Context, label string, mode chatdiscovery.Mode, none bool) {
		t.Helper()
		want := []string{}
		for _, toolkit := range all {
			if toolkit.want && !none {
				want = append(want, toolkit.name)
			}
		}
		slices.Sort(want)
		entries, err := w.repo.ListFindableCapabilities(ctx, pn(1), objectids.UserIDFromTestNumber(11), mode)
		if got := toolkitNames(entries); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: listed %q, %v; want %q", label, got, err, want)
		}
		for _, query := range []string{"desk", "", "desks"} {
			out := w.searchToolkits(ctx, mode, query)
			if got := toolkitNames(out.Items); !slices.Equal(got, want) {
				t.Errorf("%s: search %q found %q, want %q", label, query, got, want)
			}
		}
		if out := w.searchToolkits(ctx, mode, "nothingmatches"); out.ProjectItems != len(want) {
			t.Errorf("%s: the names are %q", label, out.ProjectNames)
		}
		if findable, err := w.probe.ProjectHasFindable(ctx, pn(1), mode); err != nil || findable != (len(want) > 0) {
			t.Errorf("%s: something to find = %v, %v", label, findable, err)
		}
		for _, toolkit := range all {
			for _, version := range []objectids.ObjectID{{}, toolkit.id} {
				out, err := w.repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
					ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "toolkit", ID: toolkit.id, VersionID: version, Mode: mode,
				})
				if found := toolkit.want && !none && !version.Valid(); found && (err != nil || out.Name != toolkit.name) || !found && !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
					t.Errorf("%s: described %s, version %v, as %+v, %v", label, toolkit.name, version, out, err)
				}
			}
			for _, kind := range []string{"agent", "toolkit"} {
				if _, err := w.repo.AdmitDelegatedLaunch(ctx, agentexecutionapp.AdmitDelegatedLaunchRequest{
					ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), ParentExecutionID: "exec-orch-it-1", ParentGeneration: 1,
					Kind: kind, ID: toolkit.id, Mode: mode,
				}); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
					t.Errorf("%s: launch of %s as %s = %v", label, toolkit.name, kind, err)
				}
			}
		}
	}
	ctx := t.Context()
	w.withToolkits(false)
	check(ctx, "governed_toolkits", chatdiscovery.ModeGovernedToolkits, false)
	check(ctx, "governed", chatdiscovery.ModeGoverned, true)

	// What the model reads of the first toolkit: counts are the selected tools
	// without the blocked one, and no setting is in any text.
	entries, err := w.repo.ListFindableCapabilities(ctx, pn(1), objectids.UserIDFromTestNumber(11), chatdiscovery.ModeGovernedToolkits)
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE p_00000000000000000000000000000001.elitea_tools SET description = '' WHERE id = $1`, all[0].id)
	after, err := w.repo.ListFindableCapabilities(ctx, pn(1), objectids.UserIDFromTestNumber(11), chatdiscovery.ModeGovernedToolkits)
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string][2]string{}
	for i := range entries {
		lines[entries[i].Name] = [2]string{entries[i].Summary, after[i].Summary}
	}
	if lines["Desk alpha"] != [2]string{"Ships the translations of letters.", "3 tools, 2 only read"} || lines["Desk server on"] != [2]string{} {
		t.Errorf("lines = %q", lines)
	}
	out, err := w.repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "toolkit", ID: all[0].id, Mode: chatdiscovery.ModeGovernedToolkits,
	})
	if want := `{"name":"Desk alpha","toolkit_type":"github","tool_groups":[{"group":"only read","count":2,"tools":["get_issue","get_commits"]},{"group":"change something","count":1,"tools":["create_issue"]}]}`; err != nil || string(out.SpecJSON) != want {
		t.Errorf("description = %s, %v", out.SpecJSON, err)
	}
	// A wiki with nothing selected offers what it reads, and no tool that calls a
	// model of its own.
	wiki := slices.IndexFunc(all, func(toolkit seeded) bool { return toolkit.name == "Desk wiki" })
	out, err = w.repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "toolkit", ID: all[wiki].id, Mode: chatdiscovery.ModeGovernedToolkits,
	})
	if spec := string(out.SpecJSON); err != nil || !strings.Contains(spec, `"search_wiki"`) || !strings.Contains(spec, `"read_wiki_page"`) ||
		strings.Contains(spec, `"ask"`) || strings.Contains(spec, `"deep_research"`) {
		t.Errorf("the wiki is described as %s, %v", spec, err)
	}
	for _, row := range w.searchToolkits(ctx, chatdiscovery.ModeGovernedToolkits, "translations").Items {
		if strings.Contains(row.Name, "server") {
			t.Error("the text of an MCP toolkit was searched")
		}
	}

	w.withToolkits(true)
	check(ctx, "new runs are governed", chatdiscovery.ModeGovernedToolkits, true)
	check(auth.ContextWithRunExecution(ctx, "exec-orch-it-1"), "a run that is not governed", chatdiscovery.ModeGovernedToolkits, false)
	w.withToolkits(false, safety.Suspension{Target: safety.Target{Scope: safety.ScopeProject, ProjectID: pn(1)}})
	check(ctx, "a stopped project", chatdiscovery.ModeGovernedToolkits, true)
}

// A folder that hides a toolkit from a person hides it in every part.
func TestPostgresAHiddenFolderHidesAToolkitFromDiscovery(t *testing.T) {
	w := newFindableWorld(t)
	w.seed(7000, findableCase{versions: []seededVersion{{"base", "draft", isOff}}, recorded: -1})
	w.exec(`DELETE FROM p_00000000000000000000000000000001.entity_tool_mapping`)
	w.exec(`DELETE FROM p_00000000000000000000000000000001.elitea_tools`)
	w.withToolkits(false)
	hidden := w.toolkit(8000, "github", "Desk hidden", "", `{}`, `{}`)
	w.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL)`)
	w.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL)`)
	w.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL)`)
	w.exec(`INSERT INTO p_00000000000000000000000000000001.social_folder_items (id, folder_id, entity, entity_id) VALUES (1, 1, 'toolkit', $1)`, hidden)
	w.exec(`INSERT INTO p_00000000000000000000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (1, 1, '00000000-0000-0000-0000-000000000011', 'no_access')`)
	mode := chatdiscovery.ModeGovernedToolkits
	for person, want := range map[uint64]int{11: 0, 12: 1} {
		entries, err := w.repo.ListFindableCapabilities(t.Context(), pn(1), objectids.UserIDFromTestNumber(person), mode)
		if err != nil || len(toolkitNames(entries)) != want {
			t.Errorf("person %d sees %v, %v; want %d", person, entries, err, want)
		}
	}
	if out := w.searchToolkits(t.Context(), mode, "desk"); len(out.Items) != 0 || out.ProjectItems != 0 {
		t.Errorf("found %+v", out)
	}
	if _, err := w.repo.DescribeCapability(t.Context(), agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "toolkit", ID: hidden, Mode: mode,
	}); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Errorf("describe = %v", err)
	}
}
