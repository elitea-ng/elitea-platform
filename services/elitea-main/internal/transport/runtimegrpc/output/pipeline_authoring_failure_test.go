package output

import (
	"context"
	"strings"
	"testing"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"google.golang.org/protobuf/proto"
)

// Issues #4243 and #4245: a run that ends because the prompt of a node is too
// large, or because the saved definition is refused, tells the author which
// node and why. Main stores the sentence and one clean line, and refuses any
// other text after it.
func TestPipelineAuthoringFailureNamesTheNodeAcrossTheOutputBoundary(t *testing.T) {
	const (
		promptLimit = runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_INPUT_LIMIT
		invalid     = runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INVALID_INPUT
		detail      = `node "echo": the input "page" is not declared in the pipeline state`
	)
	prompt, definition, sep := outputapp.PipelinePromptLimitSentence, outputapp.PipelineDefinitionInvalidSentence, outputapp.PipelineDetailSeparator
	for _, test := range []struct {
		name    string
		code    runtimev1.RuntimeErrorCodeV1
		message string
		stored  string
	}{
		{"prompt with its node", promptLimit, prompt + sep + detail, "PIPELINE_INPUT_LIMIT"},
		{"prompt sentence alone", promptLimit, prompt, "PIPELINE_INPUT_LIMIT"},
		{"definition with its node", invalid, definition + sep + detail, "INVALID_INPUT"},
		{"definition sentence alone", invalid, definition, "INVALID_INPUT"},
		{"longest line", invalid, definition + sep + strings.Repeat("m", outputapp.MaxPipelineDetailRunes), "INVALID_INPUT"},
		{"blank line", invalid, definition + sep + " ", ""},
		{"two lines", invalid, definition + sep + "a\nraw text", ""},
		{"too long", invalid, definition + sep + strings.Repeat("m", outputapp.MaxPipelineDetailRunes+1), ""},
		{"other separator", invalid, definition + " " + detail, ""},
		{"sentence of the other code", promptLimit, definition + sep + detail, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			frame := proto.Clone(readCorpusFrame(t, "unsupported")).(*runtimev1.ExecutionOutputFrameV1)
			frame.GetRuntimeError().Code = test.code
			frame.GetRuntimeError().SafeMessage = test.message
			frame.GetRuntimeError().Retryable = false
			rebindFramePayload(t, frame, frame.GetRuntimeError())
			failures := &failureIngestorStub{}
			server := newOutputTestServer(t, &validationIngestorStub{}, failures)
			stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{frame}}
			if err := server.Publish(stream); err != nil {
				t.Fatal(err)
			}
			if test.stored == "" {
				if len(failures.frames) != 0 {
					t.Fatalf("refused text persisted: %q", failures.frames[0].Failure.SafeMessage)
				}
				return
			}
			if len(failures.frames) != 1 {
				t.Fatalf("failure rejected: %v", stream.acks)
			}
			if got := failures.frames[0].Failure; got.Code != test.stored || got.SafeMessage != test.message || got.Retryable {
				t.Fatalf("stored failure = %+v", got)
			}
		})
	}
}
