//! The check of each call of a tool that the model found itself (ADR-0080,
//! #5040).
//!
//! Under the discovery floor a call that is not a declared read asks the
//! person. Main knows more than the worker: what the person allowed in this
//! chat, the permission and the pauses of an administrator as they are now,
//! the settings of the toolkit, and whether the toolkit uses the person's own
//! sign-in. So this gate asks Main at every call of a tool under the floor,
//! reads included, over the claim-bound content listener.
//!
//! * "Run": the call runs without a question.
//! * "Ask", an error, a timeout or an answer that does not read: the person
//!   decides on this call. A failure is never a yes.
//! * "Refuse": nobody is asked and the tool does not run. The model reads why.
//!
//! The gate is asked again when the call is about to run
//! ([`ToolCallConfirmation::refusal_for_call`]). A call that Main answered a
//! moment ago is not asked about twice: the answer waits in a mark, which one
//! dispatch takes. A call without a mark was approved by a person, maybe much
//! later and in another process, so Main is asked whether it may still run;
//! without an answer it does not.
//!
//! The marks are keyed by the call id, the tool and the digest of the
//! arguments, because a provider repeats call ids. They expire and they are
//! bounded; when there is no room the person is asked. The digest is the one that
//! the card of the same call carries, because Main finds the question of a card
//! by it: an agent and an LLM node of a pipeline have a different one each.

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant};

use adk_rust::agent::ToolCallConfirmation;
use async_trait::async_trait;
use elitea_agent_runtime::call_clearance::{CallClearanceCheck, CallVerdict, ClearanceCall};
use elitea_object_ids::ApplicationVersionId;
use serde_json::Value;

use crate::protocol::control::ClaimBoundRuntimeContextAuthority;
use crate::toolkits::{AdmittedToolSnapshot, SensitiveToolPolicy, ToolAdmissionPolicy};
use crate::transport::platform_client::PlatformClient;
use crate::transport::runtime_context::{
    DiscoveryCallPhase, DiscoveryCallRequest, DiscoveryCallVerdict,
};

/// How long an answer waits for the dispatch of its call.
const DISPATCH_WINDOW: Duration = Duration::from_secs(60);
/// The most answers that wait at one time.
const MAX_MARKS: usize = 1024;
/// What the model reads when Main gives no answer for an approved call.
const NOT_CONFIRMED: &str =
    "The tool did not run: the platform could not confirm that the call is still allowed.";

/// The tool policy of a run with the check of its found tools. The check is
/// attached when the run starts work under the floor, or when Auto-discovery
/// attached toolkits to the chat; any other run keeps its policy.
pub(crate) fn attach(
    policy: Arc<ToolAdmissionPolicy>,
    platform: &Arc<PlatformClient>,
    authority: &Arc<ClaimBoundRuntimeContextAuthority>,
    orchestrator: Option<&super::orchestrator::OrchestratorConfig>,
    snapshot: &AdmittedToolSnapshot<'_>,
) -> Arc<ToolAdmissionPolicy> {
    let Some(config) =
        orchestrator.filter(|config| config.discovery_floor || !config.floored_toolkits.is_empty())
    else {
        return policy;
    };
    Arc::new(
        policy
            .as_ref()
            .clone()
            .with_floored_toolkits(attached_names(&config.floored_toolkits, snapshot))
            .with_call_clearance(Arc::new(PlatformCallCheck {
                platform: Arc::clone(platform),
                authority: Arc::clone(authority),
                agent_version_id: String::new(),
            })),
    )
}

/// The names that the toolkits with these ids have in the run.
fn attached_names(
    ids: &BTreeSet<elitea_object_ids::ToolkitId>,
    snapshot: &AdmittedToolSnapshot<'_>,
) -> BTreeSet<Box<str>> {
    snapshot
        .iter()
        .filter(|reference| reference.tool_id().is_some_and(|id| ids.contains(&id)))
        .map(|reference| Box::from(reference.toolkit_name()))
        .collect()
}

/// The check over the claim-bound content listener.
struct PlatformCallCheck {
    platform: Arc<PlatformClient>,
    authority: Arc<ClaimBoundRuntimeContextAuthority>,
    /// The version of the saved agent or pipeline that makes the calls; empty
    /// for the toolkits of the chat.
    agent_version_id: String,
}

impl PlatformCallCheck {
    /// Main's answer, or `None` when there is none that reads.
    async fn answer(
        &self,
        phase: DiscoveryCallPhase,
        call: &ClearanceCall<'_>,
    ) -> Option<CallVerdict> {
        let request = DiscoveryCallRequest {
            phase,
            call_id: call.call_id,
            toolkit_name: call.toolkit_name,
            toolkit_type: call.toolkit_type,
            tool_name: call.tool_name,
            call_name: call.call_name,
            argument_digest: call.argument_digest,
            agent_version_id: &self.agent_version_id,
            platform_tool: call.platform_tool,
            always_ask: call.always_ask,
        };
        match self
            .platform
            .check_discovery_call(&self.authority, &request)
            .await
        {
            Ok(answer) => Some(match answer.verdict {
                DiscoveryCallVerdict::Run => CallVerdict::Run,
                DiscoveryCallVerdict::Ask => CallVerdict::Ask,
                DiscoveryCallVerdict::Refuse => CallVerdict::Refuse(answer.message),
            }),
            Err(error) => {
                tracing::warn!(
                    event = "discovery_call_check_failed",
                    error = %error,
                    "the check of a found tool's call failed; nothing runs without a person"
                );
                None
            }
        }
    }
}

#[async_trait]
impl CallClearanceCheck for PlatformCallCheck {
    async fn judge(&self, call: &ClearanceCall<'_>) -> CallVerdict {
        self.answer(DiscoveryCallPhase::Judge, call)
            .await
            .unwrap_or(CallVerdict::Ask)
    }

    async fn refusal(&self, call: &ClearanceCall<'_>) -> Option<String> {
        match self.answer(DiscoveryCallPhase::Dispatch, call).await {
            Some(CallVerdict::Run) => None,
            Some(CallVerdict::Refuse(message)) => Some(message),
            Some(CallVerdict::Ask) | None => Some(NOT_CONFIRMED.to_owned()),
        }
    }

    fn for_agent_version(&self, version: ApplicationVersionId) -> Arc<dyn CallClearanceCheck> {
        Arc::new(Self {
            platform: Arc::clone(&self.platform),
            authority: Arc::clone(&self.authority),
            agent_version_id: version.to_string(),
        })
    }
}

/// An answer that waits for the dispatch of its call.
#[derive(Clone)]
enum Answer {
    Run,
    Refuse(String),
}

/// The answers whose dispatch has not come.
#[derive(Default)]
struct Marks(HashMap<String, (Answer, Instant)>);

impl Marks {
    fn drop_old(&mut self, now: Instant) {
        self.0
            .retain(|_, (_, at)| now.saturating_duration_since(*at) <= DISPATCH_WINDOW);
    }

    fn holds(&mut self, key: &str, now: Instant) -> bool {
        self.drop_old(now);
        self.0.contains_key(key)
    }

    /// `false` when there is no room.
    fn put(&mut self, key: String, answer: Answer, now: Instant) -> bool {
        self.drop_old(now);
        if self.0.len() >= MAX_MARKS && !self.0.contains_key(&key) {
            return false;
        }
        self.0.insert(key, (answer, now));
        true
    }

    fn take(&mut self, key: &str, now: Instant) -> Option<Answer> {
        self.drop_old(now);
        self.0.remove(key).map(|(answer, _)| answer)
    }
}

/// The digest of the arguments that the card of a call carries, from the id of
/// the call, the tool and the arguments. `None`: it has none.
pub(crate) type CardDigest = fn(&str, &str, &Value) -> Option<String>;

/// The digest on the card of an agent's call.
pub(crate) fn agent_card_digest(_: &str, _: &str, args: &Value) -> Option<String> {
    super::events::unmasked_argument_digest(args).ok()
}

/// Asks the check at each call of a tool whose question carries one.
pub(crate) struct DiscoveryClearanceGate {
    /// The question of each tool, by the name the model calls it.
    tools: BTreeMap<Box<str>, SensitiveToolPolicy>,
    digest: CardDigest,
    marks: Mutex<Marks>,
    next: Option<Arc<dyn ToolCallConfirmation>>,
}

impl DiscoveryClearanceGate {
    /// The gate for the questions that carry a check, composed with `next`.
    /// Without one it is `next` itself. It needs the id of the call, so a gate
    /// around it has to pass the id and the last check on.
    pub(crate) fn compose<'a>(
        questions: impl IntoIterator<Item = (&'a str, &'a SensitiveToolPolicy)>,
        digest: CardDigest,
        next: Option<Arc<dyn ToolCallConfirmation>>,
    ) -> Option<Arc<dyn ToolCallConfirmation>> {
        let tools = questions
            .into_iter()
            .filter(|(_, question)| question.clearance().is_some())
            .map(|(name, question)| (Box::from(name), question.clone()))
            .collect::<BTreeMap<_, _>>();
        if tools.is_empty() {
            return next;
        }
        Some(Arc::new(Self {
            tools,
            digest,
            marks: Mutex::default(),
            next,
        }))
    }

    /// The question, its check and the digest of the arguments of a call this
    /// gate answers. The digest is `None` for arguments that have none.
    fn question(
        &self,
        call_id: &str,
        tool_name: &str,
        args: &Value,
    ) -> Option<(
        &SensitiveToolPolicy,
        &Arc<dyn CallClearanceCheck>,
        Option<String>,
    )> {
        let question = self.tools.get(tool_name)?;
        Some((
            question,
            question.clearance()?,
            (self.digest)(call_id, tool_name, args),
        ))
    }

    fn marks(&self) -> std::sync::MutexGuard<'_, Marks> {
        self.marks.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

fn mark_key(call_id: &str, tool_name: &str, argument_digest: &str) -> String {
    format!("{call_id}\0{tool_name}\0{argument_digest}")
}

#[async_trait]
impl ToolCallConfirmation for DiscoveryClearanceGate {
    /// Without the id of the call Main cannot answer for it: the person is
    /// asked.
    async fn requires_confirmation(&self, tool_name: &str, args: &Value) -> bool {
        if self.tools.contains_key(tool_name) {
            return true;
        }
        match &self.next {
            Some(next) => next.requires_confirmation(tool_name, args).await,
            None => false,
        }
    }

    async fn requires_confirmation_for_call(
        &self,
        call_id: &str,
        tool_name: &str,
        args: &Value,
    ) -> bool {
        if let Some(next) = &self.next
            && next
                .requires_confirmation_for_call(call_id, tool_name, args)
                .await
        {
            return true;
        }
        let Some((question, check, digest)) = self.question(call_id, tool_name, args) else {
            return false;
        };
        let Some(digest) = digest else {
            return true;
        };
        let key = mark_key(call_id, tool_name, &digest);
        if self.marks().holds(&key, Instant::now()) {
            return false;
        }
        let call = ClearanceCall::of(question, call_id, tool_name, &digest);
        let answer = match check.judge(&call).await {
            CallVerdict::Run if !question.always_asks() => Answer::Run,
            CallVerdict::Run | CallVerdict::Ask => return true,
            CallVerdict::Refuse(message) => Answer::Refuse(message),
        };
        !self.marks().put(key, answer, Instant::now())
    }

    async fn refusal_for_call(
        &self,
        call_id: &str,
        tool_name: &str,
        args: &Value,
    ) -> Option<String> {
        if let Some((question, check, digest)) = self.question(call_id, tool_name, args) {
            let Some(digest) = digest else {
                return Some(NOT_CONFIRMED.to_owned());
            };
            let mark = self
                .marks()
                .take(&mark_key(call_id, tool_name, &digest), Instant::now());
            let refusal = match mark {
                Some(Answer::Run) => None,
                Some(Answer::Refuse(message)) => Some(message),
                None => {
                    check
                        .refusal(&ClearanceCall::of(question, call_id, tool_name, &digest))
                        .await
                }
            };
            if refusal.is_some() {
                return refusal;
            }
        }
        match &self.next {
            Some(next) => next.refusal_for_call(call_id, tool_name, args).await,
            None => None,
        }
    }
}

#[cfg(test)]
#[path = "discovery_clearance_tests.rs"]
mod tests;
