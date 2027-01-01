package repos

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

// findableCase is one item of the project: its versions, oldest first, and what
// each part of Auto-discovery must make of it.
type findableCase struct {
	name     string
	versions []seededVersion
	// recorded is the position of the recorded default version, -1 for none.
	recorded int
	change   string // one more statement; $1 is the item
	stopped  bool
	// want is the position of the version that can be found, -1 for none.
	want int
	// legacy is the position of the version that legacy lists and starts.
	legacy int
}

type seededVersion struct{ name, status, meta string }

const isOff = `{"discovery_off": true}`

var findableCases = []findableCase{
	{name: "the recorded default version", versions: []seededVersion{{"base", "draft", "{}"}, {"v2", "draft", "{}"}, {"v3", "draft", "{}"}}, recorded: 1, want: 1, legacy: 2},
	{name: "a published default version", versions: []seededVersion{{"base", "draft", "{}"}, {"v2", "published", "{}"}}, recorded: 1, want: 1, legacy: 1},
	{name: "no recorded default version", versions: []seededVersion{{"base", "draft", "{}"}, {"latest", "draft", "{}"}}, recorded: -1, want: 0, legacy: 1},
	{name: "a recorded default version that is gone", versions: []seededVersion{{"base", "draft", "{}"}, {"v2", "draft", "{}"}}, recorded: 7, want: 0, legacy: 1},
	{name: "only drafts beside no default version", versions: []seededVersion{{"latest", "draft", "{}"}, {"v2", "draft", "{}"}}, recorded: -1, want: -1, legacy: 0},
	{name: "switched off on the default version", versions: []seededVersion{{"base", "draft", "{}"}, {"v2", "draft", isOff}, {"v3", "draft", "{}"}}, recorded: 1, want: -1, legacy: 2},
	{name: "switched off on another version", versions: []seededVersion{{"base", "draft", isOff}, {"v2", "draft", "{}"}}, recorded: 1, want: 1, legacy: 1},
	{name: "retired", versions: []seededVersion{{"base", "draft", "{}"}}, recorded: -1, want: -1, legacy: 0, change: `
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, lifecycle_state, retired_at, reinstate_until, purge_after)
VALUES ('00000000-0000-0000-0000-000000000001', $1, 'retired', now(), now() + interval '1 day', now() + interval '2 days')`},
	{name: "stopped", versions: []seededVersion{{"base", "draft", "{}"}}, recorded: -1, stopped: true, want: -1, legacy: -1},
	{name: "from another project", versions: []seededVersion{{"base", "draft", "{}"}}, recorded: -1, want: -1, legacy: 0, change: `
UPDATE p_00000000000000000000000000000001.applications
SET shared_owner_id = '00000000-0000-0000-0000-000000000009', shared_id = gen_random_uuid() WHERE id = $1`},
	{name: "a copy inside an installed agent", versions: []seededVersion{{"base", "embedded", "{}"}}, recorded: -1, want: -1, legacy: 0},
	{name: "of the platform", versions: []seededVersion{{"base", "draft", "{}"}}, recorded: -1, want: -1, legacy: -1, change: `
UPDATE p_00000000000000000000000000000001.applications SET meta = '{"system": "scorer"}'::jsonb WHERE id = $1`},
}

// findableWorld is a project whose only item is the one seeded last.
type findableWorld struct {
	t     *testing.T
	pool  *pgxpool.Pool
	repo  *OrchestratorCapabilitiesRepository
	probe *ChatDiscoverySwitchRepository
}

func newFindableWorld(t *testing.T) *findableWorld {
	t.Helper()
	w := &findableWorld{t: t, pool: newMigratedPostgresIntegrationPool(t)}
	seedOrchestratorCapabilitiesPostgresFixture(t, w.pool)
	w.exec(`UPDATE elitea_runtime.execution_root_budgets SET max_child_spawns = 1000`)
	var err error
	if w.repo, err = NewOrchestratorCapabilitiesRepository(w.pool); err != nil {
		t.Fatal(err)
	}
	if w.probe, err = NewChatDiscoverySwitchRepository(w.pool); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *findableWorld) exec(statement string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.t.Context(), tq(statement), args...); err != nil {
		w.t.Fatalf("%v in %s", err, statement)
	}
}

// seed hides every item there is and adds the one of c, number n.
func (w *findableWorld) seed(n int, c findableCase) (item objectids.ObjectID, versions []objectids.ObjectID) {
	w.t.Helper()
	item = on(uint64(n))
	w.exec(`UPDATE p_00000000000000000000000000000001.applications SET meta = COALESCE(meta, '{}'::jsonb) || '{"system": "hidden"}'::jsonb`)
	w.exec(`INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, meta, created_at, updated_at)
VALUES ($1, 'Desk Translator', 'Helper', '00000000-0000-0000-0000-000000000001', '{}'::jsonb, now() AT TIME ZONE 'utc', now() AT TIME ZONE 'utc')`, item)
	for i, version := range c.versions {
		versions = append(versions, on(uint64(n+1+i)))
		w.exec(`INSERT INTO p_00000000000000000000000000000001.application_versions (id, application_id, name, status, author_id, llm_settings, instructions, agent_type, meta, created_at)
VALUES ($1, $2, $3, $4, '00000000-0000-0000-0000-000000000011', '{}'::jsonb, '', 'agent', $5::jsonb, (now() AT TIME ZONE 'utc') + $6::int * interval '1 minute')`,
			versions[i], item, version.name, version.status, version.meta, i)
	}
	if c.recorded >= 0 {
		recorded := on(uint64(n + 1 + c.recorded))
		w.exec(`UPDATE p_00000000000000000000000000000001.applications SET meta = jsonb_build_object('default_version_id', $2::text) WHERE id = $1`, item, recorded.String())
	}
	if c.change != "" {
		w.exec(c.change, item)
	}
	w.repo.suspensions, w.probe.suspensions = nil, nil
	if c.stopped {
		gate := fixedSuspensions{active: []safety.Suspension{agentSuspended(1, uint64(n), safety.SourceManual)}}
		w.repo.WithSuspensionGate(gate)
		w.probe.WithSuspensionGate(gate)
	}
	return item, versions
}

func (w *findableWorld) search(mode chatdiscovery.Mode, query string) agentexecutionapp.SearchCapabilitiesOutcome {
	w.t.Helper()
	out, err := w.repo.SearchCapabilities(w.t.Context(), agentexecutionapp.SearchCapabilitiesRequest{
		ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Query: query,
		Kinds: []string{"agent", "pipeline"}, Limit: agentexecutionapp.GovernedSearchRows, Mode: mode,
	})
	if err != nil {
		w.t.Fatalf("search %q: %v", query, err)
	}
	return out
}

func (w *findableWorld) describe(mode chatdiscovery.Mode, item, shown objectids.ObjectID) (objectids.ObjectID, error) {
	out, err := w.repo.DescribeCapability(w.t.Context(), agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "agent", ID: item, VersionID: shown, Mode: mode,
	})
	return out.VersionID, err
}

func (w *findableWorld) launch(mode chatdiscovery.Mode, item, shown objectids.ObjectID) (agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	return w.repo.AdmitDelegatedLaunch(w.t.Context(), agentexecutionapp.AdmitDelegatedLaunchRequest{
		ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), ParentExecutionID: "exec-orch-it-1", ParentGeneration: 1,
		Kind: "agent", ID: item, VersionID: shown, Mode: mode,
	})
}

func versionsOf(entries []agentexecutionapp.CapabilityEntry) []objectids.ObjectID {
	out := []objectids.ObjectID{}
	for _, entry := range entries {
		if entry.Kind == "agent" || entry.Kind == "pipeline" {
			out = append(out, entry.VersionID)
		}
	}
	return out
}

// The list, both passes of the search, the names of a search without a result,
// the description, the launch and the probe agree on every item, and on its
// version.
func TestPostgresEveryPartOfDiscoveryFindsTheSameItems(t *testing.T) {
	w := newFindableWorld(t)
	for i, c := range findableCases {
		item, versions := w.seed(7000+20*i, c)
		want := []objectids.ObjectID{}
		if c.want >= 0 {
			want = append(want, versions[c.want])
		}
		for _, mode := range []chatdiscovery.Mode{chatdiscovery.ModeGoverned, chatdiscovery.ModeGovernedToolkits} {
			entries, err := w.repo.ListFindableCapabilities(t.Context(), pn(1), objectids.UserIDFromTestNumber(11), mode)
			if got := versionsOf(entries); err != nil || !slices.Equal(got, want) {
				t.Errorf("%s, %s: listed %v, %v; want %v", c.name, mode, got, err, want)
			}
			for query, similar := range map[string]bool{"translator": false, "translation": true, "": false} {
				out := w.search(mode, query)
				if got := versionsOf(out.Items); !slices.Equal(got, want) || int(out.TotalMatching) != len(want) {
					t.Errorf("%s, %s: search %q found %v of %d, want %v", c.name, mode, query, got, out.TotalMatching, want)
				}
				if len(out.Items) > 0 && out.Items[0].Similar != similar {
					t.Errorf("%s: %q was found by the other pass", c.name, query)
				}
			}
			if out := w.search(mode, "nothingmatches"); out.ProjectItems != len(want) || len(out.ProjectNames) != len(want) {
				t.Errorf("%s, %s: the names are %d %q, want %d", c.name, mode, out.ProjectItems, out.ProjectNames, len(want))
			}
			if findable, err := w.probe.ProjectHasFindable(t.Context(), pn(1), mode); err != nil || findable != (c.want >= 0) {
				t.Errorf("%s: something to find = %v, %v", c.name, findable, err)
			}
			// Every version a caller can name, and none.
			for position, shown := range append([]objectids.ObjectID{{}}, versions...) {
				allowed := c.want >= 0 && (position == 0 || position-1 == c.want)
				version, err := w.describe(mode, item, shown)
				if allowed && (err != nil || version != versions[c.want]) || !allowed && !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
					t.Errorf("%s, %s: described version %d as %v, %v", c.name, mode, position, version, err)
				}
				out, err := w.launch(mode, item, shown)
				switch {
				case allowed && (err != nil || !out.Admitted || objectids.ObjectID(out.VersionID) != versions[c.want]):
					t.Errorf("%s, %s: launch of version %d = %+v, %v", c.name, mode, position, out, err)
				case c.stopped && (err != nil || out.Admitted || out.RefusalCode == ""):
					t.Errorf("%s: a stopped item answers %+v, %v", c.name, out, err)
				case !allowed && !c.stopped && !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound):
					t.Errorf("%s, %s: launch of version %d = %+v, %v; want not found", c.name, mode, position, out, err)
				}
			}
		}
	}
	if _, err := w.launch(chatdiscovery.ModeGoverned, on(999999), objectids.ObjectID{}); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Errorf("an item that does not exist = %v", err)
	}
}

// Legacy keeps its selection over the same items: the version named "latest",
// else the newest, whatever the default version, the switch or the origin is.
func TestPostgresLegacyDiscoveryKeepsItsSelection(t *testing.T) {
	w := newFindableWorld(t)
	for i, c := range findableCases {
		item, versions := w.seed(7000+20*i, c)
		want := []objectids.ObjectID{}
		if c.legacy >= 0 {
			want = append(want, versions[c.legacy])
		}
		entries, err := w.repo.ListActorVisibleCapabilities(t.Context(), pn(1), objectids.UserIDFromTestNumber(11))
		if got := versionsOf(entries); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: listed %v, %v; want %v", c.name, got, err, want)
		}
		if got := versionsOf(w.search(chatdiscovery.ModeLegacy, "translator").Items); !slices.Equal(got, want) {
			t.Errorf("%s: found %v, want %v", c.name, got, want)
		}
		if c.legacy < 0 {
			continue
		}
		if version, err := w.describe(chatdiscovery.ModeLegacy, item, objectids.ObjectID{}); err != nil || version != want[0] {
			t.Errorf("%s: described %v, %v; want %v", c.name, version, err, want[0])
		}
		for position, shown := range append([]objectids.ObjectID{want[0]}, versions...) {
			asked, expected := shown, shown
			if position == 0 {
				asked = objectids.ObjectID{}
			}
			out, err := w.launch(chatdiscovery.ModeLegacy, item, asked)
			if c.name == "retired" {
				if err != nil || out.RefusalCode != agentexecutionapp.LaunchRefusalRetired {
					t.Errorf("a retired item = %+v, %v", out, err)
				}
				continue
			}
			if err != nil || !out.Admitted || objectids.ObjectID(out.VersionID) != expected {
				t.Errorf("%s: launched %+v, %v; want version %v", c.name, out, err, expected)
			}
		}
	}
}

// Between the list and the launch the default version changes, or the item is
// switched off: the launch answers "not found" in its own transaction, and the
// new default version can be started once it was found.
func TestPostgresALaunchStartsTheVersionThatWasListed(t *testing.T) {
	w := newFindableWorld(t)
	item, versions := w.seed(7000, findableCases[0])
	shown := versionsOf(w.search(chatdiscovery.ModeGoverned, "translator").Items)[0]
	if out, err := w.launch(chatdiscovery.ModeGoverned, item, shown); err != nil || objectids.ObjectID(out.VersionID) != versions[1] {
		t.Fatalf("launch of the listed version = %+v, %v", out, err)
	}
	w.exec(`UPDATE p_00000000000000000000000000000001.applications SET meta = jsonb_build_object('default_version_id', $2::text) WHERE id = $1`, item, versions[2].String())
	if out, err := w.launch(chatdiscovery.ModeGoverned, item, shown); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Fatalf("launch after the default version changed = %+v, %v; want not found", out, err)
	}
	shown = versionsOf(w.search(chatdiscovery.ModeGoverned, "translator").Items)[0]
	if out, err := w.launch(chatdiscovery.ModeGoverned, item, shown); err != nil || objectids.ObjectID(out.VersionID) != versions[2] {
		t.Fatalf("launch after the second search = %+v, %v", out, err)
	}
	w.exec(`UPDATE p_00000000000000000000000000000001.application_versions SET meta = '{"discovery_off": true}'::jsonb WHERE id = $1`, versions[2])
	if out, err := w.launch(chatdiscovery.ModeGoverned, item, shown); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Fatalf("launch after the switch went off = %+v, %v; want not found", out, err)
	}
}

// A folder that hides an item from a person hides it in every part. The probe
// knows no person, so it still says that there is something to find.
func TestPostgresAHiddenFolderHidesAnItemFromDiscovery(t *testing.T) {
	w := newFindableWorld(t)
	item, _ := w.seed(7000, findableCase{versions: []seededVersion{{"base", "draft", "{}"}}, recorded: -1})
	w.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL)`)
	w.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL)`)
	w.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL)`)
	w.exec(`INSERT INTO p_00000000000000000000000000000001.social_folder_items (id, folder_id, entity, entity_id) VALUES (1, 1, 'agent', $1)`, item)
	w.exec(`INSERT INTO p_00000000000000000000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (1, 1, '00000000-0000-0000-0000-000000000011', 'no_access')`)
	mode := chatdiscovery.ModeGoverned
	for person, want := range map[uint64]int{11: 0, 12: 1} {
		entries, err := w.repo.ListFindableCapabilities(t.Context(), pn(1), objectids.UserIDFromTestNumber(person), mode)
		if err != nil || len(versionsOf(entries)) != want {
			t.Errorf("person %d sees %v, %v; want %d", person, entries, err, want)
		}
	}
	if out := w.search(mode, "translator"); len(out.Items) != 0 {
		t.Errorf("found %+v", out.Items)
	}
	if out := w.search(mode, "nothingmatches"); out.ProjectItems != 0 {
		t.Errorf("the names show %q", out.ProjectNames)
	}
	if _, err := w.describe(mode, item, objectids.ObjectID{}); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Errorf("describe = %v", err)
	}
	if _, err := w.launch(mode, item, objectids.ObjectID{}); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Errorf("launch = %v", err)
	}
	if findable, err := w.probe.ProjectHasFindable(t.Context(), pn(1), mode); err != nil || !findable {
		t.Errorf("something to find = %v, %v", findable, err)
	}
}
