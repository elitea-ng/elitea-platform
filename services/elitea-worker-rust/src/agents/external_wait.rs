//! A run that waits for an external condition (ADR-0045 Amendment 1, A1.1).
//!
//! `wait_for_ci` (a GitHub toolkit tool) asks the platform to admit a wait.
//! When the platform admits it, the run must end `PAUSED_HITL` with one
//! `external_condition` card, after the other calls of the model turn finish
//! and before any further model call.
//!
//! ADK cannot do that by itself: a tool's error is turned into data for the
//! next model turn, and its confirmation pre-check pauses BEFORE it runs any
//! call, which is too early here, because the tool must run to find out
//! whether the wait is admitted. [`ExternalWaitPauseAgent`] closes the gap. It
//! sits over the root `LlmAgent`'s event stream:
//!
//! 1. The tool records an admitted wait in the run's [`ExternalWaitState`]
//!    and answers a placeholder. The agent does NOT forward that result
//!    event, so the paused call stays unanswered in the durable session, as
//!    an `ask_user` call does.
//! 2. The agent forwards everything else, so the turn's other calls finish
//!    and their results are persisted. It tracks the calls of the model turn.
//! 3. When every other call is answered, it forwards ONE confirmation event
//!    for the wait call, shaped as ADK's own pre-check event (the interrupted
//!    `tool_confirmation` request) plus [`EXTERNAL_WAIT_METADATA_KEY`], and
//!    ends the stream. The model is not called again.
//!
//! From there the pause is the proven `ask_user` machinery: the projector
//! turns the confirmation into the `external_condition` card, and a
//! `condition_resume` continuation answers the call with the decision's
//! result (`direct_hitl`, `into_external_condition_replay`).

use std::collections::BTreeSet;
use std::sync::Arc;

use adk_rust::{
    AdkError, Agent, Content, Event, EventStream, InvocationContext, Part, ToolConfirmationRequest,
};
use async_trait::async_trait;
use elitea_agent_runtime::toolkits::{AdmittedWait, ExternalWaitState, WAIT_FOR_CI};
use serde::{Deserialize, Serialize};

/// The confirmation event's provider metadata key: the admitted wait.
pub(crate) const EXTERNAL_WAIT_METADATA_KEY: &str = "elitea.external_wait.v1";
/// The card's guardrail type.
pub(crate) const EXTERNAL_CONDITION_GUARDRAIL_TYPE: &str = "external_condition";
/// The card's node name.
pub(crate) const EXTERNAL_CONDITION_NODE_NAME: &str = "external_condition_wait";
/// The card's only action: Main decides it when the condition is met or the
/// wait times out, or a person decides it with Continue now.
pub(crate) const EXTERNAL_CONDITION_ACTION: &str = "continue";
/// The card's message.
pub(crate) const EXTERNAL_CONDITION_MESSAGE: &str = "Waiting for CI";
/// The text of the pause event, which the client shows as the turn's status.
pub(crate) const EXTERNAL_CONDITION_EVENT_TEXT: &str = "Waiting for CI to finish.";

/// What the confirmation event carries about the admitted wait.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct ExternalWaitPause {
    pub(crate) wait_id: String,
    pub(crate) toolkit_name: String,
    pub(crate) toolkit_id: u64,
}

impl ExternalWaitPause {
    pub(crate) fn from_admitted(wait: &AdmittedWait) -> Self {
        Self {
            wait_id: wait.wait_id.clone(),
            toolkit_name: wait.toolkit_name.clone(),
            toolkit_id: wait.toolkit_id,
        }
    }

    pub(crate) fn encode(&self) -> Option<String> {
        serde_json::to_string(self).ok()
    }

    /// The wait a confirmation event names, when it is one.
    pub(crate) fn decode(raw: &str) -> Option<Self> {
        serde_json::from_str::<Self>(raw)
            .ok()
            .filter(|pause| !pause.wait_id.is_empty() && !pause.toolkit_name.is_empty())
    }
}

/// Wrap `agent` so an admitted wait ends the run paused. Without a wait
/// state the run offers no wait and the agent is returned as it is.
pub(crate) fn external_wait_pause_agent(
    agent: Arc<dyn Agent>,
    state: Option<Arc<ExternalWaitState>>,
) -> Arc<dyn Agent> {
    match state {
        Some(state) => Arc::new(ExternalWaitPauseAgent {
            inner: agent,
            state,
        }),
        None => agent,
    }
}

struct ExternalWaitPauseAgent {
    inner: Arc<dyn Agent>,
    state: Arc<ExternalWaitState>,
}

/// The confirmation event ADK's own pre-check writes, for the wait call, with
/// the admitted wait attached. The text is ADK's, because the provider history
/// drops exactly that notice (`replay_history::is_confirmation_notice`).
fn confirmation_event(invocation_id: &str, author: &str, wait: &AdmittedWait) -> Option<Event> {
    let pause = ExternalWaitPause::from_admitted(wait).encode()?;
    let mut event = Event::new(invocation_id);
    author.clone_into(&mut event.author);
    event.llm_response.interrupted = true;
    event.llm_response.turn_complete = true;
    event.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: vec![Part::Text {
            text: format!(
                "Tool confirmation required for '{WAIT_FOR_CI}'. Provide approve/deny decision to continue."
            ),
        }],
    });
    event.actions.tool_confirmation = Some(ToolConfirmationRequest {
        tool_name: WAIT_FOR_CI.to_owned(),
        function_call_id: Some(wait.tool_call_id.clone()),
        args: wait.arguments.clone(),
    });
    event
        .provider_metadata
        .insert(EXTERNAL_WAIT_METADATA_KEY.to_owned(), pause);
    Some(event)
}

#[async_trait]
impl Agent for ExternalWaitPauseAgent {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn description(&self) -> &str {
        self.inner.description()
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        self.inner.sub_agents()
    }

    async fn run(&self, context: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        let mut events = self.inner.run(context).await?;
        let state = Arc::clone(&self.state);
        let author = self.inner.name().to_owned();
        Ok(Box::pin(async_stream::stream! {
            // The calls of the latest model turn that no result answered yet.
            let mut pending: BTreeSet<String> = BTreeSet::new();
            // The admitted wait, once its placeholder result was held back.
            let mut held: Option<AdmittedWait> = None;
            let mut invocation_id = String::new();
            loop {
                let next = adk_rust::futures::StreamExt::next(&mut events).await;
                let event = match next {
                    Some(Ok(event)) => event,
                    Some(Err(error)) => {
                        yield Err(error);
                        return;
                    }
                    None => break,
                };
                if invocation_id.is_empty() {
                    invocation_id.clone_from(&event.invocation_id);
                }
                if !event.llm_response.partial {
                    let calls = event.tool_calls();
                    if !calls.is_empty() {
                        pending = calls
                            .iter()
                            .filter_map(|call| call.call_id.map(str::to_owned))
                            .collect();
                    }
                }
                let admitted = state.admitted();
                let mut holds_back = false;
                for result in event.tool_results() {
                    let Some(call_id) = result.call_id else { continue };
                    pending.remove(call_id);
                    if result.name == WAIT_FOR_CI
                        && let Some(wait) = admitted.as_ref().filter(|wait| wait.tool_call_id == call_id)
                    {
                        held = Some(wait.clone());
                        holds_back = true;
                    }
                }
                if !holds_back {
                    yield Ok(event);
                }
                if held.is_some() && pending.is_empty() {
                    break;
                }
            }
            // Every other call of the turn is answered (or the stream ended
            // with the wait held): the run pauses on the wait, and no model
            // call follows.
            if let Some(wait) = held {
                match confirmation_event(&invocation_id, &author, &wait) {
                    Some(event) => yield Ok(event),
                    None => yield Err(AdkError::agent("the admitted wait could not be encoded")),
                }
            }
        }))
    }
}
