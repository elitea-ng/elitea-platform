package agentexecution

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/protobuf/proto"

	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentworkforce"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
)

const agentRequestDigestDomain = "elitea.agent.execution.admission.v1\x00"

var ErrInvalidAgentAdmission = errors.New("invalid agent execution admission")

type SubmitRequest struct {
	Identity              executionapp.AdmissionIdentity
	IdempotencyKey        string
	CapabilityID          string
	ClientStreamID        string
	ClientMessageID       string
	SIOEvent              string
	Input                 *runtimev1.AgentExecutionInputV1
	CurrentTurn           *CurrentApplicationTurn
	CurrentAdhocTurn      *CurrentAdhocTurn
	CurrentRegenerateTurn *CurrentRegenerateTurn
	CurrentContinueTurn   *CurrentContinueTurn
	// CurrentFanoutWakeTurn is a Main-admitted wake of a parked fan-out
	// response (continue_fanout_wake.go); it excludes every other turn.
	CurrentFanoutWakeTurn *CurrentFanoutWakeTurn
	// CurrentIdleCompactionTurn is a Main-admitted quiet compaction of an
	// agent's settled turn (idle_compaction.go, ADR-0050 decision 9b2); it
	// excludes every other turn.
	CurrentIdleCompactionTurn *CurrentIdleCompactionTurn
	// TriggerOrigin is how the run started (shared 0140). Empty means a
	// person at the UI. It is NOT part of the request digest: it describes
	// the caller, not the work, and adding it would make every replay that
	// crosses a deployment an idempotency conflict.
	TriggerOrigin executiondomain.TriggerOrigin
	// Release is the agent release the run executes (release.go); nil for
	// any other run. It is not part of the request digest: the release's
	// definition is already in Input.
	Release *ReleaseRun
	// AssertedScope bounds the run to the toolkit types a verified
	// delegation assertion names (ADR-0044 decision 4): a remote agent
	// cannot make the invoked agent do more than its own run may. nil for
	// every caller without an assertion. Not part of the request digest:
	// it describes the caller, not the work.
	AssertedScope *AssertedScope
	// Unattended is the run's chain admission (ADR-0045): the first run of
	// a chain, or a continuation. nil for a run without a grant. Not part
	// of the request digest by itself: the grant is in Input.
	Unattended *UnattendedAdmission
	// HandoffCompletion is the send this turn's admission completes
	// (ADR-0045 decision 8, handoff_continue.go); nil for every other run.
	// Not part of the request digest: the question id is derived from the
	// send.
	HandoffCompletion *HandoffCompletion
	// CloudThread: the turn is a new question of a thread handed off to the
	// cloud executor, which the resolve found CLOUD_IDLE (ADR-0034 decision
	// 7). The admission transaction checks CLOUD_IDLE again under the
	// handoff row's share lock, so the check and the start are one step
	// (ADR-0045 decision 9). Not part of the request digest.
	CloudThread bool
	// RunPolicy is the on_approval_required snapshot of a schedule's or a
	// trigger's turn on a handed-off thread (thread_run.go). The admission
	// transaction writes it after the CLOUD_IDLE fence. Only with
	// CloudThread; not part of the request digest.
	RunPolicy *UnattendedRunPolicy
	// Floor is the turn-taking write of the turn (floor.go): a new human
	// message's exchange and queued turns, or the start of a queued turn.
	// Only with CurrentTurn; not part of the request digest (it is derived
	// from the request).
	Floor *FloorAdmission
	// RootBudget initializes elitea_runtime.execution_root_budgets for this
	// execution when set (or automatically for Orchestrator runs).
	RootBudget *RootBudget
}

// AssertedScope is the toolkit scope of a verified delegation assertion.
type AssertedScope struct {
	// ToolkitTypes are canonical toolkit types (guardrails.CanonicalKey).
	ToolkitTypes []string
}

// ErrAssertedScopeExceeded refuses a run that would use a toolkit the
// caller's delegation assertion does not name.
var ErrAssertedScopeExceeded = errors.New("the invoked agent uses a toolkit outside the caller's asserted scope")

// AssertedScopeError names the first toolkit type outside the scope.
type AssertedScopeError struct{ ToolkitType string }

func (e *AssertedScopeError) Error() string {
	return ErrAssertedScopeExceeded.Error() + ": " + e.ToolkitType
}

func (e *AssertedScopeError) Unwrap() error { return ErrAssertedScopeExceeded }

// CheckAssertedScope intersects toolkit types with the asserted scope:
// every type must be in it. It is the one scope check of ADR-0044
// decision 4: the agent admission and the MCP endpoint's toolkit path both
// call it. A nil scope allows everything.
func CheckAssertedScope(scope *AssertedScope, toolkitTypes []string) error {
	if scope == nil {
		return nil
	}
	allowed := make(map[string]struct{}, len(scope.ToolkitTypes))
	for _, t := range scope.ToolkitTypes {
		allowed[t] = struct{}{}
	}
	for _, t := range toolkitTypes {
		if _, ok := allowed[t]; !ok {
			return &AssertedScopeError{ToolkitType: t}
		}
	}
	return nil
}

type Admission struct {
	// MemoryToolkitIDs are the memory toolkits the run was given, computed
	// once here from the server-frozen toolkit set (memoryToolkitIDs) and
	// stored on the execution; the vector claim token copies them.
	MemoryToolkitIDs []objectids.ToolkitID
	// ToolkitTypes are the canonical toolkit types (guardrails.CanonicalKey)
	// of the same frozen toolkit set, sub-agents included, sorted and
	// unique; never nil. The admission stores them on the execution
	// (execution_jobs.toolkit_types, shared 0201) so a toolkit_type
	// suspension can cancel the run while it is in flight.
	ToolkitTypes []string
	// NestedApplications are the saved agents and pipelines the run was
	// given as sub-agents: those of its frozen toolkit set and, with the
	// sub-agent walk (WithNestedMemoryToolkits), of every sub-agent below,
	// sorted and unique. The admission records them
	// (elitea_runtime.execution_nested_agents) so that stopping one of
	// these agents stops the run in flight.
	NestedApplications []objectids.ApplicationID
	// WakeApplicationID is the agent a fan-out wake resumes (the parked
	// run's frozen application); zero for any other run. The kill switch
	// checks the wake against it.
	WakeApplicationID     objectids.ApplicationID
	Record                executiondomain.Admission
	Binding               executiondomain.AgentExecutionBinding
	CurrentTurn           *CurrentApplicationTurn
	CurrentAdhocTurn      *CurrentAdhocTurn
	CurrentRegenerateTurn *CurrentRegenerateTurn
	CurrentContinueTurn   *CurrentContinueTurn
	CurrentFanoutWakeTurn *CurrentFanoutWakeTurn
	// CurrentIdleCompactionTurn: the transaction rechecks the idle row and
	// moves it to ADMITTED with the job (no transcript write).
	CurrentIdleCompactionTurn *CurrentIdleCompactionTurn
	// GovernedCredentials is the governed-credential-references freeze of a
	// bound agent's run (#1119); nil otherwise. The admission transaction
	// writes it into the run's security context.
	GovernedCredentials *GovernedCredentialFreeze
	// ReleaseID is the agent release the run executes (ADR-0040 decision
	// 2); zero for any other run. The admission writes it to
	// agent_execution_jobs.release_id.
	ReleaseID objectids.ReleaseID
	// BindingVersionID is the version whose agent binding the admission
	// binds when it differs from the run's version: the release's own
	// version row for a release run (release.go). Zero binds the run's
	// version.
	BindingVersionID objectids.ApplicationVersionID
	// Unattended is the chain admission (ADR-0045); the transaction writes
	// the chain row or the continuation's link.
	Unattended *UnattendedAdmission
	// HandoffCompletion: the transaction completes this send first and
	// starts the cloud turn on the new execution (handoff_continue.go).
	HandoffCompletion *HandoffCompletion
	// CloudThread: the transaction checks that the handed-off thread is
	// still CLOUD_IDLE before it writes the turn (SubmitRequest.CloudThread).
	CloudThread bool
	// RunPolicy: the transaction writes the thread's snapshot after the
	// fence (SubmitRequest.RunPolicy).
	RunPolicy *UnattendedRunPolicy
	// Floor: the transaction writes the turn-taking rows after the turn
	// (SubmitRequest.Floor).
	Floor *FloorAdmission
	// RootBudget: the transaction writes elitea_runtime.execution_root_budgets
	// when non-nil.
	RootBudget *RootBudget
}

// ApplicationID is the agent of the admission: the application of a current
// turn, a regeneration or a continuation; 0 for an ad hoc chat. The admission
// records it on the run (so an agent suspension can cancel it) and the kill
// switch's admission check keys an agent suspension on it.
func (a Admission) ApplicationID() objectids.ApplicationID {
	switch {
	case a.CurrentTurn != nil:
		return a.CurrentTurn.ApplicationID
	case a.CurrentRegenerateTurn != nil:
		return a.CurrentRegenerateTurn.ApplicationID
	case a.CurrentContinueTurn != nil:
		return a.CurrentContinueTurn.ApplicationID
	case a.CurrentIdleCompactionTurn != nil:
		// An idle compaction runs as the source's agent: the kill switch,
		// the gateway throttle and spend see it.
		return a.CurrentIdleCompactionTurn.ApplicationID
	}
	return objectids.ApplicationID{}
}

// ParticipantID is the chat participant the run answers as (shared 0227,
// ADR-0050 decision 7b): the target participant of a current turn, an ad hoc
// chat, a regeneration or a continuation; 0 for a fan-out wake and an idle
// compaction, which inherit the participant of the run they continue in the
// admission transaction. A turn with a participant here is that agent's new
// turn: it cancels the agent's armed idle check.
func (a Admission) ParticipantID() objectids.ParticipantID {
	switch {
	case a.CurrentTurn != nil:
		return a.CurrentTurn.TargetParticipantID
	case a.CurrentAdhocTurn != nil:
		return a.CurrentAdhocTurn.TargetParticipantID
	case a.CurrentRegenerateTurn != nil:
		return a.CurrentRegenerateTurn.TargetParticipantID
	case a.CurrentContinueTurn != nil:
		return a.CurrentContinueTurn.TargetParticipantID
	}
	return objectids.ParticipantID{}
}

// RunApplicationID is the agent whose suspension covers the run: the agent of
// ApplicationID, or the agent a fan-out wake resumes.
func (a Admission) RunApplicationID() objectids.ApplicationID {
	if id := a.ApplicationID(); id.Valid() {
		return id
	}
	return a.WakeApplicationID
}

type AtomicAdmissionStore interface {
	AdmitAgentExecution(context.Context, Admission) (executionapp.AdmissionOutcome, error)
}

type AdmissionService struct {
	store   AtomicAdmissionStore
	factory *InputBundleFactory
	now     func() time.Time
	newID   executionapp.IDGenerator
	// nested reads sub-agents' frozen toolkits (WithNestedMemoryToolkits).
	nested NestedApplicationTools
	// hiddenToolkits filters memory_toolkit_ids against project folder access
	// overrides for the acting user (WithHiddenMemoryToolkits, FU-353).
	hiddenToolkits HiddenMemoryToolkits
	// hiddenApps skips folder-hidden intermediate sub-agents during nested
	// memory-toolkit traversal (WithHiddenNestedApplications / FU-353-07).
	hiddenApps HiddenNestedApplications
	// retired refuses a run of a retired agent, or of one that nests a
	// retired agent (WithRetiredAgents, ADR-0050 decision 5g).
	retired RetiredAgents
	// governed freezes governed credential references (WithGovernedCredentials).
	governed *GovernedCredentials
	// modes resolves the runtime mode of each admission
	// (WithCredentialModes); nil keeps the flag-on behaviour of before the
	// mode existed, which is Enforce.
	modes *credentialModes
	// auditOnly records what Enforce would refuse while the mode is Audit
	// only (WithAuditOnlyEvaluator).
	auditOnly AuditOnlyEvaluator
	// preamble freezes the platform preamble into the input
	// (WithPlatformPreamble, ADR-0043 decision 3).
	preamble PlatformPreambleSource
	// toolSettings freezes the tool envelope under the platform's agents
	// ceilings into the input (WithToolEnvelope, ADR-0050 decision 3).
	toolSettings AgentToolSettingsSource
	// imageModels names a project's own image model for a run that has the
	// image_generation tool on (WithImageGenerationModel, issue 4233);
	// deploymentImageModel is the deployment's, which wins when set.
	imageModels          ProjectImageModelSource
	deploymentImageModel string
}

func NewAdmissionService(
	store AtomicAdmissionStore,
	factory *InputBundleFactory,
	now func() time.Time,
	newID executionapp.IDGenerator,
) (*AdmissionService, error) {
	if store == nil || factory == nil || newID == nil {
		return nil, errors.New("agent admission dependencies are required")
	}
	if now == nil {
		now = time.Now
	}
	return &AdmissionService{store: store, factory: factory, now: now, newID: newID}, nil
}

func (s *AdmissionService) Submit(
	ctx context.Context,
	request SubmitRequest,
) (executionapp.AdmissionOutcome, error) {
	if err := ctx.Err(); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	if !validAgentIdentity(request.Identity) ||
		request.IdempotencyKey == "" || len(request.IdempotencyKey) > 200 ||
		!agentCapability(request.CapabilityID) || !request.TriggerOrigin.Valid() {
		return executionapp.AdmissionOutcome{}, ErrInvalidAgentAdmission
	}
	if err := validateAuthoritativeInput(request.Input); err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("%w: %v", ErrInvalidAgentAdmission, err)
	}
	if err := validateAgentTurns(request, request.Input.GetExecutionGeneration()); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	// The request digest is the CLIENT's request: the governed freeze below
	// rewrites the input, and a reference rotated between an admission and
	// its retry must not turn the retry into an idempotency conflict.
	clientContent, err := proto.MarshalOptions{Deterministic: true}.Marshal(request.Input)
	if err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("%w: %v", ErrInvalidAgentAdmission, err)
	}
	requestDigest := agentRequestDigest(request, clientContent)
	idempotencyScope := request.Identity.TenantID + "/" + request.Identity.ResourceProjectID + "/" + request.Identity.ActorID
	var governed *GovernedCredentialFreeze
	if s.governed != nil {
		// A retry of a committed admission replays it before anything is
		// resolved: a grant revoked since must not refuse the retry.
		outcome, found, err := s.governed.replay(ctx, idempotencyScope, request.IdempotencyKey, requestDigest)
		if err != nil || found {
			return outcome, err
		}
		// Before the bundle is built: the frozen references are part of the
		// request entry, so the bundle digest covers them (#1119).
		//
		// The mode is resolved here, once (ADR-0039 Amendment 2): the freeze,
		// the pin and the security context of this admission all follow it.
		resolution := s.resolveCredentialMode(ctx, request)
		ctx = profile.WithResolution(ctx, resolution)
		input, freeze, err := s.freezeForMode(ctx, request, resolution)
		if err != nil {
			return executionapp.AdmissionOutcome{}, err
		}
		request.Input, governed = input, freeze
	}
	// Before the bundle is built, after the request digest: the frozen
	// preamble is part of the request entry, and a retry of the same request
	// stays the same request when the preamble changed in between.
	stamped, err := s.stampPlatformPreamble(ctx, request.Input)
	if err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	request.Input = stamped
	stamped, err = s.stampToolEnvelope(ctx, request.CapabilityID, request.Input)
	if err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	request.Input = stamped
	stamped, err = s.stampImageGenerationModel(ctx, request.Identity.ResourceProjectID, request.Input)
	if err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	request.Input = stamped
	stamped, err = stampRunClock(request.Input, s.now())
	if err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	request.Input = stamped
	bundle, binding, err := s.factory.Build(
		ctx, request.Input, request.ClientStreamID, request.ClientMessageID,
		request.SIOEvent,
	)
	if err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("%w: %v", ErrInvalidAgentAdmission, err)
	}

	executionID, commandID, outboxID, err := s.allocateAdmissionIDs()
	if err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	createdAt := s.now().UTC()
	record := executiondomain.Admission{
		IdempotencyScope: idempotencyScope,
		IdempotencyKey:   request.IdempotencyKey,
		RequestDigest:    requestDigest,
		InputBundle:      bundle.Clone(),
		Job: executiondomain.Job{
			ID:                  executionID,
			CommandID:           commandID,
			TenantID:            request.Identity.TenantID,
			ResourceProjectID:   request.Identity.ResourceProjectID,
			ProjectionProjectID: request.Identity.ProjectionProjectID,
			ActorID:             request.Identity.ActorID,
			CapabilityID:        request.CapabilityID,
			Generation:          1,
			State:               executiondomain.JobPending,
			CreatedAt:           createdAt,
			TriggerOrigin:       request.TriggerOrigin,
		},
		Outbox: executiondomain.OutboxRecord{
			ID:          outboxID,
			CommandID:   commandID,
			ExecutionID: executionID,
			Generation:  1,
			CreatedAt:   createdAt,
		},
	}
	if err := record.Validate(); err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("%w: %v", ErrInvalidAgentAdmission, err)
	}
	if err := binding.Validate(record.InputBundle); err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("%w: %v", ErrInvalidAgentAdmission, err)
	}

	memoryToolkits, toolkitTypes, nestedApplications, err := s.runToolkitSet(ctx, request)
	if err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	var wakeApplication objectids.ApplicationID
	if request.CurrentFanoutWakeTurn != nil && request.CapabilityID == executiondomain.AgentApplicationCapability {
		wakeApplication = frozenApplicationID(request.Input)
	}
	if err := CheckAssertedScope(request.AssertedScope, toolkitTypes); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	rootBudget := request.RootBudget.Clone()
	if rootBudget == nil && request.Input != nil && request.Input.GetOrchestratorConfig().GetEnabled() {
		if projectID, ok := objectids.Param[objectids.ProjectID](request.Identity.ResourceProjectID); ok {
			rootBudget = DefaultRootBudget(executionID, projectID, createdAt).
				WithDiscoveryLimits(request.Input.GetOrchestratorConfig().GetCapabilityList().GetLimits())
		}
	} else if rootBudget != nil && rootBudget.RootExecutionID == "" {
		rootBudget.RootExecutionID = executionID
	}
	outcome, err := s.store.AdmitAgentExecution(ctx, Admission{
		MemoryToolkitIDs:          memoryToolkits,
		ToolkitTypes:              toolkitTypes,
		NestedApplications:        nestedApplications,
		WakeApplicationID:         wakeApplication,
		Record:                    record,
		Binding:                   binding,
		CurrentTurn:               request.CurrentTurn.Clone(),
		CurrentAdhocTurn:          request.CurrentAdhocTurn.Clone(),
		CurrentRegenerateTurn:     request.CurrentRegenerateTurn.Clone(),
		CurrentContinueTurn:       request.CurrentContinueTurn.Clone(),
		CurrentFanoutWakeTurn:     request.CurrentFanoutWakeTurn.Clone(),
		CurrentIdleCompactionTurn: request.CurrentIdleCompactionTurn.Clone(),
		GovernedCredentials:       governed,
		ReleaseID:                 releaseID(request.Release),
		BindingVersionID:          bindingVersionID(request.Release, objectids.ApplicationVersionID{}),
		Unattended:                request.Unattended.Clone(),
		HandoffCompletion:         request.HandoffCompletion.Clone(),
		CloudThread:               request.CloudThread && request.HandoffCompletion == nil,
		RunPolicy:                 request.RunPolicy.Clone(),
		Floor:                     request.Floor.Clone(),
		RootBudget:                rootBudget,
	})
	if err != nil {
		logExecutionFault(withExecutionSupportRef(ctx, executionID), faults.ExecutionLaunchFailed, err,
			slog.String("execution_id", executionID),
			slog.String("capability_id", request.CapabilityID),
			slog.String("project_id", request.Identity.ResourceProjectID),
		)
		return executionapp.AdmissionOutcome{}, fmt.Errorf("admit agent execution: %w", err)
	}
	if outcome.ExecutionID == "" || outcome.CommandID == "" ||
		outcome.AdmittedAt.IsZero() || !outcome.Deadline.After(outcome.AdmittedAt) {
		return executionapp.AdmissionOutcome{}, errors.New("agent admission store returned invalid durable outcome")
	}
	return outcome, nil
}

// validateAgentTurns checks the current turn against the request; generation
// is the input's execution generation (the binding's client generation).
func validateAgentTurns(request SubmitRequest, generation string) error {
	// A send completes only with a new question of the conversation: a chat
	// turn or a model turn (handoff_continue.go).
	if request.HandoffCompletion != nil &&
		(!request.HandoffCompletion.Valid() || (request.CurrentTurn == nil && request.CurrentAdhocTurn == nil)) {
		return ErrInvalidAgentAdmission
	}
	// A thread run's snapshot is written after the CLOUD_IDLE fence, so it
	// comes only with a new question of a handed-off thread.
	if request.RunPolicy != nil && (!request.CloudThread || request.HandoffCompletion != nil ||
		(request.CurrentTurn == nil && request.CurrentAdhocTurn == nil)) {
		return ErrInvalidAgentAdmission
	}
	if request.Floor != nil && (request.CurrentTurn == nil ||
		(request.Floor.Exchange == nil) == (request.Floor.StartTurnQuestionID == "") ||
		(request.Floor.StartTurnQuestionID != "" && request.Floor.StartTurnQuestionID != request.IdempotencyKey) ||
		(request.Floor.Exchange != nil && request.Floor.Exchange.QuestionID != request.IdempotencyKey)) {
		return ErrInvalidAgentAdmission
	}
	if request.CurrentTurn != nil {
		if request.CapabilityID != executiondomain.AgentApplicationCapability ||
			request.CurrentRegenerateTurn != nil ||
			request.CurrentContinueTurn != nil ||
			request.CurrentTurn.Validate() != nil ||
			request.CurrentTurn.ResponseMessageID != request.ClientMessageID ||
			request.CurrentTurn.ConversationUUID != request.ClientStreamID ||
			request.CurrentTurn.QuestionID != generation {
			return ErrInvalidAgentAdmission
		}
	}
	if request.CurrentAdhocTurn != nil {
		if request.CurrentTurn != nil || request.CurrentRegenerateTurn != nil || request.CurrentContinueTurn != nil ||
			request.CapabilityID != executiondomain.AgentAdhocCapability ||
			request.CurrentAdhocTurn.Validate() != nil ||
			request.CurrentAdhocTurn.ResponseMessageID != request.ClientMessageID ||
			request.CurrentAdhocTurn.ConversationUUID != request.ClientStreamID ||
			request.CurrentAdhocTurn.QuestionID != generation {
			return ErrInvalidAgentAdmission
		}
	}
	if request.CurrentRegenerateTurn != nil {
		turn := request.CurrentRegenerateTurn
		if request.CurrentTurn != nil || request.CurrentAdhocTurn != nil || request.CurrentContinueTurn != nil ||
			turn.Validate() != nil || turn.ResponseMessageID != request.ClientMessageID ||
			turn.ConversationUUID != request.ClientStreamID ||
			turn.ExecutionGeneration != generation ||
			(turn.Kind == CurrentRegenerationApplication && request.CapabilityID != executiondomain.AgentApplicationCapability) ||
			(turn.Kind == CurrentRegenerationAdhoc && request.CapabilityID != executiondomain.AgentAdhocCapability) {
			return ErrInvalidAgentAdmission
		}
	}
	if request.CurrentContinueTurn != nil {
		turn := request.CurrentContinueTurn
		if request.CurrentTurn != nil || request.CurrentAdhocTurn != nil || request.CurrentRegenerateTurn != nil ||
			turn.Validate() != nil || turn.ProjectionResponseID() != request.ClientMessageID ||
			turn.ConversationUUID != request.ClientStreamID ||
			turn.ExecutionGeneration != generation ||
			request.SIOEvent != "chat_continue_predict" ||
			(turn.Kind == CurrentRegenerationApplication && request.CapabilityID != executiondomain.AgentApplicationCapability) ||
			(turn.Kind == CurrentRegenerationAdhoc && request.CapabilityID != executiondomain.AgentAdhocCapability) {
			return ErrInvalidAgentAdmission
		}
	}
	if request.CurrentFanoutWakeTurn != nil {
		turn := request.CurrentFanoutWakeTurn
		if request.CurrentTurn != nil || request.CurrentAdhocTurn != nil || request.CurrentRegenerateTurn != nil ||
			request.CurrentContinueTurn != nil || turn.Validate() != nil ||
			request.IdempotencyKey != FanoutWakeIdempotencyKey(turn.ResponseMessageID, turn.DecisionRevision) ||
			turn.ResponseMessageID != request.ClientMessageID || turn.ConversationUUID != request.ClientStreamID ||
			turn.ExecutionGeneration != generation || request.SIOEvent != "chat_continue_predict" ||
			turn.ProjectID.String() != request.Identity.ResourceProjectID ||
			turn.ActorUserID.String() != request.Identity.ActorID {
			return ErrInvalidAgentAdmission
		}
	}
	if request.CurrentIdleCompactionTurn != nil {
		turn := request.CurrentIdleCompactionTurn
		if request.CurrentTurn != nil || request.CurrentAdhocTurn != nil || request.CurrentRegenerateTurn != nil ||
			request.CurrentContinueTurn != nil || request.CurrentFanoutWakeTurn != nil ||
			request.HandoffCompletion != nil || request.CloudThread || request.RunPolicy != nil ||
			request.Unattended != nil || !sameReleaseRun(request.Release, turn.Release) || turn.Validate() != nil ||
			request.IdempotencyKey != IdleCompactionIdempotencyKey(turn.SourceExecutionID) ||
			turn.ResponseMessageID != request.ClientMessageID || turn.ConversationUUID != request.ClientStreamID ||
			turn.ExecutionGeneration != generation || request.SIOEvent != "chat_continue_predict" ||
			turn.ProjectID.String() != request.Identity.ResourceProjectID ||
			turn.ActorUserID.String() != request.Identity.ActorID ||
			turn.ApplicationID.Valid() != (request.CapabilityID == executiondomain.AgentApplicationCapability) {
			return ErrInvalidAgentAdmission
		}
	}
	return nil
}

func (s *AdmissionService) allocateAdmissionIDs() (string, string, string, error) {
	values := make([]string, 3)
	for index := range values {
		value, err := s.newID()
		if err != nil {
			return "", "", "", fmt.Errorf("generate agent admission ID: %w", err)
		}
		if value == "" {
			return "", "", "", errors.New("agent admission ID generator returned an empty ID")
		}
		values[index] = value
	}
	return values[0], values[1], values[2], nil
}

func validAgentIdentity(identity executionapp.AdmissionIdentity) bool {
	return identity.TenantID != "" && identity.ResourceProjectID != "" &&
		identity.ProjectionProjectID != "" && identity.ActorID != ""
}

func agentCapability(capabilityID string) bool {
	return capabilityID == executiondomain.AgentApplicationCapability ||
		capabilityID == executiondomain.AgentAdhocCapability
}

func agentRequestDigest(request SubmitRequest, content []byte) runtimedomain.Digest {
	values := [][]byte{
		[]byte(request.Identity.TenantID),
		[]byte(request.Identity.ResourceProjectID),
		[]byte(request.Identity.ProjectionProjectID),
		[]byte(request.Identity.ActorID),
		[]byte(request.CapabilityID),
		[]byte(request.ClientStreamID),
		[]byte(request.ClientMessageID),
		[]byte(request.SIOEvent),
		content,
	}
	material := make([]byte, 0, len(content))
	material = append(material, agentRequestDigestDomain...)
	for _, value := range values {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		material = append(material, length[:]...)
		material = append(material, value...)
	}
	return runtimedomain.SHA256(material)
}

// NestedApplicationTools reads the frozen `tools` of one saved application
// version from the tenant schema of projectID: the same server-side
// projection the nested-agent runtime route freezes a sub-agent from
// (storage.CurrentApplicationVersionSource), never anything the caller sent.
type NestedApplicationTools interface {
	NestedApplicationTools(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (json.RawMessage, error)
}

// WithNestedMemoryToolkits makes admission include the memory toolkits of the
// run's sub-agents (nested `application` entries, recursively) in the run's
// memory toolkits, read through tools. Without it only the run's own
// toolkits count.
func (s *AdmissionService) WithNestedMemoryToolkits(tools NestedApplicationTools) *AdmissionService {
	if s != nil && tools != nil {
		s.nested = tools
	}
	return s
}

// HiddenMemoryToolkits answers which of toolkitIDs project folder access hides
// from userID (repos.WorkerEgressSources.HiddenToolkits).
type HiddenMemoryToolkits interface {
	HiddenToolkits(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, toolkitIDs []objectids.ToolkitID) ([]objectids.ToolkitID, error)
}

// HiddenNestedApplications answers which of applicationIDs project folder
// access hides from userID (repos.WorkerEgressSources.HiddenApplications).
type HiddenNestedApplications interface {
	HiddenApplications(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, applicationIDs []objectids.ApplicationID) ([]objectids.ApplicationID, error)
}

// WithHiddenMemoryToolkits strips memory toolkits hidden from the acting user
// before writing execution_jobs.memory_toolkit_ids (FU-353 defense-in-depth).
// When filter also implements HiddenNestedApplications, folder-hidden
// intermediate sub-agents are skipped during nested memory-toolkit traversal.
func (s *AdmissionService) WithHiddenMemoryToolkits(filter HiddenMemoryToolkits) *AdmissionService {
	if s != nil && filter != nil {
		s.hiddenToolkits = filter
		if apps, ok := filter.(HiddenNestedApplications); ok {
			s.hiddenApps = apps
		}
	}
	return s
}

// WithHiddenNestedApplications skips folder-hidden intermediate sub-agents
// during nested memory-toolkit traversal (FU-353-07).
func (s *AdmissionService) WithHiddenNestedApplications(filter HiddenNestedApplications) *AdmissionService {
	if s != nil && filter != nil {
		s.hiddenApps = filter
	}
	return s
}

// RetiredAgents answers which of a project's agents are retired (or
// deleted): repos.AgentWorkforce.
type RetiredAgents interface {
	RetiredAgents(ctx context.Context, projectID objectids.ProjectID, applicationIDs []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error)
}

// WithRetiredAgents makes admission refuse a run of a retired agent
// (agent_retired) and a run whose frozen toolkit set nests one, at any depth
// the sub-agent walk reads (nested_agent_retired).
func (s *AdmissionService) WithRetiredAgents(retired RetiredAgents) *AdmissionService {
	if s != nil && retired != nil {
		s.retired = retired
	}
	return s
}

// requestApplicationID is the agent the request runs as (Admission.ApplicationID).
func requestApplicationID(request SubmitRequest) objectids.ApplicationID {
	switch {
	case request.CurrentTurn != nil:
		return request.CurrentTurn.ApplicationID
	case request.CurrentRegenerateTurn != nil:
		return request.CurrentRegenerateTurn.ApplicationID
	case request.CurrentContinueTurn != nil:
		return request.CurrentContinueTurn.ApplicationID
	case request.CurrentIdleCompactionTurn != nil:
		return request.CurrentIdleCompactionTurn.ApplicationID
	}
	return objectids.ApplicationID{}
}

// checkRetired refuses a retired agent or a retired sub-agent.
func (s *AdmissionService) checkRetired(ctx context.Context, request SubmitRequest, children []objectids.ApplicationID) error {
	if s.retired == nil {
		return nil
	}
	project, ok := objectids.Param[objectids.ProjectID](request.Identity.ResourceProjectID)
	if !ok {
		return nil
	}
	own := requestApplicationID(request)
	if own.IsZero() && request.CurrentFanoutWakeTurn != nil && request.CapabilityID == executiondomain.AgentApplicationCapability {
		// A fan-out wake carries no application id of its own; the parked
		// run's frozen application names the agent it resumes, and a
		// retired agent's parked wake is refused like any start of it.
		own = frozenApplicationID(request.Input)
	}
	ids := append([]objectids.ApplicationID{}, children...)
	if own.Valid() {
		ids = append(ids, own)
	}
	if len(ids) == 0 {
		return nil
	}
	retired, err := s.retired.RetiredAgents(ctx, project, ids)
	if err != nil {
		return fmt.Errorf("read the retired agents: %w", err)
	}
	if own.Valid() && retired[own] {
		return &agentworkforce.RetiredError{ApplicationID: own}
	}
	for _, child := range children {
		if retired[child] {
			return &agentworkforce.RetiredError{ApplicationID: child, Nested: true}
		}
	}
	return nil
}

// The bounds of the sub-agent walk: the platform's nesting hop limit and a
// cap on distinct child versions read for one admission.
const (
	maxNestedMemoryDepth    = 25
	maxNestedMemoryVersions = 100
)

// runToolkitSet is the run's memory toolkits and the canonical toolkit
// types of the same set (Admission.ToolkitTypes): its own entries
// (memoryToolkitIDs) and, with WithNestedMemoryToolkits, those of every
// sub-agent its frozen toolkit set names, read from the run's project. A
// read failure fails the admission: the execution is never stored with a
// guessed set.
func (s *AdmissionService) runToolkitSet(ctx context.Context, request SubmitRequest) ([]objectids.ToolkitID, []string, []objectids.ApplicationID, error) {
	raw, err := frozenToolkitsRaw(request.CapabilityID, request.Input)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: %v", ErrInvalidAgentAdmission, err)
	}
	ids, children, err := toolkitEntries(raw)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: %v", ErrInvalidAgentAdmission, err)
	}
	types := toolkitTypeEntries(raw)
	if s.nested == nil || len(children) == 0 {
		if err := s.checkRetired(ctx, request, childApplications(children)); err != nil {
			return nil, nil, nil, err
		}
		filtered, err := s.filterHiddenMemoryToolkits(ctx, request, ids)
		if err != nil {
			return nil, nil, nil, err
		}
		return filtered, finishToolkitTypes(types), childApplications(children), nil
	}
	project, ok := objectids.Param[objectids.ProjectID](request.Identity.ResourceProjectID)
	if !ok {
		return nil, nil, nil, ErrInvalidAgentAdmission
	}
	seen := map[childRef]bool{}
	frontier := children
	for depth := 0; len(frontier) > 0; depth++ {
		if depth >= maxNestedMemoryDepth {
			return nil, nil, nil, fmt.Errorf("%w: sub-agents nest deeper than %d", ErrInvalidAgentAdmission, maxNestedMemoryDepth)
		}
		var unseen []childRef
		for _, child := range frontier {
			if seen[child] {
				continue
			}
			seen[child] = true
			if len(seen) > maxNestedMemoryVersions {
				return nil, nil, nil, fmt.Errorf("%w: more than %d sub-agent versions", ErrInvalidAgentAdmission, maxNestedMemoryVersions)
			}
			unseen = append(unseen, child)
		}
		hiddenApps, err := s.hiddenNestedAppsForLevel(ctx, project, request, unseen)
		if err != nil {
			return nil, nil, nil, err
		}
		var next []childRef
		for _, child := range unseen {
			if hiddenApps[child.Application] {
				continue
			}
			tools, err := s.nested.NestedApplicationTools(ctx, project, child.Application, child.Version)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("read a sub-agent's toolkits for the run's memory toolkits: %w", err)
			}
			childIDs, grandchildren, err := toolkitEntries(tools)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("%w: a sub-agent's frozen toolkit set: %v", ErrInvalidAgentAdmission, err)
			}
			ids = append(ids, childIDs...)
			types = append(types, toolkitTypeEntries(tools)...)
			next = append(next, grandchildren...)
		}
		frontier = next
	}
	nestedApplications := make([]objectids.ApplicationID, 0, len(seen))
	for child := range seen {
		nestedApplications = append(nestedApplications, child.Application)
	}
	slices.SortFunc(nestedApplications, objectids.Compare[objectids.ApplicationID])
	if err := s.checkRetired(ctx, request, slices.Compact(nestedApplications)); err != nil {
		return nil, nil, nil, err
	}
	slices.SortFunc(ids, objectids.Compare[objectids.ToolkitID])
	ids = slices.Compact(ids)
	filtered, err := s.filterHiddenMemoryToolkits(ctx, request, ids)
	if err != nil {
		return nil, nil, nil, err
	}
	return filtered, finishToolkitTypes(types), slices.Compact(nestedApplications), nil
}

// hiddenNestedAppsForLevel returns the folder-hidden application ids in level
// for the acting user (FU-353-07). Fails closed on lookup error or malformed
// actor ids.
func (s *AdmissionService) hiddenNestedAppsForLevel(ctx context.Context, project objectids.ProjectID, request SubmitRequest, level []childRef) (map[objectids.ApplicationID]bool, error) {
	if s.hiddenApps == nil || len(level) == 0 {
		return nil, nil
	}
	actor, hasActor, err := parseStrictAdmissionActorID(request.Identity.ActorID)
	if err != nil {
		return nil, ErrInvalidAgentAdmission
	}
	if !hasActor {
		return nil, nil
	}
	appIDs := childApplications(level)
	appIDs = slices.Compact(appIDs)
	hidden, err := s.hiddenApps.HiddenApplications(ctx, project, actor, appIDs)
	if err != nil {
		return nil, fmt.Errorf("filter hidden nested applications for actor: %w", err)
	}
	if len(hidden) == 0 {
		return nil, nil
	}
	out := make(map[objectids.ApplicationID]bool, len(hidden))
	for _, id := range hidden {
		out[id] = true
	}
	return out, nil
}

// filterHiddenMemoryToolkits removes any memory toolkit hidden from the acting
// user by project folder access rules. Fails closed on read errors or malformed
// actor ids.
func (s *AdmissionService) filterHiddenMemoryToolkits(ctx context.Context, request SubmitRequest, ids []objectids.ToolkitID) ([]objectids.ToolkitID, error) {
	if s.hiddenToolkits == nil || len(ids) == 0 {
		return ids, nil
	}
	project, ok := objectids.Param[objectids.ProjectID](request.Identity.ResourceProjectID)
	if !ok {
		return nil, ErrInvalidAgentAdmission
	}
	actor, hasActor, err := parseStrictAdmissionActorID(request.Identity.ActorID)
	if err != nil {
		return nil, ErrInvalidAgentAdmission
	}
	if !hasActor {
		return ids, nil
	}
	hidden, err := s.hiddenToolkits.HiddenToolkits(ctx, project, actor, ids)
	if err != nil {
		return nil, fmt.Errorf("filter hidden memory toolkits for actor: %w", err)
	}
	if len(hidden) == 0 {
		return ids, nil
	}
	drop := make(map[objectids.ToolkitID]bool, len(hidden))
	for _, id := range hidden {
		drop[id] = true
	}
	out := make([]objectids.ToolkitID, 0, len(ids))
	for _, id := range ids {
		if !drop[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

func parseStrictAdmissionActorID(raw string) (objectids.UserID, bool, error) {
	if raw == "" {
		return objectids.UserID{}, false, nil
	}
	parsed, err := objectids.ParseUserID(raw)
	if err != nil || !parsed.Valid() {
		return objectids.UserID{}, false, errors.New("malformed actor id")
	}
	return parsed, true, nil
}

// childApplications is the application ids of sub-agent references.
func childApplications(children []childRef) []objectids.ApplicationID {
	out := make([]objectids.ApplicationID, 0, len(children))
	for _, child := range children {
		out = append(out, child.Application)
	}
	slices.SortFunc(out, objectids.Compare[objectids.ApplicationID])
	return slices.Compact(out)
}

// memoryToolkitIDs lists the memory toolkits of an agent run's OWN frozen
// toolkit set (frozenToolkitSet without the sub-agents).
func memoryToolkitIDs(capabilityID string, input *runtimev1.AgentExecutionInputV1) ([]objectids.ToolkitID, error) {
	ids, _, err := frozenToolkitSet(capabilityID, input)
	return ids, err
}

// frozenToolkitSet reads the toolkit set Main froze for an agent run: the
// top-level entries of the frozen version's `tools` (an application run,
// `application.version_details.tools`) or of the input's `tools` (an ad-hoc
// run). These are exactly the references the worker materializes toolkits
// from, and Main built them from the project's own elitea_tools rows
// (FreezeCurrentApplicationVersion). It returns the memory toolkit ids (an
// entry of type "memory" with a positive integer `id`) and the sub-agents
// (entries of type "application" naming an application and version id).
// Nothing nested inside an entry is read, so text the caller supplied (user
// input, chat history, a tool's settings or arguments) can never add one. A
// frozen set that cannot be decoded fails the admission.
func frozenToolkitSet(capabilityID string, input *runtimev1.AgentExecutionInputV1) ([]objectids.ToolkitID, []childRef, error) {
	raw, err := frozenToolkitsRaw(capabilityID, input)
	if err != nil {
		return nil, nil, err
	}
	return toolkitEntries(raw)
}

// FrozenToolkitTypes is the canonical toolkit types of an agent run's OWN
// frozen toolkit set (its sub-agents are not read). The kill switch uses it
// for a run admitted before execution_jobs.toolkit_types existed, from the
// input stored with the run.
func FrozenToolkitTypes(capabilityID string, input *runtimev1.AgentExecutionInputV1) ([]string, error) {
	raw, err := frozenToolkitsRaw(capabilityID, input)
	if err != nil {
		return nil, err
	}
	if _, _, err := toolkitEntries(raw); err != nil {
		return nil, err
	}
	return finishToolkitTypes(toolkitTypeEntries(raw)), nil
}

// FrozenTools is the run's OWN frozen `tools` list, as the worker
// materializes it. The delegation assertion mint reads the MCP endpoints
// admitted in a run from it (ADR-0044 decision 4).
func FrozenTools(capabilityID string, input *runtimev1.AgentExecutionInputV1) (json.RawMessage, error) {
	return frozenToolkitsRaw(capabilityID, input)
}

// toolkitTypeEntries is the canonical `type` of each top-level entry of one
// frozen `tools` list. An entry that cannot be read names no type, as
// toolkitEntries skips it.
func toolkitTypeEntries(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var tools []json.RawMessage
	if json.Unmarshal(raw, &tools) != nil {
		return nil
	}
	types := make([]string, 0, len(tools))
	for _, entry := range tools {
		var tool struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(entry, &tool) != nil {
			continue
		}
		if key := guardrails.CanonicalKey(tool.Type); key != "" {
			types = append(types, key)
		}
	}
	return types
}

// finishToolkitTypes sorts and de-duplicates; never nil.
func finishToolkitTypes(types []string) []string {
	if len(types) == 0 {
		return []string{}
	}
	slices.Sort(types)
	return slices.Compact(types)
}

// frozenToolkitsRaw is the frozen `tools` list frozenToolkitSet reads.
// frozenApplicationID is the frozen application's id, 0 when the input has
// none or it is not readable.
func frozenApplicationID(input *runtimev1.AgentExecutionInputV1) objectids.ApplicationID {
	if input == nil || len(input.GetApplication()) == 0 {
		return objectids.ApplicationID{}
	}
	var application struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(input.GetApplication(), &application) != nil {
		return objectids.ApplicationID{}
	}
	id, _ := jsonID[objectids.ApplicationID](application.ID)
	return id
}

func frozenToolkitsRaw(capabilityID string, input *runtimev1.AgentExecutionInputV1) (json.RawMessage, error) {
	if input == nil {
		return nil, nil
	}
	var raw []byte
	switch capabilityID {
	case executiondomain.AgentApplicationCapability:
		var application struct {
			VersionDetails *struct {
				Tools json.RawMessage `json:"tools"`
			} `json:"version_details"`
		}
		if len(input.GetApplication()) != 0 {
			if err := json.Unmarshal(input.GetApplication(), &application); err != nil {
				return nil, fmt.Errorf("the frozen application is not readable: %w", err)
			}
		}
		if application.VersionDetails != nil {
			raw = application.VersionDetails.Tools
		}
	case executiondomain.AgentAdhocCapability:
		raw = input.GetTools()
	}
	return raw, nil
}

// toolkitEntries reads one frozen `tools` list: the memory toolkit ids and
// the sub-agent (application id, version id) pairs of its top-level entries.
func toolkitEntries(raw json.RawMessage) ([]objectids.ToolkitID, []childRef, error) {
	ids := []objectids.ToolkitID{}
	if len(raw) == 0 || string(raw) == "null" {
		return ids, nil, nil
	}
	var tools []json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, nil, fmt.Errorf("the frozen toolkit set is not a list: %w", err)
	}
	var children []childRef
	for _, entry := range tools {
		var tool struct {
			Type     string          `json:"type"`
			ID       json.RawMessage `json:"id"`
			Settings struct {
				ApplicationID json.RawMessage `json:"application_id"`
				VersionID     json.RawMessage `json:"application_version_id"`
			} `json:"settings"`
		}
		if json.Unmarshal(entry, &tool) != nil {
			continue
		}
		switch tool.Type {
		case "memory":
			if id, ok := jsonID[objectids.ToolkitID](tool.ID); ok && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		case "application":
			application, okApplication := jsonID[objectids.ApplicationID](tool.Settings.ApplicationID)
			version, okVersion := jsonID[objectids.ApplicationVersionID](tool.Settings.VersionID)
			if okApplication && okVersion {
				children = append(children, childRef{Application: application, Version: version})
			}
		}
	}
	slices.SortFunc(ids, objectids.Compare[objectids.ToolkitID])
	return ids, children, nil
}

// childRef is a sub-agent entry of a frozen toolkit set: the application and
// the version the run froze.
type childRef struct {
	Application objectids.ApplicationID
	Version     objectids.ApplicationVersionID
}

// jsonID is a JSON string that holds a GUID of the kind T. A number, other
// text and the nil GUID are not an id.
func jsonID[T ~[16]byte](raw json.RawMessage) (T, bool) {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return T{}, false
	}
	return objectids.Param[T](text)
}
