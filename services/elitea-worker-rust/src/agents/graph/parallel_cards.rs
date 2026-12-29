//! Per-interrupt cards of a fan-out child that owns a saved pipeline
//! (2a-2 task 7; contract §4, design §5.1).
//!
//! A child's pause lives on its own checkpoint, so the card is proven against
//! that checkpoint, never against the session tail or the root thread's
//! naming. The child's pause is replayed as the exact interrupt event the
//! root graph agent would publish for it, under a fan-out author and an
//! invocation id derived from the frozen child thread, and fed to the same
//! typed bindings and resolvers the root path uses. The interrupt id is
//! therefore a pure function of `(child thread, the child's paused checkpoint,
//! the pause data)` and survives restarts and continuations.
//!
//! Kinds: `hitl_node` (a HITL node, or an authored static pause continued with
//! text), `tool_guard`, `ask_user` and `delegated_auth`. A saved Agent child
//! raises its cards through its own nested Application pause; those decisions
//! need the Application decision registry, so its pause fails typed here.

use adk_rust::graph::interrupt::{GraphInterruptPayload, INTERRUPT_METADATA_KEY};
use adk_rust::graph::{GraphError, State};
use adk_rust::{Content, Event};
use elitea_agent_runtime::graph::fanout::identity::member_call_id;

use super::parallel::{ParallelBranchPause, ParallelDecision, ParallelPauseCard};
use super::printer::PrinterPauseCatalog;
use super::resume::{
    PipelineHitlDecision, PipelineMcpAuthorizationContinuation, PipelineResumeError,
    PipelineToolDecision,
};
use super::static_pause::{
    StaticPauseCatalog, fanout_printer_pause_id, fanout_printer_resume, fanout_static_pause_id,
    fanout_static_resume,
};
use crate::agents::events::{
    NestedPipelineCheckpoint, pipeline_clarifying_event_binding, pipeline_hitl_event_binding,
    pipeline_mcp_auth_event_binding, pipeline_printer_event_binding, pipeline_tool_event_binding,
};

/// The author of a replayed child pause; no session ever holds it.
const FANOUT_CHILD_AUTHOR: &str = "elitea-fanout-child";

/// The card kinds a fan-out child raises (contract §4 `kind`).
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum FanoutCardKind {
    ToolGuard,
    HitlNode,
    /// An authored `interrupt_before`/`interrupt_after` pause: `continue` only.
    StaticPause,
    /// A `Printer` pause inside a saved child pipeline: `continue` only.
    PrinterPause,
    AskUser,
    DelegatedAuth,
}

impl FanoutCardKind {
    /// The decision actions this kind accepts (contract §4).
    #[must_use]
    pub(crate) fn accepts(self, action: &str) -> bool {
        match self {
            Self::ToolGuard => matches!(action, "approve" | "reject" | "block_with_comment"),
            Self::HitlNode => {
                matches!(action, "approve" | "reject" | "edit" | "block_with_comment")
            }
            Self::StaticPause | Self::PrinterPause => action == "continue",
            Self::AskUser => action == "answer",
            Self::DelegatedAuth => matches!(action, "authorize" | "skip"),
        }
    }
}

/// One proven card of a child pause.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct FanoutCard {
    pub(crate) kind: FanoutCardKind,
    pub(crate) card: ParallelPauseCard,
}

/// The child's pause as the root graph agent would publish it.
fn pause_event(pause: &ParallelBranchPause) -> Event {
    let mut event = Event::new(format!("fanout:{}", member_call_id(&pause.thread_id)));
    FANOUT_CHILD_AUTHOR.clone_into(&mut event.author);
    event.set_content(Content::new("assistant").with_text(pause.interrupt.to_string()));
    event.provider_metadata.insert(
        INTERRUPT_METADATA_KEY.to_owned(),
        GraphInterruptPayload::new(&pause.interrupt, &pause.thread_id, &pause.checkpoint_id)
            .to_metadata_value(),
    );
    event
}

fn card(kind: FanoutCardKind, interrupt_id: &str, tool_call_id: &str) -> FanoutCard {
    FanoutCard {
        kind,
        card: ParallelPauseCard {
            interrupt_id: interrupt_id.to_owned(),
            tool_call_id: tool_call_id.to_owned(),
        },
    }
}

/// FU-246 / Track D2a: decode the single proven card a saved Agent member's
/// pause carries (`fanout_cards` length 1, matching its single `interrupt_id`).
/// Covers `ToolGuard`, `AskUser`, `HitlNode`, `StaticPause`, and `PrinterPause`.
fn application_member_card(
    pause: &ParallelBranchPause,
) -> Option<(
    FanoutCardKind,
    ParallelPauseCard,
    crate::agents::graph::fanout_frames::FanoutCardParts,
)> {
    let adk_rust::graph::interrupt::Interrupt::Dynamic {
        data: Some(data), ..
    } = &pause.interrupt
    else {
        return None;
    };
    if data
        .get("schema_revision")
        .and_then(serde_json::Value::as_str)
        != Some(crate::agents::graph::PIPELINE_APPLICATION_HITL_SCHEMA)
    {
        return None;
    }
    let [raw_card] = data.get("fanout_cards")?.as_array()?.as_slice() else {
        return None;
    };
    let [id_value] = data.get("interrupt_ids")?.as_array()?.as_slice() else {
        return None;
    };
    let expected_id = id_value.as_str()?;
    let (kind, interrupt_id, tool_call_id, parts) =
        crate::agents::events::fanout_member_card_parts(raw_card)?;
    if interrupt_id != expected_id {
        return None;
    }
    let kind = match (kind, parts.display.guardrail_type) {
        (crate::agents::graph::fanout_frames::CardKind::ToolGuard, _) => FanoutCardKind::ToolGuard,
        (crate::agents::graph::fanout_frames::CardKind::AskUser, _) => FanoutCardKind::AskUser,
        (crate::agents::graph::fanout_frames::CardKind::HitlNode, "pipeline_hitl") => {
            FanoutCardKind::HitlNode
        }
        (crate::agents::graph::fanout_frames::CardKind::HitlNode, "pipeline_static") => {
            if interrupt_id.starts_with("pipeline-printer:") {
                FanoutCardKind::PrinterPause
            } else {
                FanoutCardKind::StaticPause
            }
        }
        _ => return None,
    };
    Some((
        kind,
        ParallelPauseCard {
            interrupt_id,
            tool_call_id,
        },
        parts,
    ))
}

/// Whether the child's pause is a saved Agent member's own carded pause,
/// resumed through the Agent's nested decision registry, not the bindings here.
pub(crate) fn is_application_member_pause(pause: &ParallelBranchPause) -> bool {
    application_member_card(pause).is_some()
}

/// Inner fan-out cards carried by a nested `FANOUT_PARKED_SCHEMA` branch pause,
/// preserving the inner runner's minted `interrupt_key` values verbatim.
/// Recognizes both direct nested `Parallel`/`Map` pauses and `/pt1:` tool
/// pipeline pauses relayed via `PIPELINE_APPLICATION_HITL_SCHEMA`.
/// Returns `None` for any non-fan-out pause.
pub(crate) fn nested_fanout_cards(
    pause: &ParallelBranchPause,
) -> Option<Vec<elitea_agent_runtime::graph::fanout::apply::CardIdentity>> {
    let adk_rust::graph::interrupt::Interrupt::Dynamic {
        data: Some(data), ..
    } = &pause.interrupt
    else {
        return None;
    };
    let mut current = data;
    while let Some(inner) = current
        .get("subgraph")
        .is_some()
        .then(|| current.get("data"))
        .flatten()
    {
        current = inner;
    }
    let items = if current.get("schema").and_then(serde_json::Value::as_str)
        == Some(super::parallel::FANOUT_PARKED_SCHEMA)
    {
        current.get("pending")?.as_array()?
    } else if current
        .get("schema_revision")
        .and_then(serde_json::Value::as_str)
        == Some(crate::agents::graph::PIPELINE_APPLICATION_HITL_SCHEMA)
    {
        let fanout_cards = current.get("fanout_cards")?.as_array()?;
        if fanout_cards.is_empty()
            || !fanout_cards.iter().all(|entry| {
                entry.get("schema").and_then(serde_json::Value::as_str)
                    == Some(super::parallel::FANOUT_PARKED_SCHEMA)
            })
        {
            return None;
        }
        fanout_cards
    } else {
        return None;
    };
    if items.is_empty()
        || items.len() > elitea_agent_runtime::graph::fanout_budget::MAX_OPEN_INTERRUPTS
    {
        return None;
    }
    let mut cards = Vec::with_capacity(items.len());
    for entry in items {
        let interrupt_key = entry.get("interrupt_key")?.as_str()?;
        let interrupt_id = entry.get("interrupt_id")?.as_str()?;
        if interrupt_key.is_empty() || interrupt_id.is_empty() {
            return None;
        }
        cards.push(elitea_agent_runtime::graph::fanout::apply::CardIdentity {
            interrupt_key: interrupt_key.to_owned(),
            interrupt_id: interrupt_id.to_owned(),
            child_paused_checkpoint_id: pause.checkpoint_id.clone(),
        });
    }
    Some(cards)
}

/// Whether `pause` belongs to a nested `FANOUT_PARKED_SCHEMA` occurrence.
pub(crate) fn is_nested_fanout_pause(pause: &ParallelBranchPause) -> bool {
    nested_fanout_cards(pause).is_some()
}

/// Whether `pause` is a durable `/pt1:` tool pipeline fan-out pause relayed
/// via `PIPELINE_APPLICATION_HITL_SCHEMA` (as opposed to a direct saved child
/// `Pipeline` `FANOUT_PARKED_SCHEMA` pause).
pub(crate) fn is_nested_fanout_tool_pause(pause: &ParallelBranchPause) -> bool {
    let adk_rust::graph::interrupt::Interrupt::Dynamic {
        data: Some(data), ..
    } = &pause.interrupt
    else {
        return false;
    };
    let mut current = data;
    while let Some(inner) = current
        .get("subgraph")
        .is_some()
        .then(|| current.get("data"))
        .flatten()
    {
        current = inner;
    }
    current
        .get("schema_revision")
        .and_then(serde_json::Value::as_str)
        == Some(crate::agents::graph::PIPELINE_APPLICATION_HITL_SCHEMA)
        && is_nested_fanout_pause(pause)
}

fn required_route_field<'a>(
    entry: &'a serde_json::Value,
    key: &str,
) -> Result<&'a str, GraphError> {
    entry
        .get(key)
        .and_then(serde_json::Value::as_str)
        .filter(|value| {
            !value.is_empty() && value.len() <= 512 && !value.chars().any(char::is_control)
        })
        .ok_or_else(|| {
            fanout_card_error(
                "graph.parallel.pause_unproved",
                "a nested fan-out tool route field is missing or invalid",
            )
        })
}

/// Extract and validate `(application_call_id, routes)` from a durable `/pt1:`
/// tool pipeline pause relayed via `PIPELINE_APPLICATION_HITL_SCHEMA`.
pub(crate) fn nested_fanout_tool_routes(
    pause: &ParallelBranchPause,
) -> Result<
    (
        String,
        Vec<crate::agents::application_tools::NestedFanoutToolRoute>,
    ),
    GraphError,
> {
    let adk_rust::graph::interrupt::Interrupt::Dynamic {
        data: Some(data), ..
    } = &pause.interrupt
    else {
        return Err(fanout_card_error(
            "graph.parallel.pause_unproved",
            "the branch pause carries no nested fan-out payload",
        ));
    };
    let mut current = data;
    while let Some(inner) = current
        .get("subgraph")
        .is_some()
        .then(|| current.get("data"))
        .flatten()
    {
        current = inner;
    }
    if current
        .get("schema_revision")
        .and_then(serde_json::Value::as_str)
        != Some(crate::agents::graph::PIPELINE_APPLICATION_HITL_SCHEMA)
    {
        return Err(fanout_card_error(
            "graph.parallel.pause_unproved",
            "the branch pause is not an application fan-out pause",
        ));
    }
    let application_call_id = required_route_field(current, "application_call_id")?.to_owned();
    let fanout_cards = current
        .get("fanout_cards")
        .and_then(serde_json::Value::as_array)
        .filter(|cards| {
            !cards.is_empty()
                && cards.len() <= elitea_agent_runtime::graph::fanout_budget::MAX_OPEN_INTERRUPTS
        })
        .ok_or_else(|| {
            fanout_card_error(
                "graph.parallel.pause_unproved",
                "the nested fan-out pause carries no bounded cards",
            )
        })?;
    let mut seen_ids = std::collections::BTreeSet::new();
    let mut routes = Vec::with_capacity(fanout_cards.len());
    for entry in fanout_cards {
        if entry.get("schema").and_then(serde_json::Value::as_str)
            != Some(super::parallel::FANOUT_PARKED_SCHEMA)
        {
            return Err(fanout_card_error(
                "graph.parallel.pause_unproved",
                "a nested fan-out card has an unexpected schema",
            ));
        }
        let interrupt_id = required_route_field(entry, "interrupt_id")?.to_owned();
        if !seen_ids.insert(interrupt_id.clone()) {
            return Err(fanout_card_error(
                "graph.parallel.pause_unproved",
                "a nested fan-out pause contains duplicate interrupt ids",
            ));
        }
        routes.push(crate::agents::application_tools::NestedFanoutToolRoute {
            container_invocation_id: required_route_field(entry, "container_invocation_id")?
                .to_owned(),
            parent_call_id: required_route_field(entry, "parent_call_id")?.to_owned(),
            branch: required_route_field(entry, "branch")?.to_owned(),
            thread_id: required_route_field(entry, "thread_id")?.to_owned(),
            interrupt_id,
        });
    }
    Ok((application_call_id, routes))
}

/// The nested pipeline checkpoints (thread, checkpoint) a pipeline child's
/// pause names, down to its paused node. Empty for any other pause.
pub(crate) fn nested_pause_checkpoints(pause: &ParallelBranchPause) -> Vec<(String, String)> {
    let pairs = |nested: &[NestedPipelineCheckpoint]| {
        nested
            .iter()
            .map(|nested| {
                (
                    nested.thread_id().to_owned(),
                    nested.checkpoint_id().to_owned(),
                )
            })
            .collect()
    };
    let event = pause_event(pause);
    let thread = pause.thread_id.as_str();
    if let Ok(binding) = pipeline_hitl_event_binding(&event, FANOUT_CHILD_AUTHOR, thread) {
        return pairs(binding.nested_checkpoints());
    }
    if let Ok(binding) = pipeline_tool_event_binding(&event, FANOUT_CHILD_AUTHOR, thread) {
        return pairs(binding.nested_checkpoints());
    }
    if let Ok(binding) = pipeline_clarifying_event_binding(&event, FANOUT_CHILD_AUTHOR, thread) {
        return pairs(binding.nested_checkpoints());
    }
    if let Ok(binding) = pipeline_mcp_auth_event_binding(&event, FANOUT_CHILD_AUTHOR, thread) {
        return pairs(binding.nested_checkpoints());
    }
    if let Ok(binding) = pipeline_printer_event_binding(&event, FANOUT_CHILD_AUTHOR, thread) {
        return pairs(binding.nested_checkpoints());
    }
    Vec::new()
}

/// FU-250: the MCP server a child's delegated sign-in pause is for.
pub(crate) fn delegated_auth_server(pause: &ParallelBranchPause) -> Option<String> {
    let event = pause_event(pause);
    pipeline_mcp_auth_event_binding(&event, FANOUT_CHILD_AUTHOR, &pause.thread_id)
        .ok()
        .map(|binding| binding.server_url().to_owned())
}

/// Classify and bind the child's pause. Exactly one typed binding accepts
/// a given pause shape; anything else is refused typed.
pub(crate) fn child_card(pause: &ParallelBranchPause) -> Result<FanoutCard, GraphError> {
    if let Some((kind, card, _)) = application_member_card(pause) {
        return Ok(FanoutCard { kind, card });
    }
    let event = pause_event(pause);
    let thread = pause.thread_id.as_str();
    if let Ok(binding) = pipeline_hitl_event_binding(&event, FANOUT_CHILD_AUTHOR, thread) {
        return Ok(card(FanoutCardKind::HitlNode, binding.interrupt_id(), ""));
    }
    if let Ok(binding) = pipeline_tool_event_binding(&event, FANOUT_CHILD_AUTHOR, thread) {
        return Ok(card(
            FanoutCardKind::ToolGuard,
            binding.interrupt_id(),
            binding.tool_call_id(),
        ));
    }
    if let Ok(binding) = pipeline_clarifying_event_binding(&event, FANOUT_CHILD_AUTHOR, thread) {
        return Ok(card(
            FanoutCardKind::AskUser,
            binding.interrupt_id(),
            binding.tool_call_id(),
        ));
    }
    if let Ok(binding) = pipeline_mcp_auth_event_binding(&event, FANOUT_CHILD_AUTHOR, thread) {
        return Ok(card(
            FanoutCardKind::DelegatedAuth,
            binding.interrupt_id(),
            binding.tool_call_id(),
        ));
    }
    if let Some(pause_id) = fanout_static_pause_id(&event, FANOUT_CHILD_AUTHOR, thread) {
        return Ok(card(FanoutCardKind::StaticPause, &pause_id, ""));
    }
    if let Some(pause_id) = fanout_printer_pause_id(&event, FANOUT_CHILD_AUTHOR, thread) {
        return Ok(card(FanoutCardKind::PrinterPause, &pause_id, ""));
    }
    Err(fanout_card_error(
        "graph.parallel.pause_unproved",
        "the branch pause has no child checkpoint proof",
    ))
}

/// The card frame parts of the child's pause: its kind, actions, display and
/// the digest of its private pending object (contract §4).
pub(crate) fn card_parts(
    pause: &ParallelBranchPause,
) -> Result<crate::agents::graph::fanout_frames::FanoutCardParts, GraphError> {
    if let Some((_, _, parts)) = application_member_card(pause) {
        return Ok(parts);
    }
    let event = pause_event(pause);
    crate::agents::events::fanout_card_parts(&event, FANOUT_CHILD_AUTHOR, &pause.thread_id).map_err(
        |_| {
            fanout_card_error(
                "graph.parallel.pause_unproved",
                "the branch pause cannot be shown as a card",
            )
        },
    )
}

/// Resume controls for exactly this child's decision, proven against the
/// child's own checkpoints. `catalog` and `printer_catalog` are the child
/// participant's authored static and Printer pause catalogs.
pub(crate) async fn child_resume(
    pause: &ParallelBranchPause,
    catalog: Option<&StaticPauseCatalog>,
    printer_catalog: Option<&PrinterPauseCatalog>,
    decisions: &[ParallelDecision],
) -> Result<State, GraphError> {
    let [decision] = decisions else {
        // One child pause holds one card: one resume carries one decision.
        return Err(fanout_card_error(
            "graph.parallel.invalid_decision",
            "a pipeline child pause takes exactly one decision",
        ));
    };
    let proven = child_card(pause)?;
    if decision.interrupt_id != proven.card.interrupt_id
        || decision.tool_call_id != proven.card.tool_call_id
    {
        return Err(fanout_card_error(
            "graph.parallel.stale_decision",
            "the decision does not answer the child's current pause",
        ));
    }
    if !proven.kind.accepts(&decision.action) {
        return Err(fanout_card_error(
            "graph.parallel.invalid_decision",
            "the decision action is not offered by this card",
        ));
    }
    let event = pause_event(pause);
    let checkpointer = pause.checkpointer.as_ref();
    let thread = pause.thread_id.as_str();
    let id = proven.card.interrupt_id.as_str();
    let call = proven.card.tool_call_id.as_str();
    let resumed = match proven.kind {
        FanoutCardKind::HitlNode => {
            PipelineHitlDecision::fanout(id, &decision.action, &decision.value)
                .map_err(resume_error)?
                .resolve_event(&event, checkpointer, FANOUT_CHILD_AUTHOR, thread)
                .await
        }
        FanoutCardKind::ToolGuard | FanoutCardKind::AskUser => {
            PipelineToolDecision::fanout(id, call, &decision.action, &decision.value)
                .map_err(resume_error)?
                .resolve_event(&event, checkpointer, FANOUT_CHILD_AUTHOR, thread)
                .await
        }
        FanoutCardKind::DelegatedAuth => {
            // FU-250: an authorize binds exactly the card's server, whose
            // token the run holds (checked before resuming, `run_child`).
            let server = delegated_auth_server(pause).filter(|_| decision.action == "authorize");
            PipelineMcpAuthorizationContinuation::fanout(id, call, &decision.action, server)
                .map_err(resume_error)?
                .resolve_event(&event, checkpointer, FANOUT_CHILD_AUTHOR, thread)
                .await
        }
        FanoutCardKind::StaticPause => {
            let catalog = catalog.ok_or_else(|| {
                fanout_card_error(
                    "graph.parallel.pause_unproved",
                    "the branch has no authored pause catalog",
                )
            })?;
            fanout_static_resume(
                &event,
                checkpointer,
                FANOUT_CHILD_AUTHOR,
                thread,
                catalog,
                id,
                &decision.value,
            )
            .await
        }
        FanoutCardKind::PrinterPause => {
            let printer_catalog = printer_catalog.ok_or_else(|| {
                fanout_card_error(
                    "graph.parallel.pause_unproved",
                    "the branch has no Printer pause catalog",
                )
            })?;
            fanout_printer_resume(
                &event,
                checkpointer,
                FANOUT_CHILD_AUTHOR,
                thread,
                printer_catalog,
                id,
                &decision.value,
            )
            .await
        }
    };
    Ok(resumed.map_err(resume_error)?.into_state())
}

#[allow(clippy::needless_pass_by_value)] // Shaped for `map_err`.
fn resume_error(error: PipelineResumeError) -> GraphError {
    GraphError::NodeExecutionFailed {
        node: "parallel".to_owned(),
        message: format!(
            "graph.parallel.decision_refused: the child pause refused the decision ({})",
            error.code().as_str()
        ),
    }
}

fn fanout_card_error(code: &str, message: &str) -> GraphError {
    GraphError::NodeExecutionFailed {
        node: "parallel".to_owned(),
        message: format!("{code}: {message}"),
    }
}
