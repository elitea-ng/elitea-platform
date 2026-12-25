package delegationgrants

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

type fakeStore struct {
	grants   map[objectids.ObjectID]dg.Grant
	approved int
	governed bool
	// reapproved and requested count the re-approvals of stale grants, direct
	// and through a change request.
	reapproved, requested int
}

func (f *fakeStore) ProposeGrant(_ context.Context, projectID objectids.ProjectID, edge dg.Edge, version objectids.ApplicationVersionID, set dg.GrantSet, origin dg.Origin, governed bool, by objectids.UserID) (dg.Grant, error) {
	g := dg.Grant{ID: objectids.V4FromTestNumber[objectids.ObjectID](uint64(len(f.grants) + 1)), ProjectID: projectID, Edge: edge, CalleeVersionID: version, RequestedSet: set, GrantSet: set,
		State: dg.StatePending, Governed: governed, Origin: origin, ProposedBy: &by}
	f.grants[g.ID] = g
	f.governed = governed
	return g, nil
}
func (f *fakeStore) Approve(_ context.Context, _ objectids.ProjectID, id objectids.ObjectID, approver objectids.UserID, choose []dg.Item, access dg.Access) (dg.Grant, error) {
	g := f.grants[id]
	approved, omitted, err := dg.Approvable(g.RequestedSet, choose, access)
	if err != nil {
		return dg.Grant{}, err
	}
	g.GrantSet, g.Omitted, g.State, g.ApprovedBy = approved, omitted, dg.StateApproved, &approver
	f.grants[id] = g
	f.approved++
	return g, nil
}
func (f *fakeStore) Revoke(_ context.Context, _ objectids.ProjectID, id objectids.ObjectID, _ objectids.UserID) (dg.Grant, error) {
	g, ok := f.grants[id]
	if !ok {
		return dg.Grant{}, dg.ErrNotFound
	}
	g.State = dg.StateRevoked
	f.grants[id] = g
	return g, nil
}
func (f *fakeStore) Get(_ context.Context, _ objectids.ProjectID, id objectids.ObjectID) (dg.Grant, error) {
	g, ok := f.grants[id]
	if !ok {
		return dg.Grant{}, dg.ErrNotFound
	}
	return g, nil
}
func (f *fakeStore) ListForCaller(_ context.Context, _ objectids.ProjectID, caller objectids.ApplicationID, _ bool) ([]dg.Grant, error) {
	var out []dg.Grant
	for _, g := range f.grants {
		if g.Edge.CallerEntityID == caller {
			out = append(out, g)
		}
	}
	return out, nil
}
func (f *fakeStore) ActiveForEdge(context.Context, objectids.ProjectID, dg.Edge) (dg.Grant, bool, error) {
	return dg.Grant{}, false, nil
}
func (f *fakeStore) ReapproveStale(_ context.Context, _ objectids.ProjectID, id objectids.ObjectID, approver objectids.UserID, _ []dg.Item, _ dg.Access) (dg.Grant, error) {
	g := f.grants[id]
	g.State, g.ApprovedBy, g.Drift = dg.StateApproved, &approver, nil
	f.grants[id] = g
	f.reapproved++
	return g, nil
}
func (f *fakeStore) RequestReapproval(context.Context, objectids.ProjectID, objectids.ObjectID, objectids.UserID) (bool, error) {
	f.requested++
	return true, nil
}

type fakeCallees map[objectids.ApplicationID]dg.Callee

func (f fakeCallees) Snapshot(_ context.Context, _ objectids.ProjectID, app objectids.ApplicationID, _ objectids.ApplicationVersionID) (dg.Callee, error) {
	c, ok := f[app]
	if !ok {
		return dg.Callee{}, dg.ErrCalleeNotFound
	}
	return c, nil
}
func (f fakeCallees) ApplicationName(_ context.Context, _ objectids.ProjectID, app objectids.ApplicationID) (string, error) {
	c, ok := f[app]
	if !ok {
		return "", dg.ErrCalleeNotFound
	}
	return c.Name, nil
}

type fakeChanges struct{}

func (fakeChanges) DelegationChangeForGrant(context.Context, objectids.ProjectID, objectids.ObjectID) (agentlifecycle.ChangeRequest, bool, error) {
	return agentlifecycle.ChangeRequest{ID: objectids.V4FromTestNumber[objectids.ObjectID](77), State: agentlifecycle.ChangeSubmitted}, true, nil
}

type fakeAccess struct{ toolkits, credentials bool }

func (a fakeAccess) HoldsToolkit(string) bool            { return a.toolkits }
func (a fakeAccess) HoldsCredential(string, string) bool { return a.credentials }

type fakeResolver struct{ access dg.Access }

func (r fakeResolver) AccessFor(context.Context, objectids.ProjectID, objectids.UserID) (dg.Access, error) {
	return r.access, nil
}

func gitCallee() dg.Callee {
	return dg.Callee{ApplicationID: app(1), VersionID: ver5, Name: "Agent1", Set: dg.GrantSet{
		Toolkits: []dg.ToolkitGrant{{Key: "toolkit:00000000-0000-0000-0000-000000000011", Credential: "ref-git", Tools: dg.Tools{Mode: dg.ToolsOnly, Names: []string{"read"}}}},
	}}
}

var (
	proj = objectids.ProjectIDFromTestNumber(1)
	ver5 = objectids.ApplicationVersionIDFromTestNumber(5)
)

func app(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }

func newService(t *testing.T, governed bool, access dg.Access) (*Service, *fakeStore) {
	t.Helper()
	store := &fakeStore{grants: map[objectids.ObjectID]dg.Grant{}}
	service, err := New(store, fakeCallees{app(1): gitCallee(), app(2): {ApplicationID: app(2), Name: "Agent2"}}, fakeChanges{},
		fakeResolver{access}, func(context.Context) bool { return governed })
	if err != nil {
		t.Fatal(err)
	}
	return service, store
}

func TestProposeApproveAndRevoke(t *testing.T) {
	service, store := newService(t, false, fakeAccess{toolkits: true, credentials: true})
	ctx := context.Background()
	v, err := service.Propose(ctx, ProposeRequest{ProjectID: proj, CallerID: app(2), CalleeID: app(1), CalleeVersionID: ver5, EdgeKind: dg.EdgeSubAgent, Actor: objectids.UserIDFromTestNumber(7)})
	if err != nil || v.Grant.State != dg.StatePending || v.Grant.Governed || v.ChangeRequestID.Valid() || len(v.RequestedItems) != 3 {
		t.Fatalf("propose: %+v %v", v, err)
	}
	// Another agent's grant is not found.
	if _, err := service.Approve(ctx, proj, app(99), v.Grant.ID, objectids.UserIDFromTestNumber(7), nil); !errors.Is(err, dg.ErrNotFound) {
		t.Fatalf("wrong caller: %v", err)
	}
	approved, err := service.Approve(ctx, proj, app(2), v.Grant.ID, objectids.UserIDFromTestNumber(7), nil)
	if err != nil || approved.Grant.State != dg.StateApproved || len(approved.Items) != 3 {
		t.Fatalf("approve: %+v %v", approved, err)
	}
	revoked, err := service.Revoke(ctx, proj, app(2), v.Grant.ID, objectids.UserIDFromTestNumber(7))
	if err != nil || revoked.Grant.State != dg.StateRevoked || store.approved != 1 {
		t.Fatalf("revoke: %+v %v", revoked, err)
	}
}

func TestProposeRefusals(t *testing.T) {
	service, _ := newService(t, false, fakeAccess{})
	ctx := context.Background()
	for name, req := range map[string]ProposeRequest{
		"an unknown edge kind": {ProjectID: proj, CallerID: app(2), CalleeID: app(1), CalleeVersionID: ver5, EdgeKind: "skill", Actor: objectids.UserIDFromTestNumber(7)},
		"a missing caller":     {ProjectID: proj, CallerID: app(9), CalleeID: app(1), CalleeVersionID: ver5, EdgeKind: dg.EdgeSubAgent, Actor: objectids.UserIDFromTestNumber(7)},
		"a missing callee":     {ProjectID: proj, CallerID: app(2), CalleeID: app(9), CalleeVersionID: ver5, EdgeKind: dg.EdgeSubAgent, Actor: objectids.UserIDFromTestNumber(7)},
	} {
		if _, err := service.Propose(ctx, req); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestAnEmptyCalleeNeedsNoGrantAndANonPendingGrantIsAStateConflict(t *testing.T) {
	service, store := newService(t, true, fakeAccess{toolkits: true, credentials: true})
	ctx := context.Background()
	if _, err := service.Propose(ctx, ProposeRequest{ProjectID: proj, CallerID: app(1), CalleeID: app(2), CalleeVersionID: ver5, EdgeKind: dg.EdgeSubAgent, Actor: objectids.UserIDFromTestNumber(7)}); !errors.Is(err, dg.ErrInvalid) {
		t.Fatalf("a callee that holds nothing: %v", err)
	}
	v, _ := service.Propose(ctx, ProposeRequest{ProjectID: proj, CallerID: app(2), CalleeID: app(1), CalleeVersionID: ver5, EdgeKind: dg.EdgeAgentTool, Actor: objectids.UserIDFromTestNumber(7)})
	g := store.grants[v.Grant.ID]
	g.State = dg.StateRevoked
	store.grants[v.Grant.ID] = g
	// A revoked governed grant is a state conflict, not a pointer to its change request.
	if _, err := service.Approve(ctx, proj, app(2), v.Grant.ID, objectids.UserIDFromTestNumber(8), nil); !errors.Is(err, dg.ErrWrongState) {
		t.Fatalf("approve on a revoked governed grant: %v", err)
	}
}

func TestGovernedGrantIsApprovedThroughItsChangeRequest(t *testing.T) {
	service, store := newService(t, true, fakeAccess{toolkits: true, credentials: true})
	ctx := context.Background()
	v, err := service.Propose(ctx, ProposeRequest{ProjectID: proj, CallerID: app(2), CalleeID: app(1), CalleeVersionID: ver5, EdgeKind: dg.EdgeAgentTool, Actor: objectids.UserIDFromTestNumber(7)})
	if err != nil || !v.Grant.Governed || v.ChangeRequestID != objectids.V4FromTestNumber[objectids.ObjectID](77) {
		t.Fatalf("governed propose: %+v %v", v, err)
	}
	if _, err := service.Approve(ctx, proj, app(2), v.Grant.ID, objectids.UserIDFromTestNumber(8), nil); !errors.Is(err, dg.ErrGoverned) || store.approved != 0 {
		t.Fatalf("the direct route must refuse a governed grant: %v", err)
	}
}

func staleGrant(store *fakeStore, id objectids.ObjectID) {
	g := store.grants[id]
	g.State = dg.StateStale
	g.Drift = &dg.Drift{CalleeVersionID: ver5, Digest: "d"}
	store.grants[id] = g
}

func TestApprovingAStaleGrantReapprovesIt(t *testing.T) {
	service, store := newService(t, false, fakeAccess{toolkits: true, credentials: true})
	ctx := context.Background()
	v, _ := service.Propose(ctx, ProposeRequest{ProjectID: proj, CallerID: app(2), CalleeID: app(1), CalleeVersionID: ver5, EdgeKind: dg.EdgeAgentTool, Actor: objectids.UserIDFromTestNumber(7)})
	staleGrant(store, v.Grant.ID)
	got, err := service.Approve(ctx, proj, app(2), v.Grant.ID, objectids.UserIDFromTestNumber(7), nil)
	if err != nil || got.Grant.State != dg.StateApproved || store.reapproved != 1 || store.approved != 0 {
		t.Fatalf("re-approve: %+v %v (reapproved %d)", got, err, store.reapproved)
	}
}

func TestAStaleGovernedGrantIsReapprovedThroughAChangeRequest(t *testing.T) {
	service, store := newService(t, true, fakeAccess{toolkits: true, credentials: true})
	ctx := context.Background()
	v, _ := service.Propose(ctx, ProposeRequest{ProjectID: proj, CallerID: app(2), CalleeID: app(1), CalleeVersionID: ver5, EdgeKind: dg.EdgeAgentTool, Actor: objectids.UserIDFromTestNumber(7)})
	staleGrant(store, v.Grant.ID)
	if _, err := service.Approve(ctx, proj, app(2), v.Grant.ID, objectids.UserIDFromTestNumber(8), nil); !errors.Is(err, dg.ErrGoverned) || store.requested != 1 || store.reapproved != 0 {
		t.Fatalf("a governed re-approval goes through a change request: %v (requested %d)", err, store.requested)
	}
}

func TestListRunsTheDriftCheckFirst(t *testing.T) {
	service, _ := newService(t, false, fakeAccess{toolkits: true})
	var checked []objectids.ApplicationID
	service.WithDriftCheck(func(_ context.Context, _ objectids.ProjectID, caller objectids.ApplicationID) {
		checked = append(checked, caller)
	})
	if _, err := service.List(context.Background(), proj, app(2), false); err != nil || len(checked) != 1 || checked[0] != app(2) {
		t.Fatalf("list must check the caller's edges first: %v %v", checked, err)
	}
}

func TestApprovalLeavesOutWhatTheApproverDoesNotHold(t *testing.T) {
	service, _ := newService(t, false, fakeAccess{toolkits: true}) // no credential
	ctx := context.Background()
	v, _ := service.Propose(ctx, ProposeRequest{ProjectID: proj, CallerID: app(2), CalleeID: app(1), CalleeVersionID: ver5, EdgeKind: dg.EdgeSubAgent, Actor: objectids.UserIDFromTestNumber(7)})
	// Without the credential the toolkit leaves too: nothing is left to approve.
	if _, err := service.Approve(ctx, proj, app(2), v.Grant.ID, objectids.UserIDFromTestNumber(8), nil); !errors.Is(err, dg.ErrNothingToApprove) {
		t.Fatalf("approver without the credential: %v", err)
	}
}

func TestPreviewSplitsByAccessAndWalksTheClosure(t *testing.T) {
	service, store := newService(t, false, fakeAccess{toolkits: true})
	// Agent1 already has an approved grant to Agent2: the closure of Agent1 reaches it.
	store.grants[objectids.V4FromTestNumber[objectids.ObjectID](5)] = dg.Grant{ID: objectids.V4FromTestNumber[objectids.ObjectID](5), ProjectID: proj, Edge: dg.Edge{CallerEntityID: app(1), CalleeEntityID: app(2), Kind: dg.EdgeAgentTool},
		State: dg.StateApproved, GrantSet: dg.GrantSet{EgressHosts: []string{"x.test"}}}
	p, err := service.Preview(context.Background(), PreviewRequest{ProjectID: proj, CallerID: app(2), CalleeID: app(1), CalleeVersionID: ver5, EdgeKind: dg.EdgeSubAgent, Actor: objectids.UserIDFromTestNumber(8)})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 3 || len(p.Withheld) != 3 || len(p.Approvable) != 0 { // no credential: the toolkit cannot run without it, so all three stay out
		t.Fatalf("preview: items %v approvable %v withheld %v", p.Items, p.Approvable, p.Withheld)
	}
	if len(p.Closure) != 2 || p.Closure[1].ApplicationID != app(2) || p.Closure[1].Depth != 1 {
		t.Fatalf("closure: %+v", p.Closure)
	}
}
