use std::sync::Arc;

use elitea_agent_runtime::subagents::profile::{
    BRIEF_ATTACHMENT_NOT_READABLE, BRIEF_EXCERPT_NOT_VISIBLE, BRIEF_MEMORY_NOT_RECALLED,
};
use elitea_agent_runtime::subagents::{Brief, Excerpt};

use super::BriefView;
use crate::agents::agent_memory_tools::RecalledEntries;
use crate::agents::attachments::AttachmentReference;

const MESSAGE_1: &str = "00000000-0000-4000-8000-000000000001";
const MESSAGE_2: &str = "00000000-0000-4000-8000-000000000002";

fn view(recalled: Option<Arc<RecalledEntries>>) -> BriefView {
    BriefView::new(
        vec![
            (
                "m-1".to_owned(),
                MESSAGE_1.to_owned(),
                "We ship on Friday after the review.".to_owned(),
            ),
            (
                "m-2".to_owned(),
                MESSAGE_2.to_owned(),
                "Use the staging cluster.".to_owned(),
            ),
        ],
        &[AttachmentReference::stored("bucket", "conv/report.pdf")],
        recalled,
    )
}

fn excerpt(message_id: &str, quote: &str) -> Brief {
    Brief {
        excerpts: vec![Excerpt {
            message_id: message_id.to_owned(),
            quote: quote.to_owned(),
        }],
        ..Brief::default()
    }
}

/// An excerpt must quote, exactly, a message in the creator's own view.
#[test]
fn a_forged_excerpt_is_refused() {
    let view = view(None);
    // #1831: the check answers the chat message the short id stands for.
    assert_eq!(
        view.check(&excerpt("m-1", "ship on Friday"))
            .expect("visible")
            .message_ids,
        [("m-1".to_owned(), MESSAGE_1.to_owned())]
    );
    // #1831: each run of whitespace reads as one space, on both sides.
    assert!(view.check(&excerpt("m-1", "ship  on\nFriday")).is_ok());
    for forged in [
        excerpt("m-1", "ship on Monday"),
        excerpt("m-3", "ship on Friday"),
        // The quote is in another message than the one it names.
        excerpt("m-2", "ship on Friday"),
    ] {
        assert_eq!(view.check(&forged), Err(BRIEF_EXCERPT_NOT_VISIBLE));
    }
}

/// An attachment must be one of this turn's.
#[test]
fn an_unreadable_attachment_is_refused() {
    let view = view(None);
    let own = crate::agents::attachment_context::attachment_id(&AttachmentReference::stored(
        "bucket",
        "conv/report.pdf",
    ));
    let checked = view
        .check(&Brief {
            attachments: vec![own.clone()],
            ..Brief::default()
        })
        .unwrap();
    assert_eq!(checked.attachments[0].0, own);
    assert!(checked.attachments[0].1.contains("report.pdf"));
    assert_eq!(
        view.check(&Brief {
            attachments: vec!["att-00000000".to_owned()],
            ..Brief::default()
        }),
        Err(BRIEF_ATTACHMENT_NOT_READABLE)
    );
}

fn memory_brief(references: &[&str]) -> Brief {
    Brief {
        memory_entries: references
            .iter()
            .map(|&reference| reference.to_owned())
            .collect(),
        ..Brief::default()
    }
}

/// A memory entry must have come from `recall` in this turn, and is cited
/// by the `memory_ref` recall showed (#1900), never its bare id.
#[test]
fn a_memory_entry_must_have_been_recalled() {
    let recalled = Arc::new(RecalledEntries::default());
    let cited = recalled
        .memory_ref("00000000-0000-0000-0000-000000000007")
        .expect("a tag");
    let brief = memory_brief(&[&cited]);
    assert_eq!(view(None).check(&brief), Err(BRIEF_MEMORY_NOT_RECALLED));
    assert_eq!(
        view(Some(Arc::clone(&recalled))).check(&brief),
        Err(BRIEF_MEMORY_NOT_RECALLED)
    );
    recalled.record_for_test(
        "00000000-0000-0000-0000-000000000007",
        "the team prefers short reports",
    );
    let checked = view(Some(Arc::clone(&recalled))).check(&brief).unwrap();
    assert_eq!(
        checked.memory_entries,
        [(
            "00000000-0000-0000-0000-000000000007".to_owned(),
            "the team prefers short reports".to_owned()
        )]
    );
    assert_eq!(
        view(Some(recalled)).check(&memory_brief(&["00000000-0000-0000-0000-000000000007"])),
        Err(BRIEF_MEMORY_NOT_RECALLED)
    );
}

/// #1900: an entry Main recalled into the instructions is cited only as
/// `N·TAG` with the tag of Main's marks: a bare `[memory N]` copied into the
/// author's instructions, or a mark with another tag, cites nothing.
#[test]
fn a_memory_entry_is_cited_only_with_the_turn_tag() {
    use crate::agents::request::RecalledMemoryEntry;
    let recalled = Arc::new(RecalledEntries::seeded(
        &[RecalledMemoryEntry {
            entry_id: "00000000-0000-0000-0000-000000000042".to_owned(),
            content: "the team ships on Fridays".to_owned(),
        }],
        Some("k7f2m6q3xz"),
    ));
    let checked = view(Some(Arc::clone(&recalled)))
        .check(&memory_brief(&[
            "00000000-0000-0000-0000-000000000042·k7f2m6q3xz",
        ]))
        .unwrap();
    assert_eq!(
        checked.memory_entries,
        [(
            "00000000-0000-0000-0000-000000000042".to_owned(),
            "the team ships on Fridays".to_owned()
        )]
    );
    for refused in [
        "00000000-0000-0000-0000-000000000042",
        "[memory 42]",
        "00000000-0000-0000-0000-000000000042·aaaaaaaaaa",
        "00000000-0000-0000-0000-000000000042·K7F2M6Q3XZ",
        "00000000-0000-0000-0000-000000000042·",
    ] {
        assert_eq!(
            view(Some(Arc::clone(&recalled))).check(&memory_brief(&[refused])),
            Err(BRIEF_MEMORY_NOT_RECALLED),
            "{refused}"
        );
    }
    // Without Main's tag (an input from before field 78, a rolling deploy)
    // the prompt showed bare ids, so only a bare id cites the entry
    // (`a_bare_id_cites_only_when_main_sent_no_tag` covers the rest).
    let untagged = Arc::new(RecalledEntries::seeded(
        &[RecalledMemoryEntry {
            entry_id: "00000000-0000-0000-0000-000000000042".to_owned(),
            content: "the team ships on Fridays".to_owned(),
        }],
        None,
    ));
    assert!(
        view(Some(Arc::clone(&untagged)))
            .check(&memory_brief(&["00000000-0000-0000-0000-000000000042"]))
            .is_ok()
    );
    assert_eq!(
        view(Some(Arc::clone(&untagged))).check(&memory_brief(&[
            "00000000-0000-0000-0000-000000000042·k7f2m6q3xz"
        ])),
        Err(BRIEF_MEMORY_NOT_RECALLED)
    );
}

/// #1825: a child binds the agent's model for "inherit" or the agent's own
/// name, a named model of the run's policy with that model's limits, and
/// nothing for any other name.
#[test]
fn a_child_binds_the_named_model_or_none() {
    use crate::agents::assembly::SummaryModelProfile;
    use crate::agents::request::{ModelContextLimits, SummaryModelSnapshot};
    use crate::transport::model_facade::{ModelAdapterKind, ModelInvocation};
    use elitea_object_ids::ProjectId;

    let snapshot = SummaryModelSnapshot {
        llm_settings: serde_json::json!({
            "model_name": "claude-small", "model_project_id": "00000000-0000-0000-0000-000000000009",
            "max_tokens": 1024, "openai_compatible": false, "temperature": 0.2,
        })
        .as_object()
        .cloned()
        .expect("object"),
        model_context_limits: ModelContextLimits {
            context_window_tokens: 32_000,
            max_output_tokens: 4_000,
            context_window_fallback: false,
            max_output_fallback: false,
            max_input_tokens: None,
            send_all_tools: false,
        },
        model_reasoning: None,
    };
    let small = SummaryModelProfile::admit(&snapshot, &serde_json::Map::new()).expect("admitted");
    let agent = ModelInvocation {
        response_schema: Some(serde_json::json!({"type": "object"})),
        allow_text_continuation: false,
        context_budget: None,
        model_name: "agent-model".to_owned(),
        system_instruction: String::new(),
        max_tokens: Some(8_000),
        reasoning_effort: None,
        reasoning: None,
        temperature: Some(0.7),
        max_model_turns: 12,
        run_caps: None,
        preamble: Some(Arc::from("preamble")),
        tool_surface: None,
    };
    let models = vec![small];
    for own in [None, Some("agent-model")] {
        let (adapter, project, invocation) = super::child_invocation(
            &agent,
            ModelAdapterKind::OpenAiCompatible,
            ProjectId::from_test_number(4),
            &models,
            own,
        )
        .expect("the agent's model");
        assert_eq!(
            (adapter, project),
            (
                ModelAdapterKind::OpenAiCompatible,
                ProjectId::from_test_number(4)
            )
        );
        assert_eq!(invocation.model_name, "agent-model");
    }
    let (adapter, project, invocation) = super::child_invocation(
        &agent,
        ModelAdapterKind::OpenAiCompatible,
        ProjectId::from_test_number(4),
        &models,
        Some("claude-small"),
    )
    .expect("the named model");
    assert_eq!(
        (adapter, project),
        (ModelAdapterKind::Anthropic, ProjectId::from_test_number(9))
    );
    assert_eq!(invocation.model_name, "claude-small");
    assert_eq!(invocation.max_tokens, Some(1024));
    assert_eq!(invocation.temperature, Some(0.2));
    assert!(invocation.response_schema.is_none());
    assert_eq!(
        invocation
            .context_budget
            .map(|budget| budget.limits.max_output_tokens),
        Some(4_000)
    );
    assert_eq!(invocation.preamble.as_deref(), Some("preamble"));
    assert!(
        super::child_invocation(
            &agent,
            ModelAdapterKind::OpenAiCompatible,
            ProjectId::from_test_number(4),
            &models,
            Some("gpt-unknown")
        )
        .is_none()
    );
}

/// ADR-0073, story 4812: a child (new, or resumed after a restart, which binds
/// through the same function) sends every definition when ITS model says Send
/// all: a named model by its own limits, "inherit" by the agent's.
#[test]
fn a_child_follows_the_send_all_setting_of_the_model_it_binds() {
    use crate::agents::assembly::SummaryModelProfile;
    use crate::agents::context_budget::RequestContextBudget;
    use crate::agents::request::{ModelContextLimits, SummaryModelSnapshot};
    use crate::transport::model_facade::{ModelAdapterKind, ModelInvocation};
    use elitea_object_ids::ProjectId;

    let limits = |send_all_tools| ModelContextLimits {
        context_window_tokens: 32_000,
        max_output_tokens: 4_000,
        context_window_fallback: false,
        max_output_fallback: false,
        max_input_tokens: None,
        send_all_tools,
    };
    let named = |send_all_tools| {
        let snapshot = SummaryModelSnapshot {
            llm_settings: serde_json::json!({
                "model_name": "weak-model", "model_project_id": "00000000-0000-0000-0000-000000000009",
                "max_tokens": 1024, "openai_compatible": true,
            })
            .as_object()
            .cloned()
            .expect("object"),
            model_context_limits: limits(send_all_tools),
            model_reasoning: None,
        };
        SummaryModelProfile::admit(&snapshot, &serde_json::Map::new()).expect("admitted")
    };
    let agent = |send_all_tools| ModelInvocation {
        response_schema: None,
        allow_text_continuation: false,
        context_budget: RequestContextBudget::resolve(
            Some(limits(send_all_tools)),
            &serde_json::Map::new(),
            Some(1_000),
        )
        .expect("a budget"),
        model_name: "agent-model".to_owned(),
        system_instruction: String::new(),
        max_tokens: Some(8_000),
        reasoning_effort: None,
        reasoning: None,
        temperature: None,
        max_model_turns: 12,
        run_caps: None,
        preamble: None,
        tool_surface: None,
    };
    let send_all_of = |agent: &ModelInvocation, models: &[SummaryModelProfile], name| {
        super::child_invocation(
            agent,
            ModelAdapterKind::OpenAiCompatible,
            ProjectId::from_test_number(4),
            models,
            name,
        )
        .expect("a model")
        .2
        .context_budget
        .is_some_and(|budget| budget.limits.send_all_tools)
    };
    // The named model decides, whatever the agent's own model says.
    assert!(send_all_of(
        &agent(false),
        &[named(true)],
        Some("weak-model")
    ));
    assert!(!send_all_of(
        &agent(true),
        &[named(false)],
        Some("weak-model")
    ));
    // "Inherit" and the agent's own name follow the agent's model.
    assert!(send_all_of(&agent(true), &[], None));
    assert!(send_all_of(&agent(true), &[], Some("agent-model")));
    assert!(!send_all_of(&agent(false), &[], None));
}

/// #1826: an entry Main recalled into the instructions may be named in a
/// brief, with the content Main sent; an id it did not recall is refused.
#[test]
fn an_auto_recalled_memory_entry_may_be_named() {
    use crate::agents::request::RecalledMemoryEntry;
    let recalled = Arc::new(RecalledEntries::seeded(
        &[RecalledMemoryEntry {
            entry_id: "00000000-0000-0000-0000-000000000042".to_owned(),
            content: "the team ships on Fridays".to_owned(),
        }],
        Some("k7f2m6q3xz"),
    ));
    let named = memory_brief(&["00000000-0000-0000-0000-000000000042·k7f2m6q3xz"]);
    let checked = view(Some(Arc::clone(&recalled))).check(&named).unwrap();
    assert_eq!(
        checked.memory_entries,
        [(
            "00000000-0000-0000-0000-000000000042".to_owned(),
            "the team ships on Fridays".to_owned()
        )]
    );
    let made_up = memory_brief(&[
        "00000000-0000-0000-0000-000000000042·k7f2m6q3xz",
        "00000000-0000-0000-0000-000000000043·k7f2m6q3xz",
    ]);
    assert_eq!(
        view(Some(recalled)).check(&made_up),
        Err(BRIEF_MEMORY_NOT_RECALLED)
    );
}

// #1832: the plan's view arrives normalized and is kept without a second
// copy; a raw text is still normalized, so an excerpt across a line break
// matches.
#[test]
fn a_normalized_history_text_is_kept_as_it_is() {
    let text = "We ship on Friday.".to_owned();
    let pointer = text.as_ptr();
    let kept = super::normalized(text);
    assert_eq!(kept.as_ptr(), pointer);
    assert_eq!(super::normalized(" a\n\nb  c ".to_owned()), "a b c");
    let raw = BriefView::new(
        vec![(
            "m-1".to_owned(),
            MESSAGE_1.to_owned(),
            "line one\n\nline   two".to_owned(),
        )],
        &[],
        None,
    );
    assert!(raw.check(&excerpt("m-1", "one line two")).is_ok());
}

/// #1819: a toolset the parent bound (a toolkit, or an MCP connection frozen
/// into the binding) lists statically for a spawn; a name the host never
/// offered does not.
#[test]
fn a_bound_toolset_lists_statically_and_an_unknown_one_does_not() {
    use adk_rust::Toolset;
    use adk_rust::tool::BasicToolset;
    let offered: Vec<Arc<dyn Toolset>> = vec![
        Arc::new(BasicToolset::new("jira", Vec::new())),
        Arc::new(BasicToolset::new("mcp_docs", Vec::new())),
    ];
    assert!(super::lists_statically(&offered, "jira"));
    assert!(super::lists_statically(&offered, "mcp_docs"));
    assert!(!super::lists_statically(&offered, "other"));
}

mod midflight_steering_tests {
    use std::collections::{HashMap, VecDeque};
    use std::sync::{Arc, Mutex};

    use adk_rust::agent::LlmAgentBuilder;
    use adk_rust::futures::StreamExt as _;
    use adk_rust::runner::Runner;
    use adk_rust::session::{CreateRequest, InMemorySessionService, SessionService};
    use adk_rust::tool::FunctionTool;
    use adk_rust::{
        AdkError, Content, InvocationContext, Llm, LlmRequest, LlmResponse, LlmResponseStream,
        Part, RunConfig, StreamingMode,
    };
    use async_trait::async_trait;
    use serde_json::{Value, json};

    use crate::agents::subagents::WorkerSubAgents;
    use crate::state::{StateWriterLease, StateWriterLeaseLost, TurnSteering};

    #[derive(Default)]
    struct SteeringQueues {
        by_target: Mutex<HashMap<String, VecDeque<String>>>,
    }

    impl SteeringQueues {
        fn push(&self, target_call_id: &str, text: &str) {
            self.by_target
                .lock()
                .expect("queues")
                .entry(target_call_id.to_owned())
                .or_default()
                .push_back(text.to_owned());
        }

        fn take_all(&self, target_call_id: &str) -> Vec<String> {
            let mut guard = self.by_target.lock().expect("queues");
            guard
                .get_mut(target_call_id)
                .map(|queue| queue.drain(..).collect())
                .unwrap_or_default()
        }
    }

    struct ScopedSteeringStub {
        queues: Arc<SteeringQueues>,
        target_call_id: String,
    }

    #[async_trait]
    impl TurnSteering for ScopedSteeringStub {
        fn bind_checkpoint(&self) {}
        fn checkpoint_ids(&self) -> Vec<String> {
            Vec::new()
        }
        fn restored(&self, _ids: &[String]) {}
        async fn persisted(&self, _ids: &[String]) {}
    }

    #[async_trait]
    impl adk_rust::agent::SteeringSource for ScopedSteeringStub {
        async fn take(&self, _ctx: Arc<dyn InvocationContext>) -> Vec<Content> {
            self.queues
                .take_all(&self.target_call_id)
                .into_iter()
                .map(|text| Content::new("user").with_text(text))
                .collect()
        }
    }

    struct SteeringTestLease {
        queues: Arc<SteeringQueues>,
    }

    impl StateWriterLease for SteeringTestLease {
        fn ensure_current(&self) -> Result<(), StateWriterLeaseLost> {
            Ok(())
        }

        fn steering_source(&self) -> Option<Arc<dyn TurnSteering>> {
            Some(Arc::new(ScopedSteeringStub {
                queues: Arc::clone(&self.queues),
                target_call_id: String::new(),
            }))
        }

        fn subagent_steering_source(&self, target_call_id: &str) -> Option<Arc<dyn TurnSteering>> {
            (!target_call_id.is_empty()).then(|| {
                Arc::new(ScopedSteeringStub {
                    queues: Arc::clone(&self.queues),
                    target_call_id: target_call_id.to_owned(),
                }) as Arc<dyn TurnSteering>
            })
        }
    }

    struct ScriptedChildLlm {
        requests: Mutex<Vec<LlmRequest>>,
        turns: Mutex<VecDeque<LlmResponse>>,
    }

    #[async_trait]
    impl Llm for ScriptedChildLlm {
        fn name(&self) -> &'static str {
            "scripted-child"
        }

        async fn generate_content(
            &self,
            request: LlmRequest,
            _stream: bool,
        ) -> adk_rust::Result<LlmResponseStream> {
            self.requests.lock().expect("requests").push(request);
            let response = self
                .turns
                .lock()
                .expect("turns")
                .pop_front()
                .ok_or_else(|| AdkError::agent("no scripted turn left"))?;
            Ok(Box::pin(adk_rust::futures::stream::iter([Ok(response)])))
        }
    }

    async fn run_child_with_tool_loop(
        lease: Arc<dyn StateWriterLease>,
        queues: Arc<SteeringQueues>,
        child_call_id: &str,
    ) -> Vec<LlmRequest> {
        let llm = Arc::new(ScriptedChildLlm {
            requests: Mutex::new(Vec::new()),
            turns: Mutex::new(VecDeque::from([
                LlmResponse {
                    content: Some(Content {
                        role: "model".to_owned(),
                        parts: vec![Part::FunctionCall {
                            name: "inspect_step".to_owned(),
                            args: json!({}),
                            id: Some("fn-1".to_owned()),
                            thought_signature: None,
                        }],
                    }),
                    turn_complete: true,
                    ..LlmResponse::default()
                },
                LlmResponse {
                    content: Some(Content::new("model").with_text("done")),
                    turn_complete: true,
                    ..LlmResponse::default()
                },
            ])),
        });
        let q_clone = Arc::clone(&queues);
        let child_id_owned = child_call_id.to_owned();
        let tool = FunctionTool::new(
            "inspect_step",
            "queues steering mid-flight during child tool execution",
            move |_ctx, _args: Value| {
                let q = Arc::clone(&q_clone);
                let target = child_id_owned.clone();
                async move {
                    // Enqueue root, target child, AND sibling steering BEFORE returning!
                    q.push("", "root guidance");
                    q.push(&target, "pivot to auth");
                    q.push("a_sibling_2", "sibling guidance");
                    Ok(json!({"ok": true}))
                }
            },
        );
        let builder = LlmAgentBuilder::new("child_worker")
            .model(Arc::clone(&llm) as Arc<dyn Llm>)
            .tool(Arc::new(tool));
        let agent = Arc::new(
            WorkerSubAgents::apply_child_steering(Some(&lease), child_call_id, builder)
                .build()
                .expect("child agent"),
        );
        let sessions = Arc::new(InMemorySessionService::new());
        sessions
            .create(CreateRequest {
                app_name: "app".to_owned(),
                user_id: "user".to_owned(),
                session_id: Some("sess-1".to_owned()),
                state: HashMap::new(),
            })
            .await
            .expect("session");
        let runner = Runner::builder()
            .app_name("app")
            .agent(agent)
            .session_service(sessions as Arc<dyn SessionService>)
            .run_config(RunConfig {
                streaming_mode: StreamingMode::None,
                ..RunConfig::default()
            })
            .build()
            .expect("runner");
        let mut stream = runner
            .run(
                adk_rust::UserId::new("user").expect("uid"),
                adk_rust::SessionId::new("sess-1").expect("sid"),
                Content::new("user").with_text("initial task"),
            )
            .await
            .expect("run");
        while let Some(item) = stream.next().await {
            let _ = item.expect("event");
        }
        llm.requests.lock().expect("requests").clone()
    }

    #[tokio::test(flavor = "current_thread")]
    async fn child_steering_injects_midflight_across_tool_iterations_without_sibling_leak() {
        let queues = Arc::new(SteeringQueues::default());
        let lease: Arc<dyn StateWriterLease> = Arc::new(SteeringTestLease {
            queues: Arc::clone(&queues),
        });
        let requests =
            run_child_with_tool_loop(Arc::clone(&lease), Arc::clone(&queues), "a_child_1").await;
        assert_eq!(
            requests.len(),
            2,
            "child must invoke model before and after tool"
        );
        let second_turn_texts: Vec<String> = requests[1]
            .contents
            .iter()
            .flat_map(|c| c.parts.iter())
            .filter_map(|p| match p {
                Part::Text { text } => Some(text.clone()),
                _ => None,
            })
            .collect();
        assert!(
            second_turn_texts.iter().any(|t| t == "pivot to auth"),
            "child must receive its own steering mid-flight before returning: {second_turn_texts:?}"
        );
        assert!(
            !second_turn_texts
                .iter()
                .any(|t| t == "root guidance" || t == "sibling guidance"),
            "root/sibling steering must never leak into child: {second_turn_texts:?}"
        );
        // Root and sibling messages remain untouched in their own queues!
        assert_eq!(queues.take_all(""), ["root guidance"]);
        assert_eq!(queues.take_all("a_sibling_2"), ["sibling guidance"]);
    }

    #[tokio::test(flavor = "current_thread")]
    async fn pipeline_subtree_receives_no_subagent_steering_source() {
        let queues = Arc::new(SteeringQueues::default());
        let lease: Arc<dyn StateWriterLease> = Arc::new(SteeringTestLease {
            queues: Arc::clone(&queues),
        });
        let requests = crate::agents::application_tools::with_pipeline_subtree(
            run_child_with_tool_loop(lease, Arc::clone(&queues), "a_child_1"),
        )
        .await;
        assert_eq!(requests.len(), 2);
        let second_turn_texts: Vec<String> = requests[1]
            .contents
            .iter()
            .flat_map(|c| c.parts.iter())
            .filter_map(|p| match p {
                Part::Text { text } => Some(text.clone()),
                _ => None,
            })
            .collect();
        assert!(
            !second_turn_texts.iter().any(|t| t == "pivot to auth"),
            "pipeline subtree must fail closed and attach no SteeringSource: {second_turn_texts:?}"
        );
        // Message was never claimed by the pipeline-owned child.
        assert_eq!(queues.take_all("a_child_1"), ["pivot to auth"]);
    }
}

/// #3944: an interactive sub-agent pauses an `ask_user` call only when its
/// arguments decode; an unattended one has no `ask_user` gate.
#[tokio::test]
async fn a_sub_agent_pauses_only_a_decodable_ask_user_call() {
    use serde_json::json;

    let sensitive = crate::agents::sensitive_tools::SensitiveToolCatalog::default();
    let gate =
        super::child_call_gate(true, &sensitive, None).expect("an interactive child is gated");
    assert!(
        gate.requires_confirmation("ask_user", &json!({"questions": [{"question": "Which?"}]}))
            .await
    );
    assert!(
        !gate
            .requires_confirmation("ask_user", &json!({"question": "Which?"}))
            .await
    );
    assert!(super::child_call_gate(false, &sensitive, None).is_none());
}
