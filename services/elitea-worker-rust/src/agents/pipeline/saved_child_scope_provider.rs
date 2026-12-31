//! Shared Main registration selector for an actual admitted saved family.
//! A missing provider on a scoped runtime is a denial, never root authority.
//!
//! Designed so 5d-3 (`NestedHttp`) and 5e-4 (`NestedDb`) plug into the same
//! claim-bound registration and caching provider (`RegisteredSavedChildScopeProvider`)
//! without duplicating wire encoding, parent chaining, or fail-closed checks.

use elitea_object_ids::{ApplicationId, ApplicationVersionId};
use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use ring::digest;
use serde::{Deserialize, Serialize};
use tokio::sync::Mutex;

use super::saved_child_http::{CodeVisitScope, SavedChildScopeRef};
use crate::agents::graph::http_action::HttpActionError;
use crate::protocol::control::ClaimBoundRuntimeContextAuthority;
use crate::transport::platform_client::PlatformClient;
use crate::transport::runtime_context::HttpActionRpcError;

pub(crate) const SAVED_CHILD_SCOPE_SCHEMA: &str = "elitea.runtime.execution-saved-child-scope.v1";
const DEFAULT_SCOPE_REGISTRATION_TIMEOUT: Duration = Duration::from_secs(10);

#[derive(Clone, Copy, Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case")]
pub(crate) enum SavedChildPurpose {
    NestedHttp,
    NestedDb,
    CodeRecovery,
    CodeDebug,
    CodeWorkspace,
    PlatformBroker,
}
impl SavedChildPurpose {
    #[cfg(test)]
    pub(crate) fn wire_name(self) -> &'static str {
        match self {
            Self::NestedHttp => "nested_http",
            Self::NestedDb => "nested_db",
            Self::CodeRecovery => "code_recovery",
            Self::CodeDebug => "code_debug",
            Self::CodeWorkspace => "code_workspace",
            Self::PlatformBroker => "platform_broker",
        }
    }
}

/// Implementations retain the nonserialized actual family capability and Main's
/// canonical registration receipt. Consumers supply a visit, never a project,
/// actor, decoded event receipt, or replacement definition.
#[async_trait]
pub(crate) trait SavedChildScopeProvider: Send + Sync {
    /// Read-only relation selection for a newly admitted family whose actual
    /// containing thread is already in this exact owner. It grants no operation
    /// purpose and may not translate an unknown descendant into root authority.
    async fn for_registration_parent(
        &self,
        _thread_id: &str,
    ) -> Result<SavedChildScopeRef, HttpActionError> {
        Err(HttpActionError::PolicyDenied)
    }

    async fn for_visit(
        &self,
        thread_id: &str,
        node_id: &str,
        purpose: SavedChildPurpose,
    ) -> Result<CodeVisitScope, HttpActionError>;
}

/// Immutable root application/version identity captured by Main in
/// `request.payload.application["source_definition"]`.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct SavedChildRootIdentity {
    pub(crate) application_id: ApplicationId,
    pub(crate) version_id: ApplicationVersionId,
    pub(crate) frozen_definition_sha256: String,
}

impl SavedChildRootIdentity {
    pub(crate) fn from_source_definition(value: Option<&serde_json::Value>) -> Option<Self> {
        let obj = value?.as_object()?;
        let application_id = obj
            .get("application_id")?
            .as_str()?
            .parse::<ApplicationId>()
            .ok()
            .filter(|id| id.is_valid())?;
        let version_id = obj
            .get("version_id")?
            .as_str()?
            .parse::<ApplicationVersionId>()
            .ok()
            .filter(|id| id.is_valid())?;
        let frozen_definition_sha256 = obj.get("source_definition_sha256")?.as_str()?.to_owned();
        if !is_valid_sha256_hex(&frozen_definition_sha256) {
            return None;
        }
        Some(Self {
            application_id,
            version_id,
            frozen_definition_sha256,
        })
    }
}

/// One saved-child member entry (relative member path, frozen definition digest,
/// and allowed top-level node IDs for that member's pipeline).
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct SavedChildMemberSpec {
    pub(crate) member_path: String,
    pub(crate) frozen_definition_sha256: String,
    pub(crate) allowed_node_ids: BTreeSet<String>,
}

/// Main-frozen saved child pipeline identity & descendant closure for HTTP
/// (and later DB) scope registration.
#[derive(Clone, Debug, Eq, PartialEq)]
#[allow(clippy::struct_excessive_bools)]
pub(crate) struct SavedChildHttpOwner {
    pub(crate) application_id: ApplicationId,
    pub(crate) version_id: ApplicationVersionId,
    pub(crate) frozen_definition_sha256: String,
    /// Relative member path (`""` for this saved pipeline, `"sub"` for a nested
    /// saved pipeline beneath an Agent node `sub`) -> member spec.
    pub(crate) members: Vec<SavedChildMemberSpec>,
    /// Whether any member in this saved-child closure contains HTTP nodes (or
    /// saved-agent descendants with HTTP pipeline tools).
    pub(crate) has_http_nodes: bool,
    /// Whether any member in this saved-child closure contains DB nodes (or
    /// saved-agent descendants with DB pipeline tools).
    pub(crate) has_db_nodes: bool,
    /// Whether any unowned member in this saved-child closure contains Code nodes.
    pub(crate) has_code_nodes: bool,
    /// Whether any unowned Code node in this saved-child closure enables `debug: true`.
    pub(crate) has_code_debug: bool,
    /// Whether any unowned Code node in this saved-child closure binds a workspace.
    pub(crate) has_code_workspace: bool,
    /// Whether any unowned Code node in this saved-child closure enables `platform_client: true`.
    pub(crate) has_platform_broker: bool,
}

impl SavedChildHttpOwner {
    pub(crate) fn new(
        application_id: ApplicationId,
        version_id: ApplicationVersionId,
        frozen_definition_sha256: &[u8; 32],
        allowed_node_ids: BTreeSet<String>,
    ) -> Self {
        let hex = hex_digest(frozen_definition_sha256);
        let has_http_nodes = !allowed_node_ids.is_empty();
        Self {
            application_id,
            version_id,
            frozen_definition_sha256: hex.clone(),
            members: vec![SavedChildMemberSpec {
                member_path: String::new(),
                frozen_definition_sha256: hex,
                allowed_node_ids,
            }],
            has_http_nodes,
            has_db_nodes: false,
            has_code_nodes: false,
            has_code_debug: false,
            has_code_workspace: false,
            has_platform_broker: false,
        }
    }

    pub(crate) fn with_action_kinds(mut self, has_http_nodes: bool, has_db_nodes: bool) -> Self {
        self.has_http_nodes = has_http_nodes;
        self.has_db_nodes = has_db_nodes;
        self
    }

    #[allow(clippy::fn_params_excessive_bools)]
    pub(crate) fn with_code_capabilities(
        mut self,
        has_code_nodes: bool,
        has_code_debug: bool,
        has_code_workspace: bool,
        has_platform_broker: bool,
    ) -> Self {
        self.has_code_nodes = has_code_nodes;
        self.has_code_debug = has_code_debug;
        self.has_code_workspace = has_code_workspace;
        self.has_platform_broker = has_platform_broker;
        self
    }

    /// Whether this saved-child closure declares any HTTP, DB, or Code capability.
    pub(crate) const fn has_any_capability(&self) -> bool {
        self.has_http_nodes
            || self.has_db_nodes
            || self.has_code_nodes
            || self.has_code_debug
            || self.has_code_workspace
            || self.has_platform_broker
    }

    /// Minimal-privilege purpose selection: emit only the purposes whose capability
    /// flags are actually present in this saved-child closure (retaining `NestedHttp`
    /// fallback only when all six flags are false).
    pub(crate) fn requested_purposes(&self) -> Vec<SavedChildPurpose> {
        let mut purposes = Vec::new();
        if self.has_http_nodes {
            purposes.push(SavedChildPurpose::NestedHttp);
        }
        if self.has_db_nodes {
            purposes.push(SavedChildPurpose::NestedDb);
        }
        if self.has_code_nodes {
            purposes.push(SavedChildPurpose::CodeRecovery);
        }
        if self.has_code_debug {
            purposes.push(SavedChildPurpose::CodeDebug);
        }
        if self.has_code_workspace {
            purposes.push(SavedChildPurpose::CodeWorkspace);
        }
        if self.has_platform_broker {
            purposes.push(SavedChildPurpose::PlatformBroker);
        }
        if purposes.is_empty() {
            purposes.push(SavedChildPurpose::NestedHttp);
        }
        purposes
    }

    pub(crate) fn with_descendant(
        mut self,
        member_path: String,
        frozen_definition_sha256: &[u8; 32],
        allowed_node_ids: BTreeSet<String>,
    ) -> Self {
        self.members.push(SavedChildMemberSpec {
            member_path,
            frozen_definition_sha256: hex_digest(frozen_definition_sha256),
            allowed_node_ids,
        });
        self
    }

    pub(crate) fn push_member_spec(&mut self, spec: SavedChildMemberSpec) {
        self.members.push(spec);
    }

    pub(crate) fn push_saved_agent_member(
        &mut self,
        member_path: String,
        frozen_definition_sha256: &[u8; 32],
    ) {
        self.members.push(SavedChildMemberSpec {
            member_path,
            frozen_definition_sha256: hex_digest(frozen_definition_sha256),
            allowed_node_ids: BTreeSet::new(),
        });
    }
}

/// Wire mirror of Go `executionchildscope.DelegatedLaunchRef`.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub(crate) struct DelegatedLaunchRefWire {
    pub(crate) launch_id: String,
    pub(crate) digest_sha256: String,
}

/// Wire mirror of Go `executionchildscope.OriginalFamily`.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub(crate) struct SavedChildFamilyWire {
    pub(crate) kind: String,
    pub(crate) parent_thread_id: String,
    pub(crate) child_thread_id: String,
    pub(crate) node_id: String,
    pub(crate) owned_node_id: String,
    pub(crate) graph_step: u64,
    pub(crate) ordinal: u32,
    pub(crate) original_invocation_id: String,
    pub(crate) original_call_id: String,
    pub(crate) original_batch_sha256: String,
    pub(crate) original_lineage_wire_b64: String,
    pub(crate) config_sha256: String,
    pub(crate) input_sha256: String,
    pub(crate) worker_sha256: String,
    pub(crate) source_sha256: String,
    pub(crate) branches_sha256: String,
    pub(crate) catalog_sha256: String,
    pub(crate) admitted_threads: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) delegated_launch: Option<DelegatedLaunchRefWire>,
}

/// Wire mirror of Go `executionchildscope.SavedSelector`.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub(crate) struct SavedChildSelectedWire {
    pub(crate) application_id: ApplicationId,
    pub(crate) version_id: ApplicationVersionId,
    pub(crate) frozen_definition_sha256: String,
    pub(crate) member_path: String,
}

/// Wire mirror of Go `executionchildscope.RequestedMember`.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub(crate) struct SavedChildRequestedMemberWire {
    pub(crate) member_path: String,
    pub(crate) thread_id: String,
    pub(crate) frozen_definition_sha256: String,
}

/// Wire mirror of Go `executionchildscope.Registration`.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub(crate) struct SavedChildRegistrationWire {
    pub(crate) schema_version: &'static str,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) parent: Option<SavedChildScopeRef>,
    pub(crate) family: SavedChildFamilyWire,
    pub(crate) selected: SavedChildSelectedWire,
    pub(crate) purposes: Vec<SavedChildPurpose>,
    pub(crate) members: Vec<SavedChildRequestedMemberWire>,
}

/// Transport boundary for Main's `RegisterSavedChildScope` gRPC RPC (0152).
#[async_trait]
pub(crate) trait SavedChildScopeRegistrar: Send + Sync {
    async fn register_scope(
        &self,
        registration_json: Vec<u8>,
    ) -> Result<SavedChildScopeRef, HttpActionError>;
}

/// Claim-bound registrar backed by [`PlatformClient`].
pub(crate) struct ClaimSavedChildScopeRegistrar {
    platform: Arc<PlatformClient>,
    authority: Arc<ClaimBoundRuntimeContextAuthority>,
}

impl ClaimSavedChildScopeRegistrar {
    pub(crate) const fn new(
        platform: Arc<PlatformClient>,
        authority: Arc<ClaimBoundRuntimeContextAuthority>,
    ) -> Self {
        Self {
            platform,
            authority,
        }
    }
}

#[async_trait]
impl SavedChildScopeRegistrar for ClaimSavedChildScopeRegistrar {
    async fn register_scope(
        &self,
        registration_json: Vec<u8>,
    ) -> Result<SavedChildScopeRef, HttpActionError> {
        self.platform
            .register_saved_child_scope(
                &self.authority,
                registration_json,
                DEFAULT_SCOPE_REGISTRATION_TIMEOUT,
            )
            .await
            .map_err(map_registrar_rpc_error)
    }
}

fn map_registrar_rpc_error(error: HttpActionRpcError) -> HttpActionError {
    match error {
        HttpActionRpcError::Unavailable { .. } => HttpActionError::DependencyUnavailable,
        HttpActionRpcError::Timeout => HttpActionError::Timeout,
        HttpActionRpcError::InvalidInput => HttpActionError::InvalidInput,
        HttpActionRpcError::ResourceExhausted => HttpActionError::ResourceExhausted,
        HttpActionRpcError::AuthenticationDenied => HttpActionError::Authentication,
        HttpActionRpcError::PolicyDenied
        | HttpActionRpcError::NondeterministicInputs
        | HttpActionRpcError::InvalidReceipt
        | HttpActionRpcError::Internal => HttpActionError::PolicyDenied,
    }
}

/// Lazily registers one admitted saved-child family with Main and caches the
/// returned immutable [`SavedChildScopeRef`] across visits in that family.
///
/// Enforces:
/// - exact `purpose` allowlist (never widens beyond declared purposes),
/// - exact `(thread_id, node_id)` membership allowlist,
/// - fail-closed parent chaining when nested below another registered scope.
pub(crate) struct RegisteredSavedChildScopeProvider {
    registrar: Arc<dyn SavedChildScopeRegistrar>,
    parent: Option<Arc<dyn SavedChildScopeProvider>>,
    registration: SavedChildRegistrationWire,
    allowed_purposes: BTreeSet<SavedChildPurpose>,
    members: BTreeMap<String, BTreeSet<String>>,
    cached: Mutex<Option<SavedChildScopeRef>>,
}

/// Parameters for constructing an `orchestrator_launch` scope provider.
pub(crate) struct OrchestratorLaunchScopeParams<'a> {
    pub(crate) parent_thread_id: &'a str,
    pub(crate) launch_id: &'a str,
    pub(crate) launch_digest_sha256: &'a str,
    pub(crate) original_invocation_id: &'a str,
    pub(crate) original_batch_event_id: &'a str,
    pub(crate) ordinal: u32,
    pub(crate) original_call_id: &'a str,
    pub(crate) arguments_sha256: &'a str,
    pub(crate) use_durable_thread: bool,
}

impl RegisteredSavedChildScopeProvider {
    pub(crate) fn new(
        registrar: Arc<dyn SavedChildScopeRegistrar>,
        parent: Option<Arc<dyn SavedChildScopeProvider>>,
        registration: SavedChildRegistrationWire,
        members: BTreeMap<String, BTreeSet<String>>,
    ) -> Self {
        let allowed_purposes = registration.purposes.iter().copied().collect();
        Self {
            registrar,
            parent,
            registration,
            allowed_purposes,
            members,
            cached: Mutex::new(None),
        }
    }

    /// Build a provider for a direct `Parallel` or `Map` child node (`type: http`,
    /// or `type: db` in 5e-4) owned directly by the current pipeline.
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn for_direct_fanout_child(
        registrar: Arc<dyn SavedChildScopeRegistrar>,
        parent: Option<Arc<dyn SavedChildScopeProvider>>,
        root: &SavedChildRootIdentity,
        is_map_item: bool,
        activation_node_id: &str,
        owned_node_id: &str,
        graph_step: u64,
        ordinal: u32,
        parent_thread_id: &str,
        child_thread_id: &str,
        node_config_digest: &[u8; 32],
        purposes: Vec<SavedChildPurpose>,
    ) -> Self {
        let kind = if is_map_item {
            "map_item"
        } else {
            "parallel_branch"
        };
        let config_sha256 = hex_digest(node_config_digest);
        let input_sha256 = sha256_domain(
            b"elitea.runtime.fanout-child-input.v1\0",
            &[
                kind.as_bytes(),
                activation_node_id.as_bytes(),
                owned_node_id.as_bytes(),
                child_thread_id.as_bytes(),
            ],
        );
        let catalog_sha256 = sha256_domain(
            b"elitea.runtime.fanout-child-catalog.v1\0",
            &[
                root.frozen_definition_sha256.as_bytes(),
                child_thread_id.as_bytes(),
            ],
        );
        let (worker_sha256, source_sha256, branches_sha256) = if is_map_item {
            (
                config_sha256.clone(),
                sha256_domain(
                    b"elitea.runtime.fanout-map-source.v1\0",
                    &[activation_node_id.as_bytes(), parent_thread_id.as_bytes()],
                ),
                String::new(),
            )
        } else {
            (
                String::new(),
                String::new(),
                sha256_domain(
                    b"elitea.runtime.fanout-parallel-branches.v1\0",
                    &[
                        activation_node_id.as_bytes(),
                        owned_node_id.as_bytes(),
                        &ordinal.to_be_bytes(),
                    ],
                ),
            )
        };
        let family = SavedChildFamilyWire {
            kind: kind.to_owned(),
            parent_thread_id: parent_thread_id.to_owned(),
            child_thread_id: child_thread_id.to_owned(),
            node_id: activation_node_id.to_owned(),
            owned_node_id: owned_node_id.to_owned(),
            graph_step,
            ordinal,
            original_invocation_id: String::new(),
            original_call_id: String::new(),
            original_batch_sha256: String::new(),
            original_lineage_wire_b64: String::new(),
            config_sha256,
            input_sha256,
            worker_sha256,
            source_sha256,
            branches_sha256,
            catalog_sha256,
            admitted_threads: vec![child_thread_id.to_owned()],
            delegated_launch: None,
        };
        let selected = SavedChildSelectedWire {
            application_id: root.application_id,
            version_id: root.version_id,
            frozen_definition_sha256: root.frozen_definition_sha256.clone(),
            member_path: String::new(),
        };
        let requested_members = vec![SavedChildRequestedMemberWire {
            member_path: String::new(),
            thread_id: child_thread_id.to_owned(),
            frozen_definition_sha256: root.frozen_definition_sha256.clone(),
        }];
        let mut members = BTreeMap::new();
        members.insert(
            child_thread_id.to_owned(),
            BTreeSet::from([owned_node_id.to_owned()]),
        );
        Self::new(
            registrar,
            parent,
            SavedChildRegistrationWire {
                schema_version: SAVED_CHILD_SCOPE_SCHEMA,
                parent: None,
                family,
                selected,
                purposes,
                members: requested_members,
            },
            members,
        )
    }

    /// Build a provider for a fan-out member Agent node that runs a saved child
    /// pipeline (or saved Agent) containing nested HTTP (or later DB) nodes.
    #[allow(
        clippy::too_many_arguments,
        clippy::too_many_lines,
        reason = "Keep exact Go executionchildscope.Registration wire construction explicit and self-contained."
    )]
    pub(crate) fn for_fanout_saved_child_pipeline(
        registrar: Arc<dyn SavedChildScopeRegistrar>,
        parent: Option<Arc<dyn SavedChildScopeProvider>>,
        root: &SavedChildRootIdentity,
        is_map_item: bool,
        activation_node_id: &str,
        agent_node_id: &str,
        graph_step: u64,
        ordinal: u32,
        parent_thread_id: &str,
        branch_thread_id: &str,
        child_owner: &SavedChildHttpOwner,
        purposes: Vec<SavedChildPurpose>,
    ) -> Self {
        let kind = if is_map_item {
            "map_item"
        } else {
            "parallel_branch"
        };
        let config_sha256 = sha256_domain(
            b"elitea.runtime.fanout-saved-child-config.v1\0",
            &[
                agent_node_id.as_bytes(),
                child_owner.frozen_definition_sha256.as_bytes(),
            ],
        );
        let input_sha256 = sha256_domain(
            b"elitea.runtime.fanout-child-input.v1\0",
            &[
                kind.as_bytes(),
                activation_node_id.as_bytes(),
                agent_node_id.as_bytes(),
                branch_thread_id.as_bytes(),
            ],
        );
        let mut requested_members = vec![SavedChildRequestedMemberWire {
            member_path: String::new(),
            thread_id: branch_thread_id.to_owned(),
            frozen_definition_sha256: root.frozen_definition_sha256.clone(),
        }];
        let mut admitted_threads = vec![branch_thread_id.to_owned()];
        let mut members_map: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
        members_map.insert(branch_thread_id.to_owned(), BTreeSet::new());

        for spec in &child_owner.members {
            let path = if spec.member_path.is_empty() {
                agent_node_id.to_owned()
            } else {
                format!("{agent_node_id}/{}", spec.member_path)
            };
            let thread_id = format!("{branch_thread_id}/{path}");
            admitted_threads.push(thread_id.clone());
            requested_members.push(SavedChildRequestedMemberWire {
                member_path: path,
                thread_id: thread_id.clone(),
                frozen_definition_sha256: spec.frozen_definition_sha256.clone(),
            });
            members_map.insert(thread_id, spec.allowed_node_ids.clone());
        }
        let catalog_sha256 = sha256_domain(
            b"elitea.runtime.fanout-child-catalog.v1\0",
            &[
                root.frozen_definition_sha256.as_bytes(),
                child_owner.frozen_definition_sha256.as_bytes(),
                branch_thread_id.as_bytes(),
            ],
        );
        let (worker_sha256, source_sha256, branches_sha256) = if is_map_item {
            (
                config_sha256.clone(),
                sha256_domain(
                    b"elitea.runtime.fanout-map-source.v1\0",
                    &[activation_node_id.as_bytes(), parent_thread_id.as_bytes()],
                ),
                String::new(),
            )
        } else {
            (
                String::new(),
                String::new(),
                sha256_domain(
                    b"elitea.runtime.fanout-parallel-branches.v1\0",
                    &[
                        activation_node_id.as_bytes(),
                        agent_node_id.as_bytes(),
                        &ordinal.to_be_bytes(),
                    ],
                ),
            )
        };
        let family = SavedChildFamilyWire {
            kind: kind.to_owned(),
            parent_thread_id: parent_thread_id.to_owned(),
            child_thread_id: branch_thread_id.to_owned(),
            node_id: activation_node_id.to_owned(),
            owned_node_id: agent_node_id.to_owned(),
            graph_step,
            ordinal,
            original_invocation_id: String::new(),
            original_call_id: String::new(),
            original_batch_sha256: String::new(),
            original_lineage_wire_b64: String::new(),
            config_sha256,
            input_sha256,
            worker_sha256,
            source_sha256,
            branches_sha256,
            catalog_sha256,
            admitted_threads,
            delegated_launch: None,
        };
        let selected = SavedChildSelectedWire {
            application_id: root.application_id,
            version_id: root.version_id,
            frozen_definition_sha256: root.frozen_definition_sha256.clone(),
            member_path: String::new(),
        };
        Self::new(
            registrar,
            parent,
            SavedChildRegistrationWire {
                schema_version: SAVED_CHILD_SCOPE_SCHEMA,
                parent: None,
                family,
                selected,
                purposes,
                members: requested_members,
            },
            members_map,
        )
    }

    /// Build a provider for a saved pipeline called as an Agent's durable tool
    /// (`kind: "agent_native"`) or by a root-level graph Agent node (`kind: "agent_graph"`).
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn for_saved_tool_pipeline(
        registrar: Arc<dyn SavedChildScopeRegistrar>,
        parent: Option<Arc<dyn SavedChildScopeProvider>>,
        kind: &'static str,
        parent_thread_id: &str,
        child_thread_id: &str,
        node_id: &str,
        original_invocation_id: &str,
        original_batch_event_id: &str,
        ordinal: u32,
        parent_call_id: &str,
        tool_name: &str,
        arguments_digest: &str,
        child_owner: &SavedChildHttpOwner,
        purposes: Vec<SavedChildPurpose>,
    ) -> Result<Self, HttpActionError> {
        #[derive(Serialize)]
        struct CanonicalToolLineage<'a> {
            schema: &'static str,
            original_batch_event_id: &'a str,
            original_ordinal: u32,
            parent_call_id: &'a str,
            tool_name: &'a str,
            arguments_digest: &'a str,
        }
        let lineage_raw = serde_json::to_vec(&CanonicalToolLineage {
            schema: "elitea.pipeline.tool-call.v1",
            original_batch_event_id,
            original_ordinal: ordinal,
            parent_call_id,
            tool_name,
            arguments_digest,
        })
        .map_err(|_| HttpActionError::InvalidInput)?;
        let original_lineage_wire_b64 = STANDARD.encode(&lineage_raw);
        let original_batch_sha256 = sha256_bytes(original_batch_event_id.as_bytes());
        let catalog_sha256 = sha256_domain(
            b"elitea.runtime.saved-tool-catalog.v1\0",
            &[
                child_owner.frozen_definition_sha256.as_bytes(),
                child_thread_id.as_bytes(),
            ],
        );
        let mut requested_members = Vec::with_capacity(child_owner.members.len());
        let mut admitted_threads = Vec::with_capacity(child_owner.members.len());
        let mut members_map: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
        for spec in &child_owner.members {
            let thread_id = if spec.member_path.is_empty() {
                child_thread_id.to_owned()
            } else {
                format!("{child_thread_id}/{}", spec.member_path)
            };
            admitted_threads.push(thread_id.clone());
            requested_members.push(SavedChildRequestedMemberWire {
                member_path: spec.member_path.clone(),
                thread_id: thread_id.clone(),
                frozen_definition_sha256: spec.frozen_definition_sha256.clone(),
            });
            members_map.insert(thread_id, spec.allowed_node_ids.clone());
        }
        let family = SavedChildFamilyWire {
            kind: kind.to_owned(),
            parent_thread_id: parent_thread_id.to_owned(),
            child_thread_id: child_thread_id.to_owned(),
            node_id: node_id.to_owned(),
            owned_node_id: String::new(),
            graph_step: 0,
            ordinal,
            original_invocation_id: original_invocation_id.to_owned(),
            original_call_id: parent_call_id.to_owned(),
            original_batch_sha256,
            original_lineage_wire_b64,
            config_sha256: String::new(),
            input_sha256: arguments_digest.to_owned(),
            worker_sha256: String::new(),
            source_sha256: String::new(),
            branches_sha256: String::new(),
            catalog_sha256,
            admitted_threads,
            delegated_launch: None,
        };
        let selected = SavedChildSelectedWire {
            application_id: child_owner.application_id,
            version_id: child_owner.version_id,
            frozen_definition_sha256: child_owner.frozen_definition_sha256.clone(),
            member_path: String::new(),
        };
        Ok(Self::new(
            registrar,
            parent,
            SavedChildRegistrationWire {
                schema_version: SAVED_CHILD_SCOPE_SCHEMA,
                parent: None,
                family,
                selected,
                purposes,
                members: requested_members,
            },
            members_map,
        ))
    }

    /// Build a provider for a dynamically launched Orchestrator capability
    /// (`kind: "orchestrator_launch"`), matching Go Main's
    /// `executionchildscope.Registration` and `OrchestratorLaunchChildThread`.
    pub(crate) fn for_orchestrator_launch(
        registrar: Arc<dyn SavedChildScopeRegistrar>,
        parent: Option<Arc<dyn SavedChildScopeProvider>>,
        params: &OrchestratorLaunchScopeParams<'_>,
        child_owner: &SavedChildHttpOwner,
        purposes: Vec<SavedChildPurpose>,
    ) -> Result<Self, HttpActionError> {
        let &OrchestratorLaunchScopeParams {
            parent_thread_id,
            launch_id,
            launch_digest_sha256,
            original_invocation_id,
            original_batch_event_id,
            ordinal,
            original_call_id,
            arguments_sha256,
            use_durable_thread,
        } = params;
        if !valid_bounded_wire_text(original_invocation_id, 1024)
            || !valid_bounded_wire_text(original_batch_event_id, 1024)
            || !valid_bounded_wire_text(original_call_id, 1024)
            || !(1..=64).contains(&ordinal)
            || !is_valid_sha256_hex(arguments_sha256)
        {
            return Err(HttpActionError::InvalidInput);
        }
        let child_thread_id = if use_durable_thread {
            let app_id = child_owner.application_id.to_string();
            let ver_id = child_owner.version_id.to_string();
            orchestrator_launch_durable_thread(
                parent_thread_id,
                original_batch_event_id,
                ordinal,
                original_call_id,
                arguments_sha256,
                &app_id,
                &ver_id,
            )?
        } else {
            orchestrator_launch_child_thread(parent_thread_id, launch_id, launch_digest_sha256)?
        };
        let original_batch_sha256 = sha256_bytes(original_batch_event_id.as_bytes());
        let catalog_sha256 = sha256_domain(
            b"elitea.runtime.orchestrator-launch-catalog.v1\0",
            &[
                child_owner.frozen_definition_sha256.as_bytes(),
                child_thread_id.as_bytes(),
            ],
        );
        let (requested_members, admitted_threads, members_map) =
            orchestrator_launch_members(&child_thread_id, child_owner);
        let family = SavedChildFamilyWire {
            kind: "orchestrator_launch".to_owned(),
            parent_thread_id: parent_thread_id.to_owned(),
            child_thread_id,
            node_id: crate::agents::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME.to_owned(),
            owned_node_id: String::new(),
            graph_step: 0,
            ordinal,
            original_invocation_id: original_invocation_id.to_owned(),
            original_call_id: original_call_id.to_owned(),
            original_batch_sha256,
            original_lineage_wire_b64: String::new(),
            config_sha256: String::new(),
            input_sha256: arguments_sha256.to_owned(),
            worker_sha256: String::new(),
            source_sha256: String::new(),
            branches_sha256: String::new(),
            catalog_sha256,
            admitted_threads,
            delegated_launch: Some(DelegatedLaunchRefWire {
                launch_id: launch_id.to_owned(),
                digest_sha256: launch_digest_sha256.to_owned(),
            }),
        };
        let selected = SavedChildSelectedWire {
            application_id: child_owner.application_id,
            version_id: child_owner.version_id,
            frozen_definition_sha256: child_owner.frozen_definition_sha256.clone(),
            member_path: String::new(),
        };
        Ok(Self::new(
            registrar,
            parent,
            SavedChildRegistrationWire {
                schema_version: SAVED_CHILD_SCOPE_SCHEMA,
                parent: None,
                family,
                selected,
                purposes,
                members: requested_members,
            },
            members_map,
        ))
    }

    async fn register_on_main(&self) -> Result<SavedChildScopeRef, HttpActionError> {
        let mut wire = self.registration.clone();
        if let Some(parent) = &self.parent {
            let parent_ref = parent
                .for_registration_parent(&wire.family.parent_thread_id)
                .await?;
            if !parent_ref.validate() {
                return Err(HttpActionError::PolicyDenied);
            }
            wire.parent = Some(parent_ref);
        }
        let bytes = serde_json::to_vec(&wire).map_err(|_| HttpActionError::InvalidInput)?;
        let scope_ref = self.registrar.register_scope(bytes).await?;
        if !scope_ref.validate() {
            return Err(HttpActionError::PolicyDenied);
        }
        Ok(scope_ref)
    }

    async fn ensure_registered(&self) -> Result<SavedChildScopeRef, HttpActionError> {
        let mut guard = self.cached.lock().await;
        if let Some(existing) = guard.as_ref() {
            return Ok(existing.clone());
        }
        let scope_ref = self.register_on_main().await?;
        *guard = Some(scope_ref.clone());
        Ok(scope_ref)
    }

    /// SEC-5E4-01: DB actions dial the target database directly from Worker
    /// rather than proxying through a Main action RPC, so every `NestedDb`
    /// visit re-verifies the idempotent registration with Main (live claim,
    /// `RUNNING` state, active ancestor chain, and explicit `NestedDB` grant).
    async fn verify_registered_for_db(&self) -> Result<SavedChildScopeRef, HttpActionError> {
        let mut guard = self.cached.lock().await;
        let scope_ref = self.register_on_main().await?;
        if let Some(existing) = guard.as_ref()
            && existing != &scope_ref
        {
            return Err(HttpActionError::PolicyDenied);
        }
        *guard = Some(scope_ref.clone());
        Ok(scope_ref)
    }
}

type OrchestratorLaunchMembers = (
    Vec<SavedChildRequestedMemberWire>,
    Vec<String>,
    BTreeMap<String, BTreeSet<String>>,
);

fn orchestrator_launch_members(
    child_thread_id: &str,
    child_owner: &SavedChildHttpOwner,
) -> OrchestratorLaunchMembers {
    let mut requested_members = Vec::with_capacity(child_owner.members.len());
    let mut admitted_threads = Vec::with_capacity(child_owner.members.len());
    let mut members_map: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
    for spec in &child_owner.members {
        let thread_id = if spec.member_path.is_empty() {
            child_thread_id.to_owned()
        } else {
            format!("{child_thread_id}/{}", spec.member_path)
        };
        admitted_threads.push(thread_id.clone());
        requested_members.push(SavedChildRequestedMemberWire {
            member_path: spec.member_path.clone(),
            thread_id: thread_id.clone(),
            frozen_definition_sha256: spec.frozen_definition_sha256.clone(),
        });
        members_map.insert(thread_id, spec.allowed_node_ids.clone());
    }
    (requested_members, admitted_threads, members_map)
}

#[async_trait]
impl SavedChildScopeProvider for RegisteredSavedChildScopeProvider {
    async fn for_registration_parent(
        &self,
        thread_id: &str,
    ) -> Result<SavedChildScopeRef, HttpActionError> {
        if !self.members.contains_key(thread_id) {
            return Err(HttpActionError::PolicyDenied);
        }
        self.ensure_registered().await
    }

    async fn for_visit(
        &self,
        thread_id: &str,
        node_id: &str,
        purpose: SavedChildPurpose,
    ) -> Result<CodeVisitScope, HttpActionError> {
        if !self.allowed_purposes.contains(&purpose) {
            return Err(HttpActionError::PolicyDenied);
        }
        let Some(allowed_nodes) = self.members.get(thread_id) else {
            return Err(HttpActionError::PolicyDenied);
        };
        if !allowed_nodes.contains(node_id) {
            return Err(HttpActionError::PolicyDenied);
        }
        let scope_ref = if purpose == SavedChildPurpose::NestedDb {
            self.verify_registered_for_db().await?
        } else {
            self.ensure_registered().await?
        };
        Ok(CodeVisitScope::Registered(scope_ref))
    }
}

/// Composes two scope providers with disjoint purposes (e.g., `SavedCodeChildScopeProvider`
/// for `CodeRecovery` and `RegisteredSavedChildScopeProvider` for `NestedHttp`)
/// without widening either provider's authority.
pub(crate) struct CompositeSavedChildScopeProvider {
    registered: Arc<dyn SavedChildScopeProvider>,
    code: Arc<dyn SavedChildScopeProvider>,
}

impl CompositeSavedChildScopeProvider {
    pub(crate) fn new(
        registered: Arc<dyn SavedChildScopeProvider>,
        code: Arc<dyn SavedChildScopeProvider>,
    ) -> Self {
        Self { registered, code }
    }
}

#[async_trait]
impl SavedChildScopeProvider for CompositeSavedChildScopeProvider {
    async fn for_registration_parent(
        &self,
        thread_id: &str,
    ) -> Result<SavedChildScopeRef, HttpActionError> {
        self.registered.for_registration_parent(thread_id).await
    }

    async fn for_visit(
        &self,
        thread_id: &str,
        node_id: &str,
        purpose: SavedChildPurpose,
    ) -> Result<CodeVisitScope, HttpActionError> {
        match purpose {
            SavedChildPurpose::CodeRecovery => {
                self.code.for_visit(thread_id, node_id, purpose).await
            }
            SavedChildPurpose::NestedHttp
            | SavedChildPurpose::NestedDb
            | SavedChildPurpose::CodeDebug
            | SavedChildPurpose::CodeWorkspace
            | SavedChildPurpose::PlatformBroker => {
                self.registered.for_visit(thread_id, node_id, purpose).await
            }
        }
    }
}

/// Lazily resolves a root-level graph Agent node's saved child pipeline scope on
/// first `NestedHttp` visit using the actual ADK subgraph thread (`<parent>/<agent_node>`).
pub(crate) struct RootAgentSavedChildScopeProvider {
    registrar: Arc<dyn SavedChildScopeRegistrar>,
    agent_node_id: String,
    owner: Arc<SavedChildHttpOwner>,
    purposes: Vec<SavedChildPurpose>,
    cached: Mutex<Option<(String, Arc<RegisteredSavedChildScopeProvider>)>>,
}

impl RootAgentSavedChildScopeProvider {
    pub(crate) fn new(
        registrar: Arc<dyn SavedChildScopeRegistrar>,
        agent_node_id: &str,
        owner: Arc<SavedChildHttpOwner>,
        purposes: Vec<SavedChildPurpose>,
    ) -> Self {
        Self {
            registrar,
            agent_node_id: agent_node_id.to_owned(),
            owner,
            purposes,
            cached: Mutex::new(None),
        }
    }

    async fn resolve_provider(
        &self,
        thread_id: &str,
    ) -> Result<Arc<RegisteredSavedChildScopeProvider>, HttpActionError> {
        let mut guard = self.cached.lock().await;
        if let Some((cached_root_thread, provider)) = guard.as_ref()
            && (thread_id == cached_root_thread
                || thread_id
                    .strip_prefix(cached_root_thread.as_str())
                    .is_some_and(|rest| rest.starts_with('/')))
        {
            return Ok(Arc::clone(provider));
        }
        // Derive `<parent_thread>/<agent_node_id>` from the exact ADK subgraph thread.
        // W5: pick the longest matching `member_path` so same-named nested Agent
        // nodes (`delegate/delegate`) split `<parent>` cleanly at the outermost hop.
        let needle = format!("/{}", self.agent_node_id);
        let split_at = self
            .owner
            .members
            .iter()
            .filter_map(|spec| {
                let suffix = if spec.member_path.is_empty() {
                    needle.clone()
                } else {
                    format!("{needle}/{}", spec.member_path)
                };
                thread_id
                    .strip_suffix(&suffix)
                    .filter(|parent| !parent.is_empty())
                    .map(|parent| {
                        (
                            spec.member_path.len(),
                            parent.to_owned(),
                            format!("{parent}{needle}"),
                        )
                    })
            })
            .max_by_key(|(path_len, _, _)| *path_len)
            .map(|(_, parent, child)| (parent, child))
            .ok_or(HttpActionError::PolicyDenied)?;
        let (parent_thread, child_thread) = split_at;
        // The server compares this with the name it makes itself, so there is one
        // builder of the name in the worker.
        let tool_name = crate::agents::application_tools::application_tool_name((
            self.owner.application_id,
            self.owner.version_id,
        ));
        let arguments_digest = sha256_domain(
            b"elitea.runtime.agent-graph-args.v1\0",
            &[
                parent_thread.as_bytes(),
                self.agent_node_id.as_bytes(),
                self.owner.frozen_definition_sha256.as_bytes(),
            ],
        );
        let provider = Arc::new(RegisteredSavedChildScopeProvider::for_saved_tool_pipeline(
            Arc::clone(&self.registrar),
            None,
            "agent_graph",
            &parent_thread,
            &child_thread,
            &self.agent_node_id,
            &format!("graph:{parent_thread}:{}", self.agent_node_id),
            &format!("graph-batch:{parent_thread}:{}", self.agent_node_id),
            1,
            &format!("graph-call:{}", self.agent_node_id),
            &tool_name,
            &arguments_digest,
            &self.owner,
            self.purposes.clone(),
        )?);
        *guard = Some((child_thread, Arc::clone(&provider)));
        Ok(provider)
    }
}

#[async_trait]
impl SavedChildScopeProvider for RootAgentSavedChildScopeProvider {
    async fn for_registration_parent(
        &self,
        thread_id: &str,
    ) -> Result<SavedChildScopeRef, HttpActionError> {
        let provider = self.resolve_provider(thread_id).await?;
        provider.for_registration_parent(thread_id).await
    }

    async fn for_visit(
        &self,
        thread_id: &str,
        node_id: &str,
        purpose: SavedChildPurpose,
    ) -> Result<CodeVisitScope, HttpActionError> {
        let provider = self.resolve_provider(thread_id).await?;
        provider.for_visit(thread_id, node_id, purpose).await
    }
}

fn hex_digest(bytes: &[u8; 32]) -> String {
    crate::sandbox::code_recovery::hex(bytes)
}

fn sha256_bytes(bytes: &[u8]) -> String {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(bytes);
    crate::sandbox::code_recovery::hex(ctx.finish().as_ref())
}

fn sha256_domain(domain: &[u8], parts: &[&[u8]]) -> String {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(domain);
    for part in parts {
        ctx.update(&u64::try_from(part.len()).unwrap_or(u64::MAX).to_be_bytes());
        ctx.update(part);
    }
    crate::sandbox::code_recovery::hex(ctx.finish().as_ref())
}

fn is_valid_sha256_hex(value: &str) -> bool {
    value.len() == 64
        && value
            .bytes()
            .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

fn valid_bounded_wire_text(value: &str, max_bytes: usize) -> bool {
    !value.is_empty()
        && value.len() <= max_bytes
        && !value.bytes().any(|b| matches!(b, 0 | b'\r' | b'\n'))
}

/// Derives the deterministic domain-separated child graph thread matching Go
/// `executionchildscope.OrchestratorLaunchChildThread` byte-for-byte.
pub(crate) fn orchestrator_launch_child_thread(
    parent_thread: &str,
    launch_id: &str,
    launch_digest_sha256: &str,
) -> Result<String, HttpActionError> {
    if !valid_bounded_wire_text(parent_thread, 1024)
        || !is_valid_sha256_hex(launch_id)
        || !is_valid_sha256_hex(launch_digest_sha256)
    {
        return Err(HttpActionError::InvalidInput);
    }
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(b"elitea.runtime.orchestrator-launch-thread.v1\0");
    ctx.update(parent_thread.as_bytes());
    ctx.update(&[0]);
    ctx.update(launch_id.as_bytes());
    ctx.update(&[0]);
    ctx.update(launch_digest_sha256.as_bytes());
    let thread = format!(
        "{parent_thread}/orch-v1:{}",
        crate::sandbox::code_recovery::hex(ctx.finish().as_ref())
    );
    if thread.len() > 1024 {
        return Err(HttpActionError::InvalidInput);
    }
    Ok(thread)
}

/// Derives the execution-independent durable child graph thread matching Go
/// `executionchildscope.OrchestratorLaunchDurableThread` byte-for-byte.
pub(crate) fn orchestrator_launch_durable_thread(
    parent_thread: &str,
    batch_event_id: &str,
    ordinal: u32,
    call_id: &str,
    arguments_sha256: &str,
    application_id: &str,
    version_id: &str,
) -> Result<String, HttpActionError> {
    if !valid_bounded_wire_text(parent_thread, 1024)
        || !valid_bounded_wire_text(batch_event_id, 1024)
        || !(1..=64).contains(&ordinal)
        || !valid_bounded_wire_text(call_id, 1024)
        || !is_valid_sha256_hex(arguments_sha256)
        || !valid_bounded_wire_text(application_id, 128)
        || !valid_bounded_wire_text(version_id, 128)
    {
        return Err(HttpActionError::InvalidInput);
    }
    let ord = u64::from(ordinal).to_be_bytes();
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(b"elitea.runtime.orchestrator-launch-durable-thread.v1\0");
    for field in [
        parent_thread.as_bytes(),
        batch_event_id.as_bytes(),
        ord.as_slice(),
        call_id.as_bytes(),
        arguments_sha256.as_bytes(),
        application_id.as_bytes(),
        version_id.as_bytes(),
    ] {
        let len = (field.len() as u64).to_be_bytes();
        ctx.update(&len);
        ctx.update(field);
    }
    let thread = format!(
        "{parent_thread}/orch-v1:{}",
        crate::sandbox::code_recovery::hex(ctx.finish().as_ref())
    );
    if thread.len() > 1024 {
        return Err(HttpActionError::InvalidInput);
    }
    Ok(thread)
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::{AtomicUsize, Ordering};

    use super::*;

    struct VisitOnlyProvider;
    #[async_trait]
    impl SavedChildScopeProvider for VisitOnlyProvider {
        async fn for_visit(
            &self,
            _thread: &str,
            _node: &str,
            _purpose: SavedChildPurpose,
        ) -> Result<CodeVisitScope, HttpActionError> {
            Err(HttpActionError::PolicyDenied)
        }
    }

    struct RecordingRegistrar {
        calls: AtomicUsize,
        last_json: Mutex<Option<Vec<u8>>>,
        scope_ref: SavedChildScopeRef,
    }

    impl RecordingRegistrar {
        fn new(scope_byte: u8) -> Self {
            Self {
                calls: AtomicUsize::new(0),
                last_json: Mutex::new(None),
                scope_ref: SavedChildScopeRef {
                    scope_id: format!("{scope_byte:02x}").repeat(32),
                    revision: 1,
                    digest_sha256: format!("{:02x}", scope_byte.wrapping_add(1)).repeat(32),
                },
            }
        }
    }

    #[async_trait]
    impl SavedChildScopeRegistrar for RecordingRegistrar {
        async fn register_scope(
            &self,
            registration_json: Vec<u8>,
        ) -> Result<SavedChildScopeRef, HttpActionError> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            *self.last_json.lock().await = Some(registration_json);
            Ok(self.scope_ref.clone())
        }
    }

    #[tokio::test]
    async fn ancestor_relation_requires_owning_provider_implementation() {
        assert!(matches!(
            VisitOnlyProvider
                .for_registration_parent("same-name-child")
                .await,
            Err(HttpActionError::PolicyDenied)
        ));
    }

    #[test]
    fn purposes_have_exact_main_registered_names() {
        for purpose in [
            SavedChildPurpose::NestedHttp,
            SavedChildPurpose::NestedDb,
            SavedChildPurpose::CodeRecovery,
            SavedChildPurpose::CodeDebug,
            SavedChildPurpose::CodeWorkspace,
            SavedChildPurpose::PlatformBroker,
        ] {
            let bytes = serde_json::to_vec(&purpose).unwrap();
            assert_eq!(bytes, format!("\"{}\"", purpose.wire_name()).as_bytes());
            assert_eq!(
                serde_json::from_slice::<SavedChildPurpose>(&bytes).unwrap(),
                purpose
            );
        }
        assert!(serde_json::from_str::<SavedChildPurpose>("\"code\"").is_err());
    }

    #[tokio::test]
    async fn registered_provider_caches_nested_http_and_refuses_wrong_purpose_thread_or_node() {
        let registrar = Arc::new(RecordingRegistrar::new(0xaa));
        let root = SavedChildRootIdentity {
            application_id: ApplicationId::from_test_number(10),
            version_id: ApplicationVersionId::from_test_number(20),
            frozen_definition_sha256: "11".repeat(32),
        };
        let provider = RegisteredSavedChildScopeProvider::for_direct_fanout_child(
            registrar.clone(),
            None,
            &root,
            true,
            "enrich_items",
            "send_webhook",
            3,
            0,
            "e1:root-thread",
            "m1:item0",
            &[0x22; 32],
            vec![SavedChildPurpose::NestedHttp],
        );

        let scope1 = provider
            .for_visit("m1:item0", "send_webhook", SavedChildPurpose::NestedHttp)
            .await
            .expect("admitted NestedHttp visit");
        let scope2 = provider
            .for_visit("m1:item0", "send_webhook", SavedChildPurpose::NestedHttp)
            .await
            .expect("cached NestedHttp visit");
        assert_eq!(scope1, scope2);
        assert_eq!(scope1.registered_scope_ref(), Some(&registrar.scope_ref));
        assert_eq!(
            registrar.calls.load(Ordering::SeqCst),
            1,
            "registration must be cached across visits in the same family"
        );
        let wire: serde_json::Value =
            serde_json::from_slice(registrar.last_json.lock().await.as_ref().unwrap()).unwrap();
        assert_eq!(wire["family"]["graph_step"], 3);

        // Wrong purpose -> PolicyDenied (never widens)
        assert!(matches!(
            provider
                .for_visit("m1:item0", "send_webhook", SavedChildPurpose::CodeRecovery)
                .await,
            Err(HttpActionError::PolicyDenied)
        ));
        // Wrong thread -> PolicyDenied
        assert!(matches!(
            provider
                .for_visit("m1:item1", "send_webhook", SavedChildPurpose::NestedHttp)
                .await,
            Err(HttpActionError::PolicyDenied)
        ));
        // Wrong node -> PolicyDenied
        assert!(matches!(
            provider
                .for_visit("m1:item0", "other_http", SavedChildPurpose::NestedHttp)
                .await,
            Err(HttpActionError::PolicyDenied)
        ));
    }

    #[tokio::test]
    async fn registered_provider_chains_parent_scope_ref_for_nested_tool_pipeline() {
        let parent_reg = Arc::new(RecordingRegistrar::new(0x10));
        let child_reg = Arc::new(RecordingRegistrar::new(0x20));
        let root = SavedChildRootIdentity {
            application_id: ApplicationId::from_test_number(10),
            version_id: ApplicationVersionId::from_test_number(20),
            frozen_definition_sha256: "11".repeat(32),
        };
        let mut agent_owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(30),
            ApplicationVersionId::from_test_number(40),
            &[0x33; 32],
            BTreeSet::new(),
        );
        agent_owner.push_saved_agent_member("helper_agent".to_owned(), &[0x77; 32]);
        let parent_provider: Arc<dyn SavedChildScopeProvider> = Arc::new(
            RegisteredSavedChildScopeProvider::for_fanout_saved_child_pipeline(
                parent_reg.clone(),
                None,
                &root,
                true,
                "process_items",
                "worker_agent",
                7,
                0,
                "e1:root-thread",
                "m1:item0",
                &agent_owner,
                vec![SavedChildPurpose::NestedHttp],
            ),
        );

        let tool_owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(50),
            ApplicationVersionId::from_test_number(60),
            &[0x44; 32],
            BTreeSet::from(["enrich_fx".to_owned()]),
        );
        let child_provider = RegisteredSavedChildScopeProvider::for_saved_tool_pipeline(
            child_reg.clone(),
            Some(parent_provider),
            "agent_native",
            "m1:item0/worker_agent",
            "m1:item0/worker_agent/pt1:abc",
            "elitea_agent_cd32b1eeb3b4f994b98885d4",
            "inv-1",
            "batch-1",
            1,
            "call-1",
            "elitea_agent_cd32b1eeb3b4f994b98885d4",
            &"55".repeat(32),
            &tool_owner,
            vec![SavedChildPurpose::NestedHttp],
        )
        .expect("build tool pipeline scope provider");

        let scope = child_provider
            .for_visit(
                "m1:item0/worker_agent/pt1:abc",
                "enrich_fx",
                SavedChildPurpose::NestedHttp,
            )
            .await
            .expect("nested tool pipeline visit");
        assert_eq!(scope.registered_scope_ref(), Some(&child_reg.scope_ref));
        assert_eq!(parent_reg.calls.load(Ordering::SeqCst), 1);
        assert_eq!(child_reg.calls.load(Ordering::SeqCst), 1);

        let parent_wire: serde_json::Value =
            serde_json::from_slice(parent_reg.last_json.lock().await.as_ref().unwrap()).unwrap();
        assert_eq!(parent_wire["family"]["graph_step"], 7);
        // Saved non-pipeline Agent descendant is included in members closure (SEC-5D3-05c).
        let members = parent_wire["members"].as_array().unwrap();
        assert!(
            members
                .iter()
                .any(|m| m["member_path"] == "worker_agent/helper_agent"
                    && m["thread_id"] == "m1:item0/worker_agent/helper_agent"),
            "saved non-pipeline Agent missing from registration members: {members:?}"
        );

        let wire: serde_json::Value =
            serde_json::from_slice(child_reg.last_json.lock().await.as_ref().unwrap()).unwrap();
        assert_eq!(wire["parent"]["scope_id"], parent_reg.scope_ref.scope_id);
        assert_eq!(wire["family"]["kind"], "agent_native");
    }

    #[tokio::test]
    async fn fanout_loop_revisits_carry_distinct_graph_steps() {
        let reg1 = Arc::new(RecordingRegistrar::new(0x01));
        let reg2 = Arc::new(RecordingRegistrar::new(0x02));
        let root = SavedChildRootIdentity {
            application_id: ApplicationId::from_test_number(10),
            version_id: ApplicationVersionId::from_test_number(20),
            frozen_definition_sha256: "11".repeat(32),
        };
        let visit1 = RegisteredSavedChildScopeProvider::for_direct_fanout_child(
            reg1.clone(),
            None,
            &root,
            false,
            "publish",
            "send_webhook",
            2,
            0,
            "e1:root-thread",
            "p1:step2-branch0",
            &[0x22; 32],
            vec![SavedChildPurpose::NestedHttp],
        );
        let visit2 = RegisteredSavedChildScopeProvider::for_direct_fanout_child(
            reg2.clone(),
            None,
            &root,
            false,
            "publish",
            "send_webhook",
            5,
            0,
            "e1:root-thread",
            "p1:step5-branch0",
            &[0x22; 32],
            vec![SavedChildPurpose::NestedHttp],
        );
        visit1
            .for_visit(
                "p1:step2-branch0",
                "send_webhook",
                SavedChildPurpose::NestedHttp,
            )
            .await
            .expect("step 2 visit");
        visit2
            .for_visit(
                "p1:step5-branch0",
                "send_webhook",
                SavedChildPurpose::NestedHttp,
            )
            .await
            .expect("step 5 visit");
        let w1: serde_json::Value =
            serde_json::from_slice(reg1.last_json.lock().await.as_ref().unwrap()).unwrap();
        let w2: serde_json::Value =
            serde_json::from_slice(reg2.last_json.lock().await.as_ref().unwrap()).unwrap();
        assert_eq!(w1["family"]["graph_step"], 2);
        assert_eq!(w2["family"]["graph_step"], 5);
        assert_ne!(w1["family"]["graph_step"], w2["family"]["graph_step"]);
    }

    #[tokio::test]
    async fn nested_db_purpose_registers_caches_isolates_and_routes_composite() {
        let reg = Arc::new(RecordingRegistrar::new(0x5e));
        let root = SavedChildRootIdentity {
            application_id: ApplicationId::from_test_number(31),
            version_id: ApplicationVersionId::from_test_number(41),
            frozen_definition_sha256: "ab".repeat(32),
        };
        let db_provider = Arc::new(RegisteredSavedChildScopeProvider::for_direct_fanout_child(
            reg.clone(),
            None,
            &root,
            true,
            "load_items",
            "db_insert",
            4,
            2,
            "e1:root",
            "m1:item-2",
            &[0x33; 32],
            vec![SavedChildPurpose::NestedDb],
        ));

        // 1. NestedDb re-verifies with Main on every DB visit (SEC-5E4-01) so
        //    live claim, RUNNING state, and active ancestor scopes are checked
        //    before every direct DB dial.
        let first = db_provider
            .for_visit("m1:item-2", "db_insert", SavedChildPurpose::NestedDb)
            .await
            .expect("nested_db visit");
        let second = db_provider
            .for_visit("m1:item-2", "db_insert", SavedChildPurpose::NestedDb)
            .await
            .expect("re-verified nested_db visit");
        assert_eq!(first.registered_scope_ref(), Some(&reg.scope_ref));
        assert_eq!(second.registered_scope_ref(), Some(&reg.scope_ref));
        assert_eq!(reg.calls.load(Ordering::SeqCst), 2);

        let wire: serde_json::Value =
            serde_json::from_slice(reg.last_json.lock().await.as_ref().unwrap()).unwrap();
        assert_eq!(wire["purposes"], serde_json::json!(["nested_db"]));
        assert_eq!(wire["family"]["kind"], "map_item");
        assert_eq!(wire["family"]["owned_node_id"], "db_insert");

        // 2. Purpose isolation: NestedHttp is denied on a NestedDb-only provider.
        assert_eq!(
            db_provider
                .for_visit("m1:item-2", "db_insert", SavedChildPurpose::NestedHttp)
                .await
                .unwrap_err(),
            HttpActionError::PolicyDenied
        );

        // 3. Composite routing directs NestedDb to the registered provider and CodeRecovery to code.
        let code_reg = Arc::new(RecordingRegistrar::new(0x5f));
        let code_provider = Arc::new(RegisteredSavedChildScopeProvider::for_direct_fanout_child(
            code_reg.clone(),
            None,
            &root,
            true,
            "load_items",
            "py_node",
            4,
            2,
            "e1:root",
            "m1:item-2",
            &[0x44; 32],
            vec![SavedChildPurpose::CodeRecovery],
        ));
        let composite = CompositeSavedChildScopeProvider::new(db_provider, code_provider);
        let routed = composite
            .for_visit("m1:item-2", "db_insert", SavedChildPurpose::NestedDb)
            .await
            .expect("composite nested_db route");
        assert_eq!(routed.registered_scope_ref(), Some(&reg.scope_ref));
        let routed_code = composite
            .for_visit("m1:item-2", "py_node", SavedChildPurpose::CodeRecovery)
            .await
            .expect("composite code route");
        assert_eq!(
            routed_code.registered_scope_ref(),
            Some(&code_reg.scope_ref)
        );
        assert_eq!(
            composite
                .for_visit("m1:item-2", "db_insert", SavedChildPurpose::CodeRecovery)
                .await
                .unwrap_err(),
            HttpActionError::PolicyDenied
        );
    }

    #[test]
    fn saved_child_http_owner_requested_purposes_matches_action_kinds() {
        let http_only = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(10),
            ApplicationVersionId::from_test_number(20),
            &[0x11; 32],
            BTreeSet::from(["h".into()]),
        )
        .with_action_kinds(true, false);
        assert_eq!(
            http_only.requested_purposes(),
            vec![SavedChildPurpose::NestedHttp]
        );
        let db_only = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(10),
            ApplicationVersionId::from_test_number(20),
            &[0x11; 32],
            BTreeSet::from(["d".into()]),
        )
        .with_action_kinds(false, true);
        assert_eq!(
            db_only.requested_purposes(),
            vec![SavedChildPurpose::NestedDb]
        );
        let both = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(10),
            ApplicationVersionId::from_test_number(20),
            &[0x11; 32],
            BTreeSet::from(["h".into(), "d".into()]),
        )
        .with_action_kinds(true, true);
        assert_eq!(
            both.requested_purposes(),
            vec![SavedChildPurpose::NestedHttp, SavedChildPurpose::NestedDb]
        );
    }

    #[test]
    fn saved_child_http_owner_requested_purposes_covers_all_six_purposes_minimal_privilege() {
        let base = || {
            SavedChildHttpOwner::new(
                ApplicationId::from_test_number(10),
                ApplicationVersionId::from_test_number(20),
                &[0x11; 32],
                BTreeSet::new(),
            )
            .with_action_kinds(false, false)
        };
        assert_eq!(
            base().requested_purposes(),
            vec![SavedChildPurpose::NestedHttp],
            "all-false fallback retains NestedHttp"
        );
        assert_eq!(
            base()
                .with_code_capabilities(true, false, false, false)
                .requested_purposes(),
            vec![SavedChildPurpose::CodeRecovery]
        );
        assert_eq!(
            base()
                .with_code_capabilities(true, true, false, false)
                .requested_purposes(),
            vec![
                SavedChildPurpose::CodeRecovery,
                SavedChildPurpose::CodeDebug
            ]
        );
        assert_eq!(
            base()
                .with_code_capabilities(true, false, true, true)
                .requested_purposes(),
            vec![
                SavedChildPurpose::CodeRecovery,
                SavedChildPurpose::CodeWorkspace,
                SavedChildPurpose::PlatformBroker,
            ]
        );
        assert_eq!(
            base()
                .with_action_kinds(true, true)
                .with_code_capabilities(true, true, true, true)
                .requested_purposes(),
            vec![
                SavedChildPurpose::NestedHttp,
                SavedChildPurpose::NestedDb,
                SavedChildPurpose::CodeRecovery,
                SavedChildPurpose::CodeDebug,
                SavedChildPurpose::CodeWorkspace,
                SavedChildPurpose::PlatformBroker,
            ]
        );
    }

    #[tokio::test]
    async fn root_agent_provider_picks_longest_matching_member_path_for_same_named_nested_agents() {
        let registrar = Arc::new(RecordingRegistrar::new(0x77));
        let mut owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(10),
            ApplicationVersionId::from_test_number(20),
            &[0x11; 32],
            BTreeSet::from(["step_a".to_owned()]),
        )
        .with_action_kinds(false, false)
        .with_code_capabilities(true, false, false, false);
        owner.push_member_spec(SavedChildMemberSpec {
            member_path: "delegate".to_owned(),
            frozen_definition_sha256: "22".repeat(32),
            allowed_node_ids: BTreeSet::from(["inner_code".to_owned()]),
        });
        let provider = RootAgentSavedChildScopeProvider::new(
            registrar.clone(),
            "delegate",
            Arc::new(owner.clone()),
            owner.requested_purposes(),
        );

        let scope = provider
            .for_visit(
                "e1:root/delegate/delegate",
                "inner_code",
                SavedChildPurpose::CodeRecovery,
            )
            .await
            .expect("depth-2 same-named delegate/delegate visit must resolve cleanly");
        assert_eq!(scope.registered_scope_ref(), Some(&registrar.scope_ref));
        let wire: serde_json::Value =
            serde_json::from_slice(registrar.last_json.lock().await.as_ref().unwrap()).unwrap();
        assert_eq!(wire["family"]["parent_thread_id"], "e1:root");
        assert_eq!(wire["family"]["child_thread_id"], "e1:root/delegate");
        assert_eq!(wire["family"]["node_id"], "delegate");
        assert_eq!(wire["purposes"], serde_json::json!(["code_recovery"]));
        // The server accepts only the name it builds itself (`SavedApplicationCallName`).
        let lineage: serde_json::Value = serde_json::from_slice(
            &STANDARD
                .decode(
                    wire["family"]["original_lineage_wire_b64"]
                        .as_str()
                        .unwrap(),
                )
                .unwrap(),
        )
        .unwrap();
        assert_eq!(
            lineage["tool_name"],
            crate::agents::application_tools::application_tool_name((
                ApplicationId::from_test_number(10),
                ApplicationVersionId::from_test_number(20),
            ))
        );
    }

    #[tokio::test]
    async fn masked_fanout_member_denies_visit_while_unmasked_parent_allows_registration() {
        let registrar = Arc::new(RecordingRegistrar::new(0x88));
        let mut owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(10),
            ApplicationVersionId::from_test_number(20),
            &[0x11; 32],
            BTreeSet::from(["per_batch".to_owned()]),
        )
        .with_action_kinds(false, false)
        .with_code_capabilities(true, false, false, false);
        owner.push_member_spec(SavedChildMemberSpec {
            member_path: "batch_worker".to_owned(),
            frozen_definition_sha256: "33".repeat(32),
            allowed_node_ids: BTreeSet::new(),
        });
        let provider = RootAgentSavedChildScopeProvider::new(
            registrar.clone(),
            "silver_clean",
            Arc::new(owner.clone()),
            owner.requested_purposes(),
        );

        // Parent registration on unmasked S1 thread succeeds.
        let parent_ref = provider
            .for_registration_parent("e1:root/silver_clean")
            .await
            .expect("unmasked S1 member can parent-chain S2");
        assert_eq!(parent_ref, registrar.scope_ref);

        // Masked fan-out member in S1 denies direct CodeRecovery visit on S1 thread.
        assert!(matches!(
            provider
                .for_visit(
                    "e1:root/silver_clean/batch_worker",
                    "silver_code",
                    SavedChildPurpose::CodeRecovery,
                )
                .await,
            Err(HttpActionError::PolicyDenied)
        ));
    }

    #[tokio::test]
    async fn orchestrator_launch_child_thread_and_wire_match_go_fixture() {
        // Matches Go `executionchildscope/orchestrator_launch_test.go`.
        let parent_thread = "original/root";
        let launch_id = sha256_bytes(b"launch-1");
        let launch_digest = sha256_bytes(b"launch-receipt-1");
        let child_thread =
            orchestrator_launch_child_thread(parent_thread, &launch_id, &launch_digest)
                .expect("valid orch thread");

        // Independent golden SHA-256 verification of the exact Go framing:
        // sha256("elitea.runtime.orchestrator-launch-thread.v1\0" + parent + "\0" + launch_id + "\0" + launch_digest)
        let mut ctx = digest::Context::new(&digest::SHA256);
        ctx.update(
            format!(
                "elitea.runtime.orchestrator-launch-thread.v1\0{parent_thread}\0{launch_id}\0{launch_digest}"
            )
            .as_bytes(),
        );
        let expected = format!(
            "{parent_thread}/orch-v1:{}",
            crate::sandbox::code_recovery::hex(ctx.finish().as_ref())
        );
        assert_eq!(child_thread, expected);

        assert!(matches!(
            orchestrator_launch_child_thread("", &launch_id, &launch_digest),
            Err(HttpActionError::InvalidInput)
        ));
        assert!(matches!(
            orchestrator_launch_child_thread(parent_thread, "not-hex", &launch_digest),
            Err(HttpActionError::InvalidInput)
        ));
        assert!(matches!(
            orchestrator_launch_child_thread(parent_thread, &launch_id, &"Z".repeat(64)),
            Err(HttpActionError::InvalidInput)
        ));

        let registrar = Arc::new(RecordingRegistrar::new(0x44));
        let owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(31),
            ApplicationVersionId::from_test_number(41),
            &[0xaa; 32],
            BTreeSet::from(["fetch".to_owned()]),
        );
        let args_sha = sha256_bytes(br#"{"goal":"check"}"#);
        let provider = RegisteredSavedChildScopeProvider::for_orchestrator_launch(
            registrar.clone(),
            None,
            &OrchestratorLaunchScopeParams {
                parent_thread_id: parent_thread,
                launch_id: &launch_id,
                launch_digest_sha256: &launch_digest,
                original_invocation_id: "inv-orch-1",
                original_batch_event_id: "batch-orch-1",
                ordinal: 1,
                original_call_id: "call-orch-1",
                arguments_sha256: &args_sha,
                use_durable_thread: false,
            },
            &owner,
            vec![SavedChildPurpose::NestedHttp],
        )
        .expect("for_orchestrator_launch");
        let scope = provider
            .for_visit(&child_thread, "fetch", SavedChildPurpose::NestedHttp)
            .await
            .expect("visit admitted");
        assert_eq!(
            scope,
            CodeVisitScope::Registered(registrar.scope_ref.clone())
        );
        let wire: serde_json::Value =
            serde_json::from_slice(registrar.last_json.lock().await.as_ref().expect("json"))
                .expect("decode");
        assert_eq!(wire["family"]["kind"], "orchestrator_launch");
        assert_eq!(wire["family"]["parent_thread_id"], parent_thread);
        assert_eq!(wire["family"]["child_thread_id"], child_thread);
        assert_eq!(wire["family"]["node_id"], "launch_capability");
        assert_eq!(wire["family"]["ordinal"], 1);
        assert_eq!(wire["family"]["original_invocation_id"], "inv-orch-1");
        assert_eq!(wire["family"]["original_call_id"], "call-orch-1");
        assert_eq!(
            wire["family"]["original_batch_sha256"],
            sha256_bytes(b"batch-orch-1")
        );
        assert_eq!(wire["family"]["original_lineage_wire_b64"], "");
        assert_eq!(wire["family"]["input_sha256"], args_sha);
        assert_eq!(wire["family"]["delegated_launch"]["launch_id"], launch_id);
        assert_eq!(
            wire["family"]["delegated_launch"]["digest_sha256"],
            launch_digest
        );
    }

    #[tokio::test]
    async fn agent_native_wire_omits_delegated_launch_key() {
        let registrar = Arc::new(RecordingRegistrar::new(0x55));
        let owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(10),
            ApplicationVersionId::from_test_number(20),
            &[0x11; 32],
            BTreeSet::from(["send".to_owned()]),
        );
        let provider = RegisteredSavedChildScopeProvider::for_saved_tool_pipeline(
            registrar.clone(),
            None,
            "agent_native",
            "e1:root",
            "e1:root/static-v1:abc",
            "elitea_agent_test",
            "inv-1",
            "batch-1",
            1,
            "call-1",
            "elitea_agent_test",
            &"0".repeat(64),
            &owner,
            vec![SavedChildPurpose::NestedHttp],
        )
        .expect("for_saved_tool_pipeline");
        let _ = provider
            .for_visit(
                "e1:root/static-v1:abc",
                "send",
                SavedChildPurpose::NestedHttp,
            )
            .await
            .expect("visit");
        let raw = registrar.last_json.lock().await.clone().expect("json");
        let text = std::str::from_utf8(&raw).expect("utf8");
        assert!(
            !text.contains("delegated_launch"),
            "agent_native wire must omit delegated_launch: {text}"
        );
    }

    #[test]
    fn orchestrator_launch_durable_thread_matches_go_golden_vector() {
        let actual = orchestrator_launch_durable_thread(
            "original/root",
            "batch-1",
            1,
            "call-1",
            "bfd7600c8e4fe3890e48e12816f065bfb57ce8aaac9228021d651842b6cad182",
            "00000000-0000-0000-0000-000000000031",
            "00000000-0000-0000-0000-000000000041",
        )
        .expect("durable orch thread");
        assert_eq!(
            actual,
            "original/root/orch-v1:e43d141368d6e4b79c272077ac857afca32d67dc5b9a869627156fb5d4c8659b"
        );
        assert!(matches!(
            orchestrator_launch_durable_thread(
                "",
                "batch-1",
                1,
                "call-1",
                "bfd7600c8e4fe3890e48e12816f065bfb57ce8aaac9228021d651842b6cad182",
                "00000000-0000-0000-0000-000000000031",
                "00000000-0000-0000-0000-000000000041",
            ),
            Err(HttpActionError::InvalidInput)
        ));
        assert!(matches!(
            orchestrator_launch_durable_thread(
                "original/root",
                "batch-1",
                0,
                "call-1",
                "bfd7600c8e4fe3890e48e12816f065bfb57ce8aaac9228021d651842b6cad182",
                "00000000-0000-0000-0000-000000000031",
                "00000000-0000-0000-0000-000000000041",
            ),
            Err(HttpActionError::InvalidInput)
        ));
    }
}
