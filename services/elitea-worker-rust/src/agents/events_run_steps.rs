//! Step records from the projector (ADR-0042 decision 1, #1499).
//!
//! The projector is the one place every model turn, tool call and final
//! answer of a run passes through with its whole context (the toolkit, the
//! masked arguments, the raw result, the usage), for the root agent, its
//! pipeline nodes and its sub-agents alike. It records the `model_call`,
//! `tool_call`, retrieval, delegation, output and output-limit cap steps here,
//! in the order it sees them; the lifecycle records approvals, run-ending
//! caps and errors.

use adk_rust::Event;
use chrono::{DateTime, SecondsFormat, Utc};
use serde_json::{Value, json};

use super::{ActiveToolCall, AgentEventProjector, pipeline_node_name};
use crate::protocol::elitea::runtime::v1::RunStepKindV1;
use crate::protocol::run_steps::{StepDraft, StepText, retrieval_from_tool, rfc3339_unix_ms};

/// What [`AgentEventProjector::record_model_step`] needs from a closed turn.
pub(super) struct ClosedModelTurn<'a> {
    pub(super) event: &'a Event,
    pub(super) timestamp_start: &'a str,
    pub(super) timestamp_finish: &'a str,
    pub(super) content: &'a str,
    pub(super) output_limited: bool,
}

/// When a model turn started: when its request was sent (#4149). ADK names the
/// turn's events `<invocation>_llm_<unix nanoseconds>` just before it sends the
/// request, after the callbacks that prepare it, so the wait for the first
/// token is part of the turn. An event without that name made no request (a
/// replayed answer, a pipeline's result): it starts at its own time. So does
/// one whose clock was set back meanwhile.
pub(super) fn turn_sent_at(event: &Event) -> String {
    event
        .id
        .rsplit_once("_llm_")
        .and_then(|(_, nanos)| nanos.parse::<i64>().ok())
        .map(DateTime::from_timestamp_nanos)
        .filter(|sent| *sent > DateTime::UNIX_EPOCH && *sent <= event.timestamp)
        .unwrap_or(event.timestamp)
        .to_rfc3339_opts(SecondsFormat::AutoSi, false)
}

/// `step` with the agent it belongs to (#4154, `RunStepV1.summary_json`):
/// `agent_depth` on every step, and `agent_name` and `parent_tool_call_id` on
/// a sub-agent's.
fn agent_step(step: StepDraft, agent: &super::StepAgent) -> StepDraft {
    let step = step.summary("agent_depth", json!(agent.depth));
    if agent.depth == 0 {
        return step;
    }
    step.summary("agent_name", json!(agent.name))
        .summary("parent_tool_call_id", json!(agent.parent_call_id))
}

impl AgentEventProjector {
    /// Record into `recorder` from now on, as the run's root projector:
    /// sub-agent projectors created later share it.
    pub(crate) fn attach_run_steps(
        &mut self,
        recorder: std::sync::Arc<crate::protocol::run_steps::RunStepRecorder>,
    ) {
        self.run_steps = Some(super::RunStepSink {
            recorder,
            root: true,
            agent: super::StepAgent::default(),
        });
    }

    /// A sub-agent's projector records into the root's recorder, but never
    /// the run's output. Its steps name the sub-agent and the parent's tool
    /// call that started it.
    pub(super) fn descendant_run_steps(
        &self,
        agent_name: &str,
        parent_call_id: &str,
    ) -> Option<super::RunStepSink> {
        self.run_steps.as_ref().map(|sink| super::RunStepSink {
            recorder: std::sync::Arc::clone(&sink.recorder),
            root: false,
            agent: super::StepAgent {
                depth: sink.agent.depth.saturating_add(1),
                name: agent_name.to_owned(),
                parent_call_id: parent_call_id.to_owned(),
            },
        })
    }

    /// A model turn closed: one `model_call` step, and a cap step when the
    /// provider stopped it at its output limit.
    ///
    /// Not every function-call event is a provider call. The runtime
    /// synthesizes two kinds, both carrying only function calls and no usage:
    /// a pipeline node's start of a toolkit or saved-application call (no
    /// finish reason; the call itself is the tool or delegation step), and,
    /// in a resumed generation, the replay adapters' re-emission of the calls
    /// the earlier generation's model made (direct HITL, application and
    /// pipeline replay), which that generation already reported. Neither is
    /// recorded as a model call.
    pub(super) fn record_model_step(&self, turn: &ClosedModelTurn<'_>) {
        let Some(sink) = self.run_steps.as_ref() else {
            return;
        };
        let recorder = &sink.recorder;
        let event = turn.event;
        let usage = event.llm_response.usage_metadata.as_ref();
        let calls = event.tool_calls();
        if usage.is_none()
            && turn.content.is_empty()
            && !calls.is_empty()
            && (recorder.is_resumed() || event.llm_response.finish_reason.is_none())
        {
            return;
        }
        let node_id = pipeline_node_name(event)
            .ok()
            .flatten()
            .unwrap_or_default()
            .to_owned();
        let model = self.context.model_name.clone();
        let mut step = agent_step(
            StepDraft::new(
                RunStepKindV1::ModelCall,
                model.clone(),
                rfc3339_unix_ms(turn.timestamp_start),
            ),
            &sink.agent,
        )
        .summary("model", json!(model))
        .summary(
            "finish_reason",
            event
                .llm_response
                .finish_reason
                .as_ref()
                .map_or(Value::Null, |reason| json!(format!("{reason:?}"))),
        )
        .summary("tool_calls", json!(calls.len()))
        .summary("output_limited", json!(turn.output_limited));
        if let Some(usage) = usage {
            step = step
                .summary("input_tokens", json!(usage.prompt_token_count))
                .summary("output_tokens", json!(usage.candidates_token_count))
                .summary("total_tokens", json!(usage.total_token_count))
                .summary(
                    "cached_input_tokens",
                    usage
                        .cache_read_input_token_count
                        .map_or(Value::Null, |count| json!(count)),
                )
                .summary(
                    "thinking_tokens",
                    usage
                        .thinking_token_count
                        .map_or(Value::Null, |count| json!(count)),
                );
        }
        step.ended_at_unix_ms = rfc3339_unix_ms(turn.timestamp_finish);
        step.node_id.clone_from(&node_id);
        // The answer text and the calls the model asked for; the arguments
        // ride the tool steps, masked.
        step.outputs = Some(StepText::json(&json!({
            "text": turn.content,
            "tool_calls": calls
                .iter()
                .map(|call| json!({"id": call.call_id, "name": call.name}))
                .collect::<Vec<_>>(),
        })));
        let ended = step.ended_at_unix_ms;
        recorder.record(step);
        if turn.output_limited {
            let mut cap = StepDraft::new(RunStepKindV1::Cap, "output_tokens", ended)
                .summary("cap", json!("output_tokens"))
                .summary("model", json!(self.context.model_name));
            cap.node_id = node_id;
            recorder.record(cap);
        }
    }

    /// A tool call completed: a delegation step for a saved agent or
    /// pipeline called as a tool, a retrieval step for a retrieval tool, a
    /// `tool_call` step otherwise. A failed call is the same step with
    /// `"status": "error"`.
    pub(super) fn record_tool_step(
        &self,
        call_id: &str,
        active: &ActiveToolCall,
        response: &Value,
        timestamp_finish: &str,
    ) {
        let Some(sink) = self.run_steps.as_ref() else {
            return;
        };
        let recorder = &sink.recorder;
        // A refused `call_tool` is a step of the carrier: the tool it named
        // did not run and does not count as failed.
        let shown = if active.carrier {
            active.name.as_str()
        } else {
            active.display_name.as_deref().unwrap_or(&active.name)
        };
        let error = response
            .as_object()
            .and_then(|value| value.get("error"))
            .and_then(Value::as_str);
        let retrieval = if active.application.is_none() {
            retrieval_from_tool(shown, &active.public_arguments, response)
        } else {
            None
        };
        // A sub-agent start is a delegation too (ADR-0044 decision 3): its
        // result carries the child's depth and effective grant digest, or the
        // refusal.
        let subagent_delegation = if active.application.is_none() && active.name == "spawn_agent" {
            response
                .get("delegation")
                .and_then(Value::as_object)
                .cloned()
        } else {
            None
        };
        let (kind, name) = match (&active.application, &retrieval) {
            (Some(application), _) => (RunStepKindV1::Delegation, application.display_name.clone()),
            (None, _) if subagent_delegation.is_some() => {
                (RunStepKindV1::Delegation, shown.to_owned())
            }
            (None, Some(_)) => (RunStepKindV1::Retrieval, shown.to_owned()),
            (None, None) => (RunStepKindV1::ToolCall, shown.to_owned()),
        };
        let mut step = agent_step(
            StepDraft::new(kind, name, rfc3339_unix_ms(&active.timestamp_start)),
            &sink.agent,
        )
        .summary("tool_call_id", json!(call_id))
        .summary(
            "status",
            json!(if error.is_some() { "error" } else { "ok" }),
        )
        .summary("error", error.map_or(Value::Null, |error| json!(error)));
        if let Some(application) = active.application.as_ref() {
            step = step
                .summary("agent_type", json!(application.agent_type))
                .summary("tool_name", json!(active.name))
                .summary("model", json!(application.model_name));
            if let Some(evidence) = application.guards.delegation() {
                for (key, value) in evidence.summary() {
                    step = step.summary(key, value);
                }
            }
        }
        if let Some(delegation) = subagent_delegation {
            if delegation.contains_key("code") {
                step = step.summary("delegation_refusal", Value::Object(delegation));
            } else {
                for key in ["depth", "effective_grant_digest"] {
                    if let Some(value) = delegation.get(key) {
                        let key = if key == "depth" {
                            "delegation_depth"
                        } else {
                            key
                        };
                        step = step.summary(key, value.clone());
                    }
                }
            }
        }
        if let Some(toolkit) = active.toolkit.as_ref() {
            step = step
                .summary("toolkit_name", json!(toolkit.name))
                .summary("toolkit_type", json!(toolkit.kind));
            if let Some(id) = toolkit.id {
                step.toolkit_id = id.to_string();
            }
        }
        if let Some(retrieval) = retrieval.as_ref() {
            step = step.summary("documents", json!(retrieval.documents.len()));
        }
        step.ended_at_unix_ms = rfc3339_unix_ms(timestamp_finish);
        step.node_id = active.pipeline_node_name.clone().unwrap_or_default();
        step.inputs = Some(StepText::json(&active.public_arguments));
        let outputs = StepText::json(response);
        // ADR-0058 E7.5 (#2685): the facades name this step in the envelope
        // of the result they send to the model, only when the stored text is
        // the bytes they wrap (`stored_outputs_digest`).
        let digest = crate::protocol::run_steps::stored_outputs_digest(&outputs);
        step.outputs = Some(outputs);
        step.retrieval = retrieval;
        if let (Some(step_id), Some(digest)) = (recorder.record(step), digest) {
            recorder.note_tool_step(call_id, &step_id, digest);
        }
    }

    /// The run's final answer: one output step citing the retrieval steps
    /// whose documents it names. Recorded by the root projector only (a
    /// sub-agent's answer is its delegation step's output).
    pub(super) fn record_output_step(
        &self,
        content: &str,
        output_limited: bool,
        occurred_at: DateTime<Utc>,
    ) {
        let Some(recorder) = self
            .run_steps
            .as_ref()
            .filter(|sink| sink.root)
            .map(|sink| &sink.recorder)
        else {
            return;
        };
        let mut step = StepDraft::new(
            RunStepKindV1::Output,
            "output",
            occurred_at.timestamp_millis(),
        )
        .summary("output_limited", json!(output_limited))
        .summary("bytes", json!(content.len()));
        step.outputs = Some(StepText::plain(content));
        recorder.record(step);
    }
}
