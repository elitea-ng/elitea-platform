//! Capability-disabled production dependency composition.
//!
//! This module constructs the exact private-plane transports and shared
//! `agentstate` pool used by the agent runtime. It does not start command intake
//! or register a capability: the caller must still supply an authoritative
//! frozen toolkit-security policy and own process-wide stop/drain ordering.

#![allow(dead_code)] // Activated only after the remaining production gates close.

use std::fmt;
use std::path::PathBuf;
use std::str::FromStr as _;
use std::sync::Arc;
use std::time::Duration;

use sqlx::PgPool;
use sqlx::postgres::PgConnectOptions;
use tonic::transport::{Channel, ClientTlsConfig, Endpoint};
use zeroize::Zeroizing;

use crate::config::{
    RuntimeConfigError, RuntimeDeployConfig, read_regular_file, validate_private_directory,
};
use crate::protocol::command::SignedCommandAuthenticator;
use crate::protocol::control::{AgentControlClient, AgentControlError, IndexRemovalControl};
use crate::security::{RuntimeTrustError, RuntimeTrustMaterial};
use crate::spool::SpoolMasterKey;
use crate::transport::command_bus::CommandBusLimits;
use crate::transport::input_content::InputContentConfig;
use crate::transport::nats_jetstream::{
    NatsCommandBus, NatsJetStreamConfig, NatsJetStreamError, NatsJetStreamErrorKind, NatsTlsPaths,
};
use crate::transport::runtime_context::{
    RuntimeContextClient, RuntimeContextConfig, RuntimeContextError,
};
use crate::transport::{
    ControlGrpcConfig, ControlGrpcError, InputContentClient, InputContentError, TonicControlRpc,
};
use crate::transport::{model_facade::ModelFacade, openai_compatible_facade::ModelGatewayConfig};
use crate::transport::{
    openai_compatible_facade::ModelFacadeError, platform_client::PlatformClient,
};

const MAX_AGENTSTATE_CONNECTION_BYTES: usize = 16 * 1024;
const MAX_RUNTIME_CONTEXT_BYTES: usize = 32 * 1024;
const MAX_APPLICATION_VERSION_BYTES: usize = 1024 * 1024;
// The attachment ENVELOPE, not the text: main serves at most 2 MiB of
// extracted text in an envelope of at most 6 MiB (see the transport's own
// constant, which this one restates so the two cannot drift).
const MAX_ATTACHMENT_OBJECT_BYTES: usize =
    crate::transport::runtime_context::MAX_ATTACHMENT_OBJECT_BYTES;
// The artifact ENVELOPE, likewise: main serves at most 200_000 CHARACTERS of
// file content and caps the envelope at 2 MiB, because a control-character-
// dense file escapes to six characters per byte inside a JSON string.
const MAX_ARTIFACT_OBJECT_BYTES: usize = 2 * 1024 * 1024;
const MAX_MODEL_REQUEST_BYTES: usize = 8 * 1024 * 1024;
const MAX_MODEL_SSE_EVENT_BYTES: usize = 256 * 1024;
const MAX_MODEL_STREAM_BYTES: usize = 8 * 1024 * 1024;
const MAX_MODEL_SSE_EVENTS: usize = 4_096;

/// Stable, redacted startup failure before capability registration.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum ProductionBootstrapError {
    InvalidConfiguration,
    ResourceExhausted,
    AuthenticationFailed,
    ConsumerMissing,
    DependencyUnavailable,
}

impl ProductionBootstrapError {
    #[must_use]
    pub(crate) const fn code(self) -> &'static str {
        match self {
            Self::InvalidConfiguration => "worker_bootstrap.invalid_configuration",
            Self::ResourceExhausted => "worker_bootstrap.resource_exhausted",
            Self::AuthenticationFailed => "worker_bootstrap.authentication_failed",
            Self::ConsumerMissing => "worker_bootstrap.consumer_missing",
            Self::DependencyUnavailable => "worker_bootstrap.dependency_unavailable",
        }
    }

    #[must_use]
    pub(crate) const fn retryable(self) -> bool {
        matches!(self, Self::DependencyUnavailable)
    }
}

impl fmt::Display for ProductionBootstrapError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self {
            Self::InvalidConfiguration => "the worker deployment configuration is invalid",
            Self::ResourceExhausted => "the worker deployment exceeds an approved limit",
            Self::AuthenticationFailed => "the worker dependency rejected its identity",
            Self::ConsumerMissing => {
                "the NATS command stream or durable requires the nats-bootstrap job"
            }
            Self::DependencyUnavailable => "a worker dependency is unavailable",
        })
    }
}

impl std::error::Error for ProductionBootstrapError {}

/// One connected dependency generation. No field contains a raw claim, fence
/// or execution actor credential.
pub(crate) struct ProductionTransportBundle {
    pub(crate) deployment: Arc<RuntimeDeployConfig>,
    pub(crate) command_authenticator: Arc<dyn SignedCommandAuthenticator>,
    pub(crate) spool_root: PathBuf,
    pub(crate) spool_master_key: SpoolMasterKey,
    pub(crate) command_bus: Arc<NatsCommandBus>,
    pub(crate) control: Arc<AgentControlClient<TonicControlRpc>>,
    pub(crate) output: Channel,
    /// The security signals' own connection to the output listener, so a
    /// signal never takes one of the streams a run's output needs.
    pub(crate) signals: Channel,
    pub(crate) input: Arc<InputContentClient>,
    pub(crate) platform: Arc<PlatformClient>,
    pub(crate) model_facade: Arc<ModelFacade>,
    pub(crate) agentstate: PgPool,
    pub(crate) sandbox: Option<Arc<crate::agents::graph::CodeRuntimeFactory>>,
    /// The index.ingest.v1 runtime, when the deployment names a
    /// `vector_target` (ADR-0030 I1).
    pub(crate) index_runtime: Option<Arc<crate::indexing::IndexIngestRuntime>>,
    /// The document extraction sidecar's client, when the deployment names
    /// its socket: shared by the index runs and by the toolkit tools that
    /// read a document as text (`SharePoint` `read_document`), so both queue
    /// behind one permit pool.
    pub(crate) extractor: Option<Arc<crate::transport::extractor_client::ExtractorClient>>,
    /// The cloud executor's workspace runs (ADR-0034), when the deployment
    /// names the supervisor's `workspace` profile.
    pub(crate) workspace_runs: Option<Arc<crate::workspace_run::turn::WorkspaceRunFactory>>,
    /// The cloud browser's sessions (ADR-0049), when the deployment names
    /// the supervisor's `browser` profile.
    pub(crate) browser_sessions: Option<Arc<crate::browser_run::BrowserSessions>>,
    /// The mTLS channel to elitea-main's platform listener
    /// (`platform_origin`) the model calls ride: the Office host's artifact
    /// store and the internal MCP tool categories are served there too
    /// (#1359 U5).
    pub(crate) platform_channel: tonic::transport::Channel,
}

impl ProductionTransportBundle {
    /// Load trust, validate local state ownership and connect every required
    /// private-plane dependency without starting command intake.
    #[expect(
        clippy::too_many_lines,
        reason = "Keep ordered trust loading and transport composition together"
    )]
    pub(crate) async fn connect(
        deployment: Arc<RuntimeDeployConfig>,
    ) -> Result<Self, ProductionBootstrapError> {
        let compiled_profile = crate::sandbox::compiled_profile_config::load_worker_profile(
            &deployment.sandbox_runtimes,
        )
        .map_err(|error| {
            tracing::error!(event = "compiled_snapshot_profile_invalid", reason = %error);
            ProductionBootstrapError::InvalidConfiguration
        })?;
        let platform_compiled_profiles = deployment.sandbox_runtimes.iter().map(|runtime| {
            let Some(platform) = &runtime.platform_client else { return Ok(None); };
            platform.compiled_snapshot.as_ref().map(|settings| settings.load(
                &platform.image_digest,
                &platform.policy_revision,
                runtime.preparation.as_ref().and_then(|p| p.native_platform.as_ref()),
            )).transpose()
        }).collect::<Result<Vec<_>, crate::sandbox::compiled_profile_config::CompiledProfileError>>()
            .map_err(|error| {
                tracing::error!(event = "code_platform_compiled_profile_invalid", reason = %error);
                ProductionBootstrapError::InvalidConfiguration
            })?;
        // Issue 2989: read before any connection, so a bad value refuses
        // startup.
        let worker_egress_proxy = crate::protocol::egress_proxy::parse_worker_egress_proxy(
            std::env::var(crate::protocol::egress_proxy::WORKER_EGRESS_PROXY_ENVIRONMENT)
                .ok()
                .as_deref(),
        )
        .map_err(|error| map_config_error(&error))?;
        let trust = RuntimeTrustMaterial::load(&deployment).map_err(map_trust_error)?;
        let spool_root = validate_private_directory(&deployment.spool_root, "output spool root")
            .map_err(|error| map_config_error(&error))?;
        let agentstate_options = load_agentstate_options(&deployment)?;
        let profiles = ProductionProfiles::from_deployment(&deployment);
        let command_bus = NatsCommandBus::connect(nats_transport_config(&deployment)?);

        let control = connect_private_grpc(
            &deployment.control_target,
            profiles.grpc_connect_timeout,
            trust.private_ca(),
            trust.client_identity(),
        );
        let output = connect_private_grpc(
            &deployment.output_target,
            profiles.grpc_connect_timeout,
            trust.private_ca(),
            trust.client_identity(),
        );
        let input = InputContentClient::connect(
            profiles.input,
            trust.private_ca(),
            trust.client_identity(),
        );
        // The runtime context keeps its own connection to the content
        // listener: a call that waits for a free stream of a shared connection
        // waits inside content_timeout_millis, so sharing one connection with
        // the input client could time out under load (ADR-0074 S1a).
        let runtime_context = RuntimeContextClient::connect(
            profiles.runtime_context,
            trust.private_ca(),
            trust.client_identity(),
        );
        // The security signals take their own connection to the output
        // listener, so they never compete with a run for one of its streams
        // (ADR-0074 S1a).
        let signals = connect_private_grpc(
            &deployment.output_target,
            profiles.grpc_connect_timeout,
            trust.private_ca(),
            trust.client_identity(),
        );
        let model_facade =
            ModelFacade::connect(profiles.model, trust.private_ca(), trust.client_identity());
        let agentstate = connect_agentstate(
            agentstate_options,
            deployment.limits.agentstate_max_connections(),
            Duration::from_millis(deployment.limits.agentstate_acquire_timeout_millis),
            profiles.grpc_connect_timeout,
        );
        let (
            control,
            output,
            signals,
            input,
            runtime_context,
            model_facade,
            agentstate,
            command_bus,
        ) = tokio::try_join!(
            control,
            output,
            signals,
            async { input.await.map_err(|error| map_input_error(&error)) },
            async {
                runtime_context
                    .await
                    .map_err(|error| map_runtime_context_error(&error))
            },
            async { model_facade.await.map_err(map_model_error) },
            agentstate,
            async { command_bus.await.map_err(|error| map_nats_error(&error)) },
        )?;

        // ADR-0058 E8.23: the pool's connection gauges on the metrics
        // listener.
        crate::metrics::global().attach_agentstate_pool(&agentstate);
        // ADR-0074 S2b: a database whose agentstate history stops before 0022
        // (a main service of an earlier release) is written the way it always
        // was.
        crate::state::probe_counter_columns(&agentstate).await;
        let workspace_store_channel = control.clone();
        let control = AgentControlClient::from_channel(control, profiles.control)
            .map_err(|error| map_agent_control_error(&error))?
            .with_governed_security_context(deployment.governed_security_context)
            .with_worker_egress_proxy(worker_egress_proxy);
        let control = Arc::new(control);
        let input = Arc::new(input);
        let runtime_context = Arc::new(runtime_context);
        if compiled_profile.is_some() {
            sqlx::query(
                "SELECT compiled_descriptor_json FROM elitea_runtime.sandbox_dispatches LIMIT 0",
            )
            .execute(&agentstate)
            .await
            .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?;
        }
        let mut sandbox_profiles = Vec::with_capacity(deployment.sandbox_runtimes.len());
        let mut platform_profiles = Vec::new();
        for (profile, compiled) in deployment
            .sandbox_runtimes
            .iter()
            .zip(platform_compiled_profiles)
        {
            let channel = connect_private_grpc(
                &profile.target,
                profiles.grpc_connect_timeout,
                trust.private_ca(),
                trust.client_identity(),
            )
            .await?;
            let client = crate::sandbox::client::SandboxClient::from_channel(
                channel,
                profile.audience.clone(),
                Duration::from_secs(u64::from(profile.timeout_seconds) + 60),
            )
            .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?;
            let preparation_client = if let Some(preparation) = &profile.preparation {
                let channel = connect_private_grpc(
                    &preparation.target,
                    profiles.grpc_connect_timeout,
                    trust.private_ca(),
                    trust.client_identity(),
                )
                .await?;
                Some(
                    crate::sandbox::client::SandboxClient::from_channel(
                        channel,
                        preparation.audience.clone(),
                        Duration::from_secs(u64::from(preparation.timeout_seconds) + 60),
                    )
                    .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?,
                )
            } else {
                None
            };
            if let Some(platform) = &profile.platform_client {
                let execution = platform.execution_config(profile);
                let channel = connect_private_grpc(
                    &execution.target,
                    profiles.grpc_connect_timeout,
                    trust.private_ca(),
                    trust.client_identity(),
                )
                .await?;
                let platform_client = crate::sandbox::client::SandboxClient::from_channel(
                    channel,
                    execution.audience.clone(),
                    Duration::from_secs(u64::from(execution.timeout_seconds) + 60),
                )
                .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?;
                let policy = platform
                    .policy()
                    .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?;
                platform_profiles.push((
                    execution,
                    platform_client,
                    preparation_client.clone(),
                    policy,
                    compiled,
                ));
            }
            sandbox_profiles.push((profile.clone(), client, preparation_client));
        }
        let sandbox = if sandbox_profiles.is_empty() {
            None
        } else {
            let mut factory = crate::agents::graph::CodeRuntimeFactory::new(
                control.clone(),
                sandbox_profiles,
                agentstate.clone(),
            )
            .with_code_intents(input.clone())
            .with_debug_artifacts(runtime_context.clone());
            for (config, client, preparation, policy, compiled) in platform_profiles {
                factory = factory
                    .with_platform_client(config, client, preparation, policy, compiled)
                    .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?;
            }
            factory.log_code_slots();
            Some(Arc::new(if let Some(profile) = compiled_profile {
                factory.with_compiled_snapshots(profile)
            } else {
                factory
            }))
        };
        let workspace_runs = match &deployment.workspace_runs {
            None => None,
            Some(runs) => {
                let channel = connect_private_grpc(
                    &runs.target,
                    profiles.grpc_connect_timeout,
                    trust.private_ca(),
                    trust.client_identity(),
                )
                .await?;
                Some(Arc::new(workspace_run_factory(
                    runs,
                    workspace_store_channel,
                    channel,
                    Arc::clone(&control),
                )?))
            }
        };
        // ADR-0049: the cloud browser's sessions on the supervisor's
        // `browser` profile. The dial is the same mTLS identity.
        let browser_sessions = match &deployment.browser_sessions {
            None => None,
            Some(sessions) => {
                let channel = connect_private_grpc(
                    &sessions.target,
                    profiles.grpc_connect_timeout,
                    trust.private_ca(),
                    trust.client_identity(),
                )
                .await?;
                Some(Arc::new(crate::browser_run::BrowserSessions::new(
                    channel,
                    Arc::clone(&control),
                    sessions,
                )))
            }
        };
        let platform = Arc::new(PlatformClient::new(runtime_context));
        let platform_channel = model_facade
            .platform_channel()
            .ok_or(ProductionBootstrapError::InvalidConfiguration)?;
        let model_facade = Arc::new(model_facade);
        // PDF and Office documents go to the extraction sidecar when the
        // deployment names its socket; the dial is lazy, so a sidecar that is
        // still starting costs nothing here. A client that cannot be built does
        // not stop the worker: it runs without document reading.
        let extractor = connect_extractor(
            deployment.extractor_socket.as_deref(),
            crate::transport::extractor_client::ExtractorClient::connect_lazy,
        );
        let index_runtime = match deployment.vector_target.as_deref() {
            Some(target) => {
                // Index runs read PDF and Office files through the sidecar a
                // deployment names; a named sidecar that cannot be used is a
                // configuration error for them (and only them).
                if deployment.extractor_socket.is_some() && extractor.is_none() {
                    return Err(ProductionBootstrapError::InvalidConfiguration);
                }
                let mut runtime = crate::indexing::IndexIngestRuntime::new(
                    target,
                    trust.ca_pem(),
                    trust.identity_pem(),
                    model_facade.embeddings(),
                    platform_channel.clone(),
                    elitea_connectors::egress::HostAllowlist::parse(
                        deployment.index_egress_allowlist.as_deref(),
                    ),
                    crate::indexing::IndexRunLimits {
                        max_model_calls: deployment
                            .index_model_call_cap
                            .unwrap_or(crate::indexing::DEFAULT_MAX_MODEL_CALLS),
                        ..crate::indexing::IndexRunLimits::default()
                    },
                )
                .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?
                // The `remove_index` tool asks Main over the same control
                // plane the claim came from (ADR-0030 I1).
                .with_removal_control(Arc::clone(&control) as Arc<dyn IndexRemovalControl>)
                // The proposal chunker's chat model (ADR-0030 I4), bound per
                // call over the same gateway channel.
                .with_chat_models(Arc::clone(&model_facade)
                    as Arc<dyn crate::indexing::model_steps::ChatModelBinder>);
                if let Some(extractor) = extractor.as_ref() {
                    runtime = runtime.with_extractor(Arc::clone(extractor));
                }
                // The `memory` toolkit's embedding model (unit M9).
                if let Some(model) = deployment.memory_embedding_model.as_deref() {
                    runtime = runtime.with_memory_embedding_model(model);
                }
                Some(Arc::new(runtime))
            }
            None => None,
        };
        Ok(Self {
            platform_channel,
            command_authenticator: trust.command_authenticator(),
            spool_master_key: trust.spool_master_key(),
            deployment,
            spool_root,
            command_bus: Arc::new(command_bus),
            control,
            sandbox,
            output,
            signals,
            input,
            platform,
            model_facade,
            agentstate,
            index_runtime,
            extractor,
            workspace_runs,
            browser_sessions,
        })
    }
}

/// The cloud executor's factory (ADR-0034 decision 9): the store over Main's
/// control channel, the gix codec, the supervisor launcher, and grants bound
/// to each claim through the same control client.
fn workspace_run_factory(
    runs: &crate::config::WorkspaceRunsConfig,
    store_channel: tonic::transport::Channel,
    supervisor_channel: tonic::transport::Channel,
    control: Arc<AgentControlClient<TonicControlRpc>>,
) -> Result<crate::workspace_run::turn::WorkspaceRunFactory, ProductionBootstrapError> {
    use crate::workspace_run::{
        gix_codec::StoreCodec,
        sandbox::WorkspaceRunDefaults,
        store::GrpcWorkspaceStore,
        supervisor::{ClaimWorkspaceGrants, SupervisorWorkspaceLauncher},
        turn::WorkspaceRunFactory,
    };
    std::fs::create_dir_all(&runs.scratch_root)
        .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?;
    let turn_wall = Duration::from_secs(runs.turn_wall_seconds);
    let audience = runs.audience.clone();
    Ok(WorkspaceRunFactory::new(
        Arc::new(GrpcWorkspaceStore::new(store_channel, turn_wall)),
        Arc::new(StoreCodec),
        Arc::new(SupervisorWorkspaceLauncher::new(supervisor_channel)),
        WorkspaceRunDefaults {
            cpu_millis: runs.cpu_millis,
            memory_bytes: runs.memory_bytes,
            max_disk_bytes: runs.max_disk_bytes,
            turn_wall,
        },
        runs.scratch_root.clone(),
    )
    .with_grant_binder(Arc::new(move |authority| {
        Arc::new(ClaimWorkspaceGrants {
            control: Arc::clone(&control),
            authority,
            audience: audience.clone(),
        }) as Arc<dyn crate::workspace_run::sandbox::WorkspaceRunGrants>
    })))
}

/// The extraction sidecar's client for the socket a deployment names, if any.
/// A socket that yields no client (the connector failed) is logged and
/// answered `None`: the worker still starts, and the tools that read a
/// document say they have no document reader. The connector is a parameter so
/// that failure is testable.
pub(crate) fn connect_extractor<E>(
    socket: Option<&std::path::Path>,
    connect: impl FnOnce(
        &std::path::Path,
    ) -> Result<crate::transport::extractor_client::ExtractorClient, E>,
) -> Option<Arc<crate::transport::extractor_client::ExtractorClient>> {
    let socket = socket?;
    if let Ok(extractor) = connect(socket) {
        tracing::info!(
            event = "index_extractor_configured",
            socket = %extractor.socket().display()
        );
        Some(Arc::new(extractor))
    } else {
        tracing::warn!(
            event = "extractor_client_unavailable",
            "the document extraction client could not be built; documents are not read"
        );
        None
    }
}

struct ProductionProfiles {
    grpc_connect_timeout: Duration,
    control: ControlGrpcConfig,
    input: InputContentConfig,
    runtime_context: RuntimeContextConfig,
    model: ModelGatewayConfig,
}

impl ProductionProfiles {
    fn from_deployment(deployment: &RuntimeDeployConfig) -> Self {
        let limits = deployment.limits;
        let grpc_connect_timeout = Duration::from_millis(limits.grpc_deadline_millis);
        Self {
            grpc_connect_timeout,
            control: ControlGrpcConfig {
                deadline: grpc_connect_timeout,
                workload_session_id: deployment.workload_session_id.clone(),
                producer_id: deployment.producer_id.clone(),
            },
            input: InputContentConfig {
                origin: deployment.content_origin.clone(),
                deadline: Duration::from_millis(limits.content_timeout_millis),
                max_materialized_bytes: limits.content_max_body_bytes(),
            },
            runtime_context: RuntimeContextConfig {
                origin: deployment.content_origin.clone(),
                deadline: Duration::from_millis(limits.content_timeout_millis),
                max_response_bytes: MAX_RUNTIME_CONTEXT_BYTES,
                max_application_response_bytes: MAX_APPLICATION_VERSION_BYTES,
                max_attachment_response_bytes: MAX_ATTACHMENT_OBJECT_BYTES,
                max_artifact_response_bytes: MAX_ARTIFACT_OBJECT_BYTES,
            },
            model: ModelGatewayConfig {
                origin: deployment.platform_origin.clone(),
                connect_timeout: grpc_connect_timeout,
                response_header_timeout: Duration::from_millis(
                    limits.model_response_header_timeout_millis,
                ),
                stream_idle_timeout: Duration::from_millis(limits.model_stream_idle_timeout_millis),
                max_request_bytes: MAX_MODEL_REQUEST_BYTES,
                max_sse_event_bytes: MAX_MODEL_SSE_EVENT_BYTES,
                max_stream_bytes: MAX_MODEL_STREAM_BYTES,
                max_sse_events: MAX_MODEL_SSE_EVENTS,
            },
        }
    }
}

async fn connect_private_grpc(
    target: &str,
    deadline: Duration,
    private_ca: tonic::transport::Certificate,
    client_identity: tonic::transport::Identity,
) -> Result<Channel, ProductionBootstrapError> {
    let endpoint = crate::transport::keepalive::with_keepalive(
        Endpoint::from_shared(format!("https://{target}"))
            .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?,
    )
    .tls_config(
        ClientTlsConfig::new()
            .ca_certificate(private_ca)
            .identity(client_identity),
    )
    .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?
    .connect_timeout(deadline)
    .tcp_nodelay(true);
    tokio::time::timeout(deadline, endpoint.connect())
        .await
        .map_err(|_| ProductionBootstrapError::DependencyUnavailable)?
        .map_err(|_| ProductionBootstrapError::DependencyUnavailable)
}

fn load_agentstate_options(
    deployment: &RuntimeDeployConfig,
) -> Result<PgConnectOptions, ProductionBootstrapError> {
    let path = deployment
        .agent_checkpoint_connection_path
        .as_ref()
        .ok_or(ProductionBootstrapError::InvalidConfiguration)?;
    let mut raw = Zeroizing::new(
        read_regular_file(
            path,
            MAX_AGENTSTATE_CONNECTION_BYTES,
            true,
            "agentstate connection",
        )
        .map_err(|error| map_config_error(&error))?,
    );
    if raw.ends_with(b"\n") {
        raw.pop();
        if raw.ends_with(b"\r") {
            raw.pop();
        }
    }
    if raw.is_empty() || raw.iter().any(|byte| matches!(byte, b'\r' | b'\n' | b'\0')) {
        return Err(ProductionBootstrapError::InvalidConfiguration);
    }
    let connection = Zeroizing::new(
        String::from_utf8(raw.to_vec())
            .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?,
    );
    PgConnectOptions::from_str(connection.as_str())
        .map(sqlx::ConnectOptions::disable_statement_logging)
        .map_err(|_| ProductionBootstrapError::InvalidConfiguration)
}

/// Open the `agentstate` pool. Its size does not follow the delivery cap:
/// each checkpoint, session or sandbox ledger statement holds a connection
/// only for one short transaction. `acquire_timeout` is how long a statement
/// waits for a free connection when the pool is smaller than the number of
/// runs that write at the same time.
async fn connect_agentstate(
    options: PgConnectOptions,
    max_connections: usize,
    acquire_timeout: Duration,
    connect_deadline: Duration,
) -> Result<PgPool, ProductionBootstrapError> {
    let max_connections = u32::try_from(max_connections)
        .map_err(|_| ProductionBootstrapError::InvalidConfiguration)?;
    // The first connection at boot keeps the short connect deadline, as the
    // other dependencies do: `connect_with` would otherwise wait up to the
    // (longer) acquire timeout before an unreachable database is reported.
    tokio::time::timeout(
        connect_deadline,
        crate::state::pool::pool_options(max_connections, acquire_timeout)
            .connect_with(crate::state::pool::connect_options(options)),
    )
    .await
    .map_err(|_| ProductionBootstrapError::DependencyUnavailable)?
    .map_err(|_| ProductionBootstrapError::DependencyUnavailable)
}

const fn map_config_error(error: &RuntimeConfigError) -> ProductionBootstrapError {
    match error {
        RuntimeConfigError::InvalidConfiguration(_) => {
            ProductionBootstrapError::InvalidConfiguration
        }
        RuntimeConfigError::ResourceExhausted(_) => ProductionBootstrapError::ResourceExhausted,
        RuntimeConfigError::Unavailable { .. } => ProductionBootstrapError::DependencyUnavailable,
    }
}

fn map_trust_error(error: RuntimeTrustError) -> ProductionBootstrapError {
    match error {
        RuntimeTrustError::Material(error) => map_config_error(&error),
        RuntimeTrustError::InvalidTlsIdentity
        | RuntimeTrustError::InvalidSpoolKey
        | RuntimeTrustError::InvalidSigningKeyring => {
            ProductionBootstrapError::InvalidConfiguration
        }
    }
}

/// Project the deployment onto the restricted command-bus consumer profile.
pub(crate) fn nats_transport_config(
    deployment: &RuntimeDeployConfig,
) -> Result<NatsJetStreamConfig, ProductionBootstrapError> {
    let limits = deployment.limits;
    let tls = match (
        &deployment.nats_ca_path,
        &deployment.nats_certificate_path,
        &deployment.nats_private_key_path,
    ) {
        (Some(ca_path), Some(certificate_path), Some(private_key_path)) => Some(NatsTlsPaths {
            ca_path: ca_path.clone(),
            certificate_path: certificate_path.clone(),
            private_key_path: private_key_path.clone(),
        }),
        (None, None, None) => None,
        _ => return Err(ProductionBootstrapError::InvalidConfiguration),
    };
    let operation_timeout = Duration::from_millis(limits.grpc_deadline_millis);
    Ok(NatsJetStreamConfig {
        url: deployment.nats_url.clone(),
        tls,
        stream: deployment.nats_stream.clone(),
        consumer: deployment.nats_consumer.clone(),
        governed: deployment.governed_security_context,
        client_name: deployment.consumer_id.clone(),
        limits: CommandBusLimits {
            max_message_bytes: limits.max_transport_message_bytes(),
            max_payload_bytes: limits.max_transport_payload_bytes(),
        },
        fetch_batch: limits.nats_fetch_batch,
        fetch_expires: Duration::from_millis(limits.nats_fetch_expires_millis),
        connection_timeout: operation_timeout,
        request_timeout: operation_timeout,
    })
}

const fn map_nats_error(error: &NatsJetStreamError) -> ProductionBootstrapError {
    match error.kind() {
        NatsJetStreamErrorKind::Authentication => ProductionBootstrapError::AuthenticationFailed,
        NatsJetStreamErrorKind::ConsumerMissing => ProductionBootstrapError::ConsumerMissing,
        NatsJetStreamErrorKind::DependencyUnavailable | NatsJetStreamErrorKind::Timeout => {
            ProductionBootstrapError::DependencyUnavailable
        }
        NatsJetStreamErrorKind::ResourceExhausted => ProductionBootstrapError::ResourceExhausted,
        NatsJetStreamErrorKind::Configuration
        | NatsJetStreamErrorKind::Protocol
        | NatsJetStreamErrorKind::Closed => ProductionBootstrapError::InvalidConfiguration,
    }
}

fn map_control_error(error: ControlGrpcError) -> ProductionBootstrapError {
    match error {
        ControlGrpcError::InvalidConfiguration(_) | ControlGrpcError::UnknownFieldRejected(_) => {
            ProductionBootstrapError::InvalidConfiguration
        }
        ControlGrpcError::ResourceExhausted(_) => ProductionBootstrapError::ResourceExhausted,
        ControlGrpcError::Unavailable(_) => ProductionBootstrapError::DependencyUnavailable,
    }
}

fn map_agent_control_error(error: &AgentControlError) -> ProductionBootstrapError {
    match error {
        AgentControlError::Transport(error) => map_control_error(*error),
        AgentControlError::Semantic(_) if error.retryable() => {
            ProductionBootstrapError::DependencyUnavailable
        }
        AgentControlError::Semantic(_) => ProductionBootstrapError::InvalidConfiguration,
    }
}

const fn map_input_error(error: &InputContentError) -> ProductionBootstrapError {
    match error {
        InputContentError::InvalidConfiguration(_) | InputContentError::InvalidInput(_) => {
            ProductionBootstrapError::InvalidConfiguration
        }
        InputContentError::ResourceExhausted(_) => ProductionBootstrapError::ResourceExhausted,
        InputContentError::AuthorizationFailed(_) => ProductionBootstrapError::AuthenticationFailed,
        InputContentError::DependencyUnavailable(_)
        | InputContentError::Transport(_)
        | InputContentError::Timeout(_) => ProductionBootstrapError::DependencyUnavailable,
    }
}

fn map_runtime_context_error(error: &RuntimeContextError) -> ProductionBootstrapError {
    match error {
        // NotFound and Rejected share this arm rather than carrying one of
        // their own, and the sharing is the point: a resource the claim was
        // allowed to read but that no longer exists is a stale REFERENCE, and
        // a refused builder document is bad BYTES — different causes, same
        // terminal verdict. Neither may re-enter the retrying bucket, because
        // the identical request retried is the identical failure. (Two arms
        // with identical bodies is also a clippy error, so the grouping is
        // enforced as well as intended.)
        RuntimeContextError::InvalidConfiguration(_)
        | RuntimeContextError::InvalidResponse(_)
        | RuntimeContextError::NotFound(_)
        | RuntimeContextError::Rejected(_) => ProductionBootstrapError::InvalidConfiguration,
        RuntimeContextError::ResourceExhausted(_) => ProductionBootstrapError::ResourceExhausted,
        RuntimeContextError::AuthorizationFailed(_) => {
            ProductionBootstrapError::AuthenticationFailed
        }
        RuntimeContextError::DependencyUnavailable(_)
        | RuntimeContextError::Transport(_)
        | RuntimeContextError::Timeout(_) => ProductionBootstrapError::DependencyUnavailable,
    }
}

fn map_model_error(error: ModelFacadeError) -> ProductionBootstrapError {
    match error {
        ModelFacadeError::InvalidConfiguration
        | ModelFacadeError::InvalidInvocation
        | ModelFacadeError::InvalidClaimContext => ProductionBootstrapError::InvalidConfiguration,
        ModelFacadeError::ResourceExhausted => ProductionBootstrapError::ResourceExhausted,
        ModelFacadeError::DependencyUnavailable => ProductionBootstrapError::DependencyUnavailable,
    }
}

#[cfg(test)]
mod tests {
    use std::path::PathBuf;
    use std::time::Duration;

    use super::{
        ProductionBootstrapError, map_config_error, map_nats_error, nats_transport_config,
    };
    use crate::config::{RuntimeConfigError, RuntimeDeployConfig, RuntimeLimits};
    use crate::transport::nats_jetstream::NatsJetStreamError;

    fn deployment() -> RuntimeDeployConfig {
        RuntimeDeployConfig {
            schema_version: "elitea.runtime-deploy.v1".to_owned(),
            limits_revision: crate::protocol::command::LIMITS_REVISION.to_owned(),
            workload_session_id: "session-1".to_owned(),
            producer_id: "worker-1".to_owned(),
            consumer_id: "worker-1-consumer".to_owned(),
            nats_url: "tls://nats.internal:4222".to_owned(),
            nats_ca_path: Some(PathBuf::from("/runtime/nats/ca.crt")),
            nats_certificate_path: Some(PathBuf::from("/runtime/nats/tls.crt")),
            nats_private_key_path: Some(PathBuf::from("/runtime/nats/tls.key")),
            nats_stream: "ELITEA_RT_V1_AGENT".to_owned(),
            nats_consumer: "elitea-agent-worker-v1".to_owned(),
            control_target: "control.internal:9443".to_owned(),
            output_target: "output.internal:9444".to_owned(),
            content_origin: "https://content.internal:9445".to_owned(),
            platform_origin: "https://platform.internal:9446".to_owned(),
            ca_path: PathBuf::from("/runtime/ca.pem"),
            certificate_path: PathBuf::from("/runtime/worker.pem"),
            private_key_path: PathBuf::from("/runtime/worker-key.pem"),
            ed25519_keyring_path: PathBuf::from("/runtime/keyring.json"),
            spool_root: PathBuf::from("/runtime/spool"),
            spool_key_path: PathBuf::from("/runtime/spool.key"),
            sandbox_runtimes: Vec::new(),
            workspace_runs: None,
            browser_sessions: None,
            public_base_url: None,
            web_egress_allowlist: None,
            vector_target: None,
            index_egress_allowlist: None,
            extractor_socket: None,
            index_model_call_cap: None,
            memory_embedding_model: None,
            toolkit_model_call_cap: None,
            image_generation_model: None,
            tool_surface: None,
            agent_model_checkpoint_recovery: false,
            agent_node_recovery: false,
            governed_security_context: false,
            db_egress_allowlist: elitea_agent_runtime::toolkits::DbEgressAllowlist::default(),
            agent_checkpoint_connection_path: Some(PathBuf::from("/runtime/agentstate")),
            limits: RuntimeLimits {
                nats_fetch_batch: 8,
                nats_fetch_expires_millis: 1_000,
                nats_in_progress_interval_millis: 5_000,
                nats_retry_delay_millis: 60_000,
                dependency_retry_millis: 250,
                delivery_max_concurrency: 128,
                delivery_queue_capacity: 128,
                agentstate_max_connections: None,
                agentstate_acquire_timeout_millis: 30_000,
                sync_max_workers: 8,
                sync_max_in_flight: 16,
                admission_timeout_millis: 1_000,
                grpc_deadline_millis: 5_000,
                content_timeout_millis: 15_000,
                model_response_header_timeout_millis: 120_000,
                model_stream_idle_timeout_millis: 120_000,
                http_max_connections: 32,
                http_max_keepalive_connections: 16,
                output_max_queued_frames: 4,
                output_max_queued_bytes: 256 * 1_024,
                output_max_sessions: 2,
                output_max_streams: 128,
                output_ack_timeout_millis: 15_000,
                output_stream_deadline_millis: 300_000,
                output_delta_flush_millis: 100,
                output_delta_flush_bytes: 4096,
                lease_poll_interval_millis: 10_000,
                shutdown_timeout_millis: 30_000,
            },
        }
    }

    #[test]
    fn deployment_projects_the_exact_restricted_nats_profile() {
        let config = nats_transport_config(&deployment()).expect("valid deployment profile");
        assert_eq!(config.url, "tls://nats.internal:4222");
        assert_eq!(config.stream, "ELITEA_RT_V1_AGENT");
        assert_eq!(config.consumer, "elitea-agent-worker-v1");
        // Off by default: the governed durable is never touched.
        assert!(!config.governed);
        let mut governed = deployment();
        governed.governed_security_context = true;
        let governed = nats_transport_config(&governed).expect("governed profile");
        assert!(governed.governed);
        assert_eq!(governed.consumer, "elitea-agent-worker-v1");
        assert_eq!(config.client_name, "worker-1-consumer");
        assert_eq!(config.fetch_batch, 8);
        assert_eq!(config.fetch_expires, Duration::from_secs(1));
        assert_eq!(config.limits.max_message_bytes, 64 * 1_024);
        assert_eq!(config.limits.max_payload_bytes, 48 * 1_024);
        assert_eq!(config.connection_timeout, Duration::from_secs(5));
        assert_eq!(config.request_timeout, Duration::from_secs(5));
        let tls = config.tls.expect("mTLS material");
        assert_eq!(tls.private_key_path, PathBuf::from("/runtime/nats/tls.key"));

        let mut partial = deployment();
        partial.nats_ca_path = None;
        assert_eq!(
            nats_transport_config(&partial).err(),
            Some(ProductionBootstrapError::InvalidConfiguration)
        );
        let mut plain = deployment();
        plain.nats_url = "nats://nats:4222".to_owned();
        plain.nats_ca_path = None;
        plain.nats_certificate_path = None;
        plain.nats_private_key_path = None;
        assert!(
            nats_transport_config(&plain)
                .expect("compose profile")
                .tls
                .is_none()
        );
    }

    #[test]
    fn startup_errors_are_low_cardinality_and_retry_only_dependency_availability() {
        let cases = [
            ProductionBootstrapError::InvalidConfiguration,
            ProductionBootstrapError::ResourceExhausted,
            ProductionBootstrapError::AuthenticationFailed,
            ProductionBootstrapError::ConsumerMissing,
            ProductionBootstrapError::DependencyUnavailable,
        ];
        for error in cases {
            assert!(!error.code().contains(' '));
            assert_eq!(
                error.retryable(),
                error == ProductionBootstrapError::DependencyUnavailable
            );
        }
    }

    #[test]
    fn local_and_nats_failures_preserve_only_safe_startup_categories() {
        assert_eq!(
            map_config_error(&RuntimeConfigError::ResourceExhausted("secret path")),
            ProductionBootstrapError::ResourceExhausted
        );
        assert_eq!(
            map_nats_error(&NatsJetStreamError::authentication("provider text")),
            ProductionBootstrapError::AuthenticationFailed
        );
        assert_eq!(
            map_nats_error(&NatsJetStreamError::consumer_missing("provider text")),
            ProductionBootstrapError::ConsumerMissing
        );
        assert_eq!(
            map_nats_error(&NatsJetStreamError::unavailable("provider text")),
            ProductionBootstrapError::DependencyUnavailable
        );
    }

    #[tokio::test]
    async fn a_sidecar_client_that_cannot_be_built_does_not_stop_the_worker() {
        use super::connect_extractor;
        use crate::transport::extractor_client::ExtractorClient;
        let socket = PathBuf::from("/run/doc-extractor.sock");
        // No socket named: no client, nothing logged as a failure.
        assert!(
            connect_extractor(None, |_| Err::<ExtractorClient, ()>(())).is_none(),
            "no sidecar named"
        );
        // A socket whose client cannot be built: the worker runs without one.
        assert!(
            connect_extractor(Some(&socket), |_| Err::<ExtractorClient, ()>(())).is_none(),
            "a failed client is not fatal"
        );
        // A client that builds is used.
        let extractor = connect_extractor(Some(&socket), ExtractorClient::connect_lazy)
            .expect("a lazy client builds without the sidecar running");
        assert_eq!(extractor.socket(), socket.as_path());
    }
}
