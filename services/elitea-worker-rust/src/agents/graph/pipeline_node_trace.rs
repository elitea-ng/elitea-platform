//! Bounded, reload-durable pipeline node and terminal state trace contracts
//! (`pipeline_node_v1`, `pipeline_state_v1`).

use std::collections::BTreeMap;

use adk_rust::{
    Event,
    graph::{END, GraphError, Node, NodeContext, NodeOutput, State},
};
use async_trait::async_trait;
use chrono::{DateTime, Utc};
use ring::digest;
use serde::{Deserialize, Serialize};
use serde_json::Value;

use super::{
    node_events::{
        PIPELINE_NODE_EVENT_SCOPE_STATE_KEY, PipelineNodeEventScope, PipelineNodeEventSender,
    },
    state_modifier_trace::{is_omitted_trace_state_key, sanitize_and_bound_json_map},
};

pub(crate) const PIPELINE_NODE_TRACE_METADATA_KEY: &str = "elitea.pipeline.node.v1";
pub(crate) const PIPELINE_STATE_METADATA_KEY: &str = "elitea.pipeline.state.v1";
const MAX_METADATA_BYTES: usize = 2048;
pub(crate) const MAX_PIPELINE_NODE_OUTPUT_BYTES: usize = 20 * 1024;
pub(crate) const MAX_PIPELINE_STATE_OUTPUT_BYTES: usize = 24 * 1024;
const MAX_CHANGED_KEYS: usize = 64;
const MAX_STATE_KEYS: usize = 256;
const MAX_ITEM_COUNT: usize = 100_000;
const PIPELINE_NODE_DOMAIN: &[u8] = b"elitea.graph.pipeline.node.v1\0";
const PIPELINE_STATE_DOMAIN: &[u8] = b"elitea.graph.pipeline.state.v1\0";

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub(crate) enum PipelineTraceNodeType {
    Router,
    Decision,
    StateModifier,
    SplitOut,
    Aggregate,
    Printer,
}

impl PipelineTraceNodeType {
    pub(crate) const fn wire_name(self) -> &'static str {
        match self {
            Self::Router => "router",
            Self::Decision => "decision",
            Self::StateModifier => "state_modifier",
            Self::SplitOut => "split_out",
            Self::Aggregate => "aggregate",
            Self::Printer => "printer",
        }
    }
}

#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PipelineNodeV1 {
    pub(crate) revision: u8,
    pub(crate) node_type: PipelineTraceNodeType,
    pub(crate) node_id: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) selected_branch: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) target_node: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) changed_keys: Option<Vec<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) item_count: Option<usize>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) detail: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) transition: Option<String>,
}

impl PipelineNodeV1 {
    pub(crate) fn run_id(&self, graph_thread_id: &str, graph_step: &str) -> String {
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(PIPELINE_NODE_DOMAIN);
        for field in [
            self.node_type.wire_name(),
            self.node_id.as_str(),
            graph_thread_id,
            graph_step,
        ] {
            hash.update(&(field.len() as u64).to_be_bytes());
            hash.update(field.as_bytes());
        }
        format!("pipeline-node-{}", hex(hash.finish().as_ref()))
    }

    pub(crate) fn validate(&self) -> Result<(), GraphError> {
        if self.revision != 1 || !super::yaml::valid_graph_id(&self.node_id) {
            return Err(invalid());
        }
        if let Some(branch) = &self.selected_branch
            && !identity(branch, 256)
        {
            return Err(invalid());
        }
        if let Some(target) = &self.target_node
            && !valid_target(target)
        {
            return Err(invalid());
        }
        if let Some(transition) = &self.transition
            && !valid_target(transition)
        {
            return Err(invalid());
        }
        if let Some(detail) = &self.detail
            && !identity(detail, 256)
        {
            return Err(invalid());
        }
        if let Some(count) = self.item_count
            && count > MAX_ITEM_COUNT
        {
            return Err(invalid());
        }
        if let Some(keys) = &self.changed_keys {
            if keys.len() > MAX_CHANGED_KEYS {
                return Err(invalid());
            }
            for key in keys {
                if !identity(key, 128) || is_omitted_trace_state_key(key) {
                    return Err(invalid());
                }
            }
        }
        let wrapped = serde_json::json!({
            "langgraph_node": &self.node_id,
            "original_name": &self.node_id,
            "node_type": self.node_type.wire_name(),
            "pipeline_node_v1": self,
        });
        let encoded_len = serde_json::to_vec(&wrapped).map_or(usize::MAX, |bytes| bytes.len());
        if encoded_len > MAX_METADATA_BYTES {
            return Err(invalid());
        }
        Ok(())
    }
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PipelineNodeTraceEvent {
    pub(crate) node: PipelineNodeV1,
    pub(crate) graph_thread_id: String,
    pub(crate) graph_step: String,
    pub(crate) output_json: String,
    pub(crate) started_at: DateTime<Utc>,
}

impl PipelineNodeTraceEvent {
    pub(crate) fn from_event(event: &Event) -> Result<Option<Self>, GraphError> {
        let Some(encoded) = event
            .provider_metadata
            .get(PIPELINE_NODE_TRACE_METADATA_KEY)
        else {
            return Ok(None);
        };
        if encoded.len() > MAX_METADATA_BYTES + MAX_PIPELINE_NODE_OUTPUT_BYTES * 6 + 2048
            || event.content().is_some()
            || !event.llm_response.partial
            || event.llm_response.turn_complete
            || !event.actions.state_delta.is_empty()
        {
            return Err(invalid());
        }
        let parsed: Self = serde_json::from_str(encoded).map_err(|_| invalid())?;
        parsed.node.validate()?;
        if !identity(&parsed.graph_thread_id, 1024)
            || !decimal(&parsed.graph_step)
            || parsed.output_json.len() > MAX_PIPELINE_NODE_OUTPUT_BYTES
            || event.timestamp < parsed.started_at
        {
            return Err(invalid());
        }
        Ok(Some(parsed))
    }

    fn into_event(self, node_id: &str) -> Result<Event, GraphError> {
        self.node.validate()?;
        if !identity(&self.graph_thread_id, 1024)
            || !decimal(&self.graph_step)
            || self.output_json.len() > MAX_PIPELINE_NODE_OUTPUT_BYTES
        {
            return Err(invalid());
        }
        let encoded = serde_json::to_string(&self).map_err(|_| invalid())?;
        let mut event = Event::new(format!("pipeline_node_trace_{node_id}"));
        event.timestamp = Utc::now().max(self.started_at);
        event.llm_response.partial = true;
        event
            .provider_metadata
            .insert(PIPELINE_NODE_TRACE_METADATA_KEY.into(), encoded);
        Ok(event)
    }
}

pub(super) struct PipelineNodeTraceInput<'a> {
    pub(super) sender: &'a PipelineNodeEventSender,
    pub(super) node_id: &'a str,
    pub(super) context: &'a NodeContext,
    pub(super) scope: Option<&'a PipelineNodeEventScope>,
    pub(super) node_type: PipelineTraceNodeType,
    pub(super) transition: Option<String>,
    pub(super) output: &'a NodeOutput,
    pub(super) started_at: DateTime<Utc>,
}

fn build_pipeline_node_and_output(
    node_id: &str,
    node_type: PipelineTraceNodeType,
    transition: Option<String>,
    output: &NodeOutput,
) -> Result<(PipelineNodeV1, String), GraphError> {
    let target_node = output
        .goto
        .as_ref()
        .and_then(|targets| targets.first())
        .map(|target| {
            if target == END {
                "END".to_owned()
            } else {
                target.clone()
            }
        })
        .or_else(|| transition.clone())
        .filter(|target| valid_target(target));
    let selected_branch = match node_type {
        PipelineTraceNodeType::Decision => output
            .updates
            .get("router_output")
            .and_then(Value::as_str)
            .filter(|branch| identity(branch, 256))
            .map(ToOwned::to_owned)
            .or_else(|| target_node.clone()),
        PipelineTraceNodeType::Router => target_node.clone(),
        _ => None,
    };
    let item_count = match node_type {
        PipelineTraceNodeType::SplitOut | PipelineTraceNodeType::Aggregate => output
            .updates
            .iter()
            .filter(|(k, _)| !is_omitted_trace_state_key(k))
            .find_map(|(_, v)| match v {
                Value::Array(items) => Some(items.len().min(MAX_ITEM_COUNT)),
                _ => None,
            }),
        _ => None,
    };
    let mut delta_entries = BTreeMap::new();
    for (k, v) in &output.updates {
        if !is_omitted_trace_state_key(k) && identity(k, 128) {
            delta_entries.insert(k.clone(), v.clone());
        }
    }
    let mut changed_keys: Vec<String> = delta_entries.keys().cloned().collect();
    changed_keys.truncate(MAX_CHANGED_KEYS);
    let output_json = if delta_entries.is_empty() {
        "{}".to_owned()
    } else {
        let (sanitized, _) =
            sanitize_and_bound_json_map(&delta_entries, MAX_PIPELINE_NODE_OUTPUT_BYTES);
        match serde_json::to_string(&sanitized) {
            Ok(encoded) if encoded.len() <= MAX_PIPELINE_NODE_OUTPUT_BYTES => encoded,
            _ => r#"{"_truncated":true}"#.to_owned(),
        }
    };
    let valid_transition = transition.filter(|t| valid_target(t));
    let mut node = PipelineNodeV1 {
        revision: 1,
        node_type,
        node_id: node_id.to_owned(),
        selected_branch,
        target_node,
        changed_keys: (!changed_keys.is_empty()).then_some(changed_keys.clone()),
        item_count,
        detail: None,
        transition: valid_transition,
    };
    while node.validate().is_err() {
        if let Some(keys) = node.changed_keys.as_mut()
            && !keys.is_empty()
        {
            keys.pop();
            if keys.is_empty() {
                node.changed_keys = None;
            }
            continue;
        }
        if node.selected_branch.take().is_some() {
            continue;
        }
        return Err(invalid());
    }
    Ok((node, output_json))
}

pub(super) async fn emit_pipeline_node_trace(
    input: PipelineNodeTraceInput<'_>,
) -> Result<(), GraphError> {
    let PipelineNodeTraceInput {
        sender,
        node_id,
        context,
        scope,
        node_type,
        transition,
        output,
        started_at,
    } = input;
    let (node, output_json) =
        build_pipeline_node_and_output(node_id, node_type, transition, output)?;
    let event = PipelineNodeTraceEvent {
        node,
        graph_thread_id: context.config.thread_id.clone(),
        graph_step: context.step.to_string(),
        output_json,
        started_at,
    }
    .into_event(node_id)?;
    sender
        .send(node_id, scope, event)
        .await
        .map_err(|_| invalid())
}

/// Wraps a non-LLM/non-Code pipeline node (`router`, `decision`, `split_out`,
/// `aggregate`, `printer`) outside `SettingsNode` to emit a persisted
/// `pipeline_node_v1` trace row when the node finishes.
pub(super) struct PipelineNodeTraceNode<N> {
    inner: N,
    node_type: PipelineTraceNodeType,
    transition: Option<String>,
    sender: PipelineNodeEventSender,
}

impl<N> PipelineNodeTraceNode<N> {
    pub(super) fn new(
        inner: N,
        node_type: PipelineTraceNodeType,
        transition: Option<String>,
        sender: PipelineNodeEventSender,
    ) -> Self {
        Self {
            inner,
            node_type,
            transition,
            sender,
        }
    }
}

#[async_trait]
impl<N> Node for PipelineNodeTraceNode<N>
where
    N: Node + 'static,
{
    fn name(&self) -> &str {
        self.inner.name()
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        let started_at = Utc::now();
        let output = self.inner.execute(context).await?;
        let scope = PipelineNodeEventScope::from_state(
            context.state.get(PIPELINE_NODE_EVENT_SCOPE_STATE_KEY),
        )
        .map_err(|_| invalid())?;
        emit_pipeline_node_trace(PipelineNodeTraceInput {
            sender: &self.sender,
            node_id: self.inner.name(),
            context,
            scope: scope.as_ref(),
            node_type: self.node_type,
            transition: self.transition.clone(),
            output: &output,
            started_at,
        })
        .await?;
        Ok(output)
    }
}

#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PipelineStateV1 {
    pub(crate) revision: u8,
    pub(crate) keys: Vec<String>,
    pub(crate) internal_keys: Vec<String>,
    pub(crate) truncated: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(crate) writers: Option<BTreeMap<String, String>>,
}

impl PipelineStateV1 {
    pub(crate) fn run_id(thread_id: &str, pipeline_name: &str) -> String {
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(PIPELINE_STATE_DOMAIN);
        for field in [thread_id, pipeline_name] {
            hash.update(&(field.len() as u64).to_be_bytes());
            hash.update(field.as_bytes());
        }
        format!("pipeline-state-{}", hex(hash.finish().as_ref()))
    }

    pub(crate) fn validate(&self) -> Result<(), GraphError> {
        if self.revision != 1
            || self.keys.len() > MAX_STATE_KEYS
            || self.internal_keys.len() > MAX_STATE_KEYS
        {
            return Err(invalid());
        }
        for key in &self.keys {
            if !identity(key, 128) || is_omitted_trace_state_key(key) {
                return Err(invalid());
            }
        }
        for key in &self.internal_keys {
            if !identity(key, 128) {
                return Err(invalid());
            }
        }
        if let Some(writers) = &self.writers {
            if writers.is_empty() || writers.len() > MAX_STATE_KEYS {
                return Err(invalid());
            }
            for (key, writer) in writers {
                if !identity(key, 128) || is_omitted_trace_state_key(key) || !identity(writer, 128)
                {
                    return Err(invalid());
                }
            }
        }
        let wrapped = serde_json::json!({
            "node_type": "pipeline_state",
            "pipeline_state_v1": self,
        });
        let encoded_len = serde_json::to_vec(&wrapped).map_or(usize::MAX, |bytes| bytes.len());
        if encoded_len > MAX_METADATA_BYTES {
            return Err(invalid());
        }
        Ok(())
    }

    pub(in crate::agents) fn shrink_step(&mut self) -> bool {
        if let Some(writers) = self.writers.as_mut() {
            let _ = writers.pop_last();
            if writers.is_empty() {
                self.writers = None;
            }
            self.truncated = true;
            true
        } else if !self.internal_keys.is_empty() {
            self.internal_keys.pop();
            self.truncated = true;
            true
        } else if !self.keys.is_empty() {
            self.keys.pop();
            self.truncated = true;
            true
        } else {
            false
        }
    }
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PipelineStateEvent {
    pub(crate) pipeline_name: String,
    pub(crate) state: PipelineStateV1,
    pub(crate) output_json: String,
    pub(crate) emitted_at: DateTime<Utc>,
}

impl PipelineStateEvent {
    pub(crate) fn from_event(event: &Event) -> Result<Option<Self>, GraphError> {
        let Some(encoded) = event.provider_metadata.get(PIPELINE_STATE_METADATA_KEY) else {
            return Ok(None);
        };
        if encoded.len() > MAX_METADATA_BYTES + MAX_PIPELINE_STATE_OUTPUT_BYTES * 6 + 2048
            || event.content().is_some()
            || !event.llm_response.partial
            || event.llm_response.turn_complete
            || !event.actions.state_delta.is_empty()
        {
            return Err(invalid());
        }
        let parsed: Self = serde_json::from_str(encoded).map_err(|_| invalid())?;
        parsed.state.validate()?;
        if !identity(&parsed.pipeline_name, 128)
            || parsed.output_json.len() > MAX_PIPELINE_STATE_OUTPUT_BYTES
            || event.timestamp < parsed.emitted_at
        {
            return Err(invalid());
        }
        Ok(Some(parsed))
    }

    pub(crate) fn build_event(pipeline_name: &str, state: &State) -> Option<Event> {
        let mut user_entries = BTreeMap::new();
        let mut internal_keys = Vec::new();
        let mut truncated = false;
        for (key, value) in state {
            if key == super::compiler::PIPELINE_STATE_WRITERS_STATE_KEY {
                continue;
            }
            if !identity(key, 128) {
                truncated = true;
                continue;
            }
            if is_omitted_trace_state_key(key) {
                if internal_keys.len() < MAX_STATE_KEYS {
                    internal_keys.push(key.clone());
                } else {
                    truncated = true;
                }
            } else {
                user_entries.insert(key.clone(), value.clone());
            }
        }
        internal_keys.sort();
        let mut keys: Vec<String> = user_entries.keys().cloned().collect();
        if keys.len() > MAX_STATE_KEYS {
            keys.truncate(MAX_STATE_KEYS);
            truncated = true;
        }
        let mut writers = BTreeMap::new();
        if let Some(raw_writers) = state
            .get(super::compiler::PIPELINE_STATE_WRITERS_STATE_KEY)
            .and_then(Value::as_object)
        {
            for key in &keys {
                if let Some(writer) = raw_writers.get(key).and_then(Value::as_str)
                    && identity(writer, 128)
                {
                    writers.insert(key.clone(), writer.to_owned());
                }
            }
        }
        let (sanitized, map_truncated) =
            sanitize_and_bound_json_map(&user_entries, MAX_PIPELINE_STATE_OUTPUT_BYTES);
        truncated |= map_truncated;
        let output_json = match serde_json::to_string(&sanitized) {
            Ok(encoded) if encoded.len() <= MAX_PIPELINE_STATE_OUTPUT_BYTES => encoded,
            _ => {
                truncated = true;
                r#"{"_truncated":true}"#.to_owned()
            }
        };
        let mut trace_state = PipelineStateV1 {
            revision: 1,
            keys,
            internal_keys,
            truncated,
            writers: (!writers.is_empty()).then_some(writers),
        };
        while trace_state.validate().is_err() {
            if !trace_state.shrink_step() {
                return None;
            }
        }
        let payload = Self {
            pipeline_name: sanitize_pipeline_name(pipeline_name),
            state: trace_state,
            output_json,
            emitted_at: Utc::now(),
        };
        let encoded = serde_json::to_string(&payload).ok()?;
        let mut event = Event::new("pipeline_state");
        event.timestamp = payload.emitted_at;
        event.llm_response.partial = true;
        event
            .provider_metadata
            .insert(PIPELINE_STATE_METADATA_KEY.into(), encoded);
        Some(event)
    }
}

fn sanitize_pipeline_name(raw: &str) -> String {
    let cleaned: String = raw.chars().filter(|c| !c.is_control()).collect();
    let trimmed = cleaned.trim();
    if trimmed.is_empty() {
        return "pipeline".to_owned();
    }
    if trimmed.len() <= 128 {
        return trimmed.to_owned();
    }
    let mut end = 128;
    while end > 0 && !trimmed.is_char_boundary(end) {
        end -= 1;
    }
    let bounded = trimmed[..end].trim();
    if bounded.is_empty() {
        "pipeline".to_owned()
    } else {
        bounded.to_owned()
    }
}

fn valid_target(target: &str) -> bool {
    target == "END" || super::yaml::valid_graph_id(target)
}

fn identity(value: &str, maximum: usize) -> bool {
    !value.is_empty() && value.len() <= maximum && !value.chars().any(char::is_control)
}

fn decimal(value: &str) -> bool {
    value.parse::<u64>().is_ok_and(|n| n.to_string() == value)
}

fn hex(bytes: &[u8]) -> String {
    use std::fmt::Write as _;
    bytes
        .iter()
        .fold(String::with_capacity(bytes.len() * 2), |mut s, b| {
            let _ = write!(&mut s, "{b:02x}");
            s
        })
}

fn invalid() -> GraphError {
    GraphError::Other(
        "graph.pipeline.node_trace_invalid: pipeline trace metadata is invalid.".into(),
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::agents::graph::node_events::pipeline_node_event_channel;
    use adk_rust::graph::ExecutionConfig;
    use serde_json::json;

    struct DummyNode {
        id: &'static str,
        output: Box<dyn Fn() -> NodeOutput + Send + Sync>,
    }

    #[async_trait]
    impl Node for DummyNode {
        fn name(&self) -> &str {
            self.id
        }

        async fn execute(&self, _: &NodeContext) -> Result<NodeOutput, GraphError> {
            Ok((self.output)())
        }
    }

    #[tokio::test]
    async fn pipeline_node_trace_emits_bounded_decision_and_split_out_events() {
        let (sender, receiver) = pipeline_node_event_channel();
        let decision = PipelineNodeTraceNode::new(
            DummyNode {
                id: "decide",
                output: Box::new(|| {
                    NodeOutput::new()
                        .with_update("router_output", json!("branch_a"))
                        .with_update("api_key", json!("sk-proj-secret12345"))
                        .with_goto(["step_a"])
                }),
            },
            PipelineTraceNodeType::Decision,
            None,
            sender.clone(),
        );
        let ctx = NodeContext::new(State::new(), ExecutionConfig::new("root"), 2);
        decision.execute(&ctx).await.unwrap();

        let split = PipelineNodeTraceNode::new(
            DummyNode {
                id: "split",
                output: Box::new(|| {
                    NodeOutput::new().with_update("items", json!([{"a": 1}, {"a": 2}]))
                }),
            },
            PipelineTraceNodeType::SplitOut,
            Some("agg".to_owned()),
            sender,
        );
        split.execute(&ctx).await.unwrap();

        let mut drain = receiver.drain("inv-1", "root", "").await.unwrap();
        let d_event = drain.try_recv().unwrap().unwrap();
        let d_parsed = PipelineNodeTraceEvent::from_event(&d_event)
            .unwrap()
            .unwrap();
        assert_eq!(d_parsed.node.node_type, PipelineTraceNodeType::Decision);
        assert_eq!(d_parsed.node.selected_branch.as_deref(), Some("branch_a"));
        assert_eq!(d_parsed.node.target_node.as_deref(), Some("step_a"));
        assert!(!d_parsed.output_json.contains("sk-proj-secret12345"));
        assert!(d_parsed.output_json.contains("[REDACTED]"));

        let s_event = drain.try_recv().unwrap().unwrap();
        let s_parsed = PipelineNodeTraceEvent::from_event(&s_event)
            .unwrap()
            .unwrap();
        assert_eq!(s_parsed.node.node_type, PipelineTraceNodeType::SplitOut);
        assert_eq!(s_parsed.node.item_count, Some(2));
        assert_eq!(s_parsed.node.transition.as_deref(), Some("agg"));
        assert!(drain.try_recv().is_none());
    }

    #[test]
    fn pipeline_state_event_omits_internal_keys_from_output_and_redacts_secrets() {
        let mut state = State::new();
        state.insert("__elitea_internal_v1".into(), json!({"secret": true}));
        state.insert("messages".into(), json!(["chat"]));
        state.insert("token".into(), json!("secret-token"));
        state.insert("summary".into(), json!("clean output"));

        let event = PipelineStateEvent::build_event("my_pipeline", &state).expect("state event");
        let parsed = PipelineStateEvent::from_event(&event).unwrap().unwrap();
        assert_eq!(parsed.state.keys, vec!["summary", "token"]);
        assert!(
            parsed
                .state
                .internal_keys
                .contains(&"__elitea_internal_v1".to_owned())
        );
        assert!(!parsed.output_json.contains("secret-token"));
        assert!(!parsed.output_json.contains("__elitea_internal_v1"));
        assert!(parsed.output_json.contains("[REDACTED]"));
        assert!(parsed.output_json.contains("clean output"));
    }

    #[test]
    fn sanitize_pipeline_name_truncates_utf8_bytes_strips_controls_and_falls_back() {
        let multi = format!("{}🔥", "🔥".repeat(40));
        let cleaned = sanitize_pipeline_name(&multi);
        assert!(cleaned.len() <= 128);
        assert!(std::str::from_utf8(cleaned.as_bytes()).is_ok());

        let with_ctrl = "\u{0000}\u{0085}my\n_pipe\t";
        assert_eq!(sanitize_pipeline_name(with_ctrl), "my_pipe");
        assert_eq!(sanitize_pipeline_name("\u{0000}\r\n  "), "pipeline");

        let mut state = State::new();
        state.insert("ok".into(), json!(1));
        let event = PipelineStateEvent::build_event(&multi, &state).expect("state event");
        let parsed = PipelineStateEvent::from_event(&event).unwrap().unwrap();
        assert!(parsed.pipeline_name.len() <= 128);
    }

    #[test]
    fn pipeline_node_and_state_validate_wrapped_2048_byte_budget() {
        let large_keys: Vec<String> = (0..30)
            .map(|i| format!("key_{i:02}_{}", "x".repeat(60)))
            .collect();
        let node = PipelineNodeV1 {
            revision: 1,
            node_type: PipelineTraceNodeType::Router,
            node_id: "node_with_long_name_for_wrapper_budget_check".to_owned(),
            selected_branch: Some("branch".to_owned()),
            target_node: Some("next".to_owned()),
            changed_keys: Some(large_keys.clone()),
            item_count: None,
            detail: None,
            transition: None,
        };
        let raw_len = serde_json::to_vec(&node).unwrap().len();
        assert!(raw_len > MAX_METADATA_BYTES || node.validate().is_ok());
        // Build an exact boundary object whose inner struct < 2048 but wrapped > 2048.
        let mut border_keys = Vec::new();
        let mut candidate = PipelineNodeV1 {
            revision: 1,
            node_type: PipelineTraceNodeType::Router,
            node_id: "n".repeat(120),
            selected_branch: None,
            target_node: Some("next".to_owned()),
            changed_keys: None,
            item_count: None,
            detail: None,
            transition: None,
        };
        for i in 0..64 {
            border_keys.push(format!("k_{i:02}_{}", "z".repeat(80)));
            candidate.changed_keys = Some(border_keys.clone());
            let raw = serde_json::to_vec(&candidate).unwrap().len();
            let wrapped = serde_json::to_vec(&serde_json::json!({
                "langgraph_node": &candidate.node_id,
                "original_name": &candidate.node_id,
                "node_type": candidate.node_type.wire_name(),
                "pipeline_node_v1": &candidate,
            }))
            .unwrap()
            .len();
            if raw <= MAX_METADATA_BYTES && wrapped > MAX_METADATA_BYTES {
                assert!(candidate.validate().is_err());
                break;
            }
        }

        // Wrapped PipelineStateV1 > 2048 must also fail validate().
        let mut state_keys = Vec::new();
        for i in 0..40 {
            state_keys.push(format!("sk_{i:02}_{}", "y".repeat(60)));
            let ps = PipelineStateV1 {
                revision: 1,
                keys: state_keys.clone(),
                internal_keys: Vec::new(),
                truncated: false,
                writers: None,
            };
            let raw = serde_json::to_vec(&ps).unwrap().len();
            let wrapped = serde_json::to_vec(&serde_json::json!({
                "node_type": "pipeline_state",
                "pipeline_state_v1": &ps,
            }))
            .unwrap()
            .len();
            if raw <= MAX_METADATA_BYTES && wrapped > MAX_METADATA_BYTES {
                assert!(ps.validate().is_err());
                break;
            }
        }
    }

    #[test]
    fn pipeline_trace_events_round_trip_heavily_escaped_output() {
        let mut state = State::new();
        // ~20 KiB of quote characters forces heavy JSON escaping inside provider_metadata.
        state.insert("escaped".into(), json!("\"".repeat(10_000)));
        let event = PipelineStateEvent::build_event("escaped_pipe", &state).expect("state event");
        let parsed = PipelineStateEvent::from_event(&event).unwrap().unwrap();
        assert!(parsed.output_json.len() <= MAX_PIPELINE_STATE_OUTPUT_BYTES);
    }

    #[test]
    fn pipeline_state_writers_are_validated_and_trimmed_before_keys() {
        let mut state = State::new();
        let mut writers_map = serde_json::Map::new();
        for i in 0..32 {
            let key = format!("writer_key_{i:02}_{}", "k".repeat(40));
            state.insert(key.clone(), json!(i));
            writers_map.insert(key, json!(format!("node_{i:02}_{}", "n".repeat(40))));
        }
        state.insert(
            super::super::compiler::PIPELINE_STATE_WRITERS_STATE_KEY.to_owned(),
            Value::Object(writers_map),
        );
        let event = PipelineStateEvent::build_event("writers_pipe", &state).expect("state event");
        let parsed = PipelineStateEvent::from_event(&event).unwrap().unwrap();
        parsed
            .state
            .validate()
            .expect("trimmed writers stay within 2048B");
        assert!(parsed.state.truncated);
        assert_eq!(parsed.state.keys.len(), 32);
        assert!(
            parsed.state.writers.as_ref().is_none_or(|w| w.len() < 32),
            "writers must trim before keys: {:?}",
            parsed.state.writers
        );
    }
}
