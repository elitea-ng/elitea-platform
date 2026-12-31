//! The two tools of tools on demand (ADR-0073 decision 1) and the state they
//! share with the model facade.
//!
//! Every assembly path binds [`READ_TOOLS`] and [`CALL_TOOL`] beside the
//! agent's other tools, because the agent loop answers a call of an unbound
//! name with "tool not found". The model facade decides for each request
//! which tools are deferred ([`crate::tool_deferral::defer_request`]) and
//! records the plan of the request in the run's [`ToolSurfaceControl`]; these
//! tools read it, so a name resolves against the tools of the latest request
//! of this agent and never against everything the run has bound.
//!
//! A valid `call_tool` never reaches `CallTool`: the facade replaces it with
//! the call of the real tool when the model's answer is read. What reaches it
//! is a call that was refused, and it answers with the reason. Nothing runs.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::atomic::{AtomicBool, AtomicU32, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, OnceLock, PoisonError};

use adk_core::{Content, Part, Tool, ToolContext, Toolset};
use adk_tool::BasicToolset;
use async_trait::async_trait;
use serde_json::{Value, json};

use crate::tool_deferral::{
    CALL_TOOL, CALL_TOOL_DESCRIPTION, CallRecord, DeferralSettings, READ_TOOLS,
    READ_TOOLS_DESCRIPTION, TOOLSET_NAME, ToolPlan, call_tool_parameters, read_tools_parameters,
};
use crate::toolkits::tool_binding::FrozenToolset;

/// The operator's emergency switch (`worker.runtime.toolSurface=full`): every
/// definition is sent in the whole installation. It is set once, at start.
static OPERATOR_SEND_ALL: AtomicBool = AtomicBool::new(false);

/// Set the operator's switch.
pub fn set_operator_send_all(send_all: bool) {
    OPERATOR_SEND_ALL.store(send_all, Ordering::Relaxed);
}

/// Whether the operator sends every definition.
#[must_use]
pub fn operator_send_all() -> bool {
    OPERATOR_SEND_ALL.load(Ordering::Relaxed)
}

/// What one agent's model facade and its two tools share: the group (toolkit
/// or module) of each bound tool, the settings of the decision, and the plan
/// of the latest model request.
#[derive(Debug)]
pub struct ToolSurfaceControl {
    groups: OnceLock<BTreeMap<String, String>>,
    /// The tools a recording toolset listed ([`Self::record_groups`]).
    listed: Mutex<BTreeMap<String, String>>,
    calls: Arc<CallRecord>,
    settings: DeferralSettings,
    /// Set when the Auto-discovery tools are bound, after the settings.
    discovery: AtomicBool,
    plan: Mutex<Option<Arc<ToolPlan>>>,
    /// The plan of a run whose surface stays as it is, with the tool list it
    /// was made for ([`Self::frozen_plan`]).
    frozen: Mutex<Option<(u64, Option<Arc<ToolPlan>>)>>,
    reads: FreeReads,
    refused: RefusedCalls,
}

/// The answers of `read_tools` after which a run sends every definition: a
/// run that keeps reading definitions saves nothing with the list, and each
/// tool it reaches costs it two steps.
pub const READS_BEFORE_FALLBACK: u32 = 3;

/// How many answers of `read_tools` the history holds (calls, not names: a
/// repeated read counts too). The count comes from the history of the
/// request, so it is the same after a restart of the worker.
#[must_use]
pub fn read_answers_in(contents: &[Content]) -> u32 {
    let count = contents
        .iter()
        .flat_map(|content| content.parts.iter())
        .filter(|part| {
            matches!(part, Part::FunctionResponse { function_response, .. }
                if function_response.name == READ_TOOLS)
        })
        .count();
    u32::try_from(count).unwrap_or(u32::MAX)
}

/// The same refusal in a row, after which the model is told to stop.
pub const EQUAL_REFUSALS_BEFORE_STOP: u32 = 5;

/// The argument that marks a `call_tool` the facade made out of an answer that
/// only wrote a call as text: it answers with the fixed correction.
pub const WRITTEN_AS_TEXT: &str = "written_as_text";
/// Answers written as a call that are replaced by a correction in one run;
/// after that the text is shown as it is.
pub const MAX_TEXT_CORRECTIONS: u32 = 2;

/// The calls of `call_tool` that were refused (not the tools that failed).
#[derive(Debug, Default)]
struct RefusedCalls {
    total: AtomicU32,
    /// A `read_tools` or `call_tool` call was made in this run.
    surface_used: AtomicBool,
    /// The arguments of the latest refusal and how many in a row had them.
    streak: Mutex<(String, u32)>,
    fell_back: AtomicBool,
    /// The most answers of `read_tools` a request of the run held.
    reads_seen: AtomicU32,
    /// Written calls replaced by a correction.
    corrections: AtomicU32,
}

/// Free reads in a row, before and after a summary of the history (decision
/// 5 of the ADR). On a route that may switch to every definition the limits
/// are reached only when not everything fits the model's input: from the third
/// answer of `read_tools` the run sends every definition that fits.
pub const FREE_READS_PER_SEGMENT: u32 = 5;
/// Free reads in one run.
pub const FREE_READS_PER_RUN: u32 = 20;

/// The answers of a run that only read definitions, and so did not use up a
/// step.
#[derive(Debug, Default)]
struct FreeReads {
    segment: AtomicU32,
    total: AtomicU32,
    history_len: AtomicUsize,
    /// The tools whose whole definition is in the history of the latest
    /// request (a `read_tools` answer that is still there).
    in_history: Mutex<BTreeSet<String>>,
    /// The answers of the step in progress that brought a definition, and
    /// those that only pointed back to one in the history.
    fresh: AtomicBool,
    repeated: AtomicBool,
}

impl ToolSurfaceControl {
    /// A control with no request yet. `groups` maps each bound tool's name
    /// to its toolkit or module.
    #[must_use]
    pub fn new(groups: BTreeMap<String, String>, settings: DeferralSettings) -> Arc<Self> {
        let control = Self::pending(settings);
        control.bind_groups(groups);
        control
    }

    /// A control whose groups are known once the tools are bound
    /// ([`Self::bind_groups`]): the toolset exists before the binding, which
    /// reserves its two names.
    #[must_use]
    pub fn pending(settings: DeferralSettings) -> Arc<Self> {
        Arc::new(Self {
            groups: OnceLock::new(),
            listed: Mutex::new(BTreeMap::new()),
            calls: Arc::new(CallRecord::default()),
            settings,
            discovery: AtomicBool::new(false),
            plan: Mutex::new(None),
            frozen: Mutex::new(None),
            reads: FreeReads::default(),
            refused: RefusedCalls::default(),
        })
    }

    /// Whether a step whose calls had these names is free: it only called
    /// `read_tools`, and the free reads of this stretch (reads in a row, reset
    /// by every step of another kind or by a summary) and of the run are not
    /// used up. A free step counts against nothing but the time it
    /// takes: not the step limit, not the turn limit of the model binding.
    #[must_use]
    pub fn free_read(&self, names: &[String]) -> bool {
        let reads = &self.reads;
        if !names.iter().any(|name| name == CALL_TOOL) {
            // A step with no `call_tool` ends a run of equal refusals.
            *self
                .refused
                .streak
                .lock()
                .unwrap_or_else(PoisonError::into_inner) = (String::new(), 0);
        }
        let fresh = reads.fresh.swap(false, Ordering::AcqRel);
        let repeated = reads.repeated.swap(false, Ordering::AcqRel);
        if names.is_empty() || names.iter().any(|name| name != READ_TOOLS) {
            // A step that calls another tool ends the stretch of reads.
            reads.segment.store(0, Ordering::Release);
            return false;
        }
        if repeated && !fresh {
            // Everything it asked for is above: a step like any other.
            return false;
        }
        if reads.segment.load(Ordering::Acquire) >= FREE_READS_PER_SEGMENT
            || reads.total.load(Ordering::Acquire) >= FREE_READS_PER_RUN
        {
            return false;
        }
        reads.segment.fetch_add(1, Ordering::AcqRel);
        reads.total.fetch_add(1, Ordering::AcqRel);
        true
    }

    /// A call of `call_tool` was refused (the first one brings every
    /// definition, see `fallback_due`). Returns how many refusals with the
    /// same arguments came in a row, this one included.
    pub fn note_refusal(&self, args: &Value) -> u32 {
        self.refused.total.fetch_add(1, Ordering::AcqRel);
        let key = args.to_string();
        let mut streak = self
            .refused
            .streak
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        if streak.0 == key {
            streak.1 += 1;
        } else {
            *streak = (key, 1);
        }
        streak.1
    }

    /// Take one of the run's corrections for an answer that only wrote a
    /// call. The number it is, or `None` when the run used them up.
    pub fn take_text_correction(&self) -> Option<u32> {
        let taken = self.refused.corrections.fetch_add(1, Ordering::AcqRel);
        (taken < MAX_TEXT_CORRECTIONS).then_some(taken + 1)
    }

    /// Refused calls of `call_tool` so far.
    #[must_use]
    pub fn refusals(&self) -> u32 {
        self.refused.total.load(Ordering::Acquire)
    }

    /// A `read_tools` or `call_tool` call was made.
    pub fn note_surface_used(&self) {
        self.refused.surface_used.store(true, Ordering::Release);
    }

    /// Whether this run made a `read_tools` or `call_tool` call yet.
    #[must_use]
    pub fn surface_used(&self) -> bool {
        self.refused.surface_used.load(Ordering::Acquire)
    }

    /// The answers of `read_tools` the history of a request holds
    /// ([`read_answers_in`]): the third one brings every definition.
    pub fn note_reads_in_history(&self, answers: u32) {
        self.refused.reads_seen.fetch_max(answers, Ordering::AcqRel);
    }

    /// Why the run should send every definition now, when it should and did
    /// not yet: the first refused call of `call_tool`, two answers that only
    /// wrote a call as text, or the third answer of `read_tools`. A closed set
    /// of three reasons.
    #[must_use]
    pub fn fallback_reason(&self) -> Option<&'static str> {
        if self.fell_back() {
            None
        } else if self.refusals() >= 1 {
            Some("call_tool_refused")
        } else if self.refused.corrections.load(Ordering::Acquire) >= MAX_TEXT_CORRECTIONS {
            Some("written_as_text")
        } else if self.refused.reads_seen.load(Ordering::Acquire) >= READS_BEFORE_FALLBACK {
            Some("definitions_read")
        } else {
            None
        }
    }

    /// Whether the run should send every definition now (see
    /// `fallback_reason`).
    #[must_use]
    pub fn fallback_due(&self) -> bool {
        self.fallback_reason().is_some()
    }

    /// Whether the run sends every definition from now on.
    #[must_use]
    pub fn fell_back(&self) -> bool {
        self.refused.fell_back.load(Ordering::Acquire)
    }

    /// Send every definition for the rest of the run. True the one time it
    /// changes.
    pub fn fall_back(&self) -> bool {
        !self.refused.fell_back.swap(true, Ordering::AcqRel)
    }

    /// The loop's check for a free step (`LlmAgentBuilder::free_iteration`).
    #[must_use]
    pub fn free_iteration(self: &Arc<Self>) -> adk_agent::FreeIteration {
        let control = Arc::clone(self);
        Arc::new(move |names| control.free_read(names))
    }

    /// How many steps were given back so far: what the model binding adds to
    /// its turn limit.
    #[must_use]
    pub fn granted_reads(&self) -> u32 {
        self.reads.total.load(Ordering::Acquire)
    }

    /// Remember which definitions are still whole in the history of the
    /// request about to be sent: a compaction that removed an answer takes
    /// its names out again.
    pub fn note_read_definitions(&self, contents: &[Content]) {
        let mut read = BTreeSet::new();
        for part in contents.iter().flat_map(|content| content.parts.iter()) {
            if let Part::FunctionResponse {
                function_response, ..
            } = part
            {
                read_definitions(
                    &function_response.name,
                    &function_response.response,
                    &mut read,
                );
            }
        }
        *self
            .reads
            .in_history
            .lock()
            .unwrap_or_else(PoisonError::into_inner) = read;
    }

    /// Whether the whole definition of `name` is in the history of the latest
    /// request (a `read_tools` answer that is still there).
    #[must_use]
    pub fn definition_read(&self, name: &str) -> bool {
        self.reads
            .in_history
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .contains(name)
    }

    /// The history of a request is shorter than the last one's: it was
    /// summarized, and 5 more reads are free.
    pub fn note_history(&self, len: usize) {
        let before = self.reads.history_len.swap(len, Ordering::AcqRel);
        if len < before {
            self.reads.segment.store(0, Ordering::Release);
        }
    }

    /// Name the toolkit or module of each bound tool. Only the first call
    /// counts.
    pub fn bind_groups(&self, groups: BTreeMap<String, String>) {
        let _ = self.groups.set(groups);
    }

    /// The toolkit or module of each bound tool: the bound groups and the
    /// tools that recording toolsets listed.
    #[must_use]
    pub fn groups(&self) -> BTreeMap<String, String> {
        let mut groups = self.groups.get().cloned().unwrap_or_default();
        let listed = self.listed.lock().unwrap_or_else(PoisonError::into_inner);
        for (tool, group) in listed.iter() {
            groups.entry(tool.clone()).or_insert_with(|| group.clone());
        }
        groups
    }

    /// A toolset that gives the group of every tool it lists to this control,
    /// for an agent whose tools are listed when its run starts (a sub-agent).
    #[must_use]
    pub fn record_groups(self: &Arc<Self>, inner: Arc<dyn Toolset>) -> Arc<dyn Toolset> {
        Arc::new(RecordingToolset {
            inner,
            control: Arc::clone(self),
        })
    }

    /// The calls this run's answers made, to write the history back exactly.
    #[must_use]
    pub fn calls(&self) -> &Arc<CallRecord> {
        &self.calls
    }

    /// The run has Auto-discovery in a mode after `legacy`: see
    /// [`DeferralSettings::discovery`]. Called before the first request.
    pub fn keep_discovery_direct(&self) {
        self.discovery.store(true, Ordering::Release);
    }

    /// The settings of the decision, with the operator's switch applied.
    #[must_use]
    pub fn settings(&self) -> DeferralSettings {
        self.settings_with_operator(operator_send_all())
    }

    /// [`Self::settings`] with the operator's switch given, so a test does not
    /// touch the installation-wide one.
    #[must_use]
    pub fn settings_with_operator(&self, operator_send_all: bool) -> DeferralSettings {
        let mut settings = self.settings.clone();
        settings.send_all |= operator_send_all;
        settings.discovery |= self.discovery.load(Ordering::Acquire);
        settings
    }

    /// The plan of the first request of the run, again for every later request
    /// whose tool list is the same (`key` stands for the list, the groups and
    /// the limits). A tool list that really changed gets a new plan, which then
    /// is the one kept. `make` runs only when there is nothing to keep.
    pub fn frozen_plan(
        &self,
        key: u64,
        make: impl FnOnce() -> Option<Arc<ToolPlan>>,
    ) -> Option<Arc<ToolPlan>> {
        let mut frozen = self.frozen.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some((kept, plan)) = frozen.as_ref()
            && *kept == key
        {
            return plan.clone();
        }
        let plan = make();
        *frozen = Some((key, plan.clone()));
        plan
    }

    /// The plan of the model request just sent (`None`: nothing deferred).
    pub fn record(&self, plan: Option<Arc<ToolPlan>>) {
        *self.plan.lock().unwrap_or_else(PoisonError::into_inner) = plan;
    }

    /// The plan of the latest model request.
    #[must_use]
    pub fn current(&self) -> Option<Arc<ToolPlan>> {
        self.plan
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
    }

    fn tools(self: &Arc<Self>) -> Vec<Arc<dyn Tool>> {
        vec![
            Arc::new(ReadTools {
                control: Arc::clone(self),
            }),
            Arc::new(CallTool {
                control: Arc::clone(self),
            }),
        ]
    }

    /// The two tools as one toolset.
    #[must_use]
    pub fn toolset(self: &Arc<Self>) -> Arc<dyn Toolset> {
        Arc::new(BasicToolset::new(TOOLSET_NAME, self.tools()))
    }

    /// The two tools as a frozen toolset, for the binder that reserves their
    /// names against the tools of toolkits.
    #[must_use]
    pub fn frozen(self: &Arc<Self>) -> FrozenToolset {
        FrozenToolset::new(TOOLSET_NAME, self.tools())
    }
}

struct ReadTools {
    control: Arc<ToolSurfaceControl>,
}

#[async_trait]
impl Tool for ReadTools {
    fn name(&self) -> &str {
        READ_TOOLS
    }

    fn description(&self) -> &str {
        READ_TOOLS_DESCRIPTION
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(read_tools_parameters())
    }

    // It changes nothing and reaches no outside system.
    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    async fn execute(&self, _ctx: Arc<dyn ToolContext>, args: Value) -> adk_core::Result<Value> {
        Ok(self.control.current().map_or_else(
            || {
                json!({
                    "error": "every tool is already in your tool list",
                    "hint": "Nothing was read.",
                })
            },
            |plan| {
                let read = self
                    .control
                    .reads
                    .in_history
                    .lock()
                    .unwrap_or_else(PoisonError::into_inner)
                    .clone();
                let (answer, new) = plan.read_with(&args, &read);
                let flag = if new {
                    &self.control.reads.fresh
                } else {
                    &self.control.reads.repeated
                };
                flag.store(true, Ordering::Release);
                answer
            },
        ))
    }
}

struct CallTool {
    control: Arc<ToolSurfaceControl>,
}

#[async_trait]
impl Tool for CallTool {
    fn name(&self) -> &str {
        CALL_TOOL
    }

    fn description(&self) -> &str {
        CALL_TOOL_DESCRIPTION
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(call_tool_parameters())
    }

    // A call that was refused runs nothing, so it is safe to run beside
    // others.
    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    async fn execute(&self, _ctx: Arc<dyn ToolContext>, args: Value) -> adk_core::Result<Value> {
        Ok(self.control.current().map_or_else(
            || {
                json!({
                    "error": "every tool is already in your tool list: call it by its name",
                    "hint": "Nothing ran.",
                })
            },
            |plan| {
                if args.get(WRITTEN_AS_TEXT).is_some() {
                    // Counted as a correction, not as a refused call.
                    return json!({
                        "error": "that call was written as text, so it was not made",
                        "hint": "Nothing ran. Make the call with the tool call, do not write it as text.",
                    });
                }
                let streak = self.control.note_refusal(&args);
                if streak >= EQUAL_REFUSALS_BEFORE_STOP {
                    return json!({
                        "error": format!("this call was refused {streak} times in a row with the same values"),
                        "hint": "Nothing ran. Stop repeating it. Tell the person what you could not do, or use another tool.",
                    });
                }
                plan.refusal_for_with(&args, &|name| self.control.definition_read(name))
            },
        ))
    }
}

/// A toolset that records, as the listing of its tools passes through, the
/// group of each tool in the run's control.
struct RecordingToolset {
    inner: Arc<dyn Toolset>,
    control: Arc<ToolSurfaceControl>,
}

#[async_trait]
impl Toolset for RecordingToolset {
    fn name(&self) -> &str {
        self.inner.name()
    }

    async fn tools(
        &self,
        ctx: Arc<dyn adk_core::ReadonlyContext>,
    ) -> adk_core::Result<Vec<Arc<dyn Tool>>> {
        let tools = self.inner.tools(ctx).await?;
        let mut listed = self
            .control
            .listed
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        for tool in &tools {
            listed.insert(tool.name().to_owned(), self.inner.name().to_owned());
        }
        Ok(tools)
    }
}

/// The names of the whole definitions an answer of tool `tool` holds: those of
/// a `read_tools` answer, the one a refused `call_tool` call answered with, and
/// the one added to the error of a tool that ran without having been read
/// (`tool_definition`, in the answer of that same tool).
pub(crate) fn read_definitions(tool: &str, answer: &Value, read: &mut BTreeSet<String>) {
    let whole = |definition: &Value, read: &mut BTreeSet<String>| {
        if let Some(name) = definition.get("name").and_then(Value::as_str)
            && definition.get("parameters").is_some()
        {
            read.insert(name.to_owned());
        }
    };
    if tool == READ_TOOLS {
        collect_read_names(answer, read, 0);
    } else if tool == CALL_TOOL
        && let Some(definition) = answer.get("definition")
    {
        whole(definition, &mut *read);
    }
    // Only the answer of the tool the definition is of: another tool's answer
    // cannot mark tools as read.
    if let Some(definition) = answer
        .get("tool_definition")
        .filter(|definition| definition.get("name").and_then(Value::as_str) == Some(tool))
    {
        whole(definition, &mut *read);
    }
}

/// The names of the whole definitions in a `read_tools` answer: the members of
/// its `tools` that still have their `parameters` (an elided answer has none).
fn collect_read_names(answer: &Value, read: &mut BTreeSet<String>, depth: usize) {
    let Some(object) = answer.as_object().filter(|_| depth < 3) else {
        return;
    };
    if let Some(tools) = object.get("tools").and_then(Value::as_array) {
        for tool in tools {
            if let Some(name) = tool.get("name").and_then(Value::as_str)
                && tool.get("parameters").is_some()
            {
                read.insert(name.to_owned());
            }
        }
    }
    for inner in object.values() {
        collect_read_names(inner, read, depth + 1);
    }
}
