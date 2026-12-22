package evaluation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
)

// THE CODE ENGINE (issue 4128).
//
// A dimension whose only engine is `code` is scored by running its validation
// script (Python) on each case. The script is NOT run in this process. It runs
// in the platform's own code sandbox, the one behind the `run_code` tool and
// the pipeline `code` node: the same supervisor, the same grants Main signs for
// the worker, the same limits, the same audit. What this file holds is the
// part that belongs to Main:
//
//   - the contract between the scorer and the sandbox (CodeExecutor);
//   - the data the script sees (as JSON, never as source text);
//   - the reading of what the script returned (ParseCodeResult), where a score
//     is a score only when it is a finite number or a boolean on the
//     dimension's scale, and anything else is an error of THAT case and
//     dimension with a named reason.
//
// THE NAMES THE SCRIPT SEES. `input` is the case input (its variables
// substituted), `output` is the agent's answer, `expected_output` is the
// case's expected answer, or None. The script sets `result`.
//
// A BOOLEAN result is a pass or a fail: True is the best end of the scale and
// False the worst. An INTEGER or a FLOAT is the score on the dimension's own
// scale. A number outside the scale is an error and is not clamped: a clamped
// 140 on a 0-100 scale would read as a perfect score nobody earned.

// Names of the variables the validation code sees.
const (
	CodeVarInput          = "input"
	CodeVarOutput         = "output"
	CodeVarExpectedOutput = "expected_output"
	CodeVarResult         = "result"
)

// Limits of one validation. They are Main's own, applied on top of the sandbox's.
const (
	// DefaultCodeTimeLimit bounds one execution, including its queueing in the
	// sandbox and the worker's start.
	DefaultCodeTimeLimit = 2 * time.Minute
	// DefaultCodeConcurrency is how many validations may run at once in this
	// process, across every run. Two keeps an evaluation from taking the
	// sandbox slots that chats using run_code need.
	DefaultCodeConcurrency = 2
	// MaxCodeCaseDataBytes bounds the JSON a validation receives. A larger case
	// is an error of the case, not a truncated input: a script that sees half an
	// answer scores something else.
	MaxCodeCaseDataBytes = 192 * 1024
	// MaxCodeReportBytes bounds the text read back from the sandbox.
	MaxCodeReportBytes = 32 * 1024
	// MaxCodeDiagnosticBytes bounds the stdout and the traceback kept in a
	// verdict, which people read.
	MaxCodeDiagnosticBytes = 4 * 1024
)

// CodeCaseData is what a validation sees. Its JSON is the only way the case
// reaches the code.
type CodeCaseData struct {
	Input          string  `json:"input"`
	Output         string  `json:"output"`
	ExpectedOutput *string `json:"expected_output"`
}

// CodeRequest is one validation of one case and one dimension.
type CodeRequest struct {
	ProjectID   string
	RunID       string
	CaseID      string
	DimensionID string
	// ActorUserID is the run's author: the identity the sandbox run signs.
	ActorUserID int
	// Code is the dimension's frozen validation script.
	Code string
	// Data is the case. It is sent as JSON.
	Data      CodeCaseData
	TimeLimit time.Duration
	// Admitted is called once the execution is admitted, so the case records
	// which sandbox execution scored it even if the process dies.
	Admitted func(ctx context.Context, executionID string)
}

// CodeExecution is what the sandbox answered.
type CodeExecution struct {
	ExecutionID string
	// Report is the text the validation wrapper printed: a JSON document
	// (CodeReport). Empty when the execution failed before printing it.
	Report string
	// Failure is the readable reason the execution itself failed: the sandbox
	// refused it, ended it at a limit, or could not start it.
	Failure string
	// TimedOut: the execution ended at its time limit.
	TimedOut bool
}

// CodeExecutor runs one validation in the code sandbox and returns when it
// settles. An implementation must stop the execution when ctx ends.
type CodeExecutor interface {
	ExecuteCode(ctx context.Context, request CodeRequest) (CodeExecution, error)
}

// CodeScoring is what the run start and the scorecard ask the orchestrator:
// is the code engine served, and if not why.
type CodeScoring interface {
	// CodeScoringUnavailable is "" when code dimensions can be scored, else the
	// reason they cannot.
	CodeScoringUnavailable() string
}

// Why code dimensions are not served. Every message names the deployment's
// fix, and both "sandbox" and "code engine" appear in each so a person reading
// a refusal sees which feature it is about.
const (
	// ReasonNoCodeSandbox is the reason a deployment with no code sandbox gives.
	ReasonNoCodeSandbox = "the code engine needs the code sandbox, and this deployment has none enabled: ask an administrator to enable the code sandbox, or score the dimension with the AI or human engine"
	// ReasonNoCodeRuntime is the reason a deployment with a sandbox but no
	// agent runtime gives.
	ReasonNoCodeRuntime = "the code engine runs its validation code in the code sandbox through the agent runtime, and this deployment has no agent runtime composed"
)

// ErrCodeSandboxUnavailable is the typed cause of a case scored on a
// deployment that lost its sandbox after the run started.
var ErrCodeSandboxUnavailable = errors.New(ReasonNoCodeSandbox)

// SandboxServed reports whether this deployment serves the code sandbox. A
// variable so a test can state it; the default is the capability the
// deployment recorded at boot (the same answer run_code is offered on).
var SandboxServed = internaltools.SandboxServed

// CodeReport is the document the validation wrapper prints. Main reads every
// field defensively: the document is produced by code running next to
// untrusted data, so it is bounded and validated, never trusted.
type CodeReport struct {
	// Status is "ok", "raised" (the code raised), "no_result" (the code set no
	// result) or "invalid" (the result is not a number or a boolean, or is not
	// finite).
	Status string `json:"status"`
	// Kind names the result's type when Status is "ok": bool, int or float.
	Kind string `json:"kind"`
	// Value is the result: a JSON boolean or number.
	Value json.RawMessage `json:"value"`
	// Detail names the problem for the other statuses: a traceback for
	// "raised", the type or the value for "invalid".
	Detail string `json:"detail"`
	// Stdout is what the code printed.
	Stdout string `json:"stdout"`
}

// CodeOutcome is the reading of one validation: a score, or the typed reason
// the case has none.
type CodeOutcome struct {
	// Native is the score on the dimension's scale. Set only when Fault is "".
	Native float64
	// Fault is the registered code of the reason the case has no score.
	Fault faults.Code
	// Message is the sentence people read.
	Message string
	// Stdout is the bounded text the code printed.
	Stdout string
	// Detail is the bounded traceback or value text.
	Detail string
}

// boundText cuts text to at most limit bytes on a rune boundary and says so.
func boundText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "\n[cut: " + fmt.Sprint(len(text)-cut) + " more bytes]"
}

// ParseCodeResult reads the report a validation printed against the
// dimension's scale and return contract.
//
// THE TABLE. A bool is a pass (the best end of the scale) or a fail (the worst
// end). A number is the score and must lie on the scale (min <= n <= max); an
// integer and a float are the same. Under the `bool` return contract the only
// numbers accepted are 0 and 1, read as False and True. Everything else, and a
// missing result, is an error of the case.
func ParseCodeResult(report string, dimension SnapshotDimension) CodeOutcome {
	if strings.TrimSpace(report) == "" {
		return codeFault(faults.EvaluationCodeResultMissing,
			"the validation code produced no report, so no result was read", "", "")
	}
	if len(report) > MaxCodeReportBytes {
		return codeFault(faults.EvaluationCodeResultInvalid,
			"the validation report is larger than the limit and was not read", "", "")
	}
	var parsed CodeReport
	decoder := json.NewDecoder(strings.NewReader(report))
	decoder.UseNumber()
	if err := decoder.Decode(&parsed); err != nil {
		return codeFault(faults.EvaluationCodeResultInvalid,
			"the validation code's report could not be read as a result", "", "")
	}
	stdout := boundText(parsed.Stdout, MaxCodeDiagnosticBytes)
	detail := boundText(parsed.Detail, MaxCodeDiagnosticBytes)

	switch parsed.Status {
	case "raised":
		out := codeFault(faults.EvaluationCodeRaised, "the validation code raised an error", stdout, detail)
		return out
	case "no_result":
		return codeFault(faults.EvaluationCodeResultMissing,
			"the validation code did not set `result`", stdout, detail)
	case "invalid":
		return codeFault(faults.EvaluationCodeResultInvalid,
			"the validation code's `result` is not a number or a boolean, or is not finite: "+detail, stdout, "")
	case "ok":
	default:
		return codeFault(faults.EvaluationCodeResultInvalid,
			"the validation code's report has an unknown status", stdout, "")
	}

	native, fault := resultToNative(parsed, dimension)
	if fault != nil {
		fault.Stdout = stdout
		return *fault
	}
	return CodeOutcome{Native: native, Stdout: stdout}
}

func codeFault(code faults.Code, message, stdout, detail string) CodeOutcome {
	return CodeOutcome{Fault: code, Message: message, Stdout: stdout, Detail: detail}
}

func resultToNative(parsed CodeReport, dimension SnapshotDimension) (float64, *CodeOutcome) {
	contract := dimension.ReturnContract
	if contract == "" {
		contract = ReturnContractBool
	}
	best, worst := dimension.ScaleMax, dimension.ScaleMin
	if dimension.Polarity == PolarityLowerBetter {
		best, worst = dimension.ScaleMin, dimension.ScaleMax
	}

	switch strings.TrimSpace(string(parsed.Value)) {
	case "true":
		return best, nil
	case "false":
		return worst, nil
	}
	if parsed.Kind != "int" && parsed.Kind != "float" {
		out := codeFault(faults.EvaluationCodeResultInvalid,
			"the validation code's `result` is not a number or a boolean", "", "")
		return 0, &out
	}
	number, err := json.Number(strings.TrimSpace(string(parsed.Value))).Float64()
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		out := codeFault(faults.EvaluationCodeResultInvalid,
			"the validation code's `result` is not a finite number", "", "")
		return 0, &out
	}
	if contract == ReturnContractBool {
		switch number {
		case 1:
			return best, nil
		case 0:
			return worst, nil
		}
		out := codeFault(faults.EvaluationCodeResultInvalid,
			fmt.Sprintf("the dimension returns a boolean (pass or fail), and the code's `result` is the number %s", formatNumber(number)), "", "")
		return 0, &out
	}
	if number < dimension.ScaleMin || number > dimension.ScaleMax {
		out := codeFault(faults.EvaluationCodeResultOutOfScale,
			fmt.Sprintf("the code's `result` %s is outside the dimension's scale %s to %s, and was not clamped",
				formatNumber(number), formatNumber(dimension.ScaleMin), formatNumber(dimension.ScaleMax)), "", "")
		return 0, &out
	}
	return number, nil
}

func formatNumber(value float64) string {
	return json.Number(fmt.Sprintf("%g", value)).String()
}

// CodeDataJSON encodes the case as the JSON a validation reads. A case larger
// than MaxCodeCaseDataBytes is refused.
func CodeDataJSON(data CodeCaseData) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(data); err != nil {
		return "", err
	}
	encoded := strings.TrimSuffix(buffer.String(), "\n")
	if len(encoded) > MaxCodeCaseDataBytes {
		return "", errCodeDataTooLarge
	}
	return encoded, nil
}

var errCodeDataTooLarge = errors.New("the case's input, output and expected output are larger than a validation can receive")

// codeWrapper is the fixed program the sandbox runs. The dimension's code is
// the only variable part and enters as ONE string literal; the case enters
// as JSON through the pipeline's input and is parsed with json.loads. Nothing
// here is built from case text.
//
// The wrapper keeps references to what it needs before the author's code runs,
// so the code cannot change how the report is built by rebinding a module
// attribute. The report is also validated by Main, so a forged one scores only
// what the author could set anyway.
const codeWrapperHead = `import json as _json, io as _io, sys as _sys, math as _math, traceback as _tb, contextlib as _cl
_dumps, _loads, _isinst, _fin = _json.dumps, _json.loads, isinstance, _math.isfinite
_compile, _exec, _format = compile, exec, _tb.format_exc
_bool, _int, _float, _str, _type = bool, int, float, str, type
_LIMIT = 4096
_SOURCE = `

const codeWrapperTail = `
def _cut(text):
    text = text if _isinst(text, _str) else _str(text)
    return text if len(text) <= _LIMIT else text[:_LIMIT] + '\n[cut]'
def _run():
    data = _loads(elitea_state['input'])
    scope = {'__name__': '__validation__', 'input': data['input'], 'output': data['output'], 'expected_output': data['expected_output']}
    sink = _io.StringIO()
    try:
        program = _compile(_SOURCE, '<validation>', 'exec')
        with _cl.redirect_stdout(sink), _cl.redirect_stderr(sink):
            _exec(program, scope)
    except BaseException:
        return {'status': 'raised', 'detail': _cut(_format()), 'stdout': _cut(sink.getvalue())}
    out = _cut(sink.getvalue())
    if 'result' not in scope:
        return {'status': 'no_result', 'stdout': out}
    value = scope['result']
    if _isinst(value, _bool):
        return {'status': 'ok', 'kind': 'bool', 'value': value, 'stdout': out}
    if _isinst(value, _int):
        if abs(value) >= 2 ** 53:
            return {'status': 'invalid', 'detail': 'an integer too large to be exact: ' + _cut(_str(value)), 'stdout': out}
        return {'status': 'ok', 'kind': 'int', 'value': value, 'stdout': out}
    if _isinst(value, _float):
        if not _fin(value):
            return {'status': 'invalid', 'detail': 'not a finite number (' + _str(value) + ')', 'stdout': out}
        return {'status': 'ok', 'kind': 'float', 'value': value, 'stdout': out}
    return {'status': 'invalid', 'detail': 'the type ' + _cut(_type(value).__name__), 'stdout': out}
_dumps(_run(), allow_nan=False)
`

// CodeScorerSource builds the Python program for a dimension's code.
func CodeScorerSource(code string) (string, error) {
	literal, err := json.Marshal(code)
	if err != nil {
		return "", err
	}
	// A JSON string is a valid Python string literal, with one exception: the
	// line separators JSON leaves raw. They are escaped so the literal stays on
	// one line.
	text := strings.NewReplacer("\u2028", `\u2028`, "\u2029", `\u2029`).Replace(string(literal))
	return codeWrapperHead + text + codeWrapperTail, nil
}

// CodeScorerDigest identifies the program for a dimension's code, so a stored
// scorer is reused while the code is unchanged and replaced when it changes.
func CodeScorerDigest(code string) (string, error) {
	source, err := CodeScorerSource(code)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:]), nil
}
