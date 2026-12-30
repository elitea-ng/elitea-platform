package upgrade_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

func (h *harness) start(wave int) error {
	wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Start(ctxT(h.t), wave) })
	require.False(h.t, wasKilled)
	return err
}

func TestStartDoesNothingWhenNoRunWaits(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.start(0))
	require.NoError(t, h.start(1))
	require.False(t, h.w.Called("Opener.Start.0"), "a new install or a converted database has nothing to start")
	require.Empty(t, h.w.Calls())
}

func TestStartRunsTheWaveAfterTheSwapAndChangesNoRecord(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.upgrade())
	before := h.latest()
	require.NoError(t, h.start(0))
	require.True(t, h.w.Called("Opener.Start.0"))
	require.False(t, h.w.Called("Opener.Start.1"), "only the wave that was asked for")
	require.False(t, h.w.Called("Opener.Open"), "the open step is the end, and start is not the open step")
	require.NoError(t, h.start(1))
	require.True(t, h.w.Called("Opener.Start.1"))
	after := h.latest()
	require.Equal(t, before.Phase, after.Phase)
	require.Equal(t, before.State, after.State)
	// a repeated start is fine, and the open step still ends the run
	require.NoError(t, h.start(0))
	require.NoError(t, h.open())
	require.Equal(t, upgrade.StateFinished, h.latest().State)
	// after the end there is nothing to start
	h.w.Reset()
	require.NoError(t, h.start(0))
	require.Empty(t, h.w.Calls())
}

func TestStartRefusesToRunBeforeTheSwap(t *testing.T) {
	h := newHarness(t)
	h.killAt("before:work:convert")
	wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
	require.True(t, wasKilled)
	h.noKill()
	err := h.start(0)
	exitOf(t, err, upgrade.ExitFailed)
	require.False(t, h.w.Called("Opener.Start.0"), "no server may start before the pre step ends")
}

func TestStartFailsWithTheErrorOfTheStep(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.upgrade())
	h.w.FailOnce("Opener.Start.0", errors.New("elitea-main still runs the old image"))
	err := h.start(0)
	exitOf(t, err, upgrade.ExitFailed)
	require.ErrorContains(t, err, "elitea-main still runs the old image")
	require.NoError(t, h.start(0), "the next try goes on")
}

func TestStartRefusesANegativeWave(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.upgrade())
	exitOf(t, h.start(-1), upgrade.ExitUsage)
}

// versionRefuser is an opener that finds a Deployment of the old version.
type versionRefuser struct {
	upgradetest.FakeOpener
	err error
}

func (v versionRefuser) CheckVersions(context.Context, upgrade.Env) error { return v.err }

func TestOpenRefusesAnOldVersionBeforeItRecordsAnything(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.upgrade())
	before := h.latest()
	h.mutate = func(d *upgrade.Deps) {
		d.Opener = versionRefuser{FakeOpener: upgradetest.FakeOpener{W: h.w}, err: upgrade.Refusef("elitea-worker still carries the old version")}
	}
	err := h.open()
	exitOf(t, err, upgrade.ExitRefused)
	require.ErrorContains(t, err, "elitea-worker")
	require.False(t, h.w.Called("Opener.Open"), "nothing is started")
	require.Equal(t, before.Phase, h.latest().Phase, "the run is as it was: a retry goes on")
	require.Equal(t, before.State, h.latest().State)
	h.mutate = nil
	require.NoError(t, h.open())
	require.Equal(t, upgrade.StateFinished, h.latest().State)
}
