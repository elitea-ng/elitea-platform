//! Durable claim routing for direct external-MCP toolkit reads.

use std::fmt;
use std::sync::Arc;

use crate::protocol::ProtocolError;
use crate::protocol::command::VerifiedToolkitExecuteReadCommand;
use crate::protocol::control::{
    AcceptedAgentClaim, AcceptedTerminalClaimRecovery, AgentClaimDecision, AgentControlClient,
    AgentControlError, AgentOutputRecovery, RecoveredProgress,
};
use crate::protocol::elitea::runtime::v1::{ExecutionOutputFrameV1, execution_output_frame_v1};
use crate::protocol::output::validate_restored_toolkit_execute_read_output_frame;
use crate::spool::ExecutionSpoolIdentity;
use crate::transport::ControlRpc;
use crate::transport::command_bus::{
    CommandBusError, CommandDelivery, CommandRetirementClient, CommandRetirer,
};

#[derive(Debug)]
pub(super) enum ToolkitDeliveryError {
    Control(AgentControlError),
    Retirement(CommandBusError),
}

impl ToolkitDeliveryError {
    pub(super) const fn code(&self) -> &'static str {
        match self {
            Self::Control(error) if error.retryable() => "toolkit_delivery.control_unavailable",
            Self::Control(_) => "toolkit_delivery.control_rejected",
            Self::Retirement(error) => error.code(),
        }
    }

    pub(super) const fn retryable(&self) -> bool {
        match self {
            Self::Control(error) => error.retryable(),
            Self::Retirement(error) => error.retryable(),
        }
    }
}

impl fmt::Display for ToolkitDeliveryError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Control(error) => error.fmt(formatter),
            Self::Retirement(error) => error.fmt(formatter),
        }
    }
}

impl std::error::Error for ToolkitDeliveryError {}

impl From<AgentControlError> for ToolkitDeliveryError {
    fn from(value: AgentControlError) -> Self {
        Self::Control(value)
    }
}

impl From<CommandBusError> for ToolkitDeliveryError {
    fn from(value: CommandBusError) -> Self {
        Self::Retirement(value)
    }
}

pub(super) struct FreshToolkitDelivery {
    delivery: CommandDelivery,
    verified: VerifiedToolkitExecuteReadCommand,
    claim: AcceptedAgentClaim,
}

#[cfg(test)]
pub(super) fn test_fresh_toolkit_delivery(
    delivery: CommandDelivery,
    verified: VerifiedToolkitExecuteReadCommand,
    claim: AcceptedAgentClaim,
) -> FreshToolkitDelivery {
    FreshToolkitDelivery {
        delivery,
        verified,
        claim,
    }
}

impl FreshToolkitDelivery {
    pub(super) fn spool_identity(&self) -> ExecutionSpoolIdentity {
        let command = self.verified.command();
        ExecutionSpoolIdentity {
            tenant_id: command.tenant_id.clone(),
            resource_project_id: command.resource_project_id.clone(),
            projection_project_id: command.projection_project_id.clone(),
            command_id: command.command_id.clone(),
            execution_id: command.execution_id.clone(),
            generation: command.generation,
            producer_id: self.claim.producer_id().to_owned(),
        }
    }

    pub(super) fn matches_output_transport(&self, workload: &str, producer: &str) -> bool {
        self.claim.matches_output_transport(workload, producer)
    }

    pub(super) fn matches_output_identity(&self, frame: &ExecutionOutputFrameV1) -> bool {
        self.claim.matches_output_identity(frame.identity.as_ref())
    }

    pub(super) fn matches_output_binding(&self, frame: &ExecutionOutputFrameV1) -> bool {
        self.claim.matches_output_binding(
            frame.identity.as_ref(),
            frame.fence.as_ref(),
            frame.claim_handoff_watermark,
        )
    }

    pub(super) fn validate_output_frame(
        &self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<(), ProtocolError> {
        validate_restored_toolkit_execute_read_output_frame(&self.verified, frame)?;
        if let Some(execution_output_frame_v1::Payload::ToolkitExecuteRead(result)) =
            frame.payload.as_ref()
            && !self
                .claim
                .matches_toolkit_execute_read_result_binding(result)
        {
            return Err(ProtocolError::InvalidInput(
                "the restored direct toolkit output is malformed",
            ));
        }
        let matches = match frame.payload.as_ref() {
            Some(execution_output_frame_v1::Payload::ToolkitCallTool(result)) => {
                self.claim.matches_toolkit_call_tool_result_binding(result)
            }
            Some(execution_output_frame_v1::Payload::ToolkitAvailableTools(result)) => self
                .claim
                .matches_toolkit_available_tools_result_binding(result),
            Some(execution_output_frame_v1::Payload::ConfigurationValidation(result)) => self
                .claim
                .matches_configuration_validation_result_binding(result),
            Some(execution_output_frame_v1::Payload::IndexIngest(result)) => {
                self.claim.matches_index_ingest_result_binding(result)
            }
            _ => true,
        };
        if !matches {
            return Err(ProtocolError::InvalidInput(
                "the restored toolkit input binding is malformed",
            ));
        }
        Ok(())
    }

    /// How this claim treats a restored nonterminal index frame, and Main's
    /// handoff watermark it is judged against (#2041).
    pub(super) fn recovered_progress(
        &self,
        frame: &ExecutionOutputFrameV1,
    ) -> (Option<RecoveredProgress>, u64) {
        (
            self.claim.recovered_progress(frame),
            self.claim.claim_handoff_watermark(),
        )
    }

    pub(super) fn terminal_replacement(
        &self,
        previous: &ExecutionOutputFrameV1,
        now_unix_millis: i64,
    ) -> Result<ExecutionOutputFrameV1, ProtocolError> {
        self.claim
            .toolkit_terminal_replacement(&self.verified, previous, now_unix_millis)
    }

    pub(super) fn into_parts(
        self,
    ) -> (
        CommandDelivery,
        VerifiedToolkitExecuteReadCommand,
        AcceptedAgentClaim,
    ) {
        (self.delivery, self.verified, self.claim)
    }

    pub(super) fn into_terminal_parts(
        self,
    ) -> (
        CommandDelivery,
        VerifiedToolkitExecuteReadCommand,
        AcceptedTerminalClaimRecovery,
    ) {
        (
            self.delivery,
            self.verified,
            self.claim.into_terminal_recovery(),
        )
    }
}

pub(super) struct ToolkitOutputRecoveryDelivery {
    delivery: CommandDelivery,
    verified: VerifiedToolkitExecuteReadCommand,
    recovery: AgentOutputRecovery,
}

impl ToolkitOutputRecoveryDelivery {
    pub(super) const fn recovery(&self) -> &AgentOutputRecovery {
        &self.recovery
    }

    pub(super) fn matches_output_transport(&self, workload: &str, producer: &str) -> bool {
        self.recovery.matches_output_transport(workload, producer)
    }

    /// The restored nonterminal index frame, validated against the command,
    /// and how this recovery claim treats it, with Main's handoff watermark.
    pub(super) fn recovered_progress(
        &self,
        frame: &ExecutionOutputFrameV1,
    ) -> Result<(Option<RecoveredProgress>, u64), ProtocolError> {
        validate_restored_toolkit_execute_read_output_frame(&self.verified, frame)?;
        Ok((
            self.recovery.recovered_progress(frame),
            self.recovery.claim_handoff_watermark(),
        ))
    }

    pub(super) fn spool_identity(&self) -> ExecutionSpoolIdentity {
        let command = self.verified.command();
        ExecutionSpoolIdentity {
            tenant_id: command.tenant_id.clone(),
            resource_project_id: command.resource_project_id.clone(),
            projection_project_id: command.projection_project_id.clone(),
            command_id: command.command_id.clone(),
            execution_id: command.execution_id.clone(),
            generation: command.generation,
            producer_id: self.recovery.producer_id().to_owned(),
        }
    }

    pub(super) fn into_parts(
        self,
    ) -> (
        CommandDelivery,
        VerifiedToolkitExecuteReadCommand,
        AgentOutputRecovery,
    ) {
        (self.delivery, self.verified, self.recovery)
    }
}

pub(super) enum ToolkitDeliveryRoute {
    Fresh(Box<FreshToolkitDelivery>),
    OutputRecovery(Box<ToolkitOutputRecoveryDelivery>),
    RetryLaterNoAck,
    Completed,
}

pub(super) struct ToolkitDeliveryRouter<R, C> {
    control: Arc<AgentControlClient<R>>,
    retirer: Arc<CommandRetirer<C>>,
}

impl<R, C> ToolkitDeliveryRouter<R, C> {
    pub(super) const fn new(
        control: Arc<AgentControlClient<R>>,
        retirer: Arc<CommandRetirer<C>>,
    ) -> Self {
        Self { control, retirer }
    }
}

impl<R, C> ToolkitDeliveryRouter<R, C>
where
    R: ControlRpc,
    C: CommandRetirementClient,
{
    pub(super) async fn route(
        &self,
        delivery: CommandDelivery,
        verified: VerifiedToolkitExecuteReadCommand,
        now_unix_millis: i64,
    ) -> Result<ToolkitDeliveryRoute, ToolkitDeliveryError> {
        let decision = self
            .control
            .claim_toolkit_execute_read_delivery(&verified, now_unix_millis)
            .await;
        // ADR-0058 E8.9, E8.16e: claims, claim failures and the queue wait by
        // route, as for an agent command (agent_delivery.rs).
        crate::metrics::record_claim(
            crate::metrics::claim_record(&decision, |decision| {
                matches!(decision, AgentClaimDecision::Accepted(_))
            }),
            delivery.coordinates().route(),
            &delivery.coordinates().reply,
            now_unix_millis,
        );
        match decision? {
            AgentClaimDecision::Accepted(claim) => Ok(ToolkitDeliveryRoute::Fresh(Box::new(
                FreshToolkitDelivery {
                    delivery,
                    verified,
                    claim: *claim,
                },
            ))),
            AgentClaimDecision::ActiveLeaseNoAck(recovery)
            | AgentClaimDecision::RecoverRunningNoAck(recovery)
            | AgentClaimDecision::RecoverAmbiguousInvocationNoAck(recovery) => Ok(
                ToolkitDeliveryRoute::OutputRecovery(Box::new(ToolkitOutputRecoveryDelivery {
                    delivery,
                    verified,
                    recovery,
                })),
            ),
            AgentClaimDecision::RetryLaterNoAck(_) => Ok(ToolkitDeliveryRoute::RetryLaterNoAck),
            AgentClaimDecision::SettledAck(authority)
            | AgentClaimDecision::ObsoleteAck(authority)
            | AgentClaimDecision::RetiredAck(authority) => {
                self.retirer
                    .retire_toolkit_execute_read_command(delivery, &verified, authority.into())
                    .await?;
                Ok(ToolkitDeliveryRoute::Completed)
            }
            AgentClaimDecision::RecoverTerminalAck(recovery) => {
                let receipt = self
                    .control
                    .prepare_recovered_agent_settlement(recovery)
                    .await?;
                self.retirer
                    .retire_toolkit_execute_read_command(delivery, &verified, receipt.into())
                    .await?;
                Ok(ToolkitDeliveryRoute::Completed)
            }
            AgentClaimDecision::RecoverSettlement(receipt) => {
                self.retirer
                    .retire_toolkit_execute_read_command(delivery, &verified, receipt.into())
                    .await?;
                Ok(ToolkitDeliveryRoute::Completed)
            }
        }
    }
}
