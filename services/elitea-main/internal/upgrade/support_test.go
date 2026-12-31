package upgrade_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

func lookupMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestBoundsFromEnv(t *testing.T) {
	b, err := upgrade.BoundsFromEnv(lookupMap(nil))
	require.NoError(t, err)
	require.Equal(t, upgrade.DefaultBounds(), b)
	require.Equal(t, 14400*time.Second, b.Window)
	require.Equal(t, 600*time.Second, b.RunsDrain)
	require.Equal(t, 14, b.KeepDays)

	b, err = upgrade.BoundsFromEnv(lookupMap(map[string]string{
		upgrade.EnvWindowMaxSeconds: "7200", upgrade.EnvDrainRunsSeconds: "60", upgrade.EnvKeepDays: "30",
	}))
	require.NoError(t, err)
	require.Equal(t, 2*time.Hour, b.Window)
	require.Equal(t, time.Minute, b.RunsDrain)
	require.Equal(t, 30, b.KeepDays)
	require.Greater(t, b.LockWait, b.Window, "a second instance waits as long as a first one can run")

	// A value that is not a number in range is an error: it never turns a check off.
	for k, v := range map[string]string{upgrade.EnvWindowMaxSeconds: "30", upgrade.EnvKeepDays: "0", upgrade.EnvDrainRunsSeconds: "-1"} {
		_, err = upgrade.BoundsFromEnv(lookupMap(map[string]string{k: v}))
		require.Error(t, err, k)
		require.Equal(t, upgrade.ExitUsage, upgrade.ExitCode(err))
	}
	_, err = upgrade.BoundsFromEnv(lookupMap(map[string]string{upgrade.EnvKeepDays: "soon"}))
	require.Error(t, err)
}

func TestDatabasesFromEnv(t *testing.T) {
	got, err := upgrade.DatabasesFromEnv(lookupMap(map[string]string{
		"DATABASE_URL":                  "postgres://u:secret@h:5432/elitea_v2?sslmode=disable",
		"AGENTSTATE_DATABASE_URL":       "postgres://u:secret@h:5432/elitea_v2_agentstate",
		"ELITEA_DEEPWIKI_DATABASE_URL":  "postgres://u:secret@h:5432/elitea_v2", // the same database: listed once
		"ELITEA_INVENTORY_DATABASE_URL": "postgres://u:secret@h:5432/inventory",
	}))
	require.NoError(t, err)
	require.Equal(t, []upgrade.Database{
		{Role: "main", Name: "elitea_v2"}, {Role: "agentstate", Name: "elitea_v2_agentstate"}, {Role: "inventory", Name: "inventory"},
	}, got)

	_, err = upgrade.DatabasesFromEnv(lookupMap(nil))
	require.ErrorIs(t, err, upgrade.ErrUsage)
	// A bad URL is named by its variable, and its text never reaches the message.
	_, err = upgrade.DatabasesFromEnv(lookupMap(map[string]string{"DATABASE_URL": "postgres://u:hunter2@h:99999999/db"}))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
	require.Contains(t, err.Error(), "DATABASE_URL")
	_, err = upgrade.DatabasesFromEnv(lookupMap(map[string]string{"DATABASE_URL": "postgres://u:hunter2@h/"}))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
}

func TestEstimateGrowsWithTheData(t *testing.T) {
	b := upgrade.DefaultBounds()
	small := upgrade.EstimateWindow(upgrade.Survey{DatabaseBytes: map[string]int64{"app": 1 << 30}, LargestUnits: []int64{100 << 20}}, b)
	big := upgrade.EstimateWindow(upgrade.Survey{
		DatabaseBytes: map[string]int64{"app": 500 << 30}, LargestUnits: []int64{20 << 30, 10 << 30},
		Objects: 40_000_000, Points: 200_000_000,
	}, b)
	require.Greater(t, big.Window, small.Window)
	require.Greater(t, big.DiskBytes, small.DiskBytes)
	// 1x the database, 2x the largest units that run at once, and the log.
	require.EqualValues(t, int64(1<<30)+2*(100<<20)+(1<<30)/10, small.DiskBytes)
	// The copy stops at 2.5 times the original.
	require.EqualValues(t, int64(1<<30)*5/2, small.CopyLimitBytes)
	require.Regexp(t, `^\d+m$`, small.HelmTimeout)
	require.Less(t, small.Low, 15*time.Minute, "nothing waits for the upload addresses of old servers: a small install has a short window")
	require.Greater(t, small.Window, small.Low, "the range has two ends")
}

func TestOnlyTheEightLargestUnitsCountForTheDisk(t *testing.T) {
	units := make([]int64, 20)
	for i := range units {
		units[i] = 10 << 20
	}
	e := upgrade.EstimateWindow(upgrade.Survey{DatabaseBytes: map[string]int64{"app": 1 << 30}, LargestUnits: units}, upgrade.DefaultBounds())
	require.EqualValues(t, int64(1<<30)+2*8*(10<<20)+(1<<30)/10, e.DiskBytes)
}

func TestWindowTable(t *testing.T) {
	start := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	run := upgrade.Run{
		ID: "abc", WindowStart: start, Swapped: start.Add(40 * time.Minute),
		Steps: []upgrade.StepTiming{
			{Step: "probe", Started: start.Add(-time.Minute), Finished: start, Outcome: "ok"},
			{Step: "copy", Started: start, Finished: start.Add(10 * time.Minute), Outcome: "ok"},
			{Step: "work:stored-objects", Started: start.Add(10 * time.Minute), Finished: start.Add(40 * time.Minute), Outcome: "ok"},
			{Step: "work:verify", Started: start.Add(40 * time.Minute)},
		},
	}
	table := upgrade.WindowTable(run)
	require.Contains(t, table, "run abc")
	require.Contains(t, table, "B5 copy of the databases")
	require.Contains(t, table, "25%")
	require.Contains(t, table, "75%")
	require.Contains(t, table, "not finished")
	require.Contains(t, table, "40m0s")
	require.False(t, strings.Contains(table, "probes 100%"))
}

func TestCleanupIsDueAfterTheKeepTime(t *testing.T) {
	finished := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	run := upgrade.Run{State: upgrade.StateFinished, Finished: finished}
	require.False(t, upgrade.CleanupDue(run, finished.AddDate(0, 0, 13), 14))
	require.True(t, upgrade.CleanupDue(run, finished.AddDate(0, 0, 14), 14))
	run.Cleaned = finished.AddDate(0, 0, 14)
	require.False(t, upgrade.CleanupDue(run, finished.AddDate(0, 0, 40), 14), "once")
	require.True(t, upgrade.CleanupDue(upgrade.Run{State: upgrade.StateReturned, Finished: finished}, finished.AddDate(0, 0, 14), 14), "a returned run leaves objects and copies")
	require.False(t, upgrade.CleanupDue(upgrade.Run{State: upgrade.StateReturned, Finished: finished}, finished.AddDate(0, 0, 13), 14))
	require.False(t, upgrade.CleanupDue(upgrade.Run{State: upgrade.StateFailed, Finished: finished}, finished.AddDate(1, 0, 0), 14), "a run that failed before anything was fenced leaves nothing")
	require.False(t, upgrade.CleanupDue(upgrade.Run{State: upgrade.StateActive}, finished.AddDate(1, 0, 0), 14))
}

func TestCleanupCommand(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Cleaner = upgradetest.FakeCleaner{W: h.w} }
	require.NoError(t, h.upgrade())
	require.NoError(t, h.open())
	run := func() error { return h.orch().Cleanup(ctxT(t)) }

	require.NoError(t, run())
	require.False(t, h.w.Called("Cleaner.Cleanup"), "the keep time has not passed")
	h.clock.Advance(14*24*time.Hour + time.Minute)
	require.NoError(t, run())
	require.Equal(t, 1, h.w.Count("Cleaner.Cleanup"))
	require.False(t, h.latest().Cleaned.IsZero())
	require.NoError(t, run())
	require.Equal(t, 1, h.w.Count("Cleaner.Cleanup"), "a run is cleaned once")
}

func TestCleanupWithoutAPartIsFoundBeforeAnythingChanges(t *testing.T) {
	h := newHarness(t)
	exitOf(t, h.orch().Cleanup(ctxT(t)), upgrade.ExitFailed)
	exitOf(t, h.orch().MappingExport(ctxT(t), &strings.Builder{}), upgrade.ExitFailed)
}

func TestMappingExportCallsTheExporter(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Exporter = upgradetest.FakeExporter{W: h.w} }
	var out strings.Builder
	require.NoError(t, h.orch().MappingExport(ctxT(t), &out))
	require.Equal(t, "kind,old,guid\n", out.String())
	require.False(t, h.store.Created, "an export touches no state")
}

// A real upgrade of about 1,055 projects, 2,100 users, 452 tables and 2.1
// million rows took 1 h 47 min: migrations 43 min 35 s, conversion 38 min 8 s,
// the wait for open runs 10 min, verify 2 min 44 s. The estimate of bytes alone
// said 17 min 53 s. The range must hold the real time and be honest about the
// projects (issue 4982).
func TestEstimateCountsTheProjectsAndTheWaitForRuns(t *testing.T) {
	b := upgrade.DefaultBounds()
	got := upgrade.EstimateWindow(upgrade.Survey{
		DatabaseBytes: map[string]int64{"app": 6 << 30}, LargestUnits: []int64{200 << 20},
		Projects: 1055, Objects: 100_000,
	}, b)
	took := 107 * time.Minute
	require.Less(t, got.Low, took, "the short end is below what happened")
	require.Greater(t, got.Window, took, "the long end is above what happened")
	require.Greater(t, got.Low, 80*time.Minute, "the short end counts the migrations and the conversion of every project")
	few := upgrade.EstimateWindow(upgrade.Survey{DatabaseBytes: map[string]int64{"app": 6 << 30}, LargestUnits: []int64{200 << 20}, Projects: 5, Objects: 100_000}, b)
	require.Greater(t, got.Low, few.Low+60*time.Minute, "the same bytes and more projects: a longer window")
	require.Regexp(t, `^\d+h\d+m0s to \d+h\d+m0s$`, got.Range())

	// The whole wait for open runs is in the long end, and only there.
	noWait := b
	noWait.RunsDrain = 0
	less := upgrade.EstimateWindow(upgrade.Survey{DatabaseBytes: map[string]int64{"app": 6 << 30}, Projects: 1055}, noWait)
	more := upgrade.EstimateWindow(upgrade.Survey{DatabaseBytes: map[string]int64{"app": 6 << 30}, Projects: 1055}, b)
	require.Equal(t, less.Low, more.Low)
	require.Equal(t, b.RunsDrain, more.Window-less.Window)
}

// The refusal compares the measured figure plus the whole wait for open runs with
// the longest window. The slower figure is a margin for the Helm timeout; it is
// not a reason to turn an installation away. About 1,900 projects take under three
// hours at the measured rates and fit the default bound of four hours, although the
// slower figure is over it.
func TestTheRefusalUsesTheMeasuredFigurePlusTheWaitForRuns(t *testing.T) {
	b := upgrade.DefaultBounds()
	got := upgrade.EstimateWindow(upgrade.Survey{
		DatabaseBytes: map[string]int64{"app": 6 << 30}, LargestUnits: []int64{200 << 20},
		Projects: 1900, Objects: 100_000,
	}, b)
	require.Equal(t, got.Low+b.RunsDrain, got.Needed)
	require.LessOrEqual(t, got.Needed, b.Window, "1,900 projects are accepted at the default bound")
	require.Greater(t, got.Window, b.Window, "the slower figure is over the bound, and does not refuse")
	require.Greater(t, got.Needed, upgrade.EstimateWindow(upgrade.Survey{DatabaseBytes: map[string]int64{"app": 6 << 30}, Projects: 1055}, b).Needed)
}

// After the swap the Helm timeout has room for the start steps and the open step.
func TestTheHelmTimeoutHasRoomForTheStepsAfterTheSwap(t *testing.T) {
	b := upgrade.DefaultBounds()
	small := upgrade.EstimateWindow(upgrade.Survey{DatabaseBytes: map[string]int64{"app": 1 << 30}}, b)
	require.Regexp(t, `^\d+m$`, small.HelmTimeout)
	minutes, err := strconv.Atoi(strings.TrimSuffix(small.HelmTimeout, "m"))
	require.NoError(t, err)
	need := small.Window + b.PhaseA + 20*time.Minute
	require.GreaterOrEqual(t, time.Duration(minutes)*time.Minute, need, "the window, the probes and 20 minutes after the swap")
	require.Less(t, time.Duration(minutes)*time.Minute, need+5*time.Minute, "rounded up to five minutes and no more")
	require.LessOrEqual(t, minutes, 60, "a small installation does not get a long timeout")
}
