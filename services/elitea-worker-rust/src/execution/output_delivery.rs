//! No-network encrypted output preflight for fresh agent deliveries.
//!
//! The exact execution spool is opened, exclusively locked, decrypted and
//! restored on Tokio's blocking pool before capacity reservation, Begin, input
//! materialization, or invocation authorization can occur. A pending frame is
//! routed to recovery and can never be converted into fresh business input.

use std::fmt;
use std::future::Future;
use std::path::PathBuf;
use std::pin::Pin;
use std::sync::Arc;

use async_trait::async_trait;
use prost::Message;
use ring::digest;
use tonic::transport::Channel;

use crate::agents::result::AgentResultBinding;
use crate::agents::{AgentExecutionKind, AgentResultArtifact, AgentTerminalState};
use crate::protocol::ProtocolError;
use crate::protocol::command::{VerifiedAgentCommand, VerifiedToolkitExecuteReadCommand};
use crate::protocol::control::{
    AcceptedTerminalClaimRecovery, AgentControlClient, AgentControlError,
    AgentExecutionOutputCursor, AgentProgressCommit, ClaimBoundAgentTerminal,
};
use crate::protocol::elitea::runtime::v1::{
    ExecutionIdentityV1, ExecutionOutputFrameV1, NodeEventV1,
};
use crate::protocol::node_event::encode_current_node_event_json;
use crate::protocol::output::{
    AgentTerminalOutput, RuntimeFailureKind, ValidatedAgentOutputFrameKind,
    build_agent_terminal_output_frame, failure_after_deadline, refused_terminal_replacement,
    restored_terminal_failure_kind,
};
use crate::spool::{
    EncryptedOutputSpool, ExecutionSpoolBinding, SpoolError, SpoolLimits, SpoolMasterKey,
};
use crate::transport::command_bus::{CommandBusError, CommandRetirementClient, CommandRetirer};
use crate::transport::output_grpc::{
    FrameBoundProgressRejection, ProgressReplayDecision, ProgressReplaySession,
};
use crate::transport::{
    ControlRpc, DurablyAckedTerminal, OutputGrpcConfig, OutputGrpcError, OutputGrpcSession,
    OutputProtocolError, PreparedOutputSpool,
};

use super::agent_delivery::{FreshAgentDelivery, OutputRecoveryAgentDelivery};
use super::agent_lease::{
    ClaimLeaseError, ClaimLeaseMonitor, ClaimLeaseMonitorConfig, UnixMillisClock,
};
use super::agent_preparation::{AgentFailureTerminal, PreInvocationTerminal};
use super::delta_batch::{DeltaBatcher, DeltaBatching, Offer, Outgoing, PlainDelta};

const MIN_OUTPUT_SESSIONS: usize = 1;
const MAX_OUTPUT_SESSIONS: usize = 8;

type TerminalFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

/// Stable preflight outcome category without exposing durable frame contents.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AgentOutputPreflightKind {
    Empty,
    TerminalRecovery,
    RecoveryRequiredNoAck,
}

/// Reason an accepted delivery cannot proceed as fresh work.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AgentOutputRecoveryRequiredKind {
    PendingProgress,
    ReconciledStaleProgress,
    /// A plain accepted claim met a pending terminal it cannot settle.
    UnexpectedTerminal,
}

/// Fresh delivery plus a locked, validated, empty output spool.
///
/// This is the only type accepted by fresh preparation. It is intentionally
/// non-cloneable and non-debug so the exclusive spool owner cannot be copied.
pub struct EmptyAgentOutput {
    fresh: FreshAgentDelivery,
    output: PreparedAgentOutput,
}

/// Recovery-only claim plus an exclusively locked empty output spool.
///
/// This value carries no input, `BeginExecution`, authorization, or ADK
/// authority. It exists only so an expired ambiguous invocation can end with
/// one claim-bound safe failure instead of remaining RUNNING forever.
pub(crate) struct EmptyAgentOutputRecovery {
    recovery: OutputRecoveryAgentDelivery,
    output: PreparedAgentOutput,
    /// The kind of an unrecognised failure terminal which was set aside.
    kept_failure: Option<RuntimeFailureKind>,
}

impl EmptyAgentOutputRecovery {
    pub(crate) const fn kept_failure(&self) -> Option<RuntimeFailureKind> {
        self.kept_failure
    }

    fn into_parts(
        self,
    ) -> (
        crate::transport::command_bus::CommandDelivery,
        VerifiedAgentCommand,
        crate::protocol::control::AgentOutputRecovery,
        PreparedAgentOutput,
    ) {
        let (delivery, verified, recovery) = self.recovery.into_parts();
        (delivery, verified, recovery, self.output)
    }
}

impl EmptyAgentOutput {
    #[must_use]
    pub const fn execution_kind(&self) -> AgentExecutionKind {
        self.fresh.execution_kind()
    }

    pub(crate) fn into_parts(self) -> (FreshAgentDelivery, PreparedAgentOutput) {
        (self.fresh, self.output)
    }
}

/// Retained code: durable output is pending and needs another recovery path.
pub(crate) const PENDING_OUTPUT_CODE: &str = "agent_delivery.output_recovery_pending";
/// Dead-letter code: a terminal Main covers does not validate in this build, so
/// a later quarantine can find it.
pub(crate) const UNRECOVERABLE_TERMINAL_CODE: &str =
    "agent_delivery.output_recovery_terminal_unrecoverable";

/// What an output-recovery claim found in its spool.
pub(crate) enum OutputRecovery {
    /// Nothing pending (or a frame the failure terminal replaces).
    Empty(Box<EmptyAgentOutputRecovery>),
    /// One exact terminal, rebound to this claim, to replay and settle.
    Terminal(Box<AcceptedTerminalOutputRecovery>),
    /// Leave the delivery on the bus under this code.
    Retained(&'static str),
    /// Main's watermark covers a pending terminal this build cannot validate:
    /// dead-letter the delivery under [`UNRECOVERABLE_TERMINAL_CODE`].
    CommittedTerminalUnvalidated,
}

/// Exact current-fence terminal output which must be replayed and settled.
pub struct AcceptedTerminalOutputRecovery {
    delivery: crate::transport::command_bus::CommandDelivery,
    verified: VerifiedAgentCommand,
    claim: AcceptedTerminalClaimRecovery,
    spool: PreparedOutputSpool,
    frame: ExecutionOutputFrameV1,
    reopener: AgentOutputSpoolReopener,
    /// Main's output watermark when the claim was granted: a frame at or below
    /// it is already committed and is never replaced.
    main_watermark: u64,
}

impl AcceptedTerminalOutputRecovery {
    #[must_use]
    pub const fn execution_kind(&self) -> AgentExecutionKind {
        self.verified.kind()
    }

    #[must_use]
    pub const fn sequence(&self) -> u64 {
        self.frame.sequence
    }

    pub(crate) fn into_parts(
        self,
    ) -> (
        crate::transport::command_bus::CommandDelivery,
        VerifiedAgentCommand,
        AcceptedTerminalClaimRecovery,
        PreparedOutputSpool,
        ExecutionOutputFrameV1,
        AgentOutputSpoolReopener,
    ) {
        (
            self.delivery,
            self.verified,
            self.claim,
            self.spool,
            self.frame,
            self.reopener,
        )
    }
}

/// Non-authoritative summary for a delivery intentionally left on the command bus.
pub struct AgentOutputRecoveryRequiredNoAck {
    execution_kind: AgentExecutionKind,
    kind: AgentOutputRecoveryRequiredKind,
    sequence: u64,
}

impl AgentOutputRecoveryRequiredNoAck {
    #[must_use]
    pub const fn execution_kind(&self) -> AgentExecutionKind {
        self.execution_kind
    }

    #[must_use]
    pub const fn kind(&self) -> AgentOutputRecoveryRequiredKind {
        self.kind
    }

    #[must_use]
    pub const fn sequence(&self) -> u64 {
        self.sequence
    }
}

/// How replaying a retained checkpoint progress frame ended.
pub(crate) enum CheckpointProgressReplay {
    /// Main acknowledged it, or the transport left it retained for a retry.
    Settled,
    /// Main refused this exact frame with a bound decision. The delivery goes
    /// back to the caller so the failure it selected can be settled.
    Rejected {
        recovery: Box<super::agent_delivery::CheckpointAgentDelivery>,
        failure: RuntimeFailureKind,
    },
}

const fn rejection_failure(
    winner: crate::transport::output_grpc::ProgressRejectionWinner,
) -> RuntimeFailureKind {
    use crate::transport::output_grpc::ProgressRejectionWinner as W;
    match winner {
        W::Cancelled => RuntimeFailureKind::Cancelled,
        W::DeadlineExceeded => RuntimeFailureKind::DeadlineExceeded,
        W::FrameRefused => RuntimeFailureKind::Internal,
    }
}

/// What a node-recovery claim found in its spool.
pub(crate) enum NodeRecoveryOutput {
    Ready(Box<PreparedAgentOutput>),
    /// Uncovered progress needs its exact replay first.
    ReplayRequired,
    /// A pending terminal where Main's invariant says none exists.
    TerminalUnexpected,
}

impl NodeRecoveryOutput {
    /// The code a delivery is retained under when no output is ready.
    pub(crate) const fn retained_code(&self) -> Option<&'static str> {
        match self {
            Self::Ready(_) => None,
            Self::ReplayRequired => Some("node_recovery.output_replay_required"),
            Self::TerminalUnexpected => Some(NODE_RECOVERY_TERMINAL_UNEXPECTED_CODE),
        }
    }
}

/// Retained code: a node-recovery claim met a pending terminal.
pub(crate) const NODE_RECOVERY_TERMINAL_UNEXPECTED_CODE: &str =
    "agent_delivery.node_recovery_terminal_unexpected";
/// Retained code: a plain accepted claim met a pending terminal it cannot settle.
pub(crate) const FRESH_CLAIM_TERMINAL_UNEXPECTED_CODE: &str =
    "agent_delivery.fresh_claim_terminal_unexpected";

pub(crate) enum CheckpointPendingOutput {
    Progress(Box<super::agent_delivery::CheckpointAgentDelivery>),
    /// The pending terminal's failure text is unrecognised: it is set aside and
    /// replaced by this canonical failure.
    Unrecognised {
        recovery: Box<super::agent_delivery::CheckpointAgentDelivery>,
        failure: RuntimeFailureKind,
    },
    Terminal(Box<AcceptedTerminalOutputRecovery>),
}

/// Closed result of inspecting the current execution's durable output.
pub enum AgentOutputPreflightOutcome {
    Empty(Box<EmptyAgentOutput>),
    TerminalRecovery(Box<AcceptedTerminalOutputRecovery>),
    RecoveryRequiredNoAck(AgentOutputRecoveryRequiredNoAck),
}

impl AgentOutputPreflightOutcome {
    #[must_use]
    pub const fn kind(&self) -> AgentOutputPreflightKind {
        match self {
            Self::Empty(_) => AgentOutputPreflightKind::Empty,
            Self::TerminalRecovery(_) => AgentOutputPreflightKind::TerminalRecovery,
            Self::RecoveryRequiredNoAck(_) => AgentOutputPreflightKind::RecoveryRequiredNoAck,
        }
    }
}

pub(super) struct AgentOutputSpoolPolicy {
    pub(super) root: PathBuf,
    pub(super) master_key: Arc<SpoolMasterKey>,
    pub(super) spool_limits: SpoolLimits,
    pub(super) output_config: OutputGrpcConfig,
}

/// Empty, validated output state plus its inseparable execution-bound reopen
/// capability. Fresh preparation carries this value through authorization so
/// later reconnects never reconstruct path, key, identity, or transport policy
/// from loose caller-selected values.
pub(crate) struct PreparedAgentOutput {
    #[allow(dead_code)] // Consumed by the next fresh-output publication slice.
    prepared: PreparedOutputSpool,
    #[allow(dead_code)] // Consumed by the next fresh-output publication slice.
    factory: AgentOutputSpoolFactory,
}

impl PreparedAgentOutput {
    pub(super) const fn new(
        prepared: PreparedOutputSpool,
        factory: AgentOutputSpoolFactory,
    ) -> Self {
        Self { prepared, factory }
    }

    /// Persist one fresh terminal before any output endpoint is contacted and
    /// seal the exact bytes into the only allowed reconnect capability.
    pub(super) async fn persist_terminal(
        self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<(PreparedOutputSpool, AgentOutputSpoolReopener), OutputGrpcError> {
        let Self {
            mut prepared,
            factory,
        } = self;
        let durable = frame.clone();
        let expected = frame.encode_to_vec();
        let prepared = tokio::task::spawn_blocking(move || {
            // A recovery claim may find one unaccepted nonterminal frame at the
            // terminal's own sequence (a stop or an internal failure won over
            // it). The canonical failure replaces that exact frame.
            if let Some(pending) = prepared.pending_replay_frame()
                && prepared.pending_frame_count() == 1
                && pending.sequence == durable.sequence
            {
                if pending.terminal {
                    // An old build's failure text: the same single
                    // compare-and-swap keeps the old frame as a record. A
                    // canonical (valid) pending terminal is never replaced here,
                    // whatever the routing.
                    if restored_terminal_failure_kind(&pending).is_some()
                        || !matches!(
                            pending.payload,
                            Some(
                                crate::protocol::elitea::runtime::v1::execution_output_frame_v1::Payload::RuntimeError(_)
                            )
                        )
                    {
                        return Err(OutputGrpcError::Spool(SpoolError::InvalidInput(
                            "a canonical pending terminal is never replaced",
                        )));
                    }
                    prepared.replace_pending_unrecognised_terminal(&pending, &durable)?;
                    log_unrecognised_terminal_replaced(&pending);
                } else {
                    prepared.replace_pending_with_failure(&pending, &durable)?;
                }
            } else {
                prepared.persist(durable)?;
            }
            Ok::<_, OutputGrpcError>(prepared)
        })
        .await
        .map_err(|_| {
            OutputGrpcError::Unavailable("the terminal output persistence task did not complete")
        })??;
        Ok((prepared, factory.seal_terminal(expected)))
    }

    /// The spool and its factory, for the index run's progress publisher
    /// (#2041), which hands them back through [`Self::new`] at the terminal.
    pub(super) fn into_parts(self) -> (PreparedOutputSpool, AgentOutputSpoolFactory) {
        (self.prepared, self.factory)
    }

    #[cfg(test)]
    pub(crate) fn into_test_spool(self) -> PreparedOutputSpool {
        self.prepared
    }
}

/// Unique execution-bound factory. It carries no frame proof until a durable
/// terminal is sealed into an [`AgentOutputSpoolReopener`].
pub(super) struct AgentOutputSpoolFactory {
    policy: Arc<AgentOutputSpoolPolicy>,
    binding: Arc<crate::spool::ExecutionSpoolIdentity>,
}

impl AgentOutputSpoolFactory {
    pub(super) fn new(
        policy: Arc<AgentOutputSpoolPolicy>,
        binding: Arc<crate::spool::ExecutionSpoolIdentity>,
    ) -> Self {
        Self { policy, binding }
    }

    pub(super) async fn reopen(&self) -> Result<PreparedOutputSpool, AgentOutputPreflightError> {
        open_prepared_spool(Arc::clone(&self.policy), Arc::clone(&self.binding)).await
    }

    pub(super) fn seal_terminal(self, expected_terminal: Vec<u8>) -> AgentOutputSpoolReopener {
        AgentOutputSpoolReopener {
            factory: self,
            expected_terminal,
        }
    }

    pub(super) async fn reopen_progress(
        &self,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<ReopenedAgentProgress, AgentOutputPreflightError> {
        let prepared = self.reopen().await?;
        match prepared.pending_frame_count() {
            0 => Ok(ReopenedAgentProgress::Empty(prepared)),
            1 if !expected.terminal && prepared.replays(expected) => {
                Ok(ReopenedAgentProgress::Pending(prepared))
            }
            _ => Err(AgentOutputPreflightError::InvalidDurableState(
                "the pending progress output changed after publication admission",
            )),
        }
    }
}

pub(super) enum ReopenedAgentProgress {
    Empty(PreparedOutputSpool),
    Pending(PreparedOutputSpool),
}

/// Bounded complete output-stream attempts for one progress frame.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
pub(crate) struct AgentProgressPublisherConfig {
    max_output_sessions: usize,
}

#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
impl AgentProgressPublisherConfig {
    #[must_use]
    pub(super) const fn max_output_sessions(self) -> usize {
        self.max_output_sessions
    }

    /// Validate the complete session budget for one exact progress frame.
    ///
    /// # Errors
    ///
    /// Rejects zero and values above the deployed v1 ceiling of eight.
    pub(crate) fn new(max_output_sessions: usize) -> Result<Self, AgentProgressPublishError> {
        if !(MIN_OUTPUT_SESSIONS..=MAX_OUTPUT_SESSIONS).contains(&max_output_sessions) {
            return Err(AgentProgressPublishError::InvalidConfiguration(
                "the progress output session limit is outside the approved range",
            ));
        }
        Ok(Self {
            max_output_sessions,
        })
    }
}

/// Result of publishing one exact progress frame.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
pub(crate) enum AgentProgressPublishOutcome {
    Acknowledged {
        sequence: u64,
    },
    /// The text delta was gathered into a batch that goes out after a short
    /// time, at its size limit, or before the next frame (#4841). Nothing is
    /// lost: the publisher owns the batch until it is bound and acknowledged.
    Held,
    Rejected {
        sequence: u64,
    },
}

/// Stable, data-free progress publication failure.
#[derive(Debug)]
#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
pub(crate) enum AgentProgressPublishError {
    InvalidConfiguration(&'static str),
    InvalidState(&'static str),
    InvalidFrame(ProtocolError),
    Preflight(AgentOutputPreflightError),
    Output(OutputGrpcError),
}

#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
impl AgentProgressPublishError {
    #[must_use]
    pub(crate) const fn code(&self) -> &'static str {
        match self {
            Self::InvalidConfiguration(_) => "agent_progress.invalid_configuration",
            Self::InvalidState(_) | Self::InvalidFrame(_) => "agent_progress.invalid_state",
            Self::Preflight(error) => error.code(),
            Self::Output(error) if reconnectable_output(error) => {
                "agent_progress.output_unavailable"
            }
            Self::Output(_) => "agent_progress.output_rejected",
        }
    }

    #[must_use]
    pub(crate) fn retryable(&self) -> bool {
        match self {
            Self::Preflight(error) => error.retryable(),
            Self::Output(error) => reconnectable_output(error),
            Self::InvalidConfiguration(_) | Self::InvalidState(_) | Self::InvalidFrame(_) => false,
        }
    }
}

/// FU-299: the registered code of each `code()` string, one to one
/// (`progress_fault_codes_match_the_legacy_code_strings`).
impl elitea_faults::Fault for AgentProgressPublishError {
    fn fault_code(&self) -> elitea_faults::Code {
        use elitea_faults::codes;
        match self {
            Self::InvalidConfiguration(_) => codes::AGENT_PROGRESS_INVALID_CONFIGURATION,
            Self::InvalidState(_) | Self::InvalidFrame(_) => codes::AGENT_PROGRESS_INVALID_STATE,
            Self::Preflight(error) => error.fault_code(),
            Self::Output(error) if reconnectable_output(error) => {
                codes::AGENT_PROGRESS_OUTPUT_UNAVAILABLE
            }
            Self::Output(_) => codes::AGENT_PROGRESS_OUTPUT_REJECTED,
        }
    }

    fn fault_retryable(&self) -> Option<bool> {
        Some(self.retryable())
    }
}

impl fmt::Display for AgentProgressPublishError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfiguration(message) | Self::InvalidState(message) => {
                formatter.write_str(message)
            }
            Self::InvalidFrame(error) => {
                write!(formatter, "the progress frame is invalid: {error}")
            }
            Self::Preflight(error) => write!(formatter, "progress spool recovery failed: {error}"),
            Self::Output(error) => write!(formatter, "progress output delivery failed: {error}"),
        }
    }
}

impl std::error::Error for AgentProgressPublishError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::InvalidFrame(error) => Some(error),
            Self::Preflight(error) => Some(error),
            Self::Output(error) => Some(error),
            Self::InvalidConfiguration(_) | Self::InvalidState(_) => None,
        }
    }
}

/// One live output session used by the bounded progress publisher.
#[async_trait]
#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
pub(crate) trait AgentProgressSession: Send {
    async fn publish_progress(
        &mut self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<ProgressReplayDecision, OutputGrpcError>;

    /// Like [`Self::publish_progress`] for a gathered text frame: the frame may
    /// reach the wire before its spool write (#4841). A session without that
    /// lane publishes it as any other frame.
    async fn publish_progress_deferred(
        &mut self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<ProgressReplayDecision, OutputGrpcError> {
        self.publish_progress(frame).await
    }

    fn take_progress_decision(
        &self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<Option<ProgressReplayDecision>, OutputGrpcError>;

    /// Send the terminal frame over this session's own stream and return its
    /// durable ACK, or `Ok(None)` when the session has no terminal lane and the
    /// terminal takes a fresh stream (#4899).
    ///
    /// A run holds one Output stream of Main's listener for as long as its
    /// progress stream is open. Closing it before the terminal and opening a
    /// second one for the terminal gave the stream back to the runs queued
    /// behind it, so a finishing run could wait for another run to finish.
    /// The terminal needs no stream of its own: the session that carried the
    /// frames before it carries it, in sequence, through the same spool.
    ///
    /// # Errors
    ///
    /// Any transport, spool or ACK error. The terminal may then be durable in
    /// the spool; the caller closes the session and replays exactly those
    /// bytes over a fresh stream.
    async fn publish_terminal(
        &mut self,
        _verified: &VerifiedAgentCommand,
        _frame: &ExecutionOutputFrameV1,
    ) -> Result<Option<DurablyAckedTerminal>, OutputGrpcError> {
        Ok(None)
    }

    async fn close(&mut self) -> Result<(), OutputGrpcError>;
}

#[async_trait]
impl AgentProgressSession for OutputGrpcSession {
    async fn publish_progress(
        &mut self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<ProgressReplayDecision, OutputGrpcError> {
        match self.send(frame).await {
            Ok(acknowledged) => Ok(ProgressReplayDecision::Acknowledged(acknowledged)),
            Err(error) => match self.take_progress_decision(frame)? {
                Some(decision) => Ok(decision),
                None => Err(error),
            },
        }
    }

    async fn publish_progress_deferred(
        &mut self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<ProgressReplayDecision, OutputGrpcError> {
        match self.send_deferred(frame).await {
            Ok(acknowledged) => Ok(ProgressReplayDecision::Acknowledged(acknowledged)),
            Err(error) => match self.take_progress_decision(frame)? {
                Some(decision) => Ok(decision),
                None => Err(error),
            },
        }
    }

    fn take_progress_decision(
        &self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<Option<ProgressReplayDecision>, OutputGrpcError> {
        OutputGrpcSession::take_progress_decision(self, frame)
    }

    async fn publish_terminal(
        &mut self,
        verified: &VerifiedAgentCommand,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<Option<DurablyAckedTerminal>, OutputGrpcError> {
        self.send_terminal(verified, frame.clone()).await.map(Some)
    }

    async fn close(&mut self) -> Result<(), OutputGrpcError> {
        OutputGrpcSession::close(self).await
    }
}

/// One owned restored-progress attempt retained across cancelled waits.
#[async_trait]
#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
pub(crate) trait AgentProgressReplaySession: Send {
    async fn wait(&mut self) -> Result<ProgressReplayDecision, OutputGrpcError>;

    async fn close(&mut self) -> Result<(), OutputGrpcError>;
}

#[async_trait]
impl AgentProgressReplaySession for ProgressReplaySession {
    async fn wait(&mut self) -> Result<ProgressReplayDecision, OutputGrpcError> {
        ProgressReplaySession::wait(self).await
    }

    async fn close(&mut self) -> Result<(), OutputGrpcError> {
        ProgressReplaySession::close(self).await
    }
}

/// Factory for fresh and restored progress sessions.
#[async_trait]
#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
pub(crate) trait AgentProgressConnector: Send + Sync {
    type Session: AgentProgressSession;
    type Replay: AgentProgressReplaySession;

    async fn connect_progress(
        &self,
        prepared: PreparedOutputSpool,
    ) -> Result<Self::Session, OutputGrpcError>;

    async fn start_progress_replay(
        &self,
        prepared: PreparedOutputSpool,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<Self::Replay, OutputGrpcError>;

    /// How the streamed text of a model turn is gathered into frames (#4841).
    /// The worker's setting; a test connector says what its test needs.
    fn delta_batching(&self) -> DeltaBatching {
        DeltaBatching::configured()
    }
}

#[async_trait]
impl AgentProgressConnector for Channel {
    type Session = OutputGrpcSession;
    type Replay = ProgressReplaySession;

    async fn connect_progress(
        &self,
        prepared: PreparedOutputSpool,
    ) -> Result<Self::Session, OutputGrpcError> {
        prepared.connect(self.clone()).await
    }

    async fn start_progress_replay(
        &self,
        prepared: PreparedOutputSpool,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<Self::Replay, OutputGrpcError> {
        prepared.start_progress_replay(self.clone(), expected).await
    }
}

#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
struct PendingResultArtifact {
    artifact: AgentResultArtifact,
    terminal_state: AgentTerminalState,
}

#[allow(dead_code)] // Retained for the capability-disabled supervised terminal transition.
struct AckedResultArtifact {
    artifact: AgentResultArtifact,
    terminal_state: AgentTerminalState,
}

/// Terminal selected by the supervisor-owned native lifecycle.
pub(super) enum FreshAgentTerminalSelection {
    Completed,
    /// A completed result at the step limit of an unattended run (ADR-0045).
    StepLimitReached,
    PausedHitl,
    PausedMcpAuth,
    Failure(RuntimeFailureKind),
}

impl FreshAgentTerminalSelection {
    const fn result_state(&self) -> Option<AgentTerminalState> {
        match self {
            Self::Completed => Some(AgentTerminalState::Completed),
            Self::StepLimitReached => Some(AgentTerminalState::StepLimitReached),
            Self::PausedHitl => Some(AgentTerminalState::PausedHitl),
            Self::PausedMcpAuth => Some(AgentTerminalState::PausedMcpAuth),
            Self::Failure(_) => None,
        }
    }
}

/// Exact durable terminal ACK returned only to the owning lifecycle.
pub(super) struct FreshAgentTerminalAck {
    pub(super) acknowledged: DurablyAckedTerminal,
    pub(super) frame: ExecutionOutputFrameV1,
}

/// Stable terminalization failures which never authorize command retirement.
#[derive(Debug)]
pub(super) enum FreshAgentTerminalError {
    RecoveryRequired(&'static str),
    InvalidState(&'static str),
    InvalidFrame(ProtocolError),
    Preflight(AgentOutputPreflightError),
    Output(OutputGrpcError),
}

impl FreshAgentTerminalError {
    #[must_use]
    pub(super) const fn code(&self) -> &'static str {
        match self {
            Self::RecoveryRequired(_) => "agent_terminal.recovery_required",
            Self::InvalidState(_) | Self::InvalidFrame(_) => "agent_terminal.invalid_state",
            Self::Preflight(error) => error.code(),
            Self::Output(error) if reconnectable_output(error) => {
                "agent_terminal.output_unavailable"
            }
            Self::Output(_) => "agent_terminal.output_rejected",
        }
    }

    #[must_use]
    pub(super) fn retryable(&self) -> bool {
        match self {
            Self::RecoveryRequired(_) => true,
            Self::Preflight(error) => error.retryable(),
            Self::Output(error) => reconnectable_output(error),
            Self::InvalidState(_) | Self::InvalidFrame(_) => false,
        }
    }
}

impl fmt::Display for FreshAgentTerminalError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::RecoveryRequired(message) | Self::InvalidState(message) => {
                formatter.write_str(message)
            }
            Self::InvalidFrame(error) => {
                write!(formatter, "the agent terminal is invalid: {error}")
            }
            Self::Preflight(error) => write!(formatter, "terminal spool recovery failed: {error}"),
            Self::Output(error) => write!(formatter, "terminal output delivery failed: {error}"),
        }
    }
}

impl std::error::Error for FreshAgentTerminalError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::InvalidFrame(error) => Some(error),
            Self::Preflight(error) => Some(error),
            Self::Output(error) => Some(error),
            Self::RecoveryRequired(_) | Self::InvalidState(_) => None,
        }
    }
}

struct PendingAgentProgress {
    frame: ExecutionOutputFrameV1,
    /// A gathered text frame: its first attempt may reach the wire before its
    /// spool write (#4841).
    deferred_durability: bool,
    attempts: usize,
    rejection: Option<FrameBoundProgressRejection>,
    result: Option<PendingResultArtifact>,
}

#[allow(dead_code)] // Consumed by the capability-disabled progress publisher.
enum LiveAgentProgressSession<S> {
    Ready(S),
    InFlight(S),
}

enum ProgressDrive {
    Continue,
    Complete(AgentProgressPublishOutcome),
}

/// One claim-bound, bounded progress publisher shared by application and ad-hoc.
///
/// The cursor, exact pending frame, live session, encrypted-spool factory and
/// retry budget never separate. A frame is bound and retained synchronously
/// before the first await. Successful streams stay open across events; only an
/// uncertain attempt closes and reopens the exact execution spool.
#[allow(dead_code)] // Consumed by the capability-disabled native lifecycle.
pub(crate) struct FreshAgentProgressPublisher<C: AgentProgressConnector> {
    cursor: AgentExecutionOutputCursor,
    result_binding: AgentResultBinding,
    first: Option<PreparedOutputSpool>,
    factory: AgentOutputSpoolFactory,
    connector: C,
    live: Option<LiveAgentProgressSession<C::Session>>,
    replay: Option<C::Replay>,
    replay_result: Option<Result<ProgressReplayDecision, OutputGrpcError>>,
    pending: Option<PendingAgentProgress>,
    acked_result: Option<AckedResultArtifact>,
    failed_closed: bool,
    max_output_sessions: usize,
    batcher: DeltaBatcher,
}

#[allow(dead_code)] // Consumed by the capability-disabled native lifecycle.
impl<C: AgentProgressConnector> FreshAgentProgressPublisher<C> {
    #[must_use]
    pub(crate) fn cursor_handoff(&self) -> Option<super::agent_invocation::InProcessCursorHandoff> {
        let next_sequence = self.cursor.next_sequence()?;
        let claim_id = self.cursor.claim_id();
        (!claim_id.is_empty()).then(|| super::agent_invocation::InProcessCursorHandoff {
            claim_id: claim_id.to_owned(),
            next_sequence,
        })
    }

    #[must_use]
    pub(crate) fn has_server_capability(&self, capability: &str) -> bool {
        self.cursor.server_capabilities().has(capability)
    }

    pub(crate) fn new(
        cursor: AgentExecutionOutputCursor,
        result_binding: AgentResultBinding,
        output: PreparedAgentOutput,
        connector: C,
        config: AgentProgressPublisherConfig,
    ) -> Self {
        let PreparedAgentOutput { prepared, factory } = output;
        let batcher = DeltaBatcher::new(connector.delta_batching());
        Self {
            cursor,
            result_binding,
            first: Some(prepared),
            factory,
            connector,
            live: None,
            replay: None,
            replay_result: None,
            pending: None,
            acked_result: None,
            failed_closed: false,
            max_output_sessions: config.max_output_sessions,
            batcher,
        }
    }

    /// When the held text batch is due, if one is held (#4841). The lifecycle
    /// waits for this instant beside the model stream and then calls
    /// [`Self::flush_held`].
    #[must_use]
    pub(crate) fn held_deadline(&self) -> Option<tokio::time::Instant> {
        self.batcher.deadline()
    }

    /// Send the held text batch now, if there is one. Called when its time is
    /// up, and before every frame that is not a text delta.
    ///
    /// # Errors
    ///
    /// The same as [`Self::publish`]. A batch whose frame could not be
    /// acknowledged stays the pending frame for [`Self::resume_pending`].
    pub(crate) async fn flush_held(
        &mut self,
        verified: &VerifiedAgentCommand,
    ) -> Result<Option<AgentProgressPublishOutcome>, AgentProgressPublishError> {
        if !self.batcher.has_held() {
            return Ok(None);
        }
        self.ensure_open()?;
        let Some(outgoing) = self.batcher.take_held() else {
            return Ok(None);
        };
        let outcome = self.send_text_frame(verified, outgoing).await?;
        if matches!(outcome, AgentProgressPublishOutcome::Rejected { .. }) {
            self.batcher.discard();
        }
        Ok(Some(outcome))
    }

    fn ensure_open(&self) -> Result<(), AgentProgressPublishError> {
        if self.failed_closed {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher failed closed after a nonretryable outcome",
            ));
        }
        if self.pending.is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher already owns a pending frame",
            ));
        }
        if self.acked_result.is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the durably acknowledged result must remain the last progress event",
            ));
        }
        Ok(())
    }

    async fn send_text_frame(
        &mut self,
        verified: &VerifiedAgentCommand,
        outgoing: Outgoing,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        let Outgoing {
            event,
            occurred_at_unix_millis,
            text_bytes,
        } = outgoing;
        crate::metrics::global().output_batch(text_bytes);
        self.publish_bound_event(verified, event, occurred_at_unix_millis, None, true)
            .await
    }

    /// Offer one plain text delta to the batcher and send what it releases.
    async fn publish_delta(
        &mut self,
        verified: &VerifiedAgentCommand,
        event: NodeEventV1,
        delta: PlainDelta,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        self.ensure_open()?;
        let offer = self.batcher.offer(
            event,
            delta,
            occurred_at_unix_millis,
            tokio::time::Instant::now(),
        );
        let Offer::Send { flush, immediate } = offer else {
            return Ok(AgentProgressPublishOutcome::Held);
        };
        let mut last = AgentProgressPublishOutcome::Held;
        if let Some(flush) = flush {
            match self.send_text_frame(verified, *flush).await {
                Ok(outcome @ AgentProgressPublishOutcome::Rejected { .. }) => {
                    // Main rejected the run (a stop or a deadline): the delta
                    // behind it is dropped, not held. Held text would block
                    // the terminal, which must still be delivered.
                    self.batcher.discard();
                    return Ok(outcome);
                }
                Ok(outcome) => last = outcome,
                Err(error) => {
                    // The delta behind the failed batch is not lost: it is
                    // held again, due at once, behind the retained frame.
                    if let Some(immediate) = immediate {
                        self.batcher
                            .restore(*immediate, tokio::time::Instant::now());
                    }
                    return Err(error);
                }
            }
        }
        if let Some(immediate) = immediate {
            last = self.send_text_frame(verified, *immediate).await?;
        }
        Ok(last)
    }

    /// Bind and durably publish one browser-compatible `NodeEvent`.
    ///
    /// # Errors
    ///
    /// Returns a stable error without replacing or discarding a previously
    /// pending frame. Retryable uncertainty retains its exact canonical bytes
    /// for [`Self::resume_pending`].
    pub(crate) async fn publish(
        &mut self,
        verified: &VerifiedAgentCommand,
        event: NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        if self.failed_closed {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher failed closed after a nonretryable outcome",
            ));
        }
        if self.pending.is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher already owns a pending frame",
            ));
        }
        if terminal_state_for_result_event(&event).is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the result event requires the terminal artifact publication path",
            ));
        }
        if self.batcher.enabled()
            && let Some(delta) = PlainDelta::parse(&event)
        {
            return self
                .publish_delta(verified, event, delta, occurred_at_unix_millis)
                .await;
        }
        self.publish_event(verified, event, occurred_at_unix_millis, None)
            .await
    }

    /// Publish the sole result-bearing `full_message` event.
    ///
    /// The exact canonical browser JSON is hashed before the first await. Only
    /// the bound durable ACK promotes that candidate into terminal-result
    /// authority retained inside this publisher.
    pub(super) async fn publish_full_message(
        &mut self,
        verified: &VerifiedAgentCommand,
        event: NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        if event.r#type != "full_message" {
            return Err(AgentProgressPublishError::InvalidState(
                "the full-message path requires a full_message event",
            ));
        }
        self.publish_result_event(verified, event, occurred_at_unix_millis)
            .await
    }

    /// Publish one result-bearing completed or paused browser event.
    pub(super) async fn publish_result_event(
        &mut self,
        verified: &VerifiedAgentCommand,
        event: NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        if self.failed_closed {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher failed closed after a nonretryable outcome",
            ));
        }
        if self.pending.is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher already owns a pending frame",
            ));
        }
        if self.acked_result.is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the durably acknowledged result must remain the last progress event",
            ));
        }
        let terminal_state = terminal_state_for_result_event(&event).ok_or(
            AgentProgressPublishError::InvalidState(
                "the terminal artifact path requires a result-bearing event",
            ),
        )?;
        let artifact = result_artifact_for_event(verified, &event)
            .map_err(AgentProgressPublishError::InvalidFrame)?;
        self.publish_event(
            verified,
            event,
            occurred_at_unix_millis,
            Some(PendingResultArtifact {
                artifact,
                terminal_state,
            }),
        )
        .await
    }

    /// Publish one browser-visible pause card without minting terminal-result
    /// authority for it.
    ///
    /// Nested and parallel agents may expose several independently actionable
    /// pause cards before the ADK stream reaches its durable pause boundary.
    /// Those cards must be visible immediately, while only the final aggregate
    /// pause event may bind the execution terminal artifact.
    pub(super) async fn publish_pause_progress(
        &mut self,
        verified: &VerifiedAgentCommand,
        mut event: NodeEventV1,
        occurred_at_unix_millis: i64,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        if !matches!(
            event.r#type.as_str(),
            "agent_hitl_interrupt" | "mcp_authorization_required"
        ) {
            return Err(AgentProgressPublishError::InvalidState(
                "the pause-progress path requires a pause event",
            ));
        }
        if self.failed_closed {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher failed closed after a nonretryable outcome",
            ));
        }
        if self.pending.is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher already owns a pending frame",
            ));
        }
        if self.acked_result.is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the durably acknowledged result must remain the last progress event",
            ));
        }
        // Mark the per-card frame so a reader knows more cards may follow;
        // the aggregate terminal pause never carries the marker (FU-227).
        stamp_pause_progress(&mut event)?;
        self.publish_event(verified, event, occurred_at_unix_millis, None)
            .await
    }

    /// Consume the complete progress owner into one exact terminal ACK.
    ///
    /// This method is called only from the process-supervised native lifecycle;
    /// it never returns a prepared terminal or the full-message artifact. A
    /// pending frame without Main's bound rejection remains recovery-required
    /// and cannot be replaced locally.
    pub(super) fn finish_terminal<'a>(
        mut self,
        verified: &'a VerifiedAgentCommand,
        selection: FreshAgentTerminalSelection,
        occurred_at_unix_millis: i64,
        lease: &'a ClaimLeaseMonitor,
        recovery_config: AgentTerminalRecoveryConfig,
    ) -> TerminalFuture<'a, Result<FreshAgentTerminalAck, FreshAgentTerminalError>>
    where
        C: AgentTerminalReplay + 'a,
    {
        Box::pin(async move {
            // Text still held goes out before the terminal, in its place in
            // the sequence: the terminal never overtakes streamed text (#4841).
            self.settle_held_before_terminal(verified).await?;
            let Self {
                cursor,
                result_binding,
                mut first,
                factory,
                connector,
                mut live,
                replay,
                replay_result,
                mut pending,
                mut acked_result,
                max_output_sessions: _,
                failed_closed: _,
                batcher: _,
            } = self;
            if replay.is_some() || replay_result.is_some() {
                close_live_session(&mut live).await;
                return Err(FreshAgentTerminalError::RecoveryRequired(
                    "restored progress remains unresolved before terminal publication",
                ));
            }

            let bound = bind_selected_terminal(
                cursor,
                &result_binding,
                acked_result.take(),
                selection,
                pending.take(),
                verified,
                occurred_at_unix_millis,
            );
            let (terminal, replaced_progress) = match bound {
                Ok(bound) => bound,
                Err(error) => {
                    close_live_session(&mut live).await;
                    return Err(error);
                }
            };
            let terminal = terminal.into_frame();
            // The terminal goes out on the stream that carried the frames before
            // it, before that stream is released (#4899). A rejected progress
            // frame is replaced in the spool instead and takes the fresh path.
            let live_ack = if replaced_progress.is_none() {
                publish_terminal_live(&mut live, verified, &terminal).await
            } else {
                None
            };
            close_live_session(&mut live).await;
            if let Some(acknowledged) = live_ack {
                return Ok(FreshAgentTerminalAck {
                    acknowledged,
                    frame: terminal,
                });
            }
            let (prepared, reopener) =
                prepare_fresh_terminal_spool(first.take(), factory, &terminal, replaced_progress)
                    .await?;

            let main_watermark = terminal.claim_handoff_watermark;
            let (acknowledged, frame) = replay_terminal_with_replacement(
                &connector,
                verified,
                terminal,
                prepared,
                reopener,
                lease,
                recovery_config.max_output_sessions,
                main_watermark,
            )
            .await
            .map_err(|error| match error {
                ExactTerminalReplayError::InvalidDurableState(error) => {
                    FreshAgentTerminalError::InvalidFrame(error)
                }
                ExactTerminalReplayError::Preflight(error) => {
                    FreshAgentTerminalError::Preflight(error)
                }
                ExactTerminalReplayError::Output(error) => FreshAgentTerminalError::Output(error),
            })?;
            Ok(FreshAgentTerminalAck {
                acknowledged,
                frame,
            })
        })
    }

    /// Deal with the text still held when the terminal is about to be bound.
    ///
    /// After a rejection (a stop or a deadline) the run is over: the held text
    /// is dropped and the terminal is delivered. Any other failure to send the
    /// text leaves a frame whose delivery is unknown, and the terminal cannot
    /// be bound safely behind it.
    pub(super) async fn settle_held_before_terminal(
        &mut self,
        verified: &VerifiedAgentCommand,
    ) -> Result<(), FreshAgentTerminalError> {
        if self
            .pending
            .as_ref()
            .is_some_and(|pending| pending.rejection.is_some())
        {
            self.batcher.discard();
            return Ok(());
        }
        if let Err(error) = self.flush_held(verified).await {
            self.close_live().await;
            return Err(terminal_error_of_flush(error));
        }
        Ok(())
    }

    /// Publish a frame that is not a text delta: the text held before it goes
    /// out first, so nothing overtakes it, and the stretch of deltas ends.
    async fn publish_event(
        &mut self,
        verified: &VerifiedAgentCommand,
        event: NodeEventV1,
        occurred_at_unix_millis: i64,
        result: Option<PendingResultArtifact>,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        if let Some(outcome @ AgentProgressPublishOutcome::Rejected { .. }) =
            self.flush_held(verified).await?
        {
            return Ok(outcome);
        }
        self.batcher.end_stretch();
        self.publish_bound_event(verified, event, occurred_at_unix_millis, result, false)
            .await
    }

    async fn publish_bound_event(
        &mut self,
        verified: &VerifiedAgentCommand,
        event: NodeEventV1,
        occurred_at_unix_millis: i64,
        result: Option<PendingResultArtifact>,
        deferred_durability: bool,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        if self.failed_closed {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher failed closed after a nonretryable outcome",
            ));
        }
        if self.pending.is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher already owns a pending frame",
            ));
        }
        if self.acked_result.is_some() {
            return Err(AgentProgressPublishError::InvalidState(
                "the durably acknowledged result must remain the last progress event",
            ));
        }
        tracing::info!(
            event = "agent_progress_publication_started",
            node_event_type = %event.r#type,
        );
        let progress = self
            .cursor
            .bind_progress(verified, event, occurred_at_unix_millis)
            .map_err(AgentProgressPublishError::InvalidFrame)?;
        self.pending = Some(PendingAgentProgress {
            frame: progress.into_frame(),
            deferred_durability,
            attempts: 0,
            rejection: None,
            result,
        });
        let publication = self.drive_retained_progress().await;
        match &publication {
            Ok(AgentProgressPublishOutcome::Acknowledged { sequence }) => {
                tracing::info!(
                    event = "agent_progress_publication_completed",
                    publication_disposition = "acknowledged",
                    sequence,
                );
            }
            Ok(AgentProgressPublishOutcome::Held) => {}
            Ok(AgentProgressPublishOutcome::Rejected { sequence }) => {
                tracing::warn!(
                    event = "agent_progress_publication_completed",
                    publication_disposition = "rejected",
                    sequence,
                    retryable = false,
                );
            }
            Err(error) => {
                // FU-299 fault line: the registry sentence as msg, plus code,
                // action, retryable and the safe cause chain; event and
                // error_code stay for the queries that read them.
                elitea_faults::fault!(
                    tracing::Level::WARN,
                    error,
                    renderers = crate::diagnostics::SAFE_CAUSES,
                    event = "agent_progress_publication_failed",
                    error_code = error.code()
                );
            }
        }
        publication
    }

    /// Resume only the exact frame retained after retryable uncertainty.
    ///
    /// # Errors
    ///
    /// Returns a stable invalid-state error when no unresolved frame exists.
    pub(crate) async fn resume_pending(
        &mut self,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        if self.failed_closed {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher failed closed after a nonretryable outcome",
            ));
        }
        if self.pending.is_none() {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher has no pending frame",
            ));
        }
        self.drive_retained_progress().await
    }

    async fn drive_retained_progress(
        &mut self,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        let result = self.deliver_pending().await;
        if result.as_ref().is_err_and(|error| !error.retryable()) {
            self.failed_closed = true;
        }
        result
    }

    async fn deliver_pending(
        &mut self,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        loop {
            if let Some(outcome) = self.finish_rejected_progress().await? {
                return Ok(outcome);
            }
            if self.replay.is_some() {
                match self.drive_replay().await? {
                    ProgressDrive::Continue => continue,
                    ProgressDrive::Complete(outcome) => return Ok(outcome),
                }
            }
            if self.live.is_none() {
                self.start_next_session().await?;
                continue;
            }
            if let ProgressDrive::Complete(outcome) = self.drive_live().await? {
                return Ok(outcome);
            }
        }
    }

    async fn finish_rejected_progress(
        &mut self,
    ) -> Result<Option<AgentProgressPublishOutcome>, AgentProgressPublishError> {
        if self
            .pending
            .as_ref()
            .is_none_or(|pending| pending.rejection.is_none())
        {
            return Ok(None);
        }
        self.close_live().await;
        let sequence = self
            .pending
            .as_ref()
            .ok_or(AgentProgressPublishError::InvalidState(
                "the progress publisher lost its rejected frame",
            ))?
            .frame
            .sequence;
        Ok(Some(AgentProgressPublishOutcome::Rejected { sequence }))
    }

    async fn drive_replay(&mut self) -> Result<ProgressDrive, AgentProgressPublishError> {
        if self.replay_result.is_none() {
            let result = self
                .replay
                .as_mut()
                .ok_or(AgentProgressPublishError::InvalidState(
                    "the progress publisher lost its replay session",
                ))?
                .wait()
                .await;
            self.replay_result = Some(result);
            return Ok(ProgressDrive::Continue);
        }

        let close = self
            .replay
            .as_mut()
            .ok_or(AgentProgressPublishError::InvalidState(
                "the progress publisher lost its replay session",
            ))?
            .close()
            .await;
        self.replay = None;
        let result = self
            .replay_result
            .take()
            .ok_or(AgentProgressPublishError::InvalidState(
                "the progress publisher lost its replay result",
            ))?;
        match result {
            Ok(decision) => {
                if close.is_err() {
                    tracing::warn!(
                        "progress replay stream close failed after a bound Main decision"
                    );
                }
                self.commit_progress_decision(decision)
                    .map(ProgressDrive::Complete)
            }
            Err(error) if self.can_retry(&error) => {
                if close.is_err() {
                    tracing::warn!(
                        "progress replay stream close failed after delivery uncertainty"
                    );
                }
                Ok(ProgressDrive::Continue)
            }
            Err(error) => Err(AgentProgressPublishError::Output(error)),
        }
    }

    async fn start_next_session(&mut self) -> Result<(), AgentProgressPublishError> {
        if self
            .pending
            .as_ref()
            .is_some_and(|pending| pending.attempts >= self.max_output_sessions)
        {
            return Err(AgentProgressPublishError::Output(
                OutputGrpcError::Unavailable("the bounded progress output attempts were exhausted"),
            ));
        }
        let expected = &self
            .pending
            .as_ref()
            .ok_or(AgentProgressPublishError::InvalidState(
                "the progress publisher lost its pending frame",
            ))?
            .frame;
        let reopened = match self.first.take() {
            Some(prepared) => ReopenedAgentProgress::Empty(prepared),
            None => self
                .factory
                .reopen_progress(expected)
                .await
                .map_err(AgentProgressPublishError::Preflight)?,
        };
        let pending = self
            .pending
            .as_mut()
            .ok_or(AgentProgressPublishError::InvalidState(
                "the progress publisher lost its pending frame",
            ))?;
        pending.attempts += 1;
        let result = match reopened {
            ReopenedAgentProgress::Empty(prepared) => {
                match self.connector.connect_progress(prepared).await {
                    Ok(session) => {
                        self.live = Some(LiveAgentProgressSession::Ready(session));
                        return Ok(());
                    }
                    Err(error) => error,
                }
            }
            ReopenedAgentProgress::Pending(prepared) => {
                match self
                    .connector
                    .start_progress_replay(prepared, &pending.frame)
                    .await
                {
                    Ok(replay) => {
                        self.replay = Some(replay);
                        return Ok(());
                    }
                    Err(error) => error,
                }
            }
        };
        if self.can_retry(&result) {
            Ok(())
        } else {
            Err(AgentProgressPublishError::Output(result))
        }
    }

    async fn drive_live(&mut self) -> Result<ProgressDrive, AgentProgressPublishError> {
        if matches!(self.live, Some(LiveAgentProgressSession::InFlight(_))) {
            return match self.recover_inflight_decision().await? {
                Some(decision) => self
                    .commit_progress_decision(decision)
                    .map(ProgressDrive::Complete),
                None => Ok(ProgressDrive::Continue),
            };
        }

        let pending = self
            .pending
            .as_mut()
            .ok_or(AgentProgressPublishError::InvalidState(
                "the progress publisher lost its pending frame",
            ))?;
        // Only the first try of a gathered frame may go before its spool
        // write; a retry is written first, like every other frame.
        let deferred = pending.deferred_durability && pending.attempts == 0;
        if pending.attempts == 0 {
            pending.attempts = 1;
        }
        let Some(LiveAgentProgressSession::Ready(session)) = self.live.take() else {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher lost its ready output session",
            ));
        };
        self.live = Some(LiveAgentProgressSession::InFlight(session));
        let decision = match self.live.as_mut() {
            Some(LiveAgentProgressSession::InFlight(session)) => {
                if deferred {
                    session.publish_progress_deferred(&pending.frame).await
                } else {
                    session.publish_progress(&pending.frame).await
                }
            }
            Some(LiveAgentProgressSession::Ready(_)) | None => {
                return Err(AgentProgressPublishError::InvalidState(
                    "the progress publisher lost its in-flight output session",
                ));
            }
        };
        match decision {
            Ok(ProgressReplayDecision::Acknowledged(acknowledged)) => {
                let Some(LiveAgentProgressSession::InFlight(session)) = self.live.take() else {
                    return Err(AgentProgressPublishError::InvalidState(
                        "the progress publisher lost its acknowledged output session",
                    ));
                };
                self.live = Some(LiveAgentProgressSession::Ready(session));
                self.commit_progress_decision(ProgressReplayDecision::Acknowledged(acknowledged))
                    .map(ProgressDrive::Complete)
            }
            Ok(ProgressReplayDecision::Rejected(rejected)) => {
                let outcome =
                    self.commit_progress_decision(ProgressReplayDecision::Rejected(rejected))?;
                self.close_live().await;
                Ok(ProgressDrive::Complete(outcome))
            }
            Err(error) => {
                self.close_live().await;
                if self.can_retry(&error) {
                    Ok(ProgressDrive::Continue)
                } else {
                    Err(AgentProgressPublishError::Output(error))
                }
            }
        }
    }

    fn can_retry(&self, error: &OutputGrpcError) -> bool {
        reconnectable_output(error)
            && self
                .pending
                .as_ref()
                .is_some_and(|pending| pending.attempts < self.max_output_sessions)
    }

    fn commit_progress_decision(
        &mut self,
        decision: ProgressReplayDecision,
    ) -> Result<AgentProgressPublishOutcome, AgentProgressPublishError> {
        let sequence = self
            .pending
            .as_ref()
            .ok_or(AgentProgressPublishError::InvalidState(
                "the progress publisher lost its pending frame",
            ))?
            .frame
            .sequence;
        match decision {
            ProgressReplayDecision::Acknowledged(acknowledged) => {
                match self.cursor.commit_progress_durable(acknowledged) {
                    Ok(AgentProgressCommit::Advanced) => {
                        let pending =
                            self.pending
                                .take()
                                .ok_or(AgentProgressPublishError::InvalidState(
                                    "the progress publisher lost its acknowledged frame",
                                ))?;
                        self.acked_result = pending.result.map(|pending| AckedResultArtifact {
                            artifact: pending.artifact,
                            terminal_state: pending.terminal_state,
                        });
                        Ok(AgentProgressPublishOutcome::Acknowledged { sequence })
                    }
                    Ok(AgentProgressCommit::Exhausted(error)) => {
                        self.pending = None;
                        self.failed_closed = true;
                        Err(AgentProgressPublishError::InvalidFrame(error))
                    }
                    Err(error) => Err(AgentProgressPublishError::InvalidFrame(error)),
                }
            }
            ProgressReplayDecision::Rejected(rejected) => {
                let pending =
                    self.pending
                        .as_mut()
                        .ok_or(AgentProgressPublishError::InvalidState(
                            "the progress publisher lost its pending frame",
                        ))?;
                pending.rejection = Some(rejected);
                Ok(AgentProgressPublishOutcome::Rejected { sequence })
            }
        }
    }

    async fn close_live(&mut self) {
        close_live_session(&mut self.live).await;
    }

    async fn recover_inflight_decision(
        &mut self,
    ) -> Result<Option<ProgressReplayDecision>, AgentProgressPublishError> {
        let frame = &self
            .pending
            .as_ref()
            .ok_or(AgentProgressPublishError::InvalidState(
                "the progress publisher lost its in-flight frame",
            ))?
            .frame;
        let Some(LiveAgentProgressSession::InFlight(session)) = self.live.as_mut() else {
            return Err(AgentProgressPublishError::InvalidState(
                "the progress publisher has no in-flight output session",
            ));
        };
        let close = session.close().await;
        let decision = session
            .take_progress_decision(frame)
            .map_err(AgentProgressPublishError::Output)?;
        self.live = None;
        if decision.is_none() && close.is_err() {
            tracing::warn!("progress output session closed without a retained bound decision");
        }
        Ok(decision)
    }

    #[cfg(test)]
    pub(super) fn into_test_acked_full_message(self) -> Option<AgentResultArtifact> {
        self.acked_result
            .filter(|proof| proof.terminal_state == AgentTerminalState::Completed)
            .map(|proof| proof.artifact)
    }

    #[cfg(test)]
    pub(super) fn into_test_acked_result(
        self,
    ) -> Option<(AgentTerminalState, AgentResultArtifact)> {
        self.acked_result
            .map(|proof| (proof.terminal_state, proof.artifact))
    }
}

/// How a text batch that could not be sent before the terminal ends the
/// terminal: the batch stays the pending frame, which a terminal cannot
/// replace, so the run's recovery owns what happens next.
fn terminal_error_of_flush(error: AgentProgressPublishError) -> FreshAgentTerminalError {
    match error {
        AgentProgressPublishError::InvalidFrame(error) => {
            FreshAgentTerminalError::InvalidFrame(error)
        }
        AgentProgressPublishError::Preflight(error) => FreshAgentTerminalError::Preflight(error),
        AgentProgressPublishError::Output(error) => FreshAgentTerminalError::Output(error),
        AgentProgressPublishError::InvalidConfiguration(_)
        | AgentProgressPublishError::InvalidState(_) => FreshAgentTerminalError::RecoveryRequired(
            "streamed text could not be published before the terminal",
        ),
    }
}

fn bind_selected_terminal(
    cursor: AgentExecutionOutputCursor,
    result_binding: &AgentResultBinding,
    acked_result: Option<AckedResultArtifact>,
    selection: FreshAgentTerminalSelection,
    pending: Option<PendingAgentProgress>,
    verified: &VerifiedAgentCommand,
    occurred_at_unix_millis: i64,
) -> Result<(ClaimBoundAgentTerminal, Option<ExecutionOutputFrameV1>), FreshAgentTerminalError> {
    if pending
        .as_ref()
        .is_some_and(|pending| pending.rejection.is_none())
    {
        return Err(FreshAgentTerminalError::RecoveryRequired(
            "progress remains unacknowledged before terminal publication",
        ));
    }
    if let Some(expected_state) = selection.result_state() {
        if pending.is_some() {
            return Err(FreshAgentTerminalError::InvalidState(
                "a rejected progress frame cannot become a result terminal",
            ));
        }
        let result = acked_result.ok_or(FreshAgentTerminalError::InvalidState(
            "the result terminal requires an acknowledged result event",
        ))?;
        if result.terminal_state != expected_state {
            return Err(FreshAgentTerminalError::InvalidState(
                "the acknowledged result event does not match the selected terminal",
            ));
        }
        let result = result_binding
            .bind_artifact(expected_state, result.artifact)
            .map_err(FreshAgentTerminalError::InvalidFrame)?;
        let terminal = cursor
            .bind_result_terminal(verified, result, occurred_at_unix_millis)
            .map_err(FreshAgentTerminalError::InvalidFrame)?;
        return Ok((terminal, None));
    }
    match (selection, pending) {
        (FreshAgentTerminalSelection::Failure(failure), None) => cursor
            .bind_failure_terminal(verified, failure, occurred_at_unix_millis)
            .map(|terminal| (terminal, None))
            .map_err(FreshAgentTerminalError::InvalidFrame),
        (FreshAgentTerminalSelection::Failure(_), Some(pending)) => {
            let rejection = pending
                .rejection
                .ok_or(FreshAgentTerminalError::InvalidState(
                    "the rejected progress proof is unavailable",
                ))?;
            cursor
                .bind_rejected_progress_terminal(verified, rejection, occurred_at_unix_millis)
                .map(|terminal| (terminal, Some(pending.frame)))
                .map_err(FreshAgentTerminalError::InvalidFrame)
        }
        _ => Err(FreshAgentTerminalError::InvalidState(
            "the selected terminal state is malformed",
        )),
    }
}

async fn close_live_session<S: AgentProgressSession>(
    live: &mut Option<LiveAgentProgressSession<S>>,
) {
    if let Some(session) = live.as_mut() {
        let session = match session {
            LiveAgentProgressSession::Ready(session)
            | LiveAgentProgressSession::InFlight(session) => session,
        };
        if session.close().await.is_err() {
            tracing::warn!("progress output session close failed after delivery uncertainty");
        }
    }
    *live = None;
}

/// Send the terminal over the live session, if there is a ready one that has a
/// terminal lane. `None` is not a failure: the caller closes the session and
/// the terminal takes the fresh-stream path, which accepts the terminal a
/// failed attempt left durable in the spool (exact bytes only).
async fn publish_terminal_live<S: AgentProgressSession>(
    live: &mut Option<LiveAgentProgressSession<S>>,
    verified: &VerifiedAgentCommand,
    terminal: &ExecutionOutputFrameV1,
) -> Option<DurablyAckedTerminal> {
    let Some(LiveAgentProgressSession::Ready(session)) = live.as_mut() else {
        return None;
    };
    match session.publish_terminal(verified, terminal).await {
        Ok(acknowledged) => acknowledged,
        Err(error) => {
            tracing::warn!(
                event = "agent_terminal_live_send_failed",
                error = %error,
                "the terminal could not be acknowledged on the live output stream; replaying it on a fresh one"
            );
            None
        }
    }
}

pub(super) async fn prepare_fresh_terminal_spool(
    first: Option<PreparedOutputSpool>,
    factory: AgentOutputSpoolFactory,
    terminal: &ExecutionOutputFrameV1,
    replaced_progress: Option<ExecutionOutputFrameV1>,
) -> Result<(PreparedOutputSpool, AgentOutputSpoolReopener), FreshAgentTerminalError> {
    let prepared = if let Some(expected) = replaced_progress {
        let reopened = factory
            .reopen_progress(&expected)
            .await
            .map_err(FreshAgentTerminalError::Preflight)?;
        let ReopenedAgentProgress::Pending(mut prepared) = reopened else {
            return Err(FreshAgentTerminalError::RecoveryRequired(
                "the rejected progress frame is not durably recoverable",
            ));
        };
        let terminal_for_replace = terminal.clone();
        tokio::task::spawn_blocking(move || {
            prepared.replace_pending_exact(&expected, &terminal_for_replace)?;
            Ok::<_, OutputGrpcError>(prepared)
        })
        .await
        .map_err(|_| {
            FreshAgentTerminalError::Output(OutputGrpcError::Unavailable(
                "the terminal replacement task did not complete",
            ))
        })?
        .map_err(FreshAgentTerminalError::Output)?
    } else {
        let mut prepared = match first {
            Some(prepared) => prepared,
            None => factory
                .reopen()
                .await
                .map_err(FreshAgentTerminalError::Preflight)?,
        };
        // A terminal the live stream made durable before it failed is exactly
        // these bytes: it is replayed, not written a second time.
        let already_durable = prepared.pending_frame_count() == 1 && prepared.replays(terminal);
        if prepared.pending_frame_count() != 0 && !already_durable {
            return Err(FreshAgentTerminalError::RecoveryRequired(
                "the output spool is not empty before terminal publication",
            ));
        }
        if already_durable {
            prepared
        } else {
            let terminal_for_persist = terminal.clone();
            tokio::task::spawn_blocking(move || {
                prepared.persist(terminal_for_persist)?;
                Ok::<_, OutputGrpcError>(prepared)
            })
            .await
            .map_err(|_| {
                FreshAgentTerminalError::Output(OutputGrpcError::Unavailable(
                    "the terminal persistence task did not complete",
                ))
            })?
            .map_err(FreshAgentTerminalError::Output)?
        }
    };
    Ok((prepared, factory.seal_terminal(terminal.encode_to_vec())))
}

fn result_artifact_for_event(
    verified: &VerifiedAgentCommand,
    event: &NodeEventV1,
) -> Result<AgentResultArtifact, ProtocolError> {
    if terminal_state_for_result_event(event).is_none() {
        return Err(ProtocolError::InvalidInput(
            "the result artifact requires a result-bearing event",
        ));
    }
    let browser_json = encode_current_node_event_json(event)?;
    let value = digest::digest(&digest::SHA256, &browser_json);
    let mut sha256 = [0_u8; 32];
    sha256.copy_from_slice(value.as_ref());
    let byte_length = u64::try_from(browser_json.len()).map_err(|_| {
        ProtocolError::ResourceExhausted("the result event exceeds the artifact length limit")
    })?;
    let event_suffix = match event.r#type.as_str() {
        "full_message" => "full-message",
        "agent_hitl_interrupt" => "hitl-interrupt",
        "mcp_authorization_required" => "mcp-authorization-required",
        _ => {
            return Err(ProtocolError::InvalidInput(
                "the result artifact requires a result-bearing event",
            ));
        }
    };
    Ok(AgentResultArtifact {
        artifact_id: format!(
            "node-event:{}:{event_suffix}",
            verified.command().execution_id,
        ),
        immutable_version: sha256_version(&sha256),
        byte_length,
        digest: sha256,
    })
}

pub(super) fn terminal_state_for_result_event(event: &NodeEventV1) -> Option<AgentTerminalState> {
    match event.r#type.as_str() {
        // ADR-0045: a `full_message` that carries `step_limit_reached: true`
        // ends the run at its step limit. Any other `full_message` completes.
        "full_message" if step_limit_reached(event) => Some(AgentTerminalState::StepLimitReached),
        "full_message" => Some(AgentTerminalState::Completed),
        "agent_hitl_interrupt" => Some(AgentTerminalState::PausedHitl),
        "mcp_authorization_required" => Some(AgentTerminalState::PausedMcpAuth),
        _ => None,
    }
}

/// Whether a result event's metadata says that the run ended at its step
/// limit. Metadata that does not read is not that flag.
fn step_limit_reached(event: &NodeEventV1) -> bool {
    serde_json::from_slice::<serde_json::Value>(&event.response_metadata).is_ok_and(|metadata| {
        metadata.get(crate::agents::unattended::STEP_LIMIT_REACHED_METADATA_KEY)
            == Some(&serde_json::Value::Bool(true))
    })
}

fn sha256_version(digest: &[u8; 32]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut version = String::with_capacity(7 + 64);
    version.push_str("sha256:");
    for byte in digest {
        version.push(char::from(HEX[usize::from(byte >> 4)]));
        version.push(char::from(HEX[usize::from(byte & 0x0f)]));
    }
    version
}

/// Sealed execution-bound spool factory retained across bounded reconnects.
pub(crate) struct AgentOutputSpoolReopener {
    factory: AgentOutputSpoolFactory,
    expected_terminal: Vec<u8>,
}

impl AgentOutputSpoolReopener {
    #[allow(dead_code)] // Used by the next bounded reconnect slice.
    pub(crate) async fn reopen(&self) -> Result<PreparedOutputSpool, AgentOutputPreflightError> {
        let prepared = self.factory.reopen().await?;
        let is_exact_terminal = prepared.pending_frame_count() == 1
            && prepared
                .pending_replay_frame()
                .is_some_and(|frame| frame.encode_to_vec() == self.expected_terminal);
        if !is_exact_terminal {
            return Err(AgentOutputPreflightError::InvalidDurableState(
                "the pending terminal output changed after recovery admission",
            ));
        }
        Ok(prepared)
    }

    /// Atomically replace the exact admitted terminal and advance the sealed
    /// reconnect proof only after the filesystem CAS succeeds.
    pub(super) async fn replace_expected_terminal(
        &mut self,
        expected: &ExecutionOutputFrameV1,
        replacement: &ExecutionOutputFrameV1,
    ) -> Result<PreparedOutputSpool, AgentOutputPreflightError> {
        if expected.encode_to_vec() != self.expected_terminal {
            return Err(AgentOutputPreflightError::InvalidDurableState(
                "the terminal replacement does not match recovery admission",
            ));
        }
        let mut prepared = self.reopen().await?;
        let expected = expected.clone();
        let replacement = replacement.clone();
        let replacement_bytes = replacement.encode_to_vec();
        let prepared = tokio::task::spawn_blocking(move || {
            prepared.replace_pending_exact(&expected, &replacement)?;
            Ok::<_, OutputGrpcError>(prepared)
        })
        .await
        .map_err(|_| {
            AgentOutputPreflightError::Unavailable(
                "the terminal output replacement task did not complete",
            )
        })?
        .map_err(AgentOutputPreflightError::Output)?;
        self.expected_terminal = replacement_bytes;
        Ok(prepared)
    }
}

/// Bounded fresh-session policy for exact accepted-terminal recovery.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct AgentTerminalRecoveryConfig {
    max_output_sessions: usize,
}

impl AgentTerminalRecoveryConfig {
    /// Validate the number of complete output-stream attempts per terminal.
    ///
    /// # Errors
    ///
    /// Rejects zero and values above the deployed v1 ceiling of eight.
    pub fn new(max_output_sessions: usize) -> Result<Self, AgentTerminalRecoveryError> {
        if !(MIN_OUTPUT_SESSIONS..=MAX_OUTPUT_SESSIONS).contains(&max_output_sessions) {
            return Err(AgentTerminalRecoveryError::InvalidConfiguration(
                "the terminal recovery session limit is outside the approved range",
            ));
        }
        Ok(Self {
            max_output_sessions,
        })
    }

    pub(super) const fn max_output_sessions(self) -> usize {
        self.max_output_sessions
    }
}

/// Confirmed outcome of replay, settlement and command retirement (double ack).
#[derive(Debug)]
pub struct AcceptedTerminalRecoveryCompletion {
    execution_kind: AgentExecutionKind,
    sequence: u64,
    settlement_receipt_id: String,
}

impl AcceptedTerminalRecoveryCompletion {
    #[must_use]
    pub const fn execution_kind(&self) -> AgentExecutionKind {
        self.execution_kind
    }

    #[must_use]
    pub const fn sequence(&self) -> u64 {
        self.sequence
    }

    #[must_use]
    pub fn settlement_receipt_id(&self) -> &str {
        &self.settlement_receipt_id
    }
}

/// Confirmed outcome of a fresh pre-invocation failure terminal.
#[derive(Debug)]
#[allow(dead_code)] // Returned by the capability-gated fresh coordinator.
pub(crate) struct AgentFailureTerminalCompletion {
    execution_kind: AgentExecutionKind,
    sequence: u64,
    failure: RuntimeFailureKind,
    settlement_receipt_id: String,
}

#[allow(dead_code)] // Observed by the next whole-delivery coordinator.
impl AgentFailureTerminalCompletion {
    #[must_use]
    pub(crate) const fn execution_kind(&self) -> AgentExecutionKind {
        self.execution_kind
    }

    #[must_use]
    pub(crate) const fn sequence(&self) -> u64 {
        self.sequence
    }

    #[must_use]
    pub(crate) const fn failure(&self) -> RuntimeFailureKind {
        self.failure
    }

    #[must_use]
    pub(crate) fn settlement_receipt_id(&self) -> &str {
        &self.settlement_receipt_id
    }
}

/// Data-free failure for fresh terminal publication and retirement.
#[derive(Debug)]
#[allow(dead_code)] // Returned by the capability-gated fresh coordinator.
pub(crate) enum AgentFailureTerminalError {
    Lease(ClaimLeaseError),
    Clock(&'static str),
    InvalidDurableState(ProtocolError),
    Preflight(AgentOutputPreflightError),
    Output(OutputGrpcError),
    Settlement(AgentControlError),
    CommandBus(CommandBusError),
}

#[allow(dead_code)] // Observed by the next whole-delivery coordinator.
impl AgentFailureTerminalError {
    /// Stable low-cardinality category for logs and metrics.
    #[must_use]
    pub(crate) const fn code(&self) -> &'static str {
        match self {
            Self::Lease(_) => "agent_failure_terminal.lease_lost",
            Self::Clock(_) => "agent_failure_terminal.invalid_clock",
            Self::InvalidDurableState(_) => "agent_failure_terminal.invalid_durable_state",
            Self::Preflight(error) => error.code(),
            Self::Output(error) if reconnectable_output(error) => {
                "agent_failure_terminal.output_unavailable"
            }
            Self::Output(_) => "agent_failure_terminal.output_rejected",
            Self::Settlement(_) => "agent_failure_terminal.settlement_failed",
            Self::CommandBus(error) => error.code(),
        }
    }

    #[must_use]
    pub(crate) fn retryable(&self) -> bool {
        match self {
            Self::Lease(error) => error.retryable(),
            Self::Preflight(error) => error.retryable(),
            Self::Output(error) => reconnectable_output(error),
            Self::Settlement(error) => error.retryable(),
            Self::CommandBus(error) => error.retryable(),
            Self::Clock(_) | Self::InvalidDurableState(_) => false,
        }
    }
}

impl fmt::Display for AgentFailureTerminalError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Lease(error) => write!(formatter, "terminal lease validation failed: {error}"),
            Self::Clock(message) => formatter.write_str(message),
            Self::InvalidDurableState(error) => {
                write!(formatter, "the fresh terminal is invalid: {error}")
            }
            Self::Preflight(error) => write!(formatter, "terminal spool recovery failed: {error}"),
            Self::Output(error) => write!(formatter, "terminal output delivery failed: {error}"),
            Self::Settlement(error) => write!(formatter, "terminal settlement failed: {error}"),
            Self::CommandBus(error) => {
                write!(formatter, "terminal command retirement failed: {error}")
            }
        }
    }
}

impl std::error::Error for AgentFailureTerminalError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Lease(error) => Some(error),
            Self::InvalidDurableState(error) => Some(error),
            Self::Preflight(error) => Some(error),
            Self::Output(error) => Some(error),
            Self::Settlement(error) => Some(error),
            Self::CommandBus(error) => Some(error),
            Self::Clock(_) => None,
        }
    }
}

/// Data-free failure for the exact terminal recovery lifecycle.
#[derive(Debug)]
pub enum AgentTerminalRecoveryError {
    InvalidConfiguration(&'static str),
    InvalidDurableState(ProtocolError),
    Preflight(AgentOutputPreflightError),
    Output(OutputGrpcError),
    Settlement(AgentControlError),
    CommandBus(CommandBusError),
}

impl AgentTerminalRecoveryError {
    /// Stable low-cardinality category for operator logs and metrics.
    #[must_use]
    pub const fn code(&self) -> &'static str {
        match self {
            Self::InvalidConfiguration(_) => "agent_terminal_recovery.invalid_configuration",
            Self::InvalidDurableState(_) => "agent_terminal_recovery.invalid_durable_state",
            Self::Preflight(error) => error.code(),
            Self::Output(error) if reconnectable_output(error) => {
                "agent_terminal_recovery.output_unavailable"
            }
            Self::Output(_) => "agent_terminal_recovery.output_rejected",
            Self::Settlement(_) => "agent_terminal_recovery.settlement_failed",
            Self::CommandBus(error) => error.code(),
        }
    }

    /// Whether redelivery can make progress without changing immutable input.
    #[must_use]
    pub const fn retryable(&self) -> bool {
        match self {
            Self::Preflight(error) => error.retryable(),
            Self::Output(error) => reconnectable_output(error),
            Self::Settlement(error) => error.retryable(),
            Self::CommandBus(error) => error.retryable(),
            Self::InvalidConfiguration(_) | Self::InvalidDurableState(_) => false,
        }
    }
}

impl fmt::Display for AgentTerminalRecoveryError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfiguration(message) => formatter.write_str(message),
            Self::InvalidDurableState(error) => {
                write!(formatter, "the recovered terminal is invalid: {error}")
            }
            Self::Preflight(error) => write!(formatter, "terminal spool recovery failed: {error}"),
            Self::Output(error) => write!(formatter, "terminal output replay failed: {error}"),
            Self::Settlement(error) => write!(formatter, "terminal settlement failed: {error}"),
            Self::CommandBus(error) => {
                write!(formatter, "terminal command retirement failed: {error}")
            }
        }
    }
}

impl std::error::Error for AgentTerminalRecoveryError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::InvalidDurableState(error) => Some(error),
            Self::Preflight(error) => Some(error),
            Self::Output(error) => Some(error),
            Self::Settlement(error) => Some(error),
            Self::CommandBus(error) => Some(error),
            Self::InvalidConfiguration(_) => None,
        }
    }
}

/// One fresh output-stream attempt. The private trait keeps transport injection
/// inside this crate while allowing deterministic lifecycle tests.
#[async_trait]
#[allow(dead_code)] // Production composition is intentionally capability-gated.
pub(crate) trait AgentTerminalReplay: Send + Sync {
    /// Replay the sole exact terminal. Every error must leave its durable bytes
    /// intact so a sealed reopener can verify the next attempt.
    async fn replay_terminal(
        &self,
        spool: PreparedOutputSpool,
        verified: &VerifiedAgentCommand,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<DurablyAckedTerminal, OutputGrpcError>;
}

#[async_trait]
pub(crate) trait ToolkitTerminalReplay: Send + Sync {
    async fn replay_toolkit_terminal(
        &self,
        spool: PreparedOutputSpool,
        verified: &VerifiedToolkitExecuteReadCommand,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<DurablyAckedTerminal, OutputGrpcError>;
}

#[async_trait]
impl AgentTerminalReplay for Channel {
    async fn replay_terminal(
        &self,
        spool: PreparedOutputSpool,
        verified: &VerifiedAgentCommand,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<DurablyAckedTerminal, OutputGrpcError> {
        spool
            .replay_terminal(self.clone(), verified, expected)
            .await
    }
}

#[async_trait]
impl ToolkitTerminalReplay for Channel {
    async fn replay_toolkit_terminal(
        &self,
        spool: PreparedOutputSpool,
        verified: &VerifiedToolkitExecuteReadCommand,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<DurablyAckedTerminal, OutputGrpcError> {
        spool
            .replay_terminal(self.clone(), verified, expected)
            .await
    }
}

/// Publish and retire one canonical failure observed before native ADK entry.
///
/// A final supervised lease poll linearizes server Stop and fatal lease loss.
/// Only after that poll does the coordinator sample occurrence time and apply
/// the inclusive command deadline. The terminal is durably persisted before
/// the first output attempt; every reconnect must prove the same exact bytes.
#[allow(dead_code)] // Enabled with the owned fresh-invocation coordinator.
pub(crate) fn publish_pre_invocation_terminal<'a, R, C, T, K>(
    control: Arc<AgentControlClient<R>>,
    retirer: &'a CommandRetirer<C>,
    replay: &'a T,
    terminal: PreInvocationTerminal,
    clock: Arc<K>,
    recovery_config: AgentTerminalRecoveryConfig,
) -> TerminalFuture<'a, Result<AgentFailureTerminalCompletion, AgentFailureTerminalError>>
where
    R: ControlRpc + 'static,
    C: CommandRetirementClient + 'a,
    T: AgentTerminalReplay + 'a,
    K: UnixMillisClock,
{
    let (terminal, reservation) = terminal.into_failure_terminal();
    Box::pin(async move {
        let result = publish_agent_failure_terminal(
            control,
            retirer,
            replay,
            terminal,
            clock,
            recovery_config,
        )
        .await;
        drop(reservation);
        result
    })
}

/// Publish any sealed failure terminal created before native ADK submission.
enum BoundFailureAuthority {
    Output(Box<crate::protocol::control::AgentExecutionOutputAuthority>),
    Recovery(Box<crate::protocol::control::LeasedAgentOutputRecovery>),
}

impl BoundFailureAuthority {
    fn claim_handoff_watermark(&self) -> u64 {
        match self {
            Self::Output(auth) => auth.claim_handoff_watermark(),
            Self::Recovery(auth) => auth.claim_handoff_watermark(),
        }
    }

    fn bind_failure_terminal_at(
        self,
        verified: &VerifiedAgentCommand,
        failure: RuntimeFailureKind,
        occurred_at_unix_millis: i64,
        sequence: u64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        match self {
            Self::Output(auth) => {
                auth.bind_failure_terminal_at(verified, failure, occurred_at_unix_millis, sequence)
            }
            Self::Recovery(auth) => {
                auth.bind_failure_terminal_at(verified, failure, occurred_at_unix_millis, sequence)
            }
        }
    }

    fn bind_failure_terminal(
        self,
        verified: &VerifiedAgentCommand,
        failure: RuntimeFailureKind,
        occurred_at_unix_millis: i64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        match self {
            Self::Output(auth) => {
                auth.bind_failure_terminal(verified, failure, occurred_at_unix_millis)
            }
            Self::Recovery(auth) => {
                auth.bind_failure_terminal(verified, failure, occurred_at_unix_millis)
            }
        }
    }
}

async fn bind_and_hydrate_failure_frame(
    verified: &VerifiedAgentCommand,
    output_authority: BoundFailureAuthority,
    lease: &ClaimLeaseMonitor,
    proposed_failure: RuntimeFailureKind,
    next_sequence_override: Option<u64>,
    clock: &impl UnixMillisClock,
) -> Result<ExecutionOutputFrameV1, AgentFailureTerminalError> {
    let mut failure = match lease.check_now().await {
        Ok(()) => proposed_failure,
        Err(ClaimLeaseError::Cancelled(_)) => RuntimeFailureKind::Cancelled,
        Err(error) => return Err(AgentFailureTerminalError::Lease(error)),
    };
    let occurred_at_unix_millis = clock.now_unix_millis();
    if occurred_at_unix_millis <= 0 {
        return Err(AgentFailureTerminalError::Clock(
            "the wall clock cannot publish the agent terminal",
        ));
    }
    failure = failure_after_deadline(
        failure,
        occurred_at_unix_millis,
        verified.command().deadline_unix_millis,
    );
    if failure == RuntimeFailureKind::PipelineCodeFailed {
        // #2234: a restart between the node failure and this terminal
        // emptied the in-memory slot of the failed program's output;
        // refill it from the durable copy the failing node kept.
        let command = verified.command();
        crate::protocol::terminal_detail::hydrate(&ExecutionIdentityV1 {
            tenant_id: command.tenant_id.clone(),
            resource_project_id: command.resource_project_id.clone(),
            execution_id: command.execution_id.clone(),
            generation: command.generation,
            ..ExecutionIdentityV1::default()
        })
        .await;
    }
    match next_sequence_override
        .filter(|sequence| *sequence > output_authority.claim_handoff_watermark())
    {
        Some(sequence) => output_authority.bind_failure_terminal_at(
            verified,
            failure,
            occurred_at_unix_millis,
            sequence,
        ),
        None => output_authority.bind_failure_terminal(verified, failure, occurred_at_unix_millis),
    }
    .map_err(AgentFailureTerminalError::InvalidDurableState)
}

#[allow(clippy::too_many_arguments)]
async fn publish_bound_failure_terminal<R, C, T, K>(
    control: Arc<AgentControlClient<R>>,
    retirer: &CommandRetirer<C>,
    replay: &T,
    delivery: crate::transport::command_bus::CommandDelivery,
    verified: VerifiedAgentCommand,
    output_authority: BoundFailureAuthority,
    output: PreparedAgentOutput,
    lease: ClaimLeaseMonitor,
    proposed_failure: RuntimeFailureKind,
    next_sequence_override: Option<u64>,
    clock: &K,
    recovery_config: AgentTerminalRecoveryConfig,
) -> Result<AgentFailureTerminalCompletion, AgentFailureTerminalError>
where
    R: ControlRpc + 'static,
    C: CommandRetirementClient,
    T: AgentTerminalReplay,
    K: UnixMillisClock,
{
    let execution_kind = verified.kind();
    let result = async {
        let frame = bind_and_hydrate_failure_frame(
            &verified,
            output_authority,
            &lease,
            proposed_failure,
            next_sequence_override,
            clock,
        )
        .await?;
        tracing::info!(event = "agent_terminal_spool_persistence_started");
        let (spool, reopener) = output
            .persist_terminal(&frame)
            .await
            .map_err(AgentFailureTerminalError::Output)?;
        tracing::info!(event = "agent_terminal_output_started");
        let main_watermark = frame.claim_handoff_watermark;
        let (acknowledged, frame) = replay_terminal_with_replacement(
            replay,
            &verified,
            frame,
            spool,
            reopener,
            &lease,
            recovery_config.max_output_sessions,
            main_watermark,
        )
        .await
        .map_err(failure_replay_error)?;
        tracing::info!(
            event = "agent_terminal_output_acknowledged",
            sequence = frame.sequence,
        );
        let failure = restored_terminal_failure_kind(&frame).ok_or(
            AgentFailureTerminalError::InvalidDurableState(ProtocolError::InvalidInput(
                "the delivered failure terminal is malformed",
            )),
        )?;
        tracing::info!(event = "agent_settlement_started");
        let receipt = control
            .prepare_agent_settlement(acknowledged)
            .await
            .map_err(AgentFailureTerminalError::Settlement)?;
        tracing::info!(event = "agent_settlement_prepared");
        let settlement_receipt_id = receipt.receipt_id().to_owned();
        tracing::info!(event = "agent_command_retirement_started");
        retirer
            .retire_agent_command(delivery, &verified, receipt.into())
            .await
            .map_err(AgentFailureTerminalError::CommandBus)?;
        tracing::info!(event = "agent_command_retirement_completed");
        Ok(AgentFailureTerminalCompletion {
            execution_kind,
            sequence: frame.sequence,
            failure,
            settlement_receipt_id,
        })
    }
    .await;

    if let Err(error) = lease.close().await {
        tracing::warn!(
            error_code = error.code().as_str(),
            "claim lease supervision ended after failure terminal publication"
        );
    }
    result
}

/// Publish, settle, and retire one canonical failure terminal once.
///
/// This shared owner accepts no request payload or raw fence. Preparation and
/// authenticated authorization failures therefore follow one final-poll,
/// durable-output and retirement implementation.
#[allow(dead_code)] // Called by the next supervised authorization coordinator.
pub(crate) fn publish_agent_failure_terminal<'a, R, C, T, K>(
    control: Arc<AgentControlClient<R>>,
    retirer: &'a CommandRetirer<C>,
    replay: &'a T,
    terminal: AgentFailureTerminal,
    clock: Arc<K>,
    recovery_config: AgentTerminalRecoveryConfig,
) -> TerminalFuture<'a, Result<AgentFailureTerminalCompletion, AgentFailureTerminalError>>
where
    R: ControlRpc + 'static,
    C: CommandRetirementClient + 'a,
    T: AgentTerminalReplay + 'a,
    K: UnixMillisClock,
{
    Box::pin(async move {
        let AgentFailureTerminal {
            delivery,
            verified,
            output_authority,
            output,
            lease,
            proposed_failure,
            next_sequence_override,
        } = terminal;
        Box::pin(publish_bound_failure_terminal(
            control,
            retirer,
            replay,
            delivery,
            verified,
            BoundFailureAuthority::Output(Box::new(output_authority)),
            output,
            lease,
            proposed_failure,
            next_sequence_override,
            clock.as_ref(),
            recovery_config,
        ))
        .await
    })
}

/// Terminalize one expired input-free recovery claim from an empty spool.
///
/// The replacement claim can neither load input nor enter ADK. A final lease
/// poll chooses cancellation/deadline over the proposed safe failure, then the
/// normal durable-output, settlement, and command-retirement chain closes the
/// exact command. This bounds a `MAY_HAVE_STARTED` crash without risking a
/// second model or tool invocation.
#[allow(clippy::too_many_arguments)] // Every claim, lease, spool, and retirement owner is explicit.
pub(crate) fn reconcile_empty_agent_output_recovery<'a, R, C, T, K>(
    control: Arc<AgentControlClient<R>>,
    retirer: &'a CommandRetirer<C>,
    replay: &'a T,
    recovery: EmptyAgentOutputRecovery,
    proposed_failure: RuntimeFailureKind,
    clock: Arc<K>,
    lease_config: ClaimLeaseMonitorConfig,
    recovery_config: AgentTerminalRecoveryConfig,
    cursor_handoff: Option<&'a super::agent_invocation::InProcessCursorHandoff>,
) -> TerminalFuture<'a, Result<AgentFailureTerminalCompletion, AgentFailureTerminalError>>
where
    R: ControlRpc + 'static,
    C: CommandRetirementClient + 'a,
    T: AgentTerminalReplay + 'a,
    K: UnixMillisClock,
{
    Box::pin(async move {
        let (delivery, verified, recovery, output) = recovery.into_parts();
        let (output_authority, lease_handle) = recovery.split_lease_authority();
        let sequence_override = cursor_handoff.and_then(|handoff| {
            (handoff.claim_id == output_authority.claim_id()
                && handoff.next_sequence
                    > output_authority.claim_handoff_watermark().saturating_add(1))
            .then_some(handoff.next_sequence)
        });
        let lease = ClaimLeaseMonitor::start_output_recovery(
            Arc::clone(&control),
            lease_handle,
            Arc::clone(&clock),
            lease_config,
        );
        Box::pin(publish_bound_failure_terminal(
            control,
            retirer,
            replay,
            delivery,
            verified,
            BoundFailureAuthority::Recovery(Box::new(output_authority)),
            output,
            lease,
            proposed_failure,
            sequence_override,
            clock.as_ref(),
            recovery_config,
        ))
        .await
    })
}

/// Replay and retire one terminal already admitted from an ACCEPTED claim.
///
/// No `BeginExecution`, input, authorization or ADK authority exists on this
/// path. The unique lease actor starts immediately but deliberately does not
/// poll before the exact durable terminal's first output attempt. Only a bound
/// output ACK can mint settlement authority, and only the validated settlement
/// receipt can retire the bus command.
pub(crate) fn recover_accepted_terminal<'a, R, C, T, K>(
    control: Arc<AgentControlClient<R>>,
    retirer: &'a CommandRetirer<C>,
    replay: &'a T,
    recovery: AcceptedTerminalOutputRecovery,
    clock: Arc<K>,
    lease_config: ClaimLeaseMonitorConfig,
    recovery_config: AgentTerminalRecoveryConfig,
) -> TerminalFuture<'a, Result<AcceptedTerminalRecoveryCompletion, AgentTerminalRecoveryError>>
where
    R: ControlRpc + 'static,
    C: CommandRetirementClient + 'a,
    T: AgentTerminalReplay + 'a,
    K: UnixMillisClock,
{
    Box::pin(async move {
        let main_watermark = recovery.main_watermark;
        let (delivery, verified, claim, spool, frame, reopener) = recovery.into_parts();
        let execution_kind = verified.kind();
        let lease =
            ClaimLeaseMonitor::start_recovery(Arc::clone(&control), claim, clock, lease_config);

        let result = async {
            tracing::info!(event = "agent_terminal_recovery_output_started");
            let (acknowledged, frame) = replay_terminal_with_replacement(
                replay,
                &verified,
                frame,
                spool,
                reopener,
                &lease,
                recovery_config.max_output_sessions,
                main_watermark,
            )
            .await
            .map_err(recovery_replay_error)?;
            tracing::info!(
                event = "agent_terminal_recovery_output_acknowledged",
                sequence = frame.sequence,
            );

            tracing::info!(event = "agent_settlement_started");
            let receipt = control
                .prepare_agent_settlement(acknowledged)
                .await
                .map_err(AgentTerminalRecoveryError::Settlement)?;
            tracing::info!(event = "agent_settlement_prepared");
            let settlement_receipt_id = receipt.receipt_id().to_owned();
            tracing::info!(event = "agent_command_retirement_started");
            retirer
                .retire_agent_command(delivery, &verified, receipt.into())
                .await
                .map_err(AgentTerminalRecoveryError::CommandBus)?;
            tracing::info!(event = "agent_command_retirement_completed");
            Ok(AcceptedTerminalRecoveryCompletion {
                execution_kind,
                sequence: frame.sequence,
                settlement_receipt_id,
            })
        }
        .await;

        if let Err(error) = lease.close().await {
            tracing::warn!(
                error_code = error.code().as_str(),
                "claim lease supervision ended after terminal recovery"
            );
        }
        result
    })
}

enum ExactTerminalReplayError {
    InvalidDurableState(ProtocolError),
    Preflight(AgentOutputPreflightError),
    Output(OutputGrpcError),
}

#[allow(
    clippy::too_many_arguments,
    reason = "Every exact-terminal replay input is explicit; Main's watermark guards replacement."
)]
async fn replay_terminal_with_replacement<T: AgentTerminalReplay>(
    replay: &T,
    verified: &VerifiedAgentCommand,
    mut frame: ExecutionOutputFrameV1,
    spool: PreparedOutputSpool,
    mut reopener: AgentOutputSpoolReopener,
    lease: &ClaimLeaseMonitor,
    max_output_sessions: usize,
    main_watermark: u64,
) -> Result<(DurablyAckedTerminal, ExecutionOutputFrameV1), ExactTerminalReplayError> {
    let acknowledged = match replay_exact_terminal(
        replay,
        verified,
        &frame,
        spool,
        &reopener,
        max_output_sessions,
    )
    .await
    {
        Ok(acknowledged) => acknowledged,
        // Main already committed a frame its watermark covers: it is never
        // replaced, whatever the answer to its replay.
        Err(error) if frame.sequence <= main_watermark => {
            return Err(ExactTerminalReplayError::Output(error));
        }
        Err(error) => {
            let winner = match output_winner(&error) {
                Some(winner) => winner,
                // FU-290: Main refused this exact frame (bound
                // PROTOCOL_VIOLATION). The same bytes can never be accepted,
                // so it is replaced once by a canonical failure; a refused
                // canonical failure (or an undecidable lease) is returned.
                // W3-1 (C3): a kind newer than that Main is replaced by the
                // older kind it admits under the same wire code.
                None if matches!(
                    error,
                    OutputGrpcError::Protocol(OutputProtocolError::FrameRefused)
                ) && refused_terminal_replacement(&frame).is_some() =>
                {
                    match lease.check_now().await {
                        Ok(()) => failure_after_deadline(
                            refused_terminal_replacement(&frame)
                                .unwrap_or(RuntimeFailureKind::Internal),
                            lease.now_unix_millis(),
                            verified.command().deadline_unix_millis,
                        ),
                        Err(ClaimLeaseError::Cancelled(_)) => RuntimeFailureKind::Cancelled,
                        Err(_) => {
                            return Err(ExactTerminalReplayError::Output(
                                OutputGrpcError::Unavailable(
                                    "the claim lease is unavailable for terminal replacement",
                                ),
                            ));
                        }
                    }
                }
                None => return Err(ExactTerminalReplayError::Output(error)),
            };
            if restored_terminal_failure_kind(&frame) == Some(winner) {
                return Err(ExactTerminalReplayError::Output(error));
            }
            let fence = frame.fence.as_ref().ok_or({
                ExactTerminalReplayError::Output(OutputGrpcError::Protocol(
                    OutputProtocolError::AuthorizationFailed(
                        "the durable terminal fence is unavailable for replacement",
                    ),
                ))
            })?;
            let replacement = build_agent_terminal_output_frame(
                verified,
                fence,
                AgentTerminalOutput::Failure(winner),
                frame.sequence,
                frame.occurred_at_unix_millis,
                frame.claim_handoff_watermark,
            )
            .map_err(ExactTerminalReplayError::InvalidDurableState)?;
            let replacement_spool = reopener
                .replace_expected_terminal(&frame, &replacement)
                .await
                .map_err(ExactTerminalReplayError::Preflight)?;
            frame = replacement;
            replay_exact_terminal(
                replay,
                verified,
                &frame,
                replacement_spool,
                &reopener,
                max_output_sessions,
            )
            .await
            .map_err(ExactTerminalReplayError::Output)?
        }
    };
    Ok((acknowledged, frame))
}

fn recovery_replay_error(error: ExactTerminalReplayError) -> AgentTerminalRecoveryError {
    match error {
        ExactTerminalReplayError::InvalidDurableState(error) => {
            AgentTerminalRecoveryError::InvalidDurableState(error)
        }
        ExactTerminalReplayError::Preflight(error) => AgentTerminalRecoveryError::Preflight(error),
        ExactTerminalReplayError::Output(error) => AgentTerminalRecoveryError::Output(error),
    }
}

fn failure_replay_error(error: ExactTerminalReplayError) -> AgentFailureTerminalError {
    match error {
        ExactTerminalReplayError::InvalidDurableState(error) => {
            AgentFailureTerminalError::InvalidDurableState(error)
        }
        ExactTerminalReplayError::Preflight(error) => AgentFailureTerminalError::Preflight(error),
        ExactTerminalReplayError::Output(error) => AgentFailureTerminalError::Output(error),
    }
}

async fn replay_exact_terminal<T: AgentTerminalReplay>(
    replay: &T,
    verified: &VerifiedAgentCommand,
    frame: &ExecutionOutputFrameV1,
    first: PreparedOutputSpool,
    reopener: &AgentOutputSpoolReopener,
    max_output_sessions: usize,
) -> Result<DurablyAckedTerminal, OutputGrpcError> {
    let mut first = Some(first);
    for attempt in 0..max_output_sessions {
        let spool = match first.take() {
            Some(spool) => spool,
            None => reopener.reopen().await.map_err(preflight_as_output_error)?,
        };
        match replay.replay_terminal(spool, verified, frame).await {
            Ok(acknowledged) => return Ok(acknowledged),
            Err(error) if attempt + 1 < max_output_sessions && reconnectable_output(&error) => {}
            Err(error) => return Err(error),
        }
    }
    Err(OutputGrpcError::Unavailable(
        "the bounded terminal output replay attempts were exhausted",
    ))
}

const fn output_winner(error: &OutputGrpcError) -> Option<RuntimeFailureKind> {
    match error {
        OutputGrpcError::Protocol(OutputProtocolError::CancellationWon) => {
            Some(RuntimeFailureKind::Cancelled)
        }
        OutputGrpcError::Protocol(OutputProtocolError::DeadlineWon) => {
            Some(RuntimeFailureKind::DeadlineExceeded)
        }
        _ => None,
    }
}

pub(super) const fn reconnectable_output(error: &OutputGrpcError) -> bool {
    matches!(
        error,
        OutputGrpcError::Unavailable(_)
            | OutputGrpcError::Protocol(OutputProtocolError::DependencyUnavailable)
            | OutputGrpcError::Spool(
                SpoolError::OwnershipUnavailable(_) | SpoolError::Unavailable { .. }
            )
    )
}

fn preflight_as_output_error(error: AgentOutputPreflightError) -> OutputGrpcError {
    match error {
        AgentOutputPreflightError::Output(error) => error,
        AgentOutputPreflightError::InvalidConfiguration(message) => {
            OutputGrpcError::InvalidConfiguration(message)
        }
        AgentOutputPreflightError::InvalidDurableState(message) => {
            OutputGrpcError::Protocol(OutputProtocolError::AuthorizationFailed(message))
        }
        AgentOutputPreflightError::Unavailable(message) => OutputGrpcError::Unavailable(message),
    }
}

/// Shared immutable spool policy for one worker replica.
///
/// The root key is process-owned and shared only for HKDF derivation. Each
/// returned preflight value owns the execution-specific cipher and directory
/// lock; the root key itself is never copied into a command or error.
#[derive(Clone)]
pub struct AgentOutputPreflight {
    policy: Arc<AgentOutputSpoolPolicy>,
}

#[cfg(test)]
impl AgentOutputPreflight {
    /// Reopen the execution's spool as the prepared output a route would hold.
    pub(super) async fn reopen_output_for_test(
        &self,
        fresh: &FreshAgentDelivery,
    ) -> PreparedAgentOutput {
        let factory = AgentOutputSpoolFactory {
            policy: Arc::clone(&self.policy),
            binding: Arc::new(fresh.spool_identity()),
        };
        let prepared = factory.reopen().await.expect("reopened spool");
        PreparedAgentOutput::new(prepared, factory)
    }
}

impl AgentOutputPreflight {
    #[must_use]
    pub fn new(
        root: PathBuf,
        master_key: SpoolMasterKey,
        spool_limits: SpoolLimits,
        output_config: OutputGrpcConfig,
    ) -> Self {
        Self {
            policy: Arc::new(AgentOutputSpoolPolicy {
                root,
                master_key: Arc::new(master_key),
                spool_limits,
                output_config,
            }),
        }
    }

    pub(super) fn shared_policy(&self) -> Arc<AgentOutputSpoolPolicy> {
        Arc::clone(&self.policy)
    }

    /// Inspect one fresh delivery without contacting any runtime endpoint.
    ///
    /// # Errors
    ///
    /// Returns a stable failure for a producer-policy mismatch, unsafe or
    /// corrupt spool, invalid durable frame shape, or blocking-task failure.
    /// No capacity, Begin, input, authorization, or command-bus effect occurs.
    #[allow(
        clippy::too_many_lines,
        reason = "Keep the ordered spool admission checks together."
    )]
    pub async fn prepare(
        &self,
        fresh: FreshAgentDelivery,
    ) -> Result<AgentOutputPreflightOutcome, AgentOutputPreflightError> {
        if !fresh.matches_output_transport(
            &self.policy.output_config.workload_session_id,
            &self.policy.output_config.producer_id,
        ) {
            return Err(AgentOutputPreflightError::InvalidConfiguration(
                "the output transport identity does not match the accepted agent claim",
            ));
        }
        let binding = Arc::new(fresh.spool_identity());
        let factory = AgentOutputSpoolFactory {
            policy: Arc::clone(&self.policy),
            binding,
        };
        tracing::info!(event = "agent_output_spool_open_started");
        let mut prepared = factory.reopen().await?;
        tracing::info!(
            event = "agent_output_spool_open_completed",
            pending_frame_count = prepared.pending_frame_count(),
        );

        let Some(frame) = prepared.pending_replay_frame() else {
            return Ok(AgentOutputPreflightOutcome::Empty(Box::new(
                EmptyAgentOutput {
                    fresh,
                    output: PreparedAgentOutput { prepared, factory },
                },
            )));
        };
        if prepared.pending_frame_count() != 1 || !fresh.matches_output_identity(&frame) {
            return Err(AgentOutputPreflightError::InvalidDurableState(
                "the pending agent output does not match the accepted claim",
            ));
        }
        let unexpected_terminal = |frame: &ExecutionOutputFrameV1| {
            AgentOutputPreflightOutcome::RecoveryRequiredNoAck(AgentOutputRecoveryRequiredNoAck {
                execution_kind: fresh.execution_kind(),
                kind: AgentOutputRecoveryRequiredKind::UnexpectedTerminal,
                sequence: frame.sequence,
            })
        };
        let kind = match fresh.validate_output_frame(&frame) {
            Ok(kind) => kind,
            // Main only hands out a plain claim before any terminal exists. A
            // frame bound to this very claim whose only problem is an old
            // build's unregistered failure text is retained under its own
            // code; every other unvalidated frame fails closed.
            Err(_)
                if fresh.matches_output_binding(&frame)
                    && fresh.is_unrecognised_failure_terminal(&frame) =>
            {
                return Ok(unexpected_terminal(&frame));
            }
            Err(_) => {
                return Err(AgentOutputPreflightError::InvalidDurableState(
                    "the pending agent output contract is malformed",
                ));
            }
        };
        if fresh.matches_output_binding(&frame) {
            return match kind {
                ValidatedAgentOutputFrameKind::Terminal => {
                    let expected_terminal = frame.encode_to_vec();
                    let main_watermark = fresh.claim_handoff_watermark();
                    let (delivery, verified, claim) = fresh.into_terminal_recovery_parts();
                    Ok(AgentOutputPreflightOutcome::TerminalRecovery(Box::new(
                        AcceptedTerminalOutputRecovery {
                            delivery,
                            verified,
                            claim,
                            spool: prepared,
                            frame,
                            reopener: factory.seal_terminal(expected_terminal),
                            main_watermark,
                        },
                    )))
                }
                ValidatedAgentOutputFrameKind::Progress => {
                    Ok(AgentOutputPreflightOutcome::RecoveryRequiredNoAck(
                        AgentOutputRecoveryRequiredNoAck {
                            execution_kind: fresh.execution_kind(),
                            kind: AgentOutputRecoveryRequiredKind::PendingProgress,
                            sequence: frame.sequence,
                        },
                    ))
                }
            };
        }
        if kind == ValidatedAgentOutputFrameKind::Progress
            && fresh.claim_handoff_watermark() >= frame.sequence
        {
            let sequence = frame.sequence;
            let reconciled_through = fresh.claim_handoff_watermark();
            tokio::task::spawn_blocking(move || {
                prepared.reconcile_pending_through(reconciled_through)
            })
            .await
            .map_err(|_| {
                AgentOutputPreflightError::Unavailable(
                    "the output spool reconciliation task did not complete",
                )
            })?
            .map_err(AgentOutputPreflightError::Output)?;
            return Ok(AgentOutputPreflightOutcome::RecoveryRequiredNoAck(
                AgentOutputRecoveryRequiredNoAck {
                    execution_kind: fresh.execution_kind(),
                    kind: AgentOutputRecoveryRequiredKind::ReconciledStaleProgress,
                    sequence,
                },
            ));
        }
        if fresh.superseded_progress(&frame).map_err(|_| {
            AgentOutputPreflightError::InvalidDurableState(
                "the pending agent output contract is malformed",
            )
        })? {
            let sequence = frame.sequence;
            retire_superseded_frame(&factory, prepared, frame).await?;
            return Ok(AgentOutputPreflightOutcome::RecoveryRequiredNoAck(
                AgentOutputRecoveryRequiredNoAck {
                    execution_kind: fresh.execution_kind(),
                    kind: AgentOutputRecoveryRequiredKind::ReconciledStaleProgress,
                    sequence,
                },
            ));
        }
        Err(AgentOutputPreflightError::InvalidDurableState(
            "the pending agent output does not match the accepted claim",
        ))
    }

    /// Prepare checkpoint output without discarding unacknowledged frames.
    /// Only structurally valid progress covered by Main's watermark is reconciled.
    /// A pending terminal is never expected on a node-recovery claim (Main only
    /// answers one while no terminal exists), so it is retained under its own
    /// code; uncovered progress requires exact replay first.
    pub(crate) async fn prepare_node_recovery(
        &self,
        recovery: &super::agent_delivery::NodeRecoveryAgentDelivery,
    ) -> Result<NodeRecoveryOutput, AgentOutputPreflightError> {
        if !recovery.matches_output_transport(
            &self.policy.output_config.workload_session_id,
            &self.policy.output_config.producer_id,
        ) {
            return Err(AgentOutputPreflightError::InvalidConfiguration(
                "the output transport identity does not match the node recovery claim",
            ));
        }
        let factory = AgentOutputSpoolFactory {
            policy: self.policy.clone(),
            binding: Arc::new(recovery.spool_identity()),
        };
        let mut prepared = factory.reopen().await?;
        if let Some(frame) = prepared.pending_replay_frame() {
            if prepared.pending_frame_count() != 1 {
                return Err(AgentOutputPreflightError::InvalidDurableState(
                    "the recovery spool contains multiple pending frames",
                ));
            }
            // Only a fully validated terminal gets its own code; an
            // unvalidated one falls to the checks below and fails closed.
            if frame.terminal && recovery.validated_terminal(&frame) {
                return Ok(NodeRecoveryOutput::TerminalUnexpected);
            }
            if !recovery.covered_progress(&frame).map_err(|_| {
                AgentOutputPreflightError::InvalidDurableState(
                    "the recovery output frame is malformed",
                )
            })? {
                if recovery.superseded_progress(&frame).map_err(|_| {
                    AgentOutputPreflightError::InvalidDurableState(
                        "the recovery output frame is malformed",
                    )
                })? {
                    let prepared = retire_superseded_frame(&factory, prepared, frame).await?;
                    return Ok(NodeRecoveryOutput::Ready(Box::new(PreparedAgentOutput {
                        prepared,
                        factory,
                    })));
                }
                return Ok(NodeRecoveryOutput::ReplayRequired);
            }
            let watermark = recovery.output_watermark();
            tokio::task::spawn_blocking(move || prepared.reconcile_pending_through(watermark))
                .await
                .map_err(|_| {
                    AgentOutputPreflightError::Unavailable(
                        "checkpoint output reconciliation did not complete",
                    )
                })?
                .map_err(AgentOutputPreflightError::Output)?;
            prepared = factory.reopen().await?;
            if prepared.pending_frame_count() != 0 {
                return Ok(NodeRecoveryOutput::ReplayRequired);
            }
        }
        Ok(NodeRecoveryOutput::Ready(Box::new(PreparedAgentOutput {
            prepared,
            factory,
        })))
    }

    /// Prepare checkpoint output without discarding unacknowledged frames.
    /// Only structurally valid progress covered by Main's watermark is reconciled.
    /// Pending terminal or uncovered progress requires exact replay first.
    pub(crate) async fn prepare_checkpoint(
        &self,
        recovery: &super::agent_delivery::CheckpointAgentDelivery,
    ) -> Result<Option<PreparedAgentOutput>, AgentOutputPreflightError> {
        if !recovery.matches_output_transport(
            &self.policy.output_config.workload_session_id,
            &self.policy.output_config.producer_id,
        ) {
            return Err(AgentOutputPreflightError::InvalidConfiguration(
                "the output transport identity does not match the checkpoint claim",
            ));
        }
        let factory = AgentOutputSpoolFactory {
            policy: self.policy.clone(),
            binding: Arc::new(recovery.spool_identity()),
        };
        let mut prepared = factory.reopen().await?;
        if let Some(frame) = prepared.pending_replay_frame() {
            if prepared.pending_frame_count() != 1 {
                return Err(AgentOutputPreflightError::InvalidDurableState(
                    "the recovery spool contains multiple pending frames",
                ));
            }
            if recovery.unrecognised_replaceable(&frame).is_some() {
                // Replaced through the exact pending path, never refused here.
                return Ok(None);
            }
            if !recovery.covered_progress(&frame).map_err(|_| {
                AgentOutputPreflightError::InvalidDurableState(
                    "the recovery output frame is malformed",
                )
            })? {
                if recovery.superseded_progress(&frame).map_err(|_| {
                    AgentOutputPreflightError::InvalidDurableState(
                        "the recovery output frame is malformed",
                    )
                })? {
                    let prepared = retire_superseded_frame(&factory, prepared, frame).await?;
                    return Ok(Some(PreparedAgentOutput { prepared, factory }));
                }
                return Ok(None);
            }
            let watermark = recovery.output_watermark();
            tokio::task::spawn_blocking(move || prepared.reconcile_pending_through(watermark))
                .await
                .map_err(|_| {
                    AgentOutputPreflightError::Unavailable(
                        "checkpoint output reconciliation did not complete",
                    )
                })?
                .map_err(AgentOutputPreflightError::Output)?;
            prepared = factory.reopen().await?;
            if prepared.pending_frame_count() != 0 {
                return Ok(None);
            }
        }
        Ok(Some(PreparedAgentOutput { prepared, factory }))
    }

    pub(crate) async fn prepare_checkpoint_pending(
        &self,
        recovery: super::agent_delivery::CheckpointAgentDelivery,
    ) -> Result<CheckpointPendingOutput, AgentOutputPreflightError> {
        if !recovery.matches_output_transport(
            &self.policy.output_config.workload_session_id,
            &self.policy.output_config.producer_id,
        ) {
            return Err(AgentOutputPreflightError::InvalidConfiguration(
                "the output transport identity does not match the checkpoint claim",
            ));
        }
        let factory = AgentOutputSpoolFactory {
            policy: self.policy.clone(),
            binding: Arc::new(recovery.spool_identity()),
        };
        let mut prepared = factory.reopen().await?;
        let Some(mut frame) = prepared.pending_replay_frame() else {
            return Ok(CheckpointPendingOutput::Progress(Box::new(recovery)));
        };
        if prepared.pending_frame_count() != 1 {
            return Err(AgentOutputPreflightError::InvalidDurableState(
                "multiple pending recovery frames",
            ));
        }
        let Ok(kind) = recovery.validate_output(&frame) else {
            let Some(failure) = recovery.unrecognised_replaceable(&frame) else {
                return Err(AgentOutputPreflightError::InvalidDurableState(
                    "invalid checkpoint output frame",
                ));
            };
            return Ok(CheckpointPendingOutput::Unrecognised {
                recovery: Box::new(recovery),
                failure,
            });
        };
        if kind == ValidatedAgentOutputFrameKind::Progress {
            return Ok(CheckpointPendingOutput::Progress(Box::new(recovery)));
        }
        let replacement = recovery.terminal_replacement(&frame).map_err(|_| {
            AgentOutputPreflightError::InvalidDurableState(
                "checkpoint terminal has no recovery authority",
            )
        })?;
        if replacement != frame {
            let expected = frame;
            frame = replacement.clone();
            prepared = rebind_pending_terminal(prepared, expected, replacement).await?;
        }
        let encoded = frame.encode_to_vec();
        let main_watermark = recovery.output_watermark();
        let (delivery, verified, claim) = recovery.into_terminal_parts();
        Ok(CheckpointPendingOutput::Terminal(Box::new(
            AcceptedTerminalOutputRecovery {
                delivery,
                verified,
                claim,
                spool: prepared,
                frame,
                reopener: factory.seal_terminal(encoded),
                main_watermark,
            },
        )))
    }

    /// Replay retained progress exactly once, then require a fresh claim.
    /// Even an ACK cannot refresh the inspection's output watermark locally.
    /// This method never grants model execution or retires the command delivery.
    pub(crate) async fn replay_checkpoint_progress<C: AgentProgressConnector>(
        &self,
        recovery: super::agent_delivery::CheckpointAgentDelivery,
        connector: &C,
    ) -> Result<CheckpointProgressReplay, AgentOutputPreflightError> {
        if !recovery.matches_output_transport(
            &self.policy.output_config.workload_session_id,
            &self.policy.output_config.producer_id,
        ) {
            return Err(AgentOutputPreflightError::InvalidConfiguration(
                "the output transport identity does not match the checkpoint claim",
            ));
        }
        let factory = AgentOutputSpoolFactory {
            policy: self.policy.clone(),
            binding: Arc::new(recovery.spool_identity()),
        };
        let prepared = factory.reopen().await?;
        let Some(frame) = prepared.pending_replay_frame() else {
            return Ok(CheckpointProgressReplay::Settled);
        };
        if prepared.pending_frame_count() != 1 {
            return Err(AgentOutputPreflightError::InvalidDurableState(
                "the recovery spool contains multiple pending frames",
            ));
        }
        let kind = recovery.validate_output(&frame).map_err(|_| {
            AgentOutputPreflightError::InvalidDurableState("the recovery output frame is malformed")
        })?;
        if kind != ValidatedAgentOutputFrameKind::Progress {
            // Terminal bytes require terminal replay and settlement ownership.
            return Ok(CheckpointProgressReplay::Settled);
        }
        let mut replay = connector
            .start_progress_replay(prepared, &frame)
            .await
            .map_err(AgentOutputPreflightError::Output)?;
        let decision = replay.wait().await;
        // Close after every observed outcome, including rejection and error.
        // On uncertainty the encrypted spool remains the replay authority.
        let close = replay.close().await;
        let decision = decision.map_err(AgentOutputPreflightError::Output)?;
        close.map_err(AgentOutputPreflightError::Output)?;
        match decision {
            ProgressReplayDecision::Acknowledged(_) => Ok(CheckpointProgressReplay::Settled),
            ProgressReplayDecision::Rejected(rejected) => {
                let (_, _, winner) = rejected.into_binding();
                Ok(CheckpointProgressReplay::Rejected {
                    recovery: Box::new(recovery),
                    failure: rejection_failure(winner),
                })
            }
        }
    }

    /// Replace the one retained, Main-refused progress frame with the canonical
    /// failure its decision selected, and hand back the exact terminal to replay
    /// and settle. The frame is replaced at its own sequence, so nothing resends
    /// it; the replacement is bound to the current claim.
    pub(crate) async fn settle_rejected_checkpoint_progress(
        &self,
        recovery: super::agent_delivery::CheckpointAgentDelivery,
        failure: RuntimeFailureKind,
        occurred_at_unix_millis: i64,
    ) -> Result<AcceptedTerminalOutputRecovery, AgentOutputPreflightError> {
        let factory = AgentOutputSpoolFactory {
            policy: self.policy.clone(),
            binding: Arc::new(recovery.spool_identity()),
        };
        let mut prepared = factory.reopen().await?;
        let Some(frame) = prepared.pending_replay_frame() else {
            return Err(AgentOutputPreflightError::InvalidDurableState(
                "the rejected progress frame is not durably recoverable",
            ));
        };
        if prepared.pending_frame_count() != 1 {
            return Err(AgentOutputPreflightError::InvalidDurableState(
                "multiple pending recovery frames",
            ));
        }
        let unrecognised = frame.terminal && recovery.unrecognised_replaceable(&frame).is_some();
        let failure = if unrecognised {
            failure_after_deadline(
                failure,
                occurred_at_unix_millis,
                recovery.deadline_unix_millis(),
            )
        } else {
            failure
        };
        let replacement = recovery
            .failure_replacement(&frame, failure, occurred_at_unix_millis)
            .map_err(|_| {
                AgentOutputPreflightError::InvalidDurableState(
                    "the rejected progress has no failure replacement authority",
                )
            })?;
        if unrecognised {
            // The same single compare-and-swap as the output-recovery route.
            let expected = frame.clone();
            let durable = replacement.clone();
            prepared = tokio::task::spawn_blocking(move || {
                prepared.replace_pending_unrecognised_terminal(&expected, &durable)?;
                log_unrecognised_terminal_replaced(&expected);
                Ok::<_, OutputGrpcError>(prepared)
            })
            .await
            .map_err(|_| {
                AgentOutputPreflightError::Unavailable("the failure replacement did not complete")
            })?
            .map_err(AgentOutputPreflightError::Output)?;
        } else {
            let expected = frame.clone();
            let rebound = replacement.clone();
            prepared = tokio::task::spawn_blocking(move || {
                prepared.replace_pending_with_failure(&expected, &rebound)?;
                Ok::<_, OutputGrpcError>(prepared)
            })
            .await
            .map_err(|_| {
                AgentOutputPreflightError::Unavailable("the failure replacement did not complete")
            })?
            .map_err(AgentOutputPreflightError::Output)?;
            tracing::error!(
                event = "agent_output_rejected_frame_replaced",
                sequence = frame.sequence,
                frame_sha256 = %crate::sandbox::code_recovery::hex(
                    &crate::transport::output_grpc::progress_frame_sha256(&frame)
                ),
                "a progress frame Main refused was replaced by its canonical failure and is not resent"
            );
        }
        let encoded = replacement.encode_to_vec();
        let main_watermark = recovery.output_watermark();
        let (delivery, verified, claim) = recovery.into_terminal_parts();
        Ok(AcceptedTerminalOutputRecovery {
            delivery,
            verified,
            claim,
            spool: prepared,
            frame: replacement,
            reopener: factory.seal_terminal(encoded),
            main_watermark,
        })
    }

    /// Open the exact recovery spool without granting fresh execution.
    ///
    /// Only an empty spool may receive the bounded canonical failure used to
    /// reconcile a stale ambiguous invocation, and a pending frame never gets a
    /// second terminal next to it.
    ///
    /// With `settle_pending`, one unaccepted frame at the sequence right after
    /// Main's watermark does not block the recovery; any other pending sequence
    /// stays retained. A nonterminal frame Main already covers is reconciled
    /// away, then the terminal the caller binds replaces the frame at the next
    /// sequence. A pending terminal is rebound to this claim and replayed
    /// exactly. One whose failure text an older build wrote, and this build does
    /// not recognise, is set aside as an encrypted record and replaced by a
    /// canonical failure. A terminal Main's watermark already covers is replayed
    /// as it is (Main acknowledges the duplicate); if it does not validate it is
    /// retained under its own code.
    #[allow(clippy::too_many_lines, reason = "One ordered spool admission check.")]
    pub(crate) async fn prepare_output_recovery(
        &self,
        recovery: OutputRecoveryAgentDelivery,
        settle_pending: bool,
    ) -> Result<OutputRecovery, AgentOutputPreflightError> {
        if !recovery.matches_output_transport(
            &self.policy.output_config.workload_session_id,
            &self.policy.output_config.producer_id,
        ) {
            return Err(AgentOutputPreflightError::InvalidConfiguration(
                "the output transport identity does not match the recovery claim",
            ));
        }
        let binding = Arc::new(recovery.spool_identity());
        let factory = AgentOutputSpoolFactory {
            policy: Arc::clone(&self.policy),
            binding,
        };
        tracing::info!(event = "agent_output_recovery_spool_open_started");
        let mut prepared = factory.reopen().await?;
        tracing::info!(
            event = "agent_output_recovery_spool_open_completed",
            pending_frame_count = prepared.pending_frame_count(),
        );
        let mut kept_failure = None;
        if settle_pending
            && prepared.pending_frame_count() == 1
            && let Some(frame) = prepared.pending_replay_frame()
        {
            let watermark = recovery.claim_handoff_watermark();
            if frame.terminal && frame.sequence <= watermark {
                if recovery.validate_output(&frame).is_err() {
                    return Ok(OutputRecovery::CommittedTerminalUnvalidated);
                }
                return Ok(OutputRecovery::Terminal(Box::new(
                    pending_terminal_recovery(recovery, factory, prepared, frame),
                )));
            }
            if frame.sequence <= watermark {
                tokio::task::spawn_blocking(move || {
                    prepared.reconcile_pending_through(watermark)?;
                    Ok::<_, OutputGrpcError>(())
                })
                .await
                .map_err(|_| {
                    AgentOutputPreflightError::Unavailable(
                        "the output recovery reconciliation did not complete",
                    )
                })?
                .map_err(AgentOutputPreflightError::Output)?;
                prepared = factory.reopen().await?;
            } else if Some(frame.sequence) != watermark.checked_add(1) {
                return Ok(OutputRecovery::Retained(PENDING_OUTPUT_CODE));
            } else if frame.terminal {
                if recovery.validate_output(&frame).is_ok() {
                    let replacement = recovery.terminal_replacement(&frame).map_err(|_| {
                        AgentOutputPreflightError::InvalidDurableState(
                            "the pending terminal has no recovery authority",
                        )
                    })?;
                    if replacement != frame {
                        prepared =
                            rebind_pending_terminal(prepared, frame, replacement.clone()).await?;
                    }
                    return Ok(OutputRecovery::Terminal(Box::new(
                        pending_terminal_recovery(recovery, factory, prepared, replacement),
                    )));
                }
                // Only the failure text is unrecognised; identity, fence and
                // the rest validated. It is never replayed.
                kept_failure = Some(recovery.unrecognised_failure_kind(&frame).map_err(|_| {
                    AgentOutputPreflightError::InvalidDurableState(
                        "the pending agent output contract is malformed",
                    )
                })?);
                // The frame stays pending until the canonical failure replaces
                // it in one compare-and-swap (the spool is never empty).
            }
        }
        if prepared.pending_frame_count() > 1
            || (prepared.pending_frame_count() == 1 && !settle_pending)
        {
            return Ok(OutputRecovery::Retained(PENDING_OUTPUT_CODE));
        }
        Ok(OutputRecovery::Empty(Box::new(EmptyAgentOutputRecovery {
            recovery,
            output: PreparedAgentOutput { prepared, factory },
            kept_failure,
        })))
    }
}

/// The exact pending terminal, sealed for replay and settlement.
fn pending_terminal_recovery(
    recovery: OutputRecoveryAgentDelivery,
    factory: AgentOutputSpoolFactory,
    spool: PreparedOutputSpool,
    frame: ExecutionOutputFrameV1,
) -> AcceptedTerminalOutputRecovery {
    let encoded = frame.encode_to_vec();
    let main_watermark = recovery.claim_handoff_watermark();
    let (delivery, verified, claim) = recovery.into_terminal_parts();
    AcceptedTerminalOutputRecovery {
        delivery,
        verified,
        claim,
        spool,
        frame,
        reopener: factory.seal_terminal(encoded),
        main_watermark,
    }
}

/// Log a pending failure terminal this build does not recognise which a
/// canonical failure replaced. The frame stays as an encrypted `.retired`
/// record; only its digest is logged, never its text.
fn log_unrecognised_terminal_replaced(frame: &ExecutionOutputFrameV1) {
    tracing::error!(
        event = "agent_output_unrecognised_terminal_retired",
        sequence = frame.sequence,
        frame_sha256 = %crate::sandbox::code_recovery::hex(
            &crate::transport::output_grpc::progress_frame_sha256(frame)
        ),
        superseded_claim_attempt = frame.fence.as_ref().map_or(0, |fence| fence.claim_attempt),
        "a pending failure terminal this build does not recognise was replaced by a canonical failure"
    );
}

/// Move the one pending terminal onto the current claim's fence and watermark.
async fn rebind_pending_terminal(
    mut prepared: PreparedOutputSpool,
    expected: ExecutionOutputFrameV1,
    replacement: ExecutionOutputFrameV1,
) -> Result<PreparedOutputSpool, AgentOutputPreflightError> {
    tokio::task::spawn_blocking(move || {
        prepared.replace_pending_agent_terminal_recovery(&expected, &replacement)?;
        Ok::<_, OutputGrpcError>(prepared)
    })
    .await
    .map_err(|_| AgentOutputPreflightError::Unavailable("terminal rebind did not complete"))?
    .map_err(AgentOutputPreflightError::Output)
}

/// Set a superseded claim's unaccepted progress frame aside and reopen the
/// spool empty. Main refuses that frame under the old fence, so it is retired
/// as an encrypted record (never replayed, never silently dropped) and logged
/// with its digest. The resumed run publishes its own events from Main's
/// watermark; the claim route, not this frame, decides how the run ends.
pub(super) async fn retire_superseded_frame(
    factory: &AgentOutputSpoolFactory,
    prepared: PreparedOutputSpool,
    frame: ExecutionOutputFrameV1,
) -> Result<PreparedOutputSpool, AgentOutputPreflightError> {
    let sequence = frame.sequence;
    let digest = crate::transport::output_grpc::progress_frame_sha256(&frame);
    let superseded_claim_attempt = frame.fence.as_ref().map_or(0, |fence| fence.claim_attempt);
    let mut prepared = prepared;
    tokio::task::spawn_blocking(move || {
        prepared.retire_superseded_progress(&frame)?;
        Ok::<_, OutputGrpcError>(())
    })
    .await
    .map_err(|_| {
        AgentOutputPreflightError::Unavailable("the superseded frame retirement did not complete")
    })?
    .map_err(AgentOutputPreflightError::Output)?;
    tracing::error!(
        event = "agent_output_superseded_frame_retired",
        sequence,
        frame_sha256 = %crate::sandbox::code_recovery::hex(&digest),
        superseded_claim_attempt,
        "an unaccepted progress frame from a superseded claim was retired and is not replayed"
    );
    factory.reopen().await
}

async fn open_prepared_spool(
    policy: Arc<AgentOutputSpoolPolicy>,
    binding: Arc<crate::spool::ExecutionSpoolIdentity>,
) -> Result<PreparedOutputSpool, AgentOutputPreflightError> {
    tokio::task::spawn_blocking(move || {
        let binding = ExecutionSpoolBinding::new(&binding)?;
        let spool = EncryptedOutputSpool::open(
            &policy.root,
            &policy.master_key,
            &binding,
            policy.spool_limits,
        )?;
        PreparedOutputSpool::prepare(spool, policy.output_config.clone())
    })
    .await
    .map_err(|_| {
        AgentOutputPreflightError::Unavailable("the output spool preflight task did not complete")
    })?
    .map_err(AgentOutputPreflightError::Output)
}

/// Stable, data-free output preflight failures.
#[derive(Debug)]
pub enum AgentOutputPreflightError {
    InvalidConfiguration(&'static str),
    InvalidDurableState(&'static str),
    Output(OutputGrpcError),
    Unavailable(&'static str),
}

impl AgentOutputPreflightError {
    #[must_use]
    pub const fn code(&self) -> &'static str {
        match self {
            Self::InvalidConfiguration(_)
            | Self::Output(OutputGrpcError::InvalidConfiguration(_)) => {
                "agent_output.invalid_configuration"
            }
            Self::InvalidDurableState(_)
            | Self::Output(
                OutputGrpcError::Protocol(_) | OutputGrpcError::Spool(SpoolError::InvalidInput(_)),
            ) => "agent_output.invalid_durable_state",
            Self::Output(OutputGrpcError::Spool(SpoolError::ResourceExhausted(_))) => {
                "agent_output.resource_exhausted"
            }
            Self::Output(OutputGrpcError::Spool(
                SpoolError::OwnershipUnavailable(_) | SpoolError::Unavailable { .. },
            )) => "agent_output.spool_unavailable",
            Self::Output(OutputGrpcError::Unavailable(_)) | Self::Unavailable(_) => {
                "agent_output.unavailable"
            }
        }
    }

    /// Whether retrying later can succeed without changing the command.
    #[must_use]
    pub const fn retryable(&self) -> bool {
        matches!(
            self,
            Self::Output(
                OutputGrpcError::Spool(
                    SpoolError::OwnershipUnavailable(_) | SpoolError::Unavailable { .. },
                ) | OutputGrpcError::Unavailable(_),
            ) | Self::Unavailable(_)
        )
    }
}

/// FU-299: the registered code of each `code()` string, one to one.
impl elitea_faults::Fault for AgentOutputPreflightError {
    fn fault_code(&self) -> elitea_faults::Code {
        use elitea_faults::codes;
        match self {
            Self::InvalidConfiguration(_)
            | Self::Output(OutputGrpcError::InvalidConfiguration(_)) => {
                codes::AGENT_OUTPUT_INVALID_CONFIGURATION
            }
            Self::InvalidDurableState(_)
            | Self::Output(
                OutputGrpcError::Protocol(_) | OutputGrpcError::Spool(SpoolError::InvalidInput(_)),
            ) => codes::AGENT_OUTPUT_INVALID_DURABLE_STATE,
            Self::Output(OutputGrpcError::Spool(SpoolError::ResourceExhausted(_))) => {
                codes::AGENT_OUTPUT_RESOURCE_EXHAUSTED
            }
            Self::Output(OutputGrpcError::Spool(
                SpoolError::OwnershipUnavailable(_) | SpoolError::Unavailable { .. },
            )) => codes::AGENT_OUTPUT_SPOOL_UNAVAILABLE,
            Self::Output(OutputGrpcError::Unavailable(_)) | Self::Unavailable(_) => {
                codes::AGENT_OUTPUT_UNAVAILABLE
            }
        }
    }

    fn fault_retryable(&self) -> Option<bool> {
        Some(self.retryable())
    }
}

impl fmt::Display for AgentOutputPreflightError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfiguration(message)
            | Self::InvalidDurableState(message)
            | Self::Unavailable(message) => formatter.write_str(message),
            Self::Output(error) => error.fmt(formatter),
        }
    }
}

impl std::error::Error for AgentOutputPreflightError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Output(error) => Some(error),
            Self::InvalidConfiguration(_) | Self::InvalidDurableState(_) | Self::Unavailable(_) => {
                None
            }
        }
    }
}

/// `response_metadata.pause_progress = true` on one per-card pause frame.
pub(super) fn stamp_pause_progress(
    event: &mut NodeEventV1,
) -> Result<(), AgentProgressPublishError> {
    let mut metadata = if event.response_metadata.is_empty() {
        serde_json::Map::new()
    } else {
        match serde_json::from_slice::<serde_json::Value>(&event.response_metadata) {
            Ok(serde_json::Value::Object(metadata)) => metadata,
            _ => {
                return Err(AgentProgressPublishError::InvalidState(
                    "the pause frame metadata is not an object",
                ));
            }
        }
    };
    metadata.insert("pause_progress".to_owned(), serde_json::Value::Bool(true));
    event.response_metadata = serde_json::to_vec(&metadata).map_err(|_| {
        AgentProgressPublishError::InvalidState("the pause frame metadata cannot be encoded")
    })?;
    Ok(())
}
