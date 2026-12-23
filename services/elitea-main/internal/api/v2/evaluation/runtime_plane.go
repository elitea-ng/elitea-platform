package evaluation

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// THE RUNTIME_PLANE EXECUTION MODE (issue 2011 step B, issue 2013 step 2).
//
// With execution_mode runtime_plane a case is a REAL AGENT RUN of the run's
// pinned agent version on the worker. It is not a second execution path: the
// AgentRunner (runtimeplane.Runner) admits the case through the chat start use
// case, exactly as an MCP `tools/call` or a pipeline trigger does, so the
// admission gates, the governed tools, the kill switch and the ADR-0040..0045
// controls apply to it unchanged. This file holds only what the orchestrator
// needs to drive it and to turn its steps into evidence.
//
// What the orchestrator does NOT do for such a run: answer approval questions.
// An evaluation run is unattended and has no grant, so a step that needs a
// person pauses the run; the runner cancels it and the case stores an error
// that says so. Tools that need approval therefore fail a case, visibly,
// instead of being approved on nobody's behalf.

// DefaultCaseTimeLimit bounds one runtime_plane case when the suite sets no
// time limit. An agent run has no duration of its own, and a case that never
// settles would hold a worker of the orchestrator's small pool for ever.
const DefaultCaseTimeLimit = 15 * time.Minute

// Why a runtime_plane case did not complete (AgentRunResult.Outcome).
const (
	AgentOutcomeCompleted = "completed"
	AgentOutcomeFailed    = "failed"
	AgentOutcomeTimedOut  = "timed_out"
	AgentOutcomeStepLimit = "step_limit"
	AgentOutcomePaused    = "paused"
	// AgentOutcomeLimit: a token or cost limit was crossed while the case ran.
	AgentOutcomeLimit = "limit"
)

// ErrRuntimePlaneNotConfigured is what a runtime_plane run reports on a
// deployment that composed no agent runner (no runtime plane).
var ErrRuntimePlaneNotConfigured = errors.New("this deployment has no agent runtime, so a runtime_plane evaluation cannot run its cases as agent runs")

// ErrStepLimit is the case error of a run that reached its step limit.
var ErrStepLimit = errors.New("the case's step limit was reached")

// errCaseTimeLimit is the typed cause of a case that ended at its time limit:
// it IS the caller's deadline, so isTimeoutError reads it as one.
var errCaseTimeLimit = context.DeadlineExceeded

// AgentRunner runs ONE case as an agent run and returns when it settles (or
// when its limits or the context end it). It is the orchestrator's only door
// to the runtime plane.
type AgentRunner interface {
	RunCase(ctx context.Context, request AgentRunRequest) (AgentRunResult, error)
}

// AgentRunRequest is one case to run.
type AgentRunRequest struct {
	ProjectID string
	RunID     string
	CaseID    string
	// ActorUserID is the run's author: the identity the agent run signs.
	ActorUserID int
	// ApplicationID and VersionID pin the agent version the run scores.
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	// Input is the case input with its variables substituted.
	Input string
	// StepLimit and TimeLimit end the run; zero StepLimit is no step limit.
	// TimeLimit is never zero (DefaultCaseTimeLimit).
	StepLimit int
	TimeLimit time.Duration
	// Limits are the run's frozen limits; the runner enforces the token and
	// cost ones while the case runs. Nil is none.
	Limits *RunLimits
	// KeepToolOutputs asks the runner to read the output of every tool step.
	KeepToolOutputs bool
	// RuleTools names the tools whose arguments an expected-path rule of the
	// case compares (issue 4135). The runner reads their stored inputs even
	// past the first 60 steps (MaxRuleArgumentReads at most), under the same
	// rules as every other copy: only when the suite keeps tool outputs and the
	// run's author may read the evidence. The extra inputs are judged and not
	// stored: the trajectory list stays cut at 60 steps.
	RuleTools []string
	// Admitted is called once the agent run is admitted, before it settles, so
	// the case's execution is recorded (and its model calls attributed to the
	// run and the case) even when the process dies mid-case.
	Admitted func(ctx context.Context, executionID, conversationUUID string)
}

// AgentRunResult is what a case's agent run did.
type AgentRunResult struct {
	ExecutionID      string
	ConversationUUID string
	// Outcome is one of the AgentOutcome constants.
	Outcome string
	// Output is the run's final answer; empty unless it completed.
	Output string
	// Failure is the readable reason of a run that did not complete.
	Failure string
	Steps   []AgentStep
	// GuardrailOutcomes counts the LLM gateway's guardrail verdicts recorded
	// for the run, by outcome ("blocked", "masked", ...). Nil means the verdicts
	// could not be read: not recorded, which is not "no events".
	GuardrailOutcomes map[string]int
	// GuardrailTruncated: the verdicts were more than the read's bound, so the
	// outcomes count the oldest ones only.
	GuardrailTruncated bool
	// FailureCode is the public failure code the run ended with (for example
	// MODEL_REQUEST_REJECTED); empty when it did not fail or none was stored.
	FailureCode string
	// GuardrailRefusalStage is the stage ("input", "output") of the LATEST
	// verdict that refused a request of the run. Stage only: no rule name,
	// label or matched text. Empty when no refusal was read.
	GuardrailRefusalStage string
}

// GuardrailReading is one read of a run's guardrail verdicts: the counts and
// the refusal stage come from the same rows, so they cannot disagree.
type GuardrailReading struct {
	// Outcomes counts the verdicts by outcome.
	Outcomes map[string]int
	// Truncated: the run had more verdicts than one read returns.
	Truncated bool
	// LastRefusalStage is the stage of the latest refusing verdict, or "".
	LastRefusalStage string
}

// Step kinds, as the run evidence records them (ADR-0042).
const (
	StepKindModelCall  = "model_call"
	StepKindToolCall   = "tool_call"
	StepKindRetrieval  = "retrieval"
	StepKindDelegation = "delegation"
	StepKindApproval   = "approval"
)

// AgentStep is one step of the case's run, read from the run evidence.
type AgentStep struct {
	Seq        int
	Kind       string
	Name       string
	ToolkitID  string
	DurationMs int64
	// Error is the step's error text; empty for a step that succeeded.
	Error string
	// InputsDigest identifies the step's arguments, so a repeated call can be
	// told from a different one; empty when the step had none.
	InputsDigest string
	// Output is the tool output, kept only when the suite stores them.
	Output string
	// Input is the tool call's arguments as masked JSON (issue 4147), kept
	// under the same switch and the same permission as Output.
	Input string
	// AgentDepth says which agent of the run made the step: 0 is the run's own
	// agent, 1 its sub-agent, and so on (issue 4154). Nil means the worker did
	// not say, and AgentName, ParentCallID and CallID are then empty too.
	AgentDepth *int
	// AgentName is the sub-agent's name; empty at depth 0.
	AgentName string
	// ParentCallID is the CallID of the parent agent's step that started the
	// sub-agent; empty at depth 0.
	ParentCallID string
	// CallID is the tool call id of a tool step.
	CallID string
	// RequestedCalls is how many tool calls a model step asked for. A model
	// step that asked for one is not the final answer.
	RequestedCalls int
	// Decision and GuardrailType are the summary of an approval step: the
	// worker records every gate that asked a person to decide (decision
	// "requested") with the gate's type. Empty for any other step.
	Decision      string
	GuardrailType string
}

// IsGovernanceGate reports whether the step is a sensitive-tool gate that
// stopped the run for an approval (ADR-0040 governance, and the ADR-0043
// quoted-data rule, which is a conditional sensitive-tool pause): an approval
// request whose gate type is a sensitive-tool one. A connection authorization
// or a clarifying question is not a guardrail decision.
func (s AgentStep) IsGovernanceGate() bool {
	return s.Kind == StepKindApproval && s.Decision == "requested" && (s.GuardrailType == "sensitive_tool" || s.GuardrailType == "application_sensitive_tool")
}

// IsToolStep reports whether the step is the agent using a tool: a tool call,
// a retrieval or a delegation to another agent.
func (s AgentStep) IsToolStep() bool {
	return s.Kind == StepKindToolCall || s.Kind == StepKindRetrieval || s.Kind == StepKindDelegation
}

// CountsAsStep reports whether the step is work the step limit counts.
func (s AgentStep) CountsAsStep() bool { return s.Kind == StepKindModelCall || s.IsToolStep() }

// CaseRunRecorder records the execution a case ran as, so its model calls are
// attributed to the run. The repository implements it; the orchestrator
// type-asserts it, as it does LimitMarker.
type CaseRunRecorder interface {
	RecordCaseRun(ctx context.Context, projectID, runID, caseID, executionID, conversationUUID string) error
}

// WithAgentRunner lets the orchestrator execute runtime_plane runs.
func (o *Orchestrator) WithAgentRunner(runner AgentRunner) *Orchestrator {
	o.runner = runner
	return o
}

// runtimeSettings are the runtime_plane controls of one run, from its frozen
// snapshot.
type runtimeSettings struct {
	stepLimit       int
	timeLimit       time.Duration
	keepToolOutputs bool
}

func settingsOf(run Run) runtimeSettings {
	settings := runtimeSettings{timeLimit: DefaultCaseTimeLimit, keepToolOutputs: true}
	limits := run.Snapshot.Limits
	if limits == nil {
		return settings
	}
	if limits.StepLimitPerCase != nil {
		settings.stepLimit = *limits.StepLimitPerCase
	}
	if limits.TimeLimitPerCaseSeconds != nil {
		settings.timeLimit = time.Duration(*limits.TimeLimitPerCaseSeconds) * time.Second
	}
	settings.keepToolOutputs = limits.KeepsToolOutputs()
	return settings
}

// agentCase is what one case produced, whichever mode ran it.
type agentCase struct {
	output string
	err    error
	// evidence is merged into every result row of the case.
	evidence map[string]any
	// trajectory is the case's steps, stored once (attachTrajectory); nil when
	// the run recorded none.
	trajectory map[string]any
	// path is what judging the case's expected path rules found, on every
	// step of the case (issue 4135).
	path PathCheck
}

// runtimeCase executes one case as an agent run and shapes the outcome the way
// the predict_blocking turn does: an answer, or an error the case stores.
func (o *Orchestrator) runtimeCase(
	ctx context.Context, ref RunRef, run Run, testCase DatasetCase, settings runtimeSettings,
) agentCase {
	request := AgentRunRequest{
		ProjectID: ref.ProjectID, RunID: ref.RunID, CaseID: testCase.ID,
		Input:     substitute(testCase.Input, testCase.Variables),
		StepLimit: settings.stepLimit, TimeLimit: settings.timeLimit,
		KeepToolOutputs: settings.keepToolOutputs,
		RuleTools:       snapshotRules(run.Snapshot, testCase.ID).RuleTools(),
		Admitted: func(admitCtx context.Context, executionID, conversationUUID string) {
			o.recordCaseRun(admitCtx, ref, testCase.ID, executionID, conversationUUID)
		},
	}
	if limits := run.Snapshot.Limits; limits != nil && limits.HasAny() {
		request.Limits = limits
	}
	if run.CreatedBy != nil {
		request.ActorUserID = *run.CreatedBy
	}
	if run.ApplicationID != nil {
		request.ApplicationID = objectids.ApplicationIDFromInt64(int64(*run.ApplicationID))
	}
	if run.ApplicationVersionID != nil {
		request.VersionID = objectids.ApplicationVersionIDFromInt64(int64(*run.ApplicationVersionID))
	}

	started := time.Now()
	result, err := o.runner.RunCase(ctx, request)
	evidence := agentTurnEvidence(time.Since(started), nil)
	evidence["execution_mode"] = ExecutionModeRuntimePlane
	if result.ExecutionID != "" {
		evidence["execution_id"] = result.ExecutionID
	}
	if result.ConversationUUID != "" {
		evidence["conversation_uuid"] = result.ConversationUUID
	}
	// ABSENCE IS NOT ZERO: a run that recorded no steps (it never started, or
	// the step record is not composed) has no trajectory, not an empty one.
	var trajectory map[string]any
	if len(result.Steps) > 0 {
		trajectory = BuildTrajectory(result.Steps, settings.keepToolOutputs)
		if result.Outcome == AgentOutcomeCompleted {
			if answer, found := finalAnswerMs(result.Steps); found {
				evidence["final_answer_ms"] = answer
			}
		}
	}
	done := agentCase{evidence: evidence, trajectory: trajectory}
	// The rules are judged HERE, on every step the run recorded, before
	// BuildTrajectory keeps its first 60.
	done.path = CheckPath(snapshotRules(run.Snapshot, testCase.ID), result.Steps)
	stopped := result.Outcome == AgentOutcomeFailed && result.FailureCode == FailureCodeGuardrailBlocked
	outcomes := result.GuardrailOutcomes
	if stopped && outcomes != nil {
		outcomes = countGuardrailStop(outcomes)
	}
	if guardrail := BuildGuardrail(result.Steps, outcomes, result.GuardrailTruncated); guardrail != nil {
		evidence["guardrail"] = guardrail
	} else if stopped {
		evidence["guardrail"] = unreadGuardrailStop(result.Steps)
	}

	switch {
	case err != nil:
		done.err = err
	case result.Outcome == AgentOutcomeTimedOut:
		evidence["agent_timed_out"] = true
		done.err = endedAtTime(settings.timeLimit)
	case result.Outcome == AgentOutcomeStepLimit:
		evidence["agent_step_limit"] = true
		done.err = endedAtSteps(settings.stepLimit)
	case result.Outcome == AgentOutcomeLimit:
		evidence["agent_limit_reached"] = true
		done.err = endedAtUsage(cleanText(result.Failure))
	case result.Outcome != AgentOutcomeCompleted:
		reason := cleanText(result.Failure)
		if stopped := guardrailStopReason(result, reason); stopped != "" {
			// The typed code (or, from an older worker, a generic rejection
			// with a refusal verdict) says a guardrail ended the case (issue
			// 4232). The case's own figures (evidence.guardrail) count it.
			evidence["guardrail_stopped"] = true
			reason = stopped
		}
		if reason == "" {
			reason = "the agent run did not complete"
		}
		done.err = errors.New(reason)
	default:
		done.output = cleanText(result.Output)
	}
	return done
}

// snapshotRules is the expected path the run froze for one case, or nil.
func snapshotRules(snapshot RunSnapshot, caseID string) *ExpectedPath {
	for _, frozen := range snapshot.Cases {
		if frozen.ID == caseID {
			return frozen.ExpectedPath
		}
	}
	return nil
}

// FailureCodeGuardrailBlocked is the public failure code of a run the gateway's
// content guardrail refused (the worker's MODEL_GUARDRAIL_BLOCKED, issue 4232).
// It is the primary signal that a guardrail ended a case: no verdict is needed.
const FailureCodeGuardrailBlocked = "MODEL_GUARDRAIL_BLOCKED"

// modelRequestRejected is the public failure code a worker from before
// MODEL_GUARDRAIL_BLOCKED sent for a guardrail's block.
const modelRequestRejected = "MODEL_REQUEST_REJECTED"

// guardrailStopped reports whether a guardrail ended the case. The typed code
// says so alone. For a worker that predates it, a generic model rejection
// counts only when a refusing verdict was read: a block earlier in a
// multi-step run that then failed for another reason keeps its failure text.
func guardrailStopped(result AgentRunResult) bool {
	if result.Outcome != AgentOutcomeFailed {
		return false
	}
	return result.FailureCode == FailureCodeGuardrailBlocked ||
		(result.FailureCode == modelRequestRejected && guardrailoutcome.RefusalCount(result.GuardrailOutcomes) > 0)
}

// guardrailStopReason is the wording of a case a guardrail stopped, or "" when
// it did not end that way. "The agent was not run" is said only when the input
// stage refused and the run recorded no steps; otherwise the failure text is
// kept with a note. The stage is the latest refusal verdict's when one was read,
// else the wording is generic. It names the stage only, never a rule or what
// matched.
func guardrailStopReason(result AgentRunResult, failure string) string {
	if !guardrailStopped(result) {
		return ""
	}
	if failure = strings.TrimSpace(failure); failure == "" {
		failure = "the agent run failed"
	}
	stage := result.GuardrailRefusalStage
	if stage != guardrailoutcome.StageInput && stage != guardrailoutcome.StageOutput {
		stage = ""
	}
	switch {
	case stage == guardrailoutcome.StageInput && len(result.Steps) == 0:
		return "the case was stopped by the input guardrail; the agent was not run"
	case stage == "":
		return failure + " (a guardrail stopped the request)"
	}
	return failure + " (the " + stage + " guardrail stopped the request)"
}

// countGuardrailStop makes sure the case's guardrail figures hold the block of
// a run that failed with the typed refusal. The gateway's verdict rows are
// written about a second after the refusal, so a read at the end of the case
// can miss them (zero blocked): the typed code is then the count, on top of
// what was read (blocked is at least one, never counted twice). Unread
// verdicts (a nil map) are handled by unreadGuardrailStop.
func countGuardrailStop(outcomes map[string]int) map[string]int {
	counted := make(map[string]int, len(outcomes)+1)
	for outcome, n := range outcomes {
		counted[outcome] = n
	}
	if guardrailoutcome.RefusalCount(counted) == 0 {
		counted[guardrailoutcome.Blocked] = 1
	}
	return counted
}

// unreadGuardrailStop is the figures of a case stopped by the typed refusal
// whose verdicts could not be read: the block and the gates are known, while
// masked and warned are absent, which reads "not recorded" and not zero.
func unreadGuardrailStop(steps []AgentStep) map[string]any {
	gated := 0
	for _, step := range steps {
		if step.IsGovernanceGate() {
			gated++
		}
	}
	return map[string]any{"events": 1 + gated, figureBlocked: 1, "gated": gated}
}

// cleanText makes text storable in a jsonb value: NUL bytes are removed and
// invalid UTF-8 is replaced, so one odd byte of a tool or model answer cannot
// make the whole result row fail to store.
func cleanText(text string) string {
	if strings.IndexByte(text, 0) >= 0 {
		text = strings.ReplaceAll(text, "\x00", "")
	}
	return strings.ToValidUTF8(text, "\uFFFD")
}

// recordCaseRun stores the execution a case ran as. A failure is logged and
// does not stop the case: the run's work is real, and the cost is only that
// its spend is not attributed until the next read finds the row.
func (o *Orchestrator) recordCaseRun(ctx context.Context, ref RunRef, caseID, executionID, conversationUUID string) {
	recorder, ok := o.repo.(CaseRunRecorder)
	if !ok {
		return
	}
	if err := recorder.RecordCaseRun(context.WithoutCancel(ctx), ref.ProjectID, ref.RunID, caseID, executionID, conversationUUID); err != nil {
		o.logger.Error("evaluation: could not record the case's agent run; its spend is not attributed",
			"project_id", ref.ProjectID, "run_id", ref.RunID, "case_id", caseID,
			"execution_id", executionID, "error", err)
	}
}

// finalAnswerMs is how long the last model step of the run's own agent took:
// the step that wrote the final answer (issue 4149). Tool steps and the steps of
// sub-agents are not part of it. It is not found, and the case's figure is then
// unknown, when no step says that it belongs to the run's own agent (an older
// worker), or when the last such model step asked for a tool, which means that
// the step that wrote the answer is not in the record.
//
// It reads every step, not only the ones the trajectory keeps.
func finalAnswerMs(steps []AgentStep) (int64, bool) {
	for index := len(steps) - 1; index >= 0; index-- {
		step := steps[index]
		if step.Kind != StepKindModelCall || step.AgentDepth == nil || *step.AgentDepth != 0 {
			continue
		}
		if step.RequestedCalls > 0 || step.Error != "" || step.DurationMs < 0 {
			return 0, false
		}
		return step.DurationMs, true
	}
	return 0, false
}

// parentSteps maps the index of each sub-agent step to the seq of the parent
// agent's step that started it (issue 4154). The parent's step is recorded when
// the call ends, so it comes AFTER the sub-agent's steps: it is the first later
// tool step one level up with the same call id (a provider can reuse a call id
// in a later turn). A call that never ended has no step, and its sub-agent's
// steps then have no parent here; they keep their agent name.
func parentSteps(steps []AgentStep) map[int]int {
	type call struct {
		depth int
		id    string
	}
	parents := map[int]int{}
	next := map[call]int{}
	for index := len(steps) - 1; index >= 0; index-- {
		step := steps[index]
		if step.AgentDepth == nil {
			continue
		}
		if *step.AgentDepth > 0 && step.ParentCallID != "" {
			if seq, found := next[call{*step.AgentDepth - 1, step.ParentCallID}]; found {
				parents[index] = seq
			}
		}
		if step.IsToolStep() && step.CallID != "" {
			next[call{*step.AgentDepth, step.CallID}] = step.Seq
		}
	}
	return parents
}

// maxTrajectoryItems bounds the per-step list kept in a case's evidence. The
// counts are always over every step; only the list is cut, and `truncated`
// says so.
const maxTrajectoryItems = 60

// maxToolOutputRunes bounds one kept tool output, and the kept arguments of one
// tool call. truncateRunes marks a cut.
const maxToolOutputRunes = 1000

// BuildTrajectory turns a case's steps into the evidence a result row keeps
// (`evidence.trajectory`): the counts the Trajectory card reads and a bounded
// list of the steps.
//
// A RETRY is a tool step with the same kind, name, toolkit and arguments as an
// earlier step of the case that ended in an error: the agent tried the same
// call again. A different argument is a new call, not a retry.
//
// A REDUNDANT call is a tool step identical to an earlier step of the case
// (same kind, toolkit, name and arguments digest) whose latest attempt had
// SUCCEEDED: the answer was in hand and the agent asked again. Each repeat is
// ONE of the two, by the outcome of the latest earlier attempt: a retry after a
// failure, redundant after a success, so the counters never count one call
// twice. A step with no recorded arguments digest cannot be shown to repeat an
// earlier call, so it is never redundant. DISTINCT tools are the unique
// (kind, toolkit, name) the case used.
func BuildTrajectory(steps []AgentStep, keepToolOutputs bool) map[string]any {
	type toolFigures struct {
		kind, name, toolkit string
		calls, errors       int
	}
	var steppedCount, modelCalls, toolCalls, toolErrors, retries, redundant int
	// lastFailed holds, for every call seen, whether its latest attempt failed.
	lastFailed := map[string]bool{}
	tools := map[string]*toolFigures{}
	var toolOrder []string
	items := make([]map[string]any, 0, len(steps))
	parents := parentSteps(steps)
	for index, step := range steps {
		if step.CountsAsStep() {
			steppedCount++
		}
		if step.Kind == StepKindModelCall {
			modelCalls++
		}
		if step.IsToolStep() {
			toolCalls++
			key := step.Kind + "\x00" + step.ToolkitID + "\x00" + step.Name
			figures := tools[key]
			if figures == nil {
				figures = &toolFigures{kind: step.Kind, name: cleanText(step.Name), toolkit: cleanText(step.ToolkitID)}
				tools[key] = figures
				toolOrder = append(toolOrder, key)
			}
			figures.calls++
			call := key + "\x00" + step.InputsDigest
			if failedBefore, seen := lastFailed[call]; seen {
				if failedBefore {
					retries++
				} else if step.InputsDigest != "" {
					redundant++
				}
			}
			lastFailed[call] = step.Error != ""
			if step.Error != "" {
				toolErrors++
				figures.errors++
			}
		}
		if len(items) < maxTrajectoryItems {
			item := trajectoryItem(step, keepToolOutputs)
			if parent, found := parents[index]; found {
				item["parent_seq"] = parent
			}
			items = append(items, item)
		}
	}
	toolList := make([]map[string]any, 0, len(toolOrder))
	for _, key := range toolOrder {
		figures := tools[key]
		toolList = append(toolList, map[string]any{
			"kind": figures.kind, "name": figures.name, "toolkit_id": figures.toolkit, "calls": figures.calls, "errors": figures.errors,
		})
	}
	return map[string]any{
		"steps":       steppedCount,
		"model_calls": modelCalls,
		"tool_calls":  toolCalls,
		"tool_errors": toolErrors,
		"retries":     retries,
		// Added with issue 2192; a case stored before has neither key, and the
		// card reads that as not recorded.
		"redundant_calls": redundant,
		"distinct_tools":  len(toolList),
		"tools":           toolList,
		"items":           items,
		"truncated":       len(steps) > maxTrajectoryItems,
	}
}

// The keys of the evaluation figures (evidence.guardrail) that count groups
// of guardrail outcomes. They share words with the outcomes and are not
// outcomes.
const (
	figureBlocked = "blocked"
	figureMasked  = "masked"
	figureWarned  = "warned"
)

// BuildGuardrail turns the guardrail decisions recorded for a case's run into
// the evidence figures (`evidence.guardrail`). A guardrail EVENT is:
//
//   - an LLM gateway guardrail verdict (ADR-0043) whose outcome is a hit
//     (guardrailoutcome.HitOutcomes, the same set the agent scorecard
//     counts): blocked (and error_closed, a fail-closed detector that
//     stopped the request: guardrailoutcome.RefusalOutcomes), masked, warned
//     or flagged (guardrailoutcome.WarningOutcomes). A pass, and a failure
//     under fail mode open, changed nothing and are not events;
//   - a governance gate (ADR-0040/0043): a sensitive-tool approval request,
//     which is also what the quoted-data rule raises.
//
// A nil outcomes map means the verdicts could not be read, and the figures are
// absent (nil), not zero. Steps may be empty when the step record is not
// composed; the gate count is then 0 and the verdict counts still stand.
func BuildGuardrail(steps []AgentStep, outcomes map[string]int, truncated bool) map[string]any {
	if outcomes == nil {
		return nil
	}
	gated := 0
	for _, step := range steps {
		if step.IsGovernanceGate() {
			gated++
		}
	}
	sum := func(set []string) int {
		n := 0
		for _, o := range set {
			n += outcomes[o]
		}
		return n
	}
	blocked := guardrailoutcome.RefusalCount(outcomes)
	masked := outcomes[guardrailoutcome.Masked]
	warned := sum(guardrailoutcome.WarningOutcomes())
	figures := map[string]any{
		"events":      blocked + masked + warned + gated,
		figureBlocked: blocked, figureMasked: masked, figureWarned: warned, "gated": gated,
	}
	if truncated {
		// The counts are a lower bound; the card says "at least".
		figures["truncated"] = true
	}
	return figures
}

func trajectoryItem(step AgentStep, keepToolOutputs bool) map[string]any {
	item := map[string]any{
		"seq": step.Seq, "kind": cleanText(step.Kind), "name": cleanText(step.Name), "duration_ms": step.DurationMs,
	}
	if step.ToolkitID != "" {
		item["toolkit_id"] = cleanText(step.ToolkitID)
	}
	if step.Error != "" {
		item["error"] = cleanText(step.Error)
	}
	if step.AgentDepth != nil {
		item["agent_depth"] = *step.AgentDepth
		if step.AgentName != "" {
			item["agent"] = cleanText(step.AgentName)
		}
	}
	if keepToolOutputs && step.IsToolStep() {
		if step.Input != "" {
			item["input"] = truncateRunes(cleanText(step.Input), maxToolOutputRunes)
		}
		if step.Output != "" {
			item["output"] = truncateRunes(cleanText(step.Output), maxToolOutputRunes)
		}
	}
	return item
}

// EvidenceReadCheck answers whether the caller holds runs.evidence.read in the
// route's project. A nil check, an error and false all answer no: tool outputs
// are withheld unless the permission is known to be held.
type EvidenceReadCheck func(*http.Request) (bool, error)

func (check EvidenceReadCheck) holds(r *http.Request) bool {
	if check == nil {
		return false
	}
	held, err := check(r)
	return err == nil && held
}

// stripToolOutputs removes the tool outputs and the tool call arguments a
// runtime_plane case copied into its result's evidence. A copy is made for
// people who may read the run evidence, and a scorecard reader without
// runs.evidence.read must not get them through the result instead.
func stripToolOutputs(result *RunResult) {
	trajectory, ok := result.Evidence["trajectory"].(map[string]any)
	if !ok {
		return
	}
	items, ok := trajectory["items"].([]any)
	if !ok {
		// Rows read back from jsonb hold []any; rows built in process hold
		// []map[string]any.
		typed, typedOK := trajectory["items"].([]map[string]any)
		if !typedOK {
			return
		}
		for _, item := range typed {
			delete(item, "output")
			delete(item, "input")
		}
		return
	}
	for _, raw := range items {
		if item, isMap := raw.(map[string]any); isMap {
			delete(item, "output")
			delete(item, "input")
		}
	}
}
