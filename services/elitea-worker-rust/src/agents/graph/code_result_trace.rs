//! Bounded, reload-durable Code node result contract (`code_result_v1`).
//!
//! Emits one sibling `tool_call` event per Code node attempt after phase
//! boundaries settle, without mutating `code_lifecycle_v1` rows or leaking raw
//! stderr, stack traces, secrets, or source code.

use std::collections::BTreeMap;

use adk_rust::{Event, graph::GraphError};
use chrono::{DateTime, Utc};
use ring::digest;
use serde::{Deserialize, Serialize};
use serde_json::Value;

use super::{
    code_trace::{CodePhase, CodePhaseTimingsMs, CodeTraceContext},
    state_modifier_trace::{is_omitted_trace_state_key, sanitize_and_bound_json_map},
};

pub(crate) const CODE_RESULT_METADATA_KEY: &str = "elitea.code.result.v1";
const MAX_CODE_RESULT_BYTES: usize = 2048;
/// Reserve headroom inside the 2048-byte `metadata` budget so `overlay_batch_hierarchy`
/// (`parent_agent_name` / `parent_agent_call_id` / `parent_agent_path`) never pushes
/// a fan-out Code member over Go's `currentAgentCodeResultMaxBytes`.
const MAX_CODE_RESULT_PRE_OVERLAY_BYTES: usize = 1536;
pub(crate) const MAX_CODE_RESULT_OUTPUT_BYTES: usize = 20 * 1024;
const MAX_OUTPUT_KEYS: usize = 64;
const MAX_ERROR_MESSAGE_BYTES: usize = 256;
const MAX_PHASE_DURATION_MS: u64 = 86_400_000;
const CODE_RESULT_DOMAIN: &[u8] = b"elitea.graph.code.result.v1\0";

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum CodeResultStatus {
    Completed,
    Failed,
}

#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct CodePhaseError {
    pub(crate) phase: CodePhase,
    pub(crate) code: String,
    pub(crate) message: String,
}

#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct CodeResultV1 {
    pub(crate) revision: u8,
    pub(crate) execution_id: String,
    pub(crate) generation: String,
    pub(crate) activation_id: String,
    pub(crate) node_id: String,
    pub(crate) language: String,
    pub(crate) status: CodeResultStatus,
    pub(crate) phase_timings_ms: CodePhaseTimingsMs,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) phase_error: Option<CodePhaseError>,
    pub(crate) output_keys: Vec<String>,
    pub(crate) output_truncated: bool,
}

impl CodeResultV1 {
    pub(crate) fn run_id(&self) -> String {
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(CODE_RESULT_DOMAIN);
        for field in [
            self.execution_id.as_str(),
            self.generation.as_str(),
            self.activation_id.as_str(),
        ] {
            hash.update(&(field.len() as u64).to_be_bytes());
            hash.update(field.as_bytes());
        }
        format!("code-result-{}", hex(hash.finish().as_ref()))
    }

    pub(crate) fn validate(&self) -> Result<(), GraphError> {
        if self.revision != 1
            || !identity(&self.execution_id, 256)
            || !decimal(&self.generation, true)
            || !super::yaml::valid_graph_id(&self.node_id)
            || self.activation_id.len() != 64
            || !self
                .activation_id
                .bytes()
                .all(|c| c.is_ascii_digit() || (b'a'..=b'f').contains(&c))
            || !matches!(
                self.language.as_str(),
                "python" | "javascript" | "typescript" | "rust"
            )
        {
            return Err(invalid());
        }
        for timing in [
            self.phase_timings_ms.preparation,
            self.phase_timings_ms.hydration,
            self.phase_timings_ms.execution,
        ]
        .into_iter()
        .flatten()
        {
            if timing > MAX_PHASE_DURATION_MS {
                return Err(invalid());
            }
        }
        if self.status == CodeResultStatus::Completed && self.phase_error.is_some() {
            return Err(invalid());
        }
        if let Some(error) = &self.phase_error
            && (!safe_error_code(&error.code) || !identity(&error.message, MAX_ERROR_MESSAGE_BYTES))
        {
            return Err(invalid());
        }
        if self.output_keys.len() > MAX_OUTPUT_KEYS {
            return Err(invalid());
        }
        for key in &self.output_keys {
            if !identity(key, 128) || is_omitted_trace_state_key(key) {
                return Err(invalid());
            }
        }
        if wrapped_code_result_meta_len(self) > MAX_CODE_RESULT_BYTES {
            return Err(invalid());
        }
        Ok(())
    }
}

fn wrapped_code_result_meta_len(result: &CodeResultV1) -> usize {
    let wrapped = serde_json::json!({
        "langgraph_node": &result.node_id,
        "original_name": &result.node_id,
        "node_type": "code",
        "language": &result.language,
        "code_result_v1": result,
    });
    serde_json::to_vec(&wrapped).map_or(usize::MAX, |bytes| bytes.len())
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct CodeResultEvent {
    pub(crate) result: CodeResultV1,
    pub(crate) output_json: String,
    pub(crate) emitted_at: DateTime<Utc>,
}

impl CodeResultEvent {
    pub(crate) fn from_event(event: &Event) -> Result<Option<Self>, GraphError> {
        let Some(encoded) = event.provider_metadata.get(CODE_RESULT_METADATA_KEY) else {
            return Ok(None);
        };
        if encoded.len() > MAX_CODE_RESULT_BYTES + MAX_CODE_RESULT_OUTPUT_BYTES * 6 + 2048
            || event.content().is_some()
            || !event.llm_response.partial
            || event.llm_response.turn_complete
            || !event.actions.state_delta.is_empty()
        {
            return Err(invalid());
        }
        let parsed: Self = serde_json::from_str(encoded).map_err(|_| invalid())?;
        parsed.result.validate()?;
        if parsed.output_json.len() > MAX_CODE_RESULT_OUTPUT_BYTES
            || event.timestamp < parsed.emitted_at
        {
            return Err(invalid());
        }
        Ok(Some(parsed))
    }

    fn into_event(self, node_id: &str) -> Result<Event, GraphError> {
        self.result.validate()?;
        if self.output_json.len() > MAX_CODE_RESULT_OUTPUT_BYTES {
            return Err(invalid());
        }
        let encoded = serde_json::to_string(&self).map_err(|_| invalid())?;
        let mut event = Event::new(format!("pipeline_code_result_{node_id}"));
        event.timestamp = Utc::now().max(self.emitted_at);
        event.llm_response.partial = true;
        event
            .provider_metadata
            .insert(CODE_RESULT_METADATA_KEY.into(), encoded);
        Ok(event)
    }
}

/// Maps internal phase and optional registered error code to a safe static
/// catalog entry. Never echoes raw stderr, exception strings, URLs, or code.
pub(crate) fn safe_code_phase_error(phase: CodePhase, raw_code: Option<&str>) -> CodePhaseError {
    let code = raw_code
        .filter(|candidate| safe_error_code(candidate))
        .unwrap_or(match phase {
            CodePhase::Preparation => "graph.code.preparation_failed",
            CodePhase::Hydration => "graph.code.hydration_failed",
            CodePhase::Execution => "graph.code.execution_failed",
        });
    let message = match (phase, code) {
        (_, "graph.code.output_invalid" | "graph.code.invalid_result") => {
            "Code output did not match the declared schema."
        }
        (CodePhase::Preparation, _) => "Code preparation failed.",
        (CodePhase::Hydration, _) => "Code dependency hydration failed.",
        (CodePhase::Execution, _) => "Code execution failed.",
    };
    CodePhaseError {
        phase,
        code: code.to_owned(),
        message: message.to_owned(),
    }
}

fn sanitize_code_updates(updates: &[(String, Value)]) -> (Vec<String>, bool, String) {
    let mut filtered = BTreeMap::new();
    for (key, value) in updates {
        if !is_omitted_trace_state_key(key) && identity(key, 128) {
            filtered.insert(key.clone(), value.clone());
        }
    }
    let mut output_keys: Vec<String> = filtered.keys().cloned().collect();
    let mut output_truncated = false;
    if output_keys.len() > MAX_OUTPUT_KEYS {
        output_keys.truncate(MAX_OUTPUT_KEYS);
        output_truncated = true;
    }
    let (sanitized, map_truncated) =
        sanitize_and_bound_json_map(&filtered, MAX_CODE_RESULT_OUTPUT_BYTES);
    output_truncated |= map_truncated;
    let output_json = match serde_json::to_string(&sanitized) {
        Ok(encoded) if encoded.len() <= MAX_CODE_RESULT_OUTPUT_BYTES => encoded,
        _ => {
            output_truncated = true;
            r#"{"_truncated":true}"#.to_owned()
        }
    };
    (output_keys, output_truncated, output_json)
}

pub(in crate::agents) async fn emit_code_result(
    context: &CodeTraceContext,
    updates: Option<&[(String, Value)]>,
    failure: Option<(CodePhase, Option<&str>)>,
) -> Result<(), GraphError> {
    let Some((execution_id, generation)) = context.bound_identity() else {
        return Ok(());
    };
    let (status, phase_error, mut output_keys, mut output_truncated, output_json) =
        if let Some((phase, raw_code)) = failure {
            (
                CodeResultStatus::Failed,
                Some(safe_code_phase_error(phase, raw_code)),
                Vec::new(),
                false,
                "{}".to_owned(),
            )
        } else {
            let (keys, truncated, json) = sanitize_code_updates(updates.unwrap_or(&[]));
            (CodeResultStatus::Completed, None, keys, truncated, json)
        };

    let build_result = |keys: Vec<String>, truncated: bool| CodeResultV1 {
        revision: 1,
        execution_id: execution_id.clone(),
        generation: generation.clone(),
        activation_id: context.activation_id().to_owned(),
        node_id: context.node_id().to_owned(),
        language: context.language().to_owned(),
        status,
        phase_timings_ms: context.timings(),
        phase_error: phase_error.clone(),
        output_keys: keys,
        output_truncated: truncated,
    };

    let mut result = build_result(output_keys.clone(), output_truncated);
    // Shrink `output_keys` so pre-overlay metadata fits under 1536B, leaving room
    // for `parent_agent_*` hierarchy fields inside the 2048B Go limit.
    while (result.validate().is_err()
        || wrapped_code_result_meta_len(&result) > MAX_CODE_RESULT_PRE_OVERLAY_BYTES)
        && !output_keys.is_empty()
    {
        output_keys.pop();
        output_truncated = true;
        result = build_result(output_keys.clone(), output_truncated);
    }
    let event = CodeResultEvent {
        result,
        output_json,
        emitted_at: Utc::now(),
    }
    .into_event(context.node_id())?;
    context
        .sender()
        .send(context.node_id(), context.scope(), event)
        .await
        .map_err(|_| invalid())
}

fn safe_error_code(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 128
        && value
            .bytes()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, b'.' | b'_' | b'-'))
}

fn identity(value: &str, maximum: usize) -> bool {
    !value.is_empty() && value.len() <= maximum && !value.chars().any(char::is_control)
}

fn decimal(value: &str, positive: bool) -> bool {
    value
        .parse::<u64>()
        .is_ok_and(|n| (!positive || n > 0) && n.to_string() == value)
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
        "graph.code.result_trace_invalid: Code result trace metadata is invalid.".into(),
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::agents::graph::code::CodeLanguage;
    use crate::agents::graph::node_events::pipeline_node_event_channel;
    use adk_rust::graph::{ExecutionConfig, NodeContext, State};
    use serde_json::json;

    #[test]
    fn code_result_redacts_secrets_strips_internal_keys_and_bounds_output() {
        let updates = vec![
            ("__elitea_internal".to_owned(), json!("skip")),
            ("messages".to_owned(), json!(["skip"])),
            ("api_token".to_owned(), json!("super-secret-value")),
            ("answer".to_owned(), json!("ok")),
        ];
        let (keys, truncated, json_str) = sanitize_code_updates(&updates);
        assert_eq!(keys, vec!["answer", "api_token"]);
        assert!(!truncated);
        assert!(!json_str.contains("super-secret-value"));
        assert!(!json_str.contains("__elitea_internal"));
        assert!(json_str.contains("[REDACTED]"));

        let oversized = vec![("big".to_owned(), json!("a".repeat(25_000)))];
        let (big_keys, big_truncated, big_json) = sanitize_code_updates(&oversized);
        assert_eq!(big_keys, vec!["big"]);
        assert!(big_truncated);
        assert!(big_json.contains("...[truncated]"));
        assert!(big_json.len() <= MAX_CODE_RESULT_OUTPUT_BYTES);
    }

    #[tokio::test]
    async fn emit_code_result_produces_deterministic_run_id_and_safe_catalog_error() {
        let (sender, receiver) = pipeline_node_event_channel();
        let ctx = NodeContext::new(State::new(), ExecutionConfig::new("root"), 1);
        let trace =
            CodeTraceContext::new("Code_1", CodeLanguage::Python, &[0xaa; 32], &ctx, sender)
                .unwrap();
        let _bound = trace.bind(("execution-1", 7)).unwrap();
        trace.record_phase_timing(CodePhase::Execution, 42, false);
        emit_code_result(
            &trace,
            None,
            Some((CodePhase::Execution, Some("raw stderr with sk-ant-secret!"))),
        )
        .await
        .unwrap();
        let mut drain = receiver
            .drain("original-invocation", "root-agent", "")
            .await
            .unwrap();
        let event = drain.try_recv().unwrap().unwrap();
        let parsed = CodeResultEvent::from_event(&event).unwrap().unwrap();
        assert_eq!(parsed.result.status, CodeResultStatus::Failed);
        assert_eq!(parsed.result.phase_timings_ms.execution, Some(42));
        let err = parsed.result.phase_error.as_ref().unwrap();
        assert_eq!(err.code, "graph.code.execution_failed");
        assert!(!err.message.contains("sk-ant-secret"));
        assert!(parsed.result.run_id().starts_with("code-result-"));
    }

    #[tokio::test]
    async fn emit_code_result_reserves_hierarchy_headroom_within_2048_bytes() {
        let (sender, receiver) = pipeline_node_event_channel();
        let ctx = NodeContext::new(State::new(), ExecutionConfig::new("root"), 1);
        let trace = CodeTraceContext::new(
            "Code_1",
            CodeLanguage::JavaScript,
            &[0xbb; 32],
            &ctx,
            sender,
        )
        .unwrap();
        let _bound = trace.bind(("execution-1", 7)).unwrap();
        let updates: Vec<(String, Value)> = (0..32)
            .map(|i| {
                (
                    format!("very_long_output_key_{i:02}_{}", "x".repeat(48)),
                    json!(i),
                )
            })
            .collect();
        emit_code_result(&trace, Some(&updates), None)
            .await
            .unwrap();
        let mut drain = receiver
            .drain("original-invocation", "root-agent", "")
            .await
            .unwrap();
        let event = drain.try_recv().unwrap().unwrap();
        let parsed = CodeResultEvent::from_event(&event).unwrap().unwrap();
        assert!(parsed.result.output_truncated);
        assert!(wrapped_code_result_meta_len(&parsed.result) <= MAX_CODE_RESULT_PRE_OVERLAY_BYTES);
    }
}
