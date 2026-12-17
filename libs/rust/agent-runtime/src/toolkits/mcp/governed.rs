//! Governed remote MCP connections (ADR-0039, issue #1123).
//!
//! On a governed run no MCP connection holds a credential from claim time.
//! A remote server's access token is redeemed through the run's
//! [`GovernedOperationClient`] (the same `RedeemCredential` path the
//! configured toolkits use) and checked against the server's canonical
//! resource URI before any byte reaches the server:
//!
//! - building the toolkit redeems `mcp.tools.list` ONCE (empty resource),
//!   lists the server's tools over a session that carries only that token,
//!   keeps the tools' declarations and drops the session and the token. The
//!   connections are listed concurrently, at most
//!   [`MAX_CONCURRENT_LISTINGS`] at a time. A listing the server refuses or
//!   cannot answer (a 401 for a narrow scope, a timeout, a malformed list)
//!   leaves that one connection out, named in the run notice; it does not
//!   end the run;
//! - each tool call redeems `mcp.tool.call` on `mcp:tool/<name>`. The call
//!   runs on a session to that one server whose only credential is
//!   `Authorization: Bearer <token>`, through ADK's own MCP tool (task
//!   polling and input rounds included).
//!
//! The session is reused per (run build, server, token generation)
//! (`session.rs`, #1474): a later call that redeems the SAME token for the
//! same server uses the open session and its listing, and a new token opens
//! a new session. No session outlives the latest redemption of its token,
//! and no session or token of one server is used for another.
//!
//! The same path serves an ordinary agent, a nested agent and a saved
//! pipeline (#1474): each builds its toolsets from its own version's frozen
//! references, and Main checks each redemption against the references it
//! froze for the run.
//!
//! Only a saved direct `mcp` toolkit is governable: a connection with no
//! toolkit id Main can bind a grant to, a prebuilt or internal server, or a
//! toolkit whose own headers carry a credential is left out as not
//! governable, before any redemption. The tool-list cache is never used.
//! The token is never logged, never put in a tool result and never sent to
//! another server.

use std::sync::Arc;
use std::time::Duration;

mod session;

use adk_core::{AdkError, ErrorCategory, ErrorComponent, Tool, ToolContext, Toolset};
use async_trait::async_trait;
use futures::stream::{self, StreamExt as _};
use serde_json::{Map, Value};
use zeroize::Zeroizing;

use super::{
    BoundedMcpTool, MAX_MCP_SERVERS, McpAuthorizationRequiredTool, McpConnector,
    McpMaterializationError, McpMaterializationErrorCode, McpSession, RemoteMcpConfig,
    contains_tool_name, dependency_unavailable, discover_tools, invalid_configuration,
    materialized_toolset_error, resource_exhausted, selection_description,
};
use crate::toolkits::delegated_auth::{
    DelegatedAuthorizationCatalog, DelegatedAuthorizationRequirement, delegated_authorization_error,
};
use crate::toolkits::governed::adapters::McpAdapter;
use crate::toolkits::governed::adapters::mcp::MCP_PROVIDER_TYPE;
use crate::toolkits::governed::client::{Redeemed, credential_reference_id};
use crate::toolkits::governed::{
    AuthAdapter, BoundToolInvocation, GovernedError, GovernedOperationClient,
    canonical_resource_uri,
};
use crate::toolkits::invocation::admit_materialized_toolset;
use crate::toolkits::materialize::LeftOutToolkit;
use crate::toolkits::policy::{ToolAdmissionDecision, ToolAdmissionPolicy};
use crate::toolkits::snapshot::{AdmittedToolSnapshot, FrozenToolKind, FrozenToolReference};

/// The tool call id of the listing redemption: a build has no model tool
/// call, and Main requires a non-empty printable one.
const LISTING_TOOL_CALL_ID: &str = "elitea.mcp.tools.list";

/// How many governed listings one build runs at a time.
pub(crate) const MAX_CONCURRENT_LISTINGS: usize = 4;

/// The reason code of a connection whose listing its server refused or
/// could not answer.
const LISTING_FAILED: &str = "governed.mcp_listing_failed";

/// The governed MCP half of an agent's toolsets.
#[derive(Default)]
pub struct GovernedMcpToolsets {
    pub toolsets: Vec<Arc<dyn Toolset>>,
    pub delegated_authorization: DelegatedAuthorizationCatalog,
    /// Connections left out as not governable (named in the run notice).
    pub left_out: Vec<LeftOutToolkit>,
}

/// Build the MCP connections of a governed run (#1123).
///
/// # Errors
///
/// A [`McpMaterializationError`] for a malformed connection, too many
/// connections, a listing that cannot be reached, or a server whose listing
/// the run refuses; the same answers the legacy materializer gives.
pub async fn materialize_governed_mcp_toolsets(
    snapshot: &AdmittedToolSnapshot<'_>,
    connector: &Arc<dyn McpConnector>,
    policy: &Arc<ToolAdmissionPolicy>,
    governed: &Arc<GovernedOperationClient>,
) -> Result<GovernedMcpToolsets, McpMaterializationError> {
    let references = snapshot
        .iter()
        .filter(|reference| reference.kind() == FrozenToolKind::Mcp)
        .collect::<Vec<_>>();
    if references.len() > MAX_MCP_SERVERS {
        return Err(resource_exhausted());
    }
    let mut out = GovernedMcpToolsets::default();
    let mut admitted = Vec::with_capacity(references.len());
    for reference in references {
        if reference.is_internal_builder() {
            let config = RemoteMcpConfig::parse(reference, &Map::new())?
                .with_assertions(policy.egress().assertions())
                .with_egress(policy.egress());
            if crate::toolkits::mcp_internal::is_internal_tools_endpoint(config.endpoint()) {
                // Internal builders on INTERNAL_TOOLS_ORIGIN are frozen
                // credential-free by Main and served over InternalToolService
                // with claim-bound eio1. OBO headers attached by
                // InternalOboMcpConnector.
                let session = connector.connect_session(&config).await?;
                out.toolsets.push(
                    super::materialize_discovered_session(reference, &config, &session, policy)
                        .await?,
                );
                continue;
            }
        }
        let Some(server) = GovernedServer::admit(reference, policy)? else {
            tracing::warn!(
                event = "agent_toolkit_refused",
                reason_code = "toolkit_not_governable",
                toolkit_type = reference.tool_type(),
                toolkit_id = reference.tool_id(),
                "a governed run left out an MCP connection it cannot govern"
            );
            out.left_out.push(LeftOutToolkit::not_governable(
                reference.toolkit_name(),
                reference.tool_type(),
            ));
            continue;
        };
        // A server outside the run's egress policy (#1490), or one that
        // resolves only to refused private, local or metadata addresses
        // (#2950), is never contacted, as on the legacy path: no redemption,
        // no listing, no session. Its selected tools stay listed and fail as
        // `egress_host_not_allowed` naming the host.
        let endpoint = super::public_endpoint(&server.config);
        if let Some(endpoint) = &endpoint
            && let Err(refused) = policy.egress().check_destination(endpoint).await
        {
            super::push_egress_refused_toolset(
                reference,
                &server.config,
                &refused,
                policy,
                &mut out.toolsets,
            )?;
            continue;
        }
        admitted.push((reference, Arc::new(server)));
    }
    // Each listing redeems and dials its own server; they run together,
    // bounded, and come back in the snapshot's order.
    // The futures are built first: a stream that maps through a borrowing
    // closure is not `Send` for every lifetime the worker's spawn needs.
    let pending = admitted
        .iter()
        .map(|(_, server)| list(server, connector.as_ref(), governed))
        .collect::<Vec<_>>();
    let listings = stream::iter(pending)
        .buffered(MAX_CONCURRENT_LISTINGS)
        .collect::<Vec<_>>()
        .await;
    for ((reference, server), listing) in admitted.into_iter().zip(listings) {
        match listing? {
            Listing::Tools(tools) => {
                if let Some(endpoint) = super::public_endpoint(&server.config) {
                    policy.egress().record_reached(&endpoint);
                }
                let tools = tools
                    .into_iter()
                    .map(|declaration| {
                        Arc::new(GovernedMcpTool {
                            declaration,
                            server: Arc::clone(&server),
                            connector: Arc::clone(connector),
                            client: Arc::clone(governed),
                        }) as Arc<dyn Tool>
                    })
                    .collect::<Vec<_>>();
                out.toolsets.push(admit(reference, policy, tools)?);
            }
            Listing::Authorization(requirement) => {
                authorization_placeholders(reference, &server, policy, *requirement, &mut out)?;
            }
            Listing::Refused(reason_code) => {
                tracing::warn!(
                    event = "agent_toolkit_refused",
                    reason_code,
                    toolkit_type = reference.tool_type(),
                    toolkit_id = reference.tool_id(),
                    "a governed MCP listing was refused; the connection was left out"
                );
                out.left_out.push(LeftOutToolkit::not_governable(
                    reference.toolkit_name(),
                    reference.tool_type(),
                ));
            }
        }
    }
    Ok(out)
}

/// One governable server: its frozen connection with no credential, the
/// canonical target an envelope must name, and what Main binds a grant to.
struct GovernedServer {
    config: RemoteMcpConfig,
    toolkit_id: i64,
    target: String,
    credential_reference_id: String,
    /// The reusable call session of this server only (#1474).
    sessions: Arc<session::SessionSlot>,
}

impl GovernedServer {
    /// `None`: not governable (left out before any redemption).
    fn admit(
        reference: &FrozenToolReference<'_>,
        policy: &ToolAdmissionPolicy,
    ) -> Result<Option<Self>, McpMaterializationError> {
        let Some(toolkit_id) = reference
            .tool_id()
            .and_then(|id| i64::try_from(id).ok())
            .filter(|id| *id > 0)
        else {
            return Ok(None);
        };
        if reference.tool_type() != MCP_PROVIDER_TYPE || reference.is_internal_builder() {
            return Ok(None);
        }
        let settings = reference.settings().ok_or_else(invalid_configuration)?;
        let config = RemoteMcpConfig::parse(reference, &Map::new())?
            .with_assertions(policy.egress().assertions())
            .with_egress(policy.egress());
        // A credential in the toolkit's own headers is a claim-time credential;
        // the internal tool service is the platform's authority, not a grant.
        if config.served_internally() || !config.static_headers.is_empty() {
            return Ok(None);
        }
        // The target is the CONFIGURED URL's canonical resource URI, and the
        // endpoint the session dials must be that same resource.
        let Ok(target) = McpAdapter.configured_target(settings) else {
            return Ok(None);
        };
        if canonical_resource_uri(config.endpoint()).as_deref() != Some(target.as_str()) {
            return Ok(None);
        }
        Ok(Some(Self {
            config,
            toolkit_id,
            target,
            credential_reference_id: credential_reference_id(settings),
            sessions: Arc::default(),
        }))
    }

    fn name(&self) -> &str {
        self.config.toolkit_name()
    }

    fn invocation(
        &self,
        client: &GovernedOperationClient,
        tool_call_id: &str,
        operation: &crate::toolkits::governed::BoundOperation,
    ) -> Result<BoundToolInvocation, GovernedError> {
        Ok(BoundToolInvocation {
            invocation_id: client.invocation_id()?,
            tool_call_id: tool_call_id.to_owned(),
            toolkit_id: self.toolkit_id,
            operation_id: operation.operation_id().to_owned(),
            resource_ref: operation.resource_ref().to_owned(),
            arguments_digest: *operation.arguments_digest(),
            credential_reference_id: self.credential_reference_id.clone(),
        })
    }

    /// The frozen connection carrying `token` as its ONLY credential, for one
    /// session. Not cached: the tool-list cache is off.
    fn session_config(&self, token: Zeroizing<String>) -> RemoteMcpConfig {
        let base = &self.config;
        RemoteMcpConfig {
            toolkit_name: base.toolkit_name.clone(),
            toolkit_type: base.toolkit_type.clone(),
            endpoint: base.endpoint.clone(),
            timeout: base.timeout,
            selected_tools: base.selected_tools.clone(),
            excluded_tools: base.excluded_tools.clone(),
            requested_scopes: base.requested_scopes.clone(),
            static_headers: reqwest_mcp::header::HeaderMap::new(),
            access_token: Some(token),
            internal_run_token: None,
            oauth_client: None,
            toolkit_id: base.toolkit_id,
            tool_list_ttl: None,
            internal_builder: false,
            pinned_tools: base.pinned_tools.clone(),
            assertions: base.assertions.clone(),
            egress: base.egress.clone(),
            max_description_chars: base.max_description_chars,
        }
    }

    const fn timeout(&self) -> Duration {
        self.config.timeout
    }
}

/// What one redeemed listing produced.
enum Listing {
    Tools(Vec<ToolDeclaration>),
    Authorization(Box<DelegatedAuthorizationRequirement>),
    /// Left out for this reason code; the rest of the run goes on.
    Refused(&'static str),
}

/// Redeem `mcp.tools.list`, list the server's tools over a session carrying
/// only that token, and keep their declarations. The session, its tools
/// and the token drop before this returns.
///
/// Only an error of the worker or of Main's broker as a whole (no operation,
/// no invocation id, the redeem RPC unavailable, a client the worker cannot
/// build) ends the run. Anything this one server answers or fails to answer
/// is [`Listing::Refused`].
async fn list(
    server: &GovernedServer,
    connector: &dyn McpConnector,
    governed: &GovernedOperationClient,
) -> Result<Listing, McpMaterializationError> {
    let operation = McpAdapter::listing_operation().map_err(|_| invalid_configuration())?;
    let invocation = server
        .invocation(governed, LISTING_TOOL_CALL_ID, &operation)
        .map_err(|_| dependency_unavailable())?;
    let envelope = match governed
        .redeem_checked(&McpAdapter, server.name(), &server.target, invocation)
        .await
    {
        Ok(Redeemed::Envelope(envelope)) => envelope,
        Ok(Redeemed::Authorization(requirement)) => {
            return Ok(Listing::Authorization(Box::new(requirement)));
        }
        Err(GovernedError::RedeemUnavailable {
            retryable: true, ..
        }) => return Err(dependency_unavailable()),
        Err(error) => return Ok(Listing::Refused(error.code())),
    };
    let token = match access_token(&envelope) {
        Ok(token) => token,
        Err(error) => return Ok(Listing::Refused(error.code())),
    };
    drop(envelope);
    let config = server.session_config(token);
    let session = match connector.connect_session(&config).await {
        Ok(session) => session,
        // The worker could not build the client: not this server's answer.
        Err(error) if error.code() == McpMaterializationErrorCode::InvalidConfiguration => {
            return Err(error);
        }
        // The run must sign the call and cannot (ADR-0044 decision 4).
        Err(error) if error.assertion_refusal().is_some() => {
            return Ok(Listing::Refused(
                crate::remote_assertion::ASSERTION_UNAVAILABLE,
            ));
        }
        // The server refused the redeemed token (never a fallback to the
        // browser flow on a governed run) or did not answer.
        Err(error) => {
            return Ok(Listing::Refused(
                if error.code() == McpMaterializationErrorCode::AuthorizationRequired {
                    "governed.mcp_token_rejected"
                } else {
                    LISTING_FAILED
                },
            ));
        }
    };
    let listed = declarations(server, &config, &session).await;
    drop(session);
    Ok(listed.map_or(Listing::Refused(LISTING_FAILED), Listing::Tools))
}

/// The selected tools' declarations from one `tools/list`.
async fn declarations(
    server: &GovernedServer,
    config: &RemoteMcpConfig,
    session: &McpSession,
) -> Result<Vec<ToolDeclaration>, McpMaterializationError> {
    let (tools, _) = discover_tools(config, session).await?;
    let tools = config.select_pinned_tools(tools)?;
    tools
        .iter()
        .map(|tool| {
            ToolDeclaration::of(
                tool.as_ref(),
                server.name(),
                server.config.max_description_chars(),
            )
        })
        .collect()
}

/// The envelope's access token, copied into zeroizing memory.
fn access_token(
    envelope: &crate::toolkits::governed::CredentialEnvelope,
) -> Result<Zeroizing<String>, GovernedError> {
    envelope
        .material("access_token")
        .filter(|token| !token.is_empty())
        .map(|token| Zeroizing::new(token.to_owned()))
        .ok_or(GovernedError::MaterialNotAllowed)
}

fn admit(
    reference: &FrozenToolReference<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    tools: Vec<Arc<dyn Tool>>,
) -> Result<Arc<dyn Toolset>, McpMaterializationError> {
    let admitted = admit_materialized_toolset(
        reference.toolkit_name(),
        reference.tool_type(),
        policy,
        tools,
    )
    .map_err(|error| materialized_toolset_error(error.code()))?;
    Ok(Arc::new(admitted))
}

/// Main asked for the user's consent before the listing. The selected tools
/// (when the toolkit names them) are placeholders that raise the governed
/// authorization requirement; with no selection the requirement is a
/// discovery one, exactly as the legacy path pauses for a browser grant.
fn authorization_placeholders(
    reference: &FrozenToolReference<'_>,
    server: &GovernedServer,
    policy: &Arc<ToolAdmissionPolicy>,
    requirement: DelegatedAuthorizationRequirement,
    out: &mut GovernedMcpToolsets,
) -> Result<(), McpMaterializationError> {
    let config = &server.config;
    if config.selected_tools().is_empty() {
        return out
            .delegated_authorization
            .insert_discovery_requirement(requirement)
            .map_err(|()| invalid_configuration());
    }
    let names = config
        .selected_tools()
        .iter()
        .filter(|name| !contains_tool_name(config.excluded_tools(), name))
        .collect::<Vec<_>>();
    if names.is_empty() {
        return Err(invalid_configuration());
    }
    let mut placeholders = Vec::with_capacity(names.len());
    for name in names {
        if policy.tool_decision(reference.tool_type(), name) == ToolAdmissionDecision::Allowed {
            out.delegated_authorization
                .insert(name, requirement.clone())
                .map_err(|()| invalid_configuration())?;
        }
        placeholders.push(
            Arc::new(McpAuthorizationRequiredTool::new(name, requirement.clone())) as Arc<dyn Tool>,
        );
    }
    out.toolsets.push(admit(reference, policy, placeholders)?);
    Ok(())
}

/// What the model sees of one listed tool. It holds no session, no client
/// and no token: it is copied from the listing and outlives it.
struct ToolDeclaration {
    name: Box<str>,
    description: Box<str>,
    parameters_schema: Option<Value>,
    response_schema: Option<Value>,
    long_running: bool,
    read_only: bool,
    concurrency_safe: bool,
}

impl ToolDeclaration {
    fn of(
        tool: &dyn Tool,
        toolkit_name: &str,
        max_description_chars: usize,
    ) -> Result<Self, McpMaterializationError> {
        Ok(Self {
            name: tool.name().into(),
            description: selection_description(tool, toolkit_name, max_description_chars)?
                .into_boxed_str(),
            parameters_schema: tool.parameters_schema(),
            response_schema: tool.response_schema(),
            long_running: tool.is_long_running(),
            read_only: tool.is_read_only(),
            concurrency_safe: tool.is_concurrency_safe(),
        })
    }
}

/// One governed MCP tool: every call redeems, checks and dials afresh.
struct GovernedMcpTool {
    declaration: ToolDeclaration,
    server: Arc<GovernedServer>,
    connector: Arc<dyn McpConnector>,
    client: Arc<GovernedOperationClient>,
}

impl GovernedMcpTool {
    async fn call(&self, ctx: Arc<dyn ToolContext>, args: Value) -> adk_core::Result<Value> {
        let name = &*self.declaration.name;
        // 1. The operation, before anything leaves the process.
        let operation = McpAdapter.operation_for(name, &args).map_err(|_| {
            // The approved catalogue maps no operation for this call: one
            // `tool.denied` (ADR-0058 E3.2) on the run's sink in scope.
            crate::security_signals::emit(crate::security_signals::tool_denied(
                crate::security_signals::DeniedControl::Catalogue,
                MCP_PROVIDER_TYPE,
                name,
            ));
            GovernedError::OperationNotMapped.into_adk_error()
        })?;
        let invocation = self
            .server
            .invocation(&self.client, ctx.function_call_id(), &operation)
            .map_err(GovernedError::into_adk_error)?;
        // 2. One redemption, checked against THIS server's resource URI.
        let envelope = match self
            .client
            .redeem_checked(
                &McpAdapter,
                self.server.name(),
                &self.server.target,
                invocation,
            )
            .await
        {
            Ok(Redeemed::Envelope(envelope)) => envelope,
            Ok(Redeemed::Authorization(requirement)) => {
                return Err(delegated_authorization_error(&requirement));
            }
            Err(error) => return Err(error.into_adk_error()),
        };
        let token = access_token(&envelope).map_err(GovernedError::into_adk_error)?;
        let not_after = envelope.not_after_unix_millis();
        drop(envelope);
        // 3. The session of THIS server for this token generation: the open
        //    one when the call redeemed the same token, else a fresh one with
        //    the token as its only credential (#1474).
        let generation = session::token_generation(&token);
        let session = self
            .server
            .sessions
            .session(generation, not_after, self.client.clock(), || {
                self.open_session(token, generation, not_after)
            })
            .await?;
        // A tool changed since its approval is not served (#1501).
        let tool = session.tool(name).ok_or_else(|| {
            crate::security_signals::emit(crate::security_signals::tool_denied(
                crate::security_signals::DeniedControl::Catalogue,
                MCP_PROVIDER_TYPE,
                name,
            ));
            GovernedError::ToolNotServed.into_adk_error()
        })?;
        let bounded = BoundedMcpTool::new(
            tool,
            self.server.name(),
            self.server.config.max_description_chars(),
            self.server.timeout(),
            Arc::new(session.config().error_redaction()),
        )
        .map_err(|error| session_error(&error))?;
        let result = bounded.execute(ctx, args).await;
        drop(bounded);
        if result.is_err() {
            // The next call dials afresh: a broken session is not reused.
            self.server.sessions.evict(&session);
        }
        result
    }

    /// Open one session to this server with `token` as its only credential
    /// and list its pinned tools on it.
    async fn open_session(
        &self,
        token: Zeroizing<String>,
        generation: session::TokenGeneration,
        not_after: i64,
    ) -> adk_core::Result<session::CachedSession> {
        let config = self.server.session_config(token);
        let opened = self
            .connector
            .connect_session(&config)
            .await
            .map_err(|error| session_error(&error))?;
        let (tools, _) = discover_tools(&config, &opened)
            .await
            .map_err(|error| session_error(&error))?;
        let tools = crate::toolkits::mcp_pin::keep_pinned(
            tools,
            config.pinned_tools.as_ref(),
            config.egress.as_deref(),
        );
        Ok(session::CachedSession::new(
            generation, not_after, tools, opened, config,
        ))
    }
}

/// A session failure as the model reads it: a stable code, never the
/// endpoint, a header or a body.
fn session_error(error: &McpMaterializationError) -> AdkError {
    if error.assertion_refusal().is_some() {
        return AdkError::new(
            ErrorComponent::Tool,
            ErrorCategory::Forbidden,
            crate::remote_assertion::ASSERTION_UNAVAILABLE,
            "the MCP call needs a signed agent assertion and none could be minted",
        );
    }
    if error.code() == McpMaterializationErrorCode::AuthorizationRequired {
        return AdkError::new(
            ErrorComponent::Tool,
            ErrorCategory::Forbidden,
            "governed.mcp_token_rejected",
            "the MCP server refused the governed credential",
        );
    }
    AdkError::new(
        ErrorComponent::Tool,
        ErrorCategory::Unavailable,
        "governed.mcp_unavailable",
        "the MCP server could not serve the governed call",
    )
}

#[async_trait]
impl Tool for GovernedMcpTool {
    fn name(&self) -> &str {
        &self.declaration.name
    }

    fn description(&self) -> &str {
        &self.declaration.description
    }

    fn enhanced_description(&self) -> String {
        self.declaration.description.to_string()
    }

    fn is_long_running(&self) -> bool {
        self.declaration.long_running
    }

    fn parameters_schema(&self) -> Option<Value> {
        self.declaration.parameters_schema.clone()
    }

    fn response_schema(&self) -> Option<Value> {
        self.declaration.response_schema.clone()
    }

    fn is_read_only(&self) -> bool {
        self.declaration.read_only
    }

    fn is_concurrency_safe(&self) -> bool {
        self.declaration.concurrency_safe
    }

    async fn execute(&self, ctx: Arc<dyn ToolContext>, args: Value) -> adk_core::Result<Value> {
        self.call(ctx, args).await
    }
}

/// Test seam: the tool list the governed toolset declares.
#[cfg(test)]
pub(crate) async fn declared_names(toolset: &Arc<dyn Toolset>) -> Vec<String> {
    let context: Arc<dyn adk_core::ReadonlyContext> =
        Arc::new(adk_tool::SimpleToolContext::new("governed-mcp-test"));
    toolset
        .tools(context)
        .await
        .expect("tools")
        .iter()
        .map(|tool| tool.name().to_owned())
        .collect()
}
