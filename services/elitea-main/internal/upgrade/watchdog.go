package upgrade

import (
	"context"
	"errors"
	"fmt"
)

// Watchdog is "upgrade watchdog", the command of a CronJob that runs every five
// minutes. Helm has no failure hook, so a job that died and never came back
// would leave the platform stopped.
//
// It takes the run lock without waiting. When the lock is held, somebody is at
// work and it does nothing. When it finds a run that is active, whose lock has
// no holder and whose heartbeat is older than Bounds.StaleHeartbeat, it returns
// the platform if the swap has not happened. After the swap it only logs and
// holds, because only a new "helm upgrade" can apply the new manifests.
//
// It returns nil when it did its work, and an error only when the work failed.
func (o *Orchestrator) Watchdog(ctx context.Context) error {
	if err := o.require(returnParts...); err != nil {
		return exit(ExitFailed, err)
	}
	if open, err := o.runIsOpen(ctx); err != nil {
		return exit(ExitFailed, err)
	} else if !open {
		o.d.Log.InfoContext(ctx, "no run is open; nothing to do")
		return nil
	}
	sess, err := o.d.Store.Acquire(ctx, 0)
	if err != nil {
		if isBusy(err) {
			o.d.Log.InfoContext(ctx, "an instance holds the run lock; nothing to do")
			return nil
		}
		return exit(ExitFailed, fmt.Errorf("take the run lock: %w", err))
	}
	defer func() { _ = sess.Release(context.WithoutCancel(ctx)) }()
	run := sess.Latest()
	if run == nil || !run.State.Resumable() {
		return nil
	}
	age := o.d.Clock.Now().Sub(run.Heartbeat)
	if age < o.d.Bounds.StaleHeartbeat {
		o.d.Log.InfoContext(ctx, "the heartbeat is recent; the next instance may still come", "run", run.ID, "age", age.String())
		return nil
	}
	if run.Phase.AfterSwap() || run.State == StateHeld {
		o.d.Log.ErrorContext(ctx, "a run stopped after the swap. There is no way back by name; only a new upgrade (helm upgrade, an Argo CD sync, a new compose up) goes on",
			"run", run.ID, "phase", string(run.Phase), "heartbeat_age", age.String())
		// The job that held it may have been killed and said nothing: say it here, every pass.
		o.say(ctx, *run)
		return nil
	}
	r := o.newRunner(ctx, sess)
	defer r.close()
	r.log.WarnContext(ctx, "a run has no holder and a stale heartbeat", "run", run.ID, "phase", string(run.Phase), "heartbeat_age", age.String())
	if run.Phase == PhaseReturning {
		err = r.doReturn(fmt.Errorf("%s %s", run.Cause, run.Message))
	} else {
		err = r.returnOpenRun("the watchdog found a run with no holder and a stale heartbeat")
	}
	// The CronJob succeeded when the platform is back.
	// (returnOpenRun has turned the exit code of a finished return into nil.)
	if err == nil || ExitCode(err) == ExitReturned {
		o.say(ctx, sess.Run())
		return nil
	}
	return err
}

func isBusy(err error) bool { return errors.Is(err, ErrBusy) }
