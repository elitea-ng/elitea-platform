//! Admit a bounded frozen pipeline tree before runtime binding.

use std::collections::{BTreeMap, BTreeSet};
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;

use elitea_agent_runtime::delegation::DelegationScope;
use elitea_object_ids::{ApplicationId, ApplicationVersionId, ProjectId};
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

use super::{
    AdmittedToolSnapshot, ClaimBoundRuntimeContextAuthority, FrozenToolKind, FrozenToolSnapshot,
    NativeAgentAssemblyError, NativeAgentAssemblyErrorCode, OrdinaryNoToolProfile,
    PipelineDefinition, PipelineExecutionProfile, PlatformClient, ToolAdmissionPolicy,
    invalid_pipeline_tool_scope,
};
use crate::agents::application_tools::{bound, composition_bound, composition_size};

// Match the nested interrupt parser and shared composition contract.
pub(crate) const MAX_PIPELINE_COMPOSITION_DEPTH: usize = 6;
const MAX_PIPELINE_COMPOSITION_HOPS: usize = 32;
const MAX_PIPELINE_EDGE_TRAVERSALS: usize = 64;
pub(crate) const MAX_PIPELINE_CHECKPOINT_PATHS: usize = 128;
const MAX_COMPOSITION_VERSION_BYTES: usize = 4 * 1024 * 1024;

/// One exact saved revision admitted for a descendant graph thread.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PipelineCheckpointRevision {
    pub(crate) application_id: ApplicationId,
    pub(crate) version_id: ApplicationVersionId,
    pub(crate) definition_digest: [u8; 32],
}

/// Paths are relative ADK node paths. They authorize no arbitrary prefix.
#[derive(Clone, Default, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PipelineCheckpointCatalog {
    pub(crate) root: Option<PipelineCheckpointRevision>,
    pub(crate) descendants: BTreeMap<String, PipelineCheckpointRevision>,
}

pub(super) struct AdmittedSavedPipeline {
    pub(super) version: Map<String, Value>,
    pub(super) profile: PipelineExecutionProfile,
    pub(super) children: BTreeMap<String, Arc<AdmittedSavedPipeline>>,
    pub(super) revision: PipelineCheckpointRevision,
    /// Main's frozen definition digest of this version (the one its freeze
    /// captured for the run), when Main served one (W3-2b).
    pub(super) frozen_definition_sha256: Option<[u8; 32]>,
    /// The pipeline's declared data classes (its agent registry row; ADR-0044
    /// decision 3). Empty declares none.
    pub(super) data_classes: BTreeSet<String>,
}

pub(super) struct AdmittedPipelineComposition {
    pub(super) children: BTreeMap<String, Arc<AdmittedSavedPipeline>>,
    pub(super) checkpoint_paths: Vec<String>,
}

/// One loaded frozen version, its declared data classes and Main's frozen
/// definition digest.
type LoadedVersion = (Map<String, Value>, BTreeSet<String>, Option<[u8; 32]>);

/// Cache key isolating admitted diamond subgraphs by `(application_id, version_id, effective_grant_digest)`.
#[derive(Clone, Debug, Eq, Ord, PartialEq, PartialOrd)]
struct AdmittedSubgraphKey {
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
    effective_grant_digest: String,
}

#[derive(Clone)]
struct AdmittedSubgraphEntry {
    admitted: Arc<AdmittedSavedPipeline>,
    subtree_depth: usize,
}

#[derive(Default)]
struct AdmittedSubgraphCache {
    entries: BTreeMap<AdmittedSubgraphKey, AdmittedSubgraphEntry>,
}

impl AdmittedSubgraphCache {
    fn get(&self, key: &AdmittedSubgraphKey) -> Option<&AdmittedSubgraphEntry> {
        self.entries.get(key)
    }

    fn insert(&mut self, key: AdmittedSubgraphKey, entry: AdmittedSubgraphEntry) {
        self.entries.insert(key, entry);
    }
}

fn admitted_subtree_depth(children: &BTreeMap<String, Arc<AdmittedSavedPipeline>>) -> usize {
    children
        .values()
        .map(|child| 1 + admitted_subtree_depth(&child.children))
        .max()
        .unwrap_or(0)
}

struct CompositionAdmission<'a> {
    platform: &'a PlatformClient,
    authority: &'a ClaimBoundRuntimeContextAuthority,
    project_id: ProjectId,
    policy: &'a Arc<ToolAdmissionPolicy>,
    resolving: BTreeSet<(ApplicationId, ApplicationVersionId)>,
    versions: BTreeMap<(ApplicationId, ApplicationVersionId), LoadedVersion>,
    subgraphs: AdmittedSubgraphCache,
    counted_hops: BTreeSet<(ApplicationId, ApplicationVersionId)>,
    hops: usize,
    edges: usize,
    version_bytes: usize,
}

type AdmissionFuture<'a> = Pin<
    Box<
        dyn Future<Output = Result<Arc<AdmittedSavedPipeline>, NativeAgentAssemblyError>>
            + Send
            + 'a,
    >,
>;

impl CompositionAdmission<'_> {
    async fn load_or_cached_version(
        &mut self,
        identity: (ApplicationId, ApplicationVersionId),
    ) -> Result<LoadedVersion, NativeAgentAssemblyError> {
        if let Some(loaded) = self.versions.get(&identity) {
            return Ok(loaded.clone());
        }
        if !self.counted_hops.contains(&identity) && self.hops == MAX_PIPELINE_COMPOSITION_HOPS {
            return Err(composition_exhausted(bound::APPLICATION_HOPS));
        }
        let resolved = self
            .platform
            .resolve_application_version(self.authority, identity.0, identity.1)
            .await
            .map_err(crate::agents::application_tools::definition_read_error)?;
        let frozen = resolved
            .saved_agent_fingerprint()
            .map(|fingerprint| fingerprint.definition_digest());
        let (version, data_classes) = resolved.into_parts();
        self.version_bytes = self
            .version_bytes
            .checked_add(
                serde_json::to_vec(&version)
                    .map_err(|_| invalid_pipeline_tool_scope())?
                    .len(),
            )
            .ok_or_else(composition_size)?;
        if self.version_bytes > MAX_COMPOSITION_VERSION_BYTES {
            return Err(composition_size());
        }
        self.versions
            .insert(identity, (version.clone(), data_classes.clone(), frozen));
        Ok((version, data_classes, frozen))
    }

    async fn admit_uncached_saved(
        &mut self,
        identity: (ApplicationId, ApplicationVersionId),
        loaded: LoadedVersion,
        fallback: &OrdinaryNoToolProfile,
        depth: usize,
        child_scope: &DelegationScope,
        cache_key: Option<AdmittedSubgraphKey>,
    ) -> Result<Arc<AdmittedSavedPipeline>, NativeAgentAssemblyError> {
        let (mut version, data_classes, frozen_definition_sha256) = loaded;
        let mut profile = PipelineExecutionProfile::from_nested_version(&version, fallback)?;
        // SEC-5E4-05: strip db_action_snapshot from the long-lived
        // AdmittedSavedPipeline.version JSON immediately after parsing
        // it into profile.db_action_snapshot (Zeroizing<String>).
        version.remove("db_action_snapshot");
        let project_id = self.project_id;
        profile.verify_db_action_snapshot_scope(project_id, identity.0, identity.1)?;
        let frozen = FrozenToolSnapshot::from_version_details(&version)
            .map_err(|_| invalid_pipeline_tool_scope())?;
        // ADR-0080: the calls of this pipeline are checked as calls of its
        // version.
        let own_policy = ToolAdmissionPolicy::for_agent_version(self.policy, identity.1);
        profile.validate_tool_snapshot(&frozen, &own_policy)?;
        let admitted = frozen.apply_policy(self.policy);
        let children = self
            .children(&profile, &admitted, depth, child_scope)
            .await?;
        let subtree_depth = admitted_subtree_depth(&children);
        let revision = PipelineCheckpointRevision {
            application_id: identity.0,
            version_id: identity.1,
            definition_digest: profile.definition().definition_digest(),
        };
        let admitted_pipeline = Arc::new(AdmittedSavedPipeline {
            version,
            profile,
            children,
            revision,
            frozen_definition_sha256,
            data_classes,
        });
        if let Some(key) = cache_key {
            self.subgraphs.insert(
                key,
                AdmittedSubgraphEntry {
                    admitted: Arc::clone(&admitted_pipeline),
                    subtree_depth,
                },
            );
        }
        Ok(admitted_pipeline)
    }

    fn saved<'a>(
        &'a mut self,
        identity: (ApplicationId, ApplicationVersionId),
        project_id: Option<ProjectId>,
        fallback: &'a OrdinaryNoToolProfile,
        depth: usize,
        caller_scope: &'a DelegationScope,
    ) -> AdmissionFuture<'a> {
        Box::pin(async move {
            if identity.0.is_zero()
                || identity.1.is_zero()
                || project_id.is_some_and(|project| project != self.project_id)
            {
                return Err(invalid_pipeline_tool_scope());
            }
            if depth > MAX_PIPELINE_COMPOSITION_DEPTH {
                return Err(composition_exhausted(bound::PIPELINE_DEPTH));
            }
            if !self.resolving.insert(identity) {
                return Err(composition_bound(
                    NativeAgentAssemblyError::new(
                        NativeAgentAssemblyErrorCode::InvalidConfiguration,
                        "the saved pipeline composition contains a cycle",
                    ),
                    bound::CYCLE,
                ));
            }
            let result = async {
                if self.edges == MAX_PIPELINE_EDGE_TRAVERSALS {
                    return Err(composition_exhausted(bound::APPLICATION_HOPS));
                }
                self.edges += 1;
                let loaded = self.load_or_cached_version(identity).await?;
                let mut tools_for_grant = loaded
                    .0
                    .get("tools")
                    .and_then(Value::as_array)
                    .cloned()
                    .unwrap_or_default();
                let delegated = caller_scope.delegate_edge(
                    Some(identity.0),
                    &mut tools_for_grant,
                    &loaded.1,
                    self.policy.egress().policy(),
                );
                let cache_key = delegated
                    .as_ref()
                    .ok()
                    .map(|delegation| AdmittedSubgraphKey {
                        application_id: identity.0,
                        version_id: identity.1,
                        effective_grant_digest: delegation.evidence.effective_grant_digest.clone(),
                    });
                if let Some(key) = cache_key.as_ref()
                    && let Some(entry) = self.subgraphs.get(key)
                {
                    if depth + entry.subtree_depth > MAX_PIPELINE_COMPOSITION_DEPTH {
                        return Err(composition_exhausted(bound::PIPELINE_DEPTH));
                    }
                    return Ok(Arc::clone(&entry.admitted));
                }
                if self.counted_hops.insert(identity) {
                    if self.hops == MAX_PIPELINE_COMPOSITION_HOPS {
                        return Err(composition_exhausted(bound::APPLICATION_HOPS));
                    }
                    self.hops += 1;
                }
                let child_scope = delegated
                    .as_ref()
                    .map_or(caller_scope, |delegation| &delegation.scope);
                self.admit_uncached_saved(identity, loaded, fallback, depth, child_scope, cache_key)
                    .await
            }
            .await;
            self.resolving.remove(&identity);
            result
        })
    }

    async fn children(
        &mut self,
        profile: &PipelineExecutionProfile,
        snapshot: &AdmittedToolSnapshot<'_>,
        depth: usize,
        caller_scope: &DelegationScope,
    ) -> Result<BTreeMap<String, Arc<AdmittedSavedPipeline>>, NativeAgentAssemblyError> {
        let aliases = profile
            .definition()
            .application_selections()
            .map(|selection| selection.alias().to_owned())
            .collect::<BTreeSet<_>>();
        let mut references = Vec::new();
        for alias in aliases {
            let mut matching = snapshot
                .iter()
                .filter(|reference| reference.toolkit_name() == alias);
            let reference = matching.next().ok_or_else(invalid_pipeline_tool_scope)?;
            if matching.next().is_some() || reference.kind() != FrozenToolKind::Application {
                return Err(invalid_pipeline_tool_scope());
            }
            match reference.application_agent_type() {
                Some("pipeline") => references.push((
                    alias,
                    reference
                        .application_identity()
                        .ok_or_else(invalid_pipeline_tool_scope)?,
                    reference.application_project_id(),
                )),
                // An ordinary Agent is bound later by its scoped event/catalog owner.
                Some("agent") => {}
                _ => return Err(invalid_pipeline_tool_scope()),
            }
        }
        let mut children = BTreeMap::new();
        for (alias, identity, project_id) in references {
            let child = self
                .saved(
                    identity,
                    project_id,
                    profile.shell(),
                    depth + 1,
                    caller_scope,
                )
                .await?;
            children.insert(alias, child);
        }
        Ok(children)
    }
}

pub(super) async fn admit_root_composition(
    platform: &PlatformClient,
    authority: &ClaimBoundRuntimeContextAuthority,
    project_id: ProjectId,
    policy: &Arc<ToolAdmissionPolicy>,
    profile: &PipelineExecutionProfile,
    snapshot: &AdmittedToolSnapshot<'_>,
    delegation: &DelegationScope,
) -> Result<AdmittedPipelineComposition, NativeAgentAssemblyError> {
    let mut admission = CompositionAdmission {
        platform,
        authority,
        project_id,
        policy,
        resolving: BTreeSet::new(),
        versions: BTreeMap::new(),
        subgraphs: AdmittedSubgraphCache::default(),
        counted_hops: BTreeSet::new(),
        hops: 0,
        edges: 0,
        version_bytes: 0,
    };
    let children = admission.children(profile, snapshot, 0, delegation).await?;
    let checkpoint_paths = composition_paths(profile.definition(), &children)?;
    Ok(AdmittedPipelineComposition {
        children,
        checkpoint_paths,
    })
}

#[allow(clippy::too_many_arguments)] // Existing explicit frozen admission owners.
pub(super) async fn admit_tool_composition(
    platform: &PlatformClient,
    authority: &ClaimBoundRuntimeContextAuthority,
    project_id: ProjectId,
    policy: &Arc<ToolAdmissionPolicy>,
    identity: (ApplicationId, ApplicationVersionId),
    selected_project_id: Option<ProjectId>,
    fallback: &OrdinaryNoToolProfile,
    delegation: &DelegationScope,
) -> Result<Arc<AdmittedSavedPipeline>, NativeAgentAssemblyError> {
    let mut admission = CompositionAdmission {
        platform,
        authority,
        project_id,
        policy,
        resolving: BTreeSet::new(),
        versions: BTreeMap::new(),
        subgraphs: AdmittedSubgraphCache::default(),
        counted_hops: BTreeSet::new(),
        hops: 0,
        edges: 0,
        version_bytes: 0,
    };
    // The tool root is not an ADK subgraph wrapper.
    let admitted = admission
        .saved(identity, selected_project_id, fallback, 0, delegation)
        .await?;
    checkpoint_catalog(&admitted)?;
    Ok(admitted)
}

pub(super) fn composition_paths(
    definition: &PipelineDefinition,
    children: &BTreeMap<String, Arc<AdmittedSavedPipeline>>,
) -> Result<Vec<String>, NativeAgentAssemblyError> {
    let mut paths = BTreeMap::new();
    collect_paths(definition, children, "", 0, &mut paths)?;
    Ok(paths.into_keys().collect())
}

pub(super) fn checkpoint_catalog(
    admitted: &AdmittedSavedPipeline,
) -> Result<PipelineCheckpointCatalog, NativeAgentAssemblyError> {
    let mut paths = BTreeMap::new();
    collect_paths(
        admitted.profile.definition(),
        &admitted.children,
        "",
        0,
        &mut paths,
    )?;
    Ok(PipelineCheckpointCatalog {
        root: Some(admitted.revision.clone()),
        descendants: paths
            .into_iter()
            .filter_map(|(path, revision)| revision.map(|value| (path, value)))
            .collect(),
    })
}

fn collect_paths(
    definition: &PipelineDefinition,
    children: &BTreeMap<String, Arc<AdmittedSavedPipeline>>,
    prefix: &str,
    depth: usize,
    paths: &mut BTreeMap<String, Option<PipelineCheckpointRevision>>,
) -> Result<(), NativeAgentAssemblyError> {
    for (node_id, selection) in definition.application_nodes() {
        let path = if prefix.is_empty() {
            node_id.to_owned()
        } else {
            format!("{prefix}/{node_id}")
        };
        if depth == MAX_PIPELINE_COMPOSITION_DEPTH {
            return Err(composition_exhausted(bound::PIPELINE_DEPTH));
        }
        if paths.len() == MAX_PIPELINE_CHECKPOINT_PATHS {
            return Err(composition_exhausted(bound::CHECKPOINT_PATHS));
        }
        let child = children.get(selection.alias());
        if paths
            .insert(path.clone(), child.map(|child| child.revision.clone()))
            .is_some()
        {
            return Err(invalid_pipeline_tool_scope());
        }
        if let Some(child) = child {
            collect_paths(
                child.profile.definition(),
                &child.children,
                &path,
                depth + 1,
                paths,
            )?;
        }
    }
    // An inline LLM Parallel branch runs in its own checkpoint family too, one
    // level below its pipeline: at the deepest level it is refused as an Agent
    // node is (PM-2; Main's save check refuses the same).
    for node_id in definition.parallel_llm_branch_ids() {
        if depth == MAX_PIPELINE_COMPOSITION_DEPTH {
            return Err(composition_exhausted(bound::PIPELINE_DEPTH));
        }
        let path = if prefix.is_empty() {
            node_id.to_owned()
        } else {
            format!("{prefix}/{node_id}")
        };
        if paths.len() == MAX_PIPELINE_CHECKPOINT_PATHS {
            return Err(composition_exhausted(bound::CHECKPOINT_PATHS));
        }
        if paths.insert(path, None).is_some() {
            return Err(invalid_pipeline_tool_scope());
        }
    }
    Ok(())
}

const fn composition_exhausted(detail: &'static str) -> NativeAgentAssemblyError {
    composition_bound(
        NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::ResourceExhausted,
            "the saved pipeline composition exceeds its resource bound",
        ),
        detail,
    )
}

/// One level of the frozen composition, as a recovery walk descends it (PM-2).
impl crate::agents::session::FrozenRecoveryLevel for BTreeMap<String, Arc<AdmittedSavedPipeline>> {
    fn admitted_aliases(&self) -> BTreeSet<String> {
        self.keys().cloned().collect()
    }

    fn child(
        &self,
        alias: &str,
    ) -> Option<(
        &PipelineDefinition,
        &dyn crate::agents::session::FrozenRecoveryLevel,
    )> {
        self.get(alias).map(|child| {
            (
                child.profile.definition(),
                &child.children as &dyn crate::agents::session::FrozenRecoveryLevel,
            )
        })
    }
}

/// B4 (W3-2b): a Code node of a saved pipeline that another saved pipeline
/// runs has no owner scope Main can prove from the run root (a saved
/// pipeline's Code owner is a root-level Agent node), so the run is refused
/// before it starts, readably (`pipeline.saved_code.nested`); it is never
/// resolved by a capture alone.
pub(super) fn refuse_nested_saved_code(
    definition: &PipelineDefinition,
    children: &BTreeMap<String, Arc<AdmittedSavedPipeline>>,
) -> Result<(), NativeAgentAssemblyError> {
    if composition_definitions_for(definition, children)
        .iter()
        .any(|(path, child)| path.contains('/') && child.has_code_nodes())
    {
        return Err(saved_code_refusal(
            elitea_faults::codes::PIPELINE_SAVED_CODE_NESTED.as_str(),
            "the saved pipeline runs Code below another saved pipeline",
        ));
    }
    Ok(())
}

/// C2 (W3-2b): a conversation continued on the unscoped resolver an older
/// Worker paused with names no saved-pipeline Code owner, so a saved pipeline
/// with Code run as a Map worker or Parallel branch is refused before the
/// run starts (`pipeline.saved_code.unscoped`), as `ContainsCode` refused it
/// before W3-2b; nested Code is refused as on the scoped path.
pub(super) fn refuse_unscoped_saved_code(
    definition: &PipelineDefinition,
    children: &BTreeMap<String, Arc<AdmittedSavedPipeline>>,
) -> Result<(), NativeAgentAssemblyError> {
    refuse_nested_saved_code(definition, children)?;
    if definition
        .fanout_owned_application_aliases()
        .into_iter()
        .filter_map(|alias| children.get(alias))
        .any(|child| child.profile.definition().has_code_nodes())
    {
        return Err(saved_code_refusal(
            elitea_faults::codes::PIPELINE_SAVED_CODE_UNSCOPED.as_str(),
            "the saved pipeline's Code has no owner in this continued conversation",
        ));
    }
    Ok(())
}

fn saved_code_refusal(code: &'static str, message: &'static str) -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(NativeAgentAssemblyErrorCode::UnsupportedCapability, message)
        .with_cause(code, None)
}

/// Whether `code` is a saved-pipeline Code refusal, fixed by editing the
/// pipeline (or, unscoped, by a new conversation).
pub(crate) fn is_saved_code_refusal(code: &str) -> bool {
    code == elitea_faults::codes::PIPELINE_SAVED_CODE_NESTED.as_str()
        || code == elitea_faults::codes::PIPELINE_SAVED_CODE_UNSCOPED.as_str()
}

pub(super) fn composition_definitions(
    admitted: &AdmittedSavedPipeline,
) -> BTreeMap<String, PipelineDefinition> {
    composition_definitions_for(admitted.profile.definition(), &admitted.children)
}

pub(super) fn composition_definitions_for(
    definition: &PipelineDefinition,
    children: &BTreeMap<String, Arc<AdmittedSavedPipeline>>,
) -> BTreeMap<String, PipelineDefinition> {
    fn append(
        definition: &PipelineDefinition,
        children: &BTreeMap<String, Arc<AdmittedSavedPipeline>>,
        prefix: &str,
        output: &mut BTreeMap<String, PipelineDefinition>,
    ) {
        for (node, selection) in definition.application_nodes() {
            if let Some(child) = children.get(selection.alias()) {
                let path = if prefix.is_empty() {
                    node.to_owned()
                } else {
                    format!("{prefix}/{node}")
                };
                output.insert(path.clone(), child.profile.definition().clone());
                append(child.profile.definition(), &child.children, &path, output);
            }
        }
    }
    let mut result = BTreeMap::new();
    append(definition, children, "", &mut result);
    result
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::protocol::control::test_runtime_context_authority;
    use crate::transport::input_content::content_fake::{
        ContextAnswer, ContextCall, ContextRoutes, Routes,
    };
    use crate::transport::runtime_context::{RuntimeContextClient, RuntimeContextConfig};
    use elitea_object_ids::{DelegationGrantId, ToolkitId};
    use serde_json::json;
    use std::fmt::Write as _;
    use std::sync::atomic::{AtomicUsize, Ordering};
    use std::time::Duration;

    /// The canonical GUID text of test object number `n`.
    fn guid_text(n: u64) -> String {
        format!("00000000-0000-0000-0000-{n:012}")
    }

    /// The number a test GUID was made from, see [`guid_text`].
    fn guid_number(text: &str) -> Option<u64> {
        text.strip_prefix("00000000-0000-0000-0000-")?.parse().ok()
    }

    struct FrozenVersions {
        versions: BTreeMap<(u64, u64), Map<String, Value>>,
        reads: Arc<AtomicUsize>,
    }

    #[tonic::async_trait]
    impl ContextRoutes for FrozenVersions {
        async fn answer(&self, call: ContextCall) -> Result<ContextAnswer, tonic::Status> {
            let parts = call.route.split('/').collect::<Vec<_>>();
            let version = parts.last().and_then(|value| guid_number(value));
            let application = parts
                .get(parts.len() - 3)
                .and_then(|value| guid_number(value));
            let identity = application
                .zip(version)
                .ok_or_else(|| tonic::Status::unavailable("fixture"))?;
            self.reads.fetch_add(1, Ordering::SeqCst);
            let details = self
                .versions
                .get(&identity)
                .ok_or_else(|| tonic::Status::unavailable("fixture"))?;
            let raw =
                json!({"schema_version":"elitea.runtime.application-version.v1", "project_id": "00000000-0000-0000-0000-000000000017",
                "application_id":guid_text(identity.0), "version_id":guid_text(identity.1), "version_details":details})
                .to_string();
            Ok(ContextAnswer::Json(raw.into_bytes()))
        }
    }

    fn client(
        versions: BTreeMap<(u64, u64), Map<String, Value>>,
    ) -> (PlatformClient, Arc<AtomicUsize>) {
        let reads = Arc::new(AtomicUsize::new(0));
        let runtime = RuntimeContextClient::with_rpc(
            Routes(FrozenVersions {
                versions,
                reads: reads.clone(),
            }),
            RuntimeContextConfig {
                origin: "https://content.internal".to_owned(),
                deadline: Duration::from_secs(1),
                max_response_bytes: 32 * 1024,
                max_application_response_bytes: 1024 * 1024,
                max_attachment_response_bytes: 1024 * 1024,
                max_artifact_response_bytes: 2 * 1024 * 1024,
            },
        )
        .unwrap();
        (PlatformClient::new(Arc::new(runtime)), reads)
    }

    fn version(child: Option<(u64, u64)>) -> Map<String, Value> {
        let instructions = if child.is_some() {
            "state: {answer: str}\nentry_point: delegate\nnodes:\n  - id: delegate\n    type: agent\n    tool: child\n    input_mapping: {task: {type: fixed, value: work}}\n    output: [answer]\n    transition: END\n"
        } else {
            "state: {answer: str}\nentry_point: answer\nnodes:\n  - id: answer\n    type: state_modifier\n    template: done\n    output: [answer]\n    transition: END\n"
        };
        let tools = child.map_or_else(
            || json!([]),
            |identity| {
                json!([{"id":guid_text(44),"type":"application",
            "name":"child", "toolkit_name":"child", "agent_type":"pipeline", "author_id":"00000000-0000-0000-0000-000000000011",
            "settings":{"application_id":guid_text(identity.0),"application_version_id":guid_text(identity.1)},
            "meta":{},"variables":[],"is_pinned":false,"created_at":"2026-08-21T10:00:00Z"}])
            },
        );
        json!({"agent_type":"pipeline","instructions":instructions,"meta":{},"variables":[],"tools":tools,"llm_settings":null})
            .as_object().unwrap().clone()
    }

    fn branches(children: &[(u64, u64)], node_count: usize) -> Map<String, Value> {
        let mut tools = Vec::new();
        for (index, identity) in children.iter().enumerate() {
            tools.push(
                json!({"id":guid_text(44 + u64::try_from(index).unwrap()),"type":"application", "name":format!("child_{index}"),
                "toolkit_name":format!("child_{index}"),"agent_type":"pipeline","author_id":"00000000-0000-0000-0000-000000000011",
                "settings":{"application_id":guid_text(identity.0),"application_version_id":guid_text(identity.1)},
                "meta":{},"variables":[],"is_pinned":false,"created_at":"2026-08-21T10:00:00Z"}),
            );
        }
        let mut instructions = "state: {answer: str}\nentry_point: node_0\nnodes:\n".to_owned();
        for index in 0..node_count {
            let alias = index % children.len();
            let next = if index + 1 == node_count {
                "END".to_owned()
            } else {
                format!("node_{}", index + 1)
            };
            writeln!(instructions, "  - id: node_{index}\n    type: agent\n    tool: child_{alias}\n    input_mapping: {{task: {{type: fixed, value: work}}}}\n    output: [answer]\n    transition: {next}").unwrap();
        }
        json!({"agent_type":"pipeline","instructions":instructions,"meta":{},"variables":[],"tools":tools,"llm_settings":null})
            .as_object().unwrap().clone()
    }

    /// PM-4: inline LLM Parallel branches count against the checkpoint-path
    /// bound with the Agent nodes, as Main's save check counts them. A root
    /// with 16 inline branches and one Agent node running a saved child of N
    /// Agent nodes holds 1 + N + 16 paths: N = 111 fits (128), N = 112 is refused.
    #[test]
    fn inline_llm_branches_count_against_the_checkpoint_paths() {
        let branch_ids = (0..16)
            .map(|index| format!("{{id: b{index}, node: l{index}}}"))
            .collect::<Vec<_>>()
            .join(", ");
        let mut root = format!(
            "state:\n  topic: string\n  detail: string\n  joined: list\n  answer: str\nentry_point: gather\nnodes:\n  - id: gather\n    type: parallel\n    branches: [{branch_ids}]\n    max_concurrency: 2\n    wait: all\n    output: [joined]\n    transition: a0\n  - id: a0\n    type: agent\n    tool: child_0\n    input_mapping: {{task: {{type: fixed, value: work}}}}\n    output: [answer]\n    transition: END\n"
        );
        for index in 0..16 {
            let _ = write!(
                root,
                "  - id: l{index}\n    type: llm\n    input: [topic]\n    input_mapping:\n      task: {{type: fixed, value: work}}\n    output: [detail]\n"
            );
        }
        let root = PipelineDefinition::from_yaml(&root).expect("root pipeline");
        let paths = |child_nodes: usize| {
            let version = branches(&[(9, 10)], child_nodes);
            let child = AdmittedSavedPipeline {
                profile: PipelineExecutionProfile::from_nested_version(&version, &fallback())
                    .expect("child profile"),
                version,
                children: BTreeMap::new(),
                data_classes: BTreeSet::new(),
                frozen_definition_sha256: None,
                revision: PipelineCheckpointRevision {
                    application_id: ApplicationId::from_test_number(5),
                    version_id: ApplicationVersionId::from_test_number(6),
                    definition_digest: [7; 32],
                },
            };
            composition_paths(
                &root,
                &BTreeMap::from([("child_0".to_owned(), Arc::new(child))]),
            )
        };
        let limit = MAX_PIPELINE_CHECKPOINT_PATHS;
        assert_eq!(paths(limit - 17).expect("128 paths fit").len(), limit);
        let refused = paths(limit - 16).expect_err("129 paths are refused");
        assert_eq!(
            refused.code(),
            NativeAgentAssemblyErrorCode::ResourceExhausted
        );
    }

    #[tokio::test]
    async fn diamond_reuses_exact_version_fetch_and_bounds_hops_and_paths_before_binding() {
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap());
        let fallback = fallback();
        let authority = test_runtime_context_authority();
        let delegation = DelegationScope::default();
        let versions = BTreeMap::from([
            ((3, 4), branches(&[(5, 6), (7, 8)], 2)),
            ((5, 6), version(Some((9, 10)))),
            ((7, 8), version(Some((9, 10)))),
            ((9, 10), version(None)),
        ]);
        let (platform, reads) = client(versions);
        let admitted = admit_tool_composition(
            &platform,
            &authority,
            ProjectId::from_test_number(17),
            &policy,
            (
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4),
            ),
            Some(ProjectId::from_test_number(17)),
            &fallback,
            &delegation,
        )
        .await
        .unwrap();
        assert_eq!(checkpoint_catalog(&admitted).unwrap().descendants.len(), 4);
        assert_eq!(reads.load(Ordering::SeqCst), 4);
        assert!(Arc::ptr_eq(
            &admitted.children["child_0"].children["child"],
            &admitted.children["child_1"].children["child"],
        ));

        let over_hops = MAX_PIPELINE_COMPOSITION_HOPS;
        let identities = (0..over_hops as u64)
            .map(|index| (100 + index * 2, 101 + index * 2))
            .collect::<Vec<_>>();
        let mut versions = identities
            .iter()
            .map(|identity| (*identity, version(None)))
            .collect::<BTreeMap<_, _>>();
        versions.insert((3, 4), branches(&identities, over_hops));
        let (platform, reads) = client(versions);
        let error = admit_tool_composition(
            &platform,
            &authority,
            ProjectId::from_test_number(17),
            &policy,
            (
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4),
            ),
            Some(ProjectId::from_test_number(17)),
            &fallback,
            &delegation,
        )
        .await
        .err()
        .unwrap();
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::ResourceExhausted
        );
        assert_eq!(reads.load(Ordering::SeqCst), MAX_PIPELINE_COMPOSITION_HOPS);

        let (platform, reads) = client(BTreeMap::from([
            ((3, 4), branches(&[(5, 6)], 16)),
            ((5, 6), branches(&[(7, 8)], 16)),
            ((7, 8), version(None)),
        ]));
        let error = admit_tool_composition(
            &platform,
            &authority,
            ProjectId::from_test_number(17),
            &policy,
            (
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4),
            ),
            Some(ProjectId::from_test_number(17)),
            &fallback,
            &delegation,
        )
        .await
        .err()
        .unwrap();
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::ResourceExhausted
        );
        assert_eq!(reads.load(Ordering::SeqCst), 3);
    }

    fn edge_grant(
        id: u64,
        from: u64,
        to: u64,
        tool: &Value,
    ) -> (
        elitea_agent_runtime::delegation::EdgeKey,
        elitea_agent_runtime::delegation::DelegationGrant,
    ) {
        use elitea_agent_runtime::delegation::{DelegationGrant, EdgeKey, EdgeKind, GrantSet};
        let grant_set = GrantSet::from_tools(std::slice::from_ref(tool));
        (
            EdgeKey {
                caller: ApplicationId::from_test_number(u128::from(from)),
                callee: ApplicationId::from_test_number(u128::from(to)),
                kind: EdgeKind::PipelineNode,
            },
            DelegationGrant::new(
                DelegationGrantId::from_test_number(u128::from(id)),
                grant_set.digest(),
                grant_set,
            )
            .unwrap(),
        )
    }

    #[tokio::test]
    async fn diamond_reuses_admitted_subgraph_on_identical_grants_and_isolates_differing_grants() {
        use elitea_agent_runtime::delegation::{DelegationPolicy, GrantSet, NarrowingMode};
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap());
        let fallback = fallback();
        let authority = test_runtime_context_authority();
        let git_tool = json!({"id":ToolkitId::from_test_number(70),"type":"git","name":"git","toolkit_name":"git","settings":{},"meta":{}});
        let jira_tool = json!({"id":ToolkitId::from_test_number(71),"type":"jira","name":"jira","toolkit_name":"jira","settings":{},"meta":{}});
        let mut shared = version(Some((11, 12)));
        shared
            .get_mut("tools")
            .unwrap()
            .as_array_mut()
            .unwrap()
            .extend([git_tool.clone(), jira_tool.clone()]);

        let versions = BTreeMap::from([
            ((3, 4), branches(&[(5, 6), (7, 8)], 2)),
            ((5, 6), version(Some((9, 10)))),
            ((7, 8), version(Some((9, 10)))),
            ((9, 10), shared.clone()),
            ((11, 12), version(None)),
        ]);

        // Identical grants across both branches: shares the exact Arc<AdmittedSavedPipeline>.
        let same_policy = DelegationPolicy::new(6, NarrowingMode::Enforce, [])
            .unwrap()
            .with_grants(
                Some(ApplicationId::from_test_number(3)),
                [
                    edge_grant(1, 5, 9, &git_tool),
                    edge_grant(2, 7, 9, &git_tool),
                ],
            )
            .unwrap();
        let root_scope = DelegationScope::root(
            Arc::new(same_policy),
            GrantSet::from_tools(&[git_tool.clone(), jira_tool.clone()]),
        );
        let (platform, reads) = client(versions.clone());
        let admitted = admit_tool_composition(
            &platform,
            &authority,
            ProjectId::from_test_number(17),
            &policy,
            (
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4),
            ),
            Some(ProjectId::from_test_number(17)),
            &fallback,
            &root_scope,
        )
        .await
        .unwrap();
        assert_eq!(reads.load(Ordering::SeqCst), 5);
        assert!(Arc::ptr_eq(
            &admitted.children["child_0"].children["child"],
            &admitted.children["child_1"].children["child"],
        ));

        // Differing narrowed grants across branches: builds distinct Arc instances without extra RPCs.
        let diff_policy = DelegationPolicy::new(6, NarrowingMode::Enforce, [])
            .unwrap()
            .with_grants(
                Some(ApplicationId::from_test_number(3)),
                [
                    edge_grant(1, 5, 9, &git_tool),
                    edge_grant(2, 7, 9, &jira_tool),
                ],
            )
            .unwrap();
        let root_scope = DelegationScope::root(
            Arc::new(diff_policy),
            GrantSet::from_tools(&[git_tool, jira_tool]),
        );
        let (platform, reads) = client(versions);
        let isolated = admit_tool_composition(
            &platform,
            &authority,
            ProjectId::from_test_number(17),
            &policy,
            (
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4),
            ),
            Some(ProjectId::from_test_number(17)),
            &fallback,
            &root_scope,
        )
        .await
        .unwrap();
        assert_eq!(reads.load(Ordering::SeqCst), 5);
        assert!(!Arc::ptr_eq(
            &isolated.children["child_0"].children["child"],
            &isolated.children["child_1"].children["child"],
        ));
    }

    #[tokio::test]
    async fn diamond_cached_subgraph_refuses_when_deep_branch_exceeds_depth() {
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap());
        let fallback = fallback();
        let authority = test_runtime_context_authority();
        let deep_diamond = BTreeMap::from([
            ((3, 4), branches(&[(5, 6), (21, 22)], 2)),
            ((5, 6), version(Some((9, 10)))),
            ((21, 22), version(Some((23, 24)))),
            ((23, 24), version(Some((25, 26)))),
            ((25, 26), version(Some((27, 28)))),
            ((27, 28), version(Some((29, 30)))),
            ((29, 30), version(Some((9, 10)))),
            ((9, 10), version(Some((11, 12)))),
            ((11, 12), version(None)),
        ]);
        let (platform, _) = client(deep_diamond);
        let error = admit_tool_composition(
            &platform,
            &authority,
            ProjectId::from_test_number(17),
            &policy,
            (
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4),
            ),
            Some(ProjectId::from_test_number(17)),
            &fallback,
            &DelegationScope::default(),
        )
        .await
        .err()
        .unwrap();
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::ResourceExhausted
        );
    }

    /// Legacy unscoped helper (`refuse_unscoped_saved_code` / `refuse_nested_saved_code`):
    /// Code in a saved pipeline a root-level Agent node runs is admitted on the
    /// legacy path, whereas Code nested below a second saved pipeline stays
    /// refused with `pipeline.saved_code.nested` on legacy unscoped continuations
    /// (scoped execution lifts this restriction via `execution_saved_child_scopes`).
    #[test]
    fn code_below_a_second_saved_pipeline_is_refused_by_its_path_on_legacy_unscoped_helper() {
        let admitted =
            |version: Map<String, Value>,
             children: BTreeMap<String, Arc<AdmittedSavedPipeline>>| {
                Arc::new(AdmittedSavedPipeline {
                    profile: PipelineExecutionProfile::from_nested_version(&version, &fallback())
                        .expect("saved profile"),
                    version,
                    children,
                    data_classes: BTreeSet::new(),
                    frozen_definition_sha256: Some([7; 32]),
                    revision: PipelineCheckpointRevision {
                        application_id: ApplicationId::from_test_number(9),
                        version_id: ApplicationVersionId::from_test_number(10),
                        definition_digest: [7; 32],
                    },
                })
            };
        let code = json!({"agent_type":"pipeline","instructions":"state: {answer: str}\nentry_point: validate\nnodes:\n  - id: validate\n    type: code\n    code: 'print(1)'\n    input: [answer]\n    output: [answer]\n    transition: END\n","meta":{},"variables":[],"tools":[],"llm_settings":null})
            .as_object().unwrap().clone();
        let root = PipelineDefinition::from_yaml("state: {answer: str}\nentry_point: a0\nnodes:\n  - id: a0\n    type: agent\n    tool: child_0\n    input_mapping: {task: {type: fixed, value: work}}\n    output: [answer]\n    transition: END\n").expect("root");
        let direct = BTreeMap::from([(
            "child_0".to_owned(),
            admitted(code.clone(), BTreeMap::new()),
        )]);
        refuse_nested_saved_code(&root, &direct).expect("Code one level down is admitted");
        let middle = admitted(
            branches(&[(9, 10)], 1),
            BTreeMap::from([("child_0".to_owned(), admitted(code, BTreeMap::new()))]),
        );
        let nested = BTreeMap::from([("child_0".to_owned(), middle)]);
        let refusal = refuse_nested_saved_code(&root, &nested).expect_err("refused");
        let cause = refusal.cause().expect("a typed cause");
        // C7: a non-fan-out refusal with its own code.
        assert_eq!(
            cause.code(),
            elitea_faults::codes::PIPELINE_SAVED_CODE_NESTED.as_str()
        );
    }

    fn fallback() -> OrdinaryNoToolProfile {
        OrdinaryNoToolProfile::validate(&crate::agents::assembly_tests::ordinary_request(
            crate::agents::request::AgentExecutionKind::Application,
        ))
        .unwrap()
    }

    #[tokio::test]
    async fn admits_exact_six_wrapper_lineage_without_runtime_binding() {
        let versions = BTreeMap::from([
            ((3, 4), version(Some((5, 6)))),
            ((5, 6), version(Some((7, 8)))),
            ((7, 8), version(Some((9, 10)))),
            ((9, 10), version(Some((11, 12)))),
            ((11, 12), version(Some((13, 14)))),
            ((13, 14), version(Some((15, 16)))),
            ((15, 16), version(None)),
        ]);
        let (platform, reads) = client(versions);
        let fallback = fallback();
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap());
        let admitted = admit_tool_composition(
            &platform,
            &test_runtime_context_authority(),
            ProjectId::from_test_number(17),
            &policy,
            (
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4),
            ),
            Some(ProjectId::from_test_number(17)),
            &fallback,
            &DelegationScope::default(),
        )
        .await
        .unwrap();
        let catalog = checkpoint_catalog(&admitted).unwrap();
        assert_eq!(
            catalog.descendants.keys().cloned().collect::<Vec<_>>(),
            [
                "delegate",
                "delegate/delegate",
                "delegate/delegate/delegate",
                "delegate/delegate/delegate/delegate",
                "delegate/delegate/delegate/delegate/delegate",
                "delegate/delegate/delegate/delegate/delegate/delegate",
            ]
        );
        assert_eq!(
            catalog.descendants["delegate/delegate"].application_id,
            ApplicationId::from_test_number(7)
        );
        assert_eq!(reads.load(Ordering::SeqCst), 7);
    }

    #[tokio::test]
    async fn rejects_cycles_depth_unavailable_and_foreign_scope_before_binding() {
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap());
        let fallback = fallback();
        let delegation = DelegationScope::default();
        let (platform, reads) = client(BTreeMap::from([
            ((3, 4), version(Some((5, 6)))),
            ((5, 6), version(Some((3, 4)))),
        ]));
        let error = admit_tool_composition(
            &platform,
            &test_runtime_context_authority(),
            ProjectId::from_test_number(17),
            &policy,
            (
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4),
            ),
            Some(ProjectId::from_test_number(17)),
            &fallback,
            &delegation,
        )
        .await
        .err()
        .unwrap();
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );
        assert_eq!(reads.load(Ordering::SeqCst), 2);
        assert!(crate::agents::application_tools::is_composition_bound(
            &error
        ));
        let (platform, reads) = client(BTreeMap::new());
        assert!(
            admit_tool_composition(
                &platform,
                &test_runtime_context_authority(),
                ProjectId::from_test_number(17),
                &policy,
                (
                    ApplicationId::from_test_number(3),
                    ApplicationVersionId::from_test_number(4)
                ),
                Some(ProjectId::from_test_number(18)),
                &fallback,
                &delegation,
            )
            .await
            .is_err()
        );
        assert_eq!(reads.load(Ordering::SeqCst), 0);
        assert!(
            admit_tool_composition(
                &platform,
                &test_runtime_context_authority(),
                ProjectId::from_test_number(17),
                &policy,
                (
                    ApplicationId::from_test_number(3),
                    ApplicationVersionId::from_test_number(4)
                ),
                Some(ProjectId::from_test_number(17)),
                &fallback,
                &delegation,
            )
            .await
            .is_err()
        );
        let versions = (0..8)
            .map(|index| {
                (
                    (3 + index * 2, 4 + index * 2),
                    version(Some((5 + index * 2, 6 + index * 2))),
                )
            })
            .collect();
        let (platform, reads) = client(versions);
        let error = admit_tool_composition(
            &platform,
            &test_runtime_context_authority(),
            ProjectId::from_test_number(17),
            &policy,
            (
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4),
            ),
            Some(ProjectId::from_test_number(17)),
            &fallback,
            &delegation,
        )
        .await
        .err()
        .unwrap();
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::ResourceExhausted
        );
        assert_eq!(reads.load(Ordering::SeqCst), 7);
        assert!(crate::agents::application_tools::is_composition_bound(
            &error
        ));
    }

    #[tokio::test]
    async fn admit_root_composition_admits_parallel_at_five_hops_and_refuses_six_hops() {
        let parallel_leaf = json!({
            "agent_type": "pipeline",
            "instructions": concat!(
                "state:\n  input: str\n  messages: list\n  a: str\n  b: str\n  joined: list\n",
                "entry_point: gather\n",
                "nodes:\n",
                "  - id: gather\n",
                "    type: parallel\n",
                "    branches: [{id: a, node: ask_a}, {id: b, node: ask_b}]\n",
                "    max_concurrency: 1\n",
                "    wait: all\n",
                "    on_error: continue\n",
                "    output: [joined]\n",
                "    transition: END\n",
                "  - id: ask_a\n",
                "    type: llm\n",
                "    input_mapping:\n      task: {type: fixed, value: 'Ask a'}\n",
                "    input: [messages]\n",
                "    output: [a]\n",
                "  - id: ask_b\n",
                "    type: llm\n",
                "    input_mapping:\n      task: {type: fixed, value: 'Ask b'}\n",
                "    input: [messages]\n",
                "    output: [b]\n"
            ),
            "meta": {},
            "variables": [],
            "tools": [],
            "llm_settings": null
        })
        .as_object()
        .unwrap()
        .clone();

        let fallback = fallback();
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap());
        let delegation = DelegationScope::default();
        let root_version = version(Some((3, 4)));
        let profile = PipelineExecutionProfile::from_nested_version(&root_version, &fallback)
            .expect("root profile");
        let frozen = FrozenToolSnapshot::from_version_details(&root_version).expect("frozen");
        let snapshot = frozen.apply_policy(&policy);

        // 5 saved hops below root: parallel leaf sits at depth = 5 (< MAX_PIPELINE_COMPOSITION_DEPTH = 6).
        let five_hops = BTreeMap::from([
            ((3, 4), version(Some((5, 6)))),
            ((5, 6), version(Some((7, 8)))),
            ((7, 8), version(Some((9, 10)))),
            ((9, 10), version(Some((11, 12)))),
            ((11, 12), parallel_leaf.clone()),
        ]);
        let (platform, _) = client(five_hops);
        let ok = admit_root_composition(
            &platform,
            &test_runtime_context_authority(),
            ProjectId::from_test_number(17),
            &policy,
            &profile,
            &snapshot,
            &delegation,
        )
        .await
        .expect("5 saved hops with inline Parallel branches fit at depth 5 < 6");
        assert!(
            ok.checkpoint_paths
                .iter()
                .any(|path| path.ends_with("/ask_a"))
        );

        // 6 saved hops below root: parallel leaf sits at depth = 6 == MAX_PIPELINE_COMPOSITION_DEPTH.
        let six_hops = BTreeMap::from([
            ((3, 4), version(Some((5, 6)))),
            ((5, 6), version(Some((7, 8)))),
            ((7, 8), version(Some((9, 10)))),
            ((9, 10), version(Some((11, 12)))),
            ((11, 12), version(Some((13, 14)))),
            ((13, 14), parallel_leaf),
        ]);
        let (platform, _) = client(six_hops);
        let error = admit_root_composition(
            &platform,
            &test_runtime_context_authority(),
            ProjectId::from_test_number(17),
            &policy,
            &profile,
            &snapshot,
            &delegation,
        )
        .await
        .err()
        .expect("6 saved hops with inline Parallel branches at depth 6 must fail closed");
        assert!(crate::agents::application_tools::is_composition_bound(
            &error
        ));
        assert_eq!(
            error
                .cause()
                .and_then(elitea_agent_runtime::assembly_error::NativeAgentAssemblyCause::detail),
            Some(bound::PIPELINE_DEPTH)
        );
    }
}
