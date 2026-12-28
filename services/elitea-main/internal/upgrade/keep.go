package upgrade

import "time"

// CleanupDue says that the keep time has passed since the run ended, so what it
// left may go (ADR-0068, story 28). A finished run leaves the old databases,
// names, keys and counters. A run that returned leaves the objects that its
// copies made and the copies that could not be dropped. It is false for a run
// that is still open, and for one that was cleaned already.
func CleanupDue(run Run, now time.Time, keepDays int) bool {
	if (run.State != StateFinished && run.State != StateReturned) || run.Finished.IsZero() || !run.Cleaned.IsZero() {
		return false
	}
	return !now.Before(run.Finished.AddDate(0, 0, keepDays))
}
