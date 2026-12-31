package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

func lookupOf(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

// withFakes installs the fakes of upgradetest for the length of one test.
func withFakes(t *testing.T, w *upgradetest.World, store upgrade.StateStore) {
	t.Helper()
	saved, savedStore := factories, newUpgradeStore
	t.Cleanup(func() { factories, newUpgradeStore = saved, savedStore })
	newUpgradeStore = func(string, string) upgrade.StateStore { return store }
	factories = upgradeFactories{
		Mode:      func(*upgradeEnv) (upgrade.ModeDetector, error) { return upgradetest.FakeMode{W: w}, nil },
		Surveyor:  func(*upgradeEnv) (upgrade.Surveyor, error) { return upgradetest.FakeSurveyor{W: w}, nil },
		Fence:     func(*upgradeEnv) (upgrade.Fence, error) { return upgradetest.FakeFence{W: w}, nil },
		DB:        func(*upgradeEnv) (upgrade.DBCopier, error) { return upgradetest.FakeDB{W: w}, nil },
		Drain:     func(*upgradeEnv) (upgrade.Drainer, error) { return upgradetest.FakeDrain{W: w}, nil },
		Converter: func(*upgradeEnv) (upgrade.Converter, error) { return upgradetest.FakeConverter{W: w}, nil },
		Stored:    func(*upgradeEnv) (upgrade.StoredObjects, error) { return upgradetest.FakeStored{W: w}, nil },
		Settings:  func(*upgradeEnv) (upgrade.SettingsTranslator, error) { return upgradetest.FakeSettings{W: w}, nil },
		Check:     func(*upgradeEnv) (upgrade.SelfCheck, error) { return upgradetest.FakeCheck{W: w}, nil },
		Opener:    func(*upgradeEnv) (upgrade.Opener, error) { return upgradetest.FakeOpener{W: w}, nil },
		Cleaner:   func(*upgradeEnv) (upgrade.Cleaner, error) { return upgradetest.FakeCleaner{W: w}, nil },
		Exporter:  func(*upgradeEnv) (upgrade.MappingExporter, error) { return upgradetest.FakeExporter{W: w}, nil },
	}
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

var upgradeEnvVars = map[string]string{
	"DATABASE_URL":            "postgres://u:hunter2@db:5432/app?sslmode=disable",
	"AGENTSTATE_DATABASE_URL": "postgres://u:hunter2@db:5432/app_agentstate",
}

func TestRunUpgradeUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	require.Equal(t, upgrade.ExitUsage, runUpgrade([]string{"--force"}, &out, &errOut))
	require.Contains(t, errOut.String(), "usage: elitea-migrate upgrade")
	errOut.Reset()
	require.Equal(t, upgrade.ExitUsage, runUpgrade([]string{"open", "now"}, &out, &errOut))
	for _, bad := range [][]string{{"start"}, {"start", "x"}, {"start", "-1"}, {"start", "0", "1"}} {
		require.Equal(t, upgrade.ExitUsage, runUpgrade(bad, &out, &errOut), "%v", bad)
	}
	errOut.Reset()
	require.Equal(t, upgrade.ExitOK, runUpgrade([]string{"help"}, &out, &errOut))
	require.Contains(t, errOut.String(), "mapping-export")
}

func TestUpgradeNeedsTheMainDatabase(t *testing.T) {
	err := runUpgradeWith(context.Background(), "upgrade", quiet, io.Discard, lookupOf(nil))
	require.Equal(t, upgrade.ExitUsage, upgrade.ExitCode(err))
	err = runUpgradeWith(context.Background(), "upgrade", quiet, io.Discard, lookupOf(map[string]string{"DATABASE_URL": "postgres://u:hunter2@db/"}))
	require.Equal(t, upgrade.ExitUsage, upgrade.ExitCode(err))
	require.NotContains(t, err.Error(), "hunter2")
	// A value that is not a number never turns a bound off.
	err = runUpgradeWith(context.Background(), "upgrade", quiet, io.Discard, lookupOf(map[string]string{
		"DATABASE_URL": "postgres://u@db/app", upgrade.EnvWindowMaxSeconds: "soon",
	}))
	require.Equal(t, upgrade.ExitUsage, upgrade.ExitCode(err))
}

func TestAnUnwiredPartIsFoundBeforeAnythingChanges(t *testing.T) {
	saved := factories
	t.Cleanup(func() { factories = saved })
	factories = upgradeFactories{}
	err := runUpgradeWith(context.Background(), "upgrade", quiet, io.Discard, lookupOf(upgradeEnvVars))
	require.Equal(t, upgrade.ExitFailed, upgrade.ExitCode(err))
	require.ErrorIs(t, err, upgrade.ErrNotWired)
	for _, part := range []string{"mode", "fence", "db", "converter", "stored", "opener"} {
		require.Contains(t, err.Error(), part)
	}
}

func TestEveryCommandRunsItsOwnParts(t *testing.T) {
	w := upgradetest.NewWorld()
	store := upgradetest.NewMemStore()
	withFakes(t, w, store)
	run := func(command string) (string, error) {
		var out bytes.Buffer
		err := runUpgradeWith(context.Background(), command, quiet, &out, lookupOf(upgradeEnvVars))
		return out.String(), err
	}
	// The fakes know the names app and app_agentstate, as the DSNs do.
	out, err := run("upgrade")
	require.NoError(t, err)
	require.Contains(t, out, "Window table")
	require.True(t, w.Called("DB.Swap"))

	w.Reset()
	_, err = run("start")
	require.NoError(t, err)
	require.True(t, w.Called("Opener.Start.0"))
	require.False(t, w.Called("Opener.Open"), "start is not the open step")
	require.False(t, w.Called("Fence.Probe"), "start makes and uses only its own parts")

	w.Reset()
	out, err = run("open")
	require.NoError(t, err)
	require.True(t, w.Called("Opener.Open"))
	require.Contains(t, out, "B10 open")
	require.False(t, w.Called("Fence.Probe"), "open makes and uses only its own parts")

	w.Reset()
	out, err = run("mapping-export")
	require.NoError(t, err)
	require.Equal(t, "kind,old,guid\n", out, "the export is the only thing on the standard output")
	require.Equal(t, []string{"Exporter.Export"}, w.Calls())

	w.Reset()
	_, err = run("cleanup")
	require.NoError(t, err)
	require.False(t, w.Called("Cleaner.Cleanup"), "the keep time has not passed")

	w.Reset()
	_, err = run("watchdog")
	require.NoError(t, err)
	_, err = run("return")
	require.NoError(t, err)
	require.Empty(t, w.Calls(), "no run is open")
}

func TestTheExitCodeIsTheCodeOfTheOutcome(t *testing.T) {
	w := upgradetest.NewWorld()
	store := upgradetest.NewMemStore()
	withFakes(t, w, store)
	w.FailOnce("Check.Run", io.ErrUnexpectedEOF)
	err := runUpgradeWith(context.Background(), "upgrade", quiet, io.Discard, lookupOf(upgradeEnvVars))
	require.Equal(t, upgrade.ExitReturned, upgrade.ExitCode(err))
	require.Equal(t, 6, upgrade.ExitCode(err))
	w.Heal()
	w.FailOnce("Surveyor.CheckInputs", upgrade.Refusef("a key ring is not mounted"))
	err = runUpgradeWith(context.Background(), "upgrade", quiet, io.Discard, lookupOf(upgradeEnvVars))
	require.Equal(t, upgrade.ExitRefused, upgrade.ExitCode(err))
	w.Heal()
	w.FailOnce("Drain.PurgeStreams", io.ErrUnexpectedEOF)
	err = runUpgradeWith(context.Background(), "upgrade", quiet, io.Discard, lookupOf(upgradeEnvVars))
	require.Equal(t, upgrade.ExitHeld, upgrade.ExitCode(err))
	require.False(t, strings.Contains(err.Error(), "hunter2"))
}
