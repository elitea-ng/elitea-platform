package upgrade_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// Every combination of the three names, with and without the recorded intent
// and with the swap published or not. Names: o = <name>, p = <name>_pre_guid,
// c = <name>_guid_new.
func TestPlanSwapOverEveryCombinationOfTheThreeNames(t *testing.T) {
	db := upgrade.Database{Role: upgrade.RoleMain, Name: "app"}
	rename := func(from, to string) upgrade.Rename { return upgrade.Rename{From: from, To: to} }
	type want struct {
		err     bool
		refused bool
		state   upgrade.SwapState
		action  upgrade.SwapAction
		renames []upgrade.Rename
	}
	cases := []struct {
		name                       string
		o, p, c, intent, published bool
		want                       want
	}{
		{"o c, before the intent", true, false, true, false, false, want{state: upgrade.SwapNotStarted, action: upgrade.SwapRename, renames: []upgrade.Rename{rename("app", "app_pre_guid"), rename("app_guid_new", "app")}}},
		{"o c, intent recorded", true, false, true, true, false, want{state: upgrade.SwapNotStarted, action: upgrade.SwapRename, renames: []upgrade.Rename{rename("app", "app_pre_guid"), rename("app_guid_new", "app")}}},
		{"o only, copy still to make", true, false, false, false, false, want{state: upgrade.SwapNotStarted, action: upgrade.SwapCopyFirst}},
		{"o only after publishing: the new database is gone", true, false, false, true, true, want{err: true}},
		{"p c, the first rename is done", false, true, true, true, false, want{state: upgrade.SwapPartial, action: upgrade.SwapRename, renames: []upgrade.Rename{rename("app_guid_new", "app")}}},
		{"p c, published", false, true, true, true, true, want{state: upgrade.SwapPartial, action: upgrade.SwapRename, renames: []upgrade.Rename{rename("app_guid_new", "app")}}},
		{"o p, the swap is done", true, true, false, true, false, want{state: upgrade.SwapDone, action: upgrade.SwapNothing}},
		{"o p, published", true, true, false, true, true, want{state: upgrade.SwapDone, action: upgrade.SwapNothing}},
		{"p only, the copy is gone: put the original back", false, true, false, true, false, want{state: upgrade.SwapPartial, action: upgrade.SwapReverse, renames: []upgrade.Rename{rename("app_pre_guid", "app")}}},
		{"p only after publishing: no reverse", false, true, false, true, true, want{err: true}},
		{"o p c with an intent: not a state of the two renames", true, true, true, true, false, want{err: true, refused: true}},
		{"none", false, false, false, true, false, want{err: true}},
		{"c only", false, false, true, true, false, want{err: true}},
		// A stale <name>_pre_guid of an earlier upgrade, with no swap started.
		{"o p, no intent: a stale old name", true, true, false, false, false, want{err: true, refused: true}},
		{"o p c, no intent: a stale old name", true, true, true, false, false, want{err: true, refused: true}},
		{"p c, no intent", false, true, true, false, false, want{err: true, refused: true}},
		{"p only, no intent", false, true, false, false, false, want{err: true, refused: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan, err := upgrade.PlanSwap(db, upgrade.Names{Original: c.o, Pre: c.p, Copy: c.c}, c.intent, c.published)
			if c.want.err {
				require.Error(t, err)
				require.Equal(t, c.want.refused, upgrade.ExitCode(err) == upgrade.ExitRefused, "%v", err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.want.state, plan.State)
			require.Equal(t, c.want.action, plan.Action)
			require.Equal(t, c.want.renames, plan.Renames)
		})
	}
}

func TestIntentOrderRenamesTheMainDatabaseLast(t *testing.T) {
	order := upgrade.IntentOrder([]upgrade.Database{
		{Role: upgrade.RoleMain, Name: "app"}, {Role: upgrade.RoleAgentState, Name: "a"}, {Role: upgrade.RoleDeepWiki, Name: "d"},
	})
	require.Equal(t, []string{"a", "d", "app"}, order)
}

func TestADatabaseNameNeedsRoomForItsSuffixes(t *testing.T) {
	long := upgrade.Database{Role: upgrade.RoleMain, Name: "a_very_long_database_name_that_leaves_no_room_for_the_suffixes"}
	err := long.Validate()
	require.Error(t, err)
	require.Equal(t, upgrade.ExitRefused, upgrade.ExitCode(err))
	require.NoError(t, upgrade.Database{Role: upgrade.RoleMain, Name: "elitea_v2_agentstate"}.Validate())
	d := upgrade.Database{Name: "app"}
	require.Equal(t, "app_guid_new", d.CopyName())
	require.Equal(t, "app_pre_guid", d.PreName())
	require.Equal(t, "app_failed_0123", d.FailedName("0123"))
	require.Equal(t, "app_guid_new", d.Physical(upgrade.OnCopy))
	require.Equal(t, "app", d.Physical(upgrade.InPlace))
}
