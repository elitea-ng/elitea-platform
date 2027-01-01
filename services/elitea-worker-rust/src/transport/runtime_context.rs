//! Post-authorization, claim-bound Elitea runtime-context redemption.
//!
//! The Rust worker permits execution-actor PAT redemption only after it has
//! crossed `AuthorizeInvocation`. Main currently validates the live claim,
//! fence, desired state and project but does not independently inspect the
//! invocation-state transition for this endpoint. This transport owns one
//! bounded mTLS gRPC attempt and accepts only the opaque authority minted by
//! the worker's durable transition. Response bodies, fence tokens and PATs
//! never enter an error message or tracing field.

#![allow(dead_code)] // Production provider assembly remains capability-disabled.

use std::fmt;
use std::time::Duration;

use elitea_agent_runtime::toolkits::governed::{
    BoundToolInvocation, CredentialEnvelope, CredentialRedeemDenial, EnvelopeKind, RedeemFailure,
    RedeemOutcome,
};
use elitea_object_ids::{ApplicationId, ApplicationVersionId, ParticipantId, ProjectId, ToolkitId};
use serde::{Deserialize, Deserializer};
use serde_json::{Map, Value};
use tokio::time::timeout;
use tonic::transport::{Certificate, ClientTlsConfig, Endpoint, Identity};
use tonic::{Code, Status};
use zeroize::Zeroizing;

use super::input_content::{
    ContentRpc, channel_transport, claim_request, content_rpc, content_scope, is_transport_status,
};
use crate::browser_run::context::{BrowserRuntimeContext, RUNTIME_CONTEXT_FIELD as BROWSER_FIELD};
use crate::protocol::control::{
    ClaimBoundRuntimeContextAuthority, RuntimeContextRedemptionBinding,
};
use crate::protocol::elitea::runtime::v1::{
    AdmitExternalWaitRequestV1, CheckDiscoveryCallRequestV1, ExternalWaitAdmissionOutcomeV1,
    ForgetAgentMemoryRequestV1, HandFloorRequestV1, MarketplaceWorkforceRequestV1,
    ProposeAgentRequestV1, ProposeDismissalRequestV1, RecallAgentMemoryRequestV1,
    RememberAgentMemoryRequestV1, UseWebhookGrantRequestV1,
};
use crate::protocol::elitea::runtime::v1::{
    BoundToolInvocationV1, CredentialEnvelopeKindV1, DigestAlgorithmV1, DigestV1,
    RedeemCredentialRequestV1, RedeemCredentialResponseV1, redeem_credential_response_v1,
};
use crate::protocol::elitea::runtime::v1::{
    DeleteArtifactRequestV1, ExecuteHttpActionRequestV1, GetApplicationVersionRequestV1,
    GetAttachmentObjectRequestV1, GetEliteaClientTokenRequestV1, ListArtifactsRequestV1,
    ReadArtifactRequestV1, RegisterSavedChildScopeRequestV1, RuntimeContentScopeV1,
    WriteArtifactRequestV1, WriteProjectContextRequestV1, WriteSkillRequestV1,
    get_attachment_object_response_v1::Outcome,
};
use crate::workspace_run::context::{
    RUNTIME_CONTEXT_FIELD as WORKSPACE_FIELD, WorkspaceRuntimeContext,
};

const TOKEN_CONTEXT_SCHEMA: &str = "elitea.runtime.elitea-client-token.v1";
const APPLICATION_VERSION_SCHEMA: &str = "elitea.runtime.application-version.v1";
/// v1 served raw UTF-8 bytes only; v2 serves EXTRACTED text with its unit
/// map (`RuntimeAttachmentObjectSchemaVersion`,
/// `services/elitea-main/internal/infra/storage/runtime_attachment_object.go`).
/// Both are accepted so that this worker can run against a main that has not
/// been upgraded yet.
const ATTACHMENT_OBJECT_SCHEMA_V1: &str = "elitea.runtime.attachment-object.v1";
const ATTACHMENT_OBJECT_SCHEMA_V2: &str = "elitea.runtime.attachment-object.v2";
/// The refusal reasons main may send, as `'static` strings so that a
/// `RuntimeContextError::Rejected` can carry one. Anything else is reported
/// as `unreadable`.
const ATTACHMENT_UNREADABLE_REASONS: [&str; 9] = [
    // Main is still extracting a large file. A read of the same file after
    // the extraction is filed (a regenerate, or the file attached again)
    // gets its text; a message without the file does not read it.
    "processing",
    "empty",
    "too_large",
    "unsupported_format",
    "encrypted",
    "malformed",
    "unsafe_structure",
    "no_text",
    "timeout",
];
/// The unit kinds main's extractor produces (`extract.UnitKind`).
const ATTACHMENT_UNIT_KINDS: [&str; 5] = ["page", "slide", "sheet", "section", "part"];
const MAX_ATTACHMENT_UNIT_LABEL_BYTES: usize = 512;
const SKILL_WRITE_SCHEMA: &str = "elitea.runtime.skill-write.v1";
const PROJECT_CONTEXT_WRITE_SCHEMA: &str = "elitea.runtime.project-context-write.v1";
/// The agent memory tools' three schemas (ADR-0050 decision 1b, #1607),
/// `services/elitea-main/internal/infra/storage/runtime_agent_memory.go`.
const AGENT_MEMORY_REMEMBER_SCHEMA: &str = "elitea.runtime.agent-memory-remember.v1";
const AGENT_MEMORY_RECALL_SCHEMA: &str = "elitea.runtime.agent-memory-recall.v1";
const AGENT_MEMORY_FORGET_SCHEMA: &str = "elitea.runtime.agent-memory-forget.v1";
/// The turn-taking hand-off's schema (ADR-0050 decision 11, #1611).
const HAND_FLOOR_SCHEMA: &str = "elitea.runtime.hand-floor.v1";
const WEBHOOK_GRANT_USE_SCHEMA: &str = "elitea.runtime.webhook-grant-use.v1";
const DISCOVERY_CLEARANCE_SCHEMA: &str = "elitea.runtime.discovery-clearance.v1";
const EXTERNAL_WAIT_AUTHORITY_MALFORMED: &str = "the wait admission authority is malformed";
/// The bound of an admission's tool result (ADR-0045 A1.1: the ledger's bound
/// on a decision).
const MAX_EXTERNAL_WAIT_RESULT_BYTES: usize = 8 * 1_024;

/// A wait id Main minted: a hyphenated UUID, never free text.
fn valid_wait_id(value: &str) -> bool {
    value.len() == 36
        && value.bytes().enumerate().all(|(index, byte)| match index {
            8 | 13 | 18 | 23 => byte == b'-',
            _ => byte.is_ascii_hexdigit(),
        })
}
const PROPOSE_AGENT_SCHEMA: &str = "elitea.runtime.propose-agent.v1";
/// The workforce manager's propose-dismissal answer (ADR-0050 decision 5l, #1616).
const PROPOSE_DISMISSAL_SCHEMA: &str = "elitea.runtime.propose-dismissal.v1";
/// The workforce manager's Marketplace tools' answer (ADR-0051 decision 6, #1632).
const MARKETPLACE_WORKFORCE_SCHEMA: &str = "elitea.runtime.marketplace-workforce.v1";
/// Main's own request ceiling for the Marketplace tools
/// (`maxRuntimeMarketplaceWorkforceRequestBytes`): a hire proposal carries a
/// 4096-byte rationale and up to 32 binding hints.
const MAX_MARKETPLACE_WORKFORCE_REQUEST_BYTES: usize = 16 * 1_024;
/// Main's own request ceiling for the three (`maxRuntimeAgentMemoryRequestBytes`).
const MAX_AGENT_MEMORY_REQUEST_BYTES: usize = 8 * 1_024;
/// Main's own request ceiling for `propose_agent`
/// (`maxRuntimeProposeAgentRequestBytes`): a proposal carries instructions
/// up to 16 KiB, a 4 KiB rationale, a 2 KiB soul and memory seeds, so the
/// agent memory ceiling would refuse valid proposals.
const MAX_PROPOSE_AGENT_REQUEST_BYTES: usize = 32 * 1_024;
/// The `artifact` toolkit family's four schemas (#906).
const ARTIFACT_LIST_SCHEMA: &str = "elitea.runtime.artifact-list.v1";
const ARTIFACT_READ_SCHEMA: &str = "elitea.runtime.artifact-read.v1";
const ARTIFACT_WRITE_SCHEMA: &str = "elitea.runtime.artifact-write.v1";
const ARTIFACT_DELETE_SCHEMA: &str = "elitea.runtime.artifact-delete.v1";
/// The artifact REQUEST ceiling, enforced here before a request is sent.
///
/// Main refuses a larger body with 413 and an over-cap document with 422
/// (`maxRuntimeArtifactRequestBytes` / `maxRuntimeArtifactWriteChars`,
/// `services/elitea-main/internal/infra/storage/runtime_artifact_object.go`).
/// Checking here is not redundant for the reason `MAX_BUILDER_REQUEST_BYTES`
/// gives: a request that cannot be accepted should not spend the turn's
/// deadline crossing the network to be told so.
const MAX_ARTIFACT_REQUEST_BYTES: usize = 512 * 1_024;
/// The artifact ENVELOPE's ceiling, which is not the file's.
///
/// Main serves at most `200_000` CHARACTERS of file content and caps the JSON
/// envelope at 2 MiB (`maxRuntimeArtifactReadChars` /
/// `maxRuntimeArtifactResponseBytes`), because the content travels as a JSON
/// string and a control-character-dense file escapes to six characters per
/// byte. This side has to admit the envelope main is willing to send, so it is
/// the larger of the two numbers that appears here.
const MAX_ARTIFACT_OBJECT_BYTES: usize = 2 * 1_024 * 1_024;
/// The two builder WRITE bodies' own ceiling, enforced on this side before a
/// request is sent.
///
/// Main refuses anything larger with 413 and the individual field caps with 422
/// (`maxRuntimeBuilderRequestBytes`,
/// `services/elitea-main/internal/infra/storage/runtime_entity_builder.go`).
/// Checking here too is not redundant: a request that cannot possibly be
/// accepted should not spend the turn's deadline crossing the network to be
/// told so, and the tool can answer the model with something it can act on
/// (write less) instead of a transport failure.
const MAX_BUILDER_REQUEST_BYTES: usize = 64 * 1_024;
const MAX_SAFE_TEXT_BYTES: usize = 256;
const MAX_ORIGIN_BYTES: usize = 2_048;
const MAX_TOKEN_CONTEXT_BYTES: usize = 32 * 1_024;
const MAX_APPLICATION_VERSION_BYTES: usize = 1_024 * 1_024;
/// The attachment ENVELOPE's ceiling, which is not the text's.
///
/// Main serves at most 2 MiB of extracted text per attachment and caps the
/// JSON envelope at 6 MiB (`maxRuntimeAttachmentServedTextBytes` /
/// `maxRuntimeAttachmentObjectResponseBytes` in
/// `services/elitea-main/internal/infra/storage/runtime_attachment_object.go`):
/// the text has no control characters but newline and tab and is encoded
/// without HTML escaping, so it at most doubles, and the unit map adds under
/// 1.5 MiB. This side has to admit the envelope main is willing to send.
pub(crate) const MAX_ATTACHMENT_OBJECT_BYTES: usize = 6 * 1_024 * 1_024;
const MAX_TOKEN_BYTES: usize = 16 * 1_024;
const MAX_RUNTIME_CONTEXT_DEADLINE: Duration = Duration::from_mins(5);
const INTERNAL_RUN_TOKEN_FIELD: &str = "internal-run-token";
/// The console assistant's grant credential (`eag1.`), served only for a turn
/// of the assistant's hidden project over this authenticated channel.
const CONSOLE_ASSISTANT_GRANT_FIELD: &str = "console-assistant-grant";
/// The optional runtime-context fields this worker reads (Main's
/// `accept_fields`): `workspace` (ADR-0034), `browser` (ADR-0049), and
/// `internal-run-token` (`eio1.` internal OBO). The `secrets-header-value`
/// field is not read by this worker, so it is not asked for.
const ACCEPT_FIELDS: [&str; 4] = [
    WORKSPACE_FIELD,
    BROWSER_FIELD,
    INTERNAL_RUN_TOKEN_FIELD,
    CONSOLE_ASSISTANT_GRANT_FIELD,
];

/// Immutable policy for the dedicated runtime-context channel.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct RuntimeContextConfig {
    pub(crate) origin: String,
    pub(crate) deadline: Duration,
    pub(crate) max_response_bytes: usize,
    pub(crate) max_application_response_bytes: usize,
    pub(crate) max_attachment_response_bytes: usize,
    /// The artifact family's own envelope ceiling. It is a separate field
    /// rather than a reuse of the attachment one because the two carry
    /// different documents with different caps, and one number that covered
    /// both would be the larger of them applied to the smaller — which is a
    /// cap that no longer bounds what it was written for.
    pub(crate) max_artifact_response_bytes: usize,
}

impl RuntimeContextConfig {
    fn validate(&self) -> Result<String, RuntimeContextError> {
        let origin = canonical_https_origin(&self.origin)?;
        if self.deadline.is_zero()
            || self.deadline > MAX_RUNTIME_CONTEXT_DEADLINE
            || self.max_response_bytes == 0
            || self.max_response_bytes > MAX_TOKEN_CONTEXT_BYTES
            || self.max_application_response_bytes == 0
            || self.max_application_response_bytes > MAX_APPLICATION_VERSION_BYTES
            || self.max_attachment_response_bytes == 0
            || self.max_attachment_response_bytes > MAX_ATTACHMENT_OBJECT_BYTES
            || self.max_artifact_response_bytes == 0
            || self.max_artifact_response_bytes > MAX_ARTIFACT_OBJECT_BYTES
        {
            return Err(RuntimeContextError::InvalidConfiguration(
                "the runtime context configuration is malformed",
            ));
        }
        Ok(origin)
    }
}

/// Stable, data-free runtime-context failure.
pub(crate) enum RuntimeContextError {
    InvalidConfiguration(&'static str),
    InvalidResponse(&'static str),
    ResourceExhausted(&'static str),
    AuthorizationFailed(&'static str),
    /// The claim was accepted and the referenced resource does not exist.
    ///
    /// Main answers 404 rather than 403 for a stale nested application/version
    /// precisely so a deleted reference stays distinguishable from a rejected
    /// claim (`internal/infra/storage/content_server.go`). It is TERMINAL on
    /// this side for the same reason: a version that is gone does not come
    /// back, so a retry only spends the turn's budget on a failure whose
    /// reason is already known.
    NotFound(&'static str),
    /// The claim was accepted and the DOCUMENT cannot be stored as written.
    ///
    /// Only the two builder WRITE routes produce this (main answers 422). It is
    /// terminal and deliberately distinct from `NotFound`: the reference is
    /// fine, the content is not, so the caller's honest move is to tell the
    /// model what it wrote is too large or empty and let it write again —
    /// retrying the identical body would fail identically.
    ///
    /// The attachment READ route produces it too, for a stored file main has no
    /// text for (main answers 422 with a reason). The message is then that
    /// reason code — see `rejection_reason`.
    Rejected(&'static str),
    DependencyUnavailable(&'static str),
    Transport(RuntimeContextTransportError),
    Timeout(&'static str),
}

impl RuntimeContextError {
    #[must_use]
    pub(crate) const fn code(&self) -> &'static str {
        match self {
            Self::InvalidConfiguration(_) => "runtime_context.invalid_configuration",
            Self::InvalidResponse(_) => "runtime_context.invalid_response",
            Self::ResourceExhausted(_) => "runtime_context.resource_exhausted",
            Self::AuthorizationFailed(_) => "runtime_context.authorization_failed",
            Self::NotFound(_) => "runtime_context.not_found",
            Self::Rejected(_) => "runtime_context.rejected",
            Self::DependencyUnavailable(_) | Self::Transport(_) => {
                "runtime_context.dependency_unavailable"
            }
            Self::Timeout(_) => "runtime_context.timeout",
        }
    }

    /// The reason code of a `Rejected` error, for the attachment read route.
    #[must_use]
    pub(crate) const fn rejection_reason(&self) -> Option<&'static str> {
        match self {
            Self::Rejected(reason) => Some(reason),
            _ => None,
        }
    }

    #[must_use]
    pub(crate) const fn retryable(&self) -> bool {
        matches!(
            self,
            Self::DependencyUnavailable(_) | Self::Transport(_) | Self::Timeout(_)
        )
    }
}

impl fmt::Debug for RuntimeContextError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("RuntimeContextError")
            .field("code", &self.code())
            .finish_non_exhaustive()
    }
}

impl fmt::Display for RuntimeContextError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfiguration(message)
            | Self::InvalidResponse(message)
            | Self::ResourceExhausted(message)
            | Self::AuthorizationFailed(message)
            | Self::NotFound(message)
            | Self::Rejected(message)
            | Self::DependencyUnavailable(message)
            | Self::Timeout(message) => formatter.write_str(message),
            Self::Transport(error) => error.fmt(formatter),
        }
    }
}

impl std::error::Error for RuntimeContextError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Transport(error) => Some(error),
            _ => None,
        }
    }
}

/// Redacted transport failure below response validation.
pub(crate) enum RuntimeContextTransportError {
    Unavailable,
    Tonic(tonic::transport::Error),
    /// A call the channel failed; the status keeps its source chain.
    Status(Box<Status>),
}

impl fmt::Debug for RuntimeContextTransportError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("RuntimeContextTransportError(..)")
    }
}

impl fmt::Display for RuntimeContextTransportError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("the runtime context service is unavailable")
    }
}

impl std::error::Error for RuntimeContextTransportError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Unavailable => None,
            Self::Tonic(error) => Some(error),
            Self::Status(status) => Some(status.as_ref()),
        }
    }
}

/// One ephemeral SDK/model credential scoped to the accepted actor.
///
/// The PAT is erased on drop. The value deliberately exposes no formatting,
/// serialization or cloning surface; the model facade will
/// consume it directly when building bounded request headers.
pub(crate) struct ClaimScopedEliteaContext {
    project_id: ProjectId,
    token: Zeroizing<String>,
    execution_id: String,
    /// ADR-0034: present only for a cloud turn of a handed-off thread.
    workspace: Option<WorkspaceRuntimeContext>,
    /// ADR-0049: present only when the project allows the cloud browser.
    browser: Option<BrowserRuntimeContext>,
    /// Claim-bound `eio1.` internal OBO token, erased on drop.
    internal_run_token: Option<Zeroizing<String>>,
    /// The console assistant's grant credential, erased on drop. Present only
    /// for a turn of the assistant's hidden project.
    console_assistant_grant: Option<Zeroizing<String>>,
}

impl ClaimScopedEliteaContext {
    /// Mint one bounded model-request credential from this invocation owner.
    ///
    /// Parent and nested agents share the same accepted actor, but each ADK
    /// model instance owns its own zeroizing header value and turn budget. The
    /// authority itself remains non-cloneable and cannot outlive assembly.
    pub(crate) fn model_facade_token(&self) -> Zeroizing<String> {
        Zeroizing::new(self.token.to_string())
    }

    #[must_use]
    pub(crate) const fn resource_project_id(&self) -> ProjectId {
        self.project_id
    }

    /// The execution this claim was redeemed for (issue 875). The model
    /// gateway sends this as `X-Elitea-Execution-Id` so the gateway's request
    /// log can attribute LLM cost per execution.
    #[must_use]
    pub(crate) fn execution_id(&self) -> &str {
        self.execution_id.as_str()
    }

    /// The handed-off thread this turn runs in (ADR-0034), if any.
    #[must_use]
    pub(crate) const fn workspace(&self) -> Option<&WorkspaceRuntimeContext> {
        self.workspace.as_ref()
    }

    /// The cloud browser of this run (ADR-0049), if the project allows it.
    #[must_use]
    pub(crate) const fn browser(&self) -> Option<&BrowserRuntimeContext> {
        self.browser.as_ref()
    }

    /// Claim-bound `eio1.` internal OBO token for internal MCP calls, if minted.
    #[must_use]
    pub(crate) fn internal_run_token(&self) -> Option<elitea_platform_rpc::InternalRunToken> {
        self.internal_run_token
            .as_deref()
            .and_then(|token| elitea_platform_rpc::InternalRunToken::new(token.as_str()))
    }

    /// The console assistant's grant credential, if this run is a turn of the
    /// console assistant. The model never sees it.
    #[must_use]
    pub(crate) fn console_assistant_grant(&self) -> Option<elitea_platform_rpc::AdminGrant> {
        self.console_assistant_grant
            .as_deref()
            .and_then(|credential| elitea_platform_rpc::AdminGrant::new(credential.as_str()))
    }

    #[cfg(test)]
    pub(super) const fn project_id(&self) -> ProjectId {
        self.project_id
    }

    #[cfg(test)]
    pub(super) fn token(&self) -> &str {
        self.token.as_str()
    }

    #[cfg(test)]
    pub(crate) fn fixture(project_number: u128, token: &str) -> Self {
        Self::fixture_with_execution_id(project_number, token, "0123456789abcdef0123456789abcdef")
    }

    #[cfg(test)]
    pub(crate) fn with_workspace(mut self, workspace: WorkspaceRuntimeContext) -> Self {
        self.workspace = Some(workspace);
        self
    }

    #[cfg(test)]
    pub(crate) fn with_console_assistant_grant(mut self, credential: &str) -> Self {
        self.console_assistant_grant = Some(Zeroizing::new(credential.to_owned()));
        self
    }

    #[cfg(test)]
    pub(crate) fn with_browser(mut self, browser: BrowserRuntimeContext) -> Self {
        self.browser = Some(browser);
        self
    }

    #[cfg(test)]
    pub(super) fn fixture_with_execution_id(
        project_number: u128,
        token: &str,
        execution_id: &str,
    ) -> Self {
        Self {
            project_id: ProjectId::from_test_number(project_number),
            token: Zeroizing::new(token.to_owned()),
            execution_id: execution_id.to_owned(),
            workspace: None,
            browser: None,
            internal_run_token: None,
            console_assistant_grant: None,
        }
    }
}

/// One-attempt origin-bound runtime-context client.
pub(crate) struct RuntimeContextClient {
    rpc: ContentRpc,
    config: RuntimeContextConfig,
}

impl RuntimeContextClient {
    /// Connect one dedicated mTLS channel from the validated origin.
    pub(crate) async fn connect(
        mut config: RuntimeContextConfig,
        private_ca: Certificate,
        client_identity: Identity,
    ) -> Result<Self, RuntimeContextError> {
        let origin = config.validate()?;
        let tls = ClientTlsConfig::new()
            .ca_certificate(private_ca)
            .identity(client_identity);
        let endpoint = Endpoint::from_shared(origin.clone())
            .map(crate::transport::keepalive::with_keepalive)
            .and_then(|endpoint| endpoint.tls_config(tls))
            .map_err(RuntimeContextTransportError::Tonic)
            .map_err(RuntimeContextError::Transport)?;
        let channel = timeout(config.deadline, endpoint.connect())
            .await
            .map_err(|_| RuntimeContextError::Timeout("the runtime context connection timed out"))?
            .map_err(RuntimeContextTransportError::Tonic)
            .map_err(RuntimeContextError::Transport)?;
        config.origin = origin;
        Ok(Self {
            rpc: content_rpc(channel_transport(channel)),
            config,
        })
    }

    /// A client over an in-process content service.
    #[cfg(test)]
    pub(crate) fn with_rpc(
        fake: impl super::input_content::content_fake::ContentFake,
        mut config: RuntimeContextConfig,
    ) -> Result<Self, RuntimeContextError> {
        config.origin = config.validate()?;
        Ok(Self {
            rpc: content_rpc(super::input_content::content_fake::in_process(fake)),
            config,
        })
    }

    /// A fresh handle on the shared channel for one call.
    fn rpc(&self) -> ContentRpc {
        self.rpc.clone()
    }

    /// Redeem one ephemeral actor PAT from the exact authorized claim.
    pub(crate) async fn redeem(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
    ) -> Result<ClaimScopedEliteaContext, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            GetEliteaClientTokenRequestV1 {
                scope: Some(scope(&binding)),
                accept_fields: ACCEPT_FIELDS.map(str::to_owned).to_vec(),
            },
            "the runtime context request authority is malformed",
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .get_elitea_client_token(request)
                .await
                .map_err(|status| context_status(status, None))?
                .into_inner()
                .context_json;
            redeem_response(
                &bounded_document(body, self.config.max_response_bytes)?,
                &binding,
            )
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the runtime context request timed out"))?
    }

    /// Redeem the credential for ONE bound tool invocation of a governed run
    /// (ADR-0039 decision 10, #1118/#1120), under the live claim and fence
    /// and the command's security context digest.
    ///
    /// A policy refusal is a [`RedeemOutcome::Denial`] with its stable code;
    /// only transport and binding failures are a [`RedeemFailure`]. The
    /// envelope is converted straight into the runtime's redacted type: no
    /// material reaches an error, a log or this client.
    pub(crate) async fn redeem_credential(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        invocation: BoundToolInvocation,
    ) -> Result<RedeemOutcome, RedeemFailure> {
        let digest = authority
            .governed_context_digest()
            .ok_or(RedeemFailure::new("governed.not_governed", false))?;
        let binding = authority.redemption_binding();
        validate_binding(&binding)
            .map_err(|_| RedeemFailure::new("governed.claim_malformed", false))?;
        let request = scoped(
            &binding,
            RedeemCredentialRequestV1 {
                scope: Some(scope(&binding)),
                invocation: Some(BoundToolInvocationV1 {
                    invocation_id: invocation.invocation_id,
                    tool_call_id: invocation.tool_call_id,
                    toolkit_id: invocation.toolkit_id.to_string(),
                    operation_id: invocation.operation_id,
                    resource_ref: invocation.resource_ref,
                    arguments_digest: Some(DigestV1 {
                        algorithm: DigestAlgorithmV1::Sha256 as i32,
                        value: invocation.arguments_digest.to_vec(),
                    }),
                    credential_reference_id: invocation.credential_reference_id,
                }),
                security_context_digest: Some(DigestV1 {
                    algorithm: DigestAlgorithmV1::Sha256 as i32,
                    value: digest.to_vec(),
                }),
            },
            "the credential redemption authority is malformed",
        )
        .map_err(|_| RedeemFailure::new("governed.claim_malformed", false))?;
        let mut rpc = self.rpc();
        let operation = async {
            let response = rpc
                .redeem_credential(request)
                .await
                .map_err(|status| redeem_status(&status))?
                .into_inner();
            credential_response(response)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RedeemFailure::new("governed.redeem_timeout", true))?
    }

    /// Load one exact child definition through the same live claim and fence.
    ///
    /// Main serves this RPC from the private content listener
    /// (`ContentServer.GetApplicationVersion` in
    /// `services/elitea-main/internal/infra/storage/content_server.go`), returning
    /// a definition already frozen by the same freeze the parent's own start
    /// applies. There is deliberately no fallback: the mutable public version
    /// endpoint and the legacy `X-SECRET` expansion path would both hand back an
    /// unfrozen document, so a missing RPC has to fail the turn rather than
    /// quietly resolve a different one.
    pub(crate) async fn load_application_version(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        application_id: ApplicationId,
        version_id: ApplicationVersionId,
    ) -> Result<RuntimeApplicationVersion, RuntimeContextError> {
        if !application_id.is_valid() || !version_id.is_valid() {
            return Err(RuntimeContextError::InvalidConfiguration(
                "the nested application identity is malformed",
            ));
        }
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            GetApplicationVersionRequestV1 {
                scope: Some(scope(&binding)),
                application_id: application_id.to_string(),
                version_id: version_id.to_string(),
            },
            "the nested application request authority is malformed",
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .get_application_version(request)
                .await
                // `FailedPrecondition` is Main's answer for a saved agent
                // that a suspension covers (no other outcome of this call
                // uses it): the definition is refused, not the claim.
                .map_err(|status| {
                    context_status(
                        status,
                        Some(RuntimeContextError::Rejected(
                            "the saved agent is suspended",
                        )),
                    )
                })?
                .into_inner()
                .version_json;
            load_application_response(
                &bounded_document(body, self.config.max_application_response_bytes)?,
                &binding,
                application_id,
                version_id,
            )
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the nested application request timed out"))?
    }

    /// Read one stored chat attachment's TEXT through the same live claim.
    ///
    /// Main serves this from the private content listener
    /// (`ContentServer.GetAttachmentObject`, backed by
    /// `services/elitea-main/internal/infra/storage/runtime_attachment_object.go`),
    /// and it authorizes on the CLAIM's own project and conversation: the
    /// `(bucket, name)` pair below only selects INSIDE them, so a key belonging
    /// to another chat is refused there rather than trusted here.
    ///
    /// `name` is the object key and it contains slashes
    /// (`{conversationUUID}/{filename}`); it travels as one message field,
    /// exactly as stored.
    pub(crate) async fn load_attachment_object(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        bucket: &str,
        name: &str,
    ) -> Result<RuntimeAttachmentObject, RuntimeContextError> {
        if !bounded_reference(bucket) || !bounded_reference(name) {
            return Err(RuntimeContextError::InvalidConfiguration(
                "the attachment reference is malformed",
            ));
        }
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            GetAttachmentObjectRequestV1 {
                scope: Some(scope(&binding)),
                bucket: bucket.to_owned(),
                name: name.to_owned(),
            },
            "the attachment request authority is malformed",
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let outcome = rpc
                .get_attachment_object(request)
                .await
                .map_err(attachment_status)?
                .into_inner()
                .outcome;
            match outcome {
                Some(Outcome::DocumentJson(body)) => load_attachment_response(
                    &bounded_document(body, self.config.max_attachment_response_bytes)?,
                    &binding,
                    bucket,
                    name,
                ),
                Some(Outcome::UnreadableReason(reason)) => Err(attachment_rejection(&reason)),
                None => Err(RuntimeContextError::InvalidResponse(
                    "the attachment response is malformed",
                )),
            }
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the attachment request timed out"))?
    }

    /// Create or update one Skill through the same live claim (#940 A8).
    ///
    /// This is a WRITE, and it is the first one on this channel. Everything the
    /// reads above rely on still holds — one bounded attempt, one origin, the
    /// claim and fence as the only authority — and the project is still main's
    /// to decide: nothing in this request names one, exactly as nothing in the
    /// attachment read does.
    ///
    /// The write is NOT retried on a transport failure here, and that is the
    /// point of leaving it to the single attempt the rest of this module makes:
    /// a retried create whose first attempt actually landed would produce a
    /// second skill with the same name, which is precisely the duplicate case
    /// the by-name selection exists to prevent.
    pub(crate) async fn write_skill(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &SkillWriteRequest,
    ) -> Result<SkillWriteOutcome, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            WriteSkillRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_builder_body(request)?,
            },
            "the skill write request authority is malformed",
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .write_skill(request)
                .await
                .map_err(|status| context_status(status, Some(builder_rejection())))?
                .into_inner()
                .response_json;
            write_skill_response(
                &bounded_document(body, self.config.max_response_bytes)?,
                &binding,
            )
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the skill write request timed out"))?
    }

    /// List one artifact bucket through the same live claim (#906).
    ///
    /// The four artifact methods below are the `artifact` toolkit family's
    /// whole transport. They keep every property the reads above have — one
    /// bounded attempt, one origin, the claim and fence as the only authority
    /// — and the project is still main's to decide: nothing in these requests
    /// names one. What main adds that the other calls do not need is the
    /// per-bucket ACCESS LIST, applied to the claim's own actor, so a bucket
    /// the person who started the turn may not touch is refused there rather
    /// than trusted here.
    pub(crate) async fn list_artifacts(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ArtifactListRequest,
    ) -> Result<ArtifactListOutcome, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            ListArtifactsRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_artifact_body(request)?,
            },
            ARTIFACT_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .list_artifacts(request)
                .await
                .map_err(artifact_status)?
                .into_inner()
                .response_json;
            artifact_list_response(&self.artifact_document(body)?, &binding)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the artifact listing timed out"))?
    }

    /// Read one artifact's TEXT through the same live claim.
    ///
    /// An over-cap file is NOT an error on this call: main answers OK with
    /// `over_limit` and the measurement, because the tool's answer to the model
    /// has to name the cap and the actual size. `FailedPrecondition` here would
    /// mean the file is not text at all.
    pub(crate) async fn read_artifact(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ArtifactReadRequest,
    ) -> Result<ArtifactReadOutcome, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let ranged = request.is_ranged();
        let request = scoped(
            &binding,
            ReadArtifactRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_artifact_body(request)?,
            },
            ARTIFACT_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .read_artifact(request)
                .await
                .map_err(artifact_status)?
                .into_inner()
                .response_json;
            artifact_read_response(&self.artifact_document(body)?, &binding, ranged)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the artifact read timed out"))?
    }

    /// Create or replace one artifact through the same live claim.
    ///
    /// Not retried on a transport failure, for the reason `write_skill` gives:
    /// a retried write whose first attempt actually landed would overwrite a
    /// file a concurrent turn may already have changed.
    pub(crate) async fn write_artifact(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ArtifactWriteRequest,
    ) -> Result<ArtifactWriteOutcome, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            WriteArtifactRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_artifact_body(request)?,
            },
            ARTIFACT_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .write_artifact(request)
                .await
                .map_err(artifact_status)?
                .into_inner()
                .response_json;
            artifact_write_response(&self.artifact_document(body)?, &binding)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the artifact write timed out"))?
    }

    /// Delete one artifact through the same live claim.
    pub(crate) async fn delete_artifact(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ArtifactDeleteRequest,
    ) -> Result<ArtifactDeleteOutcome, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            DeleteArtifactRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_artifact_body(request)?,
            },
            ARTIFACT_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .delete_artifact(request)
                .await
                .map_err(artifact_status)?
                .into_inner()
                .response_json;
            artifact_delete_response(&self.artifact_document(body)?, &binding)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the artifact delete timed out"))?
    }

    /// Write the claimed project's Project Context through the same live claim.
    pub(crate) async fn write_project_context(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ProjectContextWriteRequest,
    ) -> Result<ProjectContextWriteOutcome, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            WriteProjectContextRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_builder_body(request)?,
            },
            "the project context write request authority is malformed",
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .write_project_context(request)
                .await
                .map_err(|status| context_status(status, Some(builder_rejection())))?
                .into_inner()
                .response_json;
            write_project_context_response(
                &bounded_document(body, self.config.max_response_bytes)?,
                &binding,
            )
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| {
                RuntimeContextError::Timeout("the project context write request timed out")
            })?
    }

    /// Store one entry in the claimed run's agent's memory (#1607). Main
    /// decides the agent, the status the entry lands in and who it may be
    /// about; the request carries only the entry.
    pub(crate) async fn remember_agent_memory(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &AgentMemoryRememberRequest,
    ) -> Result<AgentMemoryRemembered, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            RememberAgentMemoryRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_agent_memory_body(request)?,
            },
            AGENT_MEMORY_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .remember_agent_memory(request)
                .await
                .map_err(|status| context_status(status, Some(agent_memory_rejection())))?
                .into_inner()
                .response_json;
            let decoded: AgentMemoryRemembered = agent_memory_response(
                &bounded_document(body, self.config.max_response_bytes)?,
                AGENT_MEMORY_REMEMBER_SCHEMA,
                &binding,
            )?;
            Ok(decoded)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the agent memory write timed out"))?
    }

    /// Recall the claimed run's agent's entries that match a query.
    pub(crate) async fn recall_agent_memory(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &AgentMemoryRecallRequest,
    ) -> Result<AgentMemoryRecalled, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            RecallAgentMemoryRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_agent_memory_body(request)?,
            },
            AGENT_MEMORY_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .recall_agent_memory(request)
                .await
                .map_err(|status| context_status(status, Some(agent_memory_rejection())))?
                .into_inner()
                .response_json;
            agent_memory_response(
                &bounded_document(body, self.config.max_response_bytes)?,
                AGENT_MEMORY_RECALL_SCHEMA,
                &binding,
            )
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the agent memory recall timed out"))?
    }

    /// Delete one entry of the claimed run's agent's memory.
    pub(crate) async fn forget_agent_memory(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &AgentMemoryForgetRequest,
    ) -> Result<AgentMemoryForgotten, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            ForgetAgentMemoryRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_agent_memory_body(request)?,
            },
            AGENT_MEMORY_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .forget_agent_memory(request)
                .await
                .map_err(|status| context_status(status, Some(agent_memory_rejection())))?
                .into_inner()
                .response_json;
            agent_memory_response(
                &bounded_document(body, self.config.max_response_bytes)?,
                AGENT_MEMORY_FORGET_SCHEMA,
                &binding,
            )
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the agent memory forget timed out"))?
    }

    /// Ask Main whether ONE call of a tool that the grant of an inbound webhook
    /// names may run without asking (ADR-0069 decision 14.2a). Main writes the
    /// ledger row of the use and takes the place of the day in the same step,
    /// so a yes is also the record. Any error is the caller's "ask": it never
    /// reads as a yes.
    pub(crate) async fn use_webhook_grant(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &WebhookGrantUseRequest,
    ) -> Result<WebhookGrantUseAnswer, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            UseWebhookGrantRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_bounded_body(request, MAX_WEBHOOK_GRANT_USE_REQUEST_BYTES)?,
            },
            WEBHOOK_GRANT_USE_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .use_webhook_grant(request)
                .await
                .map_err(|status| {
                    context_status(
                        status,
                        Some(RuntimeContextError::Rejected(
                            "the webhook grant check was refused",
                        )),
                    )
                })?
                .into_inner()
                .response_json;
            webhook_grant_use_response(&bounded_document(body, self.config.max_response_bytes)?)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the webhook grant check timed out"))?
    }

    /// Ask Main about ONE call of a tool that the model found itself
    /// (ADR-0080, #5040): whether it runs, asks the person or does not run.
    /// Main writes the question down in the same step. Any error is the
    /// caller's "ask" before a question and its "do not run" after one.
    pub(crate) async fn check_discovery_call(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &DiscoveryCallRequest<'_>,
    ) -> Result<DiscoveryCallAnswer, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            CheckDiscoveryCallRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_bounded_body(request, MAX_DISCOVERY_CALL_REQUEST_BYTES)?,
            },
            DISCOVERY_CALL_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .check_discovery_call(request)
                .await
                .map_err(|status| {
                    context_status(
                        status,
                        Some(RuntimeContextError::Rejected(
                            "the check of a found tool's call was refused",
                        )),
                    )
                })?
                .into_inner()
                .response_json;
            discovery_call_response(&bounded_document(body, self.config.max_response_bytes)?)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| {
                RuntimeContextError::Timeout("the check of a found tool's call timed out")
            })?
    }

    /// Hand the floor to other agents in the claimed run's conversation
    /// (ADR-0050 decision 11, #1611). Main decides who may take it and when
    /// the loop guard stops the exchange; the answer is passed through as
    /// JSON once its schema is checked.
    pub(crate) async fn hand_floor(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &HandFloorRequest,
    ) -> Result<Value, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            HandFloorRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_agent_memory_body(request)?,
            },
            HAND_FLOOR_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .hand_floor(request)
                .await
                .map_err(|status| {
                    context_status(
                        status,
                        Some(RuntimeContextError::Rejected(
                            "the turn-taking hand-off was refused",
                        )),
                    )
                })?
                .into_inner()
                .response_json;
            hand_floor_response(&bounded_document(body, self.config.max_response_bytes)?)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the turn-taking hand-off timed out"))?
    }

    /// Ask Main to admit one wait of the claimed run (ADR-0045 Amendment 1,
    /// A1.1): the `wait_for_ci` tool's only call. Main checks the condition,
    /// the limits and the safety rules, resolves the pull request or ref and
    /// polls once; the answer is the result the tool returns (finished or
    /// refused: the run goes on) or the id of the stored wait (admitted: the
    /// run ends paused). Execution-bound like `hand_floor`: the claim id and
    /// fence ride in the metadata.
    pub(crate) async fn admit_external_wait(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &elitea_agent_runtime::host::ExternalWaitRequest,
    ) -> Result<elitea_agent_runtime::host::ExternalWaitOutcome, RuntimeContextError> {
        use elitea_agent_runtime::host::ExternalWaitOutcome;
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            AdmitExternalWaitRequestV1 {
                scope: Some(scope(&binding)),
                toolkit_id: request.toolkit_id.to_string(),
                tool_call_id: request.tool_call_id.clone(),
                condition_type: request.condition_type.to_owned(),
                spec_json: request.spec_json.clone(),
            },
            EXTERNAL_WAIT_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let response = rpc
                .admit_external_wait(request)
                .await
                .map_err(|status| {
                    context_status(
                        status,
                        Some(RuntimeContextError::Rejected("the wait was refused")),
                    )
                })?
                .into_inner();
            let result = |body: Vec<u8>| -> Result<Value, RuntimeContextError> {
                let body = bounded_document(body, self.config.max_response_bytes)?;
                match serde_json::from_slice::<Value>(&body) {
                    Ok(result)
                        if result.is_object() && body.len() <= MAX_EXTERNAL_WAIT_RESULT_BYTES =>
                    {
                        Ok(result)
                    }
                    _ => Err(RuntimeContextError::InvalidResponse(
                        "the wait result is not one bounded JSON object",
                    )),
                }
            };
            match ExternalWaitAdmissionOutcomeV1::try_from(response.outcome) {
                Ok(ExternalWaitAdmissionOutcomeV1::Finished) => {
                    result(response.result_json).map(ExternalWaitOutcome::Finished)
                }
                Ok(ExternalWaitAdmissionOutcomeV1::Refused) => {
                    result(response.result_json).map(ExternalWaitOutcome::Refused)
                }
                Ok(ExternalWaitAdmissionOutcomeV1::Admitted)
                    if valid_wait_id(&response.wait_id) =>
                {
                    Ok(ExternalWaitOutcome::Admitted {
                        wait_id: response.wait_id,
                    })
                }
                _ => Err(RuntimeContextError::InvalidResponse(
                    "the wait admission has an unexpected outcome",
                )),
            }
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the wait admission timed out"))?
    }

    /// Propose that a temporary sub-agent become a saved agent (ADR-0050
    /// decision 5a, #1615). Main reads the project, the proposing agent, the
    /// person and the conversation from the claimed execution, checks the
    /// capability, the person's create permission and the limits, and stores
    /// a proposal; nothing becomes an agent until a person presses Create.
    pub(crate) async fn propose_agent(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ProposeAgentRequest,
    ) -> Result<Value, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            ProposeAgentRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_bounded_body(request, MAX_PROPOSE_AGENT_REQUEST_BYTES)?,
            },
            PROPOSE_AGENT_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .propose_agent(request)
                .await
                .map_err(|status| {
                    context_status(
                        status,
                        Some(RuntimeContextError::Rejected(
                            "the agent proposal was refused",
                        )),
                    )
                })?
                .into_inner()
                .response_json;
            propose_agent_response(&bounded_document(body, self.config.max_response_bytes)?)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the agent proposal timed out"))?
    }

    /// Propose a workforce stage for another agent of the project (ADR-0050
    /// decision 5l, #1616). Main reads the project, the proposing workforce manager
    /// and the person from the claimed execution, checks the capability and
    /// the guards, and stores a proposal a person decides.
    pub(crate) async fn propose_dismissal(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &ProposeDismissalRequest,
    ) -> Result<Value, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            ProposeDismissalRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_agent_memory_body(request)?,
            },
            PROPOSE_DISMISSAL_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .propose_dismissal(request)
                .await
                .map_err(|status| {
                    context_status(
                        status,
                        Some(RuntimeContextError::Rejected(
                            "the workforce proposal was refused",
                        )),
                    )
                })?
                .into_inner()
                .response_json;
            propose_dismissal_response(&bounded_document(body, self.config.max_response_bytes)?)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the workforce proposal timed out"))?
    }

    /// One Marketplace tool of a workforce manager (ADR-0051 decision 6,
    /// #1632): search, read a listing, propose a hire, suggest a report. Main
    /// reads the project, the calling agent and the person from the claimed
    /// execution, checks the capability and every guard, and fills a report's
    /// scorecard summary itself. Nothing is hired or published by a call.
    pub(crate) async fn marketplace_workforce(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        request: &MarketplaceWorkforceRequest,
    ) -> Result<Value, RuntimeContextError> {
        let binding = authority.redemption_binding();
        validate_binding(&binding)?;
        let request = scoped(
            &binding,
            MarketplaceWorkforceRequestV1 {
                scope: Some(scope(&binding)),
                request_json: encode_bounded_body(
                    request,
                    MAX_MARKETPLACE_WORKFORCE_REQUEST_BYTES,
                )?,
            },
            MARKETPLACE_WORKFORCE_AUTHORITY_MALFORMED,
        )?;
        let mut rpc = self.rpc();
        let operation = async {
            let body = rpc
                .marketplace_workforce(request)
                .await
                .map_err(|status| {
                    context_status(
                        status,
                        Some(RuntimeContextError::Rejected(
                            "the Marketplace tool call was refused",
                        )),
                    )
                })?
                .into_inner()
                .response_json;
            marketplace_workforce_response(&bounded_document(body, self.config.max_response_bytes)?)
        };
        timeout(self.config.deadline, operation)
            .await
            .map_err(|_| RuntimeContextError::Timeout("the Marketplace tool call timed out"))?
    }

    /// Execute one HTTP Request pipeline node invocation (`ExecuteHTTPAction`)
    /// through Main's claim-scoped gRPC surface.
    ///
    /// Main owns the rule origin, credentials, egress guard, effect-ledger
    /// deduplication, and retries-safety classification (`x-elitea-http-action-retryable`).
    /// Missing or unrecognized retryable metadata fails closed to `false` (Class C).
    pub(crate) async fn execute_http_action(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        invocation: &elitea_agent_runtime::graph::http_action::HttpActionInvocationV3,
        call_timeout: Duration,
    ) -> Result<HttpActionRpcResponse, HttpActionRpcError> {
        const HTTP_ACTION_RETRYABLE_HEADER: &str = "x-elitea-http-action-retryable";
        const MAX_HTTP_ACTION_RPC_TIMEOUT: Duration = Duration::from_millis(
            elitea_agent_runtime::graph::http_action::MAX_HTTP_TIMEOUT_MS as u64 + 15_000,
        );

        let binding = authority.redemption_binding();
        if validate_binding(&binding).is_err() {
            return Err(HttpActionRpcError::InvalidInput);
        }
        let invocation_json = invocation.to_bounded_json().map_err(|err| match err {
            elitea_agent_runtime::graph::http_action::HttpActionError::ResourceExhausted => {
                HttpActionRpcError::ResourceExhausted
            }
            _ => HttpActionRpcError::InvalidInput,
        })?;
        let request = scoped(
            &binding,
            ExecuteHttpActionRequestV1 {
                scope: Some(scope(&binding)),
                invocation_json,
            },
            "the HTTP action request authority is malformed",
        )
        .map_err(|_| HttpActionRpcError::InvalidInput)?;
        let effective_timeout = call_timeout.min(MAX_HTTP_ACTION_RPC_TIMEOUT);
        if effective_timeout.is_zero() {
            return Err(HttpActionRpcError::Timeout);
        }
        let mut rpc = self.rpc();
        let operation = async {
            let response = rpc
                .execute_http_action(request)
                .await
                .map_err(|status| http_action_status(&status))?;
            let retryable = response
                .metadata()
                .get(HTTP_ACTION_RETRYABLE_HEADER)
                .and_then(|value| value.to_str().ok())
                .is_some_and(|value| value == "true");
            let body = response.into_inner().receipt_json;
            if body.is_empty()
                || body.len() > elitea_agent_runtime::graph::http_action::MAX_HTTP_RECEIPT_BYTES
            {
                return Err(HttpActionRpcError::InvalidReceipt);
            }
            let receipt = elitea_agent_runtime::graph::http_action::decode_receipt_v2(&body)
                .map_err(|_| HttpActionRpcError::InvalidReceipt)?;
            Ok(HttpActionRpcResponse { receipt, retryable })
        };
        timeout(effective_timeout, operation)
            .await
            .map_err(|_| HttpActionRpcError::Timeout)?
    }

    /// Register one claim-bound saved-child scope (`RegisterSavedChildScope`, 0152)
    /// and return Main's immutable `scope_ref` (`{scope_id, revision: 1, digest_sha256}`).
    ///
    /// Shared by `NestedHttp` (5d-3) and designed for `NestedDb` (5e-4) to reuse
    /// through the same claim-bound gRPC surface.
    pub(crate) async fn register_saved_child_scope(
        &self,
        authority: &ClaimBoundRuntimeContextAuthority,
        registration_json: Vec<u8>,
        call_timeout: Duration,
    ) -> Result<crate::agents::pipeline::saved_child_http::SavedChildScopeRef, HttpActionRpcError>
    {
        const MAX_REGISTRATION_BYTES: usize = 512 * 1024;
        const MAX_SCOPE_REF_BYTES: usize = 4_096;
        const MAX_REGISTER_RPC_TIMEOUT: Duration = Duration::from_secs(15);

        let binding = authority.redemption_binding();
        if validate_binding(&binding).is_err() {
            return Err(HttpActionRpcError::InvalidInput);
        }
        if registration_json.is_empty() {
            return Err(HttpActionRpcError::InvalidInput);
        }
        if registration_json.len() > MAX_REGISTRATION_BYTES {
            return Err(HttpActionRpcError::ResourceExhausted);
        }
        let request = scoped(
            &binding,
            RegisterSavedChildScopeRequestV1 {
                scope: Some(scope(&binding)),
                registration_json,
            },
            "the saved-child scope registration authority is malformed",
        )
        .map_err(|_| HttpActionRpcError::InvalidInput)?;
        let effective_timeout = call_timeout.min(MAX_REGISTER_RPC_TIMEOUT);
        if effective_timeout.is_zero() {
            return Err(HttpActionRpcError::Timeout);
        }
        let mut rpc = self.rpc();
        let operation = async {
            let response = rpc
                .register_saved_child_scope(request)
                .await
                .map_err(|status| http_action_status(&status))?;
            let body = response.into_inner().scope_ref_json;
            if body.is_empty() || body.len() > MAX_SCOPE_REF_BYTES {
                return Err(HttpActionRpcError::InvalidReceipt);
            }
            let scope_ref: crate::agents::pipeline::saved_child_http::SavedChildScopeRef =
                serde_json::from_slice(&body).map_err(|_| HttpActionRpcError::InvalidReceipt)?;
            if !scope_ref.validate() {
                return Err(HttpActionRpcError::InvalidReceipt);
            }
            Ok(scope_ref)
        };
        timeout(effective_timeout, operation)
            .await
            .map_err(|_| HttpActionRpcError::Timeout)?
    }

    /// One artifact response document, within the artifact family's own
    /// envelope ceiling.
    fn artifact_document(&self, body: Vec<u8>) -> Result<Zeroizing<Vec<u8>>, RuntimeContextError> {
        bounded_document(body, self.config.max_artifact_response_bytes)
    }
}

/// Decoded response of Main's `ExecuteHTTPAction` gRPC RPC.
#[derive(Clone, Debug, PartialEq)]
pub(crate) struct HttpActionRpcResponse {
    pub(crate) receipt: elitea_agent_runtime::graph::http_action::HttpActionReceiptV2,
    /// Server-authoritative retry safety classification (`x-elitea-http-action-retryable`).
    /// Fails closed to `false` (Class C) when absent.
    pub(crate) retryable: bool,
}

/// Data-free transport/protocol errors from Main's `ExecuteHTTPAction` RPC.
/// Bounded server-advised backoff (`retry-after` trailer/header) on HTTP action
/// pool saturation (SEC-5D3-07).
const HTTP_ACTION_RETRY_AFTER_HEADER: &str = "retry-after";
const MAX_HTTP_ACTION_RETRY_AFTER_SECS: u64 = 5;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum HttpActionRpcError {
    /// Main was unreachable, returned `Unavailable` (503 / pool saturated), or
    /// dropped the transport before returning a receipt. Safe to resend the
    /// identical `Invocation` (`Lookup` runs before `Begin`).
    Unavailable { retry_after_secs: Option<u64> },
    /// Local RPC deadline expired before Main returned a receipt; the remote
    /// effect state is unknown until reconciled or settled via `Lookup`.
    Timeout,
    /// Main returned `Aborted` (409 `nondeterministic_inputs`).
    NondeterministicInputs,
    /// Main returned `InvalidArgument` (400).
    InvalidInput,
    /// Main returned `ResourceExhausted` (413).
    ResourceExhausted,
    /// Main returned `PermissionDenied` (403).
    PolicyDenied,
    /// Main returned `Unauthenticated` (401).
    AuthenticationDenied,
    /// Main returned a malformed or out-of-contract receipt.
    InvalidReceipt,
    /// Any other server-side failure (`Internal`, `Unknown`, etc.).
    Internal,
}

fn parse_retry_after_secs(status: &Status) -> Option<u64> {
    let raw = status
        .metadata()
        .get(HTTP_ACTION_RETRY_AFTER_HEADER)?
        .to_str()
        .ok()?;
    if raw.is_empty() || raw.len() > 10 || !raw.bytes().all(|byte| byte.is_ascii_digit()) {
        return None;
    }
    let secs = raw.parse::<u64>().ok()?;
    (secs > 0).then(|| secs.min(MAX_HTTP_ACTION_RETRY_AFTER_SECS))
}

fn http_action_status(status: &Status) -> HttpActionRpcError {
    if is_transport_status(status) || status.code() == Code::Unavailable {
        let retry_after_secs = (status.code() == Code::Unavailable)
            .then(|| parse_retry_after_secs(status))
            .flatten();
        return HttpActionRpcError::Unavailable { retry_after_secs };
    }
    match status.code() {
        Code::DeadlineExceeded => HttpActionRpcError::Timeout,
        Code::Aborted => HttpActionRpcError::NondeterministicInputs,
        Code::InvalidArgument => HttpActionRpcError::InvalidInput,
        Code::ResourceExhausted => HttpActionRpcError::ResourceExhausted,
        Code::PermissionDenied => HttpActionRpcError::PolicyDenied,
        Code::Unauthenticated => HttpActionRpcError::AuthenticationDenied,
        _ => HttpActionRpcError::Internal,
    }
}

pub(crate) use elitea_agent_runtime::platform::{
    ArtifactDeleteOutcome, ArtifactDeleteRequest, ArtifactFile, ArtifactListOutcome,
    ArtifactListRequest, ArtifactReadOutcome, ArtifactReadRequest, ArtifactWriteOutcome,
    ArtifactWriteRequest, ProjectContextWriteOutcome, ProjectContextWriteRequest,
    SkillWriteOutcome, SkillWriteRequest,
};

/// One claim-scoped attachment document, already proven to belong to the
/// claimed execution's own project and conversation by the service that served
/// it.
///
/// `content` is TEXT that main extracted (v2) or the file's own UTF-8 bytes
/// (v1), so this type has no binary shape to represent. It is deliberately not
/// `Debug` or `Clone` — the text is tenant document content and belongs in
/// exactly one place, the prompt this turn is building (and the turn's own
/// attachment tools).
pub(crate) struct RuntimeAttachmentObject {
    bucket: String,
    name: String,
    content: String,
    layout: AttachmentTextLayout,
}

/// One page, slide, sheet, section or text part. `start` and `end` are byte
/// offsets into the served text, on character boundaries.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq)]
#[serde(deny_unknown_fields)]
pub(crate) struct AttachmentTextUnit {
    pub(crate) kind: String,
    pub(crate) label: String,
    pub(crate) start: usize,
    pub(crate) end: usize,
    pub(crate) has_text: bool,
}

/// What main says about the text it served: its unit map, how many units the
/// SOURCE has, which units have little or no text, and whether the text is the
/// whole document.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct AttachmentTextLayout {
    pub(crate) format: String,
    pub(crate) units: Vec<AttachmentTextUnit>,
    pub(crate) unit_count: usize,
    pub(crate) low_text_units: Vec<usize>,
    pub(crate) text_bytes: u64,
    pub(crate) complete: bool,
    pub(crate) partial_reason: String,
}

impl AttachmentTextLayout {
    /// The layout of a v1 document: one text part covering everything.
    fn whole_text(content: &str) -> Self {
        Self {
            format: "text".to_owned(),
            units: vec![AttachmentTextUnit {
                kind: "part".to_owned(),
                label: "1".to_owned(),
                start: 0,
                end: content.len(),
                has_text: true,
            }],
            unit_count: 1,
            low_text_units: Vec::new(),
            text_bytes: content.len() as u64,
            complete: true,
            partial_reason: String::new(),
        }
    }
}

impl RuntimeAttachmentObject {
    #[must_use]
    pub(crate) fn bucket(&self) -> &str {
        &self.bucket
    }

    #[must_use]
    pub(crate) fn name(&self) -> &str {
        &self.name
    }

    #[must_use]
    pub(crate) fn into_content(self) -> String {
        self.content
    }

    #[must_use]
    pub(crate) fn into_parts(self) -> (String, AttachmentTextLayout) {
        (self.content, self.layout)
    }
}

/// One claim-bound, already-frozen and claim-materialized child definition.
///
/// The document deliberately has no `Debug` or `Clone`: nested settings may
/// contain redeemed credentials. The loader returns it once to the recursive
/// ADK assembler, which retains it for that invocation and never re-fetches it
/// after a pause or model retry.
pub(crate) struct RuntimeApplicationVersion {
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
    saved_agent_fingerprint: Option<SavedAgentFingerprint>,
    version_details: Map<String, Value>,
    /// The application's declared data classes (its agent registry row,
    /// ADR-0044 decision 3); empty when it declares none.
    data_classes: std::collections::BTreeSet<String>,
}

/// Main's pre-redemption definition identity from one claim-bound response.
///
/// The transport owns construction. Editable version fields cannot mint this
/// identity. The digest is opaque and never recomputed from redeemed settings.
#[derive(Clone, Copy, Eq, PartialEq)]
pub(crate) struct SavedAgentFingerprint {
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
    definition_digest: [u8; 32],
}

impl SavedAgentFingerprint {
    #[must_use]
    pub(crate) const fn application_id(&self) -> ApplicationId {
        self.application_id
    }

    #[must_use]
    pub(crate) const fn version_id(&self) -> ApplicationVersionId {
        self.version_id
    }

    #[must_use]
    pub(crate) const fn definition_digest(&self) -> [u8; 32] {
        self.definition_digest
    }
}

impl RuntimeApplicationVersion {
    #[must_use]
    pub(crate) const fn application_id(&self) -> ApplicationId {
        self.application_id
    }

    #[must_use]
    pub(crate) const fn version_id(&self) -> ApplicationVersionId {
        self.version_id
    }

    #[must_use]
    pub(crate) const fn saved_agent_fingerprint(&self) -> Option<SavedAgentFingerprint> {
        self.saved_agent_fingerprint
    }

    pub(crate) fn into_version_details(self) -> Map<String, Value> {
        self.version_details
    }

    /// The declared data classes and the frozen version, for delegation
    /// narrowing (ADR-0044 decision 3).
    pub(crate) fn into_parts(self) -> (Map<String, Value>, std::collections::BTreeSet<String>) {
        (self.version_details, self.data_classes)
    }

    #[cfg(test)]
    pub(crate) const fn data_classes(&self) -> &std::collections::BTreeSet<String> {
        &self.data_classes
    }
}

fn validate_binding(
    binding: &RuntimeContextRedemptionBinding<'_>,
) -> Result<(), RuntimeContextError> {
    if !bounded_text(binding.execution_id)
        || binding.generation == 0
        || binding.generation > i64::MAX as u64
        || !bounded_text(binding.claim_id)
        || binding.fence_token.len() != 32
        || binding.fence_token.iter().all(|byte| *byte == 0)
        || !canonical_project(binding.resource_project_id)
    {
        return Err(RuntimeContextError::AuthorizationFailed(
            "the runtime context authority is malformed",
        ));
    }
    Ok(())
}

/// The execution and generation every call on this channel is made under.
fn scope(binding: &RuntimeContextRedemptionBinding<'_>) -> RuntimeContentScopeV1 {
    content_scope(binding.execution_id, binding.generation)
}

/// `message` under the binding's claim and fence. `malformed` names the call
/// whose authority could not be attached.
fn scoped<T>(
    binding: &RuntimeContextRedemptionBinding<'_>,
    message: T,
    malformed: &'static str,
) -> Result<tonic::Request<T>, RuntimeContextError> {
    claim_request(message, binding.claim_id, binding.fence_token)
        .ok_or(RuntimeContextError::AuthorizationFailed(malformed))
}

/// What a refused or failed runtime-context call means, by status code.
///
/// `rejected` is the call's own `FailedPrecondition` outcome — the DOCUMENT is
/// refused, not the claim — for the calls that have one. Without it that code
/// is one more answer Main did not serve. `NotFound` and `Unimplemented` are
/// both the terminal "this reference does not resolve here" a missing route
/// always meant on this channel.
fn context_status(status: Status, rejected: Option<RuntimeContextError>) -> RuntimeContextError {
    if status.code() == Code::FailedPrecondition
        && let Some(rejected) = rejected
    {
        return rejected;
    }
    match status.code() {
        Code::Unauthenticated | Code::PermissionDenied => {
            RuntimeContextError::AuthorizationFailed("the claim-bound runtime context was rejected")
        }
        Code::NotFound | Code::Unimplemented => RuntimeContextError::NotFound(
            "the claim-bound runtime context reference no longer exists",
        ),
        Code::DeadlineExceeded => {
            RuntimeContextError::Timeout("the runtime context transfer was interrupted")
        }
        _ if is_transport_status(&status) => {
            RuntimeContextError::Transport(RuntimeContextTransportError::Status(Box::new(status)))
        }
        _ => RuntimeContextError::DependencyUnavailable(
            "the runtime context service did not accept the request",
        ),
    }
}

/// One response document within `max_response_bytes`, erased on drop.
fn bounded_document(
    body: Vec<u8>,
    max_response_bytes: usize,
) -> Result<Zeroizing<Vec<u8>>, RuntimeContextError> {
    let body = Zeroizing::new(body);
    if body.is_empty() || body.len() > max_response_bytes {
        return Err(RuntimeContextError::ResourceExhausted(
            "the runtime context exceeds the approved limit",
        ));
    }
    Ok(body)
}

fn encode_builder_body<T: serde::Serialize>(request: &T) -> Result<Vec<u8>, RuntimeContextError> {
    let body = serde_json::to_vec(request).map_err(|_| {
        RuntimeContextError::InvalidConfiguration("the builder request is not encodable")
    })?;
    if body.len() > MAX_BUILDER_REQUEST_BYTES {
        return Err(RuntimeContextError::ResourceExhausted(
            "the builder request exceeds the approved limit",
        ));
    }
    Ok(body)
}

/// `FailedPrecondition` on a builder write means the DOCUMENT is refused, not
/// the claim — see `RuntimeContextError::Rejected`. Everything else maps the
/// way every call on this channel does, which for this one code would turn
/// "write less" into "try the identical body again".
const fn builder_rejection() -> RuntimeContextError {
    RuntimeContextError::Rejected("the builder document cannot be stored as written")
}

fn write_skill_response(
    body: &[u8],
    binding: &RuntimeContextRedemptionBinding<'_>,
) -> Result<SkillWriteOutcome, RuntimeContextError> {
    let decoded: SkillWriteResponse = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the skill write response is malformed")
    })?;
    // The project is re-checked against the ACCEPTED execution, the same way
    // every read on this channel does. Main derives it from the claim, so a
    // response naming a different project means the two ends disagree about
    // what was authorized — and this one wrote a row, so a silent mismatch
    // would be a write into a tenant this turn never had.
    if decoded.schema_version != SKILL_WRITE_SCHEMA
        || !decoded.project_id.is_valid()
        || decoded.project_id.to_string() != binding.resource_project_id
        || decoded.skill_id.is_empty()
        || decoded.name.is_empty()
    {
        return Err(RuntimeContextError::AuthorizationFailed(
            "the skill write response does not match the accepted execution",
        ));
    }
    Ok(SkillWriteOutcome {
        skill_id: decoded.skill_id,
        name: decoded.name,
        created: decoded.created,
    })
}

fn write_project_context_response(
    body: &[u8],
    binding: &RuntimeContextRedemptionBinding<'_>,
) -> Result<ProjectContextWriteOutcome, RuntimeContextError> {
    let decoded: ProjectContextWriteResponse = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the project context write response is malformed")
    })?;
    if decoded.schema_version != PROJECT_CONTEXT_WRITE_SCHEMA
        || !decoded.project_id.is_valid()
        || decoded.project_id.to_string() != binding.resource_project_id
    {
        return Err(RuntimeContextError::AuthorizationFailed(
            "the project context write response does not match the accepted execution",
        ));
    }
    Ok(ProjectContextWriteOutcome {
        content_bytes: decoded.content_bytes,
        enabled: decoded.enabled,
        created: decoded.created,
    })
}

fn encode_artifact_body<T: serde::Serialize>(request: &T) -> Result<Vec<u8>, RuntimeContextError> {
    let body = serde_json::to_vec(request).map_err(|_| {
        RuntimeContextError::InvalidConfiguration("the artifact request is not encodable")
    })?;
    if body.len() > MAX_ARTIFACT_REQUEST_BYTES {
        return Err(RuntimeContextError::ResourceExhausted(
            "the artifact request exceeds the approved limit",
        ));
    }
    Ok(body)
}

const ARTIFACT_AUTHORITY_MALFORMED: &str = "the artifact request authority is malformed";

/// `FailedPrecondition` on an artifact call means the DOCUMENT is refused, not
/// the claim — a file that is not text, or one the model wrote that main will
/// not store — for the reason `builder_rejection` gives.
fn artifact_status(status: Status) -> RuntimeContextError {
    context_status(
        status,
        Some(RuntimeContextError::Rejected(
            "the artifact cannot be served or stored as written",
        )),
    )
}

/// Every artifact response is re-checked against the ACCEPTED execution.
///
/// The project is re-checked the way every call on this channel re-checks it:
/// main derives it from the claim, so a response naming a different project
/// means the two ends disagree about what was authorized — and two of these
/// four calls CHANGE a bucket, so a silent mismatch would be a write into a
/// tenant this turn never had.
fn artifact_identity_failure() -> RuntimeContextError {
    RuntimeContextError::AuthorizationFailed(
        "the artifact response does not match the accepted execution",
    )
}

fn artifact_list_response(
    body: &[u8],
    binding: &RuntimeContextRedemptionBinding<'_>,
) -> Result<ArtifactListOutcome, RuntimeContextError> {
    let decoded: ArtifactListResponse = serde_json::from_slice(body)
        .map_err(|_| RuntimeContextError::InvalidResponse("the artifact listing is malformed"))?;
    if decoded.schema_version != ARTIFACT_LIST_SCHEMA
        || !decoded.project_id.is_valid()
        || decoded.project_id.to_string() != binding.resource_project_id
        || decoded.bucket.is_empty()
    {
        return Err(artifact_identity_failure());
    }
    Ok(ArtifactListOutcome {
        bucket: decoded.bucket,
        files: decoded
            .files
            .into_iter()
            .map(|file| ArtifactFile {
                name: file.name,
                byte_length: file.byte_length,
                media_type: file.media_type,
                modified_at: file.modified_at,
            })
            .collect(),
        truncated: decoded.truncated,
    })
}

fn artifact_read_response(
    body: &[u8],
    binding: &RuntimeContextRedemptionBinding<'_>,
    ranged: bool,
) -> Result<ArtifactReadOutcome, RuntimeContextError> {
    let decoded: ArtifactReadResponse = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the artifact read response is malformed")
    })?;
    if decoded.schema_version != ARTIFACT_READ_SCHEMA
        || !decoded.project_id.is_valid()
        || decoded.project_id.to_string() != binding.resource_project_id
        || decoded.bucket.is_empty()
        || decoded.name.is_empty()
        || decoded.max_chars == 0
    {
        return Err(artifact_identity_failure());
    }
    // A served read must carry content and a refused one must not. Either
    // half alone would let a refusal read as an empty file — which a model
    // answers from as though the file were empty. The one exception is a
    // RANGED read (#3374) whose range selected no line: empty and not over
    // the cap, which the tool answers as an empty range, never as content.
    let refused_with_content = decoded.over_limit && !decoded.content.is_empty();
    let served_empty = !decoded.over_limit && decoded.content.is_empty() && !ranged;
    if refused_with_content || served_empty {
        return Err(RuntimeContextError::InvalidResponse(
            "the artifact read response contradicts its own size verdict",
        ));
    }
    Ok(ArtifactReadOutcome {
        name: decoded.name,
        media_type: decoded.media_type,
        byte_length: decoded.byte_length,
        char_length: decoded.char_length,
        total_lines: decoded.total_lines,
        max_chars: decoded.max_chars,
        over_limit: decoded.over_limit,
        content: decoded.content,
    })
}

fn artifact_write_response(
    body: &[u8],
    binding: &RuntimeContextRedemptionBinding<'_>,
) -> Result<ArtifactWriteOutcome, RuntimeContextError> {
    let decoded: ArtifactWriteResponse = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the artifact write response is malformed")
    })?;
    if decoded.schema_version != ARTIFACT_WRITE_SCHEMA
        || !decoded.project_id.is_valid()
        || decoded.project_id.to_string() != binding.resource_project_id
        || decoded.bucket.is_empty()
        || decoded.name.is_empty()
    {
        return Err(artifact_identity_failure());
    }
    Ok(ArtifactWriteOutcome {
        bucket: decoded.bucket,
        name: decoded.name,
        media_type: decoded.media_type,
        byte_length: decoded.byte_length,
    })
}

fn artifact_delete_response(
    body: &[u8],
    binding: &RuntimeContextRedemptionBinding<'_>,
) -> Result<ArtifactDeleteOutcome, RuntimeContextError> {
    let decoded: ArtifactDeleteResponse = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the artifact delete response is malformed")
    })?;
    if decoded.schema_version != ARTIFACT_DELETE_SCHEMA
        || !decoded.project_id.is_valid()
        || decoded.project_id.to_string() != binding.resource_project_id
        || decoded.bucket.is_empty()
        || decoded.name.is_empty()
    {
        return Err(artifact_identity_failure());
    }
    Ok(ArtifactDeleteOutcome {
        name: decoded.name,
        deleted: decoded.deleted,
    })
}

fn redeem_response(
    body: &[u8],
    binding: &RuntimeContextRedemptionBinding<'_>,
) -> Result<ClaimScopedEliteaContext, RuntimeContextError> {
    let decoded: RuntimeContextResponse = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the runtime context response is malformed")
    })?;
    if decoded.schema_version != TOKEN_CONTEXT_SCHEMA
        || !decoded.project_id.is_valid()
        || decoded.project_id.to_string() != binding.resource_project_id
        || decoded.token.0.is_empty()
        || decoded.token.0.len() > MAX_TOKEN_BYTES
        || decoded
            .token
            .0
            .bytes()
            .any(|byte| matches!(byte, b'\r' | b'\n' | 0))
    {
        return Err(RuntimeContextError::AuthorizationFailed(
            "the runtime context does not match the accepted execution",
        ));
    }
    if let Some(workspace) = &decoded.workspace {
        workspace
            .validate()
            .map_err(RuntimeContextError::InvalidResponse)?;
    }
    if let Some(browser) = &decoded.browser {
        browser
            .validate()
            .map_err(RuntimeContextError::InvalidResponse)?;
    }
    if let Some(obo) = &decoded.internal_run_token
        && (obo.0.is_empty()
            || obo.0.len() > MAX_TOKEN_BYTES
            || !obo.0.starts_with("eio1.")
            || obo.0.bytes().any(|byte| matches!(byte, b'\r' | b'\n' | 0)))
    {
        return Err(RuntimeContextError::AuthorizationFailed(
            "the runtime context internal_run_token is malformed",
        ));
    }
    if let Some(grant) = &decoded.console_assistant_grant
        && elitea_platform_rpc::AdminGrant::new(grant.0.as_str()).is_none()
    {
        return Err(RuntimeContextError::AuthorizationFailed(
            "the runtime context console_assistant_grant is malformed",
        ));
    }
    Ok(ClaimScopedEliteaContext {
        project_id: decoded.project_id,
        token: decoded.token.0,
        execution_id: binding.execution_id.to_owned(),
        workspace: decoded.workspace,
        browser: decoded.browser,
        internal_run_token: decoded.internal_run_token.map(|secret| secret.0),
        console_assistant_grant: decoded.console_assistant_grant.map(|secret| secret.0),
    })
}

fn load_application_response(
    body: &[u8],
    binding: &RuntimeContextRedemptionBinding<'_>,
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
) -> Result<RuntimeApplicationVersion, RuntimeContextError> {
    let decoded: ApplicationVersionResponse = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the nested application response is malformed")
    })?;
    if decoded.schema_version != APPLICATION_VERSION_SCHEMA
        || !decoded.project_id.is_valid()
        || decoded.project_id.to_string() != binding.resource_project_id
        || decoded.application_id != application_id
        || decoded.version_id != version_id
        || decoded.version_details.is_empty()
    {
        return Err(RuntimeContextError::AuthorizationFailed(
            "the nested application response does not match the accepted execution",
        ));
    }
    Ok(RuntimeApplicationVersion {
        application_id,
        version_id,
        saved_agent_fingerprint: decoded.frozen_definition_sha256.0.map(|definition_digest| {
            SavedAgentFingerprint {
                application_id,
                version_id,
                definition_digest,
            }
        }),
        version_details: decoded.version_details,
        data_classes: elitea_agent_runtime::delegation::data_classes(decoded.data_classes)
            .map_err(|_| {
                RuntimeContextError::InvalidResponse(
                    "the nested application data classes are malformed",
                )
            })?,
    })
}

/// The attachment call's own refusals.
///
/// A missing OBJECT is `NotFound`. A deployment with no Go object store does
/// not serve the RPC at all (`Unimplemented`): there the file exists and this
/// deployment simply cannot read it, so telling the model the file "no longer
/// exists" would be false — it is a terminal rejection with its own reason,
/// never an outage to retry. A `FailedPrecondition` is a file main has no text
/// for, whose reason did not come back.
fn attachment_status(status: Status) -> RuntimeContextError {
    match status.code() {
        Code::NotFound => RuntimeContextError::NotFound("the attachment object no longer exists"),
        Code::Unimplemented => RuntimeContextError::Rejected("unsupported_deployment"),
        _ => context_status(status, Some(RuntimeContextError::Rejected("unreadable"))),
    }
}

fn load_attachment_response(
    body: &[u8],
    binding: &RuntimeContextRedemptionBinding<'_>,
    bucket: &str,
    name: &str,
) -> Result<RuntimeAttachmentObject, RuntimeContextError> {
    let decoded: Value = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the attachment response is malformed")
    })?;
    let malformed = || RuntimeContextError::InvalidResponse("the attachment response is malformed");
    let (identity, content, layout) = match decoded.get("schema_version").and_then(Value::as_str) {
        Some(ATTACHMENT_OBJECT_SCHEMA_V2) => {
            let document: AttachmentObjectResponseV2 =
                serde_json::from_value(decoded).map_err(|_| malformed())?;
            let layout = AttachmentTextLayout {
                format: document.format,
                units: document.units,
                unit_count: document.unit_count,
                low_text_units: document.low_text_units,
                text_bytes: document.text_bytes,
                complete: document.complete,
                partial_reason: document.partial_reason,
            };
            if !valid_attachment_layout(&document.content, &layout) {
                return Err(malformed());
            }
            (
                (document.project_id, document.bucket, document.name),
                document.content,
                layout,
            )
        }
        Some(ATTACHMENT_OBJECT_SCHEMA_V1) => {
            let document: AttachmentObjectResponse =
                serde_json::from_value(decoded).map_err(|_| malformed())?;
            if u64::try_from(document.content.len()) != Ok(document.byte_length) {
                return Err(RuntimeContextError::AuthorizationFailed(
                    "the attachment response does not match the accepted execution",
                ));
            }
            let layout = AttachmentTextLayout::whole_text(&document.content);
            (
                (document.project_id, document.bucket, document.name),
                document.content,
                layout,
            )
        }
        _ => {
            return Err(RuntimeContextError::AuthorizationFailed(
                "the attachment response does not match the accepted execution",
            ));
        }
    };
    // The identity is re-checked against what was ASKED for, not merely against
    // itself. Main derives the project and the conversation from the claim, so
    // a document that names a different project or a different object than this
    // request selected means the two ends disagree about what was authorized —
    // which must fail the read, never silently enrich a prompt.
    let (project_id, decoded_bucket, decoded_name) = identity;
    if !project_id.is_valid()
        || project_id.to_string() != binding.resource_project_id
        || decoded_bucket != bucket
        || decoded_name != name
        || content.is_empty()
    {
        return Err(RuntimeContextError::AuthorizationFailed(
            "the attachment response does not match the accepted execution",
        ));
    }
    Ok(RuntimeAttachmentObject {
        bucket: decoded_bucket,
        name: decoded_name,
        content,
        layout,
    })
}

/// Main's reason a stored attachment has no text. Any reason this worker does
/// not know still yields a terminal rejection, with the reason `unreadable`:
/// the answer already says "this file has no text", and that must never turn
/// into a retryable outage because a reason was new.
fn attachment_rejection(reason: &str) -> RuntimeContextError {
    ATTACHMENT_UNREADABLE_REASONS
        .iter()
        .find(|known| **known == reason)
        .map_or(RuntimeContextError::Rejected("unreadable"), |reason| {
            RuntimeContextError::Rejected(reason)
        })
}

/// The unit map must describe the served text exactly: ordered, disjoint,
/// inside it, on character boundaries, of a known kind, and no more units than
/// the source has. A map that fails this would make the read tool slice the
/// wrong text, so the whole document is refused instead.
fn valid_attachment_layout(content: &str, layout: &AttachmentTextLayout) -> bool {
    let mut previous_end = 0;
    for unit in &layout.units {
        if unit.start < previous_end
            || unit.start > unit.end
            || unit.end > content.len()
            || !content.is_char_boundary(unit.start)
            || !content.is_char_boundary(unit.end)
            || !ATTACHMENT_UNIT_KINDS.contains(&unit.kind.as_str())
            || unit.label.len() > MAX_ATTACHMENT_UNIT_LABEL_BYTES
        {
            return false;
        }
        previous_end = unit.end;
    }
    !layout.units.is_empty()
        && layout.unit_count >= layout.units.len()
        && layout.text_bytes >= content.len() as u64
        && layout
            .low_text_units
            .iter()
            .all(|number| *number >= 1 && *number <= layout.units.len())
        && layout.format.len() <= MAX_SAFE_TEXT_BYTES
        && layout.partial_reason.len() <= MAX_SAFE_TEXT_BYTES
}

fn canonical_https_origin(value: &str) -> Result<String, RuntimeContextError> {
    if value.is_empty() || value.len() > MAX_ORIGIN_BYTES {
        return Err(RuntimeContextError::InvalidConfiguration(
            "the runtime context origin is malformed",
        ));
    }
    let uri = value.parse::<http::Uri>().map_err(|_| {
        RuntimeContextError::InvalidConfiguration("the runtime context origin is malformed")
    })?;
    if uri.scheme_str() != Some("https")
        || uri.authority().is_none()
        || uri.path() != "/"
        || uri.query().is_some()
        || uri.authority().is_some_and(|authority| {
            authority.as_str().contains('@') || !authority.as_str().is_ascii()
        })
    {
        return Err(RuntimeContextError::InvalidConfiguration(
            "the runtime context origin is malformed",
        ));
    }
    let authority = uri
        .authority()
        .ok_or(RuntimeContextError::InvalidConfiguration(
            "the runtime context origin is malformed",
        ))?;
    let host = authority.host();
    if host.is_empty() {
        return Err(RuntimeContextError::InvalidConfiguration(
            "the runtime context origin is malformed",
        ));
    }
    let host = host.to_ascii_lowercase();
    let host = if host.contains(':') {
        format!("[{host}]")
    } else {
        host
    };
    match authority.port_u16() {
        Some(443) | None => Ok(format!("https://{host}")),
        Some(port) => Ok(format!("https://{host}:{port}")),
    }
}

fn bounded_text(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_SAFE_TEXT_BYTES
        && !value.bytes().any(|byte| matches!(byte, b'\r' | b'\n' | 0))
}

/// varchar(256) each side in migrations/tenant/0127, and both the Go admission
/// path and `agents::attachments` refuse anything longer. A reference this
/// worker cannot have been handed is not worth a round trip.
fn bounded_reference(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_SAFE_TEXT_BYTES
        && !value.bytes().any(|byte| matches!(byte, b'\r' | b'\n' | 0))
}

/// A project id in canonical GUID text (lower case, with dashes), not the
/// all-zero GUID. A number or any other form is refused.
fn canonical_project(value: &str) -> bool {
    value.parse::<ProjectId>().is_ok_and(ProjectId::is_valid)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RuntimeContextResponse {
    schema_version: String,
    project_id: ProjectId,
    token: SecretToken,
    /// Served only because this worker accepts it, and only for a cloud
    /// turn; absent otherwise. Its own keys are as strict as these.
    #[serde(default)]
    workspace: Option<WorkspaceRuntimeContext>,
    /// Served only because this worker accepts it, and only for a project
    /// that allows the cloud browser (ADR-0049).
    #[serde(default)]
    browser: Option<BrowserRuntimeContext>,
    #[serde(default)]
    internal_run_token: Option<SecretToken>,
    /// Served only because this worker accepts it, and only for a turn of the
    /// console assistant.
    #[serde(default)]
    console_assistant_grant: Option<SecretToken>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct AttachmentObjectResponse {
    #[allow(dead_code)] // Matched before this struct is decoded.
    schema_version: String,
    project_id: ProjectId,
    bucket: String,
    name: String,
    #[allow(dead_code)] // Carried for diagnostics; the bytes decide, not the type.
    media_type: String,
    byte_length: u64,
    content: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct AttachmentObjectResponseV2 {
    #[allow(dead_code)] // Matched before this struct is decoded.
    schema_version: String,
    project_id: ProjectId,
    bucket: String,
    name: String,
    #[allow(dead_code)] // Carried for diagnostics; the bytes decided, not the type.
    media_type: String,
    #[allow(dead_code)] // The SOURCE object's size, not the text's.
    byte_length: u64,
    format: String,
    #[allow(dead_code)] // Recorded by main with the sidecar.
    extractor_version: String,
    content: String,
    units: Vec<AttachmentTextUnit>,
    unit_count: usize,
    low_text_units: Vec<usize>,
    text_bytes: u64,
    #[allow(dead_code)] // The worker counts its own budget from the text.
    token_estimate: u64,
    complete: bool,
    partial_reason: String,
}

/// The remember tool's request (`RuntimeAgentMemoryRememberRequest`).
#[derive(Clone, Debug, serde::Serialize)]
pub(crate) struct AgentMemoryRememberRequest {
    pub(crate) kind: String,
    pub(crate) content: String,
    pub(crate) about_user: bool,
    /// The run read tool or document output before this write: Main may
    /// only make the write pending for it, never active.
    pub(crate) from_tool_output: bool,
    /// FU-353: omitted on root calls (strict version-skew compatibility with
    /// older Main's `DisallowUnknownFields`); both set on nested agent calls.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) target_application_id: Option<ApplicationId>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) target_version_id: Option<ApplicationVersionId>,
}

/// The recall tool's request.
#[derive(Clone, Debug, serde::Serialize)]
pub(crate) struct AgentMemoryRecallRequest {
    pub(crate) query: String,
    pub(crate) limit: u32,
    /// FU-353: omitted on root calls; both set on nested agent calls.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) target_application_id: Option<ApplicationId>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) target_version_id: Option<ApplicationVersionId>,
}

/// The forget tool's request.
#[derive(Clone, Debug, serde::Serialize)]
#[allow(clippy::struct_field_names)] // Wire JSON field names match Main's RuntimeAgentMemoryForgetRequest.
pub(crate) struct AgentMemoryForgetRequest {
    pub(crate) entry_id: String,
    /// FU-353: omitted on root calls; both set on nested agent calls.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) target_application_id: Option<ApplicationId>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) target_version_id: Option<ApplicationVersionId>,
}

/// The ask of one granted call (`RuntimeWebhookGrantUseRequest` in Main). The
/// project, the execution and the grant are Main's: the claim names the run.
#[derive(Clone, Debug, Eq, PartialEq, serde::Serialize)]
pub(crate) struct WebhookGrantUseRequest {
    pub(crate) interrupt_id: String,
    pub(crate) toolkit_name: String,
    pub(crate) toolkit_type: String,
    pub(crate) tool_name: String,
    pub(crate) argument_digest: String,
    pub(crate) target: String,
}

/// Main's answer to one ask: `allowed`, and a reason when it is not.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq)]
#[serde(deny_unknown_fields)]
pub(crate) struct WebhookGrantUseAnswer {
    schema_version: String,
    pub(crate) allowed: bool,
    #[serde(default)]
    pub(crate) reason: String,
}

const MAX_WEBHOOK_GRANT_USE_REQUEST_BYTES: usize = 4 * 1024;
const WEBHOOK_GRANT_USE_AUTHORITY_MALFORMED: &str =
    "the webhook grant check authority is malformed";

/// Main's answer to an ask: the object of the expected schema, and nothing
/// else. An answer that does not read is an error, never a yes.
fn webhook_grant_use_response(body: &[u8]) -> Result<WebhookGrantUseAnswer, RuntimeContextError> {
    let answer: WebhookGrantUseAnswer = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the webhook grant check response is malformed")
    })?;
    if answer.schema_version != WEBHOOK_GRANT_USE_SCHEMA {
        return Err(RuntimeContextError::InvalidResponse(
            "the webhook grant check response has an unexpected schema",
        ));
    }
    Ok(answer)
}

/// When the call is checked.
#[derive(Clone, Copy, Debug, Eq, PartialEq, serde::Serialize)]
#[serde(rename_all = "snake_case")]
pub(crate) enum DiscoveryCallPhase {
    /// Before a question: does the call need one.
    Judge,
    /// A person approved the call: may it still run.
    Dispatch,
}

/// The check of one call (`RuntimeDiscoveryClearanceRequest` in Main). The
/// person, the chat and the turn are Main's: the claim names the run.
#[derive(Clone, Debug, Eq, PartialEq, serde::Serialize)]
pub(crate) struct DiscoveryCallRequest<'a> {
    pub(crate) phase: DiscoveryCallPhase,
    pub(crate) call_id: &'a str,
    pub(crate) toolkit_name: &'a str,
    pub(crate) toolkit_type: &'a str,
    pub(crate) tool_name: &'a str,
    pub(crate) call_name: &'a str,
    pub(crate) argument_digest: &'a str,
    /// The version of the saved agent or pipeline that makes the call; empty
    /// for a toolkit of the chat.
    pub(crate) agent_version_id: &'a str,
    pub(crate) platform_tool: bool,
    pub(crate) always_ask: bool,
}

/// Main's verdict for one call.
#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
pub(crate) enum DiscoveryCallVerdict {
    Run,
    Ask,
    Refuse,
}

/// Main's answer to one check.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq)]
#[serde(deny_unknown_fields)]
pub(crate) struct DiscoveryCallAnswer {
    schema_version: String,
    pub(crate) verdict: DiscoveryCallVerdict,
    /// What the model reads for a call that does not run.
    #[serde(default)]
    pub(crate) message: String,
}

const MAX_DISCOVERY_CALL_REQUEST_BYTES: usize = 8 * 1024;
const DISCOVERY_CALL_AUTHORITY_MALFORMED: &str =
    "the authority of the check of a found tool's call is malformed";

/// Main's answer to a check: the object of the expected schema, and nothing
/// else. An answer that does not read is an error, never a yes.
fn discovery_call_response(body: &[u8]) -> Result<DiscoveryCallAnswer, RuntimeContextError> {
    let answer: DiscoveryCallAnswer = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the answer for a found tool's call is malformed")
    })?;
    if answer.schema_version != DISCOVERY_CLEARANCE_SCHEMA {
        return Err(RuntimeContextError::InvalidResponse(
            "the answer for a found tool's call has an unexpected schema",
        ));
    }
    Ok(answer)
}

/// The `hand_floor` tool's request (`RuntimeHandFloorRequest` in Main).
#[derive(Clone, Debug, serde::Serialize)]
pub(crate) struct HandFloorRequest {
    pub(crate) participant_ids: Vec<ParticipantId>,
    pub(crate) message: String,
}

const HAND_FLOOR_AUTHORITY_MALFORMED: &str = "the turn-taking request authority is malformed";

/// One tool of a proposed sub-agent's profile, as a reference.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize)]
pub(crate) struct ProposeAgentTool {
    pub(crate) key: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub(crate) toolkit_type: String,
}

/// The proposed sub-agent's profile, as `spawn_agent` made it. Main computes
/// the profile digest from it with the runtime's own algorithm.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize)]
pub(crate) struct ProposeAgentProfile {
    pub(crate) label: String,
    pub(crate) display_name: String,
    pub(crate) soul: String,
    pub(crate) avatar: String,
    /// `None` is a profile without a tool list (the child got its grants).
    pub(crate) tools: Option<Vec<ProposeAgentTool>>,
    /// The model `profile.model` named (#1825); empty for the parent's model,
    /// and then not sent, so the body is the one from before.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub(crate) model: String,
}

/// A suggested memory entry.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize)]
pub(crate) struct ProposeAgentSeed {
    pub(crate) kind: String,
    pub(crate) content: String,
}

/// The `propose_agent` tool's request (`agentproposal.Request` in Main).
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize)]
pub(crate) struct ProposeAgentRequest {
    pub(crate) ephemeral_agent_id: String,
    pub(crate) rationale: String,
    pub(crate) instructions: String,
    pub(crate) profile: ProposeAgentProfile,
    pub(crate) memory_seeds: Vec<ProposeAgentSeed>,
}

const PROPOSE_AGENT_AUTHORITY_MALFORMED: &str = "the agent proposal request authority is malformed";

/// Main's propose-agent answer: a JSON object of the expected schema with a
/// status.
fn propose_agent_response(body: &[u8]) -> Result<Value, RuntimeContextError> {
    let decoded: Value = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the agent proposal response is malformed")
    })?;
    if decoded.get("schema_version").and_then(Value::as_str) != Some(PROPOSE_AGENT_SCHEMA)
        || decoded.get("status").and_then(Value::as_str).is_none()
    {
        return Err(RuntimeContextError::InvalidResponse(
            "the agent proposal response has an unexpected schema",
        ));
    }
    Ok(decoded)
}

/// The exact narrowing of a demotion (`agentworkforce.Narrowing` in Main).
/// Every field only takes away; empty fields are left out.
#[derive(Clone, Debug, Default, PartialEq, Eq, serde::Serialize)]
pub(crate) struct DismissalNarrowing {
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub(crate) remove_toolkit_ids: Vec<ToolkitId>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub(crate) memory_review: bool,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub(crate) proactivity_off: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub(crate) remove_capabilities: Vec<String>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub(crate) remove_lead: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub(crate) toolkit_type_ceiling: Vec<String>,
}

impl DismissalNarrowing {
    /// Whether the narrowing takes nothing away.
    #[must_use]
    pub(crate) fn is_empty(&self) -> bool {
        self == &Self::default()
    }
}

/// The `propose_dismissal` tool's request (`storage.DismissalRequest` in
/// Main).
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize)]
pub(crate) struct ProposeDismissalRequest {
    pub(crate) application_id: ApplicationId,
    pub(crate) stage: String,
    pub(crate) rationale: String,
    #[serde(skip_serializing_if = "DismissalNarrowing::is_empty")]
    pub(crate) narrowing: DismissalNarrowing,
}

const PROPOSE_DISMISSAL_AUTHORITY_MALFORMED: &str =
    "the workforce proposal request authority is malformed";

/// Main's propose-dismissal answer: a JSON object of the expected schema
/// with a status.
fn propose_dismissal_response(body: &[u8]) -> Result<Value, RuntimeContextError> {
    let decoded: Value = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the workforce proposal response is malformed")
    })?;
    if decoded.get("schema_version").and_then(Value::as_str) != Some(PROPOSE_DISMISSAL_SCHEMA)
        || decoded.get("status").and_then(Value::as_str).is_none()
    {
        return Err(RuntimeContextError::InvalidResponse(
            "the workforce proposal response has an unexpected schema",
        ));
    }
    Ok(decoded)
}

/// A workforce manager's Marketplace tool call (`storage.MarketplaceWorkforceRequest`
/// in Main): the tool's name and its arguments, which Main validates again.
#[derive(Clone, Debug, PartialEq, serde::Serialize)]
pub(crate) struct MarketplaceWorkforceRequest {
    pub(crate) tool: &'static str,
    pub(crate) arguments: Value,
}

const MARKETPLACE_WORKFORCE_AUTHORITY_MALFORMED: &str =
    "the Marketplace tool request authority is malformed";

/// Main's Marketplace tool answer: a JSON object of the expected schema with a
/// status.
fn marketplace_workforce_response(body: &[u8]) -> Result<Value, RuntimeContextError> {
    let decoded: Value = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the Marketplace tool response is malformed")
    })?;
    if decoded.get("schema_version").and_then(Value::as_str) != Some(MARKETPLACE_WORKFORCE_SCHEMA)
        || decoded.get("status").and_then(Value::as_str).is_none()
    {
        return Err(RuntimeContextError::InvalidResponse(
            "the Marketplace tool response has an unexpected schema",
        ));
    }
    Ok(decoded)
}

/// Main's hand-floor answer: a JSON object of the expected schema.
fn hand_floor_response(body: &[u8]) -> Result<Value, RuntimeContextError> {
    let decoded: Value = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the turn-taking response is malformed")
    })?;
    if decoded.get("schema_version").and_then(Value::as_str) != Some(HAND_FLOOR_SCHEMA) {
        return Err(RuntimeContextError::InvalidResponse(
            "the turn-taking response has an unexpected schema",
        ));
    }
    Ok(decoded)
}

/// Every agent memory response carries these two, checked against the
/// accepted execution.
trait AgentMemoryEnvelope {
    fn schema_version(&self) -> &str;
    fn project_id(&self) -> ProjectId;
}

/// Main's answer to a remember call: the entry and the status it landed in
/// (`active` or `pending`).
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct AgentMemoryRemembered {
    schema_version: String,
    project_id: ProjectId,
    pub(crate) entry_id: String,
    pub(crate) status: String,
}

/// One recalled entry.
#[derive(Clone, Debug, Deserialize, serde::Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct AgentMemoryRecalledEntry {
    pub(crate) entry_id: String,
    pub(crate) kind: String,
    pub(crate) content: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub(crate) about_user: String,
    pub(crate) pinned: bool,
}

/// Main's answer to a recall call.
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct AgentMemoryRecalled {
    schema_version: String,
    project_id: ProjectId,
    pub(crate) entries: Vec<AgentMemoryRecalledEntry>,
}

/// Main's answer to a forget call.
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct AgentMemoryForgotten {
    schema_version: String,
    project_id: ProjectId,
    pub(crate) forgotten: bool,
}

macro_rules! agent_memory_envelope {
    ($($type:ty),*) => {$(
        impl AgentMemoryEnvelope for $type {
            fn schema_version(&self) -> &str {
                &self.schema_version
            }
            fn project_id(&self) -> ProjectId {
                self.project_id
            }
        }
    )*};
}
agent_memory_envelope!(
    AgentMemoryRemembered,
    AgentMemoryRecalled,
    AgentMemoryForgotten
);

const AGENT_MEMORY_AUTHORITY_MALFORMED: &str = "the agent memory request authority is malformed";

/// `FailedPrecondition` on a memory call means Main refused the ENTRY (a
/// secret, an agent without memory, a write the taint rule blocks), not
/// the claim.
const fn agent_memory_rejection() -> RuntimeContextError {
    RuntimeContextError::Rejected("the agent memory refused the request")
}

fn encode_agent_memory_body<T: serde::Serialize>(
    request: &T,
) -> Result<Vec<u8>, RuntimeContextError> {
    encode_bounded_body(request, MAX_AGENT_MEMORY_REQUEST_BYTES)
}

fn encode_bounded_body<T: serde::Serialize>(
    request: &T,
    max_bytes: usize,
) -> Result<Vec<u8>, RuntimeContextError> {
    let body = serde_json::to_vec(request)
        .map_err(|_| RuntimeContextError::InvalidConfiguration("the request is not encodable"))?;
    if body.len() > max_bytes {
        return Err(RuntimeContextError::ResourceExhausted(
            "the request exceeds the approved limit",
        ));
    }
    Ok(body)
}

fn agent_memory_response<T>(
    body: &[u8],
    schema: &str,
    binding: &RuntimeContextRedemptionBinding<'_>,
) -> Result<T, RuntimeContextError>
where
    T: for<'de> Deserialize<'de> + AgentMemoryEnvelope,
{
    let decoded: T = serde_json::from_slice(body).map_err(|_| {
        RuntimeContextError::InvalidResponse("the agent memory response is malformed")
    })?;
    if decoded.schema_version() != schema
        || !decoded.project_id().is_valid()
        || decoded.project_id().to_string() != binding.resource_project_id
    {
        return Err(RuntimeContextError::AuthorizationFailed(
            "the agent memory response does not match the accepted execution",
        ));
    }
    Ok(decoded)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct SkillWriteResponse {
    schema_version: String,
    project_id: ProjectId,
    skill_id: String,
    name: String,
    created: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ProjectContextWriteResponse {
    schema_version: String,
    project_id: ProjectId,
    content_bytes: u64,
    enabled: bool,
    created: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ArtifactListResponse {
    schema_version: String,
    project_id: ProjectId,
    bucket: String,
    files: Vec<ArtifactFileResponse>,
    truncated: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ArtifactFileResponse {
    name: String,
    byte_length: u64,
    media_type: String,
    modified_at: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ArtifactReadResponse {
    schema_version: String,
    project_id: ProjectId,
    bucket: String,
    name: String,
    media_type: String,
    byte_length: u64,
    char_length: u64,
    total_lines: u64,
    max_chars: u64,
    over_limit: bool,
    content: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ArtifactWriteResponse {
    schema_version: String,
    project_id: ProjectId,
    bucket: String,
    name: String,
    media_type: String,
    byte_length: u64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ArtifactDeleteResponse {
    schema_version: String,
    project_id: ProjectId,
    bucket: String,
    name: String,
    deleted: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ApplicationVersionResponse {
    schema_version: String,
    project_id: ProjectId,
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
    #[serde(default)]
    frozen_definition_sha256: OptionalFrozenDefinitionDigest,
    version_details: Map<String, Value>,
    /// ADR-0044 decision 3: the declared data classes. Omitted when none.
    #[serde(default)]
    data_classes: Vec<String>,
}

/// Omission supports legacy responses. Present null is not an omission.
#[derive(Default)]
struct OptionalFrozenDefinitionDigest(Option<[u8; 32]>);

impl<'de> Deserialize<'de> for OptionalFrozenDefinitionDigest {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: Deserializer<'de>,
    {
        let value = String::deserialize(deserializer)?;
        let bytes = value.as_bytes();
        if bytes.len() != 64
            || !bytes
                .iter()
                .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(byte))
        {
            return Err(serde::de::Error::custom(
                "the frozen application definition digest is malformed",
            ));
        }
        let nibble = |byte: u8| {
            if byte.is_ascii_digit() {
                byte - b'0'
            } else {
                byte - b'a' + 10
            }
        };
        let mut digest = [0_u8; 32];
        for (output, pair) in digest.iter_mut().zip(bytes.as_chunks::<2>().0) {
            *output = (nibble(pair[0]) << 4) | nibble(pair[1]);
        }
        Ok(Self(Some(digest)))
    }
}

struct SecretToken(Zeroizing<String>);

impl<'de> Deserialize<'de> for SecretToken {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: Deserializer<'de>,
    {
        String::deserialize(deserializer)
            .map(Zeroizing::new)
            .map(Self)
    }
}

#[path = "code_debug.rs"]
mod code_debug;

/// A failed `RedeemCredential` call, by status code. Stable codes only.
fn redeem_status(status: &Status) -> RedeemFailure {
    match status.code() {
        Code::Unauthenticated | Code::PermissionDenied => {
            RedeemFailure::new("governed.claim_rejected", false)
        }
        Code::NotFound | Code::Unimplemented => {
            RedeemFailure::new("governed.redeem_not_served", false)
        }
        Code::InvalidArgument | Code::FailedPrecondition => {
            RedeemFailure::new("governed.redeem_refused", false)
        }
        Code::DeadlineExceeded => RedeemFailure::new("governed.redeem_timeout", true),
        _ => RedeemFailure::new("governed.redeem_unavailable", true),
    }
}

/// The response, as the runtime's redacted types. The envelope's map moves
/// into zeroizing strings; nothing of it is logged.
fn credential_response(
    response: RedeemCredentialResponseV1,
) -> Result<RedeemOutcome, RedeemFailure> {
    match response.result {
        Some(redeem_credential_response_v1::Result::Envelope(envelope)) => {
            let kind = match CredentialEnvelopeKindV1::try_from(envelope.kind) {
                Ok(CredentialEnvelopeKindV1::Static) => EnvelopeKind::Static,
                Ok(CredentialEnvelopeKindV1::OauthAccess) => EnvelopeKind::OauthAccess,
                Ok(CredentialEnvelopeKindV1::DynamicLease) => EnvelopeKind::DynamicLease,
                _ => return Err(RedeemFailure::new("governed.envelope_malformed", false)),
            };
            let material = envelope
                .material
                .into_iter()
                .map(|(key, value)| (key, Zeroizing::new(value)))
                .collect();
            Ok(RedeemOutcome::Envelope(
                CredentialEnvelope::new(
                    envelope.redemption_id,
                    kind,
                    material,
                    envelope.not_after_unix_millis,
                    envelope.target_identity,
                )
                .with_obligations(envelope.obligations)
                .with_decision_id(envelope.decision_id),
            ))
        }
        Some(redeem_credential_response_v1::Result::Denial(denial)) => {
            Ok(RedeemOutcome::Denial(CredentialRedeemDenial::new(
                &denial.code,
                denial.decision_id,
                denial.authorization_reference,
            )))
        }
        None => Err(RedeemFailure::new("governed.response_malformed", false)),
    }
}
