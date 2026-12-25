package guidswitch

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// After the keep time the counters in the form before the switch go, and only
// those: a counter of the new form is the one the gateway uses now, and a subject
// that the command cannot read is never touched.
func TestTheCountersOfTheOldFormAreRemovedAfterTheKeepTime(t *testing.T) {
	old := "gateway.budget.counter.project.42.100"
	oldMember := "gateway.budget.counter.user.42:7.100"
	stranger := "gateway.budget.counter.team.9.100"
	foreign := "other.subject"
	newProject := "gateway.budget.counter.project." + testGUID1 + ".100"
	newMember := "gateway.budget.counter.user." + testGUID2 + ":7.100"
	stream := &purgeCounters{totals: map[string]int64{old: 5, oldMember: 3, stranger: 1, foreign: 1, newProject: 5, newMember: 3}}

	removed, err := PurgeOldFormCounters(context.Background(), stream)
	require.NoError(t, err)
	require.Equal(t, 2, removed)
	require.ElementsMatch(t, []string{old, oldMember}, stream.purged)
	require.Equal(t, map[string]int64{stranger: 1, foreign: 1, newProject: 5, newMember: 3}, stream.totals)

	removed, err = PurgeOldFormCounters(context.Background(), stream)
	require.NoError(t, err)
	require.Zero(t, removed, "a second run has nothing to do")

	removed, err = PurgeOldFormCounters(context.Background(), nil)
	require.NoError(t, err)
	require.Zero(t, removed, "no counter stream: nothing to do")
	_, err = PurgeOldFormCounters(context.Background(), readOnlyCounters{})
	require.ErrorIs(t, err, ErrCountersNotPurgeable)

	stream = &purgeCounters{totals: map[string]int64{old: 5}, fail: old}
	_, err = PurgeOldFormCounters(context.Background(), stream)
	require.Error(t, err, "a counter that could not be removed is a failure, not a pass")
}

func TestOldBudgetCounterToldFromNewAndFromUnreadable(t *testing.T) {
	require.True(t, OldBudgetCounter("gateway.budget.counter.project.42.100"))
	require.True(t, OldBudgetCounter("gateway.budget.counter.user.42:7.100"))
	require.False(t, OldBudgetCounter("gateway.budget.counter.project."+testGUID1+".100"))
	require.False(t, OldBudgetCounter("gateway.budget.counter.project.abc.100"))
	require.False(t, OldBudgetCounter("gateway.budget.counter.project.42"))
	require.False(t, OldBudgetCounter("elsewhere.project.42.100"))
}
