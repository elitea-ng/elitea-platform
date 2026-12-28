//! The console assistant's tools (ADR-0064 section 4, issue 3831): the two
//! tools of a turn that runs in the assistant's hidden project, served through
//! elitea-main's `InternalToolService.ListAdminTools` and `CallAdminTool`.
//!
//! THE WORKER HOLDS NO AUTHORITY HERE. Every call carries the run's `eio1.`
//! token and the turn's `eag1.` grant credential in gRPC metadata. The grant is
//! never in the model's context: the tools take no credential argument and the
//! result and errors are scrubbed of both credentials. elitea-main decides, on
//! every call, what the person's standing set, the switches and the grant
//! allow; a tool that writes is refused there whatever the model sends, apart
//! from the tools that only prepare a plan.
//!
//! The model gets exactly two tools. `list_console_tools` lists what the
//! platform offers this turn, and `call_console_tool` calls one of them by name.
//! The list is read from the platform at every call, so the model sees no tool
//! the platform does not offer now. The answers are untrusted content: both
//! tools are admitted through `admit_materialized_toolset`, whose wrapper
//! records the read (ADR-0043 decision 4) and applies the run's caps.

use std::sync::Arc;

use adk_core::{AdkError, ErrorCategory, Tool, ToolContext};
use async_trait::async_trait;
use bytes::Bytes;
use elitea_platform_rpc::internal_tools::{InternalToolClient, Outcome, ToolCallError};
use elitea_platform_rpc::{AdminGrant, Bearer, InternalRunToken, scrub_internal_obo_tokens};
use serde_json::{Value, json};

use crate::toolkits::invocation::admit_materialized_toolset;
use crate::toolkits::mcp_error::{McpErrorRedaction, family_visible_error};
use crate::toolkits::policy::ToolAdmissionPolicy;

/// The name of the toolset and the toolkit type of both tools.
pub const CONSOLE_ASSISTANT_TOOLSET: &str = "console_assistant";

/// The model's tools of a console assistant turn: all of them.
pub const CONSOLE_ASSISTANT_TOOLS: [&str; 2] = ["list_console_tools", "call_console_tool"];

/// The longest answer text one call hands the model; a longer answer is cut and
/// marked `truncated`.
const MAX_ANSWER_BYTES: usize = 60 * 1_024;

/// The platform channel, the run's actor bearer, its `eio1.` token and the
/// turn's grant, lent by the host for one claim.
#[derive(Clone)]
pub struct ConsoleAssistantHost {
    client: InternalToolClient,
    bearer: Bearer,
    obo: InternalRunToken,
    grant: AdminGrant,
}

impl ConsoleAssistantHost {
    #[must_use]
    pub fn new(
        client: InternalToolClient,
        bearer: Bearer,
        obo: InternalRunToken,
        grant: AdminGrant,
    ) -> Self {
        Self {
            client,
            bearer,
            obo,
            grant,
        }
    }

    fn redaction(&self) -> McpErrorRedaction {
        McpErrorRedaction::new(
            vec![self.bearer.expose(), self.obo.expose(), self.grant.expose()],
            "",
        )
    }
}

/// Why the toolset could not be built.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ConsoleAssistantFailure {
    /// The tool definitions were refused by the admission policy.
    Invalid,
}

/// The admitted toolset of the console assistant: exactly the two tools, behind
/// the run's tool admission policy.
///
/// # Errors
///
/// A tool definition the admission refuses (a bug of this crate).
pub fn console_assistant_toolset(
    host: &ConsoleAssistantHost,
    policy: &Arc<ToolAdmissionPolicy>,
) -> Result<adk_tool::BasicToolset, ConsoleAssistantFailure> {
    let tools: Vec<Arc<dyn Tool>> = vec![
        Arc::new(ListTool { host: host.clone() }),
        Arc::new(CallTool { host: host.clone() }),
    ];
    admit_materialized_toolset(
        CONSOLE_ASSISTANT_TOOLSET,
        CONSOLE_ASSISTANT_TOOLSET,
        policy,
        tools,
    )
    .map_err(|_| ConsoleAssistantFailure::Invalid)
}

struct ListTool {
    host: ConsoleAssistantHost,
}

#[async_trait]
impl Tool for ListTool {
    fn name(&self) -> &'static str {
        CONSOLE_ASSISTANT_TOOLS[0]
    }

    fn description(&self) -> &'static str {
        "Lists the console tools you may call this turn: each with its name, what it \
         does and the arguments it takes. Read this before you call one."
    }

    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({"type": "object", "properties": {}, "additionalProperties": false}))
    }

    async fn execute(&self, _ctx: Arc<dyn ToolContext>, _args: Value) -> adk_core::Result<Value> {
        let outcome = self
            .host
            .client
            .list_admin_tools(&self.host.bearer, &self.host.obo, &self.host.grant)
            .await;
        match outcome {
            Ok(Outcome::Result(bytes)) => Ok(answer(&bytes)),
            Ok(Outcome::Error(error)) => Err(family_visible_error(
                ErrorCategory::InvalidInput,
                &format!("the platform could not list the tools: {}", error.message),
                &self.host.redaction(),
            )),
            Err(error) => Err(console_error(&error, &self.host.redaction())),
        }
    }
}

struct CallTool {
    host: ConsoleAssistantHost,
}

#[async_trait]
impl Tool for CallTool {
    fn name(&self) -> &'static str {
        CONSOLE_ASSISTANT_TOOLS[1]
    }

    fn description(&self) -> &'static str {
        "Calls one console tool by name, with the arguments its listing names. A tool that \
         reads answers with what it read. A tool that plans a change answers with a plan the \
         administrator reads and applies in the console; it changes nothing by itself."
    }

    fn is_read_only(&self) -> bool {
        false
    }

    fn is_concurrency_safe(&self) -> bool {
        false
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "properties": {
                "name": {"type": "string", "description": "The name of a tool from the listing."},
                "arguments": {"type": "object", "description": "The arguments of that tool."}
            },
            "required": ["name"],
            "additionalProperties": false
        }))
    }

    async fn execute(&self, _ctx: Arc<dyn ToolContext>, args: Value) -> adk_core::Result<Value> {
        let Value::Object(mut map) = args else {
            return Err(AdkError::tool("Tool arguments must be an object"));
        };
        let Some(name) = map
            .remove("name")
            .and_then(|name| name.as_str().map(str::to_owned))
            .filter(|name| !name.is_empty() && name.len() <= 128)
        else {
            return Err(AdkError::tool("A tool name is required"));
        };
        let arguments = match map.remove("arguments") {
            None | Some(Value::Null) => Value::Object(serde_json::Map::new()),
            Some(arguments @ Value::Object(_)) => arguments,
            Some(_) => return Err(AdkError::tool("The arguments must be an object")),
        };
        let arguments = Bytes::from(
            serde_json::to_vec(&arguments)
                .map_err(|_| AdkError::tool("Tool arguments must be an object"))?,
        );
        let outcome = self
            .host
            .client
            .call_admin_tool(
                &self.host.bearer,
                &self.host.obo,
                &self.host.grant,
                &name,
                arguments,
            )
            .await;
        match outcome {
            Ok(bytes) => Ok(answer(&bytes)),
            Err(error) => Err(console_error(&error, &self.host.redaction())),
        }
    }
}

/// The answer as the model reads it: the platform's JSON, scrubbed of the run's
/// credentials and cut to a bound.
fn answer(bytes: &Bytes) -> Value {
    let text = scrub_internal_obo_tokens(&String::from_utf8_lossy(bytes));
    let (output, truncated) = bounded_answer(&text);
    if truncated {
        return json!({"output": output, "truncated": true});
    }
    match serde_json::from_str::<Value>(&output) {
        Ok(Value::Object(map)) => Value::Object(map),
        Ok(other) => json!({"output": other, "truncated": false}),
        Err(_) => json!({"output": output, "truncated": false}),
    }
}

/// A refusal or a hop failure, as a sentence the model can act on.
fn console_error(error: &ToolCallError, redaction: &McpErrorRedaction) -> AdkError {
    let (category, message) = match error {
        ToolCallError::Refused(refusal) => (
            ErrorCategory::Forbidden,
            format!(
                "the platform refused the call (HTTP {})",
                refusal.http_status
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
            "the platform's console tools are unavailable".to_owned(),
        ),
        ToolCallError::Protocol(reason) => (ErrorCategory::Internal, (*reason).to_owned()),
    };
    family_visible_error(category, &scrub_internal_obo_tokens(&message), redaction)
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
