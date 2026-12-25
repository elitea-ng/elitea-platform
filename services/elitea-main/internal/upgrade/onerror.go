package upgrade

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// onError decides what a failed step of phase B is: an interruption, a lost
// lock, a platform that is held after the swap, or a failure that returns the
// platform to the old state.
func (r *runner) onError(def stepDef, err error) error {
	cause := context.Cause(r.winCtx)
	switch {
	case r.ctx.Err() != nil:
		// SIGTERM comes from a repeated "helm upgrade", a node drain or a
		// deadline. It must not discard a complete copy: the record stays and the
		// next instance resumes.
		r.log.Warn("stopped by a signal; the record stays and the next instance resumes", "step", def.name)
		return exit(ExitFailed, ErrInterrupted)
	case errors.Is(err, ErrStaleEpoch), errors.Is(err, ErrLockLost), errors.Is(cause, ErrLockLost):
		// Another instance may be at work. This one stops and touches nothing.
		r.log.Error("this instance no longer holds the run; it stops and changes nothing", "step", def.name, "err", err)
		return exit(ExitFailed, fmt.Errorf("%w: %v", ErrLockLost, err))
	}
	var held errHeld
	if errors.As(err, &held) || def.phase.AfterSwap() {
		return r.hold(err)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		if end := r.windowEnd(); !end.IsZero() && !r.o.d.Clock.Now().Before(end) {
			err = fmt.Errorf("%w: %v", ErrWindowExceeded, err)
		}
	}
	if cause != nil && errors.Is(cause, ErrFenceBroken) && !errors.Is(err, ErrFenceBroken) {
		err = errors.Join(cause, err)
	}
	return r.doReturn(err)
}

// hold is the one failure without an automatic return: the names were swapped,
// a new server may have written, and going back would lose that.
func (r *runner) hold(err error) error {
	run := r.sess.Run()
	if uerr := r.record(func(run *Run) { run.State, run.Cause, run.Message = StateHeld, "held", shorten(err) }); uerr != nil {
		r.log.Error("the run record could not be written", "err", uerr)
	}
	var pre []string
	for _, d := range run.Databases {
		pre = append(pre, d.PreName())
	}
	r.log.Error("the platform is held: the names are swapped and a later step failed. It stays in maintenance. "+
		"The old databases are kept under the names listed; do not swap them back, because a new server may have written. "+
		"Run the upgrade again to go on.", "old_databases", strings.Join(pre, ","), "err", err)
	r.printWindow()
	return exit(ExitHeld, err)
}
