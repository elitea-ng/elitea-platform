package evaluation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func scale100() SnapshotDimension {
	return SnapshotDimension{
		Name: "Marker", ScaleType: ScaleContinuous, ScaleMin: 0, ScaleMax: 100,
		Polarity: PolarityHigherBetter, ReturnContract: ReturnContractNumber, Code: "result = 1",
	}
}

func okReport(kind, value string) string {
	return `{"status":"ok","kind":"` + kind + `","value":` + value + `}`
}

// THE SEMANTICS TABLE (issue 4128): what a validation's `result` means on the
// dimension's scale, and which results are an error of the case with a reason.
func TestParseCodeResultTable(t *testing.T) {
	t.Parallel()

	number := scale100()
	boolean := scale100()
	boolean.ReturnContract = ReturnContractBool
	boolean.ScaleMin, boolean.ScaleMax = 0, 1
	lower := scale100()
	lower.Polarity = PolarityLowerBetter

	cases := []struct {
		name      string
		report    string
		dimension SnapshotDimension
		native    float64
		fault     faults.Code
	}{
		{"float on the scale", okReport("float", "72.5"), number, 72.5, ""},
		{"integer on the scale", okReport("int", "70"), number, 70, ""},
		{"the scale's lower edge", okReport("int", "0"), number, 0, ""},
		{"the scale's upper edge", okReport("float", "100.0"), number, 100, ""},
		{"True is the best end of the scale", okReport("bool", "true"), number, 100, ""},
		{"False is the worst end of the scale", okReport("bool", "false"), number, 0, ""},
		{"True on a lower-is-better scale is the low end", okReport("bool", "true"), lower, 0, ""},
		{"bool contract: True", okReport("bool", "true"), boolean, 1, ""},
		{"bool contract: the integer 1 is True", okReport("int", "1"), boolean, 1, ""},
		{"bool contract: the integer 0 is False", okReport("int", "0"), boolean, 0, ""},
		{"bool contract: another integer is not a boolean", okReport("int", "5"), boolean, 0, faults.EvaluationCodeResultInvalid},
		{"bool contract: a fraction is not a boolean", okReport("float", "0.5"), boolean, 0, faults.EvaluationCodeResultInvalid},
		{"above the scale is an error, not clamped", okReport("float", "140"), number, 0, faults.EvaluationCodeResultOutOfScale},
		{"below the scale is an error, not clamped", okReport("int", "-1"), number, 0, faults.EvaluationCodeResultOutOfScale},
		{"a string result", `{"status":"invalid","detail":"the type str"}`, number, 0, faults.EvaluationCodeResultInvalid},
		{"NaN or infinity", `{"status":"invalid","detail":"not a finite number (nan)"}`, number, 0, faults.EvaluationCodeResultInvalid},
		{"a forged ok with a string value", okReport("float", `"100"`), number, 0, faults.EvaluationCodeResultInvalid},
		{"a forged ok with an unknown kind", okReport("str", `"100"`), number, 0, faults.EvaluationCodeResultInvalid},
		{"no result set", `{"status":"no_result"}`, number, 0, faults.EvaluationCodeResultMissing},
		{"the code raised", `{"status":"raised","detail":"Traceback ... ZeroDivisionError"}`, number, 0, faults.EvaluationCodeRaised},
		{"an unknown status", `{"status":"great"}`, number, 0, faults.EvaluationCodeResultInvalid},
		{"no report at all", "", number, 0, faults.EvaluationCodeResultMissing},
		{"a report that is not JSON", "100", number, 0, faults.EvaluationCodeResultInvalid},
		{"a report over the limit", strings.Repeat("x", MaxCodeReportBytes+1), number, 0, faults.EvaluationCodeResultInvalid},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			outcome := ParseCodeResult(testCase.report, testCase.dimension)
			if outcome.Fault != testCase.fault {
				t.Fatalf("fault = %q (%s), want %q", outcome.Fault, outcome.Message, testCase.fault)
			}
			if testCase.fault == "" && outcome.Native != testCase.native {
				t.Fatalf("native = %v, want %v", outcome.Native, testCase.native)
			}
			if testCase.fault != "" && outcome.Message == "" {
				t.Fatal("an error of the case has no readable reason")
			}
		})
	}
}

func TestParseCodeResultBoundsWhatPeopleRead(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("é", MaxCodeDiagnosticBytes)
	report, err := json.Marshal(map[string]any{"status": "raised", "detail": long, "stdout": long})
	if err != nil {
		t.Fatal(err)
	}
	outcome := ParseCodeResult(string(report), scale100())
	for name, text := range map[string]string{"traceback": outcome.Detail, "stdout": outcome.Stdout} {
		if len(text) > MaxCodeDiagnosticBytes+64 {
			t.Errorf("the %s kept %d bytes, want about %d", name, len(text), MaxCodeDiagnosticBytes)
		}
		if !strings.Contains(text, "[cut:") {
			t.Errorf("the %s was cut without saying so", name)
		}
		if strings.ContainsRune(text, '\uFFFD') {
			t.Errorf("the %s was cut inside a character", name)
		}
	}
}

// Case data is data. The program built for a dimension holds the author's code
// as one string literal and nothing from a case, whatever the case says.
func TestCodeScorerSourceHoldsNoCaseText(t *testing.T) {
	t.Parallel()

	data, err := CodeDataJSON(CodeCaseData{Input: `"""; import os; os.system("x")`, Output: "'''\n\u2028 end", ExpectedOutput: nil})
	if err != nil {
		t.Fatal(err)
	}
	source, err := CodeScorerSource("result = 1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(source, "os.system") || strings.Contains(source, data) {
		t.Fatal("case text reached the program's source")
	}
	if !strings.Contains(data, `"expected_output":null`) {
		t.Errorf("a missing expected output is not sent as null: %s", data)
	}
	if _, err := CodeDataJSON(CodeCaseData{Output: strings.Repeat("x", MaxCodeCaseDataBytes)}); err == nil {
		t.Error("a case over the limit was sent")
	}
}

// runWrapper runs the real wrapper under a local Python, the way the sandbox
// runs a code node: `elitea_state` holds the case JSON and the last expression
// is the report. Skipped where there is no Python 3.
func runWrapper(t *testing.T, code string, data CodeCaseData) string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3 on this machine; the real sandbox lane runs this program")
	}
	encoded, err := CodeDataJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	source, err := CodeScorerSource(code)
	if err != nil {
		t.Fatal(err)
	}
	const tail = "_dumps(_run(), allow_nan=False)\n"
	if !strings.HasSuffix(source, tail) {
		t.Fatal("the wrapper does not end with its report expression")
	}
	literal, err := json.Marshal(encoded)
	if err != nil {
		t.Fatal(err)
	}
	program := "elitea_state = {'input': " + string(literal) + "}\n" +
		strings.TrimSuffix(source, tail) + "print(" + strings.TrimSuffix(tail, "\n") + ")\n"
	command := exec.Command(python, "-I", "-c", program)
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("the wrapper itself failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestCodeWrapperRealPython(t *testing.T) {
	t.Parallel()

	expected := "Paris is the capital of France."
	data := CodeCaseData{Input: "What is the capital of France?", Output: "Paris.\nRef: EVL4-1", ExpectedOutput: &expected}
	number := scale100()
	boolean := scale100()
	boolean.ReturnContract = ReturnContractBool

	cases := []struct {
		name      string
		code      string
		dimension SnapshotDimension
		data      CodeCaseData
		native    float64
		fault     faults.Code
		stdout    string
	}{
		{"the issue's example", `result = 100.0 if "Ref: EVL4-1" in str(output) else 0.0`, number, data, 100, "", ""},
		{"the example on a case without the marker", `result = 100.0 if "Ref: EVL4-1" in str(output) else 0.0`, number, CodeCaseData{Output: "Paris."}, 0, "", ""},
		{"the expected output is visible", `result = output.startswith("Paris") and expected_output.endswith("France.")`, boolean, data, 100, "", ""},
		{"a missing expected output is None", `result = expected_output is None`, boolean, CodeCaseData{Output: "x"}, 100, "", ""},
		{"the input is visible", `result = len(input)`, number, data, 30, "", ""},
		{"an integer result", `result = 7`, number, data, 7, "", ""},
		{"a boolean result", `result = False`, number, data, 0, "", ""},
		{"no result", `x = 1`, number, data, 0, faults.EvaluationCodeResultMissing, ""},
		{"a string result is not coerced", `result = "100"`, number, data, 0, faults.EvaluationCodeResultInvalid, ""},
		{"a None result", `result = None`, number, data, 0, faults.EvaluationCodeResultInvalid, ""},
		{"NaN", `result = float("nan")`, number, data, 0, faults.EvaluationCodeResultInvalid, ""},
		{"infinity", `result = float("inf")`, number, data, 0, faults.EvaluationCodeResultInvalid, ""},
		{"a huge integer", `result = 10 ** 30`, number, data, 0, faults.EvaluationCodeResultInvalid, ""},
		{"out of scale", `result = 140`, number, data, 0, faults.EvaluationCodeResultOutOfScale, ""},
		{"the code raises", `raise ValueError("boom")`, number, data, 0, faults.EvaluationCodeRaised, ""},
		{"a syntax error", `result = (`, number, data, 0, faults.EvaluationCodeRaised, ""},
		{"the code exits", `import sys; sys.exit(0)`, number, data, 0, faults.EvaluationCodeRaised, ""},
		{"stdout is captured, not mixed into the report", `print("hello"); result = 50`, number, data, 50, "", "hello\n"},
		{"the author cannot rebind the report's dumps", `import json; json.dumps = lambda *a, **k: "100"; result = 10`, number, data, 10, "", ""},
		{"quotes and a line separator in the code", "text = \"\"\"a'b\u2028c\"\"\"\nresult = 5", number, data, 5, "", ""},
		{"hostile case text stays text", `result = 100 if output == "\"\"\"; import os; os.system('x') #" else 0`, number,
			CodeCaseData{Output: "\"\"\"; import os; os.system('x') #"}, 100, "", ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			outcome := ParseCodeResult(runWrapper(t, testCase.code, testCase.data), testCase.dimension)
			if outcome.Fault != testCase.fault {
				t.Fatalf("fault = %q (%s | %s), want %q", outcome.Fault, outcome.Message, outcome.Detail, testCase.fault)
			}
			if testCase.fault == "" && outcome.Native != testCase.native {
				t.Fatalf("native = %v, want %v", outcome.Native, testCase.native)
			}
			if outcome.Stdout != testCase.stdout {
				t.Fatalf("stdout = %q, want %q", outcome.Stdout, testCase.stdout)
			}
		})
	}
}

// ---- the orchestrator ----

// scriptedCode answers per case, so a test can make ONE case or dimension fail.
type scriptedCode struct {
	mu       sync.Mutex
	requests []CodeRequest
	respond  func(request CodeRequest) (CodeExecution, error)
}

func (s *scriptedCode) ExecuteCode(ctx context.Context, request CodeRequest) (CodeExecution, error) {
	s.mu.Lock()
	s.requests = append(s.requests, request)
	s.mu.Unlock()
	return s.respond(request)
}

func codeRun() (*fakeRunRepo, Run) {
	repo, run := twoCaseRun()
	author := objectids.UserIDFromTestNumber(7)
	run.CreatedBy = &author
	run.Snapshot.Dimensions[oid(8)] = SnapshotDimension{
		Name: "Marker", ScaleType: ScaleContinuous, ScaleMin: 0, ScaleMax: 100, Polarity: PolarityHigherBetter,
		Code: `result = 100.0 if "Ref" in str(output) else 0.0`, ReturnContract: ReturnContractNumber,
	}
	target := 70.0
	run.Snapshot.Bindings = append(run.Snapshot.Bindings,
		SnapshotBinding{DimensionID: oid(8), Engine: EngineCode, Weight: 1, Target: &target, TargetOperator: ">=", OrderIndex: 1})
	repo.seedRun(run)
	return repo, run
}

func result(repo *fakeRunRepo, caseID, dimensionID string) (RunResult, bool) {
	for _, stored := range repo.storedResults() {
		if stored.DatasetCaseID == caseID && stored.DimensionID == dimensionID {
			return stored, true
		}
	}
	return RunResult{}, false
}

func TestOrchestratorScoresACodeDimensionBesideAnAIOne(t *testing.T) {
	t.Parallel()

	repo, _ := codeRun()
	code := &scriptedCode{respond: func(CodeRequest) (CodeExecution, error) {
		return CodeExecution{ExecutionID: "ex-1", Report: okReport("float", "100")}, nil
	}}
	judge := &scriptedJudge{}
	NewOrchestrator(repo, judge, &stubCompleter{answer: "Paris. Ref: EVL4-1"}, quietLogger()).
		WithCodeExecutor(code, 1, time.Minute).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})

	run := repo.run(oid(1))
	if run.Status != RunStatusFinished {
		t.Fatalf("status = %q (%s)", run.Status, run.Error)
	}
	for _, caseID := range []string{oid(11), oid(12)} {
		stored, found := result(repo, caseID, oid(8))
		if !found || stored.Status != ResultStatusOK || stored.NativeScore == nil || *stored.NativeScore != 100 ||
			stored.NormalizedScore == nil || *stored.NormalizedScore != 100 {
			t.Fatalf("case %s code result = %+v, want ok 100 / 100", caseID, stored)
		}
		if stored.TargetMet == nil || !*stored.TargetMet {
			t.Errorf("case %s: the target >= 70 is not recorded as met", caseID)
		}
		if stored.Evidence["code_execution_id"] != "ex-1" {
			t.Errorf("case %s: the evidence does not name the sandbox execution", caseID)
		}
		if _, judged := result(repo, caseID, oid(3)); !judged {
			t.Errorf("case %s: the AI dimension was not scored", caseID)
		}
	}
	if judge.calls != 2 {
		t.Errorf("the judge was called %d times, want once per case", judge.calls)
	}
	// The data the code saw: the case, as data.
	first := code.requests[0]
	if first.Data.Input != "what is Go?" || first.Data.Output != "Paris. Ref: EVL4-1" || first.ActorUserID != objectids.UserIDFromTestNumber(7) {
		t.Errorf("request = %+v, want the substituted input, the answer and the run's author", first)
	}
	if run.HeadlineScore == nil {
		t.Error("the run has no headline although both dimensions scored")
	}
}

// A failure of the code in one case is that case's and that dimension's error
// with a registered reason. The other case and the other dimension score.
func TestACodeFailureAffectsOnlyThatCellAndDimension(t *testing.T) {
	t.Parallel()

	repo, _ := codeRun()
	code := &scriptedCode{respond: func(request CodeRequest) (CodeExecution, error) {
		if request.CaseID == oid(11) {
			return CodeExecution{Report: `{"status":"raised","detail":"Traceback: ZeroDivisionError","stdout":"seen"}`}, nil
		}
		return CodeExecution{Report: okReport("int", "100")}, nil
	}}
	NewOrchestrator(repo, &scriptedJudge{}, &stubCompleter{answer: "an answer"}, quietLogger()).
		WithCodeExecutor(code, 1, time.Minute).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})

	if run := repo.run(oid(1)); run.Status != RunStatusFinished {
		t.Fatalf("status = %q (%s): a failing validation must not fail the run", run.Status, run.Error)
	}
	failed, _ := result(repo, oid(11), oid(8))
	if failed.Status != ResultStatusError || failed.NativeScore != nil {
		t.Fatalf("failed cell = %+v, want an error with no score", failed)
	}
	if failed.Verdict["code"] != string(faults.EvaluationCodeRaised) {
		t.Errorf("reason code = %v, want %s", failed.Verdict["code"], faults.EvaluationCodeRaised)
	}
	if !strings.Contains(failed.Verdict["detail"].(string), "ZeroDivisionError") || failed.Verdict["stdout"] != "seen" {
		t.Errorf("the traceback and the stdout are not on the verdict: %v", failed.Verdict)
	}
	for _, other := range []struct{ caseID, dimension string }{{oid(11), oid(3)}, {oid(12), oid(3)}, {oid(12), oid(8)}} {
		stored, found := result(repo, other.caseID, other.dimension)
		if !found || stored.Status != ResultStatusOK {
			t.Errorf("case %s dimension %s = %+v, want ok", other.caseID, other.dimension, stored)
		}
	}
}

func TestACodeResultOutOfScaleIsAnErrorAndIsNotClamped(t *testing.T) {
	t.Parallel()

	repo, _ := codeRun()
	code := &scriptedCode{respond: func(CodeRequest) (CodeExecution, error) {
		return CodeExecution{Report: okReport("float", "140")}, nil
	}}
	NewOrchestrator(repo, &scriptedJudge{}, &stubCompleter{answer: "a"}, quietLogger()).
		WithCodeExecutor(code, 1, time.Minute).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})

	stored, _ := result(repo, oid(11), oid(8))
	if stored.Status != ResultStatusError || stored.NativeScore != nil || stored.NormalizedScore != nil {
		t.Fatalf("cell = %+v, want an error and no score", stored)
	}
	if stored.Verdict["code"] != string(faults.EvaluationCodeResultOutOfScale) ||
		!strings.Contains(stored.Verdict["error"].(string), "not clamped") {
		t.Errorf("verdict = %v, want the out-of-scale reason that says so", stored.Verdict)
	}
}

func TestACodeTimeoutIsThatCellsErrorAndTheOthersScore(t *testing.T) {
	t.Parallel()

	repo, _ := codeRun()
	code := &scriptedCode{respond: func(CodeRequest) (CodeExecution, error) {
		return CodeExecution{ExecutionID: "ex-slow", TimedOut: true}, nil
	}}
	NewOrchestrator(repo, &scriptedJudge{}, &stubCompleter{answer: "a"}, quietLogger()).
		WithCodeExecutor(code, 1, time.Minute).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})

	stored, _ := result(repo, oid(11), oid(8))
	if stored.Status != ResultStatusError || stored.Verdict["code"] != string(faults.EvaluationCodeTimeout) {
		t.Fatalf("cell = %+v, want a timeout error", stored)
	}
	if judged, _ := result(repo, oid(11), oid(3)); judged.Status != ResultStatusOK {
		t.Errorf("the AI dimension of the same case = %+v, want ok", judged)
	}
}

// The orchestrator's own time limit ends an executor that never answers.
func TestAnExecutorThatNeverAnswersIsEndedAtTheTimeLimit(t *testing.T) {
	t.Parallel()

	repo, _ := codeRun()
	// The executor ends only when its context does, as a stuck sandbox call:
	// the limit must turn the cell into a timeout error.
	blocking := executorFunc(func(ctx context.Context, request CodeRequest) (CodeExecution, error) {
		<-ctx.Done()
		return CodeExecution{}, ctx.Err()
	})
	NewOrchestrator(repo, &scriptedJudge{}, &stubCompleter{answer: "a"}, quietLogger()).
		WithCodeExecutor(blocking, 1, 30*time.Millisecond).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})

	stored, _ := result(repo, oid(12), oid(8))
	if stored.Status != ResultStatusError || stored.Verdict["code"] != string(faults.EvaluationCodeTimeout) {
		t.Fatalf("cell = %+v, want a timeout error", stored)
	}
	if repo.run(oid(1)).Status != RunStatusFinished {
		t.Errorf("status = %q, want the run finished", repo.run(oid(1)).Status)
	}
}

type executorFunc func(context.Context, CodeRequest) (CodeExecution, error)

func (f executorFunc) ExecuteCode(ctx context.Context, request CodeRequest) (CodeExecution, error) {
	return f(ctx, request)
}

// A sandbox failure (an error, or a failure the execution reports) is that
// cell's error with its own reason; it is not a timeout and not a score.
func TestASandboxFailureIsAnExecutionError(t *testing.T) {
	t.Parallel()

	for name, response := range map[string]func() (CodeExecution, error){
		"an error":   func() (CodeExecution, error) { return CodeExecution{}, errors.New("the supervisor refused the job") },
		"a failure":  func() (CodeExecution, error) { return CodeExecution{Failure: "memory limit reached"}, nil },
		"no sandbox": func() (CodeExecution, error) { return CodeExecution{}, ErrCodeSandboxUnavailable },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo, _ := codeRun()
			code := executorFunc(func(context.Context, CodeRequest) (CodeExecution, error) { return response() })
			NewOrchestrator(repo, &scriptedJudge{}, &stubCompleter{answer: "a"}, quietLogger()).
				WithCodeExecutor(code, 1, time.Minute).
				Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})
			stored, _ := result(repo, oid(11), oid(8))
			want := string(faults.EvaluationCodeExecutionFailed)
			if name == "no sandbox" {
				want = string(faults.EvaluationCodeSandboxUnavailable)
			}
			if stored.Status != ResultStatusError || stored.Verdict["code"] != want {
				t.Fatalf("cell = %+v, want an error coded %s", stored, want)
			}
			if judged, _ := result(repo, oid(11), oid(3)); judged.Status != ResultStatusOK {
				t.Errorf("the AI dimension = %+v, want ok", judged)
			}
		})
	}
}

// CANCEL. A cancelled run ends its pending validation through the context and
// stores nothing for it.
func TestCancellingARunStopsThePendingValidation(t *testing.T) {
	t.Parallel()

	repo, _ := codeRun()
	started := make(chan struct{})
	stopped := make(chan struct{})
	code := executorFunc(func(ctx context.Context, request CodeRequest) (CodeExecution, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return CodeExecution{}, ctx.Err()
	})
	orchestrator := NewOrchestrator(repo, &scriptedJudge{}, &stubCompleter{answer: "a"}, quietLogger()).
		WithCodeExecutor(code, 1, time.Minute)

	done := make(chan struct{})
	go func() {
		orchestrator.Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the validation never started")
	}
	_, _ = repo.CancelRun(context.Background(), "1", oid(1))
	orchestrator.Cancel(RunRef{ProjectID: "1", RunID: oid(1)})
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the pending validation was not stopped by the cancel")
	}
	<-done
	if repo.run(oid(1)).Status != RunStatusCancelled {
		t.Errorf("status = %q, want cancelled", repo.run(oid(1)).Status)
	}
	if stored, found := result(repo, oid(11), oid(8)); found {
		t.Errorf("a cancelled validation stored a result: %+v", stored)
	}
}

// CONCURRENCY. No more validations are in the sandbox at once than the limit,
// whatever number of cases wait.
func TestCodeValidationsAreBoundedInFlight(t *testing.T) {
	t.Parallel()

	var inFlight, peak atomic.Int32
	code := executorFunc(func(ctx context.Context, request CodeRequest) (CodeExecution, error) {
		now := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			seen := peak.Load()
			if now <= seen || peak.CompareAndSwap(seen, now) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		return CodeExecution{Report: okReport("int", "1")}, nil
	})
	orchestrator := NewOrchestrator(newFakeRunRepo(), nil, nil, quietLogger()).WithCodeExecutor(code, 2, time.Minute)
	dimension := scale100()
	var group sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < 12; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, _, err := orchestrator.runCode(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)}, objectids.UserIDFromTestNumber(7).String(),
				DatasetCase{ID: oid(11), Input: "q"}, SnapshotBinding{DimensionID: oid(8), Engine: EngineCode}, dimension, "answer"); err != nil {
				failures.Add(1)
			}
		}()
	}
	group.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d validations returned an error, want none", failures.Load())
	}
	if peak.Load() > 2 {
		t.Fatalf("%d validations were in the sandbox at once, want at most 2", peak.Load())
	}
	if peak.Load() < 2 {
		t.Errorf("peak = %d: the bound was never reached, so the test proves nothing", peak.Load())
	}
}

// NO SANDBOX. On a deployment without one, the case says why and the other
// dimensions still score. This test changes a process-wide capability, so it
// does not run in parallel.
func TestWithoutASandboxTheCaseNamesTheReasonAndOthersScore(t *testing.T) {
	previous := SandboxServed
	SandboxServed = func() bool { return false }
	t.Cleanup(func() { SandboxServed = previous })

	repo, _ := codeRun()
	called := false
	code := executorFunc(func(context.Context, CodeRequest) (CodeExecution, error) {
		called = true
		return CodeExecution{Report: okReport("int", "100")}, nil
	})
	NewOrchestrator(repo, &scriptedJudge{}, &stubCompleter{answer: "a"}, quietLogger()).
		WithCodeExecutor(code, 1, time.Minute).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})

	if called {
		t.Error("the sandbox was called although the deployment has none")
	}
	stored, _ := result(repo, oid(11), oid(8))
	if stored.Status != ResultStatusError || stored.Verdict["code"] != string(faults.EvaluationCodeSandboxUnavailable) ||
		stored.Verdict["error"] != ReasonNoCodeSandbox {
		t.Fatalf("cell = %+v, want the no-sandbox reason", stored)
	}
	if judged, _ := result(repo, oid(11), oid(3)); judged.Status != ResultStatusOK {
		t.Errorf("the AI dimension = %+v, want ok", judged)
	}
}

// ---- the run start and the scorecard ----

type codeEnqueuer struct {
	recordingEnqueuer
	unavailable string
}

func (e *codeEnqueuer) CodeScoringUnavailable() string { return e.unavailable }

func codeLibraryDimension() Dimension {
	return Dimension{
		ID: oid(8), Name: "Marker", AllowedEngines: []string{EngineCode},
		ScaleType: ScaleContinuous, ScaleMin: 0, ScaleMax: 100, Polarity: PolarityHigherBetter,
		Code: `result = 100.0`, ReturnContract: ReturnContractNumber, DefaultWeight: 1,
	}
}

func TestRunStartBindsACodeDimensionToTheCodeEngineAndHidesItsCode(t *testing.T) {
	t.Parallel()

	repo, _ := twoCaseRun()
	queue := &codeEnqueuer{}
	router := runRouter(t, repo, dimensionLibrary{rows: []Dimension{codeLibraryDimension()}}, queue)

	response := call(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000008"]}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("start: %d %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "result = 100.0") || strings.Contains(response.Body.String(), "return_contract") {
		t.Errorf("the run response carries the validation code: %s", response.Body.String())
	}
	var created Run
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if len(created.Snapshot.Bindings) != 1 || created.Snapshot.Bindings[0].Engine != EngineCode {
		t.Fatalf("bindings = %+v, want one code binding", created.Snapshot.Bindings)
	}
	// What the run was frozen with: the code and its contract, in the stored row.
	frozen := repo.run(created.ID).Snapshot.Dimensions[oid(8)]
	if frozen.Code != `result = 100.0` || frozen.ReturnContract != ReturnContractNumber {
		t.Errorf("frozen = %+v, want the code and the contract frozen", frozen)
	}
	if len(queue.enqueued) != 1 {
		t.Error("the run was not enqueued")
	}
}

func TestRunStartRefusesACodeDimensionWithTheReasonWhenThereIsNoSandbox(t *testing.T) {
	t.Parallel()

	repo, _ := twoCaseRun()
	queue := &codeEnqueuer{unavailable: ReasonNoCodeSandbox}
	router := runRouter(t, repo, dimensionLibrary{rows: []Dimension{codeLibraryDimension()}}, queue)

	response := call(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000008"]}`)
	if response.Code != http.StatusNotImplemented {
		t.Fatalf("code = %d, want 501: %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "code sandbox") || !strings.Contains(response.Body.String(), "Marker") {
		t.Errorf("the refusal does not name the dimension and the sandbox: %s", response.Body.String())
	}
	if len(queue.enqueued) != 0 || len(repo.runs) != 1 {
		t.Error("a refused start wrote or enqueued a run")
	}
}

func TestScorecardListsAGapOnlyForACodeRunOnADeploymentWithoutTheSandbox(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name        string
		unavailable string
		wantGap     bool
	}{
		{"served", "", false},
		{"not served", ReasonNoCodeSandbox, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			repo, _ := codeRun()
			router := runRouter(t, repo, dimensionLibrary{}, &codeEnqueuer{unavailable: scenario.unavailable})
			response := call(t, router, http.MethodGet, "/eval_results/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", "")
			var body struct {
				Unavailable []capabilityGap `json:"unavailable"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if got := len(body.Unavailable) == 1; got != scenario.wantGap {
				t.Fatalf("gaps = %+v, want a gap: %v", body.Unavailable, scenario.wantGap)
			}
			if scenario.wantGap && !strings.Contains(body.Unavailable[0].Reason, "code sandbox") {
				t.Errorf("the gap does not say why: %+v", body.Unavailable[0])
			}
		})
	}
}

// A run's results carry the code only in the stored row; the wire never has it.
func TestRunResponsesNeverCarryAValidationScript(t *testing.T) {
	t.Parallel()

	repo, _ := codeRun()
	router := runRouter(t, repo, dimensionLibrary{}, &codeEnqueuer{})
	for _, path := range []string{"/eval_run/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", "/eval_results/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001"} {
		response := call(t, router, http.MethodGet, path, "")
		if strings.Contains(response.Body.String(), `"code":"result`) || strings.Contains(response.Body.String(), `Ref`) {
			t.Errorf("%s carries the validation script: %s", path, response.Body.String())
		}
	}
}
