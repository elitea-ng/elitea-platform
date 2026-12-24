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

import (
	"strconv"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// TypeSinkChanged is the type of an export sink created or widened.
const TypeSinkChanged = "platform.sink_changed"

// SinkChangeAddressFull is the change kind of a switch to full addresses in
// the export.
const SinkChangeAddressFull = "address_full"

// SinkChangeExcerptEnabled is the change kind of a project's excerpt switch
// turned on (ADR-0058 E7.2a, issue 2430). Its signal names the project with
// LabelProject: a platform.* signal is in the platform partition, so the
// label is how the security contact sees which project it was.
const SinkChangeExcerptEnabled = "excerpt_enabled"

// The change kinds of a save of the project sink keys of the
// security_signals section (ADR-0058 section 6 and decision 7, E4.13a):
// project sinks allowed, or one of their ceilings raised.
const (
	SinkChangeProjectSinksEnabled          = "project_sinks_enabled"
	SinkChangeProjectIdentityCeilingRaised = "project_sink_identity_ceiling_raised"
	SinkChangeProjectContentCeilingRaised  = "project_sink_content_ceiling_raised"
)

// ResourceTypeExportSink is the resource type of an export sink's
// config.changed events (auditexport). A project sink's (E4.13a) carries its
// project as the tenant: its signals, in the platform partition, name the
// project with LabelProject.
const ResourceTypeExportSink = "audit_export_sink"

// LabelProject names the project of a platform signal by its numeric id.
const LabelProject = "project:"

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
		if (change == SinkChangeExcerptEnabled || e.ResourceType == ResourceTypeExportSink) && e.TenantProjectID > 0 {
			labels = append(labels, LabelProject+strconv.FormatInt(e.TenantProjectID.Int64(), 10))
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
