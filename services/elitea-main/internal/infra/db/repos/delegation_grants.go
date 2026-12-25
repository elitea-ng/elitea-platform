package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// DelegationGrants stores the delegation grants of a project (tenant 0252,
// ADR-0044 amendment 1). Every state change is one transaction with its
// security audit event (event type securityaudit.TypeAgentLifecycle, actions
// dg.Action*): a change without its evidence does not happen.
//
// The store applies the domain rules (maker-checker, the approver's access,
// the state machine). The unique active edge and the maker-checker CHECK in
// the table are the second line: a code path that forgets a rule is refused
// by the database.
type DelegationGrants struct {
	pool    *pgxpool.Pool
	audit   securityaudit.Appender
	now     func() time.Time
	changes DelegationChangeRecorder
	access  DelegationAccessResolver
	// callees and governed serve the attach path (delegation_attach.go).
	callees interface {
		Snapshot(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (dg.Callee, error)
	}
	governed func(context.Context) bool
}

// DelegationChangeRecorder records the ADR-0040 change request of a governed
// grant in the proposing transaction (AgentLifecycle satisfies it).
type DelegationChangeRecorder interface {
	RecordDelegationChangeTx(ctx context.Context, tx pgx.Tx, change agentlifecycle.NewDelegationChange) (agentlifecycle.ChangeRequest, error)
	// WithdrawDelegationChangeTx closes the open change request of a grant that
	// was revoked outside the request (a detach, a direct revoke).
	WithdrawDelegationChangeTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, grantID objectids.ObjectID, actorID objectids.UserID) error
}

// DelegationAccessResolver answers what a person holds access to in a project:
// the toolkits they may use and the credential references they hold. A grant
// approved by a change request lists only what every approver holds.
type DelegationAccessResolver interface {
	AccessFor(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) (dg.Access, error)
}

// DelegationGrantsOption configures the store.
type DelegationGrantsOption func(*DelegationGrants)

// WithDelegationChanges composes the change request recorder. Without it a
// governed grant cannot be proposed.
func WithDelegationChanges(recorder DelegationChangeRecorder) DelegationGrantsOption {
	return func(s *DelegationGrants) { s.changes = recorder }
}

// WithDelegationAccess composes the approver access resolver. Without it a
// grant approved by a change request cannot be applied.
func WithDelegationAccess(resolver DelegationAccessResolver) DelegationGrantsOption {
	return func(s *DelegationGrants) { s.access = resolver }
}

// NewDelegationGrants builds the store. audit is required.
func NewDelegationGrants(pool *pgxpool.Pool, audit securityaudit.Appender, options ...DelegationGrantsOption) (*DelegationGrants, error) {
	if pool == nil {
		return nil, errors.New("delegation grants: a pool is required")
	}
	if audit == nil {
		return nil, errors.New("delegation grants: the security audit appender is required")
	}
	s := &DelegationGrants{pool: pool, audit: audit, now: time.Now}
	for _, option := range options {
		option(s)
	}
	return s, nil
}

// NewDelegationGrantReader builds the store for reads only: the run path reads
// the grants a command carries and never writes one, so it needs no audit
// appender. Every write method of the store needs the full constructor.
func NewDelegationGrantReader(pool *pgxpool.Pool) *DelegationGrants {
	return &DelegationGrants{pool: pool, now: time.Now}
}

// ProposeInput is a new grant for an edge: what the callee holds now.
type ProposeInput struct {
	ProjectID       objectids.ProjectID
	Edge            dg.Edge
	CalleeVersionID objectids.ApplicationVersionID
	Requested       dg.GrantSet
	Origin          dg.Origin
	// Legacy marks a grant the S6 migration writes for an existing composition.
	Legacy bool
	// Governed sets the maker-checker flag: the approver must differ from
	// ProposedBy, in code and in the table's CHECK.
	Governed bool
	// SecondApproverRequired stamps the grant: a person other than the
	// proposer must approve it. ProposeTx sets it from the platform setting
	// (ADR-0039 Amendment 2, A2.9) and a re-approval carries it forward; a
	// caller may also ask for it.
	SecondApproverRequired bool
	// ProposedBy is the proposer; nil only for a migration.
	ProposedBy *objectids.UserID
	// NoChangeRequest records a governed grant WITHOUT its own change request:
	// a Marketplace hire, upgrade or merge approves its edges in the request that
	// carries them (ADR-0051, ADR-0044 amendment 1 A1.2 rule 3).
	NoChangeRequest bool
}

func (in ProposeInput) validate() error {
	switch {
	case !in.ProjectID.Valid(), !in.Edge.CallerEntityID.Valid(), !in.Edge.CalleeEntityID.Valid(), !in.CalleeVersionID.Valid():
		return fmt.Errorf("%w: ids must be positive", dg.ErrInvalid)
	case in.Edge.CallerEntityID == in.Edge.CalleeEntityID:
		return fmt.Errorf("%w: an agent cannot delegate to itself", dg.ErrInvalid)
	case !in.Edge.Kind.Valid():
		return fmt.Errorf("%w: unknown edge kind %q", dg.ErrInvalid, in.Edge.Kind)
	case !in.Origin.Valid():
		return fmt.Errorf("%w: unknown origin %q", dg.ErrInvalid, in.Origin)
	case in.ProposedBy == nil && in.Origin != dg.OriginMigration:
		return fmt.Errorf("%w: a proposer is required", dg.ErrInvalid)
	case in.Governed && in.ProposedBy == nil:
		return fmt.Errorf("%w: a governed grant needs a proposer", dg.ErrInvalid)
	}
	if err := in.Requested.Validate(); err != nil {
		return fmt.Errorf("%w: %v", dg.ErrInvalid, err)
	}
	return nil
}

// lockEdge serialises the writers of one edge for the transaction. FOR UPDATE
// on the edge's row locks nothing when the edge has no row yet, so two
// concurrent proposals would both miss and one would fail on the unique
// index; the advisory lock makes the second wait and then find the first.
func lockEdge(ctx context.Context, tx pgx.Tx, schema string, edge dg.Edge) error {
	key := fmt.Sprintf("%s/%s/%s/%s", schema, edge.CallerEntityID, edge.CalleeEntityID, edge.Kind)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return fmt.Errorf("delegation grants: lock the edge: %w", err)
	}
	return nil
}

// Propose records a pending grant for the edge. An edge that already has an
// active grant refuses with dg.ErrActiveEdgeExists, except when that grant
// records the same requested digest and is still pending: the attach path
// retries, and the existing grant is returned unchanged.
func (s *DelegationGrants) Propose(ctx context.Context, in ProposeInput) (dg.Grant, error) {
	var out dg.Grant
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		grant, err := s.ProposeTx(ctx, tx, in)
		out = grant
		return err
	})
	return out, err
}

// ProposeGrant is Propose with the proposal spelled out, for the application
// service (which holds no repos types).
func (s *DelegationGrants) ProposeGrant(ctx context.Context, projectID objectids.ProjectID, edge dg.Edge, calleeVersionID objectids.ApplicationVersionID, requested dg.GrantSet, origin dg.Origin, governed bool, proposedBy objectids.UserID) (dg.Grant, error) {
	return s.Propose(ctx, ProposeInput{
		ProjectID: projectID, Edge: edge, CalleeVersionID: calleeVersionID, Requested: requested,
		Origin: origin, Governed: governed, ProposedBy: &proposedBy,
	})
}

// ProposeTx is Propose in the caller's transaction: the attach path proposes
// the grant in the transaction that writes the attachment, so a composition
// either has its grant or does not exist. A governed grant also records its
// change request (kind delegation) in the same transaction.
func (s *DelegationGrants) ProposeTx(ctx context.Context, tx pgx.Tx, in ProposeInput) (dg.Grant, error) {
	if err := in.validate(); err != nil {
		return dg.Grant{}, err
	}
	schema, err := tenantSchema(in.ProjectID.String())
	if err != nil {
		return dg.Grant{}, err
	}
	if err := lockEdge(ctx, tx, schema, in.Edge); err != nil {
		return dg.Grant{}, err
	}
	if !in.Governed && !in.SecondApproverRequired {
		required, err := s.secondApproverRequiredTx(ctx, tx, in.ProjectID)
		if err != nil {
			return dg.Grant{}, err
		}
		in.SecondApproverRequired = required
	}
	existing, found, err := activeForEdge(ctx, tx, schema, in.Edge, true)
	if err != nil {
		return dg.Grant{}, err
	}
	if found {
		if existing.State == dg.StatePending && existing.RequestedDigest == in.Requested.Digest() &&
			existing.Governed == in.Governed && sameUser(existing.ProposedBy, in.ProposedBy) {
			return existing, nil
		}
		return dg.Grant{}, dg.ErrActiveEdgeExists
	}
	grant, err := s.insert(ctx, tx, schema, in, dg.StatePending, in.Requested, nil, nil)
	if err != nil {
		return dg.Grant{}, err
	}
	if err := s.append(ctx, tx, grantEvent(grant, dg.ActionProposed, proposerOf(grant))); err != nil {
		return dg.Grant{}, err
	}
	if grant.Governed && !in.NoChangeRequest {
		if s.changes == nil {
			return dg.Grant{}, errors.New("delegation grants: no change request recorder is composed for a governed grant")
		}
		if _, err := s.changes.RecordDelegationChangeTx(ctx, tx, agentlifecycle.NewDelegationChange{
			ProjectID: grant.ProjectID, ApplicationID: grant.Edge.CallerEntityID, GrantID: grant.ID,
			ProposedBy: proposerOf(grant),
			Summary:    fmt.Sprintf("Delegate from agent %s to %s (%s)", grant.Edge.CallerEntityID, grant.Edge.CalleeEntityID, grant.Edge.Kind),
		}); err != nil {
			return dg.Grant{}, err
		}
	}
	return grant, nil
}

// Approve approves a pending grant. choose lists the items the approver
// keeps (nil keeps all), and access is what the approver holds: the grant
// lists only the chosen items the approver holds access to, the rest is
// recorded as omitted. A governed grant refuses its own proposer.
func (s *DelegationGrants) Approve(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, approver objectids.UserID, choose []dg.Item, access dg.Access) (dg.Grant, error) {
	if !approver.Valid() || access == nil {
		return dg.Grant{}, fmt.Errorf("%w: an approver and their access are required", dg.ErrInvalid)
	}
	var out dg.Grant
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		grant, err := s.approveTx(ctx, tx, projectID, id, approver, choose, access)
		out = grant
		return err
	})
	return out, err
}

func (s *DelegationGrants) approveTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, id objectids.ObjectID, approver objectids.UserID, choose []dg.Item, access dg.Access) (dg.Grant, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return dg.Grant{}, err
	}
	grant, err := lockGrant(ctx, tx, schema, projectID, id)
	if err != nil {
		return dg.Grant{}, err
	}
	if !dg.CanTransition(grant.State, dg.StateApproved) || grant.State != dg.StatePending {
		return dg.Grant{}, dg.ErrWrongState
	}
	if err := dg.CheckApprover(grant.Governed, grant.ProposedBy, approver); err != nil {
		return dg.Grant{}, err
	}
	secondRequired, err := s.checkSecondApprover(ctx, tx, schema, grant.Governed, grant.SecondApproverRequired, grant.ProjectID, grant.Edge.CallerEntityID, grant.ProposedBy, approver)
	if err != nil {
		return dg.Grant{}, err
	}
	approved, omitted, err := dg.Approvable(grant.RequestedSet, choose, access)
	if err != nil {
		return dg.Grant{}, err
	}
	omittedJSON, err := json.Marshal(nonNilItems(omitted))
	if err != nil {
		return dg.Grant{}, err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.delegation_grants
SET state = 'approved', grant_set = $2, digest = $3, omitted = $4, approved_by = $5, approved_at = $6,
    second_approver_required = second_approver_required OR $7, updated_at = clock_timestamp()
WHERE id = $1`, schema), id, []byte(approved.Canonical()), approved.Digest(), omittedJSON, approver, s.now().UTC(), secondRequired); err != nil {
		return dg.Grant{}, mapDelegationGrantError(err)
	}
	grant, err = readGrant(ctx, tx, schema, id)
	if err != nil {
		return dg.Grant{}, err
	}
	return grant, s.append(ctx, tx, grantEvent(grant, dg.ActionApproved, approver, partialReason(omitted)...))
}

// ReapproveInput replaces an approved or stale grant with a new one for the
// callee's current set (A1.2 rule 3: re-approval keeps the old grant as
// superseded).
type ReapproveInput struct {
	ProjectID       objectids.ProjectID
	GrantID         objectids.ObjectID
	CalleeVersionID objectids.ApplicationVersionID
	// Requested is what the callee holds now.
	Requested dg.GrantSet
	Choose    []dg.Item
	Access    dg.Access
	Origin    dg.Origin
	Governed  bool
	// SecondApproverRequired carries the requirement of the grant being
	// replaced; reapproveTx also reads it from that grant.
	SecondApproverRequired bool
	// ProposedBy asked for the re-approval, ApprovedBy gave it.
	ProposedBy *objectids.UserID
	ApprovedBy objectids.UserID
}

// Reapprove supersedes the grant and records a new approved grant for the same
// edge in one transaction.
func (s *DelegationGrants) Reapprove(ctx context.Context, in ReapproveInput) (dg.Grant, error) {
	switch {
	case !in.ApprovedBy.Valid() || in.Access == nil:
		return dg.Grant{}, fmt.Errorf("%w: an approver and their access are required", dg.ErrInvalid)
	case !in.CalleeVersionID.Valid() || !in.Origin.Valid():
		return dg.Grant{}, fmt.Errorf("%w: a callee version and an origin are required", dg.ErrInvalid)
	}
	if err := in.Requested.Validate(); err != nil {
		return dg.Grant{}, fmt.Errorf("%w: %v", dg.ErrInvalid, err)
	}
	schema, err := tenantSchema(in.ProjectID.String())
	if err != nil {
		return dg.Grant{}, err
	}
	var out dg.Grant
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		grant, err := s.reapproveTx(ctx, tx, schema, in)
		out = grant
		return err
	})
	return out, err
}

// reapproveTx is Reapprove in the caller's transaction: the final approval of a
// governed re-approval's change request runs it in its own.
func (s *DelegationGrants) reapproveTx(ctx context.Context, tx pgx.Tx, schema string, in ReapproveInput) (dg.Grant, error) {
	var out dg.Grant
	err := func() error {
		old, err := lockGrant(ctx, tx, schema, in.ProjectID, in.GrantID)
		if err != nil {
			return err
		}
		if old.State != dg.StateApproved && old.State != dg.StateStale {
			return dg.ErrWrongState
		}
		// A governed edge stays governed: the caller cannot drop the flag
		// to approve its own re-grant.
		in.Governed = in.Governed || old.Governed
		if in.Governed && in.ProposedBy == nil {
			return fmt.Errorf("%w: a governed re-approval needs a proposer", dg.ErrInvalid)
		}
		if err := dg.CheckApprover(in.Governed, in.ProposedBy, in.ApprovedBy); err != nil {
			return err
		}
		// A grant that needed a second approver keeps needing one: the caller
		// cannot drop the requirement by re-approving its own grant.
		secondRequired, err := s.checkSecondApprover(ctx, tx, schema, in.Governed,
			in.SecondApproverRequired || old.SecondApproverRequired, in.ProjectID, old.Edge.CallerEntityID, in.ProposedBy, in.ApprovedBy)
		if err != nil {
			return err
		}
		in.SecondApproverRequired = secondRequired
		approved, omitted, err := dg.Approvable(in.Requested, in.Choose, in.Access)
		if err != nil {
			return err
		}
		// Free the edge's active slot first, naming the row itself as its
		// successor until the new row exists (superseded_by must be set for
		// a superseded row).
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.delegation_grants SET state = 'superseded', superseded_by = id, updated_at = clock_timestamp() WHERE id = $1`, schema), old.ID); err != nil {
			return mapDelegationGrantError(err)
		}
		at := s.now().UTC()
		grant, err := s.insert(ctx, tx, schema, ProposeInput{
			ProjectID: in.ProjectID, Edge: old.Edge, CalleeVersionID: in.CalleeVersionID, Requested: in.Requested,
			Origin: in.Origin, Legacy: false, Governed: in.Governed, SecondApproverRequired: in.SecondApproverRequired, ProposedBy: in.ProposedBy,
		}, dg.StateApproved, approved, &in.ApprovedBy, &at)
		if err != nil {
			return err
		}
		omittedJSON, err := json.Marshal(nonNilItems(omitted))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.delegation_grants SET omitted = $2 WHERE id = $1`, schema), grant.ID, omittedJSON); err != nil {
			return mapDelegationGrantError(err)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.delegation_grants SET superseded_by = $2 WHERE id = $1`, schema), old.ID, grant.ID); err != nil {
			return mapDelegationGrantError(err)
		}
		if grant, err = readGrant(ctx, tx, schema, grant.ID); err != nil {
			return err
		}
		out = grant
		old.SupersededBy = &grant.ID
		if err := s.append(ctx, tx, grantEvent(old, dg.ActionSuperseded, in.ApprovedBy)); err != nil {
			return err
		}
		return s.append(ctx, tx, grantEvent(grant, dg.ActionApproved, in.ApprovedBy, partialReason(omitted)...))
	}()
	return out, err
}

// Revoke ends an active grant: a detach, a rejection or a withdrawal. A grant
// already revoked or superseded refuses with dg.ErrWrongState.
func (s *DelegationGrants) Revoke(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, actor objectids.UserID) (dg.Grant, error) {
	var out dg.Grant
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		grant, err := s.RevokeTx(ctx, tx, projectID, id, actor)
		out = grant
		return err
	})
	return out, err
}

// RevokeTx is Revoke in the caller's transaction (a detach revokes the grant
// in the transaction that removes the attachment).
func (s *DelegationGrants) RevokeTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, id objectids.ObjectID, actor objectids.UserID) (dg.Grant, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return dg.Grant{}, err
	}
	grant, err := lockGrant(ctx, tx, schema, projectID, id)
	if err != nil {
		return dg.Grant{}, err
	}
	if !grant.State.Active() {
		return dg.Grant{}, dg.ErrWrongState
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.delegation_grants SET state = 'revoked', revoked_by = $2, revoked_at = $3, updated_at = clock_timestamp() WHERE id = $1`, schema), id, actor, s.now().UTC()); err != nil {
		return dg.Grant{}, mapDelegationGrantError(err)
	}
	if grant, err = readGrant(ctx, tx, schema, id); err != nil {
		return dg.Grant{}, err
	}
	if grant.Governed && s.changes != nil {
		if err := s.changes.WithdrawDelegationChangeTx(ctx, tx, projectID, id, actor); err != nil {
			return dg.Grant{}, err
		}
	}
	return grant, s.append(ctx, tx, grantEvent(grant, dg.ActionRevoked, actor))
}

// RevokeEdgeTx revokes the active grant of an edge in the caller's
// transaction, if there is one, and reports whether it did.
func (s *DelegationGrants) RevokeEdgeTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, edge dg.Edge, actor objectids.UserID) (bool, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return false, err
	}
	if err := lockEdge(ctx, tx, schema, edge); err != nil {
		return false, err
	}
	grant, found, err := activeForEdge(ctx, tx, schema, edge, false)
	if err != nil || !found {
		return false, err
	}
	if _, err := s.RevokeTx(ctx, tx, projectID, grant.ID, actor); err != nil {
		return false, err
	}
	return true, nil
}

// ApplyDelegationTx approves, in the final approval's transaction, the grant
// of a delegation change request. The grant lists only what EVERY approver
// holds access to: an approver who lacks a toolkit or credential leaves it out
// (A1.2 rule 2), and the callee runs without it.
func (s *DelegationGrants) ApplyDelegationTx(ctx context.Context, tx pgx.Tx, apply agentlifecycle.DelegationApply) error {
	if s.access == nil {
		return errors.New("delegation grants: no approver access resolver is composed")
	}
	holders := make([]dg.Access, 0, len(apply.ApproverIDs))
	for _, approver := range apply.ApproverIDs {
		access, err := s.access.AccessFor(ctx, apply.ProjectID, approver)
		if err != nil {
			return fmt.Errorf("delegation grants: resolve the access of approver %s: %w", approver, err)
		}
		holders = append(holders, access)
	}
	schema, err := tenantSchema(apply.ProjectID.String())
	if err != nil {
		return err
	}
	grant, err := lockGrant(ctx, tx, schema, apply.ProjectID, apply.GrantID)
	if err != nil {
		return err
	}
	if grant.State == dg.StateApproved {
		// The callee came back within the grant while the re-approval request was
		// open (a drift restore): the grant already covers it.
		return nil
	}
	if grant.State == dg.StateStale {
		// The change request re-approves a stale grant: the callee's set as the
		// drift recorded it replaces the old grant, which stays as superseded.
		return s.reapproveStaleTx(ctx, tx, schema, grant, apply.ProposerID, apply.FinalApproverID, allHold(holders))
	}
	_, err = s.approveTx(ctx, tx, apply.ProjectID, apply.GrantID, apply.FinalApproverID, nil, allHold(holders))
	return err
}

// reapproveStaleTx re-approves a stale grant against what its callee holds now:
// the callee version the drift recorded, read again, so an approval made days
// after the drift lists what the callee holds when it is made.
func (s *DelegationGrants) reapproveStaleTx(ctx context.Context, tx pgx.Tx, schema string, grant dg.Grant, proposer, approver objectids.UserID, access dg.Access) error {
	if s.callees == nil || grant.Drift == nil {
		return dg.ErrWrongState
	}
	callee, err := s.callees.Snapshot(ctx, grant.ProjectID, grant.Edge.CalleeEntityID, grant.Drift.CalleeVersionID)
	if err != nil {
		return err
	}
	var proposedBy *objectids.UserID
	if proposer.Valid() {
		proposedBy = &proposer
	}
	_, err = s.reapproveTx(ctx, tx, schema, ReapproveInput{
		ProjectID: grant.ProjectID, GrantID: grant.ID, CalleeVersionID: grant.Drift.CalleeVersionID, Requested: callee.Set,
		Access: access, Origin: grant.Origin, Governed: grant.Governed, ProposedBy: proposedBy, ApprovedBy: approver,
	})
	return err
}

// ReapproveStale re-approves a stale grant of an ungoverned edge against what
// its callee holds now (the approve of a stale grant). The approver's access
// limits what the new grant lists, as it does for a first approval.
func (s *DelegationGrants) ReapproveStale(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, approver objectids.UserID, choose []dg.Item, access dg.Access) (dg.Grant, error) {
	if !approver.Valid() || access == nil {
		return dg.Grant{}, fmt.Errorf("%w: an approver and their access are required", dg.ErrInvalid)
	}
	if s.callees == nil {
		return dg.Grant{}, errors.New("delegation grants: no callee reader is composed")
	}
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return dg.Grant{}, err
	}
	var out dg.Grant
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		grant, err := lockGrant(ctx, tx, schema, projectID, id)
		if err != nil {
			return err
		}
		if grant.State != dg.StateStale || grant.Drift == nil {
			return dg.ErrWrongState
		}
		callee, err := s.callees.Snapshot(ctx, projectID, grant.Edge.CalleeEntityID, grant.Drift.CalleeVersionID)
		if err != nil {
			return err
		}
		out, err = s.reapproveTx(ctx, tx, schema, ReapproveInput{
			ProjectID: projectID, GrantID: id, CalleeVersionID: grant.Drift.CalleeVersionID, Requested: callee.Set,
			Choose: choose, Access: access, Origin: grant.Origin, Governed: false, ProposedBy: grant.ProposedBy, ApprovedBy: approver,
		})
		return err
	})
	return out, err
}

// RequestReapproval records the change request that re-approves a stale
// governed grant, and answers whether it recorded a new one. A request that is
// already open is left as it is.
func (s *DelegationGrants) RequestReapproval(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, proposer objectids.UserID) (bool, error) {
	if s.changes == nil {
		return false, errors.New("delegation grants: no change request recorder is composed")
	}
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return false, err
	}
	created := false
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		grant, err := lockGrant(ctx, tx, schema, projectID, id)
		if err != nil {
			return err
		}
		if grant.State != dg.StateStale {
			return dg.ErrWrongState
		}
		var open int
		if err := tx.QueryRow(ctx, `
SELECT count(*) FROM elitea_lifecycle.change_requests
WHERE tenant_project_id = $1 AND kind = 'delegation' AND delegation_grant_id = $2 AND state IN ('draft', 'submitted')`, projectID, id).Scan(&open); err != nil {
			return fmt.Errorf("delegation grants: read the open change requests: %w", err)
		}
		if open > 0 {
			return nil
		}
		if _, err := s.changes.RecordDelegationChangeTx(ctx, tx, agentlifecycle.NewDelegationChange{
			ProjectID: projectID, ApplicationID: grant.Edge.CallerEntityID, GrantID: grant.ID, ProposedBy: proposer,
			Summary: fmt.Sprintf("Re-approve the delegation from agent %s to %s (%s)", grant.Edge.CallerEntityID, grant.Edge.CalleeEntityID, grant.Edge.Kind),
		}); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}

// RevokeDelegationTx revokes the grant of a rejected or withdrawn change
// request.
func (s *DelegationGrants) RevokeDelegationTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, grantID objectids.ObjectID, actorID objectids.UserID) error {
	_, err := s.RevokeTx(ctx, tx, projectID, grantID, actorID)
	return err
}

// allHold is the access every one of holders has: an item is held only when
// each of them holds it.
type allHold []dg.Access

func (a allHold) HoldsToolkit(key string) bool {
	for _, access := range a {
		if !access.HoldsToolkit(key) {
			return false
		}
	}
	return len(a) > 0
}

func (a allHold) HoldsCredential(toolkit, reference string) bool {
	for _, access := range a {
		if !access.HoldsCredential(toolkit, reference) {
			return false
		}
	}
	return len(a) > 0
}

// RevokeEdge revokes the active grant of an edge, if any (a detach). It
// reports whether one was revoked.
func (s *DelegationGrants) RevokeEdge(ctx context.Context, projectID objectids.ProjectID, edge dg.Edge, actor objectids.UserID) (bool, error) {
	// A re-approval can supersede the grant between the read and the revoke
	// (the edge then has a NEW active grant): read the edge again and revoke
	// that one, so a detach never leaves an approved grant behind.
	for range 3 {
		grant, found, err := s.ActiveForEdge(ctx, projectID, edge)
		if err != nil || !found {
			return false, err
		}
		_, err = s.Revoke(ctx, projectID, grant.ID, actor)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, dg.ErrWrongState) {
			return false, err
		}
	}
	return false, dg.ErrWrongState
}

// MarkCurrent moves a stale grant back to approved when the callee's current
// digest is the one the grant recorded again (the drift was undone). It
// reports whether the state changed.
func (s *DelegationGrants) MarkCurrent(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, currentDigest string) (dg.Grant, bool, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return dg.Grant{}, false, err
	}
	var out dg.Grant
	changed := false
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		grant, err := lockGrant(ctx, tx, schema, projectID, id)
		if err != nil {
			return err
		}
		out = grant
		if grant.State != dg.StateStale || grant.Stale(currentDigest) || !dg.CanTransition(grant.State, dg.StateApproved) {
			return nil
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.delegation_grants SET state = 'approved', updated_at = clock_timestamp() WHERE id = $1`, schema), id); err != nil {
			return mapDelegationGrantError(err)
		}
		if out, err = readGrant(ctx, tx, schema, id); err != nil {
			return err
		}
		changed = true
		return s.append(ctx, tx, grantEvent(out, dg.ActionApproved, objectids.UserID{}, "callee_restored"))
	})
	return out, changed, err
}

func sameUser(a, b *objectids.UserID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// MarkStale moves an approved grant to stale when the callee's current digest
// differs from the one the grant recorded. It reports whether the state
// changed. A grant whose callee still matches, or that is not approved, is
// left alone.
func (s *DelegationGrants) MarkStale(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, currentDigest string) (dg.Grant, bool, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return dg.Grant{}, false, err
	}
	var out dg.Grant
	changed := false
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		grant, err := lockGrant(ctx, tx, schema, projectID, id)
		if err != nil {
			return err
		}
		out = grant
		if !dg.CanTransition(grant.State, dg.StateStale) || grant.State != dg.StateApproved || !grant.Stale(currentDigest) {
			return nil
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.delegation_grants SET state = 'stale', updated_at = clock_timestamp() WHERE id = $1`, schema), id); err != nil {
			return mapDelegationGrantError(err)
		}
		if out, err = readGrant(ctx, tx, schema, id); err != nil {
			return err
		}
		changed = true
		return s.append(ctx, tx, grantEvent(out, dg.ActionStale, objectids.UserID{}, "callee_drifted"))
	})
	return out, changed, err
}

// Get reads one grant of the project.
func (s *DelegationGrants) Get(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID) (dg.Grant, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return dg.Grant{}, err
	}
	return readGrant(ctx, s.pool, schema, id)
}

// ActiveForEdge reads the edge's active grant (pending, approved or stale).
func (s *DelegationGrants) ActiveForEdge(ctx context.Context, projectID objectids.ProjectID, edge dg.Edge) (dg.Grant, bool, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return dg.Grant{}, false, err
	}
	return activeForEdge(ctx, s.pool, schema, edge, false)
}

// ListForCaller lists every grant of the caller's edges, newest first, with
// the history (superseded and revoked) when includeHistory is set.
func (s *DelegationGrants) ListForCaller(ctx context.Context, projectID objectids.ProjectID, callerEntityID objectids.ApplicationID, includeHistory bool) ([]dg.Grant, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
SELECT %s FROM %s.delegation_grants
WHERE caller_entity_id = $1 AND ($2 OR state IN ('pending', 'approved', 'stale'))
ORDER BY seq DESC`, delegationGrantColumns, schema), callerEntityID, includeHistory)
	if err != nil {
		return nil, fmt.Errorf("delegation grants: list: %w", err)
	}
	defer rows.Close()
	grants := []dg.Grant{}
	for rows.Next() {
		grant, err := scanDelegationGrant(rows)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	return grants, rows.Err()
}

// ConsumableForCallee lists the approved and stale grants whose callee is one
// of calleeEntityIDs: the grants a run reads as G(Y to X) (story S2c).
func (s *DelegationGrants) ConsumableForCallee(ctx context.Context, projectID objectids.ProjectID, calleeEntityIDs []objectids.ApplicationID) ([]dg.Grant, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
SELECT %s FROM %s.delegation_grants
WHERE callee_entity_id = ANY($1) AND state IN ('approved', 'stale')
ORDER BY caller_entity_id, callee_entity_id, edge_kind`, delegationGrantColumns, schema), calleeEntityIDs)
	if err != nil {
		return nil, fmt.Errorf("delegation grants: consumable: %w", err)
	}
	defer rows.Close()
	grants := []dg.Grant{}
	for rows.Next() {
		grant, err := scanDelegationGrant(rows)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	return grants, rows.Err()
}

// ConsumableFromCallers lists the approved and stale grants whose caller is
// one of callerIDs: the edges below those agents that a run reads as G(Y to X)
// (story S2c). A stale grant is read too, as ADR-0044 amendment 1 says: it
// covers the set it recorded (which may be broader than what the callee holds
// today) and the drift is narrowed out, until its editors re-approve or revoke
// it. A database without the tenant table answers none.
func (s *DelegationGrants) ConsumableFromCallers(ctx context.Context, projectID objectids.ProjectID, callerIDs []objectids.ApplicationID) ([]dg.Grant, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
SELECT %s FROM %s.delegation_grants
WHERE caller_entity_id = ANY($1) AND state IN ('approved', 'stale')
ORDER BY caller_entity_id, callee_entity_id, edge_kind`, delegationGrantColumns, schema), callerIDs)
	if err != nil {
		if undefinedTable(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("delegation grants: consumable from callers: %w", err)
	}
	defer rows.Close()
	grants := []dg.Grant{}
	for rows.Next() {
		grant, err := scanDelegationGrant(rows)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	return grants, rows.Err()
}

const delegationGrantColumns = `id, project_id, caller_entity_id, callee_entity_id, edge_kind, callee_version_id,
requested_set, requested_digest, grant_set, digest, omitted, state, legacy, governed, origin,
proposed_by, approved_by, approved_at, revoked_by, revoked_at, superseded_by, created_at, updated_at, drift,
second_approver_required`

type grantQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *DelegationGrants) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delegation grants: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delegation grants: commit: %w", err)
	}
	return nil
}

func (s *DelegationGrants) insert(ctx context.Context, tx pgx.Tx, schema string, in ProposeInput, state dg.State, approved dg.GrantSet, approver *objectids.UserID, approvedAt *time.Time) (dg.Grant, error) {
	var id objectids.ObjectID
	err := tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.delegation_grants
 (project_id, caller_entity_id, callee_entity_id, edge_kind, callee_version_id, requested_set, requested_digest,
  grant_set, digest, state, legacy, governed, origin, proposed_by, approved_by, approved_at, second_approver_required)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
RETURNING id`, schema),
		in.ProjectID, in.Edge.CallerEntityID, in.Edge.CalleeEntityID, string(in.Edge.Kind), in.CalleeVersionID,
		[]byte(in.Requested.Canonical()), in.Requested.Digest(), []byte(approved.Canonical()), approved.Digest(),
		string(state), in.Legacy, in.Governed, string(in.Origin), in.ProposedBy, approver, approvedAt, in.SecondApproverRequired).Scan(&id)
	if err != nil {
		return dg.Grant{}, mapDelegationGrantError(err)
	}
	return readGrant(ctx, tx, schema, id)
}

func (s *DelegationGrants) append(ctx context.Context, tx pgx.Tx, event securityaudit.SecurityEvent) error {
	if err := s.audit.Append(ctx, tx, event); err != nil {
		return fmt.Errorf("delegation grants: append the audit event %s: %w", event.Action, err)
	}
	return nil
}

func lockGrant(ctx context.Context, tx pgx.Tx, schema string, projectID objectids.ProjectID, id objectids.ObjectID) (dg.Grant, error) {
	grant, err := scanDelegationGrant(tx.QueryRow(ctx, fmt.Sprintf(`
SELECT %s FROM %s.delegation_grants WHERE id = $1 AND project_id = $2 FOR UPDATE`, delegationGrantColumns, schema), id, projectID))
	return grant, notFoundAsDomain(err)
}

func readGrant(ctx context.Context, q grantQuerier, schema string, id objectids.ObjectID) (dg.Grant, error) {
	grant, err := scanDelegationGrant(q.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM %s.delegation_grants WHERE id = $1`, delegationGrantColumns, schema), id))
	return grant, notFoundAsDomain(err)
}

func activeForEdge(ctx context.Context, q grantQuerier, schema string, edge dg.Edge, lock bool) (dg.Grant, bool, error) {
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	grant, err := scanDelegationGrant(q.QueryRow(ctx, fmt.Sprintf(`
SELECT %s FROM %s.delegation_grants
WHERE caller_entity_id = $1 AND callee_entity_id = $2 AND edge_kind = $3 AND state IN ('pending', 'approved', 'stale')%s`,
		delegationGrantColumns, schema, suffix), edge.CallerEntityID, edge.CalleeEntityID, string(edge.Kind)))
	if errors.Is(err, pgx.ErrNoRows) {
		return dg.Grant{}, false, nil
	}
	if err != nil {
		return dg.Grant{}, false, err
	}
	return grant, true, nil
}

func scanDelegationGrant(row pgx.Row) (dg.Grant, error) {
	return scanDelegationGrantExtra(row)
}

// scanDelegationGrantExtra scans a grant row followed by extra columns.
func scanDelegationGrantExtra(row pgx.Row, extra ...any) (dg.Grant, error) {
	var (
		g                                   dg.Grant
		kind, state, origin                 string
		requested, approved, omitted, drift []byte
		proposedBy                          *objectids.UserID
		approvedBy                          *objectids.UserID
		revokedBy                           *objectids.UserID
		supersededBy                        *objectids.ObjectID
		approvedAt, revokedAt               *time.Time
	)
	dest := append([]any{&g.ID, &g.ProjectID, &g.Edge.CallerEntityID, &g.Edge.CalleeEntityID, &kind, &g.CalleeVersionID,
		&requested, &g.RequestedDigest, &approved, &g.Digest, &omitted, &state, &g.Legacy, &g.Governed, &origin,
		&proposedBy, &approvedBy, &approvedAt, &revokedBy, &revokedAt, &supersededBy, &g.CreatedAt, &g.UpdatedAt, &drift,
		&g.SecondApproverRequired}, extra...)
	if err := row.Scan(dest...); err != nil {
		return dg.Grant{}, err
	}
	var err error
	if g.RequestedSet, err = dg.ParseGrantSet(requested); err != nil {
		return dg.Grant{}, err
	}
	if g.GrantSet, err = dg.ParseGrantSet(approved); err != nil {
		return dg.Grant{}, err
	}
	// The digest columns are the digests of the stored sets: a row edited by
	// hand, or written by a path that forgot one, must not reach the worker.
	if g.RequestedSet.Digest() != g.RequestedDigest || g.GrantSet.Digest() != g.Digest {
		return dg.Grant{}, fmt.Errorf("delegation grants: grant %s: a digest column does not match its set", g.ID)
	}
	g.Omitted = []dg.Item{}
	if err := json.Unmarshal(omitted, &g.Omitted); err != nil {
		return dg.Grant{}, fmt.Errorf("delegation grants: omitted: %w", err)
	}
	if len(drift) > 0 {
		var recorded dg.Drift
		if err := json.Unmarshal(drift, &recorded); err != nil {
			return dg.Grant{}, fmt.Errorf("delegation grants: drift: %w", err)
		}
		g.Drift = &recorded
	}
	g.Edge.Kind = dg.EdgeKind(kind)
	g.State, g.Origin = dg.State(state), dg.Origin(origin)
	g.ProposedBy, g.ApprovedBy, g.RevokedBy, g.SupersededBy = proposedBy, approvedBy, revokedBy, supersededBy
	g.ApprovedAt, g.RevokedAt = approvedAt, revokedAt
	return g, nil
}

func notFoundAsDomain(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return dg.ErrNotFound
	}
	return err
}

// mapDelegationGrantError turns the table's constraint violations into the
// domain's refusals, so the CHECK is a refusal and not a 500 when it fires.
func mapDelegationGrantError(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.ConstraintName {
	case "delegation_grants_active_edge_key":
		return dg.ErrActiveEdgeExists
	case "delegation_grants_approver_not_proposer":
		return dg.ErrSelfApproval
	case "delegation_grants_second_approver_not_proposer":
		return dg.ErrSecondApproverRequired
	}
	return err
}

func nonNilItems(items []dg.Item) []dg.Item {
	if items == nil {
		return []dg.Item{}
	}
	return items
}

func partialReason(omitted []dg.Item) []string {
	if len(omitted) == 0 {
		return nil
	}
	return []string{"partial_approval"}
}

func proposerOf(grant dg.Grant) objectids.UserID {
	if grant.ProposedBy == nil {
		return objectids.UserID{}
	}
	return *grant.ProposedBy
}

// grantEvent builds the audit event of one grant change. The resource is the
// edge (caller:callee:kind) and the grant id.
func grantEvent(grant dg.Grant, action string, actorID objectids.UserID, reasons ...string) securityaudit.SecurityEvent {
	principal := "system:delegation_grants"
	if actorID.Valid() {
		principal = userref.Ref(actorID)
	}
	reasons = append([]string{"edge_" + string(grant.Edge.Kind)}, reasons...)
	if grant.Legacy {
		reasons = append(reasons, "legacy")
	}
	return securityaudit.SecurityEvent{
		Type: securityaudit.TypeAgentLifecycle, Action: action,
		Reasons: reasons, PrincipalRef: principal, ResourceType: "delegation_grant",
		ResourceID: grant.Edge.CallerEntityID.String() + ":" + grant.Edge.CalleeEntityID.String() +
			":" + string(grant.Edge.Kind) + ":" + grant.ID.String(),
		ArgumentsDigest: "sha256:" + grant.Digest,
	}.InProject(uuid.UUID(grant.ProjectID))
}

// secondApproverRequiredNow reports whether a grant of the project needs a
// second approver by the platform's rules as they stand: the governed profile
// is on, or the delegation setting require_second_approver is on and the
// project is not a personal one (a personal project has one member, so a
// second approver cannot exist; the governed profile still applies there).
// It reads the setting on every call, never from a cache, so a grant is judged
// by the value saved when it is approved. A read that fails is an error: the
// approval is refused, not allowed (fail closed). This form reads through the
// pool, for callers that hold no transaction; a caller inside a transaction
// uses secondApproverRequiredTx, so that it never waits for a second pool
// connection while it holds the first.
func (s *DelegationGrants) secondApproverRequiredNow(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	if s.governed != nil && s.governed(ctx) {
		return true, nil
	}
	return secondApproverSettingApplies(ctx, s.pool, projectID)
}

// secondApproverRequiredTx is secondApproverRequiredNow on the caller's
// transaction. The two reads run in a savepoint: a database that has no
// platform configuration or project table yet (a read that fails with an
// undefined table) must not abort the approval's own transaction.
func (s *DelegationGrants) secondApproverRequiredTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID) (bool, error) {
	if s.governed != nil && s.governed(ctx) {
		return true, nil
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("delegation grants: read the second approver setting: %w", err)
	}
	// The reads write nothing, so the savepoint is always rolled back: a read
	// that met an undefined table (answered as "no rule" below) leaves it
	// aborted, and releasing an aborted savepoint fails.
	required, err := secondApproverSettingApplies(ctx, savepoint, projectID)
	_ = savepoint.Rollback(ctx)
	return required, err
}

// settingReader is what the two reads need: a pool, a transaction or a savepoint.
type settingReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// secondApproverSettingApplies is the setting half of the rule, read on q.
func secondApproverSettingApplies(ctx context.Context, q settingReader, projectID objectids.ProjectID) (bool, error) {
	values, err := platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return q.Query(ctx, sql, args...)
	}, platformconfig.SectionDelegation)
	switch {
	case platformconfig.UndefinedTable(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("delegation grants: read the second approver setting: %w", err)
	}
	if !platformconfig.DelegationSettingsFromValues(values).RequireSecondApprover {
		return false, nil
	}
	personal, err := isPersonalProject(ctx, q, projectID)
	if err != nil {
		return false, fmt.Errorf("delegation grants: read the project kind: %w", err)
	}
	return !personal, nil
}

// isPersonalProject reports whether a project is its owner's own personal
// project: it is named project_user_<GUID of its owner> EXACTLY. A name that only starts
// with the prefix is not enough: an administrator can create a project with any
// name, and such a project has many members and no right to the exemption. A
// database without the project table answers false (the rule then applies).
func isPersonalProject(ctx context.Context, q settingReader, projectID objectids.ProjectID) (bool, error) {
	var name string
	var owner *objectids.UserID
	err := q.QueryRow(ctx, `SELECT name, owner_id FROM centry.project WHERE id = $1`, projectID).Scan(&name, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000") {
			return false, nil
		}
		return false, err
	}
	return owner != nil && owner.Valid() && name == userref.PersonalProjectName(*owner), nil
}

// checkSecondApprover applies the second approver rule to one approval and
// answers whether the approved grant is stamped as requiring one. A governed
// grant is covered by the governed rule and answers false. The approver must
// differ from the proposer; a grant that was not stamped when it was proposed
// (the setting was raised later, or a scan wrote it before) is compared with
// the last author of its calling agent too, and a grant whose proposer is not
// recorded is compared with that author alone (ADR-0039 Amendment 2, A2.9).
// With nobody on record at all the grant is not blocked: no second person
// could ever be named for it. A read that FAILS refuses the approval: it never
// reads as "nobody on record".
func (s *DelegationGrants) checkSecondApprover(ctx context.Context, tx pgx.Tx, schema string, governed, stamped bool, projectID objectids.ProjectID, callerID objectids.ApplicationID, proposer *objectids.UserID, approver objectids.UserID) (bool, error) {
	if governed {
		return false, nil
	}
	required := stamped
	if !required {
		var err error
		if required, err = s.secondApproverRequiredTx(ctx, tx, projectID); err != nil {
			return false, err
		}
	}
	if !required {
		return false, nil
	}
	if err := dg.CheckSecondApprover(proposer, approver); err != nil {
		return true, err
	}
	if proposer == nil || !stamped {
		author, err := lastAuthorInTx(ctx, tx, schema, callerID)
		if err != nil {
			return false, err
		}
		if author.Valid() {
			return true, dg.CheckSecondApprover(&author, approver)
		}
	}
	return true, nil
}

// lastAuthorOf is the person who last wrote a version of the calling agent: the zero id
// when nobody is on record (no version, or none with an author), an error when
// the read itself fails. The two are different answers: "nobody on record" lets
// an approval go on, a failed read must not.
func lastAuthorOf(ctx context.Context, q grantQuerier, schema string, callerID objectids.ApplicationID) (objectids.UserID, error) {
	var author *objectids.UserID
	err := q.QueryRow(ctx, fmt.Sprintf(`
SELECT author_id FROM %s.application_versions WHERE application_id = $1 AND author_id IS NOT NULL ORDER BY created_at DESC, id DESC LIMIT 1`, schema),
		callerID).Scan(&author)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return objectids.UserID{}, nil
	case err != nil:
		return objectids.UserID{}, fmt.Errorf("delegation grants: read the last author of agent %s: %w", callerID, err)
	case author == nil:
		return objectids.UserID{}, nil
	}
	return *author, nil
}

// lastAuthorInTx reads the same inside the approval's transaction, in a
// savepoint, so that a failed read leaves the transaction usable for the
// refusal.
func lastAuthorInTx(ctx context.Context, tx pgx.Tx, schema string, callerID objectids.ApplicationID) (objectids.UserID, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return objectids.UserID{}, fmt.Errorf("delegation grants: read the last author of agent %s: %w", callerID, err)
	}
	author, err := lastAuthorOf(ctx, savepoint, schema, callerID)
	_ = savepoint.Rollback(ctx) // a read: nothing to keep, and a failed one leaves it aborted
	return author, err
}

// SecondApproverRequired reports whether a grant proposed in the project now
// would need a second approver (the read model's second_approver_required for
// a pending grant that was not stamped).
func (s *DelegationGrants) SecondApproverRequired(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	return s.secondApproverRequiredNow(ctx, projectID)
}
