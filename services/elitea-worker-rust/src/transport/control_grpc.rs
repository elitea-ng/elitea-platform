//! Deadline-bound runtime control gRPC transport.
//!
//! This module performs exactly one RPC attempt. Claim, lease and settlement
//! retry policy belongs to the delivery state machine, where idempotency and
//! side-effect authority are available together.

use std::fmt;
use std::time::Duration;

use async_trait::async_trait;
use prost::Message;
use tokio::time::timeout;
use tonic::metadata::MetadataValue;
use tonic::transport::Channel;
use tonic::{Request, Response, Status};

use crate::protocol::elitea::runtime::v1::{
    AuthorizeAgentModelCheckpointRequestV1, AuthorizeAgentModelCheckpointResponseV1,
    AuthorizeInvocationRequestV1, AuthorizeInvocationResponseV1,
    AuthorizeRustCompiledSnapshotRequestV1, AuthorizeRustCompiledSnapshotResponseV1,
    AuthorizeSandboxJobRequestV1, AuthorizeSandboxJobResponseV1, BeginExecutionRequestV1,
    BeginExecutionResponseV1, ClaimCommandRequestV1, ClaimCommandResponseV1,
    ClaimSteeringMessagesRequestV1, ClaimSteeringMessagesResponseV1,
    MintDelegationAssertionRequestV1, MintDelegationAssertionResponseV1,
    ObserveDesiredStateRequestV1, ObserveDesiredStateResponseV1, PrepareSettlementRequestV1,
    PrepareSettlementResponseV1, RemoveIndexRequestV1, RemoveIndexResponseV1, RenewLeaseRequestV1,
    RenewLeaseResponseV1, ReportBrowserSessionRequestV1, ReportBrowserSessionResponseV1,
    ReportEgressSummaryRequestV1, ReportEgressSummaryResponseV1, ReportEphemeralAgentsRequestV1,
    ReportEphemeralAgentsResponseV1, ReportRunStepsRequestV1, ReportRunStepsResponseV1,
    RustCompiledSnapshotPurposeV1, runtime_control_service_client::RuntimeControlServiceClient,
};

const MAX_CONTROL_REQUEST_BYTES: usize = 64 * 1024;
const MAX_COMPILED_AUTH_REQUEST_BYTES: usize = 1024 * 1024 + 80 * 1024;
const MAX_CONTROL_RESPONSE_BYTES: usize = 80 * 1024;
const MAX_CONTROL_DEADLINE: Duration = Duration::from_mins(5);
/// An egress summary carries up to 2 x 256 hosts of up to 253 bytes each.
const MAX_EGRESS_SUMMARY_REQUEST_BYTES: usize = 256 * 1024;
/// The summary is best effort and sits on the settlement path: it never
/// waits long.
const EGRESS_SUMMARY_DEADLINE: Duration = Duration::from_secs(5);
/// One `ReportRunSteps` request: at most 64 steps and this many encoded bytes
/// (`protocol::run_steps::MAX_REPORT_BYTES`; every bounded step fits).
const MAX_RUN_STEPS_REQUEST_BYTES: usize = crate::protocol::run_steps::MAX_REPORT_BYTES;
const RUN_STEPS_DEADLINE: Duration = Duration::from_secs(10);
/// A delegation assertion is minted before a remote MCP call: it never waits
/// long.
const DELEGATION_ASSERTION_DEADLINE: Duration = Duration::from_secs(5);
/// A browser session report rides a tool call (the start) or the run's end:
/// it never waits long.
const BROWSER_SESSION_REPORT_DEADLINE: Duration = Duration::from_secs(5);
/// A sub-agent report carries at most 12 spawns of bounded fields (Main's
/// codec admits 256 KiB for it).
const MAX_EPHEMERAL_AGENTS_REQUEST_BYTES: usize = 256 * 1024;
/// The sub-agent report sits on the settlement path: it never waits long.
const EPHEMERAL_AGENTS_DEADLINE: Duration = Duration::from_secs(5);
const MAX_METADATA_BYTES: usize = 256;

/// Immutable transport identity and deadline for every control call.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct ControlGrpcConfig {
    pub deadline: Duration,
    pub workload_session_id: String,
    pub producer_id: String,
}

impl ControlGrpcConfig {
    fn validate(&self) -> Result<(), ControlGrpcError> {
        if self.deadline.is_zero()
            || self.deadline > MAX_CONTROL_DEADLINE
            || !valid_metadata_value(&self.workload_session_id)
            || !valid_metadata_value(&self.producer_id)
        {
            return Err(ControlGrpcError::InvalidConfiguration(
                "the control gRPC configuration is malformed",
            ));
        }
        Ok(())
    }
}

/// Stable, data-free control transport failures.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ControlGrpcError {
    InvalidConfiguration(&'static str),
    ResourceExhausted(&'static str),
    Unavailable(&'static str),
    /// An older Main's `StrictProtoCodec` rejected `ClaimCommandRequestV1`'s
    /// additive `worker_capabilities` field (field 22) before handler entry.
    UnknownFieldRejected(&'static str),
}

impl fmt::Display for ControlGrpcError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfiguration(message)
            | Self::ResourceExhausted(message)
            | Self::Unavailable(message)
            | Self::UnknownFieldRejected(message) => formatter.write_str(message),
        }
    }
}

impl std::error::Error for ControlGrpcError {}

/// Unary RPC surface used for dependency injection and cancellation tests.
#[async_trait]
pub trait ControlRpc: Send + Sync {
    async fn claim_command(
        &self,
        request: Request<ClaimCommandRequestV1>,
    ) -> Result<Response<ClaimCommandResponseV1>, Status>;

    async fn begin_execution(
        &self,
        request: Request<BeginExecutionRequestV1>,
    ) -> Result<Response<BeginExecutionResponseV1>, Status>;

    async fn authorize_invocation(
        &self,
        request: Request<AuthorizeInvocationRequestV1>,
    ) -> Result<Response<AuthorizeInvocationResponseV1>, Status>;

    async fn authorize_agent_model_checkpoint(
        &self,
        _request: Request<AuthorizeAgentModelCheckpointRequestV1>,
    ) -> Result<Response<AuthorizeAgentModelCheckpointResponseV1>, Status> {
        Err(Status::unimplemented(
            "model checkpoint recovery is unavailable",
        ))
    }

    async fn authorize_sandbox_job(
        &self,
        _request: Request<AuthorizeSandboxJobRequestV1>,
    ) -> Result<Response<AuthorizeSandboxJobResponseV1>, Status> {
        Err(Status::unimplemented("sandbox grants are unavailable"))
    }

    async fn authorize_rust_compiled_snapshot(
        &self,
        _request: Request<AuthorizeRustCompiledSnapshotRequestV1>,
    ) -> Result<Response<AuthorizeRustCompiledSnapshotResponseV1>, Status> {
        Err(Status::unimplemented(
            "compiled snapshot authority is unavailable",
        ))
    }

    /// `RemoveIndex` (ADR-0030 I1 `remove_index`): Main's index delete flow
    /// under the live claim. A transport that does not serve it answers
    /// `Unimplemented`, which the worker reports to the model as a sentence.
    async fn remove_index(
        &self,
        _request: Request<RemoveIndexRequestV1>,
    ) -> Result<Response<RemoveIndexResponseV1>, Status> {
        Err(Status::unimplemented("index removal is unavailable"))
    }

    /// `ClaimSteeringMessages` (client contract 1.27): acknowledge the given
    /// ids, then return the steering messages queued against the running
    /// turn, plus the rows that this or an older lease epoch claimed and that
    /// are not acknowledged. The worker ignores an id that it already holds.
    /// The worker calls it at a safe point. A transport
    /// that does not serve it answers `Unimplemented`; the turn then runs
    /// without steering.
    async fn claim_steering_messages(
        &self,
        _request: Request<ClaimSteeringMessagesRequestV1>,
    ) -> Result<Response<ClaimSteeringMessagesResponseV1>, Status> {
        Err(Status::unimplemented("steering is unavailable"))
    }

    /// `ReportEgressSummary` (#1490): the hosts this worker's HTTP clients
    /// reached and refused for one execution, before settlement. A transport
    /// that does not serve it answers `Unimplemented`; the report is best
    /// effort and the run settles anyway.
    async fn report_egress_summary(
        &self,
        _request: Request<ReportEgressSummaryRequestV1>,
    ) -> Result<Response<ReportEgressSummaryResponseV1>, Status> {
        Err(Status::unimplemented("the egress summary is unavailable"))
    }

    /// `ReportRunSteps` (ADR-0042, #1499): up to 64 step records of one
    /// execution, under the live claim. A transport that does not serve it
    /// answers `Unimplemented`; the steps are then dropped (logged and
    /// counted) and the run settles anyway.
    async fn report_run_steps(
        &self,
        _request: Request<ReportRunStepsRequestV1>,
    ) -> Result<Response<ReportRunStepsResponseV1>, Status> {
        Err(Status::unimplemented("run step records are unavailable"))
    }

    /// `MintDelegationAssertion` (ADR-0044 decision 4, #1501): a short-lived
    /// assertion for one remote MCP endpoint of a live claim. A transport
    /// that does not serve it answers `Unimplemented`; a governed run then
    /// refuses the remote call.
    async fn mint_delegation_assertion(
        &self,
        _request: Request<MintDelegationAssertionRequestV1>,
    ) -> Result<Response<MintDelegationAssertionResponseV1>, Status> {
        Err(Status::unimplemented(
            "delegation assertions are unavailable",
        ))
    }

    /// `ReportBrowserSession` (ADR-0049 decision 6, #1597): the run's cloud
    /// browser session started or ended, under the live claim. A transport
    /// that does not serve it answers `Unimplemented`; the session then has
    /// no viewer, and the run is not affected.
    async fn report_browser_session(
        &self,
        _request: Request<ReportBrowserSessionRequestV1>,
    ) -> Result<Response<ReportBrowserSessionResponseV1>, Status> {
        Err(Status::unimplemented(
            "browser session reports are unavailable",
        ))
    }

    /// `ReportEphemeralAgents` (ADR-0050 decisions 4 and 9d, #1614): the
    /// sub-agents one execution started, before settlement. A transport
    /// that does not serve it answers `Unimplemented`; the report is best
    /// effort and the run settles anyway.
    async fn report_ephemeral_agents(
        &self,
        _request: Request<ReportEphemeralAgentsRequestV1>,
    ) -> Result<Response<ReportEphemeralAgentsResponseV1>, Status> {
        Err(Status::unimplemented("sub-agent reports are unavailable"))
    }

    async fn renew_lease(
        &self,
        request: Request<RenewLeaseRequestV1>,
    ) -> Result<Response<RenewLeaseResponseV1>, Status>;

    async fn observe_desired_state(
        &self,
        request: Request<ObserveDesiredStateRequestV1>,
    ) -> Result<Response<ObserveDesiredStateResponseV1>, Status>;

    async fn prepare_settlement(
        &self,
        request: Request<PrepareSettlementRequestV1>,
    ) -> Result<Response<PrepareSettlementResponseV1>, Status>;
}

/// Generated tonic client over a caller-verified channel.
#[derive(Clone)]
pub struct TonicControlRpc {
    client: RuntimeControlServiceClient<Channel>,
}

impl TonicControlRpc {
    #[must_use]
    pub fn new(channel: Channel) -> Self {
        let client = RuntimeControlServiceClient::new(channel)
            .max_encoding_message_size(MAX_COMPILED_AUTH_REQUEST_BYTES)
            .max_decoding_message_size(MAX_CONTROL_RESPONSE_BYTES);
        Self { client }
    }
}

#[async_trait]
impl ControlRpc for TonicControlRpc {
    async fn claim_command(
        &self,
        request: Request<ClaimCommandRequestV1>,
    ) -> Result<Response<ClaimCommandResponseV1>, Status> {
        self.client.clone().claim_command(request).await
    }

    async fn begin_execution(
        &self,
        request: Request<BeginExecutionRequestV1>,
    ) -> Result<Response<BeginExecutionResponseV1>, Status> {
        self.client.clone().begin_execution(request).await
    }

    async fn authorize_invocation(
        &self,
        request: Request<AuthorizeInvocationRequestV1>,
    ) -> Result<Response<AuthorizeInvocationResponseV1>, Status> {
        self.client.clone().authorize_invocation(request).await
    }

    async fn authorize_agent_model_checkpoint(
        &self,
        request: Request<AuthorizeAgentModelCheckpointRequestV1>,
    ) -> Result<Response<AuthorizeAgentModelCheckpointResponseV1>, Status> {
        self.client
            .clone()
            .authorize_agent_model_checkpoint(request)
            .await
    }

    async fn authorize_sandbox_job(
        &self,
        request: Request<AuthorizeSandboxJobRequestV1>,
    ) -> Result<Response<AuthorizeSandboxJobResponseV1>, Status> {
        self.client.clone().authorize_sandbox_job(request).await
    }

    async fn authorize_rust_compiled_snapshot(
        &self,
        request: Request<AuthorizeRustCompiledSnapshotRequestV1>,
    ) -> Result<Response<AuthorizeRustCompiledSnapshotResponseV1>, Status> {
        self.client
            .clone()
            .authorize_rust_compiled_snapshot(request)
            .await
    }

    async fn remove_index(
        &self,
        request: Request<RemoveIndexRequestV1>,
    ) -> Result<Response<RemoveIndexResponseV1>, Status> {
        self.client.clone().remove_index(request).await
    }

    async fn claim_steering_messages(
        &self,
        request: Request<ClaimSteeringMessagesRequestV1>,
    ) -> Result<Response<ClaimSteeringMessagesResponseV1>, Status> {
        self.client.clone().claim_steering_messages(request).await
    }

    async fn report_egress_summary(
        &self,
        request: Request<ReportEgressSummaryRequestV1>,
    ) -> Result<Response<ReportEgressSummaryResponseV1>, Status> {
        self.client.clone().report_egress_summary(request).await
    }

    async fn report_run_steps(
        &self,
        request: Request<ReportRunStepsRequestV1>,
    ) -> Result<Response<ReportRunStepsResponseV1>, Status> {
        self.client.clone().report_run_steps(request).await
    }

    async fn mint_delegation_assertion(
        &self,
        request: Request<MintDelegationAssertionRequestV1>,
    ) -> Result<Response<MintDelegationAssertionResponseV1>, Status> {
        self.client.clone().mint_delegation_assertion(request).await
    }

    async fn report_browser_session(
        &self,
        request: Request<ReportBrowserSessionRequestV1>,
    ) -> Result<Response<ReportBrowserSessionResponseV1>, Status> {
        self.client.clone().report_browser_session(request).await
    }

    async fn report_ephemeral_agents(
        &self,
        request: Request<ReportEphemeralAgentsRequestV1>,
    ) -> Result<Response<ReportEphemeralAgentsResponseV1>, Status> {
        self.client.clone().report_ephemeral_agents(request).await
    }

    async fn renew_lease(
        &self,
        request: Request<RenewLeaseRequestV1>,
    ) -> Result<Response<RenewLeaseResponseV1>, Status> {
        self.client.clone().renew_lease(request).await
    }

    async fn observe_desired_state(
        &self,
        request: Request<ObserveDesiredStateRequestV1>,
    ) -> Result<Response<ObserveDesiredStateResponseV1>, Status> {
        self.client.clone().observe_desired_state(request).await
    }

    async fn prepare_settlement(
        &self,
        request: Request<PrepareSettlementRequestV1>,
    ) -> Result<Response<PrepareSettlementResponseV1>, Status> {
        self.client.clone().prepare_settlement(request).await
    }
}

/// One-attempt control client with whole-message and metadata bounds.
#[derive(Clone)]
pub struct ControlGrpcClient<R> {
    rpc: R,
    config: ControlGrpcConfig,
}

impl ControlGrpcClient<TonicControlRpc> {
    /// Create a client over a channel whose mTLS trust policy was already
    /// validated by deployment composition.
    ///
    /// # Errors
    ///
    /// Returns a stable configuration error for invalid identity or deadline.
    pub fn from_channel(
        channel: Channel,
        config: ControlGrpcConfig,
    ) -> Result<Self, ControlGrpcError> {
        Self::new(TonicControlRpc::new(channel), config)
    }
}

impl<R> ControlGrpcClient<R> {
    /// Build a control adapter. The RPC implementation may be a generated
    /// tonic client or a deterministic component-test transport.
    ///
    /// # Errors
    ///
    /// Returns a stable configuration error for invalid identity or deadline.
    pub fn new(rpc: R, config: ControlGrpcConfig) -> Result<Self, ControlGrpcError> {
        config.validate()?;
        Ok(Self { rpc, config })
    }
}

impl<R: ControlRpc> ControlGrpcClient<R> {
    /// Perform one claim attempt without transport-level retry.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error.
    pub async fn claim_command(
        &self,
        message: ClaimCommandRequestV1,
    ) -> Result<ClaimCommandResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(self.config.deadline, self.rpc.claim_command(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|status| map_claim_command_status(&status))?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Perform one begin-execution fence attempt without retry.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error.
    pub async fn begin_execution(
        &self,
        message: BeginExecutionRequestV1,
    ) -> Result<BeginExecutionResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(self.config.deadline, self.rpc.begin_execution(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|_| unavailable())?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Perform one invocation-authorization fence attempt without retry.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error.
    pub async fn authorize_invocation(
        &self,
        message: AuthorizeInvocationRequestV1,
    ) -> Result<AuthorizeInvocationResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(self.config.deadline, self.rpc.authorize_invocation(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|_| unavailable())?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Perform one checkpoint-authorization attempt. An uncertain response is
    /// never retried here because it can follow a committed authority receipt.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error.
    pub async fn authorize_agent_model_checkpoint(
        &self,
        message: AuthorizeAgentModelCheckpointRequestV1,
    ) -> Result<AuthorizeAgentModelCheckpointResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(
            self.config.deadline,
            self.rpc.authorize_agent_model_checkpoint(request),
        )
        .await
        .map_err(|_| unavailable())?
        .map_err(|_| unavailable())?
        .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Request one scoped sandbox grant using the verified workload session.
    /// # Errors
    /// Returns a bounded transport error or an explicit authorization rejection.
    pub async fn authorize_sandbox_job(
        &self,
        message: AuthorizeSandboxJobRequestV1,
    ) -> Result<AuthorizeSandboxJobResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(
            self.config.deadline,
            self.rpc.authorize_sandbox_job(request),
        )
        .await
        .map_err(|_| unavailable())?
        .map_err(|status| match status.code() {
            tonic::Code::PermissionDenied
            | tonic::Code::Unauthenticated
            | tonic::Code::InvalidArgument
            | tonic::Code::FailedPrecondition
            | tonic::Code::Unimplemented => {
                ControlGrpcError::InvalidConfiguration("Main did not authorize this sandbox job")
            }
            tonic::Code::ResourceExhausted => {
                ControlGrpcError::ResourceExhausted("sandbox grant service is at capacity")
            }
            _ => unavailable(),
        })?
        .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Only an unpinned authenticated initial Read can return an ordinary miss.
    pub(crate) async fn authorize_rust_compiled_snapshot(
        &self,
        message: AuthorizeRustCompiledSnapshotRequestV1,
    ) -> Result<Option<AuthorizeRustCompiledSnapshotResponseV1>, ControlGrpcError> {
        if message.prepared_job_json.is_empty()
            || message.prepared_job_json.len() > 1024 * 1024
            || message.binding_json.is_empty()
            || message.binding_json.len() > 16 * 1024
            || (!message.selected_descriptor_sha256.is_empty()
                && message.selected_descriptor_sha256.len() != 32)
        {
            return Err(ControlGrpcError::InvalidConfiguration(
                "compiled authorization fields are invalid",
            ));
        }
        let initial_read = message.purpose == RustCompiledSnapshotPurposeV1::Read as i32
            && message.selected_descriptor_sha256.is_empty();
        let request = self.request_with_limit(message, MAX_COMPILED_AUTH_REQUEST_BYTES)?;
        let response = match timeout(
            self.config.deadline,
            self.rpc.authorize_rust_compiled_snapshot(request),
        )
        .await
        .map_err(|_| unavailable())?
        {
            Ok(response) => response.into_inner(),
            Err(status) if initial_read && status.code() == tonic::Code::NotFound => {
                return Ok(None);
            }
            Err(status) => {
                return Err(match status.code() {
                    tonic::Code::Unavailable | tonic::Code::DeadlineExceeded => unavailable(),
                    tonic::Code::ResourceExhausted => {
                        ControlGrpcError::ResourceExhausted("compiled authorization is at capacity")
                    }
                    _ => ControlGrpcError::InvalidConfiguration(
                        "Main did not authorize the selected compiled snapshot",
                    ),
                });
            }
        };
        validate_response(&response)?;
        if response.descriptor_json.len() > 16 * 1024 || response.grant.is_none() {
            return Err(ControlGrpcError::InvalidConfiguration(
                "compiled authorization response is invalid",
            ));
        }
        Ok(Some(response))
    }

    /// Perform one idempotent lease-renewal attempt without retry.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error.
    pub async fn renew_lease(
        &self,
        message: RenewLeaseRequestV1,
    ) -> Result<RenewLeaseResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(self.config.deadline, self.rpc.renew_lease(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|status| map_renew_lease_status(&status))?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Perform one desired-state observation attempt without retry.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error.
    pub async fn observe_desired_state(
        &self,
        message: ObserveDesiredStateRequestV1,
    ) -> Result<ObserveDesiredStateResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(
            self.config.deadline,
            self.rpc.observe_desired_state(request),
        )
        .await
        .map_err(|_| unavailable())?
        .map_err(|status| map_lease_status(&status))?
        .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Ask Main to delete one toolkit index under the live claim (ADR-0030
    /// I1 `remove_index`), once, without retry: the delete is Main's
    /// decision, and a repeat would only find the row gone.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error; a Main
    /// that does not serve the RPC is an `InvalidConfiguration`.
    pub async fn remove_index(
        &self,
        message: RemoveIndexRequestV1,
    ) -> Result<RemoveIndexResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(self.config.deadline, self.rpc.remove_index(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|status| match status.code() {
                tonic::Code::Unimplemented => ControlGrpcError::InvalidConfiguration(
                    "Main does not serve index removal on its control plane",
                ),
                _ => unavailable(),
            })?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Acknowledge the given steering ids (Main then writes them as
    /// messages), then claim, once and without retry, the steering messages
    /// of the live claim. The claim returns the waiting rows and also the
    /// rows that this or an older lease epoch claimed and that are not
    /// acknowledged, so a lost answer loses nothing: the next call gets those
    /// rows again. The worker ignores an id that its turn already holds.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error; a Main
    /// that does not serve the RPC is an `InvalidConfiguration`.
    pub async fn claim_steering_messages(
        &self,
        message: ClaimSteeringMessagesRequestV1,
    ) -> Result<ClaimSteeringMessagesResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(
            self.config.deadline,
            self.rpc.claim_steering_messages(request),
        )
        .await
        .map_err(|_| unavailable())?
        .map_err(|status| match status.code() {
            tonic::Code::Unimplemented => ControlGrpcError::InvalidConfiguration(
                "Main does not serve steering on its control plane",
            ),
            _ => unavailable(),
        })?
        .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Send one execution's egress summary (#1490), once, with a short
    /// deadline. The caller treats every failure as best effort.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error; a
    /// transport that does not serve the RPC is an `InvalidConfiguration`.
    pub async fn report_egress_summary(
        &self,
        message: ReportEgressSummaryRequestV1,
    ) -> Result<ReportEgressSummaryResponseV1, ControlGrpcError> {
        let deadline = self.config.deadline.min(EGRESS_SUMMARY_DEADLINE);
        let mut request = self.request_with_limit(message, MAX_EGRESS_SUMMARY_REQUEST_BYTES)?;
        request.set_timeout(deadline);
        let response = timeout(deadline, self.rpc.report_egress_summary(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|status| match status.code() {
                tonic::Code::Unimplemented => ControlGrpcError::InvalidConfiguration(
                    "Main does not serve the egress summary on its control plane",
                ),
                _ => unavailable(),
            })?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Send one batch of step records (ADR-0042, #1499), once. The caller
    /// retries an `Unavailable` error and a retryable rejection; any other
    /// failure is final for the batch.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error; a
    /// transport that does not serve the RPC is an `InvalidConfiguration`.
    pub async fn report_run_steps(
        &self,
        message: ReportRunStepsRequestV1,
    ) -> Result<ReportRunStepsResponseV1, ControlGrpcError> {
        let deadline = self.config.deadline.min(RUN_STEPS_DEADLINE);
        let mut request = self.request_with_limit(message, MAX_RUN_STEPS_REQUEST_BYTES)?;
        request.set_timeout(deadline);
        let response = timeout(deadline, self.rpc.report_run_steps(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|status| match status.code() {
                tonic::Code::Unimplemented => ControlGrpcError::InvalidConfiguration(
                    "Main does not serve run step records on its control plane",
                ),
                _ => unavailable(),
            })?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Mint one delegation assertion (ADR-0044 decision 4), once, with a
    /// short deadline.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error; a
    /// transport that does not serve the RPC is an `InvalidConfiguration`.
    pub async fn mint_delegation_assertion(
        &self,
        message: MintDelegationAssertionRequestV1,
    ) -> Result<MintDelegationAssertionResponseV1, ControlGrpcError> {
        let deadline = self.config.deadline.min(DELEGATION_ASSERTION_DEADLINE);
        let mut request = self.request(message)?;
        request.set_timeout(deadline);
        let response = timeout(deadline, self.rpc.mint_delegation_assertion(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|status| match status.code() {
                tonic::Code::Unimplemented => ControlGrpcError::InvalidConfiguration(
                    "Main does not serve delegation assertions on its control plane",
                ),
                _ => unavailable(),
            })?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Report the run's cloud browser session state (ADR-0049 decision 6),
    /// once, with a short deadline. The caller treats every failure as best
    /// effort.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error; a
    /// transport that does not serve the RPC is an `InvalidConfiguration`.
    pub async fn report_browser_session(
        &self,
        message: ReportBrowserSessionRequestV1,
    ) -> Result<ReportBrowserSessionResponseV1, ControlGrpcError> {
        let deadline = self.config.deadline.min(BROWSER_SESSION_REPORT_DEADLINE);
        let mut request = self.request(message)?;
        request.set_timeout(deadline);
        let response = timeout(deadline, self.rpc.report_browser_session(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|status| match status.code() {
                tonic::Code::Unimplemented => ControlGrpcError::InvalidConfiguration(
                    "Main does not serve browser session reports on its control plane",
                ),
                _ => unavailable(),
            })?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Send one execution's sub-agents (ADR-0050 decisions 4 and 9d,
    /// #1614), once, with a short deadline. The caller treats every failure
    /// as best effort.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error; a
    /// transport that does not serve the RPC is an `InvalidConfiguration`.
    pub async fn report_ephemeral_agents(
        &self,
        message: ReportEphemeralAgentsRequestV1,
    ) -> Result<ReportEphemeralAgentsResponseV1, ControlGrpcError> {
        let deadline = self.config.deadline.min(EPHEMERAL_AGENTS_DEADLINE);
        let mut request = self.request_with_limit(message, MAX_EPHEMERAL_AGENTS_REQUEST_BYTES)?;
        request.set_timeout(deadline);
        let response = timeout(deadline, self.rpc.report_ephemeral_agents(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|status| match status.code() {
                tonic::Code::Unimplemented => ControlGrpcError::InvalidConfiguration(
                    "Main does not serve sub-agent reports on its control plane",
                ),
                _ => unavailable(),
            })?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    /// Perform one idempotent `PrepareSettlement` attempt without retry.
    ///
    /// # Errors
    ///
    /// Returns a stable size, configuration, or availability error.
    pub async fn prepare_settlement(
        &self,
        message: PrepareSettlementRequestV1,
    ) -> Result<PrepareSettlementResponseV1, ControlGrpcError> {
        let request = self.request(message)?;
        let response = timeout(self.config.deadline, self.rpc.prepare_settlement(request))
            .await
            .map_err(|_| unavailable())?
            .map_err(|_| unavailable())?
            .into_inner();
        validate_response(&response)?;
        Ok(response)
    }

    fn request<M: Message>(&self, message: M) -> Result<Request<M>, ControlGrpcError> {
        self.request_with_limit(message, MAX_CONTROL_REQUEST_BYTES)
    }
    fn request_with_limit<M: Message>(
        &self,
        message: M,
        limit: usize,
    ) -> Result<Request<M>, ControlGrpcError> {
        if message.encoded_len() > limit {
            return Err(ControlGrpcError::ResourceExhausted(
                "the control request exceeds the transport limit",
            ));
        }
        let workload = MetadataValue::try_from(self.config.workload_session_id.as_str())
            .map_err(|_| invalid_metadata())?;
        let producer = MetadataValue::try_from(self.config.producer_id.as_str())
            .map_err(|_| invalid_metadata())?;
        let mut request = Request::new(message);
        request.set_timeout(self.config.deadline);
        request
            .metadata_mut()
            .insert("x-elitea-workload-session", workload);
        request
            .metadata_mut()
            .insert("x-elitea-producer-id", producer);
        Ok(request)
    }
}

fn validate_response<M: Message>(response: &M) -> Result<(), ControlGrpcError> {
    if response.encoded_len() > MAX_CONTROL_RESPONSE_BYTES {
        return Err(ControlGrpcError::ResourceExhausted(
            "the control response exceeds the transport limit",
        ));
    }
    Ok(())
}

const fn unavailable() -> ControlGrpcError {
    ControlGrpcError::Unavailable("the control gRPC service is unavailable")
}

/// Classify an unambiguous pre-handler `StrictProtoCodec` rejection of
/// `ClaimCommandRequestV1` field 22 (`worker_capabilities`) from an older Main.
/// Generic `Unavailable`, `DeadlineExceeded`, and `Internal` statuses remain
/// unretried [`ControlGrpcError::Unavailable`] so ambiguous mid-flight failures
/// can never double-claim.
fn map_claim_command_status(status: &Status) -> ControlGrpcError {
    if status.code() == tonic::Code::Internal {
        let msg = status.message();
        if msg.contains("strict protobuf contract violation")
            && msg.contains("unknown field 22")
            && msg.contains("ClaimCommandRequestV1")
        {
            return ControlGrpcError::UnknownFieldRejected(
                "the control gRPC server rejected an unknown worker capability field",
            );
        }
    }
    unavailable()
}

/// An older Main's strict codec refuses
/// `RenewLeaseRequestV1.egress_proxy_expires_at_unix_millis` (field 16,
/// issue 3507) before any handler runs, as an `Internal` status; the
/// renewal then falls back without it. Every other status is classified by
/// [`map_lease_status`].
fn map_renew_lease_status(status: &Status) -> ControlGrpcError {
    if status.code() == tonic::Code::Internal {
        let msg = status.message();
        if msg.contains("strict protobuf contract violation")
            && msg.contains("unknown field 16")
            && msg.contains("RenewLeaseRequestV1")
        {
            return ControlGrpcError::UnknownFieldRejected(
                "the control gRPC server rejected an unknown lease renewal field",
            );
        }
    }
    map_lease_status(status)
}

/// The status of a lease renewal or desired-state read. The lease actor waits
/// out only an unreachable Main, so only that is `Unavailable`: a refusal of
/// the caller (permission, identity, a malformed or unserved call) is final,
/// and waiting would only spend the lease. `ResourceExhausted` stays
/// `Unavailable`: the request is a few bytes, so it means Main sheds load, and
/// a jittered backoff is the right answer to that. Anything else (a reset
/// transport surfaces as `Unavailable`, `Unknown` or `Cancelled`) is waited
/// out too, as before.
fn map_lease_status(status: &Status) -> ControlGrpcError {
    match status.code() {
        tonic::Code::PermissionDenied
        | tonic::Code::Unauthenticated
        | tonic::Code::InvalidArgument
        | tonic::Code::FailedPrecondition
        | tonic::Code::NotFound
        | tonic::Code::Unimplemented => {
            ControlGrpcError::InvalidConfiguration("Main refused the lease call")
        }
        _ => unavailable(),
    }
}

const fn invalid_metadata() -> ControlGrpcError {
    ControlGrpcError::InvalidConfiguration("the control gRPC metadata is malformed")
}

fn valid_metadata_value(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_METADATA_BYTES
        && value.is_ascii()
        && !value.as_bytes().contains(&b'\0')
        && !value.as_bytes().contains(&b'\r')
        && !value.as_bytes().contains(&b'\n')
}

#[cfg(test)]
mod tests {
    use std::sync::Mutex;

    use super::*;
    use crate::protocol::elitea::runtime::v1::{
        AuthorizeInvocationDispositionV1, BeginExecutionDispositionV1, ClaimReceiptV1,
        RuntimeErrorV1,
    };

    #[derive(Default)]
    struct FakeRpc {
        calls: Mutex<Vec<&'static str>>,
        metadata: Mutex<Vec<(String, String)>>,
        timeout: Mutex<Option<String>>,
        claim_response: Mutex<ClaimCommandResponseV1>,
        begin_response: Mutex<BeginExecutionResponseV1>,
        authorize_response: Mutex<AuthorizeInvocationResponseV1>,
        sandbox_response: Mutex<AuthorizeSandboxJobResponseV1>,
        renew_response: Mutex<RenewLeaseResponseV1>,
        observe_response: Mutex<ObserveDesiredStateResponseV1>,
        settlement_response: Mutex<PrepareSettlementResponseV1>,
        fail: bool,
        delay: Option<Duration>,
    }

    impl FakeRpc {
        fn record<M>(&self, name: &'static str, request: &Request<M>) -> Result<(), Status> {
            self.calls.lock().expect("calls lock").push(name);
            let mut metadata = self.metadata.lock().expect("metadata lock");
            metadata.clear();
            for key in ["x-elitea-workload-session", "x-elitea-producer-id"] {
                metadata.push((
                    key.to_owned(),
                    request
                        .metadata()
                        .get(key)
                        .expect("required metadata")
                        .to_str()
                        .expect("ASCII metadata")
                        .to_owned(),
                ));
            }
            *self.timeout.lock().expect("timeout lock") = Some(
                request
                    .metadata()
                    .get("grpc-timeout")
                    .expect("gRPC timeout")
                    .to_str()
                    .expect("timeout text")
                    .to_owned(),
            );
            if self.fail {
                return Err(Status::unavailable("test-only detail"));
            }
            Ok(())
        }

        async fn delay(&self) {
            if let Some(delay) = self.delay {
                tokio::time::sleep(delay).await;
            }
        }
    }

    #[async_trait]
    impl ControlRpc for FakeRpc {
        async fn claim_command(
            &self,
            request: Request<ClaimCommandRequestV1>,
        ) -> Result<Response<ClaimCommandResponseV1>, Status> {
            self.record("claim", &request)?;
            self.delay().await;
            Ok(Response::new(
                self.claim_response.lock().expect("claim lock").clone(),
            ))
        }

        async fn begin_execution(
            &self,
            request: Request<BeginExecutionRequestV1>,
        ) -> Result<Response<BeginExecutionResponseV1>, Status> {
            self.record("begin", &request)?;
            self.delay().await;
            Ok(Response::new(
                self.begin_response.lock().expect("begin lock").clone(),
            ))
        }

        async fn authorize_invocation(
            &self,
            request: Request<AuthorizeInvocationRequestV1>,
        ) -> Result<Response<AuthorizeInvocationResponseV1>, Status> {
            self.record("authorize", &request)?;
            self.delay().await;
            Ok(Response::new(
                self.authorize_response
                    .lock()
                    .expect("authorize lock")
                    .clone(),
            ))
        }

        async fn authorize_agent_model_checkpoint(
            &self,
            request: Request<AuthorizeAgentModelCheckpointRequestV1>,
        ) -> Result<Response<AuthorizeAgentModelCheckpointResponseV1>, Status> {
            self.record("checkpoint", &request)?;
            self.delay().await;
            let response = self
                .authorize_response
                .lock()
                .expect("authorize lock")
                .clone();
            Ok(Response::new(AuthorizeAgentModelCheckpointResponseV1 {
                disposition: response.disposition,
                rejection: response.rejection,
            }))
        }

        async fn authorize_sandbox_job(
            &self,
            request: Request<AuthorizeSandboxJobRequestV1>,
        ) -> Result<Response<AuthorizeSandboxJobResponseV1>, Status> {
            self.record("sandbox", &request)?;
            self.delay().await;
            Ok(Response::new(self.sandbox_response.lock().unwrap().clone()))
        }

        async fn renew_lease(
            &self,
            request: Request<RenewLeaseRequestV1>,
        ) -> Result<Response<RenewLeaseResponseV1>, Status> {
            self.record("renew", &request)?;
            self.delay().await;
            Ok(Response::new(
                self.renew_response.lock().expect("renew lock").clone(),
            ))
        }

        async fn observe_desired_state(
            &self,
            request: Request<ObserveDesiredStateRequestV1>,
        ) -> Result<Response<ObserveDesiredStateResponseV1>, Status> {
            self.record("observe", &request)?;
            self.delay().await;
            Ok(Response::new(
                self.observe_response.lock().expect("observe lock").clone(),
            ))
        }

        async fn prepare_settlement(
            &self,
            request: Request<PrepareSettlementRequestV1>,
        ) -> Result<Response<PrepareSettlementResponseV1>, Status> {
            self.record("settlement", &request)?;
            self.delay().await;
            Ok(Response::new(
                self.settlement_response
                    .lock()
                    .expect("settlement lock")
                    .clone(),
            ))
        }
    }

    #[tokio::test]
    async fn checkpoint_authorization_is_one_attempt_on_failure_or_timeout() {
        for delay in [false, true] {
            let rpc = FakeRpc {
                fail: !delay,
                delay: delay.then_some(Duration::from_secs(1)),
                ..FakeRpc::default()
            };
            let mut settings = config();
            settings.deadline = Duration::from_millis(10);
            let client = ControlGrpcClient::new(rpc, settings).expect("client");
            let result = client
                .authorize_agent_model_checkpoint(AuthorizeAgentModelCheckpointRequestV1::default())
                .await;
            assert!(matches!(result, Err(ControlGrpcError::Unavailable(_))));
            assert_eq!(client.rpc.calls.lock().expect("calls").len(), 1);
        }
    }

    #[tokio::test]
    async fn sandbox_grant_uses_workload_metadata_and_deadline() {
        let client = ControlGrpcClient::new(FakeRpc::default(), config()).unwrap();
        client
            .authorize_sandbox_job(AuthorizeSandboxJobRequestV1::default())
            .await
            .unwrap();
        assert_eq!(*client.rpc.calls.lock().unwrap(), vec!["sandbox"]);
        assert_eq!(client.rpc.metadata.lock().unwrap().len(), 2);
        assert!(client.rpc.timeout.lock().unwrap().is_some());
    }

    fn config() -> ControlGrpcConfig {
        ControlGrpcConfig {
            deadline: Duration::from_millis(1_250),
            workload_session_id: "session-1".to_owned(),
            producer_id: "worker-1".to_owned(),
        }
    }

    #[tokio::test(flavor = "current_thread")]
    async fn every_control_method_is_one_bounded_attempt_with_exact_metadata() {
        let rpc = FakeRpc::default();
        *rpc.begin_response.lock().expect("begin lock") = BeginExecutionResponseV1 {
            disposition: BeginExecutionDispositionV1::AlreadyStarted as i32,
            rejection: None,
        };
        *rpc.authorize_response.lock().expect("authorize lock") = AuthorizeInvocationResponseV1 {
            disposition: AuthorizeInvocationDispositionV1::AlreadyAuthorized as i32,
            rejection: None,
        };
        let client = ControlGrpcClient::new(rpc, config()).expect("control client");

        client
            .claim_command(ClaimCommandRequestV1::default())
            .await
            .expect("claim");
        client
            .begin_execution(BeginExecutionRequestV1::default())
            .await
            .expect("begin");
        client
            .authorize_invocation(AuthorizeInvocationRequestV1::default())
            .await
            .expect("authorize");
        let checkpoint = client
            .authorize_agent_model_checkpoint(AuthorizeAgentModelCheckpointRequestV1::default())
            .await
            .expect("checkpoint");
        assert_eq!(
            checkpoint.disposition,
            AuthorizeInvocationDispositionV1::AlreadyAuthorized as i32
        );
        client
            .renew_lease(RenewLeaseRequestV1::default())
            .await
            .expect("renew");
        client
            .observe_desired_state(ObserveDesiredStateRequestV1::default())
            .await
            .expect("observe");
        client
            .prepare_settlement(PrepareSettlementRequestV1::default())
            .await
            .expect("settlement");

        assert_eq!(
            *client.rpc.calls.lock().expect("calls lock"),
            [
                "claim",
                "begin",
                "authorize",
                "checkpoint",
                "renew",
                "observe",
                "settlement"
            ]
        );
        assert_eq!(
            *client.rpc.metadata.lock().expect("metadata lock"),
            [
                (
                    "x-elitea-workload-session".to_owned(),
                    "session-1".to_owned()
                ),
                ("x-elitea-producer-id".to_owned(), "worker-1".to_owned())
            ]
        );
        assert_eq!(
            client.rpc.timeout.lock().expect("timeout lock").as_deref(),
            Some("1250000u")
        );
    }

    #[tokio::test(flavor = "current_thread")]
    async fn unavailable_transport_is_data_free_and_never_retried() {
        let client = ControlGrpcClient::new(
            FakeRpc {
                fail: true,
                ..FakeRpc::default()
            },
            config(),
        )
        .expect("control client");
        assert_eq!(
            client.claim_command(ClaimCommandRequestV1::default()).await,
            Err(ControlGrpcError::Unavailable(
                "the control gRPC service is unavailable"
            ))
        );
        assert_eq!(*client.rpc.calls.lock().expect("calls lock"), ["claim"]);
    }

    #[tokio::test(flavor = "current_thread")]
    async fn local_deadline_cancels_a_noncooperative_rpc_attempt() {
        let mut bounded = config();
        bounded.deadline = Duration::from_millis(1);
        let client = ControlGrpcClient::new(
            FakeRpc {
                delay: Some(Duration::from_secs(1)),
                ..FakeRpc::default()
            },
            bounded,
        )
        .expect("control client");
        assert_eq!(
            client.claim_command(ClaimCommandRequestV1::default()).await,
            Err(ControlGrpcError::Unavailable(
                "the control gRPC service is unavailable"
            ))
        );
        assert_eq!(*client.rpc.calls.lock().expect("calls lock"), ["claim"]);
    }

    #[tokio::test(flavor = "current_thread")]
    async fn request_and_response_whole_message_limits_are_exact() {
        let client = ControlGrpcClient::new(FakeRpc::default(), config()).expect("control client");
        let mut at_limit = ClaimCommandRequestV1::default();
        set_string_for_exact_size(
            &mut at_limit,
            MAX_CONTROL_REQUEST_BYTES,
            |message, value| {
                message.workload_session_id = value;
            },
        );
        client
            .claim_command(at_limit)
            .await
            .expect("request at limit");

        let mut over_limit = ClaimCommandRequestV1::default();
        set_string_for_exact_size(
            &mut over_limit,
            MAX_CONTROL_REQUEST_BYTES + 1,
            |message, value| message.workload_session_id = value,
        );
        assert_eq!(
            client.claim_command(over_limit).await,
            Err(ControlGrpcError::ResourceExhausted(
                "the control request exceeds the transport limit"
            ))
        );
        assert_eq!(client.rpc.calls.lock().expect("calls lock").len(), 1);

        let mut response_at_limit = ClaimCommandResponseV1 {
            receipt: Some(ClaimReceiptV1::default()),
            rejection: None,
        };
        set_response_for_exact_size(&mut response_at_limit, MAX_CONTROL_RESPONSE_BYTES);
        *client.rpc.claim_response.lock().expect("claim lock") = response_at_limit.clone();
        assert_eq!(
            client
                .claim_command(ClaimCommandRequestV1::default())
                .await
                .expect("response at limit"),
            response_at_limit
        );

        let mut response_over_limit = ClaimCommandResponseV1 {
            receipt: None,
            rejection: Some(RuntimeErrorV1::default()),
        };
        set_response_for_exact_size(&mut response_over_limit, MAX_CONTROL_RESPONSE_BYTES + 1);
        *client.rpc.claim_response.lock().expect("claim lock") = response_over_limit;
        assert_eq!(
            client.claim_command(ClaimCommandRequestV1::default()).await,
            Err(ControlGrpcError::ResourceExhausted(
                "the control response exceeds the transport limit"
            ))
        );
    }

    #[test]
    fn metadata_and_deadline_configuration_are_fail_closed() {
        for mut invalid in [
            ControlGrpcConfig {
                deadline: Duration::ZERO,
                ..config()
            },
            ControlGrpcConfig {
                deadline: MAX_CONTROL_DEADLINE + Duration::from_nanos(1),
                ..config()
            },
            ControlGrpcConfig {
                workload_session_id: String::new(),
                ..config()
            },
            ControlGrpcConfig {
                producer_id: "line\nfeed".to_owned(),
                ..config()
            },
            ControlGrpcConfig {
                producer_id: "é".to_owned(),
                ..config()
            },
            ControlGrpcConfig {
                producer_id: "x".repeat(257),
                ..config()
            },
        ] {
            assert!(matches!(
                ControlGrpcClient::new(FakeRpc::default(), invalid.clone()),
                Err(ControlGrpcError::InvalidConfiguration(_))
            ));
            invalid.producer_id.clear();
        }
    }

    fn set_string_for_exact_size<M: Message>(
        message: &mut M,
        size: usize,
        mut set_value: impl FnMut(&mut M, String),
    ) {
        let (mut low, mut high) = (0usize, size);
        while low <= high {
            let middle = low + (high - low) / 2;
            set_value(message, "x".repeat(middle));
            match message.encoded_len().cmp(&size) {
                std::cmp::Ordering::Less => low = middle + 1,
                std::cmp::Ordering::Greater => high = middle.saturating_sub(1),
                std::cmp::Ordering::Equal => return,
            }
        }
        panic!("cannot construct exact-size control message");
    }

    fn set_response_for_exact_size(message: &mut ClaimCommandResponseV1, size: usize) {
        if message.rejection.is_none() {
            message.rejection = Some(RuntimeErrorV1::default());
        }
        set_string_for_exact_size(message, size, |message, value| {
            message.rejection.as_mut().expect("rejection").safe_message = value;
        });
    }

    #[test]
    fn an_older_main_refusing_the_renewal_field_is_an_unknown_field() {
        let refused = Status::internal(
            "grpc: error unmarshalling request: strict protobuf contract violation: unknown field 16 in elitea.runtime.v1.RenewLeaseRequestV1",
        );
        assert!(matches!(
            map_renew_lease_status(&refused),
            ControlGrpcError::UnknownFieldRejected(_)
        ));
        for other in [
            Status::internal(
                "strict protobuf contract violation: unknown field 17 in elitea.runtime.v1.RenewLeaseRequestV1",
            ),
            Status::internal(
                "strict protobuf contract violation: unknown field 16 in elitea.runtime.v1.ObserveDesiredStateRequestV1",
            ),
            Status::unavailable(
                "strict protobuf contract violation: unknown field 16 in elitea.runtime.v1.RenewLeaseRequestV1",
            ),
        ] {
            assert!(matches!(
                map_renew_lease_status(&other),
                ControlGrpcError::Unavailable(_)
            ));
        }
    }

    #[test]
    fn a_lease_call_waits_out_only_an_unreachable_main() {
        use tonic::Code;
        for code in [
            Code::Unavailable,
            Code::DeadlineExceeded,
            Code::Unknown,
            Code::Cancelled,
            Code::Aborted,
            Code::Internal,
            Code::ResourceExhausted,
        ] {
            assert!(
                matches!(
                    map_lease_status(&Status::new(code, "x")),
                    ControlGrpcError::Unavailable(_)
                ),
                "{code:?} is waited out"
            );
        }
        for code in [
            Code::PermissionDenied,
            Code::Unauthenticated,
            Code::InvalidArgument,
            Code::FailedPrecondition,
            Code::NotFound,
            Code::Unimplemented,
        ] {
            assert!(
                matches!(
                    map_lease_status(&Status::new(code, "x")),
                    ControlGrpcError::InvalidConfiguration(_)
                ),
                "{code:?} is final"
            );
        }
    }
}
