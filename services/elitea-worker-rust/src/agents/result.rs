use super::request::AgentExecutionRequest;
#[cfg(test)]
use super::request::AgentInputBinding;
use crate::protocol::{
    ProtocolError as AgentProtocolError,
    elitea::runtime::v1::{
        AgentExecutionArtifactReferenceV1, AgentExecutionAttachmentContentV1,
        AgentExecutionOutputAttachmentV1, AgentExecutionResultV1, AgentExecutionTerminalStateV1,
        DigestAlgorithmV1, DigestV1,
    },
};

pub const AGENT_RESULT_MEDIA_TYPE: &str = "application/vnd.elitea.agent-execution-result.v1+json";
pub const AGENT_RESULT_CLASSIFICATION: &str = "tenant-confidential";

const MAX_RESULT_METADATA_BYTES: usize = 256;
const MAX_RESULT_ARTIFACT_BYTES: u64 = 64 * 1024;
pub(crate) const MAX_OUTPUT_ATTACHMENTS: usize = 32;
pub(crate) const MAX_OUTPUT_ATTACHMENT_CONTENT_TOTAL_BYTES: usize = 48 * 1024;
/// The most attachment text one terminal frame writes back (#607, #3933):
/// elitea-main's `MaxAgentExecutionAttachmentContentBytes`, for one entry and
/// for the whole list. Main drops the WHOLE list when the sum is over it, so
/// this side keeps under it by leaving whole entries out.
pub(crate) const MAX_ATTACHMENT_CONTENT_WRITEBACK_BYTES: usize = 32 * 1024;

/// Terminal states currently accepted end to end by Main.
///
/// `PARKED_CHILDREN` is deliberately absent until the declared proto state is
/// accepted by Main and proven by durable parent/child component tests.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AgentTerminalState {
    Completed,
    PausedHitl,
    PausedMcpAuth,
    /// The run reached its step limit under an unattended grant (ADR-0045):
    /// it completed with its text so far, and Main may continue it.
    StepLimitReached,
}

#[derive(Clone, Debug, Eq, PartialEq)]
pub struct AgentResultArtifact {
    pub artifact_id: String,
    pub immutable_version: String,
    pub byte_length: u64,
    pub digest: [u8; 32],
}

pub struct BoundAgentExecutionResult(AgentExecutionResultV1);

impl BoundAgentExecutionResult {
    pub(crate) fn into_message(self) -> AgentExecutionResultV1 {
        self.0
    }

    #[must_use]
    pub const fn message(&self) -> &AgentExecutionResultV1 {
        &self.0
    }
}

/// Thread-safe bounded collector of validated assistant output attachments
/// uploaded during one admitted execution, carried out on `AgentExecutionResultV1`.
#[derive(Clone, Default)]
pub(crate) struct OutputAttachmentCollector {
    entries: std::sync::Arc<std::sync::Mutex<Vec<AgentExecutionOutputAttachmentV1>>>,
}

impl OutputAttachmentCollector {
    #[must_use]
    pub(crate) fn new() -> Self {
        Self::default()
    }

    pub(crate) fn push(&self, item: AgentExecutionOutputAttachmentV1) -> Result<(), &'static str> {
        if !valid_output_attachment(&item) {
            return Err("invalid output attachment metadata");
        }
        let mut guard = self
            .entries
            .lock()
            .map_err(|_| "output attachment lock poisoned")?;
        if guard.iter().any(|existing| {
            existing.item_id == item.item_id
                || (existing.bucket == item.bucket && existing.name == item.name)
        }) {
            return Ok(());
        }
        if guard.len() >= MAX_OUTPUT_ATTACHMENTS {
            return Err("output attachment count exceeds limit");
        }
        let current_total: usize = guard.iter().map(|entry| entry.content.len()).sum();
        if current_total.saturating_add(item.content.len())
            > MAX_OUTPUT_ATTACHMENT_CONTENT_TOTAL_BYTES
        {
            return Err("output attachment metadata exceeds frame budget");
        }
        guard.push(item);
        Ok(())
    }

    #[must_use]
    pub(crate) fn snapshot(&self) -> Vec<AgentExecutionOutputAttachmentV1> {
        self.entries
            .lock()
            .map(|guard| guard.clone())
            .unwrap_or_default()
    }
}

/// The text this turn extracted from its attached documents, for elitea-main
/// to store on each attachment row (#607, #3933), so a LATER turn's history
/// carries the document and not only its name.
///
/// Set once, by the attachment read before admission; read when the terminal
/// frame is bound. Shared through the claim-bound runtime context like
/// [`OutputAttachmentCollector`], because the read and the binding happen in
/// different owners of the same run.
#[derive(Clone, Default)]
pub(crate) struct AttachmentContentCollector {
    entries: std::sync::Arc<std::sync::Mutex<Vec<AgentExecutionAttachmentContentV1>>>,
}

impl AttachmentContentCollector {
    #[must_use]
    pub(crate) fn new() -> Self {
        Self::default()
    }

    /// Replace the turn's write-backs. A later read of the same turn (an
    /// assembly retried after a failure) states the whole list again.
    pub(crate) fn set(&self, entries: Vec<AgentExecutionAttachmentContentV1>) {
        if let Ok(mut guard) = self.entries.lock() {
            *guard = entries;
        }
    }

    /// The entries that fit in `budget` bytes of content, in order. An entry
    /// that does not fit is left out WHOLE, never cut: a partial chunk that
    /// still claims to be the file is worse than none (agent.proto).
    #[must_use]
    pub(crate) fn snapshot_within(&self, budget: usize) -> Vec<AgentExecutionAttachmentContentV1> {
        let Ok(guard) = self.entries.lock() else {
            return Vec::new();
        };
        let mut used = 0_usize;
        let mut kept = Vec::new();
        for entry in guard.iter() {
            if entry.content.len() > MAX_ATTACHMENT_CONTENT_WRITEBACK_BYTES {
                continue;
            }
            let Some(total) = used.checked_add(entry.content.len()) else {
                continue;
            };
            if total > budget {
                continue;
            }
            used = total;
            kept.push(entry.clone());
        }
        kept
    }
}

fn valid_output_attachment(item: &AgentExecutionOutputAttachmentV1) -> bool {
    uuid::Uuid::try_parse(&item.item_id).is_ok()
        && !item.name.is_empty()
        && item.name.len() <= MAX_RESULT_METADATA_BYTES
        && !item.name.contains("..")
        && !item
            .name
            .bytes()
            .any(|b| matches!(b, b'\0' | b'\r' | b'\n'))
        && !item.bucket.is_empty()
        && item.bucket.len() <= MAX_RESULT_METADATA_BYTES
        && !item
            .bucket
            .bytes()
            .any(|b| matches!(b, b'\0' | b'\r' | b'\n'))
        && matches!(item.attachment_type.as_str(), "file" | "image")
        && !item.content.is_empty()
        && item.content.len() <= MAX_OUTPUT_ATTACHMENT_CONTENT_TOTAL_BYTES
        && serde_json::from_slice::<serde_json::Value>(&item.content).is_ok_and(|v| v.is_array())
}

/// Exact admitted-input binding retained without the request payload.
///
/// This value lets the durable output owner build the terminal result without
/// accepting a second caller-selected request after native execution. It is
/// neither cloneable nor formattable because it is a provenance boundary, even
/// though it contains no invocation or output authority.
pub(crate) struct AgentResultBinding {
    input_bundle_id: String,
    input_bundle_digest: [u8; 32],
    request_entry_id: String,
    request_immutable_version: String,
    request_content_digest: [u8; 32],
    output_attachments: Option<OutputAttachmentCollector>,
    attachment_contents: Option<AttachmentContentCollector>,
}

impl AgentResultBinding {
    #[must_use]
    pub(crate) fn from_request(request: &AgentExecutionRequest) -> Self {
        let binding = &request.binding;
        Self {
            input_bundle_id: binding.input_bundle_id.clone(),
            input_bundle_digest: binding.input_bundle_digest,
            request_entry_id: binding.request_entry_id.clone(),
            request_immutable_version: binding.request_immutable_version.clone(),
            request_content_digest: binding.request_content_digest,
            output_attachments: None,
            attachment_contents: None,
        }
    }

    #[must_use]
    pub(crate) fn with_output_attachments(mut self, collector: OutputAttachmentCollector) -> Self {
        self.output_attachments = Some(collector);
        self
    }

    #[must_use]
    pub(crate) fn with_attachment_contents(
        mut self,
        collector: AttachmentContentCollector,
    ) -> Self {
        self.attachment_contents = Some(collector);
        self
    }

    #[cfg(test)]
    #[must_use]
    pub(crate) fn from_input_binding(binding: &AgentInputBinding) -> Self {
        Self {
            input_bundle_id: binding.input_bundle_id.clone(),
            input_bundle_digest: binding.input_bundle_digest,
            request_entry_id: binding.request_entry_id.clone(),
            request_immutable_version: binding.request_immutable_version.clone(),
            request_content_digest: binding.request_content_digest,
            output_attachments: None,
            attachment_contents: None,
        }
    }

    pub(crate) fn bind_artifact(
        &self,
        terminal_state: AgentTerminalState,
        artifact: AgentResultArtifact,
    ) -> Result<BoundAgentExecutionResult, AgentProtocolError> {
        validate_artifact(&artifact)?;
        let output_attachments = self
            .output_attachments
            .as_ref()
            .map_or_else(Vec::new, OutputAttachmentCollector::snapshot);
        // The write-backs share ONE frame with the output attachments, and
        // Main refuses a whole terminal frame over 64 KiB encoded
        // (`MaxAgentExecutionResultBytes`; the worker's own
        // RUNTIME_OUTPUT_FRAME_BYTES). Together they stay within the 48 KiB
        // of it the output attachments may use, which leaves the identity,
        // digest and settlement fields their room; and the list never takes
        // more than Main accepts for it (32 KiB).
        let output_bytes = output_attachments
            .iter()
            .map(|item| item.content.len())
            .sum::<usize>();
        let writeback_budget = MAX_OUTPUT_ATTACHMENT_CONTENT_TOTAL_BYTES
            .saturating_sub(output_bytes)
            .min(MAX_ATTACHMENT_CONTENT_WRITEBACK_BYTES);
        let attachment_contents = self
            .attachment_contents
            .as_ref()
            .map_or_else(Vec::new, |collector| {
                collector.snapshot_within(writeback_budget)
            });
        Ok(BoundAgentExecutionResult(AgentExecutionResultV1 {
            input_bundle_id: self.input_bundle_id.clone(),
            input_bundle_digest: Some(digest(self.input_bundle_digest)),
            request_entry_id: self.request_entry_id.clone(),
            request_immutable_version: self.request_immutable_version.clone(),
            request_content_digest: Some(digest(self.request_content_digest)),
            terminal_state: terminal_state_value(terminal_state),
            result_artifact: Some(artifact_reference(artifact)),
            attachment_contents,
            output_attachments,
        }))
    }
}

/// Bind one admitted terminal outcome to an immutable artifact reference.
///
/// # Errors
///
/// Returns [`AgentProtocolError::InvalidInput`] when the artifact identity,
/// version, or length is empty.
pub fn bind_result_artifact(
    request: &AgentExecutionRequest,
    terminal_state: AgentTerminalState,
    artifact: AgentResultArtifact,
) -> Result<BoundAgentExecutionResult, AgentProtocolError> {
    AgentResultBinding::from_request(request).bind_artifact(terminal_state, artifact)
}

fn validate_artifact(artifact: &AgentResultArtifact) -> Result<(), AgentProtocolError> {
    if !valid_metadata(&artifact.artifact_id)
        || !valid_metadata(&artifact.immutable_version)
        || artifact.byte_length == 0
        || artifact.byte_length > MAX_RESULT_ARTIFACT_BYTES
        || artifact.digest.iter().all(|byte| *byte == 0)
    {
        return Err(AgentProtocolError::InvalidInput(
            "the agent result artifact binding is malformed",
        ));
    }
    Ok(())
}

fn terminal_state_value(terminal_state: AgentTerminalState) -> i32 {
    match terminal_state {
        AgentTerminalState::Completed => AgentExecutionTerminalStateV1::Completed.into(),
        AgentTerminalState::PausedHitl => AgentExecutionTerminalStateV1::PausedHitl.into(),
        AgentTerminalState::PausedMcpAuth => AgentExecutionTerminalStateV1::PausedMcpAuth.into(),
        AgentTerminalState::StepLimitReached => {
            AgentExecutionTerminalStateV1::StepLimitReached.into()
        }
    }
}

fn artifact_reference(artifact: AgentResultArtifact) -> AgentExecutionArtifactReferenceV1 {
    AgentExecutionArtifactReferenceV1 {
        artifact_id: artifact.artifact_id,
        immutable_version: artifact.immutable_version,
        media_type: AGENT_RESULT_MEDIA_TYPE.to_owned(),
        byte_length: artifact.byte_length,
        digest: Some(digest(artifact.digest)),
        classification: AGENT_RESULT_CLASSIFICATION.to_owned(),
    }
}

pub(crate) fn validate_agent_execution_result(
    result: &AgentExecutionResultV1,
) -> Result<(), AgentProtocolError> {
    if !valid_metadata(&result.input_bundle_id)
        || !valid_metadata(&result.request_entry_id)
        || !valid_metadata(&result.request_immutable_version)
        || !valid_sha256(result.input_bundle_digest.as_ref())
        || !valid_sha256(result.request_content_digest.as_ref())
        || !matches!(
            AgentExecutionTerminalStateV1::try_from(result.terminal_state),
            Ok(AgentExecutionTerminalStateV1::Completed
                | AgentExecutionTerminalStateV1::PausedHitl
                | AgentExecutionTerminalStateV1::PausedMcpAuth
                | AgentExecutionTerminalStateV1::StepLimitReached)
        )
    {
        return Err(AgentProtocolError::InvalidInput(
            "the agent result binding is malformed",
        ));
    }
    let Some(artifact) = result.result_artifact.as_ref() else {
        return Err(AgentProtocolError::InvalidInput(
            "the agent result artifact binding is malformed",
        ));
    };
    if !valid_metadata(&artifact.artifact_id)
        || !valid_metadata(&artifact.immutable_version)
        || artifact.media_type != AGENT_RESULT_MEDIA_TYPE
        || artifact.classification != AGENT_RESULT_CLASSIFICATION
        || artifact.byte_length == 0
        || artifact.byte_length > MAX_RESULT_ARTIFACT_BYTES
        || !valid_sha256(artifact.digest.as_ref())
    {
        return Err(AgentProtocolError::InvalidInput(
            "the agent result artifact binding is malformed",
        ));
    }
    if result.output_attachments.len() > MAX_OUTPUT_ATTACHMENTS
        || result
            .output_attachments
            .iter()
            .any(|item| !valid_output_attachment(item))
        || result
            .output_attachments
            .iter()
            .map(|item| item.content.len())
            .sum::<usize>()
            > MAX_OUTPUT_ATTACHMENT_CONTENT_TOTAL_BYTES
    {
        return Err(AgentProtocolError::InvalidInput(
            "the agent output attachments exceed bounds or are malformed",
        ));
    }
    if result
        .attachment_contents
        .iter()
        .any(|entry| uuid::Uuid::try_parse(&entry.item_id).is_err() || entry.content.is_empty())
        || result
            .attachment_contents
            .iter()
            .map(|entry| entry.content.len())
            .sum::<usize>()
            > MAX_ATTACHMENT_CONTENT_WRITEBACK_BYTES
    {
        return Err(AgentProtocolError::InvalidInput(
            "the agent attachment write-backs exceed bounds or are malformed",
        ));
    }
    Ok(())
}

fn valid_metadata(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_RESULT_METADATA_BYTES
        && !value
            .bytes()
            .any(|byte| byte.is_ascii_control() || byte == 0x7f)
}

fn valid_sha256(value: Option<&DigestV1>) -> bool {
    value.is_some_and(|value| {
        value.algorithm == DigestAlgorithmV1::Sha256 as i32
            && value.value.len() == 32
            && value.value.iter().any(|byte| *byte != 0)
    })
}

fn digest(value: [u8; 32]) -> DigestV1 {
    DigestV1 {
        algorithm: DigestAlgorithmV1::Sha256.into(),
        value: value.into(),
    }
}
