package repos

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	recovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/noderecovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"
)

type httpProofRow struct {
	record httpRecoveryRecord
	err    error
}

func (row httpProofRow) Scan(dest ...any) error {
	if row.err != nil {
		return row.err
	}
	r := row.record
	actorText := ""
	if r.actorID.Valid() {
		actorText = r.actorID.String()
	}
	values := []any{r.state, r.activation, r.effect, r.requestDigest, r.bindingDigest, r.policyDigest, r.outputBucket, r.request, r.receiptWire, r.receiptSHA, r.input, r.tenant, r.project, r.projection, actorText, r.inputs, r.ruleWire, r.inputsDigest, r.attempt, r.savedScopeID, r.savedScopeRevision, r.savedScopeDigest, r.savedGraphThread}
	if len(dest) != len(values) {
		return errors.New("invalid scan")
	}
	for i, value := range values {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(value))
	}
	return nil
}

type httpProofTX struct {
	record httpRecoveryRecord
	err    error
	reads  int
}

func (tx *httpProofTX) QueryRow(_ context.Context, _ string, _ ...any) sqlRow {
	tx.reads++
	return httpProofRow{record: tx.record, err: tx.err}
}
func (*httpProofTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	panic("proof issuer mutated state")
}
func (*httpProofTX) Query(context.Context, string, ...any) (sqlRows, error) {
	panic("proof issuer expanded scope")
}

const httpProofPipeline = `entry_point: fetch
nodes:
  - id: fetch
    type: http
    revision: 2
    operation: tracker.create_item
    request:
      path: {item: {from: item_key}}
      body: {kind: json, value: {a: 2, n: 1}}
    response: {mode: json}
    output: [report]
    transition: END
`

// httpProofFixture is a committed revision-2 effect built through the real
// freeze, render, effect-id and projection contracts.
func httpProofFixture(t *testing.T) (string, uint64, recovery.Receipt, httpRecoveryRecord) {
	t.Helper()
	// Main runtime IDs are hex encodings of 16 random bytes, not UUIDs.
	execution, generation := "0123456789abcdef0123456789abcdef", uint64(2)
	snapshot, err := app.FreezeSnapshot(g7App(31), g7Version(41), httpProofPipeline)
	if err != nil || snapshot == nil {
		t.Fatal(err)
	}
	application, _ := json.Marshal(map[string]any{"id": objectids.ApplicationIDFromTestNumber(31).String(), "version_id": objectids.ApplicationVersionIDFromTestNumber(41).String(), "version_details": map[string]any{"instructions": httpProofPipeline, "http_action_snapshot": snapshot}})
	input, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{ThreadId: proto.String("root-thread"), Application: application})
	if err != nil {
		t.Fatal(err)
	}
	rule := app.Rule{ID: objectids.ObjectIDFromTestNumber(5), ProjectID: g7Project(7), Revision: 3, Name: "tracker.create_item", Origin: "https://api.example.com", PathTemplate: "/items/{item}", Method: "POST", ConfigurationID: ruleConfiguration(9), Toolkit: "tracker", Tool: "create_item", OutputBucket: "outputs", Enabled: true}
	rule.Normalize()
	inputs := []byte(`{"path":{"item":"i-1"}}`)
	thread := app.RootGraphThread("tenant", g7Project(7), g7Project(7), "root-thread")
	node := snapshot.Nodes[0]
	inv := app.Invocation{SchemaVersion: app.Schema, NodeID: "fetch", ThreadID: thread, Step: 3, Attempt: 1, BindingDigest: node.BindingDigest, InputsB64: base64.StdEncoding.EncodeToString(inputs), InputsDigest: app.Digest(inputs)}
	inv.ActivationID = app.VisitID(thread, "fetch", 3, app.BindingBytes(node.BindingDigest))
	inv, err = app.ParseInvocation(inv)
	if err != nil {
		t.Fatal(err)
	}
	template, err := snapshot.Verify(g7App(31), g7Version(41), httpProofPipeline, inv)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := app.Render(rule, template, inputs)
	if err != nil {
		t.Fatal(err)
	}
	effect := app.EffectID(execution, generation, inv)
	projection, failure := app.Project(rendered.Request, 200, "application/json", []byte(`null`), nil)
	if failure != "" {
		t.Fatal(failure)
	}
	receipt := app.Receipt{SchemaVersion: app.ReceiptSchema, ActivationID: inv.ActivationID, RequestDigest: rendered.Digest, BindingDigest: node.BindingDigest, EffectID: effect, State: "completed", Result: projection}
	wire, _ := json.Marshal(receipt)
	sha := app.Digest(wire)
	inputsDigest := app.Digest(inputs)
	record := httpRecoveryRecord{state: "completed", activation: inv.ActivationID, effect: effect, requestDigest: rendered.Digest, bindingDigest: node.BindingDigest, policyDigest: rule.PolicyDigest(), outputBucket: "outputs", request: rendered.Wire, receiptWire: wire, receiptSHA: &sha, input: input, tenant: "tenant", project: g7Project(7), projection: g7Project(7), inputs: inputs, ruleWire: rule.PolicyWire(), inputsDigest: &inputsDigest, attempt: 1}
	journal := recovery.Receipt{Schema: recovery.Schema, ActivationID: strings.Repeat("c", 64), JournalRevision: 4, NodeID: "fetch", GraphThread: thread, Step: 3, Attempt: 1, FailureClass: "invalid_result", StopReason: "effect_reconciliation_required", ReplaySafety: recovery.ReplaySafety{Kind: "completed_external_effect", ReceiptID: effect}, AllowedActions: []string{"resume_result"}}
	if journal.Validate() != nil {
		t.Fatal("journal fixture invalid")
	}
	return execution, generation, journal, record
}

func TestHTTPRecoveryProofIssuesOnlyExactCommittedOwnerReceipt(t *testing.T) {
	execution, generation, journal, record := httpProofFixture(t)
	tx := &httpProofTX{record: record}
	owner := NewHTTPActionRecoveryProofProvider()
	raw, err := owner.VerifyNodeRecoveryEffect(t.Context(), tx, execution, generation, journal, "resume_result")
	if err != nil {
		t.Fatal(err)
	}
	proof, err := recovery.DecodeOwnerProof(raw, execution, generation, journal, "resume_result")
	if err != nil || proof.Kind != "committed_result" || proof.ActivationID == record.activation || proof.EffectID != record.effect || proof.OwnerReceiptSHA256 != *record.receiptSHA {
		t.Fatalf("wrong owner proof: %v", err)
	}
	returned, err := owner.ReadNodeRecoveryHTTPResult(t.Context(), tx, execution, generation, journal, raw)
	if err != nil || string(returned) != string(record.receiptWire) || tx.reads != 2 {
		t.Fatal("read-only exact receipt redemption failed")
	}
	returned[0] = 'x'
	if record.receiptWire[0] == 'x' {
		t.Fatal("result source aliased immutable receipt bytes")
	}
}

func TestHTTPRecoveryProofNeverTreatsAbsenceFailureOrDispatchAmbiguityAsNoEffect(t *testing.T) {
	execution, generation, journal, record := httpProofFixture(t)
	for _, state := range []string{"dispatching", "uncertain", "failed", "missing"} {
		tx := &httpProofTX{record: record}
		tx.record.state = state
		if state == "missing" {
			tx.err = pgx.ErrNoRows
		}
		raw, err := NewHTTPActionRecoveryProofProvider().VerifyNodeRecoveryEffect(t.Context(), tx, execution, generation, journal, "resume_result")
		if err == nil || raw != nil || tx.reads != 1 {
			t.Fatal("non-committed evidence authorized recovery")
		}
	}
	tx := &httpProofTX{record: record}
	if raw, err := NewHTTPActionRecoveryProofProvider().VerifyNodeRecoveryEffect(t.Context(), tx, execution, generation, journal, "retry"); err == nil || raw != nil || tx.reads != 0 {
		t.Fatal("HTTP owner invented no-effect proof")
	}
}

func TestHTTPRecoveryProofBindsOriginalEffectNodeVisitVersionAndWire(t *testing.T) {
	execution, generation, journal, original := httpProofFixture(t)
	for _, mutate := range []func(*httpRecoveryRecord, *recovery.Receipt){
		func(r *httpRecoveryRecord, _ *recovery.Receipt) {
			r.request = []byte(strings.Replace(string(r.request), `"n":1`, `"n":1.0`, 1))
		},
		// The stored inputs, the stored rule and the attempt all re-render.
		func(r *httpRecoveryRecord, _ *recovery.Receipt) { r.inputs = []byte(`{"path":{"item":"i-2"}}`) },
		func(r *httpRecoveryRecord, _ *recovery.Receipt) {
			r.ruleWire = []byte(strings.Replace(string(r.ruleWire), `"origin":"https://api.example.com"`, `"origin":"https://evil.example.com"`, 1))
		},
		func(r *httpRecoveryRecord, _ *recovery.Receipt) { r.policyDigest = strings.Repeat("e", 64) },
		func(r *httpRecoveryRecord, _ *recovery.Receipt) { r.attempt = 0 },
		func(r *httpRecoveryRecord, _ *recovery.Receipt) { r.inputsDigest = nil },
		func(r *httpRecoveryRecord, _ *recovery.Receipt) { r.bindingDigest = strings.Repeat("a", 64) },
		func(r *httpRecoveryRecord, _ *recovery.Receipt) {
			r.receiptWire = append([]byte(" "), r.receiptWire...)
		},
		func(r *httpRecoveryRecord, _ *recovery.Receipt) {
			var input runtimev1.AgentExecutionInputV1
			_ = proto.Unmarshal(r.input, &input)
			var appFields map[string]json.RawMessage
			_ = json.Unmarshal(input.Application, &appFields)
			appFields["version_id"] = json.RawMessage(`42`)
			input.Application, _ = json.Marshal(appFields)
			r.input, _ = proto.Marshal(&input)
		},
		func(_ *httpRecoveryRecord, j *recovery.Receipt) { j.Step++ },
		func(_ *httpRecoveryRecord, j *recovery.Receipt) { j.NodeID = "other" },
		func(_ *httpRecoveryRecord, j *recovery.Receipt) { j.GraphThread += "/child" },
		func(r *httpRecoveryRecord, _ *recovery.Receipt) {
			var receipt app.Receipt
			_ = json.Unmarshal(r.receiptWire, &receipt)
			receipt.Result.Data.Kind = "text"
			r.receiptWire, _ = json.Marshal(receipt)
			sha := app.Digest(r.receiptWire)
			r.receiptSHA = &sha
		},
	} {
		record := original
		changed := journal
		mutate(&record, &changed)
		tx := &httpProofTX{record: record}
		if raw, err := NewHTTPActionRecoveryProofProvider().VerifyNodeRecoveryEffect(t.Context(), tx, execution, generation, changed, "resume_result"); err == nil || raw != nil {
			t.Fatal("tampered owning relation issued proof")
		}
	}
}

func TestHTTPRecoveryProofRedemptionRequiresByteIdenticalAuthorizedProof(t *testing.T) {
	execution, generation, journal, record := httpProofFixture(t)
	owner := NewHTTPActionRecoveryProofProvider()
	tx := &httpProofTX{record: record}
	raw, err := owner.VerifyNodeRecoveryEffect(t.Context(), tx, execution, generation, journal, "resume_result")
	if err != nil {
		t.Fatal(err)
	}
	for _, changed := range [][]byte{append([]byte(" "), raw...), []byte(strings.Replace(string(raw), `"expected_revision":4`, `"expected_revision":5`, 1))} {
		if _, err := owner.ReadNodeRecoveryHTTPResult(t.Context(), tx, execution, generation, journal, changed); err == nil {
			t.Fatal("unauthorized proof replacement redeemed result")
		}
	}
}

type savedChildRecoveryTX struct {
	record      httpRecoveryRecord
	rootSource  scope.SourceWire
	rootRaw     []byte
	childSource scope.SourceWire
	childRaw    []byte
	scopeWire   []byte
	scopeActive bool
}

func (tx *savedChildRecoveryTX) QueryRow(_ context.Context, query string, args ...any) sqlRow {
	switch {
	case strings.Contains(query, "FROM elitea_runtime.execution_http_effects h"):
		return httpProofRow{record: tx.record}
	case strings.Contains(query, "FROM elitea_runtime.execution_definition_source_refs r"):
		sourceID, _ := args[0].(string)
		if sourceID == tx.rootSource.SourceID {
			return valuesRow{values: []any{tx.rootSource.CanonicalBytes(), tx.rootRaw}}
		}
		if sourceID == tx.childSource.SourceID {
			return valuesRow{values: []any{tx.childSource.CanonicalBytes(), tx.childRaw}}
		}
		return valuesRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "FROM elitea_runtime.execution_saved_child_scopes"):
		if !tx.scopeActive {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{tx.scopeWire, scope.Digest(tx.scopeWire)}}
	case strings.Contains(query, "FROM elitea_runtime.execution_saved_child_definitions"):
		return valuesRow{values: []any{tx.childRaw}}
	default:
		return valuesRow{err: errors.New("unexpected query: " + query)}
	}
}
func (*savedChildRecoveryTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	panic("proof issuer mutated state")
}
func (*savedChildRecoveryTX) Query(context.Context, string, ...any) (sqlRows, error) {
	panic("proof issuer expanded scope")
}

func TestHTTPRecoveryProofSavedChildScopeEnforcement(t *testing.T) {
	// Proves saved-child HTTP recovery verifies active scope, exact thread,
	// allowed node, and child frozen snapshot inside the recovery transaction (SEC-5D3-06).
	execution, generation := "0123456789abcdef0123456789abcdef", uint64(2)
	const rootYAML = `entry_point: each
nodes:
  - id: each
    type: map
    worker: worker
  - id: worker
    type: agent
    tool: child_pipe
`
	rootRaw, _ := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": rootYAML})
	rootRaw, err := storage.FreezeHTTPChildVersion(g7App(11), g7Version(12), rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	rootSrc, err := scope.NewSourceWire(g7Project(7), objectids.UserIDFromTestNumber(9), g7App(11), g7Version(12), rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	rootSrcRef := rootSrc.Reference()

	childRaw, _ := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": httpProofPipeline})
	childRaw, err = storage.FreezeHTTPChildVersion(g7App(31), g7Version(41), childRaw)
	if err != nil {
		t.Fatal(err)
	}
	childFull := scope.FrozenDefinitionDigest(g7Project(7), g7App(31), g7Version(41), childRaw)
	childSrc, err := scope.NewSourceWire(g7Project(7), objectids.UserIDFromTestNumber(9), g7App(31), g7Version(41), childRaw)
	if err != nil {
		t.Fatal(err)
	}
	childSrcRef := childSrc.Reference()

	application, _ := json.Marshal(map[string]any{
		"id":                g7App(11),
		"version_id":        g7Version(12),
		"source_definition": rootSrcRef,
		"version_details":   map[string]any{"instructions": rootYAML},
	})
	input, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{ThreadId: proto.String("root-thread"), Application: application})
	if err != nil {
		t.Fatal(err)
	}
	rootThread := app.RootGraphThread("tenant", g7Project(7), g7Project(7), "root-thread")
	childThread := "m1:item-0/worker"

	rootFull := scope.FrozenDefinitionDigest(g7Project(7), g7App(11), g7Version(12), rootRaw)
	wire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         execution,
		Generation:          generation,
		TenantID:            "tenant",
		ResourceProjectID:   g7Project(7),
		ProjectionProjectID: g7Project(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     scope.Digest(input),
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  rootThread,
			ChildThreadID:   "m1:item-0",
			NodeID:          "each",
			OwnedNodeID:     "worker",
			GraphStep:       1,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			WorkerSHA256:    scope.Digest([]byte("w")),
			SourceSHA256:    scope.Digest([]byte("s")),
			CatalogSHA256:   scope.Digest([]byte("c")),
			AdmittedThreads: []string{"m1:item-0", childThread},
		},
		Selected: scope.SavedSelector{ApplicationID: g7App(11), VersionID: g7Version(12), FrozenDefinitionSHA256: rootFull},
		Members: []scope.Member{
			{MemberPath: "", ThreadID: "m1:item-0", ApplicationID: g7App(11), VersionID: g7Version(12), FrozenDefinitionSHA256: rootFull, YAMLSHA256: scope.Digest([]byte(rootYAML)), AllowedNodeIDs: []string{"worker"}, SourceReference: &rootSrcRef},
			{MemberPath: "worker", ThreadID: childThread, ApplicationID: g7App(31), VersionID: g7Version(41), FrozenDefinitionSHA256: childFull, YAMLSHA256: scope.Digest([]byte(httpProofPipeline)), AllowedNodeIDs: []string{"fetch"}, SourceReference: &childSrcRef},
		},
		RequestedPurposes: []scope.Purpose{scope.NestedHTTP},
		Purposes:          []scope.Purpose{scope.NestedHTTP},
	}
	wire.Canonicalize()
	scopeRef := wire.Reference()
	scopeWireBytes := wire.CanonicalBytes()

	childSnap, err := app.FreezeSnapshot(g7App(31), g7Version(41), httpProofPipeline)
	if err != nil {
		t.Fatal(err)
	}
	rule := app.Rule{ID: objectids.ObjectIDFromTestNumber(5), ProjectID: g7Project(7), Revision: 3, Name: "tracker.create_item", Origin: "https://api.example.com", PathTemplate: "/items/{item}", Method: "POST", ConfigurationID: ruleConfiguration(9), Toolkit: "tracker", Tool: "create_item", OutputBucket: "outputs", Enabled: true}
	rule.Normalize()
	inputs := []byte(`{"path":{"item":"i-1"}}`)
	node := childSnap.Nodes[0]
	inv := app.Invocation{
		SchemaVersion: app.Schema,
		NodeID:        "fetch",
		ThreadID:      childThread,
		Step:          3,
		Attempt:       1,
		BindingDigest: node.BindingDigest,
		InputsB64:     base64.StdEncoding.EncodeToString(inputs),
		InputsDigest:  app.Digest(inputs),
		ScopeRef:      &app.ScopeRef{ScopeID: scopeRef.ScopeID, Revision: scopeRef.Revision, DigestSHA256: scopeRef.DigestSHA256},
	}
	inv.ActivationID = app.VisitID(childThread, "fetch", 3, app.BindingBytes(node.BindingDigest))
	inv, err = app.ParseInvocation(inv)
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := childSnap.Verify(g7App(31), g7Version(41), httpProofPipeline, inv)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := app.Render(rule, tpl, inputs)
	if err != nil {
		t.Fatal(err)
	}
	effect := app.EffectID(execution, generation, inv)
	projection, failure := app.Project(rendered.Request, 200, "application/json", []byte(`null`), nil)
	if failure != "" {
		t.Fatal(failure)
	}
	receipt := app.Receipt{SchemaVersion: app.ReceiptSchema, ActivationID: inv.ActivationID, RequestDigest: rendered.Digest, BindingDigest: node.BindingDigest, EffectID: effect, State: "completed", Result: projection}
	receiptWire, _ := json.Marshal(receipt)
	receiptSHA := app.Digest(receiptWire)
	inputsDigest := app.Digest(inputs)
	scopeID := scopeRef.ScopeID
	scopeRev := int64(1)
	scopeDigest := scopeRef.DigestSHA256
	record := httpRecoveryRecord{
		state:              "completed",
		activation:         inv.ActivationID,
		effect:             effect,
		requestDigest:      rendered.Digest,
		bindingDigest:      node.BindingDigest,
		policyDigest:       rule.PolicyDigest(),
		outputBucket:       "outputs",
		request:            rendered.Wire,
		receiptWire:        receiptWire,
		receiptSHA:         &receiptSHA,
		input:              input,
		tenant:             "tenant",
		project:            g7Project(7),
		projection:         g7Project(7),
		actorID:            objectids.UserIDFromTestNumber(9),
		inputs:             inputs,
		ruleWire:           rule.PolicyWire(),
		inputsDigest:       &inputsDigest,
		attempt:            1,
		savedScopeID:       &scopeID,
		savedScopeRevision: &scopeRev,
		savedScopeDigest:   &scopeDigest,
		savedGraphThread:   &childThread,
	}
	journal := recovery.Receipt{
		Schema:          recovery.Schema,
		ActivationID:    strings.Repeat("c", 64),
		JournalRevision: 4,
		NodeID:          "fetch",
		GraphThread:     childThread,
		Step:            3,
		Attempt:         1,
		FailureClass:    "invalid_result",
		StopReason:      "effect_reconciliation_required",
		ReplaySafety:    recovery.ReplaySafety{Kind: "completed_external_effect", ReceiptID: effect},
		AllowedActions:  []string{"resume_result"},
	}

	scopesRepo := &ExecutionChildScopesRepository{purposes: map[scope.Purpose]bool{scope.NestedHTTP: true}}
	provider := NewHTTPActionRecoveryProofProvider().WithSavedChildScopes(scopesRepo)
	tx := &savedChildRecoveryTX{
		record:      record,
		rootSource:  rootSrc,
		rootRaw:     rootRaw,
		childSource: childSrc,
		childRaw:    childRaw,
		scopeWire:   scopeWireBytes,
		scopeActive: true,
	}

	// Positive proof & receipt redemption for saved-child HTTP effect.
	rawProof, err := provider.VerifyNodeRecoveryEffect(t.Context(), tx, execution, generation, journal, "resume_result")
	if err != nil {
		t.Fatalf("saved-child recovery proof failed: %v", err)
	}
	redeemed, err := provider.ReadNodeRecoveryHTTPResult(t.Context(), tx, execution, generation, journal, rawProof)
	if err != nil || string(redeemed) != string(receiptWire) {
		t.Fatalf("saved-child receipt redemption failed: err=%v", err)
	}

	// Negative 1: missing p.scopes refuses saved-child recovery fail closed.
	if _, err := NewHTTPActionRecoveryProofProvider().VerifyNodeRecoveryEffect(t.Context(), tx, execution, generation, journal, "resume_result"); err == nil {
		t.Fatal("missing scopes repository issued saved-child recovery proof")
	}
	// Negative 2: revoked/inactive scope refuses recovery.
	revokedTX := *tx
	revokedTX.scopeActive = false
	if _, err := provider.VerifyNodeRecoveryEffect(t.Context(), &revokedTX, execution, generation, journal, "resume_result"); err == nil {
		t.Fatal("revoked saved-child scope issued recovery proof")
	}
	// Negative 3: wrong thread on journal refuses recovery.
	wrongThread := journal
	wrongThread.GraphThread = "m1:item-1/worker"
	if _, err := provider.VerifyNodeRecoveryEffect(t.Context(), tx, execution, generation, wrongThread, "resume_result"); err == nil {
		t.Fatal("mismatched thread issued saved-child recovery proof")
	}
	// Negative 4: disallowed node refuses recovery.
	wrongNode := journal
	wrongNode.NodeID = "other_node"
	if _, err := provider.VerifyNodeRecoveryEffect(t.Context(), tx, execution, generation, wrongNode, "resume_result"); err == nil {
		t.Fatal("disallowed node issued saved-child recovery proof")
	}
}

// ruleConfiguration is the configuration of a rule that has a credential.
func ruleConfiguration(n uint64) *objectids.ConfigurationID {
	id := objectids.ConfigurationIDFromTestNumber(n)
	return &id
}
