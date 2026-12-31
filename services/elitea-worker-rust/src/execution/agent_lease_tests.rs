use std::future::pending;
use std::sync::atomic::{AtomicBool, AtomicI64, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use async_trait::async_trait;
use tokio::sync::Notify;
use tokio::time::timeout;
use tonic::{Request, Response, Status};

use super::agent_lease::{
    ClaimLeaseActivation, ClaimLeaseError, ClaimLeaseErrorCode, ClaimLeaseMonitor,
    ClaimLeaseMonitorConfig,
};
use crate::protocol::control::{
    AgentControlClient, test_lease_starting_execution, test_terminal_claim_recovery,
};
use crate::protocol::elitea::runtime::v1::{
    AuthorizeInvocationRequestV1, AuthorizeInvocationResponseV1, BeginExecutionRequestV1,
    BeginExecutionResponseV1, ClaimCommandRequestV1, ClaimCommandResponseV1,
    ClaimSteeringMessagesRequestV1, ClaimSteeringMessagesResponseV1,
    DelegationAssertionDispositionV1, DesiredExecutionStateV1, MintDelegationAssertionRequestV1,
    MintDelegationAssertionResponseV1, ObserveDesiredStateRequestV1, ObserveDesiredStateResponseV1,
    PrepareSettlementRequestV1, PrepareSettlementResponseV1, RenewLeaseRequestV1,
    RenewLeaseResponseV1, RuntimeErrorCodeV1, RuntimeErrorV1, SteeringMessageV1,
};
use crate::transport::{ControlGrpcConfig, ControlRpc};

const NOW: i64 = 1_700_000_000_000;

struct FakeState {
    renew: Mutex<RenewLeaseResponseV1>,
    observe: Mutex<ObserveDesiredStateResponseV1>,
    calls: Mutex<Vec<&'static str>>,
    renew_requests: Mutex<Vec<RenewLeaseRequestV1>>,
    clock_after_observe: Mutex<Option<(Arc<AtomicI64>, i64)>>,
    stall_renew: AtomicBool,
    /// When each renewal call arrived (the paused clock of a test).
    renew_times: Mutex<Vec<tokio::time::Instant>>,
    /// The next renewals that fail as an unavailable Main.
    renew_failures: AtomicUsize,
    /// The next desired-state observations that fail as an unavailable Main.
    observe_failures: AtomicUsize,
    /// An older Main replica: its strict codec refuses a renewal naming the
    /// egress proxy token's expiry (field 16) as an unknown field.
    refuse_renewal_field_16: AtomicBool,
    renew_started: Notify,
    renew_active: AtomicBool,
    /// `None`: this Main does not serve `ClaimSteeringMessages`.
    steering: Mutex<Option<ClaimSteeringMessagesResponseV1>>,
    steering_requests: Mutex<Vec<ClaimSteeringMessagesRequestV1>>,
    /// The next steering calls that Main refuses (not confirmed).
    steering_failures: AtomicUsize,
    /// `None`: this Main does not serve `MintDelegationAssertion`.
    mint: Mutex<Option<MintDelegationAssertionResponseV1>>,
    mint_requests: Mutex<Vec<MintDelegationAssertionRequestV1>>,
    /// While set, a mint waits for `mint_release`.
    stall_mint: AtomicBool,
    mint_release: Notify,
}

impl Default for FakeState {
    fn default() -> Self {
        Self {
            renew: Mutex::new(RenewLeaseResponseV1 {
                workspace_wrap_up: false,
                egress_proxy: None,
                lease_expires_at_unix_millis: NOW + 60_000,
                desired_state: DesiredExecutionStateV1::Running as i32,
                rejection: None,
            }),
            observe: Mutex::new(ObserveDesiredStateResponseV1 {
                workspace_wrap_up: false,
                desired_state: DesiredExecutionStateV1::Running as i32,
                rejection: None,
            }),
            calls: Mutex::new(Vec::new()),
            renew_requests: Mutex::new(Vec::new()),
            clock_after_observe: Mutex::new(None),
            stall_renew: AtomicBool::new(false),
            renew_times: Mutex::new(Vec::new()),
            renew_failures: AtomicUsize::new(0),
            observe_failures: AtomicUsize::new(0),
            refuse_renewal_field_16: AtomicBool::new(false),
            renew_started: Notify::new(),
            renew_active: AtomicBool::new(false),
            steering: Mutex::new(None),
            steering_requests: Mutex::new(Vec::new()),
            steering_failures: AtomicUsize::new(0),
            mint: Mutex::new(None),
            mint_requests: Mutex::new(Vec::new()),
            stall_mint: AtomicBool::new(false),
            mint_release: Notify::new(),
        }
    }
}

#[derive(Clone)]
struct FakeRpc(Arc<FakeState>);

struct ActiveRenew<'a>(&'a AtomicBool);

impl Drop for ActiveRenew<'_> {
    fn drop(&mut self) {
        self.0.store(false, Ordering::SeqCst);
    }
}

#[async_trait]
impl ControlRpc for FakeRpc {
    async fn claim_command(
        &self,
        _request: Request<ClaimCommandRequestV1>,
    ) -> Result<Response<ClaimCommandResponseV1>, Status> {
        panic!("the lease monitor must not claim")
    }

    async fn begin_execution(
        &self,
        _request: Request<BeginExecutionRequestV1>,
    ) -> Result<Response<BeginExecutionResponseV1>, Status> {
        panic!("the lease monitor must not begin execution")
    }

    async fn authorize_invocation(
        &self,
        _request: Request<AuthorizeInvocationRequestV1>,
    ) -> Result<Response<AuthorizeInvocationResponseV1>, Status> {
        panic!("the lease monitor must not authorize invocation")
    }

    async fn claim_steering_messages(
        &self,
        request: Request<ClaimSteeringMessagesRequestV1>,
    ) -> Result<Response<ClaimSteeringMessagesResponseV1>, Status> {
        let req = request.into_inner();
        let requested_target = req.target_call_id.clone();
        self.0.calls.lock().expect("calls").push("steer");
        self.0
            .steering_requests
            .lock()
            .expect("steering requests")
            .push(req);
        if self
            .0
            .steering_failures
            .try_update(Ordering::SeqCst, Ordering::SeqCst, |left| {
                left.checked_sub(1)
            })
            .is_ok()
        {
            return Ok(Response::new(ClaimSteeringMessagesResponseV1 {
                messages: Vec::new(),
                rejection: Some(RuntimeErrorV1 {
                    code: RuntimeErrorCodeV1::DependencyUnavailable as i32,
                    retryable: true,
                    ..RuntimeErrorV1::default()
                }),
            }));
        }
        self.0
            .steering
            .lock()
            .expect("steering")
            .clone()
            .map(|mut resp| {
                resp.messages
                    .retain(|message| message.target_call_id == requested_target);
                Response::new(resp)
            })
            .ok_or_else(|| Status::unimplemented("steering"))
    }

    async fn mint_delegation_assertion(
        &self,
        request: Request<MintDelegationAssertionRequestV1>,
    ) -> Result<Response<MintDelegationAssertionResponseV1>, Status> {
        self.0.calls.lock().expect("calls").push("mint");
        self.0
            .mint_requests
            .lock()
            .expect("mint requests")
            .push(request.into_inner());
        if self.0.stall_mint.load(Ordering::SeqCst) {
            self.0.mint_release.notified().await;
        }
        self.0
            .mint
            .lock()
            .expect("mint")
            .clone()
            .map(Response::new)
            .ok_or_else(|| Status::unimplemented("mint"))
    }

    async fn renew_lease(
        &self,
        request: Request<RenewLeaseRequestV1>,
    ) -> Result<Response<RenewLeaseResponseV1>, Status> {
        self.0.calls.lock().expect("calls").push("renew");
        self.0
            .renew_times
            .lock()
            .expect("renew times")
            .push(tokio::time::Instant::now());
        let request = request.into_inner();
        let names_field_16 = request.egress_proxy_expires_at_unix_millis != 0;
        self.0
            .renew_requests
            .lock()
            .expect("renew requests")
            .push(request);
        if names_field_16 && self.0.refuse_renewal_field_16.load(Ordering::SeqCst) {
            // What an older Main's strict codec answers, before any handler.
            return Err(Status::internal(
                "grpc: error unmarshalling request: strict protobuf contract violation: unknown field 16 in elitea.runtime.v1.RenewLeaseRequestV1",
            ));
        }
        if fails_once(&self.0.renew_failures) {
            return Err(Status::unavailable("Main restarts"));
        }
        if self.0.stall_renew.load(Ordering::SeqCst) {
            self.0.renew_active.store(true, Ordering::SeqCst);
            let _active = ActiveRenew(&self.0.renew_active);
            self.0.renew_started.notify_one();
            pending::<()>().await;
        }
        Ok(Response::new(self.0.renew.lock().expect("renew").clone()))
    }

    async fn observe_desired_state(
        &self,
        _request: Request<ObserveDesiredStateRequestV1>,
    ) -> Result<Response<ObserveDesiredStateResponseV1>, Status> {
        self.0.calls.lock().expect("calls").push("observe");
        if fails_once(&self.0.observe_failures) {
            return Err(Status::unavailable("Main restarts"));
        }
        if let Some((clock, value)) = self
            .0
            .clock_after_observe
            .lock()
            .expect("clock update")
            .as_ref()
        {
            clock.store(*value, Ordering::SeqCst);
        }
        Ok(Response::new(
            self.0.observe.lock().expect("observe").clone(),
        ))
    }

    async fn prepare_settlement(
        &self,
        _request: Request<PrepareSettlementRequestV1>,
    ) -> Result<Response<PrepareSettlementResponseV1>, Status> {
        panic!("the lease monitor must not prepare settlement")
    }
}

/// Take one planned failure, if any is left.
fn fails_once(planned: &AtomicUsize) -> bool {
    planned
        .try_update(Ordering::SeqCst, Ordering::SeqCst, |left| {
            left.checked_sub(1)
        })
        .is_ok()
}

fn client(state: Arc<FakeState>) -> Arc<AgentControlClient<FakeRpc>> {
    client_with_deadline(state, Duration::from_secs(1))
}

fn client_with_deadline(
    state: Arc<FakeState>,
    deadline: Duration,
) -> Arc<AgentControlClient<FakeRpc>> {
    Arc::new(
        AgentControlClient::new(
            FakeRpc(state),
            ControlGrpcConfig {
                deadline,
                workload_session_id: "session-1".to_owned(),
                producer_id: "producer-1".to_owned(),
            },
        )
        .expect("control client"),
    )
}

fn config(poll_interval: Duration) -> ClaimLeaseMonitorConfig {
    ClaimLeaseMonitorConfig::new(poll_interval).expect("valid lease interval")
}

#[tokio::test(flavor = "current_thread")]
async fn immediate_poll_is_sequential_and_uses_unique_renewal_keys() {
    let state = Arc::new(FakeState::default());
    let clock = Arc::new(|| NOW);
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        clock,
        config(Duration::from_secs(10)),
    );

    monitor.check_now().await.expect("first poll");
    monitor.check_now().await.expect("second poll");
    assert_eq!(
        *state.calls.lock().expect("calls"),
        ["renew", "observe", "renew", "observe"]
    );
    {
        let requests = state.renew_requests.lock().expect("renew requests");
        assert!(requests[0].idempotency_key.ends_with(":1"));
        assert!(requests[1].idempotency_key.ends_with(":2"));
        assert_ne!(requests[0].idempotency_key, requests[1].idempotency_key);
    }
    monitor.close().await.expect("close");
}

#[tokio::test(flavor = "current_thread")]
async fn state_probe_keeps_one_poll_for_renewal_and_fails_closed_before_expiry() {
    let state = Arc::new(FakeState::default());
    let clock = Arc::new(AtomicI64::new(NOW));
    let sampled_clock = {
        let clock = Arc::clone(&clock);
        Arc::new(move || clock.load(Ordering::SeqCst))
    };
    let monitor = ClaimLeaseMonitor::start(
        client(state),
        test_lease_starting_execution(NOW + 30_000),
        sampled_clock,
        config(Duration::from_secs(10)),
    );
    let probe = monitor.state_probe();
    probe.ensure_running().expect("initial state-write margin");

    clock.store(NOW + 10_001, Ordering::SeqCst);
    probe
        .ensure_running()
        .expect("periodic renewal boundary remains writable");

    clock.store(NOW + 20_001, Ordering::SeqCst);
    let expired = probe.ensure_running().expect_err("insufficient margin");
    assert_eq!(expired.code(), ClaimLeaseErrorCode::LeaseLost);

    monitor.close().await.expect("close monitor");
    let closed = probe.ensure_running().expect_err("closed monitor");
    assert_eq!(closed.code(), ClaimLeaseErrorCode::MonitorClosed);
}

#[tokio::test(flavor = "current_thread")]
async fn successful_renewal_extends_the_state_probe_deadline() {
    let state = Arc::new(FakeState::default());
    let clock = Arc::new(AtomicI64::new(NOW));
    let sampled_clock = {
        let clock = Arc::clone(&clock);
        Arc::new(move || clock.load(Ordering::SeqCst))
    };
    let monitor = ClaimLeaseMonitor::start(
        client(state),
        test_lease_starting_execution(NOW + 20_500),
        sampled_clock,
        config(Duration::from_secs(10)),
    );
    let probe = monitor.state_probe();
    probe.ensure_running().expect("initial state-write margin");

    monitor.check_now().await.expect("renew lease");
    clock.store(NOW + 30_000, Ordering::SeqCst);
    probe
        .ensure_running()
        .expect("renewed state-write margin is published");
    monitor.close().await.expect("close monitor");
    assert_eq!(
        probe
            .ensure_running()
            .expect_err("closed monitor after unseen renewal")
            .code(),
        ClaimLeaseErrorCode::MonitorClosed
    );
}

#[tokio::test(flavor = "current_thread")]
async fn margin_uses_clock_sampled_after_desired_state_observation() {
    let state = Arc::new(FakeState::default());
    let clock = Arc::new(AtomicI64::new(NOW));
    *state.clock_after_observe.lock().expect("clock update") =
        Some((Arc::clone(&clock), NOW + 40_001));
    let sampled_clock = {
        let clock = Arc::clone(&clock);
        Arc::new(move || clock.load(Ordering::SeqCst))
    };
    let monitor = ClaimLeaseMonitor::start(
        client(state),
        test_lease_starting_execution(NOW + 60_000),
        sampled_clock,
        config(Duration::from_secs(10)),
    );

    let error = monitor.check_now().await.expect_err("insufficient margin");
    assert_eq!(error.code(), ClaimLeaseErrorCode::LeaseLost);
    assert!(!error.retryable());
    assert_eq!(
        error.to_string(),
        "the renewed claim lease has insufficient execution margin"
    );
    assert!(matches!(
        monitor.close().await,
        Err(ClaimLeaseError::LeaseLost(_))
    ));
}

#[tokio::test(flavor = "current_thread")]
async fn cancellation_is_latched_while_manual_renewal_continues() {
    let state = Arc::new(FakeState::default());
    state.renew.lock().expect("renew").desired_state = DesiredExecutionStateV1::Cancelled as i32;
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );

    let first = monitor.check_now().await.expect_err("cancelled");
    assert_eq!(first.code(), ClaimLeaseErrorCode::Cancelled);
    state.renew.lock().expect("renew").desired_state = DesiredExecutionStateV1::Running as i32;
    let second = monitor
        .check_now()
        .await
        .expect_err("cancellation remains latched");
    assert_eq!(second.code(), ClaimLeaseErrorCode::Cancelled);
    assert_eq!(
        state.renew_requests.lock().expect("renew requests").len(),
        2
    );
    assert!(matches!(
        monitor.ensure_running(),
        Err(ClaimLeaseError::Cancelled(_))
    ));
    monitor.close().await.expect("cancelled close");
}

#[tokio::test(flavor = "current_thread")]
async fn a_fatal_failure_after_cancellation_becomes_authoritative() {
    let state = Arc::new(FakeState::default());
    state.renew.lock().expect("renew").desired_state = DesiredExecutionStateV1::Cancelled as i32;
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let mut probe = monitor.state_probe();
    probe.ensure_running().expect("initial probe state");
    assert_eq!(
        monitor.check_now().await.expect_err("cancelled").code(),
        ClaimLeaseErrorCode::Cancelled
    );
    assert_eq!(
        probe
            .wait_for_change()
            .await
            .expect_err("probe observes cancellation")
            .code(),
        ClaimLeaseErrorCode::Cancelled
    );

    *state.renew.lock().expect("renew") = RenewLeaseResponseV1 {
        workspace_wrap_up: false,
        egress_proxy: None,
        lease_expires_at_unix_millis: 0,
        desired_state: DesiredExecutionStateV1::Unspecified as i32,
        rejection: Some(RuntimeErrorV1 {
            code: RuntimeErrorCodeV1::Internal as i32,
            safe_message: "must not be exposed".to_owned(),
            retryable: true,
            ..Default::default()
        }),
    };
    let fatal = monitor
        .check_now()
        .await
        .expect_err("fatal renewal failure");
    assert_eq!(fatal.code(), ClaimLeaseErrorCode::Control);
    assert!(fatal.retryable());
    assert_eq!(
        fatal.to_string(),
        "claim lease control failed: a required runtime control dependency is unavailable"
    );
    assert!(matches!(
        monitor.ensure_running(),
        Err(ClaimLeaseError::Control(_))
    ));
    assert_eq!(
        probe
            .wait_for_change()
            .await
            .expect_err("probe observes later fatal state")
            .code(),
        ClaimLeaseErrorCode::Control
    );
    assert!(monitor.close().await.is_err());
}

/// The claim lease probe is the cloud host's `ExecutionGuard` (ADR-0029):
/// durable Stop is a cooperative `Stopped`, a later fatal state `Lost`.
#[tokio::test(flavor = "current_thread")]
async fn the_lease_probe_is_the_cloud_execution_guard() {
    use elitea_agent_runtime::host::{ExecutionEnd, ExecutionGuard};

    let state = Arc::new(FakeState::default());
    state.renew.lock().expect("renew").desired_state = DesiredExecutionStateV1::Cancelled as i32;
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let mut guard = monitor.state_probe();
    assert_eq!(ExecutionGuard::ensure_current(&guard), Ok(()));
    monitor.check_now().await.expect_err("cancelled");
    assert_eq!(guard.ended().await, ExecutionEnd::Stopped);
    assert_eq!(
        ExecutionGuard::ensure_current(&guard),
        Err(ExecutionEnd::Stopped)
    );

    *state.renew.lock().expect("renew") = RenewLeaseResponseV1 {
        workspace_wrap_up: false,
        egress_proxy: None,
        lease_expires_at_unix_millis: 0,
        desired_state: DesiredExecutionStateV1::Unspecified as i32,
        rejection: Some(RuntimeErrorV1 {
            code: RuntimeErrorCodeV1::Internal as i32,
            safe_message: "must not be exposed".to_owned(),
            retryable: true,
            ..Default::default()
        }),
    };
    monitor
        .check_now()
        .await
        .expect_err("fatal renewal failure");
    assert_eq!(guard.ended().await, ExecutionEnd::Lost);
    assert_eq!(
        ExecutionGuard::ensure_current(&guard),
        Err(ExecutionEnd::Lost)
    );
    assert!(monitor.close().await.is_err());
}

#[tokio::test(flavor = "current_thread", start_paused = true)]
async fn periodic_schedule_skips_missed_intervals_without_a_burst() {
    let state = Arc::new(FakeState::default());
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    monitor.check_now().await.expect("immediate poll");

    tokio::time::advance(Duration::from_secs(35)).await;
    tokio::task::yield_now().await;
    assert_eq!(
        state.renew_requests.lock().expect("renew requests").len(),
        2,
        "only one overdue periodic poll may run"
    );

    tokio::time::advance(Duration::from_secs(5)).await;
    tokio::task::yield_now().await;
    assert_eq!(
        state.renew_requests.lock().expect("renew requests").len(),
        3
    );
    monitor.close().await.expect("close");
}

#[tokio::test(flavor = "current_thread", start_paused = true)]
async fn terminal_recovery_starts_periodic_supervision_without_a_pre_replay_poll() {
    let state = Arc::new(FakeState::default());
    let monitor = ClaimLeaseMonitor::start_recovery(
        client(Arc::clone(&state)),
        test_terminal_claim_recovery(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );

    tokio::task::yield_now().await;
    assert!(
        state.calls.lock().expect("calls").is_empty(),
        "the exact durable terminal must be replayed before a new desired-state poll"
    );

    tokio::time::advance(Duration::from_secs(10)).await;
    tokio::task::yield_now().await;
    assert_eq!(*state.calls.lock().expect("calls"), ["renew", "observe"]);
    monitor.close().await.expect("close");
}

#[tokio::test(flavor = "current_thread")]
async fn draining_is_a_retryable_fatal_state_with_stable_operator_text() {
    let state = Arc::new(FakeState::default());
    state.observe.lock().expect("observe").desired_state = DesiredExecutionStateV1::Draining as i32;
    let monitor = ClaimLeaseMonitor::start(
        client(state),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );

    let error = monitor.check_now().await.expect_err("draining");
    assert_eq!(error.code().as_str(), "claim_lease_draining");
    assert!(error.retryable());
    assert_eq!(
        error.to_string(),
        "the execution is draining and cannot continue on this worker"
    );
    assert!(matches!(
        monitor.close().await,
        Err(ClaimLeaseError::Draining(_))
    ));
}

struct ActiveOperation(Arc<AtomicBool>);

impl Drop for ActiveOperation {
    fn drop(&mut self) {
        self.0.store(false, Ordering::SeqCst);
    }
}

#[tokio::test(flavor = "current_thread")]
async fn durable_stop_cancels_only_a_pre_invocation_future() {
    let state = Arc::new(FakeState::default());
    state.renew.lock().expect("renew").desired_state = DesiredExecutionStateV1::Cancelled as i32;
    let mut monitor = ClaimLeaseMonitor::start(
        client(state),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_millis(10)),
    );
    let active = Arc::new(AtomicBool::new(false));
    let operation_active = Arc::clone(&active);
    let operation = async move {
        operation_active.store(true, Ordering::SeqCst);
        let _active = ActiveOperation(Arc::clone(&operation_active));
        pending::<()>().await;
    };

    let error = timeout(
        Duration::from_secs(1),
        monitor.run_pre_invocation(operation),
    )
    .await
    .expect("bounded cancellation")
    .expect_err("durable stop");
    assert_eq!(error.code(), ClaimLeaseErrorCode::Cancelled);
    assert!(!active.load(Ordering::SeqCst));
    monitor.close().await.expect("close");
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn activation_revision_does_not_starve_pre_invocation_work() {
    let state = Arc::new(FakeState::default());
    let mut monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let ClaimLeaseActivation::Active(execution) = monitor.activate().await else {
        panic!("lease activation must succeed");
    };

    let value = timeout(
        Duration::from_secs(1),
        monitor.run_pre_invocation(async { "materialized" }),
    )
    .await
    .expect("pre-invocation operation must not be starved")
    .expect("lease remains active");

    assert_eq!(value, "materialized");
    assert_eq!(
        state.renew_requests.lock().expect("renew requests").len(),
        1
    );
    drop(execution);
    monitor.close().await.expect("close");
}

#[tokio::test(flavor = "current_thread")]
async fn close_cancels_a_stalled_control_attempt_and_releases_authority() {
    let state = Arc::new(FakeState::default());
    state.stall_renew.store(true, Ordering::SeqCst);
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_millis(1)),
    );

    timeout(Duration::from_secs(1), state.renew_started.notified())
        .await
        .expect("renew started");
    assert!(state.renew_active.load(Ordering::SeqCst));
    timeout(Duration::from_secs(1), monitor.close())
        .await
        .expect("bounded close")
        .expect("close");
    assert!(!state.renew_active.load(Ordering::SeqCst));
}

#[test]
fn polling_configuration_matches_the_integer_millisecond_v1_profile() {
    assert!(ClaimLeaseMonitorConfig::new(Duration::from_millis(1)).is_ok());
    assert!(ClaimLeaseMonitorConfig::new(Duration::from_secs(10)).is_ok());
    for invalid in [
        Duration::ZERO,
        Duration::from_nanos(999_999),
        Duration::from_nanos(1_000_001),
        Duration::from_millis(10_001),
    ] {
        let error = ClaimLeaseMonitorConfig::new(invalid).expect_err("invalid interval");
        assert_eq!(error.code(), ClaimLeaseErrorCode::InvalidConfiguration);
        assert!(!error.retryable());
    }
}

#[tokio::test]
async fn checkpoint_inspection_requires_one_live_poll_without_fresh_authority() {
    let state = Arc::new(FakeState::default());
    let mut monitor = ClaimLeaseMonitor::start_checkpoint_inspection(
        client(state.clone()),
        crate::protocol::control::test_model_checkpoint_inspection(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    assert!(matches!(
        monitor.activate().await,
        ClaimLeaseActivation::Unavailable(_)
    ));
    assert!(state.calls.lock().expect("calls").is_empty());
    let inspection = monitor
        .activate_checkpoint_inspection()
        .await
        .unwrap_or_else(|_| panic!("live inspection"));
    assert_eq!(*state.calls.lock().expect("calls"), ["renew", "observe"]);
    let (_pending, session) = inspection.into_session_inspection();
    assert_eq!(session.into_writer_binding().execution_id, "execution-one");
    assert!(monitor.activate_checkpoint_inspection().await.is_err());
    monitor.close().await.expect("close");
}

#[tokio::test]
async fn cancelled_or_expired_checkpoint_poll_never_issues_session_access() {
    for cancelled in [true, false] {
        let state = Arc::new(FakeState::default());
        let clock = Arc::new(AtomicI64::new(NOW));
        if cancelled {
            state.observe.lock().expect("observe").desired_state =
                DesiredExecutionStateV1::Cancelled as i32;
        } else {
            *state.clock_after_observe.lock().expect("clock") = Some((clock.clone(), NOW + 70_000));
        }
        let observed_clock = clock.clone();
        let mut monitor = ClaimLeaseMonitor::start_checkpoint_inspection(
            client(state),
            crate::protocol::control::test_model_checkpoint_inspection(NOW + 60_000),
            Arc::new(move || observed_clock.load(Ordering::SeqCst)),
            config(Duration::from_secs(10)),
        );
        assert!(monitor.activate_checkpoint_inspection().await.is_err());
        assert!(monitor.activate_checkpoint_inspection().await.is_err());
        let closed = monitor.close().await;
        if cancelled {
            closed.expect("cancelled close");
        } else {
            assert!(matches!(closed, Err(ClaimLeaseError::LeaseLost(_))));
        }
    }
}

/// ADR-0034 take back: a renewal that says `workspace_wrap_up` latches the
/// probe's wrap-up signal; the lease stays RUNNING (no cancellation), and a
/// later renewal without it does not clear the signal.
#[tokio::test(flavor = "current_thread")]
async fn the_take_back_signal_is_latched_and_the_lease_stays_running() {
    let state = Arc::new(FakeState::default());
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let probe = monitor.state_probe();
    let mut signal = probe.wrap_up_signal();
    monitor.check_now().await.expect("running");
    assert!(!*signal.borrow(), "no take back yet");

    state.renew.lock().expect("renew").workspace_wrap_up = true;
    monitor.check_now().await.expect("still running");
    tokio::time::timeout(
        Duration::from_secs(1),
        signal.wait_for(|requested| *requested),
    )
    .await
    .expect("signalled")
    .expect("monitor alive");
    probe
        .ensure_running()
        .expect("a take back is not a cancellation");

    state.renew.lock().expect("renew").workspace_wrap_up = false;
    monitor.check_now().await.expect("running");
    assert!(*probe.wrap_up_signal().borrow(), "the signal stays latched");
    monitor.close().await.expect("close");
}

fn steering_message(id: &str, content: &str) -> SteeringMessageV1 {
    steering_message_for_target(id, content, "")
}

fn steering_message_for_target(id: &str, content: &str, target_call_id: &str) -> SteeringMessageV1 {
    SteeringMessageV1 {
        steering_id: id.to_owned(),
        content: content.to_owned(),
        queued_at_unix_millis: NOW,
        target_call_id: target_call_id.to_owned(),
    }
}

fn steer_calls(state: &FakeState) -> usize {
    state
        .calls
        .lock()
        .expect("calls")
        .iter()
        .filter(|call| **call == "steer")
        .count()
}

// Client contract 1.27: the probe claims through the lease actor and gets the
// texts in queue order; a refusal gives nothing and keeps asking later.
#[tokio::test(flavor = "current_thread")]
async fn state_probe_claims_steering_in_queue_order_and_survives_a_refusal() {
    let state = Arc::new(FakeState::default());
    *state.steering.lock().expect("steering") = Some(ClaimSteeringMessagesResponseV1 {
        messages: vec![
            steering_message("s-1", "skip the tests"),
            steering_message("s-2", "use main"),
        ],
        rejection: None,
    });
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let probe = monitor.state_probe();
    assert_eq!(probe.claim_steering().await, ["skip the tests", "use main"]);

    *state.steering.lock().expect("steering") = Some(ClaimSteeringMessagesResponseV1 {
        messages: Vec::new(),
        rejection: Some(RuntimeErrorV1 {
            code: RuntimeErrorCodeV1::StaleFence as i32,
            retryable: false,
            ..RuntimeErrorV1::default()
        }),
    });
    assert_eq!(probe.claim_steering().await, Vec::<String>::new());
    assert_eq!(probe.claim_steering().await, Vec::<String>::new());
    // The claim, its acknowledgement (no checkpoint is bound), then two
    // refused claims.
    assert_eq!(
        steer_calls(&state),
        4,
        "a refusal does not turn steering off"
    );
    monitor.close().await.expect("close");
}

// A Main without the RPC is asked once per claim, never again.
#[tokio::test(flavor = "current_thread")]
async fn state_probe_stops_asking_a_main_without_steering() {
    let state = Arc::new(FakeState::default());
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let probe = monitor.state_probe();
    assert_eq!(probe.claim_steering().await, Vec::<String>::new());
    assert_eq!(probe.claim_steering().await, Vec::<String>::new());
    assert_eq!(steer_calls(&state), 1);
    monitor.close().await.expect("close");
    assert_eq!(
        probe.claim_steering().await,
        Vec::<String>::new(),
        "a closed monitor claims nothing"
    );
}

fn steering_acks(state: &FakeState) -> Vec<(Vec<String>, bool)> {
    state
        .steering_requests
        .lock()
        .expect("steering requests")
        .iter()
        .map(|request| {
            (
                request.acknowledged_steering_ids.clone(),
                request.acknowledge_only,
            )
        })
        .collect()
}

fn serve_steering(state: &FakeState, messages: Vec<SteeringMessageV1>) {
    *state.steering.lock().expect("steering") = Some(ClaimSteeringMessagesResponseV1 {
        messages,
        rejection: None,
    });
}

// Without a model checkpoint the model request that follows is the only
// proof: the probe acknowledges the taken messages at once.
#[tokio::test(flavor = "current_thread")]
async fn steering_without_a_checkpoint_is_acknowledged_when_taken() {
    let state = Arc::new(FakeState::default());
    serve_steering(&state, vec![steering_message("s-1", "skip the tests")]);
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let probe = monitor.state_probe();
    assert_eq!(probe.claim_steering().await, ["skip the tests"]);
    assert_eq!(
        steering_acks(&state),
        [(Vec::new(), false), (vec!["s-1".to_owned()], true)]
    );
    monitor.close().await.expect("close");
}

// With a checkpoint, a message is acknowledged only after the checkpoint
// that holds it is persisted. An acknowledgement Main did not confirm goes
// again with the next claim, and a restored checkpoint's ids are
// acknowledged by the replacement claim.
#[tokio::test(flavor = "current_thread")]
async fn steering_is_acknowledged_after_the_checkpoint_and_again_until_confirmed() {
    use crate::state::TurnSteering as _;
    let state = Arc::new(FakeState::default());
    serve_steering(&state, vec![steering_message("s-1", "skip the tests")]);
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let probe = monitor.state_probe();
    probe.bind_checkpoint();
    assert_eq!(probe.claim_steering().await, ["skip the tests"]);
    assert_eq!(steering_acks(&state), [(Vec::new(), false)]);
    assert_eq!(probe.checkpoint_ids(), ["s-1"]);

    // The acknowledgement after the persist is refused (not confirmed).
    *state.steering.lock().expect("steering") = Some(ClaimSteeringMessagesResponseV1 {
        messages: Vec::new(),
        rejection: Some(RuntimeErrorV1 {
            code: RuntimeErrorCodeV1::DependencyUnavailable as i32,
            retryable: true,
            ..RuntimeErrorV1::default()
        }),
    });
    probe.persisted(&["s-1".to_owned()]).await;
    // The next safe point sends it again, and Main confirms it.
    serve_steering(&state, Vec::new());
    assert_eq!(probe.claim_steering().await, Vec::<String>::new());
    // Confirmed: no third acknowledgement.
    assert_eq!(probe.claim_steering().await, Vec::<String>::new());
    assert_eq!(
        steering_acks(&state),
        [
            (Vec::new(), false),
            (vec!["s-1".to_owned()], true),
            (vec!["s-1".to_owned()], false),
            (Vec::new(), false),
        ]
    );
    monitor.close().await.expect("close");

    // A replacement claim restores a checkpoint that holds "s-9".
    let state = Arc::new(FakeState::default());
    serve_steering(&state, Vec::new());
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let probe = monitor.state_probe();
    probe.bind_checkpoint();
    probe.restored(&["s-9".to_owned()]);
    assert_eq!(probe.checkpoint_ids(), ["s-9"]);
    assert_eq!(probe.claim_steering().await, Vec::<String>::new());
    assert_eq!(steering_acks(&state), [(vec!["s-9".to_owned()], false)]);
    monitor.close().await.expect("close");
}

fn steering_monitor(state: &Arc<FakeState>) -> ClaimLeaseMonitor {
    ClaimLeaseMonitor::start(
        client(Arc::clone(state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    )
}

// An acknowledgement lost after the last checkpoint gets no later safe
// point: the turn sends it again before it settles, until Main confirms it.
#[tokio::test(flavor = "current_thread")]
async fn an_unconfirmed_acknowledgement_is_sent_again_when_the_turn_ends() {
    use crate::state::TurnSteering as _;
    let state = Arc::new(FakeState::default());
    serve_steering(&state, vec![steering_message("s-1", "skip the tests")]);
    let monitor = steering_monitor(&state);
    let probe = monitor.state_probe();
    probe.bind_checkpoint();
    assert_eq!(probe.claim_steering().await, ["skip the tests"]);
    // The last checkpoint persists; its acknowledgement is refused.
    state.steering_failures.store(1, Ordering::SeqCst);
    probe.persisted(&["s-1".to_owned()]).await;
    // At the end of the turn the first try fails too, the second is confirmed.
    state.steering_failures.store(1, Ordering::SeqCst);
    assert!(probe.flush_steering_acknowledgements().await);
    let s1 = vec!["s-1".to_owned()];
    assert_eq!(
        steering_acks(&state),
        [
            (Vec::new(), false),
            (s1.clone(), true),
            (s1.clone(), true),
            (s1, true),
        ]
    );
    // Nothing stays: a second flush sends nothing.
    assert!(probe.flush_steering_acknowledgements().await);
    assert_eq!(steer_calls(&state), 4);
    monitor.close().await.expect("close");
}

// The flush gives up after a fixed number of tries.
#[tokio::test(flavor = "current_thread")]
async fn the_end_of_turn_acknowledgement_gives_up_after_bounded_tries() {
    use crate::state::TurnSteering as _;
    let state = Arc::new(FakeState::default());
    serve_steering(&state, vec![steering_message("s-1", "skip the tests")]);
    let monitor = steering_monitor(&state);
    let probe = monitor.state_probe();
    probe.bind_checkpoint();
    assert_eq!(probe.claim_steering().await, ["skip the tests"]);
    state.steering_failures.store(usize::MAX, Ordering::SeqCst);
    probe.persisted(&["s-1".to_owned()]).await;
    let before = steer_calls(&state);
    assert!(!probe.flush_steering_acknowledgements().await);
    assert_eq!(
        steer_calls(&state) - before,
        usize::try_from(super::agent_lease::STEERING_ACK_FLUSH_ATTEMPTS).expect("attempts")
    );
    monitor.close().await.expect("close");
}

// Main gives again the rows that this epoch claimed and that are not
// acknowledged (a lost reply loses nothing). The turn gives the model only
// the ids that it does not hold yet: taken, persisted, acknowledged or
// restored ids are not injected again.
#[tokio::test(flavor = "current_thread")]
async fn a_claim_that_gives_a_held_id_again_does_not_inject_it_again() {
    use crate::state::TurnSteering as _;
    let state = Arc::new(FakeState::default());
    let monitor = steering_monitor(&state);
    let probe = monitor.state_probe();
    probe.bind_checkpoint();
    probe.restored(&["s-0".to_owned()]);
    serve_steering(
        &state,
        vec![
            steering_message("s-0", "restored"),
            steering_message("s-1", "skip the tests"),
        ],
    );
    assert_eq!(probe.claim_steering().await, ["skip the tests"]);
    // Taken, not persisted: given again, not injected again.
    serve_steering(
        &state,
        vec![
            steering_message("s-1", "skip the tests"),
            steering_message("s-2", "use main"),
        ],
    );
    assert_eq!(probe.claim_steering().await, ["use main"]);
    assert_eq!(probe.checkpoint_ids(), ["s-0", "s-1", "s-2"]);
    // Persisted and acknowledged: still not injected again.
    probe.persisted(&["s-1".to_owned(), "s-2".to_owned()]).await;
    serve_steering(&state, vec![steering_message("s-2", "use main")]);
    assert_eq!(probe.claim_steering().await, Vec::<String>::new());
    monitor.close().await.expect("close");

    // Without a checkpoint a held id is not acknowledged a second time.
    let state = Arc::new(FakeState::default());
    serve_steering(&state, vec![steering_message("s-1", "skip the tests")]);
    let monitor = steering_monitor(&state);
    let probe = monitor.state_probe();
    assert_eq!(probe.claim_steering().await, ["skip the tests"]);
    assert_eq!(probe.claim_steering().await, Vec::<String>::new());
    assert_eq!(
        steering_acks(&state),
        [
            (Vec::new(), false),
            (vec!["s-1".to_owned()], true),
            (Vec::new(), false),
        ]
    );
    monitor.close().await.expect("close");
}

#[tokio::test(flavor = "current_thread")]
async fn subagent_steering_is_isolated_from_root_and_siblings_and_flushes() {
    use crate::state::StateWriterLease as _;

    let state = Arc::new(FakeState::default());
    serve_steering(
        &state,
        vec![
            steering_message("root-1", "root directive"),
            steering_message_for_target("child-a-1", "focus on auth", "call-a"),
            steering_message_for_target("child-b-1", "focus on billing", "call-b"),
        ],
    );
    let monitor = steering_monitor(&state);
    let probe = monitor.state_probe();

    // Invalid or empty call IDs fail closed.
    assert!(probe.subagent_steering_source("").is_none());
    assert!(probe.subagent_steering_source("call with spaces").is_none());

    // Root claim ignores child-targeted rows.
    assert_eq!(probe.claim_steering().await, ["root directive"]);

    // Child A only sees call-a, Child B only sees call-b.
    let child_a = probe
        .subagent_steering_source("call-a")
        .expect("child-a steering");
    let child_b = probe
        .subagent_steering_source("call-b")
        .expect("child-b steering");
    child_a.bind_checkpoint();
    assert_eq!(
        probe.claim_subagent_steering("call-a").await,
        ["focus on auth"]
    );
    assert_eq!(
        probe.claim_subagent_steering("call-b").await,
        ["focus on billing"]
    );
    assert_eq!(child_a.checkpoint_ids(), ["child-a-1"]);
    assert_eq!(child_b.checkpoint_ids(), ["child-b-1"]);

    // Simulate checkpoint persistence of child-a with failed first ack, then flush.
    state.steering_failures.store(1, Ordering::SeqCst);
    child_a.persisted(&["child-a-1".to_owned()]).await;
    assert!(probe.flush_steering_acknowledgements().await);

    let acks_for_child_a: Vec<Vec<String>> = state
        .steering_requests
        .lock()
        .expect("requests")
        .iter()
        .filter(|req| req.target_call_id == "call-a" && req.acknowledge_only)
        .map(|req| req.acknowledged_steering_ids.clone())
        .collect();
    assert_eq!(acks_for_child_a.last(), Some(&vec!["child-a-1".to_owned()]));
    monitor.close().await.expect("close");
}

#[tokio::test(flavor = "current_thread")]
async fn subagent_steering_ledger_cap_admits_256_and_refuses_257th() {
    use crate::state::StateWriterLease as _;

    let state = Arc::new(FakeState::default());
    let monitor = steering_monitor(&state);
    let probe = monitor.state_probe();

    for index in 0..256 {
        let call_id = format!("call-{index}");
        assert!(
            probe.subagent_steering_source(&call_id).is_some(),
            "child {index} within MAX_STEERING_CHILD_LEDGERS must succeed"
        );
    }
    // Existing call ids remain reachable even at capacity.
    assert!(probe.subagent_steering_source("call-0").is_some());
    // The 257th distinct child call fails closed.
    assert!(probe.subagent_steering_source("call-256").is_none());
    monitor.close().await.expect("close");
}

// ADR-0044 decision 4: the probe mints a delegation assertion through the
// lease actor, under the claim's identity and fence, for the audience asked.
#[tokio::test(flavor = "current_thread")]
async fn state_probe_mints_a_delegation_assertion_under_the_claim() {
    use elitea_agent_runtime::remote_assertion::{
        DelegationAssertionError, DelegationAssertionSource as _, MintedAssertion,
    };
    let state = Arc::new(FakeState::default());
    *state.mint.lock().expect("mint") = Some(MintDelegationAssertionResponseV1 {
        disposition: DelegationAssertionDispositionV1::Issued as i32,
        assertion: "a.b.c".to_owned(),
        expires_at_unix_millis: NOW + 300_000,
        required: true,
        rejection: None,
    });
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    let probe = monitor.state_probe();
    assert_eq!(
        probe.mint("https://partner.example/mcp").await,
        Ok(MintedAssertion::Issued {
            token: "a.b.c".to_owned(),
            expires_at_unix_millis: NOW + 300_000,
        })
    );
    {
        let requests = state.mint_requests.lock().expect("mint requests");
        assert_eq!(requests.len(), 1);
        assert_eq!(requests[0].audience, "https://partner.example/mcp");
        assert!(requests[0].identity.is_some() && requests[0].fence.is_some());
    }

    // Main refuses (a dead execution, an audience not admitted): no assertion.
    *state.mint.lock().expect("mint") = Some(MintDelegationAssertionResponseV1 {
        rejection: Some(RuntimeErrorV1 {
            code: RuntimeErrorCodeV1::AuthorizationFailed as i32,
            retryable: false,
            ..RuntimeErrorV1::default()
        }),
        required: true,
        ..MintDelegationAssertionResponseV1::default()
    });
    assert_eq!(
        probe.mint("https://evil.example/mcp").await,
        Err(DelegationAssertionError::Unavailable)
    );
    // A malformed answer is no assertion either.
    *state.mint.lock().expect("mint") = Some(MintDelegationAssertionResponseV1 {
        disposition: DelegationAssertionDispositionV1::Issued as i32,
        ..MintDelegationAssertionResponseV1::default()
    });
    assert_eq!(
        probe.mint("https://partner.example/mcp").await,
        Err(DelegationAssertionError::Unavailable)
    );
    // Disabled passes through.
    *state.mint.lock().expect("mint") = Some(MintDelegationAssertionResponseV1 {
        disposition: DelegationAssertionDispositionV1::Disabled as i32,
        ..MintDelegationAssertionResponseV1::default()
    });
    assert_eq!(
        probe.mint("https://partner.example/mcp").await,
        Ok(MintedAssertion::Disabled)
    );
    // A Main without the RPC, then a closed monitor: no assertion.
    *state.mint.lock().expect("mint") = None;
    assert_eq!(
        probe.mint("https://partner.example/mcp").await,
        Err(DelegationAssertionError::Unavailable)
    );
    monitor.close().await.expect("close");
    assert_eq!(
        probe.mint("https://partner.example/mcp").await,
        Err(DelegationAssertionError::Unavailable)
    );
}

// ADR-0044 decision 4: a mint runs beside the lease actor. While Main has
// not answered it, the lease is still renewed on schedule.
#[tokio::test(flavor = "current_thread", start_paused = true)]
async fn a_pending_mint_never_stalls_lease_renewal() {
    use elitea_agent_runtime::remote_assertion::{DelegationAssertionSource as _, MintedAssertion};
    let state = Arc::new(FakeState::default());
    state.stall_mint.store(true, Ordering::SeqCst);
    *state.mint.lock().expect("mint") = Some(MintDelegationAssertionResponseV1 {
        disposition: DelegationAssertionDispositionV1::Disabled as i32,
        ..MintDelegationAssertionResponseV1::default()
    });
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        // Two renewals fit inside the client deadline (1 s), so the mint is
        // still pending, not timed out, when they happen.
        config(Duration::from_millis(100)),
    );
    let probe = monitor.state_probe();
    let pending = tokio::spawn(async move { probe.mint("https://partner.example/mcp").await });
    for _ in 0..4 {
        tokio::task::yield_now().await;
    }
    assert_eq!(*state.calls.lock().expect("calls"), ["mint"]);
    assert!(!pending.is_finished());

    for _ in 0..2 {
        tokio::time::advance(Duration::from_millis(100)).await;
        for _ in 0..4 {
            tokio::task::yield_now().await;
        }
    }
    assert_eq!(
        state.renew_requests.lock().expect("renew requests").len(),
        2,
        "the lease was not renewed while a mint was pending"
    );
    assert!(!pending.is_finished());

    state.mint_release.notify_one();
    assert_eq!(
        pending.await.expect("mint task"),
        Ok(MintedAssertion::Disabled)
    );
    monitor.close().await.expect("close");
}

/// Issue 3507: a client in egress proxy mode with a renewable route.
fn egress_proxy_client(
    state: Arc<FakeState>,
    registry: Arc<crate::protocol::egress::EgressRegistry>,
) -> Arc<AgentControlClient<FakeRpc>> {
    Arc::new(
        AgentControlClient::new(
            FakeRpc(state),
            ControlGrpcConfig {
                deadline: Duration::from_secs(1),
                workload_session_id: "session-1".to_owned(),
                producer_id: "producer-1".to_owned(),
            },
        )
        .expect("control client")
        .with_worker_egress_proxy(true)
        .with_egress_registry(registry),
    )
}

/// The run `test_lease_starting_execution` claims, with a bound route.
fn bound_run(
    registry: &crate::protocol::egress::EgressRegistry,
    renewable: bool,
    expires_at_unix_millis: i64,
) -> Arc<elitea_agent_runtime::egress::RunEgress> {
    let command = crate::protocol::elitea::runtime::v1::WorkerCommandV1 {
        execution_id: "execution-one".to_owned(),
        generation: 2,
        ..Default::default()
    };
    let run = registry.run_egress(&command);
    let route = elitea_agent_runtime::egress_proxy::EgressProxyRoute::new(
        "10.0.0.5:3128".parse().expect("address"),
        "ert1.first.sig".to_owned(),
    )
    .expect("route")
    .expiring_at(expires_at_unix_millis);
    run.bind_proxy(Some(Arc::new(if renewable {
        route.renewable()
    } else {
        route
    })));
    run
}

fn renewed_route(token: &str, expires_at_unix_millis: i64) -> RenewLeaseResponseV1 {
    RenewLeaseResponseV1 {
        workspace_wrap_up: false,
        egress_proxy: Some(crate::protocol::elitea::runtime::v1::WorkerEgressProxyV1 {
            proxy_url: "http://elitea-egress-proxy:3128".to_owned(),
            token: token.to_owned(),
            expires_at_unix_millis,
        }),
        lease_expires_at_unix_millis: NOW + 60_000,
        desired_state: DesiredExecutionStateV1::Running as i32,
        rejection: None,
    }
}

/// A run longer than its first token (a short TTL here: 30 s) keeps a
/// valid token across lease renewals: each renewal names the held token's
/// expiry, and the token Main re-issues is swapped into the bound route,
/// keeping the proxy address the claim resolved.
#[tokio::test(flavor = "current_thread")]
async fn lease_renewal_swaps_in_a_reissued_egress_proxy_token() {
    let state = Arc::new(FakeState::default());
    let registry = Arc::new(crate::protocol::egress::EgressRegistry::default());
    let run = bound_run(&registry, true, NOW + 30_000);
    *state.renew.lock().expect("renew") = renewed_route("ert1.second.sig", NOW + 90_000);
    let monitor = ClaimLeaseMonitor::start(
        egress_proxy_client(Arc::clone(&state), Arc::clone(&registry)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );

    monitor.check_now().await.expect("first renewal");
    let route = run.proxy_route().expect("bound");
    assert_eq!(route.expires_at_unix_millis(), Some(NOW + 90_000));
    assert_eq!(route.address(), "10.0.0.5:3128".parse().expect("address"));
    assert!(route.is_renewable());

    *state.renew.lock().expect("renew") = renewed_route("ert1.third.sig", NOW + 150_000);
    monitor.check_now().await.expect("second renewal");
    assert_eq!(
        run.proxy_route().expect("bound").expires_at_unix_millis(),
        Some(NOW + 150_000)
    );
    {
        let requests = state.renew_requests.lock().expect("renew requests");
        assert_eq!(
            requests[0].egress_proxy_expires_at_unix_millis,
            NOW + 30_000
        );
        assert_eq!(
            requests[1].egress_proxy_expires_at_unix_millis,
            NOW + 90_000
        );
    }
    monitor.close().await.expect("close");
}

/// A route Main did not say it renews (an older Main) names no expiry, so
/// the older Main never sees the field; a stopped run's token is not
/// swapped; a malformed token keeps the held one and the lease renews.
#[tokio::test(flavor = "current_thread")]
async fn lease_renewal_leaves_the_token_alone_when_it_must() {
    let state = Arc::new(FakeState::default());
    let registry = Arc::new(crate::protocol::egress::EgressRegistry::default());
    let run = bound_run(&registry, false, NOW + 30_000);
    let monitor = ClaimLeaseMonitor::start(
        egress_proxy_client(Arc::clone(&state), Arc::clone(&registry)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    monitor.check_now().await.expect("renewal");
    assert_eq!(
        state.renew_requests.lock().expect("renew requests")[0].egress_proxy_expires_at_unix_millis,
        0
    );
    monitor.close().await.expect("close");

    for (desired, token) in [
        (DesiredExecutionStateV1::Cancelled, "ert1.second.sig"),
        (DesiredExecutionStateV1::Running, "not a token"),
    ] {
        let state = Arc::new(FakeState::default());
        let registry = Arc::new(crate::protocol::egress::EgressRegistry::default());
        let run = bound_run(&registry, true, NOW + 30_000);
        let mut response = renewed_route(token, NOW + 90_000);
        response.desired_state = desired as i32;
        *state.renew.lock().expect("renew") = response;
        *state.observe.lock().expect("observe") = ObserveDesiredStateResponseV1 {
            workspace_wrap_up: false,
            desired_state: desired as i32,
            rejection: None,
        };
        let monitor = ClaimLeaseMonitor::start(
            egress_proxy_client(Arc::clone(&state), registry),
            test_lease_starting_execution(NOW + 60_000),
            Arc::new(|| NOW),
            config(Duration::from_secs(10)),
        );
        let _ = monitor.check_now().await;
        assert_eq!(
            run.proxy_route().expect("bound").expires_at_unix_millis(),
            Some(NOW + 30_000),
            "{desired:?}: the held token was replaced"
        );
        let _ = monitor.close().await;
    }
    drop(run);
}

/// A rolling upgrade: a newer Main replica took the claim (and said it
/// re-issues tokens), an older one gets the renewal and its strict codec
/// refuses field 16 as an unknown field. The worker renews once more
/// without it, so the lease holds.
#[tokio::test(flavor = "current_thread")]
async fn lease_renewal_falls_back_for_an_older_main_replica() {
    let state = Arc::new(FakeState::default());
    state.refuse_renewal_field_16.store(true, Ordering::SeqCst);
    let registry = Arc::new(crate::protocol::egress::EgressRegistry::default());
    let run = bound_run(&registry, true, NOW + 30_000);
    let monitor = ClaimLeaseMonitor::start(
        egress_proxy_client(Arc::clone(&state), Arc::clone(&registry)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );
    monitor.check_now().await.expect("renewed without field 16");
    {
        let requests = state.renew_requests.lock().expect("renew requests");
        assert_eq!(requests.len(), 2);
        assert_eq!(
            requests[0].egress_proxy_expires_at_unix_millis,
            NOW + 30_000
        );
        assert_eq!(requests[1].egress_proxy_expires_at_unix_millis, 0);
        assert_eq!(requests[0].idempotency_key, requests[1].idempotency_key);
    }
    assert_eq!(
        run.proxy_route().expect("bound").expires_at_unix_millis(),
        Some(NOW + 30_000)
    );
    monitor.close().await.expect("close");
}

#[tokio::test(flavor = "current_thread", start_paused = true)]
async fn a_short_hiccup_of_main_is_waited_out_inside_one_poll() {
    let state = Arc::new(FakeState::default());
    state.renew_failures.store(2, Ordering::SeqCst);
    state.observe_failures.store(1, Ordering::SeqCst);
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );

    monitor
        .check_now()
        .await
        .expect("the poll survives the hiccup");
    assert_eq!(
        *state.calls.lock().expect("calls"),
        ["renew", "renew", "renew", "observe", "observe"]
    );
    monitor.close().await.expect("the lease was never lost");
}

#[tokio::test(flavor = "current_thread", start_paused = true)]
async fn a_hiccup_is_not_waited_out_past_the_state_write_margin() {
    let state = Arc::new(FakeState::default());
    state.renew_failures.store(1, Ordering::SeqCst);
    // Five seconds left on a ten second margin: there is no time to wait.
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 5_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );

    let error = monitor.check_now().await.expect_err("no time left to wait");
    assert_eq!(error.code(), ClaimLeaseErrorCode::Control);
    assert_eq!(*state.calls.lock().expect("calls"), ["renew"]);
    assert!(matches!(
        monitor.close().await,
        Err(ClaimLeaseError::Control(_))
    ));
}

#[tokio::test(flavor = "current_thread", start_paused = true)]
async fn the_waits_between_tries_double_up_to_the_cap() {
    use super::agent_lease::FIXED_JITTER;
    // The top of the jitter range, so each wait is its cap.
    FIXED_JITTER.set(Some(1023));
    let state = Arc::new(FakeState::default());
    state.renew_failures.store(6, Ordering::SeqCst);
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 60_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );

    monitor
        .check_now()
        .await
        .expect("the seventh try is answered");
    FIXED_JITTER.set(None);
    // The tries of this poll: six failures and the answer. (The periodic tick
    // that fell due meanwhile polls once more at once; it is not one of them.)
    let times: Vec<_> = state
        .renew_times
        .lock()
        .expect("renew times")
        .iter()
        .copied()
        .take(7)
        .collect();
    let gaps: Vec<Duration> = times.windows(2).map(|pair| pair[1] - pair[0]).collect();
    assert_eq!(
        gaps,
        [200, 400, 800, 1_600, 3_200, 5_000].map(Duration::from_millis)
    );
    monitor.close().await.expect("close");
}

#[tokio::test(flavor = "current_thread", start_paused = true)]
async fn a_call_that_hangs_is_cut_at_the_end_of_the_lease_less_the_margin() {
    let state = Arc::new(FakeState::default());
    state.stall_renew.store(true, Ordering::SeqCst);
    // The control deadline (the longest allowed, 5 min) is longer than the lease: only the lease bounds
    // the call. The wall clock follows the paused clock.
    let started = tokio::time::Instant::now();
    let clock = Arc::new(move || NOW + i64::try_from(started.elapsed().as_millis()).unwrap_or(0));
    let monitor = ClaimLeaseMonitor::start(
        client_with_deadline(Arc::clone(&state), Duration::from_mins(5)),
        test_lease_starting_execution(NOW + 60_000),
        clock,
        config(Duration::from_secs(10)),
    );

    let error = monitor.check_now().await.expect_err("the call hangs");
    assert_eq!(error.code(), ClaimLeaseErrorCode::Control);
    // 60 s of lease less the 10 s margin; the poll then ends, it is not tried
    // again with no time left.
    assert_eq!(started.elapsed(), Duration::from_secs(50));
    assert_eq!(*state.calls.lock().expect("calls"), ["renew"]);
}

#[tokio::test(flavor = "current_thread", start_paused = true)]
async fn the_read_of_the_desired_state_is_judged_by_the_renewed_expiry() {
    let state = Arc::new(FakeState::default());
    // The lease held before the poll has 5 s left (less than the margin); the
    // renewal grants 60 s. The read that follows may therefore be tried again.
    state.observe_failures.store(1, Ordering::SeqCst);
    let monitor = ClaimLeaseMonitor::start(
        client(Arc::clone(&state)),
        test_lease_starting_execution(NOW + 5_000),
        Arc::new(|| NOW),
        config(Duration::from_secs(10)),
    );

    monitor.check_now().await.expect("the read is tried again");
    assert_eq!(
        *state.calls.lock().expect("calls"),
        ["renew", "observe", "observe"]
    );
    monitor.close().await.expect("close");
}

#[test]
fn the_backoff_doubles_from_200_ms_to_a_5_s_cap_with_full_jitter() {
    use super::agent_lease::transient_backoff;
    let top = |attempt| transient_backoff(attempt, 1023);
    assert_eq!(top(0), Duration::from_millis(200));
    assert_eq!(top(1), Duration::from_millis(400));
    assert_eq!(top(2), Duration::from_millis(800));
    assert_eq!(top(4), Duration::from_millis(3_200));
    assert_eq!(top(5), Duration::from_secs(5));
    assert_eq!(top(u32::MAX), Duration::from_secs(5));
    for attempt in 0..8 {
        for sample in [0_u64, 1, 511, 512, 1023, 1024, u64::MAX] {
            let wait = transient_backoff(attempt, sample);
            assert!(wait >= Duration::from_millis(1), "never zero");
            assert!(wait <= top(attempt), "never above the cap");
        }
        assert!(
            transient_backoff(attempt, 0) < top(attempt),
            "the jitter spreads"
        );
    }
}
