package output

// The worker's security signal frame (ADR-0058 E3.1, #2369): the handler's
// shape rules, its acknowledgement, the dropped-signal raise and the
// reflection test that keeps SecuritySignalV1 free of free text.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// signalProject and signalAgent are the project and the agent of the seeded signal runs. They are
// version 4 GUIDs: the signal ledger refuses a project GUID of another version.
var (
	signalProject = objectids.V4FromTestNumber[objectids.ProjectID](7)
	signalAgent   = objectids.V4FromTestNumber[objectids.ApplicationID](42)
)

const testSignalExecution = "0123456789abcdef0123456789abcdef"

type signalStoreStub struct {
	mu      sync.Mutex
	got     []runtimesignal.WorkerSignal
	outcome runtimesignal.WorkerSignalOutcome
	err     error
}

func (s *signalStoreStub) StoreWorkerSignal(_ context.Context, signal runtimesignal.WorkerSignal) (runtimesignal.WorkerSignalOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, signal)
	return s.outcome, s.err
}

// deriveStore is a store that maps each frame the way WorkerSignals does,
// without a database: it records the ingest values.
type deriveStore struct {
	inputs []securitysignal.Input
}

func (d *deriveStore) StoreWorkerSignal(_ context.Context, s runtimesignal.WorkerSignal) (runtimesignal.WorkerSignalOutcome, error) {
	in, err := securitysignal.DeriveWorkerSignal(s, objectids.ProjectIDFromTestNumber(7), "")
	if err != nil {
		return runtimesignal.WorkerSignalOutcome{}, err
	}
	d.inputs = append(d.inputs, in)
	var out runtimesignal.WorkerSignalOutcome
	if dropped, ok := securitysignal.DeriveWorkerDroppedSignal(s, objectids.ProjectIDFromTestNumber(7), ""); ok {
		d.inputs = append(d.inputs, dropped)
		out.DroppedRaised = true
	}
	return out, nil
}

func testSignalServer(t *testing.T, store runtimesignal.WorkerSignalStore) (*Server, *validationIngestorStub, *failureIngestorStub) {
	t.Helper()
	validations, failures := &validationIngestorStub{}, &failureIngestorStub{}
	server, err := NewServer(ServerConfig{
		OutputSchemaRevision: "elitea.runtime.execution-output.v1",
		MaxFrameBytes:        64 * 1024, CreditFrames: 8, CreditBytes: 64 * 1024,
	}, &outputAuthorizerStub{}, validations, failures)
	if err != nil {
		t.Fatal(err)
	}
	if store != nil {
		server.WithSecuritySignals(store)
	}
	return server, validations, failures
}

func testSignalPayload() *runtimev1.SecuritySignalV1 {
	return &runtimev1.SecuritySignalV1{
		EventId:              uuid.NewString(),
		SignalType:           "egress.host_refused",
		Disposition:          "blocked",
		Confidence:           "high",
		Labels:               []string{"reason:host-not-allowed"},
		Host:                 "metadata.example",
		Port:                 443,
		ToolName:             "web_fetch",
		ToolkitType:          "browser",
		OccurredAtUnixMillis: time.Now().UnixMilli(),
	}
}

// testSignalFrame is a valid signal frame of sequence seq carrying payload
// (the digest is recomputed).
func testSignalFrame(t *testing.T, seq uint64, payload *runtimev1.SecuritySignalV1) *runtimev1.ExecutionOutputFrameV1 {
	t.Helper()
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(encoded)
	return &runtimev1.ExecutionOutputFrameV1{
		OutputSchemaRevision: "elitea.runtime.execution-output.v1",
		StreamId:             SecuritySignalStreamID(testSignalExecution, 1),
		Identity: &runtimev1.ExecutionIdentityV1{
			TenantId: "1", ResourceProjectId: signalProject.String(), ProjectionProjectId: signalProject.String(), CommandId: "cmd-1",
			ExecutionId: testSignalExecution, Generation: 1,
		},
		Fence: &runtimev1.ExecutionFenceV1{
			WorkloadSessionId: "session-1", ClaimAttempt: 2, LeaseEpoch: 3, ProducerId: "producer-1",
			FenceToken: bytes.Repeat([]byte{7}, 32),
		},
		EventId:              uuid.NewString(),
		Sequence:             seq,
		EventType:            runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_SECURITY_SIGNAL,
		OccurredAtUnixMillis: time.Now().UnixMilli(),
		PayloadDigest:        &runtimev1.DigestV1{Algorithm: runtimev1.DigestAlgorithmV1_DIGEST_ALGORITHM_V1_SHA256, Value: sum[:]},
		Payload:              &runtimev1.ExecutionOutputFrameV1_SecuritySignal{SecuritySignal: payload},
	}
}

// A signal frame is acknowledged with its own stream's sequence, never
// reaches the run-state ingestors, does not end the stream, and hands the
// store the lease the frame names plus the verified workload identity.
func TestASignalFrameIsAcknowledgedOnItsOwnStream(t *testing.T) {
	store := &signalStoreStub{}
	server, validations, failures := testSignalServer(t, store)
	first, second := testSignalFrame(t, 7, testSignalPayload()), testSignalFrame(t, 8, testSignalPayload())
	stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{first, second}}
	if err := server.Publish(stream); err != nil {
		t.Fatal(err)
	}
	if len(stream.acks) != 3 {
		t.Fatalf("%d acks, want the credit ack and one per signal frame: %v", len(stream.acks), stream.acks)
	}
	for i, want := range []uint64{7, 8} {
		ack := stream.acks[i+1]
		if ack.GetRejection() != nil || ack.GetCommittedContiguousSequence() != want || ack.GetStreamId() != SecuritySignalStreamID(testSignalExecution, 1) {
			t.Fatalf("ack %d = %v", i, ack)
		}
	}
	if len(validations.frames) != 0 || len(failures.frames) != 0 {
		t.Fatal("a signal frame reached the run-state ingest")
	}
	if len(store.got) != 2 {
		t.Fatalf("%d signals stored", len(store.got))
	}
	got := store.got[0]
	if got.ExecutionID != testSignalExecution || got.Generation != 1 || got.ClaimAttempt != 2 || got.LeaseEpoch != 3 ||
		got.WorkloadSessionID != "session-1" || got.ProducerID != "producer-1" || !bytes.Equal(got.FenceToken, bytes.Repeat([]byte{7}, 32)) ||
		got.WorkloadIdentity != "spiffe://elitea.test/workload/worker-1" || got.Type != "egress.host_refused" ||
		got.Host != "metadata.example" || got.Port != 443 {
		t.Fatalf("stored signal = %+v", got)
	}
}

// A refusal by ingest settles the frame: acknowledged, the stream goes on.
func TestARefusedSignalIsStillAcknowledged(t *testing.T) {
	store := &signalStoreStub{outcome: runtimesignal.WorkerSignalOutcome{Refused: true}}
	server, _, _ := testSignalServer(t, store)
	stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{
		testSignalFrame(t, 1, testSignalPayload()), testSignalFrame(t, 2, testSignalPayload()),
	}}
	if err := server.Publish(stream); err != nil {
		t.Fatal(err)
	}
	if len(stream.acks) != 3 || stream.acks[1].GetRejection() != nil || stream.acks[2].GetCommittedContiguousSequence() != 2 {
		t.Fatalf("acks = %v", stream.acks)
	}
}

// A lease that was never issued to this workload is refused with a bounded
// protocol error and the stream goes on (a signal never costs the run its
// output channel); a store failure is retryable and ends the stream, so the
// worker reconnects and resends.
func TestASignalFrameOfALeaseNeverIssuedIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		code      runtimev1.RuntimeErrorCodeV1
		retryable bool
	}{
		{"lease not issued", runtimesignal.ErrLeaseNotIssued, runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, false},
		{"deadline", context.DeadlineExceeded, runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _, _ := testSignalServer(t, &signalStoreStub{err: tc.err})
			stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{
				testSignalFrame(t, 1, testSignalPayload()), testSignalFrame(t, 2, testSignalPayload()),
			}}
			if err := server.Publish(stream); err != nil {
				t.Fatal(err)
			}
			wantAcks := 3
			if tc.retryable {
				wantAcks = 2
			}
			if len(stream.acks) != wantAcks {
				t.Fatalf("%d acks, want %d: %v", len(stream.acks), wantAcks, stream.acks)
			}
			r := stream.acks[1].GetRejection()
			if r == nil || r.GetCode() != tc.code || r.GetRetryable() != tc.retryable {
				t.Fatalf("rejection = %v", r)
			}
			if strings.Contains(r.GetSafeMessage(), "session-1") || strings.Contains(r.GetSafeMessage(), "producer-1") {
				t.Fatalf("the refusal names the fence: %q", r.GetSafeMessage())
			}
		})
	}
}

// Malformed signal frames never reach the store.
func TestAMalformedSignalFrameIsRefused(t *testing.T) {
	for name, mutate := range map[string]func(*runtimev1.ExecutionOutputFrameV1){
		"run stream id": func(f *runtimev1.ExecutionOutputFrameV1) { f.StreamId = testSignalExecution + ":1" },
		"terminal":      func(f *runtimev1.ExecutionOutputFrameV1) { f.Terminal = true },
		"settlement":    func(f *runtimev1.ExecutionOutputFrameV1) { f.SettlementProposal = &runtimev1.SettlementProposalV1{} },
		"no sequence":   func(f *runtimev1.ExecutionOutputFrameV1) { f.Sequence = 0 },
		"digest":        func(f *runtimev1.ExecutionOutputFrameV1) { f.PayloadDigest.Value = bytes.Repeat([]byte{0}, 32) },
		"run event type with a signal payload": func(f *runtimev1.ExecutionOutputFrameV1) {
			f.EventType = runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_NODE_EVENT
		},
		"signal event type without a payload": func(f *runtimev1.ExecutionOutputFrameV1) { f.Payload = nil },
		"short fence token":                   func(f *runtimev1.ExecutionOutputFrameV1) { f.Fence.FenceToken = []byte{1} },
		"no claim attempt":                    func(f *runtimev1.ExecutionOutputFrameV1) { f.Fence.ClaimAttempt = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			store := &signalStoreStub{}
			server, _, _ := testSignalServer(t, store)
			frame := testSignalFrame(t, 1, testSignalPayload())
			mutate(frame)
			stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{frame}}
			if err := server.Publish(stream); err != nil {
				t.Fatal(err)
			}
			if len(store.got) != 0 || len(stream.acks) != 2 || stream.acks[1].GetRejection().GetCode() != runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION {
				t.Fatalf("stored %d, acks %v", len(store.got), stream.acks)
			}
		})
	}
	for name, mutate := range map[string]func(*runtimev1.SecuritySignalV1){
		"event id":            func(p *runtimev1.SecuritySignalV1) { p.EventId = "not-a-uuid" },
		"type":                func(p *runtimev1.SecuritySignalV1) { p.SignalType = "Egress Host Refused" },
		"disposition":         func(p *runtimev1.SecuritySignalV1) { p.Disposition = "" },
		"label with a space":  func(p *runtimev1.SecuritySignalV1) { p.Labels = []string{"reason: free text"} },
		"seventeen labels":    func(p *runtimev1.SecuritySignalV1) { p.Labels = slices.Repeat([]string{"a:b"}, 17) },
		"host is a url":       func(p *runtimev1.SecuritySignalV1) { p.Host = "https://evil.example/x?q=1" },
		"port without a host": func(p *runtimev1.SecuritySignalV1) { p.Host = "" },
		"port out of range":   func(p *runtimev1.SecuritySignalV1) { p.Port = 70000 },
		"tool name":           func(p *runtimev1.SecuritySignalV1) { p.ToolName = "rm -rf /" },
		// host, port, tool and toolkit take four of the 16 labels.
		"thirteen labels with four structured": func(p *runtimev1.SecuritySignalV1) { p.Labels = slices.Repeat([]string{"a:b"}, 13) },
		"host longer than its label":           func(p *runtimev1.SecuritySignalV1) { p.Host = strings.Repeat("a", 124) },
		"toolkit longer than its label":        func(p *runtimev1.SecuritySignalV1) { p.ToolkitType = strings.Repeat("a", 121) },
		"no time":                              func(p *runtimev1.SecuritySignalV1) { p.OccurredAtUnixMillis = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			store := &signalStoreStub{}
			server, _, _ := testSignalServer(t, store)
			payload := testSignalPayload()
			mutate(payload)
			frame := testSignalFrame(t, 1, payload)
			if name == "no time" {
				frame.OccurredAtUnixMillis = 0
			}
			stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{frame}}
			if err := server.Publish(stream); err != nil {
				t.Fatal(err)
			}
			if len(store.got) != 0 || len(stream.acks) != 2 || stream.acks[1].GetRejection() == nil {
				t.Fatalf("stored %d, acks %v", len(store.got), stream.acks)
			}
		})
	}
}

// A malformed signal frame is refused and the stream goes on: the next
// valid frame is stored and acknowledged.
func TestAMalformedSignalFrameDoesNotEndTheStream(t *testing.T) {
	store := &signalStoreStub{}
	server, _, _ := testSignalServer(t, store)
	bad := testSignalPayload()
	bad.Labels = []string{"reason: free text"}
	stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{
		testSignalFrame(t, 1, bad), testSignalFrame(t, 2, testSignalPayload()),
	}}
	if err := server.Publish(stream); err != nil {
		t.Fatal(err)
	}
	if len(stream.acks) != 3 || stream.acks[1].GetRejection().GetRetryable() || stream.acks[2].GetRejection() != nil ||
		stream.acks[2].GetCommittedContiguousSequence() != 2 || len(store.got) != 1 {
		t.Fatalf("stored %d, acks %v", len(store.got), stream.acks)
	}
}

// A signal dated further back than maxSignalAge (or ahead of Main's clock)
// is kept at Main's receipt time; a recent one keeps its own time.
func TestASignalTimeIsBounded(t *testing.T) {
	for name, tc := range map[string]struct {
		at   time.Time
		kept bool
	}{
		"recent":     {time.Now().Add(-time.Hour), true},
		"backdated":  {time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), false},
		"in future":  {time.Now().Add(time.Hour), false},
		"just ahead": {time.Now().Add(time.Minute), true},
	} {
		t.Run(name, func(t *testing.T) {
			store := &signalStoreStub{}
			server, _, _ := testSignalServer(t, store)
			payload := testSignalPayload()
			payload.OccurredAtUnixMillis = tc.at.UnixMilli()
			before := time.Now().UTC().Add(-time.Second)
			stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{testSignalFrame(t, 1, payload)}}
			if err := server.Publish(stream); err != nil {
				t.Fatal(err)
			}
			if len(store.got) != 1 {
				t.Fatalf("stored %d", len(store.got))
			}
			got := store.got[0].OccurredAt
			if tc.kept != got.Equal(time.UnixMilli(tc.at.UnixMilli()).UTC()) {
				t.Fatalf("occurred_at %v for %v", got, tc.at)
			}
			if !tc.kept && (got.Before(before) || got.After(time.Now().UTC().Add(time.Second))) {
				t.Fatalf("occurred_at %v is not the receipt time", got)
			}
		})
	}
}

// Without a store (signals not installed) a signal frame is refused.
func TestASignalFrameWithoutAStoreIsRefused(t *testing.T) {
	server, _, _ := testSignalServer(t, nil)
	stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{testSignalFrame(t, 1, testSignalPayload())}}
	if err := server.Publish(stream); err != nil {
		t.Fatal(err)
	}
	if len(stream.acks) != 2 || stream.acks[1].GetRejection().GetCode() != runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION {
		t.Fatalf("acks = %v", stream.acks)
	}
}

// dropped_before > 0 raises exactly one platform.signal_dropped with the
// count, beside the signal itself; 0 raises none.
func TestDroppedBeforeRaisesOneSignalDropped(t *testing.T) {
	for _, tc := range []struct {
		dropped uint64
		want    int
	}{{0, 0}, {5, 1}} {
		store := &deriveStore{}
		server, _, _ := testSignalServer(t, store)
		payload := testSignalPayload()
		payload.DroppedBefore = tc.dropped
		stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{testSignalFrame(t, 1, payload)}}
		if err := server.Publish(stream); err != nil {
			t.Fatal(err)
		}
		var dropped []securitysignal.Input
		for _, in := range store.inputs {
			if in.Type == securitysignal.TypeSignalDropped {
				dropped = append(dropped, in)
			}
		}
		if len(dropped) != tc.want {
			t.Fatalf("dropped_before %d: %d platform.signal_dropped", tc.dropped, len(dropped))
		}
		if tc.want == 0 {
			continue
		}
		d := dropped[0]
		if !slices.Contains(d.Labels, securitysignal.LabelCount+"5") || d.Summary == nil || d.Summary.Count != 5 || d.ExecutionID != testSignalExecution || d.ProjectID != objectids.ProjectIDFromTestNumber(7) {
			t.Fatalf("platform.signal_dropped = %+v", d)
		}
		// A redelivered frame raises it under the same event id.
		again, _ := securitysignal.DeriveWorkerDroppedSignal(runtimesignal.WorkerSignal{
			ExecutionID: testSignalExecution, Generation: 1, EventID: payload.GetEventId(), DroppedBefore: 5, OccurredAt: time.Now(),
		}, objectids.ProjectIDFromTestNumber(7), "")
		if again.EventID != d.EventID {
			t.Fatal("a redelivery would raise a second platform.signal_dropped")
		}
	}
}

// freeTextFields lists the string and bytes fields of md that
// securitySignalStringGrammar does not bound, and every message field (a
// nested message is a place free text could hide).
func freeTextFields(md protoreflect.MessageDescriptor) []string {
	var out []string
	fields := md.Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		switch f.Kind() {
		case protoreflect.StringKind:
			if _, ok := securitySignalStringGrammar[string(f.Name())]; !ok {
				out = append(out, string(f.Name()))
			}
		case protoreflect.BytesKind, protoreflect.MessageKind, protoreflect.GroupKind:
			out = append(out, string(f.Name()))
		}
	}
	return out
}

// SecuritySignalV1 holds no free text: every string field has a grammar the
// handler enforces, and a new string, bytes or message field fails until it
// is given one.
func TestSecuritySignalV1HasNoFreeTextField(t *testing.T) {
	md := (&runtimev1.SecuritySignalV1{}).ProtoReflect().Descriptor()
	if got := freeTextFields(md); len(got) != 0 {
		t.Fatalf("SecuritySignalV1 has fields without a bounded grammar: %v", got)
	}
	// Every listed grammar names a field that exists: a removed field
	// leaves no stale entry.
	for name := range securitySignalStringGrammar {
		if md.Fields().ByName(protoreflect.Name(name)) == nil {
			t.Fatalf("grammar for %q, which SecuritySignalV1 does not have", name)
		}
	}

	// The test fails when a free-text field is added: the same message
	// with a "matched_text" string and an "evidence" bytes field.
	desc := protodesc.ToDescriptorProto(md)
	desc.Field = append(desc.Field,
		&descriptorpb.FieldDescriptorProto{Name: proto.String("matched_text"), Number: proto.Int32(100),
			Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()},
		&descriptorpb.FieldDescriptorProto{Name: proto.String("evidence"), Number: proto.Int32(101),
			Type: descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum(), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()},
	)
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("signal_free_text_test.proto"), Package: proto.String("signaltest"),
		Syntax: proto.String("proto3"), MessageType: []*descriptorpb.DescriptorProto{desc},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := freeTextFields(file.Messages().Get(0))
	if !slices.Equal(got, []string{"matched_text", "evidence"}) {
		t.Fatalf("a free-text field was not caught: %v", got)
	}
}

// A signal whose type the worker may not report is a refusal of ingest's
// kind (counted with reason type), not a protocol error.
func TestAWorkerCannotReportAnotherProducersType(t *testing.T) {
	_, err := securitysignal.DeriveWorkerSignal(runtimesignal.WorkerSignal{
		ExecutionID: testSignalExecution, Generation: 1, EventID: uuid.NewString(), Type: "access.authz_denied", Disposition: "rejected",
	}, objectids.ProjectIDFromTestNumber(7), "")
	if !errors.Is(err, securitysignal.ErrRejected) || !errors.Is(err, securitysignal.ErrNotAWorkerType) {
		t.Fatalf("err = %v", err)
	}
}
