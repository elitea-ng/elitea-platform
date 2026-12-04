package securityaudit

import (
	"slices"
	"strings"
)

// A detection-weakening change (ADR-0058 decision 8) is recorded as a
// config.changed event that carries one reason code control_disabled:<change>
// per change kind it made, for example control_disabled:guardrail_row_disabled.
// The security signal producer (securitysignal.InstallAuditSignals) observes
// config.changed appends that carry such a reason and raises one
// platform.control_disabled per change kind, in the transaction of the
// append, so the change and its signal commit together and a rolled-back
// change leaves neither. A config.changed event without the reason opens no
// savepoint and raises nothing.
//
// MarkControlDisabled is the one way a writer marks the event: the guardrail
// rows of the governance handler (issue 2636) are the first; the other change
// kinds of the decision 8 table (E0.15) mark theirs the same way.

// ReasonControlDisabled prefixes the change kind of a detection-weakening
// change in the reasons of a config.changed event.
const ReasonControlDisabled = "control_disabled:"

// MarkControlDisabled adds the reason of each change kind to e, once each,
// in the order given. An empty kind is ignored.
func MarkControlDisabled(e *SecurityEvent, changes ...string) {
	for _, change := range changes {
		reason := ReasonControlDisabled + change
		if change == "" || slices.Contains(e.Reasons, reason) {
			continue
		}
		e.Reasons = append(e.Reasons, reason)
	}
}

// IsReasonCode reports whether s is a reason code an event may carry (the
// grammar Validate applies), so a writer can leave out a value that would
// make its event invalid.
func IsReasonCode(s string) bool { return reasonPattern.MatchString(s) }

// ControlDisabledChanges answers the change kinds e is marked with, in
// order: none for an event of another type than config.changed.
func ControlDisabledChanges(e SecurityEvent) []string {
	if e.Type != TypeConfigChanged {
		return nil
	}
	var out []string
	for _, reason := range e.Reasons {
		if change, ok := strings.CutPrefix(reason, ReasonControlDisabled); ok && change != "" {
			out = append(out, change)
		}
	}
	return out
}
