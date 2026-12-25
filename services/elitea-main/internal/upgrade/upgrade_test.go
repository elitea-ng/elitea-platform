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

func TestExitCodes(t *testing.T) {
	require.Equal(t, 0, upgrade.ExitCode(nil))
	require.Equal(t, 3, upgrade.ExitCode(upgrade.Refusef("a secret does not open")))
	require.Equal(t, 3, upgrade.ExitCode(errors.Join(errors.New("x"), upgrade.Refuse(errors.New("y")))))
	require.Equal(t, 2, upgrade.ExitCode(upgrade.ErrUsage))
	require.Equal(t, 1, upgrade.ExitCode(errors.New("plain")))
	require.Equal(t, 6, upgrade.ExitCode(&upgrade.ExitError{Code: upgrade.ExitReturned, Err: errors.New("x")}))
	require.Equal(t, 7, upgrade.ExitCode(&upgrade.ExitError{Code: upgrade.ExitHeld}))
	// An explicit code wins over the sentinel that it wraps.
	require.Equal(t, 6, upgrade.ExitCode(&upgrade.ExitError{Code: 6, Err: upgrade.Refusef("x")}))
	require.NoError(t, upgrade.Refuse(nil))
}

func TestHappyPathRunsTheStepsInOrder(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.upgrade())

	order := []string{
		"Surveyor.CheckInputs", "DB.Probe", "Fence.Probe", "Surveyor.Survey",
		"Drain.PurgeCounters", "Fence.Record", "Drain.EnterMaintenance", "Drain.WaitRuns",
		"Fence.Stop:1", "Drain.Settle", "Fence.Stop:2", "DB.Guard", "Fence.Prove", "Fence.Watch",
		"DB.Copy", "Converter.Migrate:copy", "Converter.Prepare:copy", "Stored.Run", "Converter.Convert:copy",
		"Settings.Translate", "Converter.Verify", "Check.Run", "Fence.Prove", "Fence.WatchStopped", "DB.Swap", "Drain.PurgeStreams",
	}
	calls := h.w.Calls()
	at := -1
	for _, want := range order {
		next := -1
		for i := at + 1; i < len(calls); i++ {
			if calls[i] == want {
				next = i
				break
			}
		}
		require.GreaterOrEqual(t, next, 0, "%s is missing or out of order in %v", want, calls)
		at = next
	}
	run := h.latest()
	require.Equal(t, upgrade.StateActive, run.State)
	require.Equal(t, upgrade.PhaseSwapped, run.Phase)
	require.False(t, run.WindowStart.IsZero())
	require.False(t, run.LastWriterStopped.IsZero())
	require.False(t, run.Swapped.IsZero())
	require.Equal(t, run.LastWriterStopped, h.seen.LastWriterStopped, "the stored-objects pass is told when the last writer stopped")
	require.Equal(t, []string{"app_agentstate", "app"}, run.Intent.Order, "the main database is renamed last")
	h.requireSwappedWorld()
	require.False(t, h.store.Held(), "the lock is free after the pre step")
	require.Contains(t, h.out.String(), "B7 swap of the names")
	require.Contains(t, h.out.String(), "B6 conversion")
}

func TestOpenRestoresTheRenderedCountsAndTheMaintenanceValue(t *testing.T) {
	h := newHarness(t)
	h.w.With(func() { h.w.Maintenance = true }) // an operator had it on before
	require.NoError(t, h.upgrade())
	require.NoError(t, h.open())

	run := h.latest()
	require.Equal(t, upgrade.StateFinished, run.State)
	require.Equal(t, upgrade.PhaseDone, run.Phase)
	// The new manifest renders 4 workers, the saved record says 3: open restores
	// what the manifest renders.
	require.Equal(t, h.w.Rendered, fencedReplicas(h.w))
	h.w.With(func() { require.True(t, h.w.Maintenance, "the value before the upgrade is back") })
	require.Less(t, h.w.Index("Opener.Open"), h.w.Index("Opener.Health"))
	require.Less(t, h.w.Index("Opener.Health"), h.w.Index("Drain.LeaveMaintenance"))
	require.Contains(t, h.out.String(), "B10 open")

	// Open is idempotent: a second call changes nothing.
	h.w.Reset()
	require.NoError(t, h.open())
	require.Empty(t, h.w.Calls())
}

func TestRefusalBeforeTheWindowChangesNothing(t *testing.T) {
	h := newHarness(t)
	h.w.FailOnce("Surveyor.CheckInputs", upgrade.Refusef("the key ring is not mounted"))
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitRefused)
	require.Equal(t, original(), fencedReplicas(h.w))
	for _, call := range []string{"Fence.Record", "Fence.Stop:1", "Drain.EnterMaintenance", "DB.Copy"} {
		require.False(t, h.w.Called(call), call)
	}
	run := h.latest()
	require.Equal(t, upgrade.StateFailed, run.State)
	require.True(t, run.Refused)
	require.Equal(t, "refused", run.Cause)
}

func TestEveryProbeRunsAndAllProblemsAreReported(t *testing.T) {
	h := newHarness(t)
	h.w.FailOnce("DB.Probe", errors.New("no CREATEDB right"))
	h.w.FailOnce("Fence.Probe", errors.New("no right to scale"))
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitFailed)
	require.Contains(t, err.Error(), "no CREATEDB right")
	require.Contains(t, err.Error(), "no right to scale")
	require.Equal(t, upgrade.StateFailed, h.latest().State)
}

func TestFailureBeforeTheWindowMayRetry(t *testing.T) {
	h := newHarness(t)
	h.w.FailOnce("Surveyor.Survey", errors.New("the database is slow"))
	exitOf(t, h.upgrade(), upgrade.ExitFailed)
	require.NoError(t, h.upgrade(), "the next run starts a new record and finishes")
	require.Len(t, h.store.Runs(), 2)
	h.requireSwappedWorld()
}

// Every failure between the first stop and the swap puts the old state back.
func TestAnyFailureBeforeTheSwapReturnsThePlatform(t *testing.T) {
	calls := []string{
		"Drain.PurgeCounters", "Fence.Record", "Drain.EnterMaintenance", "Drain.WaitRuns", "Fence.Stop:1", "Drain.Settle",
		"Fence.Stop:2", "DB.Guard", "DB.Copy", "Converter.Migrate:copy", "Converter.Prepare:copy", "Stored.Run",
		"Converter.Convert:copy", "Settings.Translate", "Converter.Verify", "Check.Run", "DB.Swap",
	}
	for _, call := range calls {
		t.Run(call, func(t *testing.T) {
			h := newHarness(t)
			h.w.FailOnce(call, errors.New("boom"))
			err := h.upgrade()
			exitOf(t, err, upgrade.ExitReturned)
			run := h.latest()
			require.Equal(t, upgrade.StateReturned, run.State)
			require.Equal(t, "failed", run.Cause)
			h.requireOriginalWorld()
			h.w.With(func() { require.Zero(t, h.w.CounterSubjects) })
			require.False(t, h.store.Held())
			// Old servers come back in seconds: the original accepts connections
			// and the writers start before the copy is dropped.
			if h.w.Called("DB.DropCopies") {
				require.Less(t, h.w.Index("DB.Allow"), h.w.Index("Fence.Restore"))
				require.Less(t, h.w.Index("Fence.Restore"), h.w.Index("DB.DropCopies"))
			}
			require.Contains(t, h.out.String(), "return: old servers back")
		})
	}
}

func TestARefusalInsideTheWindowReturnsAndSaysSo(t *testing.T) {
	h := newHarness(t)
	h.w.FailOnce("Converter.Prepare:copy", upgrade.Refusef("a stored secret does not open"))
	exitOf(t, h.upgrade(), upgrade.ExitReturned)
	run := h.latest()
	require.True(t, run.Refused)
	require.Equal(t, "refused", run.Cause)
	require.Contains(t, run.Message, "stored secret")
	h.requireOriginalWorld()
}

func TestAFailedReturnIsTriedAgain(t *testing.T) {
	h := newHarness(t)
	h.w.FailOnce("Check.Run", errors.New("selfcheck failed"))
	h.w.FailOnce("Fence.Restore", errors.New("the API server is down"))
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitFailed)
	run := h.latest()
	require.Equal(t, upgrade.StateActive, run.State)
	require.Equal(t, upgrade.PhaseReturning, run.Phase)
	require.ElementsMatch(t, []string{"allow", "maintenance", "counters", "drop-copies"}, run.ReturnDone)

	// The next instance finishes only what is left.
	allowed := h.w.Count("DB.Allow")
	err = h.upgrade()
	exitOf(t, err, upgrade.ExitReturned)
	require.Equal(t, allowed, h.w.Count("DB.Allow"), "a part that finished is not done again")
	h.requireOriginalWorld()
}

func TestAWaitThatRunsOutDoesNotStopTheUpgrade(t *testing.T) {
	h := newHarness(t)
	h.w.OpenRuns = 4
	require.NoError(t, h.upgrade())
	h.requireSwappedWorld()
}

// A returned window never repeats by itself, and the next try starts clean.
func TestARetryAfterAReturnStartsANewRun(t *testing.T) {
	h := newHarness(t)
	h.w.FailOnce("Converter.Verify", errors.New("row counts differ"))
	exitOf(t, h.upgrade(), upgrade.ExitReturned)
	h.w.Reset()
	require.NoError(t, h.upgrade())
	runs := h.store.Runs()
	require.Len(t, runs, 2)
	require.NotEqual(t, runs[0].ID, runs[1].ID)
	require.Equal(t, upgrade.StateReturned, runs[0].State)
	require.Less(t, h.w.Index("Drain.PurgeCounters"), h.w.Index("Fence.Record"), "the first act of a retry purges counters")
	h.requireSwappedWorld()
}

func TestAnOldNameInTheWayIsRefusedBeforeAnyRename(t *testing.T) {
	h := newHarness(t)
	h.w.With(func() { h.w.Names["app_pre_guid"] = true }) // left by an earlier upgrade
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitReturned)
	run := h.latest()
	require.True(t, run.Refused)
	require.Contains(t, run.Message, "app_pre_guid")
	h.w.With(func() { require.False(t, h.w.Converted) })
	require.Equal(t, original(), fencedReplicas(h.w))
}

func TestFreshInstallMigratesAndConvertsInPlaceWithNoWindow(t *testing.T) {
	h := newHarness(t)
	h.store.NoAdmin = true // a fresh install has no admin DSN to give
	h.w.With(func() { h.w.Fresh = true })
	require.NoError(t, h.upgrade())
	require.Equal(t, []string{"Mode.Detect", "Converter.Migrate:inplace", "Converter.Convert:inplace"}, h.w.Calls())
	require.False(t, h.store.Created)
}

func TestAConvertedDatabaseOnlyRunsTheOrdinaryMigrations(t *testing.T) {
	h := newHarness(t)
	h.store.NoAdmin = true
	h.w.With(func() { h.w.Converted = true })
	require.NoError(t, h.upgrade())
	require.Equal(t, []string{"Mode.Detect", "Converter.Migrate:inplace"}, h.w.Calls())
	// No admin DSN, no Kubernetes right, no state: open has nothing to do either.
	h.w.Reset()
	require.NoError(t, h.open())
}

func TestAMissingMainDatabaseWithNoRunIsAFailure(t *testing.T) {
	h := newHarness(t)
	h.w.With(func() { delete(h.w.Names, "app") })
	exitOf(t, h.upgrade(), upgrade.ExitFailed)
}

func TestAPartThatIsNotBuiltInIsFoundBeforeAnythingChanges(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Stored = nil }
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitFailed)
	require.ErrorIs(t, err, upgrade.ErrNotWired)
	require.Contains(t, err.Error(), "stored")
	require.Empty(t, h.w.Calls())
	require.False(t, h.store.Created)
}

func TestNewRefusesABadDatabaseList(t *testing.T) {
	h := newHarness(t)
	for name, dbs := range map[string][]upgrade.Database{
		"none":      nil,
		"two mains": {{Role: "main", Name: "a"}, {Role: "main", Name: "b"}},
		"no main":   {{Role: "agentstate", Name: "a"}},
		"twice":     {{Role: "main", Name: "a"}, {Role: "agentstate", Name: "a"}},
		"too long":  {{Role: "main", Name: strings.Repeat("x", 60)}},
		"no name":   {{Role: "main"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := h.deps()
			d.Databases = dbs
			_, err := upgrade.New(d)
			require.Error(t, err)
		})
	}
}

/* ── kills ─────────────────────────────────────────────────────────────── */

var killSteps = []string{
	"probe", "survey", "maintenance", "fence-1", "settle", "fence-2", "copy",
	"work:migrate", "work:prepare", "work:stored-objects", "work:convert", "work:settings", "work:verify", "work:selfcheck",
	"swap", "swapped",
}

// A kill at every point, before and after each step: the next instance resumes
// and ends in the same state as a clean run.
func TestAKillAtAnyPointResumesToTheSameEnd(t *testing.T) {
	for _, step := range killSteps {
		for _, when := range []string{"before", "after"} {
			point := when + ":" + step
			t.Run(point, func(t *testing.T) {
				h := newHarness(t)
				h.killAt(point)
				wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
				require.True(t, wasKilled, "the hook %s did not fire; err=%v", point, err)
				require.False(t, h.store.Held(), "the lock is free after the kill")
				before := h.latest()
				require.Equal(t, upgrade.StateActive, before.State)

				h.noKill()
				require.NoError(t, h.upgrade())
				run := h.latest()
				require.Equal(t, before.ID, run.ID, "the same run goes on")
				require.Greater(t, run.Epoch, before.Epoch-1)
				require.Equal(t, upgrade.PhaseSwapped, run.Phase)
				h.requireSwappedWorld()

				require.NoError(t, h.open())
				require.Equal(t, h.w.Rendered, fencedReplicas(h.w))
				require.Equal(t, upgrade.StateFinished, h.latest().State)
				// The saved record is the one the first instance wrote: the old
				// counts, not the zeros that a live read would give after the stop.
				for name, want := range original() {
					raw, ok := h.store.SavedValue(upgrade.ScopeRun, run.ID, "replicas", name)
					if ok {
						require.Equal(t, itoa(want), string(raw), name)
					}
				}
			})
		}
	}
}

// A kill in the middle of the swap: after each rename.
func TestAKillBetweenRenamesFinishesTheSwap(t *testing.T) {
	for renames := 1; renames <= 3; renames++ {
		t.Run(itoa(renames), func(t *testing.T) {
			h := newHarness(t)
			h.w.PanicAfterRenames = renames
			wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
			require.True(t, wasKilled)
			h.w.PanicAfterRenames = 0
			require.NoError(t, h.upgrade())
			h.requireSwappedWorld()
			require.Equal(t, 1, len(h.store.Runs()))
		})
	}
}

// The way back is also killed, and the next instance finishes it.
func TestAKillInTheReturnResumesTheReturn(t *testing.T) {
	for _, part := range []string{"allow", "unfence", "maintenance", "counters", "drop-copies"} {
		for _, when := range []string{"before", "after"} {
			point := when + ":return:" + part
			t.Run(point, func(t *testing.T) {
				h := newHarness(t)
				h.w.FailOnce("Check.Run", errors.New("selfcheck failed"))
				h.killAt(point)
				wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
				require.True(t, wasKilled)
				require.Equal(t, upgrade.PhaseReturning, h.latest().Phase)
				h.noKill()
				err := h.upgrade()
				exitOf(t, err, upgrade.ExitReturned)
				h.requireOriginalWorld()
				require.Equal(t, upgrade.StateReturned, h.latest().State)
			})
		}
	}
}

func TestAKillInTheOpenStepIsRepeated(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		t.Run(when, func(t *testing.T) {
			h := newHarness(t)
			require.NoError(t, h.upgrade())
			h.killAt(when + ":open")
			wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Open(ctxT(t)) })
			require.True(t, wasKilled)
			h.noKill()
			require.NoError(t, h.open())
			require.Equal(t, upgrade.StateFinished, h.latest().State)
			require.Equal(t, h.w.Rendered, fencedReplicas(h.w))
		})
	}
}

/* ── the lock, signals, the watcher, the window ────────────────────────── */

func TestASecondInstanceWaitsForTheLock(t *testing.T) {
	h := newHarness(t)
	holder, err := h.store.Acquire(ctxT(t), 0)
	require.NoError(t, err)
	go func() {
		time.Sleep(80 * time.Millisecond)
		_ = holder.Release(context.Background())
	}()
	require.NoError(t, h.upgrade(), "it waited and then went on")
	h.requireSwappedWorld()
}

func TestASecondInstanceThatWaitsTooLongFailsWithoutChangingAnything(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Bounds.LockWait = 30 * time.Millisecond }
	holder, err := h.store.Acquire(ctxT(t), 0)
	require.NoError(t, err)
	defer func() { _ = holder.Release(context.Background()) }()
	err = h.upgrade()
	exitOf(t, err, upgrade.ExitFailed)
	require.ErrorIs(t, err, upgrade.ErrBusy)
	require.False(t, h.w.Called("Fence.Stop:1"))
}

// SIGTERM does not return the platform: it comes from a repeated upgrade, a
// node drain or a deadline, and a complete copy stays valid.
func TestASignalStopsWithoutAReturnAndTheNextInstanceResumes(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(ctxT(t))
	h.w.OnCall = func(call string) {
		if call == "Converter.Convert:copy" {
			cancel()
		}
	}
	err := h.orch().Upgrade(ctx)
	exitOf(t, err, upgrade.ExitFailed)
	require.ErrorIs(t, err, upgrade.ErrInterrupted)
	for _, call := range []string{"DB.Allow", "Fence.Restore", "DB.DropCopies"} {
		require.False(t, h.w.Called(call), "a signal must not start the return: %s", call)
	}
	require.Equal(t, upgrade.StateActive, h.latest().State)
	for _, step := range h.latest().Steps {
		require.NotEqual(t, "error", step.Outcome, "a signal is not an error of the step %s", step.Step)
	}
	h.w.With(func() { require.True(t, h.w.Names["app_guid_new"], "the copy stays") })

	h.w.OnCall = nil
	copies := h.w.Count("DB.Copy")
	require.NoError(t, h.upgrade())
	require.Equal(t, copies, h.w.Count("DB.Copy"), "the complete copy is used again")
	require.Equal(t, 1, h.w.Count("Converter.Migrate:copy"), "a part that finished is not done again")
	h.requireSwappedWorld()
}

func TestAWriterThatReappearsInsideTheWindowReturnsThePlatform(t *testing.T) {
	h := newHarness(t)
	h.w.OnCall = func(call string) {
		if call == "Converter.Prepare:copy" {
			h.w.With(func() { h.w.Replicas["worker"] = 1 })
			time.Sleep(100 * time.Millisecond) // the watcher proves every 5 ms
		}
	}
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitReturned)
	require.Equal(t, "fence_broken", h.latest().Cause)
	h.w.OnCall = nil
	h.requireOriginalWorld()
	require.False(t, h.w.Called("Stored.Run"), "no work went on after the alarm")
}

func TestADatabaseThatAcceptsConnectionsAgainAlarms(t *testing.T) {
	h := newHarness(t)
	h.w.OnCall = func(call string) {
		if call == "Converter.Migrate:copy" {
			h.w.With(func() { h.w.Allow["app"] = true })
			time.Sleep(100 * time.Millisecond)
		}
	}
	exitOf(t, h.upgrade(), upgrade.ExitReturned)
	require.Equal(t, "fence_broken", h.latest().Cause)
}

func TestTheWindowBoundReturnsWhenTheRestCannotFit(t *testing.T) {
	h := newHarness(t)
	h.w.OnCall = func(call string) {
		if call == "Converter.Prepare:copy" {
			h.clock.Advance(2 * time.Hour) // the bound is one hour in these tests
		}
	}
	exitOf(t, h.upgrade(), upgrade.ExitReturned)
	require.Equal(t, "window_exceeded", h.latest().Cause)
	require.False(t, h.w.Called("Stored.Run"))
	h.w.OnCall = nil
	h.requireOriginalWorld()
}

func TestALostLockStopsWithoutAReturn(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Bounds.Heartbeat = 5 * time.Millisecond }
	h.w.OnCall = func(call string) {
		if call == "Converter.Migrate:copy" {
			h.store.BreakLock()
			time.Sleep(100 * time.Millisecond)
		}
	}
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitFailed)
	require.ErrorIs(t, err, upgrade.ErrLockLost)
	for _, call := range []string{"DB.Allow", "Fence.Restore", "DB.DropCopies"} {
		require.False(t, h.w.Called(call), "an instance without the lock changes nothing: %s", call)
	}
}

func TestTheHeartbeatTouchesTheRecord(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Bounds.Heartbeat = 5 * time.Millisecond }
	h.w.OnCall = func(call string) {
		if call == "Converter.Migrate:copy" {
			h.clock.Advance(3 * time.Minute)
			time.Sleep(60 * time.Millisecond)
		}
	}
	require.NoError(t, h.upgrade())
	run := h.latest()
	require.True(t, run.Heartbeat.After(run.Started.Add(2*time.Minute)), "heartbeat %v started %v", run.Heartbeat, run.Started)
}

/* ── after the swap ────────────────────────────────────────────────────── */

func TestAFailureAfterTheSwapHoldsAndTheNextRunGoesForward(t *testing.T) {
	h := newHarness(t)
	h.w.FailOnce("Drain.PurgeStreams", errors.New("NATS is down"))
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitHeld)
	require.Equal(t, upgrade.StateHeld, h.latest().State)
	for _, call := range []string{"DB.Allow", "Fence.Restore", "DB.DropCopies"} {
		require.False(t, h.w.Called(call), "there is no way back by name: %s", call)
	}
	require.NoError(t, h.upgrade())
	require.Equal(t, upgrade.StateActive, h.latest().State)
	h.requireSwappedWorld()
	require.NoError(t, h.open())
	require.Equal(t, upgrade.StateFinished, h.latest().State)
}

func TestOpenCannotRunBeforeTheStreamsArePurged(t *testing.T) {
	h := newHarness(t)
	h.killAt("before:swapped")
	wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
	require.True(t, wasKilled)
	h.noKill()
	h.w.Reset()
	exitOf(t, h.open(), upgrade.ExitFailed)
	require.False(t, h.w.Called("Opener.Open"))
	require.Equal(t, 0, fencedReplicas(h.w)["worker"], "the writers stay stopped")
}

func TestOpenCannotRunBeforeThePreStepIsFinished(t *testing.T) {
	h := newHarness(t)
	h.killAt("before:work:convert")
	wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
	require.True(t, wasKilled)
	h.noKill()
	h.w.Reset()
	exitOf(t, h.open(), upgrade.ExitFailed)
	require.False(t, h.w.Called("Opener.Open"))
}

func TestAFailedOpenHoldsInMaintenanceAndCanBeRepeated(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.upgrade())
	h.w.FailOnce("Opener.Health", errors.New("a chat turn failed"))
	err := h.open()
	exitOf(t, err, upgrade.ExitHeld)
	require.Equal(t, upgrade.StateHeld, h.latest().State)
	h.w.With(func() { require.True(t, h.w.Maintenance, "the platform stays in maintenance") })
	require.NoError(t, h.open())
	require.Equal(t, upgrade.StateFinished, h.latest().State)
	h.w.With(func() { require.False(t, h.w.Maintenance) })
}

func TestAHalfSwapThatCanBeFinishedIsFinished(t *testing.T) {
	h := newHarness(t)
	h.w.FailAfterRenames = 1
	require.NoError(t, h.upgrade())
	require.Equal(t, 2, h.w.Count("DB.Swap"), "the swap was repeated once")
	h.requireSwappedWorld()
}

func TestAHalfSwapThatCannotBeFinishedHolds(t *testing.T) {
	h := newHarness(t)
	h.w.FailAfterRenames = 1
	h.w.OnCall = func(call string) {
		if call == "DB.Swap" && h.w.Count("DB.Swap") == 1 { // the second call
			h.w.FailAlways("DB.Swap", errors.New("the server went away"))
		}
	}
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitHeld)
	require.Equal(t, upgrade.StateHeld, h.latest().State)
	require.False(t, h.w.Called("DB.Allow"), "no return after a rename")

	// A new run resumes the swap forward once the cause is gone.
	h.w.OnCall = nil
	h.w.Heal()
	h.w.FailAfterRenames = 0
	require.NoError(t, h.upgrade())
	h.requireSwappedWorld()
}

/* ── the return command and the watchdog ───────────────────────────────── */

func stuckInTheWindow(t *testing.T, h *harness) {
	t.Helper()
	h.killAt("before:work:convert")
	wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
	require.True(t, wasKilled)
	h.noKill()
	h.w.Reset()
}

func TestTheReturnCommandReturnsAStuckRun(t *testing.T) {
	h := newHarness(t)
	stuckInTheWindow(t, h)
	wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Return(ctxT(t)) })
	require.False(t, wasKilled)
	require.NoError(t, err)
	require.Equal(t, upgrade.StateReturned, h.latest().State)
	h.requireOriginalWorld()
}

func TestTheReturnCommandWithNoRunDoesNothing(t *testing.T) {
	h := newHarness(t)
	wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Return(ctxT(t)) })
	require.False(t, wasKilled)
	require.NoError(t, err)
	require.Empty(t, h.w.Calls())
}

func TestTheReturnCommandRefusesAfterTheSwap(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.upgrade())
	h.w.Reset()
	wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Return(ctxT(t)) })
	require.False(t, wasKilled)
	exitOf(t, err, upgrade.ExitHeld)
	require.Empty(t, h.w.Calls(), "nothing is touched")
	h.requireSwappedWorld()
}

func TestTheWatchdogReturnsARunThatNobodyHolds(t *testing.T) {
	h := newHarness(t)
	stuckInTheWindow(t, h)
	watchdog := func() error {
		wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Watchdog(ctxT(t)) })
		require.False(t, wasKilled)
		return err
	}
	// A recent heartbeat: the next instance may still come.
	require.NoError(t, watchdog())
	require.Empty(t, h.w.Calls())
	require.Equal(t, upgrade.StateActive, h.latest().State)

	// A held lock: somebody is at work.
	h.clock.Advance(11 * time.Minute)
	holder, err := h.store.Acquire(ctxT(t), 0)
	require.NoError(t, err)
	require.NoError(t, watchdog())
	require.Empty(t, h.w.Calls())
	require.NoError(t, holder.Release(context.Background()))

	// A stale heartbeat and no holder: it returns the platform.
	require.NoError(t, watchdog())
	require.Equal(t, upgrade.StateReturned, h.latest().State)
	h.requireOriginalWorld()
}

func TestTheWatchdogOnlyLogsAfterTheSwap(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.upgrade())
	h.clock.Advance(time.Hour)
	h.w.Reset()
	wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Watchdog(ctxT(t)) })
	require.False(t, wasKilled)
	require.NoError(t, err)
	require.Empty(t, h.w.Calls())
	require.Equal(t, upgrade.StateActive, h.latest().State)
	h.requireSwappedWorld()
}

func TestTheWatchdogLeavesARunThatChangedNothing(t *testing.T) {
	h := newHarness(t)
	h.killAt("before:survey")
	wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
	require.True(t, wasKilled)
	h.noKill()
	h.clock.Advance(time.Hour)
	h.w.Reset()
	wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Watchdog(ctxT(t)) })
	require.False(t, wasKilled)
	require.NoError(t, err)
	require.False(t, h.w.Called("Fence.Restore"))
	require.Equal(t, upgrade.StateFailed, h.latest().State)
	require.Equal(t, original(), fencedReplicas(h.w))
}

// The watcher proves every few seconds. The proof just before the swap is the
// last one, and it must not be skipped.
func TestTheProofBeforeTheSwapCatchesAWriterTheWatcherMissed(t *testing.T) {
	h := newHarness(t)
	h.w.WatchEvery = time.Hour
	h.w.OnCall = func(call string) {
		if call == "Check.Run" {
			h.w.With(func() { h.w.Replicas["worker"] = 1 })
		}
	}
	exitOf(t, h.upgrade(), upgrade.ExitReturned)
	require.Equal(t, "fence_broken", h.latest().Cause)
	require.False(t, h.w.Called("DB.Swap"), "no rename with a writer running")
	h.w.OnCall = nil
	h.requireOriginalWorld()
}

// After the first rename the original has another name. A return would start
// old servers on a database that is not there.
func TestTheReturnCommandRefusesInTheMiddleOfTheSwap(t *testing.T) {
	h := newHarness(t)
	h.w.PanicAfterRenames = 1
	wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
	require.True(t, wasKilled)
	h.w.PanicAfterRenames = 0
	h.w.Reset()
	_, err := h.try(func(o *upgrade.Orchestrator) error { return o.Return(ctxT(t)) })
	exitOf(t, err, upgrade.ExitHeld)
	require.False(t, h.w.Called("DB.Allow"))
	require.Equal(t, upgrade.StateHeld, h.latest().State)
	// The upgrade itself finishes the swap.
	require.NoError(t, h.upgrade())
	h.requireSwappedWorld()
}

// The new servers can be running when a repeated upgrade command resumes a run
// that is at "swapped". Their queued commands must not be purged a second time.
func TestAResumeAfterThePurgeDoesNotPurgeAgain(t *testing.T) {
	h := newHarness(t)
	h.killAt("after:swapped")
	wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
	require.True(t, wasKilled)
	require.Equal(t, 1, h.w.Count("Drain.PurgeStreams"))
	h.noKill()
	require.NoError(t, h.upgrade())
	require.Equal(t, 1, h.w.Count("Drain.PurgeStreams"), "a second purge deletes commands of the live servers")
	require.NoError(t, h.open())
}

// A window that cannot hold the work would stop the platform for its whole
// length and return with nothing done: the job refuses before it stops anything.
func TestAnEstimateLongerThanTheWindowIsRefusedBeforeAnythingStops(t *testing.T) {
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Bounds.Window = 5 * time.Minute }
	err := h.upgrade()
	exitOf(t, err, upgrade.ExitRefused)
	require.ErrorContains(t, err, "upgrade.window.maxSeconds")
	require.ErrorContains(t, err, "Nothing was stopped")
	require.False(t, h.w.Called("Drain.EnterMaintenance"))
	require.False(t, h.w.Called("Fence.Stop:1"))
}

// An instance that waits for the lock must look again when it gets it.
func TestAnInstanceThatWaitedDoesNotRepeatTheWindowAnotherOneRan(t *testing.T) {
	h := newHarness(t)
	holder, err := h.store.Acquire(ctxT(t), 0)
	require.NoError(t, err)
	dbs := h.deps().Databases
	go func() {
		time.Sleep(60 * time.Millisecond)
		// The other instance ran, returned the platform and ended, while this one waited.
		if _, err := holder.Begin(context.Background(), "aaaaaaaaaaaa", dbs, h.clock.Now()); err != nil {
			t.Error(err)
		}
		if err := holder.Update(context.Background(), func(r *upgrade.Run) { r.State, r.Phase, r.Cause = upgrade.StateReturned, upgrade.PhaseDone, "failed" }); err != nil {
			t.Error(err)
		}
		_ = holder.Release(context.Background())
	}()
	err = h.upgrade()
	exitOf(t, err, upgrade.ExitReturned)
	require.ErrorContains(t, err, "another instance")
	require.False(t, h.w.Called("Fence.Stop:1"), "a second window started by itself")
	require.Len(t, h.store.Runs(), 1)
}

// The run was open already when this instance began to wait (two jobs of one
// upgrade): its end is seen by the state, because the run is the same one.
func TestAnInstanceThatWaitedOnAnOpenRunDoesNotRepeatItsWindow(t *testing.T) {
	h := newHarness(t)
	holder, err := h.store.Acquire(ctxT(t), 0)
	require.NoError(t, err)
	_, err = holder.Begin(ctxT(t), "aaaaaaaaaaaa", h.deps().Databases, h.clock.Now())
	require.NoError(t, err)
	go func() {
		time.Sleep(60 * time.Millisecond)
		if err := holder.Update(context.Background(), func(r *upgrade.Run) { r.State, r.Phase, r.Cause = upgrade.StateReturned, upgrade.PhaseDone, "failed" }); err != nil {
			t.Error(err)
		}
		_ = holder.Release(context.Background())
	}()
	err = h.upgrade()
	exitOf(t, err, upgrade.ExitReturned)
	require.ErrorContains(t, err, "another instance")
	require.False(t, h.w.Called("Fence.Stop:1"), "a second window started by itself")
	require.Len(t, h.store.Runs(), 1)
}

func TestAnInstanceThatWaitedGoesTheConvertedWayWhenTheDatabaseWasConverted(t *testing.T) {
	h := newHarness(t)
	holder, err := h.store.Acquire(ctxT(t), 0)
	require.NoError(t, err)
	go func() {
		time.Sleep(60 * time.Millisecond)
		h.w.SetConverted(true)
		_ = holder.Release(context.Background())
	}()
	require.NoError(t, h.upgrade())
	require.False(t, h.w.Called("Fence.Stop:1"), "a window opened on a converted database")
	require.True(t, h.w.Called("Converter.Migrate:inplace"))
}
