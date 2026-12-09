//! Projects bounded `code_result_v1` events into sibling `tool_call` rows.

use adk_rust::Event;
use chrono::SecondsFormat;
use serde_json::json;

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
        if !self.context.pipeline_trace_v1 {
            return Ok(ProjectedAgentEventBatch::new());
        }
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Active(_) | ProjectionState::Complete(_)
        ) || pipeline_node_name(event)? != Some(trace.result.node_id.as_str())
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let emitted = event
            .timestamp
            .to_rfc3339_opts(SecondsFormat::AutoSi, false);
        let failed = trace.result.status == CodeResultStatus::Failed;
        let id = trace.result.run_id();
        let name = format!("{} / result", trace.result.node_id);
        let error_message = if failed {
            Some(
                trace
                    .result
                    .phase_error
                    .as_ref()
                    .map_or("Code node failed.", |e| e.message.as_str()),
            )
        } else {
            None
        };
        self.project_bounded_trace_tool_call(&id, event.timestamp, |force_truncated| {
            let mut result = trace.result.clone();
            if force_truncated {
                result.output_truncated = true;
            }
            let metadata = json!({
                "langgraph_node": result.node_id,
                "original_name": result.node_id,
                "node_type": "code",
                "language": result.language,
                "code_result_v1": result,
            });
            let encoded_meta = serde_json::to_vec(&metadata)
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            if encoded_meta.len() > MAX_TOOL_METADATA_BYTES {
                return Err(AgentEventProjectionError::invalid_state());
            }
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
                "timestamp_start": emitted,
                "timestamp_finish": emitted,
                "finish_reason": if failed { "error" } else { "stop" },
                "error": error_message,
            }))
        })
    }
}
