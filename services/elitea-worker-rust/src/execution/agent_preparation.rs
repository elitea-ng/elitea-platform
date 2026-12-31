//! Shared application/ad-hoc preparation before invocation authorization.
//!
//! This stage consumes a fresh delivery whose encrypted output spool was
//! already proven empty. It then owns the exact order: invocation capacity ->
//! `BeginExecution` -> supervised lease activation -> claim-bound input
//! materialization -> canonical input parsing. It stops before
//! `AuthorizeInvocation`, so a prepared value is still safe to abandon without
//! creating ambiguous ADK side effects.

use std::fmt;
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use elitea_agent_runtime::run_caps::RunCapsMeter;
use tracing::Instrument as _;

use super::agent_invocation::AgentAuthorizedLifecycleCompletion;
use super::agent_lease::{
    ClaimLeaseActivation, ClaimLeaseError, ClaimLeaseMonitor, ClaimLeaseMonitorConfig,
    ClaimLeaseStateProbe, SystemUnixMillisClock, UnixMillisClock,
};
use super::invocation_admission::{
    InvocationAdmission, InvocationAdmissionError, InvocationReservation,
};
use super::output_delivery::{
    AgentProgressConnector, AgentProgressPublishError, AgentProgressPublishOutcome,
    AgentProgressPublisherConfig, AgentTerminalRecoveryConfig, AgentTerminalReplay,
    EmptyAgentOutput, FreshAgentProgressPublisher, FreshAgentTerminalSelection,
    PreparedAgentOutput,
};
use crate::agents::result::AgentResultBinding;
use crate::agents::runtime::{
    AssembledNativeAgentInvocation, AuthorizedNativeAssembly, NativeAgentAssembler,
    NativeAgentCompletionSelector, NativeAgentRun, NativeAgentRuntimeError,
};
use crate::agents::session::AuthorizedNativeCommandBinding;
use crate::agents::{
    AgentExecutionKind, AgentExecutionRequest, AgentInputBinding, parse_agent_execution_input,
};
use crate::protocol::ProtocolError;
use crate::protocol::command::VerifiedAgentCommand;
use crate::protocol::control::{
    AgentControlClient, AgentControlError, AgentExecutionOutputAuthority, BeginAgentExecution,
    ClaimBoundRuntimeContextAuthority, ClaimBoundSessionAuthority,
    InvocationAuthorizationCandidate, InvocationAuthorizationNoAckAuthority,
    InvocationAuthorizationPayload, InvocationAuthorizationTerminalCause,
    InvocationSubmissionPermit, LeaseMonitoredAgentExecution, LiveModelCheckpointInspection,
};
use crate::protocol::elitea::runtime::v1::{DigestAlgorithmV1, DigestV1};
use crate::protocol::security_context::ExecutionSecurityContext;
use crate::transport::command_bus::{CommandDelivery, CommandRetirementClient, CommandRetirer};
use crate::transport::{ControlRpc, InputContentClient, InputContentError, MaterializedInput};

/// Immutable preparation policy.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct AgentPreparationConfig {
    lease: ClaimLeaseMonitorConfig,
}

impl AgentPreparationConfig {
    /// Validate the preparation policy before attaching command authority.
    ///
    /// # Errors
    ///
    /// Returns the underlying lease cadence validation failure.
    pub fn new(lease_poll_interval: Duration) -> Result<Self, AgentPreparationError> {
        let lease = ClaimLeaseMonitorConfig::new(lease_poll_interval)?;
        Ok(Self { lease })
    }

    #[must_use]
    pub(crate) const fn lease_config(self) -> ClaimLeaseMonitorConfig {
        self.lease
    }
}

/// Claim-bound materialization boundary used by production and deterministic
/// coordinator component tests.
#[async_trait]
pub(crate) trait AgentInputMaterializer: Send + Sync {
    async fn materialize_node_recovery(
        &self,
        _authority: &crate::protocol::control::NodeRecoveryControlAuthority,
    ) -> Result<MaterializedInput, InputContentError> {
        Err(InputContentError::AuthorizationFailed(
            "node recovery input inspection is unavailable",
        ))
    }
    async fn apply_node_recovery_action(
        &self,
        _authority: &crate::protocol::control::NodeRecoveryControlAuthority,
        _journal: &crate::agents::graph::node_recovery_runtime::NodeAttemptJournal,
        _activation: &crate::agents::graph::node_recovery_runtime::NodeAttemptActivation,
        _context: &adk_rust::graph::NodeContext,
        _projector: Option<&dyn crate::agents::graph::node_recovery_runtime::NodeResultRecovery>,
        _now_ms: u64,
    ) -> Result<
        Option<(
            crate::agents::graph::node_recovery_runtime::AppliedNodeRecoveryAction,
            crate::transport::input_content::NodeRecoveryAckReply,
            crate::agents::graph::node_recovery::OperatorRetryRequest,
        )>,
        InputContentError,
    > {
        Err(InputContentError::AuthorizationFailed(
            "node recovery control is unavailable",
        ))
    }
    async fn materialize_checkpoint(
        &self,
        _inspection: &LiveModelCheckpointInspection,
    ) -> Result<MaterializedInput, InputContentError> {
        Err(InputContentError::InvalidInput(
            "checkpoint materialization is unavailable",
        ))
    }

    async fn materialize(
        &self,
        execution: &LeaseMonitoredAgentExecution,
    ) -> Result<MaterializedInput, InputContentError>;

    /// Fetch and verify a governed command's security context (ADR-0039,
    /// #1115); `None` for a legacy command. A materializer that cannot fetch
    /// it refuses a governed command, so it fails closed.
    async fn materialize_security_context(
        &self,
        execution: &LeaseMonitoredAgentExecution,
    ) -> Result<Option<ExecutionSecurityContext>, InputContentError> {
        if execution.security_context_reference().is_some() {
            return Err(InputContentError::AuthorizationFailed(
                "the governed security context is unavailable",
            ));
        }
        Ok(None)
    }

    async fn materialize_entry(
        &self,
        execution: &LeaseMonitoredAgentExecution,
        entry_id: &str,
    ) -> Result<MaterializedInput, InputContentError> {
        if entry_id != execution.request_entry().entry_id {
            return Err(InputContentError::InvalidInput(
                "the input entry is not available",
            ));
        }
        self.materialize(execution).await
    }

    async fn publish_toolkit_discovery(
        &self,
        _execution: &LeaseMonitoredAgentExecution,
        _content: &[u8],
    ) -> Result<
        crate::protocol::elitea::runtime::v1::ToolkitAvailableToolsArtifactReferenceV1,
        InputContentError,
    > {
        Err(InputContentError::InvalidInput(
            "the toolkit result writer is not available",
        ))
    }
}

#[async_trait]
impl AgentInputMaterializer for InputContentClient {
    async fn materialize_node_recovery(
        &self,
        authority: &crate::protocol::control::NodeRecoveryControlAuthority,
    ) -> Result<MaterializedInput, InputContentError> {
        let reference =
            authority
                .input_content_authority()
                .ok_or(InputContentError::AuthorizationFailed(
                    "node recovery input authority is absent",
                ))?;
        self.fetch_node_recovery_authority(reference).await
    }
    async fn apply_node_recovery_action(
        &self,
        authority: &crate::protocol::control::NodeRecoveryControlAuthority,
        journal: &crate::agents::graph::node_recovery_runtime::NodeAttemptJournal,
        activation: &crate::agents::graph::node_recovery_runtime::NodeAttemptActivation,
        context: &adk_rust::graph::NodeContext,
        projector: Option<&dyn crate::agents::graph::node_recovery_runtime::NodeResultRecovery>,
        now_ms: u64,
    ) -> Result<
        Option<(
            crate::agents::graph::node_recovery_runtime::AppliedNodeRecoveryAction,
            crate::transport::input_content::NodeRecoveryAckReply,
            crate::agents::graph::node_recovery::OperatorRetryRequest,
        )>,
        InputContentError,
    > {
        InputContentClient::apply_node_recovery_action(
            self, authority, journal, activation, context, projector, now_ms,
        )
        .await
    }
    async fn materialize_checkpoint(
        &self,
        inspection: &LiveModelCheckpointInspection,
    ) -> Result<MaterializedInput, InputContentError> {
        self.fetch_checkpoint_request(inspection).await
    }

    async fn materialize(
        &self,
        execution: &LeaseMonitoredAgentExecution,
    ) -> Result<MaterializedInput, InputContentError> {
        self.fetch_materialized(execution).await
    }

    async fn materialize_security_context(
        &self,
        execution: &LeaseMonitoredAgentExecution,
    ) -> Result<Option<ExecutionSecurityContext>, InputContentError> {
        self.fetch_security_context(execution).await
    }

    async fn materialize_entry(
        &self,
        execution: &LeaseMonitoredAgentExecution,
        entry_id: &str,
    ) -> Result<MaterializedInput, InputContentError> {
        self.fetch_materialized_entry(execution, entry_id).await
    }

    async fn publish_toolkit_discovery(
        &self,
        execution: &LeaseMonitoredAgentExecution,
        content: &[u8],
    ) -> Result<
        crate::protocol::elitea::runtime::v1::ToolkitAvailableToolsArtifactReferenceV1,
        InputContentError,
    > {
        InputContentClient::publish_toolkit_discovery(self, execution, content).await
    }
}

/// Stable preparation categories for terminal/no-ACK policy and tracing.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AgentPreparationErrorCode {
    InvalidConfiguration,
    Admission,
    BeginControl,
    Lease,
    Clock,
}

impl AgentPreparationErrorCode {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::InvalidConfiguration => "agent_preparation.invalid_configuration",
            Self::Admission => "agent_preparation.admission",
            Self::BeginControl => "agent_preparation.begin_control",
            Self::Lease => "agent_preparation.lease",
            Self::Clock => "agent_preparation.clock",
        }
    }
}

/// Safe, source-preserving preparation failure.
#[derive(Debug)]
pub enum AgentPreparationError {
    InvalidConfiguration(&'static str),
    Admission(InvocationAdmissionError),
    BeginControl(AgentControlError),
    Lease(ClaimLeaseError),
    Clock(&'static str),
}

impl AgentPreparationError {
    #[must_use]
    pub const fn code(&self) -> AgentPreparationErrorCode {
        match self {
            Self::InvalidConfiguration(_) => AgentPreparationErrorCode::InvalidConfiguration,
            Self::Admission(_) => AgentPreparationErrorCode::Admission,
            Self::BeginControl(_) => AgentPreparationErrorCode::BeginControl,
            Self::Lease(_) => AgentPreparationErrorCode::Lease,
            Self::Clock(_) => AgentPreparationErrorCode::Clock,
        }
    }

    #[must_use]
    pub fn retryable(&self) -> bool {
        match self {
            Self::Admission(error) => error.retryable(),
            Self::Lease(error) => error.retryable(),
            Self::BeginControl(error) => error.retryable(),
            Self::InvalidConfiguration(_) | Self::Clock(_) => false,
        }
    }
}

impl fmt::Display for AgentPreparationError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfiguration(message) | Self::Clock(message) => {
                formatter.write_str(message)
            }
            Self::Admission(error) => {
                write!(formatter, "agent invocation admission failed: {error}")
            }
            Self::BeginControl(error) => write!(formatter, "agent begin control failed: {error}"),
            Self::Lease(error) => write!(formatter, "agent lease activation failed: {error}"),
        }
    }
}

impl std::error::Error for AgentPreparationError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Admission(error) => Some(error),
            Self::BeginControl(error) => Some(error),
            Self::Lease(error) => Some(error),
            Self::InvalidConfiguration(_) | Self::Clock(_) => None,
        }
    }
}

impl From<ClaimLeaseError> for AgentPreparationError {
    fn from(value: ClaimLeaseError) -> Self {
        match value {
            ClaimLeaseError::InvalidConfiguration(message) => Self::InvalidConfiguration(message),
            error => Self::Lease(error),
        }
    }
}

/// Fresh preparation outcomes before authorization or ADK submission.
pub enum AgentPreparationOutcome {
    Prepared(Box<PreparedAgentInvocation>),
    RetryLaterNoAck,
    RecoveryRequiredNoAck,
    PreInvocationTerminal(Box<PreInvocationTerminal>),
}

/// Live typed input plus every authority required by the later authorize-and-run
/// coordinator. No raw fence or delivery content is exposed.
pub struct PreparedAgentInvocation {
    #[allow(dead_code)] // Consumed by the next authorize-and-run slice.
    delivery: CommandDelivery,
    #[allow(dead_code)] // Consumed by the next authorize-and-run slice.
    verified: VerifiedAgentCommand,
    request: AgentExecutionRequest,
    #[allow(dead_code)] // Consumed by the next output-coordination slice.
    output_spool: PreparedAgentOutput,
    #[allow(dead_code)] // Consumed by the next authorize-and-run slice.
    execution: LeaseMonitoredAgentExecution,
    #[allow(dead_code)] // Consumed by the next authorize-and-run slice.
    reservation: InvocationReservation,
    #[allow(dead_code)] // Consumed by the next authorize-and-run slice.
    lease: ClaimLeaseMonitor,
}

impl PreparedAgentInvocation {
    #[must_use]
    pub const fn execution_kind(&self) -> AgentExecutionKind {
        self.request.kind
    }

    #[must_use]
    pub const fn request(&self) -> &AgentExecutionRequest {
        &self.request
    }

    /// Seal every prepared value together before the authorization RPC.
    ///
    /// The request and claim cannot be extracted independently: the control
    /// operation carries this complete payload through to the exact native ADK
    /// submission boundary.
    #[allow(dead_code)] // Called by the next owned invocation coordinator.
    pub(crate) fn into_supervised_authorization(
        self,
    ) -> (InvocationReservation, PreparedAgentAuthorization) {
        let Self {
            delivery,
            verified,
            request,
            output_spool,
            execution,
            reservation,
            lease,
        } = self;
        (
            reservation,
            PreparedAgentAuthorization {
                execution,
                payload: PreparedAgentAuthorizationPayload {
                    delivery,
                    verified,
                    request,
                    output_spool,
                    lease,
                },
            },
        )
    }

    #[cfg(test)]
    pub(crate) fn into_test_checkpoint(
        self,
        authorization: crate::protocol::control::AuthorizedModelCheckpoint,
    ) -> (InvocationReservation, AuthorizedAgentRun) {
        (
            self.reservation,
            AuthorizedAgentRun::from_checkpoint(
                self.delivery,
                self.verified,
                self.request,
                self.output_spool,
                self.lease,
                authorization,
            ),
        )
    }

    #[cfg(test)]
    pub(crate) fn into_test_cleanup(self) -> (InvocationReservation, ClaimLeaseMonitor) {
        (self.reservation, self.lease)
    }
}

/// Unpolled authorization state transferred synchronously to the supervisor.
///
/// The claim is converted into an RPC candidate only on the owned task's first
/// poll. If worker drain wins the synchronous transfer race, this complete
/// state can instead close its lease and release the empty spool without ever
/// attempting authorization.
#[allow(dead_code)] // Consumed by the next supervised authorization coordinator.
pub(crate) struct PreparedAgentAuthorization {
    execution: LeaseMonitoredAgentExecution,
    payload: PreparedAgentAuthorizationPayload,
}

impl PreparedAgentAuthorization {
    #[allow(dead_code)] // Called only after synchronous supervisor ownership succeeds.
    pub(crate) fn into_candidate(
        self,
    ) -> InvocationAuthorizationCandidate<PreparedAgentAuthorizationPayload> {
        self.execution.bind_invocation(self.payload)
    }

    /// Close an operation rejected by the process supervisor before first poll.
    #[allow(dead_code)] // Used by the next supervisor stop-race coordinator.
    pub(crate) async fn close_no_ack(self) -> Option<ClaimLeaseError> {
        let Self {
            execution,
            payload:
                PreparedAgentAuthorizationPayload {
                    delivery,
                    verified,
                    request,
                    output_spool,
                    lease,
                },
        } = self;
        let lease_error = lease.close().await.err();
        drop(output_spool);
        drop(execution);
        drop(request);
        drop(verified);
        drop(delivery);
        lease_error
    }
}

/// Complete non-cloneable invocation state carried through authorization.
#[allow(dead_code)] // Consumed by the next native ADK invocation slice.
pub(crate) struct PreparedAgentAuthorizationPayload {
    #[allow(dead_code)] // Consumed by the native ADK invocation slice.
    delivery: CommandDelivery,
    #[allow(dead_code)] // Consumed by the native ADK invocation slice.
    verified: VerifiedAgentCommand,
    request: AgentExecutionRequest,
    #[allow(dead_code)] // Consumed by the output coordinator after authorization.
    output_spool: PreparedAgentOutput,
    lease: ClaimLeaseMonitor,
}

impl PreparedAgentAuthorizationPayload {
    #[must_use]
    #[allow(dead_code)] // Used by the next native ADK invocation slice.
    pub(crate) const fn execution_kind(&self) -> AgentExecutionKind {
        self.request.kind
    }
}

impl InvocationAuthorizationPayload for PreparedAgentAuthorizationPayload {
    type Authorized = AuthorizedAgentRun;
    type Terminal = AgentFailureTerminal;
    type Unknown = AgentAuthorizationUnknown;

    fn into_authorized(
        self,
        permit: InvocationSubmissionPermit,
        output_authority: AgentExecutionOutputAuthority,
        runtime_context: ClaimBoundRuntimeContextAuthority,
        session: ClaimBoundSessionAuthority,
    ) -> Self::Authorized {
        let Self {
            delivery,
            verified,
            request,
            output_spool,
            lease,
        } = self;
        AuthorizedAgentRun {
            delivery,
            verified,
            request,
            output_authority,
            output: output_spool,
            lease,
            permit: NativeSubmissionPermit::Fresh(permit),
            runtime_context,
            session,
            checkpoint: None,
            next_sequence_override: None,
        }
    }

    fn into_authorization_terminal(
        self,
        output_authority: AgentExecutionOutputAuthority,
        cause: InvocationAuthorizationTerminalCause,
    ) -> Self::Terminal {
        let Self {
            delivery,
            verified,
            request: _,
            output_spool,
            lease,
        } = self;
        AgentFailureTerminal {
            delivery,
            verified,
            output_authority,
            output: output_spool,
            lease,
            proposed_failure: cause.runtime_failure_kind(),
            next_sequence_override: None,
        }
    }

    fn into_authorization_unknown(
        self,
        authority: InvocationAuthorizationNoAckAuthority,
        error: AgentControlError,
    ) -> Self::Unknown {
        let Self {
            delivery: _,
            verified: _,
            request,
            output_spool,
            lease,
        } = self;
        AgentAuthorizationUnknown {
            execution_kind: request.kind,
            authority,
            output: output_spool,
            lease,
            error,
        }
    }
}

/// Complete authorized run retained as one submission/output ownership unit.
///
/// No production method exposes its permit, request, output authority, lease,
/// or reservation independently. The native ADK coordinator must consume this
/// value at the actual supervised submission boundary.
#[allow(dead_code)] // Consumed by the next native ADK invocation slice.
pub(crate) struct AuthorizedAgentRun {
    delivery: CommandDelivery,
    verified: VerifiedAgentCommand,
    request: AgentExecutionRequest,
    output_authority: AgentExecutionOutputAuthority,
    output: PreparedAgentOutput,
    lease: ClaimLeaseMonitor,
    permit: NativeSubmissionPermit,
    runtime_context: ClaimBoundRuntimeContextAuthority,
    session: ClaimBoundSessionAuthority,
    checkpoint: Option<NativeCheckpointAuthorization>,
    next_sequence_override: Option<u64>,
}

enum NativeSubmissionPermit {
    Fresh(InvocationSubmissionPermit),
    NodeRestore(crate::protocol::control::NodeRecoverySubmissionPermit),
}
enum NativeCheckpointAuthorization {
    Model(crate::protocol::control::CheckpointAssemblyAuthorization),
    Node(crate::protocol::control::NodeRecoveryAssemblyAuthorization),
}

impl AuthorizedAgentRun {
    pub(crate) fn from_node_checkpoint(
        delivery: CommandDelivery,
        verified: VerifiedAgentCommand,
        request: AgentExecutionRequest,
        output: PreparedAgentOutput,
        lease: ClaimLeaseMonitor,
        authorization: crate::protocol::control::NodeRecoveryResumption,
        cursor_handoff: Option<&super::agent_invocation::InProcessCursorHandoff>,
    ) -> Self {
        let (permit, output_authority, runtime_context, session, checkpoint) =
            authorization.into_lifecycle_parts();
        let next_sequence_override = cursor_handoff.and_then(|handoff| {
            (handoff.claim_id == output_authority.claim_id()
                && handoff.next_sequence
                    > output_authority.claim_handoff_watermark().saturating_add(1))
            .then_some(handoff.next_sequence)
        });
        Self {
            delivery,
            verified,
            request,
            output_authority,
            output,
            lease,
            permit: NativeSubmissionPermit::NodeRestore(permit),
            runtime_context,
            session,
            checkpoint: Some(NativeCheckpointAuthorization::Node(checkpoint)),
            next_sequence_override,
        }
    }
    #[allow(dead_code)]
    pub(crate) fn from_checkpoint(
        delivery: CommandDelivery,
        verified: VerifiedAgentCommand,
        request: AgentExecutionRequest,
        output: PreparedAgentOutput,
        lease: ClaimLeaseMonitor,
        authorization: crate::protocol::control::AuthorizedModelCheckpoint,
    ) -> Self {
        let (permit, output_authority, runtime_context, session, checkpoint) =
            authorization.into_lifecycle_parts();
        Self {
            delivery,
            verified,
            request,
            output_authority,
            output,
            lease,
            permit: NativeSubmissionPermit::Fresh(permit),
            runtime_context,
            session,
            checkpoint: Some(NativeCheckpointAuthorization::Model(checkpoint)),
            next_sequence_override: None,
        }
    }

    #[must_use]
    pub(crate) const fn execution_kind(&self) -> AgentExecutionKind {
        self.request.kind
    }

    #[must_use]
    /// The claim of a run that resumes another attempt's work (model
    /// checkpoint or node recovery): `None` for a fresh run.
    pub(super) fn recovered_claim(
        &self,
    ) -> Option<(
        &crate::protocol::elitea::runtime::v1::ExecutionIdentityV1,
        &crate::protocol::elitea::runtime::v1::ExecutionFenceV1,
    )> {
        self.checkpoint
            .as_ref()
            .map(|_| self.output_authority.claim_parts())
    }

    pub(super) fn trace_tenant_id(&self) -> &str {
        &self.verified.command().tenant_id
    }

    /// The verified command and the claim's identity and fence, for the
    /// run's security signal publisher (ADR-0058 E3.14): its frames name the
    /// lease under which the worker saw the event.
    pub(super) fn signal_claim(
        &self,
    ) -> (
        &crate::protocol::elitea::runtime::v1::WorkerCommandV1,
        &crate::protocol::elitea::runtime::v1::ExecutionIdentityV1,
        &crate::protocol::elitea::runtime::v1::ExecutionFenceV1,
    ) {
        let (identity, fence) = self.output_authority.claim_parts();
        (self.verified.command(), identity, fence)
    }

    #[must_use]
    pub(super) fn trace_resource_project_id(&self) -> &str {
        &self.verified.command().resource_project_id
    }

    #[must_use]
    pub(super) fn trace_execution_id(&self) -> &str {
        &self.verified.command().execution_id
    }

    #[must_use]
    pub(super) fn trace_generation(&self) -> u64 {
        self.verified.command().generation
    }

    #[must_use]
    pub(super) fn trace_command_id(&self) -> &str {
        &self.verified.command().command_id
    }

    pub(super) async fn close_no_ack(
        self,
        code: &'static str,
        retryable: bool,
    ) -> AgentAuthorizedLifecycleCompletion {
        let execution_kind = self.request.kind;
        if let Err(error) = self.lease.close().await {
            tracing::warn!(
                error_code = error.code().as_str(),
                "claim lease supervision ended while closing an unstarted authorized run"
            );
        }
        AgentAuthorizedLifecycleCompletion::recovery_required(execution_kind, code, retryable)
    }

    /// Bind the exact accepted claim to the sole progress publisher before ADK
    /// submission can begin.
    ///
    /// On failure, the returned value still owns the complete unstarted run and
    /// connector so the coordinator can close it without losing output,
    /// submission, lease, or command-bus authority.
    #[allow(dead_code)] // Consumed by the capability-disabled native lifecycle.
    pub(crate) fn bind_progress_publisher<C: AgentProgressConnector>(
        self,
        connector: C,
        max_output_sessions: usize,
    ) -> Result<CursorBoundAuthorizedAgentRun<C>, Box<AuthorizedAgentProgressBindError<C>>> {
        let config = match AgentProgressPublisherConfig::new(max_output_sessions) {
            Ok(config) => config,
            Err(error) => {
                return Err(Box::new(AuthorizedAgentProgressBindError {
                    run: self,
                    connector,
                    error,
                }));
            }
        };
        let Self {
            delivery,
            verified,
            request,
            output_authority,
            output,
            lease,
            permit,
            runtime_context,
            session,
            checkpoint,
            next_sequence_override,
        } = self;
        match output_authority.try_into_output_cursor_at(&verified, next_sequence_override) {
            Ok(cursor) => {
                let result_binding = AgentResultBinding::from_request(&request)
                    .with_output_attachments(runtime_context.output_attachments())
                    .with_attachment_contents(runtime_context.attachment_contents());
                Ok(CursorBoundAuthorizedAgentRun {
                    delivery,
                    verified,
                    request,
                    publisher: FreshAgentProgressPublisher::new(
                        cursor,
                        result_binding,
                        output,
                        connector,
                        config,
                    ),
                    lease,
                    permit: Some(permit),
                    runtime_context: Some(runtime_context),
                    session: Some(session),
                    checkpoint,
                    sandbox_stop: None,
                })
            }
            Err(failure) => {
                let (output_authority, error) = failure.into_parts();
                Err(Box::new(AuthorizedAgentProgressBindError {
                    run: Self {
                        delivery,
                        verified,
                        request,
                        output_authority,
                        output,
                        lease,
                        permit,
                        runtime_context,
                        session,
                        checkpoint,
                        next_sequence_override,
                    },
                    connector,
                    error: AgentProgressPublishError::InvalidFrame(error),
                }))
            }
        }
    }
}

/// Failed publisher admission with the complete unstarted run preserved.
#[allow(dead_code)] // Consumed by the capability-disabled native lifecycle.
pub(crate) struct AuthorizedAgentProgressBindError<C> {
    run: AuthorizedAgentRun,
    connector: C,
    error: AgentProgressPublishError,
}

#[allow(dead_code)] // Consumed by the capability-disabled native lifecycle.
impl<C> AuthorizedAgentProgressBindError<C> {
    #[must_use]
    pub(crate) const fn error(&self) -> &AgentProgressPublishError {
        &self.error
    }

    pub(crate) fn into_parts(self) -> (AuthorizedAgentRun, C, AgentProgressPublishError) {
        (self.run, self.connector, self.error)
    }
}

/// Authorized application/ad-hoc run with inseparable progress ownership.
///
/// No method exposes the request, submission permit, raw cursor, output
/// session, lease, or command delivery independently.
#[allow(dead_code)] // Consumed by the capability-disabled native lifecycle.
pub(crate) struct CursorBoundAuthorizedAgentRun<C: AgentProgressConnector> {
    delivery: CommandDelivery,
    verified: VerifiedAgentCommand,
    request: AgentExecutionRequest,
    publisher: FreshAgentProgressPublisher<C>,
    lease: ClaimLeaseMonitor,
    permit: Option<NativeSubmissionPermit>,
    runtime_context: Option<ClaimBoundRuntimeContextAuthority>,
    session: Option<ClaimBoundSessionAuthority>,
    checkpoint: Option<NativeCheckpointAuthorization>,
    sandbox_stop: Option<Box<crate::sandbox::dispatch::BoundSandboxStop>>,
}

/// Closed outcome of the sole post-authorization assembly attempt.
pub(crate) enum AgentNativeAssemblyOutcome<C, S>
where
    C: AgentProgressConnector,
{
    Assembled(Box<AssembledAuthorizedAgentRun<C, S>>),
    Failed {
        run: Box<CursorBoundAuthorizedAgentRun<C>>,
        error: crate::agents::runtime::NativeAgentAssemblyError,
    },
    Lease {
        run: Box<CursorBoundAuthorizedAgentRun<C>>,
        error: ClaimLeaseError,
    },
}

/// Exact authorized run paired with the native assembly created from it.
///
/// Neither half can be extracted before the one-shot ADK start transition, so
/// concurrent claims cannot cross-swap provider, session, projector or result
/// selection state after credential redemption.
pub(crate) struct AssembledAuthorizedAgentRun<C, S>
where
    C: AgentProgressConnector,
{
    run: CursorBoundAuthorizedAgentRun<C>,
    assembled: AssembledNativeAgentInvocation<S>,
    // ADR-0041 decision 3: the run's cap meter, read at the terminal.
    run_caps: Arc<RunCapsMeter>,
}

impl<C, S> AssembledAuthorizedAgentRun<C, S>
where
    C: AgentProgressConnector,
{
    pub(super) fn ensure_lease_running(&self) -> Result<(), ClaimLeaseError> {
        self.run.ensure_lease_running()
    }

    #[must_use]
    pub(super) fn deadline_unix_millis(&self) -> i64 {
        self.run.deadline_unix_millis()
    }

    pub(super) fn project_start(
        &mut self,
        occurred_at: chrono::DateTime<chrono::Utc>,
    ) -> Result<
        crate::agents::events::ProjectedAgentEventBatch,
        crate::agents::events::AgentEventProjectionError,
    > {
        self.assembled.project_start(occurred_at)
    }

    pub(super) async fn publish_progress(
        &mut self,
        event: crate::protocol::elitea::runtime::v1::NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        self.run
            .publish_progress(event, occurred_at_unix_millis)
            .await
    }

    pub(super) async fn publish_result_event(
        &mut self,
        event: crate::protocol::elitea::runtime::v1::NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        self.run
            .publish_result_event(event, occurred_at_unix_millis)
            .await
    }

    pub(super) fn into_run(self) -> CursorBoundAuthorizedAgentRun<C> {
        self.run
    }

    pub(super) fn start(
        self,
    ) -> Result<StartedAuthorizedAgentRun<C, S>, Box<NativeStartFailure<C>>> {
        let Self {
            mut run,
            assembled,
            run_caps,
        } = self;
        if run.permit.is_none()
            || run.runtime_context.is_some()
            || run.session.is_some()
            || run.checkpoint.is_some()
        {
            return Err(Box::new(NativeStartFailure {
                run,
                error: NativeAgentRuntimeError::invalid_state_for_lifecycle(),
            }));
        }
        let Some(_submission_permit) = run.permit.take() else {
            return Err(Box::new(NativeStartFailure {
                run,
                error: NativeAgentRuntimeError::invalid_state_for_lifecycle(),
            }));
        };
        match assembled.start() {
            Ok((native, projector, completion)) => Ok(StartedAuthorizedAgentRun {
                run,
                native,
                projector,
                completion,
                run_caps,
            }),
            Err(error) => Err(Box::new(NativeStartFailure { run, error })),
        }
    }
}

/// Successfully started native work still paired with its exact output owner.
pub(crate) struct StartedAuthorizedAgentRun<C, S>
where
    C: AgentProgressConnector,
{
    run: CursorBoundAuthorizedAgentRun<C>,
    native: NativeAgentRun,
    projector: Box<crate::agents::events::AgentEventProjector>,
    completion: S,
    run_caps: Arc<RunCapsMeter>,
}

impl<C, S> StartedAuthorizedAgentRun<C, S>
where
    C: AgentProgressConnector,
{
    /// The cap meter every tool and model call of this run charged.
    pub(super) fn run_caps(&self) -> Arc<RunCapsMeter> {
        Arc::clone(&self.run_caps)
    }

    pub(super) fn into_parts(
        self,
    ) -> (
        CursorBoundAuthorizedAgentRun<C>,
        NativeAgentRun,
        Box<crate::agents::events::AgentEventProjector>,
        S,
    ) {
        (self.run, self.native, self.projector, self.completion)
    }
}

/// Failed one-shot start with the exact output/lease owner retained.
pub(crate) struct NativeStartFailure<C>
where
    C: AgentProgressConnector,
{
    run: CursorBoundAuthorizedAgentRun<C>,
    error: NativeAgentRuntimeError,
}

impl<C> NativeStartFailure<C>
where
    C: AgentProgressConnector,
{
    pub(super) fn into_parts(self) -> (CursorBoundAuthorizedAgentRun<C>, NativeAgentRuntimeError) {
        (self.run, self.error)
    }
}

#[allow(dead_code)] // Consumed by the capability-disabled native lifecycle.
impl<C: AgentProgressConnector> CursorBoundAuthorizedAgentRun<C> {
    pub(super) fn trace_execution_id(&self) -> &str {
        &self.verified.command().execution_id
    }

    pub(super) fn trace_command_id(&self) -> &str {
        &self.verified.command().command_id
    }

    /// The authorized request payload the run's step records describe
    /// (ADR-0042, #1499): its HITL decisions and continuation flags.
    pub(super) const fn step_payload(&self) -> &crate::agents::AgentExecutionPayload {
        &self.request.payload
    }

    pub(super) fn trace_generation(&self) -> u64 {
        self.verified.command().generation
    }

    #[must_use]
    pub(crate) const fn execution_kind(&self) -> AgentExecutionKind {
        self.request.kind
    }

    #[must_use]
    pub(crate) fn deadline_unix_millis(&self) -> i64 {
        self.verified.command().deadline_unix_millis
    }

    #[must_use]
    pub(super) fn is_governed(&self) -> bool {
        self.verified.command().security_context_ref.is_some()
    }

    pub(crate) fn ensure_lease_running(&self) -> Result<(), ClaimLeaseError> {
        self.lease.ensure_running()
    }

    pub(crate) fn bind_sandbox_stop(
        &mut self,
        delivery: Option<Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>>,
    ) -> Result<(), crate::protocol::ProtocolError> {
        if let Some(delivery) = delivery {
            let context = self.runtime_context.as_ref().ok_or(
                crate::protocol::ProtocolError::AuthorizationFailed(
                    "sandbox stop authority is unavailable",
                ),
            )?;
            self.sandbox_stop = Some(Box::new(crate::sandbox::dispatch::BoundSandboxStop::new(
                delivery,
                context.sandbox_stop_authority(&self.verified)?,
            )));
        }
        Ok(())
    }

    pub(crate) async fn check_lease_now(self) -> (Self, Result<(), ClaimLeaseError>) {
        let Self {
            delivery,
            verified,
            request,
            publisher,
            lease,
            permit,
            runtime_context,
            session,
            checkpoint,
            sandbox_stop,
        } = self;
        let result = lease.check_now().await;
        (
            Self {
                delivery,
                verified,
                request,
                publisher,
                lease,
                permit,
                runtime_context,
                session,
                checkpoint,
                sandbox_stop,
            },
            result,
        )
    }

    #[must_use]
    pub(crate) fn lease_state_probe(&self) -> ClaimLeaseStateProbe {
        self.lease.state_probe()
    }

    #[expect(
        clippy::too_many_lines,
        reason = "Keep the single-use authority transfer and all recovery outcomes in one phase"
    )]
    pub(crate) async fn assemble_native<A: NativeAgentAssembler>(
        self,
        assembler: &A,
    ) -> AgentNativeAssemblyOutcome<C, A::Completion> {
        let Self {
            delivery,
            verified,
            request,
            publisher,
            mut lease,
            permit,
            mut runtime_context,
            mut session,
            mut checkpoint,
            sandbox_stop,
        } = self;
        let (Some(runtime_context_authority), Some(session_authority)) =
            (runtime_context.take(), session.take())
        else {
            return AgentNativeAssemblyOutcome::Failed {
                run: Box::new(Self {
                    delivery,
                    verified,
                    request,
                    publisher,
                    lease,
                    permit,
                    runtime_context,
                    session,
                    checkpoint,
                    sandbox_stop,
                }),
                error: crate::agents::runtime::NativeAgentAssemblyError::new(
                    crate::agents::runtime::NativeAgentAssemblyErrorCode::InvalidConfiguration,
                    "the authorized runtime/session grants are unavailable",
                ),
            };
        };
        let pipeline_trace_v1 =
            publisher.has_server_capability(crate::protocol::capabilities::CAP_PIPELINE_TRACE_V1);
        let pipeline_state_writers_v1 = publisher
            .has_server_capability(crate::protocol::capabilities::CAP_PIPELINE_STATE_WRITERS_V1);
        let command_binding =
            match AuthorizedNativeCommandBinding::from_verified(&verified, &request) {
                Ok(binding) => binding
                    .with_pipeline_trace_v1(pipeline_trace_v1)
                    .with_pipeline_state_writers_v1(pipeline_state_writers_v1),
                Err(error) => {
                    return AgentNativeAssemblyOutcome::Failed {
                        run: Box::new(Self {
                            delivery,
                            verified,
                            request,
                            publisher,
                            lease,
                            permit,
                            runtime_context,
                            session,
                            checkpoint,
                            sandbox_stop,
                        }),
                        error,
                    };
                }
            };
        // Remote MCP calls of this run carry a delegation assertion that Main
        // mints under the live claim (ADR-0044 decision 4). A governed run
        // requires one: a call it cannot sign is refused.
        command_binding.egress().bind_assertions(
            elitea_agent_runtime::remote_assertion::DelegationAssertions::new(
                Arc::new(lease.state_probe()),
                verified.command().security_context_ref.is_some(),
            ),
        );
        let state_writer_lease = Arc::new(lease.state_probe());
        let run_caps = Arc::clone(command_binding.run_caps());
        let assembly = AuthorizedNativeAssembly::from_authorized(
            &request,
            runtime_context_authority,
            session_authority,
            state_writer_lease,
            command_binding,
        );
        let assembly_result = lease
            .run_cancellation_safe_phase(async {
                let assembly = assembly.bind_sandbox(&verified)?;
                match checkpoint.take() {
                    Some(NativeCheckpointAuthorization::Model(authorization)) => assembler
                        .assemble_checkpoint(assembly)
                        .await?
                        .authorize_lifecycle(authorization),
                    Some(NativeCheckpointAuthorization::Node(authorization)) => assembler
                        .assemble_node_checkpoint(assembly, &authorization)
                        .await?
                        .authorize_node_lifecycle(authorization),
                    None => assembler.assemble(assembly).await,
                }
            })
            .await;
        let run = Self {
            delivery,
            verified,
            request,
            publisher,
            lease,
            permit,
            runtime_context,
            session,
            checkpoint,
            sandbox_stop,
        };
        match assembly_result {
            Ok(Ok(assembled_invocation)) => {
                AgentNativeAssemblyOutcome::Assembled(Box::new(AssembledAuthorizedAgentRun {
                    run,
                    assembled: assembled_invocation,
                    run_caps,
                }))
            }
            Ok(Err(error)) => AgentNativeAssemblyOutcome::Failed {
                run: Box::new(run),
                error,
            },
            Err(error) => AgentNativeAssemblyOutcome::Lease {
                run: Box::new(run),
                error,
            },
        }
    }

    pub(crate) async fn select_native_completion<S: NativeAgentCompletionSelector>(
        self,
        selector: S,
        static_pause: bool,
    ) -> (
        Self,
        Result<
            Result<
                crate::agents::events::CompletedAgentBrowserOutput,
                crate::agents::runtime::NativeAgentAssemblyError,
            >,
            ClaimLeaseError,
        >,
    ) {
        let Self {
            delivery,
            verified,
            request,
            publisher,
            mut lease,
            permit,
            runtime_context,
            session,
            checkpoint,
            sandbox_stop,
        } = self;
        let selection_result = lease
            .run_cancellation_safe_phase(async move {
                if static_pause {
                    selector.select_static_pause().await
                } else {
                    selector.select().await
                }
            })
            .await;
        (
            Self {
                delivery,
                verified,
                request,
                publisher,
                lease,
                permit,
                runtime_context,
                session,
                checkpoint,
                sandbox_stop,
            },
            selection_result,
        )
    }

    pub(crate) async fn publish_progress(
        &mut self,
        event: crate::protocol::elitea::runtime::v1::NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        self.publisher
            .publish(&self.verified, event, occurred_at_unix_millis)
            .await
    }

    /// The terminal notice for an MCP server that demanded authorization while
    /// the agent was being assembled (#982).
    ///
    /// `None` when this run cannot carry one — a command without the agent
    /// capability, or without the thread the conversation is projected onto.
    /// The caller then keeps the ordinary failure terminal.
    pub(crate) fn assembly_authorization_notice(
        &self,
        requirement: &crate::toolkits::DelegatedAuthorizationRequirement,
        occurred_at: chrono::DateTime<chrono::Utc>,
    ) -> Option<crate::protocol::elitea::runtime::v1::NodeEventV1> {
        let command = self.verified.command();
        let crate::protocol::elitea::runtime::v1::worker_command_v1::CapabilityCommand::AgentExecution(
            agent,
        ) = command.capability_command.as_ref()?
        else {
            return None;
        };
        let thread_id = self.request.payload.thread_id.as_deref()?;
        let execution_generation = self
            .request
            .payload
            .execution_generation
            .clone()
            .unwrap_or_else(|| command.generation.to_string());
        crate::agents::events::delegated_authorization_assembly_notice(
            &crate::agents::events::AssemblyNoticeIdentity {
                stream_id: &agent.client_stream_id,
                message_id: &agent.client_message_id,
                sio_event: &agent.sio_event,
                execution_generation: &execution_generation,
                thread_id,
            },
            requirement,
            occurred_at,
        )
        .ok()
    }

    /// The notice frame of a delegation refused while the agent was being
    /// assembled (a pipeline node running a saved pipeline its caller may not
    /// delegate to, #2218). `None` when this run cannot carry one; the caller
    /// then keeps the ordinary failure terminal.
    pub(crate) fn assembly_delegation_notice(
        &self,
        notice: &elitea_agent_runtime::delegation::DelegationNotice,
        occurred_at: chrono::DateTime<chrono::Utc>,
    ) -> Option<crate::protocol::elitea::runtime::v1::NodeEventV1> {
        let command = self.verified.command();
        let crate::protocol::elitea::runtime::v1::worker_command_v1::CapabilityCommand::AgentExecution(
            agent,
        ) = command.capability_command.as_ref()?
        else {
            return None;
        };
        let execution_generation = self
            .request
            .payload
            .execution_generation
            .clone()
            .unwrap_or_else(|| command.generation.to_string());
        crate::agents::events::assembly_delegation_notice(
            &crate::agents::events::AssemblyNoticeIdentity {
                stream_id: &agent.client_stream_id,
                message_id: &agent.client_message_id,
                sio_event: &agent.sio_event,
                execution_generation: &execution_generation,
                thread_id: self
                    .request
                    .payload
                    .thread_id
                    .as_deref()
                    .unwrap_or_default(),
            },
            notice,
            occurred_at,
        )
        .ok()
    }

    /// When the text batch the publisher holds is due, if it holds one.
    pub(crate) fn held_progress_deadline(&self) -> Option<tokio::time::Instant> {
        self.publisher.held_deadline()
    }

    /// Send the text batch the publisher holds, if it holds one.
    pub(crate) async fn flush_held_progress(
        &mut self,
    ) -> Result<Option<AgentProgressPublishOutcome>, AgentProgressPublishError> {
        self.publisher.flush_held(&self.verified).await
    }

    pub(crate) async fn publish_full_message(
        &mut self,
        event: crate::protocol::elitea::runtime::v1::NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        self.publisher
            .publish_full_message(&self.verified, event, occurred_at_unix_millis)
            .await
    }

    pub(crate) async fn publish_result_event(
        &mut self,
        event: crate::protocol::elitea::runtime::v1::NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        self.publisher
            .publish_result_event(&self.verified, event, occurred_at_unix_millis)
            .await
    }

    pub(crate) async fn publish_pause_progress(
        &mut self,
        event: crate::protocol::elitea::runtime::v1::NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        self.publisher
            .publish_pause_progress(&self.verified, event, occurred_at_unix_millis)
            .await
    }

    pub(crate) async fn resume_pending_progress(
        &mut self,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        self.publisher.resume_pending().await
    }

    pub(super) async fn finish_terminal<R, RC>(
        self,
        selection: FreshAgentTerminalSelection,
        occurred_at_unix_millis: i64,
        control: Arc<AgentControlClient<R>>,
        retirer: Arc<CommandRetirer<RC>>,
        recovery_config: AgentTerminalRecoveryConfig,
    ) -> AgentAuthorizedLifecycleCompletion
    where
        C: AgentTerminalReplay,
        R: ControlRpc + 'static,
        RC: CommandRetirementClient + 'static,
    {
        let Self {
            delivery,
            verified,
            request,
            publisher,
            lease,
            permit: _,
            runtime_context: _,
            session: _,
            checkpoint: _,
            sandbox_stop,
        } = self;
        let execution_kind = request.kind;
        let result = Box::pin(async {
            if matches!(
                selection,
                FreshAgentTerminalSelection::Failure(
                    crate::protocol::output::RuntimeFailureKind::Cancelled
                )
            ) && let Some(stop) = &sandbox_stop
                && !Box::pin(stop.confirmed()).await
            {
                return Err(("sandbox.stop_delivery_pending", true));
            }
            tracing::info!(event = "agent_terminal_output_started");
            let terminal = publisher
                .finish_terminal(
                    &verified,
                    selection,
                    occurred_at_unix_millis,
                    &lease,
                    recovery_config,
                )
                .await
                .map_err(|error| (error.code(), error.retryable()))?;
            let sequence = terminal.frame.sequence;
            tracing::info!(event = "agent_terminal_output_acknowledged", sequence);
            tracing::info!(event = "agent_settlement_started");
            let receipt = control
                .prepare_agent_settlement(terminal.acknowledged)
                .await
                .map_err(|error| ("agent_lifecycle.settlement_failed", error.retryable()))?;
            tracing::info!(event = "agent_settlement_prepared");
            let settlement_receipt_id = receipt.receipt_id().to_owned();
            tracing::info!(event = "agent_command_retirement_started");
            retirer
                .retire_agent_command(delivery, &verified, receipt.into())
                .await
                .map_err(|error| (error.code(), error.retryable()))?;
            tracing::info!(event = "agent_command_retirement_completed");
            Ok::<_, (&'static str, bool)>((sequence, settlement_receipt_id))
        })
        .await;

        if let Err(error) = lease.close().await {
            tracing::warn!(
                error_code = error.code().as_str(),
                "claim lease supervision ended after authorized agent finalization"
            );
        }
        match result {
            Ok((sequence, settlement_receipt_id)) => AgentAuthorizedLifecycleCompletion::settled(
                execution_kind,
                sequence,
                settlement_receipt_id,
            ),
            Err((code, retryable)) => AgentAuthorizedLifecycleCompletion::recovery_required(
                execution_kind,
                code,
                retryable,
            ),
        }
    }

    pub(super) async fn close_no_ack(
        self,
        code: &'static str,
        retryable: bool,
    ) -> AgentAuthorizedLifecycleCompletion {
        let execution_kind = self.request.kind;
        if let Err(error) = self.lease.close().await {
            tracing::warn!(
                error_code = error.code().as_str(),
                "claim lease supervision ended while retaining an agent command for recovery"
            );
        }
        AgentAuthorizedLifecycleCompletion::recovery_required(execution_kind, code, retryable)
    }

    /// Stop local lease renewal without releasing the claim on Main, returning
    /// the un-retired delivery and verified command for immediate in-process
    /// node recovery or cancellation handling.
    pub(super) async fn close_node_recovery_suspended(self) -> AgentAuthorizedLifecycleCompletion {
        let Self {
            delivery,
            verified,
            request,
            publisher,
            lease,
            permit: _,
            runtime_context: _,
            session: _,
            checkpoint: _,
            sandbox_stop: _,
        } = self;
        let execution_kind = request.kind;
        let cursor = publisher.cursor_handoff();
        if let Err(error) = lease.close().await {
            tracing::warn!(
                error_code = error.code().as_str(),
                "claim lease supervision ended while handing off a suspended node recovery run"
            );
        }
        drop(publisher);
        AgentAuthorizedLifecycleCompletion::node_recovery_suspended(
            execution_kind,
            delivery,
            verified,
            cursor,
        )
    }
}

#[cfg(test)]
impl AuthorizedAgentRun {
    /// The claim a recovered start of this run would report under.
    pub(crate) fn test_claim_parts(
        &self,
    ) -> (
        crate::protocol::elitea::runtime::v1::ExecutionIdentityV1,
        crate::protocol::elitea::runtime::v1::ExecutionFenceV1,
    ) {
        let (identity, fence) = self.output_authority.claim_parts();
        (identity.clone(), fence.clone())
    }

    pub(crate) fn into_test_cleanup(self) -> (AgentExecutionRequest, ClaimLeaseMonitor) {
        (self.request, self.lease)
    }

    pub(crate) fn into_test_delivery_and_verified(self) -> (CommandDelivery, VerifiedAgentCommand) {
        (self.delivery, self.verified)
    }
}

/// Request-free cleanup ownership for an authorization RPC with unknown effect.
///
/// The accepted claim can no longer create output or submission authority. The
/// empty spool lock remains owned until lease shutdown completes, while the
/// supervisor retains capacity and the command remains deliberately unacknowledged.
#[allow(dead_code)] // Consumed by the next supervised authorization coordinator.
pub(crate) struct AgentAuthorizationUnknown {
    execution_kind: AgentExecutionKind,
    authority: InvocationAuthorizationNoAckAuthority,
    output: PreparedAgentOutput,
    lease: ClaimLeaseMonitor,
    error: AgentControlError,
}

impl AgentAuthorizationUnknown {
    #[must_use]
    #[allow(dead_code)] // Used by the next supervised authorization coordinator.
    pub(crate) const fn error(&self) -> &AgentControlError {
        &self.error
    }

    /// Close only local authority after an unknown authorization effect.
    ///
    /// No terminal, settlement, or command retirement authority is returned.
    #[allow(dead_code)] // Used by the next supervised authorization coordinator.
    pub(crate) async fn close_no_ack(self) -> AgentAuthorizationUnknownCompletion {
        let Self {
            execution_kind,
            authority,
            output,
            lease,
            error,
        } = self;
        let lease_error = lease.close().await.err();
        drop(output);
        drop(authority);
        AgentAuthorizationUnknownCompletion {
            execution_kind,
            authorization_error: error,
            lease_error,
        }
    }
}

/// Data-free disposition retained after local unknown-effect cleanup.
#[allow(dead_code)] // Returned by the next supervised authorization coordinator.
pub(crate) struct AgentAuthorizationUnknownCompletion {
    execution_kind: AgentExecutionKind,
    authorization_error: AgentControlError,
    lease_error: Option<ClaimLeaseError>,
}

#[allow(dead_code)] // Read by the next supervised authorization coordinator.
impl AgentAuthorizationUnknownCompletion {
    #[must_use]
    pub(crate) const fn execution_kind(&self) -> AgentExecutionKind {
        self.execution_kind
    }

    #[must_use]
    pub(crate) const fn authorization_error(&self) -> &AgentControlError {
        &self.authorization_error
    }

    #[must_use]
    pub(crate) const fn lease_error(&self) -> Option<&ClaimLeaseError> {
        self.lease_error.as_ref()
    }
}

/// Claim authority retained when the immediate lease boundary itself supplies
/// a canonical pre-invocation terminal cause such as durable Stop.
pub struct PreInvocationTerminal {
    #[allow(dead_code)] // Consumed by the next output-coordination slice.
    delivery: CommandDelivery,
    #[allow(dead_code)] // Consumed by the next output-coordination slice.
    verified: VerifiedAgentCommand,
    #[allow(dead_code)] // Consumed by the next output-coordination slice.
    output_authority: AgentExecutionOutputAuthority,
    #[allow(dead_code)] // Consumed by the next output-coordination slice.
    output_spool: PreparedAgentOutput,
    #[allow(dead_code)] // Consumed by the next output-coordination slice.
    reservation: InvocationReservation,
    #[allow(dead_code)] // Consumed by the next output-coordination slice.
    lease: ClaimLeaseMonitor,
    cause: PreInvocationTerminalCause,
}

impl PreInvocationTerminal {
    #[must_use]
    pub const fn cause(&self) -> &PreInvocationTerminalCause {
        &self.cause
    }

    pub(super) fn into_failure_terminal(self) -> (AgentFailureTerminal, InvocationReservation) {
        (
            AgentFailureTerminal {
                delivery: self.delivery,
                verified: self.verified,
                output_authority: self.output_authority,
                output: self.output_spool,
                lease: self.lease,
                proposed_failure: self.cause.runtime_failure_kind(),
                next_sequence_override: None,
            },
            self.reservation,
        )
    }

    #[cfg(test)]
    pub(crate) fn into_test_parts(
        self,
    ) -> (
        CommandDelivery,
        VerifiedAgentCommand,
        AgentExecutionOutputAuthority,
        PreparedAgentOutput,
        InvocationReservation,
        ClaimLeaseMonitor,
        PreInvocationTerminalCause,
    ) {
        (
            self.delivery,
            self.verified,
            self.output_authority,
            self.output_spool,
            self.reservation,
            self.lease,
            self.cause,
        )
    }
}

/// Sealed pre-authorization failure state consumed only by output delivery.
///
/// The type exposes neither request input nor fence material. Keeping delivery,
/// command, output and lease ownership together prevents a terminal from being
/// published or retired under another admitted invocation. Capacity remains
/// with either the pre-invocation caller or the process supervisor.
pub(crate) struct AgentFailureTerminal {
    pub(super) delivery: CommandDelivery,
    pub(super) verified: VerifiedAgentCommand,
    pub(super) output_authority: AgentExecutionOutputAuthority,
    pub(super) output: PreparedAgentOutput,
    pub(super) lease: ClaimLeaseMonitor,
    pub(super) proposed_failure: crate::protocol::output::RuntimeFailureKind,
    pub(super) next_sequence_override: Option<u64>,
}

#[cfg(test)]
impl AgentFailureTerminal {
    pub(crate) fn into_test_cleanup(
        self,
    ) -> (
        AgentExecutionKind,
        crate::protocol::output::RuntimeFailureKind,
        ClaimLeaseMonitor,
    ) {
        (self.verified.kind(), self.proposed_failure, self.lease)
    }
}

/// Canonical terminal cause observed before the durable invocation fence.
#[derive(Debug)]
pub enum PreInvocationTerminalCause {
    Cancelled(ClaimLeaseError),
    InputContent(InputContentError),
    InputProtocol(ProtocolError),
    DeadlineExceeded,
}

impl PreInvocationTerminalCause {
    /// Stable low-cardinality category for logs and metrics.
    #[must_use]
    pub const fn code(&self) -> &'static str {
        match self {
            Self::Cancelled(_) => "agent_preparation.cancelled",
            Self::InputContent(error) => error.code(),
            Self::InputProtocol(ProtocolError::InvalidInput(_)) => "agent_input.invalid_input",
            Self::InputProtocol(
                ProtocolError::ResourceExhausted(_) | ProtocolError::InputFieldLimit { .. },
            ) => "agent_input.resource_exhausted",
            Self::InputProtocol(ProtocolError::IncompatibleVersion(_)) => {
                "agent_input.incompatible_version"
            }
            Self::InputProtocol(ProtocolError::UnsupportedCapability(_)) => {
                "agent_input.unsupported_capability"
            }
            Self::InputProtocol(ProtocolError::AuthorizationFailed(_)) => {
                "agent_input.authorization_failed"
            }
            Self::DeadlineExceeded => "agent_preparation.deadline_exceeded",
        }
    }

    #[must_use]
    pub const fn runtime_failure_kind(&self) -> crate::protocol::output::RuntimeFailureKind {
        use crate::protocol::output::RuntimeFailureKind;
        match self {
            Self::Cancelled(_) => RuntimeFailureKind::Cancelled,
            Self::DeadlineExceeded => RuntimeFailureKind::DeadlineExceeded,
            Self::InputContent(InputContentError::InvalidInput(_))
            | Self::InputProtocol(ProtocolError::InvalidInput(_)) => {
                RuntimeFailureKind::InvalidInput
            }
            Self::InputProtocol(ProtocolError::InputFieldLimit { field, .. }) => {
                RuntimeFailureKind::ExecutionInputFieldLimit(*field)
            }
            Self::InputContent(InputContentError::ResourceExhausted(_))
            | Self::InputProtocol(ProtocolError::ResourceExhausted(_)) => {
                RuntimeFailureKind::ExecutionInputLimit
            }
            Self::InputContent(InputContentError::AuthorizationFailed(_))
            | Self::InputProtocol(ProtocolError::AuthorizationFailed(_)) => {
                RuntimeFailureKind::AuthorizationFailed
            }
            Self::InputProtocol(ProtocolError::IncompatibleVersion(_)) => {
                RuntimeFailureKind::IncompatibleVersion
            }
            Self::InputProtocol(ProtocolError::UnsupportedCapability(_)) => {
                RuntimeFailureKind::UnsupportedCapability
            }
            Self::InputContent(
                InputContentError::DependencyUnavailable(_)
                | InputContentError::Transport(_)
                | InputContentError::Timeout(_),
            ) => RuntimeFailureKind::DependencyUnavailable,
            Self::InputContent(InputContentError::InvalidConfiguration(_)) => {
                RuntimeFailureKind::Internal
            }
        }
    }
}

impl fmt::Display for PreInvocationTerminalCause {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Cancelled(error) => error.fmt(formatter),
            Self::InputContent(error) => {
                write!(formatter, "agent input materialization failed: {error}")
            }
            Self::InputProtocol(error) => {
                write!(formatter, "agent input validation failed: {error}")
            }
            Self::DeadlineExceeded => {
                formatter.write_str("the agent command deadline was exceeded before invocation")
            }
        }
    }
}

impl std::error::Error for PreInvocationTerminalCause {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Cancelled(error) => Some(error),
            Self::InputContent(error) => Some(error),
            Self::InputProtocol(error) => Some(error),
            Self::DeadlineExceeded => None,
        }
    }
}

/// Prepare one routed fresh agent command through typed input, without crossing
/// the durable invocation fence.
///
/// # Errors
///
/// Returns typed admission/control/lease/input/deadline failures. Any returned
/// error owns no output or command retirement authority; the command remains
/// unacknowledged for recovery. Durable cancellation is instead returned as a
/// `PreInvocationTerminal` carrying its exact output authority.
pub async fn prepare_fresh_agent_invocation<R>(
    fresh: EmptyAgentOutput,
    control: Arc<AgentControlClient<R>>,
    admission: &InvocationAdmission,
    input: &InputContentClient,
    config: AgentPreparationConfig,
) -> Result<AgentPreparationOutcome, AgentPreparationError>
where
    R: ControlRpc + 'static,
{
    Box::pin(prepare_fresh_agent_invocation_with(
        fresh,
        control,
        admission,
        input,
        Arc::new(SystemUnixMillisClock),
        config,
    ))
    .await
}

pub(crate) async fn prepare_fresh_agent_invocation_with<R, K, I>(
    fresh: EmptyAgentOutput,
    control: Arc<AgentControlClient<R>>,
    admission: &InvocationAdmission,
    input: &I,
    clock: Arc<K>,
    config: AgentPreparationConfig,
) -> Result<AgentPreparationOutcome, AgentPreparationError>
where
    R: ControlRpc + 'static,
    K: UnixMillisClock,
    I: AgentInputMaterializer,
{
    let kind = fresh.execution_kind();
    let (fresh, output_spool) = fresh.into_parts();
    let (delivery, verified, claim) = fresh.into_parts();
    let command = verified.command();
    let span = tracing::info_span!(
        "agent.prepare",
        execution_kind = ?kind,
        tenant_id = %command.tenant_id,
        resource_project_id = %command.resource_project_id,
        execution_id = %command.execution_id,
        generation = command.generation,
        command_id = %command.command_id,
        stage = tracing::field::Empty,
        outcome = tracing::field::Empty,
        error_code = tracing::field::Empty,
    );
    Box::pin(
        async move {
            let reservation = match admission.reserve().await {
                Ok(reservation) => reservation,
                Err(error) if error.retryable() => {
                    tracing::Span::current().record("outcome", "retry_later_noack");
                    tracing::Span::current().record("error_code", error.code().as_str());
                    return Ok(AgentPreparationOutcome::RetryLaterNoAck);
                }
                Err(error) => return preparation_error(AgentPreparationError::Admission(error)),
            };
            tracing::Span::current().record("stage", "begin_execution");
            tracing::info!(event = "agent_preparation_begin_started");
            let preparing = match control.begin_agent_execution(claim).await {
                Ok(BeginAgentExecution::Preparing(preparing)) => {
                    tracing::info!(event = "agent_preparation_begin_accepted");
                    preparing
                }
                Ok(BeginAgentExecution::AlreadyStarted(_)) => {
                    tracing::Span::current().record("outcome", "recovery_required_noack");
                    tracing::warn!(
                        event = "agent_preparation_recovery_required",
                        result_code = "agent_preparation.already_started",
                        retryable = true,
                    );
                    return Ok(AgentPreparationOutcome::RecoveryRequiredNoAck);
                }
                Err(error) => return preparation_error(AgentPreparationError::BeginControl(error)),
            };

            let starting = preparing.start_lease_monitor();
            let mut lease = ClaimLeaseMonitor::start(
                Arc::clone(&control),
                starting,
                Arc::clone(&clock),
                config.lease,
            );
            tracing::Span::current().record("stage", "lease_activation");
            tracing::info!(event = "agent_preparation_lease_activation_started");
            let execution = match lease.activate().await {
                ClaimLeaseActivation::Active(execution) => {
                    tracing::info!(event = "agent_preparation_lease_active");
                    execution
                }
                ClaimLeaseActivation::Inactive { execution, error }
                    if is_terminal_lease(&error) =>
                {
                    tracing::Span::current().record("outcome", "pre_invocation_terminal");
                    tracing::Span::current().record("error_code", error.code().as_str());
                    return Ok(AgentPreparationOutcome::PreInvocationTerminal(Box::new(
                        PreInvocationTerminal {
                            delivery,
                            verified,
                            output_authority: execution.into_output_authority(),
                            output_spool,
                            reservation,
                            lease,
                            cause: PreInvocationTerminalCause::Cancelled(error),
                        },
                    )));
                }
                ClaimLeaseActivation::Inactive { error, .. }
                | ClaimLeaseActivation::Unavailable(error) => {
                    return preparation_error(AgentPreparationError::Lease(error));
                }
            };
            Box::pin(
                ActiveAgentPreparation {
                    kind,
                    delivery,
                    verified,
                    output_spool,
                    execution,
                    reservation,
                    lease,
                }
                .materialize(input, clock.as_ref()),
            )
            .await
        }
        .instrument(span),
    )
    .await
}

/// How a refused security context ends preparation.
enum SecurityContextStep {
    /// A terminal once the final lease check confirms it.
    AfterFinalLease(PreInvocationTerminalCause),
    /// A terminal now (the lease already ended).
    Terminal(PreInvocationTerminalCause),
    Failed(AgentPreparationError),
}

struct ActiveAgentPreparation {
    kind: AgentExecutionKind,
    delivery: CommandDelivery,
    verified: VerifiedAgentCommand,
    output_spool: PreparedAgentOutput,
    execution: LeaseMonitoredAgentExecution,
    reservation: InvocationReservation,
    lease: ClaimLeaseMonitor,
}

impl ActiveAgentPreparation {
    async fn materialize<I, K>(
        mut self,
        input: &I,
        clock: &K,
    ) -> Result<AgentPreparationOutcome, AgentPreparationError>
    where
        I: AgentInputMaterializer,
        K: UnixMillisClock,
    {
        match deadline_exceeded(&self.verified, clock) {
            Ok(true) => {
                return self
                    .terminal_after_final_lease(PreInvocationTerminalCause::DeadlineExceeded)
                    .await;
            }
            Ok(false) => {}
            Err(error) => return preparation_error(error),
        }
        tracing::Span::current().record("stage", "security_context");
        match self.attach_security_context(input).await {
            Ok(()) => {}
            Err(SecurityContextStep::AfterFinalLease(cause)) => {
                return self.terminal_after_final_lease(cause).await;
            }
            Err(SecurityContextStep::Terminal(cause)) => return Ok(self.terminal(cause)),
            Err(SecurityContextStep::Failed(error)) => return preparation_error(error),
        }
        tracing::Span::current().record("stage", "input_materialization");
        tracing::info!(event = "agent_preparation_input_started");
        let materialized = match self
            .lease
            .run_pre_invocation(input.materialize(&self.execution))
            .await
        {
            Ok(Ok(materialized)) => {
                tracing::info!(event = "agent_preparation_input_materialized");
                materialized
            }
            Ok(Err(error)) => {
                tracing::warn!(
                    event = "agent_preparation_input_failed",
                    error_code = error.code(),
                    retryable = error.retryable(),
                );
                return self
                    .terminal_after_final_lease(PreInvocationTerminalCause::InputContent(error))
                    .await;
            }
            Err(error) if is_terminal_lease(&error) => {
                return Ok(self.terminal(PreInvocationTerminalCause::Cancelled(error)));
            }
            Err(error) => return preparation_error(AgentPreparationError::Lease(error)),
        };
        let request = match self.request_from(materialized.as_bytes()) {
            Ok((request, grant, orchestrator)) => {
                self.verified.attach_unattended_grant(grant);
                self.verified.attach_orchestrator_config(orchestrator);
                request
            }
            Err(error) => {
                return self
                    .terminal_after_final_lease(PreInvocationTerminalCause::InputProtocol(error))
                    .await;
            }
        };
        match self.lease.ensure_running() {
            Ok(()) => {}
            Err(error) if is_terminal_lease(&error) => {
                return Ok(self.terminal(PreInvocationTerminalCause::Cancelled(error)));
            }
            Err(error) => return preparation_error(AgentPreparationError::Lease(error)),
        }
        match deadline_exceeded(&self.verified, clock) {
            Ok(true) => {
                return self
                    .terminal_after_final_lease(PreInvocationTerminalCause::DeadlineExceeded)
                    .await;
            }
            Ok(false) => {}
            Err(error) => return preparation_error(error),
        }
        tracing::Span::current().record("outcome", "prepared");
        tracing::info!(event = "agent_preparation_completed");
        Ok(AgentPreparationOutcome::Prepared(Box::new(
            PreparedAgentInvocation {
                delivery: self.delivery,
                verified: self.verified,
                request,
                output_spool: self.output_spool,
                execution: self.execution,
                reservation: self.reservation,
                lease: self.lease,
            },
        )))
    }

    /// Fetch, verify and attach a governed command's security context
    /// (ADR-0039, #1115) before any input is read; a legacy command is
    /// untouched. Every refusal fails the execution closed.
    async fn attach_security_context<I>(&mut self, input: &I) -> Result<(), SecurityContextStep>
    where
        I: AgentInputMaterializer,
    {
        let fetched = self
            .lease
            .run_pre_invocation(input.materialize_security_context(&self.execution))
            .await;
        let error = match fetched {
            Ok(Ok(Some(context))) => {
                self.execution.attach_security_context(Arc::new(context));
                return Ok(());
            }
            Ok(Ok(None)) if self.execution.security_context_reference().is_none() => {
                return Ok(());
            }
            // A governed command whose context did not come back.
            Ok(Ok(None)) => InputContentError::AuthorizationFailed(
                "the governed security context is unavailable",
            ),
            Ok(Err(error)) => error,
            Err(error) if is_terminal_lease(&error) => {
                return Err(SecurityContextStep::Terminal(
                    PreInvocationTerminalCause::Cancelled(error),
                ));
            }
            Err(error) => {
                return Err(SecurityContextStep::Failed(AgentPreparationError::Lease(
                    error,
                )));
            }
        };
        tracing::warn!(
            event = "agent_preparation_security_context_failed",
            error_code = error.code(),
            retryable = error.retryable(),
        );
        Err(SecurityContextStep::AfterFinalLease(
            PreInvocationTerminalCause::InputContent(error),
        ))
    }

    fn request_from(
        &self,
        raw: &[u8],
    ) -> Result<
        (
            AgentExecutionRequest,
            Option<crate::agents::unattended::UnattendedGrant>,
            Option<crate::agents::orchestrator::OrchestratorConfig>,
        ),
        ProtocolError,
    > {
        let message = parse_agent_execution_input(raw)?;
        let binding = agent_input_binding(&self.execution)?;
        crate::agents::protocol::request_with_attachments_from(message, self.kind, binding)
    }

    async fn terminal_after_final_lease(
        self,
        proposed: PreInvocationTerminalCause,
    ) -> Result<AgentPreparationOutcome, AgentPreparationError> {
        let cause = match self.lease.check_now().await {
            Ok(()) => proposed,
            Err(error) if is_terminal_lease(&error) => PreInvocationTerminalCause::Cancelled(error),
            Err(error) => return preparation_error(AgentPreparationError::Lease(error)),
        };
        Ok(self.terminal(cause))
    }

    fn terminal(self, cause: PreInvocationTerminalCause) -> AgentPreparationOutcome {
        pre_invocation_terminal(
            self.delivery,
            self.verified,
            self.output_spool,
            self.execution,
            self.reservation,
            self.lease,
            cause,
        )
    }
}

fn deadline_exceeded<K: UnixMillisClock>(
    verified: &VerifiedAgentCommand,
    clock: &K,
) -> Result<bool, AgentPreparationError> {
    let now = clock.now_unix_millis();
    if now <= 0 {
        return Err(AgentPreparationError::Clock(
            "the wall clock cannot validate the agent command deadline",
        ));
    }
    let deadline = verified.command().deadline_unix_millis;
    Ok(deadline <= now)
}

fn agent_input_binding(
    execution: &LeaseMonitoredAgentExecution,
) -> Result<AgentInputBinding, ProtocolError> {
    input_binding_from_parts(
        execution.input_bundle(),
        execution.input_bundle_ref(),
        execution.request_entry(),
    )
}

pub(super) fn input_binding_from_parts(
    bundle: &crate::protocol::elitea::runtime::v1::ExecutionInputBundleV1,
    bundle_reference: &crate::protocol::elitea::runtime::v1::ExecutionInputBundleReferenceV1,
    request: &crate::protocol::elitea::runtime::v1::ExecutionInputEntryV1,
) -> Result<AgentInputBinding, ProtocolError> {
    let content = request.content.as_ref().ok_or(ProtocolError::InvalidInput(
        "the agent request content binding is missing",
    ))?;
    Ok(AgentInputBinding {
        input_bundle_id: bundle.input_bundle_id.clone(),
        input_bundle_digest: sha256_bytes(bundle_reference.digest.as_ref())?,
        request_entry_id: request.entry_id.clone(),
        request_immutable_version: request.immutable_version.clone(),
        request_content_digest: sha256_bytes(content.digest.as_ref())?,
    })
}

fn sha256_bytes(value: Option<&DigestV1>) -> Result<[u8; 32], ProtocolError> {
    let value = value.ok_or(ProtocolError::InvalidInput(
        "the agent input digest binding is missing",
    ))?;
    if value.algorithm != DigestAlgorithmV1::Sha256 as i32 {
        return Err(ProtocolError::InvalidInput(
            "the agent input digest binding is malformed",
        ));
    }
    value
        .value
        .as_slice()
        .try_into()
        .map_err(|_| ProtocolError::InvalidInput("the agent input digest binding is malformed"))
}

fn is_terminal_lease(error: &ClaimLeaseError) -> bool {
    matches!(error, ClaimLeaseError::Cancelled(_))
}

fn pre_invocation_terminal(
    delivery: CommandDelivery,
    verified: VerifiedAgentCommand,
    output_spool: PreparedAgentOutput,
    execution: LeaseMonitoredAgentExecution,
    reservation: InvocationReservation,
    lease: ClaimLeaseMonitor,
    cause: PreInvocationTerminalCause,
) -> AgentPreparationOutcome {
    tracing::Span::current().record("outcome", "pre_invocation_terminal");
    tracing::Span::current().record("error_code", cause.code());
    // These Display implementations contain static, data-free reasons and
    // redact transport causes. Never substitute Debug or the source chain:
    // those may contain connection details or caller-controlled payloads.
    if matches!(
        cause.runtime_failure_kind(),
        crate::protocol::output::RuntimeFailureKind::ExecutionInputLimit
            | crate::protocol::output::RuntimeFailureKind::ExecutionInputFieldLimit(_)
    ) {
        tracing::error!(
            event = "agent_preparation_terminal",
            error_code = cause.code(),
            failure_reason = %cause,
            "agent input exceeds its admission limit before model invocation"
        );
    } else {
        tracing::warn!(
            event = "agent_preparation_terminal",
            error_code = cause.code(),
            failure_reason = %cause,
            "agent execution stopped before model invocation"
        );
    }
    AgentPreparationOutcome::PreInvocationTerminal(Box::new(PreInvocationTerminal {
        delivery,
        verified,
        output_authority: execution.into_output_authority(),
        output_spool,
        reservation,
        lease,
        cause,
    }))
}

fn preparation_error<T>(error: AgentPreparationError) -> Result<T, AgentPreparationError> {
    tracing::Span::current().record("outcome", "error_noack");
    tracing::Span::current().record("error_code", error.code().as_str());
    Err(error)
}

#[derive(Debug)]
#[allow(dead_code)] // Consumed by the recovery lifecycle integration.
pub(crate) enum CheckpointInputError {
    Lease(ClaimLeaseError),
    Content(InputContentError),
    Protocol(ProtocolError),
    DeadlineExceeded,
}

/// Load and parse recovery input without ordinary invocation authorization.
/// The caller retains the lease and inspection for terminal/no-ACK handling.
#[allow(dead_code)]
pub(crate) async fn prepare_checkpoint_input_with_orchestrator<
    I: AgentInputMaterializer,
    K: UnixMillisClock,
>(
    input: &I,
    inspection: &LiveModelCheckpointInspection,
    verified: &VerifiedAgentCommand,
    lease: &mut ClaimLeaseMonitor,
    clock: &K,
) -> Result<
    (
        AgentExecutionRequest,
        Option<crate::agents::unattended::UnattendedGrant>,
        Option<crate::agents::orchestrator::OrchestratorConfig>,
    ),
    CheckpointInputError,
> {
    if !inspection.matches_command(verified) {
        return Err(CheckpointInputError::Protocol(
            ProtocolError::AuthorizationFailed("the recovery input belongs to another command"),
        ));
    }
    check_checkpoint_deadline(verified, clock)?;
    let materialized = lease
        .run_cancellation_safe_phase(input.materialize_checkpoint(inspection))
        .await
        .map_err(CheckpointInputError::Lease)?
        .map_err(CheckpointInputError::Content)?;
    lease
        .check_now()
        .await
        .map_err(CheckpointInputError::Lease)?;
    check_checkpoint_deadline(verified, clock)?;
    let (bundle, reference, entry) = inspection.input_binding_parts();
    let binding = input_binding_from_parts(bundle, reference, entry)
        .map_err(CheckpointInputError::Protocol)?;
    let message = parse_agent_execution_input(materialized.as_bytes())
        .map_err(CheckpointInputError::Protocol)?;
    crate::agents::protocol::request_with_attachments_from(message, verified.kind(), binding)
        .map_err(CheckpointInputError::Protocol)
}

#[allow(dead_code)]
pub(crate) async fn prepare_checkpoint_input<I: AgentInputMaterializer, K: UnixMillisClock>(
    input: &I,
    inspection: &LiveModelCheckpointInspection,
    verified: &VerifiedAgentCommand,
    lease: &mut ClaimLeaseMonitor,
    clock: &K,
) -> Result<
    (
        AgentExecutionRequest,
        Option<crate::agents::unattended::UnattendedGrant>,
    ),
    CheckpointInputError,
> {
    let (req, grant, _) =
        prepare_checkpoint_input_with_orchestrator(input, inspection, verified, lease, clock)
            .await?;
    Ok((req, grant))
}

fn check_checkpoint_deadline<K: UnixMillisClock>(
    verified: &VerifiedAgentCommand,
    clock: &K,
) -> Result<(), CheckpointInputError> {
    let now = clock.now_unix_millis();
    if now <= 0 {
        return Err(CheckpointInputError::Protocol(ProtocolError::InvalidInput(
            "the runtime clock is malformed",
        )));
    }
    if verified.command().deadline_unix_millis <= now {
        return Err(CheckpointInputError::DeadlineExceeded);
    }
    Ok(())
}
