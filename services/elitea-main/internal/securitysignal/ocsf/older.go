package ocsf

// The OCSF form of the three older sources (ADR-0058 E4.6, #2393), from the
// prose mapping of the envelope schema's description: event_id ->
// metadata.uid, source -> metadata.product.feature.name, actor.id ->
// actor.user.uid, correlation.trace_id -> metadata.correlation_uid, chain,
// delivery_seq and details -> unmapped.
//
// The class is the one the stored ocsf field names: Authentication (3002)
// or API Activity (6003) when its required attributes have a true value,
// else a Detection Finding (2004) with the event type in
// finding_info.types, as for a signal. Today:
//
//   - API Activity needs a person actor, the operation and src_endpoint. A
//     security_audit event names the calling workload (details.workload_id,
//     its SPIFFE id, as src_endpoint.uid: a workload, never a person, so a
//     pseudonymous sink sends it as it is); an admin_audit row and a run step
//     record no caller address or workload, so they are Detection Findings.
//   - Authentication needs the account: a person actor.
//   - Every other stored class (Authorize Session 3003, Account Change 3001,
//     Entity Management 3004 and User Access Management 3005 of the
//     security audit store) is a Detection Finding: the older sources do not
//     carry the entity or the privileges those classes require, and the
//     export never writes a placeholder.
//
// An older event has no severity: it is Informational. Its outcome is the
// status (success and allow are Success, failure and deny Failure).

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
)

// mapOlder maps a security_audit, admin_audit or run_step envelope.
func mapOlder(e auditexport.Event, at int64) Event {
	out := base(e, at, "info")
	out.Message = e.Action
	status := 0
	switch e.Outcome {
	case auditexport.OutcomeSuccess, auditexport.OutcomeAllow:
		status = statusSuccess
	case auditexport.OutcomeFailure, auditexport.OutcomeDeny:
		status = statusFailure
	}
	class := 0
	if e.OCSF != nil {
		class = e.OCSF.ClassUID
	}
	user := personActor(e.Actor)
	switch class {
	case ClassAPIActivity:
		src := olderSourceEndpoint(e)
		if user != nil && e.Action != "" && src != nil && status != 0 {
			setClass(&out, class, activityOther, "") // the older sources name the operation, not its verb
			out.Actor = &Actor{User: user}
			out.API = &API{Operation: e.Action}
			out.SrcEndpoint = src
			out.StatusID = status
			return out
		}
	case ClassAuthentication:
		if user != nil && status != 0 {
			setClass(&out, class, 1, "") // Logon
			out.User = user
			out.Service = &Service{Name: ProductName}
			out.StatusID = status
			return out
		}
	}
	title := e.Action
	if title == "" {
		title = e.EventType
	}
	finding(&out, e.EventID, title, e.EventType)
	return out
}

// olderSourceEndpoint is where an older event's call came from: the
// calling workload of a security audit event, nil for the others.
func olderSourceEndpoint(e auditexport.Event) *Endpoint {
	if d, ok := e.Details.(auditexport.SecurityAuditDetails); ok && d.WorkloadID != "" {
		return &Endpoint{UID: d.WorkloadID}
	}
	return nil
}
