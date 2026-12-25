package upgrade_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

// waiterOn makes a Waiter whose sleep moves the test clock, so a wait of 15 minutes
// takes no time and the bound is exact.
func waiterOn(clock *upgradetest.Clock, every time.Duration) upgrade.Waiter {
	return upgrade.Waiter{Clock: clock, Every: every, Sleep: func(_ context.Context, d time.Duration) error {
		clock.Advance(d)
		return nil
	}}
}

func TestAWaitEndsWhenTheCheckHoldsForTheQuietTimeInARow(t *testing.T) {
	clock := upgradetest.NewClock()
	w := waiterOn(clock, 5*time.Second)
	start := clock.Now()
	calls := 0
	// Empty at 20 s, not empty at 30 s (a new row), empty again from 35 s.
	err := w.Until(context.Background(), "audit", 15*time.Minute, 30*time.Second, func(context.Context) (bool, string, error) {
		calls++
		at := clock.Now().Sub(start)
		return at < 30*time.Second && at >= 20*time.Second || at >= 35*time.Second, "1 row left", nil
	})
	require.NoError(t, err)
	require.GreaterOrEqual(t, clock.Now().Sub(start), 65*time.Second, "the quiet time starts again after the row came")
	require.Less(t, clock.Now().Sub(start), 66*time.Second)
	require.Greater(t, calls, 10)
}

func TestAWaitThatNeverHoldsStopsAtTheBoundWithTheLastNote(t *testing.T) {
	clock := upgradetest.NewClock()
	w := waiterOn(clock, 7*time.Second)
	start := clock.Now()
	err := w.Until(context.Background(), "counters", 300*time.Second, 0, func(context.Context) (bool, string, error) {
		return false, "3 counters are above the ledger", nil
	})
	require.ErrorIs(t, err, upgrade.ErrWaitBound)
	require.Contains(t, err.Error(), "3 counters are above the ledger")
	require.Equal(t, 300*time.Second, clock.Now().Sub(start), "it waits the whole bound and not longer")
}

func TestAWaitThatWasCleanButNotLongEnoughSaysSo(t *testing.T) {
	clock := upgradetest.NewClock()
	w := waiterOn(clock, 10*time.Second)
	err := w.Until(context.Background(), "audit", 20*time.Second, 30*time.Second, func(context.Context) (bool, string, error) {
		return true, "", nil
	})
	require.ErrorIs(t, err, upgrade.ErrWaitBound)
	require.Contains(t, err.Error(), "needed")
}

func TestAnErrorOfTheCheckEndsTheWaitAtOnce(t *testing.T) {
	clock := upgradetest.NewClock()
	boom := errors.New("the database is down")
	calls := 0
	err := waiterOn(clock, time.Second).Until(context.Background(), "runs", time.Hour, 0, func(context.Context) (bool, string, error) {
		calls++
		return false, "", boom
	})
	require.ErrorIs(t, err, boom)
	require.NotErrorIs(t, err, upgrade.ErrWaitBound)
	require.Equal(t, 1, calls)
}

func TestAWaitStopsWhenTheContextEnds(t *testing.T) {
	clock := upgradetest.NewClock()
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("told to stop")
	w := upgrade.Waiter{Clock: clock, Every: time.Second, Sleep: func(context.Context, time.Duration) error {
		cancel(cause)
		return nil
	}}
	err := w.Until(ctx, "runs", time.Hour, 0, func(context.Context) (bool, string, error) { return false, "x", nil })
	require.ErrorIs(t, err, cause)
}
