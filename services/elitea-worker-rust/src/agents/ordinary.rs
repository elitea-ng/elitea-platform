//! Authorized ordinary application/ad-hoc ADK assembly.
//!
//! This boundary joins the already validated request, one-use runtime-context
//! redemption, the existing Main OpenAI-compatible endpoint and one fresh ADK
//! session. Application and ad-hoc differ only in their admitted frozen input;
//! claim, lease, output, settlement and command-bus ownership stay in the shared
//! execution lifecycle.

#![allow(dead_code)] // Capability registration remains intentionally disabled.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;

use async_trait::async_trait;
use tracing::Instrument as _;

use super::application_tools::{
    ApplicationToolDependencies, materialize_application_toolset, skipped_application_children,
};
use super::assembly::{OrdinaryModelProvider, OrdinaryNoToolProfile, ReasoningEffort};
use super::events::ToolkitAttributionCatalog;
use super::internal_tools::ASK_USER_TOOLSET_NAME;
use super::internal_tools::BuilderToolAuthority;
use super::runtime::{
    AdmittedNativeStart, AssembledNativeAgentInvocation, AuthorizedNativeAssembly,
    NativeAgentAssembler, NativeAgentAssemblyError, NativeAgentAssemblyErrorCode,
    RedeemedOrdinaryNativeAssembly,
};
use super::sensitive_tools::{
    SensitiveToolCatalog, call_targets, policy_for_guardrails, sensitive_tools_for_kind,
};
use super::session::{
    ApplicationRuntimeProjection, NativeSessionBackend, NativeToolExecutionMode,
    OrdinaryAgentCompletion, OrdinaryRuntimeBindings,
    assemble_delegated_authorization_resume_with_sessions,
    assemble_direct_hitl_resume_with_sessions_and_applications,
    assemble_ordinary_native_with_sessions_and_runtime_catalogs,
};
use super::tool_namespacing::RenamedTool;
use crate::indexing::IndexIngestRuntime;
use crate::indexing::tools::{
    ClaimIndexToolHost, LazyStepbackModel, StepbackBinder, StepbackBinding,
};
use crate::metrics::ToolClass;
use crate::protocol::control::ClaimBoundRuntimeContextAuthority;
use crate::state::SessionLimits;
use crate::toolkits::{
    AdkHttpMcpConnector, AdmittedToolSnapshot, ArtifactToolAuthority, FrozenToolKind,
    IndexToolAuthority, IndexToolSupport, IndexToolsWithheld, LeftOutToolkit, McpConnector,
    McpMaterializationError, McpMaterializationErrorCode, ToolAdmissionPolicy, ToolBindingError,
    ToolsetMaterializationError, ToolsetMaterializationErrorCode, bind_frozen_toolsets,
    freeze_toolsets, materialize_configured_toolsets_reporting_refusals_governed,
    materialize_governed_mcp_toolsets, materialize_mcp_toolsets_with_tokens_and_authorization,
};
use crate::transport::credential_redeemer::governed_client;
use crate::transport::model_facade::{
    BoundModelFacade, ModelAdapterKind, ModelFacade, ModelFacadeError, ModelInvocation,
    ModelReasoningEffort,
};
use crate::transport::model_text::ModelCallBudget;
use crate::transport::office_host::{ClaimOfficeHost, OfficeRuntime};
use crate::transport::platform_client::PlatformClient;
use crate::transport::platform_writer::ClaimPlatformWriter;
use crate::transport::runtime_context::ClaimScopedEliteaContext;
use elitea_agent_runtime::host::PlatformWriter;
use elitea_agent_runtime::tool_deferral::DeferralSettings;
use elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl;
use elitea_agent_runtime::toolkits::governed::GovernedOperationClient;
use elitea_agent_runtime::toolkits::{
    CodeSandboxAuthority, DataAnalysisAuthority, ImageGenerationAuthority,
};
use sqlx::PgPool;

mod console_assistant;

/// Shared ordinary application/ad-hoc assembler used after `AUTHORIZED_NOW`.
///
/// Both clients own reusable shared HTTP/2 channels whose total concurrency is
/// bounded by invocation admission. Invocation credentials, provider state,
/// session state and completion capture remain one-use values.
pub(crate) struct OrdinaryNativeAgentAssembler {
    sandbox: Option<Arc<super::graph::CodeRuntimeFactory>>,
    platform: Arc<PlatformClient>,
    model_facade: Arc<ModelFacade>,
    tool_policy: Arc<ToolAdmissionPolicy>,
    mcp_connector: Arc<dyn McpConnector>,
    sessions: NativeSessionBackend,
    /// The vector client and embeddings route the index tools act over
    /// (ADR-0030 I1); `None` on a deployment without a `vector_target`,
    /// where the indexing families carry no index tools.
    index_runtime: Option<Arc<IndexIngestRuntime>>,
    /// Completions one claim's toolkits may make in total (step-back tools,
    /// the Office host's prompts), `toolkit_model_call_cap` in the runtime
    /// config.
    toolkit_model_call_cap: u32,
    /// The `image_generation` internal tool's model (#1969); `None` withholds
    /// the tool.
    image_generation_model: Option<String>,
    /// The platform object client the Office families (`pptx`, `docx`, `xlsx`) read and write
    /// documents with (ADR-0032); `None` leaves them out as unsupported.
    office_runtime: Option<Arc<OfficeRuntime>>,
    /// The web families' egress allowlist and fetch origin (#1238); `None`
    /// leaves `web` and `host_intel` toolkits refusing every call.
    web_runtime: Option<Arc<crate::transport::metering::WebRuntime>>,
    /// The cloud executor (ADR-0034): `None` on a worker that cannot run a
    /// handed-off thread's turn, which then fails such a turn.
    workspace_runs: Option<Arc<crate::workspace_run::turn::WorkspaceRunFactory>>,
    /// The cloud browser's sessions (ADR-0049): `None` leaves every browser
    /// tool answering `browser_unavailable`.
    browser_sessions: Option<Arc<crate::browser_run::BrowserSessions>>,
    /// 5e-4: worker-wide 32-permit DB connection semaphore shared across
    /// saved pipeline tools called by ordinary agents.
    db_worker_semaphore: Arc<tokio::sync::Semaphore>,
}

/// Shared provider/session dependencies; constructing them never starts Runner.
struct OrdinaryRunnerInputs {
    model: BoundModelFacade,
    plan: super::session::OrdinaryNativeAgentPlan,
    runtime: OrdinaryRuntimeBindings,
    mode: NativeToolExecutionMode,
    sessions: Arc<dyn adk_rust::session::SessionService>,
    start: AdmittedNativeStart,
    /// The hydrated workspace of a cloud-executor turn.
    workspace: Option<Arc<crate::workspace_run::turn::WorkspaceTurn>>,
    /// The run's cloud browser session (ADR-0049), ended with the run.
    browser: Option<Arc<dyn elitea_agent_runtime::toolkits::BrowserSession>>,
}

impl OrdinaryNativeAgentAssembler {
    pub(crate) fn with_sandbox(
        mut self,
        sandbox: Option<Arc<super::graph::CodeRuntimeFactory>>,
    ) -> Self {
        self.sandbox = sandbox;
        self
    }

    #[must_use]
    pub(crate) fn new(
        platform: Arc<PlatformClient>,
        model_facade: Arc<ModelFacade>,
        tool_policy: Arc<ToolAdmissionPolicy>,
    ) -> Self {
        Self {
            sandbox: None,
            platform,
            model_facade,
            tool_policy,
            mcp_connector: Arc::new(AdkHttpMcpConnector::new()),
            sessions: NativeSessionBackend::invocation_local(),
            index_runtime: None,
            toolkit_model_call_cap: crate::transport::model_text::DEFAULT_TOOLKIT_MODEL_CALLS,
            image_generation_model: None,
            office_runtime: None,
            web_runtime: None,
            workspace_runs: None,
            browser_sessions: None,
            db_worker_semaphore:
                elitea_agent_runtime::toolkits::DbConnectionLimits::default_worker_semaphore(),
        }
    }

    /// Lend the cloud browser's sessions (ADR-0049).
    #[must_use]
    pub(crate) fn with_browser_sessions(
        mut self,
        browser_sessions: Option<Arc<crate::browser_run::BrowserSessions>>,
    ) -> Self {
        self.browser_sessions = browser_sessions;
        self
    }

    /// SEC-5E4-04: share the worker-wide 32-permit DB connection semaphore across
    /// ordinary-agent and pipeline assemblers.
    #[must_use]
    pub(crate) fn with_db_worker_semaphore(
        mut self,
        semaphore: Arc<tokio::sync::Semaphore>,
    ) -> Self {
        self.db_worker_semaphore = semaphore;
        self
    }

    /// Lend the cloud executor's workspace runs (ADR-0034).
    #[must_use]
    pub(crate) fn with_workspace_runs(
        mut self,
        workspace_runs: Option<Arc<crate::workspace_run::turn::WorkspaceRunFactory>>,
    ) -> Self {
        self.workspace_runs = workspace_runs;
        self
    }

    /// Lend the Office runtime, so an Office toolkit reads and writes its
    /// documents under the claim's credential (ADR-0032 P3).
    #[must_use]
    pub(crate) fn with_office_runtime(
        mut self,
        office_runtime: Option<Arc<OfficeRuntime>>,
    ) -> Self {
        self.office_runtime = office_runtime;
        self
    }

    /// Lend the web families' runtime (#1238).
    #[must_use]
    pub(crate) fn with_web_runtime(
        mut self,
        web_runtime: Option<Arc<crate::transport::metering::WebRuntime>>,
    ) -> Self {
        self.web_runtime = web_runtime;
        self
    }

    /// The image model the `image_generation` internal tool uses (#1969).
    #[must_use]
    pub(crate) fn with_image_generation_model(mut self, model: Option<String>) -> Self {
        self.image_generation_model = model;
        self
    }

    /// The completions one claim's toolkits may make in total.
    #[must_use]
    pub(crate) fn with_toolkit_model_call_cap(mut self, cap: u32) -> Self {
        self.toolkit_model_call_cap = cap;
        self
    }

    /// Lend the indexing runtime, so the indexing families serve the index
    /// tools under the claim's vector token (ADR-0030 I1).
    #[must_use]
    pub(crate) fn with_index_runtime(
        mut self,
        index_runtime: Option<Arc<IndexIngestRuntime>>,
    ) -> Self {
        self.index_runtime = index_runtime;
        self
    }

    /// Select claim-fenced `PostgreSQL` session persistence for the common Runner.
    ///
    /// Production construction remains closed until worker bootstrap supplies
    /// the authorized `agentstate` pool and the capability is registered.
    #[must_use]
    pub(crate) fn with_postgres_sessions(mut self, pool: PgPool, limits: SessionLimits) -> Self {
        self.sessions = NativeSessionBackend::postgres(pool, limits);
        self
    }

    #[must_use]
    pub(crate) fn with_checkpoint_limits(
        mut self,
        checkpoint_limits: crate::state::CheckpointLimits,
    ) -> Self {
        self.sessions = self.sessions.with_checkpoint_limits(checkpoint_limits);
        self
    }

    /// Lend the content client whose claim-fenced routes carry the fan-out
    /// decision ledger for Ordinary/Orchestrator roots running fan-out pipelines.
    #[must_use]
    pub(crate) fn with_fanout_decisions(
        mut self,
        client: Arc<crate::transport::InputContentClient>,
    ) -> Self {
        self.sessions = self.sessions.with_fanout_decisions(client);
        self
    }

    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_fanout_decisions_for_tests(
        mut self,
        source: Arc<dyn elitea_agent_runtime::graph::fanout::runner::DecisionSource>,
    ) -> Self {
        self.sessions = self.sessions.with_fanout_decisions_for_tests(source);
        self
    }

    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_sessions(
        mut self,
        sessions: Arc<dyn adk_rust::session::SessionService>,
    ) -> Self {
        self.sessions = NativeSessionBackend::injected(sessions);
        self
    }

    #[must_use]
    pub(crate) fn with_mcp_connector(mut self, connector: Arc<dyn McpConnector>) -> Self {
        self.mcp_connector = connector;
        self
    }

    async fn assemble_redeemed(
        &self,
        redeemed: RedeemedOrdinaryNativeAssembly<'_>,
        tool_policy: Arc<ToolAdmissionPolicy>,
    ) -> Result<
        AssembledNativeAgentInvocation<OrdinaryAgentCompletion<BoundModelFacade>>,
        NativeAgentAssemblyError,
    > {
        let OrdinaryRunnerInputs {
            model,
            plan,
            runtime,
            mode: fresh_execution_mode,
            sessions,
            start,
            workspace,
            browser,
        } = Box::pin(self.prepare_runner_inputs(redeemed, tool_policy, false)).await?;
        let assembled = match start {
            AdmittedNativeStart::IdleCompaction(_) => {
                tracing::Span::current().record("tool_execution_mode", "idle_compaction");
                super::session::assemble_idle_compaction(model, plan, runtime, sessions).await
            }
            AdmittedNativeStart::Fresh
            | AdmittedNativeStart::Regenerate
            | AdmittedNativeStart::OutputContinuation => {
                tracing::Span::current().record(
                    "tool_execution_mode",
                    match fresh_execution_mode {
                        NativeToolExecutionMode::Sequential => "sequential",
                        NativeToolExecutionMode::ParallelApplications => "parallel_applications",
                    },
                );
                assemble_ordinary_native_with_sessions_and_runtime_catalogs(
                    model,
                    plan,
                    runtime,
                    fresh_execution_mode,
                    sessions,
                )
                .await
            }
            AdmittedNativeStart::DirectHitl(decision) => {
                tracing::Span::current().record("tool_execution_mode", "direct_hitl_resume");
                assemble_direct_hitl_resume_with_sessions_and_applications(
                    model, plan, runtime, decision, sessions,
                )
                .await
            }
            AdmittedNativeStart::DelegatedAuthorization(continuation) => {
                tracing::Span::current()
                    .record("tool_execution_mode", "delegated_authorization_resume");
                assemble_delegated_authorization_resume_with_sessions(
                    model,
                    plan,
                    runtime,
                    continuation,
                    sessions,
                )
                .await
            }
            AdmittedNativeStart::FanoutWake(wake) => {
                tracing::Span::current().record("tool_execution_mode", "fanout_wake_resume");
                super::session::assemble_fanout_wake_resume_with_sessions_and_applications(
                    model, plan, runtime, wake, sessions,
                )
                .await
            }
        }?;
        Ok(assembled.map_completion(|completion| {
            completion.with_workspace(workspace).with_browser(browser)
        }))
    }

    #[allow(
        clippy::too_many_lines,
        reason = "one ordered owner of the claim, the workspace, the tools and the model"
    )]
    async fn prepare_runner_inputs(
        &self,
        redeemed: RedeemedOrdinaryNativeAssembly<'_>,
        tool_policy: Arc<ToolAdmissionPolicy>,
        checkpoint_recovery: bool,
    ) -> Result<OrdinaryRunnerInputs, NativeAgentAssemblyError> {
        let RedeemedOrdinaryNativeAssembly {
            current_attachments,
            attachment_read_tokens,
            attachment_library,
            sandbox_authority,
            profile,
            mut plan,
            toolsets: tool_snapshot,
            start,
            mcp_tokens,
            context: claim_context,
            runtime_context,
            session: session_authority,
            state_writer_lease,
            orchestrator,
            root_budget,
        } = redeemed;
        // Client contract 1.27: the claim's live lease also fences the
        // steering queue of this turn (and ordinary subagents/saved agents).
        let steering_lease = Arc::clone(&state_writer_lease);
        let steering = state_writer_lease.steering_source();
        let orchestrator_enabled_hint = orchestrator.as_ref().is_some_and(|cfg| cfg.enabled);
        let may_invoke_fanout = orchestrator_enabled_hint
            || matches!(&start, AdmittedNativeStart::FanoutWake(_))
            || tool_snapshot
                .iter()
                .any(|reference| reference.kind() == FrozenToolKind::Application);
        let (sessions, model_scopes, event_source, root_fanout) = self
            .sessions
            .open_with_model_scopes_and_fanout(
                session_authority,
                state_writer_lease,
                &plan,
                may_invoke_fanout,
            )
            .await?;
        let model_scopes = if checkpoint_recovery {
            model_scopes.with_pending_model_recovery()
        } else {
            model_scopes
        };
        let context = Arc::new(claim_context);
        let runtime_context = Arc::new(runtime_context);
        // A turn of the console assistant (ADR-0064 section 4): chosen by the
        // field Main served on this claim, never by the stored agent. It binds
        // the two console tools and no other source, and it is the only branch
        // that does; everything below is the ordinary turn.
        if let console_assistant::TurnMode::ConsoleAssistant(grant) =
            console_assistant::turn_mode(&context)
        {
            if context.workspace().is_some() || context.browser().is_some() {
                return Err(console_assistant::refuse_other_sources());
            }
            let runtime = self
                .console_assistant_runtime(grant, &context, &tool_policy)?
                .with_event_source(event_source);
            let output_continuation = matches!(&start, AdmittedNativeStart::OutputContinuation);
            let model = self.bind_model(
                &profile,
                &runtime.instruction_suffix(profile.instructions()),
                context.as_ref(),
                output_continuation,
                &tool_policy,
                // The console assistant's two tools are sent in full.
                None,
            )?;
            tracing::Span::current().record("stage", "runner");
            return Ok(OrdinaryRunnerInputs {
                model,
                plan,
                runtime,
                mode: NativeToolExecutionMode::Sequential,
                sessions,
                start,
                workspace: None,
                browser: None,
            });
        }
        // ADR-0080: Main answers the calls of the tools the model finds.
        let tool_policy = super::discovery_clearance::attach(
            tool_policy,
            &self.platform,
            &runtime_context,
            orchestrator.as_deref(),
            &tool_snapshot,
        );
        // ADR-0044 Amendment 1: the root's own toolkits are limited to what
        // the run principal may use.
        let tool_snapshot =
            super::application_tools::principal_bounded_snapshot(&runtime_context, tool_snapshot);
        // ADR-0034: a cloud turn of a handed-off thread hydrates its workspace
        // before anything else is bound, and is refused where it cannot run.
        let workspace = match context.workspace() {
            None => None,
            Some(field) => {
                // A recovered checkpoint believes tool calls ran in a sandbox
                // that no longer exists; it is not resumed.
                if checkpoint_recovery {
                    return Err(super::workspace::workspace_run_unavailable());
                }
                let runs = self
                    .workspace_runs
                    .as_ref()
                    .ok_or_else(super::workspace::workspace_run_unavailable)?;
                let claim = runtime_context.workspace_claim(&field.thread, field.epoch);
                Some(
                    runs.begin(
                        field,
                        claim,
                        context.execution_id(),
                        runs.grants(sandbox_authority.clone()),
                    )
                    .await
                    .map_err(|error| super::workspace::hydrate_error(&error))?,
                )
            }
        };
        // The Attachments module (`attachments`): the same tools as an
        // overview turn gets, bound on every turn and reaching every stored
        // file of the conversation, not only this message's.
        let attachment_library = if profile.internal_tools().attachments_enabled() {
            let library = attachment_library.unwrap_or_else(|| {
                Arc::new(super::attachment_tools::AttachmentLibrary::new(
                    Vec::new(),
                    attachment_read_tokens,
                ))
            });
            library.attach_source(
                Arc::new(super::attachments::ClaimAttachmentSource::new(
                    Arc::clone(&self.platform),
                    Arc::clone(&runtime_context),
                    current_attachments.clone(),
                )),
                &current_attachments,
            );
            Some(library)
        } else {
            attachment_library
        };
        // FU-353 D1(a): nested attachments are gated by the caller ceiling:
        // saved roots require `attachments_enabled()`; ad-hoc roots inherit
        // from the conversation without mutating the root's own toolset.
        let nested_attachment_library = if profile.internal_tools().attachments_enabled() {
            attachment_library.clone()
        } else if profile.kind() == super::request::AgentExecutionKind::Adhoc {
            let library = Arc::new(super::attachment_tools::AttachmentLibrary::new(
                Vec::new(),
                attachment_read_tokens,
            ));
            library.attach_source(
                Arc::new(super::attachments::ClaimAttachmentSource::new(
                    Arc::clone(&self.platform),
                    Arc::clone(&runtime_context),
                    current_attachments.clone(),
                )),
                &current_attachments,
            );
            Some(library)
        } else {
            None
        };
        // FU-353-05: record untrusted-read taint whenever root or nested
        // agents read or search conversation attachments.
        if let Some(library) = attachment_library.as_ref() {
            library.attach_untrusted(Arc::clone(tool_policy.content_controls().untrusted()));
        }
        if let Some(library) = nested_attachment_library.as_ref() {
            library.attach_untrusted(Arc::clone(tool_policy.content_controls().untrusted()));
        }
        // ADR-0044 decision 3: a sub-agent is a delegation one level below
        // this run's root.
        let delegation_root = super::application_tools::root_delegation_scope(
            &runtime_context,
            profile.kind(),
            &tool_snapshot,
        );
        // ADR-0049: the run's cloud browser, when the deployment has the
        // supervisor's browser profile and the run has a `browser` toolkit,
        // or is a handed-off thread whose project allows the browser.
        let configured_browser = snapshot_carries_browser_family(&tool_snapshot);
        let offered_browser =
            !configured_browser && context.workspace().is_some() && context.browser().is_some();
        let browser_host = match self.browser_sessions.as_ref() {
            Some(sessions) if configured_browser || offered_browser => Some(
                sessions
                    .host(crate::browser_run::BrowserClaim {
                        execution_id: context.execution_id(),
                        field: context.browser(),
                        sandbox: sandbox_authority.clone(),
                        meter: Arc::new(self.model_facade.meter(&context, None)),
                        approval: Arc::clone(tool_policy.approval_policy()),
                        caps: Arc::clone(tool_policy.run_caps()),
                        submit_hosts: crate::browser_run::submit_hosts(profile.unattended_grant()),
                    })
                    .await,
            ),
            _ => None,
        };
        tracing::Span::current().record("stage", "toolsets");
        // What this turn recalled, for a sub-agent brief: the entries Main
        // put in the instructions (#1826) and what `recall` returns (#1614),
        // cited under the tag of Main's marks (#1900).
        let recalled = Arc::new(super::agent_memory_tools::RecalledEntries::seeded(
            profile.recalled_memory(),
            profile.recalled_memory_tag(),
        ));
        // W3-1: Code runs admitted against the run's deadline.
        let skill_executor =
            self.sandbox
                .as_ref()
                .zip(sandbox_authority.as_ref())
                .map(|(factory, authority)| {
                    factory.skill_script_executor(
                        Arc::clone(authority),
                        plan.execution_deadline().unwrap_or_else(|_| {
                            tokio::time::Instant::now() + std::time::Duration::from_secs(3600)
                        }),
                    )
                });
        let code_runtime = match self.sandbox.as_ref().zip(sandbox_authority) {
            Some((factory, authority)) => {
                Some(factory.bind(authority, plan.code_admission_deadline()?))
            }
            None => None,
        };
        // Built once per assembly (#1820): the sub-agent grant below and
        // `materialize_runtime` (envelope) share it.
        let toolkit_kinds = toolkit_kinds(&tool_snapshot);
        let pipeline_tool_journals = event_source
            .as_ref()
            .map(|session| session.pipeline_tool_journals(self.sessions.checkpoint_limits()));
        let db_session_journal = event_source
            .as_ref()
            .map(|session| session.db_session_journal(self.sessions.checkpoint_limits()));
        let orchestrator_enabled = orchestrator.as_ref().is_some_and(|cfg| cfg.enabled);
        let (root_tool_pipelines, fanout_stop) = match root_fanout {
            Some(resources) => {
                let parallel_binding = match resources.decisions {
                    Some(decisions) => {
                        let deadline = plan.code_admission_deadline()?;
                        let authority: Arc<dyn super::graph::ParallelCheckpointAuthority> =
                            resources.root_admission.clone();
                        let binding = super::graph::compiler::ParallelCompilerBinding::new(
                            authority, deadline, decisions,
                        )
                        .with_root_session(
                            super::session::root_session_source(
                                Arc::clone(&sessions),
                                plan.user_id().to_owned(),
                                plan.session_id().to_owned(),
                            ),
                        );
                        Some(binding)
                    }
                    None => None,
                };
                let stop = parallel_binding
                    .as_ref()
                    .map(|binding| binding.cancellation());
                let admission: Arc<dyn super::graph::tool_pipeline_threads::ToolPipelineAdmission> =
                    resources.root_admission;
                (
                    Some(super::application_tools::RootToolPipelineBinding {
                        admission,
                        parallel_binding,
                    }),
                    stop,
                )
            }
            None => (None, None),
        };
        let (runtime, fresh_execution_mode, launch_deps) = self
            .materialize_runtime(
                &tool_snapshot,
                &toolkit_kinds,
                mcp_tokens,
                &runtime_context,
                context.clone(),
                &profile,
                &tool_policy,
                model_scopes,
                plan.thread_id().to_owned(),
                plan.conversation_id().to_owned(),
                code_runtime,
                pipeline_tool_journals,
                db_session_journal,
                attachment_library,
                nested_attachment_library,
                browser_host.as_ref(),
                &recalled,
                plan.execution_deadline().ok(),
                orchestrator_enabled,
                skill_executor,
                Some(Arc::clone(&steering_lease)),
                root_tool_pipelines,
                fanout_stop,
            )
            .await?;
        let runtime = runtime
            .with_steering(steering)
            .with_event_source(event_source);
        // The workspace's tools: the local tool names, run in the sandbox.
        let runtime = match (&workspace, context.workspace()) {
            (Some(turn), Some(field)) => {
                // An approved call (a person's yes to a destructive command)
                // runs at most once: a retried resume reads its recorded
                // result from the turn's session instead of running it again.
                let approved_calls =
                    Arc::new(super::approved_calls::SessionApprovedCallLedger::new(
                        Arc::clone(&sessions),
                        plan.session_identity()?,
                    ));
                let runtime = runtime.with_workspace_toolset(
                    crate::workspace_run::tools::turn_provider(turn, field.shell)
                        // The edit tools that suit the agent's model, as
                        // the desktop offers them (#1214).
                        .with_edit_profile(profile.edit_profile())
                        .with_approved_calls(approved_calls)
                        .toolset(),
                );
                // A destructive or escaping command is a server HITL
                // interrupt before it runs (ADR-0034 decision 9).
                let runtime = if field.shell {
                    runtime.with_workspace_gate(Arc::new(
                        crate::workspace_run::tools::WorkspaceCommandGate::new(turn.sandbox()),
                    ))?
                } else {
                    runtime
                };
                // ADR-0034 decision 10 (amended 2026-10-26): git_push and
                // open_pull_request, only with an upstream, a policy that
                // allows them, and a credential: the owner's choice for the
                // thread (redeemed per call, outside the sandbox) or a bound
                // GitHub or GitLab toolkit.
                let pull_request = if field.has_upstream
                    && field.pull_requests != crate::workspace_run::context::PullRequestMode::Off
                {
                    use elitea_agent_runtime::toolkits::workspace_pull_request as pr;
                    pr::WorkspaceForgeTools {
                        thread: field.pull_request_credential.then(|| {
                            pr::ThreadCredential::new(Arc::new(
                                crate::workspace_run::tools::TurnCredentialSource::new(Arc::clone(
                                    turn,
                                )),
                            ))
                        }),
                        // Bound to the run's egress policy (#1490).
                        targets: pr::pull_request_targets(&tool_snapshot, tool_policy.egress()),
                        diff: Arc::new(crate::workspace_run::tools::TurnDiffSource::new(
                            Arc::clone(turn),
                        )),
                        push: Some(Arc::new(crate::workspace_run::tools::TurnPushSource::new(
                            Arc::clone(turn),
                        ))),
                        push_transport: None,
                        audit: Arc::new(
                            crate::workspace_run::tools::LogPullRequestAudit::new(
                                context.execution_id(),
                            )
                            .with_audit(turn.audit()),
                        ),
                        egress: Arc::clone(tool_policy.egress()),
                    }
                    .toolset()
                } else {
                    None
                };
                match pull_request {
                    // A person approves each push and pull request unless the
                    // policy lets them run without one.
                    Some(toolset)
                        if field.pull_requests
                            == crate::workspace_run::context::PullRequestMode::Ask =>
                    {
                        runtime
                            .with_workspace_toolset(toolset)
                            .with_workspace_pull_request_approval()?
                    }
                    Some(toolset) => runtime.with_workspace_toolset(toolset),
                    None => runtime,
                }
            }
            _ => runtime,
        };
        // ADR-0049 decision 3: a handed-off thread whose project allows the
        // browser is offered the browser tools without a configured toolkit,
        // and every browser call passes the argument-aware gate. The gate is
        // composed last, so it wraps the workspace command's.
        let runtime = match &browser_host {
            Some(host) => {
                let runtime = if offered_browser {
                    let toolset = elitea_agent_runtime::toolkits::offered_browser_toolset(
                        crate::browser_run::OFFERED_TOOLKIT_NAME,
                        &tool_policy,
                        host,
                    )
                    .map_err(|_| invalid_browser_toolset())?;
                    runtime.with_workspace_toolset(toolset).with_browser_tools(
                        elitea_agent_runtime::toolkits::browser_tool_names()
                            .map(|name| (crate::browser_run::OFFERED_TOOLKIT_NAME, name)),
                    )?
                } else {
                    runtime
                };
                let run = Arc::clone(host.run());
                runtime
                    .with_browser_gate(|next| crate::browser_run::BrowserGate::compose(run, next))
            }
            None => runtime,
        };
        let browser = browser_host.map(|host| Arc::clone(host.session()));
        let output_continuation = matches!(&start, AdmittedNativeStart::OutputContinuation);
        tracing::Span::current().record("output_continuation", output_continuation);
        let runtime = if let Some(orch_cfg) = orchestrator.as_ref().filter(|cfg| cfg.enabled) {
            let preamble = super::orchestrator::compose_orchestrator_instructions(orch_cfg, "");
            let budget = root_budget.clone().unwrap_or_else(|| {
                Arc::new(
                    super::orchestrator::RootBudgetTracker::default_for_execution(
                        context.execution_id(),
                        orch_cfg.max_delegation_depth,
                    ),
                )
            });
            let mut runtime = runtime.with_orchestrator_preamble(Some(preamble));
            if let (Some(platform_channel), Some(deps)) =
                (self.model_facade.platform_channel(), launch_deps)
            {
                let (adapter, _) = model_adapter(&profile);
                let fallback_invocation =
                    model_invocation(&profile, "", output_continuation, &tool_policy);
                let model_project_id = profile.model_project_id();
                let fallback_llm = serde_json::json!({
                    "model_name": fallback_invocation.model_name,
                    "model_project_id": model_project_id,
                    "openai_compatible": adapter == ModelAdapterKind::OpenAiCompatible,
                });
                let binding = runtime_context.redemption_binding();
                let launcher = Arc::new(super::orchestrator::RuntimeLaunchCapabilityRunner {
                    deps: Arc::clone(&deps),
                });
                let egress = Arc::new(tool_policy.egress().policy().clone());
                let resume_preparer = Arc::new(super::orchestrator::RuntimeLaunchResumePreparer {
                    deps: Arc::clone(&deps),
                    client: elitea_platform_rpc::internal_tools::InternalToolClient::new(
                        platform_channel.clone(),
                    ),
                    bearer_token: context.model_facade_token(),
                    project_id: context.resource_project_id(),
                    parent_execution_id: context.execution_id().to_owned(),
                    parent_generation: binding.generation,
                    claim_id: binding.claim_id.to_owned(),
                    fence_token: zeroize::Zeroizing::new(binding.fence_token.to_vec()),
                    delegation_scope: delegation_root.clone(),
                    egress: Arc::clone(&egress),
                    fallback_llm_settings: Some(fallback_llm.clone()),
                });
                let orch_runtime = Arc::new(super::orchestrator::OrchestratorRuntime {
                    client: elitea_platform_rpc::internal_tools::InternalToolClient::new(
                        platform_channel,
                    ),
                    bearer_token: context.model_facade_token(),
                    project_id: context.resource_project_id(),
                    parent_execution_id: context.execution_id().to_owned(),
                    parent_generation: binding.generation,
                    claim_id: binding.claim_id.to_owned(),
                    fence_token: zeroize::Zeroizing::new(binding.fence_token.to_vec()),
                    resume: deps.resume.clone(),
                    fallback_llm_settings: Some(fallback_llm),
                    delegation_scope: delegation_root.clone(),
                    egress,
                    budget,
                    launcher,
                    active_ancestors: std::sync::Mutex::new(Vec::new()),
                    discovery_floor: deps.policy.discovery_floor(),
                });
                let orch_toolset = super::orchestrator::listed_orchestrator_toolset(
                    orch_runtime,
                    orch_cfg.capability_list.as_ref(),
                );
                if orch_cfg.capability_list.is_some()
                    && let Some(surface) = runtime.tool_surface()
                {
                    surface.keep_discovery_direct();
                }
                let orch_toolset = match deps.resume.as_ref() {
                    Some(resume) => resume.turn_hold().hold_orchestrator(orch_toolset),
                    None => orch_toolset,
                };
                runtime = runtime
                    .with_launch_resume_preparer(Some(resume_preparer))
                    .with_orchestrator_toolset(orch_toolset);
            }
            runtime
        } else {
            runtime
        };
        // The read-only sub-agents (#1226): on the toggle, on every
        // cloud-executor workspace turn, and when unpinned Orchestrator mode
        // is active. Bound last, so a child is offered the read-only tools of
        // every toolset above.
        let runtime = if profile.internal_tools().subagents_enabled()
            || context.workspace().is_some()
            || orchestrator_enabled
        {
            let (adapter, _) = model_adapter(&profile);
            let invocation = model_invocation(&profile, "", output_continuation, &tool_policy);
            let facade = Arc::clone(&self.model_facade);
            let context = Arc::clone(&context);
            let model_project_id = profile.model_project_id();
            let subagent_models = profile.subagent_policy().clone();
            let interactive = !(profile.unattended_grant().is_some()
                || profile
                    .floor()
                    .is_some_and(|floor| floor.unattended_tools_only));
            // ADR-0050 decision 3: the agent's `subagent_tools` over its
            // toolkits (without them a child keeps the read-only rule plus
            // monotonic default-on core runtime tools).
            let grant = elitea_agent_runtime::tool_envelope::SubAgentGrant::new(
                profile.tool_envelope().cloned().unwrap_or_default(),
                toolkit_kinds.clone(),
            )
            .with_default_core_tools(interactive);
            // ADR-0050 decision 9d (#1614): a brief names only what this
            // agent sees; each spawn goes to the execution's ledger. The
            // messages it may quote carry their short ids (#1831).
            let view = super::subagents::BriefView::new(
                plan.tag_message_refs(),
                &current_attachments,
                profile.agent_memory().map(|_| Arc::clone(&recalled)),
            );
            let binding = runtime_context.redemption_binding();
            let ledger = crate::protocol::ephemeral_agents::EphemeralAgentRegistry::global()
                .ledger(binding.execution_id, binding.generation);
            let subagent_steering_lease = Arc::clone(&steering_lease);
            // Issue 4932: a child's messages carry the run's date.
            let subagent_run_clock = tool_policy.content_controls().run_clock().cloned();
            let runtime = runtime.with_started_subagent_floor().await?;
            runtime.with_worker_subagents(
                interactive,
                move |toolsets,
                      excluded,
                      instruction_plan,
                      sensitive_tools,
                      tool_call_confirmation,
                      pause_tx| {
                    let host = Arc::new(super::subagents::WorkerSubAgents {
                        facade,
                        context,
                        adapter,
                        model_project_id,
                        invocation,
                        toolsets: super::subagents::WorkerSubAgents::child_toolsets(toolsets),
                        models: Arc::clone(&subagent_models.models),
                        configs: std::sync::Mutex::default(),
                        view,
                        ledger,
                        interactive,
                        instruction_plan,
                        sensitive_tools,
                        tool_call_confirmation,
                        pause_tx,
                        child_models: std::sync::Mutex::default(),
                        grant: grant.clone(),
                        excluded: excluded.iter().cloned().collect(),
                        steering_lease: Some(subagent_steering_lease),
                        run_clock: subagent_run_clock.clone(),
                    });
                    let toolset = super::subagents::toolset_from_arc(
                        Arc::clone(&host),
                        excluded,
                        delegation_root.clone(),
                        grant,
                        subagent_models.max_depth,
                    );
                    (toolset, host)
                },
            )
        } else {
            runtime
        };
        let model = self.bind_model(
            &profile,
            &runtime.instruction_suffix(profile.instructions()),
            context.as_ref(),
            output_continuation,
            &tool_policy,
            runtime.tool_surface().cloned(),
        )?;
        tracing::Span::current().record("stage", "runner");
        Ok(OrdinaryRunnerInputs {
            model,
            plan,
            runtime,
            mode: fresh_execution_mode,
            sessions,
            start,
            workspace,
            browser,
        })
    }

    async fn redeem_for_runner<'a>(
        &self,
        assembly: AuthorizedNativeAssembly<'a>,
        tool_policy: &ToolAdmissionPolicy,
    ) -> Result<RedeemedOrdinaryNativeAssembly<'a>, NativeAgentAssemblyError> {
        let admitted = assembly.admit_llm_agent(tool_policy)?;
        if admitted.is_resume() && !self.sessions.supports_resume() {
            return Err(unsupported_session_resume());
        }
        tracing::Span::current().record("stage", "runtime_context");
        admitted
            .redeem_runtime_context(self.platform.as_ref())
            .await
            .map_err(NativeAgentAssemblyError::from)
    }

    #[allow(clippy::too_many_arguments, clippy::too_many_lines)] // Keep claim, policy, and model storage owners together.
    async fn materialize_runtime(
        &self,
        tool_snapshot: &AdmittedToolSnapshot<'_>,
        toolkit_kinds: &BTreeMap<String, String>,
        mcp_tokens: &serde_json::Map<String, serde_json::Value>,
        runtime_context: &Arc<ClaimBoundRuntimeContextAuthority>,
        context: Arc<ClaimScopedEliteaContext>,
        profile: &OrdinaryNoToolProfile,
        tool_policy: &Arc<ToolAdmissionPolicy>,
        model_scopes: super::model_scope::ModelScopeSessions,
        conversation_thread_id: String,
        conversation_id: String,
        code: Option<Arc<dyn super::graph::CodeSandboxRuntime>>,
        pipeline_tool_journals: Option<
            Arc<dyn super::graph::node_recovery_runtime::PipelineToolJournalAuthority>,
        >,
        db_session_journal: Option<Arc<dyn super::graph::db_action_runtime::DbSessionJournal>>,
        attachment_library: Option<Arc<super::attachment_tools::AttachmentLibrary>>,
        nested_attachment_library: Option<Arc<super::attachment_tools::AttachmentLibrary>>,
        browser_host: Option<&elitea_agent_runtime::toolkits::BrowserToolHost>,
        recalled: &Arc<super::agent_memory_tools::RecalledEntries>,
        execution_deadline: Option<tokio::time::Instant>,
        orchestrator_enabled: bool,
        skill_executor: Option<Arc<dyn super::skills_runtime::SkillScriptExecutor>>,
        steering_lease: Option<Arc<dyn crate::state::StateWriterLease>>,
        root_tool_pipelines: Option<super::application_tools::RootToolPipelineBinding>,
        fanout_stop: Option<Arc<super::graph::fanout_control::FanoutCancellation>>,
    ) -> Result<
        (
            OrdinaryRuntimeBindings,
            NativeToolExecutionMode,
            Option<Arc<super::orchestrator::LaunchMaterializationDeps>>,
        ),
        NativeAgentAssemblyError,
    > {
        // propose_agent binds beside the sub-agents (the same rule as their
        // binding in the runner), when the version grants the capability.
        let proposals_bound = profile.can_propose_agents()
            && (profile.internal_tools().subagents_enabled() || context.workspace().is_some());
        let tool_reference_count = tool_snapshot.iter().count();
        let nested_application_count = tool_snapshot
            .iter()
            .filter(|reference| reference.kind() == FrozenToolKind::Application)
            .count();
        let application_only =
            nested_application_count > 0 && nested_application_count == tool_reference_count;
        tracing::Span::current().record("tool_reference_count", tool_reference_count);
        tracing::Span::current().record("nested_application_count", nested_application_count);
        // The claim is lent to the `artifact` family here and nowhere else
        // (#906): this is the one assembly path whose authority outlives
        // assembly, which is exactly what a tool the model calls mid-run
        // needs. The same authority the two builder tools take, for the same
        // reason — see `internal_tools::BuilderToolAuthority`.
        let platform_writer: Arc<dyn PlatformWriter> = Arc::new(ClaimPlatformWriter::new(
            Arc::clone(&self.platform),
            Arc::clone(runtime_context),
        ));
        // The root's model is the one that sees a `read_file` image (#4229).
        let mut artifact_authority = ArtifactToolAuthority::new(Arc::clone(&platform_writer))
            .with_image_input(profile.image_input());
        // The provider bridge (#3992) of this claim: its actor, claim token
        // and project, whoever's toolkit calls it.
        let provider_host =
            super::provider_bridge::provider_tool_host(&self.model_facade, &context);
        // FU-353 D4(a): nested agents and nested saved pipelines get a plain
        // pinned artifact authority (no Office/Web/Browser hosts), with the
        // provider bridge (#4015).
        let nested_artifact_authority = super::provider_bridge::nested_artifact_authority(
            Arc::clone(&platform_writer),
            provider_host.clone(),
        );
        // ADR-0045 Amendment 1: a cloud chat root may wait for CI
        // (`wait_for_ci`): Main admits the wait for this claim, and an
        // admitted wait ends the run paused. Pipeline nodes and the desktop
        // lend no host, so the tool is not offered there.
        let external_waits = elitea_agent_runtime::toolkits::ExternalWaitAuthority::new(Arc::new(
            crate::transport::platform_writer::ClaimExternalWaitHost::new(
                Arc::clone(&self.platform),
                Arc::clone(runtime_context),
            ),
        ));
        artifact_authority = artifact_authority.with_external_waits(external_waits.clone());
        let nested_artifact_authority =
            match super::provider_bridge::nested_external_wait_authority(Some(&external_waits)) {
                Some(waits) => nested_artifact_authority.with_external_waits(waits),
                None => nested_artifact_authority,
            };
        // The Office host (ADR-0032) rides on the artifact authority, built
        // only when the snapshot has an Office toolkit: it mints a credential
        // and binds nothing until a tool calls the model.
        let carries_office_family = snapshot_carries_office_family(tool_snapshot);
        // ONE completion budget for everything this claim's toolkits ask a
        // model (step-back tools, Office prompts). It is not the agent's
        // `max_model_turns`: each binding is single-use.
        let toolkit_model_budget = ModelCallBudget::new(self.toolkit_model_call_cap);
        // The Data Analysis toggle (ADR-0033) reads the attachment bucket
        // through the same host, and runs free-form code on the sandbox the
        // pipeline `code` nodes use, when this run has one.
        let wants_data_analysis = profile.internal_tools().data_analysis_enabled();
        let mut data_analysis_authority: Option<DataAnalysisAuthority> = None;
        // The image generation toggle (#1969) rides on the same host: the
        // images API under the claim's credential, the conversation bucket.
        let wants_image_generation = profile.internal_tools().image_generation_enabled();
        let mut image_generation_authority: Option<ImageGenerationAuthority> = None;
        if (carries_office_family || wants_data_analysis || wants_image_generation)
            && let Some(office) = self.office_host(
                &context,
                profile,
                &toolkit_model_budget,
                crate::transport::office_host::OfficeClaim::new(
                    runtime_context,
                    Some(conversation_id.clone()),
                )
                .with_attachment_bucket(Arc::new(
                    super::attachments::ClaimAttachmentBucket::new(
                        Arc::clone(&self.platform),
                        Arc::clone(runtime_context),
                    ),
                )),
            )
        {
            if wants_data_analysis {
                let mut authority = DataAnalysisAuthority::new(Arc::clone(&office));
                authority = authority.with_bucket_resolver(Arc::new(
                    super::attachments::ClaimAttachmentBucket::new(
                        Arc::clone(&self.platform),
                        Arc::clone(runtime_context),
                    ),
                ));
                if let Some(runtime) = code.clone() {
                    authority = authority.with_code_runner(Arc::new(
                        super::graph::SandboxAnalysisRunner::new(runtime),
                    ));
                }
                data_analysis_authority = Some(authority);
            }
            if wants_image_generation {
                image_generation_authority = Some(ImageGenerationAuthority::new(
                    Arc::clone(&office),
                    // The deployment's own model wins; Main's per-run model (a
                    // project's own, named only when Main's deployment setting
                    // is empty) applies when the worker has none.
                    self.image_generation_model
                        .as_deref()
                        .or(profile.image_generation_model()),
                    Arc::new(super::attachments::ClaimAttachmentBucket::new(
                        Arc::clone(&self.platform),
                        Arc::clone(runtime_context),
                    )),
                ));
            }
            if carries_office_family {
                artifact_authority = artifact_authority.with_office(office);
            }
        }
        // The web families (#1238) meter every provider call through the
        // gateway under this claim; built only when the snapshot has one.
        if let Some(web) = self.web_runtime.as_ref()
            && snapshot_carries_web_family(tool_snapshot)
        {
            artifact_authority =
                artifact_authority.with_web(web.host(&self.model_facade, &context, None));
        }
        // The cloud browser (ADR-0049): without a host the configured browser
        // tools answer `browser_unavailable`.
        if let Some(host) = browser_host {
            artifact_authority = artifact_authority.with_browser(host.clone());
        }
        // The provider bridge (#3992): a DeepWiki or Inventory toolkit runs
        // through elitea-main as this claim's actor, in its project.
        if super::provider_bridge::snapshot_carries_provider_family(tool_snapshot)
            && let Some(host) = provider_host
        {
            artifact_authority = artifact_authority.with_provider_tools(host);
        }
        let browser_toolkits: BTreeSet<String> = tool_snapshot
            .iter()
            .filter(|reference| {
                reference.kind() == FrozenToolKind::Configured
                    && reference.tool_type() == elitea_agent_runtime::toolkits::BROWSER_TOOLKIT_TYPE
            })
            .map(|reference| reference.toolkit_name().to_owned())
            .collect();
        // The index tools (ADR-0030 I1) act under the same claim: its vector
        // token, its redeemed context for the query embedding, and a chat
        // model bound on the agent's own model for the step-back tools. The
        // host (and the second model binding it carries) is built only when
        // the snapshot has an I1 toolkit carrying a catalog — the only case
        // anything would call it (review round 1).
        // FU-353: also build the lazy index authority when nested applications
        // are attached, so a nested agent or saved pipeline with a `memory` or
        // index toolkit works even when the root holds no index catalog.
        let index_authority = if snapshot_carries_index_catalog(tool_snapshot)
            || nested_application_count > 0
            || orchestrator_enabled
        {
            self.index_tool_authority(runtime_context, &context, profile, &toolkit_model_budget)
        } else {
            Err(IndexToolsWithheld::NotRequested)
        };
        let index_support = match index_authority.as_ref() {
            Ok(authority) => IndexToolSupport::Lent(authority),
            Err(reason) => IndexToolSupport::Withheld(*reason),
        };
        let mcp_connector: Arc<dyn crate::toolkits::McpConnector> =
            match context.internal_run_token() {
                Some(obo) => Arc::new(crate::toolkits::InternalOboMcpConnector::new(
                    Arc::clone(&self.mcp_connector),
                    obo,
                )),
                None => Arc::clone(&self.mcp_connector),
            };
        let DirectToolsets {
            mut toolsets,
            sensitive: sensitive_tools,
            started: started_tools,
            delegated_authorization,
            left_out: mut left_out_toolkits,
        } = materialize_direct_toolsets(
            tool_snapshot,
            &mcp_connector,
            tool_policy,
            mcp_tokens,
            &artifact_authority,
            index_support,
            // A governed command (#1120): every credentialed toolkit redeems
            // per invocation; `None` (legacy) installs no wrapper at all.
            governed_client(&self.platform, runtime_context).as_ref(),
        )
        .await?;
        let unattended = profile.unattended_grant().is_some()
            || profile
                .floor()
                .is_some_and(|floor| floor.unattended_tools_only);
        let mut internal_tools = profile.internal_tools();
        if orchestrator_enabled && !unattended {
            internal_tools = internal_tools.with_ask_user();
        }
        // Bound only when the run has the host and the tool policy consents; a
        // toggle that binds nothing keeps its "not available" notice.
        let data_toolset =
            internal_tools.data_analysis_toolset(data_analysis_authority.as_ref(), tool_policy);
        if data_toolset.is_some() {
            internal_tools = internal_tools.serving_data_analysis();
        }
        // The Code sandbox toggle (`pyodide`) needs only the platform's code
        // sandbox, the one `run_analysis_code` and the Code node run on.
        // With the data tools' file staging, when the run has one, so the
        // program can be handed conversation attachments and artifact files
        // (#2205).
        let code_authority = code.clone().map(|runtime| {
            let authority = CodeSandboxAuthority::new(Arc::new(
                super::graph::SandboxAnalysisRunner::new(runtime),
            ));
            match data_analysis_authority.as_ref() {
                Some(data) => authority.with_files(data.file_stager()),
                None => authority,
            }
        });
        if orchestrator_enabled && code_authority.is_some() {
            internal_tools = internal_tools.with_code_sandbox();
        }
        let code_toolset =
            internal_tools.code_sandbox_toolset(code_authority.as_ref(), tool_policy);
        if code_toolset.is_some() {
            internal_tools = internal_tools.serving_code_sandbox();
        }
        let image_toolset = internal_tools
            .image_generation_toolset(image_generation_authority.as_ref(), tool_policy);
        if image_toolset.is_some() {
            internal_tools = internal_tools.serving_image_generation();
        }
        toolsets.extend(internal_tools.toolsets(Some(&BuilderToolAuthority::new(platform_writer))));
        // The agent's own memory (#1607), on the version's `meta.memory`.
        // Main admits every call against the claim; `untrusted` tells it
        // whether tool output came before a write.
        if let Some(binding) = profile.agent_memory() {
            toolsets.push(super::agent_memory_tools::toolset(
                binding,
                &super::agent_memory_tools::AgentMemoryAuthority::new(
                    Arc::clone(&self.platform),
                    Arc::clone(runtime_context),
                    Arc::clone(tool_policy.content_controls().untrusted()),
                )
                // A sub-agent brief may name what `recall` returned (#1614).
                .with_recalled(Arc::clone(recalled)),
            ));
        }
        toolsets.extend(data_toolset);
        toolsets.extend(code_toolset);
        toolsets.extend(image_toolset);
        let instruction_plan = profile
            .instruction_plan()
            .clone()
            .with_orchestrator_skills(orchestrator_enabled);
        toolsets.extend(instruction_plan.toolsets());
        let admitted_skills = instruction_plan.skills();
        let untrusted_skill_scripts = if admitted_skills.is_empty() && !orchestrator_enabled {
            None
        } else {
            let bearer = elitea_platform_rpc::Bearer::new(&context.model_facade_token());
            let channel = self.model_facade.platform_channel();
            let reader: Arc<dyn super::skills_runtime::SkillFileReader> =
                match (channel.as_ref(), bearer.as_ref()) {
                    (Some(ch), Some(b)) => {
                        Arc::new(super::skills_runtime::RpcSkillFileReader::new(
                            elitea_platform_rpc::internal_tools::InternalToolClient::new(
                                ch.clone(),
                            ),
                            b.clone(),
                        ))
                    }
                    _ => Arc::new(super::skills_runtime::UnavailableSkillFileReader),
                };
            let artifact_store: Option<Arc<dyn super::skills_runtime::SkillArtifactStore>> =
                match (channel, bearer) {
                    (Some(ch), Some(b)) => {
                        Some(Arc::new(super::skills_runtime::ClaimArtifactStore::new(
                            elitea_platform_rpc::artifacts::ArtifactClient::new(ch),
                            b,
                            context.resource_project_id(),
                            runtime_context,
                            Some(super::attachments::ClaimAttachmentBucket::new(
                                Arc::clone(&self.platform),
                                Arc::clone(runtime_context),
                            )),
                        )))
                    }
                    _ => None,
                };
            let skill_attachment_library = if attachment_library
                .as_ref()
                .is_some_and(|library| library.has_source())
            {
                attachment_library.clone()
            } else if nested_attachment_library
                .as_ref()
                .is_some_and(|library| library.has_source())
            {
                nested_attachment_library.clone()
            } else {
                let lib = Arc::new(super::attachment_tools::AttachmentLibrary::new(
                    Vec::new(),
                    4096,
                ));
                lib.attach_source(
                    Arc::new(super::attachments::ClaimAttachmentSource::new(
                        Arc::clone(&self.platform),
                        Arc::clone(runtime_context),
                        Vec::new(),
                    )),
                    &[],
                );
                lib.attach_untrusted(Arc::clone(tool_policy.content_controls().untrusted()));
                Some(lib)
            };
            let skill_ctx = super::skills_runtime::SkillRuntimeContext {
                project_id: context.resource_project_id(),
                execution_id: context.execution_id().to_owned(),
                generation: runtime_context.redemption_binding().generation,
                conversation_id: conversation_id.clone(),
                unattended,
                skills: admitted_skills.clone(),
                reader,
                artifact_store,
                attachment_library: skill_attachment_library,
                artifact_registry: super::skills_runtime::SkillArtifactRegistry::new(),
                output_attachments: Some(runtime_context.output_attachments()),
                executor: skill_executor,
                receipt_cache: super::skills_runtime::SkillScriptReceiptCache::new(),
                orchestrator_enabled,
            };
            if let Some((skill_toolset, untrusted_catalog)) =
                super::skills_runtime::build_skill_runtime_toolset(skill_ctx)
            {
                toolsets.push(skill_toolset);
                untrusted_catalog
            } else {
                None
            }
        };
        // The attachment tools exist only when a document of this turn was
        // shown as an overview; the note in the prompt offers them by name.
        let has_attachment_tools = attachment_library.is_some();
        if let Some(library) = &attachment_library {
            toolsets.push(library.toolset());
        }
        let mut application_runtime = ApplicationRuntimeProjection::default();
        // #973: read BEFORE materialization, off the same snapshot it reads.
        // A saved PIPELINE child IS built here now, so the reference scan only
        // reports the child TYPES this worker never executes — `predict`. A
        // pipeline whose own build fails is added below from the materializer's
        // own outcome (#990 review 4), because only the build knows that.
        let mut skipped_applications = skipped_application_children(tool_snapshot, None, true);
        let caller_attachments_enabled = profile.internal_tools().attachments_enabled()
            || profile.kind() == super::request::AgentExecutionKind::Adhoc;
        let nested_agent_memory = Some(super::agent_memory_tools::AgentMemoryAuthority::new(
            Arc::clone(&self.platform),
            Arc::clone(runtime_context),
            Arc::clone(tool_policy.content_controls().untrusted()),
        ));
        let shared_db_executor: Option<
            Arc<dyn super::graph::db_action_runtime::PipelineDbActionExecutor>,
        > = db_session_journal.as_ref().map(|_| {
            Arc::new(super::graph::db_action_runtime::LiveDbActionExecutor::new(
                elitea_agent_runtime::toolkits::DbConnectionLimits::for_execution(Arc::clone(
                    &self.db_worker_semaphore,
                )),
                Arc::clone(tool_policy.db_egress_permits()),
                Arc::clone(tool_policy.egress()),
            )) as Arc<dyn super::graph::db_action_runtime::PipelineDbActionExecutor>
        });
        let http_executor: Option<
            Arc<dyn super::graph::http_action_runtime::PipelineHttpActionExecutor>,
        > = Some(Arc::new(
            super::graph::http_action_runtime::ClaimHttpActionExecutor::new(
                Arc::clone(&self.platform),
                Arc::clone(runtime_context),
            ),
        ));
        let saved_child_registrar: Option<
            Arc<dyn super::pipeline::saved_child_scope_provider::SavedChildScopeRegistrar>,
        > = Some(Arc::new(
            super::pipeline::saved_child_scope_provider::ClaimSavedChildScopeRegistrar::new(
                Arc::clone(&self.platform),
                Arc::clone(runtime_context),
            ),
        ));
        let governed = governed_client(&self.platform, runtime_context);
        let orchestrator_stream = orchestrator_enabled.then(|| {
            let (tx, rx) = tokio::sync::mpsc::channel(64);
            (
                tx,
                super::application_tools::ApplicationEventReceiver::from_receiver(rx),
                super::application_tools::ApplicationResumeCoordinator::default(),
            )
        });
        let (shared_event_sender, shared_event_receiver, shared_resume) = match orchestrator_stream
        {
            Some((tx, rx, resume)) => (Some(tx), Some(rx), Some(resume)),
            None => (None, None, None),
        };
        let super::application_tools::RootApplicationToolset {
            materialized,
            skipped: skipped_pipelines,
            left_out_toolkits: nested_left_out_toolkits,
        } = materialize_application_toolset(
            tool_snapshot,
            self.platform.as_ref(),
            runtime_context.as_ref(),
            Arc::clone(&context),
            profile,
            ApplicationToolDependencies::new(
                self.model_facade.clone(),
                Arc::clone(tool_policy),
                Arc::clone(&mcp_connector),
                mcp_tokens,
            )
            .with_model_scopes(model_scopes.clone())
            .with_conversation_thread(conversation_thread_id.clone())
            .with_pipeline_tool_journals(pipeline_tool_journals.clone())
            .with_code(code.clone())
            .with_artifacts(Some(nested_artifact_authority.clone()))
            .with_index_tools(index_authority.clone())
            .with_attachments(
                nested_attachment_library.clone(),
                caller_attachments_enabled,
            )
            .with_agent_memory(nested_agent_memory.clone())
            .with_execution_deadline(execution_deadline)
            .with_http_action_capabilities(http_executor.clone(), saved_child_registrar.clone())
            .with_db_action_capabilities(shared_db_executor.clone(), db_session_journal.clone())
            .with_delegation(super::application_tools::root_delegation_scope(
                runtime_context,
                profile.kind(),
                tool_snapshot,
            ))
            // A governed run (#1474): nested agents and saved pipelines
            // redeem through the same seam as this agent's own toolkits.
            .with_governed(governed.clone())
            .with_event_sender(shared_event_sender.clone())
            .with_resume(shared_resume.clone())
            .with_steering_lease(steering_lease.clone())
            .with_root_tool_pipelines(root_tool_pipelines.clone()),
        )
        .await?;
        // #990 review 4: named whether or not a single child survived — an
        // agent whose ONLY attached pipeline could not be built binds no
        // application toolset at all, and that is exactly the case the notice
        // exists for.
        skipped_applications.extend(skipped_pipelines);
        // #3598: a sub-agent's or saved pipeline's left-out toolkit is named
        // on this turn's notice, like one of the root's own.
        for toolkit in nested_left_out_toolkits {
            if !left_out_toolkits.contains(&toolkit) {
                left_out_toolkits.push(toolkit);
            }
        }
        // ADR-0045 A1.6 (C0 #4112): a parent with its own toolkits or internal
        // tools may call a nested agent that can pause. Its turn stops at the
        // child's pause (`turn_hold.rs`), so it is no longer refused here.
        let mut parent_hold = None;
        let dynamic_presentations = if let Some(materialized) = materialized {
            if materialized.presentations.has_pausing_descendant() || orchestrator_enabled {
                parent_hold = Some(
                    shared_resume
                        .as_ref()
                        .unwrap_or(&materialized.resume)
                        .turn_hold()
                        .clone(),
                );
            }
            toolsets.push(materialized.toolset);
            let presentations = if orchestrator_enabled {
                materialized.presentations.with_dynamic_calls()
            } else {
                materialized.presentations
            };
            let events = shared_event_receiver.unwrap_or(materialized.events);
            let resume = shared_resume.clone().unwrap_or(materialized.resume);
            application_runtime =
                ApplicationRuntimeProjection::streaming(presentations.clone(), events, resume);
            Some(presentations)
        } else if let (Some(events), Some(resume)) = (shared_event_receiver, shared_resume.clone())
        {
            if orchestrator_enabled {
                parent_hold = Some(resume.turn_hold().clone());
            }
            let presentations =
                super::events::ApplicationToolPresentationCatalog::default().with_dynamic_calls();
            application_runtime =
                ApplicationRuntimeProjection::streaming(presentations.clone(), events, resume);
            Some(presentations)
        } else {
            None
        };
        let launch_deps = orchestrator_enabled.then(|| {
            Arc::new(super::orchestrator::LaunchMaterializationDeps {
                platform: Arc::clone(&self.platform),
                runtime_context: Arc::clone(runtime_context),
                elitea_context: Arc::clone(&context),
                fallback_profile: profile.clone(),
                model_facade: Arc::clone(&self.model_facade),
                // What a launch starts, and all it starts, is under the
                // discovery floor (ADR-0080).
                policy: ToolAdmissionPolicy::for_started_run(tool_policy),
                mcp_connector: Arc::clone(&mcp_connector),
                mcp_tokens: mcp_tokens.clone(),
                model_scopes,
                conversation_thread_id,
                pipeline_tool_journals,
                code,
                artifacts: Some(nested_artifact_authority),
                index_tools: index_authority,
                attachment_library: nested_attachment_library,
                caller_attachments_enabled,
                agent_memory: nested_agent_memory,
                execution_deadline,
                http_executor,
                saved_child_registrar,
                db_executor: shared_db_executor,
                db_session_journal,
                governed,
                event_sender: shared_event_sender,
                resume: shared_resume,
                presentations: dynamic_presentations,
                steering_lease,
                root_tool_pipelines: root_tool_pipelines.clone(),
            })
        });
        let reserved_toolsets = BTreeSet::from([
            ASK_USER_TOOLSET_NAME.to_owned(),
            super::instruction_authority::TOOLSET_NAME.to_owned(),
            super::attachment_tools::TOOLSET_NAME.to_owned(),
            super::skills_runtime::SKILL_RUNTIME_TOOLSET_NAME.to_owned(),
            elitea_agent_runtime::planner::TOOLSET_NAME.to_owned(),
            elitea_agent_runtime::tool_deferral::TOOLSET_NAME.to_owned(),
            ROOT_APPLICATIONS_TOOLSET.to_owned(),
            elitea_agent_runtime::subagents::TOOLSET_NAME.to_owned(),
            super::hand_floor_tool::TOOLSET_NAME.to_owned(),
            super::propose_agent_tool::TOOLSET_NAME.to_owned(),
            super::propose_dismissal_tool::TOOLSET_NAME.to_owned(),
            super::marketplace_workforce_tool::TOOLSET_NAME.to_owned(),
        ]);
        let mut frozen = freeze_toolsets(toolsets, "elitea_ordinary_tool_binding")
            .await
            .map_err(tool_binding_error)?;
        // ADR-0050 decision 3 (#1613): the root agent's tool envelope. Each
        // control starts from the tools bound above, after the toolkit
        // policy and the guardrails, and only keeps or counts some of them.
        let no_envelope = elitea_agent_runtime::tool_envelope::ToolEnvelope::none();
        let envelope = profile.tool_envelope().unwrap_or(&no_envelope);
        // A turn no human waits on (decision 11) binds only its unattended
        // tools: the envelope's `unattended_tools`, else the read-only ones.
        if profile
            .floor()
            .is_some_and(|floor| floor.unattended_tools_only)
        {
            let (kept, dropped);
            (frozen, kept, dropped) = elitea_agent_runtime::tool_envelope::retain_unattended(
                frozen,
                envelope,
                toolkit_kinds,
            );
            tracing::info!(
                event = "agent_floor_unattended_tools",
                kept,
                dropped,
                "an unattended floor turn binds only its unattended tools"
            );
        }
        let limited;
        (frozen, limited) =
            elitea_agent_runtime::tool_envelope::limit_toolsets(frozen, envelope, toolkit_kinds);
        if limited > 0 {
            tracing::info!(
                event = "agent_tool_envelope_limits",
                limited,
                "tools of this turn are counted against their envelope limits"
            );
        }
        let allowed_tool_ceilings = instruction_plan.active_allowed_tool_ceilings();
        if !allowed_tool_ceilings.is_empty() {
            let (kept, dropped);
            (frozen, kept, dropped) =
                elitea_agent_runtime::tool_envelope::narrow_toolsets_by_allowed_tools(
                    frozen,
                    &allowed_tool_ceilings,
                    toolkit_kinds,
                );
            tracing::info!(
                event = "agent_skill_allowed_tools_narrowed",
                kept,
                dropped,
                ceilings = allowed_tool_ceilings.len(),
                "active skill allowed-tools narrowed bound toolsets"
            );
        }
        // The hand-off tool is bound after the filter, so an unattended turn
        // can still hand the floor on.
        if let Some(turn_taking) = profile.floor().and_then(|floor| {
            super::hand_floor_tool::toolset(
                floor,
                Arc::clone(&self.platform),
                Arc::clone(runtime_context),
            )
        }) {
            frozen.extend(
                freeze_toolsets(vec![turn_taking], "elitea_ordinary_tool_binding")
                    .await
                    .map_err(tool_binding_error)?,
            );
        }
        // propose_agent (ADR-0050 decision 5a, #1615): only beside the
        // sub-agents (the same toggle that binds them), only when the version
        // grants the capability; it reads the spawns from the execution's
        // ledger, the one the sub-agent host writes. Bound after the filter:
        // proposing writes nothing but a proposal a person decides.
        if let Some(proposals) = super::propose_agent_tool::toolset(
            proposals_bound,
            {
                let binding = runtime_context.redemption_binding();
                crate::protocol::ephemeral_agents::EphemeralAgentRegistry::global()
                    .ledger(binding.execution_id, binding.generation)
            },
            toolkit_kinds.clone(),
            Arc::clone(&self.platform),
            Arc::clone(runtime_context),
        ) {
            frozen.extend(
                freeze_toolsets(vec![proposals], "elitea_ordinary_tool_binding")
                    .await
                    .map_err(tool_binding_error)?,
            );
        }
        // propose_dismissal (ADR-0050 decision 5l, #1616): a workforce manager's
        // one workforce tool, only when the version grants
        // can_review_agents. Bound after the filter: it writes nothing but a
        // proposal a person decides.
        if let Some(workforce) = super::propose_dismissal_tool::toolset(
            profile.can_review_agents(),
            Arc::clone(&self.platform),
            Arc::clone(runtime_context),
        ) {
            frozen.extend(
                freeze_toolsets(vec![workforce], "elitea_ordinary_tool_binding")
                    .await
                    .map_err(tool_binding_error)?,
            );
        }
        // The Marketplace tools of the same workforce manager (ADR-0051
        // decision 6, #1632): search and read a listing, propose a hire,
        // draft a workforce report. Bound the same way and on the same
        // capability; they hire and publish nothing, a person decides.
        if let Some(marketplace) = super::marketplace_workforce_tool::toolset(
            profile.can_review_agents(),
            &self.platform,
            runtime_context,
        ) {
            frozen.extend(
                freeze_toolsets(vec![marketplace], "elitea_ordinary_tool_binding")
                    .await
                    .map_err(tool_binding_error)?,
            );
        }
        // ADR-0073: `read_tools` and `call_tool`, bound for the run so that a
        // call of either is never answered "tool not found". The binder
        // reserves the two names against the toolkits' tools.
        // The order of ADR-0073: the operator's switch is applied inside the
        // control; then the model's Send all; then what the author keeps
        // ready; then the automatic split.
        let tool_surface = ToolSurfaceControl::pending(DeferralSettings {
            send_all: profile.send_all_tools(),
            kept: profile.keep_ready().to_vec(),
            ..DeferralSettings::default()
        });
        let mut frozen = frozen;
        frozen.push(tool_surface.frozen());
        let binding =
            bind_frozen_toolsets(&frozen, &reserved_toolsets).map_err(tool_binding_error)?;
        tool_surface.bind_groups(
            binding
                .bindings()
                .map(|(toolset, _, exposed)| (exposed.to_owned(), toolset.to_owned()))
                .collect(),
        );
        // The model-visible name of each browser tool, for the gate and the
        // catalog (a binding may rename a tool).
        let browser_tools: Vec<(String, String)> = binding
            .bindings()
            .filter(|(toolkit, _, _)| browser_toolkits.contains(*toolkit))
            .map(|(toolkit, original, exposed)| {
                if let Some(host) = browser_host {
                    host.run().bind_name(exposed, original);
                }
                (toolkit.to_owned(), exposed.to_owned())
            })
            .collect();
        let sensitive_tools = sensitive_tools
            .with_unattended_grant(profile.unattended_grant())
            .with_call_targets(call_targets(tool_snapshot));
        // The grant of a webhook is checked with Main at every call
        // (ADR-0069 decision 14.2a). Without the check a webhook grant lifts
        // no pause, so nothing here can let a call through unchecked.
        let sensitive_tools = if profile
            .unattended_grant()
            .is_some_and(super::unattended::UnattendedGrant::is_webhook)
        {
            sensitive_tools.with_live_grant_checker(Arc::new(
                super::webhook_grant_gate::PlatformGrantChecker::new(
                    Arc::clone(&self.platform),
                    Arc::clone(runtime_context),
                    call_targets(tool_snapshot),
                ),
            ))
        } else {
            sensitive_tools
        };
        let started_tools = started_tools
            .map(|started| started.bind_provider_names(&binding))
            .transpose()?;
        let sensitive_tools = sensitive_tools
            .bind_provider_names(&binding)?
            .with_browser_tools(
                browser_tools
                    .iter()
                    .map(|(toolkit, tool)| (toolkit.as_str(), tool.as_str())),
            )?;
        let delegated_authorization = delegated_authorization
            .bind_provider_names(&binding)
            .map_err(|()| invalid_tool_authorization_catalog())?;
        let renamed_tools = binding
            .bindings()
            .filter(|(_, original, exposed)| original != exposed)
            .map(|(toolkit, original, exposed)| RenamedTool {
                toolkit: toolkit.to_owned(),
                original: original.to_owned(),
                exposed: exposed.to_owned(),
            })
            .collect();
        // Demo issue 6: name each bound tool's toolkit on its frames, so the
        // tool-call record Main writes (and the Analytics Tools tab) is not
        // left with an empty toolkit. Nested applications carry their own
        // presentation and are not toolkits here.
        let attributable = || {
            tool_snapshot
                .iter()
                .filter(|reference| reference.kind() != FrozenToolKind::Application)
                .map(|reference| {
                    (
                        reference.toolkit_name(),
                        reference.tool_id(),
                        reference.tool_type(),
                    )
                })
        };
        let toolkit_attribution =
            ToolkitAttributionCatalog::from_bindings(attributable(), binding.bindings())
                .with_surface(Arc::clone(&tool_surface));
        let toolsets = binding.into_toolsets();
        // C0 (#4112): beside a child that can pause, every other tool of this
        // turn waits for the child's resume once the child paused.
        let has_fanout_descendant = application_runtime.has_fanout_descendant();
        let toolsets = match parent_hold {
            Some(hold)
                if orchestrator_enabled
                    || has_fanout_descendant
                    || toolsets
                        .iter()
                        .any(|toolset| toolset.name() != ROOT_APPLICATIONS_TOOLSET) =>
            {
                hold.mark_mixed_root();
                hold.wrap_parent_with_fanout_hold(
                    toolsets,
                    ROOT_APPLICATIONS_TOOLSET,
                    has_fanout_descendant,
                )
            }
            _ => toolsets,
        };
        if !skipped_applications.is_empty() {
            tracing::warn!(
                skipped = skipped_applications.len(),
                "attached application children this worker cannot build were skipped"
            );
        }
        tracing::Span::current().record("materialized_toolset_count", toolsets.len());
        let fresh_execution_mode = if application_only
            && !orchestrator_enabled
            && !has_fanout_descendant
            && sensitive_tools.is_empty()
            && delegated_authorization.is_empty()
            && internal_tools.is_empty()
            && profile.instruction_plan().is_empty()
            && !has_attachment_tools
        {
            NativeToolExecutionMode::ParallelApplications
        } else {
            NativeToolExecutionMode::Sequential
        };
        let bindings = OrdinaryRuntimeBindings::new(
            toolsets,
            sensitive_tools,
            delegated_authorization,
            application_runtime,
        )
        .with_started_tools(
            started_tools.map(|started| super::session::StartedRunTools {
                catalog: started,
                policy: ToolAdmissionPolicy::for_started_run(tool_policy),
                subagents: None,
            }),
        )
        .with_internal_tools(internal_tools)
        .with_tool_surface(tool_surface)
        .with_instruction_plan(instruction_plan)
        .with_skipped_application_children(skipped_applications)
        .with_renamed_tools(renamed_tools)
        .with_left_out_toolkits(left_out_toolkits)
        .with_toolkit_attribution(toolkit_attribution)
        .with_egress(Arc::clone(tool_policy.egress()))
        .with_external_waits(Some(external_waits.state()))
        .with_root_tool_pipelines(root_tool_pipelines)
        .with_fanout_stop(fanout_stop);
        let bindings = if let Some(catalog) = untrusted_skill_scripts {
            let unattended = profile.unattended_grant().is_some()
                || profile
                    .floor()
                    .is_some_and(|floor| floor.unattended_tools_only);
            bindings
                .with_untrusted_skill_script(catalog.clone())
                .with_skill_script_gate(|next| {
                    super::skills_runtime::UntrustedSkillScriptGate::compose(
                        &admitted_skills,
                        catalog,
                        unattended,
                        next,
                    )
                })
        } else {
            bindings
        };
        Ok((bindings, fresh_execution_mode, launch_deps))
    }

    /// The index tools' authority for this claim, or the reason there is
    /// none: this worker has no vector store, or the claim carries no vector
    /// token (the families then serve no index tools). The step-back model
    /// is bound on the agent's model lazily, on the first step-back call
    /// (review round 2): a turn that selects or calls no step-back tool
    /// binds no second model. A binding failure leaves the two step-back
    /// tools refusing with a sentence and the other three working.
    fn index_tool_authority(
        &self,
        runtime_context: &ClaimBoundRuntimeContextAuthority,
        context: &Arc<ClaimScopedEliteaContext>,
        profile: &super::assembly::OrdinaryNoToolProfile,
        budget: &ModelCallBudget,
    ) -> Result<IndexToolAuthority, IndexToolsWithheld> {
        let runtime = self
            .index_runtime
            .as_ref()
            .ok_or(IndexToolsWithheld::NoVectorStore)?;
        let token = runtime_context
            .vector_token()
            .ok_or(IndexToolsWithheld::NoVectorToken)?;
        let model = LazyStepbackModel::new(self.stepback_model_binder(profile, context, budget));
        Ok(IndexToolAuthority::new(Arc::new(ClaimIndexToolHost::new(
            Arc::clone(runtime),
            token,
            Arc::clone(context),
            Some(model),
            runtime_context.index_removal_binding(),
        ))))
    }

    /// The Office host for this claim, or `None` (logged) when the worker has
    /// no Office runtime or the credential does not fit the object API: the
    /// toolkit is then skipped as unsupported.
    fn office_host(
        &self,
        context: &Arc<ClaimScopedEliteaContext>,
        profile: &super::assembly::OrdinaryNoToolProfile,
        budget: &ModelCallBudget,
        claim: crate::transport::office_host::OfficeClaim,
    ) -> Option<Arc<dyn elitea_agent_runtime::toolkits::OfficeToolHost>> {
        let runtime = self.office_runtime.as_ref()?;
        let bearer = context.model_facade_token();
        let model = LazyStepbackModel::new(self.stepback_model_binder(profile, context, budget));
        let host = ClaimOfficeHost::new(
            Arc::clone(runtime),
            &bearer,
            &context.resource_project_id().to_string(),
            model,
        );
        if let Ok(host) = host {
            // The `imagegen` toolkit's images API rides on the same host and
            // the same credential (#864).
            let host = host
                .with_claim(claim)
                .with_images(self.model_facade.images(), Arc::clone(context))
                .with_budget(budget.clone());
            return Some(Arc::new(host));
        }
        tracing::warn!(
            event = "office_host_unavailable",
            "the Office families are left out: the object API client could not be built"
        );
        None
    }

    fn stepback_model_binder(
        &self,
        profile: &super::assembly::OrdinaryNoToolProfile,
        context: &Arc<ClaimScopedEliteaContext>,
        budget: &ModelCallBudget,
    ) -> StepbackBinder {
        toolkit_model_binder(&self.model_facade, profile, context, budget)
    }

    fn bind_model(
        &self,
        profile: &super::assembly::OrdinaryNoToolProfile,
        system_instruction: &str,
        context: &crate::transport::runtime_context::ClaimScopedEliteaContext,
        output_continuation: bool,
        tool_policy: &crate::toolkits::ToolAdmissionPolicy,
        tool_surface: Option<Arc<ToolSurfaceControl>>,
    ) -> Result<BoundModelFacade, NativeAgentAssemblyError> {
        // ADR-0043 decision 5: an agent that must cite gets the citation
        // rule after its instructions, outside the author's text.
        let cites = profile.citations().is_required();
        let cited_instruction;
        let system_instruction = if cites {
            cited_instruction =
                elitea_agent_runtime::grounding::with_citation_rule(system_instruction);
            cited_instruction.as_str()
        } else {
            system_instruction
        };
        let invocation = ModelInvocation {
            tool_surface,
            ..model_invocation(
                profile,
                system_instruction,
                output_continuation,
                tool_policy,
            )
        };
        let (adapter, adapter_name) = model_adapter(profile);
        tracing::Span::current().record("model_adapter", adapter_name);
        tracing::Span::current().record(
            "model_project_id",
            tracing::field::display(profile.model_project_id()),
        );
        tracing::Span::current().record("stage", "model_binding");
        let bound = self
            .model_facade
            .bind_with_summary(
                adapter,
                context,
                profile.model_project_id(),
                invocation,
                profile.summary_model(),
            )
            .map_err(model_binding_error)?;
        // A continuation call appends text to an answer that is not complete,
        // so the contract does not validate it.
        let contract = profile
            .output_contract()
            .filter(|_| !output_continuation)
            .cloned();
        Ok(bound
            .with_output_contract(
                contract,
                super::output_contract_model::ContractStepScope {
                    execution_id: context.execution_id().to_owned(),
                    node_id: String::new(),
                },
            )
            .with_grounding(cites))
    }
}

/// The agent's model call: its model and generation controls, and its turns.
fn model_invocation(
    profile: &super::assembly::OrdinaryNoToolProfile,
    system_instruction: &str,
    output_continuation: bool,
    tool_policy: &crate::toolkits::ToolAdmissionPolicy,
) -> ModelInvocation {
    ModelInvocation {
        // A JSON Schema contract is the provider's response format where the
        // provider supports one (ADR-0043 decision 2). A continuation call
        // appends text to an answer, so it sends no schema.
        response_schema: if output_continuation {
            None
        } else {
            profile
                .output_contract()
                .and_then(|contract| contract.response_schema().cloned())
        },
        allow_text_continuation: false,
        context_budget: profile.context_budget(),
        model_name: profile.model_name().to_owned(),
        system_instruction: system_instruction.to_owned(),
        max_tokens: profile.max_tokens(),
        reasoning_effort: profile.reasoning_effort().map(|effort| {
            continuation_reasoning_effort(effort, output_continuation, profile.model_reasoning())
        }),
        reasoning: profile.model_reasoning(),
        temperature: profile.temperature(),
        max_model_turns: profile.step_limit(),
        // The run's model turns (ADR-0041 decision 3), shared with every
        // nested agent and sub-agent of the run.
        run_caps: Some(Arc::clone(tool_policy.run_caps())),
        // The platform preamble (ADR-0043), before the agent's instructions.
        preamble: Some(Arc::clone(tool_policy.content_controls().preamble())),
        tool_surface: None,
    }
}

/// The facade adapter for the agent's model provider, and its span name.
fn model_adapter(
    profile: &super::assembly::OrdinaryNoToolProfile,
) -> (ModelAdapterKind, &'static str) {
    match profile.model_provider() {
        OrdinaryModelProvider::OpenAiChat => {
            (ModelAdapterKind::OpenAiCompatible, "openai_compatible")
        }
        OrdinaryModelProvider::NativeAnthropic => (ModelAdapterKind::Anthropic, "anthropic"),
    }
}

/// The toolkit type of each configured toolkit, by its name in the agent:
/// what a tool envelope key and Smart Tools Selection match a toolkit by.
fn toolkit_kinds(tool_snapshot: &AdmittedToolSnapshot<'_>) -> BTreeMap<String, String> {
    tool_snapshot
        .iter()
        .filter(|reference| reference.kind() != FrozenToolKind::Application)
        .map(|reference| {
            (
                reference.toolkit_name().to_owned(),
                reference.tool_type().to_owned(),
            )
        })
        .collect()
}

fn tool_binding_error(error: ToolBindingError) -> NativeAgentAssemblyError {
    let code = match error {
        ToolBindingError::InvalidConfiguration => {
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        }
        ToolBindingError::ResourceExhausted => NativeAgentAssemblyErrorCode::ResourceExhausted,
        ToolBindingError::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
    };
    NativeAgentAssemblyError::new(code, "the model-callable toolkit namespace is invalid")
}

#[async_trait]
impl NativeAgentAssembler for OrdinaryNativeAgentAssembler {
    type Completion = OrdinaryAgentCompletion<BoundModelFacade>;

    fn sandbox_stop_delivery(
        &self,
    ) -> Option<Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>> {
        self.sandbox.as_ref().map(|factory| {
            factory.clone() as Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>
        })
    }

    async fn inspect_checkpoint(
        &self,
        request: &super::request::AgentExecutionRequest,
        command: &super::session::AuthorizedNativeCommandBinding,
        session: crate::protocol::control::ClaimBoundSessionAuthority,
        state_writer_lease: Arc<dyn crate::state::StateWriterLease>,
    ) -> Result<super::session::ValidatedModelCheckpoint, NativeAgentAssemblyError> {
        let (_, plan, _) = super::runtime::admit_ordinary_plan(
            request,
            command,
            &request.payload.input_attachments,
        )?;
        self.sessions
            .inspect_model_checkpoint(session, state_writer_lease, &plan)
            .await
            // FU-323a D-6 (C2): a direct agent's reclaim inspect retains a
            // transient store failure as a pipeline's does.
            .map_err(super::session::reclaim_inspect_failure)
    }

    async fn assemble_checkpoint(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<
        super::runtime::PendingRecoveredAgentInvocation<Self::Completion>,
        NativeAgentAssemblyError,
    > {
        if !self.sessions.supports_resume() {
            return Err(unsupported_session_resume());
        }
        let tool_policy = policy_for_guardrails(
            assembly.request().payload.toolkit_guardrails.as_ref(),
            &self.tool_policy,
            assembly.egress(),
            assembly.approval_policy(),
            assembly.run_caps(),
            assembly.content_controls(),
        )?;
        let tool_policy = started_runs_floor(tool_policy, assembly.orchestrator().as_deref());
        // A recovered turn already ran its earlier steps: their tool results
        // are in the saved request (ADR-0043 decision 4).
        assembly.content_controls().untrusted().record_read();
        // The saved model request already contains resolved attachments. Do not
        // reread mutable documents while reconstructing this execution.
        let redeemed = self
            .redeem_for_runner(assembly, tool_policy.as_ref())
            .await?;
        let OrdinaryRunnerInputs {
            model,
            plan,
            runtime,
            mode,
            sessions,
            ..
        } = Box::pin(self.prepare_runner_inputs(redeemed, tool_policy, true)).await?;
        super::session::assemble_ordinary_native_from_checkpoint(
            model, plan, runtime, mode, sessions,
        )
        .await
    }

    async fn assemble(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        let span = assembly_span(&assembly, self.sessions.name());
        let result = async {
            // Admission also constructs the command-bound projection/session
            // plan, so deterministic local failures happen before PAT issuance.
            tracing::Span::current().record("stage", "admission");
            tracing::info!(
                event = "agent_assembly_started",
                execution_kind = ?assembly.request().kind,
                session_backend = self.sessions.name(),
                "Assembling direct agent execution session"
            );
            let tool_policy = policy_for_guardrails(
                assembly.request().payload.toolkit_guardrails.as_ref(),
                &self.tool_policy,
                assembly.egress(),
                assembly.approval_policy(),
                assembly.run_caps(),
                assembly.content_controls(),
            )?;
            let tool_policy = started_runs_floor(tool_policy, assembly.orchestrator().as_deref());
            super::sensitive_tools::seed_continued_turn(
                &assembly.request().payload,
                assembly.content_controls(),
            );
            // #606: this turn's attached documents are read HERE, before
            // admission builds the human message. It is infallible by design —
            // a file the platform will not serve reaches the model as its name
            // alone rather than failing the turn.
            tracing::Span::current().record("stage", "attachments");
            let assembly = assembly
                .resolve_attachment_contents(self.platform.as_ref(), true)
                .await;
            tracing::Span::current().record("stage", "admission");
            tracing::info!(
                event = "agent_runner_redeem_started",
                execution_kind = ?assembly.request().kind,
                session_backend = self.sessions.name(),
                "Redeeming execution authority and building direct agent runner"
            );
            let redeemed = self
                .redeem_for_runner(assembly, tool_policy.as_ref())
                .await?;
            Box::pin(self.assemble_redeemed(redeemed, tool_policy)).await
        }
        .instrument(span.clone())
        .await;
        match &result {
            Ok(_) => {
                span.record("outcome", "assembled");
            }
            Err(error) => {
                span.record("outcome", "failed");
                span.record("error_code", error.code().as_str());
            }
        }
        result
    }
}

fn unsupported_session_resume() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "direct tool continuation requires durable session persistence",
    )
}

use super::application_tools::ROOT_APPLICATIONS_TOOLSET;

fn assembly_span(assembly: &AuthorizedNativeAssembly<'_>, session_backend: &str) -> tracing::Span {
    tracing::info_span!(
        "agent.assemble",
        execution_kind = ?assembly.request().kind,
        stage = tracing::field::Empty,
        model_adapter = tracing::field::Empty,
        model_project_id = tracing::field::Empty,
        tool_reference_count = tracing::field::Empty,
        nested_application_count = tracing::field::Empty,
        materialized_toolset_count = tracing::field::Empty,
        tool_execution_mode = tracing::field::Empty,
        output_continuation = tracing::field::Empty,
        session_backend,
        session_bootstrap = tracing::field::Empty,
        outcome = tracing::field::Empty,
        error_code = tracing::field::Empty,
    )
}

/// Everything one agent's configured and MCP toolkits contribute to the run.
struct DirectToolsets {
    toolsets: Vec<Arc<dyn adk_rust::Toolset>>,
    sensitive: SensitiveToolCatalog,
    /// The same toolkits judged for what this run starts, when that is under
    /// the discovery floor and this run is not.
    started: Option<SensitiveToolCatalog>,
    delegated_authorization: crate::toolkits::DelegatedAuthorizationCatalog,
    /// Configured toolkits left out for a setting this runtime refuses
    /// (#1207 review round 2), named in the session's opening notice.
    left_out: Vec<LeftOutToolkit>,
}

/// Materialize the configured and MCP toolkits, then decide what the model is
/// allowed to CALL each tool.
///
/// The naming pass sits between materialization and every catalog built from
/// it, and that order is the whole point (#983). ADK hands the model one flat
/// list of function names and refuses the invocation when two toolsets
/// contribute the same one — after assembly has already reported success, as
/// an anonymous `native_agent.event_failed`. Planning the exposed names first
/// and building the sensitive-tool and delegated-authorization catalogs from
/// THOSE names keeps the three in agreement; building either catalog from the
/// published name would leave a renamed tool silently unguarded.
/// Whether the snapshot has a toolkit of the Office families (ADR-0032 P3, P4:
/// `pptx`, `docx`, `xlsx`) or one that reads and writes files through the same
/// host (`imagegen`; `sharepoint`, whose `upload_file` reads artifacts and
/// whose readers turn documents into text).
/// Whether a configured `web` or `host_intel` toolkit is in the snapshot.
pub(super) fn snapshot_carries_browser_family(snapshot: &AdmittedToolSnapshot<'_>) -> bool {
    snapshot.iter().any(|reference| {
        reference.kind() == FrozenToolKind::Configured
            && reference.tool_type() == elitea_agent_runtime::toolkits::BROWSER_TOOLKIT_TYPE
    })
}

/// The offered browser toolset was refused by the run's tool policy.
fn invalid_browser_toolset() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidInput,
        "the cloud browser tools could not be offered on this thread",
    )
    .with_cause("browser.offered_toolset", None)
}

pub(super) fn snapshot_carries_web_family(snapshot: &AdmittedToolSnapshot<'_>) -> bool {
    snapshot.iter().any(|reference| {
        reference.kind() == FrozenToolKind::Configured
            && matches!(reference.tool_type(), "web" | "host_intel" | "tavily")
    })
}

pub(super) fn snapshot_carries_office_family(snapshot: &AdmittedToolSnapshot<'_>) -> bool {
    snapshot.iter().any(|reference| {
        reference.kind() == FrozenToolKind::Configured
            && toolkit_needs_office_host(reference.tool_type(), reference.settings())
    })
}

/// The one `artifact` tool that acts through the Office host: bucket creation
/// is the platform's bucket API under the claim's credential, which only the
/// host carries (`extra_tools::create_new_bucket`).
pub(super) const ARTIFACT_CREATE_NEW_BUCKET: &str = "create_new_bucket";

/// `read_file` fetches the bytes of a file Main's text read refuses (an
/// image, a PDF or an Office document) through the same host (#4229), so a
/// selection that serves it builds the host too.
pub(super) const ARTIFACT_READ_FILE: &str = "read_file";

/// [`snapshot_carries_office_family`] without the `artifact` family, whose one
/// host-backed tool a pipeline lends only where a node can call it.
pub(super) fn snapshot_carries_office_family_besides_artifact(
    snapshot: &AdmittedToolSnapshot<'_>,
) -> bool {
    snapshot.iter().any(|reference| {
        reference.kind() == FrozenToolKind::Configured
            && reference.tool_type() != "artifact"
            && toolkit_needs_office_host(reference.tool_type(), reference.settings())
    })
}

/// Whether a configured toolkit needs the Office host built for the run. The
/// Office families and `imagegen` always do; `sharepoint` only when its
/// selected tools include one that reads a document or an artifact, so a
/// `get_lists`-only toolkit redeems nothing; `artifact` only when it serves
/// `create_new_bucket` (#3375) or `read_file` (#4229).
pub(crate) fn toolkit_needs_office_host(
    tool_type: &str,
    settings: Option<&serde_json::Map<String, serde_json::Value>>,
) -> bool {
    match tool_type {
        "pptx" | "docx" | "xlsx" | "imagegen" => true,
        "sharepoint" => settings
            .and_then(|settings| settings.get("selected_tools"))
            .and_then(serde_json::Value::as_array)
            .is_some_and(|selected| {
                selected
                    .iter()
                    .filter_map(serde_json::Value::as_str)
                    .any(elitea_agent_runtime::toolkits::sharepoint_tool_uses_office_host)
            }),
        // #3375: the family's catalogue marks no tool as needing the file
        // store (its reads and writes go through the claim's platform
        // writer), so the fallback below never built the host and
        // `create_new_bucket` answered as if the run had no bucket API. An
        // empty selection serves every tool, this one included; a selection
        // that leaves it out redeems nothing.
        "artifact" => settings
            .and_then(|settings| settings.get("selected_tools"))
            .and_then(serde_json::Value::as_array)
            .is_none_or(|selected| {
                selected.is_empty()
                    || selected
                        .iter()
                        .filter_map(serde_json::Value::as_str)
                        .any(|name| {
                            let name = name.trim();
                            name == ARTIFACT_CREATE_NEW_BUCKET || name == ARTIFACT_READ_FILE
                        })
            }),
        // Review round 3: every family whose build serves file-store tools
        // only with the host (the tracker attachment tools, carrier's
        // reports), so the agent turn builds what discovery lists.
        family => elitea_agent_runtime::toolkits::toolkit_needs_file_store(family, settings),
    }
}

/// A second binding of the agent's model, with no instruction and no
/// tools, for the step-back prompts: the agent's own binding captures
/// its final answer, which a tool's model call must not touch. The
/// binder holds only what the binding needs, so it can run after
/// assembly, inside the tool call. A pipeline's toolkit nodes use the
/// pipeline version's own model the same way (#4241).
pub(super) fn toolkit_model_binder(
    facade: &Arc<ModelFacade>,
    profile: &super::assembly::OrdinaryNoToolProfile,
    context: &Arc<ClaimScopedEliteaContext>,
    budget: &ModelCallBudget,
) -> StepbackBinder {
    let budget = budget.clone();
    let facade = Arc::clone(facade);
    let context = Arc::clone(context);
    let adapter = match profile.model_provider() {
        OrdinaryModelProvider::OpenAiChat => ModelAdapterKind::OpenAiCompatible,
        OrdinaryModelProvider::NativeAnthropic => ModelAdapterKind::Anthropic,
    };
    let model_project_id = profile.model_project_id();
    let model_name = profile.model_name().to_owned();
    let context_budget = profile.context_budget();
    let max_tokens = profile.max_tokens();
    let temperature = profile.temperature();
    Box::new(move || {
        let invocation = ModelInvocation {
            response_schema: None,
            allow_text_continuation: false,
            context_budget,
            model_name: model_name.clone(),
            system_instruction: String::new(),
            max_tokens,
            reasoning_effort: None,
            reasoning: None,
            temperature,
            // Single use, enforced by the facade; never the agent's turns.
            max_model_turns: 1,
            run_caps: None,
            preamble: None,
            tool_surface: None,
        };
        let bound: Result<BoundModelFacade, ModelFacadeError> =
            facade.bind(adapter, context.as_ref(), model_project_id, invocation);
        let chat = bound?.admitted_chat();
        Ok(StepbackBinding {
            model: chat.model,
            model_name: model_name.clone(),
            config: chat.config,
            budget: Some(budget.clone()),
        })
    })
}

/// Whether any configured I1 indexing toolkit in the snapshot carries Main's
/// frozen index catalog — the only case the index tools' host is worth
/// building (ADR-0030 I1).
pub(super) fn snapshot_carries_index_catalog(snapshot: &AdmittedToolSnapshot<'_>) -> bool {
    snapshot.iter().any(|reference| {
        reference.kind() == FrozenToolKind::Configured
            && ((crate::toolkits::is_index_family(reference.tool_type())
                && reference.indexes().is_some())
                // The `memory` toolkit acts under the same authority (M9).
                || reference.tool_type() == elitea_agent_runtime::toolkits::MEMORY_TOOLKIT_TYPE)
    })
}

/// The run's tool policy with the discovery floor of its Orchestrator
/// configuration (ADR-0080): what the run starts is under the floor, and the
/// tools a person attached to it are judged as before.
fn started_runs_floor(
    policy: Arc<ToolAdmissionPolicy>,
    orchestrator: Option<&super::orchestrator::OrchestratorConfig>,
) -> Arc<ToolAdmissionPolicy> {
    if orchestrator.is_some_and(|config| config.discovery_floor) {
        Arc::new(
            policy
                .as_ref()
                .clone()
                .with_discovery_floor_for_started_runs(),
        )
    } else {
        policy
    }
}

async fn materialize_direct_toolsets(
    snapshot: &AdmittedToolSnapshot<'_>,
    connector: &Arc<dyn McpConnector>,
    policy: &Arc<ToolAdmissionPolicy>,
    mcp_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: &ArtifactToolAuthority,
    index_tools: IndexToolSupport<'_>,
    governed: Option<&Arc<GovernedOperationClient>>,
) -> Result<DirectToolsets, NativeAgentAssemblyError> {
    let crate::toolkits::ConfiguredToolsets {
        toolsets,
        mut delegated_authorization,
        mut left_out,
    } = materialize_configured_toolsets_reporting_refusals_governed(
        snapshot,
        policy,
        mcp_tokens,
        Some(artifacts),
        index_tools,
        governed,
    )
    .await
    .map_err(tool_materialization_error)?;
    let mut sensitive = sensitive_tools_for_kind(
        snapshot,
        FrozenToolKind::Configured,
        &toolsets,
        policy.as_ref(),
    )
    .await?;
    let started_policy = ToolAdmissionPolicy::for_started_run(policy);
    let mut started = if started_policy.discovery_floor() && !policy.discovery_floor() {
        Some(
            sensitive_tools_for_kind(
                snapshot,
                FrozenToolKind::Configured,
                &toolsets,
                started_policy.as_ref(),
            )
            .await?,
        )
    } else {
        None
    };
    // A governed run (#1123): every MCP access token is redeemed through
    // the broker, one listing per connection and one session per call, and
    // no claim-time MCP token is used. A connection it cannot govern is left
    // out and named.
    let (mcp, mcp_authorization) = if let Some(governed) = governed {
        let built = materialize_governed_mcp_toolsets(snapshot, connector, policy, governed)
            .await
            .map_err(|error| mcp_materialization_error(&error))?;
        left_out.extend(built.left_out);
        (built.toolsets, built.delegated_authorization)
    } else {
        materialize_mcp_toolsets_with_tokens_and_authorization(
            snapshot,
            connector.as_ref(),
            policy,
            mcp_tokens,
        )
        .await
        .map_err(|error| mcp_materialization_error(&error))?
    };
    sensitive.merge(
        sensitive_tools_for_kind(snapshot, FrozenToolKind::Mcp, &mcp, policy.as_ref()).await?,
    )?;
    if let Some(started) = started.as_mut() {
        started.merge(
            sensitive_tools_for_kind(snapshot, FrozenToolKind::Mcp, &mcp, started_policy.as_ref())
                .await?,
        )?;
    }
    delegated_authorization
        .merge(mcp_authorization)
        .map_err(|()| invalid_tool_authorization_catalog())?;
    // The tool-call metric tells toolkit and MCP tools apart by the toolset
    // that listed them.
    let mut toolsets = crate::agents::served_tools::served_as(ToolClass::Toolkit, toolsets);
    toolsets.append(&mut crate::agents::served_tools::served_as(
        ToolClass::Mcp,
        mcp,
    ));
    Ok(DirectToolsets {
        toolsets,
        sensitive,
        started,
        delegated_authorization,
        left_out,
    })
}

fn invalid_tool_authorization_catalog() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidConfiguration,
        "the configured delegated authorization catalog is invalid",
    )
}

/// The reasoning effort an output continuation's model call runs at: the one
/// rule, `elitea_llm_wire::thinking::continuation_setting` (pinned by the
/// caller contract's `thinking.continuation` rows).
///
/// - **An explicit level**: the continuation runs at `low`, the SAME knob the
///   model already receives at a lower value (`reasoning_effort`, the minimum
///   thinking budget or adaptive `low`, `enable_thinking: true` on a toggle).
/// - **`off`** (or the stored `none`): it stays off. Turning it into `low`
///   would enable reasoning the user turned off, and `validate_invocation`
///   refuses a thinking setting beside a temperature.
/// - **`auto`**, by the model's `reasoning_control`: off on `toggle` (it has
///   no levels, and `low` would be `enable_thinking: true`); `auto` again on
///   `budget`, which keeps its tool loop's one thinking state; `low` on
///   `effort` and on a model that declares no control; `auto` on a fixed
///   kind, which sends nothing.
/// - **No effort** (the catalogue does not mark the model as one whose
///   thinking can be controlled): NO knob is sent. The cap in
///   `AgentEventProjector::finish_after_eos` ends a second reasoning-only
///   cut.
fn continuation_reasoning_effort(
    effort: ReasoningEffort,
    output_continuation: bool,
    reasoning: Option<super::request::ModelReasoning>,
) -> ModelReasoningEffort {
    if !output_continuation {
        return model_reasoning_effort(effort);
    }
    let setting = model_reasoning_effort(effort).thinking();
    match elitea_llm_wire::thinking::continuation_setting(
        setting,
        reasoning.map(|reasoning| reasoning.control),
    ) {
        elitea_llm_wire::thinking::Thinking::Off => ModelReasoningEffort::None,
        elitea_llm_wire::thinking::Thinking::Low => ModelReasoningEffort::Low,
        elitea_llm_wire::thinking::Thinking::Medium => ModelReasoningEffort::Medium,
        elitea_llm_wire::thinking::Thinking::High => ModelReasoningEffort::High,
        elitea_llm_wire::thinking::Thinking::XHigh => ModelReasoningEffort::XHigh,
        elitea_llm_wire::thinking::Thinking::Max => ModelReasoningEffort::Max,
        elitea_llm_wire::thinking::Thinking::Auto => ModelReasoningEffort::Auto,
    }
}

const fn model_reasoning_effort(effort: ReasoningEffort) -> ModelReasoningEffort {
    match effort {
        ReasoningEffort::Low => ModelReasoningEffort::Low,
        ReasoningEffort::Medium => ModelReasoningEffort::Medium,
        ReasoningEffort::High => ModelReasoningEffort::High,
        ReasoningEffort::XHigh => ModelReasoningEffort::XHigh,
        ReasoningEffort::Max => ModelReasoningEffort::Max,
        ReasoningEffort::None => ModelReasoningEffort::None,
        ReasoningEffort::Auto => ModelReasoningEffort::Auto,
    }
}

fn model_binding_error(error: ModelFacadeError) -> NativeAgentAssemblyError {
    let code = match error {
        ModelFacadeError::InvalidConfiguration => {
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        }
        ModelFacadeError::InvalidInvocation | ModelFacadeError::InvalidClaimContext => {
            NativeAgentAssemblyErrorCode::InvalidInput
        }
        ModelFacadeError::ResourceExhausted => NativeAgentAssemblyErrorCode::ResourceExhausted,
        ModelFacadeError::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
    };
    NativeAgentAssemblyError::new(code, "the ordinary native model could not be bound")
}

pub(super) fn tool_materialization_error(
    error: ToolsetMaterializationError,
) -> NativeAgentAssemblyError {
    let code = match error.code() {
        ToolsetMaterializationErrorCode::InvalidConfiguration => {
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        }
        ToolsetMaterializationErrorCode::UnsupportedToolkit => {
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        }
        ToolsetMaterializationErrorCode::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
        ToolsetMaterializationErrorCode::ResourceExhausted => {
            NativeAgentAssemblyErrorCode::ResourceExhausted
        }
    };
    let assembly =
        NativeAgentAssemblyError::new(code, "the native agent toolsets could not be materialized");
    // A refused setting (#1207 review round 2) on a path with no opening
    // notice: the turn ends as "Configuration type is not supported." and
    // the structured log names the setting.
    match error.refusal_reason() {
        Some(reason) => assembly.with_cause(REFUSED_TOOLKIT_SETTING_CODE, Some(reason)),
        None => assembly,
    }
}

/// Cause code of a toolkit refused for a setting this runtime does not honour.
pub(crate) const REFUSED_TOOLKIT_SETTING_CODE: &str = "toolkit.configuration_setting_refused";

pub(super) fn mcp_materialization_error(
    error: &McpMaterializationError,
) -> NativeAgentAssemblyError {
    let code = match error.code() {
        McpMaterializationErrorCode::InvalidConfiguration => {
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        }
        McpMaterializationErrorCode::UnsupportedAuthority
        | McpMaterializationErrorCode::RetiredSseEndpoint
        | McpMaterializationErrorCode::SavedToolkitRequired
        | McpMaterializationErrorCode::OAuthAppUnattachable => {
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        }
        McpMaterializationErrorCode::AuthorizationRequired => {
            NativeAgentAssemblyErrorCode::AuthorizationFailed
        }
        McpMaterializationErrorCode::ResourceExhausted => {
            NativeAgentAssemblyErrorCode::ResourceExhausted
        }
        McpMaterializationErrorCode::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
    };
    let message = error
        .visible_message()
        .unwrap_or("the native MCP toolsets could not be materialized");
    // #982: the requirement travels with the error so the lifecycle can name
    // the toolkit that challenged instead of failing the turn anonymously.
    NativeAgentAssemblyError::new(code, message).with_authorization(error.authorization().cloned())
}

#[cfg(test)]
mod office_host_need_tests {
    use super::*;
    use crate::toolkits::{FrozenToolSnapshot, ToolAdmissionPolicy};
    use serde_json::json;
    use std::collections::BTreeMap;

    fn carries(tools: &serde_json::Value) -> bool {
        let version = json!({ "tools": tools });
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
        let snapshot =
            FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                .expect("snapshot")
                .apply_policy(policy.as_ref());
        snapshot_carries_office_family(&snapshot)
    }

    fn sharepoint(selected: &[&str]) -> serde_json::Value {
        json!({"id": "00000000-0000-0000-0000-000000000001", "type": "sharepoint", "toolkit_name": "SP", "settings": {
            "sharepoint_configuration": {
                "client_id": "c", "client_secret": "s",
                "site_url": "https://t.sharepoint.com/sites/x",
                "oauth_discovery_endpoint": "https://login.microsoftonline.com/t"
            },
            "selected_tools": selected
        }})
    }

    #[test]
    fn a_sharepoint_toolkit_redeems_the_host_only_for_tools_that_use_it() {
        // Lists, columns, file metadata, OneNote lists and writes use no host.
        assert!(!carries(&json!([sharepoint(&[
            "get_lists",
            "read_list",
            "get_files_list",
            "create_list_item",
            "onenote_get_pages",
            "onenote_create_page"
        ])])));
        // Each reader and the upload do.
        // Every tool the family says uses the host builds it, and no other.
        for tool in elitea_agent_runtime::toolkits::sharepoint_tool_names() {
            assert_eq!(
                carries(&json!([sharepoint(&["get_lists", tool])])),
                elitea_agent_runtime::toolkits::sharepoint_tool_uses_office_host(tool),
                "{tool}"
            );
        }
        assert!(elitea_agent_runtime::toolkits::sharepoint_tool_uses_office_host("upload_file"));
        assert!(!elitea_agent_runtime::toolkits::sharepoint_tool_uses_office_host("get_lists"));
        // The Office families always do; an unrelated toolkit never.
        assert!(carries(
            &json!([{"id": "00000000-0000-0000-0000-000000000002", "type": "pptx", "toolkit_name": "P", "settings": {}}])
        ));
        assert!(!carries(
            &json!([{"id": "00000000-0000-0000-0000-000000000003", "type": "github", "toolkit_name": "G", "settings": {}}])
        ));
    }

    fn artifact(selected: Option<&[&str]>) -> serde_json::Value {
        let mut settings = json!({"bucket": "qa5"});
        if let Some(selected) = selected {
            settings["selected_tools"] = json!(selected);
        }
        json!({"id": "00000000-0000-0000-0000-000000000004", "type": "artifact", "toolkit_name": "Files", "settings": settings})
    }

    /// #3375: an Artifact-only agent that serves `create_new_bucket` builds
    /// the Office host its bucket creation acts through. This is the decision
    /// the ordinary assembly (and the pipeline's) takes from the frozen
    /// snapshot; before, the family's catalogue said no tool needed it, the
    /// host was never built, and the tool answered "no access to the
    /// platform's bucket API" in a web chat.
    #[test]
    fn an_artifact_toolkit_serving_create_new_bucket_builds_the_office_host() {
        // The journey's toolkit, and the product form's whole catalogue.
        assert!(carries(&json!([artifact(Some(&[
            "list_files",
            "read_file",
            "grep_file",
            "get_file_metadata",
            "create_new_bucket",
            "edit_file",
            "delete_file"
        ]))])));
        // An empty or absent selection serves every tool, this one included.
        assert!(carries(&json!([artifact(Some(&[]))])));
        assert!(carries(&json!([artifact(None)])));
        // `read_file` fetches image, PDF and Office bytes through the same
        // host (#4229), so it needs the host on its own.
        assert!(carries(&json!([artifact(Some(&["read_file"]))])));
        // A selection with neither redeems nothing.
        assert!(!carries(&json!([artifact(Some(&[
            "list_files",
            "create_file",
            "delete_file"
        ]))])));
    }
}
