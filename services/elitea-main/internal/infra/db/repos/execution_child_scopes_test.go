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

func TestRegisterSavedChildCumulativeDepthAcrossChainedScopes(t *testing.T) {
	toolEntry := func(name string, appID, verID uint64) map[string]any {
		return map[string]any{
			"name":     name,
			"type":     "application",
			"settings": map[string]any{"application_id": na(appID), "application_version_id": nv(verID)},
		}
	}
	freezeJSON := func(appID, verID uint64, value map[string]any) ([]byte, string, scope.SourceWire) {
		raw, err := json.Marshal(value)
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

	callName := storage.SavedApplicationCallName(na(41), nv(42))
	helperYAML := "Run helper."
	pipeYAML := "state: {}\nentry_point: n1\nnodes: []\n"
	childYAML := "state: {}\nentry_point: run_code\nnodes: []\n"

	pipeRaw, pipeFull, pipeSrcWire := freezeJSON(11, 12, map[string]any{
		"agent_type":   "pipeline",
		"instructions": pipeYAML,
		"tools":        []map[string]any{toolEntry("helper", 21, 22), toolEntry("child_code", 41, 42)},
	})
	pipeSrcRef := pipeSrcWire.Reference()
	agentChildRaw, agentChildFull, agentChildSrcWire := freezeJSON(41, 42, map[string]any{
		"agent_type":   "agent",
		"instructions": helperYAML,
		"tools":        []map[string]any{toolEntry("helper_tool", 41, 42)},
	})
	agentChildSrcRef := agentChildSrcWire.Reference()
	childPipeRaw, childPipeFull, childPipeSrcWire := freezeJSON(51, 52, map[string]any{
		"agent_type":   "pipeline",
		"instructions": childYAML,
	})
	childPipeSrcRef := childPipeSrcWire.Reference()

	appJSON, _ := json.Marshal(map[string]any{
		"id":                na(11),
		"version_id":        nv(12),
		"source_definition": pipeSrcRef,
		"version_details":   map[string]any{"instructions": pipeYAML},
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

	store := &mockScopeStore{
		claimOK:    true,
		jobRunning: true,
		claimInput: input,
		rootSource: pipeSrcWire,
		rootRaw:    pipeRaw,
		scopesByID: map[string][]byte{},
		defsByKey: map[string][]byte{
			pipeFull:       pipeRaw,
			agentChildFull: agentChildRaw,
			childPipeFull:  childPipeRaw,
		},
		sourcesByID: map[string][]byte{
			pipeSrcRef.SourceID:       pipeSrcWire.CanonicalBytes(),
			agentChildSrcRef.SourceID: agentChildSrcWire.CanonicalBytes(),
			childPipeSrcRef.SourceID:  childPipeSrcWire.CanonicalBytes(),
		},
		sourcesByDef: map[string][]byte{
			pipeFull:       pipeSrcWire.CanonicalBytes(),
			agentChildFull: agentChildSrcWire.CanonicalBytes(),
			childPipeFull:  childPipeSrcWire.CanonicalBytes(),
		},
	}

	makeLineage := func(tag string) (string, string, string, string, string) {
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
		return batch, call, argsDigest, base64.StdEncoding.EncodeToString(lineage), scope.Digest([]byte(batch))
	}

	// Build a chain S1 (root agent_graph, member_path="") -> S2..S7 (each agent_native,
	// hop = 1, non-pipeline member so SEC-PR2-01 stays intact). S7 reaches cumulative depth 6.
	s1Wire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         claim.ExecutionID,
		Generation:          claim.Generation,
		TenantID:            input.TenantID,
		ResourceProjectID:   input.ProjectID,
		ProjectionProjectID: input.ProjectionProjectID,
		ActorID:             input.ActorID,
		RootInputSHA256:     scope.Digest(input.Payload),
		Family: scope.OriginalFamily{
			Kind:                   "agent_graph",
			ParentThreadID:         rootThread,
			ChildThreadID:          "p1:chain",
			NodeID:                 "entry",
			GraphStep:              1,
			Ordinal:                1,
			OriginalInvocationID:   "inv-s1",
			OriginalCallID:         "call-s1",
			OriginalBatchSHA256:    scope.Digest([]byte("batch-s1")),
			OriginalLineageWireB64: base64.StdEncoding.EncodeToString([]byte(`{"schema":"elitea.pipeline.tool-call.v1","original_batch_event_id":"batch-s1","original_ordinal":1,"parent_call_id":"call-s1","tool_name":"entry","arguments_digest":"` + scope.Digest([]byte("args-s1")) + `"}`)),
			InputSHA256:            scope.Digest([]byte("args-s1")),
			CatalogSHA256:          scope.Digest([]byte("cat-s1")),
			AdmittedThreads:        []string{"p1:chain"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(41), VersionID: nv(42), FrozenDefinitionSHA256: agentChildFull},
		Members: []scope.Member{
			{
				MemberPath:             "",
				ThreadID:               "p1:chain",
				ApplicationID:          na(41),
				VersionID:              nv(42),
				FrozenDefinitionSHA256: agentChildFull,
				YAMLSHA256:             scope.Digest([]byte(helperYAML)),
				AllowedNodeIDs:         []string{},
				SourceReference:        &agentChildSrcRef,
			},
		},
		RequestedPurposes: []scope.Purpose{scope.CodeRecovery},
		Purposes:          []scope.Purpose{scope.CodeRecovery},
	}
	s1Wire.Canonicalize()
	store.scopesByID[s1Wire.ScopeID] = s1Wire.CanonicalBytes()

	makeRepo := func(memberThread string, appID objectids.ApplicationID, verID objectids.ApplicationVersionID, defFull string, raw []byte, yamlText string) *ExecutionChildScopesRepository {
		return &ExecutionChildScopesRepository{
			store: store,
			catalog: staticCatalogSource{result: storage.CapturedSavedChildCatalog{
				Members: []scope.Member{{
					MemberPath:             "",
					ThreadID:               memberThread,
					ApplicationID:          appID,
					VersionID:              verID,
					FrozenDefinitionSHA256: defFull,
					YAMLSHA256:             scope.Digest([]byte(yamlText)),
					AllowedNodeIDs:         []string{},
				}},
				Definitions: map[string][]byte{defFull: raw},
			}},
			purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
		}
	}

	prevRef := s1Wire.Reference()
	prevThread := "p1:chain"
	// s1Wire (root agent_graph) already consumes hop 1, so 5 more agent_native
	// hops reach effective depth 6 (allowed); the 6th hits effective depth 7.
	for depth := 1; depth <= scope.MaxMemberPathTiers-1; depth++ {
		tag := "d" + string(rune('0'+depth))
		batch, call, argsDigest, lineageB64, batchDigest := makeLineage(tag)
		childThread := durableToolPipelineThread(prevThread, batch, 1, call, callName, argsDigest)
		reg := scope.Registration{
			SchemaVersion: scope.Schema,
			Parent:        &prevRef,
			Family: scope.OriginalFamily{
				Kind:                   "agent_native",
				ParentThreadID:         prevThread,
				ChildThreadID:          childThread,
				NodeID:                 callName,
				GraphStep:              uint64(depth + 1),
				Ordinal:                1,
				OriginalInvocationID:   "inv-" + tag,
				OriginalCallID:         call,
				OriginalBatchSHA256:    batchDigest,
				OriginalLineageWireB64: lineageB64,
				InputSHA256:            argsDigest,
				CatalogSHA256:          scope.Digest([]byte("cat-" + tag)),
				AdmittedThreads:        []string{childThread},
			},
			Selected: scope.SavedSelector{ApplicationID: na(41), VersionID: nv(42), FrozenDefinitionSHA256: agentChildFull},
			Purposes: []scope.Purpose{scope.CodeRecovery},
			Members:  []scope.RequestedMember{{ThreadID: childThread, FrozenDefinitionSHA256: agentChildFull}},
		}
		repo := makeRepo(childThread, na(41), nv(42), agentChildFull, agentChildRaw, helperYAML)
		wire, err := repo.RegisterSavedChild(t.Context(), claim, reg)
		if err != nil {
			t.Fatalf("chained depth %d should be allowed, got %v", depth, err)
		}
		store.scopesByID[wire.ScopeID] = wire.CanonicalBytes()
		prevRef = wire.Reference()
		prevThread = childThread
	}

	// Depth 7 must be denied with scope.ErrDenied.
	batch7, call7, args7, lineage7, batchDigest7 := makeLineage("d7")
	child7 := durableToolPipelineThread(prevThread, batch7, 1, call7, callName, args7)
	reg7 := scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &prevRef,
		Family: scope.OriginalFamily{
			Kind:                   "agent_native",
			ParentThreadID:         prevThread,
			ChildThreadID:          child7,
			NodeID:                 callName,
			GraphStep:              8,
			Ordinal:                1,
			OriginalInvocationID:   "inv-d7",
			OriginalCallID:         call7,
			OriginalBatchSHA256:    batchDigest7,
			OriginalLineageWireB64: lineage7,
			InputSHA256:            args7,
			CatalogSHA256:          scope.Digest([]byte("cat-d7")),
			AdmittedThreads:        []string{child7},
		},
		Selected: scope.SavedSelector{ApplicationID: na(41), VersionID: nv(42), FrozenDefinitionSHA256: agentChildFull},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members:  []scope.RequestedMember{{ThreadID: child7, FrozenDefinitionSHA256: agentChildFull}},
	}
	if _, err := makeRepo(child7, na(41), nv(42), agentChildFull, agentChildRaw, helperYAML).RegisterSavedChild(t.Context(), claim, reg7); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("chained depth 7 got %v, want ErrDenied", err)
	}

	// Valid 6-tier ETL shape: root agent_graph scope (parent == nil, hop 1)
	// holding a 4-tier member path ("n1/n2/n3/n4", depth 5) spawning a map_item
	// with depth 1 ("n5") stays at 1 + 4 + 0 + 1 = 6 and MUST be allowed.
	etlMembers := []scope.Member{
		{MemberPath: "", ThreadID: "p1:etl", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n1"}, SourceReference: &pipeSrcRef},
		{MemberPath: "n1", ThreadID: "p1:etl/n1", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n2"}, SourceReference: &pipeSrcRef},
		{MemberPath: "n1/n2", ThreadID: "p1:etl/n1/n2", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n3"}, SourceReference: &pipeSrcRef},
		{MemberPath: "n1/n2/n3", ThreadID: "p1:etl/n1/n2/n3", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n4"}, SourceReference: &pipeSrcRef},
		{MemberPath: "n1/n2/n3/n4", ThreadID: "p1:etl/n1/n2/n3/n4", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"per_batch"}, SourceReference: &pipeSrcRef},
	}
	etlWire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         claim.ExecutionID,
		Generation:          claim.Generation,
		TenantID:            input.TenantID,
		ResourceProjectID:   input.ProjectID,
		ProjectionProjectID: input.ProjectionProjectID,
		ActorID:             input.ActorID,
		RootInputSHA256:     scope.Digest(input.Payload),
		Family: scope.OriginalFamily{
			Kind:                   "agent_graph",
			ParentThreadID:         rootThread,
			ChildThreadID:          "p1:etl",
			NodeID:                 "etl_entry",
			GraphStep:              1,
			Ordinal:                1,
			OriginalInvocationID:   "inv-etl",
			OriginalCallID:         "call-etl",
			OriginalBatchSHA256:    scope.Digest([]byte("batch-etl")),
			OriginalLineageWireB64: base64.StdEncoding.EncodeToString([]byte(`{"schema":"elitea.pipeline.tool-call.v1","original_batch_event_id":"batch-etl","original_ordinal":1,"parent_call_id":"call-etl","tool_name":"etl_entry","arguments_digest":"` + scope.Digest([]byte("args-etl")) + `"}`)),
			InputSHA256:            scope.Digest([]byte("args-etl")),
			CatalogSHA256:          scope.Digest([]byte("cat-etl")),
			AdmittedThreads: []string{
				"p1:etl", "p1:etl/n1", "p1:etl/n1/n2", "p1:etl/n1/n2/n3", "p1:etl/n1/n2/n3/n4",
			},
		},
		Selected:          scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull},
		Members:           etlMembers,
		RequestedPurposes: []scope.Purpose{scope.CodeRecovery},
		Purposes:          []scope.Purpose{scope.CodeRecovery},
	}
	etlWire.Canonicalize()
	store.scopesByID[etlWire.ScopeID] = etlWire.CanonicalBytes()
	etlRef := etlWire.Reference()
	mapThread := "m1:etl-0"
	etlMapReg := scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &etlRef,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  "p1:etl/n1/n2/n3/n4",
			ChildThreadID:   mapThread,
			NodeID:          "per_batch",
			OwnedNodeID:     "n5",
			GraphStep:       2,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("map-cfg")),
			InputSHA256:     scope.Digest([]byte("map-in")),
			WorkerSHA256:    scope.Digest([]byte("map-cfg")),
			SourceSHA256:    scope.Digest([]byte("map-src")),
			CatalogSHA256:   scope.Digest([]byte("map-cat")),
			AdmittedThreads: []string{mapThread, mapThread + "/n5"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: mapThread, FrozenDefinitionSHA256: pipeFull},
			{MemberPath: "n5", ThreadID: mapThread + "/n5", FrozenDefinitionSHA256: childPipeFull},
		},
	}
	etlMapRepo := &ExecutionChildScopesRepository{
		store: store,
		catalog: staticCatalogSource{result: storage.CapturedSavedChildCatalog{
			Members: []scope.Member{
				{MemberPath: "", ThreadID: mapThread, ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n5"}},
				{MemberPath: "n5", ThreadID: mapThread + "/n5", ApplicationID: na(51), VersionID: nv(52), FrozenDefinitionSHA256: childPipeFull, YAMLSHA256: scope.Digest([]byte(childYAML)), AllowedNodeIDs: []string{}},
			},
			Definitions: map[string][]byte{pipeFull: pipeRaw, childPipeFull: childPipeRaw},
		}},
		purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
	}
	if _, err := etlMapRepo.RegisterSavedChild(t.Context(), claim, etlMapReg); err != nil {
		t.Fatalf("6-tier ETL map_item shape should be allowed, got %v", err)
	}

	// Root agent_graph with 5 tiers (depth 6) spawning map_item depth 1 (total 7) MUST be denied.
	etlDeepWire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         claim.ExecutionID,
		Generation:          claim.Generation,
		TenantID:            input.TenantID,
		ResourceProjectID:   input.ProjectID,
		ProjectionProjectID: input.ProjectionProjectID,
		ActorID:             input.ActorID,
		RootInputSHA256:     scope.Digest(input.Payload),
		Family: scope.OriginalFamily{
			Kind:                   "agent_graph",
			ParentThreadID:         rootThread,
			ChildThreadID:          "p1:etl-d6",
			NodeID:                 "etl_entry",
			GraphStep:              1,
			Ordinal:                1,
			OriginalInvocationID:   "inv-etl-d6",
			OriginalCallID:         "call-etl-d6",
			OriginalBatchSHA256:    scope.Digest([]byte("batch-etl-d6")),
			OriginalLineageWireB64: base64.StdEncoding.EncodeToString([]byte(`{"schema":"elitea.pipeline.tool-call.v1","original_batch_event_id":"batch-etl-d6","original_ordinal":1,"parent_call_id":"call-etl-d6","tool_name":"etl_entry","arguments_digest":"` + scope.Digest([]byte("args-etl-d6")) + `"}`)),
			InputSHA256:            scope.Digest([]byte("args-etl-d6")),
			CatalogSHA256:          scope.Digest([]byte("cat-etl-d6")),
			AdmittedThreads: []string{
				"p1:etl-d6", "p1:etl-d6/n1", "p1:etl-d6/n1/n2", "p1:etl-d6/n1/n2/n3", "p1:etl-d6/n1/n2/n3/n4", "p1:etl-d6/n1/n2/n3/n4/n5",
			},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull},
		Members: []scope.Member{
			{MemberPath: "", ThreadID: "p1:etl-d6", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n1"}, SourceReference: &pipeSrcRef},
			{MemberPath: "n1", ThreadID: "p1:etl-d6/n1", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n2"}, SourceReference: &pipeSrcRef},
			{MemberPath: "n1/n2", ThreadID: "p1:etl-d6/n1/n2", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n3"}, SourceReference: &pipeSrcRef},
			{MemberPath: "n1/n2/n3", ThreadID: "p1:etl-d6/n1/n2/n3", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n4"}, SourceReference: &pipeSrcRef},
			{MemberPath: "n1/n2/n3/n4", ThreadID: "p1:etl-d6/n1/n2/n3/n4", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"n5"}, SourceReference: &pipeSrcRef},
			{MemberPath: "n1/n2/n3/n4/n5", ThreadID: "p1:etl-d6/n1/n2/n3/n4/n5", ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull, YAMLSHA256: scope.Digest([]byte(pipeYAML)), AllowedNodeIDs: []string{"per_batch"}, SourceReference: &pipeSrcRef},
		},
		RequestedPurposes: []scope.Purpose{scope.CodeRecovery},
		Purposes:          []scope.Purpose{scope.CodeRecovery},
	}
	etlDeepWire.Canonicalize()
	store.scopesByID[etlDeepWire.ScopeID] = etlDeepWire.CanonicalBytes()
	etlDeepRef := etlDeepWire.Reference()
	etlDepth7Reg := scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &etlDeepRef,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  "p1:etl-d6/n1/n2/n3/n4/n5",
			ChildThreadID:   "m1:etl-d7",
			NodeID:          "per_batch",
			OwnedNodeID:     "n6",
			GraphStep:       2,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("map-cfg")),
			InputSHA256:     scope.Digest([]byte("map-in")),
			WorkerSHA256:    scope.Digest([]byte("map-cfg")),
			SourceSHA256:    scope.Digest([]byte("map-src")),
			CatalogSHA256:   scope.Digest([]byte("map-cat")),
			AdmittedThreads: []string{"m1:etl-d7", "m1:etl-d7/n6"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: "m1:etl-d7", FrozenDefinitionSHA256: pipeFull},
			{MemberPath: "n6", ThreadID: "m1:etl-d7/n6", FrozenDefinitionSHA256: childPipeFull},
		},
	}
	if _, err := etlMapRepo.RegisterSavedChild(t.Context(), claim, etlDepth7Reg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("root agent_graph(5 tiers) + map_item(1 tier) = depth 7 got %v, want ErrDenied", err)
	}

	// (a) SEC-PR2-01 stays enforced under the generalized depth check:
	// agent_native under a pipeline parent member is denied even at shallow depth.
	shallowBatch, shallowCall, shallowArgs, shallowLineage, shallowBatchDigest := makeLineage("sec-pr2-01")
	shallowChild := durableToolPipelineThread("p1:etl", shallowBatch, 1, shallowCall, callName, shallowArgs)
	secPR2Reg := scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &etlRef,
		Family: scope.OriginalFamily{
			Kind:                   "agent_native",
			ParentThreadID:         "p1:etl",
			ChildThreadID:          shallowChild,
			NodeID:                 callName,
			GraphStep:              2,
			Ordinal:                1,
			OriginalInvocationID:   "inv-sec-pr2-01",
			OriginalCallID:         shallowCall,
			OriginalBatchSHA256:    shallowBatchDigest,
			OriginalLineageWireB64: shallowLineage,
			InputSHA256:            shallowArgs,
			CatalogSHA256:          scope.Digest([]byte("cat-sec-pr2-01")),
			AdmittedThreads:        []string{shallowChild},
		},
		Selected: scope.SavedSelector{ApplicationID: na(41), VersionID: nv(42), FrozenDefinitionSHA256: agentChildFull},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members:  []scope.RequestedMember{{ThreadID: shallowChild, FrozenDefinitionSHA256: agentChildFull}},
	}
	if _, err := makeRepo(shallowChild, na(41), nv(42), agentChildFull, agentChildRaw, helperYAML).RegisterSavedChild(t.Context(), claim, secPR2Reg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("SEC-PR2-01 pipeline parent agent_native got %v, want ErrDenied", err)
	}

	// (c) map_item and parallel_branch cumulative depth 7 (1 + 4 + 0 + 2 = 7) are denied with scope.ErrDenied.
	for _, kind := range []string{"map_item", "parallel_branch"} {
		fanThread := "m1:etl-too-deep"
		family := scope.OriginalFamily{
			Kind:            kind,
			ParentThreadID:  "p1:etl/n1/n2/n3/n4",
			ChildThreadID:   fanThread,
			NodeID:          "per_batch",
			OwnedNodeID:     "n5",
			GraphStep:       3,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte(kind + "-cfg")),
			InputSHA256:     scope.Digest([]byte(kind + "-in")),
			CatalogSHA256:   scope.Digest([]byte(kind + "-cat")),
			AdmittedThreads: []string{fanThread, fanThread + "/n5", fanThread + "/n5/n6"},
		}
		if kind == "map_item" {
			family.WorkerSHA256 = scope.Digest([]byte(kind + "-cfg"))
			family.SourceSHA256 = scope.Digest([]byte(kind + "-src"))
		} else {
			fanThread = "p1:etl-too-deep"
			family.ChildThreadID = fanThread
			family.BranchesSHA256 = scope.Digest([]byte(kind + "-br"))
			family.AdmittedThreads = []string{fanThread, fanThread + "/n5", fanThread + "/n5/n6"}
		}
		tooDeepReg := scope.Registration{
			SchemaVersion: scope.Schema,
			Parent:        &etlRef,
			Family:        family,
			Selected:      scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: pipeFull},
			Purposes:      []scope.Purpose{scope.CodeRecovery},
			Members: []scope.RequestedMember{
				{MemberPath: "", ThreadID: fanThread, FrozenDefinitionSHA256: pipeFull},
				{MemberPath: "n5", ThreadID: fanThread + "/n5", FrozenDefinitionSHA256: childPipeFull},
				{MemberPath: "n5/n6", ThreadID: fanThread + "/n5/n6", FrozenDefinitionSHA256: childPipeFull},
			},
		}
		if _, err := etlMapRepo.RegisterSavedChild(t.Context(), claim, tooDeepReg); !errors.Is(err, scope.ErrDenied) {
			t.Fatalf("%s cumulative depth 7 got %v, want ErrDenied", kind, err)
		}
	}

	// (b) orchestrator_launch depth anchoring via enclosingScopeStaticDepthFromChainTx:
	// build a 5-hop admitted orchestrator_launch chain ending at a non-pipeline
	// agent member (depth 5), verify enclosingScopeStaticDepthFromChainTx returns 5,
	// depth-6 agent_native (5 + 1 + 0 = 6) is allowed, and depth-7 (5 + 1 + 1 = 7) is denied.
	launchStore := &launchAwareScopeStore{
		mockScopeStore: store,
		launches:       map[string]delegatedLaunchReceipt{},
	}
	var parentLaunchID string
	var parentOrchRef *scope.Reference
	var lastOrchWire scope.Wire
	parentOrchThread := rootThread
	var ancestors []objectids.ApplicationID
	for d := 1; d <= 5; d++ {
		appID, verID := na(uint64(100+d)), nv(uint64(200+d))
		defFull, srcRef := agentChildFull, agentChildSrcRef
		if d == 5 {
			appID, verID = na(41), nv(42)
		} else {
			_, frozenDef, frozenSrc := freezeJSON(uint64(100+d), uint64(200+d), map[string]any{
				"agent_type":   "agent",
				"instructions": helperYAML,
				"tools":        []map[string]any{toolEntry("helper_tool", 41, 42)},
			})
			defFull = frozenDef
			srcRef = frozenSrc.Reference()
		}
		invID := "orch-inv-" + string(rune('0'+d))
		callID := "orch-call-" + string(rune('0'+d))
		batchID := "orch-batch-" + string(rune('0'+d))
		argsDigest := scope.Digest([]byte("orch-args-" + string(rune('0'+d))))
		launchID := delegatedLaunchID(claim.ExecutionID, claim.Generation, scope.Digest(input.Payload), parentLaunchID, callID, batchID, 1)
		receipt := delegatedLaunchReceipt{
			ExecutionID:         claim.ExecutionID,
			Generation:          claim.Generation,
			LaunchID:            launchID,
			ParentLaunchID:      parentLaunchID,
			ResourceProjectID:   input.ProjectID,
			ProjectionProjectID: input.ProjectionProjectID,
			ActorID:             input.ActorID,
			RootInputSHA256:     scope.Digest(input.Payload),
			ApplicationID:       appID,
			VersionID:           verID,
			Kind:                "agent",
			Depth:               uint32(d),
			AncestorIDs:         append([]objectids.ApplicationID{}, ancestors...),
			DefinitionSHA256:    defFull,
			AllowedPurposes:     []string{string(scope.CodeRecovery)},
			BudgetEpoch:         1,
			CallID:              callID,
			BatchEventID:        batchID,
			Ordinal:             1,
			ArgumentsSHA256:     argsDigest,
			State:               "admitted",
			AdmittedClaimID:     input.ClaimID,
			AdmittedLeaseEpoch:  int64(input.LeaseEpoch),
		}
		receipt.DigestSHA256 = delegatedLaunchDigest(receipt)
		launchStore.launches[launchID] = receipt
		childThread := scope.OrchestratorLaunchChildThread(parentOrchThread, receipt.LaunchID, receipt.DigestSHA256)
		orchWire := scope.Wire{
			SchemaVersion:       scope.Schema,
			Revision:            1,
			ExecutionID:         claim.ExecutionID,
			Generation:          claim.Generation,
			TenantID:            input.TenantID,
			ResourceProjectID:   input.ProjectID,
			ProjectionProjectID: input.ProjectionProjectID,
			ActorID:             input.ActorID,
			RootInputSHA256:     scope.Digest(input.Payload),
			Parent:              parentOrchRef,
			Family: scope.OriginalFamily{
				Kind:                 "orchestrator_launch",
				ParentThreadID:       parentOrchThread,
				ChildThreadID:        childThread,
				NodeID:               "orch_delegate",
				GraphStep:            uint64(d),
				Ordinal:              1,
				OriginalInvocationID: invID,
				OriginalCallID:       callID,
				OriginalBatchSHA256:  scope.Digest([]byte(batchID)),
				InputSHA256:          argsDigest,
				CatalogSHA256:        scope.Digest([]byte("orch-cat-" + string(rune('0'+d)))),
				AdmittedThreads:      []string{childThread},
				DelegatedLaunch: &scope.DelegatedLaunchRef{
					LaunchID:     receipt.LaunchID,
					DigestSHA256: receipt.DigestSHA256,
				},
			},
			Selected: scope.SavedSelector{ApplicationID: appID, VersionID: verID, FrozenDefinitionSHA256: defFull},
			Members: []scope.Member{{
				MemberPath:             "",
				ThreadID:               childThread,
				ApplicationID:          appID,
				VersionID:              verID,
				FrozenDefinitionSHA256: defFull,
				YAMLSHA256:             srcRef.YAMLSHA256,
				AllowedNodeIDs:         []string{},
				SourceReference:        &srcRef,
			}},
			RequestedPurposes: []scope.Purpose{scope.CodeRecovery},
			Purposes:          []scope.Purpose{scope.CodeRecovery},
		}
		orchWire.Canonicalize()
		store.scopesByID[orchWire.ScopeID] = orchWire.CanonicalBytes()
		lastOrchWire = orchWire
		refCopy := orchWire.Reference()
		parentOrchRef = &refCopy
		parentOrchThread = childThread
		parentLaunchID = receipt.LaunchID
		ancestors = append(ancestors, appID)
	}
	anchoredDepth, err := enclosingScopeStaticDepthFromChainTx(t.Context(), launchStore, claim, []scope.Wire{lastOrchWire}, "")
	if err != nil {
		t.Fatalf("enclosingScopeStaticDepthFromChainTx on depth-5 orchestrator_launch failed: %v", err)
	}
	if anchoredDepth != 5 {
		t.Fatalf("enclosingScopeStaticDepthFromChainTx = %d, want 5", anchoredDepth)
	}
	orchChildBatch, orchChildCall, orchChildArgs, orchChildLineage, orchChildBatchDigest := makeLineage("orch-d6")
	orchChild6 := durableToolPipelineThread(parentOrchThread, orchChildBatch, 1, orchChildCall, callName, orchChildArgs)
	orchReg6 := scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        parentOrchRef,
		Family: scope.OriginalFamily{
			Kind:                   "agent_native",
			ParentThreadID:         parentOrchThread,
			ChildThreadID:          orchChild6,
			NodeID:                 callName,
			GraphStep:              6,
			Ordinal:                1,
			OriginalInvocationID:   "inv-orch-d6",
			OriginalCallID:         orchChildCall,
			OriginalBatchSHA256:    orchChildBatchDigest,
			OriginalLineageWireB64: orchChildLineage,
			InputSHA256:            orchChildArgs,
			CatalogSHA256:          scope.Digest([]byte("cat-orch-d6")),
			AdmittedThreads:        []string{orchChild6},
		},
		Selected: scope.SavedSelector{ApplicationID: na(41), VersionID: nv(42), FrozenDefinitionSHA256: agentChildFull},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members:  []scope.RequestedMember{{ThreadID: orchChild6, FrozenDefinitionSHA256: agentChildFull}},
	}
	orchRepo6 := &ExecutionChildScopesRepository{
		store: launchStore,
		catalog: staticCatalogSource{result: storage.CapturedSavedChildCatalog{
			Members: []scope.Member{{
				MemberPath:             "",
				ThreadID:               orchChild6,
				ApplicationID:          na(41),
				VersionID:              nv(42),
				FrozenDefinitionSHA256: agentChildFull,
				YAMLSHA256:             scope.Digest([]byte(helperYAML)),
				AllowedNodeIDs:         []string{},
			}},
			Definitions: map[string][]byte{agentChildFull: agentChildRaw},
		}},
		purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
	}
	if _, err := orchRepo6.RegisterSavedChild(t.Context(), claim, orchReg6); err != nil {
		t.Fatalf("depth-6 agent_native under depth-5 orchestrator_launch failed: %v", err)
	}
	orchChild7Batch, orchChild7Call, orchChild7Args, orchChild7Lineage, orchChild7BatchDigest := makeLineage("orch-d7")
	orchChild7 := durableToolPipelineThread(parentOrchThread, orchChild7Batch, 1, orchChild7Call, callName, orchChild7Args)
	orchReg7 := scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        parentOrchRef,
		Family: scope.OriginalFamily{
			Kind:                   "agent_native",
			ParentThreadID:         parentOrchThread,
			ChildThreadID:          orchChild7,
			NodeID:                 callName,
			GraphStep:              7,
			Ordinal:                1,
			OriginalInvocationID:   "inv-orch-d7",
			OriginalCallID:         orchChild7Call,
			OriginalBatchSHA256:    orchChild7BatchDigest,
			OriginalLineageWireB64: orchChild7Lineage,
			InputSHA256:            orchChild7Args,
			CatalogSHA256:          scope.Digest([]byte("cat-orch-d7")),
			AdmittedThreads:        []string{orchChild7, orchChild7 + "/sub"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(41), VersionID: nv(42), FrozenDefinitionSHA256: agentChildFull},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: orchChild7, FrozenDefinitionSHA256: agentChildFull},
			{MemberPath: "sub", ThreadID: orchChild7 + "/sub", FrozenDefinitionSHA256: agentChildFull},
		},
	}
	if _, err := orchRepo6.RegisterSavedChild(t.Context(), claim, orchReg7); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("depth-7 agent_native under depth-5 orchestrator_launch got %v, want ErrDenied", err)
	}
}

type launchAwareScopeStore struct {
	*mockScopeStore
	launches map[string]delegatedLaunchReceipt
}

func (l *launchAwareScopeStore) WithinTx(ctx context.Context, opts pgx.TxOptions, fn func(sqlExecutor) error) error {
	return l.mockScopeStore.WithinTx(ctx, opts, func(sqlExecutor) error {
		return fn(l)
	})
}

func (l *launchAwareScopeStore) QueryRow(ctx context.Context, query string, args ...any) sqlRow {
	if strings.Contains(query, "FROM elitea_runtime.execution_delegated_launches") {
		launchID, _ := args[2].(string)
		r, ok := l.launches[launchID]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		var parentPtr *string
		if r.ParentLaunchID != "" {
			p := r.ParentLaunchID
			parentPtr = &p
		}
		return valuesRow{values: []any{
			r.ExecutionID, int64(r.Generation), r.LaunchID, r.DigestSHA256, parentPtr,
			r.ResourceProjectID, r.ProjectionProjectID, r.ActorID, r.RootInputSHA256,
			r.ApplicationID, r.VersionID, r.Kind, int16(r.Depth), append([]objectids.ApplicationID{}, r.AncestorIDs...), r.DefinitionSHA256,
			r.GrantDigest, append([]string{}, r.AllowedPurposes...), r.BudgetEpoch, r.CallID, r.BatchEventID,
			int32(r.Ordinal), r.ArgumentsSHA256, r.State, r.AdmittedClaimID, r.AdmittedLeaseEpoch,
		}}
	}
	return l.mockScopeStore.QueryRow(ctx, query, args...)
}

type hookCatalogSource struct {
	fn func() (storage.CapturedSavedChildCatalog, error)
}

func (h hookCatalogSource) CaptureSavedChildCatalog(context.Context, storage.ContentClaim, storage.HTTPActionInput, scope.OwningDefinition, scope.Registration) (storage.CapturedSavedChildCatalog, error) {
	return h.fn()
}

func TestRegisterSavedChildDirectFanoutCodeDepthAndLockOrder(t *testing.T) {
	const directYAML = `entry_point: each
state:
  items: list
  out: str
nodes:
  - id: each
    type: map
    worker: run_code
    source: items
    item: entity
    index: item_index
    outputs: [out]
    max_items: 4
  - id: run_code
    type: code
    language: python
    code: '1'
    input: [entity, item_index]
    output: [out]
  - id: gather
    type: parallel
    branches: [{id: left, node: par_code}]
  - id: par_code
    type: code
    language: python
    code: '2'
    input: []
    output: [out]
`
	raw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": directYAML})
	if err != nil {
		t.Fatal(err)
	}
	full := scope.FrozenDefinitionDigest(pn(7), na(11), nv(12), raw)
	srcWire, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(11), nv(12), raw)
	if err != nil {
		t.Fatal(err)
	}
	srcRef := srcWire.Reference()
	appJSON, _ := json.Marshal(map[string]any{
		"id":                na(11),
		"version_id":        nv(12),
		"source_definition": srcRef,
		"version_details":   map[string]any{"instructions": directYAML},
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

	makeParentWire := func(kind, childThread string, paths []string, lastAllowed []string) scope.Wire {
		members := make([]scope.Member, 0, len(paths))
		admitted := make([]string, 0, len(paths))
		for i, p := range paths {
			th := childThread
			if p != "" {
				th += "/" + p
			}
			admitted = append(admitted, th)
			var allowed []string
			if i == len(paths)-1 {
				allowed = lastAllowed
			} else {
				parts := strings.Split(paths[i+1], "/")
				allowed = []string{parts[len(parts)-1]}
			}
			members = append(members, scope.Member{
				MemberPath:             p,
				ThreadID:               th,
				ApplicationID:          na(11),
				VersionID:              nv(12),
				FrozenDefinitionSHA256: full,
				YAMLSHA256:             scope.Digest([]byte(directYAML)),
				AllowedNodeIDs:         allowed,
				SourceReference:        &srcRef,
			})
		}
		fam := scope.OriginalFamily{
			Kind:            kind,
			ParentThreadID:  rootThread,
			ChildThreadID:   childThread,
			NodeID:          "entry",
			GraphStep:       uint64(len(paths)),
			Ordinal:         1,
			InputSHA256:     scope.Digest([]byte("args-" + childThread)),
			CatalogSHA256:   scope.Digest([]byte("cat-" + childThread)),
			AdmittedThreads: admitted,
		}
		if kind == "agent_graph" {
			fam.OriginalInvocationID = "inv-" + childThread
			fam.OriginalCallID = "call-" + childThread
			fam.OriginalBatchSHA256 = scope.Digest([]byte("batch-" + childThread))
			fam.OriginalLineageWireB64 = base64.StdEncoding.EncodeToString([]byte(`{"schema":"elitea.pipeline.tool-call.v1","original_batch_event_id":"batch-` + childThread + `","original_ordinal":1,"parent_call_id":"call-` + childThread + `","tool_name":"entry","arguments_digest":"` + scope.Digest([]byte("args-"+childThread)) + `"}`))
		} else {
			fam.NodeID = "each"
			fam.OwnedNodeID = "n1"
			fam.Ordinal = 0
			fam.ConfigSHA256 = scope.Digest([]byte("cfg"))
			fam.WorkerSHA256 = scope.Digest([]byte("w"))
			fam.SourceSHA256 = scope.Digest([]byte("s"))
		}
		w := scope.Wire{
			SchemaVersion:       scope.Schema,
			Revision:            1,
			ExecutionID:         execID,
			Generation:          1,
			TenantID:            "tenant-a",
			ResourceProjectID:   pn(7),
			ProjectionProjectID: pn(7),
			ActorID:             objectids.UserIDFromTestNumber(9),
			RootInputSHA256:     scope.Digest(payload),
			Family:              fam,
			Selected:            scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: full},
			Members:             members,
			RequestedPurposes:   []scope.Purpose{scope.CodeRecovery},
			Purposes:            []scope.Purpose{scope.CodeRecovery},
		}
		w.Canonicalize()
		return w
	}

	parentMap5 := makeParentWire("map_item", "m1:chain", []string{"", "n1", "n1/n2", "n1/n2/n3", "n1/n2/n3/n4", "n1/n2/n3/n4/n5"}, []string{"each", "gather"})
	parentGraph4 := makeParentWire("agent_graph", "p1:chain4", []string{"", "n1", "n1/n2", "n1/n2/n3", "n1/n2/n3/n4"}, []string{"each", "gather"})
	// Root agent_graph with 5 segments already consumes effective depth 6
	// (hop 1 + 5 member path tiers), so a direct fan-out child hits depth 7.
	parentGraph5 := makeParentWire("agent_graph", "p1:chain5", []string{"", "n1", "n1/n2", "n1/n2/n3", "n1/n2/n3/n4", "n1/n2/n3/n4/n5"}, []string{"each", "gather"})
	pm5Ref := parentMap5.Reference()
	pg4Ref := parentGraph4.Reference()
	pg5Ref := parentGraph5.Reference()

	store := &mockScopeStore{
		claimOK:    true,
		jobRunning: true,
		claimInput: input,
		rootSource: srcWire,
		rootRaw:    raw,
		scopesByID: map[string][]byte{
			parentMap5.ScopeID:   parentMap5.CanonicalBytes(),
			parentGraph4.ScopeID: parentGraph4.CanonicalBytes(),
			parentGraph5.ScopeID: parentGraph5.CanonicalBytes(),
		},
		defsByKey: map[string][]byte{
			parentMap5.ScopeID:   raw,
			parentGraph4.ScopeID: raw,
			parentGraph5.ScopeID: raw,
			full:                 raw,
		},
	}

	makeDirectReg := func(parentRef *scope.Reference, parentThread, kind, childThread, fanNode, codeNode string) scope.Registration {
		fam := scope.OriginalFamily{
			Kind:            kind,
			ParentThreadID:  parentThread,
			ChildThreadID:   childThread,
			NodeID:          fanNode,
			OwnedNodeID:     codeNode,
			GraphStep:       3,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			CatalogSHA256:   scope.Digest([]byte("cat")),
			AdmittedThreads: []string{childThread},
		}
		if kind == "map_item" {
			fam.WorkerSHA256 = scope.Digest([]byte("w"))
			fam.SourceSHA256 = scope.Digest([]byte("s"))
		} else {
			fam.BranchesSHA256 = scope.Digest([]byte("b"))
		}
		return scope.Registration{
			SchemaVersion: scope.Schema,
			Parent:        parentRef,
			Family:        fam,
			Selected:      scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: full},
			Purposes:      []scope.Purpose{scope.CodeRecovery},
			Members:       []scope.RequestedMember{{MemberPath: "", ThreadID: childThread, FrozenDefinitionSHA256: full}},
		}
	}

	var advisoryDuringCapture int
	captureCalled := 0
	for _, tc := range []struct {
		name         string
		parentRef    *scope.Reference
		parentThread string
		kind         string
		childThread  string
		fanNode      string
		codeNode     string
		wantErr      error
	}{
		{"root map_item 5+1+0 direct map code admitted", &pm5Ref, "m1:chain/n1/n2/n3/n4/n5", "map_item", "m1:d6-m", "each", "run_code", nil},
		{"root map_item 5+1+0 direct parallel code admitted", &pm5Ref, "m1:chain/n1/n2/n3/n4/n5", "parallel_branch", "p1:d6-m", "gather", "par_code", nil},
		{"root agent_graph 1+4+1+0 direct map code admitted", &pg4Ref, "p1:chain4/n1/n2/n3/n4", "map_item", "m1:d6-g", "each", "run_code", nil},
		{"root agent_graph 1+4+1+0 direct parallel code admitted", &pg4Ref, "p1:chain4/n1/n2/n3/n4", "parallel_branch", "p1:d6-g", "gather", "par_code", nil},
		{"root agent_graph 1+5+1+0 direct map code refused", &pg5Ref, "p1:chain5/n1/n2/n3/n4/n5", "map_item", "m1:d7", "each", "run_code", scope.ErrDenied},
		{"root agent_graph 1+5+1+0 direct parallel code refused", &pg5Ref, "p1:chain5/n1/n2/n3/n4/n5", "parallel_branch", "p1:d7", "gather", "par_code", scope.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store.advisoryLockCount = 0
			captureCalled = 0
			repo := &ExecutionChildScopesRepository{
				store: store,
				catalog: hookCatalogSource{fn: func() (storage.CapturedSavedChildCatalog, error) {
					captureCalled++
					advisoryDuringCapture = store.advisoryLockCount
					return storage.CapturedSavedChildCatalog{
						Members: []scope.Member{{
							MemberPath:             "",
							ThreadID:               tc.childThread,
							ApplicationID:          na(11),
							VersionID:              nv(12),
							FrozenDefinitionSHA256: full,
							YAMLSHA256:             scope.Digest([]byte(directYAML)),
							AllowedNodeIDs:         []string{tc.codeNode},
						}},
						Definitions: map[string][]byte{full: raw},
					}, nil
				}},
				purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
			}
			_, err := repo.RegisterSavedChild(t.Context(), claim, makeDirectReg(tc.parentRef, tc.parentThread, tc.kind, tc.childThread, tc.fanNode, tc.codeNode))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if captureCalled != 1 || advisoryDuringCapture != 0 || store.advisoryLockCount != 1 {
				t.Fatalf("capture=%d advisoryDuringCapture=%d advisoryTotal=%d, want 1/0/1", captureCalled, advisoryDuringCapture, store.advisoryLockCount)
			}
		})
	}

	// Root (parent == nil) agent_graph and agent_native with 6-segment MemberPath
	// consume effective depth 1 + 6 = 7 and must be refused with scope.ErrDenied.
	toolEntry := func(alias string, appID, verID uint64) map[string]any {
		return map[string]any{
			"toolkit_name": alias,
			"type":         "application",
			"settings":     map[string]any{"application_id": na(appID), "application_version_id": nv(verID)},
		}
	}
	freezeJSON := func(appID, verID uint64, value map[string]any) ([]byte, string, scope.SourceWire) {
		rawDef, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		defFull := scope.FrozenDefinitionDigest(pn(7), na(appID), nv(verID), rawDef)
		sw, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(appID), nv(verID), rawDef)
		if err != nil {
			t.Fatal(err)
		}
		return rawDef, defFull, sw
	}
	root6Members := []scope.RequestedMember{
		{MemberPath: "", ThreadID: rootThread + "/entry", FrozenDefinitionSHA256: full},
		{MemberPath: "n1", ThreadID: rootThread + "/entry/n1", FrozenDefinitionSHA256: full},
		{MemberPath: "n1/n2", ThreadID: rootThread + "/entry/n1/n2", FrozenDefinitionSHA256: full},
		{MemberPath: "n1/n2/n3", ThreadID: rootThread + "/entry/n1/n2/n3", FrozenDefinitionSHA256: full},
		{MemberPath: "n1/n2/n3/n4", ThreadID: rootThread + "/entry/n1/n2/n3/n4", FrozenDefinitionSHA256: full},
		{MemberPath: "n1/n2/n3/n4/n5", ThreadID: rootThread + "/entry/n1/n2/n3/n4/n5", FrozenDefinitionSHA256: full},
		{MemberPath: "n1/n2/n3/n4/n5/n6", ThreadID: rootThread + "/entry/n1/n2/n3/n4/n5/n6", FrozenDefinitionSHA256: full},
	}
	root6Admitted := make([]string, 0, len(root6Members))
	for _, m := range root6Members {
		root6Admitted = append(root6Admitted, m.ThreadID)
	}
	rootCallName := storage.SavedApplicationCallName(na(11), nv(12))
	rootArgsDigest := scope.Digest([]byte("root-6-args"))
	rootLineageRaw, _ := json.Marshal(struct {
		Schema    string `json:"schema"`
		Batch     string `json:"original_batch_event_id"`
		Ordinal   uint32 `json:"original_ordinal"`
		Call      string `json:"parent_call_id"`
		Tool      string `json:"tool_name"`
		Arguments string `json:"arguments_digest"`
	}{"elitea.pipeline.tool-call.v1", "root-6-batch", 1, "root-6-call", rootCallName, rootArgsDigest})
	root6Raw, root6Full, root6Src := freezeJSON(11, 12, map[string]any{
		"agent_type":   "pipeline",
		"instructions": directYAML,
		"tools":        []map[string]any{toolEntry("entry_tool", 11, 12)},
	})
	root6SrcRef := root6Src.Reference()
	root6AppJSON, _ := json.Marshal(map[string]any{
		"id":                na(11),
		"version_id":        nv(12),
		"source_definition": root6SrcRef,
		"version_details":   map[string]any{"instructions": directYAML},
	})
	root6Payload, _ := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:    proto.String("root-thread"),
		Application: root6AppJSON,
	})
	root6Input := input
	root6Input.Payload = root6Payload
	root6Store := &mockScopeStore{
		claimOK:     true,
		jobRunning:  true,
		claimInput:  root6Input,
		rootSource:  root6Src,
		rootRaw:     root6Raw,
		scopesByID:  map[string][]byte{},
		defsByKey:   map[string][]byte{root6Full: root6Raw},
		sourcesByID: map[string][]byte{root6SrcRef.SourceID: root6Src.CanonicalBytes()},
	}
	for _, tc := range []struct {
		kind   string
		nodeID string
		child  string
	}{
		{"agent_graph", "entry", rootThread + "/entry"},
		{"agent_native", rootCallName, rootThread + "/static-v1:" + scope.Digest(append(append([]byte("elitea.pipeline.static-tool-thread.v1\x00"), []byte(rootThread)...), rootLineageRaw...))},
	} {
		t.Run("root "+tc.kind+" 6-segment MemberPath refused", func(t *testing.T) {
			members := make([]scope.RequestedMember, len(root6Members))
			admitted := make([]string, len(root6Members))
			for i, m := range root6Members {
				suffix := ""
				if m.MemberPath != "" {
					suffix = "/" + m.MemberPath
				}
				members[i] = scope.RequestedMember{MemberPath: m.MemberPath, ThreadID: tc.child + suffix, FrozenDefinitionSHA256: root6Full}
				admitted[i] = tc.child + suffix
			}
			// Use a non-empty instructions edge matching tc.kind.
			if tc.kind == "agent_graph" {
				graphYAML := "entry_point: entry\nnodes:\n  - id: entry\n    type: agent\n    tool: entry_tool\n    transition: END\n"
				gRaw, gFull, gSrc := freezeJSON(11, 12, map[string]any{
					"agent_type":   "pipeline",
					"instructions": graphYAML,
					"tools":        []map[string]any{toolEntry("entry_tool", 11, 12)},
				})
				gRef := gSrc.Reference()
				gAppJSON, _ := json.Marshal(map[string]any{"id": na(11), "version_id": nv(12), "source_definition": gRef, "version_details": map[string]any{"instructions": graphYAML}})
				gPayload, _ := proto.Marshal(&runtimev1.AgentExecutionInputV1{ThreadId: proto.String("root-thread"), Application: gAppJSON})
				root6Store.claimInput.Payload = gPayload
				root6Store.rootSource = gSrc
				root6Store.rootRaw = gRaw
				root6Store.defsByKey[gFull] = gRaw
				root6Store.sourcesByID[gRef.SourceID] = gSrc.CanonicalBytes()
				for i := range members {
					members[i].FrozenDefinitionSHA256 = gFull
				}
				reg := scope.Registration{
					SchemaVersion: scope.Schema,
					Family: scope.OriginalFamily{
						Kind:                   tc.kind,
						ParentThreadID:         rootThread,
						ChildThreadID:          tc.child,
						NodeID:                 tc.nodeID,
						GraphStep:              1,
						Ordinal:                1,
						OriginalInvocationID:   "inv-r6",
						OriginalCallID:         "root-6-call",
						OriginalBatchSHA256:    scope.Digest([]byte("root-6-batch")),
						OriginalLineageWireB64: base64.StdEncoding.EncodeToString(rootLineageRaw),
						InputSHA256:            rootArgsDigest,
						CatalogSHA256:          scope.Digest([]byte("cat-r6")),
						AdmittedThreads:        admitted,
					},
					Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: gFull},
					Purposes: []scope.Purpose{scope.CodeRecovery},
					Members:  members,
				}
				repo := &ExecutionChildScopesRepository{
					store: root6Store,
					catalog: hookCatalogSource{fn: func() (storage.CapturedSavedChildCatalog, error) {
						t.Fatal("depth check failed to refuse before Phase 2")
						return storage.CapturedSavedChildCatalog{}, nil
					}},
					purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
				}
				if _, err := repo.RegisterSavedChild(t.Context(), claim, reg); !errors.Is(err, scope.ErrDenied) {
					t.Fatalf("got %v, want ErrDenied", err)
				}
				return
			}
			root6Store.claimInput.Payload = root6Payload
			root6Store.rootSource = root6Src
			root6Store.rootRaw = root6Raw
			reg := scope.Registration{
				SchemaVersion: scope.Schema,
				Family: scope.OriginalFamily{
					Kind:                   tc.kind,
					ParentThreadID:         rootThread,
					ChildThreadID:          tc.child,
					NodeID:                 tc.nodeID,
					GraphStep:              1,
					Ordinal:                1,
					OriginalInvocationID:   "inv-r6",
					OriginalCallID:         "root-6-call",
					OriginalBatchSHA256:    scope.Digest([]byte("root-6-batch")),
					OriginalLineageWireB64: base64.StdEncoding.EncodeToString(rootLineageRaw),
					InputSHA256:            rootArgsDigest,
					CatalogSHA256:          scope.Digest([]byte("cat-r6")),
					AdmittedThreads:        admitted,
				},
				Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: root6Full},
				Purposes: []scope.Purpose{scope.CodeRecovery},
				Members:  members,
			}
			repo := &ExecutionChildScopesRepository{
				store: root6Store,
				catalog: hookCatalogSource{fn: func() (storage.CapturedSavedChildCatalog, error) {
					t.Fatal("depth check failed to refuse before Phase 2")
					return storage.CapturedSavedChildCatalog{}, nil
				}},
				purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
			}
			if _, err := repo.RegisterSavedChild(t.Context(), claim, reg); !errors.Is(err, scope.ErrDenied) {
				t.Fatalf("got %v, want ErrDenied", err)
			}
		})
	}
	_ = root6Admitted
}

func TestRegisterSavedChildPhase2MutationsFailClosed(t *testing.T) {
	const directYAML = `entry_point: each
state:
  items: list
  out: str
nodes:
  - id: each
    type: map
    worker: run_code
    source: items
    item: entity
    index: item_index
    outputs: [out]
    max_items: 4
  - id: run_code
    type: code
    language: python
    code: '1'
    input: [entity, item_index]
    output: [out]
`
	raw, err := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": directYAML})
	if err != nil {
		t.Fatal(err)
	}
	full := scope.FrozenDefinitionDigest(pn(7), na(11), nv(12), raw)
	srcWire, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(11), nv(12), raw)
	if err != nil {
		t.Fatal(err)
	}
	srcRef := srcWire.Reference()
	appJSON, _ := json.Marshal(map[string]any{
		"id":                na(11),
		"version_id":        nv(12),
		"source_definition": srcRef,
		"version_details":   map[string]any{"instructions": directYAML},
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
	parent := scope.Wire{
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
			Kind:            "map_item",
			ParentThreadID:  rootThread,
			ChildThreadID:   "m1:parent",
			NodeID:          "each",
			OwnedNodeID:     "n1",
			GraphStep:       1,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			WorkerSHA256:    scope.Digest([]byte("w")),
			SourceSHA256:    scope.Digest([]byte("s")),
			CatalogSHA256:   scope.Digest([]byte("c")),
			AdmittedThreads: []string{"m1:parent"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: full},
		Members: []scope.Member{{
			MemberPath:             "",
			ThreadID:               "m1:parent",
			ApplicationID:          na(11),
			VersionID:              nv(12),
			FrozenDefinitionSHA256: full,
			YAMLSHA256:             scope.Digest([]byte(directYAML)),
			AllowedNodeIDs:         []string{"each"},
			SourceReference:        &srcRef,
		}},
		RequestedPurposes: []scope.Purpose{scope.CodeRecovery},
		Purposes:          []scope.Purpose{scope.CodeRecovery},
	}
	parent.Canonicalize()
	parentRef := parent.Reference()
	reg := scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &parentRef,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  "m1:parent",
			ChildThreadID:   "m1:child",
			NodeID:          "each",
			OwnedNodeID:     "run_code",
			GraphStep:       2,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			WorkerSHA256:    scope.Digest([]byte("w")),
			SourceSHA256:    scope.Digest([]byte("s")),
			CatalogSHA256:   scope.Digest([]byte("cat")),
			AdmittedThreads: []string{"m1:child"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(11), VersionID: nv(12), FrozenDefinitionSHA256: full},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members:  []scope.RequestedMember{{MemberPath: "", ThreadID: "m1:child", FrozenDefinitionSHA256: full}},
	}
	target := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         execID,
		Generation:          1,
		TenantID:            "tenant-a",
		ResourceProjectID:   pn(7),
		ProjectionProjectID: pn(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     scope.Digest(payload),
		Parent:              &parentRef,
		Family:              reg.Family,
		Selected:            reg.Selected,
		RequestedPurposes:   reg.Purposes,
		Purposes:            reg.Purposes,
	}
	targetScopeID := target.OccurrenceID()
	conflict := target
	conflict.ScopeID = targetScopeID
	conflict.Family.InputSHA256 = scope.Digest([]byte("conflicting-input"))
	conflict.Members = []scope.Member{{
		MemberPath:             "",
		ThreadID:               "m1:child",
		ApplicationID:          na(11),
		VersionID:              nv(12),
		FrozenDefinitionSHA256: full,
		YAMLSHA256:             scope.Digest([]byte(directYAML)),
		AllowedNodeIDs:         []string{"run_code"},
		SourceReference:        &srcRef,
	}}
	conflict.Canonicalize()
	conflictBytes := conflict.CanonicalBytes()

	for _, tc := range []struct {
		name   string
		mutate func(*mockScopeStore)
	}{
		{"claim expired or taken over", func(s *mockScopeStore) { s.claimOK = false }},
		{"job suspended", func(s *mockScopeStore) { s.jobRunning = false }},
		{"parent scope revoked", func(s *mockScopeStore) { delete(s.scopesByID, parent.ScopeID) }},
		{"scope count cap exhausted", func(s *mockScopeStore) { s.scopeCount = maxSavedChildScopesPerExecution }},
		{"conflicting concurrent registration", func(s *mockScopeStore) { s.scopesByID[targetScopeID] = conflictBytes }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &mockScopeStore{
				claimOK:    true,
				jobRunning: true,
				claimInput: input,
				rootSource: srcWire,
				rootRaw:    raw,
				scopesByID: map[string][]byte{parent.ScopeID: parent.CanonicalBytes()},
				defsByKey:  map[string][]byte{parent.ScopeID: raw, full: raw},
			}
			repo := &ExecutionChildScopesRepository{
				store: store,
				catalog: hookCatalogSource{fn: func() (storage.CapturedSavedChildCatalog, error) {
					tc.mutate(store)
					return storage.CapturedSavedChildCatalog{
						Members: []scope.Member{{
							MemberPath:             "",
							ThreadID:               "m1:child",
							ApplicationID:          na(11),
							VersionID:              nv(12),
							FrozenDefinitionSHA256: full,
							YAMLSHA256:             scope.Digest([]byte(directYAML)),
							AllowedNodeIDs:         []string{"run_code"},
						}},
						Definitions: map[string][]byte{full: raw},
					}, nil
				}},
				purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
			}
			if _, err := repo.RegisterSavedChild(t.Context(), claim, reg); !errors.Is(err, scope.ErrDenied) {
				t.Fatalf("got %v, want ErrDenied", err)
			}
			if store.insertedRow != nil {
				t.Fatal("Phase 3 inserted a scope row after mid-flight mutation")
			}
		})
	}
}

func TestVerifyCapturedSavedToolFamilyAllowsRootOrdinaryAgentDurablePT1Thread(t *testing.T) {
	toolApp := na(42)
	toolVer := nv(43)
	callName := storage.SavedApplicationCallName(toolApp, toolVer)
	parentRaw, _ := json.Marshal(map[string]any{
		"agent_type":   "agent",
		"instructions": "Root ordinary agent.",
		"tools": []map[string]any{{
			"type": "application",
			"settings": map[string]any{
				"application_id":         toolApp.String(),
				"application_version_id": toolVer.String(),
			},
		}},
	})
	root := scope.OwningDefinition{
		ThreadID:             "e1:root-ordinary",
		ResourceProjectID:    pn(7),
		PreRedemptionVersion: parentRaw,
	}
	argsDigest := scope.Digest([]byte(`{"query":"items"}`))
	lineageRaw, err := json.Marshal(struct {
		Schema    string `json:"schema"`
		Batch     string `json:"original_batch_event_id"`
		Ordinal   uint32 `json:"original_ordinal"`
		Call      string `json:"parent_call_id"`
		Tool      string `json:"tool_name"`
		Arguments string `json:"arguments_digest"`
	}{
		Schema:    "elitea.pipeline.tool-call.v1",
		Batch:     "batch-root",
		Ordinal:   1,
		Call:      "call-root-1",
		Tool:      callName,
		Arguments: argsDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	durableThread := durableToolPipelineThread(root.ThreadID, "batch-root", 1, "call-root-1", callName, argsDigest)
	family := scope.OriginalFamily{
		Kind:                   "agent_native",
		ParentThreadID:         root.ThreadID,
		ChildThreadID:          durableThread,
		NodeID:                 callName,
		Ordinal:                1,
		OriginalCallID:         "call-root-1",
		OriginalBatchSHA256:    scope.Digest([]byte("batch-root")),
		OriginalLineageWireB64: base64.StdEncoding.EncodeToString(lineageRaw),
		InputSHA256:            argsDigest,
	}
	if err := verifyCapturedSavedToolFamily(root, root, family); err != nil {
		t.Fatalf("root ordinary agent /pt1: thread refused: %v", err)
	}

	// Wrong ordinal, mismatched call name, and altered thread remain refused.
	badOrdinal := family
	badOrdinal.Ordinal = 2
	if err := verifyCapturedSavedToolFamily(root, root, badOrdinal); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("wrong ordinal admitted: %v", err)
	}
	badThread := family
	badThread.ChildThreadID = durableToolPipelineThread(root.ThreadID, "batch-root", 1, "other-call", callName, argsDigest)
	if err := verifyCapturedSavedToolFamily(root, root, badThread); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("mismatched /pt1: thread admitted: %v", err)
	}
	badNode := family
	badNode.NodeID = "other_tool"
	if err := verifyCapturedSavedToolFamily(root, root, badNode); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("mismatched call name admitted: %v", err)
	}
}

func TestRegisterSavedChildRefusesRootPipelineAgentNativeScope(t *testing.T) {
	toolApp := na(42)
	toolVer := nv(43)
	callName := storage.SavedApplicationCallName(toolApp, toolVer)
	pipelineRootRaw, _ := json.Marshal(map[string]any{
		"agent_type":   "pipeline",
		"instructions": "entry_point: a\nnodes:\n  - id: a\n    type: code\n    language: python\n    code: '1'\n",
		"tools": []map[string]any{{
			"type": "application",
			"settings": map[string]any{
				"application_id":         toolApp.String(),
				"application_version_id": toolVer.String(),
			},
		}},
	})
	srcWire, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(9), na(1), nv(2), pipelineRootRaw)
	if err != nil {
		t.Fatal(err)
	}
	srcRef := srcWire.Reference()
	appJSON, _ := json.Marshal(map[string]any{
		"id":                na(1),
		"version_id":        nv(2),
		"source_definition": srcRef,
		"version_details":   json.RawMessage(pipelineRootRaw),
	})
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:    proto.String("root-pipeline"),
		Application: appJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	execID := "0123456789abcdef0123456789abcdef"
	rootThread := app.RootGraphThread("tenant-a", pn(7), pn(7), "root-pipeline")
	argsDigest := scope.Digest([]byte(`{"query":"items"}`))
	lineageRaw, err := json.Marshal(struct {
		Schema    string `json:"schema"`
		Batch     string `json:"original_batch_event_id"`
		Ordinal   uint32 `json:"original_ordinal"`
		Call      string `json:"parent_call_id"`
		Tool      string `json:"tool_name"`
		Arguments string `json:"arguments_digest"`
	}{
		Schema:    "elitea.pipeline.tool-call.v1",
		Batch:     "batch-root",
		Ordinal:   1,
		Call:      "call-root-1",
		Tool:      callName,
		Arguments: argsDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	staticHash := scope.Digest(append(append([]byte("elitea.pipeline.static-tool-thread.v1\x00"), []byte(rootThread)...), lineageRaw...))
	threads := []struct {
		name  string
		child string
	}{
		{"durable pt1", durableToolPipelineThread(rootThread, "batch-root", 1, "call-root-1", callName, argsDigest)},
		{"static v1", rootThread + "/static-v1:" + staticHash},
	}
	full := scope.FrozenDefinitionDigest(pn(7), toolApp, toolVer, pipelineRootRaw)
	claim := storage.ContentClaim{
		ExecutionID: execID,
		Generation:  1,
		ClaimID:     "claim-1",
		FenceToken:  bytes.Repeat([]byte{0x11}, 32),
	}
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
	for _, tc := range threads {
		t.Run(tc.name, func(t *testing.T) {
			store := &mockScopeStore{
				claimOK:    true,
				jobRunning: true,
				claimInput: input,
				rootSource: srcWire,
				rootRaw:    pipelineRootRaw,
				scopesByID: map[string][]byte{},
				defsByKey:  map[string][]byte{full: pipelineRootRaw},
			}
			repo := &ExecutionChildScopesRepository{
				store: store,
				catalog: hookCatalogSource{fn: func() (storage.CapturedSavedChildCatalog, error) {
					return storage.CapturedSavedChildCatalog{}, errors.New("catalog must not be called")
				}},
				purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
			}
			reg := scope.Registration{
				SchemaVersion: scope.Schema,
				Family: scope.OriginalFamily{
					Kind:                   "agent_native",
					ParentThreadID:         rootThread,
					ChildThreadID:          tc.child,
					NodeID:                 callName,
					Ordinal:                1,
					OriginalInvocationID:   "inv-1",
					OriginalCallID:         "call-root-1",
					OriginalBatchSHA256:    scope.Digest([]byte("batch-root")),
					OriginalLineageWireB64: base64.StdEncoding.EncodeToString(lineageRaw),
					InputSHA256:            argsDigest,
					CatalogSHA256:          scope.Digest([]byte("catalog")),
					AdmittedThreads:        []string{tc.child},
				},
				Selected: scope.SavedSelector{ApplicationID: toolApp, VersionID: toolVer, FrozenDefinitionSHA256: full},
				Purposes: []scope.Purpose{scope.CodeRecovery},
				Members:  []scope.RequestedMember{{MemberPath: "", ThreadID: tc.child, FrozenDefinitionSHA256: full}},
			}
			if _, err := repo.RegisterSavedChild(t.Context(), claim, reg); !errors.Is(err, scope.ErrDenied) {
				t.Fatalf("pipeline root agent_native %s admitted: got %v, want ErrDenied", tc.name, err)
			}
			if store.insertedRow != nil {
				t.Fatalf("pipeline root agent_native %s inserted a scope row", tc.name)
			}
		})
	}
}
