//! The runtime's sub-agents on a cloud turn (#1226): this worker's
//! [`SubAgentHost`].
//!
//! Bound when the agent version or the conversation enables `subagents`,
//! and on every cloud-executor workspace turn (ADR-0034), the same four
//! tools the desktop offers. A child calls the model facade under the
//! turn's own claim context (the same execution, so the spend is the turn's
//! and the gateway's budget covers it), with the agent's model and controls
//! and its own system prompt. It is offered the turn's bound toolsets, which
//! the runtime filters to the read-only tools; this host also leaves out the
//! nested applications (one depth budget: a sub-agent never runs an
//! application child) and every tool
//! that needs a confirmation or a delegated authorization (a child has no
//! way to ask).
//!
//! # Profiles, briefs and the record (#1614)
//!
//! A `spawn_agent` brief is checked against the creator's own view of this
//! turn ([`BriefView`]): an excerpt must quote, exactly (each run of
//! whitespace read as one space), the text the model reads of a message it
//! was shown with a `[message m-...]` line (#1831), by that short id: a
//! user-role history entry of the reader's `chat_history_refs`, or this
//! turn's question; an attachment must be one
//! of this turn's input attachments (`att-` ids); a memory entry must have
//! been returned by `recall` earlier in the turn. Each spawn and its end go
//! into the execution's sub-agent ledger, which the settlement path reports
//! to Main (`ReportEphemeralAgents`).
//!
//! # The live lane (#1823)
//!
//! Each child's start (with its display name and avatar key), its own tool
//! calls and results, its text and its end also go to the ledger's
//! [`super::subagent_lane::SubAgentLane`], which the run's event loop
//! projects as `agent_subagent` frames on the run's own output stream: the
//! lane a client shows under the `spawn_agent` row. They are not trace steps
//! of the parent: the parent's `spawn_agent` and `wait_agent` calls and
//! their results are. Children stop with the run (the toolset that owns them is dropped
//! with the agent), so a turn that pauses for a person and resumes under a
//! new claim starts with none.
//!
//! # Depth and model (ADR-0050 decision 4, #1824, #1825)
//!
//! The run's frozen sub-agent policy sets the depth: with 2 a child gets
//! the four tools too, inside the run's budget, and its children never do.
//! A `profile.model` must be one of the policy's models, which Main froze
//! from the project catalogue the agent's own model came from; the child
//! then calls that model with its limits, adapter and thinking control,
//! under the same claim (so the same budget gate and egress). Any other
//! name is refused with `SUBAGENT_MODEL_NOT_ALLOWED`.

use elitea_object_ids::ProjectId;
use std::collections::{BTreeSet, HashMap};
use std::sync::{Arc, Mutex};

use adk_rust::agent::{LlmAgentBuilder, ToolCallConfirmation};
use adk_rust::{Agent, Event, GenerateContentConfig, Llm, Toolset};
use async_trait::async_trait;
use elitea_agent_runtime::delegation::DelegationScope;
use elitea_agent_runtime::host::{HostError, HostErrorCode};
use elitea_agent_runtime::subagents::message_ref::normalize_whitespace;
use elitea_agent_runtime::subagents::profile::{
    BRIEF_ATTACHMENT_NOT_READABLE, BRIEF_EXCERPT_NOT_VISIBLE, BRIEF_MEMORY_NOT_RECALLED,
};
use elitea_agent_runtime::subagents::{
    Brief, BudgetedLlm, CheckedBrief, ChildIdentity, ChildPause, ChildReport, ChildStatus,
    ChildToolset, Counters, MAX_CHILD_STEPS, SubAgentConfig, SubAgentHost, SubAgents,
};
use elitea_agent_runtime::tool_envelope::{RequestedTool, SubAgentGrant};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tokio::sync::mpsc;

use super::assembly::{OrdinaryModelProvider, SummaryModelProfile};
use super::direct_hitl::DirectHitlRunInput;
use super::internal_tools::{ASK_USER_TOOL_NAME, InternalToolCatalog};
use super::sensitive_tools::SensitiveToolCatalog;
use crate::transport::model_facade::{ModelAdapterKind, ModelFacade, ModelInvocation};
use crate::transport::runtime_context::ClaimScopedEliteaContext;

/// Private `provider_metadata` key carrying sub-agent identity (`display_name`,
/// `model_name`, `agent_id`) on descendant pause events, stripped before UI/trace projection.
pub(crate) const SUBAGENT_PAUSE_META_KEY: &str = "elitea.subagent_pause_meta.v1";

/// Private `provider_metadata` key carrying the JSON-encoded [`RetainedSubagentPause`]
/// on persisted root confirmation events, stripped before UI/trace projection.
pub(crate) const SUBAGENT_RETAINED_PAUSE_KEY: &str = "elitea.subagent_retained_pause.v1";

const SUBAGENT_PAUSE_CHANNEL_CAPACITY: usize = 32;

const fn default_pause_depth() -> u32 {
    1
}

const fn default_remaining_steps() -> u32 {
    1
}

/// Retained pause state for an ephemeral sub-agent awaiting HITL confirmation or clarification.
#[derive(Clone, Debug, Serialize, Deserialize)]
pub(crate) struct RetainedSubagentPause {
    pub(crate) child_agent_id: String,
    pub(crate) child_label: Option<String>,
    pub(crate) display_name: Option<String>,
    pub(crate) model_name: Option<String>,
    pub(crate) system_instruction: String,
    pub(crate) parent_call_id: String,
    pub(crate) parent_wait_call_id: String,
    pub(crate) parent_wait_args: Value,
    pub(crate) tool_name: String,
    pub(crate) tool_call_id: String,
    pub(crate) arguments: Value,
    pub(crate) confirmation_invocation_id: String,
    pub(crate) wait_results: Vec<Value>,
    pub(crate) session_events: Vec<Event>,
    #[serde(default = "default_pause_depth")]
    pub(crate) depth: u32,
    #[serde(default)]
    pub(crate) isolated: bool,
    #[serde(default)]
    pub(crate) requested_tools: Option<Vec<String>>,
    #[serde(default)]
    pub(crate) ancestor_tools: Vec<Vec<String>>,
    #[serde(default = "default_remaining_steps")]
    pub(crate) remaining_steps: u32,
    #[serde(default)]
    pub(crate) remaining_input_tokens: u64,
}

/// Live signal emitted by `WorkerSubAgents::paused` when `wait_agent` encounters a paused child.
#[derive(Clone)]
pub(crate) struct SubAgentPauseNotice {
    pub(crate) child: ChildIdentity,
    pub(crate) pause: ChildPause,
    pub(crate) model_name: Option<String>,
    pub(crate) system_instruction: String,
    pub(crate) parent_wait_call_id: String,
}

#[derive(Clone)]
pub(crate) struct SubAgentPauseSignal {
    tx: mpsc::Sender<SubAgentPauseNotice>,
}

impl SubAgentPauseSignal {
    pub(crate) fn send(&self, notice: SubAgentPauseNotice) {
        if let Err(err) = self.tx.try_send(notice) {
            tracing::warn!(
                event = "subagent_pause_signal_dropped",
                error = %err,
                "sub-agent interactive pause notice dropped"
            );
        }
    }
}

pub(crate) struct SubAgentPauseReceiver {
    pub(crate) inner: tokio::sync::Mutex<Option<mpsc::Receiver<SubAgentPauseNotice>>>,
}

pub(crate) fn subagent_pause_channel() -> (SubAgentPauseSignal, SubAgentPauseReceiver) {
    let (tx, rx) = mpsc::channel(SUBAGENT_PAUSE_CHANNEL_CAPACITY);
    (
        SubAgentPauseSignal { tx },
        SubAgentPauseReceiver {
            inner: tokio::sync::Mutex::new(Some(rx)),
        },
    )
}

/// Toolsets a child is never offered, by name.
pub(crate) const WITHHELD_TOOLSETS: [&str; 5] = [
    "elitea_nested_applications",
    // A child gets its own `read_tools` and `call_tool` (ADR-0073).
    elitea_agent_runtime::tool_deferral::TOOLSET_NAME,
    super::orchestrator::ORCHESTRATOR_TOOLSET_NAME,
    elitea_agent_runtime::subagents::TOOLSET_NAME,
    elitea_agent_runtime::planner::TOOLSET_NAME,
];

/// One message a brief's excerpt may quote (#1831).
pub(crate) struct QuotableMessage {
    /// The short id the model reads on its `[message m-...]` line.
    pub(crate) short_id: String,
    /// The chat message uuid it stands for, for the record.
    pub(crate) message_id: String,
    /// The text the model reads after the id line, whitespace-normalized.
    pub(crate) text: String,
}

/// `text` whitespace-normalized, kept as it is when it already is (the
/// plan's view builds it so, #1832): no second copy of the history.
fn normalized(text: String) -> String {
    let already = !text.starts_with(' ')
        && !text.ends_with(' ')
        && !text.contains("  ")
        && !text.chars().any(|c| c.is_whitespace() && c != ' ');
    if already {
        text
    } else {
        normalize_whitespace(&text)
    }
}

/// What the creator (the turn's root agent) itself sees, for checking a
/// brief: its history by message, this turn's attachments by id, and the
/// memory entries it recalled.
#[derive(Default)]
pub(crate) struct BriefView {
    /// Each quotable message, in order
    /// (`OrdinaryNativeAgentPlan::tag_message_refs`).
    pub(crate) history: Vec<QuotableMessage>,
    /// This turn's input attachments: id and display name.
    pub(crate) attachments: Vec<(String, String)>,
    /// The memory entries given this turn: what Main recalled into the
    /// instructions (#1826) and what `recall` returned, less what `forget`
    /// deleted; `None` without agent memory.
    pub(crate) recalled: Option<Arc<super::agent_memory_tools::RecalledEntries>>,
}

impl BriefView {
    /// The view of this turn. `history` is each quotable message's short
    /// id, chat message uuid and text as the model reads it.
    pub(crate) fn new(
        history: Vec<(String, String, String)>,
        attachments: &[super::attachments::AttachmentReference],
        recalled: Option<Arc<super::agent_memory_tools::RecalledEntries>>,
    ) -> Self {
        Self {
            history: history
                .into_iter()
                .map(|(short_id, message_id, text)| QuotableMessage {
                    short_id,
                    message_id,
                    text: normalized(text),
                })
                .collect(),
            attachments: attachments
                .iter()
                .map(|reference| {
                    (
                        super::attachment_context::attachment_id(reference),
                        super::attachment_context::display_name(reference.name()),
                    )
                })
                .collect(),
            recalled,
        }
    }

    /// ADR-0050 decision 9d: every reference of `brief` is in this view.
    pub(crate) fn check(&self, brief: &Brief) -> Result<CheckedBrief, &'static str> {
        let mut message_ids: Vec<(String, String)> = Vec::new();
        for excerpt in &brief.excerpts {
            // `spawn_agent` admits no empty or blank quote.
            let quote = normalize_whitespace(&excerpt.quote);
            let message = self
                .history
                .iter()
                .find(|message| {
                    message.short_id == excerpt.message_id && message.text.contains(quote.as_str())
                })
                .ok_or(BRIEF_EXCERPT_NOT_VISIBLE)?;
            if !message_ids
                .iter()
                .any(|(short, _)| *short == message.short_id)
            {
                message_ids.push((message.short_id.clone(), message.message_id.clone()));
            }
        }
        let attachments = brief
            .attachments
            .iter()
            .map(|id| {
                self.attachments
                    .iter()
                    .find(|(known, _)| known == id)
                    .map(|(id, name)| (id.clone(), format!("the file {name} of this turn")))
                    .ok_or(BRIEF_ATTACHMENT_NOT_READABLE)
            })
            .collect::<Result<Vec<_>, _>>()?;
        let memory_entries = brief
            .memory_entries
            .iter()
            // #1900: only as `N·TAG` with this turn's tag; the child's block
            // names the entry by its bare id.
            .map(|reference| {
                self.recalled
                    .as_ref()
                    .and_then(|recalled| recalled.cited(reference))
                    .ok_or(BRIEF_MEMORY_NOT_RECALLED)
            })
            .collect::<Result<Vec<_>, _>>()?;
        Ok(CheckedBrief {
            attachments,
            memory_entries,
            message_ids,
        })
    }
}

pub(crate) struct WorkerSubAgents {
    pub(crate) facade: Arc<ModelFacade>,
    pub(crate) context: Arc<ClaimScopedEliteaContext>,
    pub(crate) adapter: ModelAdapterKind,
    pub(crate) model_project_id: ProjectId,
    /// The agent's own invocation; a child replaces its system prompt and
    /// its turns.
    pub(crate) invocation: ModelInvocation,
    pub(crate) toolsets: Vec<Arc<dyn Toolset>>,
    /// The other catalogue models a child may name (#1825), admitted from
    /// the run's sub-agent policy.
    pub(crate) models: Arc<Vec<SummaryModelProfile>>,
    /// The generation config the facade admits for each model (`None`: the
    /// agent's own), from that model's first binding.
    pub(crate) configs: Mutex<HashMap<Option<String>, GenerateContentConfig>>,
    /// What the creator sees, for its briefs (#1614).
    pub(crate) view: BriefView,
    /// The execution's sub-agent ledger, reported before settlement.
    pub(crate) ledger: Arc<crate::protocol::ephemeral_agents::EphemeralAgentLedger>,
    /// True when the parent turn is interactive and may surface `ask_user` or
    /// `UntrustedSkillScriptGate` HITL pauses; false fails closed.
    pub(crate) interactive: bool,
    /// Authoritative instruction plan (`load_skill`, `read_project_context`).
    pub(crate) instruction_plan: Option<super::instruction_authority::InstructionPlan>,
    /// Sensitive tool catalog governing `run_skill_script` / sensitive tool confirmations.
    pub(crate) sensitive_tools: SensitiveToolCatalog,
    /// Optional additional `ToolCallConfirmation` gate (e.g. `UntrustedSkillScriptGate`).
    pub(crate) tool_call_confirmation: Option<Arc<dyn ToolCallConfirmation>>,
    /// Channel notifying the root `SubAgentPauseStreamingAgent` when `wait_agent` observes a pause.
    pub(crate) pause_tx: Option<SubAgentPauseSignal>,
    /// Model override and system instruction chosen for each child agent id in `bind_model`.
    pub(crate) child_models: Mutex<HashMap<String, (Option<String>, String)>>,
    /// The run's sub-agent grant (`subagent_tools`) enforced on spawn and resume.
    pub(crate) grant: SubAgentGrant,
    /// Tool names withheld from ephemeral children (`excluded_tools`).
    pub(crate) excluded: BTreeSet<String>,
    /// Claim-fenced lease used to open child-scoped steering queues (`SubAgentSteeringSource`).
    /// Only set by ordinary runs (`ordinary.rs`); pipelines never supply one.
    pub(crate) steering_lease: Option<Arc<dyn crate::state::StateWriterLease>>,
    /// The run's date (issue 4932): each message a child receives carries
    /// it, the same text on every message of the run.
    pub(crate) run_clock: Option<elitea_agent_runtime::run_clock::RunClock>,
}

impl WorkerSubAgents {
    /// The turn's toolsets a child may be offered (before the runtime's
    /// read-only filter).
    pub(crate) fn child_toolsets(toolsets: &[Arc<dyn Toolset>]) -> Vec<Arc<dyn Toolset>> {
        toolsets
            .iter()
            .filter(|toolset| {
                let name = toolset
                    .name()
                    .strip_suffix("-blocked")
                    .unwrap_or_else(|| toolset.name());
                !WITHHELD_TOOLSETS.contains(&name)
            })
            .cloned()
            .collect()
    }

    pub(super) fn apply_child_steering(
        steering_lease: Option<&Arc<dyn crate::state::StateWriterLease>>,
        child_call_id: &str,
        mut builder: LlmAgentBuilder,
    ) -> LlmAgentBuilder {
        if !super::application_tools::in_pipeline_subtree()
            && let Some(steering) =
                steering_lease.and_then(|lease| lease.subagent_steering_source(child_call_id))
        {
            let source: Arc<dyn adk_rust::agent::SteeringSource> = steering;
            builder = builder.steering_source(source);
        }
        builder
    }
}

/// The argument-aware confirmation gate of a sub-agent: the untrusted-act gate
/// of its sensitive tools, with `ask_user` pausing only when its arguments
/// decode (#3944), and around them the check of the tools under the discovery
/// floor (ADR-0080). An interactive child serves `ask_user`; an unattended one
/// does not.
pub(super) fn child_call_gate(
    interactive: bool,
    sensitive_tools: &SensitiveToolCatalog,
    next: Option<Arc<dyn ToolCallConfirmation>>,
) -> Option<Arc<dyn ToolCallConfirmation>> {
    sensitive_tools.discovery_gate(super::internal_tools::ask_user_gate(
        interactive,
        sensitive_tools.untrusted_act_gate(next),
    ))
}

/// Whether the named toolset lists the same tools in any context (#1819).
/// Every toolset this host offers a child is one the parent already bound:
/// the configured toolkits and the MCP connections (listed once per
/// connection, under the connection's own authorization, and frozen into the
/// binding), and the in-process toolsets (internal tools, memory,
/// attachments, workspace), whose tools are fixed. So a child's listing of
/// any of them is the one the binding froze, and a spawn may list it once.
/// A name the host did not offer is not known to be static.
fn lists_statically(offered: &[Arc<dyn Toolset>], name: &str) -> bool {
    offered.iter().any(|toolset| toolset.name() == name)
}

#[cfg(test)]
#[path = "subagents_tests.rs"]
mod tests;

impl WorkerSubAgents {
    /// Bind a child's model. `tool_surface` is the child's own state of
    /// `read_tools` and `call_tool` (ADR-0073), or none.
    fn bind_child_model(
        &self,
        child: &ChildIdentity,
        system_instruction: &str,
        model: Option<&str>,
        tool_surface: Option<Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl>>,
    ) -> Result<Arc<dyn Llm>, HostError> {
        if let Ok(mut map) = self.child_models.lock() {
            map.insert(
                child.agent_id.clone(),
                (model.map(str::to_owned), system_instruction.to_owned()),
            );
        }
        let (adapter, model_project_id, invocation) = child_invocation(
            &self.invocation,
            self.adapter,
            self.model_project_id,
            &self.models,
            model,
        )
        .ok_or_else(|| {
            HostError::new(
                HostErrorCode::AuthorizationFailed,
                "the sub-agent's model is not one this run may use",
            )
        })?;
        let invocation = ModelInvocation {
            system_instruction: system_instruction.to_owned(),
            max_model_turns: MAX_CHILD_STEPS,
            // The parent's state is never the child's (ADR-0073): the child
            // has its own, or none.
            tool_surface,
            ..invocation
        };
        let bound = self
            .facade
            .bind(adapter, self.context.as_ref(), model_project_id, invocation)
            .map_err(|_| {
                HostError::new(
                    HostErrorCode::DependencyUnavailable,
                    "the sub-agent's model could not be bound",
                )
            })?;
        let chat = bound.admitted_chat();
        if let Ok(mut configs) = self.configs.lock() {
            configs
                .entry(model.map(str::to_owned))
                .or_insert(chat.config);
        }
        Ok(chat.model)
    }
}

#[async_trait]
impl SubAgentHost for WorkerSubAgents {
    /// #1825: `model` is `None` for the agent's own model, or a name the
    /// run's sub-agent policy admitted (Main froze it from the project
    /// catalogue, with its limits); any other name is refused.
    fn bind_model(
        &self,
        child: &ChildIdentity,
        system_instruction: &str,
        model: Option<&str>,
    ) -> Result<Arc<dyn Llm>, HostError> {
        self.bind_child_model(child, system_instruction, model, None)
    }

    fn bind_model_with_surface(
        &self,
        child: &ChildIdentity,
        system_instruction: &str,
        model: Option<&str>,
        surface: &Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl>,
    ) -> Result<Arc<dyn Llm>, HostError> {
        self.bind_child_model(child, system_instruction, model, Some(Arc::clone(surface)))
    }
    async fn toolsets(&self, _child: &ChildIdentity) -> Result<Vec<Arc<dyn Toolset>>, HostError> {
        Ok(self.toolsets.clone())
    }

    fn run_clock(&self) -> Option<elitea_agent_runtime::run_clock::RunClock> {
        self.run_clock.clone()
    }

    fn toolset_lists_statically(&self, toolset: &str) -> bool {
        lists_statically(&self.toolsets, toolset)
    }

    /// The facade admits only the config its binding fixes, the one it
    /// answered the first binding of that model with: every child on one
    /// model shares its controls, so it is the same for each.
    fn generation_config(&self, model: Option<&str>) -> Option<GenerateContentConfig> {
        self.configs
            .lock()
            .ok()
            .and_then(|configs| configs.get(&model.map(str::to_owned)).cloned())
    }

    fn check_brief(
        &self,
        _child: &ChildIdentity,
        brief: &Brief,
    ) -> Result<CheckedBrief, &'static str> {
        self.view.check(brief)
    }

    fn started(&self, child: &ChildIdentity) {
        self.ledger
            .started(child, crate::protocol::run_steps::now_unix_ms());
        self.ledger.lane().started(child);
    }

    fn resumed(&self, child: &ChildIdentity) {
        self.ledger.resumed(child);
        self.ledger.lane().resumed(child);
    }

    fn event(&self, child: &ChildIdentity, event: &adk_rust::Event) {
        self.ledger.lane().event(child, event);
    }

    fn finished(&self, child: &ChildIdentity, report: &ChildReport) {
        // Postgres CHECK constraint on ephemeral_agents permits only terminal
        // statuses (`running`, `completed`, `failed`, `budget_exhausted`,
        // `cancelled`). A child paused for HITL remains `running` until resumed.
        if report.status == ChildStatus::Paused {
            return;
        }
        self.ledger
            .finished(child, report, crate::protocol::run_steps::now_unix_ms());
        self.ledger.lane().finished(child, report);
    }

    fn configure_builder(
        &self,
        child: &ChildIdentity,
        mut builder: LlmAgentBuilder,
    ) -> LlmAgentBuilder {
        // #4929: a child that used its steps answers from what it found.
        builder =
            builder.answer_at_step_limit(elitea_agent_runtime::step_limit::ANSWER_INSTRUCTION);
        if let Some(plan) = &self.instruction_plan {
            builder = plan.clone().bind_builder(builder);
        }
        builder =
            Self::apply_child_steering(self.steering_lease.as_ref(), &child.agent_id, builder);
        if self.interactive {
            for tool_name in self.sensitive_tools.tool_names() {
                builder = builder.require_tool_confirmation(tool_name);
            }
        }
        if let Some(gate) = child_call_gate(
            self.interactive,
            &self.sensitive_tools,
            self.tool_call_confirmation.clone(),
        ) {
            builder = builder.tool_call_confirmation(gate);
        }
        builder
    }

    fn wrap_agent(&self, _child: &ChildIdentity, mut agent: Arc<dyn Agent>) -> Arc<dyn Agent> {
        if let Some(plan) = &self.instruction_plan {
            agent = plan.wrap(agent);
        }
        if self.interactive {
            agent = super::session::clarifying_question_agent(
                agent,
                InternalToolCatalog::empty().with_ask_user(),
            );
        }
        agent
    }

    fn on_pause(
        &self,
        _child: &ChildIdentity,
        event: &Event,
    ) -> Result<Option<Value>, &'static str> {
        let tool_name = event
            .actions
            .tool_confirmation
            .as_ref()
            .map(|req| req.tool_name.as_str())
            .unwrap_or_default();
        if !self.interactive {
            return Err(if tool_name == ASK_USER_TOOL_NAME {
                "ask_user_unattended"
            } else {
                "interactive_pause_unattended"
            });
        }
        let card = super::events::fanout_member_card(event, &self.sensitive_tools)
            .map_err(|_| "subagent_pause_unsupported")?;
        Ok(Some(card))
    }

    fn paused(&self, child: &ChildIdentity, pause: &ChildPause, parent_wait_call_id: &str) {
        let Some(tx) = &self.pause_tx else {
            return;
        };
        let (model_name, system_instruction) = self
            .child_models
            .lock()
            .ok()
            .and_then(|map| map.get(&child.agent_id).cloned())
            .unwrap_or_default();
        tx.send(SubAgentPauseNotice {
            child: child.clone(),
            pause: pause.clone(),
            model_name,
            system_instruction,
            parent_wait_call_id: parent_wait_call_id.to_owned(),
        });
    }
}

/// Outcome of resuming a paused ephemeral sub-agent on its retained session.
pub(crate) enum ResumedSubagentOutcome {
    Settled {
        wait_response: Value,
    },
    PausedAgain {
        notice: Box<SubAgentPauseNotice>,
        wait_response: Value,
    },
}

impl WorkerSubAgents {
    /// Resume a paused ephemeral sub-agent on a restored `InMemorySessionService`
    /// using the already-resolved `DirectHitlReplay` parts and return the updated
    /// `wait_agent` response (or a chained second pause).
    pub(crate) async fn resume_paused(
        &self,
        retained: &RetainedSubagentPause,
        replay_model: Arc<dyn Llm>,
        run_input: DirectHitlRunInput,
        replay_toolsets: Vec<Arc<dyn Toolset>>,
        generation_config: GenerateContentConfig,
        surface: &Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl>,
    ) -> Result<ResumedSubagentOutcome, HostError> {
        use adk_rust::futures::StreamExt as _;

        const CHILD_APP_NAME: &str = "elitea_subagents";
        const CHILD_USER_ID: &str = "parent";

        let dummy_child = resumed_child_identity(retained);
        let (sessions, counters, mut stream) = self
            .start_resumed_runner(
                CHILD_APP_NAME,
                CHILD_USER_ID,
                retained,
                &dummy_child,
                replay_model,
                run_input,
                replay_toolsets,
                generation_config,
                surface,
            )
            .await?;

        let mut last_text: Option<String> = None;
        let mut steps: u32 = 0;
        let mut next_pause: Option<ChildPause> = None;
        let mut child_error: Option<String> = None;
        while let Some(item) = stream.next().await {
            match item {
                Ok(event) => {
                    steps = steps.saturating_add(1);
                    if let Some(joined) = resumed_event_text(&event) {
                        last_text = Some(joined);
                    }
                    self.ledger.lane().event(&dummy_child, &event);
                    if event.actions.tool_confirmation.is_some() {
                        match self
                            .capture_resumed_pause(
                                CHILD_APP_NAME,
                                CHILD_USER_ID,
                                retained,
                                &dummy_child,
                                &sessions,
                                &counters,
                                event,
                            )
                            .await
                        {
                            Ok(pause) => next_pause = Some(pause),
                            Err(code) => {
                                child_error = Some(code.to_owned());
                                break;
                            }
                        }
                    }
                }
                Err(error) => {
                    child_error = Some(error.to_string());
                    break;
                }
            }
        }
        Ok(self.finish_resumed_outcome(
            retained,
            dummy_child,
            last_text,
            counters.steps().max(steps),
            counters.input_tokens(),
            counters.output_tokens(),
            next_pause,
            child_error.is_some(),
        ))
    }

    fn build_resumed_agent(
        &self,
        retained: &RetainedSubagentPause,
        dummy_child: &ChildIdentity,
        replay_model: Arc<dyn Llm>,
        replay_toolsets: &[Arc<dyn Toolset>],
        generation_config: GenerateContentConfig,
        surface: &Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl>,
    ) -> Result<(Arc<dyn Agent>, Arc<Counters>), HostError> {
        let requested = retained
            .requested_tools
            .as_deref()
            .map(parse_retained_selectors)
            .transpose()?;
        let ancestors = retained
            .ancestor_tools
            .iter()
            .map(|list| parse_retained_selectors(list))
            .collect::<Result<Vec<_>, _>>()?;
        let counters = Arc::new(Counters::new());
        let budgeted_model: Arc<dyn Llm> = Arc::new(BudgetedLlm::new(
            replay_model,
            Arc::clone(&counters),
            retained.remaining_input_tokens,
        ));
        let excluded = Arc::new(self.excluded.clone());
        let grant = Arc::new(self.grant.clone());
        let mut builder = LlmAgentBuilder::new(dummy_child.agent_name())
            .description(if retained.isolated {
                "A resumed sub-agent in a checkout of its own"
            } else {
                "A resumed read-only sub-agent"
            })
            .model(budgeted_model)
            .generate_content_config(generation_config)
            .max_iterations(retained.remaining_steps.max(1))
            .answer_at_step_limit(elitea_agent_runtime::step_limit::ANSWER_INSTRUCTION)
            .free_iteration(surface.free_iteration())
            .disallow_transfer_to_parent(true)
            .disallow_transfer_to_peers(true)
            .tool_execution_strategy(adk_rust::ToolExecutionStrategy::Auto);
        // The child's own `read_tools` and `call_tool`, not filtered by the
        // grant: what they reach is what the child's own request holds.
        for toolset in replay_toolsets
            .iter()
            .filter(|toolset| toolset.name() == elitea_agent_runtime::tool_deferral::TOOLSET_NAME)
        {
            builder = builder.toolset(Arc::clone(toolset));
        }
        for toolset in Self::child_toolsets(replay_toolsets) {
            let normalized = UnblockedToolsetName::wrap(toolset);
            let filtered = if retained.isolated {
                ChildToolset::isolated(normalized, Arc::clone(&excluded))
            } else {
                ChildToolset::new(normalized, Arc::clone(&excluded))
                    .with_grant(Some(Arc::clone(&grant)))
                    .with_ancestors(ancestors.clone())
            }
            .with_requested(requested.clone());
            builder = builder.toolset(Arc::new(filtered));
        }
        let agent = self
            .configure_builder(dummy_child, builder)
            .build()
            .map_err(|_| {
                HostError::new(
                    HostErrorCode::DependencyUnavailable,
                    "resumed sub-agent configuration is invalid",
                )
            })?;
        Ok((self.wrap_agent(dummy_child, Arc::new(agent)), counters))
    }

    #[allow(clippy::too_many_arguments)]
    async fn start_resumed_runner(
        &self,
        app_name_str: &str,
        user_id_str: &str,
        retained: &RetainedSubagentPause,
        dummy_child: &ChildIdentity,
        replay_model: Arc<dyn Llm>,
        run_input: DirectHitlRunInput,
        replay_toolsets: Vec<Arc<dyn Toolset>>,
        generation_config: GenerateContentConfig,
        surface: &Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl>,
    ) -> Result<
        (
            Arc<adk_rust::session::InMemorySessionService>,
            Arc<Counters>,
            adk_rust::EventStream,
        ),
        HostError,
    > {
        use adk_rust::runner::Runner;
        use adk_rust::session::{
            AppendEventRequest, CreateRequest, InMemorySessionService, SessionService,
        };
        use adk_rust::{RunConfig, StreamingMode};

        let (agent, counters) = self.build_resumed_agent(
            retained,
            dummy_child,
            replay_model,
            &replay_toolsets,
            generation_config,
            surface,
        )?;
        let sessions = Arc::new(InMemorySessionService::new());
        sessions
            .create(CreateRequest {
                app_name: app_name_str.to_owned(),
                user_id: user_id_str.to_owned(),
                session_id: Some(retained.child_agent_id.clone()),
                state: HashMap::new(),
            })
            .await
            .map_err(|_| {
                HostError::new(
                    HostErrorCode::DependencyUnavailable,
                    "failed to restore sub-agent session",
                )
            })?;
        let app_name = adk_rust::AppName::new(app_name_str).map_err(|_| {
            HostError::new(HostErrorCode::InvalidInput, "invalid sub-agent app name")
        })?;
        let user_id = adk_rust::UserId::new(user_id_str).map_err(|_| {
            HostError::new(HostErrorCode::InvalidInput, "invalid sub-agent user id")
        })?;
        let session_id =
            adk_rust::SessionId::new(retained.child_agent_id.clone()).map_err(|_| {
                HostError::new(HostErrorCode::InvalidInput, "invalid sub-agent session id")
            })?;
        let identity = adk_rust::AdkIdentity {
            app_name,
            user_id: user_id.clone(),
            session_id: session_id.clone(),
        };
        for event in &retained.session_events {
            let _ = sessions
                .append_event_for_identity(AppendEventRequest {
                    identity: identity.clone(),
                    event: event.clone(),
                })
                .await;
        }
        let (user_content, run_config) = run_input.into_parts();
        let runner = Runner::builder()
            .app_name(app_name_str)
            .agent(agent)
            .session_service(Arc::clone(&sessions) as Arc<dyn SessionService>)
            .run_config(RunConfig {
                streaming_mode: StreamingMode::None,
                ..run_config
            })
            .build()
            .map_err(|_| {
                HostError::new(
                    HostErrorCode::DependencyUnavailable,
                    "failed to build resumed sub-agent runner",
                )
            })?
            .with_unanswered_tool_calls_kept(true);
        let stream = runner
            .run(user_id, session_id, user_content)
            .await
            .map_err(|_| {
                HostError::new(
                    HostErrorCode::DependencyUnavailable,
                    "resumed sub-agent execution failed",
                )
            })?;
        Ok((sessions, counters, stream))
    }

    #[allow(clippy::too_many_arguments)]
    async fn capture_resumed_pause(
        &self,
        app_name: &str,
        user_id: &str,
        retained: &RetainedSubagentPause,
        dummy_child: &ChildIdentity,
        sessions: &adk_rust::session::InMemorySessionService,
        counters: &Counters,
        event: Event,
    ) -> Result<ChildPause, &'static str> {
        use adk_rust::session::{GetRequest, SessionService};

        let Some(request) = event.actions.tool_confirmation.as_ref() else {
            return Err("subagent_pause_unsupported");
        };
        let card = self.on_pause(dummy_child, &event)?;
        let tool_name = request.tool_name.clone();
        let tool_call_id = request.function_call_id.clone().unwrap_or_default();
        let arguments = request.args.clone();
        let session_events = sessions
            .get(GetRequest {
                app_name: app_name.to_owned(),
                user_id: user_id.to_owned(),
                session_id: retained.child_agent_id.clone(),
                num_recent_events: None,
                after: None,
            })
            .await
            .map(|session| session.events().all())
            .unwrap_or_default();
        Ok(ChildPause {
            tool_name,
            tool_call_id,
            arguments,
            invocation_id: event.invocation_id.clone(),
            confirmation_event: event,
            card,
            session_events,
            depth: retained.depth,
            isolated: retained.isolated,
            requested_tools: retained.requested_tools.clone(),
            ancestor_tools: retained.ancestor_tools.clone(),
            remaining_steps: retained.remaining_steps.saturating_sub(counters.steps()),
            remaining_input_tokens: retained
                .remaining_input_tokens
                .saturating_sub(counters.input_tokens()),
        })
    }

    #[allow(clippy::too_many_arguments)]
    fn finish_resumed_outcome(
        &self,
        retained: &RetainedSubagentPause,
        dummy_child: ChildIdentity,
        last_text: Option<String>,
        steps: u32,
        input_tokens: u64,
        output_tokens: u64,
        next_pause: Option<ChildPause>,
        has_child_error: bool,
    ) -> ResumedSubagentOutcome {
        if let Some(pause) = next_pause {
            let paused_report = ChildReport {
                agent_id: retained.child_agent_id.clone(),
                status: ChildStatus::Paused,
                result: last_text,
                error: None,
                steps,
                input_tokens,
                output_tokens,
            };
            let wait_response =
                updated_wait_response(&retained.wait_results, &paused_report, Some(&pause));
            return ResumedSubagentOutcome::PausedAgain {
                notice: Box::new(SubAgentPauseNotice {
                    child: dummy_child,
                    pause,
                    model_name: retained.model_name.clone(),
                    system_instruction: retained.system_instruction.clone(),
                    parent_wait_call_id: retained.parent_wait_call_id.clone(),
                }),
                wait_response,
            };
        }
        let report = if has_child_error {
            ChildReport {
                agent_id: retained.child_agent_id.clone(),
                status: ChildStatus::Failed,
                result: last_text,
                error: Some("subagent_failed"),
                steps,
                input_tokens,
                output_tokens,
            }
        } else {
            ChildReport {
                agent_id: retained.child_agent_id.clone(),
                status: ChildStatus::Completed,
                result: last_text,
                error: None,
                steps,
                input_tokens,
                output_tokens,
            }
        };
        self.finished(&dummy_child, &report);
        ResumedSubagentOutcome::Settled {
            wait_response: updated_wait_response(&retained.wait_results, &report, None),
        }
    }

    /// Bind the child's `Llm` + admitted `GenerateContentConfig` for resume.
    pub(crate) fn bind_child_model_for_resume(
        &self,
        model_name: Option<&str>,
        system_instruction: &str,
        surface: &Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl>,
    ) -> Result<(Arc<dyn Llm>, GenerateContentConfig), HostError> {
        let (adapter, model_project_id, invocation) = child_invocation(
            &self.invocation,
            self.adapter,
            self.model_project_id,
            &self.models,
            model_name,
        )
        .ok_or_else(|| {
            HostError::new(
                HostErrorCode::AuthorizationFailed,
                "the sub-agent's model is not one this run may use",
            )
        })?;
        let invocation = ModelInvocation {
            system_instruction: system_instruction.to_owned(),
            max_model_turns: MAX_CHILD_STEPS,
            // The resumed child's own `read_tools` and `call_tool` state
            // (ADR-0073): history written as `call_tool` needs them declared.
            tool_surface: Some(Arc::clone(surface)),
            ..invocation
        };
        let bound = self
            .facade
            .bind(adapter, self.context.as_ref(), model_project_id, invocation)
            .map_err(|_| {
                HostError::new(
                    HostErrorCode::DependencyUnavailable,
                    "the sub-agent's model could not be bound",
                )
            })?;
        let chat = bound.admitted_chat();
        Ok((chat.model, chat.config))
    }
}

fn parse_retained_selectors(raw: &[String]) -> Result<Arc<Vec<RequestedTool>>, HostError> {
    let mut parsed = Vec::with_capacity(raw.len());
    for entry in raw {
        parsed.push(RequestedTool::parse(entry).map_err(|_| {
            HostError::new(
                HostErrorCode::InvalidInput,
                "invalid retained sub-agent tool selector",
            )
        })?);
    }
    Ok(Arc::new(parsed))
}

fn resumed_child_identity(retained: &RetainedSubagentPause) -> ChildIdentity {
    let mut record = elitea_agent_runtime::subagents::profile::SpawnRecord::new(
        &elitea_agent_runtime::subagents::profile::Profile::default(),
        &elitea_agent_runtime::subagents::profile::Brief::default(),
    );
    record.display_name.clone_from(&retained.display_name);
    ChildIdentity {
        agent_id: retained.child_agent_id.clone(),
        parent_call_id: retained.parent_call_id.clone(),
        ordinal: 0,
        label: retained.child_label.clone(),
        record,
        depth: retained.depth,
        parent_agent_id: None,
        brief: None,
    }
}

/// Strips the `-blocked` suffix appended by `BlockedToolset` during HITL replay
/// so `ChildToolset` matches `SubAgentGrant` and `RequestedTool` against the
/// canonical toolset name while still executing `BlockedTool` wrappers.
struct UnblockedToolsetName {
    name: String,
    inner: Arc<dyn Toolset>,
}

impl UnblockedToolsetName {
    fn wrap(inner: Arc<dyn Toolset>) -> Arc<dyn Toolset> {
        if let Some(stripped) = inner.name().strip_suffix("-blocked") {
            Arc::new(Self {
                name: stripped.to_owned(),
                inner,
            })
        } else {
            inner
        }
    }
}

#[async_trait]
impl Toolset for UnblockedToolsetName {
    fn name(&self) -> &str {
        &self.name
    }

    async fn tools(
        &self,
        ctx: Arc<dyn adk_rust::ReadonlyContext>,
    ) -> adk_rust::Result<Vec<Arc<dyn adk_rust::Tool>>> {
        self.inner.tools(ctx).await
    }
}

fn resumed_event_text(event: &Event) -> Option<String> {
    let content = event.content()?;
    if !matches!(content.role.as_str(), "model" | "assistant")
        || content
            .parts
            .iter()
            .any(|p| matches!(p, adk_rust::Part::FunctionCall { .. }))
    {
        return None;
    }
    let joined: String = content
        .parts
        .iter()
        .filter_map(|p| match p {
            adk_rust::Part::Text { text } => Some(text.as_str()),
            _ => None,
        })
        .collect();
    (!joined.is_empty()).then_some(joined)
}

fn updated_wait_response(
    previous_results: &[Value],
    report: &ChildReport,
    pause: Option<&ChildPause>,
) -> Value {
    let mut serialized = report.to_value();
    if let (Some(pause), Some(obj)) = (pause, serialized.as_object_mut()) {
        obj.insert(
            "pause".to_owned(),
            json!({
                "tool_name": pause.tool_name,
                "tool_call_id": pause.tool_call_id,
                "card": pause.card,
            }),
        );
    }
    let mut results = Vec::with_capacity(previous_results.len().max(1));
    let mut replaced = false;
    for item in previous_results {
        if item.get("agent_id").and_then(Value::as_str) == Some(report.agent_id.as_str()) {
            results.push(serialized.clone());
            replaced = true;
        } else {
            results.push(item.clone());
        }
    }
    if !replaced {
        results.push(serialized);
    }
    json!({
        "results": results,
        "running": [],
        "timed_out": false,
    })
}

/// What a child's model call binds (#1825): the agent's own model for
/// `None` or the agent's own name, else the named model of `models` with
/// its adapter, project, output cap, temperature, limits and thinking
/// control. The agent's turn caps and preamble stay; its response schema
/// does not (a child answers its parent in text). `None` when `models`
/// does not name it.
pub(crate) fn child_invocation(
    agent: &ModelInvocation,
    adapter: ModelAdapterKind,
    model_project_id: ProjectId,
    models: &[SummaryModelProfile],
    model: Option<&str>,
) -> Option<(ModelAdapterKind, ProjectId, ModelInvocation)> {
    let Some(name) = model.filter(|name| *name != agent.model_name) else {
        return Some((adapter, model_project_id, agent.clone()));
    };
    let named = models
        .iter()
        .find(|candidate| candidate.model_name == name)?;
    let adapter = match named.model_provider {
        OrdinaryModelProvider::OpenAiChat => ModelAdapterKind::OpenAiCompatible,
        OrdinaryModelProvider::NativeAnthropic => ModelAdapterKind::Anthropic,
    };
    Some((
        adapter,
        named.model_project_id,
        ModelInvocation {
            response_schema: None,
            allow_text_continuation: false,
            context_budget: Some(named.context_budget),
            model_name: named.model_name.clone(),
            max_tokens: Some(named.max_tokens),
            // The agent's thinking setting applies only where the named
            // model declares how its thinking is controlled.
            reasoning_effort: agent
                .reasoning_effort
                .filter(|_| named.model_reasoning.is_some()),
            reasoning: named.model_reasoning,
            temperature: named.temperature,
            ..agent.clone()
        },
    ))
}

/// The four tools, over `host`; a child is never offered a tool in `excluded`.
/// A cloud child's prompt is the runtime's preamble alone: its task is the
/// whole of what it is told.
/// Every child counts one level of the run's delegation depth from
/// `delegation` (ADR-0044 decision 3).
/// `grant` is the agent's `subagent_tools` (ADR-0050 decision 3): a child
/// is offered the tools it names, writes included; without them, the
/// read-only tools.
/// `max_depth` is the run's frozen `subagents_max_depth` (#1824): above 1
/// a child may start children of its own, inside the same budget.
pub(crate) fn toolset_from_arc(
    host: Arc<WorkerSubAgents>,
    excluded: Vec<String>,
    delegation: DelegationScope,
    grant: SubAgentGrant,
    max_depth: u32,
) -> Arc<dyn Toolset> {
    let config = SubAgentConfig::new("")
        .with_excluded_tools(excluded)
        .with_delegation(delegation)
        .with_grant(grant)
        .with_max_depth(max_depth);
    SubAgents::new(host, config).toolset()
}
