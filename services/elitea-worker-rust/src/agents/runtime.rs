//! Invocation-scoped ADK-Rust 2.0.0 runner ownership.
//!
//! ADK's public interruption APIs cancel every matching active run owned by a
//! `Runner`. Elitea therefore never shares one Runner across admitted work: an
//! assembled invocation transfers an exclusive Runner by value into this
//! module, starts it once, and keeps both its event stream and interruption
//! capability inside one non-cloneable value. This preserves same-session
//! concurrency without turning durable Stop into session-wide cancellation.

#![allow(dead_code)] // Production composition waits for assembly and event projection.

use std::fmt;
use std::sync::Arc;

use adk_rust::futures::{FutureExt as _, StreamExt};
use adk_rust::runner::Runner;
use adk_rust::{AdkError, Content, Event, EventStream, SessionId, UserId};
use async_trait::async_trait;
use chrono::{DateTime, Utc};

use super::assembly::OrdinaryNoToolProfile;
use super::attachment_context::{AttachmentBudget, render_attachment_reads};
use super::attachment_tools::AttachmentLibrary;
use super::attachments;
use super::direct_hitl::{
    DirectDelegatedAuthorizationContinuation, DirectHitlDecisionSet, DirectHitlError,
    DirectHitlRunInput,
};
use super::events::{
    AgentEventProjectionError, AgentEventProjector, CompletedAgentBrowserOutput,
    ProjectedAgentEventBatch,
};
use super::graph::compiler::PipelineConfigurationError;
use super::graph::resume::{
    PipelineContinuationDecision, PipelineMcpAuthorizationContinuation, PipelineResumeError,
    PipelineResumeErrorCode,
};
use super::graph::static_pause::PipelineTextContinuation;
use super::pipeline::PipelineExecutionProfile;
use super::request::{AgentExecutionPayload, AgentExecutionRequest};
use super::session::{AuthorizedNativeCommandBinding, OrdinaryNativeAgentPlan};
use crate::protocol::control::{ClaimBoundRuntimeContextAuthority, ClaimBoundSessionAuthority};
use crate::state::StateWriterLease;
use crate::toolkits::{
    AdmittedToolSnapshot, DelegatedAuthorizationRequirement, FrozenToolSnapshot,
    ToolAdmissionPolicy,
};
use crate::transport::platform_client::PlatformClient;
use crate::transport::runtime_context::{ClaimScopedEliteaContext, RuntimeContextError};

pub(crate) use elitea_agent_runtime::assembly_error::{
    NativeAgentAssemblyCause, NativeAgentAssemblyError, NativeAgentAssemblyErrorCode,
};

/// Classify a stored-pipeline admission failure.
///
/// Bound refusals use the registered agent-settings message; a value that
/// cannot be a graph identifier stays `InvalidInput` and keeps its typed code
/// in [`NativeAgentAssemblyError::cause`]. A free function because the error
/// type is owned by `elitea_agent_runtime` and the pipeline error by the worker.
pub(crate) fn pipeline_configuration_assembly_error(
    error: &PipelineConfigurationError,
    message: &'static str,
) -> NativeAgentAssemblyError {
    let code = match error {
        PipelineConfigurationError::ResourceExhausted => {
            NativeAgentAssemblyErrorCode::ResourceExhausted
        }
        PipelineConfigurationError::LimitExceeded(_) => {
            NativeAgentAssemblyErrorCode::AgentSettingsLimit
        }
        PipelineConfigurationError::Unsupported(_)
        | PipelineConfigurationError::FanoutChildUnsupported { .. } => {
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        }
        PipelineConfigurationError::MalformedYaml { .. }
        | PipelineConfigurationError::Invalid(_)
        | PipelineConfigurationError::InvalidAt { .. }
        | PipelineConfigurationError::InvalidIdentifier(_)
        | PipelineConfigurationError::NodeSettings { .. } => {
            NativeAgentAssemblyErrorCode::InvalidInput
        }
        PipelineConfigurationError::Graph(_) => NativeAgentAssemblyErrorCode::InvalidConfiguration,
    };
    let assembled =
        NativeAgentAssemblyError::new(code, message).with_author_detail(error.author_detail());
    match error.cause_detail() {
        Some(detail) => assembled.with_cause(error.code(), Some(detail)),
        None => assembled,
    }
}

impl From<RuntimeContextError> for NativeAgentAssemblyError {
    fn from(error: RuntimeContextError) -> Self {
        const ASSEMBLY_FAILED: &str = "native agent runtime-context assembly failed";
        let (code, message) = match error {
            RuntimeContextError::InvalidConfiguration(_) => (
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                ASSEMBLY_FAILED,
            ),
            // `Rejected` shares this arm. It never reaches this conversion in
            // production — the builder tools handle a refused document
            // themselves and answer the model with something it can act on,
            // which is the whole reason it is a separate variant — but if a
            // future caller does convert one, invalid INPUT is the honest
            // verdict and it stays out of the retrying bucket.
            RuntimeContextError::InvalidResponse(_) | RuntimeContextError::Rejected(_) => {
                (NativeAgentAssemblyErrorCode::InvalidInput, ASSEMBLY_FAILED)
            }
            RuntimeContextError::ResourceExhausted(_) => (
                NativeAgentAssemblyErrorCode::ResourceExhausted,
                ASSEMBLY_FAILED,
            ),
            RuntimeContextError::AuthorizationFailed(_) => (
                NativeAgentAssemblyErrorCode::AuthorizationFailed,
                ASSEMBLY_FAILED,
            ),
            // Same terminal bucket as a malformed nested reference
            // (`application_tools::snapshot_error`): the parent's stored tool
            // list names a version main no longer has, and no retry can
            // recreate it — so it also carries its own stated reason instead
            // of the generic assembly message.
            RuntimeContextError::NotFound(_) => (
                NativeAgentAssemblyErrorCode::InvalidInput,
                "the referenced application version no longer exists",
            ),
            RuntimeContextError::DependencyUnavailable(_)
            | RuntimeContextError::Transport(_)
            | RuntimeContextError::Timeout(_) => (
                NativeAgentAssemblyErrorCode::DependencyUnavailable,
                ASSEMBLY_FAILED,
            ),
        };
        Self::new(code, message)
    }
}

/// Select the explicit application/ad-hoc browser result after real ADK EOS.
///
/// Selection must be cancellation-safe, internally bounded, and free of
/// externally visible effects: durable Stop or fatal lease loss may drop the
/// returned future. Any dependency I/O must carry its own reviewed timeout.
#[async_trait]
pub(crate) trait NativeAgentCompletionSelector: Send {
    async fn select(self) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError>;

    /// The run stopped at a static pause of a tool-invoked saved pipeline. It
    /// completes with that pause (the projector supplies the content and the
    /// inventory), not with a final model text the turn never wrote.
    ///
    /// Required, with no default: a wrapper that forgot to forward it would
    /// fall back to `select` and fail the turn with no final text.
    async fn select_static_pause(
        self,
    ) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError>;

    /// The run paused for input (a HITL interrupt) and `select` will not be
    /// called. A cloud-executor turn publishes its work so far here
    /// (ADR-0034 decision 7); every other turn has nothing to do.
    async fn paused(&mut self) -> Result<(), NativeAgentAssemblyError> {
        Ok(())
    }

    /// The cloud turn's take-back wrap-up (ADR-0034 decision 7), which the
    /// lifecycle requests when the lease poll says `workspace_wrap_up`.
    /// `None` for every other turn.
    fn wrap_up(&self) -> Option<std::sync::Arc<crate::workspace_run::wrap_up::WrapUp>> {
        None
    }

    /// The step-limit stop of a run whose unattended grant continues at the
    /// step limit (ADR-0045 decision 4). The lifecycle marks it when the run
    /// reaches its step limit, and `select` then completes the run with its
    /// text so far. `None` for every other run: the step limit fails it.
    fn step_limit_stop(&self) -> Option<std::sync::Arc<super::unattended::StepLimitStop>> {
        None
    }

    /// The run ends without `select` (a failure, a cap, a cancellation, a
    /// lost lease). The lifecycle calls this before it settles and releases
    /// the claim, so what the completion owns ends while the claim is still
    /// live: a cloud browser session is destroyed, and its ENDED report
    /// reaches Main under the claim (ADR-0049 decision 6). Idempotent; the
    /// completion's drop remains the backstop.
    async fn abandon(&mut self) {}
}

/// Post-authorization assembly input with one runtime-context redemption.
///
/// The request and claim-scoped credential grant remain one owned run. An
/// assembler may inspect the validated request and redeem the execution actor
/// through the hardened client, but cannot extract or retain raw claim/fence
/// authority independently.
pub(crate) struct AuthorizedNativeAssembly<'a> {
    sandbox: Option<Arc<crate::protocol::control::ClaimBoundSandboxAuthority>>,
    request: &'a AgentExecutionRequest,
    runtime_context: ClaimBoundRuntimeContextAuthority,
    session: ClaimBoundSessionAuthority,
    state_writer_lease: Arc<dyn StateWriterLease>,
    command: AuthorizedNativeCommandBinding,
    /// This turn's attachment chunks as they will be RENDERED (#606).
    ///
    /// It starts as an exact copy of `payload.input_attachments`, so an
    /// assembly that performs no read builds precisely the message admission
    /// described. `resolve_attachment_contents` replaces it with the same list
    /// plus each document this turn managed to read, spliced in beside its own
    /// header.
    ///
    /// It is a field rather than a parameter because the read is ASYNC and plan
    /// construction is not: admission has to stay a deterministic, local step
    /// that fails before any credential is issued, so the one IO this needs
    /// happens before it and hands its result forward.
    attachments: Vec<serde_json::Value>,
    /// The documents this turn showed only as an overview, for the
    /// `read_attachment` / `search_attachment` tools. `None` when every
    /// document fit, or when nothing was read.
    attachment_library: Option<Arc<AttachmentLibrary>>,
}

impl<'a> AuthorizedNativeAssembly<'a> {
    /// Test-only: the same authority over another request (a lifecycle test
    /// whose fixed input fixture needs saved tools attached).
    #[cfg(test)]
    pub(crate) fn with_request(
        self,
        request: &AgentExecutionRequest,
    ) -> AuthorizedNativeAssembly<'_> {
        AuthorizedNativeAssembly {
            sandbox: self.sandbox,
            request,
            runtime_context: self.runtime_context,
            session: self.session,
            state_writer_lease: self.state_writer_lease,
            command: self.command,
            attachments: self.attachments,
            attachment_library: self.attachment_library,
        }
    }

    pub(crate) fn sandbox_authority(
        &self,
    ) -> Option<Arc<crate::protocol::control::ClaimBoundSandboxAuthority>> {
        self.sandbox.clone()
    }
    /// A test assembly with a claim-bound sandbox authority, as
    /// [`Self::bind_sandbox`] gives a verified command.
    #[cfg(test)]
    pub(crate) fn with_sandbox_for_tests(
        mut self,
        authority: Arc<crate::protocol::control::ClaimBoundSandboxAuthority>,
    ) -> Self {
        self.sandbox = Some(authority);
        self
    }
    pub(crate) fn bind_sandbox(
        mut self,
        verified: &crate::protocol::command::VerifiedAgentCommand,
    ) -> Result<Self, NativeAgentAssemblyError> {
        self.sandbox = Some(Arc::new(
            self.runtime_context
                .take_sandbox_authority(verified)
                .map_err(|_| {
                    NativeAgentAssemblyError::new(
                        NativeAgentAssemblyErrorCode::InvalidConfiguration,
                        "the sandbox invocation authority does not match the authorized command",
                    )
                })?,
        ));
        Ok(self)
    }

    #[must_use]
    pub(crate) fn from_authorized(
        request: &'a AgentExecutionRequest,
        runtime_context: ClaimBoundRuntimeContextAuthority,
        session: ClaimBoundSessionAuthority,
        state_writer_lease: Arc<dyn StateWriterLease>,
        command: AuthorizedNativeCommandBinding,
    ) -> Self {
        Self {
            sandbox: None,
            attachments: request.payload.input_attachments.clone(),
            attachment_library: None,
            request,
            runtime_context,
            session,
            state_writer_lease,
            command,
        }
    }

    /// Read this turn's attached documents before admission builds the message.
    ///
    /// It is deliberately INFALLIBLE. Every failure this can meet — a file
    /// elitea-main has no text for, a stale reference, a refused conversation,
    /// a transport error — leaves the attachment rendered by its header and a
    /// note that says it was not read and why, which is the legacy runtime's own
    /// rule for a file the platform cannot read (`rpc/chat_all.py:384-386`). A
    /// turn must never die because of a file the question may not even be about.
    ///
    /// What is read is rendered within the turn's attachment budget
    /// (`attachment_context`): whole when it fits, an overview otherwise.
    /// `tools_available` must be true only when the caller registers the
    /// attachment tools, because the overview note offers them.
    ///
    /// It runs BEFORE `admit_*` rather than after: the plan owns the human
    /// message, and rebuilding that message later would mean keeping a second
    /// copy of the user's own text just to re-splice around it.
    #[must_use]
    pub(crate) async fn resolve_attachment_contents(
        mut self,
        platform: &PlatformClient,
        tools_available: bool,
    ) -> Self {
        let pending = attachments::pending_attachment_reads(&self.attachments);
        if pending.is_empty() {
            return self;
        }
        let reads =
            attachments::read_attachment_documents(platform, &self.runtime_context, &pending).await;
        // #3933: what a later turn's history is to carry, before rendering
        // consumes the reads.
        let stored = super::attachment_context::stored_attachment_texts(&reads);
        self.runtime_context
            .attachment_contents()
            .set(attachments::attachment_writebacks(
                &self.attachments,
                &stored,
            ));
        let budget = AttachmentBudget::for_request(self.request);
        let marks = attachments::attachment_marks(&self.attachments);
        let rendered = render_attachment_reads(&pending, reads, &marks, &budget, tools_available);
        tracing::info!(
            event = "agent_input_attachment_rendered",
            documents = pending.len(),
            attachment_budget_tokens = budget.attachment_tokens(),
            input_limit = budget.input_limit(),
            tools = rendered.library.is_some(),
            "attachment documents rendered within the turn's budget"
        );
        self.attachments =
            attachments::resolved_attachment_chunks(&self.attachments, &rendered.texts);
        self.attachment_library = rendered.library;
        self
    }

    #[cfg(test)]
    #[must_use]
    pub(crate) fn new(
        request: &'a AgentExecutionRequest,
        runtime_context: ClaimBoundRuntimeContextAuthority,
        command: AuthorizedNativeCommandBinding,
    ) -> Self {
        Self::from_authorized(
            request,
            runtime_context,
            crate::protocol::control::test_session_authority(),
            Arc::new(crate::state::TestStateWriterLease::current()),
            command,
        )
    }

    #[must_use]
    pub(crate) const fn request(&self) -> &AgentExecutionRequest {
        self.request
    }

    /// The turn's Orchestrator configuration, `None` for a run without one.
    #[must_use]
    pub(crate) fn orchestrator(&self) -> Option<Arc<super::orchestrator::OrchestratorConfig>> {
        self.command.orchestrator_config()
    }

    /// The execution's public egress policy and ledger (#1490).
    #[must_use]
    pub(crate) const fn egress(&self) -> &Arc<elitea_agent_runtime::egress::RunEgress> {
        self.command.egress()
    }

    /// The execution's approval policy (ADR-0041 decision 5).
    #[must_use]
    pub(crate) const fn approval_policy(
        &self,
    ) -> &Arc<elitea_agent_runtime::approval_policy::ApprovalPolicy> {
        self.command.approval_policy()
    }

    /// The execution's run caps meter (ADR-0041 decision 3).
    #[must_use]
    pub(crate) const fn run_caps(&self) -> &Arc<elitea_agent_runtime::run_caps::RunCapsMeter> {
        self.command.run_caps()
    }

    /// The execution's content controls (ADR-0043 decisions 3 and 4).
    #[must_use]
    pub(crate) const fn content_controls(
        &self,
    ) -> &Arc<elitea_agent_runtime::preamble::ContentControls> {
        self.command.content_controls()
    }

    /// Validate the first production assembly profile before credential
    /// redemption becomes reachable.
    pub(crate) fn admit_llm_agent(
        self,
        policy: &ToolAdmissionPolicy,
    ) -> Result<AdmittedOrdinaryNativeAssembly<'a>, NativeAgentAssemblyError> {
        let (profile, plan, start) =
            admit_ordinary_plan(self.request, &self.command, &self.attachments)?;
        let toolsets = FrozenToolSnapshot::from_request(self.request)
            .map_err(tool_snapshot_error)?
            .apply_policy(policy);
        Ok(AdmittedOrdinaryNativeAssembly {
            attachment_library: self.attachment_library,
            sandbox_authority: self.sandbox,
            request: self.request,
            runtime_context: self.runtime_context,
            session: self.session,
            state_writer_lease: self.state_writer_lease,
            profile,
            plan,
            toolsets,
            start,
            mcp_tokens: &self.request.payload.mcp_tokens,
            orchestrator: self.command.orchestrator_config(),
            root_budget: self.command.root_budget(),
        })
    }

    /// Admit one frozen stored pipeline before provider or tool construction.
    pub(crate) fn admit_pipeline_with_policy(
        self,
        policy: &ToolAdmissionPolicy,
    ) -> Result<AdmittedPipelineNativeAssembly<'a>, NativeAgentAssemblyError> {
        let (profile, plan, toolsets, start) = admit_pipeline_plan(
            self.request,
            &self.command,
            &self.attachments,
            policy,
            self.session.paused_writer(),
        )?;
        Ok(AdmittedPipelineNativeAssembly {
            request: self.request,
            runtime_context: self.runtime_context,
            session: self.session,
            state_writer_lease: self.state_writer_lease,
            profile,
            plan,
            toolsets,
            start,
        })
    }

    #[cfg(test)]
    pub(crate) fn admit_pipeline(
        self,
    ) -> Result<AdmittedPipelineNativeAssembly<'a>, NativeAgentAssemblyError> {
        let policy =
            ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new()).map_err(|_| {
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::InvalidConfiguration,
                    "the native toolkit policy is invalid",
                )
            })?;
        self.admit_pipeline_with_policy(&policy)
    }
}

/// Validate the frozen pipeline without redeeming runtime credentials.
///
/// `paused_writer` is the claim's `ClaimReceiptV1.paused_writer` (FU-269).
#[allow(clippy::type_complexity)]
pub(super) fn admit_pipeline_plan<'a>(
    request: &'a AgentExecutionRequest,
    command: &AuthorizedNativeCommandBinding,
    attachments: &[serde_json::Value],
    policy: &ToolAdmissionPolicy,
    paused_writer: Option<&crate::protocol::elitea::runtime::v1::PausedWriterV1>,
) -> Result<
    (
        PipelineExecutionProfile,
        OrdinaryNativeAgentPlan,
        AdmittedToolSnapshot<'a>,
        PipelineNativeStart,
    ),
    NativeAgentAssemblyError,
> {
    tracing::Span::current().record("stage", "start_admission");
    // An idle compaction summarizes an ordinary agent's last request; a graph
    // has no such request (ADR-0050 decision 9b2).
    if super::idle_compaction::requested(&request.payload) {
        return Err(idle_compaction_admission_error(
            super::idle_compaction::IdleCompactionError::Pipeline,
        ));
    }
    let has_continuation = has_continuation(request);
    let start = if has_continuation {
        pipeline_continuation_start(&request.payload)?
    } else if request.payload.is_regenerate {
        PipelineNativeStart::Regenerate
    } else {
        PipelineNativeStart::Fresh
    };
    tracing::Span::current().record("stage", "profile_validation");
    let mut profile = match &start {
        PipelineNativeStart::StaticTools(_) => {
            PipelineExecutionProfile::validate_guardrail_authorization_resume(request)?
        }
        PipelineNativeStart::McpAuthorization(_) => {
            PipelineExecutionProfile::validate_mcp_authorization_resume(request)?
        }
        PipelineNativeStart::Hitl(decision) if decision.has_delegated_authorization_actions() => {
            PipelineExecutionProfile::validate_guardrail_authorization_resume(request)?
        }
        _ => PipelineExecutionProfile::validate(request, start.is_resume())?,
    };
    tracing::Span::current().record("stage", "tool_snapshot");
    let frozen_toolsets = FrozenToolSnapshot::from_request(request).map_err(tool_snapshot_error)?;
    tracing::Span::current().record("stage", "tool_scope");
    profile.validate_tool_snapshot(&frozen_toolsets, policy)?;
    let toolsets = frozen_toolsets.apply_policy(policy);
    tracing::Span::current().record("stage", "execution_plan");
    // FU-269: the paused writer Main serves on the claim rides only on a
    // continuation that re-enters a paused root row; on any other start, or
    // naming the claimed execution itself, it is refused.
    let paused_writer = super::graph::continuation_writer::PausedWriter::from_claim(
        paused_writer,
        command.execution_id(),
    )
    .map_err(|_| {
        NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::InvalidInput,
            "the continuation's paused writer is malformed",
        )
    })?;
    if paused_writer.is_some() && !start.reenters_paused_row() {
        return Err(NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::InvalidInput,
            "a paused writer is admitted only on a continuation",
        ));
    }
    let plan = OrdinaryNativeAgentPlan::from_authorized_pipeline(
        request,
        profile.shell(),
        command,
        attachments,
        start.is_resume(),
        start.is_hitl_resume(),
    )?
    .with_paused_writer(paused_writer);
    Ok((profile, plan, toolsets, start))
}

/// Select the typed pipeline continuation from Main's payload alone.
///
/// This is routing, not authorization: every variant still binds its decision
/// to the latest durable graph event and checkpoint before the graph resumes.
pub(crate) fn pipeline_continuation_start(
    payload: &AgentExecutionPayload,
) -> Result<PipelineNativeStart, NativeAgentAssemblyError> {
    // A wake carries no decision; its marker is checked before any other kind
    // so a wake can never be read as a text or decision continuation.
    if let Some(wake) =
        super::graph::fanout_wake::FanoutWake::from_payload(payload).map_err(|error| {
            NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::InvalidInput,
                "the fan-out wake continuation is malformed",
            )
            .with_cause(error.code(), None)
        })?
    {
        return Ok(PipelineNativeStart::FanoutWake(wake));
    }
    Ok(
        if payload
            .meta
            .contains_key(super::graph::static_tool_pause::STATIC_TOOL_RESUME_META_KEY)
        {
            let decisions =
                super::graph::static_tool_pause::parse_static_tool_decisions(&payload.meta)
                    .map_err(|_| {
                        NativeAgentAssemblyError::new(
                            NativeAgentAssemblyErrorCode::InvalidInput,
                            "the static graph selection is malformed",
                        )
                    })?
                    .ok_or_else(|| {
                        NativeAgentAssemblyError::new(
                            NativeAgentAssemblyErrorCode::InvalidInput,
                            "the static graph selection is missing",
                        )
                    })?;
            // The common typed transport rejects HITL/meta mixing and client checkpoint selectors.
            DirectHitlDecisionSet::from_payload(payload)
                .map_err(|error| direct_hitl_admission_error(&error))?;
            PipelineNativeStart::StaticTools(decisions)
        } else if payload.should_continue && !payload.hitl_resume {
            // The text answer to an authored `interrupt_before`/`interrupt_after`
            // is named by its meta marker, never by the session MCP tokens the
            // frozen first turn carried: those tokens would otherwise read as an
            // MCP authorization continuation and refuse the resume (#3781).
            let static_text_resume = payload
                .meta
                .contains_key(super::graph::static_pause::PIPELINE_STATIC_RESUME_META_KEY)
                && payload.ignored_mcp_servers.is_empty()
                && payload.user_declined_mcp_servers.is_empty();
            if !static_text_resume
                && (!payload.mcp_tokens.is_empty()
                    || !payload.ignored_mcp_servers.is_empty()
                    || !payload.user_declined_mcp_servers.is_empty())
            {
                PipelineMcpAuthorizationContinuation::from_payload(payload)
                    .map(PipelineNativeStart::McpAuthorization)
                    .map_err(|error| pipeline_hitl_admission_error(&error))?
            } else {
                PipelineTextContinuation::from_payload(payload)
                    .map(PipelineNativeStart::Text)
                    .map_err(|error| pipeline_hitl_admission_error(&error))?
            }
        } else {
            PipelineContinuationDecision::from_payload(payload)
                .map(PipelineNativeStart::Hitl)
                .map_err(|error| pipeline_hitl_admission_error(&error))?
        },
    )
}

pub(crate) enum PipelineNativeStart {
    Checkpoint,
    Fresh,
    Regenerate,
    Hitl(PipelineContinuationDecision),
    McpAuthorization(PipelineMcpAuthorizationContinuation),
    Text(PipelineTextContinuation),
    StaticTools(Vec<super::graph::static_tool_pause::StaticToolDecision>),
    /// Re-enter a parked fan-out node; it fetches its decided cards itself.
    FanoutWake(super::graph::fanout_wake::FanoutWake),
}

impl PipelineNativeStart {
    #[must_use]
    pub(crate) const fn is_resume(&self) -> bool {
        !matches!(self, Self::Fresh | Self::Regenerate)
    }

    #[must_use]
    pub(crate) const fn is_hitl_resume(&self) -> bool {
        matches!(self, Self::Hitl(_))
    }

    /// A continuation that re-enters the root row its paused execution wrote
    /// (FU-265): a decision, a text answer, an MCP authorization or a static
    /// tool selection. A fresh run, a regeneration, a plain checkpoint
    /// restore and a fan-out wake are not.
    #[must_use]
    pub(crate) const fn reenters_paused_row(&self) -> bool {
        matches!(
            self,
            Self::Hitl(_) | Self::McpAuthorization(_) | Self::Text(_) | Self::StaticTools(_)
        )
    }
}

/// Authorized pipeline state retained for the graph assembler.
pub(crate) struct AdmittedPipelineNativeAssembly<'a> {
    request: &'a AgentExecutionRequest,
    runtime_context: ClaimBoundRuntimeContextAuthority,
    session: ClaimBoundSessionAuthority,
    state_writer_lease: Arc<dyn StateWriterLease>,
    profile: PipelineExecutionProfile,
    plan: OrdinaryNativeAgentPlan,
    toolsets: AdmittedToolSnapshot<'a>,
    start: PipelineNativeStart,
}

impl<'a> AdmittedPipelineNativeAssembly<'a> {
    #[must_use]
    pub(crate) const fn request(&self) -> &AgentExecutionRequest {
        self.request
    }

    #[must_use]
    pub(crate) const fn profile(&self) -> &PipelineExecutionProfile {
        &self.profile
    }

    #[must_use]
    pub(crate) const fn is_resume(&self) -> bool {
        self.start.is_resume()
    }

    #[allow(clippy::type_complexity)]
    pub(super) fn into_parts(
        self,
    ) -> (
        PipelineExecutionProfile,
        OrdinaryNativeAgentPlan,
        AdmittedToolSnapshot<'a>,
        &'a serde_json::Map<String, serde_json::Value>,
        PipelineNativeStart,
        ClaimBoundRuntimeContextAuthority,
        ClaimBoundSessionAuthority,
        Arc<dyn StateWriterLease>,
    ) {
        (
            self.profile,
            self.plan,
            self.toolsets,
            &self.request.payload.mcp_tokens,
            self.start,
            self.runtime_context,
            self.session,
            self.state_writer_lease,
        )
    }
}

/// The direct-agent start modes admitted before PAT redemption.
pub(crate) enum AdmittedNativeStart {
    Fresh,
    /// ADR-0050 decision 9b2 (#1610): one cached summary of the session's
    /// last request; the agent loop never runs.
    IdleCompaction(super::idle_compaction::IdleCompaction),
    Regenerate,
    OutputContinuation,
    DirectHitl(DirectHitlDecisionSet),
    DelegatedAuthorization(DirectDelegatedAuthorizationContinuation),
    /// Track D2b: wake for a root Ordinary/Orchestrator turn whose nested
    /// pipeline parked on `FANOUT_PARKED_SCHEMA` cards.
    FanoutWake(super::graph::fanout_wake::FanoutWake),
}

impl AdmittedNativeStart {
    #[must_use]
    pub(crate) const fn is_resume(&self) -> bool {
        !matches!(self, Self::Fresh)
    }
}

/// Strict ordinary/no-tool profile admitted before ephemeral PAT redemption.
pub(crate) struct AdmittedOrdinaryNativeAssembly<'a> {
    attachment_library: Option<Arc<AttachmentLibrary>>,
    sandbox_authority: Option<Arc<crate::protocol::control::ClaimBoundSandboxAuthority>>,
    request: &'a AgentExecutionRequest,
    runtime_context: ClaimBoundRuntimeContextAuthority,
    session: ClaimBoundSessionAuthority,
    state_writer_lease: Arc<dyn StateWriterLease>,
    profile: OrdinaryNoToolProfile,
    plan: OrdinaryNativeAgentPlan,
    toolsets: AdmittedToolSnapshot<'a>,
    start: AdmittedNativeStart,
    mcp_tokens: &'a serde_json::Map<String, serde_json::Value>,
    orchestrator: Option<Arc<super::orchestrator::OrchestratorConfig>>,
    root_budget: Option<Arc<super::orchestrator::RootBudgetTracker>>,
}

impl<'a> AdmittedOrdinaryNativeAssembly<'a> {
    #[must_use]
    pub(crate) const fn request(&self) -> &AgentExecutionRequest {
        self.request
    }

    #[must_use]
    pub(crate) const fn profile(&self) -> &OrdinaryNoToolProfile {
        &self.profile
    }

    #[must_use]
    pub(crate) const fn is_resume(&self) -> bool {
        self.start.is_resume()
    }

    /// Redeem the ephemeral execution actor only after `AUTHORIZED_NOW`.
    ///
    /// The returned PAT remains zeroized, non-cloneable and non-formattable.
    /// The caller must keep this one-attempt future inside the lease-raced
    /// assembly phase.
    pub(crate) async fn redeem_runtime_context(
        self,
        client: &PlatformClient,
    ) -> Result<RedeemedOrdinaryNativeAssembly<'a>, RuntimeContextError> {
        // What the Attachments module needs to reach the conversation's stored
        // files later, taken before the request is dropped from the struct.
        let current_attachments =
            attachments::pending_attachment_reads(&self.request.payload.input_attachments);
        let attachment_read_tokens = AttachmentBudget::for_request(self.request).tool_read_tokens();
        let Self {
            attachment_library,
            sandbox_authority,
            runtime_context,
            session,
            state_writer_lease,
            profile,
            plan,
            toolsets,
            start,
            mcp_tokens,
            orchestrator,
            root_budget,
            ..
        } = self;
        let context = client.redeem_elitea_context(&runtime_context).await?;
        Ok(RedeemedOrdinaryNativeAssembly {
            current_attachments,
            attachment_read_tokens,
            attachment_library,
            sandbox_authority,
            profile,
            plan,
            toolsets,
            start,
            mcp_tokens,
            context,
            runtime_context,
            session,
            state_writer_lease,
            orchestrator,
            root_budget,
        })
    }
}

/// Admitted ordinary assembly after its sole claim-scoped PAT redemption.
pub(crate) struct RedeemedOrdinaryNativeAssembly<'a> {
    /// The references of this turn's own
    /// attachments: the Attachments module's way to the conversation's files.
    pub(super) current_attachments: Vec<attachments::AttachmentReference>,
    /// How many tokens one `read_attachment` answer may carry this turn.
    pub(super) attachment_read_tokens: u64,
    pub(super) attachment_library: Option<Arc<AttachmentLibrary>>,
    pub(super) sandbox_authority: Option<Arc<crate::protocol::control::ClaimBoundSandboxAuthority>>,
    pub(super) profile: OrdinaryNoToolProfile,
    pub(super) plan: OrdinaryNativeAgentPlan,
    pub(super) toolsets: AdmittedToolSnapshot<'a>,
    pub(super) start: AdmittedNativeStart,
    pub(super) mcp_tokens: &'a serde_json::Map<String, serde_json::Value>,
    pub(super) context: ClaimScopedEliteaContext,
    pub(super) runtime_context: ClaimBoundRuntimeContextAuthority,
    pub(super) session: ClaimBoundSessionAuthority,
    pub(super) state_writer_lease: Arc<dyn StateWriterLease>,
    pub(super) orchestrator: Option<Arc<super::orchestrator::OrchestratorConfig>>,
    pub(super) root_budget: Option<Arc<super::orchestrator::RootBudgetTracker>>,
}

/// Pure admission shared by normal assembly and checkpoint inspection.
/// It does not redeem runtime credentials or materialize provider dependencies.
pub(super) fn admit_ordinary_plan(
    request: &AgentExecutionRequest,
    command: &AuthorizedNativeCommandBinding,
    attachments: &[serde_json::Value],
) -> Result<
    (
        OrdinaryNoToolProfile,
        OrdinaryNativeAgentPlan,
        AdmittedNativeStart,
    ),
    NativeAgentAssemblyError,
> {
    let start = admit_native_start(request)?;
    let profile = match &start {
        AdmittedNativeStart::Fresh => OrdinaryNoToolProfile::validate(request)?,
        AdmittedNativeStart::IdleCompaction(_) => {
            OrdinaryNoToolProfile::validate_idle_compaction(request)?
        }
        AdmittedNativeStart::Regenerate => OrdinaryNoToolProfile::validate_regeneration(request)?,
        AdmittedNativeStart::OutputContinuation => {
            OrdinaryNoToolProfile::validate_output_continuation(request)?
        }
        AdmittedNativeStart::DirectHitl(_) => {
            OrdinaryNoToolProfile::validate_direct_hitl_resume(request)?
        }
        AdmittedNativeStart::DelegatedAuthorization(_) => {
            OrdinaryNoToolProfile::validate_delegated_authorization_resume(request)?
        }
        AdmittedNativeStart::FanoutWake(_) => OrdinaryNoToolProfile::validate_fanout_wake(request)?,
    }
    .with_unattended_grant(command.unattended_grant().cloned());
    let plan = if matches!(&start, AdmittedNativeStart::OutputContinuation) {
        OrdinaryNativeAgentPlan::from_authorized_output_continuation(
            request,
            &profile,
            command,
            attachments,
        )?
    } else {
        OrdinaryNativeAgentPlan::from_authorized(request, &profile, command, attachments)?
    };
    Ok((profile, plan, start))
}

fn admit_native_start(
    request: &AgentExecutionRequest,
) -> Result<AdmittedNativeStart, NativeAgentAssemblyError> {
    let payload = &request.payload;
    // The marker is checked before any other kind, so an idle compaction can
    // never be read as a fresh turn with an empty question.
    if let Some(idle) = super::idle_compaction::IdleCompaction::from_payload(payload)
        .map_err(idle_compaction_admission_error)?
    {
        return Ok(AdmittedNativeStart::IdleCompaction(idle));
    }
    if payload.is_regenerate {
        if has_continuation(request) {
            return Err(NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::UnsupportedCapability,
                "regeneration cannot resume an interrupted native agent",
            ));
        }
        return Ok(AdmittedNativeStart::Regenerate);
    }
    if let Some(wake) =
        super::graph::fanout_wake::FanoutWake::from_payload(payload).map_err(|error| {
            NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                "invalid fanout wake payload",
            )
            .with_cause(error.code(), None)
        })?
    {
        return Ok(AdmittedNativeStart::FanoutWake(wake));
    }
    if !has_continuation(request) {
        return Ok(AdmittedNativeStart::Fresh);
    }
    if payload.truncated_content.is_some() {
        return Ok(AdmittedNativeStart::OutputContinuation);
    }
    // Static leaf selection owns its typed transport even when the original
    // claim-fetched execution input contains existing MCP runtime credentials.
    // Parsing and durable family proof remain separate from that authority.
    if payload
        .meta
        .contains_key(super::graph::static_tool_pause::STATIC_TOOL_RESUME_META_KEY)
    {
        return DirectHitlDecisionSet::from_payload(payload)
            .map(AdmittedNativeStart::DirectHitl)
            .map_err(|error| direct_hitl_admission_error(&error));
    }
    if payload.should_continue
        && !payload.hitl_resume
        && (!payload.mcp_tokens.is_empty() || !payload.user_declined_mcp_servers.is_empty())
    {
        return DirectDelegatedAuthorizationContinuation::from_payload(payload)
            .map(AdmittedNativeStart::DelegatedAuthorization)
            .map_err(|error| direct_hitl_admission_error(&error));
    }
    DirectHitlDecisionSet::from_payload(payload)
        .map(AdmittedNativeStart::DirectHitl)
        .map_err(|error| direct_hitl_admission_error(&error))
}

pub(super) fn has_continuation(request: &AgentExecutionRequest) -> bool {
    let payload = &request.payload;
    payload.should_continue
        || payload.hitl_resume
        || payload
            .meta
            .contains_key(super::graph::fanout_wake::FANOUT_WAKE_META_KEY)
        || payload.hitl_action.is_some()
        || payload.hitl_value.is_some()
        || !payload.hitl_decisions.is_empty()
        || !payload.ignored_mcp_servers.is_empty()
        || !payload.user_declined_mcp_servers.is_empty()
}

pub(super) fn idle_compaction_admission_error(
    error: super::idle_compaction::IdleCompactionError,
) -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidInput,
        "the idle compaction input is malformed",
    )
    .with_cause(error.code(), None)
}

fn direct_hitl_admission_error(error: &DirectHitlError) -> NativeAgentAssemblyError {
    super::direct_hitl::assembly_error(error, "the direct sensitive-tool continuation is malformed")
}

fn pipeline_hitl_admission_error(error: &PipelineResumeError) -> NativeAgentAssemblyError {
    let code = match error.code() {
        PipelineResumeErrorCode::InvalidInput
        | PipelineResumeErrorCode::StaleDecision
        | PipelineResumeErrorCode::CorruptSession => NativeAgentAssemblyErrorCode::InvalidInput,
        // Admission parses a payload; it never resolves a dispatch.
        PipelineResumeErrorCode::UnsupportedCapability
        | PipelineResumeErrorCode::MayHaveStarted => {
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        }
        PipelineResumeErrorCode::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
    };
    NativeAgentAssemblyError::new(code, "the pipeline HITL continuation is malformed")
}

fn tool_snapshot_error(
    error: crate::toolkits::FrozenToolSnapshotError,
) -> NativeAgentAssemblyError {
    let code = match error.code() {
        crate::toolkits::FrozenToolSnapshotErrorCode::InvalidInput => {
            NativeAgentAssemblyErrorCode::InvalidInput
        }
        crate::toolkits::FrozenToolSnapshotErrorCode::ResourceExhausted => {
            NativeAgentAssemblyErrorCode::ResourceExhausted
        }
    };
    NativeAgentAssemblyError::new(code, "the frozen agent tool snapshot is malformed")
}

/// Trusted assembler for one validated, already-authorized request.
///
/// Assembly may construct local/provider/session dependencies but must not
/// start ADK or perform a business effect. Its future must be
/// cancellation-safe and every dependency attempt must be explicitly bounded,
/// because durable Stop or fatal lease loss wins this phase.
#[async_trait]
pub(crate) trait NativeAgentAssembler: Send + Sync + 'static {
    type Completion: NativeAgentCompletionSelector;

    async fn inspect_node_recovery(
        &self,
        _request: &AgentExecutionRequest,
        _command: &AuthorizedNativeCommandBinding,
        _session: ClaimBoundSessionAuthority,
        _lease: Arc<dyn StateWriterLease>,
        _receipt: &super::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    ) -> Result<super::node_recovery_checkpoint::OpenedNodeRecoveryVisit, NativeAgentAssemblyError>
    {
        Err(NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::UnsupportedCapability,
            "node recovery inspection is unavailable",
        ))
    }

    fn sandbox_stop_delivery(
        &self,
    ) -> Option<Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>> {
        None
    }

    async fn inspect_checkpoint(
        &self,
        _request: &AgentExecutionRequest,
        _command: &AuthorizedNativeCommandBinding,
        _session: ClaimBoundSessionAuthority,
        _state_writer_lease: Arc<dyn StateWriterLease>,
    ) -> Result<super::session::ValidatedModelCheckpoint, NativeAgentAssemblyError> {
        Err(NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::UnsupportedCapability,
            "model checkpoint inspection is not supported by this assembler",
        ))
    }

    async fn assemble_checkpoint(
        &self,
        _assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<PendingRecoveredAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        Err(NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::UnsupportedCapability,
            "model checkpoint restoration is not supported by this assembler",
        ))
    }

    async fn assemble_node_checkpoint(
        &self,
        _assembly: AuthorizedNativeAssembly<'_>,
        _authority: &crate::protocol::control::NodeRecoveryAssemblyAuthorization,
    ) -> Result<PendingRecoveredAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        Err(NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::UnsupportedCapability,
            "node checkpoint restoration is unavailable",
        ))
    }

    async fn assemble(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError>;
}

/// Restored Runner with no start method until exact checkpoint authorization.
pub(crate) struct PendingRecoveredAgentInvocation<S> {
    assembled: AssembledNativeAgentInvocation<S>,
    checkpoint: super::session::ValidatedModelCheckpoint,
}

impl<S> PendingRecoveredAgentInvocation<S> {
    #[allow(
        clippy::needless_pass_by_value,
        reason = "Preserve existing ownership and caller contracts."
    )]
    pub(crate) fn authorize_node_lifecycle(
        self,
        authority: crate::protocol::control::NodeRecoveryAssemblyAuthorization,
    ) -> Result<AssembledNativeAgentInvocation<S>, NativeAgentAssemblyError> {
        if !authority.matches(&self.checkpoint) {
            return Err(NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::AuthorizationFailed,
                "the restored node frontier differs from its authorization",
            ));
        }
        Ok(self.assembled)
    }
    pub(crate) fn new(
        assembled: AssembledNativeAgentInvocation<S>,
        checkpoint: super::session::ValidatedModelCheckpoint,
    ) -> Self {
        Self {
            assembled,
            checkpoint,
        }
    }

    pub(crate) fn map_completion<T>(
        self,
        map: impl FnOnce(S) -> T,
    ) -> PendingRecoveredAgentInvocation<T> {
        PendingRecoveredAgentInvocation {
            assembled: self.assembled.map_completion(map),
            checkpoint: self.checkpoint,
        }
    }

    #[allow(clippy::needless_pass_by_value)] // Consume the one-use checkpoint authorization.
    pub(crate) fn authorize_lifecycle(
        self,
        authority: crate::protocol::control::CheckpointAssemblyAuthorization,
    ) -> Result<AssembledNativeAgentInvocation<S>, NativeAgentAssemblyError> {
        if !authority.matches(&self.checkpoint) {
            return Err(NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::AuthorizationFailed,
                "the restored checkpoint differs from its authorization",
            ));
        }
        Ok(self.assembled)
    }

    /// Confirm that post-authorization assembly restores the inspected state.
    /// A changed checkpoint never releases a startable Runner.
    pub(crate) fn authorize(
        self,
        authority: crate::protocol::control::AuthorizedModelCheckpoint,
    ) -> Result<
        (
            AssembledNativeAgentInvocation<S>,
            crate::protocol::control::AuthorizedModelCheckpoint,
        ),
        NativeAgentRuntimeError,
    > {
        if !authority.matches_checkpoint(&self.checkpoint) {
            return Err(NativeAgentRuntimeError::invalid_state());
        }
        Ok((self.assembled, authority))
    }
}

/// Native runner, browser projector and explicit post-EOS result selector.
///
/// This aggregate contains no claim, fence, settlement, or command-bus authority.
pub(crate) struct AssembledNativeAgentInvocation<S> {
    invocation: NativeAgentInvocation,
    // The projector grows with the browser compatibility surface. Heap-own it
    // once so additional node states do not inflate every lifecycle poll frame.
    projector: Box<AgentEventProjector>,
    completion: S,
}

impl<S> AssembledNativeAgentInvocation<S> {
    pub(crate) fn new(
        invocation: NativeAgentInvocation,
        projector: AgentEventProjector,
        completion: S,
    ) -> Self {
        Self {
            invocation,
            projector: Box::new(projector),
            completion,
        }
    }

    /// Replace only the terminal-result selector while preserving the exact
    /// Runner and browser projector assembled for this invocation.
    ///
    /// Runtime routing uses this consuming transform to erase the concrete
    /// direct/pipeline completion type without creating a second execution or
    /// separating completion ownership from its Runner.
    pub(crate) fn map_completion<T>(
        self,
        map: impl FnOnce(S) -> T,
    ) -> AssembledNativeAgentInvocation<T> {
        let Self {
            invocation,
            projector,
            completion,
        } = self;
        AssembledNativeAgentInvocation {
            invocation,
            projector,
            completion: map(completion),
        }
    }

    pub(crate) fn project_start(
        &mut self,
        occurred_at: DateTime<Utc>,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        self.projector.start(occurred_at)
    }

    pub(crate) fn start(
        self,
    ) -> Result<(NativeAgentRun, Box<AgentEventProjector>, S), NativeAgentRuntimeError> {
        let Self {
            invocation,
            projector,
            completion,
        } = self;
        Ok((invocation.start()?, projector, completion))
    }
}

/// Stable, data-free native runtime failure categories.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum NativeAgentRuntimeErrorCode {
    InvalidState,
    StartFailed,
    EventFailed,
}

impl NativeAgentRuntimeErrorCode {
    #[must_use]
    pub(crate) const fn as_str(self) -> &'static str {
        match self {
            Self::InvalidState => "native_agent.invalid_state",
            Self::StartFailed => "native_agent.start_failed",
            Self::EventFailed => "native_agent.event_failed",
        }
    }
}

/// Redacted ADK execution failure.
///
/// The upstream value is retained for typed classification but is not
/// exposed through `Debug`, `Display`, or `Error::source`: provider, tool, and
/// request data can occur inside an ADK error chain. Only its static code is
/// available to the lifecycle's operator log.
pub(crate) struct NativeAgentRuntimeError {
    code: NativeAgentRuntimeErrorCode,
    upstream: Option<Box<AdkError>>,
    diagnostic: Option<String>,
}

impl NativeAgentRuntimeError {
    fn invalid_state() -> Self {
        Self {
            code: NativeAgentRuntimeErrorCode::InvalidState,
            diagnostic: crate::diagnostics::failure::capture(),
            upstream: None,
        }
    }

    pub(crate) fn invalid_state_for_lifecycle() -> Self {
        Self::invalid_state()
    }

    fn start_failed(error: AdkError) -> Self {
        Self {
            code: NativeAgentRuntimeErrorCode::StartFailed,
            diagnostic: crate::diagnostics::failure::capture(),
            upstream: Some(Box::new(error)),
        }
    }

    fn start_deferred() -> Self {
        Self {
            code: NativeAgentRuntimeErrorCode::StartFailed,
            diagnostic: crate::diagnostics::failure::capture(),
            upstream: None,
        }
    }

    fn event_failed(error: AdkError) -> Self {
        Self {
            code: NativeAgentRuntimeErrorCode::EventFailed,
            diagnostic: crate::diagnostics::failure::capture(),
            upstream: Some(Box::new(error)),
        }
    }

    #[must_use]
    pub(crate) const fn code(&self) -> NativeAgentRuntimeErrorCode {
        self.code
    }

    pub(crate) fn diagnostic_detail(&self) -> &str {
        self.diagnostic
            .as_deref()
            .unwrap_or(crate::diagnostics::failure::NOT_CAPTURED)
    }

    pub(crate) fn failure_message(&self) -> Option<String> {
        super::model_checkpoint::output::failure_reason(self.upstream.as_deref()?)
            .map(|reason| reason.to_string())
    }

    pub(crate) fn upstream_code(&self) -> Option<&'static str> {
        self.upstream.as_ref().map(|error| error.code)
    }

    /// Whether the run's agent stopped at its step limit (ADK max
    /// iterations).
    pub(crate) fn step_limit_reached(&self) -> bool {
        self.upstream
            .as_deref()
            .is_some_and(elitea_agent_runtime::step_limit::reached)
    }

    /// Whether a fixed Parallel node refused an input or result past its
    /// resource bound (PM-3). Reads only our own typed graph failure in the
    /// source chain, never a provider message.
    pub(crate) fn parallel_resource_exhausted(&self) -> bool {
        let mut source = self
            .upstream
            .as_deref()
            .map(|error| error as &(dyn std::error::Error + 'static));
        for _ in 0..16 {
            let Some(current) = source else {
                return false;
            };
            if let Some(adk_rust::graph::GraphError::NodeExecutionFailed { message, .. }) =
                current.downcast_ref()
            {
                return super::graph::is_parallel_resource_exhausted(message);
            }
            source = current.source();
        }
        false
    }

    /// The upstream failure's message, for test assertions and diagnostics.
    #[cfg(test)]
    pub(crate) fn upstream_message_for_tests(&self) -> Option<&str> {
        self.upstream.as_ref().map(|error| error.message.as_str())
    }

    /// The sanitized delegated-authorization requirement this failure carries,
    /// when it is a remote server's `401` challenge rather than a fault (#982).
    ///
    /// THE ONE THING READ OUT OF `upstream`, and why it is safe to read.
    /// The field is deliberately opaque — an ADK error chain can carry
    /// provider, tool and request data, which is why it reaches neither
    /// `Debug` nor `Display`. The requirement is not part of that chain: it is
    /// a structure the toolkit BUILT (toolkit name, endpoint,
    /// resource-metadata URL) and validated before attaching, with no token
    /// and no response body in it. Extracting it is what lets the turn say
    /// WHICH connection is asking instead of ending as an anonymous failure.
    ///
    /// The MCP toolset is dialled LAZILY, so a challenge arrives here — on the
    /// event stream — and not at assembly, which completes normally. Measured
    /// on the standalone stack: `agent_native_assembly_completed` followed
    /// 51ms later by `native agent event stream failed`.
    pub(crate) fn delegated_authorization(&self) -> Option<DelegatedAuthorizationRequirement> {
        crate::toolkits::delegated_authorization_requirement(self.upstream.as_deref()?)
    }
}

impl fmt::Debug for NativeAgentRuntimeError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("NativeAgentRuntimeError")
            .field("code", &self.code)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for NativeAgentRuntimeError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self.code {
            NativeAgentRuntimeErrorCode::InvalidState => {
                "the native agent runner is not available for one exclusive invocation"
            }
            NativeAgentRuntimeErrorCode::StartFailed => "the native agent runtime could not start",
            NativeAgentRuntimeErrorCode::EventFailed => "the native agent event stream failed",
        })
    }
}

impl std::error::Error for NativeAgentRuntimeError {}

/// Fully assembled, not-yet-started single-use ADK invocation.
///
/// Production construction stays closed until the authorized application/ad-hoc
/// assembler lands. The Runner is transferred by value and must have no
/// existing active run; the future assembler must create a new Runner for each
/// authorized invocation.
pub(crate) struct NativeAgentInvocation {
    runner: Runner,
    user_id: UserId,
    session_id: SessionId,
    user_content: Content,
    run_config: Option<adk_rust::RunConfig>,
    fanout_stop: Option<Arc<crate::agents::graph::fanout_control::FanoutCancellation>>,
}

impl NativeAgentInvocation {
    /// Seal one freshly assembled Runner with its exact typed session input.
    ///
    /// This constructor is crate-private and accepts no claim, fence, output,
    /// settlement, or command-bus authority. The authorized assembly layer keeps the
    /// resulting value inseparable from its projector and result selector.
    pub(crate) fn new(
        runner: Runner,
        user_id: UserId,
        session_id: SessionId,
        user_content: Content,
    ) -> Self {
        Self {
            runner,
            user_id,
            session_id,
            user_content,
            run_config: None,
            fanout_stop: None,
        }
    }

    /// The fan-out latch of this run's graph: a durable Stop fires it with the
    /// cooperative ADK stop, so running fan-out children stop at once (FU-064).
    #[must_use]
    pub(crate) fn with_fanout_stop(
        mut self,
        latch: Arc<crate::agents::graph::fanout_control::FanoutCancellation>,
    ) -> Self {
        self.fanout_stop = Some(latch);
        self
    }

    /// Seal a fresh invocation with an explicit bounded ADK run policy.
    pub(crate) fn new_with_run_config(
        runner: Runner,
        user_id: UserId,
        session_id: SessionId,
        user_content: Content,
        run_config: adk_rust::RunConfig,
    ) -> Self {
        Self {
            runner,
            user_id,
            session_id,
            user_content,
            run_config: Some(run_config),
            fanout_stop: None,
        }
    }

    /// Seal a direct-HITL replay prepared from one persisted call.
    pub(crate) fn new_direct_hitl(
        runner: Runner,
        user_id: UserId,
        session_id: SessionId,
        replay: DirectHitlRunInput,
    ) -> Self {
        let (user_content, run_config) = replay.into_parts();
        Self {
            runner,
            user_id,
            session_id,
            user_content,
            run_config: Some(run_config),
            fanout_stop: None,
        }
    }

    /// Start exactly one run and seal its interruption scope with its stream.
    ///
    /// Exact ADK-Rust 2.0.0 constructs the `EventStream` on its first poll and
    /// defers session I/O and agent execution into that stream. This boundary
    /// deliberately polls once and rejects any deferred start so it can never
    /// retain the one-shot submission permit across an unbounded await.
    ///
    /// # Errors
    ///
    /// Fails closed if the supplied Runner already owns an active run or ADK
    /// cannot create the event stream.
    pub(crate) fn start(self) -> Result<NativeAgentRun, NativeAgentRuntimeError> {
        if !self.runner.active_runs().is_empty() {
            return Err(NativeAgentRuntimeError::invalid_state());
        }
        // A resume starts a run with a new user event (the decision marker)
        // after the paused call, and the replay adapters need that call in
        // the request; `replay_history` closes abandoned calls itself.
        let runner = self
            .runner
            .with_session_event_refresh(true)
            .with_unanswered_tool_calls_kept(true);
        let app_name = runner.app_name().to_owned();
        let user_id = self.user_id.to_string();
        let session_id = self.session_id.to_string();
        // Exact ADK-Rust 2.0.0 registers the run and constructs EventStream on
        // its first poll; session lookup and agent work live inside that stream.
        // Refuse a future version that moves I/O into this authority-consuming
        // boundary instead of allowing an unbounded, non-interruptible start.
        let events = runner
            .run_with_config(
                self.user_id,
                self.session_id,
                self.user_content,
                self.run_config,
            )
            .now_or_never()
            .ok_or_else(NativeAgentRuntimeError::start_deferred)?
            .map_err(NativeAgentRuntimeError::start_failed)?;
        Ok(NativeAgentRun {
            runner,
            events,
            app_name,
            user_id,
            session_id,
            complete: false,
            fanout_stop: self.fanout_stop,
        })
    }
}

/// One exact active ADK invocation and its only cancellation scope.
///
/// The raw `Runner` and `EventStream` are never returned separately. The owner may
/// drop a pending `next_event` future when a lease transition wins a `select!`;
/// that cancels only the wait, not the stream. It can then request Stop on this
/// same value and continue draining to end-of-stream.
pub(crate) struct NativeAgentRun {
    runner: Runner,
    events: EventStream,
    app_name: String,
    user_id: String,
    session_id: String,
    complete: bool,
    fanout_stop: Option<Arc<crate::agents::graph::fanout_control::FanoutCancellation>>,
}

impl NativeAgentRun {
    /// Poll one ADK semantic event. End-of-stream is not by itself a terminal
    /// business outcome; the execution coordinator combines it with its
    /// separately latched Stop, deadline, lease, and projected-result state.
    ///
    /// # Errors
    ///
    /// Returns a redacted failure for an upstream stream error or reuse after
    /// the stream has already completed.
    pub(crate) async fn next_event(&mut self) -> Result<Option<Event>, NativeAgentRuntimeError> {
        if self.complete {
            return Err(NativeAgentRuntimeError::invalid_state());
        }
        match self.events.next().await {
            Some(Ok(event)) => {
                // ADR-0058 E8.9: tool calls by tool class and outcome class.
                crate::metrics::observe_tool_results(&event);
                Ok(Some(event))
            }
            Some(Err(error)) => {
                self.complete = true;
                Err(NativeAgentRuntimeError::event_failed(error))
            }
            None => {
                self.complete = true;
                Ok(None)
            }
        }
    }

    /// Cooperatively stop only this single-use Runner's exact identity.
    ///
    /// The worker process drain path never calls this method; only an admitted
    /// execution's durable Stop/output winner may do so.
    #[must_use]
    pub(crate) fn request_stop(&self) -> bool {
        if self.complete {
            return false;
        }
        // A fan-out stops admitting and cancels its running children; they
        // settle as cancelled, never as a business outcome.
        if let Some(latch) = &self.fanout_stop {
            latch.cancel();
        }
        self.runner
            .interrupt_identity(&self.app_name, &self.user_id, &self.session_id)
    }
}

impl Drop for NativeAgentRun {
    fn drop(&mut self) {
        if !self.complete {
            let _ignored =
                self.runner
                    .interrupt_identity(&self.app_name, &self.user_id, &self.session_id);
        }
    }
}

#[cfg(test)]
mod error_redaction_tests {
    use super::*;

    #[test]
    fn runtime_failure_exposes_only_static_upstream_code() {
        for wrap in [
            NativeAgentRuntimeError::start_failed,
            NativeAgentRuntimeError::event_failed,
        ] {
            let upstream = AdkError::new(
                adk_rust::ErrorComponent::Model,
                adk_rust::ErrorCategory::Unavailable,
                "model_gateway.provider_error",
                "private provider body with credentials",
            );
            let error = wrap(upstream);
            assert_eq!(error.upstream_code(), Some("model_gateway.provider_error"));
            assert!(!format!("{error} {error:?}").contains("private provider"));
            assert!(std::error::Error::source(&error).is_none());
        }
        assert_eq!(
            NativeAgentRuntimeError::invalid_state().upstream_code(),
            None
        );
        assert_eq!(
            NativeAgentRuntimeError::start_deferred().upstream_code(),
            None
        );
    }

    /// PM-3: a fixed Parallel resource-bound refusal, wrapped by the node that
    /// ran it and by the graph agent, is recognised; any other node failure is not.
    #[test]
    fn a_parallel_resource_refusal_is_recognised_through_its_wrapping() {
        let failure = |inner: &str| {
            NativeAgentRuntimeError::event_failed(AdkError::from(
                adk_rust::graph::GraphError::NodeExecutionFailed {
                    node: "gather".to_owned(),
                    message: format!("Node 'ask' execution failed: {inner}"),
                },
            ))
        };
        assert!(
            failure("graph.parallel.resource_exhausted: the mapped input of LLM branch \"ask\" exceeds its 512 KiB bound")
                .parallel_resource_exhausted()
        );
        assert!(
            failure("graph.parallel.input_resource_exhausted: the parallel business snapshot exceeds its resource bound")
                .parallel_resource_exhausted()
        );
        assert!(!failure("the pipeline LLM node failed").parallel_resource_exhausted());
        assert!(!NativeAgentRuntimeError::invalid_state().parallel_resource_exhausted());
    }
}

#[cfg(test)]
mod static_transport_tests {
    use super::super::assembly_tests::ordinary_request;
    use super::super::request::AgentExecutionKind;
    use super::*;
    use serde_json::json;

    #[test]
    fn exact_static_selection_precedes_existing_mcp_authorization_inference() {
        let mut request = ordinary_request(AgentExecutionKind::Adhoc);
        request.payload.should_continue = true;
        request.payload.meta.insert(
            super::super::graph::static_tool_pause::STATIC_TOOL_RESUME_META_KEY.to_owned(),
            json!({"revision":1,"decisions":[{
                "pause_id":format!("pipeline-static:sha256:{}","a".repeat(64)),
                "child_thread_id":"child-root","tool_call_id":"original-call",
                "action":"continue","value":"continue"}]}),
        );
        request.payload.mcp_tokens.insert(
            "https://mcp.example.invalid/v1".to_owned(),
            json!({"source":"claim-owned-fixture"}),
        );
        let original_authority = request.payload.mcp_tokens.clone();
        assert!(matches!(
            admit_native_start(&request).unwrap(),
            AdmittedNativeStart::DirectHitl(_)
        ));
        assert_eq!(request.payload.mcp_tokens, original_authority);
        request.payload.hitl_resume = true;
        assert!(admit_native_start(&request).is_err());
    }

    #[test]
    fn fanout_wake_admit_validate_and_writes_own_question() {
        let valid_wake = json!({
            "schema": super::super::graph::fanout_wake::FANOUT_WAKE_SCHEMA,
            "response_message_id": "00000000-0000-0000-0000-000000000123",
            "decision_revision": 2,
            "parked_execution_id": "a".repeat(32),
            "parked_generation": 1
        });
        let make_request = || {
            let mut request = ordinary_request(AgentExecutionKind::Adhoc);
            request.payload.user_input = super::super::request::UserInput::Text(String::new());
            request.payload.meta.insert(
                super::super::graph::fanout_wake::FANOUT_WAKE_META_KEY.to_owned(),
                valid_wake.clone(),
            );
            request
        };
        let request = make_request();
        assert!(has_continuation(&request));
        assert!(matches!(
            admit_native_start(&request).expect("valid fanout wake"),
            AdmittedNativeStart::FanoutWake(_)
        ));
        super::super::assembly::OrdinaryNoToolProfile::validate_fanout_wake(&request)
            .expect("validate_fanout_wake accepts clean wake");
        assert!(!super::super::session::writes_own_question(
            &request, false, None
        ));

        // Non-empty user_input is rejected.
        let mut with_input = make_request();
        with_input.payload.user_input =
            super::super::request::UserInput::Text("injected prompt".to_owned());
        assert!(admit_native_start(&with_input).is_err());

        // Conflicting continuation flags are rejected.
        let mut with_hitl = make_request();
        with_hitl.payload.hitl_resume = true;
        assert!(admit_native_start(&with_hitl).is_err());
        let mut with_continue = make_request();
        with_continue.payload.should_continue = true;
        assert!(admit_native_start(&with_continue).is_err());

        // Malformed marker is rejected.
        let mut malformed = request;
        malformed.payload.meta.insert(
            super::super::graph::fanout_wake::FANOUT_WAKE_META_KEY.to_owned(),
            json!({"schema": "wrong", "decision_revision": 0}),
        );
        assert!(admit_native_start(&malformed).is_err());
    }
}
