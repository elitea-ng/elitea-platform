//! Claim-scoped direct toolkit materialization and read execution.

use std::fmt;
use std::sync::Arc;

use serde_json::{Map, Value};

use super::direct_execution::{
    DirectToolkitExecutionErrorCode, DirectToolkitInvocation, execute_read_only_toolsets,
    execute_test_toolsets,
};
use super::{
    AdkHttpMcpConnector, ArtifactToolAuthority, DirectToolkitRequest, FrozenToolKind,
    IndexToolSupport, IndexToolsWithheld, McpConnector, McpFailureCause,
    McpMaterializationErrorCode, ToolsetMaterializationErrorCode,
    materialize_configured_toolsets_with_authorities_governed, materialize_governed_mcp_toolsets,
    materialize_mcp_toolsets_with_tokens_and_authorization,
};
use elitea_agent_runtime::toolkits::governed::GovernedOperationClient;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum DirectToolkitRuntimeErrorCode {
    InvalidInput,
    InvalidConfiguration,
    ResourceExhausted,
    UnsupportedToolkit,
    ToolNotSelected,
    ToolBlocked,
    SensitiveToolUnavailable,
    EffectfulToolUnavailable,
    AuthorizationRequired,
    DependencyUnavailable,
    ToolError,
    DeadlineExceeded,
}

#[derive(Clone)]
pub(crate) struct DirectToolkitRuntimeError {
    code: DirectToolkitRuntimeErrorCode,
    retryable: bool,
    authorization: Option<Box<super::DelegatedAuthorizationRequirement>>,
    /// #3598: why the toolkit's stored settings or credential cannot be used,
    /// as the person reads it; carries no configuration value.
    configuration_reason: Option<&'static str>,
    /// #4249: why the tool failed, in the tool's own bounded and redacted
    /// words; only a `ToolError` has it.
    tool_message: Option<Box<str>>,
    /// #4053: why an MCP server could not be listed, when its transport said
    /// (an unreachable host, a refused connection, an untrusted certificate, a
    /// timeout, an HTTP status). Only a `DependencyUnavailable` of an MCP
    /// server has it. It names no host, address, certificate or error text,
    /// and a host the egress guard refuses has the same one as a host that
    /// does not resolve.
    discovery_cause: Option<McpFailureCause>,
}

impl DirectToolkitRuntimeError {
    #[must_use]
    pub(crate) const fn code(&self) -> DirectToolkitRuntimeErrorCode {
        self.code
    }

    /// Why the toolkit's settings or credential cannot be used (#3598);
    /// `None` for every other failure.
    #[must_use]
    pub(crate) const fn configuration_reason(&self) -> Option<&'static str> {
        self.configuration_reason
    }

    /// Why the tool failed, as the tool tells its reader (#4249).
    #[must_use]
    pub(crate) fn tool_message(&self) -> Option<&str> {
        self.tool_message.as_deref()
    }

    /// Why an MCP server could not be listed (#4053); `None` when unknown.
    #[must_use]
    pub(crate) const fn discovery_cause(&self) -> Option<McpFailureCause> {
        self.discovery_cause
    }

    pub(crate) fn authorization(&self) -> Option<&super::DelegatedAuthorizationRequirement> {
        self.authorization.as_deref()
    }

    #[must_use]
    pub(crate) const fn retryable(&self) -> bool {
        self.retryable
    }
}

impl fmt::Debug for DirectToolkitRuntimeError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("DirectToolkitRuntimeError")
            .field("code", &self.code)
            .field("retryable", &self.retryable)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for DirectToolkitRuntimeError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self.code {
            DirectToolkitRuntimeErrorCode::InvalidInput => "the direct toolkit input is invalid",
            DirectToolkitRuntimeErrorCode::InvalidConfiguration => {
                "the direct toolkit configuration is invalid"
            }
            DirectToolkitRuntimeErrorCode::ResourceExhausted => {
                "the direct toolkit execution exceeds its approved bounds"
            }
            DirectToolkitRuntimeErrorCode::UnsupportedToolkit => {
                "the direct toolkit family is not supported by this worker"
            }
            DirectToolkitRuntimeErrorCode::ToolNotSelected => {
                "the direct toolkit operation is not selected"
            }
            DirectToolkitRuntimeErrorCode::ToolBlocked => "the direct toolkit operation is blocked",
            DirectToolkitRuntimeErrorCode::SensitiveToolUnavailable => {
                "sensitive direct toolkit execution is unavailable"
            }
            DirectToolkitRuntimeErrorCode::EffectfulToolUnavailable => {
                "effectful direct toolkit execution is unavailable"
            }
            DirectToolkitRuntimeErrorCode::AuthorizationRequired => {
                "the direct toolkit operation requires authorization"
            }
            DirectToolkitRuntimeErrorCode::ToolError => "the toolkit operation failed",
            DirectToolkitRuntimeErrorCode::DependencyUnavailable => {
                "the direct toolkit dependency is unavailable"
            }
            DirectToolkitRuntimeErrorCode::DeadlineExceeded => {
                "the direct toolkit operation exceeded its deadline"
            }
        })
    }
}

impl std::error::Error for DirectToolkitRuntimeError {}

pub(crate) struct DirectToolkitRuntime {
    mcp_connector: Arc<dyn McpConnector>,
    /// The command's governed seam (ADR-0039, #1474); `None` for a legacy
    /// command, whose toolkit keeps its claim-time settings.
    governed: Option<Arc<GovernedOperationClient>>,
    /// Private database egress permits (`ELITEA_DB_EGRESS_ALLOWLIST`); empty
    /// by default so private database targets fail closed.
    db_egress_permits: Arc<elitea_agent_runtime::toolkits::DbEgressPermitSet>,
}

impl Default for DirectToolkitRuntime {
    fn default() -> Self {
        Self {
            mcp_connector: Arc::new(AdkHttpMcpConnector::new()),
            governed: None,
            db_egress_permits: Arc::new(
                elitea_agent_runtime::toolkits::DbEgressPermitSet::default(),
            ),
        }
    }
}

impl DirectToolkitRuntime {
    /// A runtime over `mcp_connector` (production's carries the platform
    /// client identity for the internal MCP builders).
    #[must_use]
    pub(crate) fn new(mcp_connector: Arc<dyn McpConnector>) -> Self {
        Self {
            mcp_connector,
            governed: None,
            db_egress_permits: Arc::new(
                elitea_agent_runtime::toolkits::DbEgressPermitSet::default(),
            ),
        }
    }

    /// Bind the deployment's private database egress permits
    /// (`ELITEA_DB_EGRESS_ALLOWLIST`).
    #[must_use]
    pub(crate) fn with_db_egress_permits(
        mut self,
        db_egress_permits: Arc<elitea_agent_runtime::toolkits::DbEgressPermitSet>,
    ) -> Self {
        self.db_egress_permits = db_egress_permits;
        self
    }

    /// The same runtime for one command, with that command's governed seam
    /// (#1474). With `Some`, a credentialed toolkit redeems per invocation
    /// and an MCP connection redeems its listing and its call; a toolkit or
    /// connection the run cannot govern is unsupported. `None` is the legacy
    /// path, unchanged.
    #[must_use]
    pub(crate) fn for_command(&self, governed: Option<Arc<GovernedOperationClient>>) -> Self {
        Self {
            mcp_connector: Arc::clone(&self.mcp_connector),
            governed,
            db_egress_permits: Arc::clone(&self.db_egress_permits),
        }
    }

    /// Materialize and execute exactly one read-only selected operation.
    ///
    /// No retry occurs here. command redelivery may repeat the provider read only
    /// because the final tool object is independently required to declare
    /// `is_read_only()` immediately before invocation.
    ///
    /// The index tools are not served here, by design (ADR-0030 I1, review
    /// round 1): a `toolkit.execute.read.v1` claim carries no vector token,
    /// and Main freezes no catalog on this path, so the two sides agree.
    pub(crate) async fn execute(
        &self,
        request: &DirectToolkitRequest,
        execution_id: &str,
        call_id: &str,
    ) -> Result<Value, DirectToolkitRuntimeError> {
        let toolsets = self
            .materialize(
                request,
                IndexToolSupport::Withheld(IndexToolsWithheld::NotServedOnThisPath),
                None,
            )
            .await?;
        let invocation = DirectToolkitInvocation::new(
            request.toolkit_type().to_owned(),
            request.toolkit_name().to_owned(),
            request.tool_name().to_owned(),
            execution_id.to_owned(),
            call_id.to_owned(),
            request.arguments().clone(),
        )
        .map_err(|error| map_execution_error(&error))?;
        execute_read_only_toolsets(toolsets, invocation, request.policy())
            .await
            .map_err(|error| {
                let mapped = map_execution_error(&error);
                log_direct_toolkit_failure("execute", request, execution_id, call_id, &mapped);
                mapped
            })
    }
    /// Run one tool of one configured toolkit (`toolkit.call_tool.v1`).
    /// `artifacts` is the claim's Office-host authority, lent for the
    /// families that act on platform objects and the images API (`pptx`,
    /// `imagegen`); withheld, those toolkits are unsupported here.
    /// `index_tools` is the claim's index-tool authority, lent when the call
    /// names an index tool of a toolkit that carries an index catalog and
    /// this worker has a vector store (ADR-0030 I1); withheld, an index tool
    /// is an unknown tool here.
    pub(crate) async fn execute_test(
        &self,
        request: &DirectToolkitRequest,
        execution_id: &str,
        call_id: &str,
        index_tools: IndexToolSupport<'_>,
        artifacts: Option<&ArtifactToolAuthority>,
    ) -> Result<Value, DirectToolkitRuntimeError> {
        let toolsets = self.materialize(request, index_tools, artifacts).await?;
        let invocation = DirectToolkitInvocation::new(
            request.toolkit_type().to_owned(),
            request.toolkit_name().to_owned(),
            request.tool_name().to_owned(),
            execution_id.to_owned(),
            call_id.to_owned(),
            request.arguments().clone(),
        )
        .map_err(|error| map_execution_error(&error))?;
        execute_test_toolsets(toolsets, invocation, request.policy())
            .await
            .map_err(|error| {
                let mapped = map_execution_error(&error);
                log_direct_toolkit_failure("execute_test", request, execution_id, call_id, &mapped);
                mapped
            })
    }

    /// List one configured toolkit's tools. The index tools are not listed
    /// (see [`Self::execute`]): Main freezes no catalog on this path.
    pub(crate) async fn discover(
        &self,
        request: &DirectToolkitRequest,
        artifacts: Option<&ArtifactToolAuthority>,
    ) -> Result<Value, DirectToolkitRuntimeError> {
        let toolsets = self
            .materialize(
                request,
                IndexToolSupport::Withheld(IndexToolsWithheld::NotServedOnThisPath),
                artifacts,
            )
            .await?;
        let frozen = super::tool_binding::freeze_toolsets(toolsets, "elitea-toolkit-discovery")
            .await
            .map_err(|_| failure(DirectToolkitRuntimeErrorCode::DependencyUnavailable, true))?;
        let mut tools = Vec::new();
        let mut schemas = Map::new();
        for toolset in frozen {
            for tool in toolset.tools() {
                if schemas.contains_key(tool.name()) {
                    return Err(failure(
                        DirectToolkitRuntimeErrorCode::InvalidConfiguration,
                        false,
                    ));
                }
                tools
                    .push(serde_json::json!({"name":tool.name(),"description":tool.description()}));
                schemas.insert(
                    tool.name().to_owned(),
                    tool.parameters_schema()
                        .unwrap_or_else(|| serde_json::json!({})),
                );
            }
        }
        let result = serde_json::json!({"tools":tools,"args_schemas":schemas});
        if serde_json::to_vec(&result)
            .map_err(|_| failure(DirectToolkitRuntimeErrorCode::InvalidInput, false))?
            .len()
            > 1024 * 1024
        {
            return Err(failure(
                DirectToolkitRuntimeErrorCode::ResourceExhausted,
                false,
            ));
        }
        Ok(result)
    }

    /// The one MCP connection of a direct call: governed (#1474) or legacy.
    /// A governed connection the run cannot govern is unsupported here, as
    /// the lane has no run notice to name it in.
    async fn materialize_mcp(
        &self,
        admitted: &super::AdmittedToolSnapshot<'_>,
        request: &DirectToolkitRequest,
        tokens: &Map<String, Value>,
    ) -> Result<
        (
            Vec<Arc<dyn adk_rust::Toolset>>,
            super::DelegatedAuthorizationCatalog,
        ),
        super::McpMaterializationError,
    > {
        let Some(governed) = self.governed.as_ref() else {
            return materialize_mcp_toolsets_with_tokens_and_authorization(
                admitted,
                self.mcp_connector.as_ref(),
                request.policy(),
                tokens,
            )
            .await;
        };
        let built = materialize_governed_mcp_toolsets(
            admitted,
            &self.mcp_connector,
            request.policy(),
            governed,
        )
        .await?;
        if !built.left_out.is_empty() {
            // No toolset: the caller answers `UnsupportedToolkit`.
            return Ok((Vec::new(), built.delegated_authorization));
        }
        Ok((built.toolsets, built.delegated_authorization))
    }

    fn effective_policy(&self, request: &DirectToolkitRequest) -> Arc<super::ToolAdmissionPolicy> {
        Arc::new(
            request
                .policy()
                .as_ref()
                .clone()
                .with_db_egress_permits(Arc::clone(&self.db_egress_permits)),
        )
    }

    async fn materialize(
        &self,
        request: &DirectToolkitRequest,
        index_tools: IndexToolSupport<'_>,
        artifacts: Option<&ArtifactToolAuthority>,
    ) -> Result<Vec<Arc<dyn adk_rust::Toolset>>, DirectToolkitRuntimeError> {
        let snapshot = request.snapshot().map_err(|error| match error.code() {
            super::DirectToolkitRequestErrorCode::InvalidInput
            | super::DirectToolkitRequestErrorCode::IncompatibleVersion => {
                failure(DirectToolkitRuntimeErrorCode::InvalidInput, false)
            }
            super::DirectToolkitRequestErrorCode::ResourceExhausted => {
                failure(DirectToolkitRuntimeErrorCode::ResourceExhausted, false)
            }
        })?;
        let kind = snapshot
            .iter()
            .next()
            .map(super::snapshot::FrozenToolReference::kind)
            .ok_or_else(|| failure(DirectToolkitRuntimeErrorCode::InvalidInput, false))?;
        let policy = self.effective_policy(request);
        let admitted = snapshot.apply_policy(&policy);
        if admitted.len() != 1 {
            return Err(failure(DirectToolkitRuntimeErrorCode::ToolBlocked, false));
        }
        let tokens = request.tokens();
        let toolsets = match kind {
            FrozenToolKind::Configured => {
                let (toolsets, authorization) =
                    materialize_configured_toolsets_with_authorities_governed(
                        &admitted,
                        &policy,
                        tokens,
                        artifacts,
                        index_tools,
                        self.governed.as_ref(),
                    )
                    .await
                    .map_err(|error| match error.code() {
                        // #3598: the person sees why the stored settings or
                        // credential cannot be used, not a generic failure.
                        ToolsetMaterializationErrorCode::InvalidConfiguration => {
                            invalid_configuration(error.refusal_reason())
                        }
                        ToolsetMaterializationErrorCode::UnsupportedToolkit => {
                            failure(DirectToolkitRuntimeErrorCode::UnsupportedToolkit, false)
                        }
                        ToolsetMaterializationErrorCode::DependencyUnavailable => {
                            failure(DirectToolkitRuntimeErrorCode::DependencyUnavailable, true)
                        }
                        ToolsetMaterializationErrorCode::ResourceExhausted => {
                            failure(DirectToolkitRuntimeErrorCode::ResourceExhausted, false)
                        }
                    })?;
                if let Some(requirement) = authorization
                    .requirement_for_direct(request.toolkit_name(), request.tool_name())
                {
                    return Err(authorization_failure(requirement.clone()));
                }
                toolsets
            }
            FrozenToolKind::Mcp => {
                let refused_before = egress_refusals(request);
                let (toolsets, authorization) = self
                    .materialize_mcp(&admitted, request, tokens)
                    .await
                    .map_err(|error| match error.code() {
                        McpMaterializationErrorCode::InvalidConfiguration => {
                            failure(DirectToolkitRuntimeErrorCode::InvalidConfiguration, false)
                        }
                        McpMaterializationErrorCode::ResourceExhausted => {
                            failure(DirectToolkitRuntimeErrorCode::ResourceExhausted, false)
                        }
                        McpMaterializationErrorCode::AuthorizationRequired => {
                            failure(DirectToolkitRuntimeErrorCode::AuthorizationRequired, false)
                        }
                        McpMaterializationErrorCode::DependencyUnavailable => {
                            unreachable_server(error.cause())
                        }
                        // Unsupported authority, retired SSE and the OAuth-app refusals:
                        // none can succeed on retry.
                        _ => failure(DirectToolkitRuntimeErrorCode::UnsupportedToolkit, false),
                    })?;
                if let Some(requirement) = authorization
                    .requirement_for_direct(request.toolkit_name(), request.tool_name())
                {
                    return Err(authorization_failure(requirement.clone()));
                }
                // #4053: a server the run's egress rules refuse is left out
                // of the toolsets (no tool is selected to name it). It reads
                // as the same unreachable host as one that does not resolve,
                // not as a toolkit this worker cannot list.
                if toolsets.is_empty() && egress_refusals(request) > refused_before {
                    return Err(unreachable_server(Some(McpFailureCause::HostUnreachable)));
                }
                toolsets
            }
            FrozenToolKind::Application => {
                return Err(failure(
                    DirectToolkitRuntimeErrorCode::UnsupportedToolkit,
                    false,
                ));
            }
        };

        if toolsets.is_empty() {
            return Err(failure(
                DirectToolkitRuntimeErrorCode::UnsupportedToolkit,
                false,
            ));
        }
        Ok(toolsets)
    }
}

fn log_direct_toolkit_failure(
    operation: &'static str,
    request: &DirectToolkitRequest,
    execution_id: &str,
    call_id: &str,
    error: &DirectToolkitRuntimeError,
) {
    if matches!(
        error.code(),
        DirectToolkitRuntimeErrorCode::AuthorizationRequired
    ) {
        return;
    }
    let fault_code = match error.code() {
        DirectToolkitRuntimeErrorCode::DeadlineExceeded => {
            elitea_faults::codes::PIPELINE_TOOLKIT_TIMEOUT
        }
        _ => elitea_faults::codes::PIPELINE_TOOLKIT_FAILED,
    };
    elitea_faults::fault!(
        tracing::Level::ERROR,
        code = fault_code,
        event = "direct_toolkit_runtime_failed",
        operation = operation,
        toolkit_type = request.toolkit_type(),
        execution_id = execution_id,
        call_id = call_id,
        runtime_error = ?error.code(),
        retryable = error.retryable()
    );
}

fn map_execution_error(
    error: &super::direct_execution::DirectToolkitExecutionError,
) -> DirectToolkitRuntimeError {
    let code = match error.code() {
        DirectToolkitExecutionErrorCode::InvalidInput => {
            DirectToolkitRuntimeErrorCode::InvalidInput
        }
        DirectToolkitExecutionErrorCode::InvalidConfiguration => {
            DirectToolkitRuntimeErrorCode::InvalidConfiguration
        }
        DirectToolkitExecutionErrorCode::ResourceExhausted => {
            DirectToolkitRuntimeErrorCode::ResourceExhausted
        }
        DirectToolkitExecutionErrorCode::ToolNotSelected => {
            DirectToolkitRuntimeErrorCode::ToolNotSelected
        }
        DirectToolkitExecutionErrorCode::ToolBlocked => DirectToolkitRuntimeErrorCode::ToolBlocked,
        DirectToolkitExecutionErrorCode::SensitiveToolUnavailable => {
            DirectToolkitRuntimeErrorCode::SensitiveToolUnavailable
        }
        DirectToolkitExecutionErrorCode::EffectfulToolUnavailable => {
            DirectToolkitRuntimeErrorCode::EffectfulToolUnavailable
        }
        DirectToolkitExecutionErrorCode::AuthorizationRequired => {
            DirectToolkitRuntimeErrorCode::AuthorizationRequired
        }
        DirectToolkitExecutionErrorCode::ToolError => DirectToolkitRuntimeErrorCode::ToolError,
        DirectToolkitExecutionErrorCode::DependencyUnavailable => {
            DirectToolkitRuntimeErrorCode::DependencyUnavailable
        }
        DirectToolkitExecutionErrorCode::DeadlineExceeded => {
            DirectToolkitRuntimeErrorCode::DeadlineExceeded
        }
    };
    if let Some(requirement) = error.authorization() {
        return authorization_failure(requirement.clone());
    }
    DirectToolkitRuntimeError {
        tool_message: error.visible_message().map(Box::from),
        ..failure(code, error.retryable())
    }
}

/// How many requests the run's egress rules have refused so far. A rise
/// across one materialization is that materialization's own refusal.
fn egress_refusals(request: &DirectToolkitRequest) -> u64 {
    request
        .policy()
        .egress()
        .summary()
        .refused
        .iter()
        .map(|host| host.count)
        .sum()
}

/// A server that could not be listed, with the cause its transport named.
fn unreachable_server(cause: Option<McpFailureCause>) -> DirectToolkitRuntimeError {
    DirectToolkitRuntimeError {
        discovery_cause: cause,
        ..failure(DirectToolkitRuntimeErrorCode::DependencyUnavailable, true)
    }
}

fn authorization_failure(
    requirement: super::DelegatedAuthorizationRequirement,
) -> DirectToolkitRuntimeError {
    DirectToolkitRuntimeError {
        code: DirectToolkitRuntimeErrorCode::AuthorizationRequired,
        retryable: false,
        authorization: Some(Box::new(requirement)),
        configuration_reason: None,
        tool_message: None,
        discovery_cause: None,
    }
}

#[cfg(test)]
pub(crate) const fn test_error(code: DirectToolkitRuntimeErrorCode) -> DirectToolkitRuntimeError {
    failure(code, false)
}

#[cfg(test)]
pub(crate) fn test_tool_error(message: &str) -> DirectToolkitRuntimeError {
    DirectToolkitRuntimeError {
        tool_message: Some(Box::from(message)),
        ..failure(DirectToolkitRuntimeErrorCode::ToolError, false)
    }
}

#[cfg(test)]
pub(crate) const fn test_configuration_error(reason: &'static str) -> DirectToolkitRuntimeError {
    invalid_configuration(Some(reason))
}

const fn failure(
    code: DirectToolkitRuntimeErrorCode,
    retryable: bool,
) -> DirectToolkitRuntimeError {
    DirectToolkitRuntimeError {
        code,
        retryable,
        authorization: None,
        configuration_reason: None,
        tool_message: None,
        discovery_cause: None,
    }
}

/// A toolkit whose stored settings or credential cannot be used (#3598),
/// with the reason the person reads when it is known.
const fn invalid_configuration(reason: Option<&'static str>) -> DirectToolkitRuntimeError {
    DirectToolkitRuntimeError {
        code: DirectToolkitRuntimeErrorCode::InvalidConfiguration,
        retryable: false,
        authorization: None,
        configuration_reason: reason,
        tool_message: None,
        discovery_cause: None,
    }
}

#[cfg(test)]
mod shared_tests {
    use super::*;
    use serde_json::json;

    fn settings() -> Vec<u8> {
        serde_json::to_vec(&json!({
            "openapi_configuration": {},
            "spec": {"openapi":"3.0.3", "servers":[{"url":"https://example.invalid"}],
                "paths": {"/read":{"get":{"operationId":"read","responses":{"200":{"description":"ok"}}}},
                    "/write":{"post":{"operationId":"write","responses":{"200":{"description":"ok"}}}}}},
            "selected_tools": ["read"]
        })).expect("settings")
    }

    #[tokio::test]
    async fn standalone_discovery_reuses_native_selection_without_provider_execution() {
        let request = DirectToolkitRequest::parse_discovery(
            "openapi",
            "00000000-0000-0000-0000-000000000019",
            &settings(),
            br#"{"toolkit_security":{}}"#,
        )
        .expect("request");
        let result = DirectToolkitRuntime::default()
            .discover(&request, None)
            .await
            .expect("descriptors");
        assert_eq!(result["tools"].as_array().expect("tools").len(), 1);
        assert_eq!(result["tools"][0]["name"], "read");
        assert!(result["args_schemas"].get("read").is_some());
        assert!(result["args_schemas"].get("write").is_none());
    }

    #[tokio::test]
    async fn test_authentication_guard_retains_exact_configuration_before_tool_execution() {
        let mut settings: Value = serde_json::from_slice(&settings()).expect("settings");
        settings["openapi_configuration"] = json!({
            "client_id":"client-id", "client_secret":"stored-secret", "configuration_uuid":"config-1",
            "oauth_discovery_endpoint":"https://login.example.test/tenant", "scope":"records.read"
        });
        let config = serde_json::to_vec(
            &json!({"id": "00000000-0000-0000-0000-000000000007","type":"openapi","toolkit_name":"saved","settings":settings}),
        )
        .expect("config");
        let request = DirectToolkitRequest::parse_call("openapi", "00000000-0000-0000-0000-000000000007", "read", &config, b"{}",
            br#"{"toolkit_security":{},"llm_model":"selected-model","llm_configuration":{"temperature":0.2}}"#).expect("request");
        let error = DirectToolkitRuntime::default()
            .execute_test(
                &request,
                "execution",
                "call",
                IndexToolSupport::Withheld(IndexToolsWithheld::NotServedOnThisPath),
                None,
            )
            .await
            .expect_err("pre-invocation auth");
        let requirement = error.authorization().expect("safe challenge");
        assert_eq!(requirement.toolkit_name(), "saved");
        assert_eq!(requirement.toolkit_type(), "openapi");
        assert_eq!(requirement.server_url(), "https://example.invalid");
        assert_eq!(
            requirement.resource_metadata().expect("metadata")["configuration_uuid"],
            "config-1"
        );
        assert!(!format!("{error:?} {error}").contains("stored-secret"));
        let wrong_context = br#"{"toolkit_security":{},"mcp_tokens":{"config-2:https://login.example.test/tenant":{"access_token":"token"}}}"#;
        let wrong_request = DirectToolkitRequest::parse_call(
            "openapi",
            "00000000-0000-0000-0000-000000000007",
            "read",
            &config,
            b"{}",
            wrong_context,
        )
        .expect("request");
        assert!(
            DirectToolkitRuntime::default()
                .materialize(
                    &wrong_request,
                    IndexToolSupport::Withheld(IndexToolsWithheld::NotServedOnThisPath),
                    None
                )
                .await
                .err()
                .expect("wrong authority")
                .authorization()
                .is_some()
        );
        let context = br#"{"toolkit_security":{},"mcp_tokens":{"config-1:https://login.example.test/tenant":{"access_token":"token"}}}"#;
        let authorized = DirectToolkitRequest::parse_call(
            "openapi",
            "00000000-0000-0000-0000-000000000007",
            "read",
            &config,
            b"{}",
            context,
        )
        .expect("request");
        assert_eq!(
            DirectToolkitRuntime::default()
                .materialize(
                    &authorized,
                    IndexToolSupport::Withheld(IndexToolsWithheld::NotServedOnThisPath),
                    None
                )
                .await
                .expect("authorized toolset")
                .len(),
            1
        );
    }

    #[test]
    fn shared_requests_require_identity_and_authoritative_policy() {
        let config = serde_json::to_vec(&json!({"id": "00000000-0000-0000-0000-000000000007","type":"openapi","toolkit_name":"saved",
            "settings":serde_json::from_slice::<Value>(&settings()).expect("settings")}))
        .expect("config");
        assert!(
            DirectToolkitRequest::parse_call(
                "openapi",
                "00000000-0000-0000-0000-000000000008",
                "read",
                &config,
                b"{}",
                br#"{"toolkit_security":{}}"#
            )
            .is_err()
        );
        assert!(
            DirectToolkitRequest::parse_call(
                "openapi",
                "00000000-0000-0000-0000-000000000007",
                "read",
                &config,
                b"{}",
                b"{}"
            )
            .is_err()
        );
        assert!(
            DirectToolkitRequest::parse_call(
                "openapi",
                "00000000-0000-0000-0000-000000000007",
                "read",
                &config,
                b"{}",
                br#"{"toolkit_security":{"blocked_toolkits":["openapi"]}}"#
            )
            .is_err()
        );
        assert!(
            DirectToolkitRequest::parse_call(
                "openapi",
                "00000000-0000-0000-0000-000000000007",
                "read",
                &config,
                b"{}",
                br#"{"toolkit_security":{},"llm_model":"supplied-model"}"#
            )
            .is_ok()
        );
        assert!(
            DirectToolkitRequest::parse_call(
                "openapi",
                "00000000-0000-0000-0000-000000000007",
                "read",
                &config,
                b"{}",
                br#"{"toolkit_security":{}}"#
            )
            .is_ok()
        );
    }

    /// #3598: a direct run of a Jira toolkit saved without a credential keeps
    /// the missing-credential reason, so the person reads what to fix.
    #[tokio::test]
    async fn a_direct_run_of_a_toolkit_without_a_credential_keeps_the_reason() {
        let config = serde_json::to_vec(&json!({
            "id": "00000000-0000-0000-0000-000000000007", "type": "jira", "toolkit_name": "qa-tk-bad",
            "settings": {"selected_tools": ["search_using_jql"]}
        }))
        .expect("config");
        let request = DirectToolkitRequest::parse_call(
            "jira",
            "00000000-0000-0000-0000-000000000007",
            "search_using_jql",
            &config,
            br#"{"jql":"project = QA"}"#,
            br#"{"toolkit_security":{}}"#,
        )
        .expect("request");
        let error = DirectToolkitRuntime::default()
            .execute_test(
                &request,
                "execution",
                "call",
                IndexToolSupport::Withheld(IndexToolsWithheld::NotServedOnThisPath),
                None,
            )
            .await
            .expect_err("a toolkit without a credential cannot run");
        assert_eq!(
            error.code(),
            DirectToolkitRuntimeErrorCode::InvalidConfiguration
        );
        let reason = error.configuration_reason().expect("the reason");
        assert!(reason.contains("no usable credential"), "{reason}");
    }
}
