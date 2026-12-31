//! #973: a saved pipeline attached to an ordinary agent as a tool.
//!
//! These drive the TOOL directly rather than a whole assembly, because the
//! parts that are new are all inside it: what the model is offered, what one
//! call returns, what a `hitl` node's pause puts on the parent's event, what
//! the browser is allowed to see of it, and what a decision must prove before
//! the child graph is re-entered. The assembly-level half — that the child is
//! resolved and bound at all — is asserted in `ordinary_tests.rs`.

use elitea_object_ids::{ApplicationId, ApplicationVersionId};
use std::collections::HashMap;
use std::sync::Arc;

use adk_rust::graph::interrupt::INTERRUPT_METADATA_KEY;
use adk_rust::{
    Content, Event, EventActions, MemoryEntry, Part, Tool, ToolContext,
    context::{Artifacts, CallbackContext, ReadonlyContext},
};
use serde_json::{Value, json};
use tokio::sync::mpsc;

use super::application_pipeline::{
    ApplicationPipelineTool, MAX_PIPELINE_TOOL_PENDING_BYTES, pipeline_pause_identity,
    pipeline_tool_description,
};
use super::application_tools::{
    ApplicationEventSignal, ApplicationResumeCoordinator, application_signal_event,
    install_nested_application_resume, nested_application_interrupt_ids,
};
use super::assembly_tests::ordinary_request;
use super::direct_hitl::DirectHitlDecisionSet;
use super::events::{
    AgentEventProjectionContext, AgentEventProjector, ApplicationToolGuardCatalogs,
    ApplicationToolPresentationCatalog, CompletedAgentBrowserOutput,
    DESCENDANT_CHECKPOINT_THREAD_KEY, PIPELINE_TOOL_PENDING_METADATA_KEY,
};
use super::graph::compiler::{PipelineDefinition, PipelineNodeRuntimes};
use super::graph::pipeline_node_event_channel;
use super::request::{AgentExecutionKind, AgentExecutionPayload};
use super::sensitive_tools::SensitiveToolCatalog;

const TOOL_NAME: &str = "elitea_agent_b8da75fd4ad41254fab02070";
const CALL_ID: &str = "call-1";
const INVOCATION_ID: &str = "invocation-1";
/// `AgentEventProjectionContext::fixture` names this conversation thread, and
/// the child's checkpoint thread is derived from it.
const CONVERSATION_THREAD: &str = "thread-1";

/// One `hitl` node routing approve/reject to two distinguishable terminals.
/// No `llm` node, so the child needs no model: what is under test is the
/// pause, not what a pipeline does around it.
const REVIEW_PIPELINE: &str = r#"
state:
  input:
    type: str
  messages:
    type: list
  verdict:
    type: str
entry_point: review
nodes:
  - id: review
    type: hitl
    input:
      - input
    user_message:
      type: fstring
      value: "Review: {input}"
    routes:
      approve: approved
      reject: rejected
  - id: approved
    type: state_modifier
    template: "APPROVED {{ input }}"
    input: [input]
    output: [verdict]
    transition: END
  - id: rejected
    type: state_modifier
    template: "REJECTED {{ input }}"
    input: [input]
    output: [verdict]
    transition: END
"#;

/// Two `hitl` nodes in sequence: the second pause must be a fresh card bound
/// to its own checkpoint, not a replay of the first.
const TWO_GATE_PIPELINE: &str = r#"
state:
  input:
    type: str
  messages:
    type: list
  verdict:
    type: str
entry_point: first
nodes:
  - id: first
    type: hitl
    input:
      - input
    user_message:
      type: fstring
      value: "First: {input}"
    routes:
      approve: second
      reject: rejected
  - id: second
    type: hitl
    input:
      - input
    user_message:
      type: fstring
      value: "Second: {input}"
    routes:
      approve: approved
      reject: rejected
  - id: approved
    type: state_modifier
    template: "APPROVED {{ input }}"
    input: [input]
    output: [verdict]
    transition: END
  - id: rejected
    type: state_modifier
    template: "REJECTED {{ input }}"
    input: [input]
    output: [verdict]
    transition: END
"#;

/// A pipeline with no gate at all, for the plain-call case.
const PLAIN_PIPELINE: &str = r#"
state:
  input:
    type: str
  messages:
    type: list
  verdict:
    type: str
entry_point: decide
nodes:
  - id: decide
    type: state_modifier
    template: "HANDLED {{ input }}"
    input: [input]
    output: [verdict]
    transition: END
"#;

const SECOND_TOOL_NAME: &str = "elitea_agent_2fff8df93d84de7cd81251b2";
const SECOND_CALL_ID: &str = "call-2";

struct FixtureToolContext {
    /// Every TURN is a fresh invocation, and that is load-bearing rather than
    /// decorative: the resume's completeness check scopes itself by the event
    /// carrying the parent's tool call, and it is the invocation id that tells
    /// this turn's call event apart from the identical replayed call of the
    /// turn before — which is what stops an already-answered pause being
    /// demanded again.
    invocation_id: &'static str,
    call_id: &'static str,
    user_content: Content,
    actions: std::sync::Mutex<EventActions>,
}

impl FixtureToolContext {
    fn new(invocation_id: &'static str) -> Self {
        Self::for_call(invocation_id, CALL_ID)
    }

    fn for_call(invocation_id: &'static str, call_id: &'static str) -> Self {
        Self {
            invocation_id,
            call_id,
            user_content: Content::new("user"),
            actions: std::sync::Mutex::new(EventActions::default()),
        }
    }
}

#[async_trait::async_trait]
impl ReadonlyContext for FixtureToolContext {
    fn invocation_id(&self) -> &str {
        self.invocation_id
    }

    fn agent_name(&self) -> &'static str {
        "root-agent"
    }

    fn user_id(&self) -> &'static str {
        "user-1"
    }

    fn app_name(&self) -> &'static str {
        "elitea-agent-v1"
    }

    fn session_id(&self) -> &'static str {
        CONVERSATION_THREAD
    }

    fn branch(&self) -> &'static str {
        ""
    }

    fn user_content(&self) -> &Content {
        &self.user_content
    }
}

#[async_trait::async_trait]
impl CallbackContext for FixtureToolContext {
    fn artifacts(&self) -> Option<Arc<dyn Artifacts>> {
        None
    }
}

#[async_trait::async_trait]
impl ToolContext for FixtureToolContext {
    fn function_call_id(&self) -> &str {
        self.call_id
    }

    fn actions(&self) -> EventActions {
        self.actions
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }

    fn set_actions(&self, actions: EventActions) {
        *self
            .actions
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = actions;
    }

    async fn search_memory(&self, _query: &str) -> adk_rust::Result<Vec<MemoryEntry>> {
        Ok(Vec::new())
    }
}

struct FixtureSession {
    events: Vec<Event>,
}

impl adk_rust::session::Session for FixtureSession {
    fn id(&self) -> &'static str {
        CONVERSATION_THREAD
    }

    fn app_name(&self) -> &'static str {
        "elitea-agent-v1"
    }

    fn user_id(&self) -> &'static str {
        "user-1"
    }

    fn state(&self) -> &dyn adk_rust::session::State {
        self
    }

    fn events(&self) -> &dyn adk_rust::session::Events {
        self
    }

    fn last_update_time(&self) -> chrono::DateTime<chrono::Utc> {
        chrono::Utc::now()
    }
}

impl adk_rust::session::State for FixtureSession {
    fn get(&self, _key: &str) -> Option<Value> {
        None
    }

    fn set(&mut self, _key: String, _value: Value) {}

    fn all(&self) -> HashMap<String, Value> {
        HashMap::new()
    }
}

impl adk_rust::session::Events for FixtureSession {
    fn all(&self) -> Vec<Event> {
        self.events.clone()
    }

    fn len(&self) -> usize {
        self.events.len()
    }

    fn at(&self, index: usize) -> Option<&Event> {
        self.events.get(index)
    }
}

struct Harness {
    tool: ApplicationPipelineTool,
    events: mpsc::Receiver<ApplicationEventSignal>,
    resume: ApplicationResumeCoordinator,
    /// Also the way a test puts a node event on the child's channel — the
    /// real producer is the child's `llm` node factory.
    node_events: super::graph::PipelineNodeEventSender,
    /// A clone of the parent channel's sender, to observe when it is full.
    parent_probe: mpsc::Sender<ApplicationEventSignal>,
}

fn harness(yaml: &str) -> Harness {
    harness_named(yaml, TOOL_NAME)
}

fn harness_named(yaml: &str, tool_name: &str) -> Harness {
    harness_with_runtimes(yaml, tool_name, PipelineNodeRuntimes::default())
}

/// Main's frozen definition digest the harness's pipeline was served with.
const HARNESS_DEFINITION: [u8; 32] = [0x5d; 32];

fn harness_with_runtimes(yaml: &str, tool_name: &str, runtimes: PipelineNodeRuntimes) -> Harness {
    harness_with_definition(yaml, tool_name, runtimes, Some(HARNESS_DEFINITION))
}

fn harness_with_definition(
    yaml: &str,
    tool_name: &str,
    runtimes: PipelineNodeRuntimes,
    definition_sha256: Option<[u8; 32]>,
) -> Harness {
    harness_with_parent(yaml, tool_name, runtimes, definition_sha256, false)
}

fn harness_with_parent(
    yaml: &str,
    tool_name: &str,
    runtimes: PipelineNodeRuntimes,
    definition_sha256: Option<[u8; 32]>,
    under_graph_root: bool,
) -> Harness {
    let definition = PipelineDefinition::from_yaml(yaml).expect("pipeline definition");
    let (node_sender, node_receiver) = pipeline_node_event_channel();
    let (sender, events) = mpsc::channel(64);
    let parent_probe = sender.clone();
    let resume = ApplicationResumeCoordinator::default();
    let tool = ApplicationPipelineTool::new(
        tool_name.to_owned(),
        pipeline_tool_description("review-pipeline", Some("Reviews a change.")),
        definition,
        runtimes,
        node_receiver,
        super::application_pipeline::PipelineToolParentBinding {
            conversation_thread_id: CONVERSATION_THREAD.to_owned(),
            event_sender: Some(sender),
            resume: Some(resume.clone()),
            tool_journals: None,
            under_graph_root,
            orchestrator_launch: None,
            root_tool_pipelines: None,
            dispatch_abort: None,
        },
        definition_sha256,
    );
    Harness {
        tool,
        events,
        resume,
        node_events: node_sender,
        parent_probe,
    }
}

fn context() -> Arc<dyn ToolContext> {
    turn_context(INVOCATION_ID)
}

fn turn_context(invocation_id: &'static str) -> Arc<dyn ToolContext> {
    Arc::new(FixtureToolContext::new(invocation_id))
}

/// The SECOND pipeline call of one assistant message — same invocation, its
/// own call id, which is what makes the two children's threads and identities
/// distinct.
fn second_call_context() -> Arc<dyn ToolContext> {
    Arc::new(FixtureToolContext::for_call(INVOCATION_ID, SECOND_CALL_ID))
}

/// One assistant message calling TWO different saved pipelines.
fn two_pipeline_call_event() -> Event {
    let mut event = turn_root_call_event("root-call", INVOCATION_ID);
    if let Some(content) = event.llm_response.content.as_mut() {
        content.parts.push(Part::FunctionCall {
            name: SECOND_TOOL_NAME.to_owned(),
            args: json!({"task": "ship it"}),
            id: Some(SECOND_CALL_ID.to_owned()),
            thought_signature: None,
        });
    }
    event
}

fn two_pipeline_presentations() -> ApplicationToolPresentationCatalog {
    let mut applications = presentations();
    applications
        .insert_runtime(
            SECOND_TOOL_NAME.to_owned(),
            "second-pipeline".to_owned(),
            "pipeline".to_owned(),
            "pipeline".to_owned(),
            ApplicationToolPresentationCatalog::default(),
            ApplicationToolGuardCatalogs::default(),
        )
        .expect("second pipeline presentation");
    applications
}

/// Both cards of one pause, answered together — the shape Main sends when a
/// message raised more than one.
fn two_decision_payload(first: &str, second: &str) -> AgentExecutionPayload {
    let mut request = ordinary_request(AgentExecutionKind::Application);
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_decisions = vec![
        json!({"interrupt_id": first, "action": "approve"}),
        json!({"interrupt_id": second, "action": "reject"}),
    ];
    request.payload
}

/// The parent model's own message: the call the pause and the resume are both
/// bound to.
fn root_call_event() -> Event {
    turn_root_call_event("root-call", INVOCATION_ID)
}

/// The tool call one TURN's model message carries. The replayed call of a
/// later turn is byte-identical except for the event and invocation ids.
fn turn_root_call_event(event_id: &str, invocation_id: &'static str) -> Event {
    let mut event = Event::with_id(event_id, invocation_id);
    event.author = "root-agent".to_owned();
    event.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: TOOL_NAME.to_owned(),
            args: json!({"task": "ship it"}),
            id: Some(CALL_ID.to_owned()),
            thought_signature: None,
        }],
    });
    event.llm_response.turn_complete = true;
    event.llm_response.finish_reason = Some(adk_rust::FinishReason::Stop);
    event
}

/// Everything the tool forwarded, stamped exactly as the parent's streaming
/// agent stamps it before the Runner persists it.
fn persisted(events: &mut mpsc::Receiver<ApplicationEventSignal>) -> Vec<Event> {
    let mut persisted = Vec::new();
    while let Ok(signal) = events.try_recv() {
        persisted.push(application_signal_event(signal).expect("descendant event"));
    }
    persisted
}

fn pause_event(events: &[Event]) -> &Event {
    events
        .iter()
        .find(|event| event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY))
        .expect("the child pipeline's pause must reach the parent's event channel")
}

fn presentations() -> ApplicationToolPresentationCatalog {
    let mut applications = ApplicationToolPresentationCatalog::default();
    applications
        .insert_runtime(
            TOOL_NAME.to_owned(),
            "review-pipeline".to_owned(),
            "pipeline".to_owned(),
            "pipeline".to_owned(),
            ApplicationToolPresentationCatalog::default(),
            ApplicationToolGuardCatalogs::default(),
        )
        .expect("pipeline presentation");
    applications
}

/// One assistant message carrying the pipeline call AND one ordinary tool
/// call beside it, as the model really emits them.
fn root_call_event_with_sibling(event_id: &str, invocation_id: &'static str) -> Event {
    let mut event = turn_root_call_event(event_id, invocation_id);
    if let Some(content) = event.llm_response.content.as_mut() {
        content.parts.insert(
            0,
            Part::FunctionCall {
                name: "some_tool".to_owned(),
                args: json!({"q": "anything"}),
                id: Some("call-0".to_owned()),
                thought_signature: None,
            },
        );
    }
    event
}

/// The response event ADK persists once every call of a message has finished
/// — it lands AFTER the forwarded pause, which is exactly what a "the pause
/// must be the last event" rule would have choked on (#990 review 2).
fn sibling_response_event(event_id: &str, invocation_id: &'static str) -> Event {
    let mut event = Event::with_id(event_id, invocation_id);
    event.author = "root-agent".to_owned();
    event.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                "some_tool",
                json!({"ok": true}),
            ),
            id: Some("call-0".to_owned()),
            annotations: None,
        }],
    });
    event
}

fn decision_payload(interrupt_id: &str, action: &str, value: &str) -> AgentExecutionPayload {
    let mut request = ordinary_request(AgentExecutionKind::Application);
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some(action.to_owned());
    request.payload.hitl_value = Some(value.to_owned());
    request.payload.hitl_decisions = vec![json!({
        "interrupt_id": interrupt_id,
        "action": action,
        "value": value,
    })];
    request.payload
}

/// Answer the pause the way Main does: admit the browser decision, resolve it
/// against the persisted events, and install the continuation the replayed
/// call will pick up.
async fn answer(
    harness: &Harness,
    events: &[Event],
    interrupt_id: &str,
    action: &str,
    value: &str,
) {
    let session = FixtureSession {
        events: events.to_vec(),
    };
    let start = DirectHitlDecisionSet::from_payload(&decision_payload(interrupt_id, action, value))
        .expect("decision admission")
        .resolve(&session)
        .expect("decision resolution");
    let super::direct_hitl::ResolvedDirectHitlStart::Nested(decisions) = start else {
        panic!("a child pipeline's pause must resolve as a nested continuation");
    };
    install_nested_application_resume(events, decisions, &presentations(), &harness.resume)
        .await
        .expect("installed continuation");
}

#[tokio::test(flavor = "current_thread")]
async fn the_child_pipeline_is_offered_as_one_task_tool() {
    let harness = harness(REVIEW_PIPELINE);
    assert_eq!(harness.tool.name(), TOOL_NAME);
    assert!(
        harness.tool.description().contains("review-pipeline"),
        "the model must be told which saved pipeline this is: {}",
        harness.tool.description()
    );
    assert!(
        harness.tool.description().contains("Reviews a change."),
        "the child's own stored purpose must reach the model"
    );
    let schema = harness.tool.parameters_schema().expect("parameters schema");
    assert_eq!(schema["required"], json!(["task"]));
    assert_eq!(schema["properties"]["task"]["type"], "string");
    assert_eq!(schema["additionalProperties"], json!(false));
}

#[tokio::test(flavor = "current_thread")]
async fn a_plain_child_run_returns_the_pipelines_own_result() {
    let mut harness = harness(PLAIN_PIPELINE);
    let result = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("the child pipeline must run");
    assert_eq!(result, json!({"response": "HANDLED ship it"}));
    assert!(
        nested_application_interrupt_ids(&result).is_none(),
        "a pipeline that never pauses must not report an interrupt"
    );
    assert!(
        persisted(&mut harness.events)
            .iter()
            .all(|event| !event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY)),
        "a pipeline that never pauses must forward no interrupt"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn a_child_hitl_pause_reaches_the_parent_and_resumes_through_it() {
    let mut harness = harness(REVIEW_PIPELINE);
    let paused = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("the child pipeline must pause rather than fail");
    let interrupt_ids =
        nested_application_interrupt_ids(&paused).expect("the call must report its pause");
    assert_eq!(interrupt_ids.len(), 1);
    let interrupt_id = interrupt_ids.iter().next().expect("interrupt id").clone();

    let mut events = vec![root_call_event()];
    events.extend(persisted(&mut harness.events));
    let pause = pause_event(&events);
    assert_eq!(
        pause
            .provider_metadata
            .get(DESCENDANT_CHECKPOINT_THREAD_KEY),
        Some(&format!("{CONVERSATION_THREAD}/{CALL_ID}")),
        "the child's checkpoint thread must be derived from the conversation and the call"
    );
    assert!(
        pause
            .provider_metadata
            .contains_key(PIPELINE_TOOL_PENDING_METADATA_KEY),
        "the pause must carry the pending checkpoint the resume re-enters"
    );

    answer(&harness, &events, &interrupt_id, "reject", "").await;
    let resumed = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("the answered pause must re-enter the child graph");
    assert_eq!(resumed, json!({"response": "REJECTED ship it"}));
}

#[tokio::test(flavor = "current_thread")]
async fn the_approve_route_completes_through_the_parent() {
    let mut harness = harness(REVIEW_PIPELINE);
    let paused = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("paused child");
    let interrupt_id = nested_application_interrupt_ids(&paused)
        .expect("pause")
        .iter()
        .next()
        .expect("interrupt id")
        .clone();
    let mut events = vec![root_call_event()];
    events.extend(persisted(&mut harness.events));

    answer(&harness, &events, &interrupt_id, "approve", "").await;
    let resumed = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("resumed child");
    assert_eq!(resumed, json!({"response": "APPROVED ship it"}));
}

/// Two gates, driven the way production drives them: the durable session
/// ACCUMULATES, so when the second gate pauses the first gate's answered card
/// is still sitting in it. Each turn is its own invocation with its own
/// replayed call event, and that is what keeps the answered card from being
/// demanded again — the check that requires every card of a pause to be
/// answered scopes itself by THIS turn's call event.
#[tokio::test(flavor = "current_thread")]
async fn two_sequential_gates_each_raise_their_own_card() {
    let mut harness = harness(TWO_GATE_PIPELINE);
    let mut session = vec![turn_root_call_event("root-call-1", "invocation-1")];

    let first = harness
        .tool
        .execute(turn_context("invocation-1"), json!({"task": "ship it"}))
        .await
        .expect("first pause");
    let first_id = nested_application_interrupt_ids(&first)
        .expect("first pause")
        .iter()
        .next()
        .expect("first interrupt id")
        .clone();
    session.extend(persisted(&mut harness.events));
    answer(&harness, &session, &first_id, "approve", "").await;

    session.push(turn_root_call_event("root-call-2", "invocation-2"));
    let second = harness
        .tool
        .execute(turn_context("invocation-2"), json!({"task": "ship it"}))
        .await
        .expect("second pause");
    let second_id = nested_application_interrupt_ids(&second)
        .expect("the second gate must pause too")
        .iter()
        .next()
        .expect("second interrupt id")
        .clone();
    assert_ne!(
        first_id, second_id,
        "each gate must raise its own card, or the second answer would resolve the first"
    );
    session.extend(persisted(&mut harness.events));
    assert_eq!(
        session
            .iter()
            .filter(|event| event
                .provider_metadata
                .contains_key(PIPELINE_TOOL_PENDING_METADATA_KEY))
            .count(),
        2,
        "the answered card must still be in the durable session — that is the case under test"
    );

    answer(&harness, &session, &second_id, "approve", "").await;
    let resumed = harness
        .tool
        .execute(turn_context("invocation-2"), json!({"task": "ship it"}))
        .await
        .expect("resumed after the second gate");
    assert_eq!(resumed, json!({"response": "APPROVED ship it"}));
}

/// The answered card of an EARLIER turn is not answerable again: it is no
/// longer the session's last event, and its own turn is over.
#[tokio::test(flavor = "current_thread")]
async fn an_answered_card_cannot_be_answered_a_second_time() {
    let mut harness = harness(TWO_GATE_PIPELINE);
    let mut session = vec![turn_root_call_event("root-call-1", "invocation-1")];
    let first = harness
        .tool
        .execute(turn_context("invocation-1"), json!({"task": "ship it"}))
        .await
        .expect("first pause");
    let first_id = nested_application_interrupt_ids(&first)
        .expect("first pause")
        .iter()
        .next()
        .expect("first interrupt id")
        .clone();
    session.extend(persisted(&mut harness.events));
    answer(&harness, &session, &first_id, "approve", "").await;

    session.push(turn_root_call_event("root-call-2", "invocation-2"));
    let _second = harness
        .tool
        .execute(turn_context("invocation-2"), json!({"task": "ship it"}))
        .await
        .expect("second pause");
    session.extend(persisted(&mut harness.events));

    let stale = FixtureSession {
        events: session.clone(),
    };
    let result = DirectHitlDecisionSet::from_payload(&decision_payload(&first_id, "approve", ""))
        .expect("decision admission")
        .resolve(&stale);
    assert!(
        result.is_err(),
        "the first gate's card was already answered and must not resume anything"
    );
}

/// The pending checkpoint is worker-private. It rides the PERSISTED event so a
/// later turn can re-enter the child graph, and it must not reach a browser
/// card or a stored trace step.
#[tokio::test(flavor = "current_thread")]
async fn the_pending_checkpoint_never_reaches_a_projected_event() {
    let mut harness = harness(REVIEW_PIPELINE);
    let _paused = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("paused child");
    let forwarded = persisted(&mut harness.events);
    let pause = pause_event(&forwarded).clone();

    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        SensitiveToolCatalog::default(),
        presentations(),
    )
    .expect("projector");
    projector.start(chrono::Utc::now()).expect("agent start");
    let mut projected = projector
        .project(&root_call_event())
        .expect("root delegation")
        .into_iter()
        .collect::<Vec<_>>();
    projected.extend(projector.project(&pause).expect("projected pause"));

    let rendered = projected
        .iter()
        .map(|event| {
            String::from_utf8(
                crate::protocol::node_event::encode_current_node_event_json(event)
                    .expect("valid projected browser event"),
            )
            .expect("projected event JSON")
        })
        .collect::<Vec<_>>();
    assert!(
        rendered
            .iter()
            .any(|event| event.contains("agent_hitl_interrupt")),
        "the child pipeline's HITL card must reach the browser: {rendered:?}"
    );
    for event in &rendered {
        assert!(
            !event.contains(PIPELINE_TOOL_PENDING_METADATA_KEY),
            "a projected event carried the private pending marker: {event}"
        );
        assert!(
            !event.contains("pending_nodes"),
            "a projected event carried the child's raw checkpoint: {event}"
        );
    }
}

/// A pause whose own pending state was truncated or edited is refused, not
/// re-entered: the envelope's identity and the checkpoint inside it have to
/// agree, and both have to describe the card the browser answered.
#[tokio::test(flavor = "current_thread")]
async fn a_tampered_pending_checkpoint_is_refused() {
    let mut harness = harness(REVIEW_PIPELINE);
    let paused = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("paused child");
    let interrupt_id = nested_application_interrupt_ids(&paused)
        .expect("pause")
        .iter()
        .next()
        .expect("interrupt id")
        .clone();
    let mut events = vec![root_call_event()];
    events.extend(persisted(&mut harness.events));
    let index = events
        .iter()
        .position(|event| {
            event
                .provider_metadata
                .contains_key(PIPELINE_TOOL_PENDING_METADATA_KEY)
        })
        .expect("pause index");
    let original = events[index]
        .provider_metadata
        .get(PIPELINE_TOOL_PENDING_METADATA_KEY)
        .expect("pending state")
        .clone();

    for (label, tampered) in [
        ("truncated", original[..original.len() / 2].to_owned()),
        ("empty", String::new()),
        (
            "another thread",
            original.replace(
                &format!("{CONVERSATION_THREAD}/{CALL_ID}"),
                "thread-1/call-9",
            ),
        ),
        (
            "another node",
            original.replacen("\"node_name\":\"review\"", "\"node_name\":\"approved\"", 1),
        ),
    ] {
        let mut broken = events.clone();
        broken[index]
            .provider_metadata
            .insert(PIPELINE_TOOL_PENDING_METADATA_KEY.to_owned(), tampered);
        let session = FixtureSession { events: broken };
        let result =
            DirectHitlDecisionSet::from_payload(&decision_payload(&interrupt_id, "approve", ""))
                .expect("decision admission")
                .resolve(&session);
        assert!(
            result.is_err(),
            "a {label} pending checkpoint must not resume the child graph"
        );
    }
}

/// A gate whose message is FIXED, so the state can be large without the
/// rendered card being large: the only way to reach the oversize arm.
const WIDE_STATE_PIPELINE: &str = r#"
state:
  input:
    type: str
  messages:
    type: list
  verdict:
    type: str
entry_point: review
nodes:
  - id: review
    type: hitl
    input:
      - input
    user_message:
      type: fixed
      value: "Approve?"
    routes:
      approve: approved
      reject: rejected
  - id: approved
    type: state_modifier
    template: "APPROVED"
    input: [input]
    output: [verdict]
    transition: END
  - id: rejected
    type: state_modifier
    template: "REJECTED"
    input: [input]
    output: [verdict]
    transition: END
"#;

/// A pause whose pending state cannot be carried must not be SHOWN.
///
/// The card would be unanswerable — nothing could re-enter the child graph —
/// so the call ends as a result the parent model reads and reports instead,
/// naming the child and the limit. The bound itself is one order of magnitude
/// above what a stored pipeline's own node limits can carry into a `hitl`
/// node, so this arm is reached only by a child that accumulated far more.
#[tokio::test(flavor = "current_thread")]
async fn an_oversize_pause_is_refused_rather_than_shown() {
    let mut harness = harness(WIDE_STATE_PIPELINE);
    // `input` and `messages` both hold the task, so the pending state is about
    // twice this — comfortably past the bound, and still inside the task limit.
    let task = "x".repeat(200_000);
    let result = harness
        .tool
        .execute(context(), json!({"task": task}))
        .await
        .expect("the refusal must end the call, not the turn");

    assert!(
        nested_application_interrupt_ids(&result).is_none(),
        "a refused pause must not report an interrupt the parent would wait on"
    );
    let response = result["response"].as_str().expect("a textual result");
    assert!(
        response.contains(TOOL_NAME)
            && response.contains(&MAX_PIPELINE_TOOL_PENDING_BYTES.to_string()),
        "the refusal must name the child and the limit: {response}"
    );
    assert!(
        persisted(&mut harness.events)
            .iter()
            .all(|event| !event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY)),
        "a refused pause must forward no card"
    );
}

/// The bound is a refusal, not a truncation, and its value is deliberate.
#[test]
fn the_oversize_bound_refuses_rather_than_truncates() {
    // One order of magnitude above what the graph's own node limits can carry
    // into a `hitl` node, so a legitimate pause is never refused by it.
    assert_eq!(MAX_PIPELINE_TOOL_PENDING_BYTES, 256 * 1_024);
}

#[test]
fn a_pause_marker_is_the_only_thing_that_makes_an_event_a_pause() {
    let ordinary = root_call_event();
    assert!(
        pipeline_pause_identity(&ordinary)
            .expect("an ordinary event is not a pause")
            .is_none(),
        "only an event this worker wrote may be read as a child-pipeline pause"
    );
}

/// #990 review 1 — THE HISTORY LEAK.
///
/// ADK's `event_belongs_to_branch` treats an EMPTY branch as visible to every
/// branch, so a child event persisted without one is re-read into the ORDINARY
/// parent's own conversation on its next turn: the child's monologue becomes
/// the parent's, and a `tool_use` with no matching `tool_result` in the
/// parent's own history makes an Anthropic-shaped provider refuse the turn.
/// The child's events must therefore sit on a strictly deeper branch, exactly
/// as an agent child's do — and the assertion is made against ADK's own
/// visibility function rather than against the branch STRING, because the
/// string is not the contract.
#[tokio::test(flavor = "current_thread")]
async fn the_childs_events_are_invisible_to_the_parents_next_turn() {
    let mut harness = harness(REVIEW_PIPELINE);
    let _paused = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("paused child");
    let forwarded = persisted(&mut harness.events);
    assert!(
        !forwarded.is_empty(),
        "the child forwarded nothing, so this proves nothing"
    );
    for event in &forwarded {
        assert!(
            !event.branch.is_empty(),
            "a child event carried no branch, which ADK treats as visible everywhere: {:?}",
            event.id
        );
        assert!(
            !adk_rust::event_belongs_to_branch(
                super::events::APPLICATION_BRANCH_ROOT,
                &event.branch
            ),
            "the parent's own turn can still see the child event {:?} on branch {:?}",
            event.id,
            event.branch
        );
        // …and the child's own run still sees it, or the child could not read
        // its own transcript.
        assert!(adk_rust::event_belongs_to_branch(
            &event.branch,
            &event.branch
        ));
    }
}

/// #990 review 2 — a pipeline call with ANOTHER call beside it in the same
/// assistant message. ADK persists that tool's response after the forwarded
/// pause, so a "the pause must be the last event" rule made the card
/// permanently unanswerable.
#[tokio::test(flavor = "current_thread")]
async fn a_pause_is_answerable_with_another_call_beside_it() {
    let mut harness = harness(REVIEW_PIPELINE);
    let paused = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("paused child");
    let interrupt_id = nested_application_interrupt_ids(&paused)
        .expect("pause")
        .iter()
        .next()
        .expect("interrupt id")
        .clone();

    let mut events = vec![root_call_event_with_sibling("root-call", INVOCATION_ID)];
    events.extend(persisted(&mut harness.events));
    // The sibling's result lands AFTER the pause, which is the whole point.
    events.push(sibling_response_event("sibling-response", INVOCATION_ID));

    answer(&harness, &events, &interrupt_id, "reject", "").await;
    let resumed = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("the answered pause must resume despite the sibling's later result");
    assert_eq!(resumed, json!({"response": "REJECTED ship it"}));
}

/// #990 review 2 — TWO pipeline calls in one message. Both cards must be
/// answerable, and the completeness rule demands both be answered together.
#[tokio::test(flavor = "current_thread")]
async fn two_pipeline_calls_in_one_message_are_both_answerable() {
    let mut first = harness(REVIEW_PIPELINE);
    let mut second = harness_named(REVIEW_PIPELINE, SECOND_TOOL_NAME);
    let first_paused = first
        .tool
        .execute(turn_context(INVOCATION_ID), json!({"task": "ship it"}))
        .await
        .expect("first pipeline paused");
    let second_paused = second
        .tool
        .execute(second_call_context(), json!({"task": "ship it"}))
        .await
        .expect("second pipeline paused");
    let first_id = only_interrupt_id(&first_paused);
    let second_id = only_interrupt_id(&second_paused);
    assert_ne!(first_id, second_id);

    let mut events = vec![two_pipeline_call_event()];
    events.extend(persisted(&mut first.events));
    events.extend(persisted(&mut second.events));

    let session = FixtureSession {
        events: events.clone(),
    };
    let start = DirectHitlDecisionSet::from_payload(&two_decision_payload(&first_id, &second_id))
        .expect("both decisions admitted")
        .resolve(&session)
        .expect("both decisions resolved");
    let super::direct_hitl::ResolvedDirectHitlStart::Nested(decisions) = start else {
        panic!("two pipeline pauses must resolve as a nested continuation");
    };
    assert_eq!(decisions.len(), 2);
    install_nested_application_resume(
        &events,
        decisions,
        &two_pipeline_presentations(),
        &first.resume,
    )
    .await
    .expect("installed both continuations");
}

fn only_interrupt_id(result: &Value) -> String {
    nested_application_interrupt_ids(result)
        .expect("a pause")
        .iter()
        .next()
        .expect("interrupt id")
        .clone()
}

/// One node event, the shape a child's `llm` node puts on the channel.
fn node_event(text: &str) -> Event {
    let mut event = Event::new("child-node");
    event.set_content(Content::new("assistant").with_text(text));
    event
}

/// #990 review 5 — no node event is ever attributed to the WRONG call.
///
/// The channel belongs to the tool, not to one call, and `drain_child` returns
/// as soon as an interrupt arrives. Two rules keep that safe and this pins the
/// first: whatever is already queued when a call STARTS belongs to an earlier
/// call that paused, so it is discarded rather than stamped with this call's
/// invocation and function-call ids. The second rule — the pause forwards what
/// its OWN run produced before it returns — is the `try_recv` sweep on the
/// interrupt path, and the test below proves its consequence: nothing an
/// earlier call left behind ever reappears.
#[tokio::test(flavor = "current_thread")]
async fn a_node_event_queued_before_a_call_is_never_attributed_to_it() {
    let mut harness = harness(REVIEW_PIPELINE);
    harness
        .node_events
        .send("review", None, node_event("an earlier call's progress"))
        .await
        .expect("queued node event");

    let paused = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("paused child");
    assert!(nested_application_interrupt_ids(&paused).is_some());

    let forwarded = persisted(&mut harness.events);
    assert!(
        !forwarded
            .iter()
            .any(|event| event
                .content()
                .is_some_and(|content| content.parts.iter().any(|part| matches!(
                    part,
                    Part::Text { text } if text == "an earlier call's progress"
                )))),
        "a call forwarded a node event that was queued before it started"
    );
    // The pause itself still reached the parent — the discard is a filter on
    // stale progress, not on the card.
    assert!(
        forwarded
            .iter()
            .any(|event| event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY)),
        "discarding stale progress must not swallow the pause"
    );
}

/// The other half: what one call did NOT drain must not be attributed to the
/// next call of the same tool.
#[tokio::test(flavor = "current_thread")]
async fn a_later_call_never_replays_an_earlier_calls_node_events() {
    let mut harness = harness(PLAIN_PIPELINE);
    // Queued but never claimed — the sender outlives any one call, which is
    // exactly the hazard.
    harness
        .node_events
        .send("decide", None, node_event("stale progress"))
        .await
        .expect("queued node event");
    // A call that consumes it, and a SECOND call that must not see it again.
    let _first = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("first call");
    let _drained = persisted(&mut harness.events);

    harness
        .node_events
        .send("decide", None, node_event("stale progress"))
        .await
        .expect("queued node event");
    // The second call starts by discarding whatever the first left behind.
    let _second = harness
        .tool
        .execute(second_call_context(), json!({"task": "ship it"}))
        .await
        .expect("second call");
    let forwarded = persisted(&mut harness.events);
    assert!(
        !forwarded
            .iter()
            .any(|event| event
                .content()
                .is_some_and(|content| content.parts.iter().any(|part| matches!(
                    part,
                    Part::Text { text } if text == "stale progress"
                )))),
        "a later call replayed an earlier call's node event under its own identity"
    );
}

const RECURSIVE_REVIEW_ROOT: &str = r"
state: {input: str, messages: list, verdict: str}
entry_point: delegate
nodes:
  - id: delegate
    type: agent
    tool: review-child
    input_mapping: {task: {type: variable, value: input}}
    output: [verdict]
    transition: END
";

struct RecursiveReviewResolver {
    child: PipelineDefinition,
}

impl super::graph::PipelineApplicationResolver for RecursiveReviewResolver {
    fn resolve(
        &self,
        selection: &super::graph::PipelineApplicationSelection,
        checkpointer: Arc<dyn adk_rust::graph::Checkpointer>,
    ) -> Result<super::graph::ResolvedApplicationParticipant, super::graph::ApplicationExecutionError>
    {
        if selection.alias() != "review-child" {
            return Err(super::graph::ApplicationExecutionError::Unavailable);
        }
        let graph = self
            .child
            .compile_subgraph_with_runtime(checkpointer, &PipelineNodeRuntimes::default())
            .map_err(|_| super::graph::ApplicationExecutionError::Unavailable)?;
        Ok(super::graph::ResolvedApplicationParticipant::Pipeline {
            graph: Arc::new(graph),
            variable_types: self.child.declared_variable_types(),
            events: None,
            display_name: "review-child".to_owned(),
            static_pauses: self.child.static_pause_catalog(),
            printer_pauses: self.child.printer_pause_catalog(),
        })
    }
}

fn recursive_review_harness() -> Harness {
    saved_child_harness(RECURSIVE_REVIEW_ROOT, REVIEW_PIPELINE)
}

fn saved_child_harness(root_yaml: &str, child_yaml: &str) -> Harness {
    use super::pipeline::composition::{PipelineCheckpointCatalog, PipelineCheckpointRevision};
    let child = PipelineDefinition::from_yaml(child_yaml).unwrap();
    let root = PipelineDefinition::from_yaml(root_yaml).unwrap();
    let catalog = PipelineCheckpointCatalog {
        root: Some(PipelineCheckpointRevision {
            application_id: ApplicationId::from_test_number(31),
            version_id: ApplicationVersionId::from_test_number(41),
            definition_digest: root.definition_digest(),
        }),
        descendants: std::collections::BTreeMap::from([(
            "delegate".to_owned(),
            PipelineCheckpointRevision {
                application_id: ApplicationId::from_test_number(51),
                version_id: ApplicationVersionId::from_test_number(61),
                definition_digest: child.definition_digest(),
            },
        )]),
    };
    let runtime = PipelineNodeRuntimes::new(
        None,
        None,
        Some(Arc::new(RecursiveReviewResolver { child })),
    )
    .with_checkpoint_catalog(catalog);
    harness_with_runtimes(root_yaml, TOOL_NAME, runtime)
}

/// The parent maps no child variable, so it reads only the child's projected
/// `elitea_response`. Both child branches end the child through `END`.
const RESPONSE_ONLY_ROOT: &str = r"
state: {input: str, messages: list, reply: str}
entry_point: delegate
nodes:
  - id: delegate
    type: agent
    tool: review-child
    input_mapping: {task: {type: variable, value: input}}
    output: [reply]
    transition: END
";

const TWO_TERMINAL_BRANCH_CHILD: &str = r#"
state: {input: str, messages: list, verdict: str}
entry_point: pick
nodes:
  - id: pick
    type: router
    condition: "{{ input }}"
    routes: [left, right]
    default_output: right
    input: [input]
  - id: left
    type: state_modifier
    template: "LEFT"
    output: [verdict]
    transition: END
  - id: right
    type: state_modifier
    template: "RIGHT"
    output: [verdict]
    transition: END
"#;

const SHARED_NODE_CHILD: &str = r#"
state: {input: str, messages: list, picked: str, verdict: str}
entry_point: pick
nodes:
  - id: pick
    type: router
    condition: "{{ input }}"
    routes: [left, right]
    default_output: right
    input: [input]
  - id: left
    type: state_modifier
    template: "LEFT"
    output: [picked]
    transition: finish
  - id: right
    type: state_modifier
    template: "RIGHT"
    output: [picked]
    transition: finish
  - id: finish
    type: state_modifier
    template: "{{ picked }} DONE"
    input: [picked]
    output: [verdict]
    transition: END
"#;

const LOOP_TO_ENTRY_CHILD: &str = r#"
state: {input: str, messages: list, visited: str, verdict: str}
entry_point: gate
nodes:
  - id: gate
    type: router
    condition: "{% if visited %}finish{% else %}mark{% endif %}"
    routes: [mark, finish]
    default_output: finish
    input: [visited]
  - id: mark
    type: state_modifier
    template: "ONCE"
    output: [visited]
    transition: gate
  - id: finish
    type: state_modifier
    template: "{{ visited }} {{ input }}"
    input: [visited, input]
    output: [verdict]
    transition: END
"#;

#[tokio::test(flavor = "current_thread")]
async fn a_parent_receives_the_result_of_a_saved_child_whose_branches_converge() {
    for (child, task, expected) in [
        (SHARED_NODE_CHILD, "left", "LEFT DONE"),
        (SHARED_NODE_CHILD, "right", "RIGHT DONE"),
        (LOOP_TO_ENTRY_CHILD, "ship it", "ONCE ship it"),
    ] {
        let harness = saved_child_harness(RESPONSE_ONLY_ROOT, child);
        let result = harness
            .tool
            .execute(context(), json!({"task": task}))
            .await
            .expect("the parent pipeline must run");
        assert_eq!(result, json!({"response": expected}));
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_parent_receives_the_result_of_a_saved_child_whose_branches_both_end() {
    for (task, expected) in [("left", "LEFT"), ("right", "RIGHT")] {
        let harness = saved_child_harness(RESPONSE_ONLY_ROOT, TWO_TERMINAL_BRANCH_CHILD);
        let result = harness
            .tool
            .execute(context(), json!({"task": task}))
            .await
            .expect("the parent pipeline must run");
        assert_eq!(result, json!({"response": expected}));
    }
}

#[tokio::test(flavor = "current_thread")]
async fn deeper_ordinary_parent_pipeline_resumes_from_a_new_tool_with_exact_family() {
    let mut original = recursive_review_harness();
    let paused = original
        .tool
        .execute(context(), json!({"task":"ship it"}))
        .await
        .unwrap();
    let interrupt_id = nested_application_interrupt_ids(&paused)
        .unwrap()
        .iter()
        .next()
        .unwrap()
        .clone();
    let mut events = vec![root_call_event()];
    events.extend(persisted(&mut original.events));
    let pause = pause_event(&events);
    let pending: Value =
        serde_json::from_str(&pause.provider_metadata[PIPELINE_TOOL_PENDING_METADATA_KEY]).unwrap();
    assert_eq!(
        pending["schema_revision"],
        "elitea.pipeline-tool-pending.v2"
    );
    assert_eq!(
        pending["descendant_checkpoints"][0]["thread_id"],
        format!("{CONVERSATION_THREAD}/{CALL_ID}/delegate")
    );
    let original_id = pending["descendant_checkpoints"][0]["checkpoint_id"].clone();
    assert!(original_id.as_str().is_some_and(|id| !id.is_empty()));
    drop(original);
    let replacement = recursive_review_harness();
    answer(&replacement, &events, &interrupt_id, "approve", "").await;
    let result = replacement
        .tool
        .execute(context(), json!({"task":"ship it"}))
        .await
        .unwrap();
    assert_eq!(result, json!({"response":"APPROVED ship it"}));
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // Preserve ordered real producer, projector, after-resume, and later-original-batch assertions.
async fn static_saved_pipeline_produces_authorized_inventory_and_resumes_after_once() {
    use super::application_pipeline::static_pipeline_tool_pause;
    use super::application_tools::install_static_application_resume;
    use super::graph::static_tool_pause::parse_static_tool_decisions;
    use super::pipeline::composition::{PipelineCheckpointCatalog, PipelineCheckpointRevision};
    let yaml = "interrupt_after: [tick]\nstate: {input: str, messages: list, count: {type: int, value: 0}, verdict: str}\nentry_point: tick\nnodes:\n  - id: tick\n    type: state_modifier\n    template: '{{ count + 1 }}'\n    input: [count]\n    output: [count]\n    transition: report\n  - id: report\n    type: state_modifier\n    template: 'COUNT {{ count }}'\n    input: [count]\n    output: [verdict]\n    transition: END\n";
    let definition = PipelineDefinition::from_yaml(yaml).unwrap();
    let runtimes =
        PipelineNodeRuntimes::default().with_checkpoint_catalog(PipelineCheckpointCatalog {
            root: Some(PipelineCheckpointRevision {
                application_id: ApplicationId::from_test_number(31),
                version_id: ApplicationVersionId::from_test_number(41),
                definition_digest: definition.definition_digest(),
            }),
            descendants: std::collections::BTreeMap::new(),
        });
    let mut h = harness_with_runtimes(yaml, TOOL_NAME, runtimes);
    let mut original = root_call_event();
    original.branch = super::events::APPLICATION_BRANCH_ROOT.to_owned();
    h.resume.observe_call_lineage(&original).await.unwrap();
    let paused = h
        .tool
        .execute(context(), json!({"task":"ship it"}))
        .await
        .unwrap();
    let ids = nested_application_interrupt_ids(&paused).unwrap();
    assert_eq!(ids.len(), 1);
    let forwarded = persisted(&mut h.events);
    let event = forwarded
        .iter()
        .find(|event| {
            event
                .provider_metadata
                .contains_key(PIPELINE_TOOL_PENDING_METADATA_KEY)
        })
        .unwrap();
    let pause = static_pipeline_tool_pause(event).unwrap().unwrap();
    assert!(pause.thread_id.contains("/static-v1:"));
    let stored = serde_json::to_vec(event).unwrap();
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        SensitiveToolCatalog::default(),
        presentations(),
    )
    .unwrap();
    projector.start(chrono::Utc::now()).unwrap();
    projector.project(&original).unwrap();
    let mut batch = projector
        .project(event)
        .unwrap()
        .into_iter()
        .collect::<Vec<_>>();
    // No result rides the stream: the turn ends at EOS as a completed result
    // with the inventory, never as a pause the lifecycle has no card for.
    assert!(batch.iter().all(|event| event.r#type != "full_message"));
    assert!(projector.has_static_tool_pause() && !projector.is_paused());
    batch.extend(
        projector
            .finish_after_eos(
                CompletedAgentBrowserOutput::ordinary(String::new(), "thread".to_owned()).unwrap(),
                chrono::Utc::now(),
            )
            .unwrap(),
    );
    // The publisher admits exactly one result-bearing event per execution: the
    // root's inventory message, never a second one from the paused child.
    let results = batch
        .iter()
        .filter(|event| event.r#type == "full_message")
        .collect::<Vec<_>>();
    assert_eq!(results.len(), 1);
    assert_eq!(
        String::from_utf8(results[0].content.clone()).unwrap(),
        serde_json::to_string(super::graph::static_pause::STATIC_PAUSE_MESSAGE).unwrap()
    );
    let rendered = batch
        .into_iter()
        .map(|event| {
            String::from_utf8(
                crate::protocol::node_event::encode_current_node_event_json(&event).unwrap(),
            )
            .unwrap()
        })
        .collect::<Vec<_>>();
    assert!(
        rendered
            .iter()
            .any(|event| event.contains("pipeline_static_tools_v1"))
    );
    assert!(rendered.iter().all(|event| {
        !event.contains(super::application_pipeline::STATIC_TOOL_THREAD_METADATA_KEY)
            && !event.contains(PIPELINE_TOOL_PENDING_METADATA_KEY)
            && !event.contains("arguments_digest")
    }));
    let meta = serde_json::Map::from_iter([(
        "pipeline_static_tool_resume_v1".to_owned(),
        json!({"revision":1,"decisions":[{"pause_id":pause.pause_id,"child_thread_id":pause.thread_id,"tool_call_id":CALL_ID,"action":"continue","value":"finish once"}]}),
    )]);
    let decisions = parse_static_tool_decisions(&meta).unwrap().unwrap();
    let mut events = vec![original.clone()];
    events.extend(forwarded);
    install_static_application_resume(&events, decisions, &presentations(), &h.resume)
        .await
        .unwrap();
    let mut replay = turn_root_call_event("replayed-static-call", "resumed-static-turn");
    replay.branch = super::events::APPLICATION_BRANCH_ROOT.to_owned();
    replay.llm_response.provider_metadata = Some(
        json!({"elitea.application.replay_batch.v1":{"event_id":original.id,"interrupt_ids":ids,"call_ordinals":{CALL_ID:1}}}),
    );
    h.resume.observe_call_lineage(&replay).await.unwrap();
    assert_eq!(
        h.tool
            .execute(
                turn_context("resumed-static-turn"),
                json!({"task":"ship it"})
            )
            .await
            .unwrap(),
        json!({"response":"COUNT 1"})
    );
    assert_eq!(serde_json::to_vec(&events[1]).unwrap(), stored);
    // A later ordinary batch can reuse the provider call ID but must get a different family.
    let mut later = turn_root_call_event("later-original-batch", "later-static-turn");
    later.branch = super::events::APPLICATION_BRANCH_ROOT.to_owned();
    h.resume.observe_call_lineage(&later).await.unwrap();
    assert!(
        nested_application_interrupt_ids(
            &h.tool
                .execute(turn_context("later-static-turn"), json!({"task":"ship it"}))
                .await
                .unwrap()
        )
        .is_some()
    );
    let later_events = persisted(&mut h.events);
    let later_pause = later_events
        .iter()
        .find_map(|event| static_pipeline_tool_pause(event).unwrap())
        .unwrap();
    assert_ne!(pause.thread_id, later_pause.thread_id);
    assert_ne!(pause.pause_id, later_pause.pause_id);
}

/// #3424: a saved pipeline whose Printer prints a fixed text, then answers
/// with the reply it was continued with.
const PRINTER_PIPELINE: &str = r#"
state: {input: str, messages: list, verdict: str}
entry_point: show
nodes:
  - id: show
    type: printer
    input_mapping:
      printer: {type: fixed, value: "Summary ready"}
    transition: report
  - id: report
    type: state_modifier
    template: "PRINTED {{ input }}"
    input: [input]
    output: [verdict]
    transition: END
"#;

/// #3424: a pipeline whose Printer runs only when the task is `show`; any
/// other task routes past it to `skip`.
const ROUTED_PRINTER_PIPELINE: &str = r#"
state: {input: str, messages: list, verdict: str}
entry_point: route
nodes:
  - id: route
    type: router
    condition: '{{ input }}'
    routes: [show, skip]
    default_output: skip
    input: [input]
  - id: show
    type: printer
    input_mapping:
      printer: {type: fixed, value: "Summary ready"}
    transition: END
  - id: skip
    type: state_modifier
    template: "SKIPPED {{ input }}"
    input: [input]
    output: [verdict]
    transition: END
"#;

/// #3424 owner decision: a pipeline with a Printer, called by an Agent node
/// beneath a pipeline root, starts and runs as before; only a call that
/// reaches the Printer fails, with the refusal that names it.
#[tokio::test]
async fn a_printer_pipeline_beneath_a_pipeline_root_is_refused_only_when_the_printer_is_reached() {
    let runtimes = PipelineNodeRuntimes::default();
    let skipped = harness_with_parent(
        ROUTED_PRINTER_PIPELINE,
        TOOL_NAME,
        runtimes.clone(),
        Some(HARNESS_DEFINITION),
        true,
    );
    let answered = skipped
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("a call that never reaches the Printer completes");
    assert_eq!(answered, json!({"response": "SKIPPED ship it"}));

    let reached = harness_with_parent(
        ROUTED_PRINTER_PIPELINE,
        TOOL_NAME,
        runtimes,
        Some(HARNESS_DEFINITION),
        true,
    );
    let refused = reached
        .tool
        .execute(context(), json!({"task": "show"}))
        .await
        .expect("a reached Printer is a named tool error, not a failure");
    assert_eq!(
        refused["failure"]["code"],
        super::application_pipeline::PRINTER_PAUSE_UNSUPPORTED_CODE,
        "{refused}"
    );
    assert_eq!(refused["failure"]["retryable"], false, "{refused}");
    let message = refused["error"].as_str().unwrap();
    assert!(message.contains("Printer node 'show'"), "{message}");
    assert!(
        message.contains("Agent node of another pipeline"),
        "{message}"
    );
    assert!(
        !message.contains("nested agent execution failed"),
        "{message}"
    );
}

/// #3424 review: an ordinary Agent's call of a Printer pipeline with no call
/// lineage to bind a card to still starts. A call that routes past the
/// Printer completes; one that reaches it is refused by name.
#[tokio::test]
async fn a_printer_pipeline_call_without_a_lineage_runs_and_is_refused_only_at_the_printer() {
    let skipped = harness(ROUTED_PRINTER_PIPELINE);
    let answered = skipped
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("a call that never reaches the Printer completes");
    assert_eq!(answered, json!({"response": "SKIPPED ship it"}));

    let reached = harness(ROUTED_PRINTER_PIPELINE);
    let refused = reached
        .tool
        .execute(context(), json!({"task": "show"}))
        .await
        .expect("a reached Printer is a named tool error, not a failure");
    assert_eq!(
        refused["failure"]["code"],
        super::application_pipeline::PRINTER_PAUSE_UNSUPPORTED_CODE,
        "{refused}"
    );
    let message = refused["error"].as_str().unwrap();
    assert!(message.contains("Printer node 'show'"), "{message}");
}

/// The printer pipeline as an ordinary Agent's tool, with the checkpoint
/// catalog every admitted pipeline tool carries.
fn printer_harness() -> Harness {
    use super::pipeline::composition::{PipelineCheckpointCatalog, PipelineCheckpointRevision};
    let definition = PipelineDefinition::from_yaml(PRINTER_PIPELINE).unwrap();
    let runtimes =
        PipelineNodeRuntimes::default().with_checkpoint_catalog(PipelineCheckpointCatalog {
            root: Some(PipelineCheckpointRevision {
                application_id: ApplicationId::from_test_number(31),
                version_id: ApplicationVersionId::from_test_number(41),
                definition_digest: definition.definition_digest(),
            }),
            descendants: std::collections::BTreeMap::new(),
        });
    harness_with_runtimes(PRINTER_PIPELINE, TOOL_NAME, runtimes)
}

/// Project the parent's call and the child's pause as the Agent's turn, and
/// return the turn's rendered browser events and its one result text.
fn project_printer_turn(original: &Event, pause: &Event) -> (Vec<String>, String) {
    let mut projector = AgentEventProjector::with_tool_catalogs(
        AgentEventProjectionContext::fixture(json!({})),
        SensitiveToolCatalog::default(),
        presentations(),
    )
    .unwrap();
    projector.start(chrono::Utc::now()).unwrap();
    projector.project(original).unwrap();
    let mut batch = projector
        .project(pause)
        .unwrap()
        .into_iter()
        .collect::<Vec<_>>();
    assert!(projector.has_static_tool_pause() && !projector.is_paused());
    batch.extend(
        projector
            .finish_after_eos(
                CompletedAgentBrowserOutput::ordinary(String::new(), "thread".to_owned()).unwrap(),
                chrono::Utc::now(),
            )
            .unwrap(),
    );
    let results = batch
        .iter()
        .filter(|event| event.r#type == "full_message")
        .map(|event| String::from_utf8(event.content.clone()).unwrap())
        .collect::<Vec<_>>();
    assert_eq!(results.len(), 1, "one result-bearing event per execution");
    let rendered = batch
        .into_iter()
        .map(|event| {
            String::from_utf8(
                crate::protocol::node_event::encode_current_node_event_json(&event).unwrap(),
            )
            .unwrap()
        })
        .collect();
    (rendered, results[0].clone())
}

/// #3424 regression: an Agent calls a pipeline whose Printer pauses. The pause
/// reaches the Agent's chat as a static tool card whose answer is the printed
/// text, the person replies, and the pipeline resumes after the Printer. It
/// failed with "the nested agent execution failed" before.
#[tokio::test]
async fn an_agent_called_pipeline_printer_pause_is_a_card_and_resumes_on_the_reply() {
    use super::application_pipeline::static_pipeline_tool_pause;
    use super::application_tools::install_static_application_resume;
    use super::graph::static_tool_pause::parse_static_tool_decisions;
    let mut h = printer_harness();
    let mut original = root_call_event();
    original.branch = super::events::APPLICATION_BRANCH_ROOT.to_owned();
    h.resume.observe_call_lineage(&original).await.unwrap();
    let paused = h
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("a Printer pause is a pause, not a failure");
    assert!(!paused.to_string().contains("nested agent execution failed"));
    let ids = nested_application_interrupt_ids(&paused).expect("the call reports its pause");
    assert_eq!(ids.len(), 1);
    let forwarded = persisted(&mut h.events);
    let event = forwarded
        .iter()
        .find(|event| {
            event
                .provider_metadata
                .contains_key(PIPELINE_TOOL_PENDING_METADATA_KEY)
        })
        .expect("the pause reaches the parent's event channel");
    let pause = static_pipeline_tool_pause(event).unwrap().unwrap();
    assert!(ids.contains(&pause.pause_id));
    assert_eq!(pause.public_proof["node_name"], "show");
    assert_eq!(pause.public_proof["kind"], "after");
    assert_eq!(pause.public_proof["pending_nodes"], json!(["show_reset"]));
    let printed = pause.printer_output.clone().expect("the Printer's text");
    assert!(printed.starts_with("Summary ready"), "{printed}");
    let (rendered, result) = project_printer_turn(&original, event);
    assert_eq!(result, serde_json::to_string(&printed).unwrap());
    assert!(
        rendered
            .iter()
            .any(|event| event.contains("pipeline_static_tools_v1"))
    );
    assert!(rendered.iter().all(|event| {
        !event.contains(PIPELINE_TOOL_PENDING_METADATA_KEY) && !event.contains("arguments_digest")
    }));
    // The person's reply, as Main sends it for the card's pause.
    let meta = serde_json::Map::from_iter([(
        "pipeline_static_tool_resume_v1".to_owned(),
        json!({"revision":1,"decisions":[{"pause_id":pause.pause_id,"child_thread_id":pause.thread_id,"tool_call_id":CALL_ID,"action":"continue","value":"looks good"}]}),
    )]);
    let decisions = parse_static_tool_decisions(&meta).unwrap().unwrap();
    let mut events = vec![original.clone()];
    events.extend(forwarded);
    install_static_application_resume(&events, decisions, &presentations(), &h.resume)
        .await
        .unwrap();
    let mut replay = turn_root_call_event("replayed-printer-call", "resumed-printer-turn");
    replay.branch = super::events::APPLICATION_BRANCH_ROOT.to_owned();
    replay.llm_response.provider_metadata = Some(
        json!({"elitea.application.replay_batch.v1":{"event_id":original.id,"interrupt_ids":ids,"call_ordinals":{CALL_ID:1}}}),
    );
    h.resume.observe_call_lineage(&replay).await.unwrap();
    let resumed = h
        .tool
        .execute(
            turn_context("resumed-printer-turn"),
            json!({"task": "ship it"}),
        )
        .await
        .expect("the pipeline resumes after its Printer");
    assert!(
        resumed["response"]
            .as_str()
            .is_some_and(|text| text.starts_with("PRINTED")),
        "{resumed}"
    );
    assert!(nested_application_interrupt_ids(&resumed).is_none());
}

/// #3424: a Printer of a pipeline that the called pipeline runs has no card
/// through an Agent's tool call: the call ends as a tool error that names the
/// Printer, never the generic nested failure.
#[tokio::test(flavor = "current_thread")]
async fn a_nested_printer_pause_is_refused_by_name() {
    const PRINTER_CHILD: &str = r#"
state: {input: str, messages: list, verdict: str}
entry_point: show
nodes:
  - id: show
    type: printer
    input_mapping:
      printer: {type: fixed, value: "child ready"}
    transition: END
"#;
    let mut harness = saved_child_harness(RESPONSE_ONLY_ROOT, PRINTER_CHILD);
    let result = harness
        .tool
        .execute(context(), json!({"task": "ship it"}))
        .await
        .expect("a named tool error, not a failed call");
    assert_eq!(
        result["failure"]["code"],
        super::application_pipeline::PRINTER_PAUSE_UNSUPPORTED_CODE,
        "{result}"
    );
    assert_eq!(result["failure"]["retryable"], json!(false));
    let message = result["error"].as_str().unwrap();
    assert!(message.contains("Printer node 'show'"), "{message}");
    assert!(!message.contains("nested agent execution failed"));
    assert!(nested_application_interrupt_ids(&result).is_none());
    assert!(
        persisted(&mut harness.events)
            .iter()
            .all(|event| !event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY)),
        "no card is shown for a pause nothing could answer"
    );
}

/// A child that takes the root session writer for one "append" and parks on
/// its I/O (a gate), the shape of a model-scope append mid-transaction.
struct WriterHoldingChild {
    writer: Arc<tokio::sync::Mutex<()>>,
    locked: Arc<tokio::sync::Notify>,
    io: std::sync::Mutex<Option<tokio::sync::oneshot::Receiver<()>>>,
}

#[async_trait::async_trait]
impl adk_rust::Agent for WriterHoldingChild {
    fn name(&self) -> &'static str {
        "review-pipeline"
    }

    fn description(&self) -> &'static str {
        "writer-holding child fixture"
    }

    fn sub_agents(&self) -> &[Arc<dyn adk_rust::Agent>] {
        &[]
    }

    async fn run(
        &self,
        _ctx: Arc<dyn adk_rust::InvocationContext>,
    ) -> adk_rust::Result<adk_rust::EventStream> {
        let writer = Arc::clone(&self.writer);
        let locked = Arc::clone(&self.locked);
        let io = self
            .io
            .lock()
            .expect("io gate")
            .take()
            .expect("one child run");
        Ok(Box::pin(async_stream::stream! {
            let held = writer.lock().await;
            locked.notify_one();
            let _ = io.await;
            drop(held);
            if false {
                yield Ok(Event::new("never"));
            }
        }))
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_full_parent_channel_never_strands_a_child_holding_the_root_writer() {
    const FLOOD: usize = 70;
    let Harness {
        tool,
        mut events,
        node_events,
        parent_probe,
        ..
    } = harness(PLAIN_PIPELINE);
    let writer = Arc::new(tokio::sync::Mutex::new(()));
    let locked = Arc::new(tokio::sync::Notify::new());
    let (io_done, io) = tokio::sync::oneshot::channel();
    let agent: Arc<dyn adk_rust::Agent> = Arc::new(WriterHoldingChild {
        writer: Arc::clone(&writer),
        locked: Arc::clone(&locked),
        io: std::sync::Mutex::new(Some(io)),
    });
    let ctx = context();
    let invocation_id = format!("pipeline-child:{}", ctx.function_call_id());
    let thread_id = format!("{CONVERSATION_THREAD}/{}", ctx.function_call_id());
    let child_context = Arc::new(
        super::application_tools::ApplicationToolInvocationContext::for_pipeline(
            Arc::clone(&ctx),
            Arc::clone(&agent),
            Content::new("user").with_text("review"),
            invocation_id.clone(),
            thread_id.clone(),
        ),
    );
    let checkpointer = adk_rust::graph::MemoryCheckpointer::new();
    let arguments = json!({"input": "ship it"});
    let received = std::sync::atomic::AtomicUsize::new(0);

    let drain = tool.drain_child_for_test(
        ctx.as_ref(),
        agent,
        child_context,
        &invocation_id,
        &thread_id,
        &checkpointer,
        &arguments,
    );
    // The parent's Runner: persists every forwarded event under the root writer.
    let consumer = async {
        while received.load(std::sync::atomic::Ordering::SeqCst) < FLOOD {
            let Some(_signal) = events.recv().await else {
                break;
            };
            received.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
            let _persisted = writer.lock().await;
        }
    };
    let flood = async {
        locked.notified().await;
        for index in 0..FLOOD {
            let mut event = Event::with_id(format!("node-{index}"), INVOCATION_ID);
            event.author = "review-pipeline".to_owned();
            event.set_content(Content::new("model").with_text("progress"));
            node_events
                .send_routed_application_event(event)
                .await
                .expect("queue node event");
        }
        // Precondition: the consumer waits on the writer the child holds and
        // the parent channel is full, so the next forward blocks.
        let filled = tokio::time::timeout(std::time::Duration::from_secs(5), async {
            while received.load(std::sync::atomic::Ordering::SeqCst) == 0
                || parent_probe.capacity() > 0
            {
                tokio::task::yield_now().await;
            }
        })
        .await;
        assert!(
            filled.is_ok(),
            "precondition: the parent channel never filled"
        );
        io_done.send(()).expect("complete the child's I/O");
    };
    let outcome = tokio::time::timeout(
        std::time::Duration::from_secs(10),
        Box::pin(async { tokio::join!(drain, consumer, flood).0 }),
    )
    .await;
    let Ok(result) = outcome else {
        panic!(
            "self-deadlock: the child was left suspended holding the root writer while \
             the full parent channel blocked its forward"
        );
    };
    assert_eq!(
        result.expect("drain completes"),
        json!({"response": "No response from pipeline"})
    );
    assert_eq!(received.load(std::sync::atomic::Ordering::SeqCst), FLOOD);
}

/// FU-291: the durable source of a fan-out member's pipeline tool calls.
mod durable_member_calls {
    use super::*;
    use crate::agents::application_tools::{MemberToolPipelines, with_member_tool_pipelines};
    use crate::agents::graph::node_recovery::NodeRecoveryPolicy;
    use crate::agents::graph::node_recovery_runtime::{
        NodeAttemptActivation, NodeAttemptJournal, NodeRecoveryFactory,
    };
    use crate::agents::graph::tool_pipeline_threads::{
        AdmittedToolPipeline, TOOL_PIPELINE_LIMIT_CODE, ToolPipelineAdmission, ToolPipelineThreads,
        proved_durable_tool_thread, tool_pipeline_thread,
    };
    use adk_rust::graph::{Checkpoint, Checkpointer, GraphError, MemoryCheckpointer};
    use std::sync::atomic::{AtomicUsize, Ordering};

    const AGENT_THREAD: &str = "m1:member/agent";

    /// The nested thread's store: counts every save.
    struct Store {
        inner: MemoryCheckpointer,
        saves: AtomicUsize,
    }

    #[async_trait::async_trait]
    impl Checkpointer for Store {
        async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
            self.saves.fetch_add(1, Ordering::SeqCst);
            self.inner.save(checkpoint).await
        }
        async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.inner.load(thread).await
        }
        async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.inner.load_by_id(id).await
        }
        async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
            self.inner.list(thread).await
        }
        async fn delete(&self, thread: &str) -> Result<(), GraphError> {
            self.inner.delete(thread).await
        }
    }

    #[async_trait::async_trait]
    impl NodeRecoveryFactory for Store {
        async fn open(
            &self,
            _: &NodeAttemptActivation,
            _: &NodeRecoveryPolicy,
        ) -> Result<NodeAttemptJournal, GraphError> {
            Err(GraphError::CheckpointError("unused".to_owned()))
        }
    }

    /// The member family stand-in: one store, every admission counted, the
    /// first `transient` admissions failing as a held writer table does.
    struct Admission {
        threads: Arc<ToolPipelineThreads>,
        store: Arc<Store>,
        calls: AtomicUsize,
        transient: AtomicUsize,
        /// What the first `transient` admissions fail with.
        failure: &'static str,
        limit: bool,
        /// FU-338: the stamp the ledger holds for the thread, when set;
        /// otherwise the admission stamps the digest it is given.
        stamp: std::sync::Mutex<Option<Held>>,
    }

    /// The stamp a ledger holds: a digest, or none.
    #[derive(Clone, Copy)]
    struct Held(Option<[u8; 32]>);

    fn admission(transient: usize, limit: bool) -> Arc<Admission> {
        admission_on(2, transient, "checkpoint.storage_unavailable: held", limit)
    }

    fn admission_on(
        static_threads: usize,
        transient: usize,
        failure: &'static str,
        limit: bool,
    ) -> Arc<Admission> {
        Arc::new(Admission {
            threads: Arc::new(ToolPipelineThreads::new(static_threads)),
            store: Arc::new(Store {
                inner: MemoryCheckpointer::new(),
                saves: AtomicUsize::new(0),
            }),
            calls: AtomicUsize::new(0),
            transient: AtomicUsize::new(transient),
            failure,
            limit,
            stamp: std::sync::Mutex::new(None),
        })
    }

    #[async_trait::async_trait]
    impl ToolPipelineAdmission for Admission {
        fn tool_threads(&self) -> Arc<ToolPipelineThreads> {
            Arc::clone(&self.threads)
        }
        async fn admit_tool_pipeline(
            &self,
            agent_thread: &str,
            lineage: &crate::agents::application_pipeline::PipelineToolCallLineage,
            definition_sha256: Option<[u8; 32]>,
            descendant_paths: &[String],
        ) -> Result<AdmittedToolPipeline, GraphError> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            if self
                .transient
                .try_update(Ordering::SeqCst, Ordering::SeqCst, |left| {
                    left.checked_sub(1)
                })
                .is_ok()
            {
                return Err(GraphError::CheckpointError(self.failure.to_owned()));
            }
            if self.limit {
                return Err(GraphError::CheckpointError(format!(
                    "{TOOL_PIPELINE_LIMIT_CODE}: bound"
                )));
            }
            let thread_id = tool_pipeline_thread(agent_thread, lineage)?;
            let held = *self.stamp.lock().unwrap();
            if let Some(mut admitted) = self.threads.admitted(&thread_id, agent_thread) {
                if let Some(Held(stamp)) = held {
                    admitted.definition_sha256 = stamp;
                }
                return Ok(admitted);
            }
            let admitted = AdmittedToolPipeline {
                thread_id,
                agent_thread: agent_thread.to_owned(),
                writer: self.store.clone(),
                parallel_authority: None,
                definition_sha256: held.map_or(definition_sha256, |Held(stamp)| stamp),
                descendant_paths: descendant_paths.iter().cloned().collect(),
            };
            self.threads.check_room()?;
            self.threads.register(admitted.clone());
            Ok(admitted)
        }
    }

    async fn call(harness: &Harness, admission: &Arc<Admission>) -> adk_rust::Result<Value> {
        with_member_tool_pipelines(
            MemberToolPipelines {
                admission: Some(admission.clone()),
                agent_thread: AGENT_THREAD.to_owned(),
                parent_scope: None,
                parallel_binding: None,
            },
            harness.tool.execute(context(), json!({"task": "ship it"})),
        )
        .await
    }

    fn nested_thread() -> String {
        tool_pipeline_thread(
            AGENT_THREAD,
            &crate::agents::application_pipeline::PipelineToolCallLineage::from_call(
                &root_call_event(),
                0,
            )
            .unwrap(),
        )
        .unwrap()
    }

    /// D-3/D-4: inside a member the call runs on the nested thread its family
    /// admitted for the captured lineage, and every event it sends names that
    /// thread with the receipt the member's projector re-derives it from (C1).
    #[tokio::test(flavor = "current_thread")]
    async fn a_member_call_runs_on_its_admitted_nested_thread_with_its_receipt() {
        let mut harness = harness(PLAIN_PIPELINE);
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let admission = admission(0, false);
        let result = call(&harness, &admission).await.unwrap();
        assert_eq!(result, json!({"response": "HANDLED ship it"}));
        assert_eq!(admission.calls.load(Ordering::SeqCst), 1);
        let thread = nested_thread();
        let row = admission
            .store
            .load(&thread)
            .await
            .unwrap()
            .expect("a durable row");
        assert!(row.pending_nodes.is_empty(), "the nested run finished");
        assert_eq!(row.thread_id, thread);
        assert!(
            admission.threads.admitted(&thread, AGENT_THREAD).is_some(),
            "the call ran only after its thread was admitted"
        );
        // A State Modifier pipeline forwards nothing but its suppressed
        // terminal; whatever a node does send carries the receipt.
        for event in &persisted(&mut harness.events) {
            assert_eq!(
                event
                    .provider_metadata
                    .get(DESCENDANT_CHECKPOINT_THREAD_KEY),
                Some(&thread)
            );
            let (derived, agent) = proved_durable_tool_thread(event).unwrap().unwrap();
            assert_eq!(
                (derived.as_str(), agent.as_str()),
                (thread.as_str(), AGENT_THREAD)
            );
        }
    }

    /// C3: a completed nested thread answers its stored final output, byte for
    /// byte the uninterrupted call's, and is never re-entered or written.
    #[tokio::test(flavor = "current_thread")]
    async fn a_completed_nested_thread_answers_its_stored_result_and_is_never_written() {
        let mut harness = harness(PLAIN_PIPELINE);
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let admission = admission(0, false);
        let first = call(&harness, &admission).await.unwrap();
        let saves = admission.store.saves.load(Ordering::SeqCst);
        let rows = admission.store.list(&nested_thread()).await.unwrap().len();
        persisted(&mut harness.events);

        let again = call(&harness, &admission).await.unwrap();
        assert_eq!(
            serde_json::to_vec(&again).unwrap(),
            serde_json::to_vec(&first).unwrap(),
            "the stored result is the uninterrupted call's"
        );
        assert_eq!(
            admission.store.saves.load(Ordering::SeqCst),
            saves,
            "no write"
        );
        assert_eq!(
            admission.store.list(&nested_thread()).await.unwrap().len(),
            rows
        );
        assert!(persisted(&mut harness.events).is_empty(), "nothing re-ran");
    }

    /// D3: past the member's bound the model reads a typed tool error and
    /// nothing runs.
    #[tokio::test(flavor = "current_thread")]
    async fn a_member_past_its_nested_call_bound_reads_a_typed_tool_error() {
        let mut harness = harness(PLAIN_PIPELINE);
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let admission = admission(0, true);
        let result = call(&harness, &admission).await.unwrap();
        assert_eq!(result["failure"]["code"], TOOL_PIPELINE_LIMIT_CODE);
        assert_eq!(result["failure"]["retryable"], false);
        assert_eq!(admission.store.saves.load(Ordering::SeqCst), 0);
        assert!(persisted(&mut harness.events).is_empty());
    }

    /// FU-338: a nested thread whose first admission stamped another
    /// definition (the pipeline was edited) is refused with its registered
    /// code before any nested work: no row, no event; a thread without a
    /// stamp is refused with its own code.
    #[tokio::test(flavor = "current_thread")]
    async fn a_nested_thread_stamped_for_another_definition_is_refused_before_any_nested_work() {
        for (stamp, code, recoverable) in [
            (
                Some([0xed; 32]),
                "pipeline.recovery.tool_pipeline_definition_changed",
                true,
            ),
            (
                None,
                "pipeline.recovery.tool_pipeline_definition_unproven",
                false,
            ),
        ] {
            let mut harness = harness(PLAIN_PIPELINE);
            harness
                .resume
                .observe_call_lineage(&root_call_event())
                .await
                .unwrap();
            let admission = admission(0, false);
            *admission.stamp.lock().unwrap() = Some(Held(stamp));
            let result = call(&harness, &admission).await.unwrap();
            assert_eq!(result["failure"]["code"], code, "{result}");
            assert_eq!(result["failure"]["recoverable"], recoverable);
            assert_eq!(result["failure"]["retryable"], false);
            assert_eq!(admission.store.saves.load(Ordering::SeqCst), 0, "{code}");
            assert!(
                admission
                    .store
                    .load(&nested_thread())
                    .await
                    .unwrap()
                    .is_none(),
                "{code}: no nested row"
            );
            assert!(persisted(&mut harness.events).is_empty(), "{code}");
        }
    }

    /// FU-338 N5: a call whose saved pipeline Main served without a digest is
    /// refused `unproven` before its admission: it reserves no ledger slot (of
    /// the member's 8), activates no writer and runs nothing.
    #[tokio::test(flavor = "current_thread")]
    async fn a_call_without_main_s_digest_is_refused_before_its_admission() {
        let mut harness = harness_with_definition(
            PLAIN_PIPELINE,
            TOOL_NAME,
            PipelineNodeRuntimes::default(),
            None,
        );
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let admission = admission(0, false);
        let result = call(&harness, &admission).await.unwrap();
        assert_eq!(
            result["failure"]["code"], "pipeline.recovery.tool_pipeline_definition_unproven",
            "{result}"
        );
        assert_eq!(admission.calls.load(Ordering::SeqCst), 0, "not admitted");
        assert_eq!(admission.threads.len(), 0, "no slot");
        assert_eq!(admission.store.saves.load(Ordering::SeqCst), 0);
        assert!(persisted(&mut harness.events).is_empty());
    }

    /// Track D2a: a durable `/pt1:` member call whose pipeline carries a
    /// checkpoint catalog pauses durably at its Printer node and returns a
    /// fan-out card instead of the legacy unsupported refusal.
    #[tokio::test(flavor = "current_thread")]
    async fn a_member_call_that_reaches_a_printer_pauses_with_a_fanout_card() {
        let harness = printer_harness();
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let admission = admission(0, false);
        let result = call(&harness, &admission).await.unwrap();
        let ids = crate::agents::application_tools::nested_application_interrupt_ids(&result)
            .expect("interrupt ids");
        assert_eq!(ids.len(), 1, "{result}");
        let cards = result[crate::agents::application_tools::FANOUT_MEMBER_CARDS_KEY]
            .as_array()
            .expect("fanout cards");
        assert_eq!(cards.len(), 1, "{result}");
        assert_eq!(cards[0]["kind"], "hitl_node", "{result}");
        assert_eq!(
            cards[0]["display"]["guardrail_type"], "pipeline_static",
            "{result}"
        );
        assert_eq!(
            cards[0]["interrupt_id"].as_str(),
            ids.iter().next().map(String::as_str),
            "{result}"
        );
        assert!(admission.store.saves.load(Ordering::SeqCst) >= 1);
    }

    /// #3424 owner decision: a member call of a pipeline that holds a Printer
    /// but routes past it runs as before.
    #[tokio::test(flavor = "current_thread")]
    async fn a_member_call_that_routes_past_a_printer_completes() {
        let harness = harness(super::ROUTED_PRINTER_PIPELINE);
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let admission = admission(0, false);
        let result = call(&harness, &admission).await.unwrap();
        assert_eq!(result, json!({"response": "SKIPPED ship it"}));
    }

    /// FU-338: a completed nested thread whose pipeline changed is refused
    /// typed, since its stored state was projected by the old definition;
    /// nothing nested runs or is written. Unchanged it serves its stored result
    /// (`a_completed_nested_thread_answers_its_stored_result_and_is_never_written`).
    #[tokio::test(flavor = "current_thread")]
    async fn a_completed_nested_thread_whose_pipeline_changed_is_refused_typed() {
        for (stamp, code) in [
            (
                Some([0xed; 32]),
                "pipeline.recovery.tool_pipeline_definition_changed",
            ),
            (None, "pipeline.recovery.tool_pipeline_definition_unproven"),
        ] {
            let mut harness = harness(PLAIN_PIPELINE);
            harness
                .resume
                .observe_call_lineage(&root_call_event())
                .await
                .unwrap();
            let admission = admission(0, false);
            let first = call(&harness, &admission).await.unwrap();
            assert_eq!(first, json!({"response": "HANDLED ship it"}));
            let saves = admission.store.saves.load(Ordering::SeqCst);
            let rows = admission.store.list(&nested_thread()).await.unwrap().len();
            persisted(&mut harness.events);
            *admission.stamp.lock().unwrap() = Some(Held(stamp));
            let again = call(&harness, &admission).await.unwrap();
            assert_eq!(again["failure"]["code"], code, "{again}");
            assert_eq!(admission.store.saves.load(Ordering::SeqCst), saves);
            assert_eq!(
                admission.store.list(&nested_thread()).await.unwrap().len(),
                rows
            );
            assert!(persisted(&mut harness.events).is_empty(), "nothing re-ran");
        }
    }

    /// C2/D-3: a call whose lineage was never captured from its model event
    /// admits nothing and runs nothing.
    #[tokio::test(flavor = "current_thread")]
    async fn a_call_without_its_captured_lineage_admits_and_runs_nothing() {
        let harness = harness(PLAIN_PIPELINE);
        let admission = admission(0, false);
        assert!(call(&harness, &admission).await.is_err());
        assert_eq!(admission.calls.load(Ordering::SeqCst), 0);
        assert_eq!(admission.store.saves.load(Ordering::SeqCst), 0);
    }

    /// C5: a transiently unavailable store is retried in process; past the
    /// attempts it is a retryable dependency failure, never a refusal, and
    /// nothing ran under the nested thread.
    #[tokio::test(flavor = "current_thread")]
    async fn a_transient_store_failure_is_retried_then_answered_retryable() {
        let mut harness = harness(PLAIN_PIPELINE);
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let recovering = admission(2, false);
        assert_eq!(
            call(&harness, &recovering).await.unwrap(),
            json!({"response": "HANDLED ship it"})
        );
        assert_eq!(recovering.calls.load(Ordering::SeqCst), 3);
        persisted(&mut harness.events);

        let unavailable = admission(3, false);
        let result = call(&harness, &unavailable).await.unwrap();
        assert_eq!(unavailable.calls.load(Ordering::SeqCst), 3);
        assert_eq!(result["failure"]["retryable"], true, "{result}");
        assert_eq!(
            result["failure"]["code"], "DEPENDENCY_UNAVAILABLE",
            "{result}"
        );
        assert_eq!(unavailable.store.saves.load(Ordering::SeqCst), 0);
    }

    /// Review 1: a permanent store fault (`checkpoint.storage_failure`, not
    /// retryable by the store's own classification) is refused at once:
    /// never retried, never answered as a retryable dependency failure.
    #[tokio::test(flavor = "current_thread")]
    async fn a_permanent_storage_failure_is_refused_and_never_retried() {
        let mut harness = harness(PLAIN_PIPELINE);
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let broken = admission_on(2, 3, "checkpoint.storage_failure: broken", false);
        let result = call(&harness, &broken).await;
        assert!(result.is_err(), "refused, not answered: {result:?}");
        assert_eq!(broken.calls.load(Ordering::SeqCst), 1, "never retried");
        assert_eq!(broken.store.saves.load(Ordering::SeqCst), 0);
        assert!(persisted(&mut harness.events).is_empty());
    }

    /// Review 3: a pipeline call inside a fan-out member whose family lends no
    /// admission is refused typed; it never runs on the in-memory path.
    #[tokio::test(flavor = "current_thread")]
    async fn a_member_call_without_an_admission_refuses_typed_and_runs_nothing() {
        let mut harness = harness(PLAIN_PIPELINE);
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let result = with_member_tool_pipelines(
            MemberToolPipelines {
                admission: None,
                agent_thread: AGENT_THREAD.to_owned(),
                parent_scope: None,
                parallel_binding: None,
            },
            harness.tool.execute(context(), json!({"task": "ship it"})),
        )
        .await;
        // The Agent reads it as a typed tool error, never a result.
        let report = result.expect("a typed tool error");
        assert_eq!(
            report["failure"]["code"], "UNSUPPORTED_CAPABILITY",
            "{report}"
        );
        assert_eq!(report["failure"]["retryable"], false);
        assert!(report.get("response").is_none(), "{report}");
        // Review C: the precise registered kind and text, not the generic one.
        assert_eq!(
            crate::protocol::output::model_failure(Some(
                crate::agents::application_pipeline::TOOL_THREAD_UNBOUND_CODE
            )),
            crate::protocol::output::RuntimeFailureKind::FanoutAgentToolPipelineUnsupported
        );
        assert_eq!(
            report["failure"]["message"],
            crate::protocol::output::FANOUT_AGENT_TOOL_PIPELINE_UNSUPPORTED_MESSAGE
        );
        assert!(persisted(&mut harness.events).is_empty(), "nothing ran");
    }

    /// Review 5: the member's shared thread total has its own typed tool
    /// error: 129 threads admitted, the 130th refused with the total's code.
    #[tokio::test(flavor = "current_thread")]
    async fn the_shared_thread_total_reads_its_own_typed_tool_error() {
        let harness = harness(PLAIN_PIPELINE);
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let at_limit = admission_on(128, 0, "", false);
        assert_eq!(
            call(&harness, &at_limit).await.unwrap(),
            json!({"response": "HANDLED ship it"}),
            "the 129th thread is admitted"
        );
        let past = admission_on(129, 0, "", false);
        let result = call(&harness, &past).await.unwrap();
        assert_eq!(
            result["failure"]["code"],
            crate::agents::graph::tool_pipeline_threads::TOOL_PIPELINE_TOTAL_LIMIT_CODE
        );
        let message = result["failure"]["message"].as_str().unwrap();
        assert!(
            message.contains("129") && !message.contains("8 saved"),
            "{message}"
        );
        assert_eq!(past.store.saves.load(Ordering::SeqCst), 0);
    }

    const LOG_CHILD_ENV: &str = "ELITEA_FU291_DURABLE_LOG_CHILD";
    const TASK_MARKER: &str = "secret_task_marker_fu291";

    /// C7 log capture: a durable member call that runs, one refused past its
    /// bound, one retried then answered retryable, and one whose thread is
    /// not admitted log no task text, no result, no arguments digest and no
    /// nested thread name: only ids, stages and codes.
    #[test]
    fn durable_member_calls_log_no_task_result_lineage_or_thread() {
        let output = elitea_faults::logtest::run_child(
            "agents::application_pipeline_tests::durable_member_calls::durable_member_calls_log_child",
            LOG_CHILD_ENV,
        );
        let lineage = crate::agents::application_pipeline::PipelineToolCallLineage::for_test(
            "root-call",
            1,
            CALL_ID,
            TOOL_NAME,
            &json!({"task": TASK_MARKER}),
        );
        let digest = serde_json::to_value(&lineage).unwrap()["arguments_digest"]
            .as_str()
            .unwrap()
            .to_owned();
        for secret in [TASK_MARKER, digest.as_str(), "/pt1:", "HANDLED"] {
            assert!(
                !output.stdout.contains(secret) && !output.stderr.contains(secret),
                "{secret} reached the log"
            );
        }
        let lines = output.operator_lines();
        for event in [
            "nested_pipeline_thread_limit",
            "nested_pipeline_thread_unavailable",
            "nested_pipeline_thread_refused",
        ] {
            assert!(
                lines
                    .iter()
                    .any(|line| line.get("event").is_some_and(|value| value == event)),
                "{event} has its operator line: {lines:?}"
            );
        }
    }

    /// Refuses every admission as `denied` does (not this family's thread).
    struct Denied(Arc<ToolPipelineThreads>);

    #[async_trait::async_trait]
    impl ToolPipelineAdmission for Denied {
        fn tool_threads(&self) -> Arc<ToolPipelineThreads> {
            Arc::clone(&self.0)
        }
        async fn admit_tool_pipeline(
            &self,
            _: &str,
            _: &crate::agents::application_pipeline::PipelineToolCallLineage,
            _: Option<[u8; 32]>,
            _: &[String],
        ) -> Result<AdmittedToolPipeline, GraphError> {
            Err(GraphError::CheckpointError(
                "checkpoint.invalid_scope: not admitted".to_owned(),
            ))
        }
    }

    #[test]
    fn durable_member_calls_log_child() {
        use tracing_subscriber::layer::SubscriberExt as _;
        use tracing_subscriber::util::SubscriberInitExt as _;
        if !elitea_faults::logtest::is_child(LOG_CHILD_ENV) {
            return;
        }
        tracing_subscriber::registry()
            .with(
                crate::diagnostics::log_layer(Some("debug"), std::io::stdout)
                    .expect("operator stream"),
            )
            .init();
        let runtime = tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
            .unwrap();
        runtime.block_on(async {
            let mut call = turn_root_call_event("root-call", INVOCATION_ID);
            if let Some(Part::FunctionCall { args, .. }) = call
                .llm_response
                .content
                .as_mut()
                .and_then(|content| content.parts.first_mut())
            {
                *args = json!({"task": TASK_MARKER});
            }
            let harness = harness(PLAIN_PIPELINE);
            harness.resume.observe_call_lineage(&call).await.unwrap();
            let execute = |admission: Arc<dyn ToolPipelineAdmission>| {
                with_member_tool_pipelines(
                    MemberToolPipelines {
                        admission: Some(admission),
                        agent_thread: AGENT_THREAD.to_owned(),
                        parent_scope: None,
                        parallel_binding: None,
                    },
                    harness
                        .tool
                        .execute(context(), json!({"task": TASK_MARKER})),
                )
            };
            assert!(execute(admission(0, false)).await.is_ok());
            assert!(execute(admission(0, true)).await.is_ok());
            assert!(execute(admission(3, false)).await.is_ok());
            assert!(
                execute(Arc::new(Denied(Arc::new(ToolPipelineThreads::new(2)))))
                    .await
                    .is_err()
            );
        });
        elitea_faults::logtest::child_ran();
    }

    fn durable_catalog_harness(yaml: &str) -> Harness {
        use crate::agents::pipeline::composition::{
            PipelineCheckpointCatalog, PipelineCheckpointRevision,
        };
        let definition = PipelineDefinition::from_yaml(yaml).unwrap();
        let runtimes =
            PipelineNodeRuntimes::default().with_checkpoint_catalog(PipelineCheckpointCatalog {
                root: Some(PipelineCheckpointRevision {
                    application_id: ApplicationId::from_test_number(31),
                    version_id: ApplicationVersionId::from_test_number(41),
                    definition_digest: definition.definition_digest(),
                }),
                descendants: std::collections::BTreeMap::new(),
            });
        harness_with_runtimes(yaml, TOOL_NAME, runtimes)
    }

    const TERMINAL_AFTER_YAML: &str = r"
state: {input: str, messages: list, verdict: str}
entry_point: done
interrupt_after: [done]
nodes:
  - id: done
    type: state_modifier
    template: 'DONE {{ input }}'
    input: [input]
    output: [verdict]
    transition: END
";

    fn terminal_after_replay_event(
        original_id: &str,
        ids: &std::collections::BTreeSet<String>,
    ) -> Event {
        let mut replay = turn_root_call_event("replayed-terminal-call", "resumed-terminal-turn");
        replay.branch = crate::agents::events::APPLICATION_BRANCH_ROOT.to_owned();
        replay.llm_response.provider_metadata = Some(json!({
            "elitea.application.replay_batch.v1": {
                "event_id": original_id,
                "interrupt_ids": ids,
                "call_ordinals": {CALL_ID: 1}
            }
        }));
        replay
    }

    #[tokio::test(flavor = "current_thread")]
    async fn durable_terminal_interrupt_after_pause_refuses_unresumed_replay_then_completes() {
        use crate::agents::application_pipeline::{
            DURABLE_COMPLETED_METADATA_KEY, static_pipeline_tool_pause,
        };
        use crate::agents::application_tools::install_static_application_resume;
        use crate::agents::graph::static_tool_pause::parse_static_tool_decisions;
        let mut harness = durable_catalog_harness(TERMINAL_AFTER_YAML);
        let mut original = root_call_event();
        original.branch = crate::agents::events::APPLICATION_BRANCH_ROOT.to_owned();
        harness
            .resume
            .observe_call_lineage(&original)
            .await
            .unwrap();
        let admission = admission(0, false);

        // 1. Real adk-graph terminal interrupt_after pauses with pending_nodes=[] and cleared_interrupt=None.
        let paused = call(&harness, &admission).await.unwrap();
        let ids = crate::agents::application_tools::nested_application_interrupt_ids(&paused)
            .expect("terminal interrupt_after pause ids");
        assert_eq!(ids.len(), 1, "{paused}");
        let thread = nested_thread();
        let stored_pause = admission
            .store
            .load(&thread)
            .await
            .unwrap()
            .expect("paused checkpoint");
        assert_eq!(stored_pause.pending_nodes, [] as [String; 0]);
        assert!(stored_pause.cleared_interrupt.is_none());
        assert!(
            !stored_pause
                .metadata
                .contains_key(DURABLE_COMPLETED_METADATA_KEY)
        );

        // 2. Re-entry with resume=None must fail closed instead of returning completed_text.
        let err = call(&harness, &admission)
            .await
            .expect_err("unresolved terminal interrupt_after must fail closed on replay");
        assert_eq!(err.code, "elitea_nested_agent.execution_failed");

        // 3. Static continue resume completes cleanly and persists DURABLE_COMPLETED_METADATA_KEY = true.
        let forwarded = persisted(&mut harness.events);
        let pause_event = forwarded
            .iter()
            .find(|event| event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY))
            .expect("forwarded pause event");
        let pause = static_pipeline_tool_pause(pause_event)
            .unwrap()
            .expect("static pause binding");
        let meta = serde_json::Map::from_iter([(
            "pipeline_static_tool_resume_v1".to_owned(),
            json!({"revision": 1, "decisions": [{"pause_id": pause.pause_id, "child_thread_id": pause.thread_id, "tool_call_id": CALL_ID, "action": "continue", "value": "proceed"}]}),
        )]);
        let decisions = parse_static_tool_decisions(&meta).unwrap().unwrap();
        let mut events = vec![original.clone()];
        events.extend(forwarded);
        install_static_application_resume(&events, decisions, &presentations(), &harness.resume)
            .await
            .unwrap();
        let replay = terminal_after_replay_event(&original.id, &ids);
        harness.resume.observe_call_lineage(&replay).await.unwrap();
        let resumed = with_member_tool_pipelines(
            MemberToolPipelines {
                admission: Some(admission.clone()),
                agent_thread: AGENT_THREAD.to_owned(),
                parent_scope: None,
                parallel_binding: None,
            },
            harness.tool.execute(
                turn_context("resumed-terminal-turn"),
                json!({"task": "ship it"}),
            ),
        )
        .await
        .expect("resumed completion");
        assert_eq!(resumed, json!({"response": "DONE ship it"}));
        let stored_done = admission
            .store
            .load(&thread)
            .await
            .unwrap()
            .expect("completed checkpoint");
        assert_eq!(
            stored_done.metadata.get(DURABLE_COMPLETED_METADATA_KEY),
            Some(&Value::Bool(true))
        );

        // 4. Subsequent replay with resume=None serves stored completed text (C3) without re-running.
        let saves_before = admission.store.saves.load(Ordering::SeqCst);
        let replayed = call(&harness, &admission).await.unwrap();
        assert_eq!(replayed, json!({"response": "DONE ship it"}));
        assert_eq!(admission.store.saves.load(Ordering::SeqCst), saves_before);
    }

    #[tokio::test(flavor = "current_thread")]
    async fn durable_branching_unvisited_terminal_interrupt_after_replays_completed_result() {
        use crate::agents::application_pipeline::DURABLE_COMPLETED_METADATA_KEY;
        const BRANCHING_AFTER_YAML: &str = r"
state: {input: str, messages: list, verdict: str}
entry_point: route
interrupt_after: [branch_b]
nodes:
  - id: route
    type: router
    condition: '{{ input }}'
    routes: [branch_a, branch_b]
    default_output: branch_a
    input: [input]
  - id: branch_a
    type: state_modifier
    template: 'PATH_A {{ input }}'
    input: [input]
    output: [verdict]
    transition: END
  - id: branch_b
    type: state_modifier
    template: 'PATH_B {{ input }}'
    input: [input]
    output: [verdict]
    transition: END
";
        let harness = durable_catalog_harness(BRANCHING_AFTER_YAML);
        harness
            .resume
            .observe_call_lineage(&root_call_event())
            .await
            .unwrap();
        let admission = admission(0, false);
        let first = call(&harness, &admission).await.unwrap();
        assert_eq!(first, json!({"response": "PATH_A ship it"}));
        let thread = nested_thread();
        let stored = admission
            .store
            .load(&thread)
            .await
            .unwrap()
            .expect("completed checkpoint");
        assert_eq!(stored.pending_nodes, [] as [String; 0]);
        assert_eq!(
            stored.metadata.get(DURABLE_COMPLETED_METADATA_KEY),
            Some(&Value::Bool(true))
        );
        let saves_before = admission.store.saves.load(Ordering::SeqCst);
        let replayed = call(&harness, &admission).await.unwrap();
        assert_eq!(replayed, json!({"response": "PATH_A ship it"}));
        assert_eq!(admission.store.saves.load(Ordering::SeqCst), saves_before);
    }

    const OVERSIZED_TERMINAL_AFTER_YAML: &str = r"
state: {input: str, messages: list, verdict: str}
entry_point: done
interrupt_after: [done]
nodes:
  - id: done
    type: state_modifier
    template: 'DONE'
    input: [input]
    output: [verdict]
    transition: END
";

    #[tokio::test(flavor = "current_thread")]
    async fn durable_oversized_terminal_interrupt_after_pause_refuses_replay_without_completed_marker()
     {
        use crate::agents::application_pipeline::DURABLE_COMPLETED_METADATA_KEY;
        let big_task = "x".repeat(200_000);
        let harness = durable_catalog_harness(OVERSIZED_TERMINAL_AFTER_YAML);
        let mut original = root_call_event();
        original.branch = crate::agents::events::APPLICATION_BRANCH_ROOT.to_owned();
        if let Some(Part::FunctionCall { args, .. }) = original
            .llm_response
            .content
            .as_mut()
            .and_then(|c| c.parts.first_mut())
        {
            *args = json!({"task": big_task});
        }
        harness
            .resume
            .observe_call_lineage(&original)
            .await
            .unwrap();
        let admission = admission(0, false);
        let result = with_member_tool_pipelines(
            MemberToolPipelines {
                admission: Some(admission.clone()),
                agent_thread: AGENT_THREAD.to_owned(),
                parent_scope: None,
                parallel_binding: None,
            },
            harness.tool.execute(context(), json!({"task": big_task})),
        )
        .await
        .expect("oversized pause returns textual refusal");
        assert!(nested_application_interrupt_ids(&result).is_none());
        let response = result["response"].as_str().expect("textual refusal");
        assert!(response.contains(&MAX_PIPELINE_TOOL_PENDING_BYTES.to_string()));
        let thread = tool_pipeline_thread(
            AGENT_THREAD,
            &crate::agents::application_pipeline::PipelineToolCallLineage::from_call(&original, 0)
                .unwrap(),
        )
        .unwrap();
        let stored = admission
            .store
            .load(&thread)
            .await
            .unwrap()
            .expect("paused checkpoint");
        assert_eq!(stored.pending_nodes, [] as [String; 0]);
        assert!(
            !stored.metadata.contains_key(DURABLE_COMPLETED_METADATA_KEY),
            "oversized pause refusal must never stamp durable completion marker"
        );
        let err = with_member_tool_pipelines(
            MemberToolPipelines {
                admission: Some(admission),
                agent_thread: AGENT_THREAD.to_owned(),
                parent_scope: None,
                parallel_binding: None,
            },
            harness.tool.execute(context(), json!({"task": big_task})),
        )
        .await
        .expect_err("unresumed replay of oversized terminal interrupt_after must fail closed");
        assert_eq!(err.code, "elitea_nested_agent.execution_failed");
    }

    #[tokio::test(flavor = "current_thread")]
    async fn durable_non_terminal_interrupt_after_with_error_transition_end_fails_closed() {
        use crate::agents::application_pipeline::DURABLE_COMPLETED_METADATA_KEY;
        const ERROR_END_AFTER_YAML: &str = r"
state: {input: str, messages: list, verdict: str}
entry_point: step
interrupt_after: [step]
nodes:
  - id: step
    type: state_modifier
    template: '{{ input | nosuchfilter }}'
    input: [input]
    output: [verdict]
    transition: finalize
    settings:
      on_error: error_output
      error_transition: END
  - id: finalize
    type: state_modifier
    template: 'FINAL {{ verdict }}'
    input: [verdict]
    output: [verdict]
    transition: END
";
        let harness = durable_catalog_harness(ERROR_END_AFTER_YAML);
        assert!(harness.tool.definition_has_static_after_for_test());
        let mut original = root_call_event();
        original.branch = crate::agents::events::APPLICATION_BRANCH_ROOT.to_owned();
        harness
            .resume
            .observe_call_lineage(&original)
            .await
            .unwrap();
        let admission = admission(0, false);
        let paused = call(&harness, &admission).await.unwrap();
        let ids = crate::agents::application_tools::nested_application_interrupt_ids(&paused)
            .expect("error_transition END interrupt_after pause ids");
        assert_eq!(ids.len(), 1, "{paused}");
        let thread = nested_thread();
        let stored = admission
            .store
            .load(&thread)
            .await
            .unwrap()
            .expect("paused checkpoint");
        assert_eq!(stored.pending_nodes, [] as [String; 0]);
        assert!(
            !stored.metadata.contains_key(DURABLE_COMPLETED_METADATA_KEY),
            "error_transition END pause must not carry completion marker"
        );
        let err = call(&harness, &admission)
            .await
            .expect_err("unresumed replay after error_transition END pause must fail closed");
        assert_eq!(err.code, "elitea_nested_agent.execution_failed");
    }
}

/// FU-358: lending a claim-fenced node-recovery journal to a non-member
/// agent's saved pipeline tool.
mod non_member_tool_journals {
    use super::*;
    use crate::agents::graph::node_recovery::NodeRecoveryPolicy;
    use crate::agents::graph::node_recovery_runtime::{
        NodeAttemptActivation, NodeAttemptJournal, NodeRecoveryFactory,
        PipelineToolJournalAuthority, recovery_error,
    };
    use crate::agents::graph::{
        DirectToolExecutionError, DirectToolSelection, ParallelCheckpointAppender,
        PipelineDirectToolResolver, ResolvedDirectTool,
    };
    use crate::state::{StateWriterLease, StateWriterLeaseLost};
    use adk_rust::graph::{Checkpoint, Checkpointer, GraphError, MemoryCheckpointer};
    use std::collections::BTreeSet;
    use std::sync::Mutex;
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};

    const EFFECTFUL_DIRECT_PIPELINE: &str = r"
state:
  input:
    type: str
  messages:
    type: list
  answer:
    type: dict
entry_point: echo
nodes:
  - id: echo
    type: mcp
    toolkit_name: demo
    tool: echo_write
    input_mapping:
      text: {type: variable, value: input}
    output: [answer]
    transition: END
";

    type ObservedVisits = Arc<Mutex<Vec<(String, [u8; 32])>>>;
    type ObservedCalls = Arc<Mutex<Vec<(String, BTreeSet<String>)>>>;

    struct SharedStore(MemoryCheckpointer);

    #[async_trait::async_trait]
    impl Checkpointer for SharedStore {
        async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
            self.0.save(checkpoint).await
        }
        async fn load(&self, thread_id: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.0.load(thread_id).await
        }
        async fn load_by_id(&self, checkpoint_id: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.0.load_by_id(checkpoint_id).await
        }
        async fn list(&self, thread_id: &str) -> Result<Vec<Checkpoint>, GraphError> {
            self.0.list(thread_id).await
        }
        async fn delete(&self, thread_id: &str) -> Result<(), GraphError> {
            self.0.delete(thread_id).await
        }
    }

    #[async_trait::async_trait]
    impl ParallelCheckpointAppender for SharedStore {
        async fn append_after(
            &self,
            _: Option<&Checkpoint>,
            candidate: &Checkpoint,
        ) -> Result<String, GraphError> {
            self.0.save(candidate).await
        }
    }

    struct ToggleLease(AtomicBool);

    impl StateWriterLease for ToggleLease {
        fn ensure_current(&self) -> Result<(), StateWriterLeaseLost> {
            if self.0.load(Ordering::SeqCst) {
                Ok(())
            } else {
                Err(StateWriterLeaseLost)
            }
        }
    }

    struct CallScopedFactory {
        store: Arc<SharedStore>,
        lease: Arc<ToggleLease>,
        admitted: BTreeSet<String>,
        observed_visits: ObservedVisits,
    }

    #[async_trait::async_trait]
    impl NodeRecoveryFactory for CallScopedFactory {
        async fn open(
            &self,
            activation: &NodeAttemptActivation,
            policy: &NodeRecoveryPolicy,
        ) -> Result<NodeAttemptJournal, GraphError> {
            if !self.admitted.contains(&activation.root_thread_id) {
                return Err(recovery_error("pipeline.node_recovery.invalid_scope"));
            }
            let Some(visit) = activation.visit else {
                return Err(recovery_error("pipeline.node_recovery.unscoped_child"));
            };
            self.lease
                .ensure_current()
                .map_err(|_| recovery_error("pipeline.node_recovery.writer_not_current"))?;
            self.observed_visits
                .lock()
                .expect("visits")
                .push((activation.root_thread_id.clone(), visit));
            let mut key = ring::digest::Context::new(&ring::digest::SHA256);
            key.update(activation.root_thread_id.as_bytes());
            key.update(activation.node_id.as_bytes());
            key.update(&activation.step.to_be_bytes());
            key.update(&visit);
            let mut activation_id = [0_u8; 32];
            activation_id.copy_from_slice(key.finish().as_ref());
            let journal_thread = format!(
                "n1:{:02x}{:02x}{:02x}{:02x}",
                activation_id[0], activation_id[1], activation_id[2], activation_id[3]
            );
            Ok(NodeAttemptJournal::bound(
                self.store.clone(),
                self.lease.clone(),
                journal_thread,
                activation_id,
                policy.clone(),
            ))
        }
    }

    struct StubJournalAuthority {
        store: Arc<SharedStore>,
        lease: Arc<ToggleLease>,
        observed_calls: ObservedCalls,
        observed_visits: ObservedVisits,
        refuse_call: bool,
    }

    impl StubJournalAuthority {
        fn new(current: bool) -> Arc<Self> {
            Arc::new(Self {
                store: Arc::new(SharedStore(MemoryCheckpointer::new())),
                lease: Arc::new(ToggleLease(AtomicBool::new(current))),
                observed_calls: Arc::new(Mutex::new(Vec::new())),
                observed_visits: Arc::new(Mutex::new(Vec::new())),
                refuse_call: false,
            })
        }
    }

    impl PipelineToolJournalAuthority for StubJournalAuthority {
        fn for_pipeline_tool_call(
            &self,
            call_thread: String,
            admitted_descendants: BTreeSet<String>,
        ) -> Result<Arc<dyn NodeRecoveryFactory>, GraphError> {
            self.observed_calls
                .lock()
                .expect("calls")
                .push((call_thread.clone(), admitted_descendants.clone()));
            if self.refuse_call {
                return Err(recovery_error("pipeline.node_recovery.invalid_scope"));
            }
            let mut admitted = BTreeSet::new();
            for path in admitted_descendants {
                admitted.insert(format!("{call_thread}/{path}"));
            }
            admitted.insert(call_thread);
            Ok(Arc::new(CallScopedFactory {
                store: Arc::clone(&self.store),
                lease: Arc::clone(&self.lease),
                admitted,
                observed_visits: Arc::clone(&self.observed_visits),
            }))
        }
    }

    struct EffectEchoTool {
        calls: Arc<AtomicUsize>,
        lose_lease_mid_call: Option<Arc<ToggleLease>>,
    }

    #[async_trait::async_trait]
    impl Tool for EffectEchoTool {
        fn name(&self) -> &'static str {
            "echo_write"
        }
        fn description(&self) -> &'static str {
            "effectful echo fixture"
        }
        fn is_read_only(&self) -> bool {
            false
        }
        async fn execute(&self, _: Arc<dyn ToolContext>, args: Value) -> adk_rust::Result<Value> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            if let Some(lease) = &self.lose_lease_mid_call {
                // Simulate a crash/lease loss after the external effect started
                // so the journal retains `Running` without `Completed`.
                lease.0.store(false, Ordering::SeqCst);
            }
            Ok(json!({ "echoed": args["text"] }))
        }
    }

    struct DirectResolver {
        tool: Arc<dyn Tool>,
    }

    impl PipelineDirectToolResolver for DirectResolver {
        fn resolve(
            &self,
            _: &DirectToolSelection,
        ) -> Result<ResolvedDirectTool, DirectToolExecutionError> {
            Ok(ResolvedDirectTool::new(Arc::clone(&self.tool), None))
        }
    }

    fn build_tool(
        calls: Arc<AtomicUsize>,
        authority: Option<Arc<dyn PipelineToolJournalAuthority>>,
        lose_lease_mid_call: Option<Arc<ToggleLease>>,
    ) -> ApplicationPipelineTool {
        let definition = PipelineDefinition::from_yaml(EFFECTFUL_DIRECT_PIPELINE).expect("yaml");
        let (node_sender, node_receiver) = pipeline_node_event_channel();
        let runtimes = PipelineNodeRuntimes::new(
            None,
            Some(Arc::new(DirectResolver {
                tool: Arc::new(EffectEchoTool {
                    calls,
                    lose_lease_mid_call,
                }),
            })),
            None,
        )
        .with_events(node_sender);
        ApplicationPipelineTool::new(
            TOOL_NAME.to_owned(),
            pipeline_tool_description("fu_echo", None),
            definition,
            runtimes,
            node_receiver,
            super::super::application_pipeline::PipelineToolParentBinding {
                conversation_thread_id: CONVERSATION_THREAD.to_owned(),
                event_sender: None,
                resume: Some(ApplicationResumeCoordinator::default()),
                tool_journals: authority,
                under_graph_root: false,
                orchestrator_launch: None,
                root_tool_pipelines: None,
                dispatch_abort: None,
            },
            Some([7; 32]),
        )
    }

    #[tokio::test]
    async fn non_member_pipeline_tool_with_effectful_direct_node_runs_once_with_lent_journal() {
        let calls = Arc::new(AtomicUsize::new(0));
        let authority = StubJournalAuthority::new(true);
        let tool = build_tool(Arc::clone(&calls), Some(authority.clone()), None);

        let result = tool
            .execute(context(), json!({"task": "hello fu358"}))
            .await
            .expect("effectful direct node succeeds with lent journal");
        assert_eq!(calls.load(Ordering::SeqCst), 1);
        assert!(
            result["response"]
                .as_str()
                .is_some_and(|text| text.contains("hello fu358")),
            "{result}"
        );
        let observed = authority.observed_calls.lock().expect("calls");
        assert_eq!(observed.len(), 1);
        assert_eq!(observed[0].0, format!("{CONVERSATION_THREAD}/{CALL_ID}"));
        assert!(observed[0].1.is_empty());
    }

    #[tokio::test]
    async fn non_member_pipeline_tool_without_lent_journal_still_refuses_effectful_direct_node() {
        let calls = Arc::new(AtomicUsize::new(0));
        let tool = build_tool(Arc::clone(&calls), None, None);

        let report = tool
            .execute(context(), json!({"task": "hello"}))
            .await
            .expect("child failure report");
        assert_eq!(
            report["failure"]["code"].as_str(),
            Some("PIPELINE_TOOL_UNAVAILABLE"),
            "{report}"
        );
        assert_eq!(calls.load(Ordering::SeqCst), 0);
    }

    #[tokio::test]
    async fn non_member_pipeline_tool_reentry_after_started_never_repeats_effectful_direct_node() {
        let calls = Arc::new(AtomicUsize::new(0));
        let authority = StubJournalAuthority::new(true);
        // First call appends `Started`, invokes the tool once, then loses the
        // lease before `Completed` is written — matching an in-flight crash.
        let tool_1 = build_tool(
            Arc::clone(&calls),
            Some(authority.clone()),
            Some(Arc::clone(&authority.lease)),
        );
        let first = tool_1
            .execute(context(), json!({"task": "once only"}))
            .await
            .expect("first failure report");
        assert_eq!(
            first["failure"]["code"].as_str(),
            Some("PIPELINE_TOOL_FAILED"),
            "{first}"
        );
        assert_eq!(calls.load(Ordering::SeqCst), 1);

        // Replacement claim restores lease currency and re-enters the exact
        // same call: the journal holds `Running` (Started), so it refuses
        // without calling the external tool a second time.
        authority.lease.0.store(true, Ordering::SeqCst);
        let tool_2 = build_tool(Arc::clone(&calls), Some(authority.clone()), None);
        let second = tool_2
            .execute(context(), json!({"task": "once only"}))
            .await
            .expect("re-entry refusal report");
        assert_eq!(
            calls.load(Ordering::SeqCst),
            1,
            "external effect must never repeat"
        );
        assert_eq!(
            second["failure"]["code"].as_str(),
            Some("RECOVERY_REFUSED"),
            "{second}"
        );
    }

    #[tokio::test]
    async fn non_member_pipeline_tool_refuses_when_lent_journal_writer_is_superseded() {
        let calls = Arc::new(AtomicUsize::new(0));
        let authority = StubJournalAuthority::new(false);
        let tool = build_tool(Arc::clone(&calls), Some(authority), None);

        let report = tool
            .execute(context(), json!({"task": "stale"}))
            .await
            .expect("superseded writer failure report");
        assert_eq!(
            report["failure"]["code"].as_str(),
            Some("PIPELINE_TOOL_FAILED"),
            "{report}"
        );
        assert_eq!(calls.load(Ordering::SeqCst), 0);
    }

    #[tokio::test]
    async fn non_member_pipeline_tool_isolates_calls_and_refuses_denied_scope() {
        let calls = Arc::new(AtomicUsize::new(0));
        let authority = StubJournalAuthority::new(true);
        let tool = build_tool(Arc::clone(&calls), Some(authority.clone()), None);

        let ctx_1: Arc<dyn ToolContext> =
            Arc::new(FixtureToolContext::for_call(INVOCATION_ID, "call-alpha"));
        let ctx_2: Arc<dyn ToolContext> =
            Arc::new(FixtureToolContext::for_call(INVOCATION_ID, "call-beta"));
        assert!(tool.execute(ctx_1, json!({"task": "one"})).await.is_ok());
        assert!(tool.execute(ctx_2, json!({"task": "two"})).await.is_ok());
        assert_eq!(calls.load(Ordering::SeqCst), 2);
        {
            let visits = authority.observed_visits.lock().expect("visits");
            assert_eq!(visits.len(), 2);
            assert_ne!(visits[0].0, visits[1].0);
            assert_ne!(visits[0].1, visits[1].1);
        }

        let mut denied = StubJournalAuthority {
            store: Arc::new(SharedStore(MemoryCheckpointer::new())),
            lease: Arc::new(ToggleLease(AtomicBool::new(true))),
            observed_calls: Arc::new(Mutex::new(Vec::new())),
            observed_visits: Arc::new(Mutex::new(Vec::new())),
            refuse_call: true,
        };
        denied.refuse_call = true;
        let refused_tool = build_tool(Arc::clone(&calls), Some(Arc::new(denied)), None);
        assert!(
            refused_tool
                .execute(context(), json!({"task": "denied"}))
                .await
                .is_err()
        );
        assert_eq!(calls.load(Ordering::SeqCst), 2);
    }
}

/// W7: end-to-end in-process proof that a Code-only saved pipeline tool binds
/// `saved_child_scope_provider` onto the `CodeSandboxRuntime` in BOTH
/// `invoke_child` (`/static-v1:`) and `invoke_durable` (`/pt1:` chained to a
/// parent scope), requesting ONLY `["code_recovery"]`.
mod code_only_scope_binding_tests {
    use std::collections::BTreeSet;
    use std::sync::{Arc, Mutex};

    use adk_rust::graph::{Checkpoint, Checkpointer, GraphError, MemoryCheckpointer};
    use adk_rust::{Content, Event, Part, Tool, ToolContext};
    use serde_json::{Value, json};
    use tokio::sync::mpsc;

    use super::{
        ApplicationEventSignal, ApplicationPipelineTool, ApplicationResumeCoordinator, CALL_ID,
        CONVERSATION_THREAD, FixtureToolContext, INVOCATION_ID, PipelineDefinition,
        PipelineNodeRuntimes, TOOL_NAME, pipeline_node_event_channel,
    };
    use crate::agents::application_pipeline::PipelineToolParentBinding;
    use crate::agents::application_tools::{MemberToolPipelines, with_member_tool_pipelines};
    use crate::agents::graph::ParallelCheckpointAppender;
    use crate::agents::graph::http_action::HttpActionError;
    use crate::agents::graph::node_recovery::NodeRecoveryPolicy;
    use crate::agents::graph::node_recovery_runtime::{
        NodeAttemptActivation, NodeAttemptJournal, NodeRecoveryFactory,
        PipelineToolJournalAuthority,
    };
    use crate::agents::graph::scope_capturing_code_runtime;
    use crate::agents::graph::tool_pipeline_threads::{
        AdmittedToolPipeline, ToolPipelineAdmission, ToolPipelineThreads, tool_pipeline_thread,
    };
    use crate::agents::pipeline::saved_child_http::SavedChildScopeRef;
    use crate::agents::pipeline::saved_child_scope_provider::{
        RegisteredSavedChildScopeProvider, SavedChildHttpOwner, SavedChildRootIdentity,
        SavedChildScopeProvider, SavedChildScopeRegistrar,
    };
    use crate::state::{StateWriterLease, StateWriterLeaseLost};
    use elitea_object_ids::{ApplicationId, ApplicationVersionId};

    const CODE_ONLY_PIPELINE: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: tidy
nodes:
  - id: tidy
    type: code
    language: python
    code: {type: fixed, value: '1'}
    output: [out]
    transition: END
";

    const AGENT_THREAD: &str = "m1:item0/member_agent";

    struct AlwaysCurrentLease;
    impl StateWriterLease for AlwaysCurrentLease {
        fn ensure_current(&self) -> Result<(), StateWriterLeaseLost> {
            Ok(())
        }
    }

    struct StubRecoveryStore(MemoryCheckpointer);

    #[async_trait::async_trait]
    impl Checkpointer for StubRecoveryStore {
        async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
            self.0.save(checkpoint).await
        }
        async fn load(&self, thread_id: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.0.load(thread_id).await
        }
        async fn load_by_id(&self, checkpoint_id: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.0.load_by_id(checkpoint_id).await
        }
        async fn list(&self, thread_id: &str) -> Result<Vec<Checkpoint>, GraphError> {
            self.0.list(thread_id).await
        }
        async fn delete(&self, thread_id: &str) -> Result<(), GraphError> {
            self.0.delete(thread_id).await
        }
    }

    #[async_trait::async_trait]
    impl ParallelCheckpointAppender for StubRecoveryStore {
        async fn append_after(
            &self,
            _: Option<&Checkpoint>,
            candidate: &Checkpoint,
        ) -> Result<String, GraphError> {
            self.0.save(candidate).await
        }
    }

    #[async_trait::async_trait]
    impl NodeRecoveryFactory for StubRecoveryStore {
        async fn open(
            &self,
            activation: &NodeAttemptActivation,
            policy: &NodeRecoveryPolicy,
        ) -> Result<NodeAttemptJournal, GraphError> {
            Ok(NodeAttemptJournal::bound(
                Arc::new(Self(MemoryCheckpointer::new())),
                Arc::new(AlwaysCurrentLease),
                format!("n1:{}", activation.node_id),
                [0x7a; 32],
                policy.clone(),
            ))
        }
    }

    struct StubToolJournals;
    impl PipelineToolJournalAuthority for StubToolJournals {
        fn for_pipeline_tool_call(
            &self,
            _call_thread: String,
            _admitted_descendants: BTreeSet<String>,
        ) -> Result<Arc<dyn NodeRecoveryFactory>, GraphError> {
            Ok(Arc::new(StubRecoveryStore(MemoryCheckpointer::new())))
        }
    }

    struct RecordingRegistrar {
        scope_byte: u8,
        wires: tokio::sync::Mutex<Vec<Value>>,
    }

    impl RecordingRegistrar {
        fn new(scope_byte: u8) -> Arc<Self> {
            Arc::new(Self {
                scope_byte,
                wires: tokio::sync::Mutex::new(Vec::new()),
            })
        }

        fn scope_ref(&self) -> SavedChildScopeRef {
            SavedChildScopeRef {
                scope_id: format!("{:02x}", self.scope_byte).repeat(32),
                revision: 1,
                digest_sha256: format!("{:02x}", self.scope_byte.wrapping_add(1)).repeat(32),
            }
        }
    }

    #[async_trait::async_trait]
    impl SavedChildScopeRegistrar for RecordingRegistrar {
        async fn register_scope(
            &self,
            registration_json: Vec<u8>,
        ) -> Result<SavedChildScopeRef, HttpActionError> {
            self.wires
                .lock()
                .await
                .push(serde_json::from_slice(&registration_json).unwrap());
            Ok(self.scope_ref())
        }
    }

    struct StubAdmission {
        threads: Arc<ToolPipelineThreads>,
        store: Arc<StubRecoveryStore>,
    }

    #[async_trait::async_trait]
    impl ToolPipelineAdmission for StubAdmission {
        fn tool_threads(&self) -> Arc<ToolPipelineThreads> {
            Arc::clone(&self.threads)
        }
        async fn admit_tool_pipeline(
            &self,
            agent_thread: &str,
            lineage: &crate::agents::application_pipeline::PipelineToolCallLineage,
            definition_sha256: Option<[u8; 32]>,
            descendant_paths: &[String],
        ) -> Result<AdmittedToolPipeline, GraphError> {
            let thread_id = tool_pipeline_thread(agent_thread, lineage)?;
            let admitted = AdmittedToolPipeline {
                thread_id,
                agent_thread: agent_thread.to_owned(),
                writer: self.store.clone(),
                parallel_authority: None,
                definition_sha256,
                descendant_paths: descendant_paths.iter().cloned().collect(),
            };
            self.threads.register(admitted.clone());
            Ok(admitted)
        }
    }

    fn call_event() -> Event {
        let mut event = Event::with_id("batch-code-1", INVOCATION_ID);
        event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: TOOL_NAME.to_owned(),
                args: json!({"task": "run python"}),
                id: Some(CALL_ID.to_owned()),
                thought_signature: None,
            }],
        });
        event
    }

    fn code_owner() -> SavedChildHttpOwner {
        SavedChildHttpOwner::new(
            ApplicationId::from_test_number(50),
            ApplicationVersionId::from_test_number(60),
            &[0x44; 32],
            BTreeSet::from(["tidy".to_owned()]),
        )
        .with_action_kinds(false, false)
        .with_code_capabilities(true, false, false, false)
    }

    fn context() -> Arc<dyn ToolContext> {
        Arc::new(FixtureToolContext::for_call(INVOCATION_ID, CALL_ID))
    }

    fn build_code_tool(
        registrar: Arc<RecordingRegistrar>,
        captured: Arc<Mutex<Vec<(String, String, SavedChildScopeRef)>>>,
        tool_journals: Option<Arc<dyn PipelineToolJournalAuthority>>,
    ) -> (
        ApplicationPipelineTool,
        ApplicationResumeCoordinator,
        mpsc::Receiver<ApplicationEventSignal>,
    ) {
        let (_node_tx, node_rx) = pipeline_node_event_channel();
        let (event_tx, event_rx) = mpsc::channel(16);
        let resume = ApplicationResumeCoordinator::default();
        let runtime = scope_capturing_code_runtime(registrar.scope_ref(), captured);
        let runtimes = PipelineNodeRuntimes::default()
            .with_code(runtime)
            .with_saved_child_registrar(registrar)
            .with_saved_http_owner(code_owner());
        let tool = ApplicationPipelineTool::new(
            TOOL_NAME.to_owned(),
            "code-only tool".to_owned(),
            PipelineDefinition::from_yaml(CODE_ONLY_PIPELINE).expect("parse code pipeline"),
            runtimes,
            node_rx,
            PipelineToolParentBinding {
                conversation_thread_id: CONVERSATION_THREAD.to_owned(),
                event_sender: Some(event_tx),
                resume: Some(resume.clone()),
                tool_journals,
                under_graph_root: false,
                orchestrator_launch: None,
                root_tool_pipelines: None,
                dispatch_abort: None,
            },
            Some([0x5d; 32]),
        );
        (tool, resume, event_rx)
    }

    #[tokio::test(flavor = "current_thread")]
    async fn invoke_child_binds_code_only_scope_provider_on_static_thread() {
        let registrar = RecordingRegistrar::new(0x61);
        let captured = Arc::new(Mutex::new(Vec::new()));
        let (tool, resume, _events) = build_code_tool(
            Arc::clone(&registrar),
            Arc::clone(&captured),
            Some(Arc::new(StubToolJournals)),
        );
        resume.observe_call_lineage(&call_event()).await.unwrap();

        let result = tool
            .execute(context(), json!({"task": "run python"}))
            .await
            .expect("invoke_child code-only pipeline tool");
        assert!(
            result.get("response").is_some(),
            "unexpected result: {result}"
        );

        let observed = captured.lock().unwrap().clone();
        assert_eq!(observed.len(), 1);
        assert!(
            observed[0]
                .0
                .starts_with(&format!("{CONVERSATION_THREAD}/static-v1:")),
            "expected /static-v1: thread, got {}",
            observed[0].0
        );
        assert_eq!(observed[0].1, "tidy");

        let wires = registrar.wires.lock().await;
        assert_eq!(wires.len(), 1);
        assert_eq!(wires[0]["family"]["kind"], "agent_native");
        assert_eq!(wires[0]["purposes"], json!(["code_recovery"]));
        assert!(wires[0].get("parent").is_none());
    }

    #[tokio::test(flavor = "current_thread")]
    async fn invoke_durable_binds_code_only_scope_provider_chained_to_parent_on_pt1_thread() {
        let parent_reg = RecordingRegistrar::new(0x71);
        let child_reg = RecordingRegistrar::new(0x72);
        let captured = Arc::new(Mutex::new(Vec::new()));
        let (tool, resume, _events) =
            build_code_tool(Arc::clone(&child_reg), Arc::clone(&captured), None);
        resume.observe_call_lineage(&call_event()).await.unwrap();

        let root_id = SavedChildRootIdentity {
            application_id: ApplicationId::from_test_number(10),
            version_id: ApplicationVersionId::from_test_number(20),
            frozen_definition_sha256: "11".repeat(32),
        };
        let parent_owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(30),
            ApplicationVersionId::from_test_number(40),
            &[0x33; 32],
            BTreeSet::new(),
        )
        .with_action_kinds(false, false)
        .with_code_capabilities(true, false, false, false);
        let parent_scope: Arc<dyn SavedChildScopeProvider> = Arc::new(
            RegisteredSavedChildScopeProvider::for_fanout_saved_child_pipeline(
                Arc::clone(&parent_reg) as Arc<dyn SavedChildScopeRegistrar>,
                None,
                &root_id,
                true,
                "map_node",
                "member_agent",
                2,
                0,
                "e1:root",
                "m1:item0",
                &parent_owner,
                parent_owner.requested_purposes(),
            ),
        );
        let admission: Arc<dyn ToolPipelineAdmission> = Arc::new(StubAdmission {
            threads: Arc::new(ToolPipelineThreads::new(2)),
            store: Arc::new(StubRecoveryStore(MemoryCheckpointer::new())),
        });

        let result = with_member_tool_pipelines(
            MemberToolPipelines {
                admission: Some(admission),
                agent_thread: AGENT_THREAD.to_owned(),
                parent_scope: Some(parent_scope),
                parallel_binding: None,
            },
            tool.execute(context(), json!({"task": "run python"})),
        )
        .await
        .expect("invoke_durable code-only pipeline tool");
        assert!(
            result.get("response").is_some(),
            "unexpected result: {result}"
        );

        let observed = captured.lock().unwrap().clone();
        assert_eq!(observed.len(), 1);
        assert!(
            observed[0].0.starts_with(&format!("{AGENT_THREAD}/pt1:")),
            "expected /pt1: thread, got {}",
            observed[0].0
        );
        assert_eq!(observed[0].1, "tidy");

        let child_wires = child_reg.wires.lock().await;
        assert_eq!(child_wires.len(), 1);
        assert_eq!(child_wires[0]["family"]["kind"], "agent_native");
        assert_eq!(child_wires[0]["purposes"], json!(["code_recovery"]));
        assert_eq!(
            child_wires[0]["parent"]["scope_id"],
            parent_reg.scope_ref().scope_id
        );
    }

    #[derive(Default)]
    struct DepthTestAuthority(MemoryCheckpointer);
    #[async_trait::async_trait]
    impl Checkpointer for DepthTestAuthority {
        async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
            self.0.save(checkpoint).await
        }
        async fn load(&self, thread_id: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.0.load(thread_id).await
        }
        async fn load_by_id(&self, checkpoint_id: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.0.load_by_id(checkpoint_id).await
        }
        async fn list(&self, thread_id: &str) -> Result<Vec<Checkpoint>, GraphError> {
            self.0.list(thread_id).await
        }
        async fn delete(&self, thread_id: &str) -> Result<(), GraphError> {
            self.0.delete(thread_id).await
        }
    }
    #[async_trait::async_trait]
    impl ParallelCheckpointAppender for DepthTestAuthority {
        async fn append_after(
            &self,
            _: Option<&Checkpoint>,
            candidate: &Checkpoint,
        ) -> Result<String, GraphError> {
            self.0.save(candidate).await
        }
    }
    #[async_trait::async_trait]
    impl super::super::graph::ParallelChildCheckpointerFactory for DepthTestAuthority {
        fn child_origin(
            &self,
            _: &super::super::graph::ParallelActivation,
        ) -> Result<super::super::graph::ParallelChildOrigin, GraphError> {
            Err(GraphError::CheckpointError("unused".to_owned()))
        }
        fn branch_thread_id(
            &self,
            _: &super::super::graph::ParallelActivation,
            _: &super::super::graph::ParallelBranchDefinition,
            _: usize,
            _: &[u8; 32],
            _: &super::super::graph::ParallelChildOrigin,
        ) -> Result<String, GraphError> {
            Err(GraphError::CheckpointError("unused".to_owned()))
        }
        async fn for_branch(
            &self,
            _: &super::super::graph::ParallelActivation,
            _: &super::super::graph::ParallelBranchDefinition,
            _: usize,
            _: &[u8; 32],
            _: &super::super::graph::ParallelChildOrigin,
        ) -> Result<super::super::graph::ParallelChildCheckpoint, GraphError> {
            Err(GraphError::CheckpointError("unused".to_owned()))
        }
    }
    impl super::super::graph::ParallelCheckpointAuthority for DepthTestAuthority {}

    #[test]
    fn resolve_durable_pipeline_enclosing_depth_tracks_static_and_orchestrator_tiers() {
        use super::super::application_pipeline::resolve_durable_pipeline_enclosing_depth;
        use super::super::application_tools::OrchestratorLaunchScope;
        use super::super::events::APPLICATION_BRANCH_ROOT;
        use super::super::graph::ParallelCheckpointAuthority;
        use super::super::graph::compiler::ParallelCompilerBinding;
        use crate::agents::pipeline::composition::MAX_PIPELINE_COMPOSITION_DEPTH;

        let static_1 = format!("{APPLICATION_BRANCH_ROOT}.application_1");
        let static_2 = format!("{static_1}.application_1");
        assert_eq!(
            resolve_durable_pipeline_enclosing_depth(APPLICATION_BRANCH_ROOT, None, None),
            1
        );
        assert_eq!(
            resolve_durable_pipeline_enclosing_depth(&static_1, None, None),
            2
        );
        assert_eq!(
            resolve_durable_pipeline_enclosing_depth(&static_2, None, None),
            3
        );
        assert_eq!(
            resolve_durable_pipeline_enclosing_depth(APPLICATION_BRANCH_ROOT, Some(1), None),
            1
        );
        assert_eq!(
            resolve_durable_pipeline_enclosing_depth(APPLICATION_BRANCH_ROOT, Some(2), None),
            2
        );
        let scope_d1 = OrchestratorLaunchScope {
            parent_scope: None,
            agent_thread: "conv/orch-v1:1".to_owned(),
            enclosing_depth: 1,
            launch_branch_depth: 1,
        };
        assert_eq!(
            resolve_durable_pipeline_enclosing_depth(&static_1, None, Some(&scope_d1)),
            2
        );
        assert_eq!(
            resolve_durable_pipeline_enclosing_depth(&static_2, None, Some(&scope_d1)),
            3
        );
        let scope_d2 = OrchestratorLaunchScope {
            parent_scope: None,
            agent_thread: "conv/orch-v1:2".to_owned(),
            enclosing_depth: 2,
            launch_branch_depth: 2,
        };
        assert_eq!(
            resolve_durable_pipeline_enclosing_depth(&static_2, None, Some(&scope_d2)),
            3
        );

        let auth: Arc<dyn ParallelCheckpointAuthority> = Arc::new(DepthTestAuthority::default());
        let root_binding = ParallelCompilerBinding::for_tests(
            Arc::clone(&auth),
            tokio::time::Instant::now() + std::time::Duration::from_secs(60),
            None,
        );
        let at_limit = root_binding
            .for_tool_pipeline_at_depth(Arc::clone(&auth), MAX_PIPELINE_COMPOSITION_DEPTH);
        assert!(at_limit.check_composition_depth_for_test().is_ok());
        let over_limit =
            root_binding.for_tool_pipeline_at_depth(auth, MAX_PIPELINE_COMPOSITION_DEPTH + 1);
        assert!(over_limit.check_composition_depth_for_test().is_err());
    }
}
