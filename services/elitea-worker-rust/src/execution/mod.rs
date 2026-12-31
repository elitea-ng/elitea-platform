//! Shared durable execution coordination.

mod agent_coordinator;
pub mod agent_delivery;
mod agent_delivery_processor;
mod agent_invocation;
pub mod agent_lease;
pub mod agent_preparation;
mod checkpoint_recovery;
pub(crate) mod command_delivery;
mod configuration_validation;
pub(crate) mod delta_batch;
mod execution_delivery_processor;
pub(crate) mod fanout_decisions;
mod governed_direct;
pub mod invocation_admission;
mod invocation_supervisor;
mod native_agent_lifecycle;
/// The terminal a refused assembly maps to, for the reclaim proofs.
#[cfg(test)]
pub(crate) use native_agent_lifecycle::assembly_failure;
mod node_recovery;
pub mod output_delivery;
pub(crate) mod production;
mod run_step_events;
pub mod signal_publisher;
mod toolkit_delivery;
mod toolkit_delivery_processor;
mod toolkit_output;
mod toolkit_progress;

#[cfg(test)]
mod agent_lease_tests;
#[cfg(test)]
mod agent_preparation_tests;
#[cfg(test)]
mod command_delivery_tests;
#[cfg(test)]
mod invocation_admission_tests;
#[cfg(test)]
mod invocation_supervisor_tests;
#[cfg(test)]
mod nats_live_tests;
#[cfg(test)]
mod output_delivery_tests;
#[cfg(test)]
mod toolkit_delivery_processor_tests;
#[cfg(test)]
mod toolkit_output_tests;
#[cfg(test)]
mod toolkit_progress_tests;

pub use agent_delivery::{
    AgentDeliveryCompletion, AgentDeliveryCompletionKind, AgentDeliveryError, AgentDeliveryRoute,
    AgentDeliveryRouteKind, AgentDeliveryRouter, FreshAgentDelivery, OutputRecoveryAgentDelivery,
};
pub use agent_lease::{
    ClaimLeaseActivation, ClaimLeaseError, ClaimLeaseErrorCode, ClaimLeaseMonitor,
    ClaimLeaseMonitorConfig, SystemUnixMillisClock, UnixMillisClock,
};
pub use agent_preparation::{
    AgentPreparationConfig, AgentPreparationError, AgentPreparationErrorCode,
    AgentPreparationOutcome, PreInvocationTerminalCause, PreparedAgentInvocation,
    prepare_fresh_agent_invocation,
};
pub use invocation_admission::{
    InvocationAdmission, InvocationAdmissionConfig, InvocationAdmissionError,
    InvocationAdmissionErrorCode, InvocationReservation,
};
pub use output_delivery::{
    AcceptedTerminalOutputRecovery, AcceptedTerminalRecoveryCompletion, AgentOutputPreflight,
    AgentOutputPreflightError, AgentOutputPreflightKind, AgentOutputPreflightOutcome,
    AgentOutputRecoveryRequiredKind, AgentOutputRecoveryRequiredNoAck, AgentTerminalRecoveryConfig,
    AgentTerminalRecoveryError, EmptyAgentOutput,
};
