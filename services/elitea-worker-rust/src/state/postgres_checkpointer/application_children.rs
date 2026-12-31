//! Route only admitted application-node threads to independently fenced adapters.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;

use adk_rust::graph::checkpoint::RetentionPolicy;
use adk_rust::graph::{Checkpoint, Checkpointer, GraphError};
use async_trait::async_trait;
use serde::{Deserialize, Serialize};

use super::{CheckpointWriterAuthority, PostgresCheckpointError, PostgresCheckpointer};
use crate::agents::application_pipeline::PipelineToolCallLineage;
use crate::agents::graph::tool_pipeline_threads::{
    AdmittedToolPipeline, MAX_TOOL_PIPELINE_DEPTH, MAX_TOOL_PIPELINE_THREAD_BYTES,
    MAX_TOOL_PIPELINE_THREADS_PER_MEMBER, THREAD_SEGMENT, TOOL_LEDGER_KEY, TOOL_LEDGER_KEY_PREFIX,
    TOOL_LEDGER_SEGMENT, ToolPipelineAdmission, ToolPipelineThreads, ToolPipelineWriter,
    relative_tier_depth, tool_pipeline_thread,
};
use crate::agents::graph::{
    ParallelActivation, ParallelBranchDefinition, ParallelCheckpointAppender,
    ParallelCheckpointAuthority, ParallelChildCheckpoint, ParallelChildCheckpointerFactory,
    ParallelChildRequest, ParentHead, ParentSaveProbe, PreparedChildCheckpoint,
};
use elitea_agent_runtime::graph::fanout::run_budget::{RunFanoutBudget, ThreadReservationGuard};

pub(crate) struct ApplicationCheckpointers {
    /// The family's own root: the run root or one fan-out member's thread.
    root_thread: String,
    threads: BTreeMap<String, PostgresCheckpointer>,
    branch_paths: ApplicationBranchCatalog,
    /// Shared run-wide live thread, depth, interrupt, and Code demand budget.
    run_budget: Arc<RunFanoutBudget>,
    /// RAII lease keeping this family's threads live until it drops.
    _thread_lease: ThreadReservationGuard,
    /// FU-291: the nested pipeline threads this family's Agents admitted. The
    /// one set the member's event projector reads (C1).
    tool_threads: Arc<ToolPipelineThreads>,
    /// Enclosing member registries that own lineage verification for dynamic
    /// `p1:`/`m1:` fan-out families created under this family's `/pt1:` hops.
    ancestor_tool_threads: Vec<Arc<ToolPipelineThreads>>,
    /// The member's ledger writer, activated on the first admission (review B).
    tool_ledger: tokio::sync::OnceCell<PostgresCheckpointer>,
    /// Explicit root-only admission flag (Ordinary/Orchestrator roots only;
    /// NEVER enabled on fan-out member families or admitted child families).
    root_admission_enabled: bool,
}

/// Exact descendant families derived only from the admitted application paths.
/// A branch lookup does not authorize a prefix or accept a caller-supplied path.
struct ApplicationBranchCatalog {
    by_parent: BTreeMap<String, BTreeMap<String, Vec<String>>>,
}

impl ApplicationBranchCatalog {
    fn from_admitted_paths(root_thread: &str, paths: &BTreeSet<&str>) -> Self {
        let mut by_parent: BTreeMap<String, BTreeMap<String, Vec<String>>> = BTreeMap::new();
        for path in paths {
            let components = path.split('/').collect::<Vec<_>>();
            for owned_position in 0..components.len() {
                let parent_thread = if owned_position == 0 {
                    root_thread.to_owned()
                } else {
                    format!("{root_thread}/{}", components[..owned_position].join("/"))
                };
                by_parent
                    .entry(parent_thread)
                    .or_default()
                    .entry(components[owned_position].to_owned())
                    .or_default()
                    .push(components[owned_position..].join("/"));
            }
        }
        Self { by_parent }
    }

    /// The family of one fan-out child. A child whose owned node runs no
    /// application subgraph (`path_free`: a State Modifier or Code Map worker
    /// or Parallel branch, W3-2) has none and is given no thread (least
    /// authority). A child that owns one (an Agent, an inline LLM branch or
    /// worker) must have been admitted by path at assembly
    /// (`composition_paths`, PM-4); a miss is refused (R3), never widened.
    fn for_child(
        &self,
        activation: &ParallelActivation,
        node: &str,
        path_free: bool,
    ) -> Result<&[String], GraphError> {
        match self.for_owned_node(&activation.root_thread_id, node) {
            Err(_) if path_free => Ok(&[]),
            found => found,
        }
    }

    fn for_owned_node(&self, parent_thread: &str, node: &str) -> Result<&[String], GraphError> {
        self.by_parent
            .get(parent_thread)
            .and_then(|nodes| nodes.get(node))
            .map(Vec::as_slice)
            .ok_or_else(|| {
                PostgresCheckpointError::InvalidScope(
                    "the owned application checkpoint family is not admitted",
                )
                .into()
            })
    }
}

impl PostgresCheckpointer {
    #[cfg(test)]
    pub(crate) async fn with_application_children(
        self,
        node_ids: impl Iterator<Item = &str>,
    ) -> Result<ApplicationCheckpointers, PostgresCheckpointError> {
        let paths = node_ids.map(str::to_owned).collect::<Vec<_>>();
        self.with_application_paths(&paths).await
    }

    /// Activate only complete paths derived from frozen admitted definitions.
    /// All descendant writers are activated in one transaction.
    pub(crate) async fn with_application_paths(
        self,
        paths: &[String],
    ) -> Result<ApplicationCheckpointers, PostgresCheckpointError> {
        self.with_application_paths_in_budget(paths, None).await
    }

    async fn with_application_paths_in_budget(
        self,
        paths: &[String],
        run_budget: Option<Arc<RunFanoutBudget>>,
    ) -> Result<ApplicationCheckpointers, PostgresCheckpointError> {
        // Validate all derived authorities before the first activation write.
        let (catalog, mut authorities) =
            self.application_family(self.scope.authority.thread_id.clone(), paths)?;
        let budget = run_budget.unwrap_or_else(|| Arc::new(RunFanoutBudget::new()));
        let lease = budget
            .reserve_threads_guarded(
                authorities
                    .iter()
                    .map(|authority| authority.thread_id.as_str()),
            )
            .map_err(|_| {
                PostgresCheckpointError::ResourceExhausted(
                    "the run's child thread limit is exceeded",
                )
            })?;
        authorities.remove(0);
        let origin = self.budget_origin_execution_id.clone();
        let descendants = if authorities.is_empty() {
            Vec::new()
        } else {
            self.activate_children_for_origin(authorities, origin.as_deref())
                .await?
        };
        Ok(ApplicationCheckpointers::assemble(
            std::iter::once(self).chain(descendants),
            catalog,
            budget,
            lease,
        ))
    }

    async fn with_application_paths_reserved(
        self,
        paths: &[String],
        run_budget: Arc<RunFanoutBudget>,
        lease: ThreadReservationGuard,
    ) -> Result<ApplicationCheckpointers, PostgresCheckpointError> {
        let (catalog, mut authorities) =
            self.application_family(self.scope.authority.thread_id.clone(), paths)?;
        authorities.remove(0);
        let origin = self.budget_origin_execution_id.clone();
        let descendants = if authorities.is_empty() {
            Vec::new()
        } else {
            self.activate_children_for_origin(authorities, origin.as_deref())
                .await?
        };
        Ok(ApplicationCheckpointers::assemble(
            std::iter::once(self).chain(descendants),
            catalog,
            run_budget,
            lease,
        ))
    }

    /// One branch family: its root thread first, then every admitted path.
    fn application_family(
        &self,
        root_thread: String,
        paths: &[String],
    ) -> Result<(ApplicationBranchCatalog, Vec<CheckpointWriterAuthority>), PostgresCheckpointError>
    {
        let paths = admitted_application_paths(paths)?;
        let catalog = ApplicationBranchCatalog::from_admitted_paths(&root_thread, &paths);
        let mut authorities = Vec::with_capacity(paths.len() + 1);
        for path in &paths {
            authorities.push(
                self.scope
                    .authority
                    .for_thread(format!("{root_thread}/{path}"))?,
            );
        }
        authorities.insert(0, self.scope.authority.for_thread(root_thread)?);
        Ok((catalog, authorities))
    }
}

pub(super) fn admitted_application_paths(
    paths: &[String],
) -> Result<BTreeSet<&str>, PostgresCheckpointError> {
    let mut admitted = BTreeSet::new();
    if paths.len() > 128 {
        return Err(PostgresCheckpointError::InvalidScope(
            "the application checkpoint family exceeds its bound",
        ));
    }
    for path in paths {
        let components = path.split('/').collect::<Vec<_>>();
        if components.len() > crate::agents::pipeline::composition::MAX_PIPELINE_COMPOSITION_DEPTH
            || components.iter().any(|component| {
                component.is_empty()
                    || matches!(*component, "." | "..")
                    || component.len() > 128
                    || !component.bytes().all(|byte| {
                        byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'-' | b'.' | b':')
                    })
            })
            || !admitted.insert(path.as_str())
        {
            return Err(PostgresCheckpointError::InvalidScope(
                "the application checkpoint path is invalid",
            ));
        }
    }
    for path in &admitted {
        let mut ancestor = *path;
        while let Some((parent, _)) = ancestor.rsplit_once('/') {
            if !admitted.contains(parent) {
                return Err(PostgresCheckpointError::InvalidScope(
                    "the application checkpoint ancestor is not admitted",
                ));
            }
            ancestor = parent;
        }
    }
    Ok(admitted)
}

impl ApplicationCheckpointers {
    /// Enable root-only admission for Topologies A (`/pt1:`), B (`/orch-v1:`),
    /// and C (`/orch-v1:.../pt1:`) on an Ordinary/Orchestrator run root.
    #[must_use]
    pub(crate) const fn with_root_admission(mut self) -> Self {
        self.root_admission_enabled = true;
        self
    }

    /// The family's own root writer (the run root for a root pipeline).
    pub(super) fn root_writer(&self) -> Result<&PostgresCheckpointer, GraphError> {
        self.for_thread(&self.root_thread)
    }

    /// `writers` holds the family's root first (`application_family`).
    fn assemble(
        writers: impl IntoIterator<Item = PostgresCheckpointer>,
        branch_paths: ApplicationBranchCatalog,
        run_budget: Arc<RunFanoutBudget>,
        thread_lease: ThreadReservationGuard,
    ) -> Self {
        Self::assemble_with_ancestors(writers, branch_paths, run_budget, thread_lease, Vec::new())
    }

    fn assemble_with_ancestors(
        writers: impl IntoIterator<Item = PostgresCheckpointer>,
        branch_paths: ApplicationBranchCatalog,
        run_budget: Arc<RunFanoutBudget>,
        thread_lease: ThreadReservationGuard,
        ancestor_tool_threads: Vec<Arc<ToolPipelineThreads>>,
    ) -> Self {
        let mut root_thread = None;
        let threads = writers
            .into_iter()
            .map(|writer| {
                let thread = writer.scope.authority.thread_id.clone();
                root_thread.get_or_insert_with(|| thread.clone());
                (thread, writer)
            })
            .collect::<BTreeMap<_, _>>();
        Self {
            root_thread: root_thread.unwrap_or_default(),
            tool_threads: Arc::new(ToolPipelineThreads::with_run_budget(
                threads.len(),
                Arc::clone(&run_budget),
            )),
            ancestor_tool_threads,
            run_budget,
            _thread_lease: thread_lease,
            tool_ledger: tokio::sync::OnceCell::new(),
            root_admission_enabled: false,
            threads,
            branch_paths,
        }
    }

    fn register_dynamic_fanout(
        &self,
        parent_thread: &str,
        admitted_threads: &BTreeSet<String>,
    ) -> Result<(), GraphError> {
        let children: Vec<String> = admitted_threads.iter().cloned().collect();
        self.tool_threads
            .register_dynamic_fanout_children(parent_thread, &children)?;
        for ancestor in &self.ancestor_tool_threads {
            ancestor.register_dynamic_fanout_children(parent_thread, &children)?;
        }
        Ok(())
    }

    fn ancestors_for_tool_pipeline(&self) -> Vec<Arc<ToolPipelineThreads>> {
        let mut next = self.ancestor_tool_threads.clone();
        if !next
            .iter()
            .any(|existing| Arc::ptr_eq(existing, &self.tool_threads))
            && next.len() < MAX_TOOL_PIPELINE_DEPTH
        {
            next.push(Arc::clone(&self.tool_threads));
        }
        next
    }

    pub(in crate::state) fn for_thread(
        &self,
        thread_id: &str,
    ) -> Result<&PostgresCheckpointer, GraphError> {
        self.threads.get(thread_id).ok_or_else(|| {
            PostgresCheckpointError::InvalidScope(
                "the requested thread is not an admitted application checkpoint",
            )
            .into()
        })
    }
}

#[async_trait]
impl Checkpointer for ApplicationCheckpointers {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        self.for_thread(&checkpoint.thread_id)?
            .save(checkpoint)
            .await
    }

    async fn load(&self, thread_id: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.for_thread(thread_id)?.load(thread_id).await
    }

    async fn load_by_id(&self, checkpoint_id: &str) -> Result<Option<Checkpoint>, GraphError> {
        // Every lookup remains restricted to one admitted, fenced lineage.
        for checkpointer in self.threads.values() {
            if let Some(checkpoint) = checkpointer.load_by_id(checkpoint_id).await? {
                return Ok(Some(checkpoint));
            }
        }
        Ok(None)
    }

    async fn list(&self, thread_id: &str) -> Result<Vec<Checkpoint>, GraphError> {
        self.for_thread(thread_id)?.list(thread_id).await
    }

    async fn delete(&self, thread_id: &str) -> Result<(), GraphError> {
        self.for_thread(thread_id)?.delete(thread_id).await
    }

    async fn prune(&self, thread_id: &str, policy: &RetentionPolicy) -> Result<usize, GraphError> {
        self.for_thread(thread_id)?.prune(thread_id, policy).await
    }
}

#[async_trait]
impl ParallelCheckpointAppender for ApplicationCheckpointers {
    async fn append_after(
        &self,
        expected_latest: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        if expected_latest.is_some_and(|parent| parent.thread_id != candidate.thread_id) {
            return Err(PostgresCheckpointError::InvalidScope(
                "the checkpoint append crosses application threads",
            )
            .into());
        }
        self.for_thread(&candidate.thread_id)?
            .append_after(expected_latest, candidate)
            .await
    }

    async fn probe_parent(
        &self,
        thread_id: &str,
        candidate_id: &str,
    ) -> Result<ParentSaveProbe, GraphError> {
        self.for_thread(thread_id)?
            .probe_parent(thread_id, candidate_id)
            .await
    }

    async fn append_after_head(
        &self,
        expected: Option<&ParentHead>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        if expected.is_some_and(|parent| parent.thread_id != candidate.thread_id) {
            return Err(PostgresCheckpointError::InvalidScope(
                "the checkpoint append crosses application threads",
            )
            .into());
        }
        self.for_thread(&candidate.thread_id)?
            .append_after_head(expected, candidate)
            .await
    }

    async fn settle_stopped_occurrence(
        &self,
        parent_thread_id: &str,
        origin: &crate::agents::graph::ParallelChildOrigin,
        child_threads: &[String],
    ) -> Result<(), GraphError> {
        self.for_thread(parent_thread_id)?
            .settle_stopped_occurrence(parent_thread_id, origin, child_threads)
            .await
    }
}

#[async_trait]
impl ParallelChildCheckpointerFactory for ApplicationCheckpointers {
    fn child_run_fanout_budget(&self) -> Option<Arc<RunFanoutBudget>> {
        Some(Arc::clone(&self.run_budget))
    }

    fn child_origin(
        &self,
        activation: &ParallelActivation,
    ) -> Result<crate::agents::graph::ParallelChildOrigin, GraphError> {
        self.for_thread(&activation.root_thread_id)?
            .child_origin(activation)
    }

    fn branch_thread_id(
        &self,
        activation: &ParallelActivation,
        branch: &ParallelBranchDefinition,
        ordinal: usize,
        input_digest: &[u8; 32],
        origin: &crate::agents::graph::ParallelChildOrigin,
    ) -> Result<String, GraphError> {
        self.for_thread(&activation.root_thread_id)?
            .branch_thread_id(activation, branch, ordinal, input_digest, origin)
    }

    async fn for_branch(
        &self,
        activation: &ParallelActivation,
        branch: &ParallelBranchDefinition,
        ordinal: usize,
        input_digest: &[u8; 32],
        origin: &crate::agents::graph::ParallelChildOrigin,
    ) -> Result<ParallelChildCheckpoint, GraphError> {
        let parent = self.for_thread(&activation.root_thread_id)?;
        // A single-branch activation knows nothing of the owned node's kind:
        // fail closed (R3).
        let paths = self
            .branch_paths
            .for_child(activation, branch.node(), false)?;
        // The compiler admits the branch identity and frozen definition first.
        // The parent adapter adds its opaque claim scope to the hashed lineage.
        let predicted_thread =
            parent.branch_thread_id(activation, branch, ordinal, input_digest, origin)?;
        let (_, predicted_family) = parent.application_family(predicted_thread, paths)?;
        let branch_lease = self
            .run_budget
            .reserve_threads_guarded(
                predicted_family
                    .iter()
                    .map(|authority| authority.thread_id.as_str()),
            )
            .map_err(|_| {
                PostgresCheckpointError::ResourceExhausted(
                    "the run's child thread limit is exceeded",
                )
            })?;
        let child = parent
            .activate_parallel_branch(activation, branch, ordinal, input_digest, origin)
            .await?;
        let thread_id = child.scope.authority.thread_id.clone();
        let mut child = child
            .with_application_paths_reserved(paths, Arc::clone(&self.run_budget), branch_lease)
            .await?;
        child
            .ancestor_tool_threads
            .clone_from(&self.ancestor_tool_threads);
        let child = Arc::new(child);
        let admitted_threads: BTreeSet<String> = child.threads.keys().cloned().collect();
        self.register_dynamic_fanout(&activation.root_thread_id, &admitted_threads)?;
        Ok(ParallelChildCheckpoint {
            thread_id,
            checkpointer: child.clone(),
            admitted_threads,
            parallel_authority: Some(child.clone()),
            node_recovery: Some(child.clone()),
            tool_pipelines: Some(child),
        })
    }

    /// Two transactions for every branch family together: one activation of
    /// each branch root and its admitted application threads, one read of the
    /// branch roots' latest receipts.
    async fn prepare_children(
        &self,
        activation: &ParallelActivation,
        children: &[ParallelChildRequest<'_>],
        origin: &crate::agents::graph::ParallelChildOrigin,
    ) -> Result<Vec<PreparedChildCheckpoint>, GraphError> {
        let parent = self.for_thread(&activation.root_thread_id)?;
        let effective_origin = parent.effective_budget_origin(origin)?;
        let mut catalogs = Vec::with_capacity(children.len());
        let mut sizes = Vec::with_capacity(children.len());
        let mut authorities = Vec::new();
        for request in children {
            let paths = self.branch_paths.for_child(
                activation,
                request.branch.node(),
                request.path_free,
            )?;
            let thread_id = parent.branch_thread_id(
                activation,
                request.branch,
                request.ordinal,
                request.input_digest,
                origin,
            )?;
            let (catalog, family) = parent.application_family(thread_id, paths)?;
            catalogs.push(catalog);
            sizes.push(family.len());
            authorities.extend(family);
        }
        let mut groups = Vec::with_capacity(sizes.len());
        let mut cursor = 0;
        for &size in &sizes {
            groups.push(
                authorities[cursor..cursor + size]
                    .iter()
                    .map(|authority| authority.thread_id.as_str())
                    .collect::<Vec<_>>(),
            );
            cursor += size;
        }
        let leases = self
            .run_budget
            .reserve_thread_groups(&groups)
            .map_err(|_| {
                PostgresCheckpointError::ResourceExhausted(
                    "the run's child thread limit is exceeded",
                )
            })?;
        let mut writers = parent
            .activate_children_for_origin(authorities, Some(effective_origin))
            .await?
            .into_iter();
        let families = sizes
            .into_iter()
            .map(|size| writers.by_ref().take(size).collect::<Vec<_>>())
            .collect::<Vec<_>>();
        let roots = families
            .iter()
            .map(|family| {
                family
                    .first()
                    .ok_or(PostgresCheckpointError::CorruptStoredState)
            })
            .collect::<Result<Vec<_>, _>>()?;
        let latest = parent.load_children_latest(&roots).await?;
        let mut prepared = Vec::with_capacity(families.len());
        for (((family, catalog), latest), lease) in
            families.into_iter().zip(catalogs).zip(latest).zip(leases)
        {
            let thread_id = family
                .first()
                .map(|root| root.scope.authority.thread_id.clone())
                .unwrap_or_default();
            let child = Arc::new(ApplicationCheckpointers::assemble_with_ancestors(
                family,
                catalog,
                Arc::clone(&self.run_budget),
                lease,
                self.ancestor_tool_threads.clone(),
            ));
            let admitted_threads: BTreeSet<String> = child.threads.keys().cloned().collect();
            self.register_dynamic_fanout(&activation.root_thread_id, &admitted_threads)?;
            prepared.push(PreparedChildCheckpoint {
                child: ParallelChildCheckpoint {
                    thread_id,
                    checkpointer: child.clone(),
                    admitted_threads,
                    parallel_authority: Some(child.clone()),
                    node_recovery: Some(child.clone()),
                    tool_pipelines: Some(child),
                },
                latest,
            });
        }
        Ok(prepared)
    }
}

impl ParallelCheckpointAuthority for ApplicationCheckpointers {
    fn run_fanout_budget(&self) -> Option<Arc<RunFanoutBudget>> {
        Some(Arc::clone(&self.run_budget))
    }
}

#[async_trait]
impl crate::agents::graph::node_recovery_runtime::NodeRecoveryFactory for ApplicationCheckpointers {
    async fn open(
        &self,
        activation: &crate::agents::graph::node_recovery_runtime::NodeAttemptActivation,
        policy: &crate::agents::graph::node_recovery::NodeRecoveryPolicy,
    ) -> Result<crate::agents::graph::node_recovery_runtime::NodeAttemptJournal, GraphError> {
        crate::agents::graph::node_recovery_runtime::NodeRecoveryFactory::open(
            self.for_thread(&activation.root_thread_id)?,
            activation,
            policy,
        )
        .await
    }
}

/// One admitted nested thread family of a v2 member ledger row: its root
/// `<pt1>` thread, Main's definition digest stamped at first admission (64
/// lowercase hex digits or `null`), and its exact sorted relative descendant
/// paths. Single-thread entries omit `descendant_paths` for rolling
/// compatibility with pre-D2a workers; multi-thread entries emit
/// `descendant_paths` so pre-D2a workers fail closed on unknown fields.
#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct LedgerEntry {
    thread: String,
    definition_sha256: Option<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    descendant_paths: Vec<String>,
}

/// One admitted nested thread family and its stamp, as read back.
#[derive(Clone, Debug, Eq, PartialEq)]
struct LedgerStamp {
    thread: String,
    definition_sha256: Option<[u8; 32]>,
    descendant_paths: Vec<String>,
}

fn encode_digest(digest: &[u8; 32]) -> String {
    use std::fmt::Write as _;
    digest
        .iter()
        .fold(String::with_capacity(64), |mut hex, byte| {
            let _ = write!(hex, "{byte:02x}");
            hex
        })
}

fn decode_digest(hex: &str) -> Option<[u8; 32]> {
    let bytes = hex.as_bytes();
    if bytes.len() != 64 {
        return None;
    }
    let nibble = |byte: u8| match byte {
        b'0'..=b'9' => Some(byte - b'0'),
        b'a'..=b'f' => Some(byte - b'a' + 10),
        _ => None,
    };
    let mut digest = [0_u8; 32];
    for (slot, pair) in digest.iter_mut().zip(bytes.as_chunks::<2>().0) {
        *slot = (nibble(pair[0])? << 4) | nibble(pair[1])?;
    }
    Some(digest)
}

/// The admitted nested threads a member ledger row holds, with their stamps.
/// Only [`TOOL_LEDGER_KEY`] is accepted; any other key with prefix
/// [`TOOL_LEDGER_KEY_PREFIX`] (including `v1`, `v3`, or unknown future versions)
/// fails closed as corrupt.
fn ledger_entries(
    member: &str,
    latest: Option<&Checkpoint>,
    allow_orch_v1: bool,
) -> Result<Vec<LedgerStamp>, PostgresCheckpointError> {
    let Some(latest) = latest else {
        return Ok(Vec::new());
    };
    if latest
        .state
        .keys()
        .any(|key| key.starts_with(TOOL_LEDGER_KEY_PREFIX) && key != TOOL_LEDGER_KEY)
    {
        return Err(PostgresCheckpointError::CorruptStoredState);
    }
    let entries: Vec<LedgerEntry> = latest
        .state
        .get(TOOL_LEDGER_KEY)
        .cloned()
        .map(serde_json::from_value)
        .transpose()
        .map_err(|_| PostgresCheckpointError::CorruptStoredState)?
        .unwrap_or_default();
    if entries.len() > MAX_TOOL_PIPELINE_THREADS_PER_MEMBER {
        return Err(PostgresCheckpointError::CorruptStoredState);
    }
    let mut seen_threads = BTreeSet::new();
    entries
        .into_iter()
        .map(|entry| {
            let stamp = entry
                .definition_sha256
                .as_deref()
                .map(|hex| decode_digest(hex).ok_or(PostgresCheckpointError::CorruptStoredState))
                .transpose()?;
            let valid_orch_entry = allow_orch_v1
                && crate::agents::graph::tool_pipeline_threads::is_root_orch_v1_thread(
                    member,
                    &entry.thread,
                );
            if entry.thread.chars().any(char::is_control)
                || entry.thread.contains(TOOL_LEDGER_SEGMENT)
                || (!entry.thread.contains(THREAD_SEGMENT) && !valid_orch_entry)
                || entry.thread.len() > MAX_TOOL_PIPELINE_THREAD_BYTES
                || entry
                    .thread
                    .split('/')
                    .any(|segment| segment.is_empty() || matches!(segment, "." | ".."))
                || !seen_threads.insert(entry.thread.clone())
            {
                return Err(PostgresCheckpointError::CorruptStoredState);
            }
            let Some(entry_depth) = relative_tier_depth(member, &entry.thread) else {
                return Err(PostgresCheckpointError::CorruptStoredState);
            };
            if entry_depth > MAX_TOOL_PIPELINE_DEPTH {
                return Err(PostgresCheckpointError::CorruptStoredState);
            }
            let descendants = admitted_application_paths(&entry.descendant_paths)
                .map_err(|_| PostgresCheckpointError::CorruptStoredState)?
                .into_iter()
                .map(str::to_owned)
                .collect::<Vec<_>>();
            for rel in &descendants {
                if entry
                    .thread
                    .len()
                    .saturating_add(1)
                    .saturating_add(rel.len())
                    > MAX_TOOL_PIPELINE_THREAD_BYTES
                    || entry_depth.saturating_add(rel.split('/').count()) > MAX_TOOL_PIPELINE_DEPTH
                {
                    return Err(PostgresCheckpointError::CorruptStoredState);
                }
            }
            Ok(LedgerStamp {
                thread: entry.thread,
                definition_sha256: stamp,
                descendant_paths: descendants,
            })
        })
        .collect()
}

fn family_thread_ids(root_thread: &str, descendant_paths: &[String]) -> Vec<String> {
    let mut ids = Vec::with_capacity(1 + descendant_paths.len());
    ids.push(root_thread.to_owned());
    for rel in descendant_paths {
        ids.push(format!("{root_thread}/{rel}"));
    }
    ids
}

impl ApplicationCheckpointers {
    /// FU-291 review B: the member's admitted nested threads live in one
    /// ledger thread (`<member>/pt1=ledger`), read by its exact thread (the
    /// `thread_order` index) and appended only after its latest row, under
    /// the ledger writer's row lock (`append_after`).
    ///
    /// Track D2a: writes `TOOL_LEDGER_KEY` (`v2`) storing each `<pt1>` root,
    /// its `definition_sha256` stamp, and (only when non-empty) its exact
    /// sorted relative descendant paths so single-thread entries stay
    /// rolling-compatible while multi-thread rows fail closed on pre-D2a
    /// workers. Every thread in `<pt1>` + `<pt1>/<child>` counts against
    /// `MAX_CHILD_THREADS` (`129`) and is atomically reserved in
    /// `RunFanoutBudget` before the ledger append.
    async fn reserve_in_ledger(
        &self,
        thread: &str,
        definition_sha256: Option<[u8; 32]>,
        descendant_paths: &[String],
    ) -> Result<
        (
            Option<[u8; 32]>,
            Vec<String>,
            Option<ThreadReservationGuard>,
        ),
        GraphError,
    > {
        let ledger_thread = format!("{}{TOOL_LEDGER_SEGMENT}", self.root_thread);
        let ledger = self
            .tool_ledger
            .get_or_try_init(|| async {
                let root = self.for_thread(&self.root_thread)?;
                let origin = root.budget_origin_execution_id.clone();
                root.activate_fanout_child(ledger_thread.clone(), origin.as_deref())
                    .await
            })
            .await?;
        let family_ids = family_thread_ids(thread, descendant_paths);
        // Each conflict means another admission appended; at most the bound
        // can, so this ends.
        for _ in 0..=MAX_TOOL_PIPELINE_THREADS_PER_MEMBER + 1 {
            let latest = ledger.load(&ledger_thread).await?;
            let entries = ledger_entries(
                &self.root_thread,
                latest.as_ref(),
                self.root_admission_enabled,
            )?;
            if let Some(existing) = entries.iter().find(|entry| entry.thread == thread) {
                if existing.descendant_paths != descendant_paths {
                    return Err(PostgresCheckpointError::InvalidScope(
                        "the re-admitted nested pipeline descendant family does not match its ledger stamp",
                    )
                    .into());
                }
                let lease = self
                    .tool_threads
                    .reserve_family_in_run_budget(&family_ids)?;
                return Ok((
                    existing.definition_sha256,
                    existing.descendant_paths.clone(),
                    lease,
                ));
            }
            let existing_threads = entries.iter().fold(0_usize, |acc, entry| {
                acc.saturating_add(1 + entry.descendant_paths.len())
            });
            self.tool_threads.check_room_for_family(
                entries.len(),
                existing_threads,
                family_ids.len(),
            )?;
            let lease = self
                .tool_threads
                .reserve_family_in_run_budget(&family_ids)?;
            let mut entries = entries
                .into_iter()
                .map(|entry| LedgerEntry {
                    thread: entry.thread,
                    definition_sha256: entry.definition_sha256.as_ref().map(encode_digest),
                    descendant_paths: entry.descendant_paths,
                })
                .collect::<Vec<_>>();
            entries.push(LedgerEntry {
                thread: thread.to_owned(),
                definition_sha256: definition_sha256.as_ref().map(encode_digest),
                descendant_paths: descendant_paths.to_vec(),
            });
            let candidate = Checkpoint::new(
                &ledger_thread,
                std::collections::HashMap::from([(
                    TOOL_LEDGER_KEY.to_owned(),
                    serde_json::to_value(&entries)
                        .map_err(|_| PostgresCheckpointError::CorruptStoredState)?,
                )]),
                latest.as_ref().map_or(0, |row| row.step + 1),
                Vec::new(),
            );
            match ParallelCheckpointAppender::append_after(ledger, latest.as_ref(), &candidate)
                .await
            {
                Ok(_) => return Ok((definition_sha256, descendant_paths.to_vec(), lease)),
                Err(error)
                    if crate::state::checkpoint_error_code(&error)
                        .is_some_and(|(code, _)| code == "checkpoint.conflict") =>
                {
                    // `lease` drops here, atomically refunding reserved threads before retry.
                }
                Err(error) => return Err(error),
            }
        }
        Err(PostgresCheckpointError::CheckpointConflict.into())
    }
}

#[async_trait]
impl ToolPipelineAdmission for ApplicationCheckpointers {
    fn tool_threads(&self) -> Arc<ToolPipelineThreads> {
        Arc::clone(&self.tool_threads)
    }

    /// D-3 / D2a: `agent_thread` is either a non-root thread of this static
    /// member family OR an admitted `<pt1>/<inner_agent>` descendant of an
    /// already-registered `/pt1:` call in this member. `<pt1>` and every
    /// `<pt1>/<rel>` descendant are depth-checked, reserved atomically in
    /// `RunFanoutBudget`, stamped in ledger `v2`, and activated in one DB
    /// transaction under the member claim and budget origin before registration.
    async fn admit_tool_pipeline(
        &self,
        agent_thread: &str,
        lineage: &PipelineToolCallLineage,
        definition_sha256: Option<[u8; 32]>,
        descendant_paths: &[String],
    ) -> Result<AdmittedToolPipeline, GraphError> {
        let normalized_paths: Vec<String> = admitted_application_paths(descendant_paths)?
            .into_iter()
            .map(str::to_owned)
            .collect();
        let parent_writer = if agent_thread != self.root_thread
            && let Some(static_agent) = self.threads.get(agent_thread)
        {
            static_agent
        } else if (self.root_admission_enabled
            && (agent_thread == self.root_thread
                || self.tool_threads.is_admitted_orch_agent(agent_thread)))
            || self.tool_threads.is_admitted_agent_descendant(agent_thread)
        {
            self.root_writer()?
        } else {
            return Err(PostgresCheckpointError::InvalidScope(
                "the nested pipeline's Agent thread is not admitted in this family",
            )
            .into());
        };
        let thread_id = tool_pipeline_thread(agent_thread, lineage)?;
        self.admit_family_under_parent(
            parent_writer,
            agent_thread,
            thread_id,
            definition_sha256,
            &normalized_paths,
        )
        .await
    }

    async fn admit_orchestrator_pipeline(
        &self,
        child_thread_id: &str,
        definition_sha256: Option<[u8; 32]>,
        descendant_paths: &[String],
    ) -> Result<AdmittedToolPipeline, GraphError> {
        if !self.root_admission_enabled
            || !crate::agents::graph::tool_pipeline_threads::is_root_orch_v1_thread(
                &self.root_thread,
                child_thread_id,
            )
        {
            return Err(PostgresCheckpointError::InvalidScope(
                "the orchestrator pipeline thread is not admitted in this root family",
            )
            .into());
        }
        let normalized_paths: Vec<String> = admitted_application_paths(descendant_paths)?
            .into_iter()
            .map(str::to_owned)
            .collect();
        let parent_writer = self.root_writer()?;
        self.admit_family_under_parent(
            parent_writer,
            &self.root_thread,
            child_thread_id.to_owned(),
            definition_sha256,
            &normalized_paths,
        )
        .await
    }

    fn admit_orchestrator_agent(&self, agent_thread: &str) -> Result<(), GraphError> {
        if !self.root_admission_enabled {
            return Err(PostgresCheckpointError::InvalidScope(
                "orchestrator agent admission is not enabled on this family",
            )
            .into());
        }
        self.tool_threads
            .register_orch_agent(&self.root_thread, agent_thread)
    }

    async fn persisted_tool_pipeline_fanout_threads(
        &self,
        member_threads: &BTreeSet<String>,
    ) -> Result<Vec<String>, GraphError> {
        let reader = self.root_writer()?;
        let mut ledger_owners_seen = BTreeSet::new();
        let mut checked_threads = BTreeSet::new();
        let mut queue = std::collections::VecDeque::new();
        for seed in std::iter::once(&self.root_thread).chain(member_threads.iter()) {
            if seed.is_empty()
                || seed.len() > MAX_TOOL_PIPELINE_THREAD_BYTES
                || seed.chars().any(char::is_control)
                || seed.contains(TOOL_LEDGER_SEGMENT)
                || seed
                    .split('/')
                    .any(|segment| segment.is_empty() || matches!(segment, "." | ".."))
            {
                continue;
            }
            if ledger_owners_seen.insert(seed.clone()) {
                queue.push_back((seed.clone(), 0_usize));
            }
        }
        let mut holding = Vec::new();
        while let Some((owner, depth)) = queue.pop_front() {
            let ledger_thread = format!("{owner}{TOOL_LEDGER_SEGMENT}");
            if ledger_thread.len() > MAX_TOOL_PIPELINE_THREAD_BYTES {
                continue;
            }
            let ledger_row = reader
                .load_latest_checkpoint_readonly(&ledger_thread)
                .await?;
            let allow_orch_v1 = self.root_admission_enabled && owner == self.root_thread;
            let entries = ledger_entries(&owner, ledger_row.as_ref(), allow_orch_v1)?;
            for entry in entries {
                let family = family_thread_ids(&entry.thread, &entry.descendant_paths);
                for candidate in family {
                    if !checked_threads.insert(candidate.clone()) {
                        continue;
                    }
                    if checked_threads.len()
                        > crate::agents::graph::fanout_budget::MAX_CHILD_THREADS
                    {
                        return Err(PostgresCheckpointError::ResourceExhausted(
                            "the persisted nested tool pipeline scan exceeded the child thread bound",
                        )
                        .into());
                    }
                    if let Some(checkpoint) =
                        reader.load_latest_checkpoint_readonly(&candidate).await?
                        && crate::agents::graph::holds_parallel_occurrence(&checkpoint)
                    {
                        holding.push(candidate.clone());
                    }
                    if depth < MAX_TOOL_PIPELINE_DEPTH
                        && ledger_owners_seen.insert(candidate.clone())
                    {
                        queue.push_back((candidate, depth + 1));
                    }
                }
            }
        }
        Ok(holding)
    }
}

impl ApplicationCheckpointers {
    async fn admit_family_under_parent(
        &self,
        parent_writer: &PostgresCheckpointer,
        agent_thread: &str,
        thread_id: String,
        definition_sha256: Option<[u8; 32]>,
        normalized_paths: &[String],
    ) -> Result<AdmittedToolPipeline, GraphError> {
        let family_ids = family_thread_ids(&thread_id, normalized_paths);
        for candidate in &family_ids {
            let Some(depth) = relative_tier_depth(&self.root_thread, candidate) else {
                return Err(PostgresCheckpointError::InvalidScope(
                    "the nested pipeline thread is invalid or collides with an admitted thread",
                )
                .into());
            };
            if depth > MAX_TOOL_PIPELINE_DEPTH
                || candidate.len() > MAX_TOOL_PIPELINE_THREAD_BYTES
                || self.threads.contains_key(candidate)
            {
                return Err(PostgresCheckpointError::InvalidScope(
                    "the nested pipeline thread is invalid or collides with an admitted thread",
                )
                .into());
            }
        }
        let expected_set: BTreeSet<String> = normalized_paths.iter().cloned().collect();
        let _admission = self.tool_threads.admission().await;
        if let Some(admitted) = self.tool_threads.admitted(&thread_id, agent_thread) {
            if admitted.descendant_paths != expected_set {
                return Err(PostgresCheckpointError::InvalidScope(
                    "the re-admitted nested pipeline descendant family does not match",
                )
                .into());
            }
            return Ok(admitted);
        }
        let (stamp, stamped_paths, lease) = self
            .reserve_in_ledger(&thread_id, definition_sha256, normalized_paths)
            .await?;
        let mut authorities = Vec::with_capacity(family_ids.len());
        for candidate in &family_ids {
            authorities.push(
                parent_writer
                    .scope
                    .authority
                    .for_thread(candidate.clone())?,
            );
        }
        let activated = parent_writer
            .activate_children_for_origin(
                authorities,
                Some(parent_writer.effective_execution_budget_origin()),
            )
            .await?;
        if activated.len() != family_ids.len() {
            return Err(PostgresCheckpointError::CorruptStoredState.into());
        }
        let admitted_paths: BTreeSet<&str> = stamped_paths.iter().map(String::as_str).collect();
        let catalog = ApplicationBranchCatalog::from_admitted_paths(&thread_id, &admitted_paths);
        let family_lease = self
            .run_budget
            .reserve_threads_guarded(family_ids.iter().map(String::as_str))
            .map_err(|_| {
                PostgresCheckpointError::ResourceExhausted(
                    "the run's child thread limit is exceeded",
                )
            })?;
        let family = Arc::new(ApplicationCheckpointers::assemble_with_ancestors(
            activated,
            catalog,
            Arc::clone(&self.run_budget),
            family_lease,
            self.ancestors_for_tool_pipeline(),
        ));
        let writer: Arc<dyn ToolPipelineWriter> = family.clone();
        let admitted = AdmittedToolPipeline {
            thread_id,
            agent_thread: agent_thread.to_owned(),
            writer,
            parallel_authority: Some(family),
            definition_sha256: stamp,
            descendant_paths: stamped_paths.into_iter().collect(),
        };
        for ancestor in &self.ancestor_tool_threads {
            ancestor.register_nested_tool_pipeline_children(agent_thread, &family_ids)?;
        }
        self.tool_threads
            .register_with_lease(admitted.clone(), lease);
        Ok(admitted)
    }
}

#[cfg(test)]
mod tests {
    use super::{ApplicationBranchCatalog, admitted_application_paths};

    /// FU-338 / D2a: a ledger row reads back each admitted thread with its
    /// stamp; a malformed stamp, a foreign thread, duplicate/malformed thread
    /// syntax, depth past 6, or any ledger key other than `v2` is corrupt.
    #[test]
    fn a_ledger_row_reads_back_its_stamps_and_refuses_anything_else() {
        use super::{
            Checkpoint, LedgerEntry, LedgerStamp, TOOL_LEDGER_KEY, decode_digest, encode_digest,
            ledger_entries,
        };
        let row = |key: &str, value: serde_json::Value| {
            Checkpoint::new(
                "m1/pt1=ledger",
                std::collections::HashMap::from([(key.to_owned(), value)]),
                0,
                Vec::new(),
            )
        };
        let digest = [0x5d; 32];
        assert_eq!(encode_digest(&digest), "5d".repeat(32));
        assert_eq!(decode_digest(&encode_digest(&digest)), Some(digest));
        let stamped_v2 = row(
            TOOL_LEDGER_KEY,
            serde_json::json!([
                {
                    "thread": "m1/agent/pt1:a",
                    "definition_sha256": "5d".repeat(32),
                    "descendant_paths": ["sub", "sub/inner"]
                },
                {
                    "thread": "m1/agent/pt1:b",
                    "definition_sha256": null
                },
            ]),
        );
        assert_eq!(
            ledger_entries("m1", Some(&stamped_v2), false).unwrap(),
            [
                LedgerStamp {
                    thread: "m1/agent/pt1:a".to_owned(),
                    definition_sha256: Some(digest),
                    descendant_paths: vec!["sub".to_owned(), "sub/inner".to_owned()],
                },
                LedgerStamp {
                    thread: "m1/agent/pt1:b".to_owned(),
                    definition_sha256: None,
                    descendant_paths: Vec::new(),
                },
            ]
        );
        // Single-thread entries omit `descendant_paths`, staying compatible with pre-D2a workers.
        let single_json = serde_json::to_value(LedgerEntry {
            thread: "m1/agent/pt1:single".to_owned(),
            definition_sha256: Some("5d".repeat(32)),
            descendant_paths: Vec::new(),
        })
        .unwrap();
        assert!(single_json.get("descendant_paths").is_none());
    }

    /// Pre-D2a rollback safety: single-thread D2a `v2` rows omit
    /// `descendant_paths` and deserialize cleanly on a strict pre-D2a reader;
    /// multi-thread rows (and ledger rows containing an inductive nested call,
    /// whose parent entry carries non-empty `descendant_paths`) emit
    /// `descendant_paths` so pre-D2a workers fail closed on unknown fields.
    #[test]
    fn pre_d2a_reader_accepts_single_thread_and_rejects_multithread_v2_rows() {
        use super::LedgerEntry;
        #[derive(Debug, PartialEq, serde::Deserialize)]
        #[serde(deny_unknown_fields)]
        struct PreD2aLedgerEntry {
            thread: String,
            definition_sha256: Option<String>,
        }

        let single_row = serde_json::to_value(vec![LedgerEntry {
            thread: "m1/agent/pt1:a".to_owned(),
            definition_sha256: Some("5d".repeat(32)),
            descendant_paths: Vec::new(),
        }])
        .unwrap();
        let parsed: Vec<PreD2aLedgerEntry> = serde_json::from_value(single_row).unwrap();
        assert_eq!(
            parsed,
            vec![PreD2aLedgerEntry {
                thread: "m1/agent/pt1:a".to_owned(),
                definition_sha256: Some("5d".repeat(32)),
            }]
        );

        let multithread_row = serde_json::to_value(vec![LedgerEntry {
            thread: "m1/agent/pt1:outer".to_owned(),
            definition_sha256: Some("5d".repeat(32)),
            descendant_paths: vec!["sub".to_owned(), "sub/agent".to_owned()],
        }])
        .unwrap();
        let err = serde_json::from_value::<Vec<PreD2aLedgerEntry>>(multithread_row).unwrap_err();
        assert!(err.to_string().contains("unknown field `descendant_paths`"));

        let inductive_row = serde_json::to_value(vec![
            LedgerEntry {
                thread: "m1/agent/pt1:outer".to_owned(),
                definition_sha256: Some("5d".repeat(32)),
                descendant_paths: vec!["sub".to_owned()],
            },
            LedgerEntry {
                thread: "m1/agent/pt1:outer/sub/pt1:inner".to_owned(),
                definition_sha256: Some("5d".repeat(32)),
                descendant_paths: Vec::new(),
            },
        ])
        .unwrap();
        let err = serde_json::from_value::<Vec<PreD2aLedgerEntry>>(inductive_row).unwrap_err();
        assert!(err.to_string().contains("unknown field `descendant_paths`"));
    }

    #[test]
    fn a_ledger_row_refuses_corrupt_unknown_versions_duplicates_and_depth_overflow() {
        use super::{Checkpoint, PostgresCheckpointError, TOOL_LEDGER_KEY, ledger_entries};
        use crate::agents::graph::tool_pipeline_threads::TOOL_LEDGER_KEY_UNSTAMPED;
        let row = |key: &str, value: serde_json::Value| {
            Checkpoint::new(
                "m1/pt1=ledger",
                std::collections::HashMap::from([(key.to_owned(), value)]),
                0,
                Vec::new(),
            )
        };
        let dual_v2_v3 = Checkpoint::new(
            "m1/pt1=ledger",
            std::collections::HashMap::from([
                (
                    TOOL_LEDGER_KEY.to_owned(),
                    serde_json::json!([{"thread": "m1/agent/pt1:a", "definition_sha256": null}]),
                ),
                (
                    "elitea.pipeline.tool-threads.v3".to_owned(),
                    serde_json::json!([{"thread": "m1/agent/pt1:a", "definition_sha256": null}]),
                ),
            ]),
            0,
            Vec::new(),
        );
        for corrupt in [
            dual_v2_v3,
            row(
                "elitea.pipeline.tool-threads.v3",
                serde_json::json!([{"thread": "m1/agent/pt1:a", "definition_sha256": null}]),
            ),
            row(
                "elitea.pipeline.tool-threads.v99",
                serde_json::json!([{"thread": "m1/agent/pt1:a", "definition_sha256": null}]),
            ),
            row(
                TOOL_LEDGER_KEY,
                serde_json::json!([{"thread": "m1/agent/pt1:a", "definition_sha256": "5D".repeat(32)}]),
            ),
            row(
                TOOL_LEDGER_KEY,
                serde_json::json!([{"thread": "m1/agent/pt1:a", "definition_sha256": "5d"}]),
            ),
            row(
                TOOL_LEDGER_KEY,
                serde_json::json!([{"thread": "m2/agent/pt1:a", "definition_sha256": null}]),
            ),
            row(
                TOOL_LEDGER_KEY,
                serde_json::json!([{"thread": "m1/agent/pt1:a", "definition_sha256": null, "x": 1}]),
            ),
            row(
                TOOL_LEDGER_KEY,
                serde_json::json!([{"thread": "m1/agent/pt1:a", "definition_sha256": null, "descendant_paths": ["sub/inner"]}]),
            ),
            row(
                TOOL_LEDGER_KEY,
                serde_json::json!([{"thread": "m1/agent/pt1:a", "definition_sha256": null, "descendant_paths": ["../escape"]}]),
            ),
            // Duplicate `entry.thread`.
            row(
                TOOL_LEDGER_KEY,
                serde_json::json!([
                    {"thread": "m1/agent/pt1:a", "definition_sha256": null},
                    {"thread": "m1/agent/pt1:a", "definition_sha256": null}
                ]),
            ),
            row(TOOL_LEDGER_KEY, serde_json::json!(["m1/agent/pt1:a"])),
            row(
                TOOL_LEDGER_KEY_UNSTAMPED,
                serde_json::json!(["m1/agent/pt1:a"]),
            ),
        ] {
            assert!(matches!(
                ledger_entries("m1", Some(&corrupt), false),
                Err(PostgresCheckpointError::CorruptStoredState)
            ));
        }
    }

    #[test]
    fn a_ledger_row_refuses_malformed_thread_syntax_and_depth_overflow() {
        use super::{Checkpoint, PostgresCheckpointError, TOOL_LEDGER_KEY, ledger_entries};
        let row = |value: serde_json::Value| {
            Checkpoint::new(
                "m1/pt1=ledger",
                std::collections::HashMap::from([(TOOL_LEDGER_KEY.to_owned(), value)]),
                0,
                Vec::new(),
            )
        };
        for corrupt in [
            row(serde_json::json!([{"thread": "m1/agent/pt1:a\n", "definition_sha256": null}])),
            row(serde_json::json!([{"thread": "m1//agent/pt1:a", "definition_sha256": null}])),
            row(serde_json::json!([{"thread": "m1/./pt1:a", "definition_sha256": null}])),
            row(serde_json::json!([{"thread": "m1/../pt1:a", "definition_sha256": null}])),
            row(serde_json::json!([{"thread": "m1/pt1=ledger/pt1:a", "definition_sha256": null}])),
            row(serde_json::json!([{
                "thread": "m1/a1/pt1:h1",
                "definition_sha256": null,
                "descendant_paths": ["d1", "d1/d2", "d1/d2/d3", "d1/d2/d3/d4", "d1/d2/d3/d4/d5"]
            }])),
            row(serde_json::json!([{
                "thread": "m1/a1/pt1:h1/a2/pt1:h2/a3/pt1:h3/a4",
                "definition_sha256": null
            }])),
        ] {
            assert!(matches!(
                ledger_entries("m1", Some(&corrupt), false),
                Err(PostgresCheckpointError::CorruptStoredState)
            ));
        }
    }

    #[test]
    fn branch_catalog_selects_only_exact_admitted_parent_and_owned_node() {
        let paths = [
            "branch",
            "branch/leaf",
            "branch_suffix",
            "nested",
            "nested/branch",
            "nested/branch/leaf",
        ]
        .map(str::to_owned);
        let admitted = admitted_application_paths(&paths).unwrap();
        let catalog = ApplicationBranchCatalog::from_admitted_paths("root", &admitted);
        assert_eq!(
            catalog.for_owned_node("root", "branch").unwrap(),
            ["branch", "branch/leaf"]
        );
        assert_eq!(
            catalog.for_owned_node("root/nested", "branch").unwrap(),
            ["branch", "branch/leaf"]
        );
        assert_eq!(
            catalog.for_owned_node("root", "branch_suffix").unwrap(),
            ["branch_suffix"]
        );
        for (parent, node) in [
            ("other", "branch"),
            ("root/unknown", "branch"),
            ("root/branch", "branch"),
            ("root", "bran"),
            ("root", "branch/leaf"),
            ("root", "branch_suffix/leaf"),
            ("root", "nested/branch"),
        ] {
            assert!(catalog.for_owned_node(parent, node).is_err());
        }
    }

    /// B1 (W3-2): a fan-out child whose owned node has no application path
    /// (a Code or State Modifier node), in a Parallel as in a Map, gets an
    /// empty family; an admitted node keeps exactly its own paths.
    #[test]
    fn a_path_free_child_gets_no_family_in_a_parallel_and_a_map() {
        let paths = ["agent_branch", "agent_branch/leaf"].map(str::to_owned);
        let admitted = admitted_application_paths(&paths).unwrap();
        let catalog = ApplicationBranchCatalog::from_admitted_paths("root", &admitted);
        let parallel = crate::agents::graph::ParallelActivation {
            root_thread_id: "root".to_owned(),
            node_id: "gather".to_owned(),
            step: 1,
            config_digest: [1; 32],
            map: None,
        };
        let mut map_value = serde_json::to_value(&parallel).unwrap();
        map_value["map"] =
            serde_json::json!({"worker_digest": vec![2_u8; 32], "source_digest": vec![3_u8; 32]});
        let map: crate::agents::graph::ParallelActivation =
            serde_json::from_value(map_value).unwrap();
        assert!(map.map.is_some());
        for activation in [&parallel, &map] {
            assert_eq!(
                catalog.for_child(activation, "code_branch", true).unwrap(),
                [] as [&str; 0]
            );
            assert_eq!(
                catalog
                    .for_child(activation, "agent_branch", false)
                    .unwrap(),
                ["agent_branch", "agent_branch/leaf"]
            );
            // R3: a child that owns an application subgraph (an Agent or an
            // inline LLM branch) with no admitted family is refused, never
            // given an empty one.
            assert!(
                catalog
                    .for_child(activation, "unadmitted_agent", false)
                    .is_err()
            );
        }
    }

    #[test]
    fn exact_bounded_paths_require_each_admitted_ancestor() {
        let paths = [
            "child",
            "child/grandchild",
            "child/grandchild/leaf",
            "child/grandchild/leaf/l4",
            "child/grandchild/leaf/l4/l5",
            "child/grandchild/leaf/l4/l5/l6",
            "sibling",
        ]
        .map(str::to_owned);
        assert_eq!(admitted_application_paths(&paths).unwrap().len(), 7);
        for invalid in [
            vec!["child/grandchild"],
            vec!["child", "child"],
            vec!["child", "child//grandchild"],
            vec!["../other"],
            vec!["..", "../other"],
            vec!["."],
            vec![
                "child",
                "child/grandchild",
                "child/grandchild/leaf",
                "child/grandchild/leaf/l4",
                "child/grandchild/leaf/l4/l5",
                "child/grandchild/leaf/l4/l5/l6",
                "child/grandchild/leaf/l4/l5/l6/deeper",
            ],
        ] {
            assert!(
                admitted_application_paths(
                    &invalid.into_iter().map(str::to_owned).collect::<Vec<_>>()
                )
                .is_err()
            );
        }
        let oversized = (0..129).map(|n| format!("node_{n}")).collect::<Vec<_>>();
        assert!(admitted_application_paths(&oversized).is_err());
    }
}
