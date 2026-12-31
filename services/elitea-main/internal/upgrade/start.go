package upgrade

import (
	"context"
	"fmt"
)

// Start is "upgrade start <wave>", the hook of one wave of the sync (issue
// 4982). Argo CD waits for every object of a wave to be Healthy, and it calls a
// ScaledObject with the pause annotation Suspended, so the PostSync open step
// can never be the one that lifts the pause. The start hooks run inside the
// Sync phase, one for each wave in the order of the sync: each brings up the
// servers of its wave once their Deployments carry the new version, lifts the
// pause of their ScaledObjects and waits for ready. With plain Helm they are
// post-upgrade hooks that run before the open step.
//
// It does nothing, and exits 0, when no run waits to be opened (a new install, a
// converted database, a sync that needs no window). It changes no part of the
// run record. It is safe to repeat after a crash.
func (o *Orchestrator) Start(ctx context.Context, wave int) error {
	err := o.start(ctx, wave)
	o.announce(ctx, err)
	return err
}

func (o *Orchestrator) start(ctx context.Context, wave int) error {
	if err := o.require(startParts...); err != nil {
		return exit(ExitFailed, err)
	}
	st, ok := o.d.Opener.(Starter)
	if !ok {
		return exit(ExitFailed, fmt.Errorf("%w: the opener has no start step", ErrNotWired))
	}
	if wave < 0 {
		return exit(ExitUsage, fmt.Errorf("%w: the wave is %d, and it cannot be negative", ErrUsage, wave))
	}
	if open, err := o.runIsOpen(ctx); err != nil {
		return exit(ExitFailed, err)
	} else if !open {
		o.d.Log.InfoContext(ctx, "no run waits to be opened; nothing to start")
		return nil
	}
	// The lock keeps the ledger (the saved state of each writer) readable and
	// keeps the open step and this one apart.
	sess, err := o.d.Store.Acquire(ctx, o.d.Bounds.LockWait)
	if err != nil {
		return exit(ExitFailed, fmt.Errorf("take the run lock: %w", err))
	}
	defer func() { _ = sess.Release(context.WithoutCancel(ctx)) }()
	run := sess.Latest()
	if run == nil || !run.State.Resumable() {
		o.d.Log.InfoContext(ctx, "no run waits to be opened; nothing to start")
		return nil
	}
	if !run.Phase.AfterSwap() || !run.Done(partPurgeStreams) {
		return exit(ExitFailed, fmt.Errorf("the pre step of run %s is at phase %q and not finished: no server may start before it ends. Run the upgrade again", run.ID, run.Phase))
	}
	r := o.newRunner(ctx, sess)
	defer r.close()
	sctx, cancel := context.WithTimeout(r.winCtx, o.d.Bounds.Open)
	defer cancel()
	if err := st.Start(sctx, r.env(), wave); err != nil {
		if ctx.Err() != nil {
			return exit(ExitFailed, ErrInterrupted)
		}
		return exit(ExitCode(err), fmt.Errorf("start wave %d: %w", wave, err))
	}
	return nil
}
