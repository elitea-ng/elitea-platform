use std::fmt;
use std::sync::Arc;
use std::time::Duration;

use crate::reqwest_adapter::ClientPolicy;
use crate::transport::header::{ACCEPT, AUTHORIZATION, CONTENT_TYPE, ETAG, HeaderValue, IF_MATCH};
use crate::transport::{Method, Request, StatusCode, Transport, TransportError, Url};
use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use serde_json::Value;
use zeroize::Zeroizing;

use super::config::AdoConnection;

const CONNECT_TIMEOUT: Duration = Duration::from_secs(5);
const REQUEST_TIMEOUT: Duration = Duration::from_secs(30);
const POOL_IDLE_TIMEOUT: Duration = Duration::from_mins(1);
const MAX_IDLE_PER_HOST: usize = 4;
const MAX_REQUEST_BYTES: usize = 2 * 1_024 * 1_024;
/// One provider response. A repository file read is bounded by this too.
pub const MAX_RESPONSE_BYTES: usize = 4 * 1_024 * 1_024;
/// One binary response (an attachment read as a picture): the picture bound
/// of the indexing connectors ([`crate::pictures::MAX_PICTURE_BYTES`]).
pub const MAX_BINARY_RESPONSE_BYTES: usize = 5 * 1_024 * 1_024;
/// One binary request body (an attachment upload), the Office host's cap.
pub const MAX_UPLOAD_BYTES: usize = 50 * 1_024 * 1_024;
const OCTET_STREAM_CONTENT_TYPE: &str = "application/octet-stream";
const MAX_PROVIDER_MESSAGE_BYTES: usize = 1_024;
const MAX_ETAG_BYTES: usize = 1_024;
const USER_AGENT_VALUE: &str = "elitea-worker-rust/0.1";
/// The address of the Azure DevOps Search service of `dev.azure.com`
/// organizations (Microsoft's documented `almsearch.dev.azure.com`): a
/// different host from the rest of the API, so an operator's egress allowlist
/// has to name it. Azure DevOps Server serves search from its own host.
pub const SEARCH_HOST: &str = "almsearch.dev.azure.com";

/// The client every Azure DevOps family builds: HTTPS only, no redirect, no
/// retry, these timeouts. A host passes it to its reqwest adapter.
pub const CLIENT_POLICY: ClientPolicy = ClientPolicy {
    connect_timeout: CONNECT_TIMEOUT,
    request_timeout: REQUEST_TIMEOUT,
    pool_idle_timeout: POOL_IDLE_TIMEOUT,
    max_idle_per_host: MAX_IDLE_PER_HOST,
    user_agent: USER_AGENT_VALUE,
    disable_retries: true,
};
const JSON_CONTENT_TYPE: &str = "application/json";
const JSON_PATCH_CONTENT_TYPE: &str = "application/json-patch+json";

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AdoClientErrorCode {
    InvalidConfiguration,
    InvalidInput,
    Authentication,
    Authorization,
    NotFound,
    Conflict,
    RateLimited,
    Timeout,
    DependencyUnavailable,
    InvalidResponse,
    ResourceExhausted,
    UnknownOutcome,
    /// The host is not on the egress allowlist; nothing was sent. Names no
    /// host: the error keeps no URL. An index source names the hosts it is
    /// configured to reach when it is built (`Failure::refused_at`, #3400),
    /// so this is a host the provider sent the request to. A search request
    /// is the exception: its error names the search address, which an
    /// administrator must allow (`AdoClientError::search_host_refused`).
    EgressRefused,
}

/// Stable Azure DevOps failure.
///
/// The provider's own error text is kept privately and bounded only so a
/// family can branch on a documented provider condition (the wiki's
/// "version either is invalid or does not exist" retry); it is never part of
/// `Debug`, `Display` or the model-visible error.
pub struct AdoClientError {
    code: AdoClientErrorCode,
    retryable: bool,
    provider_message: Option<Box<str>>,
}

impl AdoClientError {
    #[must_use]
    pub const fn code(&self) -> AdoClientErrorCode {
        self.code
    }

    #[must_use]
    pub const fn retryable(&self) -> bool {
        self.retryable
    }

    /// Whether the provider's error text contains `needle`.
    pub fn provider_message_contains(&self, needle: &str) -> bool {
        self.provider_message
            .as_deref()
            .is_some_and(|message| message.contains(needle))
    }

    /// The provider's own text for a refused request (HTTP 400/422, or a 409
    /// such as `TF401179: An active pull request ... already exists`), which
    /// the SDK hands the model for create/update failures such as
    /// `TF401320: Rule Error for field ...`. Nothing else is ever exposed.
    pub fn model_visible_message(&self) -> Option<&str> {
        matches!(
            self.code,
            AdoClientErrorCode::InvalidInput
                | AdoClientErrorCode::Conflict
                | AdoClientErrorCode::EgressRefused
        )
        .then_some(self.provider_message.as_deref())
        .flatten()
    }

    /// A refusal a family worded itself (a request body the model got wrong,
    /// a provider rule it must correct). The sentence is model-visible, like
    /// the provider's own text for a refused request.
    #[must_use]
    pub fn refused(message: impl Into<String>) -> Self {
        Self {
            code: AdoClientErrorCode::InvalidInput,
            retryable: false,
            provider_message: Some(message.into().into_boxed_str()),
        }
    }

    /// The egress policy refused the search host before anything was sent.
    /// The sentence names the address an administrator must allow: the host is
    /// the service's own fixed address (or the Azure DevOps Server the
    /// toolkit names), never a secret.
    #[must_use]
    pub fn search_host_refused(host: &str) -> Self {
        Self {
            code: AdoClientErrorCode::EgressRefused,
            retryable: false,
            provider_message: Some(
                format!(
                    "search is served from {host}, a different address from the rest of Azure DevOps, \
                     and the worker egress allowlist does not contain it. An administrator must add {host} \
                     to the allowlist (Agent rules > Toolkits and runtime > Worker egress, or the \
                     project's worker egress entries). Nothing was sent."
                )
                .into_boxed_str(),
            ),
        }
    }

    #[cfg(any(test, feature = "test-support"))]
    pub const fn fixture(code: AdoClientErrorCode, retryable: bool) -> Self {
        Self {
            code,
            retryable,
            provider_message: None,
        }
    }
}

impl fmt::Debug for AdoClientError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("AdoClientError")
            .field("code", &self.code)
            .field("retryable", &self.retryable)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for AdoClientError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self.code {
            AdoClientErrorCode::InvalidConfiguration => {
                "the Azure DevOps client configuration is invalid"
            }
            AdoClientErrorCode::InvalidInput => "the Azure DevOps request is invalid",
            AdoClientErrorCode::Authentication => "Azure DevOps authentication failed",
            AdoClientErrorCode::Authorization => "Azure DevOps authorization failed",
            AdoClientErrorCode::NotFound => "the Azure DevOps resource was not found",
            AdoClientErrorCode::Conflict => "the Azure DevOps request conflicts",
            AdoClientErrorCode::RateLimited => "Azure DevOps rate limited the request",
            AdoClientErrorCode::Timeout => "the Azure DevOps request timed out",
            AdoClientErrorCode::DependencyUnavailable => "Azure DevOps is unavailable",
            AdoClientErrorCode::InvalidResponse => "Azure DevOps returned an invalid response",
            AdoClientErrorCode::ResourceExhausted => {
                "the Azure DevOps response exceeds its approved limit"
            }
            AdoClientErrorCode::UnknownOutcome => {
                "the Azure DevOps effect outcome is unknown and must be reconciled"
            }
            AdoClientErrorCode::EgressRefused => {
                "the Azure DevOps host is not on the egress allowlist"
            }
        })
    }
}

impl std::error::Error for AdoClientError {}

/// A decoded provider body.
#[derive(Clone, Debug, PartialEq)]
pub enum AdoBody {
    Empty,
    Json(Value),
    Text(String),
    /// The body of a request that asked for `application/octet-stream`
    /// ([`AdoRequest::octet_stream`]), at most [`MAX_BINARY_RESPONSE_BYTES`].
    Bytes(Vec<u8>),
}

pub struct AdoHttpResponse {
    status: StatusCode,
    body: AdoBody,
    etag: Option<Box<str>>,
}

impl AdoHttpResponse {
    pub fn body(&self) -> &AdoBody {
        &self.body
    }

    pub fn into_body(self) -> AdoBody {
        self.body
    }

    pub fn etag(&self) -> Option<&str> {
        self.etag.as_deref()
    }

    #[cfg(any(test, feature = "test-support"))]
    pub fn fixture(status: StatusCode, body: AdoBody) -> Self {
        Self {
            status,
            body,
            etag: None,
        }
    }

    #[cfg(any(test, feature = "test-support"))]
    #[must_use]
    pub fn with_etag(mut self, etag: &str) -> Self {
        self.etag = Some(etag.into());
        self
    }
}

/// The single outbound path of every ADO family. The production
/// implementation is HTTPS-only, follows no redirect, retries nothing and
/// bounds every body; tests replace it with recorded provider fixtures.
#[async_trait]
pub trait AdoTransport: Send + Sync {
    async fn execute(
        &self,
        request: Request,
        effect: bool,
    ) -> Result<AdoHttpResponse, AdoClientError>;
}

/// The production [`AdoTransport`]: the host's [`Transport`], every body
/// bounded.
struct HttpAdoTransport {
    inner: Arc<dyn Transport>,
}

#[async_trait]
impl AdoTransport for HttpAdoTransport {
    async fn execute(
        &self,
        request: Request,
        effect: bool,
    ) -> Result<AdoHttpResponse, AdoClientError> {
        let binary = request
            .headers()
            .get(ACCEPT)
            .is_some_and(|value| value.as_bytes() == OCTET_STREAM_CONTENT_TYPE.as_bytes());
        let limit = if binary {
            MAX_BINARY_RESPONSE_BYTES
        } else {
            MAX_RESPONSE_BYTES
        };
        let mut response = self
            .inner
            .execute(request)
            .await
            .map_err(|source| map_transport_error(source, effect))?;
        if response.declares_more_than(limit) {
            return Err(response_bound_failure(effect));
        }
        let json_content_type = response
            .headers()
            .get(CONTENT_TYPE)
            .and_then(|value| value.to_str().ok())
            .and_then(|value| value.split(';').next())
            .is_some_and(|value| value.trim().eq_ignore_ascii_case(JSON_CONTENT_TYPE));
        let etag = response
            .headers()
            .get(ETAG)
            .and_then(|value| value.to_str().ok())
            .filter(|value| value.len() <= MAX_ETAG_BYTES)
            .map(Into::into);
        let bytes = response
            .bytes_within(limit)
            .await
            .map_err(|source| map_transport_error(source, effect))?
            .ok_or_else(|| response_bound_failure(effect))?;
        let status = response.status();
        let body = if bytes.is_empty() {
            AdoBody::Empty
        } else if binary && status.is_success() && !json_content_type {
            AdoBody::Bytes(bytes)
        } else if json_content_type {
            match serde_json::from_slice(&bytes) {
                Ok(value) => AdoBody::Json(value),
                Err(_) if !status.is_success() => AdoBody::Empty,
                Err(_) => return Err(response_shape_failure(effect)),
            }
        } else {
            match String::from_utf8(bytes) {
                Ok(text) => AdoBody::Text(text),
                Err(_) if !status.is_success() => AdoBody::Empty,
                Err(_) => return Err(response_shape_failure(effect)),
            }
        };
        Ok(AdoHttpResponse { status, body, etag })
    }
}

/// Whether a path is scoped by the configured project.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AdoScope {
    Organization,
    Project,
    /// The Search service: the project's route on the search host.
    Search,
}

pub enum AdoRequestBody {
    None,
    Json(Value),
    JsonPatch(Value),
    /// A file, as `application/octet-stream`, at most [`MAX_UPLOAD_BYTES`].
    Binary(Vec<u8>),
}

/// One Azure DevOps REST call: `{organization}[/{project}]/_apis/{segments}`
/// with the route's `api-version`, exactly as the `azure-devops` client
/// builds it.
pub struct AdoRequest<'a> {
    pub method: Method,
    pub scope: AdoScope,
    pub segments: &'a [&'a str],
    pub query: Vec<(&'static str, String)>,
    pub api_version: &'static str,
    pub body: AdoRequestBody,
    pub accept_text: bool,
    pub accept_binary: bool,
    pub if_match: Option<&'a str>,
}

impl<'a> AdoRequest<'a> {
    pub fn new(
        method: Method,
        scope: AdoScope,
        segments: &'a [&'a str],
        api_version: &'static str,
    ) -> Self {
        Self {
            method,
            scope,
            segments,
            query: Vec::new(),
            api_version,
            body: AdoRequestBody::None,
            accept_text: false,
            accept_binary: false,
            if_match: None,
        }
    }

    pub fn get(segments: &'a [&'a str], api_version: &'static str) -> Self {
        Self::new(Method::GET, AdoScope::Project, segments, api_version)
    }

    /// A query to the Search service (`POST`, with a JSON body).
    pub fn search(segments: &'a [&'a str], api_version: &'static str) -> Self {
        Self::new(Method::POST, AdoScope::Search, segments, api_version)
    }

    #[must_use]
    pub fn query(mut self, name: &'static str, value: impl Into<String>) -> Self {
        self.query.push((name, value.into()));
        self
    }

    #[must_use]
    pub fn query_opt(self, name: &'static str, value: Option<impl Into<String>>) -> Self {
        match value {
            Some(value) => self.query(name, value),
            None => self,
        }
    }

    #[must_use]
    pub fn json(mut self, body: Value) -> Self {
        self.body = AdoRequestBody::Json(body);
        self
    }

    #[must_use]
    pub fn binary(mut self, body: Vec<u8>) -> Self {
        self.body = AdoRequestBody::Binary(body);
        self
    }

    #[must_use]
    pub fn json_patch(mut self, body: Value) -> Self {
        self.body = AdoRequestBody::JsonPatch(body);
        self
    }

    #[must_use]
    pub const fn organization(mut self) -> Self {
        self.scope = AdoScope::Organization;
        self
    }

    #[must_use]
    pub const fn text(mut self) -> Self {
        self.accept_text = true;
        self
    }

    /// Ask for the raw bytes of a file (`Accept: application/octet-stream`).
    #[must_use]
    pub const fn octet_stream(mut self) -> Self {
        self.accept_binary = true;
        self
    }

    #[must_use]
    pub const fn if_match(mut self, version: Option<&'a str>) -> Self {
        self.if_match = version;
        self
    }
}

/// One claim-scoped Azure DevOps client shared by the four ADO families.
pub struct AdoClient {
    connection: AdoConnection,
    transport: Arc<dyn AdoTransport>,
}

impl AdoClient {
    /// One client over the host's transport (built with [`CLIENT_POLICY`]).
    #[must_use]
    pub fn new(connection: AdoConnection, transport: Arc<dyn Transport>) -> Self {
        Self::with_transport(connection, Arc::new(HttpAdoTransport { inner: transport }))
    }

    /// One client over a provider-level transport (a recorded fixture).
    #[must_use]
    pub fn with_transport(connection: AdoConnection, transport: Arc<dyn AdoTransport>) -> Self {
        Self {
            connection,
            transport,
        }
    }

    /// The credential this client sends, for a caller that must redact it
    /// from text before the model reads it. It is never logged or sent on.
    #[must_use]
    pub fn credential_for_redaction(&self) -> &str {
        self.connection.token()
    }

    pub fn organization_text(&self) -> &str {
        self.connection.organization_text()
    }

    pub fn project(&self) -> &str {
        self.connection.project()
    }

    /// Whether the client has a project: a request scoped to the project is
    /// refused without one.
    #[must_use]
    pub fn has_project(&self) -> bool {
        self.connection.has_project()
    }

    /// The same client for another project of the organization: the same
    /// transport and credential, the project of a call that names its own.
    #[must_use]
    pub fn for_project(&self, project: &str) -> Self {
        Self {
            connection: self.connection.with_project(project),
            transport: Arc::clone(&self.transport),
        }
    }

    /// The organization's address for the Search service: `dev.azure.com`
    /// organizations are searched on [`SEARCH_HOST`], Azure DevOps Server on
    /// its own host. A `visualstudio.com` organization has no documented
    /// search address, so it is refused in words.
    fn search_base(&self) -> Result<Url, AdoClientError> {
        let mut url = self.connection.organization_url().clone();
        let host = url.host_str().map(str::to_owned);
        match host.as_deref() {
            Some("dev.azure.com") => url
                .set_host(Some(SEARCH_HOST))
                .map_err(|_| invalid_configuration())?,
            Some(host) if host.ends_with(".visualstudio.com") => {
                return Err(AdoClientError::refused(
                    "search is available for dev.azure.com organizations and Azure DevOps Server; this organization uses a visualstudio.com address",
                ));
            }
            _ => {}
        }
        Ok(url)
    }

    fn url(&self, request: &AdoRequest<'_>) -> Result<Url, AdoClientError> {
        let mut url = if request.scope == AdoScope::Search {
            self.search_base()?
        } else {
            self.connection.organization_url().clone()
        };
        {
            let mut path = url
                .path_segments_mut()
                .map_err(|()| invalid_configuration())?;
            path.pop_if_empty();
            if matches!(request.scope, AdoScope::Project | AdoScope::Search) {
                // A toolkit with no project only reaches the organization; a
                // call names its project before a project route is built.
                if !self.connection.has_project() {
                    return Err(invalid_configuration());
                }
                path.push(self.connection.project());
            }
            path.push("_apis");
            for segment in request.segments {
                if segment.is_empty() || matches!(*segment, "." | "..") {
                    return Err(invalid_input());
                }
                path.push(segment);
            }
        }
        {
            let mut pairs = url.query_pairs_mut();
            for (name, value) in &request.query {
                pairs.append_pair(name, value);
            }
            pairs.append_pair("api-version", request.api_version);
        }
        Ok(url)
    }

    /// The HTTP request for one REST call: the URL, the PAT as a sensitive
    /// Basic credential, the accept type and a bounded body.
    pub fn build(&self, request: AdoRequest<'_>) -> Result<Request, AdoClientError> {
        let url = self.url(&request)?;
        let mut http = Request::new(request.method.clone(), url);
        http.headers_mut()
            .insert(AUTHORIZATION, self.credential_header()?);
        http.headers_mut().insert(
            ACCEPT,
            HeaderValue::from_static(if request.accept_binary {
                OCTET_STREAM_CONTENT_TYPE
            } else if request.accept_text {
                "text/plain"
            } else {
                JSON_CONTENT_TYPE
            }),
        );
        if let Some(version) = request.if_match {
            http.headers_mut().insert(
                IF_MATCH,
                HeaderValue::from_str(version).map_err(|_| invalid_input())?,
            );
        }
        if let AdoRequestBody::Binary(bytes) = request.body {
            if bytes.is_empty() || bytes.len() > MAX_UPLOAD_BYTES {
                return Err(AdoClientError {
                    code: AdoClientErrorCode::ResourceExhausted,
                    retryable: false,
                    provider_message: None,
                });
            }
            http.headers_mut().insert(
                CONTENT_TYPE,
                HeaderValue::from_static(OCTET_STREAM_CONTENT_TYPE),
            );
            *http.body_mut() = Some(bytes.into());
            return Ok(http);
        }
        let (content_type, body) = match request.body {
            AdoRequestBody::None | AdoRequestBody::Binary(_) => (None, None),
            AdoRequestBody::Json(body) => (Some(JSON_CONTENT_TYPE), Some(body)),
            AdoRequestBody::JsonPatch(body) => (Some(JSON_PATCH_CONTENT_TYPE), Some(body)),
        };
        if let (Some(content_type), Some(body)) = (content_type, body) {
            let encoded = serde_json::to_vec(&body).map_err(|_| invalid_input())?;
            if encoded.len() > MAX_REQUEST_BYTES {
                return Err(AdoClientError {
                    code: AdoClientErrorCode::ResourceExhausted,
                    retryable: false,
                    provider_message: None,
                });
            }
            http.headers_mut()
                .insert(CONTENT_TYPE, HeaderValue::from_static(content_type));
            *http.body_mut() = Some(encoded.into());
        }
        Ok(http)
    }

    /// Whether `url` is inside the configured organization (or collection):
    /// the same scheme, host and port, and a path that starts with the
    /// organization's path segments. The host alone is not enough on
    /// `dev.azure.com`, where every organization shares it. Paths compare
    /// case-insensitively (organization names do) and on whole segments, so
    /// `/contoso-evil/...` is not inside `/contoso`.
    #[must_use]
    pub fn owns(&self, url: &Url) -> bool {
        let organization = self.connection.organization_url();
        if url.scheme() != organization.scheme()
            || url.host_str().map(str::to_ascii_lowercase)
                != organization.host_str().map(str::to_ascii_lowercase)
            || url.port_or_known_default() != organization.port_or_known_default()
            || !url.username().is_empty()
            || url.password().is_some()
        {
            return false;
        }
        let prefix: Vec<&str> = organization
            .path_segments()
            .map(|segments| segments.filter(|segment| !segment.is_empty()).collect())
            .unwrap_or_default();
        let Some(path) = url.path_segments() else {
            return false;
        };
        let path: Vec<&str> = path.collect();
        path.len() >= prefix.len()
            && prefix
                .iter()
                .zip(&path)
                .all(|(wanted, got)| wanted.eq_ignore_ascii_case(got))
            // `..` or encoded dots would walk out of the prefix.
            && !path.iter().any(|segment| matches!(*segment, ".." | "." | "%2e%2e" | "%2E%2E"))
    }

    /// Put the connection's credential on a request the client did not
    /// build (an attachment URL the provider handed out).
    ///
    /// # Errors
    ///
    /// The request's URL is not inside the organization ([`Self::owns`]):
    /// the credential is never attached to it.
    pub fn authorize(&self, request: &mut Request) -> Result<(), AdoClientError> {
        if !self.owns(request.url()) {
            return Err(AdoClientError {
                code: AdoClientErrorCode::EgressRefused,
                retryable: false,
                provider_message: None,
            });
        }
        request
            .headers_mut()
            .insert(AUTHORIZATION, self.credential_header()?);
        Ok(())
    }

    /// The PAT as a sensitive Basic credential, the one way every request
    /// of this client carries it.
    fn credential_header(&self) -> Result<HeaderValue, AdoClientError> {
        let credential =
            Zeroizing::new(BASE64_STANDARD.encode(format!(":{}", self.connection.token())));
        let mut authorization = HeaderValue::from_str(&format!("Basic {}", credential.as_str()))
            .map_err(|_| invalid_configuration())?;
        authorization.set_sensitive(true);
        Ok(authorization)
    }

    /// Send one request and map its status. Only a 2xx response comes back.
    pub async fn send(
        &self,
        request: AdoRequest<'_>,
        effect: bool,
    ) -> Result<AdoHttpResponse, AdoClientError> {
        let search = request.scope == AdoScope::Search;
        let http = self.build(request)?;
        let host = http.url().host_str().map(ToOwned::to_owned);
        let response = match self.transport.execute(http, effect).await {
            Ok(response) => response,
            Err(error) if search && error.code() == AdoClientErrorCode::EgressRefused => {
                return Err(AdoClientError::search_host_refused(
                    host.as_deref().unwrap_or(SEARCH_HOST),
                ));
            }
            Err(error) => return Err(error),
        };
        if !response.status.is_success()
            || response.status == StatusCode::NON_AUTHORITATIVE_INFORMATION
        {
            return Err(status_error(response.status, &response.body, effect));
        }
        Ok(response)
    }

    /// Send one request whose successful response must be JSON.
    pub async fn json(
        &self,
        request: AdoRequest<'_>,
        effect: bool,
    ) -> Result<Value, AdoClientError> {
        match self.send(request, effect).await?.into_body() {
            AdoBody::Json(value) => Ok(value),
            AdoBody::Empty | AdoBody::Text(_) | AdoBody::Bytes(_) => {
                Err(response_shape_failure(effect))
            }
        }
    }

    /// Send one request (made with [`AdoRequest::octet_stream`]) whose
    /// successful response must be a file, at most
    /// [`MAX_BINARY_RESPONSE_BYTES`].
    pub async fn bytes(
        &self,
        request: AdoRequest<'_>,
        effect: bool,
    ) -> Result<Vec<u8>, AdoClientError> {
        match self.send(request, effect).await?.into_body() {
            AdoBody::Bytes(bytes) => Ok(bytes),
            AdoBody::Empty | AdoBody::Text(_) | AdoBody::Json(_) => {
                Err(response_shape_failure(effect))
            }
        }
    }

    /// A list endpoint's `value` array (`Client._unwrap_collection`).
    pub async fn collection(&self, request: AdoRequest<'_>) -> Result<Vec<Value>, AdoClientError> {
        match self.json(request, false).await? {
            Value::Object(mut object) => match object.remove("value") {
                Some(Value::Array(values)) => Ok(values),
                _ => Err(invalid_response()),
            },
            Value::Array(values) => Ok(values),
            _ => Err(invalid_response()),
        }
    }
}

fn status_error(status: StatusCode, body: &AdoBody, effect: bool) -> AdoClientError {
    let provider_message = match body {
        AdoBody::Json(value) => value
            .get("message")
            .and_then(Value::as_str)
            .map(|message| truncate(message, MAX_PROVIDER_MESSAGE_BYTES).into()),
        AdoBody::Empty | AdoBody::Text(_) | AdoBody::Bytes(_) => None,
    };
    if effect
        && (status.is_server_error()
            || matches!(
                status,
                StatusCode::REQUEST_TIMEOUT | StatusCode::TOO_MANY_REQUESTS
            ))
    {
        return AdoClientError {
            code: AdoClientErrorCode::UnknownOutcome,
            retryable: false,
            provider_message,
        };
    }
    let code = match status {
        StatusCode::BAD_REQUEST | StatusCode::UNPROCESSABLE_ENTITY => {
            AdoClientErrorCode::InvalidInput
        }
        // A PAT Azure DevOps does not accept answers 203 with the sign-in
        // page, or redirects to it; neither is a usable result.
        StatusCode::UNAUTHORIZED | StatusCode::NON_AUTHORITATIVE_INFORMATION => {
            AdoClientErrorCode::Authentication
        }
        status if status.is_redirection() => AdoClientErrorCode::Authentication,
        StatusCode::FORBIDDEN => AdoClientErrorCode::Authorization,
        StatusCode::NOT_FOUND => AdoClientErrorCode::NotFound,
        StatusCode::CONFLICT | StatusCode::PRECONDITION_FAILED => AdoClientErrorCode::Conflict,
        StatusCode::REQUEST_TIMEOUT => AdoClientErrorCode::Timeout,
        StatusCode::TOO_MANY_REQUESTS => AdoClientErrorCode::RateLimited,
        status if status.is_server_error() => AdoClientErrorCode::DependencyUnavailable,
        _ => AdoClientErrorCode::InvalidResponse,
    };
    AdoClientError {
        code,
        retryable: !effect
            && matches!(
                code,
                AdoClientErrorCode::Timeout
                    | AdoClientErrorCode::RateLimited
                    | AdoClientErrorCode::DependencyUnavailable
            ),
        provider_message,
    }
}

fn truncate(value: &str, limit: usize) -> &str {
    if value.len() <= limit {
        return value;
    }
    let mut end = limit;
    while !value.is_char_boundary(end) {
        end -= 1;
    }
    &value[..end]
}

fn map_transport_error(source: TransportError, effect: bool) -> AdoClientError {
    // Refused before anything was sent: the outcome is known even for a write.
    if source.is_refused() {
        return AdoClientError {
            code: AdoClientErrorCode::EgressRefused,
            retryable: false,
            provider_message: None,
        };
    }
    if effect {
        return unknown_outcome();
    }
    AdoClientError {
        code: if source.is_timeout() {
            AdoClientErrorCode::Timeout
        } else {
            AdoClientErrorCode::DependencyUnavailable
        },
        retryable: true,
        provider_message: None,
    }
}

pub const fn invalid_configuration() -> AdoClientError {
    AdoClientError {
        code: AdoClientErrorCode::InvalidConfiguration,
        retryable: false,
        provider_message: None,
    }
}

pub const fn invalid_input() -> AdoClientError {
    AdoClientError {
        code: AdoClientErrorCode::InvalidInput,
        retryable: false,
        provider_message: None,
    }
}

pub const fn invalid_response() -> AdoClientError {
    AdoClientError {
        code: AdoClientErrorCode::InvalidResponse,
        retryable: false,
        provider_message: None,
    }
}

pub const fn resource_exhausted() -> AdoClientError {
    AdoClientError {
        code: AdoClientErrorCode::ResourceExhausted,
        retryable: false,
        provider_message: None,
    }
}

pub const fn unknown_outcome() -> AdoClientError {
    AdoClientError {
        code: AdoClientErrorCode::UnknownOutcome,
        retryable: false,
        provider_message: None,
    }
}

pub const fn response_bound_failure(effect: bool) -> AdoClientError {
    if effect {
        unknown_outcome()
    } else {
        resource_exhausted()
    }
}

pub const fn response_shape_failure(effect: bool) -> AdoClientError {
    if effect {
        unknown_outcome()
    } else {
        invalid_response()
    }
}
