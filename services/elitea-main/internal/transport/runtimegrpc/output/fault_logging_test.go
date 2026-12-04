package output

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

func captureDefaultFaultLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(logx.New(&buf, logx.Options{Level: slog.LevelDebug}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestOutputServer_RuntimeFailureFaultLoggingAndTraceExtraction(t *testing.T) {
	logs := captureDefaultFaultLogs(t)

	frame := proto.Clone(readCorpusFrame(t, "unsupported")).(*runtimev1.ExecutionOutputFrameV1)
	frame.GetRuntimeError().Code = runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INTERNAL
	frame.GetRuntimeError().SafeMessage = "The runtime operation failed."
	frame.GetRuntimeError().Retryable = false
	rebindFramePayload(t, frame, frame.GetRuntimeError())

	server := newOutputTestServer(t, &validationIngestorStub{}, &failureIngestorStub{})
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"traceparent", "00-"+traceID+"-00f067aa0ba902b7-01",
	))
	stream := &outputStreamStub{context: ctx, frames: []*runtimev1.ExecutionOutputFrameV1{frame}}
	if err := server.Publish(stream); err != nil {
		t.Fatal(err)
	}

	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
		t.Fatalf("unmarshal log %q: %v", logs.String(), err)
	}
	if line["code"] != faults.OutputRuntimeFailureRecorded.String() {
		t.Fatalf("code = %v, want %s", line["code"], faults.OutputRuntimeFailureRecorded)
	}
	if line["level"] != "ERROR" {
		t.Fatalf("level = %v, want ERROR", line["level"])
	}
	if line["support_ref"] != frame.GetIdentity().GetExecutionId() {
		t.Fatalf("support_ref = %v, want %q", line["support_ref"], frame.GetIdentity().GetExecutionId())
	}
	if line["runtime_code"] != "INTERNAL" {
		t.Fatalf("runtime_code = %v, want INTERNAL", line["runtime_code"])
	}
	if line["trace_id"] != traceID {
		t.Fatalf("trace_id = %v, want %q", line["trace_id"], traceID)
	}
}

func TestOutputServer_RejectedFrameAndAuthorizationFaultLogging(t *testing.T) {
	t.Run("ingestion rejection logs faults.Log with execution support_ref", func(t *testing.T) {
		logs := captureDefaultFaultLogs(t)
		frame := proto.Clone(readCorpusFrame(t, "unsupported")).(*runtimev1.ExecutionOutputFrameV1)
		failures := &failureIngestorStub{err: errors.New("unexpected db error")}
		server := newOutputTestServer(t, &validationIngestorStub{}, failures)
		stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{frame}}
		if err := server.Publish(stream); err != nil {
			t.Fatal(err)
		}

		var line map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
			t.Fatalf("unmarshal log %q: %v", logs.String(), err)
		}
		if line["code"] != faults.OutputFrameRejected.String() {
			t.Fatalf("code = %v, want %s", line["code"], faults.OutputFrameRejected)
		}
		if line["level"] != "ERROR" {
			t.Fatalf("level = %v, want ERROR", line["level"])
		}
		if line["support_ref"] != frame.GetIdentity().GetExecutionId() {
			t.Fatalf("support_ref = %v, want %q", line["support_ref"], frame.GetIdentity().GetExecutionId())
		}
	})

	t.Run("unauthorized peer does not forge support_ref", func(t *testing.T) {
		logs := captureDefaultFaultLogs(t)
		frame := proto.Clone(readCorpusFrame(t, "unsupported")).(*runtimev1.ExecutionOutputFrameV1)
		frame.Identity.ExecutionId = "forged-exec-id"
		server, err := NewServer(
			ServerConfig{OutputSchemaRevision: frame.GetOutputSchemaRevision(), MaxFrameBytes: 1 << 20, CreditFrames: 1, CreditBytes: 1 << 20},
			&outputAuthorizerStub{err: errors.New("unauthorized peer")},
			&validationIngestorStub{},
			&failureIngestorStub{},
		)
		if err != nil {
			t.Fatal(err)
		}
		stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{frame}}
		if err := server.Publish(stream); err != nil {
			t.Fatal(err)
		}

		var line map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
			t.Fatalf("unmarshal log %q: %v", logs.String(), err)
		}
		if line["code"] != faults.OutputAuthorizationFailed.String() {
			t.Fatalf("code = %v, want %s", line["code"], faults.OutputAuthorizationFailed)
		}
		if line["support_ref"] != nil {
			t.Fatalf("unauthenticated peer forged support_ref: %v", line["support_ref"])
		}
	})
}

var _ = outputapp.ProjectionOutcome{}
