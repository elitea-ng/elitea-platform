//! Projects `pipeline_node_v1`, `pipeline_state_v1`, and `fanout_summary_v1`
//! trace events into reload-durable `tool_call` rows.

use adk_rust::Event;
use chrono::{DateTime, SecondsFormat, Utc};
use serde_json::{Map, Value, json};

use super::{
    AgentEventProjectionError, AgentEventProjector, MAX_CURRENT_NODE_EVENT_JSON_BYTES,
    ProjectedAgentEventBatch, ProjectionState, encode_current_node_event_json, pipeline_node_name,
};
use crate::agents::graph::pipeline_node_trace::{PipelineNodeTraceEvent, PipelineStateEvent};

const MAX_TOOL_METADATA_BYTES: usize = 2048;

impl AgentEventProjector {
    pub(in crate::agents) fn project_bounded_trace_tool_call(
        &self,
        id: &str,
        occurred_at: DateTime<Utc>,
        build_entry: impl Fn(bool) -> Result<Value, AgentEventProjectionError>,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        for force_truncated in [false, true] {
            let entry = build_entry(force_truncated)?;
            let end_event =
                match self.event("agent_tool_end", &Value::Null, None, &entry, occurred_at) {
                    Ok(event) => event,
                    Err(error) if !force_truncated => {
                        let _ = error;
                        continue;
                    }
                    Err(error) => return Err(error),
                };
            let partial_event = match self.tool_partial_event(id, &entry, occurred_at) {
                Ok(event) => event,
                Err(error) if !force_truncated => {
                    let _ = error;
                    continue;
                }
                Err(error) => return Err(error),
            };
            let end_fits = encode_current_node_event_json(&end_event)
                .is_ok_and(|encoded| encoded.len() <= MAX_CURRENT_NODE_EVENT_JSON_BYTES);
            let partial_fits = encode_current_node_event_json(&partial_event)
                .is_ok_and(|encoded| encoded.len() <= MAX_CURRENT_NODE_EVENT_JSON_BYTES);
            if end_fits && partial_fits {
                let mut batch = ProjectedAgentEventBatch::new();
                batch.push(end_event)?;
                batch.push(partial_event)?;
                return Ok(batch);
            }
        }
        Err(AgentEventProjectionError::invalid_state())
    }

    pub(super) fn project_pipeline_node(
        &self,
        event: &Event,
        trace: &PipelineNodeTraceEvent,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !self.context.pipeline_trace_v1 {
            return Ok(ProjectedAgentEventBatch::new());
        }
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
            "node_type": trace.node.node_type.wire_name(),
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
        self.project_bounded_trace_tool_call(&id, event.timestamp, |force_truncated| {
            let tool_output = if force_truncated {
                r#"{"_truncated":true}"#
            } else {
                trace.output_json.as_str()
            };
            Ok(json!({
                "tool_name": name,
                "tool_run_id": id,
                "run_id": id,
                "tool_meta": {"name": name, "metadata": metadata},
                "metadata": metadata,
                "tool_inputs": {},
                "tool_output": tool_output,
                "timestamp_start": started,
                "timestamp_finish": finished,
                "finish_reason": "stop",
                "error": Value::Null,
            }))
        })
    }

    pub(super) fn project_pipeline_state(
        &self,
        event: &Event,
        state_event: &PipelineStateEvent,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !self.context.pipeline_trace_v1 {
            return Ok(ProjectedAgentEventBatch::new());
        }
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Active(_) | ProjectionState::Complete(_)
        ) {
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
        self.project_bounded_trace_tool_call(&id, event.timestamp, |force_truncated| {
            let mut state = state_event.state.clone();
            if !self.context.pipeline_state_writers_v1 {
                state.writers = None;
            }
            if force_truncated {
                state.truncated = true;
            }
            let metadata = json!({
                "node_type": "pipeline_state",
                "pipeline_state_v1": state,
            });
            let encoded_meta = serde_json::to_vec(&metadata)
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            if encoded_meta.len() > MAX_TOOL_METADATA_BYTES {
                return Err(AgentEventProjectionError::invalid_state());
            }
            let tool_output = if force_truncated {
                r#"{"_truncated":true}"#
            } else {
                state_event.output_json.as_str()
            };
            Ok(json!({
                "tool_name": name,
                "tool_run_id": id,
                "run_id": id,
                "tool_meta": {"name": name, "metadata": metadata},
                "metadata": metadata,
                "tool_inputs": {},
                "tool_output": tool_output,
                "timestamp_start": emitted,
                "timestamp_finish": emitted,
                "finish_reason": "stop",
                "error": Value::Null,
            }))
        })
    }

    pub(super) fn project_fanout_summary(
        &mut self,
        batch: &mut ProjectedAgentEventBatch,
        frame_metadata: &Value,
        summary: &Value,
        occurred_at: DateTime<Utc>,
    ) -> Result<(), AgentEventProjectionError> {
        if !self.context.pipeline_trace_v1 {
            return Ok(());
        }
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

    /// Persist a reload-durable `fanout-member:<call_id>` `tool_call` row via
    /// `partial_message` only, so live `agent_fanout_member` stays unchanged
    /// while F5 reload recovers `fanout_v1`, `Map -> Reduce` workers, and
    /// code-only fan-out branches.
    pub(super) fn project_fanout_member_trace(
        &mut self,
        batch: &mut ProjectedAgentEventBatch,
        frame_metadata: &Value,
        occurred_at: DateTime<Utc>,
    ) -> Result<(), AgentEventProjectionError> {
        if !self.context.pipeline_trace_v1 {
            return Ok(());
        }
        let Some(status_obj) = frame_metadata
            .get("fanout_member_status_v1")
            .and_then(Value::as_object)
        else {
            return Ok(());
        };
        let Some(call_id) = status_obj
            .get("parent_agent_call_id")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
        else {
            return Ok(());
        };
        let Some(fanout) = status_obj
            .get("fanout_v1")
            .or_else(|| frame_metadata.get("fanout_v1"))
        else {
            return Ok(());
        };
        let status = status_obj
            .get("status")
            .and_then(Value::as_str)
            .unwrap_or("start");
        let parent_name = status_obj
            .get("parent_agent_name")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
            .unwrap_or("Worker");
        let id = format!("fanout-member:{call_id}");
        let started_at = *self
            .fanout_member_started_at
            .entry(id.clone())
            .or_insert(occurred_at);
        let entry_val = build_fanout_member_trace_entry(
            &id,
            call_id,
            parent_name,
            status,
            fanout,
            status_obj.get("parent_agent_path"),
            started_at,
            occurred_at,
        )?;
        batch.push(self.tool_partial_event(&id, &entry_val, occurred_at)?)?;
        Ok(())
    }
}

#[allow(clippy::too_many_arguments)]
fn build_fanout_member_trace_entry(
    id: &str,
    call_id: &str,
    parent_name: &str,
    status: &str,
    fanout: &Value,
    path: Option<&Value>,
    started_at: DateTime<Utc>,
    occurred_at: DateTime<Utc>,
) -> Result<Value, AgentEventProjectionError> {
    let mut metadata = Map::new();
    metadata.insert("node_type".to_owned(), json!("fanout_member"));
    metadata.insert("fanout_v1".to_owned(), fanout.clone());
    metadata.insert("parent_agent_name".to_owned(), json!(parent_name));
    metadata.insert("parent_agent_call_id".to_owned(), json!(call_id));
    if let Some(path) = path {
        metadata.insert("parent_agent_path".to_owned(), path.clone());
        if let Some(ordinal) = path
            .as_array()
            .and_then(|tiers| tiers.last())
            .and_then(|tier| tier.get("sibling_ordinal"))
        {
            metadata.insert("sibling_ordinal".to_owned(), ordinal.clone());
        }
    }
    metadata.insert("display_name".to_owned(), json!(parent_name));
    let meta_val = Value::Object(metadata);
    let encoded_meta =
        serde_json::to_vec(&meta_val).map_err(|_| AgentEventProjectionError::invalid_state())?;
    if encoded_meta.len() > MAX_TOOL_METADATA_BYTES {
        return Err(AgentEventProjectionError::invalid_state());
    }

    let started = started_at.to_rfc3339_opts(SecondsFormat::AutoSi, false);
    let finished = occurred_at.to_rfc3339_opts(SecondsFormat::AutoSi, false);
    let mut entry = Map::new();
    entry.insert("tool_name".to_owned(), json!(parent_name));
    entry.insert("tool_run_id".to_owned(), json!(id));
    entry.insert("run_id".to_owned(), json!(id));
    entry.insert("parent_agent_name".to_owned(), json!(parent_name));
    entry.insert("parent_agent_call_id".to_owned(), json!(call_id));
    if let Some(path) = path {
        entry.insert("parent_agent_path".to_owned(), path.clone());
    }
    entry.insert(
        "tool_meta".to_owned(),
        json!({ "name": parent_name, "display_name": parent_name, "metadata": meta_val }),
    );
    entry.insert("metadata".to_owned(), meta_val);
    entry.insert("tool_inputs".to_owned(), json!({}));
    entry.insert("tool_output".to_owned(), Value::Null);
    entry.insert("timestamp_start".to_owned(), json!(started));
    entry.insert(
        "timestamp_finish".to_owned(),
        if matches!(status, "end" | "failed" | "cancelled") {
            json!(finished)
        } else {
            Value::Null
        },
    );
    entry.insert(
        "finish_reason".to_owned(),
        match status {
            "end" => json!("stop"),
            "failed" => json!("error"),
            "cancelled" => json!("cancelled"),
            _ => Value::Null,
        },
    );
    entry.insert(
        "error".to_owned(),
        if status == "failed" {
            json!("Fan-out branch failed.")
        } else {
            Value::Null
        },
    );
    Ok(Value::Object(entry))
}

struct FanoutSummaryParsed<'a> {
    activation: &'a str,
    kind: &'a str,
    node: &'a str,
    terminal: bool,
    errored: bool,
    cancelled_only: bool,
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
        let failed = count("failed");
        let cancelled = count("cancelled");
        let errored = terminal && (failed > 0 || cancelled > 0);
        Ok(Self {
            activation,
            kind,
            node,
            terminal,
            errored,
            cancelled_only: errored && failed == 0 && cancelled > 0,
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
    entry.insert(
        "error".to_owned(),
        if parsed.errored {
            json!(if parsed.cancelled_only {
                "Parallel branches cancelled."
            } else {
                "Parallel branches failed."
            })
        } else {
            Value::Null
        },
    );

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
