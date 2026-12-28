package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmemory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

type stubNestedBatchSource struct {
	projectID  objectids.ProjectID
	nodes      map[nestedPair]nestedMemoryVersionNode
	retired    map[objectids.ApplicationID]bool
	hidden     map[objectids.ApplicationID]bool
	batchCalls int
	err        error
}

func (s *stubNestedBatchSource) deps() nestedMemoryTraversalDeps {
	return nestedMemoryTraversalDeps{
		readBatch: func(_ context.Context, projectID objectids.ProjectID, pairs []nestedPair) (map[nestedPair]nestedMemoryVersionNode, error) {
			s.batchCalls++
			if s.err != nil {
				return nil, s.err
			}
			if projectID != s.projectID {
				return nil, nil
			}
			out := make(map[nestedPair]nestedMemoryVersionNode, len(pairs))
			for _, p := range pairs {
				if node, ok := s.nodes[p]; ok {
					out[p] = node
				}
			}
			return out, nil
		},
		retiredIDs: func(_ context.Context, _ objectids.ProjectID, appIDs []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			out := map[objectids.ApplicationID]bool{}
			for _, id := range appIDs {
				if s.retired[id] {
					out[id] = true
				}
			}
			return out, nil
		},
		hiddenIDs: func(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, appIDs []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			out := map[objectids.ApplicationID]bool{}
			for _, id := range appIDs {
				if s.hidden[id] {
					out[id] = true
				}
			}
			return out, nil
		},
	}
}

func TestResolveReachableNestedVersionEnforcesCompositionDepthProjectAndCycles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source := &stubNestedBatchSource{
		projectID: objectids.ProjectIDFromTestNumber(7),
		nodes: map[nestedPair]nestedMemoryVersionNode{
			{objectids.ApplicationIDFromTestNumber(20), objectids.ApplicationVersionIDFromTestNumber(200)}: {
				ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(200), AgentType: "agent",
				Meta:  json.RawMessage(`{"memory":{"enabled":true,"write":"auto_attended"}}`),
				Tools: json.RawMessage(`[{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000030","application_version_id":"00000000-0000-0000-0000-000000000300"}}]`),
			},
			{objectids.ApplicationIDFromTestNumber(30), objectids.ApplicationVersionIDFromTestNumber(300)}: {
				ApplicationID: objectids.ApplicationIDFromTestNumber(30), VersionID: objectids.ApplicationVersionIDFromTestNumber(300), AgentType: "agent",
				Meta:  json.RawMessage(`{"memory":{"enabled":true,"write":"off"}}`),
				Tools: json.RawMessage(`[{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000020","application_version_id":"00000000-0000-0000-0000-000000000200"}}]`),
			},
			{objectids.ApplicationIDFromTestNumber(40), objectids.ApplicationVersionIDFromTestNumber(400)}: {
				ApplicationID: objectids.ApplicationIDFromTestNumber(40), VersionID: objectids.ApplicationVersionIDFromTestNumber(400), AgentType: "pipeline",
				Meta:  json.RawMessage(`{"memory":{"enabled":true,"write":"auto"}}`),
				Tools: json.RawMessage(`[{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000050","application_version_id":"00000000-0000-0000-0000-000000000500"}}]`),
			},
			{objectids.ApplicationIDFromTestNumber(50), objectids.ApplicationVersionIDFromTestNumber(500)}: {
				ApplicationID: objectids.ApplicationIDFromTestNumber(50), VersionID: objectids.ApplicationVersionIDFromTestNumber(500), AgentType: "agent",
				Meta: json.RawMessage(`{"memory":{"enabled":true,"write":"auto"}}`),
			},
			{objectids.ApplicationIDFromTestNumber(99), objectids.ApplicationVersionIDFromTestNumber(999)}: {
				ApplicationID: objectids.ApplicationIDFromTestNumber(99), VersionID: objectids.ApplicationVersionIDFromTestNumber(999), AgentType: "agent",
				Meta: json.RawMessage(`{"memory":{"enabled":true,"write":"auto"}}`),
			},
		},
	}
	rootInput := &runtimev1.AgentExecutionInputV1{
		Application: []byte(`{"id":"00000000-0000-0000-0000-000000000010","version_id":"00000000-0000-0000-0000-000000000100","version_details":{"tools":[
			{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000020","application_version_id":"00000000-0000-0000-0000-000000000200"}},
			{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000040","application_version_id":"00000000-0000-0000-0000-000000000400"}},
			{"type":"application","settings":{"project_id":"00000000-0000-0000-0000-000000000008","application_id":"00000000-0000-0000-0000-000000000099","application_version_id":"00000000-0000-0000-0000-000000000999"}},
			{"type":"application","settings":{"project_id":"7","application_id":"00000000-0000-0000-0000-000000000099","application_version_id":"00000000-0000-0000-0000-000000000999"}}
		]}}`),
	}

	// Depth 1 direct child is reachable, uses 1 batched DB read, and returns [root, child].
	source.batchCalls = 0
	meta, chain, err := resolveReachableNestedVersion(ctx, source.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(10), rootInput, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(200)}, 4)
	if err != nil {
		t.Fatalf("depth 1 reachable: %v", err)
	}
	if source.batchCalls != 1 {
		t.Fatalf("FU353-06 batch calls = %d, want 1", source.batchCalls)
	}
	if !slices.Equal(chain, []objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(10), objectids.ApplicationIDFromTestNumber(20)}) {
		t.Fatalf("depth 1 chain = %v, want [10 20]", chain)
	}
	settings, err := metaMemorySettings(meta)
	if err != nil || !settings.Enabled || settings.Write != agentmemory.WriteAutoAttended {
		t.Fatalf("depth 1 settings = %+v, %v", settings, err)
	}

	// Depth 2 grandchild through pipeline intermediate hop: allowed as target (agent_type=="agent"),
	// returns full ancestor chain [10, 40, 50] for risk-tier capping (FU353-02), and uses 2 batched reads (FU353-06).
	source.batchCalls = 0
	meta, chain, err = resolveReachableNestedVersion(ctx, source.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(10), rootInput, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(50), VersionID: objectids.ApplicationVersionIDFromTestNumber(500)}, 2)
	if err != nil {
		t.Fatalf("depth 2 via pipeline reachable: %v", err)
	}
	if source.batchCalls != 2 {
		t.Fatalf("FU353-06 depth-2 batch calls = %d, want 2", source.batchCalls)
	}
	if !slices.Equal(chain, []objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(10), objectids.ApplicationIDFromTestNumber(40), objectids.ApplicationIDFromTestNumber(50)}) {
		t.Fatalf("FU353-02 full ancestor chain = %v, want [10 40 50]", chain)
	}
	if settings, err = metaMemorySettings(meta); err != nil || settings.Write != agentmemory.WriteAuto {
		t.Fatalf("depth 2 settings = %+v, %v", settings, err)
	}

	// FU353-03: resolving a pipeline as the memory target fails closed (must be agent_type == "agent").
	if _, _, err := resolveReachableNestedVersion(ctx, source.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(10), rootInput, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(40), VersionID: objectids.ApplicationVersionIDFromTestNumber(400)}, 4); !errors.Is(err, storage.ErrContentUnauthorized) {
		t.Fatalf("FU353-03 pipeline target: want ErrContentUnauthorized, got %v", err)
	}

	// Depth 2 past maxDepth=1 fails closed.
	if _, _, err := resolveReachableNestedVersion(ctx, source.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(10), rootInput, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(30), VersionID: objectids.ApplicationVersionIDFromTestNumber(300)}, 1); !errors.Is(err, storage.ErrContentUnauthorized) {
		t.Fatalf("depth 2 past maxDepth=1: want ErrContentUnauthorized, got %v", err)
	}

	// Unreachable same-project target and foreign/string project_id references fail closed.
	for _, target := range []storage.AgentMemoryTarget{
		{ApplicationID: objectids.ApplicationIDFromTestNumber(99), VersionID: objectids.ApplicationVersionIDFromTestNumber(999)},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(201)},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(77), VersionID: objectids.ApplicationVersionIDFromTestNumber(777)},
	} {
		if _, _, err := resolveReachableNestedVersion(ctx, source.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(10), rootInput, target, 4); !errors.Is(err, storage.ErrContentUnauthorized) {
			t.Fatalf("target %+v: want ErrContentUnauthorized, got %v", target, err)
		}
	}

	// Ad-hoc root with instructions-only Application JSON reads from input.Tools.
	adhocInput := &runtimev1.AgentExecutionInputV1{
		Application: []byte(`{"instructions":"be concise"}`),
		Tools:       []byte(`[{"type":"application","project_id":"00000000-0000-0000-0000-000000000007","settings":{"application_id":"00000000-0000-0000-0000-000000000020","application_version_id":"00000000-0000-0000-0000-000000000200"}}]`),
	}
	if _, chain, err := resolveReachableNestedVersion(ctx, source.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(0), adhocInput, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(200)}, 4); err != nil || !slices.Equal(chain, []objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(20)}) {
		t.Fatalf("adhoc child reachable = %v, %v", chain, err)
	}

	// FU353-06: visiting more than maxNestedAgentMemoryVersions (64) fails closed.
	var manyTools []map[string]any
	manyNodes := make(map[nestedPair]nestedMemoryVersionNode, maxNestedAgentMemoryVersions+2)
	for i := int64(1); i <= maxNestedAgentMemoryVersions+1; i++ {
		manyTools = append(manyTools, map[string]any{
			"type":     "application",
			"settings": map[string]any{"application_id": i, "application_version_id": i},
		})
		manyNodes[nestedPair{objectids.ApplicationIDFromTestNumber(uint64(i)), objectids.ApplicationVersionIDFromTestNumber(uint64(i))}] = nestedMemoryVersionNode{ApplicationID: objectids.ApplicationIDFromTestNumber(uint64(i)), VersionID: objectids.ApplicationVersionIDFromTestNumber(uint64(i)), AgentType: "agent"}
	}
	rawMany, _ := json.Marshal(manyTools)
	overLimitInput := &runtimev1.AgentExecutionInputV1{
		Application: []byte(fmt.Sprintf(`{"id":"00000000-0000-0000-0000-000000001000","version_id":"00000000-0000-0000-0000-000000001000","version_details":{"tools":%s}}`, rawMany)),
	}
	overSource := &stubNestedBatchSource{projectID: objectids.ProjectIDFromTestNumber(7), nodes: manyNodes}
	if _, _, err := resolveReachableNestedVersion(ctx, overSource.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(1000), overLimitInput, storage.AgentMemoryTarget{
		ApplicationID: objectids.ApplicationIDFromTestNumber(maxNestedAgentMemoryVersions + 1), VersionID: objectids.ApplicationVersionIDFromTestNumber(maxNestedAgentMemoryVersions + 1),
	}, 4); !errors.Is(err, storage.ErrContentUnauthorized) {
		t.Fatalf("limit+1 target: want ErrContentUnauthorized, got %v", err)
	}
}

// FU353-02: retired or actor-hidden intermediate hops cannot be traversed to
// reach a grandchild target.
func TestResolveReachableNestedVersionBlocksRetiredAndHiddenIntermediateHops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nodes := map[nestedPair]nestedMemoryVersionNode{
		{objectids.ApplicationIDFromTestNumber(20), objectids.ApplicationVersionIDFromTestNumber(200)}: {
			ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(200), AgentType: "agent",
			Tools: json.RawMessage(`[{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000030","application_version_id":"00000000-0000-0000-0000-000000000300"}}]`),
		},
		{objectids.ApplicationIDFromTestNumber(30), objectids.ApplicationVersionIDFromTestNumber(300)}: {
			ApplicationID: objectids.ApplicationIDFromTestNumber(30), VersionID: objectids.ApplicationVersionIDFromTestNumber(300), AgentType: "agent",
			Meta: json.RawMessage(`{"memory":{"enabled":true,"write":"auto"}}`),
		},
	}
	rootInput := &runtimev1.AgentExecutionInputV1{
		Application: []byte(`{"id":"00000000-0000-0000-0000-000000000010","version_id":"00000000-0000-0000-0000-000000000100","version_details":{"tools":[{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000020","application_version_id":"00000000-0000-0000-0000-000000000200"}}]}}`),
	}
	target := storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(30), VersionID: objectids.ApplicationVersionIDFromTestNumber(300)}

	// Retired intermediate hop blocks target without even reading hop 20's children.
	retiredSrc := &stubNestedBatchSource{projectID: objectids.ProjectIDFromTestNumber(7), nodes: nodes, retired: map[objectids.ApplicationID]bool{objectids.ApplicationIDFromTestNumber(20): true}}
	if _, _, err := resolveReachableNestedVersion(ctx, retiredSrc.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(10), rootInput, target, 4); !errors.Is(err, storage.ErrContentUnauthorized) {
		t.Fatalf("retired intermediate hop: want ErrContentUnauthorized, got %v", err)
	}
	if retiredSrc.batchCalls != 0 {
		t.Fatalf("retired intermediate hop must not query version details, batchCalls=%d", retiredSrc.batchCalls)
	}

	// Hidden intermediate hop blocks target without reading hop 20's children.
	hiddenSrc := &stubNestedBatchSource{projectID: objectids.ProjectIDFromTestNumber(7), nodes: nodes, hidden: map[objectids.ApplicationID]bool{objectids.ApplicationIDFromTestNumber(20): true}}
	if _, _, err := resolveReachableNestedVersion(ctx, hiddenSrc.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(10), rootInput, target, 4); !errors.Is(err, storage.ErrContentUnauthorized) {
		t.Fatalf("hidden intermediate hop: want ErrContentUnauthorized, got %v", err)
	}
	if hiddenSrc.batchCalls != 0 {
		t.Fatalf("hidden intermediate hop must not query version details, batchCalls=%d", hiddenSrc.batchCalls)
	}
}

// FU353-01: ad-hoc and saved nested application project_id validation checks
// BOTH top-level and settings keys with canonical GUID text parsing: a number,
// a float, upper case, padding and the nil GUID name no object.
func TestNestedApplicationChildrenCanonicalProjectIDParity(t *testing.T) {
	t.Parallel()
	// A project whose text has letters, so that its upper-case spelling differs.
	projectID, err := objectids.ParseProjectID("0192f5e2-7c3a-4b1e-8a9d-2b4c6d8e0f22")
	if err != nil {
		t.Fatal(err)
	}
	project := projectID.String()
	other := objectids.ProjectIDFromTestNumber(8).String()
	app20, ver200 := objectids.ApplicationIDFromTestNumber(20).String(), objectids.ApplicationVersionIDFromTestNumber(200).String()
	app21, ver201 := objectids.ApplicationIDFromTestNumber(21).String(), objectids.ApplicationVersionIDFromTestNumber(201).String()
	child := func(top, inSettings string) string {
		raw := `[{"type":"application"`
		if top != "" {
			raw += `,"project_id":` + top
		}
		raw += `,"settings":{`
		if inSettings != "" {
			raw += `"project_id":` + inSettings + `,`
		}
		return raw + `"application_id":"` + app20 + `","application_version_id":"` + ver200 + `"}}]`
	}
	cases := []struct {
		name string
		raw  string
		want []nestedPair
	}{
		{
			name: "matching top-level and settings canonical GUID",
			raw:  child(`"`+project+`"`, `"`+project+`"`),
			want: []nestedPair{{objectids.ApplicationIDFromTestNumber(20), objectids.ApplicationVersionIDFromTestNumber(200)}},
		},
		{
			name: "top-level foreign project_id rejected even when settings omits it",
			raw:  child(`"`+other+`"`, ""),
			want: nil,
		},
		{
			name: "top-level and settings mismatch rejected",
			raw:  child(`"`+project+`"`, `"`+other+`"`),
			want: nil,
		},
		{
			name: "a number project_id is no id",
			raw:  child("7", ""),
			want: nil,
		},
		{
			name: "float project_id rejected",
			raw:  child("7.0", ""),
			want: nil,
		},
		{
			name: "upper-case GUID text rejected",
			raw:  child(`"`+strings.ToUpper(project)+`"`, ""),
			want: nil,
		},
		{
			name: "whitespace string settings project_id rejected",
			raw:  child("", `" `+project+` "`),
			want: nil,
		},
		{
			name: "the nil GUID and a negative number rejected",
			raw: `[{"type":"application","project_id":"` + objectids.ProjectID{}.String() + `","settings":{"application_id":"` + app20 + `","application_version_id":"` + ver200 + `"}},` +
				`{"type":"application","project_id":-7,"settings":{"application_id":"` + app21 + `","application_version_id":"` + ver201 + `"}}]`,
			want: nil,
		},
		{
			name: "a number application_id rejected",
			raw:  `[{"type":"application","settings":{"application_id":20,"application_version_id":"` + ver200 + `"}}]`,
			want: nil,
		},
		{
			name: "float application_id rejected",
			raw:  `[{"type":"application","settings":{"application_id":20.0,"application_version_id":"` + ver200 + `"}}]`,
			want: nil,
		},
	}
	for _, tc := range cases {
		got := nestedApplicationChildren(json.RawMessage(tc.raw), projectID)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// FU353-07: strict actor_id parsing fails closed on malformed ids.
func TestParseStrictAgentMemoryActorID(t *testing.T) {
	t.Parallel()
	if id, ok, err := parseStrictAgentMemoryActorID("00000000-0000-0000-0000-000000000042"); err != nil || !ok || id != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("valid actor = (%s, %v, %v)", id, ok, err)
	}
	if id, ok, err := parseStrictAgentMemoryActorID(""); err != nil || ok || !id.IsZero() {
		t.Fatalf("empty actor = (%s, %v, %v)", id, ok, err)
	}
	for _, bad := range []string{"0", "42", "-1", " 00000000-0000-0000-0000-000000000042 ", objectids.UserID{}.String(), "svc-bot", "42abc"} {
		if _, _, err := parseStrictAgentMemoryActorID(bad); err == nil {
			t.Errorf("malformed actor %q must fail closed", bad)
		}
	}
}

// FU353-04 + FU353-07: explicit self-targeting and missing actor fail closed.
func TestValidateNestedMemoryTargetActorRejectsSelfTargetAndMissingActor(t *testing.T) {
	t.Parallel()
	// Explicit self-targeting (root == target) fails closed.
	if err := validateNestedMemoryTargetActor(objectids.ApplicationIDFromTestNumber(10), true, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(10), VersionID: objectids.ApplicationVersionIDFromTestNumber(100)}); !errors.Is(err, storage.ErrContentUnauthorized) {
		t.Fatalf("self-target: want ErrContentUnauthorized, got %v", err)
	}
	// Missing actor on nested target fails closed.
	if err := validateNestedMemoryTargetActor(objectids.ApplicationIDFromTestNumber(10), false, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(200)}); !errors.Is(err, storage.ErrContentUnauthorized) {
		t.Fatalf("missing actor: want ErrContentUnauthorized, got %v", err)
	}
	// Distinct nested target with valid actor passes precondition.
	if err := validateNestedMemoryTargetActor(objectids.ApplicationIDFromTestNumber(10), true, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(200)}); err != nil {
		t.Fatalf("valid nested target: got %v", err)
	}
	// Ad-hoc root (rootApplicationID == 0) with valid actor passes precondition.
	if err := validateNestedMemoryTargetActor(objectids.ApplicationIDFromTestNumber(0), true, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(200)}); err != nil {
		t.Fatalf("adhoc valid nested target: got %v", err)
	}
}

func TestDelegatedReasonPreservesProvenance(t *testing.T) {
	t.Parallel()
	if got := delegatedReasons("pending", objectids.ApplicationIDFromTestNumber(0)); !slices.Equal(got, []string{"pending"}) {
		t.Fatalf("root reasons = %v, want [pending]", got)
	}
	if got := delegatedReasons("pending", objectids.ApplicationIDFromTestNumber(11)); !slices.Equal(got, []string{"pending", "delegated_from:" + objectids.ApplicationIDFromTestNumber(11).String()}) {
		t.Fatalf("nested reasons = %v, want [pending delegated_from:<GUID>]", got)
	}
	if got := delegatedReasons("", objectids.ApplicationIDFromTestNumber(11)); !slices.Equal(got, []string{"delegated_from:" + objectids.ApplicationIDFromTestNumber(11).String()}) {
		t.Fatalf("empty base nested reasons = %v, want [delegated_from:<GUID>]", got)
	}
	if got := delegatedReasons("", objectids.ApplicationIDFromTestNumber(0)); len(got) != 0 {
		t.Fatalf("empty root reasons = %v, want []", got)
	}

	delegated := buildAgentMemoryAuditEvent(objectids.ProjectIDFromTestNumber(1), "agent.memory.remembered", objectids.UserID{}, objectids.ApplicationIDFromTestNumber(990189), objectids.ObjectIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(990188), "active", "exec-1")
	delegated.ID = "11111111-1111-4111-8111-111111111111"
	delegated.Source = "elitea-main/test"
	if err := delegated.Validate(); err != nil {
		t.Fatalf("delegated audit event invalid: %v", err)
	}
	if !slices.Equal(delegated.Reasons, []string{"active", "delegated_from:" + objectids.ApplicationIDFromTestNumber(990188).String()}) {
		t.Fatalf("delegated reasons = %v", delegated.Reasons)
	}
	if !slices.Equal(delegated.ActorChain, []string{"agent:" + objectids.ApplicationIDFromTestNumber(990188).String()}) {
		t.Fatalf("delegated actor chain = %v, want [agent:<GUID>]", delegated.ActorChain)
	}

	rootEvent := buildAgentMemoryAuditEvent(objectids.ProjectIDFromTestNumber(1), "agent.memory.remembered", objectids.UserID{}, objectids.ApplicationIDFromTestNumber(990188), objectids.ObjectIDFromTestNumber(43), objectids.ApplicationIDFromTestNumber(0), "active", "exec-2")
	rootEvent.ID = "22222222-2222-4222-8222-222222222222"
	rootEvent.Source = "elitea-main/test"
	if err := rootEvent.Validate(); err != nil {
		t.Fatalf("root audit event invalid: %v", err)
	}
	if len(rootEvent.ActorChain) != 0 {
		t.Fatalf("root actor chain = %v, want empty", rootEvent.ActorChain)
	}
}

func TestDirectAgentMemoryTargetTypeAndReachabilityOpenAI(t *testing.T) {
	t.Parallel()
	for _, allowed := range []string{"agent", "openai"} {
		if !isDirectAgentMemoryTargetType(allowed) {
			t.Errorf("isDirectAgentMemoryTargetType(%q) = false, want true", allowed)
		}
	}
	for _, refused := range []string{"pipeline", "react", "dial", "", "custom"} {
		if isDirectAgentMemoryTargetType(refused) {
			t.Errorf("isDirectAgentMemoryTargetType(%q) = true, want false", refused)
		}
	}

	ctx := context.Background()
	source := &stubNestedBatchSource{
		projectID: objectids.ProjectIDFromTestNumber(7),
		nodes: map[nestedPair]nestedMemoryVersionNode{
			{objectids.ApplicationIDFromTestNumber(20), objectids.ApplicationVersionIDFromTestNumber(200)}: {
				ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(200), AgentType: "openai",
				Meta: json.RawMessage(`{"memory":{"enabled":true,"write":"auto_attended"}}`),
			},
			{objectids.ApplicationIDFromTestNumber(40), objectids.ApplicationVersionIDFromTestNumber(400)}: {
				ApplicationID: objectids.ApplicationIDFromTestNumber(40), VersionID: objectids.ApplicationVersionIDFromTestNumber(400), AgentType: "pipeline",
				Meta: json.RawMessage(`{"memory":{"enabled":true,"write":"auto"}}`),
			},
			{objectids.ApplicationIDFromTestNumber(41), objectids.ApplicationVersionIDFromTestNumber(401)}: {
				ApplicationID: objectids.ApplicationIDFromTestNumber(41), VersionID: objectids.ApplicationVersionIDFromTestNumber(401), AgentType: "react",
				Meta: json.RawMessage(`{"memory":{"enabled":true,"write":"auto"}}`),
			},
		},
	}
	rootInput := &runtimev1.AgentExecutionInputV1{
		Application: []byte(`{"id":"00000000-0000-0000-0000-000000000010","version_id":"00000000-0000-0000-0000-000000000100","version_details":{"tools":[
			{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000020","application_version_id":"00000000-0000-0000-0000-000000000200"}},
			{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000040","application_version_id":"00000000-0000-0000-0000-000000000400"}},
			{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000041","application_version_id":"00000000-0000-0000-0000-000000000401"}}
		]}}`),
	}
	if _, chain, err := resolveReachableNestedVersion(ctx, source.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(10), rootInput, storage.AgentMemoryTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(20), VersionID: objectids.ApplicationVersionIDFromTestNumber(200)}, 4); err != nil || !slices.Equal(chain, []objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(10), objectids.ApplicationIDFromTestNumber(20)}) {
		t.Fatalf("stored openai direct agent target = (%v, %v), want [10 20], nil", chain, err)
	}
	for _, nonAgent := range []storage.AgentMemoryTarget{{ApplicationID: objectids.ApplicationIDFromTestNumber(40), VersionID: objectids.ApplicationVersionIDFromTestNumber(400)}, {ApplicationID: objectids.ApplicationIDFromTestNumber(41), VersionID: objectids.ApplicationVersionIDFromTestNumber(401)}} {
		if _, _, err := resolveReachableNestedVersion(ctx, source.deps(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ApplicationIDFromTestNumber(10), rootInput, nonAgent, 4); !errors.Is(err, storage.ErrContentUnauthorized) {
			t.Fatalf("non-direct target %+v: want ErrContentUnauthorized, got %v", nonAgent, err)
		}
	}
}
