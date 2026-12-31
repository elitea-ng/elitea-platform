//! FU-291: the durable threads of the saved pipelines a fan-out member's
//! Agent calls as tools.
//!
//! A pipeline tool call inside a member runs its graph on a thread `NT` that
//! is a pure function of the member Agent node's own thread `A` (the
//! activation receipt's thread) and the call's lineage (the batch, ordinal,
//! call id, tool name and arguments digest the coordinator captured from the
//! durable model event). Replay re-emits the stored batch (C2), so takeover,
//! reclaim and a generation bump all re-derive the same `NT`.
//!
//! The name grants nothing. A thread is admitted only through the member's
//! own fenced checkpointer family ([`ToolPipelineAdmission`]), which activates
//! the writer under the member's exact claim before the nested graph's first
//! effect and then registers it in the member's [`ToolPipelineThreads`]. That
//! registry is the one object the checkpointer admits into and the member's
//! event projector reads from (C1): the projector admits an event's thread only
//! by re-deriving it from the event's lineage receipt and the receipt's Agent
//! thread, and only when that exact thread is registered for that Agent.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::{Arc, RwLock};

use adk_rust::Event;
use adk_rust::graph::{Checkpointer, GraphError};
use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use ring::digest;
use serde::{Deserialize, Serialize};

use super::node_recovery_runtime::NodeRecoveryFactory;
use crate::agents::application_pipeline::PipelineToolCallLineage;
use crate::agents::events::DESCENDANT_CHECKPOINT_THREAD_KEY;
use elitea_agent_runtime::graph::fanout::run_budget::{RunFanoutBudget, ThreadReservationGuard};

/// D3 (a): at most this many nested pipeline calls per fan-out member, the
/// maximum of one replayed call batch.
pub(crate) const MAX_TOOL_PIPELINE_THREADS_PER_MEMBER: usize = 8;
/// A nested thread name, checked before any activation.
pub(crate) const MAX_TOOL_PIPELINE_THREAD_BYTES: usize = 1024;
/// The private receipt stamped on every event a durable nested pipeline sends.
pub(crate) const DURABLE_TOOL_THREAD_METADATA_KEY: &str = "elitea.pipeline.durable-tool-thread.v1";
/// Inner durable pipeline receipts chained beneath the outermost receipt (outer -> inner).
pub(crate) const DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY: &str =
    "elitea.pipeline.durable-tool-thread-chain.v1";
/// Maximum inductive `/pt1:` nesting depth, aligned with `MAX_PIPELINE_COMPOSITION_DEPTH`.
pub(crate) const MAX_TOOL_PIPELINE_DEPTH: usize =
    crate::agents::pipeline::composition::MAX_PIPELINE_COMPOSITION_DEPTH;
/// Maximum admitted `/orch-v1:` agent threads held on a single root registry.
const MAX_ORCH_AGENT_THREADS: usize = 64;
const THREAD_DOMAIN: &[u8] = b"elitea.pipeline.tool-thread.v1\0";
pub(crate) const THREAD_SEGMENT: &str = "/pt1:";
/// FU-291 review B: the member's ledger of its admitted nested threads,
/// `<member>/pt1=ledger`. `=` is no graph-id byte and the name holds no
/// `/pt1:`, so it is neither an admitted path nor a nested thread.
pub(crate) const TOOL_LEDGER_SEGMENT: &str = "/pt1=ledger";
/// The ledger row's state key: admitted nested threads in order, each with
/// its definition digest and optional sorted relative descendant paths (omitted
/// on single-thread entries for rolling compatibility with pre-D2a workers).
pub(crate) const TOOL_LEDGER_KEY: &str = "elitea.pipeline.tool-threads.v2";
/// Prefix shared by every tool-thread ledger schema version; any key sharing
/// this prefix other than [`TOOL_LEDGER_KEY`] is refused as corrupt.
pub(crate) const TOOL_LEDGER_KEY_PREFIX: &str = "elitea.pipeline.tool-threads.";
/// The FU-291 ledger key, before the stamp: a row holding it is refused.
#[cfg(test)]
pub(crate) const TOOL_LEDGER_KEY_UNSTAMPED: &str = "elitea.pipeline.tool-threads.v1";
const MAX_RECEIPT_BYTES: usize = 4096;
const MAX_RECEIPT_CHAIN_BYTES: usize = 16 * 1024;
/// The stable code of a refused admission the model reads as a tool error.
pub(crate) const TOOL_PIPELINE_LIMIT_CODE: &str = "pipeline.tool_thread_limit";
/// The member's shared thread total (`MAX_CHILD_THREADS`) is reached.
pub(crate) const TOOL_PIPELINE_TOTAL_LIMIT_CODE: &str = "pipeline.tool_thread_total_limit";
const TOOL_PIPELINE_SCOPE_CODE: &str = "pipeline.tool_thread_invalid";

fn scope_error(detail: &str) -> GraphError {
    GraphError::CheckpointError(format!("{TOOL_PIPELINE_SCOPE_CODE}: {detail}"))
}

fn limit_error() -> GraphError {
    GraphError::CheckpointError(format!(
        "{TOOL_PIPELINE_LIMIT_CODE}: a fan-out member runs at most \
         {MAX_TOOL_PIPELINE_THREADS_PER_MEMBER} saved pipeline calls"
    ))
}

fn total_limit_error() -> GraphError {
    GraphError::CheckpointError(format!(
        "{TOOL_PIPELINE_TOTAL_LIMIT_CODE}: a fan-out member holds at most {} threads in all",
        super::fanout_budget::MAX_CHILD_THREADS
    ))
}

fn coded(error: &GraphError, code: &str) -> bool {
    matches!(error, GraphError::CheckpointError(message)
        if message.strip_prefix(code).is_some_and(|rest| rest.starts_with(':')))
}

/// Whether `error` is a refusal of the admission bounds (D3, or the member's
/// shared total), returned to the model as a tool error, never a dependency
/// failure.
pub(crate) fn is_tool_pipeline_limit(error: &GraphError) -> bool {
    coded(error, TOOL_PIPELINE_LIMIT_CODE) || is_tool_pipeline_total_limit(error)
}

/// Whether `error` is the member's shared thread total (review 5).
pub(crate) fn is_tool_pipeline_total_limit(error: &GraphError) -> bool {
    coded(error, TOOL_PIPELINE_TOTAL_LIMIT_CODE)
}

/// This module's own code carried by `error`, for an operator log line.
pub(crate) fn tool_pipeline_error_code(error: &GraphError) -> Option<&'static str> {
    [
        TOOL_PIPELINE_LIMIT_CODE,
        TOOL_PIPELINE_TOTAL_LIMIT_CODE,
        TOOL_PIPELINE_SCOPE_CODE,
    ]
    .into_iter()
    .find(|code| coded(error, code))
}

fn valid_descendant_rel_path(path: &str) -> bool {
    if path.is_empty() || path.len() > MAX_TOOL_PIPELINE_THREAD_BYTES {
        return false;
    }
    let parts: Vec<&str> = path.split('/').collect();
    parts.len() <= MAX_TOOL_PIPELINE_DEPTH
        && parts.iter().all(|part| {
            !part.is_empty()
                && !matches!(*part, "." | "..")
                && part.len() <= 128
                && part.bytes().all(|byte| {
                    byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'-' | b'.' | b':')
                })
        })
}

/// Number of `/`-separated tiers beneath `root` (e.g. `m1/a1/pt1:h` beneath `m1` -> 2).
pub(crate) fn relative_tier_depth(root: &str, thread: &str) -> Option<usize> {
    thread
        .strip_prefix(root)
        .and_then(|rest| rest.strip_prefix('/'))
        .filter(|rel| !rel.is_empty())
        .map(|rel| rel.split('/').count())
}

fn valid_agent_thread(thread: &str) -> bool {
    if thread.is_empty()
        || thread.len() >= MAX_TOOL_PIPELINE_THREAD_BYTES
        || thread.chars().any(char::is_control)
        || thread.contains(TOOL_LEDGER_SEGMENT)
    {
        return false;
    }
    let parts: Vec<&str> = thread.split('/').collect();
    if parts
        .iter()
        .any(|part| part.is_empty() || matches!(*part, "." | ".."))
    {
        return false;
    }
    // A `/pt1:<hash>` thread itself is a pipeline, never an Agent thread; only
    // an admitted inner Agent descendant `<pt1>/<node>` may invoke a nested
    // pipeline tool, bounded by cumulative tier depth <= 6.
    if parts.last().is_some_and(|last| last.starts_with("pt1:")) {
        return false;
    }
    let tier_depth = parts.len().saturating_sub(1);
    tier_depth < MAX_TOOL_PIPELINE_DEPTH
}

/// D-2: the nested thread of one pipeline call by the Agent on `agent_thread`.
/// Pure: it activates nothing and reads no clock.
pub(crate) fn tool_pipeline_thread(
    agent_thread: &str,
    lineage: &PipelineToolCallLineage,
) -> Result<String, GraphError> {
    if !valid_agent_thread(agent_thread) {
        return Err(scope_error("the Agent thread is invalid"));
    }
    lineage
        .validate()
        .map_err(|_| scope_error("the call lineage is invalid"))?;
    // Review B1: an explicit, length-prefixed encoding of the five lineage
    // fields, never a serializer's output, so a later lineage field or rename
    // cannot change the thread of an in-flight call. Pinned by the golden test.
    let (batch, ordinal, call, tool, arguments) = lineage.identity_fields();
    let ordinal = u64::try_from(ordinal)
        .map_err(|_| scope_error("the call lineage is invalid"))?
        .to_be_bytes();
    let mut hash = digest::Context::new(&digest::SHA256);
    hash.update(THREAD_DOMAIN);
    for field in [
        agent_thread.as_bytes(),
        batch.as_bytes(),
        ordinal.as_slice(),
        call.as_bytes(),
        tool.as_bytes(),
        arguments.as_bytes(),
    ] {
        let length =
            u64::try_from(field.len()).map_err(|_| scope_error("the identity is invalid"))?;
        hash.update(&length.to_be_bytes());
        hash.update(field);
    }
    let thread = format!(
        "{agent_thread}{THREAD_SEGMENT}{}",
        URL_SAFE_NO_PAD.encode(hash.finish().as_ref())
    );
    if thread.len() > MAX_TOOL_PIPELINE_THREAD_BYTES {
        return Err(scope_error("the nested thread exceeds its bound"));
    }
    Ok(thread)
}

/// D-6: a durable nested pipeline's visit, a pure function of its thread:
/// its direct nodes' journal identity. Pinned by the golden test.
pub(crate) fn tool_pipeline_visit(thread: &str) -> String {
    let mut digest = digest::Context::new(&digest::SHA256);
    digest.update(b"elitea.pipeline.tool-thread.visit.v1\0");
    digest.update(thread.as_bytes());
    let mut visit = String::with_capacity(64);
    for byte in digest.finish().as_ref() {
        let _ = std::fmt::Write::write_fmt(&mut visit, format_args!("{byte:02x}"));
    }
    visit
}

/// A nested pipeline's thread writer: its checkpoints and its node journals.
pub(crate) trait ToolPipelineWriter: Checkpointer + NodeRecoveryFactory {}
impl<T: Checkpointer + NodeRecoveryFactory> ToolPipelineWriter for T {}

/// One admitted nested thread family, durable before it is registered.
#[derive(Clone)]
pub(crate) struct AdmittedToolPipeline {
    pub(crate) thread_id: String,
    pub(crate) agent_thread: String,
    pub(crate) writer: Arc<dyn ToolPipelineWriter>,
    /// Fan-out checkpoint authority backed by the same admitted family and
    /// run budget, so `/pt1:` tool pipelines can run nested `Parallel`/`Map`.
    pub(crate) parallel_authority:
        Option<Arc<dyn crate::agents::graph::ParallelCheckpointAuthority>>,
    /// FU-338: Main's frozen definition digest of the saved pipeline, stamped
    /// in the member's ledger at this thread's first admission, before its
    /// writer existed; `None` when that admission had none.
    pub(crate) definition_sha256: Option<[u8; 32]>,
    /// Exact admitted relative descendant paths (`<pt1>/<rel>`), never prefix-matched.
    pub(crate) descendant_paths: BTreeSet<String>,
}

impl AdmittedToolPipeline {
    /// Whether `thread` is exactly this `<pt1>` root or one admitted `<pt1>/<rel>` descendant.
    pub(crate) fn allows_descendant(&self, thread: &str) -> bool {
        if thread == self.thread_id {
            return true;
        }
        self.is_admitted_agent_descendant(thread)
    }

    /// Whether `thread` is strictly an admitted `<pt1>/<rel>` descendant (never `<pt1>` itself).
    pub(crate) fn is_admitted_agent_descendant(&self, thread: &str) -> bool {
        thread
            .strip_prefix(&self.thread_id)
            .and_then(|rest| rest.strip_prefix('/'))
            .is_some_and(|rel| self.descendant_paths.contains(rel))
    }

    /// Sorted full thread IDs for `<pt1>` and every admitted `<pt1>/<rel>` descendant.
    pub(crate) fn family_threads(&self) -> Vec<String> {
        let mut threads = Vec::with_capacity(1 + self.descendant_paths.len());
        threads.push(self.thread_id.clone());
        for rel in &self.descendant_paths {
            threads.push(format!("{}/{rel}", self.thread_id));
        }
        threads
    }
}

/// Maximum dynamic fan-out thread entries retained in one member's registry
/// at the same time. With a run budget attached, an entry whose thread is no
/// longer live in the run (its visit finished) is dropped before the next
/// admission, so a loop around a Map is bounded by the visit, not by the
/// number of rounds; the run's step limit bounds the rounds themselves.
const MAX_DYNAMIC_FANOUT_CHILDREN: usize = 1024;

fn valid_dynamic_parent_thread(parent_thread: &str) -> bool {
    !parent_thread.is_empty()
        && parent_thread.len() <= MAX_TOOL_PIPELINE_THREAD_BYTES
        && !parent_thread.chars().any(char::is_control)
        && !parent_thread
            .split('/')
            .any(|part| part.is_empty() || matches!(part, "." | ".."))
}

fn valid_pt1_token(token: &str) -> bool {
    token.len() == 43
        && token
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || byte == b'-' || byte == b'_')
}

/// Whether `segment` is strictly `orch-v1:<64 lowercase hex>`.
pub(crate) fn is_valid_orch_v1_segment(segment: &str) -> bool {
    segment.strip_prefix("orch-v1:").is_some_and(|hex| {
        hex.len() == 64
            && hex
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
    })
}

/// Whether `thread` is strictly `<root>/orch-v1:<64 lowercase hex>`.
pub(crate) fn is_root_orch_v1_thread(root: &str, thread: &str) -> bool {
    thread
        .strip_prefix(root)
        .and_then(|rest| rest.strip_prefix('/'))
        .is_some_and(is_valid_orch_v1_segment)
}

fn valid_nested_tool_pipeline_child(agent_thread: &str, pt_root: &str, child: &str) -> bool {
    if child.is_empty()
        || child.len() > MAX_TOOL_PIPELINE_THREAD_BYTES
        || child.chars().any(char::is_control)
        || child.split('/').count().saturating_sub(1) > MAX_TOOL_PIPELINE_DEPTH
    {
        return false;
    }
    let Some(root_rest) = pt_root
        .strip_prefix(agent_thread)
        .and_then(|rest| rest.strip_prefix(THREAD_SEGMENT))
    else {
        return false;
    };
    if !valid_pt1_token(root_rest) {
        return false;
    }
    if child == pt_root {
        return true;
    }
    child
        .strip_prefix(pt_root)
        .and_then(|rest| rest.strip_prefix('/'))
        .is_some_and(valid_descendant_rel_path)
}

/// Whether `thread` is a bounded, traversal-free dynamic `p1:`/`m1:` fan-out
/// thread identifier (syntax check only; never sufficient for authorization).
pub(crate) fn is_dynamic_fanout_thread(thread: &str) -> bool {
    if thread.is_empty()
        || thread.len() > MAX_TOOL_PIPELINE_THREAD_BYTES
        || thread.chars().any(char::is_control)
    {
        return false;
    }
    let Some(rest) = thread
        .strip_prefix("p1:")
        .or_else(|| thread.strip_prefix("m1:"))
    else {
        return false;
    };
    let (token, suffix) = rest
        .split_once('/')
        .map_or((rest, None), |(token, rel)| (token, Some(rel)));
    if !valid_pt1_token(token) {
        return false;
    }
    match suffix {
        None => true,
        Some(rel) => {
            !rel.is_empty()
                && rel.split('/').count() <= MAX_TOOL_PIPELINE_DEPTH
                && rel.split('/').all(|part| {
                    !part.is_empty()
                        && !matches!(part, "." | "..")
                        && part.len() <= 128
                        && part.bytes().all(|byte| {
                            byte.is_ascii_alphanumeric()
                                || matches!(byte, b'_' | b'-' | b'.' | b':')
                        })
                })
        }
    }
}

/// The append-only, bounded set of one member's admitted nested threads.
pub(crate) struct ToolPipelineThreads {
    /// The member family's own threads at assembly: the 129 total includes them.
    static_threads: usize,
    /// Optional shared run-wide thread ledger across all families in the run.
    run_budget: Option<Arc<RunFanoutBudget>>,
    entries: RwLock<BTreeMap<String, AdmittedToolPipeline>>,
    /// Exact admitted `<root>/orch-v1:<64hex>` Saved Agent threads (Topology C),
    /// populated only after Go Main admits the delegated launch receipt.
    admitted_orch_agents: RwLock<BTreeSet<String>>,
    /// Exact admitted dynamic `p1:`/`m1:` child threads keyed by their proved
    /// parent thread (populated by `ApplicationCheckpointers` on admission).
    dynamic_fanout_children: RwLock<BTreeMap<String, BTreeSet<String>>>,
    /// Live RAII thread leases held until this member family settles and drops.
    budget_leases: std::sync::Mutex<BTreeMap<String, ThreadReservationGuard>>,
    /// Admission is serialized per member: one activation per new thread.
    admission: tokio::sync::Mutex<()>,
}

impl ToolPipelineThreads {
    #[cfg(test)]
    pub(crate) fn new(static_threads: usize) -> Self {
        Self {
            static_threads,
            run_budget: None,
            entries: RwLock::default(),
            admitted_orch_agents: RwLock::default(),
            dynamic_fanout_children: RwLock::default(),
            budget_leases: std::sync::Mutex::default(),
            admission: tokio::sync::Mutex::new(()),
        }
    }

    /// Share the run's live thread ledger so dynamic `/pt1:` admissions
    /// reserve from the same `MAX_CHILD_THREADS` (`129`) cap as all families.
    pub(crate) fn with_run_budget(static_threads: usize, run_budget: Arc<RunFanoutBudget>) -> Self {
        Self {
            static_threads,
            run_budget: Some(run_budget),
            entries: RwLock::default(),
            admitted_orch_agents: RwLock::default(),
            dynamic_fanout_children: RwLock::default(),
            budget_leases: std::sync::Mutex::default(),
            admission: tokio::sync::Mutex::new(()),
        }
    }

    /// Record an exact `<root>/orch-v1:<64hex>` Saved Agent thread admitted by
    /// Go Main's delegated launch receipt so Topology C `/pt1:` tools can run under it.
    pub(crate) fn register_orch_agent(
        &self,
        root: &str,
        agent_thread: &str,
    ) -> Result<(), GraphError> {
        if !is_root_orch_v1_thread(root, agent_thread) {
            return Err(scope_error("the orchestrator agent thread is invalid"));
        }
        let mut set = self
            .admitted_orch_agents
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if !set.contains(agent_thread) && set.len() >= MAX_ORCH_AGENT_THREADS {
            return Err(total_limit_error());
        }
        set.insert(agent_thread.to_owned());
        Ok(())
    }

    /// Whether `agent_thread` is an exact previously admitted `<root>/orch-v1:<64hex>` agent.
    pub(crate) fn is_admitted_orch_agent(&self, agent_thread: &str) -> bool {
        self.admitted_orch_agents
            .read()
            .is_ok_and(|set| set.contains(agent_thread))
    }

    fn insert_bounded_dynamic_children(
        &self,
        parent_thread: &str,
        valid_children: Vec<String>,
    ) -> Result<(), GraphError> {
        if valid_children.is_empty() {
            return Ok(());
        }
        let mut map = self
            .dynamic_fanout_children
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(budget) = &self.run_budget {
            // Map children of an earlier visit hold no lease any more and can
            // send no further event; a child still live (running or parked)
            // keeps its entry, so a resumed visit counts what it counted.
            // Only `m1:` threads are judged: they are leased before they are
            // registered, while the other edges (a `p1:` branch, a nested
            // tool pipeline) are not all in the ledger.
            let live = |thread: &str| {
                !thread.starts_with("m1:")
                    || budget.contains_thread(thread)
                    || thread
                        .split_once('/')
                        .is_some_and(|(base, _)| budget.contains_thread(base))
            };
            map.retain(|parent, set| {
                set.retain(|child| live(child));
                live(parent) && !set.is_empty()
            });
        }
        let current_total: usize = map.values().map(BTreeSet::len).sum();
        let new_count = valid_children
            .iter()
            .collect::<BTreeSet<_>>()
            .into_iter()
            .filter(|child| {
                !map.get(parent_thread)
                    .is_some_and(|set| set.contains(child.as_str()))
            })
            .count();
        if current_total.saturating_add(new_count) > MAX_DYNAMIC_FANOUT_CHILDREN {
            return Err(total_limit_error());
        }
        let entry = map.entry(parent_thread.to_owned()).or_default();
        for child in valid_children {
            entry.insert(child);
        }
        Ok(())
    }

    /// Register exact admitted dynamic `p1:`/`m1:` fan-out threads under their
    /// proved `parent_thread` so event projection verifies exact ownership.
    pub(crate) fn register_dynamic_fanout_children(
        &self,
        parent_thread: &str,
        children: &[String],
    ) -> Result<(), GraphError> {
        if !valid_dynamic_parent_thread(parent_thread) {
            return Err(scope_error("the dynamic fan-out parent thread is invalid"));
        }
        let valid_children: Vec<String> = children
            .iter()
            .filter(|child| is_dynamic_fanout_thread(child))
            .cloned()
            .collect();
        self.insert_bounded_dynamic_children(parent_thread, valid_children)
    }

    /// Register an exact admitted `<agent_thread>/pt1:<hash>` family (root plus
    /// admitted `<pt1>/<rel>` descendants) under `agent_thread` on an ancestor
    /// registry so multi-level dynamic fan-out BFS remains connected.
    pub(crate) fn register_nested_tool_pipeline_children(
        &self,
        agent_thread: &str,
        family_ids: &[String],
    ) -> Result<(), GraphError> {
        if !valid_dynamic_parent_thread(agent_thread) {
            return Err(scope_error("the dynamic fan-out parent thread is invalid"));
        }
        let Some(pt_root) = family_ids.first() else {
            return Err(scope_error("the nested tool pipeline family is empty"));
        };
        if pt_root.len() > MAX_TOOL_PIPELINE_THREAD_BYTES
            || !family_ids
                .iter()
                .all(|child| valid_nested_tool_pipeline_child(agent_thread, pt_root, child))
        {
            return Err(scope_error("the nested tool pipeline thread is invalid"));
        }
        self.insert_bounded_dynamic_children(agent_thread, family_ids.to_vec())?;
        if family_ids.len() > 1 {
            self.insert_bounded_dynamic_children(pt_root, family_ids[1..].to_vec())?;
        }
        Ok(())
    }

    /// Whether `child` is an exact edge registered directly under `parent_thread`.
    pub(crate) fn has_exact_dynamic_child(&self, parent_thread: &str, child: &str) -> bool {
        self.dynamic_fanout_children.read().is_ok_and(|map| {
            map.get(parent_thread)
                .is_some_and(|set| set.contains(child))
        })
    }

    /// Whether `thread` is an exact dynamic `p1:`/`m1:` descendant reachable
    /// from any root in `roots` via registered exact edges (bounded by
    /// `MAX_TOOL_PIPELINE_DEPTH`).
    pub(crate) fn allows_dynamic_fanout_descendant_from(
        &self,
        roots: impl IntoIterator<Item = String>,
        thread: &str,
    ) -> bool {
        if !is_dynamic_fanout_thread(thread) {
            return false;
        }
        let map = self
            .dynamic_fanout_children
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if map.is_empty() {
            return false;
        }
        let mut visited = BTreeSet::new();
        let mut frontier = std::collections::VecDeque::new();
        for root in roots {
            if visited.insert(root.clone()) {
                frontier.push_back((root, 0_usize));
            }
        }
        while let Some((parent, depth)) = frontier.pop_front() {
            let Some(children) = map.get(&parent) else {
                continue;
            };
            if children.contains(thread) {
                return true;
            }
            if depth + 1 >= MAX_TOOL_PIPELINE_DEPTH {
                continue;
            }
            for child in children {
                if visited.len() >= MAX_DYNAMIC_FANOUT_CHILDREN {
                    return false;
                }
                if visited.insert(child.clone()) {
                    frontier.push_back((child.clone(), depth + 1));
                }
            }
        }
        false
    }

    /// Whether `thread` is an exact dynamic `p1:`/`m1:` descendant registered
    /// under `admitted` (or inductively beneath one of its registered dynamic
    /// children, bounded by `MAX_TOOL_PIPELINE_DEPTH`).
    #[cfg(test)]
    pub(crate) fn allows_dynamic_fanout_descendant(
        &self,
        admitted: &AdmittedToolPipeline,
        thread: &str,
    ) -> bool {
        self.allows_dynamic_fanout_descendant_from(admitted.family_threads(), thread)
    }

    /// Reserve `thread_id` in the attached run-wide ledger, if any, returning
    /// its RAII lease. Idempotent on overlapping live re-admission; returns
    /// `TOOL_PIPELINE_TOTAL_LIMIT_CODE` on overflow.
    #[cfg(test)]
    pub(crate) fn reserve_in_run_budget(
        &self,
        thread_id: &str,
    ) -> Result<Option<ThreadReservationGuard>, GraphError> {
        self.reserve_family_in_run_budget(std::slice::from_ref(&thread_id.to_owned()))
    }

    /// Atomically reserve an entire `<pt1>` + `<pt1>/<child>` sub-family in
    /// the attached run-wide ledger. On overflow no thread is reserved.
    pub(crate) fn reserve_family_in_run_budget(
        &self,
        thread_ids: &[String],
    ) -> Result<Option<ThreadReservationGuard>, GraphError> {
        match &self.run_budget {
            Some(budget) => budget
                .reserve_threads_guarded(thread_ids.iter().map(String::as_str))
                .map(Some)
                .map_err(|_| total_limit_error()),
            None => Ok(None),
        }
    }

    /// Whether `agent_thread` is strictly an admitted `<pt1>/<rel>` descendant
    /// of any previously registered `/pt1:` call in this member family.
    pub(crate) fn is_admitted_agent_descendant(&self, agent_thread: &str) -> bool {
        self.entries.read().is_ok_and(|entries| {
            entries
                .values()
                .any(|entry| entry.is_admitted_agent_descendant(agent_thread))
        })
    }

    /// Thread IDs currently leased by this member's dynamic `/pt1:` calls,
    /// including admitted `<pt1>/<rel>` descendants.
    pub(crate) fn live_thread_ids(&self) -> Vec<String> {
        self.entries
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .values()
            .flat_map(AdmittedToolPipeline::family_threads)
            .collect()
    }

    pub(crate) async fn admission(&self) -> tokio::sync::MutexGuard<'_, ()> {
        self.admission.lock().await
    }

    /// The registered thread, if it belongs to exactly `agent_thread`.
    pub(crate) fn admitted(
        &self,
        thread: &str,
        agent_thread: &str,
    ) -> Option<AdmittedToolPipeline> {
        self.entries
            .read()
            .ok()?
            .get(thread)
            .filter(|entry| entry.agent_thread == agent_thread)
            .cloned()
    }

    #[cfg(test)]
    pub(crate) fn len(&self) -> usize {
        self.entries
            .read()
            .map_or(usize::MAX, |entries| entries.len())
    }

    /// D3 and the shared total for this registry alone (tests; admission
    /// checks the durable ledger with [`Self::check_room_for`]).
    #[cfg(test)]
    pub(crate) fn check_room(&self) -> Result<(), GraphError> {
        self.check_room_for(self.len())
    }

    /// The bounds for a member that already holds `admitted` nested threads:
    /// the durable count at admission (review 2), never only this process's.
    #[cfg(test)]
    pub(crate) fn check_room_for(&self, admitted: usize) -> Result<(), GraphError> {
        self.check_room_for_family(admitted, admitted, 1)
    }

    /// Check both the per-member call cap (`8`) and the shared member thread
    /// cap (`MAX_CHILD_THREADS`, `129`) before admitting a `<pt1>` family of
    /// `adding_threads` threads when `admitted_calls` calls occupying
    /// `admitted_threads_total` threads are already stamped in the ledger.
    pub(crate) fn check_room_for_family(
        &self,
        admitted_calls: usize,
        admitted_threads_total: usize,
        adding_threads: usize,
    ) -> Result<(), GraphError> {
        if admitted_calls >= MAX_TOOL_PIPELINE_THREADS_PER_MEMBER {
            return Err(limit_error());
        }
        if self
            .static_threads
            .saturating_add(admitted_threads_total)
            .saturating_add(adding_threads)
            > super::fanout_budget::MAX_CHILD_THREADS
        {
            return Err(total_limit_error());
        }
        Ok(())
    }

    /// Append one thread whose writer is already active (review H: the bounds
    /// were checked against the durable ledger before the activation, so this
    /// cannot refuse and never orphans the row). Never replaces one.
    #[cfg(test)]
    pub(crate) fn register(&self, admitted: AdmittedToolPipeline) {
        self.register_with_lease(admitted, None);
    }

    /// Register one admitted thread together with its live run-budget lease.
    pub(crate) fn register_with_lease(
        &self,
        admitted: AdmittedToolPipeline,
        lease: Option<ThreadReservationGuard>,
    ) {
        if let Some(guard) = lease {
            let mut leases = self
                .budget_leases
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            leases.entry(admitted.thread_id.clone()).or_insert(guard);
        }
        let mut entries = self
            .entries
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        entries
            .entry(admitted.thread_id.clone())
            .or_insert(admitted);
    }
}

/// A member family that admits nested pipeline threads under its own claim.
#[async_trait]
pub(crate) trait ToolPipelineAdmission: Send + Sync {
    /// The one set this family admits into and the member's projector reads.
    fn tool_threads(&self) -> Arc<ToolPipelineThreads>;

    /// D-3: activate the fenced writer family of the nested thread of `lineage`
    /// and its exact `descendant_paths`, called by the Agent on `agent_thread`,
    /// before the nested graph's first effect.
    /// FU-338: a first admission stamps `definition_sha256` and sorted
    /// `descendant_paths` durably before the writers; a re-admission returns
    /// the stamp it holds, never replaced or widened.
    async fn admit_tool_pipeline(
        &self,
        agent_thread: &str,
        lineage: &PipelineToolCallLineage,
        definition_sha256: Option<[u8; 32]>,
        descendant_paths: &[String],
    ) -> Result<AdmittedToolPipeline, GraphError>;

    /// Read-only discovery of dynamic `/pt1:` and `<pt1>/<descendant>` threads
    /// referenced by persisted `/pt1=ledger` rows that currently hold a parked
    /// parallel occurrence. Used during mid-run crash restore to reserve nested
    /// restore guards before the outer runner marks itself ready.
    async fn persisted_tool_pipeline_fanout_threads(
        &self,
        _member_threads: &BTreeSet<String>,
    ) -> Result<Vec<String>, GraphError> {
        Ok(Vec::new())
    }

    /// Admit a root-owned `/orch-v1:<64hex>` pipeline family (Topology B).
    /// Only enabled on Ordinary/Orchestrator root admissions; never on fan-out members.
    async fn admit_orchestrator_pipeline(
        &self,
        _child_thread_id: &str,
        _definition_sha256: Option<[u8; 32]>,
        _descendant_paths: &[String],
    ) -> Result<AdmittedToolPipeline, GraphError> {
        Err(scope_error(
            "orchestrator pipeline admission is not enabled",
        ))
    }

    /// Register a root-owned `/orch-v1:<64hex>` Saved Agent thread (Topology C)
    /// after Main admits its delegated launch receipt.
    fn admit_orchestrator_agent(&self, _agent_thread: &str) -> Result<(), GraphError> {
        Err(scope_error("orchestrator agent admission is not enabled"))
    }
}

#[derive(Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct DurableToolThreadReceipt {
    schema: String,
    agent_thread: String,
    lineage: PipelineToolCallLineage,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    descendant_paths: Vec<String>,
}

/// One verified hop in a durable tool-pipeline receipt chain (outer -> inner).
#[derive(Debug)]
pub(crate) struct ProvedToolThreadHop {
    pub(crate) thread_id: String,
    pub(crate) agent_thread: String,
}

fn validate_receipt_descendants(
    pt_root: &str,
    paths: &[String],
) -> Result<BTreeSet<String>, GraphError> {
    if paths.len() > crate::agents::pipeline::composition::MAX_PIPELINE_CHECKPOINT_PATHS {
        return Err(scope_error("the nested thread receipt exceeds its bound"));
    }
    let pt_root_tiers = pt_root.split('/').count().saturating_sub(1);
    if pt_root_tiers > MAX_TOOL_PIPELINE_DEPTH {
        return Err(scope_error("the nested thread receipt exceeds its bound"));
    }
    let mut set = BTreeSet::new();
    for rel in paths {
        if !valid_descendant_rel_path(rel)
            || pt_root.len().saturating_add(1).saturating_add(rel.len())
                > MAX_TOOL_PIPELINE_THREAD_BYTES
            || pt_root_tiers.saturating_add(rel.split('/').count()) > MAX_TOOL_PIPELINE_DEPTH
            || !set.insert(rel.clone())
        {
            return Err(scope_error("the nested thread receipt is invalid"));
        }
    }
    for rel in &set {
        let mut ancestor = rel.as_str();
        while let Some((parent, _)) = ancestor.rsplit_once('/') {
            if !set.contains(parent) {
                return Err(scope_error("the nested thread receipt is invalid"));
            }
            ancestor = parent;
        }
    }
    Ok(set)
}

fn parse_single_receipt(
    raw: &str,
) -> Result<(String, DurableToolThreadReceipt, BTreeSet<String>), GraphError> {
    if raw.len() > MAX_RECEIPT_BYTES {
        return Err(scope_error("the nested thread receipt exceeds its bound"));
    }
    let receipt: DurableToolThreadReceipt = serde_json::from_str(raw)
        .map_err(|_| scope_error("the nested thread receipt is invalid"))?;
    validate_receipt_value(receipt)
}

fn validate_receipt_value(
    receipt: DurableToolThreadReceipt,
) -> Result<(String, DurableToolThreadReceipt, BTreeSet<String>), GraphError> {
    if receipt.schema != DURABLE_TOOL_THREAD_METADATA_KEY {
        return Err(scope_error("the nested thread receipt is invalid"));
    }
    let thread = tool_pipeline_thread(&receipt.agent_thread, &receipt.lineage)?;
    let descendants = validate_receipt_descendants(&thread, &receipt.descendant_paths)?;
    Ok((thread, receipt, descendants))
}

fn thread_in_exact_family(pt_root: &str, descendants: &BTreeSet<String>, target: &str) -> bool {
    if target == pt_root {
        return true;
    }
    target
        .strip_prefix(pt_root)
        .and_then(|rest| rest.strip_prefix('/'))
        .is_some_and(|rel| descendants.contains(rel))
}

fn agent_in_exact_descendants(pt_root: &str, descendants: &BTreeSet<String>, agent: &str) -> bool {
    agent
        .strip_prefix(pt_root)
        .and_then(|rest| rest.strip_prefix('/'))
        .is_some_and(|rel| descendants.contains(rel))
}

fn family_roots(pt_root: &str, descendants: &BTreeSet<String>) -> Vec<String> {
    let mut roots = Vec::with_capacity(1 + descendants.len());
    roots.push(pt_root.to_owned());
    for rel in descendants {
        roots.push(format!("{pt_root}/{rel}"));
    }
    roots
}

fn allows_descendant_agent_with_registry(
    pt_root: &str,
    descendants: &BTreeSet<String>,
    agent: &str,
    registry: Option<&ToolPipelineThreads>,
) -> bool {
    agent_in_exact_descendants(pt_root, descendants, agent)
        || registry.is_some_and(|reg| {
            reg.allows_dynamic_fanout_descendant_from(family_roots(pt_root, descendants), agent)
        })
}

fn allows_family_thread_with_registry(
    pt_root: &str,
    descendants: &BTreeSet<String>,
    target: &str,
    registry: Option<&ToolPipelineThreads>,
) -> bool {
    thread_in_exact_family(pt_root, descendants, target)
        || registry.is_some_and(|reg| {
            reg.allows_dynamic_fanout_descendant_from(family_roots(pt_root, descendants), target)
        })
}

/// The receipt that proves a durable call's nested thread, serialized once
/// per call and stamped on each of its events (review 6).
#[cfg(test)]
pub(crate) fn durable_tool_receipt(
    agent_thread: &str,
    lineage: &PipelineToolCallLineage,
) -> Result<String, GraphError> {
    durable_tool_receipt_with_descendants(agent_thread, lineage, &[])
}

/// The receipt that proves a durable call's nested thread and its exact
/// admitted descendant paths.
pub(crate) fn durable_tool_receipt_with_descendants(
    agent_thread: &str,
    lineage: &PipelineToolCallLineage,
    descendant_paths: &[String],
) -> Result<String, GraphError> {
    let thread = tool_pipeline_thread(agent_thread, lineage)?;
    let sorted: Vec<String> = validate_receipt_descendants(&thread, descendant_paths)?
        .into_iter()
        .collect();
    let receipt = serde_json::to_string(&DurableToolThreadReceipt {
        schema: DURABLE_TOOL_THREAD_METADATA_KEY.to_owned(),
        agent_thread: agent_thread.to_owned(),
        lineage: lineage.clone(),
        descendant_paths: sorted,
    })
    .map_err(|_| scope_error("the nested thread receipt is invalid"))?;
    if receipt.len() > MAX_RECEIPT_BYTES {
        return Err(scope_error("the nested thread receipt exceeds its bound"));
    }
    Ok(receipt)
}

/// Stamp `outer_receipt` on `event`, chaining any existing inner durable
/// receipt(s) into `DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY` instead of
/// overwriting them (outer -> inner order).
#[cfg(test)]
pub(crate) fn stamp_or_chain_durable_tool_receipt(
    event: &mut Event,
    outer_receipt: &str,
) -> Result<(), GraphError> {
    stamp_or_chain_durable_tool_receipt_with_registry(event, outer_receipt, None)
}

pub(crate) fn stamp_or_chain_durable_tool_receipt_with_registry(
    event: &mut Event,
    outer_receipt: &str,
    registry: Option<&ToolPipelineThreads>,
) -> Result<(), GraphError> {
    let (outer_thread, outer_parsed, outer_descendants) = parse_single_receipt(outer_receipt)?;
    let Some(existing_raw) = event
        .provider_metadata
        .get(DURABLE_TOOL_THREAD_METADATA_KEY)
        .cloned()
    else {
        if event
            .provider_metadata
            .contains_key(DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY)
        {
            return Err(scope_error("the nested thread receipt chain is orphaned"));
        }
        event.provider_metadata.insert(
            DURABLE_TOOL_THREAD_METADATA_KEY.to_owned(),
            outer_receipt.to_owned(),
        );
        return Ok(());
    };
    let (_, prev, _) = parse_single_receipt(&existing_raw)?;
    let mut inner_chain: Vec<DurableToolThreadReceipt> = match event
        .provider_metadata
        .get(DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY)
    {
        Some(raw_chain) => {
            if raw_chain.len() > MAX_RECEIPT_CHAIN_BYTES {
                return Err(scope_error(
                    "the nested thread receipt chain exceeds its bound",
                ));
            }
            serde_json::from_str(raw_chain)
                .map_err(|_| scope_error("the nested thread receipt chain is invalid"))?
        }
        None => Vec::new(),
    };
    if inner_chain.len() + 2 > MAX_TOOL_PIPELINE_DEPTH {
        return Err(scope_error(
            "the nested thread receipt chain exceeds its bound",
        ));
    }
    if !allows_descendant_agent_with_registry(
        &outer_thread,
        &outer_descendants,
        &prev.agent_thread,
        registry,
    ) {
        return Err(scope_error("the nested thread receipt chain is invalid"));
    }
    let mut chained = Vec::with_capacity(inner_chain.len() + 1);
    chained.push(prev);
    chained.append(&mut inner_chain);
    if chained.iter().any(|entry| {
        entry.agent_thread == outer_parsed.agent_thread && entry.lineage == outer_parsed.lineage
    }) {
        return Err(scope_error("the nested thread receipt chain loops"));
    }
    let encoded_chain = serde_json::to_string(&chained)
        .map_err(|_| scope_error("the nested thread receipt chain is invalid"))?;
    if encoded_chain.len() > MAX_RECEIPT_CHAIN_BYTES {
        return Err(scope_error(
            "the nested thread receipt chain exceeds its bound",
        ));
    }
    event.provider_metadata.insert(
        DURABLE_TOOL_THREAD_METADATA_KEY.to_owned(),
        outer_receipt.to_owned(),
    );
    event.provider_metadata.insert(
        DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY.to_owned(),
        encoded_chain,
    );
    // Re-verify the full chain invariant before the event leaves this boundary.
    proved_receipt_chain_with_registry(event, registry)?;
    Ok(())
}

/// Stamp the receipt that proves `event`'s nested thread.
#[cfg(test)]
pub(crate) fn stamp_durable_tool_thread(
    event: &mut Event,
    agent_thread: &str,
    lineage: &PipelineToolCallLineage,
) -> Result<(), GraphError> {
    let receipt = durable_tool_receipt(agent_thread, lineage)?;
    stamp_or_chain_durable_tool_receipt(event, &receipt)
}

/// Stamp a receipt carrying admitted relative descendant paths, chaining any
/// existing inner receipt(s) on `event`.
#[cfg(test)]
pub(crate) fn stamp_durable_tool_thread_with_descendants(
    event: &mut Event,
    agent_thread: &str,
    lineage: &PipelineToolCallLineage,
    descendant_paths: &[String],
) -> Result<(), GraphError> {
    let receipt = durable_tool_receipt_with_descendants(agent_thread, lineage, descendant_paths)?;
    stamp_or_chain_durable_tool_receipt(event, &receipt)
}

/// Parse and verify the entire receipt chain (outer -> inner) on `event`.
/// `None` without a receipt; an error when malformed, unchained, looped,
/// past depth 6, or inconsistent with `DESCENDANT_CHECKPOINT_THREAD_KEY`.
fn proved_receipt_chain(
    event: &Event,
) -> Result<Option<(Vec<ProvedToolThreadHop>, DurableToolThreadReceipt)>, GraphError> {
    proved_receipt_chain_with_registry(event, None)
}

fn proved_receipt_chain_with_registry(
    event: &Event,
    registry: Option<&ToolPipelineThreads>,
) -> Result<Option<(Vec<ProvedToolThreadHop>, DurableToolThreadReceipt)>, GraphError> {
    let Some(raw) = event
        .provider_metadata
        .get(DURABLE_TOOL_THREAD_METADATA_KEY)
    else {
        if event
            .provider_metadata
            .contains_key(DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY)
        {
            return Err(scope_error("the nested thread receipt chain is orphaned"));
        }
        return Ok(None);
    };
    let (outer_thread, outer_receipt, outer_descendants) = parse_single_receipt(raw)?;
    let inner_receipts: Vec<DurableToolThreadReceipt> = match event
        .provider_metadata
        .get(DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY)
    {
        Some(raw_chain) => {
            if raw_chain.len() > MAX_RECEIPT_CHAIN_BYTES {
                return Err(scope_error(
                    "the nested thread receipt chain exceeds its bound",
                ));
            }
            serde_json::from_str(raw_chain)
                .map_err(|_| scope_error("the nested thread receipt chain is invalid"))?
        }
        None => Vec::new(),
    };
    if inner_receipts.len() + 1 > MAX_TOOL_PIPELINE_DEPTH {
        return Err(scope_error(
            "the nested thread receipt chain exceeds its bound",
        ));
    }
    let mut hops = Vec::with_capacity(inner_receipts.len() + 1);
    let mut prev_thread = outer_thread.clone();
    let mut prev_descendants = outer_descendants;
    hops.push(ProvedToolThreadHop {
        thread_id: outer_thread,
        agent_thread: outer_receipt.agent_thread.clone(),
    });
    for inner in inner_receipts {
        let (thread, receipt, descendants) = validate_receipt_value(inner)?;
        if !allows_descendant_agent_with_registry(
            &prev_thread,
            &prev_descendants,
            &receipt.agent_thread,
            registry,
        ) {
            return Err(scope_error("the nested thread does not match its receipt"));
        }
        hops.push(ProvedToolThreadHop {
            thread_id: thread.clone(),
            agent_thread: receipt.agent_thread,
        });
        prev_thread = thread;
        prev_descendants = descendants;
    }
    if let Some(named) = event
        .provider_metadata
        .get(DESCENDANT_CHECKPOINT_THREAD_KEY)
        && !allows_family_thread_with_registry(&prev_thread, &prev_descendants, named, registry)
    {
        return Err(scope_error("the nested thread does not match its receipt"));
    }
    Ok(Some((hops, outer_receipt)))
}

/// Every verified `(thread_id, agent_thread)` hop in `event`'s receipt chain
/// (outer -> inner). `None` without a receipt.
pub(crate) fn proved_durable_tool_thread_chain(
    event: &Event,
) -> Result<Option<Vec<ProvedToolThreadHop>>, GraphError> {
    Ok(proved_receipt_chain(event)?.map(|(hops, _)| hops))
}

/// Registry-aware variant of [`proved_durable_tool_thread_chain`] that accepts
/// exact dynamic `p1:`/`m1:` fan-out edges recorded in `registry`.
pub(crate) fn proved_durable_tool_thread_chain_with_registry(
    event: &Event,
    registry: &ToolPipelineThreads,
) -> Result<Option<Vec<ProvedToolThreadHop>>, GraphError> {
    Ok(proved_receipt_chain_with_registry(event, Some(registry))?.map(|(hops, _)| hops))
}

/// The outermost nested thread `event` names, re-derived from its receipt, and
/// the receipt's Agent thread. `None` without a receipt.
#[cfg(test)]
pub(crate) fn proved_durable_tool_thread(
    event: &Event,
) -> Result<Option<(String, String)>, GraphError> {
    Ok(proved_receipt_chain(event)?.and_then(|(mut hops, _)| {
        if hops.is_empty() {
            None
        } else {
            let first = hops.remove(0);
            Some((first.thread_id, first.agent_thread))
        }
    }))
}

/// The browser projector's admission of a durable nested pipeline's event:
/// the outermost receipt's lineage is exactly the projected call (batch,
/// ordinal, call id, name, arguments), the entire chain is valid, and the
/// named descendant thread is an exact member of the innermost proved call.
pub(crate) fn durable_thread_for_projected_call(
    event: &Event,
    batch: &str,
    ordinal: usize,
    call: &str,
    name: &str,
    args: &serde_json::Value,
) -> Result<Option<String>, GraphError> {
    let Some((mut hops, receipt)) = proved_receipt_chain(event)? else {
        return Ok(None);
    };
    let lineage = &receipt.lineage;
    if lineage.parent_call_id() != call
        || !event
            .provider_metadata
            .contains_key(DESCENDANT_CHECKPOINT_THREAD_KEY)
        || !lineage
            .matches_projection(batch, ordinal, name, args)
            .map_err(|_| scope_error("the call lineage is invalid"))?
    {
        return Err(scope_error("the nested thread receipt names another call"));
    }
    if hops.is_empty() {
        return Err(scope_error("the nested thread receipt is invalid"));
    }
    Ok(Some(hops.remove(0).thread_id))
}

#[cfg(test)]
#[path = "tool_pipeline_threads_tests.rs"]
pub(crate) mod tests;
