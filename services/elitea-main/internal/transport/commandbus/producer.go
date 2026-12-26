package commandbus

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/protobuf/proto"
)

type Signature struct {
	Profile runtimev1.SignatureProfileV1
	KeyID   string
	Value   []byte
}

const maxCommandSigningKeyIDBytes = 256

// CommandSigner receives the exact deterministic WorkerCommandV1 bytes and
// applies its profile-defined signature input. A production signer must return
// ED25519; the public HMAC profile is accepted only when the enclosing
// ProducerConfig explicitly opts into conformance.
type CommandSigner interface {
	SignWorkerCommand(ctx context.Context, exactCommandBytes []byte) (Signature, error)
}

// StreamAppender publishes one prepared envelope for one delivery. The
// production implementation is JetStreamAppender; it returns the stored
// message's "<stream>:<sequence>".
type StreamAppender interface {
	Append(ctx context.Context, stream, deliveryID string, value []byte) (entryID string, err error)
}

// GovernedStreamAppender publishes a governed command on the stream's
// governed subject (GovernedDeliverySubject). A producer refuses a governed
// command when its appender cannot.
type GovernedStreamAppender interface {
	AppendGoverned(ctx context.Context, stream, deliveryID string, value []byte) (entryID string, err error)
}

type ProducerConfig struct {
	Stream                 string
	ProtocolRevision       string
	EnvelopeSchemaRevision string
	Limits                 Limits
	// AllowTestOnlyHMAC must be set only by offline conformance composition.
	// Production leaves it false and accepts only ED25519.
	AllowTestOnlyHMAC bool
}

type Producer struct {
	config   ProducerConfig
	signer   CommandSigner
	appender StreamAppender
	egress   EgressPolicyResolver
	// delegation answers an agent execution command's delegation policy
	// (ADR-0044 decision 3); nil leaves the field absent (the defaults).
	delegation DelegationPolicyResolver
	// approval answers an agent execution command's approval policy
	// (ADR-0041 decision 5); nil leaves the field absent (no category rule).
	approval ApprovalPolicyResolver
	// runCaps answers an agent execution command's run caps (ADR-0041
	// decision 3); nil leaves the field absent (the worker's defaults).
	runCaps RunCapsResolver
	// outputContracts marks an agent execution command whose frozen
	// definition holds an output contract (ADR-0043 decision 2); nil never
	// marks one.
	outputContracts OutputContractsResolver
	// content answers an agent execution command's content controls
	// (ADR-0043 decisions 3 and 4); nil leaves the field absent (the
	// worker's defaults).
	content ContentControlsResolver
	// codePackages answers an agent execution command's Code package
	// allowlist (#2969); nil leaves the field absent (open).
	codePackages CodePackagesResolver
	// runOrigin answers an agent execution command's run origin (ADR-0069
	// decision 14.3); nil leaves the field absent.
	runOrigin  RunOriginResolver
	rootBudget RootBudgetResolver
	refusals   DispatchRefusalRecorder
}

// RootBudgetResolver answers the monotonic RootBudgetEnvelopeV1 for a root
// execution (nil leaves the field absent so non-orchestrator commands stay
// byte-identical).
type RootBudgetResolver interface {
	WorkerRootBudget(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.RootBudgetEnvelopeV1, error)
}

// WithRootBudget makes every agent execution command this producer prepares
// carry its stored root budget envelope when one exists.
func (p *Producer) WithRootBudget(resolver RootBudgetResolver) *Producer {
	p.rootBudget = resolver
	return p
}

// OutputContractsResolver answers field 70 of an agent execution command
// (ADR-0043 decision 2; workeroutputcontract.Resolver): present only when the
// frozen definition holds an output contract, so a worker that cannot
// enforce one refuses the command. An error refuses the command and the
// dispatch is retried.
type OutputContractsResolver interface {
	WorkerOutputContracts(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerOutputContractsV1, error)
}

// WithOutputContracts makes every agent execution command this producer
// prepares carry field 70 when its definition holds an output contract.
func (p *Producer) WithOutputContracts(resolver OutputContractsResolver) *Producer {
	p.outputContracts = resolver
	return p
}

// ContentControlsResolver answers the content controls an agent execution
// command carries (ADR-0043 decisions 3 and 4; workercontentcontrols.Resolver).
// Nil leaves the field absent. An error refuses the command: it is never
// signed without the controls it should carry, and the dispatch is retried
// within the run's deadline.
type ContentControlsResolver interface {
	WorkerContentControls(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerContentControlsV1, error)
}

// WithContentControls makes every agent execution command this producer
// prepares carry its content controls.
func (p *Producer) WithContentControls(resolver ContentControlsResolver) *Producer {
	p.content = resolver
	return p
}

// CodePackagesResolver answers the Code package allowlist an agent
// execution command carries (#2969; workercodepackages.Resolver). Nil leaves
// the field absent. An error refuses the command: it is never signed
// without the allowlist it should carry, and the dispatch is retried.
type CodePackagesResolver interface {
	WorkerCodePackages(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerCodePackagesV1, error)
}

// WithCodePackages makes every agent execution command this producer
// prepares carry its Code package allowlist.
func (p *Producer) WithCodePackages(resolver CodePackagesResolver) *Producer {
	p.codePackages = resolver
	return p
}

// RunOriginResolver answers the run origin an agent execution command carries
// (ADR-0069 decision 14.3, #4558; workerrunorigin.Resolver): present only for a
// run that an inbound webhook started, from Main's stored record of the run.
// Nil leaves the field absent. An error refuses the command: it is never
// signed without the origin it should carry, and the dispatch is retried.
type RunOriginResolver interface {
	WorkerRunOrigin(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerRunOriginV1, error)
}

// WithRunOrigin makes every agent execution command this producer prepares
// carry its run origin.
func (p *Producer) WithRunOrigin(resolver RunOriginResolver) *Producer {
	p.runOrigin = resolver
	return p
}

// RunCapsResolver answers the run caps an agent execution command carries
// (ADR-0041 decision 3; workerruncaps.Resolver). Nil leaves the field absent.
// An error refuses the command: it is never signed without the caps it
// should carry, and the dispatch is retried within the run's deadline.
type RunCapsResolver interface {
	WorkerRunCaps(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerRunCapsV1, error)
}

// WithRunCaps makes every agent execution command this producer prepares
// carry its run caps.
func (p *Producer) WithRunCaps(resolver RunCapsResolver) *Producer {
	p.runCaps = resolver
	return p
}

// ApprovalPolicyResolver answers the approval policy an agent execution
// command carries (ADR-0041 decision 5; workerapprovalpolicy.Resolver). Nil
// leaves the field absent. An error refuses the command: it is never signed
// without the policy it should carry, and the dispatch is retried within the
// run's deadline.
type ApprovalPolicyResolver interface {
	WorkerApprovalPolicy(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerApprovalPolicyV1, error)
}

// WithApprovalPolicy makes every agent execution command this producer
// prepares carry its approval policy.
func (p *Producer) WithApprovalPolicy(resolver ApprovalPolicyResolver) *Producer {
	p.approval = resolver
	return p
}

// DelegationPolicyResolver answers the delegation policy an agent execution
// command carries (ADR-0044 decision 3; workerdelegation.Resolver). Nil means
// the defaults, and the field stays absent. An error refuses the command: it
// is never signed without the policy it should carry, and the dispatch is
// retried within the run's deadline.
type DelegationPolicyResolver interface {
	WorkerDelegationPolicy(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerDelegationPolicyV1, error)
}

// WithDelegationPolicy makes every agent execution command this producer
// prepares carry its delegation policy.
func (p *Producer) WithDelegationPolicy(resolver DelegationPolicyResolver) *Producer {
	p.delegation = resolver
	return p
}

// DispatchRefusalRecorder makes a refusal durable on the run's outbox row
// (repos.CommandOutboxRepository.RefuseDispatch, shared 0197): the refusal,
// the row's deadline moved to now, and a chat answer's error, so the next
// no-authority retirement pass fails the run with the refusal's message.
type DispatchRefusalRecorder interface {
	RefuseDispatch(ctx context.Context, executionID string, generation uint64, code, message string) error
}

// policyRefusal is the shape of a policy that can never be assembled
// (workeregress.RefusalError), read without importing the resolver.
type policyRefusal interface {
	error
	DispatchRefusal() (code, message string)
}

// EgressPolicyResolver answers the public egress policy a command carries
// (ADR-0044 decision 2; workeregress.Resolver). Nil means open, and the
// policy field stays absent. An error refuses the command: it is never
// signed without the policy it should carry. An error with a
// DispatchRefusal() (code, message) method can never succeed and fails the
// run at once (WithDispatchRefusals); any other is retried within the run's
// deadline.
type EgressPolicyResolver interface {
	WorkerEgressPolicy(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerEgressPolicyV1, error)
}

// WithEgressPolicy makes every command this producer prepares carry its
// assembled worker egress policy. Without it (a composition that never
// wires the resolver) commands carry none, which is open.
func (p *Producer) WithEgressPolicy(resolver EgressPolicyResolver) *Producer {
	p.egress = resolver
	return p
}

// WithDispatchRefusals records a policy that can never be assembled, so the
// run fails at once with its message. Without it such a policy is an
// ordinary error, retried until the run's deadline retires it.
func (p *Producer) WithDispatchRefusals(recorder DispatchRefusalRecorder) *Producer {
	p.refusals = recorder
	return p
}

// refuse makes a refusal durable and answers it as an
// executionapp.DispatchRefusal. A failure to record it is an ordinary error:
// the dispatch is retried and records it then. So is a refusal the recorder
// did not record because the row is no longer refusable
// (executionapp.ErrDispatchNotRefused): the next pass acts on the row's
// actual state, and no caller reports a refusal that is not durable.
func (p *Producer) refuse(ctx context.Context, command *runtimev1.WorkerCommandV1, refusal policyRefusal) error {
	if p.refusals == nil {
		return fmt.Errorf("assemble the worker egress policy: %w", refusal)
	}
	code, message := refusal.DispatchRefusal()
	if err := p.refusals.RefuseDispatch(ctx, command.GetExecutionId(), command.GetGeneration(), code, message); err != nil {
		return fmt.Errorf("record the refused worker egress policy: %w", err)
	}
	return &executionapp.DispatchRefusal{Code: code, Message: message}
}

func NewProducer(config ProducerConfig, signer CommandSigner, appender StreamAppender) (*Producer, error) {
	if signer == nil || appender == nil {
		return nil, errors.New("command signer and stream appender are required")
	}
	if config.Stream == "" || len(config.Stream) > 256 || strings.ContainsAny(config.Stream, " \r\n\x00") {
		return nil, errors.New("invalid command stream")
	}
	if config.ProtocolRevision == "" || config.EnvelopeSchemaRevision == "" {
		return nil, errors.New("protocol and envelope revisions are required")
	}
	if err := config.Limits.validate(); err != nil {
		return nil, err
	}
	return &Producer{config: config, signer: signer, appender: appender}, nil
}

func (p *Producer) PrepareValidation(ctx context.Context, dispatch executionapp.ValidationDispatch) (executionapp.PreparedCommandEnvelope, error) {
	if dispatch.LimitsRevision != p.config.Limits.Revision {
		return executionapp.PreparedCommandEnvelope{}, executionapp.ErrInvalidDispatch
	}
	command, err := validationWorkerCommand(p.config.ProtocolRevision, dispatch)
	if err != nil {
		return executionapp.PreparedCommandEnvelope{}, err
	}
	return p.prepareCommand(ctx, command)
}

func (p *Producer) prepareCommand(ctx context.Context, command *runtimev1.WorkerCommandV1) (executionapp.PreparedCommandEnvelope, error) {
	if p.egress != nil && command != nil {
		policy, err := p.egress.WorkerEgressPolicy(ctx, command)
		var refusal policyRefusal
		if errors.As(err, &refusal) {
			return executionapp.PreparedCommandEnvelope{}, p.refuse(ctx, command, refusal)
		}
		if err != nil {
			return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("assemble the worker egress policy: %w", err)
		}
		command.EgressPolicy = policy
	}
	if p.delegation != nil && command.GetAgentExecution() != nil {
		policy, err := p.delegation.WorkerDelegationPolicy(ctx, command)
		if err != nil {
			return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("assemble the worker delegation policy: %w", err)
		}
		command.DelegationPolicy = policy
	}
	if p.approval != nil && command.GetAgentExecution() != nil {
		policy, err := p.approval.WorkerApprovalPolicy(ctx, command)
		if err != nil {
			return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("assemble the worker approval policy: %w", err)
		}
		command.ApprovalPolicy = policy
	}
	if p.runCaps != nil && command.GetAgentExecution() != nil {
		caps, err := p.runCaps.WorkerRunCaps(ctx, command)
		if err != nil {
			return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("assemble the worker run caps: %w", err)
		}
		command.RunCaps = caps
	}
	if p.outputContracts != nil && command.GetAgentExecution() != nil {
		contracts, err := p.outputContracts.WorkerOutputContracts(ctx, command)
		if err != nil {
			return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("assemble the worker output contracts: %w", err)
		}
		command.OutputContracts = contracts
	}
	if p.content != nil && command.GetAgentExecution() != nil {
		controls, err := p.content.WorkerContentControls(ctx, command)
		if err != nil {
			return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("assemble the worker content controls: %w", err)
		}
		command.ContentControls = controls
	}
	if p.runOrigin != nil && command.GetAgentExecution() != nil {
		origin, err := p.runOrigin.WorkerRunOrigin(ctx, command)
		if err != nil {
			return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("assemble the worker run origin: %w", err)
		}
		command.RunOrigin = origin
	}
	if p.codePackages != nil && command.GetAgentExecution() != nil {
		packages, err := p.codePackages.WorkerCodePackages(ctx, command)
		if err != nil {
			return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("assemble the worker code packages: %w", err)
		}
		command.CodePackages = packages
	}
	if command != nil && command.GetTraceparent() == "" && ctx != nil {
		carrier := propagation.MapCarrier{}
		propagation.TraceContext{}.Inject(ctx, carrier)
		if tp := carrier.Get("traceparent"); tp != "" && len(tp) <= p.config.Limits.MaxStringBytes && !strings.ContainsAny(tp, "\r\n\x00") {
			command.Traceparent = tp
			if ts := carrier.Get("tracestate"); ts != "" && len(ts) <= p.config.Limits.MaxStringBytes && !strings.ContainsAny(ts, "\r\n\x00") {
				command.Tracestate = ts
			}
		}
	}
	if p.rootBudget != nil && command.GetAgentExecution() != nil {
		budget, err := p.rootBudget.WorkerRootBudget(ctx, command)
		if err != nil {
			return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("assemble the worker root budget: %w", err)
		}
		command.RootBudget = budget
	}
	if err := validateBoundedStrings(command, p.config.Limits.MaxStringBytes); err != nil {
		return executionapp.PreparedCommandEnvelope{}, err
	}

	commandBytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(command)
	if err != nil {
		return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("encode worker command: %w", err)
	}
	if len(commandBytes) > p.config.Limits.MaxWorkerCommandBytes {
		return executionapp.PreparedCommandEnvelope{}, ErrControlMessageLimitExceeded
	}
	commandDigest := runtimedomain.SHA256(commandBytes)

	signature, err := p.signer.SignWorkerCommand(ctx, append([]byte(nil), commandBytes...))
	if err != nil {
		return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("sign worker command: %w", err)
	}
	if !p.acceptsSignature(signature.Profile, len(signature.Value)) || signature.KeyID == "" || len(signature.KeyID) > p.config.Limits.MaxStringBytes || len(signature.KeyID) > maxCommandSigningKeyIDBytes || strings.ContainsRune(signature.KeyID, '\x00') || len(signature.Value) == 0 || len(signature.Value) > p.config.Limits.MaxSignatureBytes {
		return executionapp.PreparedCommandEnvelope{}, errors.New("invalid worker command signature")
	}
	envelope := &runtimev1.SignedWorkerCommandEnvelopeV1{
		EnvelopeSchemaRevision: p.config.EnvelopeSchemaRevision,
		SignatureProfile:       signature.Profile,
		KeyId:                  signature.KeyID,
		WorkerCommandBytes:     commandBytes,
		WorkerCommandDigest:    digestProto(commandDigest),
		Signature:              append([]byte(nil), signature.Value...),
	}
	envelopeBytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(envelope)
	if err != nil {
		return executionapp.PreparedCommandEnvelope{}, fmt.Errorf("encode signed worker command: %w", err)
	}
	if len(envelopeBytes) > p.config.Limits.MaxSignedEnvelopeBytes || len(envelopeBytes) > p.config.Limits.MaxTransportPayloadBytes || encodedTransportMessageBytes(envelopeBytes) > p.config.Limits.MaxTransportMessageBytes {
		return executionapp.PreparedCommandEnvelope{}, ErrControlMessageLimitExceeded
	}
	prepared := executionapp.PreparedCommandEnvelope{
		Bytes:            append([]byte(nil), envelopeBytes...),
		Digest:           runtimedomain.SHA256(envelopeBytes),
		SignatureProfile: int32(signature.Profile),
		KeyID:            signature.KeyID,
	}
	if err := p.validatePrepared(prepared); err != nil {
		return executionapp.PreparedCommandEnvelope{}, err
	}
	return prepared, nil
}

// AppendPrepared appends only a previously selected exact envelope. It never
// signs or re-encodes the command, so an unknown publish success and every
// competing publisher retry use byte-identical control-plane data.
func (p *Producer) AppendPrepared(ctx context.Context, deliveryID string, prepared executionapp.PreparedCommandEnvelope) error {
	command, err := p.preparedCommand(prepared)
	if err != nil {
		return err
	}
	if command.GetCommandType() != runtimev1.WorkerCommandTypeV1_WORKER_COMMAND_TYPE_V1_CONFIGURATION_VALIDATE || command.GetCapabilityId() != executiondomain.ConfigurationValidationCapability || command.GetConfigurationValidation() == nil {
		return executionapp.ErrInvalidPreparedEnvelope
	}
	return p.appendPreparedCommand(ctx, deliveryID, prepared, command)
}

func (p *Producer) appendPreparedCommand(ctx context.Context, deliveryID string, prepared executionapp.PreparedCommandEnvelope, command *runtimev1.WorkerCommandV1) error {
	if !validDeliveryID(deliveryID) || command == nil || command.GetIdempotencyKey() != deliveryID {
		return executionapp.ErrInvalidPreparedEnvelope
	}
	value := append([]byte(nil), prepared.Bytes...)
	if command.GetSecurityContextRef() != nil {
		governed, ok := p.appender.(GovernedStreamAppender)
		if !ok {
			return fmt.Errorf("%w: a governed command needs the governed delivery subject", executionapp.ErrInvalidPreparedEnvelope)
		}
		if _, err := governed.AppendGoverned(ctx, p.config.Stream, deliveryID, value); err != nil {
			return fmt.Errorf("append governed worker command reference: %w", err)
		}
		return nil
	}
	if _, err := p.appender.Append(ctx, p.config.Stream, deliveryID, value); err != nil {
		return fmt.Errorf("append worker command reference: %w", err)
	}
	return nil
}

func (p *Producer) preparedCommand(prepared executionapp.PreparedCommandEnvelope) (*runtimev1.WorkerCommandV1, error) {
	if err := p.validatePrepared(prepared); err != nil {
		return nil, err
	}
	envelope := &runtimev1.SignedWorkerCommandEnvelopeV1{}
	if err := proto.Unmarshal(prepared.Bytes, envelope); err != nil {
		return nil, executionapp.ErrInvalidPreparedEnvelope
	}
	commandBytes := envelope.GetWorkerCommandBytes()
	command := &runtimev1.WorkerCommandV1{}
	if err := (proto.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(commandBytes, command); err != nil || hasUnknownFields(command.ProtoReflect()) {
		return nil, executionapp.ErrInvalidPreparedEnvelope
	}
	canonical, err := proto.MarshalOptions{Deterministic: true}.Marshal(command)
	if err != nil || !bytes.Equal(canonical, commandBytes) {
		return nil, executionapp.ErrInvalidPreparedEnvelope
	}
	if err := validateBoundedStrings(command, p.config.Limits.MaxStringBytes); err != nil {
		return nil, executionapp.ErrInvalidPreparedEnvelope
	}
	return command, nil
}

func validDeliveryID(deliveryID string) bool {
	return deliveryID != "" && len(deliveryID) <= 256 && !strings.ContainsAny(deliveryID, "\r\n\x00")
}

func (p *Producer) validatePrepared(prepared executionapp.PreparedCommandEnvelope) error {
	if err := prepared.Validate(); err != nil {
		return err
	}
	if len(prepared.Bytes) > p.config.Limits.MaxSignedEnvelopeBytes || len(prepared.Bytes) > p.config.Limits.MaxTransportPayloadBytes || encodedTransportMessageBytes(prepared.Bytes) > p.config.Limits.MaxTransportMessageBytes {
		return ErrControlMessageLimitExceeded
	}

	envelope := &runtimev1.SignedWorkerCommandEnvelopeV1{}
	if err := (proto.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(prepared.Bytes, envelope); err != nil || len(envelope.ProtoReflect().GetUnknown()) != 0 {
		return executionapp.ErrInvalidPreparedEnvelope
	}
	canonical, err := proto.MarshalOptions{Deterministic: true}.Marshal(envelope)
	if err != nil || !bytes.Equal(canonical, prepared.Bytes) {
		return executionapp.ErrInvalidPreparedEnvelope
	}
	if envelope.GetEnvelopeSchemaRevision() != p.config.EnvelopeSchemaRevision || envelope.GetSignatureProfile() != runtimev1.SignatureProfileV1(prepared.SignatureProfile) || !p.acceptsSignature(envelope.GetSignatureProfile(), len(envelope.GetSignature())) || envelope.GetKeyId() != prepared.KeyID || strings.ContainsRune(envelope.GetKeyId(), '\x00') {
		return executionapp.ErrInvalidPreparedEnvelope
	}
	if len(envelope.GetKeyId()) > p.config.Limits.MaxStringBytes || len(envelope.GetKeyId()) > maxCommandSigningKeyIDBytes || len(envelope.GetSignature()) == 0 || len(envelope.GetSignature()) > p.config.Limits.MaxSignatureBytes || len(envelope.GetWorkerCommandBytes()) == 0 || len(envelope.GetWorkerCommandBytes()) > p.config.Limits.MaxWorkerCommandBytes {
		return executionapp.ErrInvalidPreparedEnvelope
	}
	commandDigest := envelope.GetWorkerCommandDigest()
	actualCommandDigest := sha256.Sum256(envelope.GetWorkerCommandBytes())
	if commandDigest == nil || len(commandDigest.ProtoReflect().GetUnknown()) != 0 || commandDigest.GetAlgorithm() != runtimev1.DigestAlgorithmV1_DIGEST_ALGORITHM_V1_SHA256 || !bytes.Equal(commandDigest.GetValue(), actualCommandDigest[:]) {
		return executionapp.ErrInvalidPreparedEnvelope
	}
	return nil
}

func (p *Producer) acceptsSignature(profile runtimev1.SignatureProfileV1, size int) bool {
	switch profile {
	case runtimev1.SignatureProfileV1_SIGNATURE_PROFILE_V1_ED25519:
		return size == ed25519.SignatureSize
	case runtimev1.SignatureProfileV1_SIGNATURE_PROFILE_V1_TEST_ONLY_HMAC_SHA256:
		return p.config.AllowTestOnlyHMAC && size == sha256.Size
	default:
		return false
	}
}
