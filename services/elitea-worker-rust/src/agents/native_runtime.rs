//! One native ADK assembly entry point for direct agents and stored pipelines.
//!
//! Selection uses only the already frozen request shape. It happens before an
//! assembler can redeem runtime context, session, model, tool or checkpoint
//! authority, and it never falls back from one runtime to the other.

#![allow(dead_code)] // Production capability routing remains intentionally disabled.

use std::sync::Arc;

use async_trait::async_trait;
use serde_json::Value;
use sqlx::PgPool;

use super::events::CompletedAgentBrowserOutput;
use super::ordinary::OrdinaryNativeAgentAssembler;
use super::pipeline::PipelineNativeAgentAssembler;
use super::request::{AgentExecutionKind, AgentExecutionRequest};
use super::runtime::{
    AssembledNativeAgentInvocation, AuthorizedNativeAssembly, NativeAgentAssembler,
    NativeAgentAssemblyError, NativeAgentAssemblyErrorCode, NativeAgentCompletionSelector,
};
use crate::state::{CheckpointLimits, SessionLimits};
use crate::toolkits::ToolAdmissionPolicy;
use crate::transport::model_facade::ModelFacade;
use crate::transport::platform_client::PlatformClient;

/// The two native ADK execution shapes admitted by this worker slice.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum NativeRuntimeKind {
    Direct,
    Pipeline,
}

impl NativeRuntimeKind {
    /// Classify one frozen request without touching any execution authority.
    pub(crate) fn from_request(
        request: &AgentExecutionRequest,
    ) -> Result<Self, NativeAgentAssemblyError> {
        if request.kind == AgentExecutionKind::Adhoc {
            return Ok(Self::Direct);
        }
        let version = request
            .payload
            .application
            .get("version_details")
            .and_then(Value::as_object)
            .ok_or_else(invalid_runtime_kind)?;
        match version.get("agent_type") {
            None => Ok(Self::Direct),
            Some(Value::String(value)) if value == "agent" => Ok(Self::Direct),
            Some(Value::String(value)) if value == "pipeline" => Ok(Self::Pipeline),
            Some(Value::String(_)) => Err(unsupported_runtime_kind()),
            Some(_) => Err(invalid_runtime_kind()),
        }
    }
}

/// Completion owner for either native runtime without weakening the common
/// authorized lifecycle's consuming post-EOS selection contract.
pub(crate) enum NativeRuntimeCompletion<D, P> {
    Direct(D),
    Pipeline(P),
}

#[async_trait]
impl<D, P> NativeAgentCompletionSelector for NativeRuntimeCompletion<D, P>
where
    D: NativeAgentCompletionSelector,
    P: NativeAgentCompletionSelector,
{
    async fn select(self) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError> {
        match self {
            Self::Direct(completion) => completion.select().await,
            Self::Pipeline(completion) => completion.select().await,
        }
    }

    async fn select_static_pause(
        self,
    ) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError> {
        match self {
            Self::Direct(completion) => completion.select_static_pause().await,
            Self::Pipeline(completion) => completion.select_static_pause().await,
        }
    }

    async fn paused(&mut self) -> Result<(), NativeAgentAssemblyError> {
        match self {
            Self::Direct(completion) => completion.paused().await,
            Self::Pipeline(completion) => completion.paused().await,
        }
    }

    fn wrap_up(&self) -> Option<Arc<crate::workspace_run::wrap_up::WrapUp>> {
        match self {
            Self::Direct(completion) => completion.wrap_up(),
            Self::Pipeline(completion) => completion.wrap_up(),
        }
    }

    fn step_limit_stop(&self) -> Option<Arc<super::unattended::StepLimitStop>> {
        match self {
            Self::Direct(completion) => completion.step_limit_stop(),
            Self::Pipeline(completion) => completion.step_limit_stop(),
        }
    }

    async fn abandon(&mut self) {
        match self {
            Self::Direct(completion) => completion.abandon().await,
            Self::Pipeline(completion) => completion.abandon().await,
        }
    }
}

/// Strict router over the concrete direct-agent and pipeline assemblers.
pub(crate) struct NativeRuntimeAssembler<D, P> {
    direct: D,
    pipeline: P,
}

impl<D, P> NativeRuntimeAssembler<D, P> {
    #[must_use]
    pub(crate) const fn new(direct: D, pipeline: P) -> Self {
        Self { direct, pipeline }
    }
}

impl NativeRuntimeAssembler<OrdinaryNativeAgentAssembler, PipelineNativeAgentAssembler> {
    pub(crate) fn with_sandbox(
        mut self,
        sandbox: Option<Arc<super::graph::CodeRuntimeFactory>>,
    ) -> Self {
        self.direct = self.direct.with_sandbox(sandbox.clone());
        self.pipeline = self.pipeline.with_sandbox(sandbox);
        self
    }

    /// Lend the indexing runtime to both modes (ADR-0030 I1).
    #[must_use]
    pub(crate) fn with_index_runtime(
        mut self,
        index_runtime: Option<Arc<crate::indexing::IndexIngestRuntime>>,
    ) -> Self {
        self.direct = self.direct.with_index_runtime(index_runtime.clone());
        self.pipeline = self.pipeline.with_index_runtime(index_runtime);
        self
    }

    /// The completions one claim's toolkits may make in total (direct agents and
    /// pipeline toolkit nodes).
    #[must_use]
    pub(crate) fn with_toolkit_model_call_cap(mut self, cap: u32) -> Self {
        self.direct = self.direct.with_toolkit_model_call_cap(cap);
        self.pipeline = self.pipeline.with_toolkit_model_call_cap(cap);
        self
    }

    /// The image model of the `image_generation` internal tool (#1969).
    #[must_use]
    pub(crate) fn with_image_generation_model(mut self, model: Option<String>) -> Self {
        self.direct = self.direct.with_image_generation_model(model);
        self
    }

    /// Lend the Office runtime to direct agents and pipeline nodes (ADR-0032
    /// P3). Direct toolkit calls (`toolkit.call_tool.v1`) do not serve the
    /// Office families.
    #[must_use]
    pub(crate) fn with_office_runtime(
        mut self,
        office_runtime: Option<Arc<crate::transport::office_host::OfficeRuntime>>,
    ) -> Self {
        self.direct = self.direct.with_office_runtime(office_runtime.clone());
        self.pipeline = self.pipeline.with_office_runtime(office_runtime);
        self
    }

    /// Lend the content client whose claim-fenced routes carry the fan-out
    /// decision ledger (pipelines with a fixed Parallel node, and ordinary or
    /// orchestrator roots calling fan-out pipelines).
    #[must_use]
    pub(crate) fn with_fanout_decisions(
        mut self,
        client: Arc<crate::transport::InputContentClient>,
    ) -> Self {
        self.direct = self.direct.with_fanout_decisions(Arc::clone(&client));
        self.pipeline = self.pipeline.with_fanout_decisions(client);
        self
    }

    /// Lend the web families' runtime (#1238) to direct agents and pipeline
    /// nodes.
    #[must_use]
    pub(crate) fn with_web_runtime(
        mut self,
        web_runtime: Option<Arc<crate::transport::metering::WebRuntime>>,
    ) -> Self {
        self.direct = self.direct.with_web_runtime(web_runtime.clone());
        self.pipeline = self.pipeline.with_web_runtime(web_runtime);
        self
    }

    /// The MCP connector of both modes: production's carries the platform
    /// client identity for the internal MCP builders.
    #[must_use]
    pub(crate) fn with_mcp_connector(
        mut self,
        connector: Arc<dyn crate::toolkits::McpConnector>,
    ) -> Self {
        self.direct = self.direct.with_mcp_connector(Arc::clone(&connector));
        self.pipeline = self.pipeline.with_mcp_connector(connector);
        self
    }

    /// Lend the cloud executor's workspace runs to direct agents (ADR-0034);
    /// a pipeline refuses a workspace turn.
    #[must_use]
    pub(crate) fn with_workspace_runs(
        mut self,
        workspace_runs: Option<Arc<crate::workspace_run::turn::WorkspaceRunFactory>>,
    ) -> Self {
        self.direct = self.direct.with_workspace_runs(workspace_runs);
        self
    }

    /// Lend the cloud browser's sessions to direct agents (ADR-0049); a
    /// pipeline's browser tools answer `browser_unavailable`.
    #[must_use]
    pub(crate) fn with_browser_sessions(
        mut self,
        browser_sessions: Option<Arc<crate::browser_run::BrowserSessions>>,
    ) -> Self {
        self.direct = self.direct.with_browser_sessions(browser_sessions);
        self
    }

    /// Compose both native modes over the same authorized `agentstate` pool.
    ///
    /// Direct agents consume only the session writer. Pipelines consume a
    /// separately fenced session writer plus checkpointer writer from the same
    /// immutable invocation authority; neither mode can borrow the other's
    /// state or fall back after admission.
    #[must_use]
    pub(crate) fn postgres(
        platform: Arc<PlatformClient>,
        model_facade: Arc<ModelFacade>,
        tool_policy: Arc<ToolAdmissionPolicy>,
        pool: PgPool,
        session_limits: SessionLimits,
        checkpoint_limits: CheckpointLimits,
    ) -> Self {
        let db_worker_semaphore =
            elitea_agent_runtime::toolkits::DbConnectionLimits::default_worker_semaphore();
        let direct = OrdinaryNativeAgentAssembler::new(
            Arc::clone(&platform),
            Arc::clone(&model_facade),
            Arc::clone(&tool_policy),
        )
        .with_postgres_sessions(pool.clone(), session_limits)
        .with_checkpoint_limits(checkpoint_limits)
        .with_db_worker_semaphore(Arc::clone(&db_worker_semaphore));
        let pipeline = PipelineNativeAgentAssembler::postgres(
            pool,
            session_limits,
            checkpoint_limits,
            tool_policy,
            platform,
            model_facade,
        )
        .with_db_worker_semaphore(db_worker_semaphore);
        Self::new(direct, pipeline)
    }
}

#[async_trait]
impl<D, P> NativeAgentAssembler for NativeRuntimeAssembler<D, P>
where
    D: NativeAgentAssembler,
    P: NativeAgentAssembler,
{
    type Completion = NativeRuntimeCompletion<D::Completion, P::Completion>;

    fn sandbox_stop_delivery(
        &self,
    ) -> Option<Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>> {
        self.direct
            .sandbox_stop_delivery()
            .or_else(|| self.pipeline.sandbox_stop_delivery())
    }

    async fn inspect_checkpoint(
        &self,
        request: &super::request::AgentExecutionRequest,
        command: &super::session::AuthorizedNativeCommandBinding,
        session: crate::protocol::control::ClaimBoundSessionAuthority,
        state_writer_lease: std::sync::Arc<dyn crate::state::StateWriterLease>,
    ) -> Result<super::session::ValidatedModelCheckpoint, NativeAgentAssemblyError> {
        match NativeRuntimeKind::from_request(request)? {
            NativeRuntimeKind::Direct => {
                self.direct
                    .inspect_checkpoint(request, command, session, state_writer_lease)
                    .await
            }
            NativeRuntimeKind::Pipeline => {
                self.pipeline
                    .inspect_checkpoint(request, command, session, state_writer_lease)
                    .await
            }
        }
    }

    async fn inspect_node_recovery(
        &self,
        request: &super::request::AgentExecutionRequest,
        command: &super::session::AuthorizedNativeCommandBinding,
        session: crate::protocol::control::ClaimBoundSessionAuthority,
        lease: Arc<dyn crate::state::StateWriterLease>,
        receipt: &super::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    ) -> Result<super::node_recovery_checkpoint::OpenedNodeRecoveryVisit, NativeAgentAssemblyError>
    {
        match NativeRuntimeKind::from_request(request)? {
            NativeRuntimeKind::Direct => Err(unsupported_runtime_kind()),
            NativeRuntimeKind::Pipeline => {
                self.pipeline
                    .inspect_node_recovery(request, command, session, lease, receipt)
                    .await
            }
        }
    }

    async fn assemble_node_checkpoint(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
        authority: &crate::protocol::control::NodeRecoveryAssemblyAuthorization,
    ) -> Result<
        super::runtime::PendingRecoveredAgentInvocation<Self::Completion>,
        NativeAgentAssemblyError,
    > {
        match NativeRuntimeKind::from_request(assembly.request())? {
            NativeRuntimeKind::Direct => Err(unsupported_runtime_kind()),
            NativeRuntimeKind::Pipeline => self
                .pipeline
                .assemble_node_checkpoint(assembly, authority)
                .await
                .map(|pending| pending.map_completion(NativeRuntimeCompletion::Pipeline)),
        }
    }

    async fn assemble_checkpoint(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<
        super::runtime::PendingRecoveredAgentInvocation<Self::Completion>,
        NativeAgentAssemblyError,
    > {
        match NativeRuntimeKind::from_request(assembly.request())? {
            NativeRuntimeKind::Direct => self
                .direct
                .assemble_checkpoint(assembly)
                .await
                .map(|pending| pending.map_completion(NativeRuntimeCompletion::Direct)),
            NativeRuntimeKind::Pipeline => self
                .pipeline
                .assemble_checkpoint(assembly)
                .await
                .map(|pending| pending.map_completion(NativeRuntimeCompletion::Pipeline)),
        }
    }

    async fn assemble(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        match NativeRuntimeKind::from_request(assembly.request())? {
            NativeRuntimeKind::Direct => self
                .direct
                .assemble(assembly)
                .await
                .map(|assembled| assembled.map_completion(NativeRuntimeCompletion::Direct)),
            NativeRuntimeKind::Pipeline => self
                .pipeline
                .assemble(assembly)
                .await
                .map(|assembled| assembled.map_completion(NativeRuntimeCompletion::Pipeline)),
        }
    }
}

const fn invalid_runtime_kind() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidInput,
        "the frozen native runtime kind is malformed",
    )
}

const fn unsupported_runtime_kind() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "the frozen native runtime kind is not supported",
    )
}
