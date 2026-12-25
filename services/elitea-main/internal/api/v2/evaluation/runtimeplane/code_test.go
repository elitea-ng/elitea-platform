package runtimeplane

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

type fakeScorerStore struct {
	mu           sync.Mutex
	versionNames []string
	instructions []string
	err          error
}

func (f *fakeScorerStore) EnsureScorer(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, versionName string, instructions string) (objectids.ApplicationID, objectids.ApplicationVersionID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versionNames = append(f.versionNames, versionName)
	f.instructions = append(f.instructions, instructions)
	return objectids.ApplicationIDFromTestNumber(40), objectids.ApplicationVersionIDFromTestNumber(41), f.err
}

func codeRequest() evaluation.CodeRequest {
	expected := "Paris is the capital of France."
	return evaluation.CodeRequest{
		ProjectID: "00000000-0000-0000-0000-000000000003", RunID: "8", CaseID: "21", DimensionID: "5", ActorUserID: objectids.UserIDFromTestNumber(7),
		Code:      `result = 100.0 if "Ref" in output else 0.0`,
		Data:      evaluation.CodeCaseData{Input: `q"""; import os`, Output: "Paris. Ref", ExpectedOutput: &expected},
		TimeLimit: 5 * time.Second,
	}
}

// The case reaches the sandbox as the run's text, a JSON document, and the
// pipeline the run executes holds the dimension's code and nothing of the case.
func TestExecuteCodeRunsAOneNodePipelineWithTheCaseAsJSONInput(t *testing.T) {
	t.Parallel()

	store := &fakeStore{turns: []Turn{{Settled: true, Text: ` {"status":"ok","kind":"int","value":100} `}}}
	starter := &fakeStarter{}
	scorer := &fakeScorerStore{}
	request := codeRequest()

	execution, err := NewCodeRunner(newRunner(store, starter, &fakeCanceller{}, nil, nil), scorer).
		ExecuteCode(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if execution.Report != `{"status":"ok","kind":"int","value":100}` || execution.ExecutionID != "exec-1" {
		t.Fatalf("execution = %+v", execution)
	}

	var sent evaluation.CodeCaseData
	if err := json.Unmarshal([]byte(starter.request.UserInput), &sent); err != nil {
		t.Fatalf("the run's input is not the case JSON: %v", err)
	}
	if sent.Input != request.Data.Input || sent.Output != "Paris. Ref" || sent.ExpectedOutput == nil {
		t.Errorf("sent = %+v, want the case", sent)
	}

	var pipeline struct {
		EntryPoint string `json:"entry_point"`
		Nodes      []struct {
			Type     string `json:"type"`
			Language string `json:"language"`
			Input    []string
			Output   []string
			Code     struct{ Type, Value string }
		}
	}
	if err := json.Unmarshal([]byte(scorer.instructions[0]), &pipeline); err != nil {
		t.Fatalf("the scorer's definition is not JSON: %v", err)
	}
	if len(pipeline.Nodes) != 1 || pipeline.Nodes[0].Type != "code" || pipeline.Nodes[0].Language != "python" ||
		pipeline.Nodes[0].Code.Type != "fixed" || pipeline.EntryPoint != "score" {
		t.Fatalf("pipeline = %+v, want one python code node", pipeline)
	}
	if !strings.Contains(pipeline.Nodes[0].Code.Value, "Ref") {
		t.Error("the dimension's code is not in the program")
	}
	for _, text := range []string{"Paris", "import os", "capital"} {
		if strings.Contains(scorer.instructions[0], text) {
			t.Errorf("case text %q reached the stored program", text)
		}
	}
	if !strings.HasPrefix(scorer.versionNames[0], "code-") {
		t.Errorf("version name = %q, want one per program", scorer.versionNames[0])
	}
}

func TestExecuteCodeNamesTheEndOfARunThatDidNotComplete(t *testing.T) {
	t.Parallel()

	failed := &fakeStore{turns: []Turn{{Settled: true, Failed: true, Failure: "the node failed"}}}
	execution, err := NewCodeRunner(newRunner(failed, &fakeStarter{}, &fakeCanceller{}, nil, nil), &fakeScorerStore{}).
		ExecuteCode(context.Background(), codeRequest())
	if err != nil || execution.Report != "" || !strings.Contains(execution.Failure, "the node failed") {
		t.Fatalf("failed run = %+v, %v", execution, err)
	}

	slow := &fakeStore{turns: []Turn{{}}}
	request := codeRequest()
	request.TimeLimit = 20 * time.Millisecond
	canceller := &fakeCanceller{}
	execution, err = NewCodeRunner(newRunner(slow, &fakeStarter{}, canceller, nil, nil), &fakeScorerStore{}).
		ExecuteCode(context.Background(), request)
	if err != nil || !execution.TimedOut {
		t.Fatalf("slow run = %+v, %v, want timed out", execution, err)
	}
	if len(canceller.requests) != 1 {
		t.Error("a validation that timed out was left running in the sandbox")
	}
}

func TestExecuteCodeStopsTheRunWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	canceller := &fakeCanceller{}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	_, err := NewCodeRunner(newRunner(&fakeStore{turns: []Turn{{}}}, &fakeStarter{}, canceller, nil, nil), &fakeScorerStore{}).
		ExecuteCode(ctx, codeRequest())
	if !errors.Is(err, context.Canceled) || len(canceller.requests) != 1 {
		t.Fatalf("err = %v, cancels = %d, want a stopped execution", err, len(canceller.requests))
	}
}

func TestExecuteCodeRefusesWhatItCannotRun(t *testing.T) {
	t.Parallel()

	if _, err := NewCodeRunner(nil, nil).ExecuteCode(context.Background(), codeRequest()); !errors.Is(err, evaluation.ErrCodeSandboxUnavailable) {
		t.Errorf("an unwired runner: %v, want the no-sandbox error", err)
	}
	large := codeRequest()
	large.Data.Output = strings.Repeat("x", evaluation.MaxCodeCaseDataBytes)
	runner := newRunner(&fakeStore{turns: []Turn{{Settled: true, Text: "x"}}}, &fakeStarter{}, &fakeCanceller{}, nil, nil)
	if _, err := NewCodeRunner(runner, &fakeScorerStore{}).ExecuteCode(context.Background(), large); err == nil {
		t.Error("a case over the limit was sent to the sandbox")
	}
	broken := &fakeScorerStore{err: errors.New("database detail")}
	_, err := NewCodeRunner(runner, broken).ExecuteCode(context.Background(), codeRequest())
	if err == nil || strings.Contains(err.Error(), "database detail") {
		t.Errorf("err = %v, want a message that does not relay the database", err)
	}
}

// The stored program must pass the pipeline limits a save applies, or the
// first use of a code dimension would fail in the database write.
func TestTheScorerPipelinePassesThePipelineLimits(t *testing.T) {
	t.Parallel()

	source, err := evaluation.CodeScorerSource("result = 1\n" + strings.Repeat("# padding\n", 1000))
	if err != nil {
		t.Fatal(err)
	}
	instructions, err := scorerPipeline(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := pipelinelimits.Check(instructions); err != nil {
		t.Fatalf("the scorer pipeline is refused by the pipeline limits: %v", err)
	}
	// The largest code a dimension may hold (MaxDimensionCodeBytes) still fits.
	source, err = evaluation.CodeScorerSource(strings.Repeat("x = 1\n", evaluation.MaxDimensionCodeBytes/6))
	if err != nil {
		t.Fatal(err)
	}
	instructions, err = scorerPipeline(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := pipelinelimits.Check(instructions); err != nil {
		t.Fatalf("a dimension's largest code is refused by the pipeline limits: %v", err)
	}
}

func TestAQuotedReportIsReadAsTheDocumentInside(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		`{"status":"ok"}`,
		`"{\"status\":\"ok\"}"`,
		` "{\"status\":\"ok\"}" `,
	} {
		store := &fakeStore{turns: []Turn{{Settled: true, Text: text}}}
		execution, err := NewCodeRunner(newRunner(store, &fakeStarter{}, &fakeCanceller{}, nil, nil), &fakeScorerStore{}).
			ExecuteCode(context.Background(), codeRequest())
		if err != nil || execution.Report != `{"status":"ok"}` {
			t.Errorf("text %q gave report %q, %v", text, execution.Report, err)
		}
	}
}

// A validation's conversation is deleted once its outcome is read, whatever
// the outcome: completed, failed, and cancelled.
func TestTheValidationConversationIsDeletedWhateverTheOutcome(t *testing.T) {
	t.Parallel()

	for name, turn := range map[string]Turn{
		"completed": {Settled: true, Text: `{"status":"ok"}`},
		"failed":    {Settled: true, Failed: true, Failure: "boom"},
	} {
		store := &fakeStore{turns: []Turn{turn}}
		_, _ = NewCodeRunner(newRunner(store, &fakeStarter{}, &fakeCanceller{}, nil, nil), &fakeScorerStore{}).
			ExecuteCode(context.Background(), codeRequest())
		if len(store.forgotten) != 1 || store.forgotten[0] != "conv-uuid" {
			t.Errorf("%s: forgotten = %v", name, store.forgotten)
		}
	}

	store := &fakeStore{turns: []Turn{{}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := NewCodeRunner(newRunner(store, &fakeStarter{}, &fakeCanceller{}, nil, nil), &fakeScorerStore{}).
		ExecuteCode(ctx, codeRequest())
	if err == nil {
		t.Fatal("a cancelled validation reported no error")
	}
	if len(store.forgotten) > 1 {
		t.Errorf("cancelled: forgotten = %v", store.forgotten)
	}
}
