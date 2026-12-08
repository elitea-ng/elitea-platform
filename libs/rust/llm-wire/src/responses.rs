//! `OpenAI` `/llm/v1/responses` SSE event parser.
//!
//! Strictly reads SSE payloads emitted by `/llm/v1/responses` (reasoning
//! summary deltas, output text deltas, streamed `function_call` items, usage, and
//! terminal `response.completed` / `response.incomplete` status) under bounded
//! usage and tool-call caps.

use crate::openai::{DoneMatch, Usage, is_done};
use serde_json::{Map, Value};

/// Parsed event from an `OpenAI` `/llm/v1/responses` SSE stream.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ResponsesChunk {
    /// End-of-stream `[DONE]` sentinel (optional on `/responses`).
    Done,
    /// Non-semantic lifecycle event (`response.created`, `.in_progress`, `.part.*`, etc.).
    Ignore,
    /// Incremental reasoning summary text (`response.reasoning_summary_text.delta`).
    ReasoningDelta(String),
    /// Incremental visible output text (`response.output_text.delta`).
    TextDelta(String),
    /// Start of a function call output item (`response.output_item.added`).
    FunctionCallAdded {
        output_index: usize,
        call_id: String,
        name: String,
        arguments: String,
    },
    /// Incremental JSON arguments fragment (`response.function_call_arguments.delta`).
    FunctionCallArgumentsDelta { output_index: usize, delta: String },
    /// Completed JSON arguments for a function call (`response.function_call_arguments.done`).
    FunctionCallArgumentsDone {
        output_index: usize,
        arguments: String,
    },
    /// Finalized function call item (`response.output_item.done`).
    FunctionCallDone {
        output_index: usize,
        call_id: String,
        name: String,
        arguments: String,
    },
    /// Terminal `response.completed` or `response.incomplete` event.
    Terminal {
        incomplete_reason: Option<String>,
        usage: Option<Usage>,
    },
}

/// Errors raised by [`parse_responses_event`].
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ResponsesChunkError {
    /// Upstream `error` or `response.failed` event.
    ProviderError,
    /// Malformed or unexpected JSON shape.
    Malformed,
    /// Too many output indices / tool calls.
    TooManyToolCalls,
}

fn parse_responses_usage(usage: Option<&Value>, max_count: u64) -> Option<Usage> {
    let obj = usage?.as_object()?;
    let count = |key: &str| {
        obj.get(key)
            .and_then(Value::as_u64)
            .filter(|v| *v <= max_count)
    };
    let prompt_tokens = count("input_tokens")?;
    let completion_tokens = count("output_tokens")?;
    let total_tokens = prompt_tokens
        .checked_add(completion_tokens)
        .filter(|total| *total <= max_count)?;
    if let Some(reported) = obj.get("total_tokens").and_then(Value::as_u64)
        && reported != total_tokens
    {
        return None;
    }
    let reasoning_tokens = obj
        .get("output_tokens_details")
        .and_then(|d| d.get("reasoning_tokens"))
        .and_then(Value::as_u64)
        .filter(|v| *v <= max_count);
    let cached_tokens = obj
        .get("input_tokens_details")
        .and_then(|d| d.get("cached_tokens"))
        .and_then(Value::as_u64)
        .filter(|v| *v <= max_count);
    Some(Usage {
        prompt_tokens,
        completion_tokens,
        total_tokens,
        reasoning_tokens,
        cached_tokens,
    })
}

fn required_output_index(
    obj: &serde_json::Map<String, Value>,
    max_calls: usize,
) -> Result<usize, ResponsesChunkError> {
    let raw = obj
        .get("output_index")
        .and_then(Value::as_u64)
        .ok_or(ResponsesChunkError::Malformed)?;
    let idx = usize::try_from(raw).map_err(|_| ResponsesChunkError::TooManyToolCalls)?;
    if idx >= max_calls.saturating_mul(4).max(64) {
        return Err(ResponsesChunkError::TooManyToolCalls);
    }
    Ok(idx)
}

/// Parses one SSE `data` payload from `/llm/v1/responses`.
///
/// # Errors
///
/// Returns [`ResponsesChunkError`] when the payload carries an upstream error,
/// is malformed JSON, or exceeds `max_calls`.
pub fn parse_responses_event(
    bytes: &[u8],
    max_calls: usize,
    max_usage_count: u64,
) -> Result<ResponsesChunk, ResponsesChunkError> {
    if is_done(bytes, DoneMatch::Exact) {
        return Ok(ResponsesChunk::Done);
    }
    let value: Value = serde_json::from_slice(bytes).map_err(|_| ResponsesChunkError::Malformed)?;
    let obj = value.as_object().ok_or(ResponsesChunkError::Malformed)?;
    if obj.get("error").is_some_and(|e| !e.is_null()) {
        return Err(ResponsesChunkError::ProviderError);
    }
    let kind = obj
        .get("type")
        .and_then(Value::as_str)
        .ok_or(ResponsesChunkError::Malformed)?;

    match kind {
        "error" | "response.failed" => Err(ResponsesChunkError::ProviderError),
        "response.reasoning_summary_text.delta" => {
            let delta = obj
                .get("delta")
                .and_then(Value::as_str)
                .ok_or(ResponsesChunkError::Malformed)?;
            Ok(ResponsesChunk::ReasoningDelta(delta.to_owned()))
        }
        "response.output_text.delta" => {
            let delta = obj
                .get("delta")
                .and_then(Value::as_str)
                .ok_or(ResponsesChunkError::Malformed)?;
            Ok(ResponsesChunk::TextDelta(delta.to_owned()))
        }
        "response.output_item.added" => Ok(match parse_output_function_call(obj, max_calls)? {
            Some((output_index, call_id, name, arguments)) => ResponsesChunk::FunctionCallAdded {
                output_index,
                call_id,
                name,
                arguments,
            },
            None => ResponsesChunk::Ignore,
        }),
        "response.function_call_arguments.delta" => {
            let output_index = required_output_index(obj, max_calls)?;
            let delta = obj
                .get("delta")
                .and_then(Value::as_str)
                .ok_or(ResponsesChunkError::Malformed)?;
            Ok(ResponsesChunk::FunctionCallArgumentsDelta {
                output_index,
                delta: delta.to_owned(),
            })
        }
        "response.function_call_arguments.done" => {
            let output_index = required_output_index(obj, max_calls)?;
            let arguments = obj
                .get("arguments")
                .and_then(Value::as_str)
                .ok_or(ResponsesChunkError::Malformed)?;
            Ok(ResponsesChunk::FunctionCallArgumentsDone {
                output_index,
                arguments: arguments.to_owned(),
            })
        }
        "response.output_item.done" => Ok(match parse_output_function_call(obj, max_calls)? {
            Some((output_index, call_id, name, arguments)) => ResponsesChunk::FunctionCallDone {
                output_index,
                call_id,
                name,
                arguments,
            },
            None => ResponsesChunk::Ignore,
        }),
        "response.completed" | "response.incomplete" => {
            Ok(parse_terminal_responses_event(obj, kind, max_usage_count))
        }
        _ => Ok(ResponsesChunk::Ignore),
    }
}

fn parse_output_function_call(
    obj: &Map<String, Value>,
    max_calls: usize,
) -> Result<Option<(usize, String, String, String)>, ResponsesChunkError> {
    let output_index = required_output_index(obj, max_calls)?;
    let item = obj
        .get("item")
        .and_then(Value::as_object)
        .ok_or(ResponsesChunkError::Malformed)?;
    if item.get("type").and_then(Value::as_str) != Some("function_call") {
        return Ok(None);
    }
    let call_id = item
        .get("call_id")
        .or_else(|| item.get("id"))
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .ok_or(ResponsesChunkError::Malformed)?;
    let name = item
        .get("name")
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .ok_or(ResponsesChunkError::Malformed)?;
    let arguments = item
        .get("arguments")
        .and_then(Value::as_str)
        .unwrap_or_default();
    Ok(Some((
        output_index,
        call_id.to_owned(),
        name.to_owned(),
        arguments.to_owned(),
    )))
}

fn parse_terminal_responses_event(
    obj: &Map<String, Value>,
    kind: &str,
    max_usage_count: u64,
) -> ResponsesChunk {
    let resp = obj.get("response").and_then(Value::as_object);
    let usage = resp.and_then(|r| parse_responses_usage(r.get("usage"), max_usage_count));
    let incomplete_reason = resp
        .and_then(|r| r.get("incomplete_details"))
        .and_then(Value::as_object)
        .and_then(|d| d.get("reason"))
        .and_then(Value::as_str)
        .map(str::to_owned)
        .or_else(|| (kind == "response.incomplete").then(|| "max_output_tokens".to_owned()));
    ResponsesChunk::Terminal {
        incomplete_reason,
        usage,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn parses_reasoning_summary_text_and_function_calls() {
        let r_delta = parse_responses_event(
            json!({
                "type": "response.reasoning_summary_text.delta",
                "delta": "Planning next step"
            })
            .to_string()
            .as_bytes(),
            16,
            i32::MAX as u64,
        )
        .unwrap();
        assert_eq!(
            r_delta,
            ResponsesChunk::ReasoningDelta("Planning next step".to_owned())
        );

        let added = parse_responses_event(
            json!({
                "type": "response.output_item.added",
                "output_index": 1,
                "item": {"type": "function_call", "call_id": "call_1", "name": "lookup", "arguments": ""}
            })
            .to_string()
            .as_bytes(),
            16,
            i32::MAX as u64,
        )
        .unwrap();
        assert_eq!(
            added,
            ResponsesChunk::FunctionCallAdded {
                output_index: 1,
                call_id: "call_1".to_owned(),
                name: "lookup".to_owned(),
                arguments: String::new(),
            }
        );

        let completed = parse_responses_event(
            json!({
                "type": "response.completed",
                "response": {
                    "status": "completed",
                    "usage": {
                        "input_tokens": 12,
                        "output_tokens": 8,
                        "total_tokens": 20,
                        "output_tokens_details": {"reasoning_tokens": 5},
                        "input_tokens_details": {"cached_tokens": 4}
                    }
                }
            })
            .to_string()
            .as_bytes(),
            16,
            i32::MAX as u64,
        )
        .unwrap();
        assert_eq!(
            completed,
            ResponsesChunk::Terminal {
                incomplete_reason: None,
                usage: Some(Usage {
                    prompt_tokens: 12,
                    completion_tokens: 8,
                    total_tokens: 20,
                    reasoning_tokens: Some(5),
                    cached_tokens: Some(4),
                }),
            }
        );
    }
}
