package executionchildscope

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func orchestratorLaunchWireFixture(t *testing.T) (Wire, []byte) {
	t.Helper()
	definition := []byte(`{"agent_type":"agent","instructions":"Answer concisely."}`)
	full := FrozenDefinitionDigest(proj(7), app(31), ver(41), definition)
	source, err := NewSourceWire(proj(7), objectids.UserIDFromTestNumber(9), app(31), ver(41), definition)
	if err != nil {
		t.Fatal(err)
	}
	sourceRef := source.Reference()
	launchID := Digest([]byte("launch-1"))
	launchDigest := Digest([]byte("launch-receipt-1"))
	childThread := OrchestratorLaunchChildThread("original/root", launchID, launchDigest)
	wire := Wire{
		SchemaVersion:       Schema,
		Revision:            1,
		ExecutionID:         "0123456789abcdef0123456789abcdef",
		Generation:          3,
		TenantID:            "tenant-a",
		ResourceProjectID:   proj(7),
		ProjectionProjectID: proj(8),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     Digest([]byte("original input")),
		Family: OriginalFamily{
			Kind:                 "orchestrator_launch",
			ParentThreadID:       "original/root",
			ChildThreadID:        childThread,
			NodeID:               "launch_capability",
			Ordinal:              1,
			OriginalInvocationID: "inv-orch-1",
			OriginalCallID:       "call-orch-1",
			OriginalBatchSHA256:  Digest([]byte("batch-orch-1")),
			InputSHA256:          Digest([]byte(`{"goal":"check"}`)),
			CatalogSHA256:        Digest([]byte("catalog-orch-1")),
			AdmittedThreads:      []string{childThread},
			DelegatedLaunch: &DelegatedLaunchRef{
				LaunchID:     launchID,
				DigestSHA256: launchDigest,
			},
		},
		Selected: SavedSelector{
			ApplicationID:          app(31),
			VersionID:              ver(41),
			FrozenDefinitionSHA256: full,
		},
		Members: []Member{{
			ThreadID:               childThread,
			ApplicationID:          app(31),
			VersionID:              ver(41),
			FrozenDefinitionSHA256: full,
			YAMLSHA256:             Digest([]byte("Answer concisely.")),
			AllowedNodeIDs:         []string{},
			SourceReference:        &sourceRef,
		}},
		RequestedPurposes: []Purpose{NestedHTTP},
		Purposes:          []Purpose{NestedHTTP},
	}
	wire.Canonicalize()
	return wire, definition
}

func TestOrchestratorLaunchWireRoundTripAndStrictValidation(t *testing.T) {
	wire, def := orchestratorLaunchWireFixture(t)
	raw := wire.CanonicalBytes()
	decoded, err := DecodeWire(raw)
	if err != nil {
		t.Fatalf("DecodeWire(orchestrator_launch): %v", err)
	}
	if decoded.Family.DelegatedLaunch == nil || decoded.Family.DelegatedLaunch.LaunchID != wire.Family.DelegatedLaunch.LaunchID {
		t.Fatalf("lost DelegatedLaunch binding: %+v", decoded.Family)
	}
	if _, err := decoded.OwningDefinition(raw, def, decoded.Family.ChildThreadID, nil); err != nil {
		t.Fatalf("OwningDefinition: %v", err)
	}

	// Distinct launch_id changes OccurrenceID.
	other := wire
	otherLaunch := *wire.Family.DelegatedLaunch
	otherLaunch.LaunchID = Digest([]byte("launch-2"))
	other.Family.DelegatedLaunch = &otherLaunch
	if other.OccurrenceID() == wire.OccurrenceID() {
		t.Fatal("distinct launch_id collided on OccurrenceID")
	}

	// L1: same launch_id with a different client-supplied OriginalInvocationID
	// (or Ordinal/CallID/Batch) collides on the exact same OccurrenceID/scope_id.
	retry := wire
	retry.Family.OriginalInvocationID = "inv-orch-retry-2"
	retry.Family.OriginalCallID = "call-retry-ignored"
	retry.Family.OriginalBatchSHA256 = Digest([]byte("batch-retry-ignored"))
	retry.Family.Ordinal = 9
	if retry.OccurrenceID() != wire.OccurrenceID() {
		t.Fatal("L1: retry with different OriginalInvocationID minted a distinct OccurrenceID")
	}

	// Unknown JSON field rejected.
	unknown := bytes.Replace(raw, []byte(`"revision":1`), []byte(`"revision":1,"extra":true`), 1)
	if _, err := DecodeWire(unknown); err == nil {
		t.Fatal("unknown field accepted on orchestrator_launch wire")
	}

	// Invalid orchestrator_launch mutations fail closed.
	badCases := map[string]func(*OriginalFamily){
		"missing delegated_launch":  func(f *OriginalFamily) { f.DelegatedLaunch = nil },
		"bad launch_id":             func(f *OriginalFamily) { f.DelegatedLaunch.LaunchID = "not-hex" },
		"bad digest_sha256":         func(f *OriginalFamily) { f.DelegatedLaunch.DigestSHA256 = strings.Repeat("Z", 64) },
		"nonzero lineage wire":      func(f *OriginalFamily) { f.OriginalLineageWireB64 = "YQ==" },
		"ordinal zero":              func(f *OriginalFamily) { f.Ordinal = 0 },
		"ordinal above 64":          func(f *OriginalFamily) { f.Ordinal = 65 },
		"owned_node_id forbidden":   func(f *OriginalFamily) { f.OwnedNodeID = "worker" },
		"config_sha256 forbidden":   func(f *OriginalFamily) { f.ConfigSHA256 = Digest([]byte("cfg")) },
		"worker_sha256 forbidden":   func(f *OriginalFamily) { f.WorkerSHA256 = Digest([]byte("w")) },
		"source_sha256 forbidden":   func(f *OriginalFamily) { f.SourceSHA256 = Digest([]byte("s")) },
		"branches_sha256 forbidden": func(f *OriginalFamily) { f.BranchesSHA256 = Digest([]byte("b")) },
		"child thread exceeds 1024": func(f *OriginalFamily) { f.ChildThreadID = strings.Repeat("a", 1025) },
	}
	for name, mutate := range badCases {
		t.Run(name, func(t *testing.T) {
			f := wire.Family
			refCopy := *wire.Family.DelegatedLaunch
			f.DelegatedLaunch = &refCopy
			mutate(&f)
			if err := f.Validate(); err == nil {
				t.Fatalf("invalid orchestrator_launch accepted for %s", name)
			}
		})
	}

	// Non-orchestrator_launch kinds must reject DelegatedLaunch.
	nativeWire, _ := ownerWireFixture(t)
	nativeRef := &DelegatedLaunchRef{LaunchID: Digest([]byte("l")), DigestSHA256: Digest([]byte("d"))}
	for _, kind := range []string{"agent_native", "agent_graph", "map_item", "parallel_branch"} {
		t.Run("reject_delegated_launch_on_"+kind, func(t *testing.T) {
			f := nativeWire.Family
			f.Kind = kind
			f.DelegatedLaunch = nativeRef
			if kind == "map_item" || kind == "parallel_branch" {
				f.OwnedNodeID = "w"
				f.ConfigSHA256 = Digest([]byte("cfg"))
				f.OriginalInvocationID = ""
				f.OriginalCallID = ""
				f.OriginalBatchSHA256 = ""
				f.OriginalLineageWireB64 = ""
				if kind == "map_item" {
					f.WorkerSHA256 = Digest([]byte("w"))
					f.SourceSHA256 = Digest([]byte("s"))
				} else {
					f.BranchesSHA256 = Digest([]byte("b"))
				}
			}
			if err := f.Validate(); err == nil {
				t.Fatalf("DelegatedLaunch accepted on kind %s", kind)
			}
		})
	}

	// Verify existing agent_native canonical wire has no delegated_launch key.
	if bytes.Contains(nativeWire.CanonicalBytes(), []byte("delegated_launch")) {
		t.Fatalf("agent_native wire unexpectedly contains delegated_launch: %s", nativeWire.CanonicalBytes())
	}
	// Verify JSON roundtrip preserves exact omission.
	var decodedNative Wire
	if err := json.Unmarshal(nativeWire.CanonicalBytes(), &decodedNative); err != nil || decodedNative.Family.DelegatedLaunch != nil {
		t.Fatalf("unexpected decoded agent_native: %+v err=%v", decodedNative.Family, err)
	}
}

func TestOrchestratorLaunchDurableThreadVectorAndDistinctness(t *testing.T) {
	argsSHA := Digest([]byte(`{"goal":"check"}`))
	const wantArgsSHA = "bfd7600c8e4fe3890e48e12816f065bfb57ce8aaac9228021d651842b6cad182"
	const wantThread = "original/root/orch-v1:e43d141368d6e4b79c272077ac857afca32d67dc5b9a869627156fb5d4c8659b"
	if argsSHA != wantArgsSHA {
		t.Fatalf("argsSHA = %s, want %s", argsSHA, wantArgsSHA)
	}
	if app(31).String() != "00000000-0000-0000-0000-000000000031" || ver(41).String() != "00000000-0000-0000-0000-000000000041" {
		t.Fatalf("unexpected test UUIDs: app=%s ver=%s", app(31), ver(41))
	}
	base := OrchestratorLaunchDurableThread("original/root", "batch-1", 1, "call-1", argsSHA, app(31), ver(41))
	if base != wantThread {
		t.Fatalf("durable thread = %s, want %s", base, wantThread)
	}
	// Same inputs always produce identical output.
	if again := OrchestratorLaunchDurableThread("original/root", "batch-1", 1, "call-1", argsSHA, app(31), ver(41)); again != base {
		t.Fatalf("durable thread not deterministic: %s != %s", again, base)
	}
	otherCases := map[string]string{
		"ordinal":         OrchestratorLaunchDurableThread("original/root", "batch-1", 2, "call-1", argsSHA, app(31), ver(41)),
		"applicationID":   OrchestratorLaunchDurableThread("original/root", "batch-1", 1, "call-1", argsSHA, app(32), ver(41)),
		"versionID":       OrchestratorLaunchDurableThread("original/root", "batch-1", 1, "call-1", argsSHA, app(31), ver(42)),
		"argumentsSHA256": OrchestratorLaunchDurableThread("original/root", "batch-1", 1, "call-1", Digest([]byte(`{"goal":"other"}`)), app(31), ver(41)),
	}
	for name, got := range otherCases {
		if got == base {
			t.Fatalf("distinct %s produced identical durable thread %s", name, got)
		}
	}
}
