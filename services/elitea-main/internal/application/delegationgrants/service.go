// Package delegationgrants is the use case behind the delegation grant API
// (ADR-0044 amendment 1, A1.2 rule 2): propose the grant of a composition
// edge, approve it (all of it, or the items the approver chooses and holds
// access to), revoke it, and preview what an attach would let the callee use.
//
// Outside the governed profile an editor of the caller approves directly.
// Under it the grant is approved through its ADR-0040 change request of kind
// delegation (maker-checker, at every tier), and the direct route refuses with
// the request to use.
package delegationgrants

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

// MaxClosureDepth bounds the closure a preview walks (the platform's default
// delegation depth cap).
const MaxClosureDepth = 4

// Store is the grant storage.
type Store interface {
	ProposeGrant(ctx context.Context, projectID objectids.ProjectID, edge dg.Edge, calleeVersionID objectids.ApplicationVersionID, requested dg.GrantSet, origin dg.Origin, governed bool, proposedBy objectids.UserID) (dg.Grant, error)
	Approve(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, approver objectids.UserID, choose []dg.Item, access dg.Access) (dg.Grant, error)
	Revoke(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, actor objectids.UserID) (dg.Grant, error)
	Get(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID) (dg.Grant, error)
	ListForCaller(ctx context.Context, projectID objectids.ProjectID, callerEntityID objectids.ApplicationID, includeHistory bool) ([]dg.Grant, error)
	ActiveForEdge(ctx context.Context, projectID objectids.ProjectID, edge dg.Edge) (dg.Grant, bool, error)
	// ReapproveStale replaces a stale grant with one for what its callee holds
	// now, approved by approver; the old grant stays as superseded.
	ReapproveStale(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, approver objectids.UserID, choose []dg.Item, access dg.Access) (dg.Grant, error)
	// RequestReapproval records the change request that re-approves a stale
	// grant (kind delegation), unless one is open.
	RequestReapproval(ctx context.Context, projectID objectids.ProjectID, id objectids.ObjectID, proposer objectids.UserID) (bool, error)
}

// Callees reads what a version holds now.
type Callees interface {
	Snapshot(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (dg.Callee, error)
	// ApplicationName is the name of an agent or pipeline of the project, or
	// dg.ErrCalleeNotFound.
	ApplicationName(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (string, error)
}

// Changes reads the change request of a governed grant.
type Changes interface {
	DelegationChangeForGrant(ctx context.Context, projectID objectids.ProjectID, grantID objectids.ObjectID) (agentlifecycle.ChangeRequest, bool, error)
}

// Access resolves what a person holds access to in a project.
type Access interface {
	AccessFor(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) (dg.Access, error)
}

// Service is the delegation grant use case.
type Service struct {
	grants   Store
	callees  Callees
	changes  Changes
	access   Access
	governed func(context.Context) bool
	// driftCheck runs the drift check of a caller's edges before they are read
	// (WithDriftCheck); nil reads the grants as stored.
	driftCheck func(ctx context.Context, projectID objectids.ProjectID, callerID objectids.ApplicationID)
	// secondApprover reports whether an approval in the project needs a second
	// approver now (repos.SecondApproverRequired); nil reads the grant's stamp.
	secondApprover func(ctx context.Context, projectID objectids.ProjectID) bool
}

// WithSecondApprover composes the read of the require_second_approver rule,
// so a read model says whether a pending grant needs a second approver. The
// store enforces the rule on every approval; this only reports it.
func (s *Service) WithSecondApprover(rule func(ctx context.Context, projectID objectids.ProjectID) bool) *Service {
	s.secondApprover = rule
	return s
}

// WithDriftCheck composes the drift check run when a caller's grants are read,
// so an editor who opens them sees drift that no write path caught (a callee
// changed by a path that does not run the check). It never fails the read.
func (s *Service) WithDriftCheck(check func(ctx context.Context, projectID objectids.ProjectID, callerID objectids.ApplicationID)) *Service {
	s.driftCheck = check
	return s
}

// New builds the service. governed reports whether the governed profile is on.
func New(grants Store, callees Callees, changes Changes, access Access, governed func(context.Context) bool) (*Service, error) {
	if grants == nil || callees == nil || changes == nil || access == nil || governed == nil {
		return nil, errors.New("delegation grants: every dependency is required")
	}
	return &Service{grants: grants, callees: callees, changes: changes, access: access, governed: governed}, nil
}

func (s *Service) checkDrift(ctx context.Context, projectID objectids.ProjectID, callerID objectids.ApplicationID) {
	// The zero id is no agent: the check would read it as "every caller".
	if s.driftCheck != nil && callerID.Valid() {
		s.driftCheck(ctx, projectID, callerID)
	}
}

// View is a grant with what a client needs to show it.
type View struct {
	Grant dg.Grant
	// Items lists what the grant covers, and RequestedItems what the callee
	// held when it was proposed (the part left out is Grant.Omitted).
	Items          []dg.Item
	RequestedItems []dg.Item
	// ChangeRequestID is the change request that approves a governed grant, 0
	// when the grant is not governed.
	ChangeRequestID objectids.ObjectID
	ChangeState     agentlifecycle.ChangeState
	// SecondApproverRequired is true when approving this grant needs a person
	// other than its proposer: the grant was stamped so, or the rule applies
	// now. Always false for a governed grant, whose change request has its own
	// maker-checker.
	SecondApproverRequired bool
}

func (s *Service) view(ctx context.Context, grant dg.Grant) (View, error) {
	v := View{Grant: grant, Items: grant.GrantSet.Items(), RequestedItems: grant.RequestedSet.Items()}
	if !grant.Governed && (grant.State == dg.StatePending || grant.State == dg.StateStale) {
		v.SecondApproverRequired = grant.SecondApproverRequired
		if !v.SecondApproverRequired && s.secondApprover != nil {
			v.SecondApproverRequired = s.secondApprover(ctx, grant.ProjectID)
		}
	}
	if grant.Governed {
		change, found, err := s.changes.DelegationChangeForGrant(ctx, grant.ProjectID, grant.ID)
		if err != nil {
			return View{}, err
		}
		if found {
			v.ChangeRequestID, v.ChangeState = change.ID, change.State
		}
	}
	return v, nil
}

// ApprovalMode says how a grant of a project is approved now: under the
// governed profile through a change request that another person decides, and
// otherwise directly, unless the project needs a second person (a person
// cannot then approve a grant they proposed). The team import's setup step
// reads it to tell the person what the approval will do. An unreadable
// second-approver rule reads as required, the closed side.
func (s *Service) ApprovalMode(ctx context.Context, projectID objectids.ProjectID) (governed, secondApprover bool) {
	if s.governed(ctx) {
		return true, false
	}
	return false, s.secondApprover != nil && s.secondApprover(ctx, projectID)
}

// ProposeRequest asks for the grant of one edge.
type ProposeRequest struct {
	ProjectID       objectids.ProjectID
	CallerID        objectids.ApplicationID
	CalleeID        objectids.ApplicationID
	CalleeVersionID objectids.ApplicationVersionID
	EdgeKind        dg.EdgeKind
	Origin          dg.Origin
	Actor           objectids.UserID
}

// Propose records the pending grant of an edge from what the callee version
// holds now. Under the governed profile it also records the change request.
func (s *Service) Propose(ctx context.Context, req ProposeRequest) (View, error) {
	if !req.EdgeKind.Valid() {
		return View{}, fmt.Errorf("%w: unknown edge kind %q", dg.ErrInvalid, req.EdgeKind)
	}
	if req.Origin == "" {
		req.Origin = dg.OriginAttach
	}
	if _, err := s.callees.ApplicationName(ctx, req.ProjectID, req.CallerID); err != nil {
		return View{}, err
	}
	callee, err := s.callees.Snapshot(ctx, req.ProjectID, req.CalleeID, req.CalleeVersionID)
	if err != nil {
		return View{}, err
	}
	// A callee that holds nothing needs no grant: it could never be approved
	// (nothing to list) and would hold the edge's slot against a real attach.
	if len(callee.Set.Toolkits) == 0 && len(callee.Set.EgressHosts) == 0 && len(callee.Set.DataClasses) == 0 {
		return View{}, fmt.Errorf("%w: the callee holds no toolkit, host or data class, so it needs no grant", dg.ErrInvalid)
	}
	grant, err := s.grants.ProposeGrant(ctx, req.ProjectID,
		dg.Edge{CallerEntityID: req.CallerID, CalleeEntityID: req.CalleeID, Kind: req.EdgeKind},
		req.CalleeVersionID, callee.Set, req.Origin, s.governed(ctx), req.Actor)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, grant)
}

// Get reads one grant of the caller.
func (s *Service) Get(ctx context.Context, projectID objectids.ProjectID, callerID objectids.ApplicationID, grantID objectids.ObjectID) (View, error) {
	s.checkDrift(ctx, projectID, callerID)
	grant, err := s.grants.Get(ctx, projectID, grantID)
	if err != nil {
		return View{}, err
	}
	if grant.Edge.CallerEntityID != callerID {
		return View{}, dg.ErrNotFound
	}
	return s.view(ctx, grant)
}

// List lists the grants of the caller's edges.
func (s *Service) List(ctx context.Context, projectID objectids.ProjectID, callerID objectids.ApplicationID, history bool) ([]View, error) {
	s.checkDrift(ctx, projectID, callerID)
	grants, err := s.grants.ListForCaller(ctx, projectID, callerID, history)
	if err != nil {
		return nil, err
	}
	views := make([]View, 0, len(grants))
	for _, grant := range grants {
		v, err := s.view(ctx, grant)
		if err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, nil
}

// Approve approves a pending grant of the caller. choose lists the items the
// approver keeps (nil keeps all); the approver's own access limits it. A
// governed grant is refused with dg.ErrGoverned: its change request approves.
func (s *Service) Approve(ctx context.Context, projectID objectids.ProjectID, callerID objectids.ApplicationID, grantID objectids.ObjectID, approver objectids.UserID, choose []dg.Item) (View, error) {
	grant, err := s.grants.Get(ctx, projectID, grantID)
	if err != nil {
		return View{}, err
	}
	if grant.Edge.CallerEntityID != callerID {
		return View{}, dg.ErrNotFound
	}
	// A grant that is neither pending nor stale is a state conflict whatever its
	// profile: the client must not be sent to a change request that is already
	// decided.
	if grant.State != dg.StatePending && grant.State != dg.StateStale {
		return View{}, dg.ErrWrongState
	}
	governed := grant.Governed
	if grant.State == dg.StateStale && !governed {
		governed = s.governed(ctx)
	}
	if governed {
		// A stale grant is re-approved through a change request too: record it
		// (once) so the 409 can name it.
		if grant.State == dg.StateStale {
			if _, err := s.grants.RequestReapproval(ctx, projectID, grantID, approver); err != nil {
				return View{}, err
			}
		}
		return View{}, dg.ErrGoverned
	}
	access, err := s.access.AccessFor(ctx, projectID, approver)
	if err != nil {
		return View{}, err
	}
	var approved dg.Grant
	if grant.State == dg.StateStale {
		// Re-approval: the grant is replaced by one for what the callee holds
		// now, and the old one is kept as superseded (A1.2 rule 3).
		approved, err = s.grants.ReapproveStale(ctx, projectID, grantID, approver, choose, access)
	} else {
		approved, err = s.grants.Approve(ctx, projectID, grantID, approver, choose, access)
	}
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, approved)
}

// Revoke ends an active grant of the caller. A governed grant is revoked by
// rejecting or withdrawing its change request while that is open, and here
// once it is decided.
func (s *Service) Revoke(ctx context.Context, projectID objectids.ProjectID, callerID objectids.ApplicationID, grantID objectids.ObjectID, actor objectids.UserID) (View, error) {
	grant, err := s.grants.Get(ctx, projectID, grantID)
	if err != nil {
		return View{}, err
	}
	if grant.Edge.CallerEntityID != callerID {
		return View{}, dg.ErrNotFound
	}
	revoked, err := s.grants.Revoke(ctx, projectID, grantID, actor)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, revoked)
}

// Preview is what an attach of the callee version would let the callee use,
// and what the person could approve of it.
type Preview struct {
	Callee dg.Callee
	// Items is everything the callee version holds.
	Items []dg.Item
	// Approvable and Withheld split Items by what the person holds access to:
	// they could approve the first, and the second would stay out of the grant.
	Approvable []dg.Item
	Withheld   []dg.Item
	// Closure is the callee and the callees it reaches through APPROVED grants,
	// with what each holds, as information: each hop still needs its own grant.
	Closure []ClosureNode
	// Existing is the edge's active grant, when it has one.
	Existing *View
	// Governed is the governed profile: an attach records a change request that
	// a different approver decides, so the person asking cannot approve it.
	Governed bool
}

// ClosureNode is one agent in the closure of an edge.
type ClosureNode struct {
	ApplicationID objectids.ApplicationID
	Name          string
	Depth         int
	// Items is what the approved grant into this node covers (the callee's own
	// items for the first node).
	Items []dg.Item
}

// PreviewRequest asks for the preview of one edge.
type PreviewRequest struct {
	ProjectID       objectids.ProjectID
	CallerID        objectids.ApplicationID
	CalleeID        objectids.ApplicationID
	CalleeVersionID objectids.ApplicationVersionID
	EdgeKind        dg.EdgeKind
	Actor           objectids.UserID
}

// Preview answers "what will X be able to use" for the attach dialog.
func (s *Service) Preview(ctx context.Context, req PreviewRequest) (Preview, error) {
	if !req.EdgeKind.Valid() {
		return Preview{}, fmt.Errorf("%w: unknown edge kind %q", dg.ErrInvalid, req.EdgeKind)
	}
	callee, err := s.callees.Snapshot(ctx, req.ProjectID, req.CalleeID, req.CalleeVersionID)
	if err != nil {
		return Preview{}, err
	}
	access, err := s.access.AccessFor(ctx, req.ProjectID, req.Actor)
	if err != nil {
		return Preview{}, err
	}
	out := Preview{Callee: callee, Items: callee.Set.Items(), Approvable: []dg.Item{}, Withheld: []dg.Item{}, Governed: s.governed(ctx)}
	if approvable, _, err := dg.Approvable(callee.Set, nil, access); err == nil {
		held := make(map[dg.Item]bool)
		for _, item := range approvable.Items() {
			held[item] = true
		}
		for _, item := range out.Items {
			if held[item] {
				out.Approvable = append(out.Approvable, item)
			} else {
				out.Withheld = append(out.Withheld, item)
			}
		}
	} else if errors.Is(err, dg.ErrNothingToApprove) {
		out.Withheld = out.Items
	} else {
		return Preview{}, err
	}
	if existing, found, err := s.grants.ActiveForEdge(ctx, req.ProjectID,
		dg.Edge{CallerEntityID: req.CallerID, CalleeEntityID: req.CalleeID, Kind: req.EdgeKind}); err != nil {
		return Preview{}, err
	} else if found {
		v, err := s.view(ctx, existing)
		if err != nil {
			return Preview{}, err
		}
		out.Existing = &v
	}
	closure, err := s.closure(ctx, req.ProjectID, callee)
	if err != nil {
		return Preview{}, err
	}
	out.Closure = closure
	return out, nil
}

// closure walks the approved grants below the callee, breadth first, to
// MaxClosureDepth, once per agent.
func (s *Service) closure(ctx context.Context, projectID objectids.ProjectID, callee dg.Callee) ([]ClosureNode, error) {
	nodes := []ClosureNode{{ApplicationID: callee.ApplicationID, Name: callee.Name, Depth: 0, Items: callee.Set.Items()}}
	seen := map[objectids.ApplicationID]bool{callee.ApplicationID: true}
	frontier := []objectids.ApplicationID{callee.ApplicationID}
	for depth := 1; depth <= MaxClosureDepth && len(frontier) > 0; depth++ {
		var next []objectids.ApplicationID
		for _, caller := range frontier {
			grants, err := s.grants.ListForCaller(ctx, projectID, caller, false)
			if err != nil {
				return nil, err
			}
			for _, grant := range grants {
				if !grant.State.Consumable() || seen[grant.Edge.CalleeEntityID] {
					continue
				}
				seen[grant.Edge.CalleeEntityID] = true
				next = append(next, grant.Edge.CalleeEntityID)
				name, err := s.callees.ApplicationName(ctx, projectID, grant.Edge.CalleeEntityID)
				if err != nil && !errors.Is(err, dg.ErrCalleeNotFound) {
					return nil, err
				}
				nodes = append(nodes, ClosureNode{
					ApplicationID: grant.Edge.CalleeEntityID, Name: name, Depth: depth, Items: grant.GrantSet.Items(),
				})
			}
		}
		frontier = next
	}
	return nodes, nil
}
