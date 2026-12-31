//! Supervisor-owned native ADK execution and durable output composition.
//!
//! This module is deliberately capability-disabled. It proves the single-owner
//! lifecycle shared by direct application/ad-hoc agents and stored pipelines
//! before production process bootstrap and capability registration are admitted.

#![allow(dead_code)] // Production capability registration remains fail-closed.

use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;

use chrono::{DateTime, Utc};
use elitea_agent_runtime::run_caps::RunCapsMeter;
use serde_json::{Map, Value};
use tracing::Instrument as _;

use super::agent_invocation::{
    AgentAuthorizedLifecycleCompletion, AgentAuthorizedLifecycleDisposition,
    AuthorizedAgentLifecycle, OwnedFuture,
};
use super::agent_lease::{ClaimLeaseError, ClaimLeaseStateProbe, UnixMillisClock};
use super::agent_preparation::{
    AgentNativeAssemblyOutcome, AssembledAuthorizedAgentRun, AuthorizedAgentRun,
    CursorBoundAuthorizedAgentRun, StartedAuthorizedAgentRun,
};
use super::output_delivery::{
    AgentProgressConnector, AgentProgressPublishError, AgentProgressPublishOutcome,
    AgentTerminalRecoveryConfig, AgentTerminalReplay, FreshAgentTerminalSelection,
};
use crate::agents::events::{
    AgentEventProjectionError, AgentEventProjectionErrorCode, AgentEventProjector,
    ProjectedAgentEventBatch,
};
use crate::agents::runtime::{
    NativeAgentAssembler, NativeAgentAssemblyCause, NativeAgentAssemblyError,
    NativeAgentAssemblyErrorCode, NativeAgentRun,
};
use crate::protocol::control::AgentControlClient;
use crate::protocol::elitea::runtime::v1::NodeEventV1;
use crate::protocol::node_event::encode_current_node_event_json;
use crate::protocol::output::{RuntimeFailureKind, model_failure};
use crate::transport::ControlRpc;
use crate::transport::command_bus::{CommandRetirementClient, CommandRetirer};

/// Capability-disabled concrete lifecycle shared by both native runtime modes.
pub(super) struct NativeAuthorizedAgentLifecycle<A, C, R, RC, K> {
    native_factory: Arc<A>,
    connector: C,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    max_output_sessions: usize,
    terminal_recovery: AgentTerminalRecoveryConfig,
}

impl<A, C, R, RC, K> NativeAuthorizedAgentLifecycle<A, C, R, RC, K> {
    #[allow(clippy::too_many_arguments)] // Explicit owners are safer than a service locator.
    pub(super) const fn new(
        native_factory: Arc<A>,
        connector: C,
        control: Arc<AgentControlClient<R>>,
        retirer: Arc<CommandRetirer<RC>>,
        clock: Arc<K>,
        max_output_sessions: usize,
        terminal_recovery: AgentTerminalRecoveryConfig,
    ) -> Self {
        Self {
            native_factory,
            connector,
            control,
            retirer,
            clock,
            max_output_sessions,
            terminal_recovery,
        }
    }
}

impl<A, C, R, RC, K> AuthorizedAgentLifecycle for NativeAuthorizedAgentLifecycle<A, C, R, RC, K>
where
    A: NativeAgentAssembler,
    C: AgentProgressConnector + AgentTerminalReplay + Clone + Send + Sync + 'static,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    fn inspect_checkpoint<'a>(
        &'a self,
        request: &'a crate::agents::AgentExecutionRequest,
        command: &'a crate::agents::session::AuthorizedNativeCommandBinding,
        session: crate::protocol::control::ClaimBoundSessionAuthority,
        lease: Arc<dyn crate::state::StateWriterLease>,
    ) -> std::pin::Pin<
        Box<
            dyn std::future::Future<
                    Output = Result<
                        crate::agents::session::ValidatedModelCheckpoint,
                        NativeAgentAssemblyError,
                    >,
                > + Send
                + 'a,
        >,
    > {
        Box::pin(
            self.native_factory
                .inspect_checkpoint(request, command, session, lease),
        )
    }

    fn inspect_node_recovery<'a>(
        &'a self,
        request: &'a crate::agents::AgentExecutionRequest,
        command: &'a crate::agents::session::AuthorizedNativeCommandBinding,
        session: crate::protocol::control::ClaimBoundSessionAuthority,
        lease: Arc<dyn crate::state::StateWriterLease>,
        receipt: &'a crate::agents::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    ) -> std::pin::Pin<
        Box<
            dyn std::future::Future<
                    Output = Result<
                        crate::agents::node_recovery_checkpoint::OpenedNodeRecoveryVisit,
                        NativeAgentAssemblyError,
                    >,
                > + Send
                + 'a,
        >,
    > {
        Box::pin(
            self.native_factory
                .inspect_node_recovery(request, command, session, lease, receipt),
        )
    }

    fn run(&self, run: AuthorizedAgentRun) -> OwnedFuture<AgentAuthorizedLifecycleCompletion> {
        let execution_kind = run.execution_kind();
        let native_factory = Arc::clone(&self.native_factory);
        let connector = self.connector.clone();
        let control = Arc::clone(&self.control);
        let retirer = Arc::clone(&self.retirer);
        let clock = Arc::clone(&self.clock);
        let max_output_sessions = self.max_output_sessions;
        let terminal_recovery = self.terminal_recovery;
        // ADR-0058 E3.14: the claim's security signal publisher. Its sink is
        // bound to the run's egress ledger before assembly, so the tool
        // policy assembly builds lends it to every tool call.
        let signals = signal_publisher_parts(&run);
        // A checkpoint or node-recovery attempt resumes another claim's run:
        // mark the possible step gap first (ADR-0042, #1499).
        if let Some((identity, fence)) = run.recovered_claim() {
            control.begin_recovered_run_steps(identity, fence, clock.now_unix_millis());
        }
        // Box the generated state machine before adding instrumentation. The
        // lifecycle deliberately crosses several ownership-heavy async phases;
        // keeping the poll frame behind this allocation prevents its stack size
        // from growing with every additional durable boundary.
        let span = tracing::info_span!(
            "agent.native_lifecycle",
            execution_kind = ?execution_kind,
            tenant_id = %run.trace_tenant_id(),
            resource_project_id = %run.trace_resource_project_id(),
            execution_id = %run.trace_execution_id(),
            // FU-299: what a user quotes to support is the execution id.
            support_ref = %run.trace_execution_id(),
            generation = run.trace_generation(),
            command_id = %run.trace_command_id(),
            outcome = tracing::field::Empty,
            error_code = tracing::field::Empty,
            retryable = tracing::field::Empty,
            terminal_sequence = tracing::field::Empty,
        );
        // ADR-0058 E8.9: the run's duration under the outcome class
        // finish_after_stream_owned notes.
        let operation: OwnedFuture<AgentAuthorizedLifecycleCompletion> =
            Box::pin(crate::metrics::time_run(Box::pin(
                execute_owned(
                    run,
                    native_factory,
                    connector,
                    control,
                    retirer,
                    clock,
                    max_output_sessions,
                    terminal_recovery,
                )
                .instrument(span.clone()),
            )));
        // ADR-0058 E8.21: the lifecycle span anchors the run's trace on the
        // tasks its agent stream moves work to (agents::driven).
        let operation: OwnedFuture<AgentAuthorizedLifecycleCompletion> = Box::pin(
            crate::agents::driven::with_trace_anchor(span.clone(), operation),
        );
        Box::pin(async move {
            let publisher = signals.map(|(egress, binding, sender)| {
                let publisher = super::signal_publisher::SignalPublisher::start(
                    binding,
                    sender,
                    super::signal_publisher::SignalPublisherConfig::default(),
                );
                egress.bind_signals(publisher.sink());
                publisher
            });
            // The whole run runs inside the claim's signal scope (ADR-0058
            // E3.2, E3.3): a control outside a tool call (the model facade,
            // the output contract, a tool confirmation gate, materialization)
            // reaches the same sink. Without a publisher it reports nothing.
            let completion = match publisher.as_ref() {
                Some(publisher) => {
                    elitea_agent_runtime::security_signals::scope(publisher.sink(), operation).await
                }
                None => operation.await,
            };
            // Drain at the terminal, bounded by the publisher's deadline, off
            // the run's path: the completion never waits for a signal.
            if let Some(publisher) = publisher {
                drop(tokio::spawn(publisher.finish()));
            }
            match completion.disposition() {
                AgentAuthorizedLifecycleDisposition::ExecutedSettledAcked { sequence, .. } => {
                    span.record("outcome", "executed_settled_acked");
                    span.record("terminal_sequence", sequence);
                }
                AgentAuthorizedLifecycleDisposition::RecoveryRequiredNoAck { code, retryable } => {
                    span.record("outcome", "recovery_required_no_ack");
                    span.record("error_code", code);
                    span.record("retryable", retryable);
                }
                AgentAuthorizedLifecycleDisposition::NodeRecoverySuspended { .. } => {
                    span.record("outcome", "node_recovery_suspended");
                }
            }
            completion
        })
    }
}

/// What the run's security signal publisher needs (ADR-0058 E3.14): the
/// run's egress ledger, the claim binding and the process's sender. `None`
/// when the process installed no sender, or the claim cannot bind a frame:
/// the run then reports no signal, and runs all the same.
fn signal_publisher_parts(
    run: &AuthorizedAgentRun,
) -> Option<(
    Arc<elitea_agent_runtime::egress::RunEgress>,
    super::signal_publisher::SignalFrameBinding,
    Arc<dyn super::signal_publisher::SignalFrameSender>,
)> {
    let sender = super::signal_publisher::installed_sender()?;
    let (command, identity, fence) = run.signal_claim();
    let Ok(binding) =
        super::signal_publisher::SignalFrameBinding::new(identity.clone(), fence.clone())
    else {
        // Data-free: the claim's identity and fence stay out of the log.
        tracing::warn!(
            event = "security_signal_binding_refused",
            "the run's claim could not bind a security signal frame; this run sends no signals"
        );
        return None;
    };
    Some((
        crate::protocol::egress::run_egress(command),
        binding,
        sender,
    ))
}

/// The owners one lifecycle run hands to its phases.
struct LifecycleOwners<A, C, R, RC, K> {
    native_factory: Arc<A>,
    connector: C,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    max_output_sessions: usize,
    terminal_recovery: AgentTerminalRecoveryConfig,
}

/// The pre-start phase's result for a connector and an assembler.
type PreStart<C, A> = Phase<StartedAuthorizedAgentRun<C, <A as NativeAgentAssembler>::Completion>>;

/// What a lifecycle phase hands on: the run's finished completion, or the
/// state the next phase starts from.
enum Phase<T> {
    Done(AgentAuthorizedLifecycleCompletion),
    Next(T),
}

// Assembly and the start event take their large construction temporaries in
// this frame, which is gone before the stream phase starts; the caller keeps
// only the started run, so the deepest chain stays within a 2 MiB stack.
#[allow(clippy::too_many_lines)]
// Keeping the state transitions linear makes the authority handoff auditable.
async fn execute_pre_start<A, C, R, RC, K>(
    run: AuthorizedAgentRun,
    owners: LifecycleOwners<A, C, R, RC, K>,
) -> PreStart<C, A>
where
    A: NativeAgentAssembler,
    C: AgentProgressConnector + AgentTerminalReplay + Send + Sync + 'static,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    let LifecycleOwners {
        native_factory,
        connector,
        control,
        retirer,
        clock,
        max_output_sessions,
        terminal_recovery,
    } = owners;
    tracing::info!(event = "agent_native_lifecycle_started");
    let mut run = match run.bind_progress_publisher(connector, max_output_sessions) {
        Ok(run) => {
            tracing::info!(event = "agent_progress_publisher_bound");
            run
        }
        Err(failure) => {
            let (run, _connector, error) = failure.into_parts();
            return Phase::Done(Box::pin(run.close_no_ack(error.code(), error.retryable())).await);
        }
    };

    if run
        .bind_sandbox_stop(native_factory.sandbox_stop_delivery())
        .is_err()
    {
        return Phase::Done(
            Box::pin(run.close_no_ack("sandbox.stop_authority_invalid", false)).await,
        );
    }

    match pre_start_boundary(&run, clock.as_ref()) {
        LifecycleBoundary::Continue => {}
        LifecycleBoundary::Terminal(failure) => {
            return Phase::Done(
                Box::pin(finalize(
                    run,
                    failure,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await,
            );
        }
        LifecycleBoundary::RecoveryRequired { code, retryable } => {
            return Phase::Done(Box::pin(run.close_no_ack(code, retryable)).await);
        }
    }

    tracing::info!(event = "agent_native_assembly_started");
    let mut native_assembly = match Box::pin(run.assemble_native(native_factory.as_ref())).await {
        AgentNativeAssemblyOutcome::Assembled(native_assembly) => {
            tracing::info!(event = "agent_native_assembly_completed");
            *native_assembly
        }
        AgentNativeAssemblyOutcome::Failed { run, error } => {
            let mut run = *run;
            let failure = assembly_failure(&error);
            // #4245: the terminal names the node or variable and the reason.
            if let Some(detail) = error.author_detail() {
                crate::protocol::pipeline_detail::note(run.trace_execution_id(), detail);
            }
            // #2218: a pipeline node that runs a saved pipeline its caller may
            // not delegate to has no tool result to carry the refusal, so the
            // person gets the same delegation notice before the terminal
            // failure. A notice that cannot be published never replaces the
            // failure: the run still settles as the authorization failure.
            if let Some(notice) = error.delegation_notice() {
                Box::pin(publish_assembly_delegation_notice(
                    &mut run,
                    notice,
                    clock.as_ref(),
                ))
                .await;
            }
            // #982: a remote MCP server that answers the assembly dial with a
            // `401` is not an anonymous runtime failure. The sanitized
            // requirement names the connection, so the turn ANSWERS with that
            // notice instead of ending as "The runtime operation failed." —
            // which, with several MCP connections attached, told the person
            // nothing they could act on. Any problem publishing it falls back
            // to the ordinary failure terminal below: a notice is an
            // improvement on the refusal, never a replacement for settling.
            if let Some(requirement) = error.authorization()
                && Box::pin(publish_assembly_authorization_notice(
                    &mut run,
                    requirement,
                    clock.as_ref(),
                ))
                .await
                .unwrap_or(false)
            {
                tracing::info!(
                    event = "agent_native_assembly_authorization_required",
                    error_code = error.code().as_str(),
                    "native agent requires connection authorization; user notice published"
                );
                return Phase::Done(
                    finish_after_stream(
                        run,
                        None,
                        FreshAgentTerminalSelection::Completed,
                        control,
                        retirer,
                        clock,
                        terminal_recovery,
                    )
                    .await,
                );
            }
            tracing::error!(
                event = "agent_native_assembly_failed",
                error_code = error.code().as_str(),
                cause_code = error.cause().map(NativeAgentAssemblyCause::code),
                cause_detail = error.cause().and_then(NativeAgentAssemblyCause::detail),
                failure_reason = %error,
                "native agent assembly failed; execution cannot start"
            );
            return Phase::Done(
                Box::pin(finalize(
                    run,
                    failure,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await,
            );
        }
        AgentNativeAssemblyOutcome::Lease {
            run,
            error: ClaimLeaseError::Cancelled(_),
        } => {
            let run = *run;
            return Phase::Done(
                Box::pin(finalize(
                    run,
                    RuntimeFailureKind::Cancelled,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await,
            );
        }
        AgentNativeAssemblyOutcome::Lease { run, error } => {
            let run = *run;
            return Phase::Done(
                Box::pin(run.close_no_ack(error.code().as_str(), error.retryable())).await,
            );
        }
    };

    tracing::info!(event = "agent_start_event_projection_started");
    let start_time = match sampled_time(clock.as_ref()) {
        Ok((_, time)) => time,
        Err(code) => {
            return Phase::Done(native_assembly.into_run().close_no_ack(code, false).await);
        }
    };
    let start_batch = match native_assembly.project_start(start_time) {
        Ok(batch) => batch,
        Err(error) => {
            let run = native_assembly.into_run();
            let failure = projection_failure(&error);
            tracing::warn!(
                error_code = error.code().as_str(),
                "native agent start-event projection failed"
            );
            return Phase::Done(
                Box::pin(finalize(
                    run,
                    failure,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await,
            );
        }
    };
    tracing::info!(event = "agent_start_event_publication_started");
    match Box::pin(publish_assembled_batch(
        &mut native_assembly,
        start_batch,
        clock.as_ref(),
    ))
    .await
    {
        BatchPublication::Acknowledged => {
            tracing::info!(event = "agent_start_event_published");
        }
        BatchPublication::Rejected => {
            let run = native_assembly.into_run();
            return Phase::Done(
                Box::pin(finalize(
                    run,
                    RuntimeFailureKind::Cancelled,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await,
            );
        }
        BatchPublication::RecoveryRequired { code, retryable } => {
            return Phase::Done(
                Box::pin(native_assembly.into_run().close_no_ack(code, retryable)).await,
            );
        }
    }

    if let Err(error) = native_assembly.ensure_lease_running() {
        let run = native_assembly.into_run();
        return Phase::Done(
            Box::pin(finish_lease_boundary(
                run,
                error,
                control,
                retirer,
                clock,
                terminal_recovery,
            ))
            .await,
        );
    }
    match deadline_reached_assembled(&native_assembly, clock.as_ref()) {
        Ok(false) => {}
        Ok(true) => {
            let run = native_assembly.into_run();
            return Phase::Done(
                Box::pin(finalize(
                    run,
                    RuntimeFailureKind::DeadlineExceeded,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await,
            );
        }
        Err(code) => {
            return Phase::Done(native_assembly.into_run().close_no_ack(code, false).await);
        }
    }

    tracing::info!(event = "agent_runner_start_started");
    let started = match native_assembly.start() {
        Ok(started) => {
            tracing::info!(event = "agent_runner_started");
            started
        }
        Err(failure) => {
            let (run, error) = (*failure).into_parts();
            tracing::error!(
                execution_id = %run.trace_execution_id(),
                support_ref = %run.trace_execution_id(),
                generation = run.trace_generation(),
                cause_message = error.failure_message(),
                error_code = error.code().as_str(),
                upstream_error_code = error.upstream_code(),
                failure_reason = model_failure(error.upstream_code()).safe_message(),
                failure_diagnostic = %error.diagnostic_detail(),
                "native agent runtime failed to start"
            );
            return Phase::Done(
                Box::pin(finalize(
                    run,
                    model_failure(error.upstream_code()),
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await,
            );
        }
    };
    Phase::Next(started)
}

// Construct the pre-start phase outside the caller's poll frame (the factory
// pattern of `execute_started`).
#[inline(never)]
fn pre_start_boxed<A, C, R, RC, K>(
    run: AuthorizedAgentRun,
    owners: LifecycleOwners<A, C, R, RC, K>,
) -> std::pin::Pin<Box<impl std::future::Future<Output = PreStart<C, A>>>>
where
    A: NativeAgentAssembler,
    C: AgentProgressConnector + AgentTerminalReplay + Send + Sync + 'static,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    Box::pin(execute_pre_start(run, owners))
}

#[allow(clippy::too_many_arguments)] // Original owner list of the lifecycle entry point.
async fn execute_owned<A, C, R, RC, K>(
    run: AuthorizedAgentRun,
    native_factory: Arc<A>,
    connector: C,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    max_output_sessions: usize,
    terminal_recovery: AgentTerminalRecoveryConfig,
) -> AgentAuthorizedLifecycleCompletion
where
    A: NativeAgentAssembler,
    C: AgentProgressConnector + AgentTerminalReplay + Send + Sync + 'static,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    let started = match pre_start_boxed(
        run,
        LifecycleOwners {
            native_factory,
            connector,
            control: Arc::clone(&control),
            retirer: Arc::clone(&retirer),
            clock: Arc::clone(&clock),
            max_output_sessions,
            terminal_recovery,
        },
    )
    .await
    {
        Phase::Done(completion) => return completion,
        Phase::Next(started) => started,
    };
    execute_started(started, control, retirer, clock, terminal_recovery).await
}

/// Own the post-start stream and terminal phases in a separate boxed future.
///
/// The authorized pre-start path already owns several large generic futures.
/// Keeping the live ADK stream phase out of that poll frame prevents each new
/// durable pause boundary from increasing the executor thread's stack demand.
// Construct the next phase outside the current poll frame. Boxing an async
// state machine in its caller still reserves its construction temporaries there.
#[inline(never)]
fn execute_started<C, S, R, RC, K>(
    started: StartedAuthorizedAgentRun<C, S>,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    terminal_recovery: AgentTerminalRecoveryConfig,
) -> std::pin::Pin<Box<impl std::future::Future<Output = AgentAuthorizedLifecycleCompletion>>>
where
    C: AgentProgressConnector + AgentTerminalReplay,
    S: crate::agents::runtime::NativeAgentCompletionSelector,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    Box::pin(execute_started_owned(
        started,
        control,
        retirer,
        clock,
        terminal_recovery,
    ))
}

#[allow(clippy::too_many_lines)] // Keep pause ACK, terminal selection and retirement authority linear.
async fn execute_started_owned<C, S, R, RC, K>(
    started: StartedAuthorizedAgentRun<C, S>,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    terminal_recovery: AgentTerminalRecoveryConfig,
) -> AgentAuthorizedLifecycleCompletion
where
    C: AgentProgressConnector + AgentTerminalReplay,
    S: crate::agents::runtime::NativeAgentCompletionSelector,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    let run_caps = started.run_caps();
    let (mut run, mut native, mut projector, mut completion_selector) = started.into_parts();

    // ADR-0042 (#1499): this command's step records. The decisions a
    // continuation carries come first; the projector records the turn's
    // model, tool and output steps from here on.
    let steps = RunSteps::bind(&control, &run, clock.as_ref());
    projector.attach_run_steps(Arc::clone(&steps.recorder));

    // #1823: the cloud sub-agents' live lane, when this run binds them.
    let lane = control.ephemeral_agent_ledger(run.trace_execution_id(), run.trace_generation());
    let mut probe = run.lease_state_probe();
    let mut pauses = AgentPauseAccumulator::default();
    let wrap_up = completion_selector.wrap_up();
    let step_limit = completion_selector.step_limit_stop();
    tracing::info!(event = "agent_event_stream_started");
    let stream = Box::pin(drive_native_stream(
        &mut run,
        &mut native,
        &mut projector,
        &mut pauses,
        &mut probe,
        NativeStreamStops {
            wrap_up,
            step_limit: step_limit.clone(),
            lane: lane.clone(),
        },
        clock.as_ref(),
        &steps,
    ))
    .await;
    // #1823: the lane's last entries, and an end for each child the run's
    // end stopped, go out before the terminal while the claim is live. A
    // pause sends none after its cards (a client shows a lane of a settled
    // answer that never ended as stopped).
    let stream = match (stream, lane.as_deref()) {
        (outcome @ (NativeStreamOutcome::Eos | NativeStreamOutcome::Failure(_)), Some(ledger)) => {
            ledger.lane().close_running();
            match Box::pin(publish_lane(
                &mut run,
                &projector,
                ledger,
                &mut pauses,
                clock.as_ref(),
            ))
            .await
            {
                BatchPublication::RecoveryRequired { code, retryable } => {
                    NativeStreamOutcome::RecoveryRequired { code, retryable }
                }
                BatchPublication::Acknowledged | BatchPublication::Rejected => outcome,
            }
        }
        (outcome, _) => outcome,
    };
    tracing::info!(
        event = "agent_event_stream_completed",
        stream_disposition = stream_disposition(&stream),
    );
    // Client contract 1.27: no safe point comes after the last checkpoint,
    // so send the steering acknowledgements that Main did not confirm before
    // the turn settles. Else Main gives those messages to a new turn.
    if !matches!(stream, NativeStreamOutcome::FatalLease(_)) {
        probe.flush_steering_acknowledgements().await;
    }
    // A run that stops here without a terminal of its own ends what its
    // completion owns (the cloud browser session) while the claim is still
    // live, so the end reaches Main under it. A lost lease skips this: the
    // claim is gone, and the drop below is the backstop.
    if matches!(
        stream,
        NativeStreamOutcome::NodeRecoverySuspended | NativeStreamOutcome::RecoveryRequired { .. }
    ) {
        completion_selector.abandon().await;
    }
    // ADR-0045 decision 4: a run stopped at its step limit under an
    // unattended grant completes as STEP_LIMIT_REACHED.
    let mut successful_terminal = if step_limit.as_ref().is_some_and(|stop| stop.reached()) {
        FreshAgentTerminalSelection::StepLimitReached
    } else {
        FreshAgentTerminalSelection::Completed
    };
    let mut failure = match stream {
        NativeStreamOutcome::Eos => None,
        NativeStreamOutcome::NodeRecoverySuspended => {
            if run.is_governed() {
                return Box::pin(park_governed_node_recovery_suspended(
                    run,
                    probe,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await;
            }
            return Box::pin(run.close_node_recovery_suspended()).await;
        }
        // A static tool pause ends the turn as a completed result, a pause card as a
        // paused one. One model step that stops on both (a static-pausing pipeline tool
        // and a sensitive tool in the same batch) has no single terminal Main can store
        // and continue (Main refuses the mix), so the turn ends with the registered
        // unsupported-capability failure: settled, acknowledged and readable, never a
        // half-published pause.
        NativeStreamOutcome::Paused if projector.has_static_tool_pause() => {
            Some(RuntimeFailureKind::UnsupportedCapability)
        }
        NativeStreamOutcome::Paused => {
            let mut pause = match pauses.finish() {
                Ok(pause) => pause,
                Err(error) => {
                    return Box::pin(run.close_no_ack(error.code(), false)).await;
                }
            };
            // A run that waits for an external condition hands its counters
            // to the `condition_resume` that continues it (ADR-0045
            // Amendment 1, A1.2).
            if let Err(error) = with_run_caps_used(&mut pause.event, &run_caps) {
                return Box::pin(run.close_no_ack(error.code(), false)).await;
            }
            let occurred_at_unix_millis = clock.now_unix_millis();
            if occurred_at_unix_millis <= 0 {
                return Box::pin(run.close_no_ack("agent_lifecycle.invalid_clock", false)).await;
            }
            for step in super::run_step_events::approval_request_steps(
                &pause.event,
                &steps.command_id,
                occurred_at_unix_millis,
            ) {
                steps.recorder.record(step);
            }
            // ADR-0034 decision 7: a cloud-executor turn publishes its work
            // so far before the pause is reported; a failed publish fails the
            // turn instead of pausing it.
            if let Err(error) = completion_selector.paused().await {
                tracing::warn!(
                    error_code = error.code().as_str(),
                    "the paused turn's workspace could not be published"
                );
                Some(assembly_failure(&error))
            } else {
                successful_terminal = pause.selection;
                match Box::pin(run.publish_result_event(pause.event, occurred_at_unix_millis)).await
                {
                    Ok(
                        AgentProgressPublishOutcome::Acknowledged { .. }
                        | AgentProgressPublishOutcome::Held,
                    ) => None,
                    Ok(AgentProgressPublishOutcome::Rejected { .. }) => {
                        Some(RuntimeFailureKind::Cancelled)
                    }
                    Err(error) => {
                        return Box::pin(run.close_no_ack(error.code(), error.retryable())).await;
                    }
                }
            }
        }
        NativeStreamOutcome::Failure(failure) => {
            if failure == RuntimeFailureKind::OutputContinuationExhausted {
                let Some(occurred_at) =
                    chrono::DateTime::from_timestamp_millis(clock.now_unix_millis())
                else {
                    return Box::pin(run.close_no_ack("agent_lifecycle.invalid_clock", false))
                        .await;
                };
                let batch = match projector.preserve_incomplete_output(occurred_at) {
                    Ok(batch) => batch,
                    Err(error) => {
                        return Box::pin(run.close_no_ack(error.code().as_str(), false)).await;
                    }
                };
                match Box::pin(publish_batch(&mut run, batch, &mut pauses, clock.as_ref())).await {
                    BatchPublication::Acknowledged => {}
                    BatchPublication::Rejected => {
                        return Box::pin(
                            run.close_no_ack("agent_lifecycle.partial_rejected", false),
                        )
                        .await;
                    }
                    BatchPublication::RecoveryRequired { code, retryable } => {
                        return Box::pin(run.close_no_ack(code, retryable)).await;
                    }
                }
            }
            Some(failure)
        }
        NativeStreamOutcome::RecoveryRequired { code, retryable } => {
            return Box::pin(run.close_no_ack(code, retryable)).await;
        }
        NativeStreamOutcome::FatalLease(error) => {
            // The lease arm may have won while the agent stream was suspended
            // mid-write. Drop the run before joining the lease actor. A write
            // held inline rolls back here. A write in a driven pull is aborted
            // here and rolls back when the runtime next runs that task. Writer
            // fencing refuses any commit after the loss either way.
            drop(native);
            return Box::pin(run.close_no_ack(error.code().as_str(), error.retryable())).await;
        }
    };
    failure = cap_reached_terminal(failure, &run_caps);

    let completes = failure.is_none()
        && matches!(
            successful_terminal,
            FreshAgentTerminalSelection::Completed | FreshAgentTerminalSelection::StepLimitReached
        );
    if !completes {
        // A failure, a cap or a cancellation: end the browser session
        // before the claim is settled and released. A pause kept it, so
        // this is a no-op there.
        completion_selector.abandon().await;
    }
    if completes {
        tracing::info!(event = "agent_completion_selection_started");
        let (next_run, completion_result) = Box::pin(
            run.select_native_completion(completion_selector, projector.has_static_tool_pause()),
        )
        .await;
        run = next_run;
        let completion = match completion_result {
            Ok(Ok(completion)) => completion,
            Ok(Err(error)) => {
                tracing::warn!(
                    error_code = error.code().as_str(),
                    "native agent completion selection failed"
                );
                failure = Some(assembly_failure(&error));
                return finish_after_stream(
                    run,
                    failure,
                    FreshAgentTerminalSelection::Completed,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                )
                .await;
            }
            Err(ClaimLeaseError::Cancelled(_)) => {
                return Box::pin(finalize(
                    run,
                    RuntimeFailureKind::Cancelled,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await;
            }
            Err(error) => {
                return Box::pin(run.close_no_ack(error.code().as_str(), error.retryable())).await;
            }
        };
        tracing::info!(event = "agent_completion_selected");
        let finish_time = match sampled_time(clock.as_ref()) {
            Ok((_, time)) => time,
            Err(code) => return Box::pin(run.close_no_ack(code, false)).await,
        };
        let batch = match projector.finish_after_eos(completion, finish_time) {
            Ok(batch) => batch,
            Err(error) => {
                tracing::warn!(
                    error_code = error.code().as_str(),
                    "native agent completion projection failed"
                );
                failure = Some(projection_failure(&error));
                return finish_after_stream(
                    run,
                    failure,
                    FreshAgentTerminalSelection::Completed,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                )
                .await;
            }
        };
        match Box::pin(publish_batch(&mut run, batch, &mut pauses, clock.as_ref())).await {
            BatchPublication::Acknowledged => {}
            BatchPublication::Rejected => {
                failure = Some(RuntimeFailureKind::Cancelled);
            }
            BatchPublication::RecoveryRequired { code, retryable } => {
                return Box::pin(run.close_no_ack(code, retryable)).await;
            }
        }
    }

    finish_after_stream(
        run,
        failure,
        successful_terminal,
        control,
        retirer,
        clock,
        terminal_recovery,
    )
    .await
}

/// One run's step recorder and where it reports (ADR-0042, #1499).
struct RunSteps<R> {
    recorder: Arc<crate::protocol::run_steps::RunStepRecorder>,
    /// The command the steps belong to: the seed of replay-stable step ids.
    command_id: String,
    control: Arc<AgentControlClient<R>>,
}

impl<R: ControlRpc + 'static> RunSteps<R> {
    fn bind<C, K>(
        control: &Arc<AgentControlClient<R>>,
        run: &CursorBoundAuthorizedAgentRun<C>,
        clock: &K,
    ) -> Self
    where
        C: AgentProgressConnector,
        K: UnixMillisClock,
    {
        let recorder = control.run_steps(
            run.trace_execution_id(),
            run.trace_generation(),
            run.trace_command_id(),
        );
        let payload = run.step_payload();
        if super::run_step_events::is_continuation(payload) {
            recorder.mark_resumed();
        }
        let command_id = run.trace_command_id().to_owned();
        for step in super::run_step_events::approval_decision_steps(
            payload,
            &command_id,
            clock.now_unix_millis(),
        ) {
            recorder.record(step);
        }
        Self {
            recorder,
            command_id,
            control: Arc::clone(control),
        }
    }

    async fn flush_early(&self) {
        self.control.flush_run_steps_early(&self.recorder).await;
    }
}

enum NativeStreamOutcome {
    Eos,
    Paused,
    NodeRecoverySuspended,
    Failure(RuntimeFailureKind),
    RecoveryRequired { code: &'static str, retryable: bool },
    FatalLease(ClaimLeaseError),
}

const fn stream_disposition(outcome: &NativeStreamOutcome) -> &'static str {
    match outcome {
        NativeStreamOutcome::Eos => "eos",
        NativeStreamOutcome::Paused => "paused",
        NativeStreamOutcome::NodeRecoverySuspended => "node_recovery_suspended",
        NativeStreamOutcome::Failure(_) => "failed",
        NativeStreamOutcome::RecoveryRequired { .. } => "recovery_required",
        NativeStreamOutcome::FatalLease(_) => "lease_failed",
    }
}

#[allow(
    clippy::too_many_lines,
    reason = "Keep ordered authority checks and durable phases in one owner operation."
)]
#[allow(clippy::too_many_arguments)] // Each owner is borrowed for the stream's whole life.
async fn drive_native_stream<C, K, R>(
    run: &mut CursorBoundAuthorizedAgentRun<C>,
    native: &mut NativeAgentRun,
    projector: &mut AgentEventProjector,
    pauses: &mut AgentPauseAccumulator,
    probe: &mut ClaimLeaseStateProbe,
    stream_stops: NativeStreamStops,
    clock: &K,
    steps: &RunSteps<R>,
) -> NativeStreamOutcome
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
    R: ControlRpc + 'static,
{
    let NativeStreamStops {
        wrap_up,
        step_limit,
        lane,
    } = stream_stops;
    let mut failure = None;
    // ADR-0034 take back: the lease poll's `workspace_wrap_up` asks the turn
    // to wrap up; once no workspace tool call is in flight the run is
    // stopped cooperatively and ends as a completed turn (never a failure).
    let mut wrap_signal = probe.wrap_up_signal();
    let mut wrap_stopped = false;
    let mut wrap_signal_closed = false;
    loop {
        let wrap_requested = wrap_up.as_ref().is_some_and(|wrap| wrap.requested());
        let held_deadline = run.held_progress_deadline();
        tokio::select! {
            biased;
            lease = probe.wait_for_change() => {
                match lease {
                    Err(ClaimLeaseError::Cancelled(_)) => {
                        failure = Some(RuntimeFailureKind::Cancelled);
                        let _requested = native.request_stop();
                    }
                    Err(error) => {
                        let _requested = native.request_stop();
                        return NativeStreamOutcome::FatalLease(error);
                    }
                    Ok(()) => {}
                }
            }
            signalled = async { wrap_signal.wait_for(|requested| *requested).await.is_ok() },
                if wrap_up.is_some() && !wrap_requested && !wrap_signal_closed && failure.is_none() => {
                if !signalled {
                    // The monitor is gone: the lease arm reports it.
                    wrap_signal_closed = true;
                } else if let Some(wrap) = &wrap_up
                    && wrap.request()
                {
                    tracing::info!(
                        event = "workspace.wrap_up_requested",
                        execution_id = %run.trace_execution_id(),
                        "the thread is being taken back; the turn wraps up"
                    );
                }
            }
            () = async {
                if let Some(wrap) = &wrap_up {
                    wrap.idle().await;
                }
            }, if wrap_requested && !wrap_stopped && failure.is_none() => {
                wrap_stopped = true;
                if let Some(wrap) = &wrap_up {
                    wrap.mark_stopped();
                }
                let _requested = native.request_stop();
            }
            () = async {
                if let Some(deadline) = held_deadline {
                    tokio::time::sleep_until(deadline).await;
                }
            }, if held_deadline.is_some() && failure.is_none() => {
                // #4841: gathered text is due; it goes out in its place.
                match flush_held_text(run).await {
                    BatchPublication::Acknowledged => {}
                    BatchPublication::Rejected => {
                        failure = Some(RuntimeFailureKind::Cancelled);
                        let _requested = native.request_stop();
                    }
                    BatchPublication::RecoveryRequired { code, retryable } => {
                        let _requested = native.request_stop();
                        return NativeStreamOutcome::RecoveryRequired { code, retryable };
                    }
                }
            }
            () = async {
                if let Some(ledger) = &lane {
                    ledger.lane().notified().await;
                }
            }, if lane.is_some() && failure.is_none() => {
                // #1823: a child moved while the parent waits on it.
                if let Some(ledger) = lane.as_deref() {
                    match Box::pin(publish_lane(run, projector, ledger, pauses, clock)).await {
                        BatchPublication::Acknowledged => {}
                        BatchPublication::Rejected => {
                            failure = Some(RuntimeFailureKind::Cancelled);
                            let _requested = native.request_stop();
                        }
                        BatchPublication::RecoveryRequired { code, retryable } => {
                            let _requested = native.request_stop();
                            return NativeStreamOutcome::RecoveryRequired { code, retryable };
                        }
                    }
                }
            }
            event = native.next_event() => {
                let event = match event {
                    Ok(Some(event)) => event,
                    Ok(None) => {
                        if let Some(failure) = failure {
                            return NativeStreamOutcome::Failure(failure);
                        }
                        return if projector.is_node_recovery_paused() {
                            NativeStreamOutcome::NodeRecoverySuspended
                        } else if projector.is_paused() {
                            NativeStreamOutcome::Paused
                        } else if wrap_stopped {
                            close_wrapped_up_turn(run, projector, pauses, clock).await
                        } else {
                            NativeStreamOutcome::Eos
                        };
                    }
                    Err(_) if wrap_stopped && failure.is_none() => {
                        // The cooperative stop of a wrap-up: the turn ends
                        // as it stands, and completes.
                        return if projector.is_paused() {
                            NativeStreamOutcome::Paused
                        } else {
                            close_wrapped_up_turn(run, projector, pauses, clock).await
                        };
                    }
                    Err(error)
                        if failure.is_none()
                            && error.step_limit_reached()
                            && let Some(stop) = &step_limit =>
                    {
                        // ADR-0045 decision 4: the unattended grant continues
                        // at the step limit. The run ends with the text it
                        // has, as a completed turn at its step limit.
                        stop.mark();
                        tracing::info!(
                            event = "agent_step_limit_reached",
                            execution_id = %run.trace_execution_id(),
                            "the unattended run reached its step limit"
                        );
                        return if projector.is_paused() {
                            NativeStreamOutcome::Paused
                        } else {
                            close_step_limited_turn(run, projector, pauses, clock).await
                        };
                    }
                    Err(error) => {
                        // #982: a remote MCP server that answers the dial with
                        // a `401` is not an anonymous runtime failure. The MCP
                        // toolset is dialled LAZILY, so the challenge arrives
                        // HERE — assembly completed 51ms earlier — and the
                        // sanitized requirement names the connection, so the
                        // turn ANSWERS with that notice instead of ending as
                        // "The runtime operation failed.", which told a person
                        // with several connections attached nothing they could
                        // act on. Only when nothing else already failed: a
                        // challenge that arrives after a cancellation or a
                        // projection fault must not overwrite the real reason.
                        if failure.is_none()
                            && let Some(requirement) = error.delegated_authorization()
                        {
                            // #1823: the notice is the turn's result, and no
                            // progress may follow an acknowledged result, so
                            // the lane (and an end for each child still
                            // running) goes out first.
                            if let Some(ledger) = lane.as_deref() {
                                ledger.lane().close_running();
                                if let BatchPublication::RecoveryRequired { code, retryable } =
                                    Box::pin(publish_lane(run, projector, ledger, pauses, clock))
                                        .await
                                {
                                    return NativeStreamOutcome::RecoveryRequired {
                                        code,
                                        retryable,
                                    };
                                }
                            }
                            if publish_authorization_notice(run, projector, &requirement, clock)
                                .await
                            {
                                return NativeStreamOutcome::Eos;
                            }
                        }
                        tracing::error!(
                            execution_id = %run.trace_execution_id(),
                            support_ref = %run.trace_execution_id(),
                            generation = run.trace_generation(),
                            cause_message = error.failure_message(),
                            error = %error,
                            error_code = error.code().as_str(),
                            upstream_error_code = error.upstream_code(),
                            failure_reason = stream_failure(&error).safe_message(),
                            failure_diagnostic = %error.diagnostic_detail(),
                            "native agent event stream failed"
                        );
                        return NativeStreamOutcome::Failure(
                            failure.unwrap_or_else(|| stream_failure(&error)),
                        );
                    }
                };
                if failure.is_some() {
                    continue;
                }
                let batch = match projector.project(&event) {
                    Ok(batch) => batch,
                    Err(error) => {
                        tracing::error!(
                            error = %error,
                            error_code = error.code().as_str(),
                            failure_reason = projection_failure(&error).safe_message(),
                            "native agent event projection failed"
                        );
                        failure = Some(projection_failure(&error));
                        let _requested = native.request_stop();
                        continue;
                    }
                };
                let mut publication = Box::pin(publish_batch(run, batch, pauses, clock)).await;
                // #1823: what the sub-agents did meanwhile follows the event.
                if let (BatchPublication::Acknowledged, Some(ledger)) = (&publication, lane.as_deref()) {
                    publication = Box::pin(publish_lane(run, projector, ledger, pauses, clock)).await;
                }
                match publication {
                    BatchPublication::Acknowledged => {
                        // A full batch of step records goes out under the
                        // live claim now rather than waiting for settlement.
                        Box::pin(steps.flush_early()).await;
                        if projector.is_node_recovery_paused() {
                            let _requested=native.request_stop();
                            return NativeStreamOutcome::NodeRecoverySuspended;
                        }
                        if let Err(error) = probe.ensure_running() {
                            match error {
                                ClaimLeaseError::Cancelled(_) => {
                                    failure = Some(RuntimeFailureKind::Cancelled);
                                    let _requested = native.request_stop();
                                }
                                other => {
                                    let _requested = native.request_stop();
                                    return NativeStreamOutcome::FatalLease(other);
                                }
                            }
                        }
                    }
                    BatchPublication::Rejected => {
                        failure = Some(RuntimeFailureKind::Cancelled);
                        let _requested = native.request_stop();
                    }
                    BatchPublication::RecoveryRequired { code, retryable } => {
                        let _requested = native.request_stop();
                        return NativeStreamOutcome::RecoveryRequired { code, retryable };
                    }
                }
            }
        }
    }
}

/// A run stopped by a take-back wrap-up (ADR-0034): publish what the model
/// had produced as an incomplete step and stand the projector where a
/// completed turn would, so the turn COMPLETES (its work published, the
/// answer with the take-back note) instead of failing.
async fn close_wrapped_up_turn<C, K>(
    run: &mut CursorBoundAuthorizedAgentRun<C>,
    projector: &mut AgentEventProjector,
    pauses: &mut AgentPauseAccumulator,
    clock: &K,
) -> NativeStreamOutcome
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    let Some(occurred_at) = chrono::DateTime::from_timestamp_millis(clock.now_unix_millis()) else {
        return NativeStreamOutcome::RecoveryRequired {
            code: "agent_lifecycle.invalid_clock",
            retryable: false,
        };
    };
    let batch = match projector.close_for_wrap_up(occurred_at) {
        Ok(batch) => batch,
        Err(error) => return NativeStreamOutcome::Failure(projection_failure(&error)),
    };
    match Box::pin(publish_batch(run, batch, pauses, clock)).await {
        BatchPublication::Acknowledged => NativeStreamOutcome::Eos,
        BatchPublication::Rejected => NativeStreamOutcome::Failure(RuntimeFailureKind::Cancelled),
        BatchPublication::RecoveryRequired { code, retryable } => {
            NativeStreamOutcome::RecoveryRequired { code, retryable }
        }
    }
}

/// A run stopped at its step limit under an unattended grant (ADR-0045
/// decision 4): publish what the model had produced as an incomplete step
/// and stand the projector where a completed turn would, so the turn ends
/// as `STEP_LIMIT_REACHED` instead of failing.
async fn close_step_limited_turn<C, K>(
    run: &mut CursorBoundAuthorizedAgentRun<C>,
    projector: &mut AgentEventProjector,
    pauses: &mut AgentPauseAccumulator,
    clock: &K,
) -> NativeStreamOutcome
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    let Some(occurred_at) = chrono::DateTime::from_timestamp_millis(clock.now_unix_millis()) else {
        return NativeStreamOutcome::RecoveryRequired {
            code: "agent_lifecycle.invalid_clock",
            retryable: false,
        };
    };
    let batch = match projector.close_for_step_limit(occurred_at) {
        Ok(batch) => batch,
        Err(error) => return NativeStreamOutcome::Failure(projection_failure(&error)),
    };
    match Box::pin(publish_batch(run, batch, pauses, clock)).await {
        BatchPublication::Acknowledged => NativeStreamOutcome::Eos,
        BatchPublication::Rejected => NativeStreamOutcome::Failure(RuntimeFailureKind::Cancelled),
        BatchPublication::RecoveryRequired { code, retryable } => {
            NativeStreamOutcome::RecoveryRequired { code, retryable }
        }
    }
}

/// The cooperative stops of one run's event stream.
struct NativeStreamStops {
    /// The cloud turn's take-back wrap-up (ADR-0034).
    wrap_up: Option<Arc<crate::workspace_run::wrap_up::WrapUp>>,
    /// The step-limit stop of an unattended run (ADR-0045).
    step_limit: Option<Arc<crate::agents::unattended::StepLimitStop>>,
    /// The run's sub-agent ledger, whose lane is projected live (#1823).
    lane: Option<Arc<crate::protocol::ephemeral_agents::EphemeralAgentLedger>>,
}

/// Publish what the sub-agent lane has queued (#1823), every batch of it.
async fn publish_lane<C, K>(
    run: &mut CursorBoundAuthorizedAgentRun<C>,
    projector: &AgentEventProjector,
    ledger: &crate::protocol::ephemeral_agents::EphemeralAgentLedger,
    pauses: &mut AgentPauseAccumulator,
    clock: &K,
) -> BatchPublication
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    loop {
        let entries = ledger.lane().drain();
        if entries.is_empty() {
            return BatchPublication::Acknowledged;
        }
        // A pause card or a node-recovery suspension is the turn's last
        // progress: nothing follows it, so the lane's later entries are
        // dropped (the stored lane keeps what went out before it; Main
        // refuses frames once the node is suspended).
        if projector.is_paused() || projector.is_node_recovery_paused() {
            continue;
        }
        let Ok((_, occurred_at)) = sampled_time(clock) else {
            return BatchPublication::RecoveryRequired {
                code: "agent_lifecycle.invalid_clock",
                retryable: false,
            };
        };
        // A lane entry that cannot be projected is dropped, never the run:
        // the lane is display data.
        let Ok(batch) = projector.project_subagent_entries(entries, occurred_at) else {
            tracing::warn!(event = "subagent_lane_projection_failed");
            continue;
        };
        match Box::pin(publish_batch(run, batch, pauses, clock)).await {
            BatchPublication::Acknowledged => {}
            other => return other,
        }
    }
}

enum BatchPublication {
    Acknowledged,
    Rejected,
    RecoveryRequired { code: &'static str, retryable: bool },
}

/// Send the text the publisher gathered, because its time is up.
async fn flush_held_text<C>(run: &mut CursorBoundAuthorizedAgentRun<C>) -> BatchPublication
where
    C: AgentProgressConnector,
{
    match run.ensure_lease_running() {
        Ok(()) => {}
        Err(ClaimLeaseError::Cancelled(_)) => return BatchPublication::Rejected,
        Err(error) => {
            return BatchPublication::RecoveryRequired {
                code: error.code().as_str(),
                retryable: error.retryable(),
            };
        }
    }
    match run.flush_held_progress().await {
        Ok(
            None
            | Some(
                AgentProgressPublishOutcome::Acknowledged { .. }
                | AgentProgressPublishOutcome::Held,
            ),
        ) => BatchPublication::Acknowledged,
        Ok(Some(AgentProgressPublishOutcome::Rejected { .. })) => BatchPublication::Rejected,
        Err(error) => BatchPublication::RecoveryRequired {
            code: error.code(),
            retryable: error.retryable(),
        },
    }
}

async fn publish_batch<C, K>(
    run: &mut CursorBoundAuthorizedAgentRun<C>,
    batch: ProjectedAgentEventBatch,
    pauses: &mut AgentPauseAccumulator,
    clock: &K,
) -> BatchPublication
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    for event in batch {
        match run.ensure_lease_running() {
            Ok(()) => {}
            Err(ClaimLeaseError::Cancelled(_)) => return BatchPublication::Rejected,
            Err(error) => {
                return BatchPublication::RecoveryRequired {
                    code: error.code().as_str(),
                    retryable: error.retryable(),
                };
            }
        }
        let occurred_at_unix_millis = clock.now_unix_millis();
        if occurred_at_unix_millis <= 0 {
            return BatchPublication::RecoveryRequired {
                code: "agent_lifecycle.invalid_clock",
                retryable: false,
            };
        }
        let is_pause = match pauses.observe(&event) {
            Ok(is_pause) => is_pause,
            Err(error) => {
                return BatchPublication::RecoveryRequired {
                    code: error.code(),
                    retryable: false,
                };
            }
        };
        let publication: Pin<
            Box<
                dyn Future<Output = Result<AgentProgressPublishOutcome, AgentProgressPublishError>>
                    + Send
                    + '_,
            >,
        > = if is_pause {
            Box::pin(run.publish_pause_progress(event, occurred_at_unix_millis))
        } else if event.r#type == "full_message" {
            Box::pin(run.publish_result_event(event, occurred_at_unix_millis))
        } else {
            Box::pin(run.publish_progress(event, occurred_at_unix_millis))
        };
        let result = publication.await;
        match result {
            Ok(
                AgentProgressPublishOutcome::Acknowledged { .. }
                | AgentProgressPublishOutcome::Held,
            ) => {}
            Ok(AgentProgressPublishOutcome::Rejected { .. }) => {
                return BatchPublication::Rejected;
            }
            Err(error) => {
                return BatchPublication::RecoveryRequired {
                    code: error.code(),
                    retryable: error.retryable(),
                };
            }
        }
    }
    BatchPublication::Acknowledged
}

const MAX_PENDING_PAUSE_CARDS: usize = 16;
/// The park terminal's metadata key (contract fanout-interrupt-decisions v1.1).
const FANOUT_PARKED_KEY: &str = "fanout_parked_v1";

#[derive(Clone, Copy, Debug)]
pub(super) enum AgentPauseAggregationError {
    InvalidState,
    ResourceExhausted,
    InvalidOutput,
}

impl AgentPauseAggregationError {
    const fn code(self) -> &'static str {
        match self {
            Self::InvalidState => "agent_pause.invalid_state",
            Self::ResourceExhausted => "agent_pause.resource_exhausted",
            Self::InvalidOutput => "agent_pause.invalid_output",
        }
    }
}

pub(super) struct AggregatedAgentPause {
    pub(super) event: NodeEventV1,
    pub(super) selection: FreshAgentTerminalSelection,
}

/// Collects already-sanitized pause cards after their complete hierarchy has
/// been projected. Each card is published as ordinary progress immediately;
/// this owner creates the sole aggregate result event only at ADK EOS.
#[derive(Default)]
pub(super) struct AgentPauseAccumulator {
    hitl_event: Option<NodeEventV1>,
    hitl_interrupts: Vec<Value>,
    authorization_event: Option<NodeEventV1>,
    authorization_requests: Vec<Value>,
    /// A fixed Parallel's park terminal (`fanout_parked_v1`): its cards went
    /// out one by one through the ledger, so it is the run's sole pause and
    /// never combines with a legacy card (one pause authority).
    fanout_parked: Option<NodeEventV1>,
}

impl AgentPauseAccumulator {
    pub(super) fn observe(
        &mut self,
        event: &NodeEventV1,
    ) -> Result<bool, AgentPauseAggregationError> {
        match event.r#type.as_str() {
            "agent_hitl_interrupt" => {
                self.observe_hitl(event)?;
                Ok(true)
            }
            "mcp_authorization_required" => {
                self.observe_authorization(event)?;
                Ok(true)
            }
            _ => Ok(false),
        }
    }

    fn observe_hitl(&mut self, event: &NodeEventV1) -> Result<(), AgentPauseAggregationError> {
        let metadata = pause_metadata(event)?;
        if metadata.contains_key(FANOUT_PARKED_KEY) {
            if self.fanout_parked.is_some()
                || self.hitl_event.is_some()
                || self.authorization_event.is_some()
                || metadata.contains_key("hitl_interrupts")
                || metadata.contains_key("hitl_interrupt")
            {
                return Err(AgentPauseAggregationError::InvalidState);
            }
            self.fanout_parked = Some(event.clone());
            return Ok(());
        }
        if self.fanout_parked.is_some() {
            return Err(AgentPauseAggregationError::InvalidState);
        }
        let interrupts = metadata
            .get("hitl_interrupts")
            .and_then(Value::as_array)
            .filter(|interrupts| !interrupts.is_empty())
            .ok_or(AgentPauseAggregationError::InvalidState)?;
        for interrupt in interrupts {
            let identity = interrupt
                .get("interrupt_id")
                .and_then(Value::as_str)
                .filter(|identity| !identity.is_empty())
                .ok_or(AgentPauseAggregationError::InvalidState)?;
            if self.hitl_interrupts.iter().any(|pending| {
                pending.get("interrupt_id").and_then(Value::as_str) == Some(identity)
            }) {
                return Err(AgentPauseAggregationError::InvalidState);
            }
            self.ensure_capacity()?;
            self.hitl_interrupts.push(interrupt.clone());
        }
        if self.hitl_event.is_none() {
            self.hitl_event = Some(event.clone());
        }
        Ok(())
    }

    fn observe_authorization(
        &mut self,
        event: &NodeEventV1,
    ) -> Result<(), AgentPauseAggregationError> {
        let mut request = pause_metadata(event)?;
        if request.remove("authorization_requests").is_some() {
            return Err(AgentPauseAggregationError::InvalidState);
        }
        if self.fanout_parked.is_some() {
            return Err(AgentPauseAggregationError::InvalidState);
        }
        let identity =
            authorization_identity(&request).ok_or(AgentPauseAggregationError::InvalidState)?;
        if self.authorization_requests.iter().any(|pending| {
            pending
                .as_object()
                .and_then(authorization_identity)
                .is_some_and(|pending| pending == identity)
        }) {
            return Err(AgentPauseAggregationError::InvalidState);
        }
        self.ensure_capacity()?;
        self.authorization_requests.push(Value::Object(request));
        self.authorization_event = Some(event.clone());
        Ok(())
    }

    fn ensure_capacity(&self) -> Result<(), AgentPauseAggregationError> {
        if self.hitl_interrupts.len() + self.authorization_requests.len() >= MAX_PENDING_PAUSE_CARDS
        {
            Err(AgentPauseAggregationError::ResourceExhausted)
        } else {
            Ok(())
        }
    }

    pub(super) fn finish(&mut self) -> Result<AggregatedAgentPause, AgentPauseAggregationError> {
        if let Some(event) = self.fanout_parked.take() {
            // Exactly as projected: Main reads `fanout_parked_v1` strictly.
            return Ok(AggregatedAgentPause {
                event,
                selection: FreshAgentTerminalSelection::PausedHitl,
            });
        }
        match (
            self.hitl_interrupts.is_empty(),
            self.authorization_requests.is_empty(),
        ) {
            (true, true) => Err(AgentPauseAggregationError::InvalidState),
            (false, false) => self.finish_mixed(),
            (false, true) => self.finish_hitl(),
            (true, false) => self.finish_authorization(),
        }
    }

    fn finish_mixed(&mut self) -> Result<AggregatedAgentPause, AgentPauseAggregationError> {
        let mut hitl = self.finish_hitl()?;
        let authorization = self.finish_authorization()?;
        let hitl_metadata = pause_metadata(&hitl.event)?;
        let mut metadata = pause_metadata(&authorization.event)?;
        for key in ["hitl_interrupt", "hitl_interrupts"] {
            metadata.insert(
                key.to_owned(),
                hitl_metadata
                    .get(key)
                    .cloned()
                    .ok_or(AgentPauseAggregationError::InvalidState)?,
            );
        }
        if !metadata.contains_key("application_details")
            && let Some(application_details) = hitl_metadata.get("application_details").cloned()
        {
            metadata.insert("application_details".to_owned(), application_details);
        }
        bind_pause_metadata(&mut hitl.event, metadata)?;
        Ok(hitl)
    }

    fn finish_hitl(&mut self) -> Result<AggregatedAgentPause, AgentPauseAggregationError> {
        let mut event = self
            .hitl_event
            .take()
            .ok_or(AgentPauseAggregationError::InvalidState)?;
        let primary = self
            .hitl_interrupts
            .first()
            .cloned()
            .ok_or(AgentPauseAggregationError::InvalidState)?;
        let mut metadata = pause_metadata(&event)?;
        metadata.insert("hitl_interrupt".to_owned(), primary);
        metadata.insert(
            "hitl_interrupts".to_owned(),
            Value::Array(std::mem::take(&mut self.hitl_interrupts)),
        );
        bind_pause_metadata(&mut event, metadata)?;
        Ok(AggregatedAgentPause {
            event,
            selection: FreshAgentTerminalSelection::PausedHitl,
        })
    }

    fn finish_authorization(&mut self) -> Result<AggregatedAgentPause, AgentPauseAggregationError> {
        let mut event = self
            .authorization_event
            .take()
            .ok_or(AgentPauseAggregationError::InvalidState)?;
        let mut metadata = pause_metadata(&event)?;
        let mut requests = std::mem::take(&mut self.authorization_requests);
        let mut application_details = metadata.get("application_details").cloned();
        for req in &mut requests {
            if let Some(removed) = req
                .as_object_mut()
                .and_then(|obj| obj.remove("application_details"))
                && application_details.is_none()
            {
                application_details = Some(removed);
            }
        }
        metadata.insert("authorization_requests".to_owned(), Value::Array(requests));
        if let Some(application_details) = application_details {
            metadata
                .entry("application_details".to_owned())
                .or_insert(application_details);
        }
        bind_pause_metadata(&mut event, metadata)?;
        Ok(AggregatedAgentPause {
            event,
            selection: FreshAgentTerminalSelection::PausedMcpAuth,
        })
    }
}

/// The counters of the run a wait parked, on the pause's own metadata, so
/// Main stores them with the wait and the `condition_resume` continues them.
/// Only a pause that carries an `external_condition` card has the key: every
/// other pause stays byte-identical.
fn with_run_caps_used(
    event: &mut NodeEventV1,
    run_caps: &RunCapsMeter,
) -> Result<(), AgentPauseAggregationError> {
    let mut metadata = pause_metadata(event)?;
    let carries_wait = metadata
        .get("hitl_interrupts")
        .and_then(Value::as_array)
        .is_some_and(|interrupts| {
            interrupts.iter().any(|interrupt| {
                interrupt.get("guardrail_type").and_then(Value::as_str)
                    == Some("external_condition")
            })
        });
    if !carries_wait {
        return Ok(());
    }
    let used = run_caps.snapshot();
    metadata.insert(
        "run_caps_used".to_owned(),
        serde_json::json!({
            "tool_calls": used.tool_calls,
            "model_turns": used.model_turns,
            "records_read": used.records_read,
        }),
    );
    bind_pause_metadata(event, metadata)
}

fn pause_metadata(event: &NodeEventV1) -> Result<Map<String, Value>, AgentPauseAggregationError> {
    serde_json::from_slice::<Value>(&event.response_metadata)
        .ok()
        .and_then(|metadata| metadata.as_object().cloned())
        .ok_or(AgentPauseAggregationError::InvalidState)
}

fn authorization_identity(metadata: &Map<String, Value>) -> Option<&str> {
    ["interrupt_id", "tool_run_id", "tool_call_id"]
        .into_iter()
        .find_map(|key| metadata.get(key).and_then(Value::as_str))
        .filter(|identity| !identity.is_empty())
}

fn bind_pause_metadata(
    event: &mut NodeEventV1,
    metadata: Map<String, Value>,
) -> Result<(), AgentPauseAggregationError> {
    event.response_metadata = serde_json::to_vec(&Value::Object(metadata))
        .map_err(|_| AgentPauseAggregationError::InvalidOutput)?;
    encode_current_node_event_json(event)
        .map(|_| ())
        .map_err(|_| AgentPauseAggregationError::InvalidOutput)
}

async fn publish_assembled_batch<C, S, K>(
    run: &mut AssembledAuthorizedAgentRun<C, S>,
    batch: ProjectedAgentEventBatch,
    clock: &K,
) -> BatchPublication
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    for event in batch {
        match run.ensure_lease_running() {
            Ok(()) => {}
            Err(ClaimLeaseError::Cancelled(_)) => return BatchPublication::Rejected,
            Err(error) => {
                return BatchPublication::RecoveryRequired {
                    code: error.code().as_str(),
                    retryable: error.retryable(),
                };
            }
        }
        let occurred_at_unix_millis = clock.now_unix_millis();
        if occurred_at_unix_millis <= 0 {
            return BatchPublication::RecoveryRequired {
                code: "agent_lifecycle.invalid_clock",
                retryable: false,
            };
        }
        let is_result = matches!(
            event.r#type.as_str(),
            "full_message" | "agent_hitl_interrupt" | "mcp_authorization_required"
        );
        let result = if is_result {
            run.publish_result_event(event, occurred_at_unix_millis)
                .await
        } else {
            run.publish_progress(event, occurred_at_unix_millis).await
        };
        match result {
            Ok(
                AgentProgressPublishOutcome::Acknowledged { .. }
                | AgentProgressPublishOutcome::Held,
            ) => {}
            Ok(AgentProgressPublishOutcome::Rejected { .. }) => {
                return BatchPublication::Rejected;
            }
            Err(error) => {
                return BatchPublication::RecoveryRequired {
                    code: error.code(),
                    retryable: error.retryable(),
                };
            }
        }
    }
    BatchPublication::Acknowledged
}

// Keep terminal-future construction out of the active stream poll frame.
// Caller boxing retains the construction temporary in that same stack frame.
#[inline(never)]
fn finish_after_stream<C, R, RC, K>(
    run: CursorBoundAuthorizedAgentRun<C>,
    failure: Option<RuntimeFailureKind>,
    successful_terminal: FreshAgentTerminalSelection,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    terminal_recovery: AgentTerminalRecoveryConfig,
) -> std::pin::Pin<Box<impl Future<Output = AgentAuthorizedLifecycleCompletion>>>
where
    C: AgentProgressConnector + AgentTerminalReplay,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    Box::pin(finish_after_stream_owned(
        run,
        failure,
        successful_terminal,
        control,
        retirer,
        clock,
        terminal_recovery,
    ))
}

async fn finish_after_stream_owned<C, R, RC, K>(
    run: CursorBoundAuthorizedAgentRun<C>,
    mut failure: Option<RuntimeFailureKind>,
    successful_terminal: FreshAgentTerminalSelection,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    terminal_recovery: AgentTerminalRecoveryConfig,
) -> AgentAuthorizedLifecycleCompletion
where
    C: AgentProgressConnector + AgentTerminalReplay,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    tracing::info!(event = "agent_terminal_publication_started");
    let (run, lease_result) = run.check_lease_now().await;
    match lease_result {
        Ok(()) => {}
        Err(ClaimLeaseError::Cancelled(_)) => failure = Some(RuntimeFailureKind::Cancelled),
        Err(error) => {
            return run
                .close_no_ack(error.code().as_str(), error.retryable())
                .await;
        }
    }
    let occurred_at_unix_millis = match sampled_time(clock.as_ref()) {
        Ok((now, _)) => now,
        Err(code) => return run.close_no_ack(code, false).await,
    };
    if failure != Some(RuntimeFailureKind::Cancelled)
        && occurred_at_unix_millis >= run.deadline_unix_millis()
    {
        failure = Some(RuntimeFailureKind::DeadlineExceeded);
    }
    if let Some(kind) = failure {
        let recorder = control.run_steps(
            run.trace_execution_id(),
            run.trace_generation(),
            run.trace_command_id(),
        );
        recorder.record(super::run_step_events::terminal_failure_step(
            kind,
            occurred_at_unix_millis,
            run.deadline_unix_millis(),
        ));
    }
    crate::metrics::note_run_outcome(crate::metrics::run_outcome(failure));
    let selection = failure.map_or(successful_terminal, FreshAgentTerminalSelection::Failure);
    let completion = Box::pin(run.finish_terminal(
        selection,
        occurred_at_unix_millis,
        control,
        retirer,
        terminal_recovery,
    ))
    .await;
    tracing::info!(event = "agent_terminal_publication_completed");
    completion
}

async fn finish_lease_boundary<C, R, RC, K>(
    run: CursorBoundAuthorizedAgentRun<C>,
    error: ClaimLeaseError,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    terminal_recovery: AgentTerminalRecoveryConfig,
) -> AgentAuthorizedLifecycleCompletion
where
    C: AgentProgressConnector + AgentTerminalReplay,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    match error {
        ClaimLeaseError::Cancelled(_) => {
            finalize(
                run,
                RuntimeFailureKind::Cancelled,
                control,
                retirer,
                clock,
                terminal_recovery,
            )
            .await
        }
        error => {
            run.close_no_ack(error.code().as_str(), error.retryable())
                .await
        }
    }
}

async fn park_governed_node_recovery_suspended<C, R, RC, K>(
    run: CursorBoundAuthorizedAgentRun<C>,
    mut probe: ClaimLeaseStateProbe,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    terminal_recovery: AgentTerminalRecoveryConfig,
) -> AgentAuthorizedLifecycleCompletion
where
    C: AgentProgressConnector + AgentTerminalReplay,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    loop {
        match run.ensure_lease_running() {
            Ok(()) => {}
            Err(ClaimLeaseError::Cancelled(_)) => {
                return Box::pin(finalize(
                    run,
                    RuntimeFailureKind::Cancelled,
                    control,
                    retirer,
                    clock,
                    terminal_recovery,
                ))
                .await;
            }
            Err(error) => {
                return Box::pin(run.close_no_ack(error.code().as_str(), error.retryable())).await;
            }
        }
        let now = clock.now_unix_millis();
        if now <= 0 {
            return Box::pin(run.close_no_ack("agent_lifecycle.invalid_clock", false)).await;
        }
        let remaining_ms = run.deadline_unix_millis() - now;
        if remaining_ms <= 0 {
            return Box::pin(run.close_no_ack("agent_lifecycle.deadline_exceeded", false)).await;
        }
        let wait_ms = u64::try_from(remaining_ms).unwrap_or(0);
        tokio::select! {
            lease = probe.wait_for_change() => {
                match lease {
                    Ok(()) => {}
                    Err(ClaimLeaseError::Cancelled(_)) => {
                        return Box::pin(finalize(
                            run,
                            RuntimeFailureKind::Cancelled,
                            control,
                            retirer,
                            clock,
                            terminal_recovery,
                        ))
                        .await;
                    }
                    Err(error) => {
                        return Box::pin(run.close_no_ack(error.code().as_str(), error.retryable())).await;
                    }
                }
            }
            () = tokio::time::sleep(std::time::Duration::from_millis(wait_ms)) => {
                return Box::pin(run.close_no_ack("agent_lifecycle.deadline_exceeded", false)).await;
            }
        }
    }
}

async fn finalize<C, R, RC, K>(
    run: CursorBoundAuthorizedAgentRun<C>,
    failure: RuntimeFailureKind,
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<RC>>,
    clock: Arc<K>,
    terminal_recovery: AgentTerminalRecoveryConfig,
) -> AgentAuthorizedLifecycleCompletion
where
    C: AgentProgressConnector + AgentTerminalReplay,
    R: ControlRpc + 'static,
    RC: CommandRetirementClient + 'static,
    K: UnixMillisClock,
{
    finish_after_stream(
        run,
        Some(failure),
        FreshAgentTerminalSelection::Completed,
        control,
        retirer,
        clock,
        terminal_recovery,
    )
    .await
}

enum LifecycleBoundary {
    Continue,
    Terminal(RuntimeFailureKind),
    RecoveryRequired { code: &'static str, retryable: bool },
}

fn pre_start_boundary<C, K>(run: &CursorBoundAuthorizedAgentRun<C>, clock: &K) -> LifecycleBoundary
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    match run.ensure_lease_running() {
        Ok(()) => {}
        Err(ClaimLeaseError::Cancelled(_)) => {
            return LifecycleBoundary::Terminal(RuntimeFailureKind::Cancelled);
        }
        Err(error) => {
            return LifecycleBoundary::RecoveryRequired {
                code: error.code().as_str(),
                retryable: error.retryable(),
            };
        }
    }
    match deadline_reached(run, clock) {
        Ok(true) => LifecycleBoundary::Terminal(RuntimeFailureKind::DeadlineExceeded),
        Ok(false) => LifecycleBoundary::Continue,
        Err(code) => LifecycleBoundary::RecoveryRequired {
            code,
            retryable: false,
        },
    }
}

fn deadline_reached<C, K>(
    run: &CursorBoundAuthorizedAgentRun<C>,
    clock: &K,
) -> Result<bool, &'static str>
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    let now = clock.now_unix_millis();
    if now <= 0 {
        return Err("agent_lifecycle.invalid_clock");
    }
    Ok(now >= run.deadline_unix_millis())
}

fn deadline_reached_assembled<C, S, K>(
    run: &AssembledAuthorizedAgentRun<C, S>,
    clock: &K,
) -> Result<bool, &'static str>
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    let now = clock.now_unix_millis();
    if now <= 0 {
        return Err("agent_lifecycle.invalid_clock");
    }
    Ok(now >= run.deadline_unix_millis())
}

fn sampled_time<K: UnixMillisClock>(clock: &K) -> Result<(i64, DateTime<Utc>), &'static str> {
    let now = clock.now_unix_millis();
    let time = (now > 0)
        .then(|| DateTime::<Utc>::from_timestamp_millis(now))
        .flatten()
        .ok_or("agent_lifecycle.invalid_clock")?;
    Ok((now, time))
}

/// Publish the authorization notice as this turn's sole result event (#982).
///
/// `true` when it is durably acknowledged and the run may settle as COMPLETED;
/// `false` when it could not be published at all and the caller must keep the
/// ordinary failure terminal. A notice is an improvement on the refusal, never
/// a replacement for settling.
///
/// It is built from the PROJECTOR's context rather than from the command,
/// because by this point the projector exists and is the authority on the
/// browser identity every other event in this turn was stamped with — a notice
/// stamped differently would not join the conversation it belongs to.
async fn publish_authorization_notice<C, K>(
    run: &mut CursorBoundAuthorizedAgentRun<C>,
    projector: &AgentEventProjector,
    requirement: &crate::toolkits::DelegatedAuthorizationRequirement,
    clock: &K,
) -> bool
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    let occurred_at_unix_millis = clock.now_unix_millis();
    let Some(occurred_at) = (occurred_at_unix_millis > 0)
        .then(|| DateTime::<Utc>::from_timestamp_millis(occurred_at_unix_millis))
        .flatten()
    else {
        return false;
    };
    let Ok(event) = projector.delegated_authorization_notice(requirement, occurred_at) else {
        return false;
    };
    match run
        .publish_full_message(event, occurred_at_unix_millis)
        .await
    {
        Ok(
            AgentProgressPublishOutcome::Acknowledged { .. } | AgentProgressPublishOutcome::Held,
        ) => {
            tracing::info!(
                event = "agent_authorization_notice_published",
                toolkit_type = requirement.toolkit_type(),
            );
            true
        }
        Ok(AgentProgressPublishOutcome::Rejected { .. }) | Err(_) => {
            tracing::warn!(event = "agent_authorization_notice_unpublished");
            false
        }
    }
}

/// Publish the assembly-time authorization notice as this turn's sole result
/// event (#982).
///
/// `Some(true)` when the notice is durably acknowledged and the run may settle
/// as COMPLETED. `Some(false)`/`None` when it could not be published at all and
/// the caller must keep the ordinary failure terminal. It deliberately reports
/// rather than recovers: the publisher is still untouched in that case, because
/// nothing was bound.
async fn publish_assembly_authorization_notice<C, K>(
    run: &mut CursorBoundAuthorizedAgentRun<C>,
    requirement: &crate::toolkits::DelegatedAuthorizationRequirement,
    clock: &K,
) -> Option<bool>
where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    let occurred_at_unix_millis = clock.now_unix_millis();
    let occurred_at = (occurred_at_unix_millis > 0)
        .then(|| DateTime::<Utc>::from_timestamp_millis(occurred_at_unix_millis))
        .flatten()?;
    let event = run.assembly_authorization_notice(requirement, occurred_at)?;
    match run
        .publish_full_message(event, occurred_at_unix_millis)
        .await
    {
        Ok(
            AgentProgressPublishOutcome::Acknowledged { .. } | AgentProgressPublishOutcome::Held,
        ) => {
            tracing::info!(
                event = "agent_assembly_authorization_notice_published",
                toolkit_type = requirement.toolkit_type(),
            );
            Some(true)
        }
        Ok(AgentProgressPublishOutcome::Rejected { .. }) | Err(_) => {
            tracing::warn!(event = "agent_assembly_authorization_notice_unpublished");
            Some(false)
        }
    }
}

/// How many times a refused-delegation notice is offered to the publisher before the failure terminal follows (#2236).
const ASSEMBLY_NOTICE_ATTEMPTS: u32 = 3;

/// Publishes the delegation notice of a refusal that ended assembly (#2218).
/// A rejected or failed publish is offered again (each attempt a fresh event,
/// as the publisher advances its cursor), so a passing refusal of the
/// publisher does not leave the person with the generic failure (#2236). Still
/// best effort: the failure terminal follows either way.
async fn publish_assembly_delegation_notice<C, K>(
    run: &mut CursorBoundAuthorizedAgentRun<C>,
    notice: &elitea_agent_runtime::delegation::DelegationNotice,
    clock: &K,
) where
    C: AgentProgressConnector,
    K: UnixMillisClock,
{
    for attempt in 1..=ASSEMBLY_NOTICE_ATTEMPTS {
        let occurred_at_unix_millis = clock.now_unix_millis();
        let Some(occurred_at) = (occurred_at_unix_millis > 0)
            .then(|| DateTime::<Utc>::from_timestamp_millis(occurred_at_unix_millis))
            .flatten()
        else {
            return;
        };
        let Some(event) = run.assembly_delegation_notice(notice, occurred_at) else {
            return;
        };
        match run.publish_progress(event, occurred_at_unix_millis).await {
            Ok(
                AgentProgressPublishOutcome::Acknowledged { .. }
                | AgentProgressPublishOutcome::Held,
            ) => {
                tracing::info!(event = "agent_assembly_delegation_notice_published");
                return;
            }
            Ok(AgentProgressPublishOutcome::Rejected { .. }) | Err(_) => {
                tracing::warn!(
                    event = "agent_assembly_delegation_notice_unpublished",
                    attempt,
                );
                if attempt < ASSEMBLY_NOTICE_ATTEMPTS {
                    tokio::time::sleep(std::time::Duration::from_millis(250)).await;
                }
            }
        }
    }
}

/// The terminal of a failed event stream: a fixed Parallel resource-bound
/// refusal keeps its typed limit (PM-3); anything else maps its upstream code.
/// ADR-0041 decision 3: a run whose meter tripped ends as that cap, whatever
/// failure (or success) the stream reported after the refused call.
fn cap_reached_terminal(
    failure: Option<RuntimeFailureKind>,
    run_caps: &RunCapsMeter,
) -> Option<RuntimeFailureKind> {
    let Some(cap) = run_caps.tripped() else {
        return failure;
    };
    let (used, limit) = run_caps.usage(cap);
    tracing::warn!(
        event = "agent_run_cap_reached",
        cap = cap.as_str(),
        used,
        limit,
    );
    Some(RuntimeFailureKind::CapReached(cap))
}

fn stream_failure(error: &crate::agents::runtime::NativeAgentRuntimeError) -> RuntimeFailureKind {
    if error.parallel_resource_exhausted() {
        RuntimeFailureKind::ResourceExhausted
    } else {
        model_failure(error.upstream_code())
    }
}

pub(crate) fn assembly_failure(error: &NativeAgentAssemblyError) -> RuntimeFailureKind {
    // FU-244: a composition bound violation keeps its own readable terminal whatever coarse
    // code the bound reported (a cycle is InvalidConfiguration, a depth ResourceExhausted).
    if crate::agents::application_tools::is_composition_bound(error) {
        return RuntimeFailureKind::ApplicationCompositionInvalid;
    }
    if crate::agents::application_tools::is_composition_size(error) {
        return RuntimeFailureKind::ApplicationCompositionTooLarge;
    }
    // A root Agent node running a saved Agent is not a recovery frontier: the
    // inspect step logged its fault line; the run ends with its own text.
    // FU-323a: an Agent step the inspect step cannot prove ends the same way;
    // its distinct cause is in the operator's fault line.
    if error.cause().is_some_and(|cause| {
        cause.code() == elitea_faults::codes::PIPELINE_RECOVERY_SAVED_AGENT_FRONTIER.as_str()
            || crate::agents::session::is_agent_frontier_cause(cause.code())
    }) {
        return RuntimeFailureKind::RecoveryFrontierAgentStep;
    }
    // PM-2: a stored frontier the recovery walk refuses ends readable and
    // typed; its distinct cause stays in the Worker's log.
    if let Some(cause) = error
        .cause()
        .filter(|cause| crate::agents::session::is_recovery_frontier_cause(cause.code()))
    {
        tracing::warn!(
            event = "pipeline_recovery_frontier_refused",
            cause = cause.code(),
        );
        return RuntimeFailureKind::RecoveryFrontierUnsupported;
    }
    // #3598: a Toolkit node whose toolkit was left out for its settings or
    // credential is refused before the run with the registered tool text.
    if error
        .cause()
        .is_some_and(|cause| cause.code() == crate::agents::pipeline::UNUSABLE_DIRECT_TOOLKIT_CODE)
    {
        return RuntimeFailureKind::PipelineToolUnavailable;
    }
    match error.code() {
        NativeAgentAssemblyErrorCode::UnsupportedCapability
            if error.cause().is_some_and(|cause| {
                cause.code()
                    == elitea_faults::codes::GRAPH_FANOUT_AGENT_TOOL_PIPELINE_UNSUPPORTED.as_str()
            }) =>
        {
            RuntimeFailureKind::FanoutAgentToolPipelineUnsupported
        }
        NativeAgentAssemblyErrorCode::UnsupportedCapability
            if error.cause().is_some_and(|cause| {
                // A toolkit a direct node's position cannot serve, or a node
                // kind a Parallel branch cannot run (an inline LLM node until
                // FU-247), is fixed by editing the pipeline.
                cause.code() == crate::agents::pipeline::UNSERVED_DIRECT_TOOLKIT_CODE
                    || cause.code() == crate::agents::graph::compiler::CODE_SANDBOX_UNAVAILABLE_CODE
                    || crate::agents::graph::compiler::FanoutChildRefusal::is_code(cause.code())
                    || crate::agents::pipeline::composition::is_saved_code_refusal(cause.code())
            }) =>
        {
            RuntimeFailureKind::PipelineNodeTypeNotAvailable
        }
        NativeAgentAssemblyErrorCode::UnsupportedCapability
            if error.cause().is_some_and(|cause| {
                // An approved call that may have run; never repeated.
                cause.code() == crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE
            }) =>
        {
            RuntimeFailureKind::RecoveryRefused
        }
        NativeAgentAssemblyErrorCode::UnsupportedCapability => {
            RuntimeFailureKind::UnsupportedCapability
        }
        NativeAgentAssemblyErrorCode::DependencyUnavailable => {
            RuntimeFailureKind::DependencyUnavailable
        }
        NativeAgentAssemblyErrorCode::InvalidInput if error.author_detail().is_some() => {
            RuntimeFailureKind::PipelineDefinitionInvalid
        }
        NativeAgentAssemblyErrorCode::InvalidInput => RuntimeFailureKind::InvalidInput,
        NativeAgentAssemblyErrorCode::ResourceExhausted => RuntimeFailureKind::ResourceExhausted,
        NativeAgentAssemblyErrorCode::AuthorizationFailed => {
            RuntimeFailureKind::AuthorizationFailed
        }
        NativeAgentAssemblyErrorCode::AgentSettingsLimit => {
            RuntimeFailureKind::ExecutionInputFieldLimit(
                crate::protocol::InputLimitField::AgentSettings,
            )
        }
        NativeAgentAssemblyErrorCode::InvalidConfiguration
        | NativeAgentAssemblyErrorCode::InvalidResult => RuntimeFailureKind::Internal,
    }
}

fn projection_failure(error: &AgentEventProjectionError) -> RuntimeFailureKind {
    match error.code() {
        AgentEventProjectionErrorCode::UnsupportedCapability => {
            RuntimeFailureKind::UnsupportedCapability
        }
        AgentEventProjectionErrorCode::ResourceExhausted => {
            RuntimeFailureKind::OutputProjectionLimit
        }
        // Live 4.45.1: a reasoning-only Continue cut reasoning-only again.
        // The chat renders this code as the continuation notice, which tells
        // the user to raise the output limit, instead of a third Continue.
        AgentEventProjectionErrorCode::OutputContinuationExhausted => {
            RuntimeFailureKind::OutputContinuationExhausted
        }
        AgentEventProjectionErrorCode::ProviderFailure
        | AgentEventProjectionErrorCode::InvalidState
        | AgentEventProjectionErrorCode::InvalidOutput => RuntimeFailureKind::Internal,
    }
}

#[cfg(test)]
mod taxonomy_tests {
    use super::assembly_failure;
    use crate::agents::runtime::{
        NativeAgentAssemblyCause, NativeAgentAssemblyError, NativeAgentAssemblyErrorCode,
    };
    use crate::protocol::output::{ModelBudgetScope, RuntimeFailureKind};

    /// Live 4.45.1: a reasoning-only Continue cut reasoning-only again is the
    /// typed continuation failure the chat explains, never INTERNAL.
    /// ADR-0041 decision 3: once the meter trips, the run ends as that cap
    /// whatever the stream reported; an untripped meter changes nothing.
    #[test]
    fn a_tripped_meter_is_the_terminal_failure() {
        use elitea_agent_runtime::run_caps::{RunCap, RunCapLimits, RunCapsMeter};

        let meter = RunCapsMeter::new(RunCapLimits {
            max_tool_calls: 1,
            ..RunCapLimits::unlimited()
        });
        assert_eq!(super::cap_reached_terminal(None, &meter), None);
        assert_eq!(
            super::cap_reached_terminal(Some(RuntimeFailureKind::Internal), &meter),
            Some(RuntimeFailureKind::Internal)
        );
        meter.charge_tool_call().unwrap();
        assert_eq!(meter.charge_tool_call(), Err(RunCap::MaxToolCalls));
        for stream in [None, Some(RuntimeFailureKind::Internal)] {
            assert_eq!(
                super::cap_reached_terminal(stream, &meter),
                Some(RuntimeFailureKind::CapReached(RunCap::MaxToolCalls))
            );
        }
    }

    /// ADR-0045 Amendment 1, A1.2: a pause that carries an `external_condition`
    /// card hands the run's counters to its `condition_resume`; every other
    /// pause stays byte-identical.
    #[test]
    fn only_an_external_condition_pause_carries_the_run_counters() {
        use crate::protocol::elitea::runtime::v1::NodeEventV1;
        use elitea_agent_runtime::run_caps::{RunCapLimits, RunCapsMeter};

        let meter = RunCapsMeter::new(RunCapLimits::unlimited());
        meter.charge_tool_call().unwrap();
        meter.charge_tool_call().unwrap();
        meter.charge_model_turn().unwrap();
        meter.charge_records(5).unwrap();
        let pause = |guardrail: &str| NodeEventV1 {
            r#type: "agent_hitl_interrupt".to_owned(),
            response_metadata: serde_json::to_vec(&serde_json::json!({
                "thread_id": "t",
                "hitl_interrupt": {"guardrail_type": guardrail},
                "hitl_interrupts": [{"guardrail_type": guardrail}],
            }))
            .unwrap(),
            ..NodeEventV1::default()
        };
        let mut wait = pause("external_condition");
        super::with_run_caps_used(&mut wait, &meter).expect("annotated");
        let metadata: serde_json::Value = serde_json::from_slice(&wait.response_metadata).unwrap();
        assert_eq!(
            metadata["run_caps_used"],
            serde_json::json!({"tool_calls": 2, "model_turns": 1, "records_read": 5})
        );
        let mut other = pause("sensitive_tool");
        let before = other.response_metadata.clone();
        super::with_run_caps_used(&mut other, &meter).expect("untouched");
        assert_eq!(other.response_metadata, before);
    }

    /// #3598: a Toolkit node whose toolkit has no usable credential ends the
    /// run before it starts with the registered "selected tool cannot run"
    /// text, not the generic runtime failure its coarse code would give.
    #[test]
    fn an_unusable_direct_toolkit_is_the_pipeline_tool_unavailable_failure() {
        let error = crate::agents::pipeline::unusable_direct_toolkit();
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );
        assert_eq!(
            assembly_failure(&error),
            RuntimeFailureKind::PipelineToolUnavailable
        );
    }

    #[test]
    fn exhausted_reasoning_only_continuation_is_the_continuation_failure() {
        assert_eq!(
            super::projection_failure(
                &crate::agents::events::AgentEventProjectionError::output_continuation_exhausted_for_tests()
            ),
            RuntimeFailureKind::OutputContinuationExhausted
        );
    }

    #[test]
    fn model_failures_preserve_actionable_reasons() {
        for (code, expected) in [
            (
                "model_gateway.rate_limited",
                RuntimeFailureKind::ModelRateLimited,
            ),
            (
                "model_gateway.unauthorized",
                RuntimeFailureKind::ModelAccessDenied,
            ),
            (
                "model_gateway.forbidden",
                RuntimeFailureKind::ModelAccessDenied,
            ),
            (
                "model_gateway.budget_exhausted",
                RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Unknown),
            ),
            (
                "model_gateway.project_budget_exhausted",
                RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Project),
            ),
            (
                "model_gateway.member_budget_exhausted",
                RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Member),
            ),
            (
                "model_gateway.provider_quota_refused",
                RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Provider),
            ),
            (
                "model_gateway.rejected",
                RuntimeFailureKind::ModelRequestRejected,
            ),
            (
                "anthropic_gateway.sampling_unsupported",
                RuntimeFailureKind::ModelRequestRejected,
            ),
            // A content guardrail's block (ADR-0043, issue 2012) is a typed
            // refusal, not the opaque internal failure an unknown code gets.
            (
                "model_gateway.guardrail_blocked",
                RuntimeFailureKind::ModelGuardrailBlocked,
            ),
            (
                "model_gateway.transport",
                RuntimeFailureKind::ModelUnavailable,
            ),
            // Issue #4114: an answer that does not parse names its model.
            (
                "model_gateway.invalid_sse",
                RuntimeFailureKind::ModelResponseUnreadable,
            ),
            (
                "anthropic_gateway.incomplete_stream",
                RuntimeFailureKind::ModelResponseInvalid,
            ),
            // Issue 3050: an unadmitted tool call the repair did not correct
            // was INTERNAL ("The runtime operation failed.").
            (
                "model_facade.tool_not_admitted",
                RuntimeFailureKind::ModelResponseInvalid,
            ),
            (
                "anthropic_gateway.provider_error",
                RuntimeFailureKind::ModelProviderFailure,
            ),
        ] {
            assert_eq!(super::model_failure(Some(code)), expected, "{code}");
        }
    }

    #[test]
    fn model_wait_timeouts_are_distinct_from_execution_deadlines() {
        for code in [
            "model_gateway.response_header_timeout",
            "model_gateway.stream_idle_timeout",
            "model_gateway.upstream_timeout",
            "anthropic_gateway.response_header_timeout",
        ] {
            assert_eq!(
                super::model_failure(Some(code)),
                RuntimeFailureKind::ModelTimeout
            );
        }
    }

    #[test]
    fn incomplete_continuation_has_a_specific_terminal_failure() {
        assert_eq!(
            super::model_failure(Some("model.output_continuation_failed")),
            RuntimeFailureKind::OutputContinuationExhausted
        );
    }

    #[test]
    fn context_budget_failure_is_a_resource_limit_without_exposing_provider_text() {
        assert_eq!(
            super::model_failure(Some("context_budget_exceeded")),
            RuntimeFailureKind::ContextBudgetExceeded
        );
        assert_eq!(
            super::model_failure(Some("model_request_bytes_exceeded")),
            RuntimeFailureKind::ModelRequestTooLarge
        );
        assert_eq!(
            super::model_failure(Some("unknown_provider_error")),
            RuntimeFailureKind::Internal
        );
        assert_eq!(super::model_failure(None), RuntimeFailureKind::Internal);
    }

    /// #3780: a Code node on a deployment with no sandbox backend ends as the
    /// registered, data-free deployment message, not as the generic
    /// "Configuration type is not supported."
    #[test]
    fn a_code_node_without_a_sandbox_ends_as_the_registered_deployment_message() {
        use crate::agents::graph::compiler::{
            CODE_SANDBOX_UNAVAILABLE_MESSAGE, PipelineConfigurationError,
        };

        let error = crate::agents::runtime::pipeline_configuration_assembly_error(
            &PipelineConfigurationError::Unsupported(CODE_SANDBOX_UNAVAILABLE_MESSAGE),
            "fixture",
        );
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        );
        assert_eq!(
            assembly_failure(&error),
            RuntimeFailureKind::PipelineNodeTypeNotAvailable
        );
    }

    /// An unknown node type keeps the generic unsupported-capability message; only
    /// a direct node on an unserved toolkit has the registered deployment message.
    #[test]
    fn an_unknown_node_type_keeps_the_generic_unsupported_message() {
        use crate::agents::graph::compiler::PipelineDefinition;

        let Err(configuration) =
            PipelineDefinition::from_yaml("entry_point: x\nnodes:\n  - id: x\n    type: custom\n")
        else {
            panic!("custom was admitted");
        };
        let error = crate::agents::runtime::pipeline_configuration_assembly_error(
            &configuration,
            "fixture",
        );
        assert_eq!(
            assembly_failure(&error),
            RuntimeFailureKind::UnsupportedCapability
        );
    }

    /// A direct node on a toolkit its position cannot serve ends as the same
    /// registered, data-free message (#1180), not as the
    /// generic "Configuration type is not supported."
    #[test]
    fn an_unserved_direct_toolkit_ends_as_the_registered_deployment_message() {
        use crate::protocol::output::{
            PIPELINE_NODE_TYPE_NOT_AVAILABLE_MESSAGE, runtime_error_policy,
        };

        let error = crate::agents::pipeline::unserved_direct_toolkit();
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        );
        let kind = assembly_failure(&error);
        assert_eq!(kind, RuntimeFailureKind::PipelineNodeTypeNotAvailable);
        let (code, message, retryable) = runtime_error_policy(kind);
        assert_eq!(
            code,
            crate::protocol::elitea::runtime::v1::RuntimeErrorCodeV1::UnsupportedCapability
        );
        assert_eq!(message, PIPELINE_NODE_TYPE_NOT_AVAILABLE_MESSAGE);
        assert!(!retryable);
    }

    /// PM-2: every recovery-walk refusal ends as the registered, readable
    /// `RECOVERY_FRONTIER_UNSUPPORTED` terminal (never the generic internal one);
    /// any other invalid configuration keeps the internal terminal.
    #[test]
    fn a_recovery_walk_refusal_ends_as_the_registered_frontier_terminal() {
        use crate::protocol::output::{
            RECOVERY_FRONTIER_UNSUPPORTED_MESSAGE, runtime_error_policy,
        };
        use elitea_agent_runtime::assembly_error::{
            NativeAgentAssemblyError, NativeAgentAssemblyErrorCode,
        };

        for cause in [
            "pipeline.recovery.child_missing",
            "pipeline.recovery.child_unstamped",
            "pipeline.recovery.child_frontier_unsupported",
            "pipeline.recovery.child_definition_mismatch",
            "pipeline.recovery.child_not_parked",
        ] {
            let error = NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                "the invocation-local native agent session could not be configured",
            )
            .with_cause(cause, None);
            let kind = assembly_failure(&error);
            assert_eq!(
                kind,
                RuntimeFailureKind::RecoveryFrontierUnsupported,
                "{cause}"
            );
            let (code, message, retryable) = runtime_error_policy(kind);
            assert_eq!(
                code,
                crate::protocol::elitea::runtime::v1::RuntimeErrorCodeV1::RecoveryFrontierUnsupported
            );
            assert_eq!(message, RECOVERY_FRONTIER_UNSUPPORTED_MESSAGE);
            assert!(!message.contains("pipeline.recovery"), "data-free text");
            assert!(!retryable);
        }
        let other = NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::InvalidConfiguration,
            "the invocation-local native agent session could not be configured",
        );
        assert_eq!(assembly_failure(&other), RuntimeFailureKind::Internal);
    }

    /// FU-291 D5/D-7: a member whose saved Agent's pipeline tool holds Code
    /// or an Agent node, or sits below another Agent, ends as the precise
    /// registered text (data-free); the diagnostic names the node, the Agent
    /// and the cause.
    #[test]
    fn an_agent_member_with_an_unsupported_pipeline_tool_ends_as_its_precise_text() {
        use crate::agents::graph::compiler::{
            FanoutChildRefusal, PipelineConfigurationError, ToolPipelineCause,
        };
        use crate::protocol::output::{
            FANOUT_AGENT_TOOL_PIPELINE_UNSUPPORTED_MESSAGE, runtime_error_policy,
        };

        for (cause, named) in [
            (ToolPipelineCause::Code, "Code node"),
            (ToolPipelineCause::Agent, "Agent node"),
            (ToolPipelineCause::NestedAgents, "another Agent"),
            (
                ToolPipelineCause::InSavedPipeline,
                "Agent node of the saved pipeline",
            ),
        ] {
            let refusal = PipelineConfigurationError::FanoutChildUnsupported {
                node: "asker/release-agent".to_owned(),
                refusal: FanoutChildRefusal::AgentToolPipeline(cause),
            };
            let diagnostic = refusal.to_string();
            assert!(diagnostic.contains("asker/release-agent"), "{diagnostic}");
            assert!(diagnostic.contains(named), "{diagnostic}");
            let error = crate::agents::runtime::pipeline_configuration_assembly_error(
                &refusal,
                "the stored pipeline could not be compiled",
            );
            assert_eq!(
                error
                    .cause()
                    .map(crate::agents::runtime::NativeAgentAssemblyCause::code),
                Some(elitea_faults::codes::GRAPH_FANOUT_AGENT_TOOL_PIPELINE_UNSUPPORTED.as_str())
            );
            let kind = assembly_failure(&error);
            assert_eq!(kind, RuntimeFailureKind::FanoutAgentToolPipelineUnsupported);
            let (_, message, retryable) = runtime_error_policy(kind);
            assert_eq!(message, FANOUT_AGENT_TOOL_PIPELINE_UNSUPPORTED_MESSAGE);
            assert!(!message.contains("release-agent"), "data-free text");
            assert!(!retryable);
        }
    }

    /// A saved child pipeline holding a Parallel (FU-249) ends as the
    /// registered deployment message, never the generic unsupported one.
    #[test]
    fn a_parallel_in_a_saved_child_pipeline_ends_as_the_registered_deployment_message() {
        use crate::agents::graph::compiler::{FanoutChildRefusal, PipelineConfigurationError};
        use crate::protocol::output::{
            PIPELINE_NODE_TYPE_NOT_AVAILABLE_MESSAGE, runtime_error_policy,
        };

        let error = crate::agents::runtime::pipeline_configuration_assembly_error(
            &PipelineConfigurationError::FanoutChildUnsupported {
                node: "inner_call/gather".to_owned(),
                refusal: FanoutChildRefusal::ContainsParallel,
            },
            "the stored pipeline could not be compiled",
        );
        let kind = assembly_failure(&error);
        assert_eq!(kind, RuntimeFailureKind::PipelineNodeTypeNotAvailable);
        let (_, message, retryable) = runtime_error_policy(kind);
        assert_eq!(message, PIPELINE_NODE_TYPE_NOT_AVAILABLE_MESSAGE);
        assert!(!retryable);
    }

    /// A Parallel branch that names a node kind no branch can run (a state modifier;
    /// Agent and LLM nodes are branches) is refused at assembly with the same
    /// registered message, never the generic one.
    #[test]
    fn an_unadmitted_parallel_branch_kind_ends_as_the_registered_deployment_message() {
        use crate::agents::graph::compiler::PipelineDefinition;
        use crate::protocol::output::{
            PIPELINE_NODE_TYPE_NOT_AVAILABLE_MESSAGE, runtime_error_policy,
        };

        let refusal = PipelineDefinition::from_yaml(
            "state:\n  answer: str\n  joined: list\nentry_point: gather\nnodes:\n  - id: gather\n    type: parallel\n    branches: [{id: one, node: ask}, {id: two, node: other}]\n    max_concurrency: 2\n    wait: all\n    output: [joined]\n    transition: END\n  - id: ask\n    type: state_modifier\n    template: 'x'\n    output: [answer]\n  - id: other\n    type: llm\n    output: [answer]\n",
        )
        .err()
        .expect("a state modifier branch is refused");
        assert_eq!(refusal.code(), "graph.fanout.child_kind_unsupported");
        assert!(refusal.to_string().contains("node ask "), "{refusal}");
        let error = crate::agents::runtime::pipeline_configuration_assembly_error(
            &refusal,
            "the stored pipeline could not be compiled",
        );
        let kind = assembly_failure(&error);
        assert_eq!(kind, RuntimeFailureKind::PipelineNodeTypeNotAvailable);
        let (_, message, retryable) = runtime_error_policy(kind);
        assert_eq!(message, PIPELINE_NODE_TYPE_NOT_AVAILABLE_MESSAGE);
        assert!(!retryable);
    }

    /// FU-244: every composition bound violation ends as the one registered, data-free
    /// composition message, whatever coarse code the bound reported; an unrelated
    /// unsupported capability keeps the generic terminal.
    #[test]
    fn composition_bound_violations_end_as_the_registered_composition_message() {
        use crate::agents::application_tools::{bound, composition_bound};
        use crate::protocol::output::{
            APPLICATION_COMPOSITION_INVALID_MESSAGE, runtime_error_policy,
        };

        for (code, detail) in [
            (
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                bound::CYCLE,
            ),
            (
                NativeAgentAssemblyErrorCode::ResourceExhausted,
                bound::AGENT_TIERS,
            ),
            (
                NativeAgentAssemblyErrorCode::ResourceExhausted,
                bound::PIPELINE_DEPTH,
            ),
            (
                NativeAgentAssemblyErrorCode::UnsupportedCapability,
                bound::ORDINARY_GRAPH_SCOPES,
            ),
            (
                NativeAgentAssemblyErrorCode::ResourceExhausted,
                bound::APPLICATION_HOPS,
            ),
            (
                NativeAgentAssemblyErrorCode::ResourceExhausted,
                bound::CHECKPOINT_PATHS,
            ),
            (
                NativeAgentAssemblyErrorCode::UnsupportedCapability,
                bound::STATIC_PAUSE_UNDER_GRAPH_ROOT,
            ),
        ] {
            let error = composition_bound(NativeAgentAssemblyError::new(code, "bound"), detail);
            let kind = assembly_failure(&error);
            assert_eq!(
                kind,
                RuntimeFailureKind::ApplicationCompositionInvalid,
                "{detail}"
            );
            let (wire, message, retryable) = runtime_error_policy(kind);
            assert_eq!(
                wire,
                crate::protocol::elitea::runtime::v1::RuntimeErrorCodeV1::UnsupportedCapability
            );
            assert_eq!(message, APPLICATION_COMPOSITION_INVALID_MESSAGE);
            // Main refuses a terminal whose safe message exceeds 256 bytes.
            assert!(message.len() <= 256);
            assert!(!retryable);
        }
        // The byte budget has its own terminal: Main cannot check it at save time.
        let too_large = crate::agents::application_tools::composition_size();
        let kind = assembly_failure(&too_large);
        assert_eq!(kind, RuntimeFailureKind::ApplicationCompositionTooLarge);
        let (_, message, retryable) = runtime_error_policy(kind);
        assert_eq!(
            message,
            crate::protocol::output::APPLICATION_COMPOSITION_TOO_LARGE_MESSAGE
        );
        assert!(message.len() <= 256);
        assert!(!retryable);
        let unavailable = NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::UnsupportedCapability,
            "unavailable",
        );
        assert_eq!(
            assembly_failure(&unavailable),
            RuntimeFailureKind::UnsupportedCapability
        );
    }

    #[test]
    fn pipeline_bound_refusals_end_as_the_agent_settings_message() {
        use crate::agents::graph::compiler::PipelineDefinition;
        use crate::protocol::InputLimitField;
        use crate::protocol::output::runtime_error_policy;

        let mut nodes = String::from("entry_point: n0\nnodes:\n");
        for n in 0..129 {
            std::fmt::Write::write_fmt(
                &mut nodes,
                format_args!("  - id: n{n}\n    type: state_modifier\n    transition: END\n"),
            )
            .expect("write to string");
        }
        let Err(configuration) = PipelineDefinition::from_yaml(&nodes) else {
            panic!("129 nodes were admitted");
        };
        let error = crate::agents::runtime::pipeline_configuration_assembly_error(
            &configuration,
            "fixture",
        );
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::AgentSettingsLimit
        );
        assert!(!error.retryable());
        let kind = assembly_failure(&error);
        assert_eq!(
            kind,
            RuntimeFailureKind::ExecutionInputFieldLimit(InputLimitField::AgentSettings)
        );
        let (_, message, retryable) = runtime_error_policy(kind);
        assert_eq!(message, InputLimitField::AgentSettings.safe_message());
        assert!(!retryable);

        let Err(configuration) = PipelineDefinition::from_yaml(
            "entry_point: 1.5\nnodes:\n  - id: a\n    type: state_modifier\n",
        ) else {
            panic!("a float id was admitted");
        };
        let error = crate::agents::runtime::pipeline_configuration_assembly_error(
            &configuration,
            "fixture",
        );
        assert_eq!(
            assembly_failure(&error),
            RuntimeFailureKind::PipelineDefinitionInvalid
        );
        assert_eq!(
            error.cause().map(NativeAgentAssemblyCause::code),
            Some("graph.pipeline.invalid_identifier")
        );
    }

    /// Issue #4245: each of the four reported shapes ends the run with the
    /// definition failure, and its line names the node or variable and why.
    #[test]
    fn a_refused_definition_names_the_node_or_variable_and_the_reason() {
        use crate::agents::graph::compiler::PipelineDefinition;

        let base = |state: &str, mapping: &str, input: &str, output: &str| {
            format!(
                "state:\n  text: {{type: str, value: hello}}\n  out: {{type: str}}\n{state}entry_point: echo\nnodes:\n- id: echo\n  type: llm\n  input: [{input}]\n  input_mapping:\n    system: {{type: fixed, value: Repeat the text.}}\n    task: {{type: fstring, value: 'Text: {{text}}'}}\n{mapping}  output: [{output}]\n  transition: END\n"
            )
        };
        assert!(PipelineDefinition::from_yaml(&base("", "", "text", "out")).is_ok());
        for (yaml, line) in [
            (
                base("  extra: {type: dict, value: ''}\n", "", "text", "out"),
                "state variable \"extra\": the default value is not of the type dict.",
            ),
            (
                base(
                    "",
                    "    page_title: {type: fixed, value: null}\n",
                    "text",
                    "out",
                ),
                "node \"echo\": the LLM input mapping contains an unsupported field.",
            ),
            (
                base("", "", "text, not_declared", "out"),
                "node \"echo\": the input \"not_declared\" is not declared in the pipeline state.",
            ),
            (
                base("", "", "text", "not_declared_out"),
                "node \"echo\": the output \"not_declared_out\" is not declared in the pipeline state.",
            ),
            (
                "entry_point: a\nnodes: [\n".to_owned(),
                "the pipeline YAML is malformed at line",
            ),
        ] {
            let Err(refusal) = PipelineDefinition::from_yaml(&yaml) else {
                panic!("admitted: {yaml}");
            };
            let error =
                crate::agents::runtime::pipeline_configuration_assembly_error(&refusal, "fixture");
            assert_eq!(
                assembly_failure(&error),
                RuntimeFailureKind::PipelineDefinitionInvalid
            );
            let detail = error.author_detail().expect("a line for the author");
            assert!(detail.starts_with(line), "{detail}");
        }
    }

    #[test]
    fn an_approved_call_that_may_have_started_fails_with_the_recovery_refused_reason() {
        let error = crate::agents::direct_hitl::assembly_error(
            &crate::agents::direct_hitl::DirectHitlError::new(
                crate::agents::direct_hitl::DirectHitlErrorCode::MayHaveStarted,
            ),
            "fixture",
        );
        let kind = assembly_failure(&error);
        assert_eq!(kind, RuntimeFailureKind::RecoveryRefused);
        assert!(kind.safe_message().contains("may have started"));
        assert!(kind.safe_message().contains("not repeated"));
        assert_eq!(
            crate::protocol::output::model_failure(Some(
                crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE
            )),
            RuntimeFailureKind::RecoveryRefused
        );
        // Other direct-HITL refusals keep their own kind and a typed cause.
        let stale = crate::agents::direct_hitl::assembly_error(
            &crate::agents::direct_hitl::DirectHitlError::new(
                crate::agents::direct_hitl::DirectHitlErrorCode::StaleDecision,
            ),
            "fixture",
        );
        assert_eq!(assembly_failure(&stale), RuntimeFailureKind::InvalidInput);
    }

    #[test]
    fn assembly_failures_keep_the_canonical_terminal_kind() {
        for (code, expected) in [
            (
                NativeAgentAssemblyErrorCode::InvalidInput,
                RuntimeFailureKind::InvalidInput,
            ),
            (
                NativeAgentAssemblyErrorCode::UnsupportedCapability,
                RuntimeFailureKind::UnsupportedCapability,
            ),
            (
                NativeAgentAssemblyErrorCode::ResourceExhausted,
                RuntimeFailureKind::ResourceExhausted,
            ),
            (
                NativeAgentAssemblyErrorCode::AuthorizationFailed,
                RuntimeFailureKind::AuthorizationFailed,
            ),
            (
                NativeAgentAssemblyErrorCode::DependencyUnavailable,
                RuntimeFailureKind::DependencyUnavailable,
            ),
            (
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                RuntimeFailureKind::Internal,
            ),
            (
                NativeAgentAssemblyErrorCode::InvalidResult,
                RuntimeFailureKind::Internal,
            ),
        ] {
            let error = NativeAgentAssemblyError::new(code, "fixture");
            assert_eq!(assembly_failure(&error), expected);
        }
    }
}

#[cfg(test)]
mod pause_accumulator_tests {
    use super::{AgentPauseAccumulator, NodeEventV1, pause_metadata};

    fn pause_event_for_test(
        event_type: &str,
        response_metadata: &serde_json::Value,
    ) -> NodeEventV1 {
        NodeEventV1 {
            r#type: event_type.to_owned(),
            stream_id: Some("stream-1".to_owned()),
            message_id: Some("message-1".to_owned()),
            content: serde_json::to_vec("Pause required").unwrap(),
            sio_event: Some("agent_response".to_owned()),
            execution_generation: Some("gen-1".to_owned()),
            response_metadata: serde_json::to_vec(response_metadata).unwrap(),
            ..NodeEventV1::default()
        }
    }

    #[test]
    fn pause_accumulator_preserves_application_details_across_authorization_and_mixed_pauses() {
        let app_details = serde_json::json!({
            "version_details": {"agent_type": "pipeline"}
        });

        let mut auth_only = AgentPauseAccumulator::default();
        assert!(
            auth_only
                .observe(&pause_event_for_test(
                    "mcp_authorization_required",
                    &serde_json::json!({
                        "thread_id": "thread-1",
                        "interrupt_id": "auth-1",
                        "server_url": "https://mcp.example.invalid/v1/mcp",
                        "application_details": app_details,
                    }),
                ))
                .unwrap()
        );
        let auth_terminal = auth_only.finish().unwrap();
        let auth_meta = pause_metadata(&auth_terminal.event).unwrap();
        assert_eq!(
            auth_meta.get("application_details"),
            Some(&app_details),
            "authorization-only pause must preserve application_details"
        );
        assert!(
            auth_meta["authorization_requests"][0]
                .get("application_details")
                .is_none(),
            "authorization card itself must not carry application_details"
        );

        let mut mixed_from_hitl = AgentPauseAccumulator::default();
        assert!(
            mixed_from_hitl
                .observe(&pause_event_for_test(
                    "agent_hitl_interrupt",
                    &serde_json::json!({
                        "thread_id": "thread-1",
                        "hitl_interrupt": {"interrupt_id": "hitl-1", "type": "hitl"},
                        "hitl_interrupts": [{"interrupt_id": "hitl-1", "type": "hitl"}],
                        "application_details": app_details,
                    }),
                ))
                .unwrap()
        );
        assert!(
            mixed_from_hitl
                .observe(&pause_event_for_test(
                    "mcp_authorization_required",
                    &serde_json::json!({
                        "thread_id": "thread-1",
                        "interrupt_id": "auth-1",
                        "server_url": "https://mcp.example.invalid/v1/mcp",
                    }),
                ))
                .unwrap()
        );
        let mixed_terminal = mixed_from_hitl.finish().unwrap();
        let mixed_meta = pause_metadata(&mixed_terminal.event).unwrap();
        assert_eq!(
            mixed_meta.get("application_details"),
            Some(&app_details),
            "mixed pause must fall back to hitl application_details when authorization event omits it"
        );
    }

    #[test]
    fn pause_accumulator_strips_application_details_from_mixed_auth_cards() {
        let app_details = serde_json::json!({
            "version_details": {"agent_type": "pipeline"}
        });
        let mut mixed_from_auth = AgentPauseAccumulator::default();
        assert!(
            mixed_from_auth
                .observe(&pause_event_for_test(
                    "agent_hitl_interrupt",
                    &serde_json::json!({
                        "thread_id": "thread-1",
                        "hitl_interrupt": {"interrupt_id": "hitl-1", "type": "hitl"},
                        "hitl_interrupts": [{"interrupt_id": "hitl-1", "type": "hitl"}],
                    }),
                ))
                .unwrap()
        );
        assert!(
            mixed_from_auth
                .observe(&pause_event_for_test(
                    "mcp_authorization_required",
                    &serde_json::json!({
                        "thread_id": "thread-1",
                        "interrupt_id": "auth-1",
                        "server_url": "https://mcp.example.invalid/v1/mcp",
                        "application_details": app_details,
                    }),
                ))
                .unwrap()
        );
        let mixed_auth_terminal = mixed_from_auth.finish().unwrap();
        let mixed_auth_meta = pause_metadata(&mixed_auth_terminal.event).unwrap();
        assert_eq!(
            mixed_auth_meta.get("application_details"),
            Some(&app_details),
            "mixed pause must preserve application_details from authorization event"
        );
        assert!(
            mixed_auth_meta["authorization_requests"][0]
                .get("application_details")
                .is_none(),
            "mixed pause authorization card itself must not carry application_details"
        );
    }
}
