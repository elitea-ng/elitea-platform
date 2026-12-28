// Package securityaudit is the durable, non-dropping security audit path of
// ADR-0039 (issue #1114).
//
// Every governed decision, credential redemption, grant, binding, mandate or
// delegation change and epoch bump writes one SecurityEvent through an
// Appender, in the SAME transaction as the change. The event goes into
// elitea_runtime.security_audit_outbox with a per-partition hash chain. The
// Relay copies it, in seq order, to the append-only durable store
// elitea_identity.security_audit_events and then to an optional Exporter.
// Nothing on this path drops an event: an append error fails the caller, a
// relay or exporter error leaves the row pending, and the backlog metric
// raises an alert above the policy threshold.
//
// The HTTP access audit (internal/audit) is a different path. It favours
// request availability and may drop events. It is not changed here.
//
// PostgreSQL is the authority. No event goes on NATS.
//
// An event carries references and digests only. It never holds a token, a
// secret, an assertion or a provider response (spec-identity-tenant-boundary,
// "Error and audit boundary").
package securityaudit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// EventType is the CloudEvents `type` attribute.
type EventType string

const (
	TypeDecision          EventType = "ai.elitea.security.v1.decision"
	TypeCredentialRedeem  EventType = "ai.elitea.security.v1.credential.redeemed"
	TypeGrantChanged      EventType = "ai.elitea.security.v1.grant.changed"
	TypeBindingChanged    EventType = "ai.elitea.security.v1.binding.changed"
	TypeMandateChanged    EventType = "ai.elitea.security.v1.mandate.changed"
	TypeDelegationChanged EventType = "ai.elitea.security.v1.delegation.changed"
	TypeEpochBumped       EventType = "ai.elitea.security.v1.epoch.bumped"
	// TypeExternalIdentityChanged is a state change of an external agent
	// identity (#1151).
	TypeExternalIdentityChanged EventType = "ai.elitea.security.v1.external.identity.changed"
	// TypeExternalIdentityDrift is a reconcile finding (#1154): an
	// out-of-band provider change (action external_identity.drift.disabled,
	// .missing, .replaced or .changed) or an Elitea-tagged provider object
	// with no record (action external_identity.orphan).
	TypeExternalIdentityDrift EventType = "ai.elitea.security.v1.external.identity.drift"
	// TypeAgentSession is one Broker.OpenSession or Broker.Credential call
	// (#1151), allowed or denied.
	TypeAgentSession EventType = "ai.elitea.security.v1.agent.session"
	TypeProbe        EventType = "ai.elitea.security.v1.probe"
	// TypeAgentLifecycle is an agent lifecycle governance change (ADR-0040,
	// #1497): a change request transition (action agent.change.*), a tier
	// change (agent.registry.tier_changed), a certification state change
	// (agent.certification.*) or an attestation (agent.attestation.*).
	TypeAgentLifecycle EventType = "ai.elitea.security.v1.agent.lifecycle"
	// TypeRunStepsAnchored anchors a run's step record chain (ADR-0042,
	// #1499): ChainHead is the hex hash of the run's last step and
	// ChainLength its step count, at settlement. Written on every install,
	// whatever the credential governance profile.
	TypeRunStepsAnchored EventType = "ai.elitea.security.v1.run.steps.anchored"
	// TypeRunExternalWait is one step of a run's wait for an external
	// condition (ADR-0045 Amendment 1, A1.6): action
	// run.external_wait.admitted, .refused, .check_requested, .resumed,
	// .timed_out or .cancelled. ResourceID is the wait; Reasons carry the
	// condition type, the repository, the commit, the result status and, for
	// a resume, resumed_by. Never a token and never check text. Part of the
	// ADR-0042 evidence export with every security_audit event.
	TypeRunExternalWait EventType = "ai.elitea.security.v1.run.external.wait"
	// TypeConnectorApproval is a connector request state change (ADR-0044
	// decision 1, #1501): created, submitted, withdrawn, approved (with the
	// grants and egress entries it wrote) or rejected (action
	// connector.request.*).
	TypeConnectorApproval EventType = "ai.elitea.security.v1.connector.approval"
	// TypeCredentialReview is a credential and access review action
	// (ADR-0044 decision 5, #1501): a stale credential flagged
	// (credential.stale.flagged), a credential revoked from the inventory or
	// by the staleness routine (credential.revoked), or an unused grant
	// removed from the permission trimming report (permission.trimmed).
	TypeCredentialReview EventType = "ai.elitea.security.v1.credential.review"
	// TypeRemoteAgent is a delegation assertion decision (ADR-0044
	// decision 4, #1501): an outbound assertion minted or refused
	// (remote_agent.assertion.minted, .mint_refused), and an inbound one
	// accepted or refused at the MCP endpoint (remote_agent.assertion.accepted,
	// .refused), or an agent invocation refused for its caller or its scope
	// (remote_agent.invocation.refused). The reasons carry the refusal code.
	// No event holds the assertion itself.
	TypeRemoteAgent EventType = "ai.elitea.security.v1.remote_agent.assertion"
	// TypeAgentApproval is one row of the approval decision ledger
	// (ADR-0041 decision 5, #1491): a pause of a sensitive tool or a review
	// node (agent.approval.paused), its decision (agent.approval.approved,
	// .rejected, .edited, .answered, .other), its end without a decision
	// (agent.approval.timed_out, .cancelled, .superseded) and each
	// unattended outcome (agent.approval.unattended_failed,
	// .unattended_skipped, .unattended_waiting). ToolName, ToolkitName and
	// ArgumentsDigest name the call; the arguments are never in the event.
	TypeAgentApproval EventType = "ai.elitea.security.v1.agent.approval"
	// TypeAgentBreaker is a trip of the agent circuit breaker (ADR-0041
	// decision 2, #1498): action agent.breaker.tripped, the agent as the
	// resource, the rule, the observed value, the threshold, the tier, the
	// resume requirement and the suspension id as reason codes. Written on
	// every install, whatever the credential governance profile.
	TypeAgentBreaker EventType = "ai.elitea.security.v1.agent.breaker"
	// TypeAgentCapOverride is a run cap override (ADR-0041 decision 3,
	// #1498): a holder of safety.override_cap let the conversation of a run
	// that stopped at a cap continue past that cap once
	// (agent.cap.override.granted). ResourceID is the stopped response,
	// ExecutionID its run, and the reasons name the cap.
	TypeAgentCapOverride EventType = "ai.elitea.security.v1.agent.cap.override"
	// TypeConfigChanged is a change of governed platform configuration
	// (ADR-0043 decision 3, #1500): action config.platform_preamble.revised
	// for a new platform preamble revision. ResourceType is the
	// configuration section, ResourceID the revision, and the reasons give
	// the revision and the sha256 of the text. The text is never in the
	// event.
	TypeConfigChanged EventType = "ai.elitea.security.v1.config.changed"
	// TypeIdentityLinkChanged is an operator change of a user's federated
	// identity link (issue #1460), written by `elitea-main oidc-relink`. The
	// actions are identity.oidc_link.replaced (an account's OIDC subject
	// replaced by a new one), identity.oidc_link.cleared (the subject removed,
	// so that the next login links the account again by email) and
	// identity.oidc_link.added (a new subject on an account with no OIDC
	// link). ResourceType is "user" and ResourceID the user id, PrincipalRef
	// the operator, and the reasons are the codes provider_namespace:oidc and
	// via:oidc-relink. No subject is in the event, and no digest of one: a
	// subject is often guessable (a numeric id, an email address), so its
	// unsalted digest would disclose it.
	//
	// The action identity.binding.rebound (issue 2558) is a super_admin's
	// re-bind of the accounts linked under one provider and issuer onto a
	// provider's current issuer (POST
	// /api/v2/console/identity_providers/console/{key}/rebind).
	// ResourceType is "identity_provider" and ResourceID its key, and the
	// reasons are provider_namespace:<oidc|saml>, from_provider:<key> or
	// from:unbound, to_provider:<key> and rebound:<count>.
	TypeIdentityLinkChanged EventType = "ai.elitea.security.v1.identity.link.changed"
	// TypeAgentMemoryChanged is a change of an agent's own memory (ADR-0050
	// decision 1b, #1607): action agent.memory.remembered, .approved,
	// .rejected, .edited, .archived, .deleted, .cleared or .opted_out.
	// ResourceID is "<application id>:<entry id>" ("<application id>" for a
	// clear). The entry text is never in the event.
	TypeAgentMemoryChanged EventType = "ai.elitea.security.v1.agent.memory.changed"
	// TypeAgentProposalChanged is a change of an agent proposal (ADR-0050
	// decision 5a, #1615): action agent.proposal.proposed, .created,
	// .dismissed, .seeded (the kept memory saved into the new agent), or
	// agent.copied_to_project for a Copy to project.
	// ResourceID is the proposal id ("<source project>:<application id>"
	// for a copy). No draft text is in the event.
	TypeAgentProposalChanged EventType = "ai.elitea.security.v1.agent.proposal.changed"
	// TypeAgentWorkforceChanged is a change on the agent workforce (ADR-0050
	// decisions 5g-5j, #1616): action agent.workforce.proposed, .approved,
	// .rejected, .asked_owner, .owner_commented, .appealed, .appeal_granted,
	// .appeal_upheld, .reinstated, .deleted. ResourceID is the proposal id
	// (the agent id for a reinstatement or a deletion); the reasons carry
	// the stage and the evidence digest.
	TypeAgentWorkforceChanged EventType = "ai.elitea.security.v1.agent.workforce.changed"
	// TypeUserRestriction is the start or the end of a security signal
	// response that restricts a person (ADR-0058 decision 5, E5.14a #2416
	// and E5.14b #2676): action user.restriction.started or .ended.
	// ResourceType is "user" and ResourceID the user id; the reasons carry
	// the kind, the cause, how it ended and the response id. Never the
	// operator's note.
	TypeUserRestriction EventType = "ai.elitea.security.v1.user.restriction"
	// TypeEvidenceRead is one read of stored step content through the
	// central evidence reference route (ADR-0058 section 7, E7.1b #2682):
	// action evidence.reference.resolved. ResourceType is
	// "security_signal" and ResourceID the signal's ledger row id,
	// TenantProjectID the signal's project, ExecutionID its run. The
	// reasons are the reason code the reader stated ("reason:<code>", one
	// of a fixed list), the step side ("side:<side>") and the step
	// ("step:<uuid>"). Never free text and never the content.
	TypeEvidenceRead EventType = "ai.elitea.security.v1.evidence.read"
	// TypeSubjectReidentified is one re-identification of a pseudonym in
	// the console (ADR-0058 section 7, E7.3 #2431): action
	// security.signals.reidentify.resolve. ResourceType is
	// "security_signal" and ResourceID the signal's ledger row id,
	// TenantProjectID the signal's project, PrincipalRef the resolver.
	// Effect is allow when the route answered (a person or an erased
	// subject) and deny when it refused the stated reason. The reasons are
	// the reason code ("reason:<code>", one of a fixed list), the hold the
	// reason names ("hold:<id>", legal_hold only), the subject's role in
	// the signal ("role:<role>") and the outcome ("outcome:resolved",
	// "outcome:erased" or "outcome:refused"). Never free text and never
	// the person: no user id, name or e-mail of the resolved subject.
	TypeSubjectReidentified EventType = "ai.elitea.security.v1.subject.reidentified"
)

// OCSF class and category uids (https://schema.ocsf.io).
const (
	OCSFCategoryIAM                 = 3
	OCSFCategoryApplicationActivity = 6

	OCSFClassAccountChange        = 3001
	OCSFClassEntityManagement     = 3004
	OCSFClassAuthorizeSession     = 3003
	OCSFClassUserAccessManagement = 3005
	OCSFClassAPIActivity          = 6003
)

// ocsfClasses is the OCSF class of each event type. An event type with no
// entry is unknown and refused.
var ocsfClasses = map[EventType]int{
	TypeDecision:                OCSFClassAuthorizeSession,
	TypeCredentialRedeem:        OCSFClassAuthorizeSession,
	TypeGrantChanged:            OCSFClassUserAccessManagement,
	TypeMandateChanged:          OCSFClassUserAccessManagement,
	TypeDelegationChanged:       OCSFClassUserAccessManagement,
	TypeBindingChanged:          OCSFClassEntityManagement,
	TypeEpochBumped:             OCSFClassEntityManagement,
	TypeExternalIdentityChanged: OCSFClassEntityManagement,
	TypeExternalIdentityDrift:   OCSFClassEntityManagement,
	TypeAgentSession:            OCSFClassAuthorizeSession,
	TypeProbe:                   OCSFClassAPIActivity,
	TypeAgentLifecycle:          OCSFClassEntityManagement,
	TypeRunStepsAnchored:        OCSFClassAPIActivity,
	TypeRunExternalWait:         OCSFClassAPIActivity,
	TypeConnectorApproval:       OCSFClassEntityManagement,
	TypeCredentialReview:        OCSFClassUserAccessManagement,
	TypeRemoteAgent:             OCSFClassAuthorizeSession,
	TypeAgentApproval:           OCSFClassAPIActivity,
	TypeAgentBreaker:            OCSFClassEntityManagement,
	TypeAgentCapOverride:        OCSFClassAPIActivity,
	TypeConfigChanged:           OCSFClassEntityManagement,
	TypeIdentityLinkChanged:     OCSFClassAccountChange,
	TypeAgentMemoryChanged:      OCSFClassEntityManagement,
	TypeAgentProposalChanged:    OCSFClassEntityManagement,
	TypeAgentWorkforceChanged:   OCSFClassEntityManagement,
	// What a person may do for a bounded time: User Access Management.
	TypeUserRestriction: OCSFClassUserAccessManagement,
	// A read of stored content through an API: API Activity.
	TypeEvidenceRead: OCSFClassAPIActivity,
	// A read of a person's identity through an API: API Activity, like an
	// evidence read.
	TypeSubjectReidentified: OCSFClassAPIActivity,
	// A change of who holds what: User Access Management, like a grant.
	TypeAdminAccessChanged: OCSFClassUserAccessManagement,
	// A step of a break-glass elevation changes who holds administrative
	// access, and for how long: User Access Management, like its sibling
	// admin.access.changed (ADR-0059 R2.3).
	TypeAdminElevation: OCSFClassUserAccessManagement,
}

// OCSFClassUID returns the OCSF class of t and whether t is known.
func OCSFClassUID(t EventType) (int, bool) {
	class, ok := ocsfClasses[t]
	return class, ok
}

// Valid reports whether t is a known event type.
func (t EventType) Valid() bool {
	_, ok := ocsfClasses[t]
	return ok
}

// Effect is the result of a decision.
type Effect string

const (
	EffectAllow Effect = "allow"
	EffectDeny  Effect = "deny"
)

// Arrangement names the authority that decided (ADR-0039 decision 9).
type Arrangement string

const (
	ArrangementA Arrangement = "A"
	ArrangementB Arrangement = "B"
	ArrangementC Arrangement = "C"
)

// ActorFidelity is the normalised actor fidelity (ADR-0039 decision 5).
type ActorFidelity string

const (
	FidelityNativeAct     ActorFidelity = "native_act"
	FidelityConfiguredAct ActorFidelity = "configured_act"
	FidelityAZPOnly       ActorFidelity = "azp_only"
	FidelityAttributed    ActorFidelity = "attributed"
	FidelityNone          ActorFidelity = "none"
)

const (
	// SpecVersion is the CloudEvents version of the envelope.
	SpecVersion = "1.0"
	// DataSchema identifies the data payload schema of the chains that are
	// named by a project number.
	DataSchema = "urn:elitea:security-audit:v1"
	// DataSchemaV2 identifies the payload of the chains that are named by the
	// GUID of a project (ADR-0068, decision 10): data.project_guid takes the
	// place of data.tenant_project_id, and the partition key is the GUID.
	DataSchemaV2 = "urn:elitea:security-audit:v2"
	// DataContentType is the content type of the data payload.
	DataContentType = "application/json"

	maxStringBytes = 256
	maxListItems   = 32
	// sequenceDigits zero-pads the CloudEvents `sequence` extension, which
	// orders as a string.
	sequenceDigits = 20
)

// SecurityEvent is one governed security event. The caller fills the fields;
// the appender assigns the chain position and the hashes.
//
// Every field is a reference, an identifier, a digest or a bounded enum. Add
// no field that holds a credential value: TestSecurityEventHasNoSecretLikeFields
// refuses such names, and Validate refuses values shaped like a bearer token.
type SecurityEvent struct {
	// ID is the CloudEvents id, a UUID. The appender assigns a v7 UUID when
	// it is empty.
	ID string
	// Type is the CloudEvents type.
	Type EventType
	// Source is the CloudEvents source, "elitea-main/<instance>". The
	// appender fills its own when it is empty.
	Source string
	// Time is the event time. The appender uses its clock when it is zero.
	Time time.Time
	// TenantProjectID is the chain partition. 0 is the platform partition
	// (events with no tenant, for example a policy revision change).
	TenantProjectID int64
	// GUIDChain puts the event on the chain that is named by a GUID
	// (ADR-0068): the partition is ProjectGUID, and the nil GUID is the
	// platform. It is false on every event that the number-named chains hold:
	// those rows are from before the upgrade. Set it with InProject or OnPlatform.
	GUIDChain bool
	// ProjectGUID is the GUID of the project of a GUIDChain event; the nil GUID
	// is the platform.
	ProjectGUID uuid.UUID

	// Action is the governed operation ("credential.use", "grant.revoke").
	Action string
	// Effect is the decision result. Required for TypeDecision.
	Effect Effect
	// Reasons are stable reason codes, never free text from a provider.
	Reasons []string

	// PrincipalRef is the authenticated principal (AuthZEN subject).
	PrincipalRef string
	// ActorChain is the RFC 8693 actor chain, outermost first, as references.
	ActorChain []string
	// ActorFidelity is the normalised actor fidelity.
	ActorFidelity ActorFidelity
	// CallingApplicationID is the inbound client id (gate D8).
	CallingApplicationID string
	// AuthenticationRef is the auth, session or PAT identifier. It is the row
	// id, never the credential value.
	AuthenticationRef string
	// AgentBindingID is the AgentIdentityBinding reference.
	AgentBindingID string
	// AuthorityID names the external authority that was consulted.
	AuthorityID string
	// MandateRef and DelegationRef name the authority for the use.
	MandateRef    string
	DelegationRef string
	// GrantRef names the CredentialUseGrant (id or digest).
	GrantRef string
	// WorkloadID is the workload SPIFFE id.
	WorkloadID   string
	ExecutionID  string
	InvocationID string
	DecisionID   string
	ResourceType string
	ResourceID   string

	PolicyRevisionID   string
	AuthorizationEpoch int64
	RevocationEpoch    int64
	Arrangement        Arrangement
	// CorrelationID is the trace or request correlation id.
	CorrelationID string

	// ChainHead and ChainLength anchor another chain into this one: the hex
	// SHA-256 head and the number of links (TypeRunStepsAnchored). Empty and
	// 0 on every other event, and then absent from the canonical form, so
	// the events chained before these fields existed still verify.
	ChainHead   string
	ChainLength int64

	// ToolName, ToolkitName and ArgumentsDigest name the tool call an
	// approval event is about (TypeAgentApproval): the tool, its toolkit and
	// "sha256:<hex>" of its canonical arguments. Empty on every other event,
	// and then absent from the canonical form, so the events chained before
	// these fields existed still verify.
	ToolName        string
	ToolkitName     string
	ArgumentsDigest string

	// Access is the payload of TypeAdminAccessChanged (access_changed.go):
	// the change kind and the before and after sets. Nil on every other
	// event, and then absent from the canonical form, so the events chained
	// before this field existed still verify.
	Access *AccessChange

	// Elevation is the payload of TypeAdminElevation (elevation.go): one
	// step of a break-glass elevation. Nil on every other event, and then
	// absent from the canonical form.
	Elevation *ElevationChange
}

// PartitionKey is the chain partition of the event.
func (e SecurityEvent) PartitionKey() string {
	if e.GUIDChain {
		return e.ProjectGUID.String()
	}
	return PartitionKeyFor(e.TenantProjectID)
}

// Project is the project of the event as a typed id: the project of a GUID
// chain, and the zero value (no project) for the platform and for an event on a
// chain that is named by a number, whose project is a number that names no GUID.
func (e SecurityEvent) Project() objectids.ProjectID {
	if !e.GUIDChain {
		return objectids.ProjectID{}
	}
	return objectids.ProjectID(e.ProjectGUID)
}

// InProject returns the event on the chain of the project with this GUID.
func (e SecurityEvent) InProject(project uuid.UUID) SecurityEvent {
	e.TenantProjectID, e.GUIDChain, e.ProjectGUID = 0, true, project
	return e
}

// OnPlatform returns the event on the platform chain that follows the switch
// (the partition is the nil GUID), where a number 0 was written before.
func (e SecurityEvent) OnPlatform() SecurityEvent { return e.InProject(uuid.Nil) }

// successorChain is the event on the chain the closed partition of a number is
// closed to: the project's GUID, or the platform chain for partition 0. ok is
// false for an event already on a GUID chain, for a closure that names no chain
// (a deleted project is closed to the nil GUID) and for a key that is not a
// GUID.
func (e SecurityEvent) successorChain(partition, closedTo string) (SecurityEvent, bool) {
	if e.GUIDChain {
		return e, false
	}
	next, err := uuid.Parse(closedTo)
	if err != nil || next.String() != closedTo {
		return e, false
	}
	if next == uuid.Nil && partition != PartitionKeyFor(0) {
		return e, false
	}
	return e.InProject(next), true
}

// PlatformPartitionGUID is the partition key of the platform chain after the
// switch.
const PlatformPartitionGUID = "00000000-0000-0000-0000-000000000000"

// PartitionKeyFor is the chain partition of a tenant project id.
func PartitionKeyFor(tenantProjectID int64) string {
	return strconv.FormatInt(tenantProjectID, 10)
}

// ErrInvalidEvent refuses an event that does not match the contract. Its
// wrapped text names the field, never the value.
var ErrInvalidEvent = errors.New("security audit event is invalid")

var (
	reasonPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.:-]{0,127}$`)
	// jwtLike is three base64url segments starting with a JSON header.
	jwtLike = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.`)
	// patLike is a personal access token (issue 2960).
	patLike = regexp.MustCompile(`\belitea_pat_[0-9]+_[A-Za-z0-9_-]{43}`)
	// chainHeadPattern is a lower-case hex SHA-256.
	chainHeadPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// argumentsDigestPattern is "sha256:" and a lower-case hex SHA-256.
	argumentsDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Validate checks the event before it is chained. The appender calls it.
func (e SecurityEvent) Validate() error {
	if parsed, err := uuid.Parse(e.ID); err != nil || parsed.String() != e.ID {
		return fmt.Errorf("%w: id must be a lower-case hyphenated UUID", ErrInvalidEvent)
	}
	if !e.Type.Valid() {
		return fmt.Errorf("%w: unknown type", ErrInvalidEvent)
	}
	if e.Source == "" {
		return fmt.Errorf("%w: source is required", ErrInvalidEvent)
	}
	if e.Time.IsZero() {
		return fmt.Errorf("%w: time is required", ErrInvalidEvent)
	}
	if e.TenantProjectID < 0 {
		return fmt.Errorf("%w: tenant_project_id must not be negative", ErrInvalidEvent)
	}
	if e.GUIDChain {
		if e.TenantProjectID != 0 {
			return fmt.Errorf("%w: an event on a GUID chain has no tenant_project_id", ErrInvalidEvent)
		}
		// Any GUID is a project: an installation chooses the GUID of its first
		// project itself (ELITEA_AI_PROJECT_ID), and its version says nothing. The
		// nil GUID is the platform.
	} else if e.ProjectGUID != uuid.Nil {
		return fmt.Errorf("%w: project_guid needs a GUID chain", ErrInvalidEvent)
	}
	if e.Action == "" {
		return fmt.Errorf("%w: action is required", ErrInvalidEvent)
	}
	switch e.Effect {
	case EffectAllow, EffectDeny:
	case "":
		if e.Type == TypeDecision {
			return fmt.Errorf("%w: a decision requires an effect", ErrInvalidEvent)
		}
	default:
		return fmt.Errorf("%w: unknown effect", ErrInvalidEvent)
	}
	switch e.Arrangement {
	case "", ArrangementA, ArrangementB, ArrangementC:
	default:
		return fmt.Errorf("%w: unknown arrangement", ErrInvalidEvent)
	}
	switch e.ActorFidelity {
	case "", FidelityNativeAct, FidelityConfiguredAct, FidelityAZPOnly, FidelityAttributed, FidelityNone:
	default:
		return fmt.Errorf("%w: unknown actor fidelity", ErrInvalidEvent)
	}
	if e.ChainLength < 0 {
		return fmt.Errorf("%w: chain_length must not be negative", ErrInvalidEvent)
	}
	if e.ChainHead != "" && !chainHeadPattern.MatchString(e.ChainHead) {
		return fmt.Errorf("%w: chain_head must be a hex SHA-256", ErrInvalidEvent)
	}
	if e.ArgumentsDigest != "" && !argumentsDigestPattern.MatchString(e.ArgumentsDigest) {
		return fmt.Errorf("%w: arguments_digest must be sha256:<hex>", ErrInvalidEvent)
	}
	if e.AuthorizationEpoch < 0 || e.RevocationEpoch < 0 {
		return fmt.Errorf("%w: an epoch must not be negative", ErrInvalidEvent)
	}
	if len(e.Reasons) > maxListItems || len(e.ActorChain) > maxListItems {
		return fmt.Errorf("%w: a list exceeds %d items", ErrInvalidEvent, maxListItems)
	}
	for _, reason := range e.Reasons {
		if !reasonPattern.MatchString(reason) {
			return fmt.Errorf("%w: a reason is not a reason code", ErrInvalidEvent)
		}
	}
	for name, value := range e.stringFields() {
		if err := checkString(name, value); err != nil {
			return err
		}
	}
	for _, actor := range e.ActorChain {
		if actor == "" {
			return fmt.Errorf("%w: actor_chain has an empty item", ErrInvalidEvent)
		}
		if err := checkString("actor_chain", actor); err != nil {
			return err
		}
	}
	if err := e.Access.validate(e); err != nil {
		return err
	}
	return e.Elevation.validate(e)
}

func (e SecurityEvent) stringFields() map[string]string {
	return map[string]string{
		"source":                 e.Source,
		"action":                 e.Action,
		"principal_ref":          e.PrincipalRef,
		"calling_application_id": e.CallingApplicationID,
		"authentication_ref":     e.AuthenticationRef,
		"agent_binding_id":       e.AgentBindingID,
		"authority_id":           e.AuthorityID,
		"mandate_ref":            e.MandateRef,
		"delegation_ref":         e.DelegationRef,
		"grant_ref":              e.GrantRef,
		"workload_id":            e.WorkloadID,
		"execution_id":           e.ExecutionID,
		"invocation_id":          e.InvocationID,
		"decision_id":            e.DecisionID,
		"resource_type":          e.ResourceType,
		"resource_id":            e.ResourceID,
		"policy_revision_id":     e.PolicyRevisionID,
		"correlation_id":         e.CorrelationID,
		"chain_head":             e.ChainHead,
		"tool_name":              e.ToolName,
		"toolkit_name":           e.ToolkitName,
		"arguments_digest":       e.ArgumentsDigest,
	}
}

// AcceptsString reports whether Validate accepts value in a string field.
// A producer that copies a value it does not control into an event (a tool
// name, an interrupt id) uses it to digest or drop the value instead of
// failing the event. It is checkString itself, so the two cannot drift.
func AcceptsString(value string) bool {
	return checkString("value", value) == nil
}

// checkString bounds one value. It refuses control characters (jsonb cannot
// hold NUL), invalid UTF-8 (the encoder would rewrite it, so the chain would
// not verify) and values shaped like a bearer credential.
func checkString(name, value string) error {
	if len(value) > maxStringBytes {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrInvalidEvent, name, maxStringBytes)
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("%w: %s is not valid UTF-8", ErrInvalidEvent, name)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: %s has a control character", ErrInvalidEvent, name)
		}
	}
	if jwtLike.MatchString(value) || patLike.MatchString(value) || strings.HasPrefix(strings.ToLower(value), "bearer ") {
		return fmt.Errorf("%w: %s looks like a credential value; record a reference", ErrInvalidEvent, name)
	}
	return nil
}

// envelope is the CloudEvents 1.0 structured-mode JSON of one event. Its
// encoding is the canonical bytes the chain hashes, so its field order and
// tags are part of the chain contract: change them only with a new
// DataSchema.
type envelope struct {
	SpecVersion     string `json:"specversion"`
	ID              string `json:"id"`
	Source          string `json:"source"`
	Type            string `json:"type"`
	Subject         string `json:"subject,omitempty"`
	Time            string `json:"time"`
	DataContentType string `json:"datacontenttype"`
	DataSchema      string `json:"dataschema"`
	// partitionkey and sequence are the CloudEvents partitioning and
	// sequence extensions.
	PartitionKey    string    `json:"partitionkey"`
	Sequence        string    `json:"sequence"`
	OCSFClassUID    int       `json:"ocsfclassuid"`
	OCSFCategoryUID int       `json:"ocsfcategoryuid"`
	Data            eventData `json:"data"`
}

type eventData struct {
	// TenantProjectID is set on the chains named by a number (schema v1), as 0
	// for the platform, and nil on the chains named by a GUID. A pointer keeps
	// the 0 in the bytes of a v1 event, which the old hashes cover.
	TenantProjectID *int64 `json:"tenant_project_id,omitempty"`
	// ProjectGUID is set on the chains named by a GUID (schema v2): the project,
	// or the nil GUID for the platform. It follows the place of the number.
	ProjectGUID          string   `json:"project_guid,omitempty"`
	Action               string   `json:"action"`
	Effect               string   `json:"effect,omitempty"`
	Reasons              []string `json:"reasons"`
	PrincipalRef         string   `json:"principal_ref,omitempty"`
	ActorChain           []string `json:"actor_chain"`
	ActorFidelity        string   `json:"actor_fidelity,omitempty"`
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
	ResourceType         string   `json:"resource_type,omitempty"`
	ResourceID           string   `json:"resource_id,omitempty"`
	PolicyRevisionID     string   `json:"policy_revision_id,omitempty"`
	AuthorizationEpoch   int64    `json:"authorization_epoch"`
	RevocationEpoch      int64    `json:"revocation_epoch"`
	Arrangement          string   `json:"arrangement,omitempty"`
	CorrelationID        string   `json:"correlation_id,omitempty"`
	ChainHead            string   `json:"chain_head,omitempty"`
	ChainLength          int64    `json:"chain_length,omitempty"`
	ToolName             string   `json:"tool_name,omitempty"`
	ToolkitName          string   `json:"toolkit_name,omitempty"`
	ArgumentsDigest      string   `json:"arguments_digest,omitempty"`
	// Access is TypeAdminAccessChanged's payload; omitted on every other
	// type, so their canonical bytes are unchanged.
	Access *accessData `json:"access,omitempty"`
	// Elevation is TypeAdminElevation's payload; omitted on every other type.
	Elevation *elevationData `json:"elevation,omitempty"`
}

// FormatSequence renders a partition sequence as the CloudEvents `sequence`
// extension value.
func FormatSequence(partitionSeq int64) string {
	return fmt.Sprintf("%0*d", sequenceDigits, partitionSeq)
}

// Canonical returns the event's canonical CloudEvents JSON at chain position
// partitionSeq. It validates the event first.
func (e SecurityEvent) Canonical(partitionSeq int64) ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}
	if partitionSeq < 1 {
		return nil, fmt.Errorf("%w: partition sequence must be positive", ErrInvalidEvent)
	}
	class := ocsfClasses[e.Type]
	schema := DataSchema
	var tenant *int64
	projectGUID := ""
	if e.GUIDChain {
		schema, projectGUID = DataSchemaV2, e.ProjectGUID.String()
	} else {
		tenant = &e.TenantProjectID
	}
	subject := ""
	if e.ResourceType != "" && e.ResourceID != "" {
		subject = e.ResourceType + "/" + e.ResourceID
	}
	env := envelope{
		SpecVersion:     SpecVersion,
		ID:              e.ID,
		Source:          e.Source,
		Type:            string(e.Type),
		Subject:         subject,
		Time:            e.Time.UTC().Format(time.RFC3339Nano),
		DataContentType: DataContentType,
		DataSchema:      schema,
		PartitionKey:    e.PartitionKey(),
		Sequence:        FormatSequence(partitionSeq),
		OCSFClassUID:    class,
		OCSFCategoryUID: class / 1000,
		Data: eventData{
			TenantProjectID:      tenant,
			ProjectGUID:          projectGUID,
			Action:               e.Action,
			Effect:               string(e.Effect),
			Reasons:              nonNil(e.Reasons),
			PrincipalRef:         e.PrincipalRef,
			ActorChain:           nonNil(e.ActorChain),
			ActorFidelity:        string(e.ActorFidelity),
			CallingApplicationID: e.CallingApplicationID,
			AuthenticationRef:    e.AuthenticationRef,
			AgentBindingID:       e.AgentBindingID,
			AuthorityID:          e.AuthorityID,
			MandateRef:           e.MandateRef,
			DelegationRef:        e.DelegationRef,
			GrantRef:             e.GrantRef,
			WorkloadID:           e.WorkloadID,
			ExecutionID:          e.ExecutionID,
			InvocationID:         e.InvocationID,
			DecisionID:           e.DecisionID,
			ResourceType:         e.ResourceType,
			ResourceID:           e.ResourceID,
			PolicyRevisionID:     e.PolicyRevisionID,
			AuthorizationEpoch:   e.AuthorizationEpoch,
			RevocationEpoch:      e.RevocationEpoch,
			Arrangement:          string(e.Arrangement),
			CorrelationID:        e.CorrelationID,
			ChainHead:            e.ChainHead,
			ChainLength:          e.ChainLength,
			ToolName:             e.ToolName,
			ToolkitName:          e.ToolkitName,
			ArgumentsDigest:      e.ArgumentsDigest,
			Access:               e.Access.data(),
			Elevation:            e.Elevation.data(),
		},
	}
	return marshalEnvelope(env)
}

func marshalEnvelope(env envelope) ([]byte, error) {
	encoded, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("encode security audit event: %w", err)
	}
	return encoded, nil
}

// recanonicalize decodes a stored event (jsonb reorders keys and changes
// whitespace) and re-encodes it canonically. An unknown field, trailing data
// or a wrong type is an error: a tampered row must not decode into the same
// bytes by dropping what was added.
func recanonicalize(stored []byte) (envelope, []byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(stored))
	decoder.DisallowUnknownFields()
	var env envelope
	if err := decoder.Decode(&env); err != nil {
		return envelope{}, nil, errors.New("stored event does not decode as a security audit envelope")
	}
	if decoder.More() {
		return envelope{}, nil, errors.New("stored event has trailing data")
	}
	switch env.DataSchema {
	case DataSchema:
		if env.Data.TenantProjectID == nil || env.Data.ProjectGUID != "" {
			return envelope{}, nil, errors.New("stored event does not match its data schema")
		}
	case DataSchemaV2:
		if env.Data.TenantProjectID != nil || env.Data.ProjectGUID == "" {
			return envelope{}, nil, errors.New("stored event does not match its data schema")
		}
		// An event of the GUID chains names its person by GUID only. The number
		// is the form of the events written before 9.0 (schema v1).
		if env.Data.Elevation != nil && env.Data.Elevation.UserID.number != 0 {
			return envelope{}, nil, errors.New("stored event does not match its data schema")
		}
	default:
		return envelope{}, nil, errors.New("stored event has an unknown data schema")
	}
	env.Data.Reasons = nonNil(env.Data.Reasons)
	env.Data.ActorChain = nonNil(env.Data.ActorChain)
	if env.Data.Access != nil {
		env.Data.Access.Before = nonNil(env.Data.Access.Before)
		env.Data.Access.After = nonNil(env.Data.Access.After)
	}
	canonical, err := marshalEnvelope(env)
	if err != nil {
		return envelope{}, nil, err
	}
	return env, canonical, nil
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
