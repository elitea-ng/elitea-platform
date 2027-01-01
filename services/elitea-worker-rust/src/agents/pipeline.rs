//! Authorized stored-pipeline admission before any provider or tool authority.
//!
//! Pipeline HITL is a YAML graph node and never uses the direct sensitive-tool
//! confirmation path. This module binds the frozen application shell to the
//! graph compiler and one claim-fenced session/checkpoint boundary. The family
//! remains capability-disabled until lifecycle routing enables this assembler.

#![allow(dead_code)] // Capability routing remains intentionally disabled.
pub(crate) mod saved_child_http;
pub(crate) mod saved_child_scope_provider;
pub(crate) mod saved_code_child;

use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;
use std::time::Duration;

use adk_rust::agent::LlmAgentBuilder;
use adk_rust::{Agent, GenerateContentConfig, ReadonlyContext, Tool, Toolset};
use async_trait::async_trait;
use elitea_agent_runtime::approval_policy::ApprovalRule;
use elitea_agent_runtime::delegation::{
    Delegation, DelegationEvidence, DelegationScope, RefusedDelegation,
};
use elitea_agent_runtime::tool_deferral::DeferralSettings;
use elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl;
use elitea_object_ids::{ApplicationId, ApplicationVersionId, ProjectId};
use serde_json::{Map, Value};
use sqlx::PgPool;
use tracing::Instrument as _;

use super::application_tools::{
    ApplicationContinuation, ApplicationMaterializationPath, ApplicationToolDependencies,
    MaterializedApplicationRuntime, materialize_application_runtime,
};
use super::assembly::{OrdinaryModelProvider, OrdinaryNoToolProfile, ReasoningEffort};
use super::context_management::ContextManagementPlan;
use super::events::{ApplicationToolGuardCatalogs, ApplicationToolPresentationCatalog};
use super::graph::compiler::PipelineNodeRuntimes;
use super::graph::compiler::{PipelineConfigurationError, PipelineDefinition};
use super::graph::{
    ApplicationExecutionError, DirectToolExecutionError, DirectToolNodeKind, DirectToolSelection,
    LlmExecutionError, LlmExecutionInput, LlmNodeDefinition, PipelineApplicationResolver,
    PipelineApplicationSelection, PipelineDirectToolResolver, PipelineLlmAgentBinding,
    PipelineLlmAgentFactory, PipelineLlmReplayEnvelope, PipelineModelScope,
    PipelineNodeEventSender, PipelineToolGuard, ResolvedApplicationParticipant, ResolvedDirectTool,
    pipeline_node_event_channel, prepare_pipeline_llm_replay,
};
use super::internal_tools::{ASK_USER_TOOL_NAME, ASK_USER_TOOLSET_NAME};
use super::model_scope::ModelScopeSessions;
use super::ordinary::{mcp_materialization_error, tool_materialization_error};
use super::request::AgentExecutionRequest;
use super::runtime::{
    AssembledNativeAgentInvocation, AuthorizedNativeAssembly, NativeAgentAssembler,
    NativeAgentAssemblyError, NativeAgentAssemblyErrorCode,
};
use super::sensitive_tools::policy_for_guardrails;
use super::session::{
    ApplicationRuntimeProjection, BoundOrdinaryAgentModel, NativePipelineStateBackend,
    PipelineAgentCompletion, PipelineRuntimeBindings, assemble_pipeline_native,
};
use crate::indexing::IndexIngestRuntime;
use crate::indexing::tools::ClaimIndexToolHost;
use crate::protocol::control::ClaimBoundRuntimeContextAuthority;
use crate::state::{CheckpointLimits, SessionLimits};
use crate::toolkits::{
    AdkHttpMcpConnector, AdmittedToolSnapshot, ArtifactToolAuthority,
    DelegatedAuthorizationCatalog, FrozenToolKind, FrozenToolSnapshot, FrozenToolset,
    IndexToolAuthority, IndexToolSupport, IndexToolsWithheld, InternalOboMcpConnector,
    LeftOutToolkit, McpConnector, SensitiveToolPolicy, ToolAdmissionDecision, ToolAdmissionPolicy,
    ToolBindingError, ToolBindingPlan, bind_frozen_toolsets, freeze_toolsets,
    materialize_configured_toolsets_leaving_out_unusable, materialize_governed_mcp_toolsets,
    materialize_mcp_toolsets_with_tokens_and_authorization,
};
use crate::transport::model_facade::{
    ModelAdapterKind, ModelFacade, ModelInvocation, ModelReasoningEffort,
};
use crate::transport::platform_client::PlatformClient;
use crate::transport::platform_writer::ClaimPlatformWriter;
use crate::transport::runtime_context::{ClaimScopedEliteaContext, SavedAgentFingerprint};

pub(crate) mod composition;
pub(crate) mod scope_receipts;
pub(crate) mod scoped_applications;
pub(crate) mod scoped_runtime;

use composition::{AdmittedPipelineComposition, AdmittedSavedPipeline};

const MAX_PIPELINE_MATERIALIZED_TOOLS: usize = 1_024;
const MAX_NESTED_PIPELINE_PARTICIPANTS: usize = 25;

type PipelineApplicationBinding = (
    Option<Arc<dyn PipelineApplicationResolver>>,
    ApplicationRuntimeProjection,
    Option<Arc<scoped_applications::PipelineApplicationScopeRegistry>>,
);

struct SavedPipelineParticipantReference<'a> {
    alias: &'a str,
    project_id: Option<ProjectId>,
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
}

/// FU-353: claim-bound capabilities lent into a saved pipeline child (pinned
/// artifact authority, index/memory toolkit support, caller attachment ceiling,
/// and target-scoped agent memory authority).
#[derive(Clone)]
pub(super) struct NestedPipelineCapabilities {
    pub(super) artifacts: Option<ArtifactToolAuthority>,
    pub(super) index_tools: Result<IndexToolAuthority, IndexToolsWithheld>,
    pub(super) attachment_library: Option<Arc<super::attachment_tools::AttachmentLibrary>>,
    pub(super) caller_attachments_enabled: bool,
    pub(super) agent_memory: Option<super::agent_memory_tools::AgentMemoryAuthority>,
    /// SEC-5B2-03: parent run execution deadline lent to saved child pipelines.
    pub(super) execution_deadline: Option<tokio::time::Instant>,
    /// 5d-3: claim-scoped HTTP action executor lent to saved child pipelines and tools.
    pub(super) http_executor:
        Option<Arc<dyn super::graph::http_action_runtime::PipelineHttpActionExecutor>>,
    /// 5e-4: shared per-execution DB action executor (4-permit execution / 32-permit worker semaphores).
    pub(super) db_executor:
        Option<Arc<dyn super::graph::db_action_runtime::PipelineDbActionExecutor>>,
    /// 5e-4: claim-fenced DB session journal lent to saved child pipelines and tools.
    pub(super) db_session_journal:
        Option<Arc<dyn super::graph::db_action_runtime::DbSessionJournal>>,
    /// 5d-3: claim-scoped saved-child scope registrar lent to saved child pipelines and tools.
    pub(super) saved_child_registrar:
        Option<Arc<dyn saved_child_scope_provider::SavedChildScopeRegistrar>>,
}

impl Default for NestedPipelineCapabilities {
    fn default() -> Self {
        Self {
            artifacts: None,
            index_tools: Err(IndexToolsWithheld::NotServedOnThisPath),
            attachment_library: None,
            caller_attachments_enabled: false,
            agent_memory: None,
            execution_deadline: None,
            http_executor: None,
            db_executor: None,
            db_session_journal: None,
            saved_child_registrar: None,
        }
    }
}

#[derive(Clone)]
struct PipelineApplicationRuntime<'a> {
    platform: &'a PlatformClient,
    authority: &'a ClaimBoundRuntimeContextAuthority,
    connector: Arc<dyn McpConnector>,
    code: Option<Arc<dyn super::graph::CodeSandboxRuntime>>,
    context: Arc<ClaimScopedEliteaContext>,
    model_facade: Arc<ModelFacade>,
    node_events: PipelineNodeEventSender,
    mcp_tokens: &'a Map<String, Value>,
    tool_policy: Arc<ToolAdmissionPolicy>,
    model_scopes: ModelScopeSessions,
    conversation_thread_id: String,
    materialization: ApplicationMaterializationPath,
    /// FU-353 D4(a)/D6(a): plain pinned artifact authority (no Office/Web/Browser
    /// hosts) lent to nested agents and nested saved pipelines.
    nested_artifacts: Option<ArtifactToolAuthority>,
    /// FU-353 D6(a): claim-bound index/memory toolkit authority lent to nested
    /// agents and nested saved pipelines.
    index_tools: Result<IndexToolAuthority, IndexToolsWithheld>,
    /// FU-353 D1(a): conversation attachment library + monotonic caller ceiling.
    attachment_library: Option<Arc<super::attachment_tools::AttachmentLibrary>>,
    caller_attachments_enabled: bool,
    /// FU-353 D2(a1): claim-bound agent memory authority (re-targeted per child).
    agent_memory: Option<super::agent_memory_tools::AgentMemoryAuthority>,
    /// The run's fenced node journals, lent to every saved child pipeline so its
    /// effectful direct nodes run behind a journal too (FU-248). `None` where
    /// the run has no root journal owner (a pipeline served as an agent's tool).
    node_recovery: Option<Arc<dyn super::graph::node_recovery_runtime::NodeRecoveryFactory>>,
    /// FU-358: lends a claim-fenced journal factory scoped to one call of a
    /// saved pipeline offered as a tool of a non-member agent.
    pipeline_tool_journals:
        Option<Arc<dyn super::graph::node_recovery_runtime::PipelineToolJournalAuthority>>,
    /// FU-323a: the root Agent-node re-entries this claim's inspect step
    /// proved; `None` outside a checkpoint recovery and below the root.
    root_reentry: Option<Arc<scoped_runtime::RootAgentReentry>>,
    /// SEC-5B2-03: parent run execution deadline lent to saved child pipelines.
    execution_deadline: Option<tokio::time::Instant>,
    /// 5d-3: claim-scoped HTTP action executor lent to saved child pipelines and tools.
    http_executor: Option<Arc<dyn super::graph::http_action_runtime::PipelineHttpActionExecutor>>,
    /// 5e-4: shared per-execution DB action executor lent to saved child pipelines and tools.
    db_executor: Option<Arc<dyn super::graph::db_action_runtime::PipelineDbActionExecutor>>,
    /// 5e-4: claim-fenced DB session journal lent to saved child pipelines and tools.
    db_session_journal: Option<Arc<dyn super::graph::db_action_runtime::DbSessionJournal>>,
    /// 5d-3: claim-scoped saved-child scope registrar lent to saved child pipelines and tools.
    saved_child_registrar: Option<Arc<dyn saved_child_scope_provider::SavedChildScopeRegistrar>>,
}

impl<'a> PipelineApplicationRuntime<'a> {
    fn application_dependencies(
        &self,
        connector: Arc<dyn McpConnector>,
        materialization: ApplicationMaterializationPath,
    ) -> ApplicationToolDependencies<'a> {
        ApplicationToolDependencies::new(
            Arc::clone(&self.model_facade),
            Arc::clone(&self.tool_policy),
            connector,
            self.mcp_tokens,
        )
        .with_model_scopes(self.model_scopes.clone())
        .with_code(self.code.clone())
        .with_artifacts(self.nested_artifacts.clone())
        .with_index_tools(self.index_tools.clone())
        .with_attachments(
            self.attachment_library.clone(),
            self.caller_attachments_enabled,
        )
        .with_agent_memory(self.agent_memory.clone())
        .with_execution_deadline(self.execution_deadline)
        .with_http_action_capabilities(
            self.http_executor.clone(),
            self.saved_child_registrar.clone(),
        )
        .with_db_action_capabilities(self.db_executor.clone(), self.db_session_journal.clone())
        .with_materialization(materialization)
    }
}

/// Frozen, fully admitted application pipeline definition.
pub(crate) struct PipelineExecutionProfile {
    shell: OrdinaryNoToolProfile,
    definition: PipelineDefinition,
    http_action_snapshot: Option<Arc<super::graph::http_action::HttpActionFrozenSnapshotV2>>,
    db_action_snapshot: Option<Arc<super::graph::db_action::DbActionFrozenSnapshotV1>>,
    root_source_identity: Option<saved_child_scope_provider::SavedChildRootIdentity>,
    sensitive_direct_tools: BTreeMap<(String, String), SensitiveToolPolicy>,
    sensitive_llm_tools: BTreeMap<(String, String), SensitiveToolPolicy>,
    /// The pipeline runs under the discovery floor (ADR-0080).
    discovery_floor: bool,
}

fn parse_http_action_snapshot(
    definition: &PipelineDefinition,
    raw_snapshot: Option<&Value>,
) -> Result<
    Option<Arc<super::graph::http_action::HttpActionFrozenSnapshotV2>>,
    NativeAgentAssemblyError,
> {
    if !definition.has_http_nodes() {
        return Ok(None);
    }
    let raw = raw_snapshot.ok_or_else(|| {
        NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::InvalidConfiguration,
            "pipeline contains HTTP Request nodes without a Main-frozen http_action_snapshot",
        )
        .with_cause("graph.pipeline.http_action_snapshot_missing", None)
    })?;
    let snapshot =
        super::graph::http_action::HttpActionFrozenSnapshotV2::from_value(raw).map_err(|_| {
            NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                "pipeline http_action_snapshot is malformed",
            )
            .with_cause("graph.pipeline.http_action_snapshot_invalid", None)
        })?;
    Ok(Some(Arc::new(snapshot)))
}

/// The canonical GUID text of an id in the frozen JSON, or nothing.
fn guid_identity(value: Option<&Value>) -> Option<String> {
    value
        .and_then(super::protocol::guid_value)
        .map(str::to_owned)
}

fn db_action_snapshot_invalid_error() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidConfiguration,
        "pipeline db_action_snapshot is malformed or bound to a different scope",
    )
    .with_cause("graph.pipeline.db_action_snapshot_invalid", None)
}

fn parse_db_action_snapshot(
    definition: &PipelineDefinition,
    application: &Map<String, Value>,
) -> Result<Option<Arc<super::graph::db_action::DbActionFrozenSnapshotV1>>, NativeAgentAssemblyError>
{
    if !definition.has_db_nodes() {
        return Ok(None);
    }
    let version_details = application.get("version_details");
    let raw = version_details
        .and_then(|details| details.get("db_action_snapshot"))
        .ok_or_else(|| {
            NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                "pipeline contains DB action nodes without a Main-frozen db_action_snapshot",
            )
            .with_cause("graph.pipeline.db_action_snapshot_missing", None)
        })?;
    let snapshot = super::graph::db_action::DbActionFrozenSnapshotV1::from_value(raw)
        .map_err(|_| db_action_snapshot_invalid_error())?;
    let expected_app_id = guid_identity(application.get("id"))
        .and_then(|text| text.parse::<ApplicationId>().ok())
        .ok_or_else(db_action_snapshot_invalid_error)?;
    let expected_version_id = guid_identity(application.get("version_id"))
        .or_else(|| guid_identity(version_details.and_then(|details| details.get("id"))))
        .and_then(|text| text.parse::<ApplicationVersionId>().ok())
        .ok_or_else(db_action_snapshot_invalid_error)?;
    let expected_project_id = match application.get("project_id") {
        None | Some(Value::Null) => snapshot.project_id(),
        Some(raw_proj) => guid_identity(Some(raw_proj))
            .and_then(|s| s.parse::<ProjectId>().ok())
            .ok_or_else(db_action_snapshot_invalid_error)?,
    };
    snapshot
        .verify_scope(expected_project_id, expected_app_id, expected_version_id)
        .map_err(|_| db_action_snapshot_invalid_error())?;
    Ok(Some(Arc::new(snapshot)))
}

impl PipelineExecutionProfile {
    /// Admit a saved pipeline without constructing a model, tool or credential.
    pub(crate) fn validate(
        request: &AgentExecutionRequest,
        resume: bool,
    ) -> Result<Self, NativeAgentAssemblyError> {
        let shell = OrdinaryNoToolProfile::validate_pipeline_shell(request, resume)?;
        let definition = PipelineDefinition::from_yaml(shell.instructions())
            .map_err(|error| pipeline_configuration_error(&error))?;
        let http_action_snapshot = parse_http_action_snapshot(
            &definition,
            request
                .payload
                .application
                .get("version_details")
                .and_then(|details| details.get("http_action_snapshot")),
        )?;
        let db_action_snapshot =
            parse_db_action_snapshot(&definition, &request.payload.application)?;
        let root_source_identity =
            saved_child_scope_provider::SavedChildRootIdentity::from_source_definition(
                request.payload.application.get("source_definition"),
            );
        Ok(Self {
            shell,
            definition,
            http_action_snapshot,
            db_action_snapshot,
            root_source_identity,
            sensitive_direct_tools: BTreeMap::new(),
            sensitive_llm_tools: BTreeMap::new(),
            discovery_floor: false,
        })
    }

    pub(crate) fn validate_mcp_authorization_resume(
        request: &AgentExecutionRequest,
    ) -> Result<Self, NativeAgentAssemblyError> {
        let shell = OrdinaryNoToolProfile::validate_pipeline_mcp_authorization_shell(request)?;
        let definition = PipelineDefinition::from_yaml(shell.instructions())
            .map_err(|error| pipeline_configuration_error(&error))?;
        let http_action_snapshot = parse_http_action_snapshot(
            &definition,
            request
                .payload
                .application
                .get("version_details")
                .and_then(|details| details.get("http_action_snapshot")),
        )?;
        let db_action_snapshot =
            parse_db_action_snapshot(&definition, &request.payload.application)?;
        let root_source_identity =
            saved_child_scope_provider::SavedChildRootIdentity::from_source_definition(
                request.payload.application.get("source_definition"),
            );
        Ok(Self {
            shell,
            definition,
            http_action_snapshot,
            db_action_snapshot,
            root_source_identity,
            sensitive_direct_tools: BTreeMap::new(),
            sensitive_llm_tools: BTreeMap::new(),
            discovery_floor: false,
        })
    }

    pub(crate) fn validate_guardrail_authorization_resume(
        request: &AgentExecutionRequest,
    ) -> Result<Self, NativeAgentAssemblyError> {
        let shell =
            OrdinaryNoToolProfile::validate_pipeline_guardrail_authorization_shell(request)?;
        let definition = PipelineDefinition::from_yaml(shell.instructions())
            .map_err(|error| pipeline_configuration_error(&error))?;
        let http_action_snapshot = parse_http_action_snapshot(
            &definition,
            request
                .payload
                .application
                .get("version_details")
                .and_then(|details| details.get("http_action_snapshot")),
        )?;
        let db_action_snapshot =
            parse_db_action_snapshot(&definition, &request.payload.application)?;
        let root_source_identity =
            saved_child_scope_provider::SavedChildRootIdentity::from_source_definition(
                request.payload.application.get("source_definition"),
            );
        Ok(Self {
            shell,
            definition,
            http_action_snapshot,
            db_action_snapshot,
            root_source_identity,
            sensitive_direct_tools: BTreeMap::new(),
            sensitive_llm_tools: BTreeMap::new(),
            discovery_floor: false,
        })
    }

    pub(super) fn from_nested_version(
        version: &serde_json::Map<String, serde_json::Value>,
        fallback: &OrdinaryNoToolProfile,
    ) -> Result<Self, NativeAgentAssemblyError> {
        let shell = OrdinaryNoToolProfile::from_nested_pipeline_version(version, fallback)?;
        let definition = PipelineDefinition::from_yaml(shell.instructions())
            .map_err(|error| pipeline_configuration_error(&error))?;
        let http_action_snapshot =
            parse_http_action_snapshot(&definition, version.get("http_action_snapshot"))?;
        let db_action_snapshot = if definition.has_db_nodes() {
            match version.get("db_action_snapshot") {
                Some(raw) => Some(Arc::new(
                    super::graph::db_action::DbActionFrozenSnapshotV1::from_value(raw)
                        .map_err(|_| db_action_snapshot_invalid_error())?,
                )),
                None => None,
            }
        } else {
            None
        };
        Ok(Self {
            shell,
            definition,
            http_action_snapshot,
            db_action_snapshot,
            root_source_identity: None,
            sensitive_direct_tools: BTreeMap::new(),
            sensitive_llm_tools: BTreeMap::new(),
            discovery_floor: false,
        })
    }

    pub(super) fn verify_db_action_snapshot_scope(
        &self,
        project_id: ProjectId,
        application_id: ApplicationId,
        version_id: ApplicationVersionId,
    ) -> Result<(), NativeAgentAssemblyError> {
        if let Some(snapshot) = self.db_action_snapshot.as_ref() {
            snapshot
                .verify_scope(project_id, application_id, version_id)
                .map_err(|_| db_action_snapshot_invalid_error())?;
        }
        Ok(())
    }

    #[must_use]
    pub(crate) const fn shell(&self) -> &OrdinaryNoToolProfile {
        &self.shell
    }

    #[must_use]
    pub(crate) const fn definition(&self) -> &PipelineDefinition {
        &self.definition
    }

    #[must_use]
    pub(crate) fn into_definition(self) -> PipelineDefinition {
        self.definition
    }

    /// Bind node selections to the exact frozen toolkit aliases before any
    /// credential or client is constructed.
    #[allow(clippy::too_many_lines)] // Security admission stays visibly ordered before redemption.
    pub(crate) fn validate_tool_snapshot(
        &mut self,
        snapshot: &FrozenToolSnapshot<'_>,
        policy: &ToolAdmissionPolicy,
    ) -> Result<(), NativeAgentAssemblyError> {
        // Each refusal names the node kind that selected the alias.
        type ScopeError = fn() -> NativeAgentAssemblyError;
        let mut aliases = BTreeMap::new();
        let llm_aliases = self
            .definition
            .llm_tool_selections()
            .map(super::graph::LlmToolkitSelection::alias)
            .map(|alias| (alias, invalid_pipeline_tool_scope as ScopeError));
        let direct_aliases = self
            .definition
            .direct_tool_selections()
            .map(super::graph::DirectToolSelection::alias)
            .map(|alias| (alias, invalid_direct_tool_scope as ScopeError));
        for (alias, invalid_scope) in llm_aliases.chain(direct_aliases) {
            // #4028: a toolkit Main left out (its credential is gone) is a
            // known alias; materialization names it and the nodes that
            // select it handle it as any left-out toolkit.
            if alias == ASK_USER_TOOLSET_NAME
                || snapshot.leaves_out(alias)
                || snapshot
                    .iter()
                    .any(|reference| reference.toolkit_name() == alias)
            {
                continue;
            }
            let key = legacy_toolkit_key(alias);
            let mut matches = snapshot.iter().filter(|reference| {
                !key.is_empty() && legacy_toolkit_key(reference.toolkit_name()) == key
            });
            let canonical = matches.next().ok_or_else(invalid_scope)?;
            if matches.next().is_some() {
                return Err(invalid_scope());
            }
            aliases.insert(alias.to_owned(), canonical.toolkit_name().to_owned());
        }
        self.definition.resolve_legacy_toolkit_aliases(&aliases);
        self.sensitive_direct_tools.clear();
        self.sensitive_llm_tools.clear();
        self.discovery_floor = policy.discovery_floor();
        for selection in self.definition.llm_tool_selections() {
            if selection.alias() == ASK_USER_TOOLSET_NAME {
                if !self.shell.internal_tools().ask_user_enabled()
                    || selection.tools() != [ASK_USER_TOOL_NAME]
                {
                    return Err(invalid_pipeline_tool_scope());
                }
                continue;
            }
            let mut matches = snapshot
                .iter()
                .filter(|reference| reference.toolkit_name() == selection.alias());
            let Some(reference) = matches.next() else {
                // #4028: the node runs without a toolkit Main left out.
                if snapshot.leaves_out(selection.alias()) {
                    continue;
                }
                return Err(invalid_pipeline_tool_scope());
            };
            if matches.next().is_some() || reference.kind() == FrozenToolKind::Application {
                return Err(invalid_pipeline_tool_scope());
            }
            if policy.toolkit_decision(reference.tool_type()) != ToolAdmissionDecision::Allowed {
                return Err(unsupported_pipeline_tool_scope());
            }
            for tool_name in selection.tools() {
                if policy.tool_decision(reference.tool_type(), tool_name)
                    != ToolAdmissionDecision::Allowed
                {
                    return Err(unsupported_pipeline_tool_scope());
                }
                // ADR-0043 decision 4: a "read untrusted, then act"
                // candidate is a guard the node's gate confirms only after
                // an untrusted read.
                // ADR-0080: Main answers a read under the floor too.
                if let Some(sensitive) = policy
                    .sensitive_tool_in(
                        reference.tool_type(),
                        reference.toolkit_name(),
                        reference.settings(),
                        tool_name,
                    )
                    .or_else(|| {
                        policy.checked_read_in(
                            reference.tool_type(),
                            reference.toolkit_name(),
                            reference.settings(),
                            tool_name,
                        )
                    })
                    .or_else(|| {
                        policy.untrusted_act_tool_in(
                            reference.tool_type(),
                            reference.toolkit_name(),
                            reference.settings(),
                            tool_name,
                        )
                    })
                {
                    self.sensitive_llm_tools.insert(
                        (selection.alias().to_owned(), tool_name.to_owned()),
                        sensitive,
                    );
                }
                let configured = reference
                    .settings()
                    .and_then(|settings| settings.get("selected_tools"))
                    .and_then(serde_json::Value::as_array);
                if configured.is_some_and(|configured| {
                    !configured.is_empty()
                        && !configured
                            .iter()
                            .any(|name| name.as_str() == Some(tool_name))
                }) {
                    return Err(invalid_pipeline_tool_scope());
                }
            }
        }
        for selection in self.definition.direct_tool_selections() {
            let mut matches = snapshot
                .iter()
                .filter(|reference| reference.toolkit_name() == selection.alias());
            let Some(reference) = matches.next() else {
                // #4028: refused at assembly as an unavailable tool, with
                // the toolkit named on the notice (the left-out path).
                if snapshot.leaves_out(selection.alias()) {
                    continue;
                }
                return Err(invalid_direct_tool_scope());
            };
            let expected_kind = match selection.kind() {
                DirectToolNodeKind::Toolkit => FrozenToolKind::Configured,
                DirectToolNodeKind::Mcp => FrozenToolKind::Mcp,
            };
            if matches.next().is_some() || reference.kind() != expected_kind {
                return Err(invalid_direct_tool_scope());
            }
            if policy.toolkit_decision(reference.tool_type()) != ToolAdmissionDecision::Allowed {
                return Err(unsupported_direct_tool_scope());
            }
            if policy.tool_decision(reference.tool_type(), selection.tool())
                != ToolAdmissionDecision::Allowed
            {
                return Err(unsupported_direct_tool_scope());
            }
            if let Some(sensitive) = policy
                .sensitive_tool_in(
                    reference.tool_type(),
                    reference.toolkit_name(),
                    reference.settings(),
                    selection.tool(),
                )
                .or_else(|| {
                    policy.checked_read_in(
                        reference.tool_type(),
                        reference.toolkit_name(),
                        reference.settings(),
                        selection.tool(),
                    )
                })
            {
                self.sensitive_direct_tools.insert(
                    (selection.alias().to_owned(), selection.tool().to_owned()),
                    sensitive,
                );
            }
            let configured = reference
                .settings()
                .and_then(|settings| settings.get("selected_tools"))
                .and_then(serde_json::Value::as_array);
            if configured.is_some_and(|configured| {
                !configured.is_empty()
                    && !configured
                        .iter()
                        .any(|name| name.as_str() == Some(selection.tool()))
            }) {
                return Err(invalid_direct_tool_scope());
            }
        }
        let mut application_identities = BTreeMap::new();
        for selection in self.definition.application_selections() {
            let identity = validate_application_selection(selection, snapshot, policy)?;
            if application_identities
                .insert(identity, selection.alias())
                .is_some_and(|alias| alias != selection.alias())
            {
                return Err(invalid_pipeline_tool_scope());
            }
        }
        Ok(())
    }

    /// Whether a node asks before it runs because of the discovery floor.
    fn has_floor_question(&self, unowned_only: bool) -> bool {
        self.discovery_floor && self.definition.has_floor_gated_node(unowned_only)
    }

    fn sensitive_direct_tool(
        &self,
        selection: &DirectToolSelection,
    ) -> Option<SensitiveToolPolicy> {
        self.sensitive_direct_tools
            .get(&(selection.alias().to_owned(), selection.tool().to_owned()))
            .cloned()
    }

    /// Whether the pipeline has a read that Main answers for (ADR-0080): it can
    /// pause too, for example for the use of a personal sign-in.
    fn has_checked_read(&self) -> bool {
        self.sensitive_llm_tools
            .values()
            .chain(self.sensitive_direct_tools.values())
            .any(SensitiveToolPolicy::is_checked_read)
    }

    fn sensitive_llm_tools(&self) -> BTreeMap<(String, String), SensitiveToolPolicy> {
        self.sensitive_llm_tools.clone()
    }
}

/// Authorized assembler for stored pipelines backed by ADK `GraphAgent`.
pub(crate) struct PipelineNativeAgentAssembler {
    sandbox: Option<Arc<super::graph::CodeRuntimeFactory>>,
    state: NativePipelineStateBackend,
    tool_policy: Arc<ToolAdmissionPolicy>,
    platform: Option<Arc<PlatformClient>>,
    model_facade: Option<Arc<ModelFacade>>,
    mcp_connector: Arc<dyn McpConnector>,
    /// The index tools' vector client and embeddings route (ADR-0030 I1);
    /// `None` on a deployment without a `vector_target`.
    index_runtime: Option<Arc<IndexIngestRuntime>>,
    /// The platform object client the Office families (`pptx`, `docx`, `xlsx`) use (ADR-0032).
    /// A tool that asks a model uses the pipeline version's own (#4241).
    office_runtime: Option<Arc<crate::transport::office_host::OfficeRuntime>>,
    /// The completions one run's toolkit nodes may make in total.
    toolkit_model_call_cap: u32,
    /// Test-only: compose fixed Parallel with scoped Agent participants.
    #[cfg(test)]
    fixed_parallel_for_tests: bool,
    /// Test-only: the decision source the test binding fetches from.
    #[cfg(test)]
    fanout_decisions_for_tests:
        Option<Arc<dyn elitea_agent_runtime::graph::fanout::runner::DecisionSource>>,
    /// The web families' runtime (#1238).
    web_runtime: Option<Arc<crate::transport::metering::WebRuntime>>,
    /// Worker-wide DB Action connection semaphore (`<= 32` concurrent connections across all runs).
    db_worker_semaphore: Arc<tokio::sync::Semaphore>,
    /// Test seam: the continuation a fresh start takes, so a conversation an older worker
    /// paused can be produced by the very resolver that paused it.
    #[cfg(test)]
    fresh_start_continuation: ApplicationContinuation,
}

impl PipelineNativeAgentAssembler {
    /// The claim's context for a pipeline whose only need of one is a
    /// provider toolkit (#3992), or `None` when it cannot be had here: no
    /// platform client, a refused redemption, or a handed-off thread (ADR-0034
    /// Phase 1 runs direct agents only there). `None` leaves the bridge
    /// unlent, so the provider family leaves only its own toolkit out with
    /// its reason instead of failing the whole pipeline.
    async fn provider_context(
        &self,
        runtime_context: &ClaimBoundRuntimeContextAuthority,
    ) -> Option<Arc<ClaimScopedEliteaContext>> {
        let platform = self.platform.as_ref()?;
        match platform.redeem_elitea_context(runtime_context).await {
            Ok(context) if context.workspace().is_none() => Some(Arc::new(context)),
            Ok(_) => {
                tracing::info!(
                    "provider toolkits are left out: the thread is handed off to a workspace"
                );
                None
            }
            Err(error) => {
                tracing::warn!(%error, "provider toolkits are left out: the claim was not redeemed");
                None
            }
        }
    }

    #[cfg(not(test))]
    #[allow(clippy::unused_self)] // The test build reads its own flag.
    const fn fanout_composition(&self) -> super::session::FanoutComposition {
        super::session::FanoutComposition::Bound
    }

    #[cfg(test)]
    fn fanout_composition(&self) -> super::session::FanoutComposition {
        if self.fixed_parallel_for_tests {
            super::session::FanoutComposition::BoundForTests(
                self.fanout_decisions_for_tests.clone(),
            )
        } else {
            super::session::FanoutComposition::Bound
        }
    }

    /// Test-only: a bound fixed Parallel, the composition the fan-out acceptance
    /// needs before it is admitted.
    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_fixed_parallel_for_tests(mut self) -> Self {
        self.fixed_parallel_for_tests = true;
        self
    }

    /// Test-only: the test binding fetches decisions from `source`.
    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_fanout_decisions_for_tests(
        mut self,
        source: Arc<dyn elitea_agent_runtime::graph::fanout::runner::DecisionSource>,
    ) -> Self {
        self.fanout_decisions_for_tests = Some(source);
        self
    }

    pub(crate) fn with_sandbox(
        mut self,
        sandbox: Option<Arc<super::graph::CodeRuntimeFactory>>,
    ) -> Self {
        self.sandbox = sandbox;
        self
    }

    /// Lend the Office runtime (ADR-0032 P3).
    #[must_use]
    pub(crate) fn with_office_runtime(
        mut self,
        office_runtime: Option<Arc<crate::transport::office_host::OfficeRuntime>>,
    ) -> Self {
        self.office_runtime = office_runtime;
        self
    }

    /// The completions one run's toolkit nodes may make in total.
    #[must_use]
    pub(crate) fn with_toolkit_model_call_cap(mut self, cap: u32) -> Self {
        self.toolkit_model_call_cap = cap;
        self
    }

    /// Lend the web families' runtime (#1238).
    #[must_use]
    pub(crate) fn with_web_runtime(
        mut self,
        web_runtime: Option<Arc<crate::transport::metering::WebRuntime>>,
    ) -> Self {
        self.web_runtime = web_runtime;
        self
    }

    /// Lend the indexing runtime (ADR-0030 I1).
    #[must_use]
    pub(crate) fn with_index_runtime(
        mut self,
        index_runtime: Option<Arc<IndexIngestRuntime>>,
    ) -> Self {
        self.index_runtime = index_runtime;
        self
    }
    /// Use the shared `agentstate` database for both ADK sessions and graph
    /// checkpoints, with separate claim-fenced tables and one immutable lease.
    #[must_use]
    pub(crate) fn postgres(
        pool: PgPool,
        session_limits: SessionLimits,
        checkpoint_limits: CheckpointLimits,
        tool_policy: Arc<ToolAdmissionPolicy>,
        platform: Arc<PlatformClient>,
        model_facade: Arc<ModelFacade>,
    ) -> Self {
        Self {
            sandbox: None,
            state: NativePipelineStateBackend::postgres(pool, session_limits, checkpoint_limits),
            tool_policy,
            platform: Some(platform),
            model_facade: Some(model_facade),
            mcp_connector: Arc::new(AdkHttpMcpConnector::new()),
            index_runtime: None,
            office_runtime: None,
            toolkit_model_call_cap: crate::transport::model_text::DEFAULT_TOOLKIT_MODEL_CALLS,
            web_runtime: None,
            db_worker_semaphore:
                elitea_agent_runtime::toolkits::DbConnectionLimits::default_worker_semaphore(),
            #[cfg(test)]
            fixed_parallel_for_tests: false,
            #[cfg(test)]
            fanout_decisions_for_tests: None,
            #[cfg(test)]
            fresh_start_continuation: ApplicationContinuation::Scoped,
        }
    }

    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_state(
        sessions: Arc<dyn adk_rust::session::SessionService>,
        checkpointer: Arc<dyn adk_rust::graph::Checkpointer>,
    ) -> Self {
        let tool_policy = Arc::new(
            ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new())
                .expect("empty tool policy"),
        );
        Self {
            sandbox: None,
            state: NativePipelineStateBackend::injected(sessions, checkpointer),
            tool_policy,
            platform: None,
            model_facade: None,
            mcp_connector: Arc::new(AdkHttpMcpConnector::new()),
            index_runtime: None,
            office_runtime: None,
            toolkit_model_call_cap: crate::transport::model_text::DEFAULT_TOOLKIT_MODEL_CALLS,
            web_runtime: None,
            db_worker_semaphore:
                elitea_agent_runtime::toolkits::DbConnectionLimits::default_worker_semaphore(),
            #[cfg(test)]
            fixed_parallel_for_tests: false,
            #[cfg(test)]
            fanout_decisions_for_tests: None,
            #[cfg(test)]
            fresh_start_continuation: ApplicationContinuation::Scoped,
        }
    }

    /// Lend the content client of the claim-fenced fan-out decision routes.
    #[must_use]
    pub(crate) fn with_fanout_decisions(
        mut self,
        client: Arc<crate::transport::InputContentClient>,
    ) -> Self {
        self.state = self.state.with_fanout_decisions(client);
        self
    }

    /// SEC-5E4-04: share the worker-wide 32-permit DB connection semaphore across
    /// ordinary-agent and pipeline assemblers.
    #[must_use]
    pub(crate) fn with_db_worker_semaphore(
        mut self,
        semaphore: Arc<tokio::sync::Semaphore>,
    ) -> Self {
        self.db_worker_semaphore = semaphore;
        self
    }

    #[cfg(test)]
    #[must_use]
    pub(super) fn with_fresh_start_continuation(
        mut self,
        continuation: ApplicationContinuation,
    ) -> Self {
        self.fresh_start_continuation = continuation;
        self
    }

    #[must_use]
    pub(crate) fn with_mcp_connector(mut self, connector: Arc<dyn McpConnector>) -> Self {
        self.mcp_connector = connector;
        self
    }

    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_runtime_clients(
        mut self,
        platform: Arc<PlatformClient>,
        model_facade: Arc<ModelFacade>,
    ) -> Self {
        self.platform = Some(platform);
        self.model_facade = Some(model_facade);
        self
    }

    #[cfg(test)]
    #[must_use]
    pub(crate) fn with_tool_policy(mut self, policy: Arc<ToolAdmissionPolicy>) -> Self {
        self.tool_policy = policy;
        self
    }

    #[allow(clippy::too_many_arguments, clippy::too_many_lines)] // Keep distinct authority owners explicit at node binding.
    async fn bind_node_runtimes(
        &self,
        profile: &PipelineExecutionProfile,
        toolsets: AdmittedToolSnapshot<'_>,
        mcp_tokens: &Map<String, Value>,
        runtime_context: &Arc<ClaimBoundRuntimeContextAuthority>,
        tool_policy: &Arc<ToolAdmissionPolicy>,
        model_scopes: ModelScopeSessions,
        code: Option<Arc<dyn super::graph::CodeSandboxRuntime>>,
        composition: &AdmittedPipelineComposition,
        continuation: ApplicationContinuation,
        conversation_thread_id: String,
        conversation_id: String,
        node_recovery: Option<Arc<dyn super::graph::node_recovery_runtime::NodeRecoveryFactory>>,
        pipeline_tool_journals: Option<
            Arc<dyn super::graph::node_recovery_runtime::PipelineToolJournalAuthority>,
        >,
        db_session_journal: Option<Arc<dyn super::graph::db_action_runtime::DbSessionJournal>>,
        run_egress: Arc<elitea_agent_runtime::egress::RunEgress>,
        root_reentry: Option<Arc<scoped_runtime::RootAgentReentry>>,
        nested_attachment_library: Option<Arc<super::attachment_tools::AttachmentLibrary>>,
        execution_deadline: Option<tokio::time::Instant>,
    ) -> Result<PipelineRuntimeBindings, NativeAgentAssemblyError> {
        let has_llm_nodes = profile.definition().has_llm_nodes();
        let has_direct_tool_nodes = profile.definition().has_direct_tool_nodes();
        let has_application_nodes = profile.definition().has_application_nodes();
        let http_executor: Option<
            Arc<dyn super::graph::http_action_runtime::PipelineHttpActionExecutor>,
        > = self.platform.as_ref().map(|platform| {
            Arc::new(
                super::graph::http_action_runtime::ClaimHttpActionExecutor::new(
                    Arc::clone(platform),
                    Arc::clone(runtime_context),
                ),
            ) as Arc<dyn super::graph::http_action_runtime::PipelineHttpActionExecutor>
        });
        let saved_child_registrar: Option<
            Arc<dyn saved_child_scope_provider::SavedChildScopeRegistrar>,
        > = self.platform.as_ref().map(|platform| {
            Arc::new(
                saved_child_scope_provider::ClaimSavedChildScopeRegistrar::new(
                    Arc::clone(platform),
                    Arc::clone(runtime_context),
                ),
            ) as Arc<dyn saved_child_scope_provider::SavedChildScopeRegistrar>
        });
        let http_action_binding = if profile.definition().has_http_nodes() {
            let executor = http_executor
                .clone()
                .ok_or_else(unsupported_pipeline_runtime)?;
            let snapshot = profile.http_action_snapshot.clone().ok_or_else(|| {
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::InvalidConfiguration,
                    "pipeline contains HTTP Request nodes without a Main-frozen http_action_snapshot",
                )
                .with_cause("graph.pipeline.http_action_snapshot_missing", None)
            })?;
            Some((executor, snapshot))
        } else {
            None
        };
        // 5e-4: construct ONE shared per-execution 4-permit DB connection semaphore
        // (backed by the worker-wide 32-permit semaphore) so root DB nodes,
        // Parallel/Map DB children, saved child pipelines, and durable pipeline tools
        // all share the exact same per-execution concurrency cap.
        let shared_db_executor: Option<
            Arc<dyn super::graph::db_action_runtime::PipelineDbActionExecutor>,
        > = db_session_journal.as_ref().map(|_| {
            Arc::new(super::graph::db_action_runtime::LiveDbActionExecutor::new(
                elitea_agent_runtime::toolkits::DbConnectionLimits::for_execution(Arc::clone(
                    &self.db_worker_semaphore,
                )),
                Arc::clone(tool_policy.db_egress_permits()),
                Arc::clone(&run_egress),
            )) as Arc<dyn super::graph::db_action_runtime::PipelineDbActionExecutor>
        });
        let db_action_binding = if profile.definition().has_db_nodes() {
            let snapshot = profile.db_action_snapshot.clone().ok_or_else(|| {
                NativeAgentAssemblyError::new(
                    NativeAgentAssemblyErrorCode::InvalidConfiguration,
                    "pipeline contains DB action nodes without a Main-frozen db_action_snapshot",
                )
                .with_cause("graph.pipeline.db_action_snapshot_missing", None)
            })?;
            let claimed_project_id = runtime_context
                .redemption_binding()
                .resource_project_id
                .parse::<ProjectId>()
                .map_err(|_| db_action_snapshot_invalid_error())?;
            snapshot
                .verify_scope(
                    claimed_project_id,
                    snapshot.application_id(),
                    snapshot.version_id(),
                )
                .map_err(|_| db_action_snapshot_invalid_error())?;
            let session_journal = db_session_journal
                .clone()
                .ok_or_else(unsupported_pipeline_runtime)?;
            let executor = shared_db_executor
                .clone()
                .ok_or_else(unsupported_pipeline_runtime)?;
            Some((executor, session_journal, snapshot))
        } else {
            None
        };
        let (node_event_sender, node_events) = pipeline_node_event_channel();
        if !has_llm_nodes && !has_direct_tool_nodes && !has_application_nodes {
            let mut nodes = PipelineNodeRuntimes::default().with_events(node_event_sender);
            if let Some((executor, snapshot)) = http_action_binding {
                nodes = nodes.with_http_action(executor, snapshot);
            }
            if let Some((executor, session_journal, snapshot)) = db_action_binding {
                nodes = nodes.with_db_action(executor, session_journal, snapshot);
            }
            if let Some(registrar) = saved_child_registrar {
                nodes = nodes.with_saved_child_registrar(registrar);
            }
            if let Some(identity) = profile.root_source_identity.clone() {
                nodes = nodes.with_root_source_identity(identity);
            }
            return Ok(PipelineRuntimeBindings {
                nodes,
                applications: ApplicationRuntimeProjection::default(),
                node_events: Some(node_events),
                skipped_application_children: Vec::new(),
                left_out_toolkits: Vec::new(),
            });
        }
        // The claim context is redeemed for the nodes that need it: the
        // LLM and application nodes (their model calls), and a toolkit node
        // that calls an index tool on a toolkit carrying a catalog (the query
        // embedding, ADR-0030 I1 — review round 1).
        let calls_index_tool = pipeline_calls_index_tool(profile.definition(), &toolsets);
        // An Office toolkit reads and writes documents under the claim's
        // credential, so its nodes need the redeemed context too (ADR-0032).
        // An `artifact` toolkit needs the host only for `create_new_bucket`
        // (#3375), so it alone redeems the context only when the run can call
        // that tool: a direct node on it, or a node that runs a model (which
        // redeems the context anyway). An Artifact-only pipeline of reads and
        // writes keeps assembling without a redemption, as before; its direct
        // `read_file` node answers an image, a PDF or an Office file with the
        // sentence that the type cannot be read (#4229).
        let has_office = self.office_runtime.is_some()
            && (super::ordinary::snapshot_carries_office_family_besides_artifact(&toolsets)
                || (super::ordinary::snapshot_carries_office_family(&toolsets)
                    && (has_llm_nodes
                        || has_application_nodes
                        || pipeline_calls_artifact_bucket_creation(
                            profile.definition(),
                            &toolsets,
                        ))));
        // A web toolkit's node meters its provider calls under the claim's
        // credential (#1238).
        let has_web = self.web_runtime.is_some()
            && self.model_facade.is_some()
            && super::ordinary::snapshot_carries_web_family(&toolsets);
        // A provider toolkit's node runs through the bridge as the claim's
        // actor (#3992).
        let has_provider = self.model_facade.is_some()
            && super::provider_bridge::snapshot_carries_provider_family(&toolsets);
        let context = if has_llm_nodes
            || has_application_nodes
            || calls_index_tool
            || has_office
            || has_web
        {
            let platform = self
                .platform
                .as_ref()
                .ok_or_else(unsupported_pipeline_runtime)?;
            tracing::Span::current().record("stage", "runtime_context");
            let context = platform
                .redeem_elitea_context(runtime_context)
                .await
                .map_err(NativeAgentAssemblyError::from)?;
            // ADR-0034 Phase 1: a handed-off thread runs direct agents only.
            if context.workspace().is_some() {
                return Err(super::workspace::workspace_run_unavailable());
            }
            Some(Arc::new(context))
        } else if has_provider {
            // A provider toolkit alone never fails the pipeline: without a
            // redeemed claim the bridge is not lent, and the family leaves
            // only its own toolkit out with the reason it names.
            self.provider_context(runtime_context).await
        } else {
            None
        };
        let model_facade = if has_llm_nodes || has_application_nodes {
            Some(
                self.model_facade
                    .clone()
                    .ok_or_else(unsupported_pipeline_runtime)?,
            )
        } else {
            None
        };
        tracing::Span::current().record("stage", "toolsets");
        let (delegation_root, selected_snapshot) =
            root_delegation_and_credentials(runtime_context, profile, toolsets);
        // ONE completion budget for everything this run's toolkit nodes ask a
        // model, as on the ordinary path.
        let toolkit_model_budget =
            crate::transport::model_text::ModelCallBudget::new(self.toolkit_model_call_cap);
        let toolkit_model = |context: &Arc<ClaimScopedEliteaContext>| {
            self.model_facade.as_ref().map_or_else(
                crate::indexing::tools::LazyStepbackModel::unbound,
                |facade| {
                    crate::indexing::tools::LazyStepbackModel::new(
                        super::ordinary::toolkit_model_binder(
                            facade,
                            profile.shell(),
                            context,
                            &toolkit_model_budget,
                        ),
                    )
                },
            )
        };
        // The claim is lent to the `artifact` family here as on the ordinary
        // path (#906): its authority is the live claim, and a direct node or a
        // model calls it mid-run, after assembly. Without it the family is
        // skipped and every node on an attached artifact toolkit is refused.
        let artifacts = self.platform.as_ref().map(|platform| {
            let authority = ArtifactToolAuthority::new(Arc::new(ClaimPlatformWriter::new(
                Arc::clone(platform),
                Arc::clone(runtime_context),
            )));
            // The Office host (ADR-0032): objects under the claim's credential.
            // A tool that asks a model (`fill_template`, a Jira image
            // description) binds the pipeline version's own for that call
            // (#4241), as a direct agent's tool does.
            match (has_office, self.office_runtime.as_ref(), context.as_ref()) {
                (true, Some(runtime), Some(context)) => {
                    let host = crate::transport::office_host::ClaimOfficeHost::new(
                        Arc::clone(runtime),
                        &context.model_facade_token(),
                        &context.resource_project_id().to_string(),
                        toolkit_model(context),
                    );
                    match host {
                        Ok(host) => {
                            let host = host.with_claim(
                                crate::transport::office_host::OfficeClaim::new(
                                    runtime_context,
                                    Some(conversation_id.clone()),
                                )
                                .with_attachment_bucket(Arc::new(
                                    super::attachments::ClaimAttachmentBucket::new(
                                        Arc::clone(platform),
                                        Arc::clone(runtime_context),
                                    ),
                                )),
                            );
                            // The `imagegen` toolkit's images API (#864): lent
                            // wherever the worker holds a model facade.
                            let host = host.with_budget(toolkit_model_budget.clone());
                            let host = if let Some(facade) = self.model_facade.as_ref() {
                                host.with_images(facade.images(), Arc::clone(context))
                            } else {
                                host
                            };
                            authority.with_office(Arc::new(host))
                        }
                        Err(_) => authority,
                    }
                }
                _ => authority,
            }
        });
        let artifacts = match (
            artifacts,
            self.web_runtime.as_ref(),
            self.model_facade.as_ref(),
            context.as_ref(),
        ) {
            (Some(authority), Some(web), Some(facade), Some(context)) if has_web => {
                Some(authority.with_web(web.host(facade, context, None)))
            }
            (artifacts, ..) => artifacts,
        };
        let artifacts = match (artifacts, self.model_facade.as_ref(), context.as_ref()) {
            (Some(authority), Some(facade), Some(context)) if has_provider => {
                match super::provider_bridge::provider_tool_host(facade, context) {
                    Some(host) => Some(authority.with_provider_tools(host)),
                    None => Some(authority),
                }
            }
            (artifacts, ..) => artifacts,
        };
        // The index tools (ADR-0030 I1) need the redeemed context for the
        // query embedding; the reason it is missing travels with the
        // materializer, so its warning names the real cause.
        let index_tools: Result<IndexToolAuthority, IndexToolsWithheld> = match (
            self.index_runtime.as_ref(),
            runtime_context.vector_token(),
            context.as_ref(),
        ) {
            (None, _, _) => Err(IndexToolsWithheld::NoVectorStore),
            (Some(_), None, _) => Err(IndexToolsWithheld::NoVectorToken),
            (Some(_), Some(_), None) => Err(IndexToolsWithheld::NoRuntimeContext),
            (Some(runtime), Some(token), Some(context)) => {
                Ok(IndexToolAuthority::new(Arc::new(ClaimIndexToolHost::new(
                    Arc::clone(runtime),
                    token,
                    Arc::clone(context),
                    Some(toolkit_model(context)),
                    runtime_context.index_removal_binding(),
                ))))
            }
        };
        let index_support = match index_tools.as_ref() {
            Ok(authority) => IndexToolSupport::Lent(authority),
            Err(reason) => IndexToolSupport::Withheld(*reason),
        };
        // A governed command (#1120): credentialed toolkits redeem per
        // invocation, and MCP connections redeem their listing once and
        // each call (#1474); a toolkit or connection the run cannot govern
        // refuses the pipeline. `None` (legacy) installs no wrapper.
        let governed = self.platform.as_ref().and_then(|platform| {
            crate::transport::credential_redeemer::governed_client(platform, runtime_context)
        });
        if runtime_context.governed_context_digest().is_some() && governed.is_none() {
            return Err(unsupported_pipeline_runtime());
        }
        // #3598: a toolkit whose settings or credential cannot be used is
        // left out; its LLM nodes run without it, a Toolkit node on it is
        // refused before the run, and the run's notice names it.
        let crate::toolkits::ConfiguredToolsets {
            toolsets: mut materialized,
            mut delegated_authorization,
            left_out,
        } = materialize_configured_toolsets_leaving_out_unusable(
            &selected_snapshot,
            tool_policy,
            mcp_tokens,
            artifacts.as_ref(),
            index_support,
            governed.as_ref(),
        )
        .await
        .map_err(tool_materialization_error)?;
        let left_out_toolkits = left_out_aliases(&left_out);
        let mcp_connector: Arc<dyn McpConnector> =
            match context.as_ref().and_then(|ctx| ctx.internal_run_token()) {
                Some(obo) => Arc::new(InternalOboMcpConnector::new(
                    Arc::clone(&self.mcp_connector),
                    obo,
                )),
                None => Arc::clone(&self.mcp_connector),
            };
        let (mut mcp, mcp_delegated_authorization) = if let Some(governed) = governed.as_ref() {
            let built = materialize_governed_mcp_toolsets(
                &selected_snapshot,
                &mcp_connector,
                tool_policy,
                governed,
            )
            .await
            .map_err(|error| mcp_materialization_error(&error))?;
            // A pipeline has no run notice to name a left-out connection in.
            if !built.left_out.is_empty() {
                return Err(unsupported_pipeline_runtime());
            }
            (built.toolsets, built.delegated_authorization)
        } else {
            materialize_mcp_toolsets_with_tokens_and_authorization(
                &selected_snapshot,
                mcp_connector.as_ref(),
                tool_policy,
                mcp_tokens,
            )
            .await
            .map_err(|error| mcp_materialization_error(&error))?
        };
        delegated_authorization
            .merge(mcp_delegated_authorization)
            .map_err(|()| unsupported_pipeline_runtime())?;
        materialized.append(&mut mcp);
        let mut toolsets = toolsets_by_alias(materialized)?;
        guard_unauthorized_direct_toolkits(
            profile,
            &mut toolsets,
            &delegated_authorization,
            tool_policy,
        )?;
        // `None`: a PIPELINE node does not bind the builder tools (#940 A8).
        // Both cases the modules exist for are chat turns, and a pipeline's
        // node profile carries no conversation the user toggled anything on
        // for — the shell's internal tools here come from the stored version,
        // not from a Modules menu. A toggle stored on a pipeline version is
        // therefore not silently honoured with a project write nobody asked
        // for in this run.
        for toolset in profile.shell().internal_tools().toolsets(None) {
            if toolsets
                .insert(toolset.name().to_owned(), toolset)
                .is_some()
            {
                return Err(invalid_pipeline_tool_scope());
            }
        }
        let toolsets = freeze_toolsets_by_alias(toolsets).await?;
        let direct_tool_resolver = build_direct_tool_resolver(
            profile,
            &toolsets,
            &left_out_toolkits,
            tool_policy.egress(),
            &direct_call_targets(&selected_snapshot),
        )?;
        // One assembly path for the whole graph: its shared skipped set feeds the notice (FU-243).
        // ADR-0044 decision 3: every saved agent or pipeline a node runs is a
        // delegation from this pipeline, narrowed against its own grants.
        let materialization = ApplicationMaterializationPath::native_graph(continuation)
            .with_delegation(delegation_root)
            .with_governed(governed.clone());
        materialization.record_left_out_toolkits(&left_out);
        // FU-353 D4(a)/D6(a): nested agents and nested saved pipelines receive
        // a plain pinned `ArtifactToolAuthority` (no Office/Web/Browser hosts).
        // It carries the provider bridge (#4015) when this claim has one, so
        // a nested agent's or saved pipeline's DeepWiki or Inventory toolkit
        // runs as this claim's actor in its project, like the root's.
        let nested_provider_host =
            self.model_facade
                .as_ref()
                .zip(context.as_ref())
                .and_then(|(facade, context)| {
                    super::provider_bridge::provider_tool_host(facade, context)
                });
        let nested_artifacts = self.platform.as_ref().map(|platform| {
            super::provider_bridge::nested_artifact_authority(
                Arc::new(ClaimPlatformWriter::new(
                    Arc::clone(platform),
                    Arc::clone(runtime_context),
                )),
                nested_provider_host,
            )
        });
        let caller_attachments_enabled = profile.shell().internal_tools().attachments_enabled();
        let nested_agent_memory = self.platform.as_ref().map(|platform| {
            super::agent_memory_tools::AgentMemoryAuthority::new(
                Arc::clone(platform),
                Arc::clone(runtime_context),
                Arc::clone(tool_policy.content_controls().untrusted()),
            )
        });
        let application_runtime = context
            .clone()
            .zip(model_facade.clone())
            .zip(self.platform.as_ref())
            .map(
                |((context, model_facade), platform)| PipelineApplicationRuntime {
                    platform,
                    authority: runtime_context,
                    connector: Arc::clone(&mcp_connector),
                    code,
                    context,
                    model_facade,
                    node_events: node_event_sender.clone(),
                    mcp_tokens,
                    tool_policy: Arc::clone(tool_policy),
                    model_scopes: model_scopes.clone(),
                    conversation_thread_id,
                    materialization: materialization.clone(),
                    nested_artifacts: nested_artifacts.clone(),
                    index_tools: index_tools.clone(),
                    attachment_library: nested_attachment_library.clone(),
                    caller_attachments_enabled,
                    agent_memory: nested_agent_memory.clone(),
                    node_recovery: node_recovery.clone(),
                    pipeline_tool_journals: pipeline_tool_journals.clone(),
                    root_reentry: root_reentry.clone(),
                    execution_deadline,
                    http_executor: http_executor.clone(),
                    db_executor: shared_db_executor.clone(),
                    db_session_journal: db_session_journal.clone(),
                    saved_child_registrar: saved_child_registrar.clone(),
                },
            );
        let (application_resolver, application_runtime, application_scopes) = match continuation {
            ApplicationContinuation::Scoped => {
                self.build_scoped_application_resolver(
                    profile,
                    &selected_snapshot,
                    runtime_context,
                    application_runtime,
                    composition,
                )
                .await?
            }
            ApplicationContinuation::LegacyUnscoped => {
                self.build_legacy_unscoped_application_resolver(
                    profile,
                    &selected_snapshot,
                    runtime_context,
                    application_runtime,
                    composition,
                )
                .await?
            }
        };
        let llm_factory = context.zip(model_facade).map(|(context, model_facade)| {
            Arc::new(NativePipelineLlmAgentFactory {
                fanout_branch: false,
                member_recovery: false,
                profile: profile.shell().clone(),
                context,
                model_facade,
                toolsets,
                left_out_toolkits,
                sensitive_tools: profile.sensitive_llm_tools(),
                delegated_authorization,
                ask_user_enabled: profile.shell().internal_tools().ask_user_enabled(),
                node_events: node_event_sender.clone(),
                model_scopes,
                run_caps: Arc::clone(tool_policy.run_caps()),
                content: Arc::clone(tool_policy.content_controls()),
                untrusted: Arc::clone(tool_policy.content_controls().untrusted()),
            }) as Arc<dyn PipelineLlmAgentFactory>
        });
        let mut nodes =
            PipelineNodeRuntimes::new(llm_factory, direct_tool_resolver, application_resolver)
                .with_tool_policy(Arc::clone(tool_policy))
                .with_delegated_servers(mcp_tokens)
                .with_events(node_event_sender)
                .with_composition_definitions(composition::composition_definitions_for(
                    profile.definition(),
                    &composition.children,
                ));
        if let Some((executor, snapshot)) = http_action_binding {
            nodes = nodes.with_http_action(executor, snapshot);
        }
        if let Some((executor, session_journal, snapshot)) = db_action_binding {
            nodes = nodes.with_db_action(executor, session_journal, snapshot);
        }
        if let Some(registrar) = saved_child_registrar {
            nodes = nodes.with_saved_child_registrar(registrar);
        }
        if let Some(identity) = profile.root_source_identity.clone() {
            nodes = nodes.with_root_source_identity(identity);
        }
        if let Some(scopes) = application_scopes {
            let catalog = scopes.checkpoint_catalog()?;
            scopes.validate_catalog(profile.definition(), &catalog)?;
            nodes = nodes
                .with_checkpoint_catalog(catalog)
                .with_application_scopes(scopes);
        }
        Ok(PipelineRuntimeBindings {
            nodes,
            applications: application_runtime,
            node_events: Some(node_events),
            skipped_application_children: materialization.skipped(),
            left_out_toolkits: materialization.left_out_toolkits(),
        })
    }

    /// The resolver of a conversation an older worker left paused inside an application call.
    ///
    /// It resolves participants by alias and owns no call receipts, exactly as the worker that
    /// paused the conversation did. Only `ApplicationContinuation::LegacyUnscoped` reaches it.
    async fn build_legacy_unscoped_application_resolver(
        &self,
        profile: &PipelineExecutionProfile,
        snapshot: &AdmittedToolSnapshot<'_>,
        runtime_context: &ClaimBoundRuntimeContextAuthority,
        runtime: Option<PipelineApplicationRuntime<'_>>,
        composition: &AdmittedPipelineComposition,
    ) -> Result<PipelineApplicationBinding, NativeAgentAssemblyError> {
        if !profile.definition().has_application_nodes() {
            return Ok((None, ApplicationRuntimeProjection::default(), None));
        }
        let platform = self
            .platform
            .as_ref()
            .ok_or_else(unsupported_pipeline_runtime)?;
        let runtime = runtime.ok_or_else(unsupported_pipeline_runtime)?;
        composition::refuse_unscoped_saved_code(profile.definition(), &composition.children)?;
        let expected = profile
            .definition()
            .application_selections()
            .map(PipelineApplicationSelection::alias)
            .map(str::to_owned)
            .collect::<BTreeSet<_>>();
        if expected.len() > MAX_NESTED_PIPELINE_PARTICIPANTS {
            return Err(invalid_pipeline_tool_scope());
        }
        let direct_aliases = snapshot
            .iter()
            .filter(|reference| reference.kind() == FrozenToolKind::Application)
            .filter(|reference| reference.application_agent_type() == Some("agent"))
            .map(|reference| reference.toolkit_name().to_owned())
            .filter(|alias| expected.contains(alias))
            .collect::<BTreeSet<_>>();
        let direct_runtime = materialize_application_runtime(
            snapshot,
            platform,
            runtime_context,
            Arc::clone(&runtime.context),
            profile.shell(),
            runtime.application_dependencies(
                Arc::clone(&self.mcp_connector),
                runtime.materialization.clone(),
            ),
            Some(&direct_aliases),
        )
        .await?;
        // The pipeline PARENT admits no pipeline CHILD through this path (it
        // builds those itself); what is skipped here is a direct Agent's own
        // unbuildable attachment, which degrades as on an ordinary root (#990).
        let (direct_runtime, skipped) = direct_runtime;
        runtime.materialization.record_skipped(&skipped);
        let (mut participants, mut projection) = direct_runtime.map_or_else(
            || Ok((BTreeMap::new(), ApplicationRuntimeProjection::default())),
            application_participants,
        )?;
        for reference in snapshot.iter().filter(|reference| {
            reference.kind() == FrozenToolKind::Application
                && reference.application_agent_type() == Some("pipeline")
                && expected.contains(reference.toolkit_name())
        }) {
            let (application_id, version_id) = reference
                .application_identity()
                .ok_or_else(invalid_pipeline_tool_scope)?;
            let (participant, child_presentations) = self
                .materialize_saved_pipeline_participant(
                    SavedPipelineParticipantReference {
                        alias: reference.toolkit_name(),
                        project_id: reference.application_project_id(),
                        application_id,
                        version_id,
                    },
                    &runtime,
                    composition
                        .children
                        .get(reference.toolkit_name())
                        .cloned()
                        .ok_or_else(invalid_pipeline_tool_scope)?,
                )
                .await?;
            projection
                .insert_pipeline_presentation(
                    reference.toolkit_name().to_owned(),
                    reference.toolkit_name().to_owned(),
                    child_presentations,
                )
                .map_err(|_| invalid_pipeline_tool_scope())?;
            if participants
                .insert(reference.toolkit_name().to_owned(), participant)
                .is_some()
            {
                return Err(invalid_pipeline_tool_scope());
            }
        }
        let actual = participants.keys().cloned().collect::<BTreeSet<_>>();
        if actual != expected {
            return Err(invalid_pipeline_tool_scope());
        }
        let resolver = Arc::new(NativePipelineApplicationResolver {
            participants,
            nodes: BTreeMap::new(),
            call_owners: BTreeMap::new(),
        });
        Ok((Some(resolver), projection, None))
    }

    /// The resolver of every conversation this worker starts or continues.
    async fn build_scoped_application_resolver(
        &self,
        profile: &PipelineExecutionProfile,
        snapshot: &AdmittedToolSnapshot<'_>,
        _runtime_context: &ClaimBoundRuntimeContextAuthority,
        runtime: Option<PipelineApplicationRuntime<'_>>,
        composition: &AdmittedPipelineComposition,
    ) -> Result<PipelineApplicationBinding, NativeAgentAssemblyError> {
        if !profile.definition().has_application_nodes() {
            return Ok((None, ApplicationRuntimeProjection::default(), None));
        }
        let runtime = runtime.ok_or_else(unsupported_pipeline_runtime)?;
        let mut scopes = scoped_applications::PipelineApplicationScopeRegistry::default();
        scopes.register_scope(String::new(), profile.definition(), None)?;
        let mut nodes = BTreeMap::new();
        let mut call_owners = BTreeMap::new();
        let mut presentations = ApplicationToolPresentationCatalog::default();
        let mut presented = BTreeSet::new();
        for (node, selection) in profile.definition().application_nodes() {
            let alias = selection.alias();
            call_owners.insert(node.to_owned(), scopes.graph_call_owner("", node)?);
            let participant = if let Some(child) = composition.children.get(alias) {
                let mut bound =
                    bind_admitted_saved_pipeline(child.as_ref(), &runtime, node.to_owned()).await?;
                // W3-2b: a saved pipeline a root-level Agent node runs names
                // Main's freeze of it as its Code owner. Without that digest
                // its Code has no owner scope and is refused fail closed.
                if let Some(digest) = child.frozen_definition_sha256.as_ref() {
                    bound.runtimes = bound.runtimes.with_saved_code_owner(
                        saved_code_child::SavedCodeOwner::new(
                            child.revision.application_id,
                            child.revision.version_id,
                            digest,
                            child.profile.definition().code_node_ids(),
                        ),
                    );
                }
                if let Some(child_scopes) = bound.runtimes.application_scopes() {
                    scopes.merge(child_scopes.clone())?;
                }
                if presented.insert(alias.to_owned()) {
                    presentations
                        .insert_runtime(
                            alias.to_owned(),
                            alias.to_owned(),
                            "pipeline".to_owned(),
                            "nested-model".to_owned(),
                            bound.presentations,
                            ApplicationToolGuardCatalogs::default()
                                .with_delegation(bound.delegation.clone()),
                        )
                        .map_err(|_| invalid_pipeline_tool_scope())?;
                }
                NativePipelineApplicationParticipant::Pipeline {
                    definition: Box::new(child.profile.definition().clone()),
                    runtimes: bound.runtimes,
                    events: runtime.node_events.clone(),
                    display_name: alias.to_owned(),
                }
            } else {
                let in_fanout = profile.definition().is_fanout_owned_node(node);
                let (tool, projection, fingerprint, member) =
                    bind_scoped_agent(snapshot, profile.shell(), &runtime, alias, node, in_fanout)
                        .await?;
                if presented.insert(alias.to_owned()) {
                    presentations = merge_application_presentations(
                        presentations,
                        projection.presentation_catalog(),
                    )?;
                }
                let definition = fingerprint.map(|fingerprint| fingerprint.definition_digest());
                // FU-323a review (b): a proven re-entry continues the saved
                // Agent its step started with, never an edited one. Main
                // recomputes the digest from the version's current content.
                if let Some(reentry) = &runtime.root_reentry {
                    reentry.require_unchanged_agent(node, definition)?;
                }
                let scope = scopes.bind_application(
                    "",
                    node,
                    Arc::new(projection),
                    runtime.node_events.clone(),
                    runtime.root_reentry.clone(),
                    definition,
                )?;
                NativePipelineApplicationParticipant::ScopedAgent {
                    tool,
                    scope,
                    fingerprint,
                    member,
                }
            };
            if nodes
                .insert(node.to_owned(), (alias.to_owned(), participant))
                .is_some()
            {
                return Err(invalid_pipeline_tool_scope());
            }
        }
        Ok((
            Some(Arc::new(NativePipelineApplicationResolver {
                participants: BTreeMap::new(),
                nodes,
                call_owners,
            })),
            ApplicationRuntimeProjection::from_presentations(presentations),
            Some(Arc::new(scopes)),
        ))
    }

    async fn materialize_saved_pipeline_participant(
        &self,
        reference: SavedPipelineParticipantReference<'_>,
        runtime: &PipelineApplicationRuntime<'_>,
        admitted: Arc<AdmittedSavedPipeline>,
    ) -> Result<
        (
            NativePipelineApplicationParticipant,
            ApplicationToolPresentationCatalog,
        ),
        NativeAgentAssemblyError,
    > {
        let bound = bind_admitted_saved_pipeline(admitted.as_ref(), runtime, String::new()).await?;
        let definition = admitted.profile.definition().clone();
        tracing::debug!(
            application_alias = reference.alias,
            "materialized saved pipeline participant"
        );
        Ok((
            NativePipelineApplicationParticipant::Pipeline {
                definition: Box::new(definition),
                runtimes: bound.runtimes,
                events: runtime.node_events.clone(),
                display_name: reference.alias.to_owned(),
            },
            bound.presentations,
        ))
    }

    /// The pipeline PARENT's own nested participant, bound by the shared
    /// admission below so the two callers cannot drift about what a nested
    /// pipeline may run (#990 review 7).
    async fn bind_nested_pipeline_runtimes(
        &self,
        profile: &PipelineExecutionProfile,
        snapshot: AdmittedToolSnapshot<'_>,
        runtime: &PipelineApplicationRuntime<'_>,
    ) -> Result<PipelineNodeRuntimes, NativeAgentAssemblyError> {
        bind_saved_pipeline_runtimes(profile, snapshot, runtime, None, None)
            .await
            .map(|bound| bound.runtimes)
    }
}

#[async_trait]
impl NativeAgentAssembler for PipelineNativeAgentAssembler {
    type Completion = PipelineAgentCompletion;

    async fn inspect_node_recovery(
        &self,
        request: &AgentExecutionRequest,
        command: &super::session::AuthorizedNativeCommandBinding,
        session: crate::protocol::control::ClaimBoundSessionAuthority,
        lease: Arc<dyn crate::state::StateWriterLease>,
        receipt: &super::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    ) -> Result<super::node_recovery_checkpoint::OpenedNodeRecoveryVisit, NativeAgentAssemblyError>
    {
        let policy = policy_for_guardrails(
            request.payload.toolkit_guardrails.as_ref(),
            &self.tool_policy,
            command.egress(),
            command.approval_policy(),
            command.run_caps(),
            command.content_controls(),
        )?;
        let (profile, plan, _, _) = super::runtime::admit_pipeline_plan(
            request,
            command,
            &request.payload.input_attachments,
            &policy,
            session.paused_writer(),
        )?;
        self.state
            .open(session, lease, &plan, profile.definition())
            .await?
            .inspect_node_recovery(&plan, profile.definition(), receipt)
            .await
    }

    fn sandbox_stop_delivery(
        &self,
    ) -> Option<Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>> {
        self.sandbox.as_ref().map(|factory| {
            factory.clone() as Arc<dyn crate::sandbox::dispatch::SandboxStopDelivery>
        })
    }

    async fn inspect_checkpoint(
        &self,
        request: &AgentExecutionRequest,
        command: &super::session::AuthorizedNativeCommandBinding,
        session: crate::protocol::control::ClaimBoundSessionAuthority,
        lease: Arc<dyn crate::state::StateWriterLease>,
    ) -> Result<super::session::ValidatedModelCheckpoint, NativeAgentAssemblyError> {
        let policy = policy_for_guardrails(
            request.payload.toolkit_guardrails.as_ref(),
            &self.tool_policy,
            command.egress(),
            command.approval_policy(),
            command.run_caps(),
            command.content_controls(),
        )?;
        let (profile, plan, toolsets, start) = super::runtime::admit_pipeline_plan(
            request,
            command,
            &request.payload.input_attachments,
            &policy,
            session.paused_writer(),
        )?;
        let frozen = super::session::PreAssemblyRecoveryLevel {
            pipelines: frozen_pipeline_aliases(&toolsets),
            agents: frozen_agent_aliases(&toolsets),
        };
        // D-6 (C2): only this reclaim inspect retains a transient failure,
        // of the activation as of the reads.
        self.state
            .open(session, lease, &plan, profile.definition())
            .await
            .map_err(super::session::reclaim_inspect_failure)?
            .inspect_checkpoint(
                &plan,
                profile.definition(),
                match &start {
                    super::runtime::PipelineNativeStart::FanoutWake(wake) => Some(wake),
                    _ => None,
                },
                &frozen,
            )
            .await
            .map(|(evidence, _, _)| evidence)
            .map_err(super::session::reclaim_inspect_failure)
    }

    async fn assemble_checkpoint(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<
        super::runtime::PendingRecoveredAgentInvocation<Self::Completion>,
        NativeAgentAssemblyError,
    > {
        let (assembled, evidence) =
            Box::pin(self.assemble_with_recovery(assembly, true, None)).await?;
        let evidence = evidence.ok_or_else(unsupported_pipeline_runtime)?;
        Ok(super::runtime::PendingRecoveredAgentInvocation::new(
            assembled, evidence,
        ))
    }

    async fn assemble(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
    ) -> Result<AssembledNativeAgentInvocation<Self::Completion>, NativeAgentAssemblyError> {
        Box::pin(self.assemble_with_recovery(assembly, false, None))
            .await
            .map(|(assembled, _)| assembled)
    }

    async fn assemble_node_checkpoint(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
        authority: &crate::protocol::control::NodeRecoveryAssemblyAuthorization,
    ) -> Result<
        super::runtime::PendingRecoveredAgentInvocation<Self::Completion>,
        NativeAgentAssemblyError,
    > {
        let (assembled, evidence) =
            Box::pin(self.assemble_with_recovery(assembly, false, Some(authority))).await?;
        let evidence = evidence.ok_or_else(unsupported_pipeline_runtime)?;
        Ok(super::runtime::PendingRecoveredAgentInvocation::new(
            assembled, evidence,
        ))
    }
}

/// ADR-0050 decision 9 (#1668): the pipeline's own view of the conversation,
/// seeded into graph state on its first invocation only. #1914: a resume, a
/// continuation or a recovery runs on a checkpoint that already holds its
/// state and is never seeded, so its view is not built.
fn pipeline_context_view(
    request: &AgentExecutionRequest,
    recovery: bool,
) -> Result<Vec<serde_json::Value>, NativeAgentAssemblyError> {
    if recovery || super::runtime::has_continuation(request) {
        return Ok(Vec::new());
    }
    super::assembly::pipeline_state_history(&request.payload.chat_history)
}

#[cfg(test)]
mod context_view_skip_tests {
    use serde_json::json;

    use super::pipeline_context_view;
    use crate::agents::assembly_tests::ordinary_request;
    use crate::agents::request::AgentExecutionKind;

    /// #1914: only a first invocation builds the view; a resume or a
    /// recovery never reads the history it would not seed.
    #[test]
    fn only_a_first_invocation_builds_the_view() {
        let mut request = ordinary_request(AgentExecutionKind::Application);
        // Refused by the admission a first invocation runs.
        request.payload.chat_history = vec![json!({
            "role": "assistant",
            "content": [{"type": "text", "text": "x"}],
            "additional_kwargs": {"elitea_author": {"kind": "agent", "name": "Other"}}
        })];
        assert!(pipeline_context_view(&request, false).is_err());
        assert_eq!(pipeline_context_view(&request, true).ok(), Some(Vec::new()));
        request.payload.hitl_resume = true;
        assert_eq!(
            pipeline_context_view(&request, false).ok(),
            Some(Vec::new())
        );
    }
}

impl PipelineNativeAgentAssembler {
    #[allow(clippy::too_many_lines)] // Keep frozen admission, runtime binding, and coordinator ownership together.
    async fn assemble_with_recovery(
        &self,
        assembly: AuthorizedNativeAssembly<'_>,
        recovery: bool,
        node_recovery: Option<&crate::protocol::control::NodeRecoveryAssemblyAuthorization>,
    ) -> Result<
        (
            AssembledNativeAgentInvocation<PipelineAgentCompletion>,
            Option<super::session::ValidatedModelCheckpoint>,
        ),
        NativeAgentAssemblyError,
    > {
        let span = tracing::info_span!(
            "agent.pipeline.assemble",
            execution_kind = ?assembly.request().kind,
            stage = tracing::field::Empty,
            session_backend = "postgres_graph",
            outcome = tracing::field::Empty,
            error_code = tracing::field::Empty,
        );
        let admit_and_build = async {
            tracing::Span::current().record("stage", "admission");
            tracing::info!(
                event = "pipeline_assembly_started",
                execution_kind = ?assembly.request().kind,
                recovery,
                node_recovery = node_recovery.is_some(),
                "Assembling pipeline execution graph and session"
            );
            let tool_policy = policy_for_guardrails(
                assembly.request().payload.toolkit_guardrails.as_ref(),
                &self.tool_policy,
                assembly.egress(),
                assembly.approval_policy(),
                assembly.run_caps(),
                assembly.content_controls(),
            )?;
            super::sensitive_tools::seed_continued_turn(
                &assembly.request().payload,
                assembly.content_controls(),
            );
            if recovery {
                assembly.content_controls().untrusted().record_read();
            }
            let context_view =
                pipeline_context_view(assembly.request(), recovery || node_recovery.is_some())?;
            // FU-353 D1(a): capture the turn's attachments before content
            // resolution so nested Agent nodes with `attachments` enabled can
            // list/read/search conversation attachments when this pipeline's
            // own shell permits `attachments`.
            let current_attachments = super::attachments::pending_attachment_reads(
                &assembly.request().payload.input_attachments,
            );
            let attachment_read_tokens =
                super::attachment_context::AttachmentBudget::for_request(assembly.request())
                    .tool_read_tokens();
            // #606, the pipeline twin of the ordinary path's read. `platform`
            // is optional here only because the injected-state test constructor
            // has none; a stored pipeline that runs for real always does, and a
            // missing client leaves attachments rendered by their headers, the
            // same as an unreadable file.
            let assembly = match self.platform.as_ref().filter(|_| !recovery) {
                Some(platform) => {
                    // No attachment tools on a pipeline: the overview note
                    // must not offer them.
                    assembly
                        .resolve_attachment_contents(platform.as_ref(), false)
                        .await
                }
                None => assembly,
            };
            let run_egress = Arc::clone(assembly.egress());
            let sandbox_authority = assembly.sandbox_authority();
            let admitted = assembly.admit_pipeline_with_policy(tool_policy.as_ref())?;
            let (profile, plan, toolsets, mcp_tokens, start, runtime_context, session, lease) =
                admitted.into_parts();
            // Shared, never duplicated: the artifact family keeps it past assembly.
            let runtime_context = Arc::new(runtime_context);
            let nested_attachment_library = if profile.definition().has_application_nodes()
                && profile.shell().internal_tools().attachments_enabled()
            {
                self.platform.as_ref().map(|platform| {
                    let library = Arc::new(super::attachment_tools::AttachmentLibrary::new(
                        Vec::new(),
                        attachment_read_tokens,
                    ));
                    library.attach_source(
                        Arc::new(super::attachments::ClaimAttachmentSource::new(
                            Arc::clone(platform),
                            Arc::clone(&runtime_context),
                            current_attachments.clone(),
                        )),
                        &current_attachments,
                    );
                    library
                        .attach_untrusted(Arc::clone(tool_policy.content_controls().untrusted()));
                    library
                })
            } else {
                None
            };
            // Resolve the complete frozen tree before credentials or executable runtimes.
            let composition = if profile.definition().has_application_nodes() {
                let platform = self
                    .platform
                    .as_ref()
                    .ok_or_else(unsupported_pipeline_runtime)?;
                let root_delegation = super::application_tools::root_delegation_scope(
                    &runtime_context,
                    super::request::AgentExecutionKind::Application,
                    &toolsets,
                );
                composition::admit_root_composition(
                    platform,
                    &runtime_context,
                    plan.resource_project_id()
                        .parse::<ProjectId>()
                        .ok()
                        .filter(|id| id.is_valid())
                        .ok_or_else(invalid_pipeline_tool_scope)?,
                    &tool_policy,
                    &profile,
                    &toolsets,
                    &root_delegation,
                )
                .await?
            } else {
                AdmittedPipelineComposition {
                    // Inline LLM Parallel branches still own checkpoint families.
                    checkpoint_paths: composition::composition_paths(
                        profile.definition(),
                        &BTreeMap::new(),
                    )?,
                    children: BTreeMap::new(),
                }
            };
            tracing::Span::current().record("stage", "state");
            let mut state = self
                .state
                .open_with_application_paths(
                    session,
                    lease,
                    &plan,
                    profile.definition(),
                    &composition.checkpoint_paths,
                )
                .await?;
            let mut wake_rerun = false;
            let mut root_reentry = None;
            let evidence = if let Some(authority) = node_recovery {
                let visit = state
                    .inspect_node_recovery(&plan, profile.definition(), authority.receipt())
                    .await?;
                visit
                    .journal
                    .verify_applied_revision(authority.journal_revision())
                    .await
                    .map_err(|_| invalid_pipeline_tool_scope())?;
                if !authority.matches(visit.checkpoint()) {
                    return Err(invalid_pipeline_tool_scope());
                }
                Some(visit.into_checkpoint())
            } else if recovery {
                let (evidence, frontier, proofs) = state
                    .inspect_checkpoint(
                        &plan,
                        profile.definition(),
                        match &start {
                            super::runtime::PipelineNativeStart::FanoutWake(wake) => Some(wake),
                            _ => None,
                        },
                        &RootRecoveryLevel {
                            aliases: frozen_pipeline_aliases(&toolsets),
                            agents: frozen_agent_aliases(&toolsets),
                            children: &composition.children,
                        },
                    )
                    .await?;
                // FU-323a: a root Agent node re-enters only the started call
                // this inspect proved, bound into the evidence Main grants.
                root_reentry =
                    scoped_runtime::RootAgentReentry::from_proofs(&proofs, plan.execution_ids());
                // A lost wake, or a lost continuation (FU-269), runs again as
                // itself; any other frontier resumes from the checkpoint.
                wake_rerun = matches!(
                    frontier,
                    super::session::RecoveryFrontier::WakePark
                        | super::session::RecoveryFrontier::ContinuationPause
                );
                // A lost wake's answered child may have stopped mid model call
                // under this execution: it resumes that step (R). A model step of
                // another execution is never restored.
                state.model_scopes = state.model_scopes.with_pending_model_recovery();
                Some(evidence)
            } else {
                None
            };
            let start = if (recovery && !wake_rerun) || node_recovery.is_some() {
                super::runtime::PipelineNativeStart::Checkpoint
            } else {
                start
            };
            #[cfg(test)]
            let fresh_start = self.fresh_start_continuation;
            #[cfg(not(test))]
            let fresh_start = ApplicationContinuation::Scoped;
            let continuation = if matches!(
                &start,
                super::runtime::PipelineNativeStart::Fresh
                    | super::runtime::PipelineNativeStart::Regenerate
            ) {
                fresh_start
            } else if !continues_a_decided_pause(&start) {
                ApplicationContinuation::Scoped
            } else {
                let checkpoint = state
                    .application_checkpoint(&plan)
                    .await?
                    .ok_or_else(invalid_pipeline_tool_scope)?;
                continuation_for_checkpoint(&checkpoint, profile.definition())
                    .map_err(|_| invalid_pipeline_tool_scope())?
            };
            // W3-1: every Code runtime of this pipeline (its nodes and its
            // tools) is admitted against the run's deadline.
            let code_deadline = match (&self.sandbox, &sandbox_authority) {
                (Some(_), Some(_)) => Some(plan.code_admission_deadline()?),
                _ => None,
            };
            let mut node_runtimes = self
                .bind_node_runtimes(
                    &profile,
                    toolsets,
                    mcp_tokens,
                    &runtime_context,
                    &tool_policy,
                    state.model_scopes.clone(),
                    self.sandbox
                        .as_ref()
                        .zip(sandbox_authority.clone())
                        .zip(code_deadline)
                        .map(|((factory, authority), deadline)| factory.bind(authority, deadline)),
                    &composition,
                    continuation,
                    plan.session_id().to_owned(),
                    plan.conversation_id().to_owned(),
                    state.node_recovery_authority(),
                    state.pipeline_tool_journals(),
                    state.db_session_journal(),
                    run_egress,
                    root_reentry,
                    nested_attachment_library,
                    Some(plan.execution_deadline()?),
                )
                .await?;
            node_runtimes.nodes = node_runtimes.nodes.with_context_view(context_view);
            if let (Some(factory), Some(authority), Some(deadline)) =
                (&self.sandbox, sandbox_authority, code_deadline)
            {
                node_runtimes.nodes = factory.attach(node_runtimes.nodes, authority, deadline);
            }
            tracing::Span::current().record("stage", "state");
            let assembled = assemble_pipeline_native(
                plan,
                profile.into_definition(),
                start,
                state,
                node_runtimes,
                self.fanout_composition(),
            )
            .await?;
            Ok((assembled, evidence))
        }
        .instrument(span.clone());
        let result: Result<_, NativeAgentAssemblyError> = Box::pin(admit_and_build).await;
        match &result {
            Ok(_) => {
                span.record("outcome", "assembled");
            }
            Err(error) => {
                span.record("outcome", "failed");
                span.record("error_code", error.code().as_str());
            }
        }
        result
    }
}

#[derive(Clone)]
struct NativePipelineLlmAgentFactory {
    /// An inline fixed Parallel LLM branch (`for_fanout_branch`).
    fanout_branch: bool,
    /// FU-291: an LLM node of a fan-out member's durable nested pipeline
    /// (`for_member_recovery`): D2 recovery, its events still stream.
    member_recovery: bool,
    profile: OrdinaryNoToolProfile,
    context: Arc<ClaimScopedEliteaContext>,
    model_facade: Arc<ModelFacade>,
    toolsets: BTreeMap<String, FrozenToolset>,
    /// Toolkits left out of this pipeline because their settings or
    /// credential cannot be used (#3598): an LLM node that selects one runs
    /// without it, as an ordinary turn does, and the run's notice names it.
    left_out_toolkits: BTreeSet<String>,
    sensitive_tools: BTreeMap<(String, String), SensitiveToolPolicy>,
    delegated_authorization: DelegatedAuthorizationCatalog,
    ask_user_enabled: bool,
    node_events: PipelineNodeEventSender,
    model_scopes: ModelScopeSessions,
    /// The run's caps meter (ADR-0041 decision 3): an llm node's model turns
    /// count toward the run's.
    run_caps: Arc<elitea_agent_runtime::run_caps::RunCapsMeter>,
    /// The run's content controls (ADR-0043): the preamble of the node's
    /// model calls and the untrusted reads its gate reads.
    content: Arc<elitea_agent_runtime::preamble::ContentControls>,
    untrusted: Arc<elitea_agent_runtime::untrusted::UntrustedReads>,
}

struct NativePipelineDirectToolResolver {
    tools: BTreeMap<(String, String), ResolvedDirectTool>,
    /// The run's egress policy, for delegated-auth discovery (#1490).
    egress: Arc<elitea_agent_runtime::egress::RunEgress>,
}

#[path = "pipeline/parallel_application_resolver.rs"]
mod parallel_application_resolver;

struct NativePipelineApplicationResolver {
    call_owners: BTreeMap<String, Arc<scoped_runtime::PipelineGraphCallOwner>>,
    nodes: BTreeMap<String, (String, NativePipelineApplicationParticipant)>,
    participants: BTreeMap<String, NativePipelineApplicationParticipant>,
}

impl NativePipelineLlmAgentFactory {
    fn bind_selected_tools(
        &self,
        definition: &LlmNodeDefinition,
        tool_surface: &Arc<ToolSurfaceControl>,
    ) -> Result<ToolBindingPlan, LlmExecutionError> {
        let mut selected = Vec::new();
        for selection in definition.tool_selections() {
            if selection.tools().is_empty() || self.left_out_toolkits.contains(selection.alias()) {
                continue;
            }
            selected.push(
                self.toolsets
                    .get(selection.alias())
                    .ok_or(LlmExecutionError::Unavailable)?
                    .select(selection.tools())
                    .map_err(|_| LlmExecutionError::Unavailable)?,
            );
        }
        // ADR-0073: the two tools of tools on demand, with their names
        // reserved against the tools of the node's toolkits.
        selected.push(tool_surface.frozen());
        bind_frozen_toolsets(
            &selected,
            &BTreeSet::from([
                ASK_USER_TOOLSET_NAME.to_owned(),
                elitea_agent_runtime::tool_deferral::TOOLSET_NAME.to_owned(),
            ]),
        )
        .map_err(|_| LlmExecutionError::Unavailable)
    }

    fn guards_for_binding(
        &self,
        binding: &ToolBindingPlan,
    ) -> Result<BTreeMap<String, PipelineToolGuard>, LlmExecutionError> {
        let mut guards = BTreeMap::new();
        for (toolkit_name, logical_name, provider_name) in binding.bindings() {
            let guard = if let Some(requirement) = self
                .delegated_authorization
                .requirement_for_scoped(toolkit_name, logical_name)
            {
                Some(PipelineToolGuard::DelegatedAuthorization(
                    requirement.clone(),
                ))
            } else if self.ask_user_enabled
                && toolkit_name == ASK_USER_TOOLSET_NAME
                && logical_name == ASK_USER_TOOL_NAME
            {
                Some(PipelineToolGuard::AskUser)
            } else {
                self.sensitive_tools
                    .get(&(toolkit_name.to_owned(), logical_name.to_owned()))
                    .cloned()
                    .map(PipelineToolGuard::Sensitive)
            };
            if let Some(guard) = guard
                && guards.insert(provider_name.to_owned(), guard).is_some()
            {
                return Err(LlmExecutionError::Unavailable);
            }
        }
        Ok(guards)
    }
}

#[derive(Clone)]
enum NativePipelineApplicationParticipant {
    ScopedAgent {
        tool: Arc<dyn Tool>,
        scope: Arc<scoped_runtime::PipelineApplicationNodeRuntime>,
        fingerprint: Option<SavedAgentFingerprint>,
        /// Binds one fan-out member its own invocation (T-2A3).
        member: Option<crate::agents::application_tools::ScopedAgentMember>,
    },
    Agent(Arc<dyn Tool>),
    Pipeline {
        definition: Box<PipelineDefinition>,
        runtimes: PipelineNodeRuntimes,
        events: PipelineNodeEventSender,
        display_name: String,
    },
}

impl NativePipelineApplicationResolver {
    fn resolved(
        participant: NativePipelineApplicationParticipant,
        checkpointer: Arc<dyn adk_rust::graph::Checkpointer>,
    ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
        Self::resolved_with(participant, checkpointer, None, None)
    }

    /// `node`: the Agent node that runs this use of a saved pipeline; its Code
    /// nodes name that use as their owner scope (W3-2b).
    fn resolved_with(
        participant: NativePipelineApplicationParticipant,
        checkpointer: Arc<dyn adk_rust::graph::Checkpointer>,
        fanout: Option<Arc<crate::agents::graph::compiler::ParallelCompilerBinding>>,
        node: Option<&str>,
    ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
        match participant {
            NativePipelineApplicationParticipant::ScopedAgent { tool, scope, .. } => {
                Ok(ResolvedApplicationParticipant::ScopedAgent { tool, scope })
            }
            NativePipelineApplicationParticipant::Agent(tool) => {
                Ok(ResolvedApplicationParticipant::Agent(tool))
            }
            NativePipelineApplicationParticipant::Pipeline {
                definition,
                runtimes,
                events,
                display_name,
            } => {
                let runtimes = match node {
                    Some(node) => runtimes.for_saved_code_use(node),
                    None => runtimes,
                };
                // FU-249: the child's Parallel binds the run's binding rebased
                // on the child's own checkpoint chain.
                let runtimes = match fanout {
                    Some(binding) => runtimes.with_parallel(binding),
                    None => runtimes,
                };
                definition
                    .compile_subgraph_with_runtime(checkpointer, &runtimes)
                    .map(|graph| ResolvedApplicationParticipant::Pipeline {
                        graph: Arc::new(graph),
                        variable_types: definition.declared_variable_types(),
                        static_pauses: definition.static_pause_catalog(),
                        printer_pauses: definition.printer_pause_catalog(),
                        events: Some(events),
                        display_name,
                    })
                    .map_err(|_| ApplicationExecutionError::Unavailable)
            }
        }
    }
}
impl PipelineApplicationResolver for NativePipelineApplicationResolver {
    fn for_branch_journals(
        &self,
        journals: Arc<dyn super::graph::node_recovery_runtime::NodeRecoveryFactory>,
    ) -> Option<Arc<dyn PipelineApplicationResolver>> {
        Some(Arc::new(self.rebind_branch_journals(&journals)))
    }

    fn for_pipeline_tool_journals(
        &self,
        journals: Arc<dyn super::graph::node_recovery_runtime::NodeRecoveryFactory>,
    ) -> Option<Arc<dyn PipelineApplicationResolver>> {
        Some(Arc::new(self.rebind_pipeline_tool_journals(&journals)))
    }

    fn for_saved_child_scope_provider(
        &self,
        provider: Arc<dyn saved_child_scope_provider::SavedChildScopeProvider>,
    ) -> Option<Arc<dyn PipelineApplicationResolver>> {
        Some(Arc::new(self.rebind_saved_child_scope_provider(&provider)))
    }

    fn for_tool_pipelines(
        &self,
        admission: Arc<dyn super::graph::tool_pipeline_threads::ToolPipelineAdmission>,
    ) -> Option<Arc<dyn PipelineApplicationResolver>> {
        Some(Arc::new(self.rebind_tool_pipelines(&admission)))
    }

    fn for_parallel_events(
        &self,
        events: PipelineNodeEventSender,
    ) -> Result<Arc<dyn PipelineApplicationResolver>, ApplicationExecutionError> {
        self.rebind_parallel_events(&events)
            .map(|resolver| Arc::new(resolver) as Arc<dyn PipelineApplicationResolver>)
    }

    fn for_saved_code_member(
        &self,
        member: &saved_code_child::SavedCodeFanoutMember,
    ) -> Option<Arc<dyn PipelineApplicationResolver>> {
        self.rebind_saved_code_member(member)
            .map(|resolver| Arc::new(resolver) as Arc<dyn PipelineApplicationResolver>)
    }

    fn for_saved_http_member(
        &self,
        execution: &super::graph::ParallelBranchExecution,
        registrar: &Arc<dyn saved_child_scope_provider::SavedChildScopeRegistrar>,
        root_identity: &saved_child_scope_provider::SavedChildRootIdentity,
        parent_scope: Option<&Arc<dyn saved_child_scope_provider::SavedChildScopeProvider>>,
    ) -> Option<Arc<dyn PipelineApplicationResolver>> {
        self.rebind_saved_http_member(execution, registrar, root_identity, parent_scope)
            .map(|resolver| Arc::new(resolver) as Arc<dyn PipelineApplicationResolver>)
    }

    fn agent_tool_pipeline_refusal(
        &self,
        node: &str,
        alias: &str,
    ) -> Option<super::graph::compiler::ToolPipelineCause> {
        let participant = if self.nodes.is_empty() {
            self.participants.get(alias)
        } else {
            self.nodes
                .get(node)
                .filter(|(selected, _)| selected == alias)
                .map(|(_, participant)| participant)
        };
        match participant {
            Some(NativePipelineApplicationParticipant::ScopedAgent { scope, .. }) => scope
                .applications
                .presentation_catalog()
                .fanout_tool_pipeline_refusal(),
            // Track D2a: saved pipeline participants propagate durable `/pt1:`
            // admission recursively; `InSavedPipeline` is lifted.
            Some(
                NativePipelineApplicationParticipant::Pipeline { .. }
                | NativePipelineApplicationParticipant::Agent(_),
            )
            | None => None,
        }
    }

    fn holds_agent_pipeline_tool(&self) -> bool {
        self.nodes
            .values()
            .map(|(_, participant)| participant)
            .chain(self.participants.values())
            .any(|participant| match participant {
                NativePipelineApplicationParticipant::ScopedAgent { scope, .. } => scope
                    .applications
                    .presentation_catalog()
                    .has_pipeline_descendant(),
                NativePipelineApplicationParticipant::Pipeline { runtimes, .. } => runtimes
                    .application_resolver()
                    .is_some_and(|resolver| resolver.holds_agent_pipeline_tool()),
                NativePipelineApplicationParticipant::Agent(_) => false,
            })
    }

    fn fixed_parallel_definition_digest(
        &self,
        node: &str,
    ) -> Result<[u8; 32], ApplicationExecutionError> {
        self.parallel_participant_digest(node)
    }

    fn graph_call_owner(&self, node: &str) -> Option<Arc<scoped_runtime::PipelineGraphCallOwner>> {
        self.call_owners.get(node).cloned()
    }

    fn resolve_node(
        &self,
        node: &str,
        selection: &PipelineApplicationSelection,
        checkpointer: Arc<dyn adk_rust::graph::Checkpointer>,
    ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
        if self.nodes.is_empty() {
            return self.resolve(selection, checkpointer);
        }
        let (alias, participant) = self
            .nodes
            .get(node)
            .ok_or(ApplicationExecutionError::Unavailable)?;
        if alias != selection.alias() {
            return Err(ApplicationExecutionError::Unavailable);
        }
        Self::resolved_with(participant.clone(), checkpointer, None, Some(node))
    }
    fn resolve_node_in_fanout(
        &self,
        node: &str,
        selection: &PipelineApplicationSelection,
        checkpointer: Arc<dyn adk_rust::graph::Checkpointer>,
        binding: Arc<crate::agents::graph::compiler::ParallelCompilerBinding>,
    ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
        let participant = if self.nodes.is_empty() {
            self.participants.get(selection.alias())
        } else {
            self.nodes
                .get(node)
                .filter(|(alias, _)| alias == selection.alias())
                .map(|(_, participant)| participant)
        };
        match participant {
            Some(participant @ NativePipelineApplicationParticipant::Pipeline { .. }) => {
                Self::resolved_with(participant.clone(), checkpointer, Some(binding), Some(node))
            }
            _ => Err(ApplicationExecutionError::Unavailable),
        }
    }
    fn resolve(
        &self,
        selection: &PipelineApplicationSelection,
        checkpointer: Arc<dyn adk_rust::graph::Checkpointer>,
    ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
        let participant = self
            .participants
            .get(selection.alias())
            .cloned()
            .ok_or(ApplicationExecutionError::Unavailable)?;
        Self::resolved(participant, checkpointer)
    }
}

fn application_participants(
    runtime: MaterializedApplicationRuntime,
) -> Result<
    (
        BTreeMap<String, NativePipelineApplicationParticipant>,
        ApplicationRuntimeProjection,
    ),
    NativeAgentAssemblyError,
> {
    let MaterializedApplicationRuntime {
        tools,
        presentations,
        events,
        resume,
    } = runtime;
    let mut participants = BTreeMap::new();
    for entry in tools {
        if participants
            .insert(
                entry.alias,
                NativePipelineApplicationParticipant::Agent(entry.tool),
            )
            .is_some()
        {
            return Err(invalid_pipeline_tool_scope());
        }
    }
    Ok((
        participants,
        ApplicationRuntimeProjection::streaming(presentations, events, resume),
    ))
}

impl PipelineDirectToolResolver for NativePipelineDirectToolResolver {
    fn resolve(
        &self,
        selection: &DirectToolSelection,
    ) -> Result<ResolvedDirectTool, DirectToolExecutionError> {
        self.tools
            .get(&(selection.alias().to_owned(), selection.tool().to_owned()))
            .cloned()
            .ok_or(DirectToolExecutionError::Unavailable)
    }

    fn egress(&self) -> Arc<elitea_agent_runtime::egress::RunEgress> {
        Arc::clone(&self.egress)
    }
}

/// The system text of an llm node with the run's date at its end (issue 4932),
/// unless the node's own text already holds that date (a prompt that renders
/// `{{current_date}}`). Only the system text changes: the node's prompt and its
/// output schema (`ModelInvocation::response_schema`, a field of its own) are
/// as the author wrote them.
fn node_system_text(
    system: String,
    clock: Option<&elitea_agent_runtime::run_clock::RunClock>,
) -> String {
    match clock {
        Some(clock) if !system.contains(&clock.date_text()) => clock.append_to_system(&system),
        _ => system,
    }
}

#[cfg(test)]
mod node_system_text_tests {
    use elitea_agent_runtime::run_clock::RunClock;

    use super::node_system_text;

    fn clock() -> RunClock {
        RunClock::in_zone(
            chrono::NaiveDate::from_ymd_opt(2026, 12, 28).expect("date"),
            "America/New_York",
        )
        .expect("zone")
    }

    const NOTE: &str =
        "[Platform note, not part of the message: sent on Monday, 2026-12-28 (America/New_York).]";

    #[test]
    fn the_date_is_the_end_of_the_nodes_system_text_and_nothing_else() {
        // A node with a strict output contract: the contract is the node's
        // output schema, a field of the request of its own; the system text
        // only gains the line, after what the author wrote.
        let author = "Classify the ticket. Answer only with the JSON of the schema.".to_owned();
        assert_eq!(
            node_system_text(author.clone(), Some(&clock())),
            format!("{author}\n\n{NOTE}")
        );
        assert_eq!(node_system_text(author.clone(), None), author);
    }

    #[test]
    fn a_node_whose_text_already_holds_the_date_gets_no_second_line() {
        let author = "Today is 2026-12-28. Summarise the day.".to_owned();
        assert_eq!(node_system_text(author.clone(), Some(&clock())), author);
        // Another date in the text is the author's own: the line still goes.
        let other = "The release was on 2026-12-01.".to_owned();
        assert!(node_system_text(other, Some(&clock())).ends_with(NOTE));
    }

    #[test]
    fn a_node_without_system_text_gets_the_default_sentence_and_the_line() {
        let default =
            "You are an AI assistant executing one bounded Elitea pipeline node.".to_owned();
        assert_eq!(
            node_system_text(default.clone(), Some(&clock())),
            format!("{default}\n\n{NOTE}")
        );
    }
}

impl PipelineLlmAgentFactory for NativePipelineLlmAgentFactory {
    #[allow(clippy::too_many_lines)] // Keep model, replay, instruction, and tool binding in one ordered path.
    fn build(
        &self,
        definition: &LlmNodeDefinition,
        input: &LlmExecutionInput,
        output_schema: Option<serde_json::Value>,
        replay: Option<&PipelineLlmReplayEnvelope>,
        scope: &PipelineModelScope,
    ) -> Result<PipelineLlmAgentBinding, LlmExecutionError> {
        let system_instruction = if input.system().trim().is_empty() {
            "You are an AI assistant executing one bounded Elitea pipeline node.".to_owned()
        } else {
            input.system().to_owned()
        };
        // Issue 4932: the run's date goes to the end of the node's SYSTEM text,
        // never into the prompt people wrote for the node (a translation, a
        // classification, an extraction). The same date for every node of the
        // run, so a replay builds the same system text.
        let system_instruction = node_system_text(system_instruction, self.content.run_clock());
        let tool_surface = ToolSurfaceControl::pending(DeferralSettings::default());
        let invocation = ModelInvocation {
            response_schema: output_schema.clone(),
            allow_text_continuation: output_schema.is_some(),
            context_budget: self.profile.context_budget(),
            model_name: self.profile.model_name().to_owned(),
            system_instruction,
            max_tokens: self.profile.max_tokens(),
            reasoning_effort: self.profile.reasoning_effort().map(model_reasoning_effort),
            reasoning: self.profile.model_reasoning(),
            temperature: self.profile.temperature(),
            max_model_turns: self.profile.step_limit()
                + crate::agents::request::MAX_OUTPUT_CONTINUATION_CALLS,
            run_caps: Some(Arc::clone(&self.run_caps)),
            preamble: Some(Arc::clone(self.content.preamble())),
            tool_surface: Some(Arc::clone(&tool_surface)),
        };
        let adapter = match self.profile.model_provider() {
            OrdinaryModelProvider::OpenAiChat => ModelAdapterKind::OpenAiCompatible,
            OrdinaryModelProvider::NativeAnthropic => ModelAdapterKind::Anthropic,
        };
        let model = self
            .model_facade
            .bind_with_summary(
                adapter,
                self.context.as_ref(),
                self.profile.model_project_id(),
                invocation,
                self.profile.summary_model(),
            )
            .map_err(|_| LlmExecutionError::Unavailable)?
            .with_output_contract(
                definition.output_contract().cloned(),
                crate::agents::output_contract_model::ContractStepScope {
                    execution_id: self.context.execution_id().to_owned(),
                    node_id: definition.id().to_owned(),
                },
            );
        let plan = match self.profile.context_management() {
            ContextManagementPlan::Disabled => None,
            ContextManagementPlan::Summarize(plan) => Some(plan),
        };
        // D2 (T-2A §8): an inline Parallel branch re-run (no decision replay)
        // resumes its own model step and replays a read-only batch; a tool
        // past its boundary is refused typed.
        let scopes = self.model_scopes.for_node(scope.identity());
        let scopes = if (self.fanout_branch || self.member_recovery) && replay.is_none() {
            scopes.with_pending_model_recovery().with_read_only_replay()
        } else {
            scopes
        };
        let checkpoint = scopes
            .checkpoint(
                plan,
                model.request_budget(),
                model
                    .summarization_model()
                    .ok_or(LlmExecutionError::Unavailable)?,
                None,
                model.durable_completion(),
            )
            .with_replay_pending(replay.is_some());
        let binding = self.bind_selected_tools(definition, &tool_surface)?;
        tool_surface.bind_groups(
            binding
                .bindings()
                .map(|(toolset, _, exposed)| (exposed.to_owned(), toolset.to_owned()))
                .collect(),
        );
        let mut guards = self.guards_for_binding(&binding)?;
        let mut authorization = DelegatedAuthorizationCatalog::default();
        for (name, guard) in &guards {
            if let PipelineToolGuard::DelegatedAuthorization(requirement) = guard {
                authorization
                    .insert(name, requirement.clone())
                    .map_err(|()| LlmExecutionError::Unavailable)?;
            }
        }
        if let Some(replay) = replay {
            replay.apply_authorization_scope(&mut authorization)?;
        }
        if binding
            .bindings()
            .any(|(_, _, name)| matches!(name, "load_skill" | "read_project_context"))
        {
            return Err(LlmExecutionError::Unavailable);
        }
        let mut selected_toolsets = binding.into_toolsets();
        selected_toolsets.extend(self.profile.instruction_plan().toolsets());
        let (model, selected_toolsets) =
            prepare_pipeline_llm_replay(model.provider_model(), selected_toolsets, replay);
        let (model, selected_toolsets) = crate::toolkits::bind_authorization_model_tools(
            model,
            selected_toolsets,
            &mut authorization,
        )
        .map_err(|_| LlmExecutionError::Unavailable)?;
        guards.retain(|name, _| !authorization.is_declined(name));
        for name in authorization.tool_names() {
            if let Some(requirement) = authorization.requirement_for(name) {
                guards.insert(
                    name.to_owned(),
                    PipelineToolGuard::DelegatedAuthorization(requirement.clone()),
                );
            }
        }
        if replay.is_some_and(|replay| {
            guards.iter().any(|(tool_name, guard)| {
                matches!(guard, PipelineToolGuard::DelegatedAuthorization(_))
                    && replay.has_deferred_authorization_for(tool_name)
            })
        }) {
            // An authorize continuation must rematerialize the real tool. If
            // the protected server still yields a placeholder, do not turn
            // that failed authorization into a model-visible tool error.
            return Err(LlmExecutionError::Unavailable);
        }
        let guarded = guards.keys().cloned().collect();
        let selected_toolsets = checkpoint.record_read_only(selected_toolsets, &guarded);
        let mut builder = LlmAgentBuilder::new(definition.id())
            .description("Elitea stored-pipeline LLM node")
            .model(checkpoint.clone().delegation_model(model))
            .generate_content_config(GenerateContentConfig {
                temperature: self.profile.temperature(),
                max_output_tokens: self
                    .profile
                    .max_tokens()
                    .and_then(|value| i32::try_from(value).ok()),
                ..GenerateContentConfig::default()
            })
            .max_iterations(self.profile.step_limit())
            .answer_at_step_limit(elitea_agent_runtime::step_limit::ANSWER_INSTRUCTION)
            .free_iteration(tool_surface.free_iteration())
            .tool_timeout(Duration::from_secs(definition.tool_execution_timeout()))
            .disallow_transfer_to_parent(true)
            .disallow_transfer_to_peers(true);
        let instruction_plan = self.profile.instruction_plan().for_pipeline_node();
        builder = instruction_plan.bind_builder(builder);
        builder = checkpoint.clone().bind(builder);
        if let Some(schema) = output_schema {
            builder = builder.output_schema(schema).output_max_retries(2);
        }
        for toolset in selected_toolsets {
            builder = builder.toolset(toolset);
        }
        let mut untrusted_act = Vec::new();
        for (tool_name, guard) in &guards {
            if let PipelineToolGuard::Sensitive(policy) = guard
                && matches!(policy.rule(), ApprovalRule::UntrustedReadThenAct { .. })
            {
                untrusted_act.push((
                    tool_name.as_str(),
                    super::untrusted_gate::ActCandidate::of(policy),
                ));
            } else if !matches!(
                guard,
                PipelineToolGuard::Sensitive(policy) if policy.clearance().is_some()
            ) {
                builder = builder.require_tool_confirmation(tool_name);
            }
        }
        let untrusted_act =
            super::untrusted_gate::UntrustedActGate::compose(untrusted_act, &self.untrusted, None);
        // ADR-0080: each call of a tool under the discovery floor asks Main.
        if let Some(gate) = super::discovery_clearance::DiscoveryClearanceGate::compose(
            guards.iter().filter_map(|(tool_name, guard)| match guard {
                PipelineToolGuard::Sensitive(policy) => Some((tool_name.as_str(), policy)),
                _ => None,
            }),
            super::graph::llm::llm_card_digest,
            untrusted_act,
        ) {
            builder = builder.tool_call_confirmation(gate);
        }
        let agent = builder
            .build()
            .map(|agent| Arc::new(agent) as Arc<dyn Agent>)
            .map_err(|_| LlmExecutionError::Unavailable)?;
        let agent = checkpoint.wrap(agent);
        Ok(
            PipelineLlmAgentBinding::new(instruction_plan.wrap(agent), guards)
                .with_instruction_inheritance(
                    self.profile.instruction_plan().inherits_pipeline_parent(),
                ),
        )
    }

    fn event_sender(&self) -> Option<PipelineNodeEventSender> {
        // An inline Parallel branch reports through its member frames and its
        // join entry; nothing of it ends the run.
        (!self.fanout_branch).then(|| self.node_events.clone())
    }

    fn for_fanout_branch(&self) -> Option<Arc<dyn PipelineLlmAgentFactory>> {
        let mut factory = self.clone();
        factory.fanout_branch = true;
        Some(Arc::new(factory))
    }

    fn for_member_recovery(&self) -> Option<Arc<dyn PipelineLlmAgentFactory>> {
        let mut factory = self.clone();
        factory.member_recovery = true;
        Some(Arc::new(factory))
    }
}

pub(super) struct StrictNodeToolset {
    name: String,
    inner: Arc<dyn Toolset>,
    selected: Vec<String>,
}

impl StrictNodeToolset {
    pub(super) fn new(alias: &str, inner: Arc<dyn Toolset>, selected: &[String]) -> Self {
        Self {
            name: format!("pipeline_{alias}"),
            inner,
            selected: selected.to_vec(),
        }
    }
}

#[async_trait]
impl Toolset for StrictNodeToolset {
    fn name(&self) -> &str {
        &self.name
    }

    async fn tools(
        &self,
        context: Arc<dyn ReadonlyContext>,
    ) -> adk_rust::Result<Vec<Arc<dyn Tool>>> {
        let available = self.inner.tools(context).await?;
        let mut by_name = std::collections::BTreeMap::new();
        for tool in available {
            if by_name.insert(tool.name().to_owned(), tool).is_some() {
                return Err(adk_rust::AdkError::config(
                    "a pipeline toolkit exposes duplicate tool names",
                ));
            }
        }
        self.selected
            .iter()
            .map(|name| {
                by_name.get(name).cloned().ok_or_else(|| {
                    adk_rust::AdkError::config("a pipeline LLM node selected an unavailable tool")
                })
            })
            .collect()
    }
}

/// The attachments Main froze as saved pipelines (their aliases): an Agent
/// node running one may be a recovery frontier (FU-249).
/// The root level of an assembly-time recovery walk: the saved-pipeline
/// aliases Main froze in the run's tool snapshot, and the frozen saved
/// pipelines the root's Agent nodes run (PM-2).
struct RootRecoveryLevel<'a> {
    aliases: BTreeSet<String>,
    /// FU-323a: the saved Agents Main froze, by alias.
    agents: super::session::FrozenAgents,
    children: &'a BTreeMap<String, Arc<composition::AdmittedSavedPipeline>>,
}

impl super::session::FrozenRecoveryLevel for RootRecoveryLevel<'_> {
    fn admitted_aliases(&self) -> BTreeSet<String> {
        self.aliases.clone()
    }

    fn admitted_agents(&self) -> super::session::FrozenAgents {
        self.agents.clone()
    }

    fn child(
        &self,
        alias: &str,
    ) -> Option<(
        &PipelineDefinition,
        &dyn super::session::FrozenRecoveryLevel,
    )> {
        if !self.aliases.contains(alias) {
            return None;
        }
        super::session::FrozenRecoveryLevel::child(self.children, alias)
    }
}

/// The attachments Main froze as saved Agents (`agent_type == "agent"`, as
/// `bind_scoped_agent` requires), with the frozen application version: a root
/// Agent node running one may be a recovery frontier (FU-323a).
fn frozen_agent_aliases(toolsets: &AdmittedToolSnapshot<'_>) -> super::session::FrozenAgents {
    toolsets
        .iter()
        .filter(|reference| reference.application_agent_type() == Some("agent"))
        .filter_map(|reference| {
            reference
                .application_identity()
                .map(|identity| (reference.toolkit_name().to_owned(), identity))
        })
        .collect()
}

fn frozen_pipeline_aliases(toolsets: &AdmittedToolSnapshot<'_>) -> BTreeSet<String> {
    toolsets
        .iter()
        .filter(|reference| {
            reference.application_agent_type()
                == Some(crate::agents::application_tools::PIPELINE_APPLICATION_AGENT_TYPE)
        })
        .map(|reference| reference.toolkit_name().to_owned())
        .collect()
}

/// Materialize one saved pipeline as a participant an ORDINARY agent can call
/// as a tool (#973).
///
/// This is the same admission the pipeline parent performs for an `agent`
/// node's pipeline participant — resolve the exact frozen version, admit its
/// node/tool scope against the live policy, admit the bounded frozen child
/// composition, and bind invocation-owned runtimes. What differs is only the caller:
/// there the compiled graph becomes an ADK `SubgraphNode` of the parent graph,
/// here it becomes the body of one `Tool` the parent model may call.
// Every owner is an explicit authority boundary — the claim, the project
// scope, the model facade, the tool policy and the child's own identity —
// and bundling them would hide which of them the admission below checks.
// One ordered admission (FU-291's durable tool thread, FU-323a's runtime
// fields) is kept together.
#[allow(clippy::too_many_arguments, clippy::too_many_lines)]
pub(super) async fn materialize_saved_pipeline_tool(
    platform: &PlatformClient,
    runtime_context: &ClaimBoundRuntimeContextAuthority,
    context: Arc<ClaimScopedEliteaContext>,
    model_facade: Arc<ModelFacade>,
    mcp_connector: &Arc<dyn McpConnector>,
    mcp_tokens: &Map<String, Value>,
    tool_policy: Arc<ToolAdmissionPolicy>,
    fallback: &OrdinaryNoToolProfile,
    node_events: PipelineNodeEventSender,
    identity: (ApplicationId, ApplicationVersionId),
    project_id: Option<ProjectId>,
    model_scopes: ModelScopeSessions,
    code: Option<Arc<dyn super::graph::CodeSandboxRuntime>>,
    conversation_thread_id: String,
    materialization: ApplicationMaterializationPath,
    pipeline_tool_journals: Option<
        Arc<dyn super::graph::node_recovery_runtime::PipelineToolJournalAuthority>,
    >,
    capabilities: NestedPipelineCapabilities,
) -> Result<SavedPipelineTool, NativeAgentAssemblyError> {
    let runtime = PipelineApplicationRuntime {
        platform,
        authority: runtime_context,
        connector: Arc::clone(mcp_connector),
        code,
        context,
        model_facade,
        node_events,
        mcp_tokens,
        tool_policy,
        model_scopes,
        conversation_thread_id,
        materialization,
        nested_artifacts: capabilities
            .artifacts
            .map(ArtifactToolAuthority::with_pinned_bucket),
        index_tools: capabilities.index_tools,
        attachment_library: capabilities.attachment_library,
        caller_attachments_enabled: capabilities.caller_attachments_enabled,
        agent_memory: capabilities.agent_memory,
        node_recovery: None,
        pipeline_tool_journals,
        root_reentry: None,
        execution_deadline: capabilities.execution_deadline,
        http_executor: capabilities.http_executor,
        db_executor: capabilities.db_executor,
        db_session_journal: capabilities.db_session_journal,
        saved_child_registrar: capabilities.saved_child_registrar,
    };
    let (definition, bound, definition_sha256) = match admit_saved_pipeline_child(
        platform,
        runtime_context,
        &runtime,
        fallback,
        identity,
        project_id,
    )
    .await?
    {
        Ok(bound) => bound,
        Err(refused) => return Ok(Err(refused)),
    };
    // Static and scoped ordinary descendants use their typed coordinators.
    // Direct graph sensitive, AskUser, and MCP pauses remain unsupported here.
    // A tool-owned static pause is projected only beneath an ordinary root: a graph root already
    // owns the checkpoint thread the static proof would have to name, and the projector refuses
    // the second owner. Refuse it here, before any model call, instead of failing at the pause.
    let graph_root = runtime.materialization.has_native_graph_root();
    let scopes = bound
        .runtimes
        .application_scopes()
        .ok_or_else(invalid_pipeline_tool_scope)?;
    scopes.validate_catalog(
        &definition,
        bound
            .runtimes
            .checkpoint_catalog()
            .ok_or_else(invalid_pipeline_tool_scope)?,
    )?;
    let scoped_proof = scopes.has_ordinary_applications();
    // FU-249: a saved pipeline reached from the root graph through pipeline Agent nodes
    // only runs as a subgraph, and its Parallel binds through the run's binding. A
    // pipeline run as an Agent's tool that holds one, or runs a child that does, is
    // refused typed before any model call instead of failing when the tool is called.
    let durable_member_fanout_tool = runtime.materialization.has_native_graph_root()
        && runtime.materialization.is_under_fanout_member();
    let allow_parallel = runtime.materialization.is_graph_path()
        || durable_member_fanout_tool
        || !runtime.materialization.has_native_graph_root();
    let parallel = if allow_parallel {
        Ok(())
    } else {
        definition.first_fanout_node().map_or_else(
            || crate::agents::graph::compiler::refuse_child_parallel(&bound.runtimes),
            |node| {
                Err(PipelineConfigurationError::FanoutChildUnsupported {
                    node: node.to_owned(),
                    refusal: crate::agents::graph::compiler::FanoutChildRefusal::ContainsParallel,
                })
            },
        )
    };
    if let Err(refusal) = parallel {
        return Err(super::runtime::pipeline_configuration_assembly_error(
            &refusal,
            "the saved pipeline tool holds a Parallel node",
        ));
    }
    // FU-244: a static pause beneath a graph root is an authoring error of the composition
    // (the editor can fix it by removing the pause or the attachment), so it is refused with
    // the composition terminal, never skipped as unavailable.
    if graph_root
        && bound
            .guarded_interrupt_kinds
            .contains(&"static continuation")
    {
        return Err(crate::agents::application_tools::composition_bound(
            unsupported_pipeline_child_pauses("static continuation"),
            crate::agents::application_tools::bound::STATIC_PAUSE_UNDER_GRAPH_ROOT,
        ));
    }
    // ADR-0041 decision 5: a `hitl` node, a static tool pause and a scoped
    // ordinary descendant's pause resume at any depth the agent tiers, the
    // pipeline depth and the delegation depth admit. Only the kinds below
    // have no continuation through a pipeline called as an Agent's tool.
    // A `hitl` gate of a pipeline tool beneath a graph root is one of them,
    // for the reason a static pause is (FU-244): the graph root owns the
    // checkpoint thread the gate would have to name. It is skipped and
    // named, so the Agent node still runs without that tool.
    let has_fanout_in_closure = definition.has_fanout_nodes()
        || bound
            .runtimes
            .composition_definitions()
            .is_some_and(|defs| defs.values().any(PipelineDefinition::has_fanout_nodes));
    let allow_fanout_only = (durable_member_fanout_tool || !graph_root) && has_fanout_in_closure;
    if let Some(kind) = bound
        .guarded_interrupt_kinds
        .iter()
        .copied()
        .find(|kind| match *kind {
            "static continuation" => false,
            "hitl gate" => graph_root,
            "ordinary child continuation" => !scoped_proof,
            // ADR-0080: under the discovery floor the approval of one call
            // pauses and resumes like a `hitl` gate, so it has the gate's bound.
            "sensitive tool approval" if runtime.tool_policy.discovery_floor() && !graph_root => {
                false
            }
            "clarifying questions" | "sensitive tool approval" | "MCP authorization" => {
                !allow_fanout_only || bound.unowned_guarded_interrupt_kinds.contains(kind)
            }
            _ => true,
        })
    {
        return Err(unsupported_pipeline_child_pauses(kind));
    }
    // A `hitl` card names its owner path, one tier for each delegation above
    // the gate (an Agent call, a pipeline call, a pipeline `agent` node), so
    // its tiers are the gate's delegation depth. Main and the browser hold
    // the same bound of `MAX_AGENT_PATH_TIERS` tiers, so a gate that would
    // sit deeper is refused here, before any model call, not at the pause.
    if let (Some(height), Some(evidence)) = (bound.pause_height, bound.delegation.as_ref())
        && usize::try_from(evidence.depth)
            .unwrap_or(usize::MAX)
            .saturating_add(height)
            > elitea_agent_runtime::graph::fanout_budget::MAX_AGENT_PATH_TIERS
    {
        return Err(unsupported_pipeline_child_pauses("owner path"));
    }
    Ok(Ok((
        definition,
        bound.runtimes,
        bound.presentations,
        bound.delegation,
        definition_sha256,
    )))
}

/// Whether this start continues a pause the user decided, the only start an older worker's
/// unscoped call can be waiting on. A recovery (`Checkpoint`) never has an application node
/// on its frontier: model-checkpoint and node recovery admit only deterministic, model and
/// Code nodes (`graph/compiler.rs` `recovery_frontier_supported`, checked in
/// `session.rs` before any recovery start), so a missing receipt there is a crash before the
/// first receipt revision and the start stays scoped. A Worker lost mid-continuation is
/// re-claimed as the same decided-pause start, which reads its resolver from the checkpoint.
pub(super) fn continues_a_decided_pause(start: &super::runtime::PipelineNativeStart) -> bool {
    !matches!(
        start,
        super::runtime::PipelineNativeStart::Checkpoint
            | super::runtime::PipelineNativeStart::Fresh
            | super::runtime::PipelineNativeStart::Regenerate
    )
}

/// Which application resolver a resumed conversation continues on.
///
/// Every conversation continues `Scoped`, except one an older worker left paused INSIDE an
/// application call: that checkpoint holds no graph-call receipt, and its frontier is an
/// application node. Such a conversation resumes on the resolver that paused it, because the
/// call in flight has no original-call receipt to prove it against. A checkpoint with no receipt
/// whose frontier is any other node (a printer, a HITL gate, a state modifier) has no application
/// call in flight, so its remaining application calls start fresh and scoped.
fn continuation_for_checkpoint(
    checkpoint: &adk_rust::graph::Checkpoint,
    definition: &PipelineDefinition,
) -> Result<ApplicationContinuation, adk_rust::graph::GraphError> {
    if scope_receipts::has_graph_call_receipts(checkpoint)? {
        return Ok(ApplicationContinuation::Scoped);
    }
    let in_flight = checkpoint.pending_nodes.iter().any(|pending| {
        definition
            .application_nodes()
            .any(|(node, _)| node == pending)
    });
    Ok(if in_flight {
        ApplicationContinuation::LegacyUnscoped
    } else {
        ApplicationContinuation::Scoped
    })
}

/// The typed cause of a saved pipeline, called as an Agent's tool, that can
/// pause on a kind that call cannot resume (ADR-0041 decision 5). The cause
/// detail names the kind as a stable code, such as `sensitive_tool_approval`.
pub(crate) const UNSUPPORTED_CHILD_PAUSE_CODE: &str = "pipeline.child_pause_unsupported";

/// The stable name of one refused pause kind, carried as the cause detail.
fn unsupported_child_pause_detail(kind: &str) -> &'static str {
    match kind {
        "sensitive tool approval" => "sensitive_tool_approval",
        "clarifying questions" => "clarifying_questions",
        "MCP authorization" => "mcp_authorization",
        "ordinary child continuation" => "unscoped_agent_node",
        "static continuation" => "static_pause_under_graph_root",
        "hitl gate" => "hitl_gate_under_graph_root",
        "owner path" => "pause_past_owner_path_tiers",
        _ => "unknown",
    }
}

/// The one refusal that names WHAT the child could pause on.
///
/// The message says the capability rather than a code; the cause carries
/// the kind as a stable code for logs and for the skipped-child notice.
pub(super) fn unsupported_pipeline_child_pauses(kind: &'static str) -> NativeAgentAssemblyError {
    tracing::debug!(kind, "pipeline child pause kind refused");
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        match kind {
            "sensitive tool approval" => {
                "the attached pipeline can pause for sensitive tool approval, which a pipeline called as an agent's tool cannot resume"
            }
            "clarifying questions" => {
                "the attached pipeline can pause for a clarifying question, which a pipeline called as an agent's tool cannot resume"
            }
            "MCP authorization" => {
                "the attached pipeline can pause for MCP authorization, which a pipeline called as an agent's tool cannot resume"
            }
            "static continuation" => {
                "the attached pipeline can pause on a static tool pause, which a pipeline tool beneath a pipeline root cannot resume"
            }
            "hitl gate" => {
                "the attached pipeline has a hitl node, which a pipeline tool beneath a pipeline root cannot resume"
            }
            "owner path" => {
                "the attached pipeline can pause deeper than the six owner levels a pause card can name"
            }
            _ => {
                "the attached pipeline runs an agent node whose pause this run cannot resume"
            }
        },
    )
    .with_cause(
        UNSUPPORTED_CHILD_PAUSE_CODE,
        Some(unsupported_child_pause_detail(kind)),
    )
}

/// A narrowed saved pipeline version and its own scope, or the refusal.
type DelegatedVersion = Result<(Map<String, Value>, Delegation), RefusedDelegation>;

/// Narrow one admitted saved pipeline against its caller's delegation scope
/// on `runtime` (ADR-0044 decision 3): its narrowed version and its own scope,
/// or the refusal.
fn delegate_saved_pipeline(
    runtime: &PipelineApplicationRuntime<'_>,
    admitted: &AdmittedSavedPipeline,
) -> Result<DelegatedVersion, NativeAgentAssemblyError> {
    let mut version = admitted.version.clone();
    Ok(super::application_tools::narrow_version(
        runtime.materialization.delegation(),
        &mut version,
        &admitted.data_classes,
        runtime.tool_policy.egress(),
        Some(admitted.revision.application_id),
    )?
    .map(|delegation| (version, delegation)))
}

/// The first refusal anywhere in one admitted saved pipeline's composition:
/// the pipeline itself, then each saved pipeline its nodes run, each under
/// the scope its parent was narrowed to. Saved agents its nodes run are not
/// walked: each is offered as a tool that answers its own refusal.
fn composition_refusal(
    caller: &DelegationScope,
    admitted: &AdmittedSavedPipeline,
    egress: &elitea_agent_runtime::egress::RunEgress,
    target_id: Option<ApplicationId>,
) -> Result<Option<RefusedDelegation>, NativeAgentAssemblyError> {
    let mut version = admitted.version.clone();
    match super::application_tools::narrow_version(
        caller,
        &mut version,
        &admitted.data_classes,
        egress,
        target_id,
    )? {
        Err(refused) => Ok(Some(refused)),
        Ok(delegation) => {
            for child in admitted.children.values() {
                if let Some(refused) = composition_refusal(
                    &delegation.scope,
                    child,
                    egress,
                    Some(child.revision.application_id),
                )? {
                    return Ok(Some(refused));
                }
            }
            Ok(None)
        }
    }
}

/// A saved pipeline offered as an agent's tool, bound, with its delegation
/// evidence; or the delegation's refusal, which its call answers.
pub(super) type SavedPipelineTool = Result<
    (
        PipelineDefinition,
        PipelineNodeRuntimes,
        ApplicationToolPresentationCatalog,
        Option<DelegationEvidence>,
        // FU-338: Main's frozen definition digest of the version, when served.
        Option<[u8; 32]>,
    ),
    RefusedDelegation,
>;

/// Resolve and ADMIT one saved pipeline child, up to but not including what
/// the caller will do with it (#990 review 7).
///
/// Both callers — the pipeline parent's `agent` node and the ordinary parent's
/// tool — use the same frozen composition admission. Project scope, exact
/// identities, cycles and resource bounds are checked before runtime binding.
/// Each child profile and selected tool scope are checked against the live policy.
async fn admit_saved_pipeline_child(
    platform: &PlatformClient,
    runtime_context: &ClaimBoundRuntimeContextAuthority,
    runtime: &PipelineApplicationRuntime<'_>,
    fallback: &OrdinaryNoToolProfile,
    identity: (ApplicationId, ApplicationVersionId),
    project_id: Option<ProjectId>,
) -> Result<
    Result<(PipelineDefinition, BoundSavedPipeline, Option<[u8; 32]>), RefusedDelegation>,
    NativeAgentAssemblyError,
> {
    let admitted = composition::admit_tool_composition(
        platform,
        runtime_context,
        runtime.context.resource_project_id(),
        &runtime.tool_policy,
        identity,
        project_id,
        fallback,
        runtime.materialization.delegation(),
    )
    .await?;
    // The pipeline-as-tool refusal is a tool result: checked here, where the
    // caller can still offer the refused tool.
    // The whole composition is walked, so a saved pipeline nested inside it
    // is refused here too, by name, and not as an assembly failure.
    if let Some(refused) = composition_refusal(
        runtime.materialization.delegation(),
        admitted.as_ref(),
        runtime.tool_policy.egress(),
        Some(identity.0),
    )? {
        return Ok(Err(refused));
    }
    // FU-335: a saved agent one of its graph nodes runs is refused while
    // binding. Offered as a tool, the refusal stays this tool's result, which
    // its call answers, so an uncalled tool never fails its caller's turn.
    let bound = match bind_admitted_saved_pipeline(admitted.as_ref(), runtime, String::new()).await
    {
        Ok(bound) => bound,
        Err(error) => {
            return match error.delegation_refusal() {
                Some(refused) => Ok(Err(refused.clone())),
                None => Err(error),
            };
        }
    };
    Ok(Ok((
        admitted.profile.definition().clone(),
        bound,
        admitted.frozen_definition_sha256,
    )))
}

/// Bind the invocation-owned node runtimes of one saved pipeline participant.
///
/// Extracted from `PipelineNativeAgentAssembler::bind_nested_pipeline_runtimes`
/// so the pipeline parent and the ordinary parent (#973) cannot drift about
/// what a nested pipeline is allowed to run: same alias retention, same
/// `None` for the builder tools, same direct-tool read-only gate.
/// One nested pipeline's bound runtimes, plus what its own nodes may PAUSE on.
///
/// The guard surface travels with the runtimes because only the caller can
/// decide which typed continuation routes its coordinator supports.
/// The ordinary parent keeps refusing direct graph sensitive, `AskUser`, and MCP pauses.
pub(super) struct BoundSavedPipeline {
    pub(super) runtimes: PipelineNodeRuntimes,
    /// The interrupt kinds this child's stored definition and its saved
    /// children can raise, `hitl` gates included, in a stable order, empty
    /// for a child that can raise none.
    pub(super) guarded_interrupt_kinds: Vec<&'static str>,
    /// Subset of `guarded_interrupt_kinds` that can fire outside any
    /// enclosing `Parallel`/`Map` branch (tracks child pipeline ownership).
    pub(super) unowned_guarded_interrupt_kinds: BTreeSet<&'static str>,
    /// How many owner tiers below this pipeline its deepest `hitl` gate sits:
    /// 0 for a gate of its own, one more for each saved pipeline between.
    /// `None` for a composition without a gate.
    pub(super) pause_height: Option<usize>,
    pub(super) presentations: ApplicationToolPresentationCatalog,
    /// This pipeline's delegation evidence when it was delegated to
    /// (ADR-0044 decision 3), for its delegation step.
    pub(super) delegation: Option<DelegationEvidence>,
}

type PipelineBindingFuture<'a> = std::pin::Pin<
    Box<
        dyn std::future::Future<Output = Result<BoundSavedPipeline, NativeAgentAssemblyError>>
            + Send
            + 'a,
    >,
>;

#[allow(clippy::too_many_lines)] // Keep frozen admission, runtime binding, and coordinator ownership together.
fn bind_admitted_saved_pipeline<'a>(
    admitted: &'a AdmittedSavedPipeline,
    runtime: &'a PipelineApplicationRuntime<'_>,
    graph_path: String,
) -> PipelineBindingFuture<'a> {
    Box::pin(async move {
        let mut runtime = runtime.clone();
        runtime.materialization = runtime.materialization.enter_pipeline((
            admitted.revision.application_id,
            admitted.revision.version_id,
        ))?;
        runtime.materialization.admit_pipeline_version_once(
            (
                admitted.revision.application_id,
                admitted.revision.version_id,
            ),
            &admitted.version,
        )?;
        // ADR-0044 decision 3: the saved pipeline runs with the intersection
        // of its grants and its caller's. A refusal here is a node of a graph:
        // a pipeline-as-tool's own composition is checked before this
        // (`composition_refusal`). The error carries the refusal, so when the
        // node sits inside a pipeline offered as a tool,
        // `admit_saved_pipeline_child` answers it as that tool's result
        // (FU-335); otherwise it ends the run with Main's notice.
        let (version, delegation) = match delegate_saved_pipeline(&runtime, admitted)? {
            Ok(delegated) => delegated,
            Err(refused) => {
                return Err(super::application_tools::delegation_refused_error(
                    &refused,
                    &graph_path,
                ));
            }
        };
        runtime.materialization = runtime
            .materialization
            .clone()
            .with_delegation(delegation.scope);
        // FU-353 D1(a): monotonic narrowing for nested attachments across
        // saved pipeline hops.
        runtime.caller_attachments_enabled = runtime.caller_attachments_enabled
            && admitted
                .profile
                .shell()
                .internal_tools()
                .attachments_enabled();
        let child_identity = (
            admitted.revision.application_id,
            admitted.revision.version_id,
        );
        let bound_subgraph_key = (
            child_identity,
            delegation.evidence.effective_grant_digest.clone(),
            runtime.caller_attachments_enabled,
        );
        let already_bound_subgraph = runtime
            .materialization
            .is_pipeline_subgraph_bound(&bound_subgraph_key);
        if already_bound_subgraph {
            runtime.materialization = runtime.materialization.without_subtree_edge_charges();
        }
        let runtime = &runtime;
        let mut scopes = scoped_applications::PipelineApplicationScopeRegistry::default();
        scopes.register_scope(
            graph_path.clone(),
            admitted.profile.definition(),
            Some(admitted.revision.clone()),
        )?;
        let frozen = FrozenToolSnapshot::from_version_details(&version)
            .map_err(|_| invalid_pipeline_tool_scope())?;
        let snapshot = frozen.apply_policy(runtime.tool_policy.as_ref());
        let mut nodes = BTreeMap::new();
        let mut call_owners = BTreeMap::new();
        let mut descendant_guards = BTreeSet::new();
        let mut unowned_descendant_guards = BTreeSet::new();
        let mut pause_height: Option<usize> = None;
        let mut presentations = ApplicationToolPresentationCatalog::default();
        let mut presented = BTreeSet::new();
        let mut complete_http_closure = admitted.frozen_definition_sha256.is_some();
        let mut saved_http_owner = admitted.frozen_definition_sha256.as_ref().map(|digest| {
            let def = admitted.profile.definition();
            let mut allowed_nodes = def.http_node_ids();
            allowed_nodes.extend(def.db_node_ids());
            allowed_nodes.extend(def.unowned_code_node_ids());
            saved_child_scope_provider::SavedChildHttpOwner::new(
                admitted.revision.application_id,
                admitted.revision.version_id,
                digest,
                allowed_nodes,
            )
            .with_action_kinds(def.has_http_nodes(), def.has_db_nodes())
            .with_code_capabilities(
                def.has_code_nodes(),
                def.has_code_debug(),
                def.has_code_workspace(),
                def.has_platform_broker(),
            )
        });
        for (node, selection) in admitted.profile.definition().application_nodes() {
            let alias = selection.alias();
            let node_path = if graph_path.is_empty() {
                node.to_owned()
            } else {
                format!("{graph_path}/{node}")
            };
            // A conversation an older worker left paused owns no call receipts.
            if runtime.materialization.is_scoped() {
                call_owners.insert(node.to_owned(), scopes.graph_call_owner(&graph_path, node)?);
            }
            let participant = if let Some(child) = admitted.children.get(alias) {
                let bound = bind_admitted_saved_pipeline(child, runtime, node_path).await?;
                if let (Some(owner), Some(child_owner)) =
                    (saved_http_owner.as_mut(), bound.runtimes.saved_http_owner())
                {
                    owner.has_http_nodes |= child_owner.has_http_nodes;
                    owner.has_db_nodes |= child_owner.has_db_nodes;
                    owner.has_code_nodes |= child_owner.has_code_nodes;
                    owner.has_code_debug |= child_owner.has_code_debug;
                    owner.has_code_workspace |= child_owner.has_code_workspace;
                    owner.has_platform_broker |= child_owner.has_platform_broker;
                    let masked_by_fanout = admitted.profile.definition().is_fanout_owned_node(node);
                    for spec in &child_owner.members {
                        let member_path = if spec.member_path.is_empty() {
                            node.to_owned()
                        } else {
                            format!("{node}/{}", spec.member_path)
                        };
                        owner.push_member_spec(saved_child_scope_provider::SavedChildMemberSpec {
                            member_path,
                            frozen_definition_sha256: spec.frozen_definition_sha256.clone(),
                            allowed_node_ids: if masked_by_fanout {
                                BTreeSet::new()
                            } else {
                                spec.allowed_node_ids.clone()
                            },
                        });
                    }
                } else {
                    complete_http_closure = false;
                }
                let masked_by_fanout = admitted.profile.definition().is_fanout_owned_node(node);
                descendant_guards.extend(bound.guarded_interrupt_kinds);
                if !masked_by_fanout {
                    unowned_descendant_guards.extend(bound.unowned_guarded_interrupt_kinds);
                }
                pause_height = pause_height.max(bound.pause_height.map(|height| height + 1));
                if let Some(child_scopes) = bound.runtimes.application_scopes() {
                    scopes.merge(child_scopes.clone())?;
                }
                if presented.insert(alias.to_owned()) {
                    presentations
                        .insert_runtime(
                            alias.to_owned(),
                            alias.to_owned(),
                            "pipeline".to_owned(),
                            "nested-model".to_owned(),
                            bound.presentations,
                            ApplicationToolGuardCatalogs::default()
                                .with_delegation(bound.delegation.clone()),
                        )
                        .map_err(|_| invalid_pipeline_tool_scope())?;
                }
                NativePipelineApplicationParticipant::Pipeline {
                    definition: Box::new(child.profile.definition().clone()),
                    runtimes: bound.runtimes,
                    events: runtime.node_events.clone(),
                    display_name: alias.to_owned(),
                }
            } else {
                // Bind one exact ordinary descendant to its registry-owned event receiver.
                let (tool, projection, fingerprint, member) = bind_scoped_agent(
                    &snapshot,
                    admitted.profile.shell(),
                    runtime,
                    alias,
                    &node_path,
                    admitted.profile.definition().is_fanout_owned_node(node),
                )
                .await?;
                // SEC-5D3-05c: Main's catalogCapture descends into every `type: agent`
                // node (both pipelines and non-pipeline Agents), so include saved
                // non-pipeline Agent members with empty allowed_node_ids.
                if let (Some(owner), Some(fp)) = (saved_http_owner.as_mut(), fingerprint.as_ref()) {
                    owner.push_saved_agent_member(node.to_owned(), &fp.definition_digest());
                    if let Some(m) = member.as_ref() {
                        owner.has_http_nodes |= m.has_http_nodes();
                        owner.has_db_nodes |= m.has_db_nodes();
                        owner.has_code_nodes |= m.has_code_nodes();
                        owner.has_code_debug |= m.has_code_debug();
                        owner.has_code_workspace |= m.has_code_workspace();
                        owner.has_platform_broker |= m.has_platform_broker();
                    }
                } else {
                    complete_http_closure = false;
                }
                if presented.insert(alias.to_owned()) {
                    presentations = merge_application_presentations(
                        presentations,
                        projection.presentation_catalog(),
                    )?;
                }
                let scope = scopes.bind_application(
                    &graph_path,
                    node,
                    Arc::new(projection),
                    runtime.node_events.clone(),
                    None,
                    None,
                )?;
                descendant_guards.insert("ordinary child continuation");
                NativePipelineApplicationParticipant::ScopedAgent {
                    tool,
                    scope,
                    fingerprint,
                    member,
                }
            };
            if nodes
                .insert(node.to_owned(), (alias.to_owned(), participant))
                .is_some()
            {
                return Err(invalid_pipeline_tool_scope());
            }
        }
        let application = (!nodes.is_empty()).then(|| {
            Arc::new(NativePipelineApplicationResolver {
                participants: BTreeMap::new(),
                nodes,
                call_owners,
            }) as Arc<dyn PipelineApplicationResolver>
        });
        let child_identity = (
            admitted.revision.application_id,
            admitted.revision.version_id,
        );
        let mut bound = bind_saved_pipeline_runtimes(
            &admitted.profile,
            snapshot,
            runtime,
            application,
            Some(child_identity),
        )
        .await?;
        descendant_guards.extend(bound.guarded_interrupt_kinds);
        bound.guarded_interrupt_kinds = descendant_guards.into_iter().collect();
        unowned_descendant_guards.extend(bound.unowned_guarded_interrupt_kinds);
        bound.unowned_guarded_interrupt_kinds = unowned_descendant_guards;
        bound.pause_height = bound.pause_height.max(pause_height);
        bound.presentations = presentations;
        bound.delegation = Some(delegation.evidence);
        bound.runtimes = bound
            .runtimes
            .with_checkpoint_catalog(composition::checkpoint_catalog(admitted)?)
            .with_composition_definitions(composition::composition_definitions(admitted))
            .with_application_scope_path(graph_path)
            .with_application_scopes(Arc::new(scopes));
        if let Some(digest) = admitted.frozen_definition_sha256.as_ref() {
            bound.runtimes = bound.runtimes.with_root_source_identity(
                saved_child_scope_provider::SavedChildRootIdentity {
                    application_id: admitted.revision.application_id,
                    version_id: admitted.revision.version_id,
                    frozen_definition_sha256: crate::sandbox::code_recovery::hex(digest),
                },
            );
        }
        if complete_http_closure && let Some(owner) = saved_http_owner {
            bound.runtimes = bound.runtimes.with_saved_http_owner(owner);
        }
        runtime
            .materialization
            .mark_pipeline_subgraph_bound(bound_subgraph_key);
        Ok(bound)
    })
}

/// The production resolver over saved pipeline participants, one per Agent
/// node `(node, alias, definition, runtimes)`, for tests that drive the
/// compiled graph on real journals (W3-2b). No graph-call owners.
#[cfg(test)]
pub(crate) fn saved_pipeline_resolver_for_tests(
    participants: Vec<(String, String, PipelineDefinition, PipelineNodeRuntimes)>,
    events: &PipelineNodeEventSender,
) -> Arc<dyn PipelineApplicationResolver> {
    Arc::new(NativePipelineApplicationResolver {
        participants: BTreeMap::new(),
        nodes: participants
            .into_iter()
            .map(|(node, alias, definition, runtimes)| {
                (
                    node,
                    (
                        alias.clone(),
                        NativePipelineApplicationParticipant::Pipeline {
                            definition: Box::new(definition),
                            runtimes,
                            events: events.clone(),
                            display_name: alias,
                        },
                    ),
                )
            })
            .collect(),
        call_owners: BTreeMap::new(),
    })
}

/// The pipeline root's delegation scope (ADR-0044 decision 3) and the
/// snapshot its own nodes materialize credentials from.
///
/// FU-335: the scope is the root's own admitted attachments bounded by the
/// run principal, `own(root) ∩ P` (Amendment 1), exactly as an ordinary
/// root's (`ordinary.rs`). A toolkit the root attaches but no root node uses
/// is still the root's, so a saved agent or pipeline a node runs may be
/// delegated it. Credentials stay reduced to the toolkits the root's own
/// nodes select.
pub(super) fn root_delegation_and_credentials<'a>(
    runtime_context: &ClaimBoundRuntimeContextAuthority,
    profile: &PipelineExecutionProfile,
    toolsets: AdmittedToolSnapshot<'a>,
) -> (DelegationScope, AdmittedToolSnapshot<'a>) {
    let toolsets = super::application_tools::principal_bounded_snapshot(runtime_context, toolsets);
    let delegation = super::application_tools::root_delegation_scope(
        runtime_context,
        super::request::AgentExecutionKind::Application,
        &toolsets,
    );
    let aliases = profile.definition().runtime_toolkit_aliases();
    (delegation, toolsets.retain_toolkit_names(&aliases))
}

type ScopedAgentBinding = (
    Arc<dyn Tool>,
    ApplicationRuntimeProjection,
    Option<SavedAgentFingerprint>,
    Option<crate::agents::application_tools::ScopedAgentMember>,
);

/// Bind the saved agent the graph node at `graph_path` runs.
///
/// FU-335: a node cannot answer a refused delegation as a tool result, so a
/// refusal ends the run at start as #2235's refused pipeline node does: the
/// authorization terminal, with Main's notice for that node.
async fn bind_scoped_agent(
    snapshot: &AdmittedToolSnapshot<'_>,
    shell: &OrdinaryNoToolProfile,
    runtime: &PipelineApplicationRuntime<'_>,
    alias: &str,
    graph_path: &str,
    in_fanout: bool,
) -> Result<ScopedAgentBinding, NativeAgentAssemblyError> {
    let selected = BTreeSet::from([alias.to_owned()]);
    let (materialized, skipped) = materialize_application_runtime(
        snapshot,
        runtime.platform,
        runtime.authority,
        Arc::clone(&runtime.context),
        shell,
        runtime
            .application_dependencies(
                Arc::clone(&runtime.connector),
                runtime
                    .materialization
                    .for_graph_agent_in_fanout(in_fanout)?,
            )
            .with_conversation_thread(runtime.conversation_thread_id.clone())
            .with_pipeline_tool_journals(runtime.pipeline_tool_journals.clone()),
        Some(&selected),
    )
    .await?;
    // The selected alias is an `agent` child, so it is never itself a skipped
    // pipeline child: every entry here is the bound Agent's own unbuildable
    // attachment. It degrades as on an ordinary root (#990): the Agent runs
    // without it, and the run never fails for an attachment it may not call.
    if !skipped.is_empty() {
        tracing::info!(
            event = "pipeline_agent_attachment_skipped",
            skipped = skipped.len(),
            "a pipeline Agent node runs without its unbuildable attachments"
        );
        // FU-243: the root (pipeline or ordinary) names them on its skipped notice.
        runtime.materialization.record_skipped(&skipped);
    }
    let materialized = materialized.ok_or_else(invalid_pipeline_tool_scope)?;
    let entry = materialized
        .tools
        .iter()
        .find(|entry| entry.alias == alias && entry.agent_type == "agent")
        .ok_or_else(invalid_pipeline_tool_scope)?;
    if let Some(refused) = entry.enforced_refusal() {
        return Err(super::application_tools::delegation_refused_error(
            &refused, graph_path,
        ));
    }
    let (fingerprint, member) = (entry.saved_agent_fingerprint, entry.member.clone());
    let (mut participants, projection) = application_participants(materialized)?;
    if participants.len() != 1 {
        return Err(invalid_pipeline_tool_scope());
    }
    match participants
        .remove(alias)
        .ok_or_else(invalid_pipeline_tool_scope)?
    {
        NativePipelineApplicationParticipant::Agent(tool) => {
            Ok((tool, projection, fingerprint, member))
        }
        _ => Err(invalid_pipeline_tool_scope()),
    }
}

fn merge_application_presentations(
    mut target: ApplicationToolPresentationCatalog,
    source: ApplicationToolPresentationCatalog,
) -> Result<ApplicationToolPresentationCatalog, NativeAgentAssemblyError> {
    target
        .merge_exact(source)
        .map_err(|_| invalid_pipeline_tool_scope())?;
    Ok(target)
}

/// A saved pipeline's own frozen toolkits, by alias, and what it ran without.
struct SavedPipelineToolsets {
    toolsets: BTreeMap<String, FrozenToolset>,
    left_out: Vec<LeftOutToolkit>,
    delegated_authorization: DelegatedAuthorizationCatalog,
}

async fn bind_saved_pipeline_runtimes(
    profile: &PipelineExecutionProfile,
    snapshot: AdmittedToolSnapshot<'_>,
    runtime: &PipelineApplicationRuntime<'_>,
    application: Option<Arc<dyn PipelineApplicationResolver>>,
    expected_identity: Option<(ApplicationId, ApplicationVersionId)>,
) -> Result<BoundSavedPipeline, NativeAgentAssemblyError> {
    let targets = direct_call_targets(&snapshot);
    let SavedPipelineToolsets {
        toolsets,
        left_out,
        delegated_authorization,
    } = materialize_saved_pipeline_toolsets(profile, snapshot, runtime).await?;
    let left_out_toolkits = left_out_aliases(&left_out);
    let direct_tool_resolver = build_direct_tool_resolver(
        profile,
        &toolsets,
        &left_out_toolkits,
        runtime.tool_policy.egress(),
        &targets,
    )?;
    let guarded_interrupt_kinds = guarded_interrupt_kinds(profile, &delegated_authorization);
    let unowned_guarded_interrupt_kinds =
        unowned_guarded_interrupt_kinds(profile, &delegated_authorization);
    let llm_factory = profile.definition().has_llm_nodes().then(|| {
        Arc::new(NativePipelineLlmAgentFactory {
            fanout_branch: false,
            member_recovery: false,
            profile: profile.shell().clone(),
            context: Arc::clone(&runtime.context),
            model_facade: Arc::clone(&runtime.model_facade),
            toolsets,
            left_out_toolkits,
            sensitive_tools: profile.sensitive_llm_tools(),
            delegated_authorization,
            ask_user_enabled: profile.shell().internal_tools().ask_user_enabled(),
            node_events: runtime.node_events.clone(),
            model_scopes: runtime.model_scopes.clone(),
            run_caps: Arc::clone(runtime.tool_policy.run_caps()),
            content: Arc::clone(runtime.tool_policy.content_controls()),
            untrusted: Arc::clone(runtime.tool_policy.content_controls().untrusted()),
        }) as Arc<dyn PipelineLlmAgentFactory>
    });
    let mut runtimes = PipelineNodeRuntimes::new(llm_factory, direct_tool_resolver, application)
        .with_tool_policy(Arc::clone(&runtime.tool_policy))
        .with_delegated_servers(runtime.mcp_tokens)
        .with_events(runtime.node_events.clone())
        .with_execution_id(runtime.context.execution_id())
        .with_execution_generation(runtime.authority.redemption_binding().generation);
    if let Some(deadline) = runtime.execution_deadline {
        runtimes = runtimes.with_execution_deadline(deadline);
    }
    if let Some(code) = &runtime.code {
        runtimes = runtimes.with_code(code.clone());
    }
    if let Some(registrar) = &runtime.saved_child_registrar {
        runtimes = runtimes.with_saved_child_registrar(Arc::clone(registrar));
    }
    runtimes = bind_saved_pipeline_actions(runtimes, profile, runtime, expected_identity)?;
    // FU-248: an effectful direct node in a saved child runs behind the run's
    // own fenced journal, scoped to the child's visit, like one on the root.
    if let Some(authority) = &runtime.node_recovery {
        runtimes = runtimes.with_direct_tool_recovery(Arc::clone(authority));
    }
    // #3598: named on the root's notice only once the saved pipeline is bound,
    // so a pipeline refused above never names a toolkit that did not run.
    runtime.materialization.record_left_out_toolkits(&left_out);
    Ok(BoundSavedPipeline {
        runtimes,
        pause_height: (profile.definition().has_hitl_nodes()
            || (profile.discovery_floor
                && (profile.has_checked_read()
                    || guarded_interrupt_kinds.contains(&"sensitive tool approval"))))
        .then_some(0),
        guarded_interrupt_kinds,
        unowned_guarded_interrupt_kinds,
        presentations: ApplicationToolPresentationCatalog::default(),
        delegation: None,
    })
}

async fn materialize_saved_pipeline_toolsets(
    profile: &PipelineExecutionProfile,
    snapshot: AdmittedToolSnapshot<'_>,
    runtime: &PipelineApplicationRuntime<'_>,
) -> Result<SavedPipelineToolsets, NativeAgentAssemblyError> {
    let aliases = profile.definition().runtime_toolkit_aliases();
    let selected = snapshot.retain_toolkit_names(&aliases);
    // A governed run (#1474): the saved pipeline's own frozen toolkits redeem
    // through the run's governed seam, as on the root.
    let index_support = match runtime.index_tools.as_ref() {
        Ok(authority) => IndexToolSupport::Lent(authority),
        Err(reason) => IndexToolSupport::Withheld(*reason),
    };
    let super::governed_nested::NestedToolsets {
        configured: mut materialized,
        mut mcp,
        delegated_authorization,
        left_out,
    } = super::governed_nested::materialize_nested_toolsets(
        &selected,
        super::governed_nested::NestedToolsetInputs {
            authority: runtime.authority,
            governed: runtime.materialization.governed(),
            policy: &runtime.tool_policy,
            connector: &runtime.connector,
            mcp_tokens: runtime.mcp_tokens,
            artifacts: runtime.nested_artifacts.as_ref(),
            index_tools: index_support,
        },
        &super::governed_nested::NestedErrorMapping {
            configured: tool_materialization_error,
            mcp: mcp_materialization_error,
        },
    )
    .await?;
    materialized.append(&mut mcp);
    let mut toolsets = toolsets_by_alias(materialized)?;
    guard_unauthorized_direct_toolkits(
        profile,
        &mut toolsets,
        &delegated_authorization,
        &runtime.tool_policy,
    )?;
    // `None`, for the reason `bind_nested_pipeline_runtimes` states: a nested
    // pipeline's shell carries no conversation the user toggled anything on for.
    for toolset in profile.shell().internal_tools().toolsets(None) {
        if toolsets
            .insert(toolset.name().to_owned(), toolset)
            .is_some()
        {
            return Err(invalid_pipeline_tool_scope());
        }
    }
    Ok(SavedPipelineToolsets {
        toolsets: freeze_toolsets_by_alias(toolsets).await?,
        left_out,
        delegated_authorization,
    })
}

fn bind_saved_pipeline_actions(
    mut runtimes: PipelineNodeRuntimes,
    profile: &PipelineExecutionProfile,
    runtime: &PipelineApplicationRuntime<'_>,
    expected_identity: Option<(ApplicationId, ApplicationVersionId)>,
) -> Result<PipelineNodeRuntimes, NativeAgentAssemblyError> {
    if profile.definition().has_http_nodes() {
        let executor = runtime
            .http_executor
            .clone()
            .ok_or_else(unsupported_pipeline_runtime)?;
        let snapshot = profile.http_action_snapshot.clone().ok_or_else(|| {
            NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                "pipeline contains HTTP Request nodes without a Main-frozen http_action_snapshot",
            )
            .with_cause("graph.pipeline.http_action_snapshot_missing", None)
        })?;
        runtimes = runtimes.with_http_action(executor, snapshot);
    }
    if profile.definition().has_db_nodes() {
        let executor = runtime
            .db_executor
            .clone()
            .ok_or_else(unsupported_pipeline_runtime)?;
        let session_journal = runtime
            .db_session_journal
            .clone()
            .ok_or_else(unsupported_pipeline_runtime)?;
        let snapshot = profile.db_action_snapshot.clone().ok_or_else(|| {
            NativeAgentAssemblyError::new(
                NativeAgentAssemblyErrorCode::InvalidConfiguration,
                "pipeline contains DB action nodes without a Main-frozen db_action_snapshot",
            )
            .with_cause("graph.pipeline.db_action_snapshot_missing", None)
        })?;
        let claimed_project_id = runtime
            .authority
            .redemption_binding()
            .resource_project_id
            .parse::<ProjectId>()
            .map_err(|_| db_action_snapshot_invalid_error())?;
        let (child_application_id, child_version_id) =
            expected_identity.ok_or_else(db_action_snapshot_invalid_error)?;
        snapshot
            .verify_scope(claimed_project_id, child_application_id, child_version_id)
            .map_err(|_| db_action_snapshot_invalid_error())?;
        runtimes = runtimes.with_db_action(executor, session_journal, snapshot);
    }
    Ok(runtimes)
}

/// The interrupt kinds one nested pipeline can raise.
///
/// Read from the ADMITTED definition, never from the run: each of these is a
/// pause with its own resume contract in `graph::resume`, and a caller that
/// implements only some of them has to know BEFORE the child starts. A
/// `hitl` gate (`"hitl gate"`) resumes through every caller but one: a
/// pipeline tool beneath a graph root (ADR-0041 decision 5).
pub(super) fn guarded_interrupt_kinds(
    profile: &PipelineExecutionProfile,
    delegated_authorization: &DelegatedAuthorizationCatalog,
) -> Vec<&'static str> {
    let mut kinds = Vec::new();
    if profile.definition().has_hitl_nodes() {
        kinds.push("hitl gate");
    }
    if profile.definition().has_static_interrupts() {
        kinds.push("static continuation");
    }
    let sensitive_llm = profile.sensitive_llm_tools();
    if sensitive_llm.values().any(asks_by_rule)
        || profile
            .definition()
            .direct_tool_selections()
            .filter_map(|selection| profile.sensitive_direct_tool(selection))
            .any(|question| asks_by_rule(&question))
        || profile.has_floor_question(false)
    {
        kinds.push("sensitive tool approval");
    }
    if profile.shell().internal_tools().ask_user_enabled() {
        kinds.push("clarifying questions");
    }
    if !delegated_authorization.is_empty() {
        kinds.push("MCP authorization");
    }
    kinds
}

/// A rule asks for this tool. A declared read under the floor is not one of
/// them (ADR-0080): it asks only when Main says so, and a composition that
/// cannot continue a pause still runs its reads.
fn asks_by_rule(question: &SensitiveToolPolicy) -> bool {
    !question.is_checked_read()
}

/// Interrupt kinds that can fire from a node outside any `Parallel`/`Map` branch.
/// For `MCP authorization`, any entry that cannot be exclusively attributed to
/// fan-out-owned nodes stays marked unowned (fail closed).
pub(super) fn unowned_guarded_interrupt_kinds(
    profile: &PipelineExecutionProfile,
    delegated_authorization: &DelegatedAuthorizationCatalog,
) -> BTreeSet<&'static str> {
    let definition = profile.definition();
    let sensitive_llm = profile.sensitive_llm_tools();
    let mut kinds = BTreeSet::new();
    if definition.has_unowned_sensitive_tool(
        |alias, tool| {
            sensitive_llm
                .get(&(alias.to_owned(), tool.to_owned()))
                .is_some_and(asks_by_rule)
        },
        |alias| {
            sensitive_llm
                .iter()
                .any(|((entry_alias, _), question)| entry_alias == alias && asks_by_rule(question))
        },
        |selection| {
            profile
                .sensitive_direct_tool(selection)
                .is_some_and(|question| asks_by_rule(&question))
        },
    ) || profile.has_floor_question(true)
    {
        kinds.insert("sensitive tool approval");
    }
    if profile.shell().internal_tools().ask_user_enabled()
        && definition.has_unowned_ask_user_selection()
    {
        kinds.insert("clarifying questions");
    }
    if !delegated_authorization.is_empty() {
        let owned_tools = definition.fanout_owned_tool_names();
        let unowned_node = definition.has_unowned_delegated_auth(
            |alias, tool| {
                delegated_authorization
                    .requirement_for_direct(alias, tool)
                    .is_some()
                    || delegated_authorization.requirement_for(tool).is_some()
            },
            |_| true,
        );
        let all_scoped_owned = delegated_authorization
            .scoped_identities()
            .all(|(alias, tool)| owned_tools.contains(&(alias, tool)));
        let all_discovery_owned = delegated_authorization
            .discovery_toolkit_names()
            .all(|alias| {
                owned_tools
                    .iter()
                    .any(|(owned_alias, _)| *owned_alias == alias)
            });
        if unowned_node || !all_scoped_owned || !all_discovery_owned {
            kinds.insert("MCP authorization");
        }
    }
    kinds
}

// Match the SDK's historical whitespace/underscore spelling only within admitted toolkits.
fn legacy_toolkit_key(value: &str) -> String {
    value
        .chars()
        .filter(|value| !value.is_whitespace() && *value != '_')
        .flat_map(char::to_lowercase)
        .collect()
}

/// Whether a toolkit node of the pipeline calls one of the five index tools
/// this worker serves on a configured I1 indexing toolkit whose frozen
/// reference carries Main's catalog (ADR-0030 I1). An LLM node's tools need
/// the claim context anyway, so only the direct toolkit nodes decide here.
/// `index_data` is not served inline (review round 2): a node naming it
/// redeems nothing.
pub(super) fn pipeline_calls_index_tool(
    definition: &PipelineDefinition,
    toolsets: &AdmittedToolSnapshot<'_>,
) -> bool {
    definition.direct_tool_selections().any(|selection| {
        selection.kind() == DirectToolNodeKind::Toolkit
            && toolsets.iter().any(|reference| {
                reference.kind() == FrozenToolKind::Configured
                    && reference.toolkit_name() == selection.alias()
                    && ((elitea_agent_runtime::toolkits::IndexToolName::parse(selection.tool())
                        .is_some()
                        && crate::toolkits::is_index_family(reference.tool_type())
                        && reference.indexes().is_some())
                        // A direct node on a `memory` toolkit (M9).
                        || (reference.tool_type()
                            == elitea_agent_runtime::toolkits::MEMORY_TOOLKIT_TYPE
                            && elitea_agent_runtime::toolkits::MemoryToolName::parse(
                                selection.tool(),
                            )
                            .is_some()))
            })
    })
}

/// Whether a direct node calls `create_new_bucket` on an attached `artifact`
/// toolkit (#3375): the one artifact tool that needs the Office host.
fn pipeline_calls_artifact_bucket_creation(
    definition: &PipelineDefinition,
    toolsets: &AdmittedToolSnapshot<'_>,
) -> bool {
    definition.direct_tool_selections().any(|selection| {
        selection.kind() == DirectToolNodeKind::Toolkit
            && selection.tool() == super::ordinary::ARTIFACT_CREATE_NEW_BUCKET
            && toolsets.iter().any(|reference| {
                reference.kind() == FrozenToolKind::Configured
                    && reference.toolkit_name() == selection.alias()
                    && reference.tool_type() == "artifact"
            })
    })
}

fn toolsets_by_alias(
    toolsets: Vec<Arc<dyn Toolset>>,
) -> Result<std::collections::BTreeMap<String, Arc<dyn Toolset>>, NativeAgentAssemblyError> {
    let mut by_alias = std::collections::BTreeMap::new();
    for toolset in toolsets {
        if by_alias
            .insert(toolset.name().to_owned(), toolset)
            .is_some()
        {
            return Err(invalid_pipeline_tool_scope());
        }
    }
    Ok(by_alias)
}

async fn freeze_toolsets_by_alias(
    toolsets: BTreeMap<String, Arc<dyn Toolset>>,
) -> Result<BTreeMap<String, FrozenToolset>, NativeAgentAssemblyError> {
    let frozen = freeze_toolsets(
        toolsets.into_values().collect(),
        "elitea_pipeline_tool_binding",
    )
    .await
    .map_err(tool_binding_error)?;
    let mut by_alias = BTreeMap::new();
    for toolset in frozen {
        if by_alias
            .insert(toolset.name().to_owned(), toolset)
            .is_some()
        {
            return Err(invalid_pipeline_tool_scope());
        }
    }
    Ok(by_alias)
}

/// #3960: a toolkit whose server asked for authorization before it listed its
/// tools has no toolset, and finding none used to refuse the run as a node
/// type this deployment cannot serve (an MCP node) or as unavailable (an LLM
/// node naming the toolkit's tools). The nodes name the tools they use, so
/// the toolkit gets exactly those tools, each guarded by the server's
/// requirement: calling one pauses the run for the authorization card, as the
/// same MCP does for an agent. The tools of every node on the alias are
/// served together, so an LLM node and an MCP node on one toolkit both find
/// theirs.
fn guard_unauthorized_direct_toolkits(
    profile: &PipelineExecutionProfile,
    toolsets: &mut BTreeMap<String, Arc<dyn Toolset>>,
    authorization: &DelegatedAuthorizationCatalog,
    policy: &Arc<ToolAdmissionPolicy>,
) -> Result<(), NativeAgentAssemblyError> {
    let mut unserved = BTreeMap::<&str, BTreeSet<&str>>::new();
    for selection in profile.definition().direct_tool_selections() {
        if !toolsets.contains_key(selection.alias()) {
            unserved
                .entry(selection.alias())
                .or_default()
                .insert(selection.tool());
        }
    }
    // An LLM node's tools join the guarded toolset only where an MCP node
    // already needs one: an alias only LLM nodes select keeps the LLM path's
    // own handling.
    for selection in profile.definition().llm_tool_selections() {
        if let Some(tools) = unserved.get_mut(selection.alias()) {
            tools.extend(selection.tools().iter().map(String::as_str));
        }
    }
    for (alias, tools) in unserved {
        let Some(requirement) = tools
            .iter()
            .find_map(|tool| authorization.requirement_for_direct(alias, tool))
        else {
            continue;
        };
        let tools = tools.into_iter().collect::<Vec<_>>();
        let toolset = crate::toolkits::authorization_required_toolset(requirement, &tools, policy)
            .map_err(|error| mcp_materialization_error(&error))?;
        toolsets.insert(alias.to_owned(), toolset);
    }
    Ok(())
}

/// The aliases of the whole toolkits a materialization left out (#3598), as
/// the nodes select them (the stored name, not the notice's bounded label).
fn left_out_aliases(left_out: &[LeftOutToolkit]) -> BTreeSet<String> {
    left_out
        .iter()
        .filter(|toolkit| toolkit.tool_name().is_none())
        .map(|toolkit| toolkit.selected_as().to_owned())
        .collect()
}

/// The target resolver of each toolkit of the pipeline that has targets, by
/// the alias a Toolkit node selects it by (the toolkit's name): the pause of a
/// node that needs approval shows where its call goes.
fn direct_call_targets(
    snapshot: &AdmittedToolSnapshot<'_>,
) -> BTreeMap<Box<str>, Arc<elitea_agent_runtime::toolkits::CallTargets>> {
    super::sensitive_tools::call_targets(snapshot)
        .into_iter()
        .map(|(name, targets)| (name, Arc::new(targets)))
        .collect()
}

fn build_direct_tool_resolver(
    profile: &PipelineExecutionProfile,
    toolsets: &BTreeMap<String, FrozenToolset>,
    left_out: &BTreeSet<String>,
    egress: &Arc<elitea_agent_runtime::egress::RunEgress>,
    targets: &BTreeMap<Box<str>, Arc<elitea_agent_runtime::toolkits::CallTargets>>,
) -> Result<Option<Arc<dyn PipelineDirectToolResolver>>, NativeAgentAssemblyError> {
    let selections = profile
        .definition()
        .direct_tool_selections()
        .collect::<Vec<_>>();
    if selections.is_empty() {
        return Ok(None);
    }
    let aliases = selections
        .iter()
        .map(|selection| selection.alias())
        .collect::<BTreeSet<_>>();
    let mut tools = BTreeMap::new();
    for alias in aliases {
        // #3598: a Toolkit node cannot run without its toolkit, so a toolkit
        // left out for its settings or credential refuses the run before any
        // node starts, with the registered "selected tool cannot run" text.
        if left_out.contains(alias) {
            return Err(unusable_direct_toolkit());
        }
        // Admission already bound the alias to exactly one frozen reference, so
        // a missing toolset is a family this position cannot serve, not scope.
        let toolset = toolsets.get(alias).ok_or_else(unserved_direct_toolkit)?;
        let available = toolset.tools();
        if available.len() > MAX_PIPELINE_MATERIALIZED_TOOLS {
            return Err(invalid_direct_tool_scope());
        }
        let mut by_name = BTreeMap::new();
        for tool in available {
            if by_name
                .insert(tool.name().to_owned(), Arc::clone(tool))
                .is_some()
            {
                return Err(invalid_direct_tool_scope());
            }
        }
        for selection in selections
            .iter()
            .filter(|selection| selection.alias() == alias)
        {
            let tool = by_name
                .get(selection.tool())
                .cloned()
                .ok_or_else(invalid_direct_tool_scope)?;
            tools.insert(
                (selection.alias().to_owned(), selection.tool().to_owned()),
                ResolvedDirectTool::new(tool, profile.sensitive_direct_tool(selection))
                    .with_targets(targets.get(alias).cloned()),
            );
        }
    }
    Ok(Some(Arc::new(NativePipelineDirectToolResolver {
        tools,
        egress: Arc::clone(egress),
    })))
}

fn validate_application_selection(
    selection: &PipelineApplicationSelection,
    snapshot: &FrozenToolSnapshot<'_>,
    policy: &ToolAdmissionPolicy,
) -> Result<(ApplicationId, ApplicationVersionId), NativeAgentAssemblyError> {
    let mut matches = snapshot
        .iter()
        .filter(|reference| reference.toolkit_name() == selection.alias());
    let Some(reference) = matches.next() else {
        return Err(invalid_pipeline_tool_scope());
    };
    if matches.next().is_some()
        || reference.kind() != FrozenToolKind::Application
        || !matches!(
            reference.application_agent_type(),
            Some("agent" | "pipeline")
        )
    {
        return Err(invalid_pipeline_tool_scope());
    }
    if policy.toolkit_decision(reference.tool_type()) != ToolAdmissionDecision::Allowed {
        return Err(unsupported_pipeline_tool_scope());
    }
    reference
        .application_identity()
        .ok_or_else(invalid_pipeline_tool_scope)
}

const fn model_reasoning_effort(effort: ReasoningEffort) -> ModelReasoningEffort {
    match effort {
        ReasoningEffort::Low => ModelReasoningEffort::Low,
        ReasoningEffort::Medium => ModelReasoningEffort::Medium,
        ReasoningEffort::High => ModelReasoningEffort::High,
        ReasoningEffort::XHigh => ModelReasoningEffort::XHigh,
        ReasoningEffort::Max => ModelReasoningEffort::Max,
        ReasoningEffort::None => ModelReasoningEffort::None,
        ReasoningEffort::Auto => ModelReasoningEffort::Auto,
    }
}

fn tool_binding_error(error: ToolBindingError) -> NativeAgentAssemblyError {
    let code = match error {
        ToolBindingError::InvalidConfiguration => {
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        }
        ToolBindingError::ResourceExhausted => NativeAgentAssemblyErrorCode::ResourceExhausted,
        ToolBindingError::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
    };
    NativeAgentAssemblyError::new(
        code,
        "the pipeline model-callable toolkit namespace is invalid",
    )
}

fn pipeline_configuration_error(error: &PipelineConfigurationError) -> NativeAgentAssemblyError {
    super::runtime::pipeline_configuration_assembly_error(
        error,
        "the stored pipeline definition could not be admitted",
    )
}

const fn invalid_pipeline_tool_scope() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidInput,
        "a pipeline LLM node references a tool outside its frozen scope",
    )
}

const fn unsupported_pipeline_tool_scope() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "a pipeline LLM node selected a tool whose graph authorization is not enabled",
    )
}

const fn invalid_direct_tool_scope() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidInput,
        "a pipeline direct tool node references a tool outside its frozen scope",
    )
}

/// Cause of [`unserved_direct_toolkit`]: the readable-refusal path (#1180)
/// routes it to the registered "not available on this deployment" message.
pub(crate) const UNSERVED_DIRECT_TOOLKIT_CODE: &str = "pipeline.direct_tool.toolkit_not_served";

pub(crate) const fn unserved_direct_toolkit() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "a pipeline direct tool node selected a toolkit this runtime cannot serve in this position",
    )
    .with_cause(UNSERVED_DIRECT_TOOLKIT_CODE, None)
}

/// Cause of [`unusable_direct_toolkit`] (#3598): the readable-refusal path
/// routes it to the registered "selected tool cannot run" message.
pub(crate) const UNUSABLE_DIRECT_TOOLKIT_CODE: &str = "pipeline.direct_tool.toolkit_unusable";

pub(crate) const fn unusable_direct_toolkit() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidConfiguration,
        "a pipeline direct tool node selected a toolkit whose settings or credential cannot be used",
    )
    .with_cause(UNUSABLE_DIRECT_TOOLKIT_CODE, None)
}

const fn unsupported_direct_tool_scope() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "a pipeline direct tool node selected a tool whose graph authorization is not enabled",
    )
}

const fn unsupported_pipeline_runtime() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "the native pipeline LLM runtime is not available",
    )
}

#[cfg(test)]
mod db_snapshot_scope_tests {
    use super::*;
    use elitea_agent_runtime::graph::db_action::{
        DB_ACTION_SNAPSHOT_SCHEMA, DbActionDialect, DbActionFrozenSnapshotV1, DbActionMode,
    };

    fn guid<T: std::str::FromStr>(n: u128) -> T
    where
        T::Err: std::fmt::Debug,
    {
        format!("00000000-0000-0000-0000-{n:012}")
            .parse()
            .expect("a canonical test GUID")
    }

    fn signed_snapshot_json(project_id: u128, application_id: u128, version_id: u128) -> Value {
        let snap = DbActionFrozenSnapshotV1::from_test_rule(
            guid(project_id),
            guid(application_id),
            guid(version_id),
            "wh.read",
            DbActionDialect::Postgres,
            "warehouse",
            DbActionMode::Read,
            None,
            "db.example.com",
            5432,
            "etl_reader",
            "test-secret",
        );
        let rule = snap.rule("wh.read").expect("rule");
        serde_json::json!({
            "schema_version": DB_ACTION_SNAPSHOT_SCHEMA,
            "project_id": guid::<ProjectId>(project_id).to_string(),
            "application_id": guid::<ApplicationId>(application_id).to_string(),
            "version_id": guid::<ApplicationVersionId>(version_id).to_string(),
            "rules": [{
                "name": rule.name(),
                "rule_id": rule.rule_id(),
                "revision": rule.revision(),
                "dialect": "postgres",
                "database_name": rule.database_name(),
                "mode": "read",
                "configuration_id": rule.configuration_id(),
                "sql_configuration": {
                    "host": rule.host(),
                    "port": rule.port(),
                    "username": rule.username(),
                    "password": rule.password(),
                },
                "policy_digest": rule.policy_digest(),
                "binding_digest": rule.binding_digest(),
            }]
        })
    }

    #[test]
    fn parse_db_action_snapshot_verifies_application_version_and_project_scope() {
        let yaml = r#"
state:
  res:
    type: dict
entry_point: q
nodes:
  - id: q
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT 1"
    result:
      mode: rows
    output: [res]
    transition: END
"#;
        let def = PipelineDefinition::from_yaml(yaml).expect("valid pipeline");
        let snapshot_val = signed_snapshot_json(7, 31, 41);

        let mut matching_app = Map::new();
        let text = |n: u128| format!("00000000-0000-0000-0000-{n:012}");
        matching_app.insert("id".to_owned(), serde_json::json!(text(31)));
        matching_app.insert("version_id".to_owned(), serde_json::json!(text(41)));
        matching_app.insert("project_id".to_owned(), serde_json::json!(text(7)));
        matching_app.insert(
            "version_details".to_owned(),
            serde_json::json!({ "id": text(41), "db_action_snapshot": snapshot_val }),
        );
        let parsed = parse_db_action_snapshot(&def, &matching_app)
            .expect("matching scope snapshot must be admitted")
            .expect("snapshot present");
        assert_eq!(parsed.project_id(), ProjectId::from_test_number(7));
        assert_eq!(parsed.application_id(), guid::<ApplicationId>(31));
        assert_eq!(parsed.version_id(), guid::<ApplicationVersionId>(41));

        // Mismatched application_id, version_id, or project_id fails closed.
        for (field, bad_val) in [
            ("id", serde_json::json!(text(999))),
            ("version_id", serde_json::json!(text(888))),
            ("project_id", serde_json::json!(text(777))),
        ] {
            let mut bad_app = matching_app.clone();
            bad_app.insert(field.to_owned(), bad_val);
            let err = parse_db_action_snapshot(&def, &bad_app)
                .expect_err("scope mismatch must fail closed");
            assert_eq!(
                err.cause()
                    .map(elitea_agent_runtime::assembly_error::NativeAgentAssemblyCause::code),
                Some("graph.pipeline.db_action_snapshot_invalid")
            );
        }
    }
}
