package securityaudit

import (
	"slices"
	"strings"
)

// A change that widens what an export sink receives (ADR-0058 decision 7
// and 8) is recorded as a config.changed event that carries one reason code
// sink_widened:<change> per change kind, for example
// sink_widened:address_full when the platform administrator switches the
// export to full addresses. The security signal producer
// (securitysignal.InstallAuditSignals) observes config.changed appends that
// carry such a reason and raises one platform.sink_changed per change kind,
// in the transaction of the append, like control_disabled. A change back
// (narrowing) is a config.changed event without the reason and raises
// nothing.

// ReasonSinkWidened prefixes the change kind of a widening change in the
// reasons of a config.changed event.
const ReasonSinkWidened = "sink_widened:"

// MarkSinkWidened adds the reason of each change kind to e, once each, in
// the order given. An empty kind is ignored.
func MarkSinkWidened(e *SecurityEvent, changes ...string) {
	for _, change := range changes {
		reason := ReasonSinkWidened + change
		if change == "" || slices.Contains(e.Reasons, reason) {
			continue
		}
		e.Reasons = append(e.Reasons, reason)
	}
}

// SinkWidenedChanges answers the change kinds e is marked with, in order:
// none for an event of another type than config.changed.
func SinkWidenedChanges(e SecurityEvent) []string {
	if e.Type != TypeConfigChanged {
		return nil
	}
	var out []string
	for _, reason := range e.Reasons {
		if change, ok := strings.CutPrefix(reason, ReasonSinkWidened); ok && change != "" {
			out = append(out, change)
		}
	}
	return out
}
