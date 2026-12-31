use elitea_agent_runtime::run_caps::RunCap;
use prost::Message;
use ring::digest;

use crate::agents::result::{BoundAgentExecutionResult, validate_agent_execution_result};
use crate::toolkits::DelegatedAuthorizationRequirement;

use super::command::{
    ToolkitCommandKind, VerifiedAgentCommand, VerifiedExecutionCommand,
    VerifiedToolkitExecuteReadCommand,
};
use super::node_event::encode_current_node_event_json;
use super::{
    ProtocolError,
    elitea::runtime::v1::{
        AgentExecutionResultV1, ConfigurationValidationResultV1, DigestAlgorithmV1, DigestV1,
        ExecutionFenceV1, ExecutionIdentityV1, ExecutionOutcomeV1, ExecutionOutputEventTypeV1,
        ExecutionOutputFrameV1, IndexIngestCommandV1, IndexIngestInputBindingV1,
        IndexIngestResultV1, IndexIngestStatusV1, IndexIngestSummaryV1, IndexIngestTerminalStateV1,
        NodeEventV1, RuntimeErrorCodeV1, RuntimeErrorV1, SettlementProposalV1,
        ToolkitAuthorizationRequiredV1, ToolkitAvailableToolsResultV1, ToolkitCallToolCommandV1,
        ToolkitCallToolResultV1, ToolkitCallToolStatusV1, ToolkitCallToolSummaryV1,
        ToolkitDiscoveryCauseV1, ToolkitExecuteReadResultV1, execution_output_frame_v1,
        worker_command_v1,
    },
};

pub const OUTPUT_SCHEMA_REVISION: &str = "elitea.runtime.execution-output.v1";
pub const MAX_OUTPUT_FRAME_BYTES: usize = 64 * 1024;

const MAX_SAFE_STRING_BYTES: usize = 256;
const MAX_TOOLKIT_IDENTITY_BYTES: usize = 1024;
const MAX_TOOLKIT_EXECUTE_READ_RESULT_BYTES: usize = 48 * 1024;
const MAX_TOOLKIT_DISCOVERY_RESULT_BYTES: u64 = 1024 * 1024;
const MAX_TOOLKIT_AUTH_METADATA_BYTES: usize = 16 * 1024;
const MAX_TOOLKIT_AUTH_URL_BYTES: usize = 4096;
pub(crate) const TOOLKIT_AUTHORIZATION_REQUIRED_MESSAGE: &str =
    "Authorization is required to run this tool.";

/// The budget that refused a model call (#6732). The gateway names it in its
/// 402 refusal; `Unknown` covers a refusal that did not say. `Provider` is a
/// refusal by the model provider's own quota or billing (#4904): no budget of
/// this platform refused the call.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ModelBudgetScope {
    Unknown,
    Project,
    Member,
    Provider,
}

/// The terminal a Main that does not advertise `discovery_cause` accepts
/// (#4053): a failed listing is the plain registered `DependencyUnavailable`
/// failure, with no typed cause.
pub(crate) fn terminal_without_discovery_cause(
    terminal: ToolkitExecuteReadTerminalOutput,
    main_reads_cause: bool,
) -> ToolkitExecuteReadTerminalOutput {
    match terminal {
        ToolkitExecuteReadTerminalOutput::DiscoveryFailure(_) if !main_reads_cause => {
            ToolkitExecuteReadTerminalOutput::Failure(RuntimeFailureKind::DependencyUnavailable)
        }
        other => other,
    }
}

/// The terminal in the shape THIS claim's Main reads. A Main that advertised
/// `toolkit_typed_refusals` gets the typed refusals as they are. An older
/// Main refuses statuses it does not know (and the run would never settle),
/// so it gets the round-1 shapes: `EFFECT_REFUSED` / `POLICY_REFUSED` as
/// `UNKNOWN_TOOL` with the same fixed sentence, and the run-credentials
/// failure as the generic `AUTHORIZATION_FAILED`.
pub(crate) fn terminal_for_main(
    terminal: ToolkitExecuteReadTerminalOutput,
    typed_refusals: bool,
) -> ToolkitExecuteReadTerminalOutput {
    if typed_refusals {
        return terminal;
    }
    match terminal {
        ToolkitExecuteReadTerminalOutput::CallTool(mut result) => {
            if let Some(summary) = result.result_summary.as_mut()
                && matches!(
                    ToolkitCallToolStatusV1::try_from(summary.status),
                    Ok(ToolkitCallToolStatusV1::EffectRefused
                        | ToolkitCallToolStatusV1::PolicyRefused
                        | ToolkitCallToolStatusV1::SensitiveRefused)
                )
            {
                summary.status = ToolkitCallToolStatusV1::UnknownTool as i32;
            }
            ToolkitExecuteReadTerminalOutput::CallTool(result)
        }
        ToolkitExecuteReadTerminalOutput::Failure(
            RuntimeFailureKind::ToolkitRunAuthorizationFailed,
        ) => ToolkitExecuteReadTerminalOutput::Failure(RuntimeFailureKind::AuthorizationFailed),
        other => other,
    }
}

/// Main's `ToolkitRunCredentialsRefusedMessage`.
pub(crate) const TOOLKIT_RUN_AUTHORIZATION_FAILED_MESSAGE: &str =
    "The platform could not authorize this tool run's credentials or context.";

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum RuntimeFailureKind {
    UnsupportedCapability,
    IncompatibleVersion,
    InvalidInput,
    ResourceExhausted,
    ExecutionInputLimit,
    ExecutionInputFieldLimit(super::InputLimitField),
    OutputProjectionLimit,
    PipelineInputInvalid,
    PipelineChildInputTypeInvalid,
    PipelineNodeTypeNotAvailable,
    /// FU-244: the saved composition breaks a bound (cycle, nesting, scopes, budgets, a pause
    /// a pipeline root cannot continue). Authoring error, refused before any model call.
    ApplicationCompositionInvalid,
    /// FU-244: the versions a saved composition loads exceed the Worker's byte budget.
    ApplicationCompositionTooLarge,
    PipelineInputLimit,
    /// #4243: the prompt a model node renders is larger than its limit; the
    /// failure names the node, the size and the limit.
    PipelinePromptLimit,
    /// #4245: the worker refuses the saved definition; the failure names the
    /// node or state variable and the reason.
    PipelineDefinitionInvalid,
    PipelineToolUnavailable,
    PipelineToolFailed,
    /// FU-288: a fan-out (Map item or Parallel branch) failed under On Error
    /// `stop`; the node failed after the other members drained.
    FanoutMemberFailed,
    /// A Map item or Parallel branch runs a saved Agent that calls a saved
    /// pipeline, refused before the run (FU-291). Kept for restored frames;
    /// nothing sends it since FU-291 lifted the refusal.
    FanoutAgentCallsPipeline,
    /// FU-291 D5: the member's saved Agent reaches a saved pipeline tool a
    /// member cannot run durably yet (Code or an Agent node in it, or another
    /// Agent between them), refused before the run.
    FanoutAgentToolPipelineUnsupported,
    PipelineResultInvalid,
    PipelineResultLimit,
    PipelineCodeFailed,
    CodePreparationFailed,
    CodePreparationCancelled,
    CodePreparationUnconfirmed,
    /// #2969: the Code node declares a package outside the platform's Code
    /// package allowlist; refused before any preparation job started, or by
    /// the preparer (#3667).
    CodePackageNotAllowed,
    /// #3667: a package the Code node resolves differs from the integrity
    /// its author's package lock pins; preparation refused it.
    CodePackageLockMismatch,
    /// #4666: the code has an import the native Node.js runtime does not
    /// support; refused before any preparation job started.
    CodeImportRefused,
    /// #4666: the code names a package the native Node.js runtime cannot
    /// install; refused before any preparation job started.
    CodePackageRefused,
    /// W3-1: a fresh Code attempt refused before dispatch, because the run's
    /// remaining time is shorter than the Code timeout plus the observation
    /// margin. Nothing started; not retryable (the same deadline gives the
    /// same answer).
    CodeDeadlineInsufficient,
    /// W3-1 registers it, W3-2 raises it: a fan-out of Code items whose
    /// items cannot finish before the run's deadline, refused before freezing.
    FanoutDeadlineInsufficient,

    DependencyUnavailable,
    DeadlineExceeded,
    OutputContinuationExhausted,
    ModelTimeout,
    ModelRateLimited,
    ModelAccessDenied,
    ModelBudgetExhausted(ModelBudgetScope),
    ModelRequestRejected,
    /// The LLM gateway's content guardrail refused the request (input or
    /// output stage; issue #4232): its own wire code, so a caller can tell a
    /// control's refusal from a provider's rejection without reading the
    /// gateway's verdict store. Never retryable.
    ModelGuardrailBlocked,
    ModelResponseInvalid,
    /// The model's provider answered in a format the platform could not read
    /// (issue #4114): `MODEL_RESPONSE_UNREADABLE_MESSAGE` under
    /// `MODEL_RESPONSE_INVALID`, retryable like it, with the model's name
    /// after it (`model_detail`).
    ModelResponseUnreadable,
    ContextBudgetExceeded,
    ModelRequestTooLarge,
    ModelUnavailable,
    ModelProviderFailure,

    AuthorizationFailed,
    /// A synchronous tool run (`toolkit.call_tool.v1`) whose OWN credentials
    /// or context were refused: `AUTHORIZATION_FAILED` with a sentence of its
    /// own, so Main can tell it from an older worker's refusal of a tool
    /// (which sent the generic sentence for both).
    ToolkitRunAuthorizationFailed,
    Cancelled,
    /// The output plane refused a typed terminal result on its content
    /// (`RESULT_REFUSED`, ADR-0030 I1): the worker answers with this FAILED
    /// terminal instead of its result.
    ResultRefused,
    /// An approved tool call was dispatched before the run stopped and its
    /// outcome was never recorded. It may have run; it is never repeated.
    RecoveryRefused,
    /// Checkpoint recovery reached a frontier it cannot safely continue (PM-2:
    /// a saved child pipeline's stored frontier fails the recovery walk).
    /// Nothing is repeated; never retryable.
    RecoveryFrontierUnsupported,
    /// A checkpoint reclaim met a root Agent node running a saved Agent,
    /// which is not a recovery frontier (FU-323 makes it one). Sent under
    /// `RECOVERY_FRONTIER_UNSUPPORTED` with its own text; never retryable.
    RecoveryFrontierAgentStep,
    /// The run reached a run cap (ADR-0041 decision 3): `RESOURCE_EXHAUSTED`
    /// with the cap's registered message, which Main maps to `CAP_REACHED` and
    /// the cap's name. Never retryable.
    CapReached(elitea_agent_runtime::run_caps::RunCap),
    /// The final answer did not meet its output contract after one retry
    /// (ADR-0043 decision 2): `OUTPUT_CONTRACT_VIOLATION_MESSAGE` under
    /// `MODEL_RESPONSE_INVALID`, not retryable. Main shows it as
    /// `OUTPUT_CONTRACT_VIOLATION`.
    OutputContractViolation,
    Internal,
}

pub enum AgentTerminalOutput {
    Result(Box<BoundAgentExecutionResult>),
    Failure(RuntimeFailureKind),
}

pub(crate) enum ToolkitExecuteReadTerminalOutput {
    Result(Box<ToolkitExecuteReadResultV1>),
    CallTool(Box<ToolkitCallToolResultV1>),
    AvailableTools(Box<ToolkitAvailableToolsResultV1>),
    ConfigurationValidation(Box<ConfigurationValidationResultV1>),
    IndexIngest(Box<IndexIngestResultV1>),
    Failure(RuntimeFailureKind),
    /// #4053: a tool listing whose MCP server could not be reached or did not
    /// answer, with the typed cause (and the HTTP status for
    /// `HttpStatus`). On the wire it is the registered `DependencyUnavailable`
    /// failure plus the two typed fields. Main refuses frames with unknown
    /// fields, so it is sent only to a Main that advertises
    /// `runtime.toolkit_discovery_cause.v1` (`terminal_without_discovery_cause`).
    DiscoveryFailure(DiscoveryCause),
}

/// The typed cause of a failed MCP tool listing (#4053) and, for
/// `HttpStatus`, the status the server answered.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) struct DiscoveryCause {
    pub(crate) cause: ToolkitDiscoveryCauseV1,
    pub(crate) http_status: u32,
}

/// Fully validated semantic shape of one restored agent output frame.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum ValidatedAgentOutputFrameKind {
    Progress,
    Terminal,
}

/// Revalidate decrypted durable output against the exact signed command.
///
/// Spool authentication proves that bytes were written under one execution
/// key; it does not replace semantic validation. Recovery calls this before
/// trusting a payload digest, settlement proposal, or deterministic identity.
pub(crate) fn validate_restored_agent_output_frame(
    verified: &VerifiedAgentCommand,
    frame: &ExecutionOutputFrameV1,
) -> Result<ValidatedAgentOutputFrameKind, ProtocolError> {
    validate_restored_frame_identity(verified, frame)?;
    let (kind, payload_bytes, requested_outcome) =
        validate_restored_agent_payload(verified, frame)?;
    let payload_digest = sha256(&payload_bytes);
    if frame.payload_digest.as_ref() != Some(&payload_digest) {
        return Err(malformed_restored_output());
    }
    validate_restored_settlement(verified, frame, payload_digest, requested_outcome)?;
    Ok(kind)
}

/// Revalidate one terminal direct-tool frame against its authenticated
/// reference-only command. Direct executions never publish progress frames.
pub(crate) fn validate_restored_toolkit_execute_read_output_frame(
    verified: &VerifiedToolkitExecuteReadCommand,
    frame: &ExecutionOutputFrameV1,
) -> Result<(), ProtocolError> {
    validate_restored_frame_identity(verified, frame)?;
    if let Some(execution_output_frame_v1::Payload::NodeEvent(event)) = frame.payload.as_ref() {
        return validate_restored_index_progress(verified, frame, event);
    }
    let (payload_bytes, requested_outcome) = match frame.payload.as_ref() {
        Some(execution_output_frame_v1::Payload::ToolkitExecuteRead(result)) => {
            validate_toolkit_execute_read_result(verified, result)?;
            if !frame.terminal
                || frame.event_type != ExecutionOutputEventTypeV1::ToolkitExecuteReadResult as i32
                || frame.logical_output_id != verified.logical_output_id()
            {
                return Err(malformed_restored_output());
            }
            (result.encode_to_vec(), ExecutionOutcomeV1::Succeeded)
        }
        Some(execution_output_frame_v1::Payload::ToolkitCallTool(result)) => {
            let outcome = validate_toolkit_call_tool_result(verified, result)?;
            validate_toolkit_terminal_shape(
                verified,
                frame,
                ExecutionOutputEventTypeV1::ToolkitCallToolResult,
            )?;
            (result.encode_to_vec(), outcome)
        }
        Some(execution_output_frame_v1::Payload::ToolkitAvailableTools(result)) => {
            validate_toolkit_available_tools_result(verified, result)?;
            validate_toolkit_terminal_shape(
                verified,
                frame,
                ExecutionOutputEventTypeV1::ToolkitAvailableToolsResult,
            )?;
            (result.encode_to_vec(), ExecutionOutcomeV1::Succeeded)
        }
        Some(execution_output_frame_v1::Payload::ConfigurationValidation(result)) => {
            validate_configuration_validation_result(verified, result)?;
            validate_toolkit_terminal_shape(
                verified,
                frame,
                ExecutionOutputEventTypeV1::ConfigurationValidationResult,
            )?;
            (result.encode_to_vec(), ExecutionOutcomeV1::Succeeded)
        }
        Some(execution_output_frame_v1::Payload::IndexIngest(result)) => {
            let outcome = validate_index_ingest_result(verified, result)?;
            validate_toolkit_terminal_shape(
                verified,
                frame,
                ExecutionOutputEventTypeV1::IndexIngestResult,
            )?;
            (result.encode_to_vec(), outcome)
        }
        Some(execution_output_frame_v1::Payload::RuntimeError(error)) => {
            let failure = canonical_runtime_failure(error).ok_or(malformed_restored_output())?;
            if !frame.terminal
                || frame.event_type != ExecutionOutputEventTypeV1::RuntimeError as i32
                || frame.logical_output_id != verified.logical_output_id()
            {
                return Err(malformed_restored_output());
            }
            (
                error.encode_to_vec(),
                if failure == RuntimeFailureKind::Cancelled {
                    ExecutionOutcomeV1::Cancelled
                } else {
                    ExecutionOutcomeV1::Failed
                },
            )
        }
        _ => return Err(malformed_restored_output()),
    };
    let payload_digest = sha256(&payload_bytes);
    if frame.payload_digest.as_ref() != Some(&payload_digest) {
        return Err(malformed_restored_output());
    }
    validate_restored_settlement(verified, frame, payload_digest, Some(requested_outcome))
}

/// Revalidate one nonterminal `NodeEvent` of an index run (#2041). Only
/// `index.ingest.v1` publishes progress; every other direct toolkit command
/// keeps its terminal-only stream, so a `NodeEvent` restored under one of them
/// is malformed.
fn validate_restored_index_progress(
    verified: &VerifiedToolkitExecuteReadCommand,
    frame: &ExecutionOutputFrameV1,
    event: &NodeEventV1,
) -> Result<(), ProtocolError> {
    let command = verified.command();
    if verified.kind() != ToolkitCommandKind::IndexIngest
        || frame.terminal
        || frame.event_type != ExecutionOutputEventTypeV1::NodeEvent as i32
        || frame.logical_output_id
            != format!("node-event:{}:{}", command.execution_id, frame.sequence)
        || frame.settlement_proposal.is_some()
    {
        return Err(malformed_restored_output());
    }
    encode_current_node_event_json(event)?;
    if frame.payload_digest.as_ref() != Some(&sha256(&event.encode_to_vec())) {
        return Err(malformed_restored_output());
    }
    Ok(())
}

/// The one deadline rule every terminal route applies: a failure that is not a
/// cancellation becomes `DeadlineExceeded` once the signed command deadline has
/// passed.
#[must_use]
pub(crate) fn failure_after_deadline(
    failure: RuntimeFailureKind,
    now_unix_millis: i64,
    deadline_unix_millis: i64,
) -> RuntimeFailureKind {
    if failure != RuntimeFailureKind::Cancelled && now_unix_millis >= deadline_unix_millis {
        RuntimeFailureKind::DeadlineExceeded
    } else {
        failure
    }
}

/// Return the registered failure carried by an already validated terminal.
///
/// Callers use this only after [`validate_restored_agent_output_frame`] has
/// established the complete canonical frame shape. It prevents a frame-bound
/// cancellation or deadline winner from repeatedly replacing the same durable
/// terminal.
pub(crate) fn restored_terminal_failure_kind(
    frame: &ExecutionOutputFrameV1,
) -> Option<RuntimeFailureKind> {
    if !frame.terminal {
        return None;
    }
    let execution_output_frame_v1::Payload::RuntimeError(error) = frame.payload.as_ref()? else {
        return None;
    };
    canonical_runtime_failure(error)
}

/// The failure a terminal Main refused (`PROTOCOL_VIOLATION`) is replaced by
/// once (FU-290): an unregistered text becomes `Internal`; a kind newer than
/// that Main becomes the older kind it admits under the same wire code (W3-1,
/// C3). `None`: the frame is already the safest canonical failure and the
/// refusal is returned, never looped.
pub(crate) fn refused_terminal_replacement(
    frame: &ExecutionOutputFrameV1,
) -> Option<RuntimeFailureKind> {
    match restored_terminal_failure_kind(frame) {
        None => Some(RuntimeFailureKind::Internal),
        // #2227: a Main that does not admit the program's output still admits
        // the registered sentence alone, so the run ends as a Code failure.
        Some(RuntimeFailureKind::PipelineCodeFailed) if carries_code_output(frame) => {
            Some(RuntimeFailureKind::PipelineCodeFailed)
        }
        Some(kind) => kind.older_main_fallback(),
    }
}

/// A restored failure terminal which differs from this build's canonical frames
/// only in its runtime-error text (an older build spooled it).
///
/// Everything else must validate as for any restored frame: identity, fence,
/// stream, sequence shape, event type, logical output, the payload digest and
/// the settlement proposal. The error's code and retryable flag must be a
/// registered pair; only the text may be unregistered. Returns the failure kind
/// to keep: the one registered kind with that code and flag, else `Internal`.
/// A canonical frame is not accepted here; it replays exactly.
///
/// # Errors
///
/// Returns a bounded [`ProtocolError`] when anything but the text is invalid.
pub(crate) fn unrecognised_failure_terminal_kind(
    verified: &VerifiedAgentCommand,
    frame: &ExecutionOutputFrameV1,
) -> Result<RuntimeFailureKind, ProtocolError> {
    validate_restored_frame_identity(verified, frame)?;
    let Some(execution_output_frame_v1::Payload::RuntimeError(error)) = frame.payload.as_ref()
    else {
        return Err(malformed_restored_output());
    };
    let payload_digest = sha256(&error.encode_to_vec());
    if !frame.terminal
        || frame.event_type != ExecutionOutputEventTypeV1::RuntimeError as i32
        || frame.logical_output_id != super::command::terminal_logical_output_id(verified.command())
        || canonical_runtime_failure(error).is_some()
        || frame.payload_digest.as_ref() != Some(&payload_digest)
    {
        return Err(malformed_restored_output());
    }
    let mut same_code = REGISTERED_RUNTIME_FAILURES.iter().copied().filter(|kind| {
        let registered = runtime_error(*kind);
        registered.code == error.code && registered.retryable == error.retryable
    });
    let kept = match (same_code.next(), same_code.next()) {
        (None, _) => return Err(malformed_restored_output()),
        (Some(kind), None) => kind,
        _ => RuntimeFailureKind::Internal,
    };
    validate_restored_settlement(
        verified,
        frame,
        payload_digest,
        Some(if error.code == RuntimeErrorCodeV1::Cancelled as i32 {
            ExecutionOutcomeV1::Cancelled
        } else {
            ExecutionOutcomeV1::Failed
        }),
    )?;
    Ok(kept)
}

fn validate_restored_frame_identity(
    verified: &impl VerifiedExecutionCommand,
    frame: &ExecutionOutputFrameV1,
) -> Result<(), ProtocolError> {
    let command = verified.command();
    let identity = frame.identity.as_ref().ok_or(malformed_restored_output())?;
    let fence = frame.fence.as_ref().ok_or(malformed_restored_output())?;
    if frame.output_schema_revision != OUTPUT_SCHEMA_REVISION
        || frame.stream_id != format!("{}:{}", command.execution_id, command.generation)
        || identity.tenant_id != command.tenant_id
        || identity.resource_project_id != command.resource_project_id
        || identity.projection_project_id != command.projection_project_id
        || identity.command_id != command.command_id
        || identity.execution_id != command.execution_id
        || identity.generation != command.generation
        || frame.sequence == 0
        || frame.sequence > i64::MAX as u64
        || frame.claim_handoff_watermark >= frame.sequence
        || frame.claim_handoff_watermark > i64::MAX as u64
        || frame.occurred_at_unix_millis <= 0
        || frame.event_id != format!("{}:{}", command.command_id, frame.sequence)
    {
        return Err(malformed_restored_output());
    }
    validate_fence(fence)?;
    if frame.encoded_len() > MAX_OUTPUT_FRAME_BYTES {
        return Err(ProtocolError::ResourceExhausted(
            "the restored agent output frame exceeds the approved limit",
        ));
    }
    Ok(())
}

fn validate_restored_agent_payload(
    verified: &VerifiedAgentCommand,
    frame: &ExecutionOutputFrameV1,
) -> Result<
    (
        ValidatedAgentOutputFrameKind,
        Vec<u8>,
        Option<ExecutionOutcomeV1>,
    ),
    ProtocolError,
> {
    let command = verified.command();
    match frame.payload.as_ref() {
        Some(execution_output_frame_v1::Payload::NodeEvent(event)) => {
            encode_current_node_event_json(event)?;
            if frame.terminal
                || frame.event_type != ExecutionOutputEventTypeV1::NodeEvent as i32
                || frame.logical_output_id
                    != format!("node-event:{}:{}", command.execution_id, frame.sequence)
                || frame.settlement_proposal.is_some()
            {
                return Err(malformed_restored_output());
            }
            Ok((
                ValidatedAgentOutputFrameKind::Progress,
                event.encode_to_vec(),
                None,
            ))
        }
        Some(execution_output_frame_v1::Payload::AgentExecution(result)) => {
            validate_agent_execution_result(result)?;
            validate_result_command_binding(verified, result)?;
            if !frame.terminal
                || frame.event_type != ExecutionOutputEventTypeV1::AgentExecutionResult as i32
                || frame.logical_output_id != format!("agent-execution:{}", command.execution_id)
            {
                return Err(malformed_restored_output());
            }
            Ok((
                ValidatedAgentOutputFrameKind::Terminal,
                result.encode_to_vec(),
                Some(ExecutionOutcomeV1::Succeeded),
            ))
        }
        Some(execution_output_frame_v1::Payload::RuntimeError(error)) => {
            let failure = canonical_runtime_failure(error).ok_or(malformed_restored_output())?;
            if !frame.terminal
                || frame.event_type != ExecutionOutputEventTypeV1::RuntimeError as i32
                || frame.logical_output_id != format!("agent-execution:{}", command.execution_id)
            {
                return Err(malformed_restored_output());
            }
            Ok((
                ValidatedAgentOutputFrameKind::Terminal,
                error.encode_to_vec(),
                Some(if failure == RuntimeFailureKind::Cancelled {
                    ExecutionOutcomeV1::Cancelled
                } else {
                    ExecutionOutcomeV1::Failed
                }),
            ))
        }
        // Every payload this worker does not produce is named here on purpose.
        // A wildcard arm would let a future payload variant be restored as a
        // valid agent frame the day someone adds it, which is the silent-skip
        // class this file exists to prevent. ToolkitCallTool support remains
        // a Rust parity gate. A frame carrying it here
        // is malformed for an agent execution, not merely unhandled.
        // A SecuritySignal frame (ADR-0058 E3.1, #2369) travels on its own
        // `<execution_id>:<generation>:signals` stream with its own sequence;
        // it is never part of an agent's output stream, so restoring one as
        // agent output is malformed too.
        Some(
            execution_output_frame_v1::Payload::ConfigurationValidation(_)
            | execution_output_frame_v1::Payload::ToolkitAvailableTools(_)
            | execution_output_frame_v1::Payload::IndexIngest(_)
            | execution_output_frame_v1::Payload::ToolkitExecuteRead(_)
            | execution_output_frame_v1::Payload::ToolkitCallTool(_)
            | execution_output_frame_v1::Payload::SecuritySignal(_),
        )
        | None => Err(malformed_restored_output()),
    }
}

fn validate_restored_settlement(
    verified: &impl VerifiedExecutionCommand,
    frame: &ExecutionOutputFrameV1,
    payload_digest: DigestV1,
    requested_outcome: Option<ExecutionOutcomeV1>,
) -> Result<(), ProtocolError> {
    if let Some(requested_outcome) = requested_outcome {
        let command = verified.command();
        let expected = SettlementProposalV1 {
            proposal_id: format!("{}:settlement", command.command_id),
            requested_outcome: requested_outcome as i32,
            terminal_logical_output_id: frame.logical_output_id.clone(),
            terminal_event_id: frame.event_id.clone(),
            terminal_sequence: frame.sequence,
            terminal_payload_digest: Some(payload_digest),
            prepare_idempotency_key: format!("{}:prepare-settlement", command.command_id),
        };
        if frame.settlement_proposal.as_ref() != Some(&expected) {
            return Err(malformed_restored_output());
        }
    }
    Ok(())
}

const fn malformed_restored_output() -> ProtocolError {
    ProtocolError::InvalidInput("the restored agent output frame is malformed")
}

/// Bind one validated current `NodeEvent` to the exact claimed agent stream.
///
/// The control service issues `fence` after claim; it is deliberately supplied
/// separately from the signed bus command. The returned frame has no
/// settlement proposal and is never terminal.
///
/// # Errors
///
/// Returns a bounded [`ProtocolError`] for an invalid fence, sequence,
/// occurrence time, `NodeEvent`, or complete output-frame size.
pub fn build_node_event_output_frame(
    verified: &VerifiedAgentCommand,
    fence: &ExecutionFenceV1,
    event: NodeEventV1,
    sequence: u64,
    occurred_at_unix_millis: i64,
    claim_handoff_watermark: u64,
) -> Result<ExecutionOutputFrameV1, ProtocolError> {
    build_execution_node_event_output_frame(
        verified,
        fence,
        event,
        sequence,
        occurred_at_unix_millis,
        claim_handoff_watermark,
    )
}

/// The same binding for any verified execution command: an agent run, or an
/// index run's progress (#2041). Callers choose which commands may publish
/// progress; this function only binds the frame.
///
/// # Errors
///
/// As [`build_node_event_output_frame`].
pub(crate) fn build_execution_node_event_output_frame(
    verified: &impl VerifiedExecutionCommand,
    fence: &ExecutionFenceV1,
    event: NodeEventV1,
    sequence: u64,
    occurred_at_unix_millis: i64,
    claim_handoff_watermark: u64,
) -> Result<ExecutionOutputFrameV1, ProtocolError> {
    if sequence == 0 || occurred_at_unix_millis <= 0 || claim_handoff_watermark >= sequence {
        return Err(ProtocolError::InvalidInput(
            "the progress output identity is malformed",
        ));
    }
    validate_fence(fence)?;
    encode_current_node_event_json(&event)?;

    let payload = event.encode_to_vec();
    let payload_digest = digest::digest(&digest::SHA256, &payload);
    let command = verified.command();
    let frame = ExecutionOutputFrameV1 {
        output_schema_revision: OUTPUT_SCHEMA_REVISION.to_owned(),
        stream_id: format!("{}:{}", command.execution_id, command.generation),
        identity: Some(ExecutionIdentityV1 {
            tenant_id: command.tenant_id.clone(),
            resource_project_id: command.resource_project_id.clone(),
            projection_project_id: command.projection_project_id.clone(),
            command_id: command.command_id.clone(),
            execution_id: command.execution_id.clone(),
            generation: command.generation,
        }),
        fence: Some(fence.clone()),
        logical_output_id: format!("node-event:{}:{sequence}", command.execution_id),
        event_id: format!("{}:{sequence}", command.command_id),
        sequence,
        claim_handoff_watermark,
        event_type: ExecutionOutputEventTypeV1::NodeEvent as i32,
        occurred_at_unix_millis,
        payload_digest: Some(DigestV1 {
            algorithm: DigestAlgorithmV1::Sha256 as i32,
            value: payload_digest.as_ref().to_vec(),
        }),
        terminal: false,
        settlement_proposal: None,
        payload: Some(execution_output_frame_v1::Payload::NodeEvent(event)),
    };
    if frame.encoded_len() > MAX_OUTPUT_FRAME_BYTES {
        return Err(ProtocolError::ResourceExhausted(
            "the progress event exceeds the approved output limit",
        ));
    }
    Ok(frame)
}

/// Bind one terminal agent result or registered safe failure to the claimed
/// stream and its deterministic settlement proposal.
///
/// # Errors
///
/// Returns a bounded [`ProtocolError`] for an invalid result, fence, sequence,
/// occurrence time, or complete terminal frame.
pub fn build_agent_terminal_output_frame(
    verified: &VerifiedAgentCommand,
    fence: &ExecutionFenceV1,
    outcome: AgentTerminalOutput,
    sequence: u64,
    occurred_at_unix_millis: i64,
    claim_handoff_watermark: u64,
) -> Result<ExecutionOutputFrameV1, ProtocolError> {
    if sequence == 0 || occurred_at_unix_millis <= 0 || claim_handoff_watermark >= sequence {
        return Err(ProtocolError::InvalidInput(
            "the terminal output identity is malformed",
        ));
    }
    validate_fence(fence)?;

    let (event_type, payload, payload_bytes, requested_outcome) = match outcome {
        AgentTerminalOutput::Result(result) => {
            let result = result.into_message();
            validate_agent_execution_result(&result)?;
            validate_result_command_binding(verified, &result)?;
            let bytes = result.encode_to_vec();
            (
                ExecutionOutputEventTypeV1::AgentExecutionResult,
                execution_output_frame_v1::Payload::AgentExecution(result),
                bytes,
                ExecutionOutcomeV1::Succeeded,
            )
        }
        AgentTerminalOutput::Failure(kind) => {
            let mut error = runtime_error(kind);
            // #2227: a failed Code program's output follows the registered
            // sentence. Main admits exactly that shape and nothing else.
            if kind == RuntimeFailureKind::PipelineCodeFailed
                && let Some(detail) = super::terminal_detail::noted(
                    &verified.command().execution_id,
                    verified.command().generation,
                )
            {
                error.safe_message =
                    super::terminal_detail::with_detail(&error.safe_message, &detail);
            }
            // #4114: the unreadable answer names the model it came from.
            if kind == RuntimeFailureKind::ModelResponseUnreadable
                && let Some(model) = super::model_detail::take(&verified.command().execution_id)
            {
                error.safe_message = super::model_detail::with_model(&error.safe_message, &model);
            }
            // #4243, #4245, #4666: what the pipeline's author has to correct.
            if is_pipeline_authoring_failure(kind)
                && let Some(detail) = super::pipeline_detail::take(&verified.command().execution_id)
            {
                error.safe_message =
                    super::pipeline_detail::with_detail(&error.safe_message, &detail);
            }
            let bytes = error.encode_to_vec();
            (
                ExecutionOutputEventTypeV1::RuntimeError,
                execution_output_frame_v1::Payload::RuntimeError(error),
                bytes,
                if kind == RuntimeFailureKind::Cancelled {
                    ExecutionOutcomeV1::Cancelled
                } else {
                    ExecutionOutcomeV1::Failed
                },
            )
        }
    };
    let payload_digest = sha256(&payload_bytes);
    let command = verified.command();
    let logical_output_id = format!("agent-execution:{}", command.execution_id);
    let event_id = format!("{}:{sequence}", command.command_id);
    let frame = ExecutionOutputFrameV1 {
        output_schema_revision: OUTPUT_SCHEMA_REVISION.to_owned(),
        stream_id: format!("{}:{}", command.execution_id, command.generation),
        identity: Some(ExecutionIdentityV1 {
            tenant_id: command.tenant_id.clone(),
            resource_project_id: command.resource_project_id.clone(),
            projection_project_id: command.projection_project_id.clone(),
            command_id: command.command_id.clone(),
            execution_id: command.execution_id.clone(),
            generation: command.generation,
        }),
        fence: Some(fence.clone()),
        logical_output_id: logical_output_id.clone(),
        event_id: event_id.clone(),
        sequence,
        claim_handoff_watermark,
        event_type: event_type as i32,
        occurred_at_unix_millis,
        payload_digest: Some(payload_digest.clone()),
        terminal: true,
        settlement_proposal: Some(SettlementProposalV1 {
            proposal_id: format!("{}:settlement", command.command_id),
            requested_outcome: requested_outcome as i32,
            terminal_logical_output_id: logical_output_id,
            terminal_event_id: event_id,
            terminal_sequence: sequence,
            terminal_payload_digest: Some(payload_digest),
            prepare_idempotency_key: format!("{}:prepare-settlement", command.command_id),
        }),
        payload: Some(payload),
    };
    if frame.encoded_len() > MAX_OUTPUT_FRAME_BYTES {
        return Err(ProtocolError::ResourceExhausted(
            "the terminal event exceeds the approved output limit",
        ));
    }
    Ok(frame)
}

fn check_direct_terminal_identity(
    sequence: u64,
    occurred_at_unix_millis: i64,
    claim_handoff_watermark: u64,
) -> Result<(), ProtocolError> {
    if sequence == 0 || occurred_at_unix_millis <= 0 || claim_handoff_watermark >= sequence {
        return Err(ProtocolError::InvalidInput(
            "the direct toolkit terminal identity is malformed",
        ));
    }
    Ok(())
}

/// Bind one direct read result or registered safe failure to the exact claim.
/// The returned terminal is small enough for the v1 inline output frame. An
/// invalid configuration is a successful validation.
pub(crate) fn build_toolkit_execute_read_terminal_output_frame(
    verified: &VerifiedToolkitExecuteReadCommand,
    fence: &ExecutionFenceV1,
    outcome: ToolkitExecuteReadTerminalOutput,
    sequence: u64,
    occurred_at_unix_millis: i64,
    claim_handoff_watermark: u64,
) -> Result<ExecutionOutputFrameV1, ProtocolError> {
    check_direct_terminal_identity(sequence, occurred_at_unix_millis, claim_handoff_watermark)?;
    validate_fence(fence)?;
    let (event_type, payload, payload_bytes, requested_outcome) = match outcome {
        ToolkitExecuteReadTerminalOutput::Result(result) => {
            validate_toolkit_execute_read_result(verified, &result)?;
            let bytes = result.encode_to_vec();
            (
                ExecutionOutputEventTypeV1::ToolkitExecuteReadResult,
                execution_output_frame_v1::Payload::ToolkitExecuteRead(*result),
                bytes,
                ExecutionOutcomeV1::Succeeded,
            )
        }
        ToolkitExecuteReadTerminalOutput::CallTool(result) => {
            let outcome = validate_toolkit_call_tool_result(verified, &result)?;
            let bytes = result.encode_to_vec();
            (
                ExecutionOutputEventTypeV1::ToolkitCallToolResult,
                execution_output_frame_v1::Payload::ToolkitCallTool(*result),
                bytes,
                outcome,
            )
        }
        ToolkitExecuteReadTerminalOutput::AvailableTools(result) => {
            validate_toolkit_available_tools_result(verified, &result)?;
            let bytes = result.encode_to_vec();
            (
                ExecutionOutputEventTypeV1::ToolkitAvailableToolsResult,
                execution_output_frame_v1::Payload::ToolkitAvailableTools(*result),
                bytes,
                ExecutionOutcomeV1::Succeeded,
            )
        }
        ToolkitExecuteReadTerminalOutput::ConfigurationValidation(result) => {
            validate_configuration_validation_result(verified, &result)?;
            let bytes = result.encode_to_vec();
            (
                ExecutionOutputEventTypeV1::ConfigurationValidationResult,
                execution_output_frame_v1::Payload::ConfigurationValidation(*result),
                bytes,
                ExecutionOutcomeV1::Succeeded,
            )
        }
        ToolkitExecuteReadTerminalOutput::IndexIngest(result) => {
            let outcome = validate_index_ingest_result(verified, &result)?;
            let bytes = result.encode_to_vec();
            (
                ExecutionOutputEventTypeV1::IndexIngestResult,
                execution_output_frame_v1::Payload::IndexIngest(result),
                bytes,
                outcome,
            )
        }
        ToolkitExecuteReadTerminalOutput::Failure(kind) => failure_terminal_parts(kind),
        ToolkitExecuteReadTerminalOutput::DiscoveryFailure(failure) => failure.terminal_parts(),
    };
    let payload_digest = sha256(&payload_bytes);
    let command = verified.command();
    let logical_output_id = verified.logical_output_id();
    let event_id = format!("{}:{sequence}", command.command_id);
    let frame = ExecutionOutputFrameV1 {
        output_schema_revision: OUTPUT_SCHEMA_REVISION.to_owned(),
        stream_id: format!("{}:{}", command.execution_id, command.generation),
        identity: Some(ExecutionIdentityV1 {
            tenant_id: command.tenant_id.clone(),
            resource_project_id: command.resource_project_id.clone(),
            projection_project_id: command.projection_project_id.clone(),
            command_id: command.command_id.clone(),
            execution_id: command.execution_id.clone(),
            generation: command.generation,
        }),
        fence: Some(fence.clone()),
        logical_output_id: logical_output_id.clone(),
        event_id: event_id.clone(),
        sequence,
        claim_handoff_watermark,
        event_type: event_type as i32,
        occurred_at_unix_millis,
        payload_digest: Some(payload_digest.clone()),
        terminal: true,
        settlement_proposal: Some(SettlementProposalV1 {
            proposal_id: format!("{}:settlement", command.command_id),
            requested_outcome: requested_outcome as i32,
            terminal_logical_output_id: logical_output_id,
            terminal_event_id: event_id,
            terminal_sequence: sequence,
            terminal_payload_digest: Some(payload_digest),
            prepare_idempotency_key: format!("{}:prepare-settlement", command.command_id),
        }),
        payload: Some(payload),
    };
    if frame.encoded_len() > MAX_OUTPUT_FRAME_BYTES {
        return Err(ProtocolError::ResourceExhausted(
            "the direct toolkit terminal exceeds the approved output limit",
        ));
    }
    Ok(frame)
}

/// The event, payload, encoded payload and requested outcome of a registered
/// safe failure terminal.
fn failure_terminal_parts(
    kind: RuntimeFailureKind,
) -> (
    ExecutionOutputEventTypeV1,
    execution_output_frame_v1::Payload,
    Vec<u8>,
    ExecutionOutcomeV1,
) {
    let error = runtime_error(kind);
    let bytes = error.encode_to_vec();
    (
        ExecutionOutputEventTypeV1::RuntimeError,
        execution_output_frame_v1::Payload::RuntimeError(error),
        bytes,
        if kind == RuntimeFailureKind::Cancelled {
            ExecutionOutcomeV1::Cancelled
        } else {
            ExecutionOutcomeV1::Failed
        },
    )
}

/// The terminal of a tool listing that failed for a stated cause (#4053): the
/// registered `DependencyUnavailable` failure, unchanged, plus the typed cause.
impl DiscoveryCause {
    fn terminal_parts(
        self,
    ) -> (
        ExecutionOutputEventTypeV1,
        execution_output_frame_v1::Payload,
        Vec<u8>,
        ExecutionOutcomeV1,
    ) {
        let mut error = runtime_error(RuntimeFailureKind::DependencyUnavailable);
        error.discovery_cause = self.cause as i32;
        error.discovery_http_status = self.http_status;
        let bytes = error.encode_to_vec();
        (
            ExecutionOutputEventTypeV1::RuntimeError,
            execution_output_frame_v1::Payload::RuntimeError(error),
            bytes,
            ExecutionOutcomeV1::Failed,
        )
    }
}

#[allow(clippy::too_many_lines, reason = "one table of upstream codes")]
pub(crate) fn model_failure(upstream_code: Option<&str>) -> RuntimeFailureKind {
    // A run cap refused a tool call or a model turn (ADR-0041 decision 3).
    if let Some(cap) = upstream_code.and_then(RunCap::from_error_code) {
        return RuntimeFailureKind::CapReached(cap);
    }
    if upstream_code == Some(elitea_agent_runtime::output_contract::VIOLATION_CODE) {
        return RuntimeFailureKind::OutputContractViolation;
    }
    match upstream_code {
        Some("pipeline.child_input_type_invalid") => {
            RuntimeFailureKind::PipelineChildInputTypeInvalid
        }
        Some("pipeline.input_invalid") => RuntimeFailureKind::PipelineInputInvalid,
        Some("pipeline.input_limit") => RuntimeFailureKind::PipelineInputLimit,
        Some(PIPELINE_PROMPT_LIMIT_UPSTREAM_CODE) => RuntimeFailureKind::PipelinePromptLimit,
        Some("pipeline.tool_unavailable" | "pipeline.db.marker_table_missing") => {
            RuntimeFailureKind::PipelineToolUnavailable
        }
        // FU-291 C5: a durable nested pipeline thread's store was transiently
        // unavailable: a retryable dependency failure, never a refusal.
        Some(
            crate::agents::application_pipeline::TOOL_THREAD_UNAVAILABLE_CODE
            | "pipeline.db.unavailable"
            | "pipeline.http.unavailable",
        ) => RuntimeFailureKind::DependencyUnavailable,
        // FU-291 review 3: a member's pipeline call without its nested thread
        // admission is refused typed, never run in memory.
        // Unreachable in production since review A (every member family
        // lends its admission; the shapes that lend none are refused before
        // the run); kept fail-closed with the precise registered kind.
        Some(crate::agents::application_pipeline::TOOL_THREAD_UNBOUND_CODE) => {
            RuntimeFailureKind::FanoutAgentToolPipelineUnsupported
        }
        // FU-291: an Agent node's call-lineage store reached its bound
        // (`MAX_CALL_LINEAGE`); the bound itself is FU-330.
        Some(
            crate::agents::application_tools::CALL_LINEAGE_LIMIT_CODE
            | "pipeline.node_errors.exhausted"
            | "graph.recursion_limit",
        ) => RuntimeFailureKind::ResourceExhausted,
        Some(
            "pipeline.tool_failed"
            | "pipeline.db.failed"
            | "pipeline.db.timeout"
            | "pipeline.http.failed"
            | "pipeline.http.timeout"
            | "pipeline.toolkit.failed"
            | "pipeline.toolkit.timeout"
            | "pipeline.mcp.failed"
            | "pipeline.mcp.timeout"
            | "pipeline.application_node.failed",
        ) => RuntimeFailureKind::PipelineToolFailed,
        Some("pipeline.node_settings.invalid") => RuntimeFailureKind::InvalidInput,
        Some(FANOUT_MEMBER_FAILED_UPSTREAM_CODE) => RuntimeFailureKind::FanoutMemberFailed,
        Some("pipeline.result_invalid") => RuntimeFailureKind::PipelineResultInvalid,
        Some("pipeline.result_limit" | "pipeline.db.result_too_large") => {
            RuntimeFailureKind::PipelineResultLimit
        }
        Some("pipeline.code_failed") => RuntimeFailureKind::PipelineCodeFailed,
        Some(
            "pipeline.code_authorization_failed"
            | "pipeline.db.egress_refused"
            | "pipeline.http.egress_denied",
        ) => RuntimeFailureKind::AuthorizationFailed,
        Some("pipeline.code_cancelled" | "pipeline.node_recovery.cancelled") => {
            RuntimeFailureKind::Cancelled
        }
        Some("pipeline.code_preparation_failed") => RuntimeFailureKind::CodePreparationFailed,
        Some("pipeline.code_preparation_cancelled") => RuntimeFailureKind::CodePreparationCancelled,
        Some("pipeline.code_preparation_unconfirmed") => {
            RuntimeFailureKind::CodePreparationUnconfirmed
        }
        Some(code) if code == elitea_faults::codes::PIPELINE_CODE_PACKAGE_NOT_ALLOWED.as_str() => {
            RuntimeFailureKind::CodePackageNotAllowed
        }
        Some(code)
            if code == elitea_faults::codes::PIPELINE_CODE_PACKAGE_LOCK_MISMATCH.as_str() =>
        {
            RuntimeFailureKind::CodePackageLockMismatch
        }
        Some(code) if code == elitea_faults::codes::PIPELINE_CODE_IMPORT_REFUSED.as_str() => {
            RuntimeFailureKind::CodeImportRefused
        }
        Some(code) if code == elitea_faults::codes::PIPELINE_CODE_PACKAGE_REFUSED.as_str() => {
            RuntimeFailureKind::CodePackageRefused
        }
        Some(CODE_DEADLINE_INSUFFICIENT_UPSTREAM_CODE) => {
            RuntimeFailureKind::CodeDeadlineInsufficient
        }
        Some(FANOUT_DEADLINE_INSUFFICIENT_UPSTREAM_CODE) => {
            RuntimeFailureKind::FanoutDeadlineInsufficient
        }

        Some("model.output_continuation_failed") => RuntimeFailureKind::OutputContinuationExhausted,
        Some(RECOVERY_REFUSED_UPSTREAM_CODE) => RuntimeFailureKind::RecoveryRefused,
        // An approved call's dispatch record could not be written; it never ran.
        // Not retryable: another submission of the card is stale behind it.
        Some(crate::agents::dispatch_journal::DISPATCH_UNRECORDED_CODE) => {
            RuntimeFailureKind::Internal
        }
        Some(
            "model_gateway.response_header_timeout"
            | "model_gateway.stream_idle_timeout"
            | "model_gateway.upstream_timeout"
            | "anthropic_gateway.response_header_timeout",
        ) => RuntimeFailureKind::ModelTimeout,
        Some("model_gateway.rate_limited") => RuntimeFailureKind::ModelRateLimited,
        Some("model_gateway.unauthorized" | "model_gateway.forbidden") => {
            RuntimeFailureKind::ModelAccessDenied
        }
        Some("model_gateway.budget_exhausted") => {
            RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Unknown)
        }
        Some("model_gateway.project_budget_exhausted") => {
            RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Project)
        }
        Some("model_gateway.member_budget_exhausted") => {
            RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Member)
        }
        Some(code) if code == elitea_faults::codes::MODEL_GATEWAY_PROVIDER_QUOTA_REFUSED.as_str() => {
            RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Provider)
        }
        Some(
            "model_gateway.rejected"
            | "model_gateway.invalid_request"
            | "anthropic_gateway.invalid_request"
            | "anthropic_gateway.sampling_unsupported",
        ) => RuntimeFailureKind::ModelRequestRejected,
        Some("model_gateway.guardrail_blocked") => RuntimeFailureKind::ModelGuardrailBlocked,
        Some("context_budget_exceeded") => RuntimeFailureKind::ContextBudgetExceeded,
        Some(
            "model_request_bytes_exceeded"
            | "model_gateway.request_too_large"
            | "anthropic_gateway.request_too_large",
        ) => RuntimeFailureKind::ModelRequestTooLarge,
        Some(
            "model_gateway.transport"
            | "model_gateway.stream_transport"
            | "model_gateway.unavailable"
            | "model_gateway.conflict"
            | "model_gateway.http_version"
            | "anthropic_gateway.transport",
        ) => RuntimeFailureKind::ModelUnavailable,
        Some("model_gateway.provider_error" | "anthropic_gateway.provider_error") => {
            RuntimeFailureKind::ModelProviderFailure
        }
        // Issue #4114: the answer arrived and did not parse at all.
        Some(code) if crate::protocol::model_detail::UNREADABLE_CODES.contains(&code) => {
            RuntimeFailureKind::ModelResponseUnreadable
        }
        Some(
            "model_gateway.incomplete_stream"
            | "model_gateway.done_before_completion"
            | "model_gateway.event_after_completion"
            | "model_gateway.too_many_events"
            | "model_gateway.invalid_tool_call"
            | "anthropic_gateway.incomplete_stream"
            | "anthropic_gateway.invalid_tool_call"
            // Issue 3050: the model asked for a tool the agent does not have
            // and the one repair did not correct it. Its answer was invalid
            // for this request, not an internal fault of the platform.
            | crate::transport::model_facade::TOOL_NOT_ADMITTED_CODE,
        ) => RuntimeFailureKind::ModelResponseInvalid,
        _ => RuntimeFailureKind::Internal,
    }
}

impl RuntimeFailureKind {
    pub(crate) fn safe_message(self) -> &'static str {
        runtime_error_policy(self).1
    }

    /// The kind table's fallback column (W3-1, C3). A kind added after the
    /// FU-299 baseline names the baseline kind that a Main without it admits:
    /// a refused terminal of it is replaced once by that kind
    /// (`refused_terminal_replacement`), so the run still ends typed. The
    /// fallback keeps the wire code, except for a kind that brings a wire code
    /// of its own (`ModelGuardrailBlocked`, code 38): a Main before that code
    /// refuses it as unknown, so the fallback is the older code it admits.
    /// Those kinds are listed in the tests' `WIRE_CODE_CHANGING_FALLBACKS`.
    /// Every baseline kind is `None`: every Main admits it.
    ///
    /// Exhaustive on purpose: a new kind does not compile until it is placed
    /// here, and `post_baseline_kinds_fall_back_to_a_baseline_kind_of_the_same_wire_code`
    /// refuses a new kind without a fallback, or with a post-baseline one.
    pub(crate) const fn older_main_fallback(self) -> Option<Self> {
        match self {
            // ---- added after the FU-299 baseline: a baseline fallback each.
            Self::CodeDeadlineInsufficient
            | Self::CodePackageNotAllowed
            | Self::CodePackageLockMismatch
            | Self::CodeImportRefused
            | Self::CodePackageRefused => Some(Self::PipelineCodeFailed),
            Self::FanoutDeadlineInsufficient => Some(Self::PipelineToolFailed),
            Self::FanoutAgentToolPipelineUnsupported => Some(Self::FanoutAgentCallsPipeline),
            Self::RecoveryFrontierAgentStep => Some(Self::RecoveryFrontierUnsupported),
            Self::ModelResponseUnreadable => Some(Self::ModelResponseInvalid),
            Self::PipelinePromptLimit => Some(Self::PipelineInputLimit),
            Self::PipelineDefinitionInvalid => Some(Self::InvalidInput),
            // A new wire code: a Main before it refuses the frame, and the
            // refusal is read as the provider's rejection it was before.
            Self::ModelGuardrailBlocked => Some(Self::ModelRequestRejected),
            // A new message under the wire code a Main admits: a Main before
            // it refuses the text, and the refusal is read as the unscoped
            // budget refusal it was before (#4904).
            Self::ModelBudgetExhausted(ModelBudgetScope::Provider) => {
                Some(Self::ModelBudgetExhausted(ModelBudgetScope::Unknown))
            }
            // ---- the FU-299 baseline. FanoutAgentCallsPipeline belongs here:
            // Main has admitted its text since FU-291; W3-1 (D5) only added it
            // to the Worker's table.
            Self::UnsupportedCapability
            | Self::IncompatibleVersion
            | Self::InvalidInput
            | Self::ResourceExhausted
            | Self::ExecutionInputLimit
            | Self::ExecutionInputFieldLimit(_)
            | Self::OutputProjectionLimit
            | Self::PipelineInputInvalid
            | Self::PipelineChildInputTypeInvalid
            | Self::PipelineNodeTypeNotAvailable
            | Self::ApplicationCompositionInvalid
            | Self::ApplicationCompositionTooLarge
            | Self::PipelineInputLimit
            | Self::PipelineToolUnavailable
            | Self::PipelineToolFailed
            | Self::FanoutMemberFailed
            | Self::FanoutAgentCallsPipeline
            | Self::PipelineResultInvalid
            | Self::PipelineResultLimit
            | Self::PipelineCodeFailed
            | Self::CodePreparationFailed
            | Self::CodePreparationCancelled
            | Self::CodePreparationUnconfirmed
            | Self::DependencyUnavailable
            | Self::DeadlineExceeded
            | Self::OutputContinuationExhausted
            | Self::ModelTimeout
            | Self::ModelRateLimited
            | Self::ModelAccessDenied
            | Self::ModelBudgetExhausted(_)
            | Self::ModelRequestRejected
            | Self::ModelResponseInvalid
            | Self::ContextBudgetExceeded
            | Self::ModelRequestTooLarge
            | Self::ModelUnavailable
            | Self::ModelProviderFailure
            | Self::AuthorizationFailed
            | Self::ToolkitRunAuthorizationFailed
            | Self::Cancelled
            | Self::ResultRefused
            | Self::RecoveryRefused
            | Self::RecoveryFrontierUnsupported
            | Self::CapReached(_)
            | Self::OutputContractViolation
            | Self::Internal => None,
        }
    }
}

/// The upstream (operator) code of [`RuntimeFailureKind::CodeDeadlineInsufficient`]:
/// the Code runtime raises it and its WARN fault line carries it.
pub(crate) const CODE_DEADLINE_INSUFFICIENT_UPSTREAM_CODE: &str =
    elitea_faults::codes::PIPELINE_CODE_DEADLINE_INSUFFICIENT.as_str();

/// The upstream (operator) code of [`RuntimeFailureKind::FanoutDeadlineInsufficient`]
/// (`elitea_agent_runtime::graph::fanout::admission::FanoutDeadlineInsufficient::CODE`).
pub(crate) const FANOUT_DEADLINE_INSUFFICIENT_UPSTREAM_CODE: &str =
    elitea_faults::codes::GRAPH_FANOUT_DEADLINE_INSUFFICIENT.as_str();

/// Registered text of [`RuntimeFailureKind::CodePackageNotAllowed`] (#2969); Main holds the
/// same text.
pub(crate) const CODE_PACKAGE_NOT_ALLOWED_MESSAGE: &str = "The Code node did not run because it declares a package that the platform's Code package allowlist does not name.";

/// Registered text of [`RuntimeFailureKind::CodePackageLockMismatch`] (#3667); Main holds the
/// same text.
pub(crate) const CODE_PACKAGE_LOCK_MISMATCH_MESSAGE: &str = "The Code node did not run because a package it resolves differs from the integrity its package lock pins.";

/// Registered text of [`RuntimeFailureKind::CodeImportRefused`] (#4666). Main
/// holds the same text (`outputapp.CodeImportRefusedSentence`) and admits one
/// line after it (`pipeline_detail::SEPARATOR`).
pub(crate) const CODE_IMPORT_REFUSED_MESSAGE: &str = "The Code node did not run because its code has an import that the Node.js runtime does not support.";

/// Registered text of [`RuntimeFailureKind::CodePackageRefused`] (#4666). Main
/// holds the same text (`outputapp.CodePackageRefusedSentence`) and admits one
/// line after it.
pub(crate) const CODE_PACKAGE_REFUSED_MESSAGE: &str = "The Code node did not run because its code names a package that the Node.js runtime cannot install.";

/// Registered text of [`RuntimeFailureKind::CodeDeadlineInsufficient`]; Main holds the same text.
pub(crate) const CODE_DEADLINE_INSUFFICIENT_MESSAGE: &str =
    "The Code node could not start: too little time was left before the run's deadline.";

/// Registered text of [`RuntimeFailureKind::FanoutDeadlineInsufficient`]; Main holds the same text.
pub(crate) const FANOUT_DEADLINE_INSUFFICIENT_MESSAGE: &str = "The fan-out node could not start: too little time was left before the run's deadline for its items.";

/// Registered text of [`RuntimeFailureKind::ApplicationCompositionInvalid`]. Data-free: Main's
/// attach and pipeline save checks name the attachment; Main registers this exact text.
pub(crate) const APPLICATION_COMPOSITION_INVALID_MESSAGE: &str = "This agent or pipeline cannot run: its attachments form a circular reference, nest deeper than allowed, or include a pipeline that pauses where the pause cannot be continued. Review its attachments and change the one that breaks the rule.";

/// Registered text of [`RuntimeFailureKind::ApplicationCompositionTooLarge`]. Data-free; Main
/// registers this exact text.
pub(crate) const APPLICATION_COMPOSITION_TOO_LARGE_MESSAGE: &str = "This agent or pipeline cannot run: its attached agents and pipelines are too large to load together. Remove attachments or shorten their instructions.";

/// A stored pipeline holds a direct node on a toolkit its position cannot serve.
/// Data-free: the node is named by Main's start check and by the editor; Main
/// registers this exact text.
pub(crate) const PIPELINE_NODE_TYPE_NOT_AVAILABLE_MESSAGE: &str = "This pipeline uses a node type that is not available on this deployment. Open the pipeline to see which node, then remove or replace it.";

/// The upstream code a typed "may have started" refusal carries through the
/// runtime (nested agents, pipeline nodes, root assembly causes).
pub(crate) const RECOVERY_REFUSED_UPSTREAM_CODE: &str = "agent.recovery_refused";

/// FU-288: the registered failure a fan-out node sends when a member fails under
/// On Error `stop` (Map and Parallel alike).
pub(crate) const FANOUT_MEMBER_FAILED_UPSTREAM_CODE: &str = "graph.fanout.member_failed";

/// FU-288: the chat-visible text for [`RuntimeFailureKind::FanoutMemberFailed`].
/// Main recognizes this exact text on `PIPELINE_TOOL_FAILED`.
pub(crate) const FANOUT_MEMBER_FAILED_MESSAGE: &str = "The pipeline stopped because a Map item or Parallel branch failed (On Error is Stop, or every item failed). The other items finished first; later nodes did not run. Open Execution details to see the failed item.";

/// The chat-visible text for [`RuntimeFailureKind::FanoutAgentCallsPipeline`] (FU-291).
pub(crate) const FANOUT_AGENT_CALLS_PIPELINE_MESSAGE: &str = "A Map item or Parallel branch runs an Agent that calls a saved pipeline, which cannot run there yet. Use the saved pipeline directly as the Map worker or branch, or remove it from the Agent's tools.";

/// The chat-visible text for
/// [`RuntimeFailureKind::FanoutAgentToolPipelineUnsupported`] (FU-291 D5).
pub(crate) const FANOUT_AGENT_TOOL_PIPELINE_UNSUPPORTED_MESSAGE: &str = "A Map item or Parallel branch calls a saved pipeline tool it cannot run yet: one with a Code or Agent node, or called via another Agent or a saved pipeline's Agent node; remove that node or call the pipeline from the member's own Agent.";

/// The internal (never user-facing) detail every "may have started" refusal
/// carries; the user sees [`RECOVERY_REFUSED_MESSAGE`].
pub(crate) const RECOVERY_REFUSED_DETAIL: &str =
    "the approved tool call may already have started; it was not repeated";

/// Registered text of [`RuntimeFailureKind::RecoveryFrontierUnsupported`]; Main holds the
/// same text. Data-free: the walk's distinct cause stays in the Worker's logs.
pub(crate) const RECOVERY_FRONTIER_UNSUPPORTED_MESSAGE: &str = "This run stopped at a point where it cannot be safely continued. Nothing was repeated. Start it again, and share the support reference with your administrator if it happens again.";

/// Registered text of [`RuntimeFailureKind::RecoveryFrontierAgentStep`]; Main holds the same
/// text. Data-free: the node is named on the Worker's fault line only.
pub(crate) const RECOVERY_FRONTIER_AGENT_STEP_MESSAGE: &str = "This run stopped during an Agent step that cannot continue after a restart, so nothing after that step ran and nothing was repeated; check what the Agent completed, then start the run again.";

/// Registered texts of [`RuntimeFailureKind::CapReached`], one per cap, sent
/// under `RESOURCE_EXHAUSTED`. Main holds the same texts and maps each to the
/// public code `CAP_REACHED` and the cap's name.
pub(crate) const CAP_REACHED_MAX_TOOL_CALLS_MESSAGE: &str = "The run stopped because it reached the maximum number of tool calls an administrator set. The task may be incomplete. Check what it completed before you continue.";
pub(crate) const CAP_REACHED_MAX_MODEL_TURNS_MESSAGE: &str = "The run stopped because it reached the maximum number of model turns an administrator set. The task may be incomplete. Check what it completed before you continue.";
pub(crate) const CAP_REACHED_MAX_RECORDS_READ_MESSAGE: &str = "The run stopped because it reached the maximum number of records read an administrator set. The task may be incomplete. Check what it completed before you continue.";
pub(crate) const CAP_REACHED_MAX_BROWSER_SECONDS_MESSAGE: &str = "The run stopped because it reached the maximum cloud browser time an administrator set. The task may be incomplete. Check what it completed before you continue.";
pub(crate) const CAP_REACHED_BROWSER_MONTHLY_QUOTA_MESSAGE: &str = "The run stopped because the project used its monthly cloud browser time. The task may be incomplete. Check what it completed before you continue.";

/// The registered text of a run stopped at `cap`.
pub(crate) const fn cap_reached_message(cap: RunCap) -> &'static str {
    match cap {
        RunCap::MaxToolCalls => CAP_REACHED_MAX_TOOL_CALLS_MESSAGE,
        RunCap::MaxModelTurns => CAP_REACHED_MAX_MODEL_TURNS_MESSAGE,
        RunCap::MaxRecordsRead => CAP_REACHED_MAX_RECORDS_READ_MESSAGE,
        RunCap::MaxBrowserSeconds => CAP_REACHED_MAX_BROWSER_SECONDS_MESSAGE,
        RunCap::BrowserMonthlyQuota => CAP_REACHED_BROWSER_MONTHLY_QUOTA_MESSAGE,
    }
}

/// Registered text of [`RuntimeFailureKind::ModelResponseUnreadable`] (#4114).
/// Main holds the same text (`outputapp.ModelResponseUnreadableSentence`) and
/// admits the model's name after it (`model_detail::SEPARATOR`).
pub(crate) const MODEL_RESPONSE_UNREADABLE_MESSAGE: &str = "The model's provider answered in a format the platform could not read; select another model, or ask an administrator to check which provider serves this model.";

/// Upstream code of [`RuntimeFailureKind::PipelinePromptLimit`].
pub(crate) const PIPELINE_PROMPT_LIMIT_UPSTREAM_CODE: &str = "pipeline.prompt_limit";

/// Registered text of [`RuntimeFailureKind::PipelinePromptLimit`] (#4243).
/// Main holds the same text (`outputapp.PipelinePromptLimitSentence`) and
/// admits one line after it (`pipeline_detail::SEPARATOR`).
pub(crate) const PIPELINE_PROMPT_LIMIT_MESSAGE: &str = "The pipeline stopped because the prompt of a node is larger than its limit, so make the mapped input smaller or process it in parts with a Map node.";

/// Registered text of [`RuntimeFailureKind::PipelineDefinitionInvalid`]
/// (#4245). Main holds the same text
/// (`outputapp.PipelineDefinitionInvalidSentence`) and admits one line after it.
pub(crate) const PIPELINE_DEFINITION_INVALID_MESSAGE: &str = "The pipeline cannot start because its saved definition has an error, so open the pipeline, correct the error and run it again.";

/// Registered text of [`RuntimeFailureKind::OutputContractViolation`]. Main
/// holds the same text (`internal/domain/outputcontract`
/// `ViolationSafeMessage`) and maps it to `OUTPUT_CONTRACT_VIOLATION`.
pub(crate) const OUTPUT_CONTRACT_VIOLATION_MESSAGE: &str = "The answer did not have the format that the agent or pipeline node requires, and one retry did not correct it. Later nodes did not run. Change the instructions or the output contract, or select a different model.";

/// Registered text of [`RuntimeFailureKind::RecoveryRefused`]; Main holds the same text.
pub(crate) const RECOVERY_REFUSED_MESSAGE: &str = "An approved tool call may have started before the run stopped, and its result was not recorded. It was not repeated. Check the target system before retrying, and share the support reference with your administrator.";

// Keep every registered code/message/retry tuple in one exhaustive policy table.
#[allow(clippy::too_many_lines)]
pub(crate) fn runtime_error_policy(
    kind: RuntimeFailureKind,
) -> (RuntimeErrorCodeV1, &'static str, bool) {
    match kind {
        RuntimeFailureKind::UnsupportedCapability => (
            RuntimeErrorCodeV1::UnsupportedCapability,
            "Configuration type is not supported.",
            false,
        ),
        RuntimeFailureKind::IncompatibleVersion => (
            RuntimeErrorCodeV1::IncompatibleVersion,
            "The requested contract version is not compatible.",
            false,
        ),
        RuntimeFailureKind::InvalidInput => (
            RuntimeErrorCodeV1::InvalidInput,
            "The execution input is invalid.",
            false,
        ),
        RuntimeFailureKind::ExecutionInputFieldLimit(field) => (
            RuntimeErrorCodeV1::ExecutionInputLimit,
            field.safe_message(),
            false,
        ),
        RuntimeFailureKind::ExecutionInputLimit => (
            RuntimeErrorCodeV1::ExecutionInputLimit,
            "The request cannot start because its input exceeds a platform size limit. Reduce the message, instructions, or attached context. This is not a model token limit. Share the support reference if the cause is unclear.",
            false,
        ),
        RuntimeFailureKind::ResourceExhausted => (
            RuntimeErrorCodeV1::ResourceExhausted,
            "The execution exceeded an approved resource limit.",
            false,
        ),
        RuntimeFailureKind::PipelineNodeTypeNotAvailable => (
            RuntimeErrorCodeV1::UnsupportedCapability,
            PIPELINE_NODE_TYPE_NOT_AVAILABLE_MESSAGE,
            false,
        ),
        RuntimeFailureKind::ApplicationCompositionInvalid => (
            RuntimeErrorCodeV1::UnsupportedCapability,
            APPLICATION_COMPOSITION_INVALID_MESSAGE,
            false,
        ),
        RuntimeFailureKind::ApplicationCompositionTooLarge => (
            RuntimeErrorCodeV1::UnsupportedCapability,
            APPLICATION_COMPOSITION_TOO_LARGE_MESSAGE,
            false,
        ),
        RuntimeFailureKind::PipelineChildInputTypeInvalid => (
            RuntimeErrorCodeV1::PipelineInputInvalid,
            "The pipeline stopped because a mapped child input has the wrong type. Compare the Agent node's input mapping with the child pipeline's state types. The child and later nodes did not run. Review earlier completed actions before restarting.",
            false,
        ),
        RuntimeFailureKind::PipelineInputInvalid => (
            RuntimeErrorCodeV1::PipelineInputInvalid,
            "The pipeline stopped because a tool node has invalid input or a stale approval decision. Check its input mapping and restart only after reviewing completed actions.",
            false,
        ),
        RuntimeFailureKind::PipelineInputLimit => (
            RuntimeErrorCodeV1::PipelineInputLimit,
            "The pipeline stopped because a tool node input exceeds its size limit. Reduce the mapped input or use smaller batches. This is not a model context limit.",
            false,
        ),
        RuntimeFailureKind::PipelinePromptLimit => (
            RuntimeErrorCodeV1::PipelineInputLimit,
            PIPELINE_PROMPT_LIMIT_MESSAGE,
            false,
        ),
        RuntimeFailureKind::PipelineDefinitionInvalid => (
            RuntimeErrorCodeV1::InvalidInput,
            PIPELINE_DEFINITION_INVALID_MESSAGE,
            false,
        ),
        RuntimeFailureKind::PipelineToolUnavailable => (
            RuntimeErrorCodeV1::PipelineToolUnavailable,
            "The pipeline stopped because its selected tool cannot run. Check the toolkit binding, permissions, and supported operation. Share the support reference with your administrator.",
            false,
        ),
        RuntimeFailureKind::PipelineToolFailed => (
            RuntimeErrorCodeV1::PipelineToolFailed,
            "A pipeline tool call failed. Later nodes did not run. Review the support reference and completed actions before retrying; the tool may have started work.",
            false,
        ),
        RuntimeFailureKind::FanoutMemberFailed => (
            RuntimeErrorCodeV1::PipelineToolFailed,
            FANOUT_MEMBER_FAILED_MESSAGE,
            false,
        ),
        RuntimeFailureKind::FanoutAgentCallsPipeline => (
            RuntimeErrorCodeV1::UnsupportedCapability,
            FANOUT_AGENT_CALLS_PIPELINE_MESSAGE,
            false,
        ),
        RuntimeFailureKind::FanoutAgentToolPipelineUnsupported => (
            RuntimeErrorCodeV1::UnsupportedCapability,
            FANOUT_AGENT_TOOL_PIPELINE_UNSUPPORTED_MESSAGE,
            false,
        ),
        RuntimeFailureKind::PipelineResultInvalid => (
            RuntimeErrorCodeV1::PipelineResultInvalid,
            "The pipeline stopped because a tool result does not match the node output mapping. Check the required fields and their types. Later nodes did not run.",
            false,
        ),
        RuntimeFailureKind::CodePreparationFailed => (
            RuntimeErrorCodeV1::PipelineCodeFailed,
            "Code dependency preparation failed. Later nodes did not run. Share the support reference with your administrator before retrying.",
            false,
        ),
        RuntimeFailureKind::CodePreparationCancelled => (
            RuntimeErrorCodeV1::PipelineCodeFailed,
            "Code dependency preparation was cancelled. Later nodes did not run. Review the existing attempt before retrying.",
            false,
        ),
        RuntimeFailureKind::CodePackageNotAllowed => (
            RuntimeErrorCodeV1::PipelineCodeFailed,
            CODE_PACKAGE_NOT_ALLOWED_MESSAGE,
            false,
        ),
        RuntimeFailureKind::CodePackageLockMismatch => (
            RuntimeErrorCodeV1::PipelineCodeFailed,
            CODE_PACKAGE_LOCK_MISMATCH_MESSAGE,
            false,
        ),
        RuntimeFailureKind::CodeImportRefused => (
            RuntimeErrorCodeV1::PipelineCodeFailed,
            CODE_IMPORT_REFUSED_MESSAGE,
            false,
        ),
        RuntimeFailureKind::CodePackageRefused => (
            RuntimeErrorCodeV1::PipelineCodeFailed,
            CODE_PACKAGE_REFUSED_MESSAGE,
            false,
        ),
        RuntimeFailureKind::CodePreparationUnconfirmed => (
            RuntimeErrorCodeV1::PipelineCodeFailed,
            "Code dependency preparation could not be confirmed. The preparation job was not restarted. Later nodes did not run. Ask your administrator to reconcile the existing attempt before retrying. Share the support reference.",
            false,
        ),
        RuntimeFailureKind::CodeDeadlineInsufficient => (
            RuntimeErrorCodeV1::PipelineCodeFailed,
            CODE_DEADLINE_INSUFFICIENT_MESSAGE,
            false,
        ),
        RuntimeFailureKind::FanoutDeadlineInsufficient => (
            RuntimeErrorCodeV1::PipelineToolFailed,
            FANOUT_DEADLINE_INSUFFICIENT_MESSAGE,
            false,
        ),
        RuntimeFailureKind::PipelineCodeFailed => (
            RuntimeErrorCodeV1::PipelineCodeFailed,
            "The pipeline stopped at a Code node. Check its source, selected input, and sandbox limits. Later nodes did not run. Share the support reference with your administrator before retrying.",
            false,
        ),
        RuntimeFailureKind::PipelineResultLimit => (
            RuntimeErrorCodeV1::PipelineResultLimit,
            "The pipeline stopped because a tool result exceeds the node state size limit. Use smaller batches or reduce the returned data. Later nodes did not run.",
            false,
        ),
        RuntimeFailureKind::OutputProjectionLimit => (
            RuntimeErrorCodeV1::OutputDeliveryLimit,
            "The run stopped because its output exceeded the delivery limit. Some results may be missing. Share the support reference with your administrator before repeating actions.",
            false,
        ),
        RuntimeFailureKind::DependencyUnavailable => (
            RuntimeErrorCodeV1::DependencyUnavailable,
            "A required runtime dependency is unavailable.",
            true,
        ),
        RuntimeFailureKind::DeadlineExceeded => (
            RuntimeErrorCodeV1::DeadlineExceeded,
            "The execution deadline was exceeded.",
            true,
        ),
        RuntimeFailureKind::AuthorizationFailed => (
            RuntimeErrorCodeV1::AuthorizationFailed,
            "Execution authorization failed.",
            false,
        ),
        RuntimeFailureKind::ToolkitRunAuthorizationFailed => (
            RuntimeErrorCodeV1::AuthorizationFailed,
            TOOLKIT_RUN_AUTHORIZATION_FAILED_MESSAGE,
            false,
        ),
        RuntimeFailureKind::Cancelled => (
            RuntimeErrorCodeV1::Cancelled,
            "Execution was cancelled.",
            false,
        ),
        RuntimeFailureKind::ResultRefused => (
            RuntimeErrorCodeV1::ResultRefused,
            "The index result was refused by the platform.",
            false,
        ),
        RuntimeFailureKind::RecoveryRefused => (
            RuntimeErrorCodeV1::RecoveryRefused,
            RECOVERY_REFUSED_MESSAGE,
            false,
        ),
        RuntimeFailureKind::RecoveryFrontierUnsupported => (
            RuntimeErrorCodeV1::RecoveryFrontierUnsupported,
            RECOVERY_FRONTIER_UNSUPPORTED_MESSAGE,
            false,
        ),
        RuntimeFailureKind::RecoveryFrontierAgentStep => (
            RuntimeErrorCodeV1::RecoveryFrontierUnsupported,
            RECOVERY_FRONTIER_AGENT_STEP_MESSAGE,
            false,
        ),
        RuntimeFailureKind::OutputContinuationExhausted => (
            RuntimeErrorCodeV1::OutputContinuationExhausted,
            "Continuation could not finish. The model response is incomplete.",
            false,
        ),
        RuntimeFailureKind::ModelTimeout => (
            RuntimeErrorCodeV1::ModelTimeout,
            "The model did not respond in time. Try again; if this continues, ask an administrator to check the model connection.",
            true,
        ),
        RuntimeFailureKind::ModelRateLimited => (
            RuntimeErrorCodeV1::ModelRateLimited,
            "The model service reached its request limit. Wait briefly and try again, or select another model.",
            true,
        ),
        RuntimeFailureKind::ModelAccessDenied => (
            RuntimeErrorCodeV1::ModelAccessDenied,
            "The model service denied access. Ask an administrator to check the model credentials and project permissions.",
            false,
        ),
        RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Unknown) => (
            RuntimeErrorCodeV1::ModelBudgetExhausted,
            "The model budget is exhausted. Ask an administrator to check the project budget or provider billing before retrying.",
            false,
        ),
        // Main maps these two registered messages to the public codes
        // PROJECT_BUDGET_EXHAUSTED and MEMBER_BUDGET_EXHAUSTED (#6732).
        RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Project) => (
            RuntimeErrorCodeV1::ModelBudgetExhausted,
            "The shared model budget of this project is exhausted. Requests are unavailable until the budget resets or an administrator raises the limit.",
            false,
        ),
        RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Member) => (
            RuntimeErrorCodeV1::ModelBudgetExhausted,
            "Your budget in this project is exhausted. Requests are unavailable until the budget resets or an administrator raises your limit.",
            false,
        ),
        // Main maps this registered message to the public code
        // MODEL_PROVIDER_QUOTA_REFUSED (#4904).
        RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Provider) => (
            RuntimeErrorCodeV1::ModelBudgetExhausted,
            "The model provider refused the request because of its own quota or billing. Ask an administrator to check the provider account.",
            false,
        ),
        RuntimeFailureKind::ModelRequestRejected => (
            RuntimeErrorCodeV1::ModelRequestRejected,
            "The model service rejected this request. Check the selected model and its settings, or ask an administrator to inspect the execution logs.",
            false,
        ),
        RuntimeFailureKind::ModelGuardrailBlocked => (
            RuntimeErrorCodeV1::ModelGuardrailBlocked,
            "A content guardrail blocked this request, so change the content and try again, or ask an administrator which control stopped it.",
            false,
        ),
        RuntimeFailureKind::ModelResponseInvalid => (
            RuntimeErrorCodeV1::ModelResponseInvalid,
            "The model returned an incomplete or invalid response. Try again or select another model. Report repeated failures to an administrator.",
            true,
        ),
        RuntimeFailureKind::ModelResponseUnreadable => (
            RuntimeErrorCodeV1::ModelResponseInvalid,
            MODEL_RESPONSE_UNREADABLE_MESSAGE,
            true,
        ),
        RuntimeFailureKind::ContextBudgetExceeded => (
            RuntimeErrorCodeV1::ContextBudgetExceeded,
            "The model input exceeds the available context budget. Enable compaction, reduce attached content, or select a model with a larger context window.",
            false,
        ),
        RuntimeFailureKind::ModelRequestTooLarge => (
            RuntimeErrorCodeV1::ModelRequestTooLarge,
            "The model request exceeds the transport size limit. Reduce attached content or tool results. A larger token window alone may not resolve this.",
            false,
        ),
        RuntimeFailureKind::ModelUnavailable => (
            RuntimeErrorCodeV1::ModelUnavailable,
            "The model service could not be reached or is temporarily unavailable. Try again; ask an administrator to check the connection if it persists.",
            true,
        ),
        RuntimeFailureKind::ModelProviderFailure => (
            RuntimeErrorCodeV1::ModelProviderFailure,
            "The model service reported an error while generating the response. Try again or select another model. An administrator can inspect the execution logs.",
            true,
        ),
        RuntimeFailureKind::CapReached(cap) => (
            RuntimeErrorCodeV1::ResourceExhausted,
            cap_reached_message(cap),
            false,
        ),
        RuntimeFailureKind::OutputContractViolation => (
            RuntimeErrorCodeV1::ModelResponseInvalid,
            OUTPUT_CONTRACT_VIOLATION_MESSAGE,
            false,
        ),
        RuntimeFailureKind::Internal => (
            RuntimeErrorCodeV1::Internal,
            "The runtime operation failed.",
            false,
        ),
    }
}

pub(crate) fn runtime_error(kind: RuntimeFailureKind) -> RuntimeErrorV1 {
    let (code, safe_message, retryable) = runtime_error_policy(kind);
    RuntimeErrorV1 {
        code: code as i32,
        safe_message: safe_message.to_owned(),
        retryable,
        ..Default::default()
    }
}

/// Main refuses a runtime failure frame whose safe message is longer than this
/// (`MaxRuntimeFailureSafeMessageBytes` in
/// `services/elitea-main/internal/application/output/runtime_failure.go`; a parity test
/// keeps the two equal). A refused terminal frame strands the run (FU-290), so every
/// registered message stays within it.
#[cfg(test)]
const MAX_RUNTIME_FAILURE_SAFE_MESSAGE_BYTES: usize = 256;

/// Every failure kind whose `(code, message, retryable)` Main admits as canonical.
const REGISTERED_RUNTIME_FAILURES: &[RuntimeFailureKind] = &[
    RuntimeFailureKind::UnsupportedCapability,
    RuntimeFailureKind::IncompatibleVersion,
    RuntimeFailureKind::InvalidInput,
    RuntimeFailureKind::ResourceExhausted,
    RuntimeFailureKind::ExecutionInputLimit,
    RuntimeFailureKind::ExecutionInputFieldLimit(super::InputLimitField::UserMessage),
    RuntimeFailureKind::ExecutionInputFieldLimit(super::InputLimitField::ChatHistory),
    RuntimeFailureKind::ExecutionInputFieldLimit(super::InputLimitField::AgentSettings),
    RuntimeFailureKind::ExecutionInputFieldLimit(super::InputLimitField::ToolConfiguration),
    RuntimeFailureKind::OutputProjectionLimit,
    RuntimeFailureKind::PipelineInputInvalid,
    RuntimeFailureKind::PipelineChildInputTypeInvalid,
    RuntimeFailureKind::PipelineNodeTypeNotAvailable,
    RuntimeFailureKind::ApplicationCompositionInvalid,
    RuntimeFailureKind::ApplicationCompositionTooLarge,
    RuntimeFailureKind::PipelineInputLimit,
    RuntimeFailureKind::PipelinePromptLimit,
    RuntimeFailureKind::PipelineDefinitionInvalid,
    RuntimeFailureKind::PipelineToolUnavailable,
    RuntimeFailureKind::PipelineToolFailed,
    RuntimeFailureKind::FanoutMemberFailed,
    RuntimeFailureKind::FanoutAgentCallsPipeline,
    RuntimeFailureKind::FanoutAgentToolPipelineUnsupported,
    RuntimeFailureKind::FanoutDeadlineInsufficient,
    RuntimeFailureKind::PipelineResultInvalid,
    RuntimeFailureKind::PipelineResultLimit,
    RuntimeFailureKind::PipelineCodeFailed,
    RuntimeFailureKind::CodePreparationFailed,
    RuntimeFailureKind::CodePreparationCancelled,
    RuntimeFailureKind::CodePreparationUnconfirmed,
    RuntimeFailureKind::CodePackageNotAllowed,
    RuntimeFailureKind::CodePackageLockMismatch,
    RuntimeFailureKind::CodeImportRefused,
    RuntimeFailureKind::CodePackageRefused,
    RuntimeFailureKind::CodeDeadlineInsufficient,
    RuntimeFailureKind::DependencyUnavailable,
    RuntimeFailureKind::DeadlineExceeded,
    RuntimeFailureKind::AuthorizationFailed,
    RuntimeFailureKind::ToolkitRunAuthorizationFailed,
    RuntimeFailureKind::Cancelled,
    RuntimeFailureKind::ResultRefused,
    RuntimeFailureKind::RecoveryRefused,
    RuntimeFailureKind::RecoveryFrontierUnsupported,
    RuntimeFailureKind::RecoveryFrontierAgentStep,
    RuntimeFailureKind::CapReached(RunCap::MaxToolCalls),
    RuntimeFailureKind::CapReached(RunCap::MaxModelTurns),
    RuntimeFailureKind::CapReached(RunCap::MaxRecordsRead),
    RuntimeFailureKind::CapReached(RunCap::MaxBrowserSeconds),
    RuntimeFailureKind::CapReached(RunCap::BrowserMonthlyQuota),
    RuntimeFailureKind::OutputContractViolation,
    RuntimeFailureKind::OutputContinuationExhausted,
    RuntimeFailureKind::ModelTimeout,
    RuntimeFailureKind::ModelRateLimited,
    RuntimeFailureKind::ModelAccessDenied,
    RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Unknown),
    RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Project),
    RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Member),
    RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Provider),
    RuntimeFailureKind::ModelRequestRejected,
    RuntimeFailureKind::ModelGuardrailBlocked,
    RuntimeFailureKind::ModelResponseInvalid,
    RuntimeFailureKind::ModelResponseUnreadable,
    RuntimeFailureKind::ContextBudgetExceeded,
    RuntimeFailureKind::ModelRequestTooLarge,
    RuntimeFailureKind::ModelUnavailable,
    RuntimeFailureKind::ModelProviderFailure,
    RuntimeFailureKind::Internal,
];

/// Whether `frame` is a Code failure carrying the failed program's output.
fn carries_code_output(frame: &ExecutionOutputFrameV1) -> bool {
    matches!(
        frame.payload.as_ref(),
        Some(execution_output_frame_v1::Payload::RuntimeError(error))
            if is_code_failure_with_output(error)
    )
}

/// Whether `error` is the registered Code failure followed by the program's
/// bounded output (#2227), as Main admits it.
fn is_code_failure_with_output(error: &RuntimeErrorV1) -> bool {
    let registered = runtime_error(RuntimeFailureKind::PipelineCodeFailed);
    error.code == registered.code
        && error.retryable == registered.retryable
        && super::terminal_detail::detail_of(&error.safe_message, &registered.safe_message)
            .is_some()
}

/// Whether `error` is the registered unreadable-answer failure followed by the
/// model's name (#4114), as Main admits it.
fn is_unreadable_with_model(error: &RuntimeErrorV1) -> bool {
    let registered = runtime_error(RuntimeFailureKind::ModelResponseUnreadable);
    error.code == registered.code
        && error.retryable == registered.retryable
        && super::model_detail::model_of(&error.safe_message, &registered.safe_message).is_some()
}

/// The failures that may carry one line for the pipeline's author.
const fn is_pipeline_authoring_failure(kind: RuntimeFailureKind) -> bool {
    matches!(
        kind,
        RuntimeFailureKind::PipelinePromptLimit
            | RuntimeFailureKind::PipelineDefinitionInvalid
            | RuntimeFailureKind::CodeImportRefused
            | RuntimeFailureKind::CodePackageRefused
    )
}

/// The authoring failure `error` is, when it is that registered failure
/// followed by its line (#4243, #4245, #4666), as Main admits it.
fn pipeline_failure_with_detail(error: &RuntimeErrorV1) -> Option<RuntimeFailureKind> {
    [
        RuntimeFailureKind::PipelinePromptLimit,
        RuntimeFailureKind::PipelineDefinitionInvalid,
        RuntimeFailureKind::CodeImportRefused,
        RuntimeFailureKind::CodePackageRefused,
    ]
    .into_iter()
    .find(|kind| {
        let registered = runtime_error(*kind);
        error.code == registered.code
            && error.retryable == registered.retryable
            && super::pipeline_detail::detail_of(&error.safe_message, &registered.safe_message)
                .is_some()
    })
}

fn canonical_runtime_failure(error: &RuntimeErrorV1) -> Option<RuntimeFailureKind> {
    // #2227: the Code failure with its program's output is that kind's own
    // frame, so it validates, restores and replays exactly like a registered one.
    if is_code_failure_with_output(error) {
        return Some(RuntimeFailureKind::PipelineCodeFailed);
    }
    if is_unreadable_with_model(error) {
        return Some(RuntimeFailureKind::ModelResponseUnreadable);
    }
    if let Some(kind) = pipeline_failure_with_detail(error) {
        return Some(kind);
    }
    // The discovery cause (#4053) rides on a registered failure without
    // changing which one it is.
    let bare = RuntimeErrorV1 {
        discovery_cause: 0,
        discovery_http_status: 0,
        ..error.clone()
    };
    REGISTERED_RUNTIME_FAILURES
        .iter()
        .copied()
        .find(|kind| runtime_error(*kind) == bare)
}

fn validate_result_command_binding(
    verified: &VerifiedAgentCommand,
    result: &AgentExecutionResultV1,
) -> Result<(), ProtocolError> {
    let command = verified.command();
    let Some(input) = command.input_bundle_ref.as_ref() else {
        return Err(ProtocolError::InvalidInput(
            "the agent result does not match its command binding",
        ));
    };
    let Some(worker_command_v1::CapabilityCommand::AgentExecution(agent)) =
        command.capability_command.as_ref()
    else {
        return Err(ProtocolError::InvalidInput(
            "the agent result does not match its command binding",
        ));
    };
    if result.input_bundle_id != input.input_bundle_id
        || result.input_bundle_digest != input.digest
        || result.request_entry_id != agent.request_entry_id
    {
        return Err(ProtocolError::InvalidInput(
            "the agent result does not match its command binding",
        ));
    }
    Ok(())
}

fn validate_toolkit_execute_read_result(
    verified: &VerifiedToolkitExecuteReadCommand,
    result: &ToolkitExecuteReadResultV1,
) -> Result<(), ProtocolError> {
    let command = verified.command();
    let input = command
        .input_bundle_ref
        .as_ref()
        .ok_or_else(malformed_restored_output)?;
    let Some(worker_command_v1::CapabilityCommand::ToolkitExecuteRead(toolkit)) =
        command.capability_command.as_ref()
    else {
        return Err(malformed_restored_output());
    };
    let identities = [
        result.request_entry_id.as_str(),
        result.request_entry_version.as_str(),
        result.toolkit_type.as_str(),
        result.toolkit_name.as_str(),
        result.tool_name.as_str(),
    ];
    if result.input_bundle_id != input.input_bundle_id
        || result.input_bundle_digest != input.digest
        || result.request_entry_id != toolkit.request_entry_id
        || identities.iter().any(|value| {
            value.is_empty()
                || value.len() > MAX_TOOLKIT_IDENTITY_BYTES
                || value
                    .bytes()
                    .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
        })
        || !valid_sha256(result.request_content_digest.as_ref())
        || result.result_json.is_empty()
        || result.result_json.len() > MAX_TOOLKIT_EXECUTE_READ_RESULT_BYTES
    {
        return Err(malformed_restored_output());
    }
    let value: serde_json::Value =
        serde_json::from_slice(&result.result_json).map_err(|_| malformed_restored_output())?;
    if serde_json::to_vec(&value).ok().as_deref() != Some(result.result_json.as_slice()) {
        return Err(malformed_restored_output());
    }
    Ok(())
}

fn validate_toolkit_terminal_shape(
    verified: &VerifiedToolkitExecuteReadCommand,
    frame: &ExecutionOutputFrameV1,
    event_type: ExecutionOutputEventTypeV1,
) -> Result<(), ProtocolError> {
    if !frame.terminal
        || frame.event_type != event_type as i32
        || frame.logical_output_id != verified.logical_output_id()
    {
        return Err(malformed_restored_output());
    }
    Ok(())
}

/// Main's bounds on the typed index summary
/// (`internal/application/output/index_ingest.go`).
const MAX_INDEX_SUMMARY_MESSAGE_BYTES: usize = 48 * 1024;
const MAX_INDEX_SKIP_REASONS: usize = 32;
const MAX_INDEX_SKIP_REASON_BYTES: usize = 64;
const MAX_INDEX_DOCUMENT_KEY_BYTES: usize = 4096;
const MAX_INDEX_DOCUMENT_VERSION_BYTES: usize = 1024;
/// The most documents (and the most removed keys) one result lists.
pub(crate) const MAX_INDEX_RESULT_DOCUMENTS: usize = 4096;

/// The result must restate the signed command's input references and carry
/// the typed summary the Rust runtime always produces, within Main's bounds
/// (`IndexIngestResult.Validate`); the frame's proposed outcome follows the
/// summary's status, as Main's `indexIngestFrame` derives it.
fn validate_index_ingest_result(
    verified: &VerifiedToolkitExecuteReadCommand,
    result: &IndexIngestResultV1,
) -> Result<ExecutionOutcomeV1, ProtocolError> {
    let command = verified.command();
    let input = command
        .input_bundle_ref
        .as_ref()
        .ok_or_else(malformed_restored_output)?;
    let Some(worker_command_v1::CapabilityCommand::IndexIngest(index)) =
        command.capability_command.as_ref()
    else {
        return Err(malformed_restored_output());
    };
    if result.input_bundle_id != input.input_bundle_id
        || result.input_bundle_digest != input.digest
        || result.result_artifact.is_some()
    {
        return Err(malformed_restored_output());
    }
    validate_index_binding(
        result.toolkit_configuration.as_ref(),
        &index.toolkit_configuration_entry_id,
    )?;
    validate_index_binding(
        result.tool_parameters.as_ref(),
        &index.tool_parameters_entry_id,
    )?;
    validate_index_binding(result.llm_model.as_ref(), &index.llm_model_entry_id)?;
    validate_index_binding(
        result.llm_configuration.as_ref(),
        &index.llm_configuration_entry_id,
    )?;
    validate_index_binding(result.mcp_tokens.as_ref(), &index.mcp_tokens_entry_id)?;
    match (
        result.embedding_binding.as_ref(),
        index.embedding_binding.as_ref(),
    ) {
        (None, None) => {}
        (Some(reported), Some(pinned)) if reported == pinned => {}
        _ => return Err(malformed_restored_output()),
    }
    let summary = result
        .result_summary
        .as_ref()
        .ok_or_else(malformed_restored_output)?;
    validate_index_summary(summary, index)
}

fn validate_index_binding(
    binding: Option<&IndexIngestInputBindingV1>,
    entry_id: &str,
) -> Result<(), ProtocolError> {
    match binding {
        None if entry_id.is_empty() => Ok(()),
        Some(binding)
            if !entry_id.is_empty()
                && binding.entry_id == entry_id
                && valid_toolkit_identity(&binding.immutable_version)
                && valid_sha256(binding.content_digest.as_ref()) =>
        {
            Ok(())
        }
        _ => Err(malformed_restored_output()),
    }
}

fn validate_index_summary(
    summary: &IndexIngestSummaryV1,
    index: &IndexIngestCommandV1,
) -> Result<ExecutionOutcomeV1, ProtocolError> {
    let status =
        IndexIngestStatusV1::try_from(summary.status).map_err(|_| malformed_restored_output())?;
    let terminal = IndexIngestTerminalStateV1::try_from(summary.terminal_state)
        .map_err(|_| malformed_restored_output())?;
    if summary.message.is_empty()
        || summary.message.len() > MAX_INDEX_SUMMARY_MESSAGE_BYTES
        || summary.message.contains('\0')
    {
        return Err(malformed_restored_output());
    }
    let state_matches = match terminal {
        IndexIngestTerminalStateV1::Unspecified => {
            summary.indexed == 0 && summary.updated == 0 && summary.reindex.is_none()
        }
        IndexIngestTerminalStateV1::Created
        | IndexIngestTerminalStateV1::Completed
        | IndexIngestTerminalStateV1::ScheduledReindex => status == IndexIngestStatusV1::Ok,
        IndexIngestTerminalStateV1::Failed => status == IndexIngestStatusV1::Error,
        // A run stopped after it touched the store: an error summary that
        // describes the store, so it must carry the totals.
        IndexIngestTerminalStateV1::Cancelled => {
            status == IndexIngestStatusV1::Error && summary.total_documents.is_some()
        }
        IndexIngestTerminalStateV1::PartlyIndexed => status == IndexIngestStatusV1::PartlyIndexed,
    };
    if !state_matches || status == IndexIngestStatusV1::Unspecified {
        return Err(malformed_restored_output());
    }
    if summary.skipped.len() > MAX_INDEX_SKIP_REASONS
        || summary.skipped.keys().any(|reason| {
            reason.is_empty()
                || reason.len() > MAX_INDEX_SKIP_REASON_BYTES
                || !reason
                    .bytes()
                    .next()
                    .is_some_and(|b| b.is_ascii_lowercase())
                || !reason
                    .bytes()
                    .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_')
        })
    {
        return Err(malformed_restored_output());
    }
    if (summary.embedding_model.is_empty()) != (summary.embedding_dimension == 0)
        || summary.embedding_dimension > 65_535
        || summary.embedding_model.len() > MAX_SAFE_STRING_BYTES
        || summary.embedding_model.contains('\0')
    {
        return Err(malformed_restored_output());
    }
    // A result that names another space than the command expects is the
    // mismatch the worker must have refused before writing; it never leaves
    // this worker as a success.
    if !index.expected_embedding_model.is_empty()
        && !summary.embedding_model.is_empty()
        && status != IndexIngestStatusV1::Error
        && (summary.embedding_model != index.expected_embedding_model
            || summary.embedding_dimension != index.expected_embedding_dimension)
    {
        return Err(malformed_restored_output());
    }
    if summary.documents.len() > MAX_INDEX_RESULT_DOCUMENTS
        || summary.removed_document_keys.len() > MAX_INDEX_RESULT_DOCUMENTS
    {
        return Err(malformed_restored_output());
    }
    // The totals are a pair with one presence; a whole-index statement is
    // about an untruncated list whose length its totals count
    // (`IndexIngestResult.validateDocuments`).
    // Unchanged documents are documents the store holds, so the count needs
    // known totals and cannot exceed them.
    if summary.total_documents.is_some() != summary.total_chunks.is_some()
        || summary.unchanged_documents.is_some_and(|unchanged| {
            summary
                .total_documents
                .is_none_or(|total| unchanged > total)
        })
        || (summary.whole_index_record
            && (summary.documents_truncated
                || summary.total_documents != Some(summary.documents.len() as u64)))
    {
        return Err(malformed_restored_output());
    }
    let mut seen = std::collections::BTreeSet::new();
    for key in summary
        .documents
        .iter()
        .map(|document| document.document_key.as_str())
        .chain(summary.removed_document_keys.iter().map(String::as_str))
    {
        if key.is_empty()
            || key.len() > MAX_INDEX_DOCUMENT_KEY_BYTES
            || key.contains('\0')
            || !seen.insert(key)
        {
            return Err(malformed_restored_output());
        }
    }
    if summary
        .documents
        .iter()
        .any(|document| document.version.len() > MAX_INDEX_DOCUMENT_VERSION_BYTES)
    {
        return Err(malformed_restored_output());
    }
    Ok(match (terminal, status) {
        (IndexIngestTerminalStateV1::Cancelled, _) => ExecutionOutcomeV1::Cancelled,
        (_, IndexIngestStatusV1::Error) => ExecutionOutcomeV1::Failed,
        _ => ExecutionOutcomeV1::Succeeded,
    })
}

fn valid_toolkit_identity(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_TOOLKIT_IDENTITY_BYTES
        && !value
            .bytes()
            .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
}

fn validate_toolkit_call_tool_result(
    verified: &VerifiedToolkitExecuteReadCommand,
    result: &ToolkitCallToolResultV1,
) -> Result<ExecutionOutcomeV1, ProtocolError> {
    let command = verified.command();
    let input = command
        .input_bundle_ref
        .as_ref()
        .ok_or_else(malformed_restored_output)?;
    let Some(worker_command_v1::CapabilityCommand::ToolkitCallTool(toolkit)) =
        command.capability_command.as_ref()
    else {
        return Err(malformed_restored_output());
    };
    if result.toolkit_type != toolkit.toolkit_type
        || result.tool_name != toolkit.tool_name
        || result.input_bundle_id != input.input_bundle_id
        || result.input_bundle_digest != input.digest
        || result.settings_entry_id != toolkit.settings_entry_id
        || result.arguments_entry_id != toolkit.arguments_entry_id
        || !valid_toolkit_identity(&result.settings_entry_version)
        || !valid_sha256(result.settings_content_digest.as_ref())
        || !valid_sha256(result.arguments_content_digest.as_ref())
        || result.result_artifact.is_some()
    {
        return Err(malformed_restored_output());
    }
    let summary = result
        .result_summary
        .as_ref()
        .ok_or_else(malformed_restored_output)?;
    validate_toolkit_call_tool_summary(toolkit, summary)
}

fn validate_toolkit_call_tool_summary(
    toolkit: &ToolkitCallToolCommandV1,
    summary: &ToolkitCallToolSummaryV1,
) -> Result<ExecutionOutcomeV1, ProtocolError> {
    let status = ToolkitCallToolStatusV1::try_from(summary.status)
        .map_err(|_| malformed_restored_output())?;
    if summary.result_json.len() > MAX_TOOLKIT_EXECUTE_READ_RESULT_BYTES
        || summary.error_message.len() > MAX_SAFE_STRING_BYTES
        || summary
            .error_message
            .bytes()
            .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
        || (summary.truncated && !summary.result_json.is_empty())
        || (summary.authorization_required.is_some()
            != (status == ToolkitCallToolStatusV1::AuthorizationRequired))
    {
        return Err(malformed_restored_output());
    }
    if !summary.result_json.is_empty() {
        let value: serde_json::Value =
            serde_json::from_str(&summary.result_json).map_err(|_| malformed_restored_output())?;
        if serde_json::to_string(&value).ok().as_ref() != Some(&summary.result_json) {
            return Err(malformed_restored_output());
        }
    }
    match status {
        ToolkitCallToolStatusV1::Ok => {
            if !summary.error_message.is_empty()
                || (!summary.truncated && summary.result_json.is_empty())
            {
                return Err(malformed_restored_output());
            }
            Ok(ExecutionOutcomeV1::Succeeded)
        }
        ToolkitCallToolStatusV1::ToolError => {
            if summary.error_message.is_empty() {
                return Err(malformed_restored_output());
            }
            Ok(ExecutionOutcomeV1::Succeeded)
        }
        ToolkitCallToolStatusV1::UnsupportedToolkit
        | ToolkitCallToolStatusV1::UnknownTool
        | ToolkitCallToolStatusV1::EffectRefused
        | ToolkitCallToolStatusV1::PolicyRefused
        | ToolkitCallToolStatusV1::SensitiveRefused => {
            if summary.error_message.is_empty()
                || !summary.result_json.is_empty()
                || summary.truncated
            {
                return Err(malformed_restored_output());
            }
            Ok(ExecutionOutcomeV1::Failed)
        }
        ToolkitCallToolStatusV1::AuthorizationRequired => {
            if summary.error_message != TOOLKIT_AUTHORIZATION_REQUIRED_MESSAGE
                || !summary.result_json.is_empty()
                || summary.truncated
            {
                return Err(malformed_restored_output());
            }
            let challenge = summary
                .authorization_required
                .as_ref()
                .ok_or_else(malformed_restored_output)?;
            validate_toolkit_authorization_required(toolkit, challenge)?;
            Ok(ExecutionOutcomeV1::Succeeded)
        }
        ToolkitCallToolStatusV1::Unspecified => Err(malformed_restored_output()),
    }
}

fn validate_toolkit_authorization_required(
    toolkit: &ToolkitCallToolCommandV1,
    challenge: &ToolkitAuthorizationRequiredV1,
) -> Result<(), ProtocolError> {
    if challenge.toolkit_type != toolkit.toolkit_type
        || challenge.toolkit_id != toolkit.toolkit_id
        || !valid_toolkit_identity(&challenge.toolkit_id)
        || challenge.toolkit_id.chars().any(char::is_control)
        || challenge.server_url.len() > MAX_TOOLKIT_AUTH_URL_BYTES
        || challenge.resource_metadata_url.len() > MAX_TOOLKIT_AUTH_URL_BYTES
        || challenge.server_url.chars().any(char::is_control)
        || challenge
            .resource_metadata_url
            .chars()
            .any(char::is_control)
        || challenge.resource_metadata_json.len() > MAX_TOOLKIT_AUTH_METADATA_BYTES
    {
        return Err(malformed_restored_output());
    }
    let requirement = DelegatedAuthorizationRequirement::new(
        challenge.toolkit_name.clone(),
        challenge.toolkit_type.clone(),
        challenge.server_url.clone(),
        (!challenge.resource_metadata_url.is_empty())
            .then(|| challenge.resource_metadata_url.clone()),
        None,
    )
    .ok_or_else(malformed_restored_output)?;
    if !challenge.resource_metadata_json.is_empty() {
        let metadata: serde_json::Value = serde_json::from_slice(&challenge.resource_metadata_json)
            .map_err(|_| malformed_restored_output())?;
        if serde_json::to_vec(&metadata).ok().as_deref()
            != Some(challenge.resource_metadata_json.as_slice())
            || metadata
                .get("toolkit_id")
                .is_some_and(|id| id.as_str() != Some(toolkit.toolkit_id.as_str()))
        {
            return Err(malformed_restored_output());
        }
        requirement
            .with_resource_metadata(metadata)
            .ok_or_else(malformed_restored_output)?;
    }
    Ok(())
}

fn validate_toolkit_available_tools_result(
    verified: &VerifiedToolkitExecuteReadCommand,
    result: &ToolkitAvailableToolsResultV1,
) -> Result<(), ProtocolError> {
    let command = verified.command();
    let input = command
        .input_bundle_ref
        .as_ref()
        .ok_or_else(malformed_restored_output)?;
    let Some(worker_command_v1::CapabilityCommand::ToolkitAvailableTools(toolkit)) =
        command.capability_command.as_ref()
    else {
        return Err(malformed_restored_output());
    };
    if result.toolkit_type != toolkit.toolkit_type
        || result.input_bundle_id != input.input_bundle_id
        || result.input_bundle_digest != input.digest
        || result.settings_entry_id != toolkit.settings_entry_id
        || !valid_toolkit_identity(&result.settings_entry_version)
        || !valid_sha256(result.settings_content_digest.as_ref())
    {
        return Err(malformed_restored_output());
    }
    let artifact = result
        .result_artifact
        .as_ref()
        .ok_or_else(malformed_restored_output)?;
    if !valid_toolkit_identity(&artifact.artifact_id)
        || !valid_toolkit_identity(&artifact.immutable_version)
        || artifact.media_type != "application/vnd.elitea.toolkit-available-tools.v1+json"
        || artifact.classification != "tenant-confidential"
        || artifact.byte_length == 0
        || artifact.byte_length > MAX_TOOLKIT_DISCOVERY_RESULT_BYTES
        || !valid_sha256(artifact.digest.as_ref())
    {
        return Err(malformed_restored_output());
    }
    Ok(())
}

/// The result must restate the signed command's identity and bindings, and
/// may carry only Main's closed issue vocabulary in its canonical order: Main
/// refuses a frame that does not (`ValidationResult.Validate`).
fn validate_configuration_validation_result(
    verified: &VerifiedToolkitExecuteReadCommand,
    result: &ConfigurationValidationResultV1,
) -> Result<(), ProtocolError> {
    let command = verified.command();
    let input = command
        .input_bundle_ref
        .as_ref()
        .ok_or_else(malformed_restored_output)?;
    let Some(worker_command_v1::CapabilityCommand::ConfigurationValidation(validation)) =
        command.capability_command.as_ref()
    else {
        return Err(malformed_restored_output());
    };
    if result.configuration_revision_id != validation.configuration_revision_id
        || result.configuration_type != validation.configuration_type
        || result.catalog_revision != validation.catalog_revision
        || result.catalog_digest != validation.catalog_digest
        || result.schema_id != validation.schema_id
        || result.schema_revision != validation.schema_revision
        || result.schema_digest != validation.schema_digest
        || result.input_bundle_id != input.input_bundle_id
        || result.input_bundle_digest != input.digest
        || result.settings_entry_id != validation.settings_entry_id
        || !valid_toolkit_identity(&result.settings_entry_version)
        || !valid_sha256(result.settings_content_digest.as_ref())
        || result.valid != result.issues.is_empty()
        || result.issues.len() > crate::validation::MAX_ISSUES
    {
        return Err(malformed_restored_output());
    }
    let mut previous: Option<(&str, &str)> = None;
    for issue in &result.issues {
        let canonical = crate::validation::IssueCode::from_wire(&issue.code)
            .ok_or_else(malformed_restored_output)?;
        if issue.safe_message != canonical.safe_message()
            || issue.json_pointer.len() > MAX_SAFE_STRING_BYTES
        {
            return Err(malformed_restored_output());
        }
        let key = (issue.json_pointer.as_str(), issue.code.as_str());
        // Strictly increasing by (pointer, code): sorted and no duplicates.
        if previous.is_some_and(|last| last >= key) {
            return Err(malformed_restored_output());
        }
        previous = Some(key);
    }
    Ok(())
}

fn valid_sha256(value: Option<&DigestV1>) -> bool {
    value.is_some_and(|digest| {
        digest.algorithm == DigestAlgorithmV1::Sha256 as i32
            && digest.value.len() == 32
            && digest.value.iter().any(|byte| *byte != 0)
    })
}

fn sha256(payload: &[u8]) -> DigestV1 {
    DigestV1 {
        algorithm: DigestAlgorithmV1::Sha256 as i32,
        value: digest::digest(&digest::SHA256, payload).as_ref().to_vec(),
    }
}

fn validate_fence(fence: &ExecutionFenceV1) -> Result<(), ProtocolError> {
    if fence.workload_session_id.is_empty()
        || fence.producer_id.is_empty()
        || fence.claim_attempt == 0
        || fence.lease_epoch == 0
        || fence.fence_token.len() != 32
        || fence.fence_token.iter().all(|byte| *byte == 0)
    {
        return Err(ProtocolError::InvalidInput(
            "the worker command fence is malformed",
        ));
    }
    if fence.workload_session_id.len() > MAX_SAFE_STRING_BYTES
        || fence.producer_id.len() > MAX_SAFE_STRING_BYTES
    {
        return Err(ProtocolError::ResourceExhausted(
            "the worker command fence exceeds the string limit",
        ));
    }
    Ok(())
}

#[cfg(test)]
mod code_failure_output_tests {
    use super::*;

    /// #2227: the registered Code failure followed by the program's bounded
    /// output is that kind's own message, not an older build's unregistered
    /// text; any other text after the sentence is neither.
    #[test]
    fn only_the_exact_sentence_and_a_clean_bound_output_are_a_code_failure_with_output() {
        let registered = runtime_error(RuntimeFailureKind::PipelineCodeFailed);
        let with = |message: String| RuntimeErrorV1 {
            safe_message: message,
            ..registered.clone()
        };
        let carried = super::super::terminal_detail::with_detail(
            &registered.safe_message,
            "Error: boom\n  at main.js:1",
        );
        assert!(is_code_failure_with_output(&with(carried.clone())));
        // It is that kind's own frame: it validates, restores and replays
        // exactly, and a Main that refuses it gets the sentence alone.
        assert_eq!(
            canonical_runtime_failure(&with(carried.clone())),
            Some(RuntimeFailureKind::PipelineCodeFailed)
        );
        let frame = ExecutionOutputFrameV1 {
            terminal: true,
            payload: Some(execution_output_frame_v1::Payload::RuntimeError(with(
                carried,
            ))),
            ..Default::default()
        };
        assert!(carries_code_output(&frame));
        assert_eq!(
            refused_terminal_replacement(&frame),
            Some(RuntimeFailureKind::PipelineCodeFailed)
        );
        let bare = ExecutionOutputFrameV1 {
            terminal: true,
            payload: Some(execution_output_frame_v1::Payload::RuntimeError(
                registered.clone(),
            )),
            ..Default::default()
        };
        assert!(!carries_code_output(&bare));
        assert_eq!(refused_terminal_replacement(&bare), None);
        assert!(!is_code_failure_with_output(&registered));
        assert!(!is_code_failure_with_output(&with(format!(
            "{} Error: boom",
            registered.safe_message
        ))));
        assert_eq!(
            canonical_runtime_failure(&with(format!("{} Error: boom", registered.safe_message))),
            None
        );
        assert!(!is_code_failure_with_output(&with(
            super::super::terminal_detail::with_detail(&registered.safe_message, "bad\u{1b}")
        )));
        let other = runtime_error(RuntimeFailureKind::CodePreparationFailed);
        assert!(!is_code_failure_with_output(&RuntimeErrorV1 {
            safe_message: super::super::terminal_detail::with_detail(
                &other.safe_message,
                "Error: boom"
            ),
            ..other
        }));
    }
}

#[cfg(test)]
mod continuation_failure_tests {
    use super::*;

    #[test]
    fn output_delivery_limit_has_actionable_replayable_guidance() {
        let error = runtime_error(RuntimeFailureKind::OutputProjectionLimit);
        assert_eq!(error.code, RuntimeErrorCodeV1::OutputDeliveryLimit as i32);
        assert!(!error.retryable);
        assert!(error.safe_message.len() <= MAX_SAFE_STRING_BYTES);
        assert!(error.safe_message.contains("Some results may be missing"));
        assert!(error.safe_message.contains("support reference"));
        assert_eq!(
            canonical_runtime_failure(&error),
            Some(RuntimeFailureKind::OutputProjectionLimit)
        );
        // Historical generic failures must still replay after this update.
        assert_eq!(
            canonical_runtime_failure(&runtime_error(RuntimeFailureKind::ResourceExhausted)),
            Some(RuntimeFailureKind::ResourceExhausted)
        );
        let mut injected = error;
        injected.safe_message = "untrusted provider detail".into();
        assert_eq!(canonical_runtime_failure(&injected), None);
    }

    #[test]
    fn model_failure_contract_is_canonical_and_replayable() {
        let policies: serde_json::Value = serde_json::from_str(include_str!(
            "../../../../testdata/proto/runtime/v1/model_failure_policies.json"
        ))
        .unwrap();
        for policy in policies.as_array().unwrap() {
            let code = RuntimeErrorCodeV1::from_str_name(&format!(
                "RUNTIME_ERROR_CODE_V1_{}",
                policy["code"].as_str().unwrap()
            ))
            .unwrap();
            let error = RuntimeErrorV1 {
                code: code as i32,
                safe_message: policy["message"].as_str().unwrap().to_owned(),
                retryable: policy["retryable"].as_bool().unwrap(),
                ..Default::default()
            };
            assert!(error.safe_message.len() <= 256);
            let kind = canonical_runtime_failure(&error).expect("registered replay policy");
            assert_eq!(runtime_error(kind), error);
            let mut injected = error;
            injected.safe_message = "raw provider secret".into();
            assert!(canonical_runtime_failure(&injected).is_none());
        }
    }

    #[test]
    fn incomplete_output_has_a_restorable_registered_failure() {
        let error = runtime_error(RuntimeFailureKind::OutputContinuationExhausted);
        assert_eq!(
            error.code,
            RuntimeErrorCodeV1::OutputContinuationExhausted as i32
        );
        assert_eq!(
            error.safe_message,
            "Continuation could not finish. The model response is incomplete."
        );
        assert!(!error.retryable);
        assert_eq!(
            canonical_runtime_failure(&error),
            Some(RuntimeFailureKind::OutputContinuationExhausted)
        );
        let mut injected = error;
        injected.safe_message = "untrusted provider detail".into();
        assert_eq!(canonical_runtime_failure(&injected), None);
    }
    /// Issue #4232: the gateway's guardrail block is its own runtime error
    /// code, never retryable, and a provider's rejection stays the old one.
    #[test]
    fn guardrail_block_has_its_own_wire_code_and_is_not_retried() {
        let kind = model_failure(Some("model_gateway.guardrail_blocked"));
        assert_eq!(kind, RuntimeFailureKind::ModelGuardrailBlocked);
        let error = runtime_error(kind);
        assert_eq!(error.code, RuntimeErrorCodeV1::ModelGuardrailBlocked as i32);
        assert!(!error.retryable);
        assert_eq!(canonical_runtime_failure(&error), Some(kind));
        assert_eq!(
            model_failure(Some("model_gateway.rejected")),
            RuntimeFailureKind::ModelRequestRejected
        );
    }

    #[test]
    fn child_input_type_failure_restores_its_actionable_message() {
        let kind = model_failure(Some("pipeline.child_input_type_invalid"));
        let error = runtime_error(kind);
        assert_eq!(error.code, RuntimeErrorCodeV1::PipelineInputInvalid as i32);
        assert!(!error.retryable);
        assert!(error.safe_message.contains("wrong type"));
        assert_eq!(canonical_runtime_failure(&error), Some(kind));
    }

    /// FU-290 (1): every registered message fits Main's failure frame, so no
    /// terminal frame is refused for its length.
    #[test]
    fn every_registered_runtime_failure_message_fits_mains_frame_bound() {
        for kind in REGISTERED_RUNTIME_FAILURES {
            let message = runtime_error(*kind).safe_message;
            assert!(
                !message.is_empty() && message.len() <= MAX_RUNTIME_FAILURE_SAFE_MESSAGE_BYTES,
                "{kind:?}: {} bytes",
                message.len()
            );
        }
    }

    /// The Worker's bound is Main's bound.
    #[test]
    fn the_failure_message_bound_matches_mains() {
        let main =
            include_str!("../../../elitea-main/internal/application/output/runtime_failure.go");
        assert!(
            main.contains(&format!(
                "MaxRuntimeFailureSafeMessageBytes = {MAX_RUNTIME_FAILURE_SAFE_MESSAGE_BYTES}\n"
            )),
            "Main's MaxRuntimeFailureSafeMessageBytes differs from the Worker's bound"
        );
    }

    /// FU-288: a fan-out stopped by a failed member keeps its readable text.
    #[test]
    fn fanout_member_failure_restores_its_actionable_message() {
        let kind = model_failure(Some(FANOUT_MEMBER_FAILED_UPSTREAM_CODE));
        assert_eq!(kind, RuntimeFailureKind::FanoutMemberFailed);
        let error = runtime_error(kind);
        assert_eq!(error.code, RuntimeErrorCodeV1::PipelineToolFailed as i32);
        assert_eq!(error.safe_message, FANOUT_MEMBER_FAILED_MESSAGE);
        assert!(!error.retryable);
        assert_eq!(canonical_runtime_failure(&error), Some(kind));
        // Main refuses a failure frame whose safe message exceeds 256 bytes.
        assert!(
            error.safe_message.len() <= 256,
            "{} bytes",
            error.safe_message.len()
        );
    }

    /// ADR-0041 decision 3: each cap's upstream code is its own registered,
    /// non-retryable `RESOURCE_EXHAUSTED` message that replays.
    #[test]
    fn run_caps_are_registered_resource_exhausted_failures() {
        for (code, cap, noun) in [
            (
                "run_caps.max_tool_calls",
                RunCap::MaxToolCalls,
                "tool calls",
            ),
            (
                "run_caps.max_model_turns",
                RunCap::MaxModelTurns,
                "model turns",
            ),
            (
                "run_caps.max_records_read",
                RunCap::MaxRecordsRead,
                "records read",
            ),
            (
                "run_caps.max_browser_seconds",
                RunCap::MaxBrowserSeconds,
                "cloud browser time",
            ),
            (
                "run_caps.browser_monthly_quota",
                RunCap::BrowserMonthlyQuota,
                "monthly cloud browser time",
            ),
        ] {
            let kind = model_failure(Some(code));
            assert_eq!(kind, RuntimeFailureKind::CapReached(cap));
            let error = runtime_error(kind);
            assert_eq!(error.code, RuntimeErrorCodeV1::ResourceExhausted as i32);
            assert!(!error.retryable);
            assert!(error.safe_message.len() <= MAX_SAFE_STRING_BYTES);
            assert!(error.safe_message.contains(noun));
            assert_eq!(canonical_runtime_failure(&error), Some(kind));
        }
    }
}

#[cfg(test)]
mod code_preparation_failure_tests {
    use super::*;

    #[test]
    fn code_terminal_categories_are_closed_nonretryable_and_restorable() {
        for (upstream, expected) in [
            (
                "pipeline.code_failed",
                RuntimeFailureKind::PipelineCodeFailed,
            ),
            (
                "pipeline.code_authorization_failed",
                RuntimeFailureKind::AuthorizationFailed,
            ),
            ("pipeline.code_cancelled", RuntimeFailureKind::Cancelled),
        ] {
            let kind = model_failure(Some(upstream));
            assert_eq!(kind, expected);
            let error = runtime_error(kind);
            assert!(!error.retryable);
            assert_eq!(canonical_runtime_failure(&error), Some(kind));
            let mut injected = error;
            injected.retryable = true;
            assert_eq!(canonical_runtime_failure(&injected), None);
        }
        for upstream in [
            "pipeline.code_authorization_failed; credential=secret",
            "sandbox.deadline_exceeded",
            "SELECT private_schema",
            "agent.legacy",
        ] {
            assert_eq!(model_failure(Some(upstream)), RuntimeFailureKind::Internal);
        }
    }

    #[test]
    fn code_preparation_messages_are_exact_bounded_and_restorable() {
        let policies: serde_json::Value = serde_json::from_str(include_str!(
            "../../../../testdata/proto/runtime/v1/code_preparation_failure_policies.json"
        ))
        .unwrap();
        for policy in policies.as_array().unwrap() {
            let kind = model_failure(policy["upstream_code"].as_str());
            assert_ne!(kind, RuntimeFailureKind::Internal);
            let error = runtime_error(kind);
            assert_eq!(error.code, RuntimeErrorCodeV1::PipelineCodeFailed as i32);
            assert_eq!(error.safe_message, policy["message"].as_str().unwrap());
            assert!(error.safe_message.len() <= MAX_SAFE_STRING_BYTES);
            assert!(!error.retryable);
            assert_eq!(canonical_runtime_failure(&error), Some(kind));
            let mut injected = error;
            injected
                .safe_message
                .push_str("; SELECT private_schema; credential=secret");
            assert_eq!(canonical_runtime_failure(&injected), None);
        }
        let historical = runtime_error(RuntimeFailureKind::PipelineCodeFailed);
        assert_eq!(
            canonical_runtime_failure(&historical),
            Some(RuntimeFailureKind::PipelineCodeFailed)
        );
    }
}

#[cfg(test)]
mod typed_refusal_gate_tests {
    use super::*;

    fn refusal(status: ToolkitCallToolStatusV1) -> ToolkitExecuteReadTerminalOutput {
        ToolkitExecuteReadTerminalOutput::CallTool(Box::new(ToolkitCallToolResultV1 {
            result_summary: Some(ToolkitCallToolSummaryV1 {
                status: status as i32,
                error_message: "This tool changes data, and this path runs read-only tools only."
                    .to_owned(),
                ..ToolkitCallToolSummaryV1::default()
            }),
            ..ToolkitCallToolResultV1::default()
        }))
    }

    fn status(terminal: &ToolkitExecuteReadTerminalOutput) -> i32 {
        match terminal {
            ToolkitExecuteReadTerminalOutput::CallTool(result) => {
                result.result_summary.as_ref().expect("summary").status
            }
            _ => panic!("not a call result"),
        }
    }

    /// #1292 round 3 (rollout new worker -> old Main): an older Main refuses
    /// statuses 6/7 and the new sentence, so without its advertisement the
    /// worker sends the round-1 shapes; with it, the typed ones.
    #[test]
    fn typed_refusals_are_sent_only_to_a_main_that_reads_them() {
        for typed in [
            ToolkitCallToolStatusV1::EffectRefused,
            ToolkitCallToolStatusV1::PolicyRefused,
            ToolkitCallToolStatusV1::SensitiveRefused,
        ] {
            assert_eq!(
                status(&terminal_for_main(refusal(typed), true)),
                typed as i32
            );
            let old = terminal_for_main(refusal(typed), false);
            assert_eq!(status(&old), ToolkitCallToolStatusV1::UnknownTool as i32);
            let ToolkitExecuteReadTerminalOutput::CallTool(result) = old else {
                unreachable!()
            };
            assert_ne!(result.result_summary.expect("summary").error_message, "");
        }
        // Other statuses are untouched either way.
        assert_eq!(
            status(&terminal_for_main(
                refusal(ToolkitCallToolStatusV1::ToolError),
                false
            )),
            ToolkitCallToolStatusV1::ToolError as i32
        );
        let credentials = || {
            ToolkitExecuteReadTerminalOutput::Failure(
                RuntimeFailureKind::ToolkitRunAuthorizationFailed,
            )
        };
        assert!(matches!(
            terminal_for_main(credentials(), true),
            ToolkitExecuteReadTerminalOutput::Failure(
                RuntimeFailureKind::ToolkitRunAuthorizationFailed
            )
        ));
        assert!(matches!(
            terminal_for_main(credentials(), false),
            ToolkitExecuteReadTerminalOutput::Failure(RuntimeFailureKind::AuthorizationFailed)
        ));
        // The older Main's exact policy pair stays what it accepts.
        assert_eq!(
            runtime_error(RuntimeFailureKind::AuthorizationFailed).safe_message,
            "Execution authorization failed."
        );
    }
}

/// FU-299: every registered runtime failure is a `runtime.*` entry of the
/// shared fault registry (`libs/go/faults/registry/runtime.json`) with the
/// same sentence, byte for byte, and the same retryability, and the registry
/// has no other `runtime.*` entry. Main pins its own copy of the messages, so
/// this table stays the source; the registry mirrors it.
#[cfg(test)]
mod fault_registry_parity_tests {
    use super::*;

    /// `runtime.<kind>` or `runtime.<kind>.<payload>`, lower snake case.
    fn registry_code(kind: RuntimeFailureKind) -> String {
        let debug = format!("{kind:?}");
        let (variant, payload) = match debug.split_once('(') {
            Some((variant, rest)) => (variant, Some(rest.trim_end_matches(')'))),
            None => (debug.as_str(), None),
        };
        let mut code = format!("runtime.{}", snake(variant));
        if let Some(payload) = payload {
            code.push('.');
            code.push_str(&snake(payload));
        }
        code
    }

    fn snake(camel: &str) -> String {
        let mut out = String::with_capacity(camel.len() + 4);
        for (index, character) in camel.chars().enumerate() {
            if character.is_ascii_uppercase() {
                if index > 0 {
                    out.push('_');
                }
                out.push(character.to_ascii_lowercase());
            } else {
                out.push(character);
            }
        }
        out
    }

    #[test]
    fn every_registered_runtime_failure_is_in_the_fault_registry_byte_identically() {
        let mut expected = std::collections::BTreeSet::new();
        for kind in REGISTERED_RUNTIME_FAILURES {
            let (wire, message, retryable) = runtime_error_policy(*kind);
            let code = registry_code(*kind);
            let entry = elitea_faults::Code::lookup(&code)
                .unwrap_or_else(|| panic!("{kind:?}: {code} is not registered"))
                .entry();
            assert_eq!(entry.sentence(), message, "{code}: sentence differs");
            let registered = match entry.retryable() {
                elitea_faults::Retryable::Yes => true,
                elitea_faults::Retryable::No => false,
                elitea_faults::Retryable::NotApplicable => panic!("{code}: retryable is n/a"),
            };
            assert_eq!(registered, retryable, "{code}: retryable differs");
            assert_eq!(
                entry.runtime_kind(),
                Some(format!("{kind:?}").as_str()),
                "{code}"
            );
            assert_eq!(entry.wire_code(), Some(wire.as_str_name()), "{code}");
            assert_eq!(entry.audience(), elitea_faults::Audience::User, "{code}");
            assert_eq!(entry.owner(), "elitea-worker-rust", "{code}");
            assert!(
                expected.insert(code.clone()),
                "{code}: two kinds map to one code"
            );
        }
        let registered: std::collections::BTreeSet<String> = elitea_faults::REGISTRY
            .iter()
            .map(elitea_faults::Entry::code)
            .filter(|code| code.starts_with("runtime."))
            .map(str::to_owned)
            .collect();
        assert_eq!(
            registered, expected,
            "the registry's runtime.* entries differ"
        );
    }
}

/// W3-1: the deadline-admission failures and their version-skew fallback.
#[cfg(test)]
mod deadline_admission_failure_tests {
    use super::*;

    /// The only (kind, fallback) pairs allowed to change the wire code: the kind
    /// brought a wire code of its own, which a Main before it does not know.
    /// A new entry needs a reason; a kind not listed keeps its wire code.
    const WIRE_CODE_CHANGING_FALLBACKS: &[(RuntimeFailureKind, RuntimeFailureKind)] = &[(
        RuntimeFailureKind::ModelGuardrailBlocked,
        RuntimeFailureKind::ModelRequestRejected,
    )];

    /// The kinds a Main of the FU-299 baseline (`1f799d714`) admits: that
    /// commit's `REGISTERED_RUNTIME_FAILURES`, plus `FanoutAgentCallsPipeline`,
    /// whose text Main has admitted since FU-291 (W3-1 D5 only added it to the
    /// table). Pinned: never extend it for a new kind; give the new kind a
    /// fallback in `older_main_fallback` instead.
    const FU299_BASELINE_RUNTIME_FAILURES: &[RuntimeFailureKind] = &[
        RuntimeFailureKind::UnsupportedCapability,
        RuntimeFailureKind::IncompatibleVersion,
        RuntimeFailureKind::InvalidInput,
        RuntimeFailureKind::ResourceExhausted,
        RuntimeFailureKind::ExecutionInputLimit,
        RuntimeFailureKind::ExecutionInputFieldLimit(super::super::InputLimitField::UserMessage),
        RuntimeFailureKind::ExecutionInputFieldLimit(super::super::InputLimitField::ChatHistory),
        RuntimeFailureKind::ExecutionInputFieldLimit(super::super::InputLimitField::AgentSettings),
        RuntimeFailureKind::ExecutionInputFieldLimit(
            super::super::InputLimitField::ToolConfiguration,
        ),
        RuntimeFailureKind::OutputProjectionLimit,
        RuntimeFailureKind::PipelineInputInvalid,
        RuntimeFailureKind::PipelineChildInputTypeInvalid,
        RuntimeFailureKind::PipelineNodeTypeNotAvailable,
        RuntimeFailureKind::ApplicationCompositionInvalid,
        RuntimeFailureKind::ApplicationCompositionTooLarge,
        RuntimeFailureKind::PipelineInputLimit,
        RuntimeFailureKind::PipelineToolUnavailable,
        RuntimeFailureKind::PipelineToolFailed,
        RuntimeFailureKind::FanoutMemberFailed,
        RuntimeFailureKind::PipelineResultInvalid,
        RuntimeFailureKind::PipelineResultLimit,
        RuntimeFailureKind::PipelineCodeFailed,
        RuntimeFailureKind::CodePreparationFailed,
        RuntimeFailureKind::CodePreparationCancelled,
        RuntimeFailureKind::CodePreparationUnconfirmed,
        RuntimeFailureKind::DependencyUnavailable,
        RuntimeFailureKind::DeadlineExceeded,
        RuntimeFailureKind::AuthorizationFailed,
        RuntimeFailureKind::ToolkitRunAuthorizationFailed,
        RuntimeFailureKind::Cancelled,
        RuntimeFailureKind::ResultRefused,
        RuntimeFailureKind::RecoveryRefused,
        RuntimeFailureKind::RecoveryFrontierUnsupported,
        RuntimeFailureKind::CapReached(RunCap::MaxToolCalls),
        RuntimeFailureKind::CapReached(RunCap::MaxModelTurns),
        RuntimeFailureKind::CapReached(RunCap::MaxRecordsRead),
        RuntimeFailureKind::CapReached(RunCap::MaxBrowserSeconds),
        RuntimeFailureKind::CapReached(RunCap::BrowserMonthlyQuota),
        RuntimeFailureKind::OutputContractViolation,
        RuntimeFailureKind::OutputContinuationExhausted,
        RuntimeFailureKind::ModelTimeout,
        RuntimeFailureKind::ModelRateLimited,
        RuntimeFailureKind::ModelAccessDenied,
        RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Unknown),
        RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Project),
        RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Member),
        RuntimeFailureKind::ModelRequestRejected,
        RuntimeFailureKind::ModelResponseInvalid,
        RuntimeFailureKind::ContextBudgetExceeded,
        RuntimeFailureKind::ModelRequestTooLarge,
        RuntimeFailureKind::ModelUnavailable,
        RuntimeFailureKind::ModelProviderFailure,
        RuntimeFailureKind::Internal,
        RuntimeFailureKind::FanoutAgentCallsPipeline,
    ];

    /// C3 as a rule of the kind table: every kind added after the baseline
    /// falls back to a baseline kind of the same wire code (so an older Main
    /// admits the replacement), never to another post-baseline kind, and no
    /// baseline kind has a fallback.
    #[test]
    fn post_baseline_kinds_fall_back_to_a_baseline_kind_of_the_same_wire_code() {
        for kind in FU299_BASELINE_RUNTIME_FAILURES {
            assert!(
                REGISTERED_RUNTIME_FAILURES.contains(kind),
                "{kind:?} left the table; a baseline kind stays registered"
            );
        }
        let mut post_baseline = 0;
        for kind in REGISTERED_RUNTIME_FAILURES {
            let fallback = kind.older_main_fallback();
            if FU299_BASELINE_RUNTIME_FAILURES.contains(kind) {
                assert_eq!(fallback, None, "{kind:?} is baseline: every Main admits it");
                continue;
            }
            post_baseline += 1;
            let fallback =
                fallback.unwrap_or_else(|| panic!("{kind:?} is post-baseline and has no fallback"));
            assert!(
                FU299_BASELINE_RUNTIME_FAILURES.contains(&fallback),
                "{kind:?} falls back to {fallback:?}, which is post-baseline"
            );
            // A kind with a wire code of its own has none to keep: the
            // fallback is the older code a Main before it admits.
            if !WIRE_CODE_CHANGING_FALLBACKS.contains(&(*kind, fallback)) {
                assert_eq!(
                    runtime_error(fallback).code,
                    runtime_error(*kind).code,
                    "{kind:?}: the fallback keeps the wire code"
                );
            }
            assert_eq!(
                runtime_error(fallback).retryable,
                runtime_error(*kind).retryable,
                "{kind:?}: the fallback keeps retryability"
            );
            assert_eq!(
                fallback.older_main_fallback(),
                None,
                "{kind:?}: one hop only"
            );
        }
        assert_eq!(
            post_baseline,
            REGISTERED_RUNTIME_FAILURES.len() - FU299_BASELINE_RUNTIME_FAILURES.len(),
            "every registered kind is baseline or post-baseline"
        );
    }

    /// At most one substitution: the fallback frame is a baseline kind, so if
    /// Main refuses it too there is no further replacement and the FU-290
    /// path (dead-letter, never re-sent) applies.
    #[test]
    fn the_fallback_is_substituted_at_most_once() {
        for kind in REGISTERED_RUNTIME_FAILURES {
            let mut frame = terminal(*kind);
            let mut substitutions = 0;
            while let Some(replacement) = refused_terminal_replacement(&frame) {
                substitutions += 1;
                assert!(substitutions <= 1, "{kind:?} was substituted twice");
                frame = terminal(replacement);
            }
            assert_eq!(
                substitutions,
                usize::from(kind.older_main_fallback().is_some()),
                "{kind:?}"
            );
        }
    }

    /// #3667, #4666: the package and import refusals keep their readable registered text
    /// under `PIPELINE_CODE_FAILED`.
    #[test]
    fn code_package_refusals_keep_their_readable_registered_text() {
        for (upstream, kind, message) in [
            (
                elitea_faults::codes::PIPELINE_CODE_PACKAGE_NOT_ALLOWED.as_str(),
                RuntimeFailureKind::CodePackageNotAllowed,
                CODE_PACKAGE_NOT_ALLOWED_MESSAGE,
            ),
            (
                elitea_faults::codes::PIPELINE_CODE_PACKAGE_LOCK_MISMATCH.as_str(),
                RuntimeFailureKind::CodePackageLockMismatch,
                CODE_PACKAGE_LOCK_MISMATCH_MESSAGE,
            ),
            (
                elitea_faults::codes::PIPELINE_CODE_IMPORT_REFUSED.as_str(),
                RuntimeFailureKind::CodeImportRefused,
                CODE_IMPORT_REFUSED_MESSAGE,
            ),
            (
                elitea_faults::codes::PIPELINE_CODE_PACKAGE_REFUSED.as_str(),
                RuntimeFailureKind::CodePackageRefused,
                CODE_PACKAGE_REFUSED_MESSAGE,
            ),
        ] {
            assert_eq!(model_failure(Some(upstream)), kind);
            let error = runtime_error(kind);
            assert_eq!(error.code, RuntimeErrorCodeV1::PipelineCodeFailed as i32);
            assert_eq!(error.safe_message, message);
            assert!(!error.retryable, "{kind:?} is not retryable");
            assert_eq!(canonical_runtime_failure(&error), Some(kind));
        }
    }

    #[test]
    fn deadline_refusals_keep_their_readable_registered_text() {
        for (upstream, kind, wire, message) in [
            (
                CODE_DEADLINE_INSUFFICIENT_UPSTREAM_CODE,
                RuntimeFailureKind::CodeDeadlineInsufficient,
                RuntimeErrorCodeV1::PipelineCodeFailed,
                CODE_DEADLINE_INSUFFICIENT_MESSAGE,
            ),
            (
                FANOUT_DEADLINE_INSUFFICIENT_UPSTREAM_CODE,
                RuntimeFailureKind::FanoutDeadlineInsufficient,
                RuntimeErrorCodeV1::PipelineToolFailed,
                FANOUT_DEADLINE_INSUFFICIENT_MESSAGE,
            ),
        ] {
            assert_eq!(model_failure(Some(upstream)), kind);
            let error = runtime_error(kind);
            assert_eq!(error.code, wire as i32);
            assert_eq!(error.safe_message, message);
            assert!(!error.retryable, "{kind:?} is not retryable");
            assert_eq!(canonical_runtime_failure(&error), Some(kind));
            assert!(
                !message.to_ascii_lowercase().contains("outage")
                    && !message.contains("unavailable"),
                "{kind:?} reads as an outage"
            );
        }
        assert_eq!(
            CODE_DEADLINE_INSUFFICIENT_UPSTREAM_CODE,
            "pipeline.code.deadline_insufficient"
        );
        assert_eq!(
            FANOUT_DEADLINE_INSUFFICIENT_UPSTREAM_CODE,
            elitea_agent_runtime::graph::fanout::admission::FanoutDeadlineInsufficient::CODE
        );
    }

    /// D5: the FU-291 refusal is now a registered canonical failure.
    #[test]
    fn fanout_agent_calls_pipeline_is_registered() {
        let error = runtime_error(RuntimeFailureKind::FanoutAgentCallsPipeline);
        assert_eq!(
            canonical_runtime_failure(&error),
            Some(RuntimeFailureKind::FanoutAgentCallsPipeline)
        );
        assert_eq!(error.safe_message, FANOUT_AGENT_CALLS_PIPELINE_MESSAGE);
    }

    /// FU-291 D5: the precise refusal is registered with its own text; the
    /// older one stays registered for restored frames.
    #[test]
    fn fanout_agent_tool_pipeline_unsupported_is_registered_beside_the_older_text() {
        let error = runtime_error(RuntimeFailureKind::FanoutAgentToolPipelineUnsupported);
        assert_eq!(
            canonical_runtime_failure(&error),
            Some(RuntimeFailureKind::FanoutAgentToolPipelineUnsupported)
        );
        assert_eq!(
            error.safe_message,
            FANOUT_AGENT_TOOL_PIPELINE_UNSUPPORTED_MESSAGE
        );
        assert_ne!(error.safe_message, FANOUT_AGENT_CALLS_PIPELINE_MESSAGE);
        assert_eq!(
            error.code,
            runtime_error(RuntimeFailureKind::FanoutAgentCallsPipeline).code
        );
    }

    fn terminal(kind: RuntimeFailureKind) -> ExecutionOutputFrameV1 {
        ExecutionOutputFrameV1 {
            terminal: true,
            payload: Some(execution_output_frame_v1::Payload::RuntimeError(
                runtime_error(kind),
            )),
            ..ExecutionOutputFrameV1::default()
        }
    }

    /// C3: a Main without the W3-1 texts refuses their frame; the Worker
    /// replaces it once with the older kind of the same wire code, which that
    /// Main admits, so the run ends typed. A canonical older kind is never
    /// replaced again (no loop); an unregistered text still becomes Internal.
    #[test]
    fn a_refused_new_kind_is_replaced_by_the_kind_an_older_main_admits() {
        for (kind, older) in [
            (
                RuntimeFailureKind::CodeDeadlineInsufficient,
                RuntimeFailureKind::PipelineCodeFailed,
            ),
            (
                RuntimeFailureKind::FanoutDeadlineInsufficient,
                RuntimeFailureKind::PipelineToolFailed,
            ),
            (
                RuntimeFailureKind::FanoutAgentToolPipelineUnsupported,
                RuntimeFailureKind::FanoutAgentCallsPipeline,
            ),
            (
                RuntimeFailureKind::RecoveryFrontierAgentStep,
                RuntimeFailureKind::RecoveryFrontierUnsupported,
            ),
            (
                RuntimeFailureKind::CodePackageNotAllowed,
                RuntimeFailureKind::PipelineCodeFailed,
            ),
            (
                RuntimeFailureKind::CodePackageLockMismatch,
                RuntimeFailureKind::PipelineCodeFailed,
            ),
            (
                RuntimeFailureKind::CodeImportRefused,
                RuntimeFailureKind::PipelineCodeFailed,
            ),
            (
                RuntimeFailureKind::CodePackageRefused,
                RuntimeFailureKind::PipelineCodeFailed,
            ),
            (
                RuntimeFailureKind::ModelResponseUnreadable,
                RuntimeFailureKind::ModelResponseInvalid,
            ),
            (
                RuntimeFailureKind::ModelGuardrailBlocked,
                RuntimeFailureKind::ModelRequestRejected,
            ),
            (
                RuntimeFailureKind::PipelinePromptLimit,
                RuntimeFailureKind::PipelineInputLimit,
            ),
            (
                RuntimeFailureKind::PipelineDefinitionInvalid,
                RuntimeFailureKind::InvalidInput,
            ),
            (
                RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Provider),
                RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Unknown),
            ),
        ] {
            assert_eq!(refused_terminal_replacement(&terminal(kind)), Some(older));
            if !WIRE_CODE_CHANGING_FALLBACKS.contains(&(kind, older)) {
                assert_eq!(
                    runtime_error(older).code,
                    runtime_error(kind).code,
                    "the fallback keeps the wire code"
                );
            }
            assert_eq!(refused_terminal_replacement(&terminal(older)), None);
        }
        for kind in REGISTERED_RUNTIME_FAILURES {
            if !matches!(
                kind,
                RuntimeFailureKind::CodeDeadlineInsufficient
                    | RuntimeFailureKind::FanoutDeadlineInsufficient
                    | RuntimeFailureKind::FanoutAgentToolPipelineUnsupported
                    | RuntimeFailureKind::RecoveryFrontierAgentStep
                    | RuntimeFailureKind::CodePackageNotAllowed
                    | RuntimeFailureKind::CodePackageLockMismatch
                    | RuntimeFailureKind::CodeImportRefused
                    | RuntimeFailureKind::CodePackageRefused
                    | RuntimeFailureKind::ModelResponseUnreadable
                    | RuntimeFailureKind::ModelGuardrailBlocked
                    | RuntimeFailureKind::PipelinePromptLimit
                    | RuntimeFailureKind::PipelineDefinitionInvalid
                    | RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Provider)
            ) {
                assert_eq!(
                    refused_terminal_replacement(&terminal(*kind)),
                    None,
                    "{kind:?}"
                );
            }
        }
        let mut unregistered = terminal(RuntimeFailureKind::PipelineCodeFailed);
        if let Some(execution_output_frame_v1::Payload::RuntimeError(error)) =
            unregistered.payload.as_mut()
        {
            error.safe_message.push_str(" older build");
        }
        assert_eq!(
            refused_terminal_replacement(&unregistered),
            Some(RuntimeFailureKind::Internal)
        );
    }

    #[test]
    fn model_failure_maps_preserved_worker_fault_codes() {
        assert_eq!(
            model_failure(Some("pipeline.db.egress_refused")),
            RuntimeFailureKind::AuthorizationFailed
        );
        assert_eq!(
            model_failure(Some("pipeline.http.egress_denied")),
            RuntimeFailureKind::AuthorizationFailed
        );
        assert_eq!(
            model_failure(Some("pipeline.db.unavailable")),
            RuntimeFailureKind::DependencyUnavailable
        );
        assert_eq!(
            model_failure(Some("pipeline.http.unavailable")),
            RuntimeFailureKind::DependencyUnavailable
        );
        assert_eq!(
            model_failure(Some("pipeline.db.result_too_large")),
            RuntimeFailureKind::PipelineResultLimit
        );
        assert_eq!(
            model_failure(Some("pipeline.db.marker_table_missing")),
            RuntimeFailureKind::PipelineToolUnavailable
        );
        for code in [
            "pipeline.db.failed",
            "pipeline.db.timeout",
            "pipeline.http.failed",
            "pipeline.http.timeout",
            "pipeline.toolkit.failed",
            "pipeline.toolkit.timeout",
            "pipeline.mcp.failed",
            "pipeline.mcp.timeout",
            "pipeline.application_node.failed",
        ] {
            assert_eq!(
                model_failure(Some(code)),
                RuntimeFailureKind::PipelineToolFailed,
                "{code}"
            );
        }
        assert_eq!(
            model_failure(Some("pipeline.node_recovery.cancelled")),
            RuntimeFailureKind::Cancelled
        );
        assert_eq!(
            model_failure(Some("graph.recursion_limit")),
            RuntimeFailureKind::ResourceExhausted
        );
    }
}

#[cfg(test)]
mod model_response_unreadable_tests {
    use super::*;

    /// Issue #4114: an answer that does not parse is its own registered
    /// failure, not the generic invalid response, under the same wire code
    /// and retryability.
    #[test]
    fn an_unparseable_answer_is_the_unreadable_failure() {
        for code in crate::protocol::model_detail::UNREADABLE_CODES {
            assert_eq!(
                model_failure(Some(code)),
                RuntimeFailureKind::ModelResponseUnreadable,
                "{code}"
            );
        }
        // A model's own malformed tool call is not the provider's format.
        for code in [
            "model_gateway.incomplete_stream",
            "anthropic_gateway.incomplete_stream",
            "model_gateway.done_before_completion",
            "model_gateway.invalid_tool_call",
            "anthropic_gateway.invalid_tool_call",
        ] {
            assert_eq!(
                model_failure(Some(code)),
                RuntimeFailureKind::ModelResponseInvalid,
                "{code}"
            );
        }
        let error = runtime_error(RuntimeFailureKind::ModelResponseUnreadable);
        assert_eq!(error.code, RuntimeErrorCodeV1::ModelResponseInvalid as i32);
        assert_eq!(error.safe_message, MODEL_RESPONSE_UNREADABLE_MESSAGE);
        assert!(error.retryable);
        assert!(error.safe_message.len() <= MAX_RUNTIME_FAILURE_SAFE_MESSAGE_BYTES);
        assert_eq!(
            canonical_runtime_failure(&error),
            Some(RuntimeFailureKind::ModelResponseUnreadable)
        );
        assert_eq!(
            RuntimeFailureKind::ModelResponseUnreadable.older_main_fallback(),
            Some(RuntimeFailureKind::ModelResponseInvalid)
        );
    }

    /// The sentence followed by the model's name is that kind's own frame;
    /// any other text after it is not.
    #[test]
    fn only_the_sentence_and_a_clean_model_name_are_the_unreadable_failure() {
        let registered = runtime_error(RuntimeFailureKind::ModelResponseUnreadable);
        let with = |message: String| RuntimeErrorV1 {
            safe_message: message,
            ..registered.clone()
        };
        let named = crate::protocol::model_detail::with_model(
            &registered.safe_message,
            "global.anthropic.claude-haiku-5-5",
        );
        assert_eq!(
            canonical_runtime_failure(&with(named.clone())),
            Some(RuntimeFailureKind::ModelResponseUnreadable)
        );
        let frame = ExecutionOutputFrameV1 {
            terminal: true,
            payload: Some(execution_output_frame_v1::Payload::RuntimeError(with(
                named,
            ))),
            ..Default::default()
        };
        // A Main without the sentence gets the generic invalid response.
        assert_eq!(
            refused_terminal_replacement(&frame),
            Some(RuntimeFailureKind::ModelResponseInvalid)
        );
        for bad in [
            format!("{} global.anthropic.claude", registered.safe_message),
            crate::protocol::model_detail::with_model(&registered.safe_message, "a\nb"),
            crate::protocol::model_detail::with_model(&registered.safe_message, " "),
        ] {
            assert_eq!(
                canonical_runtime_failure(&with(bad.clone())),
                None,
                "{bad:?}"
            );
        }
        let retryable = RuntimeErrorV1 {
            retryable: false,
            ..with(crate::protocol::model_detail::with_model(
                &registered.safe_message,
                "m",
            ))
        };
        assert_eq!(canonical_runtime_failure(&retryable), None);
    }

    /// #4243, #4245: each sentence alone or followed by one clean line is
    /// that kind's own frame, and Main holds the same texts and bound.
    #[test]
    fn a_pipeline_authoring_failure_carries_one_clean_line() {
        let main =
            include_str!("../../../elitea-main/internal/application/output/runtime_failure.go");
        for (kind, older) in [
            (
                RuntimeFailureKind::PipelinePromptLimit,
                RuntimeFailureKind::PipelineInputLimit,
            ),
            (
                RuntimeFailureKind::PipelineDefinitionInvalid,
                RuntimeFailureKind::InvalidInput,
            ),
            (
                RuntimeFailureKind::CodeImportRefused,
                RuntimeFailureKind::PipelineCodeFailed,
            ),
            (
                RuntimeFailureKind::CodePackageRefused,
                RuntimeFailureKind::PipelineCodeFailed,
            ),
        ] {
            let registered = runtime_error(kind);
            assert!(registered.safe_message.len() <= MAX_RUNTIME_FAILURE_SAFE_MESSAGE_BYTES);
            assert!(main.contains(&format!("= \"{}\"\n", registered.safe_message)));
            let with = |detail: &str| RuntimeErrorV1 {
                safe_message: crate::protocol::pipeline_detail::with_detail(
                    &registered.safe_message,
                    detail,
                ),
                ..registered.clone()
            };
            assert_eq!(canonical_runtime_failure(&registered), Some(kind));
            assert_eq!(
                canonical_runtime_failure(&with("node \"echo\": input `x` is not declared")),
                Some(kind)
            );
            assert_eq!(canonical_runtime_failure(&with("a\nb")), None);
            assert_eq!(kind.older_main_fallback(), Some(older));
        }
        assert!(main.contains("PipelineDetailSeparator           = \"\\n\\nDetails: \"\n"));
        assert!(main.contains(&format!(
            "MaxPipelineDetailRunes            = {}\n",
            crate::protocol::pipeline_detail::MAX_DETAIL_CHARS
        )));
    }

    /// #4904: a refusal by the model provider's own quota is its own message
    /// under the budget wire code. Main holds the same text, and a Main
    /// before it is given the unscoped budget refusal it admitted.
    #[test]
    fn the_provider_quota_refusal_matches_mains_and_falls_back_to_the_unscoped_budget() {
        let main =
            include_str!("../../../elitea-main/internal/transport/runtimegrpc/output/server.go");
        let provider = RuntimeFailureKind::ModelBudgetExhausted(ModelBudgetScope::Provider);
        let registered = runtime_error(provider);
        assert_eq!(
            registered.code,
            RuntimeErrorCodeV1::ModelBudgetExhausted as i32
        );
        assert!(!registered.retryable);
        assert!(main.contains(&format!("\"{}\"", registered.safe_message)));
        assert!(!registered.safe_message.contains("budget"));
        assert_eq!(canonical_runtime_failure(&registered), Some(provider));
        assert_eq!(
            provider.older_main_fallback(),
            Some(RuntimeFailureKind::ModelBudgetExhausted(
                ModelBudgetScope::Unknown
            ))
        );
        // The three scopes of a platform budget are not the provider's.
        for other in [
            ModelBudgetScope::Unknown,
            ModelBudgetScope::Project,
            ModelBudgetScope::Member,
        ] {
            let kind = RuntimeFailureKind::ModelBudgetExhausted(other);
            assert_ne!(runtime_error(kind).safe_message, registered.safe_message);
            assert_eq!(kind.older_main_fallback(), None);
        }
    }

    /// Main admits the same sentence, separator and name bound.
    #[test]
    fn the_unreadable_failure_matches_mains() {
        let main =
            include_str!("../../../elitea-main/internal/application/output/runtime_failure.go");
        assert!(main.contains(&format!(
            "ModelResponseUnreadableSentence = \"{MODEL_RESPONSE_UNREADABLE_MESSAGE}\"\n"
        )));
        assert!(main.contains("ModelNameDetailSeparator        = \"\\n\\nModel: \"\n"));
        assert_eq!(crate::protocol::model_detail::SEPARATOR, "\n\nModel: ");
        assert!(main.contains(&format!(
            "MaxModelNameDetailRunes         = {}\n",
            crate::protocol::model_detail::MAX_MODEL_CHARS
        )));
    }
}

#[cfg(test)]
mod discovery_cause_tests {
    use super::*;

    /// #4053: a failed tool listing is still the registered
    /// `DependencyUnavailable` failure (so an older Main admits it), with the
    /// cause and the status as typed fields.
    #[test]
    fn a_discovery_failure_is_the_registered_failure_with_a_typed_cause() {
        let (event, payload, bytes, outcome) = DiscoveryCause {
            cause: ToolkitDiscoveryCauseV1::HttpStatus,
            http_status: 404,
        }
        .terminal_parts();
        assert_eq!(event, ExecutionOutputEventTypeV1::RuntimeError);
        assert_eq!(outcome, ExecutionOutcomeV1::Failed);
        let execution_output_frame_v1::Payload::RuntimeError(error) = payload else {
            panic!("a runtime error payload");
        };
        assert_eq!(bytes, error.encode_to_vec());
        assert_eq!(
            error.discovery_cause,
            ToolkitDiscoveryCauseV1::HttpStatus as i32
        );
        assert_eq!(error.discovery_http_status, 404);
        let registered = runtime_error(RuntimeFailureKind::DependencyUnavailable);
        assert_eq!(error.code, registered.code);
        assert_eq!(error.safe_message, registered.safe_message);
        assert_eq!(error.retryable, registered.retryable);
        assert_eq!(
            canonical_runtime_failure(&error),
            Some(RuntimeFailureKind::DependencyUnavailable)
        );
    }

    /// A Main that does not advertise the capability gets the registered failure.
    #[test]
    fn the_cause_is_sent_only_to_a_main_that_reads_it() {
        let cause = || {
            ToolkitExecuteReadTerminalOutput::DiscoveryFailure(DiscoveryCause {
                cause: ToolkitDiscoveryCauseV1::HostUnreachable,
                http_status: 0,
            })
        };
        assert!(matches!(
            terminal_without_discovery_cause(cause(), true),
            ToolkitExecuteReadTerminalOutput::DiscoveryFailure(_)
        ));
        assert!(matches!(
            terminal_without_discovery_cause(cause(), false),
            ToolkitExecuteReadTerminalOutput::Failure(RuntimeFailureKind::DependencyUnavailable)
        ));
    }

    /// A worker that sends no cause sends the registered failure alone.
    #[test]
    fn the_registered_failure_carries_no_cause() {
        let error = runtime_error(RuntimeFailureKind::DependencyUnavailable);
        assert_eq!(
            error.discovery_cause,
            ToolkitDiscoveryCauseV1::Unspecified as i32
        );
        assert_eq!(error.discovery_http_status, 0);
    }
}
