use std::collections::HashMap;
use std::sync::Arc;

use adk_rust::graph::interrupt::INTERRUPT_METADATA_KEY;
use adk_rust::graph::{Checkpointer, MemoryCheckpointer};
use adk_rust::runner::Runner;
use adk_rust::session::{CreateRequest, GetRequest, InMemorySessionService, SessionService};
use adk_rust::{Content, Event, Part, SessionId, UserId};
use serde_json::{Map, json};

use super::agent::EliteaGraphAgent;
use super::compiler::{
    PipelineDefinition, PipelineResultPolicy, append_or_clear_list, merge_or_clear_object,
    select_pipeline_result,
};
use super::resume::{PipelineHitlDecision, PipelineResumeErrorCode};
use crate::agents::events::pipeline_hitl_event_binding;
use crate::agents::request::{AgentExecutionPayload, NextInputSuggestionPolicy, UserInput};
use crate::agents::runtime::NativeAgentInvocation;

const APP: &str = "elitea";
const ROOT: &str = "pipeline-root";
const USER: &str = "user-1";
const THREAD: &str = "pipeline-thread-1";

const PIPELINE: &str = r"
state:
  answer: string
entry_point: review
nodes:
  - id: review
    type: hitl
    input: [messages]
    user_message:
      type: fixed
      value: Review the draft.
    routes:
      approve: publish
      reject: END
      edit: publish
    edit_state_key: answer
  - id: publish
    type: hitl
    user_message:
      type: fixed
      value: Publish the approved draft?
    routes:
      approve: END
      reject: END
";

#[test]
fn whole_pipeline_yaml_is_bounded_strict_and_digest_stable() {
    let definition = PipelineDefinition::from_yaml(PIPELINE).expect("pipeline definition");
    assert_eq!(definition.entry_point(), "review");
    assert_eq!(definition.node_count(), 2);
    assert!(definition.definition_digest().iter().any(|byte| *byte != 0));

    let equivalent = PIPELINE.replace("answer: string", "answer:\n    type: string");
    assert_eq!(
        PipelineDefinition::from_yaml(&equivalent)
            .expect("equivalent state syntax")
            .definition_digest(),
        definition.definition_digest()
    );

    let declaration_order_changes_fallback = PIPELINE.replace(
        "state:\n  answer: string",
        "state:\n  later: string\n  answer: string",
    );
    let reversed_declaration_order = PIPELINE.replace(
        "state:\n  answer: string",
        "state:\n  answer: string\n  later: string",
    );
    assert_ne!(
        PipelineDefinition::from_yaml(&declaration_order_changes_fallback)
            .expect("ordered state")
            .definition_digest(),
        PipelineDefinition::from_yaml(&reversed_declaration_order)
            .expect("reordered state")
            .definition_digest()
    );

    for (yaml, code) in [
        (
            "entry_point: missing\nnodes:\n  - id: review\n    type: hitl\n    routes:\n      approve: END\n",
            "graph.pipeline.invalid_configuration",
        ),
        (
            "entry_point: review\ninterrupt_before: [absent]\nnodes:\n  - id: review\n    type: hitl\n    routes:\n      approve: END\n",
            "graph.pipeline.invalid_configuration",
        ),
        (
            "entry_point: review\nnodes:\n  - id: review\n    type: hitl\n    routes:\n      approve: absent\n",
            "graph.pipeline.invalid_configuration",
        ),
        (
            "state:\n  context_info: dict\nentry_point: review\nnodes:\n  - id: review\n    type: hitl\n    routes:\n      approve: END\n",
            "graph.pipeline.invalid_configuration",
        ),
        (
            "entry_point: review\nunknown: true\nnodes:\n  - id: review\n    type: hitl\n    routes:\n      approve: END\n",
            "graph.pipeline.malformed_yaml",
        ),
    ] {
        let Err(error) = PipelineDefinition::from_yaml(yaml) else {
            panic!("invalid pipeline was accepted");
        };
        assert_eq!(error.code(), code);
    }

    let oversized = "x".repeat(512 * 1024 + 1);
    let Err(error) = PipelineDefinition::from_yaml(&oversized) else {
        panic!("oversized pipeline was accepted");
    };
    assert_eq!(error.code(), "graph.pipeline.yaml_bytes_exceeded");
}

#[test]
fn legacy_ui_graph_identifiers_are_normalized_without_rewriting_storage() {
    let legacy = r"
entry_point: Agent 1
nodes:
  - id: Agent 1
    type: agent
    input: [input]
    input_mapping:
      task:
        type: variable
        value: input
    output: [messages]
    tool: Full Name Resolver
    transition: END
";
    let canonical = legacy.replace("Agent 1", "Agent1");
    let legacy = PipelineDefinition::from_yaml(legacy).expect("legacy UI pipeline");
    let canonical = PipelineDefinition::from_yaml(&canonical).expect("canonical pipeline");

    assert_eq!(legacy.entry_point(), "Agent1");
    assert_eq!(legacy.definition_digest(), canonical.definition_digest());

    let collision = r"
entry_point: Agent 1
nodes:
  - id: Agent 1
    type: state_modifier
    transition: END
  - id: Agent1
    type: state_modifier
    transition: END
";
    let Err(error) = PipelineDefinition::from_yaml(collision) else {
        panic!("normalized node identifier collision must be rejected");
    };
    assert_eq!(error.code(), "graph.pipeline.invalid_configuration");
}

#[tokio::test]
async fn active_state_modifier_yaml_runs_natively_and_surfaces_terminal_output() {
    let definition = PipelineDefinition::from_yaml(
        r#"
state:
  input:
    type: str
  messages:
    type: list
  prefix:
    type: str
    value: Hello
  final_text:
    type: str
    value: ""
entry_point: transform
nodes:
  - id: transform
    type: state_modifier
    template: "{{ prefix }}, {{ input }}"
    input: [prefix, input]
    output: [final_text]
    variables_to_clean: [prefix]
    transition: END
"#,
    )
    .expect("UI-compatible state modifier pipeline");
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: APP.to_owned(),
            user_id: USER.to_owned(),
            session_id: Some(THREAD.to_owned()),
            state: HashMap::new(),
        })
        .await
        .expect("pipeline session");
    let graph = definition
        .compile(ROOT, Arc::new(MemoryCheckpointer::new()), None)
        .expect("state modifier graph");
    let events = run_graph(graph, sessions, "world").await;
    let [event] = events.as_slice() else {
        panic!("state modifier graph emitted an unexpected event count");
    };
    let Some(content) = event.content() else {
        panic!("terminal state modifier result had no content");
    };
    assert!(matches!(
        content.parts.as_slice(),
        [Part::Text { text }] if text == "Hello, world"
    ));
}

#[tokio::test]
async fn messages_use_the_adk_append_reducer_and_surface_the_last_nonempty_ai_message() {
    let definition = PipelineDefinition::from_yaml(
        r#"
state:
  messages:
    type: list
entry_point: first
nodes:
  - id: first
    type: state_modifier
    template: '[{"role":"assistant","content":"first answer"}]'
    output: [messages]
    transition: second
  - id: second
    type: state_modifier
    template: '[{"role":"assistant","content":""}]'
    output: [messages]
    transition: END
"#,
    )
    .expect("message-producing pipeline");
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: APP.to_owned(),
            user_id: USER.to_owned(),
            session_id: Some(THREAD.to_owned()),
            state: HashMap::new(),
        })
        .await
        .expect("pipeline session");
    let graph = definition
        .compile(ROOT, Arc::new(MemoryCheckpointer::new()), None)
        .expect("message graph");

    let events = run_graph(graph, sessions, "question").await;
    let [event] = events.as_slice() else {
        panic!("message graph emitted an unexpected event count");
    };
    let Some(content) = event.content() else {
        panic!("message graph result had no content");
    };
    assert!(matches!(
        content.parts.as_slice(),
        [Part::Text { text }] if text == "first answer"
    ));
}

#[tokio::test]
async fn zero_llm_pipeline_falls_back_to_the_last_declared_public_state_value() {
    let definition = PipelineDefinition::from_yaml(
        r#"
state:
  z_first:
    type: str
    value: first
  a_last:
    type: str
    value: last
entry_point: finish
nodes:
  - id: finish
    type: state_modifier
    template: ""
    transition: END
"#,
    )
    .expect("zero-LLM data pipeline");
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: APP.to_owned(),
            user_id: USER.to_owned(),
            session_id: Some(THREAD.to_owned()),
            state: HashMap::new(),
        })
        .await
        .expect("pipeline session");
    let graph = definition
        .compile(ROOT, Arc::new(MemoryCheckpointer::new()), None)
        .expect("zero-LLM graph");

    let events = run_graph(graph, sessions, "ignored").await;
    let [event] = events.as_slice() else {
        panic!("zero-LLM graph emitted an unexpected event count");
    };
    let Some(content) = event.content() else {
        panic!("zero-LLM graph result had no content");
    };
    assert!(matches!(
        content.parts.as_slice(),
        [Part::Text { text }] if text == "last"
    ));
}

#[test]
fn result_policy_prefers_terminal_data_then_ai_messages_then_declared_state() {
    let policy = PipelineResultPolicy {
        terminal_data_keys: vec!["terminal_a".to_owned(), "terminal_b".to_owned()],
        fallback_data_keys: vec!["z_first".to_owned(), "a_last".to_owned()],
    };
    let mut state = HashMap::from([
        ("terminal_a".to_owned(), json!("first terminal")),
        ("terminal_b".to_owned(), json!("last terminal")),
        ("z_first".to_owned(), json!("first declared")),
        ("a_last".to_owned(), json!("last declared")),
        (
            "messages".to_owned(),
            json!([
                {"role": "user", "content": "do not surface me"},
                {"role": "assistant", "content": [{"type": "text", "text": "model answer"}]},
                {"role": "assistant", "content": [{"type": "thinking", "thinking": "private"}]}
            ]),
        ),
        ("context_info".to_owned(), json!({"private": true})),
    ]);

    assert_eq!(
        select_pipeline_result(&state, &policy).as_deref(),
        Some("last terminal")
    );
    state.insert("terminal_a".to_owned(), json!(""));
    state.insert("terminal_b".to_owned(), json!(""));
    assert_eq!(
        select_pipeline_result(&state, &policy).as_deref(),
        Some("model answer")
    );
    state.insert("messages".to_owned(), json!([]));
    assert_eq!(
        select_pipeline_result(&state, &policy).as_deref(),
        Some("last declared")
    );
}

/// An untouched empty default is not an answer; a traced empty write is.
#[test]
fn static_fallback_skips_empty_collections_but_a_traced_empty_write_shows() {
    let policy = PipelineResultPolicy {
        terminal_data_keys: vec!["rows".to_owned()],
        fallback_data_keys: vec!["summary".to_owned()],
    };
    let mut state = HashMap::from([
        ("rows".to_owned(), json!([])),
        ("summary".to_owned(), json!({})),
        (
            "messages".to_owned(),
            json!([{"role": "assistant", "content": "model answer"}]),
        ),
    ]);
    assert_eq!(
        select_pipeline_result(&state, &policy).as_deref(),
        Some("model answer")
    );
    state.insert("messages".to_owned(), json!([]));
    assert_eq!(select_pipeline_result(&state, &policy), None);
    state.insert(
        super::pipeline_result::PIPELINE_RESULT_TRACE_STATE_KEY.to_owned(),
        json!({"node": "join", "keys": ["rows"], "messages": false}),
    );
    assert_eq!(
        select_pipeline_result(&state, &policy).as_deref(),
        Some("```json\n[]\n```")
    );
}

#[test]
fn the_runtime_trace_selects_the_last_writer_before_the_static_chain() {
    let policy = PipelineResultPolicy {
        terminal_data_keys: vec!["terminal".to_owned()],
        fallback_data_keys: vec!["declared".to_owned()],
    };
    let trace_key = super::pipeline_result::PIPELINE_RESULT_TRACE_STATE_KEY.to_owned();
    let mut state = HashMap::from([
        ("terminal".to_owned(), json!("static terminal")),
        ("declared".to_owned(), json!("declared value")),
        ("ran".to_owned(), json!(["x", "y"])),
        (
            "messages".to_owned(),
            json!([{"role": "assistant", "content": "model answer"}]),
        ),
        (
            trace_key.clone(),
            json!({"node": "writer", "keys": ["ran"], "messages": false}),
        ),
    ]);
    assert_eq!(
        select_pipeline_result(&state, &policy).as_deref(),
        Some("```json\n[\n  \"x\",\n  \"y\"\n]\n```")
    );

    // A traced message writer selects the last assistant message.
    state.insert(
        trace_key.clone(),
        json!({"node": "llm", "keys": [], "messages": true}),
    );
    assert_eq!(
        select_pipeline_result(&state, &policy).as_deref(),
        Some("model answer")
    );

    // The trace is authoritative: a blank traced value never surfaces a
    // static value that the last writer did not produce.
    state.insert("ran".to_owned(), json!(""));
    state.insert(
        trace_key.clone(),
        json!({"node": "writer", "keys": ["ran"], "messages": false}),
    );
    assert_eq!(select_pipeline_result(&state, &policy), None);
    state.insert(
        "messages".to_owned(),
        json!([{"role": "assistant", "content": [{"type": "thinking", "thinking": "x"}]}]),
    );
    state.insert(
        trace_key.clone(),
        json!({"node": "llm", "keys": [], "messages": true}),
    );
    assert_eq!(select_pipeline_result(&state, &policy), None);
    state.insert(
        trace_key.clone(),
        json!({"node": "writer", "keys": ["ran"], "messages": false}),
    );

    // An oversized value is truncated with a notice, never dropped.
    state.insert("ran".to_owned(), json!("a".repeat(600 * 1024)));
    let Some(text) = select_pipeline_result(&state, &policy) else {
        panic!("an oversized result was dropped");
    };
    assert!(text.len() <= 512 * 1024);
    assert!(text.starts_with("aaaa"));
    assert!(text.ends_with(&format!(
        "of {} bytes. The full value is in the run state.",
        600 * 1024
    )));
}

#[test]
fn blocked_pipeline_answers_with_its_stop_message_not_unwritten_outputs() {
    let policy = PipelineResultPolicy {
        terminal_data_keys: vec!["echoed".to_owned()],
        fallback_data_keys: vec!["echoed".to_owned(), "reversed".to_owned()],
    };
    // A downstream terminal node never ran, so its dict output keeps its `{}` default.
    let mut state = HashMap::from([
        ("echoed".to_owned(), json!({})),
        ("reversed".to_owned(), json!(null)),
        (
            "_pipeline_blocked".to_owned(),
            json!("**Pipeline stopped** — the action was **blocked** by user."),
        ),
        (
            "messages".to_owned(),
            json!([{"role": "assistant", "content": "**Pipeline stopped** — the action was **blocked** by user."}]),
        ),
    ]);
    assert_eq!(
        select_pipeline_result(&state, &policy).as_deref(),
        Some("**Pipeline stopped** — the action was **blocked** by user.")
    );

    // An unset or blank marker leaves the normal order untouched.
    for unset in [json!(null), json!("")] {
        state.insert("_pipeline_blocked".to_owned(), unset);
        state.insert("echoed".to_owned(), json!({"output": "done"}));
        assert_eq!(
            select_pipeline_result(&state, &policy).as_deref(),
            Some("```json\n{\n  \"output\": \"done\"\n}\n```")
        );
    }
}

#[test]
fn runtime_owned_custom_reducers_append_merge_and_clear() {
    assert_eq!(
        append_or_clear_list(json!([{"id": 1}]), json!([{"id": 2}])),
        json!([{"id": 1}, {"id": 2}])
    );
    assert_eq!(
        append_or_clear_list(json!([1]), serde_json::Value::Null),
        json!([])
    );
    assert_eq!(
        merge_or_clear_object(json!({"a": 1}), json!({"b": 2})),
        json!({"a": 1, "b": 2})
    );
    assert_eq!(
        merge_or_clear_object(json!({"a": 1}), serde_json::Value::Null),
        json!({})
    );
}

#[tokio::test]
async fn stored_pipeline_pauses_and_resumes_twice_through_runner_session_and_checkpoint() {
    let definition = PipelineDefinition::from_yaml(PIPELINE).expect("pipeline definition");
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: APP.to_owned(),
            user_id: USER.to_owned(),
            session_id: Some(THREAD.to_owned()),
            state: HashMap::new(),
        })
        .await
        .expect("pipeline session");

    let first = definition
        .compile(ROOT, checkpointer.clone(), None)
        .expect("first graph");
    let first_events = run_graph(first, sessions.clone(), "draft").await;
    assert_eq!(first_events.len(), 1);
    let first_binding = pipeline_hitl_event_binding(&first_events[0], ROOT, THREAD)
        .expect("first public interrupt identity");
    assert_eq!(first_binding.node_name(), "review");
    let first_interrupt_id = first_binding.interrupt_id().to_owned();

    let first_session = get_session(sessions.as_ref()).await;
    let first_resume =
        PipelineHitlDecision::from_payload(&resume_payload(&first_interrupt_id, "approve", ""))
            .expect("approved decision")
            .resolve(first_session.as_ref(), checkpointer.as_ref(), ROOT, THREAD)
            .await
            .expect("checkpoint-bound first resume");

    let second = definition
        .compile(ROOT, checkpointer.clone(), Some(first_resume))
        .expect("second graph");
    let second_events = run_graph(second, sessions.clone(), "continue").await;
    assert_eq!(second_events.len(), 1);
    let second_binding = pipeline_hitl_event_binding(&second_events[0], ROOT, THREAD)
        .expect("second public interrupt identity");
    assert_eq!(second_binding.node_name(), "publish");
    assert_ne!(second_binding.interrupt_id(), first_interrupt_id);
    let second_interrupt_id = second_binding.interrupt_id().to_owned();

    let second_session = get_session(sessions.as_ref()).await;
    let final_resume =
        PipelineHitlDecision::from_payload(&resume_payload(&second_interrupt_id, "approve", ""))
            .expect("final approved decision")
            .resolve(second_session.as_ref(), checkpointer.as_ref(), ROOT, THREAD)
            .await
            .expect("checkpoint-bound final resume");
    let final_graph = definition
        .compile(ROOT, checkpointer.clone(), Some(final_resume))
        .expect("final graph");
    let final_events = run_graph(final_graph, sessions.clone(), "continue").await;
    assert_eq!(final_events.len(), 1);
    assert!(
        !final_events[0]
            .provider_metadata
            .contains_key(INTERRUPT_METADATA_KEY)
    );

    assert_eq!(
        final_events[0]
            .provider_metadata
            .get(super::PIPELINE_REUSED_RESULT_METADATA_KEY,)
            .map(String::as_str),
        Some("v1")
    );
    assert!(
        !second_events[0]
            .provider_metadata
            .contains_key(super::PIPELINE_REUSED_RESULT_METADATA_KEY,)
    );

    let completed_session = get_session(sessions.as_ref()).await;
    let replay =
        PipelineHitlDecision::from_payload(&resume_payload(&second_interrupt_id, "approve", ""))
            .expect("same browser decision")
            .resolve(
                completed_session.as_ref(),
                checkpointer.as_ref(),
                ROOT,
                THREAD,
            )
            .await;
    let Err(replay) = replay else {
        panic!("completed interrupt was accepted twice");
    };
    assert_eq!(replay.code(), PipelineResumeErrorCode::StaleDecision);
}

#[tokio::test]
async fn stale_identity_is_rejected_and_block_with_comment_uses_the_reject_route() {
    let definition = PipelineDefinition::from_yaml(PIPELINE).expect("pipeline definition");
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: APP.to_owned(),
            user_id: USER.to_owned(),
            session_id: Some(THREAD.to_owned()),
            state: HashMap::new(),
        })
        .await
        .expect("pipeline session");
    let graph = definition
        .compile(ROOT, checkpointer.clone(), None)
        .expect("pipeline graph");
    let events = run_graph(graph, sessions.clone(), "draft").await;
    let binding = pipeline_hitl_event_binding(&events[0], ROOT, THREAD).expect("interrupt binding");
    let checkpoint_before = checkpointer
        .load(THREAD)
        .await
        .expect("checkpoint read")
        .expect("pause checkpoint");
    let session = get_session(sessions.as_ref()).await;

    let wrong_identity =
        PipelineHitlDecision::from_payload(&resume_payload("hitl_g1:wrong", "approve", ""))
            .expect("bounded wrong identity")
            .resolve(session.as_ref(), checkpointer.as_ref(), ROOT, THREAD)
            .await;
    let Err(wrong_identity) = wrong_identity else {
        panic!("wrong interrupt identity was accepted");
    };
    assert_eq!(
        wrong_identity.code(),
        PipelineResumeErrorCode::StaleDecision
    );

    let blocked = PipelineHitlDecision::from_payload(&resume_payload(
        binding.interrupt_id(),
        "block_with_comment",
        "stop here",
    ))
    .expect("bounded block decision")
    .resolve(session.as_ref(), checkpointer.as_ref(), ROOT, THREAD)
    .await
    .expect("block with comment is the authorized reject route");
    drop(blocked);

    let checkpoint_after = checkpointer
        .load(THREAD)
        .await
        .expect("checkpoint reread")
        .expect("same pause checkpoint");
    assert_eq!(
        checkpoint_after.checkpoint_id,
        checkpoint_before.checkpoint_id
    );
    assert_eq!(checkpoint_after.state, checkpoint_before.state);
}

async fn run_graph(
    graph: adk_rust::graph::GraphAgent,
    sessions: Arc<InMemorySessionService>,
    input: &str,
) -> Vec<Event> {
    let session_service: Arc<dyn SessionService> = sessions;
    let runner = Runner::builder()
        .app_name(APP)
        .agent(Arc::new(EliteaGraphAgent::new(graph)))
        .session_service(session_service)
        .build()
        .expect("pipeline runner");
    let invocation = NativeAgentInvocation::new(
        runner,
        UserId::new(USER).expect("fixture user"),
        SessionId::new(THREAD).expect("fixture session"),
        Content::new("user").with_text(input),
    );
    let mut running = invocation.start().expect("pipeline invocation");
    let mut events = Vec::new();
    loop {
        match running.next_event().await {
            Ok(Some(event)) => events.push(event),
            Ok(None) => break,
            Err(error) => panic!("pipeline event failed: {error}"),
        }
    }
    events
}

async fn get_session(sessions: &InMemorySessionService) -> Box<dyn adk_rust::session::Session> {
    sessions
        .get(GetRequest {
            app_name: APP.to_owned(),
            user_id: USER.to_owned(),
            session_id: THREAD.to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("persisted pipeline session")
}

fn resume_payload(interrupt_id: &str, action: &str, value: &str) -> AgentExecutionPayload {
    AgentExecutionPayload {
        llm: Map::new(),
        chat_history: Vec::new(),
        user_input: UserInput::Text("continue".to_owned()),
        thread_id: Some(THREAD.to_owned()),
        checkpoint_id: None,
        debug: false,
        tools: Vec::new(),
        application: Map::new(),
        internal_tools: Vec::new(),
        steps_limit: None,
        mcp_tokens: Map::new(),
        ignored_mcp_servers: Vec::new(),
        user_declined_mcp_servers: Vec::new(),
        should_continue: true,
        hitl_resume: true,
        hitl_action: Some(action.to_owned()),
        hitl_value: Some(value.to_owned()),
        hitl_decisions: vec![json!({
            "interrupt_id": interrupt_id,
            "action": action,
            "value": value,
        })],
        execution_generation: Some("generation-1".to_owned()),
        is_regenerate: false,
        meta: Map::new(),
        conversation_id: Some("conversation-1".to_owned()),
        persona: "generic".to_owned(),
        context_settings: Map::new(),
        supports_vision: false,
        return_chat_history: false,
        invoked_skills: Vec::new(),
        applied_skills: Vec::new(),
        auto_approve_sensitive_actions: false,
        attached_skills: Vec::new(),
        input_attachments: Vec::new(),
        parallel_reconcile: None,
        parallel_terminal_errors: Vec::new(),
        exception_handling_enabled: None,
        debug_mode: None,
        next_input_suggestion: NextInputSuggestionPolicy::default(),
        toolkit_guardrails: None,
        truncated_content: None,
        project_context: None,
        model_context_limits: None,
        summary_model: None,
        platform_preamble: None,
        model_reasoning: None,
        chat_history_refs: Vec::new(),
        floor: None,
        tool_envelope: None,
        current_message_id: None,
        subagent_policy: None,
        context_view_history: None,
        context_view_binding: None,
        recalled_memory: Vec::new(),
        recalled_memory_tag: None,
        run_caps_carried: None,
        image_generation_model: None,
        keep_ready_toolkits: Vec::new(),
        keep_ready_modules: Vec::new(),
        run_clock: None,
    }
}

/// Each new turn runs its own input and retains the previous recovery frontier.
/// Both turns share the underlying checkpointer and conversation session.
#[tokio::test]
async fn a_second_question_runs_the_graph_again_on_its_own_input() {
    let definition = PipelineDefinition::from_yaml(
        r#"
state:
  input:
    type: str
  messages:
    type: list
  final_text:
    type: str
    value: ""
entry_point: transform
nodes:
  - id: transform
    type: state_modifier
    template: "echo {{ input }}"
    input: [input]
    output: [final_text]
    transition: END
"#,
    )
    .expect("two-turn pipeline");
    let checkpointer: Arc<dyn Checkpointer> = Arc::new(MemoryCheckpointer::new());
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: APP.to_owned(),
            user_id: USER.to_owned(),
            session_id: Some(THREAD.to_owned()),
            state: HashMap::new(),
        })
        .await
        .expect("pipeline session");

    let first = definition
        .compile(
            ROOT,
            Arc::new(super::turn_checkpointer::TurnCheckpointer::new(
                Arc::clone(&checkpointer),
                "first",
                1,
                false,
            )),
            None,
        )
        .expect("first graph");
    assert_eq!(
        fresh_run_text(first, sessions.clone(), "alpha").await,
        "echo alpha"
    );
    let first_checkpoint = checkpointer
        .load(THREAD)
        .await
        .expect("load first")
        .expect("first checkpoint");

    let second = definition
        .compile(
            ROOT,
            Arc::new(super::turn_checkpointer::TurnCheckpointer::new(
                Arc::clone(&checkpointer),
                "second",
                1,
                false,
            )),
            None,
        )
        .expect("second graph");
    assert_eq!(
        fresh_run_text(second, sessions.clone(), "beta").await,
        "echo beta",
        "the second question was answered from the first turn's checkpoint instead of being run"
    );
    assert!(
        checkpointer
            .load_by_id(&first_checkpoint.checkpoint_id)
            .await
            .expect("retained history")
            .is_some()
    );
}

/// Run one FRESH turn — the shape `assemble_pipeline_native` builds for a
/// question that is not continuing a pause — and return its terminal text.
async fn fresh_run_text(
    graph: adk_rust::graph::GraphAgent,
    sessions: Arc<InMemorySessionService>,
    input: &str,
) -> String {
    let session_service: Arc<dyn SessionService> = sessions;
    let runner = Runner::builder()
        .app_name(APP)
        .agent(Arc::new(EliteaGraphAgent::new(graph)))
        .session_service(session_service)
        .build()
        .expect("pipeline runner");
    let invocation = NativeAgentInvocation::new(
        runner,
        UserId::new(USER).expect("fixture user"),
        SessionId::new(THREAD).expect("fixture session"),
        Content::new("user").with_text(input),
    );
    let mut running = invocation.start().expect("pipeline invocation");
    let mut last = String::new();
    loop {
        match running.next_event().await {
            Ok(Some(event)) => {
                if let Some(content) = event.content() {
                    for part in &content.parts {
                        if let Part::Text { text } = part {
                            last.clone_from(text);
                        }
                    }
                }
            }
            Ok(None) => break,
            Err(error) => panic!("pipeline event failed: {error}"),
        }
    }
    last
}

#[tokio::test]
async fn direct_code_dispatch_observes_its_durable_initial_frontier() {
    use super::code_runtime::{CodeInvocation, CodeSandboxRuntime};
    use super::compiler::PipelineNodeRuntimes;
    use adk_rust::graph::GraphError;
    use async_trait::async_trait;

    struct InspectFrontier(Arc<dyn Checkpointer>);
    #[async_trait]
    impl CodeSandboxRuntime for InspectFrontier {
        async fn execute(&self, _: CodeInvocation<'_>) -> Result<Vec<u8>, GraphError> {
            let checkpoint = self.0.load(THREAD).await?.expect("persist before dispatch");
            assert_eq!(checkpoint.step, 0);
            assert_eq!(checkpoint.pending_nodes, ["run"]);
            assert_eq!(
                checkpoint.metadata["elitea.pipeline.execution.v1"],
                json!(["code-first", 1])
            );
            assert_eq!(checkpoint.state["input"], "run code");
            Ok(serde_json::to_vec(&json!({
                "revision":1,"status":"completed","exit_code":0,
                "stdout":"{\"revision\":1,\"result\":7}","stderr":""
            }))
            .unwrap())
        }
    }
    let definition = PipelineDefinition::from_yaml(
        "state:\n  count: int\nentry_point: run\nnodes:\n  - id: run\n    type: code\n    code: '7'\n    output: [count]\n    transition: END\n"
    ).unwrap();
    let checkpoints: Arc<dyn Checkpointer> = Arc::new(MemoryCheckpointer::new());
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: APP.into(),
            user_id: USER.into(),
            session_id: Some(THREAD.into()),
            state: HashMap::new(),
        })
        .await
        .unwrap();
    let graph = definition
        .compile_with_runtime(
            ROOT,
            Arc::new(super::turn_checkpointer::TurnCheckpointer::new(
                checkpoints.clone(),
                "code-first",
                1,
                false,
            )),
            None,
            &PipelineNodeRuntimes::default()
                .with_code(Arc::new(InspectFrontier(checkpoints.clone()))),
        )
        .unwrap();
    run_graph(graph, sessions, "run code").await;
    let terminal = checkpoints.load(THREAD).await.unwrap().unwrap();
    assert_eq!(terminal.pending_nodes, [] as [String; 0]);
    assert_eq!(terminal.state["count"], 7);
    assert!(
        definition.recovery_frontier_supported(&["run".into()], &std::collections::BTreeSet::new())
    );
    assert!(
        !definition
            .recovery_frontier_supported(&["missing".into()], &std::collections::BTreeSet::new())
    );
}

/// The refusal names a pending Agent node running a saved Agent and nothing
/// else: not one running a frozen saved pipeline, not a node it does not hold.
#[test]
fn a_saved_agent_frontier_node_is_named_only_for_a_saved_agent() {
    let definition = PipelineDefinition::from_yaml(
        "state:\n  answer: str\n  messages: list\nentry_point: delegate\nnodes:\n  - id: delegate\n    type: agent\n    tool: inner\n    input_mapping:\n      task: {type: fixed, value: 'go'}\n    output: [answer]\n    transition: END\n",
    )
    .expect("one Agent node");
    let pending = ["delegate".to_owned()];
    let none = std::collections::BTreeSet::new();
    let frozen = std::collections::BTreeSet::from(["inner".to_owned()]);
    assert_eq!(
        definition.saved_agent_frontier_node(&pending, &none),
        Some("delegate")
    );
    assert_eq!(
        definition.saved_agent_frontier_node(&pending, &frozen),
        None
    );
    assert_eq!(
        definition.saved_agent_frontier_node(&["missing".to_owned()], &none),
        None
    );
}

/// FU-323a U1: an Agent node no fan-out owns is a frontier for a saved Agent
/// only when its alias is among the agent aliases the root reclaim admits;
/// a fan-out-owned Agent node, an unknown node, an alias frozen as neither
/// kind, a HITL node and a Printer node stay refused, and the refusal never
/// names an admitted node.
#[test]
fn a_saved_agent_node_is_a_frontier_only_for_an_admitted_agent_alias() {
    use std::collections::BTreeSet;
    let definition = PipelineDefinition::from_yaml(
        "state:\n  answer: str\n  messages: list\nentry_point: delegate\nnodes:\n  - id: delegate\n    type: agent\n    tool: inner\n    input_mapping:\n      task: {type: fixed, value: 'go'}\n    output: [answer]\n    transition: END\n",
    )
    .expect("one Agent node");
    let pending = ["delegate".to_owned()];
    let none = BTreeSet::new();
    let agents = BTreeSet::from(["inner".to_owned()]);
    let other = BTreeSet::from(["other".to_owned()]);
    assert!(definition.recovery_frontier_supported_with_agents(&pending, &none, &agents));
    assert!(!definition.recovery_frontier_supported_with_agents(&pending, &none, &none));
    assert!(!definition.recovery_frontier_supported_with_agents(&pending, &other, &other));
    assert!(!definition.recovery_frontier_supported_with_agents(
        &["missing".to_owned()],
        &none,
        &agents
    ));
    assert_eq!(
        definition.saved_agent_frontier_node_with_agents(&pending, &none, &agents),
        None
    );
    assert_eq!(
        definition.saved_agent_frontier_node_with_agents(&pending, &none, &none),
        Some("delegate")
    );
    // HITL and Printer nodes are never admitted by an agent alias.
    for yaml in [
        "entry_point: a\nnodes:\n  - id: a\n    type: hitl\n    user_message: {type: fixed, value: ok}\n    routes:\n      approve: END\n",
        "state:\n  answer: str\nentry_point: show\nnodes:\n  - id: show\n    type: printer\n    input_mapping:\n      printer: {type: fixed, value: 'hi'}\n    transition: END\n",
    ] {
        let definition = PipelineDefinition::from_yaml(yaml).expect("a one-node fixture");
        let id = definition.entry_point().to_owned();
        assert!(!definition.recovery_frontier_supported_with_agents(&[id], &none, &agents));
    }
}

/// FU-249: an Agent node is a model-checkpoint recovery frontier only when the
/// attachment it runs was frozen as a saved pipeline (its child resumes from
/// its own checkpoint); an Agent node running a saved Agent is not.
#[test]
fn an_agent_node_is_a_recovery_frontier_only_for_a_frozen_saved_pipeline() {
    let definition = PipelineDefinition::from_yaml(
        "state:\n  answer: str\n  messages: list\nentry_point: delegate\nnodes:\n  - id: delegate\n    type: agent\n    tool: inner\n    input_mapping:\n      task: {type: fixed, value: 'go'}\n    output: [answer]\n    transition: END\n",
    )
    .expect("one Agent node");
    let pending = ["delegate".to_owned()];
    assert!(!definition.recovery_frontier_supported(&pending, &std::collections::BTreeSet::new()));
    assert!(!definition.recovery_frontier_supported(
        &pending,
        &std::collections::BTreeSet::from(["other".to_owned()])
    ));
    assert!(definition.recovery_frontier_supported(
        &pending,
        &std::collections::BTreeSet::from(["inner".to_owned()])
    ));
}
