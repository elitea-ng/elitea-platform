//! The question of the discovery floor (ADR-0080) before a pipeline node that
//! is not a tool call: `code`, `http` and `db`.
//!
//! The gate wraps the node, outside its recovery journal: nothing of the node
//! runs, and no attempt is journalled, before a person approves. The pause and
//! its resume entry are those of a direct tool node, so the same card, the
//! same ledger row and the same continuation serve both.
//!
//! The decision binds the exact visit: the node's definition, the step, and
//! every input the node reads. The card shows a shortened copy of the inputs;
//! the digest covers them whole, and the database a `db` node goes to.

use std::collections::BTreeMap;
use std::sync::Arc;

use adk_rust::graph::{GraphError, Node, NodeContext, NodeOutput, State, StateSchema};
use async_trait::async_trait;
use elitea_agent_runtime::graph::db_action::DbActionNodeDefinition;
use elitea_agent_runtime::graph::http_action::HttpActionNodeDefinition;
use elitea_agent_runtime::graph::node_settings::{EXECUTED_ONCE_KEY, executed_once};
use ring::digest;
use serde_json::{Map, Value, json};

use super::code::{CodeLanguage, CodeNodeDefinition};
use super::compiler::AdmittedNodeSettings;
use super::direct_tool::{
    DIRECT_TOOL_RESUME_STATE_KEY, GuardedNodeCall, SensitiveDirectToolDecision, argument_digest,
    blocked_node_output,
};
use crate::toolkits::{SensitiveToolPolicy, ToolAdmissionPolicy};

/// The longest text of one shown value.
const MAX_SHOWN_VALUE_BYTES: usize = 1_024;
/// The shown code of a `code` node: the thing a person judges, so it gets
/// more room than an input.
const MAX_SHOWN_CODE_BYTES: usize = 6 * 1_024;
/// All shown inputs together. A fan-out card holds at most 16 KiB.
const MAX_SHOWN_INPUT_BYTES: usize = 4 * 1_024;
const INPUT_DIGEST_DOMAIN: &[u8] = b"elitea.graph.floor-gate.input.v1\0";

/// The node a gate asks about.
#[derive(Clone)]
pub(super) enum FloorSubject {
    Code(CodeNodeDefinition),
    Http(HttpActionNodeDefinition),
    /// The node, and the database its frozen rule goes to.
    Db(DbActionNodeDefinition, String),
}

impl FloorSubject {
    pub(super) const fn node_type(&self) -> &'static str {
        match self {
            Self::Code(_) => "code",
            Self::Http(_) => "http",
            Self::Db(..) => "db",
        }
    }

    fn id(&self) -> &str {
        match self {
            Self::Code(node) => node.id(),
            Self::Http(node) => node.id(),
            Self::Db(node, _) => node.id(),
        }
    }

    fn input_keys(&self) -> &[String] {
        match self {
            Self::Code(node) => node.input_keys(),
            Self::Http(node) => node.input_keys(),
            Self::Db(node, _) => node.input_keys(),
        }
    }

    fn definition_digest(&self) -> [u8; 32] {
        match self {
            Self::Code(node) => node.validated_digest(),
            Self::Http(node) => node.config_digest(),
            Self::Db(node, _) => node.config_digest(),
        }
    }

    /// Where the node goes, for the card. An `http` node names no
    /// destination: Main holds the rule of its operation and sends the worker
    /// the name of the rule only.
    fn target(&self) -> Option<String> {
        match self {
            Self::Db(_, target) => Some(target.clone()),
            Self::Code(_) | Self::Http(_) => None,
        }
    }

    /// What the node does, for the card, and the text that a digest of the
    /// inputs alone does not cover.
    fn shown(
        &self,
        state: &State,
        types: &BTreeMap<String, String>,
    ) -> Result<(Map<String, Value>, Vec<u8>), GraphError> {
        let mut shown = Map::new();
        let mut bound = Vec::new();
        match self {
            Self::Code(node) => {
                let source = node
                    .resolve_source(state, types)
                    .map_err(|reason| refused(node.id(), reason))?;
                bound.extend_from_slice(source.source().as_bytes());
                shown.insert(
                    "language".to_owned(),
                    Value::String(language_name(node.language()).to_owned()),
                );
                shown.insert(
                    "code".to_owned(),
                    Value::String(shortened(source.source(), MAX_SHOWN_CODE_BYTES)),
                );
            }
            Self::Http(node) => {
                shown.insert(
                    "operation".to_owned(),
                    Value::String(shortened(node.operation(), MAX_SHOWN_VALUE_BYTES)),
                );
            }
            Self::Db(node, target) => {
                bound.extend_from_slice(target.as_bytes());
                shown.insert(
                    "operation".to_owned(),
                    Value::String(shortened(node.operation(), MAX_SHOWN_VALUE_BYTES)),
                );
                shown.insert(
                    "mode".to_owned(),
                    Value::String(node.mode().as_str().to_owned()),
                );
                let statements = node
                    .statements()
                    .iter()
                    .map(|statement| statement.sql.as_str())
                    .collect::<Vec<_>>()
                    .join(";\n");
                shown.insert(
                    "statements".to_owned(),
                    Value::String(shortened(&statements, MAX_SHOWN_CODE_BYTES)),
                );
            }
        }
        Ok((shown, bound))
    }
}

/// What the gate does with this visit of the node.
enum FloorAnswer {
    /// The question, or the end of a declined run.
    Stop(NodeOutput),
    /// Approved: the resume entries that stay after this one is used.
    Run(Value),
}

/// The floor's question for one node.
#[derive(Clone)]
pub(super) struct FloorQuestion {
    policy: SensitiveToolPolicy,
    subject: FloorSubject,
    types: BTreeMap<String, String>,
    execute_once: bool,
}

impl FloorQuestion {
    /// `None` when the run is not under the floor.
    pub(super) fn of(
        policy: Option<&Arc<ToolAdmissionPolicy>>,
        subject: FloorSubject,
        types: &BTreeMap<String, String>,
        settings: Option<&AdmittedNodeSettings>,
    ) -> Option<Self> {
        let policy = policy?.floor_pipeline_node(subject.node_type(), subject.id())?;
        Some(Self {
            policy,
            subject,
            types: types.clone(),
            execute_once: settings.is_some_and(|admitted| admitted.settings.execute_once),
        })
    }

    fn decide(&self, context: &NodeContext) -> Result<FloorAnswer, GraphError> {
        let node = self.subject.id();
        let (mut shown, bound) = self.subject.shown(&context.state, &self.types)?;
        let inputs: BTreeMap<&str, &Value> = self
            .subject
            .input_keys()
            .iter()
            .filter_map(|key| context.state.get(key).map(|value| (key.as_str(), value)))
            .collect();
        let encoded = serde_json::to_vec(&inputs)
            .map_err(|_| refused(node, "the node's inputs are not serializable"))?;
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(INPUT_DIGEST_DOMAIN);
        for part in [bound.as_slice(), encoded.as_slice()] {
            hash.update(&u64::try_from(part.len()).unwrap_or(u64::MAX).to_be_bytes());
            hash.update(part);
        }
        let call_id = format!("pipeline:{node}:{}", context.step);
        let argument_digest = argument_digest(
            &call_id,
            node,
            &json!({ "inputs_sha256": hex(hash.finish().as_ref()) }),
        )
        .map_err(|_| refused(node, "the node's inputs could not be bound to the question"))?;
        if !inputs.is_empty() {
            shown.insert("inputs".to_owned(), shown_inputs(node, &inputs)?);
        }
        let decision = GuardedNodeCall {
            node,
            tool: node,
            definition_digest: &format!("sha256:{}", hex(&self.subject.definition_digest())),
            call_id: &call_id,
            argument_digest: &argument_digest,
            shown: &Value::Object(shown),
            target: self.subject.target(),
            policy: &self.policy,
        }
        .decide(context)
        .map_err(|_| {
            refused(
                node,
                "the saved decision does not match this visit of the node",
            )
        })?;
        Ok(match decision {
            SensitiveDirectToolDecision::Pause(data) => FloorAnswer::Stop(
                NodeOutput::interrupt_with_data(self.policy.policy_message(), data),
            ),
            SensitiveDirectToolDecision::Approve(remaining) => FloorAnswer::Run(remaining),
            SensitiveDirectToolDecision::Block {
                remaining,
                result,
                message,
            } => FloorAnswer::Stop(blocked_node_output(
                &call_id, node, remaining, &result, &message,
            )),
        })
    }
}

const fn language_name(language: CodeLanguage) -> &'static str {
    match language {
        CodeLanguage::Python => "python",
        CodeLanguage::JavaScript => "javascript",
        CodeLanguage::TypeScript => "typescript",
        CodeLanguage::Rust => "rust",
    }
}

fn refused(node: &str, message: &str) -> GraphError {
    GraphError::NodeExecutionFailed {
        node: node.to_owned(),
        message: format!("The question before the node could not be asked: {message}."),
    }
}

fn shown_inputs(node: &str, inputs: &BTreeMap<&str, &Value>) -> Result<Value, GraphError> {
    let mut shown = Map::new();
    let mut used = 0_usize;
    for (key, value) in inputs {
        // Masked by key before a nested value becomes text.
        let masked = crate::agents::events::mask_sensitive_arguments(
            &Value::Object(Map::from_iter([((*key).to_owned(), (*value).clone())])),
            0,
        )
        .map_err(|_| refused(node, "an input is nested too deeply"))?;
        let text = match &masked[*key] {
            Value::String(text) => shortened(text, MAX_SHOWN_VALUE_BYTES),
            value => shortened(&value.to_string(), MAX_SHOWN_VALUE_BYTES),
        };
        used = used.saturating_add(key.len()).saturating_add(text.len());
        if used > MAX_SHOWN_INPUT_BYTES {
            shown.insert("…".to_owned(), Value::String("…".to_owned()));
            break;
        }
        shown.insert((*key).to_owned(), Value::String(text));
    }
    Ok(Value::Object(shown))
}

/// `text` cut so that its JSON form stays within `limit` bytes, with a mark
/// when something is missing.
fn shortened(text: &str, limit: usize) -> String {
    let mut used = 0_usize;
    for (index, character) in text.char_indices() {
        used += match character {
            '"' | '\\' | '\n' | '\r' | '\t' => 2,
            character if character.is_control() => 6,
            character => character.len_utf8(),
        };
        if used > limit {
            return format!("{}…", &text[..index]);
        }
    }
    text.to_owned()
}

fn hex(bytes: &[u8]) -> String {
    crate::sandbox::code_recovery::hex(bytes)
}

/// A node that asks before it runs when the run is under the floor, and the
/// plain node otherwise.
pub(super) struct FloorGateNode {
    inner: Box<dyn Node>,
    question: Option<FloorQuestion>,
}

impl FloorGateNode {
    pub(super) fn new(inner: impl Node + 'static, question: Option<FloorQuestion>) -> Self {
        Self {
            inner: Box::new(inner),
            question,
        }
    }
}

#[async_trait]
impl Node for FloorGateNode {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn description(&self) -> &str {
        self.inner.description()
    }

    fn capabilities(&self) -> adk_rust::AgentCapabilities {
        self.inner.capabilities()
    }

    fn validate(&self) -> Result<(), GraphError> {
        self.inner.validate()
    }

    fn validate_against(&self, parent: &StateSchema) -> Result<(), GraphError> {
        self.inner.validate_against(parent)
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        let Some(question) = &self.question else {
            return self.inner.execute(context).await;
        };
        // A node that ran once in this run does nothing on a later visit.
        if question.execute_once
            && executed_once(context.state.get(EXECUTED_ONCE_KEY), self.name()).is_some()
        {
            return self.inner.execute(context).await;
        }
        match question.decide(context)? {
            FloorAnswer::Stop(output) => Ok(output),
            FloorAnswer::Run(remaining) => {
                let output = self.inner.execute(context).await?;
                if output.interrupt.is_some() {
                    return Ok(output);
                }
                Ok(output.with_update(DIRECT_TOOL_RESUME_STATE_KEY, remaining))
            }
        }
    }
}

#[cfg(test)]
#[path = "floor_gate_tests.rs"]
pub(in crate::agents) mod tests;
