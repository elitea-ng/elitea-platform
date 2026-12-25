package upgrade_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func helmHints() upgrade.Hints { return upgrade.Hints{Release: "elitea", Namespace: "platform"} }

func lookupFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestTheHintsComeFromTheEnvironmentOfTheJob(t *testing.T) {
	require.Equal(t, upgrade.Hints{Release: "elitea", Namespace: "platform"},
		upgrade.HintsFromEnv(lookupFrom(map[string]string{"ELITEA_UPGRADE_RELEASE": "elitea", "ELITEA_UPGRADE_NAMESPACE": "platform"})))
	require.Equal(t, upgrade.Hints{Compose: true},
		upgrade.HintsFromEnv(lookupFrom(map[string]string{"ELITEA_CONTAINER_SOCKET": "/run/engine.sock"})))
	require.Equal(t, upgrade.Hints{Native: true},
		upgrade.HintsFromEnv(lookupFrom(map[string]string{"ELITEA_UPGRADE_NATIVE_STATE_DIR": "/state", "ELITEA_CONTAINER_SOCKET": "/dev/null"})))
	require.Equal(t, upgrade.Hints{}, upgrade.HintsFromEnv(lookupFrom(nil)))
}

func TestTheNoteOfARunHeldAfterTheSwapNamesTheCommandToGoOn(t *testing.T) {
	run := upgrade.Run{State: upgrade.StateHeld, Phase: upgrade.PhaseSwapped, Message: "NATS is down", Databases: []upgrade.Database{{Role: upgrade.RoleMain, Name: "app"}}}
	note := upgrade.StopNote(run, helmHints())
	require.Contains(t, note, "STOPPED AFTER THE SWAP")
	require.Contains(t, note, "stays in maintenance")
	require.Contains(t, note, "NATS is down")
	require.Contains(t, note, "To go on: run the same \"helm upgrade\" command again")
	require.Contains(t, note, "Argo CD: sync")
	require.Contains(t, note, "no way back by name")
	require.Contains(t, note, "app_pre_guid")
	require.NotContains(t, note, "helm rollback", "a rollback across the swap is never advised")

	run.Phase = upgrade.PhaseOpen
	note = upgrade.StopNote(run, helmHints())
	require.Contains(t, note, "kubectl -n platform create job upgrade-open-by-hand --from=$(kubectl -n platform get cronjob -l app.kubernetes.io/instance=elitea,app.kubernetes.io/component=upgrade-open-by-hand -o name)")
	require.Contains(t, upgrade.StopNote(run, upgrade.Hints{Compose: true}), "run --rm elitea-upgrade-open")
	require.Contains(t, upgrade.StopNote(run, upgrade.Hints{}), "elitea-migrate upgrade open")
}

func TestTheNoteOfARunThatStoppedBeforeTheSwap(t *testing.T) {
	run := upgrade.Run{State: upgrade.StateActive, Phase: upgrade.PhaseWork}
	note := upgrade.StopNote(run, helmHints())
	require.Contains(t, note, "NO INSTANCE HOLDS IT")
	require.Contains(t, note, "the watchdog returns it")
	require.Contains(t, note, "To go back now: helm rollback elitea -n platform")
	require.Contains(t, note, "To go on: run the same \"helm upgrade\"")

	require.Contains(t, upgrade.StopNote(upgrade.Run{State: upgrade.StateReturned, Message: "a check failed"}, helmHints()), "BACK IN THE OLD STATE")
	require.Contains(t, upgrade.StopNote(upgrade.Run{State: upgrade.StateFailed, Refused: true}, helmHints()), "BEFORE ANYTHING WAS CHANGED")
	require.Empty(t, upgrade.StopNote(upgrade.Run{State: upgrade.StateFinished, Phase: upgrade.PhaseDone}, helmHints()))
}

// The end of a Job that failed says where the run stands and what to type, with
// the plain output that "kubectl logs" shows, and the same text for the pod.
func TestAFailedUpgradeEndsWithTheNoteAndTheCommand(t *testing.T) {
	h := newHarness(t)
	var sunk []string
	h.mutate = func(d *upgrade.Deps) {
		d.Hints = helmHints()
		d.Notice = func(s string) { sunk = append(sunk, s) }
	}
	h.w.FailOnce("Drain.PurgeStreams", errors.New("NATS is down"))
	exitOf(t, h.upgrade(), upgrade.ExitHeld)
	out := h.out.String()
	require.Contains(t, out, "THE UPGRADE HAS STOPPED AFTER THE SWAP")
	require.Contains(t, out, "run the same \"helm upgrade\" command again")
	require.Len(t, sunk, 1, "the note also goes to the termination message")
	require.Equal(t, 1, strings.Count(out, "THE UPGRADE HAS STOPPED AFTER THE SWAP"))

	// A failed open step names the open command.
	h.out.Reset()
	require.NoError(t, h.upgrade())
	h.w.FailOnce("Opener.Health", errors.New("a chat turn failed"))
	exitOf(t, h.open(), upgrade.ExitHeld)
	require.Contains(t, h.out.String(), "create job upgrade-open-by-hand")
}

func TestAFinishedUpgradeSaysNothingOfAStop(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.upgrade())
	require.NoError(t, h.open())
	require.NotContains(t, h.out.String(), "HAS STOPPED")
}

// A Job that was killed says nothing. The watchdog says it, every time it finds
// the run, and only after the heartbeat is stale.
func TestTheWatchdogSaysWhereAStoppedRunStands(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Hints = helmHints() }
	require.NoError(t, h.upgrade())
	h.out.Reset()
	watchdog := func() {
		wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Watchdog(ctxT(t)) })
		require.False(t, wasKilled)
		require.NoError(t, err)
	}
	watchdog()
	require.NotContains(t, h.out.String(), "HAS STOPPED", "a recent heartbeat: the next instance may still come")
	h.clock.Advance(time.Hour)
	watchdog()
	require.Contains(t, h.out.String(), "THE UPGRADE HAS STOPPED AFTER THE SWAP")
	require.Contains(t, h.out.String(), "run the same \"helm upgrade\" command again")
	watchdog()
	require.Equal(t, 2, strings.Count(h.out.String(), "THE UPGRADE HAS STOPPED AFTER THE SWAP"), "every pass says it again")
}

func TestTheWatchdogSaysThatItPutThePlatformBack(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Hints = helmHints() }
	stuckInTheWindow(t, h)
	h.clock.Advance(11 * time.Minute)
	wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Watchdog(ctxT(t)) })
	require.False(t, wasKilled)
	require.NoError(t, err)
	require.Contains(t, h.out.String(), "BACK IN THE OLD STATE")
}

// A Job that is told to stop is followed by another one, which resumes. The one
// that stops must not send a person to a rollback: that would disturb the next.
func TestAnInstanceToldToStopDoesNotAskForAPerson(t *testing.T) {
	h := newHarness(t)
	var sunk []string
	h.mutate = func(d *upgrade.Deps) {
		d.Hints = helmHints()
		d.Notice = func(s string) { sunk = append(sunk, s) }
	}
	ctx, cancel := context.WithCancel(ctxT(t))
	defer cancel()
	h.w.OnCall = func(call string) {
		if call == "Converter.Convert:copy" {
			cancel()
		}
	}
	require.ErrorIs(t, h.orch().Upgrade(ctx), upgrade.ErrInterrupted)
	out := h.out.String()
	require.Contains(t, out, "THE UPGRADE GOES ON")
	require.Contains(t, out, "nothing to do now")
	require.NotContains(t, out, "THE UPGRADE HAS STOPPED")
	require.NotContains(t, out, "helm rollback")
	require.Len(t, sunk, 1)
	require.NotContains(t, sunk[0], "helm rollback")
}

func TestAnInstanceThatFindsAnotherAtWorkDoesNotAskForAPerson(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) {
		d.Hints = helmHints()
		d.Bounds.LockWait = 30 * time.Millisecond
	}
	stuckInTheWindow(t, h)
	holder, err := h.store.Acquire(ctxT(t), 0)
	require.NoError(t, err)
	defer func() { _ = holder.Release(context.Background()) }()
	h.out.Reset()
	require.ErrorIs(t, h.upgrade(), upgrade.ErrBusy)
	require.NotContains(t, h.out.String(), "THE UPGRADE HAS STOPPED")
	require.NotContains(t, h.out.String(), "helm rollback")
}

func TestTheNoteOfAnInstanceThatStoppedAfterTheSwapNamesNoWayBack(t *testing.T) {
	run := upgrade.Run{State: upgrade.StateActive, Phase: upgrade.PhaseSwapped}
	for _, hints := range []upgrade.Hints{helmHints(), {Compose: true}, {Native: true}, {}} {
		note := upgrade.HandoverNote(run, hints)
		require.Contains(t, note, "the next instance works on")
		require.NotContains(t, note, "rollback")
		require.NotContains(t, note, "old state")
	}
	run.Phase = upgrade.PhaseWork
	require.Contains(t, upgrade.HandoverNote(run, helmHints()), "the watchdog puts the platform back")
}
