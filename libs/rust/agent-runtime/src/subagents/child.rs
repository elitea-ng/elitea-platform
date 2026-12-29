//! One child: its read-only tools, its budgeted model and the task that runs
//! it on its own session.

use std::collections::BTreeSet;
use std::collections::HashMap;
use std::fmt;
use std::sync::atomic::{AtomicU32, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};

use adk_agent::LlmAgentBuilder;
use adk_core::{
    AdkError, Content, Event, Llm, LlmRequest, LlmResponseStream, Part, ReadonlyContext, RunConfig,
    StreamingMode, Tool, ToolExecutionStrategy, Toolset,
};
use adk_runner::Runner;
use adk_session::{CreateRequest, GetRequest, InMemorySessionService, SessionService};
use async_trait::async_trait;
use futures::StreamExt as _;
use tokio::sync::{mpsc, watch};
use tokio::task::AbortHandle;

use super::{
    ChildIdentity, ChildPause, ChildReport, ChildStatus, MAX_RESULT_BYTES, SubAgentHost, TOOL_NAMES,
};
use crate::text::clip_bytes;
use crate::tool_deferral_tools::ToolSurfaceControl;
use crate::tool_envelope::{RequestedTool, SUBAGENT_TOOL_NOT_GRANTED, SubAgentGrant};

const APP_NAME: &str = "elitea_subagents";
const USER_ID: &str = "parent";
/// The local tool a child never gets even if a host marks it read-only: the
/// plan goes to the person from the parent only.
const EXIT_PLAN_MODE: &str = "exit_plan_mode";
/// The error a budgeted model ends a child's run with.
const BUDGET_EXHAUSTED: &str = "subagent_budget_exhausted";

/// Whether a child may be offered `tool` of the toolset `toolset`: one the
/// host's sub-agent grant admits (read-only without `subagent_tools`), or
/// any when the child has a checkout of its own (`writes`); never a
/// sub-agent tool, `exit_plan_mode` or a tool the host excluded.
fn admissible_for(
    toolset: &str,
    tool: &dyn Tool,
    excluded: &BTreeSet<String>,
    writes: bool,
    grant: Option<&SubAgentGrant>,
) -> bool {
    let name = tool.name();
    let granted =
        writes || grant.map_or_else(|| tool.is_read_only(), |grant| grant.admits(toolset, tool));
    granted && !TOOL_NAMES.contains(&name) && name != EXIT_PLAN_MODE && !excluded.contains(name)
}

fn admissible(tool: &dyn Tool, excluded: &BTreeSet<String>) -> bool {
    admissible_for("", tool, excluded, false, None)
}

/// A tool a child cannot be given: it may change something.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct WritableTool {
    pub name: String,
}

impl fmt::Display for WritableTool {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(
            formatter,
            "the tool {} is not read-only and cannot be given to a sub-agent",
            self.name
        )
    }
}

impl std::error::Error for WritableTool {}

/// A fixed list of child tools, every one read-only: the only way to build
/// one from tools a caller names, so a list with a writing tool (or a
/// sub-agent tool) is a construction error, not a prompt.
pub struct ChildTools {
    tools: Vec<Arc<dyn Tool>>,
}

impl ChildTools {
    /// # Errors
    ///
    /// The first tool that may change something, or that a child is never
    /// given (the sub-agent tools, `exit_plan_mode`).
    pub fn new(tools: Vec<Arc<dyn Tool>>) -> Result<Self, WritableTool> {
        let none = BTreeSet::new();
        if let Some(tool) = tools.iter().find(|tool| !admissible(tool.as_ref(), &none)) {
            return Err(WritableTool {
                name: tool.name().to_owned(),
            });
        }
        Ok(Self { tools })
    }

    /// The tools, as one toolset a child is offered.
    #[must_use]
    pub fn toolset(self) -> Arc<dyn Toolset> {
        Arc::new(adk_tool::BasicToolset::new("subagent_tools", self.tools))
    }
}

/// A host's toolset as a child sees it: only its admissible tools
/// (read-only, not a sub-agent tool, not `exit_plan_mode`, not excluded).
/// adk resolves a toolset again before every model step, so a toolset whose
/// tools change (plan mode) is filtered every time.
pub struct ChildToolset {
    inner: Arc<dyn Toolset>,
    excluded: Arc<BTreeSet<String>>,
    /// The child has a checkout of its own: writing tools are kept.
    writes: bool,
    /// The run's sub-agent grant (ADR-0050 decision 3): `subagent_tools`.
    grant: Option<Arc<SubAgentGrant>>,
    /// The tools `spawn_agent` asked for: only those are offered.
    requested: Option<Arc<Vec<RequestedTool>>>,
    /// What each ancestor child asked for (#1824): a grandchild is offered
    /// only tools every one of them names, so it never gets a tool its
    /// parent lacks.
    ancestors: Vec<Arc<Vec<RequestedTool>>>,
}

impl ChildToolset {
    #[must_use]
    pub fn new(inner: Arc<dyn Toolset>, excluded: Arc<BTreeSet<String>>) -> Self {
        Self {
            inner,
            excluded,
            writes: false,
            grant: None,
            requested: None,
            ancestors: Vec::new(),
        }
    }

    /// The filter for a child with a checkout of its own: writing tools
    /// stay, everything else a child never gets is still dropped.
    #[must_use]
    pub fn isolated(inner: Arc<dyn Toolset>, excluded: Arc<BTreeSet<String>>) -> Self {
        Self {
            inner,
            excluded,
            writes: true,
            grant: None,
            requested: None,
            ancestors: Vec::new(),
        }
    }

    /// Offer only tools that every ancestor's `profile.tools` names.
    #[must_use]
    pub fn with_ancestors(mut self, ancestors: Vec<Arc<Vec<RequestedTool>>>) -> Self {
        self.ancestors = ancestors;
        self
    }

    /// Filter by the run's sub-agent grant instead of the read-only rule.
    #[must_use]
    pub fn with_grant(mut self, grant: Option<Arc<SubAgentGrant>>) -> Self {
        self.grant = grant;
        self
    }

    /// Offer only the tools these keys name.
    #[must_use]
    pub fn with_requested(mut self, requested: Option<Arc<Vec<RequestedTool>>>) -> Self {
        self.requested = requested;
        self
    }

    fn offers(&self, tool: &dyn Tool) -> bool {
        let toolset = self.inner.name();
        let names = |requested: &Arc<Vec<RequestedTool>>| {
            requested
                .iter()
                .any(|key| requested_names(self.grant.as_deref(), key, toolset, tool))
        };
        admissible_for(
            toolset,
            tool,
            &self.excluded,
            self.writes,
            self.grant.as_deref(),
        ) && self.ancestors.iter().all(names)
            && self.requested.as_ref().is_none_or(names)
    }
}

/// Whether `key` names `tool`: through the grant's toolkit kinds, else by
/// the toolset name alone.
fn requested_names(
    grant: Option<&SubAgentGrant>,
    key: &RequestedTool,
    toolset: &str,
    tool: &dyn Tool,
) -> bool {
    grant.map_or_else(
        || SubAgentGrant::default().names(key, toolset, tool),
        |grant| grant.names(key, toolset, tool),
    )
}

#[async_trait]
impl Toolset for ChildToolset {
    fn name(&self) -> &str {
        self.inner.name()
    }

    async fn tools(&self, ctx: Arc<dyn ReadonlyContext>) -> adk_core::Result<Vec<Arc<dyn Tool>>> {
        Ok(self
            .inner
            .tools(ctx)
            .await?
            .into_iter()
            .filter(|tool| self.offers(tool.as_ref()))
            .collect())
    }
}

/// A child's token counts.
#[derive(Default)]
pub struct Counters {
    input: AtomicU64,
    output: AtomicU64,
    steps: AtomicU32,
}

impl Counters {
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    #[must_use]
    pub fn input_tokens(&self) -> u64 {
        self.input.load(Ordering::SeqCst)
    }

    #[must_use]
    pub fn output_tokens(&self) -> u64 {
        self.output.load(Ordering::SeqCst)
    }

    #[must_use]
    pub fn steps(&self) -> u32 {
        self.steps.load(Ordering::SeqCst)
    }
}

/// The child's model: stops the child once its input tokens reach the
/// budget, before the next call (so the budget is a ceiling one call may
/// cross, never a second one).
pub struct BudgetedLlm {
    inner: Arc<dyn Llm>,
    counters: Arc<Counters>,
    budget: u64,
}

impl BudgetedLlm {
    #[must_use]
    pub fn new(inner: Arc<dyn Llm>, counters: Arc<Counters>, budget: u64) -> Self {
        Self {
            inner,
            counters,
            budget,
        }
    }
}

#[async_trait]
impl Llm for BudgetedLlm {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn schema_adapter(&self) -> &dyn adk_core::SchemaAdapter {
        self.inner.schema_adapter()
    }

    fn uses_interactions_api(&self) -> bool {
        self.inner.uses_interactions_api()
    }

    async fn generate_content(
        &self,
        request: LlmRequest,
        stream: bool,
    ) -> adk_core::Result<LlmResponseStream> {
        if self.counters.input.load(Ordering::SeqCst) >= self.budget {
            return Err(AdkError::model(format!(
                "{BUDGET_EXHAUSTED}: the sub-agent used its input-token budget"
            )));
        }
        let responses = self.inner.generate_content(request, stream).await?;
        let counters = Arc::clone(&self.counters);
        Ok(Box::pin(responses.map(move |response| {
            if let Ok(response) = &response
                && !response.partial
            {
                if let Some(usage) = &response.usage_metadata {
                    let count = |n: i32| u64::try_from(n).unwrap_or_default();
                    counters
                        .input
                        .fetch_add(count(usage.prompt_token_count), Ordering::SeqCst);
                    counters
                        .output
                        .fetch_add(count(usage.candidates_token_count), Ordering::SeqCst);
                }
                counters.steps.fetch_add(1, Ordering::SeqCst);
            }
            response
        })))
    }
}

struct State {
    status: ChildStatus,
    result: Option<String>,
    error: Option<&'static str>,
    pause: Option<ChildPause>,
    /// Messages sent while it ran, not yet taken up: it is not settled
    /// until they are.
    pending: usize,
}

struct Shared {
    identity: ChildIdentity,
    state: Mutex<State>,
    status: watch::Sender<ChildStatus>,
    counters: Arc<Counters>,
    isolated: bool,
    steps_budget: u32,
    token_budget: u64,
    requested_tools: Option<Vec<String>>,
    ancestor_tools: Vec<Vec<String>>,
    inbox: Mutex<Option<mpsc::UnboundedSender<String>>>,
    abort: Mutex<Option<AbortHandle>>,
    /// The registry of this child's own children, when it may start some
    /// (#1824): they are closed, and the host told, when this child ends,
    /// answers or is closed, so none outlives the child that started it.
    descendants: Option<Arc<super::Registry>>,
}

/// A handle on one child; clones share it.
#[derive(Clone)]
pub(super) struct Child {
    shared: Arc<Shared>,
}

/// Why a message could not be given to a child.
pub(super) enum InputRefused {
    /// It ended for good (failed, out of budget, closed).
    Ended(ChildStatus),
    /// Continuing it would pass the running cap.
    Busy,
}

impl Child {
    pub(super) fn identity(&self) -> &ChildIdentity {
        &self.shared.identity
    }

    pub(super) fn status(&self) -> ChildStatus {
        *self.shared.status.borrow()
    }

    /// Close every child this child started that still runs, telling the
    /// host (#1824). Their work is for this child, which no longer waits.
    fn close_descendants(&self) {
        if let Some(descendants) = &self.shared.descendants {
            descendants.close_all();
        }
    }

    pub(super) fn pause(&self) -> Option<ChildPause> {
        self.shared
            .state
            .lock()
            .ok()
            .and_then(|state| state.pause.clone())
    }

    pub(super) fn report(&self) -> ChildReport {
        let (status, result, error) = self.shared.state.lock().map_or(
            (ChildStatus::Failed, None, Some("subagent_state_lost")),
            |state| (state.status, state.result.clone(), state.error),
        );
        ChildReport {
            agent_id: self.shared.identity.agent_id.clone(),
            status,
            result,
            steps: self.shared.counters.steps.load(Ordering::SeqCst),
            input_tokens: self.shared.counters.input.load(Ordering::SeqCst),
            output_tokens: self.shared.counters.output.load(Ordering::SeqCst),
            error,
        }
    }

    /// Until the child is settled.
    pub(super) async fn settled(&self) -> ChildReport {
        let mut status = self.shared.status.subscribe();
        // The sender lives as long as this handle: `wait_for` ends only
        // when the status settles.
        let _ = status.wait_for(|status| status.is_settled()).await;
        self.report()
    }

    /// Give the child another message: queued while it runs, a new run on
    /// its session once it answered. `running` is how many children run now
    /// and `cap` the most that may.
    pub(super) fn send(
        &self,
        message: String,
        running: usize,
        cap: usize,
    ) -> Result<(), InputRefused> {
        let Ok(mut state) = self.shared.state.lock() else {
            return Err(InputRefused::Ended(ChildStatus::Failed));
        };
        match state.status {
            ChildStatus::Running => {}
            ChildStatus::Completed if running < cap => {}
            ChildStatus::Completed => return Err(InputRefused::Busy),
            ended => return Err(InputRefused::Ended(ended)),
        }
        let sent = self
            .shared
            .inbox
            .lock()
            .ok()
            .and_then(|inbox| inbox.as_ref().map(|inbox| inbox.send(message).is_ok()))
            .unwrap_or(false);
        if !sent {
            return Err(InputRefused::Ended(ChildStatus::Cancelled));
        }
        state.pending += 1;
        if state.status != ChildStatus::Running {
            state.status = ChildStatus::Running;
            state.error = None;
            self.shared.status.send_replace(ChildStatus::Running);
        }
        Ok(())
    }

    /// Stop the child. The report when this stopped it while it ran.
    pub(super) fn close(&self) -> Option<ChildReport> {
        if let Ok(mut abort) = self.shared.abort.lock()
            && let Some(handle) = abort.take()
        {
            handle.abort();
        }
        if let Ok(mut inbox) = self.shared.inbox.lock() {
            inbox.take();
        }
        self.close_descendants();
        let stopped = {
            let mut state = self.shared.state.lock().ok()?;
            let running = matches!(state.status, ChildStatus::Running | ChildStatus::Paused);
            if running {
                state.status = ChildStatus::Cancelled;
                state.error = Some("subagent_cancelled");
                state.pause = None;
                state.pending = 0;
            }
            running
        };
        if !stopped {
            return None;
        }
        self.shared.status.send_replace(ChildStatus::Cancelled);
        Some(self.report())
    }

    /// One run ended. False when the child had been closed meanwhile (the
    /// close settled it), or more input waits (it is not settled yet).
    fn settle(&self, outcome: Outcome) -> bool {
        let Ok(mut state) = self.shared.state.lock() else {
            return false;
        };
        if state.status != ChildStatus::Running {
            return false;
        }
        let (status, text, error, pause) = match outcome {
            Outcome::Answered(text) => (ChildStatus::Completed, text, None, None),
            Outcome::Paused(pause, text) => (ChildStatus::Paused, text, None, Some(*pause)),
            Outcome::Exhausted(text) => (
                ChildStatus::BudgetExhausted,
                text,
                Some(BUDGET_EXHAUSTED),
                None,
            ),
            Outcome::StepLimit(text) => (
                ChildStatus::BudgetExhausted,
                text,
                Some("subagent_step_limit"),
                None,
            ),
            Outcome::Failed(text) => (ChildStatus::Failed, text, Some("subagent_failed"), None),
            Outcome::FailedWith(text, code) => (ChildStatus::Failed, text, Some(code), None),
        };
        if let Some(text) = text {
            state.result = Some(clip_bytes(&text, MAX_RESULT_BYTES).to_owned());
        }
        state.pause = pause;
        if state.pending > 0 && status == ChildStatus::Completed {
            return false;
        }
        state.status = status;
        state.error = error;
        state.pending = 0;
        drop(state);
        self.shared.status.send_replace(status);
        true
    }

    /// A queued message is being taken up.
    fn take_pending(&self) {
        if let Ok(mut state) = self.shared.state.lock() {
            state.pending = state.pending.saturating_sub(1);
        }
    }
}

/// How one run of a child ended, with its last text.
enum Outcome {
    Answered(Option<String>),
    Paused(Box<ChildPause>, Option<String>),
    Exhausted(Option<String>),
    StepLimit(Option<String>),
    Failed(Option<String>),
    FailedWith(Option<String>, &'static str),
}

/// What [`start`] needs.
pub(super) struct Start {
    pub identity: ChildIdentity,
    pub task: String,
    pub steps: u32,
    pub budget: u64,
    pub instruction: String,
    pub excluded: Arc<BTreeSet<String>>,
    pub host: Arc<dyn SubAgentHost>,
    /// `isolation: "worktree"`: the host's isolated toolsets, writes kept.
    pub isolated: bool,
    /// The run's sub-agent grant (`subagent_tools`), if the host lends one.
    pub grant: Option<Arc<SubAgentGrant>>,
    /// `spawn_agent`'s `profile.tools`: each must name a tool the child may
    /// be given, and the child is offered only those.
    pub requested: Option<Arc<Vec<RequestedTool>>>,
    /// The ancestors' `profile.tools` (#1824).
    pub ancestors: Vec<Arc<Vec<RequestedTool>>>,
    /// The model the child runs on (`profile.model`, else the one its
    /// creator inherited); `None`: the run agent's (#1825).
    pub model: Option<String>,
    /// The child's own registry, when it may start children of its own
    /// (#1824): the child gets the four tools over it.
    pub nested: Option<Arc<super::Registry>>,
}

/// The tools the host gives the child: those of a checkout of its own when
/// it is isolated, the read-only set otherwise.
async fn child_toolsets(
    host: &dyn SubAgentHost,
    identity: &ChildIdentity,
    isolated: bool,
) -> Result<Vec<Arc<dyn Toolset>>, &'static str> {
    if isolated {
        host.isolated_toolsets(identity)
            .await
            .map_err(|_| "subagent_checkout_unavailable")
    } else {
        host.toolsets(identity)
            .await
            .map_err(|_| "subagent_tools_unavailable")
    }
}

/// The host's toolsets as the child sees them: the isolated filter, or the
/// grant's (read-only without one), narrowed to `requested` once every key
/// of it is checked.
async fn filtered_toolsets(
    toolsets: Vec<Arc<dyn Toolset>>,
    excluded: &Arc<BTreeSet<String>>,
    isolated: bool,
    grant: Option<Arc<SubAgentGrant>>,
    requested: Option<Arc<Vec<RequestedTool>>>,
    ancestors: &[Arc<Vec<RequestedTool>>],
    lists_statically: &(dyn Fn(&str) -> bool + Sync),
) -> Result<Vec<ChildToolset>, &'static str> {
    // One listing per spawn (#1819) for the toolsets the host says list the
    // same tools in any context: a spawn with `profile.tools` lists each of
    // them once, checks the keys against that listing and hands the same
    // frozen tools to the child, which would otherwise list them again. The
    // others (an MCP toolset lists per user and session) are handed through
    // as they are and listed again under the child's own context.
    let toolsets = if requested.is_some() {
        freeze_for_check(toolsets, lists_statically).await?
    } else {
        toolsets
    };
    let filtered: Vec<ChildToolset> = toolsets
        .into_iter()
        .map(|toolset| {
            if isolated {
                ChildToolset::isolated(toolset, Arc::clone(excluded))
            } else {
                ChildToolset::new(toolset, Arc::clone(excluded))
                    .with_grant(grant.clone())
                    .with_ancestors(ancestors.to_vec())
            }
        })
        .collect();
    if let Some(requested) = &requested {
        check_requested(&filtered, requested, grant.as_deref()).await?;
    }
    Ok(filtered
        .into_iter()
        .map(|toolset| toolset.with_requested(requested.clone()))
        .collect())
}

/// List each toolset the host calls static once and keep what it listed as a
/// static toolset; every other toolset is returned untouched. A listing that
/// fails refuses the spawn, as the key check's listing does.
async fn freeze_for_check(
    toolsets: Vec<Arc<dyn Toolset>>,
    lists_statically: &(dyn Fn(&str) -> bool + Sync),
) -> Result<Vec<Arc<dyn Toolset>>, &'static str> {
    let ctx: Arc<dyn ReadonlyContext> =
        Arc::new(adk_tool::SimpleToolContext::new("subagent_tool_grant"));
    let mut frozen: Vec<Arc<dyn Toolset>> = Vec::with_capacity(toolsets.len());
    for toolset in toolsets {
        if !lists_statically(toolset.name()) {
            frozen.push(toolset);
            continue;
        }
        let tools = toolset
            .tools(Arc::clone(&ctx))
            .await
            .map_err(|_| "subagent_tools_unavailable")?;
        frozen.push(Arc::new(adk_tool::BasicToolset::new(toolset.name(), tools)));
    }
    Ok(frozen)
}

/// ADR-0050 decision 4: every tool `spawn_agent` asks for must be one the
/// child may be given (within the parent's tools and its sub-agent grant),
/// or the spawn is refused with [`SUBAGENT_TOOL_NOT_GRANTED`]. A key that
/// names no tool the child may be given is refused the same way.
async fn check_requested(
    toolsets: &[ChildToolset],
    requested: &[RequestedTool],
    grant: Option<&SubAgentGrant>,
) -> Result<(), &'static str> {
    let ctx: Arc<dyn ReadonlyContext> =
        Arc::new(adk_tool::SimpleToolContext::new("subagent_tool_grant"));
    let mut offered = Vec::new();
    for toolset in toolsets {
        let tools = toolset
            .tools(Arc::clone(&ctx))
            .await
            .map_err(|_| "subagent_tools_unavailable")?;
        offered.extend(
            tools
                .into_iter()
                .map(|tool| (toolset.inner.name().to_owned(), tool)),
        );
    }
    let ungranted = requested.iter().find(|key| {
        !offered
            .iter()
            .any(|(toolset, tool)| requested_names(grant, key, toolset, tool.as_ref()))
    });
    match ungranted {
        None => Ok(()),
        Some(key) => {
            // The parent's grant refused the spawn: one `tool.denied`
            // (ADR-0058 E3.2) naming the tool of the first key outside it.
            // The key names its toolkit by the author's name or by type, so
            // the signal leaves the toolkit type empty rather than store a
            // name as a type.
            crate::security_signals::emit(crate::security_signals::tool_denied(
                crate::security_signals::DeniedControl::Grant,
                "",
                key.tool().unwrap_or_default(),
            ));
            Err(SUBAGENT_TOOL_NOT_GRANTED)
        }
    }
}

/// Build the child and start its first run on a task of its own.
///
/// # Errors
///
/// The stable code of what could not be prepared (its model, its tools,
/// its agent, its session).
pub(super) async fn start(start: Start) -> Result<Child, &'static str> {
    let Start {
        identity,
        task,
        steps,
        budget,
        instruction,
        excluded,
        host,
        isolated,
        grant,
        requested,
        ancestors,
        model: model_name,
        nested,
    } = start;
    let counters = Arc::new(Counters::default());
    // #1825: a model the host does not admit for this run is refused by
    // name; any other failure is the model being unavailable.
    let surface = ToolSurfaceControl::pending(crate::tool_deferral::DeferralSettings::default());
    let model = host
        .bind_model_with_surface(&identity, &instruction, model_name.as_deref(), &surface)
        .map_err(|error| {
            if error.code() == crate::host::HostErrorCode::AuthorizationFailed {
                super::profile::SUBAGENT_MODEL_NOT_ALLOWED
            } else {
                "subagent_model_unavailable"
            }
        })?;
    let toolsets = child_toolsets(host.as_ref(), &identity, isolated).await?;
    let name = identity.agent_name();
    let mut builder = LlmAgentBuilder::new(&name)
        .description(if isolated {
            "A sub-agent in a checkout of its own"
        } else {
            "A read-only sub-agent"
        })
        .model(Arc::new(BudgetedLlm {
            inner: model,
            counters: Arc::clone(&counters),
            budget,
        }))
        .max_iterations(steps)
        .free_iteration(surface.free_iteration())
        .disallow_transfer_to_parent(true)
        .disallow_transfer_to_peers(true)
        // Its reads run together, as the parent's do.
        .tool_execution_strategy(ToolExecutionStrategy::Auto);
    if let Some(config) = host.generation_config(model_name.as_deref()) {
        builder = builder.generate_content_config(config);
    }
    let requested_tools = requested.as_deref().map(|tools| canonical_selectors(tools));
    let ancestor_tools = ancestors
        .iter()
        .map(|list| canonical_selectors(list))
        .collect();
    for toolset in filtered_toolsets(
        toolsets,
        &excluded,
        isolated,
        grant,
        requested,
        &ancestors,
        &|name| host.toolset_lists_statically(name),
    )
    .await?
    {
        builder = builder.toolset(surface.record_groups(Arc::new(toolset)));
    }
    if let Some(nested) = &nested {
        builder = builder.toolset(nested.toolset());
    }
    // ADR-0073: the child's own `read_tools` and `call_tool`. They are no
    // tools of the grant, so they are not filtered by it: what they reach is
    // only what the child's own request holds.
    builder = builder.toolset(surface.toolset());
    let agent = host.wrap_agent(
        &identity,
        Arc::new(
            host.configure_builder(&identity, builder)
                .build()
                .map_err(|_| "subagent_invalid")?,
        ),
    );
    let (runner, sessions) = child_runner(agent, &identity.agent_id).await?;
    let (inbox, messages) = mpsc::unbounded_channel();
    let child = build_child_handle(
        identity,
        counters,
        isolated,
        steps,
        budget,
        requested_tools,
        ancestor_tools,
        inbox,
        nested,
    );
    host.started(child.identity());
    spawn_child_run(&child, runner, sessions, messages, task, host);
    Ok(child)
}

/// Start the child's first run on a task of its own, abortable through the
/// child's handle. The child's controls report on the parent run's signal
/// sink (ADR-0058 E3.2): a task-local does not cross the spawn by itself.
fn spawn_child_run(
    child: &Child,
    runner: Runner,
    sessions: Arc<InMemorySessionService>,
    messages: mpsc::UnboundedReceiver<String>,
    task: String,
    host: Arc<dyn SubAgentHost>,
) {
    let mut abort = child
        .shared
        .abort
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    let run = tokio::spawn(crate::security_signals::carry(drive(
        child.clone(),
        runner,
        sessions,
        messages,
        task,
        host,
    )));
    *abort = Some(run.abort_handle());
}

fn canonical_selectors(tools: &[RequestedTool]) -> Vec<String> {
    tools.iter().map(RequestedTool::canonical).collect()
}

#[allow(clippy::too_many_arguments)]
fn build_child_handle(
    identity: ChildIdentity,
    counters: Arc<Counters>,
    isolated: bool,
    steps_budget: u32,
    token_budget: u64,
    requested_tools: Option<Vec<String>>,
    ancestor_tools: Vec<Vec<String>>,
    inbox: mpsc::UnboundedSender<String>,
    descendants: Option<Arc<super::Registry>>,
) -> Child {
    let (status, _) = watch::channel(ChildStatus::Running);
    Child {
        shared: Arc::new(Shared {
            identity,
            state: Mutex::new(State {
                status: ChildStatus::Running,
                result: None,
                error: None,
                pause: None,
                pending: 0,
            }),
            status,
            counters,
            isolated,
            steps_budget,
            token_budget,
            requested_tools,
            ancestor_tools,
            inbox: Mutex::new(Some(inbox)),
            abort: Mutex::new(None),
            descendants,
        }),
    }
}

/// The child's runner over a session of its own, named by its id.
async fn child_runner(
    agent: Arc<dyn adk_core::Agent>,
    agent_id: &str,
) -> Result<(Runner, Arc<InMemorySessionService>), &'static str> {
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: APP_NAME.to_owned(),
            user_id: USER_ID.to_owned(),
            session_id: Some(agent_id.to_owned()),
            state: HashMap::new(),
        })
        .await
        .map_err(|_| "subagent_session_unavailable")?;
    let runner = Runner::builder()
        .app_name(APP_NAME)
        .agent(agent)
        .session_service(Arc::clone(&sessions) as Arc<dyn SessionService>)
        .run_config(RunConfig {
            streaming_mode: StreamingMode::None,
            ..RunConfig::default()
        })
        .build()
        .map_err(|_| "subagent_invalid")?;
    Ok((runner, sessions))
}

/// The child's life: its task, then each message sent to it, one run each
/// on its own session, until it is closed or the parent's run ends.
async fn drive(
    child: Child,
    runner: Runner,
    sessions: Arc<InMemorySessionService>,
    mut messages: mpsc::UnboundedReceiver<String>,
    task: String,
    host: Arc<dyn SubAgentHost>,
) {
    let mut message = task;
    loop {
        let outcome = run(&child, &runner, &sessions, message, host.as_ref()).await;
        let settled = child.settle(outcome);
        // #1824: a child that answered or ended no longer waits for its own
        // children; they stop before it is reported.
        if child.status() != ChildStatus::Running {
            child.close_descendants();
        }
        if settled {
            host.finished(child.identity(), &child.report());
        }
        // Only an answered child is continued; any other end is final.
        if !matches!(
            child.status(),
            ChildStatus::Running | ChildStatus::Completed
        ) {
            return;
        }
        match messages.recv().await {
            Some(next) => {
                child.take_pending();
                message = next;
            }
            None => return,
        }
    }
}

async fn run(
    child: &Child,
    runner: &Runner,
    sessions: &InMemorySessionService,
    message: String,
    host: &dyn SubAgentHost,
) -> Outcome {
    let identity = child.identity();
    let content = Content::new("user").with_text(message);
    let content = match host.run_clock() {
        Some(clock) => clock.append_note(content),
        None => content,
    };
    let Ok(mut stream) = runner.run_str(USER_ID, &identity.agent_id, content).await else {
        return Outcome::Failed(None);
    };
    let mut last: Option<String> = None;
    let mut pending_pause: Option<ChildPause> = None;
    while let Some(event) = stream.next().await {
        match event {
            Ok(event) => {
                if let Some(text) = model_text(&event) {
                    last = Some(text);
                }
                host.event(identity, &event);
                if let Some(request) = event.actions.tool_confirmation.as_ref() {
                    let card = match host.on_pause(identity, &event) {
                        Ok(card) => card,
                        Err(code) => return Outcome::FailedWith(last, code),
                    };
                    let session_events = sessions
                        .get(GetRequest {
                            app_name: APP_NAME.to_owned(),
                            user_id: USER_ID.to_owned(),
                            session_id: identity.agent_id.clone(),
                            num_recent_events: None,
                            after: None,
                        })
                        .await
                        .map(|session| session.events().all())
                        .unwrap_or_default();
                    let remaining_steps = child
                        .shared
                        .steps_budget
                        .saturating_sub(child.shared.counters.steps());
                    let remaining_input_tokens = child
                        .shared
                        .token_budget
                        .saturating_sub(child.shared.counters.input_tokens());
                    pending_pause = Some(ChildPause {
                        tool_name: request.tool_name.clone(),
                        tool_call_id: request.function_call_id.clone().unwrap_or_default(),
                        arguments: request.args.clone(),
                        invocation_id: event.invocation_id.clone(),
                        confirmation_event: event,
                        card,
                        session_events,
                        depth: identity.depth,
                        isolated: child.shared.isolated,
                        requested_tools: child.shared.requested_tools.clone(),
                        ancestor_tools: child.shared.ancestor_tools.clone(),
                        remaining_steps,
                        remaining_input_tokens,
                    });
                }
            }
            Err(error) => {
                let text = error.to_string();
                return if text.contains(BUDGET_EXHAUSTED) {
                    Outcome::Exhausted(last)
                } else if crate::step_limit::reached(&error) {
                    Outcome::StepLimit(last)
                } else {
                    tracing::warn!(
                        event = "subagent_failed",
                        agent_id = %identity.agent_id,
                        error = %error,
                        "a sub-agent's run ended in an error"
                    );
                    Outcome::Failed(last)
                };
            }
        }
    }
    if let Some(pause) = pending_pause {
        return Outcome::Paused(Box::new(pause), last);
    }
    Outcome::Answered(last)
}

/// The text of one finished model answer.
fn model_text(event: &Event) -> Option<String> {
    if event.llm_response.partial {
        return None;
    }
    let content = event.llm_response.content.as_ref()?;
    if content.role != "model" {
        return None;
    }
    let text: String = content
        .parts
        .iter()
        .filter_map(|part| match part {
            Part::Text { text } => Some(text.as_str()),
            _ => None,
        })
        .collect();
    (!text.trim().is_empty()).then_some(text)
}
