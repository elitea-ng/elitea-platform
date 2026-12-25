// Package auditexport sends audit evidence to a customer's SIEM (ADR-0042
// decision 3, issue #1494).
//
// Three streams feed it: the security audit outbox
// (internal/securityaudit, whose relay offers each batch to an
// securityaudit.Exporter and keeps the rows pending until the exporter
// returns nil), centry.audit_events (the HTTP access audit, tailed by
// AuditEventsRelay in commit-safe order, with a persisted position per sink)
// and elitea_runtime.run_steps (the step records of a run, the same relay on
// stream run_steps). All are mapped to one versioned envelope, elitea.audit.v2 (libs/jsonschema/audit/v2), and sent
// to every configured Sink: an OTLP logs collector or a signed webhook.
//
// Delivery is at least once. A sink is acknowledged only after the receiver
// accepted the batch, so killing and restoring a receiver loses nothing; a
// receiver deduplicates on event_id. A healthy sink is not sent an event
// again because another sink failed; duplicates come only from a crash or a
// relay handover between a send and its acknowledgement. Export is asynchronous: it runs in the
// relays' goroutines and never blocks the request or run that produced the
// event.
package auditexport

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// SchemaVersion is the envelope's "schema" value. Version 2 is the only version
// after the switch to GUIDs (ADR-0068, decision 10): the fields keep their names,
// tenant.project_id is the GUID of the project (or null), and chain.partition of
// a chain that starts at the switch is a GUID. There is no period in which both
// versions are sent. The domain labels of the signed chain links and checkpoints
// (chainlink.Domain, CheckpointDomain) name the signed message, not this
// envelope, and keep their text.
const SchemaVersion = "elitea.audit.v2"

// Source names the evidence stream of an event.
type Source string

const (
	SourceSecurityAudit Source = "security_audit"
	// SourceAdminAudit is centry.audit_events, the HTTP access audit behind
	// the admin Audit Trail.
	SourceAdminAudit Source = "admin_audit"
	// SourceRunStep is elitea_runtime.run_steps, the step records of a run
	// (#1499), mapped by FromRunStep.
	SourceRunStep Source = "run_step"
	// SourceApproval and SourceSuspension are reserved for the ADR-0042
	// evidence added later; no mapper produces them yet.
	SourceApproval   Source = "approval"
	SourceSuspension Source = "suspension"
	// SourceSecuritySignal is one row of the security signal ledger (ADR-0058).
	SourceSecuritySignal Source = "security_signal"
)

// Outcome values.
const (
	OutcomeAllow   = "allow"
	OutcomeDeny    = "deny"
	OutcomeSuccess = "success"
	OutcomeFailure = "failure"
	OutcomeUnknown = "unknown"
)

// Event is one elitea.audit.v2 envelope. The JSON field order below is the
// order a receiver sees; fields with no value are omitted, never null.
type Event struct {
	Schema      string       `json:"schema"`
	EventID     string       `json:"event_id"`
	Time        string       `json:"time"`
	Source      Source       `json:"source"`
	EventType   string       `json:"event_type"`
	DeliverySeq *int64       `json:"delivery_seq,omitempty"`
	OCSF        *OCSF        `json:"ocsf,omitempty"`
	Signal      *Signal      `json:"signal,omitempty"`
	Tenant      Tenant       `json:"tenant"`
	Actor       Actor        `json:"actor"`
	Action      string       `json:"action"`
	Target      *Target      `json:"target,omitempty"`
	Outcome     string       `json:"outcome"`
	Correlation *Correlation `json:"correlation,omitempty"`
	Chain       *Chain       `json:"chain,omitempty"`
	Details     any          `json:"details"`

	// ref identifies the source row ("security_audit:42"), for dead letters
	// and logs. It is not part of the envelope.
	ref string
}

// Ref is the stream-qualified source row of the event.
func (e Event) Ref() string { return e.ref }

// OCSF is the OCSF class, when one fits.
type OCSF struct {
	ClassUID    int `json:"class_uid"`
	CategoryUID int `json:"category_uid"`
}

// Tenant is the event's tenant project.
type Tenant struct {
	// ProjectID is the project as a receiver sees it: the lower-case GUID, or
	// null when the row carries no project (the platform). It is always in the
	// envelope. A row of an old chain that names its project by number only
	// has no tenant here: an old number is not sent to a receiver, and a
	// project sink (scoped by GUID) does not receive it.
	ProjectID *objectids.ProjectID `json:"project_id"`
}

// TenantOf is the tenant of a project. The zero id is the platform, which has no
// project.
func TenantOf(project objectids.ProjectID) Tenant {
	if project.IsZero() {
		return Tenant{}
	}
	return Tenant{ProjectID: &project}
}

// TenantOfGUID is the tenant of a project named by its GUID. The nil GUID is the
// platform, which has no project.
func TenantOfGUID(project uuid.UUID) Tenant {
	return TenantOf(objectids.ProjectID(project))
}

// InProject reports whether the event belongs to the project.
func (t Tenant) InProject(project objectids.ProjectID) bool {
	return t.ProjectID != nil && project.Valid() && *t.ProjectID == project
}

// Actor is who acted.
type Actor struct {
	Type     string   `json:"type"`
	ID       string   `json:"id"`
	Email    string   `json:"email,omitempty"`
	Chain    []string `json:"chain,omitempty"`
	Fidelity string   `json:"fidelity,omitempty"`
	// Role is what the actor has to do with the signal: "subject" or
	// "affected". Only the security_signal stream sets it.
	Role string `json:"role,omitempty"`

	// subject is the surrogate of a person actor of a signal, kept by the
	// relay when it resolves the id for an identified sink, so a
	// pseudonymous sink keys the surrogate (identity_sink.go). Never
	// serialised.
	subject string
}

// Target is what the action acted on.
type Target struct {
	Type      string `json:"type,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	ReleaseID string `json:"release_id,omitempty"`
}

// Correlation ties the event to a trace or request.
type Correlation struct {
	TraceID        string `json:"trace_id,omitempty"`
	SpanID         string `json:"span_id,omitempty"`
	ParentSpanID   string `json:"parent_span_id,omitempty"`
	CorrelationID  string `json:"correlation_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
}

// Chain carries the tamper-evident chain fields.
type Chain struct {
	Partition string `json:"partition"`
	Sequence  int64  `json:"sequence"`
	PrevHash  string `json:"prev_hash"`
	Hash      string `json:"hash"`
	// Status is set by the export's chain check (E4.8a, chaincheck.go) on
	// every event of a partition from a break on ("broken_since=<sequence>")
	// or from a position the relay cannot vouch for
	// ("unverifiable_since=<sequence>"). Absent when the links check. It is
	// not part of any hash.
	Status string `json:"status,omitempty"`
}

// Signal is one security signal (ADR-0058 decision 1). The fields are
// optional except type, taxonomy_version, category and severity, matching the
// schema.
type Signal struct {
	Type            string            `json:"type"`
	TaxonomyVersion string            `json:"taxonomy_version"`
	Category        string            `json:"category"`
	Severity        string            `json:"severity"`
	DefaultSeverity string            `json:"default_severity,omitempty"`
	Confidence      string            `json:"confidence,omitempty"`
	Disposition     string            `json:"disposition,omitempty"`
	Detector        *SignalDetector   `json:"detector,omitempty"`
	Provenance      *SignalProvenance `json:"provenance,omitempty"`
	Locator         *SignalLocator    `json:"locator,omitempty"`
	Attribution     string            `json:"attribution,omitempty"`
	Labels          []string          `json:"labels,omitempty"`
	Count           int64             `json:"count,omitempty"`
	FirstSeen       string            `json:"first_seen,omitempty"`
	LastSeen        string            `json:"last_seen,omitempty"`
	Folded          []string          `json:"folded,omitempty"`
	DedupKey        string            `json:"dedup_key,omitempty"`
	Origin          string            `json:"origin,omitempty"`
	Evidence        *SignalEvidence   `json:"evidence,omitempty"`
	// API is the route template or the operation a refused call named
	// (OCSF api). Optional and additive (#2366).
	API string `json:"api,omitempty"`
	// SrcEndpoint is where a refused call came from (OCSF src_endpoint).
	// Optional and additive (#2366).
	SrcEndpoint *SignalEndpoint `json:"src_endpoint,omitempty"`
	// ClientAddress is the caller's address an access.* signal carries to
	// the formats that have an address field (OCSF src_endpoint.ip, the CEF
	// src of E4.5): the ledger's clear client key in the form the
	// security_signals address truncation setting gives
	// (securitysignal.ExportClientAddress, ADR-0058 E7.4): the /24 or /48 by
	// default, the full key when the platform administrator switched full
	// addresses on. Never serialised in the elitea envelope, whose schema
	// has no address field; empty for every other type.
	ClientAddress string `json:"-"`
}

// SignalEndpoint is the source of a refused call: the calling workload of an
// internal call. Later members are additive (no new envelope version).
type SignalEndpoint struct {
	SvcName string `json:"svc_name,omitempty"`
}

// SignalDetector is the detector of a signal.
type SignalDetector struct {
	Component string `json:"component"`
	Name      string `json:"name"`
	Type      string `json:"type"`
}

// SignalProvenance is the provenance of the content of a signal.
type SignalProvenance struct {
	Kind         string `json:"kind"`
	Toolkit      string `json:"toolkit,omitempty"`
	MCPServer    string `json:"mcp_server,omitempty"`
	DocumentID   string `json:"document_id,omitempty"`
	URLHost      string `json:"url_host,omitempty"`
	Author       string `json:"author,omitempty"`
	SelfSupplied *bool  `json:"self_supplied,omitempty"`
	Digest       string `json:"digest,omitempty"`
	Claimed      *bool  `json:"claimed,omitempty"`
}

// SignalLocator is the content-free locator of the matched span.
type SignalLocator struct {
	StepRef   string `json:"step_ref,omitempty"`
	PartIndex *int   `json:"part_index,omitempty"`
	ByteStart *int   `json:"byte_start,omitempty"`
	ByteEnd   *int   `json:"byte_end,omitempty"`
}

// SignalEvidence is a digest of a whole stored artifact.
type SignalEvidence struct {
	Digest string `json:"digest,omitempty"`
	Ref    string `json:"ref,omitempty"`
	// Excerpt is the masked excerpt of the excerpt content level (E7.2c,
	// signal_excerpt.go): built per send, never stored, and removed before
	// a dead letter is written.
	Excerpt string `json:"excerpt,omitempty"`
}

// CheckpointDetails (a chain.checkpoint event's details) is in checkpoint.go.

// SecurityAuditDetails is details for source security_audit.
type SecurityAuditDetails struct {
	Reasons              []string `json:"reasons"`
	CallingApplicationID string   `json:"calling_application_id,omitempty"`
	AuthenticationRef    string   `json:"authentication_ref,omitempty"`
	AgentBindingID       string   `json:"agent_binding_id,omitempty"`
	AuthorityID          string   `json:"authority_id,omitempty"`
	MandateRef           string   `json:"mandate_ref,omitempty"`
	DelegationRef        string   `json:"delegation_ref,omitempty"`
	GrantRef             string   `json:"grant_ref,omitempty"`
	WorkloadID           string   `json:"workload_id,omitempty"`
	ExecutionID          string   `json:"execution_id,omitempty"`
	InvocationID         string   `json:"invocation_id,omitempty"`
	DecisionID           string   `json:"decision_id,omitempty"`
	PolicyRevisionID     string   `json:"policy_revision_id,omitempty"`
	AuthorizationEpoch   int64    `json:"authorization_epoch"`
	RevocationEpoch      int64    `json:"revocation_epoch"`
	Arrangement          string   `json:"arrangement,omitempty"`
	OutboxSeq            int64    `json:"outbox_seq,omitempty"`
	// ChainHead and ChainLength are set on run.steps.anchored: the anchored
	// run's head hash and step count.
	ChainHead   string `json:"chain_head,omitempty"`
	ChainLength int64  `json:"chain_length,omitempty"`
	// Access is set on ai.elitea.security.v1.admin.access.changed (ADR-0059
	// R1.5): the change kind and the before and after sets by name. It has
	// no reason text field, and must never have one.
	Access *AccessChangeDetails `json:"access,omitempty"`
	// Elevation is set on ai.elitea.security.v1.admin.elevation (ADR-0059
	// R2.3): one step of a break-glass elevation. Ids, codes and numbers
	// only: it has no reason text and no note text field, and must never
	// have one.
	Elevation *ElevationDetails `json:"elevation,omitempty"`
}

// ElevationDetails is details.elevation of an admin.elevation event.
type ElevationDetails struct {
	Action       string           `json:"action"`
	Source       string           `json:"source"`
	ElevationID  string           `json:"elevation_id,omitempty"`
	UserID       objectids.UserID `json:"user_id,omitzero"`
	Level        string           `json:"level,omitempty"`
	Path         string           `json:"path,omitempty"`
	ReasonCode   string           `json:"reason_code,omitempty"`
	ExpiresAt    string           `json:"expires_at,omitempty"`
	EndReason    string           `json:"end_reason,omitempty"`
	NoteID       string           `json:"note_id,omitempty"`
	NoteLength   *int             `json:"note_length,omitempty"`
	CredentialID string           `json:"credential_id,omitempty"`
}

// AccessChangeDetails is details.access of an admin.access.changed event.
type AccessChangeDetails struct {
	Kind        string                   `json:"kind"`
	Mode        string                   `json:"mode,omitempty"`
	Source      string                   `json:"source,omitempty"`
	Before      []string                 `json:"before"`
	After       []string                 `json:"after"`
	Fields      []string                 `json:"fields,omitempty"`
	ElevationID string                   `json:"elevation_id,omitempty"`
	ReasonCode  string                   `json:"reason_code,omitempty"`
	Membership  *AccessMembershipDetails `json:"membership,omitempty"`
	// LockedRoles are the locked roles the change touched (ADR-0059 R1.6
	// prerequisite); absent on an event written before the field existed.
	LockedRoles []string `json:"locked_roles,omitempty"`
}

// AccessMembershipDetails are the facts of a central membership write.
type AccessMembershipDetails struct {
	ActorIsMember        bool `json:"actor_is_member"`
	MemberHoldsAdminRole bool `json:"member_holds_admin_role"`
	Bulk                 bool `json:"bulk"`
}

// AdminAuditDetails is details for source admin_audit.
//
// The role-use fields after is_error (ADR-0059 decision 8, R1.4a, exported
// by R1.4b) are appended, never reordered: field order is part of the
// envelope. Each is omitted when its column is NULL (a row written before
// shared 0268, or a request with no administration resolution). The reason
// text is never exported: only reason_code leaves the row.
type AdminAuditDetails struct {
	RowID      int64    `json:"row_id"`
	HTTPMethod string   `json:"http_method,omitempty"`
	HTTPRoute  string   `json:"http_route,omitempty"`
	StatusCode *int32   `json:"status_code,omitempty"`
	DurationMS *float64 `json:"duration_ms,omitempty"`
	IsError    bool     `json:"is_error"`
	// ActingRoles is nil for NULL and points to an empty slice for {} (a
	// credential that acts with no administration role): the two differ.
	ActingRoles      *[]string `json:"acting_roles,omitempty"`
	ElevationID      string    `json:"elevation_id,omitempty"`
	CredentialKind   string    `json:"credential_kind,omitempty"`
	CentralOverride  *bool     `json:"central_override,omitempty"`
	ReasonCode       string    `json:"reason_code,omitempty"`
	ReasonMissing    *bool     `json:"reason_missing,omitempty"`
	ElevationFlagged *bool     `json:"elevation_flagged,omitempty"`
	// The fields of a step an agent made (ADR-0064 F.3, shared 0399),
	// appended after elevation_flagged; each is omitted when its column is
	// NULL. A secret value is never one of them.
	Via            string `json:"via,omitempty"`
	MCPClient      string `json:"mcp_client,omitempty"`
	Tool           string `json:"tool,omitempty"`
	PlanID         string `json:"plan_id,omitempty"`
	ApprovalID     string `json:"approval_id,omitempty"`
	CriticalApply  string `json:"critical_apply,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	TurnID         string `json:"turn_id,omitempty"`
}

// storedSecurityEvent is the stored CloudEvents form, decoded leniently: the
// exporter must keep working when a later version adds a field.
type storedSecurityEvent struct {
	ID              string `json:"id"`
	Type            string `json:"type"`
	Subject         string `json:"subject"`
	Time            string `json:"time"`
	OCSFClassUID    int    `json:"ocsfclassuid"`
	OCSFCategoryUID int    `json:"ocsfcategoryuid"`
	Data            struct {
		TenantProjectID      int64                `json:"tenant_project_id"`
		ProjectGUID          string               `json:"project_guid"`
		Action               string               `json:"action"`
		Effect               string               `json:"effect"`
		Reasons              []string             `json:"reasons"`
		PrincipalRef         string               `json:"principal_ref"`
		ActorChain           []string             `json:"actor_chain"`
		ActorFidelity        string               `json:"actor_fidelity"`
		CallingApplicationID string               `json:"calling_application_id"`
		AuthenticationRef    string               `json:"authentication_ref"`
		AgentBindingID       string               `json:"agent_binding_id"`
		AuthorityID          string               `json:"authority_id"`
		MandateRef           string               `json:"mandate_ref"`
		DelegationRef        string               `json:"delegation_ref"`
		GrantRef             string               `json:"grant_ref"`
		WorkloadID           string               `json:"workload_id"`
		ExecutionID          string               `json:"execution_id"`
		InvocationID         string               `json:"invocation_id"`
		DecisionID           string               `json:"decision_id"`
		ResourceType         string               `json:"resource_type"`
		ResourceID           string               `json:"resource_id"`
		PolicyRevisionID     string               `json:"policy_revision_id"`
		AuthorizationEpoch   int64                `json:"authorization_epoch"`
		RevocationEpoch      int64                `json:"revocation_epoch"`
		Arrangement          string               `json:"arrangement"`
		CorrelationID        string               `json:"correlation_id"`
		ChainHead            string               `json:"chain_head"`
		ChainLength          int64                `json:"chain_length"`
		Access               *AccessChangeDetails `json:"access"`
		Elevation            *storedElevation     `json:"elevation"`
	} `json:"data"`
}

// storedElevation reads details.elevation of a stored event. An event of an old
// chain names its person by number: the number is dropped, not refused, because
// the rest of the event must still reach a receiver.
type storedElevation ElevationDetails

func (e *storedElevation) UnmarshalJSON(raw []byte) error {
	var stored struct {
		ElevationDetails
		UserID any `json:"user_id"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return err
	}
	*e = storedElevation(stored.ElevationDetails)
	if text, ok := stored.UserID.(string); ok {
		id, err := objectids.ParseUserID(text)
		if err != nil {
			return fmt.Errorf("elevation.user_id: %w", err)
		}
		e.UserID = id
	}
	return nil
}

// FromSecurityRecord maps one security audit record to the envelope.
func FromSecurityRecord(record securityaudit.Record) (Event, error) {
	var stored storedSecurityEvent
	if err := json.Unmarshal(record.Event, &stored); err != nil {
		return Event{}, fmt.Errorf("security audit record seq %d: decode stored event: %w", record.Seq, err)
	}
	if stored.ID == "" || stored.Time == "" {
		return Event{}, fmt.Errorf("security audit record seq %d: stored event has no id or time", record.Seq)
	}
	d := stored.Data
	// An event of a chain that starts at the switch names its project by GUID
	// (data.project_guid, the nil GUID is the platform); an event of an old chain
	// names it by number, which a receiver is not given.
	tenant := Tenant{}
	if d.ProjectGUID != "" {
		project, err := uuid.Parse(d.ProjectGUID)
		if err != nil {
			return Event{}, fmt.Errorf("security audit record seq %d: project_guid: %w", record.Seq, err)
		}
		tenant = TenantOfGUID(project)
	}

	actor := Actor{Type: "unknown", ID: "unknown", Chain: exportedPrincipals(d.ActorChain), Fidelity: d.ActorFidelity}
	switch {
	case d.PrincipalRef != "":
		actor.Type, actor.ID = "principal", exportedPrincipal(d.PrincipalRef)
	case d.AgentBindingID != "":
		actor.Type, actor.ID = "agent", d.AgentBindingID
	}
	outcome := OutcomeSuccess
	switch d.Effect {
	case "allow":
		outcome = OutcomeAllow
	case "deny":
		outcome = OutcomeDeny
	}
	var target *Target
	if d.ResourceType != "" || d.ResourceID != "" {
		target = &Target{Type: d.ResourceType, ID: d.ResourceID}
		if target.Type == "user" {
			target.ID = exportedPrincipal(target.ID)
		}
	}
	var correlation *Correlation
	if d.CorrelationID != "" {
		correlation = &Correlation{CorrelationID: d.CorrelationID}
	}
	reasons := d.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	partition := record.PartitionKey
	return Event{
		Schema:    SchemaVersion,
		EventID:   stored.ID,
		Time:      stored.Time,
		Source:    SourceSecurityAudit,
		EventType: stored.Type,
		OCSF:      &OCSF{ClassUID: stored.OCSFClassUID, CategoryUID: stored.OCSFCategoryUID},
		Tenant:    tenant,
		Actor:     actor,
		Action:    d.Action,
		Target:    target,
		Outcome:   outcome,

		Correlation: correlation,
		Chain: &Chain{
			Partition: partition,
			Sequence:  record.PartitionSeq,
			PrevHash:  hex.EncodeToString(record.PrevHash[:]),
			Hash:      hex.EncodeToString(record.Hash[:]),
		},
		Details: SecurityAuditDetails{
			Reasons:              reasons,
			CallingApplicationID: d.CallingApplicationID,
			AuthenticationRef:    d.AuthenticationRef,
			AgentBindingID:       d.AgentBindingID,
			AuthorityID:          d.AuthorityID,
			MandateRef:           d.MandateRef,
			DelegationRef:        d.DelegationRef,
			GrantRef:             d.GrantRef,
			WorkloadID:           d.WorkloadID,
			ExecutionID:          d.ExecutionID,
			InvocationID:         d.InvocationID,
			DecisionID:           d.DecisionID,
			PolicyRevisionID:     d.PolicyRevisionID,
			AuthorizationEpoch:   d.AuthorizationEpoch,
			RevocationEpoch:      d.RevocationEpoch,
			Arrangement:          d.Arrangement,
			OutboxSeq:            record.Seq,
			ChainHead:            d.ChainHead,
			ChainLength:          d.ChainLength,
			Access:               accessDetails(d.Access),
			Elevation:            (*ElevationDetails)(d.Elevation),
		},
		ref: string(SourceSecurityAudit) + ":" + strconv.FormatInt(record.Seq, 10),
	}, nil
}

// AuditRow is one centry.audit_events row, the columns the exporter reads.
type AuditRow struct {
	ID        int64
	Timestamp time.Time
	// PersonNumber is the old number of the person of a row written before the switch.
	// A receiver is not given it.
	PersonNumber *int64
	// UserGUID is the person of a row written after the switch (shared 0436). A
	// row has a number or a GUID, never both.
	UserGUID *objectids.UserID
	// UserEmail is the stored copy of rows written before shared 0336
	// (ADR-0058 E11.1b); ActorLabel the label of a caller that is not a
	// user, from 0336 on. Only a row with no user id exports either, as its
	// actor label.
	UserEmail  string
	ActorLabel string
	ProjectID  *int64
	// ProjectGUID is the project of a row written after the switch (shared
	// 0432). A row has a number or a GUID, never both.
	ProjectGUID *uuid.UUID
	EventType   string
	Action      string
	HTTPMethod  string
	HTTPRoute   string
	StatusCode  *int32
	DurationMS  *float64
	IsError     bool
	EntityType  string
	EntityID    *int64
	// EntityGUID is the entity of a row written after the switch when it is a
	// project, agent, version, toolkit, skill or chat (shared 0432). EntityType
	// tells its kind. A row has a number or a GUID, never both.
	EntityGUID   *objectids.ObjectID
	EntityName   string
	TraceID      string
	SpanID       string
	ParentSpanID string
	// The chain position and links (shared migration 0206, from
	// elitea_runtime.audit_events_chain). Nil on a row written before the
	// chain existed.
	PartitionKey *string
	PartitionSeq *int64
	PrevHash     []byte
	Hash         []byte
	// The role-use columns (shared 0268 and 0275); nil or "" when NULL. The
	// reason text is not read: it is never exported.
	ActingRoles      *[]string
	ElevationID      string
	CredentialKind   string
	CentralOverride  *bool
	ReasonCode       string
	ReasonMissing    *bool
	ElevationFlagged *bool
	// The columns of shared 0399 ("" when NULL).
	Via, MCPClient, Tool, PlanID, ApprovalID, CriticalApply, ConversationID, TurnID string
}

// auditNamespace derives event ids of audit_events rows. The id is a pure
// function of the row id, so a re-export carries the same event_id.
var auditNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("urn:elitea:audit:centry.audit_events"))

// AuditEventID is the event_id of an audit_events row.
func AuditEventID(rowID int64) string {
	return uuid.NewSHA1(auditNamespace, []byte(strconv.FormatInt(rowID, 10))).String()
}

// FromAuditRow maps one audit_events row to the envelope.
func FromAuditRow(row AuditRow) Event {
	// A person is named by user id; the relay's prepare pass gives a user
	// actor the account's current email (audit_identity.go). Only a caller
	// that is not a user keeps a label: actor_label, or the stored copy of
	// an older row. A user row's stored email is never exported.
	actor := Actor{Type: "unknown", ID: "unknown"}
	if row.PersonNumber == nil && row.UserGUID == nil {
		actor.Email = row.ActorLabel
		if actor.Email == "" {
			actor.Email = row.UserEmail
		}
	}
	switch {
	case row.UserGUID != nil:
		actor.Type, actor.ID = "user", row.UserGUID.String()
	case row.PersonNumber != nil:
		// An older row names its person by number, which a receiver is not given.
		actor.Type = "user"
	case row.EventType == "schedule" || row.EventType == "admin_task":
		actor.Type, actor.ID = "system", row.EventType
	}
	outcome := OutcomeSuccess
	if row.IsError {
		outcome = OutcomeFailure
	}
	action := strings.TrimSpace(row.Action)
	if action == "" {
		action = row.EventType
	}
	var ocsf *OCSF
	if row.EventType == "api" {
		ocsf = &OCSF{ClassUID: securityaudit.OCSFClassAPIActivity, CategoryUID: securityaudit.OCSFCategoryApplicationActivity}
	}
	var target *Target
	if row.EntityType != "" || row.EntityID != nil || row.EntityGUID != nil || row.EntityName != "" {
		target = &Target{Type: row.EntityType, Name: row.EntityName}
		switch {
		case row.EntityGUID != nil:
			target.ID = row.EntityGUID.String()
		case row.EntityID != nil:
			target.ID = strconv.FormatInt(*row.EntityID, 10)
		}
	}
	var correlation *Correlation
	if row.TraceID != "" || row.SpanID != "" || row.ParentSpanID != "" {
		correlation = &Correlation{TraceID: row.TraceID, SpanID: row.SpanID, ParentSpanID: row.ParentSpanID}
	}
	// A row from before the chain, or one whose links are malformed, carries
	// no chain object rather than one that cannot verify.
	var chain *Chain
	if row.PartitionKey != nil && row.PartitionSeq != nil && *row.PartitionSeq >= 1 &&
		len(row.PrevHash) == len(securityaudit.Hash{}) && len(row.Hash) == len(securityaudit.Hash{}) {
		chain = &Chain{
			Partition: *row.PartitionKey,
			Sequence:  *row.PartitionSeq,
			PrevHash:  hex.EncodeToString(row.PrevHash),
			Hash:      hex.EncodeToString(row.Hash),
		}
	}
	// The column is free text; the schema's enum is the closed list of
	// audit.KnownCredentialKind. A value outside it is not exported rather
	// than failing a receiver that validates the envelope.
	credentialKind := row.CredentialKind
	if !audit.KnownCredentialKind(credentialKind) {
		credentialKind = ""
	}
	return Event{
		Schema:      SchemaVersion,
		EventID:     AuditEventID(row.ID),
		Time:        row.Timestamp.UTC().Format(time.RFC3339Nano),
		Source:      SourceAdminAudit,
		EventType:   row.EventType,
		OCSF:        ocsf,
		Tenant:      auditRowTenant(row),
		Actor:       actor,
		Action:      action,
		Target:      target,
		Outcome:     outcome,
		Correlation: correlation,
		Chain:       chain,
		Details: AdminAuditDetails{
			RowID: row.ID, HTTPMethod: row.HTTPMethod, HTTPRoute: row.HTTPRoute,
			StatusCode: row.StatusCode, DurationMS: row.DurationMS, IsError: row.IsError,
			ActingRoles: row.ActingRoles, ElevationID: row.ElevationID, CredentialKind: credentialKind,
			CentralOverride: row.CentralOverride, ReasonCode: row.ReasonCode, ReasonMissing: row.ReasonMissing,
			ElevationFlagged: row.ElevationFlagged,
			Via:              closedValue(row.Via, audit.ViaMCP, audit.ViaAssistant),
			MCPClient:        row.MCPClient, Tool: row.Tool, PlanID: row.PlanID, ApprovalID: row.ApprovalID,
			CriticalApply:  closedValue(row.CriticalApply, audit.CriticalApplyClient, audit.CriticalApplyConsole),
			ConversationID: row.ConversationID, TurnID: row.TurnID,
		},
		ref: string(SourceAdminAudit) + ":" + strconv.FormatInt(row.ID, 10),
	}
}

// accessDetails normalises the stored access change: the sets are never
// null.
func accessDetails(access *AccessChangeDetails) *AccessChangeDetails {
	if access == nil {
		return nil
	}
	out := *access
	if out.Before == nil {
		out.Before = []string{}
	}
	if out.After == nil {
		out.After = []string{}
	}
	return &out
}

// closedValue is value when it is one of the schema's enum values, else "":
// the column is free text and a value outside the enum is not exported
// rather than failing a receiver that validates the envelope.
func closedValue(value string, allowed ...string) string {
	if slices.Contains(allowed, value) {
		return value
	}
	return ""
}

// auditRowTenant is the tenant of a row of the admin audit: the GUID of a row
// written after the switch. An older row names its project by number only and
// has no tenant (the number is not sent, and no sink is scoped by it).
func auditRowTenant(row AuditRow) Tenant {
	if row.ProjectGUID != nil {
		return TenantOfGUID(*row.ProjectGUID)
	}
	return Tenant{}
}
