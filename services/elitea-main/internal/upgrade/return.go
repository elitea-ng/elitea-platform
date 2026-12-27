package upgrade

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// causeOf is the short code of a cause, for the record and the log.
func causeOf(err error) string {
	switch {
	case errors.Is(err, ErrRefused):
		return "refused"
	case errors.Is(err, ErrWindowExceeded):
		return "window_exceeded"
	case errors.Is(err, ErrFenceBroken):
		return "fence_broken"
	default:
		return "failed"
	}
}

// doReturn is the way back, before the swap. The order is on purpose: the
// original accepts connections again and the old servers start, so they are
// back in seconds, and only then the slow clean-up. Each part is idempotent and
// recorded; one that fails is tried again by the next instance or the watchdog.
func (r *runner) doReturn(cause error) error {
	d := r.o.d
	run := r.sess.Run()
	r.stopWatcher()
	// The names must still be the original's. The record and the names agree in
	// every state that a kill can leave; this checks it, because a return after a
	// rename would put old servers on a missing database.
	if run.Intent != nil {
		st, err := d.DB.SwapState(r.winCtx, r.env())
		if err != nil || st != SwapNotStarted {
			return r.hold(fmt.Errorf("a return was asked for after the swap started (names: %v): %w", st, errors.Join(cause, err)))
		}
	}
	code := causeOf(cause)
	if err := r.record(func(run *Run) {
		run.Phase, run.Cause, run.Message, run.Refused = PhaseReturning, code, shorten(cause), errors.Is(cause, ErrRefused)
	}); err != nil {
		return exit(ExitFailed, fmt.Errorf("record the return: %w", err))
	}
	r.log.Error("a check or a step failed inside the window: the platform goes back to the old state", "cause", code, "err", cause)

	parts := []struct {
		name string
		fn   func(context.Context, Env) error
	}{
		{"allow", d.DB.Allow},
		{"unfence", d.Fence.Restore},
		{"maintenance", d.Drain.LeaveMaintenance},
		{"counters", d.Drain.PurgeCounters},
		{"drop-copies", d.DB.DropCopies},
	}
	var failed []error
	for _, p := range parts {
		if slices.Contains(r.sess.Run().ReturnDone, p.name) {
			continue
		}
		if err := r.ctx.Err(); err != nil {
			r.log.Warn("stopped by a signal in the return; the next instance goes on")
			return exit(ExitFailed, ErrInterrupted)
		}
		if err := r.sess.Guard(r.ctx); err != nil {
			return exit(ExitFailed, fmt.Errorf("%w: %v", ErrLockLost, err))
		}
		step := "return:" + p.name
		end := r.beginTiming(step)
		r.hook(d.Hooks.BeforeStep, step)
		ctx, cancel := context.WithTimeout(r.ctx, d.Bounds.Return)
		err := p.fn(ctx, r.env())
		cancel()
		if err != nil {
			end("error")
			r.log.Error("a part of the return failed; it is tried again", "part", p.name, "err", err)
			failed = append(failed, wrapStep(p.name, err))
			continue
		}
		end("ok")
		name := p.name
		if err := r.record(func(run *Run) { run.ReturnDone = append(run.ReturnDone, name) }); err != nil {
			return exit(ExitFailed, fmt.Errorf("record the return: %w", err))
		}
		r.hook(d.Hooks.AfterStep, step)
	}
	if len(failed) > 0 {
		// The run stays active in the phase returning. The next instance or the
		// watchdog does the rest.
		return exit(ExitFailed, fmt.Errorf("the return is not complete: %w", errors.Join(failed...)))
	}
	if err := r.record(func(run *Run) { run.State, run.Finished = StateReturned, d.Clock.Now() }); err != nil {
		return exit(ExitFailed, fmt.Errorf("record the return: %w", err))
	}
	// What the return does not restore, said plainly.
	r.log.Warn("the platform is back in the old state. The runs that the window ended exist only on the copy that was dropped, "+
		"so the original still has them open and unchanged. Nothing outside the copy was purged.", "cause", code)
	r.printWindow()
	return exit(ExitReturned, cause)
}

// Return is "upgrade return": the way back for a run that is stuck before the
// swap. A SyncFail hook of Argo CD and an operator call it.
func (o *Orchestrator) Return(ctx context.Context) error {
	err := o.returnRun(ctx)
	o.announce(ctx, err)
	return err
}

func (o *Orchestrator) returnRun(ctx context.Context) error {
	if err := o.require(returnParts...); err != nil {
		return exit(ExitFailed, err)
	}
	if open, err := o.runIsOpen(ctx); err != nil {
		return exit(ExitFailed, err)
	} else if !open {
		o.d.Log.InfoContext(ctx, "no run is open; nothing to do")
		return nil
	}
	sess, err := o.d.Store.Acquire(ctx, 30*time.Second)
	if err != nil {
		return exit(ExitFailed, fmt.Errorf("take the run lock: %w", err))
	}
	defer func() { _ = sess.Release(context.WithoutCancel(ctx)) }()
	run := sess.Latest()
	if run == nil || !run.State.Resumable() {
		o.d.Log.InfoContext(ctx, "no run is open; nothing to return")
		return nil
	}
	r := o.newRunner(ctx, sess)
	defer r.close()
	r.startHeartbeat()
	return r.returnOpenRun("asked to return")
}

// returnOpenRun returns the run that the session holds, when that is still
// possible.
func (r *runner) returnOpenRun(why string) error {
	run := r.sess.Run()
	if run.Phase.AfterSwap() || run.State == StateHeld {
		r.log.Error("the names are swapped or being swapped: there is no way back by name. Run the upgrade again to go on.",
			"run", run.ID, "phase", string(run.Phase))
		return exit(ExitHeld, fmt.Errorf("run %s is past the point of return", run.ID))
	}
	if run.Phase == PhaseProbe {
		// Nothing was changed: end the record.
		if err := r.record(func(run *Run) { run.State, run.Cause, run.Message = StateFailed, "stale", why }); err != nil {
			return exit(ExitFailed, err)
		}
		return nil
	}
	err := r.doReturn(errors.New(strings.TrimSpace(why)))
	if ExitCode(err) == ExitReturned {
		return nil
	}
	return err
}
