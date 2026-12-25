package evaluation

import (
	"context"
	"errors"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// WithCodeExecutor lets the orchestrator score code dimensions. Concurrency
// bounds the validations running at once in this process across every run
// (DefaultCodeConcurrency when not positive); timeLimit bounds each one
// (DefaultCodeTimeLimit when not positive). Without an executor a run with a
// code dimension is refused at its start, and a case that reaches the
// orchestrator anyway gets an error that names why.
func (o *Orchestrator) WithCodeExecutor(executor CodeExecutor, concurrency int, timeLimit time.Duration) *Orchestrator {
	if concurrency <= 0 {
		concurrency = DefaultCodeConcurrency
	}
	if timeLimit <= 0 {
		timeLimit = DefaultCodeTimeLimit
	}
	o.code = executor
	o.codeSlots = make(chan struct{}, concurrency)
	o.codeTimeLimit = timeLimit
	return o
}

// CodeScoringUnavailable implements CodeScoring. It is safe on a nil
// orchestrator.
func (o *Orchestrator) CodeScoringUnavailable() string {
	if !SandboxServed() {
		return ReasonNoCodeSandbox
	}
	if o == nil || o.code == nil {
		return ReasonNoCodeRuntime
	}
	return ""
}

// errCodeAbandoned marks a validation the caller's context ended: a cancelled
// run stops its pending executions, and what they would have said is not
// stored.
var errCodeAbandoned = errors.New("the validation was abandoned because the run stopped")

// scoreCode scores one case on one code dimension.
//
// A FAILURE HERE IS A RESULT, NOT A RUN FAILURE. The code raised, timed out,
// returned something that is not a score, or the sandbox could not run it: the
// cell is stored as `error` with a registered reason, the other dimensions of
// the case still score, and the run goes on. Each case is one isolated
// execution in the sandbox, so nothing one case does reaches the next.
func (o *Orchestrator) scoreCode(
	ctx context.Context,
	ref RunRef,
	userID string,
	testCase DatasetCase,
	binding SnapshotBinding,
	dimension SnapshotDimension,
	output string,
	result RunResult,
) RunResult {
	outcome, execution, err := o.runCode(ctx, ref, userID, testCase, binding, dimension, output)
	if execution.ExecutionID != "" {
		result.Evidence["code_execution_id"] = execution.ExecutionID
	}
	if errors.Is(err, errCodeAbandoned) {
		result.Status = ResultStatusError
		result.Verdict = map[string]any{"error": err.Error()}
		return result
	}
	if outcome.Fault != "" {
		result.Status = ResultStatusError
		result.Verdict = map[string]any{"error": outcome.Message, "code": string(outcome.Fault)}
		if outcome.Detail != "" {
			result.Verdict["detail"] = outcome.Detail
		}
		if outcome.Stdout != "" {
			result.Verdict["stdout"] = outcome.Stdout
		}
		return result
	}

	native := outcome.Native
	normalized, ok := NormalizeScore(native, dimension.ScaleType, dimension.ScaleMin, dimension.ScaleMax, dimension.Polarity)
	if !ok {
		result.Status = ResultStatusError
		result.Verdict = map[string]any{
			"error": "the code's score could not be normalised against this dimension's scale",
			"code":  string(faults.EvaluationCodeResultInvalid),
			"score": native,
		}
		return result
	}
	result.Status = ResultStatusOK
	result.NativeScore = &native
	result.NormalizedScore = &normalized
	result.Verdict = map[string]any{"score": native}
	if outcome.Stdout != "" {
		result.Verdict["stdout"] = outcome.Stdout
	}
	if binding.Target != nil && binding.TargetOperator != "" {
		if met, decidable := EvaluateTargetMet(native, binding.TargetOperator, *binding.Target); decidable {
			result.TargetMet = &met
		}
	}
	return result
}

// runCode runs the validation and reads its report. It returns the outcome
// (a score or a typed fault) and the execution, and errCodeAbandoned when the
// caller's context ended first.
func (o *Orchestrator) runCode(
	ctx context.Context,
	ref RunRef,
	userID string,
	testCase DatasetCase,
	binding SnapshotBinding,
	dimension SnapshotDimension,
	output string,
) (CodeOutcome, CodeExecution, error) {
	if reason := o.CodeScoringUnavailable(); reason != "" {
		return codeFault(faults.EvaluationCodeSandboxUnavailable, reason, "", ""), CodeExecution{}, nil
	}
	if dimension.Code == "" {
		return codeFault(faults.EvaluationCodeResultMissing,
			"the dimension has no validation code", "", ""), CodeExecution{}, nil
	}
	actorID, convErr := objectids.ParseUserID(userID)
	if convErr != nil || !actorID.Valid() {
		return codeFault(faults.EvaluationCodeExecutionFailed,
			"the run has no recorded author, and the validation runs as its author", "", ""), CodeExecution{}, nil
	}
	data := CodeCaseData{Input: substitute(testCase.Input, testCase.Variables), Output: output, ExpectedOutput: testCase.ExpectedOutput}
	if _, err := CodeDataJSON(data); err != nil {
		return codeFault(faults.EvaluationCodeDataTooLarge,
			"the case's input, output and expected output are larger than a validation can receive", "", ""), CodeExecution{}, nil
	}

	// The slot is taken BEFORE the execution is admitted and released when it
	// settles, so a run cannot hold more than its share of the sandbox, and a
	// cancel while it waits for a slot stops the wait.
	select {
	case o.codeSlots <- struct{}{}:
		defer func() { <-o.codeSlots }()
	case <-ctx.Done():
		return CodeOutcome{}, CodeExecution{}, errCodeAbandoned
	}

	limit := o.codeTimeLimit
	if limit <= 0 {
		limit = DefaultCodeTimeLimit
	}
	execCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	execution, err := o.code.ExecuteCode(execCtx, CodeRequest{
		ProjectID: ref.ProjectID, RunID: ref.RunID, CaseID: testCase.ID, DimensionID: binding.DimensionID,
		ActorUserID: actorID, Code: dimension.Code, Data: data, TimeLimit: limit,
	})
	if ctx.Err() != nil {
		return CodeOutcome{}, execution, errCodeAbandoned
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded) || execution.TimedOut || execCtx.Err() != nil:
		// The limit is read from the execution's own context as well: the
		// sandbox's timer and this one run about together, and either one
		// firing first is the same fact.
		return codeFault(faults.EvaluationCodeTimeout,
			"the validation code did not finish within "+limit.String(), "", ""), execution, nil
	case errors.Is(err, ErrCodeSandboxUnavailable):
		return codeFault(faults.EvaluationCodeSandboxUnavailable, ReasonNoCodeSandbox, "", ""), execution, nil
	case err != nil:
		return codeFault(faults.EvaluationCodeExecutionFailed,
			"the code sandbox could not run the validation: "+boundText(err.Error(), 500), "", ""), execution, nil
	case execution.Failure != "":
		return codeFault(faults.EvaluationCodeExecutionFailed,
			"the code sandbox could not run the validation: "+boundText(execution.Failure, 500), "", ""), execution, nil
	}
	return ParseCodeResult(execution.Report, dimension), execution, nil
}
