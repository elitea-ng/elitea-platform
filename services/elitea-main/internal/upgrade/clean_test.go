package upgrade_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

// cleanWorld records every call of the clean-up in order.
type cleanWorld struct {
	calls     []string
	fail      map[string]error
	live      map[string]bool
	liveErr   error
	databases map[string]bool
	abandoned [][]string
	kept      map[string]bool
}

func (w *cleanWorld) hit(call string) error {
	w.calls = append(w.calls, call)
	return w.fail[call]
}

func (w *cleanWorld) count(call string) int {
	n := 0
	for _, c := range w.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (w *cleanWorld) index(call string) int { return slices.Index(w.calls, call) }

type fakeObjects struct{ w *cleanWorld }

func (f fakeObjects) LiveGUIDs(context.Context) (map[string]bool, error) {
	if err := f.w.hit("objects.live"); err != nil {
		return nil, err
	}
	return f.w.live, f.w.liveErr
}
func (f fakeObjects) RemoveOldNames(context.Context) (int64, error) {
	return 5, f.w.hit("objects.old-names")
}
func (f fakeObjects) RemoveAbandoned(_ context.Context, prefixes []string, keep map[string]bool) (int64, error) {
	f.w.abandoned = append(f.w.abandoned, slices.Sorted(slices.Values(prefixes)))
	f.w.kept = keep
	return 2, f.w.hit("objects.abandoned")
}
func (f fakeObjects) DropState(context.Context) error { return f.w.hit("objects.drop-state") }

type fakeVectors struct{ w *cleanWorld }

func (f fakeVectors) RemoveNumberKeys(context.Context) error { return f.w.hit("vectors.remove") }

type fakeCounters struct{ w *cleanWorld }

func (f fakeCounters) RemoveOldCounters(context.Context) (int, error) {
	return 3, f.w.hit("counters.remove")
}

type fakeDatabases struct{ w *cleanWorld }

func (f fakeDatabases) Exists(_ context.Context, name string) (bool, error) {
	if err := f.w.hit("db.exists " + name); err != nil {
		return false, err
	}
	return f.w.databases[name], nil
}
func (f fakeDatabases) WithPrefix(_ context.Context, prefix string) ([]string, error) {
	if err := f.w.hit("db.list " + prefix); err != nil {
		return nil, err
	}
	var out []string
	for name := range f.w.databases {
		if strings.HasPrefix(name, prefix) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}
func (f fakeDatabases) Drop(_ context.Context, name string) error {
	if err := f.w.hit("db.drop " + name); err != nil {
		return err
	}
	delete(f.w.databases, name)
	return nil
}

func newCleanWorld() *cleanWorld {
	return &cleanWorld{
		fail:      map[string]error{},
		live:      map[string]bool{"g-live-1": true, "g-live-2": true},
		databases: map[string]bool{"elitea_v2": true, "elitea_v2_pre_guid": true},
	}
}

func (w *cleanWorld) parts() upgrade.CleanParts {
	return upgrade.CleanParts{Objects: fakeObjects{w}, Vectors: fakeVectors{w}, Counters: fakeCounters{w}, Databases: fakeDatabases{w}}
}

type cleanFixture struct {
	env   upgrade.Env
	store *upgradetest.MemStore
	sess  upgrade.Session
}

func newCleanEnv(t *testing.T, state upgrade.State, swapped bool) cleanFixture {
	t.Helper()
	store := upgradetest.NewMemStore()
	sess, err := store.Acquire(context.Background(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Release(context.Background()) })
	run, err := sess.Begin(context.Background(), "r1", []upgrade.Database{{Role: "main", Name: "elitea_v2"}}, time.Now().AddDate(0, 0, -20))
	require.NoError(t, err)
	run.State = state
	if swapped {
		run.Swapped = time.Now().AddDate(0, 0, -20)
	}
	return cleanFixture{
		env:   upgrade.Env{Run: *run, Ledger: sess, Log: slog.New(slog.DiscardHandler), Clock: upgrade.SystemClock{}, Bounds: upgrade.DefaultBounds()},
		store: store, sess: sess,
	}
}

func (f cleanFixture) record(t *testing.T, number, guid string) {
	t.Helper()
	_, err := f.env.Ledger.SaveOnce(context.Background(), upgrade.ScopeStable, upgrade.StoredPrefixKind, number+"|"+guid, []byte("1"))
	require.NoError(t, err)
}

func TestACleanUpOfAFinishedRunGoesInOrderAndTheOldDatabaseGoesLast(t *testing.T) {
	w := newCleanWorld()
	f := newCleanEnv(t, upgrade.StateFinished, true)
	f.record(t, "7", "g-live-1")
	f.record(t, "8", "g-lost-attempt")

	require.NoError(t, w.parts().Cleanup(context.Background(), f.env))

	order := []string{"objects.old-names", "objects.abandoned", "objects.drop-state", "vectors.remove", "counters.remove", "db.drop elitea_v2_pre_guid"}
	last := -1
	for _, call := range order {
		i := w.index(call)
		require.Greater(t, i, last, "%s is out of order in %v", call, w.calls)
		last = i
	}
	require.Equal(t, []string{"g-live-1", "g-lost-attempt"}, w.abandoned[0])
	require.Equal(t, w.live, w.kept, "the live prefixes are kept")
	require.False(t, w.databases["elitea_v2_pre_guid"])
	require.True(t, w.databases["elitea_v2"], "the converted database is never dropped")
}

func TestARepeatedCleanUpDoesNotDoTheFinishedPartsAgain(t *testing.T) {
	w := newCleanWorld()
	f := newCleanEnv(t, upgrade.StateFinished, true)
	w.fail["counters.remove"] = errors.New("nats is down")

	require.Error(t, w.parts().Cleanup(context.Background(), f.env))
	require.Equal(t, 1, w.count("objects.old-names"))
	require.True(t, w.databases["elitea_v2_pre_guid"], "a part failed, so the old database stays")
	require.Zero(t, w.count("db.drop elitea_v2_pre_guid"))

	delete(w.fail, "counters.remove")
	require.NoError(t, w.parts().Cleanup(context.Background(), f.env))
	require.Equal(t, 1, w.count("objects.old-names"), "the objects were cleaned the first time")
	require.Equal(t, 1, w.count("vectors.remove"))
	require.Equal(t, 2, w.count("counters.remove"))
	require.False(t, w.databases["elitea_v2_pre_guid"])
}

func TestTheOldDatabaseIsNotDroppedWhenAnyPartFailed(t *testing.T) {
	for _, part := range []string{"objects.old-names", "objects.abandoned", "objects.drop-state", "vectors.remove", "counters.remove"} {
		w := newCleanWorld()
		w.fail[part] = errors.New("failed")
		f := newCleanEnv(t, upgrade.StateFinished, true)
		err := w.parts().Cleanup(context.Background(), f.env)
		require.Error(t, err, part)
		require.True(t, w.databases["elitea_v2_pre_guid"], "%s failed and the old database went", part)
	}
}

func TestTheOldDatabaseIsNotDroppedWhenTheLiveOneIsMissing(t *testing.T) {
	w := newCleanWorld()
	delete(w.databases, "elitea_v2")
	f := newCleanEnv(t, upgrade.StateFinished, true)
	err := w.parts().Cleanup(context.Background(), f.env)
	require.ErrorContains(t, err, "only copy of the data")
	require.True(t, w.databases["elitea_v2_pre_guid"])
}

func TestAFinishedRunThatWasNeverSwappedDropsNothing(t *testing.T) {
	w := newCleanWorld()
	f := newCleanEnv(t, upgrade.StateFinished, false)
	require.Error(t, w.parts().Cleanup(context.Background(), f.env))
	require.Empty(t, w.calls)
}

func TestNoLiveGUIDWithRecordedPrefixesDeletesNothing(t *testing.T) {
	w := newCleanWorld()
	w.live = map[string]bool{}
	f := newCleanEnv(t, upgrade.StateFinished, true)
	f.record(t, "7", "g-live-1")

	err := w.parts().Cleanup(context.Background(), f.env)

	require.ErrorContains(t, err, "no live project GUID is known")
	require.Zero(t, w.count("objects.old-names"))
	require.Zero(t, w.count("objects.abandoned"), "every prefix would look abandoned")
	require.True(t, w.databases["elitea_v2_pre_guid"])
}

func TestTablesThatAreGoneMeanTheObjectsWereCleanedBefore(t *testing.T) {
	w := newCleanWorld()
	w.liveErr = upgrade.ErrStateGone
	f := newCleanEnv(t, upgrade.StateFinished, true)
	require.NoError(t, w.parts().Cleanup(context.Background(), f.env))
	require.Zero(t, w.count("objects.old-names"))
	require.False(t, w.databases["elitea_v2_pre_guid"])
}

func TestVectorKeysThatStayAreAWarningAndNotAFailure(t *testing.T) {
	w := newCleanWorld()
	w.fail["vectors.remove"] = fmt.Errorf("%w: the service reads the number", upgrade.ErrKeysKept)
	f := newCleanEnv(t, upgrade.StateFinished, true)
	require.NoError(t, w.parts().Cleanup(context.Background(), f.env))
	require.False(t, w.databases["elitea_v2_pre_guid"], "the old database goes: the kept keys are no reason to keep it")
}

func TestOnlyTheCopiesOfFailedRunsAreDroppedByName(t *testing.T) {
	w := newCleanWorld()
	for _, name := range []string{
		"elitea_v2_failed_20261201t0900", "elitea_v2_failed_r1", // made by this program
		"elitea_v2_failed_", "elitea_v2_failed_a-b", "elitea_v2_failed_x y", // not a run id
		"elitea_v2_failed_" + strings.Repeat("a", 33),       // too long
		"elitea_v2x_failed_r1", "other_elitea_v2_failed_r1", // another database
	} {
		w.databases[name] = true
	}
	f := newCleanEnv(t, upgrade.StateFinished, true)
	require.NoError(t, w.parts().Cleanup(context.Background(), f.env))
	var gone []string
	for call := range slices.Values(w.calls) {
		if name, ok := strings.CutPrefix(call, "db.drop "); ok && strings.Contains(name, "_failed_") {
			gone = append(gone, name)
		}
	}
	require.ElementsMatch(t, []string{"elitea_v2_failed_20261201t0900", "elitea_v2_failed_r1"}, gone)
	require.True(t, w.databases["elitea_v2x_failed_r1"])
}

func TestACleanUpOfAReturnedRunTouchesNoOldNameAndNoOldDatabase(t *testing.T) {
	w := newCleanWorld()
	w.databases["elitea_v2_failed_r1"] = true
	f := newCleanEnv(t, upgrade.StateReturned, false)
	f.record(t, "7", "g-attempt-1")

	require.NoError(t, w.parts().Cleanup(context.Background(), f.env))

	for _, forbidden := range []string{"objects.old-names", "objects.drop-state", "objects.live", "vectors.remove", "counters.remove", "db.drop elitea_v2_pre_guid", "db.drop elitea_v2"} {
		require.Zero(t, w.count(forbidden), "%s ran for a returned run: %v", forbidden, w.calls)
	}
	require.Equal(t, [][]string{{"g-attempt-1"}}, w.abandoned)
	require.Empty(t, w.kept, "a returned run keeps no prefix: the platform uses the numbers")
	require.False(t, w.databases["elitea_v2_failed_r1"])
	require.True(t, w.databases["elitea_v2"])
	require.True(t, w.databases["elitea_v2_pre_guid"])
}

func TestWhatTheRunSavedIsForgottenAfterTheCleanUp(t *testing.T) {
	w := newCleanWorld()
	f := newCleanEnv(t, upgrade.StateFinished, true)
	f.record(t, "7", "g-live-1")
	_, err := f.env.Ledger.SaveOnce(context.Background(), upgrade.ScopeRun, "other", "k", []byte("v"))
	require.NoError(t, err)

	require.NoError(t, w.parts().Cleanup(context.Background(), f.env))

	_, ok := f.store.SavedValue(upgrade.ScopeStable, "r1", upgrade.StoredPrefixKind, "7|g-live-1")
	require.False(t, ok)
	_, ok = f.store.SavedValue(upgrade.ScopeRun, "r1", "other", "k")
	require.False(t, ok)
}

func TestAStateThatIsNotFinishedOrReturnedIsRefused(t *testing.T) {
	for _, state := range []upgrade.State{upgrade.StateActive, upgrade.StateHeld, upgrade.StateFailed} {
		w := newCleanWorld()
		f := newCleanEnv(t, state, false)
		require.Error(t, w.parts().Cleanup(context.Background(), f.env), state)
		require.Empty(t, w.calls)
	}
}
