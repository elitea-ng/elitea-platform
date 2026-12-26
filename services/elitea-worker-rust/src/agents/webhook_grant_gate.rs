//! The check of a webhook grant at every granted call (ADR-0069 decision
//! 14.2a, #4588).
//!
//! The grant of an inbound webhook names tools that may run without asking. A
//! person's grant is applied here: the call runs and an event tells Main
//! afterwards. The grant of a webhook is not. Main can end it at any moment
//! (the owner withdraws it, it reaches its end, a switch goes off, a limit of
//! the day is reached), and a run that is already going must notice. So this
//! gate asks Main at EVERY call of a granted tool, over the claim-bound content
//! listener, and Main answers in one step that also writes the ledger row of
//! the use and takes the place of the day.
//!
//! * A yes lets the call run without asking.
//! * Anything else asks a person at that call: a no, a refusal, an answer that
//!   does not read, an error, a timeout. The gate never reads a failure as a
//!   yes, and the pause is a pause, not a stop: the run goes on after the
//!   answer of the person.
//! * It lifts only the approval pause of a tool the grant names. The gates it
//!   wraps (the read-untrusted-then-act rule, `ask_user`, the workspace
//!   command) are asked first, and any of them can still ask. Deny rules,
//!   guardrails, target lists, caps, budgets and the breaker are other layers
//!   that this gate does not touch.
//!
//! The loop asks a gate twice for one call (before the batch and at the
//! dispatch), so the answer of Main is kept for the id of the call: one call,
//! one ask, one row.

use std::collections::{BTreeMap, HashMap};
use std::sync::{Arc, Mutex, PoisonError};

use adk_rust::agent::ToolCallConfirmation;
use async_trait::async_trait;
use elitea_agent_runtime::toolkits::CallTargets;
use serde_json::Value;

use super::unattended::GrantedApproval;
use crate::protocol::control::ClaimBoundRuntimeContextAuthority;
use crate::transport::platform_client::PlatformClient;
use crate::transport::runtime_context::WebhookGrantUseRequest;

/// The id of a use in Main's ledger: the id of the call under a prefix, so it
/// never meets the id of the pause of a person for the same call.
const INTERRUPT_PREFIX: &str = "webhook_grant_";
/// The longest id Main's ledger takes is 512 bytes.
const MAX_INTERRUPT_ID_BYTES: usize = 400;
/// The longest target Main's ledger takes.
const MAX_TARGET_BYTES: usize = 512;

/// One ask: the call, as the worker knows it.
pub(crate) struct GrantUseAsk<'a> {
    pub(crate) interrupt_id: &'a str,
    pub(crate) toolkit_name: &'a str,
    pub(crate) toolkit_type: &'a str,
    pub(crate) tool_name: &'a str,
    pub(crate) arguments: &'a Value,
}

/// Whether Main lets one granted call run without asking.
#[async_trait]
pub(crate) trait GrantUseChecker: Send + Sync {
    /// `true` only when Main answered yes. Every failure is `false`.
    async fn allows(&self, ask: &GrantUseAsk<'_>) -> bool;
}

struct LiveTool {
    toolkit_type: Box<str>,
    approval: GrantedApproval,
}

/// Asks Main at each call of a tool a webhook grant names.
pub(crate) struct WebhookGrantGate {
    tools: BTreeMap<Box<str>, LiveTool>,
    checker: Arc<dyn GrantUseChecker>,
    /// The answer of Main for each call id: the loop asks twice for one call.
    decided: Mutex<HashMap<String, bool>>,
    next: Option<Arc<dyn ToolCallConfirmation>>,
}

impl WebhookGrantGate {
    /// The gate for `tools` (the model-visible name, the toolkit type and the
    /// approval of each tool the webhook grant names), composed with `next`.
    /// Without a tool it is `next` itself.
    pub(crate) fn compose<'a, I>(
        tools: I,
        checker: &Arc<dyn GrantUseChecker>,
        next: Option<Arc<dyn ToolCallConfirmation>>,
    ) -> Option<Arc<dyn ToolCallConfirmation>>
    where
        I: IntoIterator<Item = (&'a str, &'a str, GrantedApproval)>,
    {
        let tools = tools
            .into_iter()
            .map(|(name, toolkit_type, approval)| {
                (
                    Box::from(name),
                    LiveTool {
                        toolkit_type: Box::from(toolkit_type),
                        approval,
                    },
                )
            })
            .collect::<BTreeMap<Box<str>, LiveTool>>();
        if tools.is_empty() {
            return next;
        }
        Some(Arc::new(Self {
            tools,
            checker: Arc::clone(checker),
            decided: Mutex::new(HashMap::new()),
            next,
        }))
    }

    fn remembered(&self, call_id: &str) -> Option<bool> {
        self.decided
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .get(call_id)
            .copied()
    }

    fn remember(&self, call_id: &str, allowed: bool) {
        self.decided
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .insert(call_id.to_owned(), allowed);
    }
}

#[async_trait]
impl ToolCallConfirmation for WebhookGrantGate {
    /// A call without the id of the call cannot be answered once: a granted
    /// tool asks a person.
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
        let next_asks = match &self.next {
            Some(next) => {
                next.requires_confirmation_for_call(call_id, tool_name, args)
                    .await
            }
            None => false,
        };
        let Some(tool) = self.tools.get(tool_name) else {
            return next_asks;
        };
        if next_asks {
            return true;
        }
        if let Some(allowed) = self.remembered(call_id) {
            return !allowed;
        }
        let interrupt_id = format!("{INTERRUPT_PREFIX}{call_id}");
        if call_id.is_empty()
            || interrupt_id.len() > MAX_INTERRUPT_ID_BYTES
            || interrupt_id.chars().any(char::is_control)
        {
            return true;
        }
        let allowed = self
            .checker
            .allows(&GrantUseAsk {
                interrupt_id: &interrupt_id,
                toolkit_name: tool.approval.toolkit_name(),
                toolkit_type: &tool.toolkit_type,
                tool_name: tool.approval.tool_name(),
                arguments: args,
            })
            .await;
        self.remember(call_id, allowed);
        !allowed
    }
}

/// The check over the claim-bound content listener. The target of the call is
/// the one the guard of the same toolkit resolves (ADR-0044 amendment 2).
pub(crate) struct PlatformGrantChecker {
    platform: Arc<PlatformClient>,
    authority: Arc<ClaimBoundRuntimeContextAuthority>,
    /// The target resolver of each toolkit that has targets, by the name the
    /// grant gives the toolkit.
    targets: BTreeMap<Box<str>, CallTargets>,
}

impl PlatformGrantChecker {
    pub(crate) fn new(
        platform: Arc<PlatformClient>,
        authority: Arc<ClaimBoundRuntimeContextAuthority>,
        targets: BTreeMap<Box<str>, CallTargets>,
    ) -> Self {
        Self {
            platform,
            authority,
            targets,
        }
    }
}

#[async_trait]
impl GrantUseChecker for PlatformGrantChecker {
    async fn allows(&self, ask: &GrantUseAsk<'_>) -> bool {
        let Ok(argument_digest) = super::events::unmasked_argument_digest(ask.arguments) else {
            return false;
        };
        let target = self
            .targets
            .get(ask.toolkit_name)
            .and_then(|targets| targets.of(ask.tool_name, ask.arguments))
            .filter(|target| target.len() <= MAX_TARGET_BYTES)
            .unwrap_or_default();
        let request = WebhookGrantUseRequest {
            interrupt_id: ask.interrupt_id.to_owned(),
            toolkit_name: ask.toolkit_name.to_owned(),
            toolkit_type: ask.toolkit_type.to_owned(),
            tool_name: ask.tool_name.to_owned(),
            argument_digest,
            target,
        };
        match self
            .platform
            .use_webhook_grant(&self.authority, &request)
            .await
        {
            Ok(answer) => answer.allowed,
            Err(error) => {
                tracing::warn!(
                    event = "webhook_grant_check_failed",
                    error = %error,
                    "the check of a webhook grant failed; the call asks a person"
                );
                false
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::{AtomicUsize, Ordering};

    use serde_json::json;

    use super::*;

    /// Answers a fixed decision and counts the asks.
    struct Fixed {
        allowed: bool,
        asks: AtomicUsize,
        seen: Mutex<Vec<String>>,
    }

    impl Fixed {
        fn new(allowed: bool) -> Arc<Self> {
            Arc::new(Self {
                allowed,
                asks: AtomicUsize::new(0),
                seen: Mutex::new(Vec::new()),
            })
        }

        fn asks(&self) -> usize {
            self.asks.load(Ordering::SeqCst)
        }
    }

    #[async_trait]
    impl GrantUseChecker for Fixed {
        async fn allows(&self, ask: &GrantUseAsk<'_>) -> bool {
            self.asks.fetch_add(1, Ordering::SeqCst);
            self.seen
                .lock()
                .expect("the record of asks")
                .push(format!("{}|{}", ask.interrupt_id, ask.tool_name));
            self.allowed
        }
    }

    struct Asks;

    #[async_trait]
    impl ToolCallConfirmation for Asks {
        async fn requires_confirmation(&self, tool_name: &str, _: &Value) -> bool {
            tool_name == "create_issue"
        }
    }

    fn gate(
        checker: &Arc<Fixed>,
        next: Option<Arc<dyn ToolCallConfirmation>>,
    ) -> Arc<dyn ToolCallConfirmation> {
        let checker: Arc<dyn GrantUseChecker> = Arc::clone(checker) as Arc<dyn GrantUseChecker>;
        WebhookGrantGate::compose(
            [(
                "create_issue",
                "github",
                GrantedApproval::new_live(Arc::from("grant-1"), "github", "create_issue"),
            )],
            &checker,
            next,
        )
        .expect("a gate")
    }

    #[tokio::test]
    async fn a_yes_lets_the_call_run_and_one_call_is_one_ask() {
        let checker = Fixed::new(true);
        let gate = gate(&checker, None);
        let args = json!({ "title": "x" });
        // The loop asks twice for one call.
        for _ in 0..2 {
            assert!(
                !gate
                    .requires_confirmation_for_call("call-1", "create_issue", &args)
                    .await
            );
        }
        assert_eq!(checker.asks(), 1);
        assert_eq!(
            checker.seen.lock().expect("the record of asks").as_slice(),
            ["webhook_grant_call-1|create_issue"]
        );
        // Another call is another ask.
        assert!(
            !gate
                .requires_confirmation_for_call("call-2", "create_issue", &args)
                .await
        );
        assert_eq!(checker.asks(), 2);
    }

    #[tokio::test]
    async fn anything_but_a_yes_asks_a_person() {
        let checker = Fixed::new(false);
        let gate = gate(&checker, None);
        for _ in 0..2 {
            assert!(
                gate.requires_confirmation_for_call("call-1", "create_issue", &json!({}))
                    .await
            );
        }
        assert_eq!(checker.asks(), 1, "a refusal is kept for the call too");
    }

    #[tokio::test]
    async fn a_call_without_its_id_asks_a_person() {
        let checker = Fixed::new(true);
        let gate = gate(&checker, None);
        assert!(gate.requires_confirmation("create_issue", &json!({})).await);
        assert_eq!(checker.asks(), 0);
    }

    #[tokio::test]
    async fn an_unusable_call_id_asks_a_person_without_asking_main() {
        let checker = Fixed::new(true);
        let gate = gate(&checker, None);
        let long = "x".repeat(500);
        for call_id in ["", "a\nb", long.as_str()] {
            assert!(
                gate.requires_confirmation_for_call(call_id, "create_issue", &json!({}))
                    .await,
                "{call_id:?}"
            );
        }
        assert_eq!(checker.asks(), 0);
    }

    #[tokio::test]
    async fn a_gate_the_call_passes_first_can_still_ask() {
        let checker = Fixed::new(true);
        let gate = gate(&checker, Some(Arc::new(Asks)));
        assert!(
            gate.requires_confirmation_for_call("call-1", "create_issue", &json!({}))
                .await,
            "the wrapped gate asks, so Main is not asked and no row is written"
        );
        assert_eq!(checker.asks(), 0);
    }

    #[tokio::test]
    async fn a_tool_the_grant_does_not_name_is_left_to_the_wrapped_gate() {
        let checker = Fixed::new(true);
        let gate = gate(&checker, None);
        assert!(
            !gate
                .requires_confirmation_for_call("call-1", "list_issues", &json!({}))
                .await
        );
        assert!(!gate.requires_confirmation("list_issues", &json!({})).await);
        assert_eq!(checker.asks(), 0);
    }

    #[test]
    fn without_a_tool_the_gate_is_the_wrapped_gate() {
        let checker: Arc<dyn GrantUseChecker> = Fixed::new(true);
        assert!(
            WebhookGrantGate::compose(
                std::iter::empty::<(&str, &str, GrantedApproval)>(),
                &checker,
                None
            )
            .is_none()
        );
    }
}
