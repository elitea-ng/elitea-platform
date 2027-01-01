//! The tools of a toolkit that acts as the signed-in Microsoft person.
//!
//! A family lists its tools ([`ToolSpec`]) and answers a call by tool name
//! ([`Service`]). This module does the rest: the selection, the sign-in that a
//! run without a token asks for, the arguments, and the failure the model
//! sees. A mail body or an event text is returned as data only: the runtime
//! puts every tool result in the untrusted-content envelope.

use std::fmt;
use std::sync::Arc;

use adk_core::{AdkError, ErrorCategory, ErrorComponent, RetryHint, Tool, ToolContext};
use adk_tool::BasicToolset;
use async_trait::async_trait;
use serde_json::Value;
use zeroize::Zeroizing;

use super::arguments::Arguments;
use super::config::DelegatedToolkitConfig;
use crate::toolkits::delegated_auth::{
    DelegatedAuthorizationCatalog, DelegatedAuthorizationRequirement, delegated_authorization_error,
};
use crate::toolkits::families::microsoft_graph_common::{GraphError, GraphErrorKind};
use crate::toolkits::invocation::admit_materialized_toolset;
use crate::toolkits::mcp_error::{McpErrorRedaction, family_visible_from};
use crate::toolkits::policy::{ToolAdmissionDecision, ToolAdmissionPolicy};

const MAX_DESCRIPTION_BYTES: usize = 1_000;

/// One tool of a family.
#[derive(Clone, Copy, Debug)]
pub(in crate::toolkits) struct ToolSpec {
    pub(in crate::toolkits) name: &'static str,
    /// It changes something: never retried, never run by a read-only call.
    pub(in crate::toolkits) effect: bool,
    /// What the tool does, as in "Could not {action}: ...".
    pub(in crate::toolkits) action: &'static str,
    pub(in crate::toolkits) description: &'static str,
}

/// Why a call failed.
#[derive(Debug)]
pub(in crate::toolkits) enum Failure {
    Graph(GraphError),
    /// The call itself is wrong, in one sentence.
    Input(String),
    /// The thing the call names does not exist.
    NotFound(String),
    /// The token was rejected.
    SignIn,
    /// The family says itself what is wrong.
    Ready(AdkError),
}

impl From<GraphError> for Failure {
    fn from(error: GraphError) -> Self {
        Self::Graph(error)
    }
}

impl From<String> for Failure {
    fn from(sentence: String) -> Self {
        Self::Input(sentence)
    }
}

impl Failure {
    pub(in crate::toolkits) const fn graph_kind(&self) -> Option<GraphErrorKind> {
        match self {
            Self::Graph(error) => Some(error.kind()),
            Self::Input(_) | Self::NotFound(_) | Self::SignIn | Self::Ready(_) => None,
        }
    }
}

/// The family's side of a call.
#[async_trait]
pub(in crate::toolkits) trait Service: Send + Sync {
    async fn call(&self, tool: &'static str, arguments: &Arguments) -> Result<Value, Failure>;
}

/// The signed-in person a [`Service`] acts as.
pub(in crate::toolkits) struct Account {
    pub(in crate::toolkits) access_token: Zeroizing<String>,
    pub(in crate::toolkits) mailbox: Option<Box<str>>,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum DelegatedToolsetError {
    /// No selected tool is one of the family's.
    UnsupportedSelection,
    Invalid,
}

impl fmt::Display for DelegatedToolsetError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self {
            Self::UnsupportedSelection => "the toolkit selects no tool this runtime serves",
            Self::Invalid => "the toolkit could not be built",
        })
    }
}

impl std::error::Error for DelegatedToolsetError {}

pub(crate) struct MaterializedDelegatedToolset {
    pub(crate) toolset: BasicToolset,
    pub(crate) delegated_authorization: DelegatedAuthorizationCatalog,
}

/// What one family brings to [`build`].
pub(in crate::toolkits) struct Family {
    pub(in crate::toolkits) toolkit_type: &'static str,
    pub(in crate::toolkits) tools: &'static [ToolSpec],
    /// The argument schema the catalogue serves for a tool.
    pub(in crate::toolkits) schema: fn(&str) -> Option<Value>,
}

/// Build the selected tools. Without an access token every tool is there and
/// asks for the sign-in when it is called.
pub(in crate::toolkits) fn build(
    family: &Family,
    toolkit_name: &str,
    config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    service: impl FnOnce(Account) -> Result<Arc<dyn Service>, GraphError>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    let selected: Vec<ToolSpec> = family
        .tools
        .iter()
        .filter(|tool| {
            config
                .selected_tools
                .iter()
                .any(|name| name.as_ref() == tool.name)
        })
        .copied()
        .collect();
    if selected.is_empty() {
        return Err(DelegatedToolsetError::UnsupportedSelection);
    }
    let mut delegated_authorization = DelegatedAuthorizationCatalog::default();
    let redaction = config
        .access_token
        .as_ref()
        .map_or_else(McpErrorRedaction::default, |token| {
            McpErrorRedaction::new([token.as_str()], "")
        });
    let service = match config.access_token {
        Some(access_token) => Some(
            service(Account {
                access_token,
                mailbox: config.mailbox,
            })
            .map_err(|_| DelegatedToolsetError::Invalid)?,
        ),
        None => None,
    };
    let shared = Arc::new(Shared {
        service,
        requirement: config.authorization,
        redaction,
    });
    let mut tools: Vec<Arc<dyn Tool>> = Vec::with_capacity(selected.len());
    for spec in selected {
        if shared.service.is_none()
            && policy.tool_decision(family.toolkit_type, spec.name)
                == ToolAdmissionDecision::Allowed
        {
            delegated_authorization
                .insert(spec.name, shared.requirement.clone())
                .map_err(|()| DelegatedToolsetError::Invalid)?;
        }
        tools.push(Arc::new(DelegatedTool {
            spec,
            schema: (family.schema)(spec.name).ok_or(DelegatedToolsetError::Invalid)?,
            description: description(&spec, toolkit_name),
            shared: Arc::clone(&shared),
        }));
    }
    let toolset = admit_materialized_toolset(toolkit_name, family.toolkit_type, policy, tools)
        .map_err(|_| DelegatedToolsetError::Invalid)?;
    Ok(MaterializedDelegatedToolset {
        toolset,
        delegated_authorization,
    })
}

fn description(spec: &ToolSpec, toolkit_name: &str) -> Box<str> {
    let mut text = format!("{}\nToolkit: {toolkit_name}", spec.description);
    text.truncate(text.floor_char_boundary(MAX_DESCRIPTION_BYTES));
    text.into_boxed_str()
}

struct Shared {
    /// `None` when the person has not signed in.
    service: Option<Arc<dyn Service>>,
    requirement: DelegatedAuthorizationRequirement,
    redaction: McpErrorRedaction,
}

struct DelegatedTool {
    spec: ToolSpec,
    schema: Value,
    description: Box<str>,
    shared: Arc<Shared>,
}

impl DelegatedTool {
    fn failure(&self, failure: Failure) -> AdkError {
        let mut error = match failure {
            // The token was rejected: nothing was applied, so the run can ask
            // for the sign-in and make the call again.
            Failure::Graph(error) if error.kind() == GraphErrorKind::AuthorizationRequired => {
                return delegated_authorization_error(&self.shared.requirement);
            }
            Failure::SignIn => return delegated_authorization_error(&self.shared.requirement),
            Failure::Graph(error) => error.into_adk(None),
            Failure::Ready(error) => error,
            Failure::Input(sentence) => AdkError::new(
                ErrorComponent::Tool,
                ErrorCategory::InvalidInput,
                "microsoft_graph.invalid_input",
                sentence,
            ),
            Failure::NotFound(sentence) => AdkError::new(
                ErrorComponent::Tool,
                ErrorCategory::NotFound,
                "microsoft_graph.not_found",
                sentence,
            ),
        };
        error.message = format!(
            "Could not {}: {}.",
            self.spec.action,
            error.message.trim_end_matches('.')
        );
        if self.spec.effect {
            // A change is made once: whether to try again is the caller's choice.
            error.retry = RetryHint::default();
        }
        family_visible_from(error, &self.shared.redaction)
    }
}

#[async_trait]
impl Tool for DelegatedTool {
    fn name(&self) -> &str {
        self.spec.name
    }

    fn description(&self) -> &str {
        &self.description
    }

    fn is_read_only(&self) -> bool {
        !self.spec.effect
    }

    fn is_concurrency_safe(&self) -> bool {
        !self.spec.effect
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(self.schema.clone())
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_core::Result<Value> {
        let Some(service) = &self.shared.service else {
            return Err(delegated_authorization_error(&self.shared.requirement));
        };
        let arguments = Arguments::read(&self.schema, &arguments)
            .map_err(|sentence| self.failure(Failure::Input(sentence)))?;
        service
            .call(self.spec.name, &arguments)
            .await
            .map_err(|failure| self.failure(failure))
    }
}
