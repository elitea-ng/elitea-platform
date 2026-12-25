// Package audit writes `centry.audit_events` — the table the admin Audit Trail
// reads and, until this package existed, the table NOTHING in production wrote.
//
// # The state this replaces
//
// The read surface was complete and correct: four endpoints in
// internal/api/v2/eliteacore/audit.go, a per-project activity count in
// project_activity.go, an analytics join in internal/api/v2/analytics/costs.go,
// and three SPA consumers (AuditTrail, ProjectUserActivity,
// ScheduleHistoryDrawer). All of them read a table whose only writers were the
// E2E seeder (apps/elitea-web/scripts/e2e-stack.sh) and test fixtures.
// DISCLOSURE-CHECK: present `INSERT INTO centry.audit_events` in services/elitea-main/internal/audit/postgres.go
// internal/api/generated/api.gen.go said so outright: "READ-ONLY from this
// service. Never emitted today." A grep over EVERY file type (not just .go/.sql
// — a previous investigation in this repo missed a writer that lived as shell
// inside a YAML template) confirms there was no third writer.
//
// So the Audit Trail page rendered an empty state in every real deployment, and
// the empty state was indistinguishable from "nothing happened". This package
// is the producer. The sentence above is HISTORY, not a live claim, and the
// DISCLOSURE-CHECK probe over it says so in a form a machine can read: it holds
// only while this package still writes the table.
//
// # WHERE THE OTHER TWO COPIES OF THAT CLAIM ARE, AND WHICH ONE COULD MOVE
//
// The claim was written in three places (issue 621).
//
//  1. services/elitea-main/api/openapi/v2.yaml, the AnalyticsKpis.unique_users
//     description. CORRECTED. It generates the api.gen.go comment quoted above,
//     so that copy moved with it.
//  2. This file. It quotes the old claim as the state it replaces, and now
//     carries the probe above.
//  3. services/elitea-main/internal/infra/db/migrations/001_initial.sql:142,
//     "Audit trail (unit A14). READ-ONLY from this service: the write path
//     belongs to the legacy tracing plugin". NOT CORRECTED, AND IT MUST NOT BE.
//     A migration is checksum-immutable: editing an applied file makes every
//     deployment that ran it fail its manifest check. THIS COMMENT IS THE
//     CORRECTION. What that line says about the TABLE remains true — the DDL
//     mirrors the legacy SQLAlchemy model column for column, and a
//     legacy-backed deployment already has the table — but "READ-ONLY from this
//     service" stopped being true when this package landed. Read that line as a
//     record of 001's own moment, and read this package for the writer.
//
// # The vocabulary is not invented
//
// `event_type` comes from one list, EventTypes (event_types.go), which also
// files each type on the Audit Trail's "user" or "system" tab (ADR-0058
// E10.2). The middleware emits `api` — the same type legacy's Flask
// middleware span produced (legacy/plugins/tracing/utils/audit_processor.py
// `_extract_api`), with the same meaning: one completed HTTP request.
// `action` mirrors that extractor's span name, `"METHOD /route"`. A writer
// that invents a type fails event_types_test.go.
//
// `is_error` means "the recorded operation failed" — `status_code >= 400` for
// an HTTP span, exactly `_extract_api`'s rule. `duration_ms` is wall clock in
// milliseconds and is what the heatmap buckets into the five duration bands in
// audit_query.go; a row with no duration belongs to no band, so this package
// always records one rather than leaving it NULL.
package audit

import (
	"context"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// Event is one `centry.audit_events` row.
//
// The fields are exactly the columns the readers select
// (internal/api/v2/eliteacore/audit.go `auditSpan`), minus the LLM accounting
// columns — input_tokens, output_tokens, llm_cost, token_source, cost_source,
// model_name. Those belong to the model-call path, which in this architecture
// is the gateway's request log (shared migration 0099), not elitea-main's
// request path. Emitting zeroes into them here would put a second, disagreeing
// cost ledger under the analytics reads.
type Event struct {
	// Timestamp is when the recorded operation COMPLETED, matching legacy,
	// which built it from the span's end time.
	Timestamp time.Time

	// UserID is the number of the person of a row written before the switch;
	// nothing writes it after.
	UserID *int64
	// UserGUID is the person of the row (ADR-0068). A row with a person is
	// written to user_guid and leaves the old number column empty.
	UserGUID *objectids.UserID
	// ActorLabel names a caller that is not a user, for example
	// `scim:<client name>` (shared 0336, ADR-0058 E11.1b). It is written only
	// when UserID and UserGUID are nil. A person is never named by a stored email: the
	// readers resolve the current email of the account UserID names.
	ActorLabel string
	// ProjectID is the GUID of the project of the row (ADR-0068). A row with a
	// project is written to project_guid and leaves the old number column empty;
	// the chain hashes it in form v5. Rows written before the switch keep their
	// number and are read only through the platform-wide export.
	ProjectID *objectids.ProjectID

	// EventType is one of EventTypes (the EventType* constants).
	EventType string
	// Action is the human label the trail's Action column shows.
	Action string

	HTTPMethod string
	// HTTPRoute is the matched ROUTE PATTERN, never the raw target. The raw
	// target carries project, user, token and entity ids; the pattern is
	// bounded, groupable, and safe to render in an admin table.
	HTTPRoute  string
	StatusCode *int32
	DurationMS *float64
	IsError    bool

	EntityType string
	// EntityID is the number of an entity that keeps its number: a
	// proposal, a listing. An entity with a GUID (a user, project, agent, version,
	// toolkit, skill or chat) goes in EntityGUID, never in this field.
	EntityID *int64
	// EntityGUID is the GUID of the entity of the row (shared 0432, column
	// entity_guid). EntityType tells its kind. The chain hashes it in form v5.
	// A row names its entity by EntityID or by EntityGUID, not both.
	EntityGUID *objectids.ObjectID
	EntityName string

	// TraceID and SpanID are the row's trace identity. Left empty, Record
	// fills them: a child of the caller's OpenTelemetry span (its trace, a
	// span of its own, ParentSpanID the caller's span), else made up. Every
	// row is a trace on the Audit Trail (ADR-0058 E10.1).
	TraceID      string
	SpanID       string
	ParentSpanID string

	// The role-use fields of an administration-mode row (ADR-0059 decision
	// 8, story R1.4a; shared 0268). Each is NULL when not recorded. Every
	// field but Reason is in the row hash of a row chained in canonical form
	// v2 (shared 0276, R1.4b); a row chained in v1 does not cover them. The
	// reason text is never hashed: it stays erasable.
	//
	// ActingRoles is the caller's standing administration roles at request
	// time, by name; nil writes NULL (no administration resolution), an empty
	// non-nil slice writes {} (a credential that acts with none).
	ActingRoles []string
	// ElevationID is the elevation the request was made under (R2.1), "" for
	// none.
	ElevationID string
	// CredentialKind is one of the CredentialKind* values below, "" when
	// unknown.
	CredentialKind string
	// CentralOverride is true when a central (administration-mode)
	// permission reached a project the caller is not a member of: a member
	// write through the administration routes, a bulk invite, or a guarded
	// project setting through the reviewed allowlist (ADR-0059 R0.6). The
	// middleware keeps it only on a write that happened.
	CentralOverride bool
	// ReasonCode and Reason are the reason the caller gave (R3.8). The text
	// is stored in this row only; a chained security event carries the code.
	ReasonCode    string
	Reason        string
	ReasonMissing *bool
	// ElevationFlagged marks the row for the elevation review: an action the
	// action table flags (or a sealed one under the sealed super_admin
	// elevation) was done under an elevation (ADR-0059 R2.8a; shared 0275).
	ElevationFlagged bool
	// CredentialFormat is CredentialFormatLegacy when a legacy-format
	// personal access token authenticated the request under
	// ELITEA_PAT_LEGACY_FORMAT=warn (issue 2961, shared 0375), "" (NULL)
	// otherwise. It is outside every canonical form of the chain.
	CredentialFormat string

	// The fields of a step an agent made (ADR-0064 section 5 "Audit", story
	// F.3, shared 0399). Each is NULL when not recorded, and every one is in
	// the row hash of a row chained in canonical form v4. No secret value is
	// ever one of them: a tool name, a client name and opaque references.
	//
	// Via is ViaMCP (an external client) or ViaAssistant, also on a console
	// apply of an agent plan, so the "made by an agent" filter finds it.
	Via string
	// MCPClient is the registered name of the client of the step.
	MCPClient string
	// Tool is the admin tool of the step.
	Tool string
	// PlanID and ApprovalID are the plan the step belongs to and the
	// approval an apply consumed.
	PlanID     string
	ApprovalID string
	// CriticalApply is CriticalApplyClient or CriticalApplyConsole: where a
	// critical plan was applied.
	CriticalApply string
	// ConversationID and TurnID are the assistant conversation and turn of
	// the step; null until the assistant writes them (ADR-0064 M2).
	ConversationID string
	TurnID         string
}

// agentic reports whether the event carries a field of shared 0399.
func (e Event) agentic() bool {
	return e.Via != "" || e.MCPClient != "" || e.Tool != "" || e.PlanID != "" || e.ApprovalID != "" ||
		e.CriticalApply != "" || e.ConversationID != "" || e.TurnID != ""
}

// The values of Event.Via.
const (
	ViaMCP       = "mcp"
	ViaAssistant = "assistant"
)

// The values of Event.CriticalApply.
const (
	CriticalApplyClient  = "client"
	CriticalApplyConsole = "console"
)

// CredentialFormatLegacy is the one value of Event.CredentialFormat.
const CredentialFormatLegacy = "legacy"

// The credential_kind values of an admin audit row: the credentials table of
// ADR-0059 decision 7. No other value is ever written.
const (
	CredentialKindSession = "session"
	CredentialKindForm    = "form"
	CredentialKindSealed  = "sealed"
	CredentialKindToken   = "token"
	CredentialKindNative  = "native"
	CredentialKindRun     = "run"
	CredentialKindSystem  = "system"
	CredentialKindSCIM    = "scim"
	// CredentialKindMCP is an admin MCP session (ADR-0064 decision 4): the
	// value of auth.CredentialKindMCP, so the two cannot drift.
	CredentialKindMCP = string(auth.CredentialKindMCP)
)

// KnownCredentialKind reports whether kind is one of the credential_kind
// values.
func KnownCredentialKind(kind string) bool {
	switch kind {
	case CredentialKindSession, CredentialKindForm, CredentialKindSealed, CredentialKindToken,
		CredentialKindNative, CredentialKindRun, CredentialKindSystem, CredentialKindSCIM, CredentialKindMCP:
		return true
	}
	return false
}

// Recorder accepts an event for eventual persistence.
//
// Record MUST NOT block the caller and MUST NOT return an error: an audit write
// may never fail the request it describes. See PostgresRecorder for what
// happens instead when the write cannot be made.
type Recorder interface {
	Record(ctx context.Context, event Event)
}

/* ── annotation ─────────────────────────────────────────────────────────── */

type annotationKey struct{}

// Annotation is the domain meaning a handler can add to the record the audit
// middleware will write for the request it is serving.
//
// This is the answer to the level-of-emission trade-off (see
// internal/api/middleware/audit.go): the middleware alone knows HTTP shape but
// not what the request MEANT, and explicit call sites know the meaning but are
// forgotten on new routes. With an annotation, forgetting degrades a row from
// "PUT /api/v2/admin/user_suspend/{mode}/{userID} on user 42" to
// "PUT /api/v2/admin/user_suspend/{mode}/{userID}" — it never degrades to no
// row at all, which is the failure this whole package exists to remove.
//
// Only non-zero fields overwrite. A handler that annotates nothing changes
// nothing.
type Annotation struct {
	EventType  string
	Action     string
	EntityType string
	EntityID   *int64
	// EntityGUID names an entity that has a GUID; see Event.EntityGUID.
	EntityGUID *objectids.ObjectID
	EntityName string
	ProjectID  *objectids.ProjectID
	// Actor names a NON-USER caller, for example `scim:<client name>` for a
	// SCIM client. The middleware writes it into the row's actor_label
	// (Event.ActorLabel) when the request carries no user principal, so the
	// trail names the integration that made the change rather than showing
	// an empty actor. It never overrides a user.
	Actor string
	// ActorCredentialKind is the credential_kind of that non-user caller
	// (CredentialKindSCIM for a SCIM client, which never reaches the
	// permission resolver). Like Actor, it is written only when the request
	// carries no user principal.
	ActorCredentialKind string

	// CentralOverride marks the request as a central write into a project
	// the caller is not a member of (Event.CentralOverride). Once set by any
	// handler it stays set.
	CentralOverride bool
	// ReasonCode, Reason and ReasonMissing are set by the reason check of a
	// dangerous or critical action (R3.8).
	ReasonCode    string
	Reason        string
	ReasonMissing *bool
	// ElevationFlagged marks the row for the elevation review (R2.8a). Once
	// set by any handler or middleware it stays set.
	ElevationFlagged bool
}

// Administration is what an administration-mode permission resolution of the
// request knew about the caller (ADR-0059 R1.4a). The resolver records it on
// the request being audited; the middleware writes it into the row.
type Administration struct {
	// ActingRoles is the caller's standing administration roles, by name,
	// as the resolution read them. Never nil once recorded.
	ActingRoles []string
}

// AnnotationSlot is the mutable cell the middleware puts on the context before
// calling the handler and reads back after. A pointer is necessary: context
// values set by an inner handler are invisible to the middleware that wrapped
// it, because a context flows down and never back up.
type AnnotationSlot struct {
	annotation Annotation
	present    bool

	administration *Administration
	elevationID    string
}

// ContextWithAnnotationSlot marks ctx as "this request is being audited" and
// gives handlers somewhere to write. Called only by the audit middleware.
func ContextWithAnnotationSlot(ctx context.Context) (context.Context, *AnnotationSlot) {
	slot := &AnnotationSlot{}
	return context.WithValue(ctx, annotationKey{}, slot), slot
}

// Read returns the accumulated annotation and whether any handler wrote one.
func (s *AnnotationSlot) Read() (Annotation, bool) {
	if s == nil {
		return Annotation{}, false
	}
	return s.annotation, s.present
}

// Annotate records domain meaning for the request being served.
//
// It is a no-op — not an error and not a panic — when the request is not being
// audited, so a handler may call it unconditionally. That is deliberate: a
// handler must not have to know the audit policy, and a policy change must not
// be able to turn a handler into a panic.
//
// Not safe for concurrent calls within one request. Handlers are single
// goroutine per request; a handler that fans out must annotate before it does.
func Annotate(ctx context.Context, a Annotation) {
	slot, ok := ctx.Value(annotationKey{}).(*AnnotationSlot)
	if !ok || slot == nil {
		return
	}
	slot.present = true
	if a.EventType != "" {
		slot.annotation.EventType = a.EventType
	}
	if a.Action != "" {
		slot.annotation.Action = a.Action
	}
	if a.EntityType != "" {
		slot.annotation.EntityType = a.EntityType
	}
	if a.EntityID != nil {
		slot.annotation.EntityID = a.EntityID
	}
	if a.EntityGUID != nil {
		slot.annotation.EntityGUID = a.EntityGUID
	}
	if a.EntityName != "" {
		slot.annotation.EntityName = a.EntityName
	}
	if a.ProjectID != nil {
		slot.annotation.ProjectID = a.ProjectID
	}
	if a.Actor != "" {
		slot.annotation.Actor = a.Actor
	}
	if a.ActorCredentialKind != "" {
		slot.annotation.ActorCredentialKind = a.ActorCredentialKind
	}
	if a.CentralOverride {
		slot.annotation.CentralOverride = true
	}
	if a.ReasonCode != "" {
		slot.annotation.ReasonCode = a.ReasonCode
	}
	if a.Reason != "" {
		slot.annotation.Reason = a.Reason
	}
	if a.ReasonMissing != nil {
		slot.annotation.ReasonMissing = a.ReasonMissing
	}
	if a.ElevationFlagged {
		slot.annotation.ElevationFlagged = true
	}
}

// RecordAdministration records an administration-mode resolution of the
// caller on the request being audited, which makes its row an
// administration-mode row (ADR-0059 R1.4a). The permission resolver calls it;
// a later resolution of the same request replaces an earlier one. A no-op
// when the request is not being audited.
func RecordAdministration(ctx context.Context, a Administration) {
	slot, ok := ctx.Value(annotationKey{}).(*AnnotationSlot)
	if !ok || slot == nil {
		return
	}
	roles := append(make([]string, 0, len(a.ActingRoles)), a.ActingRoles...)
	slot.administration = &Administration{ActingRoles: roles}
}

// Administration returns the administration-mode resolution recorded on the
// request, and whether there was one.
func (s *AnnotationSlot) Administration() (Administration, bool) {
	if s == nil || s.administration == nil {
		return Administration{}, false
	}
	return *s.administration, true
}

// AdministrationFromContext returns the administration-mode resolution
// recorded on the request being audited, and whether there was one. A
// handler that writes its own audit row (an export, which a GET does not
// otherwise record) reads the acting roles here, so its row is an
// administration-mode row like the middleware's.
func AdministrationFromContext(ctx context.Context) (Administration, bool) {
	slot, _ := ctx.Value(annotationKey{}).(*AnnotationSlot)
	administration, ok := slot.Administration()
	if !ok {
		return Administration{}, false
	}
	administration.ActingRoles = append(make([]string, 0, len(administration.ActingRoles)), administration.ActingRoles...)
	return administration, true
}

type elevationKey struct{}

// ContextWithElevationID records the elevation the request is made under
// (R2.1 sets it; nothing does before). It is the context accessor of the
// elevation id: a code path below the audit middleware that calls it also
// writes the id into the row of the request being audited, because a context
// flows down and never back up.
func ContextWithElevationID(ctx context.Context, elevationID string) context.Context {
	if elevationID == "" {
		return ctx
	}
	if slot, ok := ctx.Value(annotationKey{}).(*AnnotationSlot); ok && slot != nil {
		slot.elevationID = elevationID
	}
	return context.WithValue(ctx, elevationKey{}, elevationID)
}

// ElevationIDFromContext answers the elevation the request is made under, ""
// for none.
func ElevationIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(elevationKey{}).(string)
	return id
}

// ElevationID answers the elevation id recorded on the slot below the audit
// middleware, "" for none.
func (s *AnnotationSlot) ElevationID() string {
	if s == nil {
		return ""
	}
	return s.elevationID
}

// ID is a convenience for the pointer fields above. It is for numbers only
// (a user, a proposal, a listing); an entity with a GUID uses GUID.
func ID[T ~int64](value T) *T { return &value }

// UserGUID is the value of Event.UserGUID. The zero id names nobody and gives nil.
func UserGUID(id objectids.UserID) *objectids.UserID {
	if !id.Valid() {
		return nil
	}
	return &id
}

// GUID is the value of Event.EntityGUID and Annotation.EntityGUID for any
// typed id (a project, agent, version, toolkit, skill, chat). The zero id
// names no entity and gives nil.
func GUID[T ~[16]byte](id T) *objectids.ObjectID {
	if id == (T{}) {
		return nil
	}
	object := objectids.ObjectID(id)
	return &object
}

type reasonCodeKey struct{}

// ContextWithReasonCode records the reason code the caller gave for a
// dangerous action (ADR-0059 R3.8a). The reason check sets it; a chained
// security event built from the request (internal/securityaudit/accessevent)
// carries it. The reason TEXT never travels this way: it is written to the
// admin audit row only, through Annotate.
func ContextWithReasonCode(ctx context.Context, code string) context.Context {
	if code == "" {
		return ctx
	}
	return context.WithValue(ctx, reasonCodeKey{}, code)
}

// ReasonCodeFromContext answers the reason code of the request, "" for none.
func ReasonCodeFromContext(ctx context.Context) string {
	code, _ := ctx.Value(reasonCodeKey{}).(string)
	return code
}

// actorLabelPrefixes are the kinds of caller that are not a person. An
// actor label names one of them; anything else (an address above all) is
// not a label. v3 of the chain hashes actor_label (shared 0336), so a value
// written there can never be blanked: only a non-personal name may go in.
var actorLabelPrefixes = []string{"scim:", "token:", "principal:", "system:", "service:"}

// NonPersonLabel returns s when it names a caller that is not a person
// (scim:<client>, token:<id>, principal:<kind>, system:<name>,
// service:<name>), else "". Every writer of actor_label passes its value
// through it (ADR-0058 E11.1b).
func NonPersonLabel(s string) string {
	s = strings.TrimSpace(s)
	for _, prefix := range actorLabelPrefixes {
		if strings.HasPrefix(s, prefix) && len(s) > len(prefix) {
			return s
		}
	}
	return ""
}
