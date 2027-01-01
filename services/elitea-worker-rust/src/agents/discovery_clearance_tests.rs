use std::collections::BTreeMap;
use std::sync::atomic::{AtomicUsize, Ordering};

use serde_json::json;

use super::*;
use elitea_agent_runtime::approval_policy::{ApprovalPolicy, RiskTier};
use elitea_agent_runtime::tool_category::ToolCategory;

/// Answers every call alike and counts what it was asked.
struct Scripted {
    verdict: CallVerdict,
    refusal: Option<String>,
    judged: AtomicUsize,
    dispatched: AtomicUsize,
}

impl Scripted {
    fn new(verdict: CallVerdict, refusal: Option<&str>) -> Arc<Self> {
        Arc::new(Self {
            verdict,
            refusal: refusal.map(str::to_owned),
            judged: AtomicUsize::new(0),
            dispatched: AtomicUsize::new(0),
        })
    }

    fn asked(&self) -> (usize, usize) {
        (
            self.judged.load(Ordering::SeqCst),
            self.dispatched.load(Ordering::SeqCst),
        )
    }
}

#[async_trait]
impl CallClearanceCheck for Scripted {
    async fn judge(&self, _: &ClearanceCall<'_>) -> CallVerdict {
        self.judged.fetch_add(1, Ordering::SeqCst);
        self.verdict.clone()
    }

    async fn refusal(&self, _: &ClearanceCall<'_>) -> Option<String> {
        self.dispatched.fetch_add(1, Ordering::SeqCst);
        self.refusal.clone()
    }

    fn for_agent_version(&self, _: ApplicationVersionId) -> Arc<dyn CallClearanceCheck> {
        Scripted::new(self.verdict.clone(), self.refusal.as_deref())
    }
}

fn policy(check: &Arc<Scripted>) -> ToolAdmissionPolicy {
    let check: Arc<dyn CallClearanceCheck> = Arc::clone(check) as Arc<dyn CallClearanceCheck>;
    ToolAdmissionPolicy::new(&[], &BTreeMap::new())
        .expect("an empty policy")
        .with_discovery_floor()
        .with_call_clearance(check)
}

fn gate_for(
    policy: &ToolAdmissionPolicy,
    next: Option<Arc<dyn ToolCallConfirmation>>,
) -> Arc<dyn ToolCallConfirmation> {
    let write = policy
        .sensitive_tool("github", "Kit", "create_issue")
        .expect("a write asks");
    let read = policy
        .checked_read_in("github", "Kit", None, "get_issue")
        .expect("a read is checked");
    DiscoveryClearanceGate::compose(
        [("create_issue", &write), ("get_issue", &read)],
        agent_card_digest,
        next,
    )
    .expect("a gate")
}

const TOOLS: [&str; 2] = ["create_issue", "get_issue"];

#[tokio::test]
async fn a_yes_runs_the_call_and_one_call_is_one_check() {
    let check = Scripted::new(CallVerdict::Run, Some("not asked"));
    let gate = gate_for(&policy(&check), None);
    let args = json!({"title": "x"});
    for (place, tool) in TOOLS.into_iter().enumerate() {
        // The loop asks twice, and then takes the last check.
        for _ in 0..2 {
            assert!(
                !gate
                    .requires_confirmation_for_call("call-1", tool, &args)
                    .await
            );
        }
        assert_eq!(gate.refusal_for_call("call-1", tool, &args).await, None);
        assert_eq!(check.asked(), (place + 1, 0));
    }
}

#[tokio::test]
async fn a_question_is_asked_every_time_and_its_approval_is_checked_again() {
    let check = Scripted::new(CallVerdict::Ask, Some("no longer allowed"));
    let gate = gate_for(&policy(&check), None);
    for _ in 0..2 {
        assert!(
            gate.requires_confirmation_for_call("call-1", "create_issue", &json!({}))
                .await
        );
    }
    assert_eq!(
        gate.refusal_for_call("call-1", "create_issue", &json!({}))
            .await
            .as_deref(),
        Some("no longer allowed")
    );
    assert_eq!(check.asked(), (2, 1));
}

#[tokio::test]
async fn a_no_asks_nobody_and_answers_the_call() {
    let check = Scripted::new(CallVerdict::Refuse("paused".to_owned()), None);
    let gate = gate_for(&policy(&check), None);
    assert!(
        !gate
            .requires_confirmation_for_call("call-1", "create_issue", &json!({}))
            .await
    );
    assert_eq!(
        gate.refusal_for_call("call-1", "create_issue", &json!({}))
            .await
            .as_deref(),
        Some("paused")
    );
    assert_eq!(check.asked(), (1, 0));
}

/// A provider repeats call ids, and a model repeats calls: an answer is for
/// one dispatch of the same arguments.
#[tokio::test]
async fn an_answer_is_used_once_and_only_for_the_same_call() {
    let check = Scripted::new(CallVerdict::Run, Some("checked again"));
    let gate = gate_for(&policy(&check), None);
    let args = json!({"title": "x"});
    assert!(
        !gate
            .requires_confirmation_for_call("call-1", "create_issue", &args)
            .await
    );
    for (call, tool, other) in [
        ("call-2", "create_issue", args.clone()),
        ("call-1", "get_issue", args.clone()),
        ("call-1", "create_issue", json!({"title": "y"})),
    ] {
        assert!(gate.refusal_for_call(call, tool, &other).await.is_some());
    }
    assert_eq!(
        gate.refusal_for_call("call-1", "create_issue", &args).await,
        None
    );
    assert!(
        gate.refusal_for_call("call-1", "create_issue", &args)
            .await
            .is_some()
    );
}

/// Without the id of the call Main cannot answer for it.
#[tokio::test]
async fn a_call_without_its_id_asks_the_person() {
    let check = Scripted::new(CallVerdict::Run, None);
    let gate = gate_for(&policy(&check), None);
    for tool in TOOLS {
        assert!(gate.requires_confirmation(tool, &json!({})).await);
    }
    assert!(!gate.requires_confirmation("other", &json!({})).await);
    assert_eq!(check.asked(), (0, 0));
}

/// A rule beside the floor asks for the tool: a yes of Main does not lift it.
#[tokio::test]
async fn a_yes_lifts_no_other_rule() {
    let check = Scripted::new(CallVerdict::Run, None);
    let policy = policy(&check).with_approval_policy(Arc::new(ApprovalPolicy::new(
        RiskTier::High,
        [ToolCategory::Write],
    )));
    let gate = gate_for(&policy, None);
    assert!(
        gate.requires_confirmation_for_call("call-1", "create_issue", &json!({}))
            .await
    );
}

struct Inner;

#[async_trait]
impl ToolCallConfirmation for Inner {
    async fn requires_confirmation(&self, tool_name: &str, _: &Value) -> bool {
        tool_name == "get_issue" || tool_name == "asks"
    }

    async fn refusal_for_call(&self, _: &str, tool_name: &str, _: &Value) -> Option<String> {
        (tool_name == "asks").then(|| "inner".to_owned())
    }
}

/// The gate inside still asks for its tools, also for one that Main lets run.
#[tokio::test]
async fn the_gate_inside_still_asks() {
    let check = Scripted::new(CallVerdict::Run, None);
    let gate = gate_for(&policy(&check), Some(Arc::new(Inner)));
    for (tool, asks) in [("get_issue", true), ("asks", true), ("create_issue", false)] {
        assert_eq!(
            gate.requires_confirmation_for_call("call-1", tool, &json!({}))
                .await,
            asks,
            "{tool}"
        );
    }
    assert_eq!(
        gate.refusal_for_call("call-1", "asks", &json!({}))
            .await
            .as_deref(),
        Some("inner")
    );
}

/// Questions without a check add no gate.
#[test]
fn a_run_without_a_check_has_no_gate() {
    let plain = ToolAdmissionPolicy::new(&[], &BTreeMap::new())
        .expect("an empty policy")
        .with_discovery_floor();
    let write = plain
        .sensitive_tool("github", "Kit", "create_issue")
        .expect("a write asks");
    assert!(
        DiscoveryClearanceGate::compose([("create_issue", &write)], agent_card_digest, None)
            .is_none()
    );
}

#[test]
fn old_answers_go_and_a_full_memory_takes_no_more() {
    let start = Instant::now();
    let mut marks = Marks::default();
    for index in 0..MAX_MARKS {
        assert!(marks.put(index.to_string(), Answer::Run, start));
    }
    assert!(!marks.put("one more".to_owned(), Answer::Run, start));
    let later = start + DISPATCH_WINDOW + Duration::from_secs(1);
    assert!(!marks.holds("0", later));
    assert!(marks.take("1", later).is_none());
    assert!(marks.put("one more".to_owned(), Answer::Run, later));
}
