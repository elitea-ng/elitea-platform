//! Bounded first-class internal tools owned by the native agent runtime.
//!
//! Internal tools are selected by application/conversation configuration but
//! are not configured external toolkit snapshots. `ask_user` is intentionally
//! implemented as an ordinary ADK tool plus native confirmation: the durable
//! confirmation event parks the exact model call, and resume substitutes the
//! user's answer under that same function-call ID.

use std::sync::Arc;

use adk_rust::tool::BasicToolset;
use adk_rust::{AdkError, Tool, ToolContext, Toolset};
use async_trait::async_trait;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};

use elitea_agent_runtime::host::{HostError, HostErrorCode, PlatformWriter};

use crate::transport::runtime_context::{ProjectContextWriteRequest, SkillWriteRequest};

pub(crate) const ASK_USER_TOOL_NAME: &str = "ask_user";
/// The two chat-authored builder modules (#940 A8).
///
/// They are NOT in `PLATFORM_INTERNAL_TOOLS` below, and the distinction is the
/// whole point of that list: it names what this runtime RECOGNIZES and SKIPS.
/// These two it implements — `SkillsBuilderTool` and `ProjectContextBuilderTool`
/// in this file, writing through the claim-bound content listener — so they
/// bind real tools instead of a warning.
pub(crate) const SKILLS_BUILDER_TOOL_NAME: &str = "skills_builder";
pub(crate) const PROJECT_CONTEXT_BUILDER_TOOL_NAME: &str = "project_context_builder";
// Unified builder alias (#7383): enables both skills_builder and project_context_builder
// alongside the unified builder surface while preserving Main's catalogue drift check.
const ELITEA_BUILDER_TOOL_NAME: &str = "elitea_builder";
/// The platform's Data Analysis toggle (ADR-0033). Unlike the two builders it
/// starts out SKIPPED, with the usual notice, on every path: only the ordinary
/// agent assembly, which has the Office host (objects) to read the attachments
/// with, marks it served ([`InternalToolCatalog::serving_data_analysis`]).
/// Pipelines and nested child agents bind no data tools, and keep saying so.
pub(crate) const DATA_ANALYSIS_TOOL_NAME: &str = "data_analysis";
/// The image generation toggle (#1969), served like `data_analysis`.
pub(crate) const IMAGE_GENERATION_TOOL_NAME: &str = "image_generation";
/// The Code sandbox toggle (`pyodide`), served like `data_analysis`: it
/// starts SKIPPED on every path and only the assembly that has the platform's
/// code sandbox marks it served ([`InternalToolCatalog::serving_code_sandbox`]).
pub(crate) const CODE_SANDBOX_TOOL_NAME: &str = "pyodide";
const SKILLS_BUILDER_TOOLSET_NAME: &str = "skills_builder";
const PROJECT_CONTEXT_BUILDER_TOOLSET_NAME: &str = "project_context_builder";
const CREATE_SKILL_TOOL_NAME: &str = "create_or_update_skill";
const WRITE_PROJECT_CONTEXT_TOOL_NAME: &str = "write_project_context";

/// The three first-class platform toggles that `PLATFORM_INTERNAL_TOOLS` used
/// to skip and this runtime now serves. They are recognized here by name only;
/// what each does lives in its own module.
pub(crate) const PLANNER_TOOL_NAME: &str = "planner";
pub(crate) const LAZY_TOOLS_TOOL_NAME: &str = "lazy_tools_mode";
pub(crate) const ATTACHMENTS_TOOL_NAME: &str = "attachments";
/// The runtime's read-only sub-agents (#1226), bound by the ordinary agent
/// assembly: on the toggle, and on every cloud-executor workspace turn.
/// A literal, like the names above, for Main's catalogue drift test to read;
/// it is the runtime's own name (asserted below).
pub(crate) const SUBAGENTS_TOOL_NAME: &str = "subagents";

/// The platform's authorable internal-tool names this runtime does NOT
/// implement yet — the create-agent form's own catalogue
/// (`apps/elitea-web/src/features/agents/lib/internalTools.ts`), less what it
/// serves: `ask_user`, the two builders, and (since the planner / attachments /
/// Smart Tools Selection port) `planner`, `attachments` and `lazy_tools_mode`,
/// and `subagents`.
///
/// The Python worker is NOT the runtime that serves all of these, whatever
/// this comment used to claim. It skips `pyodide` because its image ships no
/// Deno and the SDK's sandbox tool raises on construction without one
/// (`services/elitea-worker-python/src/elitea_worker/agents/internal_tools.py`).
/// This runtime serves `pyodide` as `run_code` through the platform's code
/// sandbox when the deployment has one (the name stays in the list below like
/// `data_analysis`: it is skipped, with the notice, wherever no sandbox is
/// lent).
///
/// A name on this list is SKIPPED with a warning rather than refused, for the
/// same reason `materialize_configured_toolsets` skips an unimplemented
/// toolkit family: these are honest capabilities of the product that a user
/// can toggle on from the agent form, and refusing the whole profile turned
/// every such toggle into an agent that stops answering with a message naming
/// neither the toggle nor the runtime. Measured in a live browser — the
/// previous UI seeded `internal_mcp` into every version and every one of
/// those agents was dead on this runtime.
///
/// A string OUTSIDE this list (and outside the served names) is still an
/// unsupported capability: it names nothing the platform can do, so the honest
/// answer stays a refusal.
const PLATFORM_INTERNAL_TOOLS: &[&str] = &[
    "data_analysis",
    "image_generation",
    "internal_mcp",
    "pyodide",
    "swarm",
];
pub(crate) const ASK_USER_TOOLSET_NAME: &str = "ask_user";
pub(crate) const ASK_USER_GUARDRAIL_TYPE: &str = "clarifying_question";
pub(crate) const ASK_USER_ANSWER_ACTION: &str = "answer";
pub(crate) const ASK_USER_METADATA_KEY: &str = "elitea.ask_user.v1";

const MAX_QUESTIONS: usize = 4;
const MAX_OPTIONS: usize = 8;
const MAX_QUESTION_BYTES: usize = 2_000;
const MAX_HEADER_BYTES: usize = 128;
const MAX_OPTION_LABEL_BYTES: usize = 256;
const MAX_OPTION_DESCRIPTION_BYTES: usize = 1_000;
const MAX_QUESTION_ID_BYTES: usize = 64;
const MAX_ENCODED_REQUEST_BYTES: usize = 16 * 1_024;
const MAX_ANSWER_BYTES: usize = 16 * 1_024;

const ASK_USER_DESCRIPTION: &str = "Ask the user a clarifying question when information is missing or the requested choice is ambiguous instead of guessing. Present 1-4 questions, each with a short header and selectable options; the user can choose an option or provide another answer when allowed. Use this only for genuine decision points, not to request permission to run another tool.";

fn log_skipped(name: &str) {
    tracing::warn!(
        event = "agent_internal_tool_skipped",
        reason_code = "internal_tool_unsupported",
        internal_tool = name,
        "internal tool is unavailable in this runtime and was omitted from the agent"
    );
}

/// Strict, frozen set of runtime-owned internal tool capabilities.
///
/// `skipped` is a bitmask over `PLATFORM_INTERNAL_TOOLS`' own indices (it has
/// 5 entries, so a `u8` is exact) rather than a `Vec<&str>`: this type stays
/// `Copy`, which every existing caller already relies on
/// (`OrdinaryRuntimeBindings::with_internal_tools` takes it by value, and
/// `session.rs` reads a copy out of a struct it is about to move — see
/// `assemble_ordinary_native_with_sessions_and_runtime_catalogs`). A `Vec`
/// field would force every one of those call sites to clone or restructure.
#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
#[allow(
    clippy::struct_excessive_bools,
    reason = "independent, Copy toggles: the catalog is read by value at every call site"
)]
pub(crate) struct InternalToolCatalog {
    ask_user: bool,
    /// #940 A8's two modules. Plain flags beside `ask_user` rather than bits in
    /// `skipped`, because `skipped` means "recognized and NOT served" — putting
    /// an implemented capability there would make `skipped_tools_notice_text`
    /// tell the user the tool is unavailable in the same turn it runs.
    skills_builder: bool,
    project_context_builder: bool,
    elitea_builder: bool,
    /// ADR-0033: the data tools, bound when the run can read the bucket.
    data_analysis: bool,
    /// #1969: the image generation tool, bound when the run has an image
    /// model and the images API.
    image_generation: bool,
    /// The Code sandbox toggle (`pyodide`): bound when the deployment has a
    /// code sandbox, through the same seam `run_analysis_code` uses.
    code_sandbox: bool,
    /// The planner, Smart Tools Selection and attachments toggles. Flags
    /// beside the others, for the same reason: they are served, not skipped.
    planner: bool,
    lazy_tools: bool,
    attachments: bool,
    /// The sub-agents toggle (#1226), served like the three above.
    subagents: bool,
    skipped: u8,
}

impl InternalToolCatalog {
    #[must_use]
    pub(crate) const fn empty() -> Self {
        Self {
            ask_user: false,
            skills_builder: false,
            project_context_builder: false,
            elitea_builder: false,
            data_analysis: false,
            image_generation: false,
            code_sandbox: false,
            planner: false,
            lazy_tools: false,
            attachments: false,
            subagents: false,
            skipped: 0,
        }
    }

    pub(crate) fn from_values(values: Option<&Value>) -> Result<Self, InternalToolError> {
        let Some(values) = values else {
            return Ok(Self::default());
        };
        let values = values.as_array().ok_or(InternalToolError::InvalidInput)?;
        let mut catalog = Self::default();
        for value in values {
            match value.as_str() {
                Some(ASK_USER_TOOL_NAME) => catalog.ask_user = true,
                Some(SKILLS_BUILDER_TOOL_NAME) => catalog.skills_builder = true,
                Some(PROJECT_CONTEXT_BUILDER_TOOL_NAME) => catalog.project_context_builder = true,
                Some(ELITEA_BUILDER_TOOL_NAME) => {
                    catalog.elitea_builder = true;
                    catalog.skills_builder = true;
                    catalog.project_context_builder = true;
                }
                Some(PLANNER_TOOL_NAME) => catalog.planner = true,
                Some(LAZY_TOOLS_TOOL_NAME) => catalog.lazy_tools = true,
                Some(ATTACHMENTS_TOOL_NAME) => catalog.attachments = true,
                Some(SUBAGENTS_TOOL_NAME) => catalog.subagents = true,
                Some(name) if PLATFORM_INTERNAL_TOOLS.contains(&name) => {
                    if name == DATA_ANALYSIS_TOOL_NAME {
                        catalog.data_analysis = true;
                    }
                    if name == IMAGE_GENERATION_TOOL_NAME {
                        catalog.image_generation = true;
                    }
                    if name == CODE_SANDBOX_TOOL_NAME {
                        catalog.code_sandbox = true;
                    }
                    // Same contract as the toolkit-family skip
                    // (`agent_toolkit_skipped` in materialize.rs): the agent
                    // runs WITHOUT a capability its author asked for, and a
                    // silent drop is how that reads as "the toggle works" —
                    // which is why, as of #866, the LOG below is no longer
                    // the only trace: `skipped` records the name too, and
                    // `skipped_tools_notice_text` (below) turns it into a
                    // message `session.rs` seeds into the conversation
                    // itself, so the run says so, not only the server log.
                    // data_analysis is logged where it is actually omitted
                    // (`toolsets`, `data_analysis_toolset`): the ordinary
                    // assembly serves it.
                    if name != DATA_ANALYSIS_TOOL_NAME
                        && name != IMAGE_GENERATION_TOOL_NAME
                        && name != CODE_SANDBOX_TOOL_NAME
                    {
                        log_skipped(name);
                    }
                    if let Some(index) = PLATFORM_INTERNAL_TOOLS
                        .iter()
                        .position(|candidate| *candidate == name)
                    {
                        // PLATFORM_INTERNAL_TOOLS has 5 entries; `skipped` is
                        // a u8, so every valid index fits in one bit.
                        catalog.skipped |= 1 << index;
                    }
                }
                Some(_) => return Err(InternalToolError::UnsupportedCapability),
                None => return Err(InternalToolError::InvalidInput),
            }
        }
        Ok(catalog)
    }

    pub(crate) fn from_names(values: &[String]) -> Result<Self, InternalToolError> {
        Self::from_values(Some(&Value::Array(
            values.iter().cloned().map(Value::String).collect(),
        )))
    }

    pub(crate) const fn merge(self, other: Self) -> Self {
        Self {
            ask_user: self.ask_user || other.ask_user,
            skills_builder: self.skills_builder || other.skills_builder,
            project_context_builder: self.project_context_builder || other.project_context_builder,
            elitea_builder: self.elitea_builder || other.elitea_builder,
            data_analysis: self.data_analysis || other.data_analysis,
            image_generation: self.image_generation || other.image_generation,
            code_sandbox: self.code_sandbox || other.code_sandbox,
            planner: self.planner || other.planner,
            lazy_tools: self.lazy_tools || other.lazy_tools,
            attachments: self.attachments || other.attachments,
            subagents: self.subagents || other.subagents,
            skipped: self.skipped | other.skipped,
        }
    }

    #[must_use]
    pub(crate) const fn with_ask_user(mut self) -> Self {
        self.ask_user = true;
        self
    }

    #[must_use]
    pub(crate) const fn with_code_sandbox(mut self) -> Self {
        self.code_sandbox = true;
        self
    }

    #[must_use]
    pub(crate) const fn ask_user_enabled(self) -> bool {
        self.ask_user
    }

    #[must_use]
    pub(crate) const fn skills_builder_enabled(self) -> bool {
        self.skills_builder
    }

    #[must_use]
    pub(crate) const fn project_context_builder_enabled(self) -> bool {
        self.project_context_builder
    }

    #[must_use]
    pub(crate) const fn elitea_builder_enabled(self) -> bool {
        self.elitea_builder
    }

    /// Scrub any raw `eio1.` internal OBO token from logs, events, errors, or LLM context.
    #[must_use]
    pub(crate) fn scrub_internal_run_token(text: &str) -> String {
        elitea_platform_rpc::scrub_internal_obo_tokens(text)
    }

    #[must_use]
    pub(crate) const fn data_analysis_enabled(self) -> bool {
        self.data_analysis
    }

    /// This catalog with the data tools marked as served: the run can read the
    /// bucket, so the notice that says they are unavailable is withdrawn. Only
    /// the assembly that binds [`Self::data_analysis_toolset`] calls it.
    #[must_use]
    pub(crate) fn serving_data_analysis(mut self) -> Self {
        if self.data_analysis
            && let Some(index) = PLATFORM_INTERNAL_TOOLS
                .iter()
                .position(|name| *name == DATA_ANALYSIS_TOOL_NAME)
        {
            self.skipped &= !(1 << index);
        }
        self
    }

    #[cfg(test)]
    #[must_use]
    pub(crate) const fn code_sandbox_enabled(self) -> bool {
        self.code_sandbox
    }

    /// This catalog with `pyodide` marked as served (see
    /// [`Self::serving_data_analysis`]): the run has the code sandbox, so the
    /// notice that says the tool is unavailable is withdrawn.
    #[must_use]
    pub(crate) fn serving_code_sandbox(mut self) -> Self {
        if self.code_sandbox
            && let Some(index) = PLATFORM_INTERNAL_TOOLS
                .iter()
                .position(|name| *name == CODE_SANDBOX_TOOL_NAME)
        {
            self.skipped &= !(1 << index);
        }
        self
    }

    /// The `run_code` tool for this run, when the toggle is on, the
    /// deployment has a code sandbox to lend, and the tool policy admits it.
    /// Without a sandbox the toggle is skipped with the usual warning and
    /// notice; the agent still runs.
    pub(crate) fn code_sandbox_toolset(
        self,
        authority: Option<&elitea_agent_runtime::toolkits::CodeSandboxAuthority>,
        policy: &Arc<elitea_agent_runtime::toolkits::ToolAdmissionPolicy>,
    ) -> Option<Arc<dyn Toolset>> {
        if !self.code_sandbox {
            return None;
        }
        let Some(authority) = authority else {
            log_skipped(CODE_SANDBOX_TOOL_NAME);
            return None;
        };
        if authority.languages().is_empty() {
            // A runtime with no plain sandbox profile: nothing to run on.
            log_skipped(CODE_SANDBOX_TOOL_NAME);
            return None;
        }
        match elitea_agent_runtime::toolkits::build_code_sandbox_toolset(authority, policy) {
            Ok(Some(toolset)) => Some(Arc::new(toolset)),
            Ok(None) => {
                tracing::warn!(
                    event = "agent_internal_tool_blocked",
                    internal_tool = CODE_SANDBOX_TOOL_NAME,
                    "the deployment's tool policy blocks the pyodide toolkit"
                );
                None
            }
            Err(_) => {
                tracing::error!(
                    event = "agent_internal_tool_invalid",
                    internal_tool = CODE_SANDBOX_TOOL_NAME,
                    "the code sandbox tool definition was refused"
                );
                None
            }
        }
    }

    #[must_use]
    pub(crate) const fn image_generation_enabled(self) -> bool {
        self.image_generation
    }

    /// This catalog with `image_generation` marked as served (see
    /// [`Self::serving_data_analysis`]).
    #[must_use]
    pub(crate) fn serving_image_generation(mut self) -> Self {
        if self.image_generation
            && let Some(index) = PLATFORM_INTERNAL_TOOLS
                .iter()
                .position(|name| *name == IMAGE_GENERATION_TOOL_NAME)
        {
            self.skipped &= !(1 << index);
        }
        self
    }

    /// The image generation tool for this run, when the toggle is on, the run
    /// has an image model and the images API, and the tool policy admits it.
    /// A toggle that binds nothing keeps its "not available" notice, and the
    /// log says why.
    pub(crate) fn image_generation_toolset(
        self,
        authority: Option<&elitea_agent_runtime::toolkits::ImageGenerationAuthority>,
        policy: &Arc<elitea_agent_runtime::toolkits::ToolAdmissionPolicy>,
    ) -> Option<Arc<dyn Toolset>> {
        if !self.image_generation {
            return None;
        }
        let Some(authority) = authority else {
            log_skipped(IMAGE_GENERATION_TOOL_NAME);
            return None;
        };
        if let Some(reason) = authority.withheld() {
            tracing::warn!(
                event = "agent_internal_tool_skipped",
                reason_code = "image_generation_withheld",
                internal_tool = IMAGE_GENERATION_TOOL_NAME,
                reason,
                "the image_generation toggle binds no tool on this run"
            );
            return None;
        }
        match elitea_agent_runtime::toolkits::build_image_generation_toolset(authority, policy) {
            Ok(Some(toolset)) => Some(Arc::new(toolset)),
            Ok(None) => {
                tracing::warn!(
                    event = "agent_internal_tool_blocked",
                    internal_tool = IMAGE_GENERATION_TOOL_NAME,
                    "the deployment's tool policy blocks image generation"
                );
                None
            }
            Err(_) => {
                tracing::error!(
                    event = "agent_internal_tool_invalid",
                    internal_tool = IMAGE_GENERATION_TOOL_NAME,
                    "the image generation tool definition was refused"
                );
                None
            }
        }
    }

    /// The data tools for this run, when the toggle is on, the run has the
    /// host to read and write objects with, and the tool policy admits them.
    pub(crate) fn data_analysis_toolset(
        self,
        authority: Option<&elitea_agent_runtime::toolkits::DataAnalysisAuthority>,
        policy: &Arc<elitea_agent_runtime::toolkits::ToolAdmissionPolicy>,
    ) -> Option<Arc<dyn Toolset>> {
        if !self.data_analysis {
            return None;
        }
        let Some(authority) = authority else {
            log_skipped(DATA_ANALYSIS_TOOL_NAME);
            return None;
        };
        match elitea_agent_runtime::toolkits::build_data_analysis_toolset(authority, policy) {
            Ok(Some(toolset)) => Some(Arc::new(toolset)),
            Ok(None) => {
                tracing::warn!(
                    event = "agent_internal_tool_blocked",
                    internal_tool = DATA_ANALYSIS_TOOL_NAME,
                    "the deployment's tool policy blocks the data_analysis toolkit"
                );
                None
            }
            Err(_) => {
                tracing::error!(
                    event = "agent_internal_tool_invalid",
                    internal_tool = DATA_ANALYSIS_TOOL_NAME,
                    "the data analysis tool definitions were refused"
                );
                None
            }
        }
    }

    #[must_use]
    pub(crate) const fn lazy_tools_enabled(self) -> bool {
        self.lazy_tools
    }

    #[must_use]
    pub(crate) const fn attachments_enabled(self) -> bool {
        self.attachments
    }

    #[must_use]
    pub(crate) const fn subagents_enabled(self) -> bool {
        self.subagents
    }

    #[must_use]
    pub(crate) const fn is_empty(self) -> bool {
        !self.ask_user
            && !self.skills_builder
            && !self.project_context_builder
            && !self.elitea_builder
            && !self.data_analysis
            && !self.planner
            && !self.lazy_tools
            && !self.attachments
            && !self.subagents
            && self.skipped == 0
    }

    /// The text appended to the agent's own instructions, after the SDK's
    /// `\n\n---\n\n` separator: the planning guidance when the planner is on.
    /// `None` when no enabled tool contributes any.
    #[must_use]
    pub(crate) fn instruction_addendum(self) -> Option<&'static str> {
        self.planner
            .then_some(elitea_agent_runtime::planner::PLAN_ADDON)
    }

    /// The platform-catalogue names this runtime skipped, in
    /// `PLATFORM_INTERNAL_TOOLS`' own order — stable and deterministic, so
    /// the notice text `skipped_tools_notice_text` builds from it does not
    /// depend on `HashMap`/set iteration order or on the order the caller
    /// happened to list them in `meta.internal_tools`.
    pub(crate) fn skipped_platform_tools(self) -> impl Iterator<Item = &'static str> {
        PLATFORM_INTERNAL_TOOLS
            .iter()
            .copied()
            .enumerate()
            .filter(move |(index, _)| self.skipped & (1 << index) != 0)
            .map(|(_, name)| name)
    }

    /// One line per skipped tool, in the exact shape #866 asked for: `internal
    /// tool 'NAME' is not available on this worker`. `None` when nothing was
    /// skipped, so a caller can `if let Some(text) = …` rather than always
    /// checking emptiness itself.
    ///
    /// This is the text `session.rs` seeds into the conversation
    /// (`skipped_tools_notice_event`) — the run-visible half of #866's fix.
    /// Before it, `agent_internal_tool_skipped` above was the ONLY trace: an
    /// operator reading logs could see the gap, but the user who turned the
    /// toggle on, and the model answering for them, could not.
    #[must_use]
    pub(crate) fn skipped_tools_notice_text(self) -> Option<String> {
        let mut lines = self
            .skipped_platform_tools()
            .map(|name| format!("internal tool '{name}' is not available on this worker"));
        let first = lines.next()?;
        Some(lines.fold(first, |mut text, line| {
            text.push('\n');
            text.push_str(&line);
            text
        }))
    }

    /// The toolsets this catalog binds, given the live platform authority.
    ///
    /// `builders` is an `Option` and not a required argument because the two
    /// builder tools are the only members of this catalog that need to reach
    /// main at EXECUTION time — `ask_user` is parked and resumed by the
    /// runtime itself, and every other recognized name is skipped. A caller
    /// that has no authority to lend (every unit test of the `ask_user` half,
    /// and any future assembly path that binds internal tools before
    /// redemption) passes `None` and gets exactly what it got before #940.
    ///
    /// A builder toggle with no authority is DROPPED, not bound-and-failing:
    /// a tool the model can call that answers "this deployment cannot write"
    /// on every call spends the turn discovering a fact the assembly already
    /// knew.
    pub(crate) fn toolsets(self, builders: Option<&BuilderToolAuthority>) -> Vec<Arc<dyn Toolset>> {
        let mut toolsets: Vec<Arc<dyn Toolset>> = Vec::new();
        if builders.is_none() && self.image_generation {
            // Pipelines and nested agents: bound by the ordinary assembly only.
            log_skipped(IMAGE_GENERATION_TOOL_NAME);
        }
        if builders.is_none() && self.code_sandbox {
            // Pipelines and nested agents: bound by the ordinary assembly only.
            log_skipped(CODE_SANDBOX_TOOL_NAME);
        }
        if builders.is_none() && self.data_analysis {
            // Pipelines and nested agents: the data tools are bound by the
            // ordinary assembly only.
            log_skipped(DATA_ANALYSIS_TOOL_NAME);
        }
        if self.ask_user {
            toolsets.push(Arc::new(BasicToolset::new(
                ASK_USER_TOOLSET_NAME,
                vec![Arc::new(AskUserTool) as Arc<dyn Tool>],
            )));
        }
        let Some(builders) = builders else {
            return toolsets;
        };
        // The planner keeps its plan in session state and its tools must run
        // in call order; only the ordinary agent path owns such a session, so
        // it is bound where the builders are and nowhere else (a nested child
        // or a pipeline node gets no plan tools).
        if self.planner {
            toolsets.push(elitea_agent_runtime::planner::toolset());
        }
        if self.skills_builder_enabled() || self.elitea_builder_enabled() {
            toolsets.push(Arc::new(BasicToolset::new(
                SKILLS_BUILDER_TOOLSET_NAME,
                vec![Arc::new(SkillsBuilderTool {
                    authority: builders.clone(),
                }) as Arc<dyn Tool>],
            )));
        }
        if self.project_context_builder_enabled() || self.elitea_builder_enabled() {
            toolsets.push(Arc::new(BasicToolset::new(
                PROJECT_CONTEXT_BUILDER_TOOLSET_NAME,
                vec![Arc::new(ProjectContextBuilderTool {
                    authority: builders.clone(),
                }) as Arc<dyn Tool>],
            )));
        }
        toolsets
    }
}

/// The platform writer the two builder tools write through, shared for the
/// duration of one run — the same one the `artifact` family holds
/// (`ArtifactToolAuthority`).
///
/// In the cloud worker it is a `ClaimPlatformWriter`: the live claim's
/// `ClaimBoundRuntimeContextAuthority`, deliberately neither cloneable nor
/// formattable (`protocol::control`), shared behind an `Arc` rather than
/// duplicated. What sharing it changes is LIFETIME — the authority outlives
/// assembly and lives as long as the run does — and that is load-bearing: a
/// tool the model calls mid-run has no other way to hold the claim it must
/// write under, and minting a second one would be a second authorization this
/// worker is not permitted to perform. Going through the trait gives the
/// builder writes the one error mapping the artifact family already uses.
#[derive(Clone)]
pub(crate) struct BuilderToolAuthority {
    writer: Arc<dyn PlatformWriter>,
}

impl BuilderToolAuthority {
    #[must_use]
    pub(crate) fn new(writer: Arc<dyn PlatformWriter>) -> Self {
        Self { writer }
    }
}

/// Turns one transport failure into the sentence the MODEL reads.
///
/// Every builder failure comes back as a tool RESULT, never an `AdkError` that
/// aborts the turn, and the three buckets are chosen so the model's next move
/// differs: a rejected document says write less, an unavailable dependency says
/// the platform could not be reached right now, and a refused claim says stop
/// asking. Returning an error instead would discard the conversation that
/// composed the document, which is the expensive half of this feature.
fn builder_failure_text(subject: &str, error: &HostError) -> String {
    let text = match error.code() {
        HostErrorCode::InvalidInput | HostErrorCode::ResourceExhausted => format!(
            "The {subject} was not saved: the content is empty or larger than this platform              accepts. Shorten it and try once more."
        ),
        HostErrorCode::AuthorizationFailed | HostErrorCode::NotFound => format!(
            "The {subject} was not saved: this conversation is not authorized to write it.              Do not retry; tell the user."
        ),
        _ => format!(
            "The {subject} was not saved: the platform could not be reached.              Tell the user it was not saved."
        ),
    };
    InternalToolCatalog::scrub_internal_run_token(&text)
}

/// Reads one required string argument, rejecting anything that is not a
/// non-empty string. Returns `None` so the caller answers the model rather than
/// failing the turn, the same contract the write failures above follow.
fn builder_string_argument(arguments: &Value, key: &str) -> Option<String> {
    let value = arguments.as_object()?.get(key)?.as_str()?.trim();
    (!value.is_empty()).then(|| value.to_owned())
}

fn builder_optional_string(arguments: &Value, key: &str) -> String {
    arguments
        .as_object()
        .and_then(|object| object.get(key))
        .and_then(Value::as_str)
        .unwrap_or_default()
        .trim()
        .to_owned()
}

struct SkillsBuilderTool {
    authority: BuilderToolAuthority,
}

#[async_trait]
impl Tool for SkillsBuilderTool {
    fn name(&self) -> &str {
        CREATE_SKILL_TOOL_NAME
    }

    fn description(&self) -> &'static str {
        "Create a new Skill in this project, or update the existing Skill with the same name,          from what the user asked for. Provide the skill's name, a one-line description, and the          full instructions the skill should follow. Do not guess any of the three: if the user          has not said, ask them first."
    }

    fn is_read_only(&self) -> bool {
        false
    }

    fn is_concurrency_safe(&self) -> bool {
        false
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "properties": {
                "name": {"type": "string", "minLength": 1, "maxLength": 128},
                "description": {"type": "string", "maxLength": 4096},
                "instructions": {"type": "string", "minLength": 1, "maxLength": 49152}
            },
            "required": ["name", "instructions"],
            "additionalProperties": false
        }))
    }

    fn response_schema(&self) -> Option<Value> {
        Some(json!({"type": "string"}))
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let Some(name) = builder_string_argument(&arguments, "name") else {
            return Ok(Value::String(
                "The skill was not saved: a non-empty name is required.".to_owned(),
            ));
        };
        let Some(instructions) = builder_string_argument(&arguments, "instructions") else {
            return Ok(Value::String(
                "The skill was not saved: non-empty instructions are required.".to_owned(),
            ));
        };
        let request = SkillWriteRequest {
            name,
            description: builder_optional_string(&arguments, "description"),
            instructions,
        };
        match self.authority.writer.write_skill(&request).await {
            Ok(outcome) => Ok(Value::String(skill_saved_text(&outcome, &request))),
            Err(error) => {
                tracing::warn!(
                    event = "agent_internal_tool_failed",
                    internal_tool = SKILLS_BUILDER_TOOL_NAME,
                    reason_code = error.reason_code(),
                    "the skills builder could not write the skill"
                );
                Ok(Value::String(builder_failure_text("skill", &error)))
            }
        }
    }
}

/// How many characters of a saved free-text field (the description, the
/// instructions) the builder's answer echoes. The instructions can be
/// 48 KiB; the head is enough to show what was saved, and the answer stays
/// short enough for the run check's view of a tool output.
const SKILL_FIELD_ECHO_CHARS: usize = 300;

/// One saved field for the builder's answer: JSON-quoted (plain escapes a
/// model reads as the original text), cut to `SKILL_FIELD_ECHO_CHARS` with the
/// total length named when it is longer.
fn echo_skill_field(text: &str) -> String {
    if text.is_empty() {
        return "(none)".to_owned();
    }
    let total = text.chars().count();
    if total <= SKILL_FIELD_ECHO_CHARS {
        return Value::String(text.to_owned()).to_string();
    }
    let head: String = text.chars().take(SKILL_FIELD_ECHO_CHARS).collect();
    format!(
        "{} (first {SKILL_FIELD_ECHO_CHARS} of {total} characters)",
        Value::String(head)
    )
}

/// The builder's answer after a save: the skill's name and link, then the
/// fields as saved, so the transcript itself shows what the skill holds
/// (the run check reads the transcript, #3696). The link is the skill
/// editor's route, `/app/skills/<tab>/<id>` (#3695).
fn skill_saved_text(
    outcome: &elitea_agent_runtime::platform::SkillWriteOutcome,
    request: &SkillWriteRequest,
) -> String {
    let verb = if outcome.created {
        "Created"
    } else {
        "Updated"
    };
    format!(
        "{verb} Skill: [{}](/app/skills/all/{}). Saved description: {}. \
         Saved instructions: {}. Tell the user by that name and link.",
        outcome.name,
        outcome.skill_id,
        echo_skill_field(&request.description),
        echo_skill_field(&request.instructions)
    )
}

struct ProjectContextBuilderTool {
    authority: BuilderToolAuthority,
}

#[async_trait]
impl Tool for ProjectContextBuilderTool {
    fn name(&self) -> &str {
        WRITE_PROJECT_CONTEXT_TOOL_NAME
    }

    fn description(&self) -> &'static str {
        "Write this project's Project Context — the shared background every conversation in the          project is given. A project has exactly ONE context, so this REPLACES it: to extend the          existing context, include the parts that should stay, and do not guess what they are.          Omit `enabled` to leave the project's current on/off setting alone."
    }

    fn is_read_only(&self) -> bool {
        false
    }

    fn is_concurrency_safe(&self) -> bool {
        false
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "properties": {
                "content": {"type": "string", "minLength": 1, "maxLength": 49152},
                "enabled": {"type": "boolean"}
            },
            "required": ["content"],
            "additionalProperties": false
        }))
    }

    fn response_schema(&self) -> Option<Value> {
        Some(json!({"type": "string"}))
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let Some(content) = builder_string_argument(&arguments, "content") else {
            return Ok(Value::String(
                "The project context was not saved: non-empty content is required.".to_owned(),
            ));
        };
        let enabled = arguments
            .as_object()
            .and_then(|object| object.get("enabled"))
            .and_then(Value::as_bool);
        let request = ProjectContextWriteRequest { content, enabled };
        match self.authority.writer.write_project_context(&request).await {
            Ok(outcome) => {
                let verb = if outcome.created {
                    "Created"
                } else {
                    "Updated"
                };
                let state = if outcome.enabled {
                    "in effect for this project"
                } else {
                    "saved but currently switched off"
                };
                Ok(Value::String(format!(
                    "{verb} Project Context: [this project's context](/app/settings/project-context)                      — {state}. Tell the user by that name and link."
                )))
            }
            Err(error) => {
                tracing::warn!(
                    event = "agent_internal_tool_failed",
                    internal_tool = PROJECT_CONTEXT_BUILDER_TOOL_NAME,
                    reason_code = error.reason_code(),
                    "the project context builder could not write the context"
                );
                Ok(Value::String(builder_failure_text(
                    "project context",
                    &error,
                )))
            }
        }
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum InternalToolError {
    InvalidInput,
    UnsupportedCapability,
    ResourceExhausted,
}

#[derive(Clone, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct AskUserRequest {
    questions: Vec<AskUserQuestion>,
}

#[derive(Clone, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct AskUserQuestion {
    id: String,
    question: String,
    header: String,
    options: Vec<AskUserOption>,
    #[serde(rename = "multiSelect")]
    multi_select: bool,
    allow_other: bool,
    /// Whether the user may move past this question without answering it
    /// (#940 A8, ELITEA-2792).
    ///
    /// It defaults to FALSE, which is the same behaviour every question had
    /// before this field existed: the card's control stays disabled until the
    /// question is answered. Only a model that explicitly marks a question
    /// optional gets the relaxed rule, so a clarification built by an older
    /// prompt cannot accidentally become skippable.
    #[serde(default)]
    optional: bool,
}

#[derive(Clone, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
struct AskUserOption {
    label: String,
    description: String,
}

impl AskUserRequest {
    pub(crate) fn from_arguments(arguments: &Value) -> Result<Self, InternalToolError> {
        let object = arguments
            .as_object()
            .ok_or(InternalToolError::InvalidInput)?;
        if object.keys().any(|key| key != "questions") {
            return Err(InternalToolError::InvalidInput);
        }
        let raw_questions = object
            .get("questions")
            .and_then(Value::as_array)
            .ok_or(InternalToolError::InvalidInput)?;
        if raw_questions.is_empty() || raw_questions.len() > MAX_QUESTIONS {
            return Err(InternalToolError::ResourceExhausted);
        }
        let mut questions = Vec::with_capacity(raw_questions.len());
        for (index, raw) in raw_questions.iter().enumerate() {
            questions.push(AskUserQuestion::normalize(raw, index)?);
        }
        let request = Self { questions };
        if serde_json::to_vec(&request)
            .map_err(|_| InternalToolError::InvalidInput)?
            .len()
            > MAX_ENCODED_REQUEST_BYTES
        {
            return Err(InternalToolError::ResourceExhausted);
        }
        Ok(request)
    }

    pub(crate) fn message(&self) -> &str {
        self.questions
            .first()
            .map_or("Please answer to continue.", |question| {
                question.question.as_str()
            })
    }

    pub(crate) fn questions_value(&self) -> Value {
        serde_json::to_value(&self.questions).unwrap_or_else(|_| Value::Array(Vec::new()))
    }

    pub(crate) fn arguments_value(&self) -> Value {
        json!({"questions": self.questions_value()})
    }

    pub(crate) fn matches_arguments(&self, arguments: &Value) -> bool {
        Self::from_arguments(arguments).is_ok_and(|candidate| candidate == *self)
    }

    pub(crate) fn format_answer(&self, encoded: &str) -> Result<Value, InternalToolError> {
        if encoded.is_empty() || encoded.len() > MAX_ANSWER_BYTES || encoded.contains('\0') {
            return Err(InternalToolError::InvalidInput);
        }
        let decoded = serde_json::from_str::<Value>(encoded)
            .unwrap_or_else(|_| Value::String(encoded.to_owned()));
        let output = match decoded {
            Value::String(text) => {
                let text = text.trim();
                if text.is_empty() {
                    "User did not provide an answer.".to_owned()
                } else {
                    format!("User answered: {text}")
                }
            }
            Value::Object(answers) => self.format_answer_map(&answers)?,
            _ => return Err(InternalToolError::InvalidInput),
        };
        Ok(Value::String(output))
    }

    fn format_answer_map(&self, answers: &Map<String, Value>) -> Result<String, InternalToolError> {
        if answers.len() > MAX_QUESTIONS
            || answers
                .keys()
                .any(|key| !self.questions.iter().any(|question| question.id == *key))
        {
            return Err(InternalToolError::InvalidInput);
        }
        let mut lines = Vec::new();
        for question in &self.questions {
            let Some(value) = answers.get(&question.id) else {
                continue;
            };
            let rendered = match value {
                Value::String(value) => value.trim().to_owned(),
                Value::Array(values) if question.multi_select && values.len() <= MAX_OPTIONS => {
                    let values = values
                        .iter()
                        .map(Value::as_str)
                        .collect::<Option<Vec<_>>>()
                        .ok_or(InternalToolError::InvalidInput)?;
                    values
                        .into_iter()
                        .map(str::trim)
                        .filter(|value| !value.is_empty())
                        .collect::<Vec<_>>()
                        .join(", ")
                }
                _ => return Err(InternalToolError::InvalidInput),
            };
            if !rendered.is_empty() {
                let label = if question.question.is_empty() {
                    if question.header.is_empty() {
                        &question.id
                    } else {
                        &question.header
                    }
                } else {
                    &question.question
                };
                lines.push(format!("- {label}: {rendered}"));
            }
        }
        if lines.is_empty() {
            Ok("User did not provide an answer.".to_owned())
        } else {
            Ok(format!("User answered:\n{}", lines.join("\n")))
        }
    }
}

impl AskUserQuestion {
    fn normalize(raw: &Value, index: usize) -> Result<Self, InternalToolError> {
        let object = raw.as_object().ok_or(InternalToolError::InvalidInput)?;
        if object.keys().any(|key| {
            !matches!(
                key.as_str(),
                "id" | "question"
                    | "header"
                    | "options"
                    | "multi_select"
                    | "multiSelect"
                    | "allow_other"
                    | "optional"
            )
        }) {
            return Err(InternalToolError::InvalidInput);
        }
        let id = object
            .get("id")
            .and_then(Value::as_str)
            .map_or_else(|| format!("q{}", index + 1), ToOwned::to_owned);
        let question = optional_text(object.get("question"), MAX_QUESTION_BYTES)?;
        let header = optional_text(object.get("header"), MAX_HEADER_BYTES)?;
        if question.is_empty() && header.is_empty() {
            return Err(InternalToolError::InvalidInput);
        }
        if id.is_empty() || id.len() > MAX_QUESTION_ID_BYTES || id.chars().any(char::is_control) {
            return Err(InternalToolError::InvalidInput);
        }
        let raw_options = match object.get("options") {
            None | Some(Value::Null) => &[][..],
            Some(Value::Array(values)) if values.len() <= MAX_OPTIONS => values.as_slice(),
            Some(Value::Array(_)) => return Err(InternalToolError::ResourceExhausted),
            Some(_) => return Err(InternalToolError::InvalidInput),
        };
        let options = raw_options
            .iter()
            .map(AskUserOption::normalize)
            .collect::<Result<Vec<_>, _>>()?;
        let multi_select = bool_field(object, "multi_select")?
            .or(bool_field(object, "multiSelect")?)
            .unwrap_or(false);
        let allow_other = bool_field(object, "allow_other")?.unwrap_or(true);
        let optional = bool_field(object, "optional")?.unwrap_or(false);
        Ok(Self {
            id,
            question,
            header,
            options,
            multi_select,
            allow_other,
            optional,
        })
    }
}

impl AskUserOption {
    fn normalize(raw: &Value) -> Result<Self, InternalToolError> {
        match raw {
            Value::String(label) => Ok(Self {
                label: required_text(label, MAX_OPTION_LABEL_BYTES)?,
                description: String::new(),
            }),
            Value::Object(object)
                if object
                    .keys()
                    .all(|key| matches!(key.as_str(), "label" | "description")) =>
            {
                let label = object
                    .get("label")
                    .and_then(Value::as_str)
                    .ok_or(InternalToolError::InvalidInput)?;
                Ok(Self {
                    label: required_text(label, MAX_OPTION_LABEL_BYTES)?,
                    description: optional_text(
                        object.get("description"),
                        MAX_OPTION_DESCRIPTION_BYTES,
                    )?,
                })
            }
            _ => Err(InternalToolError::InvalidInput),
        }
    }
}

fn optional_text(value: Option<&Value>, maximum: usize) -> Result<String, InternalToolError> {
    match value {
        None | Some(Value::Null) => Ok(String::new()),
        Some(Value::String(value)) => bounded_text(value, maximum).map(ToOwned::to_owned),
        Some(_) => Err(InternalToolError::InvalidInput),
    }
}

fn required_text(value: &str, maximum: usize) -> Result<String, InternalToolError> {
    if value.trim().is_empty() {
        return Err(InternalToolError::InvalidInput);
    }
    bounded_text(value, maximum).map(ToOwned::to_owned)
}

fn bounded_text(value: &str, maximum: usize) -> Result<&str, InternalToolError> {
    if value.len() > maximum {
        return Err(InternalToolError::ResourceExhausted);
    }
    if value.contains('\0')
        || value
            .chars()
            .any(|character| character.is_control() && !matches!(character, '\n' | '\r' | '\t'))
    {
        return Err(InternalToolError::InvalidInput);
    }
    Ok(value)
}

fn bool_field(object: &Map<String, Value>, key: &str) -> Result<Option<bool>, InternalToolError> {
    match object.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::Bool(value)) => Ok(Some(*value)),
        Some(_) => Err(InternalToolError::InvalidInput),
    }
}

pub(crate) fn encode_ask_user_request(request: &AskUserRequest) -> Option<String> {
    let encoded = serde_json::to_string(request).ok()?;
    (encoded.len() <= MAX_ENCODED_REQUEST_BYTES).then_some(encoded)
}

pub(crate) fn decode_ask_user_request(value: &str) -> Option<AskUserRequest> {
    if value.is_empty() || value.len() > MAX_ENCODED_REQUEST_BYTES {
        return None;
    }
    let request = serde_json::from_str::<AskUserRequest>(value).ok()?;
    AskUserRequest::from_arguments(&request.arguments_value()).ok()
}

struct AskUserTool;

#[async_trait]
impl Tool for AskUserTool {
    fn name(&self) -> &str {
        ASK_USER_TOOL_NAME
    }

    fn description(&self) -> &str {
        ASK_USER_DESCRIPTION
    }

    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        false
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "properties": {
                "questions": {
                    "type": "array",
                    "minItems": 1,
                    "maxItems": MAX_QUESTIONS,
                    "items": {
                        "type": "object",
                        "properties": {
                            "question": {"type": "string", "minLength": 1, "maxLength": MAX_QUESTION_BYTES},
                            "header": {"type": "string", "maxLength": MAX_HEADER_BYTES},
                            "options": {
                                "type": "array",
                                "maxItems": MAX_OPTIONS,
                                "items": {
                                    "type": "object",
                                    "properties": {
                                        "label": {"type": "string", "minLength": 1, "maxLength": MAX_OPTION_LABEL_BYTES},
                                        "description": {"type": "string", "maxLength": MAX_OPTION_DESCRIPTION_BYTES}
                                    },
                                    "required": ["label"],
                                    "additionalProperties": false
                                }
                            },
                            "multi_select": {"type": "boolean"},
                            "allow_other": {"type": "boolean"},
                            "optional": {"type": "boolean"}
                        },
                        "required": ["question"],
                        "additionalProperties": false
                    }
                }
            },
            "required": ["questions"],
            "additionalProperties": false
        }))
    }

    fn response_schema(&self) -> Option<Value> {
        Some(json!({"type": "string"}))
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        // A call whose arguments decode never reaches here: it pauses for the
        // person (`AskUserGate`). Only a malformed call runs, and it is told what
        // was expected so the model can send the call again (#3944).
        if let Err(error) = AskUserRequest::from_arguments(&arguments) {
            return Err(AdkError::tool(ask_user_arguments_refusal(error)));
        }
        Err(AdkError::agent(
            "ask_user must be resumed through its durable clarification decision",
        ))
    }
}

/// What the model is told when its `ask_user` arguments do not decode. It names
/// the expected shape and the bound that was crossed, and echoes nothing the
/// model sent.
fn ask_user_arguments_refusal(error: InternalToolError) -> String {
    let problem = match error {
        InternalToolError::ResourceExhausted => format!(
            "the call has no questions, more than {MAX_QUESTIONS} questions, or is too large"
        ),
        InternalToolError::InvalidInput | InternalToolError::UnsupportedCapability => {
            "the arguments have the wrong shape, an unknown key or a value of the wrong type"
                .to_owned()
        }
    };
    format!(
        "ask_user was not shown to the user because {problem}. Send exactly one object with the \
         key \"questions\": an array of 1 to {MAX_QUESTIONS} questions. Each question has \"question\" \
         (text, required) and may have \"header\" (text), \"options\" (up to {MAX_OPTIONS} objects \
         with \"label\" and \"description\"), \"multi_select\" (boolean), \"allow_other\" (boolean) \
         and \"optional\" (boolean). No other keys are accepted. Correct the call and ask again, or \
         continue without asking."
    )
}

/// Pauses an `ask_user` call for the person only when its arguments decode, so
/// a malformed call runs the tool instead and the model gets a tool error it
/// can retry (#3944). Every other call is left to the gate it wraps. The turn's
/// own iteration limit bounds the retries.
struct AskUserGate {
    next: Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>>,
}

#[async_trait]
impl adk_rust::agent::ToolCallConfirmation for AskUserGate {
    async fn requires_confirmation(&self, tool_name: &str, args: &Value) -> bool {
        // A call that decodes pauses for the person. A malformed one is not shown,
        // but the wrapped gate (an untrusted read, ADR-0043) still gets its say.
        if tool_name == ASK_USER_TOOL_NAME && AskUserRequest::from_arguments(args).is_ok() {
            return true;
        }
        match &self.next {
            Some(next) => next.requires_confirmation(tool_name, args).await,
            None => false,
        }
    }
}

/// `next` with the `ask_user` argument gate in front of it, when `enabled` (the
/// run serves `ask_user`, or a sub-agent is interactive); `next` itself otherwise. The one place the three agent paths
/// (root, sub-agent, saved agent) decide whether an `ask_user` call pauses.
pub(crate) fn ask_user_gate(
    enabled: bool,
    next: Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>>,
) -> Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>> {
    if enabled {
        Some(Arc::new(AskUserGate { next }))
    } else {
        next
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    use adk_rust::tool::SimpleToolContext;

    use crate::transport::platform_writer::host_error;
    use crate::transport::runtime_context::RuntimeContextError;

    #[test]
    fn normalizes_and_formats_structured_answer_in_question_order() {
        let request = AskUserRequest::from_arguments(&json!({
            "questions": [
                {"question": "Target?", "header": "Target", "options": [{"label": "A"}]},
                {"id": "mode", "question": "Mode?", "multi_select": true, "options": ["Fast", "Safe"]}
            ]
        }))
        .expect("request");
        assert_eq!(
            request
                .format_answer(r#"{"mode":["Safe","Fast"],"q1":"A"}"#)
                .expect("answer"),
            Value::String("User answered:\n- Target?: A\n- Mode?: Safe, Fast".to_owned())
        );
    }

    /// A repeated toggle must not become a second, identically named tool.
    ///
    /// `internal_tools` is a plain list, and the same name can arrive twice —
    /// the version carries it and the payload repeats it, and the two are
    /// folded together (`InternalToolCatalog::merge`). Setting a flag is
    /// idempotent by construction, but nothing pinned that the SERVED result
    /// is still one tool, and a model handed `ask_user` twice can call it
    /// twice under two function-call IDs for one clarification.
    #[tokio::test(flavor = "current_thread")]
    async fn a_duplicated_ask_user_toggle_still_serves_exactly_one_tool() {
        let duplicated = InternalToolCatalog::from_names(&[
            ASK_USER_TOOL_NAME.to_owned(),
            ASK_USER_TOOL_NAME.to_owned(),
        ])
        .expect("a repeated internal-tool name is not an error");
        let once = InternalToolCatalog::from_names(&[ASK_USER_TOOL_NAME.to_owned()])
            .expect("single internal-tool name");
        assert!(duplicated.ask_user_enabled());
        assert_eq!(duplicated, once);
        assert_eq!(duplicated.merge(once), once);

        for catalog in [duplicated, duplicated.merge(once)] {
            let toolsets = catalog.toolsets(None);
            assert_eq!(toolsets.len(), 1);
            let tools = toolsets[0]
                .tools(Arc::new(SimpleToolContext::new("internal-tools-test")))
                .await
                .expect("internal toolset tools");
            assert_eq!(
                tools.iter().map(|tool| tool.name()).collect::<Vec<_>>(),
                [ASK_USER_TOOL_NAME]
            );
        }
    }

    #[test]
    fn platform_internal_tools_are_skipped_or_served_and_never_refused() {
        // Every name the agent form can author, at once — the catalogue must
        // come back without a refusal, because a toggle a user can reach must
        // not stop the agent answering. `ask_user` is a toolset on its own;
        // `planner` is bound only where builders are (the ordinary agent
        // path), so with no authority to lend there is still exactly one.
        let all_platform = [
            "ask_user",
            "attachments",
            "data_analysis",
            "image_generation",
            "internal_mcp",
            "lazy_tools_mode",
            "planner",
            "pyodide",
            "subagents",
            "swarm",
        ]
        .map(ToOwned::to_owned);
        let catalog = InternalToolCatalog::from_names(&all_platform).expect("catalog");
        assert!(catalog.ask_user_enabled());
        assert_eq!(catalog.toolsets(None).len(), 1);
        // The three served toggles are NOT reported as skipped; the rest are.
        assert_eq!(
            catalog.skipped_platform_tools().collect::<Vec<_>>(),
            [
                "data_analysis",
                "image_generation",
                "internal_mcp",
                "pyodide",
                "swarm"
            ]
        );
        assert!(catalog.lazy_tools_enabled());
        assert!(catalog.attachments_enabled());
        assert!(catalog.data_analysis_enabled());
        assert!(catalog.subagents_enabled());

        // Outside the platform catalogue is still a refusal: it names nothing
        // the product can do, so skipping it would hide malformed config.
        assert_eq!(
            InternalToolCatalog::from_names(&["not_a_platform_tool".to_owned()]),
            Err(InternalToolError::UnsupportedCapability)
        );
        assert_eq!(
            InternalToolCatalog::from_values(Some(&json!([42]))),
            Err(InternalToolError::InvalidInput)
        );
    }

    #[test]
    fn the_subagents_toggle_is_the_runtimes_name() {
        assert_eq!(
            SUBAGENTS_TOOL_NAME,
            elitea_agent_runtime::subagents::INTERNAL_TOOL_NAME
        );
    }

    /// The planner, Smart Tools Selection, Attachments and Sub-agents toggles are served:
    /// no skip warning, no notice line, and each is its own independent flag.
    #[test]
    fn planner_lazy_tools_and_attachments_are_served_not_skipped() {
        for (name, planner, lazy, attachments, subagents) in [
            ("planner", true, false, false, false),
            ("lazy_tools_mode", false, true, false, false),
            ("attachments", false, false, true, false),
            ("subagents", false, false, false, true),
        ] {
            let catalog = InternalToolCatalog::from_names(&[name.to_owned()]).expect("catalog");
            assert_eq!(catalog.skipped_platform_tools().count(), 0, "{name}");
            assert_eq!(catalog.skipped_tools_notice_text(), None, "{name}");
            assert_eq!(catalog.instruction_addendum().is_some(), planner, "{name}");
            assert_eq!(catalog.lazy_tools_enabled(), lazy, "{name}");
            assert_eq!(catalog.attachments_enabled(), attachments, "{name}");
            assert_eq!(catalog.subagents_enabled(), subagents, "{name}");
            assert!(!catalog.is_empty(), "{name} is not an empty catalog");
            // A merge keeps the flag from either side.
            assert_eq!(
                InternalToolCatalog::empty().merge(catalog),
                catalog,
                "{name}"
            );
            assert_eq!(
                catalog.merge(InternalToolCatalog::empty()),
                catalog,
                "{name}"
            );
        }
    }

    /// The planner is bound where builders are (the ordinary agent path) and
    /// only when its toggle is on: five tools in one toolset.
    #[tokio::test(flavor = "current_thread")]
    async fn the_planner_toolset_is_bound_only_with_its_toggle_and_an_authority() {
        let authority = BuilderToolAuthority::new(FakeWriter::new(None));
        let on = InternalToolCatalog::from_names(&["planner".to_owned()]).expect("catalog");
        let off =
            InternalToolCatalog::from_names(&["lazy_tools_mode".to_owned()]).expect("catalog");

        let toolsets = on.toolsets(Some(&authority));
        assert_eq!(toolsets.len(), 1);
        assert_eq!(toolsets[0].name(), "planner");
        let tools = toolsets[0]
            .tools(Arc::new(SimpleToolContext::new("internal-tools-test")))
            .await
            .expect("planner tools");
        assert_eq!(
            tools.iter().map(|tool| tool.name()).collect::<Vec<_>>(),
            [
                "update_plan",
                "start_step",
                "complete_step",
                "get_plan_status",
                "delete_plan"
            ]
        );
        assert!(
            on.toolsets(None).is_empty(),
            "no authority, no session: nothing bound"
        );
        assert!(
            off.toolsets(Some(&authority)).is_empty(),
            "other toggles bind no planner"
        );
        assert!(
            InternalToolCatalog::empty()
                .toolsets(Some(&authority))
                .is_empty()
        );
    }

    // #866: a skipped platform tool is no longer traceable ONLY through the
    // server log — the catalog now records it, in the exact shape session.rs
    // seeds into the conversation as a visible notice.
    #[test]
    fn a_skipped_platform_tool_is_recorded_with_the_exact_866_notice_text() {
        let catalog =
            InternalToolCatalog::from_names(&["data_analysis".to_owned()]).expect("catalog");
        assert_eq!(
            catalog.skipped_platform_tools().collect::<Vec<_>>(),
            ["data_analysis"]
        );
        assert_eq!(
            catalog.skipped_tools_notice_text().as_deref(),
            Some("internal tool 'data_analysis' is not available on this worker")
        );
        // ask_user is real and served, and this request never named it.
        assert!(!catalog.ask_user_enabled());
    }

    #[test]
    fn no_skipped_tools_means_no_notice() {
        let catalog =
            InternalToolCatalog::from_names(&[ASK_USER_TOOL_NAME.to_owned()]).expect("catalog");
        assert_eq!(catalog.skipped_platform_tools().count(), 0);
        assert_eq!(catalog.skipped_tools_notice_text(), None);
        assert!(
            !catalog.is_empty(),
            "ask_user alone is not an empty catalog"
        );

        assert!(
            InternalToolCatalog::empty()
                .skipped_tools_notice_text()
                .is_none()
        );
        assert!(InternalToolCatalog::empty().is_empty());
    }

    /// The notice text is deterministic and in `PLATFORM_INTERNAL_TOOLS`'
    /// OWN order — not the order the caller listed the names in — so it
    /// cannot flap between otherwise-identical requests.
    #[test]
    fn multiple_skipped_tools_are_reported_one_per_line_in_a_stable_order() {
        let listed_swarm_first = InternalToolCatalog::from_names(&[
            "swarm".to_owned(),
            "pyodide".to_owned(),
            "data_analysis".to_owned(),
        ])
        .expect("catalog");
        let listed_data_analysis_first = InternalToolCatalog::from_names(&[
            "data_analysis".to_owned(),
            "pyodide".to_owned(),
            "swarm".to_owned(),
        ])
        .expect("catalog");

        let expected = "internal tool 'data_analysis' is not available on this worker\n\
             internal tool 'pyodide' is not available on this worker\n\
             internal tool 'swarm' is not available on this worker";
        assert_eq!(
            listed_swarm_first.skipped_tools_notice_text().as_deref(),
            Some(expected)
        );
        assert_eq!(
            listed_swarm_first.skipped_tools_notice_text(),
            listed_data_analysis_first.skipped_tools_notice_text(),
            "the same SET of skipped tools must produce the same notice regardless of input order"
        );
    }

    /// `merge` is how a nested application's own internal-tool set combines
    /// with its parent's (`session.rs`); the skipped set must union the same
    /// way `ask_user_enabled` already does, not overwrite or drop one side.
    #[test]
    fn merge_unions_the_skipped_set_from_both_sides() {
        let mine = InternalToolCatalog::from_names(&["pyodide".to_owned()]).expect("catalog");
        let theirs = InternalToolCatalog::from_names(&["swarm".to_owned()]).expect("catalog");

        let mut merged = mine
            .merge(theirs)
            .skipped_platform_tools()
            .collect::<Vec<_>>();
        merged.sort_unstable();
        assert_eq!(merged, ["pyodide", "swarm"]);

        // Merging with an empty catalog is a no-op, same as ask_user_enabled.
        assert_eq!(
            mine.merge(InternalToolCatalog::empty())
                .skipped_platform_tools()
                .collect::<Vec<_>>(),
            ["pyodide"]
        );
    }

    /// A repeated toggle (the same duplicate-list scenario
    /// `a_duplicated_ask_user_toggle_still_serves_exactly_one_tool` covers
    /// for `ask_user`) must not duplicate the notice line for a skipped name.
    #[test]
    fn a_duplicated_skipped_toggle_produces_one_notice_line_not_two() {
        let catalog =
            InternalToolCatalog::from_names(&["pyodide".to_owned(), "pyodide".to_owned()])
                .expect("catalog");
        assert_eq!(
            catalog.skipped_tools_notice_text().as_deref(),
            Some("internal tool 'pyodide' is not available on this worker")
        );
    }

    /// ELITEA-2783/2778: the two builder modules are INDEPENDENT toggles, and
    /// enabling one changes nothing about `ask_user` or about the other.
    #[test]
    fn the_two_builder_modules_toggle_independently() {
        let neither = InternalToolCatalog::from_names(&[]).expect("empty catalog");
        assert!(!neither.skills_builder_enabled());
        assert!(!neither.project_context_builder_enabled());

        let skills_only = InternalToolCatalog::from_names(&[SKILLS_BUILDER_TOOL_NAME.to_owned()])
            .expect("skills builder");
        assert!(skills_only.skills_builder_enabled());
        assert!(!skills_only.project_context_builder_enabled());
        assert!(!skills_only.ask_user_enabled());

        let context_only =
            InternalToolCatalog::from_names(&[PROJECT_CONTEXT_BUILDER_TOOL_NAME.to_owned()])
                .expect("project context builder");
        assert!(context_only.project_context_builder_enabled());
        assert!(!context_only.skills_builder_enabled());

        // Both, plus ask_user, is the ELITEA-2778 regression shape: nothing
        // that was already on gets turned off by the new names arriving.
        let all = InternalToolCatalog::from_names(&[
            ASK_USER_TOOL_NAME.to_owned(),
            SKILLS_BUILDER_TOOL_NAME.to_owned(),
            PROJECT_CONTEXT_BUILDER_TOOL_NAME.to_owned(),
        ])
        .expect("all three");
        assert!(all.ask_user_enabled());
        assert!(all.skills_builder_enabled());
        assert!(all.project_context_builder_enabled());
        // And neither of them is reported as a SKIPPED platform tool, which
        // would tell the user in-conversation that the tool they just used is
        // not available on this worker.
        assert_eq!(all.skipped_tools_notice_text(), None);

        let unified = InternalToolCatalog::from_names(&[ELITEA_BUILDER_TOOL_NAME.to_owned()])
            .expect("unified elitea_builder");
        assert!(unified.elitea_builder_enabled());
        assert!(unified.skills_builder_enabled());
        assert!(unified.project_context_builder_enabled());
        assert!(!unified.is_empty());
        assert_eq!(unified.skipped_tools_notice_text(), None);
        assert_eq!(
            InternalToolCatalog::scrub_internal_run_token(
                "failure calling eio1.abc123.sig456 tool"
            ),
            "failure calling **** tool"
        );
    }

    /// ELITEA-2779: a disabled module binds NO tool, so the model has nothing
    /// to call however explicit the user's request is. Asserted on the SERVED
    /// toolsets rather than on the flags, because a flag that is false while a
    /// tool is still bound is exactly the bug this case describes.
    #[tokio::test(flavor = "current_thread")]
    async fn a_disabled_builder_module_binds_no_tool() {
        let disabled = InternalToolCatalog::from_names(&[ASK_USER_TOOL_NAME.to_owned()])
            .expect("ask_user only");
        let names = served_tool_names(disabled).await;
        assert_eq!(names, [ASK_USER_TOOL_NAME]);
    }

    /// The same catalog with a builder enabled but NO authority to write under
    /// still binds no builder tool — a toggle the deployment cannot serve is
    /// dropped, not bound-and-failing (see `toolsets`' own doc comment).
    #[tokio::test(flavor = "current_thread")]
    async fn a_builder_module_without_authority_binds_no_tool() {
        let enabled = InternalToolCatalog::from_names(&[
            ASK_USER_TOOL_NAME.to_owned(),
            SKILLS_BUILDER_TOOL_NAME.to_owned(),
            PROJECT_CONTEXT_BUILDER_TOOL_NAME.to_owned(),
        ])
        .expect("catalog");
        assert_eq!(served_tool_names(enabled).await, [ASK_USER_TOOL_NAME]);
        // Two enabled builder modules and one bound toolset: the ask_user one.
        assert_eq!(enabled.toolsets(None).len(), 1);
    }

    async fn served_tool_names(catalog: InternalToolCatalog) -> Vec<String> {
        let mut names = Vec::new();
        for toolset in catalog.toolsets(None) {
            let tools = toolset
                .tools(Arc::new(SimpleToolContext::new("internal-tools-test")))
                .await
                .expect("internal toolset tools");
            names.extend(tools.iter().map(|tool| tool.name().to_owned()));
        }
        names
    }

    /// ELITEA-2792: `optional` is carried through normalization, defaults to
    /// false, and survives the encode/decode round trip the durable
    /// clarification decision stores the request through — a flag that is set
    /// on the way in and lost on the way out would leave the CARD (which reads
    /// the decoded request) enforcing the strict rule anyway.
    #[test]
    fn an_optional_question_keeps_its_flag_through_the_durable_round_trip() {
        let request = AskUserRequest::from_arguments(&json!({
            "questions": [
                {"id": "scope", "question": "Scope?", "options": ["Project"]},
                {"id": "notes", "question": "Anything else?", "optional": true}
            ]
        }))
        .expect("request");
        let questions = request.questions_value();
        let rows = questions.as_array().expect("questions array");
        assert_eq!(rows[0]["optional"], json!(false));
        assert_eq!(rows[1]["optional"], json!(true));

        let encoded = encode_ask_user_request(&request).expect("encoded");
        let decoded = decode_ask_user_request(&encoded).expect("decoded");
        assert!(
            decoded == request,
            "the decoded request must equal the encoded one"
        );
    }

    /// A refused document and a refused claim must not read the same to the
    /// model: one says write less, the other says stop. Both are RESULTS, never
    /// turn failures — the conversation that composed the document is the
    /// expensive thing (see `builder_failure_text`).
    #[test]
    fn builder_failures_tell_the_model_what_to_do_next() {
        let rejected = builder_failure_text(
            "skill",
            &host_error(&RuntimeContextError::Rejected(
                "the builder document cannot be stored as written",
            )),
        );
        assert!(rejected.contains("Shorten it"), "{rejected}");

        let refused = builder_failure_text(
            "project context",
            &host_error(&RuntimeContextError::AuthorizationFailed("refused")),
        );
        assert!(refused.contains("Do not retry"), "{refused}");

        let unavailable = builder_failure_text(
            "skill",
            &host_error(&RuntimeContextError::DependencyUnavailable("unreachable")),
        );
        assert!(
            unavailable.contains("could not be reached"),
            "{unavailable}"
        );
        // The three must be distinguishable from each other, not merely
        // non-empty: one shared sentence is how "retry" and "stop" became the
        // same instruction.
        assert_ne!(rejected, refused);
        assert_ne!(refused, unavailable);
    }

    const REJECTED_TEXT: &str = "The skill was not saved: the content is empty or larger than this platform              accepts. Shorten it and try once more.";
    const REFUSED_TEXT: &str = "The skill was not saved: this conversation is not authorized to write it.              Do not retry; tell the user.";
    const UNAVAILABLE_TEXT: &str = "The skill was not saved: the platform could not be reached.              Tell the user it was not saved.";

    /// A `PlatformWriter` that records the builder writes and answers with a
    /// fixed outcome or failure, so the tools are driven through the trait.
    struct FakeWriter {
        failure: Option<HostError>,
        skills: std::sync::Mutex<Vec<SkillWriteRequest>>,
        contexts: std::sync::Mutex<Vec<ProjectContextWriteRequest>>,
    }

    impl FakeWriter {
        fn new(failure: Option<HostError>) -> Arc<Self> {
            Arc::new(Self {
                failure,
                skills: std::sync::Mutex::default(),
                contexts: std::sync::Mutex::default(),
            })
        }
    }

    #[async_trait]
    impl PlatformWriter for FakeWriter {
        async fn list_artifacts(
            &self,
            _: &elitea_agent_runtime::platform::ArtifactListRequest,
        ) -> Result<elitea_agent_runtime::platform::ArtifactListOutcome, HostError> {
            unreachable!("builder tools never list artifacts")
        }
        async fn read_artifact(
            &self,
            _: &elitea_agent_runtime::platform::ArtifactReadRequest,
        ) -> Result<elitea_agent_runtime::platform::ArtifactReadOutcome, HostError> {
            unreachable!("builder tools never read artifacts")
        }
        async fn write_artifact(
            &self,
            _: &elitea_agent_runtime::platform::ArtifactWriteRequest,
        ) -> Result<elitea_agent_runtime::platform::ArtifactWriteOutcome, HostError> {
            unreachable!("builder tools never write artifacts")
        }
        async fn delete_artifact(
            &self,
            _: &elitea_agent_runtime::platform::ArtifactDeleteRequest,
        ) -> Result<elitea_agent_runtime::platform::ArtifactDeleteOutcome, HostError> {
            unreachable!("builder tools never delete artifacts")
        }
        async fn write_skill(
            &self,
            request: &SkillWriteRequest,
        ) -> Result<elitea_agent_runtime::platform::SkillWriteOutcome, HostError> {
            self.skills.lock().unwrap().push(request.clone());
            match self.failure {
                Some(error) => Err(error),
                None => Ok(elitea_agent_runtime::platform::SkillWriteOutcome {
                    skill_id: "41".to_owned(),
                    name: request.name.clone(),
                    created: true,
                }),
            }
        }
        async fn write_project_context(
            &self,
            request: &ProjectContextWriteRequest,
        ) -> Result<elitea_agent_runtime::platform::ProjectContextWriteOutcome, HostError> {
            self.contexts.lock().unwrap().push(request.clone());
            match self.failure {
                Some(error) => Err(error),
                None => Ok(elitea_agent_runtime::platform::ProjectContextWriteOutcome {
                    content_bytes: 5,
                    enabled: false,
                    created: false,
                }),
            }
        }
    }

    /// #3695: the link opens the skill editor (`/app/skills/<tab>/<id>`), not
    /// the Skills list. #3696: the answer echoes the saved fields, so the run
    /// check finds them in the transcript; long instructions only as a head.
    #[tokio::test]
    async fn skills_builder_answer_links_the_editor_and_echoes_the_saved_fields() {
        let writer = FakeWriter::new(None);
        let skill = SkillsBuilderTool {
            authority: BuilderToolAuthority::new(writer),
        };
        let long = "x".repeat(SKILL_FIELD_ECHO_CHARS + 50);
        let Value::String(text) = run_builder(
            &skill,
            json!({"name": "Changelog", "instructions": long.as_str()}),
        )
        .await
        else {
            panic!("the builder answers with text");
        };
        assert!(text.contains("[Changelog](/app/skills/all/41)"), "{text}");
        assert!(!text.contains("/app/skills/41)"), "{text}");
        assert!(text.contains("Saved description: (none)."), "{text}");
        let Value::String(described) = run_builder(
            &skill,
            json!({"name": "Notes", "instructions": "Line one.\nLine \u{e9}.", "description": long.as_str()}),
        )
        .await
        else {
            panic!("the builder answers with text");
        };
        assert!(
            described.contains(r#"Saved instructions: "Line one.\nLine é.". "#),
            "{described}"
        );
        assert!(
            !described.contains(&long),
            "the whole description is not echoed"
        );
        assert!(
            text.contains(&format!(
                "(first {SKILL_FIELD_ECHO_CHARS} of {} characters)",
                SKILL_FIELD_ECHO_CHARS + 50
            )),
            "{text}"
        );
        assert!(
            !text.contains(&long),
            "the whole instructions are not echoed"
        );
    }

    async fn run_builder(tool: &dyn Tool, arguments: Value) -> Value {
        let context: Arc<dyn ToolContext> = Arc::new(SimpleToolContext::new("builder_test"));
        tool.execute(context, arguments)
            .await
            .expect("a builder answers with a result")
    }

    /// The builder tools write through the run's `PlatformWriter`, and the
    /// model reads the same sentences it read before they did.
    #[tokio::test]
    async fn builder_tools_write_through_the_platform_writer_with_unchanged_texts() {
        let writer = FakeWriter::new(None);
        let authority = BuilderToolAuthority::new(writer.clone());
        let skill = SkillsBuilderTool {
            authority: authority.clone(),
        };
        assert_eq!(
            run_builder(
                &skill,
                json!({"name": " Review ", "instructions": "Check it.", "description": "d"})
            )
            .await,
            Value::String(
                "Created Skill: [Review](/app/skills/all/41). Saved description: \"d\". \
                 Saved instructions: \"Check it.\". Tell the user by that name and link."
                    .to_owned()
            )
        );
        assert_eq!(
            writer.skills.lock().unwrap().as_slice(),
            [SkillWriteRequest {
                name: "Review".to_owned(),
                description: "d".to_owned(),
                instructions: "Check it.".to_owned(),
            }]
        );
        let context = ProjectContextBuilderTool { authority };
        assert_eq!(
            run_builder(&context, json!({"content": "Notes"})).await,
            Value::String(
                "Updated Project Context: [this project's context](/app/settings/project-context)                      — saved but currently switched off. Tell the user by that name and link."
                    .to_owned()
            )
        );
        assert_eq!(
            writer.contexts.lock().unwrap().as_slice(),
            [ProjectContextWriteRequest {
                content: "Notes".to_owned(),
                enabled: None,
            }]
        );

        let refused = FakeWriter::new(Some(host_error(&RuntimeContextError::NotFound("gone"))));
        let skill = SkillsBuilderTool {
            authority: BuilderToolAuthority::new(refused.clone()),
        };
        assert_eq!(
            run_builder(
                &skill,
                json!({"name": "Review", "instructions": "Check it."})
            )
            .await,
            Value::String(REFUSED_TEXT.to_owned())
        );
        let context = ProjectContextBuilderTool {
            authority: BuilderToolAuthority::new(refused),
        };
        assert_eq!(
            run_builder(&context, json!({"content": "Notes"})).await,
            Value::String(REFUSED_TEXT.replace("skill", "project context"))
        );
    }

    /// Every runtime-context failure keeps the exact sentence the model read
    /// before builder writes went through `PlatformWriter`.
    #[test]
    fn builder_failure_texts_are_pinned_for_every_failure() {
        let cases = [
            (RuntimeContextError::Rejected("r"), REJECTED_TEXT),
            (RuntimeContextError::ResourceExhausted("r"), REJECTED_TEXT),
            (RuntimeContextError::AuthorizationFailed("r"), REFUSED_TEXT),
            (RuntimeContextError::NotFound("r"), REFUSED_TEXT),
            (
                RuntimeContextError::InvalidConfiguration("r"),
                UNAVAILABLE_TEXT,
            ),
            (RuntimeContextError::InvalidResponse("r"), UNAVAILABLE_TEXT),
            (
                RuntimeContextError::DependencyUnavailable("r"),
                UNAVAILABLE_TEXT,
            ),
            (RuntimeContextError::Timeout("r"), UNAVAILABLE_TEXT),
        ];
        for (error, expected) in cases {
            assert_eq!(builder_failure_text("skill", &host_error(&error)), expected);
        }
    }
    // ADR-0033: the Data Analysis toggle starts skipped with the #866 notice
    // on every path, and only the assembly that binds the tools withdraws it.
    #[test]
    fn data_analysis_is_skipped_until_the_assembly_serves_it() {
        let catalog =
            InternalToolCatalog::from_names(&["data_analysis".to_owned()]).expect("catalog");
        assert!(catalog.data_analysis_enabled());
        assert_eq!(
            catalog.skipped_tools_notice_text().as_deref(),
            Some("internal tool 'data_analysis' is not available on this worker")
        );
        assert!(!catalog.is_empty());

        let served = catalog.serving_data_analysis();
        assert!(served.data_analysis_enabled());
        assert_eq!(served.skipped_tools_notice_text(), None);
        // Serving it leaves every other skipped tool in the notice.
        let both =
            InternalToolCatalog::from_names(&["data_analysis".to_owned(), "swarm".to_owned()])
                .unwrap()
                .serving_data_analysis();
        assert_eq!(
            both.skipped_tools_notice_text().as_deref(),
            Some("internal tool 'swarm' is not available on this worker")
        );
        // A catalog that never named it is untouched; serving twice is a no-op.
        assert_eq!(
            InternalToolCatalog::empty().serving_data_analysis(),
            InternalToolCatalog::empty()
        );
        assert_eq!(served.serving_data_analysis(), served);
        // A nested application's toggle and its parent's combine.
        let parent = InternalToolCatalog::from_names(&[ASK_USER_TOOL_NAME.to_owned()]).unwrap();
        assert!(parent.merge(catalog).data_analysis_enabled());
    }

    #[tokio::test]
    async fn the_data_toolset_needs_the_toggle_a_host_and_policy_consent() {
        use std::collections::BTreeMap;

        use async_trait::async_trait;
        use elitea_agent_runtime::toolkits::{
            DataAnalysisAuthority, OfficeFailure, OfficeHostError, OfficeModelRequest,
            OfficeObjectWritten, OfficeToolHost, ToolAdmissionPolicy,
        };

        struct Host;
        #[async_trait]
        impl OfficeToolHost for Host {
            async fn read_object(
                &self,
                _: &str,
                _: &str,
                _: u64,
            ) -> Result<Vec<u8>, OfficeHostError> {
                Err(OfficeHostError::new(OfficeFailure::NotFound, "none"))
            }
            async fn write_object(
                &self,
                _: &str,
                _: &str,
                _: &str,
                _: Vec<u8>,
                _: bool,
            ) -> Result<OfficeObjectWritten, OfficeHostError> {
                Err(OfficeHostError::new(OfficeFailure::AccessRefused, "none"))
            }
            async fn complete(&self, _: OfficeModelRequest) -> Result<String, OfficeHostError> {
                Err(OfficeHostError::new(OfficeFailure::NoModel, "none"))
            }
        }

        let allow = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
        let block = Arc::new(
            ToolAdmissionPolicy::new(&["data_analysis".to_owned()], &BTreeMap::new())
                .expect("policy"),
        );
        let authority = DataAnalysisAuthority::new(Arc::new(Host));
        let on = InternalToolCatalog::from_names(&["data_analysis".to_owned()]).unwrap();
        let off = InternalToolCatalog::from_names(&[ASK_USER_TOOL_NAME.to_owned()]).unwrap();

        assert!(
            off.data_analysis_toolset(Some(&authority), &allow)
                .is_none()
        );
        assert!(on.data_analysis_toolset(None, &allow).is_none());
        assert!(on.data_analysis_toolset(Some(&authority), &block).is_none());
        let toolset = on
            .data_analysis_toolset(Some(&authority), &allow)
            .expect("toolset");
        let tools = toolset
            .tools(Arc::new(SimpleToolContext::new("internal-tools-test")))
            .await
            .expect("tools");
        let names: Vec<&str> = tools.iter().map(|t| t.name()).collect();
        assert!(names.contains(&"describe_data") && names.contains(&"chart_data"));
        // No sandbox lent: free-form code is not offered.
        assert!(!names.contains(&"run_analysis_code"));
    }

    // The Code sandbox toggle starts skipped with the #866 notice on every
    // path; only the assembly that has the code sandbox withdraws it.
    #[test]
    fn pyodide_is_skipped_until_the_assembly_serves_it() {
        let catalog = InternalToolCatalog::from_names(&["pyodide".to_owned()]).expect("catalog");
        assert!(catalog.code_sandbox_enabled());
        assert_eq!(
            catalog.skipped_tools_notice_text().as_deref(),
            Some("internal tool 'pyodide' is not available on this worker")
        );
        let served = catalog.serving_code_sandbox();
        assert!(served.code_sandbox_enabled());
        assert_eq!(served.skipped_tools_notice_text(), None);
        assert_eq!(served.serving_code_sandbox(), served);
        assert_eq!(
            InternalToolCatalog::empty().serving_code_sandbox(),
            InternalToolCatalog::empty()
        );
        let parent = InternalToolCatalog::from_names(&[ASK_USER_TOOL_NAME.to_owned()]).unwrap();
        assert!(parent.merge(catalog).code_sandbox_enabled());
    }

    #[tokio::test]
    async fn the_code_toolset_needs_the_toggle_a_sandbox_and_policy_consent() {
        use std::collections::BTreeMap;

        use async_trait::async_trait;
        use elitea_agent_runtime::toolkits::{
            AnalysisCodeError, AnalysisCodeRequest, AnalysisCodeRunner, CodeSandboxAuthority,
            ToolAdmissionPolicy,
        };

        struct Runner;
        #[async_trait]
        impl AnalysisCodeRunner for Runner {
            async fn run(&self, _: AnalysisCodeRequest) -> Result<Value, AnalysisCodeError> {
                Ok(serde_json::json!({
                    "stdout": "2\n", "stderr": "", "error": null, "result": 2
                }))
            }
        }

        let allow = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
        let block = Arc::new(
            ToolAdmissionPolicy::new(&["pyodide".to_owned()], &BTreeMap::new()).expect("policy"),
        );
        let authority = CodeSandboxAuthority::new(Arc::new(Runner));
        let on = InternalToolCatalog::from_names(&["pyodide".to_owned()]).unwrap();
        let off = InternalToolCatalog::from_names(&[ASK_USER_TOOL_NAME.to_owned()]).unwrap();

        assert!(off.code_sandbox_toolset(Some(&authority), &allow).is_none());
        // No sandbox configured: skipped (warning), never an error.
        assert!(on.code_sandbox_toolset(None, &allow).is_none());
        assert!(on.code_sandbox_toolset(Some(&authority), &block).is_none());
        let toolset = on
            .code_sandbox_toolset(Some(&authority), &allow)
            .expect("toolset");
        let tools = toolset
            .tools(Arc::new(SimpleToolContext::new("internal-tools-test")))
            .await
            .expect("tools");
        assert_eq!(tools.len(), 1);
        assert_eq!(tools[0].name(), "run_code");
        let answer = tools[0]
            .execute(
                Arc::new(SimpleToolContext::new("internal-tools-test")),
                serde_json::json!({"code": "print(1+1)\n1+1"}),
            )
            .await
            .expect("answer");
        assert_eq!(answer["status"], "success");
        assert_eq!(answer["stdout"], "2\n");
        assert_eq!(answer["result"], 2);
    }

    #[tokio::test]
    async fn the_image_toolset_needs_the_toggle_a_model_an_images_host_and_policy_consent() {
        use std::collections::BTreeMap;

        use async_trait::async_trait;
        use elitea_agent_runtime::toolkits::{
            ImageArtifactBucket, ImageBucketError, ImageGenerationAuthority, OfficeFailure,
            OfficeHostError, OfficeModelRequest, OfficeObjectWritten, OfficeToolHost,
            ToolAdmissionPolicy,
        };

        struct Host(bool);
        #[async_trait]
        impl OfficeToolHost for Host {
            fn serves_images(&self) -> bool {
                self.0
            }
            async fn read_object(
                &self,
                _: &str,
                _: &str,
                _: u64,
            ) -> Result<Vec<u8>, OfficeHostError> {
                Err(OfficeHostError::new(OfficeFailure::NotFound, "none"))
            }
            async fn write_object(
                &self,
                _: &str,
                _: &str,
                _: &str,
                _: Vec<u8>,
                _: bool,
            ) -> Result<OfficeObjectWritten, OfficeHostError> {
                Err(OfficeHostError::new(OfficeFailure::AccessRefused, "none"))
            }
            async fn complete(&self, _: OfficeModelRequest) -> Result<String, OfficeHostError> {
                Err(OfficeHostError::new(OfficeFailure::NoModel, "none"))
            }
        }
        struct Bucket;
        #[async_trait]
        impl ImageArtifactBucket for Bucket {
            async fn artifact_bucket(&self) -> Result<String, ImageBucketError> {
                Ok("conv".to_owned())
            }
        }

        let allow = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
        let block = Arc::new(
            ToolAdmissionPolicy::new(&["imagegen".to_owned()], &BTreeMap::new()).expect("policy"),
        );
        let authority = |served: bool, model: Option<&str>| {
            ImageGenerationAuthority::new(Arc::new(Host(served)), model, Arc::new(Bucket))
        };
        let on = InternalToolCatalog::from_names(&["image_generation".to_owned()]).unwrap();
        let off = InternalToolCatalog::from_names(&[ASK_USER_TOOL_NAME.to_owned()]).unwrap();
        let ready = authority(true, Some("img-1"));

        assert!(off.image_generation_toolset(Some(&ready), &allow).is_none());
        assert!(on.image_generation_toolset(None, &allow).is_none());
        assert!(
            on.image_generation_toolset(Some(&authority(true, None)), &allow)
                .is_none()
        );
        assert!(
            on.image_generation_toolset(Some(&authority(false, Some("img-1"))), &allow)
                .is_none()
        );
        assert!(on.image_generation_toolset(Some(&ready), &block).is_none());
        let toolset = on
            .image_generation_toolset(Some(&ready), &allow)
            .expect("toolset");
        let tools = toolset
            .tools(Arc::new(SimpleToolContext::new("internal-tools-test")))
            .await
            .expect("tools");
        assert_eq!(
            tools.iter().map(|t| t.name()).collect::<Vec<_>>(),
            ["image_generation"]
        );
        // Until the assembly serves it, the toggle keeps its notice.
        assert_eq!(
            on.skipped_tools_notice_text().as_deref(),
            Some("internal tool 'image_generation' is not available on this worker")
        );
        assert_eq!(
            on.serving_image_generation().skipped_tools_notice_text(),
            None
        );
        assert!(on.image_generation_enabled());
    }
    /// The "omitted" warning is for runs that omit the tool: not for a parse
    /// whose assembly then serves it.
    #[tokio::test]
    async fn data_analysis_is_logged_as_skipped_only_where_it_is_omitted() {
        use std::sync::Mutex;

        #[derive(Clone)]
        struct Capture(Arc<Mutex<Vec<u8>>>);
        impl std::io::Write for Capture {
            fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
                self.0.lock().unwrap().extend_from_slice(bytes);
                Ok(bytes.len())
            }
            fn flush(&mut self) -> std::io::Result<()> {
                Ok(())
            }
        }
        fn logged(work: impl FnOnce()) -> String {
            let buffer = Arc::new(Mutex::new(Vec::new()));
            let writer = Capture(Arc::clone(&buffer));
            let guard = tracing::subscriber::set_default(
                tracing_subscriber::fmt()
                    .with_writer(move || writer.clone())
                    .finish(),
            );
            work();
            drop(guard);
            String::from_utf8_lossy(&buffer.lock().unwrap()).into_owned()
        }
        let names = ["data_analysis".to_owned()];
        // Parsing alone logs nothing: the ordinary assembly may serve it.
        assert!(
            !logged(|| {
                let _ = InternalToolCatalog::from_names(&names).unwrap();
            })
            .contains("agent_internal_tool_skipped")
        );
        let catalog = InternalToolCatalog::from_names(&names).unwrap();
        // The paths that never bind it (pipelines, nested agents) say so.
        assert!(logged(|| drop(catalog.toolsets(None))).contains("agent_internal_tool_skipped"));
        // The ordinary assembly without a host says so; it logs it once, here.
        let allow = Arc::new(
            elitea_agent_runtime::toolkits::ToolAdmissionPolicy::new(
                &[],
                &std::collections::BTreeMap::new(),
            )
            .unwrap(),
        );
        assert!(
            logged(|| drop(catalog.data_analysis_toolset(None, &allow)))
                .contains("agent_internal_tool_skipped")
        );
        // Another skipped tool is still logged at parse, as before.
        assert!(
            logged(|| {
                let _ = InternalToolCatalog::from_names(&["swarm".to_owned()]).unwrap();
            })
            .contains("agent_internal_tool_skipped")
        );
    }

    struct AlwaysAsk;

    #[async_trait]
    impl adk_rust::agent::ToolCallConfirmation for AlwaysAsk {
        async fn requires_confirmation(&self, _tool_name: &str, _args: &Value) -> bool {
            true
        }
    }

    /// #3944: only an `ask_user` call whose arguments decode pauses for the
    /// person; every other tool is left to the gate the ask-user gate wraps.
    #[tokio::test]
    async fn the_ask_user_gate_pauses_only_a_call_that_decodes() {
        let valid = json!({"questions": [{"question": "Which one?"}]});
        let invalid = json!({"question": "Which one?"});
        let gate = ask_user_gate(true, None).expect("an enabled gate");
        assert!(gate.requires_confirmation(ASK_USER_TOOL_NAME, &valid).await);
        assert!(
            !gate
                .requires_confirmation(ASK_USER_TOOL_NAME, &invalid)
                .await
        );
        assert!(!gate.requires_confirmation("other", &valid).await);
        let wrapped = ask_user_gate(true, Some(Arc::new(AlwaysAsk))).expect("a wrapped gate");
        assert!(wrapped.requires_confirmation("other", &valid).await);
        // A malformed call is not shown, but the wrapped gate still has its say.
        assert!(
            wrapped
                .requires_confirmation(ASK_USER_TOOL_NAME, &invalid)
                .await
        );
        assert!(ask_user_gate(false, None).is_none());
    }

    /// #3944: a call that does not decode runs the tool, which answers with an
    /// error naming the expected arguments and none of what the model sent.
    #[tokio::test]
    async fn a_malformed_ask_user_call_gets_a_tool_error_naming_the_arguments() {
        let context: Arc<dyn ToolContext> = Arc::new(SimpleToolContext::new("internal-tools-test"));
        for arguments in [
            json!({"question": "SECRET-MODEL-TEXT"}),
            json!({"questions": []}),
            json!("SECRET-MODEL-TEXT"),
        ] {
            let error = AskUserTool
                .execute(Arc::clone(&context), arguments)
                .await
                .expect_err("a malformed call is refused");
            let text = error.to_string();
            assert!(text.contains("\"questions\""), "{text}");
            assert!(!text.contains("SECRET-MODEL-TEXT"), "{text}");
        }
    }
}
