//! A saved PIPELINE attached to an ordinary agent, admitted as a callable tool.
//!
//! `application_tools` compiles an `agent` child into a nested `LlmAgent` and
//! resumes its HITL pause by REPLAY: the child has no state a checkpoint could
//! hold, so re-running it with the recorded history and the recorded decision
//! reproduces it exactly. A stored pipeline is a graph, and replay is not a
//! resume for a graph — its pending node, its frontier and its channel state
//! are the run.
//!
//! The pipeline PARENT already solves this for an `agent` node: the child
//! compiles as an ADK `SubgraphNode` over the parent graph's own checkpointer,
//! and the pause carries the child's thread and checkpoint id up through the
//! parent's interrupt wrapper. An ORDINARY parent has none of that — no graph,
//! no checkpointer, no graph thread — so this module supplies the two things
//! that are actually missing and reuses everything else:
//!
//! 1. the child runs on an INVOCATION-LOCAL [`MemoryCheckpointer`], and the
//!    checkpoint its pause produced travels, serialized, on the descendant
//!    interrupt event that the parent's claim-fenced `SessionService` already
//!    persists. That is the same durable, worker-private store every other
//!    resume input is read from, so nothing new is trusted — and it avoids
//!    binding a `PostgresCheckpointer` (one thread per activation) to a thread
//!    it was not activated for;
//! 2. the resume re-seeds a fresh `MemoryCheckpointer` from that checkpoint and
//!    compiles the child with the decision on its HITL resume channel, so ADK's
//!    executor re-enters at the pending node.
//!
//! Everything above the tool is the machinery that already existed: the pause
//! rides the parent's descendant event channel, `ApplicationCallBatch` turns
//! the tool's nested-interrupt result into a paused parent turn, the browser
//! card is projected by the nested projector's existing `project_pipeline_hitl`,
//! and the parent's `ApplicationReplayModel` re-emits the identical tool call —
//! which is why the child's checkpoint thread can be derived from the
//! function-call id at all.

#![allow(dead_code)] // Registration follows the ordinary assembler's gate.

use elitea_object_ids::{ApplicationId, ApplicationVersionId, ProjectId};
use std::collections::{BTreeSet, HashSet};
pub(crate) mod boundary;
mod boundary_ledger;
pub(crate) use boundary_ledger::{
    BOUNDARY_LEDGER_KEY, append_outer_boundary, project_scope_boundary, projected_outer_boundaries,
    validate_scoped_outer_boundary,
};
mod static_pause;
pub(crate) use boundary::{
    pipeline_boundary_original_call, rebind_pipeline_tool_boundary,
    retained_pipeline_application_events, validate_retained_pipeline_application_pause,
};
#[cfg(test)]
pub(crate) use static_pause::static_pause_fixture;
pub(crate) use static_pause::{
    PipelineStaticToolPause, PipelineStaticToolResume, static_pipeline_tool_pause,
};
use std::collections::BTreeMap;
use std::sync::Arc;

use adk_rust::graph::interrupt::{GraphInterruptPayload, INTERRUPT_METADATA_KEY};
use adk_rust::graph::{Checkpoint, Checkpointer, MemoryCheckpointer, State};
use adk_rust::{Agent, Content, Event, Part, ReadonlyContext as _, Tool, ToolContext};
use async_trait::async_trait;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tracing::Instrument as _;

use super::application_tools::{
    ApplicationEventSender, ApplicationEventSignal, ApplicationToolInvocationContext,
    MAX_APPLICATION_TASK_BYTES, application_event_channel_error, application_task,
    child_execution_error, nested_interrupt_result, nested_interrupt_result_with_cards,
    tool_input_error,
};
use super::application_tools::{ApplicationResumeCoordinator, PIPELINE_APPLICATION_AGENT_TYPE};
use super::events::{
    DESCENDANT_CHECKPOINT_THREAD_KEY, DESCENDANT_CONTAINER_INVOCATION_KEY,
    DESCENDANT_PARENT_CALL_KEY, NestedPipelineCheckpoint, PIPELINE_TOOL_BOUNDARY_METADATA_KEY,
    PIPELINE_TOOL_PENDING_METADATA_KEY, PipelineHitlEventBinding, PipelineToolHitlEventBinding,
    pipeline_hitl_event_binding, pipeline_tool_event_binding, strip_descendant_private_metadata,
};
use super::graph::compiler::{PipelineDefinition, PipelineNodeRuntimes};
use super::graph::resume::{
    PipelineResume, pipeline_hitl_resume_state, pipeline_tool_resume_state,
};
use super::graph::{PIPELINE_COMPLETED_METADATA_KEY, PipelineNodeEventReceiver};
use super::runtime::{NativeAgentAssemblyError, NativeAgentAssemblyErrorCode};

/// The pending-state envelope's own revision, checked on the way back in.
const PIPELINE_TOOL_PENDING_SCHEMA: &str = "elitea.pipeline-tool-pending.v1";
const PIPELINE_TOOL_FAMILY_SCHEMA: &str = "elitea.pipeline-tool-pending.v2";
const PIPELINE_TOOL_TYPED_FAMILY_SCHEMA: &str = "elitea.pipeline-tool-pending.v3";

use super::graph::static_tool_pause::{
    PipelineCheckpointFamilyView, ValidatedStaticToolContinuation,
};
use super::pipeline::scoped_applications::{
    PipelineApplicationScopeRoute, events_for_scope, route_from_event,
};

#[derive(Clone, Copy, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum PipelineToolPauseKind {
    DynamicNode,
    Static,
    Application,
}

use super::pipeline::composition::{
    MAX_PIPELINE_CHECKPOINT_PATHS, MAX_PIPELINE_COMPOSITION_DEPTH, PipelineCheckpointCatalog,
};

/// Upper bound on one child pipeline's serialized pending checkpoint.
///
/// It is a REFUSAL bound, not a truncation bound: a pause that would exceed it
/// is not shown, because a card the resume could never re-enter is worse than
/// an honest failure — see [`ApplicationPipelineTool::pause`]. 256 KiB is one
/// order of magnitude above the largest state a stored pipeline can legitimately
/// carry into a `hitl` node under the graph's own limits (a rendered HITL
/// message is capped at 8 KiB, an edit value at 64 KiB, an Application node's
/// mapped value at 240 KiB and its projected result at 512 KiB — and a node
/// that produced a 512 KiB result cannot then pause on it without exceeding
/// this), while staying well inside what one durable session event row holds.
pub(crate) const MAX_PIPELINE_TOOL_PENDING_BYTES: usize = 256 * 1_024;

/// Upper bound on the description a child pipeline contributes.
const MAX_PIPELINE_DESCRIPTION_BYTES: usize = 4 * 1_024;

/// The serialized form of one child pipeline's pause.
///
/// `thread_id`, `checkpoint_id` and `node_name` are duplicated out of the
/// checkpoint deliberately: they are what the resume checks the decoded
/// checkpoint AGAINST, so a truncated or edited blob whose inner checkpoint no
/// longer agrees with its own envelope is refused rather than re-entered.
#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct PipelineToolPending {
    schema_revision: String,
    thread_id: String,
    checkpoint_id: String,
    node_name: String,
    checkpoint: Checkpoint,
}

/// The bounded descendant family for an ordinary-parent graph pause.
#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct PipelineToolPendingFamily {
    schema_revision: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pause_kind: Option<PipelineToolPauseKind>,
    thread_id: String,
    checkpoint_id: String,
    node_name: String,
    checkpoint: Checkpoint,
    catalog: PipelineCheckpointCatalog,
    descendant_checkpoints: Vec<Checkpoint>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    call_lineage: Option<PipelineToolCallLineage>,
    /// #3424: a static `after` pause on a Printer node carries the text the
    /// Printer produced, read from the paused checkpoint, so the Agent's chat
    /// can show it beside the card. Absent on every other pause.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    printer_output: Option<String>,
}

#[derive(Deserialize, Serialize)]
#[serde(untagged)]
#[allow(clippy::large_enum_variant)] // Both immutable checkpoint shapes are byte-bounded at decode.
enum PipelinePendingEnvelope {
    Family(PipelineToolPendingFamily),
    Legacy(PipelineToolPending),
}

impl PipelinePendingEnvelope {
    fn root(&self) -> &Checkpoint {
        match self {
            Self::Family(value) => &value.checkpoint,
            Self::Legacy(value) => &value.checkpoint,
        }
    }

    fn root_identity(&self) -> (&str, &str, &str) {
        match self {
            Self::Family(value) => (&value.thread_id, &value.checkpoint_id, &value.node_name),
            Self::Legacy(value) => (&value.thread_id, &value.checkpoint_id, &value.node_name),
        }
    }

    fn validate(&self) -> Result<(), PipelinePauseError> {
        let root = self.root();
        let (thread, checkpoint_id, pending_node) = self.root_identity();
        let static_family = matches!(self, Self::Family(value) if
            value.schema_revision == PIPELINE_TOOL_TYPED_FAMILY_SCHEMA && value.pause_kind == Some(PipelineToolPauseKind::Static));
        if root.thread_id != thread
            || root.checkpoint_id != checkpoint_id
            || !valid_family_identity(thread)
            || !valid_family_identity(checkpoint_id)
            || (!static_family && root.pending_nodes.as_slice() != [pending_node])
        {
            return Err(PipelinePauseError::Corrupt);
        }
        match self {
            Self::Legacy(value) if value.schema_revision == PIPELINE_TOOL_PENDING_SCHEMA => Ok(()),
            Self::Family(value)
                if (value.schema_revision == PIPELINE_TOOL_FAMILY_SCHEMA
                    && value.pause_kind.is_none())
                    || (value.schema_revision == PIPELINE_TOOL_TYPED_FAMILY_SCHEMA
                        && value.pause_kind.is_some()) =>
            {
                if value
                    .call_lineage
                    .as_ref()
                    .is_some_and(|lineage| lineage.validate().is_err())
                    || (matches!(
                        value.pause_kind,
                        Some(PipelineToolPauseKind::Application | PipelineToolPauseKind::Static)
                    ) && value.call_lineage.is_none())
                    || value.printer_output.as_deref().is_some_and(|output| {
                        value.pause_kind != Some(PipelineToolPauseKind::Static)
                            || !elitea_agent_runtime::graph::printer::valid_printer_output(output)
                    })
                {
                    return Err(PipelinePauseError::Corrupt);
                }
                validate_family_catalog(&value.catalog)?;
                if value.descendant_checkpoints.len() > MAX_PIPELINE_CHECKPOINT_PATHS {
                    return Err(PipelinePauseError::Corrupt);
                }
                let mut threads = BTreeSet::from([root.thread_id.as_str()]);
                let mut ids = BTreeSet::from([root.checkpoint_id.as_str()]);
                for checkpoint in &value.descendant_checkpoints {
                    let path = checkpoint
                        .thread_id
                        .strip_prefix(&format!("{thread}/"))
                        .ok_or(PipelinePauseError::Corrupt)?;
                    if !value.catalog.descendants.contains_key(path)
                        || !valid_family_identity(&checkpoint.checkpoint_id)
                        || !threads.insert(checkpoint.thread_id.as_str())
                        || !ids.insert(checkpoint.checkpoint_id.as_str())
                    {
                        return Err(PipelinePauseError::Corrupt);
                    }
                }
                Ok(())
            }
            _ => Err(PipelinePauseError::Corrupt),
        }
    }

    fn checkpoint(&self, thread: &str) -> Option<&Checkpoint> {
        if self.root().thread_id == thread {
            return Some(self.root());
        }
        match self {
            Self::Family(value) => value
                .descendant_checkpoints
                .iter()
                .find(|checkpoint| checkpoint.thread_id == thread),
            Self::Legacy(_) => None,
        }
    }
}

impl PipelineCheckpointFamilyView for PipelinePendingEnvelope {
    fn root(&self) -> &Checkpoint {
        self.root()
    }
    fn checkpoint(&self, thread: &str) -> Option<&Checkpoint> {
        self.checkpoint(thread)
    }
    fn catalog(&self) -> Option<&PipelineCheckpointCatalog> {
        match self {
            Self::Family(value) => Some(&value.catalog),
            Self::Legacy(_) => None,
        }
    }
}

fn valid_family_identity(value: &str) -> bool {
    !value.is_empty() && value.len() <= 1024 && !value.chars().any(char::is_control)
}

/// Structural family read access. Exact kind/policy/revision proof belongs to its typed resolver.
pub(crate) fn decoded_pipeline_tool_family(
    event: &Event,
) -> Result<impl PipelineCheckpointFamilyView, PipelinePauseError> {
    family_from_event(event)
}

fn family_from_event(event: &Event) -> Result<PipelinePendingEnvelope, PipelinePauseError> {
    let raw = event
        .provider_metadata
        .get(PIPELINE_TOOL_PENDING_METADATA_KEY)
        .ok_or(PipelinePauseError::Corrupt)?;
    if raw.len() > MAX_PIPELINE_TOOL_PENDING_BYTES {
        return Err(PipelinePauseError::Corrupt);
    }
    let pending: PipelinePendingEnvelope =
        serde_json::from_str(raw).map_err(|_| PipelinePauseError::Corrupt)?;
    pending.validate()?;
    let payload = GraphInterruptPayload::from_event(event).ok_or(PipelinePauseError::Corrupt)?;
    if payload.thread_id != pending.root().thread_id
        || payload.checkpoint_id != pending.root().checkpoint_id
    {
        return Err(PipelinePauseError::Corrupt);
    }
    Ok(pending)
}

#[derive(Clone, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
struct PipelineToolBoundaryReceipt {
    schema: String,
    container_invocation_id: String,
    parent_call_id: String,
    checkpoint_thread_id: String,
}

fn boundary_receipt(
    event: &Event,
) -> Result<Option<PipelineToolBoundaryReceipt>, NativeAgentAssemblyError> {
    let Some(raw) = event
        .provider_metadata
        .get(PIPELINE_TOOL_BOUNDARY_METADATA_KEY)
    else {
        return Ok(None);
    };
    if raw.len() > 4096 {
        return Err(invalid_boundary());
    }
    let value: PipelineToolBoundaryReceipt =
        serde_json::from_str(raw).map_err(|_| invalid_boundary())?;
    if value.schema != "elitea.pipeline.tool-boundary.v1"
        || [
            &value.container_invocation_id,
            &value.parent_call_id,
            &value.checkpoint_thread_id,
        ]
        .iter()
        .any(|value| !valid_family_identity(value))
    {
        return Err(invalid_boundary());
    }
    Ok(Some(value))
}

/// Captured from the native model event before its tool future is polled. Stored
/// ordinary events remain the authority; this receipt binds a family across replay containers.
#[derive(Clone, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PipelineToolCallLineage {
    schema: String,
    original_batch_event_id: String,
    original_ordinal: usize,
    parent_call_id: String,
    tool_name: String,
    arguments_digest: String,
}
impl PipelineToolCallLineage {
    pub(crate) fn from_call(event: &Event, index: usize) -> Result<Self, NativeAgentAssemblyError> {
        let calls = event.tool_calls();
        let call = calls.get(index).ok_or_else(invalid_boundary)?;
        let call_id = call.call_id.ok_or_else(invalid_boundary)?;
        let value = Self {
            schema: "elitea.pipeline.tool-call.v1".to_owned(),
            original_batch_event_id: super::application_tools::original_application_batch_id(
                event,
            )?,
            original_ordinal: super::application_tools::application_replay_ordinal(event, call_id)?
                .unwrap_or(index + 1),
            parent_call_id: call_id.to_owned(),
            tool_name: call.name.to_owned(),
            arguments_digest: super::pipeline::scope_receipts::arguments_digest(call.args)
                .map_err(|_| invalid_boundary())?,
        };
        value.validate()?;
        Ok(value)
    }
    /// A lineage for tests, validated like a captured one.
    #[cfg(test)]
    pub(crate) fn for_test(
        batch: &str,
        ordinal: usize,
        call: &str,
        name: &str,
        args: &Value,
    ) -> Self {
        let value = Self {
            schema: "elitea.pipeline.tool-call.v1".to_owned(),
            original_batch_event_id: batch.to_owned(),
            original_ordinal: ordinal,
            parent_call_id: call.to_owned(),
            tool_name: name.to_owned(),
            arguments_digest: super::pipeline::scope_receipts::arguments_digest(args).unwrap(),
        };
        value.validate().unwrap();
        value
    }
    pub(crate) fn validate(&self) -> Result<(), NativeAgentAssemblyError> {
        if self.schema != "elitea.pipeline.tool-call.v1"
            || !(1..=16).contains(&self.original_ordinal)
            || [
                &self.original_batch_event_id,
                &self.parent_call_id,
                &self.tool_name,
            ]
            .iter()
            .any(|v| !valid_family_identity(v))
            || self.arguments_digest.len() != 64
            || !self
                .arguments_digest
                .bytes()
                .all(|byte| byte.is_ascii_hexdigit())
        {
            return Err(invalid_boundary());
        }
        Ok(())
    }
    pub(crate) fn parent_call_id(&self) -> &str {
        &self.parent_call_id
    }
    /// The five fields a nested thread's identity is derived from, in order:
    /// batch event id, ordinal, call id, tool name, arguments digest.
    pub(crate) fn identity_fields(&self) -> (&str, usize, &str, &str, &str) {
        (
            &self.original_batch_event_id,
            self.original_ordinal,
            &self.parent_call_id,
            &self.tool_name,
            &self.arguments_digest,
        )
    }
    pub(crate) fn matches_projection(
        &self,
        batch: &str,
        ordinal: usize,
        name: &str,
        args: &Value,
    ) -> Result<bool, NativeAgentAssemblyError> {
        Ok(self.original_batch_event_id == batch
            && self.original_ordinal == ordinal
            && self.matches(name, args)?)
    }
    pub(crate) fn matches(
        &self,
        name: &str,
        args: &Value,
    ) -> Result<bool, NativeAgentAssemblyError> {
        self.validate()?;
        Ok(self.tool_name == name
            && self.arguments_digest
                == super::pipeline::scope_receipts::arguments_digest(args)
                    .map_err(|_| invalid_boundary())?)
    }
}

pub(crate) const STATIC_TOOL_THREAD_METADATA_KEY: &str = "elitea.pipeline.static-tool-thread.v1";
#[derive(Clone, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
struct OrchestratorLaunchThreadRef {
    launch_id: String,
    launch_digest_sha256: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    application_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    version_id: Option<String>,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct StaticToolThreadReceipt {
    schema: String,
    lineage: PipelineToolCallLineage,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    orchestrator_launch: Option<OrchestratorLaunchThreadRef>,
}

fn expected_receipt_thread(
    conversation: &str,
    receipt: &StaticToolThreadReceipt,
) -> Result<String, NativeAgentAssemblyError> {
    if let Some(ref_) = &receipt.orchestrator_launch {
        if receipt.lineage.tool_name != super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME {
            return Err(invalid_boundary());
        }
        return match (&ref_.application_id, &ref_.version_id) {
            (Some(application_id), Some(version_id)) => {
                let ordinal = u32::try_from(receipt.lineage.original_ordinal)
                    .map_err(|_| invalid_boundary())?;
                super::pipeline::saved_child_scope_provider::orchestrator_launch_durable_thread(
                    conversation,
                    &receipt.lineage.original_batch_event_id,
                    ordinal,
                    &receipt.lineage.parent_call_id,
                    &receipt.lineage.arguments_digest,
                    application_id,
                    version_id,
                )
                .map_err(|_| invalid_boundary())
            }
            (None, None) => {
                super::pipeline::saved_child_scope_provider::orchestrator_launch_child_thread(
                    conversation,
                    &ref_.launch_id,
                    &ref_.launch_digest_sha256,
                )
                .map_err(|_| invalid_boundary())
            }
            _ => Err(invalid_boundary()),
        };
    }
    static_checkpoint_thread(conversation, &receipt.lineage)
}

/// Match a private producer receipt to the exact model call already admitted by the projector.
pub(crate) fn static_thread_for_projected_call(
    event: &Event,
    conversation: &str,
    batch: &str,
    ordinal: usize,
    call: &str,
    name: &str,
    args: &Value,
) -> Result<Option<String>, NativeAgentAssemblyError> {
    let Some(raw) = event.provider_metadata.get(STATIC_TOOL_THREAD_METADATA_KEY) else {
        return Ok(None);
    };
    if raw.len() > 4096 {
        return Err(invalid_boundary());
    }
    let receipt: StaticToolThreadReceipt =
        serde_json::from_str(raw).map_err(|_| invalid_boundary())?;
    if receipt.schema != STATIC_TOOL_THREAD_METADATA_KEY
        || receipt.lineage.original_batch_event_id != batch
        || receipt.lineage.original_ordinal != ordinal
        || receipt.lineage.parent_call_id != call
        || !receipt.lineage.matches(name, args)?
    {
        return Err(invalid_boundary());
    }
    let thread = expected_receipt_thread(conversation, &receipt)?;
    if event
        .provider_metadata
        .get(DESCENDANT_CHECKPOINT_THREAD_KEY)
        != Some(&thread)
    {
        return Err(invalid_boundary());
    }
    if event
        .provider_metadata
        .contains_key(PIPELINE_TOOL_PENDING_METADATA_KEY)
        && let PipelinePendingEnvelope::Family(family) =
            family_from_event(event).map_err(|_| invalid_boundary())?
        && family
            .call_lineage
            .as_ref()
            .is_some_and(|lineage| lineage != &receipt.lineage)
    {
        return Err(invalid_boundary());
    }
    Ok(Some(thread))
}

/// Prove the outer occurrence transport receipt before comparing a checkpoint-owned start.
pub(crate) fn validate_static_thread_for_saved_start(
    event: &Event,
    root_thread: &str,
    lineage: &PipelineToolCallLineage,
) -> Result<(), NativeAgentAssemblyError> {
    let raw = event
        .provider_metadata
        .get(STATIC_TOOL_THREAD_METADATA_KEY)
        .ok_or_else(invalid_boundary)?;
    if raw.len() > 4096 {
        return Err(invalid_boundary());
    }
    let receipt: StaticToolThreadReceipt =
        serde_json::from_str(raw).map_err(|_| invalid_boundary())?;
    let (conversation, _) = if receipt.orchestrator_launch.is_some() {
        root_thread.rsplit_once("/orch-v1:")
    } else {
        root_thread.rsplit_once("/static-v1:")
    }
    .ok_or_else(invalid_boundary)?;
    if receipt.schema != STATIC_TOOL_THREAD_METADATA_KEY
        || receipt.lineage != *lineage
        || expected_receipt_thread(conversation, &receipt)? != root_thread
        || event
            .provider_metadata
            .get(DESCENDANT_CHECKPOINT_THREAD_KEY)
            .map(String::as_str)
            != Some(root_thread)
        || event.provider_metadata.get(DESCENDANT_PARENT_CALL_KEY) != Some(&lineage.parent_call_id)
    {
        return Err(invalid_boundary());
    }
    Ok(())
}

fn static_checkpoint_thread(
    conversation: &str,
    lineage: &PipelineToolCallLineage,
) -> Result<String, NativeAgentAssemblyError> {
    lineage.validate()?;
    if !valid_family_identity(conversation) {
        return Err(invalid_boundary());
    }
    let mut digest = ring::digest::Context::new(&ring::digest::SHA256);
    digest.update(b"elitea.pipeline.static-tool-thread.v1\0");
    digest.update(conversation.as_bytes());
    digest.update(&serde_json::to_vec(lineage).map_err(|_| invalid_boundary())?);
    let mut suffix = String::with_capacity(64);
    for byte in digest.finish().as_ref() {
        let _ = std::fmt::Write::write_fmt(&mut suffix, format_args!("{byte:02x}"));
    }
    let thread = format!("{conversation}/static-v1:{suffix}");
    if thread.len() > 1024 || !valid_family_identity(&thread) {
        return Err(invalid_boundary());
    }
    Ok(thread)
}

fn owns_tool_boundary(event: &Event, container: &str, call: &str) -> adk_rust::Result<bool> {
    match (
        event
            .provider_metadata
            .get(DESCENDANT_CONTAINER_INVOCATION_KEY),
        event.provider_metadata.get(DESCENDANT_PARENT_CALL_KEY),
    ) {
        (None, None) => Ok(true),
        (Some(recorded_container), Some(recorded_call)) => {
            Ok(recorded_container == container && recorded_call == call)
        }
        _ => Err(child_execution_error()),
    }
}

/// Exact graph boundary selected from durable events. This is not runtime admission.
pub(crate) struct PipelineApplicationBoundary {
    pub(crate) container_invocation_id: String,
    pub(crate) parent_call_id: String,
    pub(crate) checkpoint_thread_id: String,
    pub(crate) pending_event: Event,
    pub(crate) scope_route: PipelineApplicationScopeRoute,
    pub(crate) scope_events: Vec<Event>,
    pub(crate) checkpoint: Box<PipelineToolResume>,
}

/// Identify a typed Application wrapper after its ordinary leaves have been handled.
/// This structural classifier grants no resume or retained replay authority.
pub(crate) fn pipeline_application_pending_event(
    event: &Event,
) -> Result<bool, NativeAgentAssemblyError> {
    if !event
        .provider_metadata
        .contains_key(PIPELINE_TOOL_PENDING_METADATA_KEY)
    {
        return Ok(false);
    }
    let pending = family_from_event(event).map_err(|_| invalid_boundary())?;
    let PipelinePendingEnvelope::Family(family) = &pending else {
        return Ok(false);
    };
    if family.pause_kind != Some(PipelineToolPauseKind::Application) {
        return Ok(false);
    }
    let boundary = boundary_receipt(event)?.ok_or_else(invalid_boundary)?;
    if boundary.checkpoint_thread_id != family.thread_id {
        return Err(invalid_boundary());
    }
    let payload = GraphInterruptPayload::from_event(event).ok_or_else(invalid_boundary)?;
    if payload.kind != "dynamic" || payload.node.is_some() {
        return Err(invalid_boundary());
    }
    boundary::application_family_interrupt_ids(&pending, &payload)?;
    let mut data = payload.data.as_ref().ok_or_else(invalid_boundary)?;
    let mut checkpoint = pending.root();
    let mut thread = family.thread_id.clone();
    let mut depth = 0;
    while let Some(node) = data.get("subgraph").and_then(Value::as_str) {
        depth += 1;
        if depth > MAX_PIPELINE_COMPOSITION_DEPTH || checkpoint.pending_nodes.as_slice() != [node] {
            return Err(invalid_boundary());
        }
        thread.push('/');
        thread.push_str(node);
        checkpoint = pending.checkpoint(&thread).ok_or_else(invalid_boundary)?;
        if data.get("thread").and_then(Value::as_str) != Some(thread.as_str())
            || data.get("checkpoint_id").and_then(Value::as_str)
                != Some(checkpoint.checkpoint_id.as_str())
        {
            return Err(invalid_boundary());
        }
        data = data.get("data").ok_or_else(invalid_boundary)?;
    }
    let node = data
        .get("node_name")
        .and_then(Value::as_str)
        .ok_or_else(invalid_boundary)?;
    if checkpoint.pending_nodes.as_slice() != [node]
        || data.get("schema_revision").and_then(Value::as_str)
            != Some(super::graph::PIPELINE_APPLICATION_HITL_SCHEMA)
        || data.get("guardrail_type").and_then(Value::as_str) != Some("application_sensitive_tool")
    {
        return Err(invalid_boundary());
    }
    Ok(true)
}

/// Stop ordinary history reconstruction at the saved-tool boundary before following graph hops.
/// The rebuilt registry still proves exact live admission and installs child decisions.
#[allow(clippy::too_many_lines)] // Keep exact family, lineage, hydration, and coordinator checks before graph effects.
pub(crate) fn pipeline_application_boundary(
    events: &[Event],
    leaf: &Event,
) -> Result<Option<PipelineApplicationBoundary>, NativeAgentAssemblyError> {
    let static_leaf = static_pipeline_tool_pause(leaf)?;
    if static_leaf.is_some() && !leaf.provider_metadata.contains_key(BOUNDARY_LEDGER_KEY) {
        return Ok(None);
    }
    let Some(boundary) = boundary_ledger::outer_boundary_receipt(leaf)? else {
        return Ok(None);
    };
    let (_, original_lineage) = boundary::boundary_call(
        events,
        &boundary.container_invocation_id,
        &boundary.parent_call_id,
    )?;
    boundary_ledger::validate_outer_lineage(leaf, &original_lineage)?;
    let leaf_position = events
        .iter()
        .position(|event| event.id == leaf.id)
        .ok_or_else(invalid_boundary)?;
    // Only the newest persisted family for this exact ordinary-parent tool is eligible.
    let mut candidate = None;
    for (position, event) in events.iter().enumerate().rev() {
        if !event
            .provider_metadata
            .contains_key(PIPELINE_TOOL_PENDING_METADATA_KEY)
        {
            continue;
        }
        let Some(recorded) = boundary_ledger::outer_boundary_receipt(event)? else {
            continue;
        };
        if recorded.parent_call_id == boundary.parent_call_id
            && recorded.checkpoint_thread_id == boundary.checkpoint_thread_id
        {
            let decoded = family_from_event(event).map_err(|_| invalid_boundary())?;
            let PipelinePendingEnvelope::Family(family) = decoded else {
                return Err(invalid_boundary());
            };
            let (_, candidate_lineage) = boundary::boundary_call(
                events,
                &recorded.container_invocation_id,
                &recorded.parent_call_id,
            )?;
            if candidate_lineage != original_lineage
                || family.call_lineage.as_ref() != Some(&candidate_lineage)
            {
                return Err(invalid_boundary());
            }
            candidate = Some((position, event));
            break;
        }
    }
    let (position, pending_event) = candidate.ok_or_else(invalid_boundary)?;
    if leaf_position > position {
        return Err(invalid_boundary());
    }
    let pending = family_from_event(pending_event).map_err(|_| invalid_boundary())?;
    if !matches!(&pending, PipelinePendingEnvelope::Family(value) if
        value.schema_revision == PIPELINE_TOOL_TYPED_FAMILY_SCHEMA && value.pause_kind == Some(PipelineToolPauseKind::Application))
    {
        return Err(invalid_boundary());
    }
    let current_boundary =
        boundary_ledger::outer_boundary_receipt(pending_event)?.ok_or_else(invalid_boundary)?;
    let scope_route = route_from_event(&boundary.checkpoint_thread_id, &pending, leaf)?
        .ok_or_else(invalid_boundary)?;
    let payload = GraphInterruptPayload::from_event(pending_event).ok_or_else(invalid_boundary)?;
    if payload.kind != "dynamic" || payload.node.is_some() {
        return Err(invalid_boundary());
    }
    let mut data = payload.data.as_ref().ok_or_else(invalid_boundary)?;
    // Prove every wrapper in the original graph pause names the same checkpoint route.
    for child in &scope_route.descendants {
        let node = child
            .graph_path
            .rsplit('/')
            .next()
            .ok_or_else(invalid_boundary)?;
        let thread = format!("{}/{}", boundary.checkpoint_thread_id, child.graph_path);
        if data.get("subgraph").and_then(Value::as_str) != Some(node)
            || data.get("thread").and_then(Value::as_str) != Some(thread.as_str())
            || data.get("checkpoint_id").and_then(Value::as_str)
                != Some(child.checkpoint_id.as_str())
        {
            return Err(invalid_boundary());
        }
        data = data.get("data").ok_or_else(invalid_boundary)?;
    }
    if data.get("schema_revision").and_then(Value::as_str)
        != Some(super::graph::PIPELINE_APPLICATION_HITL_SCHEMA)
        || data.get("guardrail_type").and_then(Value::as_str) != Some("application_sensitive_tool")
        || data.get("node_name").and_then(Value::as_str)
            != Some(scope_route.leaf_node_name.as_str())
        || data.get("application_call_id").and_then(Value::as_str)
            != Some(scope_route.application_call_id.as_str())
    {
        return Err(invalid_boundary());
    }
    let ids = data
        .get("interrupt_ids")
        .and_then(Value::as_array)
        .ok_or_else(invalid_boundary)?;
    let mut unique = BTreeSet::new();
    if ids.is_empty()
        || ids.len() > 16
        || ids.iter().any(|value| {
            value.as_str().is_none_or(|identity| {
                !valid_family_identity(identity) || !unique.insert(identity.to_owned())
            })
        })
    {
        return Err(invalid_boundary());
    }
    let leaf_interrupt_id = if let Some(pause) = static_leaf {
        let (original, _) = boundary::boundary_call(
            events,
            &pause.container_invocation_id,
            &pause.parent_call_id,
        )?;
        pause.matches_original_call(&original)?;
        pause.pause_id
    } else {
        let confirmation = leaf
            .actions
            .tool_confirmation
            .as_ref()
            .ok_or_else(invalid_boundary)?;
        let call_id = confirmation
            .function_call_id
            .as_deref()
            .ok_or_else(invalid_boundary)?;
        super::direct_hitl::sensitive_call_identity(
            &leaf.invocation_id,
            call_id,
            &confirmation.tool_name,
            &confirmation.args,
        )
        .map_err(|_| invalid_boundary())?
        .0
    };
    if !unique.contains(&leaf_interrupt_id) {
        return Err(invalid_boundary());
    }
    let interrupt_id = leaf_interrupt_id;
    let scope_events = events_for_scope(
        &events[..=position],
        leaf,
        &boundary.checkpoint_thread_id,
        pending.catalog().ok_or_else(invalid_boundary)?,
    )?;
    for event in &scope_events {
        validate_scoped_outer_boundary(
            event,
            &boundary.checkpoint_thread_id,
            Some(&original_lineage),
        )?;
    }
    let PipelinePendingEnvelope::Family(family) = pending else {
        return Err(invalid_boundary());
    };
    let checkpoint = Box::new(PipelineToolResume {
        interrupt_id,
        thread_id: family.thread_id,
        checkpoint: family.checkpoint,
        descendant_checkpoints: family.descendant_checkpoints,
        catalog: Some(family.catalog),
        resume_state: State::new(),
    });
    Ok(Some(PipelineApplicationBoundary {
        container_invocation_id: current_boundary.container_invocation_id,
        parent_call_id: boundary.parent_call_id,
        checkpoint_thread_id: boundary.checkpoint_thread_id,
        pending_event: pending_event.clone(),
        scope_route,
        scope_events,
        checkpoint,
    }))
}

const fn invalid_boundary() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidConfiguration,
        "the pipeline application boundary does not match its original checkpoint family",
    )
}

/// Adapt a typed static proof only after the static resolver validates rebuilt catalogs.
/// No mutation or checkpoint reseeding occurs here.
pub(crate) fn static_pipeline_tool_resume(
    event: &Event,
    proof: &ValidatedStaticToolContinuation,
) -> Result<PipelineToolResume, PipelinePauseError> {
    let pending = family_from_event(event)?;
    let PipelinePendingEnvelope::Family(family) = pending else {
        return Err(PipelinePauseError::Corrupt);
    };
    if family.schema_revision != PIPELINE_TOOL_TYPED_FAMILY_SCHEMA
        || family.pause_kind != Some(PipelineToolPauseKind::Static)
        || serde_json::to_value(&family.checkpoint).map_err(|_| PipelinePauseError::Corrupt)?
            != serde_json::to_value(proof.root_checkpoint())
                .map_err(|_| PipelinePauseError::Corrupt)?
    {
        return Err(PipelinePauseError::Corrupt);
    }
    for (thread, id) in proof.proven_checkpoint_ids() {
        let checkpoint = if thread == &family.thread_id {
            Some(&family.checkpoint)
        } else {
            family
                .descendant_checkpoints
                .iter()
                .find(|checkpoint| checkpoint.thread_id == *thread)
        }
        .ok_or(PipelinePauseError::Corrupt)?;
        if checkpoint.checkpoint_id != *id {
            return Err(PipelinePauseError::Corrupt);
        }
    }
    // After normalization is authority only for exact checkpoints already proved above.
    let recorded_normalization: BTreeMap<String, String> = proof
        .resume_state()
        .get(super::graph::static_pause::STATIC_AFTER_CHECKPOINTS_STATE_KEY)
        .map(|value| serde_json::from_value(value.clone()).map_err(|_| PipelinePauseError::Corrupt))
        .transpose()?
        .unwrap_or_default();
    if &recorded_normalization != proof.normalization_ids()
        || proof
            .normalization_ids()
            .iter()
            .any(|(thread, id)| proof.proven_checkpoint_ids().get(thread) != Some(id))
    {
        return Err(PipelinePauseError::Corrupt);
    }
    Ok(PipelineToolResume {
        interrupt_id: proof.pause_id().to_owned(),
        thread_id: family.thread_id,
        checkpoint: family.checkpoint,
        descendant_checkpoints: family.descendant_checkpoints,
        catalog: Some(family.catalog),
        resume_state: {
            let mut state = proof.resume_state().clone();
            if state.contains_key(super::graph::static_pause::STATIC_TEXT_RESUME_STATE_KEY) {
                state.remove("input");
                state.remove("messages");
            }
            state
        },
    })
}

fn validate_family_catalog(catalog: &PipelineCheckpointCatalog) -> Result<(), PipelinePauseError> {
    let root = catalog.root.as_ref().ok_or(PipelinePauseError::Corrupt)?;
    if !root.application_id.is_valid()
        || !root.version_id.is_valid()
        || root.definition_digest == [0; 32]
        || catalog.descendants.len() > MAX_PIPELINE_CHECKPOINT_PATHS
    {
        return Err(PipelinePauseError::Corrupt);
    }
    for (path, revision) in &catalog.descendants {
        let parts = path.split('/').collect::<Vec<_>>();
        if parts.len() > MAX_PIPELINE_COMPOSITION_DEPTH
            || parts.iter().any(|part| {
                part.is_empty()
                    || matches!(*part, "." | "..")
                    || part.len() > 128
                    || !part.bytes().all(|byte| {
                        byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'-' | b'.' | b':')
                    })
            })
            || !revision.application_id.is_valid()
            || !revision.version_id.is_valid()
            || revision.definition_digest == [0; 32]
        {
            return Err(PipelinePauseError::Corrupt);
        }
        let mut ancestor = path.as_str();
        while let Some((parent, _)) = ancestor.rsplit_once('/') {
            if !catalog.descendants.contains_key(parent) {
                return Err(PipelinePauseError::Corrupt);
            }
            ancestor = parent;
        }
    }
    Ok(())
}

/// One checkpoint-proven continuation of a paused child pipeline.
pub(crate) struct PipelineToolResume {
    interrupt_id: String,
    thread_id: String,
    checkpoint: Checkpoint,
    descendant_checkpoints: Vec<Checkpoint>,
    catalog: Option<PipelineCheckpointCatalog>,
    resume_state: State,
}

impl PipelineToolResume {
    #[cfg(test)]
    pub(crate) fn for_route_test(interrupt_id: &str, thread_id: &str) -> Self {
        Self {
            interrupt_id: interrupt_id.to_owned(),
            thread_id: thread_id.to_owned(),
            checkpoint: Checkpoint::new(thread_id, State::new(), 0, Vec::new()),
            descendant_checkpoints: Vec::new(),
            catalog: None,
            resume_state: State::new(),
        }
    }

    #[must_use]
    pub(crate) fn interrupt_id(&self) -> &str {
        &self.interrupt_id
    }

    #[must_use]
    pub(crate) fn thread_id(&self) -> &str {
        &self.thread_id
    }
}

/// What a person decides on a child-pipeline pause.
enum PipelinePauseDecision {
    /// The route of the child's own `hitl` node.
    Gate { definition_digest: String },
    /// One call: of a tool node, of a tool of an LLM node, or of a node the
    /// discovery floor asked about.
    Tool(Box<PipelineToolHitlEventBinding>),
}

/// What one persisted child-pipeline pause says about itself.
pub(crate) struct PipelinePauseIdentity {
    pub(crate) interrupt_id: String,
    pub(crate) tool_name: String,
    pub(crate) container_invocation_id: String,
    pub(crate) parent_call_id: String,
    pub(crate) checkpoint_thread_id: String,
    pub(crate) node_name: String,
    decision: PipelinePauseDecision,
    available_actions: Vec<String>,
    pending: PipelinePendingEnvelope,
    nested_checkpoints: Vec<(String, String, String)>,
}

impl PipelinePauseIdentity {
    #[must_use]
    pub(crate) fn allows(&self, graph_action: &str) -> bool {
        self.available_actions
            .iter()
            .any(|candidate| candidate == graph_action)
    }

    /// The call a tool approval pause names; `None` for a `hitl` node.
    #[must_use]
    pub(crate) fn tool_call_id(&self) -> Option<&str> {
        match &self.decision {
            PipelinePauseDecision::Gate { .. } => None,
            PipelinePauseDecision::Tool(binding) => Some(binding.tool_call_id()),
        }
    }

    /// Bind one browser decision to this pause's own checkpoint.
    ///
    /// The envelope's identity is checked against the decoded checkpoint here
    /// rather than at decode time, because this is the last point before the
    /// child graph would be re-entered: a blob whose checkpoint names another
    /// thread, another checkpoint id, or a different pending node is a blob
    /// that cannot resume THIS pause.
    pub(crate) fn into_resume(
        self,
        graph_action: &str,
        value: &str,
    ) -> Result<PipelineToolResume, PipelinePauseError> {
        if !self.allows(graph_action) {
            return Err(PipelinePauseError::Stale);
        }
        self.pending.validate()?;
        let (_, _, root_node) = self.pending.root_identity();
        let expected_root_node = self
            .nested_checkpoints
            .first()
            .map_or(self.node_name.as_str(), |entry| entry.0.as_str());
        if root_node != expected_root_node
            || self.pending.root().thread_id != self.checkpoint_thread_id
        {
            return Err(PipelinePauseError::Corrupt);
        }
        for (index, (_, thread, id)) in self.nested_checkpoints.iter().enumerate() {
            let checkpoint = self
                .pending
                .checkpoint(thread)
                .ok_or(PipelinePauseError::Corrupt)?;
            let next_node = self
                .nested_checkpoints
                .get(index + 1)
                .map_or(self.node_name.as_str(), |entry| entry.0.as_str());
            if checkpoint.checkpoint_id != *id || checkpoint.pending_nodes.as_slice() != [next_node]
            {
                return Err(PipelinePauseError::Corrupt);
            }
        }
        let resume_state = match &self.decision {
            PipelinePauseDecision::Gate { definition_digest } => {
                pipeline_hitl_resume_state(&self.node_name, definition_digest, graph_action, value)
            }
            PipelinePauseDecision::Tool(binding) => {
                let leaf = match self.nested_checkpoints.last() {
                    Some((_, thread, _)) => self
                        .pending
                        .checkpoint(thread)
                        .ok_or(PipelinePauseError::Corrupt)?,
                    None => self.pending.root(),
                };
                pipeline_tool_resume_state(binding, &leaf.state, graph_action, value)
                    .map_err(|_| PipelinePauseError::Stale)?
            }
        };
        let (checkpoint, descendant_checkpoints, catalog) = match self.pending {
            PipelinePendingEnvelope::Legacy(value) => (value.checkpoint, Vec::new(), None),
            PipelinePendingEnvelope::Family(value) => (
                value.checkpoint,
                value.descendant_checkpoints,
                Some(value.catalog),
            ),
        };
        Ok(PipelineToolResume {
            interrupt_id: self.interrupt_id,
            thread_id: self.checkpoint_thread_id,
            checkpoint,
            descendant_checkpoints,
            catalog,
            resume_state,
        })
    }
}

/// Why one persisted pause could not be bound.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum PipelinePauseError {
    /// The decision does not name an action this card offered.
    Stale,
    /// The persisted pending state does not describe this pause.
    Corrupt,
}

/// Read the pause a persisted descendant event carries, if it carries one.
///
/// `Ok(None)` means "not a child-pipeline pause" and is the common answer:
/// every other event in a session reaches this. Only an event this module
/// itself wrote carries [`PIPELINE_TOOL_PENDING_METADATA_KEY`], and the
/// interrupt identity is RECOMPUTED from the event by the same binding the
/// browser projection used, never read from the blob.
pub(crate) fn pipeline_pause_identity(
    event: &Event,
) -> Result<Option<PipelinePauseIdentity>, PipelinePauseError> {
    let Some(raw) = event
        .provider_metadata
        .get(PIPELINE_TOOL_PENDING_METADATA_KEY)
    else {
        return Ok(None);
    };
    if raw.len() > MAX_PIPELINE_TOOL_PENDING_BYTES {
        return Err(PipelinePauseError::Corrupt);
    }
    let container_invocation_id = event
        .provider_metadata
        .get(DESCENDANT_CONTAINER_INVOCATION_KEY)
        .ok_or(PipelinePauseError::Corrupt)?
        .clone();
    let parent_call_id = event
        .provider_metadata
        .get(DESCENDANT_PARENT_CALL_KEY)
        .ok_or(PipelinePauseError::Corrupt)?
        .clone();
    let checkpoint_thread_id = event
        .provider_metadata
        .get(DESCENDANT_CHECKPOINT_THREAD_KEY)
        .ok_or(PipelinePauseError::Corrupt)?
        .clone();
    let pending = serde_json::from_str::<PipelinePendingEnvelope>(raw)
        .map_err(|_| PipelinePauseError::Corrupt)?;
    pending.validate()?;
    if matches!(&pending, PipelinePendingEnvelope::Family(value) if value.pause_kind.is_some_and(|kind| kind != PipelineToolPauseKind::DynamicNode))
    {
        // Typed ordinary/static coordinators own these families. They are not dynamic HITL-node cards.
        return Ok(None);
    }
    if pending.root_identity().0 != checkpoint_thread_id {
        return Err(PipelinePauseError::Corrupt);
    }
    // The card's own identity, recomputed by the projection's parser off a
    // COPY without the private keys — the same event the browser saw.
    let mut projected = event.clone();
    strip_descendant_private_metadata(&mut projected);
    // The projector clears the child's tier before the descendant projector
    // sees a graph interrupt; the binding below applies the same rule, so the
    // event this reads is byte-for-byte the one the browser was shown.
    projected.branch.clear();
    let binding = ChildPauseBinding::of(&projected, &event.author, &checkpoint_thread_id)
        .ok_or(PipelinePauseError::Corrupt)?;
    Ok(Some(PipelinePauseIdentity {
        interrupt_id: binding.interrupt_id().to_owned(),
        tool_name: event.author.clone(),
        container_invocation_id,
        parent_call_id,
        checkpoint_thread_id,
        node_name: binding.node_name().to_owned(),
        available_actions: binding.available_actions(),
        nested_checkpoints: binding
            .nested_checkpoints()
            .iter()
            .map(|checkpoint| {
                (
                    checkpoint.node_name().to_owned(),
                    checkpoint.thread_id().to_owned(),
                    checkpoint.checkpoint_id().to_owned(),
                )
            })
            .collect(),
        decision: binding.into_decision(),
        pending,
    }))
}

/// The pause a child pipeline's graph raised for a person: its own `hitl`
/// node, or the approval of one call.
enum ChildPauseBinding {
    Gate(Box<PipelineHitlEventBinding>),
    Tool(Box<PipelineToolHitlEventBinding>),
}

impl ChildPauseBinding {
    fn of(event: &Event, name: &str, thread_id: &str) -> Option<Self> {
        pipeline_hitl_event_binding(event, name, thread_id)
            .map(|binding| Self::Gate(Box::new(binding)))
            .or_else(|_| {
                pipeline_tool_event_binding(event, name, thread_id)
                    .map(|binding| Self::Tool(Box::new(binding)))
            })
            .ok()
    }

    fn interrupt_id(&self) -> &str {
        match self {
            Self::Gate(binding) => binding.interrupt_id(),
            Self::Tool(binding) => binding.interrupt_id(),
        }
    }

    fn node_name(&self) -> &str {
        match self {
            Self::Gate(binding) => binding.node_name(),
            Self::Tool(binding) => binding.node_name(),
        }
    }

    fn nested_checkpoints(&self) -> &[NestedPipelineCheckpoint] {
        match self {
            Self::Gate(binding) => binding.nested_checkpoints(),
            Self::Tool(binding) => binding.nested_checkpoints(),
        }
    }

    fn available_actions(&self) -> Vec<String> {
        match self {
            Self::Gate(binding) => ["approve", "reject", "edit"]
                .into_iter()
                .filter(|action| binding.allows(action))
                .map(ToOwned::to_owned)
                .collect(),
            Self::Tool(_) => ["approve", "reject", "block_with_comment"]
                .map(ToOwned::to_owned)
                .to_vec(),
        }
    }

    fn into_decision(self) -> PipelinePauseDecision {
        match self {
            Self::Gate(binding) => PipelinePauseDecision::Gate {
                definition_digest: binding.definition_digest().to_owned(),
            },
            Self::Tool(binding) => PipelinePauseDecision::Tool(binding),
        }
    }
}

enum DrainChildOutcome {
    Completed(Value),
    Interrupted(Value),
}

impl DrainChildOutcome {
    fn into_value(self) -> Value {
        match self {
            Self::Completed(value) | Self::Interrupted(value) => value,
        }
    }
}

/// Who the child is, for the one call being drained.
///
/// Three strings that always travel together and are each derived from the
/// parent's call: passing them as one value keeps `drain_child`'s owner count
/// honest and stops a caller supplying a branch from one call beside an
/// invocation id from another.
struct ChildIdentity<'call> {
    invocation_id: &'call str,
    branch: &'call str,
    thread_id: &'call str,
    /// FU-291: the call runs on a durable nested thread of a fan-out member.
    durable: Option<&'call DurableToolCall>,
}

struct DurableInvokeTarget {
    admission: Arc<dyn super::graph::tool_pipeline_threads::ToolPipelineAdmission>,
    agent_thread: String,
    parent_scope:
        Option<Arc<dyn super::pipeline::saved_child_scope_provider::SavedChildScopeProvider>>,
    orch_child_thread: Option<String>,
    parallel_binding: Option<Arc<super::graph::compiler::ParallelCompilerBinding>>,
    enclosing_depth: Option<usize>,
}

/// What proves a durable nested pipeline's thread on each event it sends
/// (C1): its receipt, serialized once per call (review 6).
struct DurableToolCall {
    receipt: Option<String>,
    tool_threads: Arc<super::graph::tool_pipeline_threads::ToolPipelineThreads>,
}

/// The upstream code of a transient failure to admit or read a durable nested
/// thread: a retryable dependency failure, never a refusal (C5).
pub(crate) const TOOL_THREAD_UNAVAILABLE_CODE: &str = "pipeline.tool_thread_unavailable";

/// FU-291 review 3: a pipeline call inside a fan-out member whose family lends
/// no nested thread admission: refused typed, never run in memory.
pub(crate) const TOOL_THREAD_UNBOUND_CODE: &str = "pipeline.tool_thread_unbound";

/// In-process attempts at a transient admission or read before answering
/// the Agent a retryable failure.
const DURABLE_DEPENDENCY_ATTEMPTS: u32 = 3;

/// Retried only where the store itself says a retry can succeed
/// (`PostgresCheckpointError::retryable`, review 1).
fn is_transient_checkpoint_error(error: &adk_rust::graph::GraphError) -> bool {
    crate::state::checkpoint_error_code(error).is_some_and(|(_, retryable)| retryable)
}

fn tool_thread_unbound() -> adk_rust::AdkError {
    adk_rust::AdkError::new(
        adk_rust::ErrorComponent::Agent,
        adk_rust::ErrorCategory::Unsupported,
        TOOL_THREAD_UNBOUND_CODE,
        "the saved pipeline call has no durable thread admission in this member",
    )
}

fn tool_thread_unavailable() -> adk_rust::AdkError {
    adk_rust::AdkError::new(
        adk_rust::ErrorComponent::Agent,
        adk_rust::ErrorCategory::Unavailable,
        TOOL_THREAD_UNAVAILABLE_CODE,
        "the saved pipeline's durable thread is temporarily unavailable",
    )
}

fn writer_not_current_error() -> adk_rust::AdkError {
    adk_rust::AdkError::new(
        adk_rust::ErrorComponent::Graph,
        adk_rust::ErrorCategory::Internal,
        super::graph::fanout_control::WRITER_NOT_CURRENT_CODE,
        "the fan-out child writer is no longer current",
    )
}

fn preserve_writer_not_current(error: adk_rust::AdkError) -> adk_rust::AdkError {
    if error.code == super::graph::fanout_control::WRITER_NOT_CURRENT_CODE {
        return error;
    }
    let candidate = match error.code {
        "graph.checkpoint" => adk_rust::graph::GraphError::CheckpointError(
            error
                .message
                .strip_prefix("Checkpoint error: ")
                .unwrap_or(&error.message)
                .to_owned(),
        ),
        "graph.node_execution_failed" => adk_rust::graph::GraphError::NodeExecutionFailed {
            node: String::new(),
            message: error.message.clone(),
        },
        _ => return error,
    };
    if super::graph::fanout_control::is_lease_lost(&candidate) {
        writer_not_current_error()
    } else {
        error
    }
}

/// FU-338: whether a nested thread stamped `stamp` may run the definition
/// Main digests as `current`: the registered refusal code when it may not.
fn definition_refusal(
    stamp: Option<[u8; 32]>,
    current: Option<[u8; 32]>,
) -> Option<elitea_faults::Code> {
    match (stamp, current) {
        (Some(stamp), Some(current)) if stamp == current => None,
        (Some(_), Some(_)) => {
            Some(elitea_faults::codes::PIPELINE_RECOVERY_TOOL_PIPELINE_DEFINITION_CHANGED)
        }
        _ => Some(elitea_faults::codes::PIPELINE_RECOVERY_TOOL_PIPELINE_DEFINITION_UNPROVEN),
    }
}

/// FU-338: the refused nested pipeline call, answered to the model as a tool
/// error naming its registered code. Nothing of the call ran again.
fn tool_definition_refusal_result(tool_name: &str, code: elitea_faults::Code) -> Value {
    let changed = code.as_str()
        == elitea_faults::codes::PIPELINE_RECOVERY_TOOL_PIPELINE_DEFINITION_CHANGED.as_str();
    let message = if changed {
        format!(
            "The pipeline '{tool_name}' was not continued: it was edited after this call started, so the interrupted call cannot resume or answer on it. Nothing was repeated; earlier steps of that call may have had effects."
        )
    } else {
        format!(
            "The pipeline '{tool_name}' was not run: its saved version could not be proven unchanged for this call. Nothing was repeated."
        )
    };
    json!({
        "error": message,
        "failure": {
            "code": code.as_str(),
            "message": message,
            "recoverable": changed,
            "retryable": false,
            "recovery_action": if changed { "revise_task" } else { "ask_administrator" },
        }
    })
}

/// D3: the member's nested pipeline bound, answered to the model as a tool
/// error naming the limit it reached (review 5: the per-member calls or the
/// member's shared thread total).
fn tool_thread_limit_result(tool_name: &str, error: &adk_rust::graph::GraphError) -> Value {
    use super::graph::tool_pipeline_threads::{
        MAX_TOOL_PIPELINE_THREADS_PER_MEMBER, TOOL_PIPELINE_LIMIT_CODE,
        TOOL_PIPELINE_TOTAL_LIMIT_CODE, is_tool_pipeline_total_limit,
    };
    let (code, message) = if is_tool_pipeline_total_limit(error) {
        (
            TOOL_PIPELINE_TOTAL_LIMIT_CODE,
            format!(
                "The pipeline '{tool_name}' was not run: a Map item or Parallel branch holds at most {} checkpoint threads in all, its own included.",
                super::graph::fanout_budget::MAX_CHILD_THREADS
            ),
        )
    } else {
        (
            TOOL_PIPELINE_LIMIT_CODE,
            format!(
                "The pipeline '{tool_name}' was not run: a Map item or Parallel branch runs at most {MAX_TOOL_PIPELINE_THREADS_PER_MEMBER} saved pipeline calls."
            ),
        )
    };
    json!({
        "error": message,
        "failure": {
            "code": code,
            "message": message,
            "recoverable": true,
            "retryable": false,
            "recovery_action": "revise_task",
        }
    })
}

/// #3424: the stable code of a Printer pause a pipeline call cannot carry.
pub(crate) const PRINTER_PAUSE_UNSUPPORTED_CODE: &str = "pipeline.printer_pause_unsupported";

/// #3424: why one Printer pause of a pipeline called as an Agent's tool has
/// no card. Every other Printer pause of such a call is shown and resumed.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum PrinterPauseRefusal {
    /// The call runs inside a Map item or Parallel branch, whose durable
    /// nested thread admits no pause (D-7).
    DurableMember,
    /// The Printer belongs to a pipeline that this pipeline runs.
    NestedPipeline,
    /// The call is made by an Agent node of a pipeline root, which owns the
    /// checkpoint thread a card would have to name.
    GraphRoot,
    /// The pause did not carry the proof a card needs.
    Unbound,
}

/// #3424: one Printer pause the call cannot carry, answered to the model as a
/// tool error that names the Printer. Nothing after the Printer ran, and the
/// same call would pause at the same Printer again, so it is not retryable.
pub(crate) fn printer_pause_unsupported_result(
    tool_name: &str,
    node: &str,
    refusal: PrinterPauseRefusal,
) -> Value {
    let reason = match refusal {
        PrinterPauseRefusal::DurableMember => {
            "a pipeline that an Agent calls from a Map item or Parallel branch cannot wait for one"
        }
        PrinterPauseRefusal::NestedPipeline => {
            "a Printer in a pipeline that this pipeline runs cannot show its card through an Agent's tool call"
        }
        PrinterPauseRefusal::GraphRoot => {
            "a pipeline that an Agent node of another pipeline calls cannot show its card"
        }
        PrinterPauseRefusal::Unbound => "this pause could not be shown as a card",
    };
    let message = format!(
        "The pipeline '{tool_name}' stopped at its Printer node '{node}': a Printer pauses the pipeline until the user replies, and {reason}. Nothing after the Printer ran."
    );
    json!({
        "error": message,
        "failure": {
            "code": PRINTER_PAUSE_UNSUPPORTED_CODE,
            "message": message,
            "recoverable": false,
            "retryable": false,
            "recovery_action": "revise_task",
            "guidance": "Do not call this pipeline again for the same task. Tell the user the pipeline waits for a reply at its Printer node, and that it answers when it is run on its own.",
        }
    })
}

/// Durable receipt metadata attached when `launch_capability` executes a
/// saved pipeline directly as an `orchestrator_launch` scope.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(super) struct OrchestratorPipelineLaunchBinding {
    pub(super) launch_id: String,
    pub(super) launch_digest_sha256: String,
    pub(super) definition_sha256: [u8; 32],
    pub(super) child_thread_id: String,
    pub(super) application_id: Option<String>,
    pub(super) version_id: Option<String>,
    pub(super) admitted_depth: usize,
}

/// One saved pipeline exposed to the parent model as a `task` tool.
pub(super) struct ApplicationPipelineTool {
    name: String,
    description: String,
    definition: Arc<PipelineDefinition>,
    runtimes: PipelineNodeRuntimes,
    node_events: PipelineNodeEventReceiver,
    conversation_thread_id: String,
    event_sender: Option<ApplicationEventSender>,
    resume: Option<ApplicationResumeCoordinator>,
    /// FU-338: Main's frozen definition digest of this saved pipeline version
    /// (its nodes, tools, `llm_settings` and toolkit references as the run uses
    /// them), when Main served one. A fan-out member's nested thread stamps it
    /// at its first admission and is re-entered only under the same digest.
    definition_sha256: Option<[u8; 32]>,
    /// FU-358: lends a claim-fenced node-recovery journal scoped to one
    /// non-member call of this saved pipeline tool, so effectful direct
    /// toolkit/MCP nodes journal under the run's current claim and lease.
    tool_journals:
        Option<Arc<dyn super::graph::node_recovery_runtime::PipelineToolJournalAuthority>>,
    /// #3424: the call is made beneath a pipeline root, whose Printer pauses
    /// are refused by name when reached instead of shown as a card.
    under_graph_root: bool,
    /// Set only for a saved pipeline executed directly via `launch_capability`.
    orchestrator_launch: Option<OrchestratorPipelineLaunchBinding>,
    /// Root-only durable admission + fan-out binding for Ordinary/Orchestrator roots.
    root_tool_pipelines: Option<super::application_tools::RootToolPipelineBinding>,
    /// Shared invocation abort latch used to stop the enclosing `LlmAgent`
    /// before it can start another turn after writer-fence loss.
    dispatch_abort: Option<super::dispatch_journal::DispatchAbort>,
}

/// What one pipeline child needs from the parent that calls it.
pub(super) struct PipelineToolParentBinding {
    /// The durable conversation thread the child's own checkpoint thread is
    /// namespaced under.
    pub(super) conversation_thread_id: String,
    pub(super) event_sender: Option<ApplicationEventSender>,
    pub(super) resume: Option<ApplicationResumeCoordinator>,
    pub(super) tool_journals:
        Option<Arc<dyn super::graph::node_recovery_runtime::PipelineToolJournalAuthority>>,
    /// #3424: the parent is an Agent node beneath a pipeline root.
    pub(super) under_graph_root: bool,
    pub(super) orchestrator_launch: Option<OrchestratorPipelineLaunchBinding>,
    pub(super) root_tool_pipelines: Option<super::application_tools::RootToolPipelineBinding>,
    pub(super) dispatch_abort: Option<super::dispatch_journal::DispatchAbort>,
}

pub(super) fn resolve_durable_pipeline_enclosing_depth(
    ctx_branch: &str,
    orch_binding_depth: Option<usize>,
    orch_scope: Option<&super::application_tools::OrchestratorLaunchScope>,
) -> usize {
    let caller_hops = super::application_tools::application_branch_depth(ctx_branch).unwrap_or(0);
    if let Some(admitted_depth) = orch_binding_depth {
        return admitted_depth.max(caller_hops.saturating_add(1)).max(1);
    }
    if let Some(scope) = orch_scope {
        let extra_hops = caller_hops.saturating_sub(scope.launch_branch_depth);
        return scope
            .enclosing_depth
            .max(scope.launch_branch_depth)
            .saturating_add(extra_hops)
            .saturating_add(1);
    }
    caller_hops.saturating_add(1)
}

impl ApplicationPipelineTool {
    pub(super) fn new(
        name: String,
        description: String,
        definition: PipelineDefinition,
        runtimes: PipelineNodeRuntimes,
        node_events: PipelineNodeEventReceiver,
        parent: PipelineToolParentBinding,
        definition_sha256: Option<[u8; 32]>,
    ) -> Self {
        Self {
            name,
            description,
            definition: Arc::new(definition),
            runtimes,
            node_events,
            conversation_thread_id: parent.conversation_thread_id,
            event_sender: parent.event_sender,
            resume: parent.resume,
            definition_sha256,
            tool_journals: parent.tool_journals,
            under_graph_root: parent.under_graph_root,
            orchestrator_launch: parent.orchestrator_launch,
            root_tool_pipelines: parent.root_tool_pipelines,
            dispatch_abort: parent.dispatch_abort,
        }
    }

    fn has_fanout_in_closure(&self) -> bool {
        self.definition.has_fanout_nodes()
            || self
                .runtimes
                .composition_definitions()
                .is_some_and(|defs| defs.values().any(PipelineDefinition::has_fanout_nodes))
    }

    async fn abort_for_lease_lost(&self) -> adk_rust::AdkError {
        if let Some(abort) = &self.dispatch_abort {
            abort.record_writer_not_current();
        }
        if let Some(sender) = super::application_tools::routed_sender(self.event_sender.as_ref()) {
            let _ = sender
                .send(ApplicationEventSignal::Fatal(
                    super::application_tools::ApplicationEventFailure::Model(
                        super::graph::fanout_control::WRITER_NOT_CURRENT_CODE,
                    ),
                ))
                .await;
        }
        writer_not_current_error()
    }
}

/// The description one saved pipeline child publishes to the parent model.
#[must_use]
pub(crate) fn pipeline_tool_description(alias: &str, stored: Option<&str>) -> String {
    const SEPARATOR: &str = " Purpose: ";

    let mut description = format!(
        "Run the saved Elitea pipeline '{alias}' on one self-contained task. The pipeline executes its own stored graph and returns its result; include everything it needs in task."
    );
    if let Some(stored) = stored.filter(|value| !value.is_empty()) {
        let remaining =
            MAX_PIPELINE_DESCRIPTION_BYTES.saturating_sub(description.len() + SEPARATOR.len());
        if remaining == 0 {
            return description;
        }
        description.push_str(SEPARATOR);
        if stored.len() <= remaining {
            description.push_str(stored);
            return description;
        }
        // Cut on a character boundary, never inside a code point.
        let boundary = stored
            .char_indices()
            .map(|(index, _)| index)
            .take_while(|index| *index <= remaining)
            .last()
            .unwrap_or(0);
        description.push_str(&stored[..boundary]);
    }
    description
}

#[async_trait]
impl Tool for ApplicationPipelineTool {
    fn name(&self) -> &str {
        &self.name
    }

    fn description(&self) -> &str {
        &self.description
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "properties": {
                "task": {
                    "type": "string",
                    "minLength": 1,
                    "maxLength": MAX_APPLICATION_TASK_BYTES,
                    "description": "Required self-contained task for this saved pipeline. It becomes the pipeline's input; maximum 240 KiB UTF-8."
                }
            },
            "required": ["task"],
            "additionalProperties": false
        }))
    }

    fn response_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "oneOf": [
                {
                    "properties": {"response": {"type": "string"}},
                    "required": ["response"],
                    "additionalProperties": false
                },
                {
                    "properties": {"error": {"type": "string"}, "failure": {"type": "object"}},
                    "required": ["error", "failure"],
                    "additionalProperties": false
                }
            ]
        }))
    }

    async fn execute(
        &self,
        ctx: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let span = tracing::info_span!(
            "agent.nested_pipeline.invoke",
            tool_name = %self.name,
            invocation_id = %ctx.invocation_id(),
            function_call_id = %ctx.function_call_id(),
            resumed = tracing::field::Empty,
            outcome = tracing::field::Empty,
        );
        // Boxed: each nesting level (agent -> pipeline -> agent) otherwise keeps the child's
        // state machine on the polling thread's stack. Every descendant running under a
        // pipeline subtree MUST fail closed against steering.
        let result = super::application_tools::with_pipeline_subtree(
            Box::pin(self.invoke_child(ctx.clone(), arguments)).instrument(span.clone()),
        )
        .await;
        span.record(
            "outcome",
            match &result {
                Ok(_) => "succeeded",
                Err(_) => "failed",
            },
        );
        match result {
            Err(error) => {
                if let Some(report) =
                    super::application_tools::child_failure_report(&error, None, false, None)
                {
                    tracing::error!(
                        event = "nested_pipeline_failed",
                        invocation_id = %ctx.invocation_id(),
                        function_call_id = %ctx.function_call_id(),
                        error_code = error.code,
                        cause_message = report["failure"]["message"].as_str(),
                        recovery = report["failure"]["recovery_action"].as_str(),
                        "child pipeline model failed; returning failure to the orchestrator"
                    );
                    Ok(report)
                } else {
                    Err(error)
                }
            }
            Ok(value) => Ok(value),
        }
    }
}

impl ApplicationPipelineTool {
    /// The child graph's checkpoint thread for one exact parent tool call.
    #[must_use]
    fn checkpoint_thread_id(&self, call_id: &str) -> String {
        format!("{}/{call_id}", self.conversation_thread_id)
    }

    /// #3424: the Printer node a root `after` interrupt of this pipeline
    /// names, when it names one.
    fn root_printer_pause_node(&self, event: &Event) -> Option<String> {
        let payload = GraphInterruptPayload::from_event(event)?;
        let node = payload.node?;
        (payload.kind == "after" && self.definition.is_printer_node(&node)).then_some(node)
    }

    /// #3424: the named refusal of one Printer pause this call cannot carry.
    fn printer_pause_unsupported(&self, node: &str, refusal: PrinterPauseRefusal) -> Value {
        tracing::warn!(
            event = "nested_pipeline_printer_pause_refused",
            tool_name = %self.name,
            node_id = %node,
            refusal = ?refusal,
            "a saved pipeline tool paused at a Printer this call cannot show"
        );
        printer_pause_unsupported_result(&self.name, node, refusal)
    }

    fn has_scoped_action_nodes_in_scope(&self) -> bool {
        self.definition.has_http_nodes()
            || self.definition.has_db_nodes()
            || self.definition.has_code_nodes()
            || self.runtimes.saved_http_owner().is_some_and(|owner| {
                owner.has_http_nodes
                    || owner.has_db_nodes
                    || owner.has_code_nodes
                    || owner.has_code_debug
                    || owner.has_code_workspace
                    || owner.has_platform_broker
            })
    }

    async fn checkpoint_thread_for_call(
        &self,
        ctx: &dyn ToolContext,
        arguments: &Value,
    ) -> adk_rust::Result<String> {
        if let Some(binding) = &self.orchestrator_launch {
            let Some(coordinator) = &self.resume else {
                return Err(child_execution_error());
            };
            let lineage = coordinator
                .pipeline_call_lineage(
                    ctx.invocation_id(),
                    ctx.function_call_id(),
                    &self.name,
                    arguments,
                )
                .await
                .map_err(|_| child_execution_error())?;
            let expected = match (&binding.application_id, &binding.version_id) {
                (Some(app_id), Some(ver_id)) => {
                    let (batch, ordinal, call_id, _, args_sha) = lineage.identity_fields();
                    let ord_u32 = u32::try_from(ordinal).map_err(|_| child_execution_error())?;
                    super::pipeline::saved_child_scope_provider::orchestrator_launch_durable_thread(
                        &self.conversation_thread_id,
                        batch,
                        ord_u32,
                        call_id,
                        args_sha,
                        app_id,
                        ver_id,
                    )
                    .map_err(|_| child_execution_error())?
                }
                (None, None) => {
                    super::pipeline::saved_child_scope_provider::orchestrator_launch_child_thread(
                        &self.conversation_thread_id,
                        &binding.launch_id,
                        &binding.launch_digest_sha256,
                    )
                    .map_err(|_| child_execution_error())?
                }
                _ => return Err(child_execution_error()),
            };
            if expected != binding.child_thread_id {
                return Err(child_execution_error());
            }
            return Ok(binding.child_thread_id.clone());
        }
        let static_tool = self.definition.has_static_interrupts()
            || self.has_scoped_action_nodes_in_scope()
            || self
                .runtimes
                .composition_definitions()
                .is_some_and(|definitions| {
                    definitions
                        .values()
                        .any(PipelineDefinition::has_static_interrupts)
                });
        let required = static_tool
            || self
                .runtimes
                .application_scopes()
                .is_some_and(super::pipeline::scoped_applications::PipelineApplicationScopeRegistry::has_ordinary_applications);
        // #3424: a Printer pauses as a static `after` pause of this tool, so it
        // wants the call's lineage thread too, but never needs it to start: a
        // call without one runs on its plain thread and is refused by name only
        // if it reaches the Printer. Beneath a pipeline root it is never bound.
        let printer = !required && self.definition.has_printer_nodes() && !self.under_graph_root;
        if !required && !printer {
            return Ok(self.checkpoint_thread_id(ctx.function_call_id()));
        }
        let thread = match &self.resume {
            Some(coordinator) => coordinator
                .pipeline_call_lineage(
                    ctx.invocation_id(),
                    ctx.function_call_id(),
                    &self.name,
                    arguments,
                )
                .await
                .ok()
                .and_then(|lineage| {
                    static_checkpoint_thread(&self.conversation_thread_id, &lineage).ok()
                }),
            None => None,
        };
        match thread {
            Some(thread) => Ok(thread),
            None if printer => Ok(self.checkpoint_thread_id(ctx.function_call_id())),
            None => Err(child_execution_error()),
        }
    }

    /// #3424 / D1b / D2a: whether this call's Printer pauses are bound as static
    /// `after` pauses: on a `/static-v1:`, `/orch-v1:`, or durable `/pt1:` call
    /// thread, never beneath a pipeline root.
    fn binds_printer_pauses(&self, thread_id: &str) -> bool {
        !self.under_graph_root
            && (thread_id.contains("/static-v1:")
                || thread_id.contains("/orch-v1:")
                || thread_id.contains(super::graph::tool_pipeline_threads::THREAD_SEGMENT))
    }

    /// Runtime guard for durable nested threads: `Agent`, static pauses,
    /// composed child pipelines, and scoped ordinary descendants are supported
    /// via multi-thread `/pt1:` admission in Track D2a.
    fn durable_unsupported() -> bool {
        super::graph::compiler::PipelineDefinition::durable_tool_refusal().is_some()
    }

    /// Admit the call's nested thread family and read its latest row, retrying
    /// a transient store failure in process (C5). `Err(result)` is the typed
    /// tool error the model reads past the member's bound (D3).
    async fn admit_durable(
        &self,
        ctx: &dyn ToolContext,
        admission: &dyn super::graph::tool_pipeline_threads::ToolPipelineAdmission,
        agent_thread: &str,
        lineage: &PipelineToolCallLineage,
        orch_child_thread: Option<&str>,
        descendant_paths: &[String],
    ) -> adk_rust::Result<
        Result<
            (
                super::graph::tool_pipeline_threads::AdmittedToolPipeline,
                Option<Checkpoint>,
            ),
            Value,
        >,
    > {
        let mut attempt = 0;
        loop {
            attempt += 1;
            let read = async {
                let admitted = if let Some(child_thread_id) = orch_child_thread {
                    admission
                        .admit_orchestrator_pipeline(
                            child_thread_id,
                            self.definition_sha256,
                            descendant_paths,
                        )
                        .await?
                } else {
                    admission
                        .admit_tool_pipeline(
                            agent_thread,
                            lineage,
                            self.definition_sha256,
                            descendant_paths,
                        )
                        .await?
                };
                let latest = admitted.writer.load(&admitted.thread_id).await?;
                Ok::<_, adk_rust::graph::GraphError>((admitted, latest))
            }
            .await;
            match read {
                Ok(read) => return Ok(Ok(read)),
                Err(error) if super::graph::fanout_control::is_lease_lost(&error) => {
                    return Err(self.abort_for_lease_lost().await);
                }
                Err(error)
                    if super::graph::tool_pipeline_threads::is_tool_pipeline_limit(&error) =>
                {
                    tracing::warn!(
                        event = "nested_pipeline_thread_limit",
                        function_call_id = %ctx.function_call_id(),
                        "a fan-out member reached its nested pipeline call bound"
                    );
                    return Ok(Err(tool_thread_limit_result(&self.name, &error)));
                }
                Err(error)
                    if is_transient_checkpoint_error(&error)
                        && attempt < DURABLE_DEPENDENCY_ATTEMPTS =>
                {
                    tokio::time::sleep(std::time::Duration::from_millis(250 * u64::from(attempt)))
                        .await;
                }
                Err(error) if is_transient_checkpoint_error(&error) => {
                    tracing::warn!(
                        event = "nested_pipeline_thread_unavailable",
                        function_call_id = %ctx.function_call_id(),
                        attempts = attempt,
                        "the nested pipeline thread's store is unavailable; answered retryable"
                    );
                    return Err(tool_thread_unavailable());
                }
                Err(error) => {
                    // Absent or denied: never retried, never widened.
                    tracing::warn!(
                        event = "nested_pipeline_thread_refused",
                        function_call_id = %ctx.function_call_id(),
                        error_code = %error_code(&error),
                        "the nested pipeline thread was not admitted"
                    );
                    return Err(child_execution_error());
                }
            }
        }
    }

    /// 5d-3 / 5e-4 / W7: if the saved pipeline tool contains HTTP Request, DB,
    /// or Code nodes, bind a Main-registered `agent_native` saved-child scope
    /// chained to the member's parent scope (when present). Missing registrar or
    /// owner leaves `saved_child_scope_provider` as `None` so HTTP/DB/Code fail
    /// closed at compile/attempt time.
    fn bind_durable_http_scope(
        &self,
        runtimes: PipelineNodeRuntimes,
        invocation_id: &str,
        agent_thread: &str,
        child_thread: &str,
        lineage: &PipelineToolCallLineage,
        parent_scope: Option<
            Arc<dyn super::pipeline::saved_child_scope_provider::SavedChildScopeProvider>,
        >,
    ) -> PipelineNodeRuntimes {
        if !self.has_scoped_action_nodes_in_scope() {
            return runtimes;
        }
        let (Some(registrar), Some(child_owner)) = (
            runtimes.saved_child_registrar(),
            runtimes.saved_http_owner(),
        ) else {
            return runtimes;
        };
        let (batch, ordinal, call, tool, args_digest) = lineage.identity_fields();
        let Ok(ordinal_u32) = u32::try_from(ordinal) else {
            return runtimes;
        };
        let purposes = child_owner.requested_purposes();
        let provider = if let Some(binding) = &self.orchestrator_launch {
            if child_owner.frozen_definition_sha256
                != crate::sandbox::code_recovery::hex(&binding.definition_sha256)
            {
                return runtimes;
            }
            let Ok(provider) =
                super::pipeline::saved_child_scope_provider::RegisteredSavedChildScopeProvider::for_orchestrator_launch(
                    registrar,
                    None,
                    &super::pipeline::saved_child_scope_provider::OrchestratorLaunchScopeParams {
                        parent_thread_id: &self.conversation_thread_id,
                        launch_id: &binding.launch_id,
                        launch_digest_sha256: &binding.launch_digest_sha256,
                        original_invocation_id: invocation_id,
                        original_batch_event_id: batch,
                        ordinal: ordinal_u32,
                        original_call_id: call,
                        arguments_sha256: args_digest,
                        use_durable_thread: binding.application_id.is_some()
                            && binding.version_id.is_some(),
                    },
                    &child_owner,
                    purposes,
                )
            else {
                return runtimes;
            };
            provider
        } else {
            // Chain `parent_scope` when a launched Saved Agent calls a Saved
            // Pipeline tool so Main verifies the edge against the launched
            // Agent's `orchestrator_launch` receipt rather than the ad-hoc root.
            let orch_parent = super::application_tools::current_orchestrator_launch_scope();
            let (effective_parent, effective_agent_thread) = match (parent_scope, orch_parent) {
                (Some(parent), _) => (Some(parent), agent_thread.to_owned()),
                (None, Some(orch))
                    if orch.agent_thread == agent_thread
                        || orch.agent_thread.rsplit_once("/orch-v1:").is_some_and(
                            |(parent, suffix)| {
                                parent == agent_thread
                                    && suffix.len() == 64
                                    && suffix
                                        .bytes()
                                        .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
                            },
                        ) =>
                {
                    (orch.parent_scope, orch.agent_thread)
                }
                (None, Some(_)) => {
                    return runtimes;
                }
                (None, None) => (None, agent_thread.to_owned()),
            };
            let Ok(provider) =
                super::pipeline::saved_child_scope_provider::RegisteredSavedChildScopeProvider::for_saved_tool_pipeline(
                    registrar,
                    effective_parent,
                    "agent_native",
                    &effective_agent_thread,
                    child_thread,
                    tool,
                    invocation_id,
                    batch,
                    ordinal_u32,
                    call,
                    tool,
                    args_digest,
                    &child_owner,
                    purposes,
                )
            else {
                return runtimes;
            };
            provider
        };
        runtimes.with_saved_child_scope_provider(Arc::new(provider))
    }

    /// Validate a durable `/pt1:` continuation strictly against authoritative
    /// PostgreSQL checkpoints (never trusting serialized pending blobs over
    /// stored checkpoint IDs or frontiers).
    async fn load_descendant_checkpoint(
        &self,
        checkpointer: &dyn Checkpointer,
        thread_id: &str,
    ) -> adk_rust::Result<Checkpoint> {
        match checkpointer.load(thread_id).await {
            Ok(Some(row)) => Ok(row),
            Ok(None) => Err(tool_input_error()),
            Err(error) if super::graph::fanout_control::is_lease_lost(&error) => {
                Err(self.abort_for_lease_lost().await)
            }
            Err(_) => Err(child_execution_error()),
        }
    }

    async fn prepare_durable_resume(
        &self,
        resume: super::application_tools::ChildApplicationResume,
        arguments: &Value,
        thread_id: &str,
        latest: Option<&Checkpoint>,
        checkpointer: &dyn Checkpointer,
        lineage: &PipelineToolCallLineage,
    ) -> adk_rust::Result<PipelineResume> {
        let prepared = resume.into_pipeline_with_static(
            &self.name,
            arguments,
            &self.definition,
            &self.runtimes,
            thread_id,
        )?;
        let stored = latest.ok_or_else(tool_input_error)?;
        if prepared.checkpoint.thread_id != thread_id
            || stored.thread_id != thread_id
            || prepared.checkpoint.checkpoint.checkpoint_id != stored.checkpoint_id
            || prepared.checkpoint.checkpoint.pending_nodes != stored.pending_nodes
        {
            return Err(tool_input_error());
        }
        let actual_catalog = self.runtimes.checkpoint_catalog();
        match (&prepared.checkpoint.catalog, actual_catalog) {
            (Some(recorded), Some(actual)) if recorded == actual => {}
            (None, Some(actual)) if !actual.descendants.is_empty() => {
                return Err(tool_input_error());
            }
            (None, _) => {}
            _ => return Err(tool_input_error()),
        }
        for descendant in &prepared.checkpoint.descendant_checkpoints {
            let stored_desc = self
                .load_descendant_checkpoint(checkpointer, &descendant.thread_id)
                .await?;
            if stored_desc.checkpoint_id != descendant.checkpoint_id
                || stored_desc.pending_nodes != descendant.pending_nodes
            {
                return Err(tool_input_error());
            }
        }
        if !prepared.scopes.is_empty() {
            let registry = self
                .runtimes
                .application_scopes()
                .ok_or_else(tool_input_error)?;
            let catalog = self
                .runtimes
                .checkpoint_catalog()
                .ok_or_else(tool_input_error)?;
            registry
                .validate_catalog(&self.definition, catalog)
                .map_err(|_| tool_input_error())?;
            let mut proved = Vec::with_capacity(prepared.scopes.len());
            for scope in prepared.scopes {
                let proof = registry
                    .validate_continuation(thread_id, checkpointer, &scope.route, &scope.events)
                    .await
                    .map_err(|_| tool_input_error())?;
                proved.push((proof, scope.decisions));
            }
            for (proof, decisions) in proved {
                proof
                    .install(decisions)
                    .await
                    .map_err(|_| tool_input_error())?;
            }
        }
        if !prepared.static_scopes.is_empty() {
            let registry = self
                .runtimes
                .application_scopes()
                .ok_or_else(tool_input_error)?;
            let catalog = self
                .runtimes
                .checkpoint_catalog()
                .ok_or_else(tool_input_error)?;
            registry
                .validate_catalog(&self.definition, catalog)
                .map_err(|_| tool_input_error())?;
            let mut proved = Vec::with_capacity(prepared.static_scopes.len());
            for scope in prepared.static_scopes {
                let proof = registry
                    .validate_saved_tool_continuation(
                        thread_id,
                        checkpointer,
                        &scope.route,
                        &scope.events,
                        lineage,
                    )
                    .await
                    .map_err(|_| tool_input_error())?;
                proved.push((proof, scope.decisions));
            }
            for (proof, decisions) in proved {
                proof
                    .install_static(decisions)
                    .await
                    .map_err(|_| tool_input_error())?;
            }
        }
        Ok(PipelineResume::from_state(prepared.checkpoint.resume_state))
    }

    /// FU-291 D-3/D-4 / D2a: one call by a fan-out member's Agent, on the
    /// nested thread family the member admits for the captured call lineage,
    /// durable before the nested graph's first effect. Supports Postgres-
    /// authoritative pause/resume across `Agent`, static, `Printer`, and
    /// composed sub-pipeline nodes. A completed thread answers its stored
    /// result and is never re-entered or written (C3).
    #[allow(
        clippy::too_many_lines,
        reason = "Keep durable lineage check, definition digest proof, Postgres resume validation, scope binding, and child drain together."
    )]
    async fn invoke_durable(
        &self,
        ctx: Arc<dyn ToolContext>,
        arguments: Value,
        target: DurableInvokeTarget,
    ) -> adk_rust::Result<Value> {
        let DurableInvokeTarget {
            admission,
            agent_thread,
            parent_scope,
            orch_child_thread,
            parallel_binding,
            enclosing_depth,
        } = target;
        let task = if self.orchestrator_launch.is_some() {
            super::application_tools::orchestrator_launch_task(&arguments)
                .map_err(|_| tool_input_error())?
        } else {
            application_task(&arguments)
                .map_err(|_| tool_input_error())?
                .to_owned()
        };
        if Self::durable_unsupported() {
            return Err(child_execution_error());
        }
        let lineage = self
            .resume
            .as_ref()
            .ok_or_else(child_execution_error)?
            .pipeline_call_lineage(
                ctx.invocation_id(),
                ctx.function_call_id(),
                &self.name,
                &arguments,
            )
            .await
            .map_err(|_| child_execution_error())?;
        // FU-338 N5: without Main's digest the call can never be proven, so it
        // is refused before its admission: no ledger slot, no writer.
        if self.definition_sha256.is_none() {
            let code = elitea_faults::codes::PIPELINE_RECOVERY_TOOL_PIPELINE_DEFINITION_UNPROVEN;
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = code,
                event = "nested_pipeline_definition_refused",
                function_call_id = %ctx.function_call_id()
            );
            return Ok(tool_definition_refusal_result(&self.name, code));
        }
        let mut descendant_set: BTreeSet<String> = self
            .runtimes
            .checkpoint_catalog()
            .map(|catalog| catalog.descendants.keys().cloned().collect())
            .unwrap_or_default();
        // `checkpoint_catalog` omits `None`-revision inline LLM fan-out
        // branches, so include them explicitly for `/pt1:` fan-out admission.
        descendant_set.extend(self.definition.parallel_llm_branch_ids().map(str::to_owned));
        if let Some(definitions) = self.runtimes.composition_definitions() {
            for (path, definition) in definitions {
                for llm_id in definition.parallel_llm_branch_ids() {
                    descendant_set.insert(format!("{path}/{llm_id}"));
                }
            }
        }
        let descendant_paths: Vec<String> = descendant_set.into_iter().collect();
        let (admitted, latest) = match self
            .admit_durable(
                ctx.as_ref(),
                admission.as_ref(),
                &agent_thread,
                &lineage,
                orch_child_thread.as_deref(),
                &descendant_paths,
            )
            .await?
        {
            Ok(admitted) => admitted,
            Err(refused) => return Ok(refused),
        };
        tracing::Span::current().record("resumed", latest.is_some());
        // FU-338: verify the stamped definition digest before any resume or
        // stored result projection.
        if let Some(code) = definition_refusal(admitted.definition_sha256, self.definition_sha256) {
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = code,
                event = "nested_pipeline_definition_refused",
                function_call_id = %ctx.function_call_id(),
                resumed = latest.is_some()
            );
            return Ok(tool_definition_refusal_result(&self.name, code));
        }
        let resume = match &self.resume {
            Some(coordinator) => {
                coordinator
                    .take(ctx.invocation_id(), ctx.function_call_id())
                    .await?
            }
            None => None,
        };
        if let Some(resume) = &resume
            && let Some(result) = resume
                .retained_result(
                    ctx.as_ref(),
                    &self.name,
                    &arguments,
                    super::application_tools::routed_sender(self.event_sender.as_ref()).as_ref(),
                )
                .await?
        {
            return Ok(result);
        }
        let (wake_thread, resume) = match resume {
            Some(resume) if resume.is_fanout_wake() => (
                Some(resume.into_fanout_wake_thread(&self.name, &arguments)?),
                None,
            ),
            other => (None, other),
        };
        if let Some(expected_thread) = &wake_thread {
            if admitted.thread_id != *expected_thread {
                return Err(child_execution_error());
            }
            let Some(row) = latest.as_ref() else {
                return Err(child_execution_error());
            };
            if row.pending_nodes.is_empty() {
                if is_terminal_static_after_pause(&self.definition, row) {
                    return Err(child_execution_error());
                }
                let text = self.definition.completed_text(&row.state);
                return Ok(json!({
                    "response": if text.is_empty() { "No response from pipeline".to_owned() } else { text }
                }));
            }
        }
        if resume.is_none()
            && let Some(finished) = latest.as_ref().filter(|row| row.pending_nodes.is_empty())
        {
            // Do not misclassify a terminal static-after / Printer pause whose
            // checkpoint carries `pending_nodes: []` as a completed run.
            if is_terminal_static_after_pause(&self.definition, finished) {
                return Err(child_execution_error());
            }
            // C3: receipt before repeat.
            let text = self.definition.completed_text(&finished.state);
            return Ok(json!({
                "response": if text.is_empty() { "No response from pipeline".to_owned() } else { text }
            }));
        }
        let checkpointer: Arc<dyn Checkpointer> = admitted.writer.clone();
        let pipeline_resume = match resume {
            Some(resume) => Some(
                self.prepare_durable_resume(
                    resume,
                    &arguments,
                    &admitted.thread_id,
                    latest.as_ref(),
                    checkpointer.as_ref(),
                    &lineage,
                )
                .await?,
            ),
            None => None,
        };
        let visit = super::graph::tool_pipeline_threads::tool_pipeline_visit(&admitted.thread_id);
        let mut runtimes = self.bind_durable_http_scope(
            self.runtimes
                .clone()
                .with_tool_journals(admitted.writer.clone(), visit)
                .with_tool_pipelines(Arc::clone(&admission))
                .with_member_llm_recovery(),
            ctx.invocation_id(),
            &admitted.agent_thread,
            &admitted.thread_id,
            &lineage,
            parent_scope,
        );
        if let (Some(binding), Some(authority)) = (
            parallel_binding.as_ref(),
            admitted.parallel_authority.clone(),
        ) {
            let bound = match enclosing_depth {
                Some(depth) => binding.for_tool_pipeline_at_depth(authority, depth),
                None => binding.for_tool_pipeline(authority),
            };
            runtimes = runtimes.with_parallel(bound);
        } else if self.has_fanout_in_closure() {
            return Err(adk_rust::AdkError::new(
                adk_rust::ErrorComponent::Tool,
                adk_rust::ErrorCategory::Unavailable,
                "graph.fanout.decisions_unavailable",
                "the fan-out decision ledger is unavailable",
            ));
        }
        let root_agent = self
            .definition
            .compile_agent_with_runtime(
                &self.name,
                Arc::clone(&checkpointer),
                pipeline_resume,
                &runtimes,
            )
            .map_err(|_| child_execution_error())?;
        let catalog = if self.binds_printer_pauses(&admitted.thread_id) {
            self.definition.saved_tool_static_pause_catalog()
        } else {
            self.definition.static_pause_catalog()
        };
        let agent: Arc<dyn Agent> =
            Arc::new(root_agent.with_static_interrupts(Arc::clone(&checkpointer), catalog));
        let invocation_id = format!("pipeline-child:{}", ctx.function_call_id());
        let child_context = Arc::new(ApplicationToolInvocationContext::for_pipeline(
            Arc::clone(&ctx),
            Arc::clone(&agent),
            Content::new("user").with_text(&task),
            invocation_id.clone(),
            admitted.thread_id.clone(),
        ));
        let branch = child_context.branch().to_owned();
        let durable = DurableToolCall {
            receipt: if orch_child_thread.is_some() {
                None
            } else {
                Some(
                    super::graph::tool_pipeline_threads::durable_tool_receipt_with_descendants(
                        &admitted.agent_thread,
                        &lineage,
                        &descendant_paths,
                    )
                    .map_err(|_| child_execution_error())?,
                )
            },
            tool_threads: admission.tool_threads(),
        };
        let outcome = self
            .drain_child(
                ctx.as_ref(),
                agent,
                child_context,
                ChildIdentity {
                    invocation_id: &invocation_id,
                    branch: &branch,
                    thread_id: &admitted.thread_id,
                    durable: Some(&durable),
                },
                checkpointer.as_ref(),
                &arguments,
            )
            .await?;
        let result = match outcome {
            DrainChildOutcome::Completed(value) => {
                if self.definition.has_static_after() {
                    self.mark_durable_completed(&admitted.thread_id, checkpointer.as_ref())
                        .await?;
                }
                value
            }
            DrainChildOutcome::Interrupted(value) => value,
        };
        Ok(result)
    }

    async fn mark_durable_completed(
        &self,
        thread_id: &str,
        checkpointer: &dyn Checkpointer,
    ) -> adk_rust::Result<()> {
        let Some(row) = (match checkpointer.load(thread_id).await {
            Ok(row) => row,
            Err(error) if super::graph::fanout_control::is_lease_lost(&error) => {
                return Err(self.abort_for_lease_lost().await);
            }
            Err(_) => return Err(child_execution_error()),
        }) else {
            return Ok(());
        };
        if !row.pending_nodes.is_empty()
            || row
                .metadata
                .get(DURABLE_COMPLETED_METADATA_KEY)
                .and_then(Value::as_bool)
                == Some(true)
        {
            return Ok(());
        }
        let next_step = row.step.checked_add(1).ok_or_else(child_execution_error)?;
        let mut completed = Checkpoint::new(thread_id, row.state, next_step, Vec::new());
        completed.attempts = row.attempts;
        completed.child_ledger = row.child_ledger;
        completed.cleared_interrupt = row.cleared_interrupt;
        completed.metadata = row.metadata;
        completed
            .metadata
            .insert(DURABLE_COMPLETED_METADATA_KEY.to_owned(), Value::Bool(true));
        if let Err(error) = checkpointer.save(&completed).await {
            if super::graph::fanout_control::is_lease_lost(&error) {
                return Err(self.abort_for_lease_lost().await);
            }
            return Err(child_execution_error());
        }
        Ok(())
    }

    #[allow(clippy::too_many_lines)] // Keep exact family, lineage, hydration, and coordinator checks before graph effects.
    async fn invoke_child(
        &self,
        ctx: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        if let Some(member) = super::application_tools::current_member_tool_pipelines() {
            // Review 3: inside a fan-out member a pipeline call is durable or
            // refused; it never falls back to the in-memory run.
            let Some(admission) = member.admission else {
                tracing::warn!(
                    event = "nested_pipeline_thread_unbound",
                    function_call_id = %ctx.function_call_id(),
                    "a fan-out member's pipeline call has no nested thread admission"
                );
                return Err(tool_thread_unbound());
            };
            return self
                .invoke_durable(
                    ctx,
                    arguments,
                    DurableInvokeTarget {
                        admission,
                        agent_thread: member.agent_thread,
                        parent_scope: member.parent_scope,
                        orch_child_thread: None,
                        parallel_binding: member.parallel_binding,
                        enclosing_depth: None,
                    },
                )
                .await;
        }
        if let Some(root_binding) = self.root_tool_pipelines.as_ref()
            && self.has_fanout_in_closure()
        {
            if root_binding.parallel_binding.is_none() {
                return Err(adk_rust::AdkError::new(
                    adk_rust::ErrorComponent::Tool,
                    adk_rust::ErrorCategory::Unavailable,
                    "graph.fanout.decisions_unavailable",
                    "the fan-out decision ledger is unavailable",
                ));
            }
            if let Some(orch_binding) = self.orchestrator_launch.as_ref() {
                let enclosing_depth = resolve_durable_pipeline_enclosing_depth(
                    ctx.branch(),
                    Some(orch_binding.admitted_depth),
                    None,
                );
                return self
                    .invoke_durable(
                        ctx,
                        arguments,
                        DurableInvokeTarget {
                            admission: Arc::clone(&root_binding.admission),
                            agent_thread: self.conversation_thread_id.clone(),
                            parent_scope: None,
                            orch_child_thread: Some(orch_binding.child_thread_id.clone()),
                            parallel_binding: root_binding.parallel_binding.clone(),
                            enclosing_depth: Some(enclosing_depth),
                        },
                    )
                    .await;
            }
            if let Some(orch_scope) = super::application_tools::current_orchestrator_launch_scope()
            {
                let enclosing_depth =
                    resolve_durable_pipeline_enclosing_depth(ctx.branch(), None, Some(&orch_scope));
                return self
                    .invoke_durable(
                        ctx,
                        arguments,
                        DurableInvokeTarget {
                            admission: Arc::clone(&root_binding.admission),
                            agent_thread: orch_scope.agent_thread,
                            parent_scope: orch_scope.parent_scope,
                            orch_child_thread: None,
                            parallel_binding: root_binding.parallel_binding.clone(),
                            enclosing_depth: Some(enclosing_depth),
                        },
                    )
                    .await;
            }
            let enclosing_depth =
                resolve_durable_pipeline_enclosing_depth(ctx.branch(), None, None);
            return self
                .invoke_durable(
                    ctx,
                    arguments,
                    DurableInvokeTarget {
                        admission: Arc::clone(&root_binding.admission),
                        agent_thread: self.conversation_thread_id.clone(),
                        parent_scope: None,
                        orch_child_thread: None,
                        parallel_binding: root_binding.parallel_binding.clone(),
                        enclosing_depth: Some(enclosing_depth),
                    },
                )
                .await;
        }
        let task = if self.orchestrator_launch.is_some() {
            super::application_tools::orchestrator_launch_task(&arguments)
                .map_err(|_| tool_input_error())?
        } else {
            application_task(&arguments)
                .map_err(|_| tool_input_error())?
                .to_owned()
        };
        let thread_id = self
            .checkpoint_thread_for_call(ctx.as_ref(), &arguments)
            .await?;
        let resume = match &self.resume {
            Some(coordinator) => {
                coordinator
                    .take(ctx.invocation_id(), ctx.function_call_id())
                    .await?
            }
            None => None,
        };
        if let Some(resume) = &resume
            && let Some(result) = resume
                .retained_result(
                    ctx.as_ref(),
                    &self.name,
                    &arguments,
                    super::application_tools::routed_sender(self.event_sender.as_ref()).as_ref(),
                )
                .await?
        {
            return Ok(result);
        }
        let original_arguments = arguments.clone();
        let prepared = resume
            .map(|resume| {
                resume.into_pipeline_with_static(
                    &self.name,
                    &arguments,
                    &self.definition,
                    &self.runtimes,
                    &thread_id,
                )
            })
            .transpose()?;
        let (resume, scopes, static_scopes) = prepared.map_or_else(
            || (None, Vec::new(), Vec::new()),
            |prepared| {
                (
                    Some(prepared.checkpoint),
                    prepared.scopes,
                    prepared.static_scopes,
                )
            },
        );
        tracing::Span::current().record("resumed", resume.is_some());
        let checkpointer: Arc<dyn Checkpointer> = Arc::new(MemoryCheckpointer::new());
        let pipeline_resume = match resume {
            Some(resume) => {
                if resume.thread_id != thread_id {
                    return Err(tool_input_error());
                }
                let actual_catalog = self.runtimes.checkpoint_catalog();
                match (&resume.catalog, actual_catalog) {
                    (Some(recorded), Some(actual)) if recorded == actual => {}
                    (None, Some(actual)) if !actual.descendants.is_empty() => {
                        return Err(tool_input_error());
                    }
                    (None, _) => {}
                    _ => return Err(tool_input_error()),
                }
                for checkpoint in &resume.descendant_checkpoints {
                    checkpointer
                        .save(checkpoint)
                        .await
                        .map_err(|_| child_execution_error())?;
                }
                checkpointer
                    .save(&resume.checkpoint)
                    .await
                    .map_err(|_| child_execution_error())?;
                Some(PipelineResume::from_state(resume.resume_state))
            }
            None => None,
        };
        if !scopes.is_empty() {
            // Admission remains closed until the exact occurrence registry is produced.
            let registry = self
                .runtimes
                .application_scopes()
                .ok_or_else(tool_input_error)?;
            let catalog = self
                .runtimes
                .checkpoint_catalog()
                .ok_or_else(tool_input_error)?;
            registry
                .validate_catalog(&self.definition, catalog)
                .map_err(|_| tool_input_error())?;
            // Prove every selected scope before installing any coordinator or compiling effects.
            let mut proved = Vec::with_capacity(scopes.len());
            for scope in scopes {
                let proof = registry
                    .validate_continuation(
                        &thread_id,
                        checkpointer.as_ref(),
                        &scope.route,
                        &scope.events,
                    )
                    .await
                    .map_err(|_| tool_input_error())?;
                proved.push((proof, scope.decisions));
            }
            for (proof, decisions) in proved {
                proof
                    .install(decisions)
                    .await
                    .map_err(|_| tool_input_error())?;
            }
        }
        if !static_scopes.is_empty() {
            let registry = self
                .runtimes
                .application_scopes()
                .ok_or_else(tool_input_error)?;
            let catalog = self
                .runtimes
                .checkpoint_catalog()
                .ok_or_else(tool_input_error)?;
            registry
                .validate_catalog(&self.definition, catalog)
                .map_err(|_| tool_input_error())?;
            let mut proved = Vec::with_capacity(static_scopes.len());
            let lineage = self
                .resume
                .as_ref()
                .ok_or_else(tool_input_error)?
                .pipeline_call_lineage(
                    ctx.invocation_id(),
                    ctx.function_call_id(),
                    &self.name,
                    &original_arguments,
                )
                .await
                .map_err(|_| tool_input_error())?;
            for scope in static_scopes {
                let proof = registry
                    .validate_saved_tool_continuation(
                        &thread_id,
                        checkpointer.as_ref(),
                        &scope.route,
                        &scope.events,
                        &lineage,
                    )
                    .await
                    .map_err(|_| tool_input_error())?;
                proved.push((proof, scope.decisions));
            }
            for (proof, decisions) in proved {
                proof
                    .install_static(decisions)
                    .await
                    .map_err(|_| tool_input_error())?;
            }
        }
        // FU-358: lend a claim-fenced, call-scoped node-recovery journal so
        // effectful direct toolkit/MCP nodes inside this non-member pipeline
        // tool journal under the run's current claim and visit before dispatch.
        let mut runtimes = match &self.tool_journals {
            Some(authority) => {
                let descendants = self
                    .runtimes
                    .checkpoint_catalog()
                    .map(|catalog| catalog.descendants.keys().cloned().collect())
                    .unwrap_or_default();
                let journals = authority
                    .for_pipeline_tool_call(thread_id.clone(), descendants)
                    .map_err(|_| child_execution_error())?;
                let visit = super::graph::tool_pipeline_threads::tool_pipeline_visit(&thread_id);
                self.runtimes
                    .clone()
                    .with_pipeline_tool_journals(journals, visit)
            }
            None => self.runtimes.clone(),
        };
        // SEC-5D3-05d / W7: bind Main's `agent_native` scope provider on `/static-v1:`
        // for root Ordinary Agent pipeline tools with HTTP/DB/Code nodes; if lineage
        // or registrar is absent, `compiler.rs` fails closed.
        if self.has_scoped_action_nodes_in_scope()
            && let Some(coordinator) = &self.resume
            && let Ok(lineage) = coordinator
                .pipeline_call_lineage(
                    ctx.invocation_id(),
                    ctx.function_call_id(),
                    &self.name,
                    &original_arguments,
                )
                .await
        {
            runtimes = self.bind_durable_http_scope(
                runtimes,
                ctx.invocation_id(),
                &self.conversation_thread_id,
                &thread_id,
                &lineage,
                None,
            );
        }
        let root_agent = self
            .definition
            .compile_agent_with_runtime(
                &self.name,
                Arc::clone(&checkpointer),
                pipeline_resume,
                &runtimes,
            )
            .map_err(|_| child_execution_error())?;
        // #3424: a Printer's pause is bound as a static `after` pause here, the
        // one pause shape an ordinary parent shows as a card and resumes.
        // Beneath a pipeline root, or on a call without a lineage thread, it
        // stays unbound and is refused by name when reached.
        let catalog = if self.binds_printer_pauses(&thread_id) {
            self.definition.saved_tool_static_pause_catalog()
        } else {
            self.definition.static_pause_catalog()
        };
        let agent: Arc<dyn Agent> =
            Arc::new(root_agent.with_static_interrupts(Arc::clone(&checkpointer), catalog));
        let invocation_id = format!("pipeline-child:{}", ctx.function_call_id());
        let child_context = Arc::new(ApplicationToolInvocationContext::for_pipeline(
            Arc::clone(&ctx),
            Arc::clone(&agent),
            Content::new("user").with_text(&task),
            invocation_id.clone(),
            thread_id.clone(),
        ));
        let branch = child_context.branch().to_owned();
        self.drain_child(
            ctx.as_ref(),
            agent,
            child_context,
            ChildIdentity {
                invocation_id: &invocation_id,
                branch: &branch,
                thread_id: &thread_id,
                durable: None,
            },
            checkpointer.as_ref(),
            &original_arguments,
        )
        .await
        .map(DrainChildOutcome::into_value)
    }

    async fn drain_child(
        &self,
        ctx: &dyn ToolContext,
        agent: Arc<dyn Agent>,
        child_context: Arc<ApplicationToolInvocationContext>,
        child: ChildIdentity<'_>,
        checkpointer: &dyn Checkpointer,
        arguments: &Value,
    ) -> adk_rust::Result<DrainChildOutcome> {
        let ChildIdentity {
            invocation_id,
            branch,
            thread_id,
            durable,
        } = child;
        let mut node_events = self
            .node_events
            .drain(invocation_id, &self.name, branch)
            .await?;
        // #990 review 5: anything still queued belongs to an EARLIER call of
        // this same tool that returned on a pause. Forwarding it now would
        // stamp it with THIS call's identity, so it is dropped with a warning
        // rather than misattributed. The pause path below drains what it owns
        // before it returns, so this is a guard and not the normal path.
        let mut stale = 0_usize;
        while node_events.try_recv().is_some() {
            stale += 1;
        }
        if stale > 0 {
            tracing::warn!(
                tool_name = %self.name,
                dropped = stale,
                "discarded node events left over from an earlier call of this pipeline tool"
            );
        }
        // Driven on its own task: forwarding a node event must never leave the
        // child parked mid-append holding the root session writer.
        let mut stream =
            crate::agents::driven::DrivenEventStream::new(agent.run(child_context).await?);
        // Every exit, `?` and pause included, stops the child before the
        // node-event drain guard is released: nothing it owns may keep
        // sending into a channel a later call of this tool will read.
        let outcome = Box::pin(super::application_tools::without_orchestrator_launch_scope(
            async {
            let mut node_events_open = true;
            let mut result_text = None;
            loop {
                let mut event = tokio::select! {
                    biased;
                    signal = node_events.recv(), if node_events_open => {
                        if let Some(event) = signal {
                            self.forward(ctx, thread_id, durable, arguments, event?).await?;
                        } else {
                            node_events_open = false;
                        }
                        continue;
                    }
                    next = stream.next() => {
                        // The graph may wrap an error after queuing its typed cause.
                        // Drain that cause before returning the generic graph error.
                        while let Some(queued) = node_events.try_recv() {
                            self.forward(ctx, thread_id, durable, arguments, queued?).await?;
                        }
                        let Some(next) = next else { break };
                        next?
                    }
                };
                // The child's own tier, NOT empty: an empty branch is visible to
                // every branch, so the parent would re-read the child's events as
                // its own on the next turn (#990 review 1).
                branch.clone_into(&mut event.branch);
                if event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY) {
                    // #990 review 5: the node events this child already emitted
                    // belong to THIS call and are its visible progress; draining
                    // them before the pause returns is what keeps them from being
                    // dropped or replayed under a later call's identity.
                    while let Some(queued) = node_events.try_recv() {
                        self.forward(ctx, thread_id, durable, arguments, queued?)
                            .await?;
                    }
                    return self
                        .pause_naming_printer(
                            ctx,
                            thread_id,
                            durable,
                            event,
                            checkpointer,
                            arguments,
                        )
                        .await
                        .map(DrainChildOutcome::Interrupted);
                }
                if event
                    .provider_metadata
                    .contains_key(PIPELINE_COMPLETED_METADATA_KEY)
                {
                    // Suppressed, not forwarded: the pipeline's terminal marker is
                    // this TOOL's return value, and re-emitting it as a descendant
                    // model answer would put the child's text in the transcript
                    // twice — once as the tool's own result and once as a message
                    // the parent never wrote.
                    result_text = event_text(&event);
                    continue;
                }
                self.forward(ctx, thread_id, durable, arguments, event)
                    .await?;
            }
            while let Some(event) = node_events.try_recv() {
                self.forward(ctx, thread_id, durable, arguments, event?)
                    .await?;
            }
            Ok(DrainChildOutcome::Completed(json!({
                "response": result_text.unwrap_or_else(|| "No response from pipeline".to_owned())
            })))
        }))
        .await;
        stream.cancel().await;
        let outcome = outcome.map_err(preserve_writer_not_current);
        if let Err(error) = &outcome
            && error.code == super::graph::fanout_control::WRITER_NOT_CURRENT_CODE
        {
            return Err(self.abort_for_lease_lost().await);
        }
        outcome
    }

    /// Test entry to the child drain with an injected child agent.
    #[cfg(test)]
    pub(crate) fn definition_has_static_after_for_test(&self) -> bool {
        self.definition.has_static_after()
    }

    #[cfg(test)]
    #[allow(clippy::too_many_arguments)] // Mirrors drain_child's identity inputs.
    pub(super) async fn drain_child_for_test(
        &self,
        ctx: &dyn ToolContext,
        agent: Arc<dyn Agent>,
        child_context: Arc<ApplicationToolInvocationContext>,
        invocation_id: &str,
        thread_id: &str,
        checkpointer: &dyn Checkpointer,
        arguments: &Value,
    ) -> adk_rust::Result<Value> {
        let branch = child_context.branch().to_owned();
        self.drain_child(
            ctx,
            agent,
            child_context,
            ChildIdentity {
                invocation_id,
                branch: &branch,
                thread_id,
                durable: None,
            },
            checkpointer,
            arguments,
        )
        .await
        .map(DrainChildOutcome::into_value)
    }

    /// [`Self::pause`], except that a Printer pause that could not become a
    /// card ends as a tool error naming the Printer, never the generic
    /// failure (#3424).
    async fn pause_naming_printer(
        &self,
        ctx: &dyn ToolContext,
        thread_id: &str,
        durable: Option<&DurableToolCall>,
        event: Event,
        checkpointer: &dyn Checkpointer,
        arguments: &Value,
    ) -> adk_rust::Result<Value> {
        let Some(node) = self.root_printer_pause_node(&event) else {
            return self
                .pause(ctx, thread_id, durable, event, checkpointer, arguments)
                .await;
        };
        if self.under_graph_root {
            return Ok(self.printer_pause_unsupported(&node, PrinterPauseRefusal::GraphRoot));
        }
        // A Printer pause without its static binding can never become a card:
        // refused by name, not retryable.
        if !event
            .provider_metadata
            .contains_key(super::graph::static_pause::STATIC_PAUSE_METADATA_KEY)
        {
            return Ok(self.printer_pause_unsupported(&node, PrinterPauseRefusal::Unbound));
        }
        // Any other failure (the checkpoint store, the call's lineage) keeps
        // its retryable category and is named after the Printer.
        self.pause(ctx, thread_id, durable, event, checkpointer, arguments)
            .await
            .map_err(|error| {
                if error.code == child_execution_error().code {
                    adk_rust::AdkError::new(
                        error.component,
                        error.category,
                        error.code,
                        format!(
                            "the pipeline '{}' could not pause at its Printer node '{node}' for the user's reply",
                            self.name
                        ),
                    )
                } else {
                    error
                }
            })
    }

    /// Surface one child HITL pause, or refuse it.
    ///
    /// The refusal arm is the whole reason the bound is checked HERE, before
    /// anything is forwarded: a card whose pending state could not be carried
    /// is a card nothing could ever answer, so the child's call ends as a tool
    /// ERROR the parent model reads and reports instead of a prompt that
    /// strands the conversation.
    #[allow(clippy::too_many_lines)] // Keep exact family, lineage, hydration, and coordinator checks before graph effects.
    async fn pause(
        &self,
        ctx: &dyn ToolContext,
        thread_id: &str,
        durable: Option<&DurableToolCall>,
        mut event: Event,
        checkpointer: &dyn Checkpointer,
        arguments: &Value,
    ) -> adk_rust::Result<Value> {
        let payload =
            GraphInterruptPayload::from_event(&event).ok_or_else(child_execution_error)?;
        if payload.thread_id != thread_id {
            return Err(child_execution_error());
        }
        let mut terminal = payload.data.as_ref();
        while terminal.is_some_and(|data| data.get("subgraph").is_some()) {
            terminal = terminal.and_then(|data| data.get("data"));
        }
        if terminal.is_some_and(|data| {
            data.get("guardrail_type").and_then(Value::as_str)
                == Some(super::graph::static_pause::PRINTER_CHILD_GUARDRAIL_TYPE)
        }) {
            // #3424: a Printer of a pipeline this pipeline runs paused. Its
            // card and resume exist for a pipeline parent only; this call ends
            // as a tool error that names the Printer, never a generic failure.
            let node = terminal
                .and_then(|data| data.get("metadata"))
                .and_then(|metadata| metadata.get("node_name"))
                .and_then(Value::as_str)
                .unwrap_or("printer")
                .to_owned();
            return Ok(self.printer_pause_unsupported(&node, PrinterPauseRefusal::NestedPipeline));
        }
        // Wave C: a durable `/pt1:` tool pipeline paused at an inner fan-out
        // occurrence propagates its inner cards without re-emitting frames or
        // embedding `PIPELINE_TOOL_PENDING_METADATA_KEY` (checkpoints are
        // durable in Postgres). Non-durable roots remain refused until PR 6b.
        if durable.is_some()
            && let Some(data) = terminal.filter(|data| {
                data.get("schema").and_then(Value::as_str)
                    == Some(super::graph::FANOUT_PARKED_SCHEMA)
            })
        {
            let pending = data
                .get("pending")
                .and_then(Value::as_array)
                .filter(|items| {
                    !items.is_empty()
                        && items.len()
                            <= elitea_agent_runtime::graph::fanout_budget::MAX_OPEN_INTERRUPTS
                })
                .ok_or_else(child_execution_error)?;
            let decision_revision_seen = data
                .get("decision_revision_seen")
                .and_then(Value::as_u64)
                .ok_or_else(child_execution_error)?;
            let mut interrupt_ids = BTreeSet::new();
            let mut fanout_cards = Vec::with_capacity(pending.len());
            for entry in pending {
                let interrupt_key = entry
                    .get("interrupt_key")
                    .and_then(Value::as_str)
                    .filter(|value| !value.is_empty())
                    .ok_or_else(child_execution_error)?;
                let interrupt_id = entry
                    .get("interrupt_id")
                    .and_then(Value::as_str)
                    .filter(|value| !value.is_empty())
                    .ok_or_else(child_execution_error)?;
                if !interrupt_ids.insert(interrupt_id.to_owned()) {
                    return Err(child_execution_error());
                }
                fanout_cards.push(json!({
                    "schema": super::graph::FANOUT_PARKED_SCHEMA,
                    "interrupt_key": interrupt_key,
                    "interrupt_id": interrupt_id,
                    "decision_revision_seen": decision_revision_seen,
                    "container_invocation_id": ctx.invocation_id(),
                    "parent_call_id": ctx.function_call_id(),
                    "branch": super::application_tools::nested_application_branch(ctx.branch()),
                    "thread_id": thread_id,
                }));
            }
            return nested_interrupt_result_with_cards(&interrupt_ids, &fanout_cards);
        }
        let static_pause = event
            .provider_metadata
            .contains_key(super::graph::static_pause::STATIC_PAUSE_METADATA_KEY)
            || terminal.is_some_and(|data| {
                data.get("guardrail_type").and_then(Value::as_str) == Some("pipeline_static")
            });
        let checkpoint = checkpointer
            .load_by_id(&payload.checkpoint_id)
            .await
            .map_err(|_| child_execution_error())?
            .ok_or_else(child_execution_error)?;
        if checkpoint.thread_id != thread_id
            || checkpoint.checkpoint_id != payload.checkpoint_id
            || (!static_pause && checkpoint.pending_nodes.len() != 1)
        {
            return Err(child_execution_error());
        }
        let node_name = if static_pause {
            payload
                .node
                .as_ref()
                .or_else(|| checkpoint.pending_nodes.first())
                .cloned()
                .ok_or_else(child_execution_error)?
        } else {
            checkpoint.pending_nodes[0].clone()
        };
        // #3424: a Printer's pause is bound as a static `after` pause on the
        // Printer node; the family carries the Printer's own text, proved
        // against the paused checkpoint and the Printer's frozen metadata.
        let printer_output = if static_pause && payload.kind == "after" && terminal.is_none() {
            self.definition
                .printer_pause_catalog()
                .get(&node_name)
                .map(|metadata| {
                    elitea_agent_runtime::graph::printer::validate_printer_checkpoint(
                        &checkpoint,
                        metadata,
                    )
                    .map(str::to_owned)
                    .map_err(|_| child_execution_error())
                })
                .transpose()?
        } else {
            None
        };
        // #990 review 3: this parent resumes the child's own `hitl` node and,
        // under the discovery floor, the approval of one call. Admission
        // refuses a child that could raise any other kind (a clarifying
        // question, an MCP authorization challenge, and a sensitive-tool
        // approval without the floor), so reaching this arm with one means the
        // admission and the runtime disagree — fail closed and say which kind
        // arrived rather than show an unanswerable card.
        // Bound against the event AS THE BROWSER WILL SEE IT: the projector
        // clears the child's branch before the descendant projector reads a
        // graph interrupt, and `validate_graph_interrupt_event` admits only an
        // empty or root branch — so the identity is computed on that same
        // shape while the PERSISTED event keeps the branch that hides it from
        // the parent's next turn (#990 review 1).
        let mut projected = event.clone();
        projected.branch.clear();
        let mut terminal = payload.data.as_ref();
        while let Some(data) = terminal {
            if data.get("subgraph").is_some() {
                terminal = data.get("data");
            } else {
                break;
            }
        }
        let application_pause = terminal.is_some_and(|data| {
            data.get("guardrail_type").and_then(Value::as_str) == Some("application_sensitive_tool")
        });
        let binding = if application_pause || static_pause {
            None
        } else {
            let Some(binding) = ChildPauseBinding::of(&projected, &self.name, thread_id) else {
                let kind = terminal
                    .and_then(|data| data.get("guardrail_type"))
                    .and_then(Value::as_str)
                    .unwrap_or(payload.kind.as_str())
                    .to_owned();
                tracing::error!(
                    tool_name = %self.name,
                    pause_kind = %kind,
                    "a pipeline child raised a pause this parent cannot resume"
                );
                return Err(child_execution_error());
            };
            Some(binding)
        };
        let lineage = if application_pause || static_pause {
            Some(
                self.resume
                    .as_ref()
                    .ok_or_else(child_execution_error)?
                    .pipeline_call_lineage(
                        ctx.invocation_id(),
                        ctx.function_call_id(),
                        &self.name,
                        arguments,
                    )
                    .await
                    .map_err(|_| child_execution_error())?,
            )
        } else {
            None
        };
        let pending = if let Some(catalog) = self.runtimes.checkpoint_catalog() {
            let mut descendant_checkpoints = Vec::new();
            for path in catalog.descendants.keys() {
                let child_thread = format!("{thread_id}/{path}");
                if let Some(child) = checkpointer
                    .load(&child_thread)
                    .await
                    .map_err(|_| child_execution_error())?
                {
                    if child.thread_id != child_thread {
                        return Err(child_execution_error());
                    }
                    descendant_checkpoints.push(child);
                }
            }
            PipelinePendingEnvelope::Family(PipelineToolPendingFamily {
                schema_revision: if application_pause || static_pause {
                    PIPELINE_TOOL_TYPED_FAMILY_SCHEMA
                } else {
                    PIPELINE_TOOL_FAMILY_SCHEMA
                }
                .to_owned(),
                pause_kind: if application_pause {
                    Some(PipelineToolPauseKind::Application)
                } else if static_pause {
                    Some(PipelineToolPauseKind::Static)
                } else {
                    None
                },
                thread_id: thread_id.to_owned(),
                checkpoint_id: payload.checkpoint_id.clone(),
                node_name,
                checkpoint,
                catalog: catalog.clone(),
                descendant_checkpoints,
                call_lineage: lineage,
                printer_output,
            })
        } else {
            if static_pause || application_pause {
                return Err(child_execution_error());
            }
            PipelinePendingEnvelope::Legacy(PipelineToolPending {
                schema_revision: PIPELINE_TOOL_PENDING_SCHEMA.to_owned(),
                thread_id: thread_id.to_owned(),
                checkpoint_id: payload.checkpoint_id.clone(),
                node_name,
                checkpoint,
            })
        };
        pending.validate().map_err(|_| child_execution_error())?;
        let interrupt_ids = if static_pause {
            let graph =
                super::events::pipeline_static_event_binding(&projected, &self.name, thread_id)
                    .map_err(|_| child_execution_error())?;
            let proof = graph
                .public_proof(&projected)
                .map_err(|_| child_execution_error())?;
            let id = proof
                .get("pause_id")
                .and_then(Value::as_str)
                .ok_or_else(child_execution_error)?;
            // The same frozen catalogs/IDs are revalidated by the typed receiver before hydration.
            BTreeSet::from([id.to_owned()])
        } else if application_pause {
            boundary::application_family_interrupt_ids(&pending, &payload)
                .map_err(|_| child_execution_error())?
        } else {
            let binding = binding.as_ref().ok_or_else(child_execution_error)?;
            for (index, nested) in binding.nested_checkpoints().iter().enumerate() {
                let child = pending
                    .checkpoint(nested.thread_id())
                    .ok_or_else(child_execution_error)?;
                let next = binding
                    .nested_checkpoints()
                    .get(index + 1)
                    .map_or(binding.node_name(), |entry| entry.node_name());
                if child.checkpoint_id != nested.checkpoint_id()
                    || child.pending_nodes.as_slice() != [next]
                {
                    return Err(child_execution_error());
                }
            }
            BTreeSet::from([binding.interrupt_id().to_owned()])
        };
        let encoded = serde_json::to_string(&pending).map_err(|_| child_execution_error())?;
        if encoded.len() > MAX_PIPELINE_TOOL_PENDING_BYTES {
            tracing::warn!(
                tool_name = %self.name,
                pending_bytes = encoded.len(),
                limit = MAX_PIPELINE_TOOL_PENDING_BYTES,
                "a pipeline child's pause carried more state than one resume can carry"
            );
            return Ok(oversized_pause_result(
                &self.name,
                encoded.len(),
                MAX_PIPELINE_TOOL_PENDING_BYTES,
            ));
        }
        if super::application_tools::routed_sender(self.event_sender.as_ref()).is_none() {
            // Without the descendant channel the card has nowhere to go, so the
            // pause would be invisible AND unanswerable.
            return Err(application_event_channel_error());
        }
        let fanout_cards = if durable.is_some() {
            if application_pause {
                let raw_cards = terminal
                    .and_then(|data| data.get("fanout_cards"))
                    .and_then(Value::as_array)
                    .filter(|cards| {
                        !cards.is_empty()
                            && cards.len() <= super::graph::fanout_budget::MAX_OPEN_INTERRUPTS
                    })
                    .ok_or_else(child_execution_error)?;
                let mut seen_ids = BTreeSet::new();
                let mut validated = Vec::with_capacity(raw_cards.len());
                for card in raw_cards {
                    let (_, card_interrupt_id, _, _) =
                        super::events::fanout_member_card_parts(card)
                            .ok_or_else(child_execution_error)?;
                    if !seen_ids.insert(card_interrupt_id) {
                        return Err(child_execution_error());
                    }
                    validated.push(card.clone());
                }
                if seen_ids != interrupt_ids {
                    return Err(child_execution_error());
                }
                validated
            } else {
                if interrupt_ids.len() != 1 {
                    return Err(child_execution_error());
                }
                let interrupt_id = interrupt_ids
                    .iter()
                    .next()
                    .ok_or_else(child_execution_error)?;
                let parts = super::events::fanout_card_parts(&projected, &self.name, thread_id)
                    .map_err(|_| child_execution_error())?;
                vec![super::events::fanout_member_card_json(
                    interrupt_id,
                    "",
                    &parts,
                )]
            }
        } else {
            Vec::new()
        };
        if event
            .provider_metadata
            .insert(PIPELINE_TOOL_PENDING_METADATA_KEY.to_owned(), encoded)
            .is_some()
        {
            return Err(child_execution_error());
        }
        self.forward(ctx, thread_id, durable, arguments, event)
            .await?;
        if durable.is_some() {
            nested_interrupt_result_with_cards(&interrupt_ids, &fanout_cards)
        } else {
            Ok(nested_interrupt_result(&interrupt_ids))
        }
    }

    async fn stamp_forward_thread_receipt(
        &self,
        ctx: &dyn ToolContext,
        thread_id: &str,
        durable: Option<&DurableToolCall>,
        arguments: &Value,
        event: &mut Event,
    ) -> adk_rust::Result<()> {
        if let Some(durable) = durable
            && let Some(receipt) = durable.receipt.as_deref()
        {
            // C1 / D2a: chain receipts outer -> inner instead of overwriting.
            super::graph::tool_pipeline_threads::stamp_or_chain_durable_tool_receipt_with_registry(
                event,
                receipt,
                Some(&durable.tool_threads),
            )
            .map_err(|_| child_execution_error())?;
            return Ok(());
        }
        if thread_id == self.checkpoint_thread_id(ctx.function_call_id()) {
            return Ok(());
        }
        let lineage = self
            .resume
            .as_ref()
            .ok_or_else(child_execution_error)?
            .pipeline_call_lineage(
                ctx.invocation_id(),
                ctx.function_call_id(),
                &self.name,
                arguments,
            )
            .await
            .map_err(|_| child_execution_error())?;
        let expected_thread = self
            .orchestrator_launch
            .as_ref()
            .map_or_else(
                || static_checkpoint_thread(&self.conversation_thread_id, &lineage),
                |binding| Ok(binding.child_thread_id.clone()),
            )
            .map_err(|_| child_execution_error())?;
        if expected_thread != thread_id {
            return Err(child_execution_error());
        }
        if owns_tool_boundary(event, ctx.invocation_id(), ctx.function_call_id())? {
            let receipt = serde_json::to_string(&StaticToolThreadReceipt {
                schema: STATIC_TOOL_THREAD_METADATA_KEY.to_owned(),
                lineage,
                orchestrator_launch: self.orchestrator_launch.as_ref().map(|binding| {
                    OrchestratorLaunchThreadRef {
                        launch_id: binding.launch_id.clone(),
                        launch_digest_sha256: binding.launch_digest_sha256.clone(),
                        application_id: binding.application_id.clone(),
                        version_id: binding.version_id.clone(),
                    }
                }),
            })
            .map_err(|_| child_execution_error())?;
            if receipt.len() > 4096
                || event
                    .provider_metadata
                    .insert(STATIC_TOOL_THREAD_METADATA_KEY.to_owned(), receipt)
                    .is_some()
            {
                return Err(child_execution_error());
            }
        }
        Ok(())
    }

    async fn forward(
        &self,
        ctx: &dyn ToolContext,
        thread_id: &str,
        durable: Option<&DurableToolCall>,
        arguments: &Value,
        mut event: Event,
    ) -> adk_rust::Result<()> {
        let Some(sender) = super::application_tools::routed_sender(self.event_sender.as_ref())
        else {
            return Ok(());
        };
        event.llm_request = None;
        self.stamp_forward_thread_receipt(ctx, thread_id, durable, arguments, &mut event)
            .await?;
        if event
            .provider_metadata
            .contains_key(DESCENDANT_CONTAINER_INVOCATION_KEY)
            || event
                .provider_metadata
                .contains_key(DESCENDANT_PARENT_CALL_KEY)
        {
            let catalog = self
                .runtimes
                .checkpoint_catalog_arc()
                .ok_or_else(child_execution_error)?;
            return sender
                .send(ApplicationEventSignal::GraphDescendant {
                    root_container_invocation_id: ctx.invocation_id().to_owned(),
                    root_parent_call_id: ctx.function_call_id().to_owned(),
                    root_checkpoint_thread_id: thread_id.to_owned(),
                    catalog,
                    lineage: if event
                        .provider_metadata
                        .contains_key(PIPELINE_TOOL_BOUNDARY_METADATA_KEY)
                    {
                        Some(
                            self.resume
                                .as_ref()
                                .ok_or_else(child_execution_error)?
                                .pipeline_call_lineage(
                                    ctx.invocation_id(),
                                    ctx.function_call_id(),
                                    &self.name,
                                    arguments,
                                )
                                .await
                                .map_err(|_| child_execution_error())?,
                        )
                    } else {
                        None
                    },
                    tool_threads: durable.map(|d| Arc::clone(&d.tool_threads)),
                    event: Box::new(event),
                })
                .await
                .map_err(|_| application_event_channel_error());
        }
        sender
            .send(ApplicationEventSignal::Event {
                container_invocation_id: ctx.invocation_id().to_owned(),
                parent_call_id: ctx.function_call_id().to_owned(),
                checkpoint_thread_id: Some(thread_id.to_owned()),
                event: Box::new(event),
            })
            .await
            .map_err(|_| application_event_channel_error())
    }
}

/// Positive completion marker written onto a durable `/pt1:` checkpoint only
/// after a graph declaring a terminal `interrupt_after` node returns without
/// pausing. `adk-graph` leaves `pending_nodes: []` and `cleared_interrupt: None`
/// on `Interrupt::After` pauses, so completion requires this explicit marker.
pub(crate) const DURABLE_COMPLETED_METADATA_KEY: &str = "elitea.pipeline.durable-completed.v1";

/// Whether a checkpoint with `pending_nodes: []` on a pipeline declaring any
/// `interrupt_after` node lacks positive completion proof and must be treated
/// as an unresolved pause rather than a completed run.
pub(crate) fn is_terminal_static_after_pause(
    definition: &PipelineDefinition,
    checkpoint: &Checkpoint,
) -> bool {
    checkpoint.pending_nodes.is_empty()
        && definition.has_static_after()
        && checkpoint
            .metadata
            .get(DURABLE_COMPLETED_METADATA_KEY)
            .and_then(Value::as_bool)
            != Some(true)
}

/// The stable code of a graph error, for an operator log line: the store's
/// canonical code (review 7), the nested thread's own, or a generic one.
fn error_code(error: &adk_rust::graph::GraphError) -> &'static str {
    crate::state::checkpoint_error_code(error)
        .map(|(code, _)| code)
        .or_else(|| super::graph::tool_pipeline_threads::tool_pipeline_error_code(error))
        .unwrap_or("checkpoint.failed")
}

/// The tool result a refused pause returns.
///
/// It is a RESULT rather than an error so the parent turn continues and the
/// model can say what happened, naming the child and the limit, instead of the
/// whole turn dying anonymously on a child the user never mentioned.
#[must_use]
fn oversized_pause_result(tool_name: &str, actual: usize, limit: usize) -> Value {
    json!({
        "response": format!(
            "The pipeline '{tool_name}' paused for a human decision, but its pending state is {actual} bytes and this runtime can carry at most {limit} bytes across a pause. The pipeline was stopped and nothing was decided; reduce what it accumulates before its hitl node, or run it directly.",
        )
    })
}

fn event_text(event: &Event) -> Option<String> {
    let content = event.content()?;
    let mut text = String::new();
    for part in &content.parts {
        if let Part::Text { text: value } = part {
            text.push_str(value);
        }
    }
    (!text.is_empty()).then_some(text)
}

/// One resolved pipeline child ready to be presented beside the agent children.
pub(crate) struct MaterializedPipelineChild {
    pub(crate) alias: String,
    pub(crate) identity: (ApplicationId, ApplicationVersionId),
    pub(crate) tool: Arc<dyn Tool>,
}

pub(crate) const fn unsupported_pipeline_child() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "the attached pipeline child could not be compiled for this parent",
    )
}

/// The aliases and identities of the pipeline children one snapshot attaches.
#[must_use]
pub(crate) fn pipeline_child_references(
    snapshot: &crate::toolkits::AdmittedToolSnapshot<'_>,
    selected_aliases: Option<&BTreeSet<String>>,
) -> Vec<PipelineChildReference> {
    let mut seen = HashSet::new();
    let mut references = Vec::new();
    for reference in snapshot
        .iter()
        .filter(|reference| reference.kind() == crate::toolkits::FrozenToolKind::Application)
        .filter(|reference| {
            reference.application_agent_type() == Some(PIPELINE_APPLICATION_AGENT_TYPE)
        })
        .filter(|reference| {
            selected_aliases.is_none_or(|aliases| aliases.contains(reference.toolkit_name()))
        })
    {
        let Some(identity) = reference.application_identity() else {
            continue;
        };
        if !seen.insert(identity) {
            continue;
        }
        references.push(PipelineChildReference {
            identity,
            alias: reference.toolkit_name().to_owned(),
            description: reference.application_description().map(str::to_owned),
            project_id: reference.application_project_id(),
        });
    }
    references
}

/// One attached pipeline child, before its version is resolved.
pub(crate) struct PipelineChildReference {
    pub(crate) identity: (ApplicationId, ApplicationVersionId),
    pub(crate) alias: String,
    pub(crate) description: Option<String>,
    pub(crate) project_id: Option<ProjectId>,
}

#[cfg(test)]
mod family_tests {
    use super::super::pipeline::composition::PipelineCheckpointRevision;
    use super::*;
    use std::collections::BTreeMap;

    #[test]
    fn static_checkpoint_namespace_binds_original_batch_call_and_arguments() {
        let mut original = Event::with_id("first-batch", "first-invocation");
        original.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "saved_pipeline".to_owned(),
                args: json!({"task":"work"}),
                id: Some("same-call".to_owned()),
                thought_signature: None,
            }],
        });
        let first = PipelineToolCallLineage::from_call(&original, 0).unwrap();
        let first_thread = static_checkpoint_thread("conversation", &first).unwrap();
        assert_eq!(
            first_thread,
            static_checkpoint_thread("conversation", &first).unwrap()
        );
        original.id = "second-batch".to_owned();
        original.invocation_id = "second-invocation".to_owned();
        let second = PipelineToolCallLineage::from_call(&original, 0).unwrap();
        assert_ne!(
            first_thread,
            static_checkpoint_thread("conversation", &second).unwrap()
        );
        if let Part::FunctionCall { args, .. } =
            &mut original.llm_response.content.as_mut().unwrap().parts[0]
        {
            *args = json!({"task":"changed"});
        }
        let changed = PipelineToolCallLineage::from_call(&original, 0).unwrap();
        assert_ne!(
            static_checkpoint_thread("conversation", &second).unwrap(),
            static_checkpoint_thread("conversation", &changed).unwrap()
        );
        assert_eq!(
            static_checkpoint_thread(&"x".repeat(949), &first)
                .unwrap()
                .len(),
            1024
        );
        assert!(static_checkpoint_thread(&"x".repeat(950), &first).is_err());
    }

    #[test]
    fn static_thread_receipt_refuses_foreign_batch_arguments_and_thread() {
        let mut original = Event::with_id("original-batch", "original-invocation");
        original.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "saved_pipeline".to_owned(),
                args: json!({"task":"work"}),
                id: Some("call-one".to_owned()),
                thought_signature: None,
            }],
        });
        let lineage = PipelineToolCallLineage::from_call(&original, 0).unwrap();
        let thread = static_checkpoint_thread("conversation", &lineage).unwrap();
        let mut event = Event::new("original-child");
        event.provider_metadata.insert(
            STATIC_TOOL_THREAD_METADATA_KEY.to_owned(),
            serde_json::to_string(&StaticToolThreadReceipt {
                schema: STATIC_TOOL_THREAD_METADATA_KEY.to_owned(),
                lineage,
                orchestrator_launch: None,
            })
            .unwrap(),
        );
        event
            .provider_metadata
            .insert(DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(), thread.clone());
        assert_eq!(
            static_thread_for_projected_call(
                &event,
                "conversation",
                "original-batch",
                1,
                "call-one",
                "saved_pipeline",
                &json!({"task":"work"})
            )
            .unwrap(),
            Some(thread)
        );
        assert!(
            static_thread_for_projected_call(
                &event,
                "conversation",
                "foreign-batch",
                1,
                "call-one",
                "saved_pipeline",
                &json!({"task":"work"})
            )
            .is_err()
        );
        assert!(
            static_thread_for_projected_call(
                &event,
                "conversation",
                "original-batch",
                1,
                "call-one",
                "saved_pipeline",
                &json!({"task":"changed"})
            )
            .is_err()
        );
        event.provider_metadata.insert(
            DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
            "conversation/foreign".to_owned(),
        );
        assert!(
            static_thread_for_projected_call(
                &event,
                "conversation",
                "original-batch",
                1,
                "call-one",
                "saved_pipeline",
                &json!({"task":"work"})
            )
            .is_err()
        );
        event
            .provider_metadata
            .insert(STATIC_TOOL_THREAD_METADATA_KEY.to_owned(), "{}".to_owned());
        assert!(
            static_thread_for_projected_call(
                &event,
                "conversation",
                "original-batch",
                1,
                "call-one",
                "saved_pipeline",
                &json!({"task":"work"})
            )
            .is_err()
        );
    }

    #[test]
    fn orchestrator_launch_receipt_rejects_non_launch_tool_name() {
        let orch_launch_id = "1".repeat(64);
        let orch_digest = "2".repeat(64);
        let wrong_tool_lineage = PipelineToolCallLineage::from_call(
            &{
                let mut wrong = Event::with_id("original-batch", "parent-invocation");
                wrong.llm_response.content = Some(Content {
                    role: "model".to_owned(),
                    parts: vec![Part::FunctionCall {
                        name: "saved_pipeline".to_owned(),
                        args: json!({"task":"work"}),
                        id: Some("call-one".to_owned()),
                        thought_signature: None,
                    }],
                });
                wrong
            },
            0,
        )
        .unwrap();
        let orch_thread =
            super::super::pipeline::saved_child_scope_provider::orchestrator_launch_child_thread(
                "conversation",
                &orch_launch_id,
                &orch_digest,
            )
            .unwrap();
        let mut wrong_tool_event = Event::new("child");
        wrong_tool_event.provider_metadata.insert(
            STATIC_TOOL_THREAD_METADATA_KEY.to_owned(),
            serde_json::to_string(&StaticToolThreadReceipt {
                schema: STATIC_TOOL_THREAD_METADATA_KEY.to_owned(),
                lineage: wrong_tool_lineage.clone(),
                orchestrator_launch: Some(OrchestratorLaunchThreadRef {
                    launch_id: orch_launch_id,
                    launch_digest_sha256: orch_digest,
                    application_id: None,
                    version_id: None,
                }),
            })
            .unwrap(),
        );
        wrong_tool_event.provider_metadata.insert(
            DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
            orch_thread.clone(),
        );
        wrong_tool_event
            .provider_metadata
            .insert(DESCENDANT_PARENT_CALL_KEY.to_owned(), "call-one".to_owned());
        assert_eq!(
            static_thread_for_projected_call(
                &wrong_tool_event,
                "conversation",
                "original-batch",
                1,
                "call-one",
                "saved_pipeline",
                &json!({"task":"work"})
            )
            .unwrap_err()
            .code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );
        assert_eq!(
            validate_static_thread_for_saved_start(
                &wrong_tool_event,
                &orch_thread,
                &wrong_tool_lineage
            )
            .unwrap_err()
            .code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );
    }

    fn revision(application_id: ApplicationId) -> PipelineCheckpointRevision {
        PipelineCheckpointRevision {
            application_id,
            version_id: ApplicationVersionId::from_test_number(7),
            definition_digest: [0x21; 32],
        }
    }

    fn family() -> PipelineToolPendingFamily {
        let root = Checkpoint::new("call-root", State::new(), 3, vec!["child".to_owned()]);
        let leaf = Checkpoint::new(
            "call-root/child",
            State::new(),
            2,
            vec!["review".to_owned()],
        );
        let completed = Checkpoint::new(
            "call-root/completed",
            [("receipt".to_owned(), json!("one"))].into_iter().collect(),
            8,
            vec![],
        );
        PipelineToolPendingFamily {
            schema_revision: PIPELINE_TOOL_FAMILY_SCHEMA.to_owned(),
            pause_kind: None,
            thread_id: root.thread_id.clone(),
            checkpoint_id: root.checkpoint_id.clone(),
            node_name: "child".to_owned(),
            checkpoint: root,
            catalog: PipelineCheckpointCatalog {
                root: Some(revision(ApplicationId::from_test_number(1))),
                descendants: BTreeMap::from([
                    (
                        "child".to_owned(),
                        revision(ApplicationId::from_test_number(2)),
                    ),
                    (
                        "completed".to_owned(),
                        revision(ApplicationId::from_test_number(3)),
                    ),
                ]),
            },
            descendant_checkpoints: vec![leaf, completed],
            call_lineage: None,
            printer_output: None,
        }
    }

    #[tokio::test]
    async fn family_retains_completed_receipt_and_rejects_unadmitted_or_duplicate_threads() {
        let value = PipelinePendingEnvelope::Family(family());
        value.validate().unwrap();
        let raw = serde_json::to_string(&value).unwrap();
        assert!(raw.len() < MAX_PIPELINE_TOOL_PENDING_BYTES);
        let decoded: PipelinePendingEnvelope = serde_json::from_str(&raw).unwrap();
        decoded.validate().unwrap();
        let completed = decoded.checkpoint("call-root/completed").unwrap();
        assert_eq!(completed.pending_nodes, [] as [String; 0]);
        assert_eq!(completed.state.get("receipt"), Some(&json!("one")));
        let checkpointer = MemoryCheckpointer::new();
        checkpointer.save(completed).await.unwrap();
        assert_eq!(
            checkpointer
                .load("call-root/completed")
                .await
                .unwrap()
                .unwrap()
                .checkpoint_id,
            completed.checkpoint_id
        );
        let mut unadmitted = family();
        unadmitted.descendant_checkpoints[0].thread_id = "call-root/foreign".to_owned();
        assert!(
            PipelinePendingEnvelope::Family(unadmitted)
                .validate()
                .is_err()
        );
        let mut duplicate = family();
        duplicate
            .descendant_checkpoints
            .push(duplicate.descendant_checkpoints[0].clone());
        assert!(
            PipelinePendingEnvelope::Family(duplicate)
                .validate()
                .is_err()
        );
    }

    #[test]
    fn legacy_leaf_pause_remains_readable_without_an_admitted_family() {
        let checkpoint = Checkpoint::new("call-root", State::new(), 2, vec!["review".to_owned()]);
        let value = PipelineToolPending {
            schema_revision: PIPELINE_TOOL_PENDING_SCHEMA.to_owned(),
            thread_id: checkpoint.thread_id.clone(),
            checkpoint_id: checkpoint.checkpoint_id.clone(),
            node_name: "review".to_owned(),
            checkpoint,
        };
        let decoded: PipelinePendingEnvelope =
            serde_json::from_str(&serde_json::to_string(&value).unwrap()).unwrap();
        assert!(matches!(decoded, PipelinePendingEnvelope::Legacy(_)));
        decoded.validate().unwrap();
    }
    #[test]
    fn typed_static_family_does_not_inherit_dynamic_singleton_frontier_rule() {
        let mut value = family();
        value.schema_revision = PIPELINE_TOOL_TYPED_FAMILY_SCHEMA.to_owned();
        value.pause_kind = Some(PipelineToolPauseKind::Static);
        value.call_lineage = Some(PipelineToolCallLineage {
            schema: "elitea.pipeline.tool-call.v1".to_owned(),
            original_batch_event_id: "original-model-batch".to_owned(),
            original_ordinal: 1,
            parent_call_id: "saved-pipeline-call".to_owned(),
            tool_name: "saved-pipeline".to_owned(),
            arguments_digest: crate::agents::pipeline::scope_receipts::arguments_digest(
                &json!({"task":"work"}),
            )
            .unwrap(),
        });
        value.checkpoint.pending_nodes.clear();
        let pending = PipelinePendingEnvelope::Family(value);
        pending.validate().unwrap();
        let raw = serde_json::to_value(&pending).unwrap();
        let decoded: PipelinePendingEnvelope = serde_json::from_value(raw).unwrap();
        decoded.validate().unwrap();
        // Structural decoding is insufficient to resume; resolver checks exact after frontier.
        assert_eq!(decoded.root().pending_nodes, [] as [String; 0]);
        let mut dynamic = family();
        dynamic.checkpoint.pending_nodes.clear();
        assert!(PipelinePendingEnvelope::Family(dynamic).validate().is_err());
        let mut disguised = family();
        disguised.pause_kind = Some(PipelineToolPauseKind::Static);
        assert!(
            PipelinePendingEnvelope::Family(disguised)
                .validate()
                .is_err()
        );
    }

    struct TestToolContext {
        invocation_id: String,
        call_id: String,
        agent_name: String,
        user_id: String,
        app_name: String,
        session_id: String,
        branch: String,
        user_content: Content,
        actions: std::sync::Mutex<adk_rust::EventActions>,
    }

    impl TestToolContext {
        fn new(invocation_id: &str, call_id: &str) -> Self {
            Self {
                invocation_id: invocation_id.to_owned(),
                call_id: call_id.to_owned(),
                agent_name: "parent".to_owned(),
                user_id: "user-1".to_owned(),
                app_name: "app".to_owned(),
                session_id: "session-1".to_owned(),
                branch: String::new(),
                user_content: Content::new("user").with_text("run"),
                actions: std::sync::Mutex::new(adk_rust::EventActions::default()),
            }
        }
    }

    #[async_trait]
    impl adk_rust::ReadonlyContext for TestToolContext {
        fn invocation_id(&self) -> &str {
            &self.invocation_id
        }
        fn agent_name(&self) -> &str {
            &self.agent_name
        }
        fn user_id(&self) -> &str {
            &self.user_id
        }
        fn app_name(&self) -> &str {
            &self.app_name
        }
        fn session_id(&self) -> &str {
            &self.session_id
        }
        fn branch(&self) -> &str {
            &self.branch
        }
        fn user_content(&self) -> &Content {
            &self.user_content
        }
    }

    #[async_trait]
    impl adk_rust::CallbackContext for TestToolContext {
        fn artifacts(&self) -> Option<Arc<dyn adk_rust::Artifacts>> {
            None
        }
    }

    #[async_trait]
    impl adk_rust::ToolContext for TestToolContext {
        fn function_call_id(&self) -> &str {
            &self.call_id
        }
        fn actions(&self) -> adk_rust::EventActions {
            self.actions.lock().unwrap().clone()
        }
        fn set_actions(&self, actions: adk_rust::EventActions) {
            *self.actions.lock().unwrap() = actions;
        }
        async fn search_memory(
            &self,
            _query: &str,
        ) -> adk_rust::Result<Vec<adk_rust::MemoryEntry>> {
            Ok(Vec::new())
        }
    }

    struct RecordingRegistrar {
        scope_byte: u8,
        wires: tokio::sync::Mutex<Vec<Value>>,
    }

    impl RecordingRegistrar {
        fn new(scope_byte: u8) -> Self {
            Self {
                scope_byte,
                wires: tokio::sync::Mutex::new(Vec::new()),
            }
        }

        fn scope_ref(&self) -> super::super::pipeline::saved_child_http::SavedChildScopeRef {
            super::super::pipeline::saved_child_http::SavedChildScopeRef {
                scope_id: format!("{:02x}", self.scope_byte).repeat(32),
                revision: 1,
                digest_sha256: format!("{:02x}", self.scope_byte.wrapping_add(1)).repeat(32),
            }
        }
    }

    #[async_trait]
    impl super::super::pipeline::saved_child_scope_provider::SavedChildScopeRegistrar
        for RecordingRegistrar
    {
        async fn register_scope(
            &self,
            registration_json: Vec<u8>,
        ) -> Result<
            super::super::pipeline::saved_child_http::SavedChildScopeRef,
            super::super::graph::http_action::HttpActionError,
        > {
            let wire: Value = serde_json::from_slice(&registration_json).unwrap();
            self.wires.lock().await.push(wire);
            Ok(self.scope_ref())
        }
    }

    const CODE_ONLY_PIPELINE: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: tidy
nodes:
  - id: tidy
    type: code
    language: python
    code: {type: fixed, value: '1'}
    output: [out]
    transition: END
";

    fn code_only_owner(
        debug: bool,
        workspace: bool,
        broker: bool,
    ) -> super::super::pipeline::saved_child_scope_provider::SavedChildHttpOwner {
        super::super::pipeline::saved_child_scope_provider::SavedChildHttpOwner::new(
            ApplicationId::from_test_number(50),
            ApplicationVersionId::from_test_number(60),
            &[0x44; 32],
            BTreeSet::from(["tidy".to_owned()]),
        )
        .with_action_kinds(false, false)
        .with_code_capabilities(true, debug, workspace, broker)
    }

    fn code_only_tool(runtimes: PipelineNodeRuntimes) -> ApplicationPipelineTool {
        let (_tx, rx) = super::super::graph::pipeline_node_event_channel();
        let definition = PipelineDefinition::from_yaml(CODE_ONLY_PIPELINE).expect("parse code");
        let resume = ApplicationResumeCoordinator::default();
        ApplicationPipelineTool::new(
            "elitea_agent_cd32b1eeb3b4f994b98885d4".to_owned(),
            "code pipeline".to_owned(),
            definition,
            runtimes,
            rx,
            PipelineToolParentBinding {
                conversation_thread_id: "e1:root".to_owned(),
                event_sender: None,
                resume: Some(resume),
                tool_journals: None,
                under_graph_root: false,
                orchestrator_launch: None,
                root_tool_pipelines: None,
                dispatch_abort: None,
            },
            Some([0x55; 32]),
        )
    }

    /// The call the model made and the lineage and `/static-v1:` thread the
    /// tool derives for it.
    async fn observed_code_call(
        tool: &ApplicationPipelineTool,
    ) -> (PipelineToolCallLineage, String) {
        let args = json!({"task": "run code"});
        let mut call_event = Event::with_id("batch-1", "inv-1");
        call_event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: tool.name.clone(),
                args: args.clone(),
                id: Some("call-1".to_owned()),
                thought_signature: None,
            }],
        });
        tool.resume
            .as_ref()
            .unwrap()
            .observe_call_lineage(&call_event)
            .await
            .unwrap();
        let ctx = TestToolContext::new("inv-1", "call-1");
        let static_thread = tool
            .checkpoint_thread_for_call(&ctx, &args)
            .await
            .expect("static thread for Code-only pipeline tool");
        assert!(
            static_thread.starts_with("e1:root/static-v1:"),
            "unexpected thread: {static_thread}"
        );
        (
            PipelineToolCallLineage::from_call(&call_event, 0).unwrap(),
            static_thread,
        )
    }

    #[tokio::test]
    async fn code_only_pipeline_tool_binds_only_code_recovery_on_its_static_thread() {
        use super::super::pipeline::saved_child_scope_provider::SavedChildPurpose;

        let registrar = Arc::new(RecordingRegistrar::new(0x31));
        let tool = code_only_tool(
            PipelineNodeRuntimes::default()
                .with_saved_child_registrar(registrar.clone())
                .with_saved_http_owner(code_only_owner(false, false, false)),
        );
        assert!(tool.has_scoped_action_nodes_in_scope());
        assert!(!ApplicationPipelineTool::durable_unsupported());
        let (lineage, static_thread) = observed_code_call(&tool).await;

        // invoke_child shape: parent_scope = None, /static-v1: thread, CodeRecovery only.
        let child_runtimes = tool.bind_durable_http_scope(
            tool.runtimes.clone(),
            "inv-1",
            "e1:root",
            &static_thread,
            &lineage,
            None,
        );
        let provider = child_runtimes
            .saved_child_scope_provider()
            .expect("provider bound for Code-only invoke_child");
        let scope = provider
            .for_visit(&static_thread, "tidy", SavedChildPurpose::CodeRecovery)
            .await
            .expect("CodeRecovery admitted");
        assert_eq!(scope.registered_scope_ref(), Some(&registrar.scope_ref()));
        for denied in [
            SavedChildPurpose::NestedHttp,
            SavedChildPurpose::NestedDb,
            SavedChildPurpose::CodeDebug,
            SavedChildPurpose::CodeWorkspace,
            SavedChildPurpose::PlatformBroker,
        ] {
            assert!(
                provider
                    .for_visit(&static_thread, "tidy", denied)
                    .await
                    .is_err(),
                "plain Code provider must deny {denied:?}"
            );
        }
        let wire = registrar.wires.lock().await[0].clone();
        assert_eq!(wire["purposes"], json!(["code_recovery"]));
        assert!(wire.get("parent").is_none());
    }

    fn test_orch_scope(
        registrar: &Arc<RecordingRegistrar>,
        parent_thread_id: &str,
        launch_id: &str,
        launch_digest: &str,
        parent_owner: &super::super::pipeline::saved_child_scope_provider::SavedChildHttpOwner,
    ) -> super::super::application_tools::OrchestratorLaunchScope {
        use super::super::pipeline::saved_child_scope_provider::{
            OrchestratorLaunchScopeParams, RegisteredSavedChildScopeProvider, SavedChildPurpose,
            orchestrator_launch_child_thread,
        };

        let agent_thread =
            orchestrator_launch_child_thread(parent_thread_id, launch_id, launch_digest).unwrap();
        let parent_scope = Arc::new(
            RegisteredSavedChildScopeProvider::for_orchestrator_launch(
                registrar.clone(),
                None,
                &OrchestratorLaunchScopeParams {
                    parent_thread_id,
                    launch_id,
                    launch_digest_sha256: launch_digest,
                    original_invocation_id: "inv-orch",
                    original_batch_event_id: "batch-orch",
                    ordinal: 1,
                    original_call_id: "call-orch",
                    arguments_sha256: &"4".repeat(64),
                    use_durable_thread: false,
                },
                parent_owner,
                vec![SavedChildPurpose::CodeRecovery],
            )
            .unwrap(),
        );
        super::super::application_tools::OrchestratorLaunchScope {
            parent_scope: Some(parent_scope),
            agent_thread,
            enclosing_depth: 1,
            launch_branch_depth: 1,
        }
    }

    #[tokio::test]
    async fn saved_pipeline_under_launched_agent_chains_orchestrator_parent_scope() {
        use super::super::application_tools::with_orchestrator_launch_scope;
        use super::super::pipeline::saved_child_scope_provider::{
            SavedChildHttpOwner, SavedChildPurpose, orchestrator_launch_child_thread,
        };

        let registrar = Arc::new(RecordingRegistrar::new(0x41));
        let tool = code_only_tool(
            PipelineNodeRuntimes::default()
                .with_saved_child_registrar(registrar.clone())
                .with_saved_http_owner(code_only_owner(false, false, false)),
        );
        let (lineage, static_thread) = observed_code_call(&tool).await;
        let launch_id = "1".repeat(64);
        let launch_digest = "2".repeat(64);
        let orch_thread =
            orchestrator_launch_child_thread("e1:root", &launch_id, &launch_digest).unwrap();
        let parent_owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(88),
            ApplicationVersionId::from_test_number(99),
            &[0x33; 32],
            BTreeSet::new(),
        )
        .with_action_kinds(false, false)
        .with_code_capabilities(true, false, false, false);
        let child_runtimes = with_orchestrator_launch_scope(
            test_orch_scope(
                &registrar,
                "e1:root",
                &launch_id,
                &launch_digest,
                &parent_owner,
            ),
            async {
                tool.bind_durable_http_scope(
                    tool.runtimes.clone(),
                    "inv-agent",
                    "e1:root",
                    &static_thread,
                    &lineage,
                    None,
                )
            },
        )
        .await;
        let provider = child_runtimes
            .saved_child_scope_provider()
            .expect("chained scope provider");
        let scope = provider
            .for_visit(&static_thread, "tidy", SavedChildPurpose::CodeRecovery)
            .await
            .expect("chained CodeRecovery admitted");
        assert_eq!(scope.registered_scope_ref(), Some(&registrar.scope_ref()));
        let calls = registrar.wires.lock().await;
        assert_eq!(
            calls.len(),
            2,
            "must register parent orch scope then child agent_native scope"
        );
        let (parent_wire, child_wire) = (&calls[0], &calls[1]);
        assert_eq!(parent_wire["family"]["kind"], "orchestrator_launch");
        assert_eq!(parent_wire["family"]["child_thread_id"], orch_thread);
        assert_eq!(child_wire["family"]["kind"], "agent_native");
        let mismatched_runtimes = with_orchestrator_launch_scope(
            test_orch_scope(
                &registrar,
                "e1:other",
                &launch_id,
                &launch_digest,
                &parent_owner,
            ),
            async {
                tool.bind_durable_http_scope(
                    tool.runtimes.clone(),
                    "inv-agent",
                    "e1:root",
                    &static_thread,
                    &lineage,
                    None,
                )
            },
        )
        .await;
        assert!(mismatched_runtimes.saved_child_scope_provider().is_none());
        assert_eq!(child_wire["family"]["parent_thread_id"], orch_thread);
        assert_eq!(
            child_wire["parent"]["scope_id"],
            registrar.scope_ref().scope_id
        );
    }

    #[tokio::test]
    async fn bind_durable_http_scope_rejects_deeper_trailing_uppercase_and_short_orch_threads() {
        use super::super::application_tools::{
            OrchestratorLaunchScope, with_orchestrator_launch_scope,
        };
        use super::super::pipeline::saved_child_scope_provider::SavedChildHttpOwner;

        let registrar = Arc::new(RecordingRegistrar::new(0x42));
        let tool = code_only_tool(
            PipelineNodeRuntimes::default()
                .with_saved_child_registrar(registrar.clone())
                .with_saved_http_owner(code_only_owner(false, false, false)),
        );
        let (lineage, static_thread) = observed_code_call(&tool).await;
        let valid_scope = test_orch_scope(
            &registrar,
            "e1:root",
            &"1".repeat(64),
            &"2".repeat(64),
            &SavedChildHttpOwner::new(
                ApplicationId::from_test_number(88),
                ApplicationVersionId::from_test_number(99),
                &[0x33; 32],
                BTreeSet::new(),
            )
            .with_action_kinds(false, false)
            .with_code_capabilities(true, false, false, false),
        );
        let bad_threads = [
            format!("{}/orch-v1:{}", valid_scope.agent_thread, "a".repeat(64)),
            format!("{}/extra", valid_scope.agent_thread),
            format!("e1:root/orch-v1:{}", "A".repeat(64)),
            format!("e1:root/orch-v1:{}", "a".repeat(63)),
            format!("e1:root/orch-v1:{}", "a".repeat(65)),
        ];
        for bad_thread in bad_threads {
            let runtimes = with_orchestrator_launch_scope(
                OrchestratorLaunchScope {
                    parent_scope: valid_scope.parent_scope.clone(),
                    agent_thread: bad_thread.clone(),
                    enclosing_depth: 1,
                    launch_branch_depth: 1,
                },
                async {
                    tool.bind_durable_http_scope(
                        tool.runtimes.clone(),
                        "inv-agent",
                        "e1:root",
                        &static_thread,
                        &lineage,
                        None,
                    )
                },
            )
            .await;
            assert!(
                runtimes.saved_child_scope_provider().is_none(),
                "must reject malformed orch thread: {bad_thread}"
            );
        }
    }

    fn test_orch_pipeline_tool(
        definition: PipelineDefinition,
        registrar: &Arc<RecordingRegistrar>,
        binding: OrchestratorPipelineLaunchBinding,
    ) -> ApplicationPipelineTool {
        let (_tx, rx) = super::super::graph::pipeline_node_event_channel();
        ApplicationPipelineTool::new(
            "launch_capability".to_owned(),
            "orch pipeline".to_owned(),
            definition,
            PipelineNodeRuntimes::default()
                .with_saved_child_registrar(registrar.clone())
                .with_saved_http_owner(code_only_owner(false, false, false)),
            rx,
            PipelineToolParentBinding {
                conversation_thread_id: "e1:root".to_owned(),
                event_sender: None,
                resume: Some(ApplicationResumeCoordinator::default()),
                tool_journals: None,
                under_graph_root: false,
                orchestrator_launch: Some(binding),
                root_tool_pipelines: None,
                dispatch_abort: None,
            },
            Some([0x44; 32]),
        )
    }

    #[tokio::test]
    async fn direct_orchestrator_pipeline_binds_orchestrator_launch_and_rejects_digest_drift() {
        use super::super::pipeline::saved_child_scope_provider::{
            SavedChildPurpose, orchestrator_launch_child_thread,
        };

        let registrar = Arc::new(RecordingRegistrar::new(0x51));
        let launch_id = "a".repeat(64);
        let launch_digest = "b".repeat(64);
        let orch_thread =
            orchestrator_launch_child_thread("e1:root", &launch_id, &launch_digest).unwrap();
        let definition = PipelineDefinition::from_yaml(CODE_ONLY_PIPELINE).unwrap();
        let tool = test_orch_pipeline_tool(
            definition.clone(),
            &registrar,
            OrchestratorPipelineLaunchBinding {
                launch_id: launch_id.clone(),
                launch_digest_sha256: launch_digest.clone(),
                definition_sha256: [0x44; 32],
                child_thread_id: orch_thread.clone(),
                application_id: None,
                version_id: None,
                admitted_depth: 1,
            },
        );
        let args =
            json!({"kind": "pipeline", "id": ApplicationId::from_test_number(10), "task": "run"});
        let mut call_event = Event::with_id("batch-orch-p", "inv-orch-p");
        call_event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "launch_capability".to_owned(),
                args: args.clone(),
                id: Some("call-orch-p".to_owned()),
                thought_signature: None,
            }],
        });
        let lineage = PipelineToolCallLineage::from_call(&call_event, 0).unwrap();
        let bound = tool.bind_durable_http_scope(
            tool.runtimes.clone(),
            "inv-orch-p",
            "e1:root",
            &orch_thread,
            &lineage,
            None,
        );
        let provider = bound.saved_child_scope_provider().expect("orch provider");
        let _ = provider
            .for_visit(&orch_thread, "tidy", SavedChildPurpose::CodeRecovery)
            .await
            .expect("orch CodeRecovery");
        let calls = registrar.wires.lock().await;
        assert_eq!(calls.len(), 1);
        let wire = &calls[0];
        assert_eq!(wire["family"]["kind"], "orchestrator_launch");
        assert_eq!(wire["family"]["child_thread_id"], orch_thread);
        assert_eq!(wire["family"]["delegated_launch"]["launch_id"], launch_id);
        assert!(tool.binds_printer_pauses(&orch_thread));

        // Mismatched definition digest fails closed with no provider bound.
        let (_tx2, rx2) = super::super::graph::pipeline_node_event_channel();
        let mismatched = ApplicationPipelineTool::new(
            "launch_capability".to_owned(),
            "orch pipeline".to_owned(),
            definition,
            PipelineNodeRuntimes::default()
                .with_saved_child_registrar(registrar.clone())
                .with_saved_http_owner(code_only_owner(false, false, false)),
            rx2,
            PipelineToolParentBinding {
                conversation_thread_id: "e1:root".to_owned(),
                event_sender: None,
                resume: Some(ApplicationResumeCoordinator::default()),
                tool_journals: None,
                under_graph_root: false,
                orchestrator_launch: Some(OrchestratorPipelineLaunchBinding {
                    launch_id,
                    launch_digest_sha256: launch_digest,
                    definition_sha256: [0x99; 32],
                    child_thread_id: orch_thread.clone(),
                    application_id: None,
                    version_id: None,
                    admitted_depth: 1,
                }),
                root_tool_pipelines: None,
                dispatch_abort: None,
            },
            Some([0x99; 32]),
        );
        let unbound = mismatched.bind_durable_http_scope(
            mismatched.runtimes.clone(),
            "inv-orch-p",
            "e1:root",
            &orch_thread,
            &lineage,
            None,
        );
        assert!(unbound.saved_child_scope_provider().is_none());
    }

    #[tokio::test]
    async fn code_only_pipeline_tool_on_a_member_thread_chains_to_the_parent_scope() {
        use super::super::pipeline::saved_child_scope_provider::{
            RegisteredSavedChildScopeProvider, SavedChildPurpose, SavedChildRootIdentity,
            SavedChildScopeProvider,
        };

        let registrar = Arc::new(RecordingRegistrar::new(0x31));
        let tool = code_only_tool(
            PipelineNodeRuntimes::default()
                .with_saved_child_registrar(registrar.clone())
                .with_saved_http_owner(code_only_owner(false, false, false)),
        );
        let (lineage, _) = observed_code_call(&tool).await;

        // invoke_durable shape: chained parent_scope, /pt1: thread, CodeRecovery only.
        let parent_reg = Arc::new(RecordingRegistrar::new(0x21));
        let root_id = SavedChildRootIdentity {
            application_id: ApplicationId::from_test_number(10),
            version_id: ApplicationVersionId::from_test_number(20),
            frozen_definition_sha256: "11".repeat(32),
        };
        let parent_owner =
            super::super::pipeline::saved_child_scope_provider::SavedChildHttpOwner::new(
                ApplicationId::from_test_number(30),
                ApplicationVersionId::from_test_number(40),
                &[0x33; 32],
                BTreeSet::new(),
            )
            .with_action_kinds(false, false)
            .with_code_capabilities(true, false, false, false);
        let parent_provider: Arc<dyn SavedChildScopeProvider> = Arc::new(
            RegisteredSavedChildScopeProvider::for_fanout_saved_child_pipeline(
                parent_reg.clone(),
                None,
                &root_id,
                true,
                "map_node",
                "member_agent",
                2,
                0,
                "e1:root",
                "m1:item0",
                &parent_owner,
                parent_owner.requested_purposes(),
            ),
        );
        let durable_thread = "m1:item0/member_agent/pt1:abc";
        let durable_runtimes = tool.bind_durable_http_scope(
            tool.runtimes.clone(),
            "inv-1",
            "m1:item0/member_agent",
            durable_thread,
            &lineage,
            Some(parent_provider),
        );
        let durable_provider = durable_runtimes
            .saved_child_scope_provider()
            .expect("provider bound for Code-only invoke_durable");
        durable_provider
            .for_visit(durable_thread, "tidy", SavedChildPurpose::CodeRecovery)
            .await
            .expect("chained durable CodeRecovery admitted");
        let durable_wire = registrar.wires.lock().await[0].clone();
        assert_eq!(durable_wire["purposes"], json!(["code_recovery"]));
        assert_eq!(durable_wire["family"]["kind"], "agent_native");
        assert_eq!(
            durable_wire["parent"]["scope_id"],
            parent_reg.scope_ref().scope_id
        );
    }

    #[tokio::test]
    async fn code_only_pipeline_tool_without_registrar_or_owner_binds_no_scope() {
        let registrar = Arc::new(RecordingRegistrar::new(0x31));
        let owner = code_only_owner(false, false, false);
        let no_registrar =
            code_only_tool(PipelineNodeRuntimes::default().with_saved_http_owner(owner));
        let (lineage, static_thread) = observed_code_call(&no_registrar).await;
        let unbound_1 = no_registrar.bind_durable_http_scope(
            no_registrar.runtimes.clone(),
            "inv-1",
            "e1:root",
            &static_thread,
            &lineage,
            None,
        );
        assert!(unbound_1.saved_child_scope_provider().is_none());

        let no_owner = code_only_tool(
            PipelineNodeRuntimes::default().with_saved_child_registrar(registrar.clone()),
        );
        let (lineage, static_thread) = observed_code_call(&no_owner).await;
        let unbound_2 = no_owner.bind_durable_http_scope(
            no_owner.runtimes.clone(),
            "inv-1",
            "e1:root",
            &static_thread,
            &lineage,
            None,
        );
        assert!(unbound_2.saved_child_scope_provider().is_none());
        assert!(registrar.wires.lock().await.is_empty());
    }

    #[tokio::test]
    async fn declared_code_capabilities_admit_only_those_purposes() {
        use super::super::pipeline::saved_child_scope_provider::SavedChildPurpose;

        let registrar = Arc::new(RecordingRegistrar::new(0x41));
        let tool = code_only_tool(
            PipelineNodeRuntimes::default()
                .with_saved_child_registrar(registrar.clone())
                .with_saved_http_owner(code_only_owner(true, true, true)),
        );
        let (lineage, static_thread) = observed_code_call(&tool).await;
        let runtimes = tool.bind_durable_http_scope(
            tool.runtimes.clone(),
            "inv-1",
            "e1:root",
            &static_thread,
            &lineage,
            None,
        );
        let provider = runtimes.saved_child_scope_provider().unwrap();
        for allowed in [
            SavedChildPurpose::CodeRecovery,
            SavedChildPurpose::CodeDebug,
            SavedChildPurpose::CodeWorkspace,
            SavedChildPurpose::PlatformBroker,
        ] {
            provider
                .for_visit(&static_thread, "tidy", allowed)
                .await
                .expect("declared code purpose admitted");
        }
        for denied in [SavedChildPurpose::NestedHttp, SavedChildPurpose::NestedDb] {
            assert!(
                provider
                    .for_visit(&static_thread, "tidy", denied)
                    .await
                    .is_err()
            );
        }
    }

    /// Checks only that `durable_unsupported()` / `durable_tool_refusal()` are
    /// lifted and that tools with Agent, static-interrupt, composition, and
    /// ordinary-scope shapes construct cleanly; it does not execute them.
    #[test]
    fn durable_unsupported_lifts_agent_static_composition_and_ordinary() {
        const AGENT_PIPELINE: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: a
nodes:
  - id: a
    type: agent
    tool: helper
    input_mapping:
      task: {type: variable, value: input}
    output: [out]
    transition: END
";
        const STATIC_PIPELINE: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: tidy
interrupt_before: [tidy]
nodes:
  - id: tidy
    type: code
    language: python
    code: {type: fixed, value: '1'}
    output: [out]
    transition: END
";
        let make = |yaml: &str, runtimes: PipelineNodeRuntimes| {
            let (_tx, rx) = super::super::graph::pipeline_node_event_channel();
            ApplicationPipelineTool::new(
                "elitea_agent_cd32b1eeb3b4f994b98885d4".to_owned(),
                "test".to_owned(),
                PipelineDefinition::from_yaml(yaml).unwrap(),
                runtimes,
                rx,
                PipelineToolParentBinding {
                    conversation_thread_id: "e1:root".to_owned(),
                    event_sender: None,
                    resume: None,
                    tool_journals: None,
                    under_graph_root: false,
                    orchestrator_launch: None,
                    root_tool_pipelines: None,
                    dispatch_abort: None,
                },
                Some([0x55; 32]),
            )
        };

        assert!(!ApplicationPipelineTool::durable_unsupported());
        assert_eq!(PipelineDefinition::durable_tool_refusal(), None);

        let code_tool = make(CODE_ONLY_PIPELINE, PipelineNodeRuntimes::default());
        assert!(code_tool.definition.has_code_nodes());
        let agent_tool = make(AGENT_PIPELINE, PipelineNodeRuntimes::default());
        assert!(agent_tool.definition.has_application_nodes());
        let static_tool = make(STATIC_PIPELINE, PipelineNodeRuntimes::default());
        assert!(static_tool.definition.has_static_interrupts());

        let child_def = PipelineDefinition::from_yaml(CODE_ONLY_PIPELINE).unwrap();
        let composed_runtimes = PipelineNodeRuntimes::default()
            .with_composition_definitions(BTreeMap::from([("child".to_owned(), child_def)]));
        let composed_tool = make(CODE_ONLY_PIPELINE, composed_runtimes);
        assert!(
            composed_tool
                .runtimes
                .composition_definitions()
                .is_some_and(|defs| defs.contains_key("child"))
        );

        let mut registry =
            super::super::pipeline::scoped_applications::PipelineApplicationScopeRegistry::default(
            );
        let agent_def = PipelineDefinition::from_yaml(AGENT_PIPELINE).unwrap();
        registry
            .register_scope(String::new(), &agent_def, None)
            .unwrap();
        let projection = Arc::new(super::super::session::ApplicationRuntimeProjection::default());
        let _ = registry
            .bind_application(
                "",
                "a",
                projection,
                super::super::graph::pipeline_node_event_channel().0,
                None,
                None,
            )
            .unwrap();
        let ordinary_runtimes =
            PipelineNodeRuntimes::default().with_application_scopes(Arc::new(registry));
        let ordinary_tool = make(CODE_ONLY_PIPELINE, ordinary_runtimes);
        assert!(ordinary_tool.runtimes.application_scopes().is_some());
    }

    const NON_TERMINAL_ERROR_END_PIPELINE: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: step
interrupt_after: [step]
nodes:
  - id: step
    type: state_modifier
    template: '{{ input }}'
    input: [input]
    output: [out]
    transition: finalize
    settings:
      on_error: error_output
      error_transition: END
  - id: finalize
    type: state_modifier
    template: '{{ out }}'
    input: [out]
    output: [out]
    transition: END
";

    const BEFORE_ONLY_PIPELINE: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: done
interrupt_before: [done]
nodes:
  - id: done
    type: state_modifier
    template: '{{ input }}'
    input: [input]
    output: [out]
    transition: END
";

    #[test]
    fn terminal_static_after_and_pt1_printer_pause_helpers() {
        const TERMINAL_AFTER_PIPELINE: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: done
interrupt_after: [done]
nodes:
  - id: done
    type: state_modifier
    template: '{{ input }}'
    input: [input]
    output: [out]
    transition: END
";
        const BRANCHING_AFTER_PIPELINE: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: choose
interrupt_after: [branch_b]
nodes:
  - id: choose
    type: router
    condition: '{{ input }}'
    routes: [branch_a, branch_b]
    default_output: END
    input: [input]
  - id: branch_a
    type: state_modifier
    template: '{{ input }}'
    input: [input]
    output: [out]
    transition: END
  - id: branch_b
    type: state_modifier
    template: '{{ input }}'
    input: [input]
    output: [out]
    transition: END
";
        let terminal_def = PipelineDefinition::from_yaml(TERMINAL_AFTER_PIPELINE).unwrap();
        let uncompleted = Checkpoint::new("t1", std::collections::HashMap::new(), 1, vec![]);
        assert!(is_terminal_static_after_pause(&terminal_def, &uncompleted));

        let mut wrong_marker = Checkpoint::new("t1", std::collections::HashMap::new(), 1, vec![]);
        wrong_marker
            .metadata
            .insert(DURABLE_COMPLETED_METADATA_KEY.to_owned(), json!(false));
        assert!(is_terminal_static_after_pause(&terminal_def, &wrong_marker));

        let mut completed = Checkpoint::new("t1", std::collections::HashMap::new(), 2, vec![]);
        completed
            .metadata
            .insert(DURABLE_COMPLETED_METADATA_KEY.to_owned(), json!(true));
        assert!(!is_terminal_static_after_pause(&terminal_def, &completed));

        let branching_def = PipelineDefinition::from_yaml(BRANCHING_AFTER_PIPELINE).unwrap();
        let mut completed_branch_a =
            Checkpoint::new("t1", std::collections::HashMap::new(), 2, vec![]);
        completed_branch_a
            .metadata
            .insert(DURABLE_COMPLETED_METADATA_KEY.to_owned(), json!(true));
        assert!(!is_terminal_static_after_pause(
            &branching_def,
            &completed_branch_a
        ));

        let error_end_def = PipelineDefinition::from_yaml(NON_TERMINAL_ERROR_END_PIPELINE).unwrap();
        assert!(error_end_def.has_static_after());
        assert!(is_terminal_static_after_pause(&error_end_def, &uncompleted));
        let before_only_def = PipelineDefinition::from_yaml(BEFORE_ONLY_PIPELINE).unwrap();
        assert!(!before_only_def.has_static_after());
        assert!(!is_terminal_static_after_pause(
            &before_only_def,
            &uncompleted
        ));

        let plain_def = PipelineDefinition::from_yaml(CODE_ONLY_PIPELINE).unwrap();
        assert!(!plain_def.has_static_after());
        assert!(!is_terminal_static_after_pause(
            &plain_def,
            &Checkpoint::new("t1", std::collections::HashMap::new(), 1, vec![])
        ));
    }

    #[test]
    fn binds_printer_pauses_accepts_pt1_and_static_threads_only() {
        let plain_def = PipelineDefinition::from_yaml(CODE_ONLY_PIPELINE).unwrap();
        // Durable `/pt1:` threads bind Printer pauses (unless under a graph root).
        let (_tx, rx) = super::super::graph::pipeline_node_event_channel();
        let tool = ApplicationPipelineTool::new(
            "elitea_agent_cd32b1eeb3b4f994b98885d4".to_owned(),
            "test".to_owned(),
            plain_def,
            PipelineNodeRuntimes::default(),
            rx,
            PipelineToolParentBinding {
                conversation_thread_id: "e1:root".to_owned(),
                event_sender: None,
                resume: None,
                tool_journals: None,
                under_graph_root: false,
                orchestrator_launch: None,
                root_tool_pipelines: None,
                dispatch_abort: None,
            },
            Some([0x55; 32]),
        );
        assert!(tool.binds_printer_pauses("m1/a1/pt1:abc"));
        assert!(tool.binds_printer_pauses("c1/static-v1:abc"));
        assert!(tool.binds_printer_pauses("e1:root/orch-v1:abc"));
        assert!(!tool.binds_printer_pauses("c1/plain"));
    }

    #[test]
    fn preserve_writer_not_current_keeps_typed_fence_loss_only() {
        let wrapped = adk_rust::AdkError::new(
            adk_rust::ErrorComponent::Graph,
            adk_rust::ErrorCategory::Internal,
            "graph.node_execution_failed",
            "Node 'inner' execution failed: Checkpoint error: checkpoint.writer_not_current: superseded",
        );
        assert_eq!(
            preserve_writer_not_current(wrapped).code,
            super::super::graph::fanout_control::WRITER_NOT_CURRENT_CODE
        );
        let checkpoint = adk_rust::AdkError::new(
            adk_rust::ErrorComponent::Graph,
            adk_rust::ErrorCategory::Internal,
            "graph.checkpoint",
            "Checkpoint error: checkpoint.writer_not_current: superseded",
        );
        assert_eq!(
            preserve_writer_not_current(checkpoint).code,
            super::super::graph::fanout_control::WRITER_NOT_CURRENT_CODE
        );
        assert_eq!(
            preserve_writer_not_current(writer_not_current_error()).code,
            super::super::graph::fanout_control::WRITER_NOT_CURRENT_CODE
        );
        let other = adk_rust::AdkError::new(
            adk_rust::ErrorComponent::Graph,
            adk_rust::ErrorCategory::Internal,
            "graph.node_execution_failed",
            "Node 'inner' execution failed: unrelated error",
        );
        assert_eq!(
            preserve_writer_not_current(other).code,
            "graph.node_execution_failed"
        );
    }
}
