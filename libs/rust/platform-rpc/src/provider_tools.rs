//! The worker → provider bridge of `elitea.runtime.v1.InternalToolService`
//! (#3992): `ListProviderTools` and `InvokeProviderTool`, the tools of one
//! saved provider toolkit (a wiki `wikis_query`, an Inventory
//! `inventory_search`) run as the caller.
//!
//! elitea-main reads the toolkit as the caller, then runs the provider's own
//! facade route in process: its permission, admission, egress check and
//! callback grant, minted for the request's project. The worker sends the
//! toolkit's id and the tool's arguments only; the toolkit's settings and
//! credentials never leave elitea-main.

use bytes::Bytes;
use elitea_object_ids::ProjectId;

use crate::internal_tools::{InternalToolClient, ToolCallError, attach_obo_metadata};
use crate::{Bearer, InternalRunToken, pb};

/// One tool a provider toolkit offers.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ProviderTool {
    pub name: String,
    pub description: String,
    /// The arguments as a JSON Schema object (JSON bytes).
    pub input_schema: Bytes,
    /// The platform knows the tool only reads. `false` is a tool that may
    /// act.
    pub read_only: bool,
}

/// A provider toolkit's tools, as the caller may use them.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ProviderToolListing {
    pub toolkit_type: String,
    pub tools: Vec<ProviderTool>,
}

/// One provider tool call ([`InternalToolClient::invoke_provider_tool`]).
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct InvokeProviderTool {
    /// The conversation's project (the run's), never the agent owner's.
    pub project_id: ProjectId,
    pub toolkit_id: String,
    pub tool_name: String,
    /// The JSON object of the tool's arguments; empty is `{}`.
    pub tool_params: Bytes,
    pub request_id: String,
}

/// A finished provider invocation.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ProviderToolResult {
    /// `false` when the provider ended the invocation as failed or stopped;
    /// `result` is then its failure message.
    pub ok: bool,
    /// The answer as text. Untrusted content.
    pub result: String,
    pub truncated: bool,
    pub toolkit_id: String,
    pub toolkit_type: String,
    pub invocation_id: String,
}

impl InternalToolClient {
    /// The tools of the saved provider toolkit `toolkit_id` in `project_id`.
    ///
    /// # Errors
    ///
    /// A refusal (the caller cannot read the toolkit, or the type is hidden
    /// from them), a toolkit that is not a provider toolkit agents may run
    /// (`FailedPrecondition`), or the hop failing.
    pub async fn list_provider_tools(
        &self,
        bearer: &Bearer,
        obo: Option<&InternalRunToken>,
        project_id: ProjectId,
        toolkit_id: &str,
    ) -> Result<ProviderToolListing, ToolCallError> {
        let mut request = bearer.request(pb::ProviderToolListRequestV1 {
            project_id: project_id.to_string(),
            toolkit_id: toolkit_id.to_owned(),
        });
        attach_obo_metadata(&mut request, obo);
        let answer = self
            .inner
            .clone()
            .list_provider_tools(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        Ok(ProviderToolListing {
            toolkit_type: answer.toolkit_type,
            tools: answer
                .tools
                .into_iter()
                .map(|tool| ProviderTool {
                    name: tool.name,
                    description: tool.description,
                    input_schema: tool.input_schema_json,
                    read_only: tool.read_only,
                })
                .collect(),
        })
    }

    /// Run one tool of a saved provider toolkit as the caller: progress is
    /// skipped, the finished invocation returned. Dropping the call cancels
    /// the provider's invocation.
    ///
    /// # Errors
    ///
    /// A refusal (the toolkit read or the facade's invoke), the hop failing,
    /// or a stream that ends without a result.
    pub async fn invoke_provider_tool(
        &self,
        bearer: &Bearer,
        obo: Option<&InternalRunToken>,
        invoke: InvokeProviderTool,
    ) -> Result<ProviderToolResult, ToolCallError> {
        use pb::provider_tool_invoke_frame_v1::Frame;
        let mut request = bearer.request(pb::ProviderToolInvokeRequestV1 {
            project_id: invoke.project_id.to_string(),
            toolkit_id: invoke.toolkit_id,
            tool_name: invoke.tool_name,
            tool_params_json: invoke.tool_params,
            request_id: invoke.request_id,
        });
        attach_obo_metadata(&mut request, obo);
        let mut stream = self
            .inner
            .clone()
            .invoke_provider_tool(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        while let Some(frame) = stream.message().await.map_err(ToolCallError::from_status)? {
            if let Some(Frame::Result(result)) = frame.frame {
                return Ok(ProviderToolResult {
                    ok: result.ok,
                    result: result.result,
                    truncated: result.truncated,
                    toolkit_id: result.toolkit_id,
                    toolkit_type: result.toolkit_type,
                    invocation_id: result.invocation_id,
                });
            }
        }
        Err(ToolCallError::Protocol(
            "the provider tool call ended without a result",
        ))
    }
}

impl ToolCallError {
    /// The message of a refusal the bridge answered itself, without a
    /// refusal trailer: a toolkit that is not a provider toolkit agents may
    /// run, a tool its selection does not admit, a type hidden from the
    /// caller, an invalid request or a missing identity. `None` for a
    /// trailer-carrying refusal and for the hop failing.
    #[must_use]
    pub fn bridge_refusal(&self) -> Option<&str> {
        match self {
            Self::Hop(status)
                if matches!(
                    status.code(),
                    tonic::Code::FailedPrecondition
                        | tonic::Code::PermissionDenied
                        | tonic::Code::InvalidArgument
                        | tonic::Code::Unauthenticated
                ) =>
            {
                Some(status.message())
            }
            _ => None,
        }
    }
}
