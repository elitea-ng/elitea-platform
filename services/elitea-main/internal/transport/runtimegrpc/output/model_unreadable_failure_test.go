package output

import (
	"context"
	"strings"
	"testing"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"google.golang.org/protobuf/proto"
)

// Issue #4114: the worker ends a run whose model's provider answered in a
// format the platform could not read with its own sentence under
// MODEL_RESPONSE_INVALID (the Rust worker's protocol/output.rs
// MODEL_RESPONSE_UNREADABLE_MESSAGE), retryable, followed by the model's
// name. Main stores exactly that, and refuses any other text after it.
func TestUnreadableModelAnswerNamesTheModelAcrossTheOutputBoundary(t *testing.T) {
	const model = "global.anthropic.claude-haiku-5-5"
	sentence := outputapp.ModelResponseUnreadableSentence
	for _, test := range []struct {
		name      string
		message   string
		retryable bool
		admit     bool
	}{
		{"with the model", sentence + outputapp.ModelNameDetailSeparator + model, true, true},
		{"sentence alone", sentence, true, true},
		{"not retryable", sentence + outputapp.ModelNameDetailSeparator + model, false, false},
		{"blank model", sentence + outputapp.ModelNameDetailSeparator + " ", true, false},
		{"two lines", sentence + outputapp.ModelNameDetailSeparator + "a\nraw provider text", true, false},
		{"too long", sentence + outputapp.ModelNameDetailSeparator + strings.Repeat("m", outputapp.MaxModelNameDetailRunes+1), true, false},
		{"other separator", sentence + "\n\nProgram output:\n" + model, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			frame := proto.Clone(readCorpusFrame(t, "unsupported")).(*runtimev1.ExecutionOutputFrameV1)
			frame.GetRuntimeError().Code = runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_RESPONSE_INVALID
			frame.GetRuntimeError().SafeMessage = test.message
			frame.GetRuntimeError().Retryable = test.retryable
			rebindFramePayload(t, frame, frame.GetRuntimeError())
			failures := &failureIngestorStub{}
			server := newOutputTestServer(t, &validationIngestorStub{}, failures)
			stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{frame}}
			if err := server.Publish(stream); err != nil {
				t.Fatal(err)
			}
			if !test.admit {
				if len(failures.frames) != 0 {
					t.Fatalf("refused text persisted: %q", failures.frames[0].Failure.SafeMessage)
				}
				return
			}
			if len(failures.frames) != 1 {
				t.Fatalf("failure rejected: %v", stream.acks)
			}
			got := failures.frames[0].Failure
			if got.Code != "MODEL_RESPONSE_INVALID" || got.SafeMessage != test.message || !got.Retryable {
				t.Fatalf("stored failure = %+v", got)
			}
		})
	}
	// The sentence under another code is not this failure.
	policy, ok := runtimeFailurePolicyForError(&runtimev1.RuntimeErrorV1{
		Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INTERNAL, SafeMessage: sentence,
	})
	if ok && policy.SafeMessage == sentence {
		t.Fatal("the unreadable sentence was admitted under INTERNAL")
	}
}
