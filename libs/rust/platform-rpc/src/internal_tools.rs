//! The client of `elitea.runtime.v1.InternalToolService`: the MCP
//! `tools/list` and `tools/call` of one internal tool category
//! (`/app/{project}/mcp/{scope}`), with the MCP shapes kept as JSON bytes.
//!
//! A JSON-RPC error the endpoint answered is in band ([`RpcError`]), as it
//! was over HTTP; an HTTP refusal of the endpoint (a bad bearer, no project
//! access, MCP disabled) is [`ToolCallError::Refused`].

use std::str::FromStr;

use bytes::Bytes;
use elitea_object_ids::{ApplicationId, ApplicationVersionId, ProjectId, SkillId, SkillVersionId};
use elitea_trace_grpc::TraceClient;
use tonic::transport::Channel;

use crate::pb::internal_tool_service_client::InternalToolServiceClient;
use crate::{
    ADMIN_GRANT_METADATA_KEY, AdminGrant, Bearer, INTERNAL_OBO_METADATA_HEADER, InternalRunToken,
    MAX_MESSAGE_BYTES, pb, scrub_internal_obo_tokens, trailer,
};

/// The trailer that carries a refusal (`InternalToolRefusalV1`).
pub const REFUSAL_TRAILER: &str = "elitea-internal-tool-refusal-bin";

/// The endpoint a call names: `/app/{project_id}/mcp/{scope}`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Scope {
    pub project_id: ProjectId,
    /// The path below `/mcp/` (`applications`); empty is the bare endpoint.
    pub scope: String,
}

impl Scope {
    fn message(&self) -> pb::InternalToolScopeV1 {
        pb::InternalToolScopeV1 {
            project_id: self.project_id.to_string(),
            scope: self.scope.clone(),
        }
    }
}

/// A JSON-RPC error object the endpoint answered.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RpcError {
    pub code: i32,
    pub message: String,
}

/// The endpoint's answer: the JSON-RPC `result` (as JSON bytes) or its
/// JSON-RPC error.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Outcome {
    Result(Bytes),
    Error(RpcError),
}

/// A refusal of the endpoint: its HTTP status and body.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Refusal {
    pub http_status: u16,
    pub body: Bytes,
}

/// Why a call produced no [`Outcome`].
#[derive(Debug)]
pub enum ToolCallError {
    Refused(Refusal),
    /// The hop failed (an unadmitted peer, the listener unreachable, a
    /// cancelled or broken call). Never a refusal.
    Hop(tonic::Status),
    /// The service broke its own protocol.
    Protocol(&'static str),
}

impl ToolCallError {
    /// Whether the hop failed because the service did not answer: an
    /// `Unavailable`, `DeadlineExceeded` or `Cancelled` status, or a failure
    /// of the connection itself. Every other status (`Internal`, `Unknown`,
    /// `Aborted`...) is the platform answering that the ACTION failed (#4391).
    /// Neither proves that nothing changed (a deadline can come after a
    /// write), so a caller must not retry a change on the strength of this
    /// alone. Main codes a handler that broke `Internal` (`handlerBroke` in
    /// `internaltoolgrpc`).
    #[must_use]
    pub fn is_outage(&self) -> bool {
        match self {
            Self::Hop(status) => {
                matches!(
                    status.code(),
                    tonic::Code::Unavailable
                        | tonic::Code::DeadlineExceeded
                        | tonic::Code::Cancelled
                ) || std::error::Error::source(status)
                    .is_some_and(<dyn std::error::Error>::is::<tonic::transport::Error>)
            }
            Self::Refused(_) | Self::Protocol(_) => false,
        }
    }

    #[must_use]
    pub fn from_status(status: tonic::Status) -> Self {
        match refusal(&status) {
            Some(refusal) => Self::Refused(refusal),
            None => Self::Hop(status),
        }
    }
}

impl std::fmt::Display for ToolCallError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Refused(refusal) => write!(
                f,
                "the internal tool call was refused (HTTP {})",
                refusal.http_status
            ),
            Self::Hop(status) => write!(
                f,
                "the internal tool service call failed: {:?}",
                status.code()
            ),
            Self::Protocol(reason) => f.write_str(reason),
        }
    }
}

impl std::error::Error for ToolCallError {}

/// The refusal a status carries.
#[must_use]
pub fn refusal(status: &tonic::Status) -> Option<Refusal> {
    let refusal: pb::InternalToolRefusalV1 = trailer(status, REFUSAL_TRAILER)?;
    let http_status = u16::try_from(refusal.http_status)
        .ok()
        .filter(|code| !(200..=299).contains(code) && *code >= 100)?;
    Some(Refusal {
        http_status,
        body: refusal.body,
    })
}

fn rpc_error(error: &pb::InternalToolRpcErrorV1) -> RpcError {
    RpcError {
        code: error.code,
        message: scrub_internal_obo_tokens(&error.message),
    }
}

/// One running `tools/call`: progress frames, then its outcome.
pub struct CallStream {
    stream: tonic::Streaming<pb::InternalToolCallFrameV1>,
}

/// One frame of a running call.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum CallFrame {
    /// The call is running (`admitted`, then `running` keepalives).
    Progress(String),
    /// The call's outcome; nothing follows it.
    Done(Outcome),
}

impl CallStream {
    /// The next frame, `None` when the stream ended (which, before an
    /// outcome, is a protocol break the caller reports).
    ///
    /// # Errors
    ///
    /// A refusal or the stream breaking.
    pub async fn next(&mut self) -> Result<Option<CallFrame>, ToolCallError> {
        use pb::internal_tool_call_frame_v1::Frame;
        loop {
            let Some(message) = self
                .stream
                .message()
                .await
                .map_err(ToolCallError::from_status)?
            else {
                return Ok(None);
            };
            return Ok(Some(match message.frame {
                Some(Frame::Progress(progress)) => CallFrame::Progress(progress.stage),
                Some(Frame::ResultJson(result)) => CallFrame::Done(Outcome::Result(result)),
                Some(Frame::Error(error)) => CallFrame::Done(Outcome::Error(rpc_error(&error))),
                None => continue,
            }));
        }
    }

    /// Skip the progress and return the outcome.
    ///
    /// # Errors
    ///
    /// A refusal, the stream breaking, or a stream that ends without one.
    pub async fn outcome(mut self) -> Result<Outcome, ToolCallError> {
        while let Some(frame) = self.next().await? {
            if let CallFrame::Done(outcome) = frame {
                return Ok(outcome);
            }
        }
        Err(ToolCallError::Protocol(
            "the internal tool call ended without a result",
        ))
    }
}

/// The service client over a caller-built channel. Cheap to clone.
#[derive(Clone, Debug)]
pub struct InternalToolClient {
    pub(crate) inner: InternalToolServiceClient<TraceClient<Channel>>,
}

impl InternalToolClient {
    /// The client over `channel` (the platform listener's).
    #[must_use]
    pub fn new(channel: Channel) -> Self {
        Self {
            // A span per call, its trace context on the request (E8.6a2).
            inner: InternalToolServiceClient::new(TraceClient::new(channel))
                .max_decoding_message_size(MAX_MESSAGE_BYTES)
                .max_encoding_message_size(MAX_MESSAGE_BYTES),
        }
    }

    /// `tools/list`: the result is `{"tools": [...]}`.
    ///
    /// # Errors
    ///
    /// A refusal, the hop failing, or an answer with no result.
    pub async fn list_tools(
        &self,
        bearer: &Bearer,
        scope: &Scope,
    ) -> Result<Outcome, ToolCallError> {
        self.list_tools_with_obo(bearer, None, scope).await
    }

    /// `tools/list` carrying an optional `eio1.` internal OBO token strictly in gRPC metadata.
    ///
    /// # Errors
    ///
    /// A refusal, the hop failing, or an answer with neither outcome.
    pub async fn list_tools_with_obo(
        &self,
        bearer: &Bearer,
        obo: Option<&InternalRunToken>,
        scope: &Scope,
    ) -> Result<Outcome, ToolCallError> {
        use pb::internal_tool_list_response_v1::Outcome as O;
        let mut request = bearer.request(pb::InternalToolListRequestV1 {
            scope: Some(scope.message()),
        });
        attach_obo_metadata(&mut request, obo);
        let answer = self
            .inner
            .clone()
            .list_tools(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        match answer.outcome {
            Some(O::ResultJson(result)) => Ok(Outcome::Result(result)),
            Some(O::Error(error)) => Ok(Outcome::Error(rpc_error(&error))),
            None => Err(ToolCallError::Protocol("the tool listing has no outcome")),
        }
    }

    /// The admin assistant's `tools/list` (ADR-0064 section 4): the
    /// administration tools of one turn, as the MCP result `{"tools": [...]}`.
    /// The run's bearer and its `eio1.` token name the person; `grant` is the
    /// turn's credential, sent in its own metadata key. Main decides again at
    /// every call, so a grant that ended or an event that should end it is a
    /// [`ToolCallError::Refused`] with HTTP status 403.
    ///
    /// # Errors
    ///
    /// A refusal, the hop failing, or an answer with no result.
    pub async fn list_admin_tools(
        &self,
        bearer: &Bearer,
        obo: &InternalRunToken,
        grant: &AdminGrant,
    ) -> Result<Outcome, ToolCallError> {
        let mut request = bearer.request(pb::AdminToolListRequestV1 {});
        attach_obo_metadata(&mut request, Some(obo));
        attach_admin_grant(&mut request, grant);
        let answer = self
            .inner
            .clone()
            .list_admin_tools(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        if answer.result_json.is_empty() {
            return Err(ToolCallError::Protocol(
                "the admin tool listing has no result",
            ));
        }
        Ok(Outcome::Result(answer.result_json))
    }

    /// The admin assistant's `tools/call` of `name` with `arguments` (a JSON
    /// object; empty is `{}`): the MCP result of the tool, as JSON bytes. A
    /// tool that writes, `apply_plan` included, is refused whatever the person
    /// holds.
    ///
    /// # Errors
    ///
    /// A refusal or the hop failing.
    pub async fn call_admin_tool(
        &self,
        bearer: &Bearer,
        obo: &InternalRunToken,
        grant: &AdminGrant,
        name: &str,
        arguments: Bytes,
    ) -> Result<Bytes, ToolCallError> {
        let mut request = bearer.request(pb::AdminToolCallRequestV1 {
            name: name.to_owned(),
            arguments_json: arguments,
        });
        attach_obo_metadata(&mut request, Some(obo));
        attach_admin_grant(&mut request, grant);
        let answer = self
            .inner
            .clone()
            .call_admin_tool(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        Ok(answer.result_json)
    }

    /// `tools/call` of `name` with `arguments` (a JSON object; empty is
    /// `{}`). Dropping the stream cancels the call.
    ///
    /// # Errors
    ///
    /// A refusal or the hop failing before the stream opened.
    pub async fn call_tool(
        &self,
        bearer: &Bearer,
        scope: &Scope,
        name: &str,
        arguments: Bytes,
    ) -> Result<CallStream, ToolCallError> {
        self.call_tool_with_obo(bearer, None, scope, name, arguments)
            .await
    }

    /// `tools/call` carrying an optional `eio1.` internal OBO token strictly in gRPC metadata.
    ///
    /// # Errors
    ///
    /// A refusal or the hop failing before the stream opened.
    pub async fn call_tool_with_obo(
        &self,
        bearer: &Bearer,
        obo: Option<&InternalRunToken>,
        scope: &Scope,
        name: &str,
        arguments: Bytes,
    ) -> Result<CallStream, ToolCallError> {
        let mut request = bearer.request(pb::InternalToolCallRequestV1 {
            scope: Some(scope.message()),
            name: name.to_owned(),
            arguments_json: arguments,
        });
        attach_obo_metadata(&mut request, obo);
        let stream = self
            .inner
            .clone()
            .call_tool(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        Ok(CallStream { stream })
    }

    /// Run one tool of a saved toolkit (the Inventory engine's source
    /// calls): progress, then the route's JSON answer. A non-2xx answer is
    /// [`ToolCallError::Refused`], its body the route's `{"ok": false,
    /// "error"}`. Dropping the call cancels it.
    ///
    /// # Errors
    ///
    /// A refusal, the hop failing, or a stream that ends without a result.
    pub async fn invoke_toolkit(
        &self,
        bearer: &Bearer,
        invoke: InvokeToolkit,
    ) -> Result<Bytes, ToolCallError> {
        self.invoke_toolkit_with_obo(bearer, None, invoke).await
    }

    /// Run one tool of a saved toolkit carrying an optional `eio1.` internal OBO
    /// token strictly in gRPC metadata.
    ///
    /// # Errors
    ///
    /// A refusal, the hop failing, or a stream that ends without a result.
    pub async fn invoke_toolkit_with_obo(
        &self,
        bearer: &Bearer,
        obo: Option<&InternalRunToken>,
        invoke: InvokeToolkit,
    ) -> Result<Bytes, ToolCallError> {
        use pb::internal_tool_invoke_frame_v1::Frame;
        let mut request = bearer.request(pb::InternalToolInvokeRequestV1 {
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
            .invoke_toolkit(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        while let Some(frame) = stream.message().await.map_err(ToolCallError::from_status)? {
            if let Some(Frame::ResultJson(result)) = frame.frame {
                return Ok(result);
            }
        }
        Err(ToolCallError::Protocol(
            "the toolkit invocation ended without a result",
        ))
    }

    /// Stage 1 overflow search across actor-visible project capabilities.
    ///
    /// # Errors
    ///
    /// A refusal or transport failure.
    pub async fn search_capabilities(
        &self,
        bearer: &Bearer,
        req: SearchCapabilitiesRequest,
    ) -> Result<SearchCapabilitiesResponse, ToolCallError> {
        let request = bearer.request(pb::SearchCapabilitiesRequestV1 {
            project_id: req.project_id.to_string(),
            query: req.query,
            kinds: req.kinds,
            tags: req.tags,
            limit: req.limit,
        });
        let resp = self
            .inner
            .clone()
            .search_capabilities(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        Ok(SearchCapabilitiesResponse {
            items: resp
                .items
                .into_iter()
                .map(|item| CapabilityEntry {
                    id: item.id,
                    version_id: item.version_id,
                    kind: item.kind,
                    name: item.name,
                    tags: item.tags,
                    summary: item.summary,
                    trust: item.trust,
                })
                .collect(),
            total_matching: resp.total_matching,
            note: resp.note,
        })
    }

    /// Stage 2 bounded capability metadata retrieval.
    ///
    /// # Errors
    ///
    /// A refusal (including `404` for hidden/missing capability) or transport failure.
    pub async fn describe_capability(
        &self,
        bearer: &Bearer,
        req: DescribeCapabilityRequest,
    ) -> Result<DescribeCapabilityResponse, ToolCallError> {
        let request = bearer.request(pb::DescribeCapabilityRequestV1 {
            project_id: req.project_id.to_string(),
            kind: req.kind,
            id: req.id,
            version_id: req.version_id,
        });
        let resp = self
            .inner
            .clone()
            .describe_capability(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        Ok(DescribeCapabilityResponse {
            id: resp.id,
            version_id: resp.version_id,
            kind: resp.kind,
            name: resp.name,
            trust: resp.trust,
            spec_json: resp.spec_json,
            truncated: resp.truncated,
        })
    }

    /// Stage 3 delegated launch admission check in PostgreSQL.
    ///
    /// # Errors
    ///
    /// A refusal or transport failure.
    pub async fn admit_delegated_launch(
        &self,
        bearer: &Bearer,
        req: AdmitDelegatedLaunchRequest,
    ) -> Result<AdmitDelegatedLaunchResponse, ToolCallError> {
        let request = bearer.request(pb::AdmitDelegatedLaunchRequestV1 {
            project_id: req.project_id.to_string(),
            parent_execution_id: req.parent_execution_id,
            parent_generation: req.parent_generation,
            kind: req.kind,
            id: req.id.to_string(),
            // No version means the latest: an empty string, never the nil GUID.
            version_id: req.version_id.map(|id| id.to_string()).unwrap_or_default(),
            active_ancestor_ids: req
                .active_ancestor_ids
                .into_iter()
                .map(|id| id.to_string())
                .collect(),
            current_depth: req.current_depth,
            claim_id: req.claim_id,
            fence_token: req.fence_token,
            parent_launch_id: req.parent_launch_id,
            call_id: req.call_id,
            batch_event_id: req.batch_event_id,
            ordinal: req.ordinal,
            arguments_sha256: req.arguments_sha256,
            // Absent without the floor, so a turn without it sends what it
            // always sent.
            discovery_floor_supported: req.discovery_floor.then_some(true),
        });
        let resp = self
            .inner
            .clone()
            .admit_delegated_launch(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        Ok(AdmitDelegatedLaunchResponse {
            admitted: resp.admitted,
            refusal_code: resp.refusal_code,
            refusal_message: resp.refusal_message,
            application_id: optional_id(
                &resp.application_id,
                ApplicationId::is_valid,
                "the admission answer holds an application id that is not a GUID",
            )?,
            version_id: optional_id(
                &resp.version_id,
                ApplicationVersionId::is_valid,
                "the admission answer holds a version id that is not a GUID",
            )?,
            kind: resp.kind,
            name: resp.name,
            frozen_application_json: resp.frozen_application_json,
            grant_json: resp.grant_json,
            required_toolkit_types: resp.required_toolkit_types,
            required_data_classes: resp.required_data_classes,
            launch_id: resp.launch_id,
            launch_digest_sha256: resp.launch_digest_sha256,
            definition_sha256: resp.definition_sha256,
            admitted_depth: resp.admitted_depth,
            durable_thread_supported: resp.durable_thread_supported,
        })
    }

    /// Read a bounded verified slice of a frozen skill package file against `manifest_sha256`.
    ///
    /// # Errors
    ///
    /// A refusal (e.g. manifest drift, non-text, RBAC denial) or transport failure.
    pub async fn read_skill_file(
        &self,
        bearer: &Bearer,
        req: ReadSkillFileRequest,
    ) -> Result<ReadSkillFileResponse, ToolCallError> {
        let request = bearer.request(pb::ReadSkillFileRequestV1 {
            project_id: req.project_id.to_string(),
            skill_id: req.skill_id.to_string(),
            skill_version_id: req.skill_version_id.to_string(),
            manifest_sha256: req.manifest_sha256,
            path: req.path,
            offset_bytes: req.offset_bytes,
            max_bytes: req.max_bytes,
            allow_binary: req.allow_binary,
        });
        let resp = self
            .inner
            .clone()
            .read_skill_file(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        Ok(ReadSkillFileResponse {
            path: resp.path,
            manifest_sha256: resp.manifest_sha256,
            file_sha256: resp.file_sha256,
            content_type: resp.content_type,
            is_text: resp.is_text,
            total_size_bytes: resp.total_size_bytes,
            offset_bytes: resp.offset_bytes,
            content: resp.content,
            eof: resp.eof,
            truncated: resp.truncated,
        })
    }

    /// Search the project skills the run's person can read, by name and
    /// description (#3656): the skills past the ones the turn loaded too.
    ///
    /// # Errors
    ///
    /// A refusal or transport failure; [`ToolCallError::Hop`] with
    /// `Unimplemented` when elitea-main is older than the method; or an answer
    /// that holds an id that is not a GUID.
    pub async fn search_skills(
        &self,
        bearer: &Bearer,
        req: SearchSkillsRequest,
    ) -> Result<SearchSkillsResponse, ToolCallError> {
        let request = bearer.request(pb::SearchSkillsRequestV1 {
            project_id: req.project_id.to_string(),
            query: req.query,
        });
        let resp = self
            .inner
            .clone()
            .search_skills(request)
            .await
            .map_err(ToolCallError::from_status)?
            .into_inner();
        let skills = resp
            .skills
            .into_iter()
            .map(|entry| {
                Ok(SkillSearchEntry {
                    skill_id: required_id(
                        &entry.skill_id,
                        SkillId::is_valid,
                        "the skill search answer holds a skill id that is not a GUID",
                    )?,
                    skill_version_id: required_id(
                        &entry.skill_version_id,
                        SkillVersionId::is_valid,
                        "the skill search answer holds a version id that is not a GUID",
                    )?,
                    name: entry.name,
                    description: entry.description,
                    argument_hint: entry.argument_hint,
                })
            })
            .collect::<Result<Vec<_>, ToolCallError>>()?;
        Ok(SearchSkillsResponse {
            skills,
            total_matching: resp.total_matching,
            capped: resp.capped,
        })
    }
}

/// Stage 1 / `SearchCapabilities` capability descriptor.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct CapabilityEntry {
    /// The canonical GUID text of the application or skill, by `kind`.
    pub id: String,
    /// The canonical GUID text of its version.
    pub version_id: String,
    pub kind: String,
    pub name: String,
    pub tags: Vec<String>,
    pub summary: String,
    pub trust: String,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct SearchCapabilitiesRequest {
    pub project_id: ProjectId,
    pub query: String,
    pub kinds: Vec<String>,
    pub tags: Vec<String>,
    pub limit: u32,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct SearchCapabilitiesResponse {
    pub items: Vec<CapabilityEntry>,
    pub total_matching: u32,
    /// A sentence for the model, or empty. It can hold names of items.
    pub note: String,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct DescribeCapabilityRequest {
    pub project_id: ProjectId,
    pub kind: String,
    /// The canonical GUID text of the application or skill, by `kind`.
    pub id: String,
    /// The canonical GUID text of the version; empty asks for the latest.
    pub version_id: String,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct DescribeCapabilityResponse {
    pub id: String,
    pub version_id: String,
    pub kind: String,
    pub name: String,
    pub trust: String,
    pub spec_json: Bytes,
    pub truncated: bool,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct AdmitDelegatedLaunchRequest {
    pub project_id: ProjectId,
    pub parent_execution_id: String,
    pub parent_generation: u64,
    /// `agent` or `pipeline`: both are applications.
    pub kind: String,
    pub id: ApplicationId,
    /// `None` asks for the latest version.
    pub version_id: Option<ApplicationVersionId>,
    pub active_ancestor_ids: Vec<ApplicationId>,
    pub current_depth: u32,
    /// Claim identifier bound to the live execution lease.
    pub claim_id: String,
    /// Raw 32-byte fence token bound to `claim_id`.
    pub fence_token: Bytes,
    /// Parent launch receipt ID for nested launches; empty at root.
    pub parent_launch_id: String,
    /// Exact persisted tool call ID of `launch_capability`.
    pub call_id: String,
    /// Exact persisted model batch event ID containing `call_id`.
    pub batch_event_id: String,
    /// 1-based ordinal of `call_id` inside `batch_event_id`.
    pub ordinal: u32,
    /// Canonical lowercase SHA-256 hex digest of the `launch_capability` arguments.
    pub arguments_sha256: String,
    /// The turn has the discovery floor (ADR-0080), and the launch runs
    /// under it.
    pub discovery_floor: bool,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct AdmitDelegatedLaunchResponse {
    pub admitted: bool,
    pub refusal_code: String,
    pub refusal_message: String,
    /// `None` when the launch was refused.
    pub application_id: Option<ApplicationId>,
    pub version_id: Option<ApplicationVersionId>,
    pub kind: String,
    pub name: String,
    pub frozen_application_json: Bytes,
    pub grant_json: Bytes,
    pub required_toolkit_types: Vec<String>,
    pub required_data_classes: Vec<String>,
    /// Empty when Main did not mint a durable launch receipt (fail closed).
    pub launch_id: String,
    pub launch_digest_sha256: String,
    pub definition_sha256: String,
    pub admitted_depth: u32,
    pub durable_thread_supported: bool,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ReadSkillFileRequest {
    pub project_id: ProjectId,
    pub skill_id: SkillId,
    pub skill_version_id: SkillVersionId,
    pub manifest_sha256: String,
    pub path: String,
    pub offset_bytes: u64,
    pub max_bytes: u32,
    pub allow_binary: bool,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ReadSkillFileResponse {
    pub path: String,
    pub manifest_sha256: String,
    pub file_sha256: String,
    pub content_type: String,
    pub is_text: bool,
    pub total_size_bytes: u64,
    pub offset_bytes: u64,
    pub content: Bytes,
    pub eof: bool,
    pub truncated: bool,
}

/// One skill search ([`InternalToolClient::search_skills`]).
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct SearchSkillsRequest {
    pub project_id: ProjectId,
    /// Words of the model's request; empty matches every readable skill.
    pub query: String,
}

/// One skill the search answers.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SkillSearchEntry {
    pub skill_id: SkillId,
    pub skill_version_id: SkillVersionId,
    pub name: String,
    pub description: String,
    pub argument_hint: String,
}

/// The answer of one skill search.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct SearchSkillsResponse {
    /// The skills Main answered, oldest first, a bounded number.
    pub skills: Vec<SkillSearchEntry>,
    /// How many skills matched in all.
    pub total_matching: u32,
    /// Main stopped reading before it had seen every readable skill:
    /// `total_matching` is then "at least".
    pub capped: bool,
}

/// One saved-toolkit tool run ([`InternalToolClient::invoke_toolkit`]).
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct InvokeToolkit {
    pub project_id: ProjectId,
    pub toolkit_id: String,
    pub tool_name: String,
    /// The JSON object of the tool's arguments; empty is `{}`.
    pub tool_params: Bytes,
    pub request_id: String,
}

/// Reads an id the service answered: empty is no object, anything else must
/// be a canonical GUID that is not the nil GUID.
fn optional_id<T: FromStr + Copy>(
    text: &str,
    is_valid: fn(T) -> bool,
    reason: &'static str,
) -> Result<Option<T>, ToolCallError> {
    if text.is_empty() {
        return Ok(None);
    }
    match text.parse::<T>() {
        Ok(id) if is_valid(id) => Ok(Some(id)),
        _ => Err(ToolCallError::Protocol(reason)),
    }
}

/// Reads an id the service answered where one is required: a canonical GUID
/// that is not the nil GUID.
fn required_id<T: FromStr + Copy>(
    text: &str,
    is_valid: fn(T) -> bool,
    reason: &'static str,
) -> Result<T, ToolCallError> {
    optional_id(text, is_valid, reason)?.ok_or(ToolCallError::Protocol(reason))
}

pub(crate) fn attach_obo_metadata<T>(
    request: &mut tonic::Request<T>,
    obo: Option<&InternalRunToken>,
) {
    if let Some(value) = obo.and_then(InternalRunToken::metadata) {
        request
            .metadata_mut()
            .insert(INTERNAL_OBO_METADATA_HEADER, value);
    }
}

/// The grant of the admin assistant's turn, in its own sensitive metadata key.
pub(crate) fn attach_admin_grant<T>(request: &mut tonic::Request<T>, grant: &AdminGrant) {
    if let Some(value) = grant.metadata() {
        request
            .metadata_mut()
            .insert(ADMIN_GRANT_METADATA_KEY, value);
    }
}

#[cfg(test)]
mod obo_tests {
    use super::*;

    #[test]
    fn obo_token_attaches_only_in_sensitive_grpc_metadata() {
        let token = InternalRunToken::new("eio1.eyJ2IjoxfQ.sig").expect("valid");
        let mut req = tonic::Request::new(pb::InternalToolListRequestV1 {
            scope: Some(pb::InternalToolScopeV1 {
                project_id: "00000000-0000-0000-0000-000000000007".to_owned(),
                scope: "elitea_core/builder".to_owned(),
            }),
        });
        attach_obo_metadata(&mut req, Some(&token));
        let md = req
            .metadata()
            .get(INTERNAL_OBO_METADATA_HEADER)
            .expect("header");
        assert!(md.is_sensitive());
        assert_eq!(md.to_str().ok(), Some("eio1.eyJ2IjoxfQ.sig"));
    }
}

#[cfg(test)]
mod outage_tests {
    use super::*;

    fn hop(code: tonic::Code) -> ToolCallError {
        ToolCallError::from_status(tonic::Status::new(code, "internal detail"))
    }

    #[test]
    fn only_an_unreachable_service_is_an_outage() {
        for code in [
            tonic::Code::Unavailable,
            tonic::Code::DeadlineExceeded,
            tonic::Code::Cancelled,
        ] {
            assert!(hop(code).is_outage(), "{code:?}");
        }
        for code in [
            tonic::Code::Internal,
            tonic::Code::Unknown,
            tonic::Code::Aborted,
            tonic::Code::DataLoss,
        ] {
            assert!(!hop(code).is_outage(), "{code:?}");
        }
        assert!(!ToolCallError::Protocol("x").is_outage());
    }
}
