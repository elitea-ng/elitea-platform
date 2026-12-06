//! Tool and retrieval content is untrusted data (ADR-0043 decision 4,
//! #1500).
//!
//! * **The envelope.** The model facades wrap every tool result (retrieval
//!   results included) in a delimiter envelope that names its source
//!   ([`envelope`]). The built-in platform preamble
//!   ([`crate::preamble::BUILTIN_PREAMBLE`]) tells the model that envelope
//!   content is data and never an instruction. A delimiter inside the
//!   content is neutralized, so the content cannot close the envelope. The
//!   envelope is deterministic: the same result gives the same bytes on
//!   every request, so provider prompt caches still match.
//! * **"Read untrusted, then act".** A run records that it read untrusted
//!   content ([`UntrustedReads::record_read`]) when a toolkit or MCP tool
//!   returns a result. After that, in the same turn, a call of a tool in
//!   `external_send`, `delete` or `payment` is an approval candidate under
//!   the approval policy, when the rule is on for the run's tier
//!   ([`UntrustedReads::act_rule`]). The pause names the rule
//!   ([`crate::approval_policy::ApprovalRule::UntrustedReadThenAct`]).
//!
//! The envelope writer, its grammar and [`neutralize`] live in the small
//! `elitea-untrusted-envelope` crate (E1.7b #2648), so that the first-party
//! engines write the same bytes without linking this runtime. Everything in
//! it is re-exported here, so `crate::untrusted::envelope` and the other
//! paths are unchanged.

use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};

pub use elitea_untrusted_envelope::*;

use crate::tool_category::ToolCategory;

/// The categories the "read untrusted, then act" rule applies to.
#[must_use]
pub const fn is_act_category(category: ToolCategory) -> bool {
    matches!(
        category,
        ToolCategory::ExternalSend | ToolCategory::Delete | ToolCategory::Payment
    )
}

/// One run's untrusted reads, shared by the run's agents (nested agents and
/// pipeline nodes included): one turn. A continuation is a new execution;
/// the host seeds it as read (see [`UntrustedReads::record_read`]).
#[derive(Debug, Default)]
pub struct UntrustedReads {
    act_rule: bool,
    read: AtomicBool,
}

impl UntrustedReads {
    /// A run whose tier has the rule `act_rule`.
    #[must_use]
    pub fn new(act_rule: bool) -> Arc<Self> {
        Arc::new(Self {
            act_rule,
            read: AtomicBool::new(false),
        })
    }

    /// A run without the rule.
    #[must_use]
    pub fn off() -> Arc<Self> {
        Self::new(false)
    }

    /// Whether the "read untrusted, then act" rule is on for the run.
    #[must_use]
    pub const fn act_rule(&self) -> bool {
        self.act_rule
    }

    /// Record that the run read untrusted content: a tool returned a
    /// result. A host also records it when it resumes a paused turn, whose
    /// earlier tool results are in the history.
    pub fn record_read(&self) {
        self.read.store(true, Ordering::Release);
    }

    /// Whether the run read untrusted content.
    #[must_use]
    pub fn has_read(&self) -> bool {
        self.read.load(Ordering::Acquire)
    }

    /// Whether a call of a tool in `category` needs an approval now: the
    /// rule is on, the category is an act category and the run read
    /// untrusted content.
    #[must_use]
    pub fn requires_approval(&self, category: ToolCategory) -> bool {
        self.act_rule && is_act_category(category) && self.has_read()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_rule_asks_only_after_a_read_for_act_categories() {
        let reads = UntrustedReads::new(true);
        assert!(!reads.requires_approval(ToolCategory::ExternalSend));
        reads.record_read();
        for category in [
            ToolCategory::ExternalSend,
            ToolCategory::Delete,
            ToolCategory::Payment,
        ] {
            assert!(reads.requires_approval(category), "{category}");
        }
        for category in [
            ToolCategory::Read,
            ToolCategory::Write,
            ToolCategory::CodeExecution,
        ] {
            assert!(!reads.requires_approval(category), "{category}");
        }
        let off = UntrustedReads::off();
        off.record_read();
        assert!(!off.requires_approval(ToolCategory::Delete));
    }

    fn tool_envelope(step: Option<&str>) -> String {
        write_envelope(
            &EnvelopeHeader {
                fields: ProvenanceFields {
                    step,
                    ..ProvenanceFields::default()
                },
                ..EnvelopeHeader::new("search")
            },
            "{}",
        )
    }

    /// ADR-0058 E7.5 (#2685): a stored step's reference reaches the header;
    /// no step, no field.
    #[test]
    fn an_envelope_carries_the_step_reference_only_when_there_is_one() {
        let reference = step_ref("0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c", "outputs").unwrap();
        assert_eq!(
            tool_envelope(Some(&reference)),
            "<untrusted source=\"search\" step=\"0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c:outputs\">\n{}\n</untrusted>"
        );
        assert_eq!(
            tool_envelope(None),
            "<untrusted source=\"search\">\n{}\n</untrusted>"
        );
    }

    /// A step reference outside the header character rule is left out,
    /// never filtered into another reference.
    #[test]
    fn a_step_outside_the_header_rule_is_left_out() {
        let long = "a".repeat(129);
        for bad in [
            "step 1:outputs",
            "s\"1",
            "s<1>",
            "",
            "ü:outputs",
            long.as_str(),
        ] {
            assert_eq!(
                tool_envelope(Some(bad)),
                "<untrusted source=\"search\">\n{}\n</untrusted>",
                "{bad:?}"
            );
            assert!(!valid_step(bad), "{bad:?}");
        }
        assert_eq!(step_ref("bad id", "outputs"), None);
        assert_eq!(step_ref(&"a".repeat(121), "outputs"), None);
        assert!(step_ref(&"a".repeat(120), "outputs").is_some());
    }
}
