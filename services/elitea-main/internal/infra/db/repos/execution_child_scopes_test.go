package repos

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"
)

type valuesRow struct {
	values []any
	err    error
}

func (r valuesRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return errors.New("scan column count mismatch")
	}
	for i, v := range r.values {
		target := reflect.ValueOf(dest[i]).Elem()
		if v == nil {
			target.Set(reflect.Zero(target.Type()))
			continue
		}
		target.Set(reflect.ValueOf(v))
	}
	return nil
}

func testWorkloadCert(t *testing.T, spiffeID string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uri, err := url.Parse(spiffeID)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "worker"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		URIs:         []*url.URL{uri},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestDurableToolPipelineThreadMatchesRustGoldenVector(t *testing.T) {
	// Pinned against Rust `tool_pipeline_threads_tests.rs::the_nested_thread_its_visit_and_the_ledger_name_are_pinned`
	// so Go Main and Rust Worker derive byte-identical `/pt1:` durable tool threads (SEC-5D3-06).
	argsDigest := scope.Digest([]byte(`{"task":"summarize the topic"}`))
	got := durableToolPipelineThread("m1:member-a/agent", "batch-1", 1, "call-1", "summarize", argsDigest)
	const want = "m1:member-a/agent/pt1:kKuUgqTrPr65kP02mK9-e6HLJsUm9ELh5tOlT3dWwp8"
	if got != want {
		t.Fatalf("durableToolPipelineThread drift:\n got %s\nwant %s", got, want)
	}
}

func TestVerifyCapturedSavedToolFamilyEnforcesFanoutThreadGrammar(t *testing.T) {
	root := scope.OwningDefinition{ThreadID: "e1:root-thread"}
	parent := scope.OwningDefinition{ThreadID: "e1:root-thread"}

	// Valid production single-segment m1:/p1: fan-out child threads are admitted.
	if err := verifyCapturedSavedToolFamily(root, parent, scope.OriginalFamily{Kind: "map_item", ChildThreadID: "m1:V9KNIZ94knM1hI84jjLtU81ED2Ygrj1ckL411hO_DC8"}); err != nil {
		t.Fatalf("valid map_item thread refused: %v", err)
	}
	if err := verifyCapturedSavedToolFamily(root, parent, scope.OriginalFamily{Kind: "parallel_branch", ChildThreadID: "p1:branch-abc"}); err != nil {
		t.Fatalf("valid parallel_branch thread refused: %v", err)
	}

	// Spoofed/multi-segment/wrong-prefix/root-colliding threads are refused fail closed (SEC-5D3-03).
	badCases := []struct {
		name   string
		kind   string
		thread string
		parent string
	}{
		{"map with root prefix", "map_item", "e1:root-thread/m1:0", "e1:root-thread"},
		{"map with slash segment", "map_item", "m1:item/extra", "e1:root-thread"},
		{"map with parallel prefix", "map_item", "p1:branch", "e1:root-thread"},
		{"map empty suffix", "map_item", "m1:", "e1:root-thread"},
		{"parallel with map prefix", "parallel_branch", "m1:item", "e1:root-thread"},
		{"parallel with slash segment", "parallel_branch", "p1:a/b", "e1:root-thread"},
		{"arbitrary string", "map_item", "actual-map-item-ordinal-2", "e1:root-thread"},
		{"equals parent thread", "map_item", "m1:same", "m1:same"},
		{"unknown kind", "unknown_kind", "m1:item", "e1:root-thread"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			p := scope.OwningDefinition{ThreadID: tc.parent}
			if err := verifyCapturedSavedToolFamily(root, p, scope.OriginalFamily{Kind: tc.kind, ChildThreadID: tc.thread}); err == nil {
				t.Fatalf("spoofed fan-out thread admitted for %s", tc.name)
			}
		})
	}
}

type mockScopeStore struct {
	txAccessMode      pgx.TxAccessMode
	txIsoLevel        pgx.TxIsoLevel
	txCommitErr       error
	advisoryLockCount int
	claimOK           bool
	jobRunning        bool
	scopeCount        int64
	scopeBytes        int64
	claimInput        storage.HTTPActionInput
	rootSource        scope.SourceWire
	rootRaw           []byte
	scopesByID        map[string][]byte
	defsByKey         map[string][]byte
	sourcesByID       map[string][]byte
	sourcesByDef      map[string][]byte
	insertedRow       []byte
	claimQueryErr     error
	wireQueryErr      error
	defQueryErr       error
	runningQueryErr   error
}

func (m *mockScopeStore) WithinTx(ctx context.Context, opts pgx.TxOptions, fn func(sqlExecutor) error) error {
	prevMode := m.txAccessMode
	prevIso := m.txIsoLevel
	m.txAccessMode = opts.AccessMode
	m.txIsoLevel = opts.IsoLevel
	defer func() {
		m.txAccessMode = prevMode
		m.txIsoLevel = prevIso
	}()
	if err := fn(m); err != nil {
		return err
	}
	return m.txCommitErr
}

func (m *mockScopeStore) Query(context.Context, string, ...any) (sqlRows, error) {
	return nil, errors.New("unexpected Query")
}

func (m *mockScopeStore) QueryRow(_ context.Context, query string, args ...any) sqlRow {
	upper := strings.ToUpper(query)
	if m.txAccessMode == pgx.ReadOnly && (strings.Contains(upper, "FOR SHARE") || strings.Contains(upper, "FOR UPDATE")) {
		return valuesRow{err: &pgconn.PgError{Code: "25006", Message: "cannot execute SELECT FOR SHARE/UPDATE in a read-only transaction"}}
	}
	switch {
	case strings.Contains(query, "FROM elitea_runtime.execution_jobs j") && strings.Contains(query, "JOIN elitea_runtime.execution_claims c"):
		if m.claimQueryErr != nil {
			return valuesRow{err: m.claimQueryErr}
		}
		if !m.claimOK {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{
			m.claimInput.Payload,
			m.claimInput.ProjectID,
			m.claimInput.ActorID,
			m.claimInput.TenantID,
			m.claimInput.ProjectionProjectID,
			m.claimInput.ClaimID,
			m.claimInput.LeaseEpoch,
			m.claimInput.Deadline,
		}}
	case strings.Contains(query, "SELECT state='RUNNING' FROM elitea_runtime.execution_jobs"):
		if m.runningQueryErr != nil {
			return valuesRow{err: m.runningQueryErr}
		}
		return valuesRow{values: []any{m.jobRunning}}
	case strings.Contains(query, "FROM elitea_runtime.execution_definition_source_refs r"):
		sourceID, _ := args[0].(string)
		defSHA, _ := args[5].(string)
		if sw, ok := m.sourcesByID[sourceID]; ok {
			if raw, ok := m.defsByKey[defSHA]; ok {
				return valuesRow{values: []any{bytes.Clone(sw), bytes.Clone(raw)}}
			}
		}
		return valuesRow{values: []any{m.rootSource.CanonicalBytes(), bytes.Clone(m.rootRaw)}}
	case strings.Contains(query, "FROM elitea_runtime.execution_saved_child_captures c"):
		defSHA, _ := args[4].(string)
		if sw, ok := m.sourcesByDef[defSHA]; ok {
			if raw, ok := m.defsByKey[defSHA]; ok {
				return valuesRow{values: []any{bytes.Clone(sw), bytes.Clone(raw)}}
			}
		}
		return valuesRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "SELECT canonical_wire,digest_sha256 FROM elitea_runtime.execution_saved_child_scopes"):
		if m.wireQueryErr != nil {
			return valuesRow{err: m.wireQueryErr}
		}
		scopeID, _ := args[2].(string)
		raw, ok := m.scopesByID[scopeID]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{bytes.Clone(raw), scope.Digest(raw)}}
	case strings.Contains(query, "SELECT canonical_wire FROM elitea_runtime.execution_saved_child_scopes"):
		scopeID, _ := args[2].(string)
		raw, ok := m.scopesByID[scopeID]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{bytes.Clone(raw)}}
	case strings.Contains(query, "SELECT count(*),COALESCE(sum(octet_length(canonical_wire)),0)"):
		return valuesRow{values: []any{m.scopeCount, m.scopeBytes}}
	case strings.Contains(query, "FROM elitea_runtime.execution_saved_child_definitions m"):
		if m.defQueryErr != nil {
			return valuesRow{err: m.defQueryErr}
		}
		scopeID, _ := args[2].(string)
		defSHA, _ := args[5].(string)
		raw, ok := m.defsByKey[defSHA]
		if !ok {
			raw, ok = m.defsByKey[scopeID]
		}
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{bytes.Clone(raw)}}
	case strings.Contains(query, "SELECT definition_bytes FROM elitea_runtime.execution_captured_definitions"):
		defSHA, _ := args[3].(string)
		if raw, ok := m.defsByKey[defSHA]; ok {
			return valuesRow{values: []any{bytes.Clone(raw)}}
		}
		return valuesRow{values: []any{bytes.Clone(m.rootRaw)}}
	default:
		return valuesRow{err: errors.New("unexpected query: " + query)}
	}
}

func (m *mockScopeStore) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "pg_advisory_xact_lock") {
		m.advisoryLockCount++
		return pgconn.NewCommandTag("SELECT 1"), nil
	}
	if strings.Contains(query, "INSERT INTO elitea_runtime.execution_definition_source_refs") {
		if sourceID, ok := args[0].(string); ok {
			if wireBytes, ok := args[7].([]byte); ok {
				if m.sourcesByID == nil {
					m.sourcesByID = map[string][]byte{}
				}
				m.sourcesByID[sourceID] = bytes.Clone(wireBytes)
			}
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	if strings.Contains(query, "INSERT INTO elitea_runtime.execution_saved_child_scopes") {
		if raw, ok := args[4].([]byte); ok {
			m.insertedRow = bytes.Clone(raw)
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

type staticCatalogSource struct {
	result storage.CapturedSavedChildCatalog
	err    error
}

func (s staticCatalogSource) CaptureSavedChildCatalog(context.Context, storage.ContentClaim, storage.HTTPActionInput, scope.OwningDefinition, scope.Registration) (storage.CapturedSavedChildCatalog, error) {
	return s.result, s.err
}

func TestRegisterSavedChildMonotonicPurposeNarrowingCapsAndAuthzMatrix(t *testing.T) {
	const rootYAML = `entry_point: each
nodes:
  - id: each
    type: map
    worker: send_item
  - id: send_item
    type: http
    revision: 2
    operation: items.create
    request: {}
    response: {mode: json}
    output: [res]
`
	rootRaw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": rootYAML})
	if err != nil {
		t.Fatal(err)
	}
	rootRaw, err = storage.FreezeHTTPChildVersion(na(11), nv(12), rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	rootFull := scope.FrozenDefinitionDigest(pn(7), na(11), nv(12), rootRaw)
	srcWire, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(11), nv(12), rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	srcRef := srcWire.Reference()
	appJSON, _ := json.Marshal(map[string]any{
		"id":                na(11),
		"version_id":        nv(12),
		"source_definition": srcRef,
		"version_details":   map[string]any{"instructions": rootYAML},
	})
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:    proto.String("root-thread"),
		Application: appJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	execID := "0123456789abcdef0123456789abcdef"
	rootThread := app.RootGraphThread("tenant-a", pn(7), pn(7), "root-thread")
	input := storage.HTTPActionInput{
		Payload:             payload,
		ProjectID:           pn(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		TenantID:            "tenant-a",
		ProjectionProjectID: pn(7),
		ClaimID:             "claim-1",
		LeaseEpoch:          1,
		Deadline:            time.Now().Add(time.Minute),
	}
	validCert := testWorkloadCert(t, "spiffe://elitea.local/ns/default/sa/worker")
	validClaim := storage.ContentClaim{
		ExecutionID:     execID,
		Generation:      1,
		ClaimID:         "claim-1",
		FenceToken:      bytes.Repeat([]byte{0x42}, 32),
		PeerCertificate: validCert,
	}

	// Build an active parent scope that ONLY carries CodeRecovery (NOT NestedHTTP).
	parentWire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         execID,
		Generation:          1,
		TenantID:            "tenant-a",
		ResourceProjectID:   pn(7),
		ProjectionProjectID: pn(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     scope.Digest(payload),
		Family: scope.OriginalFamily{
			Kind:            "parallel_branch",
			ParentThreadID:  rootThread,
			ChildThreadID:   "p1:outer",
			NodeID:          "outer_par",
			OwnedNodeID:     "each",
			GraphStep:       1,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			BranchesSHA256:  scope.Digest([]byte("br")),
			CatalogSHA256:   scope.Digest([]byte("cat")),
			AdmittedThreads: []string{"p1:outer"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: rootFull},
		Members: []scope.Member{{
			MemberPath:             "",
			ThreadID:               "p1:outer",
			ApplicationID:          na(11),
			VersionID:              nv(12),
			FrozenDefinitionSHA256: rootFull,
			YAMLSHA256:             scope.Digest([]byte(rootYAML)),
			AllowedNodeIDs:         []string{"each"},
			SourceReference:        &srcRef,
		}},
		RequestedPurposes: []scope.Purpose{scope.CodeRecovery},
		Purposes:          []scope.Purpose{scope.CodeRecovery},
	}
	parentWire.Canonicalize()
	parentRef := parentWire.Reference()
	parentBytes := parentWire.CanonicalBytes()

	childReg := scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &parentRef,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  "p1:outer",
			ChildThreadID:   "m1:item-0",
			NodeID:          "each",
			OwnedNodeID:     "send_item",
			GraphStep:       2,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			WorkerSHA256:    scope.Digest([]byte("w")),
			SourceSHA256:    scope.Digest([]byte("s")),
			CatalogSHA256:   scope.Digest([]byte("c")),
			AdmittedThreads: []string{"m1:item-0"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: rootFull},
		Purposes: []scope.Purpose{scope.CodeRecovery, scope.NestedHTTP},
		Members:  []scope.RequestedMember{{ThreadID: "m1:item-0", FrozenDefinitionSHA256: rootFull}},
	}
	catalog := staticCatalogSource{result: storage.CapturedSavedChildCatalog{
		Members: []scope.Member{{
			MemberPath:             "",
			ThreadID:               "m1:item-0",
			ApplicationID:          na(11),
			VersionID:              nv(12),
			FrozenDefinitionSHA256: rootFull,
			YAMLSHA256:             scope.Digest([]byte(rootYAML)),
			AllowedNodeIDs:         []string{"send_item"},
		}},
		Definitions: map[string][]byte{rootFull: rootRaw},
	}}

	newRepo := func(store *mockScopeStore) *ExecutionChildScopesRepository {
		return &ExecutionChildScopesRepository{
			store:    store,
			catalog:  catalog,
			purposes: map[scope.Purpose]bool{scope.CodeRecovery: true, scope.NestedHTTP: true},
		}
	}

	// 1. Monotonic purpose narrowing: parent only has [CodeRecovery], so child
	// requesting [CodeRecovery, NestedHTTP] MUST NOT widen to NestedHTTP (SEC-5D3-06).
	store := &mockScopeStore{
		claimOK:    true,
		jobRunning: true,
		scopeCount: maxSavedChildScopesPerExecution - 1,
		claimInput: input,
		rootSource: srcWire,
		rootRaw:    rootRaw,
		scopesByID: map[string][]byte{parentWire.ScopeID: parentBytes},
		defsByKey:  map[string][]byte{parentWire.ScopeID: rootRaw},
	}
	wire, err := newRepo(store).RegisterSavedChild(t.Context(), validClaim, childReg)
	if err != nil {
		t.Fatalf("valid registration at count=limit-1 failed: %v", err)
	}
	if store.advisoryLockCount != 1 {
		t.Fatalf("expected pg_advisory_xact_lock once during RegisterSavedChild, got %d", store.advisoryLockCount)
	}
	if wire.Allows(scope.NestedHTTP) || !wire.Allows(scope.CodeRecovery) {
		t.Fatalf("child scope widened beyond parent purposes: %+v", wire.Purposes)
	}
	// Transient PG 40001 / 40P01 commit errors map to scope.ErrUnavailable (never ErrDenied).
	for _, sqlState := range []string{"40001", "40P01"} {
		transientStore := *store
		transientStore.txCommitErr = &pgconn.PgError{Code: sqlState, Message: "transient serialization/deadlock"}
		if _, err := newRepo(&transientStore).RegisterSavedChild(t.Context(), validClaim, childReg); !errors.Is(err, scope.ErrUnavailable) {
			t.Fatalf("SQLSTATE %s mapped to %v, want scope.ErrUnavailable", sqlState, err)
		}
	}

	// 2. Per-execution row cap (count == maxSavedChildScopesPerExecution -> denied) (SEC-5D3-03).
	atRowCap := *store
	atRowCap.scopeCount = maxSavedChildScopesPerExecution
	if _, err := newRepo(&atRowCap).RegisterSavedChild(t.Context(), validClaim, childReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("scope registration at row cap got %v, want ErrDenied", err)
	}

	// 3. Per-execution byte cap (used + len(raw) > maxSavedChildScopeBytesPerExecution -> denied) (SEC-5D3-03).
	atByteCap := *store
	atByteCap.scopeCount = 1
	atByteCap.scopeBytes = maxSavedChildScopeBytesPerExecution - 10
	if _, err := newRepo(&atByteCap).RegisterSavedChild(t.Context(), validClaim, childReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("scope registration over byte cap got %v, want ErrDenied", err)
	}

	// 4. Excessive GraphStep cap (SEC-5D3-03).
	hugeStep := childReg
	hugeStep.Family.GraphStep = maxSavedChildGraphStep + 1
	if _, err := newRepo(store).RegisterSavedChild(t.Context(), validClaim, hugeStep); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("excessive graph_step got %v, want ErrDenied", err)
	}

	// 5. §3a authz matrix: missing cert, bad fence token, missing/expired claim, SUSPENDED job (SEC-5D3-06).
	badCertClaim := validClaim
	badCertClaim.PeerCertificate = nil
	if _, err := newRepo(store).RegisterSavedChild(t.Context(), badCertClaim, childReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("missing cert got %v, want ErrDenied", err)
	}
	badFenceClaim := validClaim
	badFenceClaim.FenceToken = []byte("short")
	if _, err := newRepo(store).RegisterSavedChild(t.Context(), badFenceClaim, childReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("bad fence got %v, want ErrDenied", err)
	}
	expiredClaimStore := *store
	expiredClaimStore.claimOK = false
	if _, err := newRepo(&expiredClaimStore).RegisterSavedChild(t.Context(), validClaim, childReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("expired/foreign claim got %v, want ErrDenied", err)
	}
	suspendedStore := *store
	suspendedStore.jobRunning = false
	if _, err := newRepo(&suspendedStore).RegisterSavedChild(t.Context(), validClaim, childReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("SUSPENDED job got %v, want ErrDenied", err)
	}

	// 6. ReadRegisteredSavedChildScope executes SELECT ... FOR SHARE and must
	// never open a READ ONLY transaction (PostgreSQL rejects with SQLSTATE 25006).
	owner, err := newRepo(store).ReadRegisteredSavedChildScope(t.Context(), validClaim, parentRef, scope.CodeRecovery, "p1:outer")
	if err != nil || owner.Reference != parentRef || owner.ThreadID != "p1:outer" {
		t.Fatalf("ReadRegisteredSavedChildScope failed under ReadOnly FOR SHARE guard: owner=%+v err=%v", owner, err)
	}
	// Verify the mock guard itself enforces SQLSTATE 25006 on READ ONLY + FOR SHARE.
	err = store.WithinTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx sqlExecutor) error {
		var dummy string
		return tx.QueryRow(t.Context(), "SELECT canonical_wire FROM elitea_runtime.execution_saved_child_scopes FOR SHARE").Scan(&dummy)
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "25006" {
		t.Fatalf("mock ReadOnly FOR SHARE guard did not return SQLSTATE 25006: %v", err)
	}

	// 7. SEC-5E4-01: requesting NestedDB must fail closed (ErrDenied, 0 rows inserted)
	//    both when parent lacks NestedDB and when operator policy disables NestedDB.
	dbRepo := &ExecutionChildScopesRepository{
		store:   store,
		catalog: catalog,
		purposes: map[scope.Purpose]bool{
			scope.CodeRecovery: true,
			scope.NestedHTTP:   true,
			scope.NestedDB:     true,
		},
	}
	store.insertedRow = nil
	dbChildReg := childReg
	dbChildReg.Purposes = []scope.Purpose{scope.CodeRecovery, scope.NestedDB}
	if _, err := dbRepo.RegisterSavedChild(t.Context(), validClaim, dbChildReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("RegisterSavedChild(NestedDB under CodeRecovery parent) got %v, want ErrDenied", err)
	}
	if len(store.insertedRow) != 0 {
		t.Fatalf("denied NestedDB registration under CodeRecovery parent inserted a row: %d bytes", len(store.insertedRow))
	}

	// Operator policy disables NestedDB on root-level child registration -> ErrDenied, 0 rows inserted.
	disabledDBRepo := &ExecutionChildScopesRepository{
		store:   store,
		catalog: catalog,
		purposes: map[scope.Purpose]bool{
			scope.CodeRecovery: true,
			scope.NestedHTTP:   true,
		},
	}
	store.insertedRow = nil
	rootDBReg := childReg
	rootDBReg.Parent = nil
	rootDBReg.Family.ParentThreadID = rootThread
	rootDBReg.Family.ChildThreadID = "p1:root-db"
	rootDBReg.Family.AdmittedThreads = []string{"p1:root-db"}
	rootDBReg.Members = []scope.RequestedMember{{MemberPath: "", ThreadID: "p1:root-db", FrozenDefinitionSHA256: rootFull}}
	rootDBReg.Purposes = []scope.Purpose{scope.NestedDB}
	if _, err := disabledDBRepo.RegisterSavedChild(t.Context(), validClaim, rootDBReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("RegisterSavedChild(NestedDB with disabled operator policy) got %v, want ErrDenied", err)
	}
	if len(store.insertedRow) != 0 {
		t.Fatalf("denied NestedDB registration under disabled policy inserted a row: %d bytes", len(store.insertedRow))
	}
}

func TestSavedChildAndClaimQueriesClassifyTransientDBErrorsAsUnavailable(t *testing.T) {
	deadlockErr := &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
	if !errors.Is(classifyScopeQueryErr(deadlockErr), scope.ErrUnavailable) {
		t.Fatalf("classifyScopeQueryErr(40P01) = %v, want ErrUnavailable", classifyScopeQueryErr(deadlockErr))
	}
	if !errors.Is(classifyScopeQueryErr(pgx.ErrNoRows), scope.ErrDenied) {
		t.Fatalf("classifyScopeQueryErr(ErrNoRows) = %v, want ErrDenied", classifyScopeQueryErr(pgx.ErrNoRows))
	}
	if !strings.Contains(savedChildClaimSQL, "FOR SHARE OF j,c,ws,e") {
		t.Fatalf("savedChildClaimSQL does not lock j before c: %s", savedChildClaimSQL)
	}

	const childYAML = `entry_point: send
nodes:
  - id: send
    type: http
    revision: 2
    operation: items.create
    request: {}
    response: {mode: json}
    output: [res]
`
	rootRaw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": childYAML})
	if err != nil {
		t.Fatal(err)
	}
	rootRaw, err = storage.FreezeHTTPChildVersion(na(11), nv(12), rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	rootFull := scope.FrozenDefinitionDigest(pn(7), na(11), nv(12), rootRaw)
	srcWire, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(11), nv(12), rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	appJSON, _ := json.Marshal(map[string]any{
		"id":                na(11),
		"version_id":        nv(12),
		"source_definition": srcWire.Reference(),
		"version_details":   map[string]any{"instructions": childYAML},
	})
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:    proto.String("root-thread"),
		Application: appJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	execID := "0123456789abcdef0123456789abcdef"
	rootThread := app.RootGraphThread("tenant-a", pn(7), pn(7), "root-thread")
	wire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         execID,
		Generation:          1,
		TenantID:            "tenant-a",
		ResourceProjectID:   pn(7),
		ProjectionProjectID: pn(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     scope.Digest(payload),
		Family: scope.OriginalFamily{
			Kind:            "parallel_branch",
			ParentThreadID:  rootThread,
			ChildThreadID:   "p1:child",
			NodeID:          "par",
			OwnedNodeID:     "send",
			GraphStep:       1,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			BranchesSHA256:  scope.Digest([]byte("br")),
			CatalogSHA256:   scope.Digest([]byte("cat")),
			AdmittedThreads: []string{"p1:child"},
		},
		Selected:          scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: rootFull},
		Purposes:          []scope.Purpose{scope.NestedHTTP},
		RequestedPurposes: []scope.Purpose{scope.NestedHTTP},
		Members: []scope.Member{{
			MemberPath:             "",
			ThreadID:               "p1:child",
			ApplicationID:          na(11),
			VersionID:              nv(12),
			FrozenDefinitionSHA256: rootFull,
			YAMLSHA256:             scope.Digest([]byte(childYAML)),
			AllowedNodeIDs:         []string{"send"},
			SourceReference:        &[]scope.SourceReference{srcWire.Reference()}[0],
		}},
	}
	wire.Canonicalize()
	scopeRef := wire.Reference()

	baseStore := &mockScopeStore{
		claimOK:    true,
		jobRunning: true,
		claimInput: storage.HTTPActionInput{
			Payload:             payload,
			ProjectID:           pn(7),
			ActorID:             objectids.UserIDFromTestNumber(9),
			TenantID:            "tenant-a",
			ProjectionProjectID: pn(7),
			ClaimID:             "claim-1",
			LeaseEpoch:          1,
			Deadline:            time.Now().Add(time.Minute),
		},
		rootSource: srcWire,
		rootRaw:    rootRaw,
		scopesByID: map[string][]byte{scopeRef.ScopeID: wire.CanonicalBytes()},
		defsByKey:  map[string][]byte{scopeRef.ScopeID: rootRaw},
	}
	reg := scope.Registration{
		SchemaVersion: scope.Schema,
		Family:        wire.Family,
		Selected:      wire.Selected,
		Purposes:      []scope.Purpose{scope.NestedHTTP},
		Members:       []scope.RequestedMember{{MemberPath: "", ThreadID: "p1:child", FrozenDefinitionSHA256: rootFull}},
	}
	claim := storage.ContentClaim{
		ExecutionID:     execID,
		Generation:      1,
		ClaimID:         "claim-1",
		FenceToken:      bytes.Repeat([]byte{0x42}, 32),
		PeerCertificate: testWorkloadCert(t, "spiffe://elitea.local/ns/default/sa/worker"),
	}
	newRepo := func(s *mockScopeStore) *ExecutionChildScopesRepository {
		return &ExecutionChildScopesRepository{
			store:    s,
			catalog:  staticCatalogSource{},
			purposes: map[scope.Purpose]bool{scope.NestedHTTP: true},
		}
	}

	claimDeadlock := *baseStore
	claimDeadlock.claimQueryErr = deadlockErr
	if _, err := newRepo(&claimDeadlock).RegisterSavedChild(t.Context(), claim, reg); !errors.Is(err, scope.ErrUnavailable) {
		t.Fatalf("RegisterSavedChild claim 40P01 got %v, want ErrUnavailable", err)
	}

	runningDeadlock := *baseStore
	runningDeadlock.runningQueryErr = deadlockErr
	if _, err := newRepo(&runningDeadlock).RegisterSavedChild(t.Context(), claim, reg); !errors.Is(err, scope.ErrUnavailable) {
		t.Fatalf("RegisterSavedChild job-running 40P01 got %v, want ErrUnavailable", err)
	}

	wireDeadlock := *baseStore
	wireDeadlock.wireQueryErr = deadlockErr
	if _, err := newRepo(&wireDeadlock).ReadRegisteredSavedChildScope(t.Context(), claim, scopeRef, scope.NestedHTTP, "p1:child"); !errors.Is(err, scope.ErrUnavailable) {
		t.Fatalf("ReadRegisteredSavedChildScope wire 40P01 got %v, want ErrUnavailable", err)
	}

	defDeadlock := *baseStore
	defDeadlock.defQueryErr = deadlockErr
	if _, err := newRepo(&defDeadlock).ReadRegisteredSavedChildScope(t.Context(), claim, scopeRef, scope.NestedHTTP, "p1:child"); !errors.Is(err, scope.ErrUnavailable) {
		t.Fatalf("ReadRegisteredSavedChildScope def 40P01 got %v, want ErrUnavailable", err)
	}

	if err := newRepo(&claimDeadlock).CaptureFrozenSavedChildVersion(t.Context(), claim, na(11), nv(12), rootFull, rootRaw, rootRaw); !errors.Is(err, scope.ErrUnavailable) {
		t.Fatalf("CaptureFrozenSavedChildVersion claim 40P01 got %v, want ErrUnavailable", err)
	}
	if err := newRepo(&runningDeadlock).CaptureFrozenSavedChildVersion(t.Context(), claim, na(11), nv(12), rootFull, rootRaw, rootRaw); !errors.Is(err, scope.ErrUnavailable) {
		t.Fatalf("CaptureFrozenSavedChildVersion running 40P01 got %v, want ErrUnavailable", err)
	}

	// Verify lockHTTPActionClaim and lockActiveSavedChildScopeChain classify 40P01 as app.ErrUnavailable, ErrNoRows as Unauthorized/PolicyDenied.
	admitted := app.Admission{
		ExecutionID:      execID,
		Generation:       1,
		ProjectID:        pn(7),
		ActorID:          objectids.UserIDFromTestNumber(9),
		ClaimID:          "claim-1",
		LeaseEpoch:       1,
		SavedChildScope:  &app.ScopeRef{ScopeID: scopeRef.ScopeID, Revision: 1, DigestSHA256: scopeRef.DigestSHA256},
		SavedChildThread: "p1:child",
	}
	errLockDeadlock := lockHTTPActionClaim(t.Context(), errExecutor{err: deadlockErr}, admitted)
	if !errors.Is(errLockDeadlock, app.ErrUnavailable) {
		t.Fatalf("lockHTTPActionClaim(40P01) = %v, want app.ErrUnavailable", errLockDeadlock)
	}
	errLockMissing := lockHTTPActionClaim(t.Context(), errExecutor{err: pgx.ErrNoRows}, admitted)
	if !errors.Is(errLockMissing, app.ErrUnauthorized) {
		t.Fatalf("lockHTTPActionClaim(ErrNoRows) = %v, want app.ErrUnauthorized", errLockMissing)
	}
	errChainDeadlock := lockActiveSavedChildScopeChain(t.Context(), errExecutor{err: deadlockErr}, admitted)
	if !errors.Is(errChainDeadlock, app.ErrUnavailable) {
		t.Fatalf("lockActiveSavedChildScopeChain(40P01) = %v, want app.ErrUnavailable", errChainDeadlock)
	}
	errChainMissing := lockActiveSavedChildScopeChain(t.Context(), errExecutor{err: pgx.ErrNoRows}, admitted)
	if app.FailureCode(errChainMissing) != app.CodePolicyDenied {
		t.Fatalf("lockActiveSavedChildScopeChain(ErrNoRows) = %v, want CodePolicyDenied", errChainMissing)
	}
}

type errExecutor struct {
	err error
}

func (e errExecutor) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, e.err
}
func (e errExecutor) Query(context.Context, string, ...any) (sqlRows, error) {
	return nil, e.err
}
func (e errExecutor) QueryRow(context.Context, string, ...any) sqlRow {
	return valuesRow{err: e.err}
}

func TestRegisterSavedChildBlocksBlockedParentMemberAndNarrowsCodePurposes(t *testing.T) {
	const rootYAML = `entry_point: each
nodes:
  - id: each
    type: map
    worker: blocked_agent
  - id: blocked_agent
    type: agent
    tool: child_flow
`
	rootRaw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": rootYAML})
	if err != nil {
		t.Fatal(err)
	}
	rootRaw, err = storage.FreezeHTTPChildVersion(na(11), nv(12), rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	rootFull := scope.FrozenDefinitionDigest(pn(7), na(11), nv(12), rootRaw)
	srcWire, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(11), nv(12), rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	srcRef := srcWire.Reference()

	const childYAML = `entry_point: inner_map
nodes:
  - id: inner_map
    type: map
    worker: run_code
  - id: run_code
    type: code
    language: python
    code: '1'
    input: []
    output: [res]
`
	childRaw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": childYAML})
	if err != nil {
		t.Fatal(err)
	}
	childRaw, err = storage.FreezeHTTPChildVersion(na(21), nv(22), childRaw)
	if err != nil {
		t.Fatal(err)
	}
	childFull := scope.FrozenDefinitionDigest(pn(7), na(21), nv(22), childRaw)
	childSrcWire, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(21), nv(22), childRaw)
	if err != nil {
		t.Fatal(err)
	}
	childSrcRef := childSrcWire.Reference()

	appJSON, _ := json.Marshal(map[string]any{
		"id":                na(11),
		"version_id":        nv(12),
		"source_definition": srcRef,
		"version_details":   map[string]any{"instructions": rootYAML},
	})
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:    proto.String("root-thread"),
		Application: appJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	execID := "0123456789abcdef0123456789abcdef"
	rootThread := app.RootGraphThread("tenant-a", pn(7), pn(7), "root-thread")
	input := storage.HTTPActionInput{
		Payload:             payload,
		ProjectID:           pn(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		TenantID:            "tenant-a",
		ProjectionProjectID: pn(7),
		ClaimID:             "claim-1",
		LeaseEpoch:          1,
		Deadline:            time.Now().Add(time.Minute),
	}
	claim := storage.ContentClaim{
		ExecutionID:     execID,
		Generation:      1,
		ClaimID:         "claim-1",
		FenceToken:      bytes.Repeat([]byte{0x42}, 32),
		PeerCertificate: testWorkloadCert(t, "spiffe://elitea.local/ns/default/sa/worker"),
	}

	// Active S1 parent scope with two members:
	// - allowed_member ("e1:root/p1") allows "inner_map" and "inner_par" and carries [CodeRecovery, CodeDebug]
	// - blocked_member ("e1:root/p1/blocked_agent") has empty AllowedNodeIDs (fanout-owned inside S1)
	parentWire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         execID,
		Generation:          1,
		TenantID:            "tenant-a",
		ResourceProjectID:   pn(7),
		ProjectionProjectID: pn(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     scope.Digest(payload),
		Family: scope.OriginalFamily{
			Kind:            "parallel_branch",
			ParentThreadID:  rootThread,
			ChildThreadID:   "p1:outer",
			NodeID:          "each",
			OwnedNodeID:     "blocked_agent",
			GraphStep:       1,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			BranchesSHA256:  scope.Digest([]byte("br")),
			CatalogSHA256:   scope.Digest([]byte("cat")),
			AdmittedThreads: []string{"p1:outer", "p1:outer/blocked_agent"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: rootFull},
		Members: []scope.Member{
			{
				MemberPath:             "",
				ThreadID:               "p1:outer",
				ApplicationID:          na(11),
				VersionID:              nv(12),
				FrozenDefinitionSHA256: rootFull,
				YAMLSHA256:             scope.Digest([]byte(rootYAML)),
				AllowedNodeIDs:         []string{"inner_map", "inner_par"},
				SourceReference:        &srcRef,
			},
			{
				MemberPath:             "blocked_agent",
				ThreadID:               "p1:outer/blocked_agent",
				ApplicationID:          na(21),
				VersionID:              nv(22),
				FrozenDefinitionSHA256: childFull,
				YAMLSHA256:             scope.Digest([]byte(childYAML)),
				AllowedNodeIDs:         []string{},
				SourceReference:        &childSrcRef,
			},
		},
		RequestedPurposes: []scope.Purpose{scope.CodeRecovery, scope.CodeDebug},
		Purposes:          []scope.Purpose{scope.CodeRecovery, scope.CodeDebug},
	}
	parentWire.Canonicalize()
	parentRef := parentWire.Reference()

	store := &mockScopeStore{
		claimOK:    true,
		jobRunning: true,
		claimInput: input,
		rootSource: srcWire,
		rootRaw:    rootRaw,
		scopesByID: map[string][]byte{parentWire.ScopeID: parentWire.CanonicalBytes()},
		defsByKey:  map[string][]byte{parentWire.ScopeID: rootRaw},
	}
	repo := &ExecutionChildScopesRepository{
		store: store,
		catalog: staticCatalogSource{result: storage.CapturedSavedChildCatalog{
			Members: []scope.Member{{
				MemberPath:             "",
				ThreadID:               "m1:item-0",
				ApplicationID:          na(11),
				VersionID:              nv(12),
				FrozenDefinitionSHA256: rootFull,
				YAMLSHA256:             scope.Digest([]byte(rootYAML)),
				AllowedNodeIDs:         []string{"run_code"},
			}},
			Definitions: map[string][]byte{rootFull: rootRaw},
		}},
		purposes: map[scope.Purpose]bool{
			scope.CodeRecovery:   true,
			scope.CodeDebug:      true,
			scope.CodeWorkspace:  true,
			scope.PlatformBroker: true,
		},
	}

	// M1: registering map_item or parallel_branch underneath blocked_agent (empty AllowedNodeIDs) fails with ErrDenied.
	for _, kind := range []string{"map_item", "parallel_branch"} {
		blockedReg := scope.Registration{
			SchemaVersion: scope.Schema,
			Parent:        &parentRef,
			Family: scope.OriginalFamily{
				Kind:            kind,
				ParentThreadID:  "p1:outer/blocked_agent",
				ChildThreadID:   map[string]string{"map_item": "m1:item-0", "parallel_branch": "p1:branch-0"}[kind],
				NodeID:          "inner_map",
				OwnedNodeID:     "run_code",
				GraphStep:       2,
				Ordinal:         0,
				ConfigSHA256:    scope.Digest([]byte("cfg")),
				InputSHA256:     scope.Digest([]byte("in")),
				WorkerSHA256:    map[string]string{"map_item": scope.Digest([]byte("w")), "parallel_branch": ""}[kind],
				SourceSHA256:    map[string]string{"map_item": scope.Digest([]byte("s")), "parallel_branch": ""}[kind],
				BranchesSHA256:  map[string]string{"map_item": "", "parallel_branch": scope.Digest([]byte("b"))}[kind],
				CatalogSHA256:   scope.Digest([]byte("c")),
				AdmittedThreads: []string{map[string]string{"map_item": "m1:item-0", "parallel_branch": "p1:branch-0"}[kind]},
			},
			Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: rootFull},
			Purposes: []scope.Purpose{scope.CodeRecovery},
			Members:  []scope.RequestedMember{{ThreadID: map[string]string{"map_item": "m1:item-0", "parallel_branch": "p1:branch-0"}[kind], FrozenDefinitionSHA256: rootFull}},
		}
		if _, err := repo.RegisterSavedChild(t.Context(), claim, blockedReg); !errors.Is(err, scope.ErrDenied) {
			t.Fatalf("M1 %s under blocked parent member got %v, want ErrDenied", kind, err)
		}
	}

	// Monotonic purpose narrowing across CodeRecovery / CodeDebug / CodeWorkspace / PlatformBroker:
	// parent has [CodeRecovery, CodeDebug]; child requests all four -> only [CodeRecovery, CodeDebug] survive.
	narrowedReg := scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &parentRef,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  "p1:outer",
			ChildThreadID:   "m1:item-0",
			NodeID:          "inner_map",
			OwnedNodeID:     "run_code",
			GraphStep:       2,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			WorkerSHA256:    scope.Digest([]byte("w")),
			SourceSHA256:    scope.Digest([]byte("s")),
			CatalogSHA256:   scope.Digest([]byte("c")),
			AdmittedThreads: []string{"m1:item-0"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: rootFull},
		Purposes: []scope.Purpose{scope.CodeRecovery, scope.CodeDebug, scope.CodeWorkspace, scope.PlatformBroker},
		Members:  []scope.RequestedMember{{ThreadID: "m1:item-0", FrozenDefinitionSHA256: rootFull}},
	}
	wire, err := repo.RegisterSavedChild(t.Context(), claim, narrowedReg)
	if err != nil {
		t.Fatalf("valid registration under allowed parent node failed: %v", err)
	}
	if !wire.Allows(scope.CodeRecovery) || !wire.Allows(scope.CodeDebug) || wire.Allows(scope.CodeWorkspace) || wire.Allows(scope.PlatformBroker) {
		t.Fatalf("child scope did not monotonically narrow Code purposes: %+v", wire.Purposes)
	}
}

func TestRegisterSavedChildParentMemberPathAndAgentNativeGuard(t *testing.T) {
	const parentYAML = `entry_point: helper
nodes:
  - id: helper
    type: agent
    tool: helper_agent
  - id: each
    type: map
    worker: blocked_scoped_agent
  - id: blocked_scoped_agent
    type: agent
    tool: blocked_helper_agent
`
	const childYAML = `entry_point: run_code
nodes:
  - id: run_code
    type: code
    language: python
    code: '1'
    input: []
    output: [res]
`
	toolEntry := func(alias string, appID, verID uint64) map[string]any {
		return map[string]any{
			"type":         "application",
			"toolkit_name": alias,
			"settings": map[string]any{
				"application_id":         na(appID).String(),
				"application_version_id": nv(verID).String(),
			},
		}
	}
	freezeJSON := func(appID, verID uint64, payload map[string]any) ([]byte, string, scope.SourceWire) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		raw, err = storage.FreezeHTTPChildVersion(na(appID), nv(verID), raw)
		if err != nil {
			t.Fatal(err)
		}
		full := scope.FrozenDefinitionDigest(pn(7), na(appID), nv(verID), raw)
		srcWire, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(appID), nv(verID), raw)
		if err != nil {
			t.Fatal(err)
		}
		return raw, full, srcWire
	}

	parentRaw, parentFull, parentSrcWire := freezeJSON(11, 12, map[string]any{
		"agent_type":   "pipeline",
		"instructions": parentYAML,
		"tools": []map[string]any{
			toolEntry("helper_agent", 21, 22),
			toolEntry("blocked_helper_agent", 31, 32),
			toolEntry("child_code", 41, 42),
		},
	})
	parentSrcRef := parentSrcWire.Reference()
	helperRaw, helperFull, helperSrcWire := freezeJSON(21, 22, map[string]any{
		"agent_type":   "agent",
		"instructions": "Run helper.",
		"tools":        []map[string]any{toolEntry("child_code", 41, 42)},
	})
	helperSrcRef := helperSrcWire.Reference()
	blockedHelperRaw, blockedHelperFull, blockedHelperSrcWire := freezeJSON(31, 32, map[string]any{
		"agent_type":   "agent",
		"instructions": "Run blocked helper.",
		"tools":        []map[string]any{toolEntry("child_code", 41, 42)},
	})
	blockedHelperSrcRef := blockedHelperSrcWire.Reference()
	childRaw, childFull, childSrcWire := freezeJSON(41, 42, map[string]any{
		"agent_type":   "pipeline",
		"instructions": childYAML,
	})
	childSrcRef := childSrcWire.Reference()

	rootSrcWire, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(11), nv(12), parentRaw)
	if err != nil {
		t.Fatal(err)
	}
	appJSON, _ := json.Marshal(map[string]any{
		"id":                na(11),
		"version_id":        nv(12),
		"source_definition": parentSrcRef,
		"version_details":   map[string]any{"instructions": parentYAML},
	})
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:    proto.String("root-thread"),
		Application: appJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	execID := "0123456789abcdef0123456789abcdef"
	rootThread := app.RootGraphThread("tenant-a", pn(7), pn(7), "root-thread")
	input := storage.HTTPActionInput{
		Payload:             payload,
		ProjectID:           pn(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		TenantID:            "tenant-a",
		ProjectionProjectID: pn(7),
		ClaimID:             "claim-1",
		LeaseEpoch:          1,
		Deadline:            time.Now().Add(time.Minute),
	}
	claim := storage.ContentClaim{
		ExecutionID:     execID,
		Generation:      1,
		ClaimID:         "claim-1",
		FenceToken:      bytes.Repeat([]byte{0x42}, 32),
		PeerCertificate: testWorkloadCert(t, "spiffe://elitea.local/ns/default/sa/worker"),
	}

	s1Wire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         execID,
		Generation:          1,
		TenantID:            "tenant-a",
		ResourceProjectID:   pn(7),
		ProjectionProjectID: pn(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     scope.Digest(payload),
		Family: scope.OriginalFamily{
			Kind:            "parallel_branch",
			ParentThreadID:  rootThread,
			ChildThreadID:   "p1:outer",
			NodeID:          "each",
			OwnedNodeID:     "helper",
			GraphStep:       1,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			BranchesSHA256:  scope.Digest([]byte("br")),
			CatalogSHA256:   scope.Digest([]byte("cat")),
			AdmittedThreads: []string{"p1:outer", "p1:outer/blocked_scoped_agent", "p1:outer/helper"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: parentFull},
		Members: []scope.Member{
			{
				MemberPath:             "",
				ThreadID:               "p1:outer",
				ApplicationID:          na(11),
				VersionID:              nv(12),
				FrozenDefinitionSHA256: parentFull,
				YAMLSHA256:             scope.Digest([]byte(parentYAML)),
				AllowedNodeIDs:         []string{"helper"},
				SourceReference:        &parentSrcRef,
			},
			{
				MemberPath:             "helper",
				ThreadID:               "p1:outer/helper",
				ApplicationID:          na(21),
				VersionID:              nv(22),
				FrozenDefinitionSHA256: helperFull,
				YAMLSHA256:             scope.Digest([]byte("Run helper.")),
				AllowedNodeIDs:         []string{},
				SourceReference:        &helperSrcRef,
			},
			{
				MemberPath:             "blocked_scoped_agent",
				ThreadID:               "p1:outer/blocked_scoped_agent",
				ApplicationID:          na(31),
				VersionID:              nv(32),
				FrozenDefinitionSHA256: blockedHelperFull,
				YAMLSHA256:             scope.Digest([]byte("Run blocked helper.")),
				AllowedNodeIDs:         []string{},
				SourceReference:        &blockedHelperSrcRef,
			},
		},
		RequestedPurposes: []scope.Purpose{scope.CodeRecovery},
		Purposes:          []scope.Purpose{scope.CodeRecovery},
	}
	s1Wire.Canonicalize()
	s1Ref := s1Wire.Reference()

	store := &mockScopeStore{
		claimOK:    true,
		jobRunning: true,
		claimInput: input,
		rootSource: rootSrcWire,
		rootRaw:    parentRaw,
		scopesByID: map[string][]byte{s1Wire.ScopeID: s1Wire.CanonicalBytes()},
		defsByKey: map[string][]byte{
			parentFull:        parentRaw,
			helperFull:        helperRaw,
			blockedHelperFull: blockedHelperRaw,
			childFull:         childRaw,
		},
		sourcesByID: map[string][]byte{
			parentSrcRef.SourceID:        parentSrcWire.CanonicalBytes(),
			helperSrcRef.SourceID:        helperSrcWire.CanonicalBytes(),
			blockedHelperSrcRef.SourceID: blockedHelperSrcWire.CanonicalBytes(),
			childSrcRef.SourceID:         childSrcWire.CanonicalBytes(),
		},
		sourcesByDef: map[string][]byte{
			childFull: childSrcWire.CanonicalBytes(),
		},
	}
	makeAgentNativeReg := func(parentThread, tag string) scope.Registration {
		callName := storage.SavedApplicationCallName(na(41), nv(42))
		batch := "batch-" + tag
		call := "call-" + tag
		argsDigest := scope.Digest([]byte("args-" + tag))
		lineage, err := json.Marshal(struct {
			Schema    string `json:"schema"`
			Batch     string `json:"original_batch_event_id"`
			Ordinal   uint32 `json:"original_ordinal"`
			Call      string `json:"parent_call_id"`
			Tool      string `json:"tool_name"`
			Arguments string `json:"arguments_digest"`
		}{
			Schema:    "elitea.pipeline.tool-call.v1",
			Batch:     batch,
			Ordinal:   1,
			Call:      call,
			Tool:      callName,
			Arguments: argsDigest,
		})
		if err != nil {
			t.Fatal(err)
		}
		childThread := durableToolPipelineThread(parentThread, batch, 1, call, callName, argsDigest)
		return scope.Registration{
			SchemaVersion: scope.Schema,
			Parent:        &s1Ref,
			Family: scope.OriginalFamily{
				Kind:                   "agent_native",
				ParentThreadID:         parentThread,
				ChildThreadID:          childThread,
				NodeID:                 callName,
				GraphStep:              2,
				Ordinal:                1,
				OriginalInvocationID:   "inv-" + tag,
				OriginalCallID:         call,
				OriginalBatchSHA256:    scope.Digest([]byte(batch)),
				OriginalLineageWireB64: base64.StdEncoding.EncodeToString(lineage),
				InputSHA256:            argsDigest,
				CatalogSHA256:          scope.Digest([]byte("cat-" + tag)),
				AdmittedThreads:        []string{childThread},
			},
			Selected: scope.SavedSelector{ApplicationID: na(41), VersionID: nv(42), FrozenDefinitionSHA256: childFull},
			Purposes: []scope.Purpose{scope.CodeRecovery},
			Members:  []scope.RequestedMember{{ThreadID: childThread, FrozenDefinitionSHA256: childFull}},
		}
	}

	helperReg := makeAgentNativeReg("p1:outer/helper", "helper")
	repo := &ExecutionChildScopesRepository{
		store: store,
		catalog: staticCatalogSource{result: storage.CapturedSavedChildCatalog{
			Members: []scope.Member{{
				MemberPath:             "",
				ThreadID:               helperReg.Family.ChildThreadID,
				ApplicationID:          na(41),
				VersionID:              nv(42),
				FrozenDefinitionSHA256: childFull,
				YAMLSHA256:             scope.Digest([]byte(childYAML)),
				AllowedNodeIDs:         []string{"run_code"},
			}},
			Definitions: map[string][]byte{childFull: childRaw},
		}},
		purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
	}

	// 1. Negative: pipeline parent registering agent_native under Parent != nil is refused.
	if _, err := repo.RegisterSavedChild(t.Context(), claim, makeAgentNativeReg("p1:outer", "pipeline")); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("SEC-PR2-01 pipeline parent agent_native got %v, want ErrDenied", err)
	}

	// 2. Negative: blocked fan-out ScopedAgent registering agent_native is refused.
	if _, err := repo.RegisterSavedChild(t.Context(), claim, makeAgentNativeReg("p1:outer/blocked_scoped_agent", "blocked")); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("SEC-PR2-01 blocked ScopedAgent agent_native got %v, want ErrDenied", err)
	}

	// 3. Positive: unblocked ScopedAgent registering agent_native is admitted.
	wire, err := repo.RegisterSavedChild(t.Context(), claim, helperReg)
	if err != nil {
		t.Fatalf("unblocked ScopedAgent agent_native failed: %v", err)
	}
	if wire.Parent == nil || *wire.Parent != s1Ref || !wire.Allows(scope.CodeRecovery) {
		t.Fatalf("unexpected child wire for unblocked ScopedAgent: %+v", wire)
	}
}
