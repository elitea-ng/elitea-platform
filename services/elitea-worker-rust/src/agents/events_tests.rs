use adk_rust::graph::interrupt::{GraphInterruptPayload, INTERRUPT_METADATA_KEY};
use adk_rust::{Content, Event, FinishReason, Part, ToolConfirmationDecision};
use chrono::{TimeZone, Utc};
use elitea_object_ids::{ApplicationId, DelegationGrantId, ToolkitId};
use serde_json::{Value, json};

use super::events::{
    AgentEventProjectionContext, AgentEventProjectionErrorCode, AgentEventProjector,
    ApplicationToolPresentationCatalog, CompletedAgentBrowserOutput,
    DESCENDANT_CONTAINER_INVOCATION_KEY, DESCENDANT_PARENT_CALL_KEY, ToolkitAttributionCatalog,
};
use super::graph::pipeline_result_event;
use crate::protocol::elitea::runtime::v1::NodeEventV1;
use crate::protocol::node_event::{
    MAX_CURRENT_NODE_EVENT_JSON_BYTES, encode_current_node_event_json,
};

fn timestamp(second: u32) -> chrono::DateTime<Utc> {
    Utc.with_ymd_and_hms(2026, 8, 14, 12, 0, second)
        .single()
        .expect("fixture timestamp")
}

fn current(event: &NodeEventV1) -> Value {
    serde_json::from_slice(
        &encode_current_node_event_json(event).expect("valid projected browser event"),
    )
    .expect("projected JSON")
}

fn projection_error(
    result: Result<
        super::events::ProjectedAgentEventBatch,
        super::events::AgentEventProjectionError,
    >,
) -> super::events::AgentEventProjectionError {
    match result {
        Ok(_) => panic!("expected event projection to fail"),
        Err(error) => error,
    }
}

fn event(id: &str, second: u32, partial: bool, complete: bool, parts: Vec<Part>) -> Event {
    let mut event = Event::with_id(id, "invocation-1");
    event.timestamp = timestamp(second);
    event.author = "root-agent".to_owned();
    event.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts,
    });
    event.llm_response.partial = partial;
    event.llm_response.turn_complete = complete;
    if complete || !partial {
        event.llm_response.finish_reason = Some(FinishReason::Stop);
    }
    event
}

fn descendant_model_event(
    id: &str,
    invocation_id: &str,
    author: &str,
    second: u32,
    parts: Vec<Part>,
    container_invocation_id: &str,
    parent_call_id: &str,
) -> Event {
    let mut event = Event::with_id(id, invocation_id);
    event.timestamp = timestamp(second);
    event.author = author.to_owned();
    event.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts,
    });
    event.llm_response.turn_complete = true;
    event.llm_response.finish_reason = Some(FinishReason::Stop);
    event.provider_metadata.insert(
        DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
        container_invocation_id.to_owned(),
    );
    event.provider_metadata.insert(
        DESCENDANT_PARENT_CALL_KEY.to_owned(),
        parent_call_id.to_owned(),
    );
    event
}

fn nested_application_catalog() -> ApplicationToolPresentationCatalog {
    let mut children = ApplicationToolPresentationCatalog::default();
    children
        .insert_runtime(
            "elitea_agent_b2c8fe5fdfaa53682bc8de3e".to_owned(),
            "Name Resolver".to_owned(),
            "agent".to_owned(),
            "child-model".to_owned(),
            ApplicationToolPresentationCatalog::default(),
            super::events::ApplicationToolGuardCatalogs::default(),
        )
        .expect("child presentation");
    let mut applications = ApplicationToolPresentationCatalog::default();
    applications
        .insert_runtime(
            "elitea_agent_d1cb96ca83e55dc7b5dafb61".to_owned(),
            "Full Name Resolver".to_owned(),
            "agent".to_owned(),
            "orchestrator-model".to_owned(),
            children,
            super::events::ApplicationToolGuardCatalogs::default(),
        )
        .expect("root presentation");
    applications
}

fn terminal_event_without_content(id: &str, second: u32) -> Event {
    let mut event = Event::with_id(id, "invocation-1");
    event.timestamp = timestamp(second);
    event.author = "root-agent".to_owned();
    event.llm_response.partial = false;
    event.llm_response.turn_complete = true;
    event.llm_response.finish_reason = Some(FinishReason::Stop);
    event
}

fn context_status_event() -> Event {
    let mut event = Event::new("invocation-1");
    event.author = "root-agent".into();
    event.llm_response.partial = true;
    event.provider_metadata.insert(super::context_status::METADATA_KEY.into(), json!({
        "version":1, "phase":"compacting", "budget_mode":"balanced", "total_tokens":272_000,
        "usable_input_tokens":205_280, "reserved_output_tokens":64_000, "safety_margin_tokens":2720,
        "estimated_input_tokens":190_000, "compaction_trigger_tokens":184_752, "compaction_target_tokens":143_696,
    }).to_string());
    event
}

#[test]
fn context_status_preserves_model_turn_boundaries_and_scopes_pipeline_nodes() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
    projector.start(timestamp(0)).unwrap();
    let status = context_status_event();
    let batch: Vec<_> = projector
        .project(&status)
        .unwrap()
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(batch.len(), 1);
    assert_eq!(batch[0]["type"], "agent_context_status");
    assert_eq!(batch[0]["response_metadata"]["model_scope"], "agent");
    assert_eq!(
        batch[0]["response_metadata"]["context_status"]["reserved_output_tokens"],
        64_000
    );
    assert_eq!(batch[0]["content"], Value::Null);
    let model = event(
        "answer",
        2,
        false,
        true,
        vec![Part::Text {
            text: "One answer".into(),
        }],
    );
    let batch: Vec<_> = projector
        .project(&model)
        .unwrap()
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(batch[0]["type"], "agent_llm_start");
    let mut pipeline_status = status;
    pipeline_status.provider_metadata.insert(
        super::graph::PIPELINE_NODE_METADATA_KEY.into(),
        "review_model".into(),
    );
    let batch: Vec<_> = projector
        .project(&pipeline_status)
        .unwrap()
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(batch.len(), 1);
    assert_eq!(
        batch[0]["response_metadata"]["model_scope"],
        "pipeline_node"
    );
    assert_eq!(batch[0]["response_metadata"]["node_name"], "review_model");
}

#[test]
fn child_context_status_keeps_the_exact_parent_call_hierarchy() {
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        nested_application_catalog(),
    )
    .unwrap();
    projector.start(timestamp(0)).unwrap();
    projector
        .project(&event(
            "delegation",
            1,
            false,
            true,
            vec![Part::FunctionCall {
                name: "elitea_agent_d1cb96ca83e55dc7b5dafb61".into(),
                args: json!({"task":"Child task"}),
                id: Some("child-call-1".into()),
                thought_signature: None,
            }],
        ))
        .unwrap();
    let mut status = context_status_event();
    status.invocation_id = "child-invocation-1".into();
    status.author = "elitea_agent_d1cb96ca83e55dc7b5dafb61".into();
    status.provider_metadata.insert(
        DESCENDANT_CONTAINER_INVOCATION_KEY.into(),
        "invocation-1".into(),
    );
    status
        .provider_metadata
        .insert(DESCENDANT_PARENT_CALL_KEY.into(), "child-call-1".into());
    let batch: Vec<_> = projector
        .project(&status)
        .unwrap()
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(batch.len(), 1);
    let metadata = &batch[0]["response_metadata"];
    assert_eq!(metadata["parent_agent_call_id"], "child-call-1");
    assert_eq!(metadata["parent_agent_path"][0]["call_id"], "child-call-1");
    assert_eq!(metadata["context_status"]["phase"], "compacting");
    assert_eq!(metadata["model_scope"], "agent");
}

fn pipeline_hitl_event(data: Value) -> Event {
    let payload = GraphInterruptPayload {
        kind: "dynamic".to_owned(),
        node: None,
        message: Some("Review the generated answer.".to_owned()),
        data: Some(data),
        thread_id: "thread-1".to_owned(),
        checkpoint_id: "checkpoint-7".to_owned(),
    };
    let mut event = Event::with_id("graph-interrupt", "invocation-1");
    event.timestamp = timestamp(1);
    event.author = "root-agent".to_owned();
    event.llm_response.content = Some(Content {
        role: "assistant".to_owned(),
        parts: vec![Part::Text {
            text: "Dynamic interrupt: Review the generated answer.".to_owned(),
        }],
    });
    event.provider_metadata.insert(
        INTERRUPT_METADATA_KEY.to_owned(),
        payload.to_metadata_value(),
    );
    event
}

fn pipeline_tool_hitl_event(data: Value) -> Event {
    let message = "Example Corp requires approval before reading customer records.";
    let payload = GraphInterruptPayload {
        kind: "dynamic".to_owned(),
        node: None,
        message: Some(message.to_owned()),
        data: Some(data),
        thread_id: "thread-1".to_owned(),
        checkpoint_id: "checkpoint-8".to_owned(),
    };
    let mut event = Event::with_id("graph-tool-interrupt", "invocation-1");
    event.timestamp = timestamp(1);
    event.author = "root-agent".to_owned();
    event.llm_response.content = Some(Content {
        role: "assistant".to_owned(),
        parts: vec![Part::Text {
            text: format!("Dynamic interrupt: {message}"),
        }],
    });
    event.provider_metadata.insert(
        INTERRUPT_METADATA_KEY.to_owned(),
        payload.to_metadata_value(),
    );
    event
}

fn pipeline_mcp_auth_event(data: Value) -> Event {
    let message = data
        .get("message")
        .and_then(Value::as_str)
        .expect("MCP authorization fixture message")
        .to_owned();
    let payload = GraphInterruptPayload {
        kind: "dynamic".to_owned(),
        node: None,
        message: Some(message.clone()),
        data: Some(data),
        thread_id: "thread-1".to_owned(),
        checkpoint_id: "checkpoint-mcp-1".to_owned(),
    };
    let mut event = Event::with_id("graph-mcp-interrupt", "invocation-1");
    event.timestamp = timestamp(1);
    event.author = "root-agent".to_owned();
    event.llm_response.content = Some(Content {
        role: "assistant".to_owned(),
        parts: vec![Part::Text {
            text: format!("Dynamic interrupt: {message}"),
        }],
    });
    event.provider_metadata.insert(
        INTERRUPT_METADATA_KEY.to_owned(),
        payload.to_metadata_value(),
    );
    event
}

fn nested_pipeline_hitl_event(child_checkpoint_id: &str, child_thread: &str) -> Event {
    let message = "Review the generated answer.";
    let payload = GraphInterruptPayload {
        kind: "dynamic".to_owned(),
        node: None,
        message: Some(format!("delegate: {message}")),
        data: Some(json!({
            "subgraph": "delegate",
            "thread": child_thread,
            "checkpoint_id": child_checkpoint_id,
            "data": {
                "schema_revision": "elitea.graph.hitl-interrupt.v1",
                "type": "hitl",
                "interaction_type": "pipeline_hitl_node",
                "history_contract_version": 1,
                "guardrail_type": "pipeline_hitl",
                "node_name": "review",
                "message": message,
                "available_actions": ["approve", "reject"],
                "routes": {"approve": "publish", "reject": "END"},
                "edit_state_key": null,
                "definition_digest": format!("sha256:{}", "3".repeat(64)),
            }
        })),
        thread_id: "thread-1".to_owned(),
        checkpoint_id: "parent-checkpoint-9".to_owned(),
    };
    let mut event = Event::with_id("nested-graph-interrupt", "invocation-1");
    event.timestamp = timestamp(1);
    event.author = "root-agent".to_owned();
    event.llm_response.content = Some(Content {
        role: "assistant".to_owned(),
        parts: vec![Part::Text {
            text: format!("Dynamic interrupt: delegate: {message}"),
        }],
    });
    event.provider_metadata.insert(
        INTERRUPT_METADATA_KEY.to_owned(),
        payload.to_metadata_value(),
    );
    event
}

fn deeply_nested_pipeline_hitl_event(
    first_checkpoint_id: &str,
    second_checkpoint_id: &str,
    second_thread: &str,
) -> Event {
    let message = "Review the generated answer.";
    let payload = GraphInterruptPayload {
        kind: "dynamic".to_owned(),
        node: None,
        message: Some(format!("delegate: specialist: {message}")),
        data: Some(json!({
            "subgraph": "delegate",
            "thread": "thread-1/delegate",
            "checkpoint_id": first_checkpoint_id,
            "data": {
                "subgraph": "specialist",
                "thread": second_thread,
                "checkpoint_id": second_checkpoint_id,
                "data": {
                    "schema_revision": "elitea.graph.hitl-interrupt.v1",
                    "type": "hitl",
                    "interaction_type": "pipeline_hitl_node",
                    "history_contract_version": 1,
                    "guardrail_type": "pipeline_hitl",
                    "node_name": "review",
                    "message": message,
                    "available_actions": ["approve", "reject"],
                    "routes": {"approve": "publish", "reject": "END"},
                    "edit_state_key": null,
                    "definition_digest": format!("sha256:{}", "3".repeat(64)),
                }
            }
        })),
        thread_id: "thread-1".to_owned(),
        checkpoint_id: "parent-checkpoint-9".to_owned(),
    };
    let mut event = Event::with_id("deeply-nested-graph-interrupt", "invocation-1");
    event.timestamp = timestamp(1);
    event.author = "root-agent".to_owned();
    event.llm_response.content = Some(Content {
        role: "assistant".to_owned(),
        parts: vec![Part::Text {
            text: format!("Dynamic interrupt: delegate: specialist: {message}"),
        }],
    });
    event.provider_metadata.insert(
        INTERRUPT_METADATA_KEY.to_owned(),
        payload.to_metadata_value(),
    );
    event
}

#[test]
#[allow(clippy::too_many_lines)] // One ordered browser lifecycle is clearer as one trace.
fn ordinary_stream_matches_current_text_lifecycle_without_a_heap_event_queue() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(
        json!({"id": 11, "version_id": "00000000-0000-0000-0000-000000000022"}),
    ))
    .expect("projector");

    let start: Vec<_> = projector
        .start(timestamp(0))
        .expect("agent start")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(start.len(), 1);
    assert_eq!(start[0]["type"], "agent_start");
    assert_eq!(start[0]["stream_id"], "conversation-1");
    assert_eq!(start[0]["execution_generation"], "generation-1");

    let first = event(
        "llm-1",
        1,
        true,
        false,
        vec![
            Part::Thinking {
                thinking: "why".to_owned(),
                signature: None,
            },
            Part::Text {
                text: "hel".to_owned(),
            },
        ],
    );
    let first: Vec<_> = projector
        .project(&first)
        .expect("first chunk")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(
        first
            .iter()
            .map(|event| event["type"].as_str())
            .collect::<Vec<_>>(),
        [Some("agent_llm_start"), Some("agent_llm_chunk")]
    );
    assert_eq!(first[1]["content"], "hel");
    assert_eq!(first[1]["thinking"], "why");

    let cumulative = event(
        "llm-1",
        2,
        true,
        false,
        vec![
            Part::Thinking {
                thinking: " now".to_owned(),
                signature: None,
            },
            Part::Text {
                text: "lo".to_owned(),
            },
        ],
    );
    let cumulative: Vec<_> = projector
        .project(&cumulative)
        .expect("delta chunk")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(cumulative.len(), 1);
    assert_eq!(cumulative[0]["content"], "lo");
    assert_eq!(cumulative[0]["thinking"], " now");

    // A streaming provider's terminal event carries only its own delta, here
    // none: the turn is what the partials streamed.
    let completed = event("llm-1", 3, false, true, Vec::new());
    let completed: Vec<_> = projector
        .project(&completed)
        .expect("completed turn")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(
        completed
            .iter()
            .map(|event| event["type"].as_str())
            .collect::<Vec<_>>(),
        [Some("agent_llm_end"), Some("partial_message")]
    );
    assert_eq!(
        completed[1]["response_metadata"]["thinking_steps"][0]["text"],
        "hello"
    );

    let terminal: Vec<_> = projector
        .finish_after_eos(CompletedAgentBrowserOutput::fixture("hello"), timestamp(4))
        .expect("EOS projection")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(
        terminal
            .iter()
            .map(|event| event["type"].as_str())
            .collect::<Vec<_>>(),
        [
            Some("pipeline_finish"),
            Some("agent_response"),
            Some("full_message")
        ]
    );
    assert_eq!(terminal[0]["content"], "hello");
    assert_eq!(terminal[0]["response_metadata"]["should_continue"], false);
    assert_eq!(
        terminal[2]["response_metadata"]["application_details"],
        json!({"id": 11, "version_id": "00000000-0000-0000-0000-000000000022"})
    );
}

/// The user-visible half of the skipped-capability record: the turn's
/// `agent_start` and final `full_message` both carry it, and a turn that
/// skipped nothing carries no such key at all.
#[test]
fn skipped_capabilities_ride_agent_start_and_the_final_message() {
    let skipped = json!({"items": [{
        "kind": "toolkit", "name": "wiki", "type": "confluence",
        "reason_code": "unsupported_toolkit_family",
        "reason": "this toolkit type is not available on this worker yet, so its tools were left out",
    }], "more": 2});
    let mut projector = AgentEventProjector::new(
        AgentEventProjectionContext::fixture(json!({}))
            .with_skipped_capabilities(Some(skipped.clone())),
    )
    .expect("projector");
    let start = current(
        &projector
            .start(timestamp(0))
            .expect("start")
            .into_iter()
            .next()
            .unwrap(),
    );
    assert_eq!(
        start["response_metadata"]["skipped_capabilities"],
        json!(skipped)
    );
    projector
        .project(&event(
            "llm-1",
            1,
            false,
            true,
            vec![Part::Text {
                text: "hi".to_owned(),
            }],
        ))
        .expect("turn");
    let terminal: Vec<_> = projector
        .finish_after_eos(CompletedAgentBrowserOutput::fixture("hi"), timestamp(2))
        .expect("terminal")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    let full = terminal
        .iter()
        .find(|event| event["type"] == "full_message")
        .expect("full_message");
    assert_eq!(
        full["response_metadata"]["skipped_capabilities"],
        json!(skipped)
    );

    let mut quiet =
        AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).expect("quiet");
    let start = current(
        &quiet
            .start(timestamp(0))
            .expect("start")
            .into_iter()
            .next()
            .unwrap(),
    );
    assert!(
        start["response_metadata"]
            .get("skipped_capabilities")
            .is_none()
    );
}

/// A turn that PAUSES (human-in-the-loop) is persisted from the pause event,
/// so that event carries the list too, or a paused reply would lose its notice.
#[test]
fn skipped_capabilities_ride_a_human_in_the_loop_pause() {
    let skipped = json!({"items": [{
        "kind": "internal_tool", "name": "swarm",
        "reason_code": "internal_tool_unsupported", "reason": "r",
    }]});
    let mut projector = AgentEventProjector::new(
        AgentEventProjectionContext::pipeline_fixture(json!({}))
            .with_skipped_capabilities(Some(skipped.clone())),
    )
    .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let event = pipeline_hitl_event(json!({
        "schema_revision": "elitea.graph.hitl-interrupt.v1",
        "type": "hitl",
        "interaction_type": "pipeline_hitl_node",
        "history_contract_version": 1,
        "guardrail_type": "pipeline_hitl",
        "node_name": "review",
        "message": "Review the generated answer.",
        "available_actions": ["approve", "reject", "edit"],
        "routes": {"approve": "publish", "reject": "END", "edit": "revise"},
        "edit_state_key": "answer",
        "definition_digest": format!("sha256:{}", "1".repeat(64)),
    }));
    let projected = projector.project(&event).expect("pause");
    let pause = current(&projected.into_iter().next().expect("one event"));
    assert_eq!(pause["type"], "agent_hitl_interrupt");
    assert_eq!(pause["response_metadata"]["skipped_capabilities"], skipped);
}

/// Multi-byte names are bounded in bytes, so the event that carries the list
/// still encodes under the node-event cap however long the stored names are.
#[test]
fn a_skipped_list_of_multi_byte_names_still_fits_the_node_event() {
    use super::skipped_capabilities::skipped_capabilities;
    let children: Vec<_> = (0..200)
        .map(|index| super::application_tools::SkippedApplicationChild {
            agent_type: "pipeline".to_owned(),
            name: format!("{index:03}{}", "界".repeat(500)),
            too_large: false,
            suspended: false,
        })
        .collect();
    let list = skipped_capabilities(
        &[],
        super::internal_tools::InternalToolCatalog::empty(),
        &children,
    );
    let mut projector = AgentEventProjector::new(
        AgentEventProjectionContext::fixture(json!({})).with_skipped_capabilities(list),
    )
    .expect("projector");
    let start = projector
        .start(timestamp(0))
        .expect("an oversized list must not fail the event");
    let start = current(&start.into_iter().next().expect("start"));
    assert!(
        start["response_metadata"]["skipped_capabilities"]["more"]
            .as_u64()
            .unwrap()
            > 0
    );
}

#[test]
fn completed_text_projection_is_independent_of_provider_chunk_count() {
    for fragments in [1, 255, 256, 257, 285, 2048] {
        let mut projector =
            AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
                .expect("projector");
        projector.start(timestamp(0)).unwrap();
        let text = "é".repeat(fragments);
        let parts = text
            .chars()
            .map(|c| Part::Text {
                text: c.to_string(),
            })
            .collect();
        let projected = projector
            .project(&event("fragmented", 1, false, true, parts))
            .expect("bounded text must not fail due to provider fragmentation");
        assert!(
            projected
                .into_iter()
                .map(|e| current(&e))
                .any(|e| e["response_metadata"]["thinking_steps"][0]["text"] == text)
        );
    }
}

#[test]
fn fragmented_projection_retains_byte_logical_part_and_work_bounds() {
    let oversized = vec![Part::Text {
        text: "x".repeat(4 * 1024 * 1024 + 1),
    }];
    let empty_flood = vec![
        Part::Text {
            text: String::new()
        };
        60 * 1024 + 1
    ];
    let distinct_blocks = (0..257)
        .map(|i| {
            if i % 2 == 0 {
                Part::Text { text: "x".into() }
            } else {
                Part::Thinking {
                    thinking: "y".into(),
                    signature: None,
                }
            }
        })
        .collect();
    for parts in [oversized, empty_flood, distinct_blocks] {
        let mut projector =
            AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
                .expect("projector");
        projector.start(timestamp(0)).unwrap();
        assert_eq!(
            projection_error(projector.project(&event("bounded", 1, false, true, parts))).code(),
            AgentEventProjectionErrorCode::ResourceExhausted
        );
    }
}

#[test]
fn long_escaped_model_output_uses_bounded_frames_and_a_complete_result_reference() {
    for text in ["🦀\n\"\\".repeat(12_000), "answer ".repeat(100_000)] {
        let mut projector =
            AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
        projector.start(timestamp(0)).unwrap();
        let model = event(
            "large-model",
            1,
            false,
            true,
            vec![Part::Text { text: text.clone() }],
        );
        let projected: Vec<_> = projector
            .project(&model)
            .unwrap()
            .into_iter()
            .map(|e| current(&e))
            .collect();
        let restored: String = projected
            .iter()
            .filter(|e| e["type"] == "partial_message")
            .map(|e| {
                e["response_metadata"]["thinking_steps"][0]["text"]
                    .as_str()
                    .unwrap()
            })
            .collect();
        assert_eq!(restored, text);
        let terminal: Vec<_> = projector
            .finish_after_eos(
                CompletedAgentBrowserOutput::ordinary(text.clone(), "thread-1".into()).unwrap(),
                timestamp(2),
            )
            .unwrap()
            .into_iter()
            .map(|e| current(&e))
            .collect();
        let mut offset = 0;
        let mut result = String::new();
        for chunk in terminal
            .iter()
            .filter(|e| e["type"] == "agent_result_chunk")
        {
            assert_eq!(
                chunk["response_metadata"]["result_chunk_v1"]["offset_bytes"],
                offset
            );
            let value = chunk["content"].as_str().unwrap();
            assert!(value.len() <= 8192);
            result.push_str(value);
            offset += value.len();
        }
        assert_eq!(result, text);
        let full = terminal.last().unwrap();
        assert_eq!(full["type"], "full_message");
        assert!(full["content"].is_null());
        assert_eq!(
            full["response_metadata"]["result_ref_v1"]["total_bytes"],
            text.len()
        );
    }
}

/// #6675: a partial delta that starts with the text so far is new text. The
/// old prefix test read `"a"`, `"a"`, `"ab"` as restatements and produced
/// `"ab"` instead of `"aaab"`, for the answer and for thinking alike.
#[test]
fn partial_deltas_repeating_the_prefix_always_append_for_content_and_thinking() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let mut streamed_text = String::new();
    let mut streamed_thinking = String::new();
    for (second, delta) in [(1, "a"), (2, "a"), (3, "ab")] {
        let projected: Vec<_> = projector
            .project(&event(
                "llm-repeat",
                second,
                true,
                false,
                vec![
                    Part::Thinking {
                        thinking: delta.to_owned(),
                        signature: None,
                    },
                    Part::Text {
                        text: delta.to_owned(),
                    },
                ],
            ))
            .expect("delta")
            .into_iter()
            .map(|event| current(&event))
            .collect();
        let chunk = projected
            .iter()
            .find(|event| event["type"] == "agent_llm_chunk")
            .expect("every delta streams a chunk");
        assert_eq!(chunk["content"], delta);
        assert_eq!(chunk["thinking"], delta);
        streamed_text.push_str(chunk["content"].as_str().unwrap_or_default());
        streamed_thinking.push_str(chunk["thinking"].as_str().unwrap_or_default());
    }
    assert_eq!(streamed_text, "aaab");
    assert_eq!(streamed_thinking, "aaab");

    // After partials, the terminal (non-partial) event carries only its own
    // delta, as every streaming provider emits it. A terminal delta that
    // starts with the text so far ("ab" after "aaab"... here "a") is still
    // new text and appends.
    let completed: Vec<_> = projector
        .project(&event(
            "llm-repeat",
            4,
            false,
            true,
            vec![
                Part::Thinking {
                    thinking: "aaab!".to_owned(),
                    signature: None,
                },
                Part::Text {
                    text: "aaab!".to_owned(),
                },
            ],
        ))
        .expect("terminal delta")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    let chunk = completed
        .iter()
        .find(|event| event["type"] == "agent_llm_chunk")
        .expect("the terminal delta streams");
    assert_eq!(chunk["content"], "aaab!");
    let step = completed
        .iter()
        .find_map(|event| event["response_metadata"]["thinking_steps"].get(0))
        .expect("completed step");
    assert_eq!(step["text"], "aaabaaab!");
    assert_eq!(step["thinking"], "aaabaaab!");
}

/// #6675 (review): an OpenAI-compatible stream ends with a non-partial chunk
/// that carries only that chunk's delta. When the text streamed so far is a
/// prefix of it ("a", then a final "ab"), the answer is "aab", not "ab".
#[test]
fn a_terminal_delta_after_partials_appends_even_when_it_repeats_the_prefix() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&event(
            "llm-short",
            1,
            true,
            false,
            vec![Part::Text {
                text: "a".to_owned(),
            }],
        ))
        .expect("partial");
    let completed: Vec<_> = projector
        .project(&event(
            "llm-short",
            2,
            false,
            true,
            vec![Part::Text {
                text: "ab".to_owned(),
            }],
        ))
        .expect("terminal")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    let chunk = completed
        .iter()
        .find(|event| event["type"] == "agent_llm_chunk")
        .expect("terminal chunk");
    assert_eq!(chunk["content"], "ab");
    let step = completed
        .iter()
        .find_map(|event| event["response_metadata"]["thinking_steps"].get(0))
        .expect("completed step");
    assert_eq!(step["text"], "aab");
}

/// #1082: after partial deltas, ADK's Runner fills a terminal that arrived
/// with no content with every streamed part. That event restates the turn and
/// must not stream again — while a terminal delta of its own still appends.
#[test]
fn a_runner_filled_terminal_restating_the_streamed_parts_is_not_a_delta() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let parts = |words: &[&str]| -> Vec<Part> {
        words
            .iter()
            .map(|word| Part::Text {
                text: (*word).to_owned(),
            })
            .collect()
    };
    let mut streamed = String::new();
    for (second, word) in [(1, "said "), (2, "ok "), (3, "ok ")] {
        for projected in projector
            .project(&event("llm-filled", second, true, false, parts(&[word])))
            .expect("partial")
        {
            let value = current(&projected);
            if value["type"] == "agent_llm_chunk" {
                streamed.push_str(value["content"].as_str().unwrap_or_default());
            }
        }
    }
    let completed: Vec<_> = projector
        .project(&event(
            "llm-filled",
            4,
            false,
            true,
            parts(&["said ", "ok ", "ok "]),
        ))
        .expect("terminal")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert!(
        completed
            .iter()
            .all(|event| event["type"] != "agent_llm_chunk"),
        "the restated turn streamed again: {completed:?}"
    );
    let step = completed
        .iter()
        .find_map(|event| event["response_metadata"]["thinking_steps"].get(0))
        .expect("completed step");
    assert_eq!(streamed, "said ok ok ");
    assert_eq!(step["text"], "said ok ok ");
}

/// Terminal events carrying a `FunctionCall` often merge streamed text deltas
/// into one restated `Part::Text` alongside `FunctionCall` parts. That must not
/// double the pre-tool commentary in `agent_llm_chunk` or `thinking_steps`.
#[test]
fn runner_restated_text_beside_function_call_is_not_doubled() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let mut streamed = String::new();
    for (second, delta) in [(1, "Validation passed, "), (2, "saving now.")] {
        for projected in projector
            .project(&event(
                "llm-tool",
                second,
                true,
                false,
                vec![Part::Text {
                    text: delta.to_owned(),
                }],
            ))
            .expect("partial")
        {
            let value = current(&projected);
            if value["type"] == "agent_llm_chunk" {
                streamed.push_str(value["content"].as_str().unwrap_or_default());
            }
        }
    }
    let mut terminal_event = event(
        "llm-tool",
        3,
        false,
        false,
        vec![
            Part::Text {
                text: "Validation passed, saving now.".to_owned(),
            },
            Part::FunctionCall {
                id: Some("call_save".to_owned()),
                name: "save_pipeline".to_owned(),
                args: json!({"mode": "create"}),
                thought_signature: None,
            },
        ],
    );
    terminal_event.llm_response.finish_reason = Some(FinishReason::Stop);
    let completed: Vec<_> = projector
        .project(&terminal_event)
        .expect("terminal")
        .into_iter()
        .map(|ev| current(&ev))
        .collect();
    assert!(
        completed.iter().all(|ev| ev["type"] != "agent_llm_chunk"),
        "restated text beside FunctionCall streamed a second time: {completed:?}"
    );
    let step = completed
        .iter()
        .find_map(|ev| ev["response_metadata"]["thinking_steps"].get(0))
        .expect("completed step");
    assert_eq!(streamed, "Validation passed, saving now.");
    assert_eq!(step["text"], "Validation passed, saving now.");
}

/// A single non-partial event with nothing streamed before it (ADK's
/// non-streaming mode) is the whole turn, and is projected as such.
#[test]
fn a_lone_aggregate_event_is_the_whole_turn() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let completed: Vec<_> = projector
        .project(&event(
            "llm-whole",
            1,
            false,
            true,
            vec![Part::Text {
                text: "the whole answer".to_owned(),
            }],
        ))
        .expect("aggregate")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    let step = completed
        .iter()
        .find_map(|event| event["response_metadata"]["thinking_steps"].get(0))
        .expect("completed step");
    assert_eq!(step["text"], "the whole answer");
}

#[test]
fn delta_streaming_content_is_accumulated_without_assuming_cumulative_chunks() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&event(
            "llm-delta",
            1,
            true,
            false,
            vec![Part::Text {
                text: "hel".to_owned(),
            }],
        ))
        .expect("first delta");
    let second: Vec<_> = projector
        .project(&event(
            "llm-delta",
            2,
            true,
            false,
            vec![Part::Text {
                text: "lo".to_owned(),
            }],
        ))
        .expect("second delta")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(second[0]["content"], "lo");
    projector
        .project(&terminal_event_without_content("llm-delta", 3))
        .expect("turn end");
    let terminal: Vec<_> = projector
        .finish_after_eos(CompletedAgentBrowserOutput::fixture("hello"), timestamp(4))
        .expect("EOS")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(terminal[1]["content"], "hello");
}

#[test]
fn top_level_max_tokens_preserves_output_and_requests_continuation() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let mut completed = event(
        "llm-limited",
        1,
        false,
        true,
        vec![Part::Text {
            text: "partial answer".to_owned(),
        }],
    );
    completed.llm_response.finish_reason = Some(FinishReason::MaxTokens);

    let projected: Vec<_> = projector
        .project(&completed)
        .expect("max-token completion")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(
        projected
            .iter()
            .map(|event| event["type"].as_str())
            .collect::<Vec<_>>(),
        [
            Some("agent_llm_start"),
            Some("agent_llm_chunk"),
            Some("agent_llm_end"),
            Some("partial_message"),
            Some("agent_requires_confirmation"),
        ]
    );
    assert_eq!(projected[4]["content"], "Continue");
    assert_eq!(projected[4]["response_metadata"]["finish_reason"], "length");

    let terminal: Vec<_> = projector
        .finish_after_eos(
            CompletedAgentBrowserOutput::fixture("partial answer"),
            timestamp(2),
        )
        .expect("EOS projection")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(terminal[1]["response_metadata"]["finish_reason"], "length");
    assert_eq!(
        terminal[2]["response_metadata"]["output_limit_reached"],
        true
    );
}

/// An empty answer completes only as a length cut that offered Continue; an
/// empty answer from a turn that stopped normally, or whose limit is not the
/// user's to continue (a pipeline), is still a malformed result.
#[test]
fn empty_answer_completes_only_as_a_user_controlled_length_cut() {
    for (context, reason, accepted) in [
        (
            AgentEventProjectionContext::fixture(json!({})),
            FinishReason::MaxTokens,
            true,
        ),
        (
            AgentEventProjectionContext::fixture(json!({})),
            FinishReason::Stop,
            false,
        ),
        (
            AgentEventProjectionContext::pipeline_fixture(json!({})),
            FinishReason::MaxTokens,
            false,
        ),
    ] {
        let mut projector = AgentEventProjector::new(context).expect("projector");
        projector.start(timestamp(0)).expect("start");
        let mut completed = event(
            "llm-reasoning",
            1,
            false,
            true,
            vec![Part::Thinking {
                thinking: "planning".to_owned(),
                signature: None,
            }],
        );
        completed.llm_response.finish_reason = Some(reason);
        projector.project(&completed).expect("reasoning-only turn");
        let empty = CompletedAgentBrowserOutput::ordinary(String::new(), "thread-1".into())
            .expect("empty content is decided at EOS");
        let result = projector.finish_after_eos(empty, timestamp(2));
        assert_eq!(result.is_ok(), accepted, "{reason:?}");
        if let Ok(batch) = result {
            let terminal: Vec<_> = batch.into_iter().map(|event| current(&event)).collect();
            assert_eq!(terminal[2]["content"], "");
            assert_eq!(
                terminal[2]["response_metadata"]["output_limit_reached"],
                true
            );
        }
    }
}

#[test]
fn output_continuation_trims_one_meaningful_overlap_from_stream_and_terminal() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::output_continuation_fixture(
            json!({}),
            "A durable worker stores progress.",
        ))
        .expect("continuation projector");
    let start: Vec<_> = projector
        .start(timestamp(0))
        .expect("start")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(start[0]["response_metadata"]["should_continue"], true);

    let first: Vec<_> = projector
        .project(&event(
            "llm-continuation",
            1,
            true,
            false,
            vec![Part::Text {
                text: "progress.".to_owned(),
            }],
        ))
        .expect("buffered overlap")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(first.len(), 1);
    assert_eq!(first[0]["type"], "agent_llm_start");

    // The terminal event carries only its own delta, as a streaming
    // provider emits it.
    let completed: Vec<_> = projector
        .project(&event(
            "llm-continuation",
            2,
            false,
            true,
            vec![Part::Text {
                text: " It can recover safely.".to_owned(),
            }],
        ))
        .expect("trimmed continuation")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(completed[0]["type"], "agent_llm_chunk");
    assert_eq!(completed[0]["content"], " It can recover safely.");
    assert_eq!(
        completed[2]["response_metadata"]["thinking_steps"][0]["text"],
        " It can recover safely."
    );

    let terminal: Vec<_> = projector
        .finish_after_eos(
            CompletedAgentBrowserOutput::fixture("progress. It can recover safely."),
            timestamp(3),
        )
        .expect("trimmed terminal")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(terminal[0]["content"], " It can recover safely.");
    assert_eq!(terminal[2]["content"], " It can recover safely.");
}

/// Review of #6675: once the overlap buffer flushes, every later partial must
/// stream only its own delta. `ContinuationOverlap::project` returned the whole
/// projection, which the append-only merge then repeated, so a Continue after
/// max tokens showed the answer duplicated.
#[test]
fn output_continuation_streams_each_partial_once_after_the_overlap_flushes() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::output_continuation_fixture(
            json!({}),
            "A durable worker stores progress.",
        ))
        .expect("continuation projector");
    projector.start(timestamp(0)).expect("start");
    let run = "x".repeat(160);
    let mut streamed = String::new();
    for (second, delta) in [
        (1, format!("progress. {run}")),
        (2, " tail".to_owned()),
        (3, " end".to_owned()),
    ] {
        for projected in projector
            .project(&event(
                "llm-continuation",
                second,
                true,
                false,
                vec![Part::Text { text: delta }],
            ))
            .expect("partial")
        {
            let projected = current(&projected);
            if projected["type"] == "agent_llm_chunk" {
                streamed.push_str(projected["content"].as_str().unwrap_or_default());
            }
        }
    }
    assert_eq!(streamed, format!(" {run} tail end"));

    let completed: Vec<_> = projector
        .project(&event("llm-continuation", 4, false, true, Vec::new()))
        .expect("terminal")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    for event in &completed {
        if event["type"] == "agent_llm_chunk" {
            streamed.push_str(event["content"].as_str().unwrap_or_default());
        }
    }
    assert_eq!(
        streamed,
        format!(" {run} tail end"),
        "the terminal adds nothing"
    );
    let step = completed
        .iter()
        .find_map(|event| event["response_metadata"]["thinking_steps"].get(0))
        .expect("completed step");
    assert_eq!(step["text"], format!(" {run} tail end"));
}

#[test]
fn output_continuation_keeps_non_overlapping_content_unchanged() {
    let mut projector = AgentEventProjector::new(
        AgentEventProjectionContext::output_continuation_fixture(json!({}), "33. item-33"),
    )
    .expect("continuation projector");
    projector.start(timestamp(0)).expect("start");
    let projected: Vec<_> = projector
        .project(&event(
            "llm-next-item",
            1,
            false,
            true,
            vec![Part::Text {
                text: "34. item-34".to_owned(),
            }],
        ))
        .expect("non-overlapping continuation")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(projected[1]["content"], "34. item-34");
}

#[test]
fn output_continuation_restores_a_missing_word_separator() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::output_continuation_fixture(
            json!({}),
            "However, you must implement safeguards to",
        ))
        .expect("continuation projector");
    projector.start(timestamp(0)).expect("start");
    let projected: Vec<_> = projector
        .project(&event(
            "llm-word-seam",
            1,
            false,
            true,
            vec![Part::Text {
                text: "prevent duplicate work.".to_owned(),
            }],
        ))
        .expect("word seam continuation")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(projected[1]["content"], " prevent duplicate work.");

    let terminal: Vec<_> = projector
        .finish_after_eos(
            CompletedAgentBrowserOutput::fixture("prevent duplicate work."),
            timestamp(2),
        )
        .expect("word seam terminal")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(terminal[0]["content"], " prevent duplicate work.");
    assert_eq!(terminal[2]["content"], " prevent duplicate work.");
}

#[test]
fn pipeline_max_tokens_does_not_offer_a_misrouted_root_continuation() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let mut completed = event(
        "pipeline-llm-limited",
        1,
        false,
        true,
        vec![Part::Text {
            text: "partial node output".to_owned(),
        }],
    );
    completed.llm_response.finish_reason = Some(FinishReason::MaxTokens);

    let projected: Vec<_> = projector
        .project(&completed)
        .expect("max-token pipeline completion")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert!(
        projected
            .iter()
            .all(|event| event["type"] != "agent_requires_confirmation")
    );
}

#[test]
fn tool_calls_and_results_follow_the_current_browser_lifecycle() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let tool = event(
        "llm-tool",
        1,
        false,
        true,
        vec![Part::FunctionCall {
            name: "lookup_issue".to_owned(),
            args: json!({"issue_number": 42}),
            id: Some("call-1".to_owned()),
            thought_signature: None,
        }],
    );
    let start = projector
        .project(&tool)
        .expect("tool start")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(
        start.iter().map(|event| &event["type"]).collect::<Vec<_>>(),
        [
            "agent_llm_start",
            "agent_llm_end",
            "partial_message",
            "agent_tool_start",
            "partial_message"
        ]
    );
    assert_eq!(start[3]["response_metadata"]["tool_run_id"], "call-1");
    assert_eq!(
        start[3]["response_metadata"]["tool_inputs"]["issue_number"],
        42
    );

    let mut result = Event::with_id("tool-result", "invocation-1");
    result.timestamp = timestamp(2);
    result.author = "root-agent".to_owned();
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                "lookup_issue",
                json!({"title": "Bounded result"}),
            ),
            id: Some("call-1".to_owned()),
            annotations: None,
        }],
    });
    result.actions.tool_confirmation_decision = Some(ToolConfirmationDecision::Approve);
    let finish = projector
        .project(&result)
        .expect("tool result")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(finish[0]["type"], "agent_tool_end");
    assert_eq!(finish[0]["response_metadata"]["finish_reason"], "stop");
    assert_eq!(
        finish[0]["response_metadata"]["tool_output"],
        "{\"title\":\"Bounded result\"}"
    );
}

// Demo issue 6: the Analytics Tools tab showed MCP and GitHub rows with an
// empty toolkit, because the tool frame named no toolkit. The frame now names
// the toolkit the tool was bound from, in both places Main reads it.
#[test]
fn toolkit_tool_frames_name_their_toolkit() {
    let catalog = ToolkitAttributionCatalog::from_bindings(
        [
            ("my_github", Some(ToolkitId::from_test_number(17)), "github"),
            ("docs_mcp", None, "mcp"),
        ],
        [
            ("my_github", "get_commits", "get_commits"),
            ("docs_mcp", "search", "docs_mcp_search"),
            ("elitea_skills", "load_skill", "load_skill"),
        ],
    );
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector")
        .with_toolkit_attribution(catalog);
    projector.start(timestamp(0)).expect("start");
    let calls = event(
        "llm-tool",
        1,
        false,
        true,
        vec![
            Part::FunctionCall {
                name: "get_commits".to_owned(),
                args: json!({}),
                id: Some("call-1".to_owned()),
                thought_signature: None,
            },
            Part::FunctionCall {
                name: "docs_mcp_search".to_owned(),
                args: json!({}),
                id: Some("call-2".to_owned()),
                thought_signature: None,
            },
            Part::FunctionCall {
                name: "load_skill".to_owned(),
                args: json!({}),
                id: Some("call-3".to_owned()),
                thought_signature: None,
            },
        ],
    );
    let starts = projector
        .project(&calls)
        .expect("tool start")
        .into_iter()
        .map(|event| current(&event))
        .filter(|event| event["type"] == "agent_tool_start")
        .collect::<Vec<_>>();
    assert_eq!(starts.len(), 3);

    let github = &starts[0]["response_metadata"];
    for metadata in [&github["metadata"], &github["tool_meta"]["metadata"]] {
        assert_eq!(metadata["toolkit_name"], "my_github");
        assert_eq!(metadata["toolkit_type"], "github");
        assert_eq!(
            metadata["toolkit_id"],
            ToolkitId::from_test_number(17).to_string()
        );
    }
    let mcp = &starts[1]["response_metadata"]["tool_meta"]["metadata"];
    assert_eq!(mcp["toolkit_name"], "docs_mcp");
    assert_eq!(mcp["toolkit_type"], "mcp");
    assert!(
        mcp.get("toolkit_id").is_none(),
        "an unknown id is omitted, not invented"
    );
    // An internal toolset has no frozen toolkit reference and gets nothing.
    assert_eq!(starts[2]["response_metadata"]["metadata"], json!({}));
}

#[test]
fn confirmation_decision_without_one_correlated_tool_result_fails_closed() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let mut malformed = event(
        "decision-without-result",
        1,
        false,
        true,
        vec![Part::Text {
            text: "not a tool result".to_owned(),
        }],
    );
    malformed.actions.tool_confirmation_decision = Some(ToolConfirmationDecision::Approve);

    let error = projection_error(projector.project(&malformed));
    assert_eq!(
        error.code(),
        AgentEventProjectionErrorCode::UnsupportedCapability
    );
}

#[test]
fn repeated_application_calls_project_distinct_stable_ui_invocations() {
    let mut applications = ApplicationToolPresentationCatalog::default();
    applications
        .insert(
            "elitea_agent_d1cb96ca83e55dc7b5dafb61".to_owned(),
            "Full Name Resolver".to_owned(),
            "agent".to_owned(),
        )
        .expect("application presentation");
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        applications,
    )
    .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let starts = projector
        .project(&event(
            "llm-parallel-applications",
            1,
            false,
            true,
            vec![
                Part::FunctionCall {
                    name: "elitea_agent_d1cb96ca83e55dc7b5dafb61".to_owned(),
                    args: json!({"task": "Resolve Olivia Lovelace"}),
                    id: Some("application-call-1".to_owned()),
                    thought_signature: None,
                },
                Part::FunctionCall {
                    name: "elitea_agent_d1cb96ca83e55dc7b5dafb61".to_owned(),
                    args: json!({"task": "Resolve Sasha Grey"}),
                    id: Some("application-call-2".to_owned()),
                    thought_signature: None,
                },
            ],
        ))
        .expect("application tool starts")
        .into_iter()
        .map(|event| current(&event))
        .filter(|event| event["type"] == "agent_tool_start")
        .collect::<Vec<_>>();

    assert_eq!(starts.len(), 2);
    for (index, start) in starts.iter().enumerate() {
        let metadata = &start["response_metadata"];
        let expected_id = format!("application-call-{}", index + 1);
        assert_eq!(
            metadata["tool_name"],
            "elitea_agent_d1cb96ca83e55dc7b5dafb61"
        );
        assert_eq!(metadata["tool_run_id"], expected_id);
        assert_eq!(metadata["parent_agent_call_id"], expected_id);
        assert_eq!(metadata["parent_agent_path"], json!([]));
        assert_eq!(metadata["sibling_ordinal"], index + 1);
        assert_eq!(metadata["metadata"]["original_name"], "Full Name Resolver");
        assert_eq!(metadata["metadata"]["toolkit_type"], "application");
        assert_eq!(metadata["metadata"]["agent_type"], "agent");
        assert_eq!(
            metadata["tool_meta"]["metadata"]["parent_agent_call_id"],
            expected_id
        );
    }
}

#[test]
fn descendant_events_extend_the_exact_invocation_hierarchy() {
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        nested_application_catalog(),
    )
    .expect("projector");
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&event(
            "root-delegation",
            1,
            false,
            true,
            vec![Part::FunctionCall {
                name: "elitea_agent_d1cb96ca83e55dc7b5dafb61".to_owned(),
                args: json!({"task": "Resolve Olivia Lovelace"}),
                id: Some("root-call-1".to_owned()),
                thought_signature: None,
            }],
        ))
        .expect("root delegation");

    let nested_call = descendant_model_event(
        "nested-delegation",
        "child-invocation-1",
        "elitea_agent_d1cb96ca83e55dc7b5dafb61",
        2,
        vec![Part::FunctionCall {
            name: "elitea_agent_b2c8fe5fdfaa53682bc8de3e".to_owned(),
            args: json!({"task": "Resolve Olivia"}),
            id: Some("child-call-1".to_owned()),
            thought_signature: None,
        }],
        "invocation-1",
        "root-call-1",
    );
    let nested = projector
        .project(&nested_call)
        .expect("nested delegation")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    let nested_wrapper = nested
        .iter()
        .find(|event| event["type"] == "agent_tool_start")
        .expect("nested wrapper event");
    assert_eq!(
        nested_wrapper["response_metadata"]["parent_agent_path"],
        json!([{
            "name": "Full Name Resolver",
            "call_id": "root-call-1",
            "sibling_ordinal": 1,
        }])
    );
    assert_eq!(
        nested_wrapper["response_metadata"]["parent_agent_call_id"],
        "child-call-1"
    );

    let leaf = descendant_model_event(
        "leaf-answer",
        "child-invocation-2",
        "elitea_agent_b2c8fe5fdfaa53682bc8de3e",
        3,
        vec![Part::Text {
            text: "Olivia".to_owned(),
        }],
        "child-invocation-1",
        "child-call-1",
    );
    let leaf = projector
        .project(&leaf)
        .expect("leaf response")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    let leaf_start = leaf
        .iter()
        .find(|event| event["type"] == "agent_llm_start")
        .expect("leaf model start");
    assert_eq!(
        leaf_start["response_metadata"]["parent_agent_path"],
        json!([
            {
                "name": "Full Name Resolver",
                "call_id": "root-call-1",
                "sibling_ordinal": 1,
            },
            {
                "name": "Name Resolver",
                "call_id": "child-call-1",
                "sibling_ordinal": 1,
            }
        ])
    );
    assert_eq!(
        leaf_start["response_metadata"]["parent_agent_call_id"],
        "child-call-1"
    );
}

#[test]
fn provider_failures_remain_data_free() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");

    let mut provider = event(
        "llm-provider",
        1,
        false,
        true,
        vec![Part::Text {
            text: "ignored".to_owned(),
        }],
    );
    provider.llm_response.error_code = Some("provider-secret-code".to_owned());
    provider.llm_response.error_message = Some("credential-shaped detail".to_owned());
    let error = projection_error(projector.project(&provider));
    assert_eq!(error.code(), AgentEventProjectionErrorCode::ProviderFailure);
    assert_eq!(error.code().as_str(), "agent_event.provider_failure");
    assert!(!error.to_string().contains("credential-shaped"));
    assert!(!format!("{error:?}").contains("provider-secret"));
}

#[test]
fn state_only_events_are_consumed_but_cannot_become_a_completion() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let mut state = Event::with_id("state-only", "invocation-1");
    state.timestamp = timestamp(1);
    state.author = "root-agent".to_owned();
    state
        .actions
        .state_delta
        .insert("output".to_owned(), json!("not a terminal response"));
    assert!(projector.project(&state).expect("state event").is_empty());
    let error = projection_error(projector.finish_after_eos(
        CompletedAgentBrowserOutput::fixture("not state"),
        timestamp(2),
    ));
    assert_eq!(error.code(), AgentEventProjectionErrorCode::InvalidState);

    state.invocation_id = "invocation-2".to_owned();
    let error = projection_error(projector.project(&state));
    assert_eq!(error.code(), AgentEventProjectionErrorCode::InvalidState);
}

#[test]
fn multiple_root_model_turns_are_drained_and_terminal_output_is_selected_explicitly() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&event(
            "turn-1",
            1,
            false,
            true,
            vec![Part::Text {
                text: "intermediate".to_owned(),
            }],
        ))
        .expect("first completed turn");
    let second: Vec<_> = projector
        .project(&event(
            "turn-2",
            2,
            false,
            true,
            vec![Part::Text {
                text: "final".to_owned(),
            }],
        ))
        .expect("second completed turn")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(
        second
            .iter()
            .map(|event| event["type"].as_str())
            .collect::<Vec<_>>(),
        [
            Some("agent_llm_start"),
            Some("agent_llm_chunk"),
            Some("agent_llm_end"),
            Some("partial_message")
        ]
    );
    let terminal: Vec<_> = projector
        .finish_after_eos(
            CompletedAgentBrowserOutput::fixture("declared application output"),
            timestamp(3),
        )
        .expect("EOS")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(terminal[1]["content"], "declared application output");
}

#[test]
fn artifact_delta_is_not_silently_accepted_as_browser_or_completion_state() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let mut artifact = Event::with_id("artifact", "invocation-1");
    artifact.timestamp = timestamp(1);
    artifact.author = "root-agent".to_owned();
    artifact
        .actions
        .artifact_delta
        .insert("report".to_owned(), 1);
    let error = projection_error(projector.project(&artifact));
    assert_eq!(
        error.code(),
        AgentEventProjectionErrorCode::UnsupportedCapability
    );
}

#[test]
fn graph_dynamic_hitl_projects_one_checkpoint_bound_public_interrupt() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let event = pipeline_hitl_event(json!({
        "schema_revision": "elitea.graph.hitl-interrupt.v1",
        "type": "hitl",
        "interaction_type": "pipeline_hitl_node",
        "history_contract_version": 1,
        "guardrail_type": "pipeline_hitl",
        "node_name": "review",
        "message": "Review the generated answer.",
        "available_actions": ["approve", "reject", "edit"],
        "routes": {
            "approve": "publish",
            "reject": "END",
            "edit": "revise"
        },
        "edit_state_key": "answer",
        "definition_digest": format!("sha256:{}", "1".repeat(64)),
    }));
    let projected = projector
        .project(&event)
        .expect("pipeline HITL projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected.len(), 1);
    assert_eq!(projected[0]["type"], "agent_hitl_interrupt");
    assert_eq!(projected[0]["content"], "Review the generated answer.");
    let metadata = &projected[0]["response_metadata"];
    assert_eq!(metadata["thread_id"], "thread-1");
    assert_eq!(
        metadata["hitl_interrupts"].as_array().map(Vec::len),
        Some(1)
    );
    let pending = &metadata["hitl_interrupt"];
    assert_eq!(pending, &metadata["hitl_interrupts"][0]);
    assert_eq!(pending["guardrail_type"], "pipeline_hitl");
    assert_eq!(pending["interaction_type"], "pipeline_hitl_node");
    assert_eq!(pending["history_contract_version"], 1);
    assert_eq!(metadata["interaction_type"], "pipeline_hitl_node");
    assert_eq!(metadata["history_contract_version"], 1);
    assert_eq!(pending["node_name"], "review");
    assert_eq!(pending["routes"]["reject"], "END");
    assert_eq!(pending["edit_state_key"], "answer");
    assert!(
        pending["interrupt_id"]
            .as_str()
            .is_some_and(|value| value.starts_with("hitl_g1:"))
    );
    assert!(
        pending["call_digest"]
            .as_str()
            .is_some_and(|value| value.starts_with("sha256:"))
    );
    assert!(metadata.get("checkpoint_id").is_none());
    assert!(metadata.get("definition_digest").is_none());
    assert!(projector.is_paused());
}

#[test]
fn nested_graph_hitl_projects_without_leaking_child_checkpoint_identity() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let projected = projector
        .project(&nested_pipeline_hitl_event(
            "child-checkpoint-12",
            "thread-1/delegate",
        ))
        .expect("nested pipeline HITL projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected.len(), 1);
    assert_eq!(projected[0]["content"], "Review the generated answer.");
    let metadata = &projected[0]["response_metadata"];
    assert_eq!(metadata["thread_id"], "thread-1");
    assert_eq!(metadata["hitl_interrupt"]["node_name"], "review");
    assert!(
        metadata["hitl_interrupt"]["interrupt_id"]
            .as_str()
            .is_some_and(|value| value.starts_with("hitl_g1:"))
    );
    assert!(metadata.get("checkpoint_id").is_none());
    assert!(metadata.get("child_thread").is_none());
    assert!(metadata["hitl_interrupt"].get("checkpoint_id").is_none());
    assert!(metadata["hitl_interrupt"].get("child_thread").is_none());
}

#[test]
fn nested_graph_hitl_rejects_an_unbound_child_thread() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let error = projection_error(projector.project(&nested_pipeline_hitl_event(
        "child-checkpoint-12",
        "different-thread/delegate",
    )));
    assert_eq!(error.code(), AgentEventProjectionErrorCode::InvalidState);
}

#[test]
fn deeply_nested_graph_hitl_projects_without_leaking_checkpoint_chain() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let projected = projector
        .project(&deeply_nested_pipeline_hitl_event(
            "child-checkpoint-12",
            "grandchild-checkpoint-4",
            "thread-1/delegate/specialist",
        ))
        .expect("deep nested pipeline HITL projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected.len(), 1);
    let pending = &projected[0]["response_metadata"]["hitl_interrupt"];
    assert_eq!(pending["node_name"], "review");
    assert!(pending.get("checkpoint_id").is_none());
    assert!(pending.get("child_thread").is_none());
    assert!(pending.get("nested_checkpoints").is_none());
}

#[test]
fn deeply_nested_graph_hitl_rejects_a_broken_descendant_thread_chain() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let error = projection_error(projector.project(&deeply_nested_pipeline_hitl_event(
        "child-checkpoint-12",
        "grandchild-checkpoint-4",
        "thread-1/other/specialist",
    )));
    assert_eq!(error.code(), AgentEventProjectionErrorCode::InvalidState);
}

#[test]
fn graph_tool_confirmation_projects_masked_call_bound_sensitive_interrupt() {
    let message = "Example Corp requires approval before reading customer records.";
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let projected = projector
        .project(&pipeline_tool_hitl_event(json!({
            "schema_revision": "elitea.graph.tool-confirmation.v1",
            "type": "hitl",
            "guardrail_type": "sensitive_tool",
            "node_name": "lookup",
            "message": message,
            "available_actions": ["approve", "reject", "block_with_comment"],
            "routes": {},
            "definition_digest": format!("sha256:{}", "1".repeat(64)),
            "tool_call_id": "pipeline:lookup:7",
            "tool_name": "search_records",
            "toolkit_name": "Customer Support",
            "toolkit_type": "customer_support",
            "action_label": "Customer Support.search_records",
            "tool_args": {"query": "ticket 42", "token": "***"},
            "argument_digest": format!("sha256:{}", "2".repeat(64)),
            "policy_message": message,
        })))
        .expect("Toolkit confirmation projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected.len(), 1);
    let pending = &projected[0]["response_metadata"]["hitl_interrupt"];
    assert_eq!(pending["guardrail_type"], "sensitive_tool");
    assert_eq!(pending["tool_call_id"], "pipeline:lookup:7");
    assert_eq!(pending["tool_args"]["token"], "***");
    assert_eq!(
        pending["available_actions"],
        json!(["approve", "reject", "block_with_comment"])
    );
    assert!(
        pending["interrupt_id"]
            .as_str()
            .is_some_and(|value| value.starts_with("hitl_gt1:"))
    );
    assert!(projector.is_paused());
}

/// The question of the discovery floor (ADR-0080) for a direct tool node: the
/// card carries the rule that asked and where the call goes.
#[test]
fn a_floor_question_of_a_tool_node_projects_its_rule_and_its_target() {
    let message = "Example Corp requires approval before reading customer records.";
    let rule = json!({"source": "discovery_floor", "category": "write"});
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let projected = projector
        .project(&pipeline_tool_hitl_event(json!({
            "schema_revision": "elitea.graph.tool-confirmation.v1",
            "type": "hitl",
            "guardrail_type": "sensitive_tool",
            "node_name": "lookup",
            "message": message,
            "available_actions": ["approve", "reject", "block_with_comment"],
            "routes": {},
            "definition_digest": format!("sha256:{}", "1".repeat(64)),
            "tool_call_id": "pipeline:lookup:7",
            "tool_name": "create_issue",
            "toolkit_name": "Example Tracker",
            "toolkit_type": "github",
            "action_label": "Example Tracker.create_issue",
            "tool_args": {"title": "ticket 42"},
            "argument_digest": format!("sha256:{}", "2".repeat(64)),
            "policy_message": message,
            "approval_rule": rule,
            "resolved_target": "github: example/widgets",
        })))
        .expect("floor question projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    let pending = &projected[0]["response_metadata"]["hitl_interrupt"];
    assert_eq!(pending["approval_rule"], rule);
    assert_eq!(pending["resolved_target"], "github: example/widgets");
}

#[test]
fn graph_mcp_authorization_projects_current_durable_card_without_tool_arguments() {
    let message = "Authorization is required to use the Customer Support MCP toolkit. Choose Authorize to sign in, or Skip to stop this pipeline safely.";
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let projected = projector
        .project(&pipeline_mcp_auth_event(json!({
            "schema_revision": "elitea.graph.mcp-authorization.v1",
            "type": "hitl",
            "guardrail_type": "mcp_auth",
            "node_name": "lookup",
            "message": message,
            "available_actions": ["authorize", "skip"],
            "routes": {},
            "definition_digest": format!("sha256:{}", "1".repeat(64)),
            "tool_call_id": "pipeline:lookup:4",
            "tool_name": "search_records",
            "toolkit_name": "Customer Support",
            "toolkit_type": "mcp",
            "tool_args": {},
            "argument_digest": format!("sha256:{}", "2".repeat(64)),
            "server_url": "https://mcp.example.invalid/v1/mcp",
            "resource_metadata_url": "https://mcp.example.invalid/.well-known/oauth-protected-resource",
            "www_authenticate": "Bearer resource_metadata=\"https://mcp.example.invalid/.well-known/oauth-protected-resource\"",
            "resource_metadata": {
                "authorization_servers": ["https://login.example.invalid"],
                "oauth_authorization_server": {
                    "issuer": "https://login.example.invalid",
                    "authorization_endpoint": "https://login.example.invalid/authorize",
                    "token_endpoint": "https://login.example.invalid/token",
                    "registration_endpoint": "https://login.example.invalid/register",
                    "grant_types_supported": ["authorization_code", "refresh_token"],
                    "code_challenge_methods_supported": ["S256"]
                },
                "scopes_supported": ["mcp:read"]
            },
        })))
        .expect("MCP authorization projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected.len(), 1);
    assert_eq!(projected[0]["type"], "mcp_authorization_required");
    assert_eq!(projected[0]["content"], message);
    let metadata = &projected[0]["response_metadata"];
    assert_eq!(metadata["guardrail_type"], "mcp_auth");
    assert_eq!(metadata["tool_call_id"], "pipeline:lookup:4");
    assert_eq!(metadata["tool_args"], json!({}));
    assert_eq!(metadata["resume_strategy"], "root");
    assert_eq!(
        metadata["authorization_servers"],
        json!(["https://login.example.invalid"])
    );
    assert_eq!(
        metadata["resource_metadata"]["oauth_authorization_server"]["registration_endpoint"],
        "https://login.example.invalid/register"
    );
    assert!(
        metadata["interrupt_id"]
            .as_str()
            .is_some_and(|value| value.starts_with("mcp_auth_g1:"))
    );
    assert!(metadata.get("checkpoint_id").is_none());
    assert!(metadata.get("definition_digest").is_none());
    assert!(projector.is_paused());
}

#[test]
fn graph_delegated_toolkit_authorization_projects_current_card() {
    let sharepoint_message = "Authorization is required to use the Team Documents toolkit. Choose Authorize to sign in, or Skip to stop this pipeline safely.";
    let mut sharepoint =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("SharePoint projector");
    sharepoint.start(timestamp(0)).expect("start");
    let projected = sharepoint
        .project(&pipeline_mcp_auth_event(json!({
            "schema_revision": "elitea.graph.mcp-authorization.v1",
            "type": "hitl",
            "guardrail_type": "mcp_auth",
            "node_name": "documents",
            "message": sharepoint_message,
            "available_actions": ["authorize", "skip"],
            "routes": {},
            "definition_digest": format!("sha256:{}", "3".repeat(64)),
            "tool_call_id": "pipeline:documents:2",
            "tool_name": "read_document",
            "toolkit_name": "Team Documents",
            "toolkit_type": "sharepoint",
            "tool_args": {},
            "argument_digest": format!("sha256:{}", "4".repeat(64)),
            "server_url": "https://tenant.sharepoint.example.invalid/sites/support",
            "resource_metadata_url": "https://login.microsoftonline.example.invalid/tenant/v2.0/.well-known/openid-configuration",
            "www_authenticate": "Bearer resource_metadata=\"https://login.microsoftonline.example.invalid/tenant/v2.0/.well-known/openid-configuration\"",
        })))
        .expect("delegated Toolkit authorization projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected[0]["type"], "mcp_authorization_required");
    assert_eq!(
        projected[0]["response_metadata"]["toolkit_type"],
        "sharepoint"
    );
    assert_eq!(projected[0]["response_metadata"]["tool_args"], json!({}));
    assert!(sharepoint.is_paused());
}

#[test]
fn graph_mcp_authorization_projects_application_details_for_pipeline_runs() {
    let auth_event = || {
        pipeline_mcp_auth_event(json!({
            "schema_revision": "elitea.graph.mcp-authorization.v1",
            "type": "hitl",
            "guardrail_type": "mcp_auth",
            "node_name": "lookup",
            "message": "Authorize Customer Support.",
            "available_actions": ["authorize", "skip"],
            "routes": {},
            "definition_digest": format!("sha256:{}", "1".repeat(64)),
            "tool_call_id": "pipeline:lookup:4",
            "tool_name": "search_records",
            "toolkit_name": "Customer Support",
            "toolkit_type": "mcp",
            "tool_args": {},
            "argument_digest": format!("sha256:{}", "2".repeat(64)),
            "server_url": "https://mcp.example.invalid/v1/mcp",
            "resource_metadata_url": "https://mcp.example.invalid/.well-known/oauth-protected-resource",
            "www_authenticate": "Bearer resource_metadata=\"https://mcp.example.invalid/.well-known/oauth-protected-resource\"",
        }))
    };

    let pipeline_details = json!({
        "id": 19,
        "name": "Pipeline App",
        "version_details": {
            "agent_type": "pipeline",
            "tools": [{"name": "unrelated_open_mcp"}]
        }
    });
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(
        pipeline_details,
    ))
    .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let projected = projector
        .project(&auth_event())
        .expect("MCP authorization projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected.len(), 1);
    assert_eq!(projected[0]["type"], "mcp_authorization_required");
    assert_eq!(
        projected[0]["response_metadata"]["application_details"],
        json!({"agent_type": "pipeline"})
    );
    assert!(
        !projected[0].to_string().contains("unrelated_open_mcp"),
        "pause event must not leak unrelated tools: {}",
        projected[0]
    );

    let agent_details = json!({
        "id": 20,
        "name": "Agent App",
        "version_details": {
            "agent_type": "agent",
            "tools": [{"name": "unrelated_open_mcp"}]
        }
    });
    let mut agent_projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(agent_details))
            .expect("agent projector");
    agent_projector.start(timestamp(0)).expect("start");
    let agent_projected = agent_projector
        .project(&auth_event())
        .expect("non-pipeline MCP authorization projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(agent_projected.len(), 1);
    assert!(
        agent_projected[0]["response_metadata"]
            .get("application_details")
            .is_none(),
        "non-pipeline pause must omit application_details: {}",
        agent_projected[0]
    );
    assert!(
        !agent_projected[0]
            .to_string()
            .contains("unrelated_open_mcp"),
        "non-pipeline pause must not leak unrelated tools: {}",
        agent_projected[0]
    );
}

#[test]
fn graph_terminal_state_result_projects_as_one_closed_model_turn() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("projector");
    projector.start(timestamp(0)).expect("start");

    let mut result = pipeline_result_event("Hello, world");
    result.id = "pipeline-result".to_owned();
    result.invocation_id = "invocation-1".to_owned();
    result.author = "root-agent".to_owned();
    result.timestamp = timestamp(1);
    let projected = projector
        .project(&result)
        .expect("terminal pipeline result")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();

    assert_eq!(
        projected
            .iter()
            .map(|event| event["type"].as_str())
            .collect::<Vec<_>>(),
        [
            Some("agent_llm_start"),
            Some("agent_llm_chunk"),
            Some("agent_llm_end"),
            Some("partial_message")
        ]
    );
    assert_eq!(projected[1]["content"], "Hello, world");
    assert_eq!(
        projected[3]["response_metadata"]["thinking_steps"][0]["text"],
        "Hello, world"
    );

    let completed = projector
        .finish_after_eos(
            CompletedAgentBrowserOutput::fixture("Pipeline completed."),
            timestamp(2),
        )
        .expect("post-EOS pipeline result")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(completed.len(), 3);
    assert!(
        completed
            .iter()
            .all(|event| event["content"] == "Hello, world")
    );
}

#[test]
fn malformed_graph_hitl_never_becomes_an_approval_card() {
    let valid = json!({
        "schema_revision": "elitea.graph.hitl-interrupt.v1",
        "type": "hitl",
        "interaction_type": "pipeline_hitl_node",
        "history_contract_version": 1,
        "guardrail_type": "pipeline_hitl",
        "node_name": "review",
        "message": "Review the generated answer.",
        "available_actions": ["approve"],
        "routes": {"approve": "publish"},
        "edit_state_key": null,
        "definition_digest": format!("sha256:{}", "2".repeat(64)),
    });
    for invalid in [
        {
            let mut data = valid.clone();
            data["available_actions"] = json!(["continue"]);
            data
        },
        {
            let mut data = valid.clone();
            data["routes"]["approve"] = json!("../escape");
            data
        },
        {
            let mut data = valid.clone();
            data["message"] = json!("different message");
            data
        },
        {
            let mut data = valid.clone();
            data["definition_digest"] = json!("sha256:stale");
            data
        },
    ] {
        let mut projector =
            AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
                .expect("projector");
        projector.start(timestamp(0)).expect("start");
        let error = projection_error(projector.project(&pipeline_hitl_event(invalid)));
        assert_eq!(error.code(), AgentEventProjectionErrorCode::InvalidState);
    }
}

#[test]
fn large_tool_results_use_bounded_complete_utf8_chunks() {
    check_large_tool_result(false);
}

#[test]
fn large_tool_errors_keep_complete_output_and_error_status() {
    check_large_tool_result(true);
}

#[allow(clippy::too_many_lines)] // Verify both wire shapes and their complete UTF-8 result.
fn check_large_tool_result(is_error: bool) {
    let payload = if is_error {
        json!({"error": "界\\\"".repeat(30000)})
    } else {
        json!({"title": "界\\\"".repeat(30000)})
    };
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let tool = event(
        "llm-tool",
        1,
        false,
        true,
        vec![Part::FunctionCall {
            name: "lookup_issue".to_owned(),
            args: json!({"issue_number": 42}),
            id: Some("call-1".to_owned()),
            thought_signature: None,
        }],
    );
    let start = projector
        .project(&tool)
        .expect("tool start")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(
        start.iter().map(|event| &event["type"]).collect::<Vec<_>>(),
        [
            "agent_llm_start",
            "agent_llm_end",
            "partial_message",
            "agent_tool_start",
            "partial_message"
        ]
    );
    assert_eq!(start[3]["response_metadata"]["tool_run_id"], "call-1");
    assert_eq!(
        start[3]["response_metadata"]["tool_inputs"]["issue_number"],
        42
    );

    let mut result = Event::with_id("tool-result", "invocation-1");
    result.timestamp = timestamp(2);
    result.author = "root-agent".to_owned();
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new("lookup_issue", payload.clone()),
            id: Some("call-1".to_owned()),
            annotations: None,
        }],
    });
    result.actions.tool_confirmation_decision = Some(ToolConfirmationDecision::Approve);
    let finish = projector
        .project(&result)
        .expect("tool result")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    if !is_error {
        let chunks: Vec<_> = finish
            .iter()
            .filter(|event| event["type"] == "agent_tool_output_chunk")
            .collect();
        assert!(chunks.len() > 1);
        let mut output = String::new();
        for (index, chunk) in chunks.iter().enumerate() {
            assert_eq!(
                chunk["response_metadata"]["tool_output_chunk"]["index"],
                index
            );
            assert!(
                serde_json::to_vec(chunk).expect("json").len()
                    <= crate::protocol::node_event::MAX_CURRENT_NODE_EVENT_JSON_BYTES
            );
            output.push_str(chunk["content"].as_str().expect("chunk"));
        }
        assert_eq!(
            serde_json::from_str::<Value>(&output).expect("complete JSON"),
            payload
        );
        let terminal = finish
            .iter()
            .find(|event| event["type"] == "agent_tool_end")
            .expect("terminal");
        assert_eq!(terminal["response_metadata"]["finish_reason"], "stop");
        return;
    }
    let mut output = String::new();
    for pair in finish.as_chunks::<2>().0 {
        assert_eq!(pair[0]["type"], "partial_message");
        let metadata = &pair[1]["response_metadata"];
        let final_error = is_error && metadata["tool_output_chunk_v1"]["final"] == true;
        assert_eq!(
            pair[1]["type"],
            if final_error {
                "agent_tool_error"
            } else {
                "agent_tool_end"
            }
        );
        if final_error {
            assert_eq!(metadata["error"], "Tool execution failed. See tool output.");
        }
        assert_eq!(
            metadata["tool_output_chunk_v1"]["offset_bytes"],
            output.len()
        );
        let text = metadata["tool_output"].as_str().expect("fragment");
        assert!(text.len() <= 8192);
        output.push_str(text);
        assert!(
            serde_json::to_vec(&pair[0]).expect("json").len()
                <= crate::protocol::node_event::MAX_CURRENT_NODE_EVENT_JSON_BYTES
        );
    }
    assert_eq!(
        serde_json::from_str::<Value>(&output).expect("complete JSON"),
        payload
    );
    let last = finish.last().expect("last");
    assert_eq!(
        last["response_metadata"]["tool_output_chunk_v1"]["final"],
        true
    );
    assert_eq!(
        last["response_metadata"]["finish_reason"],
        if is_error { "error" } else { "stop" }
    );
}

#[test]
fn checkpoint_only_pipeline_completion_keeps_result_without_new_model_step() {
    for reused in [false, true] {
        let mut projector =
            AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
                .expect("projector");
        projector.start(timestamp(0)).expect("start");
        let mut result = pipeline_result_event("Reviewed answer");
        result.invocation_id = "invocation-1".to_owned();
        result.author = "root-agent".to_owned();
        if reused {
            result.provider_metadata.insert(
                super::graph::PIPELINE_REUSED_RESULT_METADATA_KEY.to_owned(),
                "v1".to_owned(),
            );
        }
        let events = projector
            .project(&result)
            .expect("completion")
            .into_iter()
            .map(|event| current(&event))
            .collect::<Vec<_>>();
        assert_eq!(events.is_empty(), reused);
        let finished = projector
            .finish_after_eos(
                CompletedAgentBrowserOutput::fixture("Pipeline completed."),
                timestamp(2),
            )
            .expect("terminal response")
            .into_iter()
            .map(|event| current(&event))
            .collect::<Vec<_>>();
        assert!(
            finished
                .iter()
                .all(|event| event["content"] == "Reviewed answer")
        );
        assert_eq!(finished.len(), 3);
    }
}

#[test]
fn recovered_output_continuation_replaces_attempt_with_exact_bounded_prefix() {
    for prefix in [
        "Saved answer.".to_owned(),
        "🦀\n\"".repeat(100_000),
        "x".repeat(4 * 1024 * 1024),
    ] {
        let mut projector = AgentEventProjector::new(
            AgentEventProjectionContext::output_continuation_fixture(json!({}), &prefix),
        )
        .expect("continuation context");
        projector.mark_checkpoint_recovery();
        let events: Vec<_> = projector
            .start(timestamp(0))
            .expect("recovery start")
            .into_iter()
            .map(|event| current(&event))
            .collect();
        assert_eq!(events[0]["type"], "agent_start");
        assert_eq!(events[0]["response_metadata"]["should_continue"], false);
        let restored: String = events[1..]
            .iter()
            .map(|event| {
                assert_eq!(event["type"], "agent_llm_chunk");
                event["content"].as_str().expect("prefix chunk")
            })
            .collect();
        assert_eq!(restored, prefix);
        assert!(
            projector.start(timestamp(0)).is_err(),
            "start cannot replay twice"
        );
    }
}

#[test]
fn failed_child_retains_partial_output_only_as_incomplete_trace_evidence() {
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        nested_application_catalog(),
    )
    .unwrap();
    projector.start(timestamp(0)).unwrap();
    projector
        .project(&event(
            "delegation",
            1,
            false,
            true,
            vec![Part::FunctionCall {
                name: "elitea_agent_d1cb96ca83e55dc7b5dafb61".into(),
                args: json!({"task":"Child task"}),
                id: Some("child-call-1".into()),
                thought_signature: None,
            }],
        ))
        .unwrap();
    let mut child = descendant_model_event(
        "child-output",
        "child-invocation",
        "elitea_agent_d1cb96ca83e55dc7b5dafb61",
        2,
        vec![Part::Text {
            text: "Accepted partial answer".into(),
        }],
        "invocation-1",
        "child-call-1",
    );
    child.llm_response.partial = true;
    child.llm_response.turn_complete = false;
    child.llm_response.finish_reason = None;
    projector.project(&child).unwrap();
    let projected: Vec<_> = projector
        .preserve_incomplete_output(timestamp(3))
        .unwrap()
        .into_iter()
        .map(|e| current(&e))
        .collect();
    assert_eq!(projected.len(), 2);
    assert_eq!(projected[0]["type"], "agent_llm_end");
    assert_eq!(projected[1]["type"], "partial_message");
    for frame in &projected {
        let step = &frame["response_metadata"]["thinking_steps"][0];
        assert_eq!(step["text"], "Accepted partial answer");
        assert_eq!(
            step["message"]["response_metadata"]["tool_name"],
            "Incomplete response"
        );
        assert_eq!(step["parent_agent_path"][0]["call_id"], "child-call-1");
        assert!(frame["content"].is_null());
    }
    assert!(
        projector
            .preserve_incomplete_output(timestamp(4))
            .unwrap()
            .is_empty()
    );
    assert!(
        projector
            .finish_after_eos(
                CompletedAgentBrowserOutput::fixture("not a completed answer"),
                timestamp(4)
            )
            .is_err()
    );
}

#[test]
fn failed_model_partial_output_uses_existing_chunked_trace_persistence() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
    projector.start(timestamp(0)).unwrap();
    let text = "é".repeat(10_000);
    projector
        .project(&event(
            "partial",
            1,
            true,
            false,
            vec![Part::Text { text: text.clone() }],
        ))
        .unwrap();
    let frames: Vec<_> = projector
        .preserve_incomplete_output(timestamp(2))
        .unwrap()
        .into_iter()
        .map(|e| current(&e))
        .collect();
    let fragments: Vec<_> = frames
        .iter()
        .filter(|f| f["type"] == "partial_message")
        .map(|f| &f["response_metadata"]["thinking_steps"][0])
        .collect();
    let restored: String = fragments
        .iter()
        .map(|s| s["text"].as_str().unwrap())
        .collect();
    assert_eq!(restored, text);
    assert_eq!(fragments.len(), 3);
    assert!(
        fragments.last().unwrap()["text_chunk_v1"]["final"]
            .as_bool()
            .unwrap()
    );
    assert!(
        frames
            .iter()
            .all(|f| f["type"] != "agent_response" && f["type"] != "pipeline_finish")
    );
}

/// CHUNKED TOOL OUTPUT (#956), the emit half.
///
/// An 80,000-character tool result — well inside the SDK artifact toolkit's own
/// 200,000-character agent-path cap — used to fail projection outright
/// (`MAX_TOOL_EVENT_VALUE_BYTES`), which reached the user as a failed tool call
/// for a file that had been read perfectly well. It must now ride as an ordered
/// sequence of frame-sized chunk events that reassemble BYTE FOR BYTE, with the
/// completed call naming the count and the digest instead of carrying text it
/// could not carry.
#[test]
fn an_oversized_tool_result_is_chunked_rather_than_refused() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let tool = event(
        "llm-tool",
        1,
        false,
        true,
        vec![Part::FunctionCall {
            name: "read_file".to_owned(),
            args: json!({"filename": "big.txt"}),
            id: Some("call-1".to_owned()),
            thought_signature: None,
        }],
    );
    projector.project(&tool).expect("tool start");

    let payload =
        "AUTOTESTMED the quick brown fox jumps over the lazy dog 0123456789\n".repeat(1_213);
    assert!(payload.len() > 80_000, "this case needs an 80k result");
    let response = json!(payload.clone());
    let mut result = Event::with_id("tool-result", "invocation-1");
    result.timestamp = timestamp(2);
    result.author = "root-agent".to_owned();
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new("read_file", response.clone()),
            id: Some("call-1".to_owned()),
            annotations: None,
        }],
    });
    let projected = projector
        .project(&result)
        .expect("an oversized tool result must project, not fail")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();

    let chunks = projected
        .iter()
        .filter(|event| event["type"] == "agent_tool_output_chunk")
        .collect::<Vec<_>>();
    assert!(chunks.len() > 1, "an 80k result must span frames");
    // Every chunk is one ordinary output frame. This is the property the whole
    // mechanism exists for, so it is asserted on the ENCODED event.
    for chunk in &chunks {
        let encoded = serde_json::to_vec(chunk).expect("encoded chunk event");
        assert!(
            encoded.len() <= MAX_CURRENT_NODE_EVENT_JSON_BYTES,
            "a chunk event of {} bytes exceeds the output frame",
            encoded.len()
        );
    }
    // The chunks precede the completed call, so main has the whole value by
    // the time it sees the entry that names its digest.
    let first_chunk = projected
        .iter()
        .position(|event| event["type"] == "agent_tool_output_chunk")
        .expect("a chunk event");
    let tool_end = projected
        .iter()
        .position(|event| event["type"] == "agent_tool_end")
        .expect("a tool end event");
    assert!(first_chunk < tool_end);

    let mut reassembled = String::new();
    for (index, chunk) in chunks.iter().enumerate() {
        let metadata = &chunk["response_metadata"]["tool_output_chunk"];
        assert_eq!(metadata["tool_call_id"], "call-1");
        assert_eq!(metadata["index"], index);
        assert_eq!(metadata["total"], chunks.len());
        reassembled.push_str(chunk["content"].as_str().expect("chunk text"));
    }
    let expected = serde_json::to_string(&response).expect("encoded tool result");
    assert_eq!(reassembled, expected, "the chunks must reassemble exactly");

    // The completed call carries the count and the digest and NO inline text.
    let entry = &projected[tool_end]["response_metadata"];
    assert_eq!(entry["tool_output"], "");
    assert_eq!(entry["tool_output_chunks"]["total"], chunks.len());
    let digest = entry["tool_output_chunks"]["tool_output_sha256"]
        .as_str()
        .expect("the completed call names the digest");
    assert_eq!(digest.len(), 64);
    assert_eq!(
        digest,
        chunks[0]["response_metadata"]["tool_output_chunk"]["tool_output_sha256"]
            .as_str()
            .expect("the chunk names the same digest")
    );
}

/// A result that already fits is untouched: no chunk events, the text inline.
/// Chunking a small result would change every existing consumer's shape for no
/// reason.
#[test]
fn a_tool_result_that_fits_is_not_chunked() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&event(
            "llm-tool",
            1,
            false,
            true,
            vec![Part::FunctionCall {
                name: "read_file".to_owned(),
                args: json!({"filename": "small.txt"}),
                id: Some("call-1".to_owned()),
                thought_signature: None,
            }],
        ))
        .expect("tool start");
    let mut result = Event::with_id("tool-result", "invocation-1");
    result.timestamp = timestamp(2);
    result.author = "root-agent".to_owned();
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                "read_file",
                json!({"title": "Bounded result"}),
            ),
            id: Some("call-1".to_owned()),
            annotations: None,
        }],
    });
    let projected = projector
        .project(&result)
        .expect("tool result")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert!(
        projected
            .iter()
            .all(|event| event["type"] != "agent_tool_output_chunk")
    );
    assert_eq!(
        projected[0]["response_metadata"]["tool_output"],
        "{\"title\":\"Bounded result\"}"
    );
    assert!(projected[0]["response_metadata"]["tool_output_chunks"].is_null());
}

#[test]
fn a_tool_result_between_inline_limit_and_frame_limit_is_chunked() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&event(
            "llm-tool",
            1,
            false,
            true,
            vec![Part::FunctionCall {
                name: "read_file".to_owned(),
                args: json!({"filename": "small.txt"}),
                id: Some("call-1".to_owned()),
                thought_signature: None,
            }],
        ))
        .expect("tool start");
    let mut result = Event::with_id("tool-result", "invocation-1");
    result.timestamp = timestamp(2);
    result.author = "root-agent".to_owned();
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                "read_file",
                json!({"text": "x".repeat(48 * 1024)}),
            ),
            id: Some("call-1".to_owned()),
            annotations: None,
        }],
    });
    let projected = projector
        .project(&result)
        .expect("tool result")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    let chunks = projected
        .iter()
        .filter(|event| event["type"] == "agent_tool_output_chunk")
        .collect::<Vec<_>>();
    assert_ne!(chunks, [] as [&serde_json::Value; 0]);
    let reassembled = chunks
        .iter()
        .map(|event| event["content"].as_str().expect("chunk text"))
        .collect::<String>();
    assert_eq!(
        reassembled,
        serde_json::to_string(&json!({"text": "x".repeat(48 * 1024)})).expect("json")
    );
    assert!(
        projected
            .iter()
            .any(|event| event["type"] == "agent_tool_end")
    );
}

/// The assembly-time authorization notice NAMES the connection that challenged
/// (#982).
///
/// The regression this pins is not a wording choice: before the change, an MCP
/// server answering the assembly dial with a `401` ended the turn as the
/// generic "The runtime operation failed.", so a person with several MCP
/// connections attached had nothing to act on. Both halves are asserted — the
/// sentence a reader sees, and the structured block a browser can render an
/// affordance from — because the sentence alone would let the metadata rot
/// unnoticed, and the metadata alone renders as a blank assistant row.
#[test]
fn an_assembly_authorization_notice_names_the_challenging_connection() {
    let requirement = crate::toolkits::DelegatedAuthorizationRequirement::new(
        "Customer Support".to_owned(),
        "mcp".to_owned(),
        "https://mcp.example.invalid/v1/mcp".to_owned(),
        Some("https://mcp.example.invalid/.well-known/oauth-protected-resource".to_owned()),
        Some("Bearer realm=\"mcp\"".to_owned()),
    )
    .expect("a well-formed requirement");

    let event = super::events::delegated_authorization_assembly_notice(
        &super::events::AssemblyNoticeIdentity {
            stream_id: "conversation-1",
            message_id: "message-1",
            sio_event: "chat_predict",
            execution_generation: "generation-1",
            thread_id: "thread-1",
        },
        &requirement,
        timestamp(3),
    )
    .expect("the notice must project");

    // An ANSWER, not a failure: the turn settles as completed on this path, so
    // a partial/error frame here would contradict the terminal it precedes.
    assert_eq!(event.r#type, "full_message");

    let projected = current(&event);
    let said = projected["content"].as_str().expect("notice content");
    assert!(
        said.contains("Customer Support"),
        "the notice must name the toolkit that challenged: {said}"
    );
    assert!(
        said.contains("https://mcp.example.invalid/v1/mcp"),
        "the notice must name the endpoint that challenged: {said}"
    );

    let block = &projected["response_metadata"]["mcp_authorization_required"];
    assert_eq!(block["toolkit_name"], "Customer Support");
    assert_eq!(block["toolkit_type"], "mcp");
    assert_eq!(block["server_url"], "https://mcp.example.invalid/v1/mcp");
    assert_eq!(block["raised_during"], "assembly");
    assert_eq!(projected["response_metadata"]["thread_id"], "thread-1");
    // NOTHING SECRET. The requirement carries a `www_authenticate` header
    // value; a notice that echoed it would put a provider's challenge — and
    // whatever a server chose to put in it — into a stored transcript.
    assert!(
        !projected.to_string().contains("Bearer realm"),
        "the challenge header must not reach the transcript: {projected}"
    );
}

/// A notice cannot be stamped with an identity the browser could not route.
///
/// Every one of the five bound fields is load-bearing — a blank `stream_id` or
/// a newline in `thread_id` would be written into a document the projector
/// itself refuses elsewhere — so the guard is asserted field by field rather
/// than on one representative.
#[test]
fn an_assembly_authorization_notice_refuses_an_unroutable_identity() {
    let requirement = crate::toolkits::DelegatedAuthorizationRequirement::new(
        "Customer Support".to_owned(),
        "mcp".to_owned(),
        "https://mcp.example.invalid/v1/mcp".to_owned(),
        None,
        None,
    )
    .expect("a well-formed requirement");

    for (label, identity) in [
        (
            "empty stream id",
            super::events::AssemblyNoticeIdentity {
                stream_id: "",
                message_id: "message-1",
                sio_event: "chat_predict",
                execution_generation: "generation-1",
                thread_id: "thread-1",
            },
        ),
        (
            "empty thread id",
            super::events::AssemblyNoticeIdentity {
                stream_id: "conversation-1",
                message_id: "message-1",
                sio_event: "chat_predict",
                execution_generation: "generation-1",
                thread_id: "",
            },
        ),
        (
            "newline in the message id",
            super::events::AssemblyNoticeIdentity {
                stream_id: "conversation-1",
                message_id: "message\n1",
                sio_event: "chat_predict",
                execution_generation: "generation-1",
                thread_id: "thread-1",
            },
        ),
    ] {
        assert!(
            super::events::delegated_authorization_assembly_notice(
                &identity,
                &requirement,
                timestamp(3),
            )
            .is_err(),
            "{label} must be refused"
        );
    }
}

/// #984: THE CHUNK DECISION IS MADE ON THE EVENT THAT IS ACTUALLY EMITTED.
///
/// The decision used to measure the RESPONSE alone against
/// `MAX_TOOL_EVENT_VALUE_BYTES` (40 KiB). The entry the projector then built
/// from it also carries `tool_inputs` — bounded separately, at that same
/// 40 KiB — so a 38 KiB result that "fits" rode out beside ~25 KiB of
/// arguments as a ~63 KiB frame, and `encode_current_node_event_json` (60 KiB)
/// refused the whole projection: the person saw a FAILED tool call for a tool
/// that had done its job. Python has always decided on the rendered entry
/// (`_chunk_tool_output`, in `handlers/agent_events.py`) and this is that rule.
///
/// The assertion is deliberately about the FRAMES rather than about chunk
/// counts: how many chunks it takes is an implementation detail, and "every
/// event this projection emits fits an output frame" is the property the whole
/// mechanism exists for.
#[test]
fn large_arguments_beside_a_fitting_result_still_chunk() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");

    // 25 KiB of arguments and a 38 KiB result: each is comfortably inside the
    // per-value bound, and together they are not.
    let args = json!({"query": "Q".repeat(25 * 1_024)});
    let payload = "R".repeat(38 * 1_024);
    assert!(
        serde_json::to_vec(&args).expect("encoded args").len() < 40 * 1_024,
        "the arguments must be under the per-value bound for this case to mean anything"
    );
    assert!(
        serde_json::to_vec(&json!(payload.clone()))
            .expect("encoded result")
            .len()
            < 40 * 1_024,
        "the result must be under the per-value bound for this case to mean anything"
    );

    let tool = event(
        "llm-tool",
        1,
        false,
        true,
        vec![Part::FunctionCall {
            name: "search".to_owned(),
            args: args.clone(),
            id: Some("call-1".to_owned()),
            thought_signature: None,
        }],
    );
    projector.project(&tool).expect("tool start");

    let response = json!(payload);
    let mut result = Event::with_id("tool-result", "invocation-1");
    result.timestamp = timestamp(2);
    result.author = "root-agent".to_owned();
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new("search", response.clone()),
            id: Some("call-1".to_owned()),
            annotations: None,
        }],
    });

    let projected = projector
        .project(&result)
        .expect("a fitting result with large arguments must project, not fail");

    let emitted = projected.into_iter().collect::<Vec<_>>();
    for event in &emitted {
        let encoded = encode_current_node_event_json(event).expect("every emitted event encodes");
        assert!(
            encoded.len() <= MAX_CURRENT_NODE_EVENT_JSON_BYTES,
            "an emitted event of {} bytes exceeds the output frame",
            encoded.len()
        );
    }

    // And the value is not lost to the chunking: it reassembles exactly, which
    // is what makes this a size fix rather than a truncation.
    let projected = emitted.iter().map(current).collect::<Vec<_>>();
    let chunks = projected
        .iter()
        .filter(|event| event["type"] == "agent_tool_output_chunk")
        .collect::<Vec<_>>();
    assert!(
        !chunks.is_empty(),
        "the rendered entry does not fit a frame, so it must be chunked"
    );
    let mut reassembled = String::new();
    for chunk in &chunks {
        reassembled.push_str(chunk["content"].as_str().expect("chunk text"));
    }
    assert_eq!(
        reassembled,
        serde_json::to_string(&response).expect("encoded tool result")
    );
}

// ADR-0044 Amendment 1 (#2161): a refused or narrowed delegation is a frame of
// its own beside the callee's tool-call row, and the model keeps its result.
fn delegated_catalog(
    evidence: elitea_agent_runtime::delegation::DelegationEvidence,
    agent_type: &str,
) -> ApplicationToolPresentationCatalog {
    let mut applications = ApplicationToolPresentationCatalog::default();
    applications
        .insert_runtime(
            "elitea_agent_91d619eb899997b908056331".to_owned(),
            "Agent1".to_owned(),
            agent_type.to_owned(),
            "child-model".to_owned(),
            ApplicationToolPresentationCatalog::default(),
            super::events::ApplicationToolGuardCatalogs::default().with_delegation(Some(evidence)),
        )
        .expect("presentation");
    applications
}

fn evidence(
    refusal: Option<elitea_agent_runtime::delegation::DelegationRefusal>,
    narrowed: Vec<elitea_agent_runtime::delegation::Narrowed>,
) -> elitea_agent_runtime::delegation::DelegationEvidence {
    use elitea_agent_runtime::delegation::{DelegationEdge, DelegationEvidence, GrantEvidence};
    DelegationEvidence {
        depth: 1,
        effective_grant_digest: "0".repeat(64),
        enforced: refusal.is_some(),
        refusal,
        grant: (!narrowed.is_empty()).then(|| GrantEvidence {
            grant_id: DelegationGrantId::from_test_number(5),
            grant_digest: "1".repeat(64),
            narrowed,
        }),
        edge: Some(DelegationEdge {
            caller: Some(ApplicationId::from_test_number(2)),
            callee: ApplicationId::from_test_number(1),
        }),
    }
}

fn delegation_frames(catalog: ApplicationToolPresentationCatalog, response: Value) -> Vec<Value> {
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        catalog,
    )
    .expect("projector");
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&event(
            "delegation-call",
            1,
            false,
            true,
            vec![Part::FunctionCall {
                name: "elitea_agent_91d619eb899997b908056331".to_owned(),
                args: json!({"task": "commit the change"}),
                id: Some("call-1".to_owned()),
                thought_signature: None,
            }],
        ))
        .expect("call");
    let mut result = Event::with_id("delegation-result", "invocation-1");
    result.timestamp = timestamp(2);
    result.author = "root-agent".to_owned();
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                "elitea_agent_91d619eb899997b908056331",
                response,
            ),
            id: Some("call-1".to_owned()),
            annotations: None,
        }],
    });
    projector
        .project(&result)
        .expect("result")
        .into_iter()
        .map(|event| current(&event))
        .collect()
}

#[test]
fn a_refused_delegation_projects_a_notice_and_the_model_keeps_its_error() {
    use elitea_agent_runtime::delegation::{DelegationRefusal, GrantKind};
    let refusal = DelegationRefusal::GrantMissing {
        kind: GrantKind::Toolkit,
        name: "Git".to_owned(),
        toolkit: None,
    };
    let response = super::application_tools::delegation_refusal_result(&refusal);
    let frames = delegation_frames(
        delegated_catalog(evidence(Some(refusal), vec![]), "agent"),
        response,
    );
    let types = frames
        .iter()
        .map(|event| &event["type"])
        .collect::<Vec<_>>();
    assert_eq!(
        types,
        ["agent_tool_error", "partial_message", "delegation_refused"]
    );
    let notice = &frames[2]["response_metadata"]["delegation_v1"];
    assert_eq!(notice["id"], "call-1");
    assert_eq!(notice["reason"], "no_grant");
    assert_eq!(notice["code"], "DELEGATION_GRANT_MISSING");
    assert_eq!(
        notice["missing"],
        json!([{"kind": "toolkit", "name": "Git"}])
    );
    assert_eq!(
        notice["edge"],
        json!({"caller_id": ApplicationId::from_test_number(2), "caller_name": "root-agent", "callee_id": ApplicationId::from_test_number(1), "callee_name": "Agent1", "kind": "agent_tool"})
    );
    assert!(
        frames[0].to_string().contains("DELEGATION_GRANT_MISSING"),
        "the model still gets the typed refusal"
    );
}

#[test]
fn a_narrowed_delegation_projects_a_notice_and_a_clean_one_does_not() {
    use elitea_agent_runtime::delegation::{GrantKind, Narrowed};
    let narrowed = vec![Narrowed {
        kind: GrantKind::Toolkit,
        name: "Database".to_owned(),
        toolkit: None,
    }];
    let frames = delegation_frames(
        delegated_catalog(evidence(None, narrowed), "pipeline"),
        json!({"result": "done"}),
    );
    let notice = frames
        .iter()
        .find(|event| event["type"] == "delegation_narrowed")
        .expect("a narrowed notice");
    assert_eq!(
        notice["response_metadata"]["delegation_v1"]["reason"],
        "stale"
    );
    assert_eq!(
        notice["response_metadata"]["delegation_v1"]["edge"]["kind"],
        "pipeline_child"
    );
    let clean = delegation_frames(
        delegated_catalog(evidence(None, vec![]), "agent"),
        json!({"result": "done"}),
    );
    assert!(!clean.iter().any(|event| {
        event["type"]
            .as_str()
            .is_some_and(|kind| kind.starts_with("delegation_"))
    }),);
}

fn missing_toolkit() -> elitea_agent_runtime::delegation::DelegationRefusal {
    elitea_agent_runtime::delegation::DelegationRefusal::GrantMissing {
        kind: elitea_agent_runtime::delegation::GrantKind::Toolkit,
        name: "Git".to_owned(),
        toolkit: None,
    }
}

/// #2218: a pipeline node that runs a saved pipeline its caller may not run
/// ends the run, and the person gets the same notice as an agent tool would,
/// with the `pipeline_node` edge, keyed by the node's place in the graph.
#[test]
fn a_refused_pipeline_node_carries_a_pipeline_node_notice() {
    let refused = elitea_agent_runtime::delegation::RefusedDelegation {
        refusal: missing_toolkit(),
        evidence: evidence(Some(missing_toolkit()), vec![]),
    };
    let error = super::application_tools::delegation_refused_error(&refused, "review/lint");
    assert_eq!(
        error.code(),
        elitea_agent_runtime::assembly_error::NativeAgentAssemblyErrorCode::AuthorizationFailed,
        "the run still ends as the authorization failure"
    );
    let notice = error.delegation_notice().expect("a notice rides the error");
    assert_eq!(notice.event, "delegation_refused");
    assert_eq!(notice.value["id"], "pipeline_node:review/lint");
    assert_eq!(notice.value["reason"], "no_grant");
    assert_eq!(notice.value["code"], "DELEGATION_GRANT_MISSING");
    assert_eq!(
        notice.value["missing"],
        json!([{"kind": "toolkit", "name": "Git"}])
    );
    assert_eq!(
        notice.value["edge"],
        json!({"caller_id": ApplicationId::from_test_number(2), "callee_id": ApplicationId::from_test_number(1), "callee_name": "lint", "kind": "pipeline_node"})
    );
}

/// `report` mode records the refusal in the run step's summary and runs the
/// node: nothing was refused, so the person sees no card (#2218 decision).
#[test]
fn a_pipeline_node_refusal_that_report_mode_did_not_enforce_shows_no_notice() {
    let mut recorded = evidence(Some(missing_toolkit()), vec![]);
    recorded.enforced = false;
    assert!(super::application_tools::pipeline_node_notice(&recorded, "review/lint").is_none());
    assert!(
        recorded
            .summary()
            .iter()
            .any(|(key, value)| *key == "delegation_enforced" && value == &json!(false)),
        "the step summary still records the refusal and that it was not enforced"
    );
}

#[test]
fn the_assembly_notice_frame_is_stamped_with_the_bound_identity_and_refuses_an_unroutable_one() {
    fn identity(stream_id: &str) -> super::events::AssemblyNoticeIdentity<'_> {
        super::events::AssemblyNoticeIdentity {
            stream_id,
            message_id: "message-1",
            sio_event: "chat_predict",
            execution_generation: "generation-1",
            thread_id: "thread-1",
        }
    }
    let notice = super::application_tools::pipeline_node_notice(
        &evidence(Some(missing_toolkit()), vec![]),
        "lint",
    )
    .expect("an enforced refusal shows");
    let event = super::events::assembly_delegation_notice(
        &identity("conversation-1"),
        &notice,
        timestamp(3),
    )
    .expect("the notice must project");
    assert_eq!(event.r#type, "delegation_refused");
    let projected = current(&event);
    assert_eq!(projected["stream_id"], "conversation-1");
    assert_eq!(projected["message_id"], "message-1");
    assert_eq!(
        projected["response_metadata"]["delegation_v1"]["edge"]["kind"],
        "pipeline_node"
    );
    assert_eq!(
        projected["response_metadata"]["delegation_v1"]["id"],
        "pipeline_node:lint"
    );
    assert!(
        super::events::assembly_delegation_notice(&identity(""), &notice, timestamp(3)).is_err(),
        "a blank stream id cannot be routed"
    );
}

#[test]
fn a_long_or_multibyte_node_path_keeps_a_routable_distinct_notice_id() {
    let long = |tail: &str| format!("{}/{tail}", "ж".repeat(60));
    let id = |path: &str| {
        super::application_tools::pipeline_node_notice(
            &evidence(Some(missing_toolkit()), vec![]),
            path,
        )
        .expect("an enforced refusal shows")
        .value["id"]
            .as_str()
            .expect("id")
            .to_owned()
    };
    let first = id(&long("a"));
    assert!(
        first.len() <= 128,
        "Main and the clients bound the id: {first}"
    );
    assert_ne!(
        first,
        id(&long("b")),
        "two long paths must not share one card"
    );
    assert!(
        super::application_tools::pipeline_node_notice(
            &evidence(Some(missing_toolkit()), vec![]),
            "",
        )
        .is_none(),
        "a saved pipeline bound with no graph path is not a node"
    );
}

#[test]
fn printer_pause_after_completed_llm_turn_projects_and_finishes_cleanly() {
    let printer_pause_event = || {
        let payload = GraphInterruptPayload {
            kind: "after".to_owned(),
            node: Some("print_answer".to_owned()),
            thread_id: "thread-1".to_owned(),
            checkpoint_id: "6feba8ec-0dda-4422-8416-159b8e52043e".to_owned(),
            message: None,
            data: None,
        };
        let mut interrupt_event = Event::with_id("printer-interrupt", "invocation-1");
        interrupt_event.timestamp = timestamp(2);
        interrupt_event.author = "root-agent".to_owned();
        interrupt_event.llm_response.content = Some(Content {
            role: "assistant".to_owned(),
            parts: vec![Part::Text {
                text: "Formatted final output".to_owned(),
            }],
        });
        interrupt_event.provider_metadata.insert(
            INTERRUPT_METADATA_KEY.to_owned(),
            payload.to_metadata_value(),
        );
        interrupt_event.provider_metadata.insert(
            super::graph::PRINTER_PAUSE_METADATA_KEY.to_owned(),
            json!({
                "schema": "elitea.pipeline.printer-pause.v1",
                "node_name": "print_answer",
                "reset_node_name": "print_answer_reset",
                "definition_digest": "sha256:fc62cddf529d135ae5dd50268c040018bc71aa0cc51bc73612d1ad3ccd257732",
                "node_digest": "sha256:788ea3fd2f52dba8cf9fc513f7cc8fd47fbeee7ed0939acd5982a3a76fb7552c"
            })
            .to_string(),
        );
        interrupt_event
    };

    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("pipeline projector");
    projector.start(timestamp(0)).expect("start");

    let llm_turn = event(
        "compose-answer",
        1,
        false,
        true,
        vec![Part::Text {
            text: "Draft answer".into(),
        }],
    );
    assert!(!projector.project(&llm_turn).expect("llm turn").is_empty());

    let printer_batch = projector
        .project(&printer_pause_event())
        .expect("printer pause after completed llm turn must project");
    assert!(printer_batch.is_empty());

    let eos_events: Vec<Value> = projector
        .finish_after_eos(
            CompletedAgentBrowserOutput::fixture("Draft answer"),
            timestamp(3),
        )
        .expect("eos after printer pause")
        .into_iter()
        .map(|ev| current(&ev))
        .collect();
    assert_eq!(eos_events.len(), 2);
    assert_eq!(eos_events[0]["type"], "agent_response");
    assert_eq!(eos_events[0]["content"], "Formatted final output");
    assert_eq!(eos_events[1]["type"], "full_message");
    assert_eq!(eos_events[1]["content"], "Formatted final output");

    // Fail closed if a tool call is still open when the printer pause arrives.
    let mut active_tool_projector =
        AgentEventProjector::new(AgentEventProjectionContext::pipeline_fixture(json!({})))
            .expect("pipeline projector");
    active_tool_projector.start(timestamp(0)).expect("start");
    let open_tool = event(
        "open-tool",
        1,
        false,
        false,
        vec![Part::FunctionCall {
            name: "read_file".to_owned(),
            args: json!({"path": "a.csv"}),
            id: Some("call-1".to_owned()),
            thought_signature: None,
        }],
    );
    active_tool_projector
        .project(&open_tool)
        .expect("open tool call");
    let err = projection_error(active_tool_projector.project(&printer_pause_event()));
    assert_eq!(err.code(), AgentEventProjectionErrorCode::InvalidState);
}

#[test]
fn failed_tool_events_preserve_redacted_descriptive_output() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");

    let start_event = event(
        "tool-start",
        1,
        false,
        false,
        vec![Part::FunctionCall {
            name: "fetch_jira".to_owned(),
            args: json!({"issue": "EL-1"}),
            id: Some("call-err-1".to_owned()),
            thought_signature: None,
        }],
    );
    projector.project(&start_event).expect("start tool call");

    let failed_result = event(
        "tool-fail",
        2,
        false,
        false,
        vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                "fetch_jira",
                json!({
                    "error": "Request failed (401) calling https://worker.internal:8080/api/v1?token=secret with Authorization: Bearer sk-secretkey123456789\npostgres://dbuser:pw@db.local:5432/app\nSELECT * FROM secret_tokens WHERE id = 1\nTraceback (most recent call last):\n  File \"app.py\", line 42, in run\nSee https://api.github.com/docs for status",
                    "status_code": 401
                }),
            ),
            id: Some("call-err-1".to_owned()),
            annotations: None,
        }],
    );
    let projected: Vec<Value> = projector
        .project(&failed_result)
        .expect("project failed tool")
        .into_iter()
        .map(|ev| current(&ev))
        .collect();

    assert_eq!(projected[0]["type"], "agent_tool_error");
    assert_eq!(projected[0]["response_metadata"]["finish_reason"], "error");
    let tool_output = projected[0]["response_metadata"]["tool_output"]
        .as_str()
        .expect("failed tool_output must not be null");
    assert!(
        tool_output.contains("Request failed (401)"),
        "descriptive error must survive: {tool_output}"
    );
    assert!(
        tool_output.contains("https://api.github.com/docs"),
        "public non-internal docs URL should remain visible: {tool_output}"
    );
    assert!(
        tool_output.contains("\"status_code\":401"),
        "structured fields must survive: {tool_output}"
    );
    for leaked in [
        "sk-secretkey123456789",
        "worker.internal",
        "postgres://dbuser:pw@db.local:5432/app",
        "SELECT * FROM secret_tokens",
        "File \"app.py\", line 42",
    ] {
        assert!(
            !tool_output.contains(leaked),
            "sensitive fragment {leaked} leaked into tool_output: {tool_output}"
        );
    }
    assert_status_failed_tool_preserves_description(&mut projector);
}

fn assert_status_failed_tool_preserves_description(projector: &mut AgentEventProjector) {
    let start_obj = event(
        "tool-start-2",
        3,
        false,
        false,
        vec![Part::FunctionCall {
            name: "run_query".to_owned(),
            args: json!({}),
            id: Some("call-err-2".to_owned()),
            thought_signature: None,
        }],
    );
    projector.project(&start_obj).expect("start tool call 2");
    let failed_obj = event(
        "tool-fail-2",
        4,
        false,
        false,
        vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                "run_query",
                json!({
                    "status": "failed",
                    "message": "Database permission denied on table orders"
                }),
            ),
            id: Some("call-err-2".to_owned()),
            annotations: None,
        }],
    );
    let projected_obj: Vec<Value> = projector
        .project(&failed_obj)
        .expect("project failed status tool")
        .into_iter()
        .map(|ev| current(&ev))
        .collect();
    assert_eq!(projected_obj[0]["type"], "agent_tool_error");
    assert_eq!(
        projected_obj[0]["response_metadata"]["error"],
        "Database permission denied on table orders"
    );
    let tool_output_obj = projected_obj[0]["response_metadata"]["tool_output"]
        .as_str()
        .expect("status=failed tool_output");
    assert!(tool_output_obj.contains("Database permission denied on table orders"));
}

#[test]
fn failed_tool_error_redacts_bare_jwt_and_json_keyed_secrets() {
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector");
    projector.start(timestamp(0)).expect("start");
    let jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U";
    let call = event(
        "tool-start-jwt",
        1,
        false,
        false,
        vec![Part::FunctionCall {
            name: "api_call".to_owned(),
            args: json!({"url": "https://api.example.com/v1"}),
            id: Some("call-err-jwt".to_owned()),
            thought_signature: None,
        }],
    );
    projector.project(&call).expect("project call");

    let failed = event(
        "tool-fail-jwt",
        2,
        false,
        false,
        vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                "api_call",
                json!({
                    "status": "error",
                    "message": format!(r#"upstream rejected {jwt} after {{"api_key":"topsecret_val","access_token":"tok_abc123"}}"#),
                    "details": {
                        "api_key": "raw_api_key_sentinel",
                        "token": "shorttok",
                        "Authorization": "custom_opaque_header",
                        "refresh_token": "refresh_sentinel_99"
                    }
                }),
            ),
            id: Some("call-err-jwt".to_owned()),
            annotations: None,
        }],
    );
    let projected: Vec<Value> = projector
        .project(&failed)
        .expect("project jwt/json error")
        .into_iter()
        .map(|ev| current(&ev))
        .collect();
    assert_eq!(projected[0]["type"], "agent_tool_error");
    let tool_output = projected[0]["response_metadata"]["tool_output"]
        .as_str()
        .expect("tool_output");
    let err_summary = projected[0]["response_metadata"]["error"]
        .as_str()
        .expect("error summary");
    for sentinel in [
        jwt,
        "topsecret_val",
        "tok_abc123",
        "raw_api_key_sentinel",
        "shorttok",
        "custom_opaque_header",
        "refresh_sentinel_99",
    ] {
        assert!(
            !tool_output.contains(sentinel) && !err_summary.contains(sentinel),
            "secret sentinel {sentinel} leaked in tool_output={tool_output} err={err_summary}"
        );
    }
    let parsed: Value = serde_json::from_str(tool_output).expect("tool_output json");
    assert_eq!(parsed["details"]["api_key"], "[REDACTED]");
    assert_eq!(parsed["details"]["token"], "[REDACTED]");
    assert_eq!(parsed["details"]["Authorization"], "[REDACTED]");
    assert_eq!(parsed["details"]["refresh_token"], "[REDACTED]");
}

#[test]
fn llm_model_steps_emit_node_type_llm_for_trace_persistence() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
    projector.start(timestamp(0)).unwrap();

    let mut chunk = event(
        "llm-turn",
        1,
        true,
        false,
        vec![Part::Text { text: "hi".into() }],
    );
    chunk.provider_metadata.insert(
        super::graph::PIPELINE_NODE_METADATA_KEY.to_owned(),
        "reasoner".to_owned(),
    );
    let projected_start = projector
        .project(&chunk)
        .unwrap()
        .into_iter()
        .map(|ev| current(&ev))
        .collect::<Vec<_>>();
    assert_eq!(projected_start[0]["type"], "agent_llm_start");
    assert_eq!(
        projected_start[0]["response_metadata"]["metadata"]["node_type"],
        "llm"
    );

    let mut final_ev = event(
        "llm-turn",
        2,
        false,
        true,
        vec![Part::Text { text: "hi!".into() }],
    );
    final_ev.provider_metadata.insert(
        super::graph::PIPELINE_NODE_METADATA_KEY.to_owned(),
        "reasoner".to_owned(),
    );
    let projected_end = projector
        .project(&final_ev)
        .unwrap()
        .into_iter()
        .map(|ev| current(&ev))
        .collect::<Vec<_>>();
    let partial = projected_end
        .iter()
        .find(|ev| ev["type"] == "partial_message")
        .expect("partial_message");
    assert_eq!(
        partial["response_metadata"]["thinking_steps"][0]["message"]["response_metadata"]["metadata"]
            ["node_type"],
        "llm"
    );

    // Unnamed non-pipeline LLM turns must not carry node_type: "llm".
    let mut unnamed =
        AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
    unnamed.start(timestamp(0)).unwrap();
    let plain_chunk = event(
        "plain-turn",
        1,
        true,
        false,
        vec![Part::Text { text: "ok".into() }],
    );
    let plain_start = unnamed
        .project(&plain_chunk)
        .unwrap()
        .into_iter()
        .map(|ev| current(&ev))
        .collect::<Vec<_>>();
    assert_eq!(plain_start[0]["type"], "agent_llm_start");
    assert!(plain_start[0]["response_metadata"]["metadata"]["node_type"].is_null());
}

fn build_fanout_summary_test_tracker() -> super::graph::fanout_frames::FanoutSummaryTracker {
    use super::graph::fanout_frames::{
        FanoutMemberCountState, FanoutSummarySpec, FanoutSummaryTracker,
    };
    FanoutSummaryTracker::new(
        FanoutSummarySpec {
            activation: "0123456789abcdef".to_owned(),
            kind: "map",
            node: "map_step".to_owned(),
            worker: Some("worker_llm".to_owned()),
            worker_kind: Some("llm"),
            join: Some("append"),
            destination: Some("items_out".to_owned()),
            on_error: Some("continue"),
            max_concurrency: Some(4),
        },
        vec![FanoutMemberCountState::Remaining],
    )
}

#[test]
fn projects_fanout_summary_into_parent_tool_call_container_updates() {
    use super::graph::fanout_frames::{
        AgentPathTier, FANOUT_FRAME_AUTHOR, FANOUT_FRAME_METADATA_KEY, FanoutMemberV1,
        MemberHierarchy, MemberLifecycle, member_status_event_with_summary,
    };

    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
    projector.start(timestamp(0)).unwrap();

    let tracker = build_fanout_summary_test_tracker();
    let member = FanoutMemberV1 {
        activation: "0123456789abcdef".to_owned(),
        destination: Some("items_out".to_owned()),
        join: Some("append"),
        kind: "map",
        max_concurrency: Some(4),
        member: "0".to_owned(),
        node: "map_step".to_owned(),
        ordinal: 1,
        total: 1,
    };
    let member_call_id = format!("fo1_{}", "a1".repeat(32));
    let member_tool_key = format!("fanout-member:{member_call_id}");
    let hierarchy = MemberHierarchy {
        path: vec![AgentPathTier {
            call_id: member_call_id,
            name: "worker_llm".to_owned(),
            sibling_ordinal: Some(1),
        }],
    };
    let make_adk = |status: MemberLifecycle, ts_sec: u32| {
        let summary = tracker.transition(0, status).expect("summary");
        let node_frame =
            member_status_event_with_summary(&member, &hierarchy, status, Some(&summary))
                .expect("node frame");
        let mut ev = Event::with_id("fanout-1", "inv-1");
        ev.author = FANOUT_FRAME_AUTHOR.to_owned();
        ev.timestamp = timestamp(ts_sec);
        ev.provider_metadata.insert(
            FANOUT_FRAME_METADATA_KEY.to_owned(),
            json!({
                "type": node_frame.r#type,
                "metadata": serde_json::from_slice::<Value>(&node_frame.response_metadata).unwrap(),
            })
            .to_string(),
        );
        ev
    };

    let start_projected = projector
        .project(&make_adk(MemberLifecycle::Start { open_interrupts: 0 }, 1))
        .unwrap()
        .into_iter()
        .map(|ev| current(&ev))
        .collect::<Vec<_>>();
    assert_eq!(start_projected[0]["type"], "agent_fanout_member");
    assert_eq!(start_projected[1]["type"], "agent_tool_start");
    assert_eq!(start_projected[2]["type"], "partial_message");
    assert_eq!(start_projected[3]["type"], "partial_message");
    assert_eq!(
        start_projected[3]["response_metadata"]["tool_calls"][member_tool_key.as_str()]["metadata"]
            ["node_type"],
        "fanout_member"
    );
    assert_eq!(
        start_projected[3]["response_metadata"]["tool_calls"][member_tool_key.as_str()]["metadata"]
            ["fanout_v1"]["join"],
        "append"
    );
    assert_eq!(
        start_projected[1]["response_metadata"]["metadata"]["fanout_summary_v1"]["running"],
        1
    );

    let end_projected = projector
        .project(&make_adk(MemberLifecycle::End, 2))
        .unwrap()
        .into_iter()
        .map(|ev| current(&ev))
        .collect::<Vec<_>>();
    assert_eq!(end_projected[0]["type"], "agent_fanout_member");
    assert_eq!(end_projected[1]["type"], "agent_tool_end");
    assert_eq!(end_projected[2]["type"], "partial_message");
    assert_eq!(end_projected[3]["type"], "partial_message");
    assert_eq!(
        end_projected[3]["response_metadata"]["tool_calls"][member_tool_key.as_str()]["finish_reason"],
        "stop"
    );
    assert_eq!(
        end_projected[1]["response_metadata"]["metadata"]["fanout_summary_v1"]["completed"],
        1
    );
    assert_eq!(
        end_projected[1]["response_metadata"]["finish_reason"],
        "stop"
    );
}

#[test]
fn pipeline_trace_v1_disabled_suppresses_new_trace_envelopes() {
    let mut projector = AgentEventProjector::new(
        AgentEventProjectionContext::pipeline_fixture(json!({})).with_pipeline_trace_v1(false),
    )
    .unwrap();
    projector.start(timestamp(0)).unwrap();

    // code_result_v1 suppressed cleanly.
    let mut code_ev = Event::with_id("c1", "inv-1");
    code_ev.author = "root-agent".to_owned();
    code_ev.timestamp = timestamp(1);
    code_ev.llm_response.partial = true;
    let cr = crate::agents::graph::code_result_trace::CodeResultV1 {
        revision: 1,
        execution_id: "exec-1".to_owned(),
        generation: "1".to_owned(),
        activation_id: "a".repeat(64),
        node_id: "Code_1".to_owned(),
        language: "python".to_owned(),
        status: crate::agents::graph::code_result_trace::CodeResultStatus::Completed,
        phase_timings_ms: crate::agents::graph::code_trace::CodePhaseTimingsMs::default(),
        phase_error: None,
        output_keys: vec![],
        output_truncated: false,
    };
    let cr_event = crate::agents::graph::code_result_trace::CodeResultEvent {
        result: cr,
        output_json: "{}".to_owned(),
        emitted_at: timestamp(1),
    };
    code_ev.provider_metadata.insert(
        crate::agents::graph::code_result_trace::CODE_RESULT_METADATA_KEY.into(),
        serde_json::to_string(&cr_event).unwrap(),
    );
    assert!(projector.project(&code_ev).unwrap().is_empty());

    // pipeline_node_v1 suppressed cleanly.
    let mut node_ev = Event::with_id("n1", "inv-1");
    node_ev.author = "root-agent".to_owned();
    node_ev.timestamp = timestamp(2);
    node_ev.llm_response.partial = true;
    let pn_event = crate::agents::graph::pipeline_node_trace::PipelineNodeTraceEvent {
        node: crate::agents::graph::pipeline_node_trace::PipelineNodeV1 {
            revision: 1,
            node_type: crate::agents::graph::pipeline_node_trace::PipelineTraceNodeType::Router,
            node_id: "Router_1".to_owned(),
            selected_branch: Some("fast".to_owned()),
            target_node: Some("step_2".to_owned()),
            changed_keys: None,
            item_count: None,
            detail: None,
            transition: None,
        },
        graph_thread_id: "thread-1".to_owned(),
        graph_step: "1".to_owned(),
        output_json: "{}".to_owned(),
        started_at: timestamp(1),
    };
    node_ev.provider_metadata.insert(
        crate::agents::graph::pipeline_node_trace::PIPELINE_NODE_TRACE_METADATA_KEY.into(),
        serde_json::to_string(&pn_event).unwrap(),
    );
    assert!(projector.project(&node_ev).unwrap().is_empty());

    // pipeline_state_v1 suppressed cleanly.
    let mut state = adk_rust::graph::State::new();
    state.insert("ok".into(), json!(1));
    let mut ps_ev =
        crate::agents::graph::pipeline_node_trace::PipelineStateEvent::build_event("p", &state)
            .unwrap();
    ps_ev.author = "root-agent".to_owned();
    ps_ev.invocation_id = "inv-1".to_owned();
    assert!(projector.project(&ps_ev).unwrap().is_empty());
}

#[test]
fn pipeline_trace_enforces_60kib_node_event_budget_with_truncated_fallback() {
    let mut projector = AgentEventProjector::new(
        AgentEventProjectionContext::pipeline_fixture(json!({})).with_pipeline_trace_v1(true),
    )
    .unwrap();
    projector.start(timestamp(0)).unwrap();

    // 23 KiB of raw `"` bytes is bounded at 24 KiB before projection so NodeEventV1 stays <= 60 KiB.
    let mut state = adk_rust::graph::State::new();
    state.insert("heavy".into(), json!("\"".repeat(23_000)));
    let mut ps_ev = crate::agents::graph::pipeline_node_trace::PipelineStateEvent::build_event(
        "heavy_pipe",
        &state,
    )
    .unwrap();
    ps_ev.author = "root-agent".to_owned();
    let batch: Vec<_> = projector.project(&ps_ev).unwrap().into_iter().collect();
    assert_eq!(batch.len(), 2);
    for projected in &batch {
        let encoded = encode_current_node_event_json(projected).unwrap();
        assert!(encoded.len() <= MAX_CURRENT_NODE_EVENT_JSON_BYTES);
    }

    // Even if a pre-projection trace payload escapes past 60 KiB in NodeEventV1,
    // project_bounded_trace_tool_call falls back to `{"_truncated":true}` with truncated=true.
    let oversized_output = format!(r#"{{"heavy":"{}"}}"#, r#"\""#.repeat(20_000));
    let fallback_batch: Vec<_> = projector
        .project_bounded_trace_tool_call("state-overflow-1", timestamp(1), |force_truncated| {
            let metadata = json!({
                "node_type": "pipeline_state",
                "pipeline_state_v1": {
                    "revision": 1,
                    "keys": ["heavy"],
                    "internal_keys": [],
                    "truncated": force_truncated,
                }
            });
            let tool_output = if force_truncated {
                r#"{"_truncated":true}"#
            } else {
                oversized_output.as_str()
            };
            Ok(json!({
                "tool_name": "heavy_pipe / state",
                "tool_run_id": "state-overflow-1",
                "run_id": "state-overflow-1",
                "tool_meta": {"name": "heavy_pipe / state", "metadata": metadata},
                "metadata": metadata,
                "tool_inputs": {},
                "tool_output": tool_output,
                "timestamp_start": "2026-12-08T00:00:00Z",
                "timestamp_finish": "2026-12-08T00:00:00Z",
                "finish_reason": "stop",
                "error": Value::Null,
            }))
        })
        .unwrap()
        .into_iter()
        .collect();
    assert_eq!(fallback_batch.len(), 2);
    for projected in &fallback_batch {
        let encoded = encode_current_node_event_json(projected).unwrap();
        assert!(encoded.len() <= MAX_CURRENT_NODE_EVENT_JSON_BYTES);
    }
    let partial = current(&fallback_batch[1]);
    let calls = partial["response_metadata"]["tool_calls"]
        .as_object()
        .unwrap();
    let entry = calls.values().next().unwrap();
    assert_eq!(entry["tool_output"], r#"{"_truncated":true}"#);
    assert_eq!(
        entry["metadata"]["pipeline_state_v1"]["truncated"],
        json!(true)
    );
}

#[test]
fn fanout_summary_failed_and_cancelled_emit_safe_error_strings() {
    use crate::agents::graph::fanout_frames::{
        AgentPathTier, FANOUT_FRAME_AUTHOR, FANOUT_FRAME_METADATA_KEY, FanoutMemberCountState,
        FanoutMemberV1, FanoutSummarySpec, FanoutSummaryTracker, MemberHierarchy, MemberLifecycle,
        member_status_event_with_summary,
    };

    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
    projector.start(timestamp(0)).unwrap();
    let tracker = FanoutSummaryTracker::new(
        FanoutSummarySpec {
            activation: "abcdef0123456789".to_owned(),
            kind: "parallel",
            node: "fan_fail".to_owned(),
            worker: None,
            worker_kind: None,
            join: None,
            destination: None,
            on_error: Some("stop"),
            max_concurrency: None,
        },
        vec![FanoutMemberCountState::Remaining],
    );
    let member = FanoutMemberV1 {
        activation: "abcdef0123456789".to_owned(),
        destination: None,
        join: None,
        kind: "parallel",
        max_concurrency: None,
        member: "branch_0".to_owned(),
        node: "fan_fail".to_owned(),
        ordinal: 1,
        total: 1,
    };
    let hierarchy = MemberHierarchy {
        path: vec![AgentPathTier {
            call_id: format!("fo1_{}", "b2".repeat(32)),
            name: "branch_0".to_owned(),
            sibling_ordinal: Some(1),
        }],
    };
    let summary = tracker.transition(0, MemberLifecycle::Cancelled).unwrap();
    let node_frame = member_status_event_with_summary(
        &member,
        &hierarchy,
        MemberLifecycle::Cancelled,
        Some(&summary),
    )
    .unwrap();
    let mut ev = Event::with_id("fanout-cancel", "inv-1");
    ev.author = FANOUT_FRAME_AUTHOR.to_owned();
    ev.timestamp = timestamp(1);
    ev.provider_metadata.insert(
        FANOUT_FRAME_METADATA_KEY.to_owned(),
        json!({
            "type": node_frame.r#type,
            "metadata": serde_json::from_slice::<Value>(&node_frame.response_metadata).unwrap(),
        })
        .to_string(),
    );
    let projected = projector
        .project(&ev)
        .unwrap()
        .into_iter()
        .map(|item| current(&item))
        .collect::<Vec<_>>();
    assert_eq!(projected[1]["response_metadata"]["finish_reason"], "error");
    assert_eq!(
        projected[1]["response_metadata"]["error"],
        "Parallel branches cancelled."
    );
}

fn make_inline_code_member_events(node_name: &str, tier: &str, activation: &str) -> (Event, Event) {
    use crate::agents::graph::code_result_trace::{
        CODE_RESULT_METADATA_KEY, CodeResultEvent, CodeResultStatus, CodeResultV1,
    };
    use crate::agents::graph::code_trace::{
        CODE_TRACE_METADATA_KEY, CodeLifecycle, CodePhase, CodePhaseStatus, CodePhaseTimingsMs,
        CodeTraceEvent,
    };

    let build = |id: &str, second: u32, key: &str, val: String| {
        let mut ev = Event::with_id(id, "inv-1");
        ev.author = "root-agent".to_owned();
        ev.timestamp = timestamp(second);
        ev.llm_response.partial = true;
        ev.provider_metadata.insert(
            crate::agents::graph::PIPELINE_NODE_METADATA_KEY.to_owned(),
            node_name.to_owned(),
        );
        ev.provider_metadata.insert(
            super::events::FANOUT_INLINE_MEMBER_KEY.to_owned(),
            tier.to_owned(),
        );
        ev.provider_metadata.insert(key.to_owned(), val);
        ev
    };

    let lc_json = serde_json::to_string(&CodeTraceEvent {
        lifecycle: CodeLifecycle {
            revision: 1,
            execution_id: "exec-1".to_owned(),
            generation: "1".to_owned(),
            activation_id: activation.to_owned(),
            node_id: node_name.to_owned(),
            graph_thread_id: "p1:branch".to_owned(),
            graph_step: "1".to_owned(),
            language: "javascript".to_owned(),
            phase: CodePhase::Execution,
            status: CodePhaseStatus::Completed,
        },
        started_at: timestamp(1),
    })
    .unwrap();
    let res_json = serde_json::to_string(&CodeResultEvent {
        result: CodeResultV1 {
            revision: 1,
            execution_id: "exec-1".to_owned(),
            generation: "1".to_owned(),
            activation_id: activation.to_owned(),
            node_id: node_name.to_owned(),
            language: "javascript".to_owned(),
            status: CodeResultStatus::Completed,
            phase_timings_ms: CodePhaseTimingsMs {
                preparation: Some(12),
                hydration: Some(0),
                execution: Some(19),
            },
            phase_error: None,
            output_keys: vec!["gold".to_owned()],
            output_truncated: false,
        },
        output_json: r#"{"gold":42}"#.to_owned(),
        emitted_at: timestamp(2),
    })
    .unwrap();
    (
        build("lc-1", 1, CODE_TRACE_METADATA_KEY, lc_json),
        build("cr-1", 2, CODE_RESULT_METADATA_KEY, res_json),
    )
}

#[test]
fn inline_code_fanout_member_projects_lifecycle_and_result_with_hierarchy_under_2048b() {
    let call_id = format!("fo1_{}", "b".repeat(64));
    let activation = "c".repeat(64);
    let tier = json!({ "call": call_id, "ordinal": 2, "name": "gold_js_calc" }).to_string();
    let mut projector = AgentEventProjector::new(
        AgentEventProjectionContext::pipeline_fixture(json!({})).with_pipeline_trace_v1(true),
    )
    .unwrap();
    projector.start(timestamp(0)).unwrap();

    let (lc_ev, res_ev) = make_inline_code_member_events("gold_js_calc", &tier, &activation);
    for (raw, label) in [(lc_ev, "lifecycle"), (res_ev, "result")] {
        let batch: Vec<Value> = projector
            .project(&raw)
            .expect(label)
            .into_iter()
            .map(|ev| current(&ev))
            .collect();
        assert_eq!(batch.len(), 2, "{label}: end + partial");
        for frame in &batch {
            let meta = if frame["type"] == "partial_message" {
                frame["response_metadata"]["tool_calls"]
                    .as_object()
                    .unwrap()
                    .values()
                    .next()
                    .unwrap()["metadata"]
                    .clone()
            } else {
                frame["response_metadata"]["metadata"].clone()
            };
            assert_eq!(meta["parent_agent_name"], "gold_js_calc", "{label}");
            assert_eq!(meta["parent_agent_call_id"], call_id, "{label}");
            assert_eq!(
                meta["parent_agent_path"],
                json!([{"name": "gold_js_calc", "call_id": call_id, "sibling_ordinal": 2}]),
                "{label}"
            );
            assert!(
                serde_json::to_vec(&meta).unwrap().len() <= 2048,
                "{label}: wrapped metadata must stay <= 2048B"
            );
        }
    }
}

#[test]
fn pipeline_state_writers_v1_disabled_omits_writers_while_keeping_keys() {
    let mut projector = AgentEventProjector::new(
        AgentEventProjectionContext::pipeline_fixture(json!({}))
            .with_pipeline_trace_v1(true)
            .with_pipeline_state_writers_v1(false),
    )
    .unwrap();
    projector.start(timestamp(0)).unwrap();

    let mut state = adk_rust::graph::State::new();
    state.insert("summary".into(), json!("ok"));
    state.insert(
        "__elitea_pipeline_state_writers_v1".into(),
        json!({"summary": "WriterNode"}),
    );
    let mut ps_ev =
        crate::agents::graph::pipeline_node_trace::PipelineStateEvent::build_event("p", &state)
            .unwrap();
    ps_ev.author = "root-agent".to_owned();
    ps_ev.invocation_id = "inv-1".to_owned();

    let batch: Vec<_> = projector
        .project(&ps_ev)
        .unwrap()
        .into_iter()
        .map(|ev| current(&ev))
        .collect();
    assert_eq!(batch.len(), 2);
    let end_meta = &batch[0]["response_metadata"]["metadata"]["pipeline_state_v1"];
    assert_eq!(end_meta["keys"], json!(["summary"]));
    assert!(end_meta.get("writers").is_none());
}

#[test]
fn six_tier_child_pipeline_state_with_many_keys_and_writers_stays_under_2048b_after_overlay() {
    let mut projector = AgentEventProjector::new(
        AgentEventProjectionContext::pipeline_fixture(json!({}))
            .with_pipeline_trace_v1(true)
            .with_pipeline_state_writers_v1(true),
    )
    .unwrap();
    projector.start(timestamp(0)).unwrap();

    let mut state = adk_rust::graph::State::new();
    let mut writers = serde_json::Map::new();
    for i in 0..45 {
        let key = format!("pipeline_state_output_field_{i:02}_extra_name");
        state.insert(key.clone(), json!(i));
        writers.insert(key, json!(format!("worker_node_{i:02}")));
    }
    state.insert(
        "__elitea_pipeline_state_writers_v1".into(),
        Value::Object(writers),
    );
    let mut ps_ev = crate::agents::graph::pipeline_node_trace::PipelineStateEvent::build_event(
        "deep_child_pipe",
        &state,
    )
    .unwrap();
    ps_ev.author = "root-agent".to_owned();
    ps_ev.invocation_id = "inv-1".to_owned();

    let mut batch = projector.project(&ps_ev).unwrap();
    // Apply 6 nested tiers one by one from inner to outer, matching nested ChildProjector folding.
    for tier_idx in (1..=6).rev() {
        let tier = super::events::AgentPathTier {
            name: format!("tier_{tier_idx}_saved_pipeline_runner"),
            call_id: format!("call_tier_{tier_idx:02}_abcdef123456"),
            sibling_ordinal: Some(tier_idx),
        };
        batch = super::events::overlay_batch_hierarchy(batch, std::slice::from_ref(&tier)).unwrap();
    }

    let frames: Vec<_> = batch.into_iter().map(|ev| current(&ev)).collect();
    assert_eq!(frames.len(), 2);
    let end_rm = &frames[0]["response_metadata"];
    let end_meta = &end_rm["metadata"];
    let end_tool_meta = &end_rm["tool_meta"]["metadata"];
    assert_eq!(end_meta, end_tool_meta);
    assert!(
        serde_json::to_vec(end_meta).unwrap().len() <= 2048,
        "end metadata len = {}",
        serde_json::to_vec(end_meta).unwrap().len()
    );
    assert!(
        serde_json::to_vec(end_tool_meta).unwrap().len() <= 2048,
        "end tool_meta.metadata len = {}",
        serde_json::to_vec(end_tool_meta).unwrap().len()
    );
    assert_eq!(end_meta["pipeline_state_v1"]["truncated"], json!(true));
    assert_eq!(
        end_meta["parent_agent_path"].as_array().map(Vec::len),
        Some(6)
    );
}

/// The recorded steps as (kind, name, summary).
fn recorded_steps(
    recorder: &crate::protocol::run_steps::RunStepRecorder,
) -> Vec<(i32, String, Value)> {
    recorder
        .next_batch()
        .into_iter()
        .map(|step| {
            let summary = serde_json::from_str(&step.summary_json).expect("summary");
            (step.kind, step.name, summary)
        })
        .collect()
}

fn delegation_call(id: &str, tool: &str, call_id: &str) -> Event {
    event(
        id,
        1,
        false,
        true,
        vec![Part::FunctionCall {
            name: tool.to_owned(),
            args: json!({"task": "Resolve Olivia Lovelace"}),
            id: Some(call_id.to_owned()),
            thought_signature: None,
        }],
    )
}

/// The result of a delegation call, as the agent named `(invocation, author)`
/// receives it.
fn delegation_result(
    id: &str,
    (invocation_id, author): (&str, &str),
    second: u32,
    tool: &str,
    call_id: &str,
) -> Event {
    let mut result = Event::with_id(id, invocation_id);
    result.timestamp = timestamp(second);
    result.author = author.to_owned();
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                tool,
                json!({"response": "Olivia Lovelace"}),
            ),
            id: Some(call_id.to_owned()),
            annotations: None,
        }],
    });
    result
}

#[test]
fn every_step_names_its_agent_at_each_depth() {
    let recorder = crate::protocol::run_steps::RunStepRecorder::new("execution-1");
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        nested_application_catalog(),
    )
    .expect("projector");
    projector.attach_run_steps(std::sync::Arc::clone(&recorder));
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&delegation_call(
            "root-delegation",
            "elitea_agent_d1cb96ca83e55dc7b5dafb61",
            "root-call-1",
        ))
        .expect("root delegation");
    projector
        .project(&descendant_model_event(
            "nested-delegation",
            "child-invocation-1",
            "elitea_agent_d1cb96ca83e55dc7b5dafb61",
            2,
            vec![Part::FunctionCall {
                name: "elitea_agent_b2c8fe5fdfaa53682bc8de3e".to_owned(),
                args: json!({"task": "Resolve Olivia"}),
                id: Some("child-call-1".to_owned()),
                thought_signature: None,
            }],
            "invocation-1",
            "root-call-1",
        ))
        .expect("nested delegation");
    projector
        .project(&descendant_model_event(
            "leaf-answer",
            "child-invocation-2",
            "elitea_agent_b2c8fe5fdfaa53682bc8de3e",
            3,
            vec![Part::Text {
                text: "Olivia".to_owned(),
            }],
            "child-invocation-1",
            "child-call-1",
        ))
        .expect("leaf response");

    let steps = recorded_steps(&recorder);
    assert_eq!(steps.len(), 3, "{steps:?}");
    let root = &steps[0].2;
    assert_eq!(root["agent_depth"], 0);
    assert!(root.get("agent_name").is_none(), "{root}");
    assert!(root.get("parent_tool_call_id").is_none(), "{root}");
    for (step, depth, name, parent) in [
        (&steps[1].2, 1, "Full Name Resolver", "root-call-1"),
        (&steps[2].2, 2, "Name Resolver", "child-call-1"),
    ] {
        assert_eq!(step["agent_depth"], depth);
        assert_eq!(step["agent_name"], name);
        assert_eq!(step["parent_tool_call_id"], parent);
    }
}

#[test]
fn a_sub_agents_steps_name_the_delegation_step_that_started_it() {
    let recorder = crate::protocol::run_steps::RunStepRecorder::new("execution-1");
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        nested_application_catalog(),
    )
    .expect("projector");
    projector.attach_run_steps(std::sync::Arc::clone(&recorder));
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&delegation_call(
            "root-delegation",
            "elitea_agent_d1cb96ca83e55dc7b5dafb61",
            "root-call-1",
        ))
        .expect("root delegation");
    projector
        .project(&descendant_model_event(
            "child-answer",
            "child-invocation-1",
            "elitea_agent_d1cb96ca83e55dc7b5dafb61",
            2,
            vec![Part::Text {
                text: "Olivia Lovelace".to_owned(),
            }],
            "invocation-1",
            "root-call-1",
        ))
        .expect("child answer");
    let result = delegation_result(
        "delegation-result",
        ("invocation-1", "root-agent"),
        3,
        "elitea_agent_d1cb96ca83e55dc7b5dafb61",
        "root-call-1",
    );
    projector.project(&result).expect("delegation result");

    let steps = recorded_steps(&recorder);
    let delegation = steps
        .iter()
        .find(|step| {
            step.0 == crate::protocol::elitea::runtime::v1::RunStepKindV1::Delegation as i32
        })
        .expect("delegation step");
    assert_eq!(delegation.1, "Full Name Resolver");
    assert_eq!(delegation.2["agent_depth"], 0);
    let child = steps
        .iter()
        .find(|step| step.2["agent_depth"] == 1)
        .expect("child step");
    assert_eq!(child.2["parent_tool_call_id"], delegation.2["tool_call_id"]);
}

/// The id ADK gives the events of a model request sent at `sent`.
fn request_sent_id(sent: chrono::DateTime<Utc>) -> String {
    let nanos = sent.timestamp_nanos_opt().expect("fixture nanoseconds");
    format!("invocation-1_llm_{nanos}")
}

#[test]
fn a_model_turn_starts_when_its_request_is_sent() {
    let started = |id: &str| {
        let recorder = crate::protocol::run_steps::RunStepRecorder::new("execution-1");
        let mut projector =
            AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
                .expect("projector");
        projector.attach_run_steps(std::sync::Arc::clone(&recorder));
        projector.start(timestamp(0)).expect("start");
        let answer = vec![Part::Text {
            text: "Olivia".to_owned(),
        }];
        projector
            .project(&event(id, 9, false, true, answer))
            .expect("projected answer");
        recorder.next_batch()[0].started_at_unix_ms
    };
    let millis = |second| timestamp(second).timestamp_millis();
    assert_eq!(started(&request_sent_id(timestamp(7))), millis(7));
    // No request, not a time, or a clock that was set back.
    for id in [
        "replayed-answer".to_owned(),
        "invocation-1_llm_soon".to_owned(),
        "invocation-1_llm_0".to_owned(),
        request_sent_id(timestamp(11)),
    ] {
        assert_eq!(started(&id), millis(9), "{id}");
    }
}

/// The events of a run whose agent calls a sub-agent that calls another one.
fn nested_run_events() -> Vec<Event> {
    let answer = |text: &str| {
        vec![Part::Text {
            text: text.to_owned(),
        }]
    };
    let mut nested_result = delegation_result(
        "nested-result",
        (
            "child-invocation-1",
            "elitea_agent_d1cb96ca83e55dc7b5dafb61",
        ),
        4,
        "elitea_agent_b2c8fe5fdfaa53682bc8de3e",
        "child-call-1",
    );
    for (key, value) in [
        (DESCENDANT_CONTAINER_INVOCATION_KEY, "invocation-1"),
        (DESCENDANT_PARENT_CALL_KEY, "root-call-1"),
    ] {
        nested_result
            .provider_metadata
            .insert(key.to_owned(), value.to_owned());
    }
    vec![
        delegation_call(
            "root-delegation",
            "elitea_agent_d1cb96ca83e55dc7b5dafb61",
            "root-call-1",
        ),
        descendant_model_event(
            "nested-delegation",
            "child-invocation-1",
            "elitea_agent_d1cb96ca83e55dc7b5dafb61",
            2,
            vec![Part::FunctionCall {
                name: "elitea_agent_b2c8fe5fdfaa53682bc8de3e".to_owned(),
                args: json!({"task": "Resolve Olivia"}),
                id: Some("child-call-1".to_owned()),
                thought_signature: None,
            }],
            "invocation-1",
            "root-call-1",
        ),
        descendant_model_event(
            "leaf-answer",
            "child-invocation-2",
            "elitea_agent_b2c8fe5fdfaa53682bc8de3e",
            3,
            answer("Olivia"),
            "child-invocation-1",
            "child-call-1",
        ),
        nested_result,
        descendant_model_event(
            "child-answer",
            "child-invocation-1",
            "elitea_agent_d1cb96ca83e55dc7b5dafb61",
            5,
            answer("Olivia Lovelace"),
            "invocation-1",
            "root-call-1",
        ),
        delegation_result(
            "root-result",
            ("invocation-1", "root-agent"),
            6,
            "elitea_agent_d1cb96ca83e55dc7b5dafb61",
            "root-call-1",
        ),
        // Sent at second 7, and answered in one piece at second 9.
        event(
            &request_sent_id(timestamp(7)),
            9,
            false,
            true,
            answer("Olivia Lovelace"),
        ),
    ]
}

/// The recorded report of `libs/proto/contracts/run-step-agents-v1.json`. Main
/// reads the same file through its `ReportRunSteps` handler to the stored
/// evaluation result (`run_steps_evaluation_test.go`), so a key renamed on one
/// side fails a test.
#[test]
fn a_nested_run_reports_the_recorded_run_step_frame() {
    let recorder = crate::protocol::run_steps::RunStepRecorder::new("execution-1");
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        nested_application_catalog(),
    )
    .expect("projector");
    projector.attach_run_steps(std::sync::Arc::clone(&recorder));
    projector.start(timestamp(0)).expect("start");
    for event in nested_run_events() {
        projector.project(&event).expect("projected event");
    }

    let steps: Vec<Value> = recorder
        .next_batch()
        .into_iter()
        .map(|step| {
            let kind = crate::protocol::elitea::runtime::v1::RunStepKindV1::try_from(step.kind)
                .expect("step kind");
            json!({
                "kind": kind.as_str_name(),
                "name": step.name,
                "started_at_unix_ms": step.started_at_unix_ms,
                "ended_at_unix_ms": step.ended_at_unix_ms,
                "summary_json": step.summary_json,
            })
        })
        .collect();
    let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../libs/proto/contracts/run-step-agents-v1.json");
    let text = std::fs::read_to_string(&path).expect("the recorded frame is readable");
    let frame: Value = serde_json::from_str(&text).expect("the recorded frame is JSON");
    let steps = Value::Array(steps);
    assert_eq!(
        steps, frame["report"]["steps"],
        "the worker reports: {steps:#}"
    );
}

/// A request of thirty long tools that defers, and the control that holds
/// its plan.
fn deferred_control()
-> std::sync::Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl> {
    use elitea_agent_runtime::tool_deferral::{
        CALL_TOOL, DeferralSettings, READ_TOOLS, call_tool_parameters, defer_request,
        read_tools_parameters,
    };
    use elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl;
    let mut request = adk_rust::LlmRequest::new("m", vec![Content::new("user").with_text("hi")]);
    for n in 0..30 {
        let name = format!("tool_{n:02}");
        request.tools.insert(
            name.clone(),
            json!({"name": name, "description": format!("{name} {}", "word ".repeat(120)),
                   "parameters": {"type": "object", "properties": {"path": {"type": "string"}}}}),
        );
    }
    request.tools.insert(
        READ_TOOLS.to_owned(),
        json!({"name": READ_TOOLS, "description": "d", "parameters": read_tools_parameters()}),
    );
    request.tools.insert(
        CALL_TOOL.to_owned(),
        json!({"name": CALL_TOOL, "description": "d", "parameters": call_tool_parameters()}),
    );
    let control = ToolSurfaceControl::pending(DeferralSettings::default());
    let deferred = defer_request(
        request,
        &control.groups(),
        Some(128_000),
        &control.settings(),
    );
    assert!(deferred.plan.is_some(), "the request defers");
    control.record(deferred.plan);
    control
}

/// ADR-0073: a refused `call_tool` shows the tool that was asked for when it is
/// a tool of the request, with its own arguments and a "Not run" error. It has
/// no toolkit and is no failure of that tool. A name that is no tool of the
/// request gets plain words. Driven through the projector.
#[test]
fn a_refused_call_tool_is_shown_as_not_run_and_belongs_to_no_toolkit() {
    use elitea_agent_runtime::tool_deferral::CALL_TOOL;
    let control = deferred_control();

    let catalog = ToolkitAttributionCatalog::from_bindings(
        [("my_github", Some(ToolkitId::from_test_number(17)), "github")],
        [("my_github", "tool_04", "tool_04")],
    )
    .with_surface(control);
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector")
        .with_toolkit_attribution(catalog);
    projector.start(timestamp(0)).expect("start");
    let calls = event(
        "llm-tool",
        1,
        false,
        true,
        vec![
            Part::FunctionCall {
                name: CALL_TOOL.to_owned(),
                args: json!({"name": "tool_04", "arguments": {"path": "a", "count": true}}),
                id: Some("call-1".to_owned()),
                thought_signature: None,
            },
            Part::FunctionCall {
                name: CALL_TOOL.to_owned(),
                args: json!({"name": "ghost_tool", "arguments": {}}),
                id: Some("call-2".to_owned()),
                thought_signature: None,
            },
        ],
    );
    let starts: Vec<Value> = projector
        .project(&calls)
        .expect("start")
        .into_iter()
        .map(|event| current(&event))
        .filter(|event| event["type"] == "agent_tool_start")
        .collect();
    assert_eq!(starts.len(), 2);
    let known = &starts[0]["response_metadata"];
    assert_eq!(known["tool_name"], "tool_04");
    assert_eq!(known["tool_inputs"], json!({"path": "a", "count": true}));
    assert!(known["tool_meta"]["metadata"].get("toolkit_name").is_none());
    assert!(known["metadata"].get("toolkit_name").is_none());
    let unknown = &starts[1]["response_metadata"];
    assert_eq!(unknown["tool_name"], "A tool that does not exist");
    assert!(unknown["metadata"].get("toolkit_name").is_none());

    let mut result = Event::with_id("tool-result", "invocation-1");
    result.timestamp = timestamp(2);
    result.author = "root-agent".to_owned();
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                CALL_TOOL,
                json!({"error": "the arguments do not fit tool_04: count must be of type integer"}),
            ),
            id: Some("call-1".to_owned()),
            annotations: None,
        }],
    });
    let ended: Vec<Value> = projector
        .project(&result)
        .expect("result")
        .into_iter()
        .map(|event| current(&event))
        .collect();
    assert_eq!(ended[0]["type"], "agent_tool_error");
    assert_eq!(ended[0]["response_metadata"]["tool_name"], "tool_04");
    assert!(
        ended[0]["response_metadata"]["error"]
            .as_str()
            .is_some_and(|text| text.starts_with("Not run.")),
        "{}",
        ended[0]
    );
    assert!(
        ended[0]["response_metadata"]["metadata"]
            .get("toolkit_name")
            .is_none()
    );
}

/// The names of the two tools and their cards stay as they were.
#[test]
fn the_cards_of_the_two_tools_keep_their_names() {
    use super::events::{deferral_card_arguments, deferral_card_name};
    assert_eq!(
        deferral_card_name("read_tools", &json!({"names": ["a"]}), &|_| true).as_deref(),
        Some("Read tool definitions")
    );
    assert_eq!(
        deferral_card_name("create_issue", &json!({}), &|_| true),
        None
    );
    assert_eq!(
        deferral_card_arguments("call_tool", json!({"name": "x", "arguments": {"a": 1}})),
        json!({"a": 1})
    );
}

#[test]
fn root_fanout_parked_emits_single_interrupt_without_parent_path_or_hitl_interrupts() {
    use super::application_tools::{
        ROOT_FANOUT_PARK_METADATA_KEY, RootFanoutParkReceipt, RootFanoutToolRoute,
    };
    use super::events::ApplicationToolGuardCatalogs;

    let mut apps = ApplicationToolPresentationCatalog::default();
    apps.insert_runtime(
        "elitea_agent_000000000000000000000031".to_owned(),
        "Fanout Pipeline".to_owned(),
        "pipeline".to_owned(),
        "pipeline".to_owned(),
        ApplicationToolPresentationCatalog::default(),
        ApplicationToolGuardCatalogs::default().with_fanout(true),
    )
    .expect("insert pipeline");
    assert!(apps.has_fanout_descendant());

    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        apps,
    )
    .expect("projector");
    projector.start(timestamp(0)).expect("start");
    projector
        .project(&delegation_call(
            "root-fanout-call",
            "elitea_agent_000000000000000000000031",
            "call-fanout-1",
        ))
        .expect("root call");

    let receipt = RootFanoutParkReceipt {
        schema: ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
        parked_execution_id: "a".repeat(32),
        parked_generation: 2,
        routes: vec![RootFanoutToolRoute {
            application_call_id: "call-fanout-1".to_owned(),
            container_invocation_id: "invocation-1".to_owned(),
            parent_call_id: "call-fanout-1".to_owned(),
            branch: "root".to_owned(),
            thread_id: "conv/pt1:abc".to_owned(),
            interrupt_id: "int-1".to_owned(),
        }],
        fanout_parked_v1: json!({
            "schema": super::graph::FANOUT_PARKED_SCHEMA,
            "decision_revision_seen": 3,
            "pending": [{"interrupt_key": "k".repeat(64), "interrupt_id": "int-1"}],
        }),
    };
    let mut park_event = Event::with_id("park-1", "invocation-1");
    park_event.branch = super::events::APPLICATION_BRANCH_ROOT.to_owned();
    park_event.timestamp = timestamp(1);
    park_event.provider_metadata.insert(
        ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
        serde_json::to_string(&receipt).expect("encode park receipt"),
    );
    let projected: Vec<_> = projector
        .project(&park_event)
        .expect("project park")
        .into_iter()
        .collect();
    assert_eq!(projected.len(), 1);
    let frame = &projected[0];
    assert_eq!(frame.r#type, "agent_hitl_interrupt");
    let metadata: Value =
        serde_json::from_slice(&frame.response_metadata).expect("decode response metadata");
    assert!(metadata.get("fanout_parked_v1").is_some(), "{metadata}");
    assert!(metadata.get("hitl_interrupts").is_none(), "{metadata}");
    assert!(metadata.get("parent_agent_path").is_none(), "{metadata}");
    assert_eq!(metadata["fanout_parked_v1"]["decision_revision_seen"], 3);

    // Mismatched active tool ID fails closed.
    let mut bad_apps = ApplicationToolPresentationCatalog::default();
    bad_apps
        .insert_runtime(
            "elitea_agent_000000000000000000000031".to_owned(),
            "Fanout Pipeline".to_owned(),
            "pipeline".to_owned(),
            "pipeline".to_owned(),
            ApplicationToolPresentationCatalog::default(),
            ApplicationToolGuardCatalogs::default().with_fanout(true),
        )
        .expect("insert");
    let mut bad_projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        bad_apps,
    )
    .expect("projector");
    bad_projector.start(timestamp(0)).expect("start");
    bad_projector
        .project(&delegation_call(
            "root-fanout-call",
            "elitea_agent_000000000000000000000031",
            "different-call-id",
        ))
        .expect("call");
    let Err(err) = bad_projector.project(&park_event) else {
        panic!("mismatched active tool ID must fail closed");
    };
    assert_eq!(err.code(), AgentEventProjectionErrorCode::InvalidState);
}

fn fanout_park_projector() -> AgentEventProjector {
    use super::events::ApplicationToolGuardCatalogs;
    let mut apps = ApplicationToolPresentationCatalog::default();
    apps.insert_runtime(
        "elitea_agent_000000000000000000000031".to_owned(),
        "Fanout Pipeline".to_owned(),
        "pipeline".to_owned(),
        "pipeline".to_owned(),
        ApplicationToolPresentationCatalog::default(),
        ApplicationToolGuardCatalogs::default().with_fanout(true),
    )
    .expect("insert pipeline");
    apps.insert_runtime(
        "elitea_agent_000000000000000000000032".to_owned(),
        "Saved Helper".to_owned(),
        "agent".to_owned(),
        "gpt-5".to_owned(),
        ApplicationToolPresentationCatalog::default(),
        ApplicationToolGuardCatalogs::default(),
    )
    .expect("insert helper");
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        super::sensitive_tools::SensitiveToolCatalog::default(),
        apps,
    )
    .expect("projector");
    projector.start(timestamp(0)).expect("start");
    projector
}

fn fanout_park_event(
    receipt: &super::application_tools::RootFanoutParkReceipt,
    branch: &str,
    with_content: bool,
) -> Event {
    let mut park_event = Event::with_id("park-mixed", "invocation-1");
    park_event.branch = branch.to_owned();
    park_event.timestamp = timestamp(2);
    if with_content {
        park_event.llm_response.content = Some(Content::new("model").with_text("forged"));
    }
    park_event.provider_metadata.insert(
        super::application_tools::ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
        serde_json::to_string(receipt).expect("encode receipt"),
    );
    park_event
}

fn sample_fanout_park_receipt() -> super::application_tools::RootFanoutParkReceipt {
    use super::application_tools::{
        ROOT_FANOUT_PARK_METADATA_KEY, RootFanoutParkReceipt, RootFanoutToolRoute,
    };
    RootFanoutParkReceipt {
        schema: ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
        parked_execution_id: "a".repeat(32),
        parked_generation: 2,
        routes: vec![RootFanoutToolRoute {
            application_call_id: "call-fanout-1".to_owned(),
            container_invocation_id: "invocation-1".to_owned(),
            parent_call_id: "call-fanout-1".to_owned(),
            branch: format!("{}.application_1", super::events::APPLICATION_BRANCH_ROOT),
            thread_id: "conv/pt1:abc".to_owned(),
            interrupt_id: "int-1".to_owned(),
        }],
        fanout_parked_v1: json!({
            "schema": super::graph::FANOUT_PARKED_SCHEMA,
            "decision_revision_seen": 3,
            "pending": [{"interrupt_key": "k".repeat(64), "interrupt_id": "int-1"}],
        }),
    }
}

#[test]
fn project_root_fanout_parked_accepts_mixed_turn_and_rejects_mismatched_receipts() {
    let receipt = sample_fanout_park_receipt();
    let root = super::events::APPLICATION_BRANCH_ROOT;
    let mixed_calls = event(
        "mixed-call-1",
        1,
        false,
        false,
        vec![
            Part::FunctionCall {
                name: "elitea_agent_000000000000000000000031".to_owned(),
                args: json!({"task": "run"}),
                id: Some("call-fanout-1".to_owned()),
                thought_signature: None,
            },
            Part::FunctionCall {
                name: "regular_tool".to_owned(),
                args: json!({"q": "x"}),
                id: Some("call-reg-2".to_owned()),
                thought_signature: None,
            },
        ],
    );
    let mut mixed_reg = fanout_park_projector();
    mixed_reg.project(&mixed_calls).expect("mixed calls");
    assert_eq!(
        mixed_reg
            .project(&fanout_park_event(&receipt, root, false))
            .expect("mixed regular turn must project")
            .into_iter()
            .count(),
        1
    );

    let mut mixed_app = fanout_park_projector();
    mixed_app
        .project(&event(
            "mixed-call-2",
            1,
            false,
            false,
            vec![
                Part::FunctionCall {
                    name: "elitea_agent_000000000000000000000031".to_owned(),
                    args: json!({"task": "run"}),
                    id: Some("call-fanout-1".to_owned()),
                    thought_signature: None,
                },
                Part::FunctionCall {
                    name: "elitea_agent_000000000000000000000032".to_owned(),
                    args: json!({"task": "follow"}),
                    id: Some("call-app-2".to_owned()),
                    thought_signature: None,
                },
            ],
        ))
        .expect("mixed app calls");
    assert_eq!(
        mixed_app
            .project(&fanout_park_event(&receipt, root, false))
            .expect("mixed app turn must project")
            .into_iter()
            .count(),
        1
    );

    let mut mismatched_pending = receipt.clone();
    mismatched_pending.fanout_parked_v1["pending"][0]["interrupt_id"] = json!("int-other");
    let mut dup_pending = receipt.clone();
    dup_pending.fanout_parked_v1["pending"] = json!([
        {"interrupt_key": "1".repeat(64), "interrupt_id": "int-1"},
        {"interrupt_key": "2".repeat(64), "interrupt_id": "int-1"}
    ]);
    let mut non_app_route = receipt.clone();
    non_app_route.routes[0].application_call_id = "call-reg-2".to_owned();
    for (bad, branch, with_content) in [
        (&mismatched_pending, root, false),
        (&dup_pending, root, false),
        (&non_app_route, root, false),
        (&receipt, "non-root-branch", false),
        (&receipt, root, true),
    ] {
        let mut p = fanout_park_projector();
        p.project(&mixed_calls).expect("calls");
        assert_eq!(
            projection_error(p.project(&fanout_park_event(bad, branch, with_content))).code(),
            AgentEventProjectionErrorCode::InvalidState
        );
    }
}

/// An event that fails after its text was merged leaves the turn as it was:
/// the incomplete output shows what was projected, not the text of the event
/// that was refused.
#[test]
fn a_model_event_that_fails_leaves_the_turn_text_as_it_was() {
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
    projector.start(timestamp(0)).unwrap();
    projector
        .project(&event(
            "turn",
            1,
            true,
            false,
            vec![Part::Text {
                text: "Hello".into(),
            }],
        ))
        .unwrap();
    // The closing event carries more text and a pipeline node that is not a
    // valid identity, so its step cannot be projected.
    let mut closing = event(
        "turn",
        2,
        false,
        true,
        vec![Part::Text {
            text: ", world".into(),
        }],
    );
    closing.provider_metadata.insert(
        crate::agents::graph::PIPELINE_NODE_METADATA_KEY.into(),
        "not a node!".into(),
    );
    assert_eq!(
        projection_error(projector.project(&closing)).code(),
        AgentEventProjectionErrorCode::InvalidState
    );
    let frames: Vec<_> = projector
        .preserve_incomplete_output(timestamp(3))
        .unwrap()
        .into_iter()
        .map(|e| current(&e))
        .collect();
    let step = &frames[0]["response_metadata"]["thinking_steps"][0];
    assert_eq!(step["text"], "Hello");
}
