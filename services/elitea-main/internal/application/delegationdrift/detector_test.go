package delegationdrift

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

func app(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }

func ver(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

func tools(names ...string) dg.GrantSet {
	return dg.GrantSet{Toolkits: []dg.ToolkitGrant{{Key: "toolkit:00000000-0000-0000-0000-000000000001", Tools: dg.Tools{Mode: dg.ToolsOnly, Names: names}}}}
}

type fakeStore struct {
	tracked []dg.Tracked
	applied []dg.Verdict
	closure []dg.Closure
	below   map[objectids.ApplicationID][]dg.Grant
}

func (f *fakeStore) ListTracked(context.Context, objectids.ProjectID, []objectids.ApplicationID, objectids.ApplicationID) ([]dg.Tracked, error) {
	return f.tracked, nil
}

func (f *fakeStore) ApplyDrift(_ context.Context, _ objectids.ProjectID, id objectids.ObjectID, _ dg.State, v dg.Verdict, closure dg.Closure) (dg.DriftApplied, error) {
	f.applied = append(f.applied, v)
	f.closure = append(f.closure, closure)
	return dg.DriftApplied{Grant: dg.Grant{ID: id}, Changed: true, NotifiedStale: 2}, nil
}

func (f *fakeStore) ConsumableFromCallers(_ context.Context, _ objectids.ProjectID, callers []objectids.ApplicationID) ([]dg.Grant, error) {
	var out []dg.Grant
	for _, caller := range callers {
		out = append(out, f.below[caller]...)
	}
	return out, nil
}

type fakeCallees struct {
	sets     map[objectids.ApplicationVersionID]dg.GrantSet
	attached []objectids.ApplicationVersionID
}

func (f fakeCallees) Snapshot(_ context.Context, _ objectids.ProjectID, app objectids.ApplicationID, version objectids.ApplicationVersionID) (dg.Callee, error) {
	set, ok := f.sets[version]
	if !ok {
		return dg.Callee{}, dg.ErrCalleeNotFound
	}
	return dg.Callee{ApplicationID: app, VersionID: version, Set: set}, nil
}

func (f fakeCallees) AttachedVersions(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationID) ([]objectids.ApplicationVersionID, error) {
	return f.attached, nil
}

func approved(requested dg.GrantSet) dg.Tracked {
	return dg.Tracked{
		Grant: dg.Grant{
			ID: objectids.V4FromTestNumber[objectids.ObjectID](1), State: dg.StateApproved, CalleeVersionID: ver(5), RequestedSet: requested.Normalize(), GrantSet: requested.Normalize(),
			Edge: dg.Edge{CallerEntityID: app(2), CalleeEntityID: app(1), Kind: dg.EdgeAgentTool},
		},
		Closure: dg.Closure{},
	}
}

func run(t *testing.T, store *fakeStore, callees fakeCallees) Result {
	t.Helper()
	detector, err := New(store, callees)
	if err != nil {
		t.Fatal(err)
	}
	result, err := detector.CheckProject(context.Background(), objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestAWiderCalleeVersionMarksTheGrantStale(t *testing.T) {
	store := &fakeStore{tracked: []dg.Tracked{approved(tools("read"))}}
	result := run(t, store, fakeCallees{sets: map[objectids.ApplicationVersionID]dg.GrantSet{ver(7): tools("read", "write")}, attached: []objectids.ApplicationVersionID{ver(7)}})
	if result.Stale != 1 || result.Notified != 2 || len(store.applied) != 1 || store.applied[0].Action != dg.DriftMarkStale {
		t.Fatalf("result %+v applied %+v", result, store.applied)
	}
	if store.applied[0].Drift.CalleeVersionID != ver(7) {
		t.Fatalf("the drift names the version it was read from: %+v", store.applied[0])
	}
}

func TestTheSameOrASmallerSetNeedsNothing(t *testing.T) {
	for name, current := range map[string]dg.GrantSet{"same": tools("read"), "smaller": tools()} {
		store := &fakeStore{tracked: []dg.Tracked{approved(tools("read"))}}
		result := run(t, store, fakeCallees{sets: map[objectids.ApplicationVersionID]dg.GrantSet{ver(7): current}, attached: []objectids.ApplicationVersionID{ver(7)}})
		if result.Stale != 0 || len(store.applied) != 0 {
			t.Fatalf("%s: result %+v applied %+v", name, result, store.applied)
		}
	}
}

func TestTheWidestAttachedVersionDecides(t *testing.T) {
	store := &fakeStore{tracked: []dg.Tracked{approved(tools("read"))}}
	run(t, store, fakeCallees{
		sets:     map[objectids.ApplicationVersionID]dg.GrantSet{ver(7): tools("read"), ver(8): tools("read", "delete")},
		attached: []objectids.ApplicationVersionID{ver(7), ver(8)},
	})
	if len(store.applied) != 1 || store.applied[0].Action != dg.DriftMarkStale || store.applied[0].Drift.CalleeVersionID != ver(8) {
		t.Fatalf("applied %+v", store.applied)
	}
}

func TestAnEdgeWithNoToolRowReadsTheGrantsVersion(t *testing.T) {
	store := &fakeStore{tracked: []dg.Tracked{approved(tools("read"))}}
	run(t, store, fakeCallees{sets: map[objectids.ApplicationVersionID]dg.GrantSet{ver(5): tools("read", "write")}})
	if len(store.applied) != 1 || store.applied[0].Drift.CalleeVersionID != ver(5) {
		t.Fatalf("applied %+v", store.applied)
	}
}

func TestAStaleGrantComesBackWhenTheCalleeIsWithinIt(t *testing.T) {
	tracked := approved(tools("read"))
	tracked.Grant.State = dg.StateStale
	tracked.Drift = &dg.Drift{Digest: "x"}
	store := &fakeStore{tracked: []dg.Tracked{tracked}}
	result := run(t, store, fakeCallees{sets: map[objectids.ApplicationVersionID]dg.GrantSet{ver(7): tools("read")}, attached: []objectids.ApplicationVersionID{ver(7)}})
	if result.Restored != 1 || store.applied[0].Action != dg.DriftRestore {
		t.Fatalf("result %+v applied %+v", result, store.applied)
	}
}

func TestClosureGrowthIsRecordedWithoutAStateChange(t *testing.T) {
	tracked := approved(tools("read"))
	tracked.Closure = dg.Closure{app(3): "a"}
	store := &fakeStore{tracked: []dg.Tracked{tracked}, below: map[objectids.ApplicationID][]dg.Grant{
		app(1): {{Edge: dg.Edge{CallerEntityID: app(1), CalleeEntityID: app(3)}, Digest: "a"}, {Edge: dg.Edge{CallerEntityID: app(1), CalleeEntityID: app(4)}, Digest: "b"}},
	}}
	result := run(t, store, fakeCallees{sets: map[objectids.ApplicationVersionID]dg.GrantSet{ver(7): tools("read")}, attached: []objectids.ApplicationVersionID{ver(7)}})
	if result.Stale != 0 || len(store.applied) != 1 || store.applied[0].Action != dg.DriftNone || len(store.closure[0]) != 2 {
		t.Fatalf("result %+v applied %+v closure %+v", result, store.applied, store.closure)
	}
}

func TestAnUnchangedEdgeWritesNothing(t *testing.T) {
	tracked := approved(tools("read"))
	store := &fakeStore{tracked: []dg.Tracked{tracked}}
	run(t, store, fakeCallees{sets: map[objectids.ApplicationVersionID]dg.GrantSet{ver(7): tools("read")}, attached: []objectids.ApplicationVersionID{ver(7)}})
	if len(store.applied) != 0 {
		t.Fatalf("a check that finds nothing must not write: %+v", store.applied)
	}
}

func TestADeletedCalleeVersionIsSkipped(t *testing.T) {
	store := &fakeStore{tracked: []dg.Tracked{approved(tools("read"))}}
	result := run(t, store, fakeCallees{sets: map[objectids.ApplicationVersionID]dg.GrantSet{}, attached: []objectids.ApplicationVersionID{ver(7)}})
	if result.Stale != 0 || len(store.applied) != 0 {
		t.Fatalf("result %+v applied %+v", result, store.applied)
	}
}
