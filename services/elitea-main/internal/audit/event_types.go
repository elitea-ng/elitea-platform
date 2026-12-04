package audit

// The event-type vocabulary of centry.audit_events (ADR-0058 E10.2, issue
// 2474): every value a writer in this service puts in `event_type`, and the
// Audit Trail tab that shows it.
//
// `event_type` is free text in the table (VARCHAR(32), no CHECK), so before
// this list the vocabulary drifted without CI noticing: writers emitted
// retention, legal_hold, chat and session rows that no tab of the page asked
// for, while the page offered types nothing wrote. Now:
//
//   - every EventType assigned in this service is one of the constants below
//     (event_types_test.go walks the source and fails on a new literal);
//   - the trail's reads take `tab=user|system` and resolve it with
//     SystemEventTypes (internal/api/v2/eliteacore/audit_query.go): the
//     system tab is the system types, the user tab is EVERY OTHER type, so a type added without a tab, or a legacy type
//     stored by an earlier writer (socketio, rpc, llm), still shows;
//   - the web keeps the same list in
//     apps/elitea-web/src/pages/admin/auditEventTypes.json, which
//     event_types_test.go compares with EventTypes.
const (
	// EventTypeAPI is one completed HTTP request (the audit middleware), or a
	// read a handler records itself (an export, an evidence read).
	EventTypeAPI = "api"
	// EventTypeAgent is an agent or desktop action: a local turn, a remote
	// toolkit call, a workspace handoff, a metered web tool call.
	EventTypeAgent = "agent"
	// EventTypeTool is a tool call's egress decision.
	EventTypeTool = "tool"
	// EventTypeChat is a steering message into a running conversation.
	EventTypeChat = "chat"
	// EventTypeSession is a browser session start, logout, revoke or expiry
	// (the browser session relay).
	EventTypeSession = "session"
	// EventTypeRetention is a retention policy change.
	EventTypeRetention = "retention"
	// EventTypeLegalHold is a legal hold created or released.
	EventTypeLegalHold = "legal_hold"
	// EventTypeSchedule is work the platform started on a schedule: a
	// scheduled pipeline run, a kill switch self-test, a scheduled handoff.
	EventTypeSchedule = "schedule"
	// EventTypeAdminTask is a platform task with no requester: the cloud
	// executor storage attestation.
	EventTypeAdminTask = "admin_task"
)

// AuditTab names the Audit Trail tab a type is shown on.
type AuditTab string

// The two tabs. The user tab is everything that is not a system type.
const (
	TabUser   AuditTab = "user"
	TabSystem AuditTab = "system"
)

// EventTypeInfo is one vocabulary entry.
type EventTypeInfo struct {
	Name string   `json:"event_type"`
	Tab  AuditTab `json:"tab"`
}

// EventTypes is the vocabulary, in the order the page lists it.
var EventTypes = []EventTypeInfo{
	{EventTypeAPI, TabUser},
	{EventTypeAgent, TabUser},
	{EventTypeTool, TabUser},
	{EventTypeChat, TabUser},
	{EventTypeSession, TabUser},
	{EventTypeRetention, TabUser},
	{EventTypeLegalHold, TabUser},
	{EventTypeSchedule, TabSystem},
	{EventTypeAdminTask, TabSystem},
}

// KnownEventType reports whether name is in the vocabulary.
func KnownEventType(name string) bool {
	for _, entry := range EventTypes {
		if entry.Name == name {
			return true
		}
	}
	return false
}

// SystemEventTypes answers the types of the system tab. The user tab is every
// type not in this list.
func SystemEventTypes() []string {
	var types []string
	for _, entry := range EventTypes {
		if entry.Tab == TabSystem {
			types = append(types, entry.Name)
		}
	}
	return types
}
