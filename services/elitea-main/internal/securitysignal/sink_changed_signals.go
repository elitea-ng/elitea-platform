package securitysignal

// The producer of platform.sink_changed from a config.changed security
// audit event marked with a widening change (securityaudit.MarkSinkWidened,
// ADR-0058 decision 7): one signal per change kind the event names, in the
// transaction that appended it. The first writer is the security_signals
// section, when a save switches the export to full addresses (change kind
// address_full, story E7.4, issue 2432); a switch back to truncated is a
// config.changed event only.
//
// The signal carries the change kind (label change:<kind>), the source
// audit event and the changed resource by type and id, never the setting's
// value beyond its kind.

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"

// TypeSinkChanged is the type of an export sink created or widened.
const TypeSinkChanged = "platform.sink_changed"

// SinkChangeAddressFull is the change kind of a switch to full addresses in
// the export.
const SinkChangeAddressFull = "address_full"

// DeriveSinkChangedSignals answers one platform.sink_changed per change kind
// a config.changed event is marked with, and none for any other event.
func DeriveSinkChangedSignals(e securityaudit.SecurityEvent) []Input {
	changes := securityaudit.SinkWidenedChanges(e)
	if len(changes) == 0 {
		return nil
	}
	out := make([]Input, 0, len(changes))
	for _, change := range changes {
		labels := []string{LabelAuditEvent + e.ID, LabelChange + change}
		if e.ResourceType != "" && e.ResourceID != "" {
			labels = append(labels, LabelResource+e.ResourceType+":"+e.ResourceID)
		}
		out = append(out, Input{
			EventID:     signalEventID(e.ID+"\x00"+change, TypeSinkChanged),
			Time:        e.Time,
			ProjectID:   e.TenantProjectID,
			Actor:       configActor(e),
			TraceID:     e.CorrelationID,
			Type:        TypeSinkChanged,
			Disposition: DispositionObserved,
			Labels:      grammarLabels(labels),
		})
	}
	return out
}
