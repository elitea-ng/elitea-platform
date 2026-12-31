package upgrade

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// runner is one instance at work on one run. It holds the run lock through its
// session, and everything it does that writes is conditional on that.
type runner struct {
	o    *Orchestrator
	ctx  context.Context // ends on a signal; the window never cuts it
	sess Session
	log  *slog.Logger

	// winCtx ends when the watcher finds a writer or the lock is lost. A step of
	// the window runs under it, with the end of the window as its deadline.
	winCtx context.Context
	cancel context.CancelCauseFunc

	mu        sync.Mutex
	stopWatch func()
	hbDone    chan struct{}
}

func (o *Orchestrator) newRunner(ctx context.Context, sess Session) *runner {
	winCtx, cancel := context.WithCancelCause(ctx)
	return &runner{o: o, ctx: ctx, sess: sess, log: o.d.Log, winCtx: winCtx, cancel: cancel}
}

// startHeartbeat touches the record every Bounds.Heartbeat. A failure means the
// lock session is gone, so the window context ends with ErrLockLost.
func (r *runner) startHeartbeat() {
	every := r.o.d.Bounds.Heartbeat
	if every <= 0 {
		return
	}
	r.hbDone = make(chan struct{})
	go func() {
		defer close(r.hbDone)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-r.winCtx.Done():
				return
			case <-tick.C:
				if err := r.sess.Heartbeat(r.winCtx, r.o.d.Clock.Now()); err != nil && r.winCtx.Err() == nil {
					r.cancel(fmt.Errorf("%w: %v", ErrLockLost, err))
					return
				}
			}
		}
	}()
}

// close stops the heartbeat and the watcher. It writes nothing: a kill does
// not write either.
func (r *runner) close() {
	r.stopWatcher()
	r.cancel(nil)
	if r.hbDone != nil {
		<-r.hbDone
	}
}

func (r *runner) env() Env {
	run := r.sess.Run()
	var end time.Time
	if !run.WindowStart.IsZero() {
		end = run.WindowStart.Add(r.o.d.Bounds.Window)
	}
	return Env{
		Run: run, Ledger: r.sess, Log: r.log.With("run", run.ID), Clock: r.o.d.Clock,
		Bounds: r.o.d.Bounds, WindowEnd: end, ProveFence: r.proveAll,
	}
}

func (r *runner) windowEnd() time.Time { return r.env().WindowEnd }

// record writes the run record. After a signal the context is gone, and the
// record is exactly what must still be written, so it gets a short context of
// its own.
func (r *runner) record(mutate func(*Run)) error {
	ctx := r.ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(r.ctx), 10*time.Second)
		defer cancel()
	}
	return r.sess.Update(ctx, mutate)
}

func (r *runner) beginTiming(name string) func(outcome string) {
	now := r.o.d.Clock.Now()
	_ = r.record(func(run *Run) { run.Steps = append(run.Steps, StepTiming{Step: name, Started: now}) })
	return func(outcome string) {
		if outcome == "error" && r.ctx.Err() != nil {
			// A signal ended the step; the next instance runs it again.
			outcome = "interrupted"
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
}

func (r *runner) hook(point func(string), step string) {
	if point != nil {
		point(step)
	}
}

// window is the whole of an upgrade that needs a window.
func (o *Orchestrator) window(ctx context.Context) error {
	// What the record said before this instance waited for the lock: another
	// instance may run, return, or finish while this one waits.
	before, err := o.d.Store.Peek(ctx)
	if err != nil {
		return exit(ExitFailed, fmt.Errorf("read the run record: %w", err))
	}
	sess, err := o.d.Store.Acquire(ctx, o.d.Bounds.LockWait)
	if err != nil {
		return exit(ExitCode(err), fmt.Errorf("take the run lock: %w", err))
	}
	defer func() { _ = sess.Release(context.WithoutCancel(ctx)) }()
	if latest := sess.Latest(); latest == nil || !latest.State.Resumable() {
		// A new run would start. It must not when the world changed while this
		// instance waited: the first window of an upgrade is not repeated by
		// itself (a returned run is a stop for a person), and a converted
		// database has no window at all. A run that was still open when this
		// instance began to wait, and is over now, was ended by the instance
		// that held the lock: that is the same stop.
		if latest != nil && (before == nil || before.ID != latest.ID || before.State.Resumable()) {
			code := ExitFailed
			if latest.State == StateReturned {
				// The code of a returned platform: a Job does not try it again by itself.
				code = ExitReturned
			}
			return exit(code, fmt.Errorf("another instance ran the upgrade while this one waited for the lock (run %s is %s): this one starts nothing; read that run's log, and run the upgrade again if it should be repeated", latest.ID, latest.State))
		}
		mode, err := o.d.Mode.Detect(ctx)
		if err != nil {
			return exit(ExitCode(err), fmt.Errorf("read the kind of database: %w", err))
		}
		if mode == ModeConverted {
			o.d.Log.InfoContext(ctx, "the database was converted while this instance waited for the lock: only the ordinary migrations run")
			return o.converted(ctx)
		}
	}
	r := o.newRunner(ctx, sess)
	defer r.close()

	if latest := sess.Latest(); latest != nil && latest.State.Resumable() {
		r.log.InfoContext(ctx, "resume a run", "run", latest.ID, "phase", string(latest.Phase), "epoch", latest.Epoch, "state", string(latest.State))
		if latest.State == StateHeld {
			// It goes forward again; a failure holds it once more.
			if err := r.record(func(run *Run) { run.State = StateActive }); err != nil {
				return exit(ExitFailed, fmt.Errorf("record the resume: %w", err))
			}
		}
	} else if _, err := sess.Begin(ctx, o.d.NewRunID(), o.d.Databases, o.d.Clock.Now()); err != nil {
		return exit(ExitFailed, fmt.Errorf("start the run record: %w", err))
	} else {
		r.log.InfoContext(ctx, "start a run", "run", sess.Run().ID)
	}
	r.startHeartbeat()
	return r.drive()
}

// drive continues the run from the phase that the record names.
func (r *runner) drive() error {
	run := r.sess.Run()
	switch run.Phase {
	case PhaseReturning:
		return r.doReturn(errors.New(strings.TrimSpace(run.Cause + " " + run.Message)))
	case PhaseOpen, PhaseDone:
		if run.State == StateHeld {
			return exit(ExitHeld, fmt.Errorf("the open step failed earlier (%s); run \"upgrade open\" again", run.Message))
		}
		r.log.Info("the pre step is finished; nothing to do here")
		return nil
	case PhaseProbe:
		if err := r.phaseA(); err != nil {
			return err
		}
	}
	return r.phaseB()
}

// failBeforeWindow ends a run that changed nothing.
func (r *runner) failBeforeWindow(step string, err error) error {
	if r.ctx.Err() != nil {
		r.log.Warn("stopped by a signal; the next instance does it again", "step", step)
		return exit(ExitFailed, ErrInterrupted)
	}
	refused := errors.Is(err, ErrRefused)
	cause := "failed"
	if refused {
		cause = "refused"
	}
	if uerr := r.record(func(run *Run) {
		run.State, run.Cause, run.Message, run.Refused = StateFailed, cause, shorten(err), refused
	}); uerr != nil {
		r.log.Error("the run record could not be written", "err", uerr)
	}
	r.log.Error("the upgrade stopped before anything was changed", "step", step, "cause", cause, "err", err)
	return exit(ExitCode(err), fmt.Errorf("%s: %w", step, err))
}

// phaseA is A1 and A2: nothing is changed, so a failure here costs no outage.
func (r *runner) phaseA() error {
	ctx, cancel := context.WithTimeout(r.winCtx, r.o.d.Bounds.PhaseA)
	defer cancel()
	d := r.o.d
	end := r.beginTiming("probe")
	r.hook(d.Hooks.BeforeStep, "probe")
	env := r.env()
	// Every probe runs, so that the operator reads all the problems at once.
	err := errors.Join(
		wrapStep("inputs", d.Surveyor.CheckInputs(ctx, env)),
		wrapStep("database probe", d.DB.Probe(ctx, env)),
		wrapStep("fence probe", d.Fence.Probe(ctx, env)),
		r.earlyChecks(ctx, env),
	)
	if err != nil {
		end("error")
		return r.failBeforeWindow("probe", err)
	}
	end("ok")
	r.hook(d.Hooks.AfterStep, "probe")

	endSurvey := r.beginTiming("survey")
	r.hook(d.Hooks.BeforeStep, "survey")
	survey, err := d.Surveyor.Survey(ctx, env)
	if err != nil {
		endSurvey("error")
		return r.failBeforeWindow("survey", err)
	}
	est := EstimateWindow(survey, d.Bounds)
	r.log.Info("estimate of the window", "window", est.Range(),
		"window_low", est.Low.Round(time.Second).String(), "window_high", est.Window.Round(time.Second).String(),
		"helm_timeout", est.HelmTimeout, "disk_bytes_needed", est.DiskBytes,
		"copy_stops_at_bytes", est.CopyLimitBytes, "fits_the_bound", est.Needed <= d.Bounds.Window)
	if est.Needed > d.Bounds.Window {
		// A window that cannot hold the work would stop the platform for its
		// whole length and then return with nothing done.
		endSurvey("error")
		return r.failBeforeWindow("survey", Refusef("the work is estimated at %s and the longest window is %s (upgrade.window.maxSeconds, ELITEA_UPGRADE_WINDOW_MAX_SECONDS). Nothing was stopped. Set it to at least %d, give helm upgrade --timeout %s, and run the upgrade again",
			est.Needed.Round(time.Second), d.Bounds.Window, int64(est.Needed/time.Second)+1, est.HelmTimeout))
	}
	endSurvey("ok")
	r.hook(d.Hooks.AfterStep, "survey")
	return r.record(func(run *Run) { run.Phase = PhaseMaintenance })
}

// earlyChecks asks the parts that have a check on the environment alone
// (EarlyChecker) to run it before the window opens.
func (r *runner) earlyChecks(ctx context.Context, env Env) error {
	d := r.o.d
	var errs []error
	if c, ok := d.Settings.(EarlyChecker); ok {
		errs = append(errs, wrapStep("settings", c.CheckBeforeWindow(ctx, env)))
	}
	if c, ok := d.Converter.(EarlyChecker); ok {
		errs = append(errs, wrapStep("conversion settings", c.CheckBeforeWindow(ctx, env)))
	}
	return errors.Join(errs...)
}

func wrapStep(name string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", name, err)
}

// shorten is an error text that fits a record.
func shorten(err error) string {
	s := err.Error()
	if len(s) > 1000 {
		s = s[:1000] + "..."
	}
	return s
}
