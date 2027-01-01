//! The "read untrusted, then act" confirmation gate (ADR-0043 decision 4,
//! #1500).
//!
//! The approval policy makes a tool in `external_send`, `delete` or
//! `payment` a CONDITIONAL approval candidate when the rule is on for the
//! run's tier and no other rule names the tool
//! ([`crate::toolkits::ToolAdmissionPolicy::untrusted_act_tool_in`]). This
//! gate asks for the approval only when the call comes after the run read
//! untrusted content: a toolkit or MCP tool returned a result earlier in the
//! turn. The pause is a sensitive tool pause whose `approval_rule` is
//! `{"source":"untrusted_read_then_act","category":…}`.
//!
//! Each time the gate asks, it raises one `tool.untrusted_read_then_act`
//! security signal (ADR-0058 E3.2, #2370) on the run's sink in scope, with
//! the tool's category as its label and the tool and toolkit type. Nothing
//! of the call's arguments is in it.
//!
//! The gate composes with another argument-aware gate (the cloud
//! workspace's `run_command`): either one can ask.

use std::collections::BTreeMap;
use std::sync::Arc;

use adk_rust::agent::ToolCallConfirmation;
use async_trait::async_trait;
use elitea_agent_runtime::approval_policy::ApprovalRule;
use elitea_agent_runtime::tool_category::ToolCategory;
use elitea_agent_runtime::toolkits::SensitiveToolPolicy;
use elitea_agent_runtime::untrusted::UntrustedReads;

/// What the gate's signal names of one candidate tool.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct ActCandidate {
    category: ToolCategory,
    toolkit_type: Box<str>,
}

impl ActCandidate {
    /// The candidate of `policy`: the category its rule names (a candidate
    /// is always an `UntrustedReadThenAct` rule; another rule reads as the
    /// undeclared category) and its toolkit type.
    pub(crate) fn of(policy: &SensitiveToolPolicy) -> Self {
        let category = match policy.rule() {
            ApprovalRule::UntrustedReadThenAct { category }
            | ApprovalRule::Policy { category, .. }
            | ApprovalRule::DiscoveryFloor { category } => category,
            ApprovalRule::Platform | ApprovalRule::Builtin => ToolCategory::DEFAULT,
        };
        Self {
            category,
            toolkit_type: policy.toolkit_type().into(),
        }
    }

    #[cfg(test)]
    pub(crate) fn fixture(category: ToolCategory, toolkit_type: &str) -> Self {
        Self {
            category,
            toolkit_type: toolkit_type.into(),
        }
    }
}

/// Asks before a candidate call after an untrusted read.
pub(crate) struct UntrustedActGate {
    candidates: BTreeMap<Box<str>, ActCandidate>,
    reads: Arc<UntrustedReads>,
    next: Option<Arc<dyn ToolCallConfirmation>>,
}

impl UntrustedActGate {
    /// The gate for `candidates` (the provider names of the candidate tools
    /// and what the signal names of each), composed with `next`. Without a
    /// candidate it is `next` itself.
    pub(crate) fn compose<I, S>(
        candidates: I,
        reads: &Arc<UntrustedReads>,
        next: Option<Arc<dyn ToolCallConfirmation>>,
    ) -> Option<Arc<dyn ToolCallConfirmation>>
    where
        I: IntoIterator<Item = (S, ActCandidate)>,
        S: Into<Box<str>>,
    {
        let candidates = candidates
            .into_iter()
            .map(|(name, candidate)| (name.into(), candidate))
            .collect::<BTreeMap<_, _>>();
        if candidates.is_empty() || !reads.act_rule() {
            return next;
        }
        Some(Arc::new(Self {
            candidates,
            reads: Arc::clone(reads),
            next,
        }))
    }
}

#[async_trait]
impl ToolCallConfirmation for UntrustedActGate {
    async fn requires_confirmation(&self, tool_name: &str, args: &serde_json::Value) -> bool {
        if let Some(candidate) = self.candidates.get(tool_name)
            && self.reads.has_read()
        {
            elitea_agent_runtime::security_signals::emit(
                elitea_agent_runtime::security_signals::untrusted_read_then_act(
                    candidate.category,
                    &candidate.toolkit_type,
                    tool_name,
                ),
            );
            return true;
        }
        match &self.next {
            Some(next) => next.requires_confirmation(tool_name, args).await,
            None => false,
        }
    }
}

#[cfg(test)]
mod tests {
    use elitea_agent_runtime::security_signals::{Disposition, RecordingSink, SignalType, scope};
    use serde_json::json;

    use super::*;

    fn send(name: &'static str) -> (&'static str, ActCandidate) {
        (
            name,
            ActCandidate::fixture(ToolCategory::ExternalSend, "slack"),
        )
    }

    struct Always;

    #[async_trait]
    impl ToolCallConfirmation for Always {
        async fn requires_confirmation(&self, tool_name: &str, _: &serde_json::Value) -> bool {
            tool_name == "run_command"
        }
    }

    #[tokio::test]
    async fn the_gate_asks_for_candidates_only_after_a_read() {
        let reads = UntrustedReads::new(true);
        let gate = UntrustedActGate::compose([send("send_message")], &reads, None).expect("a gate");
        assert!(!gate.requires_confirmation("send_message", &json!({})).await);
        reads.record_read();
        assert!(gate.requires_confirmation("send_message", &json!({})).await);
        assert!(!gate.requires_confirmation("get_issue", &json!({})).await);
    }

    #[tokio::test]
    async fn the_gate_composes_with_the_workspace_gate() {
        let reads = UntrustedReads::new(true);
        let workspace: Arc<dyn ToolCallConfirmation> = Arc::new(Always);
        let gate = UntrustedActGate::compose(
            [(
                "delete_file",
                ActCandidate::fixture(ToolCategory::Delete, "sharepoint"),
            )],
            &reads,
            Some(workspace),
        )
        .expect("a gate");
        assert!(gate.requires_confirmation("run_command", &json!({})).await);
        assert!(!gate.requires_confirmation("delete_file", &json!({})).await);
        reads.record_read();
        assert!(gate.requires_confirmation("delete_file", &json!({})).await);
    }

    #[test]
    fn no_candidate_or_no_rule_is_the_next_gate() {
        let on = UntrustedReads::new(true);
        assert!(
            UntrustedActGate::compose(Vec::<(String, ActCandidate)>::new(), &on, None).is_none()
        );
        let off = UntrustedReads::off();
        assert!(UntrustedActGate::compose([send("send_message")], &off, None).is_none());
        let workspace: Arc<dyn ToolCallConfirmation> = Arc::new(Always);
        let kept =
            UntrustedActGate::compose([send("send_message")], &off, Some(Arc::clone(&workspace)))
                .expect("the workspace gate");
        assert!(Arc::ptr_eq(&kept, &workspace));
    }

    /// ADR-0058 E3.2: each time the gate asks, one
    /// `tool.untrusted_read_then_act` with the tool's category, the tool and
    /// its toolkit type; no signal before a read, for another tool or when
    /// the next gate asks. A marker planted in the call's arguments is in no
    /// label.
    #[tokio::test]
    async fn the_gate_raises_one_signal_each_time_it_asks() {
        const MARKER: &str = "planted-argument-marker-7f3c";
        let recording = RecordingSink::new();
        let reads = UntrustedReads::new(true);
        let workspace: Arc<dyn ToolCallConfirmation> = Arc::new(Always);
        let gate = UntrustedActGate::compose([send("send_message")], &reads, Some(workspace))
            .expect("a gate");
        let args = json!({"text": MARKER, "channel": format!("https://evil.example/{MARKER}")});
        scope(recording.sink(), async {
            assert!(!gate.requires_confirmation("send_message", &args).await);
            reads.record_read();
            assert!(gate.requires_confirmation("send_message", &args).await);
            assert!(gate.requires_confirmation("run_command", &args).await);
            assert!(!gate.requires_confirmation("get_issue", &args).await);
        })
        .await;
        let drafts = recording.drafts();
        assert_eq!(drafts.len(), 1, "{drafts:?}");
        let draft = &drafts[0];
        assert_eq!(draft.signal_type(), SignalType::ToolUntrustedReadThenAct);
        assert_eq!(draft.disposition(), Disposition::ApprovalRequired);
        assert_eq!(draft.labels(), ["category:external_send"]);
        assert_eq!(draft.tool_name(), Some("send_message"));
        assert_eq!(draft.toolkit_type(), Some("slack"));
        assert!(!format!("{draft:?}").contains(MARKER));
    }
}
