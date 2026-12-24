package repos

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/url"
	"strings"
	"sync"
	"testing"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"
)

// Authored real PostgreSQL acceptance of the migrated owning CHECK. The private
// migrated fixture provides the actual constraint definition; its exact CHECK
// is exercised on the four-column projection inside a rolled-back transaction.
// This isolates SQL NULL semantics without dispatching an effect or inventing
// execution/claim authority. It does not claim FK/runtime integration coverage.
func TestPostgresHTTPChildShapeRejectsEveryPartialNullTuple(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	var definition string
	if err = tx.QueryRow(t.Context(), `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid='elitea_runtime.execution_http_effects'::regclass AND conname='execution_http_effects_saved_child_shape'`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(definition, "CHECK (") {
		t.Fatal("owning check missing")
	}
	if _, err = tx.Exec(t.Context(), `CREATE TEMP TABLE http_child_shape_acceptance(saved_child_scope_id text,saved_child_scope_revision bigint,saved_child_scope_digest text,saved_child_graph_thread text) ON COMMIT DROP`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(t.Context(), `ALTER TABLE http_child_shape_acceptance ADD CONSTRAINT execution_http_effects_saved_child_shape `+definition); err != nil {
		t.Fatal(err)
	}
	// All-null root and complete child retain their original valid shapes.
	for _, values := range [][]any{{nil, nil, nil, nil}, {strings.Repeat("a", 64), int64(1), strings.Repeat("b", 64), "exact-child-thread"}} {
		if _, err = tx.Exec(t.Context(), `INSERT INTO http_child_shape_acceptance VALUES($1,$2,$3,$4)`, values...); err != nil {
			t.Fatal(err)
		}
	}
	// Four single-null cases plus every two/three-null partial tuple: 14 total.
	for mask := 1; mask < 15; mask++ {
		t.Run(fmt.Sprintf("present_mask_%04b", mask), func(t *testing.T) {
			values := []any{nil, nil, nil, nil}
			full := []any{strings.Repeat("a", 64), int64(1), strings.Repeat("b", 64), "exact-child-thread"}
			for index := range values {
				if mask&(1<<index) != 0 {
					values[index] = full[index]
				}
			}
			if _, err := tx.Exec(t.Context(), "SAVEPOINT child_shape_case"); err != nil {
				t.Fatal(err)
			}
			_, err := tx.Exec(t.Context(), `INSERT INTO http_child_shape_acceptance VALUES($1,$2,$3,$4)`, values...)
			var postgres *pgconn.PgError
			if !errors.As(err, &postgres) || postgres.Code != "23514" || postgres.ConstraintName != "execution_http_effects_saved_child_shape" {
				t.Fatalf("partial tuple accepted or failed elsewhere: %v", err)
			}
			if _, err := tx.Exec(t.Context(), "ROLLBACK TO SAVEPOINT child_shape_case"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// End-to-end real PostgreSQL test of the 5d-3 fan-out saved-child HTTP lifecycle:
// RegisterSavedChild -> ReadRegisteredSavedChildScope (proving zero SQLSTATE
// 25006 on SELECT ... FOR SHARE) -> HTTPActionRepository.Begin -> Commit -> Lookup,
// asserting non-null saved_child_scope_* persistence on execution_http_effects.
func TestPostgresSavedChildHTTPScopeRegisterReadBeginCommitLookup(t *testing.T) {
	const fanoutHTTPYAML = `entry_point: each
nodes:
  - id: each
    type: map
    worker: fetch
    max_items: 4
  - id: fetch
    type: http
    revision: 2
    operation: tracker.item
    request:
      path: {item: {from: k}}
      idempotency_key: {from: r, optional: true}
    response: {mode: json}
    output: [out]
`
	w := newHTTPWorld(t, "POST")
	rawVersion, err := json.Marshal(map[string]any{
		"agent_type":   "pipeline",
		"instructions": fanoutHTTPYAML,
	})
	if err != nil {
		t.Fatal(err)
	}
	frozenVersion, err := storage.FreezeHTTPChildVersion(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), rawVersion)
	if err != nil {
		t.Fatal(err)
	}
	frozenDigest := scope.FrozenDefinitionDigest(objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozenVersion)

	var srcRef scope.SourceReference
	if err := w.repo.store.WithinTx(t.Context(), pgx.TxOptions{}, func(tx sqlExecutor) error {
		var err error
		srcRef, err = captureMainSourceReference(t.Context(), tx, objectids.ProjectIDFromTestNumber(1), httpWorldActor, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozenVersion)
		return err
	}); err != nil {
		t.Fatalf("capture root source definition: %v", err)
	}

	snap, err := app.FreezeSnapshot(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), fanoutHTTPYAML)
	if err != nil || snap == nil || len(snap.Nodes) != 1 {
		t.Fatalf("freeze root snapshot: snap=%v err=%v", snap, err)
	}
	applicationJSON, err := json.Marshal(map[string]any{
		"id":                objectids.ApplicationIDFromTestNumber(31),
		"version_id":        "00000000-0000-0000-0000-000000000041",
		"source_definition": srcRef,
		"version_details": map[string]any{
			"instructions":         fanoutHTTPYAML,
			"http_action_snapshot": snap,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:          proto.String("root-thread"),
		Application:       applicationJSON,
		ToolkitGuardrails: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE elitea_runtime.input_bundle_entries SET content_bytes=$1, content_size=$2 WHERE input_bundle_id=$3`,
		payload, len(payload), "bundle-"+httpWorldExecution)

	scopesRepo, err := NewExecutionChildScopesRepository(w.pool, nil, []scope.Purpose{scope.NestedHTTP})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := storage.NewRuntimeSavedChildCatalogSource(scopesRepo)
	if err != nil {
		t.Fatal(err)
	}
	scopesRepo = scopesRepo.WithSavedChildCatalog(catalog)

	identity, _ := url.Parse(effectsWorkload)
	claim := storage.ContentClaim{
		PeerCertificate: &x509.Certificate{URIs: []*url.URL{identity}},
		ExecutionID:     httpWorldExecution,
		Generation:      1,
		ClaimID:         httpWorldClaim,
		FenceToken:      bytes.Repeat([]byte{0x11}, 32),
	}
	rootThread := app.RootGraphThread("1", objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(1), "root-thread")
	childThread := "m1:item-0"
	reg := scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  rootThread,
			ChildThreadID:   childThread,
			NodeID:          "each",
			OwnedNodeID:     "fetch",
			GraphStep:       1,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("map-cfg")),
			InputSHA256:     scope.Digest([]byte("item-0")),
			WorkerSHA256:    scope.Digest([]byte("fetch-cfg")),
			SourceSHA256:    scope.Digest([]byte("source")),
			CatalogSHA256:   scope.Digest([]byte("catalog")),
			AdmittedThreads: []string{childThread},
		},
		Selected: scope.SavedSelector{
			ApplicationID:          objectids.ApplicationIDFromTestNumber(31),
			VersionID:              objectids.ApplicationVersionIDFromTestNumber(41),
			FrozenDefinitionSHA256: frozenDigest,
		},
		Purposes: []scope.Purpose{scope.NestedHTTP},
		Members: []scope.RequestedMember{{
			MemberPath:             "",
			ThreadID:               childThread,
			FrozenDefinitionSHA256: frozenDigest,
		}},
	}

	// 1. RegisterSavedChild writes active nested_http scope row on real PostgreSQL.
	wire, err := scopesRepo.RegisterSavedChild(t.Context(), claim, reg)
	if err != nil {
		t.Fatalf("RegisterSavedChild failed: %v", err)
	}
	ref := wire.Reference()

	// 2. ReadRegisteredSavedChildScope succeeds on real PostgreSQL (no SQLSTATE 25006).
	owner, err := scopesRepo.ReadRegisteredSavedChildScope(t.Context(), claim, ref, scope.NestedHTTP, childThread)
	if err != nil {
		t.Fatalf("ReadRegisteredSavedChildScope failed: %v", err)
	}
	if owner.Reference != ref || owner.ThreadID != childThread || !owner.AllowsNode("fetch") {
		t.Fatalf("unexpected owning definition: %+v", owner)
	}

	// 3. Begin -> Commit -> Lookup under the registered saved-child scope.
	inputs := []byte(`{"path":{"item":"item-0"}}`)
	binding := snap.Nodes[0].BindingDigest
	inv := app.Invocation{
		SchemaVersion: app.Schema,
		NodeID:        "fetch",
		ThreadID:      childThread,
		Step:          1,
		Attempt:       0,
		BindingDigest: binding,
		InputsB64:     base64.StdEncoding.EncodeToString(inputs),
		InputsDigest:  app.Digest(inputs),
		ScopeRef: &app.ScopeRef{
			ScopeID:      ref.ScopeID,
			Revision:     ref.Revision,
			DigestSHA256: ref.DigestSHA256,
		},
	}
	inv.ActivationID = app.VisitID(inv.ThreadID, inv.NodeID, inv.Step, app.BindingBytes(binding))
	inv, err = app.ParseInvocation(inv)
	if err != nil {
		t.Fatal(err)
	}
	admitted := w.admission(httpWorldClaim, 1)
	admitted.SavedChildScope = inv.ScopeRef
	admitted.SavedChildThread = childThread
	intent := w.intent(admitted, inv)

	begun, dispatch, err := w.repo.Begin(t.Context(), admitted, inv, intent)
	if err != nil || !dispatch || begun.State != "dispatching" {
		t.Fatalf("Begin with saved-child scope failed: dispatch=%v state=%q err=%v", dispatch, begun.State, err)
	}

	// Verify all four saved_child_scope_* columns persisted non-NULL in PostgreSQL.
	var gotScopeID, gotScopeDigest, gotGraphThread *string
	var gotScopeRev *int64
	if err := w.pool.QueryRow(t.Context(), `SELECT saved_child_scope_id, saved_child_scope_revision, saved_child_scope_digest, saved_child_graph_thread
 FROM elitea_runtime.execution_http_effects WHERE execution_id=$1 AND generation=1 AND effect_id=$2`,
		httpWorldExecution, intent.EffectID).Scan(&gotScopeID, &gotScopeRev, &gotScopeDigest, &gotGraphThread); err != nil {
		t.Fatalf("read persisted effect row: %v", err)
	}
	if gotScopeID == nil || *gotScopeID != ref.ScopeID ||
		gotScopeRev == nil || uint64(*gotScopeRev) != ref.Revision ||
		gotScopeDigest == nil || *gotScopeDigest != ref.DigestSHA256 ||
		gotGraphThread == nil || *gotGraphThread != childThread {
		t.Fatalf("unexpected persisted saved_child_scope columns: id=%v rev=%v digest=%v thread=%v",
			gotScopeID, gotScopeRev, gotScopeDigest, gotGraphThread)
	}

	if err := w.repo.Commit(t.Context(), admitted, completedReceipt(begun)); err != nil {
		t.Fatalf("Commit failed: %v", err)
	}
	settled, found, err := w.repo.Lookup(t.Context(), admitted, inv)
	if err != nil || !found || settled.State != "completed" || settled.EffectID != intent.EffectID {
		t.Fatalf("Lookup after Commit failed: found=%v state=%q err=%v", found, settled.State, err)
	}
}

// Proves 8 concurrent Map/Parallel fan-out child scope registrations for the
// same (execution_id, generation) succeed 8/8 on real PostgreSQL 18 with zero
// SQLSTATE 40001 SSI aborts, and all 8 proceed through ReadRegisteredSavedChildScope
// -> Begin -> Commit cleanly.
func TestPostgresSavedChildHTTPScopeConcurrentRegistrations(t *testing.T) {
	const fanoutHTTPYAML = `entry_point: each
nodes:
  - id: each
    type: map
    worker: fetch
    max_items: 8
  - id: fetch
    type: http
    revision: 2
    operation: tracker.item
    request:
      path: {item: {from: k}}
      idempotency_key: {from: r, optional: true}
    response: {mode: json}
    output: [out]
`
	w := newHTTPWorld(t, "POST")
	rawVersion, err := json.Marshal(map[string]any{
		"agent_type":   "pipeline",
		"instructions": fanoutHTTPYAML,
	})
	if err != nil {
		t.Fatal(err)
	}
	frozenVersion, err := storage.FreezeHTTPChildVersion(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), rawVersion)
	if err != nil {
		t.Fatal(err)
	}
	frozenDigest := scope.FrozenDefinitionDigest(objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozenVersion)

	var srcRef scope.SourceReference
	if err := w.repo.store.WithinTx(t.Context(), pgx.TxOptions{}, func(tx sqlExecutor) error {
		var err error
		srcRef, err = captureMainSourceReference(t.Context(), tx, objectids.ProjectIDFromTestNumber(1), httpWorldActor, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozenVersion)
		return err
	}); err != nil {
		t.Fatalf("capture root source definition: %v", err)
	}

	snap, err := app.FreezeSnapshot(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), fanoutHTTPYAML)
	if err != nil || snap == nil || len(snap.Nodes) != 1 {
		t.Fatalf("freeze root snapshot: snap=%v err=%v", snap, err)
	}
	applicationJSON, err := json.Marshal(map[string]any{
		"id":                objectids.ApplicationIDFromTestNumber(31),
		"version_id":        "00000000-0000-0000-0000-000000000041",
		"source_definition": srcRef,
		"version_details": map[string]any{
			"instructions":         fanoutHTTPYAML,
			"http_action_snapshot": snap,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:          proto.String("root-thread"),
		Application:       applicationJSON,
		ToolkitGuardrails: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE elitea_runtime.input_bundle_entries SET content_bytes=$1, content_size=$2 WHERE input_bundle_id=$3`,
		payload, len(payload), "bundle-"+httpWorldExecution)

	scopesRepo, err := NewExecutionChildScopesRepository(w.pool, nil, []scope.Purpose{scope.NestedHTTP})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := storage.NewRuntimeSavedChildCatalogSource(scopesRepo)
	if err != nil {
		t.Fatal(err)
	}
	scopesRepo = scopesRepo.WithSavedChildCatalog(catalog)

	identity, _ := url.Parse(effectsWorkload)
	claim := storage.ContentClaim{
		PeerCertificate: &x509.Certificate{URIs: []*url.URL{identity}},
		ExecutionID:     httpWorldExecution,
		Generation:      1,
		ClaimID:         httpWorldClaim,
		FenceToken:      bytes.Repeat([]byte{0x11}, 32),
	}
	rootThread := app.RootGraphThread("1", objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(1), "root-thread")

	const concurrency = 8
	start := make(chan struct{})
	errs := make([]error, concurrency)
	refs := make([]scope.Reference, concurrency)
	var wg sync.WaitGroup
	for i := range concurrency {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			childThread := fmt.Sprintf("m1:item-%d", idx)
			reg := scope.Registration{
				SchemaVersion: scope.Schema,
				Family: scope.OriginalFamily{
					Kind:            "map_item",
					ParentThreadID:  rootThread,
					ChildThreadID:   childThread,
					NodeID:          "each",
					OwnedNodeID:     "fetch",
					GraphStep:       1,
					Ordinal:         uint32(idx),
					ConfigSHA256:    scope.Digest([]byte("map-cfg")),
					InputSHA256:     scope.Digest([]byte(fmt.Sprintf("item-%d", idx))),
					WorkerSHA256:    scope.Digest([]byte("fetch-cfg")),
					SourceSHA256:    scope.Digest([]byte("source")),
					CatalogSHA256:   scope.Digest([]byte(fmt.Sprintf("catalog-%d", idx))),
					AdmittedThreads: []string{childThread},
				},
				Selected: scope.SavedSelector{
					ApplicationID:          objectids.ApplicationIDFromTestNumber(31),
					VersionID:              objectids.ApplicationVersionIDFromTestNumber(41),
					FrozenDefinitionSHA256: frozenDigest,
				},
				Purposes: []scope.Purpose{scope.NestedHTTP},
				Members: []scope.RequestedMember{{
					MemberPath:             "",
					ThreadID:               childThread,
					FrozenDefinitionSHA256: frozenDigest,
				}},
			}
			<-start
			wire, err := scopesRepo.RegisterSavedChild(t.Context(), claim, reg)
			if err != nil {
				errs[idx] = fmt.Errorf("ordinal %d RegisterSavedChild: %w", idx, err)
				return
			}
			ref := wire.Reference()
			refs[idx] = ref
			owner, err := scopesRepo.ReadRegisteredSavedChildScope(t.Context(), claim, ref, scope.NestedHTTP, childThread)
			if err != nil {
				errs[idx] = fmt.Errorf("ordinal %d ReadRegisteredSavedChildScope: %w", idx, err)
				return
			}
			if owner.Reference != ref || owner.ThreadID != childThread || !owner.AllowsNode("fetch") {
				errs[idx] = fmt.Errorf("ordinal %d unexpected owner: %+v", idx, owner)
				return
			}
			inputs := []byte(fmt.Sprintf(`{"path":{"item":"item-%d"}}`, idx))
			binding := snap.Nodes[0].BindingDigest
			inv := app.Invocation{
				SchemaVersion: app.Schema,
				NodeID:        "fetch",
				ThreadID:      childThread,
				Step:          1,
				Attempt:       0,
				BindingDigest: binding,
				InputsB64:     base64.StdEncoding.EncodeToString(inputs),
				InputsDigest:  app.Digest(inputs),
				ScopeRef: &app.ScopeRef{
					ScopeID:      ref.ScopeID,
					Revision:     ref.Revision,
					DigestSHA256: ref.DigestSHA256,
				},
			}
			inv.ActivationID = app.VisitID(inv.ThreadID, inv.NodeID, inv.Step, app.BindingBytes(binding))
			inv, err = app.ParseInvocation(inv)
			if err != nil {
				errs[idx] = fmt.Errorf("ordinal %d ParseInvocation: %w", idx, err)
				return
			}
			admitted := w.admission(httpWorldClaim, 1)
			admitted.SavedChildScope = inv.ScopeRef
			admitted.SavedChildThread = childThread
			intent := w.intent(admitted, inv)
			begun, dispatch, err := w.repo.Begin(t.Context(), admitted, inv, intent)
			if err != nil || !dispatch || begun.State != "dispatching" {
				errs[idx] = fmt.Errorf("ordinal %d Begin: dispatch=%v state=%q err=%w", idx, dispatch, begun.State, err)
				return
			}
			if err := w.repo.Commit(t.Context(), admitted, completedReceipt(begun)); err != nil {
				errs[idx] = fmt.Errorf("ordinal %d Commit: %w", idx, err)
				return
			}
		}(i)
	}
	close(start)
	wg.Wait()

	seen := map[string]bool{}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent registration %d failed: %v", i, err)
		}
		if seen[refs[i].ScopeID] {
			t.Fatalf("duplicate scope_id %s across distinct ordinals", refs[i].ScopeID)
		}
		seen[refs[i].ScopeID] = true
	}
	if got := w.effectRows(); got != concurrency {
		t.Fatalf("persisted effect rows = %d, want %d", got, concurrency)
	}
}

// Proves that concurrent RegisterSavedChild (savedChildClaimSQL: FOR SHARE OF j,c,ws,e),
// Begin (lockHTTPActionClaim: FOR SHARE OF j,c), codeAccessSQL (FOR UPDATE OF j,c,ws,command),
// and CaptureFrozenSavedChildVersion on the exact same (execution_id, generation) execute
// with zero PostgreSQL AB-BA deadlocks (SQLSTATE 40P01) or spurious denials.
func TestPostgresSavedChildAndCodeLockOrderHasZeroDeadlocks(t *testing.T) {
	const fanoutHTTPYAML = `entry_point: each
nodes:
  - id: each
    type: map
    worker: fetch
    max_items: 64
  - id: fetch
    type: http
    revision: 2
    operation: tracker.item
    request:
      path: {item: {from: k}}
    response: {mode: json}
    output: [out]
`
	w := newHTTPWorld(t, "POST")
	rawVersion, err := json.Marshal(map[string]any{
		"agent_type":   "pipeline",
		"instructions": fanoutHTTPYAML,
	})
	if err != nil {
		t.Fatal(err)
	}
	frozenVersion, err := storage.FreezeHTTPChildVersion(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), rawVersion)
	if err != nil {
		t.Fatal(err)
	}
	frozenDigest := scope.FrozenDefinitionDigest(objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozenVersion)

	var srcRef scope.SourceReference
	if err := w.repo.store.WithinTx(t.Context(), pgx.TxOptions{}, func(tx sqlExecutor) error {
		var err error
		srcRef, err = captureMainSourceReference(t.Context(), tx, objectids.ProjectIDFromTestNumber(1), httpWorldActor, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozenVersion)
		return err
	}); err != nil {
		t.Fatalf("capture root source definition: %v", err)
	}

	snap, err := app.FreezeSnapshot(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), fanoutHTTPYAML)
	if err != nil || snap == nil || len(snap.Nodes) != 1 {
		t.Fatalf("freeze root snapshot: snap=%v err=%v", snap, err)
	}
	applicationJSON, err := json.Marshal(map[string]any{
		"id":                objectids.ApplicationIDFromTestNumber(31),
		"version_id":        "00000000-0000-0000-0000-000000000041",
		"source_definition": srcRef,
		"version_details": map[string]any{
			"instructions":         fanoutHTTPYAML,
			"http_action_snapshot": snap,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:          proto.String("root-thread"),
		Application:       applicationJSON,
		ToolkitGuardrails: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	payloadDigestHex := scope.Digest(payload)
	payloadDigestBytes := codeIntentDigestBytes(payloadDigestHex)
	w.exec(`UPDATE elitea_runtime.input_bundle_entries SET content_bytes=$1, content_size=$2, content_digest=$3 WHERE input_bundle_id=$4`,
		payload, len(payload), payloadDigestBytes, "bundle-"+httpWorldExecution)
	w.exec(`UPDATE elitea_runtime.command_outbox SET authority_granted_at=clock_timestamp() WHERE execution_id=$1 AND generation=1`,
		httpWorldExecution)

	scopesRepo, err := NewExecutionChildScopesRepository(w.pool, nil, []scope.Purpose{scope.NestedHTTP})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := storage.NewRuntimeSavedChildCatalogSource(scopesRepo)
	if err != nil {
		t.Fatal(err)
	}
	scopesRepo = scopesRepo.WithSavedChildCatalog(catalog)

	identity, _ := url.Parse(effectsWorkload)
	claim := storage.ContentClaim{
		PeerCertificate: &x509.Certificate{URIs: []*url.URL{identity}},
		ExecutionID:     httpWorldExecution,
		Generation:      1,
		ClaimID:         httpWorldClaim,
		FenceToken:      bytes.Repeat([]byte{0x11}, 32),
	}
	rootThread := app.RootGraphThread("1", objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(1), "root-thread")

	const iterations = 50
	var wg sync.WaitGroup
	start := make(chan struct{})
	errCh := make(chan error, iterations*4)

	// Contender 1: RegisterSavedChild (savedChildClaimSQL: FOR SHARE OF j,c,ws,e).
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			childThread := fmt.Sprintf("m1:item-%d", i%32)
			reg := scope.Registration{
				SchemaVersion: scope.Schema,
				Family: scope.OriginalFamily{
					Kind:            "map_item",
					ParentThreadID:  rootThread,
					ChildThreadID:   childThread,
					NodeID:          "each",
					OwnedNodeID:     "fetch",
					GraphStep:       1,
					Ordinal:         uint32(i % 32),
					ConfigSHA256:    scope.Digest([]byte("map-cfg")),
					InputSHA256:     scope.Digest([]byte(fmt.Sprintf("item-%d", i%32))),
					WorkerSHA256:    scope.Digest([]byte("fetch-cfg")),
					SourceSHA256:    scope.Digest([]byte("source")),
					CatalogSHA256:   scope.Digest([]byte(fmt.Sprintf("catalog-%d", i%32))),
					AdmittedThreads: []string{childThread},
				},
				Selected: scope.SavedSelector{
					ApplicationID:          objectids.ApplicationIDFromTestNumber(31),
					VersionID:              objectids.ApplicationVersionIDFromTestNumber(41),
					FrozenDefinitionSHA256: frozenDigest,
				},
				Purposes: []scope.Purpose{scope.NestedHTTP},
				Members: []scope.RequestedMember{{
					MemberPath:             "",
					ThreadID:               childThread,
					FrozenDefinitionSHA256: frozenDigest,
				}},
			}
			if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, reg); err != nil {
				errCh <- fmt.Errorf("iter %d RegisterSavedChild: %w", i, err)
				return
			}
		}
	}()

	// Contender 2: lockHTTPActionClaim (FOR SHARE OF j,c).
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		admitted := w.admission(httpWorldClaim, 1)
		for i := 0; i < iterations; i++ {
			err := w.repo.store.WithinTx(t.Context(), pgx.TxOptions{}, func(tx sqlExecutor) error {
				return lockHTTPActionClaim(t.Context(), tx, admitted)
			})
			if err != nil {
				errCh <- fmt.Errorf("iter %d lockHTTPActionClaim: %w", i, err)
				return
			}
		}
	}()

	// Contender 3: codeAccessSQL (FOR UPDATE OF j,c,ws,command).
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			err := w.repo.store.WithinTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
				var a codeAccess
				return tx.QueryRow(t.Context(), codeAccessSQL, claim.ClaimID, claim.ExecutionID, int64(claim.Generation), effectsWorkload, claim.FenceToken, "RUNNING").Scan(
					&a.tenant, &a.project, &a.projection, &a.actor, &a.response, &a.inputBundle, &a.peer, &a.attempt, &a.epoch, &a.desired, &a.mode, &a.input, &a.digest, &a.now, &a.lease, &a.deadline,
				)
			})
			if err != nil {
				errCh <- fmt.Errorf("iter %d codeAccessSQL: %w", i, err)
				return
			}
		}
	}()

	// Contender 4: CaptureFrozenSavedChildVersion concurrently (verifies no lock-upgrade deadlock).
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			if err := scopesRepo.CaptureFrozenSavedChildVersion(t.Context(), claim, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozenDigest, frozenVersion, frozenVersion); err != nil {
				errCh <- fmt.Errorf("iter %d CaptureFrozenSavedChildVersion: %w", i, err)
				return
			}
		}
	}()

	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
