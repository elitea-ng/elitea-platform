package upgradesettings

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	groupA  = "11111111-1111-4111-8111-111111111111"
	groupB  = "22222222-2222-4222-8222-222222222222"
	project = "0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10"
)

func guids(known map[int64]string) func(int64) (string, bool, error) {
	return func(n int64) (string, bool, error) { g, ok := known[n]; return g, ok, nil }
}

func TestSponsorGroupsKeepTheOtherEntriesAndTranslateTheNumbers(t *testing.T) {
	raw := "default=" + groupA + ",7=" + groupB + "," + project + "=" + groupA + ",9=" + groupA
	got, dropped, err := TranslateSponsorGroups(raw, guids(map[int64]string{7: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}))
	require.NoError(t, err)
	require.Equal(t, "default="+groupA+",aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa="+groupB+","+project+"="+groupA, got)
	require.Equal(t, []string{"9"}, dropped, "a number that names no project is left out and reported")
}

func TestSponsorGroupsRefuseWhatTheOldServerRefused(t *testing.T) {
	for _, raw := range []string{"7", "=" + groupA, "7=", "name=" + groupA} {
		_, _, err := TranslateSponsorGroups(raw, guids(nil))
		require.Error(t, err, raw)
	}
	boom := errors.New("mapping unreadable")
	_, _, err := TranslateSponsorGroups("7="+groupA, func(int64) (string, bool, error) { return "", false, boom })
	require.ErrorIs(t, err, boom)
}

func TestOnlyANumberKeyNeedsTheTranslation(t *testing.T) {
	require.True(t, SponsorGroupsHaveNumbers("default="+groupA+",7="+groupB))
	require.False(t, SponsorGroupsHaveNumbers("default="+groupA+","+project+"="+groupB))
	require.False(t, SponsorGroupsHaveNumbers("garbage"))
}

func TestTheCatalogHoldsTheSponsorGroups(t *testing.T) {
	var found bool
	for _, s := range Catalog() {
		if s.Key == "entra_sponsor_groups" {
			found = true
			require.Equal(t, FormSponsorGroups, s.Form)
			require.Equal(t, []string{"ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS"}, s.Names)
			require.True(t, s.ServedByGUID)
		}
	}
	require.True(t, found)
}

func TestAnOverlayReadsTheSponsorGroupsAsTheStoredValue(t *testing.T) {
	old := "default=" + groupA + ",7=" + groupB
	stored := map[string]Entry{"entra_sponsor_groups": {GUID: "default=" + groupA + "," + project + "=" + groupB, Old: old}}
	lookup, notes, err := Overlay(lookupOf(map[string]string{"ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS": old}), stored)
	require.NoError(t, err)
	got, ok := lookup("ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS")
	require.True(t, ok)
	require.Equal(t, stored["entra_sponsor_groups"].GUID, got)
	require.Len(t, notes, 1)

	// A value a person set after the upgrade (no number in it) wins.
	fresh := "default=" + groupA + "," + project + "=" + groupB
	lookup, notes, err = Overlay(lookupOf(map[string]string{"ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS": fresh}), stored)
	require.NoError(t, err)
	got, _ = lookup("ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS")
	require.Equal(t, fresh, got)
	require.Empty(t, notes)

	// Another value with numbers is not the one that was translated.
	_, _, err = Overlay(lookupOf(map[string]string{"ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS": "8=" + groupA}), stored)
	require.Error(t, err)

	// A variable that is not set stays not set, and nothing is invented.
	lookup, _, err = Overlay(lookupOf(map[string]string{}), stored)
	require.NoError(t, err)
	_, ok = lookup("ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS")
	require.False(t, ok)
}
