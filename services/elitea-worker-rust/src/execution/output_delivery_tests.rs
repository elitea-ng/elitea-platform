use std::collections::{BTreeMap, HashMap, VecDeque};
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicI64, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use adk_rust::futures::stream;
use adk_rust::runner::Runner;
use adk_rust::session::{CreateRequest, InMemorySessionService, SessionService};
use adk_rust::{
    Agent, Content, Event, EventStream, FinishReason, InvocationContext, Part, SessionId,
    ToolConfirmationRequest, UserId,
};
use async_trait::async_trait;
use chrono::{TimeZone, Utc};
use prost::Message;
use ring::digest;
use serde_json::json;
use tokio::sync::{Notify, OwnedSemaphorePermit, Semaphore, oneshot};
use tonic::{Request, Response, Status};

use super::agent_coordinator::native_agent_coordinator;
use super::agent_delivery::{FreshAgentDelivery, test_fresh_agent_delivery};
use super::agent_delivery_processor::native_agent_delivery_processor;
use super::agent_invocation::{
    AgentAuthorizationJob, AgentAuthorizationJobCompletion, AgentAuthorizedLifecycleCompletion,
    AgentAuthorizedLifecycleDisposition, AuthorizedAgentLifecycle,
};
use super::agent_lease::ClaimLeaseMonitorConfig;
use super::agent_preparation::{
    AgentInputMaterializer, AgentPreparationConfig, AgentPreparationOutcome, PreInvocationTerminal,
    prepare_fresh_agent_invocation_with,
};
use super::command_delivery::CommandDeliveryProcessor;
use super::delta_batch::DeltaBatching;
use super::invocation_admission::{InvocationAdmission, InvocationAdmissionConfig};
use super::invocation_supervisor::InvocationSupervisor;
use super::native_agent_lifecycle::{AgentPauseAccumulator, NativeAuthorizedAgentLifecycle};
use super::output_delivery::{
    AcceptedTerminalOutputRecovery, AgentOutputPreflight, AgentOutputPreflightError,
    AgentOutputPreflightKind, AgentOutputPreflightOutcome, AgentOutputRecoveryRequiredKind,
    AgentOutputSpoolFactory, AgentProgressConnector, AgentProgressPublishError,
    AgentProgressPublishOutcome, AgentProgressPublisherConfig, AgentProgressReplaySession,
    AgentProgressSession, AgentTerminalRecoveryConfig, AgentTerminalRecoveryError,
    AgentTerminalReplay, FreshAgentProgressPublisher, FreshAgentTerminalError,
    prepare_fresh_terminal_spool, publish_pre_invocation_terminal, recover_accepted_terminal,
};
use crate::agents::events::{
    AgentEventProjectionContext, AgentEventProjector, CompletedAgentBrowserOutput,
};
use crate::agents::runtime::{
    AssembledNativeAgentInvocation, AuthorizedNativeAssembly, NativeAgentAssembler,
    NativeAgentAssemblyError, NativeAgentAssemblyErrorCode, NativeAgentCompletionSelector,
    NativeAgentInvocation,
};
use crate::agents::sensitive_tools::SensitiveToolCatalog;
use crate::agents::{AgentExecutionKind, AgentTerminalState};
use crate::protocol::command::{
    SignedCommandAuthenticator, TestOnlyConformanceHmacAuthenticator,
    parse_and_verify_agent_command,
};
use crate::protocol::control::{
    AgentControlClient, test_accepted_agent_claim, test_agent_output_authority,
    test_agent_output_authority_with_handoff, test_lease_monitored_input_execution,
};
use crate::protocol::elitea::runtime::v1::{
    AgentExecutionTerminalStateV1, AuthorizeInvocationDispositionV1, AuthorizeInvocationRequestV1,
    AuthorizeInvocationResponseV1, BeginExecutionDispositionV1, BeginExecutionRequestV1,
    BeginExecutionResponseV1, ClaimCommandRequestV1, ClaimCommandResponseV1,
    DesiredExecutionStateV1, DigestAlgorithmV1, DigestV1, ExecutionFenceV1, ExecutionIdentityV1,
    ExecutionOutputEventTypeV1, ExecutionOutputFrameV1, ObserveDesiredStateRequestV1,
    ObserveDesiredStateResponseV1, PrepareSettlementRequestV1, PrepareSettlementResponseV1,
    RenewLeaseRequestV1, RenewLeaseResponseV1, RuntimeErrorCodeV1, execution_output_frame_v1,
};
use crate::protocol::node_event::decode_current_node_event_json;
use crate::protocol::output::{
    OUTPUT_SCHEMA_REVISION, RuntimeFailureKind, restored_terminal_failure_kind,
};
use crate::spool::{SpoolError, SpoolLimits, SpoolMasterKey};
use crate::toolkits::ToolAdmissionPolicy;
use crate::transport::command_bus::{
    CommandDelivery, CommandRetirementClient, CommandRetirementClientError,
    CommandRetirementConfig, CommandRetirementRequest, CommandRetirer,
};
use crate::transport::output_grpc::{
    ProgressRejectionWinner, ProgressReplayDecision, test_acknowledged_progress,
    test_acknowledged_terminal, test_rejected_progress,
};
use crate::transport::{
    ControlGrpcConfig, ControlRpc, DurablyAckedTerminal, OutputGrpcConfig, OutputGrpcError,
    OutputProtocolError, PreparedOutputSpool,
};
use crate::transport::{InputContentError, MaterializedInput};

const NOW: i64 = 1_700_000_000_000;

fn vectors() -> BTreeMap<&'static str, &'static str> {
    include_str!("../../tests/fixtures/agent_control_vectors.txt")
        .lines()
        .map(|line| line.split_once('=').expect("named fixture"))
        .collect()
}

fn decode_hex(raw: &str) -> Vec<u8> {
    raw.trim()
        .as_bytes()
        .as_chunks::<2>()
        .0
        .iter()
        .map(|pair| {
            u8::from_str_radix(std::str::from_utf8(pair).expect("ASCII hex"), 16)
                .expect("fixture hex")
        })
        .collect()
}

fn bytes(name: &str) -> Vec<u8> {
    decode_hex(vectors()[name])
}

fn output_bytes(name: &str) -> Vec<u8> {
    let output_vectors: BTreeMap<_, _> =
        include_str!("../../tests/fixtures/agent_output_vectors.txt")
            .lines()
            .map(|line| line.split_once('=').expect("named output fixture"))
            .collect();
    decode_hex(output_vectors[name])
}

fn claim_response() -> ClaimCommandResponseV1 {
    ClaimCommandResponseV1::decode(bytes("accepted_claim").as_slice()).expect("claim fixture")
}

fn fresh() -> FreshAgentDelivery {
    fresh_for_kind(AgentExecutionKind::Application)
}

fn fresh_for_kind(kind: AgentExecutionKind) -> FreshAgentDelivery {
    let raw = signed_command_for_kind(kind);
    let verified = parse_and_verify_agent_command(
        &raw,
        Some(&TestOnlyConformanceHmacAuthenticator as &dyn SignedCommandAuthenticator),
    )
    .expect("verified command");
    let claim =
        test_accepted_agent_claim(&verified, claim_response(), "workload-1", "worker-1", NOW)
            .expect("accepted claim");
    test_fresh_agent_delivery(bus_delivery(raw), verified, claim)
}

fn signed_command_for_kind(kind: AgentExecutionKind) -> Vec<u8> {
    bytes(match kind {
        AgentExecutionKind::Application => "signed_command",
        AgentExecutionKind::Adhoc => "signed_command_adhoc",
    })
}

fn bus_delivery(raw: Vec<u8>) -> CommandDelivery {
    crate::transport::command_bus::test_agent_delivery(raw)
}

fn output_config(producer_id: &str) -> OutputGrpcConfig {
    OutputGrpcConfig {
        max_queued_frames: 1,
        max_queued_bytes: 64 * 1024,
        max_frame_bytes: 64 * 1024,
        max_server_credit_frames: 1,
        max_server_credit_bytes: 64 * 1024,
        stream_deadline: Duration::from_mins(1),
        ack_timeout: Duration::from_secs(1),
        workload_session_id: "workload-1".to_owned(),
        producer_id: producer_id.to_owned(),
    }
}

fn spool_limits() -> SpoolLimits {
    SpoolLimits {
        max_frames: 1,
        max_encrypted_bytes: 65 * 1024,
        max_frame_bytes: 64 * 1024,
    }
}

fn root() -> (tempfile::TempDir, PathBuf) {
    let base = std::env::temp_dir()
        .canonicalize()
        .expect("canonical temporary root");
    let temporary = tempfile::tempdir_in(base).expect("temporary output root");
    fs::set_permissions(temporary.path(), fs::Permissions::from_mode(0o700))
        .expect("private output root");
    let root = temporary.path().to_path_buf();
    (temporary, root)
}

fn preflight(root: PathBuf, producer_id: &str) -> AgentOutputPreflight {
    AgentOutputPreflight::new(
        root,
        SpoolMasterKey::new([b'p'; 32]),
        spool_limits(),
        output_config(producer_id),
    )
}

#[derive(Clone, Copy)]
enum ReplayResult {
    Acknowledged,
    AdvanceAndAcknowledged,
    Unavailable,
    DependencyUnavailable,
    AuthorizationFailed,
    CancellationWon,
    DeadlineWon,
    /// Main refuses this exact frame (bound `PROTOCOL_VIOLATION`).
    FrameRefused,
}

struct FakeReplay {
    results: Mutex<VecDeque<ReplayResult>>,
    frames: Mutex<Vec<ExecutionOutputFrameV1>>,
    trace: Arc<Mutex<Vec<&'static str>>>,
}

impl FakeReplay {
    fn new(
        results: impl IntoIterator<Item = ReplayResult>,
        trace: Arc<Mutex<Vec<&'static str>>>,
    ) -> Self {
        Self {
            results: Mutex::new(results.into_iter().collect()),
            frames: Mutex::new(Vec::new()),
            trace,
        }
    }
}

#[async_trait]
impl AgentTerminalReplay for FakeReplay {
    async fn replay_terminal(
        &self,
        mut spool: PreparedOutputSpool,
        verified: &crate::protocol::command::VerifiedAgentCommand,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<DurablyAckedTerminal, OutputGrpcError> {
        assert_eq!(spool.pending_frame_count(), 1);
        assert!(spool.replays(expected));
        self.trace.lock().expect("trace").push("replay");
        self.frames.lock().expect("frames").push(expected.clone());
        let result = self
            .results
            .lock()
            .expect("replay results")
            .pop_front()
            .expect("scripted replay result");
        match result {
            ReplayResult::Acknowledged => {
                spool.reconcile_pending_through(expected.sequence)?;
                test_acknowledged_terminal(verified, expected)
            }
            ReplayResult::AdvanceAndAcknowledged => {
                tokio::task::yield_now().await;
                tokio::time::advance(Duration::from_millis(1)).await;
                tokio::task::yield_now().await;
                spool.reconcile_pending_through(expected.sequence)?;
                test_acknowledged_terminal(verified, expected)
            }
            ReplayResult::Unavailable => Err(OutputGrpcError::Unavailable(
                "the test output endpoint is unavailable",
            )),
            ReplayResult::DependencyUnavailable => Err(OutputGrpcError::Protocol(
                OutputProtocolError::DependencyUnavailable,
            )),
            ReplayResult::AuthorizationFailed => Err(OutputGrpcError::Protocol(
                OutputProtocolError::AuthorizationFailed("the test output was rejected"),
            )),
            ReplayResult::CancellationWon => Err(OutputGrpcError::Protocol(
                OutputProtocolError::CancellationWon,
            )),
            ReplayResult::DeadlineWon => {
                Err(OutputGrpcError::Protocol(OutputProtocolError::DeadlineWon))
            }
            ReplayResult::FrameRefused => {
                Err(OutputGrpcError::Protocol(OutputProtocolError::FrameRefused))
            }
        }
    }
}

struct RecoveryControl {
    trace: Arc<Mutex<Vec<&'static str>>>,
    claim_fixture: &'static str,
    settlement_fails: bool,
    authorize_disposition: Option<AuthorizeInvocationDispositionV1>,
    authorize_unavailable: bool,
    renew_fail_after: Option<usize>,
    /// Fails every renewal once set, independent of how many ran before.
    renew_fail_switch: Option<Arc<AtomicBool>>,
    renew_attempts: AtomicUsize,
    observe_states: Mutex<VecDeque<i32>>,
    /// ADR-0034: every renewal says `workspace_wrap_up`.
    wrap_up: bool,
}

#[async_trait]
impl ControlRpc for RecoveryControl {
    async fn claim_command(
        &self,
        request: Request<ClaimCommandRequestV1>,
    ) -> Result<Response<ClaimCommandResponseV1>, Status> {
        self.trace.lock().expect("trace").push("claim");
        if self.claim_fixture == "checkpoint" {
            assert!(request.get_ref().agent_model_checkpoint_recovery);
            let mut response = claim_response();
            response.receipt.as_mut().expect("receipt").disposition =
                crate::protocol::elitea::runtime::v1::ClaimDispositionV1::RecoverAgentModelCheckpoint as i32;
            return Ok(Response::new(response));
        }
        // `name+cancelled` is the fixture with a stop already requested.
        let (fixture, cancelled) = self
            .claim_fixture
            .strip_suffix("+cancelled")
            .map_or((self.claim_fixture, false), |name| (name, true));
        let mut response =
            ClaimCommandResponseV1::decode(bytes(fixture).as_slice()).expect("claim fixture");
        if cancelled {
            response.receipt.as_mut().expect("receipt").desired_state =
                crate::protocol::elitea::runtime::v1::DesiredExecutionStateV1::Cancelled as i32;
        }
        Ok(Response::new(response))
    }

    async fn authorize_agent_model_checkpoint(
        &self,
        request: Request<
            crate::protocol::elitea::runtime::v1::AuthorizeAgentModelCheckpointRequestV1,
        >,
    ) -> Result<
        Response<crate::protocol::elitea::runtime::v1::AuthorizeAgentModelCheckpointResponseV1>,
        Status,
    > {
        self.trace
            .lock()
            .expect("trace")
            .push("checkpoint_authorize");
        assert_eq!(
            request
                .get_ref()
                .checkpoint_digest
                .as_ref()
                .expect("digest")
                .value,
            vec![42; 32]
        );
        if self.authorize_unavailable {
            return Err(Status::unavailable("lost authorization response"));
        }
        Ok(Response::new(
            crate::protocol::elitea::runtime::v1::AuthorizeAgentModelCheckpointResponseV1 {
                disposition: self
                    .authorize_disposition
                    .expect("authorization disposition") as i32,
                rejection: None,
            },
        ))
    }

    async fn begin_execution(
        &self,
        _request: Request<BeginExecutionRequestV1>,
    ) -> Result<Response<BeginExecutionResponseV1>, Status> {
        self.trace.lock().expect("trace").push("begin");
        Ok(Response::new(BeginExecutionResponseV1 {
            disposition: BeginExecutionDispositionV1::StartedNow as i32,
            rejection: None,
        }))
    }

    async fn authorize_invocation(
        &self,
        _request: Request<AuthorizeInvocationRequestV1>,
    ) -> Result<Response<AuthorizeInvocationResponseV1>, Status> {
        self.trace.lock().expect("trace").push("authorize");
        if self.authorize_unavailable {
            return Err(Status::unavailable(
                "test authorization transport unavailable",
            ));
        }
        let disposition = self
            .authorize_disposition
            .expect("terminal recovery must not authorize");
        Ok(Response::new(AuthorizeInvocationResponseV1 {
            disposition: disposition as i32,
            rejection: None,
        }))
    }

    async fn renew_lease(
        &self,
        _request: Request<RenewLeaseRequestV1>,
    ) -> Result<Response<RenewLeaseResponseV1>, Status> {
        self.trace.lock().expect("trace").push("renew");
        let attempt = self.renew_attempts.fetch_add(1, Ordering::SeqCst);
        if self
            .renew_fail_switch
            .as_ref()
            .is_some_and(|switch| switch.load(Ordering::SeqCst))
        {
            return Err(Status::unavailable("test lease renewal unavailable"));
        }
        if self
            .renew_fail_after
            .is_some_and(|successful| attempt >= successful)
        {
            return Err(Status::unavailable("test lease renewal unavailable"));
        }
        Ok(Response::new(RenewLeaseResponseV1 {
            workspace_wrap_up: self.wrap_up,
            egress_proxy: None,
            lease_expires_at_unix_millis: NOW + 600_000,
            desired_state: DesiredExecutionStateV1::Running as i32,
            rejection: None,
        }))
    }

    async fn observe_desired_state(
        &self,
        _request: Request<ObserveDesiredStateRequestV1>,
    ) -> Result<Response<ObserveDesiredStateResponseV1>, Status> {
        self.trace.lock().expect("trace").push("observe");
        Ok(Response::new(ObserveDesiredStateResponseV1 {
            workspace_wrap_up: false,
            desired_state: self
                .observe_states
                .lock()
                .expect("observe states")
                .pop_front()
                .unwrap_or(DesiredExecutionStateV1::Running as i32),
            rejection: None,
        }))
    }

    async fn prepare_settlement(
        &self,
        request: Request<PrepareSettlementRequestV1>,
    ) -> Result<Response<PrepareSettlementResponseV1>, Status> {
        self.trace.lock().expect("trace").push("settlement");
        if self.settlement_fails {
            return Err(Status::unavailable("test settlement unavailable"));
        }
        let outcome = request
            .into_inner()
            .proposal
            .expect("settlement proposal")
            .requested_outcome;
        Ok(Response::new(PrepareSettlementResponseV1 {
            settlement_receipt_id: "settlement-receipt-1".to_owned(),
            outcome,
            rejection: None,
        }))
    }
}

struct InvalidAgentInput {
    trace: Arc<Mutex<Vec<&'static str>>>,
}

struct ValidAgentInput {
    trace: Arc<Mutex<Vec<&'static str>>>,
}

struct KindAgentInput {
    trace: Arc<Mutex<Vec<&'static str>>>,
    kind: AgentExecutionKind,
}

#[async_trait]
impl AgentInputMaterializer for ValidAgentInput {
    async fn materialize_checkpoint(
        &self,
        _: &crate::protocol::control::LiveModelCheckpointInspection,
    ) -> Result<MaterializedInput, InputContentError> {
        self.trace.lock().expect("trace").push("checkpoint_input");
        Ok(MaterializedInput::for_test(decode_hex(include_str!(
            "../../tests/fixtures/agent_application_input.hex"
        ))))
    }
    async fn materialize(
        &self,
        _execution: &crate::protocol::control::LeaseMonitoredAgentExecution,
    ) -> Result<MaterializedInput, InputContentError> {
        self.trace.lock().expect("trace").push("input");
        Ok(MaterializedInput::for_test(decode_hex(include_str!(
            "../../tests/fixtures/agent_application_input.hex"
        ))))
    }
}

#[async_trait]
impl AgentInputMaterializer for KindAgentInput {
    async fn materialize(
        &self,
        _execution: &crate::protocol::control::LeaseMonitoredAgentExecution,
    ) -> Result<MaterializedInput, InputContentError> {
        self.trace.lock().expect("trace").push("input");
        let fixture = match self.kind {
            AgentExecutionKind::Application => {
                include_str!("../../tests/fixtures/agent_application_input.hex")
            }
            AgentExecutionKind::Adhoc => {
                include_str!("../../tests/fixtures/agent_adhoc_input.hex")
            }
        };
        Ok(MaterializedInput::for_test(decode_hex(fixture)))
    }
}

#[async_trait]
impl AgentInputMaterializer for InvalidAgentInput {
    async fn materialize(
        &self,
        _execution: &crate::protocol::control::LeaseMonitoredAgentExecution,
    ) -> Result<MaterializedInput, InputContentError> {
        self.trace.lock().expect("trace").push("input");
        Err(InputContentError::InvalidInput(
            "the test agent input is invalid",
        ))
    }
}

fn recovery_control(
    trace: Arc<Mutex<Vec<&'static str>>>,
    settlement_fails: bool,
) -> Arc<AgentControlClient<RecoveryControl>> {
    recovery_control_with_policy(trace, settlement_fails, None, [])
}

fn recovery_control_with_policy(
    trace: Arc<Mutex<Vec<&'static str>>>,
    settlement_fails: bool,
    renew_fail_after: Option<usize>,
    observe_states: impl IntoIterator<Item = DesiredExecutionStateV1>,
) -> Arc<AgentControlClient<RecoveryControl>> {
    Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace,
                claim_fixture: "accepted_claim",
                settlement_fails,
                authorize_disposition: None,
                authorize_unavailable: false,
                renew_fail_after,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(
                    observe_states
                        .into_iter()
                        .map(|state| state as i32)
                        .collect(),
                ),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("recovery control"),
    )
}

fn authorization_control_with_disposition(
    trace: Arc<Mutex<Vec<&'static str>>>,
    disposition: AuthorizeInvocationDispositionV1,
) -> Arc<AgentControlClient<RecoveryControl>> {
    Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace,
                claim_fixture: "accepted_claim",
                settlement_fails: false,
                authorize_disposition: Some(disposition),
                authorize_unavailable: false,
                renew_fail_after: None,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(VecDeque::new()),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("authorization control"),
    )
}

fn authorization_control(
    trace: Arc<Mutex<Vec<&'static str>>>,
) -> Arc<AgentControlClient<RecoveryControl>> {
    authorization_control_with_disposition(
        trace,
        AuthorizeInvocationDispositionV1::AlreadyAuthorized,
    )
}

fn authorized_control(
    trace: Arc<Mutex<Vec<&'static str>>>,
) -> Arc<AgentControlClient<RecoveryControl>> {
    authorized_control_with_policy(trace, [])
}

fn authorized_control_with_policy(
    trace: Arc<Mutex<Vec<&'static str>>>,
    observe_states: impl IntoIterator<Item = DesiredExecutionStateV1>,
) -> Arc<AgentControlClient<RecoveryControl>> {
    Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace,
                claim_fixture: "accepted_claim",
                settlement_fails: false,
                authorize_disposition: Some(AuthorizeInvocationDispositionV1::AuthorizedNow),
                authorize_unavailable: false,
                renew_fail_after: None,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(
                    observe_states
                        .into_iter()
                        .map(|state| state as i32)
                        .collect(),
                ),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("authorized control"),
    )
}

fn ambiguous_output_recovery_control(
    trace: Arc<Mutex<Vec<&'static str>>>,
) -> Arc<AgentControlClient<RecoveryControl>> {
    output_recovery_control(trace, "claim_recover_ambiguous_invocation_noack")
}

fn output_recovery_control(
    trace: Arc<Mutex<Vec<&'static str>>>,
    claim_fixture: &'static str,
) -> Arc<AgentControlClient<RecoveryControl>> {
    Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace,
                claim_fixture,
                settlement_fails: false,
                authorize_disposition: None,
                authorize_unavailable: false,
                renew_fail_after: None,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(VecDeque::new()),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("ambiguous output recovery control"),
    )
}

fn unavailable_authorization_control(
    trace: Arc<Mutex<Vec<&'static str>>>,
) -> Arc<AgentControlClient<RecoveryControl>> {
    Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace,
                claim_fixture: "accepted_claim",
                settlement_fails: false,
                authorize_disposition: None,
                authorize_unavailable: true,
                renew_fail_after: None,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(VecDeque::new()),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("unavailable authorization control"),
    )
}

struct GatedAuthorizedLifecycle {
    trace: Arc<Mutex<Vec<&'static str>>>,
    started: Mutex<Option<oneshot::Sender<()>>>,
    release: Arc<Semaphore>,
}

impl AuthorizedAgentLifecycle for GatedAuthorizedLifecycle {
    fn inspect_checkpoint<'a>(
        &'a self,
        _: &'a crate::agents::AgentExecutionRequest,
        _: &'a crate::agents::session::AuthorizedNativeCommandBinding,
        _: crate::protocol::control::ClaimBoundSessionAuthority,
        _: Arc<dyn crate::state::StateWriterLease>,
    ) -> std::pin::Pin<
        Box<
            dyn std::future::Future<
                    Output = Result<
                        crate::agents::session::ValidatedModelCheckpoint,
                        crate::agents::runtime::NativeAgentAssemblyError,
                    >,
                > + Send
                + 'a,
        >,
    > {
        Box::pin(async move {
            self.trace.lock().expect("trace").push("checkpoint_inspect");
            let identity = claim_response()
                .receipt
                .expect("receipt")
                .identity
                .expect("identity");
            Ok(
                crate::agents::session::ValidatedModelCheckpoint::test_evidence(
                    identity.execution_id,
                    identity.generation,
                ),
            )
        })
    }
    fn run(
        &self,
        run: super::agent_preparation::AuthorizedAgentRun,
    ) -> std::pin::Pin<
        Box<dyn std::future::Future<Output = AgentAuthorizedLifecycleCompletion> + Send + 'static>,
    > {
        let trace = Arc::clone(&self.trace);
        let started = self.started.lock().expect("started").take();
        let release = Arc::clone(&self.release);
        Box::pin(async move {
            trace.lock().expect("trace").push("authorized");
            let execution_kind = run.execution_kind();
            if let Some(started) = started {
                let _ignored = started.send(());
            }
            release
                .acquire()
                .await
                .expect("authorized lifecycle release")
                .forget();
            let (_request, lease) = run.into_test_cleanup();
            lease.close().await.expect("authorized lease close");
            AgentAuthorizedLifecycleCompletion::for_test(execution_kind)
        })
    }
}

fn recovery_control_with_renew_failure(
    trace: Arc<Mutex<Vec<&'static str>>>,
) -> Arc<AgentControlClient<RecoveryControl>> {
    recovery_control_with_policy(trace, false, Some(0), [])
}

struct RecoveryBus {
    trace: Arc<Mutex<Vec<&'static str>>>,
    result: Result<(), CommandRetirementClientError>,
}

#[async_trait]
impl CommandRetirementClient for RecoveryBus {
    async fn retire_delivery(
        &self,
        request: CommandRetirementRequest,
    ) -> Result<(), CommandRetirementClientError> {
        assert_eq!(request.stream(), "ELITEA_RT_V1_AGENT");
        self.trace.lock().expect("trace").push("retire");
        self.result
    }
}

fn recovery_retirer(
    trace: Arc<Mutex<Vec<&'static str>>>,
    result: Result<(), CommandRetirementClientError>,
) -> CommandRetirer<RecoveryBus> {
    CommandRetirer::new(
        RecoveryBus { trace, result },
        CommandRetirementConfig {
            stream: "ELITEA_RT_V1_AGENT".to_owned(),
            consumer: "elitea-agent-worker-v1".to_owned(),
        },
    )
    .expect("recovery retirer")
}

async fn pending_terminal_recovery() -> (
    tempfile::TempDir,
    AgentOutputPreflight,
    AcceptedTerminalOutputRecovery,
    ExecutionOutputFrameV1,
) {
    let (temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let empty = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let (fresh, output) = empty.into_parts();
    let mut spool = output.into_test_spool();
    let frame = terminal_frame(&fresh);
    spool.persist(frame.clone()).expect("durable terminal");
    drop(spool);
    let recovered = preflight.prepare(fresh).await.expect("terminal recovery");
    let AgentOutputPreflightOutcome::TerminalRecovery(recovery) = recovered else {
        panic!("durable terminal must route to recovery");
    };
    (temporary, preflight, *recovery, frame)
}

async fn pre_invocation_terminal_fixture(
    trace: Arc<Mutex<Vec<&'static str>>>,
) -> (
    tempfile::TempDir,
    Arc<AgentControlClient<RecoveryControl>>,
    PreInvocationTerminal,
    InvocationAdmission,
) {
    pre_invocation_terminal_fixture_with_policy(trace, None, []).await
}

async fn pre_invocation_terminal_fixture_with_policy(
    trace: Arc<Mutex<Vec<&'static str>>>,
    renew_fail_after: Option<usize>,
    observe_states: impl IntoIterator<Item = DesiredExecutionStateV1>,
) -> (
    tempfile::TempDir,
    Arc<AgentControlClient<RecoveryControl>>,
    PreInvocationTerminal,
    InvocationAdmission,
) {
    let (temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let empty = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let control =
        recovery_control_with_policy(Arc::clone(&trace), false, renew_fail_after, observe_states);
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let outcome = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &InvalidAgentInput { trace },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("pre-invocation terminal");
    let AgentPreparationOutcome::PreInvocationTerminal(terminal) = outcome else {
        panic!("invalid input must produce a pre-invocation terminal");
    };
    (temporary, control, *terminal, admission)
}

fn lease_config() -> ClaimLeaseMonitorConfig {
    ClaimLeaseMonitorConfig::new(Duration::from_secs(10)).expect("lease config")
}

fn recovery_config(max_output_sessions: usize) -> AgentTerminalRecoveryConfig {
    AgentTerminalRecoveryConfig::new(max_output_sessions).expect("recovery config")
}

fn progress_frame(
    fresh: &FreshAgentDelivery,
    fence: ExecutionFenceV1,
    sequence: u64,
    claim_handoff_watermark: u64,
) -> ExecutionOutputFrameV1 {
    let identity = fresh.spool_identity();
    let event = decode_current_node_event_json(
        br#"{"type":"agent_response","content":"durable progress"}"#,
    )
    .expect("valid current NodeEvent");
    let event_bytes = event.encode_to_vec();
    ExecutionOutputFrameV1 {
        output_schema_revision: OUTPUT_SCHEMA_REVISION.to_owned(),
        stream_id: format!("{}:{}", identity.execution_id, identity.generation),
        identity: Some(ExecutionIdentityV1 {
            tenant_id: identity.tenant_id,
            resource_project_id: identity.resource_project_id,
            projection_project_id: identity.projection_project_id,
            command_id: identity.command_id,
            execution_id: identity.execution_id,
            generation: identity.generation,
        }),
        fence: Some(fence),
        logical_output_id: format!("node-event:execution-1:{sequence}"),
        event_id: format!("command-1:{sequence}"),
        sequence,
        claim_handoff_watermark,
        event_type: ExecutionOutputEventTypeV1::NodeEvent as i32,
        occurred_at_unix_millis: NOW,
        payload_digest: Some(DigestV1 {
            algorithm: DigestAlgorithmV1::Sha256 as i32,
            value: digest::digest(&digest::SHA256, &event_bytes)
                .as_ref()
                .to_vec(),
        }),
        terminal: false,
        settlement_proposal: None,
        payload: Some(execution_output_frame_v1::Payload::NodeEvent(event)),
    }
}

fn terminal_frame(fresh: &FreshAgentDelivery) -> ExecutionOutputFrameV1 {
    let identity = fresh.spool_identity();
    let claim = claim_response();
    let receipt = claim.receipt.expect("claim receipt");
    let input_bundle_digest = receipt
        .input_bundle_ref
        .as_ref()
        .and_then(|reference| reference.digest.clone())
        .expect("claim input bundle digest");
    let request = receipt
        .input_bundle
        .as_ref()
        .and_then(|bundle| bundle.entries.first())
        .expect("claim request entry");
    let request_digest = request
        .content
        .as_ref()
        .and_then(|content| content.digest.clone())
        .expect("claim request digest");
    let request_version = request.immutable_version.clone();
    let mut frame =
        ExecutionOutputFrameV1::decode(output_bytes("completed_output_frame").as_slice())
            .expect("Python terminal output fixture");
    frame.stream_id = format!("{}:{}", identity.execution_id, identity.generation);
    frame.identity = Some(ExecutionIdentityV1 {
        tenant_id: identity.tenant_id,
        resource_project_id: identity.resource_project_id,
        projection_project_id: identity.projection_project_id,
        command_id: identity.command_id,
        execution_id: identity.execution_id,
        generation: identity.generation,
    });
    frame.fence = receipt.fence;
    frame.claim_handoff_watermark = fresh.claim_handoff_watermark();
    let Some(execution_output_frame_v1::Payload::AgentExecution(result)) = frame.payload.as_mut()
    else {
        panic!("terminal agent result");
    };
    result.input_bundle_digest = Some(input_bundle_digest);
    result.request_immutable_version = request_version;
    result.request_content_digest = Some(request_digest);
    let payload_digest = DigestV1 {
        algorithm: DigestAlgorithmV1::Sha256 as i32,
        value: digest::digest(&digest::SHA256, &result.encode_to_vec())
            .as_ref()
            .to_vec(),
    };
    frame.payload_digest = Some(payload_digest.clone());
    frame
        .settlement_proposal
        .as_mut()
        .expect("terminal settlement proposal")
        .terminal_payload_digest = Some(payload_digest);
    frame
}

#[derive(Clone, Copy)]
enum LiveProgressAction {
    Acknowledge,
    PersistThenUnavailable,
    PersistChangedFrameThenUnavailable,
    AuthorizationFailed,
    RejectCancellation,
    RejectFrame,
    RetainAcknowledgementThenWait,
}

#[derive(Clone, Copy)]
enum ReplayProgressAction {
    Acknowledge,
    AuthorizationFailed,
    RetainAcknowledgementThenWait,
    /// Main refuses the exact frame (`PROTOCOL_VIOLATION`).
    RejectFrame,
    /// Main reports that the stop won before the frame became durable.
    RejectCancelled,
}

struct FakeProgressState {
    live_actions: Mutex<VecDeque<LiveProgressAction>>,
    replay_actions: Mutex<VecDeque<ReplayProgressAction>>,
    connects: AtomicUsize,
    sends: AtomicUsize,
    replays: AtomicUsize,
    live_closes: AtomicUsize,
    replay_closes: AtomicUsize,
    frames: Mutex<Vec<ExecutionOutputFrameV1>>,
    /// How the publisher gathers text deltas (off unless a test says so).
    batching: Mutex<DeltaBatching>,
    /// Frames the publisher sent ahead of their spool write.
    deferred: AtomicUsize,
    live_started: Semaphore,
    live_release: Semaphore,
    replay_started: Semaphore,
    replay_release: Semaphore,
}

impl FakeProgressState {
    fn new(
        live_actions: impl IntoIterator<Item = LiveProgressAction>,
        replay_actions: impl IntoIterator<Item = ReplayProgressAction>,
    ) -> Arc<Self> {
        Arc::new(Self {
            live_actions: Mutex::new(live_actions.into_iter().collect()),
            replay_actions: Mutex::new(replay_actions.into_iter().collect()),
            connects: AtomicUsize::new(0),
            sends: AtomicUsize::new(0),
            replays: AtomicUsize::new(0),
            live_closes: AtomicUsize::new(0),
            replay_closes: AtomicUsize::new(0),
            frames: Mutex::new(Vec::new()),
            batching: Mutex::new(DeltaBatching::OFF),
            deferred: AtomicUsize::new(0),
            live_started: Semaphore::new(0),
            live_release: Semaphore::new(0),
            replay_started: Semaphore::new(0),
            replay_release: Semaphore::new(0),
        })
    }
}

#[derive(Clone)]
struct FakeProgressConnector {
    state: Arc<FakeProgressState>,
}

struct FakeProgressSession {
    prepared: Option<PreparedOutputSpool>,
    state: Arc<FakeProgressState>,
    retained: Mutex<Option<ProgressReplayDecision>>,
}

#[async_trait]
impl AgentProgressSession for FakeProgressSession {
    async fn publish_progress_deferred(
        &mut self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<ProgressReplayDecision, OutputGrpcError> {
        self.state.deferred.fetch_add(1, Ordering::SeqCst);
        self.publish_progress(frame).await
    }

    async fn publish_progress(
        &mut self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<ProgressReplayDecision, OutputGrpcError> {
        self.state.sends.fetch_add(1, Ordering::SeqCst);
        self.state
            .frames
            .lock()
            .expect("progress frames")
            .push(frame.clone());
        let action = self
            .state
            .live_actions
            .lock()
            .expect("live actions")
            .pop_front()
            .expect("scripted live progress action");
        match action {
            LiveProgressAction::Acknowledge => Ok(ProgressReplayDecision::Acknowledged(
                test_acknowledged_progress(frame).expect("synthetic live progress ACK"),
            )),
            LiveProgressAction::PersistThenUnavailable => {
                self.prepared
                    .as_mut()
                    .expect("fresh prepared spool")
                    .persist(frame.clone())?;
                Err(OutputGrpcError::Unavailable(
                    "the scripted live progress stream is unavailable",
                ))
            }
            LiveProgressAction::PersistChangedFrameThenUnavailable => {
                let mut changed = frame.clone();
                changed.occurred_at_unix_millis += 1;
                self.prepared
                    .as_mut()
                    .expect("fresh prepared spool")
                    .persist(changed)?;
                Err(OutputGrpcError::Unavailable(
                    "the scripted changed progress stream is unavailable",
                ))
            }
            LiveProgressAction::AuthorizationFailed => Err(OutputGrpcError::Protocol(
                OutputProtocolError::AuthorizationFailed(
                    "the scripted progress session is not authorized",
                ),
            )),
            LiveProgressAction::RejectCancellation => Ok(ProgressReplayDecision::Rejected(
                test_rejected_progress(frame, ProgressRejectionWinner::Cancelled)
                    .expect("synthetic progress rejection"),
            )),
            LiveProgressAction::RejectFrame => Ok(ProgressReplayDecision::Rejected(
                test_rejected_progress(frame, ProgressRejectionWinner::FrameRefused)
                    .expect("synthetic frame refusal"),
            )),
            LiveProgressAction::RetainAcknowledgementThenWait => {
                *self.retained.lock().expect("retained progress decision") =
                    Some(ProgressReplayDecision::Acknowledged(
                        test_acknowledged_progress(frame).expect("synthetic retained progress ACK"),
                    ));
                self.state.live_started.add_permits(1);
                self.state
                    .live_release
                    .acquire()
                    .await
                    .expect("live progress release")
                    .forget();
                self.retained
                    .lock()
                    .expect("retained progress decision")
                    .take()
                    .ok_or(OutputGrpcError::Unavailable(
                        "the scripted retained progress decision is unavailable",
                    ))
            }
        }
    }

    fn take_progress_decision(
        &self,
        _frame: &ExecutionOutputFrameV1,
    ) -> Result<Option<ProgressReplayDecision>, OutputGrpcError> {
        Ok(self
            .retained
            .lock()
            .map_err(|_| {
                OutputGrpcError::Unavailable(
                    "the scripted retained progress decision is unavailable",
                )
            })?
            .take())
    }

    async fn close(&mut self) -> Result<(), OutputGrpcError> {
        self.state.live_closes.fetch_add(1, Ordering::SeqCst);
        Ok(())
    }
}

struct FakeProgressReplaySession {
    prepared: Option<PreparedOutputSpool>,
    expected: ExecutionOutputFrameV1,
    state: Arc<FakeProgressState>,
    action: ReplayProgressAction,
    retained: Option<ProgressReplayDecision>,
}

#[async_trait]
impl AgentProgressReplaySession for FakeProgressReplaySession {
    async fn wait(&mut self) -> Result<ProgressReplayDecision, OutputGrpcError> {
        if self.retained.is_none() {
            if matches!(self.action, ReplayProgressAction::AuthorizationFailed) {
                return Err(OutputGrpcError::Protocol(
                    OutputProtocolError::AuthorizationFailed(
                        "the scripted progress replay is not authorized",
                    ),
                ));
            }
            let prepared = self.prepared.as_mut().ok_or(OutputGrpcError::Unavailable(
                "the scripted replay spool is unavailable",
            ))?;
            assert!(prepared.replays(&self.expected));
            if let ReplayProgressAction::RejectFrame | ReplayProgressAction::RejectCancelled =
                self.action
            {
                let winner = if matches!(self.action, ReplayProgressAction::RejectFrame) {
                    ProgressRejectionWinner::FrameRefused
                } else {
                    ProgressRejectionWinner::Cancelled
                };
                return Ok(ProgressReplayDecision::Rejected(
                    test_rejected_progress(&self.expected, winner)
                        .expect("synthetic bound rejection"),
                ));
            }
            prepared.reconcile_pending_through(self.expected.sequence)?;
            self.retained = Some(ProgressReplayDecision::Acknowledged(
                test_acknowledged_progress(&self.expected)
                    .expect("synthetic restored progress ACK"),
            ));
            if matches!(
                self.action,
                ReplayProgressAction::RetainAcknowledgementThenWait
            ) {
                self.state.replay_started.add_permits(1);
                self.state
                    .replay_release
                    .acquire()
                    .await
                    .expect("replay progress release")
                    .forget();
            }
        }
        self.retained.take().ok_or(OutputGrpcError::Unavailable(
            "the scripted replay decision is unavailable",
        ))
    }

    async fn close(&mut self) -> Result<(), OutputGrpcError> {
        self.state.replay_closes.fetch_add(1, Ordering::SeqCst);
        Ok(())
    }
}

#[async_trait]
impl AgentProgressConnector for FakeProgressConnector {
    type Session = FakeProgressSession;
    type Replay = FakeProgressReplaySession;

    fn delta_batching(&self) -> DeltaBatching {
        *self.state.batching.lock().expect("batching")
    }

    async fn connect_progress(
        &self,
        prepared: PreparedOutputSpool,
    ) -> Result<Self::Session, OutputGrpcError> {
        assert_eq!(prepared.pending_frame_count(), 0);
        self.state.connects.fetch_add(1, Ordering::SeqCst);
        Ok(FakeProgressSession {
            prepared: Some(prepared),
            state: Arc::clone(&self.state),
            retained: Mutex::new(None),
        })
    }

    async fn start_progress_replay(
        &self,
        prepared: PreparedOutputSpool,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<Self::Replay, OutputGrpcError> {
        assert_eq!(prepared.pending_frame_count(), 1);
        assert!(prepared.replays(expected));
        self.state.replays.fetch_add(1, Ordering::SeqCst);
        let action = self
            .state
            .replay_actions
            .lock()
            .expect("replay actions")
            .pop_front()
            .expect("scripted replay progress action");
        Ok(FakeProgressReplaySession {
            prepared: Some(prepared),
            expected: expected.clone(),
            state: Arc::clone(&self.state),
            action,
            retained: None,
        })
    }
}

#[async_trait]
impl AgentTerminalReplay for FakeProgressConnector {
    async fn replay_terminal(
        &self,
        mut spool: PreparedOutputSpool,
        verified: &crate::protocol::command::VerifiedAgentCommand,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<DurablyAckedTerminal, OutputGrpcError> {
        assert_eq!(spool.pending_frame_count(), 1);
        assert!(spool.replays(expected));
        self.state
            .frames
            .lock()
            .expect("progress frames")
            .push(expected.clone());
        spool.reconcile_pending_through(expected.sequence)?;
        test_acknowledged_terminal(verified, expected)
    }
}

struct ImmediateTextAgent;

#[async_trait]
impl Agent for ImmediateTextAgent {
    fn name(&self) -> &'static str {
        "root-agent"
    }

    fn description(&self) -> &'static str {
        "native lifecycle fixture"
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        &[]
    }

    async fn run(&self, context: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        let mut event = Event::with_id("llm-1", context.invocation_id());
        event.timestamp = Utc
            .timestamp_millis_opt(NOW + 1)
            .single()
            .expect("valid fixture time");
        event.author = self.name().to_owned();
        event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::Text {
                text: "hello".to_owned(),
            }],
        });
        event.llm_response.partial = false;
        event.llm_response.turn_complete = true;
        event.llm_response.finish_reason = Some(FinishReason::Stop);
        Ok(Box::pin(stream::iter([Ok(event)])))
    }
}

struct SensitiveInterruptAgent;

#[async_trait]
impl Agent for SensitiveInterruptAgent {
    fn name(&self) -> &'static str {
        "root-agent"
    }

    fn description(&self) -> &'static str {
        "sensitive interrupt lifecycle fixture"
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        &[]
    }

    async fn run(&self, context: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        let invocation_id = context.invocation_id().to_owned();
        let arguments = json!({"value": 21, "api_token": "never-publish"});
        let mut call = Event::with_id("llm-sensitive", &invocation_id);
        call.timestamp = Utc
            .timestamp_millis_opt(NOW + 1)
            .single()
            .expect("valid fixture time");
        call.author = self.name().to_owned();
        call.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "double".to_owned(),
                args: arguments.clone(),
                id: Some("call-sensitive".to_owned()),
                thought_signature: None,
            }],
        });
        call.llm_response.partial = false;
        call.llm_response.turn_complete = true;
        call.llm_response.finish_reason = Some(FinishReason::Stop);

        let mut interrupt = Event::with_id("confirm-sensitive", invocation_id);
        interrupt.timestamp = Utc
            .timestamp_millis_opt(NOW + 2)
            .single()
            .expect("valid fixture time");
        interrupt.author = self.name().to_owned();
        interrupt.llm_response.interrupted = true;
        interrupt.llm_response.turn_complete = true;
        interrupt.actions.tool_confirmation = Some(ToolConfirmationRequest {
            tool_name: "double".to_owned(),
            function_call_id: Some("call-sensitive".to_owned()),
            args: arguments,
        });
        Ok(Box::pin(stream::iter([Ok(call), Ok(interrupt)])))
    }
}

struct GatedTextAgent {
    started: Arc<Notify>,
    release: Arc<Semaphore>,
}

#[async_trait]
impl Agent for GatedTextAgent {
    fn name(&self) -> &'static str {
        "root-agent"
    }

    fn description(&self) -> &'static str {
        "gated native lifecycle fixture"
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        &[]
    }

    async fn run(&self, context: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        let started = Arc::clone(&self.started);
        let release = Arc::clone(&self.release);
        let invocation_id = context.invocation_id().to_owned();
        Ok(Box::pin(stream::unfold(
            Some((started, release, invocation_id)),
            |state| async move {
                let (started, release, invocation_id) = state?;
                started.notify_one();
                release.acquire().await.ok()?.forget();
                let mut event = Event::with_id("llm-1", invocation_id);
                event.timestamp = Utc
                    .timestamp_millis_opt(NOW + 1)
                    .single()
                    .expect("valid fixture time");
                event.author = "root-agent".to_owned();
                event.llm_response.content = Some(Content {
                    role: "model".to_owned(),
                    parts: vec![Part::Text {
                        text: "hello".to_owned(),
                    }],
                });
                event.llm_response.partial = false;
                event.llm_response.turn_complete = true;
                event.llm_response.finish_reason = Some(FinishReason::Stop);
                Some((Ok(event), None))
            },
        )))
    }
}

struct FixedCompletion;

#[async_trait]
impl NativeAgentCompletionSelector for FixedCompletion {
    async fn select(self) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError> {
        Ok(CompletedAgentBrowserOutput::fixture("hello"))
    }

    async fn select_static_pause(
        self,
    ) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError> {
        self.select().await
    }
}

struct TestNativeAssembler {
    trace: Arc<Mutex<Vec<&'static str>>>,
    agent: Arc<dyn Agent>,
    sensitive: bool,
}

struct GatedNativeAssembler {
    started: Arc<Notify>,
}

#[async_trait]
impl NativeAgentAssembler for GatedNativeAssembler {
    type Completion = FixedCompletion;

    async fn assemble(
        &self,
        _assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        self.started.notify_one();
        std::future::pending().await
    }
}

#[async_trait]
impl NativeAgentAssembler for TestNativeAssembler {
    type Completion = FixedCompletion;

    async fn assemble(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        let request = assembly.request();
        self.trace.lock().expect("trace").push(match request.kind {
            AgentExecutionKind::Application => "assemble_application",
            AgentExecutionKind::Adhoc => "assemble_adhoc",
        });
        let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
        sessions
            .create(CreateRequest {
                app_name: "elitea".to_owned(),
                user_id: "user-1".to_owned(),
                session_id: Some("session-1".to_owned()),
                state: HashMap::new(),
            })
            .await
            .map_err(|_| {
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::DependencyUnavailable,
                    "the test session could not be created",
                )
            })?;
        let runner = Runner::builder()
            .app_name("elitea")
            .agent(Arc::clone(&self.agent))
            .session_service(sessions)
            .build()
            .map_err(|_| {
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::InvalidConfiguration,
                    "the test native runner is invalid",
                )
            })?;
        let invocation = NativeAgentInvocation::new(
            runner,
            UserId::new("user-1").map_err(|_| {
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::InvalidConfiguration,
                    "the test native user is invalid",
                )
            })?,
            SessionId::new("session-1").map_err(|_| {
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::InvalidConfiguration,
                    "the test native session is invalid",
                )
            })?,
            Content::new("user").with_text("hello"),
        );
        let application_details = match request.kind {
            AgentExecutionKind::Application => {
                json!({"id": 11, "version_id": "00000000-0000-0000-0000-000000000022"})
            }
            AgentExecutionKind::Adhoc => json!({}),
        };
        let projection = AgentEventProjectionContext::fixture(application_details);
        let projector = if self.sensitive {
            AgentEventProjector::with_sensitive_tools(projection, sensitive_catalog_fixture())
        } else {
            AgentEventProjector::new(projection)
        }
        .map_err(|_| {
            NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                "the test event projector is invalid",
            )
        })?;
        Ok(AssembledNativeAgentInvocation::new(
            invocation,
            projector,
            FixedCompletion,
        ))
    }
}

fn sensitive_catalog_fixture() -> SensitiveToolCatalog {
    let runtime = json!({"toolkit_security": {
        "sensitive_tools": {"fixture": ["double"]},
        "sensitive_action_company_name": "Example Org"
    }});
    let policy = ToolAdmissionPolicy::from_runtime_config(
        runtime.as_object().expect("runtime security dictionary"),
    )
    .expect("runtime policy");
    SensitiveToolCatalog::fixture(
        "double",
        policy
            .sensitive_tool("fixture", "Fixture Tools", "double")
            .expect("sensitive fixture policy"),
        false,
    )
    .expect("sensitive fixture catalog")
}

async fn fresh_progress_publisher(
    state: Arc<FakeProgressState>,
    max_output_sessions: usize,
) -> (
    tempfile::TempDir,
    crate::protocol::command::VerifiedAgentCommand,
    FreshAgentProgressPublisher<FakeProgressConnector>,
) {
    fresh_progress_publisher_with_handoff(state, max_output_sessions, None).await
}

async fn fresh_progress_publisher_with_handoff(
    state: Arc<FakeProgressState>,
    max_output_sessions: usize,
    handoff: Option<u64>,
) -> (
    tempfile::TempDir,
    crate::protocol::command::VerifiedAgentCommand,
    FreshAgentProgressPublisher<FakeProgressConnector>,
) {
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh())
        .await
        .expect("fresh progress preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new progress spool must be empty");
    };
    let (fresh, output) = empty.into_parts();
    let (_delivery, verified, claim) = fresh.into_parts();
    let authority = match handoff {
        Some(handoff) => test_agent_output_authority_with_handoff(claim, handoff),
        None => test_agent_output_authority(claim),
    };
    let cursor = authority
        .into_output_cursor(&verified)
        .expect("claim-bound output cursor");
    let result_binding = crate::agents::result::AgentResultBinding::from_input_binding(
        &crate::agents::AgentInputBinding {
            input_bundle_id: "bundle-1".to_owned(),
            input_bundle_digest: [0x41; 32],
            request_entry_id: "request.json".to_owned(),
            request_immutable_version: "version-1".to_owned(),
            request_content_digest: [0x42; 32],
        },
    );
    let publisher = FreshAgentProgressPublisher::new(
        cursor,
        result_binding,
        output,
        FakeProgressConnector { state },
        AgentProgressPublisherConfig::new(max_output_sessions).expect("progress publisher config"),
    );
    (temporary, verified, publisher)
}

fn browser_progress(content: &'static str) -> crate::protocol::elitea::runtime::v1::NodeEventV1 {
    let raw = format!(r#"{{"type":"agent_response","content":"{content}"}}"#);
    decode_current_node_event_json(raw.as_bytes()).expect("valid browser progress event")
}

fn browser_full_message(
    content: &'static str,
) -> crate::protocol::elitea::runtime::v1::NodeEventV1 {
    let raw = format!(r#"{{"type":"full_message","content":"{content}"}}"#);
    decode_current_node_event_json(raw.as_bytes()).expect("valid full message event")
}

fn browser_hitl_interrupt() -> crate::protocol::elitea::runtime::v1::NodeEventV1 {
    decode_current_node_event_json(
        br#"{"type":"agent_hitl_interrupt","content":"approval required"}"#,
    )
    .expect("valid HITL interrupt event")
}

fn browser_authorization_card(
    interrupt_id: &str,
    tool_call_id: &str,
    parent_name: &str,
    parent_call_id: &str,
) -> crate::protocol::elitea::runtime::v1::NodeEventV1 {
    let raw = json!({
        "type": "mcp_authorization_required",
        "content": "Toolkit authorization is required.",
        "response_metadata": {
            "thread_id": "thread-1",
            "guardrail_type": "mcp_auth",
            "interrupt_id": interrupt_id,
            "tool_call_id": tool_call_id,
            "tool_name": "search_records",
            "toolkit_name": "Customer Records",
            "toolkit_type": "openapi",
            "server_url": "https://records.example.invalid/api",
            "parent_agent_name": parent_name,
            "parent_agent_call_id": parent_call_id,
            "parent_agent_path": [{"name": parent_name, "call_id": parent_call_id}],
            "available_actions": ["authorize", "skip"],
            "resume_strategy": "root"
        }
    });
    decode_current_node_event_json(&serde_json::to_vec(&raw).expect("authorization browser JSON"))
        .expect("valid authorization browser event")
}

#[test]
fn progress_session_budget_matches_the_deployed_v1_bounds() {
    assert!(AgentProgressPublisherConfig::new(1).is_ok());
    assert!(AgentProgressPublisherConfig::new(8).is_ok());
    for invalid in [0, 9] {
        let error = AgentProgressPublisherConfig::new(invalid)
            .expect_err("progress session budget must be bounded");
        assert_eq!(error.code(), "agent_progress.invalid_configuration");
        assert!(!error.retryable());
    }
}

#[tokio::test]
async fn fresh_progress_keeps_one_live_session_across_exact_acked_events() {
    let state = FakeProgressState::new(
        [
            LiveProgressAction::Acknowledge,
            LiveProgressAction::Acknowledge,
        ],
        [],
    );
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;

    let first = publisher
        .publish(&verified, browser_progress("first"), NOW)
        .await
        .expect("first progress ACK");
    let second = publisher
        .publish(&verified, browser_progress("second"), NOW + 1)
        .await
        .expect("second progress ACK");

    assert_eq!(
        first,
        AgentProgressPublishOutcome::Acknowledged { sequence: 5 }
    );
    assert_eq!(
        second,
        AgentProgressPublishOutcome::Acknowledged { sequence: 6 }
    );
    assert_eq!(state.connects.load(Ordering::SeqCst), 1);
    assert_eq!(state.sends.load(Ordering::SeqCst), 2);
    assert_eq!(state.replays.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn acked_full_message_binds_the_exact_canonical_browser_bytes() {
    let state = FakeProgressState::new([LiveProgressAction::Acknowledge], []);
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;
    let full_message = browser_full_message("final answer");
    let browser_json = crate::protocol::node_event::encode_current_node_event_json(&full_message)
        .expect("canonical full message JSON");
    let expected_digest = digest::digest(&digest::SHA256, &browser_json);

    let outcome = publisher
        .publish_full_message(&verified, full_message, NOW)
        .await
        .expect("durable full message ACK");
    assert_eq!(
        outcome,
        AgentProgressPublishOutcome::Acknowledged { sequence: 5 }
    );
    let later = publisher
        .publish(&verified, browser_progress("must not follow"), NOW + 1)
        .await
        .expect_err("full_message must remain the last progress event");
    assert_eq!(later.code(), "agent_progress.invalid_state");

    let artifact = publisher
        .into_test_acked_full_message()
        .expect("ACKed full message artifact proof");
    assert_eq!(
        artifact.artifact_id,
        format!(
            "node-event:{}:full-message",
            verified.command().execution_id
        )
    );
    assert_eq!(artifact.byte_length, browser_json.len() as u64);
    assert_eq!(artifact.digest.as_slice(), expected_digest.as_ref());
    assert_eq!(
        artifact.immutable_version,
        format!("sha256:{}", hex_lower(expected_digest.as_ref()))
    );
}

#[tokio::test]
async fn acked_sensitive_interrupt_mints_only_paused_hitl_result_authority() {
    let state = FakeProgressState::new([LiveProgressAction::Acknowledge], []);
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;
    let event = browser_hitl_interrupt();
    let browser_json = crate::protocol::node_event::encode_current_node_event_json(&event)
        .expect("canonical HITL JSON");

    let outcome = publisher
        .publish_result_event(&verified, event, NOW)
        .await
        .expect("durable HITL ACK");
    assert_eq!(
        outcome,
        AgentProgressPublishOutcome::Acknowledged { sequence: 5 }
    );
    let (terminal_state, artifact) = publisher
        .into_test_acked_result()
        .expect("ACKed HITL result proof");
    assert_eq!(terminal_state, AgentTerminalState::PausedHitl);
    assert_eq!(
        artifact.artifact_id,
        format!(
            "node-event:{}:hitl-interrupt",
            verified.command().execution_id
        )
    );
    assert_eq!(artifact.byte_length, browser_json.len() as u64);
}

#[tokio::test]
async fn acked_authorization_aggregate_mints_only_paused_authorization_result_authority() {
    let state = FakeProgressState::new([LiveProgressAction::Acknowledge], []);
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;
    let event = browser_authorization_card("auth-1", "call-1", "resolver", "parent-1");

    let outcome = publisher
        .publish_result_event(&verified, event, NOW)
        .await
        .expect("durable authorization aggregate ACK");
    assert_eq!(
        outcome,
        AgentProgressPublishOutcome::Acknowledged { sequence: 5 }
    );
    let (terminal_state, artifact) = publisher
        .into_test_acked_result()
        .expect("ACKed authorization result proof");
    assert_eq!(terminal_state, AgentTerminalState::PausedMcpAuth);
    assert_eq!(
        artifact.artifact_id,
        format!(
            "node-event:{}:mcp-authorization-required",
            verified.command().execution_id
        )
    );
}

#[test]
fn parallel_authorization_cards_aggregate_exact_ids_calls_and_hierarchy_in_order() {
    let first = browser_authorization_card("auth-1", "call-1", "resolver", "parent-1");
    let second = browser_authorization_card("auth-2", "call-2", "resolver", "parent-2");
    let mut pauses = AgentPauseAccumulator::default();
    assert!(pauses.observe(&first).expect("first authorization card"));
    assert!(pauses.observe(&second).expect("second authorization card"));

    let aggregate = pauses.finish().expect("authorization aggregate");
    assert!(matches!(
        aggregate.selection,
        super::output_delivery::FreshAgentTerminalSelection::PausedMcpAuth
    ));
    let metadata: serde_json::Value = serde_json::from_slice(&aggregate.event.response_metadata)
        .expect("aggregate authorization metadata");
    let requests = metadata["authorization_requests"]
        .as_array()
        .expect("authorization requests");
    assert_eq!(requests.len(), 2);
    assert_eq!(requests[0]["interrupt_id"], "auth-1");
    assert_eq!(requests[0]["tool_call_id"], "call-1");
    assert_eq!(requests[0]["parent_agent_call_id"], "parent-1");
    assert_eq!(requests[1]["interrupt_id"], "auth-2");
    assert_eq!(requests[1]["tool_call_id"], "call-2");
    assert_eq!(requests[1]["parent_agent_call_id"], "parent-2");
    assert_eq!(metadata["interrupt_id"], "auth-2");
    assert_eq!(metadata["tool_call_id"], "call-2");
}

fn fanout_park_event() -> crate::protocol::elitea::runtime::v1::NodeEventV1 {
    decode_current_node_event_json(
        &serde_json::to_vec(&json!({
            "type": "agent_hitl_interrupt",
            "content": "",
            "response_metadata": {
                "thread_id": "thread-1",
                "chat_project_id": 7,
                "fanout_parked_v1": {"open_interrupts": 3}
            }
        }))
        .expect("park browser JSON"),
    )
    .expect("park browser event")
}

/// A fixed Parallel's park is the run's sole pause terminal, passed through
/// exactly as projected (browser finding 2026-10-27: it was refused as
/// `agent_pause.invalid_state` because it carries no legacy card).
#[test]
fn a_fanout_park_is_the_sole_paused_terminal_and_never_mixes_with_a_legacy_card() {
    let park = fanout_park_event();
    let mut pauses = AgentPauseAccumulator::default();
    assert!(pauses.observe(&park).expect("park terminal"));
    let aggregate = pauses.finish().expect("park aggregate");
    assert!(matches!(
        aggregate.selection,
        super::output_delivery::FreshAgentTerminalSelection::PausedHitl
    ));
    assert_eq!(aggregate.event.response_metadata, park.response_metadata);

    let legacy = decode_current_node_event_json(
        &serde_json::to_vec(&json!({
            "type": "agent_hitl_interrupt",
            "content": "approval required",
            "response_metadata": {"hitl_interrupts": [{"interrupt_id": "s-1"}]}
        }))
        .expect("legacy browser JSON"),
    )
    .expect("legacy browser event");
    let authorization = browser_authorization_card("auth-1", "call-1", "resolver", "parent-1");
    for second in [&legacy, &authorization, &park] {
        let mut pauses = AgentPauseAccumulator::default();
        assert!(pauses.observe(&park).expect("park terminal"));
        assert!(pauses.observe(second).is_err());
    }
    let mut pauses = AgentPauseAccumulator::default();
    assert!(pauses.observe(&legacy).expect("legacy card"));
    assert!(pauses.observe(&park).is_err());
}

#[test]
fn mixed_guardrail_cards_preserve_both_sets_under_hitl_terminal_authority() {
    let sensitive = decode_current_node_event_json(
        &serde_json::to_vec(&json!({
            "type": "agent_hitl_interrupt",
            "content": "approval required",
            "response_metadata": {
                "hitl_interrupts": [{
                    "interrupt_id": "sensitive-1",
                    "tool_call_id": "sensitive-call-1"
                }]
            }
        }))
        .expect("sensitive browser JSON"),
    )
    .expect("sensitive browser event");
    let authorization = browser_authorization_card("auth-1", "call-1", "resolver", "parent-1");
    let mut pauses = AgentPauseAccumulator::default();
    assert!(pauses.observe(&sensitive).expect("sensitive card"));
    assert!(pauses.observe(&authorization).expect("authorization card"));

    let aggregate = pauses.finish().expect("mixed guards aggregate");
    assert!(matches!(
        aggregate.selection,
        super::output_delivery::FreshAgentTerminalSelection::PausedHitl
    ));
    assert_eq!(aggregate.event.r#type, "agent_hitl_interrupt");
    let metadata: serde_json::Value =
        serde_json::from_slice(&aggregate.event.response_metadata).unwrap();
    assert_eq!(
        metadata["hitl_interrupts"][0]["interrupt_id"],
        "sensitive-1"
    );
    assert_eq!(
        metadata["authorization_requests"][0]["interrupt_id"],
        "auth-1"
    );
    assert_eq!(
        metadata["authorization_requests"][0]["parent_agent_call_id"],
        "parent-1"
    );
    assert_eq!(metadata["interrupt_id"], "auth-1");
}

#[tokio::test]
async fn generic_or_unacknowledged_progress_cannot_mint_a_completed_terminal() {
    let state = FakeProgressState::new([LiveProgressAction::PersistThenUnavailable], []);
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 1).await;

    let generic = publisher
        .publish(&verified, browser_full_message("wrong path"), NOW)
        .await
        .expect_err("generic progress cannot mint a result artifact");
    assert_eq!(generic.code(), "agent_progress.invalid_state");
    publisher
        .publish_full_message(&verified, browser_full_message("not ACKed"), NOW)
        .await
        .expect_err("transport uncertainty must retain the full message");
    assert!(publisher.into_test_acked_full_message().is_none());
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn restored_full_message_ack_retains_the_same_terminal_artifact_authority() {
    let state = FakeProgressState::new(
        [LiveProgressAction::PersistThenUnavailable],
        [ReplayProgressAction::Acknowledge],
    );
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;
    let outcome = publisher
        .publish_full_message(&verified, browser_full_message("restored result"), NOW)
        .await
        .expect("restored full message ACK");
    assert_eq!(
        outcome,
        AgentProgressPublishOutcome::Acknowledged { sequence: 5 }
    );
    assert!(publisher.into_test_acked_full_message().is_some());
    assert_eq!(state.replays.load(Ordering::SeqCst), 1);
}

fn hex_lower(bytes: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut output = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        output.push(char::from(HEX[usize::from(byte >> 4)]));
        output.push(char::from(HEX[usize::from(byte & 0x0f)]));
    }
    output
}

#[tokio::test]
async fn uncertain_live_progress_reopens_and_replays_the_exact_durable_frame() {
    let state = FakeProgressState::new(
        [LiveProgressAction::PersistThenUnavailable],
        [ReplayProgressAction::Acknowledge],
    );
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;

    let outcome = publisher
        .publish(&verified, browser_progress("recover me"), NOW)
        .await
        .expect("restored progress ACK");

    assert_eq!(
        outcome,
        AgentProgressPublishOutcome::Acknowledged { sequence: 5 }
    );
    assert_eq!(state.connects.load(Ordering::SeqCst), 1);
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
    assert_eq!(state.live_closes.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 1);
    assert_eq!(state.replay_closes.load(Ordering::SeqCst), 1);
    let frames = state.frames.lock().expect("progress frames");
    assert_eq!(frames.len(), 1);
    assert_eq!(frames[0].sequence, 5);
}

#[tokio::test]
async fn incomplete_output_chunks_survive_each_uncertain_ack_without_completion_authority() {
    let text = "é".repeat(10_000);
    let mut projector =
        AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
    let timestamp = Utc.timestamp_millis_opt(NOW).single().unwrap();
    projector.start(timestamp).unwrap();
    let mut partial = Event::with_id("partial-output", "invocation-1");
    partial.timestamp = timestamp;
    partial.author = "root-agent".to_owned();
    partial.llm_response.partial = true;
    partial.set_content(Content::new("model").with_text(&text));
    projector.project(&partial).unwrap();
    let batch: Vec<_> = projector
        .preserve_incomplete_output(timestamp)
        .unwrap()
        .into_iter()
        .collect();
    assert!(batch.len() > 2, "fixture must cross chunk boundaries");

    for interrupted in 0..batch.len() {
        let actions = (0..batch.len()).map(|index| {
            if index == interrupted {
                LiveProgressAction::PersistThenUnavailable
            } else {
                LiveProgressAction::Acknowledge
            }
        });
        let state = FakeProgressState::new(actions, [ReplayProgressAction::Acknowledge]);
        let (_temporary, verified, mut publisher) =
            fresh_progress_publisher(Arc::clone(&state), batch.len() + 1).await;
        for (index, event) in batch.iter().enumerate() {
            let outcome = publisher
                .publish(&verified, event.clone(), NOW)
                .await
                .unwrap();
            assert_eq!(
                outcome,
                AgentProgressPublishOutcome::Acknowledged {
                    sequence: 5 + u64::try_from(index).unwrap(),
                }
            );
        }
        assert_eq!(state.replays.load(Ordering::SeqCst), 1);
        let frames = state.frames.lock().unwrap();
        assert_eq!(frames.len(), batch.len());
        let mut restored = String::new();
        for (frame, expected) in frames.iter().zip(&batch) {
            let Some(execution_output_frame_v1::Payload::NodeEvent(actual)) =
                frame.payload.as_ref()
            else {
                panic!("partial output must remain a node event");
            };
            assert_eq!(
                actual, expected,
                "replay changes neither identity nor bytes"
            );
            assert!(!matches!(
                actual.r#type.as_str(),
                "full_message" | "agent_response" | "pipeline_finish"
            ));
            if actual.r#type == "partial_message" {
                let metadata: serde_json::Value =
                    serde_json::from_slice(&actual.response_metadata).unwrap();
                restored.push_str(metadata["thinking_steps"][0]["text"].as_str().unwrap());
            }
        }
        assert_eq!(restored, text);
        drop(frames);
        assert!(publisher.into_test_acked_full_message().is_none());
    }
}

#[tokio::test]
async fn changed_durable_progress_is_rejected_before_a_replay_session_starts() {
    let state = FakeProgressState::new(
        [LiveProgressAction::PersistChangedFrameThenUnavailable],
        [ReplayProgressAction::Acknowledge],
    );
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;

    let error = publisher
        .publish(&verified, browser_progress("bind exact bytes"), NOW)
        .await
        .expect_err("changed durable bytes must fail closed");

    assert_eq!(error.code(), "agent_output.invalid_durable_state");
    assert!(!error.retryable());
    assert_eq!(state.connects.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn nonretryable_live_failure_latches_without_a_second_attempt() {
    let state = FakeProgressState::new(
        [
            LiveProgressAction::AuthorizationFailed,
            LiveProgressAction::Acknowledge,
        ],
        [],
    );
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;

    let error = publisher
        .publish(&verified, browser_progress("fail closed"), NOW)
        .await
        .expect_err("authorization failure must fail closed");
    assert!(!error.retryable());
    let resumed = publisher
        .resume_pending()
        .await
        .expect_err("failed-closed progress must not retry");
    assert_eq!(resumed.code(), "agent_progress.invalid_state");
    assert_eq!(state.connects.load(Ordering::SeqCst), 1);
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn nonretryable_replay_failure_latches_without_a_second_replay() {
    let state = FakeProgressState::new(
        [LiveProgressAction::PersistThenUnavailable],
        [
            ReplayProgressAction::AuthorizationFailed,
            ReplayProgressAction::Acknowledge,
        ],
    );
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 3).await;

    let error = publisher
        .publish(&verified, browser_progress("replay fail closed"), NOW)
        .await
        .expect_err("replay authorization failure must fail closed");
    assert!(!error.retryable());
    let resumed = publisher
        .resume_pending()
        .await
        .expect_err("failed-closed replay must not retry");
    assert_eq!(resumed.code(), "agent_progress.invalid_state");
    assert_eq!(state.connects.load(Ordering::SeqCst), 1);
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn durable_ack_at_bigint_limit_cannot_be_resent_after_cursor_exhaustion() {
    let state = FakeProgressState::new([LiveProgressAction::Acknowledge], []);
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher_with_handoff(Arc::clone(&state), 2, Some(i64::MAX as u64 - 1))
            .await;

    let error = publisher
        .publish(&verified, browser_progress("last durable sequence"), NOW)
        .await
        .expect_err("the ACKed BIGINT ceiling must exhaust future output");
    assert_eq!(error.code(), "agent_progress.invalid_state");
    assert!(!error.retryable());
    let resumed = publisher
        .resume_pending()
        .await
        .expect_err("an ACKed exhausted frame must not be resent");
    assert_eq!(resumed.code(), "agent_progress.invalid_state");
    assert_eq!(state.connects.load(Ordering::SeqCst), 1);
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 0);
    assert_eq!(
        state.frames.lock().expect("progress frames")[0].sequence,
        i64::MAX as u64
    );
}

#[tokio::test]
async fn retryable_progress_exhaustion_never_exceeds_the_session_budget() {
    let state = FakeProgressState::new([LiveProgressAction::PersistThenUnavailable], []);
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 1).await;

    let first = publisher
        .publish(&verified, browser_progress("bounded retry"), NOW)
        .await
        .expect_err("one unavailable attempt must exhaust the budget");
    assert!(first.retryable());
    let second = publisher
        .resume_pending()
        .await
        .expect_err("exhausted publisher must retain the exact frame");
    assert!(second.retryable());
    assert_eq!(state.connects.load(Ordering::SeqCst), 1);
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn frame_bound_main_rejection_is_retained_without_resending() {
    let state = FakeProgressState::new([LiveProgressAction::RejectCancellation], []);
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 1).await;

    let outcome = publisher
        .publish(&verified, browser_progress("stop wins"), NOW)
        .await
        .expect("bound Main rejection");
    assert_eq!(
        outcome,
        AgentProgressPublishOutcome::Rejected { sequence: 5 }
    );
    assert_eq!(
        publisher
            .resume_pending()
            .await
            .expect("retained bound Main rejection"),
        AgentProgressPublishOutcome::Rejected { sequence: 5 }
    );
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn frame_refused_by_main_is_retained_as_a_rejection_and_never_resent() {
    let state = FakeProgressState::new([LiveProgressAction::RejectFrame], []);
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 3).await;
    let outcome = publisher
        .publish(&verified, browser_progress("malformed"), NOW)
        .await
        .expect("bound Main frame refusal is a rejection, not a loop");
    assert_eq!(
        outcome,
        AgentProgressPublishOutcome::Rejected { sequence: 5 }
    );
    // The exact rejected frame stays the sole replaceable one; nothing resends it.
    assert_eq!(
        publisher.resume_pending().await.expect("retained refusal"),
        AgentProgressPublishOutcome::Rejected { sequence: 5 }
    );
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn cancelled_live_wait_recovers_the_retained_ack_without_resending() {
    let state = FakeProgressState::new([LiveProgressAction::RetainAcknowledgementThenWait], []);
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;

    {
        let publish = publisher.publish(&verified, browser_progress("cancel wait"), NOW);
        tokio::pin!(publish);
        tokio::select! {
            permit = state.live_started.acquire() => {
                permit.expect("live progress started").forget();
            }
            result = &mut publish => {
                panic!("live progress unexpectedly completed: {}", result.is_ok());
            }
        }
    }

    let outcome = publisher
        .resume_pending()
        .await
        .expect("retained live progress ACK");
    assert_eq!(
        outcome,
        AgentProgressPublishOutcome::Acknowledged { sequence: 5 }
    );
    assert_eq!(state.connects.load(Ordering::SeqCst), 1);
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 0);
    assert_eq!(state.live_closes.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn cancelled_replay_wait_resumes_the_same_owned_replay_session() {
    let state = FakeProgressState::new(
        [LiveProgressAction::PersistThenUnavailable],
        [ReplayProgressAction::RetainAcknowledgementThenWait],
    );
    let (_temporary, verified, mut publisher) =
        fresh_progress_publisher(Arc::clone(&state), 2).await;

    {
        let publish = publisher.publish(&verified, browser_progress("replay wait"), NOW);
        tokio::pin!(publish);
        tokio::select! {
            permit = state.replay_started.acquire() => {
                permit.expect("progress replay started").forget();
            }
            result = &mut publish => {
                panic!("progress replay unexpectedly completed: {}", result.is_ok());
            }
        }
    }

    let outcome = publisher
        .resume_pending()
        .await
        .expect("retained restored progress ACK");
    assert_eq!(
        outcome,
        AgentProgressPublishOutcome::Acknowledged { sequence: 5 }
    );
    assert_eq!(state.connects.load(Ordering::SeqCst), 1);
    assert_eq!(state.sends.load(Ordering::SeqCst), 1);
    assert_eq!(state.replays.load(Ordering::SeqCst), 1);
    assert_eq!(state.replay_closes.load(Ordering::SeqCst), 1);
}

#[test]
fn claim_bound_output_cursor_advances_only_after_the_exact_progress_ack() {
    let fresh = fresh();
    let handoff = fresh.claim_handoff_watermark();
    let (_delivery, verified, claim) = fresh.into_parts();
    let authority = test_agent_output_authority(claim);
    let mut cursor = authority
        .into_output_cursor(&verified)
        .expect("matching output authority");
    assert_eq!(cursor.next_sequence(), Some(handoff + 1));

    let event = decode_current_node_event_json(
        br#"{"type":"agent_response","content":"claim-bound progress"}"#,
    )
    .expect("valid current NodeEvent");
    let progress = cursor
        .bind_progress(&verified, event, NOW)
        .expect("claim-bound progress");
    let progress_sequence = progress.sequence();
    assert_eq!(progress_sequence, handoff + 1);
    let frame = progress.into_frame();
    assert_eq!(frame.sequence, progress_sequence);
    assert_eq!(frame.claim_handoff_watermark, handoff);
    assert!(frame.fence.is_some());
    assert_eq!(cursor.next_sequence(), None);

    let second_event =
        decode_current_node_event_json(br#"{"type":"agent_response","content":"must wait"}"#)
            .expect("valid current NodeEvent");
    let Err(error) = cursor.bind_progress(&verified, second_event, NOW + 1) else {
        panic!("a second frame cannot be allocated before the first ACK");
    };
    assert!(matches!(
        error,
        crate::protocol::ProtocolError::AuthorizationFailed(_)
    ));

    let mut substituted = frame.clone();
    substituted.occurred_at_unix_millis += 1;
    let wrong_ack = test_acknowledged_progress(&substituted).expect("synthetic bound ACK");
    let error = cursor
        .commit_progress(wrong_ack)
        .expect_err("a same-sequence ACK for different bytes cannot advance the cursor");
    assert!(matches!(
        error,
        crate::protocol::ProtocolError::AuthorizationFailed(_)
    ));
    assert_eq!(cursor.next_sequence(), None);

    let exact_ack = test_acknowledged_progress(&frame).expect("synthetic bound ACK");
    cursor
        .commit_progress(exact_ack)
        .expect("exact progress ACK");
    assert_eq!(cursor.next_sequence(), Some(progress_sequence + 1));
    let terminal = cursor
        .bind_failure_terminal(&verified, RuntimeFailureKind::Internal, NOW + 1)
        .expect("next claim-bound terminal")
        .into_frame();
    assert!(terminal.terminal);
    assert_eq!(terminal.sequence, progress_sequence + 1);
    assert_eq!(terminal.claim_handoff_watermark, handoff);
}

#[test]
fn only_an_exact_bound_winner_can_replace_pending_progress_at_the_same_sequence() {
    for (winner, expected_code) in [
        (
            ProgressRejectionWinner::Cancelled,
            RuntimeErrorCodeV1::Cancelled,
        ),
        (
            ProgressRejectionWinner::DeadlineExceeded,
            RuntimeErrorCodeV1::DeadlineExceeded,
        ),
        // Main refused the frame itself: the execution settles an internal failure.
        (
            ProgressRejectionWinner::FrameRefused,
            RuntimeErrorCodeV1::Internal,
        ),
    ] {
        let fresh = fresh();
        let handoff = fresh.claim_handoff_watermark();
        let (_delivery, verified, claim) = fresh.into_parts();
        let authority = test_agent_output_authority(claim);
        let mut cursor = authority
            .into_output_cursor(&verified)
            .expect("matching output authority");
        let event = decode_current_node_event_json(
            br#"{"type":"agent_response","content":"rejected progress"}"#,
        )
        .expect("valid current NodeEvent");
        let progress = cursor
            .bind_progress(&verified, event, NOW)
            .expect("claim-bound progress");
        let frame = progress.into_frame();
        let rejected = test_rejected_progress(&frame, winner).expect("bound Main winner");
        let terminal = cursor
            .bind_rejected_progress_terminal(&verified, rejected, NOW + 25)
            .expect("same-sequence failure terminal")
            .into_frame();

        assert!(terminal.terminal);
        assert_eq!(terminal.sequence, frame.sequence);
        assert_eq!(terminal.claim_handoff_watermark, handoff);
        assert_eq!(terminal.occurred_at_unix_millis, NOW + 25);
        let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = terminal.payload else {
            panic!("bound winner must create a runtime failure terminal");
        };
        assert_eq!(error.code, expected_code as i32);
    }

    let fresh = fresh();
    let (_delivery, verified, claim) = fresh.into_parts();
    let authority = test_agent_output_authority(claim);
    let mut cursor = authority
        .into_output_cursor(&verified)
        .expect("matching output authority");
    let event = decode_current_node_event_json(br#"{"type":"agent_response"}"#)
        .expect("valid current NodeEvent");
    let progress = cursor
        .bind_progress(&verified, event, NOW)
        .expect("claim-bound progress");
    let frame = progress.into_frame();
    let mut substituted = frame.clone();
    substituted.occurred_at_unix_millis += 1;
    let wrong = test_rejected_progress(&substituted, ProgressRejectionWinner::Cancelled)
        .expect("different frame winner");
    let Err(error) = cursor.bind_rejected_progress_terminal(&verified, wrong, NOW + 25) else {
        panic!("a same-sequence decision for different bytes cannot replace progress");
    };
    assert!(matches!(
        error,
        crate::protocol::ProtocolError::AuthorizationFailed(_)
    ));
}

#[test]
fn output_cursor_rejects_same_identity_changed_intent_before_exposing_a_fence() {
    let fresh = fresh();
    let (_delivery, original, claim) = fresh.into_parts();
    let changed = parse_and_verify_agent_command(
        &bytes("signed_command_same_identity_changed_intent"),
        Some(&TestOnlyConformanceHmacAuthenticator as &dyn SignedCommandAuthenticator),
    )
    .expect("verified changed-intent command");
    assert_eq!(original.command().command_id, changed.command().command_id);
    assert_ne!(
        original.command().deadline_unix_millis,
        changed.command().deadline_unix_millis
    );

    let authority = test_agent_output_authority(claim);
    let Err(error) = authority.into_output_cursor(&changed) else {
        panic!("changed immutable command intent must not reuse output authority");
    };
    assert!(matches!(
        error,
        crate::protocol::ProtocolError::AuthorizationFailed(_)
    ));
}

#[test]
fn output_cursor_rejects_a_different_valid_claim_before_exposing_a_fence() {
    let fresh = fresh();
    let (_delivery, verified, _claim) = fresh.into_parts();
    let authority = test_lease_monitored_input_execution(1, [0x61; 32]).into_output_authority();

    let Err(error) = authority.into_output_cursor(&verified) else {
        panic!("cross-execution output authority must fail");
    };
    assert!(matches!(
        error,
        crate::protocol::ProtocolError::AuthorizationFailed(_)
    ));
}

#[test]
fn output_cursor_latches_exhaustion_after_the_largest_durable_progress_ack() {
    let fresh = fresh();
    let (_delivery, verified, claim) = fresh.into_parts();
    let authority = test_agent_output_authority_with_handoff(claim, i64::MAX as u64 - 1);
    let mut cursor = authority
        .into_output_cursor(&verified)
        .expect("largest durable progress sequence");
    assert_eq!(cursor.next_sequence(), Some(i64::MAX as u64));

    let event = decode_current_node_event_json(br#"{"type":"agent_response"}"#)
        .expect("valid current NodeEvent");
    let progress = cursor
        .bind_progress(&verified, event, NOW)
        .expect("largest durable progress frame");
    let frame = progress.into_frame();
    let acknowledged = test_acknowledged_progress(&frame).expect("synthetic bound ACK");
    let error = cursor
        .commit_progress(acknowledged)
        .expect_err("the ACKed maximum has no contiguous successor");
    assert!(matches!(
        error,
        crate::protocol::ProtocolError::ResourceExhausted(_)
    ));
    assert_eq!(cursor.next_sequence(), None);

    let event = decode_current_node_event_json(br#"{"type":"agent_response"}"#)
        .expect("valid current NodeEvent");
    let Err(error) = cursor.bind_progress(&verified, event, NOW) else {
        panic!("an exhausted cursor must not reuse the ACKed sequence");
    };
    assert!(matches!(
        error,
        crate::protocol::ProtocolError::ResourceExhausted(_)
    ));
}

#[tokio::test]
async fn empty_spool_is_locked_before_fresh_preparation_can_exist() {
    let (_temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let first = preflight.prepare(fresh()).await.expect("empty preflight");
    assert_eq!(first.kind(), AgentOutputPreflightKind::Empty);

    let Err(error) = preflight.prepare(fresh()).await else {
        panic!("a second live spool owner must be rejected");
    };
    assert!(matches!(
        error,
        AgentOutputPreflightError::Output(OutputGrpcError::Spool(
            SpoolError::OwnershipUnavailable(_)
        ))
    ));
    assert_eq!(error.code(), "agent_output.spool_unavailable");
    assert!(error.retryable());

    drop(first);
    let reopened = preflight
        .prepare(fresh())
        .await
        .expect("reopened preflight");
    assert_eq!(reopened.kind(), AgentOutputPreflightKind::Empty);
}

#[tokio::test]
async fn producer_mismatch_fails_before_creating_an_execution_spool() {
    let (_temporary, root) = root();
    let preflight = preflight(root.clone(), "worker-other");

    let Err(error) = preflight.prepare(fresh()).await else {
        panic!("producer substitution must fail");
    };

    assert!(matches!(
        error,
        AgentOutputPreflightError::InvalidConfiguration(_)
    ));
    assert_eq!(error.code(), "agent_output.invalid_configuration");
    assert!(!error.retryable());
    assert!(fs::read_dir(root).expect("output root").next().is_none());
}

#[tokio::test]
async fn workload_session_mismatch_fails_before_creating_an_execution_spool() {
    let (_temporary, root) = root();
    let mut config = output_config("worker-1");
    config.workload_session_id = "workload-other".to_owned();
    let preflight = AgentOutputPreflight::new(
        root.clone(),
        SpoolMasterKey::new([b'p'; 32]),
        spool_limits(),
        config,
    );

    let Err(error) = preflight.prepare(fresh()).await else {
        panic!("workload-session substitution must fail");
    };

    assert!(matches!(
        error,
        AgentOutputPreflightError::InvalidConfiguration(_)
    ));
    assert_eq!(error.code(), "agent_output.invalid_configuration");
    assert!(!error.retryable());
    assert!(fs::read_dir(root).expect("output root").next().is_none());
}

#[tokio::test]
async fn sole_claim_bound_pending_progress_routes_to_recovery_not_fresh_work() {
    let (_temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let empty = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let (fresh, output) = empty.into_parts();
    let mut spool = output.into_test_spool();
    let fence = claim_response()
        .receipt
        .expect("claim receipt")
        .fence
        .expect("claim fence");
    let sequence = fresh.claim_handoff_watermark() + 1;
    let frame = progress_frame(&fresh, fence, sequence, fresh.claim_handoff_watermark());
    spool.persist(frame).expect("durable progress");
    drop(spool);

    let outcome = preflight.prepare(fresh).await.expect("pending preflight");
    let AgentOutputPreflightOutcome::RecoveryRequiredNoAck(recovery) = outcome else {
        panic!("durable progress must require server-side recovery");
    };
    assert_eq!(
        recovery.kind(),
        AgentOutputRecoveryRequiredKind::PendingProgress
    );
    assert_eq!(recovery.sequence(), sequence);
}

#[tokio::test]
async fn authenticated_handoff_reconciles_a_covered_stale_progress_frame() {
    let (_temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let empty = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let (accepted, output) = empty.into_parts();
    let mut spool = output.into_test_spool();
    let mut old_fence = claim_response()
        .receipt
        .expect("claim receipt")
        .fence
        .expect("claim fence");
    old_fence.fence_token[0] ^= 1;
    let sequence = accepted.claim_handoff_watermark();
    let stale_handoff = sequence.checked_sub(1).expect("positive handoff watermark");
    spool
        .persist(progress_frame(
            &accepted,
            old_fence,
            sequence,
            stale_handoff,
        ))
        .expect("durable stale progress");
    drop(spool);

    let outcome = preflight
        .prepare(accepted)
        .await
        .expect("covered preflight");
    let AgentOutputPreflightOutcome::RecoveryRequiredNoAck(recovery) = outcome else {
        panic!("covered progress must remain a no-ACK recovery outcome");
    };
    assert_eq!(
        recovery.kind(),
        AgentOutputRecoveryRequiredKind::ReconciledStaleProgress
    );
    assert_eq!(recovery.sequence(), sequence);

    let reopened = preflight
        .prepare(fresh())
        .await
        .expect("reconciled spool reopens");
    assert_eq!(reopened.kind(), AgentOutputPreflightKind::Empty);
}

#[tokio::test]
async fn sole_claim_bound_pending_terminal_routes_to_recovery_not_fresh_work() {
    let (_temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let empty = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let (fresh, output) = empty.into_parts();
    let mut spool = output.into_test_spool();
    let frame = terminal_frame(&fresh);
    let sequence = frame.sequence;
    spool.persist(frame).expect("durable terminal");
    drop(spool);

    let outcome = preflight.prepare(fresh).await.expect("pending preflight");
    let AgentOutputPreflightOutcome::TerminalRecovery(pending) = outcome else {
        panic!("durable terminal must never become fresh work");
    };
    assert_eq!(pending.sequence(), sequence);
}

#[tokio::test]
async fn terminal_reopener_rejects_changed_bytes_between_attempts() {
    let (_temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let empty = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let (fresh, output) = empty.into_parts();
    let mut spool = output.into_test_spool();
    let frame = terminal_frame(&fresh);
    spool
        .persist(frame.clone())
        .expect("durable terminal output");
    drop(spool);

    let recovery = preflight.prepare(fresh).await.expect("terminal recovery");
    let AgentOutputPreflightOutcome::TerminalRecovery(recovery) = recovery else {
        panic!("durable terminal must route to recovery");
    };
    let (_delivery, _verified, _claim, mut spool, expected, reopener) = recovery.into_parts();
    let mut replacement = expected.clone();
    replacement.occurred_at_unix_millis += 1;
    spool
        .replace_pending_exact(&expected, &replacement)
        .expect("canonical same-execution replacement");
    drop(spool);

    let Err(error) = reopener.reopen().await else {
        panic!("reopen must retain the exact classified terminal proof");
    };
    assert!(matches!(
        error,
        AgentOutputPreflightError::InvalidDurableState(_)
    ));
}

#[tokio::test]
async fn restored_terminal_payload_digest_is_revalidated_before_recovery() {
    let (_temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let empty = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let (fresh, output) = empty.into_parts();
    let mut spool = output.into_test_spool();
    let mut frame = terminal_frame(&fresh);
    frame
        .payload_digest
        .as_mut()
        .expect("terminal payload digest")
        .value[0] ^= 1;
    spool.persist(frame).expect("durable malformed terminal");
    drop(spool);

    let Err(error) = preflight.prepare(fresh).await else {
        panic!("a malformed terminal must not mint recovery authority");
    };
    assert!(matches!(
        error,
        AgentOutputPreflightError::InvalidDurableState(_)
    ));
    assert_eq!(error.code(), "agent_output.invalid_durable_state");
    assert!(!error.retryable());
}

#[tokio::test]
async fn restored_terminal_must_match_the_admitted_request_binding() {
    let (_temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let empty = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let (fresh, output) = empty.into_parts();
    let mut spool = output.into_test_spool();
    let mut frame = terminal_frame(&fresh);
    let Some(execution_output_frame_v1::Payload::AgentExecution(result)) = frame.payload.as_mut()
    else {
        panic!("terminal agent result");
    };
    result.request_immutable_version = "different-request-version".to_owned();
    let payload_digest = DigestV1 {
        algorithm: DigestAlgorithmV1::Sha256 as i32,
        value: digest::digest(&digest::SHA256, &result.encode_to_vec())
            .as_ref()
            .to_vec(),
    };
    frame.payload_digest = Some(payload_digest.clone());
    frame
        .settlement_proposal
        .as_mut()
        .expect("terminal settlement proposal")
        .terminal_payload_digest = Some(payload_digest);
    spool.persist(frame).expect("durable substituted terminal");
    drop(spool);

    let Err(error) = preflight.prepare(fresh).await else {
        panic!("a terminal for another admitted request must fail closed");
    };
    assert!(matches!(
        error,
        AgentOutputPreflightError::InvalidDurableState(_)
    ));
}

#[tokio::test]
async fn pending_frame_from_another_fence_fails_closed() {
    let (_temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let empty = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let (fresh, output) = empty.into_parts();
    let mut spool = output.into_test_spool();
    let mut fence = claim_response()
        .receipt
        .expect("claim receipt")
        .fence
        .expect("claim fence");
    fence.fence_token[0] ^= 1;
    let sequence = fresh.claim_handoff_watermark() + 1;
    spool
        .persist(progress_frame(
            &fresh,
            fence,
            sequence,
            fresh.claim_handoff_watermark(),
        ))
        .expect("durable foreign-fence frame");
    drop(spool);

    let Err(error) = preflight.prepare(fresh).await else {
        panic!("foreign-fence output must fail closed");
    };
    assert!(matches!(
        error,
        AgentOutputPreflightError::InvalidDurableState(_)
    ));
    assert_eq!(error.code(), "agent_output.invalid_durable_state");
    assert!(!error.retryable());
}

#[tokio::test]
async fn pre_invocation_failure_polls_persists_replays_settles_and_retires_in_order() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (_temporary, control, terminal, admission) =
        pre_invocation_terminal_fixture(Arc::clone(&trace)).await;
    let replay = FakeReplay::new(
        [ReplayResult::Unavailable, ReplayResult::Acknowledged],
        Arc::clone(&trace),
    );
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let completion = publish_pre_invocation_terminal(
        control,
        &retirer,
        &replay,
        terminal,
        Arc::new(|| NOW),
        recovery_config(2),
    )
    .await
    .expect("failure terminal completion");

    assert_eq!(completion.execution_kind(), AgentExecutionKind::Application);
    assert_eq!(completion.sequence(), 5);
    assert_eq!(completion.failure(), RuntimeFailureKind::InvalidInput);
    assert_eq!(completion.settlement_receipt_id(), "settlement-receipt-1");
    assert_eq!(admission.available_capacity(), 1);
    let frames = replay.frames.lock().expect("frames");
    assert_eq!(frames.len(), 2);
    assert_eq!(frames[0], frames[1]);
    assert_eq!(frames[0].claim_handoff_watermark, 4);
    assert_eq!(frames[0].occurred_at_unix_millis, NOW);
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = frames[0].payload.as_ref()
    else {
        panic!("canonical invalid-input terminal");
    };
    assert_eq!(error.code, RuntimeErrorCodeV1::InvalidInput as i32);
    assert_eq!(
        *trace.lock().expect("trace"),
        [
            "begin",
            "renew",
            "observe",
            "input",
            "renew",
            "observe",
            "renew",
            "observe",
            "replay",
            "replay",
            "settlement",
            "retire",
        ]
    );
}

#[tokio::test]
async fn already_authorized_drops_request_authority_and_publishes_one_bound_internal_terminal() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let outcome = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new execution spool must be empty");
    };
    let control = authorization_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let supervisor = InvocationSupervisor::new(admission.clone());
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &ValidAgentInput {
            trace: Arc::clone(&trace),
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid application input must reach authorization");
    };
    let replay = Arc::new(FakeReplay::new(
        [ReplayResult::Acknowledged],
        Arc::clone(&trace),
    ));
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let lifecycle = Arc::new(GatedAuthorizedLifecycle {
        trace: Arc::clone(&trace),
        started: Mutex::new(None),
        release: Arc::new(Semaphore::new(1)),
    });
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        retirer,
        Arc::clone(&replay),
        Arc::new(|| NOW),
        recovery_config(1),
        lifecycle,
    );
    let invocation = match supervisor.submit(reservation, job) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!("authorization supervision failed: {}", rejected.error()),
    };
    let completion = invocation.wait().await.expect("authorization job result");
    let AgentAuthorizationJobCompletion::Terminal(Ok(completion)) = completion else {
        panic!("the scripted response must publish a terminal without running ADK");
    };
    supervisor.close().await.expect("supervisor drain");

    assert_eq!(completion.execution_kind(), AgentExecutionKind::Application);
    assert_eq!(completion.sequence(), 5);
    assert_eq!(completion.failure(), RuntimeFailureKind::Internal);
    assert_eq!(completion.settlement_receipt_id(), "settlement-receipt-1");
    assert_eq!(admission.available_capacity(), 1);
    assert_eq!(replay.frames.lock().expect("frames").len(), 1);
    assert_eq!(
        *trace.lock().expect("trace"),
        [
            "begin",
            "renew",
            "observe",
            "input",
            "authorize",
            "renew",
            "observe",
            "replay",
            "settlement",
            "retire",
        ]
    );
    drop(temporary);
}

#[tokio::test]
async fn dropped_authorization_waiter_cannot_cancel_the_owned_authorized_lifecycle() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let outcome = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new execution spool must be empty");
    };
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let supervisor = Arc::new(InvocationSupervisor::new(admission.clone()));
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &ValidAgentInput {
            trace: Arc::clone(&trace),
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid application input must reach authorization");
    };
    let (started_sender, started_receiver) = oneshot::channel();
    let release = Arc::new(Semaphore::new(0));
    let lifecycle = Arc::new(GatedAuthorizedLifecycle {
        trace: Arc::clone(&trace),
        started: Mutex::new(Some(started_sender)),
        release: Arc::clone(&release),
    });
    let replay = Arc::new(FakeReplay::new(
        [ReplayResult::Acknowledged],
        Arc::clone(&trace),
    ));
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        retirer,
        replay,
        Arc::new(|| NOW),
        recovery_config(1),
        lifecycle,
    );
    let invocation = match supervisor.submit(reservation, job) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!("authorization supervision failed: {}", rejected.error()),
    };
    started_receiver.await.expect("authorized lifecycle start");
    assert_eq!(supervisor.active_count(), 1);
    assert_eq!(admission.available_capacity(), 0);

    drop(invocation);
    let closing = Arc::clone(&supervisor);
    let close = tokio::spawn(async move { closing.close().await });
    tokio::task::yield_now().await;
    assert!(!close.is_finished());
    assert_eq!(supervisor.active_count(), 1);
    assert_eq!(admission.available_capacity(), 0);

    release.add_permits(1);
    close.await.expect("close task").expect("supervisor drain");
    assert_eq!(supervisor.active_count(), 0);
    assert_eq!(admission.available_capacity(), 1);
    assert_eq!(
        *trace.lock().expect("trace"),
        [
            "begin",
            "renew",
            "observe",
            "input",
            "authorize",
            "authorized",
        ]
    );
    drop(temporary);
}

#[tokio::test]
async fn application_and_adhoc_share_native_events_terminal_settlement_and_command_retirement() {
    for kind in [AgentExecutionKind::Application, AgentExecutionKind::Adhoc] {
        Box::pin(run_native_lifecycle_case(kind)).await;
    }
}

#[allow(clippy::too_many_lines)] // One end-to-end trace is clearer than split authority fixtures.
async fn run_native_lifecycle_case(kind: AgentExecutionKind) {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh_for_kind(kind))
        .await
        .expect("empty native lifecycle preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new native lifecycle spool must be empty");
    };
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &KindAgentInput {
            trace: Arc::clone(&trace),
            kind,
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared native invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid native input must reach authorization");
    };
    let progress_state =
        FakeProgressState::new(std::iter::repeat_n(LiveProgressAction::Acknowledge, 8), []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let coordinator = native_agent_coordinator(
        admission.clone(),
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(ImmediateTextAgent),
            sensitive: false,
        }),
        connector.clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::new(|| NOW + 2),
        1,
        recovery_config(1),
    );
    let invocation = match coordinator.submit(*prepared) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!("native coordination failed: {}", rejected.error()),
    };
    let completion = invocation.wait().await.expect("native lifecycle result");
    let AgentAuthorizationJobCompletion::Authorized(completion) = completion else {
        panic!("the native lifecycle must own the authorized outcome");
    };
    coordinator.close().await.expect("native lifecycle drain");

    assert_eq!(completion.execution_kind(), kind);
    let AgentAuthorizedLifecycleDisposition::ExecutedSettledAcked {
        sequence,
        settlement_receipt_id,
    } = completion.disposition()
    else {
        panic!("the native lifecycle must settle and retire the command");
    };
    assert_eq!(*sequence, 13);
    assert_eq!(settlement_receipt_id, "settlement-receipt-1");
    assert_eq!(admission.available_capacity(), 1);

    let frames = progress_state
        .frames
        .lock()
        .expect("native lifecycle frames");
    assert_eq!(frames.len(), 9);
    let event_types: Vec<_> = frames
        .iter()
        .filter(|frame| !frame.terminal)
        .map(|frame| match frame.payload.as_ref() {
            Some(execution_output_frame_v1::Payload::NodeEvent(event)) => event.r#type.as_str(),
            _ => panic!("progress frame must carry a NodeEvent"),
        })
        .collect();
    assert_eq!(
        event_types,
        [
            "agent_start",
            "agent_llm_start",
            "agent_llm_chunk",
            "agent_llm_end",
            "partial_message",
            "pipeline_finish",
            "agent_response",
            "full_message",
        ]
    );
    assert_eq!(frames[7].sequence + 1, frames[8].sequence);
    assert!(frames[8].terminal);
    assert!(matches!(
        frames[8].payload,
        Some(execution_output_frame_v1::Payload::AgentExecution(_))
    ));
    drop(frames);

    let expected_assembly = match kind {
        AgentExecutionKind::Application => "assemble_application",
        AgentExecutionKind::Adhoc => "assemble_adhoc",
    };
    assert_eq!(
        *trace.lock().expect("trace"),
        [
            "begin",
            "renew",
            "observe",
            "input",
            "authorize",
            expected_assembly,
            "renew",
            "observe",
            "settlement",
            "retire",
        ]
    );
    drop(temporary);
}

#[tokio::test]
async fn command_delivery_processor_owns_both_agent_kinds_through_retirement() {
    for kind in [AgentExecutionKind::Application, AgentExecutionKind::Adhoc] {
        Box::pin(run_delivery_processor_case(kind)).await;
    }
}

#[tokio::test]
async fn ambiguous_output_recovery_terminalizes_without_reentering_business_execution() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let control = ambiguous_output_recovery_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let progress_state = FakeProgressState::new([], []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let processor = native_agent_delivery_processor(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        preflight(output_root, "worker-1"),
        control,
        retirer,
        Arc::new(KindAgentInput {
            trace: Arc::clone(&trace),
            kind: AgentExecutionKind::Application,
        }),
        Arc::new(|| NOW),
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(ImmediateTextAgent),
            sensitive: false,
        }),
        connector,
        1,
        recovery_config(1),
    );

    processor
        .process(bus_delivery(signed_command_for_kind(
            AgentExecutionKind::Application,
        )))
        .await;
    processor.close().await.expect("delivery processor drain");

    assert_eq!(
        *trace.lock().expect("trace"),
        ["claim", "renew", "observe", "settlement", "retire"]
    );
    assert_eq!(admission.available_capacity(), 1);
    let frames = progress_state.frames.lock().expect("frames");
    assert_eq!(frames.len(), 1);
    assert!(frames[0].terminal);
    assert_eq!(frames[0].sequence, 5);
    assert_eq!(frames[0].claim_handoff_watermark, 4);
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = frames[0].payload.as_ref()
    else {
        panic!("ambiguous recovery must publish one safe runtime terminal");
    };
    assert_eq!(error.code, RuntimeErrorCodeV1::Internal as i32);
    drop(frames);
    drop(processor);
    drop(temporary);
}

async fn run_delivery_processor_case(kind: AgentExecutionKind) {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let progress_state =
        FakeProgressState::new(std::iter::repeat_n(LiveProgressAction::Acknowledge, 8), []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let processor = native_agent_delivery_processor(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        preflight(output_root, "worker-1"),
        control,
        retirer,
        Arc::new(KindAgentInput {
            trace: Arc::clone(&trace),
            kind,
        }),
        Arc::new(|| NOW),
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(ImmediateTextAgent),
            sensitive: false,
        }),
        connector,
        1,
        recovery_config(1),
    );

    processor
        .process(bus_delivery(signed_command_for_kind(kind)))
        .await;
    processor.close().await.expect("delivery processor drain");

    let expected_assembly = match kind {
        AgentExecutionKind::Application => "assemble_application",
        AgentExecutionKind::Adhoc => "assemble_adhoc",
    };
    assert_eq!(
        *trace.lock().expect("trace"),
        [
            "claim",
            "begin",
            "renew",
            "observe",
            "input",
            "authorize",
            expected_assembly,
            "renew",
            "observe",
            "settlement",
            "retire",
        ]
    );
    assert_eq!(progress_state.frames.lock().expect("frames").len(), 9);
    assert_eq!(admission.available_capacity(), 1);
    drop(processor);
    drop(temporary);
}

#[tokio::test]
async fn stopped_delivery_processor_closes_prepared_work_without_authorize_or_ack() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let connector = FakeProgressConnector {
        state: FakeProgressState::new([], []),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let processor = native_agent_delivery_processor(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        preflight(output_root, "worker-1"),
        control,
        retirer,
        Arc::new(KindAgentInput {
            trace: Arc::clone(&trace),
            kind: AgentExecutionKind::Application,
        }),
        Arc::new(|| NOW),
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(ImmediateTextAgent),
            sensitive: false,
        }),
        connector,
        1,
        recovery_config(1),
    );
    processor.stop().expect("stop delivery processor");

    processor
        .process(bus_delivery(signed_command_for_kind(
            AgentExecutionKind::Application,
        )))
        .await;
    processor.close().await.expect("stopped processor drain");

    let trace = trace.lock().expect("trace");
    assert_eq!(trace.as_slice(), ["claim"]);
    assert!(!trace.contains(&"begin"));
    assert!(!trace.contains(&"input"));
    assert!(!trace.contains(&"authorize"));
    assert!(!trace.contains(&"retire"));
    assert_eq!(admission.available_capacity(), 1);
    drop(trace);
    drop(processor);
    drop(temporary);
}

#[tokio::test]
async fn stopped_native_coordinator_returns_an_explicitly_closeable_unstarted_job() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh_for_kind(AgentExecutionKind::Application))
        .await
        .expect("empty native coordinator preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new coordinator spool must be empty");
    };
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &KindAgentInput {
            trace: Arc::clone(&trace),
            kind: AgentExecutionKind::Application,
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared native invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid input must reach native coordination");
    };
    let connector = FakeProgressConnector {
        state: FakeProgressState::new([], []),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let coordinator = native_agent_coordinator(
        admission.clone(),
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(ImmediateTextAgent),
            sensitive: false,
        }),
        connector,
        control,
        retirer,
        Arc::new(|| NOW + 2),
        1,
        recovery_config(1),
    );
    coordinator.stop().expect("stop native coordinator");

    let Err(rejected) = coordinator.submit(*prepared) else {
        panic!("stopped coordinator accepted an invocation");
    };
    assert_eq!(rejected.error().code(), "invocation_supervision.closed");
    assert!(
        Box::pin(rejected.close())
            .await
            .expect("close rejected invocation")
            .is_none()
    );
    coordinator
        .close()
        .await
        .expect("drain stopped coordinator");

    assert_eq!(coordinator.active_count(), 0);
    assert_eq!(admission.available_capacity(), 1);
    assert!(!trace.lock().expect("trace").contains(&"authorize"));
    drop(temporary);
}

#[test]
fn sensitive_interrupt_is_the_acked_paused_hitl_terminal_and_skips_completion() {
    // Match the CI thread budget without changing runtime or global stack settings.
    std::thread::Builder::new()
        .name("sensitive-hitl-2mib-stack".to_owned())
        .stack_size(2 * 1024 * 1024)
        .spawn(|| {
            tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .expect("bounded HITL test runtime")
                .block_on(sensitive_interrupt_lifecycle_case());
        })
        .expect("bounded HITL test thread")
        .join()
        .expect("HITL lifecycle fits the bounded thread stack");
}

#[allow(clippy::too_many_lines)] // One end-to-end pause proof keeps authority ordering explicit.
async fn sensitive_interrupt_lifecycle_case() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh())
        .await
        .expect("empty HITL lifecycle preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new HITL lifecycle spool must be empty");
    };
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let supervisor = InvocationSupervisor::new(admission.clone());
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &KindAgentInput {
            trace: Arc::clone(&trace),
            kind: AgentExecutionKind::Application,
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared HITL invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid HITL input must reach authorization");
    };
    let progress_state =
        FakeProgressState::new(std::iter::repeat_n(LiveProgressAction::Acknowledge, 10), []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let lifecycle = Arc::new(NativeAuthorizedAgentLifecycle::new(
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(SensitiveInterruptAgent),
            sensitive: true,
        }),
        connector.clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::new(|| NOW + 3),
        1,
        recovery_config(1),
    ));
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        retirer,
        Arc::new(connector),
        Arc::new(|| NOW + 3),
        recovery_config(1),
        lifecycle,
    );
    let invocation = match supervisor.submit(reservation, job) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!("HITL lifecycle supervision failed: {}", rejected.error()),
    };
    let completion = invocation.wait().await.expect("HITL lifecycle result");
    let AgentAuthorizationJobCompletion::Authorized(completion) = completion else {
        panic!("the HITL lifecycle must own the authorized outcome");
    };
    supervisor.close().await.expect("HITL lifecycle drain");

    assert!(matches!(
        completion.disposition(),
        AgentAuthorizedLifecycleDisposition::ExecutedSettledAcked { sequence: 15, .. }
    ));
    let frames = progress_state.frames.lock().expect("HITL lifecycle frames");
    assert_eq!(frames.len(), 11);
    let event_types = frames[..10]
        .iter()
        .map(|frame| match frame.payload.as_ref() {
            Some(execution_output_frame_v1::Payload::NodeEvent(event)) => event.r#type.as_str(),
            _ => panic!("HITL progress frame must carry a NodeEvent"),
        })
        .collect::<Vec<_>>();
    assert_eq!(
        event_types,
        [
            "agent_start",
            "agent_llm_start",
            "agent_llm_end",
            "partial_message",
            "agent_tool_start",
            "partial_message",
            "agent_tool_paused",
            "partial_message",
            "agent_hitl_interrupt",
            "agent_hitl_interrupt",
        ]
    );
    // The paused call ends with agent_tool_paused, not a still-running row
    // (agent-zefir#21), before the interrupt itself.
    let Some(execution_output_frame_v1::Payload::NodeEvent(paused)) = frames[6].payload.as_ref()
    else {
        panic!("paused tool frame must carry a NodeEvent");
    };
    let paused_metadata: serde_json::Value =
        serde_json::from_slice(&paused.response_metadata).expect("paused tool metadata");
    assert_eq!(paused_metadata["finish_reason"], "awaiting_approval");
    assert_eq!(paused_metadata["pause"]["guardrail_type"], "sensitive_tool");
    let encoded_paused = crate::protocol::node_event::encode_current_node_event_json(paused)
        .expect("canonical paused tool event");
    assert!(
        !encoded_paused
            .windows(b"never-publish".len())
            .any(|window| window == b"never-publish")
    );
    let Some(execution_output_frame_v1::Payload::NodeEvent(interrupt)) = frames[9].payload.as_ref()
    else {
        panic!("aggregate HITL result frame must carry the interrupt");
    };
    let metadata: serde_json::Value =
        serde_json::from_slice(&interrupt.response_metadata).expect("HITL response metadata");
    assert_eq!(
        metadata["hitl_interrupts"][0]["tool_args"]["api_token"],
        "***"
    );
    let encoded_interrupt = crate::protocol::node_event::encode_current_node_event_json(interrupt)
        .expect("canonical HITL interrupt");
    assert!(
        !encoded_interrupt
            .windows(b"never-publish".len())
            .any(|window| window == b"never-publish")
    );
    let Some(execution_output_frame_v1::Payload::AgentExecution(result)) =
        frames[10].payload.as_ref()
    else {
        panic!("HITL terminal must carry the bound agent result");
    };
    assert_eq!(
        AgentExecutionTerminalStateV1::try_from(result.terminal_state),
        Ok(AgentExecutionTerminalStateV1::PausedHitl)
    );
    assert!(
        result
            .result_artifact
            .as_ref()
            .is_some_and(|artifact| artifact.artifact_id.ends_with(":hitl-interrupt"))
    );
    assert_eq!(admission.available_capacity(), 1);
    drop(frames);
    drop(temporary);
}

/// The production assembler composition (`NativeRuntimeAssembler` over the
/// ordinary and pipeline assemblers, as the Worker binary builds it) with a
/// saved static pipeline attached as the Agent's one tool (the fixed input
/// fixture has none). Its completion is the production wrapper, so a selector
/// the wrapper does not forward fails here as it does live.
type ProductionAssembler = crate::agents::native_runtime::NativeRuntimeAssembler<
    crate::agents::ordinary::OrdinaryNativeAgentAssembler,
    crate::agents::pipeline::PipelineNativeAgentAssembler,
>;

struct StaticToolAssembler {
    inner: ProductionAssembler,
    /// The root Agent's attached tools.
    tools: Vec<serde_json::Value>,
}

#[async_trait]
impl NativeAgentAssembler for StaticToolAssembler {
    type Completion = <ProductionAssembler as NativeAgentAssembler>::Completion;

    async fn assemble(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        let mut request =
            crate::agents::pipeline_tests::scoped_tests::ordinary_agent_request(self.tools.clone());
        // The root may also ask a question in the same step (the mixed-pause case).
        request.payload.internal_tools = vec!["ask_user".to_owned()];
        self.inner.assemble(assembly.with_request(&request)).await
    }
}

#[test]
fn static_tool_pause_is_the_acked_completed_terminal_with_its_inventory() {
    // The real ordinary assembler and a nested saved pipeline run here, not a
    // one-event fake: in a debug build that path needs more than the 2 MiB the
    // fake-agent cases fit in (a plain, non-pausing pipeline does too), so this
    // case is bounded at 4 MiB.
    std::thread::Builder::new()
        .name("static-tool-4mib-stack".to_owned())
        .stack_size(4 * 1024 * 1024)
        .spawn(|| {
            tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .expect("bounded static pause test runtime")
                .block_on(static_tool_pause_lifecycle_case());
        })
        .expect("bounded static pause test thread")
        .join()
        .expect("static pause lifecycle fits the bounded thread stack");
}

/// An ordinary Agent's tool-invoked saved pipeline that stops at a static pause
/// ends the turn as the acknowledged COMPLETED terminal whose full message
/// carries the pause inventory (what Main stores and continues from), never a
/// pause without a card (`agent_pause.invalid_state`, no acknowledgement).
async fn static_tool_pause_lifecycle_case() {
    let frames = static_lifecycle_frames(
        crate::agents::pipeline_tests::scoped_tests::tool_call_response(
            "inner-call",
            "elitea_agent_0e82efb7b93bb9c8974344cc",
            &json!({"task":"inner work"}),
        ),
    )
    .await;
    let events = frames
        .iter()
        .filter_map(|frame| match frame.payload.as_ref() {
            Some(execution_output_frame_v1::Payload::NodeEvent(event)) => Some(event),
            _ => None,
        })
        .collect::<Vec<_>>();
    assert!(
        events
            .iter()
            .all(|event| event.r#type != "agent_hitl_interrupt")
    );
    let results = events
        .iter()
        .filter(|event| event.r#type == "full_message")
        .collect::<Vec<_>>();
    assert_eq!(results.len(), 1, "one result message");
    let metadata: serde_json::Value =
        serde_json::from_slice(&results[0].response_metadata).expect("result metadata");
    assert_eq!(
        metadata["pipeline_static_tools_v1"]["pauses"]
            .as_array()
            .map(Vec::len),
        Some(1),
        "{metadata}"
    );
    let Some(execution_output_frame_v1::Payload::AgentExecution(result)) =
        frames.last().and_then(|frame| frame.payload.as_ref())
    else {
        panic!("the static pause terminal must carry the bound agent result");
    };
    assert_eq!(
        AgentExecutionTerminalStateV1::try_from(result.terminal_state),
        Ok(AgentExecutionTerminalStateV1::Completed)
    );
    assert!(
        result
            .result_artifact
            .as_ref()
            .is_some_and(|artifact| artifact.artifact_id.ends_with(":full-message"))
    );
}

/// One model step that calls a static-pausing pipeline tool and `ask_user`: the
/// card pause stops the step, so the turn ends as the acknowledged PAUSED terminal
/// with exactly one card and no static inventory. Main never receives two terminals
/// for one turn. (If the static pause were recorded first, the lifecycle refuses
/// with the registered unsupported-capability failure; see
/// `native_agent_lifecycle.rs`.)
async fn mixed_static_and_card_pause_lifecycle_case() {
    let frames = static_lifecycle_frames(two_call_static_and_ask_response()).await;
    let events = frames
        .iter()
        .filter_map(|frame| match frame.payload.as_ref() {
            Some(execution_output_frame_v1::Payload::NodeEvent(event)) => Some(event),
            _ => None,
        })
        .collect::<Vec<_>>();
    assert!(
        events.iter().all(|event| event.r#type != "full_message"),
        "no static inventory is published beside the card"
    );
    let mut cards = events
        .iter()
        .filter(|event| event.r#type == "agent_hitl_interrupt")
        .filter_map(|event| {
            serde_json::from_slice::<serde_json::Value>(&event.response_metadata).ok()
        })
        .map(|metadata| metadata["hitl_interrupt"]["interrupt_id"].clone())
        .collect::<Vec<_>>();
    cards.dedup();
    assert_eq!(cards.len(), 1, "one card: {cards:?}");
    let Some(execution_output_frame_v1::Payload::AgentExecution(result)) =
        frames.last().and_then(|frame| frame.payload.as_ref())
    else {
        panic!("the mixed step ends with the bound agent result");
    };
    assert_eq!(
        AgentExecutionTerminalStateV1::try_from(result.terminal_state),
        Ok(AgentExecutionTerminalStateV1::PausedHitl)
    );
}

#[test]
fn a_step_calling_a_static_pipeline_and_ask_user_pauses_once_on_the_card() {
    std::thread::Builder::new()
        .name("mixed-pause-4mib-stack".to_owned())
        .stack_size(4 * 1024 * 1024)
        .spawn(|| {
            tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .expect("bounded mixed pause test runtime")
                .block_on(mixed_static_and_card_pause_lifecycle_case());
        })
        .expect("bounded mixed pause test thread")
        .join()
        .expect("mixed pause lifecycle fits the bounded thread stack");
}

/// Agent -> sub-Agent -> saved pipeline stopping at a static pause (depth 2):
/// the root's acknowledged COMPLETED terminal carries the nested pause in its
/// inventory, as for a pipeline tool of the root itself.
async fn nested_static_tool_pause_lifecycle_case() {
    use crate::agents::pipeline_tests::scoped_tests::{
        STATIC_GRAPH, plain_agent, reference, saved_version, tool_call_response,
    };
    let frames = static_lifecycle_frames_with(
        BTreeMap::from([
            (
                (5, 6),
                plain_agent(vec![reference((7, 8), "pipeline", "inner")]),
            ),
            (
                (7, 8),
                saved_version("pipeline", STATIC_GRAPH, &json!({}), Vec::new()),
            ),
        ]),
        vec![reference((5, 6), "agent", "helper")],
        vec![
            tool_call_response(
                "helper-call",
                "elitea_agent_ea20acc06a6ce2bf73c1a6c4",
                &json!({"task":"help"}),
            ),
            tool_call_response(
                "inner-call",
                "elitea_agent_0e82efb7b93bb9c8974344cc",
                &json!({"task":"inner work"}),
            ),
        ],
    )
    .await;
    let results = frames
        .iter()
        .filter_map(|frame| match frame.payload.as_ref() {
            Some(execution_output_frame_v1::Payload::NodeEvent(event))
                if event.r#type == "full_message" =>
            {
                Some(event)
            }
            _ => None,
        })
        .collect::<Vec<_>>();
    assert_eq!(results.len(), 1, "one result message");
    let metadata: serde_json::Value =
        serde_json::from_slice(&results[0].response_metadata).expect("result metadata");
    assert_eq!(
        metadata["pipeline_static_tools_v1"]["pauses"]
            .as_array()
            .map(Vec::len),
        Some(1),
        "{metadata}"
    );
    let Some(execution_output_frame_v1::Payload::AgentExecution(result)) =
        frames.last().and_then(|frame| frame.payload.as_ref())
    else {
        panic!("the nested static pause ends with the bound agent result");
    };
    assert_eq!(
        AgentExecutionTerminalStateV1::try_from(result.terminal_state),
        Ok(AgentExecutionTerminalStateV1::Completed)
    );
}

#[test]
fn a_sub_agents_static_pipeline_pause_is_the_acked_completed_terminal() {
    std::thread::Builder::new()
        .name("nested-static-4mib-stack".to_owned())
        .stack_size(4 * 1024 * 1024)
        .spawn(|| {
            tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .expect("bounded nested static pause test runtime")
                .block_on(nested_static_tool_pause_lifecycle_case());
        })
        .expect("bounded nested static pause test thread")
        .join()
        .expect("nested static pause lifecycle fits the bounded thread stack");
}

/// One streamed model step calling the static pipeline tool and `ask_user`.
fn two_call_static_and_ask_response() -> http::Response<tonic::body::Body> {
    let ask = r#"{"questions":[{"question":"Which environment?","header":"Environment","options":[{"label":"Staging"},{"label":"Production"}]}]}"#;
    two_call_response(
        (
            "inner-call",
            "elitea_agent_0e82efb7b93bb9c8974344cc",
            r#"{"task":"inner work"}"#,
        ),
        ("ask-call", "ask_user", ask),
    )
}

/// One streamed model step with two tool calls `(call id, tool name, JSON arguments)`.
fn two_call_response(
    first: (&str, &str, &str),
    second: (&str, &str, &str),
) -> http::Response<tonic::body::Body> {
    let call = |index: usize, (id, name, arguments): (&str, &str, &str)| json!({"index":index,"id":id,"type":"function","function":{"name":name,"arguments":arguments}});
    let chunk = json!({"choices":[{"delta":{"tool_calls":[call(0, first), call(1, second)]},"finish_reason":null}]});
    let raw = format!(
        "data: {chunk}\n\ndata: {{\"choices\":[{{\"delta\":{{}},\"finish_reason\":\"tool_calls\"}}]}}\n\ndata: {{\"choices\":[],\"usage\":{{\"prompt_tokens\":3,\"completion_tokens\":2}}}}\n\ndata: [DONE]\n\n"
    );
    crate::transport::openai_compatible_facade::test_model_gateway_response(tonic::body::Body::new(
        http_body_util::Full::<bytes::Bytes>::from(raw),
    ))
}

/// One model step calling two sub-Agents: one reaches a saved pipeline's static
/// pause, the other raises an `ask_user` card inside itself. The root projector
/// then holds a static inventory AND a pause card, which no single terminal can
/// carry (Main stores one or the other): the turn ends with the registered
/// unsupported-capability failure, settled and acknowledged, with no result
/// message and no paused terminal (the streamed card is live progress only).
async fn static_pause_beside_a_nested_card_lifecycle_case() {
    use crate::agents::pipeline_tests::scoped_tests::{
        STATIC_GRAPH, asking_agent, plain_agent, reference, saved_version, tool_call_response,
    };
    let ask = r#"{"questions":[{"question":"Which environment?","header":"Environment","options":[{"label":"Staging"},{"label":"Production"}]}]}"#;
    let frames = static_lifecycle_frames_with(
        BTreeMap::from([
            (
                (5, 6),
                plain_agent(vec![reference((7, 8), "pipeline", "inner")]),
            ),
            (
                (7, 8),
                saved_version("pipeline", STATIC_GRAPH, &json!({}), Vec::new()),
            ),
            ((9, 10), asking_agent()),
        ]),
        vec![
            reference((5, 6), "agent", "helper"),
            reference((9, 10), "agent", "asker"),
        ],
        vec![
            two_call_response(
                (
                    "helper-call",
                    "elitea_agent_ea20acc06a6ce2bf73c1a6c4",
                    r#"{"task":"help"}"#,
                ),
                (
                    "asker-call",
                    "elitea_agent_fccc889093067fb1192dd0b6",
                    r#"{"task":"ask"}"#,
                ),
            ),
            tool_call_response(
                "inner-call",
                "elitea_agent_0e82efb7b93bb9c8974344cc",
                &json!({"task":"inner work"}),
            ),
            tool_call_response(
                "ask-call",
                "ask_user",
                &serde_json::from_str::<serde_json::Value>(ask).expect("ask"),
            ),
        ],
    )
    .await;
    // No result message carries the inventory. The card streamed as live
    // progress before the step ended; Main stores a pause only from a PAUSED
    // terminal bound to its `hitl-interrupt` artifact, so this failed terminal
    // leaves no decidable card.
    assert!(
        frames.iter().all(|frame| !matches!(
            frame.payload.as_ref(),
            Some(execution_output_frame_v1::Payload::NodeEvent(event))
                if event.r#type == "full_message"
        )),
        "the static inventory is not published"
    );
    assert!(frames.iter().all(|frame| !matches!(
        frame.payload.as_ref(),
        Some(execution_output_frame_v1::Payload::AgentExecution(_))
    )));
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) =
        frames.last().and_then(|frame| frame.payload.as_ref())
    else {
        panic!("the mixed pause ends with a typed runtime failure");
    };
    assert_eq!(
        RuntimeErrorCodeV1::try_from(error.code),
        Ok(RuntimeErrorCodeV1::UnsupportedCapability)
    );
}

#[test]
fn a_static_pause_beside_a_nested_card_fails_typed_settled_and_acked() {
    std::thread::Builder::new()
        .name("static-beside-card-4mib-stack".to_owned())
        .stack_size(4 * 1024 * 1024)
        .spawn(|| {
            tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .expect("bounded mixed pause test runtime")
                .block_on(static_pause_beside_a_nested_card_lifecycle_case());
        })
        .expect("bounded mixed pause test thread")
        .join()
        .expect("mixed pause lifecycle fits the bounded thread stack");
}

/// The production lifecycle over the production assembler composition, with one
/// scripted model step: the frames it published, after it settled and was
/// acknowledged.
async fn static_lifecycle_frames(
    response: http::Response<tonic::body::Body>,
) -> Vec<ExecutionOutputFrameV1> {
    use crate::agents::pipeline_tests::scoped_tests::{STATIC_GRAPH, reference, saved_version};
    static_lifecycle_frames_with(
        BTreeMap::from([(
            (7, 8),
            saved_version("pipeline", STATIC_GRAPH, &json!({}), Vec::new()),
        )]),
        vec![reference((7, 8), "pipeline", "inner")],
        vec![response],
    )
    .await
}

/// [`static_lifecycle_frames`] over the given saved versions, root tools and
/// scripted model steps (in call order).
#[allow(clippy::too_many_lines)] // One end-to-end terminal proof keeps authority ordering explicit.
async fn static_lifecycle_frames_with(
    versions: BTreeMap<(u64, u64), serde_json::Value>,
    tools: Vec<serde_json::Value>,
    responses: Vec<http::Response<tonic::body::Body>>,
) -> Vec<ExecutionOutputFrameV1> {
    use crate::agents::pipeline_tests::scoped_tests::saved_runtime_for_project;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh())
        .await
        .expect("empty static pause lifecycle preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new static pause lifecycle spool must be empty");
    };
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let supervisor = InvocationSupervisor::new(admission.clone());
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &KindAgentInput {
            trace: Arc::clone(&trace),
            kind: AgentExecutionKind::Application,
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared static pause invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid static pause input must reach authorization");
    };
    let progress_state =
        FakeProgressState::new(std::iter::repeat_n(LiveProgressAction::Acknowledge, 32), []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    // The signed fixture command's resource project.
    let (platform, model_facade, _captured, _) = saved_runtime_for_project(
        &versions,
        responses
            .into_iter()
            .map(crate::transport::openai_compatible_facade::TestModelGatewayOutcome::Response)
            .collect(),
        7,
    );
    let lifecycle = Arc::new(NativeAuthorizedAgentLifecycle::new(
        Arc::new(StaticToolAssembler {
            tools,
            inner: crate::agents::native_runtime::NativeRuntimeAssembler::new(
                crate::agents::ordinary::OrdinaryNativeAgentAssembler::new(
                    platform,
                    model_facade,
                    Arc::new(
                        crate::toolkits::ToolAdmissionPolicy::new(&[], &BTreeMap::new())
                            .expect("empty tool policy"),
                    ),
                ),
                crate::agents::pipeline::PipelineNativeAgentAssembler::with_state(
                    Arc::new(InMemorySessionService::new()),
                    Arc::new(adk_rust::graph::MemoryCheckpointer::new()),
                ),
            ),
        }),
        connector.clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::new(|| NOW + 3),
        1,
        recovery_config(1),
    ));
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        retirer,
        Arc::new(connector),
        Arc::new(|| NOW + 3),
        recovery_config(1),
        lifecycle,
    );
    let invocation = match supervisor.submit(reservation, job) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!(
            "static pause lifecycle supervision failed: {}",
            rejected.error()
        ),
    };
    let completion = invocation
        .wait()
        .await
        .expect("static pause lifecycle result");
    let AgentAuthorizationJobCompletion::Authorized(completion) = completion else {
        panic!("the static pause lifecycle must own the authorized outcome");
    };
    supervisor
        .close()
        .await
        .expect("static pause lifecycle drain");
    assert!(matches!(
        completion.disposition(),
        AgentAuthorizedLifecycleDisposition::ExecutedSettledAcked { .. }
    ));
    let frames = progress_state
        .frames
        .lock()
        .expect("lifecycle frames")
        .clone();
    assert_eq!(admission.available_capacity(), 1);
    drop(temporary);
    frames
}

struct SandboxStopFixture {
    trace: Arc<Mutex<Vec<&'static str>>>,
    complete: bool,
}
#[async_trait]
impl crate::sandbox::dispatch::SandboxStopDelivery for SandboxStopFixture {
    async fn stop(
        &self,
        _: &crate::protocol::control::SandboxStopAuthority,
    ) -> Result<bool, crate::sandbox::dispatch::DispatchError> {
        self.trace.lock().unwrap().push("sandbox_stop");
        Ok(self.complete)
    }
}
struct StopAwareAssembler {
    inner: TestNativeAssembler,
    stop: Option<Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>>,
}
/// A completion that records when the lifecycle abandons it (the run's
/// browser session ends there, ADR-0049 decision 6).
struct AbandonRecordingCompletion {
    trace: Arc<Mutex<Vec<&'static str>>>,
}

#[async_trait]
impl NativeAgentCompletionSelector for AbandonRecordingCompletion {
    async fn select(self) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError> {
        FixedCompletion.select().await
    }

    async fn select_static_pause(
        self,
    ) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError> {
        self.select().await
    }

    async fn abandon(&mut self) {
        self.trace.lock().expect("trace").push("abandon");
    }
}

#[async_trait]
impl NativeAgentAssembler for StopAwareAssembler {
    type Completion = AbandonRecordingCompletion;
    fn sandbox_stop_delivery(
        &self,
    ) -> Option<Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>> {
        self.stop.clone()
    }
    async fn assemble(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        let trace = Arc::clone(&self.inner.trace);
        Ok(Box::pin(self.inner.assemble(assembly))
            .await?
            .map_completion(|FixedCompletion| AbandonRecordingCompletion { trace }))
    }
}
#[tokio::test(start_paused = true)]
async fn durable_stop_waits_for_confirmed_sandbox_termination() {
    Box::pin(run_durable_stop_case(Some(true))).await;
}
#[tokio::test(start_paused = true)]
async fn durable_stop_retains_delivery_when_sandbox_stop_is_pending() {
    Box::pin(run_durable_stop_case(Some(false))).await;
}

#[tokio::test(start_paused = true)]
async fn durable_stop_interrupts_only_the_owned_run_then_settles_cancelled() {
    Box::pin(run_durable_stop_case(None)).await;
}

#[allow(clippy::too_many_lines)] // Keep the Stop ownership trace in one fixture.
async fn run_durable_stop_case(sandbox_complete: Option<bool>) {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh())
        .await
        .expect("empty Stop lifecycle preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new Stop lifecycle spool must be empty");
    };
    let control = authorized_control_with_policy(
        Arc::clone(&trace),
        [
            DesiredExecutionStateV1::Running,
            DesiredExecutionStateV1::Cancelled,
        ],
    );
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let supervisor = InvocationSupervisor::new(admission.clone());
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &ValidAgentInput {
            trace: Arc::clone(&trace),
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared Stop invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid Stop input must reach authorization");
    };
    let progress_state = FakeProgressState::new([LiveProgressAction::Acknowledge], []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let started = Arc::new(Notify::new());
    let release = Arc::new(Semaphore::new(0));
    let lifecycle = Arc::new(NativeAuthorizedAgentLifecycle::new(
        Arc::new(StopAwareAssembler {
            inner: TestNativeAssembler {
                trace: Arc::clone(&trace),
                agent: Arc::new(GatedTextAgent {
                    started: Arc::clone(&started),
                    release: Arc::clone(&release),
                }),
                sensitive: false,
            },
            stop: sandbox_complete.map(|complete| {
                Arc::new(SandboxStopFixture {
                    trace: trace.clone(),
                    complete,
                }) as Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>
            }),
        }),
        connector.clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::new(|| NOW + 2),
        1,
        recovery_config(1),
    ));
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        retirer,
        Arc::new(connector),
        Arc::new(|| NOW + 2),
        recovery_config(1),
        lifecycle,
    );
    let invocation = match supervisor.submit(reservation, job) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!("Stop lifecycle supervision failed: {}", rejected.error()),
    };
    started.notified().await;
    tokio::time::advance(Duration::from_secs(10)).await;
    tokio::task::yield_now().await;
    let completion = invocation.wait().await.expect("Stop lifecycle result");
    release.add_permits(1);
    let AgentAuthorizationJobCompletion::Authorized(completion) = completion else {
        panic!("the Stop lifecycle must own the authorized outcome");
    };
    supervisor.close().await.expect("Stop lifecycle drain");

    if sandbox_complete == Some(false) {
        assert!(matches!(
            completion.disposition(),
            AgentAuthorizedLifecycleDisposition::RecoveryRequiredNoAck {
                code: "sandbox.stop_delivery_pending",
                retryable: true
            }
        ));
        let observed = trace.lock().unwrap();
        assert!(observed.contains(&"sandbox_stop"));
        assert!(!observed.contains(&"settlement"));
        assert!(!observed.contains(&"retire"));
        assert_eq!(progress_state.frames.lock().unwrap().len(), 1);
        return;
    }
    if sandbox_complete == Some(true) {
        let observed = trace.lock().unwrap();
        assert!(
            observed
                .iter()
                .position(|event| *event == "sandbox_stop")
                .unwrap()
                < observed
                    .iter()
                    .position(|event| *event == "settlement")
                    .unwrap()
        );
    }
    assert!(matches!(
        completion.disposition(),
        AgentAuthorizedLifecycleDisposition::ExecutedSettledAcked { sequence: 6, .. }
    ));
    let frames = progress_state.frames.lock().expect("Stop lifecycle frames");
    assert_eq!(frames.len(), 2);
    assert_eq!(
        restored_terminal_failure_kind(&frames[1]).expect("cancelled terminal"),
        RuntimeFailureKind::Cancelled
    );
    assert_eq!(admission.available_capacity(), 1);
    assert!(
        trace
            .lock()
            .expect("trace")
            .ends_with(&["settlement", "retire"])
    );
    // The cancelled run's completion is abandoned (its browser session
    // ended) once, before the claim is settled and released.
    {
        let observed = trace.lock().expect("trace");
        let abandoned = observed.iter().filter(|event| **event == "abandon").count();
        let at = observed.iter().position(|event| *event == "abandon");
        let settled = observed.iter().position(|event| *event == "settlement");
        assert_eq!(abandoned, 1, "{observed:?}");
        assert!(at < settled, "{observed:?}");
    }
    drop(temporary);
}

#[tokio::test(start_paused = true)]
async fn durable_stop_cancels_stalled_post_authorization_assembly_before_runner_start() {
    Box::pin(run_stop_during_assembly_case()).await;
}

#[allow(clippy::too_many_lines)] // Keep the cancellation-safe assembly proof in one trace.
async fn run_stop_during_assembly_case() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh())
        .await
        .expect("empty assembly lifecycle preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new assembly lifecycle spool must be empty");
    };
    let control = authorized_control_with_policy(
        Arc::clone(&trace),
        [
            DesiredExecutionStateV1::Running,
            DesiredExecutionStateV1::Cancelled,
        ],
    );
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1))
            .expect("assembly invocation admission"),
    );
    let supervisor = InvocationSupervisor::new(admission.clone());
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &ValidAgentInput {
            trace: Arc::clone(&trace),
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("assembly preparation config"),
    )
    .await
    .expect("prepared assembly invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid assembly input must reach authorization");
    };
    let progress_state = FakeProgressState::new([LiveProgressAction::Acknowledge], []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let assembly_started = Arc::new(Notify::new());
    let lifecycle = Arc::new(NativeAuthorizedAgentLifecycle::new(
        Arc::new(GatedNativeAssembler {
            started: Arc::clone(&assembly_started),
        }),
        connector.clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::new(|| NOW + 2),
        1,
        recovery_config(1),
    ));
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        retirer,
        Arc::new(connector),
        Arc::new(|| NOW + 2),
        recovery_config(1),
        lifecycle,
    );
    let invocation = match supervisor.submit(reservation, job) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!(
            "assembly lifecycle supervision failed: {}",
            rejected.error()
        ),
    };
    assembly_started.notified().await;
    tokio::time::advance(Duration::from_secs(10)).await;
    tokio::task::yield_now().await;
    let completion = invocation.wait().await.expect("assembly lifecycle result");
    let AgentAuthorizationJobCompletion::Authorized(completion) = completion else {
        panic!("the assembly lifecycle must own the authorized outcome");
    };
    supervisor.close().await.expect("assembly lifecycle drain");

    assert!(matches!(
        completion.disposition(),
        AgentAuthorizedLifecycleDisposition::ExecutedSettledAcked { sequence: 5, .. }
    ));
    let frames = progress_state
        .frames
        .lock()
        .expect("assembly lifecycle frames");
    assert_eq!(frames.len(), 1);
    assert_eq!(
        restored_terminal_failure_kind(&frames[0]).expect("assembly cancelled terminal"),
        RuntimeFailureKind::Cancelled
    );
    assert_eq!(admission.available_capacity(), 1);
    assert!(
        trace
            .lock()
            .expect("trace")
            .ends_with(&["settlement", "retire"])
    );
    drop(temporary);
}

#[tokio::test]
async fn deadline_during_native_run_preserves_completion_events_but_replaces_terminal_success() {
    Box::pin(run_deadline_during_native_case()).await;
}

#[allow(clippy::too_many_lines)] // Keep the non-cancellable deadline trace in one fixture.
async fn run_deadline_during_native_case() {
    const DEADLINE: i64 = NOW + 100_000;

    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh())
        .await
        .expect("empty deadline lifecycle preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new deadline lifecycle spool must be empty");
    };
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let supervisor = InvocationSupervisor::new(admission.clone());
    let clock = Arc::new(AtomicI64::new(NOW));
    let preparation_clock = Arc::clone(&clock);
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &ValidAgentInput {
            trace: Arc::clone(&trace),
        },
        Arc::new(move || preparation_clock.load(Ordering::SeqCst)),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared deadline invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid deadline input must reach authorization");
    };
    let progress_state =
        FakeProgressState::new(std::iter::repeat_n(LiveProgressAction::Acknowledge, 8), []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let started = Arc::new(Notify::new());
    let release = Arc::new(Semaphore::new(0));
    let lifecycle_clock = Arc::clone(&clock);
    let lifecycle = Arc::new(NativeAuthorizedAgentLifecycle::new(
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(GatedTextAgent {
                started: Arc::clone(&started),
                release: Arc::clone(&release),
            }),
            sensitive: false,
        }),
        connector.clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::new(move || lifecycle_clock.load(Ordering::SeqCst)),
        1,
        recovery_config(1),
    ));
    let job_clock = Arc::clone(&clock);
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        retirer,
        Arc::new(connector),
        Arc::new(move || job_clock.load(Ordering::SeqCst)),
        recovery_config(1),
        lifecycle,
    );
    let invocation = match supervisor.submit(reservation, job) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!(
            "deadline lifecycle supervision failed: {}",
            rejected.error()
        ),
    };
    started.notified().await;
    clock.store(DEADLINE, Ordering::SeqCst);
    release.add_permits(1);
    let completion = invocation.wait().await.expect("deadline lifecycle result");
    let AgentAuthorizationJobCompletion::Authorized(completion) = completion else {
        panic!("the deadline lifecycle must own the authorized outcome");
    };
    supervisor.close().await.expect("deadline lifecycle drain");

    assert!(matches!(
        completion.disposition(),
        AgentAuthorizedLifecycleDisposition::ExecutedSettledAcked { sequence: 13, .. }
    ));
    let frames = progress_state
        .frames
        .lock()
        .expect("deadline lifecycle frames");
    assert_eq!(frames.len(), 9);
    let event_types: Vec<_> = frames[..8]
        .iter()
        .map(|frame| match frame.payload.as_ref() {
            Some(execution_output_frame_v1::Payload::NodeEvent(event)) => event.r#type.as_str(),
            _ => panic!("deadline progress frame must carry a NodeEvent"),
        })
        .collect();
    assert_eq!(
        event_types,
        [
            "agent_start",
            "agent_llm_start",
            "agent_llm_chunk",
            "agent_llm_end",
            "partial_message",
            "pipeline_finish",
            "agent_response",
            "full_message",
        ]
    );
    assert_eq!(
        restored_terminal_failure_kind(&frames[8]).expect("deadline terminal"),
        RuntimeFailureKind::DeadlineExceeded
    );
    assert_eq!(admission.available_capacity(), 1);
    assert!(
        trace
            .lock()
            .expect("trace")
            .ends_with(&["settlement", "retire"])
    );
    drop(temporary);
}

#[tokio::test]
async fn supervisor_stop_race_returns_unpolled_authorization_for_noack_cleanup() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let outcome = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new execution spool must be empty");
    };
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let supervisor = InvocationSupervisor::new(admission.clone());
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &ValidAgentInput {
            trace: Arc::clone(&trace),
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid application input must reach authorization");
    };
    let (started_sender, started_receiver) = oneshot::channel();
    let lifecycle = Arc::new(GatedAuthorizedLifecycle {
        trace: Arc::clone(&trace),
        started: Mutex::new(Some(started_sender)),
        release: Arc::new(Semaphore::new(0)),
    });
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        Arc::new(recovery_retirer(Arc::clone(&trace), Ok(()))),
        Arc::new(FakeReplay::new(
            [ReplayResult::Acknowledged],
            Arc::clone(&trace),
        )),
        Arc::new(|| NOW),
        recovery_config(1),
        lifecycle,
    );
    supervisor.stop().expect("stop supervisor");

    let Err(rejected) = supervisor.submit(reservation, job) else {
        panic!("stopped supervisor must return unpolled authorization");
    };
    let (error, reservation, job) = rejected.into_parts();
    assert_eq!(error.code(), "invocation_supervision.closed");
    assert!(
        Box::pin(job.close_unstarted())
            .await
            .expect("unstarted cleanup")
            .is_none()
    );
    drop(reservation);
    assert!(started_receiver.await.is_err());
    assert_eq!(admission.available_capacity(), 1);
    assert_eq!(
        *trace.lock().expect("trace"),
        ["begin", "renew", "observe", "input"]
    );
    supervisor.close().await.expect("close supervisor");
    drop(temporary);
}

#[tokio::test]
async fn unknown_authorization_effect_closes_locally_without_output_or_command_ack() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, root) = root();
    let preflight = preflight(root, "worker-1");
    let outcome = preflight.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new execution spool must be empty");
    };
    let control = unavailable_authorization_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let supervisor = InvocationSupervisor::new(admission.clone());
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &ValidAgentInput {
            trace: Arc::clone(&trace),
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid application input must reach authorization");
    };
    let lifecycle = Arc::new(GatedAuthorizedLifecycle {
        trace: Arc::clone(&trace),
        started: Mutex::new(None),
        release: Arc::new(Semaphore::new(1)),
    });
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        Arc::new(recovery_retirer(Arc::clone(&trace), Ok(()))),
        Arc::new(FakeReplay::new(
            [ReplayResult::Acknowledged],
            Arc::clone(&trace),
        )),
        Arc::new(|| NOW),
        recovery_config(1),
        lifecycle,
    );
    let invocation = match supervisor.submit(reservation, job) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!("authorization supervision failed: {}", rejected.error()),
    };
    let completion = invocation.wait().await.expect("authorization job result");
    let AgentAuthorizationJobCompletion::Unknown(completion) = completion else {
        panic!("transport uncertainty must remain a no-ACK cleanup outcome");
    };
    assert_eq!(completion.execution_kind(), AgentExecutionKind::Application);
    assert!(completion.authorization_error().retryable());
    assert!(completion.lease_error().is_none());
    supervisor.close().await.expect("supervisor drain");

    assert_eq!(admission.available_capacity(), 1);
    assert_eq!(
        *trace.lock().expect("trace"),
        ["begin", "renew", "observe", "input", "authorize"]
    );
    drop(temporary);
}

#[tokio::test]
async fn publication_deadline_is_sampled_after_the_final_lease_poll() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (_temporary, control, terminal, admission) =
        pre_invocation_terminal_fixture(Arc::clone(&trace)).await;
    let replay = FakeReplay::new([ReplayResult::Acknowledged], Arc::clone(&trace));
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let completion = publish_pre_invocation_terminal(
        control,
        &retirer,
        &replay,
        terminal,
        Arc::new(|| i64::MAX),
        recovery_config(1),
    )
    .await
    .expect("deadline terminal completion");

    assert_eq!(completion.failure(), RuntimeFailureKind::DeadlineExceeded);
    assert_eq!(admission.available_capacity(), 1);
    let frames = replay.frames.lock().expect("frames");
    assert_eq!(frames[0].occurred_at_unix_millis, i64::MAX);
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = frames[0].payload.as_ref()
    else {
        panic!("canonical deadline terminal");
    };
    assert_eq!(error.code, RuntimeErrorCodeV1::DeadlineExceeded as i32);
    let trace = trace.lock().expect("trace");
    let final_poll = trace
        .windows(3)
        .position(|window| window == ["renew", "observe", "replay"]);
    assert!(final_poll.is_some(), "final lease poll must precede output");
}

#[tokio::test]
async fn final_stop_beats_both_the_proposed_failure_and_deadline() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (_temporary, control, terminal, admission) = pre_invocation_terminal_fixture_with_policy(
        Arc::clone(&trace),
        None,
        [
            DesiredExecutionStateV1::Running,
            DesiredExecutionStateV1::Running,
            DesiredExecutionStateV1::Cancelled,
        ],
    )
    .await;
    let replay = FakeReplay::new([ReplayResult::Acknowledged], Arc::clone(&trace));
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let completion = publish_pre_invocation_terminal(
        control,
        &retirer,
        &replay,
        terminal,
        Arc::new(|| i64::MAX),
        recovery_config(1),
    )
    .await
    .expect("cancellation terminal completion");

    assert_eq!(completion.failure(), RuntimeFailureKind::Cancelled);
    assert_eq!(admission.available_capacity(), 1);
    let frames = replay.frames.lock().expect("frames");
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = frames[0].payload.as_ref()
    else {
        panic!("canonical cancellation terminal");
    };
    assert_eq!(error.code, RuntimeErrorCodeV1::Cancelled as i32);
}

#[tokio::test]
async fn fatal_final_lease_loss_suppresses_output_settlement_and_retirement() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (_temporary, control, terminal, admission) =
        pre_invocation_terminal_fixture_with_policy(Arc::clone(&trace), Some(2), []).await;
    let replay = FakeReplay::new([ReplayResult::Acknowledged], Arc::clone(&trace));
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let error = publish_pre_invocation_terminal(
        control,
        &retirer,
        &replay,
        terminal,
        Arc::new(|| NOW),
        recovery_config(1),
    )
    .await
    .expect_err("fatal lease loss must suppress terminal output");

    assert_eq!(error.code(), "agent_failure_terminal.lease_lost");
    assert!(error.retryable());
    assert_eq!(admission.available_capacity(), 1);
    let trace = trace.lock().expect("trace");
    assert!(!trace.contains(&"replay"));
    assert!(!trace.contains(&"settlement"));
    assert!(!trace.contains(&"retire"));
}

#[tokio::test]
async fn exhausted_fresh_terminal_replay_retains_bytes_and_reports_safe_policy() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (_temporary, control, terminal, admission) =
        pre_invocation_terminal_fixture(Arc::clone(&trace)).await;
    let replay = FakeReplay::new([ReplayResult::Unavailable], Arc::clone(&trace));
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let error = publish_pre_invocation_terminal(
        control,
        &retirer,
        &replay,
        terminal,
        Arc::new(|| NOW),
        recovery_config(1),
    )
    .await
    .expect_err("bounded fresh terminal replay exhaustion");

    assert_eq!(error.code(), "agent_failure_terminal.output_unavailable");
    assert!(error.retryable());
    assert_eq!(admission.available_capacity(), 1);
    assert!(!trace.lock().expect("trace").contains(&"settlement"));
    assert!(!trace.lock().expect("trace").contains(&"retire"));
}

#[tokio::test]
async fn accepted_terminal_replays_settles_and_only_then_retires_the_command() {
    let (_temporary, _preflight, recovery, frame) = pending_terminal_recovery().await;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new([ReplayResult::Acknowledged], Arc::clone(&trace));
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let completion = recover_accepted_terminal(
        recovery_control(Arc::clone(&trace), false),
        &retirer,
        &replay,
        recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(2),
    )
    .await
    .expect("terminal recovery");

    assert_eq!(completion.execution_kind(), AgentExecutionKind::Application);
    assert_eq!(completion.sequence(), frame.sequence);
    assert_eq!(completion.settlement_receipt_id(), "settlement-receipt-1");
    assert_eq!(
        *trace.lock().expect("trace"),
        ["replay", "settlement", "retire"]
    );
}

#[tokio::test(start_paused = true)]
async fn a_late_lease_failure_cannot_revoke_confirmed_terminal_retirement() {
    let (_temporary, _preflight, recovery, frame) = pending_terminal_recovery().await;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new([ReplayResult::AdvanceAndAcknowledged], Arc::clone(&trace));
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let completion = recover_accepted_terminal(
        recovery_control_with_renew_failure(Arc::clone(&trace)),
        &retirer,
        &replay,
        recovery,
        Arc::new(|| NOW),
        ClaimLeaseMonitorConfig::new(Duration::from_millis(1)).expect("lease config"),
        recovery_config(1),
    )
    .await
    .expect("durable retirement wins late lease failure");

    assert_eq!(completion.sequence(), frame.sequence);
    assert_eq!(
        *trace.lock().expect("trace"),
        ["replay", "renew", "settlement", "retire"]
    );
}

#[tokio::test]
async fn reconnect_uses_a_fresh_exact_spool_and_stops_at_the_bound() {
    let (_temporary, preflight, recovery, _frame) = pending_terminal_recovery().await;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new(
        [
            ReplayResult::Unavailable,
            ReplayResult::DependencyUnavailable,
        ],
        Arc::clone(&trace),
    );
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let error = recover_accepted_terminal(
        recovery_control(Arc::clone(&trace), false),
        &retirer,
        &replay,
        recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(2),
    )
    .await
    .expect_err("bounded replay exhaustion");

    assert_eq!(error.code(), "agent_terminal_recovery.output_unavailable");
    assert!(error.retryable());
    assert_eq!(*trace.lock().expect("trace"), ["replay", "replay"]);
    let restored = preflight
        .prepare(fresh())
        .await
        .expect("exact terminal remains durable");
    assert_eq!(restored.kind(), AgentOutputPreflightKind::TerminalRecovery);
}

#[tokio::test]
async fn nonretryable_output_rejection_never_opens_a_second_session() {
    let (_temporary, _preflight, recovery, _frame) = pending_terminal_recovery().await;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new(
        [
            ReplayResult::AuthorizationFailed,
            ReplayResult::Acknowledged,
        ],
        Arc::clone(&trace),
    );
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let error = recover_accepted_terminal(
        recovery_control(Arc::clone(&trace), false),
        &retirer,
        &replay,
        recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(2),
    )
    .await
    .expect_err("authorization failure");

    assert_eq!(error.code(), "agent_terminal_recovery.output_rejected");
    assert!(!error.retryable());
    assert_eq!(*trace.lock().expect("trace"), ["replay"]);
}

#[tokio::test]
async fn frame_bound_cancellation_replaces_exact_bytes_and_gets_a_fresh_budget() {
    let (_temporary, _preflight, recovery, original) = pending_terminal_recovery().await;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new(
        [
            ReplayResult::Unavailable,
            ReplayResult::CancellationWon,
            ReplayResult::Unavailable,
            ReplayResult::Acknowledged,
        ],
        Arc::clone(&trace),
    );
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    recover_accepted_terminal(
        recovery_control(Arc::clone(&trace), false),
        &retirer,
        &replay,
        recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(2),
    )
    .await
    .expect("cancellation replacement");

    let frames = replay.frames.lock().expect("frames");
    assert_eq!(frames.len(), 4);
    assert_eq!(frames[0], original);
    assert_eq!(frames[1], original);
    assert_eq!(frames[2].sequence, original.sequence);
    assert_eq!(
        frames[2].occurred_at_unix_millis,
        original.occurred_at_unix_millis
    );
    assert_eq!(frames[2], frames[3]);
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = frames[2].payload.as_ref()
    else {
        panic!("canonical cancellation terminal");
    };
    assert_eq!(error.code, RuntimeErrorCodeV1::Cancelled as i32);
    assert_eq!(
        *trace.lock().expect("trace"),
        [
            "replay",
            "replay",
            "replay",
            "replay",
            "settlement",
            "retire"
        ]
    );
}

#[tokio::test]
async fn settlement_or_retirement_failure_cannot_skip_the_authority_order() {
    for (settlement_fails, retire_result, expected_trace, expected_code) in [
        (
            true,
            Ok(()),
            vec!["replay", "settlement"],
            "agent_terminal_recovery.settlement_failed",
        ),
        (
            false,
            Err(CommandRetirementClientError::DependencyUnavailable),
            vec!["replay", "settlement", "retire"],
            "command_bus.dependency_unavailable",
        ),
    ] {
        let (_temporary, _preflight, recovery, _frame) = pending_terminal_recovery().await;
        let trace = Arc::new(Mutex::new(Vec::new()));
        let replay = FakeReplay::new([ReplayResult::Acknowledged], Arc::clone(&trace));
        let retirer = recovery_retirer(Arc::clone(&trace), retire_result);

        let error = recover_accepted_terminal(
            recovery_control(Arc::clone(&trace), settlement_fails),
            &retirer,
            &replay,
            recovery,
            Arc::new(|| NOW),
            lease_config(),
            recovery_config(2),
        )
        .await
        .expect_err("terminal completion failure");

        assert_eq!(error.code(), expected_code);
        assert!(error.retryable());
        assert_eq!(*trace.lock().expect("trace"), expected_trace);
    }
}

#[tokio::test]
async fn a_second_frame_bound_winner_does_not_enter_a_replacement_loop() {
    for first_winner in [ReplayResult::CancellationWon, ReplayResult::DeadlineWon] {
        let (_temporary, _preflight, recovery, _frame) = pending_terminal_recovery().await;
        let trace = Arc::new(Mutex::new(Vec::new()));
        let replay = FakeReplay::new([first_winner, first_winner], Arc::clone(&trace));
        let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

        let error = recover_accepted_terminal(
            recovery_control(Arc::clone(&trace), false),
            &retirer,
            &replay,
            recovery,
            Arc::new(|| NOW),
            lease_config(),
            recovery_config(2),
        )
        .await
        .expect_err("a canonical replacement winner must not loop");

        assert_eq!(error.code(), "agent_terminal_recovery.output_rejected");
        assert_eq!(*trace.lock().expect("trace"), ["replay", "replay"]);
    }
}

// ---- FU-290: a terminal frame Main refuses is replaced once, never replayed forever ----

fn assert_canonical_failure(frame: &ExecutionOutputFrameV1, code: RuntimeErrorCodeV1) {
    assert!(frame.terminal);
    assert_eq!(failure_code(frame), code as i32);
    assert!(restored_terminal_failure_kind(frame).is_some());
}

/// A failure terminal is already canonical: when Main still refuses it there is
/// nothing safer to replace it with, so exactly one send is made and the error
/// is returned (the delivery layer then terminates the delivery).
#[tokio::test]
async fn a_canonical_failure_terminal_main_refuses_is_not_replaced() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (_temporary, control, terminal, admission) =
        pre_invocation_terminal_fixture(Arc::clone(&trace)).await;
    let replay = FakeReplay::new([ReplayResult::FrameRefused], Arc::clone(&trace));
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    let error = publish_pre_invocation_terminal(
        control,
        &retirer,
        &replay,
        terminal,
        Arc::new(|| NOW),
        recovery_config(4),
    )
    .await
    .expect_err("a refused canonical failure is not replaced");

    assert_eq!(error.code(), "agent_failure_terminal.output_rejected");
    assert!(!error.retryable());
    assert_eq!(replay.frames.lock().expect("frames").len(), 1);
    let trace = trace.lock().expect("trace");
    assert!(!trace.contains(&"settlement") && !trace.contains(&"retire"));
    assert_eq!(admission.available_capacity(), 1);
}

/// W3: the redelivery path (`recover_accepted_terminal`, the observed loop).
#[tokio::test]
async fn a_recovered_terminal_main_refuses_is_replaced_by_the_internal_failure() {
    let (_temporary, _preflight, recovery, original) = pending_terminal_recovery().await;
    assert!(restored_terminal_failure_kind(&original).is_none());
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new(
        [ReplayResult::FrameRefused, ReplayResult::Acknowledged],
        Arc::clone(&trace),
    );
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    recover_accepted_terminal(
        recovery_control(Arc::clone(&trace), false),
        &retirer,
        &replay,
        recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(1),
    )
    .await
    .expect("the replacement settles");

    let frames = replay.frames.lock().expect("frames");
    assert_eq!(frames.len(), 2);
    assert_eq!(frames[0], original);
    assert_eq!(frames[1].sequence, original.sequence);
    assert_eq!(
        frames[1].occurred_at_unix_millis,
        original.occurred_at_unix_millis
    );
    assert_canonical_failure(&frames[1], RuntimeErrorCodeV1::Internal);
    let ordered: Vec<_> = trace
        .lock()
        .expect("trace")
        .iter()
        .copied()
        .filter(|event| ["replay", "settlement", "retire"].contains(event))
        .collect();
    assert_eq!(ordered, ["replay", "replay", "settlement", "retire"]);
}

/// W2: a stop requested on the claim wins over the internal failure.
#[tokio::test]
async fn a_refused_terminal_is_replaced_by_cancellation_when_a_stop_was_requested() {
    let (_temporary, _preflight, recovery, _original) = pending_terminal_recovery().await;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new(
        [ReplayResult::FrameRefused, ReplayResult::Acknowledged],
        Arc::clone(&trace),
    );
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));

    recover_accepted_terminal(
        recovery_control_with_policy(
            Arc::clone(&trace),
            false,
            None,
            [DesiredExecutionStateV1::Cancelled],
        ),
        &retirer,
        &replay,
        recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(1),
    )
    .await
    .expect("the cancellation replacement settles");

    let frames = replay.frames.lock().expect("frames");
    assert_eq!(frames.len(), 2);
    assert_canonical_failure(&frames[1], RuntimeErrorCodeV1::Cancelled);
}

/// W4 + W6: after the spool swap the replacement is what every later delivery
/// (same process, or a new one over the same root) replays, and the original
/// bytes are never sent again. A refused canonical replacement ends in one send.
#[tokio::test]
async fn the_replacement_survives_a_crash_and_is_the_only_frame_replayed_afterwards() {
    let (temporary, root) = root();
    let first = preflight(root.clone(), "worker-1");
    let empty = first.prepare(fresh()).await.expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = empty else {
        panic!("new execution spool must be empty");
    };
    let (accepted, output) = empty.into_parts();
    let original = terminal_frame(&accepted);
    let mut spool = output.into_test_spool();
    spool.persist(original.clone()).expect("durable terminal");
    drop(spool);
    let AgentOutputPreflightOutcome::TerminalRecovery(recovery) =
        first.prepare(fresh()).await.expect("terminal recovery")
    else {
        panic!("durable terminal must route to recovery");
    };

    // Refused, replaced, then the process "crashes" before the ACK (the
    // replacement send is unavailable and the budget is one session).
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new(
        [ReplayResult::FrameRefused, ReplayResult::Unavailable],
        Arc::clone(&trace),
    );
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));
    let error = recover_accepted_terminal(
        recovery_control(Arc::clone(&trace), false),
        &retirer,
        &replay,
        *recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(1),
    )
    .await
    .expect_err("the crash happens before the replacement is acknowledged");
    assert!(error.retryable());
    drop(first);

    // A new process over the same root restores the replacement exactly.
    let second = preflight(root.clone(), "worker-1");
    let AgentOutputPreflightOutcome::TerminalRecovery(recovery) =
        second.prepare(fresh()).await.expect("restored")
    else {
        panic!("the replacement must route to terminal recovery");
    };
    let replay = FakeReplay::new([ReplayResult::Acknowledged], Arc::clone(&trace));
    recover_accepted_terminal(
        recovery_control(Arc::clone(&trace), false),
        &retirer,
        &replay,
        *recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(1),
    )
    .await
    .expect("the restored replacement settles");
    let sent = replay.frames.lock().expect("frames");
    assert_eq!(sent.len(), 1, "no third frame");
    assert_canonical_failure(&sent[0], RuntimeErrorCodeV1::Internal);
    assert_ne!(sent[0], original);
    assert_eq!(sent[0].sequence, original.sequence);

    drop(second);
    drop(temporary);
}

/// W5 (function level): a refused canonical failure is never replaced again;
/// a refused replacement stops after exactly two sends.
#[tokio::test]
async fn a_refused_canonical_failure_ends_the_replay_without_a_third_frame() {
    let (_temporary, _preflight, recovery, _original) = pending_terminal_recovery().await;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new(
        [ReplayResult::FrameRefused, ReplayResult::FrameRefused],
        Arc::clone(&trace),
    );
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));
    let error = recover_accepted_terminal(
        recovery_control(Arc::clone(&trace), false),
        &retirer,
        &replay,
        recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(4),
    )
    .await
    .expect_err("a refused replacement must not loop");
    assert!(!error.retryable());
    assert_eq!(error.code(), "agent_terminal_recovery.output_rejected");
    assert_eq!(replay.frames.lock().expect("frames").len(), 2);
    let trace = trace.lock().expect("trace");
    assert!(!trace.contains(&"settlement") && !trace.contains(&"retire"));
}

/// Guard: only a bound frame refusal replaces the terminal; an authorization
/// failure still returns after one send.
#[tokio::test]
async fn an_authorization_failure_never_replaces_the_terminal() {
    let (_temporary, _preflight, recovery, _original) = pending_terminal_recovery().await;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let replay = FakeReplay::new(
        [
            ReplayResult::AuthorizationFailed,
            ReplayResult::Acknowledged,
        ],
        Arc::clone(&trace),
    );
    let retirer = recovery_retirer(Arc::clone(&trace), Ok(()));
    recover_accepted_terminal(
        recovery_control(Arc::clone(&trace), false),
        &retirer,
        &replay,
        recovery,
        Arc::new(|| NOW),
        lease_config(),
        recovery_config(2),
    )
    .await
    .expect_err("authorization failure");
    assert_eq!(replay.frames.lock().expect("frames").len(), 1);
}

/// Scripted terminal replay behind the real progress fakes, so a whole
/// delivery can be driven through the processor.
#[derive(Clone)]
struct RefusingTerminalConnector {
    progress: FakeProgressConnector,
    terminal: Arc<FakeReplay>,
}

#[async_trait]
impl AgentProgressConnector for RefusingTerminalConnector {
    type Session = FakeProgressSession;
    type Replay = FakeProgressReplaySession;

    async fn connect_progress(
        &self,
        prepared: PreparedOutputSpool,
    ) -> Result<Self::Session, OutputGrpcError> {
        self.progress.connect_progress(prepared).await
    }

    async fn start_progress_replay(
        &self,
        prepared: PreparedOutputSpool,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<Self::Replay, OutputGrpcError> {
        self.progress
            .start_progress_replay(prepared, expected)
            .await
    }
}

#[async_trait]
impl AgentTerminalReplay for RefusingTerminalConnector {
    async fn replay_terminal(
        &self,
        spool: PreparedOutputSpool,
        verified: &crate::protocol::command::VerifiedAgentCommand,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<DurablyAckedTerminal, OutputGrpcError> {
        self.terminal
            .replay_terminal(spool, verified, expected)
            .await
    }
}

/// W5 (delivery level): a delivery whose canonical replacement is refused
/// again is TERMINATED (dead-lettered), not left to a 60 s NAK loop.
#[tokio::test]
async fn a_delivery_whose_canonical_terminal_is_refused_gets_a_terminating_verdict() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (_temporary, output_root) = root();
    let output = preflight(output_root, "worker-1");
    let AgentOutputPreflightOutcome::Empty(empty) = output.prepare(fresh()).await.expect("spool")
    else {
        panic!("empty")
    };
    let (accepted, prepared) = empty.into_parts();
    prepared
        .into_test_spool()
        .persist(terminal_frame(&accepted))
        .expect("pending terminal");
    let control = Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace: trace.clone(),
                claim_fixture: "accepted_claim",
                settlement_fails: false,
                authorize_disposition: Some(AuthorizeInvocationDispositionV1::AuthorizedNow),
                authorize_unavailable: false,
                renew_fail_after: None,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(VecDeque::new()),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("control"),
    );
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("admission"),
    );
    let retirer = Arc::new(recovery_retirer(trace.clone(), Ok(())));
    let terminal = Arc::new(FakeReplay::new(
        [ReplayResult::FrameRefused, ReplayResult::FrameRefused],
        trace.clone(),
    ));
    let replay = Arc::new(RefusingTerminalConnector {
        progress: FakeProgressConnector {
            state: FakeProgressState::new([], []),
        },
        terminal: terminal.clone(),
    });
    let lifecycle = Arc::new(GatedAuthorizedLifecycle {
        trace: trace.clone(),
        started: Mutex::new(None),
        release: Arc::new(Semaphore::new(1)),
    });
    let clock = Arc::new(|| NOW);
    let coordinator = super::agent_coordinator::AgentInvocationCoordinator::new(
        admission.clone(),
        control.clone(),
        retirer.clone(),
        replay.clone(),
        clock.clone(),
        recovery_config(4),
        lifecycle,
    );
    let processor = super::agent_delivery_processor::AgentDeliveryProcessor::new(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        output,
        control,
        retirer,
        replay,
        Arc::new(ValidAgentInput {
            trace: trace.clone(),
        }),
        clock,
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation"),
        recovery_config(4),
        coordinator,
    );
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("verified");
    let token = crate::transport::command_bus::delivery_token(&verified.command().idempotency_key);

    let verdict = processor
        .process_verified_delivery(bus_delivery(raw), verified)
        .await;
    processor.close().await.expect("drain");

    assert_eq!(
        verdict,
        crate::transport::command_bus::DeliveryVerdict::Poison {
            reason: crate::transport::command_bus::PoisonReason::TerminalRefused,
            delivery_token: Some(token),
        }
    );
    // Bounded: one exact replay, one replacement, then stop.
    assert_eq!(terminal.frames.lock().expect("frames").len(), 2);
    let events = trace.lock().expect("trace");
    assert!(!events.contains(&"settlement") && !events.contains(&"retire"));
    assert_eq!(admission.available_capacity(), 1);
}

#[test]
fn terminal_recovery_session_policy_matches_the_deployed_v1_bounds() {
    assert!(AgentTerminalRecoveryConfig::new(1).is_ok());
    assert!(AgentTerminalRecoveryConfig::new(8).is_ok());
    for invalid in [0, 9] {
        let error = AgentTerminalRecoveryConfig::new(invalid).expect_err("invalid session limit");
        assert_eq!(
            error.code(),
            "agent_terminal_recovery.invalid_configuration"
        );
        assert!(!error.retryable());
        assert!(matches!(
            error,
            AgentTerminalRecoveryError::InvalidConfiguration(_)
        ));
    }
}

fn checkpoint_delivery() -> super::agent_delivery::CheckpointAgentDelivery {
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("command");
    let mut response = claim_response();
    response.receipt.as_mut().expect("receipt").disposition =
        crate::protocol::elitea::runtime::v1::ClaimDispositionV1::RecoverAgentModelCheckpoint
            as i32;
    let inspection = crate::protocol::control::ModelCheckpointInspection::parse(
        &verified,
        response,
        "workload-1",
        "worker-1",
        NOW,
    )
    .expect("inspection");
    super::agent_delivery::test_checkpoint_delivery(bus_delivery(raw), verified, inspection)
}

#[tokio::test]
async fn checkpoint_output_reconciles_only_accepted_progress() {
    for case in 0..4 {
        let (_temporary, root) = root();
        let preflight = preflight(root, "worker-1");
        let AgentOutputPreflightOutcome::Empty(empty) =
            preflight.prepare(fresh()).await.expect("initial spool")
        else {
            panic!("empty spool")
        };
        let (accepted, output) = empty.into_parts();
        let mut spool = output.into_test_spool();
        if case != 0 {
            let mut fence = claim_response()
                .receipt
                .expect("receipt")
                .fence
                .expect("fence");
            fence.fence_token[0] ^= 1;
            let watermark = accepted.claim_handoff_watermark();
            let frame = match case {
                1 => progress_frame(&accepted, fence, watermark, watermark - 1),
                2 => progress_frame(&accepted, fence, watermark + 1, watermark),
                3 => terminal_frame(&accepted),
                _ => unreachable!(),
            };
            spool.persist(frame).expect("persisted output");
        }
        drop(spool);
        let result = preflight
            .prepare_checkpoint(&checkpoint_delivery())
            .await
            .expect("checkpoint preflight");
        if case <= 1 {
            let output = result.expect("ready checkpoint output");
            let mut spool = output.into_test_spool();
            assert_eq!(spool.pending_frame_count(), 0);
            let watermark = accepted.claim_handoff_watermark();
            let fence = claim_response()
                .receipt
                .expect("receipt")
                .fence
                .expect("fence");
            spool
                .persist(progress_frame(&accepted, fence, watermark + 1, watermark))
                .expect("reopened spool accepts the next output");
        } else {
            assert!(
                result.is_none(),
                "unacknowledged output must remain for replay"
            );
            assert!(
                preflight
                    .prepare_checkpoint(&checkpoint_delivery())
                    .await
                    .expect("reinspect")
                    .is_none()
            );
        }
    }
}

#[tokio::test]
async fn checkpoint_output_rejects_transport_identity_mismatch() {
    let (_temporary, root) = root();
    let preflight = preflight(root, "another-producer");
    assert!(matches!(
        preflight.prepare_checkpoint(&checkpoint_delivery()).await,
        Err(AgentOutputPreflightError::InvalidConfiguration(_))
    ));
}

#[tokio::test]
async fn checkpoint_supervisor_owns_authorization_after_waiter_drop_and_rejects_unstarted_work() {
    for stopped in [false, true] {
        let trace = Arc::new(Mutex::new(Vec::new()));
        let (_temporary, root) = root();
        let delivery = checkpoint_delivery();
        let output = preflight(root, "worker-1")
            .prepare_checkpoint(&delivery)
            .await
            .expect("preflight")
            .expect("empty output");
        let admission = InvocationAdmission::new(
            InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("admission"),
        );
        let control = authorized_control(trace.clone());
        let retirer = Arc::new(recovery_retirer(trace.clone(), Ok(())));
        let replay = Arc::new(FakeReplay::new([], trace.clone()));
        let (started_tx, started_rx) = oneshot::channel();
        let release = Arc::new(Semaphore::new(0));
        let lifecycle = Arc::new(GatedAuthorizedLifecycle {
            trace: trace.clone(),
            started: Mutex::new(Some(started_tx)),
            release: release.clone(),
        });
        let coordinator = super::agent_coordinator::AgentInvocationCoordinator::new(
            admission.clone(),
            control,
            retirer,
            replay,
            Arc::new(|| NOW),
            recovery_config(1),
            lifecycle,
        );
        let reservation = admission.reserve().await.expect("capacity");
        if stopped {
            coordinator.stop().expect("stop");
        }
        let result = coordinator.submit_checkpoint(
            delivery,
            output,
            reservation,
            Arc::new(ValidAgentInput {
                trace: trace.clone(),
            }),
            super::agent_lease::ClaimLeaseMonitorConfig::new(Duration::from_secs(10))
                .expect("lease config"),
        );
        if stopped {
            assert!(result.is_err());
            assert!(trace.lock().expect("trace").is_empty());
        } else {
            let waiter = result.expect("supervised recovery");
            started_rx.await.expect("authorized lifecycle started");
            drop(waiter);
            assert_eq!(admission.available_capacity(), 0);
            release.add_permits(1);
        }
        coordinator.close().await.expect("supervisor drain");
        assert_eq!(admission.available_capacity(), 1);
        assert_eq!(coordinator.active_count(), 0);
        if !stopped {
            let trace = trace.lock().expect("trace");
            assert!(!trace.contains(&"begin") && !trace.contains(&"authorize"));
            assert_eq!(
                trace
                    .iter()
                    .filter(|event| **event == "checkpoint_authorize")
                    .count(),
                1
            );
            assert_eq!(
                trace.iter().filter(|event| **event == "authorized").count(),
                1
            );
        }
    }
}

#[tokio::test]
async fn checkpoint_progress_replay_preserves_exact_bytes_and_closes_on_error() {
    for authorized in [true, false] {
        let (_temporary, root) = root();
        let preflight = preflight(root, "worker-1");
        let AgentOutputPreflightOutcome::Empty(empty) =
            preflight.prepare(fresh()).await.expect("initial spool")
        else {
            panic!("empty spool")
        };
        let (accepted, output) = empty.into_parts();
        let mut spool = output.into_test_spool();
        let fence = claim_response()
            .receipt
            .expect("receipt")
            .fence
            .expect("fence");
        let watermark = accepted.claim_handoff_watermark();
        let frame = progress_frame(&accepted, fence, watermark + 1, watermark);
        spool.persist(frame.clone()).expect("pending output");
        drop(spool);
        let state = FakeProgressState::new(
            [],
            [if authorized {
                ReplayProgressAction::Acknowledge
            } else {
                ReplayProgressAction::AuthorizationFailed
            }],
        );
        let connector = FakeProgressConnector {
            state: state.clone(),
        };
        let result = preflight
            .replay_checkpoint_progress(checkpoint_delivery(), &connector)
            .await;
        assert_eq!(result.is_ok(), authorized);
        assert_eq!(state.replays.load(Ordering::SeqCst), 1);
        assert_eq!(state.replay_closes.load(Ordering::SeqCst), 1);
        assert_eq!(state.connects.load(Ordering::SeqCst), 0);
        assert_eq!(state.sends.load(Ordering::SeqCst), 0);
        // ACK makes the spool empty; errors preserve the uncovered frame.
        let ready = preflight
            .prepare_checkpoint(&checkpoint_delivery())
            .await
            .expect("reinspect after replay");
        assert_eq!(ready.is_some(), authorized);
        if !authorized {
            state
                .replay_actions
                .lock()
                .expect("actions")
                .push_back(ReplayProgressAction::Acknowledge);
            preflight
                .replay_checkpoint_progress(checkpoint_delivery(), &connector)
                .await
                .expect("retry exact retained frame");
            assert_eq!(state.replays.load(Ordering::SeqCst), 2);
        }
    }
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // Keep the two whole-delivery cases and their ownership assertions together.
async fn checkpoint_delivery_processor_joins_supervision_or_replays_before_reclaim() {
    for case in 0..4 {
        let trace = Arc::new(Mutex::new(Vec::new()));
        let (_temporary, output_root) = root();
        let output = preflight(output_root, "worker-1");
        if case != 0 {
            let AgentOutputPreflightOutcome::Empty(empty) =
                output.prepare(fresh()).await.expect("spool")
            else {
                panic!("empty")
            };
            let (accepted, prepared) = empty.into_parts();
            let watermark = accepted.claim_handoff_watermark();
            let fence = claim_response()
                .receipt
                .expect("receipt")
                .fence
                .expect("fence");
            let mut frame = if case == 1 {
                progress_frame(&accepted, fence, watermark + 1, watermark)
            } else {
                terminal_frame(&accepted)
            };
            if case >= 2 {
                frame.sequence = watermark + 1;
                frame.event_id = format!(
                    "{}:{}",
                    frame.identity.as_ref().expect("identity").command_id,
                    frame.sequence
                );
                let proposal = frame.settlement_proposal.as_mut().expect("settlement");
                proposal.terminal_sequence = frame.sequence;
                proposal.terminal_event_id = frame.event_id.clone();
            }
            if case == 3 {
                let prior = frame.fence.as_mut().expect("prior fence");
                prior.claim_attempt -= 1;
                prior.lease_epoch -= 1;
                prior.fence_token[0] ^= 1;
            }
            prepared.into_test_spool().persist(frame).expect("pending");
        }
        let control = Arc::new(
            AgentControlClient::new(
                RecoveryControl {
                    trace: trace.clone(),
                    claim_fixture: "checkpoint",
                    settlement_fails: false,
                    authorize_disposition: Some(AuthorizeInvocationDispositionV1::AuthorizedNow),
                    authorize_unavailable: false,
                    renew_fail_after: None,
                    renew_fail_switch: None,
                    renew_attempts: AtomicUsize::new(0),
                    wrap_up: false,
                    observe_states: Mutex::new(VecDeque::new()),
                },
                ControlGrpcConfig {
                    deadline: Duration::from_secs(1),
                    workload_session_id: "workload-1".to_owned(),
                    producer_id: "worker-1".to_owned(),
                },
            )
            .expect("control"),
        );
        let admission = InvocationAdmission::new(
            InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("admission"),
        );
        let retirer = Arc::new(recovery_retirer(trace.clone(), Ok(())));
        let state = FakeProgressState::new([], [ReplayProgressAction::Acknowledge]);
        let replay = Arc::new(FakeProgressConnector {
            state: state.clone(),
        });
        let lifecycle = Arc::new(GatedAuthorizedLifecycle {
            trace: trace.clone(),
            started: Mutex::new(None),
            release: Arc::new(Semaphore::new(1)),
        });
        let clock = Arc::new(|| NOW);
        let coordinator = super::agent_coordinator::AgentInvocationCoordinator::new(
            admission.clone(),
            control.clone(),
            retirer.clone(),
            replay.clone(),
            clock.clone(),
            recovery_config(1),
            lifecycle,
        );
        let processor = super::agent_delivery_processor::AgentDeliveryProcessor::new(
            Arc::new(TestOnlyConformanceHmacAuthenticator),
            output,
            control,
            retirer,
            replay,
            Arc::new(ValidAgentInput {
                trace: trace.clone(),
            }),
            clock.clone(),
            admission.clone(),
            AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation"),
            recovery_config(1),
            coordinator,
        )
        .with_checkpoint_recovery(true);
        let raw = bytes("signed_command");
        let verified =
            parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
                .expect("verified");
        processor
            .process_verified_delivery(bus_delivery(raw), verified)
            .await;
        processor.close().await.expect("drain");
        let events = trace.lock().expect("trace");
        assert_eq!(
            events
                .iter()
                .filter(|x| **x == "checkpoint_authorize")
                .count(),
            usize::from(case == 0)
        );
        assert_eq!(
            events.iter().filter(|x| **x == "authorized").count(),
            usize::from(case == 0)
        );
        assert!(!events.contains(&"begin") && !events.contains(&"authorize"));
        assert_eq!(events.contains(&"retire"), case >= 2);
        assert_eq!(events.contains(&"settlement"), case >= 2);
        assert_eq!(state.replays.load(Ordering::SeqCst), usize::from(case == 1));
        if case >= 2 {
            let frames = state.frames.lock().expect("terminal frames");
            assert_eq!(frames.len(), 1);
            let mut expected = terminal_frame(&fresh());
            expected.sequence = fresh().claim_handoff_watermark() + 1;
            expected.event_id = format!(
                "{}:{}",
                expected.identity.as_ref().expect("identity").command_id,
                expected.sequence
            );
            let proposal = expected.settlement_proposal.as_mut().expect("settlement");
            proposal.terminal_sequence = expected.sequence;
            proposal.terminal_event_id = expected.event_id.clone();
            assert_eq!(frames[0], expected);
        }
        assert_eq!(admission.available_capacity(), 1);
    }
}

/// One whole checkpoint delivery over a spool that holds an unaccepted progress
/// frame. `superseded` binds the frame to the previous claim's fence.
struct CheckpointSpoolCase {
    trace: Arc<Mutex<Vec<&'static str>>>,
    state: Arc<FakeProgressState>,
    root: PathBuf,
    _temporary: tempfile::TempDir,
    admission: InvocationAdmission,
}

async fn run_checkpoint_delivery_with_pending_progress(
    superseded: bool,
    action: ReplayProgressAction,
) -> CheckpointSpoolCase {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let output = preflight(output_root.clone(), "worker-1");
    let AgentOutputPreflightOutcome::Empty(empty) = output.prepare(fresh()).await.expect("spool")
    else {
        panic!("empty")
    };
    let (accepted, prepared) = empty.into_parts();
    let watermark = accepted.claim_handoff_watermark();
    let mut fence = claim_response()
        .receipt
        .expect("receipt")
        .fence
        .expect("fence");
    if superseded {
        // The pending frame was spooled under claim 1; this delivery is claim 2.
        fence.claim_attempt -= 1;
        fence.lease_epoch -= 1;
        fence.fence_token[0] ^= 1;
    }
    let frame = progress_frame(&accepted, fence, watermark + 1, watermark);
    prepared.into_test_spool().persist(frame).expect("pending");
    let control = Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace: trace.clone(),
                claim_fixture: "checkpoint",
                settlement_fails: false,
                authorize_disposition: Some(AuthorizeInvocationDispositionV1::AuthorizedNow),
                authorize_unavailable: false,
                renew_fail_after: None,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(VecDeque::new()),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("control"),
    );
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("admission"),
    );
    let retirer = Arc::new(recovery_retirer(trace.clone(), Ok(())));
    let state = FakeProgressState::new([], [action]);
    let replay = Arc::new(FakeProgressConnector {
        state: state.clone(),
    });
    let lifecycle = Arc::new(GatedAuthorizedLifecycle {
        trace: trace.clone(),
        started: Mutex::new(None),
        release: Arc::new(Semaphore::new(1)),
    });
    let clock = Arc::new(|| NOW);
    let coordinator = super::agent_coordinator::AgentInvocationCoordinator::new(
        admission.clone(),
        control.clone(),
        retirer.clone(),
        replay.clone(),
        clock.clone(),
        recovery_config(1),
        lifecycle,
    );
    let processor = super::agent_delivery_processor::AgentDeliveryProcessor::new(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        output,
        control,
        retirer,
        replay,
        Arc::new(ValidAgentInput {
            trace: trace.clone(),
        }),
        clock,
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation"),
        recovery_config(1),
        coordinator,
    )
    .with_checkpoint_recovery(true);
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("verified");
    processor
        .process_verified_delivery(bus_delivery(raw), verified)
        .await;
    processor.close().await.expect("drain");
    CheckpointSpoolCase {
        trace,
        state,
        root: output_root,
        _temporary: temporary,
        admission,
    }
}

fn retired_records(root: &std::path::Path) -> usize {
    fn walk(dir: &std::path::Path, count: &mut usize) {
        for entry in std::fs::read_dir(dir).expect("spool directory") {
            let path = entry.expect("entry").path();
            if path.is_dir() {
                walk(&path, count);
            } else if path
                .extension()
                .is_some_and(|extension| extension == "retired")
            {
                *count += 1;
            }
        }
    }
    let mut count = 0;
    walk(root, &mut count);
    count
}

/// CR-MK-P09-hyd: claim 2 finds claim 1's unaccepted progress frame. Main can
/// only answer `STALE_FENCE` under the old fence, so the frame is retired as a
/// durable record and never replayed; the resumed run proceeds exactly once.
#[tokio::test]
async fn a_takeover_never_replays_a_superseded_claims_pending_progress() {
    let case = run_checkpoint_delivery_with_pending_progress(
        true,
        ReplayProgressAction::AuthorizationFailed,
    )
    .await;
    assert_eq!(case.state.replays.load(Ordering::SeqCst), 0);
    assert_eq!(case.state.sends.load(Ordering::SeqCst), 0);
    assert_eq!(retired_records(&case.root), 1);
    let events = case.trace.lock().expect("trace");
    // The takeover resumes under claim 2 once; nothing settles a failure.
    assert_eq!(
        events.iter().filter(|x| **x == "authorized").count(),
        1,
        "{events:?}"
    );
    assert!(!events.contains(&"settlement") && !events.contains(&"retire"));
    assert_eq!(case.admission.available_capacity(), 1);
}

/// A frame Main refuses as malformed, replayed under the current fence, settles
/// the canonical internal failure once, replaces the frame, and retires.
#[tokio::test]
async fn a_frame_main_refuses_settles_an_internal_failure_once_and_is_not_resent() {
    let case =
        run_checkpoint_delivery_with_pending_progress(false, ReplayProgressAction::RejectFrame)
            .await;
    assert_eq!(case.state.replays.load(Ordering::SeqCst), 1);
    let events = case.trace.lock().expect("trace");
    assert_eq!(events.iter().filter(|x| **x == "settlement").count(), 1);
    assert_eq!(events.iter().filter(|x| **x == "retire").count(), 1);
    assert!(!events.contains(&"authorized"));
    let frames = case.state.frames.lock().expect("frames");
    // Only the replacement terminal was delivered, at the refused frame's sequence.
    assert_eq!(frames.len(), 1);
    assert!(frames[0].terminal);
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = &frames[0].payload else {
        panic!("the replacement is a runtime failure");
    };
    assert_eq!(error.code, RuntimeErrorCodeV1::Internal as i32);
}

/// Stop wins while a progress frame is pending: the cancelled terminal replaces
/// it and settles once.
#[tokio::test]
async fn a_stop_wins_over_a_pending_progress_frame_and_settles_once() {
    let case =
        run_checkpoint_delivery_with_pending_progress(false, ReplayProgressAction::RejectCancelled)
            .await;
    let events = case.trace.lock().expect("trace");
    assert_eq!(events.iter().filter(|x| **x == "settlement").count(), 1);
    assert_eq!(events.iter().filter(|x| **x == "retire").count(), 1);
    let frames = case.state.frames.lock().expect("frames");
    assert_eq!(frames.len(), 1);
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = &frames[0].payload else {
        panic!("the replacement is a runtime failure");
    };
    assert_eq!(error.code, RuntimeErrorCodeV1::Cancelled as i32);
}

/// Output recovery over a spool that holds claim 1's unaccepted progress frame
/// at the sequence after Main's watermark (CR-MK-P09-hyd, parts D and I).
async fn output_recovery_over_pending_progress(
    claim_fixture: &'static str,
) -> (
    Vec<&'static str>,
    Vec<ExecutionOutputFrameV1>,
    usize,
    tempfile::TempDir,
) {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let seeding = preflight(output_root.clone(), "worker-1");
    let AgentOutputPreflightOutcome::Empty(empty) = seeding.prepare(fresh()).await.expect("spool")
    else {
        panic!("empty")
    };
    let (accepted, prepared) = empty.into_parts();
    let watermark = accepted.claim_handoff_watermark();
    let mut fence = claim_response()
        .receipt
        .expect("receipt")
        .fence
        .expect("fence");
    // Spooled by claim 1; the recovery claim in the fixture is newer.
    fence.claim_attempt -= 1;
    fence.lease_epoch -= 1;
    fence.fence_token[0] ^= 1;
    prepared
        .into_test_spool()
        .persist(progress_frame(&accepted, fence, watermark + 1, watermark))
        .expect("pending claim-1 progress");
    drop(seeding);
    let control = output_recovery_control(Arc::clone(&trace), claim_fixture);
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let progress_state = FakeProgressState::new([], []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let processor = native_agent_delivery_processor(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        preflight(output_root.clone(), "worker-1"),
        control,
        retirer,
        Arc::new(KindAgentInput {
            trace: Arc::clone(&trace),
            kind: AgentExecutionKind::Application,
        }),
        Arc::new(|| NOW),
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(ImmediateTextAgent),
            sensitive: false,
        }),
        connector,
        1,
        recovery_config(1),
    );
    processor
        .process(bus_delivery(signed_command_for_kind(
            AgentExecutionKind::Application,
        )))
        .await;
    processor.close().await.expect("delivery processor drain");
    assert_eq!(admission.available_capacity(), 1);
    let events = trace.lock().expect("trace").clone();
    let frames = progress_state.frames.lock().expect("frames").clone();
    let replays = progress_state.replays.load(Ordering::SeqCst);
    drop(processor);
    (events, frames, replays, temporary)
}

fn failure_code(frame: &ExecutionOutputFrameV1) -> i32 {
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = frame.payload.as_ref()
    else {
        panic!("a runtime failure terminal");
    };
    error.code
}

/// The ambiguous-invocation recovery used to wait forever behind the pending
/// frame ("`output_recovery_pending`"). The canonical failure now replaces the
/// exact frame at its own sequence and settles once; nothing is replayed.
#[tokio::test]
async fn output_recovery_replaces_a_pending_superseded_frame_and_settles_once() {
    let (events, frames, replays, _temporary) =
        output_recovery_over_pending_progress("claim_recover_ambiguous_invocation_noack").await;
    assert_eq!(
        events,
        ["claim", "renew", "observe", "settlement", "retire"]
    );
    assert_eq!(replays, 0);
    assert_eq!(frames.len(), 1);
    assert!(frames[0].terminal);
    assert_eq!(frames[0].sequence, 5);
    assert_eq!(
        failure_code(&frames[0]),
        RuntimeErrorCodeV1::Internal as i32
    );
}

/// Part D: Stop wins while output recovery is pending. The cancelled terminal
/// replaces the pending frame and settles exactly once.
#[tokio::test]
async fn a_stop_settles_cancelled_once_while_output_recovery_is_pending() {
    let (events, frames, replays, _temporary) =
        output_recovery_over_pending_progress("claim_recover_running_noack+cancelled").await;
    assert_eq!(
        events,
        ["claim", "renew", "observe", "settlement", "retire"]
    );
    assert_eq!(replays, 0);
    assert_eq!(frames.len(), 1);
    assert!(frames[0].terminal);
    assert_eq!(frames[0].sequence, 5);
    assert_eq!(
        failure_code(&frames[0]),
        RuntimeErrorCodeV1::Cancelled as i32
    );
}

// ---- FU-290 C: output recovery over a PENDING terminal frame ----

/// The fence claim 1 spooled its frames under; the recovery claim is newer.
fn superseded_claim_fence() -> ExecutionFenceV1 {
    let mut fence = claim_response()
        .receipt
        .expect("receipt")
        .fence
        .expect("fence");
    fence.claim_attempt -= 1;
    fence.lease_epoch -= 1;
    fence.fence_token[0] ^= 1;
    fence
}

/// Claim 1's completed terminal at `sequence`, unaccepted by Main.
fn superseded_success_terminal(
    fresh: &FreshAgentDelivery,
    sequence: u64,
) -> ExecutionOutputFrameV1 {
    let mut frame = terminal_frame(fresh);
    let from = frame.sequence;
    frame.event_id = frame
        .event_id
        .replace(&format!(":{from}"), &format!(":{sequence}"));
    frame.sequence = sequence;
    frame.claim_handoff_watermark = 4.min(sequence - 1);
    frame.fence = Some(superseded_claim_fence());
    let proposal = frame.settlement_proposal.as_mut().expect("proposal");
    proposal.terminal_event_id.clone_from(&frame.event_id);
    proposal.terminal_sequence = sequence;
    frame
}

/// Claim 1's canonical failure terminal at the sequence after the watermark.
fn superseded_failure_terminal(kind: RuntimeFailureKind) -> ExecutionOutputFrameV1 {
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("command");
    crate::protocol::output::build_agent_terminal_output_frame(
        &verified,
        &superseded_claim_fence(),
        crate::protocol::output::AgentTerminalOutput::Failure(kind),
        5,
        NOW,
        4,
    )
    .expect("failure terminal")
}

async fn seed_pending_terminal(
    output_root: &std::path::Path,
    pending: impl FnOnce(&FreshAgentDelivery) -> ExecutionOutputFrameV1,
) {
    let seeding = preflight(output_root.to_path_buf(), "worker-1");
    let AgentOutputPreflightOutcome::Empty(empty) = seeding.prepare(fresh()).await.expect("spool")
    else {
        panic!("empty")
    };
    let (accepted, prepared) = empty.into_parts();
    prepared
        .into_test_spool()
        .persist(pending(&accepted))
        .expect("pending terminal");
}

/// Drive one output-recovery claim through the whole processor. Returns the
/// trace and every frame the scripted terminal replay was asked to send.
async fn output_recovery_delivery(
    output_root: &std::path::Path,
    claim_fixture: &'static str,
    observe: Vec<DesiredExecutionStateV1>,
    replays: Vec<ReplayResult>,
) -> (Vec<&'static str>, Vec<ExecutionOutputFrameV1>) {
    let (_, events, sent) =
        output_recovery_verdict(output_root, claim_fixture, observe, replays).await;
    (events, sent)
}

async fn output_recovery_verdict(
    output_root: &std::path::Path,
    claim_fixture: &'static str,
    observe: Vec<DesiredExecutionStateV1>,
    replays: Vec<ReplayResult>,
) -> (
    crate::transport::command_bus::DeliveryVerdict,
    Vec<&'static str>,
    Vec<ExecutionOutputFrameV1>,
) {
    output_recovery_verdict_at(NOW, "observe", output_root, claim_fixture, observe, replays).await
}

/// `now` is the wall clock once `trigger` is in the trace; before that the
/// clock is `NOW`, so the claim and its lease are admitted as usual.
async fn output_recovery_verdict_at(
    now: i64,
    trigger: &'static str,
    output_root: &std::path::Path,
    claim_fixture: &'static str,
    observe: Vec<DesiredExecutionStateV1>,
    replays: Vec<ReplayResult>,
) -> (
    crate::transport::command_bus::DeliveryVerdict,
    Vec<&'static str>,
    Vec<ExecutionOutputFrameV1>,
) {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let control = Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace: Arc::clone(&trace),
                claim_fixture,
                settlement_fails: false,
                authorize_disposition: None,
                authorize_unavailable: false,
                renew_fail_after: None,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(observe.into_iter().map(|state| state as i32).collect()),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("output recovery control"),
    );
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let terminal = Arc::new(FakeReplay::new(replays, Arc::clone(&trace)));
    let connector = RefusingTerminalConnector {
        progress: FakeProgressConnector {
            state: FakeProgressState::new([], []),
        },
        terminal: Arc::clone(&terminal),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let processor = native_agent_delivery_processor(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        preflight(output_root.to_path_buf(), "worker-1"),
        control,
        retirer,
        Arc::new(KindAgentInput {
            trace: Arc::clone(&trace),
            kind: AgentExecutionKind::Application,
        }),
        late_clock(&trace, trigger, now),
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(ImmediateTextAgent),
            sensitive: false,
        }),
        connector,
        1,
        recovery_config(2),
    );
    let verdict = processor
        .process(bus_delivery(signed_command_for_kind(
            AgentExecutionKind::Application,
        )))
        .await;
    processor.close().await.expect("delivery processor drain");
    assert_eq!(admission.available_capacity(), 1);
    let events = trace.lock().expect("trace").clone();
    let sent = terminal.frames.lock().expect("frames").clone();
    (verdict, events, sent)
}

fn late_clock(
    trace: &Arc<Mutex<Vec<&'static str>>>,
    trigger: &'static str,
    now: i64,
) -> Arc<impl Fn() -> i64 + Send + Sync + 'static> {
    let trace = Arc::clone(trace);
    Arc::new(move || {
        if trace.lock().expect("trace").contains(&trigger) {
            now
        } else {
            NOW
        }
    })
}

fn count(events: &[&'static str], name: &str) -> usize {
    events.iter().filter(|event| **event == name).count()
}

fn assert_settled_once(events: &[&'static str]) {
    assert_eq!(count(events, "settlement"), 1, "{events:?}");
    assert_eq!(count(events, "retire"), 1, "{events:?}");
}

/// A stuck run whose terminal Main refused: the user's Stop must end it as
/// Cancelled, by replacing the exact pending terminal (never a second one).
#[tokio::test]
async fn a_stop_replaces_a_pending_terminal_main_refuses_and_settles_cancelled_once() {
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |fresh| superseded_success_terminal(fresh, 5)).await;
    let (events, sent) = output_recovery_delivery(
        &output_root,
        "claim_recover_running_noack+cancelled",
        vec![DesiredExecutionStateV1::Cancelled],
        vec![ReplayResult::FrameRefused, ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(sent.len(), 2, "the exact frame first, then one replacement");
    assert!(restored_terminal_failure_kind(&sent[0]).is_none());
    assert_eq!(sent[1].sequence, sent[0].sequence);
    assert_eq!(failure_code(&sent[1]), RuntimeErrorCodeV1::Cancelled as i32);
    assert_eq!(sent[1].fence, sent[0].fence, "bound to the recovery claim");
}

/// Same without a stop (an ambiguous invocation): the internal failure.
#[tokio::test]
async fn a_pending_terminal_main_refuses_is_replaced_by_internal_without_a_stop() {
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |fresh| superseded_success_terminal(fresh, 5)).await;
    let (events, sent) = output_recovery_delivery(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![ReplayResult::FrameRefused, ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(sent.len(), 2);
    assert_eq!(failure_code(&sent[1]), RuntimeErrorCodeV1::Internal as i32);
}

/// W3-1 (C3), mixed rollout: Main without a post-FU-299 kind's text refuses
/// its terminal; the Worker replaces it once with the kind's baseline
/// fallback at the same sequence, which that Main accepts, and the run
/// settles once, typed.
#[tokio::test]
async fn a_refused_post_baseline_failure_is_replaced_once_by_its_fallback_and_settles() {
    for (kind, fallback) in [
        (
            RuntimeFailureKind::CodeDeadlineInsufficient,
            RuntimeFailureKind::PipelineCodeFailed,
        ),
        (
            RuntimeFailureKind::FanoutDeadlineInsufficient,
            RuntimeFailureKind::PipelineToolFailed,
        ),
    ] {
        let (_temporary, output_root) = root();
        seed_pending_terminal(&output_root, |_| superseded_failure_terminal(kind)).await;
        let (events, sent) = output_recovery_delivery(
            &output_root,
            "claim_recover_ambiguous_invocation_noack",
            vec![],
            vec![ReplayResult::FrameRefused, ReplayResult::Acknowledged],
        )
        .await;
        assert_settled_once(&events);
        assert_eq!(sent.len(), 2, "{kind:?}: one replay, one replacement");
        assert_eq!(restored_terminal_failure_kind(&sent[0]), Some(kind));
        assert_eq!(restored_terminal_failure_kind(&sent[1]), Some(fallback));
        assert_eq!(sent[1].sequence, sent[0].sequence);
    }
}

/// W3-1 (C3): the substitution happens at most once. When Main refuses the
/// fallback too, nothing is substituted again: the FU-290 path dead-letters
/// the delivery after exactly two sends, and nothing settles.
#[tokio::test]
async fn a_refused_fallback_is_not_substituted_again() {
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |_| {
        superseded_failure_terminal(RuntimeFailureKind::CodeDeadlineInsufficient)
    })
    .await;
    let (verdict, events, sent) = output_recovery_verdict(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![
            ReplayResult::FrameRefused,
            ReplayResult::FrameRefused,
            ReplayResult::Acknowledged,
        ],
    )
    .await;
    assert_eq!(sent.len(), 2, "no third frame");
    assert_eq!(
        restored_terminal_failure_kind(&sent[1]),
        Some(RuntimeFailureKind::PipelineCodeFailed)
    );
    assert_eq!(count(&events, "settlement") + count(&events, "retire"), 0);
    assert!(matches!(
        verdict,
        crate::transport::command_bus::DeliveryVerdict::Poison {
            reason: crate::transport::command_bus::PoisonReason::TerminalRefused,
            ..
        }
    ));
}

/// A pending failure terminal Main accepts on replay settles with that very
/// frame; no second terminal is persisted next to it.
#[tokio::test]
async fn a_pending_failure_terminal_is_replayed_and_settled_without_a_second_terminal() {
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |_| {
        superseded_failure_terminal(RuntimeFailureKind::Internal)
    })
    .await;
    let (events, sent) = output_recovery_delivery(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(sent.len(), 1);
    assert_eq!(failure_code(&sent[0]), RuntimeErrorCodeV1::Internal as i32);
    assert_eq!(sent[0].sequence, 5);
}

/// A crash after persisting a Completed terminal and before the ack: Main
/// accepts the replay and the run settles Completed, once.
#[tokio::test]
async fn a_pending_success_terminal_is_replayed_and_settles_completed_once() {
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |fresh| superseded_success_terminal(fresh, 5)).await;
    let (events, sent) = output_recovery_delivery(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(sent.len(), 1);
    assert!(sent[0].terminal);
    assert!(matches!(
        sent[0].payload,
        Some(execution_output_frame_v1::Payload::AgentExecution(_))
    ));
}

/// Sequence guard: a terminal Main's watermark already covers is replayed as it
/// is (never followed by a fresh terminal); one beyond watermark+1 is left for
/// the exact recovery path (nothing is sent, settled or retired).
#[tokio::test]
async fn the_pending_terminal_sequence_guard_matches_the_nonterminal_rule() {
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |fresh| superseded_success_terminal(fresh, 4)).await;
    let (events, sent) = output_recovery_delivery(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![ReplayResult::Acknowledged],
    )
    .await;
    // Main covers it (its acceptance routes to settlement recovery, so this is
    // defensive): it is replayed exactly, never followed by a fresh terminal.
    assert_settled_once(&events);
    assert_eq!(sent.len(), 1, "one exact duplicate, no second terminal");
    assert_eq!(sent[0].sequence, 4);

    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |fresh| superseded_success_terminal(fresh, 6)).await;
    let (events, sent) = output_recovery_delivery(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![],
    )
    .await;
    assert_eq!(sent.len(), 0);
    assert!(!events.contains(&"observe"), "{events:?}");
    assert_eq!(count(&events, "settlement") + count(&events, "retire"), 0);
}

/// A repeated claim after settlement finds nothing to do: Main answers
/// SETTLED, the Worker replays and settles nothing.
#[tokio::test]
async fn a_repeated_recovery_claim_after_settlement_is_a_no_op() {
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |fresh| superseded_success_terminal(fresh, 5)).await;
    let (events, sent) = output_recovery_delivery(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(sent.len(), 1);

    let (events, sent) =
        output_recovery_delivery(&output_root, "claim_settled_ack", vec![], vec![]).await;
    assert_eq!(sent.len(), 0);
    assert_eq!(count(&events, "settlement"), 0, "{events:?}");
}

/// An older build's failure terminal: the same code and flags as the kind, but
/// a 257-byte text this build does not register.
fn superseded_unrecognised_failure_terminal(
    code: i32,
    retryable: bool,
    sequence: u64,
) -> ExecutionOutputFrameV1 {
    unrecognised_failure_terminal_under(&superseded_claim_fence(), code, retryable, sequence)
}

fn unrecognised_failure_terminal_under(
    fence: &ExecutionFenceV1,
    code: i32,
    retryable: bool,
    sequence: u64,
) -> ExecutionOutputFrameV1 {
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("command");
    let mut frame = crate::protocol::output::build_agent_terminal_output_frame(
        &verified,
        fence,
        crate::protocol::output::AgentTerminalOutput::Failure(RuntimeFailureKind::Internal),
        sequence,
        NOW,
        sequence - 1,
    )
    .expect("failure terminal");
    let error = crate::protocol::elitea::runtime::v1::RuntimeErrorV1 {
        code,
        safe_message: "x".repeat(257),
        retryable,
        ..Default::default()
    };
    let payload_digest = DigestV1 {
        algorithm: DigestAlgorithmV1::Sha256 as i32,
        value: digest::digest(&digest::SHA256, &error.encode_to_vec())
            .as_ref()
            .to_vec(),
    };
    frame.payload = Some(execution_output_frame_v1::Payload::RuntimeError(error));
    frame.payload_digest = Some(payload_digest.clone());
    frame
        .settlement_proposal
        .as_mut()
        .expect("proposal")
        .terminal_payload_digest = Some(payload_digest);
    frame
}

fn fanout_member_failed() -> (i32, bool) {
    let error = crate::protocol::output::runtime_error(RuntimeFailureKind::FanoutMemberFailed);
    (error.code, error.retryable)
}

/// The stranded run: the pending terminal carries text an older build wrote.
/// A stop ends it Cancelled: the frame is set aside as a record (never
/// replayed), and the canonical failure is the only terminal.
#[tokio::test]
async fn a_stop_replaces_a_pending_terminal_with_unrecognised_text_and_settles_cancelled_once() {
    let (_temporary, output_root) = root();
    let (code, retryable) = fanout_member_failed();
    seed_pending_terminal(&output_root, |_| {
        superseded_unrecognised_failure_terminal(code, retryable, 5)
    })
    .await;
    let (events, sent) = output_recovery_delivery(
        &output_root,
        "claim_recover_running_noack+cancelled",
        vec![DesiredExecutionStateV1::Cancelled],
        vec![ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(sent.len(), 1, "the old frame is never replayed");
    assert_eq!(sent[0].sequence, 5);
    assert_eq!(failure_code(&sent[0]), RuntimeErrorCodeV1::Cancelled as i32);
    assert!(restored_terminal_failure_kind(&sent[0]).is_some());
    assert_eq!(retired_records(&output_root), 1);
}

/// Without a stop the old kind is kept when its code and flag name exactly one
/// registered kind; a code this build does not know ends Internal.
#[tokio::test]
async fn a_pending_terminal_with_unrecognised_text_keeps_its_kind_or_ends_internal() {
    let unique = crate::protocol::output::runtime_error(RuntimeFailureKind::ModelRateLimited);
    for (code, retryable, expected) in [
        // One registered kind has this code and flag: kept.
        (unique.code, unique.retryable, unique.code),
        // Several kinds share the fan-out failure's code: not identifiable.
        (
            fanout_member_failed().0,
            fanout_member_failed().1,
            RuntimeErrorCodeV1::Internal as i32,
        ),
    ] {
        let (_temporary, output_root) = root();
        seed_pending_terminal(&output_root, |_| {
            superseded_unrecognised_failure_terminal(code, retryable, 5)
        })
        .await;
        let (events, sent) = output_recovery_delivery(
            &output_root,
            "claim_recover_ambiguous_invocation_noack",
            vec![],
            vec![ReplayResult::Acknowledged],
        )
        .await;
        assert_settled_once(&events);
        assert_eq!(sent.len(), 1);
        assert_eq!(failure_code(&sent[0]), expected);
        assert!(restored_terminal_failure_kind(&sent[0]).is_some());
        assert_eq!(retired_records(&output_root), 1);
    }
}

/// Only the text may be unrecognised: a frame that fails identity or output
/// binding validation is never replaced. (The spool itself refuses a frame with
/// an invalid fence, so that case cannot be seeded; `validate_fence` still runs.)
#[tokio::test]
async fn a_pending_terminal_failing_identity_validation_is_never_replaced() {
    let (code, retryable) = fanout_member_failed();
    for invalid in 0..2 {
        let (_temporary, output_root) = root();
        seed_pending_terminal(&output_root, |_| {
            let mut frame = superseded_unrecognised_failure_terminal(code, retryable, 5);
            if invalid == 0 {
                frame.event_id = "another-command:5".to_owned();
            } else {
                frame.logical_output_id = "agent-execution:another".to_owned();
            }
            frame
        })
        .await;
        let (events, sent) = output_recovery_delivery(
            &output_root,
            "claim_recover_ambiguous_invocation_noack",
            vec![],
            vec![],
        )
        .await;
        assert_eq!(sent.len(), 0);
        assert_eq!(
            count(&events, "settlement") + count(&events, "retire"),
            0,
            "{events:?}"
        );
        assert_eq!(retired_records(&output_root), 0);
    }
}

/// A terminal Main's watermark covers which this build cannot validate is left
/// alone (no fresh terminal, no replay, no record) and the delivery is
/// dead-lettered under its own reason, so it stops looping and can be found.
/// (Main settles a committed terminal through its stored proposal, so this is
/// an inconsistent-state guard.)
#[tokio::test]
async fn an_unvalidated_terminal_at_or_below_the_watermark_is_dead_lettered_untouched() {
    let (_temporary, output_root) = root();
    let (code, retryable) = fanout_member_failed();
    seed_pending_terminal(&output_root, |_| {
        superseded_unrecognised_failure_terminal(code, retryable, 4)
    })
    .await;
    let (verdict, events, sent) = output_recovery_verdict(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![],
    )
    .await;
    assert!(matches!(
        verdict,
        crate::transport::command_bus::DeliveryVerdict::Poison {
            reason: crate::transport::command_bus::PoisonReason::CommittedTerminalUnvalidated,
            delivery_token: Some(_),
        }
    ));
    assert_eq!(
        crate::transport::command_bus::PoisonReason::CommittedTerminalUnvalidated.code(),
        "committed_terminal_unvalidated"
    );
    assert_eq!(sent.len(), 0);
    assert!(!events.contains(&"observe"), "{events:?}");
    assert_eq!(count(&events, "settlement") + count(&events, "retire"), 0);
    assert_eq!(retired_records(&output_root), 0);
}

/// A pending CANONICAL failure terminal Main refuses cannot be made safer: the
/// delivery is terminated (dead-lettered), never looped, and nothing is added.
#[tokio::test]
async fn a_refused_pending_canonical_failure_on_the_output_recovery_route_is_dead_lettered() {
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |_| {
        superseded_failure_terminal(RuntimeFailureKind::Internal)
    })
    .await;
    let (verdict, events, sent) = output_recovery_verdict(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![ReplayResult::FrameRefused],
    )
    .await;
    assert!(matches!(
        verdict,
        crate::transport::command_bus::DeliveryVerdict::Poison {
            reason: crate::transport::command_bus::PoisonReason::TerminalRefused,
            ..
        }
    ));
    assert_eq!(sent.len(), 1, "one exact replay, no second terminal");
    assert_eq!(count(&events, "settlement") + count(&events, "retire"), 0);
}

/// One whole delivery on the model-checkpoint recovery route (what Main answers
/// for a RUNNING run whose invocation may have started, with no stop requested)
/// over a spool holding `pending`.
async fn checkpoint_delivery_over_pending_terminal(
    output_root: &std::path::Path,
    replays: Vec<ReplayResult>,
) -> (Vec<&'static str>, Vec<ExecutionOutputFrameV1>) {
    checkpoint_delivery_over_pending_terminal_at(NOW, "claim", output_root, replays).await
}

async fn checkpoint_delivery_over_pending_terminal_at(
    now: i64,
    trigger: &'static str,
    output_root: &std::path::Path,
    replays: Vec<ReplayResult>,
) -> (Vec<&'static str>, Vec<ExecutionOutputFrameV1>) {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let output = preflight(output_root.to_path_buf(), "worker-1");
    let control = Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace: trace.clone(),
                claim_fixture: "checkpoint",
                settlement_fails: false,
                authorize_disposition: Some(AuthorizeInvocationDispositionV1::AuthorizedNow),
                authorize_unavailable: false,
                renew_fail_after: None,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(VecDeque::new()),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("control"),
    );
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("admission"),
    );
    let retirer = Arc::new(recovery_retirer(trace.clone(), Ok(())));
    let terminal = Arc::new(FakeReplay::new(replays, trace.clone()));
    let replay = Arc::new(RefusingTerminalConnector {
        progress: FakeProgressConnector {
            state: FakeProgressState::new([], []),
        },
        terminal: terminal.clone(),
    });
    let lifecycle = Arc::new(GatedAuthorizedLifecycle {
        trace: trace.clone(),
        started: Mutex::new(None),
        release: Arc::new(Semaphore::new(1)),
    });
    let clock = late_clock(&trace, trigger, now);
    let coordinator = super::agent_coordinator::AgentInvocationCoordinator::new(
        admission.clone(),
        control.clone(),
        retirer.clone(),
        replay.clone(),
        clock.clone(),
        recovery_config(2),
        lifecycle,
    );
    let processor = super::agent_delivery_processor::AgentDeliveryProcessor::new(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        output,
        control,
        retirer,
        replay,
        Arc::new(ValidAgentInput {
            trace: trace.clone(),
        }),
        clock,
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation"),
        recovery_config(2),
        coordinator,
    )
    .with_checkpoint_recovery(true);
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("verified");
    processor
        .process_verified_delivery(bus_delivery(raw), verified)
        .await;
    processor.close().await.expect("drain");
    assert_eq!(admission.available_capacity(), 1);
    let events = trace.lock().expect("trace").clone();
    let sent = terminal.frames.lock().expect("frames").clone();
    (events, sent)
}

/// The stranded run without a stop: Main answers the checkpoint-recovery claim,
/// and the output preflight used to refuse the old build's terminal text on
/// every redelivery. It is now set aside and one canonical failure settles.
#[tokio::test]
async fn a_stranded_terminal_with_unrecognised_text_settles_on_the_checkpoint_route_without_a_stop()
{
    let unique = crate::protocol::output::runtime_error(RuntimeFailureKind::ModelRateLimited);
    for (code, retryable, expected) in [
        (
            fanout_member_failed().0,
            fanout_member_failed().1,
            RuntimeErrorCodeV1::Internal as i32,
        ),
        (unique.code, unique.retryable, unique.code),
    ] {
        let (_temporary, output_root) = root();
        seed_pending_terminal(&output_root, |_| {
            superseded_unrecognised_failure_terminal(code, retryable, 5)
        })
        .await;
        let (events, sent) = checkpoint_delivery_over_pending_terminal(
            &output_root,
            vec![ReplayResult::Acknowledged],
        )
        .await;
        assert_settled_once(&events);
        assert_eq!(sent.len(), 1, "the old frame is never replayed: {events:?}");
        assert_eq!(sent[0].sequence, 5);
        assert_eq!(failure_code(&sent[0]), expected);
        assert!(restored_terminal_failure_kind(&sent[0]).is_some());
        assert_eq!(retired_records(&output_root), 1);
    }
}

/// The checkpoint route keeps the typed refusal for a frame that fails identity
/// or output-binding validation, and for one not at watermark+1.
#[tokio::test]
async fn the_checkpoint_route_still_refuses_an_unrecognised_terminal_that_fails_other_checks() {
    let (code, retryable) = fanout_member_failed();
    for invalid in 0..3 {
        let (_temporary, output_root) = root();
        seed_pending_terminal(&output_root, |_| {
            let mut frame = superseded_unrecognised_failure_terminal(code, retryable, 5);
            match invalid {
                0 => frame.event_id = "another-command:5".to_owned(),
                1 => frame.logical_output_id = "agent-execution:another".to_owned(),
                _ => {
                    frame = superseded_unrecognised_failure_terminal(code, retryable, 7);
                }
            }
            frame
        })
        .await;
        let (events, sent) = checkpoint_delivery_over_pending_terminal(&output_root, vec![]).await;
        assert_eq!(sent.len(), 0, "{invalid}: {events:?}");
        assert_eq!(count(&events, "settlement") + count(&events, "retire"), 0);
        assert_eq!(retired_records(&output_root), 0);
    }
}

/// A plain accepted claim never meets a terminal Main has not accepted. If a
/// frame bound to this very claim, valid in everything but an old build's
/// unregistered failure text, is found, the delivery is retained under its own
/// code. Every other unvalidated or mis-bound frame fails closed as before.
#[tokio::test]
async fn a_fresh_claim_retains_only_a_fully_bound_frame_with_unregistered_text() {
    let (code, retryable) = fanout_member_failed();
    let current = || {
        claim_response()
            .receipt
            .expect("receipt")
            .fence
            .expect("fence")
    };
    for case in 0..4 {
        let (_temporary, output_root) = root();
        seed_pending_terminal(&output_root, |fresh| match case {
            // Bound to this claim: the only retained case.
            0 => unrecognised_failure_terminal_under(&current(), code, retryable, 5),
            // A valid terminal from another fence: fails closed.
            1 => superseded_success_terminal(fresh, 5),
            // Unregistered text, but from a foreign fence: fails closed.
            2 => superseded_unrecognised_failure_terminal(code, retryable, 5),
            // Bound, but not validating (another command's event id).
            _ => {
                let mut frame = unrecognised_failure_terminal_under(&current(), code, retryable, 5);
                frame.event_id = "another-command:5".to_owned();
                frame
            }
        })
        .await;
        let result = preflight(output_root.clone(), "worker-1")
            .prepare(fresh())
            .await;
        if case == 0 {
            let Ok(AgentOutputPreflightOutcome::RecoveryRequiredNoAck(retained)) = result else {
                panic!("the bound frame must be retained");
            };
            assert_eq!(
                retained.kind(),
                AgentOutputRecoveryRequiredKind::UnexpectedTerminal
            );
            assert_eq!(
                super::agent_delivery_processor::preflight_recovery_code(retained.kind()),
                "agent_delivery.fresh_claim_terminal_unexpected"
            );
        } else {
            let Err(error) = result else {
                panic!("case {case}: must fail closed");
            };
            assert_eq!(error.code(), "agent_output.invalid_durable_state");
        }
        assert_eq!(retired_records(&output_root), 0);
    }
}

fn node_recovery_delivery() -> super::agent_delivery::NodeRecoveryAgentDelivery {
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("command");
    let mut response = claim_response();
    let receipt = response.receipt.as_mut().expect("receipt");
    let fence = receipt.fence.clone().expect("fence");
    let now = receipt.lease_expires_at_unix_millis - 1000;
    receipt.disposition =
        crate::protocol::elitea::runtime::v1::ClaimDispositionV1::RecoverNodeVisit as i32;
    receipt.desired_state = DesiredExecutionStateV1::Suspended as i32;
    receipt.node_recovery_receipt_json =
        include_bytes!("../agents/graph/node_recovery_required_v1.fixture.json").to_vec();
    let inspection = crate::protocol::control::NodeRecoveryInspection::parse(
        &verified,
        response,
        &fence.workload_session_id,
        &fence.producer_id,
        now,
    )
    .expect("node recovery inspection");
    super::agent_delivery::test_node_recovery_delivery(bus_delivery(raw), verified, inspection)
}

/// A node-recovery claim: a fully validated terminal (canonical, or with an old
/// build's unregistered text) is retained under its own code, uncovered
/// progress keeps its replay code, and an unvalidated terminal fails closed.
#[tokio::test]
async fn a_node_recovery_claim_names_only_a_validated_pending_terminal() {
    let (code, retryable) = fanout_member_failed();
    for case in 0..4 {
        let (_temporary, output_root) = root();
        seed_pending_terminal(&output_root, |fresh| match case {
            0 => superseded_unrecognised_failure_terminal(code, retryable, 5),
            1 => superseded_failure_terminal(RuntimeFailureKind::Internal),
            2 => {
                let fence = claim_response()
                    .receipt
                    .expect("receipt")
                    .fence
                    .expect("fence");
                progress_frame(fresh, fence, 9, 8)
            }
            _ => {
                let mut frame = superseded_unrecognised_failure_terminal(code, retryable, 5);
                frame.event_id = "another-command:5".to_owned();
                frame
            }
        })
        .await;
        let result = preflight(output_root.clone(), "worker-1")
            .prepare_node_recovery(&node_recovery_delivery())
            .await;
        match (case, result) {
            (0 | 1, Ok(output)) => assert_eq!(
                output.retained_code(),
                Some("agent_delivery.node_recovery_terminal_unexpected"),
                "case {case}"
            ),
            (2, Ok(output)) => assert_eq!(
                output.retained_code(),
                Some("node_recovery.output_replay_required")
            ),
            (3, Err(error)) => assert_eq!(error.code(), "agent_output.invalid_durable_state"),
            _ => panic!("case {case}: unexpected outcome"),
        }
        assert_eq!(retired_records(&output_root), 0);
    }
}

/// Make the encrypted `.retired` record durable beside the pending frame and
/// stop there: the state a crash leaves after step 1 of the replacement.
fn link_retired_record_without_swap(
    output_root: &std::path::Path,
    sequence: u64,
    fence: &ExecutionFenceV1,
) {
    fn find(dir: &std::path::Path, name: &str) -> Option<PathBuf> {
        for entry in fs::read_dir(dir).ok()?.filter_map(Result::ok) {
            let path = entry.path();
            if path.is_dir() {
                if let Some(found) = find(&path, name) {
                    return Some(found);
                }
            } else if path.file_name().is_some_and(|n| n == name) {
                return Some(path);
            }
        }
        None
    }
    let live = find(output_root, &format!("{sequence:020}.frame")).expect("pending frame file");
    let retired = live.with_file_name(format!(
        "{sequence:020}-{:020}-{:020}.retired",
        fence.claim_attempt, fence.lease_epoch
    ));
    fs::hard_link(live, retired).expect("durable retired record");
}

/// F1, output-recovery route: a crash after the record and before the swap
/// leaves the same pending frame beside its record. The next claim redoes the
/// swap: one canonical terminal, one record, no empty spool, no model.
#[tokio::test]
async fn a_crash_between_the_record_and_the_swap_is_redone_on_the_output_recovery_route() {
    let (_temporary, output_root) = root();
    let (code, retryable) = fanout_member_failed();
    seed_pending_terminal(&output_root, |_| {
        superseded_unrecognised_failure_terminal(code, retryable, 5)
    })
    .await;
    link_retired_record_without_swap(&output_root, 5, &superseded_claim_fence());
    assert_eq!(retired_records(&output_root), 1);
    let (events, sent) = output_recovery_delivery(
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(sent.len(), 1);
    assert!(restored_terminal_failure_kind(&sent[0]).is_some());
    assert_eq!(
        retired_records(&output_root),
        1,
        "the record is not duplicated"
    );
    assert!(!events.contains(&"authorized"), "{events:?}");
}

/// F1, checkpoint route: the same crash window, and a claim there never sees
/// an empty spool (which would resume the model) while the record exists.
#[tokio::test]
async fn a_crash_between_the_record_and_the_swap_is_redone_on_the_checkpoint_route() {
    let (_temporary, output_root) = root();
    let (code, retryable) = fanout_member_failed();
    seed_pending_terminal(&output_root, |_| {
        superseded_unrecognised_failure_terminal(code, retryable, 5)
    })
    .await;
    link_retired_record_without_swap(&output_root, 5, &superseded_claim_fence());

    // Neither a checkpoint nor a node claim finds an empty spool.
    let probe = preflight(output_root.clone(), "worker-1");
    assert!(
        probe
            .prepare_checkpoint(&checkpoint_delivery())
            .await
            .expect("checkpoint preflight")
            .is_none(),
        "a retired terminal record must never leave an empty spool"
    );
    let node = probe
        .prepare_node_recovery(&node_recovery_delivery())
        .await
        .expect("node preflight");
    assert!(node.retained_code().is_some());
    drop(probe);

    let (events, sent) =
        checkpoint_delivery_over_pending_terminal(&output_root, vec![ReplayResult::Acknowledged])
            .await;
    assert_settled_once(&events);
    assert_eq!(sent.len(), 1);
    assert!(restored_terminal_failure_kind(&sent[0]).is_some());
    assert_eq!(retired_records(&output_root), 1);
    assert!(
        !events.contains(&"authorized"),
        "the model must not resume: {events:?}"
    );
}

/// F2: a frame Main's watermark covers is already committed; whatever Main
/// answers to its replay, it is never replaced.
#[tokio::test]
async fn a_terminal_main_already_committed_is_never_replaced() {
    for replay in [ReplayResult::FrameRefused, ReplayResult::CancellationWon] {
        let (_temporary, output_root) = root();
        seed_pending_terminal(&output_root, |fresh| superseded_success_terminal(fresh, 4)).await;
        let (verdict, events, sent) = output_recovery_verdict(
            &output_root,
            "claim_recover_ambiguous_invocation_noack",
            vec![],
            vec![replay, ReplayResult::Acknowledged],
        )
        .await;
        assert_eq!(sent.len(), 1, "no replacement frame");
        assert_eq!(sent[0].sequence, 4);
        assert_eq!(count(&events, "settlement") + count(&events, "retire"), 0);
        if matches!(replay, ReplayResult::FrameRefused) {
            assert!(matches!(
                verdict,
                crate::transport::command_bus::DeliveryVerdict::Poison {
                    reason: crate::transport::command_bus::PoisonReason::TerminalRefused,
                    ..
                }
            ));
        }
    }
}

/// F5: only the text may be unregistered. An unknown code, or a settlement
/// proposal that does not match, fails closed: nothing is replaced or sent.
#[tokio::test]
async fn an_unknown_code_or_a_bad_settlement_fails_closed() {
    let (code, retryable) = fanout_member_failed();
    for case in 0..2 {
        let (_temporary, output_root) = root();
        seed_pending_terminal(&output_root, |_| {
            if case == 0 {
                superseded_unrecognised_failure_terminal(9999, false, 5)
            } else {
                let mut frame = superseded_unrecognised_failure_terminal(code, retryable, 5);
                frame
                    .settlement_proposal
                    .as_mut()
                    .expect("proposal")
                    .requested_outcome =
                    crate::protocol::elitea::runtime::v1::ExecutionOutcomeV1::Succeeded as i32;
                frame
            }
        })
        .await;
        let (events, sent) = output_recovery_delivery(
            &output_root,
            "claim_recover_ambiguous_invocation_noack",
            vec![],
            vec![],
        )
        .await;
        assert_eq!(sent.len(), 0, "case {case}");
        assert_eq!(count(&events, "settlement") + count(&events, "retire"), 0);
        assert_eq!(retired_records(&output_root), 0);
    }
}

/// F6: one deadline rule on every route. A fine lease and a passed command
/// deadline end `DeadlineExceeded`, never Internal or a kept kind.
#[tokio::test]
async fn the_deadline_rule_is_the_same_on_every_terminal_route() {
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("command");
    let late = verified.command().deadline_unix_millis;
    let (code, retryable) = fanout_member_failed();
    let unique = crate::protocol::output::runtime_error(RuntimeFailureKind::ModelRateLimited);
    let deadline = RuntimeErrorCodeV1::DeadlineExceeded as i32;

    // Output recovery, an unrecognised terminal whose kind would be kept.
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |_| {
        superseded_unrecognised_failure_terminal(unique.code, unique.retryable, 5)
    })
    .await;
    let (_, events, sent) = output_recovery_verdict_at(
        late,
        "observe",
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(failure_code(&sent[0]), deadline, "output recovery");

    // A's replacement of a terminal Main refuses.
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |fresh| superseded_success_terminal(fresh, 5)).await;
    let (_, events, sent) = output_recovery_verdict_at(
        late,
        "observe",
        &output_root,
        "claim_recover_ambiguous_invocation_noack",
        vec![],
        vec![ReplayResult::FrameRefused, ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(failure_code(&sent[1]), deadline, "refused replacement");

    // The checkpoint route.
    let (_temporary, output_root) = root();
    seed_pending_terminal(&output_root, |_| {
        superseded_unrecognised_failure_terminal(code, retryable, 5)
    })
    .await;
    let (events, sent) = checkpoint_delivery_over_pending_terminal_at(
        late,
        "claim",
        &output_root,
        vec![ReplayResult::Acknowledged],
    )
    .await;
    assert_settled_once(&events);
    assert_eq!(failure_code(&sent[0]), deadline, "checkpoint route");
}

/// N3: `persist_terminal` only ever replaces an unrecognised-text failure
/// terminal. A canonical failure (or a result) found pending at its sequence is
/// refused: the original stays byte for byte and no record is written.
#[tokio::test]
async fn persist_terminal_never_replaces_a_canonical_pending_terminal() {
    for case in 0..2 {
        let (_temporary, output_root) = root();
        let original = std::sync::Arc::new(Mutex::new(None));
        let kept = Arc::clone(&original);
        seed_pending_terminal(&output_root, move |fresh| {
            let frame = if case == 0 {
                superseded_failure_terminal(RuntimeFailureKind::Internal)
            } else {
                superseded_success_terminal(fresh, 5)
            };
            *kept.lock().expect("original") = Some(frame.clone());
            frame
        })
        .await;
        let original = original.lock().expect("original").clone().expect("seeded");
        let probe = preflight(output_root.clone(), "worker-1");
        let output = probe.reopen_output_for_test(&fresh()).await;
        let different = superseded_failure_terminal(RuntimeFailureKind::DeadlineExceeded);
        let Err(error) = output.persist_terminal(&different).await else {
            panic!("case {case}: a canonical pending terminal must not be replaced");
        };
        assert!(
            matches!(
                error,
                OutputGrpcError::Spool(SpoolError::InvalidInput(
                    "a canonical pending terminal is never replaced"
                ))
            ),
            "case {case}"
        );
        let after = probe
            .reopen_output_for_test(&fresh())
            .await
            .into_test_spool();
        assert_eq!(after.pending_frame_count(), 1);
        assert_eq!(after.pending_replay_frame(), Some(original));
        assert_eq!(retired_records(&output_root), 0);
    }
}

/// Parks before its first event while holding a marker, like an agent
/// suspended inside a session write when its claim lease is lost.
struct ParkedAgent {
    started: Arc<Notify>,
    released: Arc<AtomicBool>,
}

struct ReleaseOnDrop(Arc<AtomicBool>);

impl Drop for ReleaseOnDrop {
    fn drop(&mut self) {
        self.0.store(true, Ordering::SeqCst);
    }
}

#[async_trait]
impl Agent for ParkedAgent {
    fn name(&self) -> &'static str {
        "root-agent"
    }

    fn description(&self) -> &'static str {
        "parked native lifecycle fixture"
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        &[]
    }

    async fn run(&self, _context: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        let started = Arc::clone(&self.started);
        let held = ReleaseOnDrop(Arc::clone(&self.released));
        Ok(Box::pin(async_stream::stream! {
            let _held = held;
            started.notify_one();
            std::future::pending::<()>().await;
            yield Ok(Event::with_id("never", "never"));
        }))
    }
}

fn authorized_control_failing_renewal(
    trace: Arc<Mutex<Vec<&'static str>>>,
    switch: Arc<AtomicBool>,
) -> Arc<AgentControlClient<RecoveryControl>> {
    Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace,
                claim_fixture: "accepted_claim",
                settlement_fails: false,
                authorize_disposition: Some(AuthorizeInvocationDispositionV1::AuthorizedNow),
                authorize_unavailable: false,
                renew_fail_after: None,
                renew_fail_switch: Some(switch),
                renew_attempts: AtomicUsize::new(0),
                wrap_up: false,
                observe_states: Mutex::new(VecDeque::new()),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("authorized control"),
    )
}

#[tokio::test(start_paused = true)]
#[allow(clippy::too_many_lines)] // One lifecycle story keeps lease loss and cleanup ordering together.
async fn lease_loss_releases_a_parked_agent_stream_and_retains_the_command() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh())
        .await
        .expect("empty lease-loss lifecycle preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new lease-loss lifecycle spool must be empty");
    };
    let renewals_fail = Arc::new(AtomicBool::new(false));
    let control =
        authorized_control_failing_renewal(Arc::clone(&trace), Arc::clone(&renewals_fail));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let supervisor = InvocationSupervisor::new(admission.clone());
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &ValidAgentInput {
            trace: Arc::clone(&trace),
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared lease-loss invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid lease-loss input must reach authorization");
    };
    let progress_state =
        FakeProgressState::new(std::iter::repeat_n(LiveProgressAction::Acknowledge, 4), []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let started = Arc::new(Notify::new());
    let released = Arc::new(AtomicBool::new(false));
    let lifecycle = Arc::new(NativeAuthorizedAgentLifecycle::new(
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(ParkedAgent {
                started: Arc::clone(&started),
                released: Arc::clone(&released),
            }),
            sensitive: false,
        }),
        connector.clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::new(|| NOW + 3),
        1,
        recovery_config(1),
    ));
    let (reservation, job) = AgentAuthorizationJob::new(
        *prepared,
        control,
        retirer,
        Arc::new(connector),
        Arc::new(|| NOW + 3),
        recovery_config(1),
        lifecycle,
    );
    let invocation = match supervisor.submit(reservation, job) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!(
            "lease-loss lifecycle supervision failed: {}",
            rejected.error()
        ),
    };
    started.notified().await;
    assert!(
        !released.load(Ordering::SeqCst),
        "the agent stream is parked mid-turn"
    );
    // From here every renewal fails; paused time advances to the next one.
    renewals_fail.store(true, Ordering::SeqCst);
    let completion = invocation
        .wait()
        .await
        .expect("lease-loss lifecycle result");
    let AgentAuthorizationJobCompletion::Authorized(completion) = completion else {
        panic!("the lease-loss lifecycle must own the authorized outcome");
    };
    supervisor
        .close()
        .await
        .expect("lease-loss lifecycle drain");

    assert!(
        matches!(
            completion.disposition(),
            AgentAuthorizedLifecycleDisposition::RecoveryRequiredNoAck { .. }
        ),
        "lease loss retains the command for recovery"
    );
    assert!(
        released.load(Ordering::SeqCst),
        "the parked agent stream (and any session write it held) is released"
    );
    let observed = trace.lock().expect("trace");
    assert!(observed.contains(&"renew"));
    assert!(!observed.contains(&"settlement"));
    assert!(!observed.contains(&"retire"));
    drop(observed);
    assert_eq!(admission.available_capacity(), 1);
    drop(temporary);
}

/// FU-227: every per-card pause frame says more cards may follow; existing
/// metadata is kept and a non-object is refused instead of overwritten.
#[test]
fn per_card_pause_frames_carry_the_pause_progress_marker() {
    use crate::protocol::elitea::runtime::v1::NodeEventV1;
    let mut empty = NodeEventV1 {
        r#type: "agent_hitl_interrupt".to_owned(),
        ..NodeEventV1::default()
    };
    super::output_delivery::stamp_pause_progress(&mut empty).expect("stamp");
    assert_eq!(
        serde_json::from_slice::<serde_json::Value>(&empty.response_metadata).expect("json"),
        json!({"pause_progress": true})
    );
    let mut card = NodeEventV1 {
        r#type: "agent_hitl_interrupt".to_owned(),
        response_metadata: serde_json::to_vec(&json!({"hitl_interrupts": [{"id": "c1"}]}))
            .expect("json"),
        ..NodeEventV1::default()
    };
    super::output_delivery::stamp_pause_progress(&mut card).expect("stamp");
    assert_eq!(
        serde_json::from_slice::<serde_json::Value>(&card.response_metadata).expect("json"),
        json!({"hitl_interrupts": [{"id": "c1"}], "pause_progress": true})
    );
    let mut not_object = NodeEventV1 {
        r#type: "agent_hitl_interrupt".to_owned(),
        response_metadata: b"[1]".to_vec(),
        ..NodeEventV1::default()
    };
    assert!(super::output_delivery::stamp_pause_progress(&mut not_object).is_err());
}

/// A model turn that has produced some text and is still working: it never
/// ends on its own (only a stop ends it).
struct UnfinishedTurnAgent;

#[async_trait]
impl Agent for UnfinishedTurnAgent {
    fn name(&self) -> &'static str {
        "root-agent"
    }

    fn description(&self) -> &'static str {
        "a turn still working when the thread is taken back"
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        &[]
    }

    async fn run(&self, context: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        use adk_rust::futures::StreamExt as _;
        let mut event = Event::with_id("llm-1", context.invocation_id());
        event.timestamp = Utc
            .timestamp_millis_opt(NOW + 1)
            .single()
            .expect("valid fixture time");
        event.author = self.name().to_owned();
        event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::Text {
                text: "half done".to_owned(),
            }],
        });
        event.llm_response.partial = true;
        Ok(Box::pin(stream::iter([Ok(event)]).chain(stream::pending())))
    }
}

/// The cloud turn's completion as `OrdinaryAgentCompletion` does it: the
/// wrap-up is the turn's, `select` publishes (counted) and appends the note.
struct WrapUpCompletion {
    wrap_up: Arc<crate::workspace_run::wrap_up::WrapUp>,
    published: Arc<AtomicUsize>,
}

#[async_trait]
impl NativeAgentCompletionSelector for WrapUpCompletion {
    async fn select(self) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError> {
        self.published.fetch_add(1, Ordering::SeqCst);
        assert!(
            self.wrap_up.requested(),
            "the turn completes only because it was taken back"
        );
        Ok(CompletedAgentBrowserOutput::fixture(
            crate::workspace_run::wrap_up::NOTE,
        ))
    }

    async fn select_static_pause(
        self,
    ) -> Result<CompletedAgentBrowserOutput, NativeAgentAssemblyError> {
        self.select().await
    }

    fn wrap_up(&self) -> Option<Arc<crate::workspace_run::wrap_up::WrapUp>> {
        Some(Arc::clone(&self.wrap_up))
    }
}

struct WrapUpAssembler {
    inner: TestNativeAssembler,
    wrap_up: Arc<crate::workspace_run::wrap_up::WrapUp>,
    published: Arc<AtomicUsize>,
}

#[async_trait]
impl NativeAgentAssembler for WrapUpAssembler {
    type Completion = WrapUpCompletion;

    async fn assemble(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        let (wrap_up, published) = (Arc::clone(&self.wrap_up), Arc::clone(&self.published));
        Ok(self
            .inner
            .assemble(assembly)
            .await?
            .map_completion(|FixedCompletion| WrapUpCompletion { wrap_up, published }))
    }
}

/// ADR-0034 take back during a cloud turn: the lease poll says
/// `workspace_wrap_up` while the model is still working. The lifecycle
/// requests the wrap-up, stops the run cooperatively once no workspace tool
/// call is in flight, and the turn COMPLETES (its work published once, the
/// answer carrying the note), never a cancellation or failure.
#[tokio::test]
#[allow(clippy::too_many_lines)] // One end-to-end lifecycle, as the case above.
async fn a_taken_back_cloud_turn_wraps_up_and_completes_once() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh_for_kind(AgentExecutionKind::Adhoc))
        .await
        .expect("empty native lifecycle preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new native lifecycle spool must be empty");
    };
    let control = Arc::new(
        AgentControlClient::new(
            RecoveryControl {
                trace: Arc::clone(&trace),
                claim_fixture: "accepted_claim",
                settlement_fails: false,
                authorize_disposition: Some(AuthorizeInvocationDispositionV1::AuthorizedNow),
                authorize_unavailable: false,
                renew_fail_after: None,
                renew_fail_switch: None,
                renew_attempts: AtomicUsize::new(0),
                wrap_up: true,
                observe_states: Mutex::new(VecDeque::new()),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("authorized control"),
    );
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &KindAgentInput {
            trace: Arc::clone(&trace),
            kind: AgentExecutionKind::Adhoc,
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared native invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid native input must reach authorization");
    };
    let progress_state =
        FakeProgressState::new(std::iter::repeat_n(LiveProgressAction::Acknowledge, 16), []);
    let connector = FakeProgressConnector {
        state: Arc::clone(&progress_state),
    };
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let wrap_up = Arc::new(crate::workspace_run::wrap_up::WrapUp::default());
    let published = Arc::new(AtomicUsize::new(0));
    let coordinator = native_agent_coordinator(
        admission.clone(),
        Arc::new(WrapUpAssembler {
            inner: TestNativeAssembler {
                trace: Arc::clone(&trace),
                agent: Arc::new(UnfinishedTurnAgent),
                sensitive: false,
            },
            wrap_up: Arc::clone(&wrap_up),
            published: Arc::clone(&published),
        }),
        connector.clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::new(|| NOW + 2),
        1,
        recovery_config(1),
    );
    let invocation = match coordinator.submit(*prepared) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!("native coordination failed: {}", rejected.error()),
    };
    let completion = tokio::time::timeout(Duration::from_secs(20), invocation.wait())
        .await
        .expect("the taken-back turn ends without waiting for the model")
        .expect("native lifecycle result");
    let AgentAuthorizationJobCompletion::Authorized(completion) = completion else {
        panic!("the native lifecycle must own the authorized outcome");
    };
    coordinator.close().await.expect("native lifecycle drain");
    assert!(
        matches!(
            completion.disposition(),
            AgentAuthorizedLifecycleDisposition::ExecutedSettledAcked { .. }
        ),
        "the turn completes and settles"
    );
    assert!(wrap_up.requested());
    assert_eq!(
        published.load(Ordering::SeqCst),
        1,
        "published exactly once"
    );
    let frames = progress_state.frames.lock().expect("frames");
    let terminal = frames.last().expect("terminal frame");
    assert!(terminal.terminal);
    assert!(
        matches!(
            terminal.payload,
            Some(execution_output_frame_v1::Payload::AgentExecution(_))
        ),
        "a completed answer, not a runtime error"
    );
    drop(frames);
    drop(temporary);
}

#[test]
fn a_full_message_with_the_step_limit_flag_is_the_step_limit_terminal() {
    use super::output_delivery::terminal_state_for_result_event;
    use crate::protocol::elitea::runtime::v1::NodeEventV1;
    let event = |event_type: &str, metadata: serde_json::Value| NodeEventV1 {
        r#type: event_type.to_owned(),
        response_metadata: serde_json::to_vec(&metadata).expect("metadata JSON"),
        ..NodeEventV1::default()
    };
    assert_eq!(
        terminal_state_for_result_event(&event("full_message", json!({"thread_id": "t"}))),
        Some(AgentTerminalState::Completed)
    );
    assert_eq!(
        terminal_state_for_result_event(&event(
            "full_message",
            json!({"step_limit_reached": false})
        )),
        Some(AgentTerminalState::Completed)
    );
    assert_eq!(
        terminal_state_for_result_event(&event(
            "full_message",
            json!({"step_limit_reached": true})
        )),
        Some(AgentTerminalState::StepLimitReached)
    );
    // Only a result event can carry the flag.
    assert_eq!(
        terminal_state_for_result_event(&event(
            "agent_response",
            json!({"step_limit_reached": true})
        )),
        None
    );
}

const PROGRESS_FAULT_CHILD_ENV: &str = "ELITEA_PROGRESS_FAULT_LINE_CHILD";

/// FU-299 worked case: a progress update Main refuses is one fault line on
/// the operator stream: the registry sentence as `msg`, the code, the legacy
/// `event`/`error_code`/`retryable` fields, a cause chain rendered only by the
/// Worker's safe renderers, and the run's `support_ref` from its span.
#[test]
fn progress_rejection_is_one_readable_fault_line() {
    let output = elitea_faults::logtest::run_child(
        "execution::output_delivery_tests::progress_rejection_fault_line_child",
        PROGRESS_FAULT_CHILD_ENV,
    );
    let lines = output.operator_lines();
    let failed: Vec<_> = lines
        .iter()
        .filter(|line| line["event"] == "agent_progress_publication_failed")
        .collect();
    assert_eq!(failed.len(), 1, "{}", output.stdout);
    let line = failed[0];
    let code = elitea_faults::codes::AGENT_PROGRESS_OUTPUT_REJECTED;
    assert_eq!(line["level"], "WARN");
    assert_eq!(line["msg"], code.sentence());
    assert_eq!(line["code"], code.as_str());
    assert_eq!(line["error_code"], code.as_str());
    assert_eq!(line["action"], code.action());
    assert_eq!(line["retryable"], false);
    assert_eq!(line["execution_id"], "exec-progress");
    assert_eq!(line["support_ref"], "exec-progress");
    assert_eq!(
        line["cause"],
        json!([
            "output",
            "output session: the scripted progress session is not authorized"
        ])
    );
    assert!(
        !output.stdout.contains("PROGRESS-CONTENT-CANARY"),
        "{}",
        output.stdout
    );
    println!(
        "FU-299 progress rejection line: {}",
        serde_json::Value::Object(line.clone())
    );
}

#[test]
fn progress_rejection_fault_line_child() {
    use tracing::Instrument as _;
    use tracing_subscriber::layer::SubscriberExt as _;
    use tracing_subscriber::util::SubscriberInitExt as _;

    if !elitea_faults::logtest::is_child(PROGRESS_FAULT_CHILD_ENV) {
        return;
    }
    tracing_subscriber::registry()
        .with(
            crate::diagnostics::log_layer(Some("info"), std::io::stdout).expect("operator stream"),
        )
        .init();
    let runtime = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .expect("child runtime");
    runtime.block_on(async {
        let state = FakeProgressState::new([LiveProgressAction::AuthorizationFailed], []);
        let (_temporary, verified, mut publisher) =
            fresh_progress_publisher(Arc::clone(&state), 2).await;
        let span = tracing::info_span!(
            "agent.delivery",
            execution_id = "exec-progress",
            support_ref = "exec-progress"
        );
        let error = publisher
            .publish(&verified, browser_progress("PROGRESS-CONTENT-CANARY"), NOW)
            .instrument(span)
            .await
            .expect_err("an unauthorized progress session refuses the update");
        assert_eq!(error.code(), "agent_progress.output_rejected");
    });
    elitea_faults::logtest::child_ran();
}

/// Each `code()` string of the progress and preflight errors is the code of
/// its registered `Fault`, so the fault line and `error_code` never disagree.
#[test]
fn progress_fault_codes_match_the_legacy_code_strings() {
    use elitea_faults::Fault as _;

    let unavailable = || OutputGrpcError::Unavailable("scripted");
    let preflights = [
        AgentOutputPreflightError::InvalidConfiguration("scripted"),
        AgentOutputPreflightError::InvalidDurableState("scripted"),
        AgentOutputPreflightError::Unavailable("scripted"),
        AgentOutputPreflightError::Output(OutputGrpcError::InvalidConfiguration("scripted")),
        AgentOutputPreflightError::Output(OutputGrpcError::Protocol(
            OutputProtocolError::FrameRefused,
        )),
        AgentOutputPreflightError::Output(OutputGrpcError::Spool(SpoolError::InvalidInput(
            "scripted",
        ))),
        AgentOutputPreflightError::Output(OutputGrpcError::Spool(SpoolError::ResourceExhausted(
            "scripted",
        ))),
        AgentOutputPreflightError::Output(OutputGrpcError::Spool(
            SpoolError::OwnershipUnavailable("scripted"),
        )),
        AgentOutputPreflightError::Output(unavailable()),
    ];
    for error in &preflights {
        assert_eq!(error.fault_code().as_str(), error.code(), "{error:?}");
        assert_eq!(error.fault_retryable(), Some(error.retryable()));
    }
    let mut progress = vec![
        AgentProgressPublishError::InvalidConfiguration("scripted"),
        AgentProgressPublishError::InvalidState("scripted"),
        AgentProgressPublishError::InvalidFrame(crate::protocol::ProtocolError::InvalidInput(
            "scripted",
        )),
        AgentProgressPublishError::Output(unavailable()),
        AgentProgressPublishError::Output(OutputGrpcError::Protocol(
            OutputProtocolError::FrameRefused,
        )),
    ];
    progress.extend(
        preflights
            .into_iter()
            .map(AgentProgressPublishError::Preflight),
    );
    for error in &progress {
        assert_eq!(error.fault_code().as_str(), error.code(), "{error:?}");
        assert_eq!(error.fault_retryable(), Some(error.retryable()));
    }
}

/// FU-323a D-6 (C2): an inspect that fails with a scripted error.
struct FailingInspectLifecycle {
    trace: Arc<Mutex<Vec<&'static str>>>,
    transient: bool,
}

impl AuthorizedAgentLifecycle for FailingInspectLifecycle {
    fn inspect_checkpoint<'a>(
        &'a self,
        _: &'a crate::agents::AgentExecutionRequest,
        _: &'a crate::agents::session::AuthorizedNativeCommandBinding,
        _: crate::protocol::control::ClaimBoundSessionAuthority,
        _: Arc<dyn crate::state::StateWriterLease>,
    ) -> std::pin::Pin<
        Box<
            dyn std::future::Future<
                    Output = Result<
                        crate::agents::session::ValidatedModelCheckpoint,
                        crate::agents::runtime::NativeAgentAssemblyError,
                    >,
                > + Send
                + 'a,
        >,
    > {
        Box::pin(async move {
            self.trace.lock().expect("trace").push("checkpoint_inspect");
            let error = NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::DependencyUnavailable,
                "the scripted inspect read failed",
            );
            Err(if self.transient {
                error.with_cause(
                    elitea_faults::codes::PIPELINE_RECOVERY_INSPECT_TRANSIENT.as_str(),
                    None,
                )
            } else {
                error
            })
        })
    }

    fn run(
        &self,
        _run: super::agent_preparation::AuthorizedAgentRun,
    ) -> std::pin::Pin<
        Box<dyn std::future::Future<Output = AgentAuthorizedLifecycleCompletion> + Send + 'static>,
    > {
        panic!("a failed inspect never runs the lifecycle");
    }
}

/// FU-323a T9 (C2): a reclaim whose inspect hit a transient `PostgreSQL`
/// failure keeps the delivery (no terminal published, nothing retired, so
/// it is redelivered); any other dependency failure still ends typed.
#[tokio::test]
async fn a_transient_inspect_failure_keeps_the_checkpoint_delivery_for_the_next_reclaim() {
    for transient in [true, false] {
        let trace = Arc::new(Mutex::new(Vec::new()));
        let (_temporary, output_root) = root();
        let output = preflight(output_root.clone(), "worker-1");
        let control = Arc::new(
            AgentControlClient::new(
                RecoveryControl {
                    trace: trace.clone(),
                    claim_fixture: "checkpoint",
                    settlement_fails: false,
                    authorize_disposition: Some(AuthorizeInvocationDispositionV1::AuthorizedNow),
                    authorize_unavailable: false,
                    renew_fail_after: None,
                    renew_fail_switch: None,
                    renew_attempts: AtomicUsize::new(0),
                    wrap_up: false,
                    observe_states: Mutex::new(VecDeque::new()),
                },
                ControlGrpcConfig {
                    deadline: Duration::from_secs(1),
                    workload_session_id: "workload-1".to_owned(),
                    producer_id: "worker-1".to_owned(),
                },
            )
            .expect("control"),
        );
        let admission = InvocationAdmission::new(
            InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("admission"),
        );
        let retirer = Arc::new(recovery_retirer(trace.clone(), Ok(())));
        let state = FakeProgressState::new([], [ReplayProgressAction::Acknowledge]);
        let replay = Arc::new(FakeProgressConnector {
            state: state.clone(),
        });
        let lifecycle = Arc::new(FailingInspectLifecycle {
            trace: trace.clone(),
            transient,
        });
        let clock = Arc::new(|| NOW);
        let coordinator = super::agent_coordinator::AgentInvocationCoordinator::new(
            admission.clone(),
            control.clone(),
            retirer.clone(),
            replay.clone(),
            clock.clone(),
            recovery_config(1),
            lifecycle,
        );
        let processor = super::agent_delivery_processor::AgentDeliveryProcessor::new(
            Arc::new(TestOnlyConformanceHmacAuthenticator),
            output,
            control,
            retirer,
            replay,
            Arc::new(ValidAgentInput {
                trace: trace.clone(),
            }),
            clock,
            admission.clone(),
            AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation"),
            recovery_config(1),
            coordinator,
        )
        .with_checkpoint_recovery(true);
        let raw = bytes("signed_command");
        let verified =
            parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
                .expect("verified");
        processor
            .process_verified_delivery(bus_delivery(raw), verified)
            .await;
        processor.close().await.expect("drain");
        let events = trace.lock().expect("trace");
        assert!(events.contains(&"checkpoint_inspect"), "{events:?}");
        assert_eq!(
            events.contains(&"settlement"),
            !transient,
            "transient {transient}: {events:?}"
        );
        assert_eq!(
            events.contains(&"retire"),
            !transient,
            "transient {transient}: {events:?}"
        );
        assert!(!events.contains(&"authorized"), "{events:?}");
        assert_eq!(admission.available_capacity(), 1);
    }
}

struct NodeRecoverySuspendedLifecycle {
    trace: Arc<Mutex<Vec<&'static str>>>,
}

impl AuthorizedAgentLifecycle for NodeRecoverySuspendedLifecycle {
    fn run(
        &self,
        run: super::agent_preparation::AuthorizedAgentRun,
    ) -> std::pin::Pin<
        Box<dyn std::future::Future<Output = AgentAuthorizedLifecycleCompletion> + Send + 'static>,
    > {
        let trace = Arc::clone(&self.trace);
        Box::pin(async move {
            trace.lock().expect("trace").push("suspended_handoff");
            let kind = run.execution_kind();
            let (delivery, verified) = run.into_test_delivery_and_verified();
            AgentAuthorizedLifecycleCompletion::node_recovery_suspended(
                kind, delivery, verified, None,
            )
        })
    }
}

struct ReclaimCancelledControl {
    trace: Arc<Mutex<Vec<&'static str>>>,
    claims: AtomicUsize,
}

#[async_trait]
impl ControlRpc for ReclaimCancelledControl {
    async fn claim_command(
        &self,
        _: Request<ClaimCommandRequestV1>,
    ) -> Result<Response<ClaimCommandResponseV1>, Status> {
        self.trace.lock().expect("trace").push("claim");
        let n = self.claims.fetch_add(1, Ordering::SeqCst);
        let response = if n > 0 {
            let mut recover =
                ClaimCommandResponseV1::decode(bytes("claim_recover_running_noack").as_slice())
                    .expect("recover claim fixture");
            let receipt = recover.receipt.as_mut().expect("receipt");
            receipt.desired_state = DesiredExecutionStateV1::Cancelled as i32;
            recover
        } else {
            claim_response()
        };
        Ok(Response::new(response))
    }

    async fn begin_execution(
        &self,
        _: Request<BeginExecutionRequestV1>,
    ) -> Result<Response<BeginExecutionResponseV1>, Status> {
        self.trace.lock().expect("trace").push("begin");
        Ok(Response::new(BeginExecutionResponseV1 {
            disposition: BeginExecutionDispositionV1::StartedNow as i32,
            rejection: None,
        }))
    }

    async fn authorize_invocation(
        &self,
        _: Request<AuthorizeInvocationRequestV1>,
    ) -> Result<Response<AuthorizeInvocationResponseV1>, Status> {
        self.trace.lock().expect("trace").push("authorize");
        Ok(Response::new(AuthorizeInvocationResponseV1 {
            disposition: AuthorizeInvocationDispositionV1::AuthorizedNow as i32,
            rejection: None,
        }))
    }

    async fn renew_lease(
        &self,
        _: Request<RenewLeaseRequestV1>,
    ) -> Result<Response<RenewLeaseResponseV1>, Status> {
        self.trace.lock().expect("trace").push("renew");
        Ok(Response::new(RenewLeaseResponseV1 {
            desired_state: DesiredExecutionStateV1::Running as i32,
            lease_expires_at_unix_millis: NOW + 30_000,
            workspace_wrap_up: false,
            egress_proxy: None,
            rejection: None,
        }))
    }

    async fn observe_desired_state(
        &self,
        _: Request<ObserveDesiredStateRequestV1>,
    ) -> Result<Response<ObserveDesiredStateResponseV1>, Status> {
        let n = self.claims.load(Ordering::SeqCst);
        let state = if n > 1 {
            DesiredExecutionStateV1::Cancelled
        } else {
            DesiredExecutionStateV1::Running
        };
        Ok(Response::new(ObserveDesiredStateResponseV1 {
            workspace_wrap_up: false,
            desired_state: state as i32,
            rejection: None,
        }))
    }

    async fn prepare_settlement(
        &self,
        request: Request<PrepareSettlementRequestV1>,
    ) -> Result<Response<PrepareSettlementResponseV1>, Status> {
        self.trace.lock().expect("trace").push("settlement");
        let outcome = request
            .into_inner()
            .proposal
            .expect("proposal")
            .requested_outcome;
        Ok(Response::new(PrepareSettlementResponseV1 {
            settlement_receipt_id: "settlement-immediate-cancel".to_owned(),
            outcome,
            rejection: None,
        }))
    }
}

/// Immediate in-process `NodeRecoverySuspended` -> `CANCELLED` settlement
/// without waiting for a 60s `JetStream` NAK redelivery.
#[tokio::test]
async fn node_recovery_suspended_settles_cancelled_in_process_without_nak() {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (_temporary, output_root) = root();
    let output = preflight(output_root, "worker-1");
    let control = Arc::new(
        AgentControlClient::new(
            ReclaimCancelledControl {
                trace: Arc::clone(&trace),
                claims: AtomicUsize::new(0),
            },
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("control"),
    );
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("admission"),
    );
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let state = FakeProgressState::new([], [ReplayProgressAction::Acknowledge]);
    let replay = Arc::new(FakeProgressConnector {
        state: Arc::clone(&state),
    });
    let lifecycle = Arc::new(NodeRecoverySuspendedLifecycle {
        trace: Arc::clone(&trace),
    });
    let clock = Arc::new(|| NOW);
    let coordinator = super::agent_coordinator::AgentInvocationCoordinator::new(
        admission.clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::clone(&replay),
        Arc::clone(&clock),
        recovery_config(1),
        lifecycle,
    );
    let processor = super::agent_delivery_processor::AgentDeliveryProcessor::new(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        output,
        control,
        retirer,
        replay,
        Arc::new(ValidAgentInput {
            trace: Arc::clone(&trace),
        }),
        clock,
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation"),
        recovery_config(1),
        coordinator,
    )
    .with_node_recovery(true);
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("verified");
    let verdict = processor
        .process_verified_delivery(bus_delivery(raw), verified)
        .await;
    assert!(matches!(
        verdict,
        crate::transport::command_bus::DeliveryVerdict::Processed
    ));
    processor.close().await.expect("drain");

    let frames = state.frames.lock().expect("frames");
    assert_eq!(frames.len(), 1);
    assert_eq!(
        restored_terminal_failure_kind(&frames[0]).expect("cancelled terminal"),
        RuntimeFailureKind::Cancelled
    );
    let observed = trace.lock().expect("trace");
    assert!(observed.contains(&"suspended_handoff"), "{observed:?}");
    assert_eq!(
        observed.iter().filter(|e| **e == "claim").count(),
        2,
        "{observed:?}"
    );
    assert!(observed.contains(&"settlement"), "{observed:?}");
    assert!(observed.contains(&"retire"), "{observed:?}");
    assert_eq!(admission.available_capacity(), 1);
}

struct SequencePauseOrCompleteAgent {
    receipt: crate::agents::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    calls: Arc<AtomicUsize>,
    suspend_emitted: Option<Arc<AtomicBool>>,
}

#[async_trait]
impl Agent for SequencePauseOrCompleteAgent {
    fn name(&self) -> &'static str {
        "root-agent"
    }

    fn description(&self) -> &'static str {
        "progress-then-node-recovery-or-complete fixture"
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        &[]
    }

    async fn run(&self, context: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        let invocation_id = context.invocation_id().to_owned();
        let attempt = self.calls.fetch_add(1, Ordering::SeqCst);
        if attempt > 0 {
            let mut done = Event::with_id("llm-resumed", invocation_id);
            done.timestamp = Utc
                .timestamp_millis_opt(NOW + 10)
                .single()
                .expect("valid fixture time");
            done.author = self.name().to_owned();
            done.llm_response.content = Some(Content {
                role: "model".to_owned(),
                parts: vec![Part::Text {
                    text: "resumed-complete".to_owned(),
                }],
            });
            done.llm_response.partial = false;
            done.llm_response.turn_complete = true;
            done.llm_response.finish_reason = Some(FinishReason::Stop);
            return Ok(Box::pin(stream::iter([Ok(done)])));
        }

        let mut chunk1 = Event::with_id("llm-chunk-1", &invocation_id);
        chunk1.timestamp = Utc
            .timestamp_millis_opt(NOW + 1)
            .single()
            .expect("valid fixture time");
        chunk1.author = self.name().to_owned();
        chunk1.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::Text {
                text: "step-1 ".to_owned(),
            }],
        });
        chunk1.llm_response.partial = true;

        let mut chunk2 = Event::with_id("llm-chunk-1", &invocation_id);
        chunk2.timestamp = Utc
            .timestamp_millis_opt(NOW + 2)
            .single()
            .expect("valid fixture time");
        chunk2.author = self.name().to_owned();
        chunk2.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::Text {
                text: "step-2".to_owned(),
            }],
        });
        chunk2.llm_response.partial = false;
        chunk2.llm_response.turn_complete = true;
        chunk2.llm_response.finish_reason = Some(FinishReason::Stop);

        let payload = adk_rust::graph::interrupt::GraphInterruptPayload {
            kind: "dynamic".to_owned(),
            node: Some(self.receipt.node_id.clone()),
            thread_id: self.receipt.graph_thread.clone(),
            checkpoint_id: "cp-1".to_owned(),
            message: Some("Node recovery requires an authorized operator action.".to_owned()),
            data: Some(json!({
                "guardrail_type": "pipeline_node_recovery",
                "receipt": self.receipt,
            })),
        };
        let mut suspend = Event::with_id("nr-suspend", invocation_id);
        suspend.timestamp = Utc
            .timestamp_millis_opt(NOW + 3)
            .single()
            .expect("valid fixture time");
        suspend.author = self.name().to_owned();
        suspend.provider_metadata.insert(
            adk_rust::graph::interrupt::INTERRUPT_METADATA_KEY.to_owned(),
            payload.to_metadata_value(),
        );
        if let Some(flag) = &self.suspend_emitted {
            flag.store(true, Ordering::SeqCst);
        }
        Ok(Box::pin(stream::iter([
            Ok(chunk1),
            Ok(chunk2),
            Ok(suspend),
        ])))
    }
}

struct PipelineSequenceAssembler {
    trace: Arc<Mutex<Vec<&'static str>>>,
    agent: Arc<dyn Agent>,
    execution_id: String,
    generation: u64,
}

#[async_trait]
impl NativeAgentAssembler for PipelineSequenceAssembler {
    type Completion = FixedCompletion;

    async fn inspect_node_recovery(
        &self,
        _: &crate::agents::AgentExecutionRequest,
        _: &crate::agents::session::AuthorizedNativeCommandBinding,
        _: crate::protocol::control::ClaimBoundSessionAuthority,
        lease: Arc<dyn crate::state::StateWriterLease>,
        _: &crate::agents::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    ) -> Result<
        crate::agents::node_recovery_checkpoint::OpenedNodeRecoveryVisit,
        NativeAgentAssemblyError,
    > {
        let (visit, _) =
            crate::agents::node_recovery_checkpoint::OpenedNodeRecoveryVisit::for_test_resumable(
                lease,
                self.execution_id.clone(),
                self.generation,
                "thread-1",
                "fetch",
                u64::try_from(NOW).expect("now"),
            )
            .await;
        Ok(visit)
    }

    async fn assemble_node_checkpoint(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
        _: &crate::protocol::control::NodeRecoveryAssemblyAuthorization,
    ) -> Result<
        crate::agents::runtime::PendingRecoveredAgentInvocation<Self::Completion>,
        NativeAgentAssemblyError,
    > {
        let assembled = self.assemble(assembly).await?;
        let checkpoint = crate::agents::session::ValidatedModelCheckpoint::test_evidence(
            self.execution_id.clone(),
            self.generation,
        );
        Ok(crate::agents::runtime::PendingRecoveredAgentInvocation::new(assembled, checkpoint))
    }

    async fn assemble(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        self.trace.lock().expect("trace").push("assemble_pipeline");
        let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
        sessions
            .create(CreateRequest {
                app_name: "elitea".to_owned(),
                user_id: "user-1".to_owned(),
                session_id: Some("session-1".to_owned()),
                state: HashMap::new(),
            })
            .await
            .map_err(|_| {
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::DependencyUnavailable,
                    "the test session could not be created",
                )
            })?;
        let runner = Runner::builder()
            .app_name("elitea")
            .agent(Arc::clone(&self.agent))
            .session_service(sessions)
            .build()
            .map_err(|_| {
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::InvalidConfiguration,
                    "the test native runner is invalid",
                )
            })?;
        let invocation = NativeAgentInvocation::new(
            runner,
            UserId::new("user-1").expect("user"),
            SessionId::new("session-1").expect("session"),
            Content::new("user").with_text("hello"),
        );
        let projection = AgentEventProjectionContext::pipeline_fixture(json!({
            "id": 11,
            "version_id": "00000000-0000-0000-0000-000000000022",
            "version_details": {"agent_type": "pipeline"}
        }));
        let projector = AgentEventProjector::new(projection).map_err(|_| {
            NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                "the test event projector is invalid",
            )
        })?;
        let _ = assembly.request();
        Ok(AssembledNativeAgentInvocation::new(
            invocation,
            projector,
            FixedCompletion,
        ))
    }
}

struct AllowRetryOperator;

#[async_trait]
impl crate::agents::graph::node_recovery_runtime::NodeRecoveryOperatorAuthorizer
    for AllowRetryOperator
{
    async fn authorize_retry(
        &self,
        _: &crate::agents::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
        _: &crate::agents::graph::node_recovery::OperatorRetryRequest,
    ) -> Result<(), adk_rust::graph::GraphError> {
        Ok(())
    }
}

struct RecoverySequenceAgentInput {
    trace: Arc<Mutex<Vec<&'static str>>>,
    retry_once: AtomicBool,
    ack_resumed: Arc<AtomicBool>,
}

#[async_trait]
impl AgentInputMaterializer for RecoverySequenceAgentInput {
    async fn materialize_checkpoint(
        &self,
        _: &crate::protocol::control::LiveModelCheckpointInspection,
    ) -> Result<MaterializedInput, InputContentError> {
        self.trace.lock().expect("trace").push("checkpoint_input");
        Ok(MaterializedInput::for_test(decode_hex(include_str!(
            "../../tests/fixtures/agent_application_input.hex"
        ))))
    }

    async fn materialize(
        &self,
        _: &crate::protocol::control::LeaseMonitoredAgentExecution,
    ) -> Result<MaterializedInput, InputContentError> {
        self.trace.lock().expect("trace").push("input");
        Ok(MaterializedInput::for_test(decode_hex(include_str!(
            "../../tests/fixtures/agent_application_input.hex"
        ))))
    }

    async fn materialize_security_context(
        &self,
        execution: &crate::protocol::control::LeaseMonitoredAgentExecution,
    ) -> Result<
        Option<crate::protocol::security_context::ExecutionSecurityContext>,
        InputContentError,
    > {
        let Some(reference) = execution.security_context_reference() else {
            return Ok(None);
        };
        let corpus: serde_json::Value = serde_json::from_slice(include_bytes!(
            "../../../../testdata/proto/runtime/v1/security-context/vectors.json"
        ))
        .expect("security vectors");
        let vector = &corpus["vectors"][0];
        let raw_ctx = decode_hex(vector["context_hex"].as_str().expect("context_hex"));
        let execution_id = execution
            .security_context_authority()
            .expect("governed authority")
            .execution_id;
        let verified = crate::protocol::security_context::verify(&raw_ctx, reference, execution_id)
            .map_err(|_| InputContentError::AuthorizationFailed("invalid security context"))?;
        Ok(Some(verified))
    }

    async fn materialize_node_recovery(
        &self,
        _: &crate::protocol::control::NodeRecoveryControlAuthority,
    ) -> Result<MaterializedInput, InputContentError> {
        self.trace.lock().expect("trace").push("recovery_input");
        Ok(MaterializedInput::for_test(decode_hex(include_str!(
            "../../tests/fixtures/agent_application_input.hex"
        ))))
    }

    async fn apply_node_recovery_action(
        &self,
        authority: &crate::protocol::control::NodeRecoveryControlAuthority,
        journal: &crate::agents::graph::node_recovery_runtime::NodeAttemptJournal,
        activation: &crate::agents::graph::node_recovery_runtime::NodeAttemptActivation,
        _: &adk_rust::graph::NodeContext,
        _: Option<&dyn crate::agents::graph::node_recovery_runtime::NodeResultRecovery>,
        now_ms: u64,
    ) -> Result<
        Option<(
            crate::agents::graph::node_recovery_runtime::AppliedNodeRecoveryAction,
            crate::transport::input_content::NodeRecoveryAckReply,
            crate::agents::graph::node_recovery::OperatorRetryRequest,
        )>,
        InputContentError,
    > {
        if !self.retry_once.swap(false, Ordering::SeqCst) {
            return Ok(None);
        }
        let receipt = authority.receipt();
        let activation_id = std::array::from_fn(|idx| {
            u8::from_str_radix(&receipt.activation_id[idx * 2..idx * 2 + 2], 16)
                .expect("activation hex")
        });
        let request = crate::agents::graph::node_recovery::OperatorRetryRequest {
            request_id: [0x22; 32],
            activation_id,
            expected_revision: receipt.journal_revision,
        };
        let applied = journal
            .resume_operator_retry(activation, request, &AllowRetryOperator, now_ms)
            .await
            .map_err(|_| InputContentError::InvalidInput("operator retry rejected"))?;
        self.ack_resumed.store(true, Ordering::SeqCst);
        let ack = Self::build_ack_reply(authority, &applied, request, receipt);
        Ok(Some((applied, ack, request)))
    }
}

fn encode_hex_bytes(bytes: &[u8]) -> String {
    use std::fmt::Write as _;
    let mut out = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        let _ = write!(out, "{byte:02x}");
    }
    out
}

impl RecoverySequenceAgentInput {
    fn build_ack_reply(
        authority: &crate::protocol::control::NodeRecoveryControlAuthority,
        applied: &crate::agents::graph::node_recovery_runtime::AppliedNodeRecoveryAction,
        request: crate::agents::graph::node_recovery::OperatorRetryRequest,
        receipt: &crate::agents::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    ) -> crate::transport::input_content::NodeRecoveryAckReply {
        let (_, bundle_ref, _) = authority.input_binding_parts();
        let digest_bytes = &bundle_ref.digest.as_ref().expect("digest").value;
        let manifest_sha = encode_hex_bytes(digest_bytes);
        let request_id_hex = encode_hex_bytes(&request.request_id);
        let receipt_sha =
            crate::transport::input_content::node_recovery_receipt_sha256(receipt).expect("sha");
        serde_json::from_value(json!({
            "schema": "elitea.pipeline.node-recovery-ack.v1",
            "execution_id": authority.execution_id(),
            "generation": authority.generation(),
            "request_id": request_id_hex,
            "applied_revision": applied.applied_revision(),
            "replay": false,
            "recovery_resume_authorized": true,
            "resumption": {
                "schema": "elitea.pipeline.node-recovery-resumption.v1",
                "execution_id": authority.execution_id(),
                "generation": authority.generation(),
                "request_id": request_id_hex,
                "activation_id": receipt.activation_id,
                "journal_revision": applied.applied_revision(),
                "input_bundle_id": bundle_ref.input_bundle_id,
                "input_manifest_sha256": manifest_sha,
                "receipt_sha256": receipt_sha,
                "claim_id": authority.claim_id(),
                "failure_route_continuation": null
            },
            "terminal_settlement_authorized": false,
            "terminal_authorization": null
        }))
        .expect("ack json")
    }
}

struct LiveReclaimNodeRecoveryControl {
    trace: Arc<Mutex<Vec<&'static str>>>,
    claims: AtomicUsize,
    reclaim_desired_state: DesiredExecutionStateV1,
    receipt_json: Vec<u8>,
    ack_resumed: Arc<AtomicBool>,
}

#[async_trait]
impl ControlRpc for LiveReclaimNodeRecoveryControl {
    async fn claim_command(
        &self,
        _: Request<ClaimCommandRequestV1>,
    ) -> Result<Response<ClaimCommandResponseV1>, Status> {
        self.trace.lock().expect("trace").push("claim");
        let n = self.claims.fetch_add(1, Ordering::SeqCst);
        let mut response = claim_response();
        let live_claim_id = response.receipt.as_ref().expect("receipt").claim_id.clone();
        if n > 0 {
            if self.reclaim_desired_state == DesiredExecutionStateV1::Cancelled {
                response =
                    ClaimCommandResponseV1::decode(bytes("claim_recover_running_noack").as_slice())
                        .expect("recover claim fixture");
                let receipt = response.receipt.as_mut().expect("receipt");
                receipt.desired_state = DesiredExecutionStateV1::Cancelled as i32;
                receipt.claim_id = live_claim_id;
                receipt.claim_handoff_watermark = 0;
            } else {
                let receipt = response.receipt.as_mut().expect("receipt");
                receipt.disposition =
                    crate::protocol::elitea::runtime::v1::ClaimDispositionV1::RecoverNodeVisit
                        as i32;
                receipt.desired_state = self.reclaim_desired_state as i32;
                receipt.claim_id = live_claim_id;
                receipt.claim_handoff_watermark = 0;
                receipt.node_recovery_receipt_json = self.receipt_json.clone();
            }
        } else {
            response
                .receipt
                .as_mut()
                .expect("receipt")
                .claim_handoff_watermark = 0;
        }
        Ok(Response::new(response))
    }

    async fn begin_execution(
        &self,
        _: Request<BeginExecutionRequestV1>,
    ) -> Result<Response<BeginExecutionResponseV1>, Status> {
        self.trace.lock().expect("trace").push("begin");
        Ok(Response::new(BeginExecutionResponseV1 {
            disposition: BeginExecutionDispositionV1::StartedNow as i32,
            rejection: None,
        }))
    }

    async fn authorize_invocation(
        &self,
        _: Request<AuthorizeInvocationRequestV1>,
    ) -> Result<Response<AuthorizeInvocationResponseV1>, Status> {
        self.trace.lock().expect("trace").push("authorize");
        Ok(Response::new(AuthorizeInvocationResponseV1 {
            disposition: AuthorizeInvocationDispositionV1::AuthorizedNow as i32,
            rejection: None,
        }))
    }

    async fn renew_lease(
        &self,
        _: Request<RenewLeaseRequestV1>,
    ) -> Result<Response<RenewLeaseResponseV1>, Status> {
        self.trace.lock().expect("trace").push("renew");
        Ok(Response::new(RenewLeaseResponseV1 {
            desired_state: DesiredExecutionStateV1::Running as i32,
            lease_expires_at_unix_millis: NOW + 30_000,
            workspace_wrap_up: false,
            egress_proxy: None,
            rejection: None,
        }))
    }

    async fn observe_desired_state(
        &self,
        _: Request<ObserveDesiredStateRequestV1>,
    ) -> Result<Response<ObserveDesiredStateResponseV1>, Status> {
        self.trace.lock().expect("trace").push("observe");
        let state = if self.ack_resumed.load(Ordering::SeqCst) {
            DesiredExecutionStateV1::Running
        } else if self.claims.load(Ordering::SeqCst) > 1 {
            self.reclaim_desired_state
        } else {
            DesiredExecutionStateV1::Running
        };
        Ok(Response::new(ObserveDesiredStateResponseV1 {
            workspace_wrap_up: false,
            desired_state: state as i32,
            rejection: None,
        }))
    }

    async fn prepare_settlement(
        &self,
        request: Request<PrepareSettlementRequestV1>,
    ) -> Result<Response<PrepareSettlementResponseV1>, Status> {
        self.trace.lock().expect("trace").push("settlement");
        let outcome = request
            .into_inner()
            .proposal
            .expect("proposal")
            .requested_outcome;
        Ok(Response::new(PrepareSettlementResponseV1 {
            settlement_receipt_id: "settlement-live-reclaim".to_owned(),
            outcome,
            rejection: None,
        }))
    }
}

/// Real progress frames (`seq = 1, 2, ...`, `claim_handoff_watermark = 0`) emitted
/// before `NodeRecoverySuspended` must preserve live-claim `sequence` continuity
/// on both (a) immediate in-process `CANCELLED` settlement and (b) immediate
/// operator Retry resumption under the same claim (`claim_handoff_watermark = 0`).
#[allow(clippy::too_many_arguments)]
async fn run_sequence_delivery<R: ControlRpc + 'static>(
    raw: Vec<u8>,
    verified: crate::protocol::command::VerifiedAgentCommand,
    rpc: R,
    trace: Arc<Mutex<Vec<&'static str>>>,
    receipt: crate::agents::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    execution_id: String,
    generation: u64,
    suspend_emitted: Option<Arc<AtomicBool>>,
    retry_once: bool,
    ack_resumed: Arc<AtomicBool>,
) -> (Vec<ExecutionOutputFrameV1>, usize) {
    let (_temporary, output_root) = root();
    let control = Arc::new(
        AgentControlClient::new(
            rpc,
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "workload-1".to_owned(),
                producer_id: "worker-1".to_owned(),
            },
        )
        .expect("control"),
    );
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("admission"),
    );
    let retirer = Arc::new(recovery_retirer(Arc::clone(&trace), Ok(())));
    let state = FakeProgressState::new(
        std::iter::repeat_n(LiveProgressAction::Acknowledge, 16),
        std::iter::repeat_n(ReplayProgressAction::Acknowledge, 16),
    );
    let replay = Arc::new(FakeProgressConnector {
        state: Arc::clone(&state),
    });
    let assembler = Arc::new(PipelineSequenceAssembler {
        trace: Arc::clone(&trace),
        agent: Arc::new(SequencePauseOrCompleteAgent {
            receipt,
            calls: Arc::new(AtomicUsize::new(0)),
            suspend_emitted,
        }),
        execution_id,
        generation,
    });
    let clock = Arc::new(|| NOW);
    let coordinator = super::agent_coordinator::native_agent_coordinator(
        admission.clone(),
        assembler,
        (*replay).clone(),
        Arc::clone(&control),
        Arc::clone(&retirer),
        Arc::clone(&clock),
        1,
        recovery_config(1),
    );
    let processor = super::agent_delivery_processor::AgentDeliveryProcessor::new(
        Arc::new(TestOnlyConformanceHmacAuthenticator),
        preflight(output_root, "worker-1"),
        control,
        retirer,
        replay,
        Arc::new(RecoverySequenceAgentInput {
            trace,
            retry_once: AtomicBool::new(retry_once),
            ack_resumed,
        }),
        clock,
        admission.clone(),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation"),
        recovery_config(1),
        coordinator,
    )
    .with_node_recovery(true);
    let verdict = processor
        .process_verified_delivery(bus_delivery(raw), verified)
        .await;
    assert!(matches!(
        verdict,
        crate::transport::command_bus::DeliveryVerdict::Processed
    ));
    processor.close().await.expect("drain");
    let frames = state.frames.lock().expect("frames").clone();
    (frames, admission.available_capacity())
}

#[allow(clippy::too_many_arguments)]
async fn run_live_reclaim_sequence_case(
    raw: &[u8],
    execution_id: &str,
    generation: u64,
    receipt: &crate::agents::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    receipt_json: &[u8],
    reclaim_desired_state: DesiredExecutionStateV1,
    expect_cancelled: bool,
) {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let ack_resumed = Arc::new(AtomicBool::new(false));
    let verified_run =
        parse_and_verify_agent_command(raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("verified");
    let (frames, available_capacity) = run_sequence_delivery(
        raw.to_vec(),
        verified_run,
        LiveReclaimNodeRecoveryControl {
            trace: Arc::clone(&trace),
            claims: AtomicUsize::new(0),
            reclaim_desired_state,
            receipt_json: receipt_json.to_vec(),
            ack_resumed: Arc::clone(&ack_resumed),
        },
        trace,
        receipt.clone(),
        execution_id.to_owned(),
        generation,
        None,
        !expect_cancelled,
        ack_resumed,
    )
    .await;

    assert!(frames.len() >= 4, "got {} frames", frames.len());
    for (idx, frame) in frames.iter().enumerate() {
        assert_eq!(frame.claim_handoff_watermark, 0);
        assert_eq!(frame.sequence, u64::try_from(idx + 1).expect("seq"));
    }
    let suspend_idx = frames
        .iter()
        .position(|frame| {
            matches!(
                frame.payload.as_ref(),
                Some(execution_output_frame_v1::Payload::NodeEvent(ev))
                    if ev.r#type == "agent_node_recovery_required"
            )
        })
        .expect("agent_node_recovery_required");
    assert!(suspend_idx >= 2);
    let last = frames.last().expect("terminal frame");
    assert!(last.terminal);
    if expect_cancelled {
        assert_eq!(
            restored_terminal_failure_kind(last).expect("cancelled terminal"),
            RuntimeFailureKind::Cancelled
        );
        assert_eq!(last.sequence, u64::try_from(suspend_idx + 2).expect("seq"));
    } else {
        assert_eq!(restored_terminal_failure_kind(last), None);
        assert_eq!(
            frames[suspend_idx + 1].sequence,
            u64::try_from(suspend_idx + 2).expect("seq")
        );
        assert_eq!(frames[suspend_idx + 1].claim_handoff_watermark, 0);
    }
    assert_eq!(available_capacity, 1);
}

#[tokio::test]
async fn node_recovery_suspended_preserves_live_claim_sequence_across_cancel_and_retry() {
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("verified");
    let (_, receipt) =
        crate::agents::node_recovery_checkpoint::OpenedNodeRecoveryVisit::for_test_resumable(
            Arc::new(crate::state::TestStateWriterLease::current()),
            verified.command().execution_id.clone(),
            verified.command().generation,
            "thread-1",
            "fetch",
            u64::try_from(NOW).expect("now"),
        )
        .await;
    let receipt_json = serde_json::to_vec(&receipt).expect("receipt json");

    for (reclaim_desired_state, expect_cancelled) in [
        (DesiredExecutionStateV1::Cancelled, true),
        (DesiredExecutionStateV1::Suspended, false),
    ] {
        run_live_reclaim_sequence_case(
            &raw,
            &verified.command().execution_id,
            verified.command().generation,
            &receipt,
            &receipt_json,
            reclaim_desired_state,
            expect_cancelled,
        )
        .await;
    }
}

struct GovernedCancelControl {
    trace: Arc<Mutex<Vec<&'static str>>>,
    claims: AtomicUsize,
    suspend_emitted: Arc<AtomicBool>,
    execution_id: String,
}

#[async_trait]
impl ControlRpc for GovernedCancelControl {
    async fn claim_command(
        &self,
        _: Request<ClaimCommandRequestV1>,
    ) -> Result<Response<ClaimCommandResponseV1>, Status> {
        self.trace.lock().expect("trace").push("claim");
        self.claims.fetch_add(1, Ordering::SeqCst);
        let mut response = claim_response();
        let receipt = response.receipt.as_mut().expect("receipt");
        receipt.claim_handoff_watermark = 0;
        receipt.identity.as_mut().expect("identity").execution_id = self.execution_id.clone();
        Ok(Response::new(response))
    }

    async fn begin_execution(
        &self,
        _: Request<BeginExecutionRequestV1>,
    ) -> Result<Response<BeginExecutionResponseV1>, Status> {
        self.trace.lock().expect("trace").push("begin");
        Ok(Response::new(BeginExecutionResponseV1 {
            disposition: BeginExecutionDispositionV1::StartedNow as i32,
            rejection: None,
        }))
    }

    async fn authorize_invocation(
        &self,
        _: Request<AuthorizeInvocationRequestV1>,
    ) -> Result<Response<AuthorizeInvocationResponseV1>, Status> {
        self.trace.lock().expect("trace").push("authorize");
        Ok(Response::new(AuthorizeInvocationResponseV1 {
            disposition: AuthorizeInvocationDispositionV1::AuthorizedNow as i32,
            rejection: None,
        }))
    }

    async fn renew_lease(
        &self,
        _: Request<RenewLeaseRequestV1>,
    ) -> Result<Response<RenewLeaseResponseV1>, Status> {
        self.trace.lock().expect("trace").push("renew");
        let state = if self.suspend_emitted.load(Ordering::SeqCst) {
            DesiredExecutionStateV1::Cancelled
        } else {
            DesiredExecutionStateV1::Running
        };
        Ok(Response::new(RenewLeaseResponseV1 {
            desired_state: state as i32,
            lease_expires_at_unix_millis: NOW + 30_000,
            workspace_wrap_up: false,
            egress_proxy: None,
            rejection: None,
        }))
    }

    async fn observe_desired_state(
        &self,
        _: Request<ObserveDesiredStateRequestV1>,
    ) -> Result<Response<ObserveDesiredStateResponseV1>, Status> {
        let state = if self.suspend_emitted.load(Ordering::SeqCst) {
            DesiredExecutionStateV1::Cancelled
        } else {
            DesiredExecutionStateV1::Running
        };
        Ok(Response::new(ObserveDesiredStateResponseV1 {
            workspace_wrap_up: false,
            desired_state: state as i32,
            rejection: None,
        }))
    }

    async fn prepare_settlement(
        &self,
        request: Request<PrepareSettlementRequestV1>,
    ) -> Result<Response<PrepareSettlementResponseV1>, Status> {
        self.trace.lock().expect("trace").push("settlement");
        let outcome = request
            .into_inner()
            .proposal
            .expect("proposal")
            .requested_outcome;
        Ok(Response::new(PrepareSettlementResponseV1 {
            settlement_receipt_id: "settlement-governed-cancel".to_owned(),
            outcome,
            rejection: None,
        }))
    }
}

fn build_governed_signed_command() -> (Vec<u8>, String, u64) {
    use ring::{digest, hmac};

    let corpus: serde_json::Value = serde_json::from_slice(include_bytes!(
        "../../../../testdata/proto/runtime/v1/security-context/vectors.json"
    ))
    .expect("security vectors");
    let vector = &corpus["vectors"][0];
    let content_id = vector["content_id"].as_str().expect("content_id");
    let execution_id = content_id
        .strip_prefix("elitea.security-context/")
        .expect("exec id")
        .to_owned();
    let ref_digest = decode_hex(vector["reference_digest_hex"].as_str().expect("digest"));

    let mut signed = crate::protocol::elitea::runtime::v1::SignedWorkerCommandEnvelopeV1::decode(
        bytes("signed_command").as_slice(),
    )
    .expect("signed command");
    let mut command = crate::protocol::elitea::runtime::v1::WorkerCommandV1::decode(
        signed.worker_command_bytes.as_slice(),
    )
    .expect("command");
    command.execution_id = execution_id.clone();
    command.security_context_ref = Some(
        crate::protocol::elitea::runtime::v1::ExecutionSecurityContextReferenceV1 {
            content_entry_id: content_id.to_owned(),
            digest: Some(crate::protocol::elitea::runtime::v1::DigestV1 {
                algorithm: crate::protocol::elitea::runtime::v1::DigestAlgorithmV1::Sha256 as i32,
                value: ref_digest,
            }),
            schema_revision: corpus["schema_revision"]
                .as_str()
                .expect("schema")
                .to_owned(),
        },
    );
    signed.worker_command_bytes = command.encode_to_vec();
    let cmd_digest = digest::digest(&digest::SHA256, &signed.worker_command_bytes);
    signed.worker_command_digest = Some(crate::protocol::elitea::runtime::v1::DigestV1 {
        algorithm: crate::protocol::elitea::runtime::v1::DigestAlgorithmV1::Sha256 as i32,
        value: cmd_digest.as_ref().to_vec(),
    });
    signed.signature = hmac::sign(
        &hmac::Key::new(
            hmac::HMAC_SHA256,
            b"ELITEA_RUNTIME_V1_TEST_ONLY_NOT_A_SECRET",
        ),
        &signed.worker_command_bytes,
    )
    .as_ref()
    .to_vec();
    let raw = signed.encode_to_vec();
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("verified governed command");
    assert!(verified.command().security_context_ref.is_some());
    (raw, execution_id, verified.command().generation)
}

/// A governed command (`security_context_ref` present) hitting
/// `NodeRecoverySuspended` must park inside `execute_owned` rather than handing
/// off via `route_node_recovery_verified` (single claim), and settle `CANCELLED`
/// immediately at `N + 1` once the lease probe sees `Cancelled`.
#[tokio::test]
async fn governed_node_recovery_suspended_parks_in_process_and_settles_cancelled_at_next_sequence()
{
    let (raw, execution_id, generation) = build_governed_signed_command();
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("verified governed command");
    let (_, receipt) =
        crate::agents::node_recovery_checkpoint::OpenedNodeRecoveryVisit::for_test_resumable(
            Arc::new(crate::state::TestStateWriterLease::current()),
            execution_id.clone(),
            generation,
            "thread-1",
            "fetch",
            u64::try_from(NOW).expect("now"),
        )
        .await;
    let trace = Arc::new(Mutex::new(Vec::new()));
    let suspend_emitted = Arc::new(AtomicBool::new(false));
    let (frames, available_capacity) = run_sequence_delivery(
        raw,
        verified,
        GovernedCancelControl {
            trace: Arc::clone(&trace),
            claims: AtomicUsize::new(0),
            suspend_emitted: Arc::clone(&suspend_emitted),
            execution_id: execution_id.clone(),
        },
        Arc::clone(&trace),
        receipt,
        execution_id,
        generation,
        Some(suspend_emitted),
        false,
        Arc::new(AtomicBool::new(false)),
    )
    .await;

    assert!(frames.len() >= 4, "got {} frames", frames.len());
    for (idx, frame) in frames.iter().enumerate() {
        assert_eq!(frame.claim_handoff_watermark, 0);
        assert_eq!(frame.sequence, u64::try_from(idx + 1).expect("seq"));
    }
    let last = frames.last().expect("terminal");
    assert!(last.terminal);
    assert_eq!(
        restored_terminal_failure_kind(last).expect("cancelled terminal"),
        RuntimeFailureKind::Cancelled
    );
    assert_eq!(
        trace
            .lock()
            .expect("trace")
            .iter()
            .filter(|e| **e == "claim")
            .count(),
        1,
    );
    assert_eq!(available_capacity, 1);
}

/// Issue #4114: the run's terminal names the model whose provider answered in
/// a format the platform could not read.
#[test]
fn an_unreadable_answer_terminal_names_its_model() {
    let raw = bytes("signed_command");
    let verified =
        parse_and_verify_agent_command(&raw, Some(&TestOnlyConformanceHmacAuthenticator))
            .expect("command");
    crate::protocol::model_detail::note(
        &verified.command().execution_id,
        "global.anthropic.claude-haiku-5-5",
    );
    let frame = superseded_failure_terminal(RuntimeFailureKind::ModelResponseUnreadable);
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = frame.payload.as_ref()
    else {
        panic!("a runtime error terminal")
    };
    assert_eq!(
        error.safe_message,
        format!(
            "{}\n\nModel: global.anthropic.claude-haiku-5-5",
            crate::protocol::output::MODEL_RESPONSE_UNREADABLE_MESSAGE
        )
    );
    assert!(error.retryable);
    assert_eq!(
        crate::protocol::output::restored_terminal_failure_kind(&frame),
        Some(RuntimeFailureKind::ModelResponseUnreadable)
    );
}

/// How the slot fake's sessions answer a terminal (#4899).
#[derive(Clone, Copy)]
enum TerminalLane {
    /// The live session acknowledges the terminal itself.
    Acknowledges,
    /// The live session loses its stream before the terminal is durable.
    Fails,
}

/// Main's Output stream slots as the worker sees them: a session holds one for
/// as long as it is open, and a terminal that needs a fresh stream waits for
/// one behind every run already queued.
struct SlotState {
    slots: Arc<Semaphore>,
    /// The slots of the other runs of the worker, held for as long as they run.
    _others: Vec<OwnedSemaphorePermit>,
    lane: TerminalLane,
    /// Queue one more run for a slot when the first progress frame is sent,
    /// when every slot is taken.
    queue_a_run: bool,
    queued: Mutex<Vec<tokio::task::JoinHandle<()>>>,
    lane_terminals: AtomicUsize,
    replayed_terminals: AtomicUsize,
}

#[derive(Clone)]
struct SlotConnector {
    state: Arc<SlotState>,
}

struct SlotSession {
    _slot: OwnedSemaphorePermit,
    _prepared: PreparedOutputSpool,
    state: Arc<SlotState>,
}

struct NoProgressReplay;

#[async_trait]
impl AgentProgressReplaySession for NoProgressReplay {
    async fn wait(&mut self) -> Result<ProgressReplayDecision, OutputGrpcError> {
        Err(OutputGrpcError::Unavailable("no progress replay"))
    }

    async fn close(&mut self) -> Result<(), OutputGrpcError> {
        Ok(())
    }
}

#[async_trait]
impl AgentProgressSession for SlotSession {
    async fn publish_progress(
        &mut self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<ProgressReplayDecision, OutputGrpcError> {
        if self.state.queue_a_run && self.state.queued.lock().expect("queued").is_empty() {
            let slots = Arc::clone(&self.state.slots);
            let waiter = tokio::spawn(async move {
                let _slot = slots.acquire_owned().await;
            });
            self.state.queued.lock().expect("queued").push(waiter);
            tokio::task::yield_now().await;
        }
        Ok(ProgressReplayDecision::Acknowledged(
            test_acknowledged_progress(frame)?,
        ))
    }

    fn take_progress_decision(
        &self,
        _frame: &ExecutionOutputFrameV1,
    ) -> Result<Option<ProgressReplayDecision>, OutputGrpcError> {
        Ok(None)
    }

    async fn publish_terminal(
        &mut self,
        verified: &crate::protocol::command::VerifiedAgentCommand,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<Option<DurablyAckedTerminal>, OutputGrpcError> {
        match self.state.lane {
            TerminalLane::Acknowledges => {
                self.state.lane_terminals.fetch_add(1, Ordering::SeqCst);
                test_acknowledged_terminal(verified, frame).map(Some)
            }
            TerminalLane::Fails => Err(OutputGrpcError::Unavailable(
                "the scripted live terminal stream is lost",
            )),
        }
    }

    async fn close(&mut self) -> Result<(), OutputGrpcError> {
        Ok(())
    }
}

#[async_trait]
impl AgentProgressConnector for SlotConnector {
    type Session = SlotSession;
    type Replay = NoProgressReplay;

    async fn connect_progress(
        &self,
        prepared: PreparedOutputSpool,
    ) -> Result<Self::Session, OutputGrpcError> {
        let slot = Arc::clone(&self.state.slots)
            .try_acquire_owned()
            .map_err(|_| OutputGrpcError::Unavailable("every output stream slot is taken"))?;
        Ok(SlotSession {
            _slot: slot,
            _prepared: prepared,
            state: Arc::clone(&self.state),
        })
    }

    async fn start_progress_replay(
        &self,
        _prepared: PreparedOutputSpool,
        _expected: &ExecutionOutputFrameV1,
    ) -> Result<Self::Replay, OutputGrpcError> {
        Err(OutputGrpcError::Unavailable("no progress replay"))
    }
}

#[async_trait]
impl AgentTerminalReplay for SlotConnector {
    async fn replay_terminal(
        &self,
        mut spool: PreparedOutputSpool,
        verified: &crate::protocol::command::VerifiedAgentCommand,
        expected: &ExecutionOutputFrameV1,
    ) -> Result<DurablyAckedTerminal, OutputGrpcError> {
        let _slot = Arc::clone(&self.state.slots)
            .acquire_owned()
            .await
            .map_err(|_| OutputGrpcError::Unavailable("the slots are closed"))?;
        self.state.replayed_terminals.fetch_add(1, Ordering::SeqCst);
        spool.reconcile_pending_through(expected.sequence)?;
        test_acknowledged_terminal(verified, expected)
    }
}

/// One whole native run over the slot fake: the sequence number of its settled
/// terminal. Every step is bounded, so a terminal waiting for a slot fails the
/// test instead of hanging it.
async fn run_over_slots(state: &Arc<SlotState>) -> u64 {
    let trace = Arc::new(Mutex::new(Vec::new()));
    let (_temporary, output_root) = root();
    let outcome = preflight(output_root, "worker-1")
        .prepare(fresh())
        .await
        .expect("empty preflight");
    let AgentOutputPreflightOutcome::Empty(empty) = outcome else {
        panic!("new spool must be empty");
    };
    let control = authorized_control(Arc::clone(&trace));
    let admission = InvocationAdmission::new(
        InvocationAdmissionConfig::new(1, Duration::from_secs(1)).expect("invocation admission"),
    );
    let prepared = prepare_fresh_agent_invocation_with(
        *empty,
        Arc::clone(&control),
        &admission,
        &KindAgentInput {
            trace: Arc::clone(&trace),
            kind: AgentExecutionKind::Application,
        },
        Arc::new(|| NOW),
        AgentPreparationConfig::new(Duration::from_secs(10)).expect("preparation config"),
    )
    .await
    .expect("prepared native invocation");
    let AgentPreparationOutcome::Prepared(prepared) = prepared else {
        panic!("valid native input must reach authorization");
    };
    let coordinator = native_agent_coordinator(
        admission.clone(),
        Arc::new(TestNativeAssembler {
            trace: Arc::clone(&trace),
            agent: Arc::new(ImmediateTextAgent),
            sensitive: false,
        }),
        SlotConnector {
            state: Arc::clone(state),
        },
        Arc::clone(&control),
        Arc::new(recovery_retirer(Arc::clone(&trace), Ok(()))),
        Arc::new(|| NOW + 2),
        1,
        recovery_config(1),
    );
    let invocation = match coordinator.submit(*prepared) {
        Ok(invocation) => invocation,
        Err(rejected) => panic!("native coordination failed: {}", rejected.error()),
    };
    let completion = tokio::time::timeout(Duration::from_secs(10), invocation.wait())
        .await
        .expect("the run finishes without waiting for another run's stream slot")
        .expect("native lifecycle result");
    coordinator.close().await.expect("native lifecycle drain");
    let AgentAuthorizationJobCompletion::Authorized(completion) = completion else {
        panic!("the native lifecycle must own the authorized outcome");
    };
    let AgentAuthorizedLifecycleDisposition::ExecutedSettledAcked { sequence, .. } =
        completion.disposition()
    else {
        panic!("the native lifecycle must settle and retire the command");
    };
    *sequence
}

fn slot_state(lane: TerminalLane, others: usize, queue_a_run: bool) -> Arc<SlotState> {
    let slots = Arc::new(Semaphore::new(others + 1));
    let held = (0..others)
        .map(|_| Arc::clone(&slots).try_acquire_owned().expect("a free slot"))
        .collect();
    Arc::new(SlotState {
        slots,
        _others: held,
        lane,
        queue_a_run,
        queued: Mutex::new(Vec::new()),
        lane_terminals: AtomicUsize::new(0),
        replayed_terminals: AtomicUsize::new(0),
    })
}

/// #4899: a finishing run's terminal goes out on the stream that carried its
/// frames. With four other runs holding the rest of the slots and one more run
/// queued for a slot, closing the stream first handed the slot to the queued
/// run and the terminal waited behind it.
#[tokio::test]
async fn a_finishing_run_sends_its_terminal_without_waiting_for_a_stream_slot() {
    let state = slot_state(TerminalLane::Acknowledges, 4, true);
    assert_eq!(run_over_slots(&state).await, 13);
    assert_eq!(state.lane_terminals.load(Ordering::SeqCst), 1);
    assert_eq!(state.replayed_terminals.load(Ordering::SeqCst), 0);
    let waiters = std::mem::take(&mut *state.queued.lock().expect("queued"));
    for waiter in waiters {
        waiter.await.expect("the queued run got the released slot");
    }
}

/// A live stream lost before the terminal was acknowledged: the terminal is
/// then written and replayed on a fresh stream, as it always was.
#[tokio::test]
async fn a_terminal_the_live_stream_could_not_send_takes_a_fresh_stream() {
    let state = slot_state(TerminalLane::Fails, 0, false);
    assert_eq!(run_over_slots(&state).await, 13);
    assert_eq!(state.lane_terminals.load(Ordering::SeqCst), 0);
    assert_eq!(state.replayed_terminals.load(Ordering::SeqCst), 1);
}

/// An execution whose terminal frame is already durable in its spool.
async fn durable_terminal_fixture() -> (
    tempfile::TempDir,
    AgentOutputSpoolFactory,
    ExecutionOutputFrameV1,
) {
    let (temporary, output_root) = root();
    let AgentOutputPreflightOutcome::Empty(empty) = preflight(output_root, "worker-1")
        .prepare(fresh())
        .await
        .expect("empty preflight")
    else {
        panic!("new spool must be empty");
    };
    let (accepted, output) = empty.into_parts();
    let terminal = terminal_frame(&accepted);
    let (mut spool, factory) = output.into_parts();
    spool.persist(terminal.clone()).expect("durable terminal");
    drop(spool);
    (temporary, factory, terminal)
}

/// A live stream lost with the terminal already durable: the same bytes are
/// replayed on a fresh stream, not written a second time.
#[tokio::test]
async fn a_durable_terminal_is_replayed_as_it_is() {
    let (_temporary, factory, terminal) = durable_terminal_fixture().await;
    let Ok((prepared, _reopener)) =
        prepare_fresh_terminal_spool(None, factory, &terminal, None).await
    else {
        panic!("the exact durable terminal is accepted");
    };
    assert_eq!(prepared.pending_frame_count(), 1);
    assert!(prepared.replays(&terminal));
}

/// Any other frame in the spool still refuses the terminal.
#[tokio::test]
async fn a_different_durable_frame_still_refuses_the_terminal() {
    let (_temporary, factory, terminal) = durable_terminal_fixture().await;
    let mut other = terminal;
    other.occurred_at_unix_millis += 1;
    assert!(matches!(
        prepare_fresh_terminal_spool(None, factory, &other, None).await,
        Err(FreshAgentTerminalError::RecoveryRequired(_))
    ));
}

/// #4841: text deltas of a model turn are gathered into fewer frames.
mod delta_batching {
    use super::*;
    use crate::protocol::elitea::runtime::v1::{NodeEventV1, execution_output_frame_v1};

    fn delta(text: &str) -> NodeEventV1 {
        NodeEventV1 {
            r#type: "agent_llm_chunk".to_owned(),
            stream_id: Some("stream-1".to_owned()),
            message_id: Some("message-1".to_owned()),
            content: serde_json::to_vec(&json!(text)).expect("json"),
            response_metadata: br#"{"tool_run_id":"llm-1"}"#.to_vec(),
            references: b"[]".to_vec(),
            ..NodeEventV1::default()
        }
    }

    fn node_events(state: &FakeProgressState) -> Vec<(u64, NodeEventV1)> {
        state
            .frames
            .lock()
            .expect("frames")
            .iter()
            .filter_map(|frame| match frame.payload.as_ref() {
                Some(execution_output_frame_v1::Payload::NodeEvent(event)) => {
                    Some((frame.sequence, event.clone()))
                }
                _ => None,
            })
            .collect()
    }

    fn text(event: &NodeEventV1) -> String {
        serde_json::from_slice::<String>(&event.content).unwrap_or_default()
    }

    async fn batching_publisher(
        limits: DeltaBatching,
        sends: usize,
    ) -> (
        Arc<FakeProgressState>,
        tempfile::TempDir,
        crate::protocol::command::VerifiedAgentCommand,
        FreshAgentProgressPublisher<FakeProgressConnector>,
    ) {
        let state = FakeProgressState::new(
            std::iter::repeat_with(|| LiveProgressAction::Acknowledge).take(sends),
            [],
        );
        *state.batching.lock().expect("batching") = limits;
        let (temporary, verified, publisher) =
            fresh_progress_publisher(Arc::clone(&state), 2).await;
        (state, temporary, verified, publisher)
    }

    #[tokio::test(start_paused = true)]
    async fn the_first_delta_goes_at_once_and_the_next_ones_leave_as_one_frame() {
        let (state, _temporary, verified, mut publisher) =
            batching_publisher(DeltaBatching::new(100, 4096), 4).await;
        let mut outcomes = Vec::new();
        for (index, piece) in ["He", "llo", ", ", "wörld"].into_iter().enumerate() {
            outcomes.push(
                publisher
                    .publish(
                        &verified,
                        delta(piece),
                        NOW + i64::try_from(index).expect("small"),
                    )
                    .await
                    .expect("delta"),
            );
        }
        assert_eq!(
            outcomes,
            [
                AgentProgressPublishOutcome::Acknowledged { sequence: 5 },
                AgentProgressPublishOutcome::Held,
                AgentProgressPublishOutcome::Held,
                AgentProgressPublishOutcome::Held,
            ]
        );
        assert_eq!(state.sends.load(Ordering::SeqCst), 1);
        assert!(publisher.held_deadline().is_some());
        tokio::time::advance(Duration::from_millis(100)).await;
        let flushed = publisher.flush_held(&verified).await.expect("flush");
        assert_eq!(
            flushed,
            Some(AgentProgressPublishOutcome::Acknowledged { sequence: 6 })
        );
        let events = node_events(&state);
        let texts: Vec<_> = events.iter().map(|(_, event)| text(event)).collect();
        assert_eq!(texts, ["He", "llo, wörld"]);
        assert!(publisher.held_deadline().is_none());
        assert_eq!(
            publisher.flush_held(&verified).await.expect("nothing"),
            None
        );
    }

    #[tokio::test(start_paused = true)]
    async fn a_frame_that_is_not_a_delta_sends_the_held_text_first_in_order() {
        let (state, _temporary, verified, mut publisher) =
            batching_publisher(DeltaBatching::new(100, 4096), 4).await;
        for (index, piece) in ["a", "b", "c"].into_iter().enumerate() {
            publisher
                .publish(
                    &verified,
                    delta(piece),
                    NOW + i64::try_from(index).expect("small"),
                )
                .await
                .expect("delta");
        }
        publisher
            .publish(&verified, browser_progress("tool"), NOW + 10)
            .await
            .expect("the frame behind the text");
        let events = node_events(&state);
        let order: Vec<_> = events
            .iter()
            .map(|(sequence, event)| (*sequence, event.r#type.clone(), text(event)))
            .collect();
        assert_eq!(
            order,
            [
                (5, "agent_llm_chunk".to_owned(), "a".to_owned()),
                (6, "agent_llm_chunk".to_owned(), "bc".to_owned()),
                (7, "agent_response".to_owned(), "tool".to_owned()),
            ]
        );
        // The delta after it opens a new stretch and goes at once.
        publisher
            .publish(&verified, delta("d"), NOW + 11)
            .await
            .expect("first delta after the frame");
        assert_eq!(node_events(&state).len(), 4);
    }

    #[tokio::test(start_paused = true)]
    async fn two_hundred_deltas_over_ten_seconds_make_about_a_hundred_frames() {
        let (state, _temporary, verified, mut publisher) =
            batching_publisher(DeltaBatching::new(100, 4096), 260).await;
        let mut streamed = String::new();
        for index in 0..200_u32 {
            // The lifecycle waits for the deadline beside the stream; so does
            // this loop, which is the only clock the publisher reads.
            if let Some(deadline) = publisher.held_deadline()
                && deadline <= tokio::time::Instant::now()
            {
                publisher.flush_held(&verified).await.expect("timer flush");
            }
            let piece = format!("w{index} ");
            streamed.push_str(&piece);
            publisher
                .publish(&verified, delta(&piece), NOW)
                .await
                .expect("delta");
            tokio::time::advance(Duration::from_millis(50)).await;
        }
        publisher.flush_held(&verified).await.expect("last flush");
        let events = node_events(&state);
        assert!(
            (90..=110).contains(&events.len()),
            "{} frames for 200 deltas",
            events.len()
        );
        let joined: String = events.iter().map(|(_, event)| text(event)).collect();
        assert_eq!(
            joined, streamed,
            "the text is byte for byte the streamed text"
        );
        let sequences: Vec<_> = events.iter().map(|(sequence, _)| *sequence).collect();
        let expected: Vec<_> = (5..5 + u64::try_from(events.len()).expect("small")).collect();
        assert_eq!(sequences, expected, "one contiguous sequence");
    }

    #[tokio::test(start_paused = true)]
    async fn batching_off_sends_one_frame_per_delta() {
        let (state, _temporary, verified, mut publisher) =
            batching_publisher(DeltaBatching::OFF, 3).await;
        for piece in ["a", "b", "c"] {
            let outcome = publisher
                .publish(&verified, delta(piece), NOW)
                .await
                .expect("delta");
            assert!(matches!(
                outcome,
                AgentProgressPublishOutcome::Acknowledged { .. }
            ));
        }
        assert_eq!(state.sends.load(Ordering::SeqCst), 3);
        assert_eq!(state.deferred.load(Ordering::SeqCst), 0);
        assert!(publisher.held_deadline().is_none());
    }

    #[tokio::test(start_paused = true)]
    async fn gathered_frames_go_ahead_of_their_spool_write_and_others_do_not() {
        let (state, _temporary, verified, mut publisher) =
            batching_publisher(DeltaBatching::new(100, 4096), 4).await;
        for piece in ["a", "b", "c"] {
            publisher
                .publish(&verified, delta(piece), NOW)
                .await
                .expect("delta");
        }
        publisher
            .publish(&verified, browser_progress("x"), NOW)
            .await
            .expect("frame");
        // The first delta opens the stream and is written first; the gathered
        // frame behind it is deferred; the frame that is not text is not.
        assert_eq!(state.sends.load(Ordering::SeqCst), 3);
        assert_eq!(state.deferred.load(Ordering::SeqCst), 1);
    }

    #[tokio::test(start_paused = true)]
    async fn a_delta_behind_a_failed_flush_is_held_again_not_lost() {
        let state = FakeProgressState::new(
            [
                LiveProgressAction::Acknowledge,
                LiveProgressAction::AuthorizationFailed,
            ],
            [],
        );
        *state.batching.lock().expect("batching") = DeltaBatching::new(100, 4096);
        let (_temporary, verified, mut publisher) =
            fresh_progress_publisher(Arc::clone(&state), 2).await;
        publisher
            .publish(&verified, delta("a"), NOW)
            .await
            .expect("first");
        publisher
            .publish(&verified, delta("b"), NOW)
            .await
            .expect("held");
        let mut other = delta("c");
        other.message_id = Some("message-2".to_owned());
        assert!(publisher.publish(&verified, other, NOW).await.is_err());
        assert!(
            publisher.held_deadline().is_some(),
            "the delta that triggered the flush is still held"
        );
    }

    #[tokio::test(start_paused = true)]
    async fn a_delta_with_more_in_its_metadata_is_never_gathered() {
        let (state, _temporary, verified, mut publisher) =
            batching_publisher(DeltaBatching::new(100, 4096), 4).await;
        publisher
            .publish(&verified, delta("a"), NOW)
            .await
            .expect("first");
        let mut nested = delta("b");
        nested.response_metadata =
            br#"{"tool_run_id":"llm-1","parent_agent_call_id":"c1"}"#.to_vec();
        let outcome = publisher
            .publish(&verified, nested, NOW)
            .await
            .expect("nested delta");
        assert!(matches!(
            outcome,
            AgentProgressPublishOutcome::Acknowledged { .. }
        ));
        assert_eq!(state.sends.load(Ordering::SeqCst), 2);
    }

    /// What the crash contract rests on (#4841): text still held when the
    /// publisher goes away exists nowhere. What was sent is a contiguous
    /// prefix of the stream, and no frame of the held text exists, in the
    /// spool or on the wire. (Recovery itself is not run here.)
    #[tokio::test(start_paused = true)]
    async fn held_text_is_neither_sent_nor_spooled_when_the_publisher_is_dropped() {
        let (state, temporary, verified, mut publisher) =
            batching_publisher(DeltaBatching::new(100, 4096), 4).await;
        for piece in ["a", "b", "c"] {
            publisher
                .publish(&verified, delta(piece), NOW)
                .await
                .expect("delta");
        }
        assert!(publisher.held_deadline().is_some());
        drop(publisher);
        let sent: Vec<_> = node_events(&state)
            .iter()
            .map(|(sequence, event)| (*sequence, text(event)))
            .collect();
        assert_eq!(sent, [(5, "a".to_owned())]);
        let spooled: usize = std::fs::read_dir(temporary.path())
            .expect("root")
            .flatten()
            .map(|directory| std::fs::read_dir(directory.path()).map_or(0, Iterator::count))
            .sum();
        assert_eq!(spooled, 0, "no held text reached the spool");
    }

    /// A stop or a deadline refuses the frame that carried the older text. The
    /// text behind it is dropped, and the terminal can still be bound.
    #[tokio::test(start_paused = true)]
    async fn a_refused_batch_drops_the_text_behind_it_and_the_terminal_still_goes() {
        let state = FakeProgressState::new(
            [
                LiveProgressAction::Acknowledge,
                LiveProgressAction::RejectCancellation,
            ],
            [],
        );
        *state.batching.lock().expect("batching") = DeltaBatching::new(100, 512);
        let (_temporary, verified, mut publisher) =
            fresh_progress_publisher(Arc::clone(&state), 2).await;
        let big = "x".repeat(300);
        publisher
            .publish(&verified, delta("a"), NOW)
            .await
            .expect("first delta");
        assert_eq!(
            publisher
                .publish(&verified, delta(&big), NOW + 1)
                .await
                .expect("held"),
            AgentProgressPublishOutcome::Held
        );
        assert_eq!(
            publisher
                .publish(&verified, delta(&big), NOW + 2)
                .await
                .expect("the flush is refused"),
            AgentProgressPublishOutcome::Rejected { sequence: 6 }
        );
        assert!(publisher.held_deadline().is_none(), "nothing stays held");
        publisher
            .settle_held_before_terminal(&verified)
            .await
            .expect("a stop is not recovery-required");
    }

    /// The same when the refused frame is the one the timer sent.
    #[tokio::test(start_paused = true)]
    async fn a_refused_timer_flush_does_not_block_the_terminal() {
        let state = FakeProgressState::new(
            [
                LiveProgressAction::Acknowledge,
                LiveProgressAction::RejectCancellation,
            ],
            [],
        );
        *state.batching.lock().expect("batching") = DeltaBatching::new(100, 512);
        let (_temporary, verified, mut publisher) =
            fresh_progress_publisher(Arc::clone(&state), 2).await;
        for piece in ["a", "b", "c"] {
            publisher
                .publish(&verified, delta(piece), NOW)
                .await
                .expect("delta");
        }
        tokio::time::advance(Duration::from_millis(100)).await;
        assert_eq!(
            publisher.flush_held(&verified).await.expect("flush"),
            Some(AgentProgressPublishOutcome::Rejected { sequence: 6 })
        );
        assert!(publisher.held_deadline().is_none());
        publisher
            .settle_held_before_terminal(&verified)
            .await
            .expect("a stop is not recovery-required");
    }
}
