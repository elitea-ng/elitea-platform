package upgradesettings

import (
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

func lookupOf(m map[string]string) Lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

const projectGUID = "0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10"

func TestTheCatalogHoldsEveryNameOfThePublicProject(t *testing.T) {
	var names []string
	for _, s := range Catalog() {
		if s.Key == "public_project" {
			names = s.Names
		}
	}
	// The package that reads the public project owns the names. A name added there
	// and missing here would be a setting that the upgrade leaves as a number.
	want := append([]string{publicproject.Canonical}, publicproject.Deprecated...)
	require.Equal(t, want, names)
}

func TestTheNumberAndTheGUIDFormsAreStrict(t *testing.T) {
	for _, s := range []string{"1", "42", " 7 "} {
		n, ok := ParseNumber(s)
		require.True(t, ok, s)
		require.Positive(t, n)
	}
	for _, s := range []string{"", "0", "-1", "007", "1.5", "1e3", "abc", projectGUID, "9999999999999999999999"} {
		_, ok := ParseNumber(s)
		require.False(t, ok, s)
	}
	require.True(t, IsGUID(projectGUID))
	for _, s := range []string{"", "1", "0B7C6F9E-2A4D-4D38-9A51-6F1D3C2B7E10", projectGUID + "0", "0b7c6f9e2a4d4d389a516f1d3c2b7e10"} {
		require.False(t, IsGUID(s), s)
	}
}

func TestAnOverlayReadsATranslatedNumberAsItsGUIDAndSaysSo(t *testing.T) {
	stored := map[string]Entry{"public_project": {GUID: projectGUID, Old: "7", Names: []string{"ELITEA_AI_PROJECT_ID"}}}
	lookup, notes, err := Overlay(lookupOf(map[string]string{"ELITEA_AI_PROJECT_ID": "7", "OTHER": "x"}), stored)
	require.NoError(t, err)
	got, ok := lookup("ELITEA_AI_PROJECT_ID")
	require.True(t, ok)
	require.Equal(t, projectGUID, got)
	other, _ := lookup("OTHER")
	require.Equal(t, "x", other, "a variable that is not a setting is not touched")
	require.Len(t, notes, 1)
	require.Equal(t, "ELITEA_AI_PROJECT_ID", notes[0].Name)
	require.Contains(t, notes[0].Message, projectGUID, "the note names the GUID the operator must set")
	require.Contains(t, notes[0].Message, "Set ELITEA_AI_PROJECT_ID")
}

func TestAnOverlayUsesTheStoredValueWhenTheVariableWasRemoved(t *testing.T) {
	stored := map[string]Entry{"public_project": {GUID: projectGUID, Old: "7"}}
	lookup, notes, err := Overlay(lookupOf(nil), stored)
	require.NoError(t, err)
	got, ok := lookup(publicproject.Canonical)
	require.True(t, ok)
	require.Equal(t, projectGUID, got, "the canonical name reads the stored GUID: the operator removed the setting as the log told")
	require.Len(t, notes, 1)
	_, ok = lookup("PUBLIC_PROJECT_ID")
	require.False(t, ok, "only the canonical name is filled")
}

func TestAnOverlayTranslatesEveryNameThatHoldsTheOldNumber(t *testing.T) {
	stored := map[string]Entry{"public_project": {GUID: projectGUID, Old: "7"}}
	lookup, notes, err := Overlay(lookupOf(map[string]string{"ELITEA_AI_PROJECT_ID": "7", "PUBLIC_PROJECT_ID": "7"}), stored)
	require.NoError(t, err)
	for _, name := range []string{"ELITEA_AI_PROJECT_ID", "PUBLIC_PROJECT_ID"} {
		got, _ := lookup(name)
		require.Equal(t, projectGUID, got, name)
	}
	require.Len(t, notes, 2, "each variable that can be removed is named")
}

func TestAGUIDThatAPersonSetWins(t *testing.T) {
	other := "11111111-2222-4333-8444-555555555555"
	stored := map[string]Entry{"public_project": {GUID: projectGUID, Old: "7"}}
	lookup, notes, err := Overlay(lookupOf(map[string]string{"ELITEA_AI_PROJECT_ID": other}), stored)
	require.NoError(t, err)
	got, _ := lookup("ELITEA_AI_PROJECT_ID")
	require.Equal(t, other, got)
	require.Empty(t, notes)
}

func TestAnotherNumberAfterTheUpgradeIsAnError(t *testing.T) {
	stored := map[string]Entry{"public_project": {GUID: projectGUID, Old: "7"}}
	_, _, err := Overlay(lookupOf(map[string]string{"ELITEA_AI_PROJECT_ID": "8"}), stored)
	require.Error(t, err, "a number names no object any more, and 8 was not translated")
	require.Contains(t, err.Error(), "ELITEA_AI_PROJECT_ID")
	require.Contains(t, err.Error(), "Remove")
}

func TestANumberThatNamedNoObjectReadsAsNotSet(t *testing.T) {
	stored := map[string]Entry{"public_project": {Old: "7", Reason: ReasonNoObject}}
	lookup, notes, err := Overlay(lookupOf(map[string]string{"ELITEA_AI_PROJECT_ID": "7"}), stored)
	require.NoError(t, err)
	_, ok := lookup("ELITEA_AI_PROJECT_ID")
	require.False(t, ok, "the setting never worked, so the server does not read it")
	require.Len(t, notes, 1)
	require.Contains(t, notes[0].Message, "named no object")
	// And with the variable already removed, nothing is invented.
	lookup, notes, err = Overlay(lookupOf(nil), stored)
	require.NoError(t, err)
	_, ok = lookup(publicproject.Canonical)
	require.False(t, ok)
	require.Empty(t, notes)
}

func TestAnUpgradedDatabaseWithNoStoredEntryChangesNothing(t *testing.T) {
	lookup, notes, err := Overlay(lookupOf(map[string]string{"ELITEA_AI_PROJECT_ID": "7"}), map[string]Entry{})
	require.NoError(t, err)
	got, _ := lookup("ELITEA_AI_PROJECT_ID")
	require.Equal(t, "7", got)
	require.Empty(t, notes)
}

// The settings that live in the database are converted by the switch, by the
// list of id columns. A new key of the admin configuration that holds the number
// of a project or an object, and has no rule there, would stay a number after the
// switch. This test finds it.
func TestEveryStoredSettingThatHoldsAnObjectNumberHasARule(t *testing.T) {
	schemas, err := os.ReadFile("../api/v2/console/config_schemas.go")
	require.NoError(t, err)
	list, err := os.ReadFile("../../migrations/id_columns.json")
	require.NoError(t, err)
	keys := regexp.MustCompile(`"key":\s+"([a-z_]*(?:project|agent|toolkit|skill|conversation|application|chat|team|pipeline)[a-z_]*_ids?)"`)
	covered := regexp.MustCompile(`centry\.platform_config[^\n]*\(key = ([a-z_]+)\)`)
	have := map[string]bool{}
	for _, m := range covered.FindAllStringSubmatch(string(list), -1) {
		have[m[1]] = true
	}
	require.NotEmpty(t, have)
	found := 0
	for _, m := range keys.FindAllStringSubmatch(string(schemas), -1) {
		found++
		require.True(t, have[m[1]], "the setting %q of the admin configuration holds an object number, and migrations/id_columns.json has no rule for it", m[1])
	}
	require.Positive(t, found, "the pattern found no key: the test is blind")
	// And the other way: a rule for a key that no schema declares is a typo.
	var declared []string
	for _, m := range keys.FindAllStringSubmatch(string(schemas), -1) {
		declared = append(declared, m[1])
	}
	// The schema of the entitlement export names its key by a constant.
	declared = append(declared, platformconfig.KeyEntitlementExportSCIMClientIDs)
	for key := range have {
		require.True(t, slices.Contains(declared, key), "the rule for %q names no setting", key)
	}
}

// The support project is read as a GUID after the switch (the permission matrix
// of the admin area), so it is translated like the public project and is no stop
// of the upgrade.
func TestTheSupportProjectIsTranslatedAndNoStop(t *testing.T) {
	var support *Setting
	for _, s := range Catalog() {
		if s.Key == "support_project" {
			support = &s
		}
	}
	require.NotNil(t, support)
	require.True(t, support.ServedByGUID)
	require.Empty(t, Unserved(lookupOf(map[string]string{"SUPPORT_PROJECT_ID": "9", "ELITEA_AI_PROJECT_ID": "7"})))

	stored := map[string]Entry{"support_project": {GUID: projectGUID, Old: "9"}}
	lookup, notes, err := Overlay(lookupOf(map[string]string{"SUPPORT_PROJECT_ID": "9"}), stored)
	require.NoError(t, err)
	got, ok := lookup("SUPPORT_PROJECT_ID")
	require.True(t, ok)
	require.Equal(t, projectGUID, got)
	require.Len(t, notes, 1)
}

func TestAnOverlayUsesTheStoredDefaultOfAnEmptySettingAndSaysItIsFine(t *testing.T) {
	stored := map[string]Entry{"public_project": {GUID: projectGUID, Old: "1", Default: true}}
	over, notes, err := Overlay(lookupOf(nil), stored)
	require.NoError(t, err)
	v, ok := over("ELITEA_AI_PROJECT_ID")
	require.True(t, ok)
	require.Equal(t, projectGUID, v)
	require.Len(t, notes, 1)
	require.True(t, notes[0].Info, "nothing is wrong, so it is no warning")
	require.NotContains(t, notes[0].Message, "can be removed")
	require.NotContains(t, notes[0].Message, "Remove")

	// A GUID in the environment always wins over the default.
	other := "9a0c1d2e-3f40-4a51-8b62-7c8d9e0f1a2b"
	over, notes, err = Overlay(lookupOf(map[string]string{"PUBLIC_PROJECT_ID": other}), stored)
	require.NoError(t, err)
	_, set := over("ELITEA_AI_PROJECT_ID")
	require.False(t, set, "the deprecated name holds the GUID of a person; the canonical one stays unset")
	require.Empty(t, notes)
}

// The same cases are in the gateway (internal/config, TestResolvePublicProject):
// one value of the public project setting gives one answer in both services.
func TestThePublicProjectSettingGivesOneResultInBothServices(t *testing.T) {
	const (
		first = "0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10" // old number 1
		sev   = "9a0c1d2e-3f40-4a51-8b62-7c8d9e0f1a2b" // old number 7
		named = "3d5e7f90-1a2b-4c3d-8e4f-5a6b7c8d9e01" // a GUID that a person set
	)
	stored := map[string]Entry{"public_project": {GUID: first, Old: "1", Default: true}}
	numbers := map[int64]string{1: first, 7: sev}
	cases := []struct {
		name   string
		env    string
		stored map[string]Entry
		want   string
		bad    bool
	}{
		{name: "empty uses the stored default", env: "", stored: stored, want: first},
		{name: "the number of the entry", env: "1", stored: stored, want: first},
		{name: "another number in the stored numbers", env: "7", stored: stored, want: sev},
		{name: "a number nothing translates is refused", env: "99", stored: stored, bad: true},
		{name: "a GUID wins over the stored entry", env: named, stored: stored, want: named},
		{name: "text is refused", env: "public", stored: stored, bad: true},
		{name: "empty with nothing stored is unset", env: "", stored: nil, want: ""},
		{name: "a number with nothing stored is not translated", env: "1", stored: nil, want: "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{}
			if tc.env != "" {
				env["ELITEA_AI_PROJECT_ID"] = tc.env
			}
			over, _, err := OverlayWithNumbers(lookupOf(env), tc.stored, numbers)
			if tc.bad {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			got, _ := over("ELITEA_AI_PROJECT_ID")
			require.Equal(t, tc.want, got)
		})
	}
}

// PublicProjectFor is what the gateway gets from elitea-main: the same cases,
// the same answers as the overlay above, and an empty value is the project of
// this server.
func TestThePublicProjectTheGatewayIsToldIsTheOneOfTheServer(t *testing.T) {
	const (
		first = "0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10"
		sev   = "9a0c1d2e-3f40-4a51-8b62-7c8d9e0f1a2b"
		named = "3d5e7f90-1a2b-4c3d-8e4f-5a6b7c8d9e01"
	)
	mainID, err := objectids.ParseProjectID(first)
	require.NoError(t, err)
	stored := map[string]Entry{"public_project": {GUID: first, Old: "1", Default: true}}
	numbers := map[int64]string{1: first, 7: sev}
	for env, want := range map[string]string{"": first, "1": first, "7": sev, named: named} {
		id, note, err := PublicProjectFor(env, mainID, stored, numbers)
		require.NoError(t, err, env)
		require.Equal(t, want, id.String(), env)
		if env == "1" || env == "7" {
			require.Contains(t, note, "can be changed", "a number says that the setting can be changed")
		}
	}
	for _, env := range []string{"99", "public"} {
		_, _, err := PublicProjectFor(env, mainID, stored, numbers)
		require.Error(t, err, env)
	}
	id, note, err := PublicProjectFor("1", mainID, map[string]Entry{"public_project": {Old: "1", Reason: ReasonNoObject}}, numbers)
	require.NoError(t, err)
	require.False(t, id.Valid(), "an entry that named no project gives no project")
	require.Contains(t, note, "named no project")
}
