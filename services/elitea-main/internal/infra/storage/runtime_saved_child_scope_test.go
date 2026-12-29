package storage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	httpapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
)

const savedChildHTTPYAML = `state: {report: dict}
entry_point: send
nodes:
  - id: send
    type: http
    revision: 2
    operation: items.create
    request:
      body: {kind: json, value: {n: 184467440737095516170000000000000001}}
    response: {mode: json}
    output: [report]
    transition: END
`

type savedChildScopeCaptureFixture struct {
	definitions map[string]json.RawMessage
	reads       int
}

func (fixture *savedChildScopeCaptureFixture) ReadFrozenSavedChildVersion(_ context.Context, _ ContentClaim, app objectids.ApplicationID, version objectids.ApplicationVersionID, full string) (json.RawMessage, error) {
	fixture.reads++
	raw, ok := fixture.definitions[full]
	if !ok || scope.FrozenDefinitionDigest(objectids.ProjectIDFromTestNumber(7), app, version, raw) != full {
		return nil, scope.ErrDenied
	}
	return bytes.Clone(raw), nil
}
func childVersionFixture(t *testing.T, app, version uint64, instructions string, tools []any) ([]byte, string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": instructions, "tools": tools})
	if err != nil {
		t.Fatal(err)
	}
	raw, err = FreezeHTTPChildVersion(objectids.ApplicationIDFromTestNumber(app), objectids.ApplicationVersionIDFromTestNumber(version), raw)
	if err != nil {
		t.Fatal(err)
	}
	return raw, scope.FrozenDefinitionDigest(objectids.ProjectIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(app), objectids.ApplicationVersionIDFromTestNumber(version), raw)
}
func childToolFixture(alias string, app, version uint64) any {
	return map[string]any{"type": "application", "toolkit_name": alias, "settings": map[string]any{"application_id": objectids.ApplicationIDFromTestNumber(app), "application_version_id": objectids.ApplicationVersionIDFromTestNumber(version)}}
}
func childParentFixture(t *testing.T, instructions string, tools []any) scope.OwningDefinition {
	t.Helper()
	raw, full := childVersionFixture(t, 11, 12, instructions, tools)
	return scope.OwningDefinition{ThreadID: "root", ResourceProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9), ApplicationID: objectids.ApplicationIDFromTestNumber(11), VersionID: objectids.ApplicationVersionIDFromTestNumber(12), FrozenDefinitionSHA256: full, Instructions: instructions, PreRedemptionVersion: raw}
}
func childRegistrationFixture(parent scope.OwningDefinition, app, version uint64, full string) scope.Registration {
	return scope.Registration{SchemaVersion: scope.Schema, Family: scope.OriginalFamily{Kind: "agent_native", ParentThreadID: parent.ThreadID, ChildThreadID: "actual/child", NodeID: SavedApplicationCallName(objectids.ApplicationIDFromTestNumber(app), objectids.ApplicationVersionIDFromTestNumber(version)), OriginalInvocationID: "original-turn", OriginalCallID: "call-a", OriginalBatchSHA256: scope.Digest([]byte("batch-a")), OriginalLineageWireB64: "YQ==", Ordinal: 1, InputSHA256: scope.Digest([]byte("arguments")), CatalogSHA256: scope.Digest([]byte("catalog")), AdmittedThreads: []string{"actual/child"}}, Selected: scope.SavedSelector{ApplicationID: objectids.ApplicationIDFromTestNumber(app), VersionID: objectids.ApplicationVersionIDFromTestNumber(version), FrozenDefinitionSHA256: full}, Purposes: []scope.Purpose{scope.NestedHTTP}, Members: []scope.RequestedMember{{ThreadID: "actual/child", FrozenDefinitionSHA256: full}}}
}

func TestCapturedChildUsesMainFrozenWireAndExactGeneratedSelectedIDs(t *testing.T) {
	child, full := childVersionFixture(t, 31, 41, savedChildHTTPYAML, nil)
	parent := childParentFixture(t, "nodes: []", []any{childToolFixture("editable display name", 31, 41), childToolFixture("same display name", 32, 42)})
	fixture := &savedChildScopeCaptureFixture{definitions: map[string]json.RawMessage{full: child}}
	source, err := NewRuntimeSavedChildCatalogSource(fixture)
	if err != nil {
		t.Fatal(err)
	}
	request := childRegistrationFixture(parent, 31, 41, full)
	captured, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, request)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.reads != 1 || len(captured.Members) != 1 || len(captured.Members[0].AllowedNodeIDs) != 1 || captured.Members[0].AllowedNodeIDs[0] != "send" || !bytes.Equal(captured.Definitions[full], child) {
		t.Fatal("actual immutable member not captured")
	}
	var version struct {
		Snapshot httpapp.FrozenSnapshot `json:"http_action_snapshot"`
	}
	if json.Unmarshal(child, &version) != nil || len(version.Snapshot.Nodes) != 1 {
		t.Fatal("Main snapshot missing")
	}
	wire, err := base64.StdEncoding.Strict().DecodeString(version.Snapshot.Nodes[0].TemplateWireB64)
	if err != nil || !bytes.Contains(wire, []byte("184467440737095516170000000000000001")) {
		t.Fatal("large numeric token lost before child materialization")
	}
	request.Family.NodeID = "editable display name"
	if _, err = source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, request); err == nil {
		t.Fatal("display alias selected native child")
	}
}

func TestCapturedChildRejectsChangedRevisionForeignProjectAndSiblingClosure(t *testing.T) {
	child, full := childVersionFixture(t, 31, 41, savedChildHTTPYAML, nil)
	parent := childParentFixture(t, "nodes: []", []any{childToolFixture("alias", 31, 41)})
	source, _ := NewRuntimeSavedChildCatalogSource(&savedChildScopeCaptureFixture{definitions: map[string]json.RawMessage{full: child}})
	for _, mutate := range []func(*scope.Registration){
		func(r *scope.Registration) { r.Selected.VersionID = objectids.ApplicationVersionIDFromTestNumber(43) },
		func(r *scope.Registration) {
			r.Members[0].FrozenDefinitionSHA256 = scope.Digest([]byte("edited saved version"))
		},
		func(r *scope.Registration) {
			r.Members[0].ThreadID += "/sibling"
			r.Family.AdmittedThreads = []string{r.Members[0].ThreadID}
		},
		func(r *scope.Registration) {
			r.Members = append(r.Members, scope.RequestedMember{MemberPath: "sibling", ThreadID: "actual/child/sibling", FrozenDefinitionSHA256: full})
			r.Family.AdmittedThreads = append(r.Family.AdmittedThreads, "actual/child/sibling")
		},
	} {
		request := childRegistrationFixture(parent, 31, 41, full)
		mutate(&request)
		if _, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, request); err == nil {
			t.Fatal("changed frozen child accepted")
		}
	}
	foreign := childParentFixture(t, "nodes: []", []any{map[string]any{"type": "application", "toolkit_name": "alias", "settings": map[string]any{"application_id": "00000000-0000-0000-0000-000000000031", "application_version_id": "00000000-0000-0000-0000-000000000041", "application_project_id": objectids.ProjectIDFromTestNumber(8).String()}}})
	if _, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, foreign, childRegistrationFixture(foreign, 31, 41, full)); err == nil {
		t.Fatal("caller selected foreign resource project")
	}
}

func TestDefinitionClosureDoesNotGrantOwnedMapWorkerBeforeRebasedFamily(t *testing.T) {
	worker, workerFull := childVersionFixture(t, 31, 41, savedChildHTTPYAML, nil)
	mapYAML := `entry_point: each
nodes:
  - {id: each, type: map, worker: worker}
  - {id: worker, type: agent, tool: selected}
`
	selected, selectedFull := childVersionFixture(t, 21, 22, mapYAML, []any{childToolFixture("selected", 31, 41)})
	parent := childParentFixture(t, "nodes: []", []any{childToolFixture("outer", 21, 22)})
	source, _ := NewRuntimeSavedChildCatalogSource(&savedChildScopeCaptureFixture{definitions: map[string]json.RawMessage{selectedFull: selected, workerFull: worker}})
	request := childRegistrationFixture(parent, 21, 22, selectedFull)
	request.Members = append(request.Members, scope.RequestedMember{MemberPath: "worker", ThreadID: "actual/child/worker", FrozenDefinitionSHA256: workerFull})
	request.Family.AdmittedThreads = append(request.Family.AdmittedThreads, "actual/child/worker")
	captured, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, request)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range captured.Members {
		if member.MemberPath == "worker" && len(member.AllowedNodeIDs) != 0 {
			t.Fatal("static map worker acquired effect authority")
		}
	}
	owner := scope.OwningDefinition{ThreadID: "actual/child", ResourceProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9), ApplicationID: objectids.ApplicationIDFromTestNumber(21), VersionID: objectids.ApplicationVersionIDFromTestNumber(22), FrozenDefinitionSHA256: selectedFull, PreRedemptionVersion: selected}
	request = scope.Registration{SchemaVersion: scope.Schema, Family: scope.OriginalFamily{Kind: "map_item", ParentThreadID: owner.ThreadID, ChildThreadID: "actual-map-item-ordinal-2", NodeID: "each", OwnedNodeID: "worker", GraphStep: 4, Ordinal: 2, ConfigSHA256: scope.Digest([]byte("map config")), InputSHA256: scope.Digest([]byte("item2")), WorkerSHA256: scope.Digest([]byte("worker")), SourceSHA256: scope.Digest([]byte("source")), CatalogSHA256: scope.Digest([]byte("catalog")), AdmittedThreads: []string{"actual-map-item-ordinal-2", "actual-map-item-ordinal-2/worker"}}, Selected: scope.SavedSelector{ApplicationID: objectids.ApplicationIDFromTestNumber(21), VersionID: objectids.ApplicationVersionIDFromTestNumber(22), FrozenDefinitionSHA256: selectedFull}, Purposes: []scope.Purpose{scope.NestedHTTP}, Members: []scope.RequestedMember{{ThreadID: "actual-map-item-ordinal-2", FrozenDefinitionSHA256: selectedFull}, {MemberPath: "worker", ThreadID: "actual-map-item-ordinal-2/worker", FrozenDefinitionSHA256: workerFull}}}
	captured, err = source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, owner, request)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range captured.Members {
		if member.MemberPath == "" && (len(member.AllowedNodeIDs) != 1 || member.AllowedNodeIDs[0] != "worker") {
			t.Fatal("map family admitted sibling root node")
		}
		if member.MemberPath == "worker" && (len(member.AllowedNodeIDs) != 1 || member.AllowedNodeIDs[0] != "send") {
			t.Fatal("actual rebased saved worker HTTP not admitted")
		}
	}
	request.Family.OwnedNodeID = "each"
	if _, err = source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, owner, request); err == nil {
		t.Fatal("changed owned worker accepted")
	}
}

func TestFreezeChildDiscardsEditableReceiptAndNeverCallsCredentialOwner(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": savedChildHTTPYAML, "http_action_snapshot": map[string]any{"forged": "caller"}})
	frozen, err := FreezeHTTPChildVersion(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), raw)
	if err != nil || bytes.Contains(frozen, []byte("forged")) {
		t.Fatal("editable receipt survived Main freeze")
	}
	if _, err = FreezeHTTPChildVersion(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(42), frozen); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(frozen, raw) {
		t.Fatal("HTTP child lacked exact Main binding")
	}
}

func TestCapturedDirectFanoutHTTPChildAdmitsOwnedNodeAndBoundsOrdinal(t *testing.T) {
	const fanoutYAML = `state:
  items: list
  webhook_res: dict
  results: list
  other_res: dict
entry_point: map_items
nodes:
  - id: map_items
    type: map
    worker: send_item
    source: items
    item: item
    index: idx
    outputs: [webhook_res]
    destination: results
    max_items: 2
    max_concurrency: 2
    transition: publish
  - id: send_item
    type: http
    revision: 2
    operation: items.create
    request: {}
    response: {mode: json}
    output: [webhook_res]
  - id: publish
    type: parallel
    branches:
      - {id: hook, node: send_webhook}
    max_concurrency: 1
    wait: all
    output: [results]
    transition: END
  - id: send_webhook
    type: http
    revision: 2
    operation: webhooks.notify
    request: {}
    response: {mode: json}
    output: [other_res]
`
	rootRaw, rootFull := childVersionFixture(t, 11, 12, fanoutYAML, nil)
	parent := scope.OwningDefinition{
		ThreadID:               "root",
		ResourceProjectID:      objectids.ProjectIDFromTestNumber(7),
		ActorID:                objectids.UserIDFromTestNumber(9),
		ApplicationID:          objectids.ApplicationIDFromTestNumber(11),
		VersionID:              objectids.ApplicationVersionIDFromTestNumber(12),
		FrozenDefinitionSHA256: rootFull,
		Instructions:           fanoutYAML,
		PreRedemptionVersion:   rootRaw,
	}
	source, err := NewRuntimeSavedChildCatalogSource(&savedChildScopeCaptureFixture{definitions: map[string]json.RawMessage{}})
	if err != nil {
		t.Fatal(err)
	}

	// Direct Map HTTP worker (ordinal 1 < max_items 2) -> admitted, only send_item allowed
	mapReq := scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  "root",
			ChildThreadID:   "m1:item-1",
			NodeID:          "map_items",
			OwnedNodeID:     "send_item",
			Ordinal:         1,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			WorkerSHA256:    scope.Digest([]byte("w")),
			SourceSHA256:    scope.Digest([]byte("s")),
			CatalogSHA256:   scope.Digest([]byte("c")),
			AdmittedThreads: []string{"m1:item-1"},
		},
		Selected: scope.SavedSelector{ApplicationID: objectids.ApplicationIDFromTestNumber(11), VersionID: objectids.ApplicationVersionIDFromTestNumber(12), FrozenDefinitionSHA256: rootFull},
		Purposes: []scope.Purpose{scope.NestedHTTP},
		Members:  []scope.RequestedMember{{ThreadID: "m1:item-1", FrozenDefinitionSHA256: rootFull}},
	}
	captured, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, mapReq)
	if err != nil {
		t.Fatalf("direct map HTTP child refused: %v", err)
	}
	if len(captured.Members) != 1 || len(captured.Members[0].AllowedNodeIDs) != 1 || captured.Members[0].AllowedNodeIDs[0] != "send_item" {
		t.Fatalf("unexpected direct map HTTP allowed nodes: %+v", captured.Members)
	}

	// Ordinal >= max_items (2 >= 2) -> refused!
	overOrdinal := mapReq
	overOrdinal.Family.Ordinal = 2
	if _, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, overOrdinal); err == nil {
		t.Fatal("map HTTP child with ordinal >= max_items admitted")
	}

	// Direct Parallel HTTP branch (ordinal 0) -> admitted, only send_webhook allowed
	parReq := scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind:            "parallel_branch",
			ParentThreadID:  "root",
			ChildThreadID:   "p1:hook",
			NodeID:          "publish",
			OwnedNodeID:     "send_webhook",
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			BranchesSHA256:  scope.Digest([]byte("b")),
			CatalogSHA256:   scope.Digest([]byte("c")),
			AdmittedThreads: []string{"p1:hook"},
		},
		Selected: scope.SavedSelector{ApplicationID: objectids.ApplicationIDFromTestNumber(11), VersionID: objectids.ApplicationVersionIDFromTestNumber(12), FrozenDefinitionSHA256: rootFull},
		Purposes: []scope.Purpose{scope.NestedHTTP},
		Members:  []scope.RequestedMember{{ThreadID: "p1:hook", FrozenDefinitionSHA256: rootFull}},
	}
	captured, err = source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, parReq)
	if err != nil {
		t.Fatalf("direct parallel HTTP child refused: %v", err)
	}
	if len(captured.Members) != 1 || len(captured.Members[0].AllowedNodeIDs) != 1 || captured.Members[0].AllowedNodeIDs[0] != "send_webhook" {
		t.Fatalf("unexpected direct parallel HTTP allowed nodes: %+v", captured.Members)
	}
}

func TestSavedChildEdgeRejectsFanoutOwnedAgentUnderAgentGraphAndCapsMapOrdinalWithoutMaxItems(t *testing.T) {
	const fanoutAgentsYAML = `entry_point: each
nodes:
  - id: each
    type: map
    worker: map_worker
  - id: map_worker
    type: agent
    tool: child_a
  - id: gather
    type: parallel
    branches:
      - {id: left, node: par_worker}
  - id: par_worker
    type: agent
    tool: child_b
  - id: top_agent
    type: agent
    tool: child_a
`
	raw, _ := childVersionFixture(t, 11, 12, fanoutAgentsYAML, []any{
		childToolFixture("child_a", 31, 41),
		childToolFixture("child_b", 32, 42),
	})

	// Top-level unowned agent node is allowed under agent_graph.
	if selected, err := SavedChildEdge(raw, scope.OriginalFamily{Kind: "agent_graph", NodeID: "top_agent"}, objectids.ProjectIDFromTestNumber(7)); err != nil || selected != (SavedChild{ApplicationID: objectids.ApplicationIDFromTestNumber(31), VersionID: objectids.ApplicationVersionIDFromTestNumber(41)}) {
		t.Fatalf("unowned agent_graph refused: selected=%v err=%v", selected, err)
	}
	// Map-owned and Parallel-owned agent nodes must be refused under agent_graph (SEC-5D3-01).
	for _, ownedNode := range []string{"map_worker", "par_worker"} {
		if _, err := SavedChildEdge(raw, scope.OriginalFamily{Kind: "agent_graph", NodeID: ownedNode}, objectids.ProjectIDFromTestNumber(7)); err == nil {
			t.Fatalf("fan-out owned agent %q admitted under agent_graph", ownedNode)
		}
	}
	// Map without max_items still enforces maxFanoutChildren (63 allowed, 64 refused) (SEC-5D3-03).
	if selected, err := SavedChildEdge(raw, scope.OriginalFamily{Kind: "map_item", NodeID: "each", OwnedNodeID: "map_worker", Ordinal: maxFanoutChildren - 1}, objectids.ProjectIDFromTestNumber(7)); err != nil || selected != (SavedChild{ApplicationID: objectids.ApplicationIDFromTestNumber(31), VersionID: objectids.ApplicationVersionIDFromTestNumber(41)}) {
		t.Fatalf("map_item at maxFanoutChildren-1 refused: selected=%v err=%v", selected, err)
	}
	if _, err := SavedChildEdge(raw, scope.OriginalFamily{Kind: "map_item", NodeID: "each", OwnedNodeID: "map_worker", Ordinal: maxFanoutChildren}, objectids.ProjectIDFromTestNumber(7)); err == nil {
		t.Fatal("map_item at maxFanoutChildren without max_items was admitted")
	}
}

func TestCapturedDirectFanoutDBChildAdmitsOwnedNodeAndBoundsOrdinal(t *testing.T) {
	const fanoutDBYAML = `state:
  items: list
  db_res: dict
  results: list
  other_res: dict
entry_point: map_items
nodes:
  - id: map_items
    type: map
    worker: load_item
    source: items
    item: item
    index: idx
    outputs: [db_res]
    destination: results
    max_items: 2
    max_concurrency: 2
    transition: publish
  - id: load_item
    type: db
    operation: warehouse_pg.load
    mode: write
    statements:
      - sql: INSERT INTO t(v) VALUES ($1)
        params: [{from: item, type: text}]
    result: {mode: affected_counts}
    output: [db_res]
  - id: publish
    type: parallel
    branches:
      - {id: pg, node: read_pg}
    max_concurrency: 1
    wait: all
    output: [results]
    transition: END
  - id: read_pg
    type: db
    operation: warehouse_pg.read
    mode: read
    statements:
      - sql: SELECT 1
    result: {mode: rows}
    output: [other_res]
`
	rootRaw, rootFull := childVersionFixture(t, 11, 12, fanoutDBYAML, nil)
	parent := scope.OwningDefinition{
		ThreadID:               "root",
		ResourceProjectID:      objectids.ProjectIDFromTestNumber(7),
		ActorID:                objectids.UserIDFromTestNumber(9),
		ApplicationID:          objectids.ApplicationIDFromTestNumber(11),
		VersionID:              objectids.ApplicationVersionIDFromTestNumber(12),
		FrozenDefinitionSHA256: rootFull,
		Instructions:           fanoutDBYAML,
		PreRedemptionVersion:   rootRaw,
	}
	source, err := NewRuntimeSavedChildCatalogSource(&savedChildScopeCaptureFixture{definitions: map[string]json.RawMessage{}})
	if err != nil {
		t.Fatal(err)
	}

	mapReq := scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  "root",
			ChildThreadID:   "m1:item-1",
			NodeID:          "map_items",
			OwnedNodeID:     "load_item",
			Ordinal:         1,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			WorkerSHA256:    scope.Digest([]byte("w")),
			SourceSHA256:    scope.Digest([]byte("s")),
			CatalogSHA256:   scope.Digest([]byte("c")),
			AdmittedThreads: []string{"m1:item-1"},
		},
		Selected: scope.SavedSelector{ApplicationID: objectids.ApplicationIDFromTestNumber(11), VersionID: objectids.ApplicationVersionIDFromTestNumber(12), FrozenDefinitionSHA256: rootFull},
		Purposes: []scope.Purpose{scope.NestedDB},
		Members:  []scope.RequestedMember{{ThreadID: "m1:item-1", FrozenDefinitionSHA256: rootFull}},
	}
	captured, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, mapReq)
	if err != nil {
		t.Fatalf("direct map DB child refused: %v", err)
	}
	if len(captured.Members) != 1 || len(captured.Members[0].AllowedNodeIDs) != 1 || captured.Members[0].AllowedNodeIDs[0] != "load_item" {
		t.Fatalf("unexpected direct map DB allowed nodes: %+v", captured.Members)
	}

	overOrdinal := mapReq
	overOrdinal.Family.Ordinal = 2
	if _, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, overOrdinal); err == nil {
		t.Fatal("map DB child with ordinal >= max_items admitted")
	}

	parReq := scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind:            "parallel_branch",
			ParentThreadID:  "root",
			ChildThreadID:   "p1:pg",
			NodeID:          "publish",
			OwnedNodeID:     "read_pg",
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			BranchesSHA256:  scope.Digest([]byte("b")),
			CatalogSHA256:   scope.Digest([]byte("c")),
			AdmittedThreads: []string{"p1:pg"},
		},
		Selected: scope.SavedSelector{ApplicationID: objectids.ApplicationIDFromTestNumber(11), VersionID: objectids.ApplicationVersionIDFromTestNumber(12), FrozenDefinitionSHA256: rootFull},
		Purposes: []scope.Purpose{scope.NestedDB},
		Members:  []scope.RequestedMember{{ThreadID: "p1:pg", FrozenDefinitionSHA256: rootFull}},
	}
	captured, err = source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, parReq)
	if err != nil {
		t.Fatalf("direct parallel DB child refused: %v", err)
	}
	if len(captured.Members) != 1 || len(captured.Members[0].AllowedNodeIDs) != 1 || captured.Members[0].AllowedNodeIDs[0] != "read_pg" {
		t.Fatalf("unexpected direct parallel DB allowed nodes: %+v", captured.Members)
	}
}

func TestCaptureSavedChildCatalogSupportsSixTiersAndDiamondDeduplication(t *testing.T) {
	definitions := map[string]json.RawMessage{}
	leafRaw, leafFull := childVersionFixture(t, 27, 1, savedChildHTTPYAML, nil)
	definitions[leafFull] = leafRaw
	memberPaths := []string{"", "n1", "n1/n2", "n1/n2/n3", "n1/n2/n3/n4", "n1/n2/n3/n4/n5", "n1/n2/n3/n4/n5/n6"}
	digests := map[uint64]string{27: leafFull}
	for tier := uint64(6); tier >= 1; tier-- {
		app := 20 + tier
		childApp := app + 1
		nodeID := "n" + string(rune('0'+tier))
		alias := "tool_" + nodeID
		yaml := "state: {}\nentry_point: " + nodeID + "\nnodes:\n  - id: " + nodeID + "\n    type: agent\n    tool: " + alias + "\n    transition: END\n"
		raw, full := childVersionFixture(t, app, 1, yaml, []any{childToolFixture(alias, childApp, 1)})
		definitions[full] = raw
		digests[app] = full
	}

	parent := childParentFixture(t, "nodes: []", []any{childToolFixture("entry", 21, 1)})
	fixture := &savedChildScopeCaptureFixture{definitions: definitions}
	source, err := NewRuntimeSavedChildCatalogSource(fixture)
	if err != nil {
		t.Fatal(err)
	}
	req := childRegistrationFixture(parent, 21, 1, digests[21])
	req.Family.AdmittedThreads = nil
	req.Members = nil
	for idx, mp := range memberPaths {
		app := uint64(21 + idx)
		thread := req.Family.ChildThreadID
		if mp != "" {
			thread += "/" + mp
		}
		req.Family.AdmittedThreads = append(req.Family.AdmittedThreads, thread)
		req.Members = append(req.Members, scope.RequestedMember{MemberPath: mp, ThreadID: thread, FrozenDefinitionSHA256: digests[app]})
	}
	captured, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, req)
	if err != nil {
		t.Fatalf("six-tier nested saved child catalog rejected: %v", err)
	}
	if len(captured.Members) != 7 || fixture.reads != 7 {
		t.Fatalf("unexpected 6-tier capture result: members=%d reads=%d", len(captured.Members), fixture.reads)
	}

	// Depth 7 must be refused cleanly.
	extraRaw, extraFull := childVersionFixture(t, 28, 1, savedChildHTTPYAML, nil)
	definitions[extraFull] = extraRaw
	deepLeafYAML := "state: {}\nentry_point: n7\nnodes:\n  - id: n7\n    type: agent\n    tool: tool_n7\n    transition: END\n"
	deepLeafRaw, deepLeafFull := childVersionFixture(t, 27, 1, deepLeafYAML, []any{childToolFixture("tool_n7", 28, 1)})
	definitions[deepLeafFull] = deepLeafRaw
	req.Members[6].FrozenDefinitionSHA256 = deepLeafFull
	sevenPath := "n1/n2/n3/n4/n5/n6/n7"
	req.Family.AdmittedThreads = append(req.Family.AdmittedThreads, req.Family.ChildThreadID+"/"+sevenPath)
	req.Members = append(req.Members, scope.RequestedMember{MemberPath: sevenPath, ThreadID: req.Family.ChildThreadID + "/" + sevenPath, FrozenDefinitionSHA256: extraFull})
	if _, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, req); err == nil {
		t.Fatal("seven-tier nested saved child catalog admitted")
	}

	// Diamond DAG shares a repeated subgraph without duplicating version reads or unique-hop charges.
	sharedRaw, sharedFull := childVersionFixture(t, 94, 1, savedChildHTTPYAML, nil)
	branchLeftYAML := "state: {}\nentry_point: shared\nnodes:\n  - id: shared\n    type: agent\n    tool: shared_tool\n    transition: END\n"
	branchLeftRaw, branchLeftFull := childVersionFixture(t, 92, 1, branchLeftYAML, []any{childToolFixture("shared_tool", 94, 1)})
	branchRightRaw, branchRightFull := childVersionFixture(t, 93, 1, branchLeftYAML, []any{childToolFixture("shared_tool", 94, 1)})
	diamondRootYAML := "state: {}\nentry_point: left\nnodes:\n  - id: left\n    type: agent\n    tool: left_tool\n    transition: right\n  - id: right\n    type: agent\n    tool: right_tool\n    transition: END\n"
	diamondRootRaw, diamondRootFull := childVersionFixture(t, 91, 1, diamondRootYAML, []any{childToolFixture("left_tool", 92, 1), childToolFixture("right_tool", 93, 1)})
	diamondFixture := &savedChildScopeCaptureFixture{definitions: map[string]json.RawMessage{
		diamondRootFull: diamondRootRaw,
		branchLeftFull:  branchLeftRaw,
		branchRightFull: branchRightRaw,
		sharedFull:      sharedRaw,
	}}
	diamondSource, err := NewRuntimeSavedChildCatalogSource(diamondFixture)
	if err != nil {
		t.Fatal(err)
	}
	diamondReq := childRegistrationFixture(parent, 91, 1, diamondRootFull)
	diamondReq.Family.AdmittedThreads = []string{
		"actual/child",
		"actual/child/left",
		"actual/child/left/shared",
		"actual/child/right",
		"actual/child/right/shared",
	}
	diamondReq.Members = []scope.RequestedMember{
		{MemberPath: "", ThreadID: "actual/child", FrozenDefinitionSHA256: diamondRootFull},
		{MemberPath: "left", ThreadID: "actual/child/left", FrozenDefinitionSHA256: branchLeftFull},
		{MemberPath: "left/shared", ThreadID: "actual/child/left/shared", FrozenDefinitionSHA256: sharedFull},
		{MemberPath: "right", ThreadID: "actual/child/right", FrozenDefinitionSHA256: branchRightFull},
		{MemberPath: "right/shared", ThreadID: "actual/child/right/shared", FrozenDefinitionSHA256: sharedFull},
	}
	parent.PreRedemptionVersion, parent.FrozenDefinitionSHA256 = childVersionFixture(t, 11, 12, "nodes: []", []any{childToolFixture("entry", 91, 1)})
	diamondCaptured, err := diamondSource.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, HTTPActionInput{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: objectids.UserIDFromTestNumber(9)}, parent, diamondReq)
	if err != nil {
		t.Fatalf("diamond saved child catalog rejected: %v", err)
	}
	if len(diamondCaptured.Members) != 5 || diamondFixture.reads != 4 {
		t.Fatalf("diamond DAG did not deduplicate reads: members=%d reads=%d", len(diamondCaptured.Members), diamondFixture.reads)
	}
}

// The same fixed vector is pinned in Rust (agents/application_tools/boundary_tests.rs):
// the worker registers the tool under this name and the server looks it up by it.
func TestSavedApplicationCallNameGoldenVector(t *testing.T) {
	app, err := objectids.ParseApplicationID("0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10")
	if err != nil {
		t.Fatal(err)
	}
	version, err := objectids.ParseApplicationVersionID("9a0c1d2e-3f40-4a51-8b62-7c8d9e0f1a2b")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := SavedApplicationCallName(app, version), "elitea_agent_1aa7907bce80f17957172b09"; got != want {
		t.Fatalf("name %q, want %q", got, want)
	}
}

func TestSavedChildEdgeAdmitsDirectCode(t *testing.T) {
	const yamlSrc = `entry_point: each
nodes:
  - id: each
    type: map
    worker: map_code
    max_items: 4
  - id: map_code
    type: code
    language: python
    code: '1'
  - id: gather
    type: parallel
    branches: [{id: left, node: par_code}]
  - id: par_code
    type: code
    language: python
    code: '2'
  - id: unowned_code
    type: code
    language: python
    code: '3'
`
	raw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": yamlSrc})
	if err != nil {
		t.Fatal(err)
	}
	project := objectids.ProjectIDFromTestNumber(7)
	if got, err := SavedChildEdge(raw, scope.OriginalFamily{Kind: "map_item", NodeID: "each", OwnedNodeID: "map_code", Ordinal: 0}, project); err != nil || got != (SavedChild{}) {
		t.Fatalf("direct map_item code: got %+v err=%v", got, err)
	}
	if got, err := SavedChildEdge(raw, scope.OriginalFamily{Kind: "parallel_branch", NodeID: "gather", OwnedNodeID: "par_code", Ordinal: 0}, project); err != nil || got != (SavedChild{}) {
		t.Fatalf("direct parallel_branch code: got %+v err=%v", got, err)
	}
	if _, err := SavedChildEdge(raw, scope.OriginalFamily{Kind: "agent_graph", NodeID: "unowned_code"}, project); err == nil {
		t.Fatal("agent_graph must not admit a code node")
	}
	if _, err := SavedChildEdge(raw, scope.OriginalFamily{Kind: "map_item", NodeID: "each", OwnedNodeID: "unowned_code", Ordinal: 0}, project); err == nil {
		t.Fatal("map_item must not admit an unowned code node")
	}
}

func TestSavedChildEdgeCapsParallelBranchesAtSixteen(t *testing.T) {
	buildParallel := func(count int) []byte {
		var b strings.Builder
		b.WriteString("entry_point: gather\nnodes:\n  - id: gather\n    type: parallel\n    branches:\n")
		for i := range count {
			node := "b" + strconv.Itoa(i)
			b.WriteString("      - {id: " + node + ", node: " + node + "}\n")
		}
		for i := range count {
			node := "b" + strconv.Itoa(i)
			b.WriteString("  - id: " + node + "\n    type: code\n    language: python\n    code: '1'\n")
		}
		raw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": b.String()})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	project := objectids.ProjectIDFromTestNumber(7)
	raw16 := buildParallel(maxParallelBranches)
	if _, err := SavedChildEdge(raw16, scope.OriginalFamily{Kind: "parallel_branch", NodeID: "gather", OwnedNodeID: "b15", Ordinal: maxParallelBranches - 1}, project); err != nil {
		t.Fatalf("16th parallel branch (ordinal 15) refused: %v", err)
	}
	if _, err := SavedChildEdge(raw16, scope.OriginalFamily{Kind: "parallel_branch", NodeID: "gather", OwnedNodeID: "b15", Ordinal: maxParallelBranches}, project); err == nil {
		t.Fatal("parallel_branch at ordinal 16 was admitted")
	}
	raw17 := buildParallel(maxParallelBranches + 1)
	if _, err := SavedChildEdge(raw17, scope.OriginalFamily{Kind: "parallel_branch", NodeID: "gather", OwnedNodeID: "b0", Ordinal: 0}, project); err == nil {
		t.Fatal("parallel node with 17 branches was admitted")
	}
}
