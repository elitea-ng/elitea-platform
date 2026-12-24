package upgrade

import "time"

// CleanupDue says that the keep time has passed since the run finished, so the
// old databases, names, keys and counters may go (ADR-0068, story 28). It is
// false for a run that is not finished, and for one that was cleaned already.
func CleanupDue(run Run, now time.Time, keepDays int) bool {
	if run.State != StateFinished || run.Finished.IsZero() || !run.Cleaned.IsZero() {
		return false
	}
	return !now.Before(run.Finished.AddDate(0, 0, keepDays))
}
