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

func TestColumnsThatFollowADeferredColumnAreDeferred(t *testing.T) {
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
		require.NotEmpty(t, rules.Later[e.Key()], "%s equals or follows a deferred column and must be deferred with it", e.Key())
	}
	require.Greater(t, checked, 5)
}
