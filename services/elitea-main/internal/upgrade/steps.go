package upgrade

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// stepDef is one step of phase B. The steps are in the order of the design.
type stepDef struct {
	phase Phase
	name  string
	// windowed steps stop at the end of the window and under the watcher.
	windowed bool
	bound    time.Duration
	fn       func(ctx context.Context) error
}

func (r *runner) steps() []stepDef {
	b := r.o.d.Bounds
	return []stepDef{
		{phase: PhaseMaintenance, name: "maintenance", bound: b.RunsDrain + time.Minute, fn: r.stepMaintenance},
		{phase: PhaseFenceOne, name: "fence-1", windowed: true, bound: b.FenceProof, fn: r.stepFenceOne},
		{phase: PhaseSettle, name: "settle", windowed: true, bound: b.AuditBound + b.CountersBound + b.AuditQuiet + time.Minute, fn: r.stepSettle},
		{phase: PhaseFenceTwo, name: "fence-2", windowed: true, bound: 2 * b.FenceProof, fn: r.stepFenceTwo},
		{phase: PhaseCopy, name: "copy", windowed: true, fn: r.stepCopy},
		{phase: PhaseWork, name: "work", windowed: true, fn: r.stepWork},
		{phase: PhaseSwap, name: "swap", fn: r.stepSwap},
		{phase: PhaseSwapped, name: "swapped", bound: b.SwapBound, fn: r.stepSwapped},
	}
}

// phaseB runs B1 to B8 from the phase that the record names.
func (r *runner) phaseB() error {
	defs := r.steps()
	run := r.sess.Run()
	start := 0
	for i, d := range defs {
		if d.phase == run.Phase {
			start = i
		}
	}
	if err := r.preludeOfResume(defs[start].phase); err != nil {
		return r.onError(defs[start], err)
	}
	for _, d := range defs[start:] {
		if err := r.runStep(d); err != nil {
			return r.onError(d, err)
		}
	}
	r.log.Info("the pre step is finished: the names are swapped and the writers are still stopped; the new manifests come next, then \"upgrade open\"")
	r.printWindow()
	return nil
}

// preludeOfResume: a resumed instance proves the fence and the guard again
// before it goes on inside the window, and starts the watcher. The conversion
// skips the preflight when it has started, so the job does this itself.
func (r *runner) preludeOfResume(phase Phase) error {
	switch phase {
	case PhaseCopy, PhaseWork:
	case PhaseSwap:
		// After the first rename the names mean something else and the guard
		// cannot be proven by name; the swap itself decides from the names.
		st, err := r.o.d.DB.SwapState(r.winCtx, r.env())
		if err != nil {
			return err
		}
		if st != SwapNotStarted {
			return nil
		}
	default:
		return nil
	}
	if err := r.proveAll(r.winCtx); err != nil {
		return err
	}
	r.startWatcher()
	return nil
}

// runStep is "record, then act" for one step.
func (r *runner) runStep(def stepDef) error {
	d := r.o.d
	ctx := r.winCtx
	if def.phase == PhaseSwap {
		// A swap that is cut in the middle is the worst moment to stop. The
		// window, the watcher and a signal do not cut it; the bound does.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(r.ctx), d.Bounds.SwapBound)
		defer cancel()
	}
	if def.windowed {
		if end := r.windowEnd(); !end.IsZero() {
			// Counted on the clock of the run, so that the bound and the checks
			// between parts agree.
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, end.Sub(d.Clock.Now()))
			defer cancel()
		}
	}
	if def.bound > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, def.bound)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now := d.Clock.Now()
	// The record first: the phase, the start of the step, and the start of the
	// window when this is the first stop.
	if err := r.sess.Update(ctx, func(run *Run) {
		run.Phase = def.phase
		run.Steps = append(run.Steps, StepTiming{Step: def.name, Started: now})
		if def.phase == PhaseFenceOne && run.WindowStart.IsZero() {
			run.WindowStart = now
		}
	}); err != nil {
		return err
	}
	r.hook(d.Hooks.BeforeStep, def.name)
	if err := r.sess.Guard(ctx); err != nil {
		return err
	}
	r.log.Info("step starts", "step", def.name, "run", r.sess.Run().ID)
	err := def.fn(ctx)
	r.finishTiming(def.name, err)
	if err != nil {
		return err
	}
	r.hook(d.Hooks.AfterStep, def.name)
	return nil
}

func (r *runner) finishTiming(name string, err error) {
	outcome := "ok"
	if err != nil {
		outcome = "error"
		if r.ctx.Err() != nil {
			outcome = "interrupted"
		}
	}
	end := r.o.d.Clock.Now()
	_ = r.record(func(run *Run) {
		for i := len(run.Steps) - 1; i >= 0; i-- {
			if run.Steps[i].Step == name && run.Steps[i].Finished.IsZero() {
				run.Steps[i].Finished, run.Steps[i].Outcome = end, outcome
				return
			}
		}
	})
}

/* ── the steps ─────────────────────────────────────────────────────────── */

// B1: record, then maintenance, then the quiet wait.
func (r *runner) stepMaintenance(ctx context.Context) error {
	d := r.o.d
	// The first act of every retry: no subject of the new form from an attempt
	// that did not return. The old servers do not read them.
	if err := d.Drain.PurgeCounters(ctx, r.env()); err != nil {
		return wrapStep("purge counters", err)
	}
	// The saved replica counts, suspend values and annotations are committed
	// before maintenance and before the first stop.
	if err := d.Fence.Record(ctx, r.env()); err != nil {
		return wrapStep("record the fence", err)
	}
	if err := d.Drain.EnterMaintenance(ctx, r.env()); err != nil {
		return wrapStep("maintenance", err)
	}
	left, err := d.Drain.WaitRuns(ctx, r.env(), d.Bounds.RunsDrain)
	if err != nil {
		return wrapStep("wait for open runs", err)
	}
	if left > 0 {
		r.log.Warn("open runs are left after the wait; they are ended on the copy", "runs", left)
	}
	return nil
}

// B2: fence wave one. Every writer but main, the scheduler and PgBouncer.
func (r *runner) stepFenceOne(ctx context.Context) error {
	return wrapStep("fence wave one", r.o.d.Fence.Stop(ctx, r.env(), WaveOne))
}

// B3: with main up, wait for the audit outbox and the budget counters.
func (r *runner) stepSettle(ctx context.Context) error {
	return wrapStep("settle", r.o.d.Drain.Settle(ctx, r.env(), r.o.d.Bounds.DrainBounds()))
}

// B4: fence wave two, the proof and the guard of the databases, then the
// watcher.
func (r *runner) stepFenceTwo(ctx context.Context) error {
	d := r.o.d
	if err := d.Fence.Stop(ctx, r.env(), WaveTwo); err != nil {
		return wrapStep("fence wave two", err)
	}
	if err := d.DB.Guard(ctx, r.env()); err != nil {
		return wrapStep("guard the databases", err)
	}
	if err := r.proveAll(ctx); err != nil {
		return err
	}
	now := d.Clock.Now()
	if err := r.sess.Update(ctx, func(run *Run) { run.LastWriterStopped = now }); err != nil {
		return err
	}
	r.startWatcher()
	return nil
}

// B5: the copy.
func (r *runner) stepCopy(ctx context.Context) error {
	return wrapStep("copy", r.o.d.DB.Copy(ctx, r.env()))
}

// B6: the work on the copy. A part that finished is not done again.
func (r *runner) stepWork(ctx context.Context) error {
	d := r.o.d
	parts := []struct {
		name string
		fn   func() error
	}{
		{"migrate", func() error { return d.Converter.Migrate(ctx, r.env(), OnCopy) }},
		{"prepare", func() error { return d.Converter.Prepare(ctx, r.env(), OnCopy) }},
		{"stored-objects", func() error {
			return d.Stored.Run(ctx, r.env(), StoredObjectsInput{LastWriterStopped: r.sess.Run().LastWriterStopped})
		}},
		{"convert", func() error { return d.Converter.Convert(ctx, r.env(), OnCopy) }},
		{"settings", func() error { return d.Settings.Translate(ctx, r.env()) }},
		{"verify", func() error { return d.Converter.Verify(ctx, r.env()) }},
		{"selfcheck", func() error { return d.Check.Run(ctx, r.env()) }},
	}
	for _, p := range parts {
		if r.sess.Run().Done(p.name) {
			continue
		}
		// The watcher or the lock ends the window context: stop between parts.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("before %s: %w", p.name, context.Cause(ctx))
		}
		if end := r.windowEnd(); !end.IsZero() && !d.Clock.Now().Before(end) {
			return fmt.Errorf("%w: before %s", ErrWindowExceeded, p.name)
		}
		if err := r.sess.Guard(ctx); err != nil {
			return err
		}
		step := "work:" + p.name
		end := r.beginTiming(step)
		r.hook(d.Hooks.BeforeStep, step)
		if err := p.fn(); err != nil {
			end("error")
			return wrapStep(p.name, err)
		}
		end("ok")
		if err := r.sess.Update(ctx, func(run *Run) { run.WorkDone = append(run.WorkDone, p.name) }); err != nil {
			return err
		}
		r.hook(d.Hooks.AfterStep, step)
	}
	return nil
}

// errSwapNotStarted says that the swap failed and the names are as they were.
type errSwapNotStarted struct{ err error }

func (e errSwapNotStarted) Error() string { return e.err.Error() }
func (e errSwapNotStarted) Unwrap() error { return e.err }

// errHeld says that the platform cannot go back and cannot go on by itself.
type errHeld struct{ err error }

func (e errHeld) Error() string { return e.err.Error() }
func (e errHeld) Unwrap() error { return e.err }

// B7: prove again, record the intent, rename.
func (r *runner) stepSwap(ctx context.Context) error {
	d := r.o.d
	run := r.sess.Run()
	state, err := d.DB.SwapState(ctx, r.env())
	if err != nil {
		return errSwapNotStarted{err}
	}
	if state == SwapNotStarted {
		// The last proof before the names change. A failure here is a return.
		if err := r.winCtx.Err(); err != nil {
			return context.Cause(r.winCtx)
		}
		if err := r.proveAll(ctx); err != nil {
			return errSwapNotStarted{err}
		}
	}
	// From here the names change and the guard cannot be proven by name.
	r.stopWatcher()
	if run.Intent == nil {
		now := d.Clock.Now()
		order := IntentOrder(run.Databases)
		if err := r.sess.Update(ctx, func(run *Run) { run.Intent = &SwapIntent{Order: order, Recorded: now} }); err != nil {
			return errSwapNotStarted{err}
		}
	}
	if err := d.DB.Swap(ctx, r.env()); err != nil {
		return r.settleSwap(ctx, err)
	}
	return r.markSwapped(ctx)
}

// markSwapped records the swap. The names are swapped by now, so a failure here
// cannot be answered with a return.
func (r *runner) markSwapped(ctx context.Context) error {
	now := r.o.d.Clock.Now()
	if err := r.sess.Update(ctx, func(run *Run) { run.Swapped = now }); err != nil {
		return errHeld{wrapStep("record the swap", err)}
	}
	return nil
}

// settleSwap decides what a failed swap is, from the names.
func (r *runner) settleSwap(ctx context.Context, swapErr error) error {
	d := r.o.d
	state, err := d.DB.SwapState(ctx, r.env())
	if err != nil {
		return errHeld{errors.Join(swapErr, err)}
	}
	switch state {
	case SwapNotStarted:
		return errSwapNotStarted{swapErr}
	case SwapDone:
		r.log.Warn("the swap reported an error but the names are swapped", "err", swapErr)
		return r.markSwapped(ctx)
	}
	// Half way: do the rest once. A swap is idempotent.
	if err := d.DB.Swap(ctx, r.env()); err != nil {
		return errHeld{errors.Join(swapErr, err)}
	}
	return r.markSwapped(ctx)
}

// B8: still fenced. Every pending command belongs to a run that B6 ended.
func (r *runner) stepSwapped(ctx context.Context) error {
	// A run that is resumed here may have the new servers running already: the
	// manifests are applied before the post step, and a repeated upgrade command
	// can start this job again. The commands that those servers queued are not
	// ours to purge.
	if r.sess.Run().Done(partPurgeStreams) {
		r.log.Info("the command streams were purged already: not purged again")
		return nil
	}
	if err := r.o.d.Drain.PurgeStreams(ctx, r.env()); err != nil {
		return errHeld{wrapStep("purge the command streams", err)}
	}
	// The open step starts only when this is recorded.
	if err := r.sess.Update(ctx, func(run *Run) { run.WorkDone = append(run.WorkDone, partPurgeStreams) }); err != nil {
		return errHeld{wrapStep("record the purge", err)}
	}
	return nil
}

// partPurgeStreams marks B8 as done.
const partPurgeStreams = "purge-streams"

/* ── the fence proof and the watcher ───────────────────────────────────── */

// proveAll is the whole proof: no writer, and every original refuses
// connections.
func (r *runner) proveAll(ctx context.Context) error {
	env := r.env()
	err := errors.Join(
		wrapStep("fence", r.o.d.Fence.Prove(ctx, env)),
		wrapStep("databases", r.o.d.DB.ProveGuard(ctx, env)),
	)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrFenceBroken, err)
	}
	return nil
}

func (r *runner) startWatcher() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopWatch != nil {
		return
	}
	alarm := func(err error) { r.cancel(fmt.Errorf("%w: %w", ErrFenceBroken, err)) }
	extra := func(ctx context.Context) error { return r.o.d.DB.ProveGuard(ctx, r.env()) }
	r.stopWatch = r.o.d.Fence.Watch(r.winCtx, r.env(), extra, alarm)
}

func (r *runner) stopWatcher() {
	r.mu.Lock()
	stop := r.stopWatch
	r.stopWatch = nil
	r.mu.Unlock()
	if stop != nil {
		stop()
	}
}
