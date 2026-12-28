package guidswitch

import (
	"encoding/json"
	"errors"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func fakeResolver(known map[string]string) Resolver {
	return func(kind string, project, number int64) (string, bool, error) {
		guid, ok := known[kind+":"+itoa(project)+":"+itoa(number)]
		return guid, ok, nil
	}
}

func itoa(n int64) string { return string(rune('0' + n)) }

func TestToolkitCredentialKeyIsRewrittenAndOthersStay(t *testing.T) {
	resolve := fakeResolver(map[string]string{"project:2:2": "P2", "toolkit:2:7": "T7"})
	got, err := rewriteToolkitCredential("toolkit:2:7", resolve)
	require.NoError(t, err)
	require.Equal(t, "toolkit:P2:T7", got)
	for _, same := range []string{"vault:token", "toolkit:x:y", "toolkit:2", ""} {
		got, err = rewriteToolkitCredential(same, resolve)
		require.NoError(t, err)
		require.Equal(t, same, got)
	}
	_, err = rewriteToolkitCredential("toolkit:2:8", resolve)
	require.True(t, errors.Is(err, ErrNoObject), "a toolkit that does not exist leaves the decision to the list")
	_, err = rewriteToolkitCredential("toolkit:3:7", resolve)
	require.True(t, errors.Is(err, ErrNoObject))
}

func TestIdempotencyScopeKeepsTheUser(t *testing.T) {
	resolve := fakeResolver(map[string]string{"project:1:1": "P1", "project:2:2": "P2"})
	got, err := rewriteIdempotencyScope("1/2/9", resolve)
	require.NoError(t, err)
	require.Equal(t, "P1/P2/9", got)
	got, err = rewriteIdempotencyScope("system/1", resolve)
	require.NoError(t, err)
	require.Equal(t, "system/1", got)
	_, err = rewriteIdempotencyScope("1/3/9", resolve)
	require.True(t, errors.Is(err, ErrNoObject))
}

func TestMergeLetsTheFileReplaceOneKey(t *testing.T) {
	base := DefaultRules()
	key := "shared elitea_runtime.execution_jobs.memory_toolkit_ids"
	merged := base.Merge(Rules{Scope: map[string]string{key: "projection_project_id"}, Later: map[string]string{"x": "y"}})
	require.Equal(t, "projection_project_id", merged.Scope[key])
	require.Equal(t, "resource_project_id", base.Scope[key], "the built-in rules are not changed")
	require.Equal(t, "y", merged.Later["x"])
	require.NotEmpty(t, merged.Via, "the other rules stay")
}

func TestEveryRuleOfTheDefaultsNamesAColumnOfTheList(t *testing.T) {
	// A rule for a key that the list does not have would never apply, and a
	// renamed column would lose its rule without a word.
	raw := platformmigrations.IDColumns
	entries, err := LoadList(raw)
	require.NoError(t, err)
	keys := map[string]bool{}
	for _, e := range entries {
		keys[e.Key()] = true
	}
	rules := DefaultRules()
	for key := range rules.Via {
		require.True(t, keys[key], "Via: %s", key)
	}
	for key := range rules.Scope {
		require.True(t, keys[key], "Scope: %s", key)
	}
	for key := range rules.Kind {
		require.True(t, keys[key], "Kind: %s", key)
	}
	for key := range rules.Text {
		require.True(t, keys[key], "Text: %s", key)
	}
	for key := range rules.Later {
		require.True(t, keys[key], "Later: %s", key)
	}
}

func TestComparisonsWithNumbersOnAGUIDColumn(t *testing.T) {
	notNull := map[string]bool{"id": true, "ref": false}
	for in, want := range map[string]string{
		"CHECK (id > 0)":           "CHECK (id <> " + nilGUID + ")",
		"CHECK (id <= 0)":          "CHECK (id = " + nilGUID + ")",
		"CHECK (id < 1)":           "CHECK (id = " + nilGUID + ")",
		"CHECK (ref <= 0)":         "CHECK (ref IS NULL)",
		"CHECK (ref < 1)":          "CHECK (ref IS NULL)",
		"CHECK (id <= 2147483647)": "CHECK ((id IS NULL OR id IS NOT NULL))",
		"CHECK (id >= 0)":          "CHECK ((id IS NULL OR id IS NOT NULL))",
		"CHECK (id < 100)":         "CHECK (id < 100)",
		"CHECK (id <= 5)":          "CHECK (id <= 5)",
		"CHECK (other <= 0)":       "CHECK (other <= 0)",
	} {
		require.Equal(t, want, rewriteComparisons(in, notNull), in)
	}
}

// The version of a listing is read in one way wherever it is stored: the 14
// columns of story #4638 have a rule for their kind and for the listing, and
// none is left to a later story.
func TestEveryColumnThatHoldsTheVersionOfAListingHasARule(t *testing.T) {
	var raw []struct {
		Entry
		Note   string `json:"note"`
		Unsure string `json:"unsure"`
	}
	require.NoError(t, json.Unmarshal(platformmigrations.IDColumns, &raw))
	rules := DefaultRules()
	follows := regexp.MustCompile(`(?i)listing_versions\.version_id|version of a listing|NextTeamVersionID|counter of the team version`)
	checked := 0
	for _, e := range raw {
		if !e.Moves() || !follows.MatchString(e.Note+" "+e.Unsure) {
			continue
		}
		checked++
		require.Empty(t, rules.Later[e.Key()], "%s is not left to a later story", e.Key())
		require.NotEmpty(t, rules.Kind[e.Key()], "%s needs the kind of its object", e.Key())
		require.NotEmpty(t, rules.Scope[e.Key()], "%s needs the listing or the project of its row", e.Key())
	}
	require.GreaterOrEqual(t, checked, 10)
	for _, key := range []string{
		"shared elitea_marketplace.listings.entity_id",
		"shared elitea_marketplace.listings.source_entity_id",
		"shared elitea_marketplace.installs.entity_id",
	} {
		require.NotEmpty(t, rules.Kind[key], key)
		require.Empty(t, rules.Later[key], key)
	}
}

func TestEveryMovingColumnIsSettledExceptTheSignalCountersAndTheGrantSets(t *testing.T) {
	entries, err := LoadList(platformmigrations.IDColumns)
	require.NoError(t, err)
	rules := DefaultRules()
	for _, e := range entries {
		if !e.Moves() {
			continue
		}
		if reason := rules.Later[e.Key()]; reason != "" && reason != grantSetsLater {
			require.Contains(t, reason, "#4480", "%s is left to a story, and only the counters of the SIEM and the grant sets are", e.Key())
		}
	}
}

func TestTheEntityOfANotificationIsACatalogueKeyAndStays(t *testing.T) {
	entries, err := LoadList(platformmigrations.IDColumns)
	require.NoError(t, err)
	for _, e := range entries {
		if e.Table == "centry.notifications" && e.Path == "$.entity_id" {
			require.False(t, e.Moves(), "only a moderation decision writes it, and it copies a catalogue key")
			return
		}
	}
	t.Fatal("the list has no line for the entity of a notification")
}

// The test databases (dbtest/templateconv) convert with DefaultRules and add
// nothing to them. A list of the gateway's governance rows that lost its rule
// would stop the conversion there as it stops the real upgrade; this test names
// the four lists, so the reason is plain.
func TestTheGovernanceListsOfTheGatewayHaveTheirRules(t *testing.T) {
	rules := DefaultRules()
	for _, key := range []string{
		"shared gateway.governance_config.data $.agent_ids[*]",
		"shared gateway.governance_config.data $.scope.agent_ids[*]",
		"shared gateway.governance_config.data $.scope.team_ids[*]",
		"shared gateway.governance_config.data $.team_ids[*]",
	} {
		_, viaProject := rules.Via[key]
		require.True(t, viaProject || rules.Scope[key] != "", "no rule finds the project of %s", key)
	}
}
