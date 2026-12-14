//! Process-owned same-visit recovery. No `BeginExecution` or fresh invocation.

use super::agent_delivery::NodeRecoveryAgentDelivery;
use super::agent_invocation::{
    AgentAuthorizationJobCompletion, AgentAuthorizedLifecycleCompletion, AuthorizedAgentLifecycle,
};
use super::agent_lease::{ClaimLeaseMonitor, ClaimLeaseMonitorConfig, UnixMillisClock};
use super::agent_preparation::{
    AgentFailureTerminal, AgentInputMaterializer, AuthorizedAgentRun, input_binding_from_parts,
};
use super::output_delivery::{
    AgentTerminalRecoveryConfig, AgentTerminalReplay, PreparedAgentOutput,
    publish_agent_failure_terminal,
};
use crate::protocol::command::VerifiedAgentCommand;
use crate::protocol::control::{
    AgentControlClient, ClaimLeaseHandle, NodeRecoveryAckAuthorization,
    NodeRecoveryControlAuthority, NodeRecoveryJournalLease, NodeRecoveryLeaseError,
};
use crate::protocol::output::RuntimeFailureKind;
use crate::state::StateWriterLease as _;
use crate::transport::ControlRpc;
use crate::transport::command_bus::CommandDelivery;
use crate::transport::command_bus::{CommandRetirementClient, CommandRetirer};
use std::sync::Arc;
use tokio::sync::watch;
use tokio::task::JoinHandle;

const RECOVERY_LEASE_POLL_INTERVAL: std::time::Duration = std::time::Duration::from_millis(500);

pub(super) struct NodeRecoveryServices<R, RC, T, K, D, I> {
    pub control: Arc<AgentControlClient<R>>,
    pub retirer: Arc<CommandRetirer<RC>>,
    pub replay: Arc<T>,
    pub clock: Arc<K>,
    pub authorized: Arc<D>,
    pub input: Arc<I>,
    pub sandbox_stop: Option<Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>>,
    pub lease_config: ClaimLeaseMonitorConfig,
    pub terminal_config: AgentTerminalRecoveryConfig,
}
impl<R, RC, T, K, D, I> NodeRecoveryServices<R, RC, T, K, D, I>
where
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    T: AgentTerminalReplay + 'static,
    K: UnixMillisClock,
    D: AuthorizedAgentLifecycle,
    I: AgentInputMaterializer + 'static,
{
    /// Submitted unpolled with its capacity reservation to `InvocationSupervisor`.
    #[allow(
        clippy::manual_let_else,
        reason = "Keep explicit typed owner outcomes beside state checks."
    )]
    #[allow(
        clippy::single_match_else,
        reason = "Keep explicit typed owner outcomes beside state checks."
    )]
    #[allow(
        clippy::too_many_lines,
        reason = "Keep ordered authority checks and durable phases in one owner operation."
    )]
    pub(super) async fn run(
        self,
        recovery: NodeRecoveryAgentDelivery,
        output: PreparedAgentOutput,
        cursor_handoff: Option<super::agent_invocation::InProcessCursorHandoff>,
    ) -> AgentAuthorizationJobCompletion {
        let (delivery, verified, inspection) = recovery.into_parts();
        let kind = verified.kind();
        let (mut authority, handle, session) = inspection.into_recovery_supervision();
        if !authority.matches_command(&verified) {
            return retained(kind, "node_recovery.command_mismatch", false);
        }
        let mut guard =
            match RecoveryLeaseGuard::activate(self.control.clone(), handle, self.clock.clone())
                .await
            {
                Ok(RecoveryLeaseActivation::Active(guard)) => guard,
                Ok(RecoveryLeaseActivation::Cancelled { probe, handle }) => {
                    return Box::pin(self.settle_cancelled(
                        delivery,
                        verified,
                        authority,
                        probe,
                        *handle,
                        output,
                        cursor_handoff.as_ref(),
                    ))
                    .await;
                }
                Err(()) => return retained(kind, "node_recovery.lease_unavailable", true),
            };
        let prepare_probe = guard.probe.clone();
        let prepare = async {
            if self.clock.now_unix_millis() <= 0
                || self.clock.now_unix_millis() >= verified.command().deadline_unix_millis
            {
                return Err("node_recovery.deadline_expired");
            }
            let bytes = self
                .input
                .materialize_node_recovery(&authority)
                .await
                .map_err(|_| "node_recovery.input_unavailable")?;
            prepare_probe
                .ensure_current()
                .map_err(|_| "node_recovery.lease_lost")?;
            let (bundle, reference, entry) = authority.input_binding_parts();
            let binding = input_binding_from_parts(bundle, reference, entry)
                .map_err(|_| "node_recovery.input_invalid")?;
            let message = crate::agents::parse_agent_execution_input(bytes.as_bytes())
                .map_err(|_| "node_recovery.input_invalid")?;
            let (request, grant, orchestrator) =
                crate::agents::protocol::request_with_attachments_from(message, kind, binding)
                    .map_err(|_| "node_recovery.input_invalid")?;
            // The recovered run keeps the unattended grant and orchestrator config of its input.
            let command = crate::agents::session::AuthorizedNativeCommandBinding::from_verified(
                &verified, &request,
            )
            .map_err(|_| "node_recovery.command_invalid")?
            .with_unattended_grant(grant)
            .with_orchestrator_config(orchestrator.map(Arc::new));
            let visit = self
                .authorized
                .inspect_node_recovery(
                    &request,
                    &command,
                    session,
                    prepare_probe.clone(),
                    authority.receipt(),
                )
                .await
                .map_err(|_| "node_recovery.frontier_invalid")?;
            prepare_probe
                .ensure_current()
                .map_err(|_| "node_recovery.lease_lost")?;
            Ok::<_, &'static str>((request, visit))
        };
        let (request, mut visit) = match guard.run_phase(prepare).await {
            Ok(value) => value,
            Err(PhaseExit::Cancelled) => {
                let Some(handle) = guard.close().await else {
                    return retained(kind, "node_recovery.lease_lost", false);
                };
                return Box::pin(self.settle_cancelled(
                    delivery,
                    verified,
                    authority,
                    prepare_probe,
                    handle,
                    output,
                    cursor_handoff.as_ref(),
                ))
                .await;
            }
            Err(PhaseExit::Retained(code)) => {
                guard.close().await;
                return retained(kind, code, false);
            }
        };
        let (applied, ack, operator_request) = loop {
            if *guard.health.borrow() == RecoveryLeaseHealth::Cancelled
                || guard.probe.is_cancelled()
            {
                let Some(handle) = guard.close().await else {
                    return retained(kind, "node_recovery.lease_lost", false);
                };
                return Box::pin(self.settle_cancelled(
                    delivery,
                    verified,
                    authority,
                    prepare_probe,
                    handle,
                    output,
                    cursor_handoff.as_ref(),
                ))
                .await;
            }
            if self.clock.now_unix_millis() >= verified.command().deadline_unix_millis {
                guard.close().await;
                return retained(kind, "node_recovery.deadline_expired", false);
            }
            if guard.probe.ensure_current().is_err() {
                guard.close().await;
                return retained(kind, "node_recovery.lease_lost", false);
            }
            let now = match u64::try_from(self.clock.now_unix_millis()) {
                Ok(now) if now > 0 => now,
                _ => {
                    guard.close().await;
                    return retained(kind, "node_recovery.clock_invalid", false);
                }
            };
            let action = self.input.apply_node_recovery_action(
                &authority,
                &visit.journal,
                &visit.activation,
                visit.result_projection().0,
                visit.result_projection().1,
                now,
            );
            // ACK is authority-minting and stays owned until its bounded reply.
            let action_result = action.await.map_err(|_| "node_recovery.control_uncertain");
            if *guard.health.borrow() == RecoveryLeaseHealth::Cancelled
                || guard.probe.is_cancelled()
            {
                let Some(handle) = guard.close().await else {
                    return retained(kind, "node_recovery.lease_lost", false);
                };
                return Box::pin(self.settle_cancelled(
                    delivery,
                    verified,
                    authority,
                    prepare_probe,
                    handle,
                    output,
                    cursor_handoff.as_ref(),
                ))
                .await;
            }
            if guard.probe.ensure_current().is_err() {
                guard.close().await;
                return retained(kind, "node_recovery.lease_lost", false);
            }
            match action_result {
                Ok(Some((applied, ack, operator_request))) => {
                    if applied.continuation_receipt().is_some() {
                        if authority
                            .advance_no_effect_continuation(
                                &ack,
                                &applied,
                                operator_request,
                                &mut visit,
                            )
                            .await
                            .is_err()
                        {
                            guard.close().await;
                            return retained(kind, "node_recovery.continuation_denied", false);
                        }
                        // Main remains SUSPENDED. Wait for a separate operator Retry.
                    } else {
                        break (applied, ack, operator_request);
                    }
                }
                Ok(None) => {}
                Err(code) => {
                    if *guard.health.borrow() == RecoveryLeaseHealth::Cancelled
                        || guard.probe.is_cancelled()
                    {
                        let Some(handle) = guard.close().await else {
                            return retained(kind, "node_recovery.lease_lost", false);
                        };
                        return Box::pin(self.settle_cancelled(
                            delivery,
                            verified,
                            authority,
                            prepare_probe,
                            handle,
                            output,
                            cursor_handoff.as_ref(),
                        ))
                        .await;
                    }
                    guard.close().await;
                    return retained(kind, code, true);
                }
            }
            tokio::select! {
                () = tokio::time::sleep(RECOVERY_LEASE_POLL_INTERVAL) => {},
                _ = guard.health.changed() => {
                    let health = *guard.health.borrow_and_update();
                    match health {
                        RecoveryLeaseHealth::Active => {}
                        RecoveryLeaseHealth::Cancelled => {
                            let Some(handle) = guard.close().await else {
                                return retained(kind, "node_recovery.lease_lost", false);
                            };
                            return Box::pin(self.settle_cancelled(
                                delivery,
                                verified,
                                authority,
                                prepare_probe,
                                handle,
                                output,
                                cursor_handoff.as_ref(),
                            ))
                            .await;
                        }
                        RecoveryLeaseHealth::Lost => {
                            guard.close().await;
                            return retained(kind, "node_recovery.lease_lost", false);
                        }
                    }
                }
            }
        };
        let authorization = match authority
            .seal_resumption(ack, applied, operator_request, visit)
            .await
        {
            Ok(value) => value,
            Err(_) => {
                if *guard.health.borrow() == RecoveryLeaseHealth::Cancelled
                    || guard.probe.is_cancelled()
                {
                    guard.close().await;
                    // `authority` was moved into `seal_resumption`, so a late
                    // cancellation racing after resumption refusal retains once.
                    return retained(kind, "node_recovery.restore_denied", false);
                }
                guard.close().await;
                return retained(kind, "node_recovery.restore_denied", false);
            }
        };
        let Some(handle) = guard.close().await else {
            return retained(kind, "node_recovery.lease_lost", false);
        };
        // This normal lease probe is issued only after Main's exact ACK changed
        // the claim to RUNNING. The NODE_RECOVERY claim still cannot Begin/Invoke.
        let monitor = ClaimLeaseMonitor::start_output_recovery(
            self.control.clone(),
            handle,
            self.clock.clone(),
            self.lease_config,
        );
        match monitor.check_now().await {
            Ok(()) | Err(super::agent_lease::ClaimLeaseError::Cancelled(_)) => {}
            Err(_) => {
                let _ = monitor.close().await;
                return retained(kind, "node_recovery.resume_lease_lost", false);
            }
        }
        match authorization {
            NodeRecoveryAckAuthorization::Restore(authorization) => {
                let run = AuthorizedAgentRun::from_node_checkpoint(
                    delivery,
                    verified,
                    request,
                    output,
                    monitor,
                    authorization,
                    cursor_handoff.as_ref(),
                );
                let completion = self.authorized.run(run).await;
                if completion.execution_kind() != kind {
                    return retained(kind, "node_recovery.lifecycle_mismatch", false);
                }
                AgentAuthorizationJobCompletion::Authorized(completion)
            }
            NodeRecoveryAckAuthorization::Terminal(authorization) => {
                let output_authority = authorization.into_output_authority();
                let next_sequence_override =
                    resolved_sequence_override(cursor_handoff.as_ref(), &output_authority);
                AgentAuthorizationJobCompletion::Terminal(
                    publish_agent_failure_terminal(
                        self.control,
                        self.retirer.as_ref(),
                        self.replay.as_ref(),
                        AgentFailureTerminal {
                            delivery,
                            verified,
                            output_authority,
                            output,
                            lease: monitor,
                            proposed_failure: RuntimeFailureKind::PipelineCodeFailed,
                            next_sequence_override,
                        },
                        self.clock,
                        self.terminal_config,
                    )
                    .await,
                )
            }
        }
    }

    #[allow(clippy::too_many_arguments)]
    async fn settle_cancelled(
        self,
        delivery: CommandDelivery,
        verified: VerifiedAgentCommand,
        authority: NodeRecoveryControlAuthority,
        probe: Arc<NodeRecoveryJournalLease>,
        handle: ClaimLeaseHandle,
        output: PreparedAgentOutput,
        cursor_handoff: Option<&super::agent_invocation::InProcessCursorHandoff>,
    ) -> AgentAuthorizationJobCompletion {
        let kind = verified.kind();
        let Ok((output_authority, stop_authority)) =
            authority.into_cancelled_authorities(&verified, &probe)
        else {
            return retained(kind, "sandbox.stop_authority_invalid", false);
        };
        let next_sequence_override = resolved_sequence_override(cursor_handoff, &output_authority);
        if let Some(stop_delivery) = &self.sandbox_stop
            && !crate::sandbox::dispatch::BoundSandboxStop::new(
                stop_delivery.clone(),
                stop_authority,
            )
            .confirmed()
            .await
        {
            return retained(kind, "sandbox.stop_delivery_pending", true);
        }
        let monitor = ClaimLeaseMonitor::start_output_recovery(
            self.control.clone(),
            handle,
            self.clock.clone(),
            self.lease_config,
        );
        AgentAuthorizationJobCompletion::Terminal(
            publish_agent_failure_terminal(
                self.control,
                self.retirer.as_ref(),
                self.replay.as_ref(),
                AgentFailureTerminal {
                    delivery,
                    verified,
                    output_authority,
                    output,
                    lease: monitor,
                    proposed_failure: RuntimeFailureKind::Cancelled,
                    next_sequence_override,
                },
                self.clock,
                self.terminal_config,
            )
            .await,
        )
    }
}

fn resolved_sequence_override(
    handoff: Option<&super::agent_invocation::InProcessCursorHandoff>,
    output_authority: &crate::protocol::control::AgentExecutionOutputAuthority,
) -> Option<u64> {
    let handoff = handoff?;
    (handoff.claim_id == output_authority.claim_id()
        && handoff.next_sequence > output_authority.claim_handoff_watermark().saturating_add(1))
    .then_some(handoff.next_sequence)
}
fn retained(
    kind: crate::agents::AgentExecutionKind,
    code: &'static str,
    retryable: bool,
) -> AgentAuthorizationJobCompletion {
    AgentAuthorizationJobCompletion::Authorized(
        AgentAuthorizedLifecycleCompletion::recovery_required(kind, code, retryable),
    )
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum RecoveryLeaseHealth {
    Active,
    Cancelled,
    Lost,
}

enum RecoveryLeaseActivation {
    Active(RecoveryLeaseGuard),
    Cancelled {
        probe: Arc<NodeRecoveryJournalLease>,
        handle: Box<ClaimLeaseHandle>,
    },
}

enum PhaseExit {
    Cancelled,
    Retained(&'static str),
}

/// One owned actor renews a suspended claim. Drop revokes journal writes;
/// close also joins the actor and returns its exact last renewed handle.
struct RecoveryLeaseGuard {
    probe: Arc<NodeRecoveryJournalLease>,
    health: watch::Receiver<RecoveryLeaseHealth>,
    stop: watch::Sender<bool>,
    actor: Option<JoinHandle<Option<ClaimLeaseHandle>>>,
}
impl RecoveryLeaseGuard {
    async fn activate<R: ControlRpc + 'static, K: UnixMillisClock>(
        control: Arc<AgentControlClient<R>>,
        mut handle: ClaimLeaseHandle,
        clock: Arc<K>,
    ) -> Result<RecoveryLeaseActivation, ()> {
        let probe = Arc::new(NodeRecoveryJournalLease::new(&handle, clock));
        match probe.renew(control.as_ref(), &mut handle).await {
            Ok(()) => {}
            Err(NodeRecoveryLeaseError::Cancelled) => {
                return Ok(RecoveryLeaseActivation::Cancelled {
                    probe,
                    handle: Box::new(handle),
                });
            }
            Err(NodeRecoveryLeaseError::Lost(_)) => return Err(()),
        }
        let (health_tx, health) = watch::channel(RecoveryLeaseHealth::Active);
        let (stop, mut shutdown) = watch::channel(false);
        let actor_probe = probe.clone();
        let actor = tokio::spawn(async move {
            loop {
                tokio::select! {
                    biased;
                    _ = shutdown.changed() => { return Some(handle); },
                    () = tokio::time::sleep(RECOVERY_LEASE_POLL_INTERVAL) => {},
                }
                let renewed = tokio::select! {
                    biased;
                    _ = shutdown.changed() => { return Some(handle); },
                    result = actor_probe.renew(control.as_ref(), &mut handle) => result,
                };
                match renewed {
                    Ok(()) => {}
                    Err(NodeRecoveryLeaseError::Cancelled) => {
                        actor_probe.revoke();
                        let _ = health_tx.send(RecoveryLeaseHealth::Cancelled);
                        return Some(handle);
                    }
                    Err(NodeRecoveryLeaseError::Lost(_)) => {
                        actor_probe.revoke();
                        let _ = health_tx.send(RecoveryLeaseHealth::Lost);
                        return None;
                    }
                }
            }
        });
        Ok(RecoveryLeaseActivation::Active(Self {
            probe,
            health,
            stop,
            actor: Some(actor),
        }))
    }
    async fn run_phase<T>(
        &mut self,
        phase: impl std::future::Future<Output = Result<T, &'static str>>,
    ) -> Result<T, PhaseExit> {
        match *self.health.borrow() {
            RecoveryLeaseHealth::Cancelled => return Err(PhaseExit::Cancelled),
            RecoveryLeaseHealth::Lost => {
                return Err(PhaseExit::Retained("node_recovery.lease_lost"));
            }
            RecoveryLeaseHealth::Active => {}
        }
        if self.probe.ensure_current().is_err() {
            return Err(PhaseExit::Retained("node_recovery.lease_lost"));
        }
        tokio::select! {
            biased;
            _ = self.health.changed() => match *self.health.borrow_and_update() {
                RecoveryLeaseHealth::Cancelled => Err(PhaseExit::Cancelled),
                RecoveryLeaseHealth::Lost | RecoveryLeaseHealth::Active => {
                    Err(PhaseExit::Retained("node_recovery.lease_lost"))
                }
            },
            result = phase => {
                if *self.health.borrow() == RecoveryLeaseHealth::Cancelled || self.probe.is_cancelled() {
                    return Err(PhaseExit::Cancelled);
                }
                self.probe
                    .ensure_current()
                    .map_err(|_| PhaseExit::Retained("node_recovery.lease_lost"))?;
                result.map_err(PhaseExit::Retained)
            }
        }
    }
    async fn close(mut self) -> Option<ClaimLeaseHandle> {
        let _ = self.stop.send(true);
        let result = match self.actor.take() {
            Some(actor) => actor.await.ok().flatten(),
            None => None,
        };
        self.probe.revoke();
        result
    }
}
impl Drop for RecoveryLeaseGuard {
    fn drop(&mut self) {
        self.probe.revoke();
        let _ = self.stop.send(true);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::execution::agent_delivery::test_node_recovery_delivery;
    use crate::execution::agent_invocation::AgentAuthorizedLifecycleDisposition;
    use crate::execution::agent_preparation::AgentInputMaterializer;
    use crate::execution::output_delivery::{
        AgentOutputPreflight, AgentOutputPreflightOutcome, AgentTerminalRecoveryConfig,
        AgentTerminalReplay,
    };
    use crate::protocol::command::{
        SignedCommandAuthenticator, TestOnlyConformanceHmacAuthenticator,
        parse_and_verify_agent_command,
    };
    use crate::protocol::control::{AgentControlClient, NodeRecoveryInspection};
    use crate::protocol::elitea::runtime::v1::{
        AuthorizeInvocationRequestV1, AuthorizeInvocationResponseV1, BeginExecutionRequestV1,
        BeginExecutionResponseV1, ClaimCommandRequestV1, ClaimCommandResponseV1,
        ClaimDispositionV1, DesiredExecutionStateV1, ExecutionOutputFrameV1,
        ObserveDesiredStateRequestV1, ObserveDesiredStateResponseV1, PrepareSettlementRequestV1,
        PrepareSettlementResponseV1, RenewLeaseRequestV1, RenewLeaseResponseV1,
    };
    use crate::protocol::output::restored_terminal_failure_kind;
    use crate::spool::{SpoolLimits, SpoolMasterKey};
    use crate::transport::ControlGrpcConfig;
    use crate::transport::command_bus::{
        CommandRetirementClient, CommandRetirementClientError, CommandRetirementConfig,
        CommandRetirementRequest, CommandRetirer,
    };
    use crate::transport::input_content::{InputContentError, MaterializedInput};
    use crate::transport::output_grpc::{
        DurablyAckedTerminal, OutputGrpcConfig, OutputGrpcError, PreparedOutputSpool,
    };
    use prost::Message as _;
    use std::collections::VecDeque;
    use std::sync::Mutex;
    use std::time::Duration;

    fn hex_bytes(hex: &str) -> Vec<u8> {
        hex.trim()
            .as_bytes()
            .as_chunks::<2>()
            .0
            .iter()
            .map(|pair| {
                u8::from_str_radix(std::str::from_utf8(pair).expect("hex"), 16).expect("byte")
            })
            .collect()
    }

    fn vector(name: &str) -> Vec<u8> {
        let (_, hex) = include_str!("../../tests/fixtures/agent_control_vectors.txt")
            .lines()
            .filter_map(|line| line.split_once('='))
            .find(|(key, _)| *key == name)
            .expect("fixture");
        hex_bytes(hex)
    }

    struct TestControl {
        states: Mutex<VecDeque<DesiredExecutionStateV1>>,
        now: i64,
        trace: Arc<Mutex<Vec<&'static str>>>,
    }
    #[async_trait::async_trait]
    impl ControlRpc for TestControl {
        async fn claim_command(
            &self,
            _: tonic::Request<ClaimCommandRequestV1>,
        ) -> Result<tonic::Response<ClaimCommandResponseV1>, tonic::Status> {
            unimplemented!()
        }
        async fn begin_execution(
            &self,
            _: tonic::Request<BeginExecutionRequestV1>,
        ) -> Result<tonic::Response<BeginExecutionResponseV1>, tonic::Status> {
            unimplemented!()
        }
        async fn authorize_invocation(
            &self,
            _: tonic::Request<AuthorizeInvocationRequestV1>,
        ) -> Result<tonic::Response<AuthorizeInvocationResponseV1>, tonic::Status> {
            unimplemented!()
        }
        async fn renew_lease(
            &self,
            _: tonic::Request<RenewLeaseRequestV1>,
        ) -> Result<tonic::Response<RenewLeaseResponseV1>, tonic::Status> {
            self.trace.lock().expect("trace").push("renew");
            let state = self
                .states
                .lock()
                .expect("states")
                .pop_front()
                .unwrap_or(DesiredExecutionStateV1::Cancelled);
            Ok(tonic::Response::new(RenewLeaseResponseV1 {
                desired_state: state as i32,
                lease_expires_at_unix_millis: self.now + 30_000,
                workspace_wrap_up: false,
                egress_proxy: None,
                rejection: None,
            }))
        }
        async fn observe_desired_state(
            &self,
            _: tonic::Request<ObserveDesiredStateRequestV1>,
        ) -> Result<tonic::Response<ObserveDesiredStateResponseV1>, tonic::Status> {
            let state = self
                .states
                .lock()
                .expect("states")
                .pop_front()
                .unwrap_or(DesiredExecutionStateV1::Cancelled);
            Ok(tonic::Response::new(ObserveDesiredStateResponseV1 {
                workspace_wrap_up: false,
                desired_state: state as i32,
                rejection: None,
            }))
        }
        async fn prepare_settlement(
            &self,
            request: tonic::Request<PrepareSettlementRequestV1>,
        ) -> Result<tonic::Response<PrepareSettlementResponseV1>, tonic::Status> {
            self.trace.lock().expect("trace").push("settlement");
            let outcome = request
                .into_inner()
                .proposal
                .expect("proposal")
                .requested_outcome;
            Ok(tonic::Response::new(PrepareSettlementResponseV1 {
                settlement_receipt_id: "settle-nr-cancel".to_owned(),
                outcome,
                rejection: None,
            }))
        }
    }

    struct TestRetirer {
        trace: Arc<Mutex<Vec<&'static str>>>,
    }
    #[async_trait::async_trait]
    impl CommandRetirementClient for TestRetirer {
        async fn retire_delivery(
            &self,
            _: CommandRetirementRequest,
        ) -> Result<(), CommandRetirementClientError> {
            self.trace.lock().expect("trace").push("retire");
            Ok(())
        }
    }

    struct TestReplay {
        frames: Mutex<Vec<ExecutionOutputFrameV1>>,
    }
    #[async_trait::async_trait]
    impl AgentTerminalReplay for TestReplay {
        async fn replay_terminal(
            &self,
            mut spool: PreparedOutputSpool,
            verified: &VerifiedAgentCommand,
            expected: &ExecutionOutputFrameV1,
        ) -> Result<DurablyAckedTerminal, OutputGrpcError> {
            self.frames.lock().expect("frames").push(expected.clone());
            spool.reconcile_pending_through(expected.sequence)?;
            Ok(crate::transport::output_grpc::test_acknowledged_terminal(
                verified, expected,
            )?)
        }
    }

    struct TestInput {
        bytes: Vec<u8>,
    }
    #[async_trait::async_trait]
    impl AgentInputMaterializer for TestInput {
        async fn materialize(
            &self,
            _: &crate::protocol::control::LeaseMonitoredAgentExecution,
        ) -> Result<MaterializedInput, InputContentError> {
            unimplemented!()
        }
        async fn materialize_node_recovery(
            &self,
            _: &NodeRecoveryControlAuthority,
        ) -> Result<MaterializedInput, InputContentError> {
            Ok(MaterializedInput::for_test(self.bytes.clone()))
        }
        async fn apply_node_recovery_action(
            &self,
            _: &NodeRecoveryControlAuthority,
            _: &crate::agents::graph::node_recovery_runtime::NodeAttemptJournal,
            _: &crate::agents::graph::node_recovery_runtime::NodeAttemptActivation,
            _: &adk_rust::graph::NodeContext,
            _: Option<&dyn crate::agents::graph::node_recovery_runtime::NodeResultRecovery>,
            _: u64,
        ) -> Result<
            Option<(
                crate::agents::graph::node_recovery_runtime::AppliedNodeRecoveryAction,
                crate::transport::input_content::NodeRecoveryAckReply,
                crate::agents::graph::node_recovery::OperatorRetryRequest,
            )>,
            InputContentError,
        > {
            Ok(None)
        }
    }

    struct TestLifecycle;
    impl AuthorizedAgentLifecycle for TestLifecycle {
        fn inspect_node_recovery<'a>(
            &'a self,
            _: &'a crate::agents::AgentExecutionRequest,
            _: &'a crate::agents::session::AuthorizedNativeCommandBinding,
            _: crate::protocol::control::ClaimBoundSessionAuthority,
            lease: Arc<dyn crate::state::StateWriterLease>,
            _: &'a crate::agents::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
        ) -> std::pin::Pin<
            Box<
                dyn std::future::Future<
                        Output = Result<
                            crate::agents::node_recovery_checkpoint::OpenedNodeRecoveryVisit,
                            crate::agents::runtime::NativeAgentAssemblyError,
                        >,
                    > + Send
                    + 'a,
            >,
        > {
            Box::pin(async move {
                Ok(
                    crate::agents::node_recovery_checkpoint::OpenedNodeRecoveryVisit::for_test(
                        serde_json::from_slice(include_bytes!(
                            "../agents/graph/node_recovery_required_v1.fixture.json"
                        ))
                        .expect("receipt"),
                        lease,
                    ),
                )
            })
        }

        fn run(
            &self,
            _: AuthorizedAgentRun,
        ) -> super::super::agent_invocation::OwnedFuture<AgentAuthorizedLifecycleCompletion>
        {
            panic!("cancelled node recovery run must not enter authorized run")
        }
    }

    struct TestSandboxStop {
        complete: bool,
        trace: Arc<Mutex<Vec<&'static str>>>,
    }
    #[async_trait::async_trait]
    impl crate::sandbox::dispatch::SandboxStopDelivery for TestSandboxStop {
        async fn stop(
            &self,
            _: &crate::protocol::control::SandboxStopAuthority,
        ) -> Result<bool, crate::sandbox::dispatch::DispatchError> {
            self.trace.lock().expect("trace").push("sandbox_stop");
            Ok(self.complete)
        }
    }

    async fn build_parked_delivery_and_output(
        now: i64,
    ) -> (
        crate::execution::agent_delivery::NodeRecoveryAgentDelivery,
        PreparedAgentOutput,
        (String, String),
        tempfile::TempDir,
    ) {
        #[cfg(unix)]
        use std::os::unix::fs::PermissionsExt as _;

        let raw = vector("signed_command");
        let verified = parse_and_verify_agent_command(
            &raw,
            Some(&TestOnlyConformanceHmacAuthenticator as &dyn SignedCommandAuthenticator),
        )
        .expect("verified");
        let mut response =
            ClaimCommandResponseV1::decode(vector("accepted_claim").as_slice()).expect("claim");
        let receipt = response.receipt.as_mut().expect("receipt");
        let fence = receipt.fence.clone().expect("fence");
        receipt.disposition = ClaimDispositionV1::RecoverNodeVisit as i32;
        receipt.desired_state = DesiredExecutionStateV1::Suspended as i32;
        receipt.node_recovery_receipt_json =
            include_bytes!("../agents/graph/node_recovery_required_v1.fixture.json").to_vec();
        let inspection = NodeRecoveryInspection::parse(
            &verified,
            response,
            &fence.workload_session_id,
            &fence.producer_id,
            now,
        )
        .expect("inspection");
        let delivery = test_node_recovery_delivery(
            crate::transport::command_bus::test_agent_delivery(raw),
            verified,
            inspection,
        );
        let base = std::env::temp_dir()
            .canonicalize()
            .expect("canonical temp_dir");
        let temp = tempfile::tempdir_in(base).expect("tempdir");
        #[cfg(unix)]
        std::fs::set_permissions(temp.path(), std::fs::Permissions::from_mode(0o700))
            .expect("private spool root");
        let preflight = AgentOutputPreflight::new(
            temp.path().to_path_buf(),
            SpoolMasterKey::new([b'k'; 32]),
            SpoolLimits {
                max_frames: 1,
                max_encrypted_bytes: 65 * 1024,
                max_frame_bytes: 64 * 1024,
            },
            OutputGrpcConfig {
                max_queued_frames: 1,
                max_queued_bytes: 64 * 1024,
                max_frame_bytes: 64 * 1024,
                max_server_credit_frames: 1,
                max_server_credit_bytes: 64 * 1024,
                stream_deadline: Duration::from_secs(60),
                ack_timeout: Duration::from_secs(1),
                workload_session_id: fence.workload_session_id.clone(),
                producer_id: fence.producer_id.clone(),
            },
        );
        let mut fresh_claim =
            ClaimCommandResponseV1::decode(vector("accepted_claim").as_slice()).expect("claim");
        fresh_claim
            .receipt
            .as_mut()
            .expect("receipt")
            .lease_expires_at_unix_millis = now + 30_000;
        let accepted = crate::protocol::control::test_accepted_agent_claim(
            &parse_and_verify_agent_command(
                &vector("signed_command"),
                Some(&TestOnlyConformanceHmacAuthenticator as &dyn SignedCommandAuthenticator),
            )
            .expect("cmd"),
            fresh_claim,
            &fence.workload_session_id,
            &fence.producer_id,
            now,
        )
        .expect("accepted claim");
        let fresh_deliv = crate::execution::agent_delivery::test_fresh_agent_delivery(
            crate::transport::command_bus::test_agent_delivery(vector("signed_command")),
            parse_and_verify_agent_command(
                &vector("signed_command"),
                Some(&TestOnlyConformanceHmacAuthenticator as &dyn SignedCommandAuthenticator),
            )
            .expect("cmd"),
            accepted,
        );
        let AgentOutputPreflightOutcome::Empty(empty) =
            preflight.prepare(fresh_deliv).await.expect("empty")
        else {
            panic!("expected empty spool");
        };
        let (_, output) = empty.into_parts();
        (
            delivery,
            output,
            (fence.workload_session_id, fence.producer_id),
            temp,
        )
    }

    async fn run_parked_cancellation_case(sandbox_stop: Option<bool>) {
        let trace = Arc::new(Mutex::new(Vec::new()));
        let base_claim =
            ClaimCommandResponseV1::decode(vector("accepted_claim").as_slice()).expect("claim");
        let now = base_claim
            .receipt
            .as_ref()
            .expect("receipt")
            .lease_expires_at_unix_millis
            - 10_000;
        let (delivery, output, (workload_session_id, producer_id), _temp) =
            build_parked_delivery_and_output(now).await;
        let control = Arc::new(
            AgentControlClient::new(
                TestControl {
                    states: Mutex::new(VecDeque::from([
                        DesiredExecutionStateV1::Suspended,
                        DesiredExecutionStateV1::Suspended,
                        DesiredExecutionStateV1::Cancelled,
                    ])),
                    now,
                    trace: Arc::clone(&trace),
                },
                ControlGrpcConfig {
                    deadline: Duration::from_secs(1),
                    workload_session_id,
                    producer_id,
                },
            )
            .expect("control"),
        );
        let replay = Arc::new(TestReplay {
            frames: Mutex::new(Vec::new()),
        });
        let services = NodeRecoveryServices {
            control,
            retirer: Arc::new(
                CommandRetirer::new(
                    TestRetirer {
                        trace: Arc::clone(&trace),
                    },
                    CommandRetirementConfig {
                        stream: "ELITEA_RT_V1_AGENT".to_owned(),
                        consumer: "elitea-agent-worker-v1".to_owned(),
                    },
                )
                .expect("retirer"),
            ),
            replay: Arc::clone(&replay),
            clock: Arc::new(move || now),
            authorized: Arc::new(TestLifecycle),
            input: Arc::new(TestInput {
                bytes: hex_bytes(include_str!(
                    "../../tests/fixtures/agent_application_input.hex"
                )),
            }),
            sandbox_stop: sandbox_stop.map(|complete| {
                Arc::new(TestSandboxStop {
                    complete,
                    trace: Arc::clone(&trace),
                }) as Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>
            }),
            lease_config: ClaimLeaseMonitorConfig::new(Duration::from_millis(500)).expect("cfg"),
            terminal_config: AgentTerminalRecoveryConfig::new(1).expect("term cfg"),
        };
        let task = tokio::spawn(services.run(delivery, output, None));
        tokio::time::advance(Duration::from_millis(550)).await;
        let completion = task.await.expect("task");
        if sandbox_stop == Some(false) {
            let AgentAuthorizationJobCompletion::Authorized(comp) = completion else {
                panic!("pending sandbox stop must retain");
            };
            assert!(matches!(
                comp.disposition(),
                AgentAuthorizedLifecycleDisposition::RecoveryRequiredNoAck {
                    code: "sandbox.stop_delivery_pending",
                    retryable: true,
                }
            ));
            return;
        }
        let AgentAuthorizationJobCompletion::Terminal(Ok(_)) = completion else {
            panic!("expected immediate CANCELLED terminal settlement");
        };
        let frames = replay.frames.lock().expect("frames");
        assert_eq!(frames.len(), 1);
        assert_eq!(
            restored_terminal_failure_kind(&frames[0]).expect("failure kind"),
            RuntimeFailureKind::Cancelled
        );
        let observed = trace.lock().expect("trace");
        assert!(observed.contains(&"settlement"));
        assert!(observed.contains(&"retire"));
    }

    #[tokio::test(start_paused = true)]
    async fn parked_node_recovery_settles_cancelled_at_500ms_poll_without_nak() {
        run_parked_cancellation_case(None).await;
        run_parked_cancellation_case(Some(true)).await;
    }

    #[tokio::test(start_paused = true)]
    async fn parked_node_recovery_retains_when_sandbox_stop_is_pending() {
        run_parked_cancellation_case(Some(false)).await;
    }
}
