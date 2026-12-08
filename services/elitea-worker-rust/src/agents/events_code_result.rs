//! Projects bounded `code_result_v1` events into sibling `tool_call` rows.

use adk_rust::Event;
use chrono::SecondsFormat;
use serde_json::{Value, json};

use super::{
    AgentEventProjectionError, AgentEventProjector, ProjectedAgentEventBatch, ProjectionState,
    pipeline_node_name,
};
use crate::agents::graph::code_result_trace::{CodeResultEvent, CodeResultStatus};

const MAX_TOOL_METADATA_BYTES: usize = 2048;

impl AgentEventProjector {
    pub(super) fn project_code_result(
        &self,
        event: &Event,
        trace: &CodeResultEvent,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Active(_) | ProjectionState::Complete(_)
        ) || pipeline_node_name(event)? != Some(trace.result.node_id.as_str())
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let metadata = json!({
            "langgraph_node": trace.result.node_id,
            "original_name": trace.result.node_id,
            "node_type": "code",
            "language": trace.result.language,
            "code_result_v1": trace.result,
        });
        let encoded_meta = serde_json::to_vec(&metadata)
            .map_err(|_| AgentEventProjectionError::invalid_state())?;
        if encoded_meta.len() > MAX_TOOL_METADATA_BYTES {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let emitted = event
            .timestamp
            .to_rfc3339_opts(SecondsFormat::AutoSi, false);
        let failed = trace.result.status == CodeResultStatus::Failed;
        let id = trace.result.run_id();
        let name = format!("{} / result", trace.result.node_id);
        let error_message = trace
            .result
            .phase_error
            .as_ref()
            .map(|e| e.message.as_str());
        let entry = json!({
            "tool_name": name,
            "tool_run_id": id,
            "run_id": id,
            "tool_meta": {"name": name, "metadata": metadata},
            "metadata": metadata,
            "tool_inputs": {},
            "tool_output": trace.output_json,
            "timestamp_start": emitted,
            "timestamp_finish": emitted,
            "finish_reason": if failed { "error" } else { "stop" },
            "error": error_message,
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
}
