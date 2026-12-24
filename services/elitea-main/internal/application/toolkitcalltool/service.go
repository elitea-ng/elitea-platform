package toolkitcalltool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	codeplatform "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/codeplatform"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"google.golang.org/protobuf/proto"
)

const (
	toolRunIdempotencyPrefix = "toolkit-call-tool-v1:"

	// DefaultRunDeadline bounds one synchronous tool run.
	//
	// It is smaller than the MCP agent bound (90 s) because a tool run is ONE
	// SDK call rather than an agent loop, and larger than any HTTP client's
	// first retry so a slow provider is not reported as a failure. On expiry the
	// caller is told the execution id: the run is durable and still going, and
	// the id is what lets a person find or cancel it.
	DefaultRunDeadline = 60 * time.Second

	pollInitialInterval = 200 * time.Millisecond
	pollMaxInterval     = 2 * time.Second

	// recordTimeout bounds the analytics write. It is short: the row is a
	// statistic and the caller is holding a finished tool result.
	recordTimeout = 5 * time.Second

	// MaxToolArgumentsBytes is this boundary's bound on caller content. It is
	// the input-entry bound, applied here so an oversized body is refused where
	// the caller can see why rather than inside the bundle factory.
	MaxToolArgumentsBytes = executiondomain.MaxInputEntryContentBytes
)

var (
	ErrInvalidToolRun          = errors.New("invalid tool-run request")
	ErrToolkitNotVisible       = errors.New("toolkit is not visible in the requested project")
	ErrUnsupportedToolkitType  = errors.New("toolkit type cannot be run by this deployment")
	ErrToolRunDeadlineExceeded = errors.New("tool run did not settle within the bounded wait")
)

// RunRequest is caller-controlled invocation data plus stable server-derived
// identity. Toolkit settings and credentials are deliberately absent: the
// resolver reloads them from the saved row, which is what stops a caller
// running a tool against settings it supplied itself.
type RunRequest struct {
	RequestID                 string
	IdempotencyKey            string
	ProjectID                 objectids.ProjectID
	ActorUserID               int64
	ToolkitID                 objectids.ToolkitID
	ToolName                  string
	Arguments                 json.RawMessage
	LLMModel                  string
	MCPAuthorizationReference string
	LLMSettings               json.RawMessage
	// EnforceSensitiveGate and SensitiveApproval are set by the desktop's
	// remote toolkit call only. With the gate, the worker refuses a tool the
	// policy marks sensitive unless SensitiveApproval is present. Without it,
	// neither key reaches the runtime context (RuntimeContext.SensitiveGate).
	EnforceSensitiveGate bool
	SensitiveApproval    *SensitiveActionApproval
	// AttributionExecutionID is the live desktop local turn a remote toolkit
	// call is made for (#1238), set by that route only after it verified the
	// turn. It is recorded on the run's job and sent on the command, so the
	// run's metered web spend is attributed to the turn.
	AttributionExecutionID string
}

func (r RunRequest) Validate() error {
	if r.IdempotencyKey != "" && !ValidRequestKey(r.IdempotencyKey) {
		return ErrInvalidToolRun
	}
	if len(r.RequestID) > 128 || !utf8.ValidString(r.RequestID) || strings.ContainsAny(r.RequestID, "\x00\r\n") || r.RequestID != strings.TrimSpace(r.RequestID) {
		return ErrInvalidToolRun
	}
	if r.ProjectID <= 0 || r.ActorUserID <= 0 || r.ToolkitID <= 0 ||
		r.ProjectID.Int64() > math.MaxInt32 || r.ToolkitID.Int64() > math.MaxInt32 {
		return ErrInvalidToolRun
	}
	if r.ToolName == "" || len(r.ToolName) > executiondomain.MaxSafeCommandStringBytes ||
		!utf8.ValidString(r.ToolName) || strings.ContainsAny(r.ToolName, "\x00\r\n") ||
		r.ToolName != strings.TrimSpace(r.ToolName) {
		return ErrInvalidToolRun
	}
	if len(r.LLMModel) > maxAdmissionStringBytes || !utf8.ValidString(r.LLMModel) || strings.ContainsAny(r.LLMModel, "\x00\r\n") || r.LLMModel != strings.TrimSpace(r.LLMModel) {
		return ErrInvalidToolRun
	}
	if r.MCPAuthorizationReference != "" && !validMCPReference(r.MCPAuthorizationReference) {
		return ErrInvalidToolRun
	}
	if !validModelSettings(r.LLMSettings) {
		return ErrInvalidToolRun
	}
	if !r.SensitiveApproval.valid() || (r.SensitiveApproval != nil && !r.EnforceSensitiveGate) {
		return ErrInvalidToolRun
	}
	if len(r.Arguments) > MaxToolArgumentsBytes {
		return ErrInvalidToolRun
	}
	if len(r.Arguments) > 0 && !validBoundedJSONObject(r.Arguments) {
		return ErrInvalidToolRun
	}
	return nil
}

func (r RunRequest) Clone() RunRequest {
	r.Arguments = append(json.RawMessage(nil), r.Arguments...)
	r.LLMSettings = append(json.RawMessage(nil), r.LLMSettings...)
	r.SensitiveApproval = r.SensitiveApproval.clone()
	return r
}

// RunStatus is the closed outcome set a caller sees. It mirrors
// ToolkitCallToolStatusV1 and adds RunStatusRuntimeFailure, which the proto has
// no member for because a runtime failure is not a tool result at all — it
// arrives on the RUNTIME_FAILURE payload instead.
type RunStatus string

const (
	RunStatusOK                    RunStatus = "ok"
	RunStatusAuthorizationRequired RunStatus = "authorization_required"
	RunStatusToolError             RunStatus = "tool_error"
	RunStatusUnsupportedToolkit    RunStatus = "unsupported_toolkit"
	RunStatusUnknownTool           RunStatus = "unknown_tool"
	// RunStatusEffectRefused: the worker refused the tool because it changes
	// data and this path runs read-only tools only.
	RunStatusEffectRefused RunStatus = "effect_refused"
	// RunStatusPolicyRefused: the deployment's tool policy blocks the tool.
	RunStatusPolicyRefused RunStatus = "policy_refused"
	// RunStatusSensitiveRefused: the policy marks the tool sensitive and this
	// path cannot ask for the confirmation it needs.
	RunStatusSensitiveRefused RunStatus = "sensitive_refused"
	RunStatusRuntimeFailure   RunStatus = "runtime_failure"
)

// Runtime failure codes a caller of the tool-run path classifies.
const (
	FailureCodeUnsupportedCapability = "RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY"
	FailureCodeAuthorizationFailed   = "RUNTIME_ERROR_CODE_V1_AUTHORIZATION_FAILED"
)

// RunCredentialsRefused reports a runtime failure that is the run's own
// credentials or context being refused: AUTHORIZATION_FAILED, whatever its
// sentence (the current Rust worker's ToolkitRunCredentialsRefusedMessage, or
// the generic "Execution authorization failed." the Python worker and older
// workers send). It is never read as a verdict on the tool: the typed
// POLICY_REFUSED / SENSITIVE_REFUSED statuses are the only policy signal.
func (o RunOutcome) RunCredentialsRefused() bool {
	return o.Status == RunStatusRuntimeFailure && o.FailureCode == FailureCodeAuthorizationFailed
}

// WorkerCannotRunTool reports a runtime failure in which this deployment's
// worker declared the tool (or its toolkit) beyond what it can run:
// UNSUPPORTED_CAPABILITY. It says nothing about WHY, so it is never read as
// "the tool changes data" — only EFFECT_REFUSED (or the fixed effect sentence
// on an older worker's UNKNOWN_TOOL result) says that.
func (o RunOutcome) WorkerCannotRunTool() bool {
	return o.Status == RunStatusRuntimeFailure && o.FailureCode == FailureCodeUnsupportedCapability
}

// RunOutcome is one settled tool run. ResultJSON is the SDK return value's
// canonical JSON encoding; it is EMPTY when Truncated is true, because half a
// JSON document reads as a corrupt result and this boundary must never hand a
// caller one.
type RunOutcome struct {
	AuthorizationRetry    *AuthorizationRetry
	ExecutionID           string
	Status                RunStatus
	ResultJSON            string
	Truncated             bool
	ErrorMessage          string
	AuthorizationRequired *executiondomain.ToolkitAuthorizationRequired
	ToolkitType           string
	ToolName              string
	// FailureCode is the worker's RuntimeErrorCodeV1 name on a
	// RunStatusRuntimeFailure outcome, and empty otherwise. It is what lets a
	// caller tell "this worker cannot run that tool" (UNSUPPORTED_CAPABILITY —
	// the Rust worker refuses an effectful tool in toolkit.call_tool.v1) from
	// "the tool's provider failed", which the safe message alone does not.
	FailureCode string
	// Replayed is true when this request did not admit the run: its
	// idempotency key had already admitted it, and this is that run's result.
	Replayed bool
}

// AuthoritativeInputResolver reloads the saved toolkit and freezes its settings.
// It is the ONLY place project visibility is decided: a toolkit id belonging to
// another project must come back found=false, never as a run against another
// project's credentials.
type AuthoritativeInputResolver interface {
	Resolve(context.Context, RunRequest) (AuthoritativeInputs, error)
}

// ToolkitTypeVerdict answers whether this deployment can build a toolkit of the
// named type at all. The refusal happens BEFORE admission on purpose: a type no
// image can build will never become runnable, so admitting it would burn a
// bounded wait and an admission slot to reach a conclusion already known here.
// The signature is the one internal/api/v2/toolkits already answers with
// (type_catalogue.go:243), reason included, so the refusal names the type AND
// says why rather than restating "unsupported".
type ToolkitTypeVerdict interface {
	SupportsToolkitType(toolkitType string) (bool, string)
}

// ToolVerdict is the optional per-tool half of a ToolkitTypeVerdict: a type
// the worker runs may still lack one of its tools (a partial native family,
// ADR-0027). A verdict that implements it is asked after the type passes,
// with the same before-any-write rule.
type ToolVerdict interface {
	SupportsTool(toolkitType, toolName string) (bool, string)
}

// Settlement is one terminal row of the durable output inbox.
type Settlement struct {
	Outcome     executionapp.SettlementOutcome
	PayloadType string
	Payload     []byte
}

// SettlementReader polls for the terminal output of one execution. found=false
// means the run has not settled yet, never that it failed.
type SettlementReader interface {
	ReadToolkitCallToolSettlement(ctx context.Context, executionID string, generation uint64) (Settlement, bool, error)
}

type admissionSubmitter interface {
	Submit(context.Context, SubmitRequest) (AdmittedRun, error)
}

// ToolRunRecord is one settled — or still-running — explicit tool run, in the
// shape the analytics TOOL dimension needs (issue 618).
//
// It is a SEPARATE type from RunOutcome because the two answer different
// questions. RunOutcome is what the caller gets back and carries the tool's
// return value; this carries the identity and the clock, and never the payload:
// a durable analytics record must not become a second copy of a tool result
// nobody deleted.
type ToolRunRecord struct {
	ProjectID   objectids.ProjectID
	ActorUserID int64
	ToolkitID   objectids.ToolkitID
	ToolkitType string
	// ToolkitName is the toolkit's runtime name at run time. Before demo
	// issue 6 the explicit run recorded only the id, and the Analytics Tools
	// tab showed the row with an empty toolkit.
	ToolkitName string
	ToolName    string
	ExecutionID string
	StartedAt   time.Time
	// FinishedAt is the zero time when the bounded wait expired before the run
	// settled. The run is still going and the record says so, rather than
	// claiming a duration it does not have.
	FinishedAt time.Time
	IsError    bool
}

// RunRecorder is the durable per-tool-call record this service writes on its way
// out. It is OPTIONAL: a deployment composed without one runs tools exactly as
// before and reports no tool analytics, which is the state every deployment was
// in before shared migration 0119.
//
// A recorder failure never fails the run. The tool has already executed and its
// result is in hand; refusing to hand it back because a statistics row did not
// commit would turn a reporting gap into an outage. It is LOGGED rather than
// swallowed, because a producer that silently stops writing is the failure the
// analytics dimension exists to avoid.
type RunRecorder interface {
	RecordToolRun(ctx context.Context, record ToolRunRecord) error
}

// RunOption configures optional collaborators. The required five stay positional
// so a deployment cannot compose a RunService that quietly cannot run a tool.
type RunOption func(*RunService)

func WithRunRecorder(recorder RunRecorder) RunOption {
	return func(s *RunService) { s.recorder = recorder }
}

type runDispatcher interface {
	Dispatch(context.Context, Dispatch) error
}

// DispatchPolicy carries the per-deployment command-envelope values the
// dispatcher needs and admission does not. They are configuration, not caller
// input, so they live beside the service rather than on the request.
type DispatchPolicy struct {
	CapabilityVersion string
	ResourceClass     string
	IsolationClass    string
	Priority          uint32
	LimitsRevision    string
}

func (p DispatchPolicy) validate() error {
	if p.CapabilityVersion == "" || p.ResourceClass == "" || p.IsolationClass == "" ||
		p.LimitsRevision == "" || p.Priority == 0 {
		return errors.New("tool-run dispatch policy is incomplete")
	}
	return nil
}

// RunService is the application boundary: resolve, refuse, admit, dispatch,
// wait, answer.
type RunService struct {
	resolver    AuthoritativeInputResolver
	verdict     ToolkitTypeVerdict
	admissions  admissionSubmitter
	dispatcher  runDispatcher
	settlements SettlementReader
	policy      DispatchPolicy
	newID       executionapp.IDGenerator
	deadline    time.Duration
	recorder    RunRecorder
	now         func() time.Time
}

func NewRunService(
	resolver AuthoritativeInputResolver,
	verdict ToolkitTypeVerdict,
	admissions admissionSubmitter,
	dispatcher runDispatcher,
	settlements SettlementReader,
	policy DispatchPolicy,
	newID executionapp.IDGenerator,
	deadline time.Duration,
	options ...RunOption,
) (*RunService, error) {
	if resolver == nil || verdict == nil || admissions == nil ||
		dispatcher == nil || settlements == nil || newID == nil {
		return nil, errors.New("tool-run service dependencies are required")
	}
	if err := policy.validate(); err != nil {
		return nil, err
	}
	if deadline <= 0 {
		deadline = DefaultRunDeadline
	}
	service := &RunService{
		resolver:    resolver,
		verdict:     verdict,
		admissions:  admissions,
		dispatcher:  dispatcher,
		settlements: settlements,
		policy:      policy,
		newID:       newID,
		deadline:    deadline,
		now:         time.Now,
	}
	for _, option := range options {
		if option != nil {
			option(service)
		}
	}
	return service, nil
}

// PendingRun is what a caller is told when the bounded wait expires. The run is
// durable and still going; the execution id is how a person finds it.
type PendingRun struct {
	ExecutionID string
	Waited      time.Duration
	// Replayed is true when this request did not admit the run: the same
	// idempotency key had already admitted it, so the caller is waiting on
	// a run an earlier attempt started (and that attempt may still be
	// waiting too). Nothing was dispatched a second time.
	Replayed bool
}

func (e *PendingRun) Error() string {
	return fmt.Sprintf("tool run %s did not settle within %s", e.ExecutionID, e.Waited)
}

func (e *PendingRun) Unwrap() error { return ErrToolRunDeadlineExceeded }

func (s *RunService) RunTool(ctx context.Context, request RunRequest) (RunOutcome, error) {
	return s.runTool(ctx, request, nil, nil)
}

func (s *RunService) runTool(ctx context.Context, request RunRequest, exactRevision *[32]byte, parent *codeplatform.ParentEffect) (RunOutcome, error) {
	if s == nil || ctx == nil {
		return RunOutcome{}, ErrInvalidToolRun
	}
	if err := ctx.Err(); err != nil {
		return RunOutcome{}, err
	}
	if err := request.Validate(); err != nil {
		return RunOutcome{}, err
	}
	if len(request.Arguments) == 0 {
		request.Arguments = json.RawMessage(`{}`)
	}

	inputs, err := s.resolver.Resolve(ctx, request.Clone())
	if err != nil {
		return RunOutcome{}, err
	}
	if exactRevision != nil {
		actual := CodeToolkitRevision(inputs)
		if actual != *exactRevision {
			return RunOutcome{}, ErrCodeToolkitRevisionConflict
		}
		// Bind the admitted child to the checked saved identity.
		inputs.ToolkitVersion = "code-v1:" + hex.EncodeToString(actual[:])
	}
	// The unrunnable-type refusal, before ANY durable write. See
	// ToolkitTypeVerdict for why it belongs here and not after dispatch.
	if supported, reason := s.verdict.SupportsToolkitType(inputs.ToolkitType); !supported {
		if reason == "" {
			reason = "This deployment cannot run the " + inputs.ToolkitType + " toolkit."
		}
		return RunOutcome{}, &UnsupportedToolkitTypeError{ToolkitType: inputs.ToolkitType, Reason: reason}
	}
	if tools, ok := s.verdict.(ToolVerdict); ok {
		if supported, reason := tools.SupportsTool(inputs.ToolkitType, request.ToolName); !supported {
			if reason == "" {
				reason = "This deployment cannot run the " + request.ToolName + " tool of the " + inputs.ToolkitType + " toolkit."
			}
			return RunOutcome{}, &UnsupportedToolkitTypeError{ToolkitType: inputs.ToolkitType, Reason: reason}
		}
	}
	inputs.ToolName = request.ToolName
	inputs.Arguments = append(json.RawMessage(nil), request.Arguments...)

	idempotencyKey, err := s.idempotencyKey(request, inputs)
	if err != nil {
		return RunOutcome{}, err
	}
	projectID := strconv.FormatInt(request.ProjectID.Int64(), 10)
	admitted, err := s.admissions.Submit(ctx, SubmitRequest{
		Identity: executionapp.AdmissionIdentity{
			// The current platform has project-local schemas but no independent
			// tenant identifier, so the authorized project is the tenant,
			// resource and projection boundary — the same choice index
			// admission and configuration validation already made.
			TenantID:            projectID,
			ResourceProjectID:   projectID,
			ProjectionProjectID: projectID,
			ActorID:             strconv.FormatInt(request.ActorUserID, 10),
		},
		IdempotencyKey:         idempotencyKey,
		Inputs:                 inputs,
		CodeParent:             parent,
		AttributionExecutionID: request.AttributionExecutionID,
	})
	if err != nil {
		return RunOutcome{}, err
	}

	if admitted.Outcome.Created {
		if err := s.dispatcher.Dispatch(ctx, Dispatch{
			OutboxID:               admitted.OutboxID,
			CommandID:              admitted.Outcome.CommandID,
			ExecutionID:            admitted.Outcome.ExecutionID,
			Generation:             1,
			DispatchOrdinal:        1,
			TenantID:               projectID,
			ResourceProjectID:      projectID,
			ProjectionProjectID:    projectID,
			PrincipalRef:           strconv.FormatInt(request.ActorUserID, 10),
			InputBundleID:          admitted.InputBundle.ID,
			InputBundleVersion:     admitted.InputBundle.Version,
			InputBundleMediaType:   admitted.InputBundle.MediaType,
			InputBundleByteLength:  uint64(len(admitted.InputBundle.Manifest)),
			InputBundleDigest:      admitted.InputBundle.Digest,
			CapabilityID:           executiondomain.ToolkitCallToolCapability,
			CapabilityVersion:      s.policy.CapabilityVersion,
			ResourceClass:          s.policy.ResourceClass,
			IsolationClass:         s.policy.IsolationClass,
			Priority:               s.policy.Priority,
			Deadline:               admitted.Outcome.Deadline,
			LimitsRevision:         s.policy.LimitsRevision,
			ToolkitType:            admitted.Binding.ToolkitType,
			ToolName:               admitted.Binding.ToolName,
			ToolkitID:              strconv.FormatInt(admitted.Binding.ToolkitID.Int64(), 10),
			ToolkitVersion:         admitted.Binding.ToolkitVersion,
			SettingsEntryID:        admitted.Binding.SettingsEntryID,
			ArgumentsEntryID:       admitted.Binding.ArgumentsEntryID,
			AttributionExecutionID: request.AttributionExecutionID,
			SecurityContext:        admitted.Outcome.SecurityContext,
		}); err != nil {
			return RunOutcome{}, fmt.Errorf("dispatch tool run: %w", err)
		}
	}

	outcome, err := s.await(ctx, admitted)
	s.record(ctx, request, inputs, admitted, outcome, err)
	return outcome, err
}

// record writes the durable per-tool-call row the analytics TOOL dimension is
// built on (issue 618).
//
// It runs for a SETTLED run and for one whose bounded wait expired, and for
// nothing else. Every earlier return in RunTool happens before the command is
// dispatched — an unrunnable toolkit type, a refused admission — so the tool
// never ran and there is no call to record. A wait that expired DID dispatch,
// so the call exists; it is recorded with no finish time rather than dropped,
// because dropping it would make a hanging tool disappear from the tab that
// should show it.
//
// The identity comes from the ADMISSION, not from the request: admitted.Binding
// is what the runtime was actually told to run, and an idempotent re-admission
// returns the same execution id, so a replay updates one row instead of adding
// a second.
func (s *RunService) record(
	ctx context.Context,
	request RunRequest,
	inputs AuthoritativeInputs,
	admitted AdmittedRun,
	outcome RunOutcome,
	runErr error,
) {
	if s.recorder == nil {
		return
	}
	pending := errors.Is(runErr, ErrToolRunDeadlineExceeded)
	if runErr != nil && !pending {
		return
	}

	toolkitType := admitted.Binding.ToolkitType
	if toolkitType == "" {
		toolkitType = inputs.ToolkitType
	}
	toolName := admitted.Binding.ToolName
	if toolName == "" {
		toolName = request.ToolName
	}
	record := ToolRunRecord{
		ProjectID:   request.ProjectID,
		ActorUserID: request.ActorUserID,
		ToolkitID:   admitted.Binding.ToolkitID,
		ToolkitType: toolkitType,
		ToolkitName: inputs.ToolkitName,
		ToolName:    toolName,
		ExecutionID: admitted.Outcome.ExecutionID,
		StartedAt:   admitted.Outcome.AdmittedAt,
		IsError:     outcome.Status != RunStatusOK,
	}
	if record.ToolkitID <= 0 {
		record.ToolkitID = request.ToolkitID
	}
	if record.StartedAt.IsZero() {
		record.StartedAt = s.clock()
	}
	if !pending {
		record.FinishedAt = s.clock()
		if record.FinishedAt.Before(record.StartedAt) {
			// clock_timestamp on the admitting database and this process's own
			// clock are two clocks. A finish before the start is a skew, not a
			// negative duration, so the record reports the call as instantaneous
			// rather than storing a value the CHECK constraint would refuse.
			record.FinishedAt = record.StartedAt
		}
	} else {
		record.IsError = false
	}

	// A fresh, bounded context: ctx may already be done — a pending run's
	// caller has given up waiting — and the record must still commit.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := s.recorder.RecordToolRun(writeCtx, record); err != nil {
		slog.ErrorContext(writeCtx, "tool run was not recorded for analytics",
			"execution_id", record.ExecutionID, "project_id", record.ProjectID.Int64(),
			"tool_name", record.ToolName, "err", err)
	}
}

func (s *RunService) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

// await polls the durable output inbox. There is no notification channel this
// package can subscribe to without taking on the replay stream's authorization
// and cursor machinery, so it polls; the interval backs off so a slow provider
// is not a busy loop, and the first polls are quick because a tool that answers
// immediately is the common case.
func (s *RunService) await(ctx context.Context, admitted AdmittedRun) (RunOutcome, error) {
	deadline, cancel := context.WithTimeout(ctx, s.deadline)
	defer cancel()

	interval := pollInitialInterval
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		// The expiry check is a STATEMENT and not one arm of the select below.
		// Both channels are ready once the deadline has passed and select picks
		// a ready arm at random, so the select alone would report expiry only
		// about half the time.
		if deadline.Err() != nil {
			return RunOutcome{}, &PendingRun{
				ExecutionID: admitted.Outcome.ExecutionID,
				Waited:      s.deadline,
				Replayed:    !admitted.Outcome.Created,
			}
		}
		select {
		case <-deadline.Done():
			continue
		case <-timer.C:
		}

		settlement, found, err := s.settlements.ReadToolkitCallToolSettlement(
			deadline, admitted.Outcome.ExecutionID, 1,
		)
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			continue
		case err != nil:
			return RunOutcome{}, fmt.Errorf("read tool-run settlement: %w", err)
		}
		if found {
			outcome, err := decodeSettlement(admitted, settlement)
			outcome.Replayed = !admitted.Outcome.Created
			return outcome, err
		}

		interval *= 2
		if interval > pollMaxInterval {
			interval = pollMaxInterval
		}
		timer.Reset(interval)
	}
}

func decodeSettlement(admitted AdmittedRun, settlement Settlement) (RunOutcome, error) {
	outcome := RunOutcome{
		ExecutionID: admitted.Outcome.ExecutionID,
		ToolkitType: admitted.Binding.ToolkitType,
		ToolName:    admitted.Binding.ToolName,
	}
	switch settlement.PayloadType {
	case PayloadTypeToolkitCallToolResult:
		var result runtimev1.ToolkitCallToolResultV1
		if err := (proto.UnmarshalOptions{DiscardUnknown: false}).
			Unmarshal(settlement.Payload, &result); err != nil {
			return RunOutcome{}, fmt.Errorf("decode tool-run result: %w", err)
		}
		summary := result.GetResultSummary()
		if summary == nil {
			// result_artifact is the only other arm and no artifact writer
			// exists in this platform, so a result with no summary is a worker
			// that changed shape without this producer being told.
			return RunOutcome{}, errors.New("tool-run result carries no bounded summary")
		}
		outcome.ResultJSON = summary.GetResultJson()
		outcome.Truncated = summary.GetTruncated()
		outcome.ErrorMessage = summary.GetErrorMessage()
		switch summary.GetStatus() {
		case runtimev1.ToolkitCallToolStatusV1_TOOLKIT_CALL_TOOL_STATUS_V1_AUTHORIZATION_REQUIRED:
			challenge := summary.GetAuthorizationRequired()
			if challenge == nil {
				return RunOutcome{}, errors.New("tool authorization challenge is absent")
			}
			value := &executiondomain.ToolkitAuthorizationRequired{ToolkitName: challenge.GetToolkitName(), ToolkitType: challenge.GetToolkitType(), ToolkitID: challenge.GetToolkitId(), ServerURL: challenge.GetServerUrl(), ResourceMetadataURL: challenge.GetResourceMetadataUrl(), ResourceMetadata: append([]byte(nil), challenge.GetResourceMetadataJson()...)}
			if value.Validate() != nil || value.ToolkitID != strconv.FormatInt(admitted.Binding.ToolkitID.Int64(), 10) || value.ToolkitType != admitted.Binding.ToolkitType || summary.GetResultJson() != "" || summary.GetTruncated() || summary.GetErrorMessage() != executiondomain.ToolkitAuthorizationMessage {
				return RunOutcome{}, errors.New("tool authorization challenge does not match admitted toolkit")
			}
			outcome.Status = RunStatusAuthorizationRequired
			outcome.AuthorizationRequired = value
		case runtimev1.ToolkitCallToolStatusV1_TOOLKIT_CALL_TOOL_STATUS_V1_OK:
			outcome.Status = RunStatusOK
		case runtimev1.ToolkitCallToolStatusV1_TOOLKIT_CALL_TOOL_STATUS_V1_TOOL_ERROR:
			outcome.Status = RunStatusToolError
		case runtimev1.ToolkitCallToolStatusV1_TOOLKIT_CALL_TOOL_STATUS_V1_UNSUPPORTED_TOOLKIT:
			outcome.Status = RunStatusUnsupportedToolkit
		case runtimev1.ToolkitCallToolStatusV1_TOOLKIT_CALL_TOOL_STATUS_V1_UNKNOWN_TOOL:
			// A worker from before the typed refusals sent them as
			// UNKNOWN_TOOL with a fixed sentence; read that only as a
			// fallback, so "no tool by that name" is never said of a tool
			// the toolkit has.
			switch summary.GetErrorMessage() {
			case executiondomain.ToolkitEffectfulToolMessage:
				outcome.Status = RunStatusEffectRefused
			case executiondomain.ToolkitPolicyRefusedMessage:
				outcome.Status = RunStatusPolicyRefused
			default:
				outcome.Status = RunStatusUnknownTool
			}
		case runtimev1.ToolkitCallToolStatusV1_TOOLKIT_CALL_TOOL_STATUS_V1_EFFECT_REFUSED:
			outcome.Status = RunStatusEffectRefused
		case runtimev1.ToolkitCallToolStatusV1_TOOLKIT_CALL_TOOL_STATUS_V1_POLICY_REFUSED:
			outcome.Status = RunStatusPolicyRefused
		case runtimev1.ToolkitCallToolStatusV1_TOOLKIT_CALL_TOOL_STATUS_V1_SENSITIVE_REFUSED:
			outcome.Status = RunStatusSensitiveRefused
		default:
			return RunOutcome{}, errors.New("tool-run result carries an unknown status")
		}
		return outcome, nil
	case PayloadTypeRuntimeFailure:
		var failure runtimev1.RuntimeErrorV1
		outcome.Status = RunStatusRuntimeFailure
		if err := (proto.UnmarshalOptions{DiscardUnknown: false}).
			Unmarshal(settlement.Payload, &failure); err != nil {
			outcome.ErrorMessage = "the runtime operation failed"
			return outcome, nil
		}
		outcome.FailureCode = failure.GetCode().String()
		// SafeMessage is what the runtime chose to say; it is already bounded
		// and carries no provider body, so it is the only field relayed.
		outcome.ErrorMessage = failure.GetSafeMessage()
		if outcome.ErrorMessage == "" {
			outcome.ErrorMessage = "the runtime operation failed"
		}
		return outcome, nil
	default:
		return RunOutcome{}, fmt.Errorf("tool-run settlement carries payload type %q", settlement.PayloadType)
	}
}

// PayloadTypeToolkitCallToolResult and PayloadTypeRuntimeFailure are the two
// durable payload types this capability can settle with. They are the strings
// shared migration 0115 admits on output_inbox.
const (
	PayloadTypeToolkitCallToolResult = "TOOLKIT_CALL_TOOL_RESULT"
	PayloadTypeRuntimeFailure        = "RUNTIME_FAILURE"
)

// idempotencyKey binds retries to one deliberate request. Callers without a
// request ID start a new run. Identical settings alone never identify a run.
func (s *RunService) idempotencyKey(request RunRequest, inputs AuthoritativeInputs) (string, error) {
	if request.IdempotencyKey != "" {
		return recoverableRequestKey(request.ProjectID, request.ActorUserID, request.ToolkitID, request.IdempotencyKey), nil
	}
	requestID := request.RequestID
	if requestID == "" {
		var err error
		requestID, err = s.newID()
		if err != nil {
			return "", fmt.Errorf("create tool-run request identity: %w", err)
		}
	}
	hash := sha256.New()
	for _, value := range []string{
		requestID,
		strconv.FormatInt(request.ProjectID.Int64(), 10),
		strconv.FormatInt(request.ActorUserID, 10),
		strconv.FormatInt(request.ToolkitID.Int64(), 10),
		inputs.ToolkitType,
		inputs.ToolkitVersion,
		request.ToolName,
		string(request.Arguments),
		string(inputs.Settings),
		string(inputs.RuntimeContext),
	} {
		var length [8]byte
		for index := 0; index < 8; index++ {
			length[7-index] = byte(len(value) >> (8 * index))
		}
		if _, err := hash.Write(length[:]); err != nil {
			return "", fmt.Errorf("derive tool-run idempotency key: %w", err)
		}
		if _, err := hash.Write([]byte(value)); err != nil {
			return "", fmt.Errorf("derive tool-run idempotency key: %w", err)
		}
	}
	return toolRunIdempotencyPrefix + hex.EncodeToString(hash.Sum(nil)), nil
}

var _ interface {
	RunTool(context.Context, RunRequest) (RunOutcome, error)
} = (*RunService)(nil)
