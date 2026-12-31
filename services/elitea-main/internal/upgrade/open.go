package upgrade

import (
	"context"
	"fmt"
	"strings"
)

// Open is "upgrade open", the post step. It restores every writer to the count
// that the new manifest renders, waits for ready, runs the light health check,
// puts the saved maintenance value back and prints the window table. It is
// idempotent: with no run, or a run that is finished, it does nothing.
func (o *Orchestrator) Open(ctx context.Context) error {
	err := o.open(ctx)
	o.announce(ctx, err)
	return err
}

func (o *Orchestrator) open(ctx context.Context) error {
	if err := o.require(openParts...); err != nil {
		return exit(ExitFailed, err)
	}
	// A converted deployment has no run: nothing is read but the record, and no
	// admin right is needed.
	if open, err := o.runIsOpen(ctx); err != nil {
		return exit(ExitFailed, err)
	} else if !open {
		o.d.Log.InfoContext(ctx, "no run waits to be opened; nothing to do")
		return nil
	}
	sess, err := o.d.Store.Acquire(ctx, o.d.Bounds.LockWait)
	if err != nil {
		return exit(ExitFailed, fmt.Errorf("take the run lock: %w", err))
	}
	defer func() { _ = sess.Release(context.WithoutCancel(ctx)) }()
	run := sess.Latest()
	if run == nil || !run.State.Resumable() {
		o.d.Log.InfoContext(ctx, "no run waits to be opened; nothing to do")
		return nil
	}
	if !run.Phase.AfterSwap() || !run.Done(partPurgeStreams) {
		// The pre step did not finish: its instance may be dead, and the platform
		// is not converted. Opening now would start old servers on no database.
		return exit(ExitFailed, fmt.Errorf("the pre step of run %s is at phase %q and not finished (the command streams must be purged first): run the upgrade again", run.ID, run.Phase))
	}
	r := o.newRunner(ctx, sess)
	defer r.close()
	// A server of the old version must never start on the converted database.
	// The check changes nothing, so a refusal leaves the run as it was.
	if v, ok := o.d.Opener.(VersionChecker); ok {
		if err := v.CheckVersions(ctx, r.env()); err != nil {
			return exit(ExitCode(err), err)
		}
	}
	r.startHeartbeat()

	if err := r.record(func(run *Run) { run.Phase = PhaseOpen; run.State = StateActive }); err != nil {
		return exit(ExitFailed, fmt.Errorf("record the open step: %w", err))
	}
	end := r.beginTiming("open")
	r.hook(o.d.Hooks.BeforeStep, "open")
	octx, cancel := context.WithTimeout(r.winCtx, o.d.Bounds.Open)
	defer cancel()
	err = inOrder(
		step("open the writers", func() error { return o.d.Opener.Open(octx, r.env()) }),
		step("health check", func() error { return o.d.Opener.Health(octx, r.env()) }),
		step("put the maintenance value back", func() error { return o.d.Drain.LeaveMaintenance(octx, r.env()) }),
	)
	if err != nil {
		end("error")
		if ctx.Err() != nil {
			return exit(ExitFailed, ErrInterrupted)
		}
		return r.hold(err)
	}
	end("ok")
	r.hook(o.d.Hooks.AfterStep, "open")
	if err := r.record(func(run *Run) {
		run.Phase, run.State, run.Finished = PhaseDone, StateFinished, o.d.Clock.Now()
	}); err != nil {
		return exit(ExitFailed, fmt.Errorf("record the end: %w", err))
	}
	var pre []string
	for _, d := range r.sess.Run().Databases {
		pre = append(pre, d.PreName())
	}
	r.log.Info("the platform is open on the converted database. The old databases stay for the keep time and the cleanup drops them",
		"old_databases", strings.Join(pre, ","), "keep_days", o.d.Bounds.KeepDays)
	r.printWindow()
	return nil
}

// namedStep is one step of the open: it runs only when every step before it
// succeeded.
type namedStep struct {
	name string
	fn   func() error
}

func step(name string, fn func() error) namedStep { return namedStep{name, fn} }

// inOrder runs the steps one after the other and stops at the first error.
func inOrder(steps ...namedStep) error {
	for _, s := range steps {
		if err := s.fn(); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return nil
}

// runIsOpen reads the record with no lock: a run that can be resumed exists.
func (o *Orchestrator) runIsOpen(ctx context.Context) (bool, error) {
	run, err := o.d.Store.Peek(ctx)
	if err != nil {
		return false, fmt.Errorf("read the run record: %w", err)
	}
	return run != nil && run.State.Resumable(), nil
}
