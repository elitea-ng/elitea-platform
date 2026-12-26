package output

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type RuntimeFailure struct {
	Code        string
	SafeMessage string
	Retryable   bool
	// Cap names the run cap of a CAP_REACHED failure (ADR-0041 decision 3):
	// the worker stopped the run at it. Empty for every other code.
	Cap string
}

type RuntimeFailureFrame struct {
	StreamID              string
	TenantID              string
	ResourceProjectID     string
	ProjectionProjectID   string
	WorkloadSessionID     string
	ProducerID            string
	EventID               string
	LogicalOutputID       string
	Sequence              uint64
	ClaimHandoffWatermark uint64
	OccurredAt            time.Time
	Fence                 runtimedomain.Fence
	PayloadDigest         runtimedomain.Digest
	EncodedFailure        []byte
	Settlement            executionapp.SettlementProposal
	EncodedSettlement     []byte
	Failure               RuntimeFailure
}

// MaxRuntimeFailureSafeMessageBytes bounds a runtime failure's safe message. The
// Worker keeps every registered message within it (a parity test in
// services/elitea-worker-rust/src/protocol/output.rs reads this line).
const MaxRuntimeFailureSafeMessageBytes = 256

// A pipeline Code node whose program failed may carry the tail of the program's
// stderr after its registered sentence (#2227): the registered sentence, the
// separator, then at most MaxCodeFailureDetailRunes characters. This is the ONE
// registered failure whose message is not a fixed sentence; the worker bounds
// and cleans the detail, and Main refuses anything that is not exactly that, at
// the gRPC edge and again wherever a safe message is bounded or stored.
const (
	CodeFailureCode            = "PIPELINE_CODE_FAILED"
	CodeFailureSentence        = "The pipeline stopped at a Code node. Check its source, selected input, and sandbox limits. Later nodes did not run. Share the support reference with your administrator before retrying."
	CodeFailureDetailSeparator = "\n\nProgram output:\n"
	MaxCodeFailureDetailRunes  = 1500
)

// A model whose provider answered in a format the platform could not read
// (issue #4114) fails under MODEL_RESPONSE_INVALID with its own registered
// sentence, then the separator and the model's name: the person has to know
// which model to replace, and a run can call several. The name is the run's
// own configuration, never provider text; the worker bounds it to one line of
// at most MaxModelNameDetailRunes characters and Main refuses anything else.
const (
	ModelResponseInvalidCode        = "MODEL_RESPONSE_INVALID"
	ModelResponseUnreadableSentence = "The model's provider answered in a format the platform could not read; select another model, or ask an administrator to check which provider serves this model."
	ModelNameDetailSeparator        = "\n\nModel: "
	MaxModelNameDetailRunes         = 200
)

// Two failures of a pipeline are for its author (issues #4243 and #4245): the
// prompt a node renders is too large, and the saved definition is refused.
// Each has its own registered sentence, alone or followed by the separator and
// one line that names the node or the state variable and the reason. The line
// holds names and sizes from the pipeline's own definition, never a state
// value; the worker bounds it to MaxPipelineDetailRunes characters and Main
// refuses anything else.
//
// A Code node on the native Node.js runtime has two more (issue #4666): an
// import the runtime does not support, and a package it cannot install. Their
// line names the import or the package and nothing else from the code.
const (
	PipelineInputLimitCode            = "PIPELINE_INPUT_LIMIT"
	PipelineDefinitionInvalidCode     = "INVALID_INPUT"
	PipelinePromptLimitSentence       = "The pipeline stopped because the prompt of a node is larger than its limit, so make the mapped input smaller or process it in parts with a Map node."
	PipelineDefinitionInvalidSentence = "The pipeline cannot start because its saved definition has an error, so open the pipeline, correct the error and run it again."
	CodeImportRefusedSentence         = "The Code node did not run because its code has an import that the Node.js runtime does not support."
	CodePackageRefusedSentence        = "The Code node did not run because its code names a package that the Node.js runtime cannot install."
	PipelineDetailSeparator           = "\n\nDetails: "
	MaxPipelineDetailRunes            = 300
)

// pipelineFailureSentences are the sentences a pipeline detail may follow, by
// the public code they are stored under.
var pipelineFailureSentences = map[string][]string{
	PipelineInputLimitCode:        {PipelinePromptLimitSentence},
	PipelineDefinitionInvalidCode: {PipelineDefinitionInvalidSentence},
	CodeFailureCode:               {CodeImportRefusedSentence, CodePackageRefusedSentence},
}

// PipelineAuthoringFailure reports whether message is the authoring failure of
// this public code: its sentence, alone or followed by an admitted detail.
func PipelineAuthoringFailure(code, message string) bool {
	for _, sentence := range pipelineFailureSentences[code] {
		if message == sentence {
			return true
		}
		if detail, ok := strings.CutPrefix(message, sentence+PipelineDetailSeparator); ok {
			return validSingleLineDetail(detail, MaxPipelineDetailRunes)
		}
	}
	return false
}

// ValidModelNameDetail reports whether name is a model name Main admits after
// the unreadable-answer sentence: non-empty single-line text with no control
// character and no surrounding space, within the character bound.
func ValidModelNameDetail(name string) bool {
	return validSingleLineDetail(name, MaxModelNameDetailRunes)
}

func validSingleLineDetail(detail string, maxRunes int) bool {
	if detail == "" || strings.TrimSpace(detail) != detail || !utf8.ValidString(detail) ||
		utf8.RuneCountInString(detail) > maxRunes {
		return false
	}
	for _, r := range detail {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ValidCodeFailureDetail reports whether detail is a program-output tail Main
// admits: non-empty text, valid UTF-8, within the character bound, with no
// control character other than a newline or a tab.
func ValidCodeFailureDetail(detail string) bool {
	if strings.TrimSpace(detail) == "" || !utf8.ValidString(detail) || utf8.RuneCountInString(detail) > MaxCodeFailureDetailRunes {
		return false
	}
	for _, r := range detail {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return false
		}
	}
	return true
}

// SafeMessageAdmitted reports whether message is a safe message a failure of
// this public code may carry: within the fixed-sentence bound, the Code
// failure's registered sentence followed by the program's bounded output, the
// unreadable-answer sentence followed by the model's name, or a pipeline
// authoring failure followed by its detail.
func SafeMessageAdmitted(code, message string) bool {
	if code == CodeFailureCode {
		// The Code failure's shape is judged whatever its length.
		if detail, ok := strings.CutPrefix(message, CodeFailureSentence+CodeFailureDetailSeparator); ok {
			return ValidCodeFailureDetail(detail)
		}
	}
	if code == ModelResponseInvalidCode {
		// So is the unreadable answer's, with its model's name (#4114).
		if name, ok := strings.CutPrefix(message, ModelResponseUnreadableSentence+ModelNameDetailSeparator); ok {
			return ValidModelNameDetail(name)
		}
	}
	if PipelineAuthoringFailure(code, message) {
		return true
	}
	return len(message) <= MaxRuntimeFailureSafeMessageBytes
}

func (f RuntimeFailureFrame) Validate() error {
	if f.StreamID == "" || f.TenantID == "" || f.ResourceProjectID == "" || f.ProjectionProjectID == "" || f.WorkloadSessionID == "" || f.ProducerID == "" || f.EventID == "" || f.LogicalOutputID == "" || f.Sequence == 0 || f.OccurredAt.IsZero() {
		return ErrInvalidValidationOutput
	}
	if strings.ContainsAny(f.EventID, "\r\n") || strings.ContainsAny(f.LogicalOutputID, "\r\n") || f.WorkloadSessionID != f.Fence.WorkloadSessionID || f.ProducerID != f.Fence.ProducerID {
		return ErrInvalidValidationOutput
	}
	if err := f.Fence.Validate(); err != nil {
		return err
	}
	if !matchesCanonicalTerminalIdentity(
		f.StreamID,
		f.EventID,
		f.LogicalOutputID,
		f.Sequence,
		f.Settlement.ProposalID,
		f.Settlement.IdempotencyKey,
		f.Fence,
		"",
	) {
		return ErrInvalidValidationOutput
	}
	if f.PayloadDigest.IsZero() || len(f.EncodedFailure) == 0 || len(f.EncodedFailure) > MaxConfigurationValidationResultBytes || runtimedomain.SHA256(f.EncodedFailure) != f.PayloadDigest {
		return ErrInvalidValidationOutput
	}
	if f.Failure.Code == "" || f.Failure.SafeMessage == "" || len(f.Failure.Code) > 256 || !SafeMessageAdmitted(f.Failure.Code, f.Failure.SafeMessage) {
		return ErrInvalidValidationOutput
	}
	expectedOutcome := executionapp.SettlementFailed
	if f.Failure.Code == "CANCELLED" {
		expectedOutcome = executionapp.SettlementCancelled
	}
	if err := f.Settlement.Validate(); err != nil || f.Settlement.Fence != f.Fence || f.Settlement.Outcome != expectedOutcome || f.Settlement.TerminalLogicalOutputID != f.LogicalOutputID || f.Settlement.TerminalEventID != f.EventID || f.Settlement.TerminalSequence != f.Sequence || f.Settlement.TerminalPayloadDigest != f.PayloadDigest || len(f.EncodedSettlement) == 0 || len(f.EncodedSettlement) > MaxConfigurationValidationResultBytes || runtimedomain.SHA256(f.EncodedSettlement) != f.Settlement.ProposalDigest {
		return ErrInvalidValidationOutput
	}
	return nil
}

type RuntimeFailureProjection struct {
	Frame        RuntimeFailureFrame
	BrowserData  json.RawMessage
	CapabilityID string
}

// ExpectedRuntimeFailure is the capability-specific terminal identity derived
// from the admitted execution. Runtime-error frames deliberately carry no
// caller-selected capability identifier, so this binding must come from the
// durable control plane before a failure can be projected or settled.
type ExpectedRuntimeFailure struct {
	TenantID            string
	ResourceProjectID   string
	ProjectionProjectID string
	CapabilityID        string
	CommandID           string
	ExecutionID         string
	Generation          uint64
	LogicalOutputID     string
}

func (e ExpectedRuntimeFailure) Validate() error {
	if e.TenantID == "" || e.ResourceProjectID == "" || e.ProjectionProjectID == "" || e.CommandID == "" || e.ExecutionID == "" || e.Generation == 0 || e.LogicalOutputID == "" || strings.ContainsAny(e.LogicalOutputID, "\r\n") {
		return ErrInvalidValidationOutput
	}
	switch e.CapabilityID {
	case executiondomain.ConfigurationValidationCapability:
		const prefix = "configuration-validation:"
		if !strings.HasPrefix(e.LogicalOutputID, prefix) || len(e.LogicalOutputID) == len(prefix) {
			return ErrInvalidValidationOutput
		}
	case executiondomain.IndexIngestCapability:
		if e.LogicalOutputID != "index-ingest:"+e.ExecutionID {
			return ErrInvalidValidationOutput
		}
	case executiondomain.AgentApplicationCapability, executiondomain.AgentAdhocCapability:
		if e.LogicalOutputID != "agent-execution:"+e.ExecutionID {
			return ErrInvalidValidationOutput
		}
	case executiondomain.ToolkitExecuteReadCapability:
		if e.LogicalOutputID != "toolkit-execute-read:"+e.ExecutionID {
			return ErrInvalidValidationOutput
		}
	case executiondomain.ToolkitAvailableToolsCapability:
		if e.LogicalOutputID != "toolkit-available-tools:"+e.ExecutionID {
			return ErrInvalidValidationOutput
		}
	case executiondomain.ToolkitCallToolCapability:
		// A tool run CAN fail as a runtime failure rather than as a tool result:
		// a lost claim, a passed deadline or an exhausted SDK budget never
		// reaches the tool. The producer's bounded wait reads this row like any
		// other terminal row, so leaving the capability out here would have left
		// such a run polling until its own timeout for a settlement that was
		// already durable but unprojectable.
		if e.LogicalOutputID != "toolkit-call-tool:"+e.ExecutionID {
			return ErrInvalidValidationOutput
		}
	default:
		return ErrInvalidValidationOutput
	}
	return nil
}

type RuntimeFailureBindingRepository interface {
	ExpectedRuntimeFailure(ctx context.Context, executionID string, generation uint64) (ExpectedRuntimeFailure, error)
}

type RuntimeFailureProjector interface {
	ProjectRuntimeFailure(ctx context.Context, projection RuntimeFailureProjection) (ProjectionOutcome, error)
}

// FailureObserver is notified of an AGENT execution's failure text, once the
// failure has been durably projected — never before, and never able to
// affect whether it was. It exists for exactly one caller today:
// internal/application/pipelineruns.NewFailureObserver, which records the
// text into `public.pipeline_runs.error_summary` so a LATER
// execution.AfterSettleHook (fired once the same execution's settlement
// commits, which the PrepareSettlement protocol guarantees happens after
// this projection) can put it in a pipeline.run.failed webhook payload.
//
// It is called ONLY for AgentApplicationCapability/AgentAdhocCapability —
// the only capabilities whose failure text a webhook consumer could ever
// want, and the only ones internal/application/pipelineruns' tracking table
// has a row for.
type FailureObserver func(ctx context.Context, executionID, safeMessage string)

// RuntimeFailureOption configures a RuntimeFailureService built by
// NewRuntimeFailureService.
type RuntimeFailureOption func(*RuntimeFailureService)

// WithFailureObserver registers the observer described above. Left
// unconfigured, IngestFailure behaves exactly as before this option existed.
func WithFailureObserver(observer FailureObserver) RuntimeFailureOption {
	return func(s *RuntimeFailureService) { s.observer = observer }
}

// NoticeSettingsSource answers the organisation's blocked notice settings
// (platformconfig.SecurityNoticeReader). It never fails: a source that
// cannot read the section answers the defaults.
type NoticeSettingsSource interface {
	NoticeSettings(ctx context.Context) platformconfig.SecurityNoticeSettings
}

// WithNoticeSettings sets where the failure frame's blocked notice reads
// `reported` from (ADR-0058 E6.1b). Left unconfigured, the notice reads the
// defaults: the default disclosure text is shown, so `reported` is true.
func WithNoticeSettings(source NoticeSettingsSource) RuntimeFailureOption {
	return func(s *RuntimeFailureService) { s.notices = source }
}

type RuntimeFailureService struct {
	bindings  RuntimeFailureBindingRepository
	fences    FenceVerifier
	projector RuntimeFailureProjector
	observer  FailureObserver
	notices   NoticeSettingsSource
}

// noticeReported answers the notice's `reported`.
func (s *RuntimeFailureService) noticeReported(ctx context.Context) bool {
	if s.notices == nil {
		return platformconfig.DefaultSecurityNoticeSettings().Reported
	}
	return s.notices.NoticeSettings(ctx).Reported
}

func NewRuntimeFailureService(
	bindings RuntimeFailureBindingRepository,
	fences FenceVerifier,
	projector RuntimeFailureProjector,
	opts ...RuntimeFailureOption,
) (*RuntimeFailureService, error) {
	if bindings == nil || fences == nil || projector == nil {
		return nil, errors.New("runtime failure binding, fence and projector dependencies are required")
	}
	s := &RuntimeFailureService{bindings: bindings, fences: fences, projector: projector}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

func (s *RuntimeFailureService) IngestFailure(ctx context.Context, frame RuntimeFailureFrame) (ProjectionOutcome, error) {
	if err := frame.Validate(); err != nil {
		return ProjectionOutcome{}, err
	}
	if err := s.fences.VerifyActive(ctx, frame.Fence); err != nil {
		return ProjectionOutcome{}, fmt.Errorf("verify runtime failure fence: %w", err)
	}
	expected, err := s.bindings.ExpectedRuntimeFailure(ctx, frame.Fence.ExecutionID, frame.Fence.Generation)
	if err != nil {
		return ProjectionOutcome{}, fmt.Errorf("load admitted runtime failure binding: %w", err)
	}
	if err := expected.Validate(); err != nil {
		return ProjectionOutcome{}, fmt.Errorf("invalid admitted runtime failure binding: %w", err)
	}
	if expected.TenantID != frame.TenantID || expected.ResourceProjectID != frame.ResourceProjectID || expected.ProjectionProjectID != frame.ProjectionProjectID || expected.CommandID != frame.Fence.CommandID || expected.ExecutionID != frame.Fence.ExecutionID || expected.Generation != frame.Fence.Generation || expected.LogicalOutputID != frame.LogicalOutputID {
		return ProjectionOutcome{}, ErrValidationOutputConflict
	}
	// Keep signed worker bytes unchanged. This message belongs to product presentation.
	if frame.Failure.Code == "RESOURCE_EXHAUSTED" {
		frame.Failure.SafeMessage = "The run stopped because it reached a platform processing limit. The task may be incomplete. Share the support reference with your administrator to identify the limit before repeating actions."
	}
	// A control's refusal carries the typed blocked notice (blocked_notice.go).
	reported := false
	if _, refusal := failureNoticeKinds[frame.Failure.Code]; refusal {
		reported = s.noticeReported(ctx)
	}
	browserData, err := json.Marshal(NewFailureBrowserData(frame.Failure.Code, frame.Failure.Cap,
		frame.Failure.SafeMessage, frame.Failure.Retryable, reported))
	if err != nil {
		return ProjectionOutcome{}, err
	}
	frame.EncodedFailure = append([]byte(nil), frame.EncodedFailure...)
	frame.EncodedSettlement = append([]byte(nil), frame.EncodedSettlement...)
	outcome, err := s.projector.ProjectRuntimeFailure(ctx, RuntimeFailureProjection{
		Frame:        frame,
		BrowserData:  browserData,
		CapabilityID: expected.CapabilityID,
	})
	if err != nil {
		return ProjectionOutcome{}, fmt.Errorf("project runtime failure: %w", err)
	}
	if outcome.Cursor == 0 || outcome.CommittedSequence != frame.Sequence {
		return ProjectionOutcome{}, errors.New("runtime failure projector returned an empty durable position")
	}
	// The projection above has committed — ProjectRuntimeFailure already
	// returned successfully. The observer runs detached and on its own
	// goroutine, the same isolation execution.SettlementService's
	// AfterSettle hooks use and for the same reason: it must not be able to
	// slow down or fail this method, which a worker is waiting on as part of
	// the claim-fence protocol's own termination sequence.
	if s.observer != nil &&
		(expected.CapabilityID == executiondomain.AgentApplicationCapability ||
			expected.CapabilityID == executiondomain.AgentAdhocCapability) &&
		frame.Failure.SafeMessage != "" {
		observer := s.observer
		executionID := frame.Fence.ExecutionID
		safeMessage := frame.Failure.SafeMessage
		observerCtx := context.WithoutCancel(ctx)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					faults.Log(faults.WithSupportRef(observerCtx, executionID), slog.Default(), slog.LevelError,
						faults.Panic(r, slog.String("execution_id", executionID)))
				}
			}()
			observer(observerCtx, executionID, safeMessage)
		}()
	}
	return outcome, nil
}
