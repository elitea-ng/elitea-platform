#[path = "model_checkpoint_inspection.rs"]
mod model_checkpoint_inspection;
#[path = "node_recovery_inspection.rs"]
mod node_recovery_inspection;
#[cfg(test)]
pub(crate) use model_checkpoint_inspection::test_checkpoint_authorizer;
#[allow(unused_imports)] // The recovery coordinator consumes these sealed values.
pub(crate) use model_checkpoint_inspection::{
    AuthorizedModelCheckpoint, CheckpointAssemblyAuthorization, CheckpointClaimDecision,
    InspectedModelCheckpointClaim, LiveModelCheckpointInspection,
    ModelCheckpointAuthorizationFailure, ModelCheckpointInspection,
    PendingModelCheckpointInspection,
};
#[cfg(test)]
pub(crate) use node_recovery_inspection::test_node_recovery_control_authority;
pub(crate) use node_recovery_inspection::{
    NodeRecoveryAckAuthorization, NodeRecoveryAssemblyAuthorization, NodeRecoveryClaimDecision,
    NodeRecoveryControlAuthority, NodeRecoveryInspection, NodeRecoveryJournalLease,
    NodeRecoveryLeaseError, NodeRecoveryResumption, NodeRecoverySubmissionPermit,
};

#[path = "toolkit_invocation.rs"]
mod toolkit_invocation;
pub(crate) use toolkit_invocation::{AuthorizedToolkitExecution, ToolkitInvocationPayload};

#[path = "sandbox_authority.rs"]
mod sandbox_authority;
pub(crate) use sandbox_authority::{
    BrowserSessionReportOutcome, ClaimBoundSandboxAuthority, SandboxStopAuthority,
};

use std::fmt;
use std::sync::Arc;

use async_trait::async_trait;
use elitea_object_ids::ToolkitId;
use prost::Message;
use ring::digest;
use subtle::ConstantTimeEq;
use tonic::transport::Channel;
use zeroize::Zeroizing;

use super::ProtocolError;
use super::command::{
    VerifiedAgentCommand, VerifiedExecutionCommand, VerifiedToolkitExecuteReadCommand,
    terminal_logical_output_id,
};
use super::elitea::runtime::v1::{
    AgentExecutionResultV1, AuthorizeInvocationDispositionV1, AuthorizeInvocationRequestV1,
    AuthorizeInvocationResponseV1, BeginExecutionDispositionV1, BeginExecutionRequestV1,
    BeginExecutionResponseV1, ClaimCommandRequestV1, ClaimCommandResponseV1, ClaimDispositionV1,
    ClaimReceiptV1, ClaimSteeringMessagesRequestV1, ClaimSteeringMessagesResponseV1,
    DelegationAssertionDispositionV1, DesiredExecutionStateV1, DigestAlgorithmV1, DigestV1,
    EgressHostReachedV1, EgressHostRefusedV1, ExecutionFenceV1, ExecutionIdentityV1,
    ExecutionInputBundleReferenceV1, ExecutionInputBundleV1, ExecutionInputEntryV1,
    ExecutionOutcomeV1, ExecutionOutputFrameV1, MintDelegationAssertionRequestV1,
    MintDelegationAssertionResponseV1, NodeEventV1, ObserveDesiredStateRequestV1,
    ObserveDesiredStateResponseV1, PausedWriterV1, PrepareSettlementRequestV1,
    PrepareSettlementResponseV1, RemoveIndexDispositionV1, RemoveIndexRequestV1,
    RemoveIndexResponseV1, RenewLeaseRequestV1, RenewLeaseResponseV1, ReportEgressSummaryRequestV1,
    ReportEphemeralAgentsRequestV1, ReportRunStepsRequestV1, RuntimeErrorCodeV1, RuntimeErrorV1,
    ScopedContentReferenceV1, SettlementProposalV1, SettlementRecoveryV1, worker_command_v1,
};
use super::output::{
    AgentTerminalOutput, RuntimeFailureKind, ToolkitExecuteReadTerminalOutput,
    build_agent_terminal_output_frame, build_execution_node_event_output_frame,
    build_node_event_output_frame, build_toolkit_execute_read_terminal_output_frame,
};
use super::security_context::{
    ExecutionSecurityContext, GovernedContext, SecurityContextReference,
};
use super::vector_token::VectorClaimToken;
use crate::agents::result::BoundAgentExecutionResult;
use crate::transport::output_grpc::{
    FrameBoundProgressRejection, ProgressRejectionWinner, progress_frame_sha256,
};
use crate::transport::{
    ControlGrpcClient, ControlGrpcConfig, ControlGrpcError, ControlRpc, DurablyAckedProgress,
    DurablyAckedTerminal, TonicControlRpc,
};

const MAX_CONTROL_IDENTITY_BYTES: usize = 256;
const MAX_MANIFEST_TEXT_BYTES: usize = 128;
const MAX_AGENT_INPUT_BYTES: u64 = 8 * 1024 * 1024;
const MAX_TOOLKIT_EXECUTE_READ_INPUT_BYTES: u64 = 1024 * 1024;
const MAX_TOOLKIT_JSON_INPUT_BYTES: u64 = 256 * 1024;
const AGENT_EXECUTION_REQUEST_ROLE: &str = "agent.execution_request";
const AGENT_INPUT_MEDIA_TYPE: &str = "application/vnd.elitea.agent-execution-input.v1+protobuf";
const TOOLKIT_EXECUTE_READ_REQUEST_ROLE: &str = "toolkit.execute_read_request";
const TOOLKIT_EXECUTE_READ_INPUT_MEDIA_TYPE: &str =
    "application/vnd.elitea.toolkit-execute-read-input.v1+protobuf";
const INPUT_GRANT_AUDIENCE: &str = "elitea.runtime.input.read.v1";
/// The index bundle's entry roles (Main's `executiondomain.Index*Role`, the
/// Python worker's `_INDEX_*_ROLE`).
const INDEX_TOOLKIT_CONFIGURATION_ROLE: &str = "index.toolkit_configuration";
const INDEX_TOOL_PARAMETERS_ROLE: &str = "index.tool_parameters";
const INDEX_LLM_MODEL_ROLE: &str = "index.llm_model";
const INDEX_LLM_CONFIGURATION_ROLE: &str = "index.llm_configuration";
const INDEX_MCP_TOKENS_ROLE: &str = "index.mcp_tokens";
const INDEX_EMBEDDING_BINDING_ROLE: &str = "index.embedding_binding";
const DEADLINE_RETIREMENT_SAFE_MESSAGE: &str =
    "The execution deadline was exceeded before worker authority was granted.";

/// Stable semantic failures returned by the runtime control boundary.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ControlSemanticError {
    InvalidInput(&'static str),
    ResourceExhausted(&'static str),
    IncompatibleVersion(&'static str),
    AuthorizationFailed(&'static str),
    UnsupportedCapability(&'static str),
    DependencyUnavailable(&'static str),
    Cancelled(&'static str),
    DeadlineExceeded(&'static str),
    Rejected(RuntimeControlRejection),
}

impl fmt::Display for ControlSemanticError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidInput(message)
            | Self::ResourceExhausted(message)
            | Self::IncompatibleVersion(message)
            | Self::AuthorizationFailed(message)
            | Self::UnsupportedCapability(message)
            | Self::DependencyUnavailable(message)
            | Self::Cancelled(message)
            | Self::DeadlineExceeded(message) => formatter.write_str(message),
            Self::Rejected(rejection) => rejection.fmt(formatter),
        }
    }
}

impl std::error::Error for ControlSemanticError {}

/// Stable semantic-or-transport failure for authenticated agent control.
#[derive(Clone, Debug)]
pub enum AgentControlError {
    Semantic(ControlSemanticError),
    Transport(ControlGrpcError),
}

impl AgentControlError {
    /// Whether another delivery attempt can succeed without changing the
    /// immutable command. Authenticated Main rejections retain Main's explicit
    /// decision; only transport unavailability is intrinsically retryable.
    #[must_use]
    pub const fn retryable(&self) -> bool {
        match self {
            Self::Transport(ControlGrpcError::Unavailable(_))
            | Self::Semantic(ControlSemanticError::DependencyUnavailable(_)) => true,
            Self::Semantic(ControlSemanticError::Rejected(rejection)) => rejection.retryable(),
            Self::Transport(
                ControlGrpcError::InvalidConfiguration(_)
                | ControlGrpcError::ResourceExhausted(_)
                | ControlGrpcError::UnknownFieldRejected(_),
            )
            | Self::Semantic(
                ControlSemanticError::InvalidInput(_)
                | ControlSemanticError::ResourceExhausted(_)
                | ControlSemanticError::IncompatibleVersion(_)
                | ControlSemanticError::AuthorizationFailed(_)
                | ControlSemanticError::UnsupportedCapability(_)
                | ControlSemanticError::Cancelled(_)
                | ControlSemanticError::DeadlineExceeded(_),
            ) => false,
        }
    }
}

impl fmt::Display for AgentControlError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Semantic(error) => error.fmt(formatter),
            Self::Transport(error) => error.fmt(formatter),
        }
    }
}

impl std::error::Error for AgentControlError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Semantic(error) => Some(error),
            Self::Transport(error) => Some(error),
        }
    }
}

impl From<ControlSemanticError> for AgentControlError {
    fn from(value: ControlSemanticError) -> Self {
        Self::Semantic(value)
    }
}

impl From<ControlGrpcError> for AgentControlError {
    fn from(value: ControlGrpcError) -> Self {
        Self::Transport(value)
    }
}

/// Closed runtime rejection categories without server-supplied text.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum RuntimeControlRejectionKind {
    UnsupportedCapability,
    IncompatibleVersion,
    InvalidInput,
    ResourceExhausted,
    DependencyUnavailable,
    AuthorizationFailed,
    Cancelled,
    DeadlineExceeded,
}

/// One authenticated control rejection, retaining Main's retry decision.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct RuntimeControlRejection {
    kind: RuntimeControlRejectionKind,
    retryable: bool,
}

impl RuntimeControlRejection {
    #[must_use]
    pub const fn kind(self) -> RuntimeControlRejectionKind {
        self.kind
    }

    #[must_use]
    pub const fn retryable(self) -> bool {
        self.retryable
    }
}

impl fmt::Display for RuntimeControlRejection {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        let message = match self.kind {
            RuntimeControlRejectionKind::UnsupportedCapability => {
                "the runtime capability is unsupported"
            }
            RuntimeControlRejectionKind::IncompatibleVersion => {
                "the runtime contract is incompatible"
            }
            RuntimeControlRejectionKind::InvalidInput => {
                "the runtime control response rejected its input"
            }
            RuntimeControlRejectionKind::ResourceExhausted => {
                "the runtime control operation exceeded an approved limit"
            }
            RuntimeControlRejectionKind::DependencyUnavailable => {
                "a required runtime control dependency is unavailable"
            }
            RuntimeControlRejectionKind::AuthorizationFailed => {
                "runtime control authorization failed"
            }
            RuntimeControlRejectionKind::Cancelled => "execution cancellation was observed",
            RuntimeControlRejectionKind::DeadlineExceeded => "the execution deadline was exceeded",
        };
        formatter.write_str(message)
    }
}

/// One fresh, active, command-bound agent claim.
///
/// Its fields are private so a decoded protobuf cannot be mistaken for worker
/// authority. The type is intentionally not `Clone`.
pub struct AcceptedAgentClaim {
    identity: ExecutionIdentityV1,
    command_binding: [u8; 32],
    fence: ExecutionFenceV1,
    lease_expires_at_unix_millis: i64,
    claim_started_at_unix_micros: i64,
    claim_id: String,
    claim_handoff_watermark: u64,
    input_bundle_ref: ExecutionInputBundleReferenceV1,
    input_bundle: ExecutionInputBundleV1,
    request_entry: ExecutionInputEntryV1,
    arguments_entry: Option<ExecutionInputEntryV1>,
    /// The elitea-vector bearer Main minted for this claim, if any.
    vector_token: Option<VectorClaimToken>,
    /// Main reads the typed tool-run refusals (`ClaimReceiptV1`
    /// `toolkit_typed_refusals` or `server_capabilities`); without it the
    /// terminal is downgraded to the shapes an older Main accepts.
    toolkit_typed_refusals: bool,
    /// Validated server capabilities negotiated on `ClaimReceiptV1` (merged
    /// with legacy receipt fields for mixed-version compatibility).
    server_capabilities: super::capabilities::NegotiatedCapabilities,
    /// The paused execution this continuation re-enters (`ClaimReceiptV1`
    /// `paused_writer`, FU-269), as Main served it; the pipeline validates it
    /// at assembly. `None` from an older Main.
    paused_writer: Option<PausedWriterV1>,
    /// The command's field 65 (ADR-0039, #1115) and, once preparation
    /// attached it, the verified context. Empty for a legacy command.
    governed: GovernedContext,
    /// The command's field 67 (ADR-0044 decision 3, #1501): the run's
    /// maximum delegation depth, narrowing mode and root data classes.
    delegation: elitea_agent_runtime::delegation::DelegationPolicy,
}

impl AcceptedAgentClaim {
    /// The elitea-vector token of this claim, for toolkit and agent code
    /// running under it. `None` when Main minted none (a capability that
    /// does not use vectors, or no vector deployment).
    #[must_use]
    pub(crate) const fn vector_token(&self) -> Option<&VectorClaimToken> {
        self.vector_token.as_ref()
    }

    /// Validated capabilities Main advertised for this claim.
    #[must_use]
    pub(crate) const fn server_capabilities(&self) -> &super::capabilities::NegotiatedCapabilities {
        &self.server_capabilities
    }

    /// Fail closed if Main did not advertise `capability` on this claim.
    ///
    /// # Errors
    ///
    /// Returns [`ControlSemanticError::UnsupportedCapability`] when absent.
    #[allow(dead_code)]
    pub(crate) fn require_server_capability(
        &self,
        capability: &str,
    ) -> Result<(), ControlSemanticError> {
        if self.server_capabilities.has(capability) {
            Ok(())
        } else {
            Err(ControlSemanticError::UnsupportedCapability(
                "the runtime control server lacks a required capability",
            ))
        }
    }

    #[must_use]
    fn input_entry(&self, entry_id: &str) -> Option<&ExecutionInputEntryV1> {
        if self.request_entry.entry_id == entry_id {
            Some(&self.request_entry)
        } else {
            self.input_bundle
                .entries
                .iter()
                .find(|entry| entry.entry_id == entry_id)
        }
    }

    #[must_use]
    fn input_content_authority_for_entry(
        &self,
        entry_id: &str,
    ) -> Option<ClaimBoundInputAuthority<'_>> {
        let content = self.input_entry(entry_id)?.content.as_ref()?;
        let source_digest = content.digest.as_ref()?;
        Some(ClaimBoundInputAuthority {
            execution_id: &self.identity.execution_id,
            generation: self.identity.generation,
            content_id: &content.content_id,
            immutable_version: &content.immutable_version,
            claim_id: &self.claim_id,
            fence_token: &self.fence.fence_token,
            expected_source_length: content.byte_length,
            expected_source_sha256: &source_digest.value,
            media_type: &content.media_type,
        })
    }

    #[must_use]
    pub const fn lease_expires_at_unix_millis(&self) -> i64 {
        self.lease_expires_at_unix_millis
    }

    #[must_use]
    pub const fn claim_handoff_watermark(&self) -> u64 {
        self.claim_handoff_watermark
    }

    /// Return the non-secret producer identity needed for execution-spool key
    /// separation. The fence token and remaining bearer authority stay sealed.
    #[must_use]
    pub(crate) fn producer_id(&self) -> &str {
        &self.fence.producer_id
    }

    /// Compare non-secret output transport metadata without exposing the raw
    /// fence or allowing callers to reconstruct claim authority.
    #[must_use]
    pub(crate) fn matches_output_transport(
        &self,
        workload_session_id: &str,
        producer_id: &str,
    ) -> bool {
        self.fence.workload_session_id == workload_session_id
            && self.fence.producer_id == producer_id
    }

    /// Compare restored output binding without exposing the raw fence token.
    #[must_use]
    pub(crate) fn matches_output_binding(
        &self,
        identity: Option<&ExecutionIdentityV1>,
        fence: Option<&ExecutionFenceV1>,
        handoff_watermark: u64,
    ) -> bool {
        identity == Some(&self.identity)
            && fence == Some(&self.fence)
            && handoff_watermark == self.claim_handoff_watermark
    }

    /// Whether a spooled frame was bound by an earlier claim that this claim
    /// replaced: strictly older attempt and lease epoch. Main refuses such a
    /// frame under the old fence, so it can never be replayed.
    #[must_use]
    pub(crate) fn supersedes_output_fence(&self, frame: &ExecutionOutputFrameV1) -> bool {
        frame.fence.as_ref().is_some_and(|fence| {
            fence.claim_attempt < self.fence.claim_attempt
                && fence.lease_epoch < self.fence.lease_epoch
        })
    }

    /// How this claim treats a restored nonterminal frame (see
    /// [`RecoveredProgress`]); `None` for a frame it cannot dispose of.
    #[must_use]
    pub(crate) fn recovered_progress(
        &self,
        frame: &ExecutionOutputFrameV1,
    ) -> Option<RecoveredProgress> {
        recovered_progress_of(&self.identity, self.claim_handoff_watermark, frame)
    }

    /// The canonical failure terminal for `sequence` under this claim's fence.
    ///
    /// # Errors
    ///
    /// Returns a bounded [`ProtocolError`] unless the sequence is the one Main's
    /// handoff watermark makes next, or the frame cannot be built.
    pub(crate) fn failure_terminal_at(
        &self,
        verified: &VerifiedAgentCommand,
        failure: RuntimeFailureKind,
        sequence: u64,
        occurred_at_unix_millis: i64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        if !self.matches_verified_command(verified)
            || self.claim_handoff_watermark.checked_add(1) != Some(sequence)
        {
            return Err(ProtocolError::AuthorizationFailed(
                "the recovery failure terminal does not match its claim",
            ));
        }
        build_agent_terminal_output_frame(
            verified,
            &self.fence,
            AgentTerminalOutput::Failure(failure),
            sequence,
            occurred_at_unix_millis,
            self.claim_handoff_watermark,
        )
    }

    /// Compare the non-secret structural command identity independently from
    /// a possibly stale output fence and handoff watermark.
    #[must_use]
    pub(crate) fn matches_output_identity(&self, identity: Option<&ExecutionIdentityV1>) -> bool {
        identity == Some(&self.identity)
    }

    #[must_use]
    fn matches_verified_command(&self, verified: &impl VerifiedExecutionCommand) -> bool {
        let binding = verified_command_binding(verified);
        self.identity == identity_from_command(verified)
            && bool::from(self.command_binding.ct_eq(&binding))
    }

    #[must_use]
    pub(crate) const fn input_bundle_ref(&self) -> &ExecutionInputBundleReferenceV1 {
        &self.input_bundle_ref
    }

    #[must_use]
    pub(crate) const fn input_bundle(&self) -> &ExecutionInputBundleV1 {
        &self.input_bundle
    }

    #[must_use]
    pub(crate) const fn request_entry(&self) -> &ExecutionInputEntryV1 {
        &self.request_entry
    }

    #[must_use]
    pub(crate) fn matches_agent_result_binding(&self, result: &AgentExecutionResultV1) -> bool {
        let Some(content) = self.request_entry.content.as_ref() else {
            return false;
        };
        result.request_immutable_version == self.request_entry.immutable_version
            && result.request_content_digest.as_ref() == content.digest.as_ref()
    }

    #[must_use]
    pub(crate) fn matches_toolkit_execute_read_result_binding(
        &self,
        result: &super::elitea::runtime::v1::ToolkitExecuteReadResultV1,
    ) -> bool {
        let Some(content) = self.request_entry.content.as_ref() else {
            return false;
        };
        result.request_entry_version == self.request_entry.immutable_version
            && result.request_content_digest.as_ref() == content.digest.as_ref()
    }

    /// The settings entry a result names must be the one the claim admitted:
    /// same entry id, immutable version and content digest. Shared by every
    /// capability whose request entry is a settings document.
    #[must_use]
    fn matches_settings_entry_binding(
        &self,
        entry_id: &str,
        entry_version: &str,
        content_digest: Option<&DigestV1>,
    ) -> bool {
        let Some(settings) = self.request_entry.content.as_ref() else {
            return false;
        };
        entry_id == self.request_entry.entry_id
            && entry_version == self.request_entry.immutable_version
            && content_digest == settings.digest.as_ref()
    }

    #[must_use]
    pub(crate) fn matches_toolkit_call_tool_result_binding(
        &self,
        result: &super::elitea::runtime::v1::ToolkitCallToolResultV1,
    ) -> bool {
        let Some(arguments) = self.arguments_entry.as_ref() else {
            return false;
        };
        let Some(content) = arguments.content.as_ref() else {
            return false;
        };
        self.matches_settings_entry_binding(
            &result.settings_entry_id,
            &result.settings_entry_version,
            result.settings_content_digest.as_ref(),
        ) && result.arguments_entry_id == arguments.entry_id
            && result.arguments_content_digest.as_ref() == content.digest.as_ref()
    }

    #[must_use]
    pub(crate) fn matches_toolkit_available_tools_result_binding(
        &self,
        result: &super::elitea::runtime::v1::ToolkitAvailableToolsResultV1,
    ) -> bool {
        self.matches_settings_entry_binding(
            &result.settings_entry_id,
            &result.settings_entry_version,
            result.settings_content_digest.as_ref(),
        )
    }

    /// A validation result must name the very bundle, entry version and
    /// content the claim admitted, not merely carry well-formed digests: the
    /// settings-entry binding plus the input bundle id and digest.
    #[must_use]
    pub(crate) fn matches_configuration_validation_result_binding(
        &self,
        result: &super::elitea::runtime::v1::ConfigurationValidationResultV1,
    ) -> bool {
        result.input_bundle_id == self.input_bundle_ref.input_bundle_id
            && result.input_bundle_digest.as_ref() == self.input_bundle_ref.digest.as_ref()
            && self.matches_settings_entry_binding(
                &result.settings_entry_id,
                &result.settings_entry_version,
                result.settings_content_digest.as_ref(),
            )
    }

    /// An index result must restate the bundle and every entry the claim
    /// admitted: the toolkit configuration (the request entry), the tool
    /// parameters (the arguments entry), and each optional entry the
    /// manifest holds, with no binding for an entry it does not.
    #[must_use]
    pub(crate) fn matches_index_ingest_result_binding(
        &self,
        result: &super::elitea::runtime::v1::IndexIngestResultV1,
    ) -> bool {
        use super::elitea::runtime::v1::IndexIngestInputBindingV1;
        fn matches(
            binding: Option<&IndexIngestInputBindingV1>,
            entry: Option<&ExecutionInputEntryV1>,
        ) -> bool {
            match (binding, entry) {
                (None, None) => true,
                (Some(binding), Some(entry)) => entry.content.as_ref().is_some_and(|content| {
                    binding.entry_id == entry.entry_id
                        && binding.immutable_version == entry.immutable_version
                        && binding.content_digest.as_ref() == content.digest.as_ref()
                }),
                _ => false,
            }
        }
        let by_role = |role: &str| {
            self.input_bundle
                .entries
                .iter()
                .find(|entry| entry.semantic_role == role)
        };
        result.input_bundle_id == self.input_bundle_ref.input_bundle_id
            && result.input_bundle_digest.as_ref() == self.input_bundle_ref.digest.as_ref()
            && matches(
                result.toolkit_configuration.as_ref(),
                Some(&self.request_entry),
            )
            && matches(
                result.tool_parameters.as_ref(),
                self.arguments_entry.as_ref(),
            )
            && matches(result.llm_model.as_ref(), by_role(INDEX_LLM_MODEL_ROLE))
            && matches(
                result.llm_configuration.as_ref(),
                by_role(INDEX_LLM_CONFIGURATION_ROLE),
            )
            && matches(result.mcp_tokens.as_ref(), by_role(INDEX_MCP_TOKENS_ROLE))
            && matches(
                result.embedding_binding.as_ref(),
                by_role(INDEX_EMBEDDING_BINDING_ROLE),
            )
    }

    /// Bind a validated terminal to the replacement claim without invocation.
    /// Only a claim created after the signed deadline can replace its outcome.
    pub(crate) fn toolkit_terminal_replacement(
        &self,
        verified: &VerifiedToolkitExecuteReadCommand,
        previous: &ExecutionOutputFrameV1,
        occurred_at_unix_millis: i64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        let deadline = verified.command().deadline_unix_millis;
        let Some(deadline_micros) = deadline.checked_mul(1_000) else {
            return Err(ProtocolError::AuthorizationFailed(
                "the direct toolkit terminal recovery is not authorized",
            ));
        };
        if !self.matches_verified_command(verified)
            || previous.sequence != next_output_sequence(self.claim_handoff_watermark)?
        {
            return Err(ProtocolError::AuthorizationFailed(
                "the direct toolkit terminal recovery is not authorized",
            ));
        }
        if self.claim_started_at_unix_micros < deadline_micros {
            let mut replacement = previous.clone();
            replacement.fence = Some(self.fence.clone());
            replacement.claim_handoff_watermark = self.claim_handoff_watermark;
            return Ok(replacement);
        }
        if occurred_at_unix_millis < deadline {
            return Err(ProtocolError::AuthorizationFailed(
                "the direct toolkit deadline recovery clock is inconsistent",
            ));
        }
        build_toolkit_execute_read_terminal_output_frame(
            verified,
            &self.fence,
            ToolkitExecuteReadTerminalOutput::Failure(RuntimeFailureKind::DeadlineExceeded),
            previous.sequence,
            occurred_at_unix_millis,
            self.claim_handoff_watermark,
        )
    }

    /// Consume fresh business authority after a terminal spool has been
    /// admitted, retaining only the exact lease/output binding needed for
    /// replay. The input manifest is deliberately destroyed here.
    pub(crate) fn into_terminal_recovery(self) -> AcceptedTerminalClaimRecovery {
        let Self {
            identity,
            fence,
            lease_expires_at_unix_millis,
            claim_started_at_unix_micros: _,
            claim_id,
            claim_handoff_watermark,
            command_binding: _,
            input_bundle_ref: _,
            input_bundle: _,
            request_entry: _,
            arguments_entry: _,
            // Output replay needs no vector access; the bearer is erased here.
            vector_token: _,
            toolkit_typed_refusals: _,
            server_capabilities: _,
            paused_writer: _,
            governed: _,
            delegation: _,
        } = self;
        AcceptedTerminalClaimRecovery {
            binding: RecoveryClaimBinding {
                identity,
                fence,
                lease_expires_at_unix_millis,
                claim_id,
                claim_handoff_watermark,
                desired_state: DesiredExecutionState::Running,
            },
        }
    }

    #[must_use]
    fn begin_execution_request(&self) -> BeginExecutionRequestV1 {
        BeginExecutionRequestV1 {
            identity: Some(self.identity.clone()),
            fence: Some(self.fence.clone()),
        }
    }

    #[must_use]
    #[allow(dead_code)] // Called by the next owned invocation coordinator.
    fn authorize_invocation_request(&self) -> AuthorizeInvocationRequestV1 {
        AuthorizeInvocationRequestV1 {
            identity: Some(self.identity.clone()),
            fence: Some(self.fence.clone()),
        }
    }
}

/// Exhaustive, authenticated claim result for one agent delivery.
///
/// Only [`Self::Accepted`] contains immutable business inputs. Every recovery
/// variant is deliberately input-free and cannot be converted into fresh SDK
/// invocation authority.
pub enum AgentClaimDecision {
    Accepted(Box<AcceptedAgentClaim>),
    RecoverTerminalAck(Box<RecoverTerminalAck>),
    RecoverSettlement(RecoveredSettlement),
    SettledAck(TerminalCommandAck),
    ObsoleteAck(TerminalCommandAck),
    ActiveLeaseNoAck(AgentOutputRecovery),
    RetryLaterNoAck(RetryLaterNoAck),
    RetiredAck(TerminalCommandAck),
    RecoverRunningNoAck(AgentOutputRecovery),
    RecoverAmbiguousInvocationNoAck(AgentOutputRecovery),
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum TerminalRedeliveryKind {
    Settled,
    Obsolete,
    Retired,
}

/// Server proof that one redelivered command may be retired without business
/// input resolution or SDK execution. The value is opaque and non-cloneable.
pub struct TerminalCommandAck {
    kind: TerminalRedeliveryKind,
    retirement: CommandRetirementBinding,
}

impl TerminalCommandAck {
    #[must_use]
    pub const fn kind(&self) -> TerminalRedeliveryKind {
        self.kind
    }
}

/// A retry/quarantine decision carrying no worker authority.
pub struct RetryLaterNoAck {
    _sealed: (),
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AgentOutputRecoveryKind {
    ActiveLease,
    Running,
    AmbiguousInvocation,
}

struct RecoveryClaimBinding {
    identity: ExecutionIdentityV1,
    fence: ExecutionFenceV1,
    lease_expires_at_unix_millis: i64,
    claim_id: String,
    claim_handoff_watermark: u64,
    desired_state: DesiredExecutionState,
}

/// Input-free authority retained for an exact terminal found on ACCEPTED.
///
/// Unlike [`AcceptedAgentClaim`], this type has no Begin or input path. The
/// next recovery coordinator may consume it only into supervised lease and
/// terminal-output operations.
pub(crate) struct AcceptedTerminalClaimRecovery {
    binding: RecoveryClaimBinding,
}

impl AcceptedTerminalClaimRecovery {
    /// Consume terminal-only recovery authority into the unique lease handle
    /// used while the exact durable frame is replayed and settled.
    pub(crate) fn into_lease_handle(self) -> ClaimLeaseHandle {
        ClaimLeaseHandle {
            identity: self.binding.identity,
            fence: self.binding.fence,
            claim_id: self.binding.claim_id,
            lease_expires_at_unix_millis: self.binding.lease_expires_at_unix_millis,
            renewal_sequence: 0,
        }
    }
}

/// Input-free authority for exact durable output recovery under an active
/// replacement fence. It never grants `BeginExecution` or SDK invocation.
pub struct AgentOutputRecovery {
    kind: AgentOutputRecoveryKind,
    binding: RecoveryClaimBinding,
}

impl AgentOutputRecovery {
    /// Bind a terminal frame an earlier claim spooled, and Main never accepted,
    /// to this recovery claim. Only the terminal Main's handoff watermark makes
    /// next qualifies; its payload is untouched, only the fence and watermark
    /// move. The recovery claim stays input-free.
    pub(crate) fn terminal_replacement(
        &self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        if frame.identity.as_ref() != Some(&self.binding.identity)
            || !frame.terminal
            || self.binding.claim_handoff_watermark.checked_add(1) != Some(frame.sequence)
        {
            return Err(ProtocolError::AuthorizationFailed(
                "the pending terminal does not match the output recovery authority",
            ));
        }
        let mut replacement = frame.clone();
        replacement.fence = Some(self.binding.fence.clone());
        replacement.claim_handoff_watermark = self.binding.claim_handoff_watermark;
        Ok(replacement)
    }

    /// Reuse this claim's exact lease for terminal-only replay and settlement.
    pub(crate) fn into_terminal_recovery(self) -> AcceptedTerminalClaimRecovery {
        AcceptedTerminalClaimRecovery {
            binding: self.binding,
        }
    }

    #[must_use]
    pub const fn kind(&self) -> AgentOutputRecoveryKind {
        self.kind
    }

    #[must_use]
    pub const fn desired_state(&self) -> DesiredExecutionState {
        self.binding.desired_state
    }

    #[must_use]
    pub const fn claim_handoff_watermark(&self) -> u64 {
        self.binding.claim_handoff_watermark
    }

    /// How this recovery claim treats a restored nonterminal frame.
    #[must_use]
    pub(crate) fn recovered_progress(
        &self,
        frame: &ExecutionOutputFrameV1,
    ) -> Option<RecoveredProgress> {
        recovered_progress_of(
            &self.binding.identity,
            self.binding.claim_handoff_watermark,
            frame,
        )
    }

    #[must_use]
    pub const fn lease_expires_at_unix_millis(&self) -> i64 {
        self.binding.lease_expires_at_unix_millis
    }

    #[must_use]
    pub(crate) fn matches_output_transport(
        &self,
        workload_session_id: &str,
        producer_id: &str,
    ) -> bool {
        self.binding.fence.workload_session_id == workload_session_id
            && self.binding.fence.producer_id == producer_id
    }

    #[must_use]
    pub(crate) fn producer_id(&self) -> &str {
        &self.binding.fence.producer_id
    }

    /// Separate the exact-fence recovery state from its unique lease handle.
    /// The delivery integration must supervise that handle before publishing.
    #[must_use]
    pub fn split_lease_authority(self) -> (LeasedAgentOutputRecovery, ClaimLeaseHandle) {
        let lease = ClaimLeaseHandle {
            identity: self.binding.identity.clone(),
            fence: self.binding.fence.clone(),
            claim_id: self.binding.claim_id.clone(),
            lease_expires_at_unix_millis: self.binding.lease_expires_at_unix_millis,
            renewal_sequence: 0,
        };
        (
            LeasedAgentOutputRecovery {
                kind: self.kind,
                binding: self.binding,
            },
            lease,
        )
    }
}

/// Recovery state exposed only after the caller owns the unique lease handle.
pub struct LeasedAgentOutputRecovery {
    kind: AgentOutputRecoveryKind,
    binding: RecoveryClaimBinding,
}

impl LeasedAgentOutputRecovery {
    #[must_use]
    pub const fn kind(&self) -> AgentOutputRecoveryKind {
        self.kind
    }

    #[must_use]
    pub const fn desired_state(&self) -> DesiredExecutionState {
        self.binding.desired_state
    }

    #[must_use]
    pub const fn claim_handoff_watermark(&self) -> u64 {
        self.binding.claim_handoff_watermark
    }

    #[must_use]
    pub(crate) fn claim_id(&self) -> &str {
        &self.binding.claim_id
    }

    /// Consume recovery-only authority into one canonical failure terminal.
    ///
    /// This value has no input or `BeginExecution` path. The terminal sequence
    /// comes only from Main's authenticated handoff watermark, and the frame
    /// uses the replacement claim fence that the caller is supervising.
    pub(crate) fn bind_failure_terminal(
        self,
        verified: &VerifiedAgentCommand,
        failure: RuntimeFailureKind,
        occurred_at_unix_millis: i64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        let sequence = next_output_sequence(self.binding.claim_handoff_watermark)?;
        self.bind_failure_terminal_at(verified, failure, occurred_at_unix_millis, sequence)
    }

    /// Bind a failure terminal at an explicit in-process progress sequence
    /// above `claim_handoff_watermark` on the same live claim.
    pub(crate) fn bind_failure_terminal_at(
        self,
        verified: &VerifiedAgentCommand,
        failure: RuntimeFailureKind,
        occurred_at_unix_millis: i64,
        sequence: u64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        if self.binding.identity != identity_from_command(verified) {
            return Err(ProtocolError::AuthorizationFailed(
                "the output recovery authority does not match its command",
            ));
        }
        if sequence <= self.binding.claim_handoff_watermark {
            return Err(ProtocolError::AuthorizationFailed(
                "the output recovery terminal sequence does not exceed the claim watermark",
            ));
        }
        build_agent_terminal_output_frame(
            verified,
            &self.binding.fence,
            AgentTerminalOutput::Failure(failure),
            sequence,
            occurred_at_unix_millis,
            self.binding.claim_handoff_watermark,
        )
    }

    pub(crate) fn bind_toolkit_execute_read_failure_terminal(
        self,
        verified: &VerifiedToolkitExecuteReadCommand,
        failure: RuntimeFailureKind,
        occurred_at_unix_millis: i64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        if self.binding.identity != identity_from_command(verified) {
            return Err(ProtocolError::AuthorizationFailed(
                "the output recovery authority does not match its command",
            ));
        }
        build_toolkit_execute_read_terminal_output_frame(
            verified,
            &self.binding.fence,
            ToolkitExecuteReadTerminalOutput::Failure(failure),
            next_output_sequence(self.binding.claim_handoff_watermark)?,
            occurred_at_unix_millis,
            self.binding.claim_handoff_watermark,
        )
    }
}

/// Exact persisted proposal returned after a terminal output ACK was lost.
/// It can only be consumed by the authenticated settlement RPC method.
pub struct RecoverTerminalAck {
    identity: ExecutionIdentityV1,
    fence: ExecutionFenceV1,
    proposal: SettlementProposalV1,
    proposal_digest: DigestV1,
    idempotency_key: String,
    retirement: CommandRetirementBinding,
}

/// Exact already-prepared settlement receipt. Possession authorizes command
/// retirement but never output replay or SDK execution.
pub struct RecoveredSettlement {
    receipt_id: String,
    outcome: ExecutionOutcomeV1,
    retirement: CommandRetirementBinding,
}

impl RecoveredSettlement {
    #[must_use]
    pub fn receipt_id(&self) -> &str {
        &self.receipt_id
    }

    #[must_use]
    pub const fn outcome(&self) -> ExecutionOutcomeV1 {
        self.outcome
    }
}

fn renewal_request(
    identity: &ExecutionIdentityV1,
    fence: &ExecutionFenceV1,
    claim_id: &str,
    sequence: u64,
) -> Result<RenewLeaseRequestV1, ControlSemanticError> {
    let mut seed = identity.encode_to_vec();
    seed.push(0);
    fence.encode(&mut seed).map_err(|_| {
        ControlSemanticError::InvalidInput("the lease renewal binding is malformed")
    })?;
    seed.push(0);
    seed.extend_from_slice(claim_id.as_bytes());
    let binding = digest::digest(&digest::SHA256, &seed);
    Ok(RenewLeaseRequestV1 {
        identity: Some(identity.clone()),
        fence: Some(fence.clone()),
        idempotency_key: format!("lease-renew:{}:{sequence}", hex_lower(binding.as_ref())),
        egress_proxy_expires_at_unix_millis: 0,
    })
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum BeginExecutionDecision {
    StartedNow,
    AlreadyStarted,
}

/// Claim state after the restart-safe `BeginExecution` fence succeeds.
pub struct PreparingAgentExecution {
    claim: AcceptedAgentClaim,
}

impl PreparingAgentExecution {
    /// Split the preparation into one execution typestate and one unique lease
    /// handle before exposing business input references.
    #[must_use]
    pub fn start_lease_monitor(self) -> LeaseStartingAgentExecution {
        let lease = ClaimLeaseHandle {
            identity: self.claim.identity.clone(),
            fence: self.claim.fence.clone(),
            claim_id: self.claim.claim_id.clone(),
            lease_expires_at_unix_millis: self.claim.lease_expires_at_unix_millis,
            renewal_sequence: 0,
        };
        LeaseStartingAgentExecution {
            claim: self.claim,
            lease,
        }
    }
}

/// Post-Begin execution state which has not completed its immediate lease poll.
/// Business input and invocation authority remain inaccessible.
pub struct LeaseStartingAgentExecution {
    claim: AcceptedAgentClaim,
    lease: ClaimLeaseHandle,
}

impl LeaseStartingAgentExecution {
    pub(crate) fn split(self) -> (PendingLeaseActivation, ClaimLeaseHandle) {
        (PendingLeaseActivation { claim: self.claim }, self.lease)
    }
}

pub(crate) struct PendingLeaseActivation {
    claim: AcceptedAgentClaim,
}

impl PendingLeaseActivation {
    pub(crate) fn into_monitored(self) -> LeaseMonitoredAgentExecution {
        LeaseMonitoredAgentExecution { claim: self.claim }
    }

    pub(crate) fn into_inactive(self) -> InactiveAgentExecution {
        InactiveAgentExecution { claim: self.claim }
    }
}

/// Opaque execution ownership retained when the immediate lease poll does not
/// grant business-input access. A later coordinator may use it only to produce
/// a canonical pre-invocation terminal or a recovery disposition.
pub struct InactiveAgentExecution {
    claim: AcceptedAgentClaim,
}

impl InactiveAgentExecution {
    pub(crate) fn into_output_authority(self) -> AgentExecutionOutputAuthority {
        AgentExecutionOutputAuthority { claim: self.claim }
    }
}

/// Business-input access after the delivery path owns a unique lease handle.
pub struct LeaseMonitoredAgentExecution {
    claim: AcceptedAgentClaim,
}

/// Borrowed, post-Begin authority used only by the claim-bound input client.
///
/// The type and every field remain crate-private so the fence cannot cross the
/// public API or be reconstructed from caller-selected values.
pub(crate) struct ClaimBoundInputAuthority<'a> {
    pub(crate) execution_id: &'a str,
    pub(crate) generation: u64,
    pub(crate) content_id: &'a str,
    pub(crate) immutable_version: &'a str,
    pub(crate) claim_id: &'a str,
    pub(crate) fence_token: &'a [u8],
    pub(crate) expected_source_length: u64,
    pub(crate) expected_source_sha256: &'a [u8],
    pub(crate) media_type: &'a str,
}

/// Borrowed, post-Begin authority to fetch a governed command's security
/// context (ADR-0039, #1115) under the live claim. Crate-private like
/// [`ClaimBoundInputAuthority`].
pub(crate) struct ClaimBoundSecurityContextAuthority<'a> {
    pub(crate) execution_id: &'a str,
    pub(crate) generation: u64,
    pub(crate) claim_id: &'a str,
    pub(crate) fence_token: &'a [u8],
    pub(crate) reference: &'a SecurityContextReference,
}

/// Opaque authority for one post-authorization runtime-context redemption.
///
/// The Rust worker allows Main to resolve the actual execution actor only after
/// `AUTHORIZED_NOW`. This value is therefore minted at that exact durable boundary,
/// is neither cloneable nor formattable, and zeroizes its duplicated fence bytes on drop.
/// It cannot submit ADK work, publish output, or settle the command delivery.
pub(crate) struct ClaimBoundRuntimeContextAuthority {
    sandbox: Option<Box<sandbox_authority::SandboxClaimBinding>>,
    execution_id: String,
    generation: u64,
    claim_id: String,
    fence_token: Zeroizing<Vec<u8>>,
    resource_project_id: String,
    vector_token: Option<VectorClaimToken>,
    /// The identity and fence the `remove_index` tool addresses Main's
    /// `RemoveIndex` RPC with (ADR-0030 I1), lent as [`IndexRemovalBinding`]
    /// copies; the raw material stays here.
    index_removal: Box<IndexRemovalBinding>,
    /// The SHA-256 of the command's security context (field 65) for a
    /// governed command (#1120); `None` for a legacy one. Every
    /// `RedeemCredential` call names it.
    governed_context_digest: Option<[u8; 32]>,
    /// The run's delegation policy (ADR-0044 decision 3, #1501), from the
    /// signed command.
    delegation: std::sync::Arc<elitea_agent_runtime::delegation::DelegationPolicy>,
    /// Validated assistant output attachments produced during this execution.
    output_attachments: crate::agents::result::OutputAttachmentCollector,
    /// The text this execution extracted from its attached documents, written
    /// back onto their rows by the terminal frame (#607, #3933).
    attachment_contents: crate::agents::result::AttachmentContentCollector,
}

/// The claim material one `RemoveIndex` call carries: the execution identity,
/// the fence and the claim id, as Main's context authorizer requires them.
/// Neither cloneable by graph code nor formattable; the fence bytes are
/// zeroized on drop. Main verifies the live claim on every request, so this
/// is not a signed grant.
pub(crate) struct IndexRemovalBinding {
    identity: ExecutionIdentityV1,
    fence: ExecutionFenceV1,
    claim_id: String,
}

impl Drop for IndexRemovalBinding {
    fn drop(&mut self) {
        use zeroize::Zeroize as _;
        self.fence.fence_token.zeroize();
    }
}

impl IndexRemovalBinding {
    fn duplicate(&self) -> Self {
        Self {
            identity: self.identity.clone(),
            fence: self.fence.clone(),
            claim_id: self.claim_id.clone(),
        }
    }

    /// The `RemoveIndex` request for one index of the frozen toolkit
    /// `toolkit_id`: `index_name` as the model asked for it, `index_id` as the
    /// frozen catalog names it.
    #[must_use]
    pub(crate) fn request(
        &self,
        toolkit_id: ToolkitId,
        index_name: &str,
        index_id: &str,
    ) -> RemoveIndexRequestV1 {
        RemoveIndexRequestV1 {
            identity: Some(self.identity.clone()),
            fence: Some(self.fence.clone()),
            claim_id: self.claim_id.clone(),
            toolkit_id: toolkit_id.to_string(),
            index_name: index_name.to_owned(),
            index_id: index_id.to_owned(),
        }
    }

    #[cfg(test)]
    pub(crate) fn fixture() -> Self {
        Self {
            identity: ExecutionIdentityV1 {
                tenant_id: "tenant-1".to_owned(),
                resource_project_id: "00000000-0000-0000-0000-000000000017".to_owned(),
                projection_project_id: "00000000-0000-0000-0000-000000000017".to_owned(),
                command_id: "command-1".to_owned(),
                execution_id: "execution-one".to_owned(),
                generation: 2,
            },
            fence: ExecutionFenceV1 {
                workload_session_id: "workload-1".to_owned(),
                claim_attempt: 1,
                lease_epoch: 1,
                producer_id: "worker-1".to_owned(),
                fence_token: vec![b'f'; 32],
            },
            claim_id: "claim-1".to_owned(),
        }
    }
}

/// Opaque authority for one claim-fenced ADK session writer.
///
/// This grant comes from invocation authorization or explicit checkpoint inspection.
/// Inspection grants no provider or model submission authority. It carries the claim fence needed
/// to activate durable session persistence, but no output, settlement, command bus,
/// provider, or invocation-submission capability. The value is intentionally
/// neither cloneable nor formattable and zeroizes its duplicated fence bytes
/// on drop.
pub(crate) struct ClaimBoundSessionAuthority {
    tenant_id: String,
    resource_project_id: String,
    projection_project_id: String,
    execution_id: String,
    generation: u64,
    claim_id: String,
    claim_attempt: u64,
    lease_epoch: u64,
    claim_started_at_unix_micros: i64,
    workload_session_id: String,
    producer_id: String,
    fence_token: Zeroizing<Vec<u8>>,
    /// The claim's paused writer (FU-269). Read before the writer binding
    /// is taken; the session writer never needs it.
    paused_writer: Option<PausedWriterV1>,
}

/// Consuming session-writer material exposed only inside the worker crate.
///
/// The raw fence remains owned by this non-cloneable value until the
/// `PostgreSQL` session boundary moves it into its narrower writer authority.
pub(crate) struct SessionWriterClaimBinding {
    pub(crate) tenant_id: String,
    pub(crate) resource_project_id: String,
    pub(crate) projection_project_id: String,
    pub(crate) execution_id: String,
    pub(crate) generation: u64,
    pub(crate) claim_id: String,
    pub(crate) claim_attempt: u64,
    pub(crate) lease_epoch: u64,
    pub(crate) claim_started_at_unix_micros: i64,
    pub(crate) workload_session_id: String,
    pub(crate) producer_id: String,
    pub(crate) fence_token: Zeroizing<Vec<u8>>,
}

/// Borrowed request material exposed only to the hardened runtime-context
/// transport. Keeping this view tied to the opaque owner prevents credentials
/// from being redeemed from caller-selected loose identity fields.
pub(crate) struct RuntimeContextRedemptionBinding<'a> {
    pub(crate) execution_id: &'a str,
    pub(crate) generation: u64,
    pub(crate) claim_id: &'a str,
    pub(crate) fence_token: &'a [u8],
    pub(crate) resource_project_id: &'a str,
}

impl ClaimBoundRuntimeContextAuthority {
    #[must_use]
    fn from_claim(claim: &AcceptedAgentClaim) -> Self {
        Self {
            sandbox: Some(Box::new(
                sandbox_authority::SandboxClaimBinding::from_claim(claim),
            )),
            execution_id: claim.identity.execution_id.clone(),
            generation: claim.identity.generation,
            claim_id: claim.claim_id.clone(),
            fence_token: Zeroizing::new(claim.fence.fence_token.clone()),
            resource_project_id: claim.identity.resource_project_id.clone(),
            vector_token: claim.vector_token.as_ref().map(VectorClaimToken::duplicate),
            index_removal: Box::new(IndexRemovalBinding {
                identity: claim.identity.clone(),
                fence: claim.fence.clone(),
                claim_id: claim.claim_id.clone(),
            }),
            governed_context_digest: claim
                .governed
                .reference
                .as_ref()
                .map(|reference| *reference.digest()),
            delegation: std::sync::Arc::new(claim.delegation.clone()),
            output_attachments: crate::agents::result::OutputAttachmentCollector::new(),
            attachment_contents: crate::agents::result::AttachmentContentCollector::new(),
        }
    }

    #[must_use]
    pub(crate) fn output_attachments(&self) -> crate::agents::result::OutputAttachmentCollector {
        self.output_attachments.clone()
    }

    #[must_use]
    pub(crate) fn attachment_contents(&self) -> crate::agents::result::AttachmentContentCollector {
        self.attachment_contents.clone()
    }

    /// The run's delegation policy (ADR-0044 decision 3): the maximum
    /// delegation depth, the narrowing mode and the root data classes.
    #[must_use]
    pub(crate) fn delegation_policy(
        &self,
    ) -> &std::sync::Arc<elitea_agent_runtime::delegation::DelegationPolicy> {
        &self.delegation
    }

    /// Test-only: the same authority under `policy`.
    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_delegation_policy_for_test(
        mut self,
        policy: elitea_agent_runtime::delegation::DelegationPolicy,
    ) -> Self {
        self.delegation = std::sync::Arc::new(policy);
        self
    }

    /// The security context digest of a governed command; `None` for a
    /// legacy command, whose toolkits keep their claim-time settings.
    #[must_use]
    pub(crate) const fn governed_context_digest(&self) -> Option<&[u8; 32]> {
        self.governed_context_digest.as_ref()
    }

    /// Test-only: the same authority as a governed command's.
    #[cfg(test)]
    #[must_use]
    pub(crate) const fn governed_for_test(mut self, digest: [u8; 32]) -> Self {
        self.governed_context_digest = Some(digest);
        self
    }

    /// A copy of the claim material the `remove_index` tool addresses Main
    /// with (ADR-0030 I1).
    #[must_use]
    pub(crate) fn index_removal_binding(&self) -> IndexRemovalBinding {
        self.index_removal.duplicate()
    }

    /// The claim binding of the cloud executor's workspace-store calls
    /// (ADR-0034): the same identity, fence and claim id `RemoveIndex`
    /// carries, plus the thread and epoch the runtime context named. Main
    /// verifies the live claim on every call.
    #[must_use]
    pub(crate) fn workspace_claim(
        &self,
        thread_uuid: &str,
        epoch: u64,
    ) -> crate::protocol::elitea::runtime::v1::WorkspaceClaimV1 {
        crate::protocol::elitea::runtime::v1::WorkspaceClaimV1 {
            identity: Some(self.index_removal.identity.clone()),
            fence: Some(self.index_removal.fence.clone()),
            claim_id: self.index_removal.claim_id.clone(),
            thread_uuid: thread_uuid.to_owned(),
            epoch,
        }
    }

    /// The elitea-vector token of the claim this authority was derived
    /// from, for the agent's toolkits.
    #[must_use]
    #[allow(
        dead_code,
        reason = "The vector-index client (ADR-0030) is its consumer."
    )]
    pub(crate) const fn vector_token(&self) -> Option<&VectorClaimToken> {
        self.vector_token.as_ref()
    }

    #[must_use]
    pub(crate) fn redemption_binding(&self) -> RuntimeContextRedemptionBinding<'_> {
        RuntimeContextRedemptionBinding {
            execution_id: &self.execution_id,
            generation: self.generation,
            claim_id: &self.claim_id,
            fence_token: self.fence_token.as_slice(),
            resource_project_id: &self.resource_project_id,
        }
    }
}

impl ClaimBoundSessionAuthority {
    #[must_use]
    fn from_claim(claim: &AcceptedAgentClaim) -> Self {
        Self {
            tenant_id: claim.identity.tenant_id.clone(),
            resource_project_id: claim.identity.resource_project_id.clone(),
            projection_project_id: claim.identity.projection_project_id.clone(),
            execution_id: claim.identity.execution_id.clone(),
            generation: claim.identity.generation,
            claim_id: claim.claim_id.clone(),
            claim_attempt: claim.fence.claim_attempt,
            lease_epoch: claim.fence.lease_epoch,
            claim_started_at_unix_micros: claim.claim_started_at_unix_micros,
            workload_session_id: claim.fence.workload_session_id.clone(),
            producer_id: claim.fence.producer_id.clone(),
            fence_token: Zeroizing::new(claim.fence.fence_token.clone()),
            paused_writer: claim.paused_writer.clone(),
        }
    }

    /// The paused execution Main named on this claim (FU-269), unvalidated.
    #[must_use]
    pub(crate) const fn paused_writer(&self) -> Option<&PausedWriterV1> {
        self.paused_writer.as_ref()
    }

    /// Test-only: the same authority with `writer` named on its claim.
    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_paused_writer_for_test(mut self, writer: Option<PausedWriterV1>) -> Self {
        self.paused_writer = writer;
        self
    }

    #[must_use]
    pub(crate) fn into_writer_binding(self) -> SessionWriterClaimBinding {
        SessionWriterClaimBinding {
            tenant_id: self.tenant_id,
            resource_project_id: self.resource_project_id,
            projection_project_id: self.projection_project_id,
            execution_id: self.execution_id,
            generation: self.generation,
            claim_id: self.claim_id,
            claim_attempt: self.claim_attempt,
            lease_epoch: self.lease_epoch,
            claim_started_at_unix_micros: self.claim_started_at_unix_micros,
            workload_session_id: self.workload_session_id,
            producer_id: self.producer_id,
            fence_token: self.fence_token,
        }
    }
}

impl LeaseMonitoredAgentExecution {
    /// The elitea-vector token of the claim, for the toolkit run under it.
    #[must_use]
    pub(crate) const fn vector_token(&self) -> Option<&VectorClaimToken> {
        self.claim.vector_token()
    }

    #[must_use]
    pub const fn input_bundle_ref(&self) -> &ExecutionInputBundleReferenceV1 {
        self.claim.input_bundle_ref()
    }

    #[must_use]
    pub const fn input_bundle(&self) -> &ExecutionInputBundleV1 {
        self.claim.input_bundle()
    }

    #[must_use]
    pub const fn request_entry(&self) -> &ExecutionInputEntryV1 {
        self.claim.request_entry()
    }

    #[must_use]
    pub const fn arguments_entry(&self) -> Option<&ExecutionInputEntryV1> {
        self.claim.arguments_entry.as_ref()
    }

    #[must_use]
    pub fn input_entry(&self, entry_id: &str) -> Option<&ExecutionInputEntryV1> {
        self.claim.input_entry(entry_id)
    }

    #[must_use]
    pub(crate) fn input_content_authority(&self) -> Option<ClaimBoundInputAuthority<'_>> {
        self.input_content_authority_for_entry(&self.claim.request_entry.entry_id)
    }

    /// The command's security context reference; `None` for a legacy command.
    #[must_use]
    pub fn security_context_reference(&self) -> Option<&SecurityContextReference> {
        self.claim.governed.reference.as_ref()
    }

    /// The claim-bound fetch authority of the security context, for a
    /// governed command only.
    #[must_use]
    pub(crate) fn security_context_authority(
        &self,
    ) -> Option<ClaimBoundSecurityContextAuthority<'_>> {
        let reference = self.claim.governed.reference.as_ref()?;
        Some(ClaimBoundSecurityContextAuthority {
            execution_id: &self.claim.identity.execution_id,
            generation: self.claim.identity.generation,
            claim_id: &self.claim.claim_id,
            fence_token: &self.claim.fence.fence_token,
            reference,
        })
    }

    /// Attach the verified context; the execution reads it from here on.
    pub(crate) fn attach_security_context(&mut self, context: Arc<ExecutionSecurityContext>) {
        self.claim.governed.verified = Some(context);
    }

    /// The verified security context of a governed execution, read-only.
    /// `None` for a legacy command.
    #[must_use]
    pub fn security_context(&self) -> Option<&Arc<ExecutionSecurityContext>> {
        self.claim.governed.verified.as_ref()
    }

    #[must_use]
    pub(crate) fn input_content_authority_for_entry(
        &self,
        entry_id: &str,
    ) -> Option<ClaimBoundInputAuthority<'_>> {
        self.claim.input_content_authority_for_entry(entry_id)
    }

    pub(crate) fn into_output_authority(self) -> AgentExecutionOutputAuthority {
        AgentExecutionOutputAuthority { claim: self.claim }
    }
}

/// Opaque post-Begin authority retained for pre-invocation terminal output.
/// It exposes neither the fence token nor business input through public API.
pub struct AgentExecutionOutputAuthority {
    #[allow(dead_code)] // Consumed by the next output-coordination slice.
    claim: AcceptedAgentClaim,
}

impl AgentExecutionOutputAuthority {
    /// The claim's full identity and fence, for step reports (ADR-0042).
    pub(crate) const fn claim_parts(&self) -> (&ExecutionIdentityV1, &ExecutionFenceV1) {
        (&self.claim.identity, &self.claim.fence)
    }

    pub(crate) fn claim_id(&self) -> &str {
        &self.claim.claim_id
    }

    pub(crate) const fn claim_handoff_watermark(&self) -> u64 {
        self.claim.claim_handoff_watermark
    }

    /// Consume the exact claim into an ACK-driven output cursor.
    ///
    /// The cursor owns the raw fence and authenticated handoff watermark. A
    /// caller can only obtain claim-bound progress or terminal values and can
    /// advance the sequence after the exact frame ACK is observed.
    pub(crate) fn into_output_cursor(
        self,
        verified: &VerifiedAgentCommand,
    ) -> Result<AgentExecutionOutputCursor, ProtocolError> {
        self.try_into_output_cursor(verified)
            .map_err(AgentOutputCursorBindFailure::into_error)
    }

    /// Preserve the unique claim authority when cursor admission fails.
    ///
    /// The authorized-run publisher transition uses this form so a local
    /// configuration or binding failure can return the complete unstarted run
    /// for explicit no-ACK cleanup instead of silently dropping authority.
    pub(crate) fn try_into_output_cursor(
        self,
        verified: &VerifiedAgentCommand,
    ) -> Result<AgentExecutionOutputCursor, Box<AgentOutputCursorBindFailure>> {
        self.try_into_output_cursor_at(verified, None)
    }

    pub(crate) fn try_into_output_cursor_at(
        self,
        verified: &VerifiedAgentCommand,
        sequence_override: Option<u64>,
    ) -> Result<AgentExecutionOutputCursor, Box<AgentOutputCursorBindFailure>> {
        if !self.claim.matches_verified_command(verified) {
            return Err(Box::new(AgentOutputCursorBindFailure {
                authority: self,
                error: ProtocolError::AuthorizationFailed(
                    "the output authority does not match its command",
                ),
            }));
        }
        let next_sequence = match sequence_override {
            Some(sequence) if sequence > self.claim.claim_handoff_watermark => sequence,
            Some(_) => {
                return Err(Box::new(AgentOutputCursorBindFailure {
                    authority: self,
                    error: ProtocolError::AuthorizationFailed(
                        "the output cursor override sequence is not valid for the live claim",
                    ),
                }));
            }
            None => match next_output_sequence(self.claim.claim_handoff_watermark) {
                Ok(next_sequence) => next_sequence,
                Err(error) => {
                    return Err(Box::new(AgentOutputCursorBindFailure {
                        authority: self,
                        error,
                    }));
                }
            },
        };
        Ok(AgentExecutionOutputCursor {
            claim: self.claim,
            state: AgentOutputCursorState::Ready(next_sequence),
        })
    }

    /// Consume the exact claim authority into one canonical failure terminal.
    ///
    /// The fence token never leaves this boundary. The sequence is derived
    /// from the authenticated handoff watermark and cannot be supplied by a
    /// caller or mixed with another verified command.
    pub(crate) fn bind_failure_terminal(
        self,
        verified: &VerifiedAgentCommand,
        failure: RuntimeFailureKind,
        occurred_at_unix_millis: i64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        self.into_output_cursor(verified)?
            .bind_failure_terminal(verified, failure, occurred_at_unix_millis)
            .map(ClaimBoundAgentTerminal::into_frame)
    }

    /// Bind a canonical failure terminal at an explicit progress sequence
    /// strictly above `claim_handoff_watermark` when continuing the same live
    /// claim in-process.
    pub(crate) fn bind_failure_terminal_at(
        self,
        verified: &VerifiedAgentCommand,
        failure: RuntimeFailureKind,
        occurred_at_unix_millis: i64,
        sequence: u64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        self.into_output_cursor(verified)?
            .with_sequence_override(sequence)?
            .bind_failure_terminal(verified, failure, occurred_at_unix_millis)
            .map(ClaimBoundAgentTerminal::into_frame)
    }

    pub(crate) fn bind_toolkit_execute_read_terminal(
        self,
        verified: &VerifiedToolkitExecuteReadCommand,
        terminal: ToolkitExecuteReadTerminalOutput,
        occurred_at_unix_millis: i64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        let sequence = next_output_sequence(self.claim.claim_handoff_watermark)?;
        self.bind_toolkit_execute_read_terminal_at(
            verified,
            terminal,
            occurred_at_unix_millis,
            sequence,
        )
    }

    /// The terminal of a run that published progress (#2041): its sequence is
    /// the one [`ToolkitOutputCursor::terminal_sequence`] allocated after the
    /// last acknowledged progress frame, not the handoff watermark's successor.
    /// The frame builder still refuses a sequence at or below the watermark.
    pub(crate) fn bind_toolkit_execute_read_terminal_at(
        self,
        verified: &VerifiedToolkitExecuteReadCommand,
        terminal: ToolkitExecuteReadTerminalOutput,
        occurred_at_unix_millis: i64,
        sequence: u64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        if !self.claim.matches_verified_command(verified) {
            return Err(ProtocolError::AuthorizationFailed(
                "the output authority does not match its command",
            ));
        }
        let inputs_match = match &terminal {
            ToolkitExecuteReadTerminalOutput::Result(result) => self
                .claim
                .matches_toolkit_execute_read_result_binding(result),
            ToolkitExecuteReadTerminalOutput::CallTool(result) => {
                self.claim.matches_toolkit_call_tool_result_binding(result)
            }
            ToolkitExecuteReadTerminalOutput::AvailableTools(result) => self
                .claim
                .matches_toolkit_available_tools_result_binding(result),
            ToolkitExecuteReadTerminalOutput::ConfigurationValidation(result) => self
                .claim
                .matches_configuration_validation_result_binding(result),
            ToolkitExecuteReadTerminalOutput::IndexIngest(result) => {
                self.claim.matches_index_ingest_result_binding(result)
            }
            ToolkitExecuteReadTerminalOutput::Failure(_)
            | ToolkitExecuteReadTerminalOutput::DiscoveryFailure(_) => true,
        };
        if !inputs_match {
            return Err(ProtocolError::AuthorizationFailed(
                "the toolkit result does not match its admitted inputs",
            ));
        }
        let terminal =
            super::output::terminal_for_main(terminal, self.claim.toolkit_typed_refusals);
        let terminal = super::output::terminal_without_discovery_cause(
            terminal,
            self.claim
                .server_capabilities
                .has(super::capabilities::CAP_TOOLKIT_DISCOVERY_CAUSE),
        );
        build_toolkit_execute_read_terminal_output_frame(
            verified,
            &self.claim.fence,
            terminal,
            sequence,
            occurred_at_unix_millis,
            self.claim.claim_handoff_watermark,
        )
    }
}

/// Failed cursor admission which still owns the unique output authority.
#[allow(dead_code)] // Consumed by the capability-disabled native lifecycle.
pub(crate) struct AgentOutputCursorBindFailure {
    authority: AgentExecutionOutputAuthority,
    error: ProtocolError,
}

#[allow(dead_code)] // Consumed by the capability-disabled native lifecycle.
impl AgentOutputCursorBindFailure {
    pub(crate) fn into_parts(self: Box<Self>) -> (AgentExecutionOutputAuthority, ProtocolError) {
        (self.authority, self.error)
    }

    fn into_error(self: Box<Self>) -> ProtocolError {
        self.error
    }
}

/// One claim-bound nonterminal output which cannot be mixed with a raw fence.
///
/// The complete frame remains private until the execution-owned delivery
/// coordinator consumes it. This type is intentionally neither cloneable nor
/// formattable.
#[allow(dead_code)] // Consumed by the capability-disabled fresh progress publisher.
pub(crate) struct ClaimBoundAgentProgress {
    frame: ExecutionOutputFrameV1,
}

#[allow(dead_code)] // Consumed by the capability-disabled fresh progress publisher.
impl ClaimBoundAgentProgress {
    #[must_use]
    pub(crate) const fn sequence(&self) -> u64 {
        self.frame.sequence
    }

    pub(crate) fn into_frame(self) -> ExecutionOutputFrameV1 {
        self.frame
    }
}

/// One claim-bound terminal output which consumes all remaining cursor
/// authority. Only the delivery coordinator may unwrap it for durable send.
pub(crate) struct ClaimBoundAgentTerminal {
    frame: ExecutionOutputFrameV1,
}

impl ClaimBoundAgentTerminal {
    pub(crate) fn into_frame(self) -> ExecutionOutputFrameV1 {
        self.frame
    }
}

/// Claim-bound, ACK-driven output sequence owner.
///
/// The cursor retains the only fence copy used by fresh progress and terminal
/// construction. It never speculatively advances: a caller must provide the
/// exact sequence returned by the bound output ACK before another event can be
/// allocated.
pub(crate) struct AgentExecutionOutputCursor {
    claim: AcceptedAgentClaim,
    state: AgentOutputCursorState,
}

enum AgentOutputCursorState {
    Ready(u64),
    Pending {
        sequence: u64,
        frame_sha256: [u8; 32],
    },
    Exhausted,
}

/// What a restored, unaccepted progress frame of an index run is to a claim
/// that finds it in the spool (#2041).
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum RecoveredProgress {
    /// At or below Main's handoff watermark: Main already holds it.
    Covered,
    /// Beyond the watermark: Main did not hold it when this claim was made, and
    /// only this claim's own worker could send it, so it can never become
    /// durable. Whatever fence bound it (this claim's own, an older one, or
    /// one newer in either component) it is set aside as a record and the run
    /// continues from the watermark.
    Superseded,
}

/// Classify a restored nonterminal frame against one claim's binding.
fn recovered_progress_of(
    identity: &ExecutionIdentityV1,
    watermark: u64,
    frame: &ExecutionOutputFrameV1,
) -> Option<RecoveredProgress> {
    if frame.terminal || frame.identity.as_ref() != Some(identity) {
        return None;
    }
    Some(if frame.sequence <= watermark {
        RecoveredProgress::Covered
    } else {
        RecoveredProgress::Superseded
    })
}

/// Result of consuming an exact durable progress ACK.
pub(crate) enum AgentProgressCommit {
    Advanced,
    Exhausted(ProtocolError),
}

#[allow(dead_code)] // Progress/result methods land before native lifecycle registration.
impl AgentExecutionOutputCursor {
    #[must_use]
    pub(crate) fn claim_id(&self) -> &str {
        &self.claim.claim_id
    }

    #[must_use]
    pub(crate) const fn claim_handoff_watermark(&self) -> u64 {
        self.claim.claim_handoff_watermark
    }

    #[must_use]
    pub(crate) const fn server_capabilities(&self) -> &super::capabilities::NegotiatedCapabilities {
        &self.claim.server_capabilities
    }

    pub(crate) fn with_sequence_override(mut self, sequence: u64) -> Result<Self, ProtocolError> {
        if sequence <= self.claim.claim_handoff_watermark
            || !matches!(self.state, AgentOutputCursorState::Ready(_))
        {
            return Err(ProtocolError::AuthorizationFailed(
                "the output cursor override sequence is not valid for the live claim",
            ));
        }
        self.state = AgentOutputCursorState::Ready(sequence);
        Ok(self)
    }

    #[must_use]
    pub(crate) const fn next_sequence(&self) -> Option<u64> {
        match self.state {
            AgentOutputCursorState::Ready(sequence) => Some(sequence),
            AgentOutputCursorState::Pending { .. } | AgentOutputCursorState::Exhausted => None,
        }
    }

    /// Bind one current-compatible `NodeEvent` to the exact live claim.
    pub(crate) fn bind_progress(
        &mut self,
        verified: &VerifiedAgentCommand,
        event: NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<ClaimBoundAgentProgress, ProtocolError> {
        self.require_command(verified)?;
        let sequence = self.require_ready_sequence()?;
        let frame = build_node_event_output_frame(
            verified,
            &self.claim.fence,
            event,
            sequence,
            occurred_at_unix_millis,
            self.claim.claim_handoff_watermark,
        )?;
        self.state = AgentOutputCursorState::Pending {
            sequence,
            frame_sha256: progress_frame_sha256(&frame),
        };
        Ok(ClaimBoundAgentProgress { frame })
    }

    /// Advance only after Main's bound ACK commits the current progress frame.
    pub(crate) fn commit_progress(
        &mut self,
        acknowledged: DurablyAckedProgress,
    ) -> Result<(), ProtocolError> {
        match self.commit_progress_durable(acknowledged)? {
            AgentProgressCommit::Advanced => Ok(()),
            AgentProgressCommit::Exhausted(error) => Err(error),
        }
    }

    /// Consume one exact ACK while distinguishing durable sequence exhaustion.
    pub(crate) fn commit_progress_durable(
        &mut self,
        acknowledged: DurablyAckedProgress,
    ) -> Result<AgentProgressCommit, ProtocolError> {
        let (acknowledged_sequence, acknowledged_sha256) = acknowledged.into_binding();
        let AgentOutputCursorState::Pending {
            sequence,
            frame_sha256,
        } = &self.state
        else {
            return Err(ProtocolError::AuthorizationFailed(
                "the output cursor has no pending progress frame",
            ));
        };
        if acknowledged_sequence != *sequence
            || !bool::from(acknowledged_sha256.ct_eq(frame_sha256))
        {
            return Err(ProtocolError::AuthorizationFailed(
                "the progress ACK does not cover the exact pending frame",
            ));
        }
        match next_output_sequence(acknowledged_sequence) {
            Ok(next) => {
                self.state = AgentOutputCursorState::Ready(next);
                Ok(AgentProgressCommit::Advanced)
            }
            Err(error) => {
                self.state = AgentOutputCursorState::Exhausted;
                Ok(AgentProgressCommit::Exhausted(error))
            }
        }
    }

    /// Consume the cursor into one request-bound successful terminal.
    pub(crate) fn bind_result_terminal(
        self,
        verified: &VerifiedAgentCommand,
        result: BoundAgentExecutionResult,
        occurred_at_unix_millis: i64,
    ) -> Result<ClaimBoundAgentTerminal, ProtocolError> {
        self.bind_terminal(
            verified,
            AgentTerminalOutput::Result(Box::new(result)),
            occurred_at_unix_millis,
        )
    }

    /// Consume the cursor into one canonical safe failure terminal.
    pub(crate) fn bind_failure_terminal(
        self,
        verified: &VerifiedAgentCommand,
        failure: RuntimeFailureKind,
        occurred_at_unix_millis: i64,
    ) -> Result<ClaimBoundAgentTerminal, ProtocolError> {
        self.bind_terminal(
            verified,
            AgentTerminalOutput::Failure(failure),
            occurred_at_unix_millis,
        )
    }

    /// Consume an exact Main rejection into a same-sequence failure terminal.
    ///
    /// The opaque proof must cover the cursor's sole pending progress frame.
    /// The terminal occurrence time is sampled by the execution lifecycle after
    /// its final lease/deadline priority check; it is not inherited from the
    /// rejected progress event.
    pub(crate) fn bind_rejected_progress_terminal(
        self,
        verified: &VerifiedAgentCommand,
        rejected: FrameBoundProgressRejection,
        occurred_at_unix_millis: i64,
    ) -> Result<ClaimBoundAgentTerminal, ProtocolError> {
        self.require_command(verified)?;
        let (rejected_sequence, rejected_sha256, winner) = rejected.into_binding();
        let AgentOutputCursorState::Pending {
            sequence,
            frame_sha256,
        } = &self.state
        else {
            return Err(ProtocolError::AuthorizationFailed(
                "the output cursor has no rejected progress frame",
            ));
        };
        if rejected_sequence != *sequence || !bool::from(rejected_sha256.ct_eq(frame_sha256)) {
            return Err(ProtocolError::AuthorizationFailed(
                "the progress rejection does not cover the exact pending frame",
            ));
        }
        let failure = match winner {
            ProgressRejectionWinner::Cancelled => RuntimeFailureKind::Cancelled,
            ProgressRejectionWinner::DeadlineExceeded => RuntimeFailureKind::DeadlineExceeded,
            ProgressRejectionWinner::FrameRefused => RuntimeFailureKind::Internal,
        };
        let frame = build_agent_terminal_output_frame(
            verified,
            &self.claim.fence,
            AgentTerminalOutput::Failure(failure),
            rejected_sequence,
            occurred_at_unix_millis,
            self.claim.claim_handoff_watermark,
        )?;
        Ok(ClaimBoundAgentTerminal { frame })
    }

    fn bind_terminal(
        self,
        verified: &VerifiedAgentCommand,
        terminal: AgentTerminalOutput,
        occurred_at_unix_millis: i64,
    ) -> Result<ClaimBoundAgentTerminal, ProtocolError> {
        self.require_command(verified)?;
        let frame = build_agent_terminal_output_frame(
            verified,
            &self.claim.fence,
            terminal,
            self.require_ready_sequence()?,
            occurred_at_unix_millis,
            self.claim.claim_handoff_watermark,
        )?;
        Ok(ClaimBoundAgentTerminal { frame })
    }

    fn require_command(&self, verified: &VerifiedAgentCommand) -> Result<(), ProtocolError> {
        if self.claim.matches_verified_command(verified) {
            Ok(())
        } else {
            Err(ProtocolError::AuthorizationFailed(
                "the output cursor does not match its command",
            ))
        }
    }

    fn require_ready_sequence(&self) -> Result<u64, ProtocolError> {
        match self.state {
            AgentOutputCursorState::Ready(sequence) => Ok(sequence),
            AgentOutputCursorState::Pending { .. } => Err(ProtocolError::AuthorizationFailed(
                "a progress frame remains unacknowledged",
            )),
            AgentOutputCursorState::Exhausted => Err(ProtocolError::ResourceExhausted(
                "the output sequence exceeds the durable counter limit",
            )),
        }
    }
}

/// Progress cursor of one index run (#2041), the toolkit counterpart of
/// [`AgentExecutionOutputCursor`].
///
/// It owns a copy of the claim's fence and handoff watermark so the run can
/// keep borrowing its execution while it publishes. It can only mint
/// nonterminal `NodeEvent` frames for the exact `index.ingest.v1` command it
/// was bound to; the terminal still comes from the claim's unique output
/// authority, at the sequence [`Self::terminal_sequence`] returns. Like the
/// agent cursor it never advances speculatively: the sequence moves only on
/// the exact ACK of the pending frame.
pub(crate) struct ToolkitOutputCursor {
    command_binding: [u8; 32],
    fence: ExecutionFenceV1,
    claim_handoff_watermark: u64,
    state: AgentOutputCursorState,
}

impl LeaseMonitoredAgentExecution {
    /// Bind a progress cursor to this claim for one index command.
    ///
    /// # Errors
    ///
    /// The command is not this claim's, or is not an index run (every other
    /// direct toolkit command keeps a terminal-only stream), or the handoff
    /// watermark leaves no sequence.
    pub(crate) fn toolkit_progress_cursor(
        &self,
        verified: &VerifiedToolkitExecuteReadCommand,
    ) -> Result<ToolkitOutputCursor, ProtocolError> {
        if verified.kind() != super::command::ToolkitCommandKind::IndexIngest {
            return Err(ProtocolError::AuthorizationFailed(
                "only an index run publishes progress",
            ));
        }
        if !self.claim.matches_verified_command(verified) {
            return Err(ProtocolError::AuthorizationFailed(
                "the progress cursor does not match its command",
            ));
        }
        Ok(ToolkitOutputCursor {
            command_binding: self.claim.command_binding,
            fence: self.claim.fence.clone(),
            claim_handoff_watermark: self.claim.claim_handoff_watermark,
            state: AgentOutputCursorState::Ready(next_output_sequence(
                self.claim.claim_handoff_watermark,
            )?),
        })
    }
}

impl ToolkitOutputCursor {
    /// Bind one `NodeEvent` at the next sequence (`watermark + 1`, then each
    /// acknowledged frame's successor).
    pub(crate) fn bind_progress(
        &mut self,
        verified: &VerifiedToolkitExecuteReadCommand,
        event: NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<ClaimBoundAgentProgress, ProtocolError> {
        self.require_command(verified)?;
        let sequence = self.require_ready_sequence()?;
        let frame = build_execution_node_event_output_frame(
            verified,
            &self.fence,
            event,
            sequence,
            occurred_at_unix_millis,
            self.claim_handoff_watermark,
        )?;
        self.state = AgentOutputCursorState::Pending {
            sequence,
            frame_sha256: progress_frame_sha256(&frame),
        };
        Ok(ClaimBoundAgentProgress { frame })
    }

    /// Consume one exact ACK while distinguishing durable sequence exhaustion.
    pub(crate) fn commit_progress_durable(
        &mut self,
        acknowledged: DurablyAckedProgress,
    ) -> Result<AgentProgressCommit, ProtocolError> {
        let (acknowledged_sequence, acknowledged_sha256) = acknowledged.into_binding();
        let AgentOutputCursorState::Pending {
            sequence,
            frame_sha256,
        } = &self.state
        else {
            return Err(ProtocolError::AuthorizationFailed(
                "the output cursor has no pending progress frame",
            ));
        };
        if acknowledged_sequence != *sequence
            || !bool::from(acknowledged_sha256.ct_eq(frame_sha256))
        {
            return Err(ProtocolError::AuthorizationFailed(
                "the progress ACK does not cover the exact pending frame",
            ));
        }
        match next_output_sequence(acknowledged_sequence) {
            Ok(next) => {
                self.state = AgentOutputCursorState::Ready(next);
                Ok(AgentProgressCommit::Advanced)
            }
            Err(error) => {
                self.state = AgentOutputCursorState::Exhausted;
                Ok(AgentProgressCommit::Exhausted(error))
            }
        }
    }

    /// Consume Main's exact rejection of the pending frame into the sequence
    /// the terminal takes in its place. The proof must cover the cursor's sole
    /// pending frame. The terminal is the run's real outcome; Main's decision
    /// is applied when it is replayed.
    pub(crate) fn bind_rejected_progress(
        &mut self,
        verified: &VerifiedToolkitExecuteReadCommand,
        rejected: FrameBoundProgressRejection,
    ) -> Result<u64, ProtocolError> {
        self.require_command(verified)?;
        let (rejected_sequence, rejected_sha256, _winner) = rejected.into_binding();
        let AgentOutputCursorState::Pending {
            sequence,
            frame_sha256,
        } = &self.state
        else {
            return Err(ProtocolError::AuthorizationFailed(
                "the output cursor has no rejected progress frame",
            ));
        };
        if rejected_sequence != *sequence || !bool::from(rejected_sha256.ct_eq(frame_sha256)) {
            return Err(ProtocolError::AuthorizationFailed(
                "the progress rejection does not cover the exact pending frame",
            ));
        }
        Ok(rejected_sequence)
    }

    /// The sequence the terminal takes. Only a cursor with no unacknowledged
    /// frame has one: a pending frame may or may not be durable in Main, so
    /// the terminal is never written over it or after it from here (the
    /// redelivered command's recovery claim settles it from Main's watermark).
    ///
    /// # Errors
    ///
    /// A progress frame remains unacknowledged, or the counter is exhausted.
    pub(crate) fn terminal_sequence(&self) -> Result<u64, ProtocolError> {
        self.require_ready_sequence()
    }

    fn require_command(
        &self,
        verified: &VerifiedToolkitExecuteReadCommand,
    ) -> Result<(), ProtocolError> {
        let binding = verified_command_binding(verified);
        if verified.kind() == super::command::ToolkitCommandKind::IndexIngest
            && bool::from(self.command_binding.ct_eq(&binding))
        {
            Ok(())
        } else {
            Err(ProtocolError::AuthorizationFailed(
                "the progress cursor does not match its command",
            ))
        }
    }

    fn require_ready_sequence(&self) -> Result<u64, ProtocolError> {
        match self.state {
            AgentOutputCursorState::Ready(sequence) => Ok(sequence),
            AgentOutputCursorState::Pending { .. } => Err(ProtocolError::AuthorizationFailed(
                "a progress frame remains unacknowledged",
            )),
            AgentOutputCursorState::Exhausted => Err(ProtocolError::ResourceExhausted(
                "the output sequence exceeds the durable counter limit",
            )),
        }
    }
}

fn verified_command_binding(verified: &impl VerifiedExecutionCommand) -> [u8; 32] {
    let value = digest::digest(&digest::SHA256, verified.exact_signed_envelope());
    let mut binding = [0_u8; 32];
    binding.copy_from_slice(value.as_ref());
    binding
}

fn next_output_sequence(current: u64) -> Result<u64, ProtocolError> {
    current
        .checked_add(1)
        .filter(|value| i64::try_from(*value).is_ok())
        .ok_or(ProtocolError::ResourceExhausted(
            "the output sequence exceeds the durable counter limit",
        ))
}

#[cfg(test)]
pub(crate) fn test_agent_output_authority(
    claim: AcceptedAgentClaim,
) -> AgentExecutionOutputAuthority {
    AgentExecutionOutputAuthority { claim }
}

#[cfg(test)]
pub(crate) fn test_agent_output_authority_with_handoff(
    mut claim: AcceptedAgentClaim,
    claim_handoff_watermark: u64,
) -> AgentExecutionOutputAuthority {
    claim.claim_handoff_watermark = claim_handoff_watermark;
    AgentExecutionOutputAuthority { claim }
}

/// A lease-monitored execution of `execution_id` carrying `reference` as its
/// command's security context reference (ADR-0039, #1115).
#[cfg(test)]
pub(crate) fn test_governed_lease_monitored_execution(
    execution_id: &str,
    reference: Option<SecurityContextReference>,
) -> LeaseMonitoredAgentExecution {
    let mut execution = test_lease_monitored_input_execution(1, [1; 32]);
    execution.claim.identity.execution_id = execution_id.to_owned();
    execution.claim.governed.reference = reference;
    execution
}

#[cfg(test)]
pub(crate) fn test_lease_monitored_input_execution(
    expected_source_length: u64,
    expected_source_sha256: [u8; 32],
) -> LeaseMonitoredAgentExecution {
    let content = ScopedContentReferenceV1 {
        content_id: "settings id".to_owned(),
        immutable_version: "v/1".to_owned(),
        media_type: AGENT_INPUT_MEDIA_TYPE.to_owned(),
        byte_length: expected_source_length,
        digest: Some(DigestV1 {
            algorithm: DigestAlgorithmV1::Sha256 as i32,
            value: expected_source_sha256.to_vec(),
        }),
        classification: "project".to_owned(),
        required_grant_audience: INPUT_GRANT_AUDIENCE.to_owned(),
    };
    LeaseMonitoredAgentExecution {
        claim: AcceptedAgentClaim {
            identity: ExecutionIdentityV1 {
                execution_id: "execution-one".to_owned(),
                generation: 2,
                ..ExecutionIdentityV1::default()
            },
            command_binding: [0_u8; 32],
            fence: ExecutionFenceV1 {
                fence_token: vec![b'f'; 32],
                ..ExecutionFenceV1::default()
            },
            lease_expires_at_unix_millis: 1_700_000_060_000,
            claim_started_at_unix_micros: 1_700_000_000_123_456,
            claim_id: "claim-1".to_owned(),
            claim_handoff_watermark: 0,
            input_bundle_ref: ExecutionInputBundleReferenceV1::default(),
            input_bundle: ExecutionInputBundleV1::default(),
            arguments_entry: None,
            vector_token: None,
            toolkit_typed_refusals: false,
            server_capabilities: super::capabilities::NegotiatedCapabilities::default(),
            paused_writer: None,
            governed: GovernedContext::default(),
            delegation: elitea_agent_runtime::delegation::DelegationPolicy::default(),
            request_entry: ExecutionInputEntryV1 {
                entry_id: "agent-request".to_owned(),
                immutable_version: "v/1".to_owned(),
                semantic_role: AGENT_EXECUTION_REQUEST_ROLE.to_owned(),
                content: Some(content),
            },
        },
    }
}

#[cfg(test)]
pub(crate) fn test_runtime_context_authority() -> ClaimBoundRuntimeContextAuthority {
    ClaimBoundRuntimeContextAuthority {
        sandbox: None,
        execution_id: "execution-one".to_owned(),
        generation: 2,
        claim_id: "claim-1".to_owned(),
        fence_token: Zeroizing::new(vec![b'f'; 32]),
        resource_project_id: "00000000-0000-0000-0000-000000000017".to_owned(),
        vector_token: None,
        index_removal: Box::new(IndexRemovalBinding::fixture()),
        governed_context_digest: None,
        // The composition fixtures attach children whose toolkits their
        // parents do not hold, and nest deeper than the default depth: they
        // run with narrowing reported, at the highest depth. Enforcement is
        // tested under explicit policies (`with_delegation_policy_for_test`)
        // and scopes (ADR-0044 decision 3).
        delegation: std::sync::Arc::new(
            elitea_agent_runtime::delegation::DelegationPolicy::new(
                elitea_agent_runtime::delegation::MAX_MAX_DEPTH,
                elitea_agent_runtime::delegation::NarrowingMode::Report,
                [],
            )
            .expect("the fixture delegation policy"),
        ),
        output_attachments: crate::agents::result::OutputAttachmentCollector::new(),
        attachment_contents: crate::agents::result::AttachmentContentCollector::new(),
    }
}

#[cfg(test)]
pub(crate) fn test_session_authority() -> ClaimBoundSessionAuthority {
    test_session_authority_for("execution-one", 3)
}

#[cfg(test)]
pub(crate) fn test_session_authority_for(
    execution_id: &str,
    generation: u64,
) -> ClaimBoundSessionAuthority {
    ClaimBoundSessionAuthority {
        tenant_id: "tenant-1".to_owned(),
        resource_project_id: "00000000-0000-0000-0000-000000000017".to_owned(),
        projection_project_id: "00000000-0000-0000-0000-000000000009".to_owned(),
        execution_id: execution_id.to_owned(),
        generation,
        claim_id: "claim-1".to_owned(),
        claim_attempt: 1,
        lease_epoch: 1,
        claim_started_at_unix_micros: 1_700_000_000_123_456,
        workload_session_id: "workload-session-1".to_owned(),
        producer_id: "worker-1".to_owned(),
        fence_token: Zeroizing::new(vec![b'f'; 32]),
        paused_writer: None,
    }
}

/// The session authority of a later execution's own claim on the same session, as a new Worker
/// process presents it for the next turn: its own claim id and fence and a strictly later claim
/// start.
#[cfg(test)]
pub(crate) fn test_session_authority_for_claim(
    execution_id: &str,
    generation: u64,
    claim_ordinal: u8,
) -> ClaimBoundSessionAuthority {
    ClaimBoundSessionAuthority {
        claim_id: format!("claim-{claim_ordinal}"),
        claim_started_at_unix_micros: 1_700_000_000_123_456 + i64::from(claim_ordinal) * 1_000_000,
        fence_token: Zeroizing::new(vec![claim_ordinal; 32]),
        ..test_session_authority_for(execution_id, generation)
    }
}

/// The session authority of a reclaim of the same execution after a Worker
/// died: a later claim attempt, lease epoch and claim start, its own fence.
#[cfg(test)]
pub(crate) fn test_session_authority_for_reclaim(
    execution_id: &str,
    generation: u64,
    attempt: u8,
) -> ClaimBoundSessionAuthority {
    ClaimBoundSessionAuthority {
        claim_attempt: u64::from(attempt),
        lease_epoch: u64::from(attempt),
        ..test_session_authority_for_claim(execution_id, generation, attempt)
    }
}

#[cfg(test)]
pub(crate) fn test_lease_starting_execution(
    lease_expires_at_unix_millis: i64,
) -> LeaseStartingAgentExecution {
    let mut execution = test_lease_monitored_input_execution(1, [0x61; 32]);
    execution.claim.lease_expires_at_unix_millis = lease_expires_at_unix_millis;
    let lease = ClaimLeaseHandle {
        identity: execution.claim.identity.clone(),
        fence: execution.claim.fence.clone(),
        claim_id: execution.claim.claim_id.clone(),
        lease_expires_at_unix_millis,
        renewal_sequence: 0,
    };
    LeaseStartingAgentExecution {
        claim: execution.claim,
        lease,
    }
}

#[cfg(test)]
pub(crate) fn test_model_checkpoint_inspection(
    lease_expires_at_unix_millis: i64,
) -> ModelCheckpointInspection {
    let mut execution = test_lease_monitored_input_execution(1, [0x61; 32]);
    execution.claim.lease_expires_at_unix_millis = lease_expires_at_unix_millis;
    ModelCheckpointInspection {
        claim: execution.claim,
    }
}

#[cfg(test)]
pub(crate) fn test_terminal_claim_recovery(
    lease_expires_at_unix_millis: i64,
) -> AcceptedTerminalClaimRecovery {
    let mut execution = test_lease_monitored_input_execution(1, [0x61; 32]);
    execution.claim.lease_expires_at_unix_millis = lease_expires_at_unix_millis;
    execution.claim.into_terminal_recovery()
}

/// Recovery-only state proving `BeginExecution` reported prior possible work.
pub struct BeginExecutionRecovery {
    _claim: AcceptedAgentClaim,
}

/// Unique exact-fence lease state. It is neither cloneable nor formattable.
pub struct ClaimLeaseHandle {
    identity: ExecutionIdentityV1,
    fence: ExecutionFenceV1,
    claim_id: String,
    lease_expires_at_unix_millis: i64,
    renewal_sequence: u64,
}

impl ClaimLeaseHandle {
    #[must_use]
    pub const fn lease_expires_at_unix_millis(&self) -> i64 {
        self.lease_expires_at_unix_millis
    }

    fn next_renewal_request(&mut self) -> Result<RenewLeaseRequestV1, ControlSemanticError> {
        let sequence = self
            .renewal_sequence
            .checked_add(1)
            .filter(|value| i64::try_from(*value).is_ok())
            .ok_or(ControlSemanticError::ResourceExhausted(
                "the lease renewal sequence exceeds the durable counter limit",
            ))?;
        self.renewal_sequence = sequence;
        renewal_request(&self.identity, &self.fence, &self.claim_id, sequence)
    }

    fn observe_request(&self) -> ObserveDesiredStateRequestV1 {
        ObserveDesiredStateRequestV1 {
            identity: Some(self.identity.clone()),
            fence: Some(self.fence.clone()),
        }
    }

    /// The mint request of this claim for `audience`: built under the lease
    /// actor, sent from a separate task (the actor never awaits a mint).
    pub(crate) fn delegation_request(&self, audience: String) -> MintDelegationAssertionRequestV1 {
        MintDelegationAssertionRequestV1 {
            identity: Some(self.identity.clone()),
            fence: Some(self.fence.clone()),
            audience,
        }
    }

    /// Request one atomic steering claim and acknowledgement step.
    fn steering_request(
        &self,
        acknowledged: Vec<String>,
        acknowledge_only: bool,
        target_call_id: Option<&str>,
    ) -> ClaimSteeringMessagesRequestV1 {
        ClaimSteeringMessagesRequestV1 {
            identity: Some(self.identity.clone()),
            fence: Some(self.fence.clone()),
            acknowledged_steering_ids: acknowledged,
            acknowledge_only,
            target_call_id: target_call_id.unwrap_or_default().to_owned(),
        }
    }

    pub(crate) fn commit_renewal(&mut self, observation: LeaseObservation) {
        self.lease_expires_at_unix_millis = observation.lease_expires_at_unix_millis;
    }
}

pub(crate) const MAX_STEERING_TARGET_CALL_ID_BYTES: usize = 128;

pub(crate) fn valid_target_call_id(id: &str) -> bool {
    !id.is_empty()
        && id.len() <= MAX_STEERING_TARGET_CALL_ID_BYTES
        && id.bytes().all(|byte| {
            byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'.' | b':' | b'+' | b'=' | b'-')
        })
}

pub enum BeginAgentExecution {
    Preparing(PreparingAgentExecution),
    AlreadyStarted(BeginExecutionRecovery),
}

/// The only value that permits one native ADK submission.
///
/// It is deliberately opaque and non-cloneable. The invocation coordinator
/// must consume the enclosing execution-layer authorized run at the actual
/// runner submission boundary; the permit is never exposed independently.
#[allow(dead_code)] // Constructed by the next owned invocation coordinator.
pub(crate) struct InvocationSubmissionPermit {
    _sealed: (),
}

/// Complete prepared payload bound to the accepted claim before authorization.
///
/// The constructor is crate-private so only the preparation coordinator can
/// bind a validated request, verified command, delivery, reservation, and
/// supervised lease to the claim that produced them.
#[allow(dead_code)] // Consumed by the next owned invocation coordinator.
pub(crate) struct InvocationAuthorizationCandidate<T> {
    execution: LeaseMonitoredAgentExecution,
    payload: T,
}

impl LeaseMonitoredAgentExecution {
    #[allow(dead_code)] // Called only by the sealed preparation handoff for now.
    pub(crate) fn bind_invocation<T>(self, payload: T) -> InvocationAuthorizationCandidate<T> {
        InvocationAuthorizationCandidate {
            execution: self,
            payload,
        }
    }
}

/// Opaque claim ownership retained only long enough to close an authorization
/// attempt whose transport outcome is unknown.
///
/// It grants neither output nor submission access and deliberately exposes no
/// raw claim/fence fields to the execution coordinator.
pub(crate) struct InvocationAuthorizationNoAckAuthority {
    _claim: AcceptedAgentClaim,
}

/// Canonical terminal cause when Main answered the authorization attempt but
/// did not grant fresh invocation authority.
#[derive(Clone, Debug)]
pub enum InvocationAuthorizationTerminalCause {
    AlreadyAuthorized,
    Rejected(AgentControlError),
}

impl InvocationAuthorizationTerminalCause {
    /// Stable low-cardinality category for logs and terminal mapping.
    #[must_use]
    pub const fn code(&self) -> &'static str {
        match self {
            Self::AlreadyAuthorized => "invocation_authorization.already_authorized",
            Self::Rejected(_) => "invocation_authorization.rejected",
        }
    }

    /// Convert only registered, data-free authorization outcomes into their
    /// canonical runtime terminal category.
    #[must_use]
    pub const fn runtime_failure_kind(&self) -> RuntimeFailureKind {
        match self {
            Self::AlreadyAuthorized => RuntimeFailureKind::Internal,
            Self::Rejected(error) => authorization_failure_kind(error),
        }
    }
}

impl fmt::Display for InvocationAuthorizationTerminalCause {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::AlreadyAuthorized => formatter.write_str(
                "the invocation may already have crossed the durable authorization boundary",
            ),
            Self::Rejected(error) => write!(formatter, "invocation authorization failed: {error}"),
        }
    }
}

impl std::error::Error for InvocationAuthorizationTerminalCause {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Rejected(error) => Some(error),
            Self::AlreadyAuthorized => None,
        }
    }
}

const fn authorization_failure_kind(error: &AgentControlError) -> RuntimeFailureKind {
    match error {
        AgentControlError::Transport(_) => RuntimeFailureKind::DependencyUnavailable,
        AgentControlError::Semantic(error) => match error {
            ControlSemanticError::InvalidInput(_) => RuntimeFailureKind::InvalidInput,
            ControlSemanticError::ResourceExhausted(_) => RuntimeFailureKind::ResourceExhausted,
            ControlSemanticError::IncompatibleVersion(_) => RuntimeFailureKind::IncompatibleVersion,
            ControlSemanticError::AuthorizationFailed(_) => RuntimeFailureKind::AuthorizationFailed,
            ControlSemanticError::UnsupportedCapability(_) => {
                RuntimeFailureKind::UnsupportedCapability
            }
            ControlSemanticError::DependencyUnavailable(_) => {
                RuntimeFailureKind::DependencyUnavailable
            }
            ControlSemanticError::Cancelled(_) => RuntimeFailureKind::Cancelled,
            ControlSemanticError::DeadlineExceeded(_) => RuntimeFailureKind::DeadlineExceeded,
            ControlSemanticError::Rejected(rejection) => match rejection.kind {
                RuntimeControlRejectionKind::UnsupportedCapability => {
                    RuntimeFailureKind::UnsupportedCapability
                }
                RuntimeControlRejectionKind::IncompatibleVersion => {
                    RuntimeFailureKind::IncompatibleVersion
                }
                RuntimeControlRejectionKind::InvalidInput => RuntimeFailureKind::InvalidInput,
                RuntimeControlRejectionKind::ResourceExhausted => {
                    RuntimeFailureKind::ResourceExhausted
                }
                RuntimeControlRejectionKind::DependencyUnavailable => {
                    RuntimeFailureKind::DependencyUnavailable
                }
                RuntimeControlRejectionKind::AuthorizationFailed => {
                    RuntimeFailureKind::AuthorizationFailed
                }
                RuntimeControlRejectionKind::Cancelled => RuntimeFailureKind::Cancelled,
                RuntimeControlRejectionKind::DeadlineExceeded => {
                    RuntimeFailureKind::DeadlineExceeded
                }
            },
        },
    }
}

/// Sealed payload conversion performed inside the authenticated authorization
/// operation.
///
/// An implementation must consume both the prepared payload and its exact
/// claim output authority into one terminal-only type. The control layer never
/// exposes a generic tuple/map operation that could separate or cross-swap
/// those values.
pub(crate) trait InvocationAuthorizationPayload: Sized {
    type Authorized;
    type Terminal;
    type Unknown;

    fn into_authorized(
        self,
        permit: InvocationSubmissionPermit,
        output: AgentExecutionOutputAuthority,
        runtime_context: ClaimBoundRuntimeContextAuthority,
        session: ClaimBoundSessionAuthority,
    ) -> Self::Authorized;

    fn into_authorization_terminal(
        self,
        output: AgentExecutionOutputAuthority,
        cause: InvocationAuthorizationTerminalCause,
    ) -> Self::Terminal;

    fn into_authorization_unknown(
        self,
        authority: InvocationAuthorizationNoAckAuthority,
        error: AgentControlError,
    ) -> Self::Unknown;
}

/// Exhaustive result of the final durable fence before native ADK execution.
///
/// The operation itself is the authority-minting boundary: raw protobuf
/// responses cannot construct any of these opaque values.
#[allow(dead_code)] // Exhausted by the next owned invocation coordinator.
pub(crate) enum InvocationAuthorizationDecision<T: InvocationAuthorizationPayload> {
    AuthorizedNow(Box<T::Authorized>),
    AlreadyAuthorized(Box<T::Terminal>),
    Rejected(Box<T::Terminal>),
    Unknown(Box<T::Unknown>),
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum DesiredExecutionState {
    Running,
    Cancelled,
    Draining,
    Suspended,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct LeaseObservation {
    pub lease_expires_at_unix_millis: i64,
    pub desired_state: DesiredExecutionState,
    /// ADR-0034: the execution is a cloud turn whose thread the desktop is
    /// taking back; the turn wraps up gracefully (desired state stays
    /// RUNNING).
    pub workspace_wrap_up: bool,
}

/// Opaque, outcome-bound settlement receipt.
pub struct SettlementReceipt {
    receipt_id: String,
    outcome: ExecutionOutcomeV1,
    retirement: CommandRetirementBinding,
}

impl SettlementReceipt {
    #[must_use]
    pub fn receipt_id(&self) -> &str {
        &self.receipt_id
    }

    #[must_use]
    pub const fn outcome(&self) -> ExecutionOutcomeV1 {
        self.outcome
    }
}

struct CommandRetirementBinding {
    identity: ExecutionIdentityV1,
    stable_delivery_id: String,
    exact_signed_envelope: Box<[u8]>,
}

/// Consuming proof that one exact agent command reached a durable terminal
/// state and may cross the command retirement boundary.
pub enum AgentCommandRetirementAuthority {
    TerminalRedelivery(TerminalCommandAck),
    RecoveredSettlement(RecoveredSettlement),
    PreparedSettlement(SettlementReceipt),
}

impl From<TerminalCommandAck> for AgentCommandRetirementAuthority {
    fn from(value: TerminalCommandAck) -> Self {
        Self::TerminalRedelivery(value)
    }
}

impl From<RecoveredSettlement> for AgentCommandRetirementAuthority {
    fn from(value: RecoveredSettlement) -> Self {
        Self::RecoveredSettlement(value)
    }
}

impl From<SettlementReceipt> for AgentCommandRetirementAuthority {
    fn from(value: SettlementReceipt) -> Self {
        Self::PreparedSettlement(value)
    }
}

impl AgentCommandRetirementAuthority {
    pub(crate) fn into_binding(self) -> (ExecutionIdentityV1, String, Box<[u8]>) {
        let binding = match self {
            Self::TerminalRedelivery(value) => value.retirement,
            Self::RecoveredSettlement(value) => value.retirement,
            Self::PreparedSettlement(value) => value.retirement,
        };
        (
            binding.identity,
            binding.stable_delivery_id,
            binding.exact_signed_envelope,
        )
    }
}

/// Authenticated semantic control operations for one worker identity.
///
/// Raw protobuf responses never mint execution or retirement authority. The
/// client owns the one-attempt transport call and consumes typestate on the two
/// durable side-effect fences.
#[derive(Clone)]
pub struct AgentControlClient<R> {
    control: ControlGrpcClient<R>,
    workload_session_id: String,
    producer_id: String,
    /// `ELITEA_WORKER_GOVERNED_CONTEXT`: fresh claims say this worker
    /// fetches and verifies a governed command's security context.
    governed_security_context: bool,
    /// `ELITEA_WORKER_EGRESS_PROXY` (issue 2989): every claim advertises
    /// [`super::capabilities::CAP_WORKER_EGRESS_PROXY`], and the route of an
    /// accepted receipt is bound to the command's egress.
    worker_egress_proxy: bool,
    /// Domain-named server capabilities that must be present on accepted claim
    /// receipts; missing capabilities fail closed with `UnsupportedCapability`.
    required_server_capabilities: Vec<String>,
    /// Where each execution's egress ledger lives (#1490); the process's
    /// registry outside tests.
    egress: Arc<super::egress::EgressRegistry>,
    /// Where each execution's step records wait to be reported (ADR-0042,
    /// #1499); the process's registry outside tests.
    steps: Arc<super::run_steps::RunStepRegistry>,
    /// Where each execution's sub-agents wait to be reported (#1614); the
    /// process's registry outside tests.
    ephemeral_agents: Arc<super::ephemeral_agents::EphemeralAgentRegistry>,
}

impl AgentControlClient<TonicControlRpc> {
    /// Compose semantic control over a caller-verified mTLS channel.
    ///
    /// # Errors
    ///
    /// Returns a stable configuration error for invalid identity or deadline.
    pub fn from_channel(
        channel: Channel,
        config: ControlGrpcConfig,
    ) -> Result<Self, AgentControlError> {
        Self::new(TonicControlRpc::new(channel), config)
    }
}

impl<R> AgentControlClient<R> {
    /// Bind one injected transport to an immutable worker identity.
    ///
    /// # Errors
    ///
    /// Returns a stable configuration error for invalid identity or deadline.
    pub fn new(rpc: R, config: ControlGrpcConfig) -> Result<Self, AgentControlError> {
        let workload_session_id = config.workload_session_id.clone();
        let producer_id = config.producer_id.clone();
        let control = ControlGrpcClient::new(rpc, config)?;
        Ok(Self {
            control,
            workload_session_id,
            producer_id,
            governed_security_context: false,
            worker_egress_proxy: false,
            required_server_capabilities: Vec::new(),
            egress: super::egress::EgressRegistry::global(),
            steps: super::run_steps::RunStepRegistry::global(),
            ephemeral_agents: super::ephemeral_agents::EphemeralAgentRegistry::global(),
        })
    }

    /// Test-only: read execution sub-agent ledgers from `registry`.
    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_ephemeral_agent_registry(
        mut self,
        registry: Arc<super::ephemeral_agents::EphemeralAgentRegistry>,
    ) -> Self {
        self.ephemeral_agents = registry;
        self
    }

    /// Test-only: read execution egress ledgers from `registry`.
    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_egress_registry(
        mut self,
        registry: Arc<super::egress::EgressRegistry>,
    ) -> Self {
        self.egress = registry;
        self
    }

    /// Test-only: keep execution step records in `registry`.
    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_run_step_registry(
        mut self,
        registry: Arc<super::run_steps::RunStepRegistry>,
    ) -> Self {
        self.steps = registry;
        self
    }

    /// The execution generation's sub-agent ledger, when its run binds
    /// sub-agents (#1823: the live lane).
    #[must_use]
    pub(crate) fn ephemeral_agent_ledger(
        &self,
        execution_id: &str,
        generation: u64,
    ) -> Option<Arc<super::ephemeral_agents::EphemeralAgentLedger>> {
        self.ephemeral_agents.existing(execution_id, generation)
    }

    /// The step recorder of one command (ADR-0042, #1499): the same instance
    /// for every path of the command, created on first use.
    #[must_use]
    pub(crate) fn run_steps(
        &self,
        execution_id: &str,
        generation: u64,
        command_id: &str,
    ) -> Arc<super::run_steps::RunStepRecorder> {
        self.steps.recorder(&super::run_steps::command_identity(
            execution_id,
            generation,
            command_id,
        ))
    }

    /// Start step recording for an attempt that takes over a run another
    /// claim began (settlement recovery, model-checkpoint or node recovery;
    /// ADR-0042, #1499). When this process recorded no step for the command,
    /// the earlier attempt ran elsewhere (or this worker restarted), so its
    /// unreported steps may be gone: an `error` step `steps_possibly_lost`
    /// opens the recovered attempt and makes the gap explicit. "Held" means
    /// this process recorded a step for the command, not that a recorder
    /// exists (authorization binds the claim, creating one). The claim is
    /// bound so early reports go under it.
    pub(crate) fn begin_recovered_run_steps(
        &self,
        identity: &ExecutionIdentityV1,
        fence: &ExecutionFenceV1,
        at_unix_ms: i64,
    ) {
        // Not mere recorder existence: binding the claim (on authorization)
        // creates one before this runs.
        let prior = self
            .steps
            .find(identity)
            .is_some_and(|recorder| recorder.has_recorded());
        self.steps.bind_claim(identity, fence);
        if prior {
            return;
        }
        let recorder = self.steps.recorder(identity);
        recorder.mark_resumed();
        recorder.record(
            super::run_steps::StepDraft::new(
                super::elitea::runtime::v1::RunStepKindV1::Error,
                STEPS_POSSIBLY_LOST,
                at_unix_ms,
            )
            .summary("reason", serde_json::Value::from("worker_restart")),
        );
    }

    /// Claim governed commands (ADR-0039, #1115): every fresh claim sets
    /// `governed_security_context_v1`. Off, the claim is the legacy one.
    #[must_use]
    pub const fn with_governed_security_context(mut self, enabled: bool) -> Self {
        self.governed_security_context = enabled;
        self
    }

    /// Route public toolkit traffic through the egress proxy each claim
    /// receipt names (issue 2989, `worker.networkPolicy.mode: proxy`).
    #[must_use]
    pub const fn with_worker_egress_proxy(mut self, enabled: bool) -> Self {
        self.worker_egress_proxy = enabled;
        self
    }

    /// Whether fresh claims opt into the governed security context.
    #[must_use]
    pub const fn governed_security_context(&self) -> bool {
        self.governed_security_context
    }

    /// Require that Main advertises each named server capability on accepted
    /// claims. Missing capabilities fail closed with
    /// [`ControlSemanticError::UnsupportedCapability`].
    ///
    /// # Errors
    ///
    /// Returns [`ControlSemanticError::InvalidInput`] if `required` violates
    /// capability list bounds, syntax, or uniqueness.
    pub fn with_required_server_capabilities(
        mut self,
        required: &[String],
    ) -> Result<Self, ControlSemanticError> {
        let parsed = super::capabilities::NegotiatedCapabilities::parse(required)?;
        self.required_server_capabilities = parsed.as_slice().to_vec();
        Ok(self)
    }

    pub(super) fn check_required_server_capabilities(
        &self,
        claim: &AcceptedAgentClaim,
    ) -> Result<(), ControlSemanticError> {
        claim
            .server_capabilities()
            .require(&self.required_server_capabilities)
    }

    fn check_required_server_capabilities_for_decision(
        &self,
        decision: &AgentClaimDecision,
    ) -> Result<(), ControlSemanticError> {
        if let AgentClaimDecision::Accepted(claim) = decision {
            self.check_required_server_capabilities(claim)?;
        }
        Ok(())
    }

    /// A fresh claim request with this worker's governed opt-in. The node
    /// recovery and checkpoint inspection claims never set it, because they
    /// do not fetch the context; the delivery router therefore sends every
    /// governed command to the fresh claim, even with recovery enabled.
    fn fresh_claim_request(
        &self,
        verified: &impl VerifiedExecutionCommand,
    ) -> Result<ClaimCommandRequestV1, ControlSemanticError> {
        let mut request =
            build_claim_request(verified, &self.workload_session_id, &self.producer_id)?;
        request.governed_security_context_v1 = self.governed_security_context;
        super::capabilities::sync_worker_capabilities(&mut request);
        Ok(request)
    }

    /// A fresh agent claim: the governed opt-in and the per-interrupt fan-out
    /// decisions opt-in (`build_agent_claim_request`), so Main may grant it a
    /// `fanout_wake` continuation. Toolkit claims never run a wake.
    fn fresh_agent_claim_request(
        &self,
        verified: &VerifiedAgentCommand,
    ) -> Result<ClaimCommandRequestV1, ControlSemanticError> {
        let mut request =
            build_agent_claim_request(verified, &self.workload_session_id, &self.producer_id)?;
        request.governed_security_context_v1 = self.governed_security_context;
        super::capabilities::sync_worker_capabilities(&mut request);
        Ok(request)
    }
}

impl<R: ControlRpc> AgentControlClient<R> {
    /// Send a `ClaimCommand` request carrying both legacy boolean opt-ins and
    /// `worker_capabilities`. If an older Main that predates field 22 rejects
    /// the unknown field via `StrictProtoCodec` (`UnknownFieldRejected`) or a
    /// pre-claim `PROTOCOL_VIOLATION`, retry once without `worker_capabilities`
    /// while keeping every legacy boolean intact. Ambiguous transport failures
    /// (`Unavailable`, `DeadlineExceeded`, generic `Internal`) never retry.
    pub(super) async fn send_claim_command(
        &self,
        command: &super::elitea::runtime::v1::WorkerCommandV1,
        mut request: ClaimCommandRequestV1,
    ) -> Result<ClaimCommandResponseV1, AgentControlError> {
        if self.worker_egress_proxy {
            request
                .worker_capabilities
                .push(super::capabilities::CAP_WORKER_EGRESS_PROXY.to_owned());
        }
        let response = self.send_claim_request(request).await?;
        if self.worker_egress_proxy {
            self.bind_egress_proxy(command, &response).await?;
        }
        Ok(response)
    }

    /// Bind the receipt's egress proxy route (issue 2989) to the command's
    /// egress before any code of the claim runs. A receipt without a route
    /// binds none: an older Main, or a policy that admits no public host. In
    /// proxy mode the network policy then refuses every public connection,
    /// so nothing is sent around the proxy.
    async fn bind_egress_proxy(
        &self,
        command: &super::elitea::runtime::v1::WorkerCommandV1,
        response: &ClaimCommandResponseV1,
    ) -> Result<(), AgentControlError> {
        let Some(receipt) = response.receipt.as_ref() else {
            return Ok(());
        };
        // Only a receipt that grants execution carries a route (Main mints
        // it there alone). Any other receipt (a duplicate delivery of a
        // command already running here, a retirement) leaves the running
        // claim's route untouched.
        if ![
            ClaimDispositionV1::Accepted as i32,
            ClaimDispositionV1::RecoverAgentModelCheckpoint as i32,
            ClaimDispositionV1::RecoverNodeVisit as i32,
        ]
        .contains(&receipt.disposition)
        {
            return Ok(());
        }
        // Main re-issues the token on lease renewal when it says so on the
        // receipt (issue 3507); only then does a renewal name its expiry.
        let renewable = receipt
            .server_capabilities
            .iter()
            .any(|capability| capability == super::capabilities::CAP_WORKER_EGRESS_PROXY_RENEWAL);
        let route = match receipt.egress_proxy.as_ref() {
            Some(route) => {
                let bound = super::egress_proxy::route_from_receipt(route).await?;
                Some(Arc::new(if renewable { bound.renewable() } else { bound }))
            }
            None => None,
        };
        self.egress.run_egress(command).bind_proxy(route);
        Ok(())
    }

    /// [`Self::send_claim_command`] on the wire, with the fallback for an
    /// older Main.
    async fn send_claim_request(
        &self,
        request: ClaimCommandRequestV1,
    ) -> Result<ClaimCommandResponseV1, AgentControlError> {
        let has_worker_caps = !request.worker_capabilities.is_empty();
        let fallback_request = if has_worker_caps {
            let mut legacy = request.clone();
            legacy.worker_capabilities.clear();
            Some(legacy)
        } else {
            None
        };
        match self.control.claim_command(request).await {
            Ok(response) => {
                let unknown_field_rejection = response.receipt.is_none()
                    && response.rejection.as_ref().is_some_and(|rejection| {
                        rejection.code == RuntimeErrorCodeV1::ProtocolViolation as i32
                    });
                if unknown_field_rejection && let Some(legacy_request) = fallback_request {
                    return self
                        .control
                        .claim_command(legacy_request)
                        .await
                        .map_err(Into::into);
                }
                Ok(response)
            }
            Err(error @ ControlGrpcError::UnknownFieldRejected(_)) => {
                if let Some(legacy_request) = fallback_request {
                    return self
                        .control
                        .claim_command(legacy_request)
                        .await
                        .map_err(Into::into);
                }
                Err(error.into())
            }
            Err(error) => Err(error.into()),
        }
    }

    /// Claim and validate one exact fresh agent command.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, runtime rejection, or claim-binding failure.
    pub async fn claim_agent(
        &self,
        verified: &VerifiedAgentCommand,
        now_unix_millis: i64,
    ) -> Result<AcceptedAgentClaim, AgentControlError> {
        let request = self.fresh_agent_claim_request(verified)?;
        let response = self.send_claim_command(verified.command(), request).await?;
        let claim = parse_accepted_agent_claim(
            verified,
            response,
            &self.workload_session_id,
            &self.producer_id,
            now_unix_millis,
        )?;
        self.check_required_server_capabilities(&claim)?;
        Ok(claim)
    }

    /// Claim one agent delivery and retain every restart disposition as a
    /// closed, authority-specific type.
    ///
    /// Unlike [`Self::claim_agent`], this is the delivery-orchestration entry
    /// point: recovery receipts are not collapsed into fresh-claim failures.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, runtime rejection, identity, fence, or
    /// disposition-shape failure.
    pub async fn claim_agent_delivery(
        &self,
        verified: &VerifiedAgentCommand,
        now_unix_millis: i64,
    ) -> Result<AgentClaimDecision, AgentControlError> {
        let request = self.fresh_agent_claim_request(verified)?;
        let response = self.send_claim_command(verified.command(), request).await?;
        let decision = parse_agent_claim_decision(
            verified,
            response,
            &self.workload_session_id,
            &self.producer_id,
            now_unix_millis,
        )?;
        self.check_required_server_capabilities_for_decision(&decision)?;
        Ok(decision)
    }

    /// Claim one direct read-only toolkit delivery through the same durable
    /// claim and recovery state machine used by native agent commands.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, runtime rejection, identity, fence, or
    /// disposition-shape failure.
    pub async fn claim_toolkit_execute_read_delivery(
        &self,
        verified: &VerifiedToolkitExecuteReadCommand,
        now_unix_millis: i64,
    ) -> Result<AgentClaimDecision, AgentControlError> {
        let request = self.fresh_claim_request(verified)?;
        let response = self.send_claim_command(verified.command(), request).await?;
        let decision = parse_claim_decision(
            verified,
            response,
            &self.workload_session_id,
            &self.producer_id,
            now_unix_millis,
        )?;
        self.check_required_server_capabilities_for_decision(&decision)?;
        Ok(decision)
    }

    /// Cross the restart-safe `BeginExecution` fence, consuming the fresh claim.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, runtime rejection, or response-shape failure.
    pub async fn begin_agent_execution(
        &self,
        claim: AcceptedAgentClaim,
    ) -> Result<BeginAgentExecution, AgentControlError> {
        let response = self
            .control
            .begin_execution(claim.begin_execution_request())
            .await?;
        match parse_begin_execution_response(&response)? {
            BeginExecutionDecision::StartedNow => {
                Ok(BeginAgentExecution::Preparing(PreparingAgentExecution {
                    claim,
                }))
            }
            BeginExecutionDecision::AlreadyStarted => Ok(BeginAgentExecution::AlreadyStarted(
                BeginExecutionRecovery { _claim: claim },
            )),
        }
    }

    /// Cross the final invocation fence exactly once.
    ///
    /// The owned execution state prevents replaying one response to mint more
    /// permits. Only `AUTHORIZED_NOW` produces an opaque submission/output
    /// pair. Authenticated semantic failures retain terminal output authority;
    /// transport uncertainty retains neither terminal nor submission access.
    #[allow(dead_code)] // Called by the next owned invocation coordinator.
    pub(crate) async fn authorize_agent_invocation<T>(
        &self,
        candidate: InvocationAuthorizationCandidate<T>,
    ) -> InvocationAuthorizationDecision<T>
    where
        T: InvocationAuthorizationPayload,
    {
        let InvocationAuthorizationCandidate { execution, payload } = candidate;
        let request = execution.claim.authorize_invocation_request();
        let response = self.control.authorize_invocation(request).await;
        let claim = execution.claim;
        let response = match response {
            Ok(response) => response,
            Err(error) => {
                return InvocationAuthorizationDecision::Unknown(Box::new(
                    payload.into_authorization_unknown(
                        InvocationAuthorizationNoAckAuthority { _claim: claim },
                        error.into(),
                    ),
                ));
            }
        };
        match parse_authorize_invocation_response(&response) {
            Ok(AuthorizeInvocationDecision::AuthorizedNow) => {
                // Early step reports (ADR-0042, #1499) go under this claim.
                self.steps.bind_claim(&claim.identity, &claim.fence);
                let runtime_context = ClaimBoundRuntimeContextAuthority::from_claim(&claim);
                let session = ClaimBoundSessionAuthority::from_claim(&claim);
                InvocationAuthorizationDecision::AuthorizedNow(Box::new(payload.into_authorized(
                    InvocationSubmissionPermit { _sealed: () },
                    AgentExecutionOutputAuthority { claim },
                    runtime_context,
                    session,
                )))
            }
            Ok(AuthorizeInvocationDecision::AlreadyAuthorized) => {
                InvocationAuthorizationDecision::AlreadyAuthorized(Box::new(
                    payload.into_authorization_terminal(
                        AgentExecutionOutputAuthority { claim },
                        InvocationAuthorizationTerminalCause::AlreadyAuthorized,
                    ),
                ))
            }
            Err(error) => InvocationAuthorizationDecision::Rejected(Box::new(
                payload.into_authorization_terminal(
                    AgentExecutionOutputAuthority { claim },
                    InvocationAuthorizationTerminalCause::Rejected(error.into()),
                ),
            )),
        }
    }

    /// Renew one unchanged accepted claim with an internally generated key.
    ///
    /// This operation deliberately does not commit the returned expiry to the
    /// lease handle. The lease supervisor must first observe desired state and
    /// validate the post-RPC safety margin, then call the crate-private commit
    /// boundary. This prevents a slow observation from making a nominally
    /// successful renewal unsafe.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, runtime rejection, or lease validation error.
    pub(crate) async fn renew_lease(
        &self,
        lease: &mut ClaimLeaseHandle,
    ) -> Result<LeaseObservation, AgentControlError> {
        let mut request = lease.next_renewal_request()?;
        if self.worker_egress_proxy
            && let Some(expiry) = self.egress.renewable_proxy_expiry(&lease.identity)
        {
            request.egress_proxy_expires_at_unix_millis = expiry;
        }
        let response = self.send_renewal_request(request).await?;
        let observation =
            parse_renew_lease_response(&response, lease.lease_expires_at_unix_millis)?;
        if observation.desired_state == DesiredExecutionState::Running
            && let Some(route) = response.egress_proxy.as_ref()
        {
            self.swap_egress_proxy_token(&lease.identity, route);
        }
        Ok(observation)
    }

    /// Send one renewal. A Main replica that predates field 16 (a rolling
    /// upgrade where a newer replica took the claim) refuses it as an
    /// unknown field before it renews anything; the renewal is then sent
    /// once more without it, with the same idempotency key, as a claim
    /// falls back for `worker_capabilities`.
    async fn send_renewal_request(
        &self,
        request: RenewLeaseRequestV1,
    ) -> Result<RenewLeaseResponseV1, AgentControlError> {
        let fallback_request =
            (request.egress_proxy_expires_at_unix_millis != 0).then(|| RenewLeaseRequestV1 {
                egress_proxy_expires_at_unix_millis: 0,
                ..request.clone()
            });
        match self.control.renew_lease(request).await {
            Ok(response) => {
                let unknown_field_rejection =
                    response.rejection.as_ref().is_some_and(|rejection| {
                        rejection.code == RuntimeErrorCodeV1::ProtocolViolation as i32
                    });
                if unknown_field_rejection && let Some(legacy_request) = fallback_request {
                    return self
                        .control
                        .renew_lease(legacy_request)
                        .await
                        .map_err(Into::into);
                }
                Ok(response)
            }
            Err(error @ ControlGrpcError::UnknownFieldRejected(_)) => match fallback_request {
                Some(legacy_request) => self
                    .control
                    .renew_lease(legacy_request)
                    .await
                    .map_err(Into::into),
                None => Err(error.into()),
            },
            Err(error) => Err(error.into()),
        }
    }

    /// Swap the token a lease renewal re-issued (issue 3507) into the
    /// claim's bound route. The proxy address resolved at the claim is kept;
    /// the renewal's URL is only checked for shape. A malformed token keeps
    /// the route the claim holds and never fails the renewal: the lease
    /// matters more than the token, and the next renewal asks again.
    fn swap_egress_proxy_token(
        &self,
        identity: &ExecutionIdentityV1,
        route: &super::elitea::runtime::v1::WorkerEgressProxyV1,
    ) {
        let well_formed = crate::workspace_run::context::proxy_host_port(&route.proxy_url)
            .is_some()
            && self
                .egress
                .renew_proxy_token(identity, route.token.clone(), route.expires_at_unix_millis)
                .is_ok();
        if !well_formed {
            tracing::warn!(
                execution_id = %identity.execution_id,
                "the egress proxy token re-issued on lease renewal is malformed; keeping the claim's token"
            );
        }
    }

    /// Observe the server-owned desired state for one unchanged accepted claim.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, runtime rejection, or response-shape failure.
    pub(crate) async fn observe_lease(
        &self,
        lease: &ClaimLeaseHandle,
    ) -> Result<DesiredExecutionState, AgentControlError> {
        let response = self
            .control
            .observe_desired_state(lease.observe_request())
            .await?;
        parse_observe_desired_state_response(&response).map_err(Into::into)
    }

    /// Acknowledge the steering messages that persisted checkpoints hold,
    /// then (unless `acknowledge_only`) take the messages queued against the
    /// running turn of one unchanged accepted claim, as `(id, text)` in queue
    /// order. Main records the taken ones as claimed by this lease epoch. The
    /// reply also holds the rows that this or an older epoch claimed and that
    /// are not acknowledged; the caller ignores the ids that it already holds.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, runtime rejection, or response-shape failure.
    pub(crate) async fn claim_steering(
        &self,
        lease: &ClaimLeaseHandle,
        acknowledged: Vec<String>,
        acknowledge_only: bool,
        target_call_id: Option<&str>,
    ) -> Result<Vec<(String, String)>, AgentControlError> {
        if let Some(call_id) = target_call_id
            && !valid_target_call_id(call_id)
        {
            return Err(ControlSemanticError::InvalidInput(
                "the steering request carries an invalid target call id",
            )
            .into());
        }
        let response = self
            .control
            .claim_steering_messages(lease.steering_request(
                acknowledged,
                acknowledge_only,
                target_call_id,
            ))
            .await?;
        parse_claim_steering_response(response, target_call_id).map_err(Into::into)
    }

    /// Mint one delegation assertion (ADR-0044 decision 4) for `audience`
    /// under one unchanged accepted claim.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, runtime rejection, or response-shape failure.
    pub(crate) async fn mint_delegation_assertion(
        &self,
        request: MintDelegationAssertionRequestV1,
    ) -> Result<elitea_agent_runtime::remote_assertion::MintedAssertion, AgentControlError> {
        let response = self.control.mint_delegation_assertion(request).await?;
        parse_mint_delegation_assertion_response(response).map_err(Into::into)
    }

    /// Prepare settlement only from a consumed, durably acknowledged terminal proof.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, runtime rejection, or receipt-binding failure.
    pub async fn prepare_agent_settlement(
        &self,
        terminal: DurablyAckedTerminal,
    ) -> Result<SettlementReceipt, AgentControlError> {
        let (identity, fence, proposal, stable_delivery_id, exact_signed_envelope) =
            terminal.into_settlement_parts();
        let retirement = CommandRetirementBinding {
            identity: identity.clone(),
            stable_delivery_id,
            exact_signed_envelope,
        };
        let expected_outcome =
            ExecutionOutcomeV1::try_from(proposal.requested_outcome).map_err(|_| {
                ControlSemanticError::InvalidInput("the settlement outcome is malformed")
            })?;
        if !terminal_outcome(expected_outcome) {
            return Err(
                ControlSemanticError::InvalidInput("the settlement outcome is malformed").into(),
            );
        }
        self.report_run_steps(&identity, &fence, true).await;
        self.report_egress_summary(&identity, &fence).await;
        self.report_ephemeral_agents(&identity, &fence).await;
        let settled_identity = identity.clone();
        let proposal_bytes = proposal.encode_to_vec();
        let proposal_digest = digest::digest(&digest::SHA256, &proposal_bytes);
        let request = PrepareSettlementRequestV1 {
            identity: Some(identity),
            fence: Some(fence),
            idempotency_key: proposal.prepare_idempotency_key.clone(),
            proposal: Some(proposal),
            proposal_digest: Some(DigestV1 {
                algorithm: DigestAlgorithmV1::Sha256 as i32,
                value: proposal_digest.as_ref().to_vec(),
            }),
        };
        let response = self.control.prepare_settlement(request).await?;
        let receipt = parse_prepare_settlement_response(response, expected_outcome, retirement)?;
        self.egress.forget(&settled_identity);
        self.steps.forget(&settled_identity);
        self.ephemeral_agents.forget(&settled_identity);
        Ok(receipt)
    }

    /// Report the buffered step records early, under the live claim, once a
    /// full batch (64 steps) waits or the oldest step is older than 2 s.
    /// Nothing happens before the claim is bound; the settlement report then
    /// sends everything. Each batch gets ONE attempt (bounded by the RPC
    /// deadline): a failure keeps the steps buffered and opens a backoff
    /// window, so a slow or unavailable Main never holds the run longer.
    pub(crate) async fn flush_run_steps_early(&self, recorder: &super::run_steps::RunStepRecorder) {
        if !recorder.should_flush_early() {
            return;
        }
        let Some((identity, fence)) = recorder.claim() else {
            return;
        };
        self.send_run_steps(recorder, &identity, &fence, false)
            .await;
    }

    /// Report every buffered step record of the execution (ADR-0042, #1499)
    /// under the live claim. With `settle`, everything is sent before
    /// `PrepareSettlement`; a batch that still fails after the retries is
    /// dropped (logged and counted). Never fails the run.
    async fn report_run_steps(
        &self,
        identity: &ExecutionIdentityV1,
        fence: &ExecutionFenceV1,
        settle: bool,
    ) {
        let Some(recorder) = self.steps.find(identity) else {
            return;
        };
        self.send_run_steps(&recorder, identity, fence, settle)
            .await;
    }

    async fn send_run_steps(
        &self,
        recorder: &super::run_steps::RunStepRecorder,
        identity: &ExecutionIdentityV1,
        fence: &ExecutionFenceV1,
        settle: bool,
    ) {
        let _order = recorder.lock_sending().await;
        loop {
            if !settle && !recorder.should_flush_early() {
                return;
            }
            let batch = recorder.next_batch();
            if batch.is_empty() {
                return;
            }
            let count = batch.len();
            let attempts = if settle { RUN_STEPS_REPORT_ATTEMPTS } else { 1 };
            match self
                .report_run_step_batch(identity, fence, batch, attempts)
                .await
            {
                RunStepReport::Delivered => recorder.acknowledge(count),
                RunStepReport::Refused(reason) => {
                    // A stale fence or a Main without the RPC refuses every
                    // later batch too: drop them all now.
                    recorder.drop_pending(reason);
                    return;
                }
                RunStepReport::Exhausted => {
                    if settle {
                        recorder.drop_pending("retries_exhausted");
                    } else {
                        recorder.note_early_failure();
                    }
                    return;
                }
            }
        }
    }

    /// One batch, retried with bounded backoff on transport errors and
    /// retryable rejections.
    async fn report_run_step_batch(
        &self,
        identity: &ExecutionIdentityV1,
        fence: &ExecutionFenceV1,
        steps: Vec<super::elitea::runtime::v1::RunStepV1>,
        attempts: u32,
    ) -> RunStepReport {
        let mut backoff = RUN_STEPS_RETRY_BACKOFF;
        for attempt in 1..=attempts {
            if attempt > 1 {
                tokio::time::sleep(backoff).await;
                backoff = backoff.saturating_mul(2);
            }
            let request = ReportRunStepsRequestV1 {
                identity: Some(identity.clone()),
                fence: Some(fence.clone()),
                steps: steps.clone(),
            };
            let failure = match self.control.report_run_steps(request).await {
                Ok(response) => match response.rejection {
                    None => return RunStepReport::Delivered,
                    Some(rejection) if rejection.retryable => {
                        RuntimeErrorCodeV1::try_from(rejection.code)
                            .map_or("UNKNOWN", |code| code.as_str_name())
                    }
                    Some(rejection) => {
                        let failures = super::run_steps::count_report_failure();
                        tracing::warn!(
                            event = "worker_run_steps_rejected",
                            execution_id = %identity.execution_id,
                            generation = identity.generation,
                            code = RuntimeErrorCodeV1::try_from(rejection.code)
                                .map_or("UNKNOWN", |code| code.as_str_name()),
                            report_failures_total = failures,
                            "Main refused the execution's step records; the run continues"
                        );
                        return RunStepReport::Refused("rejected");
                    }
                },
                Err(crate::transport::ControlGrpcError::Unavailable(_)) => "UNAVAILABLE",
                Err(error) => {
                    let failures = super::run_steps::count_report_failure();
                    tracing::warn!(
                        event = "worker_run_steps_unsupported",
                        execution_id = %identity.execution_id,
                        generation = identity.generation,
                        error = %error,
                        report_failures_total = failures,
                        "the execution's step records cannot be reported; the run continues"
                    );
                    return RunStepReport::Refused("unsupported");
                }
            };
            let failures = super::run_steps::count_report_failure();
            tracing::warn!(
                event = "worker_run_steps_report_failed",
                execution_id = %identity.execution_id,
                generation = identity.generation,
                attempt,
                code = failure,
                report_failures_total = failures,
                "the execution's step records were not accepted; retrying"
            );
        }
        RunStepReport::Exhausted
    }

    /// Report the execution's egress summary (#1490) under the live claim,
    /// before `PrepareSettlement`. Best effort: nothing is sent when nothing
    /// was reached or refused, and a failure is logged, never returned.
    async fn report_egress_summary(
        &self,
        identity: &ExecutionIdentityV1,
        fence: &ExecutionFenceV1,
    ) {
        let Some(summary) = self.egress.summary_for_settlement(identity) else {
            return;
        };
        let request = egress_summary_request(identity, fence, &summary);
        match self.control.report_egress_summary(request).await {
            Ok(response) if response.rejection.is_none() => {}
            Ok(_) => tracing::warn!(
                event = "worker_egress_summary_rejected",
                "Main rejected the execution's egress summary; settlement continues"
            ),
            Err(error) => tracing::warn!(
                event = "worker_egress_summary_failed",
                error = ?error,
                "the execution's egress summary could not be reported; settlement continues"
            ),
        }
    }

    /// Report the sub-agents the execution started (#1614) under the live
    /// claim, before `PrepareSettlement`. Best effort: nothing is sent when
    /// it started none, and a failure is logged, never returned.
    async fn report_ephemeral_agents(
        &self,
        identity: &ExecutionIdentityV1,
        fence: &ExecutionFenceV1,
    ) {
        let agents = self
            .ephemeral_agents
            .snapshot_for_settlement(identity, super::run_steps::now_unix_ms());
        if agents.is_empty() {
            return;
        }
        let request = ReportEphemeralAgentsRequestV1 {
            identity: Some(identity.clone()),
            fence: Some(fence.clone()),
            agents,
        };
        match self.control.report_ephemeral_agents(request).await {
            Ok(response) if response.rejection.is_none() => {}
            Ok(_) => tracing::warn!(
                event = "worker_ephemeral_agents_rejected",
                execution_id = %identity.execution_id,
                "Main rejected the execution's sub-agent report; settlement continues"
            ),
            Err(error) => tracing::warn!(
                event = "worker_ephemeral_agents_failed",
                execution_id = %identity.execution_id,
                error = ?error,
                "the execution's sub-agent report could not be reported; settlement continues"
            ),
        }
    }

    /// Replay the exact state-owner proposal after a terminal ACK crash.
    ///
    /// The recovery value is consumed, so decoded protobufs or replayed parser
    /// calls cannot independently mint settlement authority.
    ///
    /// # Errors
    ///
    /// Returns a typed transport, rejection, or outcome-binding failure.
    pub async fn prepare_recovered_agent_settlement(
        &self,
        recovery: Box<RecoverTerminalAck>,
    ) -> Result<SettlementReceipt, AgentControlError> {
        let expected_outcome = ExecutionOutcomeV1::try_from(recovery.proposal.requested_outcome)
            .map_err(|_| {
                ControlSemanticError::InvalidInput("the settlement recovery outcome is malformed")
            })?;
        self.begin_recovered_run_steps(
            &recovery.identity,
            &recovery.fence,
            super::run_steps::now_unix_ms(),
        );
        self.report_run_steps(&recovery.identity, &recovery.fence, true)
            .await;
        self.report_egress_summary(&recovery.identity, &recovery.fence)
            .await;
        self.report_ephemeral_agents(&recovery.identity, &recovery.fence)
            .await;
        let settled_identity = recovery.identity.clone();
        let request = PrepareSettlementRequestV1 {
            identity: Some(recovery.identity),
            fence: Some(recovery.fence),
            proposal: Some(recovery.proposal),
            proposal_digest: Some(recovery.proposal_digest),
            idempotency_key: recovery.idempotency_key,
        };
        let response = self.control.prepare_settlement(request).await?;
        let receipt =
            parse_prepare_settlement_response(response, expected_outcome, recovery.retirement)?;
        self.egress.forget(&settled_identity);
        self.steps.forget(&settled_identity);
        self.ephemeral_agents.forget(&settled_identity);
        Ok(receipt)
    }
}

/// The step that marks a recovered attempt's possible gap (ADR-0042).
pub(crate) const STEPS_POSSIBLY_LOST: &str = "steps_possibly_lost";

/// Attempts per step batch, and the first backoff (doubled each retry).
const RUN_STEPS_REPORT_ATTEMPTS: u32 = 4;
#[cfg(not(test))]
const RUN_STEPS_RETRY_BACKOFF: std::time::Duration = std::time::Duration::from_millis(250);
#[cfg(test)]
const RUN_STEPS_RETRY_BACKOFF: std::time::Duration = std::time::Duration::from_millis(1);

/// How one step batch ended.
enum RunStepReport {
    Delivered,
    /// Final for this claim: every buffered step is dropped.
    Refused(&'static str),
    /// Retries ran out; at settlement the steps are dropped, earlier they
    /// wait for the next report.
    Exhausted,
}

/// One execution's egress summary as `ReportEgressSummary` carries it: each
/// list already bounded to 256 hosts by the ledger.
fn egress_summary_request(
    identity: &ExecutionIdentityV1,
    fence: &ExecutionFenceV1,
    summary: &elitea_agent_runtime::egress::EgressSummary,
) -> ReportEgressSummaryRequestV1 {
    let count = |count: u64| i64::try_from(count).unwrap_or(i64::MAX);
    ReportEgressSummaryRequestV1 {
        identity: Some(identity.clone()),
        fence: Some(fence.clone()),
        hosts_reached: summary
            .reached
            .iter()
            .map(|host| EgressHostReachedV1 {
                host: host.host.clone(),
                port: u32::from(host.port),
                connections: count(host.count),
                bytes_up: 0,
                bytes_down: 0,
            })
            .collect(),
        hosts_refused: summary
            .refused
            .iter()
            .map(|host| EgressHostRefusedV1 {
                host: host.host.clone(),
                port: u32::from(host.port),
                reason: host.reason.to_owned(),
                count: count(host.count),
            })
            .collect(),
        other_hosts: count(summary.other_hosts),
    }
}

#[cfg(test)]
pub(crate) fn test_accepted_agent_claim(
    verified: &impl VerifiedExecutionCommand,
    response: ClaimCommandResponseV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
) -> Result<AcceptedAgentClaim, ControlSemanticError> {
    parse_accepted_agent_claim(
        verified,
        response,
        workload_session_id,
        producer_id,
        now_unix_millis,
    )
}

/// Bind the exact authenticated envelope to one claim request.
///
/// # Errors
///
/// Returns a bounded semantic error for an invalid transport identity.
pub fn build_agent_claim_request(
    verified: &VerifiedAgentCommand,
    workload_session_id: &str,
    producer_id: &str,
) -> Result<ClaimCommandRequestV1, ControlSemanticError> {
    let mut request = build_claim_request(verified, workload_session_id, producer_id)?;
    // This Worker implements the per-interrupt fan-out decision contract
    // (fanout-interrupt-decisions-v1.md v1.1 §8.1), so Main may grant it a
    // fanout_wake continuation. Recovery claims clear it again: Main reads the
    // opt-in on ordinary claims only.
    request.fanout_interrupt_decisions = true;
    // FU-250: this Worker applies a fan-out `authorize` only with its
    // credential (the card's server bound, its Main-resolved token required),
    // so Main may grant it a wake that carries mcp_token_references. It is a
    // capability, not a recovery mode: recovery claims keep it, so a reclaim
    // of such a wake is never refused for lack of it.
    request.fanout_delegated_credentials = true;
    // ADR-0050 decision 9b2 (#1610): this Worker runs an input carrying
    // `meta.idle_compaction_v1` as one cached summary call, never as a fresh
    // turn with an empty question, so Main may grant it an idle compaction
    // job. A capability, not a recovery mode: recovery claims keep it.
    request.idle_compaction = true;
    super::capabilities::sync_worker_capabilities(&mut request);
    Ok(request)
}

fn build_claim_request(
    verified: &impl VerifiedExecutionCommand,
    workload_session_id: &str,
    producer_id: &str,
) -> Result<ClaimCommandRequestV1, ControlSemanticError> {
    if !valid_control_identity(workload_session_id) || !valid_control_identity(producer_id) {
        return Err(ControlSemanticError::InvalidInput(
            "the control workload identity is malformed",
        ));
    }
    Ok(ClaimCommandRequestV1 {
        agent_model_checkpoint_recovery: false,
        node_recovery: false,
        // Agent claims opt in (`build_agent_claim_request`); toolkit claims never run a wake.
        fanout_interrupt_decisions: false,
        // Agent claims opt in (`build_agent_claim_request`).
        fanout_delegated_credentials: false,
        // Agent claims opt in (`build_agent_claim_request`).
        idle_compaction: false,
        // Legacy by default; AgentControlClient::fresh_claim_request sets it
        // for a worker that serves the governed security context (#1115).
        governed_security_context_v1: false,
        worker_capabilities: Vec::new(),
        workload_session_id: workload_session_id.to_owned(),
        producer_id: producer_id.to_owned(),
        signed_command: Some(verified.signed().clone()),
    })
}

fn parse_agent_claim_decision(
    verified: &VerifiedAgentCommand,
    response: ClaimCommandResponseV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
) -> Result<AgentClaimDecision, ControlSemanticError> {
    parse_claim_decision(
        verified,
        response,
        workload_session_id,
        producer_id,
        now_unix_millis,
    )
}

fn parse_claim_decision(
    verified: &impl VerifiedExecutionCommand,
    response: ClaimCommandResponseV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
) -> Result<AgentClaimDecision, ControlSemanticError> {
    if now_unix_millis <= 0 {
        return Err(ControlSemanticError::InvalidInput(
            "the runtime clock is malformed",
        ));
    }
    let receipt = exclusive_claim_receipt(response)?;
    validate_claim_identity(verified, &receipt)?;
    let disposition = ClaimDispositionV1::try_from(receipt.disposition)
        .map_err(|_| ControlSemanticError::InvalidInput("the claim disposition is malformed"))?;
    validate_retirement_placement(disposition, &receipt)?;

    match disposition {
        ClaimDispositionV1::Accepted => parse_accepted_agent_claim(
            verified,
            ClaimCommandResponseV1 {
                receipt: Some(receipt),
                rejection: None,
            },
            workload_session_id,
            producer_id,
            now_unix_millis,
        )
        .map(|claim| AgentClaimDecision::Accepted(Box::new(claim))),
        ClaimDispositionV1::RecoverTerminalAck => parse_terminal_ack_recovery(
            verified,
            &receipt,
            workload_session_id,
            producer_id,
            now_unix_millis,
        )
        .map(|recovery| AgentClaimDecision::RecoverTerminalAck(Box::new(recovery))),
        ClaimDispositionV1::RecoverSettlement => parse_recovered_settlement(
            verified,
            &receipt,
            workload_session_id,
            producer_id,
            now_unix_millis,
        )
        .map(AgentClaimDecision::RecoverSettlement),
        ClaimDispositionV1::SettledAck => settled_ack_decision(
            verified,
            &receipt,
            workload_session_id,
            producer_id,
            now_unix_millis,
        ),
        ClaimDispositionV1::ObsoleteAck => obsolete_ack_decision(verified, &receipt),
        ClaimDispositionV1::ActiveLeaseNoack => parse_output_recovery(
            &receipt,
            workload_session_id,
            producer_id,
            now_unix_millis,
            AgentOutputRecoveryKind::ActiveLease,
        )
        .map(AgentClaimDecision::ActiveLeaseNoAck),
        ClaimDispositionV1::RetryLaterNoack => {
            validate_no_worker_authority(&receipt)?;
            desired_state(receipt.desired_state)?;
            Ok(AgentClaimDecision::RetryLaterNoAck(RetryLaterNoAck {
                _sealed: (),
            }))
        }
        ClaimDispositionV1::RetiredAck => retired_ack_decision(verified, &receipt),
        ClaimDispositionV1::RecoverRunningNoack => parse_output_recovery(
            &receipt,
            workload_session_id,
            producer_id,
            now_unix_millis,
            AgentOutputRecoveryKind::Running,
        )
        .map(AgentClaimDecision::RecoverRunningNoAck),
        ClaimDispositionV1::RecoverAmbiguousInvocationNoack => parse_output_recovery(
            &receipt,
            workload_session_id,
            producer_id,
            now_unix_millis,
            AgentOutputRecoveryKind::AmbiguousInvocation,
        )
        .map(AgentClaimDecision::RecoverAmbiguousInvocationNoAck),
        ClaimDispositionV1::Unspecified
        | ClaimDispositionV1::RecoverAgentModelCheckpoint
        | ClaimDispositionV1::RecoverNodeVisit => Err(ControlSemanticError::InvalidInput(
            "the claim disposition is malformed",
        )),
    }
}

fn settled_ack_decision(
    verified: &impl VerifiedExecutionCommand,
    receipt: &ClaimReceiptV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
) -> Result<AgentClaimDecision, ControlSemanticError> {
    validate_recovery_claim(
        receipt,
        workload_session_id,
        producer_id,
        now_unix_millis,
        false,
    )?;
    Ok(AgentClaimDecision::SettledAck(terminal_command_ack(
        verified,
        TerminalRedeliveryKind::Settled,
    )))
}

fn obsolete_ack_decision(
    verified: &impl VerifiedExecutionCommand,
    receipt: &ClaimReceiptV1,
) -> Result<AgentClaimDecision, ControlSemanticError> {
    validate_no_worker_authority(receipt)?;
    if receipt.desired_state != DesiredExecutionStateV1::Cancelled as i32 {
        return Err(ControlSemanticError::InvalidInput(
            "the obsolete claim desired state is malformed",
        ));
    }
    Ok(AgentClaimDecision::ObsoleteAck(terminal_command_ack(
        verified,
        TerminalRedeliveryKind::Obsolete,
    )))
}

fn retired_ack_decision(
    verified: &impl VerifiedExecutionCommand,
    receipt: &ClaimReceiptV1,
) -> Result<AgentClaimDecision, ControlSemanticError> {
    validate_no_worker_authority_except_retirement(receipt)?;
    desired_state(receipt.desired_state)?;
    validate_deadline_retirement(receipt.retirement.as_ref())?;
    Ok(AgentClaimDecision::RetiredAck(terminal_command_ack(
        verified,
        TerminalRedeliveryKind::Retired,
    )))
}

fn validate_retirement_placement(
    disposition: ClaimDispositionV1,
    receipt: &ClaimReceiptV1,
) -> Result<(), ControlSemanticError> {
    if disposition != ClaimDispositionV1::RetiredAck && receipt.retirement.is_some() {
        return Err(ControlSemanticError::InvalidInput(
            "the claim disposition contains unexpected retirement material",
        ));
    }
    Ok(())
}

fn validate_claim_identity(
    verified: &impl VerifiedExecutionCommand,
    receipt: &ClaimReceiptV1,
) -> Result<(), ControlSemanticError> {
    if receipt.identity.as_ref() != Some(&identity_from_command(verified)) {
        return Err(ControlSemanticError::AuthorizationFailed(
            "the claim receipt identity does not match its command",
        ));
    }
    Ok(())
}

fn validate_no_worker_authority(receipt: &ClaimReceiptV1) -> Result<(), ControlSemanticError> {
    if receipt.retirement.is_some() {
        return Err(ControlSemanticError::InvalidInput(
            "the no-authority claim contains retirement material",
        ));
    }
    validate_no_worker_authority_except_retirement(receipt)
}

fn validate_no_worker_authority_except_retirement(
    receipt: &ClaimReceiptV1,
) -> Result<(), ControlSemanticError> {
    if receipt.fence.is_some()
        || receipt.lease_expires_at_unix_millis != 0
        || receipt.input_bundle_ref.is_some()
        || receipt.input_bundle.is_some()
        || receipt.claim_handoff_watermark != 0
        || !receipt.claim_id.is_empty()
        || receipt.settlement_recovery.is_some()
        || receipt.claim_started_at_unix_micros != 0
        || !receipt.node_recovery_receipt_json.is_empty()
        || !receipt.server_capabilities.is_empty()
    {
        return Err(ControlSemanticError::InvalidInput(
            "the no-authority claim contains worker authority or business material",
        ));
    }
    Ok(())
}

fn validate_deadline_retirement(
    retirement: Option<&RuntimeErrorV1>,
) -> Result<(), ControlSemanticError> {
    if retirement.is_none_or(|value| {
        value.code != RuntimeErrorCodeV1::DeadlineExceeded as i32
            || value.safe_message != DEADLINE_RETIREMENT_SAFE_MESSAGE
            || !value.retryable
    }) {
        return Err(ControlSemanticError::InvalidInput(
            "the retired claim detail is malformed",
        ));
    }
    Ok(())
}

fn validate_recovery_claim(
    receipt: &ClaimReceiptV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
    allow_settlement_recovery: bool,
) -> Result<RecoveryClaimBinding, ControlSemanticError> {
    if receipt.input_bundle_ref.is_some()
        || receipt.input_bundle.is_some()
        || receipt.retirement.is_some()
        || (!allow_settlement_recovery && receipt.settlement_recovery.is_some())
        || receipt.claim_handoff_watermark > i64::MAX as u64
        || receipt.claim_started_at_unix_micros != 0
        || !receipt.node_recovery_receipt_json.is_empty()
        || !receipt.server_capabilities.is_empty()
    {
        return Err(ControlSemanticError::InvalidInput(
            "the recovery claim contains unexpected business material",
        ));
    }
    let fence = receipt
        .fence
        .as_ref()
        .ok_or(ControlSemanticError::AuthorizationFailed(
            "the claim fence is malformed or expired",
        ))?;
    validate_active_fence(
        fence,
        &receipt.claim_id,
        receipt.lease_expires_at_unix_millis,
        workload_session_id,
        producer_id,
        now_unix_millis,
    )?;
    Ok(RecoveryClaimBinding {
        identity: receipt
            .identity
            .clone()
            .ok_or(ControlSemanticError::AuthorizationFailed(
                "the claim receipt identity does not match its command",
            ))?,
        fence: fence.clone(),
        lease_expires_at_unix_millis: receipt.lease_expires_at_unix_millis,
        claim_id: receipt.claim_id.clone(),
        claim_handoff_watermark: receipt.claim_handoff_watermark,
        desired_state: desired_state(receipt.desired_state)?,
    })
}

fn parse_output_recovery(
    receipt: &ClaimReceiptV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
    kind: AgentOutputRecoveryKind,
) -> Result<AgentOutputRecovery, ControlSemanticError> {
    let binding = validate_recovery_claim(
        receipt,
        workload_session_id,
        producer_id,
        now_unix_millis,
        false,
    )?;
    if kind != AgentOutputRecoveryKind::ActiveLease
        && !matches!(
            binding.desired_state,
            DesiredExecutionState::Running | DesiredExecutionState::Cancelled
        )
    {
        return Err(ControlSemanticError::InvalidInput(
            "the running recovery desired state is malformed",
        ));
    }
    Ok(AgentOutputRecovery { kind, binding })
}

fn parse_terminal_ack_recovery(
    verified: &impl VerifiedExecutionCommand,
    receipt: &ClaimReceiptV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
) -> Result<RecoverTerminalAck, ControlSemanticError> {
    let binding = validate_recovery_claim(
        receipt,
        workload_session_id,
        producer_id,
        now_unix_millis,
        true,
    )?;
    let recovery =
        receipt
            .settlement_recovery
            .as_ref()
            .ok_or(ControlSemanticError::InvalidInput(
                "the terminal ACK recovery receipt is missing",
            ))?;
    let (proposal, proposal_digest, idempotency_key) =
        validate_terminal_recovery(verified, recovery)?;
    Ok(RecoverTerminalAck {
        identity: binding.identity,
        fence: binding.fence,
        proposal,
        proposal_digest,
        idempotency_key,
        retirement: command_retirement_binding(verified),
    })
}

fn validate_terminal_recovery(
    verified: &impl VerifiedExecutionCommand,
    recovery: &SettlementRecoveryV1,
) -> Result<(SettlementProposalV1, DigestV1, String), ControlSemanticError> {
    if !recovery.settlement_receipt_id.is_empty()
        || recovery.outcome != ExecutionOutcomeV1::Unspecified as i32
        || !bounded_text(&recovery.idempotency_key, MAX_CONTROL_IDENTITY_BYTES)
    {
        return Err(ControlSemanticError::InvalidInput(
            "the terminal ACK recovery receipt is malformed",
        ));
    }
    let proposal = recovery
        .proposal
        .as_ref()
        .ok_or(ControlSemanticError::InvalidInput(
            "the terminal ACK recovery receipt is malformed",
        ))?;
    let proposal_digest =
        recovery
            .proposal_digest
            .as_ref()
            .ok_or(ControlSemanticError::InvalidInput(
                "the terminal ACK recovery receipt is malformed",
            ))?;
    let outcome = ExecutionOutcomeV1::try_from(proposal.requested_outcome).map_err(|_| {
        ControlSemanticError::InvalidInput("the terminal ACK recovery proposal is malformed")
    })?;
    let command = verified.command();
    if !terminal_outcome(outcome)
        || proposal.terminal_sequence == 0
        || proposal.terminal_sequence > i64::MAX as u64
        || proposal.proposal_id != format!("{}:settlement", command.command_id)
        || proposal.terminal_logical_output_id != terminal_logical_output_id(command)
        || proposal.terminal_event_id
            != format!("{}:{}", command.command_id, proposal.terminal_sequence)
        || proposal.prepare_idempotency_key != format!("{}:prepare-settlement", command.command_id)
        || recovery.idempotency_key != proposal.prepare_idempotency_key
        || !valid_nonzero_sha256(proposal.terminal_payload_digest.as_ref())
        || !valid_nonzero_sha256(Some(proposal_digest))
    {
        return Err(ControlSemanticError::InvalidInput(
            "the terminal ACK recovery proposal is malformed",
        ));
    }
    let calculated = digest::digest(&digest::SHA256, &proposal.encode_to_vec());
    if calculated
        .as_ref()
        .ct_eq(&proposal_digest.value)
        .unwrap_u8()
        != 1
    {
        return Err(ControlSemanticError::AuthorizationFailed(
            "the terminal ACK recovery proposal digest is invalid",
        ));
    }
    Ok((
        proposal.clone(),
        proposal_digest.clone(),
        recovery.idempotency_key.clone(),
    ))
}

fn parse_recovered_settlement(
    verified: &impl VerifiedExecutionCommand,
    receipt: &ClaimReceiptV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
) -> Result<RecoveredSettlement, ControlSemanticError> {
    validate_recovery_claim(
        receipt,
        workload_session_id,
        producer_id,
        now_unix_millis,
        true,
    )?;
    let recovery =
        receipt
            .settlement_recovery
            .as_ref()
            .ok_or(ControlSemanticError::InvalidInput(
                "the prepared settlement recovery receipt is missing",
            ))?;
    let outcome = ExecutionOutcomeV1::try_from(recovery.outcome).map_err(|_| {
        ControlSemanticError::InvalidInput("the prepared settlement recovery receipt is malformed")
    })?;
    if recovery.proposal.is_some()
        || recovery.proposal_digest.is_some()
        || !recovery.idempotency_key.is_empty()
        || !bounded_text(&recovery.settlement_receipt_id, MAX_CONTROL_IDENTITY_BYTES)
        || !terminal_outcome(outcome)
    {
        return Err(ControlSemanticError::InvalidInput(
            "the prepared settlement recovery receipt is malformed",
        ));
    }
    Ok(RecoveredSettlement {
        receipt_id: recovery.settlement_receipt_id.clone(),
        outcome,
        retirement: command_retirement_binding(verified),
    })
}

/// Validate and seal a fresh `ACCEPTED` agent claim.
///
/// # Errors
///
/// Returns a typed runtime rejection or a bounded local semantic error. Other
/// claim dispositions belong to the recovery parser and are never coerced into
/// fresh execution authority.
fn parse_accepted_agent_claim(
    verified: &impl VerifiedExecutionCommand,
    response: ClaimCommandResponseV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
) -> Result<AcceptedAgentClaim, ControlSemanticError> {
    parse_input_claim_binding(
        verified,
        response,
        workload_session_id,
        producer_id,
        now_unix_millis,
        ClaimDispositionV1::Accepted,
    )
}

fn parse_input_claim_binding(
    verified: &impl VerifiedExecutionCommand,
    response: ClaimCommandResponseV1,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
    expected: ClaimDispositionV1,
) -> Result<AcceptedAgentClaim, ControlSemanticError> {
    if now_unix_millis <= 0 {
        return Err(ControlSemanticError::InvalidInput(
            "the runtime clock is malformed",
        ));
    }
    let receipt = exclusive_claim_receipt(response)?;
    if receipt.disposition != expected as i32 {
        return Err(ControlSemanticError::InvalidInput(
            "the claim disposition does not grant fresh execution authority",
        ));
    }
    if receipt.settlement_recovery.is_some() || receipt.retirement.is_some() {
        return Err(ControlSemanticError::InvalidInput(
            "the accepted claim contains recovery material",
        ));
    }
    let server_capabilities = super::capabilities::NegotiatedCapabilities::from_receipt(&receipt)?;
    let expected_identity = identity_from_command(verified);
    let identity = receipt.identity.ok_or(ControlSemanticError::InvalidInput(
        "the accepted claim identity is missing",
    ))?;
    if identity != expected_identity || identity.generation > i64::MAX as u64 {
        return Err(ControlSemanticError::AuthorizationFailed(
            "the claim receipt identity does not match its command",
        ));
    }
    let fence = receipt
        .fence
        .ok_or(ControlSemanticError::AuthorizationFailed(
            "the claim fence is malformed or expired",
        ))?;
    validate_active_fence(
        &fence,
        &receipt.claim_id,
        receipt.lease_expires_at_unix_millis,
        workload_session_id,
        producer_id,
        now_unix_millis,
    )?;
    validate_fresh_claim_started_at(
        receipt.claim_started_at_unix_micros,
        receipt.lease_expires_at_unix_millis,
    )?;
    if receipt.claim_handoff_watermark > i64::MAX as u64 {
        return Err(ControlSemanticError::ResourceExhausted(
            "the claim handoff watermark exceeds the durable counter limit",
        ));
    }
    validate_accepted_claim_desired_state(
        receipt.desired_state,
        &receipt.node_recovery_receipt_json,
        expected,
    )?;

    let expected_reference =
        verified
            .command()
            .input_bundle_ref
            .as_ref()
            .ok_or(ControlSemanticError::InvalidInput(
                "the command input reference is missing",
            ))?;
    let input_bundle_ref =
        receipt
            .input_bundle_ref
            .ok_or(ControlSemanticError::AuthorizationFailed(
                "the accepted claim changed the immutable input reference",
            ))?;
    if &input_bundle_ref != expected_reference {
        return Err(ControlSemanticError::AuthorizationFailed(
            "the accepted claim changed the immutable input reference",
        ));
    }
    let input_bundle = receipt
        .input_bundle
        .ok_or(ControlSemanticError::InvalidInput(
            "the accepted claim is missing its input manifest",
        ))?;
    validate_manifest_binding(&input_bundle_ref, &input_bundle)?;
    let (request_entry, arguments_entry) =
        validate_execution_request_entries(verified.command(), &input_bundle)?;

    Ok(AcceptedAgentClaim {
        identity,
        command_binding: verified_command_binding(verified),
        fence,
        lease_expires_at_unix_millis: receipt.lease_expires_at_unix_millis,
        claim_started_at_unix_micros: receipt.claim_started_at_unix_micros,
        claim_id: receipt.claim_id,
        claim_handoff_watermark: receipt.claim_handoff_watermark,
        input_bundle_ref,
        input_bundle,
        request_entry,
        arguments_entry,
        vector_token: VectorClaimToken::from_receipt(receipt.vector_token),
        toolkit_typed_refusals: server_capabilities
            .has(super::capabilities::CAP_TOOLKIT_TYPED_REFUSALS),
        server_capabilities,
        paused_writer: receipt.paused_writer,
        governed: governed_context(verified.command())?,
        delegation: delegation_policy(verified.command())?,
    })
}

fn validate_accepted_claim_desired_state(
    desired_state: i32,
    node_recovery_receipt_json: &[u8],
    expected: ClaimDispositionV1,
) -> Result<(), ControlSemanticError> {
    let recovery_node = expected == ClaimDispositionV1::RecoverNodeVisit;
    let desired_allowed = desired_state == DesiredExecutionStateV1::Running as i32
        || (recovery_node && desired_state == DesiredExecutionStateV1::Suspended as i32);
    if !desired_allowed || (!recovery_node && !node_recovery_receipt_json.is_empty()) {
        return Err(ControlSemanticError::AuthorizationFailed(
            "the accepted claim desired state is malformed",
        ));
    }
    Ok(())
}

/// The command's delegation policy (ADR-0044 decision 3), as claim state.
fn delegation_policy(
    command: &super::elitea::runtime::v1::WorkerCommandV1,
) -> Result<elitea_agent_runtime::delegation::DelegationPolicy, ControlSemanticError> {
    super::delegation::policy_from_command(command).map_err(|_| {
        ControlSemanticError::InvalidInput("the command delegation policy is malformed")
    })
}

/// The command's governed security context reference, as claim state.
fn governed_context(
    command: &super::elitea::runtime::v1::WorkerCommandV1,
) -> Result<GovernedContext, ControlSemanticError> {
    GovernedContext::from_command(command).map_err(|_| {
        ControlSemanticError::InvalidInput("the command security context reference is malformed")
    })
}

/// Interpret the durable begin-execution fence.
///
/// # Errors
///
/// Returns a typed runtime rejection or rejects ambiguous/malformed responses.
fn parse_begin_execution_response(
    response: &BeginExecutionResponseV1,
) -> Result<BeginExecutionDecision, ControlSemanticError> {
    if let Some(rejection) = response.rejection.as_ref() {
        if response.disposition != BeginExecutionDispositionV1::Unspecified as i32 {
            return Err(ControlSemanticError::InvalidInput(
                "the begin execution response is ambiguous",
            ));
        }
        return Err(runtime_rejection(rejection));
    }
    match BeginExecutionDispositionV1::try_from(response.disposition).ok() {
        Some(BeginExecutionDispositionV1::StartedNow) => Ok(BeginExecutionDecision::StartedNow),
        Some(BeginExecutionDispositionV1::AlreadyStarted) => {
            Ok(BeginExecutionDecision::AlreadyStarted)
        }
        _ => Err(ControlSemanticError::InvalidInput(
            "the begin execution disposition is malformed",
        )),
    }
}

/// Descriptive response value before the authenticated operation mints worker
/// authority.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
#[allow(dead_code)] // Parsed by the next owned invocation coordinator.
enum AuthorizeInvocationDecision {
    AuthorizedNow,
    AlreadyAuthorized,
}

/// Interpret the last durable fence before native ADK submission.
///
/// # Errors
///
/// Returns a typed runtime rejection or rejects ambiguous/malformed responses.
#[allow(dead_code)] // Parsed by the next owned invocation coordinator.
/// What Main decided about one `RemoveIndex` request (ADR-0030 I1).
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum IndexRemovalOutcome {
    /// The registry row is tombstoned; the vectors are deleted or left to
    /// Main's sweeper.
    Removed,
    /// No live index of that name and id in the claimed project's toolkit.
    NotFound,
    /// The run's principal may not delete this toolkit's indexes.
    Forbidden,
    /// The index's run is still active.
    ActiveRun,
    /// The run's conversation read personal memory: a shared index is not
    /// changed from it (worker unit M9).
    SharedWriteRefused,
}

/// The control-plane half of the `remove_index` tool: one `RemoveIndex`
/// call under the live claim. The indexing runtime holds it as a trait
/// object so the assemblers need not name the transport.
#[async_trait]
pub(crate) trait IndexRemovalControl: Send + Sync {
    /// Ask Main to delete the index the request names.
    ///
    /// # Errors
    ///
    /// A transport failure, or Main's rejection of the claim or the request.
    async fn remove_index(
        &self,
        request: RemoveIndexRequestV1,
    ) -> Result<IndexRemovalOutcome, AgentControlError>;
}

#[async_trait]
impl<R: ControlRpc> IndexRemovalControl for AgentControlClient<R> {
    async fn remove_index(
        &self,
        request: RemoveIndexRequestV1,
    ) -> Result<IndexRemovalOutcome, AgentControlError> {
        let response = self.control.remove_index(request).await?;
        parse_remove_index_response(&response).map_err(Into::into)
    }
}

fn parse_remove_index_response(
    response: &RemoveIndexResponseV1,
) -> Result<IndexRemovalOutcome, ControlSemanticError> {
    if let Some(rejection) = response.rejection.as_ref() {
        if response.disposition != RemoveIndexDispositionV1::Unspecified as i32 {
            return Err(ControlSemanticError::InvalidInput(
                "the index removal response is ambiguous",
            ));
        }
        return Err(runtime_rejection(rejection));
    }
    match RemoveIndexDispositionV1::try_from(response.disposition).ok() {
        Some(RemoveIndexDispositionV1::Removed) => Ok(IndexRemovalOutcome::Removed),
        Some(RemoveIndexDispositionV1::NotFound) => Ok(IndexRemovalOutcome::NotFound),
        Some(RemoveIndexDispositionV1::Forbidden) => Ok(IndexRemovalOutcome::Forbidden),
        Some(RemoveIndexDispositionV1::ActiveRun) => Ok(IndexRemovalOutcome::ActiveRun),
        Some(RemoveIndexDispositionV1::SharedWriteRefused) => {
            Ok(IndexRemovalOutcome::SharedWriteRefused)
        }
        _ => Err(ControlSemanticError::InvalidInput(
            "the index removal disposition is malformed",
        )),
    }
}

fn parse_authorize_invocation_response(
    response: &AuthorizeInvocationResponseV1,
) -> Result<AuthorizeInvocationDecision, ControlSemanticError> {
    if let Some(rejection) = response.rejection.as_ref() {
        if response.disposition != AuthorizeInvocationDispositionV1::Unspecified as i32 {
            return Err(ControlSemanticError::InvalidInput(
                "the invocation authorization response is ambiguous",
            ));
        }
        return Err(runtime_rejection(rejection));
    }
    match AuthorizeInvocationDispositionV1::try_from(response.disposition).ok() {
        Some(AuthorizeInvocationDispositionV1::AuthorizedNow) => {
            Ok(AuthorizeInvocationDecision::AuthorizedNow)
        }
        Some(AuthorizeInvocationDispositionV1::AlreadyAuthorized) => {
            Ok(AuthorizeInvocationDecision::AlreadyAuthorized)
        }
        _ => Err(ControlSemanticError::InvalidInput(
            "the invocation authorization disposition is malformed",
        )),
    }
}

/// Validate a renewed lease against the previous monotonic expiry.
///
/// # Errors
///
/// Returns a typed rejection, authorization failure for a shortened lease, or
/// invalid input for a malformed desired state. The delivery-level supervisor
/// owns the later clock and polling-margin validation.
fn parse_renew_lease_response(
    response: &RenewLeaseResponseV1,
    previous_expiry_unix_millis: i64,
) -> Result<LeaseObservation, ControlSemanticError> {
    if let Some(rejection) = response.rejection.as_ref() {
        if response.lease_expires_at_unix_millis != 0
            || response.desired_state != DesiredExecutionStateV1::Unspecified as i32
            || response.egress_proxy.is_some()
        {
            return Err(ControlSemanticError::InvalidInput(
                "the lease renewal response is ambiguous",
            ));
        }
        return Err(runtime_rejection(rejection));
    }
    if previous_expiry_unix_millis <= 0 {
        return Err(ControlSemanticError::InvalidInput(
            "the lease validation boundary is malformed",
        ));
    }
    if response.lease_expires_at_unix_millis < previous_expiry_unix_millis {
        return Err(ControlSemanticError::AuthorizationFailed(
            "the renewed claim lease moved backwards",
        ));
    }
    Ok(LeaseObservation {
        lease_expires_at_unix_millis: response.lease_expires_at_unix_millis,
        desired_state: desired_state(response.desired_state)?,
        workspace_wrap_up: response.workspace_wrap_up,
    })
}

/// Validate one server-owned desired-state observation.
///
/// # Errors
///
/// Returns a typed rejection or invalid input for an unknown state.
fn parse_observe_desired_state_response(
    response: &ObserveDesiredStateResponseV1,
) -> Result<DesiredExecutionState, ControlSemanticError> {
    if let Some(rejection) = response.rejection.as_ref() {
        if response.desired_state != DesiredExecutionStateV1::Unspecified as i32 {
            return Err(ControlSemanticError::InvalidInput(
                "the desired-state response is ambiguous",
            ));
        }
        return Err(runtime_rejection(rejection));
    }
    desired_state(response.desired_state)
}

/// Validate one steering claim: a rejection carries no messages, every
/// message has an id and a non-blank text, and its `target_call_id` matches
/// the requested target (empty for root, exact `call_id` for a subagent).
fn parse_claim_steering_response(
    response: ClaimSteeringMessagesResponseV1,
    target_call_id: Option<&str>,
) -> Result<Vec<(String, String)>, ControlSemanticError> {
    if let Some(rejection) = response.rejection.as_ref() {
        if !response.messages.is_empty() {
            return Err(ControlSemanticError::InvalidInput(
                "the steering response is ambiguous",
            ));
        }
        return Err(runtime_rejection(rejection));
    }
    let expected_target = target_call_id.unwrap_or_default();
    response
        .messages
        .into_iter()
        .map(|message| {
            if message.steering_id.is_empty() || message.content.trim().is_empty() {
                Err(ControlSemanticError::InvalidInput(
                    "the steering response carries a malformed message",
                ))
            } else if message.target_call_id != expected_target {
                Err(ControlSemanticError::InvalidInput(
                    "the steering response contains a mismatched target call id",
                ))
            } else {
                Ok((message.steering_id, message.content))
            }
        })
        .collect()
}

/// One `MintDelegationAssertion` answer: an issued assertion with its
/// expiry, disabled, or Main's rejection.
fn parse_mint_delegation_assertion_response(
    response: MintDelegationAssertionResponseV1,
) -> Result<elitea_agent_runtime::remote_assertion::MintedAssertion, ControlSemanticError> {
    use elitea_agent_runtime::remote_assertion::MintedAssertion;
    let disposition = DelegationAssertionDispositionV1::try_from(response.disposition)
        .unwrap_or(DelegationAssertionDispositionV1::Unspecified);
    if let Some(rejection) = response.rejection.as_ref() {
        if disposition != DelegationAssertionDispositionV1::Unspecified
            || !response.assertion.is_empty()
        {
            return Err(ControlSemanticError::InvalidInput(
                "the delegation assertion response is ambiguous",
            ));
        }
        return Err(runtime_rejection(rejection));
    }
    match disposition {
        DelegationAssertionDispositionV1::Issued
            if !response.assertion.is_empty() && response.expires_at_unix_millis > 0 =>
        {
            Ok(MintedAssertion::Issued {
                token: response.assertion,
                expires_at_unix_millis: response.expires_at_unix_millis,
            })
        }
        DelegationAssertionDispositionV1::Disabled if response.assertion.is_empty() => {
            Ok(MintedAssertion::Disabled)
        }
        _ => Err(ControlSemanticError::InvalidInput(
            "the delegation assertion response is malformed",
        )),
    }
}

/// Validate one outcome-bound settlement receipt.
///
/// # Errors
///
/// Returns a typed rejection or invalid input for an ambiguous, unbounded, or
/// outcome-mismatched receipt.
fn parse_prepare_settlement_response(
    response: PrepareSettlementResponseV1,
    expected_outcome: ExecutionOutcomeV1,
    retirement: CommandRetirementBinding,
) -> Result<SettlementReceipt, ControlSemanticError> {
    if let Some(rejection) = response.rejection.as_ref() {
        if !response.settlement_receipt_id.is_empty()
            || response.outcome != ExecutionOutcomeV1::Unspecified as i32
        {
            return Err(ControlSemanticError::InvalidInput(
                "the settlement response is ambiguous",
            ));
        }
        return Err(runtime_rejection(rejection));
    }
    let settled =
        ExecutionOutcomeV1::try_from(response.outcome).unwrap_or(ExecutionOutcomeV1::Unspecified);
    // Main settles exactly the proposed outcome or rejects the frame (an index
    // result the registry refuses is RESULT_REFUSED, never a FAILED receipt
    // for a SUCCEEDED proposal); any other outcome is a malformed receipt.
    if !bounded_text(&response.settlement_receipt_id, MAX_CONTROL_IDENTITY_BYTES)
        || settled != expected_outcome
        || !terminal_outcome(expected_outcome)
    {
        return Err(ControlSemanticError::InvalidInput(
            "the settlement receipt is malformed",
        ));
    }
    Ok(SettlementReceipt {
        receipt_id: response.settlement_receipt_id,
        outcome: settled,
        retirement,
    })
}

fn exclusive_claim_receipt(
    response: ClaimCommandResponseV1,
) -> Result<super::elitea::runtime::v1::ClaimReceiptV1, ControlSemanticError> {
    match (response.receipt, response.rejection) {
        (Some(_), Some(_)) => Err(ControlSemanticError::InvalidInput(
            "the claim response is ambiguous",
        )),
        (None, Some(rejection)) => Err(runtime_rejection(&rejection)),
        (Some(receipt), None) => Ok(receipt),
        (None, None) => Err(ControlSemanticError::InvalidInput(
            "the claim response is missing its receipt",
        )),
    }
}

fn validate_active_fence(
    fence: &ExecutionFenceV1,
    claim_id: &str,
    lease_expires_at_unix_millis: i64,
    workload_session_id: &str,
    producer_id: &str,
    now_unix_millis: i64,
) -> Result<(), ControlSemanticError> {
    if fence.workload_session_id != workload_session_id
        || fence.producer_id != producer_id
        || fence.claim_attempt == 0
        || fence.claim_attempt > i64::MAX as u64
        || fence.lease_epoch == 0
        || fence.lease_epoch > i64::MAX as u64
        || fence.fence_token.len() != 32
        || fence.fence_token.iter().all(|byte| *byte == 0)
        || !bounded_text(claim_id, MAX_CONTROL_IDENTITY_BYTES)
        || lease_expires_at_unix_millis <= now_unix_millis
    {
        return Err(ControlSemanticError::AuthorizationFailed(
            "the claim fence is malformed or expired",
        ));
    }
    Ok(())
}

fn validate_fresh_claim_started_at(
    claim_started_at_unix_micros: i64,
    lease_expires_at_unix_millis: i64,
) -> Result<(), ControlSemanticError> {
    if claim_started_at_unix_micros <= 0
        || lease_expires_at_unix_millis.checked_mul(1_000).is_none_or(
            |lease_expires_at_unix_micros| {
                claim_started_at_unix_micros >= lease_expires_at_unix_micros
            },
        )
    {
        return Err(ControlSemanticError::AuthorizationFailed(
            "the accepted claim creation time is malformed",
        ));
    }
    Ok(())
}

fn validate_manifest_binding(
    reference: &ExecutionInputBundleReferenceV1,
    manifest: &ExecutionInputBundleV1,
) -> Result<(), ControlSemanticError> {
    let encoded = manifest.encode_to_vec();
    let expected = require_sha256(reference.digest.as_ref())?;
    let calculated = digest::digest(&digest::SHA256, &encoded);
    if u64::try_from(encoded.len()).ok() != Some(reference.byte_length)
        || calculated.as_ref().ct_eq(expected).unwrap_u8() != 1
    {
        return Err(ControlSemanticError::AuthorizationFailed(
            "the accepted claim input manifest does not match its command",
        ));
    }
    if manifest.input_bundle_id != reference.input_bundle_id
        || manifest.immutable_version != reference.immutable_version
        || !valid_identifier(&manifest.input_bundle_id)
        || !valid_version(&manifest.immutable_version)
        || manifest.entries.is_empty()
        || manifest.entries.len() > MAX_MANIFEST_ENTRIES
    {
        return Err(ControlSemanticError::InvalidInput(
            "the accepted claim input manifest is malformed",
        ));
    }
    Ok(())
}

/// The most entries a claim manifest may hold: the index bundle's six (the
/// toolkit configuration, the tool parameters, the model, the model
/// configuration, the MCP tokens and the embedding binding). Each capability's
/// entry rules then require their exact set.
const MAX_MANIFEST_ENTRIES: usize = 6;

fn validate_execution_request_entries(
    command: &super::elitea::runtime::v1::WorkerCommandV1,
    manifest: &ExecutionInputBundleV1,
) -> Result<(ExecutionInputEntryV1, Option<ExecutionInputEntryV1>), ControlSemanticError> {
    if let Some(worker_command_v1::CapabilityCommand::IndexIngest(index)) =
        command.capability_command.as_ref()
    {
        return validate_index_ingest_entries(index, manifest);
    }
    let (request_entry_id, semantic_role, media_type, max_bytes, arguments_id) =
        match command.capability_command.as_ref() {
            Some(worker_command_v1::CapabilityCommand::AgentExecution(agent)) => (
                agent.request_entry_id.as_str(),
                AGENT_EXECUTION_REQUEST_ROLE,
                AGENT_INPUT_MEDIA_TYPE,
                MAX_AGENT_INPUT_BYTES,
                None,
            ),
            Some(worker_command_v1::CapabilityCommand::ToolkitExecuteRead(toolkit)) => (
                toolkit.request_entry_id.as_str(),
                TOOLKIT_EXECUTE_READ_REQUEST_ROLE,
                TOOLKIT_EXECUTE_READ_INPUT_MEDIA_TYPE,
                MAX_TOOLKIT_EXECUTE_READ_INPUT_BYTES,
                None,
            ),
            Some(worker_command_v1::CapabilityCommand::ToolkitCallTool(toolkit)) => (
                toolkit.settings_entry_id.as_str(),
                "toolkit.call_tool.settings",
                "application/json",
                MAX_TOOLKIT_JSON_INPUT_BYTES,
                Some(toolkit.arguments_entry_id.as_str()),
            ),
            Some(worker_command_v1::CapabilityCommand::ToolkitAvailableTools(toolkit)) => (
                toolkit.settings_entry_id.as_str(),
                "toolkit.available_tools.settings",
                "application/json",
                MAX_TOOLKIT_JSON_INPUT_BYTES,
                None,
            ),
            Some(worker_command_v1::CapabilityCommand::ConfigurationValidation(validation)) => (
                validation.settings_entry_id.as_str(),
                "configuration.settings",
                "application/json",
                MAX_TOOLKIT_JSON_INPUT_BYTES,
                None,
            ),
            _ => {
                return Err(ControlSemanticError::UnsupportedCapability(
                    "the worker command capability is not supported",
                ));
            }
        };
    let context_role = match command.capability_command.as_ref() {
        Some(worker_command_v1::CapabilityCommand::ToolkitCallTool(_)) => {
            Some("toolkit.call_tool.runtime_context")
        }
        Some(worker_command_v1::CapabilityCommand::ToolkitAvailableTools(_)) => {
            Some("toolkit.available_tools.runtime_context")
        }
        _ => None,
    };
    let expected_entries =
        1 + usize::from(arguments_id.is_some()) + usize::from(context_role.is_some());
    if manifest.entries.len() != expected_entries
        || arguments_id == Some(request_entry_id)
        || (context_role.is_some()
            && (request_entry_id == "toolkit-runtime-context"
                || arguments_id == Some("toolkit-runtime-context")))
    {
        return Err(ControlSemanticError::InvalidInput(
            "the input manifest has unbound or duplicate entries",
        ));
    }
    let request = validate_selected_input_entry(
        manifest,
        request_entry_id,
        semantic_role,
        media_type,
        max_bytes,
    )?;
    let arguments = arguments_id
        .map(|entry_id| {
            validate_selected_input_entry(
                manifest,
                entry_id,
                "toolkit.call_tool.arguments",
                "application/json",
                MAX_TOOLKIT_JSON_INPUT_BYTES,
            )
        })
        .transpose()?;
    if let Some(role) = context_role {
        validate_selected_input_entry(
            manifest,
            "toolkit-runtime-context",
            role,
            "application/json",
            MAX_TOOLKIT_JSON_INPUT_BYTES,
        )?;
    }
    Ok((request, arguments))
}

/// The index bundle (the Python worker's `_accepted_index_claim`): the
/// toolkit configuration and tool parameters are required, the model, model
/// configuration and MCP token entries are present exactly when the command
/// names them, and the embedding binding entry must carry the version and
/// digest the command pins. Nothing else may be in the manifest. The toolkit
/// configuration becomes the claim's request entry and the tool parameters
/// its arguments entry; the others are fetched by id.
fn validate_index_ingest_entries(
    index: &super::elitea::runtime::v1::IndexIngestCommandV1,
    manifest: &ExecutionInputBundleV1,
) -> Result<(ExecutionInputEntryV1, Option<ExecutionInputEntryV1>), ControlSemanticError> {
    let mut expected = 2;
    let select = |entry_id: &str, role: &str| {
        validate_selected_input_entry(
            manifest,
            entry_id,
            role,
            "application/json",
            MAX_TOOLKIT_JSON_INPUT_BYTES,
        )
    };
    let configuration = select(
        &index.toolkit_configuration_entry_id,
        INDEX_TOOLKIT_CONFIGURATION_ROLE,
    )?;
    let parameters = select(&index.tool_parameters_entry_id, INDEX_TOOL_PARAMETERS_ROLE)?;
    for (entry_id, role) in [
        (&index.llm_model_entry_id, INDEX_LLM_MODEL_ROLE),
        (
            &index.llm_configuration_entry_id,
            INDEX_LLM_CONFIGURATION_ROLE,
        ),
        (&index.mcp_tokens_entry_id, INDEX_MCP_TOKENS_ROLE),
    ] {
        if !entry_id.is_empty() {
            select(entry_id, role)?;
            expected += 1;
        }
    }
    if let Some(binding) = index.embedding_binding.as_ref() {
        let entry = select(&binding.entry_id, INDEX_EMBEDDING_BINDING_ROLE)?;
        let content = entry
            .content
            .as_ref()
            .ok_or(ControlSemanticError::InvalidInput(
                "the embedding binding entry is malformed",
            ))?;
        if entry.immutable_version != binding.immutable_version
            || content.digest.as_ref() != binding.content_digest.as_ref()
        {
            return Err(ControlSemanticError::InvalidInput(
                "the embedding binding does not match its entry",
            ));
        }
        expected += 1;
    }
    if manifest.entries.len() != expected {
        return Err(ControlSemanticError::InvalidInput(
            "the input manifest has unbound or duplicate entries",
        ));
    }
    Ok((configuration, Some(parameters)))
}

fn validate_selected_input_entry(
    manifest: &ExecutionInputBundleV1,
    entry_id: &str,
    semantic_role: &str,
    media_type: &str,
    max_bytes: u64,
) -> Result<ExecutionInputEntryV1, ControlSemanticError> {
    let mut selected = manifest
        .entries
        .iter()
        .filter(|entry| entry.entry_id == entry_id);
    let entry = selected.next().ok_or(ControlSemanticError::InvalidInput(
        "the selected input entry is absent",
    ))?;
    if selected.next().is_some()
        || !valid_identifier(&entry.entry_id)
        || !valid_version(&entry.immutable_version)
        || entry.semantic_role != semantic_role
    {
        return Err(ControlSemanticError::InvalidInput(
            "the selected input entry is malformed",
        ));
    }
    let content = entry
        .content
        .as_ref()
        .ok_or(ControlSemanticError::InvalidInput(
            "the selected input entry is malformed",
        ))?;
    validate_execution_content(entry, content, media_type, max_bytes)?;
    Ok(entry.clone())
}

fn validate_execution_content(
    entry: &ExecutionInputEntryV1,
    content: &ScopedContentReferenceV1,
    media_type: &str,
    max_bytes: u64,
) -> Result<(), ControlSemanticError> {
    if !valid_identifier(&content.content_id)
        || !valid_version(&content.immutable_version)
        || entry.immutable_version != content.immutable_version
        || content.media_type != media_type
        || content.byte_length == 0
        || content.byte_length > max_bytes
        || !valid_identifier(&content.classification)
        || content.required_grant_audience != INPUT_GRANT_AUDIENCE
        || require_sha256(content.digest.as_ref()).is_err()
        || content
            .digest
            .as_ref()
            .is_some_and(|value| value.value.iter().all(|byte| *byte == 0))
    {
        return Err(ControlSemanticError::InvalidInput(
            "the selected agent request is malformed",
        ));
    }
    Ok(())
}

fn identity_from_command(verified: &impl VerifiedExecutionCommand) -> ExecutionIdentityV1 {
    let command = verified.command();
    ExecutionIdentityV1 {
        tenant_id: command.tenant_id.clone(),
        resource_project_id: command.resource_project_id.clone(),
        projection_project_id: command.projection_project_id.clone(),
        command_id: command.command_id.clone(),
        execution_id: command.execution_id.clone(),
        generation: command.generation,
    }
}

fn command_retirement_binding(
    verified: &impl VerifiedExecutionCommand,
) -> CommandRetirementBinding {
    CommandRetirementBinding {
        identity: identity_from_command(verified),
        stable_delivery_id: verified.command().idempotency_key.clone(),
        exact_signed_envelope: verified.exact_signed_envelope().into(),
    }
}

fn terminal_command_ack(
    verified: &impl VerifiedExecutionCommand,
    kind: TerminalRedeliveryKind,
) -> TerminalCommandAck {
    TerminalCommandAck {
        kind,
        retirement: command_retirement_binding(verified),
    }
}

fn require_sha256(digest: Option<&DigestV1>) -> Result<&[u8], ControlSemanticError> {
    let value = digest.ok_or(ControlSemanticError::InvalidInput(
        "the immutable content digest is malformed",
    ))?;
    if value.algorithm != DigestAlgorithmV1::Sha256 as i32 || value.value.len() != 32 {
        return Err(ControlSemanticError::InvalidInput(
            "the immutable content digest is malformed",
        ));
    }
    Ok(&value.value)
}

fn valid_nonzero_sha256(value: Option<&DigestV1>) -> bool {
    value.is_some_and(|value| {
        value.algorithm == DigestAlgorithmV1::Sha256 as i32
            && value.value.len() == 32
            && value.value.iter().any(|byte| *byte != 0)
    })
}

fn desired_state(value: i32) -> Result<DesiredExecutionState, ControlSemanticError> {
    match DesiredExecutionStateV1::try_from(value).ok() {
        Some(DesiredExecutionStateV1::Running) => Ok(DesiredExecutionState::Running),
        Some(DesiredExecutionStateV1::Cancelled) => Ok(DesiredExecutionState::Cancelled),
        Some(DesiredExecutionStateV1::Draining) => Ok(DesiredExecutionState::Draining),
        Some(DesiredExecutionStateV1::Suspended) => Ok(DesiredExecutionState::Suspended),
        _ => Err(ControlSemanticError::InvalidInput(
            "the execution desired state is malformed",
        )),
    }
}

fn runtime_rejection(error: &RuntimeErrorV1) -> ControlSemanticError {
    let kind = match RuntimeErrorCodeV1::try_from(error.code).ok() {
        // GOVERNED_WORKER_REQUIRED: a governed command reached a worker that
        // did not opt in. It cannot run it, like a capability it does not serve.
        Some(
            RuntimeErrorCodeV1::UnsupportedCapability | RuntimeErrorCodeV1::GovernedWorkerRequired,
        ) => RuntimeControlRejectionKind::UnsupportedCapability,
        Some(RuntimeErrorCodeV1::IncompatibleVersion) => {
            RuntimeControlRejectionKind::IncompatibleVersion
        }
        // The run is governed but its command lost the context: fail closed.
        Some(RuntimeErrorCodeV1::GovernedContextMissing) => {
            RuntimeControlRejectionKind::AuthorizationFailed
        }
        Some(RuntimeErrorCodeV1::InvalidInput | RuntimeErrorCodeV1::ProtocolViolation) => {
            RuntimeControlRejectionKind::InvalidInput
        }
        Some(RuntimeErrorCodeV1::ResourceExhausted) => {
            RuntimeControlRejectionKind::ResourceExhausted
        }
        Some(
            RuntimeErrorCodeV1::AuthenticationFailed
            | RuntimeErrorCodeV1::AuthorizationFailed
            | RuntimeErrorCodeV1::StaleFence,
        ) => RuntimeControlRejectionKind::AuthorizationFailed,
        Some(RuntimeErrorCodeV1::Cancelled) => RuntimeControlRejectionKind::Cancelled,
        Some(RuntimeErrorCodeV1::DeadlineExceeded) => RuntimeControlRejectionKind::DeadlineExceeded,
        Some(RuntimeErrorCodeV1::DependencyUnavailable | RuntimeErrorCodeV1::Internal) => {
            RuntimeControlRejectionKind::DependencyUnavailable
        }
        Some(
            RuntimeErrorCodeV1::Unspecified
            | RuntimeErrorCodeV1::ExecutionInputLimit
            | RuntimeErrorCodeV1::OutputDeliveryLimit
            | RuntimeErrorCodeV1::PipelineInputInvalid
            | RuntimeErrorCodeV1::PipelineInputLimit
            | RuntimeErrorCodeV1::PipelineToolUnavailable
            | RuntimeErrorCodeV1::PipelineToolFailed
            | RuntimeErrorCodeV1::PipelineResultInvalid
            | RuntimeErrorCodeV1::PipelineResultLimit
            | RuntimeErrorCodeV1::PipelineCodeFailed
            | RuntimeErrorCodeV1::OutputContinuationExhausted
            | RuntimeErrorCodeV1::ModelTimeout
            | RuntimeErrorCodeV1::ModelRateLimited
            | RuntimeErrorCodeV1::ModelAccessDenied
            | RuntimeErrorCodeV1::ModelBudgetExhausted
            | RuntimeErrorCodeV1::ModelRequestRejected
            | RuntimeErrorCodeV1::ModelGuardrailBlocked
            | RuntimeErrorCodeV1::ModelResponseInvalid
            | RuntimeErrorCodeV1::ContextBudgetExceeded
            | RuntimeErrorCodeV1::ModelRequestTooLarge
            | RuntimeErrorCodeV1::ModelUnavailable
            | RuntimeErrorCodeV1::ModelProviderFailure
            // An output-plane refusal; the control plane never sends it.
            | RuntimeErrorCodeV1::ResultRefused
            // A terminal of one run; the control plane never sends it.
            | RuntimeErrorCodeV1::RecoveryRefused
            | RuntimeErrorCodeV1::RecoveryFrontierUnsupported,
        )
        | None => {
            return ControlSemanticError::InvalidInput(
                "the runtime control response contains an unknown error",
            );
        }
    };
    ControlSemanticError::Rejected(RuntimeControlRejection {
        kind,
        retryable: error.retryable,
    })
}

fn terminal_outcome(outcome: ExecutionOutcomeV1) -> bool {
    matches!(
        outcome,
        ExecutionOutcomeV1::Succeeded
            | ExecutionOutcomeV1::Failed
            | ExecutionOutcomeV1::Cancelled
            | ExecutionOutcomeV1::OutcomeUnknown
    )
}

fn valid_control_identity(value: &str) -> bool {
    bounded_text(value, MAX_CONTROL_IDENTITY_BYTES)
        && value.is_ascii()
        && !value
            .bytes()
            .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
}

fn bounded_text(value: &str, limit: usize) -> bool {
    !value.is_empty() && value.len() <= limit
}

fn valid_identifier(value: &str) -> bool {
    bounded_text(value, MAX_MANIFEST_TEXT_BYTES)
        && value.bytes().enumerate().all(|(index, byte)| {
            byte.is_ascii_alphanumeric() || (index > 0 && matches!(byte, b'.' | b'_' | b':' | b'-'))
        })
}

fn valid_version(value: &str) -> bool {
    bounded_text(value, MAX_MANIFEST_TEXT_BYTES)
        && value.bytes().enumerate().all(|(index, byte)| {
            byte.is_ascii_alphanumeric()
                || (index > 0 && matches!(byte, b'.' | b'_' | b':' | b'+' | b'@' | b'/' | b'-'))
        })
}

fn hex_lower(value: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut output = String::with_capacity(value.len() * 2);
    for byte in value {
        output.push(char::from(HEX[usize::from(byte >> 4)]));
        output.push(char::from(HEX[usize::from(byte & 0x0f)]));
    }
    output
}

#[cfg(test)]
#[path = "shared_toolkit_tests.rs"]
mod shared_toolkit_tests;

/// An authenticated `index.ingest.v1` command and its accepted claim response,
/// for the tests of the layers above the protocol (#2041).
#[cfg(test)]
pub(crate) use shared_toolkit_tests::index_command_and_claim;

/// The progress cursor of a claim, as the execution layer binds it.
#[cfg(test)]
pub(crate) fn test_toolkit_progress_cursor(
    claim: AcceptedAgentClaim,
    verified: &VerifiedToolkitExecuteReadCommand,
) -> Result<ToolkitOutputCursor, ProtocolError> {
    LeaseMonitoredAgentExecution { claim }.toolkit_progress_cursor(verified)
}

#[cfg(test)]
mod remove_index_disposition_tests {
    use super::*;

    #[test]
    fn a_shared_write_refusal_is_its_own_outcome() {
        let response = RemoveIndexResponseV1 {
            disposition: RemoveIndexDispositionV1::SharedWriteRefused as i32,
            ..RemoveIndexResponseV1::default()
        };
        assert_eq!(
            parse_remove_index_response(&response).expect("outcome"),
            IndexRemovalOutcome::SharedWriteRefused
        );
        let unknown = RemoveIndexResponseV1 {
            disposition: 99,
            ..RemoveIndexResponseV1::default()
        };
        assert!(parse_remove_index_response(&unknown).is_err());
    }
}

#[cfg(test)]
mod in_process_sequence_override_tests {
    use super::*;
    use crate::protocol::command::{
        TestOnlyConformanceHmacAuthenticator, parse_and_verify_agent_command,
    };

    #[test]
    fn try_into_output_cursor_at_and_bind_failure_terminal_at_enforce_watermark() {
        let corpus = include_str!("../../tests/fixtures/agent_control_vectors.txt");
        let hex_for = |name: &str| -> Vec<u8> {
            let line = corpus
                .lines()
                .find(|line| line.starts_with(&format!("{name}=")))
                .expect("vector line");
            let hex = line.split_once('=').expect("kv").1.trim();
            (0..hex.len())
                .step_by(2)
                .map(|i| u8::from_str_radix(&hex[i..i + 2], 16).expect("hex"))
                .collect()
        };
        let verified = parse_and_verify_agent_command(
            &hex_for("signed_command"),
            Some(&TestOnlyConformanceHmacAuthenticator),
        )
        .expect("verified");
        let mut response = ClaimCommandResponseV1::decode(hex_for("accepted_claim").as_slice())
            .expect("accepted_claim");
        let receipt = response.receipt.as_mut().expect("receipt");
        let fence = receipt.fence.clone().expect("fence");
        receipt.claim_handoff_watermark = 2;
        let now = receipt.lease_expires_at_unix_millis - 10_000;
        let mk_authority = || -> AgentExecutionOutputAuthority {
            let claim = parse_accepted_agent_claim(
                &verified,
                response.clone(),
                &fence.workload_session_id,
                &fence.producer_id,
                now,
            )
            .expect("accepted claim");
            AgentExecutionOutputAuthority { claim }
        };

        // Override <= claim_handoff_watermark fails closed.
        let rejected = mk_authority().try_into_output_cursor_at(&verified, Some(2));
        assert!(rejected.is_err());
        let rejected_terminal = mk_authority().bind_failure_terminal_at(
            &verified,
            RuntimeFailureKind::Cancelled,
            now,
            2,
        );
        assert!(rejected_terminal.is_err());

        // Override > watermark emits frame.sequence = 5 while preserving claim_handoff_watermark = 2.
        let Ok(cursor) = mk_authority().try_into_output_cursor_at(&verified, Some(5)) else {
            panic!("cursor override must succeed");
        };
        assert_eq!(cursor.next_sequence(), Some(5));
        assert_eq!(cursor.claim_handoff_watermark(), 2);
        let frame = mk_authority()
            .bind_failure_terminal_at(&verified, RuntimeFailureKind::Cancelled, now, 5)
            .expect("terminal frame");
        assert_eq!(frame.sequence, 5);
        assert_eq!(frame.claim_handoff_watermark, 2);
    }
}

#[cfg(test)]
mod steering_target_tests {
    use super::*;
    use crate::protocol::elitea::runtime::v1::SteeringMessageV1;

    fn message(id: &str, content: &str, target_call_id: &str) -> SteeringMessageV1 {
        SteeringMessageV1 {
            steering_id: id.to_owned(),
            content: content.to_owned(),
            queued_at_unix_millis: 1,
            target_call_id: target_call_id.to_owned(),
        }
    }

    #[test]
    fn valid_target_call_id_enforces_bounds_and_charset() {
        assert!(valid_target_call_id("call_1:abc-2.+="));
        assert!(valid_target_call_id(
            &"a".repeat(MAX_STEERING_TARGET_CALL_ID_BYTES)
        ));
        assert!(!valid_target_call_id(""));
        assert!(!valid_target_call_id("call 1"));
        assert!(!valid_target_call_id("call/1"));
        assert!(!valid_target_call_id("call\0"));
        assert!(!valid_target_call_id(
            &"a".repeat(MAX_STEERING_TARGET_CALL_ID_BYTES + 1)
        ));
    }

    #[test]
    fn parse_claim_steering_response_fails_closed_on_mismatched_target() {
        let root_ok = ClaimSteeringMessagesResponseV1 {
            messages: vec![message("s1", "stay on root", "")],
            rejection: None,
        };
        assert_eq!(
            parse_claim_steering_response(root_ok, None).expect("root ok"),
            vec![("s1".to_owned(), "stay on root".to_owned())]
        );

        let child_to_root = ClaimSteeringMessagesResponseV1 {
            messages: vec![message("s2", "for child", "call-1")],
            rejection: None,
        };
        assert!(parse_claim_steering_response(child_to_root, None).is_err());

        let child_ok = ClaimSteeringMessagesResponseV1 {
            messages: vec![message("s2", "for child", "call-1")],
            rejection: None,
        };
        assert_eq!(
            parse_claim_steering_response(child_ok, Some("call-1")).expect("child ok"),
            vec![("s2".to_owned(), "for child".to_owned())]
        );

        let sibling_to_child = ClaimSteeringMessagesResponseV1 {
            messages: vec![message("s3", "for sibling", "call-2")],
            rejection: None,
        };
        assert!(parse_claim_steering_response(sibling_to_child, Some("call-1")).is_err());

        let root_to_child = ClaimSteeringMessagesResponseV1 {
            messages: vec![message("s4", "for root", "")],
            rejection: None,
        };
        assert!(parse_claim_steering_response(root_to_child, Some("call-1")).is_err());
    }
}
