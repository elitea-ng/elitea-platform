package runtimecomposition

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker/epoch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"

	executionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/executions"
	indexingapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/indexing"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	secretsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	toolkitrun "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkitrun"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	connectorapprovalapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conversationactivity"
	egressaudit "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/egressaudit"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	indexingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	indexregistryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexregistry"
	indexscheduleapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexschedule"
	recoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/noderecovery"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/pipelineruns"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runbrief"
	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
	toolkitcallapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcalltool"
	discovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitdiscovery"
	toolkitexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
	workerapprovalpolicyapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerapprovalpolicy"
	workercodepackagesapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workercodepackages"
	workercontentcontrolsapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workercontentcontrols"
	workerdelegationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerdelegation"
	workeregressapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workeregress"
	workeroutputcontractapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workeroutputcontract"
	workerruncapsapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerruncaps"
	workerrunoriginapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerrunorigin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmemory"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/egresssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/extract"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	signalresponse "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/commandbus"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/control"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/vectorintrospection"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/workloadauth"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

const (
	protocolRevision       = "elitea.runtime.v1"
	envelopeSchemaRevision = "elitea.runtime.signed-worker-command.v1"
	outputSchemaRevision   = "elitea.runtime.execution-output.v1"
	capabilityVersion      = "1"
	indexCapabilityVersion = "2"
	agentCapabilityVersion = "1"
	limitsRevision         = "elitea.runtime.limits.conformance.v3"

	resourceClass          = "validation-small"
	isolationClass         = "shared-claim-scoped-authority"
	inputClassification    = "tenant-confidential"
	inputGrantAudience     = "elitea.runtime.input.read.v1"
	indexArtifactMediaType = "application/json"

	maxWorkerCommandBytes                = 32 * 1024
	maxSignedEnvelopeBytes               = 48 * 1024
	maxTransportPayloadBytes             = 48 * 1024
	maxInputManifestBytes                = 64 * 1024
	maxInputEntries                      = 16
	maxInputContentBytes                 = executiondomain.MaxAgentExecutionInputBytes
	maxOutputFrameBytes                  = 64 * 1024
	maxSafeStringBytes                   = 256
	maxGRPCRequestBytes                  = 64 * 1024
	maxGRPCResponseBytes                 = 80 * 1024
	maxContentRequests                   = 16
	maxIndexArtifactBytes                = 1 * 1024 * 1024
	claimLeaseTTL                        = 30 * time.Second
	productionIndexTransportMessageBytes = (64 * 1024) - 1
	agentResourceClass                   = "agents"
	agentIsolationClass                  = "project"
	agentDeadlineTTL                     = 24 * time.Hour
	validationDeadlineTTL                = time.Minute
)

type Dependencies struct {
	// Ready, when set, is closed after the first readiness pass. Start-up
	// work that is not needed to answer the first request (the PDF engine's
	// compile) waits for it. Nil starts that work at once.
	Ready         <-chan struct{}
	AdmissionPool *pgxpool.Pool
	// CredentialProfile is the credential governance profile every admission
	// is pinned to (ADR-0039, #1111). Required: the admission repositories
	// refuse its zero value.
	CredentialProfile profile.Admission
	// CredentialBroker serves RuntimeContentService.RedeemCredential
	// (#1118). It is built at the composition root only with credential
	// governance on; nil leaves the RPC Unimplemented.
	CredentialBroker storage.CredentialRedeemer
	// SecurityInvalidations is the governed-credential invalidation hub
	// (#1121); built at the composition root only with credential governance
	// on. The runtime plane carries it between replicas over NATS and checks
	// governed runs' epochs at ClaimCommand and RenewLease. Nil: neither.
	SecurityInvalidations *epoch.Hub
	// ExecutionSuspensions is the kill switch's admission gate (ADR-0041
	// decision 1, #1493), built at the composition root over
	// elitea_runtime.execution_suspensions and shared with the admin API that
	// sets and resumes suspensions. Every agent, index and direct toolkit
	// admission store is wrapped with it, and the runtime plane carries its
	// invalidations between replicas over NATS. Nil: no check (tests).
	ExecutionSuspensions *safety.Gate
	// MaxRunWall answers the whole-run wall cap of an agent run
	// (run_caps.max_wall_seconds, ADR-0041 decision 3; 0 is off). The
	// control plane cancels a run past it at lease renewal with
	// cancel_reason cap_reached. Nil: no cap (tests).
	MaxRunWall func(ctx context.Context) (time.Duration, error)
	// DelegationSettings reads the platform's delegation section (ADR-0044
	// decision 3) for every agent execution command: the cache the admin
	// save drops. Nil: a cache of its own, refreshed by its TTL only.
	DelegationSettings workerdelegationapp.SettingsReader
	// ApprovalPolicySettings reads the platform's approval_policy section
	// (ADR-0041 decision 5) for every agent execution command and pipeline
	// start: the cache the admin save drops. Nil: a cache of its own,
	// refreshed by its TTL only.
	ApprovalPolicySettings workerapprovalpolicyapp.SettingsReader
	// ContentControlsSettings reads the platform's ai_disclosure and
	// platform_preamble sections and the approval policy's rule tiers
	// (ADR-0043 decisions 3 and 4) for every agent execution command: the
	// cache the admin save drops. Nil: a cache of its own, refreshed by its
	// TTL only.
	ContentControlsSettings workercontentcontrolsapp.SettingsReader
	// CodePackagesSettings reads the platform's code_packages section
	// (#2969); nil reads it from the admission pool through a cache.
	CodePackagesSettings workercodepackagesapp.SettingsReader
	// RunCapsSettings reads the platform's run_caps section (ADR-0041
	// decision 3) for every agent execution command: the cache the admin
	// save drops. Nil: a cache of its own, refreshed by its TTL only.
	RunCapsSettings workerruncapsapp.SettingsReader
	// AgentToolSettings reads the platform's agents section (ADR-0050
	// decision 3), the ceilings admission freezes into each turn's tool
	// envelope: the cache the admin save drops. Nil: a cache of its own,
	// refreshed by its TTL only.
	AgentToolSettings agentexecutionapp.AgentToolSettingsSource
	// ImageGenerationModel is the image model the deployment names for every
	// project (ELITEA_IMAGE_GENERATION_MODEL, the worker's own setting too).
	// A run that has the image_generation tool on and finds this empty is
	// stamped with its project's own image model instead (issue 4233).
	ImageGenerationModel string
	// IndexScheduleMandates and IndexScheduleMandateGate make every index
	// schedule occurrence mandate-bound (#1122): built at the composition
	// root only with credential governance on. Nil: the executor keeps the
	// project-system identity rule.
	IndexScheduleMandates         indexscheduleapp.ScheduleMandates
	IndexScheduleMandateGate      indexscheduleapp.MandateGate
	OriginalCodeDefinitions       repos.CodeDefinitionSourceReader
	OriginalCodeWorkspaceVerifier storage.OriginalCodeWorkspaceVerifier
	OriginalCodeBrokerVerifier    storage.OriginalCodeBrokerVerifier
	CodeWorkspaceCapabilities     *storage.CodeRepositoryCapabilities
	CodeWorkspacePolicy           *storage.CodeWorkspacePolicy
	CodePlatform                  *CodePlatformConfig
	CodeBrokerPolicies            []storage.CodeBrokerPolicy
	CodeDebugStatePool            *pgxpool.Pool
	ControlPool                   *pgxpool.Pool
	OutputPool                    *pgxpool.Pool
	ReplayPool                    *pgxpool.Pool
	TerminalEffectsPool           *pgxpool.Pool
	ContentPool                   *pgxpool.Pool
	// VectorIntrospectionPool is the seventh, optional pool: the claim-token
	// reads of elitea-vector's token introspection. Required when
	// Config.VectorIntrospectionClients is set, and never ControlPool or any
	// other pool (validateDependencies).
	VectorIntrospectionPool *pgxpool.Pool
	// Optional original supervisor state DB, owned and closed by the calling command.
	CompiledSnapshotStatePool        *pgxpool.Pool
	CurrentConfigurations            *CurrentConfigurationsRuntime
	ConfigurationLifecycleReconciler configurationapp.CurrentConfigurationLifecycleReconciler
	ActorTokenIssuer                 storage.ActorTokenIssuer
	ProjectTokenValidator            storage.ProjectTokenValidator
	ProjectSystemTokenSource         ProjectSystemTokenSource
	InternalOBO                      storage.InternalOBOIssuer
	// RunTokens mints a governed-pinned run's run-scoped
	// client token (#1461). Built at the composition root with the governed
	// pins; nil leaves every run's client token the actor's PAT.
	RunTokens storage.RunTokenIssuer
	// CallbackTokenFacts reads callback token grants for elitea-vector's
	// token introspection (ADR-0031). Required only when
	// Config.VectorIntrospectionClients is set; ProjectTokenValidator then
	// checks the signature.
	CallbackTokenFacts vectorintrospection.CallbackFacts
	// VectorPlatformTokens verifies elitea-main's own vector tokens for the
	// introspection service (issue 1657). Optional; nil answers every platform
	// token inactive.
	VectorPlatformTokens *vectorintrospection.PlatformTokens
	// VectorObjectGUIDs answers the GUIDs elitea-vector writes onto new points
	// (issue 4472). Nil answers none.
	VectorObjectGUIDs vectorintrospection.ObjectGUIDs
	// AgentMemoryRanker ranks an agent's memory entries by vector similarity
	// for recall (issue 1657). Optional: nil, or an error from it, is the
	// keyword ranking.
	AgentMemoryRanker agentmemory.Ranker
	// IndexVectorDeleter deletes a toolkit index's vectors in elitea-vector
	// (ADR-0031 decision 4): infra/vectorclient.Client, composed from
	// ELITEA_VECTOR_GRPC_TARGET. Optional; nil installs
	// indexingapp.DeferredIndexVectorDeleter, which keeps every deletion
	// pending (the tombstone stays, the sweeper idles). Read only under the
	// Rust indexing runtime, where the registry exists.
	IndexVectorDeleter indexingapp.IndexVectorDeleter
	PermissionResolver auth.PermissionResolver
	Logger             *slog.Logger
	// RuntimeRefusals receives the authentication refusals of the control,
	// output, workspace (ADR-0058 E2.4b, #2361) and content (E2.4d, #3340)
	// servers: the request-path
	// buffer of the security signals (securitysignal.RuntimeRefusalSignals),
	// set by cmd/elitea-main. Nil sends nothing; it never changes an answer.
	RuntimeRefusals runtimesignal.Sink
	// WorkerSignals stores the worker's security signal frames on the output
	// plane (ADR-0058 E3.1, #2369): securitysignal.WorkerSignals, set by
	// cmd/elitea-main. Nil refuses every signal frame.
	WorkerSignals runtimesignal.WorkerSignalStore
	// Outages is the readiness monitor's per-dependency outage tracker. A
	// runner's failure that belongs to a dependency it reports lost is logged
	// at DEBUG; nil means no outage is ever reported, so failures stay ERROR
	// (FU-299 C3).
	Outages *faults.Transitions

	// ObjectStore backs the artifact retention sweeper (S14). A nil store
	// leaves current index scheduling enabled but omits that separate
	// capability from the shared scheduler registry.
	ObjectStore storage.ObjectStore

	// ToolkitCatalogue and WorkerToolkitCapability are the SAME two objects
	// internal/api/v2/toolkits already holds, threaded in so a tool run and the
	// type catalogue answer "can this deployment run this type" from one place.
	// Both nil is the reading of absence the catalogue itself applies: every
	// type is runnable, as it was before the projection existed.
	ToolkitCatalogue        *CurrentToolkitCatalogueSnapshot
	WorkerToolkitCapability *WorkerToolkitCapability
	// DiscoveryToolkits says which toolkits a chat may find
	// (NewDiscoveryToolkitRules). Nil: none.
	DiscoveryToolkits *chatdiscoveryapp.ToolkitRules

	// PipelineRuns and DomainEvents together wire pipeline.run.succeeded/
	// failed — the two catalogue events #876 declared but left unwired
	// because the claim-fence/settlement engine below carries no notion of
	// "this execution is a pipeline run". Both nil (the default) leaves
	// SettlementService and RuntimeFailureService composed exactly as they
	// were before this pair of fields existed — no hook, no observer.
	//
	// PipelineRuns is public.pipeline_runs' repository
	// (migrations/shared/0124) — main.go builds ONE instance, shared with
	// internal/api/v2/pipelinetriggers' WithRunTracker, the same "two halves
	// must agree" reason WebhookDispatcher/DomainEvents in
	// internal/api.RouterConfig are each built once. See
	// internal/application/pipelineruns' package doc for the full sequencing
	// story.
	PipelineRuns pipelineruns.Tracker
	// DomainEvents is the SAME *events.Publisher instance
	// cmd/elitea-main/main.go passes to internal/api.RouterConfig — declared
	// here as the narrow EventEmitter seam (structurally satisfied, no
	// internal/events import needed in this package) rather than the
	// concrete type, the same "declared locally" shape
	// pipelinetriggers.EventEmitter uses.
	DomainEvents pipelineruns.EventEmitter
	// InterruptLiveEvents publishes the per-interrupt ledger's live frames
	// (agent_hitl_resolved, agent_fanout_wake_admitted) on the project SSE
	// plane's audience-scoped conversation family. Nil without a live-update plane: the
	// durable replay copy remains.
	InterruptLiveEvents repos.InterruptLiveEvents
	// Workspace is the cloud executor's handoff seam (ADR-0034, workspace.go
	// in this package). Every field may be nil: the workspace-store calls then
	// answer UNSUPPORTED_CAPABILITY and the runtime context serves no
	// `workspace` field.
	Workspace WorkspaceDependencies
	// AuditRecorder writes centry.audit_events (the same recorder the API
	// uses). Required when Config.EgressAuditClients is set: the egress
	// proxy's per-turn summaries are written through it.
	AuditRecorder audit.Recorder
	// EgressAuditStore holds the proxy's per-turn summaries, shared by every
	// Main replica (repos.NewEgressRunSummaries, shared/0169). Required when
	// Config.EgressAuditClients is set: the summaries are never held in a
	// replica's memory.
	EgressAuditStore egressaudit.Store
	// EgressSignals stores the proxy's refusal signals
	// (EgressAuditService.ReportSignals, ADR-0058 E3.6; the composition
	// root's securitysignal/egresssink). nil leaves ReportSignals
	// unimplemented: the proxy drops and counts its signals.
	EgressSignals egresssignal.Store
	// EgressUndelivered records the proxy's undelivered signal counts
	// (EgressAuditService.ReportUndeliveredSignals, ADR-0058 #3648) and
	// raises platform.signal_dropped; the same sink as EgressSignals. nil
	// leaves the method unimplemented: the count stays on the proxy's gauge.
	EgressUndelivered egresssignal.UndeliveredStore
	// ConversationActivity publishes the conversation activity frames
	// (client contract 1.12) when a turn is admitted, its result projects,
	// it settles or it is stopped (conversation_activity.go). nil (no
	// live-update plane) publishes none; the list rows still carry the
	// state.
	ConversationActivity *conversationactivity.Notifier
	// RunBriefs writes the run brief of a new unattended chain and runs its
	// goal check (ADR-0045 decision 11). nil: every chain ends as before,
	// with no brief and no check.
	RunBriefs *runbrief.Service
	// DelegationAssertions mints the delegation assertions of remote MCP
	// calls (ADR-0044 decision 4, #1501). nil answers
	// UNSUPPORTED_CAPABILITY to MintDelegationAssertion.
	DelegationAssertions control.DelegationAssertions
}

func New(ctx context.Context, config Config, dependencies Dependencies) (*Runtime, error) {
	if ctx == nil {
		return nil, errors.New("runtime composition context is required")
	}
	if !config.Enabled {
		return nil, errors.New("runtime composition is disabled")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := dependencies.Workspace.validate(); err != nil {
		return nil, err
	}
	reporters := newCycleReporters(dependencies)
	toolkitRoute, err := configuredToolkitRoute(config, dependencies.WorkerToolkitCapability)
	if err != nil {
		return nil, err
	}
	if err := validateCompiledSnapshotDependencies(config, dependencies); err != nil {
		return nil, err
	}
	if err := validateDependencies(dependencies); err != nil {
		return nil, err
	}
	if (config.IndexIngestDispatchEnabled || config.AgentExecutionDispatchEnabled) &&
		(dependencies.ActorTokenIssuer == nil || dependencies.ProjectTokenValidator == nil) {
		return nil, errors.New("runtime worker actor-token bridge is required")
	}
	if config.IndexSchedulingEnabled &&
		dependencies.ProjectSystemTokenSource == nil {
		return nil, errors.New(
			"runtime index scheduling project-system token source is required",
		)
	}
	// Index ingest needs the Configurations runtime and nothing else on the LLM
	// side: the embedding binding is resolved from those same configuration rows
	// the Bifrost gateway reads. It used to also require an LLM facade, which
	// gated the whole index plane on ELITEA_LITELLM_BASE_URL being set.
	if config.IndexIngestDispatchEnabled && dependencies.CurrentConfigurations == nil {
		return nil, errors.New("runtime index ingest current Configurations runtime is required")
	}
	if dependencies.ConfigurationLifecycleReconciler != nil && dependencies.CurrentConfigurations == nil {
		return nil, errors.New("configuration lifecycle requires current Configurations runtime")
	}
	if err := migrate.New(dependencies.AdmissionPool, platformmigrations.Files).CheckHead(ctx, migrate.ScopeShared, "platform"); err != nil {
		return nil, fmt.Errorf("runtime shared migration head is not applied: %w", err)
	}

	privateKey, err := loadEd25519PrivateKey(config.SigningKeyFile)
	if err != nil {
		return nil, err
	}
	verificationKeys, err := loadEd25519VerificationKeyring(config.VerificationKeyringFile)
	if err != nil {
		return nil, err
	}
	if err := verificationKeys.requireActiveSigningKey(config.SigningKeyID, privateKey); err != nil {
		return nil, err
	}
	controlTLS, err := runtimegrpc.LoadServerTLSConfig(config.ControlTLS)
	if err != nil {
		return nil, fmt.Errorf("load control listener TLS: %w", err)
	}
	outputTLS, err := runtimegrpc.LoadServerTLSConfig(config.OutputTLS)
	if err != nil {
		return nil, fmt.Errorf("load output listener TLS: %w", err)
	}
	contentTLS, err := runtimegrpc.LoadServerTLSConfig(config.ContentTLS)
	if err != nil {
		return nil, fmt.Errorf("load content listener TLS: %w", err)
	}

	runtimeNATS, err := NewRuntimeNATSConn(NATSConnConfig{URL: config.NATSURL, Material: config.NATSMaterial}, dependencies.Logger)
	if err != nil {
		return nil, err
	}
	closeNATS := true
	var sandboxSpoolDir string
	defer func() {
		if closeNATS {
			runtimeNATS.Close()
			if sandboxSpoolDir != "" {
				if err := os.RemoveAll(sandboxSpoolDir); err != nil {
					dependencies.Logger.Error("sandbox bundle staging cleanup failed")
				}
			}
		}
	}()

	limits := commandbus.Limits{
		Revision:                 limitsRevision,
		MaxWorkerCommandBytes:    maxWorkerCommandBytes,
		MaxSignedEnvelopeBytes:   maxSignedEnvelopeBytes,
		MaxTransportPayloadBytes: maxTransportPayloadBytes,
		MaxTransportMessageBytes: productionTransportMessageBytes,
		MaxSignatureBytes:        256,
		MaxStringBytes:           maxSafeStringBytes,
	}
	// Every stream a route publishes into, verified against the contract
	// (the bootstrap owns them; a drifted or absent one fails startup), and
	// ONE appender bound to all of them.
	runtimeJS, err := NewRuntimeJetStream(runtimeNATS)
	if err != nil {
		return nil, err
	}
	streamHandles, err := bindCommandStreams(ctx, runtimeJS, config, toolkitRoute,
		dependencies.CredentialProfile.Governed() || dependencies.CredentialProfile.ContinuationGuard())
	if err != nil {
		return nil, err
	}
	appender, err := commandbus.NewJetStreamAppender(runtimeJS, streamHandles...)
	if err != nil {
		return nil, fmt.Errorf("construct the command bus appender: %w", err)
	}
	signer, err := commandbus.NewEd25519CommandSigner(config.SigningKeyID, privateKey)
	if err != nil {
		return nil, fmt.Errorf("construct runtime command signer: %w", err)
	}
	producer, err := commandbus.NewProducer(commandbus.ProducerConfig{
		Stream:                 config.CommandStream,
		ProtocolRevision:       protocolRevision,
		EnvelopeSchemaRevision: envelopeSchemaRevision,
		Limits:                 limits,
	}, signer, appender)
	if err != nil {
		return nil, fmt.Errorf("construct runtime command producer: %w", err)
	}
	// Every worker command carries the run's public egress policy (ADR-0044
	// decision 2): absent while the platform's worker_egress mode is open and
	// the run is not governed, so those commands are unchanged byte for byte.
	egressSources, err := repos.NewWorkerEgressSources(dependencies.AdmissionPool)
	if err != nil {
		return nil, fmt.Errorf("construct worker egress sources: %w", err)
	}
	// The platform's delegation section (ADR-0044 decision 3). Main sends the
	// policy and a child's data classes only once an administrator saved it.
	delegationSettings := dependencies.DelegationSettings
	if delegationSettings == nil {
		delegationSettings = platformconfig.NewCachedSection(func(ctx context.Context) (platformconfig.DelegationSettings, error) {
			return platformconfig.LoadDelegationSettings(ctx, dependencies.AdmissionPool)
		}, 0)
	}
	// The platform's approval_policy section (ADR-0041 decision 5). Every
	// agent command carries the policy: the saved section, or the ADR
	// defaults when nobody saved it.
	approvalSettings := dependencies.ApprovalPolicySettings
	if approvalSettings == nil {
		approvalSettings = platformconfig.NewCachedSection(func(ctx context.Context) (platformconfig.ApprovalPolicySettings, error) {
			return platformconfig.LoadApprovalPolicySettings(ctx, dependencies.AdmissionPool)
		}, 0)
	}
	// The content controls (ADR-0043 decisions 3 and 4), on the same gate.
	contentSettings := dependencies.ContentControlsSettings
	if contentSettings == nil {
		contentSettings = platformconfig.NewCachedSection(func(ctx context.Context) (platformconfig.ContentControlsSettings, error) {
			return platformconfig.LoadContentControlsSettings(ctx, dependencies.AdmissionPool)
		}, 0)
	}
	// The platform's code_packages section (#2969), on the same gate: absent
	// until an administrator saves it, except on a governed run.
	codePackageSettings := dependencies.CodePackagesSettings
	if codePackageSettings == nil {
		codePackageSettings = platformconfig.NewCachedSection(func(ctx context.Context) (platformconfig.CodePackageSettings, error) {
			return platformconfig.LoadCodePackageSettings(ctx, dependencies.AdmissionPool)
		}, platformconfig.CodePackagesSettingsTTL)
	}
	// The platform's run_caps section (ADR-0041 decision 3). Main sends the
	// per-tier caps only once an administrator saved one; until then a
	// command is unchanged byte for byte.
	runCapsSettings := dependencies.RunCapsSettings
	if runCapsSettings == nil {
		runCapsSettings = platformconfig.NewCachedSection(func(ctx context.Context) (platformconfig.RunCaps, error) {
			return platformconfig.LoadRunCaps(ctx, dependencies.AdmissionPool)
		}, 0)
	}
	delegationDataClasses, err := workerdelegationapp.NewSavedSectionDataClasses(delegationSettings, egressSources)
	if err != nil {
		return nil, err
	}
	// The platform section is read at most once per PlatformSettingsTTL (5s)
	// per replica: an administrator's save reaches new commands within it.
	egressPolicy, err := workeregressapp.NewResolver(workeregressapp.NewCachedPlatformReader(egressSources),
		egressSources, egressSources, egressSources)
	if err != nil {
		return nil, err
	}
	// The deployment's private permit (#2950) joins the section's.
	egressPolicy.WithOperatorPermit(config.WorkerEgressPrivatePermit)
	// A policy that can never be assembled fails its run at once with a
	// message naming the entry or the bound (shared 0197), instead of being
	// retried until the deadline.
	dispatchRefusals, err := repos.NewDispatchRefusals(dependencies.AdmissionPool)
	if err != nil {
		return nil, fmt.Errorf("construct dispatch refusals: %w", err)
	}
	// The connector catalogue (ADR-0044 decision 1, #1501) sits on the same
	// seam: under approved_only (or the governed profile, or a governed run)
	// a command naming a connector its project may not use fails at once
	// with CONNECTOR_NOT_APPROVED (shared 0207) before its egress policy is
	// assembled. It catches a run frozen before the mode switched.
	connectorGate, _, err := repos.ComposeConnectorGate(dependencies.AdmissionPool, dependencies.CredentialProfile.Governed())
	if err != nil {
		return nil, fmt.Errorf("construct the connector catalogue gate: %w", err)
	}
	commandPolicy, err := connectorapprovalapp.NewCommandGate(connectorGate, egressSources, egressPolicy)
	if err != nil {
		return nil, fmt.Errorf("construct the connector command gate: %w", err)
	}
	producer.WithEgressPolicy(commandPolicy).WithDispatchRefusals(dispatchRefusals)

	dispatchPolicy := repos.ValidationDispatchPolicy{

		CredentialProfile: dependencies.CredentialProfile,
		StreamName:        config.CommandStream,
		CapabilityVersion: capabilityVersion,
		ResourceClass:     resourceClass,
		IsolationClass:    isolationClass,
		Priority:          1,
		DeadlineTTL:       validationDeadlineTTL,
		LimitsRevision:    limitsRevision,
		MaxOutstanding:    config.MaxOutstanding,
	}
	indexDispatchPolicy := repos.IndexIngestDispatchPolicy{
		CredentialProfile: dependencies.CredentialProfile,
		StreamName:        config.IndexIngestCommandStream,
		CapabilityVersion: indexCapabilityVersion,
		ResourceClass:     indexResourceClass,
		IsolationClass:    indexIsolationClass,
		Priority:          1,
		DeadlineTTL:       indexDeadlineTTL,
		LimitsRevision:    limitsRevision,
		MaxOutstanding:    config.MaxOutstanding,
	}
	toolkitCallToolDispatchPolicy := repos.ToolkitCallToolDispatchPolicy{
		CredentialProfile: dependencies.CredentialProfile,
		StreamName:        toolkitRoute.stream,
		CapabilityVersion: toolkitCallToolCapabilityVersion,
		ResourceClass:     toolkitRoute.resourceClass,
		IsolationClass:    toolkitRoute.isolationClass,
		Priority:          1,
		DeadlineTTL:       toolkitCallToolDeadlineTTL,
		LimitsRevision:    limitsRevision,
		MaxOutstanding:    config.MaxOutstanding,
	}
	agentDispatchPolicy := repos.AgentExecutionDispatchPolicy{
		CredentialProfile: dependencies.CredentialProfile,
		StreamName:        config.AgentExecutionCommandStream,
		CapabilityVersion: agentCapabilityVersion,
		ResourceClass:     agentResourceClass,
		IsolationClass:    agentIsolationClass,
		Priority:          1,
		DeadlineTTL:       agentDeadlineTTL,
		LimitsRevision:    limitsRevision,
		MaxOutstanding:    config.MaxOutstanding,
	}
	toolkitDispatchPolicy := repos.ToolkitExecuteReadDispatchPolicy{
		CredentialProfile: dependencies.CredentialProfile,
		StreamName:        config.AgentExecutionCommandStream,
		CapabilityVersion: agentCapabilityVersion,
		ResourceClass:     agentResourceClass,
		IsolationClass:    agentIsolationClass,
		Priority:          1,
		DeadlineTTL:       agentDeadlineTTL,
		LimitsRevision:    limitsRevision,
		MaxOutstanding:    config.MaxOutstanding,
	}
	jobs, err := repos.NewExecutionJobsRepository(dependencies.AdmissionPool, dispatchPolicy)
	if err != nil {
		return nil, fmt.Errorf("construct runtime execution jobs: %w", err)
	}
	targets, err := repos.NewConfigurationTargetsRepository(dependencies.AdmissionPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime configuration targets: %w", err)
	}
	// Every dispatch policy above admits under config.MaxOutstanding; say so
	// next to what is persisted before the first start can meet a mismatch.
	logAdmissionCaps(ctx, dependencies.Logger, dependencies.AdmissionPool, config.MaxOutstanding)
	bundles, err := executionapp.NewValidationInputBundleFactory(executionapp.ValidationInputProfile{
		SemanticRole:          "configuration.settings",
		Classification:        inputClassification,
		RequiredGrantAudience: inputGrantAudience,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("construct runtime input bundle factory: %w", err)
	}
	jobSubmitter, err := executionapp.NewSubmitJobService(jobs, nil, nil)
	if err != nil {
		return nil, err
	}
	var currentSDKConfigurationValidator configurationapp.CurrentSDKConfigurationValidator
	if dependencies.CurrentConfigurations != nil {
		validationCandidates, candidateErr := repos.NewCurrentSDKValidationCandidatesRepository(dependencies.AdmissionPool)
		if candidateErr != nil {
			return nil, fmt.Errorf("construct current SDK validation candidates: %w", candidateErr)
		}
		currentSDKConfigurationValidator, candidateErr = newCurrentSDKConfigurationValidator(
			dependencies.CurrentConfigurations.AvailableCatalog(),
			validationCandidates,
			bundles,
			jobSubmitter,
			currentRuntimeID,
		)
		if candidateErr != nil {
			return nil, fmt.Errorf("construct current SDK configuration validator: %w", candidateErr)
		}
	}
	validationSubmitter, err := configurationapp.NewSubmitValidationService(targets, bundles, jobSubmitter)
	if err != nil {
		return nil, err
	}

	var indexMetaTerminalEffect *currentIndexMetaTerminalProcessor
	var indexManualStopCleanupEffect *currentIndexManualStopCleanupProcessor
	// rustIndexing selects the registry for every index-metadata effect below:
	// index metadata lives in elitea_runtime.index_registry whenever index
	// ingest dispatch is composed (the Rust runtime is the only one).
	rustIndexing := config.RustIndexing()
	// Deleting an index's vectors is elitea-vector's Delete over mTLS
	// (ADR-0031 decision 4, infra/vectorclient) when the deployment names a
	// target; without one it is a deferred hook: the registry keeps the
	// tombstone, and nothing is reported as deleted that was not.
	var indexVectors indexingapp.IndexVectorDeleter = indexingapp.DeferredIndexVectorDeleter{}
	if dependencies.IndexVectorDeleter != nil {
		indexVectors = dependencies.IndexVectorDeleter
	}
	var indexRegistry *indexRegistryComposition
	// indexCatalog freezes each I1 indexing toolkit's indexes into the frozen
	// toolkit for the Rust worker's index tools (ADR-0030 I1). nil while index
	// ingest dispatch is off.
	var indexCatalog *indexregistryapp.CatalogResolver
	if rustIndexing {
		indexRegistry, err = newIndexRegistryComposition(
			dependencies.AdmissionPool,
			indexVectors,
			func(err error) {
				reporters.report("index registry maintenance", err)
			},
		)
		if err != nil {
			return nil, fmt.Errorf("construct index registry: %w", err)
		}
		indexRegistry.repo.WithLogger(dependencies.Logger)
		// THE registry Service: the index routes, the index runtime and the
		// worker's remove_index all run this one (review round 2).
		indexRegistry.service, err = newIndexRegistryService(dependencies.AdmissionPool, indexRegistry)
		if err != nil {
			return nil, fmt.Errorf("construct index registry service: %w", err)
		}
		indexCatalog, err = indexregistryapp.NewCatalogResolver(indexRegistry.repo)
		if err != nil {
			return nil, fmt.Errorf("construct index catalog resolver: %w", err)
		}
		terminalRegistry, registryErr := repos.NewIndexRegistryRepository(dependencies.TerminalEffectsPool)
		if registryErr != nil {
			return nil, fmt.Errorf("construct index registry terminal repository: %w", registryErr)
		}
		terminalRegistry.WithLogger(dependencies.Logger)
		indexMetaTerminalEffect, err = newRegistryIndexMetaTerminalProcessor(
			dependencies.TerminalEffectsPool,
			terminalRegistry,
			func(err error) {
				reporters.report("index registry terminal effects", err)
			},
		)
		if err != nil {
			return nil, fmt.Errorf("construct index registry terminal effect: %w", err)
		}
		indexManualStopCleanupEffect, err = newRegistryIndexManualStopCleanupProcessor(
			dependencies.TerminalEffectsPool,
			terminalRegistry,
			func(err error) {
				reporters.report("index registry manual Stop cleanup", err)
			},
		)
		if err != nil {
			return nil, fmt.Errorf("construct index registry manual Stop cleanup effect: %w", err)
		}
	}
	outbox, err := repos.NewCommandOutboxRepository(dependencies.AdmissionPool, config.CommandStream)
	if err != nil {
		return nil, fmt.Errorf("construct runtime command outbox: %w", err)
	}
	outbox.WithCredentialProfile(dependencies.CredentialProfile)
	dispatcher, err := executionapp.NewValidationDispatcher(outbox, producer)
	if err != nil {
		return nil, err
	}
	publisher, err := executionapp.NewOutboxPublisher(outbox, dispatcher, executionapp.OutboxPublisherConfig{
		PollInterval:      250 * time.Millisecond,
		VisibilityTimeout: 30 * time.Second,
		BatchSize:         64,
		MaxConcurrent:     8,
		ReportFailure: func(err error) {
			reporters.report("validation outbox publisher", err)
		},
	})
	if err != nil {
		return nil, err
	}
	var indexPublisher publisherRunner
	var toolkitCallToolProducer *commandbus.ToolkitCallToolProducer
	var toolkitDiscoveryProducer *commandbus.ToolkitAvailableToolsProducer
	if config.IndexIngestDispatchEnabled {
		indexLimits := limits
		indexLimits.MaxTransportMessageBytes = productionIndexTransportMessageBytes
		indexProducer, err := commandbus.NewIndexIngestProducer(commandbus.IndexIngestProducerConfig{
			Stream:                 config.IndexIngestCommandStream,
			Consumer:               consumerFor(config.IndexIngestCommandStream),
			ValidationStream:       config.CommandStream,
			ProtocolRevision:       protocolRevision,
			EnvelopeSchemaRevision: envelopeSchemaRevision,
			CapabilityVersion:      indexCapabilityVersion,
			Limits:                 indexLimits,
		}, signer, appender)
		if err != nil {
			return nil, fmt.Errorf("construct index ingest producer: %w", err)
		}
		indexProducer.WithEgressPolicy(commandPolicy).WithDispatchRefusals(dispatchRefusals)
		indexOutbox, err := repos.NewCommandOutboxRepository(dependencies.AdmissionPool, config.IndexIngestCommandStream)
		if err != nil {
			return nil, fmt.Errorf("construct index ingest command outbox: %w", err)
		}
		indexOutbox.WithCredentialProfile(dependencies.CredentialProfile)
		if rustIndexing {
			// Each index command carries the embedding space its index is
			// stamped with, so the worker refuses another before it writes.
			indexOutbox.WithIndexRegistry()
		}
		indexDispatcher, err := indexingapp.NewIndexIngestDispatcher(indexOutbox, indexProducer)
		if err != nil {
			return nil, err
		}
		indexPublisher, err = indexingapp.NewIndexIngestOutboxPublisher(indexOutbox, indexDispatcher, executionapp.OutboxPublisherConfig{
			PollInterval:      250 * time.Millisecond,
			VisibilityTimeout: 30 * time.Second,
			BatchSize:         64,
			MaxConcurrent:     8,
			ReportFailure: func(err error) {
				reporters.report("index ingest outbox publisher", err)
			},
		})
		if err != nil {
			return nil, err
		}
	}
	if toolkitRoute.enabled {
		toolkitLimits := limits
		toolkitLimits.MaxTransportMessageBytes = productionIndexTransportMessageBytes
		toolkitCallToolProducer, err = commandbus.NewToolkitCallToolProducer(
			commandbus.ToolkitCallToolProducerConfig{
				Stream:                 toolkitRoute.stream,
				Consumer:               toolkitRoute.consumer,
				ValidationStream:       config.CommandStream,
				ProtocolRevision:       protocolRevision,
				EnvelopeSchemaRevision: envelopeSchemaRevision,
				CapabilityVersion:      toolkitCallToolCapabilityVersion,
				Limits:                 toolkitLimits,
			}, signer, appender)
		if err != nil {
			return nil, fmt.Errorf("construct tool-run producer: %w", err)
		}
		toolkitCallToolProducer.WithEgressPolicy(commandPolicy).WithDispatchRefusals(dispatchRefusals)
		if config.ToolkitDiscoveryEnabled {
			toolkitDiscoveryProducer, err = commandbus.NewToolkitAvailableToolsProducer(commandbus.ToolkitAvailableToolsProducerConfig{
				Stream: toolkitRoute.stream, Consumer: toolkitRoute.consumer, ValidationStream: config.CommandStream, ProtocolRevision: protocolRevision, EnvelopeSchemaRevision: envelopeSchemaRevision, CapabilityVersion: toolkitCallToolCapabilityVersion, Limits: toolkitLimits,
			}, signer, appender)
			if err != nil {
				return nil, err
			}
			toolkitDiscoveryProducer.WithEgressPolicy(commandPolicy).WithDispatchRefusals(dispatchRefusals)
		}
	}
	var agentJobs *repos.AgentExecutionJobsRepository
	var agentStart *agentexecutionapp.CurrentApplicationStartService
	// The agent's own memory (#1607): one store for the recall at turn
	// start and the worker's memory tools.
	var agentMemoryStore *repos.AgentMemory
	var nodeRecovery *recoveryapp.Service
	var nodeRecoveryStore *repos.NodeRecoveryRepository
	var executionInterrupts *repos.ExecutionInterruptRepository
	// The ledger's after-commit signals: the replay wake for
	// agent_hitl_resolved and the wake-admission kick. Filled below, before
	// anything is served.
	interruptSignals := &repos.ExecutionInterruptSignals{}
	var fanoutWakes *agentexecutionapp.FanoutWakeAdmitter
	// Waits for an external condition (ADR-0045 Amendment 1): the admission
	// service, the poller job's service and the condition_resume admitter.
	var externalWaits *externalWaitParts
	// Idle compaction per (conversation, agent) (ADR-0050 decision 9b2):
	// the admitter of due checks and the after-settle hook that arms them.
	var idleCompactions *agentexecutionapp.IdleCompactionAdmitter
	var idleCompactionHook *agentexecutionapp.IdleCompactionSettleHook
	// The turn-taking engine (ADR-0050 decisions 7c and 7d, #1611): the
	// floor store, its after-settle hook and the hand_floor tool's sink.
	var agentFloors *repos.AgentFloorRepository
	var floorHook *agentexecutionapp.FloorSettleHook
	httpRecovery := repos.NewHTTPActionRecoveryProofProvider()
	recoveryOwners := &repos.RecoveryEffectOwners{HTTP: httpRecovery}
	var originalCodeIntents *repos.CodeIntentRepository
	codeSources, codeDefinitions, err := configureCodeSourceCapture(config, dependencies)
	if err != nil {
		return nil, err
	}
	if codeSources != nil {
		httpRecovery.WithSavedChildScopes(codeSources)
	}
	var codeToolkitReader toolkitexecutionapp.CurrentMCPToolkitReader
	var codeToolkitSettings toolkitexecutionapp.CurrentToolkitSettingsResolver
	var agentCancel *agentexecutionapp.CurrentAgentCancellationService
	var agentTaskStatus *agentexecutionapp.CurrentAgentTaskStatusService
	var agentPublisher publisherRunner
	var agentMaterializer *storage.CurrentConfigurationsMaterializer
	var standaloneToolkitReader indexingapp.CurrentToolkitReader
	var standaloneToolkitSettings indexingapp.CurrentToolkitSettingsValidator
	var toolkitJobs *repos.ToolkitExecuteReadJobsRepository
	var toolkitExecute *toolkitexecutionapp.CurrentReadToolExecutionService
	var toolkitPublisher publisherRunner
	// Both are built inside the agent-execution block below but consumed with
	// the private content listener further down, where the claim authorizer
	// they have to be combined with is constructed.
	var agentFreezer agentexecutionapp.CurrentApplicationVersionFreezer
	var agentNestedVersions storage.CurrentApplicationVersionSource
	var dbActionCreds *repos.DBActionCredentials
	var orchestratorCapabilities *agentexecutionapp.OrchestratorCapabilityService
	if config.AgentExecutionDispatchEnabled {
		agentLimits := limits
		agentLimits.MaxTransportMessageBytes = productionIndexTransportMessageBytes
		agentProducer, err := commandbus.NewAgentExecutionProducer(
			commandbus.AgentExecutionProducerConfig{
				Stream:                       config.AgentExecutionCommandStream,
				Consumer:                     consumerFor(config.AgentExecutionCommandStream),
				ValidationStream:             config.CommandStream,
				IndexIngestStream:            config.IndexIngestCommandStream,
				ProtocolRevision:             protocolRevision,
				EnvelopeSchemaRevision:       envelopeSchemaRevision,
				ApplicationCapabilityVersion: agentCapabilityVersion,
				AdhocCapabilityVersion:       agentCapabilityVersion,
				ToolkitReadCapabilityVersion: agentCapabilityVersion,
				Limits:                       agentLimits,
			},
			signer,
			appender,
		)
		if err != nil {
			return nil, fmt.Errorf("construct agent execution producer: %w", err)
		}
		rootBudgetStore, rootBudgetErr := repos.NewRootBudgetStore(dependencies.AdmissionPool)
		if rootBudgetErr != nil {
			return nil, fmt.Errorf("construct root budget store: %w", rootBudgetErr)
		}
		agentProducer.WithEgressPolicy(commandPolicy).WithDispatchRefusals(dispatchRefusals).WithRootBudget(rootBudgetStore)
		// Every agent execution command carries its delegation policy
		// (ADR-0044 decision 3) once the section was saved; before that the
		// command is unchanged byte for byte, so an older worker accepts it.
		delegationPolicy, err := workerdelegationapp.NewResolver(delegationSettings, egressSources, egressSources)
		if err != nil {
			return nil, err
		}
		// The run principal's bound (ADR-0044 Amendment 1) rides the same
		// policy while the section's principal_bound switch is on.
		delegationPolicy = delegationPolicy.WithPrincipalBound(egressSources)
		// The approved delegation grants of a run (ADR-0044 amendment 1,
		// story S2c): sent while the grant switch is on
		// (ELITEA_DELEGATION_GRANTS_ENFORCED, on by default since the
		// migration of existing compositions, story S6, creates their pending
		// grants and approves none).
		if config.DelegationGrantsEnforced {
			delegationPolicy = delegationPolicy.WithGrants(repos.NewDelegationGrantReader(dependencies.AdmissionPool), true)
		}
		agentProducer.WithDelegationPolicy(delegationPolicy)
		// The approval policy (ADR-0041 decision 5), on the same gate.
		approvalPolicy, err := workerapprovalpolicyapp.NewResolver(approvalSettings, egressSources, egressSources)
		if err != nil {
			return nil, err
		}
		// The approval escalations of the security signal responses
		// (ADR-0058 E5.14b): read at every dispatch, by the run's admission.
		approvalPolicy.WithEscalations(signalresponse.NewEscalations(dependencies.AdmissionPool), egressSources)
		agentProducer.WithApprovalPolicy(approvalPolicy)
		// The content controls (ADR-0043 decisions 3 and 4), on the same
		// gate: absent until an administrator saves one of their sections.
		contentControls, err := workercontentcontrolsapp.NewResolver(contentSettings, egressSources, egressSources, egressSources)
		if err != nil {
			return nil, err
		}
		agentProducer.WithContentControls(contentControls)
		// The origin of a webhook run (ADR-0069 decision 14.3): from the
		// stored execution, so the worker raises the untrusted-read flag
		// before the first call. Absent for every other run.
		runOriginReader, err := repos.NewRunOriginReader(dependencies.AdmissionPool)
		if err != nil {
			return nil, err
		}
		runOrigin, err := workerrunoriginapp.NewResolver(runOriginReader)
		if err != nil {
			return nil, err
		}
		agentProducer.WithRunOrigin(runOrigin)
		// The Code package allowlist (#2969). A governed run always carries
		// allowlist mode; the pin reader is built only where governed pins
		// can exist.
		var codePackagePins profile.PinReader
		if dependencies.CredentialProfile.Governed() || dependencies.CredentialProfile.ContinuationGuard() {
			store, pinsErr := repos.NewCredentialGovernanceStore(dependencies.AdmissionPool)
			if pinsErr != nil {
				return nil, fmt.Errorf("construct the code package pin reader: %w", pinsErr)
			}
			codePackagePins = store
		}
		codePackages, err := workercodepackagesapp.NewResolver(codePackageSettings, codePackagePins)
		if err != nil {
			return nil, err
		}
		agentProducer.WithCodePackages(codePackages)
		// The run caps (ADR-0041 decision 3), on the same gate. The
		// repository records each run's effective caps (the evidence and the
		// spend routine's input) and consumes an open override grant.
		runCapsStore, err := repos.NewRunCapsRepository(dependencies.AdmissionPool)
		if err != nil {
			return nil, fmt.Errorf("construct the run caps store: %w", err)
		}
		runCaps, err := workerruncapsapp.NewResolver(runCapsSettings, egressSources, egressSources, runCapsStore)
		if err != nil {
			return nil, err
		}
		agentProducer.WithRunCaps(runCaps)
		// Field 70 (ADR-0043 decision 2): only a command whose frozen
		// definition holds an output contract carries it, so a worker that
		// cannot enforce contracts refuses exactly those commands.
		outputContracts, err := workeroutputcontractapp.NewResolver(egressSources)
		if err != nil {
			return nil, err
		}
		agentProducer.WithOutputContracts(outputContracts)
		// The catalogue project is the SAME id the freezer resolves shared
		// models against, taken from the same place, so the one project a turn
		// may borrow a published agent from and the one project it may borrow a
		// shared model from cannot drift apart. Both the resolve and the turn
		// INSERT read it, and both are built here.
		if dependencies.CurrentConfigurations == nil ||
			!dependencies.CurrentConfigurations.publicProjectID.Valid() {
			return nil, errors.New("the agent execution plane needs the public project id")
		}
		catalogueProjectID := dependencies.CurrentConfigurations.publicProjectID
		agentJobs, err = repos.NewAgentExecutionJobsRepository(
			dependencies.AdmissionPool,
			agentDispatchPolicy,
			catalogueProjectID,
		)
		if err != nil {
			return nil, fmt.Errorf("construct agent execution jobs: %w", err)
		}
		agentInputs, inputErr := agentexecutionapp.NewInputBundleFactory(
			agentexecutionapp.InputProfile{
				Classification:        inputClassification,
				RequiredGrantAudience: inputGrantAudience,
			},
			currentRuntimeID,
		)
		if inputErr != nil {
			return nil, fmt.Errorf("construct agent execution input bundle factory: %w", inputErr)
		}
		var agentAdmissionStore agentexecutionapp.AtomicAdmissionStore = agentJobs
		if dependencies.ConversationActivity != nil {
			agentAdmissionStore = activityAdmissionStore{next: agentJobs, activity: dependencies.ConversationActivity}
		}
		agentAdmissionStore = guardAgentAdmissions(agentAdmissionStore, dependencies.ExecutionSuspensions)
		agentAdmissions, admissionErr := agentexecutionapp.NewAdmissionService(
			agentAdmissionStore,
			agentInputs,
			nil,
			currentRuntimeID,
		)
		if admissionErr != nil {
			return nil, fmt.Errorf("construct agent execution admission: %w", admissionErr)
		}
		// A sub-agent's memory toolkits are the run's too (worker unit M9):
		// read from the same tenant-schema projection the nested-agent route
		// freezes the child from.
		admissionNestedVersions, nestedErr := repos.NewCurrentNestedApplicationVersionRepository(
			dependencies.AdmissionPool,
		)
		if nestedErr != nil {
			return nil, fmt.Errorf("construct nested application version reader: %w", nestedErr)
		}
		agentAdmissions.WithNestedMemoryToolkits(admissionNestedVersions)
		agentAdmissions.WithHiddenMemoryToolkits(egressSources)
		// A retired agent, or one nesting a retired agent, is refused
		// (ADR-0050 decision 5g, #1616).
		admissionWorkforce, workforceErr := repos.ComposeAgentWorkforce(dependencies.AdmissionPool, nil)
		if workforceErr != nil {
			return nil, fmt.Errorf("construct agent workforce reader: %w", workforceErr)
		}
		agentAdmissions.WithRetiredAgents(admissionWorkforce)
		// Governed runs freeze each toolkit's exact credential reference
		// (#1119); nil with credential governance off.
		governedCredentials, governedErr := governedAgentCredentials(dependencies.CredentialProfile, dependencies.AdmissionPool)
		if governedErr != nil {
			return nil, fmt.Errorf("construct governed agent credentials: %w", governedErr)
		}
		agentAdmissions.WithGovernedCredentials(governedCredentials)
		// The runtime mode (ADR-0039 Amendment 2): resolved once per
		// admission. A governed continuation stays Enforce in every mode.
		if governedCredentials != nil {
			runGovernance, runGovernanceErr := repos.NewRunGovernance(dependencies.AdmissionPool)
			if runGovernanceErr != nil {
				return nil, fmt.Errorf("construct run governance reader: %w", runGovernanceErr)
			}
			agentAdmissions.WithCredentialModes(dependencies.CredentialProfile, runGovernance)
			auditOnly, auditOnlyErr := auditOnlyEvaluator(dependencies.CredentialProfile, dependencies.AdmissionPool)
			if auditOnlyErr != nil {
				return nil, fmt.Errorf("construct audit only credential evaluation: %w", auditOnlyErr)
			}
			agentAdmissions.WithAuditOnlyEvaluator(auditOnly)
		}
		// Each turn's input freezes the newest platform preamble (ADR-0043
		// decision 3): a prompt is data-plane content, never a command field.
		preambleRevisions, preambleErr := repos.NewPlatformPreambleRevisions(dependencies.AdmissionPool)
		if preambleErr != nil {
			return nil, fmt.Errorf("construct platform preamble revisions: %w", preambleErr)
		}
		agentAdmissions.WithPlatformPreamble(preambleRevisions)
		// Each turn's input freezes the root agent's tool envelope under the
		// platform's agents ceilings (ADR-0050 decision 3).
		agentToolSettings := dependencies.AgentToolSettings
		if agentToolSettings == nil {
			agentToolSettings = platformconfig.NewCachedSection(func(ctx context.Context) (platformconfig.AgentToolSettings, error) {
				return platformconfig.LoadAgentToolSettings(ctx, dependencies.AdmissionPool)
			}, 0)
		}
		agentAdmissions.WithToolEnvelope(agentToolSettings)
		// A project with an image model of its own and a deployment with none
		// (issue 4233): the run is stamped with the project's model.
		if catalog := dependencies.CurrentConfigurations.ModelCatalog(); catalog != nil {
			projectImageModels, imageModelsErr := configurationapp.NewProjectImageModels(
				catalog, dependencies.CurrentConfigurations.publicProjectID)
			if imageModelsErr != nil {
				return nil, fmt.Errorf("construct project image models: %w", imageModelsErr)
			}
			agentAdmissions.WithImageGenerationModel(dependencies.ImageGenerationModel, projectImageModels)
		}
		agentTargets, targetErr := newCurrentAgentStartRepository(
			dependencies.AdmissionPool,
			catalogueProjectID,
			dependencies.Workspace,
		)
		if targetErr != nil {
			return nil, fmt.Errorf("construct current agent start resolver: %w", targetErr)
		}
		var recoveryErr error
		nodeRecoveryStore, recoveryErr = repos.NewNodeRecoveryRepository(dependencies.AdmissionPool, recoveryOwners)
		if recoveryErr != nil {
			return nil, recoveryErr
		}
		nodeRecovery, recoveryErr = recoveryapp.New(nodeRecoveryStore)
		if recoveryErr != nil {
			return nil, recoveryErr
		}
		// The per-interrupt decision ledger is always on with the agent runtime
		// (fanout-interrupt-decisions v1.1, decision D3: no flag).
		executionInterrupts, recoveryErr = repos.NewExecutionInterruptRepository(dependencies.AdmissionPool)
		if recoveryErr != nil {
			return nil, fmt.Errorf("construct execution interrupt repository: %w", recoveryErr)
		}
		agentCancellation, cancelErr := repos.NewCurrentAgentCancelRepository(dependencies.AdmissionPool)
		if cancelErr != nil {
			return nil, fmt.Errorf("construct current agent cancellation repository: %w", cancelErr)
		}
		// fanout-interrupt-decisions v1.1 §8.1: a QUEUED wake row becomes one
		// fanout_wake continuation through the ordinary agent admission.
		fanoutWakes, recoveryErr = agentexecutionapp.NewFanoutWakeAdmitter(executionInterrupts, agentAdmissions, dependencies.Logger)
		if recoveryErr != nil {
			return nil, fmt.Errorf("construct fanout wake admitter: %w", recoveryErr)
		}
		interruptSignals.Wakes = fanoutWakes
		idleStore, idleErr := repos.NewAgentIdleCompactionsRepository(dependencies.AdmissionPool)
		if idleErr != nil {
			return nil, fmt.Errorf("construct idle compaction repository: %w", idleErr)
		}
		idleCompactions, idleErr = agentexecutionapp.NewIdleCompactionAdmitter(idleStore, agentAdmissions, dependencies.Logger)
		if idleErr != nil {
			return nil, fmt.Errorf("construct idle compaction admitter: %w", idleErr)
		}
		idleCompactions = idleCompactions.WithSummaryRevalidation(
			dependencies.CurrentConfigurations.models,
			catalogueProjectID,
			repos.NewCurrentAgentContextPolicyRepository(dependencies.AdmissionPool),
		)
		idleCompactionHook, idleErr = agentexecutionapp.NewIdleCompactionSettleHook(idleStore, idleCompactions, dependencies.Logger)
		if idleErr != nil {
			return nil, fmt.Errorf("construct idle compaction settle hook: %w", idleErr)
		}
		interruptSignals.Live = dependencies.InterruptLiveEvents
		executionInterrupts.SetSignals(interruptSignals)
		// FU-250: a fan-out authorize is checked against the delegated grant
		// store; without its key material every authorize is refused typed.
		if tokens := currentToolkitMCPTokenStore(dependencies.AdmissionPool); tokens != nil {
			executionInterrupts.SetDelegatedTokens(tokens)
		}
		agentCancellation.SetInterruptSignals(interruptSignals)
		agentJobs.SetInterruptSignals(interruptSignals)
		var agentCancellationStore agentexecutionapp.CurrentAgentCancellationStore = agentCancellation
		if dependencies.ConversationActivity != nil {
			agentCancellationStore = activityCancellationStore{next: agentCancellation, activity: dependencies.ConversationActivity}
		}
		agentCancel, cancelErr = agentexecutionapp.NewCurrentAgentCancellationService(agentCancellationStore)
		if cancelErr != nil {
			return nil, fmt.Errorf("construct current agent cancellation service: %w", cancelErr)
		}
		// The read twin of the canceller (issue 254 P2). It is built in the same
		// block and from the same pool, so the poll surface exists exactly when
		// the stop surface does.
		agentTaskState, statusErr := repos.NewCurrentAgentTaskStatusRepository(dependencies.AdmissionPool)
		if statusErr != nil {
			return nil, fmt.Errorf("construct current agent task status repository: %w", statusErr)
		}
		agentTaskStatus, statusErr = agentexecutionapp.NewCurrentAgentTaskStatusService(agentTaskState)
		if statusErr != nil {
			return nil, fmt.Errorf("construct current agent task status service: %w", statusErr)
		}
		agentVersions, targetErr := newCurrentAgentVersionFreezer(
			dependencies.AdmissionPool,
			dependencies.CurrentConfigurations,
			indexCatalogResolver(indexCatalog),
		)
		if targetErr != nil {
			return nil, fmt.Errorf("construct current agent version freezer: %w", targetErr)
		}
		if connectorGate != nil {
			agentVersions = agentVersions.WithConnectorGate(connectorGate)
			// A continuation or nested child of a governed run stays
			// governed on a process that now runs legacy; the freeze reads
			// it only where the profile can have left governed pins.
			if dependencies.CredentialProfile.Governed() || dependencies.CredentialProfile.ContinuationGuard() {
				governance, governanceErr := repos.NewRunGovernance(dependencies.AdmissionPool)
				if governanceErr != nil {
					return nil, fmt.Errorf("construct run governance reader: %w", governanceErr)
				}
				agentVersions = agentVersions.WithRunGovernance(governance)
			}
		}
		// The SAME freezer instance the interactive start path uses. A nested
		// child has to be frozen by the identical rules as its parent —
		// blocked toolkits dropped, internal MCP references injected, `openai`
		// normalized to `agent` — because the native runtime decodes both
		// documents with one decoder and would refuse the child on a
		// difference the author never made.
		agentFreezer = agentVersions
		agentNestedVersions, targetErr = repos.NewCurrentNestedApplicationVersionRepository(
			dependencies.AdmissionPool,
		)
		if targetErr != nil {
			return nil, fmt.Errorf("construct nested application version reader: %w", targetErr)
		}
		// The internal MCP builders are addressed at InternalToolOrigin, a
		// name the worker resolves to InternalToolService on the platform
		// gRPC listener (#1359 U5), never to an HTTP origin.
		agentPrebuiltMCP, prebuiltErr := newCurrentAgentRuntimePrebuiltMCP(
			mcpregistry.NewPrebuiltStore(dependencies.AdmissionPool),
			dependencies.ActorTokenIssuer,
		)
		if prebuiltErr != nil {
			return nil, fmt.Errorf("construct current agent prebuilt MCP resolver: %w", prebuiltErr)
		}
		agentMaterializer, targetErr = storage.NewCurrentAgentConfigurationsMaterializer(
			dependencies.CurrentConfigurations.unsecreter,
			agentPrebuiltMCP,
			storage.WithCurrentToolkitMCPAuthorization(currentToolkitMCPTokenStore(dependencies.AdmissionPool)),
		)
		if targetErr != nil {
			return nil, fmt.Errorf("construct current agent configuration materializer: %w", targetErr)
		}
		agentGuardrails, targetErr := platformconfig.NewGuardrailPolicyAdapter(dependencies.AdmissionPool)
		if targetErr != nil {
			return nil, fmt.Errorf("construct current agent guardrail policy source: %w", targetErr)
		}
		agentStart, targetErr = agentexecutionapp.NewCurrentApplicationStartService(
			agentTargets,
			agentTargets,
			agentTargets,
			agentTargets,
			agentGuardrails,
			agentVersions,
			agentAdmissions,
		)
		if targetErr != nil {
			return nil, fmt.Errorf("construct current agent start service: %w", targetErr)
		}
		// A full capability answers a start before it loads anything.
		if agentJobs != nil {
			agentStart.WithCapacityGate(agentJobs)
		}
		// Persistent, cross-conversation personal memory (#870). WithMemories
		// is a post-construction setter — see its own comment — precisely so
		// this one line is the whole diff needed here, with none of the six
		// *_test.go constructors under agentexecution touched. Built against
		// the SAME admission pool every other resolver in this block uses
		// (agentGuardrails, agentVersions above), not RouterConfig's
		// MemoriesRepo (main.go) — see that field's own comment.
		if codeSources != nil {
			agentStart.WithOriginalSourceDefinitions(codeSources)
		}
		// Auto-discovery in chats (ADR-0080): the installation's setting and
		// its release guard, and the project's own switch. One gate serves the
		// start of a turn and the capability tools of a running one.
		chatDiscoverySwitch, discoverySwitchErr := repos.NewChatDiscoverySwitchRepository(dependencies.AdmissionPool)
		if discoverySwitchErr != nil {
			return nil, fmt.Errorf("construct chat discovery switch repository: %w", discoverySwitchErr)
		}
		launchGate, gateErr := requireSuspensionGate(dependencies.ExecutionSuspensions, "the delegated launch")
		if gateErr != nil {
			return nil, gateErr
		}
		chatDiscoverySwitch.WithSuspensionGate(launchGate).WithToolkitRules(dependencies.DiscoveryToolkits)
		discoveryGate := chatdiscoveryapp.NewGate(
			platformconfig.NewCachedSection(func(ctx context.Context) (platformconfig.ChatDiscoverySettings, error) {
				return platformconfig.LoadChatDiscoverySettings(ctx, dependencies.AdmissionPool)
			}, platformconfig.ChatDiscoverySettingsTTL)).WithProjects(chatDiscoverySwitch).WithFindable(chatDiscoverySwitch)
		orchestratorCapRepo, orchCapErr := repos.NewOrchestratorCapabilitiesRepository(dependencies.AdmissionPool)
		if orchCapErr != nil {
			return nil, fmt.Errorf("construct orchestrator capabilities repository: %w", orchCapErr)
		}
		if codeSources != nil {
			orchestratorCapRepo.WithAllowedPurposes(codeSources.AllowedPurposes())
		}
		toolkitCredentials, scopeErr := credentialScope(dependencies)
		if scopeErr != nil {
			return nil, scopeErr
		}
		orchestratorCapRepo.WithSuspensionGate(launchGate).WithToolkitRules(dependencies.DiscoveryToolkits).WithCredentialScope(toolkitCredentials)
		agentStart.WithOrchestratorCapabilities(orchestratorCapRepo)
		orchestratorCapabilities, orchCapErr = agentexecutionapp.NewOrchestratorCapabilityService(orchestratorCapRepo)
		if orchCapErr != nil {
			return nil, fmt.Errorf("construct orchestrator capability service: %w", orchCapErr)
		}
		orchestratorCapabilities.WithDiscovery(discoveryGate)
		var dbCredsErr error
		dbActionCreds, dbCredsErr = repos.NewDBActionCredentials(
			dependencies.AdmissionPool,
			dependencies.CurrentConfigurations.unsecreter,
		)
		if dbCredsErr != nil {
			return nil, fmt.Errorf("construct DB action credential resolver: %w", dbCredsErr)
		}
		agentStart = agentStart.WithDBActionRules(dbActionCreds)
		if fanoutWakes != nil {
			fanoutWakes = fanoutWakes.WithDBActionRules(dbActionCreds)
		}
		agentStart = agentStart.WithMemories(repos.NewMemoriesRepo(dependencies.AdmissionPool))
		// #1607: the agent's own memory, recalled after the person's.
		var memoryErr error
		if agentMemoryStore, memoryErr = repos.ComposeAgentMemory(dependencies.AdmissionPool); memoryErr != nil {
			return nil, fmt.Errorf("construct agent memory: %w", memoryErr)
		}
		if dependencies.AgentMemoryRanker != nil {
			agentMemoryStore.WithRanker(dependencies.AgentMemoryRanker)
		}
		agentStart = agentStart.WithAgentMemory(agentMemoryStore)
		// The approval policy's pipeline hitl rule (ADR-0041 decision 5).
		pipelineApproval, targetErr := workerapprovalpolicyapp.NewPipelineAdmission(approvalSettings, egressSources)
		if targetErr != nil {
			return nil, targetErr
		}
		// The check reads the saved child pipelines a run reaches through the
		// nested child route's reader, and freezes them with the start's
		// freezer.
		agentStart = agentStart.WithPipelineApproval(pipelineApproval,
			pipelineApprovalChildren{versions: agentNestedVersions})
		agentStart = agentStart.WithContextPolicy(repos.NewCurrentAgentContextPolicyRepository(dependencies.AdmissionPool))
		// Project Context injection (#946). Same post-construction setter
		// idiom, same admission pool. This is what replaced the admission
		// gate that used to 422 every turn in a project whose Settings >
		// Project Context was switched on — see
		// internal/application/agentexecution/projectcontext.go's header.
		agentStart = agentStart.WithProjectContext(repos.NewProjectContextRepo(dependencies.AdmissionPool))
		// Project skills picked in the chat composer's `~` menu: read by id,
		// base version, under the caller's folder visibility. Same setter
		// idiom and admission pool.
		agentStart = agentStart.WithProjectSkills(repos.NewProjectSkillsRepo(dependencies.AdmissionPool))
		// The skills pinned to the turn's conversation (ADR-0050 amendment 1),
		// read at every start next to the message's picks.
		agentStart = agentStart.WithConversationSkills(repos.NewConversationSkillsRepo(dependencies.AdmissionPool))
		// A governed continuation that admission refuses settles its paused
		// turn through the stop's repository (#1485). Only a governed
		// admission refuses that way, so it is inert with governance off.
		var governedRefusals agentexecutionapp.GovernedRefusalSettler = agentCancellation
		if dependencies.ConversationActivity != nil {
			governedRefusals = activityGovernedRefusalSettler{next: agentCancellation, activity: dependencies.ConversationActivity}
		}
		agentStart = agentStart.WithGovernedRefusalSettlement(governedRefusals)
		// @mention notifications (#977). Same setter idiom, same admission
		// pool. The composer has always put the tagged users on the wire; the
		// start route used to REFUSE the field and nothing wrote a row, so a
		// tagged colleague was never told. This is the producer half — the
		// web's `chat_user_mentioned` rendering already existed.
		agentStart = agentStart.WithMentionNotifications(
			repos.NewChatMentionNotificationRepo(dependencies.AdmissionPool),
		)
		// A message for people alone is stored without a turn
		// (people_message.go); the same pool, the same setter idiom.
		var humanMessages agentexecutionapp.HumanMessageStore = repos.NewHumanMessageRepo(dependencies.AdmissionPool)
		if dependencies.ConversationActivity != nil {
			humanMessages = activityHumanMessages{next: humanMessages, activity: dependencies.ConversationActivity}
		}
		agentStart = agentStart.WithHumanMessages(humanMessages)
		// An attached IMAGE reaches the model as bytes (#979). Same setter
		// idiom; the reader is the SAME repository the native runtime's
		// attachment route uses, so both paths agree about what a chat
		// attachment is (the reserved system bucket, a metadata row, matching
		// lengths). Wired only where there IS an object store: without one
		// the honest behaviour is the pre-#979 one — the file is announced by
		// name — and that is what a nil reader produces.
		if dependencies.ObjectStore != nil {
			attachmentImages, attachmentImagesErr := repos.NewCurrentAttachmentObjectRepository(
				dependencies.AdmissionPool,
				dependencies.ObjectStore,
			)
			if attachmentImagesErr != nil {
				return nil, fmt.Errorf("construct attachment image reader: %w", attachmentImagesErr)
			}
			agentStart = agentStart.WithAttachmentImages(attachmentImages)
		}
		// Unattended grants (ADR-0045 decision 2): the platform switch, the
		// approval policy, the run caps and the agent's tier.
		agentStart = agentStart.WithUnattendedGrants(
			unattendedGrantPolicy(dependencies.AdmissionPool, approvalSettings, runCapsSettings, egressSources))
		if dependencies.RunBriefs != nil {
			agentStart = agentStart.WithRunBriefs(runBriefStarter{dependencies.RunBriefs})
		}
		var floorErr error
		if agentFloors, floorErr = repos.NewAgentFloorRepository(dependencies.AdmissionPool); floorErr != nil {
			return nil, fmt.Errorf("construct agent floor repository: %w", floorErr)
		}
		agentStart = agentStart.WithFloor(agentFloors)
		agentStart = agentStart.WithDiscovery(discoveryGate)
		discoveryClearances, clearancesErr := newDiscoveryClearances(dependencies, connectorGate)
		if clearancesErr != nil {
			return nil, clearancesErr
		}
		if discoveryClearances != nil {
			agentStart = agentStart.WithDiscoveryAttachments(discoveryClearances)
		}
		if floorHook, floorErr = agentexecutionapp.NewFloorSettleHook(agentFloors, agentStart,
			repos.NewRunChainsRepository(dependencies.AdmissionPool), dependencies.Logger); floorErr != nil {
			return nil, fmt.Errorf("construct floor settle hook: %w", floorErr)
		}
		agentDispatcher, err := agentexecutionapp.NewDispatcher(agentJobs, agentProducer)
		if err != nil {
			return nil, err
		}
		agentOutbox, err := agentexecutionapp.NewOutboxPublisher(
			agentJobs,
			agentDispatcher,
			executionapp.OutboxPublisherConfig{
				PollInterval:      250 * time.Millisecond,
				VisibilityTimeout: 30 * time.Second,
				BatchSize:         64,
				MaxConcurrent:     8,
				ReportFailure: func(err error) {
					reporters.report("agent outbox publisher", err)
				},
			},
		)
		if err != nil {
			return nil, err
		}
		// An admission that commits a job wakes this process's publisher, so
		// the command leaves at once; the 250 ms poll stays as the backstop
		// (and the only path on another replica).
		agentJobs.SetPublishWake(agentOutbox.Wake)
		agentPublisher = agentOutbox

		toolkitRows, toolkitErr := repos.NewCurrentToolkitsRepository(dependencies.AdmissionPool)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct current direct toolkit repository: %w", toolkitErr)
		}
		toolkitSettings, toolkitNames, _, toolkitErr := newCurrentToolkitSettingsGraph(
			dependencies.AdmissionPool,
			dependencies.CurrentConfigurations,
		)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct current direct toolkit settings graph: %w", toolkitErr)
		}
		toolkitReader, toolkitErr := NewCurrentToolkitReaderAdapter(toolkitRows, toolkitNames)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct current direct toolkit reader: %w", toolkitErr)
		}
		codeToolkitReader, codeToolkitSettings = toolkitReader, toolkitSettings
		standaloneToolkitReader = toolkitReader
		standaloneToolkitSettings = toolkitSettings
		toolkitFreezer, toolkitErr := toolkitexecutionapp.NewCurrentReadToolFreezer(
			toolkitReader,
			toolkitSettings,
			agentGuardrails,
		)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct current direct toolkit freezer: %w", toolkitErr)
		}
		if connectorGate != nil {
			toolkitFreezer = toolkitFreezer.WithConnectorGate(connectorGate)
		}
		// No index catalog here (review round 1, finding 3): a
		// toolkit.execute.read.v1 claim carries no vector token and the worker
		// serves no index tools on the direct read and discovery paths, so
		// Main freezes none — the two sides agree by construction.
		toolkitInputs, toolkitErr := toolkitexecutionapp.NewInputBundleFactory(
			toolkitexecutionapp.InputProfile{
				Classification:        inputClassification,
				RequiredGrantAudience: inputGrantAudience,
			},
			currentRuntimeID,
		)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct direct toolkit input bundle factory: %w", toolkitErr)
		}
		toolkitJobs, toolkitErr = repos.NewToolkitExecuteReadJobsRepository(
			dependencies.AdmissionPool,
			toolkitDispatchPolicy,
		)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct direct toolkit execution jobs: %w", toolkitErr)
		}
		toolkitAdmissions, toolkitErr := toolkitexecutionapp.NewAdmissionService(
			guardToolkitExecute(toolkitJobs, dependencies.ExecutionSuspensions),
			toolkitInputs,
			nil,
			currentRuntimeID,
		)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct direct toolkit admission: %w", toolkitErr)
		}
		toolkitResults, toolkitErr := toolkitexecutionapp.NewResultWaiter(toolkitJobs, 100*time.Millisecond)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct direct toolkit result waiter: %w", toolkitErr)
		}
		toolkitExecute, toolkitErr = toolkitexecutionapp.NewCurrentReadToolExecutionService(
			toolkitFreezer,
			toolkitAdmissions,
			toolkitResults,
		)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct direct toolkit execution service: %w", toolkitErr)
		}
		toolkitDispatcher, toolkitErr := toolkitexecutionapp.NewDispatcher(toolkitJobs, agentProducer)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct direct toolkit dispatcher: %w", toolkitErr)
		}
		toolkitPublisher, toolkitErr = toolkitexecutionapp.NewOutboxPublisher(
			toolkitJobs,
			toolkitDispatcher,
			executionapp.OutboxPublisherConfig{
				PollInterval:      250 * time.Millisecond,
				VisibilityTimeout: 30 * time.Second,
				BatchSize:         64,
				MaxConcurrent:     8,
				ReportFailure: func(err error) {
					reporters.report("toolkit execute outbox publisher", err)
				},
			},
		)
		if toolkitErr != nil {
			return nil, fmt.Errorf("construct direct toolkit publisher: %w", toolkitErr)
		}
	}
	publisherRoot, err := newConfiguredPublisherSet(config.IndexIngestDispatchEnabled, publisher, indexPublisher)
	if err != nil {
		return nil, err
	}
	if config.AgentExecutionDispatchEnabled {
		publisherRoot, err = newPublisherSet(publisherRoot, named("agent outbox publisher", agentPublisher), named("toolkit execute outbox publisher", toolkitPublisher))
		if err != nil {
			return nil, fmt.Errorf("compose agent and direct toolkit publishers: %w", err)
		}
		// #965: the reservation reaper reclaims the slot a start leaks by
		// dying between its reserve commit and its materialize commit. The
		// reservations live on the admission pool, the same pool agentJobs
		// writes them through.
		agentReservationReaper, reaperErr := newAgentAdmissionReservationReaper(
			agentJobs,
			agentAdmissionReservationReaperPollInterval,
			func(err error) {
				reporters.report("agent admission reservation reaper", err)
			},
		)
		if reaperErr != nil {
			return nil, fmt.Errorf("construct agent admission reservation reaper: %w", reaperErr)
		}
		publisherRoot, err = newPublisherSet(publisherRoot, named("agent admission reservation reaper", agentReservationReaper))
		if err != nil {
			return nil, fmt.Errorf("compose agent admission reservation reaper: %w", err)
		}
		if fanoutWakes != nil {
			publisherRoot, err = newPublisherSet(publisherRoot, named("fan-out wake admitter", fanoutWakes))
			if err != nil {
				return nil, fmt.Errorf("compose fanout wake admitter: %w", err)
			}
		}
		if idleCompactions != nil {
			publisherRoot, err = newPublisherSet(publisherRoot, named("idle compaction admitter", idleCompactions))
			if err != nil {
				return nil, fmt.Errorf("compose idle compaction admitter: %w", err)
			}
		}
		// ADR-0045 Amendment 1: waits are composed wherever the agent runtime
		// is; the GitHub reads go through the external_condition egress
		// guard on the poller's own allowlist.
		if agentStart != nil && executionInterrupts != nil {
			externalWaits, err = composeExternalWaits(dependencies.AdmissionPool, config.ExternalConditionEgressAllowlist, executionInterrupts,
				agentStart, codeToolkitReader, codeToolkitSettings, dependencies.ExecutionSuspensions, dependencies.Logger,
				config.SchedulerInstanceID, governedWaits(dependencies, codeToolkitReader))
			if err != nil {
				return nil, fmt.Errorf("compose external condition waits: %w", err)
			}
			if externalWaits != nil {
				publisherRoot, err = newPublisherSet(publisherRoot, named("condition resume admitter", externalWaits.admitter),
					named("external condition poller", externalWaits.runner))
				if err != nil {
					return nil, fmt.Errorf("compose condition resume admitter: %w", err)
				}
			}
		}
		// ADR-0041 decision 5 (#1491): an unattended run's skip is answered
		// and its expired wait is closed, always with the agent runtime.
		if agentStart != nil {
			unattendedStore, storeErr := repos.NewUnattendedApprovalsRepository(dependencies.AdmissionPool)
			if storeErr != nil {
				return nil, fmt.Errorf("construct unattended approvals store: %w", storeErr)
			}
			unattendedApprovals, workerErr := agentexecutionapp.NewUnattendedApprovalWorker(unattendedStore, agentStart,
				dependencies.Logger)
			if workerErr != nil {
				return nil, fmt.Errorf("construct unattended approval worker: %w", workerErr)
			}
			publisherRoot, err = newPublisherSet(publisherRoot, named("unattended approval worker", unattendedApprovals))
			if err != nil {
				return nil, fmt.Errorf("compose unattended approval worker: %w", err)
			}
		}
		// ADR-0045 decision 4: end the unattended chains nothing else ends.
		if dependencies.AdmissionPool != nil {
			chainSweeper, sweepErr := unattendedChainSweeper(dependencies.AdmissionPool, dependencies.Logger)
			if sweepErr != nil {
				return nil, fmt.Errorf("construct unattended chain sweeper: %w", sweepErr)
			}
			publisherRoot, err = newPublisherSet(publisherRoot, named("unattended chain sweeper", chainSweeper))
			if err != nil {
				return nil, fmt.Errorf("compose unattended chain sweeper: %w", err)
			}
		}
	}
	var replayMaintenance *executionReplayRetentionJanitor
	var nodeEvents *repos.NodeEventsRepository
	var replayWake *natsExecutionReplayWakeBus
	var replayWaiter executionapi.ReplayWaiter = pollingReplayWaiter{
		interval: phaseOneReplayPollInterval,
	}
	if config.IndexIngestDispatchEnabled || config.AgentExecutionDispatchEnabled {
		nodeEvents, err = repos.NewNodeEventsRepository(dependencies.OutputPool)
		if err != nil {
			return nil, fmt.Errorf("construct node event replay repository: %w", err)
		}
		replayWake, err = newNATSExecutionReplayWakeBus(runtimeNATS, dependencies.Logger)
		if err != nil {
			return nil, fmt.Errorf("construct execution replay wake bus: %w", err)
		}
		publisherRoot, err = newPublisherSet(publisherRoot, named("execution replay wake bus", replayWake))
		if err != nil {
			return nil, fmt.Errorf("compose execution replay wake bus: %w", err)
		}
		replayWaiter = replayWake
		interruptSignals.Replay = replayWake
		replayRetention, retentionErr := newExecutionReplayRetentionJanitor(
			nodeEvents,
			executionReplayRetentionPollInterval,
			func(err error) {
				reporters.report("execution replay retention janitor", err)
			},
		)
		if retentionErr != nil {
			return nil, fmt.Errorf("construct execution replay retention janitor: %w", retentionErr)
		}
		replayMaintenance = replayRetention
		publisherRoot, err = newPublisherSet(publisherRoot, named("execution replay retention janitor", replayRetention))
		if err != nil {
			return nil, fmt.Errorf("compose execution replay retention janitor: %w", err)
		}

		// The reconcilers below are index-ingest machinery, but they used to sit
		// under the combined `IndexIngest || AgentExecution` condition above.
		// indexMetaTerminalEffect and indexManualStopCleanupEffect are only
		// constructed when index ingest is enabled, so a runtime with agent
		// execution ON and index ingest OFF — the only shape available to a
		// deployment without the LiteLLM facade, since validateRuntimeComposition
		// requires it for index ingest — panicked here on a nil dereference
		// (`2*indexMetaTerminalEffect.concurrency`) before serving a request.
		// The node-event replay repository, wake bus and retention janitor above
		// stay shared: agent execution needs all three.
		if config.IndexIngestDispatchEnabled {
			indexMetaReconciler, reconcileErr := newCurrentIndexMetaTerminalReconciler(
				indexMetaTerminalEffect,
				500*time.Millisecond,
				2*indexMetaTerminalEffect.concurrency,
				func(err error) {
					reporters.report("index metadata terminal reconciler", err)
				},
			)
			if reconcileErr != nil {
				return nil, fmt.Errorf(
					"construct current index metadata terminal reconciler: %w",
					reconcileErr,
				)
			}
			publisherRoot, err = newPublisherSet(publisherRoot, named("index metadata terminal reconciler", indexMetaReconciler))
			if err != nil {
				return nil, fmt.Errorf(
					"compose current index metadata terminal reconciler: %w",
					err,
				)
			}
			indexManualStopCleanupReconciler, reconcileErr :=
				newCurrentIndexManualStopCleanupReconciler(
					indexManualStopCleanupEffect,
					500*time.Millisecond,
					4,
					func(err error) {
						reporters.report("index manual Stop cleanup reconciler", err)
					},
				)
			if reconcileErr != nil {
				return nil, fmt.Errorf(
					"construct current index manual Stop cleanup reconciler: %w",
					reconcileErr,
				)
			}
			publisherRoot, err = newPublisherSet(
				publisherRoot,
				named("index manual Stop cleanup reconciler", indexManualStopCleanupReconciler),
			)
			if err != nil {
				return nil, fmt.Errorf(
					"compose current index manual Stop cleanup reconciler: %w",
					err,
				)
			}
			// The registry's tombstone sweeper finishes the vector deletion of
			// deleted indexes. It runs only in rust mode.
			if indexRegistry != nil {
				sweeper, sweeperErr := indexregistryapp.NewTombstoneSweeper(
					indexRegistry.repo,
					indexRegistry.vectors,
					indexRegistry.report,
					DefaultIndexTombstoneBatch,
				)
				if sweeperErr != nil {
					return nil, fmt.Errorf("construct index tombstone sweeper: %w", sweeperErr)
				}
				tombstoneReconciler, reconcileErr := newIndexTombstoneReconciler(
					sweeper, DefaultIndexTombstoneInterval, dependencies.Logger,
				)
				if reconcileErr != nil {
					return nil, fmt.Errorf("construct index tombstone reconciler: %w", reconcileErr)
				}
				publisherRoot, err = newPublisherSet(publisherRoot, named("index tombstone reconciler", tombstoneReconciler))
				if err != nil {
					return nil, fmt.Errorf("compose index tombstone reconciler: %w", err)
				}
			}
		}
	}
	if dependencies.ConfigurationLifecycleReconciler != nil {
		configurationLifecycle, lifecycleErr := newCurrentConfigurationLifecyclePublisher(
			dependencies.ControlPool,
			dependencies.ConfigurationLifecycleReconciler,
			dependencies.Logger,
		)
		if lifecycleErr != nil {
			return nil, fmt.Errorf("construct current configuration lifecycle processor: %w", lifecycleErr)
		}
		publisherRoot, err = newPublisherSet(publisherRoot, named("configuration lifecycle processor", configurationLifecycle))
		if err != nil {
			return nil, fmt.Errorf("compose current configuration lifecycle processor: %w", err)
		}
	}

	controlSessions, err := repos.NewWorkloadSessionsRepository(dependencies.ControlPool)
	if err != nil {
		return nil, fmt.Errorf("construct control workload sessions: %w", err)
	}
	controlPeerAuthorizer, err := workloadauth.NewPeerAuthorizer(controlSessions)
	if err != nil {
		return nil, err
	}
	controlPeerAuthorizer.WithLogger(dependencies.Logger, "runtime control")
	capabilityVersions := configuredWorkerCapabilityVersions(config, toolkitRoute)
	verifier, err := control.NewProductionCommandVerifier(control.ProductionVerifierConfig{
		EnvelopeSchemaRevision: envelopeSchemaRevision,
		ProtocolRevision:       protocolRevision,
		CapabilityVersions:     capabilityVersions,
		LimitsRevision:         limitsRevision,
		MaxWorkerCommandBytes:  maxWorkerCommandBytes,
		MaxInputManifestBytes:  maxInputManifestBytes,
		MaxStringBytes:         maxSafeStringBytes,
	}, verificationKeys)
	if err != nil {
		return nil, err
	}
	controlClaimsRepository, err := repos.NewClaimsRepository(dependencies.ControlPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime claims: %w", err)
	}
	controlClaims, err := executionapp.NewClaimService(controlClaimsRepository, nil, claimLeaseTTL)
	if err != nil {
		return nil, err
	}
	inputs, err := repos.NewInputBundlesRepository(dependencies.ControlPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime input bundles: %w", err)
	}
	settlementsRepository, err := repos.NewSettlementsRepository(dependencies.ControlPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime settlements: %w", err)
	}
	var settlementOptions []executionapp.SettlementOption
	if dependencies.PipelineRuns != nil && dependencies.DomainEvents != nil {
		// pipeline.run.succeeded/failed — see Dependencies.PipelineRuns' own
		// doc comment for the full story. Both must be present: a hook with
		// no emitter to call, or an emitter with no tracker to look the
		// execution up in, could do nothing useful anyway.
		settlementOptions = append(settlementOptions,
			executionapp.WithAfterSettleHooks(pipelineruns.NewSettlementHook(dependencies.PipelineRuns, dependencies.DomainEvents)))
	}
	settlementOptions = append(settlementOptions, workspaceSettlementHooks(dependencies.Workspace, dependencies.Logger)...)
	settlementOptions = append(settlementOptions, activitySettlementHooks(dependencies.ConversationActivity)...)
	settlementOptions = append(settlementOptions,
		unattendedSettlementHooks(dependencies.AdmissionPool, agentStart, dependencies.RunBriefs, agentFloors, dependencies.Logger)...)
	settlementOptions = append(settlementOptions, runFinishedSettlementHooks(dependencies.AdmissionPool, dependencies.Logger)...)
	// A run that ended without parking leaves cards nothing can apply; the
	// wake sweep closes them (contract §5, §8a). Kick it once the turn settles.
	settlementOptions = append(settlementOptions, executionapp.WithAfterSettleHooks(
		func(_ context.Context, proposal executionapp.SettlementProposal, _ executionapp.SettlementReceipt) {
			if changesConversationActivity(proposal) && interruptSignals.Wakes != nil {
				interruptSignals.Wakes.Kick()
			}
		}))
	if idleCompactionHook != nil {
		settlementOptions = append(settlementOptions, executionapp.WithAfterSettleHooks(idleCompactionHook.AfterSettle))
	}
	// After-settle hooks run concurrently. The unattended chain hook keeps a
	// chain open while its message owes a floor turn, QUEUED or STARTED by
	// this hook (PendingFloorTurns), so their order does not matter.
	if floorHook != nil {
		settlementOptions = append(settlementOptions, executionapp.WithAfterSettleHooks(floorHook.AfterSettle))
	}
	settlements, err := executionapp.NewSettlementService(settlementsRepository, settlementOptions...)
	if err != nil {
		return nil, err
	}
	if config.AgentExecutionDispatchEnabled && dependencies.AdmissionPool != nil {
		// #4419: a run its worker abandoned still ends without a person.
		abandonedRuns, abandonedErr := repos.NewAbandonedRunsRepository(dependencies.AdmissionPool)
		if abandonedErr != nil {
			return nil, fmt.Errorf("construct abandoned runs: %w", abandonedErr)
		}
		abandonedSettler, abandonedErr := newAbandonedRunSettler(abandonedRuns, settlements, dependencies.Logger)
		if abandonedErr != nil {
			return nil, fmt.Errorf("construct abandoned run settler: %w", abandonedErr)
		}
		publisherRoot, err = newPublisherSet(publisherRoot, named("abandoned run settler", abandonedSettler))
		if err != nil {
			return nil, fmt.Errorf("compose abandoned run settler: %w", err)
		}
	}
	var sandboxGrants *control.SandboxGrantIssuer
	if len(config.SandboxAudiences) != 0 {
		sandboxGrants, err = control.NewSandboxGrantIssuer(config.SigningKeyID, privateKey, config.SandboxAudiences, time.Now)
		if err != nil {
			return nil, fmt.Errorf("construct sandbox grant issuer: %w", err)
		}
	}
	compiledSnapshots, compiledProfiles, err := configureCompiledSnapshotAuthority(ctx, config, dependencies)
	if err != nil {
		return nil, err
	}
	compiledFrameLimit := 0
	if compiledSnapshots != nil {
		compiledFrameLimit = compiledSnapshotRequestLimit
	}
	originalCodeIntents, codeOwnerClient, codeOwnerSigner, err := configureCodeOwner(config, dependencies.AdmissionPool, privateKey, compiledSnapshots, compiledProfiles, codeDefinitions)
	if err != nil {
		return nil, err
	}
	if originalCodeIntents != nil {
		originalCodeIntents.WithPreparedExtensions(dependencies.OriginalCodeWorkspaceVerifier, dependencies.OriginalCodeBrokerVerifier)
	}
	if codeOwnerClient != nil {
		defer func() {
			if codeOwnerClient != nil && closeNATS {
				codeOwnerClient.Close()
			}
		}()
	}
	recoveryOwners.Code = originalCodeIntents
	browserView, err := configureBrowserView(config, dependencies, privateKey)
	if err != nil {
		return nil, err
	}
	if browserView != nil {
		defer func() {
			if closeNATS {
				browserView.client.Close()
			}
		}()
		if err := attachBrowserSessionMaintenance(replayMaintenance, browserView.sessions); err != nil {
			return nil, err
		}
	}

	var compiledAuthority runtimedomain.RustSnapshotIndex
	if compiledSnapshots != nil {
		compiledAuthority = compiledSnapshots
	}
	vectorTokens, err := newVectorClaimTokenIssuer(config, dependencies)
	if err != nil {
		return nil, err
	}
	// The `remove_index` tool's Main half (ADR-0030 I1): only the Rust indexing
	// runtime has a registry to delete from. As an interface it must stay a
	// nil INTERFACE on the Python path, not a typed nil the server would call.
	var indexRemovals control.IndexRemover
	if rustIndexing && indexRegistry != nil {
		remover, removerErr := newClaimIndexRemover(
			dependencies.ContentPool,
			indexRegistry,
			dependencies.PermissionResolver,
			dependencies.Logger,
		)
		if removerErr != nil {
			return nil, fmt.Errorf("construct index removal: %w", removerErr)
		}
		indexRemovals = remover
	}
	workerEgressProxy, err := newWorkerEgressProxy(dependencies.Workspace)
	if err != nil {
		return nil, err
	}
	if workerEgressProxy != nil {
		// Lease renewal re-issues the claim's token from the claim's own
		// signed command (issue 3507).
		workerEgressProxy.Commands = controlClaimsRepository
	}
	controlServer, err := control.NewServer(control.ServerConfig{
		WorkerEgressProxy:      workerEgressProxy,
		VectorTokens:           vectorTokens,
		IndexRemovals:          indexRemovals,
		SandboxGrants:          sandboxGrants,
		CompiledSnapshots:      compiledAuthority,
		CompiledProfiles:       compiledProfiles,
		OriginalCodeWorkspaces: originalCodeIntents,
		SandboxBundles:         config.AgentExecutionDispatchEnabled && dependencies.ObjectStore != nil && sandboxGrants != nil,
		MaxInputManifestBytes:  maxInputManifestBytes,
		MaxInputEntries:        maxInputEntries,
		MaxInputContentBytes:   maxInputContentBytes,
		MaxStringBytes:         maxSafeStringBytes,
	}, controlPeerAuthorizer, verifier, controlClaims, inputs, settlements)
	if err != nil {
		return nil, err
	}
	controlServer.WithRefusalSignals(dependencies.RuntimeRefusals)
	if dependencies.CredentialProfile.Governed() || dependencies.CredentialProfile.ContinuationGuard() {
		// A governed execution's command without its security context is
		// refused at the claim (#1115). Flag off with no governed pins, the
		// claim path reads nothing new.
		pins, pinsErr := repos.NewCredentialGovernanceStore(dependencies.AdmissionPool)
		if pinsErr != nil {
			return nil, fmt.Errorf("construct admission pin reader: %w", pinsErr)
		}
		controlServer.WithGovernedPins(pins)
	}
	if dependencies.CredentialProfile.Governed() {
		// A governed run's revocation epochs, at claim and lease renewal
		// (#1121). Flag off, neither path reads anything new.
		epochs, err := epoch.NewPostgresStore(dependencies.ControlPool)
		if err != nil {
			return nil, err
		}
		contexts, err := epoch.NewPostgresContextLoader(dependencies.ControlPool)
		if err != nil {
			return nil, err
		}
		runs, err := epoch.NewRunChecker(contexts, epochs)
		if err != nil {
			return nil, err
		}
		revoker, err := epoch.NewPostgresAuthorityRevoker(dependencies.ControlPool)
		if err != nil {
			return nil, err
		}
		if _, err := controlServer.WithGovernedEpochs(runs, revoker); err != nil {
			return nil, fmt.Errorf("compose governed epoch checks: %w", err)
		}
	}
	if dependencies.MaxRunWall != nil {
		wallCaps, err := repos.NewRunWallCapRepository(dependencies.ControlPool)
		if err != nil {
			return nil, fmt.Errorf("compose the run wall cap: %w", err)
		}
		if _, err := controlServer.WithRunWallCap(dependencies.MaxRunWall, wallCaps); err != nil {
			return nil, fmt.Errorf("compose the run wall cap: %w", err)
		}
	}
	if dependencies.ExecutionSuspensions != nil {
		publisherRoot, err = newPublisherSet(publisherRoot, named("suspension invalidation fan-out", suspensionInvalidationRunner{
			gate: dependencies.ExecutionSuspensions, transport: natsSuspensionTransport{conn: runtimeNATS},
		}))
		if err != nil {
			return nil, fmt.Errorf("compose suspension invalidation fan-out: %w", err)
		}
	}
	if dependencies.SecurityInvalidations != nil {
		publisherRoot, err = newPublisherSet(publisherRoot, named("security invalidation fan-out", securityInvalidationRunner{
			hub: dependencies.SecurityInvalidations, transport: natsSecurityInvalidationTransport{conn: runtimeNATS},
		}))
		if err != nil {
			return nil, fmt.Errorf("compose security invalidation fan-out: %w", err)
		}
	}
	if dependencies.Workspace.complete() {
		// The take-back signal rides the lease poll, as cancellation does.
		controlServer.WithWorkspaceWrapUps(dependencies.Workspace.Lifecycle)
	}
	// Steering during execution (client contract 1.27): it exists exactly
	// when the stop does, because both act on the same running chat turn.
	// The worker claims the queue over this control plane; the routes and
	// the claim wake the execution event stream after commit.
	var steering *agentexecutionapp.SteeringService
	if agentCancel != nil {
		catalogueProjectID := dependencies.CurrentConfigurations.publicProjectID
		steeringStore, steeringErr := repos.NewSteeringRepositoryWithCatalogue(dependencies.AdmissionPool, catalogueProjectID)
		if steeringErr != nil {
			return nil, fmt.Errorf("construct steering repository: %w", steeringErr)
		}
		var waker agentexecutionapp.SteeringWaker
		if replayWake != nil {
			waker = replayWake
		}
		steering, steeringErr = agentexecutionapp.NewSteeringService(steeringStore, waker)
		if steeringErr != nil {
			return nil, fmt.Errorf("construct steering service: %w", steeringErr)
		}
		controlServer.WithSteeringMessages(steering)
	}
	workspaceServer, err := newWorkspaceStoreServer(controlPeerAuthorizer, controlClaims, dependencies)
	if err != nil {
		return nil, err
	}

	outputInbox, err := repos.NewOutputInboxRepository(dependencies.OutputPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime output inbox: %w", err)
	}
	results, err := repos.NewConfigurationValidationResultsRepository(dependencies.OutputPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime validation projector: %w", err)
	}
	runtimeFailureResults, err := repos.NewRuntimeFailureResultsRepository(dependencies.OutputPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime failure projector: %w", err)
	}
	outputSessions, err := repos.NewWorkloadSessionsRepository(dependencies.OutputPool)
	if err != nil {
		return nil, fmt.Errorf("construct output workload sessions: %w", err)
	}
	outputPeerAuthorizer, err := workloadauth.NewPeerAuthorizer(outputSessions)
	if err != nil {
		return nil, err
	}
	outputPeerAuthorizer.WithLogger(dependencies.Logger, "runtime output")
	outputClaimsRepository, err := repos.NewClaimsRepository(dependencies.OutputPool)
	if err != nil {
		return nil, fmt.Errorf("construct output claims: %w", err)
	}
	outputClaims, err := executionapp.NewClaimService(outputClaimsRepository, nil, claimLeaseTTL)
	if err != nil {
		return nil, err
	}
	validationOutput, err := outputapp.NewConfigurationValidationService(outputInbox, outputClaims, results)
	if err != nil {
		return nil, err
	}
	// The failure frame's blocked notice reads `reported` from the
	// security_signals section (ADR-0058 E6.1b), and so does a tool-call
	// error's (E6.9).
	noticeSettings := platformconfig.NewSecurityNoticeReader(dependencies.AdmissionPool)
	runtimeFailureOptions := []outputapp.RuntimeFailureOption{
		outputapp.WithNoticeSettings(noticeSettings),
	}
	if dependencies.PipelineRuns != nil {
		// The error-text half of pipeline.run.failed — see
		// output.FailureObserver's own doc comment for why this is captured
		// here, before settlement, rather than at the AfterSettle hook above.
		runtimeFailureOptions = append(runtimeFailureOptions,
			outputapp.WithFailureObserver(pipelineruns.NewFailureObserver(dependencies.PipelineRuns)))
	}
	runtimeFailures, err := outputapp.NewRuntimeFailureService(
		outputInbox,
		outputClaims,
		runtimeFailureResults,
		runtimeFailureOptions...,
	)
	if err != nil {
		return nil, err
	}
	outputServerConfig := output.ServerConfig{
		OutputSchemaRevision: outputSchemaRevision,
		MaxFrameBytes:        maxOutputFrameBytes,
		CreditFrames:         1,
		CreditBytes:          maxOutputFrameBytes,
	}
	var outputServer *output.Server
	var outputServerErr error
	var agentOutput *outputapp.AgentExecutionService
	var toolkitOutput *outputapp.ToolkitExecuteReadService
	if config.AgentExecutionDispatchEnabled {
		agentResults, err := repos.NewAgentExecutionResultsRepository(dependencies.OutputPool)
		if err != nil {
			return nil, fmt.Errorf("construct agent execution result repository: %w", err)
		}
		agentResults.SetInterruptSignals(interruptSignals)
		agentOutput, err = outputapp.NewAgentExecutionService(
			agentJobs,
			outputClaims,
			agentResults,
		)
		if err != nil {
			return nil, err
		}
		toolkitResultRepository, toolkitOutputErr := repos.NewToolkitExecuteReadResultsRepository(
			dependencies.OutputPool,
		)
		if toolkitOutputErr != nil {
			return nil, fmt.Errorf("construct direct toolkit result repository: %w", toolkitOutputErr)
		}
		toolkitOutput, toolkitOutputErr = outputapp.NewToolkitExecuteReadService(
			toolkitJobs,
			outputClaims,
			toolkitResultRepository,
		)
		if toolkitOutputErr != nil {
			return nil, fmt.Errorf("construct direct toolkit output service: %w", toolkitOutputErr)
		}
	}
	var nodeEventOutput *outputapp.NodeEventService
	if config.IndexIngestDispatchEnabled || config.AgentExecutionDispatchEnabled {
		nodeEventOutput, err = outputapp.NewNodeEventService(outputClaims, nodeEvents,
			outputapp.WithNodeEventNoticeSettings(noticeSettings))
		if err != nil {
			return nil, err
		}
	}
	var agentOutputIngestor output.AgentExecutionIngestor = agentOutput
	var nodeEventOutputIngestor output.NodeEventIngestor = nodeEventOutput
	// The ingestor chain's innermost link: agentOutput, or agentOutput wrapped
	// to end a cloud turn once its result is projected (ADR-0034).
	var agentOutputNext outputAgentExecutionIngestor = agentOutput
	if agentOutput != nil && dependencies.Workspace.complete() {
		agentOutputNext = finishingAgentExecutionIngestor{
			next: agentOutput, lifecycle: dependencies.Workspace.Lifecycle, logger: dependencies.Logger,
		}
		agentOutputIngestor = agentOutputNext
	}
	if replayWake != nil {
		if agentOutput != nil {
			agentOutputIngestor = wakingAgentExecutionIngestor{
				next: agentOutputNext,
				wake: replayWake,
			}
		}
		if nodeEventOutput != nil {
			nodeEventOutputIngestor = wakingNodeEventIngestor{
				next: nodeEventOutput,
				wake: replayWake,
			}
		}
	}
	// toolkitCallToolResults is built HERE rather than inside the tool-run
	// runtime below, because the output listener is composed before the shared
	// toolkit input services. It writes only `output_inbox`, so it depends
	// on nothing but the output pool.
	var toolkitCallToolResults *repos.ToolkitCallToolResultsRepository
	if config.IndexIngestDispatchEnabled || toolkitRoute.enabled {
		var indexOutput output.IndexIngestIngestor
		if config.IndexIngestDispatchEnabled {
			indexResults, err := repos.NewIndexIngestResultsRepository(dependencies.OutputPool, repos.IndexIngestOutputPolicy{
				LimitsRevision:    limitsRevision,
				ArtifactMediaType: indexArtifactMediaType,
				MaxArtifactBytes:  maxIndexArtifactBytes,
			})
			if err != nil {
				return nil, fmt.Errorf("construct index ingest result repository: %w", err)
			}
			if rustIndexing {
				// The worker reports, Main records: the typed result is applied
				// to the index registry in the transaction that projects it.
				indexResults.WithIndexRegistry()
			}
			indexOutput, err = outputapp.NewIndexIngestService(indexResults, outputClaims, indexResults, indexResults)
			if err != nil {
				return nil, err
			}
		}
		var agents output.AgentExecutionIngestor
		var options []output.ServerOption
		if toolkitRoute.enabled {
			toolkitCallToolResults, err = repos.NewToolkitCallToolResultsRepository(dependencies.OutputPool)
			if err != nil {
				return nil, fmt.Errorf("construct tool-run result repository: %w", err)
			}
			toolkitCallToolOutput, err := outputapp.NewToolkitCallToolService(
				toolkitCallToolResults, outputClaims, toolkitCallToolResults,
			)
			if err != nil {
				return nil, err
			}
			options = append(options, output.WithToolkitCallTool(toolkitCallToolOutput))
		}
		if config.ToolkitDiscoveryEnabled {
			results, buildErr := repos.NewToolkitAvailableToolsResultsRepository(dependencies.OutputPool)
			if buildErr != nil {
				return nil, buildErr
			}
			service, buildErr := outputapp.NewToolkitAvailableToolsService(results, outputClaims, results)
			if buildErr != nil {
				return nil, buildErr
			}
			options = append(options, output.WithToolkitAvailableTools(service))
		}
		if config.AgentExecutionDispatchEnabled {
			agents = agentOutputIngestor
			options = append(options, output.WithToolkitExecuteRead(toolkitOutput))
		}
		outputServer, outputServerErr = output.NewServerWithCapabilities(
			outputServerConfig,
			outputPeerAuthorizer,
			validationOutput,
			runtimeFailures,
			indexOutput,
			agents,
			nodeEventOutputIngestor,
			options...,
		)
	} else if config.AgentExecutionDispatchEnabled {
		outputServer, outputServerErr = output.NewServerWithAgentToolkitAndNodeEvents(
			outputServerConfig,
			outputPeerAuthorizer,
			validationOutput,
			runtimeFailures,
			agentOutputIngestor,
			toolkitOutput,
			nodeEventOutputIngestor,
		)
	} else {
		outputServer, outputServerErr = output.NewServer(
			outputServerConfig,
			outputPeerAuthorizer,
			validationOutput,
			runtimeFailures,
		)
	}
	if outputServerErr != nil {
		return nil, outputServerErr
	}
	outputServer.WithRefusalSignals(dependencies.RuntimeRefusals)
	outputServer.WithSecuritySignals(dependencies.WorkerSignals)

	contentRepository, err := storage.NewPostgresContentRepository(dependencies.ContentPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime content repository: %w", err)
	}
	var contentServer *storage.ContentServer
	var indexStart indexingapi.StartUseCase
	var toolkitCallTool toolkitrun.UseCase
	var codeToolkitRuns *toolkitcallapp.RunService
	var toolkitDiscovery discovery.UseCase
	var toolkitDiscoveryRuntime *currentToolkitDiscoveryRuntime
	var currentIndex *currentIndexRuntime
	var toolkitDiscoveryArtifacts *repos.ToolkitDiscoveryArtifactRepository
	if config.ToolkitDiscoveryEnabled {
		if dependencies.ObjectStore == nil {
			return nil, errors.New("toolkit discovery requires durable object storage")
		}
		toolkitDiscoveryArtifacts, err = repos.NewToolkitDiscoveryArtifactRepository(dependencies.ContentPool, dependencies.ObjectStore)
		if err != nil {
			return nil, err
		}
	}
	var projectSystemTokens storage.ProjectSystemTokenIssuer
	if config.IndexSchedulingEnabled {
		projectSystemTokens = currentProjectSystemTokenAdapter{
			source: dependencies.ProjectSystemTokenSource,
		}
	}
	var runtimeToken *storage.EliteaClientTokenService
	if config.IndexIngestDispatchEnabled || config.AgentExecutionDispatchEnabled {
		// projectSecretsHeader is what stops the SDK sending the literal
		// "secret" (#408). The worker asks for it with its bearer token and
		// puts it on every call it makes back to this service, so the
		// version-details route can refuse a project that has no value instead
		// of accepting a value printed in the legacy source.
		projectSecretsHeader := secretsHeaderByNumber{vault: secretsapi.NewHandler(dependencies.ContentPool)}
		if projectSystemTokens != nil {
			runtimeToken, err = storage.NewEliteaClientTokenServiceWithSchedules(
				contentRepository,
				dependencies.ActorTokenIssuer,
				projectSystemTokens,
				dependencies.ProjectTokenValidator,
				projectSecretsHeader,
			)
		} else {
			runtimeToken, err = storage.NewEliteaClientTokenService(
				contentRepository,
				dependencies.ActorTokenIssuer,
				dependencies.ProjectTokenValidator,
				projectSecretsHeader,
			)
		}
		if err != nil {
			return nil, fmt.Errorf("construct runtime worker client-token context: %w", err)
		}
		runtimeToken.WithWorkspaceContext(newWorkspaceContextResolver(dependencies))
		browserContext, browserErr := newBrowserContextResolver(dependencies)
		if browserErr != nil {
			return nil, fmt.Errorf("construct runtime browser context: %w", browserErr)
		}
		runtimeToken.WithBrowserContext(browserContext)
		if dependencies.RunTokens != nil {
			runtimeToken.WithRunTokens(dependencies.RunTokens)
		}
		if dependencies.InternalOBO != nil {
			runtimeToken.WithInternalOBO(dependencies.InternalOBO)
		}
		if dependencies.AdmissionPool != nil {
			// The console assistant's turn gets its grant credential here and
			// nowhere else (ADR-0064 section 4).
			runtimeToken.WithConsoleAssistantGrants(consoleAssistantGrants{
				issuer: assistantgrant.RunIssuer{Pool: dependencies.AdmissionPool},
			})
		}
	}
	// nestedApplicationVersions is what makes agent-as-tool executable at all:
	// without this route the native worker reaches
	// `resolve_application_version` and fails the whole turn with
	// `native_agent.dependency_unavailable`, because it refuses by design to
	// fall back to the mutable public version endpoint
	// (services/elitea-worker-rust/src/transport/runtime_context.rs:328-333).
	var nestedApplicationVersions *storage.RuntimeApplicationVersionService
	if config.AgentExecutionDispatchEnabled {
		nestedApplicationVersions, err = storage.NewRuntimeApplicationVersionService(
			contentRepository,
			agentNestedVersions,
			agentFreezer,
			agentMaterializer,
		)
		if err != nil {
			return nil, fmt.Errorf("construct nested application version context: %w", err)
		}
	}
	// The desktop's resolved definition (ADR-0029 decision 5a): the same
	// reader and the same freezer instance as the nested child above, and no
	// materializer at all.
	var clientApplicationVersions *storage.ClientApplicationVersionService
	if config.AgentExecutionDispatchEnabled {
		clientApplicationVersions, err = composeClientApplicationVersions(
			dependencies.AdmissionPool, agentNestedVersions, agentFreezer)
		if err != nil {
			return nil, fmt.Errorf("construct client application version service: %w", err)
		}
	}
	if nestedApplicationVersions != nil && codeSources != nil {
		nestedApplicationVersions.WithFrozenSavedChildVersionCapture(codeSources)
	}
	if nestedApplicationVersions != nil {
		servingGate, gateErr := requireSuspensionGate(dependencies.ExecutionSuspensions, "the saved agent version service")
		if gateErr != nil {
			return nil, gateErr
		}
		nestedApplicationVersions.WithSuspensionGate(servingGate)
	}
	if nestedApplicationVersions != nil {
		toolkitCredentials, scopeErr := credentialScope(dependencies)
		if scopeErr != nil {
			return nil, scopeErr
		}
		if started := repos.NewStartedToolkits(dependencies.AdmissionPool, dependencies.DiscoveryToolkits, toolkitCredentials); started != nil {
			nestedApplicationVersions.WithStartedToolkits(started)
		}
	}
	if nestedApplicationVersions != nil && dbActionCreds != nil {
		nestedApplicationVersions.WithDBActionRules(dbActionCreds)
	}
	// A served child carries its declared data classes (ADR-0044 decision 3),
	// read from the same agent registry as the root's, once the delegation
	// section was saved.
	nestedApplicationVersions.WithDataClasses(delegationDataClasses)
	// attachmentObjects is what lets an attached DOCUMENT reach the model as
	// text rather than as a filename. The native runtime has no other channel
	// to object storage (no vault, no `artifact` toolkit family, and an egress
	// allowlist that reaches the model gateway alone), so without this route a
	// chunk flagged `needs_content_extraction` is announced and skipped
	// (services/elitea-worker-rust/src/agents/attachments.rs).
	//
	// A nil ObjectStore leaves it nil, and the route unregistered: mixed
	// deployments keep the Centry artifacts capability authoritative and run
	// this service with no Go object store at all, and there the honest answer
	// is that the runtime keeps announcing files it cannot read — not a route
	// that exists and fails.
	var attachmentObjects *storage.RuntimeAttachmentObjectService
	if config.AgentExecutionDispatchEnabled && dependencies.ObjectStore != nil {
		attachmentSource, attachmentErr := repos.NewCurrentAttachmentObjectRepository(
			dependencies.AdmissionPool,
			dependencies.ObjectStore,
		)
		if attachmentErr != nil {
			return nil, fmt.Errorf("construct attachment object reader: %w", attachmentErr)
		}
		// One extractor per process: its PDF engine bounds how many PDFs
		// are parsed at once, and the repository doubles as the sidecar
		// store (elitea_storage.attachment_extractions).
		extractor := extract.New(extract.DefaultLimits())
		attachmentObjects, err = storage.NewRuntimeAttachmentObjectService(
			contentRepository,
			attachmentSource,
			extractor,
			attachmentSource,
		)
		if err != nil {
			return nil, fmt.Errorf("construct attachment object context: %w", err)
		}
		// Compile PDFium now, not inside the first PDF request's wait:
		// compiling takes seconds, and without this even a one-page PDF
		// can answer "processing" on a fresh process.
		// It starts after the first readiness pass (Dependencies.Ready), so
		// the compile does not compete with the first checks for the pod's
		// CPU. A failure still only logs.
		go warmAfterReady(ctx, dependencies.Ready, func() { warmAttachmentExtractor(extractor, dependencies.Logger) })
	}
	// runtimeArtifacts is the `artifact` toolkit family's own plane (#906).
	// Before it, an artifact toolkit attached to an agent was skipped at
	// assembly on the native worker (`agent_toolkit_skipped
	// reason_code=unsupported_toolkit_family`) — the toggle did nothing, and
	// for an agent whose only tool was that one the turn sometimes failed
	// outright. It is built on the ADMISSION pool and the deployment's object
	// store, and it is nil — the routes unregistered — wherever either the
	// agent dispatch plane or that store is absent, for the reason the
	// attachment reader's own comment above gives.
	var runtimeArtifacts *storage.RuntimeArtifactObjectService
	if config.AgentExecutionDispatchEnabled && dependencies.ObjectStore != nil {
		artifactSource, artifactErr := repos.NewCurrentRuntimeArtifactRepository(
			dependencies.AdmissionPool,
			dependencies.ObjectStore,
		)
		if artifactErr != nil {
			return nil, fmt.Errorf("construct runtime artifact plane: %w", artifactErr)
		}
		runtimeArtifacts, err = storage.NewRuntimeArtifactObjectService(
			contentRepository,
			artifactSource,
		)
		if err != nil {
			return nil, fmt.Errorf("construct runtime artifact context: %w", err)
		}
	}
	// entityBuilders is the WRITE half of the same argument (#940 A8): the two
	// chat-authored builder modules — `skills_builder` and
	// `project_context_builder` — give the model a tool that creates or
	// updates a Skill or the Project Context from the conversation, and the
	// native runtime has no other channel to this service's tenant data for
	// exactly the reasons the attachment route's own comment above gives.
	//
	// It is built on the ADMISSION pool, the same pool the attachment reader
	// takes, because the write must land in the same database the claimed
	// execution_jobs row lives in.
	var entityBuilders *storage.RuntimeEntityBuilderService
	// The agent memory tools (#1607): the same claim and pool as the
	// builder writes, absent wherever they are.
	var agentMemoryTools *storage.RuntimeAgentMemoryService
	if agentMemoryStore != nil {
		agentMemoryTools, err = storage.NewRuntimeAgentMemoryService(contentRepository, agentMemoryStore)
		if err != nil {
			return nil, fmt.Errorf("construct agent memory tools: %w", err)
		}
	}
	if config.AgentExecutionDispatchEnabled {
		builderSink, builderErr := repos.NewCurrentRuntimeEntityBuilderRepository(
			dependencies.AdmissionPool,
		)
		if builderErr != nil {
			return nil, fmt.Errorf("construct runtime entity builder writer: %w", builderErr)
		}
		entityBuilders, err = storage.NewRuntimeEntityBuilderService(
			contentRepository,
			builderSink,
			builderSink,
		)
		if err != nil {
			return nil, fmt.Errorf("construct runtime entity builder context: %w", err)
		}
	}
	if config.IndexIngestDispatchEnabled {
		currentIndex, err = newCurrentIndexRuntime(
			dependencies.AdmissionPool,
			dependencies.CurrentConfigurations,
			config,
			indexDispatchPolicy,
			indexRegistry,
			dependencies.ExecutionSuspensions,
			func(err error) {
				reporters.report("index metadata initializer", err)
			},
		)
		if err != nil {
			return nil, fmt.Errorf("construct current index runtime: %w", err)
		}
		contentMaterializer := currentIndex.materializer
		// Agent and index inputs share this listener. Both worker implementations
		// need the agent resolver for frozen MCP references.
		if agentMaterializer != nil {
			contentMaterializer = agentMaterializer
		}
		// One listener serves both capabilities, so when agent execution is
		// dispatched alongside index ingest the nested route belongs here too.
		// Registering it is not a widening, but only because the service asks
		// for AgentRuntimeContextAuthorizer: the claim authorizer selects the
		// project and actor from the execution row, while the REQUEST names
		// the application and version inside that project — so an index claim
		// on this shared listener could otherwise read any agent version in
		// the project it was admitted for. The capability filter in
		// AuthorizeAgentRuntimeContext is what makes that false.
		if nestedApplicationVersions != nil && attachmentObjects != nil {
			contentServer, err = storage.NewAgentAttachmentRuntimeContentServerWithLimits(
				contentRepository,
				contentRepository,
				contentMaterializer,
				runtimeToken,
				nestedApplicationVersions,
				attachmentObjects,
				maxInputContentBytes,
				maxContentRequests,
			)
		} else if nestedApplicationVersions != nil {
			contentServer, err = storage.NewNestedAgentRuntimeContentServerWithLimits(
				contentRepository,
				contentRepository,
				contentMaterializer,
				runtimeToken,
				nestedApplicationVersions,
				maxInputContentBytes,
				maxContentRequests,
			)
		} else {
			contentServer, err = storage.NewMaterializingRuntimeContentServerWithLimits(
				contentRepository,
				contentRepository,
				contentMaterializer,
				runtimeToken,
				maxInputContentBytes,
				maxContentRequests,
			)
		}
		if err != nil {
			return nil, err
		}
		indexStart = currentIndex.start

		indexPublishers := []publisherRunner{
			publisherRoot,
			named("index metadata initializer", currentIndex.initializer),
		}
		if config.IndexSchedulingEnabled {
			catalog, catalogErr := repos.NewCurrentIndexScheduleCatalog(
				dependencies.AdmissionPool,
			)
			if catalogErr != nil {
				return nil, fmt.Errorf(
					"construct current index schedule catalog: %w",
					catalogErr,
				)
			}
			systemIdentity, identityErr :=
				storage.NewProjectSystemIdentityService(
					currentProjectSystemIdentityAdapter{source: dependencies.ProjectSystemTokenSource},
				)
			if identityErr != nil {
				return nil, fmt.Errorf(
					"construct current index schedule identity: %w",
					identityErr,
				)
			}
			inspector, inspectorErr := newCurrentIndexScheduleInspector(
				currentIndex.exact,
			)
			if inspectorErr != nil {
				return nil, inspectorErr
			}
			executor, executorErr := indexscheduleapp.NewCurrentExecutor(
				currentIndex.toolkits,
				currentIndex.settings,
				systemIdentity,
				inspector,
				currentIndex.inputs,
				currentIndex.start,
			)
			if executorErr != nil {
				return nil, executorErr
			}
			executor.WithMandates(dependencies.IndexScheduleMandates, dependencies.IndexScheduleMandateGate)
			if dependencies.IndexScheduleMandateGate != nil {
				// A governed index run's toolkit credential is frozen under
				// its mandate's binding and redeemed from the broker (#1473).
				freezer, freezerErr := governedAgentCredentials(dependencies.CredentialProfile, dependencies.AdmissionPool)
				if freezerErr != nil {
					return nil, fmt.Errorf("construct governed index credentials: %w", freezerErr)
				}
				if freezer != nil {
					executor.WithCredentialFreezer(freezer)
				}
			}
			notifications, notificationErr :=
				repos.NewCurrentIndexScheduleNotificationRepository(
					dependencies.ControlPool,
				)
			if notificationErr != nil {
				return nil, notificationErr
			}
			failures, err := newRegistryIndexScheduleFailureRecorder(
				currentIndex.toolkits,
				indexRegistry.repo,
				notifications,
			)
			if err != nil {
				return nil, err
			}
			indexRunner, runnerErr := indexscheduleapp.NewRunner(
				catalog,
				currentIndexSchedulingAvailability{},
				executor,
				failures,
			)
			if runnerErr != nil {
				return nil, runnerErr
			}
			indexRunner.WithLogger(dependencies.Logger)
			firstScans, firstScansErr := repos.NewScheduleOccurrenceRepository(dependencies.AdmissionPool)
			if firstScansErr != nil {
				return nil, fmt.Errorf("construct index schedule start: %w", firstScansErr)
			}
			indexRunner.WithSchedulingStart(func(ctx context.Context) (time.Time, error) {
				return firstScans.FirstOccurrence(ctx, schedulingapp.RegisteredJob{
					ID: currentIndexScheduleCapability, Revision: currentIndexScheduleRevision,
				})
			})
			indexDueWork, dueWorkErr := newCurrentIndexScheduleDueWork(
				indexRunner,
			)
			if dueWorkErr != nil {
				return nil, dueWorkErr
			}
			patchRepository, patchErr := repos.NewIndexRegistrySchedulePatchRepository(
				dependencies.AdmissionPool,
			)
			if patchErr != nil {
				return nil, patchErr
			}
			scheduleUpdate, updateErr := indexscheduleapp.NewService(
				patchRepository,
			)
			if updateErr != nil {
				return nil, updateErr
			}
			deleteRepository, deleteErr :=
				repos.NewCurrentIndexScheduleDeleteRepository(
					dependencies.AdmissionPool,
				)
			if deleteErr != nil {
				return nil, deleteErr
			}
			scheduleDelete, deleteErr := indexscheduleapp.NewDeleteService(
				deleteRepository,
			)
			if deleteErr != nil {
				return nil, deleteErr
			}
			currentIndex.scheduleUpdate = scheduleUpdate
			currentIndex.scheduleDelete = scheduleDelete
			currentIndex.scheduleAction = indexDueWork
			schedule, scheduleErr := schedulingapp.ParseCron(
				currentIndexScheduleCadence,
			)
			if scheduleErr != nil {
				return nil, fmt.Errorf(
					"parse current index schedule cadence: %w",
					scheduleErr,
				)
			}

			// The retention sweeper (S14) piggybacks on this registry when the
			// Go artifacts capability is enabled. Mixed deployments keep the
			// current Centry artifacts capability authoritative, so a nil store
			// deliberately omits only this job, not index scheduling itself. This
			// job and the two below also need MaintenanceSweepsEnabled.
			var retentionHandler schedulingapp.Handler
			var retentionSchedule schedulingapp.Schedule
			if config.MaintenanceSweepsEnabled && dependencies.ObjectStore != nil {
				artifactBuckets, artifactBucketsErr := repos.NewArtifactBucketsRepository(dependencies.AdmissionPool)
				if artifactBucketsErr != nil {
					return nil, fmt.Errorf("construct artifact buckets repository: %w", artifactBucketsErr)
				}
				artifactObjects, artifactObjectsErr := repos.NewArtifactObjectsRepository(dependencies.AdmissionPool)
				if artifactObjectsErr != nil {
					return nil, fmt.Errorf("construct artifact objects repository: %w", artifactObjectsErr)
				}
				artifactNotifications, artifactNotificationsErr := repos.NewArtifactRetentionNotificationRepository(dependencies.AdmissionPool)
				if artifactNotificationsErr != nil {
					return nil, fmt.Errorf("construct artifact retention notification repository: %w", artifactNotificationsErr)
				}
				// S20a: reclaims elitea_storage.attachment_chunks rows left by
				// abandoned chunked attachment uploads — see
				// artifactRetentionAttachmentChunksRepository's own doc comment.
				attachmentChunks, attachmentChunksErr := repos.NewAttachmentChunksRepository(dependencies.AdmissionPool)
				if attachmentChunksErr != nil {
					return nil, fmt.Errorf("construct attachment chunks repository: %w", attachmentChunksErr)
				}
				// Reclaims the bytes behind an expired, never-committed
				// transfer grant — see sweepExpiredGrants's own doc comment
				// for why no other sweep can see them.
				artifactGrants, artifactGrantsErr := repos.NewArtifactTransferGrantsRepository(dependencies.AdmissionPool)
				if artifactGrantsErr != nil {
					return nil, fmt.Errorf("construct artifact transfer grants repository: %w", artifactGrantsErr)
				}
				retentionSweep, retentionSweepErr := newArtifactRetentionSweep(
					artifactObjects, artifactBuckets, artifactNotifications, artifactGrants, dependencies.ObjectStore,
				)
				if retentionSweepErr != nil {
					return nil, fmt.Errorf("construct artifact retention sweep: %w", retentionSweepErr)
				}
				retentionHandler = retentionSweep.WithAttachmentChunks(attachmentChunks)
				parsedRetentionSchedule, retentionScheduleErr := schedulingapp.ParseCron(
					artifactRetentionSweepCadence,
				)
				if retentionScheduleErr != nil {
					return nil, fmt.Errorf(
						"parse artifact retention sweep cadence: %w",
						retentionScheduleErr,
					)
				}
				retentionSchedule = parsedRetentionSchedule
			}

			// The agent-media orphan sweep (#1855): it reads every tenant's
			// references and deletes from the object store, so it needs both.
			var agentMediaHandler schedulingapp.Handler
			var agentMediaSchedule schedulingapp.Schedule
			if config.MaintenanceSweepsEnabled && dependencies.ObjectStore != nil && dependencies.AdmissionPool != nil {
				agentMediaReferences, agentMediaReferencesErr := repos.NewAgentMediaReferencesRepository(dependencies.AdmissionPool)
				if agentMediaReferencesErr != nil {
					return nil, fmt.Errorf("construct agent media references repository: %w", agentMediaReferencesErr)
				}
				agentMediaSweep, agentMediaSweepErr := newAgentMediaOrphanSweep(agentMediaReferences, dependencies.ObjectStore)
				if agentMediaSweepErr != nil {
					return nil, fmt.Errorf("construct agent media orphan sweep: %w", agentMediaSweepErr)
				}
				parsedAgentMediaSchedule, agentMediaScheduleErr := schedulingapp.ParseCron(agentMediaOrphanSweepCadence)
				if agentMediaScheduleErr != nil {
					return nil, fmt.Errorf("parse agent media orphan sweep cadence: %w", agentMediaScheduleErr)
				}
				agentMediaHandler = agentMediaSweep
				agentMediaSchedule = parsedAgentMediaSchedule
			}

			// The personal-access-token expiry notice (#940 A3). Built here
			// beside the retention sweep because it is the same kind of thing:
			// a periodic producer whose whole effect is a row a user reads.
			// A nil admission pool leaves both handler and schedule nil, and
			// scheduledJobs then registers no job at all rather than one that
			// cannot run.
			var patExpiryHandler schedulingapp.Handler
			var patExpirySchedule schedulingapp.Schedule
			if config.MaintenanceSweepsEnabled && dependencies.AdmissionPool != nil {
				patExpiryNotifier, patExpiryNotifierErr := repos.NewPATNotifier(dependencies.AdmissionPool)
				if patExpiryNotifierErr != nil {
					return nil, fmt.Errorf("construct personal access token expiry notifier: %w", patExpiryNotifierErr)
				}
				patExpirySweepHandler, patExpirySweepErr := newPATExpirySweep(patExpiryNotifier)
				if patExpirySweepErr != nil {
					return nil, fmt.Errorf("construct personal access token expiry sweep: %w", patExpirySweepErr)
				}
				parsedPATExpirySchedule, patExpiryScheduleErr := schedulingapp.ParseCron(patExpirySweepCadence)
				if patExpiryScheduleErr != nil {
					return nil, fmt.Errorf(
						"parse personal access token expiry sweep cadence: %w",
						patExpiryScheduleErr,
					)
				}
				patExpiryHandler = patExpirySweepHandler
				patExpirySchedule = parsedPATExpirySchedule
			}

			// One scan observes all projects and may cover the same due index
			// occurrence as an older scan. Claiming scan occurrences in
			// parallel only makes the product runner's overlap guard release
			// them for retry. Claim one at a time, with a bounded catch-up
			// budget; PostgreSQL occurrence leases and stable per-index
			// idempotency remain the cross-replica correctness boundary.
			schedulerConfig := schedulingapp.Config{
				InstanceID:      config.SchedulerInstanceID,
				LeaseDuration:   currentIndexScheduleLeaseDuration,
				MaxParallel:     1,
				PageSize:        1,
				MaxPagesPerTick: 4,
			}
			registry, registryErr := scheduledJobRegistry(
				schedulerConfig.LeaseDuration,
				scheduledJobs(
					indexDueWork, retentionHandler, patExpiryHandler, agentMediaHandler,
					schedule, retentionSchedule, patExpirySchedule, agentMediaSchedule,
				)...,
			)
			if registryErr != nil {
				return nil, fmt.Errorf(
					"register current index scheduled admission: %w",
					registryErr,
				)
			}
			occurrences, occurrenceErr :=
				repos.NewScheduleOccurrenceRepository(
					dependencies.AdmissionPool,
				)
			if occurrenceErr != nil {
				return nil, fmt.Errorf(
					"construct scheduled occurrence repository: %w",
					occurrenceErr,
				)
			}
			scheduler, schedulerErr := schedulingapp.NewRunner(
				occurrences,
				registry,
				schedulerConfig,
				dependencies.Logger,
			)
			if schedulerErr != nil {
				return nil, fmt.Errorf(
					"construct current index scheduler: %w",
					schedulerErr,
				)
			}
			// The operator registry (#1369): switch a job off or change its
			// schedule without a restart.
			routineControls, controlsErr := repos.NewPlatformRoutineControls(
				dependencies.AdmissionPool,
			)
			if controlsErr != nil {
				return nil, fmt.Errorf(
					"construct platform routine controls: %w",
					controlsErr,
				)
			}
			scheduler.WithControls(routineControls)
			indexPublishers = append(indexPublishers, named("index scheduler", scheduler))
		}
		publisherRoot, err = newPublisherSet(indexPublishers...)
		if err != nil {
			return nil, fmt.Errorf(
				"compose current index lifecycle: %w",
				err,
			)
		}
	} else if config.AgentExecutionDispatchEnabled {
		if attachmentObjects != nil {
			contentServer, err = storage.NewAgentAttachmentRuntimeContentServerWithLimits(
				contentRepository,
				contentRepository,
				agentMaterializer,
				runtimeToken,
				nestedApplicationVersions,
				attachmentObjects,
				maxInputContentBytes,
				maxContentRequests,
			)
		} else {
			contentServer, err = storage.NewNestedAgentRuntimeContentServerWithLimits(
				contentRepository,
				contentRepository,
				agentMaterializer,
				runtimeToken,
				nestedApplicationVersions,
				maxInputContentBytes,
				maxContentRequests,
			)
		}
		if err != nil {
			return nil, err
		}
	} else {
		contentServer, err = storage.NewContentServerWithLimits(contentRepository, contentRepository, maxInputContentBytes, maxContentRequests)
		if err != nil {
			return nil, err
		}
	}
	if toolkitRoute.enabled {
		toolCallRecords, recordsErr := repos.NewToolCallRecordsRepository(dependencies.AdmissionPool)
		if recordsErr != nil {
			return nil, recordsErr
		}
		toolkitCallToolRuntime, toolRunErr := newCurrentToolkitCallToolRuntime(
			dependencies.AdmissionPool,
			toolkitCallToolResults,
			standaloneToolkitReader, standaloneToolkitSettings,
			dependencies.ToolkitCatalogue,
			dependencies.WorkerToolkitCapability,
			toolkitCallToolProducer,
			toolkitCallToolDispatchPolicy,
			0,
			toolCallRecords,
			dependencies.ExecutionSuspensions,
			dependencies.Logger,
			indexCatalogOption(indexCatalog),
			toolkitConnectorOption(connectorGate),
		)
		if toolRunErr != nil {
			return nil, toolRunErr
		}
		toolkitCallTool = toolkitCallToolRuntime.run
		codeToolkitRuns = toolkitCallToolRuntime.run
		publisherRoot, err = newPublisherSet(publisherRoot, named("toolkit call-tool recovery", toolkitCallToolRuntime))
		if err != nil {
			return nil, err
		}
		if config.ToolkitDiscoveryEnabled {
			toolkitDiscoveryRuntime, err = newCurrentToolkitDiscoveryRuntime(dependencies.AdmissionPool, standaloneToolkitReader, standaloneToolkitSettings, dependencies.ToolkitCatalogue, dependencies.WorkerToolkitCapability, toolkitDiscoveryProducer, toolkitCallToolDispatchPolicy, toolkitDiscoveryArtifacts, dependencies.Logger)
			if err != nil {
				return nil, err
			}
			// Under approved_only an approved custom MCP server's listing
			// keeps only its pinned tools, as Load Tools does (#1501).
			toolkitDiscovery = toolkitDiscoveryRuntime.service.WithConnectorGate(connectorGate)
		}
		if toolkitDiscoveryRuntime != nil {
			publisherRoot, err = newPublisherSet(publisherRoot, named("toolkit discovery housekeeping", toolkitDiscoveryRuntime))
			if err != nil {
				return nil, err
			}
		}
	}
	if toolkitDiscoveryArtifacts != nil {
		contentServer.WithToolkitDiscoveryArtifacts(toolkitDiscoveryArtifacts)
	}
	// Registered once, after whichever branch above built the listener: both
	// agent-execution branches want the builder routes and the index-only
	// branch leaves entityBuilders nil, so the routes are ABSENT rather than
	// present-and-refusing wherever agent execution is not dispatched.
	contentServer = contentServer.WithRuntimeEntityBuilders(entityBuilders)
	contentServer = contentServer.WithRuntimeAgentMemory(agentMemoryTools)
	// hand_floor (#1611): the same claim and pool, absent wherever agent
	// execution is not dispatched.
	// AdmitExternalWait (ADR-0045 Amendment 1): absent where waits are not
	// composed, so the route answers Unimplemented.
	if externalWaits != nil {
		waitService, waitErr := storage.NewRuntimeExternalWaitService(contentRepository, externalWaits.service)
		if waitErr != nil {
			return nil, fmt.Errorf("construct external wait admission: %w", waitErr)
		}
		contentServer = contentServer.WithExternalWaits(waitService)
	}
	if agentFloors != nil {
		handFloor, floorErr := storage.NewRuntimeHandFloorService(contentRepository, agentFloors)
		if floorErr != nil {
			return nil, fmt.Errorf("construct hand floor tool: %w", floorErr)
		}
		contentServer = contentServer.WithRuntimeHandFloor(handFloor)
	}
	// The check of a granted call (ADR-0069 decision 14.2a, #4588): the same
	// claim and pool. Absent wherever agent execution is not dispatched, so the
	// route answers Unimplemented and a worker asks a person.
	if agentFloors != nil {
		// The check judges each call against the world as it is now: the marks,
		// the rules, the access of the owner and the suspensions. Without a
		// permission resolver the owner's access cannot be read, which is a
		// "no" (the worker asks a person).
		grantWorld, grantUseErr := repos.NewPostgresWebhookGrantWorld(dependencies.AdmissionPool,
			func(ctx context.Context, projectID objectids.ProjectID, owner objectids.UserID) (bool, error) {
				return pipelinetriggers.HoldsRunPermission(ctx, dependencies.PermissionResolver, projectID, owner)
			})
		if grantUseErr != nil {
			return nil, fmt.Errorf("construct webhook grant world: %w", grantUseErr)
		}
		grantUse, grantUseErr := storage.NewRuntimeWebhookGrantService(contentRepository,
			repos.NewWebhookGrantStore(dependencies.AdmissionPool,
				platformconfig.WebhookGrantSettingsSource{Pool: dependencies.AdmissionPool}).WithWorld(grantWorld))
		if grantUseErr != nil {
			return nil, fmt.Errorf("construct webhook grant check: %w", grantUseErr)
		}
		contentServer = contentServer.WithRuntimeWebhookGrant(grantUse)
	}
	// The check of a call of a found tool (ADR-0080, #5040): the same claim and
	// pool. Absent, the worker asks for every call and runs none of them.
	if agentFloors != nil {
		discoveryClearances, clearancesErr := newDiscoveryClearances(dependencies, connectorGate)
		if clearancesErr != nil {
			return nil, clearancesErr
		}
		if discoveryClearances != nil {
			check, checkErr := storage.NewRuntimeDiscoveryClearanceService(contentRepository, discoveryClearances)
			if checkErr != nil {
				return nil, fmt.Errorf("construct discovery call check: %w", checkErr)
			}
			contentServer = contentServer.WithRuntimeDiscoveryClearance(check)
		}
	}
	// propose_agent (#1615): the same claim and pool; the person's create
	// permission is resolved at the call. Absent where hand_floor is.
	if agentFloors != nil && dependencies.PermissionResolver != nil {
		proposals, proposalsErr := repos.ComposeAgentProposals(dependencies.AdmissionPool)
		if proposalsErr != nil {
			return nil, fmt.Errorf("construct agent proposals store: %w", proposalsErr)
		}
		proposeAgent, proposeErr := storage.NewRuntimeProposeAgentService(contentRepository, proposals, dependencies.PermissionResolver)
		if proposeErr != nil {
			return nil, fmt.Errorf("construct propose agent tool: %w", proposeErr)
		}
		contentServer = contentServer.WithRuntimeProposeAgent(proposeAgent)
	}
	// propose_dismissal (#1616): the same claim and pool; the guards run in
	// the workforce store. Absent where hand_floor is.
	if agentFloors != nil {
		workforce, workforceErr := repos.ComposeAgentWorkforce(dependencies.AdmissionPool, nil)
		if workforceErr != nil {
			return nil, fmt.Errorf("construct agent workforce store: %w", workforceErr)
		}
		proposeDismissal, dismissalErr := storage.NewRuntimeProposeDismissalService(contentRepository, workforce)
		if dismissalErr != nil {
			return nil, fmt.Errorf("construct propose dismissal tool: %w", dismissalErr)
		}
		contentServer = contentServer.WithRuntimeProposeDismissal(proposeDismissal)
		// The Marketplace tools of the same workforce manager (ADR-0051
		// decision 6, #1632), on the same claim, pool and store.
		marketplaceWorkforce, marketplaceErr := storage.NewRuntimeMarketplaceWorkforceService(contentRepository, workforce)
		if marketplaceErr != nil {
			return nil, fmt.Errorf("construct marketplace workforce tools: %w", marketplaceErr)
		}
		contentServer = contentServer.WithRuntimeMarketplaceWorkforce(marketplaceWorkforce)
	}
	// The `artifact` toolkit family's four routes (#906), registered the same
	// way and nil for the same reasons: no agent dispatch, or no Go object
	// store, leaves them ABSENT rather than present-and-failing. A mixed
	// deployment that keeps Centry's artifacts authoritative therefore keeps
	// the honest old behaviour — the native worker skips the toolkit — instead
	// of gaining a family whose every call answers 503.
	contentServer = contentServer.WithRuntimeArtifacts(runtimeArtifacts)
	// The content plane's authentication refusals go to the same sink as
	// the control, output and workspace planes' (ADR-0058 E2.4d, #3340).
	contentServer = contentServer.WithRefusalSignals(dependencies.RuntimeRefusals)
	if dependencies.CredentialBroker != nil {
		contentServer.WithCredentialBroker(dependencies.CredentialBroker)
	}
	if dependencies.CredentialProfile.Governed() || dependencies.CredentialProfile.ContinuationGuard() {
		// A governed run's client-token response carries no secrets-header
		// value (#1118). Flag off with no governed pins, the token path reads
		// nothing new.
		contentPins, pinsErr := repos.NewCredentialGovernanceStore(dependencies.ContentPool)
		if pinsErr != nil {
			return nil, fmt.Errorf("construct content pin reader: %w", pinsErr)
		}
		contentServer.WithGovernedPins(contentPins)
	}
	if codeSources != nil {
		contentServer.WithSavedChildScopes(codeSources)
	}
	// HTTP actions (T-5D 5d-1/5d-3). The runtime-context ExecuteHTTPAction RPC is
	// live wherever agent dispatch and the configurations vault are composed,
	// and absent otherwise.
	if config.AgentExecutionDispatchEnabled && dependencies.CurrentConfigurations != nil {
		var scopeReader storage.SavedChildScopeReader
		if codeSources != nil {
			scopeReader = codeSources
		}
		httpActions, err := newRuntimeHTTPActions(config, dependencies, scopeReader)
		if err != nil {
			return nil, err
		}
		contentServer.WithRuntimeHTTPActions(httpActions)
	}
	if originalCodeIntents != nil {
		contentServer.WithOriginalCodeIntents(originalCodeIntents)
	}
	if nodeRecoveryStore != nil {
		contentServer.WithNodeRecoveryControl(nodeRecoveryStore).WithNodeRecoveryResults(nodeRecoveryStore)
	}
	if executionInterrupts != nil {
		// Private claim-fenced decision fetch/ACK (fanout-interrupt-decisions
		// v1.1 §7) on the same mTLS listener as node recovery control.
		contentServer.WithExecutionInterrupts(executionInterrupts)
	}
	if config.AgentExecutionDispatchEnabled && dependencies.ObjectStore != nil && sandboxGrants != nil {
		sandboxSpoolDir, err = os.MkdirTemp("", "elitea-sandbox-bundles-")
		if err != nil {
			return nil, fmt.Errorf("create private sandbox bundle staging: %w", err)
		}
		bundleStore, err := storage.NewSandboxBundleStore(dependencies.ObjectStore, sandboxSpoolDir, 4)
		if err != nil {
			return nil, fmt.Errorf("construct sandbox bundle storage: %w", err)
		}
		bundleContent, err := storage.NewSandboxBundleContentService(bundleStore, verificationKeys, config.SandboxAudiences, time.Now)
		if err != nil {
			return nil, fmt.Errorf("construct sandbox bundle content service: %w", err)
		}
		contentServer.WithSandboxBundles(bundleContent)
		depCacheRepo, err := repos.NewSandboxDependencyCacheRepository(dependencies.AdmissionPool, repos.SandboxDependencyCacheConfig{})
		if err != nil {
			return nil, fmt.Errorf("construct sandbox dependency cache repository: %w", err)
		}
		depCacheService, err := storage.NewSandboxDependencyCacheService(depCacheRepo, bundleStore, repos.DefaultSandboxDepCacheTTL)
		if err != nil {
			return nil, fmt.Errorf("construct sandbox dependency cache service: %w", err)
		}
		contentServer.WithSandboxDependencyCache(depCacheService)
		if err = attachSandboxDependencyCacheMaintenance(replayMaintenance, bundleStore, depCacheRepo, "dep-cache-"+filepath.Base(sandboxSpoolDir), time.Now); err != nil {
			return nil, err
		}
		if err = attachCodeConsumers(contentServer, config, dependencies, originalCodeIntents, codeOwnerClient, codeOwnerSigner, sandboxGrants, bundleStore, contentRepository, codeToolkitReader, codeToolkitSettings, codeToolkitRuns, replayMaintenance); err != nil {
			return nil, err
		}
		if compiledSnapshots != nil {
			compiledContent, err := storage.NewCompiledSnapshotContentService(bundleStore, compiledSnapshots, verificationKeys, config.SandboxAudiences, time.Now)
			if err != nil {
				return nil, fmt.Errorf("construct compiled snapshot content: %w", err)
			}
			contentServer.WithCompiledSnapshots(compiledContent)
			if err = attachCompiledSnapshotMaintenance(replayMaintenance, bundleStore, compiledSnapshots, "compiled-snapshot-"+filepath.Base(sandboxSpoolDir)); err != nil {
				return nil, err
			}
		}
	}

	vectorIntrospection, err := newVectorIntrospection(config, dependencies)
	if err != nil {
		return nil, err
	}
	egressAuditServer, egressAuditMerger, err := newEgressAudit(config, dependencies)
	if err != nil {
		return nil, err
	}
	if egressAuditMerger != nil && dependencies.ControlPool != nil {
		// The worker's own egress reports (ADR-0044 decision 2): the run's
		// `worker` row beside the proxy's, final when the run settles.
		controlServer.WithEgressSummaries(workerEgressSummaries{
			merger: egressAuditMerger, projects: repos.NewEgressRunSummaries(dependencies.ControlPool),
		})
	}
	if dependencies.ControlPool != nil {
		// The worker's step records (ADR-0042, #1499): persisted, chained per
		// run and anchored into the tenant's security audit chain at
		// settlement. Without an object store the digests are kept and the
		// content is not.
		runSteps, err := newRunStepsService(dependencies)
		if err != nil {
			return nil, err
		}
		controlServer.WithRunSteps(runSteps)
		// The sub-agents a run started (ADR-0050 decisions 4 and 9d,
		// #1614): one ephemeral_agents row per spawn.
		ephemeralAgents, err := repos.NewEphemeralAgents(dependencies.ControlPool)
		if err != nil {
			return nil, err
		}
		controlServer.WithEphemeralAgents(ephemeralAgentRecorder{store: ephemeralAgents})
	}
	if browserView != nil {
		// The worker reports its run's browser session here (the view
		// relay's session table, #1597).
		controlServer.WithBrowserSessions(browserSessionRecorder{sessions: browserView.sessions}, browserView.audiences)
	}
	if dependencies.DelegationAssertions != nil {
		controlServer.WithDelegationAssertions(dependencies.DelegationAssertions)
	}
	grpcStreams := config.GRPCStreams.withDefaults()
	privateServers, err := runtimegrpc.NewPrivateServerSet(runtimegrpc.PrivateServerConfig{
		ControlAddress:                  config.ControlAddress,
		OutputAddress:                   config.OutputAddress,
		ContentAddress:                  config.ContentAddress,
		ControlTLS:                      controlTLS,
		OutputTLS:                       outputTLS,
		ContentTLS:                      contentTLS,
		ControlMaxRequestBytes:          maxGRPCRequestBytes,
		CompiledSnapshotMaxRequestBytes: compiledFrameLimit,
		ControlMaxResponseBytes:         maxGRPCResponseBytes,
		OutputMaxRequestBytes:           maxGRPCRequestBytes,
		OutputMaxResponseBytes:          maxGRPCResponseBytes,
		ControlGRPC:                     phaseOneGRPCPolicy(grpcStreams.Control),
		OutputGRPC:                      phaseOneGRPCPolicy(grpcStreams.Output),
		ContentGRPC:                     contentGRPCPolicy(grpcStreams.Content),
		ShutdownTimeout:                 15 * time.Second,
	}, runtimegrpc.PrivateServices{
		Control: controlServer,
		Output:  outputServer,
		Content: []runtimegrpc.PlatformService{{
			Name: runtimev1.RuntimeContentService_ServiceDesc.ServiceName,
			// Every RPC binds its own authority: an execution claim and fence in
			// metadata, or a signed sandbox grant naming this exact peer.
			Clients:  grpcauth.AnyVerifiedPeer(),
			Register: contentServer.Register,
		}},
		VectorIntrospection: vectorIntrospectionOrNil(vectorIntrospection),
		Workspace:           workspaceServer,
		EgressAudit:         egressAuditServerOrNil(egressAuditServer),
	})
	if err != nil {
		return nil, err
	}

	replay, err := repos.NewReplayEventsRepository(dependencies.ReplayPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime replay repository: %w", err)
	}
	executionObservers, err := repos.NewExecutionObserverAuthority(dependencies.ReplayPool)
	if err != nil {
		return nil, fmt.Errorf("construct runtime execution observer authority: %w", err)
	}
	publicAuthorizer, err := newPostgresPublicAuthorizer(
		sqlcgen.New(dependencies.AdmissionPool),
		sqlcgen.New(dependencies.ReplayPool),
		dependencies.PermissionResolver,
		executionObservers,
	)
	if err != nil {
		return nil, err
	}
	publicRoutes, err := newPublicRoutes(
		publicAuthorizer,
		validationSubmitter,
		replay,
		replayWaiter,
		indexStart,
		agentStart,
		toolkitCallTool,
		int(dependencies.ReplayPool.Config().MaxConns),
		config.SSEStreamLimits,
		delegationReviewerFor(dependencies),
		consoleAssistantEvents(dependencies),
	)
	if err != nil {
		return nil, err
	}
	publicRoutes.ToolkitDiscovery = toolkitDiscovery
	if publicRoutes.BrowserView, err = newBrowserViewHandler(browserView, dependencies.ReplayPool, executionObservers, dependencies.PermissionResolver); err != nil {
		return nil, err
	}
	if currentIndex != nil {
		publicRoutes.IndexCancel = currentIndex.cancel
		publicRoutes.IndexMeta = currentIndex.indexMeta
		publicRoutes.IndexMetaDelete = currentIndex.indexDelete
		publicRoutes.IndexConfiguration = currentIndex.indexConfig
		if config.IndexSchedulingEnabled {
			publicRoutes.IndexScheduleUpdate = currentIndex.scheduleUpdate
			publicRoutes.IndexScheduleDelete = currentIndex.scheduleDelete
		}
	}
	if nodeRecovery != nil {
		publicRoutes.NodeRecovery = nodeRecovery
	}
	if executionInterrupts != nil {
		publicRoutes.ExecutionInterrupts = executionInterrupts
	}
	if externalWaits != nil {
		publicRoutes.ExternalWaits = externalWaits.service
	}
	if agentCancel != nil {
		publicRoutes.AgentCancel = agentCancel
	}
	if steering != nil {
		publicRoutes.Steering = steering
	}
	if toolkitExecute != nil {
		publicRoutes.ToolkitExecuteRead = toolkitExecute
	}
	if agentTaskStatus != nil {
		publicRoutes.AgentTaskStatus = agentTaskStatus
	}
	if clientApplicationVersions != nil {
		publicRoutes.ClientApplicationVersions = clientApplicationVersions
	}
	if attachmentObjects != nil {
		publicRoutes.AttachmentExtraction = attachmentObjects
	}
	if orchestratorCapabilities != nil {
		publicRoutes.OrchestratorCapabilities = orchestratorCapabilities
	}

	closeNATS = false
	return &Runtime{
		publisher:              publisherRoot.withLogger(dependencies.Logger),
		runners:                publisherRoot,
		private:                privateServers,
		runtimeNATS:            runtimeNATS,
		sandboxSpoolDir:        sandboxSpoolDir,
		codeOwnerClient:        codeOwnerClient,
		browserViewClient:      browserViewCloser(browserView),
		publicRoutes:           publicRoutes,
		configurationValidator: currentSDKConfigurationValidator,
		egressAudit:            egressAuditMerger,
		vectorIntrospection:    vectorIntrospection,
	}, nil
}

// phaseOneGRPCPolicy bounds the control and output listeners. A connection
// that reaches its age gets GOAWAY and its running streams finish: a streamed
// run is long, so a fixed grace would cut it. The listener's shutdown timeout
// still bounds a stop.
func phaseOneGRPCPolicy(maxConcurrentStreams uint32) runtimegrpc.GRPCServerPolicy {
	return runtimegrpc.GRPCServerPolicy{
		MaxConcurrentStreams:  maxConcurrentStreams,
		MaxConnections:        64,
		KeepaliveTime:         time.Minute,
		KeepaliveTimeout:      10 * time.Second,
		MaxConnectionIdle:     5 * time.Minute,
		MaxConnectionAge:      30 * time.Minute,
		MaxConnectionAgeGrace: runtimegrpc.ConnectionAgeGraceUnlimited,
	}
}

// contentGRPCPolicy bounds the RuntimeContentService listener. Content calls
// are short except input and bundle streams, which the per-route slots bound.
func contentGRPCPolicy(maxConcurrentStreams uint32) runtimegrpc.GRPCServerPolicy {
	policy := runtimegrpc.DefaultPlatformGRPCPolicy()
	policy.MaxConnections = 64
	policy.MaxConcurrentStreams = maxConcurrentStreams
	return policy
}

const sandboxDependencyCacheSweepInterval = 5 * time.Minute

type sandboxDependencyCacheMaintenance struct {
	replay    executionReplayProgressPruner
	store     *storage.SandboxBundleStore
	evictor   storage.SandboxDependencyCacheEvictor
	owner     string
	now       func() time.Time
	mu        sync.Mutex
	nextSweep time.Time
}

func (p *sandboxDependencyCacheMaintenance) PruneExpiredReplayProgress(ctx context.Context) (int64, error) {
	count, replayErr := p.replay.PruneExpiredReplayProgress(ctx)
	now := p.now()
	p.mu.Lock()
	due := p.nextSweep.IsZero() || !now.Before(p.nextSweep)
	if due {
		p.nextSweep = now.Add(sandboxDependencyCacheSweepInterval)
	}
	p.mu.Unlock()
	if !due {
		return count, replayErr
	}
	cacheErr := p.store.SweepSandboxDependencyCache(ctx, p.evictor, p.owner, repos.DefaultSandboxDepCacheGCBatch)
	if cacheErr != nil && ctx.Err() == nil {
		// Retry on a later pass rather than holding the full interval if transient.
		p.mu.Lock()
		p.nextSweep = now.Add(executionReplayRetentionPollInterval)
		p.mu.Unlock()
	}
	return count, errors.Join(replayErr, cacheErr)
}

func attachSandboxDependencyCacheMaintenance(janitor *executionReplayRetentionJanitor, store *storage.SandboxBundleStore, evictor storage.SandboxDependencyCacheEvictor, owner string, now func() time.Time) error {
	if janitor == nil || janitor.pruner == nil || store == nil || evictor == nil || now == nil || owner == "" || len(owner) > 128 {
		return errors.New("sandbox dependency cache maintenance dependencies are incomplete")
	}
	janitor.pruner = &sandboxDependencyCacheMaintenance{
		replay:  janitor.pruner,
		store:   store,
		evictor: evictor,
		owner:   owner,
		now:     now,
	}
	return nil
}

// secretsHeaderByNumber reads a project's X-SECRET value for the token service,
// which still names the project by its number.
type secretsHeaderByNumber struct{ vault *secretsapi.Handler }

func (s secretsHeaderByNumber) ResolveProjectSecretsHeaderValue(ctx context.Context, projectID objectids.ProjectID) (string, error) {
	return s.vault.ResolveProjectSecretsHeaderValue(ctx, projectID)
}
