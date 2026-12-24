package upgrade

import (
	"context"
	"fmt"
	"io"
)

// Cleanup is "upgrade cleanup", the daily job. After Bounds.KeepDays since the
// run finished it calls the Cleaner (work package 12), which drops the old
// databases and removes the old names, keys and counters. It then records that
// the run was cleaned, so a later call does nothing. With no run, a run that is
// not finished, or a run that is inside the keep time, it does nothing.
func (o *Orchestrator) Cleanup(ctx context.Context) error {
	if err := o.require(cleanParts...); err != nil {
		return exit(ExitFailed, err)
	}
	run, err := o.d.Store.Peek(ctx)
	if err != nil {
		return exit(ExitFailed, fmt.Errorf("read the run record: %w", err))
	}
	now := o.d.Clock.Now()
	if run == nil || !CleanupDue(*run, now, o.d.Bounds.KeepDays) {
		o.d.Log.InfoContext(ctx, "nothing to clean up yet", "keep_days", o.d.Bounds.KeepDays)
		return nil
	}
	sess, err := o.d.Store.Acquire(ctx, 0)
	if err != nil {
		if isBusy(err) {
			o.d.Log.InfoContext(ctx, "an instance holds the run lock; the clean-up waits for the next day")
			return nil
		}
		return exit(ExitFailed, fmt.Errorf("take the run lock: %w", err))
	}
	defer func() { _ = sess.Release(context.WithoutCancel(ctx)) }()
	latest := sess.Latest()
	if latest == nil || !CleanupDue(*latest, now, o.d.Bounds.KeepDays) {
		return nil
	}
	r := o.newRunner(ctx, sess)
	defer r.close()
	r.log.InfoContext(ctx, "clean up the old databases, names, keys and counters of a finished upgrade", "run", latest.ID)
	if err := o.d.Cleaner.Cleanup(ctx, r.env()); err != nil {
		return exit(ExitCode(err), fmt.Errorf("clean up: %w", err))
	}
	if err := r.record(func(run *Run) { run.Cleaned = now }); err != nil {
		return exit(ExitFailed, fmt.Errorf("record the clean-up: %w", err))
	}
	return nil
}

// MappingExport is "upgrade mapping-export": it writes the kept mapping table
// for people who want a file. It is not part of the upgrade and changes nothing.
func (o *Orchestrator) MappingExport(ctx context.Context, w io.Writer) error {
	if err := o.require("exporter"); err != nil {
		return exit(ExitFailed, err)
	}
	if err := o.d.Exporter.Export(ctx, w); err != nil {
		return exit(ExitCode(err), fmt.Errorf("export the mapping: %w", err))
	}
	return nil
}
