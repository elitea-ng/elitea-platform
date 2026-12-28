//! Provider toolkits (#3992): a wiki `wikis_query`, a project-wide
//! `wiki_query` (#4015, its read tools only) or an Inventory
//! `inventory_search` toolkit attached to an agent or a chat, served through
//! elitea-main's provider bridge (`InternalToolService.ListProviderTools` and
//! `InvokeProviderTool`).
//!
//! THE WORKER HOLDS NO AUTHORITY HERE. It sends the toolkit's id, the tool's
//! name and the model's arguments, with the run's own actor bearer and its
//! claim-bound `eio1.` token. elitea-main reads the toolkit as that caller in
//! the run's project, runs the provider facade's route in process (permission,
//! provider admission, reference expansion, egress check, a callback grant
//! minted for the run's project, which is what bills the provider's model
//! spend there) and answers the finished invocation. The toolkit's settings
//! and credentials never reach the worker or the model.
//!
//! The tools and their argument schemas come from the platform's listing, not
//! from this crate: a provider that adds a tool to its descriptor serves it
//! here with no worker change. The result is untrusted content: the tools are
//! admitted through `admit_materialized_toolset`, whose wrapper records the
//! read (ADR-0043 decision 4), and the model facade envelopes it (ADR-0058).

use std::sync::Arc;

use adk_core::{AdkError, ErrorCategory, Tool, ToolContext};
use async_trait::async_trait;
use bytes::Bytes;
use elitea_object_ids::{ProjectId, ToolkitId};
use elitea_platform_rpc::internal_tools::{InternalToolClient, ToolCallError};
use elitea_platform_rpc::provider_tools::{InvokeProviderTool, ProviderToolListing};
use elitea_platform_rpc::{Bearer, InternalRunToken, scrub_internal_obo_tokens};
use serde_json::{Map, Value, json};

use crate::toolkits::invocation::admit_materialized_toolset;
use crate::toolkits::mcp_error::{McpErrorRedaction, family_visible_error};
use crate::toolkits::policy::ToolAdmissionPolicy;

/// The provider toolkit types this runtime serves through the bridge. The
/// same set is elitea-main's routing allowlist (`agentProviderFacades`) and
/// the capability snapshot's; a test on each side keeps them equal.
/// `wiki_query` (#4015, #3994 L10) is the project-wide resolver: the bridge
/// lists and runs its read tools only, never `delete_wiki`.
pub const PROVIDER_TOOLKIT_TYPES: [&str; 3] = ["inventory_search", "wiki_query", "wikis_query"];

/// The governed allowlist (#4015, ADR-0039 A1.6): on a run governed by the
/// enterprise credential profile, a provider toolkit is admitted with these
/// tools only, the same list elitea-main's bridge enforces. Each reads
/// derived, pre-indexed, project-scoped data, resolves no credential and calls
/// no model. Every other tool (`ask`, `deep_research`, `investigate`,
/// `read_file`, Inventory's `search_code` and `get_entity_content`, any
/// `wiki_query` tool, a tool added later) stays out of a governed run.
pub const GOVERNED_PROVIDER_TOOLS: [(&str, &[&str]); 2] = [
    (
        "inventory_search",
        &[
            "search_knowledge_graph",
            "get_entity_details",
            "get_related_entities",
            "query_graph",
            "list_entity_types",
            "get_index_status",
        ],
    ),
    (
        "wikis_query",
        &["search_wiki", "read_wiki_page", "search_code"],
    ),
];

/// The tools a governed run may use of `tool_type`; `None` when it may use
/// none of that type's tools.
#[must_use]
pub fn governed_provider_tools(tool_type: &str) -> Option<&'static [&'static str]> {
    GOVERNED_PROVIDER_TOOLS
        .iter()
        .find(|(governed, _)| *governed == tool_type)
        .map(|(_, tools)| *tools)
}

/// Whether `tool_type` is served through the provider bridge.
#[must_use]
pub fn is_provider_toolkit_type(tool_type: &str) -> bool {
    PROVIDER_TOOLKIT_TYPES.contains(&tool_type)
}

/// The longest answer text one call hands the model, below the tool result
/// string bound; a longer answer is cut and marked `truncated`.
const MAX_ANSWER_BYTES: usize = 60 * 1_024;

/// The bridge, lent by the host for one claim: the platform listener's
/// client, the run's actor bearer and claim token, and the run's project
/// (the conversation's, never the agent owner's).
#[derive(Clone)]
pub struct ProviderToolHost {
    client: InternalToolClient,
    bearer: Bearer,
    obo: Option<InternalRunToken>,
    project_id: ProjectId,
}

impl ProviderToolHost {
    #[must_use]
    pub fn new(client: InternalToolClient, bearer: Bearer, project_id: ProjectId) -> Self {
        Self {
            client,
            bearer,
            obo: None,
            project_id,
        }
    }

    /// Attach the claim-bound `eio1.` internal OBO run token.
    #[must_use]
    pub fn with_internal_run_token(mut self, token: InternalRunToken) -> Self {
        self.obo = Some(token);
        self
    }

    fn redaction(&self) -> McpErrorRedaction {
        let mut secrets = vec![self.bearer.expose()];
        if let Some(obo) = self.obo.as_ref() {
            secrets.push(obo.expose());
        }
        McpErrorRedaction::new(secrets, "")
    }
}

/// Why a provider toolkit's tools could not be listed.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum ProviderListingFailure {
    /// The platform refused the caller (no access to the toolkit, the type
    /// hidden by policy) or the toolkit is not one agents may run.
    Refused,
    /// The bridge is unreachable.
    Unavailable,
    /// The listing is not usable (a schema that is not an object).
    Invalid,
    /// A governed run (#4015) and no tool of the toolkit on the governed
    /// allowlist.
    NotGoverned,
}

/// The admitted toolset of one provider toolkit: its listed tools, narrowed
/// to the stored selection and, when `allowed` is set, to a governed run's
/// allowlist (#4015), behind the run's tool admission policy. A governed
/// toolkit left with no tool is [`ProviderListingFailure::NotGoverned`].
pub(crate) async fn build_provider_toolset(
    host: &ProviderToolHost,
    toolkit_name: &str,
    toolkit_type: &str,
    toolkit_id: ToolkitId,
    settings: &Map<String, Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    allowed: Option<&[&str]>,
) -> Result<adk_tool::BasicToolset, ProviderListingFailure> {
    let toolkit_id = toolkit_id.to_string();
    let listing = host
        .client
        .list_provider_tools(
            &host.bearer,
            host.obo.as_ref(),
            host.project_id,
            &toolkit_id,
        )
        .await
        .map_err(|error| match error {
            ToolCallError::Refused(_) => ProviderListingFailure::Refused,
            error if error.bridge_refusal().is_some() => ProviderListingFailure::Refused,
            ToolCallError::Hop(_) | ToolCallError::Protocol(_) => {
                ProviderListingFailure::Unavailable
            }
        })?;
    if listing.toolkit_type != toolkit_type {
        return Err(ProviderListingFailure::Invalid);
    }
    let tools = provider_tools(
        host,
        &toolkit_id,
        &listing,
        &selected_tools(settings),
        allowed,
    )?;
    if allowed.is_some() && tools.is_empty() {
        return Err(ProviderListingFailure::NotGoverned);
    }
    admit_materialized_toolset(toolkit_name, toolkit_type, policy, tools)
        .map_err(|_| ProviderListingFailure::Invalid)
}

/// The stored `selected_tools`; empty means every listed tool.
fn selected_tools(settings: &Map<String, Value>) -> Vec<String> {
    settings
        .get("selected_tools")
        .and_then(Value::as_array)
        .map(|names| {
            names
                .iter()
                .filter_map(Value::as_str)
                .map(|name| name.trim().to_owned())
                .collect()
        })
        .unwrap_or_default()
}

fn provider_tools(
    host: &ProviderToolHost,
    toolkit_id: &str,
    listing: &ProviderToolListing,
    selected: &[String],
    allowed: Option<&[&str]>,
) -> Result<Vec<Arc<dyn Tool>>, ProviderListingFailure> {
    let mut tools: Vec<Arc<dyn Tool>> = Vec::with_capacity(listing.tools.len());
    // The run's frozen selection narrows the listing, which elitea-main has
    // already narrowed by the toolkit's live selection: a tool reaches the
    // model only when both admit it, so a call never names a tool the
    // platform's own check (the live selection) would refuse, short of an
    // edit made while the run is in flight, which the platform then refuses.
    for tool in &listing.tools {
        if !selected.is_empty() && !selected.contains(&tool.name) {
            continue;
        }
        if allowed.is_some_and(|allowed| !allowed.contains(&tool.name.as_str())) {
            continue;
        }
        let schema: Value = serde_json::from_slice(&tool.input_schema)
            .map_err(|_| ProviderListingFailure::Invalid)?;
        if !schema.is_object() {
            return Err(ProviderListingFailure::Invalid);
        }
        tools.push(Arc::new(ProviderTool {
            name: tool.name.clone(),
            description: tool.description.clone(),
            schema,
            toolkit_id: toolkit_id.to_owned(),
            toolkit_type: listing.toolkit_type.clone(),
            read_only: tool.read_only,
            host: host.clone(),
        }));
    }
    Ok(tools)
}

/// One provider tool, called through the bridge.
struct ProviderTool {
    name: String,
    description: String,
    schema: Value,
    toolkit_id: String,
    toolkit_type: String,
    /// The platform's mark; a tool it does not know to only read may act.
    read_only: bool,
    host: ProviderToolHost,
}

#[async_trait]
impl Tool for ProviderTool {
    fn name(&self) -> &str {
        &self.name
    }

    fn description(&self) -> &str {
        &self.description
    }

    // As the platform marks it (the facade's list of tools known to only
    // read). A tool it does not mark is treated as one that may act.
    fn is_read_only(&self) -> bool {
        self.read_only
    }

    fn is_concurrency_safe(&self) -> bool {
        self.read_only
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(self.schema.clone())
    }

    async fn execute(&self, ctx: Arc<dyn ToolContext>, args: Value) -> adk_core::Result<Value> {
        let tool_params = match args {
            Value::Null => Bytes::new(),
            Value::Object(map) => Bytes::from(
                serde_json::to_vec(&map)
                    .map_err(|_| AdkError::tool("Tool arguments must be an object"))?,
            ),
            _ => return Err(AdkError::tool("Tool arguments must be an object")),
        };
        // Dropping this future (the turn cancelled, the tool timeout) drops
        // the stream, and elitea-main cancels the provider's invocation.
        let outcome = self
            .host
            .client
            .invoke_provider_tool(
                &self.host.bearer,
                self.host.obo.as_ref(),
                InvokeProviderTool {
                    project_id: self.host.project_id,
                    toolkit_id: self.toolkit_id.clone(),
                    tool_name: self.name.clone(),
                    tool_params,
                    request_id: bounded_label(ctx.function_call_id()),
                },
            )
            .await;
        let redaction = self.host.redaction();
        match outcome {
            Ok(result) if result.ok => {
                let (answer, cut) = bounded_answer(&scrub_internal_obo_tokens(&result.result));
                Ok(json!({
                    "output": answer,
                    "toolkit_id": self.toolkit_id,
                    "toolkit_type": self.toolkit_type,
                    "truncated": cut || result.truncated,
                }))
            }
            Ok(result) => Err(family_visible_error(
                ErrorCategory::Unavailable,
                &format!("the provider could not answer: {}", result.result),
                &redaction,
            )),
            Err(error) => Err(bridge_error(&error, &redaction)),
        }
    }
}

/// A refusal or a hop failure, as a sentence the model can act on.
fn bridge_error(error: &ToolCallError, redaction: &McpErrorRedaction) -> AdkError {
    let (category, message) = match error {
        ToolCallError::Refused(refusal) => (
            match refusal.http_status {
                401 => ErrorCategory::Unauthorized,
                403 => ErrorCategory::Forbidden,
                404 => ErrorCategory::NotFound,
                429 => ErrorCategory::RateLimited,
                500..=599 => ErrorCategory::Unavailable,
                _ => ErrorCategory::InvalidInput,
            },
            format!(
                "the platform refused the call (HTTP {}){}",
                refusal.http_status,
                refusal_detail(&refusal.body)
                    .map(|detail| format!(": {detail}"))
                    .unwrap_or_default()
            ),
        ),
        ToolCallError::Hop(_) if error.bridge_refusal().is_some() => (
            ErrorCategory::Forbidden,
            format!(
                "the platform refused the call: {}",
                error.bridge_refusal().unwrap_or_default()
            ),
        ),
        ToolCallError::Hop(_) => (
            ErrorCategory::Unavailable,
            "the platform's provider bridge is unavailable".to_owned(),
        ),
        ToolCallError::Protocol(reason) => (ErrorCategory::Internal, (*reason).to_owned()),
    };
    family_visible_error(category, &scrub_internal_obo_tokens(&message), redaction)
}

/// The sentence a refusal body carries (`error`, `message` or `detail`).
fn refusal_detail(body: &[u8]) -> Option<String> {
    let value: Value = serde_json::from_slice(body).ok()?;
    ["error", "message", "detail"]
        .iter()
        .find_map(|key| value.get(*key).and_then(Value::as_str))
        .map(str::to_owned)
}

/// `text` cut to `MAX_ANSWER_BYTES` on a character boundary.
fn bounded_answer(text: &str) -> (String, bool) {
    if text.len() <= MAX_ANSWER_BYTES {
        return (text.to_owned(), false);
    }
    let mut cut = MAX_ANSWER_BYTES;
    while !text.is_char_boundary(cut) {
        cut -= 1;
    }
    (text[..cut].to_owned(), true)
}

/// A request label the platform accepts: printable, at most 256 bytes.
fn bounded_label(value: &str) -> String {
    value
        .chars()
        .filter(|character| !character.is_control())
        .take(128)
        .collect()
}
