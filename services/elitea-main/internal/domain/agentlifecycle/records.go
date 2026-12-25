package agentlifecycle

import (
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"
)

// Registry is one agent's registry record (decision 1).
type Registry struct {
	ProjectID          objectids.ProjectID
	ApplicationID      objectids.ApplicationID
	ApplicationName    string
	BusinessOwnerID    objectids.UserID
	TechnicalOwnerID   objectids.UserID
	Tier               Tier
	IntendedUse        string
	OutOfScopeUse      string
	DataClasses        []string
	State              CertificationState
	CertifiedReleaseID objectids.ReleaseID
	CertifiedAt        *time.Time
	RecertifyBy        *time.Time
	// StateReason says why the state last moved (a due reason, a lapse).
	StateReason    string
	StateChangedAt time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
	// SuspensionID is the active agent suspension (ADR-0041), the zero id when none.
	SuspensionID objectids.ObjectID
	// CircuitBreaker is the agent's circuit breaker override (ADR-0041
	// decision 2), a JSON object; {} for none. Package breaker parses and
	// judges it.
	CircuitBreaker []byte
}

// IsOwner reports whether userID is the business or technical owner.
func (r Registry) IsOwner(userID objectids.UserID) bool {
	return userID.Valid() && (userID == r.BusinessOwnerID || userID == r.TechnicalOwnerID)
}

// RegistryUpdate is a registry edit; a nil field is unchanged. A zero
// owner id clears the owner.
type RegistryUpdate struct {
	BusinessOwnerID  *objectids.UserID
	TechnicalOwnerID *objectids.UserID
	Tier             *Tier
	IntendedUse      *string
	OutOfScopeUse    *string
	DataClasses      *[]string
	// CircuitBreaker replaces the circuit breaker override (a JSON object,
	// {} to clear it). It must not loosen the tier default.
	CircuitBreaker []byte
}

// RegistryFilter narrows the cross-project registry listing.
type RegistryFilter struct {
	Tier      Tier
	State     CertificationState
	OwnerID   objectids.UserID
	ProjectID objectids.ProjectID
	Limit     int
	Offset    int
}

// ChangeRequest is one change request (decision 3).
type ChangeRequest struct {
	ID                          objectids.ObjectID
	ProjectID                   objectids.ProjectID
	ApplicationID               objectids.ApplicationID
	Kind                        ChangeKind
	State                       ChangeState
	Tier                        Tier
	CandidateVersionID          objectids.ApplicationVersionID
	CandidateRevisionID         objectids.ObjectID
	VersionName                 string
	Category                    string
	Summary                     string
	ProposedBy                  objectids.UserID
	SelfApproved                bool
	RequiredApprovals           int
	RequiredGovernanceApprovals int
	GateID                      objectids.ObjectID
	OverrideReason              string
	OverriddenBy                objectids.UserID
	OverriddenAt                *time.Time
	CurrentReleaseID            objectids.ReleaseID
	ReleaseID                   objectids.ReleaseID
	DecidedBy                   objectids.UserID
	DecidedAt                   *time.Time
	DecisionReason              string
	CreatedAt                   time.Time
	SubmittedAt                 *time.Time
	PublishedAt                 *time.Time
	Approvals                   []RecordedApproval
}

// RecordedApproval is a stored approval.
type RecordedApproval struct {
	ApproverID objectids.UserID
	Governance bool
	Note       string
	CreatedAt  time.Time
}

// NewChangeRequest is a draft to create.
type NewChangeRequest struct {
	ProjectID          objectids.ProjectID
	ApplicationID      objectids.ApplicationID
	Kind               ChangeKind
	CandidateVersionID objectids.ApplicationVersionID
	VersionName        string
	Category           string
	Summary            string
	ProposedBy         objectids.UserID
}

// DirectPublish is a publish made without a change request, by a tier that
// needs no approval. Its change request is recorded self-approved.
type DirectPublish struct {
	ProjectID          objectids.ProjectID
	ApplicationID      objectids.ApplicationID
	SourceVersionID    objectids.ApplicationVersionID
	PublishedVersionID objectids.ApplicationVersionID
	ReleaseID          objectids.ReleaseID
	VersionName        string
	Category           string
	ActorID            objectids.UserID
}

// PublishCandidate is a change request's candidate, as the publish path
// takes it.
type PublishCandidate struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	VersionName   string
	Category      string
	// PublisherID is the proposer: the published row and the release name
	// them, and the approvals name the approvers.
	PublisherID objectids.UserID
	// ReleaseNotes is the request's summary: the Marketplace listing shows it
	// as the release notes of the published version.
	ReleaseNotes string
}

// PublishedCandidate is what the publish of a candidate wrote.
type PublishedCandidate struct {
	ApplicationID      objectids.ApplicationID
	PublishedVersionID objectids.ApplicationVersionID
	SourceVersionID    objectids.ApplicationVersionID
	ReleaseID          objectids.ReleaseID
	VersionName        string
}

// Attestation is one recorded external review (decision 6).
type Attestation struct {
	ID             objectids.ObjectID
	ProjectID      objectids.ProjectID
	Kind           AttestationKind
	CustomKind     string
	SubjectType    SubjectType
	SubjectID      string
	Attester       string
	AttesterUserID objectids.UserID
	ValidUntil     *time.Time
	EvidenceURL    string
	Note           string
	RecordedBy     objectids.UserID
	CreatedAt      time.Time
	RevokedAt      *time.Time
	RevokedBy      objectids.UserID
	RevokeReason   string
}

// Valid reports whether the attestation counts at now: not revoked and not
// expired.
func (a Attestation) Valid(now time.Time) bool {
	return a.RevokedAt == nil && (a.ValidUntil == nil || a.ValidUntil.After(now))
}

// NewMarketplaceChange is the record of a hire in the registry and, when the
// hire needs a person, its change request (ADR-0051 decision 3).
type NewMarketplaceChange struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	// Tier is the tier of the listing: the agent's registry row takes it.
	Tier       Tier
	ProposedBy objectids.UserID
	// NeedsChange asks for a change request of kind Kind. A hire of a low-tier
	// agent with no write tool needs none, and only the registry row is set.
	NeedsChange bool
	Kind        ChangeKind
	Summary     string
	ListingID   objectids.ListingID
	// VersionID is the version of the listing: an agent version, a skill
	// version or a team version, so it is an ObjectID.
	VersionID objectids.ObjectID
	Digest    [32]byte
	// SelfApprove records the request as approved by its proposer, for a
	// personal project under the platform policy
	// marketplace_personal_self_approve. The audit event names the policy.
	SelfApprove bool
	// ApprovalReason replaces that policy in the audit event of a request
	// recorded as approved: an upgrade of a low-tier agent is one click and
	// names the rule (direct_low_tier), and an automatic upgrade names its
	// policy (marketplace_auto_upgrade).
	ApprovalReason string
	// Payload is what the approved request applies and its other columns
	// cannot hold: the bindings of an upgrade, the draft of an upstream merge.
	Payload json.RawMessage
}

// NewDelegationChange is the change request that approves one delegation grant
// under the governed profile (ADR-0044 amendment 1). It is recorded in the
// transaction that proposes the grant.
type NewDelegationChange struct {
	ProjectID objectids.ProjectID
	// ApplicationID is the CALLER of the edge: the agent whose editors approve.
	ApplicationID objectids.ApplicationID
	GrantID       objectids.ObjectID
	ProposedBy    objectids.UserID
	Summary       string
}

// DelegationApply is one approved delegation change request, handed to the
// component that owns the grant table, which approves the grant in the same
// transaction. Approvers are every person who approved the request, the final
// one included: the grant lists only what ALL of them hold access to.
type DelegationApply struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	GrantID       objectids.ObjectID
	ProposerID    objectids.UserID
	ApproverIDs   []objectids.UserID
	// FinalApproverID is the approval that completed the request.
	FinalApproverID objectids.UserID
}

// MarketplaceApply is one approved Marketplace change, read back by the final
// approval (or by the upgrade that is recorded already approved) and handed to
// the component that owns the tenant schema, which applies it in the same
// transaction.
type MarketplaceApply struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	Kind          ChangeKind
	ListingID     objectids.ListingID
	VersionID     objectids.ObjectID
	Digest        [32]byte
	Payload       json.RawMessage
	// ActorID is the person who approved, or proposed a direct change.
	ActorID objectids.UserID
	// ProposerID asked for the change and ApproverIDs approved it, for the
	// delegation grants of the agent's internal edges (ADR-0044 amendment 1,
	// A1.2 rule 3): the request approves them, so every approver must hold what
	// they list. Both are empty for a change that records no request, and then
	// ActorID is both.
	ProposerID  objectids.UserID
	ApproverIDs []objectids.UserID
	// Tier is the tier the request was recorded at.
	Tier Tier
}
