//! Exact pipeline-HITL decision binding over durable ADK session and graph state.

#![allow(dead_code)] // Production pipeline assembly remains capability-gated.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;

use adk_rust::graph::interrupt::INTERRUPT_METADATA_KEY;
use adk_rust::graph::{Checkpointer, State};
use adk_rust::session::Session;
use serde::Deserialize;
use serde_json::{Value, json};

use super::direct_tool::DIRECT_TOOL_RESUME_STATE_KEY;
use super::hitl::HITL_RESUME_STATE_KEY;
use super::llm::LLM_TOOL_RESUME_STATE_KEY;
use super::printer::{
    PRINTER_OUTPUT_STATE_KEY, PRINTER_PAUSE_SCHEMA, PrinterPauseCatalog, PrinterPauseMetadata,
};
use crate::agents::direct_hitl::{
    DirectHitlDecisionSet, DirectHitlError, DirectHitlErrorCode, ResolvedDirectHitlDecision,
    ResolvedDirectHitlStart,
};
use crate::agents::events::{
    PipelineMcpAuthEventBinding, PipelineToolHitlEventBinding, pipeline_application_event_binding,
    pipeline_clarifying_event_binding, pipeline_hitl_event_binding,
    pipeline_mcp_auth_event_binding, pipeline_printer_event_binding, pipeline_tool_event_binding,
};
use crate::agents::request::AgentExecutionPayload;
use crate::toolkits::DelegatedAuthorizationRequirement;

const MAX_COMMENT_BYTES: usize = 8 * 1024;
const MAX_EDIT_BYTES: usize = 64 * 1024;
const MAX_ANSWER_BYTES: usize = 16 * 1_024;
const MAX_IDENTITY_BYTES: usize = 512;

/// Current SDK-compatible continuation of a static Printer checkpoint.
///
/// This is not a HITL decision: any ordinary non-empty user text resumes the
/// exact latest Printer checkpoint, and the text is appended to graph messages
/// before the compiler-owned reset node executes.
pub(crate) struct PrinterContinuation;

#[derive(Clone, Copy, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum PipelineMcpAuthorizationAction {
    Authorize,
    Skip,
}

impl PipelineMcpAuthorizationAction {
    const fn wire_name(self) -> &'static str {
        match self {
            Self::Authorize => "authorize",
            Self::Skip => "skip",
        }
    }
}

const MCP_AUTH_GUARDRAIL_TYPE: &str = "mcp_auth";

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawPipelineMcpAuthorizationDecision {
    interrupt_id: String,
    tool_call_id: String,
    guardrail_type: String,
    action: PipelineMcpAuthorizationAction,
    #[serde(default)]
    value: String,
}

/// The browser card Main consumed for this authorization decision. It is
/// joined to the persisted pause so a foreign or replayed card cannot resume
/// a different call.
struct PipelineMcpAuthorizationCard {
    interrupt_id: String,
    tool_call_id: String,
    action: PipelineMcpAuthorizationAction,
}

impl PipelineMcpAuthorizationCard {
    /// Main's authorization continuation (`continue.go`): a HITL resume with
    /// exactly one `mcp_auth` decision whose action is echoed in `hitl_action`.
    fn from_payload(payload: &AgentExecutionPayload) -> Result<Self, PipelineResumeError> {
        if !payload.hitl_resume || payload.hitl_decisions.len() != 1 {
            return Err(PipelineResumeError::invalid());
        }
        let raw = serde_json::from_value::<RawPipelineMcpAuthorizationDecision>(
            payload.hitl_decisions[0].clone(),
        )
        .map_err(|_| PipelineResumeError::invalid())?;
        if raw.guardrail_type != MCP_AUTH_GUARDRAIL_TYPE
            || !raw.value.is_empty()
            || !valid_identity(&raw.interrupt_id)
            || !valid_identity(&raw.tool_call_id)
            || payload.hitl_action.as_deref() != Some(raw.action.wire_name())
            || payload.hitl_value.as_deref() != Some("")
        {
            return Err(PipelineResumeError::invalid());
        }
        Ok(Self {
            interrupt_id: raw.interrupt_id,
            tool_call_id: raw.tool_call_id,
            action: raw.action,
        })
    }
}

/// True when Main's decision set is exactly one MCP authorization card. Only
/// then may the decision belong to a pipeline-owned MCP authorization pause
/// instead of a nested Application's confirmation.
fn is_single_mcp_authorization_decision(payload: &AgentExecutionPayload) -> bool {
    payload.hitl_decisions.len() == 1
        && payload.hitl_decisions[0]
            .get("guardrail_type")
            .and_then(Value::as_str)
            == Some(MCP_AUTH_GUARDRAIL_TYPE)
}

/// Current authorization continuation for a pipeline-owned MCP pause. Main
/// supplies the claim-fetched token/decline collections and, on the current
/// wire, the consumed card identity; Rust binds the decision to the latest
/// durable graph card, exact server URL and checkpoint before rebuilding the
/// graph.
pub(crate) struct PipelineMcpAuthorizationContinuation {
    action: PipelineMcpAuthorizationAction,
    server_urls: BTreeSet<String>,
    card: Option<PipelineMcpAuthorizationCard>,
}

impl PipelineMcpAuthorizationContinuation {
    pub(crate) fn from_payload(
        payload: &AgentExecutionPayload,
    ) -> Result<Self, PipelineResumeError> {
        if !payload.should_continue
            || payload.checkpoint_id.is_some()
            || payload.auto_approve_sensitive_actions
        {
            return Err(PipelineResumeError::new(
                PipelineResumeErrorCode::UnsupportedCapability,
            ));
        }
        let card = if payload.hitl_resume
            || payload.hitl_action.is_some()
            || payload.hitl_value.is_some()
            || !payload.hitl_decisions.is_empty()
        {
            Some(PipelineMcpAuthorizationCard::from_payload(payload)?)
        } else {
            None
        };
        let has_tokens = !payload.mcp_tokens.is_empty();
        let has_declines = !payload.user_declined_mcp_servers.is_empty();
        let action = match card.as_ref().map(|card| card.action) {
            // The card names the action, so the credential collections must
            // agree with it exactly (the direct-agent authority rule).
            Some(action @ PipelineMcpAuthorizationAction::Authorize)
                if has_tokens && !has_declines =>
            {
                action
            }
            Some(action @ PipelineMcpAuthorizationAction::Skip) if has_declines && !has_tokens => {
                action
            }
            None if has_tokens => PipelineMcpAuthorizationAction::Authorize,
            None if has_declines => PipelineMcpAuthorizationAction::Skip,
            _ => return Err(PipelineResumeError::invalid()),
        };
        let server_urls = match action {
            PipelineMcpAuthorizationAction::Authorize => {
                payload.mcp_tokens.keys().cloned().collect::<BTreeSet<_>>()
            }
            PipelineMcpAuthorizationAction::Skip => payload
                .user_declined_mcp_servers
                .iter()
                .map(declined_server_url)
                .collect::<Option<BTreeSet<_>>>()
                .ok_or_else(PipelineResumeError::invalid)?
                .into_iter()
                .map(ToOwned::to_owned)
                .collect(),
        };
        if server_urls.is_empty()
            || server_urls
                .iter()
                .any(|value| !DelegatedAuthorizationRequirement::valid_token_key(value))
        {
            return Err(PipelineResumeError::invalid());
        }
        Ok(Self {
            action,
            server_urls,
            card,
        })
    }

    pub(crate) async fn resolve(
        self,
        session: &dyn Session,
        checkpointer: &dyn Checkpointer,
        root_agent_name: &str,
        thread_id: &str,
    ) -> Result<PipelineResume, PipelineResumeError> {
        let interrupt = tail_interrupt(session)?;
        self.resolve_event(&interrupt, checkpointer, root_agent_name, thread_id)
            .await
    }

    /// One fan-out card's authorization decision. The credential travels by
    /// reference on the decision and reaches the run only as the token Main
    /// resolved for the run's actor (FU-250): an `authorize` binds exactly the
    /// card's server, so the pause's own requirement must name it.
    pub(crate) fn fanout(
        interrupt_id: &str,
        tool_call_id: &str,
        action: &str,
        server_url: Option<String>,
    ) -> Result<Self, PipelineResumeError> {
        let action = match action {
            "authorize" => PipelineMcpAuthorizationAction::Authorize,
            "skip" => PipelineMcpAuthorizationAction::Skip,
            _ => return Err(PipelineResumeError::invalid()),
        };
        if !valid_identity(interrupt_id) || !valid_identity(tool_call_id) {
            return Err(PipelineResumeError::invalid());
        }
        let server_urls = match (action, server_url) {
            (PipelineMcpAuthorizationAction::Authorize, Some(url)) => BTreeSet::from([url]),
            (PipelineMcpAuthorizationAction::Authorize, None) => {
                return Err(PipelineResumeError::invalid());
            }
            (PipelineMcpAuthorizationAction::Skip, _) => BTreeSet::new(),
        };
        Ok(Self {
            action,
            server_urls,
            card: Some(PipelineMcpAuthorizationCard {
                interrupt_id: interrupt_id.to_owned(),
                tool_call_id: tool_call_id.to_owned(),
                action,
            }),
        })
    }

    /// Resolve against one exact interrupt event: the session tail for a
    /// root pause, or a fan-out child's own pause.
    pub(crate) async fn resolve_event(
        self,
        interrupt: &adk_rust::Event,
        checkpointer: &dyn Checkpointer,
        root_agent_name: &str,
        thread_id: &str,
    ) -> Result<PipelineResume, PipelineResumeError> {
        let binding = pipeline_mcp_auth_event_binding(interrupt, root_agent_name, thread_id)
            .map_err(|_| PipelineResumeError::corrupt())?;
        if self.card.as_ref().is_some_and(|card| {
            card.interrupt_id != binding.interrupt_id()
                || card.tool_call_id != binding.tool_call_id()
        }) {
            return Err(PipelineResumeError::stale());
        }
        let requirement = delegated_requirement(&binding)?;
        if self
            .server_urls
            .iter()
            .any(|key| !requirement.matches_token_key(key))
        {
            return Err(PipelineResumeError::stale());
        }
        let checkpoint = checkpointer
            .load(thread_id)
            .await
            .map_err(|_| PipelineResumeError::dependency())?
            .ok_or_else(PipelineResumeError::stale)?;
        if checkpoint.thread_id != thread_id
            || checkpoint.checkpoint_id != binding.checkpoint_id()
            || checkpoint.pending_nodes.as_slice() != [binding.pending_node_name()]
        {
            return Err(PipelineResumeError::stale());
        }
        if let Some(replay) = binding.llm_replay().cloned() {
            let predecessor = pipeline_leaf_state_entry(
                checkpointer,
                &checkpoint.state,
                binding.nested_checkpoints(),
                binding.node_name(),
                LLM_TOOL_RESUME_STATE_KEY,
            )
            .await?;
            if !replay
                .matches_checkpoint_predecessor(predecessor.as_ref())
                .map_err(|_| PipelineResumeError::corrupt())?
            {
                return Err(PipelineResumeError::stale());
            }
            let requirement = delegated_requirement(&binding)?;
            let resolved = replay
                .resolve_authorization_decision(
                    binding.tool_call_id(),
                    binding.tool_name(),
                    matches!(self.action, PipelineMcpAuthorizationAction::Authorize),
                    &requirement,
                )
                .map_err(|_| PipelineResumeError::corrupt())?;
            return Ok(PipelineResume {
                root_hitl_resume: false,
                state: [(
                    LLM_TOOL_RESUME_STATE_KEY.to_owned(),
                    json!({binding.node_name(): resolved}),
                )]
                .into_iter()
                .collect(),
            });
        }
        validate_direct_tool_authorization_frontier(checkpointer, &checkpoint.state, &binding)
            .await?;
        let action = self.action.wire_name();
        Ok(PipelineResume {
            root_hitl_resume: false,
            state: [(
                DIRECT_TOOL_RESUME_STATE_KEY.to_owned(),
                json!({
                    binding.node_name(): {
                        "definition_digest": binding.definition_digest(),
                        "tool_call_id": binding.tool_call_id(),
                        "argument_digest": binding.argument_digest(),
                        "action": action,
                    }
                }),
            )]
            .into_iter()
            .collect(),
        })
    }
}

/// No direct-tool decision may be pending at a direct MCP authorization
/// pause, except the sensitive approval the same call already consumed: a
/// sensitive tool behind delegated authorization raises this card only after
/// that approval.
async fn validate_direct_tool_authorization_frontier(
    checkpointer: &dyn Checkpointer,
    root_state: &State,
    binding: &PipelineMcpAuthEventBinding,
) -> Result<(), PipelineResumeError> {
    let consumed_approval = sensitive_tool_resume_entry(
        binding.definition_digest(),
        binding.tool_call_id(),
        binding.argument_digest(),
        PipelineHitlAction::Approve,
        "",
    );
    let leaf_at_root = binding.nested_checkpoints().is_empty();
    if !resume_state_is_clear(
        root_state.get(DIRECT_TOOL_RESUME_STATE_KEY),
        leaf_at_root.then_some((binding.node_name(), &consumed_approval)),
    ) {
        return Err(PipelineResumeError::stale());
    }
    validate_nested_checkpoints(
        checkpointer,
        binding.nested_checkpoints(),
        binding.node_name(),
        DIRECT_TOOL_RESUME_STATE_KEY,
        Some(&consumed_approval),
    )
    .await
}

/// The direct-tool resume entry of one sensitive-tool decision. Shared so the
/// authorization pause recognises exactly the approval this module wrote.
fn sensitive_tool_resume_entry(
    definition_digest: &str,
    tool_call_id: &str,
    argument_digest: &str,
    action: PipelineHitlAction,
    value: &str,
) -> Value {
    json!({
        "definition_digest": definition_digest,
        "tool_call_id": tool_call_id,
        "argument_digest": argument_digest,
        "action": action.wire_name(),
        "value": value,
    })
}

fn delegated_requirement(
    binding: &PipelineMcpAuthEventBinding,
) -> Result<DelegatedAuthorizationRequirement, PipelineResumeError> {
    let requirement = DelegatedAuthorizationRequirement::new(
        binding.toolkit_name().to_owned(),
        binding.toolkit_type().to_owned(),
        binding.server_url().to_owned(),
        binding.resource_metadata_url().map(ToOwned::to_owned),
        binding.www_authenticate().map(ToOwned::to_owned),
    )
    .ok_or_else(PipelineResumeError::corrupt)?;
    match binding.resource_metadata() {
        Some(metadata) => requirement.with_resource_metadata(metadata.clone()),
        None => Some(requirement),
    }
    .ok_or_else(PipelineResumeError::corrupt)
}

fn declined_server_url(value: &Value) -> Option<&str> {
    match value {
        Value::String(value) => Some(value),
        Value::Object(value) => value.get("server_url").and_then(Value::as_str),
        _ => None,
    }
}

pub(crate) struct PrinterResumeContext<'a> {
    session: &'a dyn Session,
    checkpointer: &'a dyn Checkpointer,
    root_agent_name: &'a str,
    thread_id: &'a str,
    catalog: &'a PrinterPauseCatalog,
}

impl<'a> PrinterResumeContext<'a> {
    pub(crate) const fn new(
        session: &'a dyn Session,
        checkpointer: &'a dyn Checkpointer,
        root_agent_name: &'a str,
        thread_id: &'a str,
        catalog: &'a PrinterPauseCatalog,
    ) -> Self {
        Self {
            session,
            checkpointer,
            root_agent_name,
            thread_id,
            catalog,
        }
    }
}

impl PrinterContinuation {
    pub(crate) fn from_payload(
        payload: &AgentExecutionPayload,
    ) -> Result<Self, PipelineResumeError> {
        if !payload.should_continue
            || payload.hitl_resume
            || payload.hitl_action.is_some()
            || payload.hitl_value.is_some()
            || !payload.hitl_decisions.is_empty()
            || payload.checkpoint_id.is_some()
            || payload.auto_approve_sensitive_actions
        {
            return Err(PipelineResumeError::new(
                PipelineResumeErrorCode::UnsupportedCapability,
            ));
        }
        Ok(Self)
    }

    /// The continuation for an ORDINARY new message (no `should_continue`).
    ///
    /// The Printer tells the user "To resume the pipeline - type anything...",
    /// and Main sends what they type as an ordinary start: Main has no Printer
    /// continuation kind. The SDK resumes a thread paused at a static
    /// interrupt on any ordinary input (`langraph_agent.py`, the
    /// `_is_at_static_interrupt` branch). The caller uses this constructor only
    /// to probe [`Self::resolve`]: an ordinary message resumes the run only when
    /// the session's LAST event is the exact latest Printer checkpoint of this
    /// thread. Any other state keeps the fresh run.
    pub(crate) const fn ordinary_message() -> Self {
        Self
    }

    /// True when a failed probe means "no Printer pause to resume", so the
    /// ordinary message starts a fresh run. Only a dependency failure is an
    /// error: the run must not restart from the entry point because a read
    /// failed.
    pub(crate) const fn probe_means_fresh_run(error: &PipelineResumeError) -> bool {
        !matches!(error.code, PipelineResumeErrorCode::DependencyUnavailable)
    }

    pub(crate) async fn resolve(
        self,
        context: PrinterResumeContext<'_>,
        user_input: &str,
    ) -> Result<PipelineResume, PipelineResumeError> {
        if user_input.is_empty() || user_input.contains('\0') {
            return Err(PipelineResumeError::invalid());
        }
        let events = context.session.events().all();
        let interrupt_index = events
            .iter()
            .rposition(|event| event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY))
            .ok_or_else(PipelineResumeError::stale)?;
        if interrupt_index + 1 != events.len() {
            return Err(PipelineResumeError::stale());
        }
        let binding = pipeline_printer_event_binding(
            &events[interrupt_index],
            context.root_agent_name,
            context.thread_id,
        )
        .map_err(|_| PipelineResumeError::corrupt())?;
        let metadata = PrinterPauseMetadata {
            schema: PRINTER_PAUSE_SCHEMA.to_owned(),
            node_name: binding.node_name().to_owned(),
            reset_node_name: binding.reset_node_name().to_owned(),
            definition_digest: binding.definition_digest().to_owned(),
            node_digest: binding.node_digest().to_owned(),
        };
        if !context.catalog.contains_exact(&metadata) {
            return Err(PipelineResumeError::stale());
        }
        let checkpoint = context
            .checkpointer
            .load(context.thread_id)
            .await
            .map_err(|_| PipelineResumeError::dependency())?
            .ok_or_else(PipelineResumeError::stale)?;
        if checkpoint.thread_id != context.thread_id
            || checkpoint.checkpoint_id != binding.checkpoint_id()
            || checkpoint.pending_nodes.as_slice() != [binding.reset_node_name()]
            || checkpoint
                .state
                .get(PRINTER_OUTPUT_STATE_KEY)
                .and_then(Value::as_str)
                != Some(binding.output())
        {
            return Err(PipelineResumeError::stale());
        }
        Ok(PipelineResume {
            root_hitl_resume: false,
            state: [
                ("input".to_owned(), Value::String(user_input.to_owned())),
                (
                    "messages".to_owned(),
                    json!([{"role": "user", "content": user_input}]),
                ),
            ]
            .into_iter()
            .collect(),
        })
    }
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum PipelineHitlAction {
    Approve,
    Reject,
    Edit,
    BlockWithComment,
    Answer,
}

impl PipelineHitlAction {
    const fn wire_name(self) -> &'static str {
        match self {
            Self::Approve => "approve",
            Self::Reject => "reject",
            Self::Edit => "edit",
            Self::BlockWithComment => "block_with_comment",
            Self::Answer => "answer",
        }
    }

    const fn graph_action(self) -> &'static str {
        match self {
            Self::Approve => "approve",
            Self::Reject | Self::BlockWithComment => "reject",
            Self::Edit => "edit",
            Self::Answer => "answer",
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawPipelineHitlDecision {
    interrupt_id: String,
    #[serde(default)]
    tool_call_id: String,
    action: PipelineHitlAction,
    #[serde(default)]
    value: String,
}

/// One Main-authorized browser decision before it is joined to durable state.
///
/// It is intentionally non-cloneable and non-debug because an edit or block
/// comment is user content.
pub(crate) struct PipelineHitlDecision {
    interrupt_id: String,
    action: PipelineHitlAction,
    value: String,
}

/// Either configured graph HITL or one direct Toolkit-node confirmation.
pub(crate) enum PipelineContinuationDecision {
    Node(PipelineHitlDecision),
    Sensitive {
        application: DirectHitlDecisionSet,
        tool: Option<PipelineToolDecision>,
        /// Main sends one wire shape for every MCP authorization card; only
        /// the latest durable event tells whether the card belongs to a nested
        /// Application or to a pipeline-owned MCP pause.
        authorization: Option<Box<PipelineMcpAuthorizationContinuation>>,
    },
}

impl PipelineContinuationDecision {
    pub(crate) fn has_delegated_authorization_actions(&self) -> bool {
        matches!(
            self,
            Self::Sensitive { application, .. }
                if application.has_delegated_authorization_actions()
        )
    }

    pub(crate) fn from_payload(
        payload: &AgentExecutionPayload,
    ) -> Result<Self, PipelineResumeError> {
        let raw = payload
            .hitl_decisions
            .first()
            .and_then(Value::as_object)
            .and_then(|decision| decision.get("tool_call_id"))
            .and_then(Value::as_str)
            .unwrap_or_default();
        if raw.is_empty() {
            PipelineHitlDecision::from_payload(payload).map(Self::Node)
        } else {
            let application = DirectHitlDecisionSet::from_payload(payload)
                .map_err(|error| direct_hitl_resume_error(&error))?;
            // An authorization action belongs to the nested application replay.
            // The direct sensitive-tool parser does not accept authorize/skip.
            let tool = (payload.hitl_decisions.len() == 1
                && !application.has_delegated_authorization_actions())
            .then(|| PipelineToolDecision::from_payload(payload))
            .transpose()?;
            // Not fatal here: the same decision may belong to a nested
            // Application, whose own parser above is authoritative. A pipeline
            // MCP pause without a valid card resolves as a stale decision.
            let authorization = is_single_mcp_authorization_decision(payload)
                .then(|| PipelineMcpAuthorizationContinuation::from_payload(payload).ok())
                .flatten()
                .map(Box::new);
            Ok(Self::Sensitive {
                application,
                tool,
                authorization,
            })
        }
    }

    pub(crate) async fn resolve(
        self,
        session: &dyn Session,
        checkpointer: &dyn Checkpointer,
        root_agent_name: &str,
        thread_id: &str,
        owner: &crate::agents::dispatch_journal::DispatchOwner,
    ) -> Result<ResolvedPipelineContinuation, PipelineResumeError> {
        match self {
            Self::Node(decision) => decision
                .resolve(session, checkpointer, root_agent_name, thread_id)
                .await
                .map(ResolvedPipelineContinuation::graph),
            Self::Sensitive {
                application,
                tool,
                authorization,
            } => {
                let events = session.events().all();
                let interrupt = crate::agents::dispatch_journal::continuation_pause(
                    &events,
                    |event| event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY),
                    owner,
                    |pause| pause_interrupt_ids(pause, root_agent_name, thread_id),
                    crate::agents::application_tools::pipeline_continuation_suffix(),
                )
                .ok_or_else(PipelineResumeError::stale)?;
                if let Ok(binding) =
                    pipeline_application_event_binding(interrupt, root_agent_name, thread_id)
                {
                    verify_bound_checkpoints(checkpointer, &binding, thread_id).await?;
                    let ResolvedDirectHitlStart::Nested(decisions) =
                        application
                            .resolve(session)
                            .map_err(|error| direct_hitl_resume_error(&error))?
                    else {
                        return Err(PipelineResumeError::corrupt());
                    };
                    let submitted = decisions
                        .iter()
                        .map(ResolvedDirectHitlDecision::interrupt_id)
                        .collect::<BTreeSet<_>>();
                    let expected = binding
                        .interrupt_ids()
                        .iter()
                        .map(String::as_str)
                        .collect::<BTreeSet<_>>();
                    if submitted.is_empty() || !submitted.is_subset(&expected) {
                        return Err(PipelineResumeError::stale());
                    }
                    let pause_id = interrupt.id.clone();
                    let pause_invocation_id = interrupt.invocation_id.clone();
                    return Ok(ResolvedPipelineContinuation::application(
                        PipelineResume::empty(),
                        PipelineApplicationContinuation {
                            decisions,
                            pause_id,
                            pause_invocation_id,
                            binding,
                            events,
                        },
                    ));
                }
                if let Some(authorization) = authorization {
                    return authorization
                        .resolve(session, checkpointer, root_agent_name, thread_id)
                        .await
                        .map(ResolvedPipelineContinuation::graph);
                }
                // A decision that matches neither an Application pause nor a
                // direct Toolkit card does not belong to the current pause.
                tool.ok_or_else(PipelineResumeError::stale)?
                    .resolve(session, checkpointer, root_agent_name, thread_id)
                    .await
                    .map(ResolvedPipelineContinuation::graph)
            }
        }
    }
}

/// The pause's checkpoint and every nested one it names are still the bound
/// revisions (or their one `Resuming` receipt revision): nothing advanced.
async fn verify_bound_checkpoints(
    checkpointer: &dyn Checkpointer,
    binding: &crate::agents::events::PipelineApplicationHitlEventBinding,
    thread_id: &str,
) -> Result<(), PipelineResumeError> {
    use crate::agents::pipeline::scope_receipts::continues_pause_checkpoint;
    let checkpoint = checkpointer
        .load(thread_id)
        .await
        .map_err(|_| PipelineResumeError::dependency())?
        .ok_or_else(PipelineResumeError::stale)?;
    if checkpoint.thread_id != thread_id
        || !continues_pause_checkpoint(
            &checkpoint,
            binding.checkpoint_id(),
            binding.pending_node_name(),
        )
        || checkpoint.pending_nodes.as_slice() != [binding.pending_node_name()]
    {
        return Err(PipelineResumeError::stale());
    }
    for (index, nested) in binding.nested_checkpoints().iter().enumerate() {
        let checkpoint = checkpointer
            .load(nested.thread_id())
            .await
            .map_err(|_| PipelineResumeError::dependency())?
            .ok_or_else(PipelineResumeError::stale)?;
        let next = binding
            .nested_checkpoints()
            .get(index + 1)
            .map_or(binding.node_name(), |next| next.node_name());
        if checkpoint.thread_id != nested.thread_id()
            || !continues_pause_checkpoint(&checkpoint, nested.checkpoint_id(), next)
            || checkpoint.pending_nodes.as_slice() != [next]
        {
            return Err(PipelineResumeError::stale());
        }
    }
    Ok(())
}

/// The cards of one pipeline Application pause, as the browser saw them.
pub(crate) fn pause_interrupt_ids(
    pause: &adk_rust::Event,
    root_agent_name: &str,
    thread_id: &str,
) -> Option<BTreeSet<String>> {
    pipeline_application_event_binding(pause, root_agent_name, thread_id)
        .ok()
        .map(|binding| binding.interrupt_ids().iter().cloned().collect())
}

pub(crate) struct ResolvedPipelineContinuation {
    resume: PipelineResume,
    application: Option<PipelineApplicationContinuation>,
}

/// The nested Agent decisions of one pipeline Application pause, with the pause
/// they were proven against (one scan and one decode, reused by the caller).
pub(crate) struct PipelineApplicationContinuation {
    pub(crate) decisions: Vec<ResolvedDirectHitlDecision>,
    pub(crate) pause_id: String,
    pub(crate) pause_invocation_id: String,
    pub(crate) binding: crate::agents::events::PipelineApplicationHitlEventBinding,
    /// The session events the pause was proven against.
    pub(crate) events: Vec<adk_rust::Event>,
}

impl ResolvedPipelineContinuation {
    fn graph(resume: PipelineResume) -> Self {
        Self {
            resume,
            application: None,
        }
    }

    fn application(resume: PipelineResume, application: PipelineApplicationContinuation) -> Self {
        Self {
            resume,
            application: Some(application),
        }
    }

    pub(crate) fn into_parts(self) -> (PipelineResume, Option<PipelineApplicationContinuation>) {
        (self.resume, self.application)
    }
}

/// One exact browser decision for a checkpointed Toolkit-node call.
pub(crate) struct PipelineToolDecision {
    interrupt_id: String,
    tool_call_id: String,
    action: PipelineHitlAction,
    value: String,
}

impl PipelineToolDecision {
    fn from_payload(payload: &AgentExecutionPayload) -> Result<Self, PipelineResumeError> {
        if !payload.should_continue
            || !payload.hitl_resume
            || payload.auto_approve_sensitive_actions
            || payload.hitl_decisions.len() != 1
            || payload.checkpoint_id.is_some()
        {
            return Err(PipelineResumeError::new(
                PipelineResumeErrorCode::UnsupportedCapability,
            ));
        }
        let raw = serde_json::from_value::<RawPipelineHitlDecision>(
            payload
                .hitl_decisions
                .first()
                .cloned()
                .ok_or_else(PipelineResumeError::invalid)?,
        )
        .map_err(|_| PipelineResumeError::invalid())?;
        if !valid_identity(&raw.interrupt_id) || !valid_identity(&raw.tool_call_id) {
            return Err(PipelineResumeError::invalid());
        }
        if payload.hitl_action.as_deref() != Some(raw.action.wire_name())
            || payload.hitl_value.as_deref() != Some(raw.value.as_str())
        {
            return Err(PipelineResumeError::invalid());
        }
        match raw.action {
            PipelineHitlAction::Approve | PipelineHitlAction::Reject if !raw.value.is_empty() => {
                return Err(PipelineResumeError::invalid());
            }
            PipelineHitlAction::BlockWithComment
                if raw.value.is_empty()
                    || raw.value.len() > MAX_COMMENT_BYTES
                    || raw.value.contains('\0') =>
            {
                return Err(PipelineResumeError::invalid());
            }
            PipelineHitlAction::Answer
                if raw.value.is_empty()
                    || raw.value.len() > MAX_ANSWER_BYTES
                    || raw.value.contains('\0') =>
            {
                return Err(PipelineResumeError::invalid());
            }
            PipelineHitlAction::Edit => return Err(PipelineResumeError::invalid()),
            _ => {}
        }
        Ok(Self {
            interrupt_id: raw.interrupt_id,
            tool_call_id: raw.tool_call_id,
            action: raw.action,
            value: raw.value,
        })
    }

    async fn resolve(
        self,
        session: &dyn Session,
        checkpointer: &dyn Checkpointer,
        root_agent_name: &str,
        thread_id: &str,
    ) -> Result<PipelineResume, PipelineResumeError> {
        let interrupt = tail_interrupt(session)?;
        self.resolve_event(&interrupt, checkpointer, root_agent_name, thread_id)
            .await
    }

    /// One fan-out card's tool decision (`tool_guard` or `ask_user`), with
    /// the same bounds as the root wire.
    pub(crate) fn fanout(
        interrupt_id: &str,
        tool_call_id: &str,
        action: &str,
        value: &str,
    ) -> Result<Self, PipelineResumeError> {
        let action = match action {
            "approve" => PipelineHitlAction::Approve,
            "reject" => PipelineHitlAction::Reject,
            "block_with_comment" => PipelineHitlAction::BlockWithComment,
            "answer" => PipelineHitlAction::Answer,
            _ => return Err(PipelineResumeError::invalid()),
        };
        let bounded =
            |maximum: usize| !value.is_empty() && value.len() <= maximum && !value.contains('\0');
        if !valid_identity(interrupt_id)
            || !valid_identity(tool_call_id)
            || match action {
                PipelineHitlAction::Approve | PipelineHitlAction::Reject => !value.is_empty(),
                PipelineHitlAction::BlockWithComment => !bounded(MAX_COMMENT_BYTES),
                PipelineHitlAction::Answer => !bounded(MAX_ANSWER_BYTES),
                PipelineHitlAction::Edit => true,
            }
        {
            return Err(PipelineResumeError::invalid());
        }
        Ok(Self {
            interrupt_id: interrupt_id.to_owned(),
            tool_call_id: tool_call_id.to_owned(),
            action,
            value: value.to_owned(),
        })
    }

    /// Resolve against one exact interrupt event (see the MCP variant).
    #[allow(clippy::too_many_lines)] // One linear validation chain binds one persisted interrupt.
    pub(crate) async fn resolve_event(
        self,
        interrupt: &adk_rust::Event,
        checkpointer: &dyn Checkpointer,
        root_agent_name: &str,
        thread_id: &str,
    ) -> Result<PipelineResume, PipelineResumeError> {
        if self.action == PipelineHitlAction::Answer {
            let binding = pipeline_clarifying_event_binding(interrupt, root_agent_name, thread_id)
                .map_err(|_| PipelineResumeError::corrupt())?;
            if binding.interrupt_id() != self.interrupt_id
                || binding.tool_call_id() != self.tool_call_id
            {
                return Err(PipelineResumeError::stale());
            }
            let checkpoint = checkpointer
                .load(thread_id)
                .await
                .map_err(|_| PipelineResumeError::dependency())?
                .ok_or_else(PipelineResumeError::stale)?;
            if checkpoint.thread_id != thread_id
                || checkpoint.checkpoint_id != binding.checkpoint_id()
                || checkpoint.pending_nodes.as_slice() != [binding.pending_node_name()]
            {
                return Err(PipelineResumeError::stale());
            }
            let predecessor = pipeline_leaf_state_entry(
                checkpointer,
                &checkpoint.state,
                binding.nested_checkpoints(),
                binding.node_name(),
                LLM_TOOL_RESUME_STATE_KEY,
            )
            .await?;
            if !binding
                .llm_replay()
                .matches_checkpoint_predecessor(predecessor.as_ref())
                .map_err(|_| PipelineResumeError::corrupt())?
            {
                return Err(PipelineResumeError::stale());
            }
            let resolved = binding
                .llm_replay()
                .clone()
                .resolve_clarifying_answer(binding.tool_call_id(), binding.tool_name(), &self.value)
                .map_err(|_| PipelineResumeError::corrupt())?;
            return Ok(PipelineResume {
                root_hitl_resume: false,
                state: [(
                    LLM_TOOL_RESUME_STATE_KEY.to_owned(),
                    json!({binding.node_name(): resolved}),
                )]
                .into_iter()
                .collect(),
            });
        }
        let binding = pipeline_tool_event_binding(interrupt, root_agent_name, thread_id)
            .map_err(|_| PipelineResumeError::corrupt())?;
        if binding.interrupt_id() != self.interrupt_id
            || binding.tool_call_id() != self.tool_call_id
        {
            return Err(PipelineResumeError::stale());
        }
        let checkpoint = checkpointer
            .load(thread_id)
            .await
            .map_err(|_| PipelineResumeError::dependency())?
            .ok_or_else(PipelineResumeError::stale)?;
        if checkpoint.thread_id != thread_id
            || checkpoint.checkpoint_id != binding.checkpoint_id()
            || checkpoint.pending_nodes.as_slice() != [binding.pending_node_name()]
        {
            return Err(PipelineResumeError::stale());
        }
        if let Some(replay) = binding.llm_replay() {
            let predecessor = pipeline_leaf_state_entry(
                checkpointer,
                &checkpoint.state,
                binding.nested_checkpoints(),
                binding.node_name(),
                LLM_TOOL_RESUME_STATE_KEY,
            )
            .await?;
            if !replay
                .matches_checkpoint_predecessor(predecessor.as_ref())
                .map_err(|_| PipelineResumeError::corrupt())?
            {
                return Err(PipelineResumeError::stale());
            }
            return Ok(PipelineResume {
                root_hitl_resume: false,
                state: tool_decision_state(&binding, self.action, &self.value)?,
            });
        }
        if checkpoint
            .state
            .get(DIRECT_TOOL_RESUME_STATE_KEY)
            .is_some_and(|value| value != &json!({}))
        {
            return Err(PipelineResumeError::stale());
        }
        validate_nested_checkpoints(
            checkpointer,
            binding.nested_checkpoints(),
            binding.node_name(),
            DIRECT_TOOL_RESUME_STATE_KEY,
            None,
        )
        .await?;
        Ok(PipelineResume {
            root_hitl_resume: false,
            state: tool_decision_state(&binding, self.action, &self.value)?,
        })
    }
}

/// The resume state of one tool decision, once its pause is proven against the
/// checkpoint: an LLM node replays its call; a tool node, and a node the
/// discovery floor asked about, take the decision itself.
fn tool_decision_state(
    binding: &PipelineToolHitlEventBinding,
    action: PipelineHitlAction,
    value: &str,
) -> Result<State, PipelineResumeError> {
    let (key, entry) = if let Some(replay) = binding.llm_replay().cloned() {
        let denial_comment = (action == PipelineHitlAction::BlockWithComment).then_some(value);
        let resolved = replay
            .resolve_decision(
                binding.tool_call_id(),
                binding.tool_name(),
                action == PipelineHitlAction::Approve,
                denial_comment,
                (
                    binding.toolkit_name(),
                    binding.toolkit_type(),
                    binding.action_label(),
                ),
            )
            .map_err(|_| PipelineResumeError::corrupt())?;
        (LLM_TOOL_RESUME_STATE_KEY, json!(resolved))
    } else {
        (
            DIRECT_TOOL_RESUME_STATE_KEY,
            json!(sensitive_tool_resume_entry(
                binding.definition_digest(),
                binding.tool_call_id(),
                binding.argument_digest(),
                action,
                value,
            )),
        )
    };
    Ok([(key.to_owned(), json!({ binding.node_name(): entry }))]
        .into_iter()
        .collect())
}

/// The resume state of one tool decision of a pipeline an Agent called as a
/// tool. `leaf` is the state of the checkpoint the paused node waits in, taken
/// from the pause's own proven family: a decision already in it is stale.
pub(crate) fn pipeline_tool_resume_state(
    binding: &PipelineToolHitlEventBinding,
    leaf: &State,
    wire_action: &str,
    value: &str,
) -> Result<State, PipelineResumeError> {
    let action = match wire_action {
        "approve" => PipelineHitlAction::Approve,
        "reject" => PipelineHitlAction::Reject,
        "block_with_comment" => PipelineHitlAction::BlockWithComment,
        _ => return Err(PipelineResumeError::stale()),
    };
    if let Some(replay) = binding.llm_replay() {
        let predecessor = leaf
            .get(LLM_TOOL_RESUME_STATE_KEY)
            .and_then(Value::as_object)
            .and_then(|values| values.get(binding.node_name()));
        if !replay
            .matches_checkpoint_predecessor(predecessor)
            .map_err(|_| PipelineResumeError::corrupt())?
        {
            return Err(PipelineResumeError::stale());
        }
    } else if !resume_state_is_clear(leaf.get(DIRECT_TOOL_RESUME_STATE_KEY), None) {
        return Err(PipelineResumeError::stale());
    }
    tool_decision_state(binding, action, value)
}

async fn pipeline_leaf_state_entry(
    checkpointer: &dyn Checkpointer,
    root_state: &State,
    nested: &[crate::agents::events::NestedPipelineCheckpoint],
    leaf_pending_node: &str,
    state_key: &str,
) -> Result<Option<Value>, PipelineResumeError> {
    let mut leaf_state = root_state.clone();
    for (index, nested_checkpoint) in nested.iter().enumerate() {
        let pending_node = nested
            .get(index + 1)
            .map_or(leaf_pending_node, |checkpoint| checkpoint.node_name());
        let checkpoint = checkpointer
            .load(nested_checkpoint.thread_id())
            .await
            .map_err(|_| PipelineResumeError::dependency())?
            .ok_or_else(PipelineResumeError::stale)?;
        if checkpoint.thread_id != nested_checkpoint.thread_id()
            || checkpoint.checkpoint_id != nested_checkpoint.checkpoint_id()
            || checkpoint.pending_nodes.as_slice() != [pending_node]
        {
            return Err(PipelineResumeError::stale());
        }
        leaf_state = checkpoint.state;
    }
    Ok(leaf_state
        .get(state_key)
        .and_then(Value::as_object)
        .and_then(|values| values.get(leaf_pending_node))
        .cloned())
}

impl PipelineHitlDecision {
    /// Admit the current single pipeline-HITL continuation envelope.
    pub(crate) fn from_payload(
        payload: &AgentExecutionPayload,
    ) -> Result<Self, PipelineResumeError> {
        if !payload.should_continue
            || !payload.hitl_resume
            || payload.auto_approve_sensitive_actions
            || payload.hitl_decisions.len() != 1
            || payload.checkpoint_id.is_some()
        {
            return Err(PipelineResumeError::new(
                PipelineResumeErrorCode::UnsupportedCapability,
            ));
        }
        let raw = serde_json::from_value::<RawPipelineHitlDecision>(
            payload
                .hitl_decisions
                .first()
                .cloned()
                .ok_or_else(PipelineResumeError::invalid)?,
        )
        .map_err(|_| PipelineResumeError::invalid())?;
        if !valid_identity(&raw.interrupt_id) || !raw.tool_call_id.is_empty() {
            return Err(PipelineResumeError::invalid());
        }
        if payload.hitl_action.as_deref() != Some(raw.action.wire_name())
            || payload.hitl_value.as_deref() != Some(raw.value.as_str())
        {
            return Err(PipelineResumeError::invalid());
        }
        match raw.action {
            PipelineHitlAction::Approve | PipelineHitlAction::Reject if !raw.value.is_empty() => {
                return Err(PipelineResumeError::invalid());
            }
            PipelineHitlAction::Edit
                if raw.value.is_empty()
                    || raw.value.len() > MAX_EDIT_BYTES
                    || raw.value.contains('\0') =>
            {
                return Err(PipelineResumeError::invalid());
            }
            PipelineHitlAction::BlockWithComment
                if raw.value.is_empty()
                    || raw.value.len() > MAX_COMMENT_BYTES
                    || raw.value.contains('\0') =>
            {
                return Err(PipelineResumeError::invalid());
            }
            _ => {}
        }
        Ok(Self {
            interrupt_id: raw.interrupt_id,
            action: raw.action,
            value: raw.value,
        })
    }

    /// Resolve this decision against the latest persisted pause and checkpoint.
    pub(crate) async fn resolve(
        self,
        session: &dyn Session,
        checkpointer: &dyn Checkpointer,
        root_agent_name: &str,
        thread_id: &str,
    ) -> Result<PipelineResume, PipelineResumeError> {
        let interrupt = tail_interrupt(session)?;
        self.resolve_event(&interrupt, checkpointer, root_agent_name, thread_id)
            .await
    }

    /// One fan-out card's HITL-node decision, with the root wire's bounds.
    pub(crate) fn fanout(
        interrupt_id: &str,
        action: &str,
        value: &str,
    ) -> Result<Self, PipelineResumeError> {
        let action = match action {
            "approve" => PipelineHitlAction::Approve,
            "reject" => PipelineHitlAction::Reject,
            "edit" => PipelineHitlAction::Edit,
            "block_with_comment" => PipelineHitlAction::BlockWithComment,
            _ => return Err(PipelineResumeError::invalid()),
        };
        let bounded =
            |maximum: usize| !value.is_empty() && value.len() <= maximum && !value.contains('\0');
        if !valid_identity(interrupt_id)
            || match action {
                PipelineHitlAction::Approve | PipelineHitlAction::Reject => !value.is_empty(),
                PipelineHitlAction::Edit => !bounded(MAX_EDIT_BYTES),
                PipelineHitlAction::BlockWithComment => !bounded(MAX_COMMENT_BYTES),
                PipelineHitlAction::Answer => true,
            }
        {
            return Err(PipelineResumeError::invalid());
        }
        Ok(Self {
            interrupt_id: interrupt_id.to_owned(),
            action,
            value: value.to_owned(),
        })
    }

    /// Resolve against one exact interrupt event (see the MCP variant).
    pub(crate) async fn resolve_event(
        self,
        interrupt: &adk_rust::Event,
        checkpointer: &dyn Checkpointer,
        root_agent_name: &str,
        thread_id: &str,
    ) -> Result<PipelineResume, PipelineResumeError> {
        let binding = pipeline_hitl_event_binding(interrupt, root_agent_name, thread_id)
            .map_err(|_| PipelineResumeError::corrupt())?;
        if binding.interrupt_id() != self.interrupt_id
            || !binding.allows(self.action.graph_action())
        {
            return Err(PipelineResumeError::stale());
        }
        let checkpoint = checkpointer
            .load(thread_id)
            .await
            .map_err(|_| PipelineResumeError::dependency())?
            .ok_or_else(PipelineResumeError::stale)?;
        if checkpoint.thread_id != thread_id
            || checkpoint.checkpoint_id != binding.checkpoint_id()
            || checkpoint.pending_nodes.as_slice() != [binding.pending_node_name()]
            || checkpoint
                .state
                .get(HITL_RESUME_STATE_KEY)
                .is_some_and(|value| value != &json!({}))
        {
            return Err(PipelineResumeError::stale());
        }
        validate_nested_checkpoints(
            checkpointer,
            binding.nested_checkpoints(),
            binding.node_name(),
            HITL_RESUME_STATE_KEY,
            None,
        )
        .await?;
        let value = if self.action == PipelineHitlAction::Edit {
            Value::String(self.value)
        } else {
            Value::String(String::new())
        };
        Ok(PipelineResume {
            root_hitl_resume: binding.nested_checkpoints().is_empty()
                && binding.node_name() == binding.pending_node_name(),
            state: [(
                HITL_RESUME_STATE_KEY.to_owned(),
                json!({
                    binding.node_name(): {
                        "definition_digest": binding.definition_digest(),
                        "action": self.action.graph_action(),
                        "value": value,
                    }
                }),
            )]
            .into_iter()
            .collect(),
        })
    }
}

/// One checkpoint-proven resume state consumed by a fresh graph agent.
pub(crate) struct PipelineResume {
    root_hitl_resume: bool,
    state: State,
}

impl PipelineResume {
    pub(crate) fn empty() -> Self {
        Self {
            root_hitl_resume: false,
            state: State::new(),
        }
    }

    #[cfg(test)]
    pub(crate) const fn state(&self) -> &State {
        &self.state
    }

    pub(super) fn terminal_decision(&self) -> Option<(&str, super::hitl::HitlAction)> {
        if !self.root_hitl_resume {
            return None;
        }
        let decisions = self.state.get(HITL_RESUME_STATE_KEY)?.as_object()?;
        if decisions.len() != 1 {
            return None;
        }
        let (node, decision) = decisions.iter().next()?;
        let action = serde_json::from_value(decision.get("action")?.clone()).ok()?;
        Some((node.as_str(), action))
    }

    /// One already checkpoint-proven resume state built outside this module.
    ///
    /// #973: an ordinary agent that calls a saved pipeline as a TOOL proves the
    /// same three things this module's own resolvers prove — the card, the node
    /// identity and the pending checkpoint — but against the pipeline child's
    /// own pause rather than against a root graph thread, so it builds the
    /// state with [`pipeline_hitl_resume_state`] and hands it here.
    pub(crate) const fn from_state(state: State) -> Self {
        Self {
            state,
            root_hitl_resume: true,
        }
    }

    pub(super) const fn from_text_state(state: State) -> Self {
        Self {
            root_hitl_resume: false,
            state,
        }
    }

    /// A nested static selection delivers text only to its proven leaf. Keep
    /// every ancestor's original input/task stable for activation and receipt proof.
    pub(crate) fn preserve_descendant_static_inputs(mut self) -> Self {
        if self
            .state
            .contains_key(super::static_pause::STATIC_TEXT_RESUME_STATE_KEY)
        {
            self.state.remove("input");
            self.state.remove("messages");
        }
        self
    }

    pub(super) fn static_after_checkpoints(&self) -> BTreeMap<String, String> {
        self.state
            .get(super::static_pause::STATIC_AFTER_CHECKPOINTS_STATE_KEY)
            .and_then(|value| serde_json::from_value(value.clone()).ok())
            .unwrap_or_default()
    }

    pub(super) fn into_state(self) -> State {
        self.state
    }
}

/// The exact HITL resume channel entry one browser decision places on a
/// pipeline's own `hitl` node.
///
/// Shared with [`PipelineHitlDecision::resolve`] in shape so a pipeline chatted
/// with directly and the same pipeline invoked as an agent's tool cannot
/// disagree about what "approve" means. `graph_action` is the graph-side name
/// (`block_with_comment` collapses to `reject`), and the digest is the one the
/// stored node published on its card, so a node edited between the pause and
/// the decision is refused by `HitlDecision::parse` rather than re-routed.
#[must_use]
pub(crate) fn pipeline_hitl_resume_state(
    node_name: &str,
    definition_digest: &str,
    graph_action: &str,
    value: &str,
) -> State {
    [(
        HITL_RESUME_STATE_KEY.to_owned(),
        json!({
            node_name: {
                "definition_digest": definition_digest,
                "action": graph_action,
                "value": value,
            }
        }),
    )]
    .into_iter()
    .collect()
}

/// The graph-side action name one browser action selects, or `None` when the
/// action is not one a pipeline `hitl` node routes.
#[must_use]
pub(crate) fn pipeline_hitl_graph_action(wire_action: &str) -> Option<&'static str> {
    match wire_action {
        "approve" => Some(PipelineHitlAction::Approve.graph_action()),
        "reject" => Some(PipelineHitlAction::Reject.graph_action()),
        "edit" => Some(PipelineHitlAction::Edit.graph_action()),
        "block_with_comment" => Some(PipelineHitlAction::BlockWithComment.graph_action()),
        _ => None,
    }
}

fn direct_hitl_resume_error(error: &DirectHitlError) -> PipelineResumeError {
    match error.code() {
        DirectHitlErrorCode::InvalidInput | DirectHitlErrorCode::ResourceExhausted => {
            PipelineResumeError::invalid()
        }
        DirectHitlErrorCode::UnsupportedCapability => {
            PipelineResumeError::new(PipelineResumeErrorCode::UnsupportedCapability)
        }
        DirectHitlErrorCode::MayHaveStarted => {
            PipelineResumeError::new(PipelineResumeErrorCode::MayHaveStarted)
        }
        DirectHitlErrorCode::StaleDecision => PipelineResumeError::stale(),
        DirectHitlErrorCode::CorruptSession => PipelineResumeError::corrupt(),
    }
}

/// `leaf_consumed` is the only entry the leaf checkpoint may still hold for
/// `leaf_pending_node` (see [`resume_state_is_clear`]).
async fn validate_nested_checkpoints(
    checkpointer: &dyn Checkpointer,
    nested: &[crate::agents::events::NestedPipelineCheckpoint],
    leaf_pending_node: &str,
    resume_state_key: &str,
    leaf_consumed: Option<&Value>,
) -> Result<(), PipelineResumeError> {
    for (index, nested_checkpoint) in nested.iter().enumerate() {
        let next = nested.get(index + 1);
        let pending_node = next.map_or(leaf_pending_node, |checkpoint| checkpoint.node_name());
        let checkpoint = checkpointer
            .load(nested_checkpoint.thread_id())
            .await
            .map_err(|_| PipelineResumeError::dependency())?
            .ok_or_else(PipelineResumeError::stale)?;
        let consumed = leaf_consumed
            .filter(|_| next.is_none())
            .map(|entry| (leaf_pending_node, entry));
        if checkpoint.thread_id != nested_checkpoint.thread_id()
            || checkpoint.checkpoint_id != nested_checkpoint.checkpoint_id()
            || checkpoint.pending_nodes.as_slice() != [pending_node]
            || !resume_state_is_clear(checkpoint.state.get(resume_state_key), consumed)
        {
            return Err(PipelineResumeError::stale());
        }
    }
    Ok(())
}

/// True when a resume map holds no pending decision.
///
/// `consumed` names the one `(node, entry)` that may remain: an interrupted
/// node's own state updates are never checkpointed, so a direct tool that was
/// approved and then raised an authorization card still carries the approval
/// it consumed.
fn resume_state_is_clear(value: Option<&Value>, consumed: Option<(&str, &Value)>) -> bool {
    match value {
        None => true,
        Some(Value::Object(entries)) => {
            entries.is_empty()
                || consumed.is_some_and(|(node, entry)| {
                    entries.len() == 1 && entries.get(node) == Some(entry)
                })
        }
        Some(_) => false,
    }
}

/// The latest session event, when it is the graph interrupt a decision answers.
fn tail_interrupt(session: &dyn Session) -> Result<adk_rust::Event, PipelineResumeError> {
    let mut events = session.events().all();
    let interrupt_index = events
        .iter()
        .rposition(|event| event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY))
        .ok_or_else(PipelineResumeError::stale)?;
    if interrupt_index + 1 != events.len() {
        return Err(PipelineResumeError::stale());
    }
    Ok(events.swap_remove(interrupt_index))
}

fn valid_identity(value: &str) -> bool {
    !value.is_empty() && value.len() <= MAX_IDENTITY_BYTES && !value.chars().any(char::is_control)
}

/// Stable pipeline-HITL restart failure.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum PipelineResumeErrorCode {
    InvalidInput,
    UnsupportedCapability,
    StaleDecision,
    CorruptSession,
    DependencyUnavailable,
    /// An approved call was dispatched without a recorded outcome.
    MayHaveStarted,
}

impl PipelineResumeErrorCode {
    #[must_use]
    pub(crate) const fn as_str(self) -> &'static str {
        match self {
            Self::InvalidInput => "pipeline_hitl.invalid_input",
            Self::UnsupportedCapability => "pipeline_hitl.unsupported_capability",
            Self::StaleDecision => "pipeline_hitl.stale_decision",
            Self::CorruptSession => "pipeline_hitl.corrupt_session",
            Self::DependencyUnavailable => "pipeline_hitl.dependency_unavailable",
            Self::MayHaveStarted => "pipeline_hitl.may_have_started",
        }
    }
}

/// Data-free public error; the source event and decision are never formatted.
pub(crate) struct PipelineResumeError {
    code: PipelineResumeErrorCode,
}

impl PipelineResumeError {
    const fn new(code: PipelineResumeErrorCode) -> Self {
        Self { code }
    }

    pub(super) const fn invalid() -> Self {
        Self::new(PipelineResumeErrorCode::InvalidInput)
    }

    pub(crate) const fn stale() -> Self {
        Self::new(PipelineResumeErrorCode::StaleDecision)
    }

    pub(super) const fn corrupt() -> Self {
        Self::new(PipelineResumeErrorCode::CorruptSession)
    }

    pub(super) const fn dependency() -> Self {
        Self::new(PipelineResumeErrorCode::DependencyUnavailable)
    }

    #[must_use]
    pub(crate) const fn code(&self) -> PipelineResumeErrorCode {
        self.code
    }
}

impl fmt::Debug for PipelineResumeError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("PipelineResumeError")
            .field("code", &self.code)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for PipelineResumeError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("the pipeline HITL decision could not be resolved")
    }
}

impl std::error::Error for PipelineResumeError {}

#[cfg(test)]
mod predecessor_tests {
    use serde_json::json;

    use super::resume_state_is_clear;

    #[test]
    fn only_the_exact_consumed_approval_of_the_leaf_node_may_remain() {
        let approval =
            json!({"tool_call_id": "pipeline:lookup:0", "action": "approve", "value": ""});
        let consumed = Some(("lookup", &approval));
        assert!(resume_state_is_clear(None, None));
        assert!(resume_state_is_clear(Some(&json!({})), None));
        assert!(resume_state_is_clear(
            Some(&json!({"lookup": approval})),
            consumed
        ));
        // Without an allowed predecessor any pending entry is a stale pause.
        assert!(!resume_state_is_clear(
            Some(&json!({"lookup": approval})),
            None
        ));
        // A different node, a different decision or an extra entry is refused.
        assert!(!resume_state_is_clear(
            Some(&json!({"other": approval})),
            consumed
        ));
        let rejected =
            json!({"tool_call_id": "pipeline:lookup:0", "action": "reject", "value": ""});
        assert!(!resume_state_is_clear(
            Some(&json!({"lookup": rejected})),
            consumed
        ));
        assert!(!resume_state_is_clear(
            Some(&json!({"lookup": approval, "other": approval})),
            consumed
        ));
        assert!(!resume_state_is_clear(Some(&json!([])), consumed));
    }
}
