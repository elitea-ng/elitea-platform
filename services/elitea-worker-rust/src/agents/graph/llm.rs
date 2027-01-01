//! Strict stored-pipeline `llm` node contract and state projection.
//!
//! The Python node combines prompt mapping, an agentic tool loop, provider
//! compatibility repairs and graph-state projection in one object. Rust keeps
//! the same business boundary but gives the actual model/tool execution to a
//! native ADK `LlmAgent`. This module remains authority-free: the complete YAML,
//! selected toolkit aliases and structured result schema are admitted before a
//! PAT, model or toolkit client can exist.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::atomic::{AtomicBool, AtomicU8, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use adk_rust::futures::{StreamExt as _, stream};
use adk_rust::graph::{GraphError, Node, NodeContext, NodeOutput, State};
use adk_rust::{
    AdkError, Agent, Content, FinishReason, InvocationContext, Llm, LlmRequest, LlmResponse,
    LlmResponseStream, Part, ReadonlyContext, RunConfig, SchemaAdapter, Tool,
    ToolConfirmationDecision, ToolContext, Toolset, tool_call_fingerprint,
};
use async_trait::async_trait;
use elitea_agent_runtime::graph::llm_failure::classify_adk_error;
use elitea_agent_runtime::graph::node_recovery::{
    NodeAttemptLedger, NodeAttemptPhase, NodeFailure, NodeFailureClass, NodeRecoveryPolicy,
    RecoveryDecision, ReplaySafety, StopReason,
};
use elitea_agent_runtime::graph::node_settings::{EXECUTED_ONCE_KEY, OnNodeError, executed_once};
use ring::digest;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};
use thiserror::Error;
use tracing::Instrument as _;

use super::compiler::{AdmittedNodeSettings, PIPELINE_YAML_BUDGET};
use super::model_prompt::{
    ModelContent, ModelText, PromptOrigins, PromptView, frozen_model_input, thawed_model_input,
};
use super::node_recovery_runtime::{
    NodeAttemptAuthority, NodeAttemptBody, NodeAttemptReportedFailure, NodeRecoveryClock,
    NodeRecoveryFactory, RecoverableNode,
};
use super::node_settings_runtime::{
    fill_neutral_outputs, llm_failure_fault, mark_node_executed_once, settle_node_failure,
};
use super::yaml::{valid_graph_id, valid_output_key};
use super::{PIPELINE_NODE_EVENT_SCOPE_STATE_KEY, PipelineNodeEventScope, PipelineNodeEventSender};
use crate::agents::direct_hitl::blocked_tool_result;
use crate::agents::events::mask_sensitive_arguments;
use crate::agents::internal_tools::{
    ASK_USER_ANSWER_ACTION, ASK_USER_GUARDRAIL_TYPE, ASK_USER_TOOL_NAME, AskUserRequest,
};
use crate::bounded_yaml;
use crate::toolkits::{
    DelegatedAuthorizationRequirement, SensitiveToolPolicy, delegated_authorization_declined_result,
};

const MAX_NODE_YAML_BYTES: usize = 64 * 1024;
const MAX_MAPPING_ENTRIES: usize = 16;
const MAX_NODE_VARIABLES: usize = 64;
const MAX_TOOLKITS: usize = 64;
const MAX_TOOLS_PER_TOOLKIT: usize = 256;
const MAX_MAPPING_TEXT_BYTES: usize = 64 * 1024;
const MAX_TOOL_TIMEOUT_SECONDS: u64 = 900;
const DEFAULT_TOOL_TIMEOUT_SECONDS: u64 = 900;
const CONFIG_DIGEST_DOMAIN: &[u8] = b"elitea.graph.llm.config.v1\0";
const MAX_RENDERED_INPUT_BYTES: usize = 64 * 1024;
const MAX_LLM_REPLAY_BYTES: usize = 512 * 1024;
const MAX_LLM_REPLAY_CONTENTS: usize = 1_024;
const MAX_LLM_REPLAY_DECISIONS: usize = 16;
const MAX_CONFIRMATION_IDENTITY_BYTES: usize = 512;
const MAX_CONFIRMATION_MESSAGE_BYTES: usize = 16 * 1024;
const LLM_TOOL_CONFIRMATION_SCHEMA: &str = "elitea.graph.tool-confirmation.v1";
const LLM_TOOL_REPLAY_SCHEMA: &str = "elitea.graph.llm-tool-replay.v1";
const LLM_INPUT_DIGEST_DOMAIN: &[u8] = b"elitea.graph.llm.input.v1\0";
const LLM_REPLAY_STATE_DIGEST_DOMAIN: &[u8] = b"elitea.graph.llm.replay-state.v1\0";
pub(crate) const LLM_TOOL_RESUME_STATE_KEY: &str = "__elitea_llm_tool_resume_v1";

/// A pipeline sensitive tool pause's data with the approval policy rule
/// (ADR-0041 decision 5). Only a policy rule and the discovery floor are
/// written: a worker from an earlier release reads the data strictly, a
/// policy rule only exists once an administrator saved the section after the
/// workers run this release, and only a worker that knows the floor takes a
/// run under it. The projection reads an absent rule as the platform rule.
pub(super) fn with_policy_approval_rule(
    mut data: Value,
    rule: elitea_agent_runtime::approval_policy::ApprovalRule,
) -> Value {
    if matches!(
        rule,
        elitea_agent_runtime::approval_policy::ApprovalRule::Policy { .. }
            | elitea_agent_runtime::approval_policy::ApprovalRule::DiscoveryFloor { .. }
    ) && let Value::Object(object) = &mut data
    {
        object.insert("approval_rule".to_owned(), rule.to_json());
    }
    data
}
/// A fixed Parallel LLM branch's input mapping, evaluated once against the
/// parent state when the branch is frozen (the branch never re-reads it).
pub(crate) const PARALLEL_LLM_INPUTS_STATE_KEY: &str = "__elitea_parallel_llm_inputs_v1";
static LLM_INVOCATION_SEQUENCE: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(1);

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
struct RawLlmNodeDefinition {
    id: String,
    #[serde(rename = "type")]
    node_type: String,
    #[serde(default)]
    input_mapping: BTreeMap<String, RawInputMapping>,
    #[serde(default)]
    input: Vec<String>,
    #[serde(default)]
    output: Vec<String>,
    #[serde(default)]
    tool_names: BTreeMap<String, Vec<String>>,
    #[serde(default)]
    structured_output: bool,
    /// The node's output contract (ADR-0043 decision 2). A worker of an
    /// earlier release refuses the unknown field, so a contract is never
    /// silently ignored.
    #[serde(default)]
    output_contract: Option<Value>,
    #[serde(default = "default_tool_timeout")]
    tool_execution_timeout: u64,
    #[serde(default)]
    transition: Option<String>,
}

const fn default_tool_timeout() -> u64 {
    DEFAULT_TOOL_TIMEOUT_SECONDS
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
struct RawInputMapping {
    #[serde(rename = "type")]
    kind: String,
    value: Value,
}

/// One UI input-mapping expression evaluated against the current graph state.
#[derive(Clone)]
pub(super) enum LlmInputMapping {
    Fixed(Value),
    Variable(String),
    Template(String),
}

/// Exact toolkit alias and concrete tool names selected on one LLM node.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct LlmToolkitSelection {
    alias: String,
    tools: Vec<String>,
}

impl LlmToolkitSelection {
    pub(crate) fn alias(&self) -> &str {
        &self.alias
    }

    pub(crate) fn tools(&self) -> &[String] {
        &self.tools
    }
}

/// Authority-free definition of one native ADK `LlmAgent` graph node.
#[derive(Clone)]
pub(crate) struct LlmNodeDefinition {
    id: String,
    input_mapping: BTreeMap<String, LlmInputMapping>,
    input: Vec<String>,
    output: Vec<String>,
    tool_selections: Vec<LlmToolkitSelection>,
    structured_output: bool,
    output_contract: Option<Arc<elitea_agent_runtime::output_contract::OutputContract>>,
    /// The stored contract, for the configuration digest.
    output_contract_source: Option<Value>,
    tool_execution_timeout: u64,
    transition: Option<String>,
    /// How each state value reaches this node's prompt: set from the
    /// pipeline definition once its nodes are parsed (ADR-0058 E1.16). The
    /// default treats every key but the turn as untrusted.
    prompt_origins: Arc<PromptOrigins>,
}

impl LlmNodeDefinition {
    #[cfg(test)]
    pub(super) fn prompt_origins(&self) -> &PromptOrigins {
        &self.prompt_origins
    }

    /// The pipeline's prompt origins (which node kinds write which key).
    pub(super) fn set_prompt_origins(&mut self, origins: Arc<PromptOrigins>) {
        self.prompt_origins = origins;
    }

    pub(super) fn resolve_legacy_toolkit_aliases(&mut self, aliases: &BTreeMap<String, String>) {
        for selection in &mut self.tool_selections {
            if let Some(canonical) = aliases.get(&selection.alias) {
                selection.alias.clone_from(canonical);
            }
        }
    }

    pub(super) fn from_yaml(yaml: &str) -> Result<Self, LlmConfigurationError> {
        if yaml.is_empty() || yaml.len() > MAX_NODE_YAML_BYTES {
            return Err(LlmConfigurationError::ResourceExhausted);
        }
        let raw = bounded_yaml::from_str_as_yaml_error::<RawLlmNodeDefinition>(
            yaml,
            PIPELINE_YAML_BUDGET,
        )
        .map_err(|source| LlmConfigurationError::MalformedYaml { source })?;
        Self::from_raw(raw)
    }

    fn from_raw(mut raw: RawLlmNodeDefinition) -> Result<Self, LlmConfigurationError> {
        if raw.node_type != "llm" {
            return Err(LlmConfigurationError::Invalid("the node type must be llm"));
        }
        if !valid_graph_id(&raw.id) {
            return Err(LlmConfigurationError::Invalid(
                "the LLM node ID is malformed",
            ));
        }
        if raw.input_mapping.len() > MAX_MAPPING_ENTRIES
            || raw.input.len() > MAX_NODE_VARIABLES
            || raw.output.len() > MAX_NODE_VARIABLES
            || raw.tool_names.len() > MAX_TOOLKITS
        {
            return Err(LlmConfigurationError::ResourceExhausted);
        }
        if raw.input.is_empty() {
            raw.input.push("messages".to_owned());
        }
        for key in raw.input.iter().chain(&raw.output) {
            if !valid_output_key(key) {
                return Err(LlmConfigurationError::Invalid(
                    "an LLM node state variable is malformed",
                ));
            }
        }
        validate_unique(&raw.input)?;
        validate_unique(&raw.output)?;
        if raw
            .output
            .iter()
            .filter(|key| key.as_str() != "messages")
            .count()
            > if raw.structured_output {
                MAX_NODE_VARIABLES
            } else {
                1
            }
        {
            return Err(LlmConfigurationError::Invalid(
                "a non-structured LLM node may write only one data output",
            ));
        }
        if raw.structured_output && raw.output.iter().all(|key| key == "messages") {
            return Err(LlmConfigurationError::Invalid(
                "a structured LLM node must declare a data output",
            ));
        }
        if raw.tool_execution_timeout == 0 || raw.tool_execution_timeout > MAX_TOOL_TIMEOUT_SECONDS
        {
            return Err(LlmConfigurationError::Invalid(
                "the LLM tool timeout is outside its approved range",
            ));
        }
        if raw
            .transition
            .as_deref()
            .is_some_and(|target| target != "END" && !valid_graph_id(target))
        {
            return Err(LlmConfigurationError::Invalid(
                "the LLM node transition is malformed",
            ));
        }

        let output_contract = elitea_agent_runtime::output_contract::OutputContract::from_value(
            raw.output_contract.as_ref(),
        )
        .map_err(|_| LlmConfigurationError::Invalid("the LLM node output contract is invalid"))?
        .map(Arc::new);
        if output_contract.is_some() && raw.structured_output {
            return Err(LlmConfigurationError::Invalid(
                "a structured LLM node cannot also have an output contract",
            ));
        }
        let input_mapping = validate_input_mapping(raw.input_mapping)?;
        let tool_selections = validate_tool_selections(raw.tool_names)?;
        Ok(Self {
            output_contract,
            output_contract_source: raw.output_contract.filter(|value| !value.is_null()),
            id: raw.id,
            input_mapping,
            input: raw.input,
            output: raw.output,
            tool_selections,
            structured_output: raw.structured_output,
            tool_execution_timeout: raw.tool_execution_timeout,
            transition: raw.transition,
            prompt_origins: Arc::default(),
        })
    }

    pub(crate) fn id(&self) -> &str {
        &self.id
    }

    pub(super) fn input_keys(&self) -> &[String] {
        &self.input
    }

    pub(super) fn output_keys(&self) -> &[String] {
        &self.output
    }

    pub(super) fn transition(&self) -> Option<&str> {
        self.transition.as_deref()
    }

    pub(super) fn input_mapping(&self) -> &BTreeMap<String, LlmInputMapping> {
        &self.input_mapping
    }

    /// The state keys this node's `variable` mappings read.
    pub(super) fn mapped_variables(&self) -> impl Iterator<Item = &str> {
        self.input_mapping
            .values()
            .filter_map(|mapping| match mapping {
                LlmInputMapping::Variable(key) => Some(key.as_str()),
                _ => None,
            })
    }

    /// The placeholder keys this node's `fstring` mappings look up, by the
    /// renderer's own rules (`render_fstring`).
    pub(super) fn template_keys(&self) -> impl Iterator<Item = &str> {
        self.input_mapping
            .values()
            .filter_map(|mapping| match mapping {
                LlmInputMapping::Template(template) => Some(fstring_keys(template)),
                _ => None,
            })
            .flatten()
    }

    pub(crate) fn tool_selections(&self) -> &[LlmToolkitSelection] {
        &self.tool_selections
    }

    pub(super) const fn structured_output(&self) -> bool {
        self.structured_output
    }

    /// The node's output contract (ADR-0043 decision 2).
    pub(crate) fn output_contract(
        &self,
    ) -> Option<&Arc<elitea_agent_runtime::output_contract::OutputContract>> {
        self.output_contract.as_ref()
    }

    pub(crate) const fn tool_execution_timeout(&self) -> u64 {
        self.tool_execution_timeout
    }

    /// Minimal no-tool definition used by the model-backed Decision node.
    ///
    /// The invocation still passes through the same claim-bound model factory;
    /// only the node-specific prompt and route projection live elsewhere.
    pub(super) fn for_decision(id: &str) -> Self {
        Self {
            id: id.to_owned(),
            input_mapping: BTreeMap::new(),
            input: Vec::new(),
            output: Vec::new(),
            tool_selections: Vec::new(),
            structured_output: false,
            output_contract: None,
            output_contract_source: None,
            tool_execution_timeout: DEFAULT_TOOL_TIMEOUT_SECONDS,
            transition: None,
            prompt_origins: Arc::default(),
        }
    }

    /// Build the exact JSON Schema ADK validates before graph-state projection.
    pub(crate) fn output_schema(
        &self,
        state_types: &BTreeMap<String, String>,
    ) -> Result<Option<Value>, LlmConfigurationError> {
        if !self.structured_output {
            return Ok(None);
        }
        let mut properties = Map::new();
        let mut required = Vec::new();
        for key in self.output.iter().filter(|key| key.as_str() != "messages") {
            let kind = state_types.get(key).ok_or(LlmConfigurationError::Invalid(
                "an LLM output is not declared in pipeline state",
            ))?;
            properties.insert(key.clone(), state_type_schema(kind)?);
            required.push(Value::String(key.clone()));
        }
        Ok(Some(json!({
            "type": "object",
            "properties": properties,
            "required": required,
            "additionalProperties": false
        })))
    }

    /// Project the final ADK response into the Python-compatible graph shape.
    ///
    /// Messages are always retained. Structured JSON fields are matched to
    /// their declared state keys; a non-structured response is copied to the
    /// first non-message output, matching the active SDK behavior.
    pub(super) fn project_response(
        &self,
        text: &str,
        state_types: &BTreeMap<String, String>,
    ) -> Result<BTreeMap<String, Value>, LlmExecutionError> {
        if text.len() > MAX_NODE_YAML_BYTES {
            return Err(LlmExecutionError::ResourceExhausted);
        }
        let mut updates = BTreeMap::new();
        updates.insert(
            "messages".to_owned(),
            json!([{"role": "assistant", "content": text}]),
        );
        let outputs = self.output.iter().filter(|key| key.as_str() != "messages");
        if self.structured_output {
            let object = serde_json::from_str::<Value>(text)
                .ok()
                .and_then(|value| value.as_object().cloned())
                .ok_or(LlmExecutionError::InvalidStructuredOutput)?;
            let expected = self
                .output
                .iter()
                .filter(|key| key.as_str() != "messages")
                .collect::<BTreeSet<_>>();
            if object.len() != expected.len() || object.keys().any(|key| !expected.contains(key)) {
                return Err(LlmExecutionError::InvalidStructuredOutput);
            }
            for key in outputs {
                let value = object
                    .get(key)
                    .cloned()
                    .ok_or(LlmExecutionError::InvalidStructuredOutput)?;
                let kind = state_types
                    .get(key)
                    .ok_or(LlmExecutionError::InvalidStructuredOutput)?;
                if !state_value_matches(kind, &value) {
                    return Err(LlmExecutionError::InvalidStructuredOutput);
                }
                updates.insert(key.clone(), value);
            }
        } else if let Some(key) = outputs.into_iter().next() {
            updates.insert(key.clone(), Value::String(text.to_owned()));
        }
        Ok(updates)
    }

    /// The node's prompt, built at the model-prompt boundary
    /// ([`super::model_prompt`]): the person's text neutralised, every node
    /// output in its envelope.
    fn map_execution_input(&self, state: &State) -> Result<LlmExecutionInput, LlmExecutionError> {
        let view = PromptView::new(state, &self.prompt_origins);
        if let Some(mapping) = self.input_mapping.get("messages") {
            let mut contents = Self::mapped_messages(&view, mapping)?;
            let task = contents
                .pop()
                .filter(|content| content.role() == "user")
                .ok_or(LlmExecutionError::InvalidInputMapping)?;
            return Ok(LlmExecutionInput {
                system: ModelText::default(),
                task,
                history: contents,
            });
        }
        let text = |key: &str| -> Result<ModelText, LlmExecutionError> {
            match self.input_mapping.get(key) {
                None => Ok(ModelText::default()),
                Some(LlmInputMapping::Fixed(value)) => ModelText::author(value),
                Some(LlmInputMapping::Variable(source)) => view.value(source),
                Some(LlmInputMapping::Template(template)) => view.template(template),
            }
        };
        let system = text("system")?;
        let task = text("task")?;
        let history = self
            .input_mapping
            .get("chat_history")
            .map(|mapping| Self::mapped_messages(&view, mapping))
            .transpose()?
            .unwrap_or_default();
        if task.is_empty()
            && history
                .last()
                .is_none_or(|content| content.role() != "tool")
        {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        Ok(LlmExecutionInput {
            system,
            task: ModelContent::text("user", task),
            history,
        })
    }

    /// A `messages` or `chat_history` mapping as model contents. A template
    /// renders text, never a list, so it is refused as before.
    fn mapped_messages(
        view: &PromptView<'_>,
        mapping: &LlmInputMapping,
    ) -> Result<Vec<ModelContent>, LlmExecutionError> {
        match mapping {
            LlmInputMapping::Fixed(value) => view.fixed_messages(value),
            LlmInputMapping::Variable(source) => view.messages(source),
            LlmInputMapping::Template(_) => Err(LlmExecutionError::InvalidInputMapping),
        }
    }

    /// Freeze a fixed Parallel LLM branch: its prompt, built now against the
    /// parent state, and the declared input keys it reads.
    pub(super) fn freeze_parallel_input(&self, parent: &State) -> Result<State, GraphError> {
        super::parallel::validate_input_state(parent)?;
        let failure = || node_failure(self.id());
        let input = self
            .map_execution_input(parent)
            .map_err(|error| match error {
                LlmExecutionError::PromptTooLarge { .. } => GraphError::NodeExecutionFailed {
                    node: self.id().to_owned(),
                    message: format!(
                        "graph.parallel.resource_exhausted: LLM branch \"{}\": {error}",
                        self.id()
                    ),
                },
                _ => failure(),
            })?;
        let frozen = frozen_model_input(&input.system, &input.task, &input.history);
        // PM-3: the bound keeps its typed code and names the branch.
        super::parallel::ensure_bounded_json(&frozen, MAX_LLM_REPLAY_BYTES, "input").map_err(
            |error| match error {
                GraphError::NodeExecutionFailed { message, .. }
                    if super::parallel::is_parallel_resource_exhausted(&message) =>
                {
                    GraphError::NodeExecutionFailed {
                        node: self.id().to_owned(),
                        message: format!(
                            "graph.parallel.resource_exhausted: the mapped input of LLM branch \"{}\" exceeds its 512 KiB bound; shorten the mapped input",
                            self.id()
                        ),
                    }
                }
                _ => failure(),
            },
        )?;
        let mut state = self
            .input
            .iter()
            .filter(|key| {
                key.as_str() != elitea_agent_runtime::graph::node_settings::NODE_ERRORS_KEY
            })
            .filter_map(|key| parent.get(key).map(|value| (key.clone(), value.clone())))
            .collect::<State>();
        state.insert(PARALLEL_LLM_INPUTS_STATE_KEY.to_owned(), frozen);
        Ok(state)
    }

    /// The prompt a fixed Parallel LLM branch was frozen with. A branch frozen
    /// before the model-prompt boundary holds its mapped values: their texts
    /// are neutralised.
    fn frozen_execution_input(state: &State) -> Result<LlmExecutionInput, LlmExecutionError> {
        let raw = state
            .get(PARALLEL_LLM_INPUTS_STATE_KEY)
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        if let Some(thawed) = thawed_model_input(raw) {
            let (system, task, history) = thawed?;
            return Ok(LlmExecutionInput {
                system,
                task,
                history,
            });
        }
        Ok(Self::frozen_legacy_input(state)?.into_model())
    }

    /// The prompt as a worker before the model-prompt boundary built it
    /// (byte for byte), for one use only: matching the input digest of a tool
    /// confirmation that paused before the upgrade. It never reaches a model.
    fn legacy_input(&self, state: &State) -> Result<LegacyLlmInput, LlmExecutionError> {
        Self::legacy_execution_input(&self.legacy_mapped_values(state)?)
    }

    /// The legacy prompt of a fixed Parallel LLM branch frozen before the
    /// boundary; `None` for a branch frozen after it.
    fn frozen_legacy_input(state: &State) -> Result<LegacyLlmInput, LlmExecutionError> {
        let mapped = state
            .get(PARALLEL_LLM_INPUTS_STATE_KEY)
            .cloned()
            .and_then(|value| serde_json::from_value::<BTreeMap<String, Value>>(value).ok())
            .filter(|mapped| mapped.len() <= MAX_MAPPING_ENTRIES)
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        Self::legacy_execution_input(&mapped)
    }

    fn legacy_mapped_values(
        &self,
        state: &State,
    ) -> Result<BTreeMap<String, Value>, LlmExecutionError> {
        let mut mapped = BTreeMap::new();
        for (key, mapping) in &self.input_mapping {
            let value = match mapping {
                LlmInputMapping::Fixed(value) => value.clone(),
                LlmInputMapping::Variable(source) => state
                    .get(source)
                    .cloned()
                    .unwrap_or(Value::String(String::new())),
                LlmInputMapping::Template(template) => {
                    Value::String(render_fstring(template, state)?)
                }
            };
            mapped.insert(key.clone(), value);
        }
        Ok(mapped)
    }

    fn legacy_execution_input(
        mapped: &BTreeMap<String, Value>,
    ) -> Result<LegacyLlmInput, LlmExecutionError> {
        if let Some(messages) = mapped.get("messages") {
            let mut contents = parse_messages(messages)?;
            let task = contents
                .pop()
                .filter(|content| content.role == "user")
                .ok_or(LlmExecutionError::InvalidInputMapping)?;
            return Ok(LegacyLlmInput {
                system: String::new(),
                task,
                history: contents,
            });
        }

        let system = mapped
            .get("system")
            .map(value_as_bounded_text)
            .transpose()?
            .unwrap_or_default();
        let task_text = mapped
            .get("task")
            .map(value_as_bounded_text)
            .transpose()?
            .unwrap_or_default();
        let history = mapped
            .get("chat_history")
            .map(parse_messages)
            .transpose()?
            .unwrap_or_default();
        if task_text.is_empty() && history.last().is_none_or(|content| content.role != "tool") {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        Ok(LegacyLlmInput {
            system,
            task: Content::new("user").with_text(task_text),
            history,
        })
    }

    pub(super) fn config_digest(&self) -> [u8; 32] {
        let mut context = digest::Context::new(&digest::SHA256);
        context.update(CONFIG_DIGEST_DOMAIN);
        digest_field(&mut context, self.id.as_bytes());
        for (key, mapping) in &self.input_mapping {
            digest_field(&mut context, key.as_bytes());
            match mapping {
                LlmInputMapping::Fixed(value) => {
                    digest_field(&mut context, b"fixed");
                    digest_field(&mut context, &serde_json::to_vec(value).unwrap_or_default());
                }
                LlmInputMapping::Variable(value) => {
                    digest_field(&mut context, b"variable");
                    digest_field(&mut context, value.as_bytes());
                }
                LlmInputMapping::Template(value) => {
                    digest_field(&mut context, b"fstring");
                    digest_field(&mut context, value.as_bytes());
                }
            }
        }
        for key in &self.input {
            digest_field(&mut context, key.as_bytes());
        }
        for key in &self.output {
            digest_field(&mut context, key.as_bytes());
        }
        for selection in &self.tool_selections {
            digest_field(&mut context, selection.alias.as_bytes());
            for tool in &selection.tools {
                digest_field(&mut context, tool.as_bytes());
            }
        }
        digest_field(&mut context, &[u8::from(self.structured_output)]);
        // Only a node with a contract adds a field, so the digest of every
        // node without one stays what an earlier release computed.
        if let Some(contract) = &self.output_contract_source {
            digest_field(&mut context, b"output_contract");
            digest_field(
                &mut context,
                &elitea_agent_runtime::canonical::to_vec(contract).unwrap_or_default(),
            );
        }
        digest_field(&mut context, &self.tool_execution_timeout.to_be_bytes());
        digest_field(
            &mut context,
            self.transition.as_deref().unwrap_or_default().as_bytes(),
        );
        copy_digest(context.finish().as_ref())
    }

    fn digest_label(&self) -> String {
        format!("sha256:{}", hex(&self.config_digest()))
    }
}

/// Prompt material passed to an invocation-owned ADK `LlmAgent`. Every text
/// in it was built at the model-prompt boundary ([`super::model_prompt`]):
/// nothing else can construct its parts.
pub(crate) struct LlmExecutionInput {
    system: ModelText,
    task: ModelContent,
    history: Vec<ModelContent>,
}

/// The digest of a prompt: the same bytes for the same prompt, whichever
/// form holds it, so a prompt the boundary leaves unchanged keeps the digest
/// an earlier release computed.
fn input_digest_label<S: Serialize, C: Serialize>(
    system: &S,
    task: &C,
    history: &[C],
) -> Result<String, LlmExecutionError> {
    let encoded = serde_json::to_vec(&(system, task, history))
        .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
    if encoded.len() > MAX_LLM_REPLAY_BYTES {
        return Err(LlmExecutionError::ResourceExhausted);
    }
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(LLM_INPUT_DIGEST_DOMAIN);
    digest_field(&mut context, &encoded);
    Ok(format!("sha256:{}", hex(context.finish().as_ref())))
}

impl LlmExecutionInput {
    pub(crate) fn system(&self) -> &str {
        self.system.as_str()
    }

    fn digest_label(&self) -> Result<String, LlmExecutionError> {
        input_digest_label(&self.system, &self.task, &self.history)
    }

    fn initial_model_transcript(&self) -> Vec<ModelContent> {
        let mut transcript = self.history.clone();
        transcript.push(self.task.clone());
        transcript
    }

    fn initial_transcript(&self) -> Vec<Content> {
        self.initial_model_transcript()
            .into_iter()
            .map(ModelContent::into_content)
            .collect()
    }

    /// The task text and each history content's text (tests).
    #[cfg(test)]
    pub(super) fn texts(&self) -> (String, Vec<String>) {
        let text = |content: &ModelContent| {
            content
                .content()
                .parts
                .iter()
                .filter_map(Part::text)
                .collect::<String>()
        };
        (text(&self.task), self.history.iter().map(text).collect())
    }

    pub(super) fn for_decision(history: Vec<ModelContent>, prompt: ModelText) -> Self {
        Self {
            system: ModelText::default(),
            task: ModelContent::text("user", prompt),
            history,
        }
    }
}

/// An LLM node's prompt as a worker before the model-prompt boundary built
/// it. Only its digest is used (a confirmation paused before the upgrade),
/// or its texts neutralised ([`Self::into_model`]): it never reaches a model
/// as it is.
struct LegacyLlmInput {
    system: String,
    task: Content,
    history: Vec<Content>,
}

impl LegacyLlmInput {
    fn digest_label(&self) -> Result<String, LlmExecutionError> {
        input_digest_label(&self.system, &self.task, &self.history)
    }

    /// The number of contents its transcript started with.
    fn transcript_len(&self) -> usize {
        self.history.len() + 1
    }

    fn into_model(self) -> LlmExecutionInput {
        LlmExecutionInput {
            system: ModelText::plain(&self.system),
            task: ModelContent::neutralized(self.task),
            history: self
                .history
                .into_iter()
                .map(ModelContent::neutralized)
                .collect(),
        }
    }
}

#[derive(Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct PipelineLlmReplayDecision {
    tool_name: String,
    arguments: Value,
    fingerprint: String,
    /// Authorization approval rematerializes the real tool and replays the
    /// call without pre-approving a separate sensitive-tool confirmation.
    #[serde(default)]
    defer_confirmation: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    blocked_result: Option<Value>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    authorization: Option<DelegatedAuthorizationRequirement>,
}

/// Private, checkpoint-bound continuation state for one native LLM-node tool turn.
///
/// The browser receives only the masked confirmation card. Raw arguments and the
/// exact ADK transcript remain inside the `PostgreSQL` graph/session boundary so a
/// continuation can replay the provider's original function-call IDs without a
/// second planning call.
#[derive(Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PipelineLlmReplayEnvelope {
    schema_revision: String,
    node_name: String,
    definition_digest: String,
    input_digest: String,
    predecessor_digest: String,
    history_before_pending: Vec<Content>,
    pending_content: Content,
    decisions: BTreeMap<String, PipelineLlmReplayDecision>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    declined_authorizations: Vec<DelegatedAuthorizationRequirement>,
    #[serde(default, skip_serializing_if = "std::collections::HashMap::is_empty")]
    instruction_state: std::collections::HashMap<String, Value>,
    /// Set (never stored) when this replay matched the prompt a worker
    /// before the model-prompt boundary built: the number of transcript
    /// contents that prompt held, which the replay takes from the prompt
    /// built now instead.
    #[serde(skip)]
    legacy_prefix: Option<usize>,
}

impl PipelineLlmReplayEnvelope {
    fn new(
        definition: &LlmNodeDefinition,
        input_digest: String,
        predecessor: Option<&Value>,
        history_before_pending: Vec<Content>,
        pending_content: Content,
        prior: Option<&Self>,
    ) -> Result<Self, LlmExecutionError> {
        let decisions = prior
            .filter(|prior| same_content(&prior.pending_content, &pending_content))
            .map_or_else(BTreeMap::new, |prior| prior.decisions.clone());
        let envelope = Self {
            instruction_state: prior.map_or_else(std::collections::HashMap::new, |prior| {
                prior.instruction_state.clone()
            }),
            schema_revision: LLM_TOOL_REPLAY_SCHEMA.to_owned(),
            node_name: definition.id().to_owned(),
            definition_digest: definition.digest_label(),
            input_digest,
            predecessor_digest: replay_state_digest(predecessor)?,
            history_before_pending,
            pending_content,
            decisions,
            declined_authorizations: prior
                .map_or_else(Vec::new, |prior| prior.declined_authorizations.clone()),
            legacy_prefix: None,
        };
        envelope.validate()?;
        Ok(envelope)
    }

    pub(crate) fn validate(&self) -> Result<(), LlmExecutionError> {
        if self.schema_revision != LLM_TOOL_REPLAY_SCHEMA
            || !valid_replay_identity(&self.node_name)
            || !valid_sha256_label(&self.definition_digest)
            || !valid_sha256_label(&self.input_digest)
            || !valid_sha256_label(&self.predecessor_digest)
            || self.history_before_pending.len() > MAX_LLM_REPLAY_CONTENTS
            || self.decisions.len() > MAX_LLM_REPLAY_DECISIONS
            || self.declined_authorizations.len() > MAX_LLM_REPLAY_DECISIONS
            || self.pending_content.role != "model"
        {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        if !self.instruction_state.is_empty()
            && !crate::agents::instruction_authority::valid_state_delta(&self.instruction_state)
        {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        let calls = replay_calls(&self.pending_content)?;
        if calls.is_empty() || calls.len() > MAX_LLM_REPLAY_DECISIONS {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        let mut identities = BTreeSet::new();
        if calls.iter().any(|call| {
            !valid_replay_identity(call.call_id)
                || !valid_replay_identity(call.tool_name)
                || !identities.insert(call.call_id)
        }) {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        for (call_id, decision) in &self.decisions {
            let Some(call) = calls.iter().find(|call| call.call_id == call_id) else {
                return Err(LlmExecutionError::InvalidInputMapping);
            };
            if !valid_replay_identity(call_id)
                || !valid_replay_identity(&decision.tool_name)
                || decision.tool_name != call.tool_name
                || &decision.arguments != call.arguments
                || decision.fingerprint
                    != tool_call_fingerprint(&decision.tool_name, &decision.arguments)
            {
                return Err(LlmExecutionError::InvalidInputMapping);
            }
            if decision.defer_confirmation && decision.blocked_result.is_some() {
                return Err(LlmExecutionError::InvalidInputMapping);
            }
            if let Some(result_type) = decision
                .blocked_result
                .as_ref()
                .and_then(|result| result.get("type"))
                .and_then(Value::as_str)
                && !matches!(result_type, "sensitive_tool_blocked" | "mcp_auth_decision")
            {
                return Err(LlmExecutionError::InvalidInputMapping);
            }
        }
        let encoded =
            serde_json::to_vec(self).map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        if encoded.len() > MAX_LLM_REPLAY_BYTES {
            return Err(LlmExecutionError::ResourceExhausted);
        }
        Ok(())
    }

    pub(crate) fn matches_checkpoint_predecessor(
        &self,
        predecessor: Option<&Value>,
    ) -> Result<bool, LlmExecutionError> {
        replay_state_digest(predecessor).map(|digest| digest == self.predecessor_digest)
    }

    pub(crate) fn matches_pending_call(
        &self,
        call_id: &str,
        tool_name: &str,
        arguments: &Value,
    ) -> Result<bool, LlmExecutionError> {
        self.validate()?;
        Ok(replay_calls(&self.pending_content)?
            .into_iter()
            .any(|call| {
                call.call_id == call_id
                    && call.tool_name == tool_name
                    && call.arguments == arguments
            }))
    }

    pub(crate) fn resolve_decision(
        mut self,
        call_id: &str,
        tool_name: &str,
        approve: bool,
        denial_comment: Option<&str>,
        policy: (&str, &str, &str),
    ) -> Result<Value, LlmExecutionError> {
        self.validate()?;
        let call = replay_calls(&self.pending_content)?
            .into_iter()
            .find(|call| call.call_id == call_id && call.tool_name == tool_name)
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        if self.decisions.get(call_id).is_some_and(|decision| {
            !decision.defer_confirmation || decision.blocked_result.is_some()
        }) {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        let blocked_result = (!approve).then(|| {
            let (toolkit_name, toolkit_type, action_label) = policy;
            blocked_tool_result(
                tool_name,
                toolkit_name,
                toolkit_type,
                action_label,
                denial_comment,
            )
        });
        self.decisions.insert(
            call_id.to_owned(),
            PipelineLlmReplayDecision {
                tool_name: tool_name.to_owned(),
                arguments: call.arguments.clone(),
                fingerprint: tool_call_fingerprint(tool_name, call.arguments),
                defer_confirmation: false,
                blocked_result,
                authorization: None,
            },
        );
        self.validate()?;
        serde_json::to_value(self).map_err(|_| LlmExecutionError::InvalidInputMapping)
    }

    pub(crate) fn resolve_authorization_decision(
        mut self,
        call_id: &str,
        tool_name: &str,
        authorize: bool,
        requirement: &DelegatedAuthorizationRequirement,
    ) -> Result<Value, LlmExecutionError> {
        self.validate()?;
        let call = replay_calls(&self.pending_content)?
            .into_iter()
            .find(|call| call.call_id == call_id && call.tool_name == tool_name)
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        if self.decisions.contains_key(call_id) {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        self.decisions.insert(
            call_id.to_owned(),
            PipelineLlmReplayDecision {
                tool_name: tool_name.to_owned(),
                arguments: call.arguments.clone(),
                fingerprint: tool_call_fingerprint(tool_name, call.arguments),
                defer_confirmation: authorize,
                blocked_result: (!authorize)
                    .then(|| delegated_authorization_declined_result(requirement, tool_name)),
                authorization: Some(requirement.clone()),
            },
        );
        if !authorize
            && !self
                .declined_authorizations
                .iter()
                .any(|other| other.same_authority(requirement))
        {
            self.declined_authorizations.push(requirement.clone());
        }
        self.validate()?;
        serde_json::to_value(self).map_err(|_| LlmExecutionError::InvalidInputMapping)
    }

    pub(crate) fn resolve_clarifying_answer(
        mut self,
        call_id: &str,
        tool_name: &str,
        answer: &str,
    ) -> Result<Value, LlmExecutionError> {
        self.validate()?;
        let call = replay_calls(&self.pending_content)?
            .into_iter()
            .find(|call| call.call_id == call_id && call.tool_name == tool_name)
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        if self.decisions.contains_key(call_id) || tool_name != ASK_USER_TOOL_NAME {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        let request = AskUserRequest::from_arguments(call.arguments)
            .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        let result = request
            .format_answer(answer)
            .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        self.decisions.insert(
            call_id.to_owned(),
            PipelineLlmReplayDecision {
                tool_name: tool_name.to_owned(),
                arguments: call.arguments.clone(),
                fingerprint: tool_call_fingerprint(tool_name, call.arguments),
                defer_confirmation: false,
                blocked_result: Some(result),
                authorization: None,
            },
        );
        self.validate()?;
        serde_json::to_value(self).map_err(|_| LlmExecutionError::InvalidInputMapping)
    }

    fn apply_run_config(&self, run_config: &mut RunConfig) {
        for (call_id, decision) in &self.decisions {
            if decision.defer_confirmation && !decision.is_authorization_proxy() {
                continue;
            }
            run_config
                .tool_confirmation_decisions
                .insert(call_id.clone(), ToolConfirmationDecision::Approve);
            run_config
                .tool_confirmation_fingerprints
                .insert(call_id.clone(), decision.fingerprint.clone());
        }
    }

    fn blocked_replays(&self) -> Vec<PipelineBlockedToolReplay> {
        self.decisions
            .iter()
            .filter_map(|(call_id, decision)| {
                let response = decision.blocked_result.clone().or_else(|| {
                    decision
                        .authorization
                        .as_ref()
                        .filter(|_| decision.is_authorization_proxy())
                        .map(|requirement| {
                            crate::toolkits::delegated_authorization_granted_result(
                                requirement,
                                &decision.tool_name,
                            )
                        })
                });
                response.map(|response| PipelineBlockedToolReplay {
                    call_id: call_id.clone(),
                    tool_name: decision.tool_name.clone(),
                    arguments: decision.arguments.clone(),
                    confirmation_decision: if response.is_string()
                        || response["status"] == "authorized"
                    {
                        ToolConfirmationDecision::Approve
                    } else {
                        ToolConfirmationDecision::Deny
                    },
                    response,
                })
            })
            .collect()
    }

    /// The transcript a replay continues: as the worker saved it, or, for a
    /// confirmation paused before the model-prompt boundary, the prompt
    /// built now followed by the model and tool turns saved after it.
    fn replay_history(&self, input: &LlmExecutionInput) -> Vec<ModelContent> {
        let saved = self.history_before_pending.iter().cloned();
        match self.legacy_prefix {
            Some(prefix) => input
                .initial_model_transcript()
                .into_iter()
                .chain(saved.skip(prefix).map(ModelContent::restored))
                .collect(),
            None => saved.map(ModelContent::restored).collect(),
        }
    }

    fn pending_content(&self) -> Content {
        self.pending_content.clone()
    }

    fn decisions(&self) -> &BTreeMap<String, PipelineLlmReplayDecision> {
        &self.decisions
    }

    pub(crate) fn has_deferred_authorization_for(&self, tool_name: &str) -> bool {
        self.decisions.values().any(|decision| {
            decision.tool_name == tool_name
                && decision.defer_confirmation
                && decision.blocked_result.is_none()
        })
    }

    pub(crate) fn apply_authorization_scope(
        &self,
        catalog: &mut crate::toolkits::DelegatedAuthorizationCatalog,
    ) -> Result<(), LlmExecutionError> {
        for decision in self.decisions.values() {
            if decision.defer_confirmation && catalog.requirement_for(&decision.tool_name).is_some()
            {
                return Err(LlmExecutionError::Unavailable);
            }
        }
        for requirement in &self.declined_authorizations {
            catalog.decline(requirement);
        }
        // Old checkpoints contain a per-call result, without a toolkit scope.
        // Match that result to the current frozen authority before widening Skip.
        for decision in self.decisions.values() {
            if let Some(requirement) = catalog.requirement_for(&decision.tool_name).cloned()
                && decision.blocked_result.as_ref()
                    == Some(&delegated_authorization_declined_result(
                        &requirement,
                        &decision.tool_name,
                    ))
            {
                catalog.decline(&requirement);
            }
        }
        Ok(())
    }

    pub(crate) fn definition_digest(&self) -> &str {
        &self.definition_digest
    }

    fn input_digest(&self) -> &str {
        &self.input_digest
    }
}

impl PipelineLlmReplayDecision {
    fn is_authorization_proxy(&self) -> bool {
        self.authorization
            .as_ref()
            .is_some_and(|requirement| self.tool_name == requirement.authorization_tool_name())
    }
}

struct ReplayCall<'a> {
    call_id: &'a str,
    tool_name: &'a str,
    arguments: &'a Value,
}

fn replay_calls(content: &Content) -> Result<Vec<ReplayCall<'_>>, LlmExecutionError> {
    content
        .parts
        .iter()
        .filter_map(|part| match part {
            Part::FunctionCall { name, args, id, .. } => Some(
                id.as_deref()
                    .map(|call_id| ReplayCall {
                        call_id,
                        tool_name: name,
                        arguments: args,
                    })
                    .ok_or(LlmExecutionError::InvalidInputMapping),
            ),
            _ => None,
        })
        .collect()
}

fn same_content(left: &Content, right: &Content) -> bool {
    serde_json::to_vec(left).ok() == serde_json::to_vec(right).ok()
}

fn replay_state_digest(value: Option<&Value>) -> Result<String, LlmExecutionError> {
    let encoded = serde_json::to_vec(value.unwrap_or(&Value::Null))
        .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
    if encoded.len() > MAX_LLM_REPLAY_BYTES {
        return Err(LlmExecutionError::ResourceExhausted);
    }
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(LLM_REPLAY_STATE_DIGEST_DOMAIN);
    digest_field(&mut context, &encoded);
    Ok(format!("sha256:{}", hex(context.finish().as_ref())))
}

fn valid_replay_identity(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_CONFIRMATION_IDENTITY_BYTES
        && !value.chars().any(char::is_control)
}

fn valid_sha256_label(value: &str) -> bool {
    value.len() == 71
        && value.starts_with("sha256:")
        && value[7..].bytes().all(|byte| byte.is_ascii_hexdigit())
}

/// A refused restore of a tool past its boundary stays typed; any other model
/// failure is the runtime's.
fn model_error(error: &adk_rust::AdkError) -> LlmExecutionError {
    if error.code == crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE {
        LlmExecutionError::MayHaveStarted
    } else {
        LlmExecutionError::Unavailable
    }
}

/// Stable model activation within one graph thread and parent application call.
pub(crate) struct PipelineModelScope(String);

impl PipelineModelScope {
    fn for_node(
        definition: &LlmNodeDefinition,
        context: &NodeContext,
        parent: Option<&PipelineNodeEventScope>,
    ) -> Result<Self, LlmExecutionError> {
        let source = serde_json::to_vec(&(
            "elitea.pipeline.model.v1",
            &context.config.thread_id,
            definition.digest_label(),
            context.step,
            parent,
        ))
        .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        Ok(Self(hex(digest::digest(&digest::SHA256, &source).as_ref())))
    }

    pub(crate) fn identity(&self) -> &str {
        &self.0
    }
}

/// Invocation-owned factory that binds a fresh model and exact node toolsets.
pub(crate) trait PipelineLlmAgentFactory: Send + Sync {
    fn build(
        &self,
        definition: &LlmNodeDefinition,
        input: &LlmExecutionInput,
        output_schema: Option<Value>,
        replay: Option<&PipelineLlmReplayEnvelope>,
        scope: &PipelineModelScope,
    ) -> Result<PipelineLlmAgentBinding, LlmExecutionError>;

    fn event_sender(&self) -> Option<PipelineNodeEventSender> {
        None
    }

    /// This factory for an inline fixed Parallel LLM branch (D2): a re-run
    /// restores the node's own model checkpoint and replays a read-only
    /// batch; its events and failures stay inside the branch. `None`: the
    /// factory cannot serve a fan-out branch.
    fn for_fanout_branch(&self) -> Option<Arc<dyn PipelineLlmAgentFactory>> {
        None
    }

    /// FU-291: this factory for the LLM nodes of a fan-out member's durable
    /// nested pipeline: a re-run restores the node's own model checkpoint and
    /// replays a read-only batch (D2), and its events stream as before.
    /// `None`: the factory has no model checkpoint to restore.
    fn for_member_recovery(&self) -> Option<Arc<dyn PipelineLlmAgentFactory>> {
        None
    }
}

#[derive(Clone)]
pub(crate) enum PipelineToolGuard {
    Sensitive(SensitiveToolPolicy),
    DelegatedAuthorization(DelegatedAuthorizationRequirement),
    AskUser,
}

/// One node-local agent plus guards keyed by its provider-visible tool names.
pub(crate) struct PipelineLlmAgentBinding {
    inherit_root_instructions: bool,
    agent: Arc<dyn Agent>,
    guards: BTreeMap<String, PipelineToolGuard>,
}

impl PipelineLlmAgentBinding {
    pub(crate) fn with_instruction_inheritance(mut self, enabled: bool) -> Self {
        self.inherit_root_instructions = enabled;
        self
    }
    #[must_use]
    pub(crate) fn new(agent: Arc<dyn Agent>, guards: BTreeMap<String, PipelineToolGuard>) -> Self {
        Self {
            agent,
            guards,
            inherit_root_instructions: false,
        }
    }

    fn agent(&self) -> Arc<dyn Agent> {
        Arc::clone(&self.agent)
    }

    fn guard(&self, tool_name: &str) -> Option<PipelineToolGuard> {
        self.guards.get(tool_name).cloned()
    }
}

/// Native ADK agent node with Elitea YAML input/output projection.
#[derive(Clone)]
pub(super) struct LlmNode {
    definition: LlmNodeDefinition,
    state_types: BTreeMap<String, String>,
    factory: Arc<dyn PipelineLlmAgentFactory>,
    /// A fixed Parallel branch: the input mapping was frozen with the branch.
    parallel_inputs: bool,
    /// Per-node settings (5b-2): `None` keeps zero-overhead legacy execution.
    settings: Option<Arc<AdmittedNodeSettings>>,
    execution_id: Option<Arc<String>>,
    execution_deadline: Option<tokio::time::Instant>,
    recovery: Option<Arc<dyn NodeRecoveryFactory>>,
    clock: Option<Arc<dyn NodeRecoveryClock>>,
}

impl LlmNode {
    pub(super) fn new(
        definition: LlmNodeDefinition,
        state_types: BTreeMap<String, String>,
        factory: Arc<dyn PipelineLlmAgentFactory>,
    ) -> Self {
        Self {
            definition,
            state_types,
            factory,
            parallel_inputs: false,
            settings: None,
            execution_id: None,
            execution_deadline: None,
            recovery: None,
            clock: None,
        }
    }

    /// Read the input mapping frozen with a fixed Parallel branch.
    pub(super) fn with_parallel_inputs(mut self) -> Self {
        self.parallel_inputs = true;
        self
    }

    pub(super) fn with_settings(
        mut self,
        admitted: AdmittedNodeSettings,
        execution_id: Option<Arc<String>>,
    ) -> Self {
        self.settings = Some(Arc::new(admitted));
        self.execution_id = execution_id;
        self
    }

    /// The run a failure of this node is reported for.
    pub(super) fn with_execution_id(mut self, execution_id: Option<Arc<String>>) -> Self {
        self.execution_id = execution_id;
        self
    }

    pub(super) fn with_execution_deadline(
        mut self,
        deadline: Option<tokio::time::Instant>,
    ) -> Self {
        self.execution_deadline = deadline;
        self
    }

    pub(super) fn with_node_recovery(mut self, authority: Arc<dyn NodeRecoveryFactory>) -> Self {
        self.recovery = Some(authority);
        self
    }

    #[cfg(test)]
    pub(super) fn with_clock(mut self, clock: Arc<dyn NodeRecoveryClock>) -> Self {
        self.clock = Some(clock);
        self
    }

    fn timeout_ms(&self) -> Option<u64> {
        self.settings
            .as_ref()
            .and_then(|admitted| admitted.settings.timeout_ms)
    }

    fn retry_deadline_budget(&self) -> Option<(u64, u64)> {
        let deadline = self.execution_deadline?;
        let remaining_ms = deadline
            .checked_duration_since(tokio::time::Instant::now())
            .map_or(0, |duration| {
                u64::try_from(duration.as_millis()).unwrap_or(u64::MAX)
            });
        // Require at least 1 ms after backoff so a retry past the execution
        // deadline stops immediately with ElapsedLimit instead of waiting.
        Some((remaining_ms, 1))
    }

    async fn execute_single_attempt(
        &self,
        context: &NodeContext,
    ) -> Result<LlmSingleOutcome, LlmAttemptFailure> {
        tracing::Span::current().record("stage", "input_mapping");
        let input = if self.parallel_inputs {
            LlmNodeDefinition::frozen_execution_input(&context.state)
        } else {
            self.definition.map_execution_input(&context.state)
        }
        .map_err(LlmAttemptFailure::Execution)?;
        let input_digest = input.digest_label().map_err(LlmAttemptFailure::Execution)?;
        let (replay, remaining_replays) = self
            .replay_state(&context.state, &input_digest)
            .map_err(LlmAttemptFailure::Execution)?;
        tracing::Span::current().record("stage", "agent_binding");
        // A JSON Schema output contract is the provider's response format
        // (ADR-0043 decision 2); a structured node has no contract.
        let schema = self
            .definition
            .output_schema(&self.state_types)
            .map_err(|_| LlmAttemptFailure::Execution(LlmExecutionError::InvalidInputMapping))?
            .or_else(|| {
                self.definition
                    .output_contract()
                    .and_then(|contract| contract.response_schema().cloned())
            });
        match run_model_agent_attempt(
            &self.definition,
            input,
            &input_digest,
            schema,
            &self.factory,
            replay.as_ref(),
            context,
            self.timeout_ms(),
            self.execution_deadline,
        )
        .await?
        {
            PipelineLlmRunOutcome::Completed(text) => {
                // The model binding validated each final answer and retried once
                // (ADR-0043 decision 2). An answer joined from output
                // continuations is checked here, with no retry: it never reaches
                // the next node unchecked.
                if let Some(contract) = self.definition.output_contract()
                    && contract.validate(&text).is_err()
                {
                    // The node ends on the contract: one signal (ADR-0058
                    // E3.3). The model binding raised none, it passed.
                    elitea_agent_runtime::security_signals::emit(
                        elitea_agent_runtime::security_signals::output_contract_violation(
                            contract.contract_type(),
                            elitea_agent_runtime::security_signals::ContractScope::PipelineNode,
                        ),
                    );
                    return Err(LlmAttemptFailure::OutputContractViolation);
                }
                tracing::Span::current().record("stage", "state_projection");
                let updates = self
                    .definition
                    .project_response(&text, &self.state_types)
                    .map_err(LlmAttemptFailure::Execution)?;
                let mut output = NodeOutput::new();
                if replay.is_some() {
                    output = output.with_update(LLM_TOOL_RESUME_STATE_KEY, remaining_replays);
                }
                for (key, value) in updates {
                    output = output.with_update(&key, value);
                }
                Ok(LlmSingleOutcome::Completed(output))
            }
            PipelineLlmRunOutcome::Confirmation(confirmation) => {
                tracing::Span::current().record("stage", "tool_confirmation");
                let interrupt = self
                    .confirmation_interrupt(*confirmation)
                    .map_err(LlmAttemptFailure::Execution)?;
                Ok(LlmSingleOutcome::Confirmation(interrupt))
            }
        }
    }

    async fn report_terminal_attempt_failure(
        &self,
        failure: &LlmAttemptFailure,
    ) -> Result<GraphError, GraphError> {
        match failure {
            LlmAttemptFailure::Model { error, .. } => {
                if let Some(sender) = self.factory.event_sender() {
                    sender
                        .send_model_failure(error)
                        .await
                        .map_err(|_| node_failure(self.name()))?;
                }
                Ok(
                    super::agent::model_gateway_graph_error(self.name(), error.code)
                        .unwrap_or_else(|| node_failure(self.name())),
                )
            }
            LlmAttemptFailure::NodeTimeout { .. } => {
                let error = AdkError::new(
                    adk_rust::ErrorComponent::Model,
                    adk_rust::ErrorCategory::Timeout,
                    "model_gateway.upstream_timeout",
                    "the LLM node exceeded its execution timeout",
                );
                if let Some(sender) = self.factory.event_sender() {
                    sender
                        .send_model_failure(&error)
                        .await
                        .map_err(|_| node_failure(self.name()))?;
                }
                Ok(super::agent::model_gateway_graph_error(
                    self.name(),
                    "model_gateway.upstream_timeout",
                )
                .unwrap_or_else(|| node_failure(self.name())))
            }
            LlmAttemptFailure::ExecutionDeadlineExceeded => {
                let error = AdkError::new(
                    adk_rust::ErrorComponent::Model,
                    adk_rust::ErrorCategory::Timeout,
                    "model_gateway.upstream_timeout",
                    "the execution deadline expired before the LLM node completed",
                );
                if let Some(sender) = self.factory.event_sender() {
                    sender
                        .send_model_failure(&error)
                        .await
                        .map_err(|_| node_failure(self.name()))?;
                }
                Ok(super::agent::model_gateway_graph_error(
                    self.name(),
                    "model_gateway.upstream_timeout",
                )
                .unwrap_or_else(|| node_failure(self.name())))
            }
            LlmAttemptFailure::OutputContractViolation => {
                if let Some(sender) = self.factory.event_sender() {
                    sender
                        .send_execution_failure(
                            elitea_agent_runtime::output_contract::VIOLATION_CODE,
                        )
                        .await
                        .map_err(|_| node_failure(self.name()))?;
                }
                Ok(node_failure(self.name()))
            }
            LlmAttemptFailure::Execution(LlmExecutionError::MayHaveStarted) => {
                if let Some(sender) = self.factory.event_sender() {
                    sender
                        .send_model_failure(&recovery_refused_error())
                        .await
                        .map_err(|_| node_failure(self.name()))?;
                }
                Ok(may_have_started(self.name()))
            }
            LlmAttemptFailure::Execution(error @ LlmExecutionError::PromptTooLarge { .. }) => {
                report_prompt_too_large(
                    self.factory.event_sender().as_ref(),
                    self.execution_id.as_deref().map(String::as_str),
                    self.name(),
                    error,
                )
                .await
                .map_err(|_| node_failure(self.name()))?;
                Ok(node_failure(self.name()))
            }
            LlmAttemptFailure::Execution(_) => Ok(node_failure(self.name())),
        }
    }

    async fn execute_with_settings(
        &self,
        context: &NodeContext,
        admitted: &Arc<AdmittedNodeSettings>,
    ) -> Result<NodeOutput, GraphError> {
        // D8: revisit in the same turn runs no body, opens no journal, and
        // changes no state.
        if admitted.settings.execute_once
            && executed_once(context.get(EXECUTED_ONCE_KEY), self.name()).is_some()
        {
            return Ok(NodeOutput::new());
        }
        let policy = admitted
            .settings
            .to_recovery_policy()
            .map_err(|_| node_failure(self.name()))?;
        // Tool-free LLM nodes run behind the durable node-attempt journal.
        // Tool-bearing LLM nodes own their own ADK model/tool checkpoint and
        // may pause/resume HITL confirmations on the same graph step
        // (`LLM_TOOL_RESUME_STATE_KEY`), so they use the in-memory ledger to
        // retry pre-output failures without poisoning a step journal on HITL.
        if self.definition.tool_selections().is_empty()
            && !context.state.contains_key(LLM_TOOL_RESUME_STATE_KEY)
            && let Some(authority) = &self.recovery
        {
            return self
                .execute_journaled(context, admitted, policy, Arc::clone(authority))
                .await;
        }
        self.execute_in_memory_ledger(context, admitted, policy)
            .await
    }

    async fn execute_journaled(
        &self,
        context: &NodeContext,
        admitted: &Arc<AdmittedNodeSettings>,
        policy: NodeRecoveryPolicy,
        authority: Arc<dyn NodeRecoveryFactory>,
    ) -> Result<NodeOutput, GraphError> {
        let control = Arc::new(Mutex::new(None));
        let may_have_started_flag = Arc::new(AtomicBool::new(false));
        let last_failure = Arc::new(Mutex::new(None));
        let body = LlmAttemptBody {
            node: self.clone(),
            control: Arc::clone(&control),
            may_have_started: Arc::clone(&may_have_started_flag),
            last_failure: Arc::clone(&last_failure),
        };
        let mut recoverable = RecoverableNode::new(
            Arc::new(body),
            self.definition.config_digest(),
            policy,
            authority,
            None,
        )
        .with_settings(admitted.as_ref().clone(), self.execution_id.clone());
        if let Some(clock) = &self.clock {
            recoverable = recoverable.with_clock(Arc::clone(clock));
        }
        let result = recoverable.execute(context).await;
        if let Some(confirmation) = control
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .take()
        {
            return Ok(confirmation);
        }
        if may_have_started_flag.load(Ordering::Acquire) {
            if last_failure
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .take()
                .is_some()
                && let Some(sender) = self.factory.event_sender()
            {
                sender
                    .send_model_failure(&recovery_refused_error())
                    .await
                    .map_err(|_| node_failure(self.name()))?;
            }
            return Err(may_have_started(self.name()));
        }
        if matches!(
            &result,
            Err(GraphError::Other(code))
                if code == super::node_recovery_runtime::CHILD_EFFECT_UNKNOWN_CODE
        ) {
            return Err(may_have_started(self.name()));
        }
        if context
            .state
            .contains_key(super::application::APPLICATION_VISIT_STATE_KEY)
            && let Ok(ref output) = result
            && output.interrupt.as_ref().is_some_and(|interrupt| {
                matches!(
                    interrupt,
                    adk_rust::graph::interrupt::Interrupt::Dynamic { data: Some(data), .. }
                        if data.get("guardrail_type").and_then(Value::as_str)
                            == Some("pipeline_node_recovery")
                )
            })
        {
            return Err(may_have_started(self.name()));
        }
        result
    }

    #[allow(
        clippy::too_many_lines,
        reason = "Keep in-memory retry loop, cancellation check, and settlement cohesive."
    )]
    async fn execute_in_memory_ledger(
        &self,
        context: &NodeContext,
        admitted: &Arc<AdmittedNodeSettings>,
        policy: NodeRecoveryPolicy,
    ) -> Result<NodeOutput, GraphError> {
        let mut ledger = NodeAttemptLedger::new(self.definition.config_digest(), policy)
            .map_err(|_| node_failure(self.name()))?;
        loop {
            let now = self.now_ms()?;
            if let Some(expired) = ledger
                .expire_wait(now)
                .map_err(|_| node_failure(self.name()))?
            {
                ledger = expired;
            }
            if context
                .config
                .parent_context
                .as_ref()
                .is_some_and(|parent| parent.is_cancelled())
            {
                return Err(GraphError::Other(
                    "pipeline.node_recovery.cancelled".to_owned(),
                ));
            }
            match ledger.phase() {
                NodeAttemptPhase::Ready => {
                    ledger = ledger
                        .start_attempt(now)
                        .map_err(|_| node_failure(self.name()))?;
                }
                NodeAttemptPhase::Failed(RecoveryDecision::RetryAt { not_before_ms, .. }) => {
                    if now < not_before_ms {
                        self.wait_until(not_before_ms).await?;
                        continue;
                    }
                    ledger = ledger
                        .start_attempt(now)
                        .map_err(|_| node_failure(self.name()))?;
                }
                _ => return Err(node_failure(self.name())),
            }
            match self.execute_single_attempt(context).await {
                Ok(LlmSingleOutcome::Completed(output)) => {
                    let output = fill_neutral_outputs(admitted, output);
                    return mark_node_executed_once(admitted, self.name(), context, output, None);
                }
                Ok(LlmSingleOutcome::Confirmation(interrupt)) => {
                    return Ok(interrupt);
                }
                Err(attempt_failure) => {
                    let (failure, _, retry_after_ms) = classify_llm_attempt_failure(
                        &attempt_failure,
                        self.definition.config_digest(),
                    );
                    let now = self.now_ms()?;
                    let run_window =
                        self.retry_deadline_budget()
                            .map(|(remaining_ms, required_ms)| {
                                (now.saturating_add(remaining_ms), required_ms)
                            });
                    ledger = if retry_after_ms.is_some() {
                        ledger.record_failure_with_retry_after(
                            failure,
                            now,
                            retry_after_ms,
                            run_window,
                        )
                    } else if let Some((run_deadline_ms, required_ms)) = run_window {
                        ledger.record_failure_within(failure, now, run_deadline_ms, required_ms)
                    } else {
                        ledger.record_failure(failure, now)
                    }
                    .map_err(|_| node_failure(self.name()))?;
                    match ledger.phase() {
                        NodeAttemptPhase::Failed(RecoveryDecision::RetryAt { .. }) => {}
                        NodeAttemptPhase::Failed(RecoveryDecision::Stop(reason)) => {
                            if can_settle_llm_stop(
                                admitted.settings.on_error,
                                reason,
                                failure.class,
                            ) {
                                let attempts =
                                    u16::try_from(ledger.history().len()).unwrap_or(1).max(1);
                                return settle_node_failure(
                                    admitted,
                                    self.execution_id.as_deref().map(String::as_str),
                                    self.name(),
                                    context,
                                    llm_failure_fault(failure.class),
                                    failure.class.retry_condition().is_some(),
                                    attempts,
                                );
                            }
                            let error = self
                                .report_terminal_attempt_failure(&attempt_failure)
                                .await?;
                            return Err(error);
                        }
                        _ => {
                            let error = self
                                .report_terminal_attempt_failure(&attempt_failure)
                                .await?;
                            return Err(error);
                        }
                    }
                }
            }
        }
    }

    fn now_ms(&self) -> Result<u64, GraphError> {
        if let Some(clock) = &self.clock {
            return clock.now_ms();
        }
        u64::try_from(
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map_err(|_| node_failure(self.name()))?
                .as_millis(),
        )
        .map_err(|_| node_failure(self.name()))
    }

    async fn wait_until(&self, target_ms: u64) -> Result<(), GraphError> {
        if let Some(clock) = &self.clock {
            return clock.wait_until(target_ms).await;
        }
        let now = self.now_ms()?;
        if target_ms > now {
            tokio::time::sleep(Duration::from_millis((target_ms - now).min(100))).await;
        }
        Ok(())
    }
}

fn can_settle_llm_stop(on_error: OnNodeError, reason: StopReason, class: NodeFailureClass) -> bool {
    on_error != OnNodeError::Stop
        && matches!(
            reason,
            StopReason::NotRetryable | StopReason::RetryDisabled | StopReason::AttemptsExhausted
        )
        && !class.control_stop()
        && !class.denial()
        && !class.deadline()
}

enum LlmSingleOutcome {
    Completed(NodeOutput),
    Confirmation(NodeOutput),
}

enum LlmAttemptFailure {
    Execution(LlmExecutionError),
    Model {
        error: Box<AdkError>,
        pre_output: bool,
    },
    NodeTimeout {
        pre_output: bool,
    },
    ExecutionDeadlineExceeded,
    OutputContractViolation,
}

fn classify_llm_attempt_failure(
    failure: &LlmAttemptFailure,
    effect_id: [u8; 32],
) -> (NodeFailure, Option<&'static str>, Option<u64>) {
    match failure {
        LlmAttemptFailure::Model { error, pre_output } => {
            let class = classify_adk_error(error, *pre_output);
            let retry_after_ms = if *pre_output {
                error.retry.retry_after_ms
            } else {
                None
            };
            (
                NodeFailure::new(class, ReplaySafety::NoExternalEffect),
                Some(error.code),
                retry_after_ms,
            )
        }
        LlmAttemptFailure::NodeTimeout { pre_output } => {
            let class = if *pre_output {
                NodeFailureClass::AttemptTimeout
            } else {
                NodeFailureClass::ModelOutputIncomplete
            };
            (
                NodeFailure::new(class, ReplaySafety::NoExternalEffect),
                Some("model_gateway.upstream_timeout"),
                None,
            )
        }
        LlmAttemptFailure::ExecutionDeadlineExceeded => (
            NodeFailure::new(
                NodeFailureClass::DeadlineInsufficient,
                ReplaySafety::NoExternalEffect,
            ),
            Some("model_gateway.upstream_timeout"),
            None,
        ),
        LlmAttemptFailure::OutputContractViolation => (
            NodeFailure::new(
                NodeFailureClass::InvalidResult,
                ReplaySafety::NoExternalEffect,
            ),
            Some(elitea_agent_runtime::output_contract::VIOLATION_CODE),
            None,
        ),
        LlmAttemptFailure::Execution(LlmExecutionError::MayHaveStarted) => (
            NodeFailure::new(
                NodeFailureClass::WorkerInterrupted,
                ReplaySafety::UnknownExternalEffect { effect_id },
            ),
            None,
            None,
        ),
        LlmAttemptFailure::Execution(LlmExecutionError::PromptTooLarge { .. }) => (
            NodeFailure::new(
                NodeFailureClass::InvalidInput,
                ReplaySafety::NoExternalEffect,
            ),
            Some(crate::protocol::output::PIPELINE_PROMPT_LIMIT_UPSTREAM_CODE),
            None,
        ),
        LlmAttemptFailure::Execution(LlmExecutionError::InvalidInputMapping) => (
            NodeFailure::new(
                NodeFailureClass::InvalidInput,
                ReplaySafety::NoExternalEffect,
            ),
            None,
            None,
        ),
        LlmAttemptFailure::Execution(
            LlmExecutionError::InvalidStructuredOutput | LlmExecutionError::ResourceExhausted,
        ) => (
            NodeFailure::new(
                NodeFailureClass::InvalidResult,
                ReplaySafety::NoExternalEffect,
            ),
            None,
            None,
        ),
        LlmAttemptFailure::Execution(LlmExecutionError::Unavailable) => (
            NodeFailure::new(NodeFailureClass::Unknown, ReplaySafety::NoExternalEffect),
            None,
            None,
        ),
    }
}

/// End the run with the registered prompt-limit failure and name the node, the
/// size and the limit (issue #4243).
pub(super) async fn report_prompt_too_large(
    events: Option<&PipelineNodeEventSender>,
    execution_id: Option<&str>,
    node: &str,
    error: &LlmExecutionError,
) -> adk_rust::Result<()> {
    let Some(events) = events else {
        return Ok(());
    };
    events
        .send_authoring_failure(
            crate::protocol::output::PIPELINE_PROMPT_LIMIT_UPSTREAM_CODE,
            execution_id,
            &format!("node \"{node}\": {error}."),
        )
        .await
}

struct LlmAttemptBody {
    node: LlmNode,
    control: Arc<Mutex<Option<NodeOutput>>>,
    may_have_started: Arc<AtomicBool>,
    last_failure: Arc<Mutex<Option<LlmAttemptFailure>>>,
}

#[async_trait]
impl Node for LlmAttemptBody {
    fn name(&self) -> &str {
        self.node.name()
    }

    async fn execute(&self, _: &NodeContext) -> Result<NodeOutput, GraphError> {
        Err(node_failure(self.name()))
    }
}

#[async_trait]
impl NodeAttemptBody for LlmAttemptBody {
    async fn execute_attempt(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
    ) -> Result<NodeOutput, NodeFailure> {
        self.execute_attempt_reported(context, authority)
            .await
            .map_err(|reported| reported.failure)
    }

    async fn execute_attempt_reported(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
    ) -> Result<NodeOutput, NodeAttemptReportedFailure> {
        if !authority.matches(
            self.name(),
            self.node.definition.config_digest(),
            context.step,
        ) {
            return Err(NodeFailure::new(
                NodeFailureClass::AuthorizationDenied,
                ReplaySafety::NoExternalEffect,
            )
            .into());
        }
        // A Started attempt from an earlier crashed process: if the node has
        // tools, we cannot prove no tool ran; if it has no tools, pre-output
        // interruption is safe to retry.
        if authority.recovering_started() {
            let replay = if self.node.definition.tool_selections().is_empty() {
                ReplaySafety::NoExternalEffect
            } else {
                ReplaySafety::UnknownExternalEffect {
                    effect_id: authority.dispatch_activation(),
                }
            };
            return Err(NodeFailure::new(NodeFailureClass::WorkerInterrupted, replay).into());
        }
        match self.node.execute_single_attempt(context).await {
            Ok(LlmSingleOutcome::Completed(output)) => Ok(output),
            Ok(LlmSingleOutcome::Confirmation(interrupt)) => {
                *self
                    .control
                    .lock()
                    .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(interrupt);
                Err(NodeFailure::new(
                    NodeFailureClass::AuthenticationDenied,
                    ReplaySafety::NoExternalEffect,
                )
                .into())
            }
            Err(attempt_failure) => {
                if matches!(
                    attempt_failure,
                    LlmAttemptFailure::Execution(LlmExecutionError::MayHaveStarted)
                ) {
                    self.may_have_started.store(true, Ordering::Release);
                }
                let (failure, terminal_code, retry_after_ms) =
                    classify_llm_attempt_failure(&attempt_failure, authority.dispatch_activation());
                *self
                    .last_failure
                    .lock()
                    .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(attempt_failure);
                Err(NodeAttemptReportedFailure {
                    failure,
                    terminal_code,
                    failure_detail: None,
                    retry_after_ms,
                })
            }
        }
    }

    async fn report_terminal_failure_classified(
        &self,
        _: &NodeContext,
        _: &NodeAttemptAuthority,
        code: &'static str,
        _: NodeFailureClass,
    ) -> Result<(), GraphError> {
        let recorded = self
            .last_failure
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .take();
        if let Some(failure) = recorded {
            let _ = self.node.report_terminal_attempt_failure(&failure).await?;
            return Ok(());
        }
        if let Some(sender) = self.node.factory.event_sender()
            && let Some((category, static_code, message)) =
                super::agent::model_gateway_error_spec(code)
        {
            let error = AdkError::new(
                adk_rust::ErrorComponent::Model,
                category,
                static_code,
                message,
            );
            sender
                .send_model_failure(&error)
                .await
                .map_err(|_| node_failure(self.name()))?;
        }
        Ok(())
    }

    async fn report_restored_terminal_failure(
        &self,
        _: &NodeContext,
        class: NodeFailureClass,
    ) -> Result<(), GraphError> {
        // SEC-5B2-05: only model-gateway failure classes emit `send_model_failure`;
        // local non-model errors (`InvalidInput`, `InvalidResult`, `Unknown`)
        // must never emit a spurious `model_gateway.incomplete_stream`.
        if let Some(sender) = self.node.factory.event_sender()
            && let Some((category, code, message)) = restored_model_gateway_spec(class)
        {
            let error = AdkError::new(adk_rust::ErrorComponent::Model, category, code, message);
            sender
                .send_model_failure(&error)
                .await
                .map_err(|_| node_failure(self.name()))?;
        }
        Ok(())
    }

    fn retry_deadline_budget(&self) -> Option<(u64, u64)> {
        self.node.retry_deadline_budget()
    }

    fn terminal_stop_graph_error(
        &self,
        code: &'static str,
        _: NodeFailureClass,
    ) -> Option<GraphError> {
        super::agent::model_gateway_graph_error(self.name(), code)
    }

    fn restored_stop_graph_error(&self, class: NodeFailureClass) -> Option<GraphError> {
        restored_model_gateway_spec(class)
            .and_then(|(_, code, _)| super::agent::model_gateway_graph_error(self.name(), code))
    }
}

const fn restored_model_gateway_spec(
    class: NodeFailureClass,
) -> Option<(adk_rust::ErrorCategory, &'static str, &'static str)> {
    match class {
        NodeFailureClass::RateLimited => Some((
            adk_rust::ErrorCategory::RateLimited,
            "model_gateway.rate_limited",
            "the model gateway rate limit was reached",
        )),
        NodeFailureClass::AttemptTimeout | NodeFailureClass::DeadlineInsufficient => Some((
            adk_rust::ErrorCategory::Timeout,
            "model_gateway.upstream_timeout",
            "the model gateway timed out",
        )),
        NodeFailureClass::DependencyUnavailable => Some((
            adk_rust::ErrorCategory::Unavailable,
            "model_gateway.unavailable",
            "the model gateway is unavailable",
        )),
        NodeFailureClass::ModelOutputIncomplete => Some((
            adk_rust::ErrorCategory::Internal,
            "model_gateway.incomplete_stream",
            "the model gateway stream ended before completion",
        )),
        NodeFailureClass::AuthenticationDenied => Some((
            adk_rust::ErrorCategory::Unauthorized,
            "model_gateway.unauthorized",
            "the model gateway rejected the execution credential",
        )),
        NodeFailureClass::AuthorizationDenied => Some((
            adk_rust::ErrorCategory::Forbidden,
            "model_gateway.forbidden",
            "the model gateway rejected the execution project",
        )),
        _ => None,
    }
}

#[async_trait]
impl Node for LlmNode {
    fn name(&self) -> &str {
        self.definition.id()
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        let selected_toolkit_count = self.definition.tool_selections().len();
        let selected_tool_count = self
            .definition
            .tool_selections()
            .iter()
            .map(|selection| selection.tools().len())
            .sum::<usize>();
        let span = tracing::info_span!(
            "agent.pipeline.llm_node",
            node_id = self.name(),
            selected_toolkit_count,
            selected_tool_count,
            structured_output = self.definition.structured_output(),
            stage = tracing::field::Empty,
            outcome = tracing::field::Empty,
            error_code = tracing::field::Empty,
        );
        let result = async {
            tracing::info!(
                node = self.name(),
                node_type = "llm",
                selected_toolkit_count,
                selected_tool_count,
                structured_output = self.definition.structured_output(),
                "Dispatching pipeline LLM node execution"
            );
            if let Some(admitted) = &self.settings {
                return self.execute_with_settings(context, admitted).await;
            }
            match self.execute_single_attempt(context).await {
                Ok(
                    LlmSingleOutcome::Completed(output) | LlmSingleOutcome::Confirmation(output),
                ) => Ok(output),
                Err(failure) => Err(self.report_terminal_attempt_failure(&failure).await?),
            }
        }
        .instrument(span.clone())
        .await;
        if result.is_ok() {
            span.record("outcome", "completed");
        } else {
            span.record("outcome", "failed");
            span.record("error_code", "pipeline.llm_node.failed");
        }
        result
    }
}

impl LlmNode {
    fn replay_state(
        &self,
        state: &State,
        input_digest: &str,
    ) -> Result<(Option<PipelineLlmReplayEnvelope>, Value), LlmExecutionError> {
        let Some(raw_replays) = state.get(LLM_TOOL_RESUME_STATE_KEY) else {
            return Ok((None, json!({})));
        };
        let replays = raw_replays
            .as_object()
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        let Some(raw) = replays.get(self.name()) else {
            return Ok((None, raw_replays.clone()));
        };
        let mut replay = serde_json::from_value::<PipelineLlmReplayEnvelope>(raw.clone())
            .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        replay.validate()?;
        if replay.node_name != self.name()
            || replay.definition_digest() != self.definition.digest_label()
            || replay.decisions().is_empty()
        {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        if replay.input_digest() != input_digest {
            // A confirmation paused before the model-prompt boundary holds
            // the digest of the prompt as that worker built it.
            let legacy = if self.parallel_inputs {
                if state
                    .get(PARALLEL_LLM_INPUTS_STATE_KEY)
                    .and_then(thawed_model_input)
                    .is_some()
                {
                    return Err(LlmExecutionError::InvalidInputMapping);
                }
                LlmNodeDefinition::frozen_legacy_input(state)?
            } else {
                self.definition.legacy_input(state)?
            };
            if legacy.digest_label()? != replay.input_digest()
                || replay.history_before_pending.len() < legacy.transcript_len()
            {
                return Err(LlmExecutionError::InvalidInputMapping);
            }
            replay.legacy_prefix = Some(legacy.transcript_len());
        }
        let mut remaining = replays.clone();
        remaining.remove(self.name());
        Ok((Some(replay), Value::Object(remaining)))
    }

    fn confirmation_interrupt(
        &self,
        confirmation: PipelineLlmConfirmation,
    ) -> Result<NodeOutput, LlmExecutionError> {
        let call_id = confirmation
            .request
            .function_call_id
            .as_deref()
            .filter(|value| valid_replay_identity(value))
            .ok_or(LlmExecutionError::InvalidInputMapping)?
            .to_owned();
        let policy = match confirmation.guard.clone() {
            PipelineToolGuard::DelegatedAuthorization(requirement) => {
                return self.authorization_interrupt(&call_id, confirmation, &requirement);
            }
            PipelineToolGuard::AskUser => {
                return self.clarifying_question_interrupt(&call_id, confirmation);
            }
            PipelineToolGuard::Sensitive(policy) => policy,
        };
        if policy.policy_message().is_empty()
            || policy.policy_message().len() > MAX_CONFIRMATION_MESSAGE_BYTES
            || policy.policy_message().chars().any(|character| {
                character == '\0'
                    || (character.is_control() && !matches!(character, '\n' | '\r' | '\t'))
            })
        {
            return Err(LlmExecutionError::ResourceExhausted);
        }
        let masked = mask_sensitive_arguments(&confirmation.request.args, 0)
            .map_err(|_| LlmExecutionError::ResourceExhausted)?;
        let argument_digest = confirmation_argument_digest(
            &call_id,
            &confirmation.request.tool_name,
            &confirmation.request.args,
        )?;
        let replay = serde_json::to_value(confirmation.replay)
            .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        let data = json!({
            "schema_revision": LLM_TOOL_CONFIRMATION_SCHEMA,
            "type": "hitl",
            "guardrail_type": "sensitive_tool",
            "node_name": self.name(),
            "message": policy.policy_message(),
            "available_actions": ["approve", "reject", "block_with_comment"],
            "routes": {},
            "definition_digest": self.definition.digest_label(),
            "tool_call_id": call_id,
            "tool_name": confirmation.request.tool_name,
            "toolkit_name": policy.toolkit_name(),
            "toolkit_type": policy.toolkit_type(),
            "action_label": policy.action_name(),
            "tool_args": masked,
            "argument_digest": argument_digest,
            "policy_message": policy.policy_message(),
            "llm_replay": replay,
        });
        let data = with_policy_approval_rule(data, policy.rule());
        Ok(NodeOutput::interrupt_with_data(
            policy.policy_message(),
            data,
        ))
    }

    fn authorization_interrupt(
        &self,
        call_id: &str,
        confirmation: PipelineLlmConfirmation,
        requirement: &DelegatedAuthorizationRequirement,
    ) -> Result<NodeOutput, LlmExecutionError> {
        let message = requirement.user_message();
        if message.is_empty() || message.len() > MAX_CONFIRMATION_MESSAGE_BYTES {
            return Err(LlmExecutionError::ResourceExhausted);
        }
        let argument_digest = confirmation_argument_digest(
            call_id,
            &confirmation.request.tool_name,
            &confirmation.request.args,
        )?;
        let replay = serde_json::to_value(confirmation.replay)
            .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        let mut data = json!({
            "schema_revision": "elitea.graph.mcp-authorization.v1",
            "type": "hitl",
            "guardrail_type": "mcp_auth",
            "node_name": self.name(),
            "message": message,
            "available_actions": ["authorize", "skip"],
            "routes": {},
            "definition_digest": self.definition.digest_label(),
            "tool_call_id": call_id,
            "tool_name": confirmation.request.tool_name,
            "toolkit_name": requirement.toolkit_name(),
            "toolkit_type": requirement.toolkit_type(),
            "tool_args": {},
            "argument_digest": argument_digest,
            "server_url": requirement.server_url(),
            "resource_metadata_url": requirement.resource_metadata_url(),
            "www_authenticate": requirement.www_authenticate(),
            "resource_metadata": requirement.resource_metadata(),
            "llm_replay": replay,
        });
        super::direct_tool::with_pause_toolkit_id(&mut data, requirement);
        Ok(NodeOutput::interrupt_with_data(&message, data))
    }

    fn clarifying_question_interrupt(
        &self,
        call_id: &str,
        confirmation: PipelineLlmConfirmation,
    ) -> Result<NodeOutput, LlmExecutionError> {
        if confirmation.request.tool_name != ASK_USER_TOOL_NAME {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        let request = AskUserRequest::from_arguments(&confirmation.request.args)
            .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        let argument_digest = confirmation_argument_digest(
            call_id,
            &confirmation.request.tool_name,
            &confirmation.request.args,
        )?;
        let replay = serde_json::to_value(confirmation.replay)
            .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        let message = request.message().to_owned();
        let data = json!({
            "schema_revision": "elitea.graph.clarifying-question.v1",
            "type": "hitl",
            "guardrail_type": ASK_USER_GUARDRAIL_TYPE,
            "node_name": self.name(),
            "message": message,
            "questions": request.questions_value(),
            "available_actions": [ASK_USER_ANSWER_ACTION],
            "routes": {},
            "definition_digest": self.definition.digest_label(),
            "tool_call_id": call_id,
            "tool_name": ASK_USER_TOOL_NAME,
            "tool_args": request.arguments_value(),
            "argument_digest": argument_digest,
            "llm_replay": replay,
        });
        Ok(NodeOutput::interrupt_with_data(&message, data))
    }
}

enum PipelineLlmRunOutcome {
    Completed(String),
    Confirmation(Box<PipelineLlmConfirmation>),
}

struct PipelineLlmConfirmation {
    request: adk_rust::ToolConfirmationRequest,
    replay: PipelineLlmReplayEnvelope,
    guard: PipelineToolGuard,
}

pub(super) async fn run_model_agent_text(
    definition: &LlmNodeDefinition,
    input: LlmExecutionInput,
    output_schema: Option<Value>,
    factory: &Arc<dyn PipelineLlmAgentFactory>,
    context: &NodeContext,
) -> Result<String, LlmExecutionError> {
    match run_model_agent_attempt(
        definition,
        input,
        "sha256:0000000000000000000000000000000000000000000000000000000000000000",
        output_schema,
        factory,
        None,
        context,
        None,
        None,
    )
    .await
    {
        Ok(PipelineLlmRunOutcome::Completed(text)) => Ok(text),
        Err(LlmAttemptFailure::Model { error, .. }) => {
            if let Some(sender) = factory.event_sender() {
                sender
                    .send_model_failure(&error)
                    .await
                    .map_err(|_| LlmExecutionError::Unavailable)?;
            }
            Err(model_error(&error))
        }
        Err(LlmAttemptFailure::Execution(LlmExecutionError::MayHaveStarted)) => {
            if let Some(sender) = factory.event_sender() {
                sender
                    .send_model_failure(&recovery_refused_error())
                    .await
                    .map_err(|_| LlmExecutionError::Unavailable)?;
            }
            Err(LlmExecutionError::MayHaveStarted)
        }
        Err(LlmAttemptFailure::Execution(error)) => Err(error),
        Ok(PipelineLlmRunOutcome::Confirmation(_))
        | Err(
            LlmAttemptFailure::NodeTimeout { .. }
            | LlmAttemptFailure::ExecutionDeadlineExceeded
            | LlmAttemptFailure::OutputContractViolation,
        ) => Err(LlmExecutionError::Unavailable),
    }
}

/// Whether `event` carries any visible output delta (non-empty text, thinking,
/// media, or a tool call). Empty metadata/usage chunks do not flip the
/// pre-output boundary (T-5B §9).
fn event_has_visible_delta(event: &adk_rust::Event) -> bool {
    if event.tool_progress_stream().is_some() {
        return false;
    }
    event.content().is_some_and(|content| {
        content.parts.iter().any(|part| match part {
            Part::Text { text } => !text.is_empty(),
            Part::Thinking { thinking, .. } => !thinking.is_empty(),
            Part::FunctionCall { .. }
            | Part::InlineData { .. }
            | Part::FileData { .. }
            | Part::ServerToolCall { .. }
            | Part::ServerToolResponse { .. }
            | Part::EmbeddedResource { .. } => true,
            Part::FunctionResponse { .. } => false,
        })
    })
}

#[allow(
    clippy::too_many_lines,
    clippy::too_many_arguments,
    reason = "Keep checkpoint admission, timeout clamping, pre-output tracking, and event ordering together."
)]
async fn run_model_agent_attempt(
    definition: &LlmNodeDefinition,
    mut input: LlmExecutionInput,
    input_digest: &str,
    output_schema: Option<Value>,
    factory: &Arc<dyn PipelineLlmAgentFactory>,
    replay: Option<&PipelineLlmReplayEnvelope>,
    context: &NodeContext,
    timeout_ms: Option<u64>,
    execution_deadline: Option<tokio::time::Instant>,
) -> Result<PipelineLlmRunOutcome, LlmAttemptFailure> {
    let now = tokio::time::Instant::now();
    let remaining_run = execution_deadline.map(|deadline| deadline.saturating_duration_since(now));
    if remaining_run.is_some_and(|remaining| remaining.is_zero()) {
        return Err(LlmAttemptFailure::ExecutionDeadlineExceeded);
    }
    let attempt_limit = match (timeout_ms.map(Duration::from_millis), remaining_run) {
        (Some(node_limit), Some(run_limit)) => {
            Some((node_limit.min(run_limit), run_limit < node_limit))
        }
        (Some(node_limit), None) => Some((node_limit, false)),
        (None, Some(run_limit)) => Some((run_limit, true)),
        (None, None) => None,
    };

    let predecessor = context
        .state
        .get(LLM_TOOL_RESUME_STATE_KEY)
        .and_then(Value::as_object)
        .and_then(|replays| replays.get(definition.id()));
    let event_scope =
        PipelineNodeEventScope::from_state(context.state.get(PIPELINE_NODE_EVENT_SCOPE_STATE_KEY))
            .map_err(|_| LlmAttemptFailure::Execution(LlmExecutionError::InvalidInputMapping))?;
    let mut transcript = match replay {
        Some(replay) => {
            input.history = replay.replay_history(&input);
            input
                .history
                .iter()
                .map(|content| content.content().clone())
                .collect()
        }
        None => input.initial_transcript(),
    };
    let scope = PipelineModelScope::for_node(definition, context, event_scope.as_ref())
        .map_err(LlmAttemptFailure::Execution)?;
    let binding = factory
        .build(definition, &input, output_schema, replay, &scope)
        .map_err(LlmAttemptFailure::Execution)?;
    let agent = binding.agent();
    let invocation = Arc::new(
        PipelineLlmInvocationContext::new(
            &context.config.thread_id,
            input,
            agent.clone(),
            context.config.parent_context.clone(),
            replay,
            binding.inherit_root_instructions,
        )
        .map_err(LlmAttemptFailure::Execution)?,
    );
    tracing::Span::current().record("stage", "model_tool_loop");
    let saw_visible_delta = Arc::new(AtomicBool::new(false));
    let seen_flag = Arc::clone(&saw_visible_delta);
    let drive = async move {
        let stream = match agent.run(invocation.clone()).await {
            Ok(stream) => stream,
            Err(error) => {
                if model_error(&error) == LlmExecutionError::MayHaveStarted {
                    return Err(LlmAttemptFailure::Execution(
                        LlmExecutionError::MayHaveStarted,
                    ));
                }
                return Err(LlmAttemptFailure::Model {
                    error: Box::new(error),
                    pre_output: !seen_flag.load(Ordering::Acquire),
                });
            }
        };
        tokio::pin!(stream);
        let mut events = Vec::new();
        let mut pending_prefix = None;
        let mut pending_content = None;
        while let Some(event) = stream.next().await {
            let mut event = match event {
                Ok(event) => event,
                Err(error) => {
                    if model_error(&error) == LlmExecutionError::MayHaveStarted {
                        return Err(LlmAttemptFailure::Execution(
                            LlmExecutionError::MayHaveStarted,
                        ));
                    }
                    return Err(LlmAttemptFailure::Model {
                        error: Box::new(error),
                        pre_output: !seen_flag.load(Ordering::Acquire),
                    });
                }
            };
            if let Some(request) = event.actions.tool_confirmation.clone() {
                let pending_content = pending_content
                    .take()
                    .ok_or(LlmAttemptFailure::Execution(LlmExecutionError::Unavailable))?;
                let pending_prefix = pending_prefix
                    .take()
                    .ok_or(LlmAttemptFailure::Execution(LlmExecutionError::Unavailable))?;
                let mut replay = PipelineLlmReplayEnvelope::new(
                    definition,
                    input_digest.to_owned(),
                    predecessor,
                    pending_prefix,
                    pending_content,
                    replay,
                )
                .map_err(LlmAttemptFailure::Execution)?;
                replay.instruction_state = adk_rust::State::all(&invocation.session.state);
                replay.validate().map_err(LlmAttemptFailure::Execution)?;
                let guard = binding
                    .guard(&request.tool_name)
                    .ok_or(LlmAttemptFailure::Execution(LlmExecutionError::Unavailable))?;
                return Ok(PipelineLlmRunOutcome::Confirmation(Box::new(
                    PipelineLlmConfirmation {
                        request,
                        replay,
                        guard,
                    },
                )));
            }
            if crate::agents::instruction_authority::valid_state_delta(&event.actions.state_delta) {
                invocation
                    .session
                    .state
                    .values
                    .write()
                    .map_err(|_| LlmAttemptFailure::Execution(LlmExecutionError::Unavailable))?
                    .extend(event.actions.state_delta.clone());
            }
            let restates_turn = crate::agents::events::restates_streamed_turn(&event);
            if !event.llm_response.partial
                && let Some(event_content) = event.llm_response.content.as_mut()
            {
                let has_calls = event_content
                    .parts
                    .iter()
                    .any(|part| matches!(part, Part::FunctionCall { .. }));
                if has_calls {
                    normalize_replay_call_ids(event_content, &event.invocation_id)
                        .map_err(LlmAttemptFailure::Execution)?;
                }
                // Replay needs the whole model turn, not just the terminal delta.
                // Do not change the event forwarded to the live browser stream.
                // A 2.3.0 streamed terminal already carries the whole turn.
                let mut completed_content = event_content.clone();
                if !restates_turn {
                    completed_content.parts = events
                        .iter()
                        .filter(|previous: &&adk_rust::Event| previous.id == event.id)
                        .filter_map(adk_rust::Event::content)
                        .flat_map(|content| content.parts.iter().cloned())
                        .chain(event_content.parts.iter().cloned())
                        .collect();
                }
                if has_calls {
                    pending_prefix = Some(transcript.clone());
                    pending_content = Some(completed_content.clone());
                }
                transcript.push(completed_content);
            }
            if event_has_visible_delta(&event) {
                seen_flag.store(true, Ordering::Release);
            }
            if event.tool_progress_stream().is_none()
                && let Some(sender) = factory.event_sender()
            {
                sender
                    .send(definition.id(), event_scope.as_ref(), event.clone())
                    .await
                    .map_err(|_| LlmAttemptFailure::Execution(LlmExecutionError::Unavailable))?;
            }
            events.push(event);
        }
        last_model_text(&events)
            .map(PipelineLlmRunOutcome::Completed)
            .ok_or(LlmAttemptFailure::Execution(LlmExecutionError::Unavailable))
    };
    match attempt_limit {
        Some((limit, bound_by_run_deadline)) => match tokio::time::timeout(limit, drive).await {
            Ok(outcome) => outcome,
            Err(_) => {
                if bound_by_run_deadline
                    || execution_deadline.is_some_and(|d| tokio::time::Instant::now() >= d)
                {
                    Err(LlmAttemptFailure::ExecutionDeadlineExceeded)
                } else {
                    Err(LlmAttemptFailure::NodeTimeout {
                        pre_output: !saw_visible_delta.load(Ordering::Acquire),
                    })
                }
            }
        },
        None => drive.await,
    }
}

fn recovery_refused_error() -> AdkError {
    AdkError::new(
        adk_rust::ErrorComponent::Agent,
        adk_rust::ErrorCategory::Unsupported,
        crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE,
        crate::protocol::output::RECOVERY_REFUSED_DETAIL,
    )
}

/// A tool of this node crossed its boundary in an earlier run without a
/// receipt: it is not repeated (the scoped call's registered refusal code).
fn may_have_started(node: &str) -> GraphError {
    GraphError::NodeExecutionFailed {
        node: node.to_owned(),
        message: format!(
            "{}: an earlier run started a tool of this node that may have changed data; it is \
             not repeated",
            crate::agents::pipeline::scoped_runtime::CALL_MAY_HAVE_STARTED_CODE
        ),
    }
}

fn node_failure(node: &str) -> GraphError {
    GraphError::NodeExecutionFailed {
        node: node.to_owned(),
        message: "the pipeline LLM node failed".to_owned(),
    }
}

fn last_model_text(events: &[adk_rust::Event]) -> Option<String> {
    let last = events.iter().rev().find(|event| {
        event.tool_progress_stream().is_none()
            && event.content().is_some_and(|content| {
                matches!(content.role.as_str(), "model" | "assistant")
                    && content
                        .parts
                        .iter()
                        .any(|part| part.text().is_some_and(|text| !text.is_empty()))
            })
    })?;
    // SSE events carry deltas with a stable model-turn ID. Keep streaming to
    // the browser, but return the whole final turn as the node's state output.
    // A 2.3.0 streamed terminal already restates the whole turn.
    let turn = events.iter().filter(|event| event.id == last.id);
    if let Some(complete) = turn
        .clone()
        .rfind(|event| crate::agents::events::restates_streamed_turn(event))
    {
        return Some(
            complete
                .content()
                .into_iter()
                .flat_map(|content| &content.parts)
                .filter_map(Part::text)
                .collect(),
        );
    }
    Some(
        turn.filter_map(adk_rust::Event::content)
            .flat_map(|content| &content.parts)
            .filter_map(Part::text)
            .collect(),
    )
}

fn normalize_replay_call_ids(
    content: &mut Content,
    invocation_id: &str,
) -> Result<(), LlmExecutionError> {
    if !valid_replay_identity(invocation_id) {
        return Err(LlmExecutionError::InvalidInputMapping);
    }
    let mut index = 0_usize;
    for part in &mut content.parts {
        if let Part::FunctionCall { name, id, .. } = part {
            if id.is_none() {
                *id = Some(format!("{invocation_id}_{name}_{index}"));
            }
            index += 1;
        }
    }
    replay_calls(content).map(|_| ())
}

/// The digest on the card of a call of an LLM node.
pub(crate) fn llm_card_digest(call_id: &str, tool_name: &str, arguments: &Value) -> Option<String> {
    confirmation_argument_digest(call_id, tool_name, arguments).ok()
}

fn confirmation_argument_digest(
    call_id: &str,
    tool_name: &str,
    arguments: &Value,
) -> Result<String, LlmExecutionError> {
    if !valid_replay_identity(call_id) || !valid_replay_identity(tool_name) {
        return Err(LlmExecutionError::InvalidInputMapping);
    }
    let fingerprint = tool_call_fingerprint(tool_name, arguments);
    if fingerprint.len() > MAX_LLM_REPLAY_BYTES {
        return Err(LlmExecutionError::ResourceExhausted);
    }
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(b"elitea.graph.llm.arguments.v1\0");
    digest_field(&mut context, call_id.as_bytes());
    digest_field(&mut context, fingerprint.as_bytes());
    Ok(format!("sha256:{}", hex(context.finish().as_ref())))
}

const PIPELINE_REPLAY_PENDING: u8 = 0;
const PIPELINE_REPLAY_EMITTED: u8 = 1;
const PIPELINE_REPLAY_DELEGATING: u8 = 2;

struct PipelineLlmReplayModel {
    delegate: Arc<dyn Llm>,
    state: AtomicU8,
    pending_content: Content,
}

#[async_trait]
impl Llm for PipelineLlmReplayModel {
    fn name(&self) -> &str {
        self.delegate.name()
    }

    fn schema_adapter(&self) -> &dyn SchemaAdapter {
        self.delegate.schema_adapter()
    }

    fn uses_interactions_api(&self) -> bool {
        self.delegate.uses_interactions_api()
    }

    async fn generate_content(
        &self,
        request: LlmRequest,
        stream_response: bool,
    ) -> adk_rust::Result<LlmResponseStream> {
        if self
            .state
            .compare_exchange(
                PIPELINE_REPLAY_PENDING,
                PIPELINE_REPLAY_EMITTED,
                Ordering::AcqRel,
                Ordering::Acquire,
            )
            .is_ok()
        {
            for call in replay_calls(&self.pending_content)
                .map_err(|_| AdkError::agent("the pipeline LLM replay is malformed"))?
            {
                if !request.tools.contains_key(call.tool_name) {
                    return Err(AdkError::agent(
                        "the pipeline LLM replay tool is unavailable",
                    ));
                }
            }
            tracing::debug!("re-emitting one checkpointed pipeline LLM tool turn through ADK");
            let response = LlmResponse {
                content: Some(self.pending_content.clone()),
                finish_reason: Some(FinishReason::Stop),
                turn_complete: true,
                ..LlmResponse::default()
            };
            return Ok(Box::pin(stream::once(async move { Ok(response) })));
        }
        if self.state.load(Ordering::Acquire) == PIPELINE_REPLAY_EMITTED {
            validate_replay_results(&request, &self.pending_content)?;
            self.state
                .store(PIPELINE_REPLAY_DELEGATING, Ordering::Release);
        }
        self.delegate
            .generate_content(request, stream_response)
            .await
    }
}

fn validate_replay_results(request: &LlmRequest, pending: &Content) -> adk_rust::Result<()> {
    for call in replay_calls(pending)
        .map_err(|_| AdkError::agent("the pipeline LLM replay is malformed"))?
    {
        let mut call_seen = false;
        let mut response_seen = false;
        for content in &request.contents {
            for part in &content.parts {
                match part {
                    Part::FunctionCall { name, id, args, .. }
                        if id.as_deref() == Some(call.call_id)
                            && name == call.tool_name
                            && args == call.arguments =>
                    {
                        call_seen = true;
                    }
                    Part::FunctionResponse {
                        function_response,
                        id,
                        ..
                    } if call_seen
                        && id.as_deref() == Some(call.call_id)
                        && function_response.name == call.tool_name =>
                    {
                        response_seen = true;
                    }
                    _ => {}
                }
            }
        }
        if !call_seen || !response_seen {
            return Err(AdkError::agent(
                "the checkpointed pipeline LLM tool turn has no exact result",
            ));
        }
    }
    Ok(())
}

#[derive(Clone)]
struct PipelineBlockedToolReplay {
    call_id: String,
    tool_name: String,
    arguments: Value,
    response: Value,
    confirmation_decision: ToolConfirmationDecision,
}

struct PipelineAuthorizationResult {
    replay: PipelineBlockedToolReplay,
}

#[async_trait]
impl Tool for PipelineAuthorizationResult {
    fn name(&self) -> &str {
        &self.replay.tool_name
    }
    fn description(&self) -> &'static str {
        "Return the validated toolkit authorization result."
    }
    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({"type": "object", "properties": {}, "additionalProperties": false}))
    }
    fn is_read_only(&self) -> bool {
        true
    }
    async fn execute(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        if context.function_call_id() != self.replay.call_id || arguments != self.replay.arguments {
            return Err(AdkError::agent(
                "authorization result does not match the checkpointed call",
            ));
        }
        Ok(self.replay.response.clone())
    }
}

struct PipelineBlockedToolset {
    name: String,
    inner: Arc<dyn Toolset>,
    blocked: Arc<BTreeMap<String, PipelineBlockedToolReplay>>,
}

#[async_trait]
impl Toolset for PipelineBlockedToolset {
    fn name(&self) -> &str {
        &self.name
    }

    async fn tools(
        &self,
        context: Arc<dyn ReadonlyContext>,
    ) -> adk_rust::Result<Vec<Arc<dyn Tool>>> {
        self.inner.tools(context).await.map(|tools| {
            tools
                .into_iter()
                .map(|inner| {
                    if self
                        .blocked
                        .values()
                        .any(|blocked| blocked.tool_name == inner.name())
                    {
                        Arc::new(PipelineBlockedTool {
                            inner,
                            blocked: Arc::clone(&self.blocked),
                        }) as Arc<dyn Tool>
                    } else {
                        inner
                    }
                })
                .collect()
        })
    }
}

struct PipelineBlockedTool {
    inner: Arc<dyn Tool>,
    blocked: Arc<BTreeMap<String, PipelineBlockedToolReplay>>,
}

#[async_trait]
impl Tool for PipelineBlockedTool {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn description(&self) -> &str {
        self.inner.description()
    }

    fn declaration(&self) -> Value {
        self.inner.declaration()
    }

    fn enhanced_description(&self) -> String {
        self.inner.enhanced_description()
    }

    fn is_long_running(&self) -> bool {
        self.inner.is_long_running()
    }

    fn is_builtin(&self) -> bool {
        self.inner.is_builtin()
    }

    fn parameters_schema(&self) -> Option<Value> {
        self.inner.parameters_schema()
    }

    fn response_schema(&self) -> Option<Value> {
        self.inner.response_schema()
    }

    fn required_scopes(&self) -> &[&str] {
        self.inner.required_scopes()
    }

    fn is_read_only(&self) -> bool {
        self.inner.is_read_only()
    }

    fn is_concurrency_safe(&self) -> bool {
        self.inner.is_concurrency_safe()
    }

    async fn execute(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let Some(blocked) = self.blocked.get(context.function_call_id()) else {
            return self.inner.execute(context, arguments).await;
        };
        if blocked.tool_name != self.inner.name() || blocked.arguments != arguments {
            return Err(AdkError::agent(
                "the blocked pipeline LLM tool call does not match its checkpointed replay",
            ));
        }
        let mut actions = context.actions();
        actions.tool_confirmation_decision = Some(blocked.confirmation_decision);
        context.set_actions(actions);
        Ok(blocked.response.clone())
    }
}

/// Bind the native ADK replay model and same-call structured block adapters.
pub(crate) fn prepare_pipeline_llm_replay(
    delegate: Arc<dyn Llm>,
    toolsets: Vec<Arc<dyn Toolset>>,
    replay: Option<&PipelineLlmReplayEnvelope>,
) -> (Arc<dyn Llm>, Vec<Arc<dyn Toolset>>) {
    let Some(replay) = replay else {
        return (delegate, toolsets);
    };
    let hidden = replay
        .decisions
        .values()
        .filter(|decision| decision.defer_confirmation && decision.is_authorization_proxy())
        .map(|decision| decision.tool_name.clone())
        .collect();
    let delegate = crate::toolkits::hide_model_tools(delegate, hidden);
    let model: Arc<dyn Llm> = Arc::new(PipelineLlmReplayModel {
        delegate,
        state: AtomicU8::new(PIPELINE_REPLAY_PENDING),
        pending_content: replay.pending_content(),
    });
    let blocked = replay
        .blocked_replays()
        .into_iter()
        .map(|blocked| (blocked.call_id.clone(), blocked))
        .collect::<BTreeMap<_, _>>();
    if blocked.is_empty() {
        return (model, toolsets);
    }
    let mut toolsets = toolsets;
    let authorized: Vec<Arc<dyn Tool>> = blocked
        .values()
        .filter(|blocked| {
            blocked.response["type"] == "mcp_auth_decision"
                && blocked.response["status"] == "authorized"
        })
        .map(|replay| {
            Arc::new(PipelineAuthorizationResult {
                replay: replay.clone(),
            }) as Arc<dyn Tool>
        })
        .collect();
    if !authorized.is_empty() {
        toolsets.push(Arc::new(adk_rust::tool::BasicToolset::new(
            "elitea_authorization_result",
            authorized,
        )));
    }
    let blocked = Arc::new(blocked);
    let toolsets = toolsets
        .into_iter()
        .map(|inner| {
            Arc::new(PipelineBlockedToolset {
                name: format!("{}-blocked", inner.name()),
                inner,
                blocked: Arc::clone(&blocked),
            }) as Arc<dyn Toolset>
        })
        .collect();
    (model, toolsets)
}

/// The placeholder keys `render_fstring` would look up in `template`.
fn fstring_keys(template: &str) -> Vec<&str> {
    let mut keys = Vec::new();
    let mut cursor = 0;
    while let Some(relative_open) = template[cursor..].find('{') {
        let open = cursor + relative_open;
        let Some(relative_end) = template[open + 1..].find('}') else {
            break;
        };
        let end = open + 1 + relative_end;
        let key = &template[open + 1..end];
        if valid_output_key(key)
            && key
                .bytes()
                .all(|byte| byte == b'_' || byte.is_ascii_alphanumeric())
        {
            keys.push(key);
            cursor = end + 1;
        } else {
            cursor = open + 1;
        }
    }
    keys
}

pub(super) fn render_fstring(template: &str, state: &State) -> Result<String, LlmExecutionError> {
    // #1916: the context view can be far larger than a rendered input.
    // Interpolated, it keeps its newest messages that fit beside everything
    // else the template renders: measured first with the view as `[]`.
    // A `chat_history` that is not a list renders as any other value.
    let (skeleton, uses) = render_fstring_counted(template, state, "[]")?;
    let Some(Value::Array(history)) = state.get("chat_history").filter(|_| uses > 0) else {
        return Ok(skeleton);
    };
    let budget = MAX_RENDERED_INPUT_BYTES.saturating_sub(skeleton.len() - 2 * uses) / uses;
    let fitting = newest_json_fitting(history, budget)?;
    render_fstring_counted(template, state, &fitting).map(|(rendered, _)| rendered)
}

/// Render `template`, with `{chat_history}` (when it is a list) as
/// `history`, and count how often it was.
fn render_fstring_counted(
    template: &str,
    state: &State,
    history: &str,
) -> Result<(String, usize), LlmExecutionError> {
    let mut uses = 0_usize;
    let mut rendered = String::with_capacity(template.len());
    let mut cursor = 0;
    while let Some(relative_open) = template[cursor..].find('{') {
        let open = cursor + relative_open;
        rendered.push_str(&template[cursor..open]);
        let Some(relative_end) = template[open + 1..].find('}') else {
            rendered.push_str(&template[open..]);
            cursor = template.len();
            break;
        };
        let end = open + 1 + relative_end;
        let key = &template[open + 1..end];
        if valid_output_key(key)
            && key
                .bytes()
                .all(|byte| byte == b'_' || byte.is_ascii_alphanumeric())
        {
            if let ("chat_history", Some(Value::Array(_))) = (key, state.get(key)) {
                uses += 1;
                rendered.push_str(history);
            } else if let Some(value) = state.get(key) {
                let value = normalize_mapping_value(value)?;
                rendered.push_str(&value);
            } else {
                rendered.push_str(&template[open..=end]);
            }
            cursor = end + 1;
        } else {
            rendered.push('{');
            cursor = open + 1;
        }
        if rendered.len() > MAX_RENDERED_INPUT_BYTES {
            return Err(LlmExecutionError::ResourceExhausted);
        }
    }
    if cursor < template.len() {
        rendered.push_str(&template[cursor..]);
    }
    if rendered.len() > MAX_RENDERED_INPUT_BYTES {
        return Err(LlmExecutionError::ResourceExhausted);
    }
    Ok((rendered, uses))
}

/// The newest items of `items` whose compact JSON array fits in `budget`
/// bytes, oldest first; the same bytes as `serde_json::to_string` when all
/// fit, `[]` when none does.
fn newest_json_fitting(items: &[Value], budget: usize) -> Result<String, LlmExecutionError> {
    let mut kept = Vec::new();
    // The brackets.
    let mut used = 2_usize;
    for item in items.iter().rev() {
        let encoded =
            serde_json::to_string(item).map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        let cost = encoded.len() + usize::from(!kept.is_empty());
        if used + cost > budget {
            break;
        }
        used += cost;
        kept.push(encoded);
    }
    kept.reverse();
    Ok(format!("[{}]", kept.join(",")))
}

pub(super) fn normalize_mapping_value(value: &Value) -> Result<String, LlmExecutionError> {
    match value {
        Value::String(value) => Ok(value.clone()),
        value => serde_json::to_string(value).map_err(|_| LlmExecutionError::InvalidInputMapping),
    }
}

fn value_as_bounded_text(value: &Value) -> Result<String, LlmExecutionError> {
    let text = normalize_mapping_value(value)?;
    if text.len() > MAX_RENDERED_INPUT_BYTES || text.contains('\0') {
        return Err(LlmExecutionError::ResourceExhausted);
    }
    Ok(text)
}

pub(super) fn parse_messages(value: &Value) -> Result<Vec<Content>, LlmExecutionError> {
    let values = value
        .as_array()
        .ok_or(LlmExecutionError::InvalidInputMapping)?;
    if values.len() > MAX_NODE_VARIABLES * 16 {
        return Err(LlmExecutionError::ResourceExhausted);
    }
    values
        .iter()
        .map(|message| {
            let object = message
                .as_object()
                .ok_or(LlmExecutionError::InvalidInputMapping)?;
            let role = object
                .get("role")
                .and_then(Value::as_str)
                .filter(|role| matches!(*role, "user" | "assistant" | "model" | "tool"))
                .ok_or(LlmExecutionError::InvalidInputMapping)?;
            let role = if role == "assistant" { "model" } else { role };
            parse_message_content(role, object.get("content"))
        })
        .collect()
}

fn parse_message_content(role: &str, value: Option<&Value>) -> Result<Content, LlmExecutionError> {
    let value = value.ok_or(LlmExecutionError::InvalidInputMapping)?;
    if value.is_string() {
        let text = value_as_bounded_text(value)?;
        if text.is_empty() {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        return Ok(Content::new(role).with_text(text));
    }
    let blocks = value
        .as_array()
        .filter(|blocks| blocks.len() <= MAX_NODE_VARIABLES * 4)
        .ok_or(LlmExecutionError::InvalidInputMapping)?;
    let mut content = Content::new(role);
    let mut total_bytes = 0_usize;
    for block in blocks {
        let text = match block {
            Value::String(_) => value_as_bounded_text(block)?,
            Value::Object(block) => {
                let block_type = block.get("type").and_then(Value::as_str).unwrap_or("text");
                if !matches!(block_type, "text" | "input_text" | "output_text") {
                    // Images and tool-call/result blocks need their exact ADK
                    // part authority; serializing them as prompt text would be
                    // a lossy and potentially privileged conversion.
                    return Err(LlmExecutionError::InvalidInputMapping);
                }
                block
                    .get("text")
                    .map(value_as_bounded_text)
                    .transpose()?
                    .ok_or(LlmExecutionError::InvalidInputMapping)?
            }
            _ => return Err(LlmExecutionError::InvalidInputMapping),
        };
        if text.is_empty() {
            continue;
        }
        total_bytes = total_bytes
            .checked_add(text.len())
            .ok_or(LlmExecutionError::ResourceExhausted)?;
        if total_bytes > MAX_RENDERED_INPUT_BYTES {
            return Err(LlmExecutionError::ResourceExhausted);
        }
        content = content.with_text(text);
    }
    if content.parts.is_empty() {
        return Err(LlmExecutionError::InvalidInputMapping);
    }
    Ok(content)
}

struct PipelineLlmInvocationContext {
    invocation_id: String,
    user_content: Content,
    agent: Arc<dyn Agent>,
    session: PipelineLlmSession,
    run_config: adk_rust::RunConfig,
    parent: Option<Arc<dyn InvocationContext>>,
    ended: AtomicBool,
    user_id: String,
    app_name: String,
    branch: String,
}

impl PipelineLlmInvocationContext {
    fn new(
        session_id: &str,
        mut input: LlmExecutionInput,
        agent: Arc<dyn Agent>,
        parent: Option<Arc<dyn InvocationContext>>,
        replay: Option<&PipelineLlmReplayEnvelope>,
        inherit_root_instructions: bool,
    ) -> Result<Self, LlmExecutionError> {
        let (user_id, app_name, branch, mut run_config) = parent.as_ref().map_or_else(
            || {
                (
                    "graph_user".to_owned(),
                    "graph_app".to_owned(),
                    "main".to_owned(),
                    adk_rust::RunConfig::default(),
                )
            },
            |parent| {
                (
                    parent.user_id().to_owned(),
                    parent.app_name().to_owned(),
                    if parent.branch().is_empty() {
                        agent.name().to_owned()
                    } else {
                        format!("{}.{}", parent.branch(), agent.name())
                    },
                    parent.run_config().clone(),
                )
            },
        );
        if let Some(replay) = replay {
            replay.apply_run_config(&mut run_config);
        } else {
            // LlmAgent replaces the last user entry with the current input.
            // A fresh node must append it first, preserving previous user turns.
            // A replay transcript already contains this exact original task.
            input.history.push(input.task.clone());
        }
        let instruction_state = replay
            .map_or_else(
                || {
                    parent.as_ref().map_or_else(
                        || Ok(std::collections::HashMap::new()),
                        |parent| {
                            crate::agents::instruction_authority::inherited_pipeline_state(
                                parent.as_ref(),
                                session_id,
                                agent.name(),
                                inherit_root_instructions,
                            )
                        },
                    )
                },
                |replay| Ok(replay.instruction_state.clone()),
            )
            .map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        Ok(Self {
            invocation_id: format!(
                "{session_id}:{}:{}",
                agent.name(),
                LLM_INVOCATION_SEQUENCE.fetch_add(1, Ordering::Relaxed)
            ),
            user_content: input.task.into_content(),
            agent,
            session: PipelineLlmSession::new(
                session_id,
                &app_name,
                &user_id,
                input
                    .history
                    .into_iter()
                    .map(ModelContent::into_content)
                    .collect(),
                instruction_state,
            ),
            run_config,
            parent,
            ended: AtomicBool::new(false),
            user_id,
            app_name,
            branch,
        })
    }
}

impl adk_rust::ReadonlyContext for PipelineLlmInvocationContext {
    fn invocation_id(&self) -> &str {
        &self.invocation_id
    }
    fn agent_name(&self) -> &str {
        self.agent.name()
    }
    fn user_id(&self) -> &str {
        &self.user_id
    }
    fn app_name(&self) -> &str {
        &self.app_name
    }
    fn session_id(&self) -> &str {
        &self.session.id
    }
    fn branch(&self) -> &str {
        &self.branch
    }
    fn state(&self) -> Option<&dyn adk_rust::State> {
        Some(&self.session.state)
    }
    fn user_content(&self) -> &Content {
        &self.user_content
    }
}

#[async_trait]
impl adk_rust::CallbackContext for PipelineLlmInvocationContext {
    fn artifacts(&self) -> Option<Arc<dyn adk_rust::Artifacts>> {
        self.parent.as_ref().and_then(|parent| parent.artifacts())
    }

    fn shared_state(&self) -> Option<Arc<adk_rust::SharedState>> {
        self.parent
            .as_ref()
            .and_then(|parent| parent.shared_state())
    }
}

#[async_trait]
impl InvocationContext for PipelineLlmInvocationContext {
    fn agent(&self) -> Arc<dyn Agent> {
        self.agent.clone()
    }
    fn memory(&self) -> Option<Arc<dyn adk_rust::Memory>> {
        self.parent.as_ref().and_then(|parent| parent.memory())
    }
    fn session(&self) -> &dyn adk_rust::Session {
        &self.session
    }
    fn run_config(&self) -> &adk_rust::RunConfig {
        &self.run_config
    }
    fn end_invocation(&self) {
        self.ended.store(true, Ordering::Release);
        if let Some(parent) = &self.parent {
            parent.end_invocation();
        }
    }
    fn ended(&self) -> bool {
        self.ended.load(Ordering::Acquire)
            || self.parent.as_ref().is_some_and(|parent| parent.ended())
    }
    fn is_cancelled(&self) -> bool {
        self.parent
            .as_ref()
            .is_some_and(|parent| parent.is_cancelled())
    }
    fn user_scopes(&self) -> Vec<String> {
        self.parent
            .as_ref()
            .map(|parent| parent.user_scopes())
            .unwrap_or_default()
    }
    fn request_metadata(&self) -> std::collections::HashMap<String, Value> {
        self.parent
            .as_ref()
            .map(|parent| parent.request_metadata())
            .unwrap_or_default()
    }
    async fn get_secret(&self, name: &str) -> adk_rust::Result<Option<String>> {
        match &self.parent {
            Some(parent) => parent.get_secret(name).await,
            None => Ok(None),
        }
    }
    async fn get_secret_for(
        &self,
        request: &adk_rust::SecretRequest,
    ) -> adk_rust::Result<Option<String>> {
        match &self.parent {
            Some(parent) => parent.get_secret_for(request).await,
            None => Ok(None),
        }
    }
}

struct PipelineLlmSession {
    id: String,
    app_name: String,
    user_id: String,
    state: PipelineLlmSessionState,
    history: std::sync::RwLock<Vec<Content>>,
}

impl PipelineLlmSession {
    fn new(
        id: &str,
        app_name: &str,
        user_id: &str,
        history: Vec<Content>,
        instruction_state: std::collections::HashMap<String, Value>,
    ) -> Self {
        Self {
            id: id.to_owned(),
            app_name: app_name.to_owned(),
            user_id: user_id.to_owned(),
            state: PipelineLlmSessionState {
                values: std::sync::RwLock::new(instruction_state),
            },
            history: std::sync::RwLock::new(history),
        }
    }
}

impl adk_rust::Session for PipelineLlmSession {
    fn id(&self) -> &str {
        &self.id
    }
    fn app_name(&self) -> &str {
        &self.app_name
    }
    fn user_id(&self) -> &str {
        &self.user_id
    }
    fn state(&self) -> &dyn adk_rust::State {
        &self.state
    }
    fn conversation_history(&self) -> Vec<Content> {
        self.history
            .read()
            .map_or_else(|_| Vec::new(), |history| history.clone())
    }
    fn append_to_history(&self, content: Content) {
        if let Ok(mut history) = self.history.write() {
            history.push(content);
        }
    }
}

#[derive(Default)]
struct PipelineLlmSessionState {
    values: std::sync::RwLock<std::collections::HashMap<String, Value>>,
}

impl adk_rust::State for PipelineLlmSessionState {
    fn get(&self, key: &str) -> Option<Value> {
        self.values.read().ok()?.get(key).cloned()
    }
    fn set(&mut self, key: String, value: Value) {
        if adk_rust::validate_state_key(&key).is_ok()
            && let Ok(mut values) = self.values.write()
        {
            values.insert(key, value);
        }
    }
    fn all(&self) -> std::collections::HashMap<String, Value> {
        self.values.read().map_or_else(
            |_| std::collections::HashMap::new(),
            |values| values.clone(),
        )
    }
}

fn validate_input_mapping(
    raw: BTreeMap<String, RawInputMapping>,
) -> Result<BTreeMap<String, LlmInputMapping>, LlmConfigurationError> {
    if raw.is_empty() {
        return Ok(BTreeMap::from([(
            "messages".to_owned(),
            LlmInputMapping::Variable("messages".to_owned()),
        )]));
    }
    let mut mapping = BTreeMap::new();
    for (key, value) in raw {
        if !matches!(
            key.as_str(),
            "system" | "task" | "chat_history" | "messages"
        ) {
            return Err(LlmConfigurationError::Unsupported(
                "the LLM input mapping contains an unsupported field",
            ));
        }
        let admitted = match value.kind.as_str() {
            "fixed" => {
                ensure_bounded_mapping_value(&value.value)?;
                LlmInputMapping::Fixed(value.value)
            }
            "variable" => {
                let key = bounded_mapping_text(&value.value)?;
                if !valid_output_key(key) {
                    return Err(LlmConfigurationError::Invalid(
                        "an LLM variable mapping is malformed",
                    ));
                }
                LlmInputMapping::Variable(key.to_owned())
            }
            "fstring" => {
                let template = bounded_mapping_text(&value.value)?;
                LlmInputMapping::Template(template.to_owned())
            }
            _ => {
                return Err(LlmConfigurationError::Unsupported(
                    "the LLM input mapping type is not supported",
                ));
            }
        };
        mapping.insert(key, admitted);
    }
    Ok(mapping)
}

fn validate_tool_selections(
    raw: BTreeMap<String, Vec<String>>,
) -> Result<Vec<LlmToolkitSelection>, LlmConfigurationError> {
    let mut selections = Vec::with_capacity(raw.len());
    for (alias, tools) in raw {
        if !valid_output_key(&alias) || tools.len() > MAX_TOOLS_PER_TOOLKIT {
            return Err(LlmConfigurationError::ResourceExhausted);
        }
        // The UI can retain a toolkit key after its final tool is deselected.
        // It grants no capability and must not cause credential redemption or
        // MCP discovery merely because the empty key survived in YAML.
        if tools.is_empty() {
            continue;
        }
        let mut local_names = BTreeSet::new();
        for tool in &tools {
            if !valid_output_key(tool) || !local_names.insert(tool.as_str()) {
                return Err(LlmConfigurationError::Invalid(
                    "LLM tool names must be valid and unique within each selected toolkit",
                ));
            }
        }
        selections.push(LlmToolkitSelection { alias, tools });
    }
    Ok(selections)
}

fn validate_unique(values: &[String]) -> Result<(), LlmConfigurationError> {
    let mut seen = BTreeSet::new();
    if values.iter().any(|value| !seen.insert(value.as_str())) {
        return Err(LlmConfigurationError::Invalid(
            "LLM node variables must be unique within each field",
        ));
    }
    Ok(())
}

fn bounded_mapping_text(value: &Value) -> Result<&str, LlmConfigurationError> {
    value
        .as_str()
        .filter(|value| value.len() <= MAX_MAPPING_TEXT_BYTES && !value.contains('\0'))
        .ok_or(LlmConfigurationError::Invalid(
            "an LLM input mapping value is malformed",
        ))
}

fn ensure_bounded_mapping_value(value: &Value) -> Result<(), LlmConfigurationError> {
    let encoded = serde_json::to_vec(value).map_err(|_| {
        LlmConfigurationError::Invalid("an LLM fixed input mapping value is malformed")
    })?;
    if encoded.len() > MAX_MAPPING_TEXT_BYTES {
        return Err(LlmConfigurationError::ResourceExhausted);
    }
    Ok(())
}

fn state_type_schema(kind: &str) -> Result<Value, LlmConfigurationError> {
    let schema = match kind {
        "str" => json!({"type": "string"}),
        "int" => json!({"type": "integer"}),
        "float" => json!({"type": "number"}),
        "bool" => json!({"type": "boolean"}),
        "list" => json!({"type": "array"}),
        "dict" => json!({"type": "object"}),
        _ => {
            return Err(LlmConfigurationError::Unsupported(
                "an LLM output uses an unsupported state type",
            ));
        }
    };
    Ok(schema)
}

fn state_value_matches(kind: &str, value: &Value) -> bool {
    match kind {
        "str" => value.is_string(),
        "int" => value.as_i64().is_some() || value.as_u64().is_some(),
        "float" => value.as_f64().is_some_and(f64::is_finite),
        "bool" => value.is_boolean(),
        "list" => value.is_array(),
        "dict" => value.is_object(),
        _ => false,
    }
}

fn digest_field(context: &mut digest::Context, value: &[u8]) {
    context.update(&(value.len() as u64).to_be_bytes());
    context.update(value);
}

fn copy_digest(value: &[u8]) -> [u8; 32] {
    let mut digest = [0_u8; 32];
    digest.copy_from_slice(value);
    digest
}

fn hex(bytes: &[u8]) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    let mut output = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        output.push(char::from(DIGITS[usize::from(byte >> 4)]));
        output.push(char::from(DIGITS[usize::from(byte & 0x0f)]));
    }
    output
}

#[derive(Debug, Error)]
pub(crate) enum LlmConfigurationError {
    #[error("the LLM node YAML is malformed")]
    MalformedYaml {
        #[source]
        source: serde_yaml_ng::Error,
    },
    #[error("{0}")]
    Invalid(&'static str),
    #[error("{0}")]
    Unsupported(&'static str),
    #[error("the LLM node exceeds its resource bound")]
    ResourceExhausted,
}

#[derive(Clone, Copy, Debug, Eq, Error, PartialEq)]
pub(crate) enum LlmExecutionError {
    #[error("the LLM input mapping is invalid")]
    InvalidInputMapping,
    #[error("the LLM structured output is invalid")]
    InvalidStructuredOutput,
    #[error("the LLM output exceeds its resource bound")]
    ResourceExhausted,
    /// A text of the prompt is over its bound (issue #4243). `bytes` is what
    /// was measured when the bound was passed.
    #[error("the prompt has {bytes} bytes or more; the limit is {limit} bytes")]
    PromptTooLarge { bytes: usize, limit: usize },
    #[error("the LLM runtime is unavailable")]
    Unavailable,
    /// A tool crossed its boundary in an earlier run without a receipt.
    #[error("an earlier run may have started a tool of this node")]
    MayHaveStarted,
}

#[cfg(test)]
#[path = "llm_scope_tests.rs"]
mod scope_tests;

#[cfg(test)]
#[path = "llm_boundary_resume_tests.rs"]
mod boundary_resume_tests;
