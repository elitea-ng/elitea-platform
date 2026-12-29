//! Tools on demand (ADR-0073, #4810): a call through `call_tool` goes through
//! everything the same call by the tool's own name goes through.
//!
//! Each case runs twice in a full native assembly: the model writes `double`
//! by its own name, or writes `call_tool` with `double` and its arguments. In
//! both runs the model's answer is read as the facades read it, so the
//! runtime sees the real tool's call; the public events, the number of model
//! calls and the arguments the tool received must be equal.

use super::*;
use crate::transport::tool_surface::AdmittedTools;
use crate::transport::tool_surface_testkit::admitted_with_double;
use elitea_agent_runtime::tool_deferral::CALL_TOOL;
use tokio_stream::StreamExt as _;

/// How the model writes its call.
#[derive(Clone, Copy, Debug)]
enum Reach {
    ByName,
    ThroughCallTool,
}

/// A model that answers as `inner` does, with each call read as a facade
/// reads it (`call_tool` replaced by the tool it names).
struct SurfaceLlm {
    inner: Arc<dyn Llm>,
    admitted: AdmittedTools,
}

#[async_trait]
impl Llm for SurfaceLlm {
    fn name(&self) -> &str {
        self.inner.name()
    }

    async fn generate_content(
        &self,
        request: LlmRequest,
        stream: bool,
    ) -> adk_rust::Result<LlmResponseStream> {
        let admitted = self.admitted.clone();
        let answers = self.inner.generate_content(request, stream).await?;
        Ok(Box::pin(answers.map(move |answer| {
            answer.map(|response| read_as_a_facade(&admitted, response))
        })))
    }
}

fn read_as_a_facade(admitted: &AdmittedTools, mut response: LlmResponse) -> LlmResponse {
    for part in response
        .content
        .iter_mut()
        .flat_map(|content| content.parts.iter_mut())
    {
        if let Part::FunctionCall { name, args, id, .. } = part {
            let (read_name, read_args) = admitted.read_call(
                id.as_deref().unwrap_or_default(),
                std::mem::take(name),
                std::mem::take(args),
            );
            *name = read_name;
            *args = read_args;
        }
    }
    response
}

/// `double`, recording the arguments it receives.
struct RecordingTool {
    seen: Arc<Mutex<Vec<Value>>>,
    read_only: bool,
}

#[async_trait]
impl Tool for RecordingTool {
    fn name(&self) -> &'static str {
        "double"
    }

    fn description(&self) -> &'static str {
        "Double one integer."
    }

    fn is_read_only(&self) -> bool {
        self.read_only
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let value = arguments.get("value").and_then(Value::as_i64).unwrap_or(0);
        self.seen.lock().expect("seen").push(arguments);
        Ok(json!({"value": value * 2}))
    }
}

fn written_call(reach: Reach) -> LlmResponse {
    let arguments = json!({"value": 21, "api_token": "secret-token"});
    let (name, args) = match reach {
        Reach::ByName => ("double", arguments),
        Reach::ThroughCallTool => (CALL_TOOL, json!({"name": "double", "arguments": arguments})),
    };
    LlmResponse {
        content: Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: name.to_owned(),
                args,
                id: Some("call-1".to_owned()),
                thought_signature: None,
            }],
        }),
        finish_reason: Some(FinishReason::Stop),
        turn_complete: true,
        ..LlmResponse::default()
    }
}

fn final_answer() -> LlmResponse {
    LlmResponse::new(Content::new("model").with_text("The answer is 42."))
}

fn surface_model(responses: Vec<LlmResponse>, model_calls: &Arc<AtomicUsize>) -> FixtureBoundModel {
    FixtureBoundModel {
        model: Arc::new(SurfaceLlm {
            inner: Arc::new(SequencedLlm {
                responses: Mutex::new(VecDeque::from(responses)),
                calls: Arc::clone(model_calls),
            }),
            admitted: admitted_with_double(),
        }),
        completed: "The answer is 42.".to_owned(),
    }
}

/// What a run leaves that a person or a log can see.
#[derive(Debug, PartialEq)]
struct Outcome {
    events: Vec<Value>,
    model_calls: usize,
    tool_arguments: Vec<Value>,
}

/// The fields that are different in every run: times, and the identities that
/// come from the run's own invocation id.
fn without_run_identity(value: &mut Value) {
    match value {
        Value::Object(map) => {
            map.retain(|key, _| {
                !(key.ends_with("_at")
                    || key.starts_with("timestamp")
                    || key.contains("generation")
                    || key == "interrupt_id"
                    || key == "call_digest"
                    || key == "tool_run_id")
            });
            map.values_mut().for_each(without_run_identity);
        }
        Value::Array(items) => items.iter_mut().for_each(without_run_identity),
        Value::String(text) if text.contains("inv-") => {
            *text = "inv".to_owned();
        }
        _ => {}
    }
}

/// The two outcomes are equal; the first event that differs is shown.
fn assert_same(first: &Outcome, second: &Outcome, what: &str) {
    for (index, (left, right)) in first.events.iter().zip(&second.events).enumerate() {
        assert_eq!(left, right, "{what}: event {index} differs");
    }
    assert_eq!(first, second, "{what}");
}

async fn drain_public_events<C: NativeAgentCompletionSelector>(
    mut assembled: crate::agents::runtime::AssembledNativeAgentInvocation<C>,
) -> Vec<Value> {
    assembled
        .project_start(Utc::now())
        .expect("projected start");
    let (mut native, mut projector, _completion) = assembled.start().expect("native start");
    let mut public_events = Vec::new();
    while let Some(event) = native.next_event().await.expect("native event") {
        for projected in projector.project(&event).expect("projected event") {
            let mut value: Value = serde_json::from_slice(
                &encode_current_node_event_json(&projected).expect("canonical browser event"),
            )
            .expect("browser event JSON");
            without_run_identity(&mut value);
            public_events.push(value);
        }
    }
    public_events
}

/// One policy a case runs under.
struct Case {
    name: &'static str,
    grant: Option<UnattendedGrant>,
    read_only: bool,
}

fn cases() -> Vec<Case> {
    vec![
        Case {
            name: "a sensitive tool pauses for approval",
            grant: None,
            read_only: false,
        },
        Case {
            name: "a read-only sensitive tool pauses for approval",
            grant: None,
            read_only: true,
        },
        Case {
            name: "an unattended grant approves the named tool",
            grant: Some(UnattendedGrant::fixture(&[("fixture", "double")], false)),
            read_only: false,
        },
        Case {
            name: "a grant that names another tool still pauses",
            grant: Some(UnattendedGrant::fixture(&[("fixture", "triple")], true)),
            read_only: false,
        },
    ]
}

async fn run_first_step(case: &Case, reach: Reach) -> Outcome {
    let model_calls = Arc::new(AtomicUsize::new(0));
    let seen = Arc::new(Mutex::new(Vec::new()));
    let tool: Arc<dyn Tool> = Arc::new(RecordingTool {
        seen: Arc::clone(&seen),
        read_only: case.read_only,
    });
    let toolset: Arc<dyn Toolset> = Arc::new(BasicToolset::new("fixture-tools", vec![tool]));
    let catalog =
        sensitive_catalog_with_read_only(case.read_only).with_unattended_grant(case.grant.as_ref());
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let assembled = assemble_ordinary_native_with_sessions(
        surface_model(vec![written_call(reach), final_answer()], &model_calls),
        granted_plan(None, None),
        vec![toolset],
        catalog,
        sessions,
    )
    .await
    .expect("native assembly");
    let events = drain_public_events(assembled).await;
    let tool_arguments = seen.lock().expect("seen").clone();
    Outcome {
        events,
        model_calls: model_calls.load(Ordering::SeqCst),
        tool_arguments,
    }
}

#[tokio::test]
async fn every_policy_case_gives_the_same_outcome_through_call_tool_as_by_name() {
    let names: Vec<&str> = cases().iter().map(|case| case.name).collect();
    for (index, name) in names.into_iter().enumerate() {
        let by_name = run_first_step(&cases()[index], Reach::ByName).await;
        let through = run_first_step(&cases()[index], Reach::ThroughCallTool).await;
        assert_same(&by_name, &through, name);
    }
}

/// The two ways a paused call is answered after the worker was replaced.
#[derive(Clone, Copy, Debug)]
enum Decision {
    Approve,
    Reject,
}

impl Decision {
    fn payload(self, interrupt_id: &str) -> crate::agents::request::AgentExecutionPayload {
        match self {
            Self::Approve => approved_resume_payload(interrupt_id),
            Self::Reject => blocked_resume_payload(interrupt_id, "reject", ""),
        }
    }
}

/// Pause on the call, then answer it with a new assembly, a new model and a
/// new tool surface (the state of a second worker process).
async fn pause_then_resume(reach: Reach, decision: Decision) -> (Outcome, Outcome) {
    let seen = Arc::new(Mutex::new(Vec::new()));
    let tool = |seen: &Arc<Mutex<Vec<Value>>>| -> Arc<dyn Toolset> {
        let tool: Arc<dyn Tool> = Arc::new(RecordingTool {
            seen: Arc::clone(seen),
            read_only: false,
        });
        Arc::new(BasicToolset::new("fixture-tools", vec![tool]))
    };
    let sessions = Arc::new(InMemorySessionService::new());
    let first_plan = granted_plan(None, None);
    let (user_id, session_id) = (
        first_plan.user_id().to_owned(),
        first_plan.session_id().to_owned(),
    );
    let first_calls = Arc::new(AtomicUsize::new(0));
    let injected: Arc<dyn SessionService> = sessions.clone();
    let first = assemble_ordinary_native_with_sessions(
        surface_model(vec![written_call(reach)], &first_calls),
        first_plan,
        vec![tool(&seen)],
        sensitive_catalog_with_read_only(false),
        injected,
    )
    .await
    .expect("first assembly");
    let paused = Outcome {
        events: drain_public_events(first).await,
        model_calls: first_calls.load(Ordering::SeqCst),
        tool_arguments: seen.lock().expect("seen").clone(),
    };
    let interrupt_id = persisted_interrupt_id(&sessions, &user_id, &session_id).await;
    let resumed_calls = Arc::new(AtomicUsize::new(0));
    let resumed_plan = granted_plan(None, None);
    let decision =
        DirectHitlDecision::from_payload(&decision.payload(&interrupt_id)).expect("a decision");
    let injected: Arc<dyn SessionService> = sessions.clone();
    let resumed = assemble_direct_hitl_resume_with_sessions(
        surface_model(vec![final_answer()], &resumed_calls),
        resumed_plan,
        vec![tool(&seen)],
        sensitive_catalog_with_read_only(false),
        decision,
        injected,
    )
    .await
    .expect("resume assembly");
    let resumed = Outcome {
        events: drain_public_events(resumed).await,
        model_calls: resumed_calls.load(Ordering::SeqCst),
        tool_arguments: seen.lock().expect("seen").clone(),
    };
    (paused, resumed)
}

#[tokio::test]
async fn an_approval_resumed_by_a_second_worker_runs_the_tool_the_same_way() {
    let by_name = pause_then_resume(Reach::ByName, Decision::Approve).await;
    let through = pause_then_resume(Reach::ThroughCallTool, Decision::Approve).await;
    assert_same(&by_name.0, &through.0, "the pause");
    assert_same(&by_name.1, &through.1, "the resume");
    assert_eq!(
        by_name.1.tool_arguments.len(),
        1,
        "the approved call ran once"
    );
    assert!(
        by_name.0.tool_arguments.is_empty(),
        "nothing ran before the answer"
    );
}

#[tokio::test]
async fn a_refused_approval_runs_nothing_in_either_reach() {
    let by_name = pause_then_resume(Reach::ByName, Decision::Reject).await;
    let through = pause_then_resume(Reach::ThroughCallTool, Decision::Reject).await;
    assert_same(&by_name.0, &through.0, "the pause");
    assert_same(&by_name.1, &through.1, "the resume");
    assert!(
        by_name.1.tool_arguments.is_empty(),
        "the refused call did not run"
    );
}
