package repos

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type mockHTTPEffectStore struct {
	claimOK        bool
	scopesByID     map[string]mockScopeRow
	defBound       bool
	rule           app.Rule
	existingRows   map[int32]httpEffectRow
	inserted       bool
	scopeLockCount int
}

type mockScopeRow struct {
	wire     []byte
	digest   string
	parentID *string
}

func (m *mockHTTPEffectStore) WithinTx(ctx context.Context, _ pgx.TxOptions, fn func(sqlExecutor) error) error {
	return fn(m)
}

func (m *mockHTTPEffectStore) Query(context.Context, string, ...any) (sqlRows, error) {
	return nil, errors.New("unexpected Query")
}

func (m *mockHTTPEffectStore) QueryRow(_ context.Context, query string, args ...any) sqlRow {
	switch {
	case strings.Contains(query, "FROM elitea_runtime.execution_jobs j") && strings.Contains(query, "JOIN elitea_runtime.execution_claims c") && strings.Contains(query, "FOR SHARE OF j,c"):
		if !m.claimOK {
			return valuesRow{err: pgx.ErrNoRows}
		}
		claimID, _ := args[2].(string)
		return valuesRow{values: []any{claimID}}
	case strings.Contains(query, "FROM elitea_runtime.execution_saved_child_scopes"):
		m.scopeLockCount++
		scopeID, _ := args[2].(string)
		row, ok := m.scopesByID[scopeID]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{bytes.Clone(row.wire), row.digest, row.parentID}}
	case strings.Contains(query, "FROM elitea_runtime.execution_saved_child_definitions"):
		if !m.defBound {
			return valuesRow{err: pgx.ErrNoRows}
		}
		thread, _ := args[4].(string)
		return valuesRow{values: []any{thread}}
	case strings.Contains(query, "FROM elitea_runtime.http_action_rules"):
		now := time.Now()
		var configurationID any
		if m.rule.ConfigurationID != nil {
			configurationID = *m.rule.ConfigurationID
		}
		return valuesRow{values: []any{
			m.rule.ID,
			m.rule.ProjectID,
			m.rule.Revision,
			m.rule.Name,
			m.rule.Origin,
			m.rule.PathTemplate,
			m.rule.Method,
			m.rule.QueryNames,
			configurationID,
			m.rule.Toolkit,
			m.rule.Tool,
			m.rule.OutputBucket,
			m.rule.Replay,
			m.rule.Enabled,
			m.rule.UpdatedBy,
			now,
			now,
		}}
	case strings.Contains(query, "FROM elitea_runtime.execution_http_effects"):
		attempt, _ := args[3].(int32)
		row, ok := m.existingRows[attempt]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{
			row.state,
			row.effect,
			row.inputsDigest,
			row.bindingDigest,
			row.requestDigest,
			row.claimID,
			row.expired,
			row.receiptWire,
			row.ruleWire,
			row.requestBytes,
			row.savedScopeID,
			row.savedScopeRevision,
			row.savedScopeDigest,
			row.savedGraphThread,
		}}
	default:
		return valuesRow{err: errors.New("unexpected query: " + query)}
	}
}

func (m *mockHTTPEffectStore) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "INSERT INTO elitea_runtime.execution_http_effects") {
		m.inserted = true
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func savedChildEffectFixture(t *testing.T, parentPurposes []scope.Purpose) (app.Admission, app.Invocation, app.Intent, map[string]mockScopeRow, scope.Reference) {
	t.Helper()
	execID := "0123456789abcdef0123456789abcdef"
	const childYAML = `entry_point: send
nodes:
  - id: send
    type: http
    revision: 2
    operation: items.create
    request: {}
    response: {mode: json}
    output: [res]
    transition: END
`
	raw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": childYAML})
	if err != nil {
		t.Fatal(err)
	}
	raw, err = storage.FreezeHTTPChildVersion(g7App(11), g7Version(12), raw)
	if err != nil {
		t.Fatal(err)
	}
	full := scope.FrozenDefinitionDigest(g7Project(7), g7App(11), g7Version(12), raw)
	srcWire, err := scope.NewSourceWire(g7Project(7), objectids.UserIDFromTestNumber(9), g7App(11), g7Version(12), raw)
	if err != nil {
		t.Fatal(err)
	}
	srcRef := srcWire.Reference()
	rootInput := scope.Digest([]byte("root-input"))

	parentWire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         execID,
		Generation:          1,
		TenantID:            "tenant-a",
		ResourceProjectID:   g7Project(7),
		ProjectionProjectID: g7Project(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     rootInput,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  "e1:root",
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
			AdmittedThreads: []string{"m1:item-0"},
		},
		Selected: scope.SavedSelector{ApplicationID: g7App(11), VersionID: g7Version(12), FrozenDefinitionSHA256: full},
		Members: []scope.Member{{
			MemberPath:             "",
			ThreadID:               "m1:item-0",
			ApplicationID:          g7App(11),
			VersionID:              g7Version(12),
			FrozenDefinitionSHA256: full,
			YAMLSHA256:             scope.Digest([]byte(childYAML)),
			AllowedNodeIDs:         []string{"worker"},
			SourceReference:        &srcRef,
		}},
		RequestedPurposes: append([]scope.Purpose(nil), parentPurposes...),
		Purposes:          append([]scope.Purpose(nil), parentPurposes...),
	}
	parentWire.Canonicalize()
	parentRef := parentWire.Reference()

	leafThread := "m1:item-0/pt1:durable-tool"
	leafWire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         execID,
		Generation:          1,
		TenantID:            "tenant-a",
		ResourceProjectID:   g7Project(7),
		ProjectionProjectID: g7Project(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     rootInput,
		Parent:              &parentRef,
		Family: scope.OriginalFamily{
			Kind:                   "agent_native",
			ParentThreadID:         "m1:item-0",
			ChildThreadID:          leafThread,
			NodeID:                 storage.SavedApplicationCallName(g7App(11), g7Version(12)),
			Ordinal:                1,
			OriginalInvocationID:   "inv-1",
			OriginalCallID:         "call-1",
			OriginalBatchSHA256:    scope.Digest([]byte("batch-1")),
			OriginalLineageWireB64: "YQ==",
			InputSHA256:            scope.Digest([]byte("{}")),
			CatalogSHA256:          scope.Digest([]byte("cat")),
			AdmittedThreads:        []string{leafThread},
		},
		Selected: scope.SavedSelector{ApplicationID: g7App(11), VersionID: g7Version(12), FrozenDefinitionSHA256: full},
		Members: []scope.Member{{
			MemberPath:             "",
			ThreadID:               leafThread,
			ApplicationID:          g7App(11),
			VersionID:              g7Version(12),
			FrozenDefinitionSHA256: full,
			YAMLSHA256:             scope.Digest([]byte(childYAML)),
			AllowedNodeIDs:         []string{"send"},
			SourceReference:        &srcRef,
		}},
		RequestedPurposes: []scope.Purpose{scope.NestedHTTP},
		Purposes:          []scope.Purpose{scope.NestedHTTP},
	}
	leafWire.Canonicalize()
	leafRef := leafWire.Reference()

	snap, err := app.FreezeSnapshot(g7App(11), g7Version(12), childYAML)
	if err != nil {
		t.Fatal(err)
	}
	binding := snap.Nodes[0].BindingDigest
	inputs := []byte(`{}`)
	inv := app.Invocation{
		SchemaVersion: app.Schema,
		NodeID:        "send",
		ThreadID:      leafThread,
		Step:          3,
		Attempt:       0,
		BindingDigest: binding,
		InputsB64:     base64.StdEncoding.EncodeToString(inputs),
		InputsDigest:  app.Digest(inputs),
		ScopeRef:      &app.ScopeRef{ScopeID: leafRef.ScopeID, Revision: leafRef.Revision, DigestSHA256: leafRef.DigestSHA256},
	}
	inv.ActivationID = app.VisitID(inv.ThreadID, inv.NodeID, inv.Step, app.BindingBytes(binding))
	inv, err = app.ParseInvocation(inv)
	if err != nil {
		t.Fatal(err)
	}
	rule := app.Rule{
		ID:           objectids.ObjectIDFromTestNumber(5),
		ProjectID:    g7Project(7),
		Revision:     1,
		Name:         "items.create",
		Origin:       "https://api.example.com",
		PathTemplate: "/items",
		Method:       "GET",
		Toolkit:      "items",
		Tool:         "create",
		OutputBucket: "outputs",
		Replay:       app.ReplayNever,
		Enabled:      true,
		UpdatedBy:    objectids.UserIDFromTestNumber(9),
	}
	rule.Normalize()
	tpl, err := snap.Verify(g7App(11), g7Version(12), childYAML, inv)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := app.Render(rule, tpl, inputs)
	if err != nil {
		t.Fatal(err)
	}
	admitted := app.Admission{
		ExecutionID:      execID,
		Generation:       1,
		ProjectID:        g7Project(7),
		ActorID:          objectids.UserIDFromTestNumber(9),
		ClaimID:          "claim-1",
		LeaseEpoch:       1,
		SavedChildScope:  inv.ScopeRef,
		SavedChildThread: leafThread,
	}
	intent := app.Intent{
		EffectID:         app.EffectID(execID, 1, inv),
		Rule:             rule,
		RequestWire:      rendered.Wire,
		RequestDigest:    rendered.Digest,
		Retryable:        true,
		DispatchDeadline: time.Now().Add(time.Minute),
	}
	parentID := parentRef.ScopeID
	scopes := map[string]mockScopeRow{
		parentRef.ScopeID: {wire: parentWire.CanonicalBytes(), digest: parentRef.DigestSHA256, parentID: nil},
		leafRef.ScopeID:   {wire: leafWire.CanonicalBytes(), digest: leafRef.DigestSHA256, parentID: &parentID},
	}
	return admitted, inv, intent, scopes, parentRef
}

func TestHTTPActionRepositoryBeginLocksAncestorChainAndRejectsRetiredAncestorOrCrossScopeRetry(t *testing.T) {
	admitted, inv, intent, scopes, parentRef := savedChildEffectFixture(t, []scope.Purpose{scope.NestedHTTP})

	// 1. Happy path: active leaf + active parent + bound definition -> Begin dispatches and locks both scopes.
	store := &mockHTTPEffectStore{
		claimOK:    true,
		scopesByID: scopes,
		defBound:   true,
		rule:       intent.Rule,
	}
	repo := &HTTPActionRepository{store: store}
	receipt, dispatch, err := repo.Begin(t.Context(), admitted, inv, intent)
	if err != nil || !dispatch || !store.inserted || receipt.State != "dispatching" || store.scopeLockCount != 2 {
		t.Fatalf("happy Begin failed: dispatch=%v inserted=%v locks=%d err=%v", dispatch, store.inserted, store.scopeLockCount, err)
	}

	// 2. Retired/missing ancestor TOCTOU: leaf active, parent retired (pgx.ErrNoRows) -> PolicyDenied (SEC-5D3-02).
	retiredParentScopes := map[string]mockScopeRow{
		admitted.SavedChildScope.ScopeID: scopes[admitted.SavedChildScope.ScopeID],
	}
	retiredStore := &mockHTTPEffectStore{
		claimOK:    true,
		scopesByID: retiredParentScopes,
		defBound:   true,
		rule:       intent.Rule,
	}
	if _, dispatch, err := (&HTTPActionRepository{store: retiredStore}).Begin(t.Context(), admitted, inv, intent); dispatch || app.FailureCode(err) != app.CodePolicyDenied || retiredStore.inserted {
		t.Fatalf("retired ancestor was not refused in Begin: dispatch=%v err=%v", dispatch, err)
	}

	// 3. Missing execution_saved_child_definitions binding -> PolicyDenied (SEC-5D3-02).
	unboundStore := &mockHTTPEffectStore{
		claimOK:    true,
		scopesByID: scopes,
		defBound:   false,
		rule:       intent.Rule,
	}
	if _, dispatch, err := (&HTTPActionRepository{store: unboundStore}).Begin(t.Context(), admitted, inv, intent); dispatch || app.FailureCode(err) != app.CodePolicyDenied || unboundStore.inserted {
		t.Fatalf("missing saved_child_definitions row was not refused: dispatch=%v err=%v", dispatch, err)
	}

	// 4. Parent scope lacks NestedHTTP purpose -> PolicyDenied (SEC-5D3-02).
	admittedNoParentHTTP, inv2, intent2, scopesNoParentHTTP, _ := savedChildEffectFixture(t, []scope.Purpose{scope.CodeRecovery})
	narrowParentStore := &mockHTTPEffectStore{
		claimOK:    true,
		scopesByID: scopesNoParentHTTP,
		defBound:   true,
		rule:       intent2.Rule,
	}
	if _, dispatch, err := (&HTTPActionRepository{store: narrowParentStore}).Begin(t.Context(), admittedNoParentHTTP, inv2, intent2); dispatch || app.FailureCode(err) != app.CodePolicyDenied {
		t.Fatalf("ancestor without NestedHTTP was not refused: dispatch=%v err=%v", dispatch, err)
	}

	// 5. Cross-scope retry (Attempt == 1 where Attempt == 0 belonged to another scope_id) -> CodeNonDetermined (SEC-5D3-02).
	retryInv := inv
	retryInv.Attempt = 1
	retryIntent := intent
	retryIntent.EffectID = app.EffectID(admitted.ExecutionID, admitted.Generation, retryInv)
	otherScopeID := parentRef.ScopeID
	rev := int64(1)
	otherDigest := parentRef.DigestSHA256
	thread := admitted.SavedChildThread
	prevRow := httpEffectRow{
		state:              "failed",
		effect:             app.EffectID(admitted.ExecutionID, admitted.Generation, inv),
		inputsDigest:       inv.InputsDigest,
		bindingDigest:      inv.BindingDigest,
		requestDigest:      intent.RequestDigest,
		claimID:            admitted.ClaimID,
		ruleWire:           intent.Rule.PolicyWire(),
		requestBytes:       intent.RequestWire,
		savedScopeID:       &otherScopeID,
		savedScopeRevision: &rev,
		savedScopeDigest:   &otherDigest,
		savedGraphThread:   &thread,
	}
	retryStore := &mockHTTPEffectStore{
		claimOK:      true,
		scopesByID:   scopes,
		defBound:     true,
		rule:         intent.Rule,
		existingRows: map[int32]httpEffectRow{0: prevRow},
	}
	if _, dispatch, err := (&HTTPActionRepository{store: retryStore}).Begin(t.Context(), admitted, retryInv, retryIntent); dispatch || app.FailureCode(err) != app.CodeNonDetermined || retryStore.inserted {
		t.Fatalf("cross-scope retry was not refused with CodeNonDetermined: dispatch=%v err=%v", dispatch, err)
	}

	// 6. Lookup with mismatched saved-child scope on existing row -> CodeNonDetermined (SEC-5D3-06).
	lookupStore := &mockHTTPEffectStore{
		existingRows: map[int32]httpEffectRow{0: prevRow},
	}
	if _, found, err := (&HTTPActionRepository{store: lookupStore}).Lookup(t.Context(), admitted, inv); found || app.FailureCode(err) != app.CodeNonDetermined {
		t.Fatalf("Lookup cross-scope mismatch got found=%v err=%v, want CodeNonDetermined", found, err)
	}
}
