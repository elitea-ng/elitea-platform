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
//! dispatch). The two asks are told from a later, second use of the same call
//! by what the gate remembers, and the memory is keyed by the call id, the
//! toolkit, the tool and the digest of the arguments, never by the call id
//! alone: a provider repeats ids (`call_0` in each response), and an id that
//! comes back with other arguments or another tool is another call.
//!
//! * The first ask of a call goes to Main and, when Main says yes, leaves one
//!   "dispatch to come" mark. The next ask of the same call is the dispatch: it
//!   takes the mark and runs without a second ask or a second count.
//! * Any other ask of the same call (no mark, or the mark is old) goes to Main
//!   again with the next number of that call in its interrupt id, so a second
//!   turn that makes the same call is checked and counted again. When the two
//!   cannot be told apart the call is counted again, never let through free.
//! * A run that is resumed in a new process has no memory. The first ask of a
//!   call names the same interrupt id as before, and Main, which holds the row,
//!   answers it as a repeat and counts nothing. The cost of that is one thing: a
//!   later identical call in the new process names the first row again and
//!   counts nothing until the numbers advance.
//! * The memory is bounded. When it is full a new call asks a person.

use std::collections::{BTreeMap, HashMap};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant};

use adk_rust::agent::ToolCallConfirmation;
use async_trait::async_trait;
use elitea_agent_runtime::toolkits::CallTargets;
use ring::digest;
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
/// The room the id of a use keeps after the call id: `_`, 16 hex digits, `_`
/// and a number.
const INTERRUPT_SUFFIX_BYTES: usize = 1 + 16 + 1 + 10;
/// How long an allowed ask waits for its dispatch before the next ask of the
/// same call counts as a new use.
const DISPATCH_WINDOW: Duration = Duration::from_secs(60);
/// The most calls the memory holds. A call that does not fit asks a person.
const MAX_REMEMBERED_CALLS: usize = 1024;

/// One ask: the call, as the worker knows it.
pub(crate) struct GrantUseAsk<'a> {
    pub(crate) interrupt_id: &'a str,
    /// `sha256:` and the hex digest of the arguments, which the interrupt id
    /// was built from.
    pub(crate) argument_digest: &'a str,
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
    memory: Mutex<Memory>,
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
            memory: Mutex::new(Memory::default()),
            next,
        }))
    }
}

/// What the gate remembers of the calls it has asked about.
#[derive(Default)]
struct Memory {
    /// The allowed asks whose dispatch has not come: the key and when Main
    /// said yes.
    pending: HashMap<String, Instant>,
    /// How many times Main counted each call, by key.
    counted: HashMap<String, u32>,
}

impl Memory {
    /// Takes the dispatch mark of a call. `true` when the ask is the dispatch
    /// of a use that was counted already.
    fn take_dispatch(&mut self, key: &str, now: Instant) -> bool {
        self.pending
            .remove(key)
            .is_some_and(|at| now.saturating_duration_since(at) <= DISPATCH_WINDOW)
    }

    /// The number of the next use of the call, or `None` when the memory is
    /// full and the call is new.
    fn next_number(&self, key: &str) -> Option<u32> {
        match self.counted.get(key) {
            Some(number) => Some(*number),
            None if self.counted.len() >= MAX_REMEMBERED_CALLS => None,
            None => Some(0),
        }
    }

    /// Main said yes to use `number` of the call: the next use is the one after
    /// it, and a dispatch is to come.
    fn allowed(&mut self, key: String, number: u32, now: Instant) {
        self.pending
            .retain(|_, at| now.saturating_duration_since(*at) <= DISPATCH_WINDOW);
        self.counted.insert(key.clone(), number.saturating_add(1));
        self.pending.insert(key, now);
    }
}

/// The key of a call: the id the model gave it, the toolkit, the tool and the
/// digest of the arguments.
fn call_key(call_id: &str, toolkit_name: &str, tool_name: &str, argument_digest: &str) -> String {
    format!("{call_id}\0{toolkit_name}\0{tool_name}\0{argument_digest}")
}

/// The id of a use in Main's ledger. The same call (id, toolkit, tool,
/// arguments) names the same id for the same number, in any process; another
/// tool or other arguments name another one.
fn interrupt_id(
    call_id: &str,
    toolkit_name: &str,
    tool_name: &str,
    argument_digest: &str,
    number: u32,
) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";

    let mut hasher = digest::Context::new(&digest::SHA256);
    for part in [toolkit_name, tool_name, argument_digest] {
        hasher.update(part.as_bytes());
        hasher.update(&[0]);
    }
    let mut id = format!("{INTERRUPT_PREFIX}{call_id}_");
    for byte in hasher.finish().as_ref().iter().take(8) {
        id.push(char::from(DIGITS[usize::from(byte >> 4)]));
        id.push(char::from(DIGITS[usize::from(byte & 0x0f)]));
    }
    if number > 0 {
        id.push('_');
        id.push_str(&number.to_string());
    }
    id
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
        if call_id.is_empty()
            || INTERRUPT_PREFIX.len() + call_id.len() + INTERRUPT_SUFFIX_BYTES
                > MAX_INTERRUPT_ID_BYTES
            || call_id.chars().any(char::is_control)
        {
            return true;
        }
        let Ok(argument_digest) = super::events::unmasked_argument_digest(args) else {
            return true;
        };
        let toolkit_name = tool.approval.toolkit_name();
        let granted_tool = tool.approval.tool_name();
        let key = call_key(call_id, toolkit_name, granted_tool, &argument_digest);
        let number = {
            let mut memory = self.memory.lock().unwrap_or_else(PoisonError::into_inner);
            if memory.take_dispatch(&key, Instant::now()) {
                return false;
            }
            match memory.next_number(&key) {
                Some(number) => number,
                None => return true,
            }
        };
        let interrupt_id = interrupt_id(
            call_id,
            toolkit_name,
            granted_tool,
            &argument_digest,
            number,
        );
        let allowed = self
            .checker
            .allows(&GrantUseAsk {
                interrupt_id: &interrupt_id,
                argument_digest: &argument_digest,
                toolkit_name,
                toolkit_type: &tool.toolkit_type,
                tool_name: granted_tool,
                arguments: args,
            })
            .await;
        if allowed {
            self.memory
                .lock()
                .unwrap_or_else(PoisonError::into_inner)
                .allowed(key, number, Instant::now());
        }
        !allowed
    }

    /// The last check of a call is the wrapped gate's (ADR-0080): a grant adds
    /// none.
    async fn refusal_for_call(
        &self,
        call_id: &str,
        tool_name: &str,
        args: &Value,
    ) -> Option<String> {
        match &self.next {
            Some(next) => next.refusal_for_call(call_id, tool_name, args).await,
            None => None,
        }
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
        let target = self
            .targets
            .get(ask.toolkit_name)
            .filter(|targets| targets.is_of_type(ask.toolkit_type))
            .and_then(|targets| targets.of(ask.tool_name, ask.arguments))
            .filter(|target| target.len() <= MAX_TARGET_BYTES)
            .unwrap_or_default();
        let request = WebhookGrantUseRequest {
            interrupt_id: ask.interrupt_id.to_owned(),
            toolkit_name: ask.toolkit_name.to_owned(),
            toolkit_type: ask.toolkit_type.to_owned(),
            tool_name: ask.tool_name.to_owned(),
            argument_digest: ask.argument_digest.to_owned(),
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

        fn seen(&self) -> Vec<String> {
            self.seen.lock().expect("the record of asks").clone()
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
        let seen = checker.seen();
        assert_eq!(seen.len(), 1);
        assert!(
            seen[0].starts_with("webhook_grant_call-1_") && seen[0].ends_with("|create_issue"),
            "{seen:?}"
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
        assert_eq!(
            checker.asks(),
            2,
            "a refusal is not remembered: the next ask goes to Main again"
        );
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

    async fn one_use(
        gate: &Arc<dyn ToolCallConfirmation>,
        call_id: &str,
        tool: &str,
        args: &Value,
    ) {
        // The loop asks twice for one call: before the batch, at the dispatch.
        for _ in 0..2 {
            assert!(
                !gate
                    .requires_confirmation_for_call(call_id, tool, args)
                    .await,
                "{call_id} {tool}"
            );
        }
    }

    fn two_tool_gate(checker: &Arc<Fixed>) -> Arc<dyn ToolCallConfirmation> {
        let checker: Arc<dyn GrantUseChecker> = Arc::clone(checker) as Arc<dyn GrantUseChecker>;
        WebhookGrantGate::compose(
            [
                (
                    "create_issue",
                    "github",
                    GrantedApproval::new_live(Arc::from("grant-1"), "github", "create_issue"),
                ),
                (
                    "close_issue",
                    "github",
                    GrantedApproval::new_live(Arc::from("grant-1"), "github", "close_issue"),
                ),
            ],
            &checker,
            None,
        )
        .expect("a gate")
    }

    #[tokio::test]
    async fn a_repeated_call_id_with_other_arguments_is_another_call_and_asks_main() {
        let checker = Fixed::new(true);
        let gate = gate(&checker, None);
        one_use(&gate, "call_0", "create_issue", &json!({ "title": "a" })).await;
        one_use(&gate, "call_0", "create_issue", &json!({ "title": "b" })).await;
        assert_eq!(checker.asks(), 2, "the id came back with other arguments");
        let seen = checker.seen();
        assert_ne!(seen[0], seen[1], "the two uses name two interrupt ids");
    }

    #[tokio::test]
    async fn a_repeated_call_id_with_another_tool_is_another_call_and_asks_main() {
        let checker = Fixed::new(true);
        let gate = two_tool_gate(&checker);
        let args = json!({ "n": 1 });
        one_use(&gate, "call_0", "create_issue", &args).await;
        one_use(&gate, "call_0", "close_issue", &args).await;
        assert_eq!(checker.asks(), 2);
        let seen = checker.seen();
        assert_ne!(seen[0], seen[1]);
    }

    #[tokio::test]
    async fn the_same_call_in_a_later_turn_is_checked_and_counted_again() {
        let checker = Fixed::new(true);
        let gate = gate(&checker, None);
        let args = json!({ "title": "a" });
        one_use(&gate, "call_0", "create_issue", &args).await;
        one_use(&gate, "call_0", "create_issue", &args).await;
        one_use(&gate, "call_0", "create_issue", &args).await;
        assert_eq!(checker.asks(), 3, "each use asks once, its dispatch not");
        let seen = checker.seen();
        assert_eq!(
            seen.iter().collect::<std::collections::BTreeSet<_>>().len(),
            3,
            "each use names its own interrupt id: {seen:?}"
        );
    }

    #[tokio::test]
    async fn a_resume_in_a_new_process_names_the_same_interrupt_id() {
        let args = json!({ "title": "a" });
        let first = Fixed::new(true);
        let before = gate(&first, None);
        assert!(
            !before
                .requires_confirmation_for_call("call_0", "create_issue", &args)
                .await
        );
        // The process ends before the dispatch. A new gate has no memory; it
        // asks with the id of the first ask, which Main answers as a repeat.
        let second = Fixed::new(true);
        let after = gate(&second, None);
        one_use(&after, "call_0", "create_issue", &args).await;
        assert_eq!(first.seen(), second.seen());
        assert_eq!(second.asks(), 1);
    }

    #[test]
    fn the_dispatch_mark_is_taken_once_and_expires() {
        let start = Instant::now();
        let mut memory = Memory::default();
        memory.allowed("k".to_owned(), 0, start);
        assert!(memory.take_dispatch("k", start));
        assert!(!memory.take_dispatch("k", start), "taken once");
        memory.allowed("k".to_owned(), 1, start);
        assert!(
            !memory.take_dispatch("k", start + DISPATCH_WINDOW + Duration::from_secs(1)),
            "an old mark is not a dispatch"
        );
        assert_eq!(memory.next_number("k"), Some(2));
    }

    #[test]
    fn the_memory_is_bounded_and_a_new_call_that_does_not_fit_asks_a_person() {
        let now = Instant::now();
        let mut memory = Memory::default();
        for index in 0..MAX_REMEMBERED_CALLS {
            memory.allowed(format!("k{index}"), 0, now);
        }
        assert_eq!(memory.counted.len(), MAX_REMEMBERED_CALLS);
        assert_eq!(memory.next_number("new"), None);
        assert_eq!(
            memory.next_number("k0"),
            Some(1),
            "a call that is remembered keeps its number"
        );
        let later = now + DISPATCH_WINDOW + Duration::from_secs(1);
        memory.allowed("k0".to_owned(), 1, later);
        assert_eq!(memory.pending.len(), 1, "expired marks are dropped");
    }

    #[tokio::test]
    async fn a_full_memory_asks_a_person_for_a_new_call_without_asking_main() {
        let checker = Fixed::new(true);
        let gate = gate(&checker, None);
        for index in 0..MAX_REMEMBERED_CALLS {
            assert!(
                !gate
                    .requires_confirmation_for_call(
                        &format!("c{index}"),
                        "create_issue",
                        &json!({})
                    )
                    .await
            );
        }
        let before = checker.asks();
        assert!(
            gate.requires_confirmation_for_call("one-more", "create_issue", &json!({}))
                .await
        );
        assert_eq!(checker.asks(), before);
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
