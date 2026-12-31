package output

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	configurationdomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/configurations"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/outputcontract"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runcaps"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/depfailure"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/nodeevent"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/workloadauth"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type WorkloadAuthorizer interface {
	// AuthorizeOutput derives the authenticated connection peer from ctx and
	// verifies that it owns the referenced persisted workload session and
	// producer. The frame fields are never treated as authenticated identity.
	AuthorizeOutput(ctx context.Context, workloadSessionID, producerID string) (workloadIdentity string, err error)
}

type ValidationIngestor interface {
	Ingest(ctx context.Context, frame outputapp.ConfigurationValidationFrame) (outputapp.ProjectionOutcome, error)
}

type RuntimeFailureIngestor interface {
	IngestFailure(ctx context.Context, frame outputapp.RuntimeFailureFrame) (outputapp.ProjectionOutcome, error)
}

type IndexIngestIngestor interface {
	IngestIndex(ctx context.Context, frame outputapp.IndexIngestFrame) (outputapp.ProjectionOutcome, error)
}

type AgentExecutionIngestor interface {
	IngestAgent(ctx context.Context, frame outputapp.AgentExecutionFrame) (outputapp.ProjectionOutcome, error)
}

type ToolkitExecuteReadIngestor interface {
	IngestToolkitExecuteRead(ctx context.Context, frame outputapp.ToolkitExecuteReadFrame) (outputapp.ProjectionOutcome, error)
}

type NodeEventIngestor interface {
	IngestNodeEvent(ctx context.Context, frame outputapp.NodeEventFrame) (outputapp.ProjectionOutcome, error)
}

type ServerConfig struct {
	OutputSchemaRevision string
	MaxFrameBytes        int
	CreditFrames         uint32
	CreditBytes          uint64
}

type Server struct {
	runtimev1.UnimplementedExecutionOutputServiceServer

	config     ServerConfig
	authorizer WorkloadAuthorizer
	ingestor   ValidationIngestor
	failures   RuntimeFailureIngestor
	indexes    IndexIngestIngestor
	agents     AgentExecutionIngestor
	toolkits   ToolkitExecuteReadIngestor
	nodeEvents NodeEventIngestor
	// toolRuns is composed through WithToolkitCallTool rather than positionally;
	// see toolkit_call_tool.go for why.
	toolRuns  ToolkitCallToolIngestor
	discovery ToolkitAvailableToolsIngestor
	// refusals receives the authentication refusals of Publish (ADR-0058
	// E2.4b, WithRefusalSignals); nil sends nothing.
	refusals runtimesignal.Sink
	// signals stores the worker's security signal frames (ADR-0058 E3.1,
	// WithSecuritySignals); nil refuses them.
	signals runtimesignal.WorkerSignalStore
	// credentialAuthorization admits terminal state
	// PAUSED_CREDENTIAL_AUTHORIZATION (WithCredentialAuthorizationPause).
	// False refuses it, as before the state existed.
	credentialAuthorization bool
}

func NewServer(config ServerConfig, authorizer WorkloadAuthorizer, ingestor ValidationIngestor, failures RuntimeFailureIngestor) (*Server, error) {
	return newServer(config, authorizer, ingestor, failures, nil, nil, nil, nil)
}

// NewServerWithIndexIngest adds the typed index.ingest.v1 terminal-output
// boundary. The original constructor remains available so production
// composition can be migrated separately and explicitly.
func NewServerWithIndexIngest(config ServerConfig, authorizer WorkloadAuthorizer, ingestor ValidationIngestor, failures RuntimeFailureIngestor, indexes IndexIngestIngestor) (*Server, error) {
	if indexes == nil {
		return nil, errors.New("index ingest output ingestor is required")
	}
	return newServer(config, authorizer, ingestor, failures, indexes, nil, nil, nil)
}

// NewServerWithIndexIngestAndNodeEvents adds current-NodeEvent progress to the
// index output stream while retaining the existing terminal result boundary.
func NewServerWithIndexIngestAndNodeEvents(config ServerConfig, authorizer WorkloadAuthorizer, ingestor ValidationIngestor, failures RuntimeFailureIngestor, indexes IndexIngestIngestor, nodeEvents NodeEventIngestor) (*Server, error) {
	if indexes == nil || nodeEvents == nil {
		return nil, errors.New("index ingest and node event output ingestors are required")
	}
	return newServer(config, authorizer, ingestor, failures, indexes, nil, nil, nodeEvents)
}

// NewServerWithAgentAndNodeEvents composes agent execution independently of
// indexing. Both capabilities may share the authenticated output listener,
// but neither is an enablement prerequisite for the other.
func NewServerWithAgentAndNodeEvents(config ServerConfig, authorizer WorkloadAuthorizer, ingestor ValidationIngestor, failures RuntimeFailureIngestor, agents AgentExecutionIngestor, nodeEvents NodeEventIngestor) (*Server, error) {
	if agents == nil || nodeEvents == nil {
		return nil, errors.New("agent and node event output ingestors are required")
	}
	return newServer(config, authorizer, ingestor, failures, nil, agents, nil, nodeEvents)
}

// NewServerWithAgentToolkitAndNodeEvents composes agent execution and direct
// read-tool output when indexing is disabled. Toolkit execution shares the
// authenticated listener, but it keeps its own typed result projector and has
// no node-event stream of its own.
func NewServerWithAgentToolkitAndNodeEvents(
	config ServerConfig,
	authorizer WorkloadAuthorizer,
	ingestor ValidationIngestor,
	failures RuntimeFailureIngestor,
	agents AgentExecutionIngestor,
	toolkits ToolkitExecuteReadIngestor,
	nodeEvents NodeEventIngestor,
) (*Server, error) {
	if agents == nil || toolkits == nil || nodeEvents == nil {
		return nil, errors.New("agent, direct toolkit and node event output ingestors are required")
	}
	return newServer(config, authorizer, ingestor, failures, nil, agents, toolkits, nodeEvents)
}

// NewServerWithIndexAgentAndNodeEvents composes the two progress-capable
// worker capabilities on the same authenticated output listener.
func NewServerWithIndexAgentAndNodeEvents(config ServerConfig, authorizer WorkloadAuthorizer, ingestor ValidationIngestor, failures RuntimeFailureIngestor, indexes IndexIngestIngestor, agents AgentExecutionIngestor, nodeEvents NodeEventIngestor) (*Server, error) {
	if indexes == nil || agents == nil || nodeEvents == nil {
		return nil, errors.New("index, agent and node event output ingestors are required")
	}
	return newServer(config, authorizer, ingestor, failures, indexes, agents, nil, nodeEvents)
}

// NewServerWithIndexAgentToolkitAndNodeEvents composes direct read-tool output
// without granting it agent trace or indexing semantics.
func NewServerWithIndexAgentToolkitAndNodeEvents(
	config ServerConfig,
	authorizer WorkloadAuthorizer,
	ingestor ValidationIngestor,
	failures RuntimeFailureIngestor,
	indexes IndexIngestIngestor,
	agents AgentExecutionIngestor,
	toolkits ToolkitExecuteReadIngestor,
	nodeEvents NodeEventIngestor,
) (*Server, error) {
	if indexes == nil || agents == nil || toolkits == nil || nodeEvents == nil {
		return nil, errors.New("index, agent, direct toolkit and node event output ingestors are required")
	}
	return newServer(config, authorizer, ingestor, failures, indexes, agents, toolkits, nodeEvents)
}

func newServer(config ServerConfig, authorizer WorkloadAuthorizer, ingestor ValidationIngestor, failures RuntimeFailureIngestor, indexes IndexIngestIngestor, agents AgentExecutionIngestor, toolkits ToolkitExecuteReadIngestor, nodeEvents NodeEventIngestor) (*Server, error) {
	if authorizer == nil || ingestor == nil || failures == nil {
		return nil, errors.New("output authorizer, validation ingestor and runtime failure ingestor are required")
	}
	if config.OutputSchemaRevision == "" || config.MaxFrameBytes <= 0 || config.CreditFrames == 0 || config.CreditBytes == 0 {
		return nil, errors.New("output schema and limits are required")
	}
	return &Server{config: config, authorizer: authorizer, ingestor: ingestor, failures: failures, indexes: indexes, agents: agents, toolkits: toolkits, nodeEvents: nodeEvents}, nil
}

// outputService is the gRPC service Publish belongs to.
var outputService = runtimev1.ExecutionOutputService_ServiceDesc.ServiceName

// WithRefusalSignals gives the server the sink of its authentication
// refusals (ADR-0058 E2.4b, #2361): a frame answered AUTHENTICATION_FAILED
// hands one runtimesignal.Refusal to sink. Nil sends nothing. The sink never
// blocks; the acknowledgement is the same with or without it.
func (s *Server) WithRefusalSignals(sink runtimesignal.Sink) *Server {
	s.refusals = sink
	return s
}

func (s *Server) Publish(stream grpc.BidiStreamingServer[runtimev1.ExecutionOutputFrameV1, runtimev1.ExecutionOutputAckV1]) error {
	// The worker must receive credit before it can legally send its first
	// frame. Sending this transport-only acknowledgement first avoids the
	// zero-credit bidi-stream deadlock without trusting caller identity.
	if err := stream.Send(&runtimev1.ExecutionOutputAckV1{
		CreditFrames: s.config.CreditFrames,
		CreditBytes:  s.config.CreditBytes,
		DesiredState: runtimev1.DesiredExecutionStateV1_DESIRED_EXECUTION_STATE_V1_RUNNING,
	}); err != nil {
		return err
	}

	streamCtx := extractOutputTraceContext(stream.Context())

	for {
		message, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}

		identity := message.GetIdentity()
		wireFence := message.GetFence()
		if identity == nil || wireFence == nil {
			faults.Log(streamCtx, slog.Default(), slog.LevelWarn, faults.New(
				faults.OutputFrameRejected,
				outputapp.ErrInvalidValidationOutput,
				appendOutputTraceAttrs(streamCtx,
					slog.String("event_type", message.GetEventType().String()),
					slog.Uint64("sequence", message.GetSequence()),
				)...,
			))
			if err := stream.Send(rejectionAck(message, runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The output frame is malformed.", false)); err != nil {
				return err
			}
			return nil
		}
		workloadIdentity, err := s.authorizer.AuthorizeOutput(streamCtx, wireFence.GetWorkloadSessionId(), wireFence.GetProducerId())
		if err != nil || workloadIdentity == "" {
			// Refused either way, before any ingest. Only an unreadable session
			// registry (a database restart or recovery) is retryable, so the
			// Worker resends this exact frame within its lease (FU-275).
			code, safeMessage, retryable := runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHENTICATION_FAILED, "The output workload session is not accepted.", false
			faultCode := faults.OutputAuthorizationFailed
			if workloadauth.SessionStoreUnavailable(err) {
				code, safeMessage, retryable = runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE, "The output workload session store is temporarily unavailable.", true
				faultCode = faults.WorkloadSessionStoreUnavailable
			} else {
				// The non-retryable refusal is a security signal; the
				// retryable one is a dependency fault and gives none.
				runtimesignal.Emit(streamCtx, s.refusals, runtimesignal.PlaneOutput, outputService, "Publish", runtimesignal.ReasonWorkloadSessionNotAccepted, identity.GetExecutionId())
			}
			faults.Log(streamCtx, slog.Default(), slog.LevelWarn, faults.New(
				faultCode,
				err,
				appendOutputTraceAttrs(streamCtx,
					slog.Uint64("generation", identity.GetGeneration()),
					slog.String("event_type", message.GetEventType().String()),
					slog.Uint64("sequence", message.GetSequence()),
				)...,
			))
			if err := stream.Send(rejectionAck(message, code, safeMessage, retryable)); err != nil {
				return err
			}
			return nil
		}

		msgCtx := withVerifiedExecutionSupportRef(streamCtx, identity.GetExecutionId())
		if isSecuritySignalFrame(message) {
			// A signal frame is not run state: its own logical stream and
			// sequence, accepted after its lease ended, and never subject to
			// the run stream's committed-sequence and terminal rules below
			// (security_signal.go).
			done, err := s.publishSecuritySignal(msgCtx, stream, message, workloadIdentity)
			if err != nil || done {
				return err
			}
			continue
		}
		outcome, err := s.ingestMessage(msgCtx, message, workloadIdentity)
		if err != nil {
			code, safeMessage, retryable := safeOutputError(err)
			level := slog.LevelWarn
			if code == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INTERNAL {
				level = slog.LevelError
			}
			faults.Log(msgCtx, slog.Default(), level, faults.New(
				faults.OutputFrameRejected,
				err,
				appendOutputTraceAttrs(msgCtx,
					slog.String("execution_id", identity.GetExecutionId()),
					slog.Uint64("generation", identity.GetGeneration()),
					slog.String("event_type", message.GetEventType().String()),
					slog.Uint64("sequence", message.GetSequence()),
					slog.Uint64("handoff_watermark", message.GetClaimHandoffWatermark()),
					slog.Bool("terminal", message.GetTerminal()),
					slog.String("error_code", code.String()),
					slog.Bool("retryable", retryable),
				)...,
			))
			ack := rejectionAck(message, code, safeMessage, retryable)
			if errors.Is(err, outputapp.ErrOutputCancelled) {
				// This exact, fully bound response is the output linearization
				// result. A worker may replace its local terminal frame only after
				// validating every binding below; a generic stale/network error is
				// deliberately insufficient.
				ack.DesiredState = runtimev1.DesiredExecutionStateV1_DESIRED_EXECUTION_STATE_V1_CANCELLED
			} else if errors.Is(err, outputapp.ErrOutputDeadlineExceeded) {
				// The database clock rejected this exact first output while its
				// authority remained live. This bound marker permits replacement
				// only with the canonical deadline failure.
				ack.DesiredState = runtimev1.DesiredExecutionStateV1_DESIRED_EXECUTION_STATE_V1_RUNNING
			}
			if err := stream.Send(ack); err != nil {
				return err
			}
			return nil
		}
		if outcome.CommittedSequence != message.GetSequence() {
			faults.Log(msgCtx, slog.Default(), slog.LevelWarn, faults.New(
				faults.OutputFrameRejected,
				outputapp.ErrInvalidValidationOutput,
				appendOutputTraceAttrs(msgCtx,
					slog.String("execution_id", identity.GetExecutionId()),
					slog.Uint64("generation", identity.GetGeneration()),
					slog.String("event_type", message.GetEventType().String()),
					slog.Uint64("sequence", message.GetSequence()),
					slog.Uint64("committed_sequence", outcome.CommittedSequence),
				)...,
			))
			if err := stream.Send(rejectionAck(message, runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The durable output sequence is not contiguous.", false)); err != nil {
				return err
			}
			return nil
		}

		ack := &runtimev1.ExecutionOutputAckV1{
			StreamId:                    message.GetStreamId(),
			Identity:                    proto.Clone(identity).(*runtimev1.ExecutionIdentityV1),
			Fence:                       proto.Clone(wireFence).(*runtimev1.ExecutionFenceV1),
			CommittedContiguousSequence: outcome.CommittedSequence,
			ClaimHandoffWatermark:       message.GetClaimHandoffWatermark(),
			CreditFrames:                s.config.CreditFrames,
			CreditBytes:                 s.config.CreditBytes,
			DesiredState:                runtimev1.DesiredExecutionStateV1_DESIRED_EXECUTION_STATE_V1_RUNNING,
		}
		if err := stream.Send(ack); err != nil {
			return err
		}
		if message.GetTerminal() {
			// A durable terminal acknowledgement closes the logical stream and
			// prevents a second terminal frame. Non-terminal NodeEvents continue
			// under the replenished credit returned above.
			return nil
		}
	}
}

func (s *Server) ingestMessage(ctx context.Context, message *runtimev1.ExecutionOutputFrameV1, workloadIdentity string) (outputapp.ProjectionOutcome, error) {
	switch message.GetEventType() {
	case runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_CONFIGURATION_VALIDATION_RESULT:
		frame, err := s.validationFrame(message, workloadIdentity)
		if err != nil {
			return outputapp.ProjectionOutcome{}, err
		}
		return s.ingestor.Ingest(ctx, frame)
	case runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_RUNTIME_ERROR:
		frame, err := s.runtimeFailureFrame(message, workloadIdentity)
		if err != nil {
			return outputapp.ProjectionOutcome{}, err
		}
		outcome, err := s.failures.IngestFailure(ctx, frame)
		if err == nil {
			logRuntimeFailureRecorded(ctx, frame)
		}
		return outcome, err
	case runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_INDEX_INGEST_RESULT:
		if s.indexes == nil {
			return outputapp.ProjectionOutcome{}, outputapp.ErrInvalidIndexIngestOutput
		}
		frame, err := s.indexIngestFrame(message, workloadIdentity)
		if err != nil {
			return outputapp.ProjectionOutcome{}, err
		}
		return s.indexes.IngestIndex(ctx, frame)
	case runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_AGENT_EXECUTION_RESULT:
		if s.agents == nil {
			return outputapp.ProjectionOutcome{}, outputapp.ErrInvalidAgentExecutionOutput
		}
		frame, err := s.agentExecutionFrame(message, workloadIdentity)
		if err != nil {
			return outputapp.ProjectionOutcome{}, err
		}
		return s.agents.IngestAgent(ctx, frame)
	case runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_TOOLKIT_EXECUTE_READ_RESULT:
		if s.toolkits == nil {
			return outputapp.ProjectionOutcome{}, outputapp.ErrInvalidToolkitExecuteReadOutput
		}
		frame, err := s.toolkitExecuteReadFrame(message, workloadIdentity)
		if err != nil {
			return outputapp.ProjectionOutcome{}, err
		}
		return s.toolkits.IngestToolkitExecuteRead(ctx, frame)
	case runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_TOOLKIT_AVAILABLE_TOOLS_RESULT:
		if s.discovery == nil {
			return outputapp.ProjectionOutcome{}, outputapp.ErrInvalidToolkitAvailableToolsOutput
		}
		frame, err := s.toolkitAvailableToolsFrame(message, workloadIdentity)
		if err != nil {
			return outputapp.ProjectionOutcome{}, err
		}
		return s.discovery.IngestToolkitAvailableTools(ctx, frame)
	case runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_TOOLKIT_CALL_TOOL_RESULT:
		if s.toolRuns == nil {
			return outputapp.ProjectionOutcome{}, outputapp.ErrInvalidToolkitCallToolOutput
		}
		frame, err := s.toolkitCallToolFrame(message, workloadIdentity)
		if err != nil {
			return outputapp.ProjectionOutcome{}, err
		}
		return s.toolRuns.IngestToolkitCallTool(ctx, frame)
	case runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_NODE_EVENT:
		if s.nodeEvents == nil {
			return outputapp.ProjectionOutcome{}, outputapp.ErrInvalidNodeEventOutput
		}
		frame, err := s.nodeEventFrame(message, workloadIdentity)
		if err != nil {
			return outputapp.ProjectionOutcome{}, err
		}
		return s.nodeEvents.IngestNodeEvent(ctx, frame)
	default:
		return outputapp.ProjectionOutcome{}, outputapp.ErrInvalidValidationOutput
	}
}

func (s *Server) nodeEventFrame(message *runtimev1.ExecutionOutputFrameV1, workloadIdentity string) (outputapp.NodeEventFrame, error) {
	if message == nil || message.GetOutputSchemaRevision() != s.config.OutputSchemaRevision || hasUnknown(message.ProtoReflect()) || !validStreamIdentity(message) || message.GetOccurredAtUnixMillis() <= 0 {
		return outputapp.NodeEventFrame{}, outputapp.ErrInvalidNodeEventOutput
	}
	encodedFrame, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
	if err != nil || len(encodedFrame) > s.config.MaxFrameBytes {
		return outputapp.NodeEventFrame{}, outputapp.ErrInvalidNodeEventOutput
	}
	if message.GetEventType() != runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_NODE_EVENT || message.GetTerminal() || message.GetSettlementProposal() != nil || message.GetNodeEvent() == nil || message.GetConfigurationValidation() != nil || message.GetRuntimeError() != nil || message.GetToolkitAvailableTools() != nil || message.GetIndexIngest() != nil {
		return outputapp.NodeEventFrame{}, outputapp.ErrInvalidNodeEventOutput
	}
	identity := message.GetIdentity()
	fence, err := fenceDomain(identity, message.GetFence(), workloadIdentity)
	if err != nil {
		return outputapp.NodeEventFrame{}, err
	}
	payload := message.GetNodeEvent()
	encodedEvent, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil || !matchesDigest(message.GetPayloadDigest(), encodedEvent) {
		return outputapp.NodeEventFrame{}, outputapp.ErrInvalidNodeEventOutput
	}
	browserData, err := nodeevent.EncodeCurrentJSON(payload)
	if err != nil {
		return outputapp.NodeEventFrame{}, outputapp.ErrInvalidNodeEventOutput
	}
	frame := outputapp.NodeEventFrame{
		StreamID:              message.GetStreamId(),
		TenantID:              identity.GetTenantId(),
		ResourceProjectID:     identity.GetResourceProjectId(),
		ProjectionProjectID:   identity.GetProjectionProjectId(),
		WorkloadSessionID:     fence.WorkloadSessionID,
		ProducerID:            fence.ProducerID,
		EventID:               message.GetEventId(),
		LogicalOutputID:       message.GetLogicalOutputId(),
		Sequence:              message.GetSequence(),
		ClaimHandoffWatermark: message.GetClaimHandoffWatermark(),
		OccurredAt:            time.UnixMilli(message.GetOccurredAtUnixMillis()).UTC(),
		Fence:                 fence,
		PayloadDigest:         runtimedomain.SHA256(encodedEvent),
		EncodedEvent:          encodedEvent,
		BrowserData:           browserData,
	}
	if err := frame.Validate(); err != nil {
		return outputapp.NodeEventFrame{}, err
	}
	return frame, nil
}

func (s *Server) indexIngestFrame(message *runtimev1.ExecutionOutputFrameV1, workloadIdentity string) (outputapp.IndexIngestFrame, error) {
	if message == nil || message.GetOutputSchemaRevision() != s.config.OutputSchemaRevision || hasUnknown(message.ProtoReflect()) || !validStreamIdentity(message) || message.GetOccurredAtUnixMillis() <= 0 {
		return outputapp.IndexIngestFrame{}, outputapp.ErrInvalidIndexIngestOutput
	}
	encodedFrame, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
	if err != nil || len(encodedFrame) > s.config.MaxFrameBytes {
		return outputapp.IndexIngestFrame{}, outputapp.ErrInvalidIndexIngestOutput
	}
	if message.GetEventType() != runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_INDEX_INGEST_RESULT || !message.GetTerminal() || message.GetIndexIngest() == nil || message.GetConfigurationValidation() != nil || message.GetRuntimeError() != nil || message.GetToolkitAvailableTools() != nil {
		return outputapp.IndexIngestFrame{}, outputapp.ErrInvalidIndexIngestOutput
	}
	identity := message.GetIdentity()
	fence, err := fenceDomain(identity, message.GetFence(), workloadIdentity)
	if err != nil {
		return outputapp.IndexIngestFrame{}, err
	}
	payload := message.GetIndexIngest()
	encodedResult, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil || !matchesDigest(message.GetPayloadDigest(), encodedResult) {
		return outputapp.IndexIngestFrame{}, outputapp.ErrInvalidIndexIngestOutput
	}
	result, err := indexIngestResultDomain(payload)
	if err != nil {
		return outputapp.IndexIngestFrame{}, err
	}
	expectedOutcome := result.ResultSummary.SettlementOutcome()
	settlement, encodedSettlement, err := s.settlementProposalDomain(message, fence, encodedResult, expectedOutcome)
	if err != nil {
		return outputapp.IndexIngestFrame{}, err
	}

	frame := outputapp.IndexIngestFrame{
		StreamID:              message.GetStreamId(),
		TenantID:              identity.GetTenantId(),
		ResourceProjectID:     identity.GetResourceProjectId(),
		ProjectionProjectID:   identity.GetProjectionProjectId(),
		WorkloadSessionID:     fence.WorkloadSessionID,
		ProducerID:            fence.ProducerID,
		EventID:               message.GetEventId(),
		LogicalOutputID:       message.GetLogicalOutputId(),
		Sequence:              message.GetSequence(),
		ClaimHandoffWatermark: message.GetClaimHandoffWatermark(),
		OccurredAt:            time.UnixMilli(message.GetOccurredAtUnixMillis()).UTC(),
		Fence:                 fence,
		PayloadDigest:         runtimedomain.SHA256(encodedResult),
		EncodedResult:         encodedResult,
		Settlement:            settlement,
		EncodedSettlement:     encodedSettlement,
		Result:                result,
	}
	if err := frame.Validate(); err != nil {
		return outputapp.IndexIngestFrame{}, err
	}
	return frame, nil
}

func (s *Server) agentExecutionFrame(message *runtimev1.ExecutionOutputFrameV1, workloadIdentity string) (outputapp.AgentExecutionFrame, error) {
	if message == nil || message.GetOutputSchemaRevision() != s.config.OutputSchemaRevision || hasUnknown(message.ProtoReflect()) || !validStreamIdentity(message) || message.GetOccurredAtUnixMillis() <= 0 {
		return outputapp.AgentExecutionFrame{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	encodedFrame, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
	if err != nil || len(encodedFrame) > s.config.MaxFrameBytes ||
		message.GetEventType() != runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_AGENT_EXECUTION_RESULT ||
		!message.GetTerminal() || message.GetAgentExecution() == nil ||
		message.GetConfigurationValidation() != nil || message.GetRuntimeError() != nil ||
		message.GetToolkitAvailableTools() != nil || message.GetIndexIngest() != nil || message.GetNodeEvent() != nil {
		return outputapp.AgentExecutionFrame{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	identity := message.GetIdentity()
	fence, err := fenceDomain(identity, message.GetFence(), workloadIdentity)
	if err != nil {
		return outputapp.AgentExecutionFrame{}, err
	}
	payload := message.GetAgentExecution()
	encodedResult, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil || !matchesDigest(message.GetPayloadDigest(), encodedResult) {
		return outputapp.AgentExecutionFrame{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	result, err := agentExecutionResultDomainFor(payload, s.credentialAuthorization)
	if err != nil {
		return outputapp.AgentExecutionFrame{}, err
	}
	settlement, encodedSettlement, err := s.settlementProposalDomain(message, fence, encodedResult, executionapp.SettlementSucceeded)
	if err != nil {
		return outputapp.AgentExecutionFrame{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	frame := outputapp.AgentExecutionFrame{
		StreamID:              message.GetStreamId(),
		TenantID:              identity.GetTenantId(),
		ResourceProjectID:     identity.GetResourceProjectId(),
		ProjectionProjectID:   identity.GetProjectionProjectId(),
		WorkloadSessionID:     fence.WorkloadSessionID,
		ProducerID:            fence.ProducerID,
		EventID:               message.GetEventId(),
		LogicalOutputID:       message.GetLogicalOutputId(),
		Sequence:              message.GetSequence(),
		ClaimHandoffWatermark: message.GetClaimHandoffWatermark(),
		OccurredAt:            time.UnixMilli(message.GetOccurredAtUnixMillis()).UTC(),
		Fence:                 fence,
		PayloadDigest:         runtimedomain.SHA256(encodedResult),
		EncodedResult:         encodedResult,
		Settlement:            settlement,
		EncodedSettlement:     encodedSettlement,
		Result:                result,
	}
	if err := frame.Validate(); err != nil {
		return outputapp.AgentExecutionFrame{}, err
	}
	return frame, nil
}

func (s *Server) toolkitExecuteReadFrame(
	message *runtimev1.ExecutionOutputFrameV1,
	workloadIdentity string,
) (outputapp.ToolkitExecuteReadFrame, error) {
	if message == nil || message.GetOutputSchemaRevision() != s.config.OutputSchemaRevision ||
		hasUnknown(message.ProtoReflect()) || !validStreamIdentity(message) ||
		message.GetOccurredAtUnixMillis() <= 0 {
		return outputapp.ToolkitExecuteReadFrame{}, outputapp.ErrInvalidToolkitExecuteReadOutput
	}
	encodedFrame, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
	if err != nil || len(encodedFrame) > s.config.MaxFrameBytes ||
		message.GetEventType() != runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_TOOLKIT_EXECUTE_READ_RESULT ||
		!message.GetTerminal() || message.GetToolkitExecuteRead() == nil {
		return outputapp.ToolkitExecuteReadFrame{}, outputapp.ErrInvalidToolkitExecuteReadOutput
	}
	identity := message.GetIdentity()
	fence, err := fenceDomain(identity, message.GetFence(), workloadIdentity)
	if err != nil {
		return outputapp.ToolkitExecuteReadFrame{}, err
	}
	payload := message.GetToolkitExecuteRead()
	encodedResult, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil || !matchesDigest(message.GetPayloadDigest(), encodedResult) {
		return outputapp.ToolkitExecuteReadFrame{}, outputapp.ErrInvalidToolkitExecuteReadOutput
	}
	result, err := toolkitExecuteReadResultDomain(payload)
	if err != nil {
		return outputapp.ToolkitExecuteReadFrame{}, err
	}
	settlement, encodedSettlement, err := s.settlementProposalDomain(
		message, fence, encodedResult, executionapp.SettlementSucceeded,
	)
	if err != nil {
		return outputapp.ToolkitExecuteReadFrame{}, outputapp.ErrInvalidToolkitExecuteReadOutput
	}
	frame := outputapp.ToolkitExecuteReadFrame{
		StreamID: message.GetStreamId(), TenantID: identity.GetTenantId(),
		ResourceProjectID:   identity.GetResourceProjectId(),
		ProjectionProjectID: identity.GetProjectionProjectId(),
		WorkloadSessionID:   fence.WorkloadSessionID, ProducerID: fence.ProducerID,
		EventID: message.GetEventId(), LogicalOutputID: message.GetLogicalOutputId(),
		Sequence: message.GetSequence(), ClaimHandoffWatermark: message.GetClaimHandoffWatermark(),
		OccurredAt: time.UnixMilli(message.GetOccurredAtUnixMillis()).UTC(), Fence: fence,
		PayloadDigest: runtimedomain.SHA256(encodedResult), EncodedResult: encodedResult,
		Settlement: settlement, EncodedSettlement: encodedSettlement, Result: result,
	}
	if err := frame.Validate(); err != nil {
		return outputapp.ToolkitExecuteReadFrame{}, err
	}
	return frame, nil
}

func (s *Server) validationFrame(message *runtimev1.ExecutionOutputFrameV1, workloadIdentity string) (outputapp.ConfigurationValidationFrame, error) {
	if message == nil || message.GetOutputSchemaRevision() != s.config.OutputSchemaRevision || hasUnknown(message.ProtoReflect()) || !validStreamIdentity(message) || message.GetOccurredAtUnixMillis() <= 0 {
		return outputapp.ConfigurationValidationFrame{}, outputapp.ErrInvalidValidationOutput
	}
	encodedFrame, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
	if err != nil || len(encodedFrame) > s.config.MaxFrameBytes {
		return outputapp.ConfigurationValidationFrame{}, outputapp.ErrInvalidValidationOutput
	}
	if message.GetEventType() != runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_CONFIGURATION_VALIDATION_RESULT || !message.GetTerminal() || message.GetConfigurationValidation() == nil || message.GetRuntimeError() != nil {
		return outputapp.ConfigurationValidationFrame{}, outputapp.ErrInvalidValidationOutput
	}
	identity := message.GetIdentity()
	fence, err := fenceDomain(identity, message.GetFence(), workloadIdentity)
	if err != nil {
		return outputapp.ConfigurationValidationFrame{}, err
	}
	payload := message.GetConfigurationValidation()
	encodedResult, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil || !matchesDigest(message.GetPayloadDigest(), encodedResult) {
		return outputapp.ConfigurationValidationFrame{}, outputapp.ErrInvalidValidationOutput
	}
	settlement, encodedSettlement, err := s.settlementProposalDomain(message, fence, encodedResult, executionapp.SettlementSucceeded)
	if err != nil {
		return outputapp.ConfigurationValidationFrame{}, err
	}
	result, err := validationResultDomain(payload)
	if err != nil {
		return outputapp.ConfigurationValidationFrame{}, err
	}

	return outputapp.ConfigurationValidationFrame{
		StreamID:              message.GetStreamId(),
		TenantID:              identity.GetTenantId(),
		ResourceProjectID:     identity.GetResourceProjectId(),
		ProjectionProjectID:   identity.GetProjectionProjectId(),
		WorkloadSessionID:     fence.WorkloadSessionID,
		ProducerID:            fence.ProducerID,
		EventID:               message.GetEventId(),
		LogicalOutputID:       message.GetLogicalOutputId(),
		Sequence:              message.GetSequence(),
		ClaimHandoffWatermark: message.GetClaimHandoffWatermark(),
		OccurredAt:            time.UnixMilli(message.GetOccurredAtUnixMillis()).UTC(),
		Fence:                 fence,
		PayloadDigest:         runtimedomain.SHA256(encodedResult),
		EncodedResult:         encodedResult,
		Settlement:            settlement,
		EncodedSettlement:     encodedSettlement,
		Result:                result,
	}, nil
}

func (s *Server) runtimeFailureFrame(message *runtimev1.ExecutionOutputFrameV1, workloadIdentity string) (outputapp.RuntimeFailureFrame, error) {
	if message == nil || message.GetOutputSchemaRevision() != s.config.OutputSchemaRevision || hasUnknown(message.ProtoReflect()) || !validStreamIdentity(message) || message.GetOccurredAtUnixMillis() <= 0 {
		return outputapp.RuntimeFailureFrame{}, outputapp.ErrInvalidValidationOutput
	}
	encodedFrame, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
	if err != nil || len(encodedFrame) > s.config.MaxFrameBytes {
		return outputapp.RuntimeFailureFrame{}, outputapp.ErrInvalidValidationOutput
	}
	if message.GetEventType() != runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_RUNTIME_ERROR || !message.GetTerminal() || message.GetRuntimeError() == nil || message.GetConfigurationValidation() != nil {
		return outputapp.RuntimeFailureFrame{}, outputapp.ErrInvalidValidationOutput
	}
	identity := message.GetIdentity()
	fence, err := fenceDomain(identity, message.GetFence(), workloadIdentity)
	if err != nil {
		return outputapp.RuntimeFailureFrame{}, err
	}
	payload := message.GetRuntimeError()
	encodedFailure, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil || !matchesDigest(message.GetPayloadDigest(), encodedFailure) {
		return outputapp.RuntimeFailureFrame{}, outputapp.ErrInvalidValidationOutput
	}
	policy, ok := runtimeFailurePolicyForError(payload)
	if !ok || payload.GetSafeMessage() != policy.SafeMessage || payload.GetRetryable() != policy.Retryable {
		return outputapp.RuntimeFailureFrame{}, outputapp.ErrInvalidValidationOutput
	}
	expectedOutcome := executionapp.SettlementFailed
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_CANCELLED {
		expectedOutcome = executionapp.SettlementCancelled
	}
	settlement, encodedSettlement, err := s.settlementProposalDomain(message, fence, encodedFailure, expectedOutcome)
	if err != nil {
		return outputapp.RuntimeFailureFrame{}, err
	}
	return outputapp.RuntimeFailureFrame{
		StreamID:              message.GetStreamId(),
		TenantID:              identity.GetTenantId(),
		ResourceProjectID:     identity.GetResourceProjectId(),
		ProjectionProjectID:   identity.GetProjectionProjectId(),
		WorkloadSessionID:     fence.WorkloadSessionID,
		ProducerID:            fence.ProducerID,
		EventID:               message.GetEventId(),
		LogicalOutputID:       message.GetLogicalOutputId(),
		Sequence:              message.GetSequence(),
		ClaimHandoffWatermark: message.GetClaimHandoffWatermark(),
		OccurredAt:            time.UnixMilli(message.GetOccurredAtUnixMillis()).UTC(),
		Fence:                 fence,
		PayloadDigest:         runtimedomain.SHA256(encodedFailure),
		EncodedFailure:        encodedFailure,
		Settlement:            settlement,
		EncodedSettlement:     encodedSettlement,
		Failure: outputapp.RuntimeFailure{
			Code:        policy.Code,
			SafeMessage: payload.GetSafeMessage(),
			Retryable:   payload.GetRetryable(),
			Cap:         policy.Cap,
		},
	}, nil
}

func validStreamIdentity(frame *runtimev1.ExecutionOutputFrameV1) bool {
	identity := frame.GetIdentity()
	if identity == nil || identity.GetTenantId() == "" || identity.GetResourceProjectId() == "" || identity.GetProjectionProjectId() == "" || identity.GetCommandId() == "" || identity.GetExecutionId() == "" || identity.GetGeneration() == 0 {
		return false
	}
	want := identity.GetExecutionId() + ":" + strconv.FormatUint(identity.GetGeneration(), 10)
	return frame.GetStreamId() == want
}

func validationResultDomain(result *runtimev1.ConfigurationValidationResultV1) (configurationdomain.ValidationResult, error) {
	catalogDigest, err := digestDomain(result.GetCatalogDigest())
	if err != nil {
		return configurationdomain.ValidationResult{}, err
	}
	schemaDigest, err := digestDomain(result.GetSchemaDigest())
	if err != nil {
		return configurationdomain.ValidationResult{}, err
	}
	bundleDigest, err := digestDomain(result.GetInputBundleDigest())
	if err != nil {
		return configurationdomain.ValidationResult{}, err
	}
	contentDigest, err := digestDomain(result.GetSettingsContentDigest())
	if err != nil {
		return configurationdomain.ValidationResult{}, err
	}
	issues := make([]configurationdomain.ValidationIssue, len(result.GetIssues()))
	for i, issue := range result.GetIssues() {
		if issue == nil {
			return configurationdomain.ValidationResult{}, configurationdomain.ErrInvalidValidationResult
		}
		issues[i] = configurationdomain.ValidationIssue{Code: issue.GetCode(), JSONPointer: issue.GetJsonPointer(), SafeMessage: issue.GetSafeMessage()}
	}
	mapped := configurationdomain.ValidationResult{
		Binding: configurationdomain.ValidationBinding{
			Command: configurationdomain.ValidationCommand{
				ConfigurationRevisionID: result.GetConfigurationRevisionId(),
				ConfigurationType:       result.GetConfigurationType(),
				CatalogRevision:         result.GetCatalogRevision(),
				CatalogDigest:           catalogDigest,
				SchemaID:                result.GetSchemaId(),
				SchemaRevision:          result.GetSchemaRevision(),
				SchemaDigest:            schemaDigest,
				SettingsEntryID:         result.GetSettingsEntryId(),
			},
			InputBundleID:         result.GetInputBundleId(),
			InputBundleDigest:     bundleDigest,
			SettingsEntryVersion:  result.GetSettingsEntryVersion(),
			SettingsContentDigest: contentDigest,
		},
		Valid:  result.GetValid(),
		Issues: issues,
	}
	if err := mapped.Validate(); err != nil {
		return configurationdomain.ValidationResult{}, err
	}
	return mapped, nil
}

func indexIngestResultDomain(result *runtimev1.IndexIngestResultV1) (outputapp.IndexIngestResult, error) {
	if result == nil {
		return outputapp.IndexIngestResult{}, outputapp.ErrInvalidIndexIngestOutput
	}
	bundleDigest, err := digestDomain(result.GetInputBundleDigest())
	if err != nil {
		return outputapp.IndexIngestResult{}, outputapp.ErrInvalidIndexIngestOutput
	}
	toolkitConfiguration, err := indexInputBindingDomain(result.GetToolkitConfiguration())
	if err != nil {
		return outputapp.IndexIngestResult{}, err
	}
	toolParameters, err := indexInputBindingDomain(result.GetToolParameters())
	if err != nil {
		return outputapp.IndexIngestResult{}, err
	}
	llmModel, err := optionalIndexInputBindingDomain(result.GetLlmModel())
	if err != nil {
		return outputapp.IndexIngestResult{}, err
	}
	llmConfiguration, err := optionalIndexInputBindingDomain(result.GetLlmConfiguration())
	if err != nil {
		return outputapp.IndexIngestResult{}, err
	}
	mcpTokens, err := optionalIndexInputBindingDomain(result.GetMcpTokens())
	if err != nil {
		return outputapp.IndexIngestResult{}, err
	}
	embeddingBinding, err := optionalIndexInputBindingDomain(
		result.GetEmbeddingBinding(),
	)
	if err != nil {
		return outputapp.IndexIngestResult{}, err
	}
	artifact := outputapp.IndexArtifactReference{}
	if result.GetResultArtifact() != nil {
		artifact, err = indexArtifactReferenceDomain(result.GetResultArtifact())
		if err != nil {
			return outputapp.IndexIngestResult{}, err
		}
	}
	resultSummary := outputapp.IndexIngestSummary{}
	var documents []outputapp.IndexIngestDocument
	var removedDocumentKeys []string
	documentsTruncated := false
	if result.GetResultSummary() != nil {
		resultSummary, err = indexIngestSummaryDomain(result.GetResultSummary())
		if err != nil {
			return outputapp.IndexIngestResult{}, err
		}
		documents, removedDocumentKeys, documentsTruncated = indexIngestDocumentsDomain(result.GetResultSummary())
	}

	mapped := outputapp.IndexIngestResult{
		InputBundleID:     result.GetInputBundleId(),
		InputBundleDigest: bundleDigest,
		Bindings: outputapp.IndexIngestBindings{
			ToolkitConfiguration: toolkitConfiguration,
			ToolParameters:       toolParameters,
			LLMModel:             llmModel,
			LLMConfiguration:     llmConfiguration,
			MCPTokens:            mcpTokens,
			EmbeddingBinding:     embeddingBinding,
		},
		ResultArtifact:      artifact,
		ResultSummary:       resultSummary,
		Documents:           documents,
		RemovedDocumentKeys: removedDocumentKeys,
		DocumentsTruncated:  documentsTruncated,
	}
	if err := mapped.Validate(); err != nil {
		return outputapp.IndexIngestResult{}, err
	}
	return mapped, nil
}

// indexIngestDocumentsDomain copies the per-document lists of a typed (Rust)
// summary onto the result; IndexIngestResult.Validate bounds them. A nil
// document entry is kept as a zero value, which validation refuses (empty key).
func indexIngestDocumentsDomain(summary *runtimev1.IndexIngestSummaryV1) ([]outputapp.IndexIngestDocument, []string, bool) {
	var documents []outputapp.IndexIngestDocument
	if wire := summary.GetDocuments(); len(wire) != 0 {
		documents = make([]outputapp.IndexIngestDocument, 0, len(wire))
		for _, document := range wire {
			documents = append(documents, outputapp.IndexIngestDocument{
				Key:        document.GetDocumentKey(),
				Version:    document.GetVersion(),
				ChunkCount: document.GetChunkCount(),
			})
		}
	}
	var removed []string
	if wire := summary.GetRemovedDocumentKeys(); len(wire) != 0 {
		removed = append([]string(nil), wire...)
	}
	return documents, removed, summary.GetDocumentsTruncated()
}

func agentExecutionResultDomain(result *runtimev1.AgentExecutionResultV1) (outputapp.AgentExecutionResult, error) {
	return agentExecutionResultDomainFor(result, false)
}

// agentExecutionResultDomainFor maps a result. credentialAuthorization admits
// PAUSED_CREDENTIAL_AUTHORIZATION (governed runs, #1117) as a paused
// authorization; without it the state is refused like any unknown state.
func agentExecutionResultDomainFor(result *runtimev1.AgentExecutionResultV1, credentialAuthorization bool) (outputapp.AgentExecutionResult, error) {
	if result == nil {
		return outputapp.AgentExecutionResult{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	var terminalState outputapp.AgentExecutionTerminalState
	switch result.GetTerminalState() {
	case runtimev1.AgentExecutionTerminalStateV1_AGENT_EXECUTION_TERMINAL_STATE_V1_COMPLETED,
		// A run that stopped at its step limit under an unattended grant
		// (ADR-0045) completed with its text so far; the full message's
		// step_limit_reached flag lets the chain continue it.
		runtimev1.AgentExecutionTerminalStateV1_AGENT_EXECUTION_TERMINAL_STATE_V1_STEP_LIMIT_REACHED:
		terminalState = outputapp.AgentExecutionTerminalCompleted
	case runtimev1.AgentExecutionTerminalStateV1_AGENT_EXECUTION_TERMINAL_STATE_V1_PAUSED_HITL:
		terminalState = outputapp.AgentExecutionTerminalPausedHITL
	case runtimev1.AgentExecutionTerminalStateV1_AGENT_EXECUTION_TERMINAL_STATE_V1_PAUSED_MCP_AUTH:
		terminalState = outputapp.AgentExecutionTerminalPausedAuthorization
	case runtimev1.AgentExecutionTerminalStateV1_AGENT_EXECUTION_TERMINAL_STATE_V1_PAUSED_CREDENTIAL_AUTHORIZATION:
		if !credentialAuthorization {
			return outputapp.AgentExecutionResult{}, outputapp.ErrInvalidAgentExecutionOutput
		}
		terminalState = outputapp.AgentExecutionTerminalPausedAuthorization
	default:
		return outputapp.AgentExecutionResult{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	bundleDigest, err := digestDomain(result.GetInputBundleDigest())
	if err != nil {
		return outputapp.AgentExecutionResult{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	requestDigest, err := digestDomain(result.GetRequestContentDigest())
	if err != nil {
		return outputapp.AgentExecutionResult{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	artifact := result.GetResultArtifact()
	if artifact == nil {
		return outputapp.AgentExecutionResult{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	artifactDigest, err := digestDomain(artifact.GetDigest())
	if err != nil {
		return outputapp.AgentExecutionResult{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	mapped := outputapp.AgentExecutionResult{
		InputBundleID:           result.GetInputBundleId(),
		InputBundleDigest:       bundleDigest,
		RequestEntryID:          result.GetRequestEntryId(),
		RequestImmutableVersion: result.GetRequestImmutableVersion(),
		RequestContentDigest:    requestDigest,
		TerminalState:           terminalState,
		ResultArtifact: outputapp.AgentExecutionArtifactReference{
			ArtifactID:       artifact.GetArtifactId(),
			ImmutableVersion: artifact.GetImmutableVersion(),
			MediaType:        artifact.GetMediaType(),
			ByteLength:       artifact.GetByteLength(),
			Digest:           artifactDigest,
			Classification:   artifact.GetClassification(),
		},
		// #607. Absent on every ordinary turn. The entries are handed to the
		// domain's acceptance rule rather than being validated here, and that
		// rule DROPS what it refuses instead of failing the result -- the
		// reasoning is in AcceptedAgentExecutionAttachmentContents, and the
		// short form is that this frame carries the assistant's answer and a
		// bad attachment write-back must not cost the user that answer.
		//
		// Nothing is copied out of the proto message beyond the two scalars: a
		// `nil` entry in the repeated field is mapped to a zero-value struct,
		// which the acceptance rule then drops like any other malformed entry,
		// so a nil never has to be special-cased into a panic here.
		AttachmentContents: outputapp.AcceptedAgentExecutionAttachmentContents(
			agentExecutionAttachmentContentsDomain(result.GetAttachmentContents()),
		),
		OutputAttachments: outputapp.AcceptedAgentExecutionOutputAttachments(
			agentExecutionOutputAttachmentsDomain(result.GetOutputAttachments()),
		),
	}
	if err := mapped.Validate(); err != nil {
		return outputapp.AgentExecutionResult{}, err
	}
	return mapped, nil
}

func toolkitExecuteReadResultDomain(
	result *runtimev1.ToolkitExecuteReadResultV1,
) (outputapp.ToolkitExecuteReadResult, error) {
	if result == nil || !json.Valid(result.GetResultJson()) {
		return outputapp.ToolkitExecuteReadResult{}, outputapp.ErrInvalidToolkitExecuteReadOutput
	}
	bundleDigest, err := digestDomain(result.GetInputBundleDigest())
	if err != nil {
		return outputapp.ToolkitExecuteReadResult{}, outputapp.ErrInvalidToolkitExecuteReadOutput
	}
	requestDigest, err := digestDomain(result.GetRequestContentDigest())
	if err != nil {
		return outputapp.ToolkitExecuteReadResult{}, outputapp.ErrInvalidToolkitExecuteReadOutput
	}
	mapped := outputapp.ToolkitExecuteReadResult{
		InputBundleID: result.GetInputBundleId(), InputBundleDigest: bundleDigest,
		RequestEntryID:          result.GetRequestEntryId(),
		RequestImmutableVersion: result.GetRequestEntryVersion(),
		RequestContentDigest:    requestDigest,
		ResultJSON:              append(json.RawMessage(nil), result.GetResultJson()...),
		ToolkitType:             result.GetToolkitType(), ToolkitName: result.GetToolkitName(),
		ToolName: result.GetToolName(),
	}
	if err := mapped.Validate(); err != nil {
		return outputapp.ToolkitExecuteReadResult{}, err
	}
	return mapped, nil
}

func agentExecutionAttachmentContentsDomain(
	entries []*runtimev1.AgentExecutionAttachmentContentV1,
) []outputapp.AgentExecutionAttachmentContent {
	if len(entries) == 0 {
		return nil
	}
	mapped := make([]outputapp.AgentExecutionAttachmentContent, 0, len(entries))
	for _, entry := range entries {
		mapped = append(mapped, outputapp.AgentExecutionAttachmentContent{
			ItemID: entry.GetItemId(),
			// GetContent() aliases the decoded frame's buffer; the acceptance
			// rule clones what it keeps, so nothing that reaches a transaction
			// still points at protobuf-owned memory.
			Content: entry.GetContent(),
		})
	}
	return mapped
}

func agentExecutionOutputAttachmentsDomain(
	entries []*runtimev1.AgentExecutionOutputAttachmentV1,
) []outputapp.AgentExecutionOutputAttachment {
	if len(entries) == 0 {
		return nil
	}
	mapped := make([]outputapp.AgentExecutionOutputAttachment, 0, len(entries))
	for _, entry := range entries {
		mapped = append(mapped, outputapp.AgentExecutionOutputAttachment{
			ItemID:         entry.GetItemId(),
			Name:           entry.GetName(),
			Bucket:         entry.GetBucket(),
			AttachmentType: entry.GetAttachmentType(),
			Content:        entry.GetContent(),
			MediaType:      entry.GetMediaType(),
			SizeBytes:      entry.GetSizeBytes(),
			SHA256:         entry.GetSha256(),
		})
	}
	return mapped
}

func indexIngestSummaryDomain(summary *runtimev1.IndexIngestSummaryV1) (outputapp.IndexIngestSummary, error) {
	if summary == nil {
		return outputapp.IndexIngestSummary{}, outputapp.ErrInvalidIndexIngestOutput
	}
	var status outputapp.IndexIngestStatus
	switch summary.GetStatus() {
	case runtimev1.IndexIngestStatusV1_INDEX_INGEST_STATUS_V1_OK:
		status = outputapp.IndexIngestStatusOK
	case runtimev1.IndexIngestStatusV1_INDEX_INGEST_STATUS_V1_PARTLY_INDEXED:
		status = outputapp.IndexIngestStatusPartlyIndexed
	case runtimev1.IndexIngestStatusV1_INDEX_INGEST_STATUS_V1_ERROR:
		status = outputapp.IndexIngestStatusError
	default:
		return outputapp.IndexIngestSummary{}, outputapp.ErrInvalidIndexIngestOutput
	}
	var terminalState outputapp.IndexIngestTerminalState
	switch summary.GetTerminalState() {
	case runtimev1.IndexIngestTerminalStateV1_INDEX_INGEST_TERMINAL_STATE_V1_UNSPECIFIED:
		terminalState = outputapp.IndexIngestTerminalUnspecified
	case runtimev1.IndexIngestTerminalStateV1_INDEX_INGEST_TERMINAL_STATE_V1_CREATED:
		terminalState = outputapp.IndexIngestTerminalCreated
	case runtimev1.IndexIngestTerminalStateV1_INDEX_INGEST_TERMINAL_STATE_V1_COMPLETED:
		terminalState = outputapp.IndexIngestTerminalCompleted
	case runtimev1.IndexIngestTerminalStateV1_INDEX_INGEST_TERMINAL_STATE_V1_SCHEDULED_REINDEX:
		terminalState = outputapp.IndexIngestTerminalScheduledReindex
	case runtimev1.IndexIngestTerminalStateV1_INDEX_INGEST_TERMINAL_STATE_V1_FAILED:
		terminalState = outputapp.IndexIngestTerminalFailed
	case runtimev1.IndexIngestTerminalStateV1_INDEX_INGEST_TERMINAL_STATE_V1_PARTLY_INDEXED:
		terminalState = outputapp.IndexIngestTerminalPartlyIndexed
	case runtimev1.IndexIngestTerminalStateV1_INDEX_INGEST_TERMINAL_STATE_V1_CANCELLED:
		terminalState = outputapp.IndexIngestTerminalCancelled
	default:
		return outputapp.IndexIngestSummary{}, outputapp.ErrInvalidIndexIngestOutput
	}
	skipped := make(map[string]uint64, len(summary.GetSkipped()))
	for reason, count := range summary.GetSkipped() {
		skipped[reason] = count
	}
	skippedJSON, err := outputapp.NewIndexSkipped(skipped)
	if err != nil {
		return outputapp.IndexIngestSummary{}, err
	}
	skippedNames := make(map[string][]string, len(summary.GetSkippedNames()))
	for reason, sampled := range summary.GetSkippedNames() {
		skippedNames[reason] = sampled.GetNames()
	}
	// The totals are optional fields set together or not at all; their
	// presence is what the registry acts on, so half a pair is malformed.
	if (summary.TotalDocuments == nil) != (summary.TotalChunks == nil) {
		return outputapp.IndexIngestSummary{}, outputapp.ErrInvalidIndexIngestOutput
	}
	mapped := outputapp.IndexIngestSummary{
		Status:             status,
		Message:            summary.GetMessage(),
		TerminalState:      terminalState,
		Indexed:            summary.GetIndexed(),
		Updated:            summary.GetUpdated(),
		ReindexPresent:     summary.Reindex != nil,
		Reindex:            summary.GetReindex(),
		IndexedDocuments:   summary.GetIndexedDocuments(),
		IndexedChunks:      summary.GetIndexedChunks(),
		FailedChunks:       summary.GetFailedChunks(),
		SkippedJSON:        skippedJSON,
		SkippedNamesJSON:   outputapp.NewIndexSkippedNames(skippedNames, skipped),
		EmbeddingModel:     summary.GetEmbeddingModel(),
		EmbeddingDimension: summary.GetEmbeddingDimension(),
		TotalsPresent:      summary.TotalDocuments != nil,
		TotalDocuments:     summary.GetTotalDocuments(),
		TotalChunks:        summary.GetTotalChunks(),
		WholeIndexRecord:   summary.GetWholeIndexRecord(),
		UnchangedPresent:   summary.UnchangedDocuments != nil,
		UnchangedDocuments: summary.GetUnchangedDocuments(),
	}
	if err := mapped.Validate(); err != nil {
		return outputapp.IndexIngestSummary{}, err
	}
	return mapped, nil
}

func indexInputBindingDomain(binding *runtimev1.IndexIngestInputBindingV1) (outputapp.IndexInputBinding, error) {
	if binding == nil {
		return outputapp.IndexInputBinding{}, outputapp.ErrInvalidIndexIngestOutput
	}
	digest, err := digestDomain(binding.GetContentDigest())
	if err != nil {
		return outputapp.IndexInputBinding{}, outputapp.ErrInvalidIndexIngestOutput
	}
	mapped := outputapp.IndexInputBinding{
		EntryID:          binding.GetEntryId(),
		ImmutableVersion: binding.GetImmutableVersion(),
		ContentDigest:    digest,
	}
	if err := mapped.Validate(); err != nil {
		return outputapp.IndexInputBinding{}, err
	}
	return mapped, nil
}

func optionalIndexInputBindingDomain(binding *runtimev1.IndexIngestInputBindingV1) (outputapp.OptionalIndexInputBinding, error) {
	if binding == nil {
		return outputapp.OptionalIndexInputBinding{}, nil
	}
	mapped, err := indexInputBindingDomain(binding)
	if err != nil {
		return outputapp.OptionalIndexInputBinding{}, err
	}
	return outputapp.OptionalIndexInputBinding{Present: true, Binding: mapped}, nil
}

func indexArtifactReferenceDomain(artifact *runtimev1.IndexIngestArtifactReferenceV1) (outputapp.IndexArtifactReference, error) {
	if artifact == nil {
		return outputapp.IndexArtifactReference{}, outputapp.ErrInvalidIndexIngestOutput
	}
	digest, err := digestDomain(artifact.GetDigest())
	if err != nil {
		return outputapp.IndexArtifactReference{}, outputapp.ErrInvalidIndexIngestOutput
	}
	mapped := outputapp.IndexArtifactReference{
		ArtifactID:       artifact.GetArtifactId(),
		ImmutableVersion: artifact.GetImmutableVersion(),
		MediaType:        artifact.GetMediaType(),
		ByteLength:       artifact.GetByteLength(),
		Digest:           digest,
		Classification:   artifact.GetClassification(),
	}
	if err := mapped.Validate(); err != nil {
		return outputapp.IndexArtifactReference{}, err
	}
	return mapped, nil
}

func (s *Server) settlementProposalDomain(frame *runtimev1.ExecutionOutputFrameV1, fence runtimedomain.Fence, encodedPayload []byte, expectedOutcome executionapp.SettlementOutcome) (executionapp.SettlementProposal, []byte, error) {
	proposal := frame.GetSettlementProposal()
	wireOutcome := settlementOutcomeProto(expectedOutcome)
	if proposal == nil || proposal.GetProposalId() == "" || proposal.GetRequestedOutcome() != wireOutcome || proposal.GetPrepareIdempotencyKey() == "" || proposal.GetPrepareIdempotencyKey() != frame.GetIdentity().GetCommandId()+":prepare-settlement" || hasUnknown(proposal.ProtoReflect()) {
		return executionapp.SettlementProposal{}, nil, outputapp.ErrInvalidValidationOutput
	}
	if proposal.GetTerminalLogicalOutputId() != frame.GetLogicalOutputId() || proposal.GetTerminalEventId() != frame.GetEventId() || proposal.GetTerminalSequence() != frame.GetSequence() {
		return executionapp.SettlementProposal{}, nil, outputapp.ErrInvalidValidationOutput
	}
	if !matchesDigest(proposal.GetTerminalPayloadDigest(), encodedPayload) {
		return executionapp.SettlementProposal{}, nil, outputapp.ErrInvalidValidationOutput
	}
	encodedProposal, err := proto.MarshalOptions{Deterministic: true}.Marshal(proposal)
	if err != nil || len(encodedProposal) == 0 || len(encodedProposal) > s.config.MaxFrameBytes {
		return executionapp.SettlementProposal{}, nil, outputapp.ErrInvalidValidationOutput
	}
	payloadDigest, err := digestDomain(proposal.GetTerminalPayloadDigest())
	if err != nil {
		return executionapp.SettlementProposal{}, nil, outputapp.ErrInvalidValidationOutput
	}
	mapped := executionapp.SettlementProposal{
		Fence:                   fence,
		ProposalID:              proposal.GetProposalId(),
		Outcome:                 expectedOutcome,
		TerminalLogicalOutputID: proposal.GetTerminalLogicalOutputId(),
		TerminalEventID:         proposal.GetTerminalEventId(),
		TerminalSequence:        proposal.GetTerminalSequence(),
		TerminalPayloadDigest:   payloadDigest,
		ProposalDigest:          runtimedomain.SHA256(encodedProposal),
		IdempotencyKey:          proposal.GetPrepareIdempotencyKey(),
	}
	if err := mapped.Validate(); err != nil {
		return executionapp.SettlementProposal{}, nil, outputapp.ErrInvalidValidationOutput
	}
	return mapped, encodedProposal, nil
}

func settlementOutcomeProto(outcome executionapp.SettlementOutcome) runtimev1.ExecutionOutcomeV1 {
	switch outcome {
	case executionapp.SettlementSucceeded:
		return runtimev1.ExecutionOutcomeV1_EXECUTION_OUTCOME_V1_SUCCEEDED
	case executionapp.SettlementFailed:
		return runtimev1.ExecutionOutcomeV1_EXECUTION_OUTCOME_V1_FAILED
	case executionapp.SettlementCancelled:
		return runtimev1.ExecutionOutcomeV1_EXECUTION_OUTCOME_V1_CANCELLED
	case executionapp.SettlementOutcomeUnknown:
		return runtimev1.ExecutionOutcomeV1_EXECUTION_OUTCOME_V1_OUTCOME_UNKNOWN
	default:
		return runtimev1.ExecutionOutcomeV1_EXECUTION_OUTCOME_V1_UNSPECIFIED
	}
}

type runtimeFailurePolicy struct {
	Code        string
	SafeMessage string
	Retryable   bool
	// Cap is the run cap of a CAP_REACHED failure.
	Cap string
}

// A stored pipeline holds a direct node on a toolkit its position cannot serve.
// The Worker sends it under UNSUPPORTED_CAPABILITY instead of the generic
// "Configuration type is not supported."; Main's start check
// (pipelinelimits.CheckStart) names the node itself, so this text stays
// data-free.
const nodeTypeNotAvailableSafeMessage = "This pipeline uses a node type that is not available on this deployment. Open the pipeline to see which node, then remove or replace it."

// A saved composition of agents and pipelines breaks a bound the Worker
// enforces (FU-244). Main's attach and pipeline-save checks
// (applicationcomposition) name the attachment, so this text stays data-free;
// it is libs/proto/contracts/application-composition-limits-v1.json
// runtime_message.
const applicationCompositionInvalidSafeMessage = applicationcomposition.RuntimeMessage

const childInputTypeSafeMessage = "The pipeline stopped because a mapped child input has the wrong type. Compare the Agent node's input mapping with the child pipeline's state types. The child and later nodes did not run. Review earlier completed actions before restarting."

// fanoutMemberFailedSafeMessage is the Worker's registered text for a fan-out
// (Map item or Parallel branch) whose join failed: On Error `stop`, or every
// member failed (FU-288).
const fanoutMemberFailedSafeMessage = "The pipeline stopped because a Map item or Parallel branch failed (On Error is Stop, or every item failed). The other items finished first; later nodes did not run. Open Execution details to see the failed item."

// fanoutAgentCallsPipelineSafeMessage is the Worker's registered text for a Map
// item or Parallel branch whose saved Agent calls a saved pipeline, refused
// before the run (FU-291).
const fanoutAgentCallsPipelineSafeMessage = "A Map item or Parallel branch runs an Agent that calls a saved pipeline, which cannot run there yet. Use the saved pipeline directly as the Map worker or branch, or remove it from the Agent's tools."

// fanoutAgentToolPipelineUnsupportedSafeMessage is the Worker's registered text
// for a Map item or Parallel branch whose saved Agent reaches a saved pipeline
// tool a member cannot run durably yet (Code or an Agent node in it, or another
// Agent between them), refused before the run (FU-291 D5). The older text above
// stays admitted for frames an older Worker spooled.
const fanoutAgentToolPipelineUnsupportedSafeMessage = "A Map item or Parallel branch calls a saved pipeline tool it cannot run yet: one with a Code or Agent node, or called via another Agent or a saved pipeline's Agent node; remove that node or call the pipeline from the member's own Agent."

// A checkpoint reclaim met a root Agent node running a saved Agent, which is
// not a recovery frontier (FU-323 makes it one): the Worker's registered text
// (protocol/output.rs RECOVERY_FRONTIER_AGENT_STEP_MESSAGE, registry
// runtime.recovery_frontier_agent_step) under RECOVERY_FRONTIER_UNSUPPORTED.
const recoveryFrontierAgentStepSafeMessage = "This run stopped during an Agent step that cannot continue after a restart, so nothing after that step ran and nothing was repeated; check what the Agent completed, then start the run again."

// W3-1: a fresh Code attempt refused before dispatch because the run's time
// left cannot hold the Code timeout plus the observation margin. Nothing ran;
// not retryable. The Worker's registered text (protocol/output.rs
// CODE_DEADLINE_INSUFFICIENT_MESSAGE, registry runtime.code_deadline_insufficient).
const codeDeadlineInsufficientSafeMessage = "The Code node could not start: too little time was left before the run's deadline."

// codePackageNotAllowedSafeMessage is the worker's refusal of a Code node
// that declares a package outside the platform's Code package allowlist
// (#2969). It names no package: the operator log of the worker does.
const codePackageNotAllowedSafeMessage = "The Code node did not run because it declares a package that the platform's Code package allowlist does not name."

// codePackageLockMismatchSafeMessage is the preparer's refusal of a Code
// node whose resolved package differs from its author's package lock
// (#3667). It names no package: the operator log of the worker does.
const codePackageLockMismatchSafeMessage = "The Code node did not run because a package it resolves differs from the integrity its package lock pins."

// W3-1 registers it, W3-2 raises it: a fan-out of Code items that cannot
// finish before the run's deadline (registry runtime.fanout_deadline_insufficient).
const fanoutDeadlineInsufficientSafeMessage = "The fan-out node could not start: too little time was left before the run's deadline for its items."

// The budget scope that refused a model call (#6732). The gateway names the
// scope in its 402 refusal (error.code insufficient_quota for the project
// ceiling, member_budget_exceeded for the member ceiling). A worker that read it
// sends one of these registered messages under MODEL_BUDGET_EXHAUSTED, and Main
// maps the pair to a public code the chat keys its copy and Usage link on. The
// unscoped message stays registered for a worker that cannot tell the scope.
const (
	projectBudgetExhaustedSafeMessage = "The shared model budget of this project is exhausted. Requests are unavailable until the budget resets or an administrator raises the limit."
	memberBudgetExhaustedSafeMessage  = "Your budget in this project is exhausted. Requests are unavailable until the budget resets or an administrator raises your limit."
	// providerQuotaSafeMessage is a refusal the model provider answered itself
	// (the gateway's 402 with error.scope "provider", #4904): no budget of this
	// platform ran out, so the person is sent to the provider account and not
	// to the usage view. A worker before it sends the unscoped message.
	providerQuotaSafeMessage = "The model provider refused the request because of its own quota or billing. Ask an administrator to check the provider account."
)

func budgetScopePolicy(safeMessage string) (runtimeFailurePolicy, bool) {
	switch safeMessage {
	case projectBudgetExhaustedSafeMessage:
		return runtimeFailurePolicy{Code: "PROJECT_BUDGET_EXHAUSTED", SafeMessage: projectBudgetExhaustedSafeMessage}, true
	case memberBudgetExhaustedSafeMessage:
		return runtimeFailurePolicy{Code: "MEMBER_BUDGET_EXHAUSTED", SafeMessage: memberBudgetExhaustedSafeMessage}, true
	case providerQuotaSafeMessage:
		return runtimeFailurePolicy{Code: outputapp.FailureCodeModelProviderQuotaRefused, SafeMessage: providerQuotaSafeMessage}, true
	default:
		return runtimeFailurePolicy{}, false
	}
}

// codeFailedSafeMessage is the registered sentence of a Code node failure; the
// worker's `PipelineCodeFailed` message is the same text.
const codeFailedSafeMessage = outputapp.CodeFailureSentence

// Input sections use fixed public messages. Never accept an arbitrary worker reason.
func runtimeFailurePolicyForError(payload *runtimev1.RuntimeErrorV1) (runtimeFailurePolicy, bool) {
	// A Code node whose program failed: the registered sentence, then the
	// program's bounded stderr (#2227), the one failure that is not a fixed
	// sentence. Nothing else may follow the sentence.
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_CODE_FAILED {
		if outputapp.SafeMessageAdmitted(outputapp.CodeFailureCode, payload.GetSafeMessage()) && strings.HasPrefix(payload.GetSafeMessage(), codeFailedSafeMessage+outputapp.CodeFailureDetailSeparator) {
			return runtimeFailurePolicy{Code: outputapp.CodeFailureCode, SafeMessage: payload.GetSafeMessage()}, true
		}
		// An import or a package the Node.js runtime refuses (#4666): a
		// sentence of its own, alone or followed by one line that names it.
		if outputapp.PipelineAuthoringFailure(outputapp.CodeFailureCode, payload.GetSafeMessage()) {
			return runtimeFailurePolicy{Code: outputapp.CodeFailureCode, SafeMessage: payload.GetSafeMessage()}, true
		}
		switch payload.GetSafeMessage() {
		case "Code dependency preparation failed. Later nodes did not run. Share the support reference with your administrator before retrying.",
			"Code dependency preparation was cancelled. Later nodes did not run. Review the existing attempt before retrying.",
			"Code dependency preparation could not be confirmed. The preparation job was not restarted. Later nodes did not run. Ask your administrator to reconcile the existing attempt before retrying. Share the support reference.",
			codeDeadlineInsufficientSafeMessage,
			codePackageNotAllowedSafeMessage,
			codePackageLockMismatchSafeMessage:
			return runtimeFailurePolicy{Code: "PIPELINE_CODE_FAILED", SafeMessage: payload.GetSafeMessage()}, true
		}
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_TOOL_FAILED && payload.GetSafeMessage() == fanoutDeadlineInsufficientSafeMessage {
		return runtimeFailurePolicy{Code: "PIPELINE_TOOL_FAILED", SafeMessage: fanoutDeadlineInsufficientSafeMessage}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_TOOL_FAILED && payload.GetSafeMessage() == fanoutMemberFailedSafeMessage {
		return runtimeFailurePolicy{Code: "PIPELINE_TOOL_FAILED", SafeMessage: fanoutMemberFailedSafeMessage}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_INPUT_INVALID && payload.GetSafeMessage() == childInputTypeSafeMessage {
		return runtimeFailurePolicy{Code: "PIPELINE_INPUT_INVALID", SafeMessage: childInputTypeSafeMessage}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_RECOVERY_FRONTIER_UNSUPPORTED && payload.GetSafeMessage() == recoveryFrontierAgentStepSafeMessage {
		return runtimeFailurePolicy{Code: "RECOVERY_FRONTIER_UNSUPPORTED", SafeMessage: recoveryFrontierAgentStepSafeMessage}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY && payload.GetSafeMessage() == fanoutAgentCallsPipelineSafeMessage {
		return runtimeFailurePolicy{Code: "PIPELINE_NODE_TYPE_NOT_AVAILABLE", SafeMessage: fanoutAgentCallsPipelineSafeMessage}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY && payload.GetSafeMessage() == fanoutAgentToolPipelineUnsupportedSafeMessage {
		return runtimeFailurePolicy{Code: "PIPELINE_NODE_TYPE_NOT_AVAILABLE", SafeMessage: fanoutAgentToolPipelineUnsupportedSafeMessage}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY && payload.GetSafeMessage() == nodeTypeNotAvailableSafeMessage {
		return runtimeFailurePolicy{Code: "PIPELINE_NODE_TYPE_NOT_AVAILABLE", SafeMessage: nodeTypeNotAvailableSafeMessage}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY && payload.GetSafeMessage() == applicationCompositionInvalidSafeMessage {
		return runtimeFailurePolicy{Code: applicationcomposition.Code, SafeMessage: applicationCompositionInvalidSafeMessage}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY && payload.GetSafeMessage() == applicationcomposition.SizeRuntimeMessage {
		return runtimeFailurePolicy{Code: applicationcomposition.Code, SafeMessage: applicationcomposition.SizeRuntimeMessage}, true
	}
	// The run's own credentials or context refused on the tool-run path: a
	// fixed sentence of its own, so a caller can tell it from a refused tool.
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHORIZATION_FAILED && payload.GetSafeMessage() == executiondomain.ToolkitRunCredentialsRefusedMessage {
		return runtimeFailurePolicy{Code: "AUTHORIZATION_FAILED", SafeMessage: executiondomain.ToolkitRunCredentialsRefusedMessage}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_BUDGET_EXHAUSTED {
		if policy, ok := budgetScopePolicy(payload.GetSafeMessage()); ok {
			return policy, true
		}
	}
	// The worker stopped an agent run at a run cap (ADR-0041 decision 3): one
	// fixed sentence per cap under RESOURCE_EXHAUSTED, so no new error code
	// reaches a Main of an earlier release.
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_RESOURCE_EXHAUSTED {
		if cap, ok := runcaps.WorkerCap(payload.GetSafeMessage()); ok {
			return runtimeFailurePolicy{Code: runcaps.Code, SafeMessage: payload.GetSafeMessage(), Cap: cap}, true
		}
	}
	// The final answer did not meet its output contract after one retry
	// (ADR-0043 decision 2): one fixed sentence under MODEL_RESPONSE_INVALID,
	// not retryable, so no new error code reaches a Main of an earlier
	// release.
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_RESPONSE_INVALID && payload.GetSafeMessage() == outputcontract.ViolationSafeMessage {
		return runtimeFailurePolicy{Code: outputcontract.ViolationCode, SafeMessage: outputcontract.ViolationSafeMessage}, true
	}
	// What a pipeline's author has to correct (#4243, #4245): a sentence of
	// its own under the older code, alone or followed by one line that names
	// the node and the reason.
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_INPUT_LIMIT && outputapp.PipelineAuthoringFailure(outputapp.PipelineInputLimitCode, payload.GetSafeMessage()) {
		return runtimeFailurePolicy{Code: outputapp.PipelineInputLimitCode, SafeMessage: payload.GetSafeMessage()}, true
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INVALID_INPUT && outputapp.PipelineAuthoringFailure(outputapp.PipelineDefinitionInvalidCode, payload.GetSafeMessage()) {
		return runtimeFailurePolicy{Code: outputapp.PipelineDefinitionInvalidCode, SafeMessage: payload.GetSafeMessage()}, true
	}
	// The model's provider answered in a format the platform could not read
	// (#4114): one fixed sentence under MODEL_RESPONSE_INVALID, retryable
	// like it, alone or followed by the model's name.
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_RESPONSE_INVALID {
		message := payload.GetSafeMessage()
		if message == outputapp.ModelResponseUnreadableSentence ||
			(strings.HasPrefix(message, outputapp.ModelResponseUnreadableSentence+outputapp.ModelNameDetailSeparator) &&
				outputapp.SafeMessageAdmitted(outputapp.ModelResponseInvalidCode, message)) {
			return runtimeFailurePolicy{Code: outputapp.ModelResponseInvalidCode, SafeMessage: message, Retryable: true}, true
		}
	}
	if payload.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_EXECUTION_INPUT_LIMIT {
		switch payload.GetSafeMessage() {
		case "The request cannot start because the user message exceeds a platform size limit. Shorten the message or attach the content as a file. This is not a model token limit.",
			"The request cannot start because the conversation history exceeds a platform input limit before compaction can run. Start a new chat with the required context. Share the support reference if this repeats.",
			"The request cannot start because the agent instructions or settings exceed a platform input limit. Reduce the saved content or ask an administrator to inspect the support reference. This is not a model token limit.",
			"The request cannot start because the attached tool configuration exceeds a platform input limit. Reduce the attached tools or ask an administrator to inspect their schemas using the support reference.":
			return runtimeFailurePolicy{Code: "EXECUTION_INPUT_LIMIT", SafeMessage: payload.GetSafeMessage()}, true
		}
	}
	return runtimeFailurePolicyFor(payload.GetCode())
}

func runtimeFailurePolicyFor(code runtimev1.RuntimeErrorCodeV1) (runtimeFailurePolicy, bool) {
	switch code {
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY:
		return runtimeFailurePolicy{Code: "UNSUPPORTED_CAPABILITY", SafeMessage: "Configuration type is not supported."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INCOMPATIBLE_VERSION:
		return runtimeFailurePolicy{Code: "INCOMPATIBLE_VERSION", SafeMessage: "The requested contract version is not compatible."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INVALID_INPUT:
		return runtimeFailurePolicy{Code: "INVALID_INPUT", SafeMessage: "The execution input is invalid."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_INPUT_INVALID:
		return runtimeFailurePolicy{Code: "PIPELINE_INPUT_INVALID", SafeMessage: "The pipeline stopped because a tool node has invalid input or a stale approval decision. Check its input mapping and restart only after reviewing completed actions."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_INPUT_LIMIT:
		return runtimeFailurePolicy{Code: "PIPELINE_INPUT_LIMIT", SafeMessage: "The pipeline stopped because a tool node input exceeds its size limit. Reduce the mapped input or use smaller batches. This is not a model context limit."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_TOOL_UNAVAILABLE:
		return runtimeFailurePolicy{Code: "PIPELINE_TOOL_UNAVAILABLE", SafeMessage: "The pipeline stopped because its selected tool cannot run. Check the toolkit binding, permissions, and supported operation. Share the support reference with your administrator."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_TOOL_FAILED:
		return runtimeFailurePolicy{Code: "PIPELINE_TOOL_FAILED", SafeMessage: "A pipeline tool call failed. Later nodes did not run. Review the support reference and completed actions before retrying; the tool may have started work."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_RECOVERY_REFUSED:
		return runtimeFailurePolicy{Code: "RECOVERY_REFUSED", SafeMessage: "An approved tool call may have started before the run stopped, and its result was not recorded. It was not repeated. Check the target system before retrying, and share the support reference with your administrator."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_RECOVERY_FRONTIER_UNSUPPORTED:
		return runtimeFailurePolicy{Code: "RECOVERY_FRONTIER_UNSUPPORTED", SafeMessage: "This run stopped at a point where it cannot be safely continued. Nothing was repeated. Start it again, and share the support reference with your administrator if it happens again."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_RESULT_INVALID:
		return runtimeFailurePolicy{Code: "PIPELINE_RESULT_INVALID", SafeMessage: "The pipeline stopped because a tool result does not match the node output mapping. Check the required fields and their types. Later nodes did not run."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_CODE_FAILED:
		return runtimeFailurePolicy{Code: "PIPELINE_CODE_FAILED", SafeMessage: codeFailedSafeMessage}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PIPELINE_RESULT_LIMIT:
		return runtimeFailurePolicy{Code: "PIPELINE_RESULT_LIMIT", SafeMessage: "The pipeline stopped because a tool result exceeds the node state size limit. Use smaller batches or reduce the returned data. Later nodes did not run."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_OUTPUT_DELIVERY_LIMIT:
		return runtimeFailurePolicy{Code: "OUTPUT_DELIVERY_LIMIT", SafeMessage: "The run stopped because its output exceeded the delivery limit. Some results may be missing. Share the support reference with your administrator before repeating actions."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_EXECUTION_INPUT_LIMIT:
		return runtimeFailurePolicy{Code: "EXECUTION_INPUT_LIMIT", SafeMessage: "The request cannot start because its input exceeds a platform size limit. Reduce the message, instructions, or attached context. This is not a model token limit. Share the support reference if the cause is unclear."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_RESOURCE_EXHAUSTED:
		return runtimeFailurePolicy{Code: "RESOURCE_EXHAUSTED", SafeMessage: "The execution exceeded an approved resource limit."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE:
		return runtimeFailurePolicy{Code: "DEPENDENCY_UNAVAILABLE", SafeMessage: "A required runtime dependency is unavailable.", Retryable: true}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEADLINE_EXCEEDED:
		return runtimeFailurePolicy{Code: "DEADLINE_EXCEEDED", SafeMessage: outputapp.DeadlineExceededSafeMessage, Retryable: true}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHORIZATION_FAILED:
		return runtimeFailurePolicy{Code: "AUTHORIZATION_FAILED", SafeMessage: "Execution authorization failed."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_CANCELLED:
		return runtimeFailurePolicy{Code: "CANCELLED", SafeMessage: "Execution was cancelled."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_OUTPUT_CONTINUATION_EXHAUSTED:
		return runtimeFailurePolicy{Code: "OUTPUT_CONTINUATION_EXHAUSTED", SafeMessage: "Continuation could not finish. The model response is incomplete."}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_TIMEOUT:
		return runtimeFailurePolicy{Code: "MODEL_TIMEOUT", SafeMessage: "The model did not respond in time. Try again; if this continues, ask an administrator to check the model connection.", Retryable: true}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_RATE_LIMITED:
		return runtimeFailurePolicy{Code: "MODEL_RATE_LIMITED", SafeMessage: "The model service reached its request limit. Wait briefly and try again, or select another model.", Retryable: true}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_ACCESS_DENIED:
		return runtimeFailurePolicy{Code: "MODEL_ACCESS_DENIED", SafeMessage: "The model service denied access. Ask an administrator to check the model credentials and project permissions.", Retryable: false}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_BUDGET_EXHAUSTED:
		return runtimeFailurePolicy{Code: "MODEL_BUDGET_EXHAUSTED", SafeMessage: "The model budget is exhausted. Ask an administrator to check the project budget or provider billing before retrying.", Retryable: false}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_REQUEST_REJECTED:
		return runtimeFailurePolicy{Code: "MODEL_REQUEST_REJECTED", SafeMessage: "The model service rejected this request. Check the selected model and its settings, or ask an administrator to inspect the execution logs.", Retryable: false}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_GUARDRAIL_BLOCKED:
		return runtimeFailurePolicy{Code: outputapp.FailureCodeModelGuardrailBlocked, SafeMessage: "A content guardrail blocked this request, so change the content and try again, or ask an administrator which control stopped it.", Retryable: false}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_RESPONSE_INVALID:
		return runtimeFailurePolicy{Code: "MODEL_RESPONSE_INVALID", SafeMessage: "The model returned an incomplete or invalid response. Try again or select another model. Report repeated failures to an administrator.", Retryable: true}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_CONTEXT_BUDGET_EXCEEDED:
		return runtimeFailurePolicy{Code: "CONTEXT_BUDGET_EXCEEDED", SafeMessage: "The model input exceeds the available context budget. Enable compaction, reduce attached content, or select a model with a larger context window.", Retryable: false}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_REQUEST_TOO_LARGE:
		return runtimeFailurePolicy{Code: "MODEL_REQUEST_TOO_LARGE", SafeMessage: "The model request exceeds the transport size limit. Reduce attached content or tool results. A larger token window alone may not resolve this.", Retryable: false}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_UNAVAILABLE:
		return runtimeFailurePolicy{Code: "MODEL_UNAVAILABLE", SafeMessage: "The model service could not be reached or is temporarily unavailable. Try again; ask an administrator to check the connection if it persists.", Retryable: true}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_PROVIDER_FAILURE:
		return runtimeFailurePolicy{Code: "MODEL_PROVIDER_FAILURE", SafeMessage: "The model service reported an error while generating the response. Try again or select another model. An administrator can inspect the execution logs.", Retryable: true}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_RESULT_REFUSED:
		// The platform refused the worker's typed result (index registry,
		// ADR-0030 I1); the worker then settles the run failed with this code.
		return runtimeFailurePolicy{Code: "RESULT_REFUSED", SafeMessage: "The index result was refused by the platform.", Retryable: false}, true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INTERNAL:
		return runtimeFailurePolicy{Code: "INTERNAL", SafeMessage: "The runtime operation failed."}, true
	default:
		return runtimeFailurePolicy{}, false
	}
}

func fenceDomain(identity *runtimev1.ExecutionIdentityV1, fence *runtimev1.ExecutionFenceV1, workloadIdentity string) (runtimedomain.Fence, error) {
	var mapped runtimedomain.Fence
	if identity == nil || fence == nil || workloadIdentity == "" || len(fence.GetFenceToken()) != sha256.Size {
		return mapped, runtimedomain.ErrInvalidFence
	}
	mapped = runtimedomain.Fence{
		CommandID:         identity.GetCommandId(),
		ExecutionID:       identity.GetExecutionId(),
		Generation:        identity.GetGeneration(),
		WorkloadIdentity:  workloadIdentity,
		WorkloadSessionID: fence.GetWorkloadSessionId(),
		ProducerID:        fence.GetProducerId(),
		ClaimAttempt:      fence.GetClaimAttempt(),
		LeaseEpoch:        fence.GetLeaseEpoch(),
	}
	copy(mapped.Token[:], fence.GetFenceToken())
	if err := mapped.Validate(); err != nil {
		return runtimedomain.Fence{}, err
	}
	return mapped, nil
}

func digestDomain(digest *runtimev1.DigestV1) (runtimedomain.Digest, error) {
	var mapped runtimedomain.Digest
	if digest == nil || digest.GetAlgorithm() != runtimev1.DigestAlgorithmV1_DIGEST_ALGORITHM_V1_SHA256 || len(digest.GetValue()) != sha256.Size {
		return mapped, errors.New("invalid SHA-256 digest")
	}
	copy(mapped[:], digest.GetValue())
	return mapped, nil
}

func matchesDigest(digest *runtimev1.DigestV1, content []byte) bool {
	mapped, err := digestDomain(digest)
	return err == nil && mapped == runtimedomain.SHA256(content)
}

func hasUnknown(message protoreflect.Message) bool {
	if len(message.GetUnknown()) != 0 {
		return true
	}
	found := false
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.IsMap() {
			// A map field reports MessageKind (its entry type) but its value
			// is a Map, and value.Message() panics on it. No map field of
			// this protocol holds a message value, so there is nothing
			// further to inspect; one that does is walked here.
			if field.MapValue().Kind() != protoreflect.MessageKind {
				return true
			}
			value.Map().Range(func(_ protoreflect.MapKey, entry protoreflect.Value) bool {
				found = hasUnknown(entry.Message())
				return !found
			})
			return !found
		}
		if field.Kind() != protoreflect.MessageKind {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := 0; i < list.Len(); i++ {
				if hasUnknown(list.Get(i).Message()) {
					found = true
					return false
				}
			}
			return !found
		}
		found = hasUnknown(value.Message())
		return !found
	})
	return found
}

func safeOutputError(err error) (runtimev1.RuntimeErrorCodeV1, string, bool) {
	switch {
	case errors.Is(err, outputapp.ErrOutputCancelled):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_CANCELLED, "Execution cancellation won before this output became durable.", false
	case errors.Is(err, outputapp.ErrOutputDeadlineExceeded):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEADLINE_EXCEEDED, outputapp.DeadlineExceededSafeMessage, true
	case errors.Is(err, runtimedomain.ErrStaleFence), errors.Is(err, runtimedomain.ErrLeaseExpired):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_STALE_FENCE, "The output fence is no longer current.", false
	case errors.Is(err, configurationdomain.ErrValidationBindingMismatch):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INCOMPATIBLE_VERSION, "The output does not match the admitted validation input.", false
	case errors.Is(err, outputapp.ErrIndexIngestBindingMismatch):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INCOMPATIBLE_VERSION, "The output does not match the admitted index input.", false
	case errors.Is(err, outputapp.ErrIndexResultRefused):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_RESULT_REFUSED, "The index result was refused: it names another embedding space than the index is stamped with, or carries no typed summary.", false
	case errors.Is(err, outputapp.ErrAgentExecutionBindingMismatch):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INCOMPATIBLE_VERSION, "The output does not match the admitted agent input.", false
	case errors.Is(err, outputapp.ErrAgentExecutionResultMismatch):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The agent result does not match its durable full message.", false
	case errors.Is(err, outputapp.ErrIndexIngestArtifactUnavailable):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE, "The referenced index artifact is not durably available.", true
	case errors.Is(err, outputapp.ErrIndexIngestArtifactMismatch):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The index artifact metadata is not accepted.", false
	case errors.Is(err, outputapp.ErrValidationOutputConflict):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The output identity conflicts with a durable output.", false
	case errors.Is(err, outputapp.ErrIndexIngestOutputConflict):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The index output identity conflicts with a durable output.", false
	case errors.Is(err, outputapp.ErrAgentExecutionOutputConflict):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The agent output identity conflicts with a durable output.", false
	case errors.Is(err, outputapp.ErrInvalidValidationOutput), errors.Is(err, outputapp.ErrInvalidIndexIngestOutput), errors.Is(err, outputapp.ErrInvalidAgentExecutionOutput), errors.Is(err, outputapp.ErrInvalidNodeEventOutput), errors.Is(err, outputapp.ErrNodeEventOutputConflict), errors.Is(err, configurationdomain.ErrInvalidValidationResult), errors.Is(err, runtimedomain.ErrInvalidFence):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The output frame is malformed.", false
	case errors.Is(err, context.Canceled):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_CANCELLED, "The output operation was cancelled.", false
	case errors.Is(err, context.DeadlineExceeded):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE, "The output deadline was exceeded.", true
	case depfailure.Transient(err, nil):
		// A database restart, recovery or PgBouncer login retry heals on its
		// own: the Worker keeps the exact frame and sends it again within its
		// lease, so the turn continues instead of re-running from a
		// checkpoint (FU-275).
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE, "The output store is temporarily unavailable.", true
	default:
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INTERNAL, "The output could not be durably accepted.", false
	}
}

func rejectionAck(frame *runtimev1.ExecutionOutputFrameV1, code runtimev1.RuntimeErrorCodeV1, safeMessage string, retryable bool) *runtimev1.ExecutionOutputAckV1 {
	ack := &runtimev1.ExecutionOutputAckV1{
		Rejection: &runtimev1.RuntimeErrorV1{Code: code, SafeMessage: safeMessage, Retryable: retryable},
	}
	if frame != nil {
		ack.StreamId = frame.GetStreamId()
		if frame.GetIdentity() != nil {
			ack.Identity = proto.Clone(frame.GetIdentity()).(*runtimev1.ExecutionIdentityV1)
		}
		if frame.GetFence() != nil {
			ack.Fence = proto.Clone(frame.GetFence()).(*runtimev1.ExecutionFenceV1)
		}
		ack.ClaimHandoffWatermark = frame.GetClaimHandoffWatermark()
	}
	return ack
}

var _ runtimev1.ExecutionOutputServiceServer = (*Server)(nil)

type outputMetadataCarrier metadata.MD

func (c outputMetadataCarrier) Get(key string) string {
	vals := metadata.MD(c).Get(strings.ToLower(key))
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func (c outputMetadataCarrier) Set(key, val string) {
	metadata.MD(c).Set(strings.ToLower(key), val)
}

func (c outputMetadataCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	return keys
}

func extractOutputTraceContext(ctx context.Context) context.Context {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, outputMetadataCarrier(md))
}

func withVerifiedExecutionSupportRef(ctx context.Context, executionID string) context.Context {
	if executionID == "" || len(executionID) > 128 || strings.ContainsAny(executionID, "\r\n\x00") {
		return ctx
	}
	if faults.SupportRef(ctx) != "" {
		return ctx
	}
	return faults.WithSupportRef(ctx, executionID)
}

func appendOutputTraceAttrs(ctx context.Context, attrs ...slog.Attr) []slog.Attr {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		attrs = append(attrs, slog.String("trace_id", sc.TraceID().String()))
	}
	return attrs
}

func logRuntimeFailureRecorded(ctx context.Context, frame outputapp.RuntimeFailureFrame) {
	level := slog.LevelWarn
	switch frame.Failure.Code {
	case "CANCELLED":
		level = slog.LevelInfo
	case "INTERNAL", "PROTOCOL_VIOLATION", "INCOMPATIBLE_VERSION", "STALE_FENCE":
		level = slog.LevelError
	}
	attrs := []slog.Attr{
		slog.String("execution_id", frame.Fence.ExecutionID),
		slog.Uint64("generation", frame.Fence.Generation),
		slog.String("command_id", frame.Fence.CommandID),
		slog.String("runtime_code", frame.Failure.Code),
		slog.Bool("retryable", frame.Failure.Retryable),
		slog.Uint64("sequence", frame.Sequence),
	}
	if frame.Failure.Cap != "" {
		attrs = append(attrs, slog.String("cap", frame.Failure.Cap))
	}
	faults.Log(ctx, slog.Default(), level, faults.New(
		faults.OutputRuntimeFailureRecorded,
		nil,
		appendOutputTraceAttrs(ctx, attrs...)...,
	))
}
