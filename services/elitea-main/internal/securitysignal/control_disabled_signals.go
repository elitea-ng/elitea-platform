package securitysignal

// The producer of platform.control_disabled from a config.changed security
// audit event marked with a detection-weakening change
// (securityaudit.MarkControlDisabled, ADR-0058 decision 8, issue 2636): one
// signal per change kind the event names, in the transaction that appended
// it. The guardrail rows of the governance handler are the first writer
// (change kinds guardrail_row_disabled and fail_mode_open); the other kinds
// of the decision 8 table (E0.15) mark their config.changed events the same
// way and need no change here.
//
// The signal carries the change kind (the severity attribute and the label
// change), the source audit event and the changed resource by type and id.
// It never carries the configuration itself: the event names no pattern,
// term list or adapter URL, so neither can the signal.
//
// Wiring: InstallAuditSignals observes config.changed appends that carry the
// reason (observes): any other config.changed append opens no savepoint.
// Ingest errors are counted by the ingester and dropped; the change is never
// failed or rolled back by its signal.

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// LabelResource names the changed configuration resource of a
// platform.control_disabled signal as <resource type>:<id>, for example
// guardrail:<row id>.
const LabelResource = "resource:"

// DeriveControlDisabledSignals answers one platform.control_disabled per
// change kind a config.changed event is marked with, and none for any other
// event.
func DeriveControlDisabledSignals(e securityaudit.SecurityEvent) []Input {
	changes := securityaudit.ControlDisabledChanges(e)
	if len(changes) == 0 {
		return nil
	}
	out := make([]Input, 0, len(changes))
	for _, change := range changes {
		labels := []string{LabelAuditEvent + e.ID, LabelChange + change}
		if e.ResourceType != "" && e.ResourceID != "" {
			labels = append(labels, LabelResource+e.ResourceType+":"+e.ResourceID)
		}
		if e.ResourceType == ResourceTypeExportSink && e.Project().Valid() {
			// A project sink narrowed or deleted (E4.13a): the signal is in
			// the platform partition and names the project.
			labels = append(labels, LabelProject+e.Project().String())
		}
		out = append(out, Input{
			EventID:        signalEventID(e.ID+"\x00"+change, TypeControlDisabled),
			Time:           e.Time,
			ProjectID:      e.Project(),
			Actor:          configActor(e),
			TraceID:        e.CorrelationID,
			Type:           TypeControlDisabled,
			Disposition:    DispositionObserved,
			AttributeValue: change,
			Labels:         grammarLabels(labels),
		})
	}
	return out
}

// configActor is the person who made the change, from the event's
// principal "user:<id>", else unknown.
func configActor(e securityaudit.SecurityEvent) InputActor {
	if id, ok := strings.CutPrefix(e.PrincipalRef, "user:"); ok {
		if userID, err := objectids.ParseUserID(id); err == nil && userID.Valid() {
			return InputActor{Type: "user", UserID: userID, Role: "subject"}
		}
	}
	return InputActor{Type: "unknown", Role: "subject"}
}
