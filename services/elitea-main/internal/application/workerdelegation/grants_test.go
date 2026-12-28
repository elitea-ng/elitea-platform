package workerdelegation

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"testing"

	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type grantSourceStub struct {
	byCaller map[objectids.ApplicationID][]dg.Grant
	calls    int
}

func (s *grantSourceStub) ConsumableFromCallers(_ context.Context, _ objectids.ProjectID, callers []objectids.ApplicationID) ([]dg.Grant, error) {
	s.calls++
	var out []dg.Grant
	for _, caller := range callers {
		out = append(out, s.byCaller[caller]...)
	}
	return out, nil
}

// approved is an approved grant of the edge between two saved agents, which
// the fixtures name by number.
func approved(id, caller, callee uint64, set dg.GrantSet) dg.Grant {
	return dg.Grant{ID: gid(id), Edge: dg.Edge{CallerEntityID: aid(caller), CalleeEntityID: aid(callee), Kind: dg.EdgeAgentTool},
		State: dg.StateApproved, GrantSet: set, Digest: set.Digest()}
}

func git() dg.GrantSet {
	return dg.GrantSet{Toolkits: []dg.ToolkitGrant{{Key: "toolkit:7", Tools: dg.Tools{Mode: dg.ToolsAllExcept}}}}
}

// With the switch off (the default) no grant is read or sent: the command is
// unchanged byte for byte, so delegation behaves as before grants.
func TestTheGrantSwitchIsOffByDefault(t *testing.T) {
	t.Parallel()
	source := &grantSourceStub{byCaller: map[objectids.ApplicationID][]dg.Grant{aid(5): {approved(1, 5, 6, git())}}}
	r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(5)+`}`), nil)
	r.WithGrants(source, false)
	policy, err := r.WorkerDelegationPolicy(context.Background(), agentCommand())
	if err != nil || policy != nil || source.calls != 0 {
		t.Fatalf("policy = %v err = %v reads = %d; want nil, nil, 0", policy, err, source.calls)
	}
}

// With it on, the closure of the root is sent: the root's edges, then the
// edges below each callee, once per agent, and a policy is built even when the
// section was never saved.
func TestTheClosureOfTheRootIsSent(t *testing.T) {
	t.Parallel()
	source := &grantSourceStub{byCaller: map[objectids.ApplicationID][]dg.Grant{
		aid(5): {approved(1, 5, 6, git())},
		aid(6): {approved(2, 6, 7, git()), approved(3, 6, 5, git())}, // 6 -> 5 is a cycle back to the root
		aid(9): {approved(4, 9, 10, git())},                          // not reachable from 5
	}}
	r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(5)+`}`), nil)
	r.WithGrants(source, true)
	policy, err := r.WorkerDelegationPolicy(context.Background(), agentCommand())
	if err != nil || policy == nil {
		t.Fatalf("policy = %v err = %v", policy, err)
	}
	if !policy.GetGrantsEnforced() || policy.GetRootApplicationId() != aid(5).String() {
		t.Fatalf("switch/root: %+v", policy)
	}
	var ids []string
	for _, grant := range policy.GetGrants() {
		ids = append(ids, grant.GetGrantId())
		if grant.GetDigest() != git().Digest() || grant.GetGrantSet() != string(git().Canonical()) || grant.GetEdgeKind() != "agent_tool" {
			t.Fatalf("grant message: %+v", grant)
		}
	}
	if len(ids) != 3 || ids[0] != gid(1).String() || ids[1] != gid(2).String() || ids[2] != gid(3).String() {
		t.Fatalf("grant ids = %v, want the edges below 5 and 6 (1, 2, 3), none below 9", ids)
	}
}

// A run with no saved root (an ad hoc conversation) leaves the command as it
// was. A root with no grant still carries its id and the switch, so the worker
// names the calling agent on the edge of a refusal (the chat notice's
// `caller_id`, which Review delegation and its deep links need).
func TestNoRootLeavesTheCommandAloneAndARootWithNoGrantStillNamesItself(t *testing.T) {
	t.Parallel()
	source := &grantSourceStub{byCaller: map[objectids.ApplicationID][]dg.Grant{}}
	adhoc, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"instructions":"x"}`), nil)
	adhoc.WithGrants(source, true)
	if policy, err := adhoc.WorkerDelegationPolicy(context.Background(), agentCommand()); err != nil || policy != nil || source.calls != 0 {
		t.Fatalf("ad hoc: %v %v %d", policy, err, source.calls)
	}
	rooted, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(5)+`}`), nil)
	rooted.WithGrants(source, true)
	policy, err := rooted.WorkerDelegationPolicy(context.Background(), agentCommand())
	if err != nil || policy == nil || policy.GetRootApplicationId() != aid(5).String() || !policy.GetGrantsEnforced() || len(policy.GetGrants()) != 0 {
		t.Fatalf("a root with no grants must still name itself: %v %v", policy, err)
	}
}

// A saved section keeps its values and gains the grants.
func TestASavedSectionKeepsItsValuesAndGainsTheGrants(t *testing.T) {
	t.Parallel()
	source := &grantSourceStub{byCaller: map[objectids.ApplicationID][]dg.Grant{aid(5): {approved(1, 5, 6, git())}}}
	r, _ := resolver(t, savedDefaults(), agentInput(t, `{"id":`+aj(5)+`}`), nil)
	r.WithGrants(source, true)
	policy, err := r.WorkerDelegationPolicy(context.Background(), agentCommand())
	if err != nil || policy == nil || policy.GetMaxDepth() != 6 || len(policy.GetGrants()) != 1 {
		t.Fatalf("policy = %v err = %v", policy, err)
	}
}

// FU-359: both a pipeline root and an ordinary agent root whose grants are all
// still pending (0 consumable grants) still carry root_application_id and
// grants_enforced, with default unsaved settings or saved settings + principal
// bound, so a refusal notice names caller_id for Review delegation.
func TestPendingOnlyGrantsPopulateRootApplicationIDForPipelineAndOrdinaryRoots(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		application string
		wantRootID  uint64
		settings    platformconfig.DelegationSettings
		withBound   bool
	}{
		{
			name:        "pipeline root with default settings",
			application: `{"id":` + aj(174) + `,"version_id":` + vj(1) + `,"version_details":{"agent_type":"pipeline","tools":[]}}`,
			wantRootID:  174,
			settings:    platformconfig.DefaultDelegationSettings(),
		},
		{
			name:        "pipeline root with saved settings and principal bound",
			application: `{"id":` + aj(174) + `,"version_id":` + vj(1) + `,"version_details":{"agent_type":"pipeline","tools":[]}}`,
			wantRootID:  174,
			settings:    boundedSettings(),
			withBound:   true,
		},
		{
			name:        "ordinary root with default settings",
			application: `{"id":` + aj(175) + `,"version_id":` + vj(2) + `,"version_details":{"agent_type":"agent","tools":[]}}`,
			wantRootID:  175,
			settings:    platformconfig.DefaultDelegationSettings(),
		},
		{
			name:        "ordinary root with saved settings and principal bound",
			application: `{"id":` + aj(175) + `,"version_id":` + vj(2) + `,"version_details":{"agent_type":"agent","tools":[]}}`,
			wantRootID:  175,
			settings:    boundedSettings(),
			withBound:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := &grantSourceStub{byCaller: map[objectids.ApplicationID][]dg.Grant{}}
			r, _ := resolver(t, tc.settings, agentInput(t, tc.application), nil)
			if tc.withBound {
				r.WithPrincipalBound(&principalStub{
					principal: Principal{UserID: objectids.UserIDFromTestNumber(7)},
					reachable: []objectids.ToolkitID{tid(100)},
				})
			}
			r.WithGrants(source, true)
			policy, err := r.WorkerDelegationPolicy(context.Background(), agentCommand())
			if err != nil || policy == nil {
				t.Fatalf("policy = %v err = %v", policy, err)
			}
			if !policy.GetGrantsEnforced() || policy.GetRootApplicationId() != aid(tc.wantRootID).String() || len(policy.GetGrants()) != 0 {
				t.Fatalf("got enforced=%v root=%s grants=%d; want true, %s, 0",
					policy.GetGrantsEnforced(), policy.GetRootApplicationId(), len(policy.GetGrants()), aid(tc.wantRootID))
			}
			if source.calls != 1 {
				t.Fatalf("grant reads = %d, want 1", source.calls)
			}
			if tc.withBound && (policy.GetPrincipalBound() == nil || !policy.GetPrincipalBound().GetBounded()) {
				t.Fatalf("principal bound lost: %+v", policy.GetPrincipalBound())
			}
		})
	}
}

// Negative cases: switch off (even with saved settings), a root that is no GUID,
// or invalid project id must not stamp root_application_id or grants_enforced.
func TestGrantsEnforcementNegativeCasesDoNotPopulateRootApplicationID(t *testing.T) {
	t.Parallel()
	t.Run("switch off with saved settings", func(t *testing.T) {
		t.Parallel()
		source := &grantSourceStub{byCaller: map[objectids.ApplicationID][]dg.Grant{}}
		r, _ := resolver(t, savedDefaults(), agentInput(t, `{"id":`+aj(174)+`,"version_details":{"agent_type":"pipeline"}}`), nil)
		r.WithGrants(source, false)
		policy, err := r.WorkerDelegationPolicy(context.Background(), agentCommand())
		if err != nil || policy == nil {
			t.Fatalf("policy = %v err = %v", policy, err)
		}
		if policy.GetGrantsEnforced() || policy.GetRootApplicationId() != "" || source.calls != 0 {
			t.Fatalf("switch off must leave root/enforced unset: enforced=%v root=%s reads=%d",
				policy.GetGrantsEnforced(), policy.GetRootApplicationId(), source.calls)
		}
	})

	for _, raw := range []string{`{"id":0}`, `{"id":5}`, `{"id":"5"}`, `{"id":"` + objectids.ApplicationID{}.String() + `"}`, `{"version_details":{"agent_type":"pipeline"}}`} {
		t.Run("invalid root "+raw, func(t *testing.T) {
			t.Parallel()
			source := &grantSourceStub{byCaller: map[objectids.ApplicationID][]dg.Grant{}}
			r, _ := resolver(t, savedDefaults(), agentInput(t, raw), nil)
			r.WithGrants(source, true)
			policy, err := r.WorkerDelegationPolicy(context.Background(), agentCommand())
			if err != nil || policy == nil {
				t.Fatalf("policy = %v err = %v", policy, err)
			}
			if policy.GetGrantsEnforced() || policy.GetRootApplicationId() != "" || source.calls != 0 {
				t.Fatalf("invalid root must not stamp grants: enforced=%v root=%s reads=%d",
					policy.GetGrantsEnforced(), policy.GetRootApplicationId(), source.calls)
			}
		})
	}

	t.Run("invalid project id", func(t *testing.T) {
		t.Parallel()
		source := &grantSourceStub{byCaller: map[objectids.ApplicationID][]dg.Grant{}}
		r, _ := resolver(t, savedDefaults(), agentInput(t, `{"id":`+aj(174)+`}`), nil)
		r.WithGrants(source, true)
		cmd := agentCommand()
		cmd.ResourceProjectId = "17"
		policy, err := r.WorkerDelegationPolicy(context.Background(), cmd)
		if err != nil || policy == nil {
			t.Fatalf("policy = %v err = %v", policy, err)
		}
		if policy.GetGrantsEnforced() || policy.GetRootApplicationId() != "" || source.calls != 0 {
			t.Fatalf("invalid project must not stamp grants: enforced=%v root=%s reads=%d",
				policy.GetGrantsEnforced(), policy.GetRootApplicationId(), source.calls)
		}
	})
}

type graphGrantSourceStub struct {
	grantSourceStub
	edgesByProject map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID
	edgeCalls      int
	edgeErr        error
}

func (s *graphGrantSourceStub) ReachableApplicationCallees(_ context.Context, projectID objectids.ProjectID, callers []objectids.ApplicationID) (map[objectids.ApplicationID][]objectids.ApplicationID, error) {
	s.edgeCalls++
	if s.edgeErr != nil {
		return nil, s.edgeErr
	}
	byCaller := s.edgesByProject[projectID]
	out := make(map[objectids.ApplicationID][]objectids.ApplicationID, len(callers))
	for _, caller := range callers {
		if callees := byCaller[caller]; len(callees) > 0 {
			out[caller] = slices.Clone(callees)
		}
	}
	return out, nil
}

func collectGrantIDs(t *testing.T, r *Resolver) []string {
	t.Helper()
	policy, err := r.WorkerDelegationPolicy(context.Background(), agentCommand())
	if err != nil || policy == nil {
		t.Fatalf("WorkerDelegationPolicy: policy=%v err=%v", policy, err)
	}
	ids := make([]string, 0, len(policy.GetGrants()))
	for _, g := range policy.GetGrants() {
		ids = append(ids, g.GetGrantId())
	}
	return ids
}

// 3-hop closure traversal must not stop when hop 1 (root -> intermediate) or
// hop 2 (intermediate -> sub-intermediate) carries no approved grant of its own.
func TestClosureGrantsWalksThreeHopGraphWithoutHop1Grant(t *testing.T) {
	t.Parallel()

	t.Run("3-hop graph via CompositionEdgeSource auto-wired through WithGrants", func(t *testing.T) {
		t.Parallel()
		// 10 -> 20 (no grant), 20 -> 30 (no grant), 30 -> 40 (approved grant 300),
		// plus unreachable 90 -> 91 (approved grant 900).
		source := &graphGrantSourceStub{
			grantSourceStub: grantSourceStub{
				byCaller: map[objectids.ApplicationID][]dg.Grant{
					aid(30): {approved(300, 30, 40, git())},
					aid(90): {approved(900, 90, 91, git())},
				},
			},
			edgesByProject: map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID{
				pid(17): {
					aid(10): {aid(20)},
					aid(20): {aid(30)},
					aid(30): {aid(40)},
				},
			},
		}
		r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(10)+`}`), nil)
		r.WithGrants(source, true)
		ids := collectGrantIDs(t, r)
		if !slices.Equal(ids, []string{gid(300).String()}) {
			t.Fatalf("3-hop grant ids = %v, want [300]", ids)
		}
	})

	t.Run("hop 2 and hop 3 both hold approved grants while hop 1 has none", func(t *testing.T) {
		t.Parallel()
		source := &graphGrantSourceStub{
			grantSourceStub: grantSourceStub{
				byCaller: map[objectids.ApplicationID][]dg.Grant{
					aid(20): {approved(200, 20, 30, git())},
					aid(30): {approved(300, 30, 40, git())},
				},
			},
			edgesByProject: map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID{
				pid(17): {
					aid(10): {aid(20)},
					aid(20): {aid(30)},
					aid(30): {aid(40)},
				},
			},
		}
		r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(10)+`}`), nil)
		r.WithGrants(source, true)
		ids := collectGrantIDs(t, r)
		if !slices.Equal(ids, []string{gid(200).String(), gid(300).String()}) {
			t.Fatalf("hop2+hop3 grant ids = %v, want [200 300]", ids)
		}
	})

	t.Run("frozen input tools seed hop 1 without DB edge row", func(t *testing.T) {
		t.Parallel()
		source := &graphGrantSourceStub{
			grantSourceStub: grantSourceStub{
				byCaller: map[objectids.ApplicationID][]dg.Grant{
					aid(30): {approved(301, 30, 40, git())},
				},
			},
			edgesByProject: map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID{
				pid(17): {
					aid(20): {aid(30)},
				},
			},
		}
		input := agentInput(t, `{"id":`+aj(10)+`,"version_details":{"tools":[{"type":"application","project_id":`+pj(17)+`,"settings":{"project_id":`+pj(17)+`,"application_id":`+aj(20)+`}}]}}`)
		r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), input, nil)
		r.WithGrants(source, true)
		ids := collectGrantIDs(t, r)
		if !slices.Equal(ids, []string{gid(301).String()}) {
			t.Fatalf("frozen-input seeded 3-hop grant ids = %v, want [301]", ids)
		}
	})
}

func TestClosureGrantsHandlesCyclesWithoutLoopingOrDuplicates(t *testing.T) {
	t.Parallel()
	// Cycle: 1 -> 2 (no grant), 2 -> 2 (self-loop), 2 -> 3 (no grant), 3 -> 1 (grant 31), 3 -> 2 (grant 32).
	source := &graphGrantSourceStub{
		grantSourceStub: grantSourceStub{
			byCaller: map[objectids.ApplicationID][]dg.Grant{
				aid(3): {approved(31, 3, 1, git()), approved(32, 3, 2, git())},
			},
		},
		edgesByProject: map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID{
			pid(17): {
				aid(1): {aid(2)},
				aid(2): {aid(2), aid(3)},
				aid(3): {aid(1), aid(2)},
			},
		},
	}
	r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(1)+`}`), nil)
	r.WithGrants(source, true)
	ids := collectGrantIDs(t, r)
	if !slices.Equal(ids, []string{gid(31).String(), gid(32).String()}) {
		t.Fatalf("cycle grant ids = %v, want [31 32]", ids)
	}
	if source.calls > 4 {
		t.Fatalf("cycle traversal did not terminate promptly: grant calls = %d", source.calls)
	}
}

func TestClosureGrantsEnforcesDepthAndNodeBounds(t *testing.T) {
	t.Parallel()

	t.Run("depth bound includes hop MaxGrantClosureDepth and excludes hop MaxGrantClosureDepth+1", func(t *testing.T) {
		t.Parallel()
		edges := map[objectids.ApplicationID][]objectids.ApplicationID{}
		// Chain 1 -> 2 -> ... -> 18 (17 hops).
		for node := uint64(1); node <= uint64(MaxGrantClosureDepth+2); node++ {
			edges[aid(node)] = []objectids.ApplicationID{aid(node + 1)}
		}
		// Grant at depth 15 (16th hop: 16 -> 17) must be included;
		// grant at depth 16 (17th hop: 17 -> 18) must be excluded.
		lastAllowedCaller := uint64(MaxGrantClosureDepth)
		overDepthCaller := uint64(MaxGrantClosureDepth + 1)
		source := &graphGrantSourceStub{
			grantSourceStub: grantSourceStub{
				byCaller: map[objectids.ApplicationID][]dg.Grant{
					aid(lastAllowedCaller): {approved(1600, lastAllowedCaller, lastAllowedCaller+1, git())},
					aid(overDepthCaller):   {approved(1700, overDepthCaller, overDepthCaller+1, git())},
				},
			},
			edgesByProject: map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID{pid(17): edges},
		}
		r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(1)+`}`), nil)
		r.WithGrants(source, true)
		ids := collectGrantIDs(t, r)
		if !slices.Equal(ids, []string{gid(1600).String()}) {
			t.Fatalf("depth bound grant ids = %v, want [1600]", ids)
		}
	})

	t.Run("node bound caps visited applications at MaxGrantClosureNodes", func(t *testing.T) {
		t.Parallel()
		// Root 1 attaches 2..(MaxGrantClosureNodes + 5).
		// Nodes 2..MaxGrantClosureNodes fit in the 256-node budget (root + 255 callees).
		// Node MaxGrantClosureNodes+1 exceeds the node budget and its outgoing grant is not loaded.
		callees := make([]objectids.ApplicationID, 0, MaxGrantClosureNodes+4)
		for id := uint64(2); id <= uint64(MaxGrantClosureNodes+5); id++ {
			callees = append(callees, aid(id))
		}
		insideNode := uint64(MaxGrantClosureNodes)
		outsideNode := uint64(MaxGrantClosureNodes + 1)
		source := &graphGrantSourceStub{
			grantSourceStub: grantSourceStub{
				byCaller: map[objectids.ApplicationID][]dg.Grant{
					aid(insideNode):  {approved(7001, insideNode, 9001, git())},
					aid(outsideNode): {approved(7002, outsideNode, 9002, git())},
				},
			},
			edgesByProject: map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID{
				pid(17): {aid(1): callees},
			},
		}
		r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(1)+`}`), nil)
		r.WithGrants(source, true)
		ids := collectGrantIDs(t, r)
		if !slices.Equal(ids, []string{gid(7001).String()}) {
			t.Fatalf("node bound grant ids = %v, want [7001]", ids)
		}
	})
}

func TestClosureGrantsEnforcesForeignProjectBoundaries(t *testing.T) {
	t.Parallel()

	// Root in project 17 references:
	// - foreign project 99 at top level -> ignored
	// - foreign project 99 in settings -> ignored
	// - the number 17, string "17", float 17.0, zero 0 -> ignored (only the GUID counts)
	// - canonical project 17 -> app 20 -> followed
	// Plus grant source returns one foreign-project grant (project 99, 20 -> 88)
	// and one same-project grant (project 17, 20 -> 30).
	foreignGrant := approved(888, 20, 88, git())
	foreignGrant.ProjectID = pid(99)
	sameProjectGrant := approved(333, 20, 30, git())
	sameProjectGrant.ProjectID = pid(17)
	deeperFromForeign := approved(889, 88, 89, git())
	deeperFromForeign.ProjectID = pid(17)

	source := &graphGrantSourceStub{
		grantSourceStub: grantSourceStub{
			byCaller: map[objectids.ApplicationID][]dg.Grant{
				aid(20): {foreignGrant, sameProjectGrant},
				aid(50): {approved(500, 50, 51, git())},
				aid(52): {approved(502, 52, 53, git())},
				aid(54): {approved(504, 54, 55, git())},
				aid(56): {approved(506, 56, 57, git())},
				aid(58): {approved(508, 58, 59, git())},
				aid(60): {approved(600, 60, 61, git())},
				aid(88): {deeperFromForeign},
			},
		},
		edgesByProject: map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID{
			// Foreign project edges must never be queried for project 17.
			pid(99): {aid(10): {aid(50)}},
		},
	}
	input := agentInput(t, `{"id":`+aj(10)+`,"version_details":{"tools":[
		{"type":"application","project_id":`+pj(99)+`,"settings":{"application_id":`+aj(50)+`}},
		{"type":"application","project_id":`+pj(17)+`,"settings":{"project_id":`+pj(99)+`,"application_id":`+aj(52)+`}},
		{"type":"application","project_id":"17","settings":{"application_id":`+aj(54)+`}},
		{"type":"application","project_id":17.0,"settings":{"application_id":`+aj(56)+`}},
		{"type":"application","project_id":17,"settings":{"application_id":`+aj(60)+`}},
		{"type":"application","project_id":0,"settings":{"application_id":`+aj(58)+`}},
		{"type":"application","project_id":`+pj(17)+`,"settings":{"project_id":`+pj(17)+`,"application_id":`+aj(20)+`}}
	]}}`)
	r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), input, nil)
	r.WithGrants(source, true)
	ids := collectGrantIDs(t, r)
	if !slices.Equal(ids, []string{gid(333).String()}) {
		t.Fatalf("foreign-project boundary grant ids = %v, want [333]", ids)
	}
}

func TestClosureGrantsEnforcesMaxGrantEdgesAndPropagatesEdgeErrors(t *testing.T) {
	t.Parallel()

	t.Run("truncates deterministically at MaxGrantEdges across multi-hop graph", func(t *testing.T) {
		t.Parallel()
		hop2Grants := make([]dg.Grant, 0, MaxGrantEdges+10)
		for i := int64(1); i <= int64(MaxGrantEdges+10); i++ {
			hop2Grants = append(hop2Grants, approved(uint64(1000+i), 20, uint64(2000+i), git()))
		}
		source := &graphGrantSourceStub{
			grantSourceStub: grantSourceStub{
				byCaller: map[objectids.ApplicationID][]dg.Grant{
					aid(20): hop2Grants,
				},
			},
			edgesByProject: map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID{
				pid(17): {aid(10): {aid(20)}},
			},
		}
		r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(10)+`}`), nil)
		r.WithGrants(source, true)
		ids := collectGrantIDs(t, r)
		if len(ids) != MaxGrantEdges {
			t.Fatalf("len(grants) = %d, want %d", len(ids), MaxGrantEdges)
		}
		if ids[0] != gid(1001).String() || ids[MaxGrantEdges-1] != gid(uint64(1000+MaxGrantEdges)).String() {
			t.Fatalf("unexpected truncation boundaries: first=%s last=%s", ids[0], ids[MaxGrantEdges-1])
		}
	})

	t.Run("composition edge read error fails closed", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("edge store down")
		source := &graphGrantSourceStub{edgeErr: boom}
		r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(10)+`}`), nil)
		r.WithGrants(source, true)
		if _, err := r.WorkerDelegationPolicy(context.Background(), agentCommand()); !errors.Is(err, boom) {
			t.Fatalf("edge error = %v, want %v", err, boom)
		}
	})

	t.Run("mixed edge kinds across 3-hop chain and non-consumable states filtered", func(t *testing.T) {
		t.Parallel()
		// 10 -> 20 (ungranted agent_tool), 20 -> 30 (approved pipeline_child),
		// 30 -> 40 (stale pipeline_node), plus non-consumable states (pending,
		// revoked, superseded, empty), non-positive ID, and unsolicited caller
		// 999 -> 1000 which must all be ignored.
		hop2 := dg.Grant{
			ID: objectids.V4FromTestNumber[objectids.ObjectID](210), ProjectID: pid(17), State: dg.StateApproved,
			Edge:     dg.Edge{CallerEntityID: aid(20), CalleeEntityID: aid(30), Kind: dg.EdgePipelineChild},
			GrantSet: git(), Digest: git().Digest(),
		}
		hop3 := dg.Grant{
			ID: objectids.V4FromTestNumber[objectids.ObjectID](310), ProjectID: pid(17), State: dg.StateStale,
			Edge:     dg.Edge{CallerEntityID: aid(30), CalleeEntityID: aid(40), Kind: dg.EdgePipelineNode},
			GrantSet: git(), Digest: git().Digest(),
		}
		pending := dg.Grant{
			ID: objectids.V4FromTestNumber[objectids.ObjectID](211), ProjectID: pid(17), State: dg.StatePending,
			Edge:     dg.Edge{CallerEntityID: aid(20), CalleeEntityID: aid(31), Kind: dg.EdgeAgentTool},
			GrantSet: git(), Digest: git().Digest(),
		}
		revoked := dg.Grant{
			ID: objectids.V4FromTestNumber[objectids.ObjectID](212), ProjectID: pid(17), State: dg.StateRevoked,
			Edge:     dg.Edge{CallerEntityID: aid(20), CalleeEntityID: aid(32), Kind: dg.EdgeAgentTool},
			GrantSet: git(), Digest: git().Digest(),
		}
		superseded := dg.Grant{
			ID: objectids.V4FromTestNumber[objectids.ObjectID](213), ProjectID: pid(17), State: dg.StateSuperseded,
			Edge:     dg.Edge{CallerEntityID: aid(20), CalleeEntityID: aid(33), Kind: dg.EdgeAgentTool},
			GrantSet: git(), Digest: git().Digest(),
		}
		zeroID := dg.Grant{
			ID: objectids.ObjectID{}, ProjectID: pid(17), State: dg.StateApproved,
			Edge:     dg.Edge{CallerEntityID: aid(20), CalleeEntityID: aid(34), Kind: dg.EdgeAgentTool},
			GrantSet: git(), Digest: git().Digest(),
		}
		unsolicitedCaller := dg.Grant{
			ID: objectids.V4FromTestNumber[objectids.ObjectID](999), ProjectID: pid(17), State: dg.StateApproved,
			Edge:     dg.Edge{CallerEntityID: aid(999), CalleeEntityID: aid(1000), Kind: dg.EdgeAgentTool},
			GrantSet: git(), Digest: git().Digest(),
		}
		source := &graphGrantSourceStub{
			grantSourceStub: grantSourceStub{
				byCaller: map[objectids.ApplicationID][]dg.Grant{
					aid(20): {hop2, pending, revoked, superseded, zeroID, unsolicitedCaller},
					aid(30): {hop3},
					aid(31): {approved(311, 31, 41, git())}, // unreachable because pending 20->31 filtered
					aid(32): {approved(312, 32, 42, git())}, // unreachable because revoked 20->32 filtered
				},
			},
			edgesByProject: map[objectids.ProjectID]map[objectids.ApplicationID][]objectids.ApplicationID{
				pid(17): {aid(10): {aid(20)}},
			},
		}
		r, _ := resolver(t, platformconfig.DefaultDelegationSettings(), agentInput(t, `{"id":`+aj(10)+`}`), nil)
		r.WithGrants(source, true)
		policy, err := r.WorkerDelegationPolicy(context.Background(), agentCommand())
		if err != nil || policy == nil {
			t.Fatalf("policy = %v err = %v", policy, err)
		}
		if len(policy.GetGrants()) != 2 {
			t.Fatalf("got %d grants (%+v), want 2", len(policy.GetGrants()), policy.GetGrants())
		}
		if policy.GetGrants()[0].GetGrantId() != gid(210).String() || policy.GetGrants()[0].GetEdgeKind() != string(dg.EdgePipelineChild) {
			t.Fatalf("hop2 grant = %+v", policy.GetGrants()[0])
		}
		if policy.GetGrants()[1].GetGrantId() != gid(310).String() || policy.GetGrants()[1].GetEdgeKind() != string(dg.EdgePipelineNode) {
			t.Fatalf("hop3 grant = %+v", policy.GetGrants()[1])
		}
	})
}
