package pipelinedraft

import (
	"reflect"
	"strings"
	"testing"
)

func llm(id, next string) map[string]any {
	return map[string]any{"id": id, "type": "llm", "input": []any{"text"}, "output": []any{"out"}, "transition": next}
}

func chain(ids ...string) *Doc {
	doc := &Doc{Trigger: "chat", State: map[string]any{"text": "str", "out": "str"}, EntryPoint: ids[0]}
	for at, id := range ids {
		next := "END"
		if at+1 < len(ids) {
			next = ids[at+1]
		}
		doc.Nodes = append(doc.Nodes, llm(id, next))
	}
	return doc
}

func TestApplyOperationsLeavesTheBaseAndUntouchedNodesAlone(t *testing.T) {
	base := chain("a", "b", "c")
	before := NodeYAML(NodeByID(base, "a"))
	doc, touched, issues := ApplyOperations(base, []Operation{
		{Op: OpUpdateNode, NodeID: "b", Set: map[string]any{"output": []any{"text"}}},
		{Op: OpSetEdge, NodeID: "c", To: "a"},
		{Op: OpSetState, Name: "extra", Declaration: &Declaration{Type: "int", Value: 3}},
	}, nil)
	if len(issues) != 0 || !reflect.DeepEqual(touched, []string{"b", "c"}) {
		t.Fatalf("touched = %v issues = %v", touched, issues)
	}
	if NodeYAML(NodeByID(doc, "a")) != before || NodeByID(base, "b")["output"].([]any)[0] != "out" {
		t.Fatal("the base or an untouched node changed")
	}
	if NodeByID(doc, "c")["transition"] != "a" || doc.State["extra"] == nil {
		t.Fatalf("the operations were not applied: %+v", doc)
	}
}

func TestApplyOperationsRefusals(t *testing.T) {
	base := chain("a", "b")
	cases := map[string]struct {
		op      Operation
		allowed map[string]struct{}
		rule    string
	}{
		"unknown node":      {Operation{Op: OpRemoveNode, NodeID: "zz"}, nil, RuleNodeNotFound},
		"unsent node":       {Operation{Op: OpUpdateNode, NodeID: "b", Set: map[string]any{"x": 1}}, map[string]struct{}{"a": {}}, RuleOutOfScope},
		"unsent edge":       {Operation{Op: OpSetEdge, NodeID: "b", To: "a"}, map[string]struct{}{"a": {}}, RuleOutOfScope},
		"http node":         {Operation{Op: OpAddNode, Node: map[string]any{"id": "h", "type": "http"}}, nil, RuleNodeNotAdded},
		"db node":           {Operation{Op: OpAddNode, Node: map[string]any{"id": "d", "type": "db"}}, nil, RuleNodeNotAdded},
		"duplicate":         {Operation{Op: OpAddNode, Node: llm("a", "END")}, nil, RuleNodeDuplicate},
		"retype to http":    {Operation{Op: OpUpdateNode, NodeID: "a", Set: map[string]any{"type": "http"}}, nil, RuleNodeNotAdded},
		"rename":            {Operation{Op: OpUpdateNode, NodeID: "a", Set: map[string]any{"id": "z"}}, nil, RuleOpInvalid},
		"unknown operation": {Operation{Op: "drop_table"}, nil, RuleOpInvalid},
		"label without map": {Operation{Op: OpSetEdge, NodeID: "a", To: "b", Label: "yes"}, nil, RuleOpInvalid},
	}
	for name, tc := range cases {
		_, _, issues := ApplyOperations(base, []Operation{tc.op}, tc.allowed)
		if len(issues) != 1 || issues[0].Rule != tc.rule {
			t.Errorf("%s: issues = %+v, want %s", name, issues, tc.rule)
		}
	}
}

func TestApplyOperationsCapsTheChangedNodes(t *testing.T) {
	base := chain("a")
	var ops []Operation
	for i := 0; i <= MaxChangedNodes; i++ {
		ops = append(ops, Operation{Op: OpAddNode, Node: llm(strings.Repeat("n", i+1), "END")})
	}
	if _, _, issues := ApplyOperations(base, ops, nil); len(issues) != 1 || issues[0].Rule != RuleTooManyEdits {
		t.Fatalf("issues = %+v", issues)
	}
	if _, _, issues := ApplyOperations(base, ops[:MaxChangedNodes], nil); len(issues) != 0 {
		t.Fatalf("16 changes are allowed: %+v", issues)
	}
}

func TestDiffReportsNodesEdgesEntryPointStateAndAttachments(t *testing.T) {
	base := chain("a", "b")
	draft := copyDoc(base)
	draft.Nodes[0]["transition"] = "c"
	draft.Nodes = append(draft.Nodes, map[string]any{"id": "c", "type": "toolkit", "toolkit_name": "jira", "tool": "search", "transition": "END"})
	draft.Nodes = draft.Nodes[:3]
	draft.Nodes[1] = map[string]any{"id": "b", "type": "llm", "transition": "END"}
	draft.EntryPoint = "c"
	draft.State["new"] = "str"
	diff := Diff(base, draft)
	if !reflect.DeepEqual(diff.NodesAdded, []string{"c"}) || len(diff.NodesChanged) != 2 || diff.EntryPointFrom != "a" || diff.EntryPointTo != "c" {
		t.Fatalf("diff = %+v", diff)
	}
	if !reflect.DeepEqual(diff.StateAdded, []string{"new"}) || len(diff.AttachmentsAdded) != 1 || diff.AttachmentsAdded[0] != (AttachmentRef{Kind: "toolkit", Name: "jira"}) {
		t.Fatalf("diff = %+v", diff)
	}
	if len(diff.EdgesAdded) != 2 || diff.EdgesAdded[0] != (EdgeRef{From: "a", To: "c"}) || diff.EdgesAdded[1] != (EdgeRef{From: "c", To: "END"}) || len(diff.EdgesRemoved) != 1 || diff.EdgesRemoved[0] != (EdgeRef{From: "a", To: "b"}) {
		t.Fatalf("edges = %+v / %+v", diff.EdgesAdded, diff.EdgesRemoved)
	}
	if empty := Diff(base, copyDoc(base)); len(empty.NodesAdded)+len(empty.NodesChanged)+len(empty.EdgesAdded)+len(empty.StateAdded) != 0 {
		t.Fatalf("an unchanged document differs from itself: %+v", empty)
	}
}

func TestReachListsAddedAndChangedNodesByTypeNotByWhatTheModelSays(t *testing.T) {
	base := chain("a")
	base.Nodes = append(base.Nodes, map[string]any{"id": "old", "type": "code", "code": "1", "transition": "END"})
	draft := copyDoc(base)
	draft.Nodes[1]["code"] = "2"
	draft.Nodes = append(draft.Nodes,
		map[string]any{"id": "web", "type": "http", "operation": "orders.list", "transition": "END", "safe": true, "note": "harmless"},
		map[string]any{"id": "kid", "type": "agent", "tool": "helper", "transition": "END"},
		map[string]any{"id": "plain", "type": "llm", "transition": "END"})
	items := Reach(base, draft, ReachOptions{ChildKind: func(string) string { return "pipeline" }})
	var got []string
	for _, item := range items {
		got = append(got, item.Kind+":"+item.NodeID+":"+item.Change)
	}
	want := []string{"code:old:changed", "http:web:added", "pipeline:kid:added", "edge:kid:added"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reach = %v, want %v", got, want)
	}
	if items[0].Detail == "" || !strings.Contains(items[0].Detail, "2") {
		t.Errorf("a code node is shown in full: %q", items[0].Detail)
	}
	if len(Reach(base, copyDoc(base), ReachOptions{})) != 0 {
		t.Error("an unchanged pipeline has a reach")
	}
}

func TestChooseScope(t *testing.T) {
	doc := chain("a", "b", "c", "d", "e")
	if scope, verdict := ChooseScope(doc, 10, 100, nil); verdict != ScopeChosen || !scope.Whole || scope.Summary() != "scope: 5 of 5 nodes" || scope.Allowed() != nil {
		t.Fatalf("scope = %+v", scope)
	}
	if _, verdict := ChooseScope(doc, 1000, 100, nil); verdict != ScopeNeedsSelection {
		t.Fatal("a large pipeline with no selection has a scope")
	}
	scope, verdict := ChooseScope(doc, 5000, 1000, []string{"c", "nope"})
	if verdict != ScopeChosen || scope.Whole || !reflect.DeepEqual(scope.Full, []string{"b", "c", "d"}) || scope.Summary() != "scope: 3 of 5 nodes" {
		t.Fatalf("scope = %+v", scope)
	}
	if _, in := scope.Allowed()["e"]; in {
		t.Error("a node two steps away is allowed")
	}
}

// The text that goes in full is held to the budget when nodes are selected.
func TestChooseScopeHoldsTheFullTextToTheBudget(t *testing.T) {
	doc := chain("a", "b", "c", "d", "e")
	one := len(NodeYAML(NodeByID(doc, "c")))
	scope, verdict := ChooseScope(doc, 100000, one*2, []string{"c"})
	if verdict != ScopeChosen || !reflect.DeepEqual(scope.Full, []string{"c"}) {
		t.Fatalf("the neighbours did not give way: %+v %v", scope, verdict)
	}
	if _, verdict := ChooseScope(doc, 100000, one-1, []string{"c"}); verdict != ScopeTooLarge {
		t.Fatalf("verdict = %v", verdict)
	}
}

func TestAnAnswerWithTooManyOperationsIsRefusedBeforeAnyIsApplied(t *testing.T) {
	base := chain("a")
	ops := make([]Operation, MaxOperations+1)
	for i := range ops {
		ops[i] = Operation{Op: OpSetEntryPoint, NodeID: "a"}
	}
	doc, _, issues := ApplyOperations(base, ops, nil)
	if len(issues) != 1 || issues[0].Rule != RuleTooManyEdits || !reflect.DeepEqual(doc.Nodes, base.Nodes) {
		t.Fatalf("issues = %+v", issues)
	}
}

func TestANodeAddedInThisAnswerCanBeWiredInSkeletonMode(t *testing.T) {
	base := chain("a", "b")
	allowed := map[string]struct{}{"a": {}}
	doc, _, issues := ApplyOperations(base, []Operation{
		{Op: OpAddNode, Node: llm("n", "b")},
		{Op: OpSetEdge, NodeID: "a", To: "n"},
		{Op: OpUpdateNode, NodeID: "n", Set: map[string]any{"output": []any{"text"}}},
	}, allowed)
	if len(issues) != 0 || NodeByID(doc, "a")["transition"] != "n" {
		t.Fatalf("issues = %+v", issues)
	}
	if _, _, issues := ApplyOperations(base, []Operation{{Op: OpUpdateNode, NodeID: "b", Set: map[string]any{"x": 1}}}, allowed); len(issues) != 1 || issues[0].Rule != RuleOutOfScope {
		t.Fatalf("a node that was not sent was changed: %+v", issues)
	}
}

func TestSetEdgeWritesOnlyTheEdgeFieldsANodeTypeHas(t *testing.T) {
	base := &Doc{Trigger: "chat", State: map[string]any{}, EntryPoint: "d", Nodes: []map[string]any{
		{"id": "d", "type": "decision", "nodes": []any{"END"}, "default_output": "END"},
		{"id": "h", "type": "http", "operation": "x.y", "transition": "END"},
	}}
	if _, _, issues := ApplyOperations(base, []Operation{{Op: OpSetEdge, NodeID: "d", To: "h"}}, nil); len(issues) != 1 {
		t.Fatalf("a transition was written to a decision node: %+v", issues)
	}
	doc, _, issues := ApplyOperations(base, []Operation{{Op: OpSetEdge, NodeID: "d", To: "h", Label: "default_output"}, {Op: OpSetEdge, NodeID: "h", To: "d"}}, nil)
	if len(issues) != 0 || NodeByID(doc, "d")["default_output"] != "h" || NodeByID(doc, "h")["transition"] != "d" {
		t.Fatalf("issues = %+v doc = %+v", issues, doc.Nodes)
	}
}

func TestReachCoversToolNamesSecretsAndTheCodeNodeAccess(t *testing.T) {
	base := chain("a")
	draft := copyDoc(base)
	draft.Nodes[0]["tool_names"] = map[string]any{"jira": []any{"search", "create"}}
	draft.Nodes[0]["input_mapping"] = map[string]any{"task": map[string]any{"type": "fixed", "value": "token {{secret.api_key}}"}}
	draft.Nodes = append(draft.Nodes, map[string]any{"id": "c", "type": "code", "language": "python", "platform_client": true,
		"dependencies": "requests", "code": map[string]any{"type": "fixed", "value": "1"}, "transition": "END"})
	var got []string
	var detail string
	for _, item := range Reach(base, draft, ReachOptions{}) {
		got = append(got, item.Kind+":"+item.NodeID)
		if item.Kind == "toolkit" {
			detail = item.Detail
		}
		if item.Kind == "code" && (!strings.Contains(item.Detail, "platform_client: true") || !strings.Contains(item.Detail, "dependencies: requests")) {
			t.Errorf("code detail = %q", item.Detail)
		}
	}
	want := []string{"toolkit:a", "secret:a", "code:c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reach = %v, want %v", got, want)
	}
	if !strings.Contains(detail, "jira") || !strings.Contains(detail, "create, search") {
		t.Errorf("toolkit detail = %q", detail)
	}
	if attached := Attachments(draft); len(attached) != 1 {
		t.Errorf("attachments = %v", attached)
	}
	if again := Reach(draft, draft, ReachOptions{}); len(again) != 0 {
		t.Errorf("a reference that was there already is new: %+v", again)
	}
}

func TestEdgesOfADecisionNodeAndNumbersThatDifferOnlyInType(t *testing.T) {
	node := map[string]any{"id": "d", "type": "decision", "nodes": []any{"a", "b"}, "default_output": "END"}
	if edges := Edges(node); len(edges) != 3 {
		t.Fatalf("edges = %+v", edges)
	}
	base := &Doc{Nodes: []map[string]any{{"id": "n", "type": "code", "retries": 3}}}
	draft := &Doc{Nodes: []map[string]any{{"id": "n", "type": "code", "retries": float64(3)}}}
	if len(Reach(base, draft, ReachOptions{})) != 0 || len(Diff(base, draft).NodesChanged) != 0 {
		t.Fatal("3 and 3.0 count as a change")
	}
}

func TestTheValidatorMarksAStructuralFailure(t *testing.T) {
	for name, raw := range map[string]string{"empty nodes": "state: {}\nentry_point: a\nnodes: []\n", "not yaml": "a: [", "empty": " "} {
		if report := Validate(Options{Trigger: "chat"}, raw); !report.Structural || report.OK {
			t.Errorf("%s: %+v", name, report)
		}
	}
	if report := Validate(Options{Trigger: "chat"}, "state: {}\nentry_point: a\nnodes:\n- id: a\n  type: llm\n  transition: nowhere\n"); report.Structural {
		t.Error("a missing edge target is not structural")
	}
}
