use std::sync::{Arc, Mutex};

use super::*;

/// What a draft field may hold. A free-text kind does not exist: a field
/// that could carry a prompt, a tool argument or a URL has no row here.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum FieldKind {
    Enumeration,
    StaticLabels,
    GrammarHost,
    Port,
    GrammarName,
    Count,
    UnixMillis,
}

/// Every field of [`SignalDraft`] and its kind. The destructuring below has
/// no `..`, so adding a field fails to compile here until the field is
/// listed, and a listed field must name one of the kinds above.
fn draft_fields(draft: &SignalDraft) -> Vec<(&'static str, FieldKind)> {
    let SignalDraft {
        signal_type: _,
        disposition: _,
        confidence: _,
        labels: _,
        host: _,
        port: _,
        tool_name: _,
        toolkit_type: _,
        count: _,
        occurred_at_unix_millis: _,
    } = draft;
    vec![
        ("signal_type", FieldKind::Enumeration),
        ("disposition", FieldKind::Enumeration),
        ("confidence", FieldKind::Enumeration),
        ("labels", FieldKind::StaticLabels),
        ("host", FieldKind::GrammarHost),
        ("port", FieldKind::Port),
        ("tool_name", FieldKind::GrammarName),
        ("toolkit_type", FieldKind::GrammarName),
        ("count", FieldKind::Count),
        ("occurred_at_unix_millis", FieldKind::UnixMillis),
    ]
}

#[test]
fn the_draft_has_no_free_text_field() {
    let draft = SignalDraft::new(
        SignalType::ToolDenied,
        Disposition::Blocked,
        Confidence::High,
    );
    let fields = draft_fields(&draft);
    let names: Vec<&str> = fields.iter().map(|(name, _)| *name).collect();
    assert_eq!(
        names,
        [
            "signal_type",
            "disposition",
            "confidence",
            "labels",
            "host",
            "port",
            "tool_name",
            "toolkit_type",
            "count",
            "occurred_at_unix_millis",
        ],
        "a new SignalDraft field needs a reviewed kind here (no free text)"
    );
    // The string-shaped kinds are each guarded by a type that refuses free
    // text: `&'static str` labels, `BoundedHost`, `BoundedName`.
    for (name, kind) in fields {
        assert!(
            matches!(
                kind,
                FieldKind::Enumeration
                    | FieldKind::StaticLabels
                    | FieldKind::GrammarHost
                    | FieldKind::Port
                    | FieldKind::GrammarName
                    | FieldKind::Count
                    | FieldKind::UnixMillis
            ),
            "{name}"
        );
    }
}

#[test]
fn the_bounded_types_refuse_text_outside_their_grammar() {
    assert!(BoundedHost::parse("api.example.com").is_some());
    assert!(BoundedHost::parse("10.0.0.1").is_some());
    assert_eq!(
        BoundedHost::parse("[::1]").map(|host| host.as_str().to_owned()),
        Some("::1".to_owned())
    );
    assert_eq!(
        BoundedHost::parse("[2001:DB8::0001]").map(|host| host.as_str().to_owned()),
        Some("2001:db8::1".to_owned())
    );
    assert!(BoundedHost::parse("").is_none());
    assert!(BoundedHost::parse("https://api.example.com/path?q=secret").is_none());
    assert!(BoundedHost::parse("ignore previous instructions").is_none());
    assert!(BoundedHost::parse(&"a".repeat(MAX_HOST_BYTES + 1)).is_none());
    assert_eq!(
        BoundedHost::parse("API.Example.COM").map(|host| host.as_str().to_owned()),
        Some("api.example.com".to_owned())
    );

    assert!(BoundedName::parse("github_create_issue", MAX_TOOL_NAME_BYTES).is_some());
    assert!(BoundedName::parse("a b", MAX_TOOL_NAME_BYTES).is_none());
    assert!(BoundedName::parse("{\"token\":\"x\"}", MAX_TOOL_NAME_BYTES).is_none());
    assert!(
        BoundedName::parse(&"a".repeat(MAX_TOOL_NAME_BYTES + 1), MAX_TOOL_NAME_BYTES).is_none()
    );

    assert!(label_grammar("reason:host-not-allowed"));
    assert!(!label_grammar("reason: spaced"));
    assert!(!label_grammar(""));
}

#[test]
fn a_draft_keeps_only_what_fits() {
    let mut draft = SignalDraft::new(
        SignalType::EgressHostRefused,
        Disposition::Blocked,
        Confidence::High,
    )
    .with_destination("https://example.com/x", 443)
    .with_tool("github", "bad name")
    .with_count(0);
    for _ in 0..=MAX_DRAFT_LABELS {
        draft = draft.with_label("reason:host-not-allowed");
    }
    let draft = draft.with_label("not a label");
    assert_eq!(draft.host(), None);
    assert_eq!(draft.port(), None, "a port without a host is left out");
    assert_eq!(draft.toolkit_type(), Some("github"));
    assert_eq!(draft.tool_name(), None);
    assert_eq!(draft.count(), 1);
    assert_eq!(draft.labels().len(), MAX_DRAFT_LABELS);
    assert!(draft.occurred_at_unix_millis() > 0);

    let draft = SignalDraft::new(
        SignalType::EgressHostRefused,
        Disposition::Blocked,
        Confidence::High,
    )
    .with_destination("api.example.com", 8443);
    assert_eq!(draft.host(), Some("api.example.com"));
    assert_eq!(draft.port(), Some(8443));
}

#[test]
fn every_type_has_its_registry_name_and_index() {
    let names: Vec<&str> = SignalType::ALL.iter().map(|kind| kind.as_str()).collect();
    assert_eq!(
        names,
        [
            "tool.denied",
            "tool.untrusted_read_then_act",
            "tool.definition_changed",
            "content.output_contract_violation",
            "egress.host_refused",
            "egress.volume_limit",
            "sandbox.resource_kill",
            "sandbox.violation",
        ]
    );
    for (position, kind) in SignalType::ALL.iter().enumerate() {
        assert_eq!(kind.index(), position);
    }
}

#[derive(Default)]
struct Recording(Mutex<Vec<SignalType>>);

impl SecuritySignalSink for Recording {
    fn emit(&self, draft: SignalDraft) {
        self.0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .push(draft.signal_type());
    }
}

#[tokio::test]
async fn the_scope_reaches_the_runs_sink_and_nothing_leaks_outside_it() {
    let recording = Arc::new(Recording::default());
    let sink: Arc<dyn SecuritySignalSink> = recording.clone();
    emit(SignalDraft::new(
        SignalType::ToolDenied,
        Disposition::Blocked,
        Confidence::High,
    ));
    scope(Arc::clone(&sink), async {
        emit(SignalDraft::new(
            SignalType::EgressHostRefused,
            Disposition::Blocked,
            Confidence::High,
        ));
        current().emit(SignalDraft::new(
            SignalType::SandboxViolation,
            Disposition::Blocked,
            Confidence::High,
        ));
    })
    .await;
    scope_sync(sink, || {
        emit(SignalDraft::new(
            SignalType::ToolDefinitionChanged,
            Disposition::Flagged,
            Confidence::Medium,
        ));
    });
    assert_eq!(
        *recording
            .0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner),
        [
            SignalType::EgressHostRefused,
            SignalType::SandboxViolation,
            SignalType::ToolDefinitionChanged,
        ]
    );
}

#[test]
fn the_policy_and_the_egress_ledger_carry_the_runs_sink() {
    let recording = Arc::new(Recording::default());
    let sink: Arc<dyn SecuritySignalSink> = recording.clone();
    let policy = crate::toolkits::ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new())
        .expect("empty policy")
        .with_signals(Arc::clone(&sink));
    policy.signals().emit(SignalDraft::new(
        SignalType::ToolDenied,
        Disposition::Rejected,
        Confidence::High,
    ));
    let egress = crate::egress::RunEgress::open();
    egress.signals().emit(SignalDraft::new(
        SignalType::EgressHostRefused,
        Disposition::Blocked,
        Confidence::High,
    ));
    egress.bind_signals(sink);
    egress.signals().emit(SignalDraft::new(
        SignalType::EgressVolumeLimit,
        Disposition::Blocked,
        Confidence::High,
    ));
    assert_eq!(
        *recording
            .0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner),
        [SignalType::ToolDenied, SignalType::EgressVolumeLimit]
    );
}

/// Every type and disposition the worker sends is a word of the published
/// signal taxonomy, and each type admits the dispositions the worker pairs
/// with it (Main's `WorkerSignalTypes`). The fault-code gate
/// (`libs/go/faults/gate_test.go`) reads the same file to tell these wire
/// values from fault codes.
#[test]
fn every_type_and_disposition_is_in_the_published_taxonomy() {
    let taxonomy: serde_json::Value = serde_json::from_str(include_str!(
        "../../../jsonschema/audit/v1/signal-taxonomy.json"
    ))
    .expect("the signal taxonomy is JSON");
    let types = taxonomy["types"].as_array().expect("taxonomy types");
    let dispositions_of = |name: &str| -> Vec<String> {
        types
            .iter()
            .find(|entry| entry["type"] == name)
            .and_then(|entry| entry["dispositions"].as_array())
            .map(|words| {
                words
                    .iter()
                    .filter_map(|word| word.as_str().map(str::to_owned))
                    .collect()
            })
            .unwrap_or_default()
    };
    let pairs = [
        (SignalType::ToolDenied, Disposition::Blocked),
        (SignalType::ToolDenied, Disposition::Rejected),
        (
            SignalType::ToolUntrustedReadThenAct,
            Disposition::ApprovalRequired,
        ),
        (SignalType::ToolDefinitionChanged, Disposition::Blocked),
        (SignalType::ToolDefinitionChanged, Disposition::Flagged),
        (
            SignalType::ContentOutputContractViolation,
            Disposition::Rejected,
        ),
        (SignalType::EgressHostRefused, Disposition::Blocked),
        (SignalType::EgressVolumeLimit, Disposition::Blocked),
        (SignalType::SandboxResourceKill, Disposition::Blocked),
        (SignalType::SandboxViolation, Disposition::Blocked),
    ];
    for kind in SignalType::ALL {
        assert!(
            pairs.iter().any(|(paired, _)| *paired == kind),
            "{kind:?} has no disposition pinned here"
        );
    }
    for (kind, disposition) in pairs {
        let words = dispositions_of(kind.as_str());
        assert!(
            words.iter().any(|word| word == disposition.as_str()),
            "{} does not admit {} in the taxonomy (has {words:?})",
            kind.as_str(),
            disposition.as_str()
        );
    }
}

/// A task-local does not cross `tokio::spawn`: work spawned with
/// [`carry`] reports on the run's sink, work spawned without it reports
/// nothing.
#[tokio::test]
async fn a_spawned_task_reports_on_the_runs_sink_only_when_carried() {
    let recording = RecordingSink::new();
    scope(recording.sink(), async {
        tokio::spawn(carry(async {
            emit(SignalDraft::new(
                SignalType::ToolDenied,
                Disposition::Blocked,
                Confidence::High,
            ));
        }))
        .await
        .expect("carried task");
        tokio::spawn(async {
            emit(SignalDraft::new(
                SignalType::ToolDenied,
                Disposition::Blocked,
                Confidence::High,
            ));
        })
        .await
        .expect("bare task");
    })
    .await;
    assert_eq!(recording.drafts().len(), 1);
}

/// A sandbox failure code becomes a signal by value only (ADR-0058 E3.8,
/// E3.9): memory and time kills are one `sandbox.resource_kill` with their
/// kind, a policy kill one `sandbox.violation` with `reason:policy_kill`, and
/// every other code, an ordinary failed program among them, none.
#[test]
fn sandbox_failure_codes_map_to_kills_and_policy_kills_only() {
    let purpose = SandboxPurpose::CodeNode;
    for (code, kind) in [
        ("sandbox.memory_limit", "kind:memory"),
        ("sandbox.deadline_exceeded", "kind:time"),
        ("sandbox.hydration_deadline_exceeded", "kind:time"),
        ("sandbox.step_limit", "kind:steps"),
    ] {
        let draft = sandbox_failure(code, purpose).expect(code);
        assert_eq!(draft.signal_type(), SignalType::SandboxResourceKill);
        assert_eq!(draft.disposition(), Disposition::Blocked);
        assert_eq!(draft.labels(), [kind, "purpose:code_node"]);
    }
    let violation = sandbox_failure(SANDBOX_POLICY_KILL_CODE, SandboxPurpose::SkillScript)
        .expect("policy kill");
    assert_eq!(violation.signal_type(), SignalType::SandboxViolation);
    assert_eq!(violation.confidence(), Confidence::Low);
    assert_eq!(
        violation.labels(),
        ["reason:policy_kill", "purpose:skill_script"]
    );
    for code in [
        "sandbox.code_failed",
        "sandbox.runtime_lost",
        "sandbox.output_limit",
        "sandbox.cancelled",
        "sandbox.memory_limit; injected",
        "",
    ] {
        assert!(sandbox_failure(code, purpose).is_none(), "{code}");
    }
    let recording = RecordingSink::new();
    scope_sync(recording.sink(), || {
        emit_sandbox_failure("sandbox.code_failed", SandboxPurpose::CodeTool);
        emit_sandbox_failure("sandbox.memory_limit", SandboxPurpose::CodeTool);
    });
    assert_eq!(recording.drafts().len(), 1);
    for label in [
        ResourceKill::Memory.label(),
        ResourceKill::Time.label(),
        ResourceKill::Steps.label(),
        SandboxPurpose::CodeTool.label(),
        SandboxPurpose::CodeNode.label(),
        SandboxPurpose::SkillScript.label(),
    ] {
        assert!(label_grammar(label), "{label}");
    }
}
