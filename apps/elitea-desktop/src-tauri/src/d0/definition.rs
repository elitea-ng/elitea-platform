//! What D0 accepts from a resolved definition (decision 5a), and the clear
//! refusals for what it does not run locally yet.
//!
//! D0 runs one ordinary agent: its instructions, its model, its frozen
//! skills and project context, its credentialed toolkits and platform MCP
//! servers as remote tools, and its nested agents as cloud child turns
//! (#1239, [`ChildAgentSpec`]). A pipeline, a nested pipeline and a platform
//! MCP server without a `toolkit_ref` (an older platform) are refused before
//! the turn starts, so no execution is opened for them.

use elitea_object_ids::{ApplicationId, ApplicationVersionId, ToolkitId};
use serde_json::{Map, Value};

use super::api::ResolvedVersion;
use elitea_agent_runtime::host::ReasoningEffort;
use elitea_local_tools::session::EditProfile;

use crate::workspaces::StepLimit;

/// Model steps of a workspace turn's run when the workspace's settings do
/// not set them. The agent's `meta.step_limit` is not read locally: the
/// cloud stamps 25 on every agent, and a remote definition must not set how
/// long a run on this machine goes unattended. At the limit the person is asked whether to continue
/// (`step_limit` in the runtime).
pub const DEFAULT_STEP_LIMIT: u32 = 1024;
/// The most steps a number may set, whoever sets it.
pub const MAX_STEP_LIMIT: u32 = *crate::workspaces::STEP_LIMIT_RANGE.end();
/// The steps of an unlimited run: adk counts its steps in a `u32`, so a
/// run ends here at the latest (never in practice).
pub const UNLIMITED_STEPS: u32 = u32::MAX;
/// The OpenAI tool-name rule (`^[A-Za-z0-9_-]{1,64}$`).
const MAX_TOOL_NAME: usize = 64;

/// Why a definition is not run locally.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct Refusal {
    pub code: &'static str,
    pub message: String,
}

impl Refusal {
    fn new(code: &'static str, message: impl Into<String>) -> Self {
        Self {
            code,
            message: message.into(),
        }
    }
}

/// The frozen model settings (`version_details.llm_settings`), or the
/// person's choice for the turn over them ([`Admitted::with_model_choice`]).
#[derive(Clone, Debug, PartialEq)]
pub struct ModelSettings {
    pub model_name: String,
    pub max_tokens: Option<u32>,
    pub temperature: Option<f32>,
    pub reasoning_effort: Option<ReasoningEffort>,
    /// `llm_settings.pin_model: true`: the agent's model is the only one
    /// its turns run on (no choice per turn). Absent: not pinned.
    pub pinned: bool,
}

/// The model the person chose for a turn (#1228): `agent_turn_start`'s
/// `model`, or the thread's choice kept in its session.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ModelChoice {
    pub name: String,
    /// `None`: the model's own default (or the agent's effort, when the
    /// choice is the agent's own model).
    pub reasoning_effort: Option<ReasoningEffort>,
}

/// The state key of a thread's model choice in its session (#1212 store).
pub const MODEL_CHOICE_KEY: &str = "elitea.model.v1";

/// A reasoning effort's wire name: the canonical setting of ADR-0038
/// decision 1, so no thinking is `off` (an older build wrote `none`, which
/// [`parse_effort`] still reads as `off`).
#[must_use]
pub const fn effort_name(effort: ReasoningEffort) -> &'static str {
    match effort {
        ReasoningEffort::Low => "low",
        ReasoningEffort::Medium => "medium",
        ReasoningEffort::High => "high",
        ReasoningEffort::XHigh => "xhigh",
        ReasoningEffort::Max => "max",
        ReasoningEffort::None => "off",
        ReasoningEffort::Auto => "auto",
    }
}

/// A reasoning effort from its wire name: the canonical setting of ADR-0038
/// decision 1 (`auto`, `off`, `low`, `medium`, `high`, `xhigh`, `max`) or
/// the `none` an older agent stores, which is `off`.
#[must_use]
pub fn parse_effort(name: &str) -> Option<ReasoningEffort> {
    match name {
        "auto" => Some(ReasoningEffort::Auto),
        "low" => Some(ReasoningEffort::Low),
        "medium" => Some(ReasoningEffort::Medium),
        "high" => Some(ReasoningEffort::High),
        "xhigh" => Some(ReasoningEffort::XHigh),
        "max" => Some(ReasoningEffort::Max),
        "off" | "none" => Some(ReasoningEffort::None),
        _ => None,
    }
}

impl ModelChoice {
    /// A choice as the IPC (or the session) carries it.
    ///
    /// # Errors
    ///
    /// `invalid_request`: a name no gateway header could carry, or an
    /// effort other than `auto`, `off` (or `none`), `low`, `medium`, `high`,
    /// `xhigh`, `max`.
    pub fn parse(name: &str, reasoning_effort: Option<&str>) -> Result<Self, Refusal> {
        if !elitea_llm_wire::headers::bounded_header_text(name, 256) {
            return Err(Refusal::new(
                "invalid_request",
                "The chosen model name is not valid.",
            ));
        }
        let reasoning_effort = match reasoning_effort {
            None => None,
            Some(effort) => Some(parse_effort(effort).ok_or_else(|| {
                Refusal::new(
                    "invalid_request",
                    "The reasoning effort must be auto, off, low, medium, high, xhigh or max.",
                )
            })?),
        };
        Ok(Self {
            name: name.to_owned(),
            reasoning_effort,
        })
    }

    /// As the session keeps it.
    #[must_use]
    pub fn to_state(&self) -> Value {
        let mut value = Map::new();
        value.insert("name".into(), Value::String(self.name.clone()));
        if let Some(effort) = self.reasoning_effort {
            value.insert(
                "reasoning_effort".into(),
                Value::String(effort_name(effort).into()),
            );
        }
        Value::Object(value)
    }

    /// A kept choice; `None` for none (or one this build cannot read).
    #[must_use]
    pub fn from_state(value: &Value) -> Option<Self> {
        let name = value.get("name")?.as_str()?;
        let effort = value.get("reasoning_effort").and_then(Value::as_str);
        Self::parse(name, effort).ok()
    }
}

/// One remote tool the model may call.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RemoteToolSpec {
    /// The name the model sees (unique in the turn).
    pub exposed_name: String,
    /// The saved toolkit; `None` for a platform MCP server, which is no saved toolkit (the
    /// platform sends a null `toolkit_id`) and runs through its own route.
    pub toolkit_id: Option<ToolkitId>,
    pub toolkit_ref: String,
    pub toolkit_name: String,
    /// The toolkit's `type` (`mcp_*` names an MCP server toolkit), for the
    /// web app page that signs in to it.
    pub toolkit_type: String,
    pub description: String,
    /// `None`: the toolkit's every tool (`all_tools`); the model names the
    /// tool in a `tool_name` argument.
    pub tool_name: Option<String>,
    /// The tools a platform MCP server offers (`tools`, client contract
    /// 1.16), for the generic tool's description and its `tool_name` enum;
    /// empty when the definition names none.
    pub tools: Vec<RemoteToolInfo>,
}

/// One tool of a platform MCP server, as the definition names it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RemoteToolInfo {
    pub name: String,
    pub description: String,
}

/// One nested agent the model may call (#1239): it runs as a cloud child
/// turn (`startLocalChildTurn`), never on this computer.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ChildAgentSpec {
    /// The name the model sees (unique in the turn).
    pub exposed_name: String,
    pub application_id: ApplicationId,
    pub version_id: ApplicationVersionId,
    /// The nested agent's name, as the parent's tool names it.
    pub name: String,
    pub description: String,
}

/// At most this many named tools reach one generic tool's description and
/// enum (a server lists a few dozen).
pub const MAX_NAMED_TOOLS: usize = 64;

/// A definition D0 can run.
#[derive(Clone, Debug)]
pub struct Admitted {
    pub instructions: String,
    pub model: ModelSettings,
    pub remote_tools: Vec<RemoteToolSpec>,
    /// The nested agents, each a cloud child tool (#1239).
    pub child_agents: Vec<ChildAgentSpec>,
    /// Model steps per run: the workspace's own setting (see
    /// [`Admitted::with_workspace_step_limit`]), else
    /// [`DEFAULT_STEP_LIMIT`]; at most [`MAX_STEP_LIMIT`], or
    /// [`UNLIMITED_STEPS`].
    pub step_limit: u32,
    /// The edit tools the model is offered: the agent's
    /// `meta.edit_format` (`auto`, `str_replace`, `patch`), else the
    /// model family's ([`EditProfile::for_model`]).
    pub edit_profile: EditProfile,
    /// The version document, for the runtime's instruction authority.
    pub version_details: Map<String, Value>,
    /// The person chose `model` for this turn over the agent's own
    /// ([`Admitted::with_model_choice`]).
    pub model_chosen: bool,
}

/// Check a resolved definition against what D0 runs.
///
/// # Errors
///
/// A [`Refusal`] the UI shows as it is.
pub fn admit(resolved: &ResolvedVersion, reserved: &[&str]) -> Result<Admitted, Refusal> {
    if !resolved.withheld_secrets.is_empty() {
        return Err(Refusal::new(
            "secrets_withheld",
            "This agent needs secrets that are never sent to the desktop; run it in the cloud.",
        ));
    }
    let details = &resolved.version_details;
    if details.get("agent_type").and_then(Value::as_str) == Some("pipeline") {
        return Err(Refusal::new(
            "pipeline_unsupported",
            "Pipelines do not run locally yet; run this pipeline in the cloud.",
        ));
    }
    let tools = details
        .get("tools")
        .and_then(Value::as_array)
        .map_or(&[][..], Vec::as_slice);
    let mut remote_tools = Vec::new();
    let mut child_agents = Vec::new();
    for tool in tools {
        match tool.get("kind").and_then(Value::as_str) {
            Some("remote_toolkit") => remote_tools.extend(remote_specs(tool)?),
            // A nested agent runs as a cloud child turn (#1239); a nested
            // pipeline does not run from a workspace yet.
            Some("application") => child_agents.push(child_spec(tool)?),
            // A platform MCP server runs on the platform like a credentialed
            // toolkit (ADR-0029 decision 3): a server that hands it a
            // `toolkit_ref` (client contract 1.16) is called through
            // `executeRemoteToolkitTool`; an older one cannot be reached.
            Some("platform_mcp") if tool.get("toolkit_ref").is_some_and(Value::is_object) => {
                remote_tools.extend(remote_specs(tool)?);
            }
            Some("platform_mcp") => {
                return Err(Refusal::new(
                    "platform_mcp_unsupported",
                    "This agent uses a project MCP server that this platform version cannot reach from a local turn; update the platform or run it in the cloud.",
                ));
            }
            _ => {
                return Err(Refusal::new(
                    "unknown_tool_kind",
                    "This agent has a tool this version of the app does not know; update the app or run it in the cloud.",
                ));
            }
        }
    }
    name_tools(&mut remote_tools, reserved);
    let mut taken: Vec<&str> = reserved.to_vec();
    taken.extend(remote_tools.iter().map(|t| t.exposed_name.as_str()));
    name_children(&mut child_agents, &taken);
    let model = model_settings(details)?;
    let edit_profile = EditProfile::select(&model.model_name, agent_edit_format(details));
    // ADR-0050 decision 1a: the agent's soul goes before its instructions,
    // as in the cloud worker. A soul the runtime does not admit refuses the
    // turn rather than run the agent without its persona.
    let soul = elitea_agent_runtime::soul::Soul::admit(details.get("soul")).map_err(|_| {
        Refusal::new(
            "soul_invalid",
            "This agent's persona is not one this version of the app can read; update the app or run it in the cloud.",
        )
    })?;
    Ok(Admitted {
        instructions: elitea_agent_runtime::soul::with_soul(
            soul.as_ref(),
            details
                .get("instructions")
                .and_then(Value::as_str)
                .unwrap_or_default(),
        ),
        model,
        remote_tools,
        child_agents,
        step_limit: DEFAULT_STEP_LIMIT,
        edit_profile,
        version_details: details.clone(),
        model_chosen: false,
    })
}

/// A CLOUD agent of a desktop thread (ADR-0050 decision 7f): it runs in the
/// cloud as a child of the turn, never here, so D0's own refusals (secrets,
/// pipelines, tool kinds) do not apply; the cloud admits it. Only its model
/// is read, for the commit's `model_name`; an unreadable one is left empty.
#[must_use]
pub fn admit_cloud(resolved: &ResolvedVersion) -> Admitted {
    let details = &resolved.version_details;
    let model = model_settings(details).unwrap_or(ModelSettings {
        model_name: String::new(),
        max_tokens: None,
        temperature: None,
        reasoning_effort: None,
        pinned: true,
    });
    Admitted {
        instructions: String::new(),
        edit_profile: EditProfile::select(&model.model_name, None),
        model,
        remote_tools: Vec::new(),
        child_agents: Vec::new(),
        step_limit: DEFAULT_STEP_LIMIT,
        version_details: details.clone(),
        model_chosen: false,
    }
}

impl Admitted {
    /// The workspace's own step limit (its settings), which replaces the
    /// default: it is the person's choice on their own machine.
    #[must_use]
    pub fn with_workspace_step_limit(mut self, workspace: Option<StepLimit>) -> Self {
        match workspace {
            Some(StepLimit::Steps(limit)) if limit > 0 => {
                self.step_limit = limit.min(MAX_STEP_LIMIT);
            }
            Some(StepLimit::Unlimited) => self.step_limit = UNLIMITED_STEPS,
            _ => {}
        }
        self
    }

    /// The turn runs on `choice` instead of the agent's model (#1228): the
    /// model name and effort the gateway gets, and the edit tools and
    /// context limits that follow from the model. A choice of the agent's
    /// own model with no effort of its own changes nothing. The agent
    /// version on the server is never changed.
    ///
    /// # Errors
    ///
    /// `model_pinned`: the agent pins its model (`llm_settings.pin_model`).
    pub fn with_model_choice(mut self, choice: &ModelChoice) -> Result<Self, Refusal> {
        let same_model = choice.name == self.model.model_name;
        if same_model
            && choice
                .reasoning_effort
                .is_none_or(|e| Some(e) == self.model.reasoning_effort)
        {
            return Ok(self);
        }
        if self.model.pinned {
            return Err(Refusal::new(
                "model_pinned",
                "This agent always runs on its own model; the model cannot be changed for a turn.",
            ));
        }
        let effort = choice.reasoning_effort.or(if same_model {
            self.model.reasoning_effort
        } else {
            None
        });
        self.model.model_name.clone_from(&choice.name);
        self.set_effort(effort);
        self.edit_profile = EditProfile::select(
            &self.model.model_name,
            agent_edit_format(&self.version_details),
        );
        self.model_chosen = true;
        Ok(self)
    }

    /// The turn runs on the agent version's own model (no choice, or one of
    /// an effort only): the version's frozen model facts still apply.
    #[must_use]
    pub fn on_own_model(&self) -> bool {
        self.version_details
            .get("llm_settings")
            .and_then(|settings| settings.get("model_name"))
            .and_then(Value::as_str)
            == Some(self.model.model_name.as_str())
    }

    /// A chosen model the project's catalogue describes (`row`, its chat
    /// model row): one it says cannot reason (`supports_reasoning: false`)
    /// is sent no reasoning effort, and so the agent's temperature again.
    /// No row (the catalogue could not answer), a row that says nothing, or
    /// the agent's own model: as chosen.
    #[must_use]
    pub fn fit_reasoning(mut self, row: Option<&Value>) -> Self {
        let cannot_reason = row
            .and_then(|row| row.get("supports_reasoning"))
            .is_some_and(|value| value == &Value::Bool(false));
        if self.model_chosen && cannot_reason && self.model.reasoning_effort.is_some() {
            self.set_effort(None);
        }
        self
    }

    /// `effort` for the turn's model, and the temperature that goes with it:
    /// none next to an effort applied (the gateway refuses the two
    /// together), else the agent's own.
    fn set_effort(&mut self, effort: Option<ReasoningEffort>) {
        self.model.reasoning_effort = effort;
        self.model.temperature = if effort.is_some_and(|e| e != ReasoningEffort::None) {
            None
        } else {
            self.version_details
                .get("llm_settings")
                .and_then(Value::as_object)
                .and_then(frozen_temperature)
        };
    }
}

/// `llm_settings.temperature`, as the agent sets it.
#[allow(clippy::cast_possible_truncation)] // a temperature is 0..=2
fn frozen_temperature(settings: &Map<String, Value>) -> Option<f32> {
    settings
        .get("temperature")
        .and_then(Value::as_f64)
        .map(|value| value as f32)
}

fn invalid_model() -> Refusal {
    Refusal::new(
        "model_unresolved",
        "The agent's model settings could not be read; check the agent's model in the web app.",
    )
}

fn model_settings(details: &Map<String, Value>) -> Result<ModelSettings, Refusal> {
    let settings = details
        .get("llm_settings")
        .and_then(Value::as_object)
        .ok_or_else(invalid_model)?;
    let model_name = settings
        .get("model_name")
        .and_then(Value::as_str)
        .filter(|name| elitea_llm_wire::headers::bounded_header_text(name, 256))
        .ok_or_else(invalid_model)?
        .to_owned();
    let auto = settings.get("max_tokens_auto") == Some(&Value::Bool(true));
    let max_tokens = settings
        .get("max_tokens")
        .and_then(Value::as_u64)
        .filter(|tokens| *tokens > 0 && !auto)
        .and_then(|tokens| u32::try_from(tokens).ok());
    let temperature = frozen_temperature(settings);
    let reasoning_effort = settings
        .get("reasoning_effort")
        .and_then(Value::as_str)
        .and_then(parse_effort);
    Ok(ModelSettings {
        model_name,
        max_tokens,
        // The gateway refuses a temperature next to a reasoning effort.
        temperature: temperature
            .filter(|_| reasoning_effort.is_none_or(|e| e == ReasoningEffort::None)),
        reasoning_effort,
        pinned: settings.get("pin_model") == Some(&Value::Bool(true)),
    })
}

/// The agent's `meta.edit_format`, when it is a string.
fn agent_edit_format(details: &Map<String, Value>) -> Option<&str> {
    details
        .get("meta")
        .and_then(|meta| meta.get("edit_format"))
        .and_then(Value::as_str)
}

/// One spec per selected tool, or one generic spec for `all_tools`; none
/// when the guardrails blocked every selected tool.
fn remote_specs(tool: &Value) -> Result<Vec<RemoteToolSpec>, Refusal> {
    let reference = tool.get("toolkit_ref");
    // A null (or missing) id is a platform server; a value that is not a GUID (an old number)
    // is no reference this build can run.
    let toolkit_id = match reference.and_then(|r| r.get("toolkit_id")) {
        None | Some(Value::Null) => Some(None),
        Some(value) => ToolkitId::from_value(value).map(Some),
    };
    let toolkit_ref = reference
        .and_then(|r| r.get("ref"))
        .and_then(Value::as_str)
        .filter(|r| valid_toolkit_ref(r));
    let (Some(toolkit_id), Some(toolkit_ref)) = (toolkit_id, toolkit_ref) else {
        return Err(Refusal::new(
            "toolkit_ref_missing",
            "A toolkit of this agent has no remote reference; update the platform or run it in the cloud.",
        ));
    };
    let text = |key: &str| {
        tool.get(key)
            .and_then(Value::as_str)
            .filter(|v| !v.is_empty())
    };
    let toolkit_name = text("toolkit_name")
        .or_else(|| text("name"))
        .or_else(|| text("type"))
        .unwrap_or("toolkit")
        .to_owned();
    let description = text("description").unwrap_or_default().to_owned();
    let toolkit_type = text("type").unwrap_or_default().to_owned();
    let all_tools = tool.get("all_tools") == Some(&Value::Bool(true));
    let selected: Vec<String> = tool
        .get("selected_tools")
        .and_then(Value::as_array)
        .map(|names| {
            names
                .iter()
                .filter_map(Value::as_str)
                .map(str::to_owned)
                .collect()
        })
        .unwrap_or_default();
    let tools = named_tools(tool);
    let spec = |tool_name: Option<String>| {
        // A named tool of a platform server says what it does.
        let own = tool_name
            .as_deref()
            .and_then(|name| tools.iter().find(|t| t.name == name))
            .map(|t| t.description.as_str())
            .filter(|d| !d.is_empty());
        RemoteToolSpec {
            exposed_name: String::new(),
            toolkit_id,
            toolkit_ref: toolkit_ref.to_owned(),
            toolkit_name: toolkit_name.clone(),
            toolkit_type: toolkit_type.clone(),
            description: own.map_or_else(|| description.clone(), str::to_owned),
            tool_name: tool_name.clone(),
            tools: if tool_name.is_none() {
                tools.clone()
            } else {
                Vec::new()
            },
        }
    };
    if all_tools {
        return Ok(vec![spec(None)]);
    }
    Ok(selected.into_iter().map(|name| spec(Some(name))).collect())
}

/// A nested agent's cloud child spec, or the refusal of what cannot run as
/// one: a nested pipeline, or a reference without its ids.
fn child_spec(tool: &Value) -> Result<ChildAgentSpec, Refusal> {
    if tool.get("agent_type").and_then(Value::as_str) == Some("pipeline") {
        return Err(Refusal::new(
            "nested_agents_unsupported",
            "This agent uses a pipeline as a tool, which does not run from a workspace yet; run it in the cloud.",
        ));
    }
    let (Some(application_id), Some(version_id)) = (
        ApplicationId::from_field(tool, "application_id"),
        ApplicationVersionId::from_field(tool, "application_version_id"),
    ) else {
        return Err(Refusal::new(
            "nested_agent_unresolved",
            "A nested agent of this agent has no version reference; update the platform or run it in the cloud.",
        ));
    };
    let text = |key: &str| {
        tool.get(key)
            .and_then(Value::as_str)
            .filter(|v| !v.trim().is_empty())
    };
    Ok(ChildAgentSpec {
        exposed_name: String::new(),
        application_id,
        version_id,
        name: text("name")
            .or_else(|| text("toolkit_name"))
            .unwrap_or("nested_agent")
            .to_owned(),
        description: text("description").unwrap_or_default().to_owned(),
    })
}

/// A platform MCP server's `tools` (`[{name, description}]`): named,
/// de-duplicated, at most [`MAX_NAMED_TOOLS`].
fn named_tools(tool: &Value) -> Vec<RemoteToolInfo> {
    let mut named: Vec<RemoteToolInfo> = Vec::new();
    for entry in tool
        .get("tools")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        let Some(name) = entry
            .get("name")
            .and_then(Value::as_str)
            .filter(|n| !n.is_empty())
        else {
            continue;
        };
        if named.len() >= MAX_NAMED_TOOLS || named.iter().any(|t| t.name == name) {
            continue;
        }
        let description = entry
            .get("description")
            .and_then(Value::as_str)
            .unwrap_or_default();
        named.push(RemoteToolInfo {
            name: name.to_owned(),
            description: description.to_owned(),
        });
    }
    named
}

fn valid_toolkit_ref(value: &str) -> bool {
    value.len() == 37
        && value.starts_with("tkr1_")
        && value[5..]
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

fn sanitize(value: &str) -> String {
    let mut name: String = value
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || c == '_' || c == '-' {
                c
            } else {
                '_'
            }
        })
        .collect();
    name.truncate(MAX_TOOL_NAME);
    name
}

/// `base`, or `base_2`, `base_3` … when taken, within [`MAX_TOOL_NAME`].
fn unique_name(base: &str, taken: &[String]) -> String {
    let mut name = base.to_owned();
    let mut n = 2;
    while taken.iter().any(|t| t == &name) {
        let suffix = format!("_{n}");
        let mut trimmed = base.to_owned();
        trimmed.truncate(MAX_TOOL_NAME - suffix.len());
        name = format!("{trimmed}{suffix}");
        n += 1;
    }
    name
}

/// The nested agents' tool names: the agent's name, sanitised, unique among
/// `taken` (the local and remote names) and each other, and never in the
/// local MCP tools' `mcp__` namespace.
fn name_children(specs: &mut [ChildAgentSpec], taken: &[&str]) {
    let mut taken: Vec<String> = taken.iter().map(|name| (*name).to_owned()).collect();
    for spec in specs {
        let mut base = sanitize(&spec.name);
        if base.is_empty() {
            base = "nested_agent".to_owned();
        }
        if base.starts_with(elitea_local_tools::mcp::naming::PREFIX) {
            base = sanitize(&format!("agent_{base}"));
        }
        let name = unique_name(&base, &taken);
        taken.push(name.clone());
        spec.exposed_name = name;
    }
}

/// `<toolkit>_<tool>` (or `<toolkit>_call` for `all_tools`), sanitised,
/// unique, never one of the `reserved` local tool names and never in the
/// local MCP tools' `mcp__` namespace.
fn name_tools(specs: &mut [RemoteToolSpec], reserved: &[&str]) {
    let mut taken: Vec<String> = reserved.iter().map(|name| (*name).to_owned()).collect();
    for spec in specs {
        let mut base = sanitize(&format!(
            "{}_{}",
            spec.toolkit_name,
            spec.tool_name.as_deref().unwrap_or("call")
        ));
        // `mcp__…` names the person's local MCP tools (#1230): a remote
        // toolkit never takes one, whatever servers run.
        if base.starts_with(elitea_local_tools::mcp::naming::PREFIX) {
            base = sanitize(&format!("remote_{base}"));
        }
        let name = unique_name(&base, &taken);
        taken.push(name.clone());
        spec.exposed_name = name;
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testutil::{guid, guid_text};
    use serde_json::json;

    fn resolved(details: Value) -> ResolvedVersion {
        ResolvedVersion {
            withheld_secrets: Vec::new(),
            project_context_withheld: false,
            version_details: details.as_object().cloned().unwrap_or_default(),
        }
    }

    fn toolkit(all: bool, selected: &[&str]) -> Value {
        json!({
            "kind": "remote_toolkit", "type": "jira", "toolkit_name": "Jira",
            "all_tools": all, "selected_tools": selected,
            "toolkit_ref": {"toolkit_id": guid_text(3), "project_id": guid_text(1), "ref": "tkr1_0123456789abcdef0123456789abcdef"}
        })
    }

    /// ADR-0038 decision 1: auto and off are read, never dropped in
    /// silence; the stored none is off.
    #[test]
    fn the_canonical_thinking_values_are_read() {
        assert_eq!(parse_effort("auto"), Some(ReasoningEffort::Auto));
        assert_eq!(parse_effort("off"), Some(ReasoningEffort::None));
        assert_eq!(parse_effort("none"), Some(ReasoningEffort::None));
        assert_eq!(parse_effort("minimal"), None);
        assert_eq!(parse_effort("low"), Some(ReasoningEffort::Low));
        assert_eq!(parse_effort("medium"), Some(ReasoningEffort::Medium));
        assert_eq!(parse_effort("high"), Some(ReasoningEffort::High));
        assert_eq!(parse_effort("xhigh"), Some(ReasoningEffort::XHigh));
        assert_eq!(parse_effort("max"), Some(ReasoningEffort::Max));
        assert_eq!(parse_effort("ultra"), None);
        for (expected, name) in [
            (ReasoningEffort::Auto, "auto"),
            (ReasoningEffort::None, "off"),
            (ReasoningEffort::Low, "low"),
            (ReasoningEffort::Medium, "medium"),
            (ReasoningEffort::High, "high"),
            (ReasoningEffort::XHigh, "xhigh"),
            (ReasoningEffort::Max, "max"),
        ] {
            assert_eq!(effort_name(expected), name);
        }
        let choice = ModelChoice::parse("gpt-x", Some("auto")).expect("auto is a choice");
        assert_eq!(choice.reasoning_effort, Some(ReasoningEffort::Auto));
        assert_eq!(
            ModelChoice::from_state(&choice.to_state()),
            Some(choice),
            "a kept auto choice reads back"
        );
        assert!(ModelChoice::parse("gpt-x", Some("off")).is_ok());
    }

    /// The host names no thinking `off`, the canonical value, in a running
    /// event and in the kept choice; a choice an older build kept as `none`
    /// reads back as `off`.
    #[test]
    fn no_thinking_is_named_off_and_a_kept_none_reads_as_off() {
        assert_eq!(effort_name(ReasoningEffort::None), "off");
        let off = ModelChoice::parse("gpt-x", Some("off")).expect("off is a choice");
        assert_eq!(off.to_state()["reasoning_effort"], "off");
        let kept = json!({"name": "gpt-x", "reasoning_effort": "none"});
        let read = ModelChoice::from_state(&kept).expect("a kept none reads");
        assert_eq!(read.reasoning_effort, Some(ReasoningEffort::None));
        assert_eq!(read.to_state()["reasoning_effort"], "off");
    }

    /// ADR-0050 decision 1a: a cloud agent's soul runs locally too, before
    /// its instructions, as in the cloud worker; one the app cannot read
    /// refuses the turn.
    #[test]
    fn a_cloud_agents_soul_goes_before_its_instructions() {
        let admitted = admit(
            &resolved(json!({
                "instructions": "Be brief.",
                "llm_settings": {"model_name": "gpt-x"},
                "soul": {"schema": "elitea.soul/v1", "display_name": "Mira"},
            })),
            &[],
        )
        .unwrap();
        assert_eq!(
            admitted.instructions,
            "## Persona\n\nYou are Mira.\n\nBe brief."
        );
        let refused = admit(
            &resolved(json!({
                "instructions": "Be brief.",
                "llm_settings": {"model_name": "gpt-x"},
                "soul": {"schema": "elitea.soul/v1", "tools": ["shell"]},
            })),
            &[],
        )
        .unwrap_err();
        assert_eq!(refused.code, "soul_invalid");
    }

    #[test]
    fn workspace_default_step_limit_is_1024() {
        let admit_meta = |meta: Value| {
            admit(
                &resolved(json!({
                    "instructions": "Be brief.",
                    "llm_settings": {"model_name": "gpt-x"},
                    "meta": meta,
                })),
                &[],
            )
            .unwrap()
        };
        // No `meta.step_limit`: a workspace turn runs 1024 steps, or the
        // workspace's own limit when its settings set one.
        let default = admit_meta(json!({}));
        assert_eq!(default.step_limit, 1024);
        assert_eq!(
            default.clone().with_workspace_step_limit(None).step_limit,
            1024
        );
        assert_eq!(
            default
                .clone()
                .with_workspace_step_limit(Some(StepLimit::Steps(150)))
                .step_limit,
            150
        );
        assert_eq!(
            default
                .clone()
                .with_workspace_step_limit(Some(StepLimit::Steps(5_000_000)))
                .step_limit,
            MAX_STEP_LIMIT
        );
        assert_eq!(
            default
                .with_workspace_step_limit(Some(StepLimit::Unlimited))
                .step_limit,
            UNLIMITED_STEPS
        );
        // The agent's own value is not read: not the cloud's stamped 25, not
        // a lower cap, not a higher one. The workspace's own setting decides.
        for meta in [
            json!({"step_limit": 25}),
            json!({"step_limit": 7}),
            json!({"step_limit": 1_000_000}),
            json!({"step_limit": "many"}),
        ] {
            assert_eq!(
                admit_meta(meta.clone()).step_limit,
                DEFAULT_STEP_LIMIT,
                "{meta}"
            );
            assert_eq!(
                admit_meta(meta)
                    .with_workspace_step_limit(Some(StepLimit::Steps(30)))
                    .step_limit,
                30
            );
        }
    }

    /// #1214: the edit tools follow the model family; the agent's
    /// `meta.edit_format` overrides it.
    #[test]
    fn the_edit_profile_follows_the_model_and_meta_edit_format() {
        let admit_with = |model: &str, meta: Value| {
            admit(
                &resolved(json!({
                    "llm_settings": {"model_name": model},
                    "meta": meta,
                })),
                &[],
            )
            .unwrap()
            .edit_profile
        };
        assert_eq!(admit_with("gpt-5", json!({})), EditProfile::Patch);
        assert_eq!(admit_with("gpt-5.1-codex", json!({})), EditProfile::Patch);
        assert_eq!(
            admit_with("claude-sonnet-4-5", json!({})),
            EditProfile::StrReplace
        );
        assert_eq!(
            admit_with("claude-sonnet-4-5", json!({"edit_format": "patch"})),
            EditProfile::Patch
        );
        assert_eq!(
            admit_with("gpt-5", json!({"edit_format": "str_replace"})),
            EditProfile::StrReplace
        );
        assert_eq!(
            admit_with("gpt-5", json!({"edit_format": "auto"})),
            EditProfile::Patch
        );
        assert_eq!(
            admit_with("gpt-5", json!({"edit_format": 3})),
            EditProfile::Patch
        );
    }

    #[test]
    fn an_ordinary_agent_is_admitted_with_one_tool_per_selected_tool() {
        let admitted = admit(
            &resolved(json!({
                "instructions": "Be brief.",
                "llm_settings": {"model_name": "gpt-x", "max_tokens": 512, "temperature": 0.2},
                "meta": {"step_limit": 7},
                "tools": [toolkit(false, &["search issue", "create_issue"])]
            })),
            &["read_file"],
        )
        .unwrap();
        assert_eq!(admitted.instructions, "Be brief.");
        assert_eq!(admitted.model.model_name, "gpt-x");
        assert_eq!(admitted.model.max_tokens, Some(512));
        // The agent's own limit is not read locally.
        assert_eq!(admitted.step_limit, DEFAULT_STEP_LIMIT);
        let names: Vec<_> = admitted
            .remote_tools
            .iter()
            .map(|t| t.exposed_name.as_str())
            .collect();
        assert_eq!(names, ["Jira_search_issue", "Jira_create_issue"]);
        assert_eq!(
            admitted.remote_tools[0].tool_name.as_deref(),
            Some("search issue")
        );
    }

    #[test]
    fn all_tools_is_one_generic_tool_and_an_empty_selection_is_none() {
        let all = admit(
            &resolved(json!({"llm_settings": {"model_name": "m"}, "tools": [toolkit(true, &[])]})),
            &[],
        )
        .unwrap();
        assert_eq!(all.remote_tools.len(), 1);
        assert_eq!(all.remote_tools[0].tool_name, None);
        assert_eq!(all.remote_tools[0].exposed_name, "Jira_call");
        let blocked = admit(
            &resolved(json!({"llm_settings": {"model_name": "m"}, "tools": [toolkit(false, &[])]})),
            &[],
        )
        .unwrap();
        assert!(blocked.remote_tools.is_empty());
    }

    #[test]
    fn refusals_name_what_cannot_run_locally() {
        let mut secret = resolved(json!({"llm_settings": {"model_name": "m"}, "tools": []}));
        secret.withheld_secrets = vec!["/instructions".into()];
        assert_eq!(admit(&secret, &[]).unwrap_err().code, "secrets_withheld");
        assert!(
            admit(&secret, &[])
                .unwrap_err()
                .message
                .contains("run it in the cloud")
        );
        let pipeline = resolved(json!({"agent_type": "pipeline", "tools": []}));
        assert_eq!(
            admit(&pipeline, &[]).unwrap_err().code,
            "pipeline_unsupported"
        );
        // A nested pipeline does not run from a workspace (#1239).
        let nested_pipeline = resolved(json!({
            "llm_settings": {"model_name": "m"},
            "tools": [{"kind": "application", "type": "application", "agent_type": "pipeline",
                       "application_id": guid_text(2), "application_version_id": guid_text(3)}]
        }));
        assert_eq!(
            admit(&nested_pipeline, &[]).unwrap_err().code,
            "nested_agents_unsupported"
        );
        let unresolved = resolved(json!({
            "llm_settings": {"model_name": "m"},
            "tools": [{"kind": "application", "type": "application", "application_id": guid_text(2)}]
        }));
        assert_eq!(
            admit(&unresolved, &[]).unwrap_err().code,
            "nested_agent_unresolved"
        );
        let old_platform = resolved(json!({
            "llm_settings": {"model_name": "m"},
            "tools": [{"kind": "platform_mcp", "type": "mcp_elitea_internal_applications",
                       "server_name": "mcp_elitea_internal_applications"}]
        }));
        assert_eq!(
            admit(&old_platform, &[]).unwrap_err().code,
            "platform_mcp_unsupported"
        );
        let no_model = resolved(json!({"tools": []}));
        assert_eq!(admit(&no_model, &[]).unwrap_err().code, "model_unresolved");
    }

    /// #1239 regression: before, any `application` tool refused the whole
    /// definition (`nested_agents_unsupported`); now each nested agent is a
    /// cloud child tool named after it, unique beside the local and remote
    /// tools.
    #[test]
    fn nested_agent_is_a_cloud_child_tool() {
        let admitted = admit(
            &resolved(json!({
                "llm_settings": {"model_name": "m"},
                "tools": [
                    toolkit(true, &[]),
                    {"kind": "application", "type": "application", "agent_type": "agent",
                     "name": "Jira call", "description": "Reads Jira.",
                     "application_id": guid_text(2), "application_version_id": guid_text(3)},
                    {"kind": "application", "type": "application",
                     "name": "read_file", "application_id": guid_text(4), "application_version_id": guid_text(5)}
                ]
            })),
            &["read_file"],
        )
        .unwrap();
        assert_eq!(admitted.remote_tools[0].exposed_name, "Jira_call");
        let children: Vec<_> = admitted
            .child_agents
            .iter()
            .map(|c| (c.exposed_name.as_str(), c.application_id, c.version_id))
            .collect();
        assert_eq!(
            children,
            [
                ("Jira_call_2", guid(2), guid(3)),
                ("read_file_2", guid(4), guid(5))
            ]
        );
        assert_eq!(admitted.child_agents[0].name, "Jira call");
        assert_eq!(admitted.child_agents[0].description, "Reads Jira.");
    }

    /// A toolkit reference that holds an old number cannot run (ADR-0068): the turn is refused
    /// before it opens, never sent with a number.
    #[test]
    fn a_toolkit_reference_with_an_old_number_is_refused() {
        for old in [json!(3), json!("3"), json!(0)] {
            let error = admit(
                &resolved(json!({
                    "llm_settings": {"model_name": "m"},
                    "tools": [{
                        "kind": "remote_toolkit", "type": "jira", "toolkit_name": "Jira",
                        "all_tools": true, "selected_tools": [],
                        "toolkit_ref": {"toolkit_id": old, "project_id": guid_text(1), "ref": "tkr1_0123456789abcdef0123456789abcdef"}
                    }]
                })),
                &[],
            )
            .unwrap_err();
            assert_eq!(error.code, "toolkit_ref_missing", "{old}");
        }
    }

    #[test]
    fn a_platform_mcp_server_with_a_ref_is_one_generic_remote_tool() {
        let admitted = admit(
            &resolved(json!({
                "llm_settings": {"model_name": "m"},
                "tools": [{
                    "kind": "platform_mcp", "type": "mcp_elitea_internal_applications",
                    "server_name": "mcp_elitea_internal_applications",
                    "name": "Elitea Applications", "toolkit_name": "Elitea Applications",
                    "selected_tools": [], "all_tools": true,
                    "toolkit_ref": {"toolkit_id": null, "project_id": guid_text(1), "ref": "tkr1_0123456789abcdef0123456789abcdef"}
                }]
            })),
            &[],
        )
        .unwrap();
        assert_eq!(admitted.remote_tools.len(), 1);
        let spec = &admitted.remote_tools[0];
        assert_eq!(spec.toolkit_id, None);
        assert_eq!(spec.tool_name, None);
        assert_eq!(spec.exposed_name, "Elitea_Applications_call");
    }

    /// A platform server names its tools (client contract 1.16): the
    /// generic tool carries them; a server whose guardrails blocked some
    /// lists the rest, one tool each, with its own description.
    #[test]
    fn a_platform_mcp_servers_tools_reach_the_model() {
        let server = |all_tools: bool, selected: Value| {
            resolved(json!({
                "llm_settings": {"model_name": "m"},
                "tools": [{
                    "kind": "platform_mcp", "type": "mcp_elitea_internal_applications",
                    "server_name": "mcp_elitea_internal_applications", "toolkit_name": "Elitea Applications",
                    "selected_tools": selected, "all_tools": all_tools,
                    "tools": [
                        {"name": "get_elitea_core_applications", "description": "List the project's agents."},
                        {"name": "post_elitea_core_applications", "description": ""},
                        {"name": "get_elitea_core_applications", "description": "a duplicate"},
                        {"description": "no name"}
                    ],
                    "toolkit_ref": {"toolkit_id": null, "project_id": guid_text(1), "ref": "tkr1_0123456789abcdef0123456789abcdef"}
                }]
            }))
        };
        let generic = admit(&server(true, json!([])), &[]).unwrap();
        let spec = &generic.remote_tools[0];
        assert_eq!(spec.tool_name, None);
        let names: Vec<&str> = spec.tools.iter().map(|t| t.name.as_str()).collect();
        assert_eq!(
            names,
            [
                "get_elitea_core_applications",
                "post_elitea_core_applications"
            ]
        );
        assert_eq!(spec.tools[0].description, "List the project's agents.");

        let listed = admit(&server(false, json!(["get_elitea_core_applications"])), &[]).unwrap();
        assert_eq!(listed.remote_tools.len(), 1);
        let spec = &listed.remote_tools[0];
        assert_eq!(
            spec.tool_name.as_deref(),
            Some("get_elitea_core_applications")
        );
        assert_eq!(spec.description, "List the project's agents.");
        assert!(spec.tools.is_empty());
    }

    #[test]
    fn tool_names_are_sanitised_unique_and_avoid_local_names() {
        let mut specs = vec![
            RemoteToolSpec {
                exposed_name: String::new(),
                toolkit_id: Some(guid(1)),
                toolkit_ref: String::new(),
                toolkit_name: "read".into(),
                toolkit_type: String::new(),
                description: String::new(),
                tool_name: Some("file".into()),
                tools: Vec::new(),
            };
            2
        ];
        name_tools(&mut specs, &["read_file"]);
        assert_eq!(specs[0].exposed_name, "read_file_2");
        assert_eq!(specs[1].exposed_name, "read_file_3");
        assert_eq!(sanitize(&"x".repeat(80)).len(), 64);
        // The local MCP namespace stays the person's servers' (#1230).
        specs[0].toolkit_name = "mcp_".into();
        specs[0].tool_name = Some("_x".into());
        name_tools(&mut specs[..1], &[]);
        assert_eq!(specs[0].exposed_name, "remote_mcp___x");
    }
}
