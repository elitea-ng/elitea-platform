//! Projects `pipeline_node_v1`, `pipeline_state_v1`, and `fanout_summary_v1`
//! trace events into reload-durable `tool_call` rows.

use adk_rust::Event;
use chrono::{DateTime, SecondsFormat, Utc};
use serde_json::{Map, Value, json};

use super::{
    AgentEventProjectionError, AgentEventProjector, ProjectedAgentEventBatch, ProjectionState,
    pipeline_node_name,
};
use crate::agents::graph::pipeline_node_trace::{PipelineNodeTraceEvent, PipelineStateEvent};

const MAX_TOOL_METADATA_BYTES: usize = 2048;

impl AgentEventProjector {
    pub(super) fn project_pipeline_node(
        &self,
        event: &Event,
        trace: &PipelineNodeTraceEvent,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Active(_) | ProjectionState::Complete(_)
        ) || pipeline_node_name(event)? != Some(trace.node.node_id.as_str())
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let metadata = json!({
            "langgraph_node": trace.node.node_id,
            "original_name": trace.node.node_id,
            "node_type": trace.node.node_type.as_str(),
            "pipeline_node_v1": trace.node,
        });
        let encoded_meta = serde_json::to_vec(&metadata)
            .map_err(|_| AgentEventProjectionError::invalid_state())?;
        if encoded_meta.len() > MAX_TOOL_METADATA_BYTES {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let started = trace
            .started_at
            .to_rfc3339_opts(SecondsFormat::AutoSi, false);
        let finished = event
            .timestamp
            .to_rfc3339_opts(SecondsFormat::AutoSi, false);
        let id = trace.node.run_id(&trace.graph_thread_id, &trace.graph_step);
        let name = &trace.node.node_id;
        let entry = json!({
            "tool_name": name,
            "tool_run_id": id,
            "run_id": id,
            "tool_meta": {"name": name, "metadata": metadata},
            "metadata": metadata,
            "tool_inputs": {},
            "tool_output": trace.output_json,
            "timestamp_start": started,
            "timestamp_finish": finished,
            "finish_reason": "stop",
            "error": Value::Null,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "agent_tool_end",
            &Value::Null,
            None,
            &entry,
            event.timestamp,
        )?)?;
        batch.push(self.tool_partial_event(&id, &entry, event.timestamp)?)?;
        Ok(batch)
    }

    pub(super) fn project_pipeline_state(
        &self,
        event: &Event,
        state_event: &PipelineStateEvent,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Active(_) | ProjectionState::Complete(_)
        ) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let metadata = json!({
            "node_type": "pipeline_state",
            "pipeline_state_v1": state_event.state,
        });
        let encoded_meta = serde_json::to_vec(&metadata)
            .map_err(|_| AgentEventProjectionError::invalid_state())?;
        if encoded_meta.len() > MAX_TOOL_METADATA_BYTES {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let emitted = event
            .timestamp
            .to_rfc3339_opts(SecondsFormat::AutoSi, false);
        let id = crate::agents::graph::pipeline_node_trace::PipelineStateV1::run_id(
            &self.context.thread_id,
            &state_event.pipeline_name,
        );
        let name = format!("{} / state", state_event.pipeline_name);
        let entry = json!({
            "tool_name": name,
            "tool_run_id": id,
            "run_id": id,
            "tool_meta": {"name": name, "metadata": metadata},
            "metadata": metadata,
            "tool_inputs": {},
            "tool_output": state_event.output_json,
            "timestamp_start": emitted,
            "timestamp_finish": emitted,
            "finish_reason": "stop",
            "error": Value::Null,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "agent_tool_end",
            &Value::Null,
            None,
            &entry,
            event.timestamp,
        )?)?;
        batch.push(self.tool_partial_event(&id, &entry, event.timestamp)?)?;
        Ok(batch)
    }

    pub(super) fn project_fanout_summary(
        &mut self,
        batch: &mut ProjectedAgentEventBatch,
        frame_metadata: &Value,
        summary: &Value,
        occurred_at: DateTime<Utc>,
    ) -> Result<(), AgentEventProjectionError> {
        let parsed = FanoutSummaryParsed::parse(summary)?;
        let id = format!("fanout-{}-{}", parsed.kind, parsed.activation);
        let is_first = !self.fanout_started_at.contains_key(&id);
        let started_at = *self
            .fanout_started_at
            .entry(id.clone())
            .or_insert(occurred_at);
        let entry_val = build_fanout_summary_entry(
            &id,
            &parsed,
            summary,
            frame_metadata,
            started_at,
            occurred_at,
        )?;
        if is_first {
            batch.push(self.event(
                "agent_tool_start",
                &Value::Null,
                None,
                &entry_val,
                occurred_at,
            )?)?;
        }
        if parsed.terminal {
            batch.push(self.event(
                "agent_tool_end",
                &Value::Null,
                None,
                &entry_val,
                occurred_at,
            )?)?;
        }
        batch.push(self.tool_partial_event(&id, &entry_val, occurred_at)?)?;
        Ok(())
    }
}

struct FanoutSummaryParsed<'a> {
    activation: &'a str,
    kind: &'a str,
    node: &'a str,
    terminal: bool,
    errored: bool,
}

impl<'a> FanoutSummaryParsed<'a> {
    fn parse(summary: &'a Value) -> Result<Self, AgentEventProjectionError> {
        let Some(summary_obj) = summary.as_object() else {
            return Err(AgentEventProjectionError::invalid_state());
        };
        let (Some(activation), Some(kind), Some(node)) = (
            summary_obj.get("activation").and_then(Value::as_str),
            summary_obj.get("kind").and_then(Value::as_str),
            summary_obj.get("node").and_then(Value::as_str),
        ) else {
            return Err(AgentEventProjectionError::invalid_state());
        };
        let count = |key: &str| summary_obj.get(key).and_then(Value::as_u64).unwrap_or(0);
        let terminal = count("running") == 0 && count("remaining") == 0 && count("paused") == 0;
        let errored = terminal && (count("failed") > 0 || count("cancelled") > 0);
        Ok(Self {
            activation,
            kind,
            node,
            terminal,
            errored,
        })
    }
}

fn build_fanout_summary_entry(
    id: &str,
    parsed: &FanoutSummaryParsed<'_>,
    summary: &Value,
    frame_metadata: &Value,
    started_at: DateTime<Utc>,
    occurred_at: DateTime<Utc>,
) -> Result<Value, AgentEventProjectionError> {
    let started = started_at.to_rfc3339_opts(SecondsFormat::AutoSi, false);
    let finished = occurred_at.to_rfc3339_opts(SecondsFormat::AutoSi, false);
    let metadata = json!({
        "langgraph_node": parsed.node,
        "original_name": parsed.node,
        "node_type": parsed.kind,
        "fanout_summary_v1": summary,
    });
    let encoded_meta =
        serde_json::to_vec(&metadata).map_err(|_| AgentEventProjectionError::invalid_state())?;
    if encoded_meta.len() > MAX_TOOL_METADATA_BYTES {
        return Err(AgentEventProjectionError::invalid_state());
    }

    let mut entry = Map::new();
    entry.insert("tool_name".to_owned(), json!(parsed.node));
    entry.insert("tool_run_id".to_owned(), json!(id));
    entry.insert("run_id".to_owned(), json!(id));
    entry.insert(
        "tool_meta".to_owned(),
        json!({"name": parsed.node, "metadata": metadata}),
    );
    entry.insert("metadata".to_owned(), metadata);
    entry.insert("tool_inputs".to_owned(), json!({}));
    entry.insert("tool_output".to_owned(), Value::Null);
    entry.insert("timestamp_start".to_owned(), json!(started));
    entry.insert(
        "timestamp_finish".to_owned(),
        if parsed.terminal {
            json!(finished)
        } else {
            Value::Null
        },
    );
    entry.insert(
        "finish_reason".to_owned(),
        if parsed.errored {
            json!("error")
        } else if parsed.terminal {
            json!("stop")
        } else {
            Value::Null
        },
    );
    entry.insert("error".to_owned(), Value::Null);

    if let Some(path) = frame_metadata
        .get("parent_agent_path")
        .and_then(Value::as_array)
        && path.len() > 1
    {
        let enclosing = &path[..path.len() - 1];
        if let Some(leaf) = enclosing.last().and_then(Value::as_object) {
            if let Some(call_id) = leaf.get("call_id") {
                entry.insert("parent_agent_call_id".to_owned(), call_id.clone());
            }
            if let Some(agent_name) = leaf.get("name") {
                entry.insert("parent_agent_name".to_owned(), agent_name.clone());
            }
        }
        entry.insert(
            "parent_agent_path".to_owned(),
            Value::Array(enclosing.to_vec()),
        );
    }
    Ok(Value::Object(entry))
}
