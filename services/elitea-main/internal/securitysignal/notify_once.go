package securitysignal

import "time"

// NotifyOnce is the notification rule of a type that reports a state, not an
// event: a break of a chain stays broken until it is repaired, and every
// window of the ledger (one hour) writes a row for it while it lasts, and a
// summary row when the window closes. Telling every recipient of each of
// those rows would be two notifications an hour for one unchanged break.
//
// The rule is about the notifications only. The ledger rows, the counters,
// the SIEM export and the alert are the same with or without it.
//
//   - The summary row of a closed window (Signal.Count set) is not notified:
//     the first row of its window was.
//   - A row of the same open break (the same dedup key: chain, partition,
//     epoch, sequence and reason) is notified once per recipient and then at
//     most once per After while the break goes on. The break goes on while
//     each of its windows has a row; a window with none (a good pass and no
//     break for a whole window) ends it, and the break that comes back is
//     notified at once. A break that differs in anything of its dedup key is
//     another break and is notified at once.
//
// Only the types listed here have it. A general rule for every type with an
// unchanged dedup key would hide a repeat of an event that is news each time
// (a refusal, a decision), so a type opts in.
type NotifyOnce struct {
	// After is the interval of the reminders while the break goes on.
	After time.Duration
	// Window is the coalescing window of the type: a gap of more than two
	// windows between rows of the key is a recovery.
	Window time.Duration
}

// NotifyOnceFor reports the rule of a type.
func NotifyOnceFor(signalType string) (NotifyOnce, bool) {
	if signalType == TypeChainBroken {
		return NotifyOnce{After: 24 * time.Hour, Window: ChainBrokenWindow}, true
	}
	return NotifyOnce{}, false
}
