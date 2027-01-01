//! The answer of the platform for one call of a tool that the model found
//! itself (ADR-0080).
//!
//! Under the discovery floor ([`crate::discovery_floor`]) a call that is not a
//! declared read asks the person. A host can attach a [`CallClearanceCheck`]
//! to the run's tool policy: the platform then answers each call, reads
//! included, from its own records. It knows what the person allowed in this
//! chat, and it knows what changed since: a permission, a pause by an
//! administrator, the settings of the toolkit.
//!
//! The check is a part of the question
//! ([`crate::toolkits::SensitiveToolPolicy::clearance`]), so whoever asks the
//! question has the check that belongs to it. A host that attaches none asks
//! the person for every call that is not a read.

use std::fmt;
use std::sync::Arc;

use async_trait::async_trait;
use elitea_object_ids::ApplicationVersionId;

use crate::toolkits::SensitiveToolPolicy;

/// One call, as the host knows it.
#[derive(Clone, Copy, Debug)]
pub struct ClearanceCall<'a> {
    /// The id that the model gave the call.
    pub call_id: &'a str,
    pub toolkit_name: &'a str,
    pub toolkit_type: &'a str,
    pub tool_name: &'a str,
    /// The name of the tool in the call: the one the card of the call shows.
    /// It differs from `tool_name` when two toolkits have a tool of one name.
    pub call_name: &'a str,
    /// `sha256:` and the hex digest of the arguments: the digest that the
    /// question of the same call carries.
    pub argument_digest: &'a str,
    /// The tool belongs to the platform and not to a toolkit.
    pub platform_tool: bool,
    /// Another rule of the run asks for this tool on every call.
    pub always_ask: bool,
}

impl<'a> ClearanceCall<'a> {
    /// The call of the tool that `question` is about.
    #[must_use]
    pub const fn of(
        question: &'a SensitiveToolPolicy,
        call_id: &'a str,
        call_name: &'a str,
        argument_digest: &'a str,
    ) -> Self {
        Self {
            call_id,
            toolkit_name: question.toolkit_name(),
            toolkit_type: question.toolkit_type(),
            tool_name: question.tool_name(),
            call_name,
            argument_digest,
            platform_tool: question.is_platform_tool(),
            always_ask: question.always_asks(),
        }
    }
}

/// The answer for one call.
#[derive(Clone, Debug, Eq, PartialEq)]
pub enum CallVerdict {
    /// The call needs no question.
    Run,
    /// The person decides on this call.
    Ask,
    /// The call does not run and nobody is asked. The model reads the text.
    Refuse(String),
}

/// Whether the platform lets one call run.
#[async_trait]
pub trait CallClearanceCheck: Send + Sync {
    /// The answer before a question. Every failure is [`CallVerdict::Ask`].
    async fn judge(&self, call: &ClearanceCall<'_>) -> CallVerdict;

    /// Why a call that a person approved must not run now. A check that gets
    /// no answer refuses: the state that the person approved is not known.
    async fn refusal(&self, call: &ClearanceCall<'_>) -> Option<String>;

    /// The check of the calls that a started agent or pipeline makes, by its
    /// version.
    fn for_agent_version(&self, version: ApplicationVersionId) -> Arc<dyn CallClearanceCheck>;
}

/// The check that a question carries. Two questions are the same question
/// whoever answers them, so every value of this type is equal.
#[derive(Clone)]
pub(crate) struct AttachedCheck(pub(crate) Arc<dyn CallClearanceCheck>);

impl PartialEq for AttachedCheck {
    fn eq(&self, _other: &Self) -> bool {
        true
    }
}

impl Eq for AttachedCheck {}

impl fmt::Debug for AttachedCheck {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("AttachedCheck")
    }
}
