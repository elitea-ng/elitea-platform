//! Invocation-scoped facade for Elitea platform data-plane capabilities.
//!
//! Models are deliberately outside this facade. The first platform operation
//! resolves an exact nested application/version through the live execution
//! claim; future artifact read/write grants belong here as additional typed
//! capabilities rather than being hidden inside toolkits or model clients.

use elitea_object_ids::{ApplicationId, ApplicationVersionId};
use std::sync::Arc;
use std::time::Duration;

use crate::protocol::control::ClaimBoundRuntimeContextAuthority;

use super::runtime_context::{
    AgentMemoryForgetRequest, AgentMemoryForgotten, AgentMemoryRecallRequest, AgentMemoryRecalled,
    AgentMemoryRememberRequest, AgentMemoryRemembered, ArtifactDeleteOutcome,
    ArtifactDeleteRequest, ArtifactListOutcome, ArtifactListRequest, ArtifactReadOutcome,
    ArtifactReadRequest, ArtifactWriteOutcome, ArtifactWriteRequest, ClaimScopedEliteaContext,
    DiscoveryCallAnswer, DiscoveryCallRequest, HandFloorRequest, HttpActionRpcError,
    HttpActionRpcResponse, MarketplaceWorkforceRequest, ProjectContextWriteOutcome,
    ProjectContextWriteRequest, ProposeAgentRequest, ProposeDismissalRequest,
    RuntimeApplicationVersion, RuntimeAttachmentObject, RuntimeContextClient, RuntimeContextError,
    SkillWriteOutcome, SkillWriteRequest, WebhookGrantUseAnswer, WebhookGrantUseRequest,
};

/// Shared platform transport facade. Invocation authority is always supplied
/// separately and remains non-cloneable.
pub(crate) struct PlatformClient {
    runtime_context: Arc<RuntimeContextClient>,
}

impl PlatformClient {
    #[must_use]
    pub(crate) const fn new(runtime_context: Arc<RuntimeContextClient>) -> Self {
        Self { runtime_context }
    }

    /// Redeem the accepted execution actor for model/provider calls.
    pub(crate) async fn redeem_elitea_context(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
    ) -> Result<ClaimScopedEliteaContext, RuntimeContextError> {
        self.runtime_context.redeem(authority).await
    }

    /// Redeem the credential of one bound tool invocation of a governed run.
    pub(crate) async fn redeem_credential(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        invocation: elitea_agent_runtime::toolkits::governed::BoundToolInvocation,
    ) -> Result<
        elitea_agent_runtime::toolkits::governed::RedeemOutcome,
        elitea_agent_runtime::toolkits::governed::RedeemFailure,
    > {
        self.runtime_context
            .redeem_credential(authority, invocation)
            .await
    }

    /// Execute one HTTP Request pipeline node invocation (`ExecuteHTTPAction`)
    /// through the live execution claim.
    pub(crate) async fn execute_http_action(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        invocation: &elitea_agent_runtime::graph::http_action::HttpActionInvocationV3,
        call_timeout: Duration,
    ) -> Result<HttpActionRpcResponse, HttpActionRpcError> {
        self.runtime_context
            .execute_http_action(authority, invocation, call_timeout)
            .await
    }

    /// Register one claim-bound saved-child scope (`RegisterSavedChildScope`, 0152).
    pub(crate) async fn register_saved_child_scope(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        registration_json: Vec<u8>,
        call_timeout: Duration,
    ) -> Result<crate::agents::pipeline::saved_child_http::SavedChildScopeRef, HttpActionRpcError>
    {
        self.runtime_context
            .register_saved_child_scope(authority, registration_json, call_timeout)
            .await
    }

    /// Resolve one exact child application/version using the live claim.
    ///
    /// Main serves the frozen, claim-materialized definition on the private
    /// mTLS content route (`PostApplicationVersion`,
    /// `internal/infra/storage/content_server.go`), and this is the only way
    /// the runtime reads a nested application: there is deliberately no
    /// fallback to a mutable public read, so a child either resolves under the
    /// live claim or the turn fails with a stated reason. A claim that was
    /// accepted for a version main no longer has comes back as a TERMINAL
    /// `RuntimeContextError::NotFound`, not a retryable dependency failure.
    pub(crate) async fn resolve_application_version(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        application_id: ApplicationId,
        version_id: ApplicationVersionId,
    ) -> Result<RuntimeApplicationVersion, RuntimeContextError> {
        self.runtime_context
            .load_application_version(authority, application_id, version_id)
            .await
    }

    /// Read one of this turn's attached documents using the live claim.
    ///
    /// Main serves it from the same private mTLS content route family and
    /// authorizes on the claim's own project AND conversation
    /// (`PostAttachmentObject`), so this facade passes the reference through
    /// unchanged and adds no scope of its own — there is nothing here that
    /// could widen what the claim already permits.
    ///
    /// Unlike `resolve_application_version`, a failure of this call is NOT a
    /// failure of the turn. Its caller (`agents::attachments`) treats every
    /// error as "unreadable", announces the file by name and continues, which
    /// is the legacy runtime's own rule for a file the platform cannot read
    /// (`rpc/chat_all.py:384-386`).
    pub(crate) async fn read_attachment_object(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        bucket: &str,
        name: &str,
    ) -> Result<RuntimeAttachmentObject, RuntimeContextError> {
        self.runtime_context
            .load_attachment_object(authority, bucket, name)
            .await
    }

    /// Create or update one Skill from the conversation (#940 A8).
    ///
    /// This is the facade's first WRITE, and it is deliberately as narrow as
    /// the reads above: the authority stays non-cloneable and separate, the
    /// project is main's to resolve from the claim, and this method adds no
    /// scope of its own.
    ///
    /// A failure here is NOT a failure of the turn. Its caller (the
    /// `skills_builder` tool) turns every error into a tool RESULT the model
    /// reads and can act on — the same rule `read_attachment_object` follows
    /// and for a stronger reason: the conversation that composed the skill is
    /// the expensive thing, and killing the turn discards it.
    pub(crate) async fn write_skill(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &SkillWriteRequest,
    ) -> Result<SkillWriteOutcome, RuntimeContextError> {
        self.runtime_context.write_skill(authority, request).await
    }

    /// Write the claimed project's Project Context (#940 A8). Twin of
    /// `write_skill` above, same non-fatal error contract.
    pub(crate) async fn write_project_context(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ProjectContextWriteRequest,
    ) -> Result<ProjectContextWriteOutcome, RuntimeContextError> {
        self.runtime_context
            .write_project_context(authority, request)
            .await
    }

    /// The agent memory tools (#1607): remember, recall and forget, under
    /// the same non-fatal error contract as the builder writes above.
    pub(crate) async fn remember_agent_memory(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &AgentMemoryRememberRequest,
    ) -> Result<AgentMemoryRemembered, RuntimeContextError> {
        self.runtime_context
            .remember_agent_memory(authority, request)
            .await
    }

    pub(crate) async fn recall_agent_memory(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &AgentMemoryRecallRequest,
    ) -> Result<AgentMemoryRecalled, RuntimeContextError> {
        self.runtime_context
            .recall_agent_memory(authority, request)
            .await
    }

    pub(crate) async fn forget_agent_memory(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &AgentMemoryForgetRequest,
    ) -> Result<AgentMemoryForgotten, RuntimeContextError> {
        self.runtime_context
            .forget_agent_memory(authority, request)
            .await
    }

    /// The check of one call that a webhook grant names (ADR-0069 decision
    /// 14.2a). An error is the caller's "ask", never a yes.
    pub(crate) async fn use_webhook_grant(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &WebhookGrantUseRequest,
    ) -> Result<WebhookGrantUseAnswer, RuntimeContextError> {
        self.runtime_context
            .use_webhook_grant(authority, request)
            .await
    }

    /// The check of one call of a tool that the model found itself (ADR-0080,
    /// #5040). An error is never a yes.
    pub(crate) async fn check_discovery_call(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &DiscoveryCallRequest<'_>,
    ) -> Result<DiscoveryCallAnswer, RuntimeContextError> {
        self.runtime_context
            .check_discovery_call(authority, request)
            .await
    }

    /// The `hand_floor` tool (ADR-0050 decision 11, #1611), under the same
    /// non-fatal error contract as the agent memory tools.
    pub(crate) async fn hand_floor(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &HandFloorRequest,
    ) -> Result<serde_json::Value, RuntimeContextError> {
        self.runtime_context.hand_floor(authority, request).await
    }

    /// Ask Main to admit one wait of the claimed run (`wait_for_ci`, ADR-0045
    /// Amendment 1).
    pub(crate) async fn admit_external_wait(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &elitea_agent_runtime::host::ExternalWaitRequest,
    ) -> Result<elitea_agent_runtime::host::ExternalWaitOutcome, RuntimeContextError> {
        self.runtime_context
            .admit_external_wait(authority, request)
            .await
    }

    /// The `propose_agent` tool (ADR-0050 decision 5a, #1615), under the same
    /// non-fatal error contract as `hand_floor`.
    pub(crate) async fn propose_agent(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ProposeAgentRequest,
    ) -> Result<serde_json::Value, RuntimeContextError> {
        self.runtime_context.propose_agent(authority, request).await
    }

    /// The `propose_dismissal` tool (ADR-0050 decision 5l, #1616), under the
    /// same non-fatal error contract as `propose_agent`.
    pub(crate) async fn propose_dismissal(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ProposeDismissalRequest,
    ) -> Result<serde_json::Value, RuntimeContextError> {
        self.runtime_context
            .propose_dismissal(authority, request)
            .await
    }

    /// A workforce manager's Marketplace tool (ADR-0051 decision 6, #1632),
    /// under the same non-fatal error contract as `propose_dismissal`.
    pub(crate) async fn marketplace_workforce(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &MarketplaceWorkforceRequest,
    ) -> Result<serde_json::Value, RuntimeContextError> {
        self.runtime_context
            .marketplace_workforce(authority, request)
            .await
    }

    /// The `artifact` toolkit family's four operations (#906) — the artifact
    /// read/write grants this facade's own header called for from the start.
    ///
    /// They are exactly as narrow as everything above: the authority stays
    /// non-cloneable and separate, the project is main's to resolve from the
    /// claim, the per-bucket access list is main's to apply to the claim's
    /// actor, and this facade adds no scope of its own.
    ///
    /// A failure is NOT a failure of the turn. The family's tools turn every
    /// error into a tool RESULT the model reads and can act on, the same rule
    /// the builder writes follow.
    pub(crate) async fn list_artifacts(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ArtifactListRequest,
    ) -> Result<ArtifactListOutcome, RuntimeContextError> {
        self.runtime_context
            .list_artifacts(authority, request)
            .await
    }

    pub(crate) async fn read_artifact(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ArtifactReadRequest,
    ) -> Result<ArtifactReadOutcome, RuntimeContextError> {
        self.runtime_context.read_artifact(authority, request).await
    }

    pub(crate) async fn write_artifact(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ArtifactWriteRequest,
    ) -> Result<ArtifactWriteOutcome, RuntimeContextError> {
        self.runtime_context
            .write_artifact(authority, request)
            .await
    }

    pub(crate) async fn delete_artifact(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ArtifactDeleteRequest,
    ) -> Result<ArtifactDeleteOutcome, RuntimeContextError> {
        self.runtime_context
            .delete_artifact(authority, request)
            .await
    }
}
