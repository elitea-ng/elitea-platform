//! One bounded assembly path across saved graphs and ordinary Agents.

use elitea_object_ids::{ApplicationId, ApplicationVersionId};
use std::collections::BTreeSet;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};

use super::{
    MAX_AGENT_TIERS, MAX_APPLICATION_HOPS, MAX_EDGE_TRAVERSALS, MAX_SKIPPED_APPLICATION_CHILDREN,
    NativeAgentAssemblyError, NativeAgentAssemblyErrorCode, SkippedApplicationChild,
    invalid_configuration, resource_exhausted,
};
use crate::agents::pipeline::composition::MAX_PIPELINE_COMPOSITION_DEPTH;
use crate::toolkits::LeftOutToolkit;
use elitea_agent_runtime::delegation::DelegationScope;
use elitea_agent_runtime::toolkits::governed::GovernedOperationClient;

pub(in crate::agents) const MAX_MATERIALIZATION_VERSION_BYTES: usize = 4 * 1024 * 1024;

/// Most left-out toolkits one assembly names (the notice's own entry bound).
const MAX_LEFT_OUT_TOOLKITS: usize = crate::agents::skipped_capabilities::MAX_SKIPPED_CAPABILITIES;

/// The typed cause every composition bound violation carries: a cycle, nesting past a tier,
/// depth or scope bound, the hop or checkpoint-path budget, or a pausing pipeline tool a graph
/// root cannot continue. Main checks the same bounds when a composition is saved. These are authoring errors of the saved composition, not runtime
/// unavailability, so they are refused (`native_agent_lifecycle::assembly_failure` turns the
/// cause into its registered readable terminal) and never degrade into a skipped attachment.
pub(crate) const COMPOSITION_BOUND_CODE: &str = "application.composition_bound";

/// Which bound a composition violated; data-free, logged with the cause.
pub(crate) mod bound {
    pub(crate) const CYCLE: &str = "cycle";
    pub(crate) const AGENT_TIERS: &str = "agent_tiers";
    pub(crate) const PIPELINE_DEPTH: &str = "pipeline_depth";
    pub(crate) const ORDINARY_GRAPH_SCOPES: &str = "ordinary_graph_scopes";
    pub(crate) const APPLICATION_HOPS: &str = "application_hops";
    pub(crate) const CHECKPOINT_PATHS: &str = "checkpoint_paths";
    pub(crate) const STATIC_PAUSE_UNDER_GRAPH_ROOT: &str = "static_pause_under_graph_root";
}

/// Mark `error` as a composition bound violation (see [`COMPOSITION_BOUND_CODE`]).
pub(crate) const fn composition_bound(
    error: NativeAgentAssemblyError,
    detail: &'static str,
) -> NativeAgentAssemblyError {
    error.with_cause(COMPOSITION_BOUND_CODE, Some(detail))
}

/// Whether `error` is a composition bound violation, which is refused, never skipped.
pub(crate) fn is_composition_bound(error: &NativeAgentAssemblyError) -> bool {
    error
        .cause()
        .is_some_and(|cause| cause.code() == COMPOSITION_BOUND_CODE)
}

/// The typed cause of a composition whose loaded versions exceed the byte budget. Main cannot
/// measure the frozen version documents the Worker loads, so this is not a save-time bound: an
/// attachment that would exceed it is skipped and named (`too_large`) where the caller can
/// degrade, and a root that cannot load its own composition ends with its own registered
/// terminal (`RuntimeFailureKind::ApplicationCompositionTooLarge`).
pub(crate) const COMPOSITION_SIZE_CODE: &str = "application.composition_size";

/// The byte budget of one composition is exhausted (see [`COMPOSITION_SIZE_CODE`]).
pub(crate) fn composition_size() -> NativeAgentAssemblyError {
    resource_exhausted().with_cause(COMPOSITION_SIZE_CODE, None)
}

/// Whether `error` is an exhausted composition byte budget.
pub(crate) fn is_composition_size(error: &NativeAgentAssemblyError) -> bool {
    error
        .cause()
        .is_some_and(|cause| cause.code() == COMPOSITION_SIZE_CODE)
}

/// How the saved applications of one graph conversation continue.
///
/// Every conversation this worker starts continues `Scoped`: each graph Agent call owns an
/// original-call receipt, nested ordinary Agents and pipeline attachments are materialized, and
/// static pauses continue through the typed coordinator. `LegacyUnscoped` is data compatibility,
/// not a switch: it is chosen only for a conversation that an older worker left paused inside an
/// application call, whose checkpoint holds no graph-call receipt (see
/// `pipeline::continuation_for_checkpoint`).
#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
pub(in crate::agents) enum ApplicationContinuation {
    #[default]
    Scoped,
    LegacyUnscoped,
}

pub(in crate::agents) type BoundSubgraphKey = ((ApplicationId, ApplicationVersionId), String, bool);
type BoundSubgraphSet = Arc<Mutex<BTreeSet<BoundSubgraphKey>>>;

/// Immutable branch ancestry. Siblings share only bounded assembly counters.
#[derive(Clone)]
pub(in crate::agents) struct ApplicationMaterializationPath {
    ancestors: Vec<(ApplicationId, ApplicationVersionId)>,
    agent_tier: usize,
    pipeline_depth: usize,
    hops: Arc<AtomicUsize>,
    edges: Arc<AtomicUsize>,
    counted_agent_hops: Arc<Mutex<BTreeSet<(ApplicationId, ApplicationVersionId)>>>,
    counted_pipeline_hops: Arc<Mutex<BTreeSet<(ApplicationId, ApplicationVersionId)>>>,
    version_bytes: Arc<AtomicUsize>,
    admitted_agent_versions: Arc<Mutex<BTreeSet<(ApplicationId, ApplicationVersionId)>>>,
    admitted_pipeline_versions: Arc<Mutex<BTreeSet<(ApplicationId, ApplicationVersionId)>>>,
    bound_agent_subgraphs: BoundSubgraphSet,
    bound_pipeline_subgraphs: BoundSubgraphSet,
    suspend_edge_charges: bool,
    /// Every unbuildable attachment skipped anywhere below the root (FU-243). Shared like the
    /// hop counter, so the root names an attachment a pipeline `agent` node's Agent left out
    /// however deep it sits. Bounded by `MAX_SKIPPED_APPLICATION_CHILDREN`.
    skipped: Arc<Mutex<BTreeSet<SkippedApplicationChild>>>,
    /// Every toolkit a nested agent or pipeline below the root left out
    /// because its settings or credential cannot be used (#3598). Shared like
    /// `skipped`, so the root names it on its notice. Bounded by
    /// `MAX_LEFT_OUT_TOOLKITS`.
    left_out_toolkits: Arc<Mutex<Vec<LeftOutToolkit>>>,
    continuation: ApplicationContinuation,
    graph_agent_scopes: usize,
    native_graph_root: bool,
    /// Whether an ordinary saved Agent or a fan-out member Agent lies on this
    /// path: a pipeline below an ordinary Agent runs as that Agent's tool, not
    /// as a node of the root graph (FU-249), while a durable `/pt1:` tool
    /// pipeline below a fan-out member Agent carries `parallel_binding` and
    /// `parallel_authority` (Wave C1).
    agent_context: AgentContext,
    /// The caller's place in the run's delegation chain (ADR-0044 decision
    /// 3): its effective grants and its combined depth. A saved agent or
    /// pipeline built on this path is narrowed against it.
    delegation: DelegationScope,
    /// The run's governed seam (ADR-0039, #1474): every nested agent and
    /// saved pipeline on this path redeems its credentials through it.
    /// `None` on a legacy run.
    governed: Option<Arc<GovernedOperationClient>>,
}

#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
enum AgentContext {
    #[default]
    None,
    Ordinary,
    FanoutMemberPending,
    FanoutMember,
}

impl Default for ApplicationMaterializationPath {
    fn default() -> Self {
        Self::new(ApplicationContinuation::Scoped)
    }
}

impl ApplicationMaterializationPath {
    pub(in crate::agents) fn new(continuation: ApplicationContinuation) -> Self {
        Self {
            ancestors: Vec::new(),
            agent_tier: 1,
            pipeline_depth: 0,
            hops: Arc::default(),
            edges: Arc::default(),
            counted_agent_hops: Arc::default(),
            counted_pipeline_hops: Arc::default(),
            version_bytes: Arc::default(),
            admitted_agent_versions: Arc::default(),
            admitted_pipeline_versions: Arc::default(),
            bound_agent_subgraphs: Arc::default(),
            bound_pipeline_subgraphs: Arc::default(),
            suspend_edge_charges: false,
            skipped: Arc::default(),
            left_out_toolkits: Arc::default(),
            continuation,
            graph_agent_scopes: 0,
            native_graph_root: false,
            agent_context: AgentContext::None,
            delegation: DelegationScope::default(),
            governed: None,
        }
    }

    /// This path with the run's governed seam (#1474). `None` keeps a legacy
    /// path unchanged.
    #[must_use]
    pub(in crate::agents) fn with_governed(
        mut self,
        governed: Option<Arc<GovernedOperationClient>>,
    ) -> Self {
        self.governed = governed;
        self
    }

    /// The run's governed seam on this path; `None` on a legacy run.
    pub(in crate::agents) const fn governed(&self) -> Option<&Arc<GovernedOperationClient>> {
        self.governed.as_ref()
    }

    /// This path under `scope`: the root's own grants and policy, or a
    /// callee's narrowed grants once its delegation was admitted.
    #[must_use]
    pub(in crate::agents) fn with_delegation(mut self, scope: DelegationScope) -> Self {
        self.delegation = scope;
        self
    }

    /// The caller's delegation scope on this path.
    pub(in crate::agents) const fn delegation(&self) -> &DelegationScope {
        &self.delegation
    }

    pub(in crate::agents) fn native_graph(continuation: ApplicationContinuation) -> Self {
        let mut path = Self::new(continuation);
        // A native graph occupies the root graph depth without a saved tool hop.
        path.pipeline_depth = 1;
        path.native_graph_root = true;
        path
    }

    /// The conversation's root is a pipeline graph, not an ordinary Agent.
    pub(in crate::agents) const fn has_native_graph_root(&self) -> bool {
        self.native_graph_root
    }

    /// Only pipelines between the root graph and here: a saved pipeline at
    /// this path runs as a subgraph of the root graph, so a Parallel in it
    /// binds through the run's binding (FU-249).
    pub(in crate::agents) const fn is_graph_path(&self) -> bool {
        self.native_graph_root && matches!(self.agent_context, AgentContext::None)
    }

    /// Whether this path sits beneath a fan-out-owned Agent node (which
    /// forwards `MemberToolPipelines::parallel_binding` to durable `/pt1:`
    /// tool pipelines).
    pub(in crate::agents) const fn is_under_fanout_member(&self) -> bool {
        matches!(self.agent_context, AgentContext::FanoutMember)
    }

    /// Distinguish `AgentContext` variants in assembly caches so distinct
    /// parent contexts never share a compiled child entry.
    pub(in crate::agents) const fn agent_context_cache_key(&self) -> u8 {
        match self.agent_context {
            AgentContext::None => 0,
            AgentContext::Ordinary => 1,
            AgentContext::FanoutMemberPending => 2,
            AgentContext::FanoutMember => 3,
        }
    }

    pub(in crate::agents) const fn is_scoped(&self) -> bool {
        matches!(self.continuation, ApplicationContinuation::Scoped)
    }

    pub(in crate::agents) fn for_graph_agent(&self) -> Result<Self, NativeAgentAssemblyError> {
        self.for_graph_agent_in_fanout(false)
    }

    pub(in crate::agents) fn for_graph_agent_in_fanout(
        &self,
        in_fanout: bool,
    ) -> Result<Self, NativeAgentAssemblyError> {
        // Each ordinary graph scope needs one exact activation frame.
        if self.graph_agent_scopes
            >= crate::agents::pipeline::scoped_applications::MAX_ORDINARY_GRAPH_SCOPES
        {
            return Err(composition_bound(
                super::unsupported_capability(),
                bound::ORDINARY_GRAPH_SCOPES,
            ));
        }
        let mut path = self.clone();
        path.graph_agent_scopes += 1;
        path.agent_context = if in_fanout {
            AgentContext::FanoutMemberPending
        } else {
            AgentContext::Ordinary
        };
        Ok(path)
    }

    pub(in crate::agents) fn enter_agent(
        &self,
        identity: (ApplicationId, ApplicationVersionId),
    ) -> Result<Self, NativeAgentAssemblyError> {
        self.enter_agent_with_hop(identity, true)
    }

    pub(in crate::agents) fn enter_agent_with_hop(
        &self,
        identity: (ApplicationId, ApplicationVersionId),
        charge_hop: bool,
    ) -> Result<Self, NativeAgentAssemblyError> {
        if self.agent_tier >= MAX_AGENT_TIERS {
            return Err(composition_bound(resource_exhausted(), bound::AGENT_TIERS));
        }
        let first_visit = self
            .counted_agent_hops
            .lock()
            .map_or(true, |mut seen| seen.insert(identity));
        let mut next = self.enter(identity, charge_hop && first_visit)?;
        next.agent_tier += 1;
        next.agent_context = match self.agent_context {
            AgentContext::FanoutMemberPending => AgentContext::FanoutMember,
            AgentContext::None | AgentContext::Ordinary | AgentContext::FanoutMember => {
                AgentContext::Ordinary
            }
        };
        Ok(next)
    }

    pub(in crate::agents) const fn is_subtree_edge_charges_suspended(&self) -> bool {
        self.suspend_edge_charges
    }

    #[must_use]
    pub(in crate::agents) fn without_subtree_edge_charges(&self) -> Self {
        let mut next = self.clone();
        next.suspend_edge_charges = true;
        next
    }

    pub(in crate::agents) fn is_agent_subgraph_bound(
        &self,
        key: &((ApplicationId, ApplicationVersionId), String, bool),
    ) -> bool {
        self.bound_agent_subgraphs
            .lock()
            .is_ok_and(|seen| seen.contains(key))
    }

    pub(in crate::agents) fn mark_agent_subgraph_bound(
        &self,
        key: ((ApplicationId, ApplicationVersionId), String, bool),
    ) {
        if let Ok(mut seen) = self.bound_agent_subgraphs.lock() {
            seen.insert(key);
        }
    }

    pub(in crate::agents) fn is_pipeline_subgraph_bound(
        &self,
        key: &((ApplicationId, ApplicationVersionId), String, bool),
    ) -> bool {
        self.bound_pipeline_subgraphs
            .lock()
            .is_ok_and(|seen| seen.contains(key))
    }

    pub(in crate::agents) fn mark_pipeline_subgraph_bound(
        &self,
        key: ((ApplicationId, ApplicationVersionId), String, bool),
    ) {
        if let Ok(mut seen) = self.bound_pipeline_subgraphs.lock() {
            seen.insert(key);
        }
    }

    pub(in crate::agents) fn enter_pipeline(
        &self,
        identity: (ApplicationId, ApplicationVersionId),
    ) -> Result<Self, NativeAgentAssemblyError> {
        // Tool-root depth is zero in the existing saved composition contract.
        if self.pipeline_depth > MAX_PIPELINE_COMPOSITION_DEPTH {
            return Err(composition_bound(
                resource_exhausted(),
                bound::PIPELINE_DEPTH,
            ));
        }
        let first_visit = self
            .counted_pipeline_hops
            .lock()
            .map_or(true, |mut seen| seen.insert(identity));
        let mut next = self.enter(identity, first_visit)?;
        next.pipeline_depth += 1;
        Ok(next)
    }

    fn enter(
        &self,
        identity: (ApplicationId, ApplicationVersionId),
        charge_hop: bool,
    ) -> Result<Self, NativeAgentAssemblyError> {
        if identity.0.is_zero() || identity.1.is_zero() {
            return Err(invalid_configuration());
        }
        if self.ancestors.contains(&identity) {
            return Err(composition_bound(
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::InvalidConfiguration,
                    "the saved application composition contains a cycle",
                ),
                bound::CYCLE,
            ));
        }
        if !self.suspend_edge_charges {
            self.edges
                .try_update(Ordering::Relaxed, Ordering::Relaxed, |value| {
                    (value < MAX_EDGE_TRAVERSALS).then_some(value + 1)
                })
                .map_err(|_| composition_bound(resource_exhausted(), bound::APPLICATION_HOPS))?;
        }
        if charge_hop {
            self.hops
                .try_update(Ordering::Relaxed, Ordering::Relaxed, |value| {
                    (value < MAX_APPLICATION_HOPS).then_some(value + 1)
                })
                .map_err(|_| composition_bound(resource_exhausted(), bound::APPLICATION_HOPS))?;
        }
        let mut next = self.clone();
        next.ancestors.push(identity);
        Ok(next)
    }

    /// Remember attachments this assembly left out, for the root's skipped notice.
    pub(in crate::agents) fn record_skipped(&self, children: &[SkippedApplicationChild]) {
        if children.is_empty() {
            return;
        }
        // A poisoned set only loses notice entries, never assembly correctness.
        let Ok(mut skipped) = self.skipped.lock() else {
            return;
        };
        for child in children {
            if skipped.len() >= MAX_SKIPPED_APPLICATION_CHILDREN {
                break;
            }
            skipped.insert(child.clone());
        }
    }

    /// Every attachment left out anywhere in this assembly, in a stable order.
    pub(in crate::agents) fn skipped(&self) -> Vec<SkippedApplicationChild> {
        self.skipped
            .lock()
            .map(|skipped| skipped.iter().cloned().collect())
            .unwrap_or_default()
    }

    /// Remember toolkits a nested build left out (#3598), for the root's notice.
    pub(in crate::agents) fn record_left_out_toolkits(&self, toolkits: &[LeftOutToolkit]) {
        if toolkits.is_empty() {
            return;
        }
        // A poisoned list only loses notice entries, never assembly correctness.
        let Ok(mut recorded) = self.left_out_toolkits.lock() else {
            return;
        };
        for toolkit in toolkits {
            if recorded.len() >= MAX_LEFT_OUT_TOOLKITS {
                break;
            }
            if !recorded.contains(toolkit) {
                recorded.push(toolkit.clone());
            }
        }
    }

    /// How many left-out toolkits are recorded now, for [`Self::forget_left_out_since`].
    pub(in crate::agents) fn left_out_mark(&self) -> usize {
        self.left_out_toolkits
            .lock()
            .map(|recorded| recorded.len())
            .unwrap_or_default()
    }

    /// Drop what a child recorded after `mark` when the child itself was not
    /// built: the root never names a toolkit of an agent that does not run.
    pub(in crate::agents) fn forget_left_out_since(&self, mark: usize) {
        if let Ok(mut recorded) = self.left_out_toolkits.lock() {
            recorded.truncate(mark);
        }
    }

    /// Every toolkit left out anywhere in this assembly, in the order found.
    pub(in crate::agents) fn left_out_toolkits(&self) -> Vec<LeftOutToolkit> {
        self.left_out_toolkits
            .lock()
            .map(|recorded| recorded.clone())
            .unwrap_or_default()
    }

    pub(in crate::agents) fn admit_agent_version_once(
        &self,
        identity: (ApplicationId, ApplicationVersionId),
        version: &serde_json::Map<String, serde_json::Value>,
    ) -> Result<(), NativeAgentAssemblyError> {
        let first_admit = self
            .admitted_agent_versions
            .lock()
            .map_or(true, |mut seen| seen.insert(identity));
        if !first_admit {
            return Ok(());
        }
        self.admit_version(version)
    }

    pub(in crate::agents) fn admit_pipeline_version_once(
        &self,
        identity: (ApplicationId, ApplicationVersionId),
        version: &serde_json::Map<String, serde_json::Value>,
    ) -> Result<(), NativeAgentAssemblyError> {
        let first_admit = self
            .admitted_pipeline_versions
            .lock()
            .map_or(true, |mut seen| seen.insert(identity));
        if !first_admit {
            return Ok(());
        }
        self.admit_version(version)
    }

    pub(in crate::agents) fn admit_version(
        &self,
        version: &serde_json::Map<String, serde_json::Value>,
    ) -> Result<(), NativeAgentAssemblyError> {
        let bytes = serde_json::to_vec(version)
            .map_err(|_| invalid_configuration())?
            .len();
        self.version_bytes
            .try_update(Ordering::Relaxed, Ordering::Relaxed, |value| {
                value
                    .checked_add(bytes)
                    .filter(|total| *total <= MAX_MATERIALIZATION_VERSION_BYTES)
            })
            .map_err(|_| composition_size())?;
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn fanout_member_context_does_not_leak_to_nested_or_unowned_agents() {
        let root = ApplicationMaterializationPath::new(ApplicationContinuation::Scoped);
        let fanout_pending = root
            .for_graph_agent_in_fanout(true)
            .expect("fanout pending");
        assert!(!fanout_pending.is_under_fanout_member());
        let fanout_agent = fanout_pending
            .enter_agent_with_hop(
                (
                    ApplicationId::from_test_number(1),
                    ApplicationVersionId::from_test_number(1),
                ),
                true,
            )
            .expect("fanout agent");
        assert!(fanout_agent.is_under_fanout_member());

        // Parallel -> ScopedAgent -> ordinary_sub_agent -> pipeline(Parallel).
        let ordinary_sub = fanout_agent
            .enter_agent_with_hop(
                (
                    ApplicationId::from_test_number(2),
                    ApplicationVersionId::from_test_number(2),
                ),
                true,
            )
            .expect("ordinary nested agent");
        assert!(
            !ordinary_sub.is_under_fanout_member(),
            "nested ordinary agent must not inherit FanoutMember"
        );
        assert!(!ordinary_sub.is_graph_path());

        // Parallel -> ScopedAgent -> /pt1: -> unowned_agent -> pipeline(Parallel).
        let unowned_agent = fanout_agent
            .for_graph_agent_in_fanout(false)
            .expect("unowned graph agent");
        assert!(
            !unowned_agent.is_under_fanout_member(),
            "non-fan-out graph agent must not inherit FanoutMember"
        );
        assert!(!unowned_agent.is_graph_path());
        assert_eq!(root.agent_context_cache_key(), 0);
        assert_eq!(ordinary_sub.agent_context_cache_key(), 1);
        assert_eq!(fanout_pending.agent_context_cache_key(), 2);
        assert_eq!(fanout_agent.agent_context_cache_key(), 3);
    }
}
