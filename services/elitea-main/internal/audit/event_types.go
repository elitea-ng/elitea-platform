package audit

import (
	"slices"
	"strings"
)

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
//   - the web reads the list from GET /api/v2/console/audit/event_types
//     (ADR-0058 E10.8, issue 3646), which answers Vocabulary: EventTypes and
//     the LegacyEventTypes the user tab keeps showing;
//   - the trail's reads refuse an event_type filter outside that answer
//     (FilterableEventType).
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

// The legacy types: written by the previous runtime, never by a writer of this
// service. Their stored rows show on the user tab (it is every type that is
// not a system type), so the event-type read lists them, marked legacy, and
// the filter accepts them.
const (
	legacyEventTypeSocketIO = "socketio"
	legacyEventTypeRPC      = "rpc"
	legacyEventTypeLLM      = "llm"
)

// LegacyEventTypes are the legacy types, in the order the page lists them.
var LegacyEventTypes = []string{legacyEventTypeSocketIO, legacyEventTypeRPC, legacyEventTypeLLM}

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

// FilterableEventType reports whether the trail's reads accept name as an
// event_type filter: a member of EventTypes or a legacy type.
func FilterableEventType(name string) bool {
	return KnownEventType(name) || slices.Contains(LegacyEventTypes, name)
}

// VocabularyEntry is one type as GET /api/v2/console/audit/event_types answers
// it: its tab, the web's translation key for its name, and whether it is a
// legacy type no writer of this service emits.
type VocabularyEntry struct {
	EventType string   `json:"event_type"`
	Tab       AuditTab `json:"tab"`
	LabelKey  string   `json:"label_key"`
	Legacy    bool     `json:"legacy"`
}

// eventTypeLabelKeyPrefix is the web's i18n namespace of the type names.
const eventTypeLabelKeyPrefix = "pages.admin.audit.type."

// Vocabulary answers EventTypes in their order, then the legacy types on the
// user tab.
func Vocabulary() []VocabularyEntry {
	entries := make([]VocabularyEntry, 0, len(EventTypes)+len(LegacyEventTypes))
	for _, entry := range EventTypes {
		entries = append(entries, VocabularyEntry{
			EventType: entry.Name, Tab: entry.Tab, LabelKey: eventTypeLabelKey(entry.Name),
		})
	}
	for _, name := range LegacyEventTypes {
		entries = append(entries, VocabularyEntry{
			EventType: name, Tab: TabUser, LabelKey: eventTypeLabelKey(name), Legacy: true,
		})
	}
	return entries
}

// eventTypeLabelKey is the type's translation key: the name in lower camel
// case under the type namespace (legal_hold is pages.admin.audit.type.legalHold).
func eventTypeLabelKey(name string) string {
	parts := strings.Split(name, "_")
	for index := 1; index < len(parts); index++ {
		if parts[index] != "" {
			parts[index] = strings.ToUpper(parts[index][:1]) + parts[index][1:]
		}
	}
	return eventTypeLabelKeyPrefix + strings.Join(parts, "")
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
