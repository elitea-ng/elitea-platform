package guidswitch

import (
	"context"
	"fmt"
)

// The clean-up of the budget counters after the switch (ADR-0068, story 28).
// The step "counters" copies each counter to the subject with the project's GUID
// and keeps the old one as the way back before the platform opens. After the keep
// time the old ones go.

// OldBudgetCounter says that a subject of the counter stream is a counter in the
// form before the switch: its scope id holds a project number, not the project's
// GUID.
//
// A subject that this package does not understand is not old: the clean-up never
// deletes what it cannot read.
func OldBudgetCounter(subject string) bool {
	parsed, err := parseCounterSubject(subject)
	return err == nil && !parsed.current
}

// PurgeOldFormCounters removes every counter whose id segment is a number, and
// answers how many it removed. The counters of the new form stay. With no counter
// stream (counters is nil) there is nothing to do.
func PurgeOldFormCounters(ctx context.Context, counters BudgetCounters) (int, error) {
	if counters == nil {
		return 0, nil
	}
	purger, ok := counters.(CounterPurger)
	if !ok {
		return 0, ErrCountersNotPurgeable
	}
	all, err := counters.List(ctx)
	if err != nil {
		return 0, fmt.Errorf("guidswitch: read the budget counters: %w", err)
	}
	removed := 0
	for _, c := range all {
		if !OldBudgetCounter(c.Subject) {
			continue
		}
		if err := purger.Purge(ctx, c.Subject); err != nil {
			return removed, fmt.Errorf("guidswitch: remove a budget counter of the old form: %w", err)
		}
		removed++
	}
	return removed, nil
}
