use super::*;

#[tokio::test]
async fn a_refusal_inside_a_call_is_recorded_for_that_call() {
    let notices = ToolNotices::new();
    call(Arc::clone(&notices), "call-1", async {
        note(ToolNoticeKind::ToolDenied);
    })
    .await;
    call(Arc::clone(&notices), "call-2", async {}).await;
    assert_eq!(notices.take("call-1"), Some(ToolNoticeKind::ToolDenied));
    assert_eq!(notices.take("call-1"), None, "a refusal is taken once");
    assert_eq!(notices.take("call-2"), None);
}

#[tokio::test]
async fn the_first_refusal_of_a_call_wins() {
    let notices = ToolNotices::new();
    call(Arc::clone(&notices), "call-1", async {
        note(ToolNoticeKind::ToolDenied);
        note(ToolNoticeKind::EgressRefused);
    })
    .await;
    assert_eq!(notices.take("call-1"), Some(ToolNoticeKind::ToolDenied));
}

#[tokio::test]
async fn nothing_is_recorded_outside_a_call() {
    note(ToolNoticeKind::ToolDenied);
    let notices = ToolNotices::new();
    call(Arc::clone(&notices), "call-1", async {}).await;
    note(ToolNoticeKind::ToolDenied);
    assert_eq!(notices.take("call-1"), None);
}

#[tokio::test]
async fn a_spawned_task_carries_the_call() {
    let notices = ToolNotices::new();
    call(Arc::clone(&notices), "call-1", async {
        tokio::spawn(carry(async { note(ToolNoticeKind::EgressRefused) }))
            .await
            .expect("task");
    })
    .await;
    assert_eq!(notices.take("call-1"), Some(ToolNoticeKind::EgressRefused));
}

#[tokio::test]
async fn a_task_spawned_without_carry_records_nothing() {
    let notices = ToolNotices::new();
    call(Arc::clone(&notices), "call-1", async {
        tokio::spawn(async { note(ToolNoticeKind::EgressRefused) })
            .await
            .expect("task");
    })
    .await;
    assert_eq!(notices.take("call-1"), None);
}

#[test]
fn the_record_is_bounded() {
    let notices = ToolNotices::default();
    for index in 0..MAX_PENDING_NOTICES + 10 {
        notices.record(&format!("call-{index}"), ToolNoticeKind::ToolDenied);
    }
    assert_eq!(
        notices.take(&format!("call-{}", MAX_PENDING_NOTICES + 1)),
        None
    );
    let long = "x".repeat(MAX_CALL_ID_BYTES + 1);
    notices.record(&long, ToolNoticeKind::ToolDenied);
    assert_eq!(notices.take(&long), None);
    notices.record("", ToolNoticeKind::ToolDenied);
    assert_eq!(notices.take(""), None);
}

#[test]
fn the_kinds_are_the_schema_values() {
    assert_eq!(ToolNoticeKind::ToolDenied.as_str(), "tool_denied");
    assert_eq!(
        ToolNoticeKind::ApprovalRejected.as_str(),
        "approval_rejected"
    );
    assert_eq!(ToolNoticeKind::EgressRefused.as_str(), "egress_refused");
}
